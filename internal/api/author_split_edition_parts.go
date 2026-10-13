package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/vavallee/bindery/internal/db"
	"github.com/vavallee/bindery/internal/models"
	"github.com/vavallee/bindery/internal/seriesmatch"
)

// AuthorSplitEditionPart is one of this author's books that is a split
// edition part of another book of theirs the library already owns or wants.
// Mirrors db.SplitEditionPart, minus SeriesID: a pairing here is not scoped
// to a single series row (see authorSplitEditionParts).
type AuthorSplitEditionPart struct {
	BookID      int64
	Title       string
	WholeBookID int64
	WholeTitle  string
	Monitored   bool
}

// authorSplitEditionParts finds every one of this author's books that is a
// split-edition part of another of their own books the library already owns
// or wants, across every series any of those books are linked to.
//
// Unlike db.ListCoveredSplitEditionParts/SeriesHandler.UnmonitorSplitEditionParts
// (internal/db/split_edition_parts.go, internal/api/series.go:313), which
// require the part and the whole to share one series_books.series_id, this
// pairs every position row the author has against every other one,
// regardless of which series_id each is linked under. That is deliberate: a
// metadata provider can list the same conceptual series under two different
// foreign ids (a duplicate series record), which leaves a whole and its
// parts on two different series_id rows that the series-scoped query can
// never pair. Widening to "same author" fixes that without weakening the
// match itself: the two-signal rule (seriesmatch.SplitEditionPartOf —
// fractional position under the whole's integer position, and the whole's
// title plus a "Part N" marker) still has to hold for every pair it reports,
// so an author with two unrelated books that happen to sit at positions "5"
// and "5.1" in two different, unrelated series is not at extra risk: their
// titles still have to collapse to the same normalised title after
// stripping the marker, which a coincidence of position alone cannot
// produce.
//
// A part is reported at most once, even if it carries more than one
// series_books row that would otherwise match independently.
//
// A part and a whole are only ever paired when their own OwnerUserID
// values match (see db.ListAuthorSeriesPositions) — a shared/legacy author
// (owner_user_id NULL) can have books from several different users under
// it, and author_id alone would let one user's sweep unmonitor another
// user's book. There is deliberately no separate "acting as user X"
// parameter here: an external scope value cannot be applied correctly for
// a shared author anyway (there is no single owner to scope to), so instead
// every candidate pair is checked against itself, mirroring
// db.ListCoveredSplitEditionParts' "bw.owner_user_id IS bp.owner_user_id"
// rule exactly, just in Go.
func (h *AuthorHandler) authorSplitEditionParts(ctx context.Context, authorID int64) ([]AuthorSplitEditionPart, error) {
	rows, err := h.books.ListAuthorSeriesPositions(ctx, authorID)
	if err != nil {
		return nil, err
	}

	// Deduplicated by (BookID, Position): a book's title never varies by
	// series, only its position does, so two series_books rows for the same
	// whole at the same position are a redundant comparison for every part
	// — the exact shape a duplicate series record leaves behind (#1, the
	// bug this feature fixes). A book linked under two DIFFERENT positions
	// (two distinct series memberships) keeps both: either position could
	// be the one a part's fractional position floors to.
	type wholeKey struct {
		bookID   int64
		position string
	}
	seenWhole := make(map[wholeKey]struct{}, len(rows))
	eligible := make([]db.AuthorSeriesPosition, 0, len(rows))
	for _, c := range rows {
		b := &models.Book{Excluded: c.Excluded, Status: c.Status, Monitored: c.Monitored}
		if !eligibleSplitEditionWhole(b) {
			continue
		}
		key := wholeKey{c.BookID, c.Position}
		if _, dup := seenWhole[key]; dup {
			continue
		}
		seenWhole[key] = struct{}{}
		eligible = append(eligible, c)
	}

	seen := make(map[int64]AuthorSplitEditionPart, len(rows))
	for _, part := range rows {
		if part.Status == models.BookStatusImported {
			continue // imported: already on disk, nothing to stop searching for
		}
		if _, ok := seen[part.BookID]; ok {
			continue
		}
		for _, whole := range eligible {
			if whole.BookID == part.BookID {
				continue
			}
			if whole.OwnerUserID != part.OwnerUserID {
				continue // never pair across two different books' owners under a shared author
			}
			if seriesmatch.SplitEditionPartOf(part.Title, part.Position, whole.Title, whole.Position) {
				seen[part.BookID] = AuthorSplitEditionPart{
					BookID:      part.BookID,
					Title:       part.Title,
					WholeBookID: whole.BookID,
					WholeTitle:  whole.Title,
					Monitored:   part.Monitored,
				}
				break
			}
		}
	}

	out := make([]AuthorSplitEditionPart, 0, len(seen))
	for _, p := range seen {
		out = append(out, p)
	}
	return out, nil
}

// reconcileAuthorSplitEditionParts finds this author's split-edition parts
// of books already owned or monitored and unmonitors the ones still
// monitored, reusing db.UnmonitorNotImported verbatim: nothing is deleted
// and an imported row is never touched. This is the one place both the
// automatic post-sync pass (runCatalogueSync) and the manual
// /author/{id}/split-parts/unmonitor endpoint act through, so there is
// exactly one code path that decides which books are covered and one that
// acts on the decision.
func (h *AuthorHandler) reconcileAuthorSplitEditionParts(ctx context.Context, authorID int64) (int64, error) {
	parts, err := h.authorSplitEditionParts(ctx, authorID)
	if err != nil {
		return 0, err
	}
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		if p.Monitored {
			ids = append(ids, p.BookID)
		}
	}
	return h.books.UnmonitorNotImported(ctx, ids)
}

// SplitEditionParts handles GET /author/{id}/split-parts. Read-only: reports
// every covered, not-yet-imported part (bookIds, for a row badge) and the
// subset still monitored (monitoredBookIds, for an "Unmonitor N" button) —
// the Author page has no single Series payload to derive these from, unlike
// SeriesPage's client-side computation off Series.SplitEditionPartBookIDs.
func (h *AuthorHandler) SplitEditionParts(w http.ResponseWriter, r *http.Request) {
	author, ok := h.loadOwnedAuthor(w, r)
	if !ok {
		return
	}
	if h.books == nil {
		writeJSON(w, http.StatusOK, map[string]any{"bookIds": []int64{}, "monitoredBookIds": []int64{}})
		return
	}
	parts, err := h.authorSplitEditionParts(r.Context(), author.ID)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	bookIDs := make([]int64, 0, len(parts))
	monitoredIDs := make([]int64, 0, len(parts))
	for _, p := range parts {
		bookIDs = append(bookIDs, p.BookID)
		if p.Monitored {
			monitoredIDs = append(monitoredIDs, p.BookID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bookIds": bookIDs, "monitoredBookIds": monitoredIDs})
}

// UnmonitorSplitEditionParts handles POST /author/{id}/split-parts/unmonitor.
// Mirrors the contract of SeriesHandler.UnmonitorSplitEditionParts
// (internal/api/series.go:313) exactly: {"unmonitored": n}. For a user who
// wants to clean up pre-existing stragglers immediately rather than waiting
// for the next sync.
func (h *AuthorHandler) UnmonitorSplitEditionParts(w http.ResponseWriter, r *http.Request) {
	author, ok := h.loadOwnedAuthor(w, r)
	if !ok {
		return
	}
	if h.books == nil {
		writeJSON(w, http.StatusOK, map[string]int64{"unmonitored": 0})
		return
	}
	n, err := h.reconcileAuthorSplitEditionParts(r.Context(), author.ID)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	slog.Info("author: unmonitored split edition parts of books already in the library",
		"author", author.Name, "unmonitored", n)
	writeJSON(w, http.StatusOK, map[string]int64{"unmonitored": n})
}
