// Command liveaugmentcheck is a one-off, live-data check of the two
// augmentation sources named in fiction-author-dataset's own build docs:
// Hardcover (measured there at +3.5pp precision via compilation flags) and
// Google Books targeted per-title language lookup (measured there at ~50%
// yield on real hard cases). Reads credentials ONLY from environment
// variables (GOOGLE_BOOKS_API_KEY, HARDCOVER_TOKEN) — never hardcoded, never
// written to disk. Not part of any PR; #2235 Phase 2 exploration only.
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vavallee/bindery/internal/indexer"
	"github.com/vavallee/bindery/internal/metadata/googlebooks"
	"github.com/vavallee/bindery/internal/metadata/hardcover"
)

// mergeKey is authorWorkMergeKey (aggregator_author_works.go:663) — the real
// cross-provider "same work, different title string" key already used in
// production to merge OpenLibrary/Hardcover/etc. works for one author.
// Duplicated here only because that function is unexported; the logic
// itself is not reimplemented, just copied verbatim (it is exactly
// indexer.CanonicalDedupKey with a lowercase-trim fallback for the empty
// case, per that function's own doc comment).
func mergeKey(title string) string {
	if key := indexer.CanonicalDedupKey(title); key != "" {
		return key
	}
	return norm(title)
}

type authorSpec struct{ name, slug, snapFile, hcName string }

// hardcoverName returns the name to query Hardcover's author-works-by-name
// search with. Defaults to name, except for the two authors confirmed to
// need it: Hardcover's search is sensitive to compact-initials spacing the
// same way OpenLibrary's author search was found to be earlier in this
// investigation ("J.K. Rowling" vs "J. K. Rowling") — "R.A. Salvatore" and
// "James S.A. Corey" both resolved zero works; "R. A. Salvatore" and
// "James S. A. Corey" resolved 397 and 47 respectively. Verified live,
// 2026-09.
func (a authorSpec) hardcoverName() string {
	if a.hcName != "" {
		return a.hcName
	}
	return a.name
}

var authors = []authorSpec{
	{"Andy Weir", "andy-weir", "andy-weir-raw.json", ""},
	{"Hugh Howey", "hugh-howey", "hugh-howey-raw.json", ""},
	{"Amanda Hocking", "amanda-hocking", "amanda-hocking-raw.json", ""},
	{"Veronica Roth", "veronica-roth", "veronica-roth-raw.json", ""},
	{"James Dashner", "james-dashner", "james-dashner-raw.json", ""},
	{"Diana Gabaldon", "diana-gabaldon", "diana-gabaldon-raw.json", ""},
	{"Brandon Sanderson", "brandon-sanderson", "brandon-sanderson-raw.json", ""},
	{"Rick Riordan", "rick-riordan", "rick-riordan-raw.json", ""},
	{"Nora Roberts", "nora-roberts", "nora-roberts-raw.json", ""},
	{"J.D. Robb", "jd-robb", "jd-robb-raw.json", ""},
	{"J.K. Rowling", "jk-rowling", "jk-rowling-raw.json", ""},
	{"Robert Galbraith", "robert-galbraith", "robert-galbraith-raw.json", ""},
	{"Haruki Murakami", "haruki-murakami", "haruki-murakami-raw.json", ""},
	{"Elena Ferrante", "elena-ferrante", "elena-ferrante-raw.json", ""},
	{"David Mitchell", "david-mitchell", "david-mitchell-raw.json", ""},
	{"Robert Jordan", "robert-jordan", "robert-jordan-raw.json", ""},
	{"J.R.R. Tolkien", "jrr-tolkien", "jrr-tolkien-raw.json", ""},
	{"R.A. Salvatore", "ra-salvatore", "ra-salvatore-raw.json", "R. A. Salvatore"},
	{"Terry Brooks", "terry-brooks", "terry-brooks-raw.json", ""},
	{"James S.A. Corey", "james-sa-corey", "james-sa-corey-raw.json", "James S. A. Corey"},
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

type work struct {
	title, language string
}

func loadSnapshot(dir, file string) []work {
	data, err := os.ReadFile(dir + "/" + file)
	if err != nil {
		return nil
	}
	var raw struct {
		Works []struct {
			Title    string `json:"title"`
			Language string `json:"language"`
		} `json:"works"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	out := make([]work, len(raw.Works))
	for i, w := range raw.Works {
		out[i] = work{w.Title, w.Language}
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
	records, _ := csv.NewReader(f).ReadAll()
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

func main() {
	mode := flag.String("mode", "", "googlebooks | hardcover")
	gtCSV := flag.String("gt", "", "path to fiction-author-dataset/data/works.csv")
	snapDir := flag.String("snapdir", "/tmp/bindery-2235-live", "directory of cached *-raw.json snapshots")
	limit := flag.Int("limit", 0, "cap the number of live requests (0 = no cap)")
	flag.Parse()
	if *gtCSV == "" || *mode == "" {
		fmt.Fprintln(os.Stderr, "usage: -mode=googlebooks|hardcover -gt <path>")
		os.Exit(1)
	}
	ctx := context.Background()

	switch *mode {
	case "googlebooks":
		runGoogleBooks(ctx, *gtCSV, *snapDir, *limit)
	case "debugtitles":
		debugTitles(ctx, *gtCSV, *snapDir, "Nora Roberts", "nora-roberts") // pass any authorSpec.name/slug pair here to inspect
	case "hardcover":
		runHardcover(ctx, *gtCSV, *snapDir, *limit)
	default:
		fmt.Fprintln(os.Stderr, "unknown -mode:", *mode)
		os.Exit(1)
	}
}

// runGoogleBooks: for every real (ground-truth "core") work with an empty
// language field — the exact false-negative shape this whole investigation
// started from — do a targeted intitle:+inauthor: lookup with exact-title
// verification, matching fiction-author-dataset's own validated methodology
// (ARCHITECTURE.md: ~50% yield, "returning nothing rather than a wrong
// answer on ambiguous ones").
func runGoogleBooks(ctx context.Context, gtCSV, snapDir string, limit int) {
	key := os.Getenv("GOOGLE_BOOKS_API_KEY")
	if key == "" {
		fmt.Fprintln(os.Stderr, "GOOGLE_BOOKS_API_KEY not set")
		os.Exit(1)
	}
	client := googlebooks.New(key)

	type candidate struct{ authorName, title string }
	var candidates []candidate
	for _, a := range authors {
		works := loadSnapshot(snapDir, a.snapFile)
		gt := loadGroundTruth(gtCSV, a.slug)
		for _, w := range works {
			if w.language != "" {
				continue
			}
			if kind, ok := gt[norm(w.title)]; ok && kind == "core" {
				candidates = append(candidates, candidate{a.name, w.title})
			}
		}
	}
	fmt.Printf("found %d real (core) empty-language candidates across all 20 authors\n", len(candidates))
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	fmt.Printf("querying %d of them live against Google Books...\n\n", len(candidates))

	resolved, ambiguous, notFound, wrongLang := 0, 0, 0, 0
	for _, c := range candidates {
		q := fmt.Sprintf(`intitle:%q inauthor:%q`, c.title, c.authorName)
		books, err := client.SearchBooks(ctx, q)
		if err != nil {
			fmt.Printf("  ERROR  %-25s %-45s %v\n", c.authorName, c.title, err)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		// Exact-title verification: only trust a result whose title matches
		// closely, per the dataset's own "verified, not just first result"
		// discipline.
		match := 0
		var lang string
		for _, b := range books {
			if norm(b.Title) == norm(c.title) {
				match++
				lang = b.Language
			}
		}
		switch {
		case match == 0:
			notFound++
			fmt.Printf("  NOTFOUND   %-25s %-45s (0 exact-title matches of %d results)\n", c.authorName, c.title, len(books))
		case match > 1:
			ambiguous++
			fmt.Printf("  AMBIGUOUS  %-25s %-45s (%d exact-title matches, refusing to guess)\n", c.authorName, c.title, match)
		case lang != "" && (lang == "en" || lang == "eng"):
			resolved++
			fmt.Printf("  RESOLVED   %-25s %-45s -> %s\n", c.authorName, c.title, lang)
		case lang != "":
			wrongLang++
			fmt.Printf("  NONENGLISH %-25s %-45s -> %s (would need review, not auto-KEEP)\n", c.authorName, c.title, lang)
		default:
			notFound++
			fmt.Printf("  NOLANG     %-25s %-45s (matched but Google Books also has no language)\n", c.authorName, c.title)
		}
		time.Sleep(200 * time.Millisecond) // be a polite citizen of a real, keyed quota
	}

	total := len(candidates)
	fmt.Printf("\n=== Google Books targeted lookup results ===\n")
	fmt.Printf("resolved as English : %d/%d (%.1f%%)\n", resolved, total, pct(resolved, total))
	fmt.Printf("resolved non-English: %d/%d (%.1f%%)\n", wrongLang, total, pct(wrongLang, total))
	fmt.Printf("ambiguous (skipped)  : %d/%d (%.1f%%)\n", ambiguous, total, pct(ambiguous, total))
	fmt.Printf("not found            : %d/%d (%.1f%%)\n", notFound, total, pct(notFound, total))
}

// runHardcover: for every author, fetch Hardcover's own work list and flag
// which of Bindery's current false positives (real junk that gets KEPT
// today, at the plain stock baseline) Hardcover's IsCompilation flag would
// have caught — the exact mechanism fiction-author-dataset's own build
// measured at +3.5pp precision.
func runHardcover(ctx context.Context, gtCSV, snapDir string, limit int) {
	token := os.Getenv("HARDCOVER_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "HARDCOVER_TOKEN not set")
		os.Exit(1)
	}
	client := hardcover.NewAuthenticated(token)

	var totalFP, caughtByCompilation int
	var totalHCWorks, totalHCCompilations int
	n := 0
	for _, a := range authors {
		if limit > 0 && n >= limit {
			break
		}
		n++
		works := loadSnapshot(snapDir, a.snapFile)
		gt := loadGroundTruth(gtCSV, a.slug)

		// Current false positives at the plain stock baseline: ground truth
		// says "exclusion", and nothing in the plain baseline signal set
		// (empty-language veto is the only thing that could have caught it,
		// and it didn't because the title has a language or isn't the empty
		// case) would exclude it today. Keyed by mergeKey, not plain norm():
		// this set gets cross-referenced against Hardcover's own title
		// strings below, which is exactly the cross-provider "same work,
		// different title string" problem authorWorkMergeKey
		// (aggregator_author_works.go:663, = indexer.CanonicalDedupKey with
		// a lowercase-trim fallback) already exists to solve in production
		// — no need for a second, worse implementation here.
		fpTitles := map[string]bool{}
		for _, w := range works {
			if kind, ok := gt[norm(w.title)]; ok && kind != "core" {
				fpTitles[mergeKey(w.title)] = true
			}
		}

		hcWorks, err := client.GetAuthorWorksByName(ctx, a.hardcoverName())
		if err != nil {
			fmt.Printf("  ERROR fetching %s from Hardcover: %v\n", a.name, err)
			continue
		}
		compilationTitles := map[string]bool{}
		for _, b := range hcWorks {
			totalHCWorks++
			if b.IsCompilation {
				totalHCCompilations++
				compilationTitles[mergeKey(b.Title)] = true
			}
		}

		authorFP, authorCaught := 0, 0
		for t := range fpTitles {
			totalFP++
			authorFP++
			if compilationTitles[t] {
				caughtByCompilation++
				authorCaught++
			}
		}
		fmt.Printf("%-20s hardcover_works=%-5d hardcover_compilations=%-4d local_FP=%-4d caught_by_compilation_flag=%d\n",
			a.name, len(hcWorks), len(compilationTitles), authorFP, authorCaught)
		time.Sleep(300 * time.Millisecond)
	}

	fmt.Printf("\n=== Hardcover compilation-flag cross-check ===\n")
	fmt.Printf("Hardcover works fetched: %d, of which flagged IsCompilation: %d\n", totalHCWorks, totalHCCompilations)
	fmt.Printf("Local false positives (junk kept at stock baseline): %d\n", totalFP)
	fmt.Printf("Of those, caught by Hardcover's compilation flag: %d (%.1f%%)\n", caughtByCompilation, pct(caughtByCompilation, totalFP))
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

func debugTitles(ctx context.Context, gtCSV, snapDir, authorName, slug string) {
	token := os.Getenv("HARDCOVER_TOKEN")
	client := hardcover.NewAuthenticated(token)
	hcWorks, err := client.GetAuthorWorksByName(ctx, authorName)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Printf("=== Hardcover compilation titles for %s (of %d works) ===\n", authorName, len(hcWorks))
	for _, b := range hcWorks {
		if b.IsCompilation {
			fmt.Printf("  COMPILATION: %q\n", b.Title)
		}
	}
	works := loadSnapshot(snapDir, slug+"-raw.json")
	gt := loadGroundTruth(gtCSV, slug)
	fmt.Printf("\n=== Local false-positive (junk-kept) titles for %s ===\n", authorName)
	i := 0
	for _, w := range works {
		if kind, ok := gt[norm(w.title)]; ok && kind != "core" {
			fmt.Printf("  FP: %q\n", w.title)
			i++
			if i > 25 {
				fmt.Println("  ... (truncated)")
				break
			}
		}
	}
}
