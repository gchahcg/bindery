// Throwaway one-off: re-fetches all 20 authors live, preserving
// EditionCount and ReleaseDate explicitly (models.Book.EditionCount is
// json:"-", so a plain models.Book marshal silently drops it; ReleaseDate
// round-trips fine on models.Book but earlier snapshots predate this tool
// capturing it at all). Not meant to be reused; delete after running once.
//
// Does NOT fetch per-work Editions (ISBN, page count) — that requires one
// GetEditions call per work, and the live corpus here is ~3,900 raw records
// across 20 authors; at OpenLibrary's real per-request latency that is a
// different order of magnitude of live-fetch time than this tool's existing
// scope. MissingISBNSignal and MinPagesSignal are still wired into
// cmd/filterenginetune's evaluation (the real 8-signal registry, unmodified)
// but stay structurally inert against this snapshot: every candidate's
// Editions is nil, which both signals' own docs already define as "lookup
// not attempted, do not enforce" — the same semantics fetchAuthorBooks
// itself gives a failed live lookup. Disclosed, not hidden.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/vavallee/bindery/internal/metadata/openlibrary"
)

type bookSnapshot struct {
	ForeignID    string     `json:"foreignId"`
	Title        string     `json:"title"`
	Language     string     `json:"language"`
	EditionCount int        `json:"editionCount"`
	Genres       []string   `json:"genres"`
	ReleaseDate  *time.Time `json:"releaseDate"`
}

var authors = []struct{ name, slug string }{
	{"Andy Weir", "andy-weir"}, {"Hugh Howey", "hugh-howey"}, {"Amanda Hocking", "amanda-hocking"},
	{"Veronica Roth", "veronica-roth"}, {"James Dashner", "james-dashner"}, {"Diana Gabaldon", "diana-gabaldon"},
	{"Brandon Sanderson", "brandon-sanderson"}, {"Rick Riordan", "rick-riordan"}, {"Nora Roberts", "nora-roberts"},
	{"J.D. Robb", "jd-robb"}, {"J.K. Rowling", "jk-rowling"}, {"Robert Galbraith", "robert-galbraith"},
	{"Haruki Murakami", "haruki-murakami"}, {"Elena Ferrante", "elena-ferrante"}, {"David Mitchell", "david-mitchell"},
	{"Robert Jordan", "robert-jordan"}, {"J.R.R. Tolkien", "jrr-tolkien"}, {"R.A. Salvatore", "ra-salvatore"},
	{"Terry Brooks", "terry-brooks"}, {"James S.A. Corey", "james-sa-corey"},
}

// Known-correct OLIDs for the two identity-ambiguous authors (established
// earlier this session: OpenLibrary's author search ranks compact-initials
// forms like "J.K." worse than spaced/bare-surname forms).
var knownOLID = map[string]string{
	"jk-rowling":     "OL23919A",
	"james-sa-corey": "OL6982995A",
}

func main() {
	client := openlibrary.New()
	total := 0
	for _, a := range authors {
		var olid string
		if o, ok := knownOLID[a.slug]; ok {
			olid = o
		} else {
			as, err := client.SearchAuthors(context.Background(), a.name)
			if err != nil || len(as) == 0 {
				fmt.Fprintf(os.Stderr, "SKIP %s: search failed: %v\n", a.name, err)
				continue
			}
			olid = as[0].ForeignID
		}

		books, err := client.GetAuthorWorks(context.Background(), olid)
		if err != nil {
			fmt.Fprintf(os.Stderr, "SKIP %s: %v\n", a.name, err)
			continue
		}
		out := make([]bookSnapshot, 0, len(books))
		nonZeroEC, withDate := 0, 0
		for _, b := range books {
			out = append(out, bookSnapshot{
				ForeignID: b.ForeignID, Title: b.Title, Language: b.Language,
				EditionCount: b.EditionCount, Genres: b.Genres, ReleaseDate: b.ReleaseDate,
			})
			if b.EditionCount > 0 {
				nonZeroEC++
			}
			if b.ReleaseDate != nil {
				withDate++
			}
		}
		data, _ := json.MarshalIndent(struct {
			Works []bookSnapshot `json:"works"`
		}{out}, "", "  ")
		path := "/tmp/bindery-2235-live/" + a.slug + "-raw.json"
		if err := os.WriteFile(path, data, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "SKIP write %s: %v\n", a.name, err)
			continue
		}
		fmt.Printf("%s (%s): %d works, %d with EditionCount>0, %d with ReleaseDate\n",
			a.name, olid, len(books), nonZeroEC, withDate)
		total++
	}
	fmt.Printf("done: %d/%d authors refreshed\n", total, len(authors))
}
