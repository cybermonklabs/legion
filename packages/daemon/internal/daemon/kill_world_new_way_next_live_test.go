//go:build e2e && linux

package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type killWorldOwnLaunch struct {
	Attempt, Session string
	Launch           int64
	Generation       int64
}

func (w *killWorld) twoTasksOfOneAgent() {
	w.way.plan, w.way.tasks = strings.ReplaceAll(killWorldTwoTasks, "ISSUE", w.key), 2
}

func (w *killWorld) ownLaunches() []killWorldOwnLaunch {
	return killWorldRows[killWorldOwnLaunch](w, w.pool, `select attempt::text, session, launch, process_generation
		from task_agent_launches where ended_at is null order by session = '', attempt`)
}

func (w *killWorld) ownState() string {
	w.t.Helper()
	held, _ := w.taskClaim()
	for _, row := range killWorldRows[struct{ Token, State string }](w, w.pool, `select token, state from claims`) {
		if row.Token == string(held.Token) {
			return row.State
		}
	}
	return "in no row"
}

func (w *killWorld) theNextTaskComesInTheTurn() killWorldTask {
	t := w.t
	t.Helper()
	var waits killWorldOwnLaunch
	w.comes("the daemon's launch of the second task", func() bool {
		reports := w.countedReports()
		if len(reports) != 1 {
			return false
		}
		for _, launch := range w.ownLaunches() {
			if launch.Attempt != reports[0].Attempt {
				waits = launch
				return true
			}
		}
		return false
	})
	t.Logf("%s Dispatch counts the first report and the daemon has the launch %+v of the second task", time.Now().UTC().Format(time.TimeOnly), waits)
	time.Sleep(8 * time.Second)
	read, _ := w.readJournal()
	if state := w.ownState(); read.Open == nil || state != string(supervise.StateWorking) {
		t.Fatalf("8 s after the second task became current the open turn is %+v and the claim is %s; want the agent in its turn", read.Open, state)
	}
	if launches := w.ownLaunches(); !slices.Contains(launches, killWorldOwnLaunch{Attempt: waits.Attempt, Launch: waits.Launch}) {
		t.Fatalf("in the turn the daemon's launches are %+v; want the second one without a session", launches)
	}
	return w.seeTask()
}

func (w *killWorld) theTurnEnds() {
	w.t.Helper()
	w.comes("the end of the turn of the first task", func() bool {
		read, _ := w.readJournal()
		return read.Open == nil
	})
	w.t.Logf("%s the turn of the first task has ended", time.Now().UTC().Format(time.TimeOnly))
}

func (w *killWorld) theNextTaskWasGiven(before killWorldTask) {
	t := w.t
	t.Helper()
	from := time.Now().Add(-time.Minute)
	w.finish(1, 2)
	for _, event := range killWorldRows[struct {
		At         time.Time
		Type, Said string
	}](w, w.way.dispatch, `select created_at, type, left(payload::text, 160) from events where issue_key is not null order by id`) {
		if event.At.After(from) {
			t.Logf("%s Dispatch's event %s %s", event.At.UTC().Format("15:04:05.000"), event.Type, event.Said)
		}
	}
	after, launches, counted := w.seeTask(), w.ownLaunches(), w.countedReports()
	t.Logf("the daemon's launches are %+v, its claim is %s, and the counted reports are %+v", launches, w.ownState(), counted)
	if after.Program != before.Program || after.Launcher != before.Launcher || after.Session != before.Session {
		t.Errorf("the second task has %+v, the first had %+v; want one program and one conversation", after, before)
	}
	if len(counted) != 2 || counted[0].Attempt == counted[1].Attempt {
		t.Errorf("Dispatch counts %+v; want one report for each task", counted)
	}
	for _, launch := range w.taskLaunches() {
		if launch.Session != before.Session {
			t.Errorf("the launch %+v has another session than %s", launch, before.Session)
		}
	}
}

func (w *killWorld) theDaemonDiesUntilTheTurnHasEnded(release func()) {
	w.t.Helper()
	w.killDaemon()
	release()
	w.theTurnEnds()
	time.Sleep(3 * time.Second)
	w.startDaemon()
	w.way.connections++
}

func TestATaskInTheNewWayWhoseNextTaskComesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.twoTasksOfOneAgent()
	w.toTheTurn(killWorldAfterReport)
	before := w.theNextTaskComesInTheTurn()
	w.releaseAgent(killWorldAfterReport)
	w.theTurnEnds()
	w.theNextTaskWasGiven(before)
}

func TestATaskInTheNewWayWhoseDaemonDiesAsTheNextTaskComes(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.twoTasksOfOneAgent()
	w.toTheTurn(killWorldAfterReport)
	before := w.theNextTaskComesInTheTurn()
	w.theDaemonDiesUntilTheTurnHasEnded(func() { w.releaseAgent(killWorldAfterReport) })
	w.theNextTaskWasGiven(before)
}

func (w *killWorld) theRealProgramHasReported() {
	w.t.Helper()
	w.way.model.Release(killWorldHeldModel)
	w.comes("the model holds its answer after the report", func() bool { return w.way.model.Held(killWorldAfterReport) == 1 })
}

func TestTheRealProgramWhoseNextTaskComesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 2)
	w.theRealProgramHasReported()
	before := w.theNextTaskComesInTheTurn()
	w.way.model.Release(killWorldAfterReport)
	w.theTurnEnds()
	w.theNextTaskWasGiven(before)
}

func TestTheRealProgramWhoseDaemonDiesAsTheNextTaskComes(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 2)
	w.theRealProgramHasReported()
	before := w.theNextTaskComesInTheTurn()
	w.theDaemonDiesUntilTheTurnHasEnded(func() { w.way.model.Release(killWorldAfterReport) })
	w.theNextTaskWasGiven(before)
}
