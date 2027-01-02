package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type successorNewsRig struct {
	*newsReconcileRig
	store  *store.Store
	client *workerApprovalNoticeStub
	now    time.Time
}

func newSuccessorNewsRig(t *testing.T) *successorNewsRig {
	t.Helper()
	base := newNewsReconcileRig(t)
	r := &successorNewsRig{newsReconcileRig: base, store: openOutboxStore(t, base.pool), now: time.Now().UTC().Truncate(time.Microsecond)}
	r.client = &workerApprovalNoticeStub{changeSetDispatch: base.client}
	r.runner.dispatch = r.client
	r.runner.now = func() time.Time { return r.now }
	r.member(reconcileRoot, "", phase.Admitted)
	r.member(reconcileChild, reconcileRoot, phase.Admitted)
	r.approve(reconcileRoot, reconcileDoc, 4)
	r.told(reconcileRoot, record.AudienceHolder, 10)
	r.told(reconcileChild, record.AudienceHolder, 10)
	r.told(reconcileRoot, record.AudienceArchitect, 10)
	return r
}

func (r *successorNewsRig) approve(tree, artifact string, version int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: artifact,
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(30 + version)}, EverOpened: true})
	})
}

func (r *successorNewsRig) team(issue string) string {
	r.t.Helper()
	var team string
	r.inTx(func(tx pgx.Tx) error {
		return tx.QueryRow(r.ctx, `insert into task_issue_custody (issue) values ($1) returning team_run::text`, issue).Scan(&team)
	})
	return team
}

func (r *successorNewsRig) bind(issue, task, team string, token claim.Token, session string) store.SavedTaskLaunch {
	r.t.Helper()
	launch, err := r.store.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: uuid.NewString(), Launch: 1}, team, token)
	if err != nil {
		r.t.Fatalf("reserve %s's task %s: %v", issue, task, err)
	}
	if err := r.store.RecordTaskSession(r.ctx, launch, session); err != nil {
		r.t.Fatalf("bind %s's task %s to %s: %v", issue, task, session, err)
	}
	launch.Session = session
	return launch
}

func (r *successorNewsRig) planner() store.SavedTaskLaunch {
	r.t.Helper()
	worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateIdle, 1)
	return r.bind(reconcileRoot, "plan", r.team(reconcileRoot), worker, "worker-planner")
}

func (r *successorNewsRig) implementer() store.SavedTaskLaunch {
	r.t.Helper()
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	worker := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateWorking, 1)
	return r.bind(reconcileChild, "build", r.team(reconcileChild), worker, "worker-implementer")
}

func (r *successorNewsRig) wantVersion(launch store.SavedTaskLaunch, artifact string, want int) {
	r.t.Helper()
	var got int
	err := r.pool.QueryRow(r.ctx, `select coalesce((design_versions->>$3)::int, 0) from task_agent_launches
		where binding_id = $1 and session = $2 and design_versions is not null`, launch.BindingID, launch.Session, "spec:"+artifact).Scan(&got)
	if err != nil || got != want {
		r.t.Fatalf("version of %s's binding %s for %s = %d (%v), want %d", launch.Issue, launch.BindingID, launch.Session, got, err, want)
	}
}

func (r *successorNewsRig) queue(tree string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, tree, r.now) })
}

func (r *successorNewsRig) due(tree string) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.runner.listDue(r.ctx, tree, []record.OutboxKind{record.OutboxKindDesignChanges}, r.now)
	if err != nil {
		r.t.Fatalf("list due design reconciles for %s: %v", tree, err)
	}
	return rows
}

func (r *successorNewsRig) runDue(tree string) record.OutboxRow {
	r.t.Helper()
	rows := r.due(tree)
	if len(rows) != 1 {
		r.t.Fatalf("due design reconciles for %s = %v, want one", tree, rows)
	}
	if err := r.runner.runRow(r.ctx, rows[0]); err != nil {
		r.t.Fatalf("run design reconcile for %s: %v", tree, err)
	}
	return rows[0]
}

func (r *successorNewsRig) retryAt(row record.OutboxRow, wantAttempts int, reason string) time.Time {
	r.t.Helper()
	var at time.Time
	var attempts int
	var failure string
	err := r.pool.QueryRow(r.ctx, `select next_at, attempts, last_error from outbox where id = $1`, row.ID).Scan(&at, &attempts, &failure)
	if err != nil || !at.After(r.now) || attempts != wantAttempts || !strings.Contains(failure, reason) {
		r.t.Fatalf("reconcile %d scheduled for %v after %d attempts with %q (%v), want a future retry with %d attempts and %q",
			row.ID, at, attempts, failure, err, wantAttempts, reason)
	}
	return at
}

func (r *successorNewsRig) restart() {
	prior := r.runner
	r.runner = &outbox{log: prior.log, pool: r.pool, records: r.records, dispatchProject: prior.dispatchProject,
		dispatch: r.client, supervisor: r.sup, project: prior.project, stateDir: prior.stateDir, tokens: prior.tokens,
		gatedSteps: prior.gatedSteps, now: prior.now, acts: prior.acts, owedDelivered: prior.owedDelivered,
		corePoint: prior.corePoint, coreNow: prior.coreNow}
}

type successorNotice struct{ key, text string }

type successorReply struct {
	worker         store.SavedTaskLaunch
	tree, artifact string
	from, to       int
	method         string
	replay         successorNotice
	respond        func(successorNotice) (report.TaskLaunchNoticeReceipt, error)
}

func successorPost(worker store.SavedTaskLaunch, tree, artifact string, from, to int) successorReply {
	return successorReply{worker: worker, tree: tree, artifact: artifact, from: from, to: to, method: http.MethodPost}
}

func successorReceipt(worker store.SavedTaskLaunch, key, state string) report.TaskLaunchNoticeReceipt {
	receipt := report.TaskLaunchNoticeReceipt{MessageID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String(), Issue: worker.Issue,
		Task: worker.Task, Run: worker.Attempt, Launch: worker.Launch, TeamRun: worker.TeamRun, BindingID: worker.BindingID,
		Session: worker.Session, NoticeKey: key, DeliveryState: state}
	if state == report.TaskNoticeSent || state == report.TaskNoticeQueued {
		receipt.EnvelopeID = "envelope-" + receipt.MessageID
	}
	return receipt
}

func (r *successorNewsRig) expect(replies ...successorReply) func() []successorNotice {
	r.t.Helper()
	var seen []successorNotice
	r.client.reply = func(method string, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
		r.t.Helper()
		if len(seen) == len(replies) {
			r.t.Fatalf("extra notice %s %q to %s for %+v under %+v", method, key, session, launch, proof)
		}
		want := replies[len(seen)]
		worker := want.worker
		got := successorNotice{key, text}
		seen = append(seen, got)
		if launch != worker.TaskLaunch || proof != worker.TaskLaunchProof || session != worker.Session || method != want.method {
			r.t.Fatalf("notice %s for %+v to %s under %+v, want %s for %+v to %s under %+v",
				method, launch, session, proof, want.method, worker.TaskLaunch, worker.Session, worker.TaskLaunchProof)
		}
		if suffix, ok := strings.CutPrefix(key, "design-news:"+worker.BindingID+":"); !ok || suffix == "" {
			r.t.Fatalf("notice key %q does not identify binding %s", key, worker.BindingID)
		}
		if want.replay != (successorNotice{}) && got != want.replay {
			r.t.Fatalf("notice replay = %+v, want the saved request %+v", got, want.replay)
		}
		from := "since a version the daemon could not read"
		if want.from != 0 {
			from = fmt.Sprintf("since version %d, which your task last took", want.from)
		}
		for _, part := range []string{fmt.Sprintf("The approved design of %s changed while you hold task %s of %s:", want.tree, worker.Task, worker.Issue),
			fmt.Sprintf("version %d, %s", want.to, from),
			fmt.Sprintf("dispatch doc-read --issue %s --artifact %s --version %d", want.tree, want.artifact, want.to)} {
			if !strings.Contains(text, part) {
				r.t.Fatalf("notice to %s = %q, want %q", session, text, part)
			}
		}
		if want.respond != nil {
			return want.respond(got)
		}
		return successorReceipt(worker, key, report.TaskNoticeSent), nil
	}
	return func() []successorNotice {
		r.t.Helper()
		if len(seen) != len(replies) {
			r.t.Fatalf("noticed %d requests, want %d: %+v", len(seen), len(replies), seen)
		}
		return seen
	}
}

func (r *successorNewsRig) run(tree string, replies ...successorReply) (record.OutboxRow, []successorNotice) {
	r.t.Helper()
	check := r.expect(replies...)
	row := r.runDue(tree)
	return row, check()
}

func TestSuccessorNewsTellsRootAndChildWorkersInOneReconcile(t *testing.T) {
	t.Parallel()
	r := newSuccessorNewsRig(t)
	root, child := r.planner(), r.implementer()
	r.queue(reconcileRoot)
	r.run(reconcileRoot)
	r.approve(reconcileRoot, reconcileDoc, 5)
	r.queue(reconcileRoot)
	_, sent := r.run(reconcileRoot, successorPost(root, reconcileRoot, reconcileDoc, 4, 5), successorPost(child, reconcileRoot, reconcileDoc, 4, 5))
	for _, notice := range sent {
		if !strings.Contains(notice.text, `"Design" changed`) || !strings.Contains(notice.text, `"r2" changed`) {
			t.Fatalf("approval does not name the changed section and requirement: %s", notice.text)
		}
	}
	r.wantVersion(root, reconcileDoc, 5)
	r.wantVersion(child, reconcileDoc, 5)
	r.approve(reconcileRoot, reconcileDoc, 5)
	r.queue(reconcileRoot)
	r.run(reconcileRoot)
	if starts := r.newsStarts(); len(starts) != 0 || len(r.rt.Calls()) != 0 {
		t.Fatalf("worker notices requested a process start: %v, runtime calls %v", startsTo(starts), r.rt.Calls())
	}
}

func TestSuccessorNewsBootQueuesOneReconcileForOwedBindings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"recorded baselines", "earlier release"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSuccessorNewsRig(t)
			root, child := r.planner(), r.implementer()
			from := 4
			if name == "earlier release" {
				from = 0
				r.inTx(func(tx pgx.Tx) error {
					_, err := tx.Exec(r.ctx, `update task_agent_launches set design_versions = null, design_start_versions = null,
						design_versions_at = null where binding_id in ($1, $2)`, root.BindingID, child.BindingID)
					return err
				})
			}
			r.approve(reconcileRoot, reconcileDoc, 5)
			if got := r.reconcilesQueued(); got != 0 {
				t.Fatalf("before boot there are %d reconciles, want none", got)
			}
			boot := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: r.runner.gatedSteps,
				dispatchProject: r.runner.dispatchProject, log: r.runner.log}
			for range 2 {
				if err := boot.reconcileDesignNewsAtBoot(r.ctx, time.Minute); err != nil {
					t.Fatal(err)
				}
				if got := r.reconcilesQueued(); got != 1 {
					t.Fatalf("boot queued %d reconciles for one tree and two owed bindings, want one", got)
				}
			}
			r.wantVersion(root, reconcileDoc, from)
			r.wantVersion(child, reconcileDoc, from)
			r.now = time.Now().UTC()
			r.run(reconcileRoot, successorPost(root, reconcileRoot, reconcileDoc, from, 5), successorPost(child, reconcileRoot, reconcileDoc, from, 5))
			r.wantVersion(root, reconcileDoc, 5)
			r.wantVersion(child, reconcileDoc, 5)
			if err := boot.reconcileDesignNewsAtBoot(r.ctx, time.Minute); err != nil {
				t.Fatal(err)
			}
			if got := r.reconcilesQueued(); got != 0 {
				t.Fatalf("boot after delivery queued %d reconciles, want none", got)
			}
		})
	}
}

func TestSuccessorNewsFollowsApprovalDuringSend(t *testing.T) {
	t.Parallel()
	r := newSuccessorNewsRig(t)
	worker := r.planner()
	r.approve(reconcileRoot, reconcileDoc, 5)
	r.queue(reconcileRoot)
	first := successorPost(worker, reconcileRoot, reconcileDoc, 4, 5)
	first.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
		r.wantVersion(worker, reconcileDoc, 4)
		r.approve(reconcileRoot, reconcileDoc, 6)
		r.queue(reconcileRoot)
		return successorReceipt(worker, notice.key, report.TaskNoticeSent), nil
	}
	initial, original := r.run(reconcileRoot, first)
	r.wantVersion(worker, reconcileDoc, 5)
	followUp, later := r.run(reconcileRoot, successorPost(worker, reconcileRoot, reconcileDoc, 5, 6))
	if followUp.ID == initial.ID || later[0].key == original[0].key {
		t.Fatalf("new approval reused the first reconcile or notice key: rows %d and %d, keys %q and %q", initial.ID, followUp.ID, original[0].key, later[0].key)
	}
	r.wantVersion(worker, reconcileDoc, 6)
	r.queue(reconcileRoot)
	r.run(reconcileRoot)
}

func TestSuccessorNewsFollowsBothTaskSourceTrees(t *testing.T) {
	t.Parallel()
	r := newSuccessorNewsRig(t)
	firstTree, secondTree := "LEGION-610", "LEGION-620"
	firstIssue := "LEGION-611"
	firstDoc, secondDoc := "artifact-610", "artifact-620"
	for _, tree := range []string{firstTree, secondTree} {
		openTree(t, r.pool, "LEGION", tree)
		root := record.Issue{Key: tree, Tree: tree, Project: "LEGION", Title: tree, Phase: phase.Admitted,
			Generation: 1, Status: "in_progress", Rank: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		putOutboxIssue(t, r.pool, r.records, root)
		if tree == firstTree {
			child := root
			child.Key, child.Parent = firstIssue, &firstTree
			putOutboxIssue(t, r.pool, r.records, child)
		}
		r.told(tree, record.AudienceArchitect, 6)
		r.told(tree, record.AudienceHolder, 6)
	}
	r.told(firstIssue, record.AudienceHolder, 6)
	home := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateIdle, 1)
	team := r.team(reconcileRoot)
	r.approve(firstTree, firstDoc, 4)
	r.approve(secondTree, secondDoc, 4)
	first := r.bind(firstIssue, "plan", team, home, "worker-across-trees")
	second := r.bind(secondTree, "plan", team, home, "worker-across-trees")
	r.approve(firstTree, firstDoc, 5)
	r.approve(secondTree, secondDoc, 5)
	r.queue(firstTree)
	r.queue(secondTree)
	firstSend := successorPost(first, firstTree, firstDoc, 4, 5)
	secondSend := successorPost(second, secondTree, secondDoc, 4, 5)
	firstSend.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
		r.runDue(secondTree)
		return successorReceipt(first, notice.key, report.TaskNoticeSent), nil
	}
	secondSend.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
		r.wantVersion(first, firstDoc, 4)
		r.wantVersion(second, secondDoc, 4)
		r.approve(firstTree, firstDoc, 6)
		r.approve(secondTree, secondDoc, 6)
		r.queue(firstTree)
		r.queue(secondTree)
		return successorReceipt(second, notice.key, report.TaskNoticeSent), nil
	}
	_, original := r.run(firstTree, firstSend, secondSend)
	r.wantVersion(first, firstDoc, 5)
	r.wantVersion(second, secondDoc, 5)
	_, firstLater := r.run(firstTree, successorPost(first, firstTree, firstDoc, 5, 6))
	_, secondLater := r.run(secondTree, successorPost(second, secondTree, secondDoc, 5, 6))
	keys := []string{original[0].key, original[1].key, firstLater[0].key, secondLater[0].key}
	slices.Sort(keys)
	if len(slices.Compact(keys)) != 4 {
		t.Fatalf("the two trees and two versions shared notice keys: %q", keys)
	}
	r.wantVersion(first, firstDoc, 6)
	r.wantVersion(second, secondDoc, 6)
	for _, tree := range []string{firstTree, secondTree, reconcileRoot} {
		r.queue(tree)
		r.run(tree)
	}
}

func TestSuccessorNewsReplaysAcceptedSendBeforeLaterApproval(t *testing.T) {
	t.Parallel()
	for _, twoBindings := range []bool{false, true} {
		name := "one binding"
		if twoBindings {
			name = "two bindings of one claim"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSuccessorNewsRig(t)
			worker := r.planner()
			var other store.SavedTaskLaunch
			if twoBindings {
				other = r.bind(reconcileRoot, "inspect", worker.TeamRun, worker.Claim, "worker-other-session")
			}
			r.approve(reconcileRoot, reconcileDoc, 5)
			r.queue(reconcileRoot)
			first := successorPost(worker, reconcileRoot, reconcileDoc, 4, 5)
			first.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
				return successorReceipt(worker, notice.key, report.TaskNoticePending), nil
			}
			replies := []successorReply{first}
			if twoBindings {
				replies = append([]successorReply{successorPost(other, reconcileRoot, reconcileDoc, 4, 5)}, replies...)
			}
			row, original := r.run(reconcileRoot, replies...)
			r.wantVersion(worker, reconcileDoc, 4)
			if twoBindings {
				r.wantVersion(other, reconcileDoc, 5)
			}
			r.now = r.retryAt(row, 1, "waits for the listener's receipt")
			first.method, first.replay = http.MethodPut, original[len(original)-1]
			var receipt report.TaskLaunchNoticeReceipt
			writeFailure := errors.New("accepted approval credit rolled back")
			first.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
				receipt = successorReceipt(worker, notice.key, report.TaskNoticeSent)
				r.pool.PG().SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
					var version int
					if err := tx.QueryRow(ctx, `select (design_versions->>$2)::int from task_agent_launches where binding_id = $1`,
						worker.BindingID, "spec:"+reconcileDoc).Scan(&version); err != nil {
						return err
					}
					if version == 5 {
						r.pool.PG().SetBeforeCommit(nil)
						return writeFailure
					}
					return nil
				})
				return receipt, nil
			}
			t.Cleanup(func() { r.pool.PG().SetBeforeCommit(nil) })
			r.run(reconcileRoot, first)
			r.wantVersion(worker, reconcileDoc, 4)
			retryAt := r.retryAt(row, 2, writeFailure.Error())
			r.approve(reconcileRoot, reconcileDoc, 6)
			r.queue(reconcileRoot)
			r.restart()
			r.now = retryAt
			first.respond = func(successorNotice) (report.TaskLaunchNoticeReceipt, error) {
				r.wantVersion(worker, reconcileDoc, 4)
				return receipt, nil
			}
			replies = []successorReply{first}
			if twoBindings {
				replies = append([]successorReply{successorPost(other, reconcileRoot, reconcileDoc, 5, 6)}, replies...)
			}
			retried, _ := r.run(reconcileRoot, replies...)
			if retried.ID != row.ID {
				t.Fatalf("accepted notice resumed on row %d, want original row %d", retried.ID, row.ID)
			}
			r.wantVersion(worker, reconcileDoc, 5)
			_, next := r.run(reconcileRoot, successorPost(worker, reconcileRoot, reconcileDoc, 5, 6))
			if next[0].key == first.replay.key {
				t.Fatalf("later approval reused the previously accepted key %q", next[0].key)
			}
			r.wantVersion(worker, reconcileDoc, 6)
			if twoBindings {
				r.wantVersion(other, reconcileDoc, 6)
			}
			r.queue(reconcileRoot)
			r.run(reconcileRoot)
		})
	}
}

func TestSuccessorNewsDoesNotCreditCustodyClosedBeforeNotice(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"local close before preparation", "Dispatch close before acceptance"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSuccessorNewsRig(t)
			worker := r.planner()
			r.approve(reconcileRoot, reconcileDoc, 5)
			r.queue(reconcileRoot)
			if name == "local close before preparation" {
				var closed bool
				r.client.changeSetDispatch.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
					if pair != reconcilePair || closed {
						t.Fatalf("unexpected change-set read %+v after closing custody=%t", pair, closed)
					}
					r.inTx(func(tx pgx.Tx) error {
						_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where binding_id = $1`, worker.BindingID)
						return err
					})
					closed = true
					return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To}, nil
				}
				r.run(reconcileRoot)
				if !closed {
					t.Fatal("the binding never closed between the read of owed workers and the preparation of their notices")
				}
			} else {
				refused := successorPost(worker, reconcileRoot, reconcileDoc, 4, 5)
				refused.respond = func(successorNotice) (report.TaskLaunchNoticeReceipt, error) {
					return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
				}
				r.run(reconcileRoot, refused)
			}
			r.wantVersion(worker, reconcileDoc, 4)
			if queued := r.reconcilesQueued(); queued != 0 {
				t.Fatalf("closing custody left %d reconciles, want none", queued)
			}
			r.queue(reconcileRoot)
			r.run(reconcileRoot)
		})
	}
}

func TestSuccessorNewsWaitsForCreditAfterRouteOrKeyRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, message, reason string
		status                      int
	}{
		{name: "no route", status: http.StatusNotFound, code: "NO_ROUTE", reason: "waits for Dispatch's task launch notice route"},
		{name: "key conflict", status: http.StatusConflict, code: "TASK_LAUNCH_NOTICE_KEY_CONFLICT", message: "the notice key is reused",
			reason: "waits for its exact receipt: TASK_LAUNCH_NOTICE_KEY_CONFLICT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSuccessorNewsRig(t)
			worker := r.planner()
			r.approve(reconcileRoot, reconcileDoc, 5)
			r.queue(reconcileRoot)
			first := successorPost(worker, reconcileRoot, reconcileDoc, 4, 5)
			first.respond = func(successorNotice) (report.TaskLaunchNoticeReceipt, error) {
				return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: tc.status, Code: tc.code, Message: tc.message}
			}
			row, sent := r.run(reconcileRoot, first)
			r.wantVersion(worker, reconcileDoc, 4)
			r.now = r.retryAt(row, 1, tc.reason)
			read := first
			read.method, read.replay = http.MethodPut, sent[0]
			if tc.code == "NO_ROUTE" {
				read.respond = func(successorNotice) (report.TaskLaunchNoticeReceipt, error) {
					return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND"}
				}
				post := first
				post.replay = sent[0]
				post.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
					return successorReceipt(worker, notice.key, report.TaskNoticePending), nil
				}
				r.restart()
				r.run(reconcileRoot, read, post)
				r.wantVersion(worker, reconcileDoc, 4)
				r.now = r.retryAt(row, 2, "waits for the listener's receipt")
				read.respond = func(notice successorNotice) (report.TaskLaunchNoticeReceipt, error) {
					return successorReceipt(worker, notice.key, report.TaskNoticeQueued), nil
				}
				r.run(reconcileRoot, read)
				r.wantVersion(worker, reconcileDoc, 5)
				r.queue(reconcileRoot)
				r.run(reconcileRoot)
			} else {
				r.approve(reconcileRoot, reconcileDoc, 6)
				r.queue(reconcileRoot)
				r.run(reconcileRoot, read)
				r.wantVersion(worker, reconcileDoc, 4)
				r.retryAt(row, 2, tc.reason)
			}
		})
	}
}

func TestSuccessorNewsKeepsArchitectPublicationIndependent(t *testing.T) {
	t.Parallel()
	architectPair := record.VersionPair{ArtifactID: reconcileDoc, From: 9, To: 10}
	workerPair := record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 10}
	var control string
	for _, name := range []string{"architect alone", "worker sent", "worker history unavailable"} {
		t.Run(name, func(t *testing.T) {
			r := newSuccessorNewsRig(t)
			var worker store.SavedTaskLaunch
			if name != "architect alone" {
				worker = r.planner()
			}
			r.approve(reconcileRoot, reconcileDoc, 10)
			r.told(reconcileRoot, record.AudienceArchitect, 9)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
			architect := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
			shim := fake.NewConn()
			r.sup.deps.Conns.(*fake.Conns).Register(architect.Claim().Token, shim)
			const readFailure = "worker change set was unavailable"
			r.client.changeSetDispatch.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
				heading := "Architect's change"
				switch pair {
				case architectPair:
				case workerPair:
					if name == "worker history unavailable" {
						return documents.ArtifactChanges{}, errors.New(readFailure)
					}
					heading = "Worker's change"
				default:
					t.Fatalf("unexpected change-set read %+v", pair)
				}
				return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
					Sections: []documents.ArtifactSectionChange{{Heading: heading, Change: documents.ChangeChanged}}}, nil
			}
			r.queue(reconcileRoot)
			if name == "worker sent" {
				r.run(reconcileRoot, successorPost(worker, reconcileRoot, reconcileDoc, 4, 10))
				r.wantVersion(worker, reconcileDoc, 10)
			} else {
				row, _ := r.run(reconcileRoot)
				if name == "worker history unavailable" {
					r.retryAt(row, 1, readFailure)
					r.wantVersion(worker, reconcileDoc, 4)
					if !slices.Contains(r.client.changeSetDispatch.changes, workerPair) {
						t.Fatalf("missing worker change-set read: %+v", r.client.changeSetDispatch.changes)
					}
				}
			}
			starts := r.newsStarts()
			if got := startsTo(starts); !slices.Equal(got, []string{reconcileRoot + "/architect@"}) {
				t.Fatalf("news queued %v, want the root architect alone", got)
			}
			if err := r.runner.runRow(r.ctx, starts[0].row); err != nil {
				t.Fatalf("publish the architect's news: %v", err)
			}
			_, carried := pendingNews(t, architect)
			want := []record.DeliveryNewsItem{newsItem(reconcileRoot, record.AudienceArchitect, record.DesignStepSpec, reconcileDoc, 9, 10)}
			if !reflect.DeepEqual(carried.Items, want) {
				t.Fatalf("architect publication carries %+v, want %+v", carried.Items, want)
			}
			prompts := shim.Prompts()
			if len(prompts) != 1 || !strings.Contains(prompts[0].Message, "version 10, since version 9") ||
				!strings.Contains(prompts[0].Message, "Architect's change") {
				t.Fatalf("architect received %+v, want one prompt with its own 9 to 10 change", prompts)
			}
			if name == "architect alone" {
				control = prompts[0].Message
			} else if prompts[0].Message != control {
				t.Fatalf("worker news changed the architect's prompt: got %q, want %q", prompts[0].Message, control)
			}
		})
	}
}

func TestSuccessorNewsReadmittedReviewerTakesOwedApprovalOnceThroughSelectedLaunch(t *testing.T) {
	t.Parallel()
	model := newNewsModel(t, 0)
	path := model.r
	st := model.claims.Store
	client := &workerApprovalNoticeStub{changeSetDispatch: path.client}
	r := &successorNewsRig{newsReconcileRig: &newsReconcileRig{t: t, ctx: path.ctx, pool: path.pool, records: path.records, runner: path.runner}, client: client}
	r.runner.dispatch = client
	reviewer := model.reviewer.machine.Claim()
	holdWorkerLaunches(t, r.ctx, r.pool, nil)
	launches, err := st.TaskClaimLaunches(r.ctx, reviewer.Token)
	if err != nil || len(launches) != 1 {
		t.Fatalf("reviewer holds %v before readmission (%v), want one launch", launches, err)
	}
	prior := launches[0]
	if err := st.RecordTaskSession(r.ctx, prior, reviewer.Session); err != nil {
		t.Fatalf("record the old reviewer session: %v", err)
	}
	prior.Session = reviewer.Session
	r.wantVersion(prior, pathDoc, 4)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where binding_id = $1`, prior.BindingID)
		return err
	})

	model.approve(false)
	before := readIssue(t, r.pool, pathRoot)
	path.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	asked := model.readsOf(pathChild)
	path.statusEvent(pathRoot, "todo")
	root := readIssue(t, r.pool, pathRoot)
	if root.Generation != before.Generation+1 || root.Lingers() || model.readsOf(pathChild)-asked != 1 {
		t.Fatalf("readmitted root = %+v, child task rereads = %d, want next generation and one reread", root, model.readsOf(pathChild)-asked)
	}
	if starts, agents := reviewerStartRows(t, path), model.agentRecords(); len(starts) != 0 || len(agents) != 0 {
		t.Fatalf("readmission kept stale reviewer starts %v or phase credits %v", starts, agents)
	}
	launch := prior.TaskLaunch
	launch.Launch++
	next, err := st.ReserveTaskLaunch(r.ctx, launch, prior.TeamRun, reviewer.Token)
	if err != nil {
		t.Fatalf("reserve the reviewer's next launch: %v", err)
	}
	path.marks++
	applyFact(t, r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, path.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: 5, ApprovedVersion: 5, ApprovedMark: record.EventMark{Seq: path.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, path.engine, path.admission)

	run := func(replies ...successorReply) {
		t.Helper()
		check := r.expect(replies...)
		row := mustOutboxRow(t, pathRoot, record.DesignNewsReconcile{}, r.runner.now())
		if err := r.runner.execute(r.ctx, row); err != nil {
			t.Fatalf("reconcile readmitted reviewer news: %v", err)
		}
		check()
	}
	run()
	child := readIssue(t, r.pool, pathChild)
	if child == nil || len(child.Running) != 1 || child.Running[0].Role != claim.RoleReviewer {
		t.Fatalf("readmitted child = %+v, want a selected review step", child)
	}
	model.relaunch(child.Running[0])
	bound, err := st.ReadTaskLaunch(r.ctx, next.TaskLaunch, next.TeamRun)
	if err != nil || bound.BindingID != next.BindingID || bound.Session != reviewer.Session {
		t.Fatalf("selected reviewer binding = %+v (%v), want binding %s in %s", bound, err, next.BindingID, reviewer.Session)
	}
	r.wantVersion(bound, pathDoc, 4)
	run(successorPost(bound, pathRoot, pathDoc, 4, 5))
	r.wantVersion(bound, pathDoc, 5)
	r.wantVersion(prior, pathDoc, 4)
	run()
}
