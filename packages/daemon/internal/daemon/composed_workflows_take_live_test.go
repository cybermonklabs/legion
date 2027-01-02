//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func composedCheckMarkdown(issue, id, work string, needs ...string) string {
	ref := composedOutsideRef(issue, work)
	required := strings.Join(append([]string{ref}, needs...), " ")
	return fmt.Sprintf(":::plan_task{#%s role=\"tester\" merges=\"false\" needs=%q attests=%q}\nCheck %s.\n:::\n\n", id, required, ref, work)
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
