package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// pauseTaskWork serves, in front of the pause rig's board, what Dispatch serves for an issue whose work
// the task workflow holds: the issue's workflow with a selected task plan whose one task is launch-ready,
// and, for each launch of that task's attempt, its binding, its execution report and its eligibility read.
// The task-synchronized daemon gives a ready phase worker no phase task (workflow/catch_up.go claimReady);
// its work comes by task launch. The rig's board holds no task attempt and answers a task launch's binding
// 404 (dispatch_board_test.go bindRunLaunch).
type pauseTaskWork struct {
	r          *pauseDaemonRig
	mu         sync.Mutex
	runs       map[string]string
	closeIssue string
	binding    map[string][]pauseTaskBinding
}

type pauseTaskBinding struct {
	report.Binding
	launch dispatch.TaskLaunchEnd
}

// taskWork puts the front in place. Call it before the rig boots.
func (r *pauseDaemonRig) taskWork() *pauseTaskWork {
	return r.taskWorkForBacklog("")
}

func (r *pauseDaemonRig) taskWorkForBacklog(issue string) *pauseTaskWork {
	r.t.Helper()
	work := &pauseTaskWork{r: r, runs: map[string]string{}, closeIssue: issue, binding: map[string][]pauseTaskBinding{}}
	front := httptest.NewServer(http.HandlerFunc(work.serve))
	r.t.Cleanup(front.Close)
	r.cfg.DispatchURL = front.URL
	return work
}

// launchOf names the issue whose attempt's launch the path addresses: <run>/launches/<number>.
func (w *pauseTaskWork) launchOf(path string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for run, issue := range w.runs {
		if number, ok := strings.CutPrefix(path, run); ok && number != "" && strings.Trim(number, "0123456789") == "" {
			return issue, true
		}
	}
	return "", false
}

func (w *pauseTaskWork) serve(rw http.ResponseWriter, req *http.Request) {
	if w.closeIssue != "" && req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+w.closeIssue+"/tasks/build/release/close" {
		w.closeBackloggedGrant(rw, req)
		return
	}
	if w.closeIssue != "" && req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+w.closeIssue+"/tasks/build/release/open" {
		w.openBackloggedGrant(rw, req)
		return
	}
	path, execution := strings.CutSuffix(req.URL.Path, "/execution")
	issue, ours := w.launchOf(path)
	switch {
	case !ours:
		w.r.board.ServeHTTP(rw, req)
	case execution && req.Method == http.MethodPut:
		// The launch's execution report (dispatch.PutTaskLaunchExecution) asks no answer.
		rw.WriteHeader(http.StatusNoContent)
	case !execution && req.Method == http.MethodGet:
		// The launch's eligibility read (dispatch.TaskLaunchEligible): the issue's team holds the task.
		writeOutsideTaskTestJSON(w.r.t, rw, map[string]any{"eligible": true})
	case !execution && req.Method == http.MethodPut:
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
			w.r.t.Errorf("decode the launch binding of %s: %v", issue, err)
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		attempt, number, _ := runLaunchOf(path, issue)
		launch, err := strconv.ParseUint(number, 10, 64)
		if err != nil || launch == 0 {
			w.r.t.Errorf("decode the launch number in %s: %v", path, err)
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.binding[issue] = append(w.binding[issue], pauseTaskBinding{Binding: binding,
			launch: dispatch.TaskLaunchEnd{Attempt: attempt, Number: launch, BindingID: binding.BindingID}})
		w.mu.Unlock()
		answer := report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
			Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
		}}
		if binding.TaskText != nil {
			at := w.r.clock.Now().UTC()
			answer.TaskText = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &at}
		}
		writeOutsideTaskTestJSON(w.r.t, rw, answer)
	default:
		w.r.board.ServeHTTP(rw, req)
	}
}

func (w *pauseTaskWork) closeBackloggedGrant(rw http.ResponseWriter, req *http.Request) {
	var input dispatch.TaskReleaseClose
	err := json.NewDecoder(req.Body).Decode(&input)
	board := w.r.board
	board.mu.Lock()
	snapshot := board.workflows[w.closeIssue]
	if err != nil || len(snapshot.Tasks) != 1 || board.issues[w.closeIssue].status != "backlog" ||
		snapshot.Tasks[0].TeamRun != input.TeamRun || snapshot.Tasks[0].Attempt != input.Attempt {
		board.mu.Unlock()
		w.r.t.Errorf("close custody of %s: input %+v, error %v, want its exact backlogged task", w.closeIssue, input, err)
		rw.WriteHeader(http.StatusConflict)
		return
	}
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	slot := &snapshot.Tasks[0]
	if slot.ClosedAt == nil {
		closed := w.r.clock.Now().UTC()
		release := input.ReleaseID
		if release == "" {
			release = uuid.NewString()
		}
		slot.ClosedAt, slot.ReleaseID, slot.LaunchReady = &closed, release, false
		snapshot.Status, snapshot.Admission.Eligible = "backlog", false
		board.workflows[w.closeIssue] = snapshot
	}
	answer := dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt,
		Launches: w.confirmedLaunches(w.closeIssue, slot.Attempt), ScopeEndCensus: true}
	board.mu.Unlock()
	writeOutsideTaskTestJSON(w.r.t, rw, answer)
}

func (w *pauseTaskWork) openBackloggedGrant(rw http.ResponseWriter, req *http.Request) {
	var input dispatch.TaskReleaseOpen
	err := json.NewDecoder(req.Body).Decode(&input)
	board := w.r.board
	board.mu.Lock()
	snapshot := board.workflows[w.closeIssue]
	if err != nil || len(snapshot.Tasks) != 1 || board.issues[w.closeIssue].status != "backlog" {
		board.mu.Unlock()
		w.r.t.Errorf("release custody of %s: input %+v, error %v, want its backlogged task", w.closeIssue, input, err)
		rw.WriteHeader(http.StatusConflict)
		return
	}
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	slot := &snapshot.Tasks[0]
	census := w.confirmedLaunches(w.closeIssue, slot.Attempt)
	if slot.TeamRun != input.TeamRun || slot.ReleaseID != input.ReleaseID || slot.ClosedAt == nil ||
		!slices.Equal(census, input.Ended) {
		board.mu.Unlock()
		w.r.t.Errorf("release custody of %s: input %+v, want release %s for team %s with ends %+v", w.closeIssue, input, slot.ReleaseID, slot.TeamRun, census)
		rw.WriteHeader(http.StatusConflict)
		return
	}
	slot.ClosedAt, slot.TeamRun, slot.Attempt = nil, "", ""
	snapshot.Attempts = slices.Clone(snapshot.Attempts)
	for i := range snapshot.Attempts {
		snapshot.Attempts[i].Current = false
	}
	board.workflows[w.closeIssue] = snapshot
	board.mu.Unlock()
	writeOutsideTaskTestJSON(w.r.t, rw, dispatch.TaskRelease{Task: slot.Key, ReleaseID: input.ReleaseID, Launches: census})
}

func (w *pauseTaskWork) confirmedLaunches(issue, attempt string) []dispatch.TaskLaunchEnd {
	w.mu.Lock()
	defer w.mu.Unlock()
	census := []dispatch.TaskLaunchEnd{}
	for _, bound := range w.binding[issue] {
		if bound.launch.Attempt == attempt && !slices.Contains(census, bound.launch) {
			census = append(census, bound.launch)
		}
	}
	return census
}

// pauseTaskWorkRevision is the Dispatch revision of the task workflow that give shows.
const pauseTaskWorkRevision = 6

// give shows the issue's work as one launch-ready task of the role, taken by the issue's team. The issue's
// root must hold LastDispatchSeq pauseTaskWorkRevision: the board keeps no history of the issue, and the
// task reconcile reads the history from that mark to the workflow's revision
// (task_reconcile.go catchUpTaskClosedPeriod and ReadTaskMissedStops).
func (w *pauseTaskWork) give(issue string, role claim.Role) {
	w.giveTask(issue, role, "")
}

func (w *pauseTaskWork) giveTask(issue string, role claim.Role, text string) string {
	r := w.r
	r.t.Helper()
	task, attempt := "build", uuid.NewString()
	take, err := r.st.ReserveTaskTake(r.ctx, issue, task, 5)
	if err != nil {
		r.t.Fatalf("take %s's task: %v", issue, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		r.t.Fatalf("record %s's take: %v", issue, err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: string(role), Text: text}
	w.mu.Lock()
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.mu.Unlock()
	r.board.showWorkflow(issue, dispatch.WorkflowSnapshot{
		Issue: issue, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: pauseTaskWorkRevision,
		Repository: new(liveRepo), Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:  &dispatch.WorkflowPlan{ID: "selected-" + issue, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: attempt, ReadinessRevision: pauseTaskWorkRevision, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, Task: task, Definition: definition,
			TeamRun: take.TeamRun, TeamProject: r.cfg.Project, PlanID: "selected-" + issue, Current: true}},
	})
	return attempt
}

func (w *pauseTaskWork) notifyTaskChanged(issue string) {
	r := w.r
	r.t.Helper()
	js, err := jetstream.New(testnats.Connect(r.t, r.cfg.NatsURLs[0]))
	if err != nil {
		r.t.Fatalf("open JetStream: %v", err)
	}
	id := r.board.skipEventID()
	event, err := json.Marshal(map[string]any{
		"id": id, "issue_key": issue, "project": r.cfg.Project, "seq": pauseTaskWorkRevision, "type": report.TaskChangedEvent,
		"actor": map[string]any{"kind": "system", "id": "dispatch"}, "notify": true,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": map[string]any{"task": "build"},
	})
	if err != nil {
		r.t.Fatalf("encode the task change of %s: %v", issue, err)
	}
	subject := dispatchSubject(issue, report.TaskChangedEvent)
	envelope, err := json.Marshal(dispatchEnvelope(subject, id, event))
	if err != nil {
		r.t.Fatalf("encode the notification of %s's task change: %v", issue, err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	if _, err := js.Publish(ctx, subject, envelope); err != nil {
		r.t.Fatalf("publish the notification of %s's task change: %v", issue, err)
	}
}

// bound reports whether Dispatch was asked to bind the session to the issue's task launch.
func (w *pauseTaskWork) bound(issue, session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.binding[issue], func(b pauseTaskBinding) bool { return b.Session == session })
}

func (w *pauseTaskWork) bindingsFor(issue string) []pauseTaskBinding {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.binding[issue])
}

// awaitGiven waits for the boot to give each issue's worker of the role its task's launch.
func (w *pauseTaskWork) awaitGiven(role claim.Role, issues ...string) {
	r := w.r
	r.t.Helper()
	for _, issue := range issues {
		token := r.token(issue, role)
		testwait.WithinPolling(r.t, time.Minute, 100*time.Millisecond, "the boot to give "+string(token)+" its task's launch", func() bool {
			c := r.claim(token)
			return w.bound(issue, c.Session) && c.Pending != nil && c.Pending.TaskLaunch != nil
		})
	}
}

// taskRoot is the root of an issue whose work give shows, standing at the revision the task reconcile reads from.
func (r *pauseDaemonRig) taskRoot(issue string) record.Issue {
	root := r.root(issue, phase.Implementing)
	root.LastDispatchSeq = pauseTaskWorkRevision
	return root
}

// bootTaskImplementers boots over an idle implementer of each issue whose work came by task launch, and
// waits for the boot to give it: the task-synchronized engine resumes no positional step by rule
// (workflow/resume.go).
func (r *pauseDaemonRig) bootTaskImplementers(issues ...string) {
	r.bootTaskImplementersForBacklog("", issues...)
}

func (r *pauseDaemonRig) bootTaskImplementersForBacklog(backlog string, issues ...string) {
	r.t.Helper()
	for _, issue := range issues {
		r.seed(r.taskRoot(issue), inIssueWorkspace(r.running(issue, claim.RoleImplementer, supervise.StateIdle)))
	}
	work := r.taskWorkForBacklog(backlog)
	for _, issue := range issues {
		work.give(issue, claim.RoleImplementer)
	}
	r.boot()
	work.awaitGiven(claim.RoleImplementer, issues...)
}

// readyInIssueWorkspace is a role ready in its issue pod whose session works in the issue's repository.
func (r *pauseDaemonRig) readyInIssueWorkspace(issue string, role claim.Role) supervise.Claim {
	return inIssueWorkspace(r.running(issue, role, supervise.StateReady))
}

// inIssueWorkspace gives a live role's session the issue's repository as its workspace, as a session an
// earlier release left in the issue workspace has: the task launch binds that session
// (task_launch.go taskSessionPlacementMatches) instead of replacing it.
func inIssueWorkspace(c supervise.Claim) supervise.Claim {
	repository := ghrepo.MustParse(liveRepo)
	c.WorkingRepository = &repository
	return c
}

func TestPauseListsWorkWaitingToBeReturned(t *testing.T) {
	t.Parallel()
	for _, row := range heldReturnHolders {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g := newHeldReturnRig(t, row.outside, func(take dispatch.TaskTake) (int, any) {
				return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
			})
			w := g.daemon(nil)
			service, err := pause.New(pause.Options{Store: g.st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
			if err != nil {
				t.Fatal(err)
			}
			w.pauses = &projectPause{service: service}
			operator := store.PauseActor{Kind: store.PauseByOperator}
			held, err := service.Pause(ctx, operator, "hold every start")
			if err != nil {
				t.Fatal(err)
			}
			view := func() []record.PauseHeldRow {
				t.Helper()
				rows, err := store.ReadOnly(ctx, g.st.Pool(), "read the pause's held starts", func(ctx context.Context, tx pgx.Tx) ([]record.PauseHeldRow, error) {
					return pause.AppendHeldTaskStarts(ctx, tx, nil, held.ID, time.Now())
				})
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}

			if err := g.reconcile(w, g.source); err != nil {
				t.Fatalf("reconcile the settled failure round during the pause: %v", err)
			}
			if sent := g.dispatch.requests(); len(sent) != 0 {
				t.Fatalf("Dispatch received %+v during the pause, want no return", sent)
			}
			if rows := view(); len(rows) != 1 || rows[0].Issue != g.source.Issue || rows[0].Kind != record.OutboxKindSupervise {
				t.Fatalf("the pause view lists %+v, want one held start for %s", rows, g.source.Issue)
			}

			if _, _, err := service.Resume(ctx, operator); err != nil {
				t.Fatal(err)
			}
			if err := g.reconcile(w, g.source); err != nil {
				t.Fatalf("reconcile the settled failure round after resume: %v", err)
			}
			if err := g.reconcile(w, heldReturnGranted(g.source)); err != nil {
				t.Fatalf("reconcile the granted return: %v", err)
			}
			sent := g.dispatch.requests()
			if len(sent) != 1 || sent[0].status != http.StatusOK {
				t.Fatalf("Dispatch received %+v after resume, want one granted return", sent)
			}
			g.requireReturn(sent[0], 4)
			if rows := view(); len(rows) != 0 {
				t.Fatalf("the ended pause still lists %+v", rows)
			}
		})
	}
}

var errHeldStartTeamRead = errors.New("the team's workflow could not be read")

// heldStartTeamReadFails fails every read of an executing team's workflow, so the check of an outside
// task that the team runs fails.
type heldStartTeamReadFails struct{ dispatch.TaskPlanClient }

func (heldStartTeamReadFails) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, errHeldStartTeamRead
}

// A reconcile whose check of one task fails still removes, from the pause, the held start of a task that
// Dispatch withdrew. Only the task whose check failed keeps the row that the last read recorded.
func TestAWithdrawnTaskLeavesThePauseWhileAnotherTaskOfItsIssueFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	if team, err := store.ReadTaskTeam(ctx, st.Pool(), "LEGION", custodyTestIssue, take.TeamRun); err != nil || team.Tree == "" {
		t.Fatalf("the executing team of %s is %+v (%v), want its tree: the check of its task must reach the team's read", custodyTestIssue, team, err)
	}
	service, err := pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	operator := store.PauseActor{Kind: store.PauseByOperator}
	held, err := service.Pause(ctx, operator, "hold every start")
	if err != nil {
		t.Fatal(err)
	}

	const withdrawnKey, withdrawnAttempt = "default/check", "5d7c2a8e-3f4b-4c61-9a0e-8b2f6d1c4e73"
	checkTask := dispatch.WorkflowTask{ID: "check", Role: "planner"}
	source := outsideBeforeReservationSnapshot(take, true)
	source.Tasks = append(source.Tasks, dispatch.WorkflowTaskSlot{ID: checkTask.ID, Key: withdrawnKey, Role: checkTask.Role,
		TeamRun: take.TeamRun, Attempt: withdrawnAttempt, Cancelled: true})
	source.Attempts = append(source.Attempts, dispatch.WorkflowAttempt{ID: withdrawnAttempt, Task: checkTask.ID, TaskKey: withdrawnKey,
		TeamIssue: custodyTestIssue, TeamProject: "LEGION", TeamRun: take.TeamRun, Definition: checkTask})
	implementer, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	planner, err := claim.NewToken("legion", custodyTestIssue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	// The last reconcile of the source found the pause holding the start of both tasks.
	if _, err := st.Pool().Exec(ctx, `insert into project_pause_task_starts (pause_id, issue, task, attempt, claim, since)
		values ($1, $2, $3, $4, $5, now()), ($1, $2, $6, $7, $8, now())`,
		held.ID, source.Issue, take.Task, custodyTestAttempt, string(implementer), withdrawnKey, withdrawnAttempt, string(planner)); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		t.Errorf("the reconcile asked Dispatch for %s %s, want no call", req.Method, req.URL.Path)
		rw.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		pauses: &projectPause{service: service}, log: quietLogger(), now: time.Now}
	if err := work.applyTaskSnapshot(ctx, source, heldStartTeamReadFails{}, nil); !errors.Is(err, errHeldStartTeamRead) {
		t.Fatalf("the reconcile of %s ended with %v, want the failed check of %s", source.Issue, err, take.Task)
	}

	startsOf := func(rows []record.PauseHeldRow) []claim.Token {
		var claims []claim.Token
		for _, row := range rows {
			if row.Issue == source.Issue {
				claims = append(claims, row.Claim)
			}
		}
		return claims
	}
	var view []record.PauseHeldRow
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		view, err = pause.AppendHeldTaskStarts(ctx, tx, nil, held.ID, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := startsOf(view); !slices.Equal(got, []claim.Token{implementer}) {
		t.Fatalf("the pause view lists the held starts of %v, want only %s: Dispatch withdrew the task of %s, and only the check of %s's task failed",
			got, implementer, planner, implementer)
	}
	_, released, err := service.Resume(ctx, operator)
	if err != nil {
		t.Fatal(err)
	}
	if got := startsOf(released); !slices.Equal(got, []claim.Token{implementer}) {
		t.Fatalf("the resume released the held starts of %v, want only %s", got, implementer)
	}
}

// heldStartTeam serves the executing team's workflow: the team is open, labelled and holds its own plan,
// so the check of an outside task that the team runs reaches the task's launch.
type heldStartTeam struct {
	dispatch.TaskPlanClient
	team dispatch.WorkflowSnapshot
}

func (h heldStartTeam) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return h.team, nil
}

// A task whose check fails after the reconcile read its start keeps the held start that the earlier
// read recorded: the failed check leaves its row, its attempt and its waiting time as they were. The
// next reconcile whose check passes records the start it reads.
func TestAFailedCheckAfterTheReadKeepsTheHeldStartTheEarlierReadRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	service, err := pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	held, err := service.Pause(ctx, store.PauseActor{Kind: store.PauseByOperator}, "hold every start")
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	// The last reconcile of the source found the pause holding the start of an earlier attempt of the task.
	const earlierAttempt = "2b6e0f4a-9c1d-4e7b-8a35-6d0c9f2e1b47"
	earlierSince := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := st.Pool().Exec(ctx, `insert into project_pause_task_starts (pause_id, issue, task, attempt, claim, since)
		values ($1, $2, $3, $4, $5, $6)`, held.ID, take.Issue, take.Task, earlierAttempt, string(implementer), earlierSince); err != nil {
		t.Fatal(err)
	}
	row := func() (attempt, worker string, since time.Time) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select attempt, claim, since from project_pause_task_starts
			where pause_id = $1 and issue = $2 and task = $3`, held.ID, take.Issue, take.Task).Scan(&attempt, &worker, &since); err != nil {
			t.Fatalf("read the held start of %s: %v", take.Task, err)
		}
		return attempt, worker, since
	}

	const planAttempt = "7e4a1c2b-5d3f-4a90-b6e8-1f2c3d4e5a6b"
	team := heldStartTeam{team: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", TeamRun: take.TeamRun, Attempt: planAttempt},
		Attempts: []dispatch.WorkflowAttempt{{ID: planAttempt, Task: "@plan", TaskKey: "@plan", TeamRun: take.TeamRun, TeamProject: "LEGION", Current: true}}}}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		t.Errorf("the reconcile asked Dispatch for %s %s, want no call", req.Method, req.URL.Path)
		rw.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: &supervisor{}}, pauses: &projectPause{service: service}, log: quietLogger(), now: time.Now}
	source := outsideBeforeReservationSnapshot(take, true)

	// The launch check reads the project's releases after the reconcile read the task's start. Hide the
	// table, so that read fails.
	if _, err := st.Pool().Exec(ctx, `alter table project_releases rename to project_releases_hidden`); err != nil {
		t.Fatal(err)
	}
	err = work.applyTaskSnapshot(ctx, source, team, nil)
	if _, restore := st.Pool().Exec(ctx, `alter table project_releases_hidden rename to project_releases`); restore != nil {
		t.Fatal(restore)
	}
	if err == nil || !strings.Contains(err.Error(), "read the newest project release") {
		t.Fatalf("the reconcile of %s ended with %v, want the failed launch check of %s", source.Issue, err, take.Task)
	}
	if attempt, worker, since := row(); attempt != earlierAttempt || worker != string(implementer) || !since.Equal(earlierSince) {
		t.Fatalf("after its check failed, the held start of %s is attempt %s of %s since %v, want attempt %s of %s since %v as the earlier read recorded it",
			take.Task, attempt, worker, since, earlierAttempt, implementer, earlierSince)
	}

	if err := work.applyTaskSnapshot(ctx, source, team, nil); err != nil {
		t.Fatalf("the reconcile of %s whose check passes: %v", source.Issue, err)
	}
	if attempt, _, since := row(); attempt != custodyTestAttempt || !since.After(earlierSince) {
		t.Fatalf("after a check that passes, the held start of %s is attempt %s since %v, want the attempt %s it read, waiting from the read",
			take.Task, attempt, since, custodyTestAttempt)
	}
}
