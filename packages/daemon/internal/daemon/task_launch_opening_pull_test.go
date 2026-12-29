package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestDefaultCheckLaunchUsesTheOpeningPullRequestsExactHead(t *testing.T) {
	t.Parallel()
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const unrelatedHead = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
	const repo = "acme/widgets"
	const number = 41
	opening := &report.ResultPullRequest{Repository: repo, Number: number}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	merge := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Repository: repo, PullRequest: number}
	rows := []dispatch.WorkflowPull{
		{Repository: "acme/assigned", Number: 17, Head: unrelatedHead},
		{Repository: "acme/other", Number: number, Head: unrelatedHead},
		{Repository: repo, Number: 42, Head: unrelatedHead},
	}
	attempt := dispatch.WorkflowAttempt{PlanID: "selected", Definition: check}
	slot := dispatch.WorkflowTaskSlot{ReadinessRevision: 53}
	for _, tc := range []struct {
		name          string
		source        string
		producesWork  bool
		explicit      bool
		hasOpeningRow bool
		openingHead   string
		wantPlacement report.Binding
	}{
		{name: "default check", source: "default", hasOpeningRow: true, openingHead: head,
			wantPlacement: report.Binding{Repository: repo, PullRequest: number, Revision: head}},
		{name: "unread opening head", source: "default", hasOpeningRow: true,
			wantPlacement: report.Binding{Repository: repo, PullRequest: number}},
		{name: "missing opening row", source: "default",
			wantPlacement: report.Binding{Repository: repo, PullRequest: number}},
		{name: "explicit binding takes precedence", source: "default", explicit: true, hasOpeningRow: true, openingHead: head,
			wantPlacement: report.Binding{Repository: "acme/assigned", PullRequest: 17, Revision: unrelatedHead}},
		{name: "authored plan", source: "owner", hasOpeningRow: true, openingHead: head},
		{name: "default with implementation", source: "default", producesWork: true, hasOpeningRow: true, openingHead: head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := &dispatch.WorkflowPlan{ID: "selected", Source: tc.source, Tasks: []dispatch.WorkflowTask{check, merge}}
			if tc.producesWork {
				plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{Role: "implementer", Type: "implementation"})
			}
			pulls := append([]dispatch.WorkflowPull{}, rows...)
			if tc.hasOpeningRow {
				pulls = append(pulls, dispatch.WorkflowPull{Repository: "Acme/Widgets", Number: number, Head: tc.openingHead})
			}
			snapshot := dispatch.WorkflowSnapshot{Plan: plan, OpeningPullRequest: opening, PullRequests: pulls}
			attempt := attempt
			if tc.explicit {
				attempt.Definition.Repository, attempt.Definition.PullRequest = "acme/assigned", 17
			}
			got := taskLaunchBinding(snapshot, attempt, slot, store.SavedTaskLaunch{}, "review")
			if got.Repository != tc.wantPlacement.Repository || got.PullRequest != tc.wantPlacement.PullRequest || got.Revision != tc.wantPlacement.Revision {
				t.Fatalf("launch placement = %s#%d at %q, want %s#%d at %q", got.Repository, got.PullRequest, got.Revision,
					tc.wantPlacement.Repository, tc.wantPlacement.PullRequest, tc.wantPlacement.Revision)
			}
		})
	}
}

func TestAnOrdinaryReviewWithACustomProductionTypeUsesThePullHead(t *testing.T) {
	t.Parallel()
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const merge = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
	snapshot := dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{{Repository: "example/widgets", Number: 41, Head: head, Merge: merge}}}
	attempt := dispatch.WorkflowAttempt{TaskKey: "audit", Definition: dispatch.WorkflowTask{
		Role: "reviewer", Type: "production", Repository: "example/widgets", PullRequest: 41,
	}}
	if got := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "owner").Revision; got != head {
		t.Fatalf("review of a pull at %s binds revision %s, want its head", head, got)
	}
}

func TestDefaultCheckLaunchWaitsForTheOpeningPullRequestHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	acceptance := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Repository: "acme/widgets", PullRequest: 41}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan:               &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check, acceptance}},
		OpeningPullRequest: &report.ResultPullRequest{Repository: "acme/widgets", Number: 41},
		PullRequests:       []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 41}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
			TeamRun: take.TeamRun, Definition: check, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the opening pull request has no recorded head, but the runtime started %d processes", len(calls))
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || client.confirmations != 0 || found && launch.ProcessGeneration != 0 {
		t.Fatalf("launch after reading an unread head = %+v, %t, %v, want no confirmed launch or process", launch, found, err)
	}
	snapshot.PullRequests[0].Head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	slot.ReadinessRevision, client.acceptedRevision = 7, 7
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("after reading the opening pull request's head, the runtime started %d processes, want one", len(calls))
	}
}

func TestDefaultCheckDoesNotStartOnAReplacementPullAtTheSameHead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const repositoryID, pullID = 102, 785
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = custodyPlacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &openingPullConfirmationClient{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		repositoryID:               repositoryID, pullID: pullID + 1,
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(`{
		"opening_pull_request":{"repository":"acme/widgets","number":41,"repository_id":102,"pull_id":785},
		"pull_requests":[{"repository":"acme/widgets","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":786}]
	}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Issue, snapshot.Project, snapshot.Open = custodyTestIssue, "LEGION", true
	snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check}}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
		TeamRun: take.TeamRun, Definition: check, Current: true}}
	slot := dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 || client.confirmations != 0 {
		t.Fatalf("a replacement pull at the same repository, number and head caused %d confirmations and %d spawns, want neither",
			client.confirmations, len(calls))
	}
	if err := json.Unmarshal([]byte(`[
		{"repository":"acme/widgets","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":785}
	]`), &snapshot.PullRequests); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("Dispatch replaced the pull during confirmation: error %v, want changed custody", err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 || client.confirmations != 1 {
		t.Fatalf("the substituted first confirmation caused %d confirmations and %d spawns, want one confirmation and no spawn",
			client.confirmations, len(calls))
	}
	client.pullID = pullID
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.ReviewHead != head {
		t.Fatalf("restoring %s#41 with the original pull id produced %+v, want one launch at %s", repo, calls, head)
	}
}

type openingPullConfirmationClient struct {
	taskConfirmationTestClient
	repositoryID, pullID int64
}

func (c *openingPullConfirmationClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement.RepositoryID, confirmed.Placement.PullID = c.repositoryID, c.pullID
	}
	return confirmed, err
}

func TestReviewerWaitingForPullRequestStopsWhenIssueLeaves(t *testing.T) {
	t.Parallel()
	r := newOpeningPullReviewRig(t)
	row, message := r.holdMessage()
	r.wake()
	r.requireNoLaunch()
	r.requireMessageWaiting(row, message)

	if _, err := r.store.Pool().Exec(t.Context(), `update issues set stopped_by = key, stop_seq = 6
		where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	stoppedBy, err := r.store.IssueStopSource(t.Context(), custodyTestIssue)
	if err != nil || stoppedBy != custodyTestIssue {
		t.Fatalf("the issue stop is not recorded: source %q, error %v", stoppedBy, err)
	}

	r.recordHead()
	for range 2 {
		err := r.work.outbox.execute(t.Context(), r.wakeRow)
		r.requireNoLaunch()
		if err != nil && !errors.Is(err, runtime.ErrProjectReleased) {
			t.Fatalf("replay the first-message wake after the issue stopped: %v", err)
		}
		if r.messageQueued(row) {
			if err := r.work.outbox.deliverHeld(t.Context(), row, message); err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("settle the message after its issue stopped: %v", err)
			}
		}
		r.requireNoPublication()
	}
}

func TestReviewerWaitsForPullRequestAndReceivesHeldMessage(t *testing.T) {
	t.Parallel()
	r := newOpeningPullReviewRig(t)
	row, message := r.holdMessage()
	r.wake()
	r.requireNoLaunch()
	r.requireMessageWaiting(row, message)

	r.recordHead()
	r.wake()
	spec := r.requireOneLaunch()
	if spec.Claim != r.reviewer || spec.Role != claim.RoleReviewer || spec.Issue != custodyTestIssue ||
		spec.Repository.String() != openingPullRepo || spec.ReviewHead != openingPullHead || spec.ReviewBase != openingPullBase {
		t.Fatalf("reviewer spawn = issue %s, role %s, claim %s, repository %s, range %s..%s. Want %s, %s at %s %s..%s",
			spec.Issue, spec.Role, spec.Claim, spec.Repository, spec.ReviewBase, spec.ReviewHead,
			custodyTestIssue, r.reviewer, openingPullRepo, openingPullBase, openingPullHead)
	}
	r.requireMessageWaiting(row, message)
	const session = "ses-reviewer"
	r.rig.conns.Register(r.reviewer, fake.NewConn())
	m, unpin, found, err := r.rig.sup.MachineOf(t.Context(), r.reviewer)
	if err != nil || !found {
		t.Fatalf("read the launched reviewer: found %t, error %v", found, err)
	}
	defer unpin()
	r.rig.sayReady(r.reviewer, m)
	placement := r.client.placement
	if placement == nil || placement.PullRequest != openingPullNumber || placement.Revision != openingPullHead ||
		placement.Repository != openingPullRepo || placement.RepositoryID != openingPullRepositoryID || placement.PullID != openingPullID {
		t.Fatalf("confirmed placement = %+v, want %s#%d (repository id %d, pull id %d) at %s",
			placement, openingPullRepo, openingPullNumber, openingPullRepositoryID, openingPullID, openingPullHead)
	}
	launch, found, err := r.store.LatestTaskLaunch(t.Context(), custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || launch.Claim != r.reviewer || launch.ProcessGeneration != spec.Generation {
		t.Fatalf("review launch = %+v, found %t, error %v. Want the spawned reviewer's exact process generation", launch, found, err)
	}
	r.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{
		Number: launch.Launch, Placement: placement, ReportWriteRoute: report.DurableWriteRoute,
	}}
	r.wake()
	pending := m.View().Claim.Pending
	if r.client.binding.Session != session || pending == nil || pending.TaskLaunch == nil ||
		*pending.TaskLaunch != launch.TaskLaunch || pending.ID != launch.BindingID || !strings.Contains(pending.Task, openingPullHead) {
		t.Fatalf("registered review task = %+v, confirmed session = %q. Want the exact launch and head on %s",
			pending, r.client.binding.Session, session)
	}
	authorized, err := store.TaskDeliveryHeld(t.Context(), r.store.Pool(), launch.TaskLaunch, launch.TaskLaunchProof, r.reviewer, spec.Generation, session)
	if err != nil || !authorized {
		t.Fatalf("the registered reviewer holds the exact task delivery = %t, error %v", authorized, err)
	}
	r.publisher.setAbsent()
	r.publisher.holds(string(r.reviewer), "previous-reviewer-session")
	r.publisher.holdBy(func() string { return "previous-reviewer-session" })
	r.requireMessageWaiting(row, message)
	r.publisher.holds(string(r.reviewer), m.View().Claim.Session)
	r.publisher.holdBy(func() string { return m.View().Claim.Session })
	if err := r.work.outbox.deliverHeld(t.Context(), row, message); err != nil {
		t.Fatalf("deliver the held review message: %v", err)
	}
	r.wake()
	r.requireOneLaunch()
	attempts, received := r.publisher.snapshot()
	if attempts != 1 || len(received) != 1 || received[0].holder != session ||
		received[0].topic != notify.RoleTopicPrefix+string(r.reviewer) || received[0].message != message.message ||
		received[0].payload != message.message {
		t.Fatalf("publication attempts = %d, deliveries = %+v. Want the original message once to %s", attempts, received, session)
	}
	if r.messageQueued(row) {
		t.Fatal("the delivered review message is still queued")
	}
}

const (
	openingPullRepo         = "acme/widgets"
	openingPullNumber       = 41
	openingPullRepositoryID = 102
	openingPullID           = 785
	openingPullHead         = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	openingPullBase         = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
)

type openingPullReviewAuthority struct {
	retroLaunchAuthority
	confirmationCalls int
}

func (c *openingPullReviewAuthority) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.confirmationCalls++
	confirmed, err := c.retroLaunchAuthority.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement.RepositoryID, confirmed.Placement.PullID = openingPullRepositoryID, openingPullID
	}
	return confirmed, err
}

type openingPullReviewRig struct {
	t         *testing.T
	rig       *issueRig
	store     *store.Store
	client    *openingPullReviewAuthority
	work      *workflowRuntime
	snapshot  dispatch.WorkflowSnapshot
	slot      dispatch.WorkflowTaskSlot
	reviewer  claim.Token
	publisher *holderPublisher
	wakeRow   record.OutboxRow
}

func newOpeningPullReviewRig(t *testing.T) *openingPullReviewRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.deps.Specs = specs{project: rig.project, stateDir: t.TempDir(), prompts: composer}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	const agent = "review-seat"
	reviewer, err := claim.AgentToken(rig.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	client := &openingPullReviewAuthority{retroLaunchAuthority: retroLaunchAuthority{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
	}}
	publisher := &holderPublisher{}
	publisher.setAbsent(notify.RoleTopicPrefix + string(reviewer))
	out := &outbox{pool: st.Pool(), records: record.NewStore(), project: rig.project, dispatchProject: "LEGION",
		supervisor: rig.sup, trees: st, notices: publisher, now: time.Now, log: quietLogger()}
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project, outbox: out}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review", Agent: agent}
	acceptance := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Repository: openingPullRepo, PullRequest: openingPullNumber}
	r := &openingPullReviewRig{t: t, rig: rig, store: st, client: client, work: work, reviewer: reviewer, publisher: publisher,
		snapshot: dispatch.WorkflowSnapshot{
			Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Revision: 6,
			Plan: &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check, acceptance}},
			OpeningPullRequest: &report.ResultPullRequest{Repository: openingPullRepo, Number: openingPullNumber,
				RepositoryID: openingPullRepositoryID, PullID: openingPullID},
			PullRequests: []dispatch.WorkflowPull{{Repository: openingPullRepo, Number: openingPullNumber, State: "open",
				RepositoryID: openingPullRepositoryID, PullID: openingPullID}},
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
				TeamRun: take.TeamRun, Definition: check, Current: true}},
		},
		slot: dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
			Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6},
	}
	out.readAffectedIssue = func(ctx context.Context, issue string) error {
		if issue != custodyTestIssue {
			return fmt.Errorf("the reviewer wake read %s, want %s", issue, custodyTestIssue)
		}
		return work.launchSelectedTask(ctx, r.snapshot, r.slot)
	}
	r.wakeRow = mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{
		Op: "start", Tree: custodyTestIssue, Role: claim.RoleReviewer, Generation: 1,
		WakeKind: pods.WakeRoleMessage, WakeDetail: string(reviewer), FirstMessage: true,
	}, time.Now())
	return r
}

func (r *openingPullReviewRig) wake() {
	r.t.Helper()
	if err := r.work.outbox.execute(r.t.Context(), r.wakeRow); err != nil {
		r.t.Fatalf("run the first-message wake for %s: %v", r.reviewer, err)
	}
}

func (r *openingPullReviewRig) recordHead() {
	r.snapshot.Revision, r.slot.ReadinessRevision, r.client.acceptedRevision = 7, 7, 7
	r.snapshot.PullRequests[0].Head = openingPullHead
	r.snapshot.PullRequests[0].Base = "main"
	r.snapshot.PullRequests[0].BaseCommit = openingPullBase
	r.client.reviewBase = openingPullBase
}

func (r *openingPullReviewRig) requireNoLaunch() {
	r.t.Helper()
	launch, found, err := r.store.LatestTaskLaunch(r.t.Context(), custodyTestIssue, "review", custodyTestAttempt)
	spawns, resumes := len(r.rig.rt.CallsOf("Spawn")), len(r.rig.rt.CallsOf("Resume"))
	if err != nil || r.client.confirmationCalls != 0 || spawns != 0 || resumes != 0 ||
		found && (launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || launch.Session != "") {
		r.t.Fatalf("review launch = %+v (found %t, error %v), confirmations = %d, spawns = %d, resumes = %d. Want no confirmation or process",
			launch, found, err, r.client.confirmationCalls, spawns, resumes)
	}
	worker, found, err := r.store.ReadClaim(r.t.Context(), r.reviewer)
	if err != nil || found && (worker.Locator != nil || worker.Budgets.LaunchFailures != 0 || worker.Pending != nil) {
		r.t.Fatalf("unstarted reviewer = %+v (found %t, error %v). Want no process, launch failure charge or task prompt", worker, found, err)
	}
}

func (r *openingPullReviewRig) requireOneLaunch() runtime.SpawnSpec {
	r.t.Helper()
	spawns, resumes := r.rig.rt.CallsOf("Spawn"), r.rig.rt.CallsOf("Resume")
	if len(spawns) != 1 || len(resumes) != 0 {
		r.t.Fatalf("reviewer processes = %d spawns and %d resumes. Want one fresh reviewer", len(spawns), len(resumes))
	}
	return spawns[0].Spec
}

func (r *openingPullReviewRig) holdMessage() (record.OutboxRow, heldMessage) {
	r.t.Helper()
	const text = "Please check the issue before approving."
	out := r.work.outbox
	row := leasedOutboxRow(r.t, out.pool, out.records, mustOutboxRow(r.t, custodyTestIssue,
		record.RoleMessage{Role: string(r.reviewer), Body: text}, time.Now()))
	return row, heldMessage{token: r.reviewer, role: claim.RoleReviewer, what: "the review message", message: text,
		claimEnded: "the review message ended", delivered: "the review message was delivered",
		end: func(ctx context.Context, delivered bool, generation uint64) error {
			if delivered && generation == 0 {
				return fmt.Errorf("the review message was delivered without a process generation")
			}
			return out.finish(ctx, row)
		},
	}
}

func (r *openingPullReviewRig) requireMessageWaiting(row record.OutboxRow, message heldMessage) {
	r.t.Helper()
	if err := r.work.outbox.deliverHeld(r.t.Context(), row, message); !errors.Is(err, wait.ErrWaiting) {
		r.t.Fatalf("deliver the message before the review session holds the role = %v, want a wait", err)
	}
	r.requireNoPublication()
	if !r.messageQueued(row) {
		r.t.Fatal("the review message left the queue while waiting for its session")
	}
}

func (r *openingPullReviewRig) requireNoPublication() {
	r.t.Helper()
	if attempts, received := r.publisher.snapshot(); attempts != 0 || len(received) != 0 {
		r.t.Fatalf("publication attempts = %d, deliveries = %+v. Want no publication to the reviewer", attempts, received)
	}
}

func (r *openingPullReviewRig) messageQueued(row record.OutboxRow) bool {
	r.t.Helper()
	var exists bool
	if err := r.store.Pool().QueryRow(r.t.Context(), "select exists(select 1 from outbox where id = $1)", row.ID).Scan(&exists); err != nil {
		r.t.Fatal(err)
	}
	return exists
}
