package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// openBackstopTokens is the claim each open backstop of issue wakes, sorted: the claim its row
// names, and the role's own token where it names none, as the store reads the row
// (store.Store's due read of pod_wake_backstops, and armPodBackstop, which writes a role's own
// token as no claim, claim.Token.NamedForRole).
func openBackstopTokens(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select project, role, claim from pod_wake_backstops where issue = $1 and not fired`, issue)
	if err != nil {
		t.Fatal(err)
	}
	type backstop struct {
		Project, Role, Claim string
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backstop])
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(read))
	for _, b := range read {
		token := claim.Token(b.Claim)
		if token == "" {
			if token, err = claim.NewToken(b.Project, issue, claim.Role(b.Role)); err != nil {
				t.Fatalf("the role's own token of the open backstop of %s's %s: %v", issue, b.Role, err)
			}
		}
		got = append(got, string(token))
	}
	slices.Sort(got)
	return got
}

// seedStepWorker records token on the actual run of role's step. An ended issue keeps the
// replacement run ended too, so production-check readers still exercise historical ownership.
func seedStepWorker(t *testing.T, pool *store.Pool, issue string, role claim.Role, token claim.Token) {
	t.Helper()
	run := seedEntryRun(t, pool, issue, role, record.RunEntry{Entry: 1}, time.Time{})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		member, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		worked, err := restartRun(ctx, tx, records, run, token, run.Entry, time.Time{})
		if err != nil {
			return err
		}
		if !record.InWorkflow(*member) {
			_, _, err = records.EndRun(ctx, tx, worked.Ref, "")
		}
		return err
	}); err != nil {
		t.Fatalf("record the working claim: %v", err)
	}
}

func TestAWakeOrAStopOfAnotherClaimOfTheRoleLeavesTheWorkersBackstop(t *testing.T) {
	t.Parallel()
	const key, role = "LEGION-208", claim.RoleImplementer
	for _, act := range []string{"wake", "stop"} {
		t.Run(act, func(t *testing.T) {
			ctx := t.Context()
			var logs bytes.Buffer
			runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &outboxPublisher{}, slog.New(slog.NewTextHandler(&logs, nil)))
			runner.backstop = time.Hour
			st := runner.trees.(*store.Store)
			other := recordedReleasedClaim(t, runner, role).Claim()
			worker := other
			worker.Token = mustClaimToken(t, key, claim.RoleTester)
			worker.Session = "ses-worker"
			if _, _, err := createPinnedForTest(t, sup, ctx, worker, ""); err != nil {
				t.Fatal(err)
			}
			if err := st.PutClaim(ctx, worker); err != nil {
				t.Fatal(err)
			}
			seedStepWorker(t, pool, key, role, worker.Token)
			issue, err := runner.issue(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if err := runner.armBackstops(ctx, issue); err != nil {
				t.Fatal(err)
			}
			want := []string{string(worker.Token)}
			if got := openBackstopTokens(t, pool, key); !slices.Equal(got, want) {
				t.Fatalf("armed backstops = %q, want only the worker %q", got, want)
			}
			if got := logs.String(); !strings.Contains(got, "the claim does not work the step") || strings.Contains(got, "owes that step nothing") {
				t.Fatalf("armBackstops logs = %q, want the non-worker line and not the owes-nothing line", got)
			}
			if act == "wake" {
				if taken, err := st.TakePodWake(ctx, "legion", key, other.Token, role, pods.WakeAgentMessage, time.Now(), 0); err != nil || !taken {
					t.Fatalf("take the other claim's wake = %t, %v; want it taken", taken, err)
				}
			} else if err := runner.execute(ctx, mustOutboxRow(t, key, record.SuperviseRequest{Op: "suspend", Tree: key,
				Role: role, Claim: other.Token, Generation: 1, Reason: "moved to backlog"}, time.Now())); err != nil {
				t.Fatal(err)
			}
			if got := openBackstopTokens(t, pool, key); !slices.Equal(got, want) {
				t.Fatalf("backstops after the other claim's %s = %q, want the worker's %q", act, got, want)
			}
		})
	}
}

func TestAPauseStopOfAStepsWorkerArmsItsBackstop(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	other := r.claim(claim.RoleImplementer, supervise.StateSuspended)
	worker := r.claim(claim.RoleTester, supervise.StateSuspended)
	worker.Role = other.Role
	r.putClaim(other)
	r.putClaim(worker)
	seedStepWorker(t, r.pool, pauseIssue, worker.Role, worker.Token)
	held := r.pauseLegion()
	r.mustStop(other, supervise.PauseStop{Pause: held.ID})
	if got := openBackstopTokens(t, r.pool, pauseIssue); len(got) != 0 {
		t.Fatalf("backstops after the nonworker's stop = %q, want none", got)
	}
	r.mustStop(worker, supervise.PauseStop{Pause: held.ID})
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, []string{string(worker.Token)}) {
		t.Fatalf("backstops after the worker's stop = %q, want only %q", got, worker.Token)
	}
}

// A release arms the numbered step worker's own backstop, not the other released claim's.
// Suspending the role's own claim leaves that row; suspending the worker drops it
// (takeOverRelease, store.CancelPodBackstopsOf). The two suspends are each other's control.
func TestTheRolesBackstopIsTheStepWorkersAndASuspendOfTheOtherClaimKeepsIt(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	own := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	for _, token := range []claim.Token{own, numbered} {
		c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
		c.Token, c.ServedEntry, c.GivenEntry = token, 1, 1
		r.putClaim(c)
	}
	// The entry belongs to the numbered agent's stored run.
	seedStepWorker(t, r.pool, pauseIssue, claim.RoleImplementer, numbered)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: time.Hour,
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatalf("read %s as the teardown does: %v", pauseIssue, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		worker, err := store.ClaimTx(ctx, tx, numbered)
		if err != nil {
			return err
		}
		facts, verdict, err := getsBackstop(ctx, r.pauses.records, tx, issue, worker)
		if err != nil {
			return err
		}
		if facts.RowEntry != 1 || facts.ServingEntry != 1 || verdict != backstopArmed {
			t.Fatalf("the no-plan numbered worker's backstop facts = %+v, verdict %v; want its recorded and served entry 1, armed",
				facts, verdict)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatalf("arm the backstops of %s's release: %v", pauseIssue, err)
	}
	open := func() int {
		return r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`,
			pauseIssue, string(claim.RoleImplementer))
	}
	if open() != 1 {
		t.Fatalf("the release armed %d open implementer backstops, want one for the step's worker", open())
	}
	// A suspend of the role's own claim takes over its release but keeps the backstop: the own
	// claim is not the step's worker.
	runner.takeOverRelease(r.ctx, pauseIssue, own)
	if open() != 1 {
		t.Fatalf("a suspend of the own claim dropped the implementer backstop, want it kept: the worker is the numbered agent")
	}
	// A suspend of the numbered agent, the step's worker, drops it.
	runner.takeOverRelease(r.ctx, pauseIssue, numbered)
	if open() != 0 {
		t.Fatalf("a suspend of the numbered agent left the implementer backstop, want it dropped: it works the step")
	}
}

// A due backstop wakes the numbered claim its own row names, not the first released claim of
// that role (store.ReleasedClaimOfToken). The control is reading the role's first released claim,
// which would wake the role's own claim instead.
func TestADueBackstopWakesTheStepWorkerNotTheRolesFirstReleasedClaim(t *testing.T) {
	t.Parallel()
	w, pool, _ := wakeRuntime(t)
	ctx := context.Background()
	putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: pauseIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: pauseIssue, Title: "Workflow", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5})
	own := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	// Two released claims of the implementer role; the numbered agent works the step.
	for _, token := range []claim.Token{own, numbered} {
		if err := w.idleStore.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
			Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(token)}); err != nil {
			t.Fatalf("store the released claim %s: %v", token, err)
		}
	}
	seedStepWorker(t, pool, pauseIssue, claim.RoleImplementer, numbered)
	// A release recorded, then its backstop armed and due (ArmPodBackstop refuses one with no arm
	// time).
	woke := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	if _, _, err := w.idleStore.RecordPodRelease(ctx, store.PodRelease{Project: "legion", Issue: pauseIssue, Generation: 1,
		Roles: []string{string(claim.RoleImplementer)}, At: woke}); err != nil {
		t.Fatalf("record the pod's release: %v", err)
	}
	if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: "legion", Issue: pauseIssue,
		Claim: numbered, Role: claim.RoleImplementer, ArmedAt: woke, DueAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	podRecords, err := w.idleStore.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	records := projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: quietLogger()}
	w.handlers = []intake.Handler{workflow.New(records, workflow.Config{Project: "LEGION", Pods: podRecords, Linger: time.Hour}, quietLogger(), workflowtest.Core)}

	w.fireDueBackstops(ctx, time.Now().UTC())

	woken := backstopWokeClaim(t, pool)
	if woken != numbered {
		t.Fatalf("the backstop's wake queued a start for %s, want the numbered agent %s that works the step", woken, numbered)
	}
}

// backstopWokeClaim is the one claim the backstop's wake queued a start for (the start row's claim
// as the executor reads it, record.SuperviseRequest.ClaimOf), failing the test where there is not
// exactly one such row.
func backstopWokeClaim(t *testing.T, pool *store.Pool) claim.Token {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload->>'wakeKind' = $2`, pauseIssue, string(pods.WakeBackstop))
	if err != nil {
		t.Fatalf("read the backstop's start rows: %v", err)
	}
	defer rows.Close()
	var tokens []claim.Token
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a start row: %v", err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode a start row: %v", err)
		}
		token, err := req.ClaimOf("legion", pauseIssue)
		if err != nil {
			t.Fatalf("read the claim of a start row: %v", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the backstop's start rows: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("the backstop's wake queued %d start rows, want one: %v", len(tokens), tokens)
	}
	return tokens[0]
}
