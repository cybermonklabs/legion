package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type boundaryTeam struct {
	name, issue, run, architect string
}

type boundaryOutside struct {
	s      *boundariesRun
	client *http.Client
}

type boundaryState struct {
	revision                              int64
	project, parent, status               string
	siblings, children                    []string
	plan, planAttempt, planTeam, released string
	planReady                             bool
	attempts                              []string
}

func (a boundaryState) same(b boundaryState) bool {
	return a.revision == b.revision && a.project == b.project && a.parent == b.parent && a.status == b.status &&
		slices.Equal(a.siblings, b.siblings) && slices.Equal(a.children, b.children) && a.plan == b.plan && a.planAttempt == b.planAttempt &&
		a.planTeam == b.planTeam && a.released == b.released && a.planReady == b.planReady && slices.Equal(a.attempts, b.attempts)
}

func (s *boundariesRun) takes(t *testing.T) {
	outside := s.outsideDaemon(t)
	teams := []boundaryTeam{
		outside.team(t, "the first outside team", "session-architect-first"),
		outside.team(t, "the second outside team", "session-architect-second"),
	}
	s.outsideChild = s.secondChild(t)
	child := s.outsideChild
	before := s.boundaryStateOf(t, child)
	if before.planAttempt != "" || !before.planReady || before.parent != s.root || before.project != s.project {
		t.Fatalf("%s is not unheld work under %s in %s before the takes: %+v", child, s.root, s.project, before)
	}
	revision := readTypedPlan(t, s.client, child).PlanTask.ReadinessRevision
	bodies := []map[string]any{teams[0].take(revision, "planner"), teams[1].take(revision, "planner")}
	codes, answers := outside.takeAtOnce(t, child, "@plan", bodies)
	won, grant, childRace := oneBoundaryTakeHolds(teams, codes, answers, child)
	root := s.rootRace(t, outside, teams)
	for _, failure := range []string{childRace, root.failure} {
		if failure != "" {
			t.Error(failure)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	holder, next := teams[won], teams[1-won]
	s.requireGrantKeepsWork(t, child, "@plan", before, holder, grant)

	closed := outside.want(t, holder.name+" closes its plan grant", http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/release/close",
		map[string]any{"team_run": holder.run, "attempt": grant.Attempt}, http.StatusOK)
	var release struct {
		ID string `json:"release_id"`
	}
	if err := json.Unmarshal(closed, &release); err != nil || release.ID == "" {
		t.Fatalf("%s closed its grant with no release: %s (%v)", holder.name, closed, err)
	}
	outside.want(t, holder.name+" opens the released plan", http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/release/open",
		map[string]any{"team_run": holder.run, "release_id": release.ID, "ended": []any{}}, http.StatusOK)
	replacedAt := readTypedPlan(t, s.client, child).PlanTask.ReadinessRevision
	var replacement struct {
		Attempt string `json:"attempt"`
		TeamRun string `json:"team_run"`
	}
	taken := outside.want(t, next.name+" takes the released plan", http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/take",
		next.take(replacedAt, "planner"), http.StatusOK)
	if err := json.Unmarshal(taken, &replacement); err != nil || replacement.Attempt == "" || replacement.Attempt == grant.Attempt || replacement.TeamRun != next.run {
		t.Fatalf("%s took the released plan as %s (%v), want a new attempt for its run %s", next.name, taken, err, next.run)
	}
	held := s.boundaryStateOf(t, child)
	if held.planAttempt != replacement.Attempt || held.planTeam != next.run || held.parent != s.root || held.project != s.project {
		t.Fatalf("%s does not hold %s's plan under %s after the replacement: %+v", next.name, child, s.root, held)
	}

	refused := func(what string, status int, answer []byte, wantStatus int, code, text string) {
		t.Helper()
		var problem struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(answer, &problem)
		if status != wantStatus || problem.Code != code || !strings.Contains(problem.Error, text) {
			t.Fatalf("the replaced holder %s: %s answered %d %s, want %d %s naming %q", holder.name, what, status, answerNote(answer), wantStatus, code, text)
		}
		if after := s.boundaryStateOf(t, child); !after.same(held) {
			t.Fatalf("the refused request of the replaced holder (%s) changed %s: %+v, was %+v", what, child, after, held)
		}
	}
	status, answer := outside.send(t, http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/take", bodies[won])
	refused("sends its winning take again", status, answer, http.StatusConflict, "RUN_REPORT_CONFLICT", "no longer current")
	status, answer = outside.send(t, http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/take", holder.take(readTypedPlan(t, s.client, child).PlanTask.ReadinessRevision, "planner"))
	refused("takes the plan again", status, answer, http.StatusConflict, "RUN_REPORT_CONFLICT", "held by team run "+next.run)
	plan := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	plan["plan_attempt"] = grant.Attempt
	status, answer = outside.send(t, http.MethodPut, "/api/v2/issues/"+child+"/plans/"+uuid.NewString(), plan)
	refused("selects a plan on its old grant", status, answer, http.StatusConflict, "RUN_REPORT_CONFLICT", "not current")
	delete(plan, "plan_attempt")
	status, answer = s.as(t, holder.architect, s.other, http.MethodPut, "/api/v2/issues/"+child+"/plans/"+uuid.NewString(), plan)
	refused("selects a plan as its architect", status, answer, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "current architect")
	status, answer = s.as(t, holder.architect, s.other, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": nil})
	refused("clears the parent as its architect", status, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "keeps its parent")
	status, answer = s.as(t, holder.architect, s.other, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": holder.issue})
	refused("moves the work under its own team as its architect", status, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "keeps its parent")

	closed = outside.want(t, next.name+" closes its plan grant", http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/release/close",
		map[string]any{"team_run": next.run, "attempt": replacement.Attempt}, http.StatusOK)
	release.ID = ""
	if err := json.Unmarshal(closed, &release); err != nil || release.ID == "" {
		t.Fatalf("%s closed its grant with no release: %s (%v)", next.name, closed, err)
	}
	outside.want(t, next.name+" opens the released plan", http.MethodPost, "/api/v2/issues/"+child+"/tasks/@plan/release/open",
		map[string]any{"team_run": next.run, "release_id": release.ID, "ended": []any{}}, http.StatusOK)
	after := s.boundaryStateOf(t, child)
	if after.planAttempt != "" || !after.planReady || after.project != before.project || after.parent != before.parent ||
		after.status != before.status || !slices.Equal(after.siblings, before.siblings) || after.plan != before.plan {
		t.Fatalf("%s is not unheld work with its links after both grants were released: %+v, was %+v", child, after, before)
	}
	s.finishRootRace(t, outside, teams, root)
}

func (s *boundariesRun) secondChild(t *testing.T) string {
	t.Helper()
	var created struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	status, answer := s.person(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": s.project, "title": "A second child made before any plan",
		"spec": "The second child's change, as its owner states it.\n", "parent": s.root})
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" || created.PrimaryArtifactID == "" {
		t.Fatalf("create a second child of %s: %d %s", s.root, status, answerNote(answer))
	}
	if status, answer := s.person(t, http.MethodPost, "/api/v1/artifacts/"+created.PrimaryArtifactID+"/reviews", map[string]string{"state": "approved"}); status != http.StatusCreated {
		t.Fatalf("approve the spec of %s: %d %s", created.Key, status, answerNote(answer))
	}
	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}); status != http.StatusOK {
		t.Fatalf("label %s for Legion: %d %s", created.Key, status, answerNote(answer))
	}
	return created.Key
}

func (s *boundariesRun) outsideDaemon(t *testing.T) boundaryOutside {
	t.Helper()
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	cfg := config.Config{Project: s.other, DispatchURL: s.r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon of %s: %v", s.other, err)
	}
	return boundaryOutside{s: s, client: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

func (o boundaryOutside) team(t *testing.T, name, architect string) boundaryTeam {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	status, answer := o.s.person(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": o.s.other, "title": "Work of " + name, "spec": "The team's own work.\n"})
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		t.Fatalf("create the issue of %s in %s: %d %s", name, o.s.other, status, answerNote(answer))
	}
	if status, answer := o.s.person(t, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}); status != http.StatusOK {
		t.Fatalf("start the issue of %s: %d %s", name, status, answerNote(answer))
	}
	o.want(t, "publish the architect of "+name, http.MethodPut, "/api/v2/issues/"+created.Key+"/role-holder-session-set",
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect}}}, http.StatusOK)
	return boundaryTeam{name: name, issue: created.Key, run: uuid.NewString(), architect: architect}
}

func (team boundaryTeam) take(revision int64, role string) map[string]any {
	return map[string]any{"team_run": team.run, "request_id": uuid.NewString(), "readiness_revision": revision, "team_issue": team.issue,
		"architect_session": team.architect, "capability": map[string]string{"repository": liveRepo, "role": role}}
}

func (o boundaryOutside) request(method, path string, body any) (int, []byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequest(method, o.s.r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := o.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

func (o boundaryOutside) send(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	status, answer, err := o.request(method, path, body)
	if err != nil {
		t.Fatalf("%s %s as the daemon of %s: %v", method, path, o.s.other, err)
	}
	return status, answer
}

func (o boundaryOutside) want(t *testing.T, what, method, path string, body any, want int) []byte {
	t.Helper()
	status, answer := o.send(t, method, path, body)
	if status != want {
		t.Fatalf("%s: %s %s = %d %s, want %d", what, method, path, status, answerNote(answer), want)
	}
	return answer
}

func (o boundaryOutside) takeAtOnce(t *testing.T, issue, task string, bodies []map[string]any) ([]int, [][]byte) {
	t.Helper()
	type answered struct {
		status int
		answer []byte
		err    error
	}
	start := make(chan struct{})
	results := make([]chan answered, len(bodies))
	for i, body := range bodies {
		results[i] = make(chan answered, 1)
		go func() {
			<-start
			status, answer, err := o.request(http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+task+"/take", body)
			results[i] <- answered{status, answer, err}
		}()
	}
	close(start)
	codes, answers := make([]int, len(bodies)), make([][]byte, len(bodies))
	for i, result := range results {
		select {
		case got := <-result:
			if got.err != nil {
				t.Fatalf("send take %d of %s: %v", i, issue, got.err)
			}
			codes[i], answers[i] = got.status, got.answer
		case <-time.After(30 * time.Second):
			t.Fatalf("take %d of %s got no answer", i, issue)
		}
	}
	return codes, answers
}

type boundaryGrant struct {
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

func oneBoundaryTakeHolds(teams []boundaryTeam, codes []int, answers [][]byte, issue string) (int, boundaryGrant, string) {
	winner := -1
	for i, code := range codes {
		if code == http.StatusOK {
			if winner >= 0 {
				return -1, boundaryGrant{}, fmt.Sprintf("both %s and %s took the task: %s and %s (the work of %s)", teams[winner].name, teams[i].name, answers[winner], answers[i], issue)
			}
			winner = i
		}
	}
	if winner < 0 {
		return -1, boundaryGrant{}, fmt.Sprintf("no racing take holds the task: the takes answered %v (the work of %s)", codes, issue)
	}
	var grant boundaryGrant
	if err := json.Unmarshal(answers[winner], &grant); err != nil || grant.Attempt == "" || grant.TeamRun != teams[winner].run {
		return -1, boundaryGrant{}, fmt.Sprintf("the take of %s answered %s (%v), want an attempt for its team run %s (the work of %s)", teams[winner].name, answers[winner], err, teams[winner].run, issue)
	}
	for i, code := range codes {
		if i != winner && (code != http.StatusConflict || !strings.Contains(string(answers[i]), "held by team run "+grant.TeamRun)) {
			return -1, boundaryGrant{}, fmt.Sprintf("the losing take of %s answered %d %s, want 409 naming the holder's team run %s (the work of %s)", teams[i].name, code, answerNote(answers[i]), grant.TeamRun, issue)
		}
	}
	return winner, grant, ""
}

func (s *boundariesRun) requireGrantKeepsWork(t *testing.T, key, task string, before boundaryState, holder boundaryTeam, grant boundaryGrant) {
	t.Helper()
	after := s.boundaryStateOf(t, key)
	custodyKept := after.plan == before.plan
	if task == "@plan" {
		custodyKept = custodyKept && after.planAttempt == grant.Attempt && after.planTeam == holder.run
	} else {
		custodyKept = custodyKept && after.planAttempt == before.planAttempt && after.planTeam == before.planTeam
	}
	if after.project != before.project || after.parent != before.parent || after.status != before.status ||
		!slices.Equal(after.siblings, before.siblings) || !slices.Equal(after.children, before.children) || !custodyKept ||
		len(after.attempts) != len(before.attempts)+1 {
		t.Fatalf("the grant of %s changed the work of %s it took: %+v, was %+v, grant %+v", holder.name, key, after, before, grant)
	}
	view := readTypedPlan(t, s.client, key)
	attempt, found := taskAttemptOf(view, grant.Attempt)
	if !found || view.Issue != key || view.Project != s.project || !attempt.Current || attempt.TaskKey != task ||
		attempt.TeamProject != s.other || attempt.TeamIssue != holder.issue || attempt.TeamRun != holder.run {
		t.Fatalf("%s's grant is not the original %s of %s held by %s of %s: %+v", holder.name, task, key, holder.issue, s.other, attempt)
	}
}

func (s *boundariesRun) boundaryStateOf(t *testing.T, key string) boundaryState {
	t.Helper()
	view := readTypedPlan(t, s.client, key)
	state := boundaryState{revision: view.Revision}
	if view.Plan != nil {
		state.plan = view.Plan.ID
	}
	if slot := view.PlanTask; slot != nil {
		state.planAttempt, state.planTeam, state.released, state.planReady = slot.Attempt, slot.TeamRun, slot.ReleaseID, slot.Ready
	}
	for _, attempt := range view.Attempts {
		state.attempts = append(state.attempts, attempt.ID)
	}
	slices.Sort(state.attempts)
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("read the links of %s: %v", key, err)
	}
	defer db.Close(t.Context())
	if err := db.QueryRow(t.Context(), `select project_key, coalesce(parent_key, ''), status from issues where key = $1`, key).
		Scan(&state.project, &state.parent, &state.status); err != nil {
		t.Fatalf("read the links of %s: %v", key, err)
	}
	children := func(parent string) []string {
		rows, err := db.Query(t.Context(), `select key from issues where parent_key = $1 order by key`, parent)
		if err != nil {
			t.Fatalf("read the children of %s: %v", parent, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the children of %s: %v", parent, err)
		}
		return keys
	}
	state.children = children(key)
	if state.parent != "" {
		state.siblings = children(state.parent)
	}
	return state
}

type boundaryRoot struct {
	failure       string
	release       func()
	artifact, key string
	start, before boundaryState
	bodies        []map[string]any
	won           int
	grant         boundaryGrant
}

const boundaryOutsideTask = "outside"

func (s *boundariesRun) rootRace(t *testing.T, outside boundaryOutside, teams []boundaryTeam) boundaryRoot {
	t.Helper()
	root := boundaryRoot{start: s.boundaryStateOf(t, s.root)}
	held := make(chan struct{})
	hold := func(ctx context.Context, issue string) {
		if issue != s.root {
			return
		}
		select {
		case <-held:
		case <-ctx.Done():
		}
	}
	var once sync.Once
	root.release = func() {
		once.Do(func() {
			s.holdTaskRead.Store(nil)
			close(held)
		})
	}
	s.holdTaskRead.Store(&hold)
	t.Cleanup(root.release)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	status, answer := s.person(t, http.MethodPost, "/api/v1/issues/"+s.root+"/artifacts", map[string]string{"name": "outside-check.md",
		"content": ":::plan_task{#" + boundaryOutsideTask + " role=\"tester\"}\nCheck the change from outside the project.\n:::\n"})
	if status != http.StatusCreated || json.Unmarshal(answer, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("upload the plan with one free task on %s: %d %s", s.root, status, answerNote(answer))
	}
	root.artifact = uploaded.Artifact.ID
	status, answer = s.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: s.architect.grant(), Issue: s.root, ArtifactID: root.artifact, Version: 1}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect of %s registers the plan with one free task: %d %s", s.root, status, answerNote(answer))
	}
	slot := boundaryRootSlot(t, readTypedPlan(t, s.client, s.root))
	if !slot.Ready || slot.Attempt != "" || slot.TeamRun != "" {
		t.Fatalf("the free task of %s is not unheld ready work while the daemon's reads of it wait: %+v", s.root, slot)
	}
	root.key, root.before = slot.Key, s.boundaryStateOf(t, s.root)
	root.bodies = []map[string]any{teams[0].take(slot.ReadinessRevision, "tester"), teams[1].take(slot.ReadinessRevision, "tester")}
	codes, answers := outside.takeAtOnce(t, s.root, url.PathEscape(root.key), root.bodies)
	root.won, root.grant, root.failure = oneBoundaryTakeHolds(teams, codes, answers, s.root)
	return root
}

func boundaryRootSlot(t *testing.T, view dispatch.WorkflowSnapshot) dispatch.WorkflowTaskSlot {
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == boundaryOutsideTask {
			return slot
		}
	}
	t.Fatalf("%s holds no task %s: %+v", view.Issue, boundaryOutsideTask, view.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

func (s *boundariesRun) finishRootRace(t *testing.T, outside boundaryOutside, teams []boundaryTeam, root boundaryRoot) {
	t.Helper()
	holder, next := teams[root.won], teams[1-root.won]
	task := "/api/v2/issues/" + s.root + "/tasks/" + url.PathEscape(root.key)
	s.requireGrantKeepsWork(t, s.root, root.key, root.before, holder, root.grant)
	if slot := boundaryRootSlot(t, readTypedPlan(t, s.client, s.root)); slot.Attempt != root.grant.Attempt || slot.TeamRun != holder.run {
		t.Fatalf("the free task of %s is not held by the grant of %s: %+v, grant %+v", s.root, holder.name, slot, root.grant)
	}
	releaseTask := func(team boundaryTeam, attempt string) {
		t.Helper()
		closed := outside.want(t, team.name+" closes its grant of the free task", http.MethodPost, task+"/release/close",
			map[string]any{"team_run": team.run, "attempt": attempt}, http.StatusOK)
		var release struct {
			ID string `json:"release_id"`
		}
		if err := json.Unmarshal(closed, &release); err != nil || release.ID == "" {
			t.Fatalf("%s closed its grant of the free task with no release: %s (%v)", team.name, closed, err)
		}
		outside.want(t, team.name+" opens the released free task", http.MethodPost, task+"/release/open",
			map[string]any{"team_run": team.run, "release_id": release.ID, "ended": []any{}}, http.StatusOK)
	}
	releaseTask(holder, root.grant.Attempt)
	var replacement boundaryGrant
	taken := outside.want(t, next.name+" takes the released free task", http.MethodPost, task+"/take",
		next.take(boundaryRootSlot(t, readTypedPlan(t, s.client, s.root)).ReadinessRevision, "tester"), http.StatusOK)
	if err := json.Unmarshal(taken, &replacement); err != nil || replacement.Attempt == "" || replacement.Attempt == root.grant.Attempt || replacement.TeamRun != next.run {
		t.Fatalf("%s took the released free task as %s (%v), want a new attempt for its run %s", next.name, taken, err, next.run)
	}
	held := s.boundaryStateOf(t, s.root)
	refused := func(what string, status int, answer []byte, text string) {
		t.Helper()
		if status != http.StatusConflict || !strings.Contains(string(answer), "RUN_REPORT_CONFLICT") || !strings.Contains(string(answer), text) {
			t.Fatalf("the replaced holder %s of the free task: %s answered %d %s, want 409 RUN_REPORT_CONFLICT naming %q", holder.name, what, status, answerNote(answer), text)
		}
		if after := s.boundaryStateOf(t, s.root); !after.same(held) {
			t.Fatalf("the refused request of the replaced holder (%s) changed %s: %+v, was %+v", what, s.root, after, held)
		}
	}
	status, answer := outside.send(t, http.MethodPost, task+"/take", root.bodies[root.won])
	refused("sends its winning take again", status, answer, "no longer current")
	status, answer = outside.send(t, http.MethodPost, task+"/take",
		holder.take(boundaryRootSlot(t, readTypedPlan(t, s.client, s.root)).ReadinessRevision, "tester"))
	refused("takes the free task again", status, answer, "held by team run "+next.run)
	releaseTask(next, replacement.Attempt)

	var text struct {
		Token string `json:"token"`
	}
	s.read(t, "/api/v1/artifacts/"+root.artifact+"/text?blocks=true", &text)
	withdrawn := "The check from outside the project is withdrawn."
	status, answer = s.person(t, http.MethodPost, "/api/v1/issues/"+s.root+"/artifacts", map[string]any{"name": "outside-check.md",
		"content": withdrawn + "\n", "precondition": map[string]string{"document": text.Token}})
	if status != http.StatusCreated {
		t.Fatalf("upload the plan version without the free task on %s: %d %s", s.root, status, answerNote(answer))
	}
	status, answer = s.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: s.architect.grant(), Issue: s.root, ArtifactID: root.artifact, Version: 2,
		Cancellations: []report.PlanTaskCancellation{{Task: boundaryOutsideTask, Reason: withdrawn}}}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect of %s takes the free task back out: %d %s", s.root, status, answerNote(answer))
	}
	if slot := boundaryRootSlot(t, readTypedPlan(t, s.client, s.root)); !slot.Cancelled || slot.Attempt != "" || slot.TeamRun != "" {
		t.Fatalf("the free task of %s is not cancelled and unheld after the architect took it out: %+v", s.root, slot)
	}
	root.release()
	after := s.boundaryStateOf(t, s.root)
	kept := slices.DeleteFunc(slices.Clone(after.attempts), func(id string) bool { return id == root.grant.Attempt || id == replacement.Attempt })
	if after.project != root.start.project || after.parent != root.start.parent || after.status != root.start.status ||
		!slices.Equal(after.children, root.start.children) || after.planAttempt != root.start.planAttempt || after.planTeam != root.start.planTeam ||
		after.released != root.start.released || len(after.attempts) != len(root.start.attempts)+2 || !slices.Equal(kept, root.start.attempts) {
		t.Fatalf("%s changed beyond the attempts of its free task: %+v, was %+v", s.root, after, root.start)
	}
}
