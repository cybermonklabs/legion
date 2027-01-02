package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The team's architect takes a task of another issue in Dispatch with its own login. Dispatch tells
// the take on the team's issue as a change by the architect's session. The daemon looks for the
// grant on that notice, and not on a change of its own.
func TestATakeOnTheTeamsIssueByAnotherSessionFindsItsGrant(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true)
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
	defer consumers.Close()

	daemon := map[string]any{"kind": "session", "id": dispatch.DaemonSession(team)}
	own := r.publish(r.event(team, report.TaskChangedEvent, 1, daemon, map[string]any{"task": "needed"}))
	if read := testwait.ReceiveWithin(t, taskCutoverObservation, "the team's read after its daemon's change",
		"the daemon must read its own issue again on a change of its tasks", applied); read.Issue != team {
		t.Fatalf("the daemon's own change of the team's task read %s, want only the team's issue %s", read.Issue, team)
	}
	r.handled(own)
	if queue.tracksOutsideIssue("SOURCE-102") {
		t.Fatal("the daemon's own change of the team's task sent it to look for the team's grants")
	}

	taken := r.publish(r.event(team, report.TaskChangedEvent, 1, busSession, map[string]any{"task": "needed"}))
	for range 4 {
		read := testwait.ReceiveWithin(t, taskCutoverObservation, "the source of the grant that the architect's take made",
			"the architect's change of the team's task must make the daemon find the grant", applied)
		if read.Issue != team {
			assertOutsideTaskQueueSnapshot(t, read, run)
			r.handled(taken)
			return
		}
	}
	t.Fatal("after the architect's take only the team's own issue was read")
}

func heardTakeTeam(t *testing.T) (*store.Store, store.SavedTaskTake) {
	t.Helper()
	st := heardTakeSlot(t)
	run, err := st.EnsureAdmittedTaskTeamRun(t.Context(), "LEGION", custodyTestIssue)
	if err != nil || run == "" {
		t.Fatalf("create the admitted task team: %q, %v", run, err)
	}
	return st, store.SavedTaskTake{Issue: firstReservationSource, Task: "default/build", TeamRun: run, ReadinessRevision: 7}
}

func heardTakeSlot(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	return st
}

func heardTakeTeamSnapshot(run string) dispatch.WorkflowSnapshot {
	team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision}
	grantTeamPlan(&team, run)
	return team
}

func heardTakeCounts(t *testing.T, st *store.Store, words string) (notices, takes, launches int) {
	t.Helper()
	err := st.Pool().QueryRow(t.Context(), `select
		(select count(*) from outbox where kind = $1 and issue = $2 and payload->>'body' like '%' || $3 || '%'),
		(select count(*) from task_take_requests where issue = $4 and attempt = $5::uuid and not refused),
		(select count(*) from task_agent_launches where issue = $4 and attempt = $5::uuid)`,
		string(record.OutboxKindRoleMessage), custodyTestIssue, words, firstReservationSource, custodyTestAttempt).Scan(&notices, &takes, &launches)
	if err != nil {
		t.Fatal(err)
	}
	return notices, takes, launches
}

// A take that the architect made in Dispatch while the project is paused is judged once and held:
// the architect hears once that it waits, and nothing starts. The notice may arrive twice, and the
// daemon may restart before the pause ends. After the pause the task starts once.
func TestATakeHeardTwiceAcrossAPauseAndARestartStartsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := heardTakeTeam(t)
	const waits = "The task starts when the pause ends."
	if _, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow}); err != nil {
		t.Fatal(err)
	}
	rig := func(check outsideTaskCapabilityCheck) *pacedLaunchRig {
		source := outsideBeforeReservationSnapshot(take, true)
		source.Repository = new(pacedLaunchRepo)
		p := runPacedLaunchRig(t, st, &source, take.Task, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
			return p.w.applyOutsideTasks(ctx, read, p.dispatch, nil)
		})
		team := heardTakeTeamSnapshot(take.TeamRun)
		p.dispatch.own = &team
		p.w.life, p.w.outsideTaskFits = t.Context(), check
		p.issue = firstReservationSource
		return p
	}

	var checks atomic.Int32
	before := rig(func(_ context.Context, issue string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		checks.Add(1)
		if issue != custodyTestIssue || task.Role != "implementer" || repo.String() != pacedLaunchRepo {
			t.Errorf("the daemon checked %s for %s on %s, want the implementer of %s on %s", task.Role, issue, repo, custodyTestIssue, pacedLaunchRepo)
		}
		return nil
	})
	before.deliverSettled()
	before.deliverSettled()
	if notices, takes, launches := heardTakeCounts(t, st, waits); checks.Load() != 1 || notices != 1 || takes != 1 || launches != 0 ||
		len(before.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("while paused the take heard twice made %d checks, %d notices that it waits, %d saved takes, %d launches and %d processes; want 1, 1, 1, 0, 0",
			checks.Load(), notices, takes, launches, len(before.rt.CallsOf("Spawn")))
	}

	if _, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: pauseOperator, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	after := rig(func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error {
		t.Error("the restarted daemon judged again a take that it had saved")
		return nil
	})
	after.deliverSettled()
	testwait.Eventually(t, "the held task to start after the pause", func() bool { return len(after.rt.CallsOf("Spawn")) > 0 })
	after.deliverSettled()
	notices, takes, launches := heardTakeCounts(t, st, waits)
	if spawned := len(after.rt.CallsOf("Spawn")); notices != 1 || takes != 1 || launches != 1 || spawned != 1 {
		t.Fatalf("after the pause and a restart, the take heard twice more made %d notices, %d saved takes, %d launches and %d processes; want 1 each",
			notices, takes, launches, spawned)
	}
	if launch := after.launch(); launch.Launch != 1 || launch.TeamRun != take.TeamRun {
		t.Fatalf("the launch = %+v, want launch 1 of team run %s", launch, take.TeamRun)
	}
}

// Dispatch gives the architect's first outside take a new team run where the team holds no attempt
// of its own issue, and the team's plan stands under that run. The daemon takes that run over for
// the team where the team has no custody, or where its own run holds only unanswered or refused
// takes of its own, which go with it: the task starts once under the take's run, the next take of
// the team's own tasks uses that run, and a second read starts nothing more.
func TestATakeUnderANewRunOfTheTeamTakesThatRunOverAndStartsOnce(t *testing.T) {
	t.Parallel()
	const newRun = "3a5c7e9b-2d4f-4a6b-8c0e-1f3a5c7e9b2d"
	for name, own := range map[string]func(*testing.T, *store.Store){
		"the team has no custody": nil,
		"the team's run holds an unanswered take of its own": func(t *testing.T, st *store.Store) {
			if _, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "default/plan", 3); err != nil {
				t.Fatal(err)
			}
		},
		"Dispatch refused the team's own take after the architect's take": func(t *testing.T, st *store.Store) {
			saved, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "default/plan", 3)
			if err == nil {
				err = st.RefuseTaskTake(t.Context(), saved)
			}
			if err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := heardTakeSlot(t)
			var old string
			if own != nil {
				var err error
				if old, err = st.EnsureAdmittedTaskTeamRun(ctx, "LEGION", custodyTestIssue); err != nil || old == "" {
					t.Fatalf("create the team's own run: %q, %v", old, err)
				}
				own(t, st)
			}
			take := store.SavedTaskTake{Issue: firstReservationSource, Task: "default/build", TeamRun: newRun, ReadinessRevision: 7}
			source := outsideBeforeReservationSnapshot(take, true)
			source.Repository = new(pacedLaunchRepo)
			p := runPacedLaunchRig(t, st, &source, take.Task, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
				return p.w.applyOutsideTasks(ctx, read, p.dispatch, nil)
			})
			team := heardTakeTeamSnapshot(newRun)
			p.dispatch.own = &team
			p.w.life = ctx
			p.w.outsideTaskFits = func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }
			p.issue = firstReservationSource
			p.deliverSettled()
			testwait.Eventually(t, "the task to start under the take's run", func() bool { return len(p.rt.CallsOf("Spawn")) > 0 })
			p.deliverSettled()
			_, takes, launches := heardTakeCounts(t, st, "The daemon gave the task back")
			if spawned := len(p.rt.CallsOf("Spawn")); takes != 1 || launches != 1 || spawned != 1 {
				t.Fatalf("the take under a new run made %d saved takes, %d launches and %d processes; want 1 each", takes, launches, spawned)
			}
			if launch := p.launch(); launch.Launch != 1 || launch.TeamRun != newRun {
				t.Fatalf("the launch = %+v, want launch 1 of team run %s", launch, newRun)
			}
			var stale int
			if err := st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where team_run::text = $1`, old).Scan(&stale); err != nil || stale != 0 {
				t.Fatalf("%d takes of the team's old run are left, %v; want none", stale, err)
			}
			next, err := st.ReserveTaskTake(ctx, custodyTestIssue, "default/review", 4)
			if err != nil || next.TeamRun != newRun {
				t.Fatalf("the team's next take of its own = %+v, %v; want it under run %s", next, err, newRun)
			}
		})
	}
}

// A task that the architect took and the daemon cannot start goes back open once, and the architect
// is told once why. That holds also where the team has no slot, and where Dispatch fails the first
// close and the daemon could start the task by the next read. A take that the daemon reads only after
// the team's run ended, or for a run that no team of the daemon holds, goes back open once with no
// notice, also where Dispatch fails the first close or the first open. The team keeps its own run
// where that run holds an attempt or an unanswered take of another issue, though its plan stands
// under the take's run.
func TestATakeTheDaemonCannotStartGoesBackOpenOnceAndIsToldOnce(t *testing.T) {
	t.Parallel()
	const image = "the worker pod lacks the image of implementer"
	for name, tc := range map[string]heardTakeGoesBack{
		"the worker pod lacks the role's image":          {lack: image},
		"the team holds no slot":                         {noSlot: true, lack: custodyTestIssue + " holds no slot of the project"},
		"the first close fails":                          {closeFailsFirst: true, lack: image},
		"the team's run ended":                           {teamEnded: true},
		"the team's run ended and the first close fails": {teamEnded: true, closeFailsFirst: true},
		"the team's run ended and the first open fails":  {teamEnded: true, openFailsFirst: true},
		"no team of the daemon holds the run":            {foreignRun: true},
		"no team holds the run and the first open fails": {foreignRun: true, openFailsFirst: true},
		"the team's own run holds an attempt":            {foreignRun: true, planUnderTake: true, ownRunWork: heardTakeOwnAttempt},
		"the team's own run holds an outside take":       {foreignRun: true, planUnderTake: true, ownRunWork: heardTakeOwnOutsideTake},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkHeardTakeGoesBack(t, tc)
		})
	}
}

type heardTakeGoesBack struct {
	noSlot, closeFailsFirst, openFailsFirst, teamEnded, foreignRun, planUnderTake bool
	lack                                                                          string
	ownRunWork                                                                    func(*testing.T, *store.Store, string)
}

func heardTakeOwnAttempt(t *testing.T, st *store.Store, _ string) {
	t.Helper()
	own, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "default/plan", 3)
	if err == nil {
		err = st.RecordTaskTake(t.Context(), own, "0e6f2a4c-8b1d-4e3f-a5c7-9d0b2e4f6a8c")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func heardTakeOwnOutsideTake(t *testing.T, st *store.Store, run string) {
	t.Helper()
	if _, err := st.ReserveOutsideTaskTake(t.Context(), custodyTestIssue, run, "OTHER-3", "default/check", 2,
		`{"team_issue":"LEGION-209","capability":{"repository":"example/project","role":"implementer"}}`); err != nil {
		t.Fatal(err)
	}
}

func checkHeardTakeGoesBack(t *testing.T, tc heardTakeGoesBack) {
	t.Helper()
	ctx := t.Context()
	st, take := heardTakeTeam(t)
	if tc.noSlot {
		if _, err := st.Pool().Exec(ctx, `delete from slots where issue = $1`, custodyTestIssue); err != nil {
			t.Fatal(err)
		}
	}
	held := take.TeamRun
	if tc.ownRunWork != nil {
		tc.ownRunWork(t, st, held)
	}
	if tc.foreignRun {
		take.TeamRun = "5d0c9a4e-3b7f-4c21-8e6a-9f1b2c3d4e5f"
	}
	team := heardTakeTeamSnapshot(held)
	if tc.planUnderTake {
		team = heardTakeTeamSnapshot(take.TeamRun)
	}
	team.Open = !tc.teamEnded
	var mu sync.Mutex
	var closed *dispatch.TaskRelease
	var closes, openTries, opens int
	snapshot := func() dispatch.WorkflowSnapshot {
		source := outsideBeforeReservationSnapshot(take, true)
		source.Repository = new(pacedLaunchRepo)
		if closed != nil {
			source.Tasks[0].ClosedAt, source.Tasks[0].ReleaseID = closed.ClosedAt, closed.ReleaseID
			if opens != 0 {
				source.Tasks[0].ClosedAt, source.Tasks[0].Attempt, source.Tasks[0].TeamRun = nil, "", ""
				source.Attempts[0].Current = false
			}
		}
		return source
	}
	path := "/api/v2/issues/" + take.Issue + "/tasks/" + take.Task + "/release/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + take.Issue + "/workflow":
			writeOutsideTaskTestJSON(t, w, snapshot())
		case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
			writeOutsideTaskTestJSON(t, w, team)
		case "POST " + path + "close":
			var request dispatch.TaskReleaseClose
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Attempt != custodyTestAttempt || request.TeamRun != take.TeamRun {
				t.Errorf("Close used the wrong grant: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			if closes++; tc.closeFailsFirst && closes == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if closed == nil {
				at := time.Now()
				closed = &dispatch.TaskRelease{Task: take.Task, ReleaseID: request.ReleaseID, ClosedAt: &at,
					Launches: []dispatch.TaskLaunchEnd{}, ScopeEndCensus: true}
			}
			writeOutsideTaskTestJSON(t, w, closed)
		case "POST " + path + "open":
			if openTries++; tc.openFailsFirst && openTries == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			opens++
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: closed.ReleaseID, Launches: []dispatch.TaskLaunchEnd{}})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	var checks atomic.Int32
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: time.Now, life: ctx,
		outsideTaskFits: func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error {
			if checks.Add(1) == 1 {
				return fmt.Errorf("%w: the worker pod lacks the image of implementer", api.ErrTaskTakeRefused)
			}
			return nil
		}}
	read := func() dispatch.WorkflowSnapshot {
		mu.Lock()
		defer mu.Unlock()
		return snapshot()
	}
	failsFirst := tc.closeFailsFirst || tc.openFailsFirst
	if err := work.applyOutsideTasks(ctx, read(), client, nil); err != nil && !failsFirst {
		t.Fatal(err)
	}
	for range 2 {
		if err := work.applyOutsideTasks(ctx, read(), client, nil); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	gotOpens := opens
	mu.Unlock()
	told := tc.lack != ""
	notices, takes, launches := heardTakeCounts(t, st, tc.lack+". The daemon gave the task back")
	if !told {
		notices, _, _ = heardTakeCounts(t, st, "The daemon gave the task back")
	}
	var released int
	if err := st.Pool().QueryRow(ctx, `select count(*) from task_outside_grants where issue = $1 and attempt = $2::uuid and release_id is not null`,
		take.Issue, custodyTestAttempt).Scan(&released); err != nil {
		t.Fatal(err)
	}
	wantChecks, wantNotices, wantReleased := int32(1), 1, 1
	if tc.noSlot || !told {
		wantChecks = 0
	}
	if !told {
		wantNotices = 0
	}
	if tc.foreignRun {
		wantReleased = 0
	}
	if gotOpens != 1 || notices != wantNotices || takes != 0 || launches != 0 || checks.Load() != wantChecks || released != wantReleased {
		t.Fatalf("the take the daemon cannot start made %d opens, %d notices naming %q, %d saved takes, %d launches, %d checks and %d saved releases; want 1, %d, 0, 0, %d and %d",
			gotOpens, notices, tc.lack, takes, launches, checks.Load(), released, wantNotices, wantChecks, wantReleased)
	}
	if custody, err := st.TaskTeamRun(ctx, custodyTestIssue); err != nil || custody != held {
		t.Fatalf("after the give back the team's custody = %q, %v; want its own run %s", custody, err, held)
	}
}

// The notice that a held task waits for the end of a pause goes out only with the saved take: where
// the take cannot be saved, the architect hears nothing.
func TestTheNoticeThatATakeWaitsGoesOutOnlyWithTheSavedTake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := heardTakeTeam(t)
	if _, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow}); err != nil {
		t.Fatal(err)
	}
	stale := take
	stale.TeamRun = "5d0c9a4e-3b7f-4c21-8e6a-9f1b2c3d4e5f"
	source := outsideBeforeReservationSnapshot(stale, true)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: time.Now, life: ctx}
	kept, err := work.receiveOutsideTask(ctx, nil, source, source.Tasks[0], source.Attempts[0], true, false)
	if !errors.Is(err, store.ErrTaskCustodyChanged) || kept {
		t.Fatalf("receiving a take of a run that the team no longer holds = %t, %v; want ErrTaskCustodyChanged", kept, err)
	}
	if notices, takes, _ := heardTakeCounts(t, st, "The task starts when the pause ends."); notices != 0 || takes != 0 {
		t.Fatalf("a take that could not be saved left %d notices that it waits and %d saved takes, want none", notices, takes)
	}
}
