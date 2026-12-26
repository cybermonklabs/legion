package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestReaderProbeNeedsAnUnambiguousRequestBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		bounds     []pgmigrate.EffectiveLockTimeout
		passed     bool
		unresolved bool
	}{
		{"single_500ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 500 * time.Millisecond}}, true, false},
		{"same_500ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 500 * time.Millisecond}, {Known: true, Duration: 500 * time.Millisecond}}, true, false},
		{"single_100ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 100 * time.Millisecond}}, false, false},
		{"500ms_then_100ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 500 * time.Millisecond}, {Known: true, Duration: 100 * time.Millisecond}}, false, true},
		{"100ms_then_500ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 100 * time.Millisecond}, {Known: true, Duration: 500 * time.Millisecond}}, false, true},
		{"unknown_after_500ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 500 * time.Millisecond}, {Reason: "dynamic setting"}}, false, true},
		{"unbounded_after_500ms", []pgmigrate.EffectiveLockTimeout{{Known: true, Duration: 500 * time.Millisecond}, {Known: true}}, false, true},
		{"unexplained_wait", nil, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			j := judgement{Migration: "reader_requests.up.sql", RunnerTimeout: 5 * time.Second,
				Probes: []probeResult{{Run: "unheld things", Relation: "things", Kind: holdRead, Trigger: "granted",
					LockTimeout: 2 * time.Second, Took: 700 * time.Millisecond, ObservedWaiting: true}}}
			for _, bound := range row.bounds {
				s := statementOf("lock table things in access exclusive mode", "things", "AccessExclusiveLock", bound.Duration)
				s.Requests[0].Timeout = bound
				j.Statements = append(j.Statements, s)
			}
			r := judge(j)
			if r.ReadProbe.passed() != row.passed {
				t.Fatalf("reader verdict = %+v, want passed %t", r.ReadProbe, row.passed)
			}
			var out bytes.Buffer
			r.write(&out)
			if row.unresolved && (!strings.Contains(out.String(), "unresolved") || !strings.Contains(out.String(), "things ACCESS SHARE")) {
				t.Errorf("the consumer cannot see unresolved attribution:\n%s", out.String())
			}
			if row.name == "500ms_then_100ms" && readerProbeTimeout(j.Statements, "things", j.RunnerTimeout) != 2*time.Second {
				t.Error("the reader's observation timeout must remain separate from the unresolved judged bound")
			}
		})
	}
}

func TestReaderProbeRejectsUnresolvedRequestBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, first, second string
		passed              bool
		timeout             time.Duration
	}{
		{"different_bounds", "500ms", "100ms", false, 2 * time.Second},
		{"same_bound", "500ms", "500ms", true, 2 * time.Second},
		{"prior_nonconflicting_read", "", "100ms", false, 1600 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			prefix := "select id from things;\n"
			if row.first != "" {
				prefix = "set local lock_timeout = '" + row.first + "';\nsavepoint before_lock;\nlock table things in access exclusive mode;\nrollback to before_lock;\n"
			}
			sql := prefix + "set local lock_timeout = '" + row.second + "';\nlock table things in access exclusive mode;\nselect pg_sleep(0.8);\n"
			c, target := runtimeTarget(t, row.name, sql)
			run := c.timedRun(judgingContext(t), target, runOptions{Kind: "unheld", Relation: target.Catalog.byName["things"], Probes: true})
			r := runtimeReport(t, target, run)
			if !slices.ContainsFunc(run.Probes, func(p probeResult) bool {
				return p.Kind == holdRead && p.ObservedWaiting && p.Took > 600*time.Millisecond && p.Took <= time.Second && !p.TimedOut && p.Err == "" && p.LockTimeout == row.timeout
			}) {
				t.Fatalf("no real reader distinguished the second request's 600ms limit from the first request's 1s limit: %+v", run.Probes)
			}
			if r.ReadProbe.passed() != row.passed {
				t.Fatalf("reader verdict = %+v, want passed %t", r.ReadProbe, row.passed)
			}
			if row.name == "different_bounds" && !slices.ContainsFunc(r.ReadProbe.Failures, func(d diagnostic) bool { return strings.Contains(d.Detail, "unresolved") }) {
				t.Errorf("different request bounds did not produce an unresolved refusal: %+v", r.ReadProbe)
			}
		})
	}
}
