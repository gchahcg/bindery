// Command filterenginetune is a local, offline evaluation harness for
// #2235 Phase 2 experimentation (branch experiment/2235-phase2-tuning —
// not part of the Phase 1 PR, never intended to ship). It replays the 20
// fiction-author-dataset authors' cached raw OpenLibrary snapshots through
// the REAL, shipped filterengine/api pipeline code — api.FilterEngineSignals
// (the exact free/structure/edition split fetchAuthorBooks itself evaluates,
// sourced from filterengine.DefaultSignals()), api.ApplyAuthorMajorityLanguageFallback,
// filterengine.BuildClusters, filterengine.Decide — plus the experimental
// bidirectional ClusterEditionCountSignal, all combined into ONE Decide call
// per candidate, and reports a confusion matrix and the JS-reference-exact
// metric set against the dataset's hand-verified ground truth.
//
// REVIEW-band handling: this tool treats REVIEW identically to KEEP
// everywhere in its metrics (see effectiveBand). That is a deliberate,
// disclosed choice, not an accident — Phase 1's API enforcement makes
// REVIEW unreachable in production today, but nothing downstream of Decide
// currently quarantines a REVIEW-banded candidate if one were ever produced
// (no separate "pending review" queue exists yet), so a REVIEW verdict is
// created/monitored exactly like a KEEP one under the code that exists
// right now. Scoring it as a survivor is what the actual unguarded pipeline
// would do, not an optimistic assumption about a curation UI that isn't
// built.
//
// Usage:
//
//	go run ./cmd/filterenginetune \
//	  -gt /path/to/fiction-author-dataset/data/works.csv \
//	  -snapdir /tmp/bindery-2235-live \
//	  -keep 0 -exclude 0 -clusterKeepWeight 0 -clusterExcludeWeight 0
package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vavallee/bindery/internal/api"
	"github.com/vavallee/bindery/internal/metadata/filterengine"
	"github.com/vavallee/bindery/internal/models"
)

type authorSpec struct{ name, slug, snapFile string }

var authors = []authorSpec{
	{"Andy Weir", "andy-weir", "andy-weir-raw.json"},
	{"Hugh Howey", "hugh-howey", "hugh-howey-raw.json"},
	{"Amanda Hocking", "amanda-hocking", "amanda-hocking-raw.json"},
	{"Veronica Roth", "veronica-roth", "veronica-roth-raw.json"},
	{"James Dashner", "james-dashner", "james-dashner-raw.json"},
	{"Diana Gabaldon", "diana-gabaldon", "diana-gabaldon-raw.json"},
	{"Brandon Sanderson", "brandon-sanderson", "brandon-sanderson-raw.json"},
	{"Rick Riordan", "rick-riordan", "rick-riordan-raw.json"},
	{"Nora Roberts", "nora-roberts", "nora-roberts-raw.json"},
	{"J.D. Robb", "jd-robb", "jd-robb-raw.json"},
	{"J.K. Rowling", "jk-rowling", "jk-rowling-raw.json"},
	{"Robert Galbraith", "robert-galbraith", "robert-galbraith-raw.json"},
	{"Haruki Murakami", "haruki-murakami", "haruki-murakami-raw.json"},
	{"Elena Ferrante", "elena-ferrante", "elena-ferrante-raw.json"},
	{"David Mitchell", "david-mitchell", "david-mitchell-raw.json"},
	{"Robert Jordan", "robert-jordan", "robert-jordan-raw.json"},
	{"J.R.R. Tolkien", "jrr-tolkien", "jrr-tolkien-raw.json"},
	{"R.A. Salvatore", "ra-salvatore", "ra-salvatore-raw.json"},
	{"Terry Brooks", "terry-brooks", "terry-brooks-raw.json"},
	{"James S.A. Corey", "james-sa-corey", "james-sa-corey-raw.json"},
}

// namedFalseNegatives are the 4 real false negatives from the Phase 1
// baseline named in the PR discussion, tracked explicitly per run.
var namedFalseNegatives = []struct{ slug, title string }{
	{"brandon-sanderson", "Sixth of the Dusk"},
	{"brandon-sanderson", "Children of the Nameless"},
	{"brandon-sanderson", "Hyperthief"},
	{"andy-weir", "Randomize"},
}

// namedTrueNegatives are the 4 known-junk records the Phase 1 baseline
// correctly excludes via the empty-language veto alone — the exact
// trade-off risk this experiment has to check does NOT regress.
var namedTrueNegatives = []struct{ slug, title string }{
	{"brandon-sanderson", "Way of Kings Prime"},
	{"andy-weir", "Casey and Andy"},
	{"robert-jordan", "The Strike at Shayol Ghul"},
	{"robert-jordan", "The Further Chronicles of Conan"},
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func loadGroundTruth(csvPath, slug string) map[string]string {
	f, err := os.Open(csvPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open ground truth:", err)
		os.Exit(1)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse ground truth:", err)
		os.Exit(1)
	}
	header := records[0]
	col := map[string]int{}
	for i, h := range header {
		col[h] = i
	}
	out := map[string]string{}
	for _, row := range records[1:] {
		if row[col["author_slug"]] != slug {
			continue
		}
		out[norm(row[col["title"]])] = row[col["work_kind"]]
	}
	return out
}

// effectiveBand collapses REVIEW into KEEP everywhere in this tool's
// metrics — see the package doc for why that is the deliberate, disclosed
// choice this tool makes, not an accident.
func effectiveBand(b filterengine.Band) filterengine.Band {
	if b == filterengine.BandReview {
		return filterengine.BandKeep
	}
	return b
}

func main() {
	keep := flag.Float64("keep", 0, "keep_threshold")
	exclude := flag.Float64("exclude", 0, "exclude_threshold")
	clusterKeepWeight := flag.Float64("clusterKeepWeight", 0, "ClusterEditionCountSignal keep-branch weight (0 disables that branch)")
	clusterExcludeWeight := flag.Float64("clusterExcludeWeight", 0, "ClusterEditionCountSignal exclude-branch weight (0 disables that branch; must be <= 0 to actually exclude)")
	clusterKeepMin := flag.Int("clusterKeepMin", 3, "ClusterEditionCountSignal minimum MaxEditionCount for the keep branch")
	clusterExcludeMax := flag.Int("clusterExcludeMax", 0, "ClusterEditionCountSignal maximum MaxEditionCount for the exclude branch")
	skipPartBooks := flag.Bool("skipPartBooks", true, "enable PartBookSignal (title-only, no extra data needed)")
	skipMissingDate := flag.Bool("skipMissingDate", true, "enable MissingDateSignal (ReleaseDate is present in the refetched snapshots)")
	histogram := flag.Bool("histogram", false, "print the MaxEditionCount-by-ground-truth-class histogram instead of running a confusion matrix")
	gtCSV := flag.String("gt", "", "path to fiction-author-dataset/data/works.csv")
	snapDir := flag.String("snapdir", "/tmp/bindery-2235-live", "directory of cached *-raw.json snapshots")
	flag.Parse()

	if *gtCSV == "" {
		fmt.Fprintln(os.Stderr, "usage: -gt is required")
		os.Exit(1)
	}

	freeSignals, structureSignals, editionSignals := api.FilterEngineSignals()
	var clusterSignal filterengine.Signal
	if *clusterKeepWeight != 0 || *clusterExcludeWeight != 0 {
		clusterSignal = filterengine.NewClusterEditionCountSignal(*clusterKeepWeight, *clusterExcludeWeight, *clusterKeepMin, *clusterExcludeMax)
	}
	allSignals := make([]filterengine.Signal, 0, 9)
	allSignals = append(allSignals, freeSignals...)
	allSignals = append(allSignals, structureSignals...)
	allSignals = append(allSignals, editionSignals...) // self-gated no-ops: SkipMissingISBN=false, MinPages=0 below (no edition data in these snapshots)
	if clusterSignal != nil {
		allSignals = append(allSignals, clusterSignal)
	}

	type row struct {
		name                  string
		gt, matched           int
		tp, fpLabeled, tn, fn int
		unkTotal, unkKeep     int
	}
	var rows []row
	var sumTP, sumFP, sumTN, sumFN, sumGT, sumMatched int
	var sumUnkTotal, sumUnkKeep int
	// histByClass[gtClass][MaxEditionCount] = count, gtClass one of
	// "core"/"exclusion"/"unknown". Bucketed at 0,1,2,3,4-9,10+ in the report.
	histByClass := map[string]map[int]int{"core": {}, "exclusion": {}, "unknown": {}}
	recovered := map[string]bool{}
	regressed := map[string]bool{}

	for _, a := range authors {
		data, err := os.ReadFile(*snapDir + "/" + a.snapFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skip %s: %v\n", a.name, err)
			continue
		}
		// Snapshot schema: {works: [{foreignId, title, language,
		// editionCount, genres, releaseDate}]} — NOT models.Book's own JSON
		// shape. models.Book.EditionCount is json:"-" (transport-only,
		// deliberately excluded from the API's own JSON), so re-marshaling a
		// real models.Book silently drops it — refetch/main.go's whole
		// reason to exist is capturing it (and ReleaseDate) explicitly
		// instead. No Editions data: refetch does not fetch per-work
		// editions (see refetch/main.go's doc for why), so
		// MissingISBNSignal/MinPagesSignal stay structurally inert here via
		// ctx.SkipMissingISBN=false/ctx.MinPages=0 below, not by omitting
		// them from allSignals.
		var raw struct {
			Works []struct {
				ForeignID    string     `json:"foreignId"`
				Title        string     `json:"title"`
				Language     string     `json:"language"`
				EditionCount int        `json:"editionCount"`
				Genres       []string   `json:"genres"`
				ReleaseDate  *time.Time `json:"releaseDate"`
			} `json:"works"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			fmt.Fprintf(os.Stderr, "skip %s: %v\n", a.name, err)
			continue
		}
		snap := struct{ Works []models.Book }{Works: make([]models.Book, 0, len(raw.Works))}
		for _, w := range raw.Works {
			snap.Works = append(snap.Works, models.Book{
				ForeignID: w.ForeignID, Title: w.Title, Language: w.Language,
				EditionCount: w.EditionCount, Genres: w.Genres, ReleaseDate: w.ReleaseDate,
			})
		}

		// Real pipeline code, not reimplemented.
		api.ApplyAuthorMajorityLanguageFallback(snap.Works)
		_, clusterByID := filterengine.BuildClusters(snap.Works)

		fCtx := &filterengine.Context{
			KeepThreshold:    *keep,
			ExcludeThreshold: *exclude,
			AllowedLanguages: []string{"eng"},
			UnknownLangFail:  true,
			SkipPartBooks:    *skipPartBooks,
			SkipMissingDate:  *skipMissingDate,
			// SkipMissingISBN stays false and MinPages stays 0 (both
			// zero-value defaults): no edition data exists in these
			// snapshots, and leaving these off is what keeps
			// MissingISBNSignal/MinPagesSignal's own self-gating a genuine
			// no-op rather than a mass false-exclude (AnyEditionHasISBN(nil)
			// is false, so a naively-enabled SkipMissingISBN would exclude
			// every single candidate).
			NormalizedAuthor: norm(a.name),
		}

		decisionByTitle := map[string]filterengine.Band{}
		clusterMaxECByTitle := map[string]int{}
		for _, b := range snap.Works {
			cl := clusterByID[b.ForeignID]
			c := filterengine.Candidate{Book: &b, Cluster: cl}
			r := filterengine.Decide(c, fCtx, allSignals...)
			decisionByTitle[norm(b.Title)] = effectiveBand(r.Band)
			if cl != nil {
				clusterMaxECByTitle[norm(b.Title)] = cl.MaxEditionCount
			}
		}

		gt := loadGroundTruth(*gtCSV, a.slug)
		var tp, fpLabeled, tn, fn, matched int
		for title, kind := range gt {
			band, ok := decisionByTitle[title]
			if !ok {
				continue
			}
			matched++
			wantKeep := kind == "core"
			gtClass := "exclusion"
			if wantKeep {
				gtClass = "core"
			}
			histByClass[gtClass][bucketEC(clusterMaxECByTitle[title])]++
			switch {
			case wantKeep && band == filterengine.BandKeep:
				tp++
			case wantKeep && band == filterengine.BandExclude:
				fn++
			case !wantKeep && band == filterengine.BandKeep:
				fpLabeled++
			case !wantKeep && band == filterengine.BandExclude:
				tn++
			}
		}

		// Unknown class (JS: pull record with no linked ground-truth row at
		// all) — approximated here by normalized-title absence from gt,
		// consistent with the rest of this tool's matching approach.
		var unkTotal, unkKeep int
		for title, band := range decisionByTitle {
			if _, inGT := gt[title]; inGT {
				continue
			}
			unkTotal++
			histByClass["unknown"][bucketEC(clusterMaxECByTitle[title])]++
			if band == filterengine.BandKeep {
				unkKeep++
			}
		}

		rows = append(rows, row{a.name, len(gt), matched, tp, fpLabeled, tn, fn, unkTotal, unkKeep})
		sumTP += tp
		sumFP += fpLabeled
		sumTN += tn
		sumFN += fn
		sumGT += len(gt)
		sumMatched += matched
		sumUnkTotal += unkTotal
		sumUnkKeep += unkKeep

		for _, nfn := range namedFalseNegatives {
			if nfn.slug != a.slug {
				continue
			}
			if band, ok := decisionByTitle[norm(nfn.title)]; ok && band == filterengine.BandKeep {
				recovered[nfn.slug+"|"+nfn.title] = true
			}
		}
		for _, ntn := range namedTrueNegatives {
			if ntn.slug != a.slug {
				continue
			}
			if band, ok := decisionByTitle[norm(ntn.title)]; ok && band == filterengine.BandKeep {
				regressed[ntn.slug+"|"+ntn.title] = true
			}
		}
	}

	if *histogram {
		printHistogram(histByClass)
		return
	}

	fmt.Printf("=== Config: keep=%.0f exclude=%.0f clusterKeepWeight=%.0f clusterExcludeWeight=%.0f clusterKeepMin=%d clusterExcludeMax=%d skipPartBooks=%v skipMissingDate=%v ===\n",
		*keep, *exclude, *clusterKeepWeight, *clusterExcludeWeight, *clusterKeepMin, *clusterExcludeMax, *skipPartBooks, *skipMissingDate)
	fmt.Printf("%-20s %6s %6s %5s %5s %5s %5s %6s %6s\n", "author", "GT", "match", "TP", "FP", "TN", "FN", "unkTot", "unkKp")
	for _, r := range rows {
		fmt.Printf("%-20s %6d %6d %5d %5d %5d %5d %6d %6d\n", r.name, r.gt, r.matched, r.tp, r.fpLabeled, r.tn, r.fn, r.unkTotal, r.unkKeep)
	}
	fmt.Printf("%-20s %6d %6d %5d %5d %5d %5d %6d %6d\n", "SUM", sumGT, sumMatched, sumTP, sumFP, sumTN, sumFN, sumUnkTotal, sumUnkKeep)

	fmt.Println("\n--- Metrics (REVIEW treated as KEEP throughout — see this tool's package doc) ---")
	if sumTP+sumFN > 0 {
		fmt.Printf("recall           (tp/(tp+fn))                         = %d/%d = %.1f%%\n", sumTP, sumTP+sumFN, 100*float64(sumTP)/float64(sumTP+sumFN))
	}
	if sumTP+sumFP > 0 {
		fmt.Printf("precisionLenient (tp/(tp+fpLabeled))                  = %d/%d = %.1f%%\n", sumTP, sumTP+sumFP, 100*float64(sumTP)/float64(sumTP+sumFP))
	}
	if sumTP+sumFP+sumUnkKeep > 0 {
		fmt.Printf("precisionStrict  (tp/(tp+fpLabeled+fpUnknown))        = %d/%d = %.1f%%\n", sumTP, sumTP+sumFP+sumUnkKeep, 100*float64(sumTP)/float64(sumTP+sumFP+sumUnkKeep))
	}
	if sumUnkTotal > 0 {
		fmt.Printf("noiseReduction   ((unkTotal-unkKeep)/unkTotal)        = %d/%d = %.1f%%\n", sumUnkTotal-sumUnkKeep, sumUnkTotal, 100*float64(sumUnkTotal-sumUnkKeep)/float64(sumUnkTotal))
	}

	fmt.Println("\n--- Named false negatives (Phase 1 baseline) — recovered? ---")
	for _, nfn := range namedFalseNegatives {
		status := "still EXCLUDED"
		if recovered[nfn.slug+"|"+nfn.title] {
			status = "RECOVERED (KEEP or REVIEW)"
		}
		fmt.Printf("  %-20s %-30s %s\n", nfn.slug, nfn.title, status)
	}

	fmt.Println("\n--- Named true negatives (known junk) — still correctly excluded? ---")
	anyRegression := false
	for _, ntn := range namedTrueNegatives {
		status := "still correctly EXCLUDED"
		if regressed[ntn.slug+"|"+ntn.title] {
			status = "*** REGRESSION: now KEPT/REVIEW ***"
			anyRegression = true
		}
		fmt.Printf("  %-20s %-30s %s\n", ntn.slug, ntn.title, status)
	}
	if anyRegression {
		fmt.Println("\n*** WARNING: this configuration lets known junk back in. ***")
	}
}

func bucketEC(ec int) int {
	switch {
	case ec == 0:
		return 0
	case ec == 1:
		return 1
	case ec == 2:
		return 2
	case ec >= 3 && ec <= 9:
		return 3
	default:
		return 10
	}
}

func printHistogram(hist map[string]map[int]int) {
	buckets := []int{0, 1, 2, 3, 10}
	labels := map[int]string{0: "0", 1: "1", 2: "2", 3: "3-9", 10: "10+"}
	fmt.Println("=== MaxEditionCount histogram by ground-truth class (matched-by-title records only) ===")
	fmt.Printf("%-12s", "class")
	for _, b := range buckets {
		fmt.Printf("%8s", labels[b])
	}
	fmt.Printf("%8s\n", "total")
	for _, class := range []string{"core", "exclusion", "unknown"} {
		total := 0
		for _, b := range buckets {
			total += hist[class][b]
		}
		fmt.Printf("%-12s", class)
		for _, b := range buckets {
			pct := 0.0
			if total > 0 {
				pct = 100 * float64(hist[class][b]) / float64(total)
			}
			fmt.Printf("%7.1f%%", pct)
		}
		fmt.Printf("%8d\n", total)
	}
}
