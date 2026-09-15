package filterengine

import (
	"fmt"
	"unicode"

	"github.com/vavallee/bindery/internal/models"
)

// NonLatinScriptSignal is one of spec/bindery.md §5's "directly portable, no
// new data source needed" signals this project's Phase 2 build initially
// skipped in favor of going straight to the harder edition-count-cluster
// signal: "non-Latin script (no tag) — title glyphs are non-Latin, no
// language tag at all." It is deliberately independent of the OpenLibrary
// language field, unlike LanguageSignal — a title written in Cyrillic, CJK,
// Arabic, etc. script is confidently non-English on the evidence of its own
// characters, regardless of whether the provider bothered to tag a language
// at all. This is exactly the "empty language" ambiguity's cleanest resolved
// case: a script check settles it outright without needing edition-count
// corroboration, leaving that harder signal for the Latin-script-but-
// genuinely-foreign and Latin-script-real-but-untagged cases it can't
// resolve on its own.
type NonLatinScriptSignal struct {
	weight float64
	// minLetterRunes is the minimum number of actual letter runes (Latin or
	// otherwise) a title must contain before this signal will fire — a
	// one- or two-character title gives too little evidence either way.
	minLetterRunes int
}

func NewNonLatinScriptSignal(weight float64, minLetterRunes int) *NonLatinScriptSignal {
	return &NonLatinScriptSignal{weight: weight, minLetterRunes: minLetterRunes}
}

func (s *NonLatinScriptSignal) ID() string      { return "language.nonLatinScript" }
func (s *NonLatinScriptSignal) Weight() float64 { return s.weight }

func (s *NonLatinScriptSignal) Observe(c Candidate, ctx *Context) []models.FilterObservation {
	if c.Book == nil {
		return nil
	}
	latin, other := 0, 0
	for _, r := range c.Book.Title {
		if !unicode.IsLetter(r) {
			continue
		}
		if unicode.Is(unicode.Latin, r) {
			latin++
		} else {
			other++
		}
	}
	total := latin + other
	if total < s.minLetterRunes {
		return nil
	}
	// Fire only when non-Latin letters are the clear majority, not merely
	// present — a title with one stray non-Latin character (an em-dash
	// variant misclassified, a single accented loanword) shouldn't outweigh
	// an otherwise-Latin title. This mirrors the "second independent cue"
	// discipline spec/bindery.md §5 asks of every language-adjacent signal
	// that isn't the provider's own tag.
	if other <= latin {
		return nil
	}
	return []models.FilterObservation{{
		Signal:     s.ID(),
		Weight:     s.weight,
		Confidence: 1,
		Reason: fmt.Sprintf("title %q is %d/%d non-Latin-script letters, confidently non-English regardless of any language tag",
			c.Book.Title, other, total),
	}}
}
