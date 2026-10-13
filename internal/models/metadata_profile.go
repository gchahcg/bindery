package models

import "time"

// UnknownLanguageBehavior controls what happens when a metadata source
// returns no language for a book while the profile has a non-empty
// allowedLanguages list. See #232.
const (
	UnknownLanguagePass = "pass"
	UnknownLanguageFail = "fail"
)

type MetadataProfile struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	MinPopularity int    `json:"minPopularity"`
	MinPages      int    `json:"minPages"`
	// MinEditionCount is an opt-in floor on the edition count of a work's
	// title cluster during author sync (see #2235). Zero disables the filter.
	// Works with no known edition count pass, matching MinPages' "unknown is
	// not zero" semantics.
	MinEditionCount int  `json:"minEditionCount"`
	SkipMissingDate bool `json:"skipMissingDate"`
	SkipMissingISBN bool `json:"skipMissingIsbn"`
	SkipPartBooks   bool `json:"skipPartBooks"`
	// UnmonitorSplitEditionParts controls the author-sync reconciliation that
	// unmonitors a split-edition part of a book already owned/monitored
	// under the same author (e.g. "The Eye of the World, Part 1 of 2" once
	// "The Eye of the World" is owned). Defaults to true (migration 108) —
	// the opposite convention from this struct's other opt-in filters —
	// since turning the default fix for that bug off by default would ship
	// it inert. The manual "Unmonitor N split parts" action on the Series
	// and Author pages is NOT gated by this: it stays available either way,
	// since that is an explicit per-click request, not an automatic policy.
	UnmonitorSplitEditionParts bool      `json:"unmonitorSplitEditionParts"`
	AllowedLanguages           string    `json:"allowedLanguages"`
	UnknownLanguageBehavior    string    `json:"unknownLanguageBehavior"`
	CreatedAt                  time.Time `json:"createdAt"`
	// OwnerUserID is the per-user ownership column added in migration 025.
	// Zero means "no recorded owner" (legacy pre-backfill rows); auth's
	// CheckOwnership treats that as visible to every authenticated caller.
	OwnerUserID int64 `json:"-"`
}
