package metadata

import "github.com/vavallee/bindery/internal/models"

// PruneAuthorWorkStagesOffline exposes the four of mergeAuthorWorksSupplements's
// five collective-inference prune stages that need no network call — bundle
// titles, redundant titles, subject outliers, self-reference — for #2235
// Phase 2 offline tooling (cmd/filterenginesearch, experiment/2235-phase2-tuning
// only, never part of the Phase 1 PR). Deliberately excludes
// pruneAuthorWorkCompilations: that stage needs compilationTitles sourced from
// a live enricher call (Hardcover), which offline tooling replaying cached
// snapshots has no way to supply, so including it here would silently no-op
// rather than genuinely test it. Same order mergeAuthorWorksSupplements uses.
func PruneAuthorWorkStagesOffline(books []models.Book, author models.Author) []models.Book {
	books = pruneAuthorWorkBundleTitles(books)
	books = pruneAuthorWorkRedundantTitles(books)
	books = pruneAuthorWorkSubjectOutliers(books)
	books = pruneAuthorWorkSelfReference(books, author)
	return books
}
