package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACheckStateRoundAnInstallOvertakesRecomputesBeforePublishing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	before := lastEventID(t, rig.database)
	computed := 0
	rig.settler.hooks.afterCompute = func(string) {
		computed++
		if computed == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install during check-state computation: %v", err)
			}
		}
	}
	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(context.Background()), rig.issue)
	if !ran || failed || owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t", ran, failed, owed)
	}
	if computed != 2 {
		t.Fatalf("computed %d rounds, want the whole round repeated under the install", computed)
	}
	wantEvents(t, "the recomputed round", checkStateEventsAfter(t, rig.database, before),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "after install", rig, "k1", eachHeadH1)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoInstallsLeaveCheckStateDebtAndPublishNothing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	before := lastEventID(t, rig.database)
	computed := 0
	rig.settler.hooks.afterCompute = func(string) {
		computed++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, computed)); err != nil {
			t.Errorf("install during check-state computation: %v", err)
		}
	}
	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(context.Background()), rig.issue)
	if !ran || failed || !owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t, want pending work without a failure", ran, failed, owed)
	}
	if events := checkStateEventsAfter(t, rig.database, before); len(events) != 0 {
		t.Fatalf("the overtaken round published %v, want none", eventLines(events))
	}
	if marks := marksOf(t, rig.database, rig.issue); marks == 0 {
		t.Fatal("the overtaken round cleared its debt")
	}
	if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatal("the overtaken round stored a check-state row")
	}
}

type supersessionSchemaTraceKey struct{}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallAfterACISupersessionCommitRepeatsTheRoundAndKeepsItsMarks(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig, fallback := checkStatesSupersessionSchemaRig(t)
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	before := lastEventID(t, rig.database)
	marking, moved := false, false
	trace := &sweepQueryTrace{
		match: func(ctx context.Context, sql string) bool {
			return ctx.Value(supersessionSchemaTraceKey{}) == true &&
				(strings.Contains(sql, "update check_results set ci_superseded") || sql == "commit" || sql == "rollback")
		},
		end: func(sql string, data pgx.TraceQueryEndData) {
			switch {
			case strings.Contains(sql, "update check_results set ci_superseded"):
				marking = data.Err == nil
			case sql == "commit":
				if marking && data.Err == nil && !moved {
					moved = true
					if err := pmdoc.Install(installed); err != nil {
						t.Errorf("install after the first supersession committed: %v", err)
					}
				}
				marking = false
			case sql == "rollback":
				marking = false
			}
		},
	}
	served, _ := newSettlerServer(t, storetest.TracedStore(t, rig.database, trace))
	computed, attempts := 0, 0
	settler := rig.settlerOf(t, served.deps, "the settler overtaken after a supersession commit", checkStatesHooks{
		afterMarks: func(string) {
			attempts++
			if attempts == 2 {
				wantCheckStatesSchemaMarks(t, rig, fallback, 1)
				if events := checkStateEventsAfter(t, rig.database, before); len(events) != 0 {
					t.Fatalf("before repeating the overtaken round, published %v, want none", eventLines(events))
				}
			}
		},
		afterCompute: func(string) {
			computed++
			if computed == 1 {
				if !moved {
					t.Fatal("the first round committed no supersession before the install")
				}
				wantCheckStatesSchemaMarks(t, rig, fallback, 1)
			} else {
				wantCheckStatesSchemaMarks(t, rig, fallback, 2)
			}
		},
	})
	ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), supersessionSchemaTraceKey{}, true)
	ran, failed, owed := settler.settle(ctx, rig.issue)
	if computed < 2 {
		t.Fatalf("computed %d rounds after a committed mark and an install, want the overtaken round repeated before publication", computed)
	}
	if !ran || failed || owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t", ran, failed, owed)
	}
	wantCheckStatesSchemaMarks(t, rig, fallback, 2)
	wantEvents(t, "the repeated round after the first mark committed", checkStateEventsAfter(t, rig.database, before),
		stateWant{"k3", eachHeadH1, "no", "fail"}, stateWant{"k4", eachHeadH1, "no", "fail"})
	for _, check := range []string{"k3", "k4"} {
		wantPublishedIsComputed(t, "after the supersession install", rig, check, eachHeadH1)
	}
	rig.owe(t, rig.issue)
	if events := settleBy(t, rig, settler); len(events) != 0 {
		t.Fatalf("a later round repeated the publication: %v", eventLines(events))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallBeforeACISupersessionCommitStoresNoMarkInThatAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig, fallback := checkStatesSupersessionSchemaRig(t)
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	before := lastEventID(t, rig.database)
	moved := false
	trace := &sweepQueryTrace{
		match: func(ctx context.Context, sql string) bool {
			return ctx.Value(supersessionSchemaTraceKey{}) == true && strings.Contains(sql, "update check_results set ci_superseded")
		},
		end: func(_ string, data pgx.TraceQueryEndData) {
			if data.Err == nil && !moved {
				moved = true
				if err := pmdoc.Install(installed); err != nil {
					t.Errorf("install before the supersession commit: %v", err)
				}
			}
		},
	}
	served, _ := newSettlerServer(t, storetest.TracedStore(t, rig.database, trace))
	computed, attempts := 0, 0
	settler := rig.settlerOf(t, served.deps, "the settler overtaken before a supersession commit", checkStatesHooks{
		afterMarks: func(string) {
			attempts++
			if attempts == 2 {
				wantCheckStatesSchemaMarks(t, rig, fallback, 0)
				if events := checkStateEventsAfter(t, rig.database, before); len(events) != 0 {
					t.Fatalf("the overtaken attempt published %v, want none", eventLines(events))
				}
			}
		},
		afterCompute: func(string) {
			computed++
			if computed == 1 {
				if !moved {
					t.Fatal("the first round reached no supersession update before its commit")
				}
				wantCheckStatesSchemaMarks(t, rig, fallback, 0)
			}
		},
	})
	ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), supersessionSchemaTraceKey{}, true)
	ran, failed, owed := settler.settle(ctx, rig.issue)
	if !ran || failed || owed || computed < 2 {
		t.Fatalf("settle ran=%t failed=%t owed=%t computed=%d, want the overtaken attempt repeated", ran, failed, owed, computed)
	}
	wantCheckStatesSchemaMarks(t, rig, fallback, 2)
	wantEvents(t, "the round after the mark's commit was overtaken", checkStateEventsAfter(t, rig.database, before),
		stateWant{"k3", eachHeadH1, "no", "fail"}, stateWant{"k4", eachHeadH1, "no", "fail"})
	for _, check := range []string{"k3", "k4"} {
		wantPublishedIsComputed(t, "after the supersession commit retry", rig, check, eachHeadH1)
	}
}

func checkStatesSupersessionSchemaRig(t *testing.T) (*checkStatesRig, []string) {
	t.Helper()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, "lint", 901, "completed", "success", ciRunCompletedAt)
	var fallback []string
	for _, check := range []string{"k3", "k4"} {
		response := recordResult(t, rig.handler, rig.issue, resultBody(check, "pass", eachHeadH1, map[string]any{"role": "tester"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s's result while its job is absent: %d %s", check, response.Code, response.Body.String())
		}
		fallback = append(fallback, decodeBody[recordedResult](t, response).Result.ID)
	}
	settleOwed(t, rig)
	wantCheckStatesSchemaMarks(t, rig, fallback, 0)
	for _, check := range []string{"k3", "k4"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "yes" {
			t.Fatalf("before CI ran, %s was published as %+v (held=%t), want the agent's pass", check, row, held)
		}
	}
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 903, "completed", "failure", ciRunCompletedAt)
	return rig, fallback
}

func wantCheckStatesSchemaMarks(t *testing.T, rig *checkStatesRig, fallback []string, want int) {
	t.Helper()
	var total, marked, unmarked int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where ci_superseded = $2 and ci_superseding_run_id =
		           case check_block_id when 'k3' then 902 when 'k4' then 903 end),
		       count(*) filter (where ci_superseded = 0 and ci_superseding_run_id = 0)
		from check_results where id::text = any($1)`,
		fallback, int16(ciSupersededFailure)).Scan(&total, &marked, &unmarked); err != nil {
		t.Fatalf("read the committed CI supersessions: %v", err)
	}
	if total != 2 || marked != want || unmarked != 2-want {
		t.Fatalf("stored %d supersession marks, want %d (unmarked=%d total=%d, want %d and 2)", marked, want, unmarked, total, 2-want)
	}
}
