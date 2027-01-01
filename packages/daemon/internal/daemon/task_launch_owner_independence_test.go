package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTaskReviewReplacesTheArchitectWhoAuthoredItsInputUnderTheOwnerKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	const priorAttempt = "f6a67ac8-befc-4bbc-b873-b82c626097bb"
	const authorSession = "ses-architect-before-restart"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		Role: claim.RoleArchitect, State: supervise.StateQueued}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, architect)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	if ownerSession := machine.View().Claim.Session; ownerSession == "" || ownerSession == authorSession {
		t.Fatalf("the existing architect should be ready in a new session, got %q", ownerSession)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected", Group: "owner"},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: priorAttempt, TaskKey: "build", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
				Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Session: authorSession}},
				Report: &report.Receipt{ID: "implementation-report", Issue: custodyTestIssue, Run: priorAttempt, Launch: 1,
					Session: authorSession, Status: report.Accepted, Facts: report.Facts{Commit: head}}},
			{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "architect"},
				Inputs:     []dispatch.WorkflowInput{{Attempt: priorAttempt, Attests: true}}},
		}}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	review, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || review.Claim == owner || review.ProcessGeneration == 0 {
		t.Fatalf("review of the owner's work = %+v, found %t, err %v, want an independent process instead of the author’s architect claim %s",
			review, found, err, owner)
	}
	if pending := machine.View().Claim.Pending; pending != nil && pending.TaskLaunch != nil {
		t.Fatalf("the architect received an attestation task for the work it authored: %+v", pending.TaskLaunch)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 2 || calls[1].Spec.Claim != review.Claim || calls[1].Spec.Role != claim.RoleReviewer {
		t.Fatalf("runtime spawned %+v, want the architect and its independent reviewer %s", calls, review.Claim)
	}
}

func TestAttestingReplacesAnAgentWhoWroteAnEarlierInput(t *testing.T) {
	t.Parallel()
	const agent = "checker"
	prior := dispatch.WorkflowAttempt{
		ID: "input", TaskKey: "component",
		Definition: dispatch.WorkflowTask{Role: "implementer", Merges: new(false)},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: agent}},
		Report:     &report.Receipt{Launch: 1},
	}
	source := dispatch.WorkflowAttempt{
		ID: "work", TaskKey: "a", Definition: dispatch.WorkflowTask{Role: "implementer"},
		Inputs:   []dispatch.WorkflowInput{{Attempt: prior.ID}},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "writer"}},
		Report:   &report.Receipt{Launch: 1},
	}
	check := dispatch.WorkflowAttempt{
		ID: "check", TaskKey: "b", Definition: dispatch.WorkflowTask{Role: "repo-checker", Agent: agent, Attests: []string{"a"}},
		Inputs: []dispatch.WorkflowInput{{Attempt: source.ID, Attests: true}},
	}
	snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{prior, source, check}}
	if got := taskAgentKey(snapshot, check); got == agent || got == "" {
		t.Fatalf("an author of the checked input was not replaced: got agent %q", got)
	}
	snapshot.Attempts[0].Definition.Attests = []string{"unrelated"}
	snapshot.Attempts[0].Launches[0].RoleType = "implementation"
	if got := taskAgentKey(snapshot, check); got != agent {
		t.Fatalf("an independent agent was replaced: got %q, want %q", got, agent)
	}
}

func TestReviewLaunchReplacesTheAuthorOfAnUntypedJoin(t *testing.T) {
	const author = "join-author"
	join := dispatch.WorkflowAttempt{
		ID: "join", TaskKey: "join",
		Definition: dispatch.WorkflowTask{Role: "joiner", Attests: []string{"build"}},
		Launches: []dispatch.WorkflowLaunch{
			{Number: 1, Session: "join-session", Agent: author},
			{Number: 2, Session: "later-session", Agent: author, RoleType: "joining"},
		},
		Report: &report.Receipt{Launch: 1, Session: "join-session"},
	}
	review := dispatch.WorkflowAttempt{
		ID: "review", TaskKey: "review",
		Definition: dispatch.WorkflowTask{Role: "reviewer", Agent: author, Attests: []string{"join"}},
		Inputs:     []dispatch.WorkflowInput{{Attempt: join.ID, Attests: true}},
	}
	snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{join, review}}
	if got := taskAgentKey(snapshot, review); got == "" || got == author {
		t.Errorf("the review launch selected %q, want a worker other than the join author", got)
	}
	snapshot.Attempts[0].Launches[0].RoleType = "joining"
	if got := taskAgentKey(snapshot, review); got != author {
		t.Errorf("the review launch replaced the typed attester with %q, want %q", got, author)
	}
}

func TestAnExactOwnerReviewDoesNotReuseAnUnboundArchitect(t *testing.T) {
	t.Parallel()
	for _, definition := range []dispatch.WorkflowTask{
		{Role: "reviewer"},
		{Role: "critic", Type: "reviewing"},
	} {
		t.Run(definition.Role, func(t *testing.T) {
			t.Parallel()
			exactOwnerReviewResumesArchitect(t, definition)
		})
	}
}

func exactOwnerReviewResumesArchitect(t *testing.T, definition dispatch.WorkflowTask) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	f := newSelectedReviewRangeInFormat(t, true, "sha1")
	f.builder.project = r.project
	r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = st, st, f.builder
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: owner, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(owner, conn)
	r.rt.ScriptPodRepository(owner, f.pull.Repository)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, m)
	prior := m.View().Claim
	if prior.State != supervise.StateReady || prior.Session == "" || prior.Locator == nil ||
		prior.WorkingRepository == nil || prior.WorkingRepository.String() != f.pull.Repository {
		t.Fatalf("existing architect must be ready in %s: %+v", f.pull.Repository, prior)
	}
	stale := prior
	oldLocator := *prior.Locator
	oldLocator.Incarnation = "prior-incarnation"
	stale.Locator = &oldLocator
	if err := m.StopReadyTaskProcess(ctx, stale); err == nil {
		t.Fatal("a review start stopped an architect process other than the one it read")
	}
	if current := m.View().Claim; current.State != supervise.StateReady || current.Generation != prior.Generation ||
		current.Locator == nil || current.Locator.Incarnation != prior.Locator.Incarnation || len(r.rt.CallsOf("Suspend")) != 0 {
		t.Fatalf("stale review start disturbed the live architect: %+v", current)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6, reviewBase: f.pull.BaseCommit}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	definition.ID, definition.Agent = "review", "owner"
	definition.Repository, definition.PullRequest = f.pull.Repository, f.pull.Number
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{*f.pull},
		Attempts:     []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun, Current: true, Definition: definition}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	resumes := r.rt.CallsOf("Resume")
	if len(resumes) != 1 || len(conn.Prompts()) != 0 {
		t.Fatalf("exact owner review made %d resumed processes and sent %d prompts to the old process, want a prepared resume and no old prompts",
			len(resumes), len(conn.Prompts()))
	}
	spec := resumes[0].Spec
	if spec.Generation <= prior.Generation || spec.ResumeSession != prior.Session && spec.ResumeSessionID != prior.Session {
		t.Fatalf("review resumed session %q/%q at generation %d, want %q in a new process after generation %d",
			spec.ResumeSession, spec.ResumeSessionID, spec.Generation, prior.Session, prior.Generation)
	}
	if spec.Claim != owner || spec.Env[workspace.ReviewBaseEnv] != f.base || spec.Env[workspace.ReviewHeadEnv] != f.head ||
		spec.Env[workspace.ReviewBaseRefEnv] != "main" {
		t.Fatalf("selected launch = %s at base %q, head %q and ref %q, want owner %s at %s..%s and main",
			spec.Claim, spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], spec.Env[workspace.ReviewBaseRefEnv], owner, f.base, f.head)
	}
}

func TestOwnerTaskUsesArchitectIdentityAndKeepsItsAlreadyConfirmedBinding(t *testing.T) {
	t.Parallel()
	snapshot := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{Group: "owner-alone"}}
	attempt := dispatch.WorkflowAttempt{TaskKey: "build",
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Placement: &report.Placement{Workspace: "issue"}}}}
	slot := dispatch.WorkflowTaskSlot{ReadinessRevision: 7}
	agent := taskAgentKey(snapshot, attempt)
	for _, tc := range []struct {
		number uint64
		want   string
	}{{1, "owner"}, {2, "architect"}} {
		saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: tc.number}}
		binding, err := taskLaunchBinding(snapshot, attempt, slot, saved, agent)
		if err != nil || binding.AgentKey != tc.want {
			t.Errorf("launch %d sends agent key %q (%v), want %q", tc.number, binding.AgentKey, err, tc.want)
		}
	}
}

func TestAuthoredCheckDoesNotReuseTheAgentThatReportedItsProtectedDelivery(t *testing.T) {
	t.Parallel()
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	producer := dispatch.WorkflowAttempt{
		ID: "source-attempt", TaskKey: "work", Current: true,
		Definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Agent: "delivery-worker"},
		Launches: []dispatch.WorkflowLaunch{
			{Number: 1, Agent: "delivery-worker", Session: "source-session"},
			{Number: 2, Agent: "replacement", Session: "replacement-session"},
		},
		Report: &report.Receipt{Run: "source-attempt", Launch: 1, Session: "source-session", Status: report.Accepted},
	}
	merger := dispatch.WorkflowAttempt{
		ID: "merger-attempt", TaskKey: "deliver", Current: true,
		Definition: dispatch.WorkflowTask{ID: "deliver", Role: "merger", MergeOf: "work"},
		Inputs:     []dispatch.WorkflowInput{{Attempt: producer.ID}},
	}
	checker := dispatch.WorkflowAttempt{
		ID: "checker-attempt", TaskKey: "verify", Current: true,
		Definition: dispatch.WorkflowTask{
			ID: "verify", Role: "reviewer", Agent: "delivery-worker",
			Check: &report.PlanCheck{Block: "protected", Merger: "deliver"},
			DependencyInputs: []dispatch.WorkflowDependencyInput{
				{Issue: custodyTestIssue, TaskKey: "deliver", Attempt: producer.ID, Repository: "acme/widgets",
					Revision: head, Evidence: "protected-finalization", RepositoryID: 123, PullRequest: 7, PullID: 456},
			},
		},
		Inputs: []dispatch.WorkflowInput{{Attempt: merger.ID}},
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{producer, merger, checker}}
	if got := taskAgentKey(snapshot, checker); got == "delivery-worker" || got == "" {
		t.Errorf("checker kept the agent of the exact producer report: %q", got)
	}
	checker.Definition.Agent = "replacement"
	if got := taskAgentKey(snapshot, checker); got != "replacement" {
		t.Errorf("checker replaced an agent that did not author the protected work: %q", got)
	}

	prior := checker
	prior.ID = "prior-checker-attempt"
	prior.Current = false
	prior.Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: "delivery-worker", Session: "former-checker-session"}}
	checker.Previous = prior.ID
	snapshot.Attempts = append(snapshot.Attempts, prior)
	if got := taskAgentKey(snapshot, checker); got == "delivery-worker" || got == "" {
		t.Errorf("replacement checker carried forward the original producer's agent: %q", got)
	}

	input := dispatch.WorkflowAttempt{
		ID: "joined-input", TaskKey: "first", Definition: dispatch.WorkflowTask{ID: "first", Role: "implementer"},
		Report:   &report.Receipt{Run: "joined-input", Launch: 1, Session: "former-owner", Status: report.Accepted},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Session: "former-owner"}},
	}
	snapshot.Plan = &dispatch.WorkflowPlan{MergeMode: dispatch.ExplicitMerges, Tasks: []dispatch.WorkflowTask{input.Definition, producer.Definition, merger.Definition}}
	snapshot.Attempts[0].Definition.Role = "joiner"
	snapshot.Attempts[0].Inputs = []dispatch.WorkflowInput{{Attempt: input.ID}}
	snapshot.Attempts = append(snapshot.Attempts, input)
	checker.Previous, checker.Definition.Agent = "", "owner"
	if got := taskAgentKey(snapshot, checker); got == "architect" || got == "" {
		t.Errorf("checker reused the architect who authored a joined input: %q", got)
	}
	snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, dispatch.WorkflowTask{ID: "deliver-first", Role: "merger", MergeOf: "first"})
	if got := taskAgentKey(snapshot, checker); got != "architect" {
		t.Errorf("checker replaced the owner who only authored a separately merged input: %q", got)
	}
}

func TestAuthoredOwnerCheckReevaluatesIndependenceOnANewAttempt(t *testing.T) {
	t.Parallel()
	const source = "protected-producer"
	const fallback = "previous-independent-worker"
	definition := dispatch.WorkflowTask{ID: "verify", Role: "reviewer", Agent: "owner",
		Check: &report.PlanCheck{Block: "protected", Merger: "deliver"}}
	prior := dispatch.WorkflowAttempt{ID: "prior-checker", PlanID: "plan", TaskKey: "verify", Definition: definition,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: fallback, Session: "prior-checker-session"}}}
	current := dispatch.WorkflowAttempt{ID: "current-checker", PlanID: "plan", TaskKey: "verify", Definition: definition, Previous: prior.ID}
	current.Definition.DependencyInputs = []dispatch.WorkflowDependencyInput{{
		Issue: custodyTestIssue, TaskKey: "deliver", Attempt: source, Repository: "acme/widgets",
		Revision: "afc27ea4919b09d87d4eded8c9fd40ff2636f666", Evidence: "protected-finalization", RepositoryID: 123, PullRequest: 7, PullID: 456,
	}}
	producer := dispatch.WorkflowAttempt{ID: source, TaskKey: "work", Definition: dispatch.WorkflowTask{ID: "work", Role: "implementer"},
		Report:   &report.Receipt{Run: source, Launch: 1, Session: "producer-session", Status: report.Accepted},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "producer", Session: "producer-session"}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{prior, producer, current}}
	if got := taskAgentKey(snapshot, current); got != "architect" {
		t.Errorf("new checker on independent delivery uses %q, want architect", got)
	}
	delivery := current.Definition.DependencyInputs[0]
	current.Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: fallback, Session: "confirmed-checker",
		Placement: &report.Placement{Repository: delivery.Repository, Revision: delivery.Revision}}}
	saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: 1}}
	binding, err := taskLaunchBinding(snapshot, current, dispatch.WorkflowTaskSlot{}, saved, taskAgentKey(snapshot, current))
	if err != nil || binding.AgentKey != fallback || binding.Revision != delivery.Revision || binding.PullRequest != 0 {
		t.Errorf("confirmed checker binding changed: %+v (%v)", binding, err)
	}
	snapshot.Attempts[1].Launches[0].Agent = "owner"
	if got := taskAgentKey(snapshot, current); got == "architect" || got == "" {
		t.Errorf("new checker on owner-authored delivery uses %q, want an independent worker", got)
	}
}
