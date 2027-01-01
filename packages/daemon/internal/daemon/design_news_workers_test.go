package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type workerNewsDispatch struct {
	*changeSetDispatch
	dispatch.TaskWorkflowClient
	reported map[string]bool
	send     func(context.Context, notify.Message) error
}

func (d *workerNewsDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return false, fmt.Errorf("launch %+v was asked about with no proof", launch)
	}
	if d.reported[session] {
		return false, &dispatch.Error{Status: http.StatusConflict}
	}
	return true, nil
}

func (d *workerNewsDispatch) PostTaskLaunchNotice(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("launch %+v was sent with no notice proof", launch)
	}
	if d.reported[session] {
		return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	}
	if err := d.send(ctx, notify.Message{Target: session, Text: text, IdempotencyKey: key, LiveOnly: true}); err != nil {
		return report.TaskLaunchNoticeReceipt{}, err
	}
	return report.TaskLaunchNoticeReceipt{MessageID: "fake-notice-receipt", DeliveryState: report.TaskNoticeSent}, nil
}

type workerNewsRig struct {
	*newsReconcileRig
	st       *store.Store
	reported map[string]bool
	sent     []notify.Message
	logs     *syncBuffer
}

func newWorkerNewsRig(t *testing.T) *workerNewsRig {
	t.Helper()
	r := &workerNewsRig{newsReconcileRig: newNewsReconcileRig(t), reported: map[string]bool{}}
	r.st = openOutboxStore(t, r.pool)
	r.member(reconcileRoot, "", phase.Admitted)
	r.member(reconcileChild, reconcileRoot, phase.Admitted)
	r.approve(4)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
	r.restart()
	return r
}

func (r *workerNewsRig) restart() {
	logs, log := watchedLog()
	r.logs = logs
	before := r.runner
	client := &workerNewsDispatch{changeSetDispatch: r.client, reported: r.reported, send: func(_ context.Context, message notify.Message) error {
		r.sent = append(r.sent, message)
		return nil
	}}
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: before.dispatchProject, records: r.records, supervisor: r.sup,
		dispatch: client,
		tokens:   before.tokens, project: before.project, stateDir: before.stateDir, gatedSteps: before.gatedSteps, now: before.now,
		acts: before.acts, owedDelivered: before.owedDelivered, corePoint: before.corePoint, coreNow: before.coreNow,
		reportSender: func(_ context.Context, message notify.Message) error {
			return fmt.Errorf("worker news bypassed Dispatch: %s", message.Text)
		},
	}
}

func (r *workerNewsRig) approve(version int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc,
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}, EverOpened: true})
	})
}

func (r *workerNewsRig) launch(issue, task string, role claim.Role, agent claim.Agent, session string) store.SavedTaskLaunch {
	r.t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		r.t.Fatal(err)
	}
	var team string
	r.inTx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
			values ($1, 'legion', $2, $3, $4, 1, $5, '/sessions/ses.jsonl', 'idle', 1, 0, 0, 0, 0, 0)
			on conflict (token) do update set session = excluded.session`, string(token), reconcileRoot, issue, string(role), session); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		return tx.QueryRow(r.ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&team)
	})
	launch, err := r.st.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: uuid.NewString(), Launch: 1}, team, token)
	if err != nil {
		r.t.Fatalf("reserve the launch of %s's %s: %v", issue, task, err)
	}
	if err := r.st.RecordTaskSession(r.ctx, launch, session); err != nil {
		r.t.Fatalf("record the session of %s's %s: %v", issue, task, err)
	}
	return launch
}

func (r *workerNewsRig) end(launch store.SavedTaskLaunch) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
		return err
	})
}

func (r *workerNewsRig) settle() {
	r.t.Helper()
	if err := r.runner.designChanges(r.ctx, record.OutboxRow{ID: 1, Kind: record.OutboxKindDesignChanges, Issue: reconcileRoot}); err != nil {
		r.t.Fatalf("settle the tree's news: %v", err)
	}
	r.deliver()
}

func (r *workerNewsRig) deliver() {
	r.t.Helper()
	for _, start := range r.workerStarts() {
		if err := r.runner.supervise(r.ctx, start.row, start.request); err != nil {
			r.t.Fatalf("run the news-only start %+v: %v", start.request, err)
		}
		r.inTx(func(tx pgx.Tx) error {
			_, err := tx.Exec(r.ctx, `delete from outbox where id = $1`, start.row.ID)
			return err
		})
	}
}

func (r *workerNewsRig) workerStarts() []entryStartRow {
	return slices.DeleteFunc(r.newsStarts(), func(start entryStartRow) bool { return start.request.Role == claim.RoleArchitect })
}

func (r *workerNewsRig) wantTold(when string, sessions ...string) {
	r.t.Helper()
	got := make([]string, 0, len(r.sent))
	for _, message := range r.sent {
		got = append(got, message.Target)
	}
	slices.Sort(got)
	slices.Sort(sessions)
	if !slices.Equal(got, sessions) {
		r.t.Fatalf("%s: the sessions told = %q, want %q", when, got, sessions)
	}
}

func (r *workerNewsRig) wantPassedOver(session, reason string) {
	r.t.Helper()
	for _, line := range releaseLogLines(r.logs, workerPassedOverLine) {
		if strings.Contains(line, "level=INFO") && strings.Contains(line, "session="+session) && strings.Contains(line, reason) {
			return
		}
	}
	r.t.Fatalf("no INFO line says that %s was passed over because %q:\n%s", session, reason, r.logs.String())
}

func TestEachTaskWorkerIsToldANewApprovalOnce(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
	r.launch(reconcileChild, "default/implementer", claim.RoleImplementer, "implementer", "ses-implementer")
	r.settle()
	r.wantTold("with no approval since the two launches")

	r.approve(5)
	r.settle()
	r.wantTold("after version 5 was approved", "ses-implementer", "ses-planner")
	for _, message := range r.sent {
		task := map[string]string{"ses-planner": reconcileRoot + " while you hold its task default/planner", "ses-implementer": reconcileChild + " while you hold its task default/implementer"}[message.Target]
		for _, want := range []string{task, "version 5, since version 4, which your task last took", "Design", "r2",
			"dispatch doc-read --issue " + reconcileRoot + " --artifact " + reconcileDoc + " --version 5"} {
			if !strings.Contains(message.Text, want) {
				t.Fatalf("%s was told %q, want it to say %q", message.Target, message.Text, want)
			}
		}
		if !message.LiveOnly {
			t.Fatalf("the message to %s can go to another session", message.Target)
		}
	}

	r.approve(5)
	r.settle()
	r.wantTold("after version 5 was approved again", "ses-implementer", "ses-planner")
}

func TestTheNewsOfATaskWorkerOutlivesTheDaemon(t *testing.T) {
	t.Parallel()
	t.Run("before the reconcile", func(t *testing.T) {
		t.Parallel()
		r := newWorkerNewsRig(t)
		r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
		r.approve(5)
		r.told(reconcileRoot, record.AudienceArchitect, 5)
		booting := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(), dispatchProject: "LEGION",
			log: quietLogger()}
		if err := booting.reconcileDesignNewsAtBoot(r.ctx, time.Minute); err != nil {
			t.Fatal(err)
		}
		if queued := r.reconcilesQueued(); queued != 1 {
			t.Fatalf("the boot queued %d reconciles, want one: the tree's worker is owed version 5", queued)
		}
		r.restart()
		r.settle()
		r.wantTold("after the restart", "ses-planner")
	})
	t.Run("before the send", func(t *testing.T) {
		t.Parallel()
		r := newWorkerNewsRig(t)
		r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
		r.approve(5)
		if err := r.runner.designChanges(r.ctx, record.OutboxRow{ID: 1, Kind: record.OutboxKindDesignChanges, Issue: reconcileRoot}); err != nil {
			t.Fatal(err)
		}
		r.restart()
		r.deliver()
		r.wantTold("after the restart", "ses-planner")
	})
	t.Run("a launch of an earlier release", func(t *testing.T) {
		t.Parallel()
		r := newWorkerNewsRig(t)
		launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
		r.inTx(func(tx pgx.Tx) error {
			_, err := tx.Exec(r.ctx, `update task_agent_launches set design_versions = null, design_versions_at = null where binding_id = $1::uuid`, launch.BindingID)
			return err
		})
		if err := store.FillLaunchDesign(r.ctx, r.pool, "LEGION"); err != nil {
			t.Fatal(err)
		}
		r.approve(5)
		r.settle()
		r.wantTold("after the first approval since the boot", "ses-planner")
	})
}

func TestWhatASessionStartsFromDecidesItsNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		task    string
		session string
		told    bool
	}{
		{name: "a session that comes back to its task", task: "default/planner", session: "ses-first", told: true},
		{name: "a session that comes back for a later task", task: "default/implementer", session: "ses-first", told: true},
		{name: "a fresh session that goes on with the task of another", task: "default/planner", session: "ses-second", told: true},
		{name: "a later implementer that starts with the approved version", task: "default/implementer", session: "ses-second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newWorkerNewsRig(t)
			first := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-first")
			r.end(first)
			r.approve(5)
			r.settle()
			r.wantTold("while nobody holds a task")

			r.launch(reconcileRoot, tc.task, claim.RolePlanner, "planner", tc.session)
			queued := r.reconcilesQueued()
			r.settle()
			if !tc.told {
				r.wantTold("after it started with version 5")
				if queued != 0 {
					t.Fatalf("its start queued %d reconciles of the news, want none", queued)
				}
				r.approve(6)
				r.settle()
				r.wantTold("after version 6 was approved", tc.session)
				return
			}
			if queued != 1 {
				t.Fatalf("its start queued %d reconciles of the news, want one: version 5 is news to it", queued)
			}
			r.wantTold("after it started", tc.session)
			if want := "version 5, since version 4"; !strings.Contains(r.sent[0].Text, want) {
				t.Fatalf("it was told %q, want %q", r.sent[0].Text, want)
			}
		})
	}
}

func TestATaskWorkerThatIsPassedOverIsLogged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason string
		change func(*workerNewsRig)
	}{
		{"it reported", workerNoLongerHolds, func(r *workerNewsRig) { r.reported["ses-planner"] = true }},
		{"its issue is done", workerUntoldWords(record.UntoldDone), func(r *workerNewsRig) {
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update issues set phase = $2 where key = $1`, reconcileRoot, string(phase.Done))
				return err
			})
		}},
		{"a newer draft waits for approval", workerUntoldWords(record.UntoldHeldBack), func(r *workerNewsRig) {
			approved := 5
			r.inTx(func(tx pgx.Tx) error {
				return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc,
					LatestVersion: 6, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 5}, EverOpened: true})
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newWorkerNewsRig(t)
			r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
			r.approve(5)
			tc.change(r)
			r.settle()
			r.wantTold("a worker that is passed over")
			r.wantPassedOver("ses-planner", tc.reason)
		})
	}
}

func TestTaskWorkersLeaveTheArchitectsNewsAsItIs(t *testing.T) {
	t.Parallel()
	news := func(workers bool) string {
		r := newWorkerNewsRig(t)
		if workers {
			r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", "ses-planner")
			r.launch(reconcileChild, "default/implementer", claim.RoleImplementer, "implementer", "ses-implementer")
		}
		r.approve(5)
		r.settle()
		if starts := startsTo(r.newsStarts()); !slices.Equal(starts, []string{fmt.Sprintf("%s/%s@", reconcileRoot, claim.RoleArchitect)}) {
			t.Fatalf("the news-only starts left are %q, want the architect's alone", starts)
		}
		var said startNews
		root := r.member(reconcileRoot, "", phase.Admitted)
		said, err := r.runner.newsForStart(r.ctx, root, r.newsStarts()[0].request, mustClaimToken(t, reconcileRoot, claim.RoleArchitect))
		if err != nil {
			t.Fatal(err)
		}
		return said.task
	}
	alone, beside := news(false), news(true)
	if alone == "" || alone != beside {
		t.Fatalf("the architect is told %q beside two task workers, want what it is told without them: %q", beside, alone)
	}
}

func (r *workerNewsRig) queueNewsReconcile() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return record.QueueDesignNews(r.ctx, r.records, tx, reconcileRoot, r.runner.now().UTC())
	})
}

func (r *workerNewsRig) runQueuedNewsRows(kinds ...record.OutboxKind) int {
	r.t.Helper()
	rows, err := r.runner.listDue(r.ctx, reconcileRoot, kinds, r.runner.now().UTC())
	if err != nil {
		r.t.Fatalf("list queued news work: %v", err)
	}
	for _, row := range rows {
		if err := r.runner.runRow(r.ctx, row); err != nil {
			r.t.Fatalf("run queued news row %d (%s): %v", row.ID, row.Kind, err)
		}
	}
	return len(rows)
}

func (r *workerNewsRig) reconcileQueuedNews() {
	r.t.Helper()
	if got := r.runQueuedNewsRows(record.OutboxKindDesignChanges); got != 1 {
		r.t.Fatalf("ran %d queued design reconciles, want one", got)
	}
}

func (r *workerNewsRig) drainQueuedNews() {
	r.t.Helper()
	for range 8 {
		if r.runQueuedNewsRows(record.OutboxKindDesignChanges, record.OutboxKindSupervise) == 0 {
			return
		}
	}
	r.t.Fatal("the due outbox work for the tree's news did not drain")
}

func (r *workerNewsRig) singleWorkerNewsStart() entryStartRow {
	r.t.Helper()
	starts := r.workerStarts()
	if len(starts) != 1 {
		r.t.Fatalf("queued worker news starts = %d, want one", len(starts))
	}
	return starts[0]
}

func (r *workerNewsRig) workerDesignVersion(launch store.SavedTaskLaunch, session string) int {
	r.t.Helper()
	workers, err := store.ReadOnly(r.ctx, r.pool, "read the exact worker binding's design version", func(ctx context.Context, tx pgx.Tx) ([]record.TaskWorker, error) {
		return record.ClaimTaskWorkers(ctx, tx, launch.Claim)
	})
	at := slices.IndexFunc(workers, func(worker record.TaskWorker) bool {
		return worker.TaskLaunch == launch.TaskLaunch && worker.TaskLaunchProof == launch.TaskLaunchProof && worker.Session == session
	})
	if err != nil || at < 0 {
		r.t.Fatalf("open worker binding = %+v, %v, want launch %+v under proof %+v for %s",
			workers, err, launch.TaskLaunch, launch.TaskLaunchProof, session)
	}
	return workers[at].Versions[record.DesignStepSpec]
}

func wantWorkerNewsPair(t *testing.T, message notify.Message, session string, launch store.SavedTaskLaunch, from, to int) {
	t.Helper()
	pair := fmt.Sprintf("version %d, since version %d, which your task last took", to, from)
	task := launch.Issue + " while you hold its task " + launch.Task
	if message.Target != session || !message.LiveOnly || message.IdempotencyKey == "" ||
		!strings.Contains(message.Text, pair) || !strings.Contains(message.Text, task) {
		t.Fatalf("worker notice = %+v, want an identified live-only delivery to %s with %q and %q", message, session, pair, task)
	}
}

func TestWorkerNewsFollowsApprovalWhileSendIsInFlight(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	const session = "ses-planner"
	launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
	r.approve(5)
	r.told(reconcileRoot, record.AudienceArchitect, 5)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	start := r.singleWorkerNewsStart()

	sending := make(chan notify.Message, 1)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var first sync.Once
	client := r.runner.dispatch.(*workerNewsDispatch)
	send := client.send
	client.send = func(ctx context.Context, message notify.Message) error {
		first.Do(func() {
			sending <- message
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		return send(ctx, message)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	finished := make(chan struct{})
	var runErr error
	go func() {
		defer close(finished)
		runErr = r.runner.runRow(ctx, start.row)
	}()
	defer func() {
		cancel()
		resume()
		<-finished
	}()

	message := testwait.ReceiveWithin(t, 10*time.Second, "the version 5 worker send", "hold it across the version 6 reconcile", sending)
	wantWorkerNewsPair(t, message, session, launch, 4, 5)
	r.approve(6)
	r.told(reconcileRoot, record.AudienceArchitect, 6)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	var leased bool
	if err := r.pool.QueryRow(r.ctx, `select lease_until > $2 from outbox where id = $1 and lease_token <> ''`,
		start.row.ID, r.runner.now().UTC()).Scan(&leased); err != nil || !leased {
		t.Fatalf("original worker start %d is leased after the version 6 reconcile = %t, %v, want it still in flight", start.row.ID, leased, err)
	}
	if got := r.workerDesignVersion(launch, session); got != 4 {
		t.Fatalf("version recorded during the held version 5 send = %d, want 4", got)
	}
	resume()
	testwait.ReceiveWithin(t, 10*time.Second, "settlement of the version 5 start", "the held sender has returned", finished)
	if runErr != nil {
		t.Fatalf("run the original queued worker start: %v", runErr)
	}
	if got := r.workerDesignVersion(launch, session); got != 5 && got != 6 {
		t.Fatalf("version recorded after settling the original start = %d, want at least 5", got)
	}
	r.drainQueuedNews()

	if len(r.sent) != 2 {
		t.Fatalf("ordinary queued work sent %d notices to the binding after both approvals, want one for 4→5 and one for 5→6; got %+v", len(r.sent), r.sent)
	}
	wantWorkerNewsPair(t, r.sent[0], session, launch, 4, 5)
	wantWorkerNewsPair(t, r.sent[1], session, launch, 5, 6)
	if r.sent[0].IdempotencyKey == r.sent[1].IdempotencyKey {
		t.Fatal("version 6 reused the version 5 delivery key")
	}
	if got := r.workerDesignVersion(launch, session); got != 6 {
		t.Fatalf("version recorded for the original binding = %d, want 6", got)
	}
}

func TestWorkerNewsFollowsApprovalsInBothTaskSourceTrees(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	const session = "ses-planner"
	physical := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
	r.end(physical)
	type source struct {
		tree, issue, artifact string
		binding               store.SavedTaskLaunch
	}
	sources := []source{
		{tree: "LEGION-610", issue: "LEGION-611", artifact: "artifact-610"},
		{tree: "LEGION-620", issue: "LEGION-620", artifact: "artifact-620"},
	}
	putApproval := func(src source, version int) {
		r.inTx(func(tx pgx.Tx) error {
			return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: src.tree, Step: record.DesignStepSpec, ArtifactID: src.artifact,
				LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}, EverOpened: true})
		})
		r.told(src.tree, record.AudienceArchitect, version)
	}
	for i := range sources {
		src := &sources[i]
		openTree(t, r.pool, "LEGION", src.tree)
		root := record.Issue{Key: src.tree, Tree: src.tree, Project: "LEGION", Title: src.tree, Phase: phase.Admitted,
			Generation: 1, Status: "in_progress", Rank: src.tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		putOutboxIssue(t, r.pool, r.records, root)
		if src.issue != src.tree {
			child := root
			child.Key, child.Parent, child.Rank = src.issue, &src.tree, src.issue
			putOutboxIssue(t, r.pool, r.records, child)
		}
		putApproval(*src, 4)
		binding, err := r.st.ReserveTaskLaunch(r.ctx,
			claim.TaskLaunch{Issue: src.issue, Task: "default/planner", Attempt: uuid.NewString(), Launch: 1}, physical.TeamRun, physical.Claim)
		if err != nil {
			t.Fatalf("reserve task of %s on physical claim %s: %v", src.issue, physical.Claim, err)
		}
		if err := r.st.RecordTaskSession(r.ctx, binding, session); err != nil {
			t.Fatalf("record task session of %s: %v", src.issue, err)
		}
		src.binding = binding
		if got := r.workerDesignVersion(binding, session); got != 4 {
			t.Fatalf("%s's source binding starts at version %d, want 4", src.issue, got)
		}
	}
	dueReconciles := func() []record.OutboxRow {
		t.Helper()
		due, err := r.runner.listDue(r.ctx, "", []record.OutboxKind{record.OutboxKindDesignChanges}, r.runner.now().UTC())
		if err != nil {
			t.Fatalf("list due design reconciles: %v", err)
		}
		return due
	}
	approveAndReconcile := func(version int) {
		t.Helper()
		for _, src := range sources {
			putApproval(src, version)
			r.inTx(func(tx pgx.Tx) error {
				return record.QueueDesignNews(r.ctx, r.records, tx, src.tree, r.runner.now().UTC())
			})
		}
		due := dueReconciles()
		if len(due) != len(sources) {
			t.Fatalf("due reconciles for approval %d = %v, want one per source tree", version, due)
		}
		for _, row := range due {
			if err := r.runner.runRow(r.ctx, row); err != nil {
				t.Fatalf("reconcile approval %d on %s: %v", version, row.Issue, err)
			}
		}
	}
	approveAndReconcile(5)
	start := r.singleWorkerNewsStart()
	if start.row.Issue != reconcileRoot {
		t.Fatalf("worker start is filed under %s, want its physical claim issue %s", start.row.Issue, reconcileRoot)
	}

	sending := make(chan notify.Message, 1)
	resume := make(chan struct{})
	client := r.runner.dispatch.(*workerNewsDispatch)
	send := client.send
	var first sync.Once
	client.send = func(ctx context.Context, message notify.Message) error {
		first.Do(func() {
			sending <- message
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		return send(ctx, message)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	finished := make(chan struct{})
	var runErr error
	go func() {
		defer close(finished)
		runErr = r.runner.runRow(ctx, start.row)
	}()
	defer func() {
		cancel()
		<-finished
	}()

	message := testwait.ReceiveWithin(t, 10*time.Second, "the first source tree's version 5 send", "hold the physical start through both version 6 reconciles", sending)
	wantWorkerNewsPair(t, message, session, sources[0].binding, 4, 5)
	approveAndReconcile(6)
	if still := r.singleWorkerNewsStart(); still.row.ID != start.row.ID {
		t.Fatalf("version 6 reconciles replaced the in-flight physical row %d with %d", start.row.ID, still.row.ID)
	}
	if due := dueReconciles(); len(due) != 0 {
		t.Fatalf("work already due after both version 6 reconciles = %v, want both source rows settled", due)
	}
	close(resume)
	testwait.ReceiveWithin(t, 10*time.Second, "the physical start to settle", "both source bindings can finish recording version 5", finished)
	if runErr != nil {
		t.Fatalf("run the original physical worker start: %v", runErr)
	}
	for _, src := range sources {
		if got := r.workerDesignVersion(src.binding, session); got != 5 {
			t.Fatalf("version recorded for %s after the original start = %d, want 5", src.issue, got)
		}
	}
	due := dueReconciles()
	trees := make([]string, 0, len(due))
	for _, row := range due {
		trees = append(trees, row.Issue)
	}
	slices.Sort(trees)
	if want := []string{sources[0].tree, sources[1].tree}; !slices.Equal(trees, want) {
		t.Fatalf("retiring the physical start queued design reconciles for %q, want both task source trees %q", trees, want)
	}
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindDesignChanges, record.OutboxKindSupervise}); !drained {
		t.Fatal("the queued source-tree design news did not drain")
	}
	if len(r.sent) != 4 {
		t.Fatalf("the two source trees sent %d notices, want one for 4→5 and one for 5→6 in each tree; got %+v", len(r.sent), r.sent)
	}
	for i, src := range sources {
		wantWorkerNewsPair(t, r.sent[i], session, src.binding, 4, 5)
		wantWorkerNewsPair(t, r.sent[i+len(sources)], session, src.binding, 5, 6)
		if got := r.workerDesignVersion(src.binding, session); got != 6 {
			t.Fatalf("original binding of %s recorded version %d, want 6", src.issue, got)
		}
	}
}

func TestWorkerNewsReplaysAcceptedSendBeforeLaterApproval(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	const session = "ses-planner"
	launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
	now := time.Now().UTC().Truncate(time.Microsecond)
	r.runner.now = func() time.Time { return now }
	r.approve(5)
	r.told(reconcileRoot, record.AudienceArchitect, 5)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	start := r.singleWorkerNewsStart()

	type sendAttempt struct {
		message       notify.Message
		beforeVersion int
	}
	type deliveryKey struct {
		session, key string
	}
	var attempts []sendAttempt
	var accepted []notify.Message
	seen := make(map[deliveryKey]bool)
	var acceptedFirst, failedRecord atomic.Bool
	send := func(_ context.Context, message notify.Message) error {
		if message.IdempotencyKey == "" {
			return errors.New("the sender requires an idempotency key")
		}
		attempts = append(attempts, sendAttempt{message: message, beforeVersion: r.workerDesignVersion(launch, session)})
		key := deliveryKey{session: message.Target, key: message.IdempotencyKey}
		if !seen[key] {
			seen[key] = true
			accepted = append(accepted, message)
		}
		acceptedFirst.Store(true)
		return nil
	}
	r.runner.dispatch.(*workerNewsDispatch).send = send
	writeFailure := errors.New("version 5 worker record failed before commit")
	r.pool.PG().SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		if !acceptedFirst.Load() || failedRecord.Load() {
			return nil
		}
		workers, err := record.ClaimTaskWorkers(ctx, tx, launch.Claim)
		if err != nil {
			return err
		}
		if len(workers) == 1 && workers[0].BindingID == launch.BindingID &&
			workers[0].Versions[record.DesignStepSpec] == 5 && failedRecord.CompareAndSwap(false, true) {
			return writeFailure
		}
		return nil
	})
	t.Cleanup(func() { r.pool.PG().SetBeforeCommit(nil) })
	if err := r.runner.runRow(r.ctx, start.row); err != nil {
		t.Fatalf("run the initial worker news start: %v", err)
	}
	if len(attempts) != 1 || len(accepted) != 1 || !failedRecord.Load() {
		t.Fatalf("initial sends = %d, accepted = %d, failed record = %t, want one accepted send followed by the failed write", len(attempts), len(accepted), failedRecord.Load())
	}
	wantWorkerNewsPair(t, accepted[0], session, launch, 4, 5)
	if got := r.workerDesignVersion(launch, session); got != 4 {
		t.Fatalf("version recorded after the accepted send and rolled-back record = %d, want 4", got)
	}
	var retryAt time.Time
	var retries int
	var lastError string
	if err := r.pool.QueryRow(r.ctx, `select next_at, attempts, last_error from outbox where id = $1`, start.row.ID).
		Scan(&retryAt, &retries, &lastError); err != nil || retries != 1 || !retryAt.After(now) || !strings.Contains(lastError, writeFailure.Error()) {
		t.Fatalf("failed settlement left retry %d due at %v with %q (read error %v), want one future retry for %v", retries, retryAt, lastError, err, writeFailure)
	}

	r.approve(6)
	r.told(reconcileRoot, record.AudienceArchitect, 6)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	r.restart()
	r.runner.dispatch.(*workerNewsDispatch).send = send
	now = retryAt
	r.drainQueuedNews()

	if len(attempts) < 2 {
		t.Fatalf("the accepted version 5 delivery was never retried after approving version 6; attempts = %+v", attempts)
	}
	if attempts[1].message != attempts[0].message {
		t.Fatalf("the first retry changed the accepted version 5 delivery after version 6 was approved; attempts = %+v", attempts)
	}
	if len(attempts) != 3 || len(accepted) != 2 || attempts[1].beforeVersion != 4 || attempts[2].beforeVersion != 5 {
		t.Fatalf("send attempts = %+v, sender accepted %d notices, want the original send, its deduplicated retry and one new send after 5 was committed", attempts, len(accepted))
	}
	wantWorkerNewsPair(t, accepted[1], session, launch, 5, 6)
	if got := r.workerDesignVersion(launch, session); got != 6 {
		t.Fatalf("version recorded for the original binding after recovery = %d, want 6", got)
	}
	t.Run("two task bindings share one claim", testWorkerNewsRetryKeepsBothBindings)
}

func testWorkerNewsRetryKeepsBothBindings(t *testing.T) {
	r := newWorkerNewsRig(t)
	const firstSession, secondSession = "ses-first", "ses-second"
	first := r.launch(reconcileRoot, "default/a", claim.RolePlanner, "planner", firstSession)
	second := r.launch(reconcileRoot, "default/b", claim.RolePlanner, "planner", secondSession)
	if first.Claim != second.Claim || first.BindingID == second.BindingID {
		t.Fatalf("launches = %+v and %+v, want distinct bindings of the same claim", first, second)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	r.runner.now = func() time.Time { return now }
	r.approve(5)
	r.told(reconcileRoot, record.AudienceArchitect, 5)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	start := r.singleWorkerNewsStart()

	messages := make(map[string][]notify.Message)
	send := func(_ context.Context, message notify.Message) error {
		messages[message.Target] = append(messages[message.Target], message)
		if message.Target == secondSession && len(messages[secondSession]) == 1 {
			return errors.New("the second binding's sender lost its reply")
		}
		return nil
	}
	r.runner.dispatch.(*workerNewsDispatch).send = send
	if err := r.runner.runRow(r.ctx, start.row); err != nil {
		t.Fatalf("run the shared claim's first start: %v", err)
	}
	if a, b := r.workerDesignVersion(first, firstSession), r.workerDesignVersion(second, secondSession); a != 5 || b != 4 {
		t.Fatalf("versions after the second binding's refusal = %d and %d, want 5 and 4", a, b)
	}
	var retryAt time.Time
	if err := r.pool.QueryRow(r.ctx, `select next_at from outbox where id = $1 and attempts = 1`, start.row.ID).Scan(&retryAt); err != nil {
		t.Fatalf("read the shared claim's scheduled retry: %v", err)
	}
	r.approve(6)
	r.told(reconcileRoot, record.AudienceArchitect, 6)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	r.restart()
	r.runner.dispatch.(*workerNewsDispatch).send = send
	now = retryAt
	r.drainQueuedNews()

	a, b := messages[firstSession], messages[secondSession]
	if len(a) != 2 || len(b) != 3 || b[0] != b[1] {
		t.Fatalf("first binding received %+v and second received %+v, want two notices each with only the second binding retrying v5", a, b)
	}
	wantWorkerNewsPair(t, a[0], firstSession, first, 4, 5)
	wantWorkerNewsPair(t, a[1], firstSession, first, 5, 6)
	wantWorkerNewsPair(t, b[0], secondSession, second, 4, 5)
	wantWorkerNewsPair(t, b[2], secondSession, second, 5, 6)
	if a, b := r.workerDesignVersion(first, firstSession), r.workerDesignVersion(second, secondSession); a != 6 || b != 6 {
		t.Fatalf("versions after both bindings recovered = %d and %d, want 6 and 6", a, b)
	}
}

type workerNewsCompletionAuthority struct {
	*workerNewsDispatch
	launch   store.SavedTaskLaunch
	session  string
	replies  atomic.Int32
	reported atomic.Bool
}

func (d *workerNewsCompletionAuthority) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return false, errors.New("a send must not use the separate eligibility read")
}

func (d *workerNewsCompletionAuthority) PostTaskLaunchNotice(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	if launch != d.launch.TaskLaunch || session != d.session || proof != d.launch.TaskLaunchProof {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("notice used launch %+v under proof %+v for %q, want launch %+v under proof %+v for %q",
			launch, proof, session, d.launch.TaskLaunch, d.launch.TaskLaunchProof, d.session)
	}
	d.replies.Add(1)
	if d.reported.Load() {
		return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	}
	return d.workerNewsDispatch.PostTaskLaunchNotice(ctx, launch, session, proof, key, text)
}

func TestWorkerNewsSkipsWorkerWhoseCustodyClosesBeforeNotice(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	const session = "ses-planner"
	launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
	r.approve(5)
	r.told(reconcileRoot, record.AudienceArchitect, 5)
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	start := r.singleWorkerNewsStart()
	var leased record.OutboxRow
	r.inTx(func(tx pgx.Tx) error {
		row, claimed, err := r.records.ClaimRow(r.ctx, tx, start.row.ID, r.runner.now().UTC(), outboxLease)
		if err == nil && !claimed {
			return fmt.Errorf("worker news row %d could not be claimed", start.row.ID)
		}
		leased = row
		return err
	})
	authority := &workerNewsCompletionAuthority{
		workerNewsDispatch: r.runner.dispatch.(*workerNewsDispatch),
		launch:             launch,
		session:            session,
	}
	r.runner.dispatch = authority
	pause := holdLock(t, r.pool.Config(), "the worker news pause read", "lock table project_pauses in access exclusive mode")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	finished := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		defer close(finished)
		done <- r.runner.execute(ctx, leased)
	}()
	defer func() {
		cancel()
		<-finished
	}()

	waiter := awaitWaiter(t, r.pool, done, r.logs, "the worker's pause read before notice submission", "%from project_pauses%", pause)
	if got := authority.replies.Load(); got != 0 {
		t.Fatalf("notice submissions before the pause read answers = %d, want zero", got)
	}
	authority.reported.Store(true)
	if blocked, err := waiter.stillWaits(ctx, r.pool); err != nil || !blocked {
		t.Fatalf("the worker's pause read is blocked after custody closed = %t, %v, want it held before any send", blocked, err)
	}
	pause.commit(t)
	if err := testwait.ReceiveWithin(t, 10*time.Second, "the worker news start to finish", "the pause read can now finish", done); err != nil {
		t.Fatalf("finish the worker news start after its task closed: %v", err)
	}
	if err := r.runner.finish(r.ctx, leased, nil); err != nil {
		t.Fatalf("settle the worker news outbox row: %v", err)
	}
	r.drainQueuedNews()
	if got := authority.replies.Load(); got != 1 {
		t.Fatalf("exact notice submissions after closing custody = %d, want one refusal", got)
	}
	if len(r.sent) != 0 {
		t.Fatalf("the sender got a notice for %s after custody closed for its exact task binding %s: %+v", session, launch.BindingID, r.sent)
	}
}

type workerNoticeReply struct {
	*workerNewsDispatch
	reply     report.TaskLaunchNoticeReceipt
	err       error
	key, text string
}

func (d *workerNoticeReply) PostTaskLaunchNotice(_ context.Context, _ claim.TaskLaunch, _ string, _ claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	d.key, d.text = key, text
	return d.reply, d.err
}

func TestWorkerNewsWaitsForListenerCredit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reply       report.TaskLaunchNoticeReceipt
		err         error
		retryReason string
		recover     bool
	}{
		{name: "rollout without the route", err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}, retryReason: "waits for Dispatch's task launch notice route", recover: true},
		{name: "accepted in Dispatch", reply: report.TaskLaunchNoticeReceipt{MessageID: "kept", DeliveryState: "pending"}, retryReason: "waits for the listener to accept", recover: true},
		{name: "key conflict", err: &dispatch.Error{Status: http.StatusConflict, Code: "TASK_LAUNCH_NOTICE_KEY_CONFLICT", Message: "the notice key is reused"}, retryReason: "the notice key is reused"},
		{name: "listener refused", reply: report.TaskLaunchNoticeReceipt{MessageID: "kept", DeliveryState: "failed", DeliveryError: "listener refused the session"}, retryReason: "listener refused the session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerNewsRig(t)
			const session = "ses-planner"
			launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
			now := time.Now().UTC().Truncate(time.Microsecond)
			r.runner.now = func() time.Time { return now }
			r.approve(5)
			r.told(reconcileRoot, record.AudienceArchitect, 5)
			r.queueNewsReconcile()
			r.reconcileQueuedNews()
			start := r.singleWorkerNewsStart()
			client := &workerNoticeReply{workerNewsDispatch: r.runner.dispatch.(*workerNewsDispatch), reply: tc.reply, err: tc.err}
			r.runner.dispatch = client
			if err := r.runner.runRow(r.ctx, start.row); err != nil {
				t.Fatal(err)
			}
			if got := r.workerDesignVersion(launch, session); got != 4 {
				t.Fatalf("worker version = %d before listener acceptance, want 4", got)
			}
			if want := "design-news:" + launch.BindingID + ":spec@5"; client.key != want || client.text == "" {
				t.Fatalf("outbox submitted key %q and text %q, want key %q and a notice", client.key, client.text, want)
			}
			var retryAt time.Time
			var failure string
			if err := r.pool.QueryRow(r.ctx, `select next_at, last_error from outbox where id = $1`, start.row.ID).Scan(&retryAt, &failure); err != nil ||
				!strings.Contains(failure, tc.retryReason) {
				t.Fatalf("original outbox row = %q, %v, want a retained row with %q", failure, err, tc.retryReason)
			}
			if !tc.recover {
				return
			}
			r.restart()
			next := &workerNoticeReply{workerNewsDispatch: r.runner.dispatch.(*workerNewsDispatch), reply: report.TaskLaunchNoticeReceipt{MessageID: "kept", DeliveryState: "queued"}}
			r.runner.dispatch = next
			now = retryAt
			r.drainQueuedNews()
			if next.key != client.key || next.text != client.text || r.workerDesignVersion(launch, session) != 5 {
				t.Fatalf("replay used key %q and text %q, want the original notice to credit only after listener acceptance", next.key, next.text)
			}
		})
	}
}

func TestWorkerNewsLeavesArchitectPublicationIndependent(t *testing.T) {
	t.Parallel()
	r := newWorkerNewsRig(t)
	const session = "ses-planner"
	launch := r.launch(reconcileRoot, "default/planner", claim.RolePlanner, "planner", session)
	r.told(reconcileRoot, record.AudienceArchitect, 9)
	r.approve(10)
	architect := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
	shim := fake.NewConn()
	r.sup.deps.Conns.(*fake.Conns).Register(architect.Claim().Token, shim)
	architectPair := record.VersionPair{ArtifactID: reconcileDoc, From: 9, To: 10}
	workerPair := record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 10}
	workerHistoryError := errors.New("Dispatch could not read the worker's version 4 to 10 change set")
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		switch pair {
		case architectPair:
			return dispatch.ArtifactChanges{ArtifactID: reconcileDoc, From: 9, To: 10,
				Sections: []dispatch.SectionChange{{Heading: "Architect's change", Change: dispatch.ChangeChanged}}}, nil
		case workerPair:
			return dispatch.ArtifactChanges{}, workerHistoryError
		default:
			return dispatch.ArtifactChanges{}, fmt.Errorf("unexpected change-set read: %+v", pair)
		}
	}
	r.queueNewsReconcile()
	r.reconcileQueuedNews()
	for _, start := range r.workerStarts() {
		if err := r.runner.runRow(r.ctx, start.row); err != nil {
			t.Fatalf("run the worker start whose history read fails: %v", err)
		}
	}
	if !slices.Contains(r.client.changes, workerPair) {
		t.Fatalf("change-set requests = %+v, want the worker's failing 4→10 read", r.client.changes)
	}
	if changes, ok := r.recorded(architectPair); !ok || changes.State != record.DesignChangesRead {
		t.Fatalf("architect's 9→10 change set = %+v (found %t), want the successful read", changes, ok)
	}

	starts := r.newsStarts()
	at := slices.IndexFunc(starts, func(start entryStartRow) bool { return start.request.Role == claim.RoleArchitect })
	if at < 0 {
		t.Fatalf("the architect's successful 9→10 read queued no publication while the worker's 4→10 read failed; starts = %v", startsTo(starts))
	}
	if err := r.runner.runRow(r.ctx, starts[at].row); err != nil {
		t.Fatalf("run the architect's queued news start: %v", err)
	}
	_, carried := pendingNews(t, architect)
	prompts := shim.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, "version 10, since version 9") ||
		!strings.Contains(prompts[0].Message, "Architect's change") {
		t.Fatalf("architect shim got %+v, want one prompt with the successful 9→10 changes", prompts)
	}
	if len(carried.Items) != 1 || carried.Items[0].Audience != record.AudienceArchitect || carried.Items[0].To != 10 {
		t.Fatalf("architect's publication carries %+v, want its own version 10 item", carried.Items)
	}
	r.wantTold("while the worker's history read fails")
	if got := r.workerDesignVersion(launch, session); got != 4 {
		t.Fatalf("worker version after the architect's publication = %d, want 4", got)
	}
	r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(r.ctx, r.records, tx, r.runner.gatedSteps, reconcileRoot)
		if err != nil {
			return err
		}
		owed := record.OwedNews(facts).Workers
		if len(owed) != 1 || owed[0].TaskLaunchProof != launch.TaskLaunchProof || owed[0].Session != session ||
			owed[0].Untold != "" || len(owed[0].Items) != 1 {
			return fmt.Errorf("worker news owed after architect publication = %+v, want an item for the original binding %s", owed, launch.BindingID)
		}
		if pair, known := owed[0].Items[0].Pair(); !known || pair != workerPair {
			return fmt.Errorf("worker's owed change set = %+v (known %t), want %+v", pair, known, workerPair)
		}
		return nil
	})
}

func TestReadmittedReviewerUsesIssueNewsUntilItsNextPhaseEntry(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	m.take("reenter")
	m.take("readmit")

	reviewer := record.ToldKey{Issue: pathChild, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleReviewer)}
	shared := record.ToldKey{Issue: pathChild, Audience: record.AudienceHolder}
	m.r.inTx(func(tx pgx.Tx) error {
		runs, err := m.r.records.OpenRuns(m.r.ctx, tx, []string{pathChild})
		if err != nil {
			return err
		}
		if len(runs) != 0 {
			return fmt.Errorf("child runs after root readmission = %+v, want no open run", runs)
		}
		workers, err := record.ClaimTaskWorkers(m.r.ctx, tx, m.reviewer.token)
		if err == nil && len(workers) != 0 {
			return fmt.Errorf("reviewer's native task workers after root readmission = %+v, want no bound session", workers)
		}
		return err
	})
	if row, exists := m.toldRows()[reviewer]; exists {
		t.Fatalf("reviewer's record after root readmission = %+v, want it absent until phase entry", row)
	}
	if got := m.reviewer.reads().agent; got != "" {
		t.Fatalf("model reads holder %q after root readmission, want the issue's own record", got)
	}

	m.take("approve-changed")
	m.take("reconcile")
	told := m.toldRows()[shared]
	if took, known := told.Took(record.DesignStepSpec); !known || took != 4 || !told.OpeningOwed {
		t.Fatalf("issue's holder record after the next approval = %+v, want baseline version 4 and the opening still owed", told)
	}

	m.enterReadmittedReviewer()
	inherited := m.toldRows()[reviewer]
	if took, known := inherited.Took(record.DesignStepSpec); !known || took != 4 || !inherited.OpeningOwed || inherited.Opening != told.Opening {
		t.Fatalf("reviewer's named record after phase entry = %+v, want the issue's baseline version 4 and owed opening %d", inherited, told.Opening)
	}
	if got := m.reviewer.reads().agent; got != reviewer.Agent {
		t.Fatalf("model reads holder %q after phase entry, want %q", got, reviewer.Agent)
	}

	m.quiesce()
	got := m.toldRows()[reviewer]
	if took, known := got.Took(record.DesignStepSpec); !known || took != 5 || got.OpeningOwed {
		t.Fatalf("reviewer's named record after taking the news = %+v, want version 5 and the opening settled", got)
	}
	if !slices.ContainsFunc(m.reviewer.took, func(id string) bool {
		prompt := m.child.prompts[id]
		return prompt != nil && prompt.record == reviewer.Agent && prompt.opening == inherited.Opening &&
			slices.Contains(prompt.pairs, newsModelLink{from: 4, to: 5})
	}) {
		t.Fatalf("the reviewer took no prompt carrying version 4→5 and opening %d on its named record", inherited.Opening)
	}
}
