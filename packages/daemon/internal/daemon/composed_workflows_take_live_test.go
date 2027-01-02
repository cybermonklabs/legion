//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedPlanTask = "@plan"
const composedSourceRepo = "example-org/source"

type composedTeam struct {
	rig              *personHandoverRig
	issue            string
	run              string
	attempt          string
	architectSession string
}

type composedGrant struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

func (f *composedOutside) team(r *personHandoverRig, title string) composedTeam {
	f.t.Helper()
	issue := f.issue(r, title, "backlog", "")
	f.admitWithApprovedSpec(r, issue)
	return f.planTeam(r, issue.Key)
}

func (f *composedOutside) admitWithApprovedSpec(r *personHandoverRig, issue scratchIssue) {
	f.t.Helper()
	review := r.approve(issue.PrimaryArtifactID)
	composedCapture(f.t, f.name+"-approved-spec-"+issue.Key+".json", review)
	r.addLabel(issue.Key, asPerson, "legion")
	r.admit(issue.Key)
	r.ready(issue.Key)
	if issue.Parent != nil {
		return
	}
	if err := registerGateFact(f.t.Context(), r.apply, r.baseURL, r.scratch.token, issue.Key, record.DesignStepSpec, issue.PrimaryArtifactID, review.Version); err != nil {
		f.t.Fatalf("register the original approved spec on the root %s: %v", issue.Key, err)
	}
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the registered root design gate for "+issue.Key+" to open", r.d.stateMeets(func(s api.State) bool {
		gate := s.Issues[issue.Key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil && *gate.ApprovedVersion == review.Version
	}))
}

func (f *composedOutside) admitPlannedChild(r *personHandoverRig, issue scratchIssue) {
	f.t.Helper()
	if current := f.workflow("planned-child-"+issue.Key, issue.Key); issue.Parent == nil || current.Plan == nil {
		f.t.Fatalf("the fixture needs an existing child with its original plan selected: %+v", current)
	}
	review := r.approve(issue.PrimaryArtifactID)
	composedCapture(f.t, f.name+"-approved-spec-"+issue.Key+".json", review)
	r.addLabel(issue.Key, asPerson, "legion")
	setDispatchStatus(f.t, r.baseURL, issue.Key, "todo")
	settled(f.t, r.d, "admit "+issue.Key+" into a slot", func(state api.State) bool {
		return slices.Contains(state.Admission.Active, issue.Key)
	})
	awaitDispatchStatus(f.t, r.baseURL, issue.Key, "in_progress")
}

func (f *composedOutside) planTeam(r *personHandoverRig, issue string) composedTeam {
	f.t.Helper()
	view := f.workflow("team-"+issue, issue)
	if view.PlanTask == nil {
		f.t.Fatalf("UNKNOWN: %s exposes no plan custody", issue)
	}
	local := openOutboxStore(f.t, r.pool)
	run, err := local.EnsureAdmittedTaskTeamRun(f.t.Context(), r.cfg.Project, issue)
	if err != nil || run == "" {
		f.t.Fatalf("UNKNOWN: the admitted architect of %s has no real team run: %v", issue, err)
	}
	team := composedTeam{rig: r, issue: issue, run: run, attempt: view.PlanTask.Attempt, architectSession: r.architects[issue].session}
	if team.architectSession == "" {
		f.t.Fatalf("UNKNOWN: no current architect session was observed for the plan team of %s", issue)
	}
	if team.attempt == "" {
		saved, err := local.ReserveTaskTake(f.t.Context(), issue, composedPlanTask, view.PlanTask.ReadinessRevision)
		if err != nil {
			f.t.Fatal(err)
		}
		grant := f.submitTake("take-plan-"+issue, team, issue, composedPlanTask, map[string]any{
			"team_run": saved.TeamRun, "request_id": saved.RequestID, "readiness_revision": saved.ReadinessRevision,
		}, http.StatusOK)
		if err := local.RecordTaskTake(f.t.Context(), saved, grant.Attempt); err != nil {
			f.t.Fatal(err)
		}
		team.attempt = grant.Attempt
	} else if view.PlanTask.TeamRun != run {
		f.t.Fatalf("Dispatch holds %s's plan under team %s, but its admitted daemon has %s", issue, view.PlanTask.TeamRun, run)
	}
	return team
}

func (f *composedOutside) takeFor(label string, team composedTeam, issue, task, repository, role string, revision int64, want int) composedGrant {
	f.t.Helper()
	return f.submitTake(label, team, issue, task, team.takeOf(issue, repository, role, revision), want)
}

func (team composedTeam) takeOf(issue, repository, role string, revision int64) map[string]any {
	body := map[string]any{"team_run": team.run, "request_id": uuid.NewString(), "readiness_revision": revision}
	if team.issue != issue {
		body["team_issue"] = team.issue
		body["architect_session"] = team.architectSession
		body["capability"] = map[string]string{"repository": repository, "role": role}
	}
	return body
}

func composedTakePath(issue, task string) string {
	return "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(task) + "/take"
}

func (f *composedOutside) submitTake(label string, team composedTeam, issue, task string, body map[string]any, want int) composedGrant {
	f.t.Helper()
	answer := f.callWith(f.clients[team.rig], label, http.MethodPost, composedTakePath(issue, task), body, want)
	if want != http.StatusOK {
		return composedGrant{}
	}
	return f.grantOf(task, team, answer)
}

func (f *composedOutside) grantOf(task string, team composedTeam, answer []byte) composedGrant {
	f.t.Helper()
	var held composedGrant
	if err := json.Unmarshal(answer, &held); err != nil || held.Attempt == "" || held.Task == "" || held.TeamRun != team.run {
		f.t.Fatalf("Dispatch did not grant the current task %s for %s: %s (%v)", task, team.run, answer, err)
	}
	return held
}

func (f *composedOutside) takeUnheld(label string, team composedTeam, issue string, seen composedOutsideSlot, repository, role string) composedGrant {
	f.t.Helper()
	take := team.takeOf(issue, repository, role, seen.ReadinessRevision)
	answer := f.callWith(f.clients[team.rig], label, http.MethodPost, composedTakePath(issue, seen.Key), take, http.StatusOK, http.StatusConflict)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil {
		f.t.Fatalf("Dispatch's answer to the take of %s: %s (%v)", seen.Key, answer, err)
	}
	if refusal.Code == "" {
		return f.grantOf(seen.Key, team, answer)
	}
	now := f.workflow(label+"-read-again", issue).slot(f.t, seen.ID)
	if why := seen.movedSince(now); refusal.Code != "RUN_REPORT_CONFLICT" || why != "" {
		f.t.Fatalf("Dispatch refused the take of %s with %s, and no newer readiness explains it: %s", seen.Key, refusal.Code, why)
	}
	f.t.Logf("the readiness of %s moved from %d to %d between the read and the take", seen.Key, seen.ReadinessRevision, now.ReadinessRevision)
	return f.takeFor(label+"-again", team, issue, now.Key, repository, role, now.ReadinessRevision, http.StatusOK)
}

func (f *composedOutside) selectAs(label string, actor composedTeam, issue, planID string, body map[string]any, want int) []byte {
	f.t.Helper()
	actor.planWriteFields(body)
	return f.callWith(f.clients[actor.rig], label, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, body, want)
}

func (team composedTeam) planWriteFields(body map[string]any) {
	body["actor"] = map[string]string{"kind": "session", "id": dispatch.DaemonSession(team.rig.cfg.Project)}
	if team.attempt != "" {
		body["plan_attempt"] = team.attempt
		if team.architectSession != "" {
			body["architect_session"] = team.architectSession
		}
	}
}

func (f *composedOutside) releasePlan(label string, owner composedTeam, issue string) {
	f.t.Helper()
	path := "/api/v2/issues/" + issue + "/tasks/@plan/release/"
	answer := f.callWith(f.clients[owner.rig], label+"-close", http.MethodPost, path+"close",
		map[string]string{"team_run": owner.run, "attempt": owner.attempt}, http.StatusOK)
	var closed struct {
		ID       string `json:"release_id"`
		Launches []struct {
			Attempt string `json:"attempt"`
			Number  int64  `json:"number"`
		} `json:"launches"`
	}
	if err := json.Unmarshal(answer, &closed); err != nil || closed.ID == "" || closed.Launches == nil {
		f.t.Fatalf("UNKNOWN: no complete release boundary for %s (%v)", issue, err)
	}
	if len(closed.Launches) != 0 {
		f.t.Fatalf("UNKNOWN: release %s names live launches without process-end proof: %+v", closed.ID, closed.Launches)
	}
	f.callWith(f.clients[owner.rig], label+"-open", http.MethodPost, path+"open", map[string]any{
		"team_run": owner.run, "release_id": closed.ID, "ended": []any{},
	}, http.StatusOK)
}

func (f *composedOutside) noWorker(r *personHandoverRig, issue, why string) {
	f.t.Helper()
	rt := f.workerRuntimes[r]
	if rt == nil {
		f.t.Fatalf("UNKNOWN: %s runtime was never observed", r.cfg.Project)
	}
	for _, launch := range rt.launchesFor(issue) {
		if launch.spec.Role != claim.RoleArchitect {
			f.t.Fatalf("%s: observed launch %s for %s", why, launch.spec.Claim, issue)
		}
	}
}

func (f *composedOutside) sourceUnchanged(before scratchIssue) {
	f.t.Helper()
	current := f.home.issue(before.Key)
	if current.Status != before.Status || !sameComposedParent(current.Parent, before.Parent) {
		f.t.Fatalf("the take changed the original issue's status or parent: before %+v, after %+v", before, current)
	}
}

func sameComposedParent(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (f *composedOutside) assertStart(w composedWorker, issue string, slot composedOutsideSlot) {
	f.t.Helper()
	if w.start.Issue != issue || w.start.Task != slot.Key && w.start.Task != slot.ID || w.start.Attempt != slot.Attempt {
		f.t.Fatalf("the worker received %+v, want original task %s/%s attempt %s", w.start, issue, slot.Key, slot.Attempt)
	}
}

func (f *composedOutside) completed(label, issue string, worker composedWorker, receipt report.Receipt) {
	f.t.Helper()
	view := f.workflow(label, issue)
	for _, candidate := range view.Attempts {
		var attempt struct {
			ID     string          `json:"id"`
			Report *report.Receipt `json:"report"`
		}
		if err := json.Unmarshal(candidate, &attempt); err != nil {
			f.t.Fatal(err)
		}
		if attempt.ID == worker.start.Attempt && attempt.Report != nil && attempt.Report.ID == receipt.ID &&
			attempt.Report.ForLaunch(issue, worker.start.Attempt, worker.start.Launch, worker.start.Session) && attempt.Report.Commit == receipt.Commit {
			return
		}
	}
	f.t.Fatalf("Dispatch lost the worker's report %s under %s/%s", receipt.ID, issue, worker.start.Attempt)
}

func (f *composedOutside) assertStandingVerdict(label, issue string, receipt report.Receipt) {
	f.t.Helper()
	for _, data := range f.workflow(label, issue).Attempts {
		var attempt struct {
			ID         string          `json:"id"`
			PassStands bool            `json:"pass_stands"`
			Report     *report.Receipt `json:"report"`
		}
		if err := json.Unmarshal(data, &attempt); err != nil {
			f.t.Fatal(err)
		}
		if attempt.ID == receipt.Run && attempt.PassStands && attempt.Report != nil && attempt.Report.ID == receipt.ID {
			return
		}
	}
	f.t.Fatalf("%s did not observe the original standing verdict %s on attempt %s", label, receipt.ID, receipt.Run)
}

func (f *composedOutside) finish(starts []composedWorkerStart, receipts []report.Receipt) {
	f.t.Helper()
	if len(starts) == 0 || len(receipts) == 0 {
		f.t.Fatal("UNKNOWN: the case did not observe both work starts and authored reports")
	}
	seen := map[[3]string]bool{}
	for _, start := range starts {
		key := [3]string{start.Issue, start.Attempt, fmt.Sprint(start.Launch)}
		if start.PID <= 0 || start.Session == "" || start.Attempt == "" || seen[key] {
			f.t.Fatalf("invalid or repeated process receipt: %+v", start)
		}
		seen[key] = true
	}
	for _, receipt := range receipts {
		matched := false
		for _, start := range starts {
			matched = matched || receipt.ForLaunch(start.Issue, start.Attempt, start.Launch, start.Session)
		}
		if !matched {
			f.t.Fatalf("no process received the reported launch %s/%s/%d", receipt.Issue, receipt.Run, receipt.Launch)
		}
	}
	composedCapture(f.t, f.name+"-complete.json", map[string]any{
		"case": f.name, "complete": true, "starts": starts, "reports": receipts,
	})
}

func (f *composedOutside) architectMessages() map[string]map[string]int {
	f.t.Helper()
	f.notices.mu.Lock()
	defer f.notices.mu.Unlock()
	sent := map[string]map[string]int{}
	for _, message := range f.notices.accepted {
		role, ok := strings.CutPrefix(message.Topic, notify.RoleTopicPrefix)
		if !ok || !strings.HasSuffix(role, "-"+string(claim.RoleArchitect)) {
			continue
		}
		var notice struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil || notice.Kind == "" {
			notice.Kind = "role message"
		}
		if sent[role] == nil {
			sent[role] = map[string]int{}
		}
		sent[role][notice.Kind]++
	}
	return sent
}

func (f *composedOutside) publishPlan(label string, team composedTeam, issue, markdown string) string {
	f.t.Helper()
	client, session := f.architectClient(team)
	answer := f.callWith(client, label, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "plan.md", "content": markdown, "actor": map[string]string{"kind": "session", "id": session},
	}, http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		f.t.Fatalf("holder's document publication wrote no artifact: %s (%v)", answer, err)
	}
	return uploaded.Artifact.ID
}

func (f *composedOutside) architectClient(team composedTeam) (*http.Client, string) {
	f.t.Helper()
	architect, ok := team.rig.architects[team.issue]
	if !ok || architect.session == "" {
		f.t.Fatalf("UNKNOWN: no current architect session observed for team %s", team.issue)
	}
	if client := f.architectClients[architect.session]; client != nil {
		return client, architect.session
	}
	role := f.registerRole(team.rig, architect.session, architect.launch.Generation)
	transport, err := composedRoleTransport(f.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		f.t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	f.architectClients[architect.session] = client
	return client, architect.session
}

func composedPlanMarkdown(ids ...string) string {
	var text strings.Builder
	for _, id := range ids {
		text.WriteString(":::plan_task{#" + id + "}\nPerform " + id + ".\n:::\n\n")
	}
	return text.String()
}

func composedCheckMarkdown(issue, id, work string, needs ...string) string {
	ref := composedOutsideRef(issue, work)
	required := strings.Join(append([]string{ref}, needs...), " ")
	return fmt.Sprintf(":::plan_task{#%s role=\"tester\" merges=\"false\" needs=%q attests=%q}\nCheck %s.\n:::\n\n", id, required, ref, work)
}

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedOutsideScopedWakeReachesWorkerReceipt(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "outside-scoped-wake")
	f.home.boot()
	f.other.boot()
	team := f.team(f.other, "Executing team with no dependency on the source")
	roster := "/api/v2/projects/" + team.rig.cfg.Project + "/outside-task-grants"
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the executing daemon's initial grant census", func() bool {
		return slices.ContainsFunc(f.proxy.landedSince(0), func(request proxyRecord) bool {
			return request.Method == http.MethodGet && request.Route == roster && request.Status == http.StatusOK
		})
	})
	source := f.issue(f.home, "Original task acquired without a daemon take caller", "backlog", "")
	f.home.approve(source.PrimaryArtifactID)
	f.ownerPlan("source-plan", source.Key, f.document(source.Key, "work"), 1, composedOutsideTask("work"))
	slot := f.workflow("source-ready", source.Key).slot(t, "work")
	if !slot.Ready || slot.Attempt != "" {
		t.Fatalf("the source task must be ready and unheld: %+v", slot)
	}
	// Contact Dispatch directly. There is no executing-daemon reservation or take response to wake the source.
	grant := f.takeFor("committed-grant", team, source.Key, slot.Key, composedSourceRepo, "implementer", slot.ReadinessRevision, http.StatusOK)
	worker := f.worker(f.other, source.Key, claim.RoleImplementer)
	f.assertStart(worker, source.Key, f.workflow("source-start", source.Key).slot(t, "work"))
	if executingIssue, ok := worker.start.Claim.Issue(); !ok || executingIssue != team.issue || worker.start.Attempt != grant.Attempt {
		t.Fatalf("the process received the wrong execution identity: grant %+v, process %+v", grant, worker.start)
	}
	head := f.gitHome.Commit(t, "outside-scoped-wake", map[string]string{"work.txt": "outside result\n"}, "Complete the original task")
	receipt := f.report(worker, report.Facts{Summary: "Completed the original task", Commit: head, Body: `{}`})
	f.completed("original-receipt", source.Key, worker, receipt)
	f.sourceUnchanged(source)
	f.finish([]composedWorkerStart{worker.start}, []report.Receipt{receipt})
}

func composedUnplannedTakeover(t *testing.T) {
	f := newComposedOutside(t, "unplanned-takeover")
	f.sourceApp(f.home, f.other)
	f.home.boot()
	f.other.boot()
	incoming := f.team(f.other, "Team taking the original plan")
	live := f.team(f.home, "Live source architect")
	liveView := f.workflow("live-holder", live.issue)
	f.takeFor("live-manager", incoming, live.issue, composedPlanTask, composedSourceRepo, "planner", liveView.PlanTask.ReadinessRevision, http.StatusConflict)
	if got := f.workflow("live-holder-after", live.issue).PlanTask; got == nil || got.Attempt != live.attempt {
		t.Fatal("live-manager ownership changed the source plan holder")
	}
	f.home.d.stop()
	f.takeFor("silent-holder", incoming, live.issue, composedPlanTask, composedSourceRepo, "planner", liveView.PlanTask.ReadinessRevision, http.StatusConflict)
	f.releasePlan("released-source", live, live.issue)
	if slot := f.workflow("released", live.issue).PlanTask; slot == nil || slot.Attempt != "" {
		t.Fatal("released unplanned issue still has a current holder")
	}
	f.home.restart()
	contender := f.team(f.home, "Second daemon contending for the original plan")
	source := f.issue(f.home, "Original unplanned source", "backlog", "")
	f.home.approve(source.PrimaryArtifactID)
	view := f.workflow("unplanned-source", source.Key)
	if view.Plan != nil || view.PlanTask == nil || !view.PlanTask.Ready || view.PlanTask.Attempt != "" {
		t.Fatalf("unplanned source did not expose one open plan task: %+v", view)
	}
	winner, won := f.racePlanTakes(source, view.PlanTask.ReadinessRevision, incoming, contender)
	current := f.workflow("granted-source", source.Key)
	if current.PlanTask == nil || current.PlanTask.Attempt != won.Attempt || current.Plan != nil {
		t.Fatalf("take installed work before its plan was selected: %+v", current)
	}
	f.noWorker(f.home, source.Key, "started an independent default pipeline before its owner selected a plan")
	f.noWorker(f.other, source.Key, "started an independent default pipeline before its owner selected a plan")
	markdown := ":::plan_task{#original role=\"implementer\" merges=\"false\"}\nPerform the original work.\n:::\n\n" +
		composedCheckMarkdown(source.Key, "original-check", "original")
	artifact := f.publishPlan("holder-publishes", winner, source.Key, markdown)
	refusedPlanID := uuid.NewString()
	plan := func() map[string]any {
		return composedPlanBody("owner", artifact, 1, composedOutsideTask("original"), composedCheckingTask("original-check", "original"))
	}
	nonholder := contender
	if winner.issue == contender.issue {
		nonholder = incoming
	}
	nonholder.attempt = won.Attempt
	f.selectAs("nonholder-selection", nonholder, source.Key, refusedPlanID, plan(), http.StatusForbidden)
	if f.workflow("publication-alone", source.Key).Plan != nil {
		t.Fatal("a nonholder selected the published plan")
	}
	winner.attempt = won.Attempt
	f.requireDaemonPlanSelection("holder-selection", winner, source.Key, artifact)
	chosen := f.workflow("selected-original", source.Key)
	if chosen.Plan == nil || chosen.Plan.ID == "" || chosen.Plan.Version != 1 {
		t.Fatalf("the architect's selection did not record the original plan: %+v", chosen.Plan)
	}
	grant := f.requireDaemonTaskTake("holder-takes-original-work", winner, source.Key, chosen.slot(t, "original"))
	w := f.worker(winner.rig, source.Key, claim.RoleImplementer)
	f.assertStart(w, source.Key, f.workflow("original-worker-started", source.Key).slot(t, "original"))
	if w.start.Attempt != grant.Attempt {
		t.Fatalf("the worker received attempt %s, want the architect's grant %s", w.start.Attempt, grant.Attempt)
	}
	if physicalIssue, ok := w.start.Claim.Issue(); !ok || physicalIssue != winner.issue {
		t.Fatalf("the worker for %s ran under claim %s, want the executing team %s", source.Key, w.start.Claim, winner.issue)
	}
	head := f.gitHome.Commit(t, "original-work", map[string]string{"result.txt": "original work\n"}, "Produce original work")
	r := f.report(w, report.Facts{Summary: "Finished original work after selection", Commit: head, Body: `{}`})
	f.completed("durable-result", source.Key, w, r)
	f.noWorker(nonholder.rig, source.Key, "the losing daemon started the original implementation")
	winner.rig.restart()
	f.requireDaemonPlanSelection("holder-selection-replay", winner, source.Key, artifact)
	f.completed("result-after-restart-and-replay", source.Key, w, r)
	if observed := f.workflow("one-original-attempt", source.Key); observed.slot(t, "original").Attempt != w.start.Attempt ||
		observed.Plan == nil || observed.Plan.ID != chosen.Plan.ID || observed.PlanTask == nil || observed.PlanTask.Attempt != won.Attempt {
		t.Fatal("restart and replay changed the original plan grant or worker attempt")
	}
	f.sourceUnchanged(source)
	f.finish([]composedWorkerStart{w.start}, []report.Receipt{r})
}

func composedHandover(t *testing.T) {
	if !t.Run("management-fence", composedHandoverManagementFence) {
		return
	}
	var starts []composedWorkerStart
	var receipts []report.Receipt
	for _, row := range []struct {
		name     string
		separate bool
	}{{"original-team", false}, {"separate-team", true}} {
		if !t.Run(row.name, func(t *testing.T) {
			observed, reported := composedHandoverRow(t, row.name, row.separate)
			starts = append(starts, observed...)
			receipts = append(receipts, reported...)
		}) {
			continue
		}
	}
	if !t.Failed() {
		(&composedOutside{t: t, name: "handover"}).finish(starts, receipts)
	}
}

func composedHandoverManagementFence(t *testing.T) {
	f := newComposedOutside(t, "handover-management")
	f.home.boot()
	f.other.boot()
	former := f.team(f.home, "Architect who plans the original work")
	incoming := f.team(f.other, "Architect taking over the original plan")
	markdown := composedPlanMarkdown("work") + composedCheckMarkdown(former.issue, "work-check", "work")
	doc := f.publishPlan("original-plan-published", former, former.issue, markdown)
	initial := uuid.NewString()
	body := func() map[string]any {
		return composedPlanBody("owner", doc, 1, composedOutsideTask("work"), composedCheckingTask("work-check", "work"))
	}
	f.selectAs("original-plan-selected", former, former.issue, initial, body(), http.StatusOK)
	f.releasePlan("original-manager-release", former, former.issue)
	released := f.workflow("released-plan", former.issue)
	if released.PlanTask == nil || released.PlanTask.Attempt != "" {
		t.Fatalf("original management grant did not release: %+v", released.PlanTask)
	}
	grant := f.takeFor("new-manager-take", incoming, former.issue, composedPlanTask, composedSourceRepo, "planner",
		released.PlanTask.ReadinessRevision, http.StatusOK)
	incoming.attempt = grant.Attempt
	proposed := uuid.NewString()
	replacement := func() map[string]any {
		plan := body()
		plan["generation"] = 2
		return plan
	}
	f.selectAs("management-fence", former, former.issue, proposed, replacement(), http.StatusConflict)
	after := f.workflow("original-selection-after-stale-write", former.issue)
	if after.Plan == nil || after.Plan.ID != initial || after.PlanTask == nil || after.PlanTask.Attempt != grant.Attempt {
		t.Fatalf("the former architect changed the selection or the current plan grant: %+v", after)
	}
	f.selectAs("current-architect-selection", incoming, former.issue, proposed, replacement(), http.StatusOK)
	current := f.workflow("current-selection", former.issue)
	if current.Plan == nil || current.Plan.ID != proposed || current.PlanTask == nil || current.PlanTask.Attempt != grant.Attempt {
		t.Fatalf("the new architect's successful write did not select the replacement: %+v", current)
	}
}

func composedHandoverRow(t *testing.T, row string, separate bool) ([]composedWorkerStart, []report.Receipt) {
	f := newComposedOutside(t, "handover-"+row)
	if !separate {
		f.launchFailure = &composedLaunchFailure{}
	}
	f.home.boot()
	f.other.boot()
	previous := f.team(f.home, "Original planned workflow")
	incoming := f.team(f.other, "Team taking the plan and unheld work")
	workingTeam := previous
	if separate {
		workingTeam = f.team(f.other, "Already authorized worker from a different team")
	}
	source := f.home.issue(previous.issue)
	markdown := composedPlanMarkdown("prior-check", "working") + composedCheckMarkdown(source.Key, "unheld", "working")
	tasks := []map[string]any{composedTaskAs("prior-check", "reviewer"), composedOutsideTask("working", "prior-check"), composedCheckingTask("unheld", "working")}
	if !separate {
		markdown += composedPlanMarkdown("failed-launch")
		tasks = append(tasks, composedTaskAs("failed-launch", "reviewer"))
	}
	artifact := f.publishPlan("initial-work-published", previous, source.Key, markdown)
	planID := uuid.NewString()
	body := func() map[string]any {
		return composedPlanBody("owner", artifact, 1, tasks...)
	}
	f.selectAs("initial-plan", previous, source.Key, planID, body(), http.StatusOK)
	checked := f.worker(f.home, source.Key, claim.RoleReviewer)
	f.assertStart(checked, source.Key, f.workflow("prior-check-start", source.Key).slot(t, "prior-check"))
	var failed composedFailedLaunch
	if !separate {
		failed = f.failedLaunchBeforeHandover(source.Key)
	}
	question := "Can we remove the original compatibility seam?"
	status, questionBody := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks",
		map[string]any{"question": question}, asPerson)
	if status != http.StatusCreated {
		t.Fatalf("create the original pending question: HTTP %d %s", status, questionBody)
	}
	var originalAsk dispatch.WorkflowAsk
	if err := json.Unmarshal(questionBody, &originalAsk); err != nil || originalAsk.ID == "" || originalAsk.State != "open" {
		t.Fatalf("the question writer did not return an open question on %s: %s (%v)", source.Key, questionBody, err)
	}
	if separate {
		f.home.d.stop()
	}
	branch := "retained-work"
	base := f.gitHome.Commit(t, branch, map[string]string{"prior.txt": "standing work\n"}, "Retain the earlier work")
	verdict := f.submitWorkerReport(checked, composedWorkerReportInput{
		Facts:              report.Facts{Summary: "Original standing verdict", Commit: base, Verdict: "pass", Body: `{}`},
		ExpectClosedStream: separate,
	})
	f.completed("prior-verdict", source.Key, checked, verdict)
	f.assertStandingVerdict("prior-verdict-stands", source.Key, verdict)
	if separate {
		heldWork := f.workflow("unheld-original-work", source.Key).slot(t, "working")
		f.takeFor("separate-worker-grant", workingTeam, source.Key, heldWork.Key, composedSourceRepo, "implementer", heldWork.ReadinessRevision, http.StatusOK)
	}
	worker := f.worker(workingTeam.rig, source.Key, claim.RoleImplementer)
	before := f.workflow("before-custody-change", source.Key)
	f.assertStart(worker, source.Key, before.slot(t, "working"))
	f.takeFor("before-release", incoming, source.Key, composedPlanTask, composedSourceRepo, "planner", before.PlanTask.ReadinessRevision, http.StatusConflict)
	if !separate {
		f.home.restart()
	}
	f.releasePlan("original-owner-release", previous, source.Key)
	available := f.workflow("released-plan", source.Key)
	grant := f.takeFor("incoming-plan-grant", incoming, source.Key, composedPlanTask, composedSourceRepo, "planner", available.PlanTask.ReadinessRevision, http.StatusOK)
	if separate {
		f.home.restart()
	}
	after := f.workflow("after-custody-change", source.Key)
	if after.Plan == nil || after.Plan.ID != before.Plan.ID || after.Plan.Version != before.Plan.Version ||
		after.PlanTask == nil || after.PlanTask.Attempt != grant.Attempt {
		t.Fatal("handover changed the selected plan or new holder")
	}
	retained := after.slot(t, "working").Attempt
	if composedProductionControl("replace-retained-attempt") {
		retained = uuid.NewString()
	}
	if retained != before.slot(t, "working").Attempt || retained != worker.start.Attempt {
		t.Fatal("replace-retained-attempt: handover changed the original attempt")
	}
	if !separate && !slices.ContainsFunc(after.Attempts, func(raw json.RawMessage) bool {
		var attempt dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("decode the retained workflow attempt: %v", err)
		}
		return attempt.ID == grant.Attempt && attempt.Previous == before.PlanTask.Attempt
	}) {
		t.Fatal("the outside planning grant does not name the original native grant as its predecessor")
	}
	if !separate && f.failedLaunch(after, "failed-launch") != failed {
		t.Fatalf("handover lost the original failed launch %+v", failed)
	}
	f.selectAs("management-fence", previous, source.Key, uuid.NewString(), body(), http.StatusConflict)
	f.completed("prior-verdict-after-handover", source.Key, checked, verdict)
	f.assertStandingVerdict("prior-verdict-still-stands", source.Key, verdict)
	if original := f.gitHome.Head(t, branch); original != base {
		t.Fatalf("handover moved the retained branch from %s to %s", base, original)
	}
	ticks, _, err := startTicks(worker.start.PID)
	if err != nil || ticks != worker.start.StartTicks {
		t.Fatalf("handover replaced or stopped the held worker: observed ticks %d (%v), want %d", ticks, err, worker.start.StartTicks)
	}
	events := scratchEventsOf(t, f.board.base, source.Key)
	var pending []scratchEvent
	for _, event := range events {
		if event.Type == "ask.opened" && strings.Contains(string(event.Payload), question) {
			pending = append(pending, event)
		}
	}
	if len(pending) != 1 {
		t.Fatalf("handover changed the pending question, found %d original records", len(pending))
	}
	composedCapture(t, f.name+"-original-question.json", pending)
	currentQuestions := f.workflow("current-questions-after-handover", source.Key).Asks
	if !slices.ContainsFunc(currentQuestions, func(ask dispatch.WorkflowAsk) bool {
		return ask.ID == originalAsk.ID && ask.State == "open" && ask.Answer == nil && ask.Resolution == nil
	}) {
		t.Fatalf("the exact original question must remain open on %s after handover: %+v", source.Key, currentQuestions)
	}
	head := f.gitHome.Commit(t, "retained-work", map[string]string{"work.txt": "retained\n"}, "Retain existing work")
	if separate {
		stopped := premergeComposedBacklogMove(f.home, source.Key)
		composedCapture(t, f.name+"-source-status-write.json", stopped)
		write := f.home.newestEvent(source.Key, "issue.updated", func(event scratchEvent) bool {
			return event.Seq == stopped.LastSeq
		})
		composedCapture(t, f.name+"-source-stop-event.json", write)
		f.home.applied(write)
		composedCapture(t, f.name+"-source-stop-mirror.json", map[string]any{
			"observed_status": f.home.mirrored(source.Key, stopped.LastSeq), "required_sequence": stopped.LastSeq,
		})
		settled(t, f.home.d, "the source daemon to release the stopped issue's slot", func(state api.State) bool {
			return !slices.Contains(state.Admission.Active, source.Key)
		})
		view := f.workflow("source-stopped-foreign-grant", source.Key)
		f.assertStart(worker, source.Key, view.slot(t, "working"))
		if ticks, _, err := startTicks(worker.start.PID); err != nil || ticks != worker.start.StartTicks {
			t.Fatalf("the source stop replaced or stopped the foreign worker: ticks %d (%v)", ticks, err)
		}
		composedCapture(t, f.name+"-source-stop.json", stopped)
	}
	input := composedWorkerReportInput{
		Facts:              report.Facts{Summary: "Original worker completes after handover", Commit: head, Body: `{}`},
		Replay:             separate,
		ExpectClosedStream: !separate,
	}
	if !separate {
		other := f.registerRole(f.home, "composed-handover-unbound-"+uuid.NewString(), 1)
		input.OtherSession, input.OtherSubject, input.OtherKeyDir = other.session, other.subject, other.keyDir
	}
	beforeReport := f.workflow("remaining-work-before-report", source.Key).slot(t, "unheld")
	r := f.submitWorkerReport(worker, input)
	f.completed("retained-report", source.Key, worker, r)
	current := f.home.issue(source.Key)
	if current.Status == "done" || !sameComposedParent(current.Parent, source.Parent) {
		t.Fatal("handover closed or reparented the original issue")
	}
	unheld := f.workflow("remaining-work", source.Key).slot(t, "unheld")
	if unheld.Attempt == "" {
		f.takeFor("remaining-task-before-report", incoming, source.Key, unheld.Key, composedSourceRepo, "tester", beforeReport.ReadinessRevision, http.StatusConflict)
		f.takeUnheld("remaining-task-grant", incoming, source.Key, unheld, composedSourceRepo, "tester")
	}
	next := f.worker(f.other, source.Key, claim.RoleTester)
	f.assertStart(next, source.Key, f.workflow("remaining-work-started", source.Key).slot(t, "unheld"))
	return []composedWorkerStart{checked.start, worker.start, next.start}, []report.Receipt{verdict, r}
}

func composedSubset(t *testing.T) {
	f := newComposedOutside(t, "subset")
	app := f.sourceApp()
	f.home.boot()
	f.other.boot()
	incoming := f.team(f.other, "Authorized outside contributor")
	parent := f.other.issue(incoming.issue)
	f.holdSpecIn(f.other, parent)
	pending := f.issue(f.home, "Child whose changed scope still needs approval", "backlog", incoming.issue)
	f.holdSpec(pending)
	f.selectPlan("pending-child-plan", pending.Key, uuid.NewString(), composedPlanBody("default", "", 0, composedOutsideTask("work")))
	pendingTask := f.workflow("pending-child", pending.Key).slot(t, "work")
	f.takeFor("parent-approval", incoming, pending.Key, pendingTask.Key, composedSourceRepo, "implementer", pendingTask.ReadinessRevision, http.StatusConflict)
	if after := f.workflow("after-parent-approval-refusal", pending.Key).slot(t, "work"); after.Attempt != "" {
		t.Fatalf("parent-approval: the declined take installed a grant: %+v", after)
	}
	f.noWorker(f.other, pending.Key, "subset launched before original source approval")
	f.sourceUnchanged(pending)
	sourceParent := f.issue(f.home, "Parent of the original source", "backlog", "")
	source := f.issue(f.home, "Original backlog source with work left open", "backlog", sourceParent.Key)
	parentPlan := f.bindSubsetChild(sourceParent, source)
	f.holdSpec(source)
	artifact, planID := f.selectSubsetPlan(source, "", true)
	view := f.readSubsetChild("source-approval-pending", sourceParent.Key, source.Key, parentPlan)
	task := view.slot(t, composedSubsetTask)
	f.takeFor("source-approval", incoming, source.Key, task.Key, composedSourceRepo, "implementer", task.ReadinessRevision, http.StatusConflict)
	f.noWorker(f.other, source.Key, "subset launched before original source approval")
	f.home.approve(source.PrimaryArtifactID)
	task = f.workflow("approved-source", source.Key).slot(t, composedSubsetTask)
	f.requireSubsetRepositoryRefusal(source.Key, task, incoming)
	if got := f.workflow("denied-access", source.Key).slot(t, composedSubsetTask); got.Attempt != "" {
		t.Fatal("access-bypass: a caller without source repository access took work")
	}
	f.requireRuntimeTakeRefusal("missing-runtime-model", incoming, source.Key, f.workflow("source-tools", source.Key).slot(t, "missing-tool"),
		http.StatusConflict, "TASK_TAKE_REFUSED")
	for _, check := range []struct {
		name     string
		upstream int
		status   int
		code     string
	}{
		{"source-app-denied", http.StatusForbidden, http.StatusConflict, "TASK_TAKE_REFUSED"},
		{"source-app-hidden", http.StatusNotFound, http.StatusConflict, "TASK_TAKE_REFUSED"},
		{"source-app-unavailable", http.StatusServiceUnavailable, http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE"},
	} {
		observed := app.refusals.Load()
		app.repositoryStatus.Store(int32(check.upstream))
		f.requireRuntimeTakeRefusal(check.name, incoming, source.Key, task, check.status, check.code)
		if app.refusals.Load() <= observed {
			t.Fatalf("UNKNOWN: %s did not exercise the implementing App's repository read", check.name)
		}
	}
	f.noWorker(f.other, source.Key, "the daemon started work without the required role or App")
	app.repositoryStatus.Store(0)
	consumer := f.team(f.other, "Unrelated issue consuming the original result")
	oldPlanner := f.workflow("consumer-default-plan", consumer.issue).slot(t, "planner")
	if oldPlanner.Attempt == "" {
		t.Fatal("the default planner has no attempt before the plan replacement")
	}
	built := f.streams[f.other]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	oldLaunch := testwait.Until(t, "the old default planner's exact launch before replacement", func() (store.SavedTaskLaunch, bool) {
		launch, found, err := launchStore.LatestTaskLaunch(t.Context(), consumer.issue, oldPlanner.Key, oldPlanner.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		return launch, found && launch.ProcessGeneration != 0 && launch.ProcessLocator != nil && launch.EndedAt == nil
	})
	need := " needs=" + fmt.Sprintf("%q", composedOutsideRef(source.Key, composedSubsetTask))
	if composedProductionControl("ignore-cross-project-wait") {
		need = ""
	}
	consumerMarkdown := ":::plan_task{#independent role=\"tester\" merges=\"false\"}\nCheck independently.\n:::\n\n" +
		":::plan_task{#dependent role=\"joiner\" merges=\"false\"" + need + "}\nContinue after the original result.\n:::\n\n" +
		composedCheckMarkdown(consumer.issue, "dependent-check", "dependent")
	consumerDoc := f.publishPlan("consumer-published", consumer, consumer.issue, consumerMarkdown)
	f.requireDaemonPlanSelection("consumer-selected", consumer, consumer.issue, consumerDoc)
	independent := f.worker(f.other, consumer.issue, claim.RoleTester)
	beforeResult := f.workflow("consumer-before-result", consumer.issue)
	f.assertStart(independent, consumer.issue, beforeResult.slot(t, "independent"))
	ended, err := launchStore.ReadTaskLaunch(t.Context(), oldLaunch.TaskLaunch, oldLaunch.TeamRun)
	if err != nil || ended.EndedAt == nil || ended.BindingID != oldLaunch.BindingID ||
		ended.ProcessLocator == nil || ended.ProcessLocator.Incarnation != oldLaunch.ProcessLocator.Incarnation ||
		ended.ProcessGeneration != oldLaunch.ProcessGeneration {
		t.Fatalf("the independent tester received work before the exact old planner launch ended: %+v (%v)", ended, err)
	}
	if composedProductionControl("ignore-cross-project-wait") {
		early := f.workerFor(f.other, consumer.issue, claim.RoleImplementer, "dependent")
		beforeResult = f.workflow("consumer-started-without-need", consumer.issue)
		f.assertStart(early, consumer.issue, beforeResult.slot(t, "dependent"))
	}
	if waiting := beforeResult.slot(t, "dependent"); waiting.Ready || waiting.Attempt != "" {
		t.Fatal("ignore-cross-project-wait: the consumer started before the original result")
	}
	_, w := f.startSubset(incoming, source.Key, task)
	f.selectAs("contributor-plan-write", incoming, source.Key, uuid.NewString(), map[string]any{
		"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
		"tasks": []map[string]any{composedOutsideTask("contribution")},
	}, http.StatusForbidden)
	if before := f.workflow("original-plan-standing", source.Key); before.Plan == nil || before.Plan.ID != planID {
		t.Fatal("subset scope: contributor changed the original selected plan")
	}
	if home := f.home.d.state(); slices.Contains(home.Admission.Active, source.Key) {
		t.Fatal("subset admitted the source issue")
	}
	for _, launch := range f.workerRuntimes[f.home].launchesFor(source.Key) {
		t.Fatalf("subset started a source agent on the backlogged issue: %s", launch.spec.Claim)
	}
	head := f.gitHome.Commit(t, "contributed-work", map[string]string{"work.txt": "subset\n"}, "Original subset work")
	unassigned := f.registerRole(f.other, "composed-unassigned-"+uuid.NewString(), 1)
	r := f.report(w, report.Facts{Summary: fmt.Sprintf("Contribution to %s", source.Key), Commit: head, Body: `{}`}, unassigned)
	f.completed("subset-report", source.Key, w, r)
	child := f.readSubsetChild("source-reported", sourceParent.Key, source.Key, parentPlan)
	directChild := f.workflow("source-direct-view", source.Key)
	if child.Plan == nil || child.Plan.ID != planID || directChild.Plan == nil || directChild.Plan.ID != planID ||
		child.Plan.Version != directChild.Plan.Version || !slices.Equal(child.Plan.Tasks, directChild.Plan.Tasks) {
		t.Fatal("parent and child views did not preserve the selected source plan")
	}
	if child.slot(t, composedSubsetTask).Attempt != directChild.slot(t, composedSubsetTask).Attempt {
		t.Fatal("parent and child views showed different attempts")
	}
	for _, seen := range []composedOutsideWorkflow{child, directChild} {
		attempt := composedReviewAttemptAt(t, seen, w.start.Attempt)
		if attempt.Report == nil || attempt.Report.ID != r.ID || attempt.Report.Commit != head ||
			!attempt.Report.ForLaunch(source.Key, w.start.Attempt, w.start.Launch, w.start.Session) {
			t.Fatal("a workflow view changed the original child report or launch")
		}
	}
	dependent := f.worker(f.other, consumer.issue, claim.RoleImplementer)
	afterResult := f.workflow("consumer-after-result", consumer.issue)
	f.assertStart(dependent, consumer.issue, afterResult.slot(t, "dependent"))
	f.assertDependencyInput(afterResult, dependent.start.Attempt, source.Key, w.start.Attempt, composedSourceRepo, head)
	if afterResult.slot(t, "independent").Attempt != independent.start.Attempt {
		t.Fatal("the ready foreign result changed the independent attempt")
	}
	f.sourceUnchanged(source)
	type sourceLaunch struct {
		Project     string      `json:"project"`
		SourceIssue string      `json:"source_issue"`
		TeamIssue   string      `json:"team_issue"`
		Method      string      `json:"method"`
		Claim       claim.Token `json:"claim"`
		Generation  uint64      `json:"generation"`
		Repository  string      `json:"repository"`
	}
	launches := []sourceLaunch{}
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		for _, launch := range f.workerRuntimes[rig].launchesFor(source.Key) {
			if launch.spec.Role == claim.RoleImplementer {
				launches = append(launches, sourceLaunch{
					Project: rig.cfg.Project, SourceIssue: launch.sourceIssue, TeamIssue: launch.spec.Issue,
					Method: launch.method, Claim: launch.spec.Claim, Generation: launch.spec.Generation, Repository: launch.spec.Repository.String(),
				})
			}
		}
	}
	composedCapture(t, "subset-original-implementation-launches.json", launches)
	if len(launches) != 1 || launches[0].Project != f.other.cfg.Project || launches[0].Claim != w.start.Claim ||
		launches[0].SourceIssue != source.Key || launches[0].TeamIssue != incoming.issue ||
		launches[0].Generation != w.start.Generation || launches[0].Repository != composedSourceRepo {
		t.Fatalf("the original task requires one source-repository launch by the executing team, observed %+v", launches)
	}
	f.finish([]composedWorkerStart{w.start, independent.start, dependent.start}, []report.Receipt{r})
}

func (f *composedOutside) refuseDependency(label string, team composedTeam, issue, document string, want string, tasks ...map[string]any) {
	f.t.Helper()
	before := f.workflow(label+"-before", issue)
	if before.Plan == nil {
		f.t.Fatalf("UNKNOWN: no selected plan to protect from %s", label)
	}
	body := composedPlanBody("owner", document, 1, tasks...)
	body["generation"] = 2
	answer := f.selectAs(label, team, issue, uuid.NewString(), body, http.StatusBadRequest)
	if !strings.Contains(string(answer), want) {
		f.t.Fatalf("%s refused for the wrong reason, want %q: %s", label, want, answer)
	}
	if after := f.workflow(label+"-after", issue); after.Plan == nil || after.Plan.ID != before.Plan.ID || after.Plan.Version != before.Plan.Version {
		f.t.Fatalf("%s refusal changed the current selected plan", label)
	}
}
