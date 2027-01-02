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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAChildsOwnTeamTakesBackItsPlanTaskAfterAnOutsideTeamReleasesIt runs one story on the daemon and
// its controlled runtime against a scratch Dispatch. A root holds a child that a person made before
// any plan names it. An outside team takes the child's unheld plan task and releases it; the child's
// own team then races a second outside team for it, takes it back, selects and registers its plan,
// and keeps it across replayed releases, old holders' writes and a daemon restart. The steps run in
// story order on the same root, child, tasks and sessions.
func TestAChildsOwnTeamTakesBackItsPlanTaskAfterAnOutsideTeamReleasesIt(t *testing.T) {
	t.Parallel()
	s := newTakeBackRun(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"an outside team takes the unheld plan task of the child and releases it", s.outsideTakesAndReleases},
		{"the owning team takes its plan task back and one racer wins", s.ownerTakesBack},
		{"replayed releases and old holders change nothing", s.staleWritesChangeNothing},
		{"the owning team registers its plan once and only it writes", s.ownerRegistersOnce},
		{"a restart keeps the owning team working the child", s.restartKeepsTheOwner},
		{"no copy no second start and no refusal loop", s.noCopyNoLoop},
	} {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

const (
	takeBackWait      = 20 * time.Second
	takeBackPoll      = 50 * time.Millisecond
	takeBackIssueLock = int32(0x4F574E52)
	takeBackRefused   = "could not reconcile a task issue"
)

type takeBackTeam struct {
	name, issue, run, architect string
	attempt, release            string
}

type takeBackRun struct {
	r       *tasksRig
	client  *dispatch.HTTPClient
	db      *pgx.Conn
	other   string
	outside *http.Client
	gate    takeBackGate

	child     string
	title     string
	issues    int
	architect *stepClaimant
	worker    *stepClaimant

	first, second takeBackTeam
	secondWon     bool
	team, own     string
	plan          string
	artifact      string
	workAttempt   string
	workLaunch    uint64
	workFrom      int
	refusedAtTake int
}

type takeBackGate struct {
	mu     sync.Mutex
	issue  string
	closed chan struct{}
	reads  atomic.Int64
	held   atomic.Int64
}

func (g *takeBackGate) close(issue string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.issue, g.closed = issue, make(chan struct{})
}

func (g *takeBackGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed != nil {
		close(g.closed)
	}
	g.closed = nil
}

func (g *takeBackGate) wait(ctx context.Context, issue string) {
	g.mu.Lock()
	closed, watched := g.closed, g.issue
	g.mu.Unlock()
	if issue != watched || watched == "" {
		return
	}
	g.reads.Add(1)
	if closed == nil {
		return
	}
	g.held.Add(1)
	select {
	case <-closed:
	case <-ctx.Done():
	}
}

func newTakeBackRun(t *testing.T) *takeBackRun {
	t.Helper()
	s := &takeBackRun{}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		s.r = r
		r.tune = func(o *overrides) { o.beforeTaskSnapshot = s.gate.wait }
		s.other = "OT" + strings.ToUpper(randomSuffix(t)[:6])
		r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": s.other, "name": "Outside team"}, http.StatusCreated, nil)
		r.person(http.MethodPatch, "/api/v2/projects/"+s.other, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	})
	t.Cleanup(s.gate.open)
	s.client = client
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	s.db = db
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	cfg := config.Config{Project: s.other, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon of %s: %v", s.other, err)
	}
	s.outside = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	s.title = "The child made before any plan"
	child, _ := r.approvedIssueIn(s.title, r.key)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	s.child = child.Key
	s.issues = s.projectIssues(t)
	s.gate.mu.Lock()
	s.gate.issue = s.child
	s.gate.mu.Unlock()
	return s
}

func (s *takeBackRun) outsideTakesAndReleases(t *testing.T) {
	r := s.r
	s.first = s.newTeam(t, "the first outside team", "session-first-outside-architect")
	s.second = s.newTeam(t, "the second outside team", "session-second-outside-architect")
	before := s.view(t)
	if before.Plan != nil || before.PlanTask == nil || before.PlanTask.Attempt != "" || !before.PlanTask.Ready ||
		before.Parent == nil || before.Parent.Issue != r.key {
		t.Fatalf("%s is not unheld work under %s before the outside take: plan %+v, plan task %+v, parent %+v", s.child, r.key, before.Plan, before.PlanTask, before.Parent)
	}
	s.first.attempt = s.take(t, s.first, before.PlanTask.ReadinessRevision)

	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+s.child, map[string]any{"status": "todo"}); status != http.StatusOK {
		t.Fatalf("the person's todo of %s = %d %s, want 200", s.child, status, answerNote(answer))
	}
	s.architect = r.workerOf(s.child, claim.RoleArchitect)
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool { return s.view(t).Status == "in_progress" }) {
		t.Fatalf("%s is %s in Dispatch after its admission, want in_progress", s.child, s.view(t).Status)
	}
	held := s.view(t)
	if held.PlanTask == nil || held.PlanTask.Attempt != s.first.attempt || held.PlanTask.TeamRun != s.first.run || held.Plan != nil {
		t.Fatalf("the admission of %s changed the first outside team's grant %s: plan task %+v, plan %+v", s.child, s.first.attempt, held.PlanTask, held.Plan)
	}
	if rows := s.takeRows(t); len(rows) != 0 {
		t.Fatalf("the owning daemon asked for %s's plan task while the first outside team held it: %+v", s.child, rows)
	}
	if launches := s.workerLaunches(0); len(launches) != 0 {
		t.Fatalf("the owning daemon started work on %s while the first outside team held its plan task: %+v", s.child, launches)
	}

	s.gate.close(s.child)
	s.first.release = s.release(t, s.first)
	freed := s.view(t)
	if freed.PlanTask == nil || freed.PlanTask.Attempt != "" || freed.PlanTask.ReleaseID != s.first.release || !freed.PlanTask.Ready {
		t.Fatalf("the first outside team's release %s did not leave %s's plan task unheld and ready: %+v", s.first.release, s.child, freed.PlanTask)
	}
	if attempt, found := taskAttemptOf(freed, s.first.attempt); !found || attempt.Current || attempt.TeamIssue != s.first.issue || attempt.TeamRun != s.first.run {
		t.Fatalf("Dispatch does not keep the first outside team's released attempt %s of %s: %+v (found %t)", s.first.attempt, s.child, attempt, found)
	}
}

func (s *takeBackRun) ownerTakesBack(t *testing.T) {
	ctx := t.Context()
	lock, err := pgx.Connect(ctx, s.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = lock.Close(context.Background()) }()
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	end := func(commit bool) (err error) {
		once.Do(func() {
			if commit {
				err = tx.Commit(context.Background())
				return
			}
			err = tx.Rollback(context.Background())
		})
		return err
	}
	defer func() { _ = end(false) }()
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1::int, hashtext($2))`, takeBackIssueLock, "issue:"+s.child); err != nil {
		t.Fatalf("hold the issue lock of %s: %v", s.child, err)
	}
	waiting := func() int {
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = $1::int::oid and objid = hashtext($2)::oid`, takeBackIssueLock, "issue:"+s.child).Scan(&count); err != nil {
			t.Fatalf("read the waiters of the issue lock of %s: %v", s.child, err)
		}
		return count
	}
	revision := s.view(t).PlanTask.ReadinessRevision
	type answered struct {
		status int
		body   []byte
		err    error
	}
	rival := make(chan answered, 1)
	go func() {
		status, body, err := s.request(http.MethodPost, "/api/v2/issues/"+s.child+"/tasks/@plan/take", s.second.takeBody(revision))
		rival <- answered{status, body, err}
	}()
	if !testwait.Holds(takeBackWait, takeBackPoll, func() bool {
		select {
		case early := <-rival:
			t.Fatalf("UNKNOWN: the second outside team's take passed the held issue lock of %s: %d %s (%v)", s.child, early.status, answerNote(early.body), early.err)
		default:
		}
		return waiting() == 1
	}) {
		t.Fatalf("UNKNOWN: the second outside team's take of %s never waited on its issue lock", s.child)
	}

	s.gate.open()
	if !testwait.Holds(takeBackWait, takeBackPoll, func() bool {
		pending, _, _ := countTakeRows(s.takeRows(t))
		return pending == 1 && waiting() == 2
	}) {
		pending, granted, refused := countTakeRows(s.takeRows(t))
		view := s.view(t)
		if pending+granted+refused != 0 {
			t.Fatalf("UNKNOWN: the owning daemon saved %d unanswered, %d granted and %d refused takes of %s's plan task, with %d takes waiting on the issue lock, not one take in flight beside the rival's",
				pending, granted, refused, s.child, waiting())
		}
		all, conflicts := s.refusedReads(t)
		t.Fatalf("the owning team of %s sent Dispatch no take of its plan task within %s after the first outside team released it: Dispatch shows the plan task %+v, held by no attempt since release %s, and the daemon saved no take of it and logged %d refused reconciles of %s (%d of them conflicts); a child whose plan task another team took and released is never worked by its own team again",
			s.child, takeBackWait, view.PlanTask, s.first.release, all, s.child, conflicts)
	}
	if err := end(true); err != nil {
		t.Fatalf("UNKNOWN: the test could not end the issue lock of %s: %v", s.child, err)
	}
	var rivalAnswer answered
	select {
	case rivalAnswer = <-rival:
	case <-time.After(takeBackWait):
		t.Fatalf("the second outside team's take of %s got no answer after the issue lock ended", s.child)
	}
	if rivalAnswer.err != nil {
		t.Fatalf("send the second outside team's take of %s: %v", s.child, rivalAnswer.err)
	}
	var own takeBackRow
	if !testwait.Holds(takeBackWait, takeBackPoll, func() bool {
		rows := s.takeRows(t)
		if len(rows) != 1 || rows[0].attempt == "" && !rows[0].refused {
			return false
		}
		own = rows[0]
		return true
	}) {
		t.Fatalf("the owning daemon's raced take of %s's plan task got no answer: %+v", s.child, s.takeRows(t))
	}
	team, err := s.r.st.TaskTeamRun(ctx, s.child)
	if err != nil || team == "" || own.team != team {
		t.Fatalf("the owning daemon's take of %s was made for team run %s, its custody names %q (%v)", s.child, own.team, team, err)
	}
	s.team = team
	rivalWon := rivalAnswer.status == http.StatusOK
	ownWon := own.attempt != ""
	switch {
	case rivalWon && ownWon:
		t.Fatalf("exclusive ownership: both the owning team (attempt %s) and the second outside team (%s) took %s's released plan task", own.attempt, answerNote(rivalAnswer.body), s.child)
	case !rivalWon && !ownWon:
		t.Fatalf("exclusive ownership: neither racer took %s's released plan task: the outside take answered %d %s and the owning take was refused", s.child, rivalAnswer.status, answerNote(rivalAnswer.body))
	case ownWon && (rivalAnswer.status != http.StatusConflict || !strings.Contains(string(rivalAnswer.body), "held by team run "+team)):
		t.Fatalf("exclusive ownership: the owning team won %s's plan task, and the losing outside take answered %d %s, want 409 naming the holder's team run %s", s.child, rivalAnswer.status, answerNote(rivalAnswer.body), team)
	}
	raced := s.view(t)
	var current []string
	for _, attempt := range raced.Attempts {
		if attempt.TaskKey == "@plan" && attempt.Current {
			current = append(current, attempt.ID)
		}
	}
	winner := own.attempt
	if rivalWon {
		var grant struct {
			Attempt string `json:"attempt"`
			TeamRun string `json:"team_run"`
		}
		if err := json.Unmarshal(rivalAnswer.body, &grant); err != nil || grant.Attempt == "" || grant.TeamRun != s.second.run {
			t.Fatalf("the second outside team's winning take of %s answered %s (%v), want an attempt for its team run %s", s.child, answerNote(rivalAnswer.body), err, s.second.run)
		}
		winner, s.second.attempt, s.secondWon = grant.Attempt, grant.Attempt, true
	}
	if !slices.Equal(current, []string{winner}) || raced.PlanTask == nil || raced.PlanTask.Attempt != winner {
		t.Fatalf("exclusive ownership: after the race Dispatch holds %s's plan task as %+v with current attempts %v, want the winner's %s alone", s.child, raced.PlanTask, current, winner)
	}
	t.Logf("the race for %s's plan task: the owning team's take %s, the outside take %d", s.child, own.attempt, rivalAnswer.status)

	if s.secondWon {
		s.second.release = s.release(t, s.second)
	}
	var held dispatch.WorkflowSnapshot
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool {
		held = s.view(t)
		return held.PlanTask != nil && held.PlanTask.Attempt != "" && held.PlanTask.TeamRun == team
	}) {
		t.Fatalf("the owning team of %s holds no grant of its plan task within %s after the outside teams released it: %+v", s.child, takeBackWait, held.PlanTask)
	}
	s.own = held.PlanTask.Attempt
	s.requireHistory(t, held)
	pending, granted, refused := countTakeRows(s.takeRows(t))
	wantRefused := 0
	if s.secondWon {
		wantRefused = 1
	}
	if pending != 0 || granted != 1 || refused != wantRefused {
		t.Fatalf("the owning daemon saved %d unanswered, %d granted and %d refused takes of %s's plan task, want 0, 1 and %d: it took its plan task more than once",
			pending, granted, refused, s.child, wantRefused)
	}
	var planned dispatch.WorkflowSnapshot
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool {
		planned = s.view(t)
		return planned.Plan != nil
	}) {
		t.Fatalf("the owning team of %s selected no plan within %s under the plan task it took back: plan task %+v", s.child, takeBackWait, planned.PlanTask)
	}
	if planned.Plan.Source != "default" || planned.PlanTask == nil || planned.PlanTask.Attempt != s.own || planned.PlanTask.TeamRun != team {
		t.Fatalf("the first plan of %s after the take back is %+v under %+v, want the owning team's default plan under its attempt %s", s.child, planned.Plan, planned.PlanTask, s.own)
	}
	if plans := s.planNodes(t); plans != 1 {
		t.Fatalf("Dispatch holds %d plans of %s after the owning team's default selection, want 1", plans, s.child)
	}
	s.refusedAtTake, _ = s.refusedReads(t)
}

func (s *takeBackRun) requireHistory(t *testing.T, view dispatch.WorkflowSnapshot) {
	t.Helper()
	earlier := map[string]takeBackTeam{s.first.attempt: s.first}
	if s.secondWon {
		earlier[s.second.attempt] = s.second
	}
	var own []string
	for _, attempt := range view.Attempts {
		if attempt.TaskKey != "@plan" {
			continue
		}
		if team, found := earlier[attempt.ID]; found {
			if attempt.Current || attempt.TeamIssue != team.issue || attempt.TeamRun != team.run {
				t.Fatalf("Dispatch changed the attempt %s of %s on %s's plan task: %+v", attempt.ID, team.name, s.child, attempt)
			}
			delete(earlier, attempt.ID)
			continue
		}
		own = append(own, attempt.ID)
		if attempt.ID != s.own || !attempt.Current || attempt.TeamRun != s.team || attempt.TeamProject != s.r.cfg.Project ||
			attempt.TeamIssue != "" && attempt.TeamIssue != s.child {
			t.Fatalf("the plan task of %s holds attempt %+v beside the owning team's one grant %s", s.child, attempt, s.own)
		}
	}
	if len(earlier) != 0 || len(own) != 1 {
		t.Fatalf("Dispatch lost the earlier holders %v of %s's plan task, or the owning team holds attempts %v, want one", earlier, s.child, own)
	}
}

func (s *takeBackRun) staleWritesChangeNothing(t *testing.T) {
	before := s.facts(t)
	holders := []takeBackTeam{s.first}
	if s.secondWon {
		holders = append(holders, s.second)
	}
	for _, old := range holders {
		base := "/api/v2/issues/" + s.child + "/tasks/@plan/release/"
		status, body := s.send(t, http.MethodPost, base+"close", map[string]any{"team_run": old.run, "attempt": old.attempt})
		var closed struct {
			ID string `json:"release_id"`
		}
		_ = json.Unmarshal(body, &closed)
		if status >= 500 || status == http.StatusOK && closed.ID != old.release || status/100 == 2 && status != http.StatusOK {
			t.Fatalf("%s's replayed close of its old grant %s on %s answered %d %s, want a refusal or its own release %s", old.name, old.attempt, s.child, status, answerNote(body), old.release)
		}
		s.requireUnchanged(t, before, old.name+"'s replayed close")
		status, body = s.send(t, http.MethodPost, base+"open", map[string]any{"team_run": old.run, "release_id": old.release, "ended": []any{}})
		if status >= 500 {
			t.Fatalf("%s's replayed open of release %s on %s answered %d %s", old.name, old.release, s.child, status, answerNote(body))
		}
		s.requireUnchanged(t, before, old.name+"'s replayed open")
		plan := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}, "plan_attempt": old.attempt}
		status, body = s.send(t, http.MethodPut, "/api/v2/issues/"+s.child+"/plans/"+uuid.NewString(), plan)
		if status != http.StatusConflict || refusalCode(body) != "RUN_REPORT_CONFLICT" {
			t.Fatalf("%s writes a plan of %s on its old grant %s: %d %s, want 409 RUN_REPORT_CONFLICT", old.name, s.child, old.attempt, status, answerNote(body))
		}
		s.requireUnchanged(t, before, old.name+"'s plan write on its old grant")
		status, body = s.send(t, http.MethodPost, "/api/v2/issues/"+s.child+"/tasks/@plan/take", old.takeBody(s.view(t).PlanTask.ReadinessRevision))
		if status != http.StatusConflict || !strings.Contains(string(body), "held by team run "+s.team) {
			t.Fatalf("%s takes %s's plan task again: %d %s, want 409 naming the owning team run %s", old.name, s.child, status, answerNote(body), s.team)
		}
		s.requireUnchanged(t, before, old.name+"'s take again")
	}
	if !s.secondWon {
		plan := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
		status, body := s.send(t, http.MethodPut, "/api/v2/issues/"+s.child+"/plans/"+uuid.NewString(), plan)
		if status != http.StatusConflict && status != http.StatusForbidden {
			t.Fatalf("the losing racer writes a plan of %s with no grant: %d %s, want a refusal", s.child, status, answerNote(body))
		}
		s.requireUnchanged(t, before, "the losing racer's plan write")
	}
}

func (s *takeBackRun) ownerRegistersOnce(t *testing.T) {
	r := s.r
	s.artifact = r.documentOf(s.child, "plan.md", ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nMake the change the child asks for.\n:::\n")
	from := len(r.rt.Calls())
	status, body := s.register(t)
	if status != http.StatusOK {
		t.Fatalf("%s's own architect registers its plan under the plan task its team took back: %d %s, want 200", s.child, status, body)
	}
	view := s.view(t)
	if view.Plan == nil || view.Plan.Source != "owner" || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != s.artifact ||
		view.Plan.Version == nil || *view.Plan.Version != 1 || view.PlanTask == nil || view.PlanTask.Attempt != s.own || view.PlanTask.TeamRun != s.team {
		t.Fatalf("%s's selected plan after its architect's registration is %+v under %+v, want the owner's plan %s version 1 under attempt %s", s.child, view.Plan, view.PlanTask, s.artifact, s.own)
	}
	s.plan = view.Plan.ID
	if plans := s.planNodes(t); plans != 2 {
		t.Fatalf("Dispatch holds %d plans of %s after its architect's one registration, want the default plan and the owner's", plans, s.child)
	}
	old := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}, "plan_attempt": s.first.attempt}
	if status, body := s.send(t, http.MethodPut, "/api/v2/issues/"+s.child+"/plans/"+uuid.NewString(), old); status != http.StatusConflict {
		t.Fatalf("the first outside team writes over the owner's plan of %s on its old grant: %d %s, want 409", s.child, status, answerNote(body))
	}
	if after := s.view(t); after.Plan == nil || after.Plan.ID != s.plan {
		t.Fatalf("a write of the first outside team moved %s's plan from %s to %+v", s.child, s.plan, after.Plan)
	}

	var work dispatch.WorkflowTaskSlot
	var spec runtime.SpawnSpec
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool {
		view := s.view(t)
		for _, slot := range view.Tasks {
			if slot.ID == "work" && slot.Attempt != "" && slot.TeamRun == s.team {
				work = slot
			}
		}
		launches := s.workerLaunches(from)
		if work.Attempt == "" || len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1].Spec
		return true
	}) {
		t.Fatalf("the owning team of %s does not work the task of its registered plan within %s: task %+v, launches %d", s.child, takeBackWait, work, len(s.workerLaunches(from)))
	}
	s.workAttempt, s.workFrom = work.Attempt, from
	s.worker = r.agentOf(spec)
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool {
		attempt, found := taskAttemptOf(s.view(t), s.workAttempt)
		for _, launch := range attempt.Launches {
			if found && launch.Session == s.worker.session && launch.EndedAt == nil {
				s.workLaunch = launch.Number
			}
		}
		return s.workLaunch != 0
	}) {
		t.Fatalf("Dispatch shows no open launch of %s's task attempt %s on the worker's session %s", s.child, s.workAttempt, s.worker.session)
	}
}

func (s *takeBackRun) restartKeepsTheOwner(t *testing.T) {
	r := s.r
	rows := s.takeRows(t)
	before := s.facts(t)
	reads := s.gate.reads.Load()
	r.restartAttestation()
	if !testwait.Holds(takeBackWait, takeBackPoll, func() bool { return s.gate.reads.Load() > reads }) {
		t.Fatalf("UNKNOWN: the restarted daemon did not read %s within %s", s.child, takeBackWait)
	}
	status, body := s.register(t)
	if status != http.StatusOK {
		t.Fatalf("%s's own architect registers its plan again after the restart: %d %s, want 200: the restart lost the owning team's plan task", s.child, status, body)
	}
	var brief bool
	if !testwait.Holds(takeBackWait, 100*time.Millisecond, func() bool {
		select {
		case <-s.worker.prompts:
			brief = true
		default:
		}
		return brief
	}) {
		t.Fatalf("the worker of %s's task got no brief from the restarted daemon within %s", s.child, takeBackWait)
	}
	after := s.facts(t)
	if after != before {
		t.Fatalf("the restart changed the owning team's hold of %s's plan task: %+v, was %+v", s.child, after, before)
	}
	if now := s.takeRows(t); !slices.Equal(now, rows) {
		t.Fatalf("the restarted daemon took %s's plan task again: its takes are %+v, were %+v", s.child, now, rows)
	}
	if plans := s.planNodes(t); plans != 2 {
		t.Fatalf("Dispatch holds %d plans of %s after the restart and the repeated registration, want 2", plans, s.child)
	}
	view := s.view(t)
	attempt, found := taskAttemptOf(view, s.workAttempt)
	var open []uint64
	for _, launch := range attempt.Launches {
		if launch.EndedAt == nil {
			open = append(open, launch.Number)
		}
	}
	if !found || !attempt.Current || attempt.TeamRun != s.team || !slices.Equal(open, []uint64{s.workLaunch}) {
		t.Fatalf("after the restart %s's task attempt %s is %+v with open launches %v, want it current on the owning team run %s with its one launch %d", s.child, s.workAttempt, attempt, open, s.team, s.workLaunch)
	}
}

func (s *takeBackRun) noCopyNoLoop(t *testing.T) {
	if issues := s.projectIssues(t); issues != s.issues {
		t.Fatalf("the project %s holds %d issues, %d before the story: the take back copied an issue", s.r.cfg.Project, issues, s.issues)
	}
	var titled int
	if err := s.db.QueryRow(t.Context(), `select count(*) from issues where title = $1`, s.title).Scan(&titled); err != nil {
		t.Fatal(err)
	}
	view := s.view(t)
	if titled != 1 || view.Issue != s.child || view.Parent == nil || view.Parent.Issue != s.r.key {
		t.Fatalf("Dispatch holds %d issues titled %q, and %s stands under %+v, want the one child under %s", titled, s.title, s.child, view.Parent, s.r.key)
	}
	architect := s.r.tokenOf(s.child, claim.RoleArchitect)
	if launches := launchesSince(s.r.rt, architect, 0); len(launches) != 1 {
		t.Fatalf("the daemon launched %s's architect %d times, want once", s.child, len(launches))
	}
	if launches := launchesSince(s.r.rt, s.worker.token, s.workFrom); len(launches) != 1 {
		t.Fatalf("the daemon launched the worker of %s's task %d times after its architect's registration, want once", s.child, len(launches))
	}
	if attempt, found := taskAttemptOf(view, s.workAttempt); !found || len(attempt.Launches) != 1 {
		t.Fatalf("Dispatch holds the launches %+v of %s's task attempt %s, want one", attempt.Launches, s.child, s.workAttempt)
	}
	for _, slot := range view.Tasks {
		var current int
		for _, attempt := range view.Attempts {
			if attempt.TaskKey == slot.Key && attempt.Current {
				current++
			}
		}
		if current > 1 {
			t.Fatalf("the task %s of %s holds %d current attempts, want at most one", slot.ID, s.child, current)
		}
	}
	all, conflicts := s.refusedReads(t)
	if !testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		now, _ := s.refusedReads(t)
		return now != all
	}) && all == s.refusedAtTake {
		t.Logf("the daemon logged %d refused reconciles of %s, %d of them conflicts, none after the take back", all, s.child, conflicts)
		return
	}
	now, conflictsNow := s.refusedReads(t)
	t.Fatalf("the reconcile of %s kept failing after the owning team took its plan task back: %d refused reconciles at the take back, %d later and %d now (%d conflicts); it retries with no end",
		s.child, s.refusedAtTake, all, now, conflictsNow)
}

type takeBackFacts struct {
	attempt, team, release string
	ready, closed          bool
	plan                   string
	planAttempts           string
}

func (s *takeBackRun) facts(t *testing.T) takeBackFacts {
	t.Helper()
	view := s.view(t)
	var facts takeBackFacts
	if slot := view.PlanTask; slot != nil {
		facts.attempt, facts.team, facts.release, facts.ready, facts.closed = slot.Attempt, slot.TeamRun, slot.ReleaseID, slot.Ready, slot.ClosedAt != nil
	}
	if view.Plan != nil {
		facts.plan = view.Plan.ID
	}
	var attempts []string
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == "@plan" {
			attempts = append(attempts, fmt.Sprintf("%s:%t:%s:%s", attempt.ID, attempt.Current, attempt.TeamRun, attempt.TeamIssue))
		}
	}
	slices.Sort(attempts)
	facts.planAttempts = strings.Join(attempts, " ")
	return facts
}

func (s *takeBackRun) requireUnchanged(t *testing.T, before takeBackFacts, what string) {
	t.Helper()
	if after := s.facts(t); after != before {
		t.Fatalf("%s changed %s's plan task: %+v, was %+v", what, s.child, after, before)
	}
}

type takeBackRow struct {
	team, attempt string
	revision      int64
	refused       bool
}

func (s *takeBackRun) takeRows(t *testing.T) []takeBackRow {
	t.Helper()
	rows, err := s.r.st.Pool().Query(t.Context(), `select team_run::text, coalesce(attempt::text, ''), readiness_revision, refused
		from task_take_requests where issue = $1 and task_key = '@plan' order by reserved_outbox_row, request_id`, s.child)
	if err != nil {
		t.Fatalf("read the daemon's takes of %s's plan task: %v", s.child, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (takeBackRow, error) {
		var got takeBackRow
		err := row.Scan(&got.team, &got.attempt, &got.revision, &got.refused)
		return got, err
	})
	if err != nil {
		t.Fatalf("read the daemon's takes of %s's plan task: %v", s.child, err)
	}
	return read
}

func countTakeRows(rows []takeBackRow) (pending, granted, refused int) {
	for _, row := range rows {
		switch {
		case row.refused:
			refused++
		case row.attempt != "":
			granted++
		default:
			pending++
		}
	}
	return pending, granted, refused
}

func (s *takeBackRun) refusedReads(t *testing.T) (all, conflicts int) {
	t.Helper()
	for _, line := range loggedLines(t, s.r.logs.String(), takeBackRefused) {
		if line["issue"] != s.child {
			continue
		}
		all++
		if text := fmt.Sprint(line["error"]); strings.Contains(text, "RUN_REPORT_CONFLICT") || strings.Contains(text, "PLAN_REFUSED") {
			conflicts++
		}
	}
	return all, conflicts
}

func (s *takeBackRun) workerLaunches(from int) []fake.Call {
	var launches []fake.Call
	for _, call := range s.r.rt.Calls()[from:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == s.child && call.Spec.Role != claim.RoleArchitect {
			launches = append(launches, call)
		}
	}
	return launches
}

func (s *takeBackRun) planNodes(t *testing.T) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(t.Context(), `select count(*) from workflow_nodes n
		join workflow_tuples m on m.from_kind = n.kind and m.from_id = n.id
		where n.kind = 'plan' and m.to_kind = 'issue' and m.kind = 'part_of' and m.asserted and m.to_id = $1`, s.child).Scan(&count); err != nil {
		t.Fatalf("count the plans of %s: %v", s.child, err)
	}
	return count
}

func (s *takeBackRun) projectIssues(t *testing.T) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(t.Context(), `select count(*) from issues where project_key = $1`, s.r.cfg.Project).Scan(&count); err != nil {
		t.Fatalf("count the issues of %s: %v", s.r.cfg.Project, err)
	}
	return count
}

func (s *takeBackRun) view(t *testing.T) dispatch.WorkflowSnapshot {
	t.Helper()
	return readTypedPlan(t, s.client, s.child)
}

func (s *takeBackRun) register(t *testing.T) (int, string) {
	t.Helper()
	status, body := s.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: s.architect.grant(), Issue: s.child, ArtifactID: s.artifact, Version: 1}, false)
	return status, string(body)
}

func (s *takeBackRun) person(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, &http.Client{Timeout: 10 * time.Second}, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("X-Dispatch-User", "step-records")
	})
}

func (s *takeBackRun) newTeam(t *testing.T, name, architect string) takeBackTeam {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	status, answer := s.person(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": s.other, "title": "Work of " + name, "spec": "The team's own work.\n"})
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		t.Fatalf("create the issue of %s in %s: %d %s", name, s.other, status, answerNote(answer))
	}
	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}); status != http.StatusOK {
		t.Fatalf("start the issue of %s: %d %s", name, status, answerNote(answer))
	}
	if status, answer := s.send(t, http.MethodPut, "/api/v2/issues/"+created.Key+"/role-holder-session-set",
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect}}}); status != http.StatusOK {
		t.Fatalf("publish the architect of %s: %d %s", name, status, answerNote(answer))
	}
	return takeBackTeam{name: name, issue: created.Key, run: uuid.NewString(), architect: architect}
}

func (team takeBackTeam) takeBody(revision int64) map[string]any {
	return map[string]any{"team_run": team.run, "request_id": uuid.NewString(), "readiness_revision": revision, "team_issue": team.issue,
		"architect_session": team.architect, "capability": map[string]string{"repository": liveRepo, "role": "planner"}}
}

func (s *takeBackRun) take(t *testing.T, team takeBackTeam, revision int64) string {
	t.Helper()
	status, answer := s.send(t, http.MethodPost, "/api/v2/issues/"+s.child+"/tasks/@plan/take", team.takeBody(revision))
	var grant struct {
		Attempt string `json:"attempt"`
		TeamRun string `json:"team_run"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &grant) != nil || grant.Attempt == "" || grant.TeamRun != team.run {
		t.Fatalf("%s takes the unheld plan task of %s: %d %s, want 200 with an attempt for its team run %s", team.name, s.child, status, answerNote(answer), team.run)
	}
	return grant.Attempt
}

func (s *takeBackRun) release(t *testing.T, team takeBackTeam) string {
	t.Helper()
	base := "/api/v2/issues/" + s.child + "/tasks/@plan/release/"
	status, answer := s.send(t, http.MethodPost, base+"close", map[string]any{"team_run": team.run, "attempt": team.attempt})
	var closed struct {
		ID string `json:"release_id"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &closed) != nil || closed.ID == "" {
		t.Fatalf("%s closes its grant %s of %s's plan task: %d %s, want 200 with a release", team.name, team.attempt, s.child, status, answerNote(answer))
	}
	if status, answer := s.send(t, http.MethodPost, base+"open", map[string]any{"team_run": team.run, "release_id": closed.ID, "ended": []any{}}); status != http.StatusOK {
		t.Fatalf("%s opens its release %s of %s's plan task: %d %s, want 200", team.name, closed.ID, s.child, status, answerNote(answer))
	}
	return closed.ID
}

func (s *takeBackRun) request(method, path string, body any) (int, []byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequest(method, s.r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.outside.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

func (s *takeBackRun) send(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	status, answer, err := s.request(method, path, body)
	if err != nil {
		t.Fatalf("%s %s as the daemon of %s: %v", method, path, s.other, err)
	}
	return status, answer
}
