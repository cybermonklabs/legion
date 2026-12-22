package workflow

import (
	"cmp"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheDaemonRunsItsOwnRecovery(t *testing.T) {
	t.Parallel()
	// Prove the workflow can queue recovery before reading the cases that expect no mark.
	// Run both causes even on the base, where each reports no fresh_session before any mark read.
	provider := t.Run("provider_error", func(t *testing.T) {
		runWorkerRecoveryCase(t, workerRecoveryCase{cause: supervise.CauseProviderError, fresh: true})
	})
	prompt := t.Run("prompt_retires_exhausted", func(t *testing.T) {
		runWorkerRecoveryCase(t, workerRecoveryCase{cause: supervise.CausePromptRetiresExhausted, fresh: true})
	})
	if !provider || !prompt {
		return
	}

	for _, tc := range []workerRecoveryCase{
		{name: "died", cause: supervise.CauseDied},
		{name: "the same cause again on the fresh session's launch", cause: supervise.CauseProviderError, fresh: true, later: true},
		{name: "the worker's issue is in backlog", issueStatus: "backlog"},
		{name: "a child whose root is in backlog", rootStatus: "backlog"},
		{name: "a grandchild under a backlogged child", middleStatus: "backlog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runWorkerRecoveryCase(t, tc)
		})
	}
	t.Run("a root that is no stop", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []workerRecoveryCase{
			{name: "an open child under a root outside the workflow", rootStatus: "triage", fresh: true},
			{name: "a grandchild under an unlabelled child without a stop", middleStatus: "in_progress", fresh: true},
			{name: "a grandchild under a done child", middleStatus: "done", fresh: true},
			{name: "a grandchild under a triaged child", middleStatus: "triage", fresh: true},
			{name: "a grandchild under an iceboxed child", middleStatus: "icebox", fresh: true},
			{name: "a child whose root is missing", rootMissing: true, fresh: true},
			{name: "an open child under a root with only a legacy linger", rootLingers: true, fresh: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				runWorkerRecoveryCase(t, tc)
			})
		}
	})
}

type workerRecoveryCase struct {
	name                                  string
	cause                                 supervise.FailureCause
	issueStatus, rootStatus, middleStatus string
	fresh, later                          bool
	rootMissing, rootLingers              bool
	afterQueued                           func(*testing.T, *pgxpool.Pool, *Engine, supervise.Claim, int64)
}

func runWorkerRecoveryCase(t *testing.T, tc workerRecoveryCase) {
	t.Helper()
	const (
		root     = "LEGION-208"
		middle   = "LEGION-209"
		issue    = "LEGION-210"
		issueRun = 3
		entry    = 11
		launch   = 71
	)
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	if !tc.rootMissing {
		tree := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion",
			Title: "Tree root", DefaultBranch: "main", Generation: 1, Status: cmp.Or(tc.rootStatus, "in_progress"), Rank: "U"}
		if tc.rootLingers {
			// A closed or backlogged root would mask the legacy linger with a separate
			// reason not to recover the open child.
			until := engine.Now().Add(time.Hour)
			tree.LingerUntil = &until
		}
		seedAt(t, pool, tree, phase.Admitted)
		if tc.rootStatus == "triage" {
			if got := storedIssue(t, pool, root); record.InWorkflow(got) || got.Status != "triage" {
				t.Fatalf("non-workflow root fixture stands at %s with status %s, want a root outside the workflow and not stopped", got.Phase, got.Status)
			}
		}
		if tc.rootLingers {
			if got := storedIssue(t, pool, root); !got.Lingers() || !record.InWorkflow(got) {
				t.Fatalf("legacy linger fixture: root status %s, phase %s, linger %v; want an in-workflow root with a linger",
					got.Status, got.Phase, got.LingerUntil)
			}
		}
	}
	parent := root
	if tc.middleStatus != "" {
		at := phase.Admitted
		if tc.middleStatus == "done" {
			at = phase.Done
		}
		seedBeneath(t, pool, middle, root, root, at, tc.middleStatus)
		parent = middle
	}
	st, failed := seedFailedImplementation(t, pool, engine, record.Issue{
		Key: issue, Tree: root, Parent: &parent, Project: "LEGION", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion",
		Title: "Worker's issue", DefaultBranch: "main", Generation: issueRun, Status: cmp.Or(tc.issueStatus, "in_progress"), Rank: "V",
	}, launch, entry, cmp.Or(tc.cause, supervise.CauseProviderError))
	ctx, worker := t.Context(), failed.Token
	report := func(id string, failed supervise.Claim) error {
		fact := intake.ClaimFailedOf(failed, supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2})
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", id, fact, engine, admissionStub{})
		if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
			return fmt.Errorf("apply distinct failure report %q: result %+v, error %v", id, result, err)
		}
		return nil
	}
	readClaim := func(want supervise.Claim) {
		t.Helper()
		saved, found, err := st.ReadClaim(ctx, want.Token)
		if err != nil || !found || saved.Session != want.Session || saved.Generation != want.Generation || saved.State != supervise.StateFailed {
			t.Fatalf("producer changed or lost claim %s: session %q, launch %d, state %s, found %t, error %v; want %q failed at launch %d until delivery",
				want.Token, saved.Session, saved.Generation, saved.State, found, err, want.Session, want.Generation)
		}
	}
	read := func() int64 {
		t.Helper()
		readClaim(failed)
		row := assertWorkerRecoveryOutbox(t, pool, failed, tc.fresh)
		assertWorkerNotHeld(t, pool, issue)
		if tc.fresh {
			assertWorkerRecoveryMark(t, pool, worker, launch, "queued")
		} else {
			assertWorkerRecoveryMark(t, pool, worker, launch, "")
		}
		if !tc.fresh {
			stopped := tc.issueStatus == "backlog" || tc.rootStatus == "backlog" || tc.middleStatus == "backlog"
			assertCoreWorkerFailure(t, pool, failed, entry, stopped)
		}
		return row
	}

	if err := report("worker-failed", failed); err != nil {
		t.Fatal(err)
	}
	first := read()
	// Each report has a distinct intake key. The two reporters may enter intake together,
	// but neither one may replace the committed recovery row or repeat the core decision.
	start, reports := make(chan struct{}), make(chan error, 2)
	for _, id := range []string{"concurrent-failure-1", "concurrent-failure-2"} {
		go func() {
			<-start
			reports <- report(id, failed)
		}()
	}
	close(start)
	for range 2 {
		if err := <-reports; err != nil {
			t.Error(err)
		}
	}
	if second := read(); second != first {
		t.Fatalf("the same failed launch replaced outbox row %d with %d; want it left queued once", first, second)
	}
	if tc.afterQueued != nil {
		tc.afterQueued(t, pool, engine, failed, first)
		readClaim(failed)
	}
	if tc.later {
		// The executor's launch succeeded at the same step. A failure of that new session is
		// a final failure, but a delayed report of the old launch still does nothing.
		if _, err := pool.Exec(ctx, `update recoveries set outcome = 'ran' where claim = $1`, worker); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, first); err != nil {
			t.Fatal(err)
		}
		newFailure := failed
		newFailure.Generation++
		newFailure.Session = "new-session-for-the-same-entry"
		if err := st.PutClaim(ctx, newFailure); err != nil {
			t.Fatal(err)
		}
		if err := report("old-launch-after-recovery", failed); err != nil {
			t.Fatal(err)
		}
		if notices := noticesOfKind(t, pool, issue, "worker-died"); len(notices) != 0 {
			t.Fatalf("a delayed report of the old launch told %+v, want no notice", notices)
		}
		for _, id := range []string{"new-launch-failed", "new-launch-replay"} {
			if err := report(id, newFailure); err != nil {
				t.Fatal(err)
			}
		}
		readClaim(newFailure)
		assertWorkerNotHeld(t, pool, issue)
		assertWorkerRecoveryOutbox(t, pool, newFailure, false)
		assertWorkerRecoveryMark(t, pool, worker, launch, "ran")
		assertCoreWorkerFailure(t, pool, newFailure, entry, false)
	}
}

// A run with no owner-supplied plan walks the default task: planning at step 1,
// then implementing at step 2.
const recoveryImplementationPlace = 2

func seedFailedImplementation(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue,
	launch uint64, entry int64, cause supervise.FailureCause,
) (*store.Store, supervise.Claim) {
	t.Helper()
	const role = claim.RoleImplementer
	seedAt(t, pool, issue, phase.Implementing)
	seedTreeLifecycle(t, pool, issue.Tree)

	worker := wakeTokenOf(t, issue.Key, role)
	run := seedEntry(t, pool, issue.Key, role, record.RunEntry{Entry: entry}, engine.Now())
	place := record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: recoveryImplementationPlace}
	if run.Claim != worker || run.Mark != record.RunOpen || run.Ref.Generation() != issue.Generation ||
		run.Ref.Place() != place || run.Entry.Entry != entry {
		t.Fatalf("implementation run = %+v; want the open run of %s at generation %d, place %+v, entry %d",
			run, worker, issue.Generation, place, entry)
	}
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the worker's claim store: %v", err)
	}
	t.Cleanup(st.Close)
	project, _ := worker.Project()
	failed, err := st.AdmitClaim(ctx, supervise.Claim{Token: worker, Project: project, Tree: issue.Tree, Issue: issue.Key, Role: role,
		Generation: launch, Session: "failed-implementation-session", State: supervise.StateFailed,
		FailureCause: cause, Failure: "the worker failed while serving the implementation step",
		ServingGeneration: issue.Generation, GivenEntry: entry, ServedEntry: entry})
	if err != nil {
		t.Fatalf("store the failed worker's claim: %v", err)
	}
	return st, failed
}

func assertWorkerNotHeld(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	if got := storedIssue(t, pool, issue); got.Phase != phase.Implementing || got.Hold != nil {
		t.Fatalf("the failure put the implementation at %s with hold %+v; want no new held phase", got.Phase, got.Hold)
	}
	var tasks, held, active, forbidden int
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from plan_tasks where issue = $1),
		(select count(*) from plan_tasks where issue = $1 and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')),
		(select count(*) from plan_tasks where issue = $1 and state = 'running'),
		(select count(*) from outbox where issue = $1 and kind = 'supervise'
		   and payload->>'op' in ('suspend', 'idle_release', 'release', 'pause_stop'))`, issue).Scan(&tasks, &held, &active, &forbidden); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 || held != 0 || active != 1 || forbidden != 0 {
		t.Fatalf("%s: %d tasks, %d running, %d held or stopped, %d suspension/release effects; want one task without a hold, suspension or release",
			issue, tasks, active, held, forbidden)
	}
}

func assertCoreWorkerFailure(t *testing.T, pool *pgxpool.Pool, failed supervise.Claim, entry int64, stopped bool) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		run, found, err := record.NewStore().RunOfEntry(t.Context(), tx, failed.Issue, failed.ServingGeneration, failed.Token, failed.Role, entry)
		if err != nil {
			return err
		}
		place := record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: recoveryImplementationPlace}
		if !found || run.Ref.Place() != place || run.Mark != record.RunEnded {
			return fmt.Errorf("failed entry %d of %s: stored run %+v (found %t), want the ended run at %+v", entry, failed.Token, run, found, place)
		}
		return nil
	})
	key := fmt.Sprintf("worker-failed:%s:%d", failed.Token, failed.Generation)
	ended := workerEnd{Task: "default", Claim: failed.Token, Role: failed.Role, Place: recoveryImplementationPlace,
		Generation: int64(failed.ServingGeneration), Entry: entry, Result: "failed", ReturnedTo: recoveryImplementationPlace}
	if stopped {
		ended.ReturnedTo = 0
		assertWorkerFailureDecision(t, pool, failed.Issue, key, ended, nil)
		if got := superviseRowsOf(t, pool, failed.Issue, "start"); len(got) != 0 {
			t.Fatalf("the core ended stopped work, but the failure queued starts %+v; want none", got)
		}
		return
	}
	next := workerRetry{Task: "default", Claim: failed.Token, Role: failed.Role, Place: recoveryImplementationPlace, Entry: entry + 1, MovedBack: true}
	assertWorkerFailureDecision(t, pool, failed.Issue, key, ended, &next)
}

type workerEnd struct {
	Task       string
	Claim      claim.Token
	Role       claim.Role
	Place      int64
	Generation int64
	Entry      int64
	Result     string
	ReturnedTo int64
}

type workerRetry struct {
	Task      string
	Claim     claim.Token
	Role      claim.Role
	Place     int64
	Entry     int64
	MovedBack bool
}

func assertWorkerFailureDecision(t *testing.T, pool *pgxpool.Pool, issue, key string, ended workerEnd, next *workerRetry) {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(t.Context(), `select effects from core_events
		where core = 'workflow' and subject = $1 and key = $2`, issue, key).Scan(&raw); err != nil {
		t.Fatalf("read the owning core's decision for %s: %v", key, err)
	}
	var effects []struct {
		Workflow struct {
			Kind string
			Step workerEnd
			Owe  workerRetry
		}
	}
	if err := json.Unmarshal(raw, &effects); err != nil {
		t.Fatalf("decode the owning core's decision for %s: %v", key, err)
	}
	var ends []workerEnd
	var retries []workerRetry
	for _, effect := range effects {
		switch e := effect.Workflow; e.Kind {
		case "end_step":
			ends = append(ends, e.Step)
		case "owe_task", "owe_entry":
			retries = append(retries, e.Owe)
		}
	}
	if len(ends) != 1 || ends[0] != ended {
		t.Fatalf("core ends for %s = %+v, want exactly %+v", key, ends, ended)
	}
	if next == nil && len(retries) != 0 {
		t.Fatalf("core retry decisions for stopped work %s = %+v, want none", key, retries)
	}
	if next != nil && (len(retries) != 1 || retries[0] != *next) {
		t.Fatalf("core retry decisions for %s = %+v, want exactly %+v", key, retries, *next)
	}
}

func assertWorkerRecoveryOutbox(t *testing.T, pool *pgxpool.Pool, failed supervise.Claim, fresh bool) int64 {
	t.Helper()
	type outboxEntry struct {
		ID      int64
		Issue   string
		Kind    string
		Payload []byte
	}
	rows, err := pool.Query(t.Context(), `select id, issue, kind, payload from outbox
		where (kind = 'supervise' and payload->>'op' in ('fresh_session', 'compact'))
		   or (kind in ('notice', 'controller_notice') and payload->>'kind' in ('worker-died', 'held'))
		order by id`)
	if err != nil {
		t.Fatalf("read recovery and failure notices from the outbox: %v", err)
	}
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[outboxEntry])
	if err != nil {
		t.Fatalf("read recovery and failure notice payloads: %v", err)
	}
	describe := func() []string {
		var payloads []string
		for _, row := range entries {
			payloads = append(payloads, row.Kind+" on "+row.Issue+": "+string(row.Payload))
		}
		return payloads
	}
	if fresh {
		if len(entries) != 1 || entries[0].Kind != "supervise" {
			t.Fatalf("%s at launch %d: want one fresh_session outbox row and no failure notice, got %v",
				failed.FailureCause, failed.Generation, describe())
		}
		row := entries[0]
		var request struct {
			record.SuperviseRequest
			Recovery struct {
				Case string `json:"case"`
				Step int    `json:"step"`
			} `json:"recovery"`
		}
		if err := json.Unmarshal(row.Payload, &request); err != nil {
			t.Fatalf("decode recovery row: %v", err)
		}
		target, err := request.ClaimOf(failed.Project, row.Issue)
		if err != nil || target != failed.Token || row.Issue != failed.Issue || request.Tree != failed.Tree || request.Role != failed.Role ||
			request.Op != "fresh_session" || request.Recovery.Case != "failed-worker" || request.Recovery.Step != 1 {
			t.Fatalf("want fresh_session step 1 of failed-worker for %s in tree %s, got %s on %s (claim %s, error %v)",
				failed.Token, failed.Tree, row.Payload, row.Issue, target, err)
		}
		return row.ID
	}
	if len(entries) != 1 || entries[0].Issue != failed.Issue || entries[0].Kind != "notice" {
		t.Fatalf("%s: want only the owning workflow's worker-died notice for %s, got %v", failed.FailureCause, failed.Issue, describe())
	}
	var notice record.Notice
	if err := json.Unmarshal(entries[0].Payload, &notice); err != nil {
		t.Fatalf("decode worker-died: %v", err)
	}
	if notice.Kind != "worker-died" || notice.Role != failed.Role || notice.Phase != phase.Implementing ||
		notice.Failure == nil || notice.Failure.Cause != string(failed.FailureCause) || notice.Failure.Detail != failed.Failure ||
		strings.Contains(notice.Reason, "does not work") {
		t.Fatalf("want the owning workflow's worker-died for the failed implementation run, got %s", entries[0].Payload)
	}
	return 0
}

func assertWorkerRecoveryMark(t *testing.T, pool *pgxpool.Pool, worker claim.Token, launch uint64, outcome string) {
	t.Helper()
	type mark struct {
		Claim        claim.Token
		Case         string
		Step         int
		Op           string
		Outcome      string
		FailedLaunch uint64
	}
	rows, err := pool.Query(t.Context(), `select claim, recovery, step, op, outcome, failed_launch from recoveries`)
	if err != nil {
		t.Fatalf("read failed-worker recovery marks: %v", err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[mark])
	if err != nil {
		t.Fatalf("scan failed-worker recovery marks: %v", err)
	}
	if outcome == "" {
		if len(marks) != 0 {
			t.Fatalf("did not queue a recovery; want no recovery mark, got %+v", marks)
		}
		return
	}
	want := mark{Claim: worker, Case: "failed-worker", Step: 1, Op: "fresh_session", Outcome: outcome, FailedLaunch: launch}
	if len(marks) != 1 || marks[0] != want {
		t.Fatalf("recovery marks = %+v, want one mark with the failed claim's exact launch and outcome: %+v", marks, want)
	}
}
