package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The source issue is podIssueRecord's, and attestTeam is the outside task team that can hold one
// of its tasks.
const (
	attestTeam      = "LEGION-209"
	attestTeamRun   = "0b7e9a52-2d1c-4f3e-8a6b-5c4d3e2f1a09"
	attestOwnRun    = "4e1f0c2d-7a3b-4c5d-9e8f-1a2b3c4d5e6f"
	attestAttempt   = "6f0c3c1e-4b6a-4c55-9d1e-3a7b2f1c8e01"
	attestRetake    = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	attestWorkKey   = "work-block"
	attestStopID    = "stop-of-the-work"
	attestLeaseName = "attest-lease"
)

// attestRig is the source issue's daemon store, with an issue record that has read Dispatch through
// revision 20.
type attestRig struct {
	pool    *store.Pool
	records record.Store
	st      *store.Store
	issue   record.Issue
}

func newAttestRig(t *testing.T) *attestRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	issue.LastDispatchSeq = 20
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	return &attestRig{pool: pool, records: records, st: openOutboxStore(t, pool), issue: issue}
}

// runtime is a workflow runtime over the rig's store, holding releases as stopped.
func (r *attestRig) runtime(stopped *releaseStoppedClaims) *workflowRuntime {
	return &workflowRuntime{pool: r.pool, records: r.records, bootStore: r.st, projectID: "legion",
		dispatchProject: r.issue.Project, releaseStopped: stopped, log: quietLogger(), now: time.Now}
}

// custody gives issue the task team run.
func (r *attestRig) custody(t *testing.T, issue, run string) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `insert into task_issue_custody (issue, team_run) values ($1, $2::uuid)`, issue, run); err != nil {
		t.Fatal(err)
	}
}

// read is one read of view by the task-finished notice.
func (r *attestRig) read(t *testing.T, w *workflowRuntime, view dispatch.WorkflowSnapshot) {
	t.Helper()
	if err := w.noticeTaskFinishes(t.Context(), view); err != nil {
		t.Fatalf("read the workflow of %s at revision %d: %v", view.Issue, view.Revision, err)
	}
}

// told is every task-finished end written for the source issue, with its mark.
func (r *attestRig) told(t *testing.T) []record.NoticeTaskFinished {
	t.Helper()
	var ends []record.NoticeTaskFinished
	for _, notice := range writtenNotices(t, r.pool, r.issue.Key, taskFinishedKind) {
		if notice.TaskFinished == nil || notice.TaskFinished.Mark == "" {
			t.Fatalf("a task-finished notice carries no end or no mark: %+v", notice)
		}
		ends = append(ends, *notice.TaskFinished)
	}
	return ends
}

// expect fails unless the source issue has told exactly want, in order.
func (r *attestRig) expect(t *testing.T, after string, want ...record.NoticeTaskFinished) {
	t.Helper()
	if got := r.told(t); !slices.Equal(got, want) {
		t.Fatalf("after %s the daemon has told %+v, want %+v", after, got, want)
	}
}

// Each mark is spelled out here, not built the way the daemon builds it.
func (r *attestRig) done(task, key, attempt string) record.NoticeTaskFinished {
	return record.NoticeTaskFinished{Task: task, Generation: 1, Ended: "done", Mark: r.issue.Key + "/done/" + key + "/" + attempt}
}

func (r *attestRig) stopped(task, key, release string) record.NoticeTaskFinished {
	return record.NoticeTaskFinished{Task: task, Generation: 1, Ended: "stopped", Mark: r.issue.Key + "/stopped/" + key + "/" + release}
}

// spelledRelease is the release ID the daemon names for operation, spelled out here.
func spelledRelease(operation string, row int64, teamIssue, issue, key, run, attempt string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, fmt.Appendf(nil, "legion-task-release/%s/%d/%s/%s/%s/%s/%s",
		operation, row, teamIssue, issue, key, run, attempt)).String()
}

var attestClosedAt = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

// attestedWork is the source's workflow at revision with a work task and a check that attests it.
// The work's slot holds attempt with its pass standing, and state is what Dispatch's board reads.
func (r *attestRig) attestedWork(revision int64, work dispatch.WorkflowTask, state string, attempt dispatch.WorkflowAttempt) dispatch.WorkflowSnapshot {
	check := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Needs: []string{"work"}, Attests: []string{"work"}}
	return dispatch.WorkflowSnapshot{
		Issue: r.issue.Key, Project: r.issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: revision,
		Plan: &dispatch.WorkflowPlan{ID: restoredSlotPlan, Generation: 1, Source: "owner", Version: new(1),
			Tasks: []dispatch.WorkflowTask{work, check}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "work", Key: attestWorkKey, Role: work.Role, State: state, Attempt: attempt.ID, TeamRun: attempt.TeamRun},
			{ID: "check", Key: "check-block", Role: "reviewer", State: "waiting", Ready: true, LaunchReady: true},
		},
		Attempts: []dispatch.WorkflowAttempt{attempt},
	}
}

// closed is view with the work's slot closed under release. Dispatch keeps the attempt on a close
// and reads it current only while its slot is open.
func closedWork(view dispatch.WorkflowSnapshot, release string) dispatch.WorkflowSnapshot {
	view.Tasks = slices.Clone(view.Tasks)
	view.Attempts = slices.Clone(view.Attempts)
	view.Tasks[0].ClosedAt = &attestClosedAt
	view.Tasks[0].ReleaseID = release
	for i := range view.Attempts {
		if view.Attempts[i].ID == view.Tasks[0].Attempt {
			view.Attempts[i].Current = false
		}
	}
	return view
}

func workAttempt(work dispatch.WorkflowTask, id, run string) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, Task: work.ID, TaskKey: attestWorkKey, TeamRun: run, Definition: work,
		Current: true, PassStands: true}
}

// A pass the gate holds as passed, because the check that attests it has not, and that is then
// closed, is told done once, under its attempt. So is a pass Dispatch already read done and then
// released, and a pass and its release that the daemon first reads together. A replay tells nothing.
func TestAClosedStandingPassIsToldDoneOnce(t *testing.T) {
	t.Parallel()
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer"}

	t.Run("a pass the gate holds that is then closed", func(t *testing.T) {
		t.Parallel()
		r := newAttestRig(t)
		w := r.runtime(nil)
		held := r.attestedWork(11, work, "passed", workAttempt(work, "run-work", ""))
		r.read(t, w, held)
		r.expect(t, "the pass the check has not attested")
		stopped := closedWork(held, attestStopID)
		stopped.Revision = 12
		for _, read := range []string{"the close of the held pass", "a replay of the close"} {
			r.read(t, w, stopped)
			r.expect(t, read, r.done("work", attestWorkKey, "run-work"))
		}
	})

	t.Run("a pass told done and then released", func(t *testing.T) {
		t.Parallel()
		r := newAttestRig(t)
		w := r.runtime(nil)
		passed := r.attestedWork(11, work, "done", workAttempt(work, "run-work", ""))
		r.read(t, w, passed)
		r.expect(t, "the pass Dispatch reads done", r.done("work", attestWorkKey, "run-work"))
		released := closedWork(passed, attestStopID)
		released.Revision = 12
		for _, read := range []string{"the release of the told pass", "a replay of the release"} {
			r.read(t, w, released)
			r.expect(t, read, r.done("work", attestWorkKey, "run-work"))
		}
	})

	t.Run("a pass and its release read together", func(t *testing.T) {
		t.Parallel()
		r := newAttestRig(t)
		w := r.runtime(nil)
		both := closedWork(r.attestedWork(12, work, "passed", workAttempt(work, "run-work", "")), attestStopID)
		for _, read := range []string{"the pass and the release", "a replay of both"} {
			r.read(t, w, both)
			r.expect(t, read, r.done("work", attestWorkKey, "run-work"))
		}
	})
}

// A closed pass is done only where it has done the task's work. A pass of a task that merges,
// stopped before its delivery, is a stop, told under the release. The same pass delivered is done.
func TestAClosedPassIsDoneOnlyOnceDelivered(t *testing.T) {
	t.Parallel()
	merging := dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: new(true)}
	for _, tc := range []struct {
		name      string
		delivered bool
		want      func(r *attestRig) record.NoticeTaskFinished
	}{
		{name: "stopped before its merge", want: func(r *attestRig) record.NoticeTaskFinished {
			return r.stopped("work", attestWorkKey, attestStopID)
		}},
		{name: "stopped after its delivery", delivered: true, want: func(r *attestRig) record.NoticeTaskFinished {
			return r.done("work", attestWorkKey, "run-work")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newAttestRig(t)
			w := r.runtime(nil)
			attempt := workAttempt(merging, "run-work", "")
			attempt.Delivered = tc.delivered
			view := r.attestedWork(11, merging, "passed", attempt)
			view.Tasks[0].DeliveryReady = new(tc.delivered)
			r.read(t, w, view)
			r.expect(t, "the pass before its close")
			stopped := closedWork(view, attestStopID)
			stopped.Revision = 12
			for _, read := range []string{"the close", "a replay of the close"} {
				r.read(t, w, stopped)
				r.expect(t, read, tc.want(r))
			}
		})
	}
}

// A project release closes a slot its team holds and the daemon opens it again: under a release a
// boot ended, at the next reconcile, and under a release no boot has ended, after the next boot, also
// where a newer release started since. Such a close is no end, and the slot opened again tells
// nothing either. A close under any other release, or of a slot another team run holds, is a stop.
func TestAProjectReleaseCloseIsNoEndAndAnyOtherCloseIsAStop(t *testing.T) {
	t.Parallel()
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer"}
	for _, tc := range []struct {
		name string
		// releases starts the project releases and gives the one whose ID closes the slot, and the
		// set of releases a boot ended.
		releases func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims)
		team     string
		release  func(id int64, r *attestRig) string
		stops    bool
	}{
		{name: "a release a boot ended", team: attestOwnRun, releases: func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims) {
			run := startRelease(t, st)
			if err := st.FinishProjectRelease(t.Context(), run, finishedRelease, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := st.EndProjectReleasesAtBoot(t.Context(), "legion", time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped, err := readReleaseStoppedClaims(t.Context(), st, "legion", nil, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			return run, stopped
		}},
		{name: "the newest release, which no boot has ended", team: attestOwnRun, releases: func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims) {
			return startRelease(t, st), nil
		}},
		{name: "an earlier release no boot has ended, behind a newer one", team: attestOwnRun,
			releases: func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims) {
				run := startRelease(t, st)
				startRelease(t, st)
				return run, nil
			}},
		{name: "a stop under a release of its own", team: attestOwnRun, stops: true,
			releases: func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims) {
				return startRelease(t, st), nil
			},
			release: func(int64, *attestRig) string { return attestStopID }},
		{name: "a release of a slot another team run holds", team: attestTeamRun, stops: true,
			releases: func(t *testing.T, st *store.Store) (int64, *releaseStoppedClaims) {
				return startRelease(t, st), nil
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newAttestRig(t)
			r.custody(t, r.issue.Key, attestOwnRun)
			run, stopped := tc.releases(t, r.st)
			w := r.runtime(stopped)
			release := spelledRelease("project", run, r.issue.Key, r.issue.Key, attestWorkKey, tc.team, attestAttempt)
			if tc.release != nil {
				release = tc.release(run, r)
			}
			attempt := workAttempt(work, attestAttempt, tc.team)
			attempt.PassStands = false
			running := r.attestedWork(11, work, "running", attempt)
			closed := closedWork(running, release)
			closed.Revision = 12
			var want []record.NoticeTaskFinished
			if tc.stops {
				want = append(want, r.stopped("work", attestWorkKey, release))
			}
			for _, read := range []string{"the close", "a replay of the close"} {
				r.read(t, w, closed)
				r.expect(t, read, want...)
			}
			if tc.stops {
				return
			}
			opened := running
			opened.Revision = 13
			opened.Tasks = slices.Clone(running.Tasks)
			opened.Tasks[0].Attempt, opened.Tasks[0].TeamRun, opened.Tasks[0].ReleaseID = "", "", release
			opened.Attempts = []dispatch.WorkflowAttempt{attempt}
			opened.Attempts[0].Current = false
			r.read(t, w, opened)
			r.expect(t, "the slot opened again")
		})
	}
}

func startRelease(t *testing.T, st *store.Store) int64 {
	t.Helper()
	run, _, err := st.StartProjectRelease(t.Context(), "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return run.ID
}

// A close of a task while its team executes it is a real stop. The source's architect is told
// stopped once, under the release, when the source reads the close, and a replay of the close tells
// nothing more. The open that follows restores the slot and tells nothing. A new attempt then takes
// the task and passes, and that is told done once, under the new attempt.
func TestAnExecutingCloseIsToldStoppedThenItsRetakeDone(t *testing.T) {
	t.Parallel()
	r := newAttestRig(t)
	w := r.runtime(nil)
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer"}
	first := workAttempt(work, attestAttempt, attestTeamRun)
	first.PassStands = false
	first.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: "session-of-the-first-launch"}}
	running := r.attestedWork(11, work, "running", first)
	r.read(t, w, running)
	r.expect(t, "the executing attempt")

	closed := closedWork(running, attestStopID)
	closed.Revision = 12
	stop := r.stopped("work", attestWorkKey, attestStopID)
	for _, read := range []string{"the close of the executing attempt", "a replay of the close"} {
		r.read(t, w, closed)
		r.expect(t, read, stop)
	}

	ended := first
	ended.Current = false
	ended.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: "session-of-the-first-launch", Retired: true}}
	opened := r.attestedWork(13, work, "waiting", ended)
	opened.Tasks[0].Attempt, opened.Tasks[0].TeamRun, opened.Tasks[0].ReleaseID, opened.Tasks[0].Ready = "", "", attestStopID, true
	r.read(t, w, opened)
	r.expect(t, "the open after the stop", stop)

	retake := workAttempt(work, attestRetake, attestTeamRun)
	retake.PassStands = false
	taken := r.attestedWork(14, work, "running", retake)
	taken.Attempts = []dispatch.WorkflowAttempt{ended, retake}
	r.read(t, w, taken)
	r.expect(t, "the retake", stop)

	retake.PassStands = true
	passed := r.attestedWork(15, work, "done", retake)
	passed.Attempts = []dispatch.WorkflowAttempt{ended, retake}
	for _, read := range []string{"the retake's pass", "a replay of the pass"} {
		r.read(t, w, passed)
		r.expect(t, read, stop, r.done("work", attestWorkKey, attestRetake))
	}
}
