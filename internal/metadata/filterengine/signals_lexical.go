package filterengine

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/vavallee/bindery/internal/models"
)

// lexicalForeignFunctionWords are common short function words (articles,
// conjunctions, prepositions) from the Romance/Germanic languages most
// likely to appear untagged in an English-primary catalog pull. Deliberately
// short and deliberately whole-word-only (see hasLexicalForeignWord) — the
// same word-boundary discipline CLAUDE.md and this package's other signals
// already hold to, per spec/bindery.md §8's explicit non-goal of relaxing
// it anywhere. Not exhaustive; a corroborating signal only needs to catch a
// meaningful fraction, not every case, since LanguageSignal and
// NonLatinScriptSignal already cover the tagged and non-Latin-script cases
// respectively — this is specifically for the residual Latin-script,
// untagged, genuinely-foreign-language gap neither of those reaches.
var lexicalForeignFunctionWords = map[string]bool{
	// French
	"le": true, "la": true, "les": true, "des": true, "une": true, "du": true, "et": true, "de": true,
	// German
	"der": true, "die": true, "das": true, "und": true, "ein": true, "eine": true, "im": true,
	// Spanish
	"el": true, "los": true, "las": true, "una": true, "del": true, "y": true,
	// Italian
	"il": true, "gli": true, "delle": true, "e": true,
	// Portuguese
	"do": true, "da": true, "uma": true, "no": true, "em": true,
}

// hasLexicalForeignWord reports whether title contains at least one whole
// token (split on spaces/punctuation) matching lexicalForeignFunctionWords,
// case-insensitively.
func hasLexicalForeignWord(title string) bool {
	for _, tok := range strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if lexicalForeignFunctionWords[strings.ToLower(tok)] {
			return true
		}
	}
	return false
}

// hasDiacritic reports whether title contains a Latin letter carrying a
// combining diacritical mark (é, ü, ñ, etc.) — checked via NFD-adjacent
// per-rune inspection rather than a full normalization pass, since this
// only needs a yes/no, not a folded string.
func hasDiacritic(title string) bool {
	for _, r := range title {
		if r > unicode.MaxASCII && unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

// LexicalForeignSignal is spec/bindery.md §5's "title-based language
// detection... usable only as a low-weight, corroborating signal requiring a
// second independent cue (e.g. a foreign function word and diacritics both
// present)" — explicitly NOT decisive on its own (§5's "explicitly not
// recommended" section rules out title-only language *detection* used
// alone; this is the corroborating form the spec says is fine). Requires
// BOTH a lexical foreign function word AND a diacritic in the same title,
// never either alone — this is what keeps a title like "café" (one
// diacritic, zero function words, plausibly an English title) or "The Die
// Hard Collection" ("die" as a false-positive function-word match, zero
// diacritics) from firing.
type LexicalForeignSignal struct {
	weight float64
}

func NewLexicalForeignSignal(weight float64) *LexicalForeignSignal {
	return &LexicalForeignSignal{weight: weight}
}

func (s *LexicalForeignSignal) ID() string      { return "language.lexicalForeign" }
func (s *LexicalForeignSignal) Weight() float64 { return s.weight }

func (s *LexicalForeignSignal) Observe(c Candidate, ctx *Context) []models.FilterObservation {
	if c.Book == nil {
		return nil
	}
	if !hasLexicalForeignWord(c.Book.Title) || !hasDiacritic(c.Book.Title) {
		return nil
	}
	return []models.FilterObservation{{
		Signal:     s.ID(),
		Weight:     s.weight,
		Confidence: 1,
		Reason:     fmt.Sprintf("title %q has both a foreign function word and a diacritic — weak corroborating non-English evidence", c.Book.Title),
	}}
}
