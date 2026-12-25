package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func parkedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	parkRoot(t, pool, "LEGION-ROOT")
}

func parkRoot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	parkedRootAt(t, pool, key, "backlog")
}

func parkedRootAt(t *testing.T, pool *pgxpool.Pool, key, status string) {
	t.Helper()
	until := fixedNow.Add(72 * time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: "root", Phase: phase.Done,
		Generation: 1, Status: status, Rank: "A", HandedOver: true, LingerUntil: &until, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

func assertNoDecisionControllerNotice(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if got := controllerNotices(t, pool); len(got) != 0 {
		t.Fatalf("controller notices = %#v, want none for the decision", got)
	}
}

func architectStartRows(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, effect := range effects(t, pool) {
		if start, ok := effect.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func architectStartTasks(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var tasks []string
	for _, start := range architectStartRows(t, pool) {
		tasks = append(tasks, start.Task)
	}
	return tasks
}

func readmitRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	readmit(t, pool, admission, "LEGION-ROOT")
}

func readmit(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
}

func TestAnAnswerOnAParkedRootChangesNoStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRootAt(t, pool, "LEGION-ROOT", status)
			fact := intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: record.AskQuestion, State: "answered", Actor: alice}
			for _, duplicate := range []bool{false, true} {
				got, err := applyRankedFact(t, t.Context(), pool, "dispatch", "dispatch-41", fact, admission.engine, admission)
				if err != nil || got.Refusal != nil || got.Duplicate != duplicate {
					t.Fatalf("apply the answer: %+v, %v; want no error or refusal and duplicate=%t", got, err, duplicate)
				}
			}
			if root := issue(t, pool, fact.Key); root.Status != status || root.Phase != phase.Done {
				t.Fatalf("answer moved root to %s at %s; want %s at done", root.Status, root.Phase, status)
			}
			for _, row := range effects(t, pool) {
				switch row.kind {
				case record.OutboxKindDispatchStatus, record.OutboxKindSupervise:
					t.Fatalf("answer queued %s (%+v); want no status write or start", row.kind, row.payload)
				}
			}
			assertNoDecisionControllerNotice(t, pool)
		})
	}
}

func TestNoRestartAskIsOpenedForAnyAnswer(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			const key = "LEGION-820"
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			parkedRootAt(t, pool, key, status)
			for i, fact := range []intake.Fact{
				intake.DispatchAskClosed{Key: key, Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: alice},
				intake.DispatchAskClosed{Key: key, Ask: "ask-r", Kind: record.AskQuestion, State: "resolved", Actor: alice},
				intake.DispatchAskClosed{Key: key, Ask: "ask-a", Kind: record.AskApproval, State: "answered", Actor: alice},
				intake.DispatchAskReply{Key: key, Ask: "ask-r", WaitingOn: "agent", Actor: alice, Comment: "reply-1"},
			} {
				if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", fmt.Sprintf("dispatch-%d", 40+i), fact, admission.engine, admission); err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := pool.QueryRow(t.Context(), "select count(*) from outbox where issue = $1 and kind = 'person_ask'", key).Scan(&count); err != nil || count != 0 {
				t.Fatalf("decisions queued %d Dispatch asks, %v; want none", count, err)
			}
		})
	}
}

func TestABacklogRootSetToTodoStartsItsArchitectOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-41",
		intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("apply the answer: %v", err)
	}
	readmitRoot(t, pool, admission)
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT", "") {
		t.Fatalf("architect starts %#v, want one normal start task without the answer", starts)
	}
}

func TestARootReadmittedOnAnOlderApprovalIsToldBothVersions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		approved int
		gate     config.DesignGate
	}{
		{"an approval of an older version", 3, config.DesignGateRootIssues},
		{"an approval of the latest version", 4, config.DesignGateRootIssues},
		{"gates.design off", 3, config.DesignGateOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: tc.gate.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(tc.approved)}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
			})
			readmitRoot(t, pool, admission)
			starts := architectStartRows(t, pool)
			wantApproved, wantLatest := 3, 4
			if tc.approved == 4 || tc.gate == config.DesignGateOff {
				wantApproved, wantLatest = 0, 0
			}
			assertStartApproval(t, starts, record.DesignStepSpec, wantApproved, wantLatest)
			if !strings.HasSuffix(starts[0].Task, architectStart(t, pool, admission, "LEGION-ROOT", "")) {
				t.Fatalf("start task lost the root's first task: %q", starts[0].Task)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if gates, err := records.GatesOf(ctx, tx, "LEGION-ROOT"); err != nil || len(gates) != 0 {
					t.Fatalf("gates after the re-admission = %#v, %v; want them cleared with the old generation", gates, err)
				}
				if approved, latest, err := records.ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != wantApproved || latest != wantLatest {
					t.Fatalf("kept approval after the start = %d, %d, %v; want %d, %d, which only the start's delivery forgets",
						approved, latest, err, wantApproved, wantLatest)
				}
			})
		})
	}
}

func TestAReadmissionKeepsOrDropsTheApprovalAnEarlierKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
		gate   *record.DesignGate
		keeps  bool
	}{
		{"an armed gate approved at its latest version", config.DesignGateRootIssues,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)}, false},
		{"an armed gate approved at no version", config.DesignGateRootIssues, &record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4}, false},
		{"an armed policy and no gate", config.DesignGateRootIssues, nil, true},
		{"gates.design off and no gate", config.DesignGateOff, nil, false},
		{"gates.design off and a stale approval", config.DesignGateOff,
			&record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(3)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: tc.policy.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := records.KeepReadmittedApproval(ctx, tx, "LEGION-ROOT", record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 3}); err != nil {
					t.Fatalf("keep the earlier re-admission's pair: %v", err)
				}
				if tc.gate != nil {
					if err := records.PutGate(ctx, tx, *tc.gate); err != nil {
						t.Fatalf("put the gate: %v", err)
					}
				}
			})
			readmitRoot(t, pool, admission)
			want := 0
			if tc.keeps {
				want = 2
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if approved, _, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != want {
					t.Fatalf("kept approval after the re-admission = %d, %v; want %d", approved, err, want)
				}
			})
		})
	}
}

func TestARootReadmittedTwiceWithNoStartDeliveredIsStillToldBothVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, nil)
	admission.now = func() time.Time { return fixedNow }
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(3)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	readmitRoot(t, pool, admission)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, 3, 4)
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("finish the first start without delivering: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from slots"); err != nil {
		t.Fatalf("free the slot: %v", err)
	}
	parkedRoot(t, pool)
	apply(t, pool, admission, "readmitted-again", intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: 9, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, 3, 4)
}

func assertStartApproval(t *testing.T, starts []record.SuperviseRequest, step record.DesignStep, approved, latest int) {
	t.Helper()
	if len(starts) != 1 {
		t.Fatalf("architect starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if approved == 0 {
		if start.Kept != nil && start.Kept.Approved != 0 || strings.Contains(start.Task, "A person approved version") {
			t.Fatalf("unexpected stale approval: %+v in %q", start.Kept, start.Task)
		}
		return
	}
	if kept := start.Kept; kept == nil || kept.Step.OrSpec() != step || kept.Approved != approved || kept.Latest != latest {
		t.Fatalf("kept approval = %+v, want %s versions %d and %d", kept, step, approved, latest)
	}
	for _, detail := range []string{step.Document(), fmt.Sprintf("version %d", approved), fmt.Sprintf("version %d", latest), "dispatch request-approval"} {
		if !strings.Contains(start.Task, detail) {
			t.Errorf("start task %q omits %q", start.Task, detail)
		}
	}
}

func TestTheKeptApprovalOfAReadmittedRootIsThePersonsAndNotTheBasis(t *testing.T) {
	t.Parallel()
	basis := record.GateBasis{Issue: "LEGION-UP", ArtifactID: "artifact-up", Version: 3, Approval: record.EventMark{Seq: 40, At: fixedNow},
		Approver: "user:alice", RegisteredAt: fixedNow}
	personal := record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(2),
		ApprovedMark: record.EventMark{Seq: 3, At: fixedNow}}
	closed := record.CloseBasis(record.OpenOnBasis(personal, basis))
	closed.LatestVersion = 5
	for _, tc := range []struct {
		name     string
		gate     record.DesignGate
		latest   int
		approved int
	}{
		{"a step open on a basis that keeps the person's approval of version 2", record.OpenOnBasis(personal, basis), 4, 2},
		{"a step open on a basis with no person's approval",
			record.OpenOnBasis(record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 4}, basis), 0, 0},
		{"a step whose basis a new version closed", closed, 5, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			parkedRoot(t, pool)
			seedGate(t, pool, tc.gate)

			readmitRoot(t, pool, admission)

			assertStartApproval(t, architectStartRows(t, pool), record.DesignStepSpec, tc.approved, tc.latest)
			inTx(t, pool, func(tx pgx.Tx) {
				if approved, _, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != tc.approved {
					t.Fatalf("kept approval after the re-admission = %d, %v; want %d", approved, err, tc.approved)
				}
			})
		})
	}
}

func assertGateNotice(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind, actor, ref string) record.Notice {
	t.Helper()
	got := gateNotices(t, pool, key, kind)
	if len(got) != 1 || got[0].Actor != actor || got[0].Ref != ref {
		t.Fatalf("%s notices of %s = %#v, want one naming actor %q and ref %q", kind, key, got, actor, ref)
	}
	return got[0]
}

func TestAGateOpenedByPolicyNamesNoPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateOff.Steps()}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, nil)
	admission.now = func() time.Time { return fixedNow }
	seedSlotted(t, pool, "LEGION-4020", "A")
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "registered-off",
		intake.GateRegistered{Issue: "LEGION-4020", ArtifactID: "artifact-root", Version: 3, ApprovedVersion: 3, ReviewedBy: alice}, engine, admission); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	assertGateNotice(t, pool, "LEGION-4020", "design-approved", "", "dispatch://LEGION-4020/spec")
}

func TestARegistrationAlreadyReviewedNamesTheReviewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.GateRegistered
		kind record.NoticeKind
	}{
		{"approved", intake.GateRegistered{Issue: "LEGION-4021", ArtifactID: "artifact-root", Version: 3, ApprovedVersion: 3, ReviewedBy: alice}, "design-approved"},
		{"changes requested", intake.GateRegistered{Issue: "LEGION-4021", ArtifactID: "artifact-root", Version: 3, ChangesRequestedVersion: 3,
			ChangesReason: "name the rollback path", ReviewedBy: alice}, "design-changes-requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-4021", "A")
			if _, err := applyRankedFact(t, context.Background(), pool, "api", "registered", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("register the gate: %v", err)
			}
			assertGateNotice(t, pool, "LEGION-4021", tc.kind, "user:alice", "dispatch://LEGION-4021/spec")
		})
	}
}

func TestASpecDecisionNoticeNamesWhoMadeItAndWhere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.DispatchArtifact
		kind record.NoticeKind
	}{
		{"approved", intake.DispatchArtifact{Key: "LEGION-4022", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice}, "design-approved"},
		{"changes requested", intake.DispatchArtifact{Key: "LEGION-4022", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3,
			Reason: "name the rollback path", Actor: alice}, "design-changes-requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-4022", "A")
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: "LEGION-4022", ArtifactID: "artifact-root", LatestVersion: 3}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
			})
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "review", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("apply the review: %v", err)
			}
			notice := assertGateNotice(t, pool, "LEGION-4022", tc.kind, "user:alice", "dispatch://LEGION-4022/spec")
			if notice.Version != 3 || (tc.fact.Reason != "" && notice.Reason != tc.fact.Reason) {
				t.Fatalf("notice %#v, want version 3 and the person's reason %q", notice, tc.fact.Reason)
			}
		})
	}
}

func TestARootManuallyRestartedAfterApprovalIsToldNoStaleApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", ArtifactID: "artifact-root", LatestVersion: 3,
			ApprovedVersion: new(2)}); err != nil {
			t.Fatalf("put the gate: %v", err)
		}
	})
	approval := intake.DispatchArtifact{Key: "LEGION-ROOT", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 3, Mark: record.EventMark{Seq: 4, At: fixedNow}, Actor: alice}
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "approved", approval, admission.engine, admission); err != nil {
		t.Fatalf("apply the person's approval: %v", err)
	}
	if root := issue(t, pool, "LEGION-ROOT"); root.Status != "backlog" || root.Phase != phase.Done {
		t.Fatalf("root after approval stands at %s in %s; want backlog at done", root.Status, root.Phase)
	}
	if writes := statusWritesOf(t, pool, "LEGION-ROOT"); len(writes) != 0 {
		t.Fatalf("approval queued status writes for LEGION-ROOT = %#v; want none", writes)
	}
	if starts := architectStartRows(t, pool); len(starts) != 0 {
		t.Fatalf("approval queued architect starts %#v; want none before the person sets todo", starts)
	}
	assertNoDecisionControllerNotice(t, pool)
	readmitRoot(t, pool, admission)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 {
		t.Fatalf("architect starts %#v, want one", starts)
	}
	if starts[0].Task != architectStart(t, pool, admission, "LEGION-ROOT", "") || (starts[0].Kept != nil && starts[0].Kept.Approved != 0) {
		t.Fatalf("the start's task %q (kept %#v) names an approval pair, want the root's own first task alone: the person approved the latest version",
			starts[0].Task, starts[0].Kept)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if approved, latest, err := record.NewStore().ReadmittedApproval(ctx, tx, "LEGION-ROOT"); err != nil || approved != 0 || latest != 0 {
			t.Fatalf("kept approval after the re-admission = %d, %d, %v; want none", approved, latest, err)
		}
	})
}
