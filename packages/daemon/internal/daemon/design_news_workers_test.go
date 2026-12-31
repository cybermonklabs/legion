package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type workerNewsDispatch struct {
	*changeSetDispatch
	dispatch.TaskWorkflowClient
	reported map[string]bool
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
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: before.dispatchProject, records: r.records, supervisor: r.sup,
		dispatch: &workerNewsDispatch{changeSetDispatch: r.client, reported: r.reported},
		tokens:   before.tokens, project: before.project, stateDir: before.stateDir, gatedSteps: before.gatedSteps, now: before.now,
		acts: before.acts, owedDelivered: before.owedDelivered, corePoint: before.corePoint, coreNow: before.coreNow,
		reportSender: func(_ context.Context, message notify.Message) error {
			r.sent = append(r.sent, message)
			return nil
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
