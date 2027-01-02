package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	srjQuietText  = "Write q.txt, the quiet sibling's part of the change."
	srjEditedText = "Write q.txt and its manual page, the quiet sibling's edited part of the change."
	srjBound      = 30 * time.Second
)

var (
	srjFirstModel  = "srjfirst/srjfirst-model"
	srjEditedModel = "srjedited/srjedited-model"
)

func srjPlan(issue, text, model string) string {
	a := "dispatch://" + issue + "/artifact/plan-md#b-a"
	return fmt.Sprintf(":::plan_task{#q role=\"implementer\" model=%q merges=\"false\"}\n%s\n:::\n\n", model, text) +
		":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change.\n:::\n", a)
}

func srjRig(t *testing.T) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.cfg.Models = append(r.cfg.Models, srjFirstModel, srjEditedModel)
		srjSeedSecondRoot(r)
		recordOutboxWrites(t, r.st.Pool())
	})
	r.on(r.issues[0].key)
	return r, client
}

func srjSeedSecondRoot(r *tasksRig) {
	t := r.t
	t.Helper()
	first := r.issues[0]
	title := ownerStepsTitle(t, 1)
	var spec struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &spec)
	created := spec.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.specs[created.Key] = spec.PrimaryArtifactID
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title, number: first.number + 1})
	r.on(created.Key)
	r.seedAdmitted(created.Rank, created.LastSeq)
	r.on(first.key)
}

type srjAgent struct {
	name    string
	task    attestationTask
	locator runtime.Locator
}

func (a srjAgent) token() claim.Token { return a.task.worker.token }

func srjStored(t *testing.T, r *tasksRig, token claim.Token) supervise.Claim {
	t.Helper()
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		t.Fatalf("read the stored claim %s: found %t, %v", token, found, err)
	}
	return c
}

func srjLaunchesOfIssue(r *tasksRig, issue string, from int) []fake.Call {
	var launches []fake.Call
	for _, call := range r.rt.Calls()[from:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			launches = append(launches, call)
		}
	}
	return launches
}

func srjStays(t *testing.T, bound time.Duration, check func() string) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		if broken := check(); broken != "" {
			t.Fatal(broken)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func srjUntil(t *testing.T, bound time.Duration, check func() string) {
	t.Helper()
	var broken string
	if !testwait.Holds(bound, 50*time.Millisecond, func() bool {
		broken = check()
		return broken == ""
	}) {
		t.Fatal(broken)
	}
}

func srjOutboxMark(t *testing.T, r *tasksRig) int64 {
	t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox_written`).Scan(&id); err != nil {
		t.Fatalf("read the last recorded outbox row: %v", err)
	}
	return id
}

func srjWritten(t *testing.T, r *tasksRig, issue string, after int64, where string) []string {
	t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select kind || coalesce(':' || (payload->>'op'), '') from outbox_written
		where issue = $1 and id > $2 and (`+where+`) order by id`, issue, after)
	if err != nil {
		t.Fatalf("read the outbox rows written for %s: %v", issue, err)
	}
	defer rows.Close()
	var written []string
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			t.Fatal(err)
		}
		written = append(written, label)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return written
}

func srjQuietPast(t *testing.T, r *tasksRig, issue string) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`update pending_task_deliveries set queued_at = least(queued_at, now() - interval '52 hours'),
			delivered_at = case when delivered_at is null then null else now() - interval '51 hours' end,
			confirmed_at = case when confirmed_at is null then null else now() - interval '51 hours' end
			where claim_token in (select token from claims where issue = $1)`,
		`update claims set updated_at = now() - interval '50 hours', activity_at = now() - interval '50 hours',
			activity_background = false, activity_kinds = '', activity_next_reminder_at = null,
			last_turn_start = case when last_turn_start is null then null else now() - interval '51 hours' end
			where issue = $1`,
	} {
		if _, err := r.st.Pool().Exec(ctx, statement, issue); err != nil {
			t.Fatalf("leave the agents of %s quiet: %v", issue, err)
		}
	}
}

func srjIdleView(t *testing.T, r *tasksRig, issue string) pods.IdleView {
	t.Helper()
	var seen pods.IdleView
	if _, err := r.st.ReleaseIdleIssue(context.Background(), string(r.project), issue, time.Now(),
		func(view pods.IdleView) (store.IdleReleaseMark, error) {
			seen = view
			return store.IdleReleaseMark{}, nil
		}, nil); err != nil {
		t.Fatalf("read the idle view of %s: %v", issue, err)
	}
	return seen
}

type srjCountingBody struct {
	reader io.Reader
	read   atomic.Int64
}

func (b *srjCountingBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func srjRetiredTaskStop(t *testing.T, r *tasksRig, request api.TaskStopRequest) (int64, int, string) {
	t.Helper()
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	body := &srjCountingBody{reader: bytes.NewReader(encoded)}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.d.base+"/legion/v1/tasks/stop", body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Expect", "100-continue")
	transport := r.d.transport.Clone()
	transport.ExpectContinueTimeout = 10 * time.Second
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatalf("POST the former task stop: %v", err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return body.read.Load(), response.StatusCode, string(answer)
}

func srjDispatchStatus(r *tasksRig, issue string) string {
	r.t.Helper()
	var read scratchIssue
	r.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
	return read.Status
}

func srjAsks(r *tasksRig, issue string) []string {
	r.t.Helper()
	var asks []struct {
		ID string `json:"id"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, http.StatusOK, &asks)
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		ids = append(ids, ask.ID)
	}
	return ids
}

func srjNewSpecVersion(r *tasksRig, issue string) {
	r.t.Helper()
	spec := r.specs[issue]
	var text struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+spec+"/text", nil, http.StatusOK, &text)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "spec.md",
		"content": text.Markdown + "\nThe change also keeps its log.\n", "precondition": map[string]string{"document": text.Token}},
		http.StatusCreated, &uploaded)
	if uploaded.Artifact.ID != spec || uploaded.Version.Number < 2 {
		r.t.Fatalf("the person's new version of %s's primary spec %s saved as %+v", issue, spec, uploaded)
	}
}

func srjApprovalTaken(t *testing.T, r *tasksRig, issue string, after int64) {
	t.Helper()
	spec, eventID := r.specs[issue], ""
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch's artifact.approved event of "+issue, func() bool {
		var events []struct {
			ID      int64  `json:"id"`
			Type    string `json:"type"`
			Payload struct {
				ArtifactID string `json:"artifact_id"`
			} `json:"payload"`
		}
		r.person(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", issue, after), nil, http.StatusOK, &events)
		for _, event := range events {
			if event.Type == "artifact.approved" && event.Payload.ArtifactID == spec {
				eventID = fmt.Sprintf("dispatch-%d", event.ID)
				return true
			}
		}
		return false
	})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon's take of Dispatch event "+eventID, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)", eventID).Scan(&taken); err != nil {
			t.Fatalf("read whether the daemon took %s: %v", eventID, err)
		}
		return taken
	})
}

func srjRecord(t *testing.T, r *tasksRig, issue string) (record.Issue, []record.ParkedDecision) {
	t.Helper()
	var stored *record.Issue
	var kept []record.ParkedDecision
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stored, err = r.records.Issue(ctx, tx, issue); err != nil {
			return err
		}
		kept, err = r.records.ParkedDecisions(ctx, tx, issue)
		return err
	}); err != nil || stored == nil {
		t.Fatalf("read the record of %s: %+v, %v", issue, stored, err)
	}
	return *stored, kept
}

// Two tasks of a root run with live attempts: q, quiet past every retired idle timer, and a, whose
// work a later review attests. The idle pass ends neither; the former task-stop operation is refused
// unread; an edit of q's text and model leaves q's running attempt in place. a publishes its work
// and the review starts. A project pause leaves every live agent of the root running. During the
// pause a second root's start becomes eligible and a person moves the first root to Backlog: the
// launcher ends each original launch, and the tasks stay in the plan with no replacement. The
// resume starts the second root's work and none of the backlogged root's. After a restart on the
// same Dispatch and store, a person answers the root's open ask: nothing changes until the person's
// todo, whose architect is told the answer. q continues at its next attempt with the edited text and
// model, the review continues at its own task, and finished task a does not run again. Last, a
// person approves the primary spec of the second root, parked in Icebox.
func TestAStoppedRootKeepsItsLiveTasksUntilBacklogAndResumesOnlyOnThePersonsTodo(t *testing.T) {
	t.Parallel()
	r, client := srjRig(t)
	ctx := t.Context()
	root, second := r.issues[0].key, r.issues[1].key

	r.on(second)
	secondPlan := r.documentOf(second, "plan.md", ":::plan_task{#p role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n")
	if status, body := r.registerPlanOf(second, secondPlan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s, want 200", second, status, body)
	}
	r.on(root)
	artifact := r.document("plan.md", srjPlan(root, srjQuietText, srjFirstModel))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s, want 200", root, status, body)
	}
	approveTypedPlan(r)

	quiet := srjAgent{name: "the quiet task q", task: takeAttestationTask(r, client, "q", claim.RoleImplementer, "", 0)}
	quiet.task.worker.endTurn()
	quiet.task.worker.waitState(supervise.StateIdle)
	work := srjAgent{name: "task a", task: takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0)}
	work.task.worker.endTurn()
	work.task.worker.waitState(supervise.StateIdle)
	if model := lastLaunch(t, r.rt, quiet.token()).Model; model != srjFirstModel {
		t.Fatalf("premise: q's process runs model %q, want its plan's model %q", model, srjFirstModel)
	}
	view := readTypedPlan(t, client, root)
	qKey, aKey, reviewKey := typedPlanSlot(t, view, "q").Key, typedPlanSlot(t, view, "a").Key, typedPlanSlot(t, view, "review").Key
	agents := []*srjAgent{&quiet, &work}
	for _, a := range agents {
		c := r.d.claim(a.token())
		if c.Locator == nil || c.Session != a.task.saved.Session || a.task.saved.ProcessLocator == nil ||
			c.Locator.Incarnation != a.task.saved.ProcessLocator.Incarnation || a.task.start.Run == "" {
			t.Fatalf("premise: %s must run its saved process %+v on %q for attempt %s: claim %+v", a.name, a.task.saved.ProcessLocator, a.task.saved.Session, a.task.start.Run, c)
		}
		a.locator = *c.Locator
	}
	live := func(after string, a *srjAgent) string {
		c := srjStored(t, r, a.token())
		observed, err := r.rt.Probe(ctx, a.locator)
		if (c.State != supervise.StateIdle && c.State != supervise.StateReady) || c.Locator == nil ||
			c.Locator.Incarnation != a.locator.Incarnation || c.Session != a.task.saved.Session || err != nil || observed.Kind != runtime.Alive {
			return fmt.Sprintf("%s after %s is %s with process %+v on %q (probe %+v, %v); want it live between turns in process %s on %q",
				a.name, after, c.State, c.Locator, c.Session, observed, err, a.locator.Incarnation, a.task.saved.Session)
		}
		return ""
	}

	srjUntil(t, srjBound, func() string {
		srjQuietPast(t, r, root)
		seen := srjIdleView(t, r, root)
		if !seen.Found || seen.Waiting || seen.Paused {
			return fmt.Sprintf("premise: the idle view of %s = found %t, waiting %t, paused %t; want its quiet agents only", root, seen.Found, seen.Waiting, seen.Paused)
		}
		for _, c := range seen.Claims {
			if !c.Live() {
				continue
			}
			if (c.State != supervise.StateIdle && c.State != supervise.StateReady) || time.Since(c.ActivityAt) < 45*time.Minute ||
				c.ActivityAt.Before(c.LastTurnAt) || c.ActivityBackground {
				return fmt.Sprintf("premise: %s's agent %s is %s, reported at %s after its last turn at %s; want it idle and quiet past the retired timers",
					root, c.Token, c.State, c.ActivityAt, c.LastTurnAt)
			}
		}
		return ""
	})
	pass := &workflowRuntime{pool: r.st.Pool(), records: r.records, projectID: string(r.project), dispatchProject: r.cfg.Project,
		log: quietLogger(), idleStore: r.st, idleRuntime: &releaseRuntime{Runtime: r.pod.Runtime, sandboxName: "sandbox-" + strings.ToLower(root)}}
	mark := srjOutboxMark(t, r)
	for range 3 {
		pass.closeLeftPod(ctx, root)
	}
	if queued := srjWritten(t, r, root, mark, `kind = 'issue_suspend' or (kind = 'supervise' and payload->>'op' = 'end_session')`); len(queued) != 0 {
		t.Fatalf("idle passes over the quiet agents of %s, an issue in the workflow, queued %v; want nothing", root, queued)
	}
	for _, a := range agents {
		if broken := live("the idle passes", a); broken != "" {
			t.Fatal(broken)
		}
	}

	architect := r.worker(claim.RoleArchitect)
	qLaunch, _, _ := r.st.LatestTaskLaunch(ctx, root, qKey, quiet.task.start.Run)
	read, status, answer := srjRetiredTaskStop(t, r, api.TaskStopRequest{GrantID: architect.grant(), Issue: root, Task: "q"})
	if read != 0 {
		t.Fatalf("task stop read %d request bytes, want none", read)
	}
	if status != http.StatusGone || !strings.Contains(answer, "ROUTE_REMOVED") {
		t.Fatalf("the former task stop of %s's q = %d %s, want 410 ROUTE_REMOVED", root, status, answer)
	}
	unchanged := func(after string) string {
		slot := typedPlanSlot(t, readTypedPlan(t, client, root), "q")
		held, found, err := r.st.LatestTaskLaunch(ctx, root, qKey, quiet.task.start.Run)
		if slot.Attempt != quiet.task.start.Run || slot.Cancelled || slot.ClosedAt != nil || err != nil || !found ||
			held.Launch != qLaunch.Launch || held.BindingID != qLaunch.BindingID || held.EndedAt != nil {
			return fmt.Sprintf("q after %s = slot %+v, launch %+v (%v); want attempt %s running under launch %d",
				after, slot, held, err, quiet.task.start.Run, qLaunch.Launch)
		}
		return live(after, &quiet)
	}
	if broken := unchanged("the former task stop"); broken != "" {
		t.Fatal(broken)
	}

	from := len(r.rt.Calls())
	updateTypedPlan(r, artifact, 2, srjPlan(root, srjEditedText, srjEditedModel), http.StatusOK)
	srjUntil(t, srjBound, func() string {
		edited := readTypedPlan(t, client, root)
		if edited.Plan == nil || !slices.ContainsFunc(edited.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "q" && strings.Contains(task.Text, srjEditedText) && task.Model == srjEditedModel
		}) {
			return fmt.Sprintf("Dispatch holds %s's plan %+v, want q's edited text and model", root, edited.Plan)
		}
		return ""
	})
	srjStays(t, 3*time.Second, func() string {
		held, found, err := r.st.LatestTaskLaunch(ctx, root, qKey, quiet.task.start.Run)
		starts := len(launchesSince(r.rt, quiet.token(), from))
		if err != nil || !found || held.Launch != quiet.task.start.Launch || held.BindingID != quiet.task.start.BindingID ||
			held.EndedAt != nil || starts != 0 {
			return fmt.Sprintf("after the edit the latest launch is %+v (%v) after %d more starts, want launch %d under binding %s still open and no start",
				held, err, starts, quiet.task.start.Launch, quiet.task.start.BindingID)
		}
		return ""
	})
	if broken := unchanged("the edit"); broken != "" {
		t.Fatal(broken)
	}

	a := work.task.worker
	a.send(shimwire.AgentStart{})
	a.waitState(supervise.StateWorking)
	head := r.repo.Commit(t, claim.IssueBranch(root), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	work.task.submit(t, client, report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`})
	review := srjAgent{name: "the review", task: takeAttestationTask(r, client, "review", claim.RoleReviewer, head, 0)}
	if c := r.d.claim(review.token()); c.Locator == nil {
		t.Fatalf("premise: the review runs no process: %+v", c)
	} else {
		review.locator = *c.Locator
	}
	status, raw := r.agent(http.MethodPost, "/api/v1/issues/"+root+"/asks", map[string]any{"question": "Which region ships first?",
		"actor": map[string]string{"kind": "session", "id": architect.session}})
	var ask struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &ask) != nil || ask.ID == "" {
		t.Fatalf("the architect's ask on %s = %d %s, want 201", root, status, raw)
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "hold the project"}, true); status != http.StatusOK {
		t.Fatalf("the operator's pause = %d %s, want 200", status, body)
	}
	for _, held := range []*srjAgent{&quiet, &work, &review} {
		c := r.d.claim(held.token())
		observed, err := r.rt.Probe(ctx, held.locator)
		if c.Locator == nil || c.Locator.Incarnation != held.locator.Incarnation || observed.Kind != runtime.Alive || err != nil {
			t.Fatalf("Pause changed the live worker of %s: claim %+v, probe %+v, error %v", root, c, observed, err)
		}
	}
	for _, turning := range []*srjAgent{&work, &review} {
		if c := srjStored(t, r, turning.token()); c.State != supervise.StateWorking {
			t.Fatalf("%s after the pause is %s, want still in its turn", turning.name, c.State)
		}
	}

	pausedAt := len(r.rt.Calls())
	r.on(second)
	approveTypedPlan(r)
	r.on(root)
	backlogAt := len(r.rt.Calls())
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	shutDown := func(a *srjAgent, message func(c supervise.Claim) string) {
		left := srjStored(t, r, a.token())
		srjUntil(t, srjBound, func() string {
			c := srjStored(t, r, a.token())
			if c.Locator != nil {
				left = c
			}
			released := slices.ContainsFunc(r.rt.Calls()[backlogAt:], func(call fake.Call) bool {
				return call.Method == "Release" && call.Released.Claim == a.token() && call.Released.Locator != nil &&
					call.Released.Locator.Incarnation == a.locator.Incarnation
			})
			switch {
			case !released && c.Locator == nil:
				return message(left)
			case !released || c.State != supervise.StateQueued || c.Locator != nil || c.Session != a.task.saved.Session:
				return message(c)
			}
			return ""
		})
	}
	shutDown(&quiet, func(c supervise.Claim) string {
		return fmt.Sprintf("%s after the Backlog move is %s with process %+v on %q; want its launch ended and its session %q kept",
			quiet.name, c.State, c.Locator, c.Session, quiet.task.saved.Session)
	})
	for _, turning := range []*srjAgent{&work, &review} {
		shutDown(turning, func(c supervise.Claim) string {
			return fmt.Sprintf("%s after the backlog's end is %s on %q with process %+v, want queued at once with its session kept, no process and its turn cut",
				turning.name, c.State, c.Session, c.Locator)
		})
	}
	ended := func(a *srjAgent, key string) {
		srjUntil(t, srjBound, func() string {
			held, found, err := r.st.LatestTaskLaunch(ctx, root, key, a.task.start.Run)
			observed, probeErr := r.rt.Probe(ctx, a.locator)
			if err != nil || !found || held.Launch != a.task.start.Launch || held.EndedAt == nil || probeErr != nil || observed.Kind != runtime.Gone {
				return fmt.Sprintf("%s's launch after the Backlog move = %+v (%v), process %+v (%v); want launch %d ended and its process gone",
					a.name, held, err, observed, probeErr, a.task.start.Launch)
			}
			return ""
		})
	}
	ended(&quiet, qKey)
	ended(&work, aKey)
	ended(&review, reviewKey)
	r.waitPhaseOf(root, phase.Done)
	backlogged, _ := srjRecord(t, r, root)
	if backlogged.StoppedBy == "" {
		t.Fatalf("premise: the person's Backlog move must stop %s: %+v", root, backlogged)
	}
	inPlan := func(after string) {
		parked := readTypedPlan(t, client, root)
		for _, id := range []string{"q", "a", "review"} {
			if slot := typedPlanSlot(t, parked, id); slot.Cancelled {
				t.Fatalf("%s's task %s after %s = %+v, want it kept in the plan", root, id, after, slot)
			}
		}
	}
	inPlan("the Backlog move")
	noReplacement := func(during string, from int) func() string {
		return func() string {
			if launched := srjLaunchesOfIssue(r, root, from); len(launched) != 0 {
				return fmt.Sprintf("%s started %d agents of %s, first %s of %s; want no replacement", during, len(launched), root, launched[0].Spec.Claim, launched[0].Spec.Role)
			}
			return ""
		}
	}
	srjStays(t, time.Second, noReplacement("the Backlog", backlogAt))
	if launched := srjLaunchesOfIssue(r, second, pausedAt); len(launched) != 0 {
		t.Fatalf("the pause let %s's eligible start launch %s; want it held until the resume", second, launched[0].Spec.Claim)
	}

	resumedAt := len(r.rt.Calls())
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("the operator's resume = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, srjBound, 50*time.Millisecond, "the resume's start of "+second+"'s implementer", func() bool {
		return slices.ContainsFunc(srjLaunchesOfIssue(r, second, resumedAt), func(call fake.Call) bool { return call.Spec.Role == claim.RoleImplementer })
	})
	srjStays(t, time.Second, func() string {
		if launched := srjLaunchesOfIssue(r, root, resumedAt); len(launched) != 0 {
			return fmt.Sprintf("the resume launched the backlogged issue's worker %d times, want none", len(launched))
		}
		if now, _ := srjRecord(t, r, root); now.StoppedBy != backlogged.StoppedBy {
			return fmt.Sprintf("the resume readmitted the backlogged issue %s: its stop is %q, want %q as the Backlog move left it", root, now.StoppedBy, backlogged.StoppedBy)
		}
		return ""
	})
	for _, held := range []*srjAgent{&quiet, &work, &review} {
		if c := srjStored(t, r, held.token()); c.State != supervise.StateQueued {
			t.Fatalf("the backlogged issue's worker is %s after the resume, want it queued, its session ended", c.State)
		}
	}

	var reconnect []*stepClaimant
	for token, c := range r.claims {
		if held, found, err := r.st.ReadClaim(ctx, token); err == nil && found && held.Locator != nil {
			reconnect = append(reconnect, c)
		}
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	restartedAt := len(r.rt.Calls())
	r.boot()
	for _, c := range reconnect {
		c.reconnect()
	}
	srjStays(t, 2*time.Second, noReplacement("the restart", restartedAt))

	stopped, _ := srjRecord(t, r, root)
	if stopped.StoppedBy == "" || stopped.Phase != phase.Done || srjDispatchStatus(r, root) != "backlog" {
		t.Fatalf("premise: %s must stand stopped in Backlog: %+v", root, stopped)
	}
	answeredAt, writtenAt := len(r.rt.Calls()), srjOutboxMark(t, r)
	r.person(http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{"state": "answered", "text": "Ship the east region first.",
		"expected_edited_at": nil}, http.StatusOK, nil)
	askRef := "dispatch://" + root + "/ask/" + ask.ID
	srjUntil(t, srjBound, func() string {
		_, kept := srjRecord(t, r, root)
		if !slices.ContainsFunc(kept, func(d record.ParkedDecision) bool { return d.Ref == askRef && d.Decision == record.DecisionAskAnswered }) {
			return fmt.Sprintf("the daemon keeps %+v for parked %s, want the answer %s", kept, root, askRef)
		}
		return ""
	})
	after, _ := srjRecord(t, r, root)
	if status := srjDispatchStatus(r, root); status != "backlog" || after.StoppedBy != stopped.StoppedBy || after.Phase != stopped.Phase ||
		after.Generation != stopped.Generation || after.Status != stopped.Status {
		t.Fatalf("the answer changed parked %s: Dispatch status %s, record before %+v, after %+v", root, status, stopped, after)
	}
	if writes := srjWritten(t, r, root, writtenAt, `kind = 'status' or (kind = 'supervise' and payload->>'op' = 'start')`); len(writes) != 0 {
		t.Fatalf("the answer on parked %s queued %v; want no status write and no start", root, writes)
	}
	if asks := srjAsks(r, root); !slices.Equal(asks, []string{ask.ID}) {
		t.Fatalf("the asks of parked %s after the answer = %v, want only the architect's %s", root, asks, ask.ID)
	}
	srjStays(t, time.Second, noReplacement("the answer", answeredAt))

	told := askRef + " (ask-answered by user:step-records)"
	r.holdArchitectPrompt = func(p shimwire.Prompt) bool { return strings.Contains(p.Message, askRef) }
	if r.ended == nil {
		r.ended = map[claim.Token]bool{}
	}
	for _, token := range []claim.Token{architect.token, quiet.token(), work.token(), review.token()} {
		r.ended[token] = true
	}
	todoAt := len(r.rt.Calls())
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.WithinPolling(t, srjBound, 50*time.Millisecond, "the architect's launch on "+root+"'s todo", func() bool {
		return len(launchesSince(r.rt, architect.token, todoAt)) > 0
	})
	r.attach(claim.RoleArchitect)
	resumedArchitect := r.claims[architect.token]
	var start shimwire.Prompt
	select {
	case start = <-resumedArchitect.prompts:
	case <-time.After(srjBound):
		t.Fatalf("the resumed architect of %s was told nothing that names %s within %s", root, askRef, srjBound)
	}
	if !strings.Contains(start.Message, told) {
		t.Fatalf("the resumed architect's task names %s without the person's answer %q:\n%s", askRef, told, start.Message)
	}
	if before, begun := resumedArchitect.begunAt(start); begun {
		resumedArchitect.awaitTurn(start, before)
	} else {
		resumedArchitect.startTurn(start)
	}
	resumedArchitect.endTurn()
	r.openTaskGate()

	finishedOnly := func() {
		if launched := launchesSince(r.rt, work.token(), todoAt); len(launched) != 0 {
			t.Fatalf("the todo launched %s's implementer %s again; want its finished task a left alone", root, work.token())
		}
		view := readTypedPlan(t, client, root)
		slot := typedPlanSlot(t, view, "a")
		var attempts []string
		for _, attempt := range view.Attempts {
			if attempt.TaskKey == aKey && (attempt.ID != work.task.start.Run || attempt.Report != nil) {
				attempts = append(attempts, attempt.ID)
			}
		}
		if slot.Ready || slot.LaunchReady || slot.Cancelled || slot.ClosedAt != nil || !slices.Equal(attempts, []string{work.task.start.Run}) {
			t.Fatalf("%s's finished task a after the todo = slot %+v with reported attempts %v; want it not ready, with only its reported attempt %s",
				root, slot, attempts, work.task.start.Run)
		}
	}
	testwait.WithinPolling(t, srjBound, 50*time.Millisecond, "a task launch of "+root+" after its todo", func() bool {
		return slices.ContainsFunc(srjLaunchesOfIssue(r, root, todoAt), func(call fake.Call) bool { return call.Spec.Role != claim.RoleArchitect })
	})
	finishedOnly()
	var qAgent *stepClaimant
	var qPrompt shimwire.Prompt
	testwait.WithinPolling(t, srjBound, 50*time.Millisecond, "the task prompt of q's next attempt", func() bool {
		r.attach(claim.RoleImplementer)
		c, ok := r.claims[quiet.token()]
		if !ok || c == quiet.task.worker {
			return false
		}
		select {
		case p := <-c.prompts:
			if !strings.Contains(p.Message, "\n\nTask report identity: ") {
				if before, begun := c.begunAt(p); begun {
					c.awaitTurn(p, before)
				} else {
					c.startTurn(p)
				}
				c.endTurn()
				return false
			}
			qAgent, qPrompt = c, p
			return true
		default:
			return false
		}
	})
	_, identityLine, _ := strings.Cut(qPrompt.Message, "\n\nTask report identity: ")
	identityLine, _, _ = strings.Cut(identityLine, "\n")
	var next reportTaskIdentity
	if err := json.Unmarshal([]byte(identityLine), &next); err != nil || next.Run == "" {
		t.Fatalf("q's next task prompt names no attempt: %v\n%s", err, qPrompt.Message)
	}
	resumed := attestationAttempt(t, readTypedPlan(t, client, root), next.Run)
	if model := lastLaunch(t, r.rt, quiet.token()).Model; next.Run == quiet.task.start.Run || resumed.TaskKey != qKey ||
		!strings.Contains(resumed.Definition.Text, srjEditedText) || resumed.Definition.Model != srjEditedModel || model != srjEditedModel ||
		!strings.Contains(qPrompt.Message, srjEditedText) {
		t.Fatalf("q after the todo = attempt %+v on model %q with task:\n%s\nwant a next attempt after %s with the edited text and model %s",
			resumed, model, qPrompt.Message, quiet.task.start.Run, srjEditedModel)
	}
	if before, begun := qAgent.begunAt(qPrompt); begun {
		qAgent.awaitTurn(qPrompt, before)
	} else {
		qAgent.startTurn(qPrompt)
	}
	qAgent.endTurn()
	continued := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, 0)
	reviewed := attestationAttempt(t, readTypedPlan(t, client, root), continued.start.Run)
	if continued.start.Run == review.task.start.Run || reviewed.TaskKey != reviewKey || reviewed.TeamRun != review.task.saved.TeamRun ||
		!slices.Contains(reviewed.Inputs, dispatch.WorkflowInput{Attempt: work.task.start.Run, Attests: true}) {
		t.Fatalf("the review after the todo = attempt %+v; want a new attempt of team %s that reviews task a's finished attempt %s",
			reviewed, review.task.saved.TeamRun, work.task.start.Run)
	}
	finishedOnly()

	r.on(second)
	secondArchitect := r.worker(claim.RoleArchitect)
	r.on(root)
	status, raw = r.agent(http.MethodPost, "/api/v1/issues/"+second+"/asks", map[string]any{"question": "Which log format stays?",
		"actor": map[string]string{"kind": "session", "id": secondArchitect.session}})
	var secondAsk struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &secondAsk) != nil || secondAsk.ID == "" {
		t.Fatalf("the architect's ask on %s = %d %s, want 201", second, status, raw)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+second, map[string]any{"status": "icebox"}, http.StatusOK, nil)
	var iced record.Issue
	srjUntil(t, srjBound, func() string {
		if iced, _ = srjRecord(t, r, second); iced.StoppedBy == "" || iced.Phase != phase.Done {
			return fmt.Sprintf("premise: the person's Icebox move must stop %s: %+v", second, iced)
		}
		return ""
	})
	icedAt, icedWrittenAt := len(r.rt.Calls()), srjOutboxMark(t, r)
	r.person(http.MethodPut, "/api/v2/asks/"+secondAsk.ID+"/state", map[string]any{"state": "answered", "text": "Keep the plain text log.",
		"expected_edited_at": nil}, http.StatusOK, nil)
	secondRef := "dispatch://" + second + "/ask/" + secondAsk.ID
	srjUntil(t, srjBound, func() string {
		if _, kept := srjRecord(t, r, second); !slices.ContainsFunc(kept, func(d record.ParkedDecision) bool {
			return d.Ref == secondRef && d.Decision == record.DecisionAskAnswered
		}) {
			return fmt.Sprintf("the daemon keeps %+v for parked %s, want the answer %s", kept, second, secondRef)
		}
		return ""
	})
	srjStays(t, time.Second, func() string {
		after, _ := srjRecord(t, r, second)
		if status := srjDispatchStatus(r, second); status != "icebox" || after.StoppedBy != iced.StoppedBy || after.Generation != iced.Generation || after.Phase != iced.Phase {
			return fmt.Sprintf("the answer changed parked %s: Dispatch status %s, record before %+v, after %+v", second, status, iced, after)
		}
		if writes := srjWritten(t, r, second, icedWrittenAt, `kind = 'status' or (kind = 'supervise' and payload->>'op' = 'start')`); len(writes) != 0 {
			return fmt.Sprintf("the answer on parked %s queued %v; want no status write and no start", second, writes)
		}
		if launched := srjLaunchesOfIssue(r, second, icedAt); len(launched) != 0 {
			return fmt.Sprintf("the answer on parked %s started %s; want no start", second, launched[0].Spec.Claim)
		}
		if asks := srjAsks(r, second); !slices.Equal(asks, []string{secondAsk.ID}) {
			return fmt.Sprintf("the asks of parked %s after the answer = %v, want only the architect's %s", second, asks, secondAsk.ID)
		}
		return ""
	})
	srjNewSpecVersion(r, second)
	asksBefore := srjAsks(r, second)
	var before scratchIssue
	r.person(http.MethodGet, "/api/v1/issues/"+second, nil, http.StatusOK, &before)
	r.on(second)
	approveTypedPlan(r)
	r.on(root)
	srjApprovalTaken(t, r, second, before.LastSeq)
	if asks := srjAsks(r, second); !slices.Equal(asks, asksBefore) {
		t.Fatalf("the approval on parked %s opened asks: before %v, after %v", second, asksBefore, asks)
	}
}
