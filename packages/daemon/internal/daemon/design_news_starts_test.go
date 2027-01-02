package daemon

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestANewsOnlyStartIsQueuedForALiveReviewer(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	want := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer, Generation: 1, Phase: phase.Reviewing, PlanTask: planwords.DefaultTask, News: true}
	if len(starts) != 1 || starts[0].row.Issue != reconcileRoot || !reflect.DeepEqual(starts[0].request, want) {
		t.Fatalf("the news-only starts = %+v, want one %+v on %s", starts, want, reconcileRoot)
	}

	r.machine(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)
	task, news := r.says(starts[0].row)
	if !strings.Contains(task, "version 5, since version 4, which your phase last took") || !strings.Contains(task, `"Design" changed`) {
		t.Fatalf("the reviewer is told %q, want the spec's pair and its change list", task)
	}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the reviewer is told the news %+v, want the item of the spec from 4 to 5", news)
	}
}

func TestNoNewsOnlyStartGoesWhereTheRecordSaysNoNewsMay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		given         int64
		lingers, held bool
		queued        bool
	}{
		{name: "a live claim", state: supervise.StateIdle, given: 1, queued: true},
		{name: "a claim owed its phase start", state: supervise.StateIdle, given: 0},
		{name: "a failed claim", state: supervise.StateFailed, given: 1},
		{name: "a lingering tree", state: supervise.StateIdle, given: 1, lingers: true},
		{name: "an issue not at work", state: supervise.StateIdle, given: 1, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			root := r.member(reconcileRoot, "", phase.Reviewing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			r.holder(reconcileRoot, claim.RoleReviewer, tc.state, tc.given)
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

			machine := r.machine(reconcileRoot, claim.RoleReviewer, tc.state, tc.given)
			row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer,
				Generation: 1, Phase: phase.Reviewing, News: true}, time.Now())
			if tc.held {
				row = mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleReviewer,
					Generation: 1, Phase: phase.Held, News: true}, time.Now())
			}
			text, news := r.says(row)
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if told := text != "" && len(news.Items) == 1; told != tc.queued {
				t.Fatalf("the news-only start tells %q with the news %+v, want the agent told: %t", text, news, tc.queued)
			}
			if calls := r.rt.Calls(); !tc.queued && len(calls) != 0 {
				t.Fatalf("the news-only start made %d runtime calls, want none: it finishes without acting", len(calls))
			}
		})
	}
}

func TestNoNewsOnlyStartIsQueuedBesideAMessageOfNewsThatTheWorkingHolderHasNotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		message *record.SuperviseRequest
		queued  bool
	}{
		{name: "no message waits", queued: true},
		{name: "a message of news waits", message: &record.SuperviseRequest{News: true}},
		{name: "the message of its step's entry waits, which tells the news", message: &record.SuperviseRequest{Entry: 1, Task: "Review the change."}},
		{name: "a message that tells no news waits", message: &record.SuperviseRequest{Task: "Look at your checks."}, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Reviewing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			token := r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateWorking, 1)
			if request := tc.message; request != nil {
				request.Op, request.Tree, request.Role, request.Generation, request.Phase = "start", reconcileRoot, claim.RoleReviewer, 1, phase.Reviewing
				message, err := r.runner.startMessage(reconcileRoot, *request, token)
				if err != nil {
					t.Fatalf("make the message of the start %+v: %v", *request, err)
				}
				enqueueOutbox(t, r.pool, r.records, message)
			}

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			starts := r.newsStarts()
			if queued := len(starts) == 1; queued != tc.queued || len(starts) > 1 {
				t.Fatalf("the news-only starts = %v, want one queued: %t", startsTo(starts), tc.queued)
			}
			if took, _ := r.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 4 {
				t.Fatalf("the reviewer's told version = %d, want 4: the news stays owed until a message tells it", took)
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
			if len(drafts) != 1 || drafts[0].state != workflow.NewsSentNow {
				t.Fatalf("the summary's members = %+v, want the reviewer's issue told %q", drafts, workflow.NewsSentNow)
			}
		})
	}
}

func TestTheRootArchitectsStartIsQueuedOncePerTree(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)

	for run := range 2 {
		if err := r.reconcile(0); err != nil {
			t.Fatalf("reconcile %d of the tree's news: %v", run+1, err)
		}
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@"}) {
		t.Fatalf("the news-only starts after two reconciles = %v, want the root architect's one", got)
	}

	r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
	task, news := r.says(starts[0].row)
	for _, want := range []string{
		"A person approved a new version of the design of LEGION-600.",
		"The approved design of LEGION-600 changed for LEGION-601, which you hold in accepting:",
		"sign LEGION-601 off with `sign_off`",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("the root architect is told %q, want it to say %q", task, want)
		}
	}
	if len(news.Items) != 2 {
		t.Fatalf("the root architect is told the news %+v, want its own item and the accepting member's", news)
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
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
	r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, 0)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileChild + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the sub-architect's of %s alone", got, reconcileChild)
	}

	r.machine(reconcileChild, claim.RoleArchitect, supervise.StateIdle, 0)
	task, news := r.says(starts[0].row)
	if !strings.Contains(task, "changed for LEGION-602, which you hold in accepting:") || strings.Contains(task, "Each issue of the tree") {
		t.Fatalf("the sub-architect is told %q, want the holder form of its accepting child and no summary of the tree", task)
	}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileGrandchild, 4)}) {
		t.Fatalf("the sub-architect is told the news %+v, want the accepting child's item", news)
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
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
	r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, 0)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !reflect.DeepEqual(got, []string{reconcileRoot + "/architect@", reconcileChild + "/architect@"}) {
		t.Fatalf("the news-only starts = %v, want the root architect's summary and the start of %s's own architect", got, reconcileChild)
	}

	r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
	r.machine(reconcileChild, claim.RoleArchitect, supervise.StateIdle, 0)
	summary, carried := r.says(starts[0].row)
	task, news := r.says(starts[1].row)

	const accepting = "The approved design of LEGION-600 changed for LEGION-601, which you hold in accepting:"

	for _, want := range []string{accepting, "sign LEGION-601 off with `sign_off`"} {
		if !strings.Contains(task, want) {
			t.Fatalf("%s's own architect is told %q, want it to say %q", reconcileChild, task, want)
		}
	}
	if strings.Contains(task, "A person approved a new version of the design of LEGION-600.") {
		t.Fatalf("%s's own architect is told %q, want no summary of the tree: the summary is the root architect's", reconcileChild, task)
	}
	if !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileChild, 4)}) {
		t.Fatalf("%s's own architect is told the news %+v, want the accepting child's item", reconcileChild, news)
	}

	if !strings.Contains(summary, "A person approved a new version of the design of LEGION-600.") {
		t.Fatalf("the root architect is told %q, want its summary of the tree", summary)
	}
	if strings.Contains(summary, accepting) {
		t.Fatalf("the root architect is told %q, want no holder form of %s: its own architect holds it", summary, reconcileChild)
	}
	if want := []record.DeliveryNewsItem{newsItem(reconcileRoot, record.AudienceArchitect, record.DesignStepSpec, reconcileDoc, 4, 5)}; !reflect.DeepEqual(carried.Items, want) {
		t.Fatalf("the root architect is told the news %+v, want its own item alone: %+v", carried.Items, want)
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

func TestAnAcceptingChildsNewsPassesOverItsExitedArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		session     string
		startQueued bool
		aboveHolds  bool
	}{
		{name: "an exited architect no start brings back", session: "ses", aboveHolds: true},
		{name: "an exited architect whose start is queued", session: "ses", startQueued: true},
		{name: "an architect that never launched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			child := r.member(reconcileChild, reconcileRoot, phase.Accepting)
			r.told(reconcileRoot, record.AudienceHolder, 5)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
			own := r.holder(reconcileChild, claim.RoleArchitect, supervise.StateQueued, 0)
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update claims set session = $2 where token = $1`, string(own), tc.session)
				return err
			})
			machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: own, Project: "legion", Tree: reconcileRoot, Issue: reconcileChild,
				Role: claim.RoleArchitect, State: supervise.StateQueued, Generation: 1, Session: tc.session})
			if err != nil {
				t.Fatalf("create the claim of %s's own architect: %v", reconcileChild, err)
			}
			if held := machine.View(); held.State != supervise.StateQueued || held.Session != tc.session || held.Locator != nil || held.Stopping {
				t.Fatalf("premise: %s's own architect is %s on session %q with process %+v, stopping %v; want it queued on session %q with no process",
					reconcileChild, held.State, held.Session, held.Locator, held.Stopping, tc.session)
			}
			if tc.startQueued {
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: child.Tree, Role: claim.RoleArchitect,
					Generation: child.GenerationOf("start", claim.RoleArchitect), Task: "accept the child"}, time.Now().Add(time.Hour)))
			}

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}
			var start *entryStartRow
			for _, queued := range r.newsStarts() {
				if queued.row.Issue == reconcileRoot {
					start = &queued
				}
			}
			if start == nil {
				t.Fatalf("the news-only starts = %v, want one of the root architect, which is owed its own item", startsTo(r.newsStarts()))
			}
			r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, 0)
			task, news := r.says(start.row)

			const accepting = "The approved design of LEGION-600 changed for LEGION-601, which you hold in accepting:"

			own4 := newsItem(reconcileRoot, record.AudienceArchitect, record.DesignStepSpec, reconcileDoc, 4, 5)
			if !tc.aboveHolds {
				if strings.Contains(task, accepting) || !reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{own4}) {
					t.Fatalf("the root architect is told %q with the news %+v; want its own item alone and no holder form of %s, whose own architect holds it",
						task, news.Items, reconcileChild)
				}
				return
			}
			if got := startsTo(r.newsStarts()); len(got) != 0 {
				t.Fatalf("beside the root architect's the news-only starts are %v, want none", got)
			}
			for _, want := range []string{accepting, "sign LEGION-601 off with `sign_off`"} {
				if !strings.Contains(task, want) {
					t.Fatalf("the root architect is told %q, want it to say %q", task, want)
				}
			}
			if want := []record.DeliveryNewsItem{own4, heldItem(reconcileChild, 4)}; !reflect.DeepEqual(news.Items, want) {
				t.Fatalf("the root architect is told the news %+v, want its own item and the accepting child's", news.Items)
			}
		})
	}
}
