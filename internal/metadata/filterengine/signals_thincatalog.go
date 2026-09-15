package filterengine

import (
	"fmt"

	"github.com/vavallee/bindery/internal/models"
)

// ThinCatalogSignal is spec/bindery.md §5's "thin-catalog / no-subjects
// (negative, weak)" signal: "edition_count low AND subject count low,
// cluster-wide" — explicitly a combined, corroborating pair, not
// edition-count judged alone. This is distinct from
// ClusterEditionCountSignal's exclude branch (edition-count only), which an
// audit against this spec found was the only exclude-direction signal Phase
// 2 actually built. Testing them separately (and combined) is the point:
// the spec's own framing of this as "weak" and requiring both dimensions
// together suggests it should be a gentler, more precise instrument than a
// single-dimension veto-strength cutoff — worth measuring rather than
// assuming.
type ThinCatalogSignal struct {
	weight          float64
	maxEditionCount int
	maxSubjectCount int
}

func NewThinCatalogSignal(weight float64, maxEditionCount, maxSubjectCount int) *ThinCatalogSignal {
	return &ThinCatalogSignal{weight: weight, maxEditionCount: maxEditionCount, maxSubjectCount: maxSubjectCount}
}

func (s *ThinCatalogSignal) ID() string      { return "cluster.thinCatalog" }
func (s *ThinCatalogSignal) Weight() float64 { return s.weight }

func (s *ThinCatalogSignal) Observe(c Candidate, ctx *Context) []models.FilterObservation {
	if c.Book == nil || c.Cluster == nil {
		return nil
	}
	if c.Cluster.MaxEditionCount > s.maxEditionCount {
		return nil
	}
	if c.Cluster.MaxSubjectCount > s.maxSubjectCount {
		return nil
	}
	return []models.FilterObservation{{
		Signal:     s.ID(),
		Weight:     s.weight,
		Confidence: 1,
		Reason: fmt.Sprintf("cluster %q has max edition_count=%d (<=%d) AND max subject_count=%d (<=%d) — thin on both axes, weak corroborating noise evidence",
			c.Cluster.Key, c.Cluster.MaxEditionCount, s.maxEditionCount, c.Cluster.MaxSubjectCount, s.maxSubjectCount),
	}}
}
