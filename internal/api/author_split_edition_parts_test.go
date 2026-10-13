package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/vavallee/bindery/internal/auth"
	"github.com/vavallee/bindery/internal/db"
	"github.com/vavallee/bindery/internal/metadata"
	"github.com/vavallee/bindery/internal/models"
)

func authorSplitPartsFixture(t *testing.T) (*AuthorHandler, *db.SeriesRepo, *db.AuthorRepo, *db.BookRepo) {
	t.Helper()
	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	seriesRepo := db.NewSeriesRepo(database)
	bookRepo := db.NewBookRepo(database)
	authorRepo := db.NewAuthorRepo(database)
	profileRepo := db.NewMetadataProfileRepo(database)
	h := NewAuthorHandler(authorRepo, nil, bookRepo, seriesRepo, nil, nil, profileRepo, nil)
	return h, seriesRepo, authorRepo, bookRepo
}

func createSplitPartsAuthor(t *testing.T, authorRepo *db.AuthorRepo, name string) *models.Author {
	t.Helper()
	author := &models.Author{ForeignID: "hc:" + name, Name: name, SortName: name, MetadataProvider: "hardcover"}
	if err := authorRepo.Create(context.Background(), author); err != nil {
		t.Fatal(err)
	}
	return author
}

// addAuthorSeriesBook creates a book for author under its own dedicated
// series row and links it at position. One series per call, deliberately:
// it is what lets TestAuthorSplitEditionParts_DifferentSeriesRowsStillPair
// reproduce a whole and a part linked to two different series_id rows,
// exactly like the duplicate Hardcover series records found live.
func addAuthorSeriesBook(t *testing.T, seriesRepo *db.SeriesRepo, bookRepo *db.BookRepo, authorID int64,
	seriesForeignID, seriesTitle, bookTitle, position, status string, monitored bool) *models.Book {
	t.Helper()
	ctx := context.Background()
	series := &models.Series{ForeignID: seriesForeignID, Title: seriesTitle}
	if err := seriesRepo.Create(ctx, series); err != nil {
		t.Fatal(err)
	}
	released := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	b := &models.Book{
		ForeignID: "fid:" + bookTitle, AuthorID: authorID, Title: bookTitle, SortTitle: bookTitle,
		Status: status, Monitored: monitored, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
	}
	if err := bookRepo.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := seriesRepo.LinkBook(ctx, series.ID, b.ID, position, true); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAuthorSplitEditionParts_DifferentSeriesRowsStillPair is the
// Eye-of-the-World regression: a provider can list the same conceptual
// series under two different foreign ids, leaving a whole and its split
// parts linked to two different series_books.series_id rows. The existing
// series-scoped db.ListCoveredSplitEditionParts can never pair those; the
// author-scoped pairing must.
func TestAuthorSplitEditionParts_DifferentSeriesRowsStillPair(t *testing.T) {
	h, seriesRepo, authorRepo, bookRepo := authorSplitPartsFixture(t)
	author := createSplitPartsAuthor(t, authorRepo, "Robert Jordan")
	ctx := context.Background()

	whole := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:wot-main", "The Wheel of Time",
		"The Eye of the World", "1", models.BookStatusImported, true)
	part := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:wot-dup", "The Wheel of Time (duplicate record)",
		"The Eye of the World, Part 1 of 2", "1.1", models.BookStatusWanted, true)

	seriesScoped, err := bookRepo.ListCoveredSplitEditionParts(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range seriesScoped {
		if p.BookID == part.ID {
			t.Fatalf("series-scoped detection unexpectedly paired the duplicate-series part: %+v", p)
		}
	}

	got, err := h.authorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].BookID != part.ID || got[0].WholeBookID != whole.ID {
		t.Fatalf("authorSplitEditionParts = %+v, want one pairing of part %d covered by whole %d", got, part.ID, whole.ID)
	}

	n, err := h.reconcileAuthorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("reconcileAuthorSplitEditionParts = %d, want 1", n)
	}
	reloaded, err := bookRepo.GetByID(ctx, part.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Monitored {
		t.Error("part is still monitored after reconciliation")
	}
}

// TestAuthorSplitEditionParts_CrossSeriesFalsePositiveGuard proves that
// widening the pairing pool from "same series" to "same author" does not, by
// itself, introduce a false match: two unrelated books whose positions
// happen to collide ("5" and "5.1") under one author, in different series,
// must not pair unless their titles also collapse to the same title after
// stripping the "Part N" marker.
func TestAuthorSplitEditionParts_CrossSeriesFalsePositiveGuard(t *testing.T) {
	h, seriesRepo, authorRepo, bookRepo := authorSplitPartsFixture(t)
	author := createSplitPartsAuthor(t, authorRepo, "Series Author")
	ctx := context.Background()

	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:a", "Series A", "Legacy of the Force", "5", models.BookStatusImported, true)
	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:b", "Series B", "Fate of the Jedi, Part 1 of 9", "5.1", models.BookStatusWanted, true)

	got, err := h.authorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("authorSplitEditionParts = %+v, want no matches: a position coincidence alone must not create a pairing", got)
	}
}

// TestAuthorSplitEditionParts_SkipsImportedAndIneligibleWhole confirms
// eligibleSplitEditionWhole still gates correctly when reused here: a whole
// that is neither imported nor monitored cannot cover anything, and a part
// that is already imported is never reported (nothing to stop searching
// for).
func TestAuthorSplitEditionParts_SkipsImportedAndIneligibleWhole(t *testing.T) {
	h, seriesRepo, authorRepo, bookRepo := authorSplitPartsFixture(t)
	author := createSplitPartsAuthor(t, authorRepo, "Ineligible Author")
	ctx := context.Background()

	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:x", "Series X", "The Great Hunt", "2", models.BookStatusWanted, false)
	notCovered := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:x2", "Series X (dup)", "The Great Hunt, Part 1 of 2", "2.1", models.BookStatusWanted, true)

	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:y", "Series Y", "The Shadow Rising", "4", models.BookStatusImported, true)
	importedPart := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:y2", "Series Y (dup)", "The Shadow Rising, Part 1 of 2", "4.1", models.BookStatusImported, true)

	got, err := h.authorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p.BookID == notCovered.ID {
			t.Errorf("matched a part whose whole is not owned or monitored: %+v", p)
		}
		if p.BookID == importedPart.ID {
			t.Errorf("matched an already-imported part: %+v", p)
		}
	}
}

// TestAuthorSplitEditionParts_DoesNotCrossUserBoundaryUnderSharedAuthor
// guards the widened author-scoped query against the exact gap a shared
// (unowned, pre-migration-025) author opens up: author_id alone does not
// identify one owner, since a co-author book can belong to a different user
// than another book under the same author row (#1416). A part and a whole
// must only ever be paired when their own OwnerUserID values match each
// other, matching ListCoveredSplitEditionParts' "same owner" SQL rule —
// not an externally supplied scope, which cannot be applied correctly here
// in the first place: the author itself has no single owner to scope to.
func TestAuthorSplitEditionParts_DoesNotCrossUserBoundaryUnderSharedAuthor(t *testing.T) {
	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()

	users := db.NewUserRepo(database)
	alice, err := users.Create(ctx, "alice", "h1")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.Create(ctx, "bob", "h2")
	if err != nil {
		t.Fatal(err)
	}
	aliceID, bobID := alice.ID, bob.ID

	seriesRepo := db.NewSeriesRepo(database)
	bookRepo := db.NewBookRepo(database)
	authorRepo := db.NewAuthorRepo(database)
	profileRepo := db.NewMetadataProfileRepo(database)
	h := NewAuthorHandler(authorRepo, nil, bookRepo, seriesRepo, nil, nil, profileRepo, nil)
	author := createSplitPartsAuthor(t, authorRepo, "Shared Author") // OwnerUserID left at 0: a shared/legacy author row.

	wholeSeries := &models.Series{ForeignID: "hc-series:whole", Title: "Whole Series"}
	if err := seriesRepo.Create(ctx, wholeSeries); err != nil {
		t.Fatal(err)
	}
	released := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	whole := &models.Book{
		ForeignID: "fid:bob-whole", AuthorID: author.ID, OwnerUserID: bobID, Title: "Bob's Whole Book", SortTitle: "Bob's Whole Book",
		Status: models.BookStatusImported, Monitored: true, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
	}
	if err := bookRepo.Create(ctx, whole); err != nil {
		t.Fatal(err)
	}
	if err := seriesRepo.LinkBook(ctx, wholeSeries.ID, whole.ID, "1", true); err != nil {
		t.Fatal(err)
	}

	partSeries := &models.Series{ForeignID: "hc-series:part", Title: "Part Series"}
	if err := seriesRepo.Create(ctx, partSeries); err != nil {
		t.Fatal(err)
	}
	part := &models.Book{
		ForeignID: "fid:alice-part", AuthorID: author.ID, OwnerUserID: aliceID, Title: "Bob's Whole Book, Part 1 of 2", SortTitle: "Bob's Whole Book, Part 1 of 2",
		Status: models.BookStatusWanted, Monitored: true, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
	}
	if err := bookRepo.Create(ctx, part); err != nil {
		t.Fatal(err)
	}
	if err := seriesRepo.LinkBook(ctx, partSeries.ID, part.ID, "1.1", true); err != nil {
		t.Fatal(err)
	}

	// Bob's whole must never cover Alice's part, regardless of who is
	// asking: author_id alone would incorrectly pair them and unmonitor a
	// book Alice still wants searched for, based entirely on a book she
	// does not own.
	got, err := h.authorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p.BookID == part.ID {
			t.Fatalf("part owned by alice was paired against a whole owned by bob: %+v", p)
		}
	}
	n, err := h.reconcileAuthorSplitEditionParts(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("reconcileAuthorSplitEditionParts = %d, want 0: must not unmonitor alice's book based on bob's", n)
	}
	reloaded, err := bookRepo.GetByID(ctx, part.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Monitored {
		t.Error("alice's part was unmonitored based on a whole she does not own")
	}
}

func TestAuthorHandler_SplitEditionParts_GET(t *testing.T) {
	h, seriesRepo, authorRepo, bookRepo := authorSplitPartsFixture(t)
	author := createSplitPartsAuthor(t, authorRepo, "GET Author")
	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:g1", "Series G1", "Whole Book", "1", models.BookStatusImported, true)
	part := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:g2", "Series G2", "Whole Book, Part 1 of 2", "1.1", models.BookStatusWanted, true)

	rec := httptest.NewRecorder()
	h.SplitEditionParts(rec, withURLParam(
		httptest.NewRequest(http.MethodGet, "/api/v1/author/"+strconv.FormatInt(author.ID, 10)+"/split-parts", nil),
		"id", strconv.FormatInt(author.ID, 10)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		BookIDs          []int64 `json:"bookIds"`
		MonitoredBookIDs []int64 `json:"monitoredBookIds"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !sameIDs(body.BookIDs, []int64{part.ID}) || !sameIDs(body.MonitoredBookIDs, []int64{part.ID}) {
		t.Errorf("got %+v, want part %d in both lists", body, part.ID)
	}
}

func TestAuthorHandler_UnmonitorSplitEditionParts_POST(t *testing.T) {
	h, seriesRepo, authorRepo, bookRepo := authorSplitPartsFixture(t)
	author := createSplitPartsAuthor(t, authorRepo, "POST Author")
	addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:p1", "Series P1", "Whole Book", "1", models.BookStatusImported, true)
	part := addAuthorSeriesBook(t, seriesRepo, bookRepo, author.ID,
		"hc-series:p2", "Series P2", "Whole Book, Part 1 of 2", "1.1", models.BookStatusWanted, true)

	unmonitorReq := func() *http.Request {
		return withURLParam(
			httptest.NewRequest(http.MethodPost, "/api/v1/author/"+strconv.FormatInt(author.ID, 10)+"/split-parts/unmonitor", nil),
			"id", strconv.FormatInt(author.ID, 10))
	}

	rec := httptest.NewRecorder()
	h.UnmonitorSplitEditionParts(rec, unmonitorReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]int64
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["unmonitored"] != 1 {
		t.Errorf("unmonitored = %d, want 1", body["unmonitored"])
	}
	reloaded, err := bookRepo.GetByID(context.Background(), part.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Monitored {
		t.Error("part is still monitored")
	}

	// Idempotent: a second call finds nothing left to unmonitor.
	rec = httptest.NewRecorder()
	h.UnmonitorSplitEditionParts(rec, unmonitorReq())
	body = map[string]int64{}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["unmonitored"] != 0 {
		t.Errorf("second call unmonitored = %d, want 0", body["unmonitored"])
	}

	// Unknown author: 404, same as loadOwnedAuthor's documented contract.
	rec = httptest.NewRecorder()
	h.UnmonitorSplitEditionParts(rec, withURLParam(
		httptest.NewRequest(http.MethodPost, "/api/v1/author/999999/split-parts/unmonitor", nil), "id", "999999"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown author: status = %d, want 404", rec.Code)
	}
}

// TestAuthorHandler_SplitEditionParts_OwnershipGuard: a non-owner's request
// 404s rather than leaking whether the author exists, matching
// loadOwnedAuthor's contract used by every other author-scoped handler.
func TestAuthorHandler_SplitEditionParts_OwnershipGuard(t *testing.T) {
	auth.SetEnforceTenancyForTests(t, true)

	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	users := db.NewUserRepo(database)
	alice, err := users.Create(ctx, "alice", "h1")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.Create(ctx, "bob", "h2")
	if err != nil {
		t.Fatal(err)
	}
	authorRepo := db.NewAuthorRepo(database)
	bookRepo := db.NewBookRepo(database)
	seriesRepo := db.NewSeriesRepo(database)
	profileRepo := db.NewMetadataProfileRepo(database)
	h := NewAuthorHandler(authorRepo, nil, bookRepo, seriesRepo, nil, nil, profileRepo, nil)

	aliceAuthor := &models.Author{ForeignID: "hc:alice-author", Name: "Alice's Author", SortName: "Author, Alice", MetadataProvider: "hardcover"}
	if err := authorRepo.CreateForUser(ctx, aliceAuthor, alice.ID); err != nil {
		t.Fatal(err)
	}

	idStr := strconv.FormatInt(aliceAuthor.ID, 10)

	getReq := withURLParam(httptest.NewRequest(http.MethodGet, "/api/v1/author/"+idStr+"/split-parts", nil), "id", idStr)
	getReq = getReq.WithContext(auth.WithUserID(getReq.Context(), bob.ID))
	rec := httptest.NewRecorder()
	h.SplitEditionParts(rec, getReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET as non-owner: status = %d, want 404", rec.Code)
	}

	postReq := withURLParam(httptest.NewRequest(http.MethodPost, "/api/v1/author/"+idStr+"/split-parts/unmonitor", nil), "id", idStr)
	postReq = postReq.WithContext(auth.WithUserID(postReq.Context(), bob.ID))
	rec2 := httptest.NewRecorder()
	h.UnmonitorSplitEditionParts(rec2, postReq)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("POST as non-owner: status = %d, want 404", rec2.Code)
	}
}

// TestFetchAuthorBooks_UnmonitorsNewlyCreatedSplitEditionPart is the
// full-sync-path end-to-end: a real catalogue sync that creates a new
// split-edition part of an already-owned whole must leave it unmonitored
// (and leave the sync summary saying so), not just the lower-level pairing
// function in isolation.
func TestFetchAuthorBooks_UnmonitorsNewlyCreatedSplitEditionPart(t *testing.T) {
	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()

	authorRepo := db.NewAuthorRepo(database)
	bookRepo := db.NewBookRepo(database)
	seriesRepo := db.NewSeriesRepo(database)
	profileRepo := db.NewMetadataProfileRepo(database)

	author := &models.Author{
		ForeignID: "hc:robert-jordan", Name: "Robert Jordan", SortName: "Jordan, Robert",
		MetadataProvider: "hardcover", Monitored: true,
	}
	if err := authorRepo.Create(ctx, author); err != nil {
		t.Fatal(err)
	}

	released := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	whole := &models.Book{
		ForeignID: "hc:eye-of-the-world", AuthorID: author.ID, Title: "The Eye of the World", SortTitle: "The Eye of the World",
		Status: models.BookStatusImported, Monitored: true, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
	}
	if err := bookRepo.Create(ctx, whole); err != nil {
		t.Fatal(err)
	}
	series := &models.Series{ForeignID: "hc-series:wheel-of-time", Title: "The Wheel of Time"}
	if err := seriesRepo.Create(ctx, series); err != nil {
		t.Fatal(err)
	}
	if err := seriesRepo.LinkBook(ctx, series.ID, whole.ID, "1", true); err != nil {
		t.Fatal(err)
	}

	partTitle := "The Eye of the World, Part 1 of 2"
	part := models.Book{
		ForeignID: "hc:eye-of-the-world-part-1", Title: partTitle, SortTitle: partTitle,
		Status: models.BookStatusWanted, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
		SeriesRefs: []models.SeriesRef{{ForeignID: "hc-series:wheel-of-time", Title: "The Wheel of Time", Position: "1.1", Primary: true}},
	}

	agg := metadata.NewAggregator(&stubMetaProvider{name: "hardcover", works: []models.Book{part}})
	h := NewAuthorHandler(authorRepo, nil, bookRepo, seriesRepo, agg, nil, profileRepo, nil)
	h.FetchAuthorBooks(author, false, models.MediaTypeEbook)

	got, err := bookRepo.ListByAuthor(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	var created *models.Book
	for i := range got {
		if got[i].Title == partTitle {
			created = &got[i]
			break
		}
	}
	if created == nil {
		t.Fatal("expected the split-edition part to be created")
	}
	if created.Monitored {
		t.Error("newly created split-edition part is still monitored after sync: the author-scoped reconciliation should have unmonitored it")
	}
	if created.Status != models.BookStatusWanted {
		t.Errorf("status = %q, want %q: reconciliation must only change monitored, not status", created.Status, models.BookStatusWanted)
	}

	summary := h.syncSummaries.get(author.ID)
	if summary == nil {
		t.Fatal("expected a recorded sync summary, got nil")
	}
	if summary.UnmonitoredSplitEditionParts != 1 {
		t.Errorf("summary.UnmonitoredSplitEditionParts = %d, want 1", summary.UnmonitoredSplitEditionParts)
	}
}

// TestFetchAuthorBooks_RespectsUnmonitorSplitEditionPartsDisabled is the
// opt-out side of the setting added for this feature (migration 108):
// a profile with UnmonitorSplitEditionParts explicitly false must leave a
// newly created split-edition part monitored, same as before this feature
// existed. Mirrors
// TestFetchAuthorBooks_UnmonitorsNewlyCreatedSplitEditionPart exactly except
// for the profile.
func TestFetchAuthorBooks_RespectsUnmonitorSplitEditionPartsDisabled(t *testing.T) {
	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()

	authorRepo := db.NewAuthorRepo(database)
	bookRepo := db.NewBookRepo(database)
	seriesRepo := db.NewSeriesRepo(database)
	profileRepo := db.NewMetadataProfileRepo(database)

	profile := &models.MetadataProfile{Name: "Keep split parts monitored", UnmonitorSplitEditionParts: false}
	if err := profileRepo.Create(ctx, profile); err != nil {
		t.Fatal(err)
	}

	author := &models.Author{
		ForeignID: "hc:robert-jordan-2", Name: "Robert Jordan", SortName: "Jordan, Robert",
		MetadataProvider: "hardcover", Monitored: true, MetadataProfileID: &profile.ID,
	}
	if err := authorRepo.Create(ctx, author); err != nil {
		t.Fatal(err)
	}

	released := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	whole := &models.Book{
		ForeignID: "hc:eye-of-the-world-2", AuthorID: author.ID, Title: "The Eye of the World", SortTitle: "The Eye of the World",
		Status: models.BookStatusImported, Monitored: true, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
	}
	if err := bookRepo.Create(ctx, whole); err != nil {
		t.Fatal(err)
	}
	series := &models.Series{ForeignID: "hc-series:wheel-of-time-2", Title: "The Wheel of Time"}
	if err := seriesRepo.Create(ctx, series); err != nil {
		t.Fatal(err)
	}
	if err := seriesRepo.LinkBook(ctx, series.ID, whole.ID, "1", true); err != nil {
		t.Fatal(err)
	}

	partTitle := "The Eye of the World, Part 1 of 2"
	part := models.Book{
		ForeignID: "hc:eye-of-the-world-2-part-1", Title: partTitle, SortTitle: partTitle,
		Status: models.BookStatusWanted, MediaType: models.MediaTypeEbook,
		Genres: []string{}, MetadataProvider: "hardcover", ReleaseDate: &released,
		SeriesRefs: []models.SeriesRef{{ForeignID: "hc-series:wheel-of-time-2", Title: "The Wheel of Time", Position: "1.1", Primary: true}},
	}

	agg := metadata.NewAggregator(&stubMetaProvider{name: "hardcover", works: []models.Book{part}})
	h := NewAuthorHandler(authorRepo, nil, bookRepo, seriesRepo, agg, nil, profileRepo, nil)
	h.FetchAuthorBooks(author, false, models.MediaTypeEbook)

	got, err := bookRepo.ListByAuthor(ctx, author.ID)
	if err != nil {
		t.Fatal(err)
	}
	var created *models.Book
	for i := range got {
		if got[i].Title == partTitle {
			created = &got[i]
			break
		}
	}
	if created == nil {
		t.Fatal("expected the split-edition part to be created")
	}
	if !created.Monitored {
		t.Error("part was unmonitored even though the profile has UnmonitorSplitEditionParts disabled")
	}

	summary := h.syncSummaries.get(author.ID)
	if summary == nil {
		t.Fatal("expected a recorded sync summary, got nil")
	}
	if summary.UnmonitoredSplitEditionParts != 0 {
		t.Errorf("summary.UnmonitoredSplitEditionParts = %d, want 0", summary.UnmonitoredSplitEditionParts)
	}
}
