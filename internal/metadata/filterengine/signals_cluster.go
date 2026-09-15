package filterengine

import (
	"fmt"

	"github.com/vavallee/bindery/internal/models"
)

// ClusterEditionCountSignal is #2235 Phase 2's graded, bidirectional signal
// (experiment/2235-phase2-tuning — never part of the Phase 1 PR, and never
// registered in DefaultSignals(), which TestRegistryIsVetoOnlyAtV1 pins as
// veto-only). Every other v1 signal only ever excludes; this one can also
// keep, and — the half the first version of this experiment shipped without
// — can also independently push a candidate toward EXCLUDE on thin-catalogue
// evidence alone, with no other signal needing to fire first.
//
// Both branches read the same underlying fact (Cluster.MaxEditionCount, see
// cluster.go's doc for why this has to be a cluster aggregate and not a
// per-record field: edition_count alone doesn't separate core from noise,
// 61-65% of every work_kind sits at <=1 taken record by record), just on
// opposite sides of it:
//
//   - keepMinEditionCount: MaxEditionCount >= this fires the KEEP-direction
//     observation. fiction-author-dataset's cited number for the >=3 gate is
//     92% of real clusters retained versus 90% of noise clusters dropped —
//     the number this package has cited since Phase 1's clustering stage was
//     first built.
//   - excludeMaxEditionCount: MaxEditionCount <= this fires the
//     EXCLUDE-direction observation. This threshold is NOT the same cited
//     figure — fiction-author-dataset's own number is KEEP-side only, and
//     nothing in it implies an equally strong EXCLUDE-side discriminator at
//     the same cutoff. Measured instead from cmd/filterenginetune's
//     histogram against this session's own 20-author live OpenLibrary
//     corpus (`go run ./cmd/filterenginetune -histogram`, 2026-09, matched
//     GT records only): MaxEditionCount == 0 is 14.5% of confirmed CORE
//     records, versus 55.7% of confirmed EXCLUSION records and 48.0% of the
//     unlabeled/unknown pull mass — a real, substantial concentration in
//     exactly the noise this signal exists to suppress, at roughly 3-4x the
//     rate it appears in real work. Strict zero (not a wider <=1 band) is
//     the better of the two: the <=1 band's core false-positive rate
//     roughly doubles (to 23.1%) for only a modest gain in exclusion/unknown
//     coverage (to 68.0%/78.7%). This is the better THRESHOLD when the
//     exclude branch is used at all — cmd/filterenginetune's README has the
//     fuller finding that the exclude branch itself, at any weight tested,
//     trades noiseReduction for recall severely enough that it is NOT
//     currently recommended as a default; this citation only justifies the
//     cutoff value, not the decision to ship it.
//
// A cluster strictly between the two thresholds contributes nothing — this
// signal only ever grades the two tails it has real evidence for, not the
// ambiguous middle.
//
// cluster.go's MaxEditionCount doc has a real caution this signal's exclude
// branch has to take seriously: zero is documented as "unknown/not
// applicable", not "definitely noise", because OpenLibrary reporting no
// edition_count and OpenLibrary reporting a genuine edition_count of 0 are
// indistinguishable in this pipeline (internal/metadata/openlibrary/client.go
// only ever sets EditionCount when e.EditionCount > 0). This signal's
// exclude branch is an explicit, measured bet that in practice — on this
// dataset — that ambiguity resolves toward noise far more often than toward
// an under-indexed real book, not a claim that the ambiguity has been
// resolved. See cmd/filterenginetune's README for the confusion-matrix
// evidence this bet is checked against, including the named true-negative
// and false-negative fixtures every configuration is re-verified on.
//
// Signal.Weight() returns 0 for this signal, not a real magnitude: unlike
// every other signal in this package, there is no single "the" weight to
// report — keepWeight and excludeWeight are independent, configured
// separately, and can differ in both sign and magnitude. Decide never reads
// Signal.Weight() for scoring (only the Weight field on each emitted
// FilterObservation), so this costs nothing at runtime; it only means this
// signal cannot be dropped into DefaultSignals() and checked by
// TestRegistryIsVetoOnlyAtV1's Weight()-accessor assertion, which is
// correct — it isn't a v1 veto-only signal and was never meant to pass that
// check.
type ClusterEditionCountSignal struct {
	keepWeight    float64
	excludeWeight float64

	keepMinEditionCount    int
	excludeMaxEditionCount int
}

// NewClusterEditionCountSignal returns a cluster-edition-count signal with
// independently configured keep/exclude weights and thresholds. keepWeight
// should be positive (keep-direction), excludeWeight negative
// (exclude-direction) — the signal does not enforce this, since
// cmd/filterenginetune's whole purpose is searching this space, including
// configurations that turn one branch off entirely by setting its weight to
// 0. excludeMaxEditionCount must be less than keepMinEditionCount or every
// cluster would fire both branches at once; this constructor does not
// enforce that either, for the same reason.
func NewClusterEditionCountSignal(keepWeight, excludeWeight float64, keepMinEditionCount, excludeMaxEditionCount int) *ClusterEditionCountSignal {
	return &ClusterEditionCountSignal{
		keepWeight: keepWeight, excludeWeight: excludeWeight,
		keepMinEditionCount: keepMinEditionCount, excludeMaxEditionCount: excludeMaxEditionCount,
	}
}

func (s *ClusterEditionCountSignal) ID() string      { return "cluster.editionCountSupport" }
func (s *ClusterEditionCountSignal) Weight() float64 { return 0 }

func (s *ClusterEditionCountSignal) Observe(c Candidate, ctx *Context) []models.FilterObservation {
	if c.Book == nil || c.Cluster == nil {
		return nil
	}
	switch {
	case c.Cluster.MaxEditionCount >= s.keepMinEditionCount:
		return []models.FilterObservation{{
			Signal:     s.ID(),
			Weight:     s.keepWeight,
			Confidence: 1,
			Reason: fmt.Sprintf("cluster %q has max edition_count=%d (>= %d), strong signal of a real catalogued work",
				c.Cluster.Key, c.Cluster.MaxEditionCount, s.keepMinEditionCount),
		}}
	case c.Cluster.MaxEditionCount <= s.excludeMaxEditionCount:
		return []models.FilterObservation{{
			Signal:     s.ID(),
			Weight:     s.excludeWeight,
			Confidence: 1,
			Reason: fmt.Sprintf("cluster %q has max edition_count=%d (<= %d), consistent with thin-catalogue noise",
				c.Cluster.Key, c.Cluster.MaxEditionCount, s.excludeMaxEditionCount),
		}}
	default:
		return nil
	}
}
