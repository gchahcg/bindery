// Command filterenginesearch is an OFFLINE, no-network, no-LLM grid search
// over the #2235 Phase 2 configuration space (experiment/2235-phase2-tuning
// only — never part of the Phase 1 PR). It reuses cmd/filterenginetune's
// exact real-pipeline evaluation (api.FilterEngineSignals,
// api.ApplyAuthorMajorityLanguageFallback, filterengine.BuildClusters,
// filterengine.Decide, ClusterEditionCountSignal) plus the four
// network-independent aggregator prune stages exposed by
// metadata.PruneAuthorWorkStagesOffline, and searches many configurations in
// one process instead of one CLI invocation per configuration.
//
// Goal (per the user's stated objective): find configurations where BOTH
// recall and precisionLenient clear 90% (the target) or at minimum 85% (the
// floor) — not a single "best" config, since recall and precision trade off
// against each other and a real choice depends on which side of that
// trade-off matters more to a given library.
//
// Usage:
//
//	go run ./cmd/filterenginesearch \
//	  -gt /path/to/fiction-author-dataset/data/works.csv \
//	  -snapdir /tmp/bindery-2235-live
//
// Runs entirely offline against already-cached snapshots; takes well under a
// minute even for a large grid, since each configuration is a handful of
// in-memory passes over ~5,000 cached records, no I/O beyond the initial
// snapshot load.
package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/vavallee/bindery/internal/api"
	"github.com/vavallee/bindery/internal/metadata"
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

var namedFalseNegatives = []struct{ slug, title string }{
	{"brandon-sanderson", "Sixth of the Dusk"},
	{"brandon-sanderson", "Children of the Nameless"},
	{"brandon-sanderson", "Hyperthief"},
	{"andy-weir", "Randomize"},
}

var namedTrueNegatives = []struct{ slug, title string }{
	{"brandon-sanderson", "Way of Kings Prime"},
	{"andy-weir", "Casey and Andy"},
	{"robert-jordan", "The Strike at Shayol Ghul"},
	{"robert-jordan", "The Further Chronicles of Conan"},
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

type snapshot struct {
	author models.Author
	works  []models.Book
}

func loadSnapshots(snapDir string) []snapshot {
	var out []snapshot
	for _, a := range authors {
		data, err := os.ReadFile(snapDir + "/" + a.snapFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skip %s: %v\n", a.name, err)
			continue
		}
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
		works := make([]models.Book, 0, len(raw.Works))
		for _, w := range raw.Works {
			works = append(works, models.Book{
				ForeignID: w.ForeignID, Title: w.Title, Language: w.Language,
				EditionCount: w.EditionCount, Genres: w.Genres, ReleaseDate: w.ReleaseDate,
			})
		}
		out = append(out, snapshot{
			author: models.Author{Name: a.name, SortName: a.name},
			works:  works,
		})
	}
	return out
}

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

func effectiveBand(b filterengine.Band) filterengine.Band {
	if b == filterengine.BandReview {
		return filterengine.BandKeep
	}
	return b
}

// extraPreset selects which of the three spec/bindery.md §5 signals found
// missing by the audit (NonLatinScriptSignal, ThinCatalogSignal,
// LexicalForeignSignal) are active, and at what weight — see
// buildExtraSignals. Modeled as a small named set of presets rather than a
// full weight cross-product: each of the three signals independently
// multiplying the existing 240-point grid would produce an unreviewable
// number of configs for very little extra insight, since the point of
// tonight's search is "do any of these close the gap", not fine weight
// tuning of signals that may not help at all.
type extraPreset int

const (
	extraNone extraPreset = iota
	extraNonLatinOnly
	extraThinCatalogAndLexical
	extraAllModerate
	extraAllStrong
)

func (p extraPreset) label() string {
	switch p {
	case extraNonLatinOnly:
		return "extra=nonLatinOnly"
	case extraThinCatalogAndLexical:
		return "extra=thinCat+lexical"
	case extraAllModerate:
		return "extra=allModerate"
	case extraAllStrong:
		return "extra=allStrong"
	default:
		return "extra=none"
	}
}

// buildExtraSignals returns the spec-derived signals active for a given
// preset. Weights are spec-referenced: §5 explicitly calls the non-Latin
// script check the most confident of the three (title glyphs settle it
// outright, no corroboration needed) and thin-catalog/lexical-foreign
// "weak" corroborating signals, hence moderate/strong weight pairs that keep
// the latter two well short of veto strength even in the "strong" preset.
func buildExtraSignals(p extraPreset) []filterengine.Signal {
	switch p {
	case extraNonLatinOnly:
		return []filterengine.Signal{filterengine.NewNonLatinScriptSignal(-500, 2)}
	case extraThinCatalogAndLexical:
		return []filterengine.Signal{
			filterengine.NewThinCatalogSignal(-300, 1, 2),
			filterengine.NewLexicalForeignSignal(-200),
		}
	case extraAllModerate:
		return []filterengine.Signal{
			filterengine.NewNonLatinScriptSignal(-500, 2),
			filterengine.NewThinCatalogSignal(-300, 1, 2),
			filterengine.NewLexicalForeignSignal(-200),
		}
	case extraAllStrong:
		return []filterengine.Signal{
			filterengine.NewNonLatinScriptSignal(-1000, 2),
			filterengine.NewThinCatalogSignal(-600, 1, 2),
			filterengine.NewLexicalForeignSignal(-400),
		}
	default:
		return nil
	}
}

// config is one point in the search grid.
type config struct {
	applyPrune           bool
	skipPartBooks        bool
	excludeThreshold     float64
	clusterKeepWeight    float64
	clusterKeepMin       int
	clusterExcludeWeight float64
	clusterExcludeMax    int
	extra                extraPreset
}

func (c config) label() string {
	return fmt.Sprintf("prune=%-5v partbook=%-5v exclude=%-6.0f keep(w=%.0f,min=%d) excl(w=%.0f,max=%d) %s",
		c.applyPrune, c.skipPartBooks, c.excludeThreshold, c.clusterKeepWeight, c.clusterKeepMin, c.clusterExcludeWeight, c.clusterExcludeMax, c.extra.label())
}

type authorRow struct {
	name           string
	gt, matched    int
	tp, fp, tn, fn int
}

type result struct {
	cfg                        config
	tp, fp, tn, fn             int
	recall, precision          float64
	recoveredCount             int
	anyRegression              bool
	meetsObjective, meetsFloor bool
	perAuthor                  []authorRow
}

func evaluate(cfg config, gtCSV string, snaps []snapshot) result {
	freeSignals, structureSignals, editionSignals := api.FilterEngineSignals()
	var clusterSignal filterengine.Signal
	if cfg.clusterKeepWeight != 0 || cfg.clusterExcludeWeight != 0 {
		clusterSignal = filterengine.NewClusterEditionCountSignal(cfg.clusterKeepWeight, cfg.clusterExcludeWeight, cfg.clusterKeepMin, cfg.clusterExcludeMax)
	}
	allSignals := make([]filterengine.Signal, 0, 12)
	allSignals = append(allSignals, freeSignals...)
	allSignals = append(allSignals, structureSignals...)
	allSignals = append(allSignals, editionSignals...)
	if clusterSignal != nil {
		allSignals = append(allSignals, clusterSignal)
	}
	allSignals = append(allSignals, buildExtraSignals(cfg.extra)...)

	var sumTP, sumFP, sumTN, sumFN int
	var r0 result
	recovered := map[string]bool{}
	regressed := map[string]bool{}

	for i, snap := range snaps {
		a := authors[i]
		works := make([]models.Book, len(snap.works))
		copy(works, snap.works)

		api.ApplyAuthorMajorityLanguageFallback(works)
		if cfg.applyPrune {
			works = metadata.PruneAuthorWorkStagesOffline(works, snap.author)
		}
		_, clusterByID := filterengine.BuildClusters(works)

		fCtx := &filterengine.Context{
			ExcludeThreshold: cfg.excludeThreshold,
			AllowedLanguages: []string{"eng"},
			UnknownLangFail:  true,
			SkipPartBooks:    cfg.skipPartBooks,
			SkipMissingDate:  false, // see cmd/filterenginetune's README: 53% of the corpus has no date at all, never worth enabling for a recall-protective goal
			NormalizedAuthor: norm(a.name),
		}

		decisionByTitle := map[string]filterengine.Band{}
		for _, b := range works {
			cl := clusterByID[b.ForeignID]
			c := filterengine.Candidate{Book: &b, Cluster: cl}
			r := filterengine.Decide(c, fCtx, allSignals...)
			decisionByTitle[norm(b.Title)] = effectiveBand(r.Band)
		}

		gt := loadGroundTruth(gtCSV, a.slug)
		var aTP, aFP, aTN, aFN, aMatched int
		for title, kind := range gt {
			band, ok := decisionByTitle[title]
			if !ok {
				continue
			}
			aMatched++
			wantKeep := kind == "core"
			switch {
			case wantKeep && band == filterengine.BandKeep:
				sumTP++
				aTP++
			case wantKeep && band == filterengine.BandExclude:
				sumFN++
				aFN++
			case !wantKeep && band == filterengine.BandKeep:
				sumFP++
				aFP++
			case !wantKeep && band == filterengine.BandExclude:
				sumTN++
				aTN++
			}
		}
		r0.perAuthor = append(r0.perAuthor, authorRow{a.name, len(gt), aMatched, aTP, aFP, aTN, aFN})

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

	r := result{cfg: cfg, tp: sumTP, fp: sumFP, tn: sumTN, fn: sumFN, perAuthor: r0.perAuthor}
	if sumTP+sumFN > 0 {
		r.recall = 100 * float64(sumTP) / float64(sumTP+sumFN)
	}
	if sumTP+sumFP > 0 {
		r.precision = 100 * float64(sumTP) / float64(sumTP+sumFP)
	}
	r.recoveredCount = len(recovered)
	r.anyRegression = len(regressed) > 0
	r.meetsObjective = r.recall >= 90 && r.precision >= 90 && !r.anyRegression
	r.meetsFloor = r.recall >= 85 && r.precision >= 85 && !r.anyRegression
	return r
}

func buildGrid() []config {
	var grid []config
	for _, prune := range []bool{false, true} {
		for _, partbook := range []bool{false, true} {
			for _, exclThresh := range []float64{0, -250, -500, -750, -1000, -1500} {
				// Cluster off, keep-only, exclude-only, and bidirectional —
				// crossed with a few weight/threshold strengths each.
				clusterConfigs := []struct {
					kw, ew   float64
					kmin, em int
				}{
					{0, 0, 3, 0},       // cluster off
					{200, 0, 3, 0},     // keep-only, weaker
					{300, 0, 3, 0},     // keep-only, standard
					{500, 0, 2, 0},     // keep-only, looser gate
					{0, -300, 3, 0},    // exclude-only, partial weight
					{0, -600, 3, 0},    // exclude-only, mid weight
					{0, -1000, 3, 0},   // exclude-only, full veto
					{0, -1000, 3, 1},   // exclude-only, full veto, wider
					{300, -300, 3, 0},  // bidirectional, partial exclude
					{300, -1000, 3, 0}, // bidirectional, full exclude
				}
				for _, cc := range clusterConfigs {
					for _, extra := range []extraPreset{extraNone, extraNonLatinOnly, extraThinCatalogAndLexical, extraAllModerate, extraAllStrong} {
						grid = append(grid, config{
							applyPrune: prune, skipPartBooks: partbook, excludeThreshold: exclThresh,
							clusterKeepWeight: cc.kw, clusterKeepMin: cc.kmin,
							clusterExcludeWeight: cc.ew, clusterExcludeMax: cc.em,
							extra: extra,
						})
					}
				}
			}
		}
	}
	return grid
}

func main() {
	gtCSV := flag.String("gt", "", "path to fiction-author-dataset/data/works.csv")
	snapDir := flag.String("snapdir", "/tmp/bindery-2235-live", "directory of cached *-raw.json snapshots")
	top := flag.Int("top", 15, "how many top results to print per section")
	detail := flag.Bool("detail", false, "print the per-author breakdown for one exact configuration instead of running the grid search")
	prune := flag.Bool("prune", false, "(-detail only) apply the offline aggregator prune stages")
	partbook := flag.Bool("partbook", false, "(-detail only) enable PartBookSignal")
	exclude := flag.Float64("exclude", 0, "(-detail only) exclude_threshold")
	clusterKeepWeight := flag.Float64("clusterKeepWeight", 0, "(-detail only) ClusterEditionCountSignal keep-branch weight")
	clusterKeepMin := flag.Int("clusterKeepMin", 3, "(-detail only) ClusterEditionCountSignal keep-branch minimum edition count")
	clusterExcludeWeight := flag.Float64("clusterExcludeWeight", 0, "(-detail only) ClusterEditionCountSignal exclude-branch weight")
	clusterExcludeMax := flag.Int("clusterExcludeMax", 0, "(-detail only) ClusterEditionCountSignal exclude-branch maximum edition count")
	extraFlag := flag.Int("extra", 0, "(-detail only) extraPreset: 0=none 1=nonLatinOnly 2=thinCat+lexical 3=allModerate 4=allStrong")
	flag.Parse()
	if *gtCSV == "" {
		fmt.Fprintln(os.Stderr, "usage: -gt is required")
		os.Exit(1)
	}

	snaps := loadSnapshots(*snapDir)

	if *detail {
		cfg := config{
			applyPrune: *prune, skipPartBooks: *partbook, excludeThreshold: *exclude,
			clusterKeepWeight: *clusterKeepWeight, clusterKeepMin: *clusterKeepMin,
			clusterExcludeWeight: *clusterExcludeWeight, clusterExcludeMax: *clusterExcludeMax,
			extra: extraPreset(*extraFlag),
		}
		r := evaluate(cfg, *gtCSV, snaps)
		fmt.Printf("=== %s ===\n", cfg.label())
		fmt.Printf("%-20s %6s %6s %5s %5s %5s %5s %8s %8s\n", "author", "GT", "match", "TP", "FP", "TN", "FN", "recall", "precision")
		for _, ar := range r.perAuthor {
			recall, precision := 0.0, 0.0
			if ar.tp+ar.fn > 0 {
				recall = 100 * float64(ar.tp) / float64(ar.tp+ar.fn)
			}
			if ar.tp+ar.fp > 0 {
				precision = 100 * float64(ar.tp) / float64(ar.tp+ar.fp)
			}
			fmt.Printf("%-20s %6d %6d %5d %5d %5d %5d %7.1f%% %7.1f%%\n", ar.name, ar.gt, ar.matched, ar.tp, ar.fp, ar.tn, ar.fn, recall, precision)
		}
		fmt.Printf("%-20s %6s %6s %5d %5d %5d %5d %7.1f%% %7.1f%%\n", "SUM", "", "", r.tp, r.fp, r.tn, r.fn, r.recall, r.precision)
		return
	}

	grid := buildGrid()
	fmt.Fprintf(os.Stderr, "searching %d configurations across %d authors...\n", len(grid), len(snaps))

	results := make([]result, 0, len(grid))
	for _, cfg := range grid {
		results = append(results, evaluate(cfg, *gtCSV, snaps))
	}

	var objective, floor []result
	for _, r := range results {
		if r.meetsObjective {
			objective = append(objective, r)
		}
		if r.meetsFloor {
			floor = append(floor, r)
		}
	}

	// Rank by min(recall, precision) descending — the configuration doing
	// best on its WORSE metric is the most balanced, not just whichever
	// metric happened to be pushed hardest.
	rankByBalance := func(rs []result) {
		sort.Slice(rs, func(i, j int) bool {
			mi, mj := minF(rs[i].recall, rs[i].precision), minF(rs[j].recall, rs[j].precision)
			return mi > mj
		})
	}
	rankByBalance(objective)
	rankByBalance(floor)
	rankByBalance(results)

	fmt.Printf("\n=== Configurations meeting the OBJECTIVE (recall>=90%% AND precision>=90%%, no known-junk regression) ===\n")
	if len(objective) == 0 {
		fmt.Println("(none found in this grid)")
	}
	printResults(objective, *top)

	fmt.Printf("\n=== Configurations meeting the FLOOR (recall>=85%% AND precision>=85%%, no known-junk regression) ===\n")
	if len(floor) == 0 {
		fmt.Println("(none found in this grid)")
	}
	printResults(floor, *top)

	fmt.Printf("\n=== Best %d overall by balance (min(recall,precision)), regardless of threshold ===\n", *top)
	printResults(results, *top)
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func printResults(rs []result, top int) {
	for i, r := range rs {
		if i >= top {
			fmt.Printf("... (%d more)\n", len(rs)-top)
			break
		}
		reg := ""
		if r.anyRegression {
			reg = "  *** REGRESSION ***"
		}
		fmt.Printf("recall=%5.1f%% precision=%5.1f%% recovered=%d/4%s  |  %s\n",
			r.recall, r.precision, r.recoveredCount, reg, r.cfg.label())
	}
}
