package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	planstep "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const firstApprovalCheckClaim = "The implementation passes on its reported revision."

func TestTheProducerMergerWaitsForFirstApprovalAndStartsOnce(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "producer-report", origin: "producer"}.prove(t)
}

func TestTheOpeningPullMergerWaitsForFirstApprovalAndStartsOnce(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "opening-pull", origin: "opening"}.prove(t)
}

func TestTheSelectedPullMergerWaitsForFirstApprovalAndStartsOnce(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "selected-pull", origin: "selected"}.prove(t)
}

func TestTheProducerMergerStartsOnceWhenApprovalArrivesWhileItIsStopped(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "producer-restart", origin: "producer", restart: true}.prove(t)
}

func TestTheOpeningPullMergerStartsOnceWhenApprovalArrivesWhileItIsStopped(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "opening-restart", origin: "opening", restart: true}.prove(t)
}

func TestTheSelectedPullMergerStartsOnceWhenApprovalArrivesWhileItIsStopped(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "selected-restart", origin: "selected", restart: true}.prove(t)
}

func TestACopyWithoutCurrentCheckEvidenceWaitsThroughFirstApproval(t *testing.T) {
	t.Parallel()
	firstApprovalArm{name: "copy-without-manual-result", origin: "selected", manual: true}.prove(t)
}

type firstApprovalArm struct {
	name, origin    string
	restart, manual bool
}

type firstApprovalScenario struct {
	t            *testing.T
	arm          firstApprovalArm
	r            *tasksRig
	client       *dispatch.HTTPClient
	legacyHeld   atomic.Bool
	head         string
	number       int
	pullID       int64
	source       string
	checker      string
	plan         dispatch.WorkflowPlan
	merger       dispatch.WorkflowTaskSlot
	started      string
	unapproved   int64
	approvedSeq  int64
	verification string
}

func (arm firstApprovalArm) prove(t *testing.T) {
	s := &firstApprovalScenario{t: t, arm: arm}
	s.legacyHeld.Store(true)
	s.boot()
	s.bindOrigin()
	s.requireHeld("held-before-approval", 1)
	s.draft(2)
	s.requireHeld("held-by-draft-before-approval", 2)
	switch {
	case arm.manual:
		s.approve()
		s.requireHeldWithoutCurrentResult()
		recordAttestationCheck(s.r, s.head, "pass")
		s.awaitCheck("starts-once-with-current-result", func(check dispatch.WorkflowCheck) bool { return check.State == "yes" })
		s.requireOneStart("starts-once-with-current-result")
		s.draft(3)
	case arm.restart:
		s.r.d.stop()
		s.approve()
		s.draft(3)
		if n := s.mergerStarts(); n != 0 {
			t.Fatalf("starts-once-after-restart: %d merger starts while the daemon was stopped, want zero", n)
		}
		s.r.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
		s.r.restartAttestation()
		s.requireOneStart("starts-once-after-restart")
	default:
		s.approve()
		s.requireOneStart("starts-once-at-approval")
		s.draft(3)
	}
	s.requireKeptAfterLaterDraft()
}

func (s *firstApprovalScenario) boot() {
	t := s.t
	s.r, s.client = newObservedAttestationRig(t, func(r *tasksRig) {
		r.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
		if s.arm.origin == "producer" {
			r.cfg.Gates.Design = config.DesignGateOff.Steps()
		}
		if s.arm.origin == "opening" {
			r.cfg.Projects[r.cfg.Project] = config.Project{DefaultSteps: []planstep.Step{{Role: "acceptance", Key: "owner"}}}
		}
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
		r.tune = func(o *overrides) {
			issue, spec := r.key, r.specs[r.key]
			o.dropConsumedEvent = func(fact intake.Fact) bool {
				review, ok := fact.(intake.DispatchArtifact)
				return s.legacyHeld.Load() && ok && review.Key == issue && review.ArtifactID == spec &&
					review.Kind == intake.DispatchArtifactApproved
			}
			o.holdOutbox = func(row record.OutboxRow) bool {
				return s.legacyHeld.Load() && row.Issue == issue && row.Kind == record.OutboxKindGateSeed
			}
		}
		if s.arm.origin == "producer" {
			return
		}
		branch := "deps/" + s.arm.name
		base := r.repo.Head(t, "main")
		s.head = r.repo.Commit(t, branch, map[string]string{"change.txt": "existing work\n"}, "Existing work")
		if s.arm.origin == "opening" {
			_, s.number = openNativeMergerFixture(t, r, branch, s.head, base)
		} else {
			_, s.number = attestationPull(r, branch, s.head, base)
		}
		s.requireFirstApproval(r)
		var observed attestationPullObservation
		r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.number), nil, http.StatusOK, &observed)
		if observed.ID <= 0 || observed.Head.SHA != s.head {
			t.Fatalf("origin-bound: the provider's pull #%d = %+v, want an identified pull at %s", s.number, observed, s.head)
		}
		s.pullID = observed.ID
	}, nil)
}

func (s *firstApprovalScenario) requireFirstApproval(r *tasksRig) {
	s.t.Helper()
	r.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
		map[string]any{"gated_steps": []string{"spec"}}, http.StatusOK, nil)
	putOutboxGate(s.t, r.st.Pool(), r.records, record.DesignGate{
		Issue: r.key, Step: record.DesignStepSpec, ArtifactID: r.specs[r.key], LatestVersion: 1,
	})
}

func (s *firstApprovalScenario) bindOrigin() {
	t, r, client := s.t, s.r, s.client
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	testwait.Eventually(t, "origin-bound: Dispatch to hold the daemon's current architect", func() bool {
		return slices.ContainsFunc(scratchRoleHolders(t, r.dispatch.base, r.dispatch.token, r.key), func(h dispatch.RoleHolder) bool {
			return h.Role == "architect" && h.Session == architect.session
		})
	})
	if s.arm.manual {
		s.verification = r.document("verification.md", fmt.Sprintf(`:::check{#%s when="before_merge" surface="cli" run="check the implementation" negative_control="Break the implementation and require a failure."}
%s
:::
`, attestationCheck, firstApprovalCheckClaim))
		r.person(http.MethodPost, "/api/v1/artifacts/"+s.verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
		recordAttestationCheck(r, s.head, "pass")
		s.awaitCheck("origin-bound", func(check dispatch.WorkflowCheck) bool { return check.State == "yes" })
		s.changeCheck()
	}
	if s.arm.origin == "producer" {
		s.checker = "review"
		s.source, _, s.number, s.pullID, s.head = reportNativeProducer(t, r, client, s.requireFirstApproval)
	} else {
		s.checker = "acceptance"
		var selected dispatch.WorkflowSnapshot
		if s.arm.origin == "opening" {
			testwait.Eventually(t, "origin-bound: the daemon to select its own plan for the pull that opened the issue", func() bool {
				selected = readTypedPlan(t, client, r.key)
				return selected.Plan != nil
			})
			if tasks := selected.Plan.Tasks; len(tasks) != 1 || tasks[0].ID != s.checker || tasks[0].PullRequest != s.number {
				t.Fatalf("origin-bound: selected plan = %+v, want the owner's acceptance of the opening pull alone", selected.Plan)
			}
			if origin := selected.OpeningPullRequest; origin == nil || origin.Repository != liveRepo || origin.Number != s.number {
				t.Fatalf("origin-bound: the issue does not name the pull that opened it: %+v", origin)
			}
		} else {
			s.checker = "accept"
			takeRefusalPlanGrant(r, client)
			artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(
				":::plan_task{#accept role=\"acceptance\" agent=\"owner\" merges=\"true\" pull_request=%q}\nAccept the existing change.\n:::\n",
				fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, s.number)))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("origin-bound: the architect could not select the acceptance plan: HTTP %d %s", status, body)
			}
			selected = readTypedPlan(t, client, r.key)
			if plan := selected.Plan; plan == nil || plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != artifact ||
				plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 1 || plan.Tasks[0].Role != "acceptance" {
				t.Fatalf("origin-bound: selected plan = %+v, want version 1 of the acceptance plan", plan)
			}
		}
		s.source = typedPlanSlot(t, selected, s.checker).Key
		checker := takeAttestationTask(r, client, s.checker, "acceptance", s.head, s.number)
		if p := checker.placement; p.RepositoryID != attestationRepositoryID || p.PullID != s.pullID {
			t.Fatalf("origin-bound: the acceptance is not bound to the provider identity of pull #%d: %+v", s.number, p)
		}
		result := checker.submit(t, client, report.Facts{Summary: "Accepted the existing change.", Verdict: "pass", Commit: s.head})
		checker.worker.endTurn()
		if !result.ForLaunch(r.key, checker.start.Run, checker.start.Launch, checker.worker.session) {
			t.Fatalf("origin-bound: the acceptance did not report from its confirmed launch: %+v", result)
		}
	}
	var view dispatch.WorkflowSnapshot
	var reason string
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		view = readTypedPlan(t, client, r.key)
		reason = s.originReason(view)
		return reason == ""
	}) {
		t.Fatalf("origin-bound: %s", reason)
	}
	s.requireChecker(view)
	s.plan = *view.Plan
	row, err := client.IssueRow(t.Context(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	s.unapproved = row.LastSeq
	t.Logf("origin-bound: %s pull #%d at %s, merger slot %s attempt %q", s.arm.origin, s.number, s.head, s.merger.ID, s.merger.Attempt)
}

func (s *firstApprovalScenario) originReason(view dispatch.WorkflowSnapshot) string {
	if !view.Admission.Eligible || !view.Approval.Required || view.Approval.Approved {
		return fmt.Sprintf("the issue is not an eligible one whose first approval is required and absent: admission %+v, approval %+v", view.Admission, view.Approval)
	}
	if !slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Repository == liveRepo && pull.RepositoryID == attestationRepositoryID &&
			pull.Number == s.number && pull.PullID == s.pullID && pull.Head == s.head && pull.State == "open"
	}) {
		return fmt.Sprintf("Dispatch lists no open pull #%d with its provider identity at %s: %+v", s.number, s.head, view.PullRequests)
	}
	if view.Plan == nil || view.Plan.Generation != 1 {
		return fmt.Sprintf("the selected plan is not the first generation: %+v", view.Plan)
	}
	produces := slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.Role == "implementer" || task.Role == "joiner" || task.Type == "implementation" || task.Type == "joining"
	})
	if produces != (s.arm.origin == "producer") {
		return fmt.Sprintf("the selected plan holds the wrong source of merge work: %+v", view.Plan.Tasks)
	}
	merger, found := s.mergerSlot(view)
	if s.arm.manual {
		if found && (merger.LaunchReady || launchedSlot(view, merger)) {
			return fmt.Sprintf("the merger without a current check result is ready: %+v", merger)
		}
		s.merger = merger
		return ""
	}
	if !found {
		return fmt.Sprintf("no merger serves %s: %+v", s.source, view.Tasks)
	}
	s.merger = merger
	if merger.Attempt == "" || !merger.LaunchReady && !launchedSlot(view, merger) {
		return fmt.Sprintf("the merger is not taken and ready to launch: %+v", merger)
	}
	return ""
}

func (s *firstApprovalScenario) mergerSlot(view dispatch.WorkflowSnapshot) (dispatch.WorkflowTaskSlot, bool) {
	i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == s.source
	})
	if i < 0 {
		return dispatch.WorkflowTaskSlot{}, false
	}
	return view.Tasks[i], true
}

func (s *firstApprovalScenario) requireChecker(view dispatch.WorkflowSnapshot) {
	t, r := s.t, s.r
	t.Helper()
	slot := typedPlanSlot(t, view, s.checker)
	attempt := attestationAttempt(t, view, slot.Attempt)
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, attempt.ID)
	if err != nil || !found || saved.BindingID == "" || saved.Session == "" || len(attempt.Launches) == 0 {
		t.Fatalf("origin-bound: the checker %s has no saved launch: %+v, %t, %v", attempt.ID, saved, found, err)
	}
	s.requireDispatchBinding("origin-bound", attempt.ID, saved.Launch, saved.BindingID)
	launch := attempt.Launches[len(attempt.Launches)-1]
	place := launch.Placement
	if place == nil || place.Repository != liveRepo || place.RepositoryID != attestationRepositoryID ||
		place.PullRequest != s.number || place.PullID != s.pullID || place.Revision != s.head || launch.Session != saved.Session {
		t.Fatalf("origin-bound: the checker's launch %+v at %+v is not the assignment on pull #%d at %s", launch, place, s.number, s.head)
	}
	if !attempt.PassStands || attempt.Report == nil || attempt.Report.Facts.Verdict != "pass" ||
		attempt.Report.Commit != s.head || attempt.Report.Session != saved.Session {
		t.Fatalf("origin-bound: the checker's standing pass at %s is missing: %+v", s.head, attempt.Report)
	}
}

func (s *firstApprovalScenario) mergerStarts() int {
	n := 0
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == s.r.key && call.Spec.Role == claim.RoleMerger {
			n++
		}
	}
	return n
}

func (s *firstApprovalScenario) settle(step string) {
	t := s.t
	t.Helper()
	ctx := t.Context()
	js := workflowJetStream(t, s.r.cfg.NatsURLs[0])
	name := "legion-go-" + s.r.cfg.Project + "-dispatch"
	var position string
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			position = err.Error()
			return false
		}
		info, err := consumer.Info(ctx)
		if err != nil {
			position = err.Error()
			return false
		}
		position = fmt.Sprintf("%d waiting, %d unacknowledged, %d delivered", info.NumPending, info.NumAckPending, info.Delivered.Consumer)
		return info.NumPending == 0 && info.NumAckPending == 0 && info.Delivered.Consumer > 0
	}) {
		t.Fatalf("%s: the daemon's Dispatch consumer %s did not take every notification: %s", step, name, position)
	}
}

func (s *firstApprovalScenario) requireHeld(step string, version int) {
	t, r, client := s.t, s.r, s.client
	t.Helper()
	s.settle(step)
	view := readTypedPlan(t, client, r.key)
	if view.Approval.Approved || !slices.ContainsFunc(view.Approval.Cited, func(input dispatch.WorkflowApprovalInput) bool {
		return input.ArtifactID == r.specs[r.key] && input.Version == version && !input.Approved
	}) {
		t.Fatalf("%s: the approval basis = %+v, want version %d of the Spec unapproved", step, view.Approval, version)
	}
	if n := s.mergerStarts(); n != 0 {
		t.Fatalf("%s: %d merger starts before the first approval, want zero", step, n)
	}
	if s.arm.manual {
		if slot, found := s.mergerSlot(view); found && (slot.LaunchReady || launchedSlot(view, slot)) {
			t.Fatalf("%s: the merger without a current check result is ready: %+v", step, slot)
		}
		return
	}
	slot := typedPlanSlot(t, view, s.merger.ID)
	if view.FirstMergeApproval == nil {
		t.Fatalf("%s: Dispatch names no first merge approval for the ready merger", step)
	}
	if *view.FirstMergeApproval {
		t.Fatalf("%s: Dispatch answers first merge approval true for the held merger, want false", step)
	}
	if !slot.LaunchReady || slot.Attempt != s.merger.Attempt {
		t.Fatalf("%s: the held merger %+v is no longer the ready attempt %s", step, slot, s.merger.Attempt)
	}
	held := attestationAttempt(t, view, slot.Attempt)
	if len(held.Launches) != 0 {
		t.Fatalf("%s: the held merger already has a confirmed launch: %+v", step, held.Launches)
	}
	_, err := client.ConfirmTaskLaunch(t.Context(), r.key, held.ID, 1, report.Binding{
		TeamRun: held.TeamRun, BindingID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
		Repository: liveRepo, PullRequest: s.number, Revision: s.head,
	})
	if err == nil || !strings.Contains(err.Error(), "the merger waits for first design approval") {
		t.Fatalf("%s: Dispatch did not refuse the exact merger binding for first design approval: %v", step, err)
	}
}

func (s *firstApprovalScenario) draft(version int) {
	t, r := s.t, s.r
	t.Helper()
	var edit struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end",
			"markdown": fmt.Sprintf("Context %d; the decision and pull request are unchanged.", version)}}},
		http.StatusOK, &edit)
	if edit.Version == nil || edit.Version.Number != version {
		t.Fatalf("the draft did not write version %d of the Spec: %+v", version, edit.Version)
	}
}

func (s *firstApprovalScenario) approve() {
	t, r := s.t, s.r
	t.Helper()
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	if approved := r.approval(r.specs[r.key]); approved.state != "approved" || approved.version != 2 {
		t.Fatalf("Dispatch did not record the first approval of version 2: %+v", approved)
	}
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	if err := db.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'artifact.approved'
		and payload->>'artifact_id' = $2 and (payload->>'version')::int = 2`, r.key, r.specs[r.key]).Scan(&s.approvedSeq); err != nil {
		t.Fatalf("read the event of the first approval in Dispatch: %v", err)
	}
}

func (s *firstApprovalScenario) changeCheck() {
	t, r := s.t, s.r
	t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+s.verification+"/edits", map[string]any{"ops": []map[string]string{{
		"op": "replace", "find": firstApprovalCheckClaim, "with": firstApprovalCheckClaim + " Its pull request also keeps the reviewed commit.",
	}}}, http.StatusOK, &edited)
	if edited.Version == nil || edited.Version.Number != 2 {
		t.Fatalf("origin-bound: the check change did not write version 2: %+v", edited.Version)
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+s.verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	s.awaitCheck("origin-bound", func(check dispatch.WorkflowCheck) bool { return check.State != "yes" })
}

func (s *firstApprovalScenario) awaitCheck(step string, holds func(dispatch.WorkflowCheck) bool) dispatch.WorkflowCheck {
	t := s.t
	t.Helper()
	var seen []dispatch.WorkflowCheckSet
	var found dispatch.WorkflowCheck
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		seen = readTypedPlan(t, s.client, s.r.key).Checks
		for _, set := range seen {
			if set.Repository != liveRepo || set.Head != s.head || !set.Current || set.Serial == 0 {
				continue
			}
			for _, check := range set.Checks {
				if check.ID == attestationCheck && check.Cursor > 0 && holds(check) {
					found = check
					return true
				}
			}
		}
		return false
	}) {
		t.Fatalf("%s: the check at %s never reached the wanted state: %+v", step, s.head, seen)
	}
	return found
}

func (s *firstApprovalScenario) requireHeldWithoutCurrentResult() {
	t, r := s.t, s.r
	t.Helper()
	const step = "held-without-current-result"
	s.settle(step)
	view := readTypedPlan(t, s.client, r.key)
	if !view.Approval.Approved {
		t.Fatalf("%s: the basis is not approved after the first approval: %+v", step, view.Approval)
	}
	if slot, found := s.mergerSlot(view); found && (slot.LaunchReady || launchedSlot(view, slot)) {
		t.Fatalf("%s: the first approval made the merger ready without the changed check's current result: %+v", step, slot)
	}
	if n := s.mergerStarts(); n != 0 {
		t.Fatalf("%s: %d merger starts without the changed check's current result, want zero", step, n)
	}
	check := s.awaitCheck(step, func(check dispatch.WorkflowCheck) bool { return true })
	if check.State == "yes" {
		t.Fatalf("%s: the first approval counts as the changed check's result: %+v", step, check)
	}
}

func (s *firstApprovalScenario) requireOneStart(step string) {
	t, r := s.t, s.r
	t.Helper()
	var attempt dispatch.WorkflowAttempt
	var slot dispatch.WorkflowTaskSlot
	started := testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
		if s.mergerStarts() == 0 {
			return false
		}
		view := readTypedPlan(t, s.client, r.key)
		var found bool
		if slot, found = s.mergerSlot(view); !found || slot.Attempt == "" {
			return false
		}
		attempt = attestationAttempt(t, view, slot.Attempt)
		return len(attempt.Launches) > 0 && attempt.Launches[0].Placement != nil
	})
	if count := s.mergerStarts(); !started || count != 1 || len(attempt.Launches) != 1 {
		t.Fatalf("%s: merger starts=%d, confirmed launches=%d after the first approval; want one start of the merger at %s",
			step, count, len(attempt.Launches), s.head)
	}
	if !s.arm.manual && slot.Attempt != s.merger.Attempt {
		t.Fatalf("%s: the approval replaced the held merger attempt %s with %s", step, s.merger.Attempt, slot.Attempt)
	}
	place := attempt.Launches[0].Placement
	if place.Repository != liveRepo || place.RepositoryID != attestationRepositoryID ||
		place.PullRequest != s.number || place.PullID != s.pullID || place.Revision != s.head {
		t.Fatalf("%s: merger placement = %+v, want pull #%d at %s", step, place, s.number, s.head)
	}
	view := readTypedPlan(t, s.client, r.key)
	if view.Plan == nil || view.Plan.ID != s.plan.ID || view.Plan.Generation != s.plan.Generation {
		t.Fatalf("%s: the merger started under another plan registration: %+v, want %s generation %d", step, view.Plan, s.plan.ID, s.plan.Generation)
	}
	gates, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the held local approval", func(ctx context.Context, tx pgx.Tx) (map[record.DesignStep]record.DesignGate, error) {
		return r.records.GatesOf(ctx, tx, r.key)
	})
	local, exists := gates[record.DesignStepSpec]
	closed := local.ApprovedVersion == nil && !local.EverOpened
	caughtUp := s.arm.restart && local.ApprovedVersion != nil && *local.ApprovedVersion == 2 && local.ApprovedMark.Seq == s.approvedSeq
	if err != nil || !exists || !closed && !caughtUp {
		t.Fatalf("%s: the daemon's local gate opened other than from the first approval in Dispatch at seq %d, so the start need not come from Dispatch: %+v, %v",
			step, s.approvedSeq, local, err)
	}
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
	if err != nil || !found || saved.BindingID == "" || saved.Launch != attempt.Launches[0].Number {
		t.Fatalf("%s: the daemon saved no launch of the merger %s: %+v, %t, %v", step, slot.Attempt, saved, found, err)
	}
	s.requireDispatchBinding(step, slot.Attempt, saved.Launch, saved.BindingID)
	s.started = slot.Attempt
}

func (s *firstApprovalScenario) requireKeptAfterLaterDraft() {
	t, r := s.t, s.r
	t.Helper()
	const step = "kept-after-later-draft"
	s.settle(step)
	replayTaskIssueEventsAfter(t, r, s.client, s.unapproved)
	view := readTypedPlan(t, s.client, r.key)
	if view.Approval.Approved || !slices.ContainsFunc(view.Approval.Cited, func(input dispatch.WorkflowApprovalInput) bool {
		return input.ArtifactID == r.specs[r.key] && input.Version == 3 && !input.Approved
	}) {
		t.Fatalf("%s: the approval basis = %+v, want the later draft 3 unapproved", step, view.Approval)
	}
	if view.FirstMergeApproval != nil && !*view.FirstMergeApproval {
		t.Fatalf("%s: the later draft revoked the first merge approval", step)
	}
	slot, _ := s.mergerSlot(view)
	attempt := attestationAttempt(t, view, s.started)
	if n := s.mergerStarts(); n != 1 || slot.Attempt != s.started || !attempt.Current || len(attempt.Launches) != 1 ||
		attempt.Launches[0].Retired || attempt.Launches[0].EndedAt != nil || attempt.Launches[0].Placement == nil ||
		attempt.Launches[0].Placement.Revision != s.head {
		t.Fatalf("%s: the later draft changed the started merger %s: current %s, starts %d, launches %+v", step, s.started, slot.Attempt, n, attempt.Launches)
	}
	if !slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Repository == liveRepo && pull.Number == s.number && pull.PullID == s.pullID && pull.Head == s.head && pull.State == "open"
	}) {
		t.Fatalf("%s: the later draft removed pull #%d at %s: %+v", step, s.number, s.head, view.PullRequests)
	}
}

func launchedSlot(view dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) bool {
	if slot.Attempt == "" {
		return false
	}
	attempt, found := taskAttemptOf(view, slot.Attempt)
	return found && len(attempt.Launches) > 0
}

func (s *firstApprovalScenario) requireDispatchBinding(step, run string, launch uint64, binding string) {
	t := s.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("%s: read the Dispatch launch: %v", step, err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	var held string
	err = db.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
		where issue_key = $1 and run_id = $2::uuid and launch = $3`, s.r.key, run, launch).Scan(&held)
	if err != nil || held != binding {
		t.Fatalf("%s: Dispatch launch %s/%d holds binding %q, want the daemon's %s: %v", step, run, launch, held, binding, err)
	}
}
