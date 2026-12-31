package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func checkRoot() record.Issue {
	until := time.Now().Add(time.Hour)
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}
}

const checkLookID = "M4XQ2RZK7TBV6NWJHC5DLP3YGA"

func openCheck(issue record.Issue, merge string) record.ProductionCheck {
	opened := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	return record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: "acme/widgets", Number: 42, MergeSHA: merge,
		Role: claim.RoleImplementer, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: merge, LastWakeAt: &opened,
		LookID: checkLookID, LookIDLook: 1, LookIDOpenedAt: opened,
	}
}

func putProductionCheck(t *testing.T, pool *store.Pool, records record.Store, check record.ProductionCheck) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutProductionCheck(context.Background(), tx, check)
	}); err != nil {
		t.Fatalf("put production check: %v", err)
	}
}

func readProductionCheck(t *testing.T, pool *store.Pool, records record.Store, issue string) record.ProductionCheck {
	t.Helper()
	return readCheckOpenedAt(t, pool, records, record.ProductionCheck{Issue: issue})
}

func readCheckOpenedAt(t *testing.T, pool *store.Pool, records record.Store, want record.ProductionCheck) record.ProductionCheck {
	t.Helper()
	var check *record.ProductionCheck
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if want.OpenedAt.IsZero() {
			check, err = records.NewestProductionCheck(ctx, tx, want.Issue)
		} else {
			check, err = records.ProductionCheckAt(ctx, tx, want.Issue, want.OpenedAt)
		}
		return err
	}); err != nil || check == nil {
		t.Fatalf("read check of %s at %s = %+v, %v", want.Issue, want.OpenedAt, check, err)
	}
	return *check
}

func twoOpenChecks(t *testing.T, pool *store.Pool, records record.Store, root record.Issue, first record.ProductionCheck) record.ProductionCheck {
	t.Helper()
	second := openCheck(root, "f00dfeed")
	second.OpenedAt = first.OpenedAt.Add(time.Minute)
	second.Number++
	second.Generation = root.Generation
	putProductionCheck(t, pool, records, first)
	putProductionCheck(t, pool, records, second)
	return second
}

func TestTheBoundRowOfTheFirstOfTwoChecksStartsItsLastLook(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	first := openCheck(root, "first")
	first.Generation, first.LookOpen, first.BoundAt = root.Generation, false, time.Now().Add(-time.Minute)
	second := twoOpenChecks(t, pool, records, root, first)
	engine := workflow.New(records, workflow.Config{Project: "legion", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{engine}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	row := mustOutboxRow(t, root.Key, record.CheckBound{OpenedAt: first.OpenedAt}, time.Now())
	row.ID = 62
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := readCheckOpenedAt(t, pool, records, first); !got.Last || !got.LookOpen || got.Looks != 2 {
		t.Fatalf("first check = %+v, want its second and last look open", got)
	}
	if got := readCheckOpenedAt(t, pool, records, second); got.Last || !got.LookOpen || got.Looks != 1 {
		t.Fatalf("second check = %+v, want its first look unchanged", got)
	}
}

func TestTheStartOfALookOfTheFirstCheckActsWhileASecondIsOpen(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	first := openCheck(root, "first")
	first.Generation = root.Generation
	second := twoOpenChecks(t, pool, records, root, first)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{&outboxFactHandler{}}, log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: first.Role, Generation: root.Generation,
		CheckLook: 1, CheckOpenedAt: first.OpenedAt, LookID: first.CurrentLookID(), Task: "Production check of " + root.Key}, time.Now())
	start.ID = 58
	if err := runner.execute(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	if got := machine.Claim(); got.LastStartRow != 58 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after start = %s with last start %d and %d resumes, want one resume from row 58", got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
	if got := readCheckOpenedAt(t, pool, records, second); !got.LookOpen || got.Looks != 1 {
		t.Fatalf("second check = %+v, want its first look unchanged", got)
	}
}

func queuedImplementer(t *testing.T, sup *supervisor, issue record.Issue) (*supervise.Machine, claim.Token) {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateQueued, Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	return machine, token
}

func TestAHeldStartDoesNotResumePastItsSavedStop(t *testing.T) {
	t.Parallel()
	const startID = 58
	const task = "Continue the held implementation."
	for _, tc := range []struct {
		name    string
		stopRow int64
		resume  bool
	}{
		{"older than the stop", startID + 1, false},
		{"at the stop", startID, false},
		{"newer than the stop", startID - 1, true},
		{"no stop", 0, true},
	} {
		run := func(t *testing.T, epochGated bool) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 2,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			trees := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			onTheClaimsStore(sup, trees, false)
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion",
				Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
				Generation: 1, ServingGeneration: 1, Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"})
			if err != nil {
				t.Fatal(err)
			}
			// Supply the fence independently of the producer, after the supervisor has loaded the claim.
			if tag, err := pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, token, tc.stopRow); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed stop row %d on %s: %v (updated %d rows)", tc.stopRow, token, err, tag.RowsAffected())
			}
			runnerPool := pool
			if epochGated {
				gated, err := store.OpenGated(ctx, pool.Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(gated.Close)
				if _, err := gated.PG().TakeEpoch(ctx); err != nil {
					t.Fatal(err)
				}
				runnerPool = gated.Pool()
			}
			runner := &outbox{pool: runnerPool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: trees,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue.Key}, nil
				}}}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
				Role: claim.RoleImplementer, Generation: 2, Task: task}, time.Now())
			row.ID = startID
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run start row %d: %v", row.ID, err)
			}
			got := machine.Claim()
			resumes := len(rt.CallsOf("Resume"))
			if tc.resume {
				if got.LastStartRow != startID || got.Pending == nil || got.Pending.Task != task || resumes != 1 {
					t.Fatalf("allowed start row %d: recorded row %d, task %+v, resumes %d; want the held task and one resume",
						startID, got.LastStartRow, got.Pending, resumes)
				}
				return
			}
			if got.LastStartRow != 0 || got.Pending != nil || resumes != 0 || len(rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("start row %d crossed saved stop row %d: recorded row %d, task accepted %t, resumes %d; want no start, task or resume",
					startID, tc.stopRow, got.LastStartRow, got.Pending != nil, resumes)
			}
		}
		t.Run(tc.name+" on ungated pool", func(t *testing.T) { run(t, false) })
		t.Run(tc.name+" on gated pool", func(t *testing.T) { run(t, true) })
	}
}

func checkStart(t *testing.T, issue record.Issue, look int) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation,
		CheckLook: look, LookID: checkLookID, Task: "Production check of " + issue.Key}, time.Now())
	row.ID = 57
	return row
}

func TestACheckStartResumesTheSuspendedImplementerUnderALingeringRoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}

	if err := runner.execute(ctx, checkStart(t, root, 1)); err != nil {
		t.Fatalf("check start under the lingering root = %v, want the implementer resumed", err)
	}
	got := machine.Claim()
	if got.LastStartRow != 57 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after the check start = %s with last start %d and %d resumes, want resumed by row 57", got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
	if got.Pending == nil || got.Pending.ID != "outbox:57" || got.Pending.Phase != "" || got.Pending.Generation != 1 || !strings.HasPrefix(got.Pending.Task, "Production check of ") ||
		got.Pending.LookID != checkLookID {
		t.Fatalf("implementer's pending delivery = %+v, want the look's task under outbox:57 with no phase at generation 1, keeping the row's look id", got.Pending)
	}
	if err := runner.execute(ctx, checkStart(t, root, 1)); err != nil {
		t.Fatalf("the check start run again = %v, want its delivery accepted as the same", err)
	}
}

const noLookIDReason = "the row gives no look id: an older daemon queued it"

func TestACheckStartWhoseLookIDIsNotTheStoredOneFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	const (
		anotherID = "Z7Y6X5W4V3U2TSRQPONMLKJIHG"
		notOurs   = "the row's look id is not the id the check holds for the look"
	)
	for _, tc := range []struct {
		name   string
		check  func(record.ProductionCheck) record.ProductionCheck
		look   int
		lookID string
		why    string
	}{
		{name: "no id", check: func(c record.ProductionCheck) record.ProductionCheck { return c }, look: 1, why: noLookIDReason},
		{name: "another id", check: func(c record.ProductionCheck) record.ProductionCheck { return c }, look: 1, lookID: anotherID, why: notOurs},
		{name: "no stored id", check: func(c record.ProductionCheck) record.ProductionCheck {
			c.LookID, c.LookIDLook, c.LookIDOpenedAt = "", 0, time.Time{}
			return c
		}, look: 1, lookID: checkLookID, why: notOurs},
		{name: "an id stored for the previous look", check: func(c record.ProductionCheck) record.ProductionCheck {
			c.Looks = 2
			return c
		}, look: 2, lookID: checkLookID, why: notOurs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			check := tc.check(openCheck(root, "a1b2c3d4"))
			putProductionCheck(t, pool, records, check)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _ := queuedImplementer(t, sup, root)
			var logged testlog.Buffer
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				log: slog.New(slog.NewTextHandler(&logged, nil)), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			task := "Production check of " + root.Key + ": root.\n" + intake.LookIDLine(tc.lookID)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Generation: root.Generation, CheckLook: tc.look, CheckOpenedAt: check.OpenedAt, LookID: tc.lookID, Task: task}, time.Now()))

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run once: %v", err)
			}
			if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || got.Pending != nil || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("implementer = %s with last start %d, pending %+v and %d resumes, want left suspended with nothing queued to it", got.State, got.LastStartRow, got.Pending, len(rt.CallsOf("Resume")))
			}
			if left := outboxRows(t, pool); left != 0 {
				t.Fatalf("outbox rows after the start = %d, want the start done", left)
			}
			if got := readProductionCheck(t, pool, records, root.Key); !got.Open() || !got.LookOpen || got.Looks != tc.look {
				t.Fatalf("the check after the start = look %d open %t, want look %d left open", got.Looks, got.LookOpen, tc.look)
			}
			log := logged.String()
			if !strings.Contains(log, "production check start finishes without acting") || !strings.Contains(log, tc.why) {
				t.Fatalf("the log = %q, want the start finished without acting because %s", log, tc.why)
			}
			for _, secret := range []string{checkLookID, anotherID, "Production check of"} {
				if strings.Contains(log, secret) {
					t.Fatalf("the log carries %q, a look id or the row's task: %q", secret, log)
				}
			}
		})
	}
}

func TestACheckStartFinishesWithoutActingWhenItsLookIsNotOpen(t *testing.T) {
	t.Parallel()
	closed := time.Now()
	for _, tc := range []struct {
		name  string
		check func(record.ProductionCheck) record.ProductionCheck
	}{
		{name: "the look ended", check: func(c record.ProductionCheck) record.ProductionCheck { c.LookOpen = false; return c }},
		{name: "a later look is open", check: func(c record.ProductionCheck) record.ProductionCheck { c.Looks = 2; return c }},
		{name: "the check closed", check: func(c record.ProductionCheck) record.ProductionCheck {
			c.LookOpen, c.ClosedAt, c.Outcome = false, &closed, record.CheckRecorded
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			putProductionCheck(t, pool, records, tc.check(openCheck(root, "a1b2c3d4")))
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _ := queuedImplementer(t, sup, root)
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.execute(context.Background(), checkStart(t, root, 1)); err != nil {
				t.Fatalf("check start of a look that is not open = %v, want finished without acting", err)
			}
			if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || got.Pending != nil || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("implementer = %s with last start %d, pending %+v and %d resumes, want left suspended with nothing started", got.State, got.LastStartRow, got.Pending, len(rt.CallsOf("Resume")))
			}
		})
	}
}

func TestACheckStartOfAnIssueRunningAgainFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	root.Phase, root.Status, root.LingerUntil = phase.Admitted, "todo", nil
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.execute(context.Background(), checkStart(t, root, 1)); err != nil {
		t.Fatalf("check start of an issue running again = %v, want finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || got.Pending != nil || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("implementer = %s with last start %d, pending %+v and %d resumes, want left suspended with nothing started", got.State, got.LastStartRow, got.Pending, len(rt.CallsOf("Resume")))
	}
	if check := readProductionCheck(t, pool, records, root.Key); !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the refused start = %+v, want untouched, its look ending at its own bound", check)
	}
}

func TestACheckStartOfAnIssueWaitingInVerifyingRunsItsLook(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	root.Phase, root.Status, root.LingerUntil = phase.Verifying, workflow.PhaseStatus(phase.Verifying), nil
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}

	row := checkStart(t, root, 1)
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("check start of an issue in verifying = %v, want the implementer started", err)
	}
	if got := machine.Claim(); got.LastStartRow != row.ID || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after the look's start = %s with last start %d and %d resumes, want it resumed by row %d: a look runs while its issue waits for its checks",
			got.State, got.LastStartRow, len(rt.CallsOf("Resume")), row.ID)
	}
	after := readIssue(t, pool, root.Key)
	if after == nil || after.Phase != phase.Verifying {
		t.Fatalf("%s after the look's start = %+v, want it left waiting in verifying", root.Key, after)
	}
}

func olderDaemonsCheck(issue record.Issue) record.ProductionCheck {
	check := openCheck(issue, "a1b2c3d4")
	check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
	return check
}

func bootOpenChecks(t *testing.T, pool *store.Pool, records record.Store, at time.Time, issue string) string {
	t.Helper()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return at }}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatchProject: "LEGION", log: quietLogger(), bootRecord: recordedBoot(t, pool)}
	if err := w.repairOpenChecks(context.Background()); err != nil {
		t.Fatalf("the boot's repair of the open production checks: %v", err)
	}
	id := readProductionCheck(t, pool, records, issue).CurrentLookID()
	if id == "" {
		t.Fatalf("the boot gave %s's open look no look id", issue)
	}
	return id
}

func recordedBoot(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into daemon_boot (project, started_at) values ('LEGION', now()) returning id`).Scan(&id); err != nil {
		t.Fatalf("record a boot of LEGION: %v", err)
	}
	return id
}

func TestTheOpenChecksRepairRunsOnlyAtABootAfterAReleaseChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, now string
		broken, repaired  bool
	}{
		{name: "the same release again", before: "v2", now: "v2", broken: true},
		{name: "a changed release with the broken shape", before: "v1", now: "v2", broken: true, repaired: true},
		{name: "a changed release without it", before: "v1", now: "v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			check := openCheck(root, "a1b2c3d4")
			if tc.broken {
				check = olderDaemonsCheck(root)
			}
			putProductionCheck(t, pool, records, check)
			boot := func(release string) int64 {
				t.Helper()
				var id int64
				if err := pool.QueryRow(ctx, `insert into daemon_boot (project, started_at, release) values ('LEGION', now(), nullif($1, ''))
					returning id`, release).Scan(&id); err != nil {
					t.Fatalf("record a boot of release %q: %v", release, err)
				}
				return id
			}
			boot(tc.before)
			at := time.Now()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return at }}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatchProject: "LEGION", log: quietLogger(),
				bootRecord: boot(tc.now), release: tc.now}
			if err := w.repairOpenChecks(ctx); err != nil {
				t.Fatalf("the boot's repair of the open production checks: %v", err)
			}
			got, starts := readProductionCheck(t, pool, records, root.Key), outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise)
			switch {
			case tc.repaired && (got.CurrentLookID() == "" || starts != 1):
				t.Fatalf("after a changed release the look holds id %q and %d start rows are queued, want an id and one start", got.CurrentLookID(), starts)
			case !tc.repaired && tc.broken && (got.CurrentLookID() != "" || starts != 0):
				t.Fatalf("after the same release the look holds id %q and %d start rows are queued, want it left as it stands", got.CurrentLookID(), starts)
			case !tc.broken && (got.CurrentLookID() != check.CurrentLookID() || starts != 0):
				t.Fatalf("over a look with its id the repair left id %q and %d start rows, want %q and none", got.CurrentLookID(), starts, check.CurrentLookID())
			}
		})
	}
}

func TestABootThatStoppedBeforeTheOpenChecksRepairLeavesItToTheNextBoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, olderDaemonsCheck(root))
	if _, err := pool.Exec(ctx, `insert into daemon_boot (project, started_at, release) values ('LEGION', now(), 'v1')`); err != nil {
		t.Fatalf("record the boot of release v1: %v", err)
	}
	boot := func() *workflowRuntime {
		t.Helper()
		at := time.Now()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return at }}, quietLogger(), workflowtest.Core)
		w := &workflowRuntime{pool: pool, records: records, engine: engine, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(), release: "v2"}
		if err := w.recordBoot(ctx, st, stateTestRun, api.Settings{}); err != nil {
			t.Fatalf("record a boot of release v2: %v", err)
		}
		return w
	}
	boot()
	if err := boot().repairOpenChecks(ctx); err != nil {
		t.Fatalf("the repair of the next boot of v2: %v", err)
	}
	if got, starts := readProductionCheck(t, pool, records, root.Key), outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise); got.CurrentLookID() == "" || starts != 1 {
		t.Fatalf("after the next boot of v2 the look holds id %q and %d start rows are queued, want an id and one start: the boot before it never repaired", got.CurrentLookID(), starts)
	}
	putProductionCheck(t, pool, records, olderDaemonsCheck(root))
	if err := boot().repairOpenChecks(ctx); err != nil {
		t.Fatalf("the repair of a boot of v2 after a repaired one: %v", err)
	}
	if got, starts := readProductionCheck(t, pool, records, root.Key), outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise); got.CurrentLookID() != "" || starts != 1 {
		t.Fatalf("after a boot of v2 that follows a repaired one the look holds id %q and %d start rows are queued, want it left as it stands and the one start", got.CurrentLookID(), starts)
	}
}

func reissueRow(t *testing.T, pool *store.Pool, issue string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and (payload->>'lookReissue')::boolean`, issue).Scan(&id); err != nil {
		t.Fatalf("read the boot's start row of %s's open look: %v", issue, err)
	}
	return id
}

func TestAnOlderDaemonsLookStartFinishesWithoutActingInEitherOrder(t *testing.T) {
	t.Parallel()
	const olderTask = "Production check of LEGION-208: root.\nLook 1, woken by the merge. Then report with the legion tool's handoff_complete and a verdict."
	for _, tc := range []struct {
		name  string
		after time.Duration
	}{
		{name: "the older row first", after: -time.Minute},
		{name: "the boot's row first", after: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			putProductionCheck(t, pool, records, olderDaemonsCheck(root))
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, token := queuedImplementer(t, sup, root)
			booted := time.Now().UTC().Truncate(time.Microsecond)
			older := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Generation: root.Generation,
				CheckLook: 1, Task: olderTask}, booted.Add(tc.after))
			enqueueOutbox(t, pool, records, older)
			id := bootOpenChecks(t, pool, records, booted, root.Key)
			row := reissueRow(t, pool, root.Key)
			var logged testlog.Buffer
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				log: slog.New(slog.NewTextHandler(&logged, nil)), now: func() time.Time { return booted.Add(time.Minute) },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return booted.Add(time.Minute) },
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
				}}}

			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the two start rows: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			got := machine.Claim()
			if outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise) != 0 || got.LastStartRow != row || len(resumesOf(rt, token)) != 1 || got.Pending == nil || got.Pending.LookID != id ||
				!strings.Contains(got.Pending.Task, intake.LookIDLine(id)) || got.Pending.Task == olderTask {
				t.Fatalf("after both rows: %d start rows, last start %d, %d resumes, pending %+v; want both run, the implementer resumed once by the boot's row %d, holding look 1's new task",
					outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise), got.LastStartRow, len(resumesOf(rt, token)), got.Pending, row)
			}
			for _, delivered := range got.DeliveredRows {
				if delivered != row {
					t.Fatalf("the implementer was delivered rows %v, want the boot's row %d alone", got.DeliveredRows, row)
				}
			}
			if log := logged.String(); !strings.Contains(log, "production check start finishes without acting") || !strings.Contains(log, noLookIDReason) {
				t.Fatalf("the log = %q, want the older row finished without acting because it gives no look id", log)
			}
			if check := readProductionCheck(t, pool, records, root.Key); !check.Open() || !check.LookOpen || check.Looks != 1 || check.CurrentLookID() != id {
				t.Fatalf("the check after both rows = %+v, want look 1 open with the id the boot gave it", check)
			}
		})
	}
}

func TestTheBootsNewTaskOfALookOfAnIssueThatRunsAgainFinishesAtItsFence(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	root.Phase, root.Status, root.DispatchStatus, root.Generation, root.LingerUntil = phase.Admitted, "todo", "todo", 2, nil
	putOutboxIssue(t, pool, records, root)
	check := olderDaemonsCheck(root)
	check.OpenedGeneration = 1
	putProductionCheck(t, pool, records, check)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, token := queuedImplementer(t, sup, root)
	var logged testlog.Buffer
	clock := time.Now()
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: slog.New(slog.NewTextHandler(&logged, nil)), now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	id := bootOpenChecks(t, pool, records, clock, root.Key)
	reissueRow(t, pool, root.Key)

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the boot's start row: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || got.Pending != nil || len(resumesOf(rt, token)) != 0 || outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise) != 0 {
		t.Fatalf("implementer = %s with last start %d, pending %+v, %d resumes and %d start rows; want it left suspended with nothing started, the row done",
			got.State, got.LastStartRow, got.Pending, len(resumesOf(rt, token)), outboxRowsOfKind(t, pool, root.Key, record.OutboxKindSupervise))
	}
	if log := logged.String(); !strings.Contains(log, "production check start finishes without acting") || !strings.Contains(log, "the issue runs again (admitted, todo)") {
		t.Fatalf("the log = %q, want the boot's row finished without acting because the issue runs again", log)
	}
	if got := readProductionCheck(t, pool, records, root.Key); !got.Open() || !got.LookOpen || got.Looks != 1 || got.CurrentLookID() != id {
		t.Fatalf("the check after the boot's row = %+v, want look 1 open with the id the boot gave it", got)
	}
}

func TestACurrentTaskMergeCheckStartsWhileItsIssueRuns(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Reviewing, "in_progress", "in_progress", nil
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "a1b2c3d4")
	check.Task, check.Generation, check.OpenedGeneration = "left", root.Generation, root.Generation
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 2, Source: record.PlanSourceDefault,
			GivenAt: check.OpenedAt.Add(-time.Minute)}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{
			{Issue: root.Key, Generation: root.Generation, Task: "left", PlanVersion: 2, BlockText: "Left", Merges: true, State: record.TaskWaiting},
			{Issue: root.Key, Generation: root.Generation, Task: "right", PlanVersion: 2, BlockText: "Right", Merges: true, State: record.TaskWaiting},
		}, []record.PlanStep{
			{Issue: root.Key, Generation: root.Generation, Task: "left", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: root.Key, Generation: root.Generation, Task: "right", Position: 1, Role: "reviewer", Type: "review"},
		}); err != nil {
			return err
		}
		plan, err := records.Plan(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		left, leftOK := plan.TaskOf("left")
		right, rightOK := plan.TaskOf("right")
		if !(leftOK && rightOK) {
			return errors.New("both tasks must be recorded")
		}
		branch, err := records.AssignTaskBranch(ctx, tx, left.ID)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, left.ID, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, right.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: root.Key, Task: "left", Generation: int64(root.Generation),
			Repo: check.Repo, Number: check.Number, Branch: branch, Base: "main", HeadSHA: "left-head",
			State: record.PullRequestMerged, MergedAsOwn: true, MergeSHA: check.MergeSHA, MergedAt: check.OpenedAt, Failing: []string{}}); err != nil {
			return err
		}
		return records.PutProductionCheck(ctx, tx, check)
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, token := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{&outboxFactHandler{}}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: check.Role, Generation: root.Generation,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(),
		Task: "Check the delivery of left."}, time.Now())
	start.ID = 58
	if err := runner.execute(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	resumes := resumesOf(rt, token)
	if got := machine.Claim(); got.LastStartRow != start.ID || got.Pending == nil || got.Pending.LookID != check.CurrentLookID() ||
		len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != "ses_implementer" ||
		resumes[0].Spec.ResumeSessionFile != "/sessions/implementer.jsonl" || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("left's check did not resume its recorded implementer: last start %d, pending %+v, runtime %v", got.LastStartRow, got.Pending, rt.Methods())
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	report := intake.CheckReport{Issue: root.Key, Claim: token, Look: check.Looks, OpenedAt: check.OpenedAt,
		Verdict: "fail", Summary: "The left change failed in production."}
	if result, err := intake.ApplyFact(t.Context(), pool, "api", "left-check-failed", report, engine); err != nil || result.Refusal != nil {
		t.Fatalf("report left's check: result %+v, error %v", result, err)
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		defects, err := records.OpenDefects(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		if len(defects) != 1 || defects[0].Kind != record.DefectKindProduction ||
			defects[0].Generation != root.Generation || defects[0].Head != check.MergeSHA {
			t.Errorf("open defects = %+v, want the failure of left's merge in the current generation", defects)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, root.Key); got == nil || !record.RunsAgain(*got) || got.Generation != root.Generation {
		t.Fatalf("left's check changed the issue's running generation: %+v", got)
	}
}

func TestACheckStartOfAReplacedCheckFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	second := openCheck(root, "f00dfeed")
	putProductionCheck(t, pool, records, second)
	first := openCheck(root, "a1b2c3d4")
	first.OpenedAt = second.OpenedAt.Add(-24 * time.Hour)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	facts := &outboxFactHandler{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{facts}, log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}

	stale := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Generation: root.Generation,
		CheckLook: 1, CheckOpenedAt: first.OpenedAt, LookID: checkLookID, Task: "Production check of " + root.Key}, time.Now())
	stale.ID = 58
	if err := runner.execute(context.Background(), stale); err != nil {
		t.Fatalf("the first check's start against the second = %v, want finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || got.Pending != nil || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("implementer = %s with last start %d, pending %+v and %d resumes, want left suspended with nothing started", got.State, got.LastStartRow, got.Pending, len(rt.CallsOf("Resume")))
	}
	if got := facts.facts(); len(got) != 0 {
		t.Fatalf("facts applied = %+v, want none", got)
	}
	if got := readProductionCheck(t, pool, records, root.Key); !got.LookOpen || got.Looks != 1 {
		t.Fatalf("the second check after the first check's start = look %d open %t, want its look 1 left open", got.Looks, got.LookOpen)
	}

	own := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Generation: root.Generation,
		CheckLook: 1, CheckOpenedAt: second.OpenedAt, LookID: checkLookID, Task: "Production check of " + root.Key}, time.Now())
	own.ID = 59
	if err := runner.execute(context.Background(), own); err != nil {
		t.Fatalf("the second check's own start = %v, want the implementer resumed", err)
	}
	if got := machine.Claim(); got.LastStartRow != 59 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after the second check's start = %s with last start %d and %d resumes, want resumed by row 59", got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
}

func TestCheckBoundRowsApplyTheirFacts(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	facts := &outboxFactHandler{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{facts}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	first := mustOutboxRow(t, root.Key, record.CheckBound{}, time.Now())
	first.ID = 62
	deferred := mustOutboxRow(t, root.Key, record.CheckBound{}, time.Now())
	deferred.ID = 63
	for _, row := range []record.OutboxRow{first, deferred} {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("check_bound row %d = %v", row.ID, err)
		}
	}
	want := []intake.Fact{
		intake.CheckBound{Issue: root.Key},
		intake.CheckBound{Issue: root.Key},
	}
	got := facts.facts()
	if len(got) != len(want) {
		t.Fatalf("facts applied = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fact %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSettleRunsARowAgainAtTheMomentItsWaitNames(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name string
		at   time.Time
		want time.Time
	}{
		{name: "a moment ahead", at: now.Add(3 * time.Hour), want: now.Add(3 * time.Hour)},
		{name: "a moment past", at: now.Add(-time.Minute), want: now.Add(time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.LingerClose{Generation: 1}, now))
			waiting := &outboxFactHandler{err: wait.Until(tc.at, "tree LEGION-208 lingers past its deadline; member LEGION-209's production check is open")}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{waiting}, log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run once: %v", err)
			}
			var attempts int
			var nextAt time.Time
			var lastError string
			if err := pool.QueryRow(context.Background(), "select attempts, next_at, last_error from outbox where "+notStateRows).Scan(&attempts, &nextAt, &lastError); err != nil {
				t.Fatalf("read the waiting row: %v", err)
			}
			if attempts != 1 || !nextAt.Equal(tc.want) || !strings.Contains(lastError, "production check is open") {
				t.Fatalf("retry = attempts=%d next_at=%s error=%q, want one attempt due at %s", attempts, nextAt, lastError, tc.want)
			}
		})
	}
}

func TestACheckWakeRowAppliesItsWakeAndARequeuedRowAppliesAfresh(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "a1b2c3d4")
	check.LookOpen = false
	putProductionCheck(t, pool, records, check)
	facts := &outboxFactHandler{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{facts}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	due := record.CheckWakeDue{Look: 1, OpenedAt: check.OpenedAt, WakeAt: check.OpenedAt.Add(2 * time.Hour), Reason: "the deploy has not carried the merge"}
	row := mustOutboxRow(t, root.Key, due, time.Now())
	row.ID = 71
	for range 2 {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("check_wake row = %v", err)
		}
	}
	again := mustOutboxRow(t, root.Key, due, time.Now())
	again.ID = 72
	if err := runner.execute(ctx, again); err != nil {
		t.Fatalf("the check_wake row queued again = %v", err)
	}
	want := intake.CheckWakeDue{Issue: root.Key, Look: 1, OpenedAt: check.OpenedAt, WakeAt: due.WakeAt, Reason: "the deploy has not carried the merge"}
	got := facts.facts()
	if len(got) != 2 {
		t.Fatalf("facts applied = %+v, want the row's once and the row queued again's", got)
	}
	for i, fact := range got {
		wake, ok := fact.(intake.CheckWakeDue)
		if !ok || wake.Issue != want.Issue || wake.Look != want.Look || !wake.OpenedAt.Equal(want.OpenedAt) || !wake.WakeAt.Equal(want.WakeAt) || wake.Reason != want.Reason {
			t.Fatalf("fact %d = %+v, want %+v", i, fact, want)
		}
	}
}

func TestACheckWakeRowStartsTheNextLookAndAReplacedChecksStartsNone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "a1b2c3d4")
	check.LookOpen, check.Role = false, claim.RoleTester
	putProductionCheck(t, pool, records, check)
	now := time.Now().UTC().Truncate(time.Microsecond)
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: "legion", Linger: 24 * time.Hour, ProductionCheckRole: claim.RoleTester,
		Clock: clock}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{engine},
		log: quietLogger(), now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}

	orphan := leaseCheckWake(t, pool, records, root.Key, now, record.CheckWakeDue{
		Look: 1, OpenedAt: check.OpenedAt.Add(-24 * time.Hour), Reason: "an earlier check's wake",
	})
	if err := runner.execute(ctx, orphan); err != nil {
		t.Fatalf("the replaced check's wake = %v, want it finished without acting", err)
	}
	runner.settle(ctx, orphan, nil)
	if got := readProductionCheck(t, pool, records, root.Key); got.Looks != 1 || got.LookOpen {
		t.Fatalf("the check after a replaced check's wake = look %d (open %t), want look 1 still ended", got.Looks, got.LookOpen)
	}

	row := leaseCheckWake(t, pool, records, root.Key, now, record.CheckWakeDue{
		Look: 1, OpenedAt: check.OpenedAt, Reason: "the deploy has not carried the merge",
	})
	ignoreLostLease := func() {
		t.Helper()
		err := runner.execute(ctx, row)
		if !errors.Is(err, record.ErrOutboxLeaseLost) {
			t.Fatalf("stale wake lease: %v, want lease lost", err)
		}
		runner.settle(ctx, row, err)
	}
	now = *row.LeaseUntil
	ignoreLostLease()
	var reclaimed record.OutboxRow
	var claimed bool
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reclaimed, claimed, err = records.ClaimRow(ctx, tx, row.ID, now, outboxLease)
		return err
	}); err != nil || !claimed || reclaimed.LeaseToken == row.LeaseToken {
		t.Fatalf("reclaim expired wake row: claimed %t, err %v", claimed, err)
	}
	ignoreLostLease()
	if err := runner.execute(ctx, reclaimed); err != nil {
		t.Fatalf("the check's own wake under its new lease: %v", err)
	}
	got := readProductionCheck(t, pool, records, root.Key)
	if got.Looks != 2 || !got.LookOpen || got.WakeAt != nil || got.LastWakeDetail != "the deploy has not carried the merge" {
		t.Fatalf("the check after its wake = %+v, want look 2 open, woken by the row's reason, with no wake standing", got)
	}
	var starts int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'", root.Key).Scan(&starts); err != nil {
		t.Fatalf("count the start rows of %s: %v", root.Key, err)
	}
	if starts != 1 {
		t.Fatalf("start rows = %d, want the woken look's one", starts)
	}
}

func TestRescheduleFencesALeasedLegacyCheckWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records, issue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, issue)
	now := time.Now().UTC().Truncate(time.Microsecond)
	check := openCheck(issue, "a1b2c3d4")
	check.LookOpen, check.Role, check.Looks = false, claim.RoleTester, 21
	putProductionCheck(t, pool, records, check)
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: issue.Project, records: records, handlers: []intake.Handler{engine},
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}

	legacy := leaseCheckWake(t, pool, records, issue.Key, now, record.CheckWakeDue{
		Look: check.Looks, OpenedAt: check.OpenedAt, Reason: "a wake queued by a release without wakeAt",
	})
	projected := func() *api.CheckView {
		t.Helper()
		view, err := store.ReadOnly(ctx, pool, "project the rescheduled check", func(ctx context.Context, tx pgx.Tx) (*api.CheckView, error) {
			state, err := projection.Project(ctx, projection.Inputs{Store: records, Tx: tx, Project: issue.Project, Now: now})
			if err != nil {
				return nil, err
			}
			return state.Issues[issue.Key].Check, nil
		})
		if err != nil || view == nil {
			t.Fatalf("projected check: %+v, %v", view, err)
		}
		return view
	}
	if view := projected(); !view.NextWakeAt.Equal(check.BoundAt) {
		t.Fatalf("bound-only check displays %s, want %s", view.NextWakeAt, check.BoundAt)
	}
	want := now.Add(time.Hour)
	const token = "test-operator-token"
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Pool: pool, Record: records, Project: "legion", DispatchProject: issue.Project,
		OperatorToken: token, Log: quietLogger(), Handlers: []intake.Handler{engine},
	}).Handler
	body, err := json.Marshal(api.OperatorCheckRescheduleRequest{
		Issue: issue.Key, OpenedAt: check.OpenedAt, Looks: &check.Looks, WakeAt: want,
	})
	if err != nil {
		t.Fatal(err)
	}
	reschedule := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, api.OperatorCheckRescheduleRoute, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	var lockedID int64
	if err := lock.QueryRow(ctx, "select id from outbox where id = $1 for update", legacy.ID).Scan(&lockedID); err != nil || lockedID != legacy.ID {
		t.Fatalf("lock legacy wake row %d: got %d, %v", legacy.ID, lockedID, err)
	}
	attempt, cancelAttempt := context.WithTimeout(ctx, 2*time.Second)
	defer cancelAttempt()
	if res := reschedule(attempt); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "CHECK_WAKE_BUSY") || attempt.Err() != nil {
		t.Errorf("reschedule with legacy row locked: status %d, response %s, context %v; want immediate CHECK_WAKE_BUSY", res.Code, res.Body, attempt.Err())
	}
	if got := readCheckOpenedAt(t, pool, records, check); got.WakeAt != nil || got.Looks != 21 || got.LookOpen {
		t.Fatalf("contended reschedule changed the waiting check: %+v", got)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if res := reschedule(ctx); res.Code != http.StatusOK {
		t.Fatalf("retry reschedule after unlocking: status %d, response %s", res.Code, res.Body)
	}
	var present bool
	if err := pool.QueryRow(ctx, "select exists(select 1 from outbox where id = $1)", legacy.ID).Scan(&present); err != nil || present {
		t.Fatalf("superseded leased row %d remains = %t, %v", legacy.ID, present, err)
	}
	if err := runner.execute(ctx, legacy); err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Fatalf("deliver the leased copy: %v", err)
	}
	got := readCheckOpenedAt(t, pool, records, check)
	if got.Looks != 21 || got.LookOpen || got.WakeAt == nil || !got.WakeAt.Equal(want) {
		t.Fatalf("legacy row opened look %d (open %t, next wake %v) at %s, want look 21 ended until %s",
			got.Looks, got.LookOpen, got.WakeAt, now, want)
	}
	if view := projected(); !view.NextWakeAt.Equal(want) || view.LookOpen || view.Looks != 21 {
		t.Fatalf("rescheduled check projects %+v, want waiting look 21 with next wake at %s", view, want)
	}
	var queuedID int64
	if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = 'check_wake' and next_at = $2", issue.Key, want).Scan(&queuedID); err != nil {
		t.Fatal(err)
	}
	// Use a fresh runner and engine that only share the persisted database.
	rebuiltRecords := record.NewStore()
	rebuilt := &outbox{pool: pool, dispatchProject: issue.Project, records: rebuiltRecords,
		handlers: []intake.Handler{workflow.New(rebuiltRecords, workflow.Config{Project: issue.Project, Steps: config.DesignGateRootIssues.Steps(),
			Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)},
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }}
	now = want.Add(-time.Microsecond)
	if err := rebuilt.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readCheckOpenedAt(t, pool, records, check); got.LookOpen || got.Looks != 21 {
		t.Fatalf("rebuilt runner opened look %d before the wake at %s", got.Looks, want)
	}
	now = want
	if err := rebuilt.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readCheckOpenedAt(t, pool, records, check); !got.LookOpen || got.Looks != 22 || got.Last {
		t.Fatalf("rebuilt runner at the due time: %+v, want ordinary look 22 open", got)
	}
	if err := pool.QueryRow(ctx, "select exists(select 1 from outbox where id = $1)", queuedID).Scan(&present); err != nil || present {
		t.Fatalf("delivered wake row %d remains = %t, %v", queuedID, present, err)
	}
}

type observedCheckWakeLease struct {
	record.Store
	entered chan struct{}
}

func (s observedCheckWakeLease) LockCheckWakeLease(ctx context.Context, tx pgx.Tx, issue string, id int64, token string, now time.Time) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	return s.Store.LockCheckWakeLease(ctx, tx, issue, id, token, now)
}

func TestContendedLegacyCheckWakeDoesNotBlockAnotherIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records, legacyIssue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	otherIssue := checkRoot()
	otherIssue.Key, otherIssue.Tree = "LEGION-209", "LEGION-209"
	now := time.Now().UTC().Truncate(time.Microsecond)
	seed := func(issue record.Issue, wake time.Time) record.OutboxRow {
		t.Helper()
		putOutboxIssue(t, pool, records, issue)
		check := openCheck(issue, "a1b2c3d4")
		check.LookOpen, check.Role = false, claim.RoleTester
		if !wake.IsZero() {
			check.WakeAt = &wake
		}
		putProductionCheck(t, pool, records, check)
		return leaseCheckWake(t, pool, records, issue.Key, now, record.CheckWakeDue{
			Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: wake, Reason: "a due check wake",
		})
	}
	legacy := seed(legacyIssue, time.Time{})
	other := seed(otherIssue, now)
	reached := make(chan struct{}, 1)
	clock := func() time.Time { return now }
	engine := workflow.New(observedCheckWakeLease{Store: records, entered: reached},
		workflow.Config{Project: legacyIssue.Project, Steps: config.DesignGateRootIssues.Steps(), Clock: clock}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, dispatchProject: legacyIssue.Project, records: records, handlers: []intake.Handler{engine},
		log: quietLogger(), now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}

	blocker, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	var locked int64
	if err := blocker.QueryRow(ctx, "select id from outbox where id = $1 for update", legacy.ID).Scan(&locked); err != nil || locked != legacy.ID {
		t.Fatalf("lock legacy row %d: got %d, %v", legacy.ID, locked, err)
	}
	legacyCtx, cancelLegacy := context.WithTimeout(ctx, 8*time.Second)
	defer cancelLegacy()
	finished := make(chan error, 1)
	go func() { finished <- runner.execute(legacyCtx, legacy) }()
	select {
	case <-reached:
	case <-legacyCtx.Done():
		t.Fatal("legacy delivery did not reach its lease check")
	}
	otherCtx, cancelOther := context.WithTimeout(ctx, 2*time.Second)
	defer cancelOther()
	if err := runner.execute(otherCtx, other); err != nil {
		t.Errorf("unrelated timestamped wake blocked while legacy row %d was locked: %v", legacy.ID, err)
	}
	var deliveryErr error
	select {
	case deliveryErr = <-finished:
		if fault.SQLState(deliveryErr) != "55P03" {
			t.Fatalf("legacy delivery = %v, want PostgreSQL lock_not_available (55P03)", deliveryErr)
		}
	case <-otherCtx.Done():
		t.Fatal("legacy delivery still holds the fact transaction while waiting for the row lock")
	}
	if got := readProductionCheck(t, pool, records, otherIssue.Key); !got.LookOpen || got.Looks != 2 {
		t.Fatalf("unrelated check: %+v, want look 2 open before the legacy row unlocks", got)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	runner.settle(ctx, legacy, deliveryErr)
	var retries int
	var token string
	if err := pool.QueryRow(ctx, "select next_at, attempts, lease_token from outbox where id = $1", legacy.ID).Scan(&now, &retries, &token); err != nil ||
		retries != 1 || token != "" {
		t.Fatalf("legacy wake retry: attempts %d, unleased %t, error %v", retries, token == "", err)
	}
	if err := runner.runRow(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if got := readProductionCheck(t, pool, records, legacyIssue.Key); !got.LookOpen || got.Looks != 2 {
		t.Fatalf("legacy check after retry: %+v, want exactly one new look", got)
	}
	var present bool
	if err := pool.QueryRow(ctx, "select exists(select 1 from outbox where id = $1)", legacy.ID).Scan(&present); err != nil || present {
		t.Fatalf("retried legacy wake settled = %t, %v", !present, err)
	}
}

// TestResumeRestoresAHeldWakeConsumedWhileParkedBeforeSettlement parks a verifying root and moves it
// back to todo through the native issue worker, as production applies each move. The controller's
// park records the root's own stop, its own todo and a person's backlog keep that stop, and the
// person's todo after it clears the stop in the same transaction that resumes the park (R36: a
// stopped root resumes only on a person's todo).
// A park that records no stop is the shape the release before wrote, which resumes on any move back
// into the workflow.
func TestResumeRestoresAHeldWakeConsumedWhileParkedBeforeSettlement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records, issue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	issue.Phase, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = phase.Verifying, "in_progress", "in_progress", 1
	putOutboxIssue(t, pool, records, issue)
	const project = "legion"
	openTree(t, pool, project, issue.Tree)
	now := time.Now().UTC().Truncate(time.Microsecond)
	check := openCheck(issue, "a1b2c3d4")
	check.LookOpen, check.Role = false, claim.RoleTester
	putProductionCheck(t, pool, records, check)
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Steps: config.DesignGateRootIssues.Steps(),
		Clock: clock}, quietLogger(), workflowtest.Core)
	board := &nativeStopBoard{events: make(map[int64]json.RawMessage)}
	queue := nativeStopQueue(t, pool, records, board, engine)
	move := func(seq int64, actor dispatch.Actor, status, statusRole string) {
		t.Helper()
		fields := map[string]any{"title": issue.Title, "rank": issue.Rank, "labels": []string{}}
		if statusRole != "" {
			fields["status_role"] = statusRole
		}
		board.events[1000+seq] = nativeStatusMove(issue.Key, seq, actor, status, fields)
		snapshot := dispatch.WorkflowSnapshot{Issue: issue.Key, Project: issue.Project, Open: true, Status: status, Revision: seq}
		if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(issue.Key, seq), board.IssueEvent); err != nil {
			t.Fatalf("the issue worker's apply of %s's move to %s at %d: %v", issue.Key, status, seq, err)
		}
	}
	controller := dispatch.Actor{Kind: "session", ID: "ses-controller"}
	move(2, controller, "backlog", string(claim.RoleController))
	if got := readIssue(t, pool, issue.Key); got == nil || !record.VerificationParked(*got) || got.StoppedBy != issue.Key {
		t.Fatalf("premise: the controller's park reads %+v, want its verification parked and stopped by itself", got)
	}
	sup, _ := newOutboxSupervisor(t, project, t.TempDir())
	runner := &outbox{pool: pool, project: project, dispatchProject: issue.Project, records: records, handlers: []intake.Handler{engine}, supervisor: sup,
		trees: outboxTreeStore(t, pool), log: quietLogger(), now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }}
	row := leaseCheckWake(t, pool, records, issue.Key, now, record.CheckWakeDue{
		Look: check.Looks, OpenedAt: check.OpenedAt, RecheckHold: true, Reason: "start hold recheck",
	})

	// The fact commits before runRow settles the lease. Resume in that interval.
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	var spentButLeased bool
	if err := pool.QueryRow(ctx, `select exists (
		select 1 from outbox o join processed_events p
		on p.source = 'outbox' and p.event_id = 'check-wake:' || o.issue || ':' || o.id::text
		where o.id = $1 and o.lease_token = $2)`, row.ID, row.LeaseToken).Scan(&spentButLeased); err != nil || !spentButLeased {
		t.Fatalf("parked delivery spent its fact with the lease still live = %t, %v", spentButLeased, err)
	}
	if got := readCheckOpenedAt(t, pool, records, check); got.LookOpen || got.Looks != check.Looks {
		t.Fatalf("the parked delivery unexpectedly started a look: %+v", got)
	}
	held := func(after string, seq int64, shown string) {
		t.Helper()
		got := readIssue(t, pool, issue.Key)
		if got.DispatchStatus != shown || got.LastDispatchSeq != seq || got.Status != "backlog" || got.StoppedBy != issue.Key {
			t.Fatalf("after %s %s shows %s at %d and reads status %s, stopped by %q; want %s at %d taken from its event, and the root held at backlog, stopped by itself",
				after, issue.Key, got.DispatchStatus, got.LastDispatchSeq, got.Status, got.StoppedBy, shown, seq)
		}
	}
	move(3, controller, "todo", string(claim.RoleController))
	held("the controller's todo", 3, "todo")
	person := dispatch.Actor{Kind: "user", ID: "operator@example.org"}
	move(4, person, "backlog", "")
	held("the person's backlog", 4, "backlog")
	move(5, person, "todo", "")
	var status string
	runner.settle(ctx, row, nil)
	if err := pool.QueryRow(ctx, "select status from issues where key = $1", issue.Key).Scan(&status); err != nil || status != "in_progress" {
		t.Fatalf("resumed issue status = %s, %v", status, err)
	}
	var wakes int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = 'check_wake'", issue.Key).Scan(&wakes); err != nil || wakes != 1 {
		t.Fatalf("wakes after resuming before the spent hold row settled = %d, want one ordinary wake: %v", wakes, err)
	}
	got := readCheckOpenedAt(t, pool, records, check)
	if got.WakeAt == nil || got.LookOpen || got.Looks != check.Looks {
		t.Fatalf("resumed check = %+v, want one pending ordinary wake", got)
	}
	now = *got.WakeAt
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readCheckOpenedAt(t, pool, records, check); !got.LookOpen || got.Last || got.Looks != check.Looks+1 {
		t.Fatalf("the recovered wake should open one ordinary look: %+v", got)
	}
}

func leaseCheckWake(t *testing.T, pool *store.Pool, records record.Store, issue string, now time.Time, payload record.CheckWakeDue) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue, payload, now)
	var leased record.OutboxRow
	var claimed bool
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		leased, claimed, err = records.ClaimRow(ctx, tx, id, now, outboxLease)
		return err
	}); err != nil || !claimed || leased.LeaseToken == "" {
		t.Fatalf("claim wake row = %+v, claimed = %t, err = %v", leased, claimed, err)
	}
	return leased
}

type lookRetirement struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	root    record.Issue
	check   record.ProductionCheck
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	token   claim.Token
	logged  *testlog.Buffer
}

func newLookRetirement(t *testing.T) *lookRetirement {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "a1b2c3d4")
	check.Role = claim.RoleTester
	putProductionCheck(t, pool, records, check)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	answers := &workflowRuntime{pool: pool, records: records}
	sup.deps.LookHolds, sup.deps.StepStands = answers.lookHolds, answers.stepStands
	logged := &testlog.Buffer{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), log: slog.New(slog.NewTextHandler(logged, nil)), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return &lookRetirement{t: t, ctx: context.Background(), pool: pool, records: records, root: root, check: check, sup: sup, rt: rt,
		runner: runner, token: mustClaimToken(t, root.Key, claim.RoleTester), logged: logged}
}

func (r *lookRetirement) look() supervise.CheckLook {
	return supervise.CheckLook{Look: 1, OpenedAt: r.check.OpenedAt}
}

func (r *lookRetirement) lookTask() *supervise.Delivery {
	return &supervise.Delivery{ID: "outbox:57", Task: "Production check of " + r.root.Key + ": root.\n" + intake.LookIDLine(checkLookID),
		Generation: 1, CheckLook: r.look(), LookID: checkLookID, QueuedAt: time.Now()}
}

func (r *lookRetirement) claimIn(state supervise.ClaimState, pending *supervise.Delivery, budgets supervise.Budgets) *supervise.Machine {
	r.t.Helper()
	c := supervise.Claim{Token: r.token, Project: "legion", Tree: r.root.Tree, Issue: r.root.Key, Role: claim.RoleTester, Generation: 1,
		State: state, Session: "ses_tester", SessionFile: "/sessions/tester.jsonl", Budgets: budgets, Pending: pending}
	switch state {
	case supervise.StateFailed:
		c.Failure = "the launch budget ran out"
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: r.token, Incarnation: "4242:77", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	}
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, c)
	if err != nil {
		r.t.Fatalf("create the tester's claim %s: %v", state, err)
	}
	return machine
}

func (r *lookRetirement) row(reported bool) record.OutboxRow {
	r.t.Helper()
	return mustOutboxRow(r.t, r.root.Key, record.SuperviseRequest{Op: "retire_look", Tree: r.root.Tree, Role: claim.RoleTester,
		CheckLook: 1, CheckOpenedAt: r.check.OpenedAt, Reported: reported}, time.Now())
}

func (r *lookRetirement) retire(reported bool) {
	r.t.Helper()
	if err := r.runner.execute(r.ctx, r.row(reported)); err != nil {
		r.t.Fatalf("run the retire_look row (reported %t) = %v, want it run", reported, err)
	}
}

func (r *lookRetirement) putCheck(change func(*record.ProductionCheck)) {
	r.t.Helper()
	change(&r.check)
	putProductionCheck(r.t, r.pool, r.records, r.check)
}

func (r *lookRetirement) stored() supervise.Claim {
	claims := r.sup.deps.Store.(*outboxClaimStore)
	claims.mu.Lock()
	defer claims.mu.Unlock()
	return claims.claims[r.token]
}

func (r *lookRetirement) noSecretLogged() {
	r.t.Helper()
	log := r.logged.String()
	for _, secret := range []string{checkLookID, "Production check of"} {
		if strings.Contains(log, secret) {
			r.t.Fatalf("the log carries %q, the look id or the look's task: %q", secret, log)
		}
	}
}

func TestARetireLookRowRetiresOnlyThatLooksTask(t *testing.T) {
	t.Parallel()
	spent := supervise.Budgets{PromptFailures: 2, PromptRetires: 1}
	settled := func(t *testing.T, r *lookRetirement, c supervise.Claim) {
		t.Helper()
		if c.Budgets.PromptFailures != 0 || c.Budgets.PromptRetires != 0 || c.ServingCheckLook != r.look() {
			t.Fatalf("claim = budgets %+v, serving look %+v; want no prompt failures or retirements and look %+v served", c.Budgets, c.ServingCheckLook, r.look())
		}
	}

	t.Run("that look's unconfirmed task is retired once the fence rejects it", func(t *testing.T) {
		r := newLookRetirement(t)
		machine := r.claimIn(supervise.StateReady, r.lookTask(), supervise.Budgets{})
		r.putCheck(func(c *record.ProductionCheck) { c.LookOpen = false })
		r.retire(false)
		if got := machine.Claim(); got.Pending != nil || got.State != supervise.StateReady {
			t.Fatalf("tester = %s holding %+v, want still ready and holding nothing: the look ended", got.State, got.Pending)
		}
		if stored := r.stored(); stored.Pending != nil {
			t.Fatalf("stored tester holds %+v, want nothing", stored.Pending)
		}
		if !strings.Contains(r.logged.String(), "outbox ran the retirement of an ended production check look's task") {
			t.Fatalf("the log = %q, want the retirement's line", r.logged.String())
		}
		r.noSecretLogged()
	})

	t.Run("the same task is kept while the fence still holds it", func(t *testing.T) {
		r := newLookRetirement(t)
		machine := r.claimIn(supervise.StateReady, r.lookTask(), supervise.Budgets{})
		r.retire(false)
		if got := machine.Claim().Pending; got == nil || got.ID != "outbox:57" || got.LookID != checkLookID {
			t.Fatalf("tester holds %+v, want look 1's task kept: its look is still open", got)
		}
		r.noSecretLogged()
	})

	t.Run("the testing task of a new run is left in place", func(t *testing.T) {
		r := newLookRetirement(t)
		running := r.root
		running.Phase, running.Generation, running.Status, running.LingerUntil = phase.Testing, 2, "testing", nil
		putOutboxIssue(t, r.pool, r.records, running)
		testing := &supervise.Delivery{ID: "outbox:60", Task: "Test " + r.root.Key + ".", Phase: phase.Testing, Generation: 2, Entry: 1, QueuedAt: time.Now()}
		machine := r.claimIn(supervise.StateIdle, testing, spent)
		r.retire(true)
		got := machine.Claim()
		if got.Pending == nil || got.Pending.ID != testing.ID {
			t.Fatalf("tester holds %+v, want the new run's testing task left in place", got.Pending)
		}
		settled(t, r, got)
		settled(t, r, r.stored())
	})

	t.Run("a confirmed task is left in place", func(t *testing.T) {
		r := newLookRetirement(t)
		confirmed := r.lookTask()
		confirmed.DeliveredAt, confirmed.ConfirmedAt = time.Now(), time.Now()
		machine := r.claimIn(supervise.StateWorking, confirmed, supervise.Budgets{})
		r.putCheck(func(c *record.ProductionCheck) { c.LookOpen = false })
		r.retire(false)
		if got := machine.Claim(); got.Pending == nil || got.Pending.ID != confirmed.ID || got.State != supervise.StateWorking {
			t.Fatalf("tester = %s holding %+v, want still working on look 1's confirmed task: its turn's end retires it", got.State, got.Pending)
		}
	})

	t.Run("a send in flight waits", func(t *testing.T) {
		r := newLookRetirement(t)
		machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.root.Tree, Issue: r.root.Key,
			Role: claim.RoleTester, State: supervise.StateQueued})
		if err != nil {
			t.Fatalf("create the tester's claim: %v", err)
		}
		gated := newGatedPrompt()
		r.sup.deps.Conns.(*fake.Conns).Register(r.token, gated)
		if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
			t.Fatalf("spawn the tester: %v", err)
		}
		readyClaimAs(t, r.sup, r.token, claim.RoleTester, "ses-tester")
		task := r.lookTask()
		if err := machine.Handle(r.ctx, supervise.RequestDeliver{Claim: r.token, ID: task.ID, Task: task.Task, Generation: task.Generation,
			CheckLook: task.CheckLook, LookID: task.LookID}); err != nil {
			t.Fatalf("deliver look 1's task: %v", err)
		}
		if sent := testwait.Receive(t, "the send of look 1's task", gated.entered); sent != task.ID {
			t.Fatalf("the send in flight is of %s, want %s", sent, task.ID)
		}
		r.putCheck(func(c *record.ProductionCheck) { c.LookOpen = false })

		enqueueOutbox(t, r.pool, r.records, r.row(false))
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run once: %v", err)
		}
		if left := outboxRows(t, r.pool); left != 1 {
			t.Fatalf("outbox rows while the send is in flight = %d, want the retire_look row kept", left)
		}
		if got := machine.Claim().Pending; got == nil || got.ID != task.ID {
			t.Fatalf("tester holds %+v while its send is in flight, want look 1's task", got)
		}
		if err := r.runner.execute(r.ctx, r.row(false)); !errors.Is(err, supervise.ErrTaskSending) {
			t.Fatalf("the row run while the send is in flight = %v, want %v", err, supervise.ErrTaskSending)
		}

		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		r.retire(false)
		if got := machine.Claim().Pending; got != nil {
			t.Fatalf("tester holds %+v once the send settled, want nothing: the row run again retires look 1's task", got)
		}
	})

	for _, order := range []struct {
		name string
		rows []bool
	}{
		{name: "a reported row, then the close's", rows: []bool{true, false}},
		{name: "the close's row, then a reported one", rows: []bool{false, true}},
	} {
		t.Run("a reported row leaves the budgets at 0 and serving_check_look at the look: "+order.name, func(t *testing.T) {
			r := newLookRetirement(t)
			machine := r.claimIn(supervise.StateIdle, r.lookTask(), spent)
			closed := time.Now()
			r.putCheck(func(c *record.ProductionCheck) {
				c.LookOpen, c.ClosedAt, c.Outcome = false, &closed, record.CheckRecorded
			})
			for _, reported := range order.rows {
				r.retire(reported)
			}
			got := machine.Claim()
			if got.Pending != nil {
				t.Fatalf("tester holds %+v, want nothing: the look's task was reported", got.Pending)
			}
			settled(t, r, got)
			stored := r.stored()
			if stored.Pending != nil {
				t.Fatalf("stored tester holds %+v, want nothing", stored.Pending)
			}
			settled(t, r, stored)
		})
	}

	for _, state := range []struct {
		state supervise.ClaimState
	}{
		{state: supervise.StateQueued},
		{state: supervise.StateFailed},
		{state: supervise.StateIdle},
	} {
		t.Run("a claim "+string(state.state), func(t *testing.T) {
			r := newLookRetirement(t)
			machine := r.claimIn(state.state, r.lookTask(), supervise.Budgets{})
			r.putCheck(func(c *record.ProductionCheck) { c.LookOpen = false })
			r.retire(false)
			got := machine.Claim()
			if got.Pending != nil || got.State != state.state {
				t.Fatalf("tester = %s holding %+v, want still %s holding nothing", got.State, got.Pending, state.state)
			}
			if spawns, resumes := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume")); spawns != 0 || resumes != 0 {
				t.Fatalf("the row launched the tester %d time(s) and resumed it %d time(s), want neither: it starts nothing", spawns, resumes)
			}
		})
	}

	t.Run("no claim of the role in the store finishes the row", func(t *testing.T) {
		r := newLookRetirement(t)
		enqueueOutbox(t, r.pool, r.records, r.row(true))
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run once: %v", err)
		}
		if left := outboxRows(t, r.pool); left != 0 {
			t.Fatalf("outbox rows after the retirement of a claim the store does not hold = %d, want the row finished", left)
		}
		if !strings.Contains(r.logged.String(), "the store holds no claim of the check's role") {
			t.Fatalf("the log = %q, want the row finished because no claim is held", r.logged.String())
		}
		r.noSecretLogged()
	})
}
