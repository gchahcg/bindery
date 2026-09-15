# filterenginetune

Offline #2235 Phase 2 tuning harness (`experiment/2235-phase2-tuning` — never
part of the Phase 1 PR, never shipped). Replays the 20 fiction-author-dataset
authors' cached OpenLibrary snapshots (`/tmp/bindery-2235-live/*.json`,
refetched by `./refetch`) through the **real, shipped** engine —
`api.FilterEngineSignals()` (the exact split `fetchAuthorBooks` itself
evaluates, sourced from `filterengine.DefaultSignals()`),
`api.ApplyAuthorMajorityLanguageFallback`, `filterengine.BuildClusters`,
`filterengine.Decide` — plus the experimental bidirectional
`ClusterEditionCountSignal`, all combined into one `Decide` call per
candidate, never a partial stand-in of the pipeline.

```
go run ./cmd/filterenginetune -gt /path/to/fiction-author-dataset/data/works.csv \
  -snapdir /tmp/bindery-2235-live \
  -exclude -800 -clusterKeepWeight 300 -clusterKeepMin 3 -clusterExcludeWeight -1000 -clusterExcludeMax 0
```

`-histogram` prints the MaxEditionCount-by-ground-truth-class table used to
justify `signals_cluster.go`'s exclude-branch threshold instead of guessing.

## REVIEW-band handling (disclosed, not silent)

This tool treats **REVIEW identically to KEEP** everywhere in its metrics
(`effectiveBand`). That is a deliberate choice, made explicit here because
the alternative (REVIEW as a false negative) was the actual audited bug in
the previous round.

Why KEEP and not something in between: Phase 1's API enforcement
(`validateScoreThresholds`) keeps REVIEW unreachable in production today, but
if a nonzero-threshold profile ever did reach it, **nothing downstream of
`Decide` currently quarantines a REVIEW-banded candidate** — there is no
review queue, no separate UI surface, no code path that treats REVIEW
differently from KEEP once `fetchAuthorBooks`'s `band == filterengine.BandExclude`
check passes it through. A REVIEW verdict is created and monitored exactly
like a KEEP one under the code that exists right now. Scoring it as a
survivor in this tool's metrics matches what the actual unguarded pipeline
would do today, not an assumption about a curation UI that isn't built.

One consequence: `rowSurvival` (a separate JS-reference metric distinguishing
KEEP-only from KEEP-or-REVIEW) collapses to being identical to `recall` under
this convention and isn't reported separately — there's no second band left
to distinguish it from.

## Known data limitation: no per-work edition data

`./refetch` fetches each author's work list (title, language, edition count,
genres, release date) but not per-work editions (ISBN, page count) — that
needs one `GetEditions` call per work, and this corpus is ~3,900 raw records
across 20 authors, a different order of magnitude of live-fetch time than
the works-list fetch. `MissingISBNSignal` and `MinPagesSignal` are still
wired into every evaluation (the real, unmodified signal set) but stay
structurally inert against these snapshots: `Candidate.Editions` is always
nil, and `ctx.SkipMissingISBN`/`ctx.MinPages` stay at their zero-value
defaults, which is exactly the "lookup not attempted, do not enforce"
semantics both signals' own docs already define for a failed live lookup —
not a special case invented for this tool.

## Known data limitation: OpenLibrary's 200-result search-enrichment cap

`internal/metadata/openlibrary/client.go`'s `resultLimit = 200` means
`ReleaseDate` (and `EditionCount`) is only backfilled for the first 200 of an
author's works that OpenLibrary's search API matches — a **real, pre-existing
production limitation**, not an artifact of this tool. It matters here
because `-skipMissingDate` on a large-catalogue author (Nora Roberts: 471 GT
matches, only 200 ever eligible for `ReleaseDate`) produces false negatives
dominated by this coverage gap rather than genuine "no release date"
evidence — enabling it moved `recall` from 91.9% to 77.7% almost entirely via
Nora Roberts alone (her `fn` went from 0 to 83). This tool defaults
`-skipMissingDate=false` for that reason: the flag exists and works
correctly, but leaving it on by default would make the primary
recall/precision/noiseReduction comparison misleading rather than more
complete. `-skipPartBooks` has no equivalent risk (title-only, no coverage
dependency) and defaults on.

## Results (2026-09, all 20 authors, matched-by-title against `data/works.csv`)

| Config | recall | precisionLenient | noiseReduction | named FNs recovered | named TNs still excluded |
|---|---|---|---|---|---|
| Phase 1 baseline (junk+lang+noise only, old tool) | 91.9% | 63.7% | 43.7% | 0/4 | 4/4 |
| **This tool, cluster off** (+ real PartBookSignal) | 91.9% | 65.9% | 49.1% | 0/4 | 4/4 |
| A: keep-only (w=300, min=3, exclude=-800) | 93.8% | 66.1% | 43.2% | 0/4 | 4/4 |
| B: exclude-only (w=-1000, max=0, default thresholds) | 79.4% | 77.6% | 79.8% | 0/4 | 4/4 |
| D: bidirectional (A + B combined, exclude=-800) | 81.3% | 77.6% | 73.9% | 0/4 | 4/4 |
| F: keep-only, min=1 (diagnostic — see below) | 98.0% | 66.5% | 18.7% | **4/4** | **2/4 (regression)** |

**Clean, low-risk finding, independent of the cluster signal question**:
wiring the real `PartBookSignal` into the evaluation at all (the previous
tool's #1 audited gap — it only exercised junk/language/providerNoise) is a
strict improvement with zero recall cost: +2.2pp precisionLenient, +5.4pp
noiseReduction, `recall` and both TP/FN counts byte-identical to the Phase 1
baseline. This isn't a Phase 2 experiment; it's Phase 1's own already-shipped
signal that the old validation tooling simply never turned on.

**The cluster signal is a real trade-off machine, not a clean win, at every
strength tested**:
- Keep-only (A) buys a small recall gain by *costing* noiseReduction: exactly
  because widening `exclude_threshold` to let a +300 vote rescue a single
  veto also lets that same +300 rescue the ~10% of *noise* clusters that
  happen to carry `MaxEditionCount >= 3` (the histogram's own numbers: 90%
  of noise is thin, so 10% isn't). +176 unlabeled records survive that
  shouldn't.
- Exclude-only (B) buys the largest noiseReduction gain by *costing* recall:
  a real, substantial 12.5pp, concentrated in works whose `MaxEditionCount`
  reads as 0 — a number this pipeline cannot distinguish from "OpenLibrary
  never reported edition_count for this work" (see `signals_cluster.go`'s
  doc and `cluster.go`'s own caution on this exact ambiguity).
- Bidirectional (D) doesn't beat either pure strategy — it sits between both
  on every metric rather than compounding either's benefit.

**None of the four originally-named false negatives (Sixth of the Dusk,
Children of the Nameless, Hyperthief, Randomize) are recoverable by this
signal at any threshold that doesn't also break the named true negatives.**
All four have `EditionCount` of 1 or 2 — below any keep-branch gate that
avoids re-admitting known junk. Config F is the concrete proof: loosening
`keepMin` to 1 (the only threshold low enough to catch all four) recovers
them, but also re-admits 2 of the 4 named true negatives (Robert Jordan's
"The Strike at Shayol Ghul" and "The Further Chronicles of Conan" — both
also `EditionCount == 1`). These four false negatives and two of the four
true negatives are **identical on the one feature this signal reads**; edition
count cannot separate them. Solving these four specifically needs different
evidence (cross-provider corroboration, human review, or a signal that reads
something other than catalogue thinness) — not further weight/threshold
search on this signal.

## Recommendation

1. Propose enabling `PartBookSignal` participation in any future validation
   write-up — it is a strict win already available in the shipped Phase 1
   engine, not a Phase 2 ask.
2. Do not propose the bidirectional cluster signal (in any tested
   configuration) as a default yet. Every configuration that moves
   noiseReduction meaningfully also moves recall meaningfully in the wrong
   direction, and vice versa — this is real, disclosed, and not something a
   different weight number resolves, since the underlying feature
   (`MaxEditionCount`) genuinely cannot separate several of this dataset's
   own named fixtures from each other.
3. If Phase 2 is pursued further, the next experiment worth running is a
   feature this signal doesn't have yet — cross-provider corroboration
   (Hardcover) or genre/subject evidence — rather than a finer
   `MaxEditionCount` threshold search, which this round's results show has
   already found its real ceiling on this dataset.
