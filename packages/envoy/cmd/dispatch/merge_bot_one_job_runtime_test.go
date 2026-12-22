package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestMergeBotOneJobLandRead(t *testing.T) {
	for _, row := range []struct {
		name, failure string
		want          mergebot.StagingVerdict
	}{
		{"matching_label_without_inputs", "one", mergebot.StagingSplits},
		{"unrelated_package", "unrelated", mergebot.StagingSplits},
		{"missing_artifact", "missing", mergebot.StagingSplits},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startMergeBotRuntime(t, "land", runtimeScenario{Name: row.name, Failure: row.failure, OneCIJob: true})
			s := h.awaitStaging("the first group verdict", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
			left, err := mergebotstore.New(h.database.Pool).DayStagingLeft(t.Context(), runtimeRepo, s.StartedAt)
			if err != nil {
				t.Fatal(err)
			}
			left = slices.DeleteFunc(left, func(l mergebot.StagingLeftTold) bool { return l.Staging != s.ID })
			if s.Verdict != row.want || len(s.Pushes) != 1 || len(s.Pushes[0].Retry) != 0 {
				t.Fatalf("staging %+v: want %s and no keyed retry", s, row.want)
			}
			if len(left) != 0 {
				t.Fatalf("evidence without input files named a member: %+v", left)
			}
			causes, err := mergebotstore.New(h.database.Pool).RunCausesBetween(t.Context(), runtimeRepo, s.StartedAt, s.EndedAt.Add(time.Microsecond))
			if err != nil {
				t.Fatal(err)
			}
			if row.failure == "one" && !slices.ContainsFunc(causes, func(c mergebot.RunCause) bool {
				return c.Run == s.Pushes[0].Run && c.Verdict == "unknown" && len(c.Named) == 0 &&
					slices.Equal(c.Tests, []string{"//tools/tagged-tests:ci_acceptance_failure"})
			}) {
				t.Fatalf("cause lost the failed target or attributed it: %+v", causes)
			}
		})
	}
}

func TestMergeGroupCIAndDispatchResultsAreIndependent(t *testing.T) {
	t.Run("control_agent_pass_substituted_for_failed_ci", func(t *testing.T) {
		merged, recorded := groupCIAndDispatch(t, "ci", true, true, false)
		if !merged || recorded != 1 || checkGroupCIAndDispatch(true, merged, recorded) == nil {
			t.Fatalf("substituting the recorded pass did not defeat the no-merge assertion: merged=%t, recorded=%d", merged, recorded)
		}
	})
	t.Run("control_green_ci_substituted_for_dispatch_result", func(t *testing.T) {
		merged, recorded := groupCIAndDispatch(t, "ci", false, false, true)
		if !merged || recorded != 1 || checkGroupCIAndDispatch(false, merged, recorded) == nil {
			t.Fatalf("copying green CI did not defeat the missing-result assertion: merged=%t, recorded=%d", merged, recorded)
		}
	})
	for _, name := range []string{"ci", "ci-ok"} {
		for _, red := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/red=%t", name, red), func(t *testing.T) {
				t.Parallel()
				merged, recorded := groupCIAndDispatch(t, name, red, false, false)
				if err := checkGroupCIAndDispatch(red, merged, recorded); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func groupCIAndDispatch(t *testing.T, name string, red, substituteAgentPass, substituteCIPass bool) (bool, int) {
	t.Helper()
	const verification = ":::check{#manual when=\"before_merge\" negative_control=\"Remove the guarded behavior.\"}\nThe manual test passes.\n:::\n"
	scenario := runtimeScenario{Name: "ci-dispatch-independence", Pulls: 1, OneCIJob: name == "ci", Verification: verification}
	recordPass := func(h *mergeBotRuntime) {
		h.cli("result", "--issue", "ACME-1", "--check", "manual", "--verdict", "pass",
			"--commit", h.pulls[0].Head, "--negative-control", "Removed the guarded behavior and the test failed.")
	}
	countPasses := func(h *mergeBotRuntime) int {
		var recorded int
		if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key='ACME-1' and check_block_id='manual' and verdict='pass'`).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded
	}
	if red {
		scenario.Failure = "missing"
		scenario.BeforePublish = func(h *mergeBotRuntime) {
			recordPass(h)
			if substituteAgentPass && countPasses(h) == 1 {
				h.mu.Lock()
				h.scenario.Failure = ""
				h.mu.Unlock()
			}
		}
	}
	h := startMergeBotRuntime(t, "land", scenario)
	s := h.awaitStaging("land-mode decision", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	h.mu.Lock()
	merged := h.pulls[0].Merged
	h.mu.Unlock()
	if substituteCIPass && s.Verdict == mergebot.StagingPassed && merged {
		recordPass(h)
	}
	recorded := countPasses(h)
	t.Logf("%s group %s, merged=%t, recorded Dispatch passes=%d", name, s.Verdict, merged, recorded)
	return merged, recorded
}

func checkGroupCIAndDispatch(red, merged bool, recorded int) error {
	wantRecords := 0
	if red {
		wantRecords = 1
	}
	if merged == red || recorded != wantRecords {
		return fmt.Errorf("merged=%t, Dispatch passes=%d; want merge=%t and %d recorded passes", merged, recorded, !red, wantRecords)
	}
	return nil
}
