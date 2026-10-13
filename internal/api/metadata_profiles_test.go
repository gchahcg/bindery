package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/vavallee/bindery/internal/db"
	"github.com/vavallee/bindery/internal/models"
)

func metaProfileFixture(t *testing.T) (*MetadataProfileHandler, *db.MetadataProfileRepo, context.Context) {
	t.Helper()
	database, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	repo := db.NewMetadataProfileRepo(database)
	return NewMetadataProfileHandler(repo), repo, context.Background()
}

// TestMetaProfileCreate_DefaultsAllowedLanguages — #14 regression guard.
// When the client omits allowedLanguages, we default to "eng" rather than
// persisting an empty string that would let non-English editions slip
// through the author-refresh filter.
func TestMetaProfileCreate_DefaultsAllowedLanguages(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	body := bytes.NewBufferString(`{"name":"Default"}`)
	rec := httptest.NewRecorder()
	h.Create(rec, httptest.NewRequest(http.MethodPost, "/api/v1/metadata-profile", body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var got models.MetadataProfile
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AllowedLanguages != "eng" {
		t.Errorf("expected default allowedLanguages=eng, got %q", got.AllowedLanguages)
	}
}

// TestMetaProfileCreate_DefaultsUnmonitorSplitEditionParts locks the
// pre-set in Create that mirrors formUnmonitorSplitEditionParts' default:
// a body omitting the field (predating this feature, or a direct API
// caller) must still get the on default from migration 108, not the zero
// value json.Decode would otherwise leave in place.
func TestMetaProfileCreate_DefaultsUnmonitorSplitEditionParts(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	body := bytes.NewBufferString(`{"name":"Default"}`)
	rec := httptest.NewRecorder()
	h.Create(rec, httptest.NewRequest(http.MethodPost, "/api/v1/metadata-profile", body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var got models.MetadataProfile
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.UnmonitorSplitEditionParts {
		t.Error("expected unmonitorSplitEditionParts to default true when omitted from the request body")
	}

	// An explicit false in the body must still be honoured — the pre-set is
	// a default, not a forced value.
	body2 := bytes.NewBufferString(`{"name":"Explicit off","unmonitorSplitEditionParts":false}`)
	rec2 := httptest.NewRecorder()
	h.Create(rec2, httptest.NewRequest(http.MethodPost, "/api/v1/metadata-profile", body2))
	var got2 models.MetadataProfile
	if err := json.Unmarshal(rec2.Body.Bytes(), &got2); err != nil {
		t.Fatal(err)
	}
	if got2.UnmonitorSplitEditionParts {
		t.Error("explicit false in the request body was overridden by the default")
	}
}

func TestMetaProfileCreate_RequiresName(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	body := bytes.NewBufferString(`{"allowedLanguages":"eng"}`)
	rec := httptest.NewRecorder()
	h.Create(rec, httptest.NewRequest(http.MethodPost, "/api/v1/metadata-profile", body))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing name, got %d", rec.Code)
	}
}

func TestMetaProfileCreate_BadBody(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	rec := httptest.NewRecorder()
	h.Create(rec, httptest.NewRequest(http.MethodPost, "/api/v1/metadata-profile", bytes.NewBufferString("not-json")))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestMetaProfileList_EmptyIsArray(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	rec := httptest.NewRecorder()
	h.List(rec, httptest.NewRequest(http.MethodGet, "/api/v1/metadata-profile", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if bytes.TrimSpace(rec.Body.Bytes())[0] != '[' {
		t.Errorf("expected JSON array, got %s", rec.Body.String())
	}
}

func TestMetaProfileGet_NotFound(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	req := withURLParam(httptest.NewRequest(http.MethodGet, "/api/v1/metadata-profile/999", nil), "id", "999")
	rec := httptest.NewRecorder()
	h.Get(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
}

func TestMetaProfileUpdate_RoundTrip(t *testing.T) {
	h, repo, ctx := metaProfileFixture(t)
	p := &models.MetadataProfile{Name: "Fiction", AllowedLanguages: "eng"}
	if err := repo.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	body := bytes.NewBufferString(`{"name":"Fiction","allowedLanguages":"eng,fre","minPages":100}`)
	req := withURLParam(httptest.NewRequest(http.MethodPut, "/api/v1/metadata-profile/"+strconv.FormatInt(p.ID, 10), body), "id", strconv.FormatInt(p.ID, 10))
	rec := httptest.NewRecorder()
	h.Update(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got, _ := repo.GetByID(ctx, p.ID)
	if got.AllowedLanguages != "eng,fre" || got.MinPages != 100 {
		t.Errorf("update did not persist, got %+v", got)
	}
}

// TestMetaProfileUpdate_PreservesUnmonitorSplitEditionPartsWhenOmitted is
// the Update-side counterpart to the Create defaulting test: a PUT body
// that omits the field (any client editing some other field, not this
// one) must not silently flip a profile that had it enabled back to
// disabled.
func TestMetaProfileUpdate_PreservesUnmonitorSplitEditionPartsWhenOmitted(t *testing.T) {
	h, repo, ctx := metaProfileFixture(t)
	p := &models.MetadataProfile{Name: "Fiction", AllowedLanguages: "eng", UnmonitorSplitEditionParts: true}
	if err := repo.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	// Edits minPages only; the field under test is absent from the body.
	body := bytes.NewBufferString(`{"name":"Fiction","allowedLanguages":"eng","minPages":50}`)
	req := withURLParam(httptest.NewRequest(http.MethodPut, "/api/v1/metadata-profile/"+strconv.FormatInt(p.ID, 10), body), "id", strconv.FormatInt(p.ID, 10))
	rec := httptest.NewRecorder()
	h.Update(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got, _ := repo.GetByID(ctx, p.ID)
	if !got.UnmonitorSplitEditionParts {
		t.Error("an update that omitted unmonitorSplitEditionParts reset it to false instead of preserving the stored value")
	}

	// An explicit false in the body must still take effect.
	body2 := bytes.NewBufferString(`{"name":"Fiction","allowedLanguages":"eng","unmonitorSplitEditionParts":false}`)
	req2 := withURLParam(httptest.NewRequest(http.MethodPut, "/api/v1/metadata-profile/"+strconv.FormatInt(p.ID, 10), body2), "id", strconv.FormatInt(p.ID, 10))
	rec2 := httptest.NewRecorder()
	h.Update(rec2, req2)
	got2, _ := repo.GetByID(ctx, p.ID)
	if got2.UnmonitorSplitEditionParts {
		t.Error("explicit false in the request body was overridden by the preserved value")
	}
}

func TestMetaProfileUpdate_NotFound(t *testing.T) {
	h, _, _ := metaProfileFixture(t)
	req := withURLParam(httptest.NewRequest(http.MethodPut, "/api/v1/metadata-profile/999", bytes.NewBufferString(`{"name":"X"}`)), "id", "999")
	rec := httptest.NewRecorder()
	h.Update(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
}

func TestMetaProfileDelete_Success(t *testing.T) {
	h, repo, ctx := metaProfileFixture(t)
	p := &models.MetadataProfile{Name: "X", AllowedLanguages: "eng"}
	if err := repo.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	req := withURLParam(httptest.NewRequest(http.MethodDelete, "/api/v1/metadata-profile/"+strconv.FormatInt(p.ID, 10), nil), "id", strconv.FormatInt(p.ID, 10))
	rec := httptest.NewRecorder()
	h.Delete(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rec.Code)
	}
}
