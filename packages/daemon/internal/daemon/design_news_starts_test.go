package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestANewsOnlyStartIsQueuedForALiveReviewer(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 1)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	want := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer, Generation: 1, Phase: phase.Reviewing, PlanTask: planwords.DefaultTask, News: true}
	if len(starts) != 1 || starts[0].row.Issue != reconcileRoot || !reflect.DeepEqual(starts[0].request, want) {
		t.Fatalf("the news-only starts = %+v, want one %+v on %s", starts, want, reconcileRoot)
	}

	machine := r.machine(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 1)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the news-only start: %v", err)
	}
	task, news := pendingNews(t, machine)
	if !strings.Contains(task, "version 5, since version 4, which your phase last took") || !strings.Contains(task, `"Design" changed`) {
		t.Fatalf("the reviewer's task = %q, want the spec's pair and its change list", task)
	}
	if !machine.Claim().Pending.NewsOnly || !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the reviewer's task carries %+v, want the news-only item of the spec from 4 to 5", news)
	}
}

func TestNoNewsOnlyStartGoesWhereTheRecordSaysNoNewsMay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		by            supervise.SuspendSource
		given         int64
		lingers, held bool
		queued        bool
	}{
		{name: "a live claim", state: supervise.StateIdle, given: 1, queued: true},
		{name: "a claim owed its phase start", state: supervise.StateIdle, given: 0},
		{name: "a retired claim", state: supervise.StateRetired, given: 1},
		{name: "a failed claim", state: supervise.StateFailed, given: 1},
		{name: "an operator-suspended claim", state: supervise.StateSuspended, by: supervise.SuspendedByOperator, given: 1},
		{name: "an agent the controller suspended", state: supervise.StateSuspended, by: supervise.SuspendedByController, given: 1},
		{name: "a lingering tree", state: supervise.StateIdle, given: 1, lingers: true},
		{name: "an issue not at work", state: supervise.StateIdle, given: 1, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			root := r.member(reconcileRoot, "", phase.Reviewing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			r.holder(reconcileRoot, claim.RoleReviewer, tc.state, tc.by, tc.given)
			if tc.lingers {
				lingers := time.Now().Add(time.Hour)
				root.LingerUntil = &lingers
				putOutboxIssue(t, r.pool, r.records, root)
			}
			if tc.held {
				root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Reviewing}
				putOutboxIssue(t, r.pool, r.records, root)
			}

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			starts := r.newsStarts()
			if queued := len(starts) == 1; queued != tc.queued || len(starts) > 1 {
				t.Fatalf("the news-only starts = %v, want one queued: %t", startsTo(starts), tc.queued)
			}
			if _, recorded := r.recorded(reconcilePair); recorded == (tc.lingers || tc.held) {
				t.Fatalf("the pair recorded = %t, want it recorded only where a member is owed it", recorded)
			}

			machine := r.machine(reconcileRoot, claim.RoleReviewer, tc.state, tc.by, tc.given)
			row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer,
				Generation: 1, Phase: phase.Reviewing, News: true}, time.Now())
			if tc.held {
				row = mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer,
					Generation: 1, Phase: phase.Held, News: true}, time.Now())
			}
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("run the news-only start: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if delivered := machine.Claim().Pending != nil; delivered != tc.queued {
				t.Fatalf("the claim holds %+v after the news-only start, want a task delivered: %t", machine.Claim().Pending, tc.queued)
			}
			if calls := r.rt.Calls(); !tc.queued && len(calls) != 0 {
				t.Fatalf("the news-only start made %d runtime calls, want none: it finishes without acting", len(calls))
			}
		})
	}
}

func TestNoNewsOnlyStartIsQueuedBehindATaskTheHolderHasNotTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		relaunch  bool
		confirmed bool
		queued    bool
	}{
		{name: "a task not taken yet"},
		{name: "a task a turn took", confirmed: true, queued: true},
		{name: "the daemon's own delivery of a relaunch's record, not taken yet", relaunch: true, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Reviewing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			token := r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateWorking, "", 1)
			id, task, generation, worked := "outbox:7", "Review the change.", 1, string(phase.Reviewing)
			if tc.relaunch {
				id, task, generation, worked = "relaunch:QXKZ7TRWJ5", "Your previous process ended.", 0, ""
			}
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, confirmed_at)
					values ($1, $2, $3, now(), $4, $5, case when $6 then now() end)`, string(token), id, task, generation, worked, tc.confirmed)
				return err
			})

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			starts := r.newsStarts()
			if queued := len(starts) == 1; queued != tc.queued || len(starts) > 1 {
				t.Fatalf("the news-only starts = %v, want one queued: %t", startsTo(starts), tc.queued)
			}
			if took, _ := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 4 {
				t.Fatalf("the reviewer's told version = %d, want 4: the news stays owed until a task carrying it is taken", took)
			}
			var drafts []memberDraft
			r.inTx(func(tx pgx.Tx) error {
				root, err := r.records.Issue(r.ctx, tx, reconcileRoot)
				if err != nil {
					return err
				}
				drafts, err = readTreeMembers(r.ctx, tx, r.records, config.DesignGateRootIssues.Steps(), record.NewNewsClaims(*root, nil))
				return err
			})
			want := workflow.NewsWaitsForTask
			if tc.queued {
				want = workflow.NewsSentNow
			}
			if len(drafts) != 1 || drafts[0].state != want {
				t.Fatalf("the summary's members = %+v, want the reviewer's issue told %q", drafts, want)
			}
		})
	}
}

func TestANewsOnlyStartWakesAClaimAnIdleReleaseSuspended(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, 1)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/reviewer@reviewing"}) {
		t.Fatalf("the news-only starts = %v, want the released reviewer's", got)
	}

	machine := r.machine(reconcileRoot, claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, 1)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the news-only start: %v", err)
	}
	if resumes := resumesOf(r.rt, machine.Claim().Token); len(resumes) != 1 {
		t.Fatalf("the start resumed the released reviewer's session %d times, want once", len(resumes))
	}
	if _, news := pendingNews(t, machine); !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the woken reviewer's task carries %+v, want the spec from 4 to 5", news)
	}
}

func TestQueuedLegacyArchitectNewsDoesNotLaunchA2(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    string
		state   supervise.ClaimState
		spawns  int
		resumes int
	}{
		{name: "A2 queued news", mode: "a2", state: supervise.StateQueued},
		{name: "A2 released news", mode: "a2", state: supervise.StateSuspended},
		{name: "A1 released news", mode: "a1", state: supervise.StateSuspended, resumes: 1},
		{name: "A2 plain initial start", mode: "a2", spawns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			root := r.member(reconcileRoot, "", phase.Implementing)
			ctx := t.Context()
			w := &workflowRuntime{pool: r.pool, dispatchProject: root.Project, records: r.records, outbox: r.runner}
			client := architectNewsDispatch{sessionFactWriter{Client: r.runner.dispatch}}
			w.dispatch, r.runner.dispatch = client, client
			w.attachEngineSessionHooks(&r.sup.deps)
			r.sup.deps.EngineSpecs = specs{}
			r.sup.deps.EngineOwnsIssue = func(ctx context.Context, issue string) (bool, error) {
				return record.EngineOwnsIssue(ctx, r.pool, issue)
			}
			token := mustClaimToken(t, root.Key, claim.RoleArchitect)
			conn := fake.NewConn()
			r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
			news := tc.state != ""
			switch tc.state {
			case supervise.StateQueued:
				if _, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: "legion",
					Tree: root.Tree, Issue: root.Key, Role: claim.RoleArchitect, State: tc.state}, ""); err != nil {
					t.Fatal(err)
				}
			case supervise.StateSuspended:
				r.machine(root.Key, claim.RoleArchitect, tc.state, supervise.SuspendedByReleased, 0)
			}
			if news {
				r.told(root.Key, record.AudienceHolder, 5)
				r.told(root.Key, record.AudienceArchitect, 4)
				r.record(reconcilePair, "")
			}
			r.inTx(func(tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: root.Key, Project: root.Project,
					Status: "in_progress", Mode: tc.mode, ModeEpoch: 1, RunEpoch: 1, Revision: 1, AppliedEventSeq: 1, Legion: true})
				if err != nil {
					return err
				}
				if tc.mode == "a1" {
					return record.RetireEngineRuns(ctx, tx, r.records, root.Project, root.Key, r.runner.now())
				}
				_, err = tx.Exec(ctx, `update issues set run_epoch=1 where key=$1`, root.Key)
				return err
			})
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start",
				Role: claim.RoleArchitect, Tree: root.Tree, Generation: root.ArchitectGeneration(), News: news}, time.Now()))
			due, err := r.runner.listDue(ctx, root.Key, []record.OutboxKind{record.OutboxKindSupervise}, r.runner.now())
			if err != nil || len(due) != 1 {
				t.Fatalf("queued %s architect starts due = %d (%v), want one", tc.mode, len(due), err)
			}

			if err := r.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the queued architect start: %v", err)
			}
			if left := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); left != 0 {
				var why string
				err := r.pool.QueryRow(ctx, `select last_error from outbox where issue=$1 and kind='supervise'`, root.Key).Scan(&why)
				t.Fatalf("outbox left %d architect starts, want the row finished without retry: %q (%v)", left, why, err)
			}
			machine, found := r.sup.Machine(token)
			if !found {
				t.Fatal("no architect claim")
			}
			testwait.Returns(t, "the architect's decisions in flight to end", machine.Wait)
			spawns, resumes := r.rt.CallsOf("Spawn"), resumesOf(r.rt, token)
			if len(spawns) != tc.spawns || len(resumes) != tc.resumes {
				t.Errorf("queued architect start called Spawn %d and Resume %d times, want %d and %d",
					len(spawns), len(resumes), tc.spawns, tc.resumes)
			}
			switch {
			case tc.mode == "a1":
				readyClaimOf(t, r.sup, token, claim.RoleArchitect)
				testwait.Returns(t, "the architect's prompt delivery to end", machine.Wait)
				if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, `"Design" changed`) {
					t.Errorf("A1 architect received prompts %+v, want one carrying the recorded design change", prompts)
				}
			case news:
				if got := machine.Claim(); got.State != tc.state || got.Pending != nil || got.LastStartRow != 0 {
					t.Errorf("A2 architect after legacy news = %s, pending %+v, start row %d; want %s with neither recorded start nor delivery",
						got.State, got.Pending, got.LastStartRow, tc.state)
				}
			case len(spawns) == 1:
				got := spawns[0].Spec.Session
				if got.Mode != "a2" || !got.Architect || got.AttemptID == "" || got.SessionID == "" || got.RequestID != "" {
					t.Errorf("initial architect launch = %+v, want a reserved A2 architect session with no agent request", got)
				}
			}
		})
	}
}

type architectNewsDispatch struct{ sessionFactWriter }

func (architectNewsDispatch) IssueRow(_ context.Context, issue string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: issue, LastSeq: 1}, nil
}

func (d architectNewsDispatch) PostQueuedEngineRequest(ctx context.Context, issue, kind, id string, body json.RawMessage) (engineevent.EngineHTTPAnswer, error) {
	if kind != "architect_authority" {
		return d.sessionFactWriter.PostQueuedEngineRequest(ctx, issue, kind, id, body)
	}
	var grant engineevent.EngineArchitectAuthorityRequest
	if err := json.Unmarshal(body, &grant); err != nil || grant.AuthorityEpoch != 1 || grant.ExpectedRevision != 1 ||
		grant.RequestID != id || grant.SessionAttempt == "" || grant.RunEpoch != 1 || grant.ModeEpoch != 1 {
		return engineevent.EngineHTTPAnswer{}, fmt.Errorf("invalid initial architect grant: %+v (%v)", grant, err)
	}
	return engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: kind, Answer: "committed", CurrentRevision: 2,
		Result: json.RawMessage(`{"authority_epoch":1}`)}, nil
}

func TestTheRootArchitectsStartIsQueuedOncePerTree(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)

	for run := range 2 {
		if err := r.reconcile(0); err != nil {
			t.Fatalf("reconcile %d of the tree's news: %v", run+1, err)
		}
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@"}) {
		t.Fatalf("the news-only starts after two reconciles = %v, want the root architect's one", got)
	}

	machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the root architect's news-only start: %v", err)
	}
	task, news := pendingNews(t, machine)
	for _, want := range []string{
		"A person approved a new version of the design of LEGION-600.",
		"The approved design of LEGION-600 changed for LEGION-601, which you hold in accepting:",
		"sign LEGION-601 off with `sign_off`",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("the root architect's task = %q, want it to say %q", task, want)
		}
	}
	if len(news.Items) != 2 {
		t.Fatalf("the root architect's task carries %+v, want its own item and the accepting member's", news)
	}
}

func TestASubArchitectsStartIsQueuedForItsAcceptingChild(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.member(reconcileGrandchild, reconcileChild, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 5)
	r.told(reconcileGrandchild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, "", 0)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileChild + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the sub-architect's of %s alone", got, reconcileChild)
	}

	machine := r.machine(reconcileChild, claim.RoleArchitect, supervise.StateIdle, "", 0)
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the sub-architect's news-only start: %v", err)
	}
	task, news := pendingNews(t, machine)
	if !strings.Contains(task, "changed for LEGION-602, which you hold in accepting:") || strings.Contains(task, "Each issue of the tree") {
		t.Fatalf("the sub-architect's task = %q, want the holder form of its accepting child and no summary of the tree", task)
	}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileGrandchild, 4)}) {
		t.Fatalf("the sub-architect's task carries %+v, want the accepting child's item", news)
	}
}

func TestAnAcceptingChildsOwnArchitectIsToldItsNewsAndTheRootsSummaryNamesIt(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, "", 0)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@", reconcileChild + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the root architect's summary and the start of %s's own architect", got, reconcileChild)
	}

	root := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	own := r.machine(reconcileChild, claim.RoleArchitect, supervise.StateIdle, "", 0)
	for _, start := range starts {
		if err := r.runner.execute(r.ctx, start.row); err != nil {
			t.Fatalf("run the news-only start of %s's architect: %v", start.row.Issue, err)
		}
	}

	const accepting = "The approved design of LEGION-600 changed for LEGION-601, which you hold in accepting:"
	task, news := pendingNews(t, own)
	for _, want := range []string{accepting, "sign LEGION-601 off with `sign_off`"} {
		if !strings.Contains(task, want) {
			t.Fatalf("the task of %s's own architect = %q, want it to say %q", reconcileChild, task, want)
		}
	}
	if strings.Contains(task, "A person approved a new version of the design of LEGION-600.") {
		t.Fatalf("the task of %s's own architect = %q, want no summary of the tree: the summary is the root architect's", reconcileChild, task)
	}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileChild, 4)}) {
		t.Fatalf("the task of %s's own architect carries %+v, want the accepting child's item", reconcileChild, news)
	}

	summary, carried := pendingNews(t, root)
	if !strings.Contains(summary, "A person approved a new version of the design of LEGION-600.") {
		t.Fatalf("the root architect's task = %q, want its summary of the tree", summary)
	}
	if strings.Contains(summary, accepting) {
		t.Fatalf("the root architect's task = %q, want no holder form of %s: its own architect holds it", summary, reconcileChild)
	}
	if want := []record.DeliveryNewsItem{newsItem(reconcileRoot, record.AudienceArchitect, record.DesignStepSpec, reconcileDoc, 4, 5)}; !reflect.DeepEqual(carried.Items, want) {
		t.Fatalf("the root architect's task carries %+v, want its own item alone: %+v", carried.Items, want)
	}
	const prefix = "- LEGION-601, in accepting: "
	var line string
	for _, candidate := range strings.Split(summary, "\n") {
		if strings.HasPrefix(candidate, prefix) {
			line = candidate
		}
	}
	if want := prefix + "owed version 5 of the spec document, since version 4, which its phase last took; a task tells its own architect now."; line != want {
		t.Fatalf("the summary's line for %s = %q, want %q", reconcileChild, line, want)
	}
}
