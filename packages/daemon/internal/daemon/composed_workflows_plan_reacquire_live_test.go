//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reacquiredTake struct {
	index    int
	status   int
	code     string
	inFlight bool
}

type reacquiredPlan struct {
	outside       composedTeam
	rival         composedTeam
	owner         composedTeam
	child         scratchIssue
	issues        int
	admittedAt    int
	rivalTakeAt   int
	rivalWon      bool
	outsideFreed  string
	rivalFreed    string
	retakenPlan   string
	defaultPlanID string
	oldWrites     [2]int
}

func composedPlanReacquire(t *testing.T) {
	f := newComposedOutside(t, "plan-reacquire")
	got := f.reacquireAfterOutsideRelease()
	f.replaysChangeNothing(got)
	artifact := f.publishPlan("owner-publishes", got.owner, got.child.Key,
		":::plan_task{#work role=\"implementer\" merges=\"false\"}\nPerform the work.\n:::\n\n"+
			composedCheckMarkdown(got.child.Key, "work-check", "work"))
	got.oldWrites = f.oldPlanWritesChangeNothing(got, artifact)
	f.requireDaemonPlanSelection("owner-registers", got.owner, got.child.Key, artifact)
	registered := f.home.basisWorkflow(got.child.Key)
	if registered.Plan == nil || registered.Plan.Source != "owner" || registered.Plan.ArtifactID == nil ||
		*registered.Plan.ArtifactID != artifact || registered.Plan.Version == nil || *registered.Plan.Version != 1 {
		t.Fatalf("the owning team's architect did not select its published plan: %+v", registered.Plan)
	}
	restartMark := f.proxy.count()
	f.home.restart()
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return len(f.planTakesAt(got.child.Key, restartMark)) != 0 }) {
		t.Fatalf("the restarted owning daemon took its held plan task again: %+v", f.planTakesAt(got.child.Key, restartMark))
	}
	f.requireDaemonPlanSelection("owner-registers-again", got.owner, got.child.Key, artifact)
	after := f.home.basisWorkflow(got.child.Key)
	if after.PlanTask == nil || after.PlanTask.Attempt != got.retakenPlan || after.PlanTask.TeamRun != got.owner.run ||
		after.Plan == nil || after.Plan.ID != registered.Plan.ID || after.Plan.Version == nil || *after.Plan.Version != 1 {
		t.Fatalf("the restart and the replayed registration changed the plan grant or the selected plan: %+v %+v", after.PlanTask, after.Plan)
	}
	f.ownerTookOnce(got)
	composedCapture(t, f.name+"-complete.json", map[string]any{
		"case": f.name, "complete": true, "issue": got.child.Key, "owner_run": got.owner.run, "retaken_plan": got.retakenPlan,
		"outside_attempt": got.outside.attempt, "rival_attempt": got.rival.attempt, "rival_won_race": got.rivalWon,
		"default_plan": got.defaultPlanID, "registered_plan": registered.Plan.ID,
	})
}

func (f *composedOutside) reacquireAfterOutsideRelease() reacquiredPlan {
	t := f.t
	f.sourceApp(f.home, f.other)
	f.home.boot()
	f.other.boot()
	got := reacquiredPlan{
		outside: f.team(f.other, "Outside team that takes the child's plan task"),
		rival:   f.team(f.other, "Second outside team that races for the released plan task"),
	}
	f.other.d.stop()
	parent := f.issue(f.home, "Parent of the owned child", "backlog", "")
	got.child = f.issue(f.home, "Owned child whose plan task another team takes and releases", "backlog", parent.Key)
	composedCapture(t, f.name+"-approved-spec-"+got.child.Key+".json", f.home.approve(got.child.PrimaryArtifactID))
	got.issues = f.projectIssues(f.home.cfg.Project)
	unheld := f.home.basisWorkflow(got.child.Key)
	if unheld.Plan != nil || unheld.PlanTask == nil || !unheld.PlanTask.Ready || unheld.PlanTask.Attempt != "" {
		t.Fatalf("the original child does not show one unheld plan task: %+v", unheld.PlanTask)
	}
	got.outside.attempt = f.takeFor("outside-takes-plan", got.outside, got.child.Key, composedPlanTask, composedSourceRepo, "planner",
		unheld.PlanTask.ReadinessRevision, http.StatusOK).Attempt
	f.sourceUnchanged(got.child)
	got.admittedAt = f.proxy.count()
	f.home.addLabel(got.child.Key, asPerson, "legion")
	f.home.admit(got.child.Key)
	f.home.ready(got.child.Key)
	run, err := openOutboxStore(t, f.home.pool).EnsureAdmittedTaskTeamRun(t.Context(), f.home.cfg.Project, got.child.Key)
	if err != nil || run == "" {
		t.Fatalf("UNKNOWN: the admitted child %s has no team run of its own daemon: %v", got.child.Key, err)
	}
	got.owner = composedTeam{rig: f.home, issue: got.child.Key, run: run, architectSession: f.home.architects[got.child.Key].session}
	if got.owner.architectSession == "" {
		t.Fatalf("UNKNOWN: no architect session was observed for %s", got.child.Key)
	}
	if held := f.home.basisWorkflow(got.child.Key).PlanTask; held == nil || held.Attempt != got.outside.attempt {
		t.Fatalf("the admission of the child changed the outside team's plan grant: %+v", held)
	}
	f.home.d.stop()
	got.outsideFreed = f.releaseHeldPlan("outside-releases", got.outside, got.child.Key)
	freed := f.home.basisWorkflow(got.child.Key)
	if freed.PlanTask == nil || freed.PlanTask.Attempt != "" || freed.PlanTask.ReleaseID != got.outsideFreed || !freed.PlanTask.Ready {
		t.Fatalf("the outside team's release did not leave the plan task unheld: %+v", freed.PlanTask)
	}
	got.rivalWon, got.rivalTakeAt = f.raceOwnerForReleasedPlan(got.child.Key, freed.PlanTask.ReadinessRevision, &got.rival)
	f.noWorker(f.home, got.child.Key, "the owning daemon started work before it held the plan task")
	if got.rivalWon {
		got.rivalFreed = f.releaseHeldPlan("rival-releases", got.rival, got.child.Key)
	}
	var retaken dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the owning team to hold its plan task again after the other team released it", func() bool {
		retaken = f.home.basisWorkflow(got.child.Key)
		return retaken.PlanTask != nil && retaken.PlanTask.Attempt != "" && retaken.PlanTask.TeamRun == run
	})
	got.retakenPlan, got.owner.attempt = retaken.PlanTask.Attempt, retaken.PlanTask.Attempt
	if got.retakenPlan == got.outside.attempt || got.retakenPlan == got.rival.attempt {
		t.Fatalf("the owning team holds an earlier holder's attempt %s", got.retakenPlan)
	}
	f.historyKept(retaken, got)
	var planned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the owning team to select its default plan under the plan task it holds", func() bool {
		planned = f.home.basisWorkflow(got.child.Key)
		return planned.Plan != nil
	})
	if planned.Plan.Source != "default" || planned.PlanTask == nil || planned.PlanTask.Attempt != got.retakenPlan {
		t.Fatalf("the owning team's first plan is not its default under its own grant: %+v %+v", planned.Plan, planned.PlanTask)
	}
	got.defaultPlanID = planned.Plan.ID
	composedCapture(t, f.name+"-retaken.json", planned)
	return got
}

func (f *composedOutside) raceOwnerForReleasedPlan(issue string, revision int64, rival *composedTeam) (bool, int) {
	t := f.t
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ended sync.Once
	var backstopped atomic.Bool
	endLock := func(commit, backstop bool) (err error) {
		ended.Do(func() {
			backstopped.Store(backstop)
			if commit {
				err = lock.Commit(context.Background())
				return
			}
			err = lock.Rollback(context.Background())
		})
		return err
	}
	defer func() { _ = endLock(false, false) }()
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, "issue:"+issue); err != nil {
		t.Fatal(err)
	}
	backstop := time.AfterFunc(30*time.Second, func() { _ = endLock(false, true) })
	defer backstop.Stop()
	waiting := func() int {
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = x'4F574E52'::int::oid and objid = hashtext($1)::oid`, "issue:"+issue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	mark := f.proxy.count()
	body, err := json.Marshal(rival.takeOf(issue, composedSourceRepo, "planner", revision))
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.origin+composedTakePath(issue, composedPlanTask), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	answer := make(chan composedPlanResponse, 1)
	go (composedPlanWrite{request: request, client: f.clients[rival.rig]}).send(answer)
	rivalAt := -1
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the rival's take of the released plan task to wait on the issue lock", func() bool {
		select {
		case early := <-answer:
			t.Fatalf("the rival's take passed the held issue lock: HTTP %d %s (%v)", early.status, early.body, early.err)
		default:
		}
		takes := f.planTakesAt(issue, mark)
		if len(takes) != 1 || !takes[0].inFlight || waiting() != 1 {
			return false
		}
		rivalAt = takes[0].index
		return true
	})
	f.home.restart()
	var sent reacquiredTake
	testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the owning team's daemon to ask Dispatch for its released plan task behind the rival's waiting take", func() bool {
		if backstopped.Load() {
			t.Fatal("UNKNOWN: the issue lock ended at its backstop before the owning daemon's take reached Dispatch")
		}
		for _, take := range f.planTakesAt(issue, rivalAt+1) {
			if take.inFlight && waiting() >= 2 {
				sent = take
				return true
			}
		}
		return false
	})
	if err := endLock(true, false); err != nil || backstopped.Load() {
		t.Fatalf("UNKNOWN: the test could not end the issue lock itself: %v", err)
	}
	rivalAnswer := testwait.Receive(t, "the rival's take to finish", answer)
	composedCapture(t, f.name+"-race-rival.json", map[string]any{"status": rivalAnswer.status, "body": string(rivalAnswer.body)})
	if rivalAnswer.err != nil {
		t.Fatal(rivalAnswer.err)
	}
	var landed reacquiredTake
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the owning daemon's raced take to get its answer", func() bool {
		for _, take := range f.planTakesAt(issue, sent.index) {
			if take.index == sent.index && !take.inFlight {
				landed = take
				return true
			}
		}
		return false
	})
	composedCapture(t, f.name+"-race-owner.json", map[string]any{"status": landed.status, "code": landed.code, "order": []int{rivalAt, sent.index}})
	rivalWon := rivalAnswer.status == http.StatusOK
	switch {
	case rivalWon && landed.status == http.StatusConflict:
		rival.attempt = f.grantOf(composedPlanTask, *rival, rivalAnswer.body).Attempt
		if held := f.home.basisWorkflow(issue).PlanTask; held == nil || held.Attempt != rival.attempt {
			t.Fatalf("Dispatch shows %+v after the race, want the rival's grant %s", held, rival.attempt)
		}
		if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return len(f.planTakesAt(issue, sent.index+1)) != 0 }) {
			t.Fatalf("the owning daemon repeated its refused take: %+v", f.planTakesAt(issue, sent.index+1))
		}
	case !rivalWon && rivalAnswer.status == http.StatusConflict && landed.status == http.StatusOK:
		t.Logf("the owning daemon's take won the race although the rival's take waited first on the issue lock")
	default:
		t.Fatalf("exclusive-ownership: the rival's take answered HTTP %d %s and the owning daemon's HTTP %d %s; want one grant and one refusal",
			rivalAnswer.status, rivalAnswer.body, landed.status, landed.code)
	}
	return rivalWon, rivalAt
}

func (f *composedOutside) historyKept(current dispatch.WorkflowSnapshot, got reacquiredPlan) {
	f.t.Helper()
	earlier := map[string]string{got.outside.attempt: got.outside.issue}
	if got.rivalWon {
		earlier[got.rival.attempt] = got.rival.issue
	}
	own := 0
	for _, attempt := range current.Attempts {
		if attempt.TaskKey != composedPlanTask {
			continue
		}
		if team, ok := earlier[attempt.ID]; ok {
			if attempt.Current || attempt.TeamIssue != team {
				f.t.Fatalf("the earlier holder's attempt %s is current or lost its team: %+v", attempt.ID, attempt)
			}
			delete(earlier, attempt.ID)
			continue
		}
		if attempt.TeamIssue == "" || attempt.TeamIssue == current.Issue {
			own++
			if attempt.ID != got.retakenPlan || !attempt.Current || attempt.TeamRun != got.owner.run {
				f.t.Fatalf("the owning team has another plan attempt than its one current take %s: %+v", got.retakenPlan, attempt)
			}
		}
	}
	if len(earlier) != 0 || own != 1 {
		f.t.Fatalf("Dispatch lost the earlier holders %v, or the owning team holds %d plan attempts, want 1", earlier, own)
	}
	composedCapture(f.t, f.name+"-history.json", current.Attempts)
}

func (f *composedOutside) replaysChangeNothing(got reacquiredPlan) {
	f.t.Helper()
	f.replayPlanRelease("outside-replays-release", got.outside, got.child.Key, got.outsideFreed)
	if got.rivalWon {
		f.replayPlanRelease("rival-replays-release", got.rival, got.child.Key, got.rivalFreed)
	}
	held := f.home.basisWorkflow(got.child.Key)
	if held.PlanTask == nil || held.PlanTask.Attempt != got.retakenPlan || held.PlanTask.TeamRun != got.owner.run ||
		held.PlanTask.ClosedAt != nil || held.PlanTask.Ready || held.Plan == nil || held.Plan.ID != got.defaultPlanID {
		f.t.Fatalf("a replayed release changed the owning team's plan grant or plan: %+v %+v", held.PlanTask, held.Plan)
	}
	f.historyKept(held, got)
}

func (f *composedOutside) oldPlanWritesChangeNothing(got reacquiredPlan, artifact string) [2]int {
	f.t.Helper()
	plan := func() map[string]any {
		return composedPlanBody("owner", artifact, 1, composedOutsideTask("work"), composedCheckingTask("work-check", "work"))
	}
	from := f.proxy.count()
	f.selectAs("outside-old-write", got.outside, got.child.Key, uuid.NewString(), plan(), http.StatusConflict)
	if got.rivalWon {
		f.selectAs("rival-old-write", got.rival, got.child.Key, uuid.NewString(), plan(), http.StatusConflict)
	}
	to := f.proxy.count()
	held := f.home.basisWorkflow(got.child.Key)
	if held.Plan == nil || held.Plan.ID != got.defaultPlanID || held.PlanTask == nil || held.PlanTask.Attempt != got.retakenPlan {
		f.t.Fatalf("an earlier holder's plan write changed the selected plan or the grant: %+v %+v", held.Plan, held.PlanTask)
	}
	return [2]int{from, to}
}

func (f *composedOutside) ownerTookOnce(got reacquiredPlan) {
	t := f.t
	var statuses []int
	for _, take := range f.planTakesAt(got.child.Key, got.admittedAt) {
		if take.index != got.rivalTakeAt {
			statuses = append(statuses, take.status)
		}
	}
	want := []int{http.StatusOK}
	if got.rivalWon {
		want = []int{http.StatusConflict, http.StatusOK}
	}
	if !slices.Equal(statuses, want) {
		t.Fatalf("the owning daemon's takes of its plan task answered %v, want %v", statuses, want)
	}
	stale := 0
	for index, write := range f.planWritesAt(got.child.Key, got.admittedAt) {
		switch {
		case index >= got.oldWrites[0] && index < got.oldWrites[1] && write.Status == http.StatusConflict:
			stale++
		case write.Status != 0 && write.Status/100 != 2:
			t.Fatalf("the owning daemon's plan write was refused: %+v", write)
		}
	}
	if earlier := len(want); stale != earlier {
		t.Fatalf("Dispatch refused %d earlier holders' plan writes, want one for each of the %d earlier holders", stale, earlier)
	}
	var pending, recorded, refused int
	if err := f.home.pool.QueryRow(t.Context(), `select count(*) filter (where attempt is null and not refused),
		count(*) filter (where attempt::text = $2), count(*) filter (where refused)
		from task_take_requests where issue = $1 and task_key = '@plan'`, got.child.Key, got.retakenPlan).Scan(&pending, &recorded, &refused); err != nil {
		t.Fatal(err)
	}
	if pending != 0 || recorded != 1 || refused != len(want)-1 {
		t.Fatalf("the owning daemon saved %d unsettled, %d granted and %d refused plan takes, want 0, 1 and %d", pending, recorded, refused, len(want)-1)
	}
	if issues := f.projectIssues(f.home.cfg.Project); issues != got.issues {
		t.Fatalf("the project holds %d issues, was %d: the take back copied an issue", issues, got.issues)
	}
	if current := f.home.issue(got.child.Key); current.Parent == nil || *current.Parent != *got.child.Parent {
		t.Fatalf("the take back changed the child's parent: %+v", current)
	}
}

func (f *composedOutside) planTakesAt(issue string, from int) []reacquiredTake {
	prefix := "/api/v2/issues/" + issue + "/tasks/"
	f.proxy.mu.Lock()
	defer f.proxy.mu.Unlock()
	var takes []reacquiredTake
	for i := from; i < len(f.proxy.records); i++ {
		record := f.proxy.records[i]
		path, _, _ := strings.Cut(record.Route, "?")
		part, ok := strings.CutSuffix(strings.TrimPrefix(path, prefix), "/take")
		task, err := url.PathUnescape(part)
		if record.Method != http.MethodPost || !strings.HasPrefix(path, prefix) || !ok || err != nil || task != composedPlanTask {
			continue
		}
		_, inFlight := f.proxy.inFlight[i]
		takes = append(takes, reacquiredTake{index: i, status: record.Status, code: record.Code, inFlight: inFlight})
	}
	return takes
}

func (f *composedOutside) planWritesAt(issue string, from int) map[int]proxyRecord {
	prefix := "/api/v2/issues/" + issue + "/plans/"
	f.proxy.mu.Lock()
	defer f.proxy.mu.Unlock()
	writes := map[int]proxyRecord{}
	for i := from; i < len(f.proxy.records); i++ {
		if record := f.proxy.records[i]; record.Method == http.MethodPut && strings.HasPrefix(record.Route, prefix) {
			writes[i] = record
		}
	}
	return writes
}

func (f *composedOutside) releaseHeldPlan(label string, owner composedTeam, issue string) string {
	f.t.Helper()
	path := "/api/v2/issues/" + issue + "/tasks/@plan/release/"
	answer := f.callWith(f.clients[owner.rig], label+"-close", http.MethodPost, path+"close",
		map[string]string{"team_run": owner.run, "attempt": owner.attempt}, http.StatusOK)
	var closed struct {
		ID       string            `json:"release_id"`
		Launches []json.RawMessage `json:"launches"`
	}
	if err := json.Unmarshal(answer, &closed); err != nil || closed.ID == "" || closed.Launches == nil || len(closed.Launches) != 0 {
		f.t.Fatalf("UNKNOWN: no release of %s's plan task without live launches: %s (%v)", issue, answer, err)
	}
	f.callWith(f.clients[owner.rig], label+"-open", http.MethodPost, path+"open", map[string]any{
		"team_run": owner.run, "release_id": closed.ID, "ended": []any{},
	}, http.StatusOK)
	return closed.ID
}

func (f *composedOutside) replayPlanRelease(label string, owner composedTeam, issue, release string) {
	f.t.Helper()
	path := "/api/v2/issues/" + issue + "/tasks/@plan/release/"
	answered := []int{http.StatusOK, http.StatusForbidden, http.StatusNotFound, http.StatusConflict}
	f.callWith(f.clients[owner.rig], label+"-close", http.MethodPost, path+"close",
		map[string]string{"team_run": owner.run, "attempt": owner.attempt}, answered...)
	f.callWith(f.clients[owner.rig], label+"-open", http.MethodPost, path+"open", map[string]any{
		"team_run": owner.run, "release_id": release, "ended": []any{},
	}, answered...)
}

func (f *composedOutside) projectIssues(project string) int {
	f.t.Helper()
	pool, err := pgxpool.New(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	var count int
	if err := pool.QueryRow(f.t.Context(), `select count(*) from issues where project_key = $1`, project).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}
