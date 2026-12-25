package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// probeIndex is the graph the probe's windows swap, as the probe names it.
const probeIndex = "public.embeddings_cosine_issue"

// scansOf is a plan that scans index, as EXPLAIN (FORMAT JSON) writes one.
func scansOf(index string) json.RawMessage {
	return json.RawMessage(`[{"Plan":{"Node Type":"Limit","Plans":[{"Node Type":"Index Scan","Index Name":"` + index + `"}]}}]`)
}

// probeWindowAt is a window the probe made, from start, with a swap of probeIndex at swapAt from
// OID 100 to OID 200, idx_scan readings at the given minutes with the given counts, one catalog
// read inside the window, and a plan read after its end that scans the index.
func probeWindowAt(start time.Time, readings map[int]int64, explainInside bool) window {
	minute := func(m int) time.Time { return start.Add(time.Duration(m) * time.Minute) }
	w := window{Name: "test", Start: start, End: minute(10), Swaps: []swap{{Index: probeIndex, At: minute(3), OIDBefore: 100, OIDAfter: 200}}}
	for _, m := range slices.Sorted(mapKeys(readings)) {
		oid := uint32(100)
		if m > 3 {
			oid = 200
		}
		w.Readings = append(w.Readings, IndexScan{ReadAt: minute(m), Index: probeIndex, OID: oid, IdxScan: readings[m]})
	}
	w.Statements = append(w.Statements, Statement{At: minute(1), Purpose: "idx_scan", SQL: sqlIndexScans})
	if explainInside {
		w.Statements = append(w.Statements, Statement{At: minute(5), Purpose: "diagnostic", SQL: "explain (analyze, format json) select 1", CanScan: true})
	}
	w.Plans = []Plan{{Kind: "issue", ExplainedAt: minute(11), Plan: scansOf("embeddings_cosine_issue")}}
	return w
}

func mapKeys(m map[int]int64) func(func(int) bool) {
	return func(yield func(int) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

// TestAProbeWindowIsJudgedByTheEvaluationsRules: the record the probe builds of a window it made,
// its swap's line, its idx_scan readings, its statements and the plan read after it, is judged by
// the evaluation's own window rules. Traffic after the swap passes; traffic before the swap alone,
// or none at all, fails on the replacement and on nothing else; an EXPLAIN (ANALYZE) inside the
// window fails on the timing rule, though its scans raise the counter.
func TestAProbeWindowIsJudgedByTheEvaluationsRules(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		readings map[int]int64
		explain  bool
		want     []string
	}{
		{"traffic after the swap", map[int]int64{0: 10, 2: 10, 5: 11, 9: 14}, false, nil},
		{"traffic before the swap alone", map[int]int64{0: 10, 2: 14, 5: 14, 9: 14}, false, []string{"replacement-scans"}},
		{"no traffic at all", map[int]int64{0: 10, 2: 10, 5: 10, 9: 10}, false, []string{"replacement-scans"}},
		{"an explain inside the window", map[int]int64{0: 10, 2: 10, 5: 11, 9: 12}, true, []string{"statement-in-window"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := probeWindowAt(start, row.readings, row.explain)
			got := failedRules(Verdict{Failures: w.judge()})
			if !slices.Equal(got, row.want) && !(len(got) == 0 && len(row.want) == 0) {
				t.Fatalf("the window failed on %v, want %v", got, row.want)
			}
		})
	}
}

// TestAProbeWindowWithoutItsPlanFailsThePlanRule: a window whose swapped graph no plan read after
// it scans fails on plan-scan, so a probe that read no plan cannot pass a window.
func TestAProbeWindowWithoutItsPlanFailsThePlanRule(t *testing.T) {
	t.Parallel()
	w := probeWindowAt(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC), map[int]int64{0: 10, 5: 11, 9: 14}, false)
	w.Plans[0].Plan = scansOf("embeddings_cosine")
	if got := failedRules(Verdict{Failures: w.judge()}); !slices.Equal(got, []string{"plan-scan"}) {
		t.Fatalf("the window failed on %v, want plan-scan alone", got)
	}
}

// TestTheProbeVerdictPassesOnlyOnEveryCount: the probe's verdict passes only when all six probes
// pass, the unaltered record passes, every altered copy fails on its own rule and both benign
// copies pass; it counts what it saw either way.
func TestTheProbeVerdictPassesOnlyOnEveryCount(t *testing.T) {
	t.Parallel()
	passing := func() probeSummary {
		s := probeSummary{UnalteredPassed: true, AlteredFailed: len(alteredCopies), BenignPassed: len(benignCopies),
			CopiesMade: len(alteredCopies) + len(benignCopies)}
		for range probeCount {
			s.Probes = append(s.Probes, probeResult{Pass: true})
		}
		return s
	}
	if v := passing().verdict(); !v.Pass || v.Probes != probeCount || v.AlteredFailed != 18 || v.BenignPassed != 3 || v.Check != "cf-production-probe" {
		t.Fatalf("a summary of every probe and copy as wanted gave %+v", v)
	}
	for name, change := range map[string]func(*probeSummary){
		"a failed probe":           func(s *probeSummary) { s.Probes[2].Pass = false },
		"a missing probe":          func(s *probeSummary) { s.Probes = s.Probes[1:] },
		"the unaltered record":     func(s *probeSummary) { s.UnalteredPassed = false },
		"an altered copy passing":  func(s *probeSummary) { s.AlteredFailed-- },
		"a benign copy failing":    func(s *probeSummary) { s.BenignPassed-- },
		"a copy made and not seen": func(s *probeSummary) { s.CopiesMade++ },
	} {
		s := passing()
		change(&s)
		if v := s.verdict(); v.Pass {
			t.Errorf("%s: the verdict passed: %+v", name, v)
		}
	}
}
