package filterengine

import (
	"testing"

	"github.com/vavallee/bindery/internal/models"
)

func TestNonLatinScriptSignal(t *testing.T) {
	tests := []struct {
		title string
		want  bool
	}{
		{"Преступление и наказание", true}, // Cyrillic, majority non-Latin
		{"三体", true},                // CJK
		{"The Way of Kings", false}, // plain English
		{"Café Nights", false},      // one diacritic, still majority Latin
		{"1984", false},             // no letters at all, below minLetterRunes
		{"三", false},                // single CJK letter, below minLetterRunes
	}
	s := NewNonLatinScriptSignal(-500, 2)
	for _, tt := range tests {
		obs := s.Observe(Candidate{Book: &models.Book{Title: tt.title}}, &Context{})
		got := len(obs) > 0
		if got != tt.want {
			t.Errorf("NonLatinScriptSignal(%q) fired=%v, want %v", tt.title, got, tt.want)
		}
	}
}

func TestThinCatalogSignal(t *testing.T) {
	s := NewThinCatalogSignal(-300, 1, 2)
	tests := []struct {
		name     string
		ec, sc   int
		wantFire bool
	}{
		{"both thin", 0, 0, true},
		{"both at threshold", 1, 2, true},
		{"edition thin, subject rich", 0, 5, false},
		{"edition rich, subject thin", 10, 0, false},
		{"both rich", 10, 10, false},
	}
	for _, tt := range tests {
		c := Candidate{Book: &models.Book{Title: "X"}, Cluster: &Cluster{MaxEditionCount: tt.ec, MaxSubjectCount: tt.sc}}
		obs := s.Observe(c, &Context{})
		got := len(obs) > 0
		if got != tt.wantFire {
			t.Errorf("%s: fired=%v, want %v", tt.name, got, tt.wantFire)
		}
	}
}

func TestLexicalForeignSignal(t *testing.T) {
	tests := []struct {
		title string
		want  bool
	}{
		{"Der Ünheimliche Gast", true}, // function word + diacritic
		{"Die Hard Collection", false}, // function-word false-positive, no diacritic
		{"Café Nights", false},         // diacritic only, no function word
		{"The Way of Kings", false},    // neither
		{"Le Château Étrange", true},   // French function word + diacritic
	}
	s := NewLexicalForeignSignal(-200)
	for _, tt := range tests {
		obs := s.Observe(Candidate{Book: &models.Book{Title: tt.title}}, &Context{})
		got := len(obs) > 0
		if got != tt.want {
			t.Errorf("LexicalForeignSignal(%q) fired=%v, want %v", tt.title, got, tt.want)
		}
	}
}
