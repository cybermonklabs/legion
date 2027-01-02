package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	startTaskGeneration = 8
	startTaskSession    = "ses-8"
	startTaskIssue      = "S1-2"
	startTaskAttempt    = "attempt-1"
)

type startTaskLaunches struct {
	rows []store.SavedTaskLaunch
	err  error
}

func (l startTaskLaunches) TaskProcessLaunches(_ context.Context, _ claim.Token, generation uint64) ([]store.SavedTaskLaunch, error) {
	return slices.DeleteFunc(slices.Clone(l.rows), func(row store.SavedTaskLaunch) bool { return row.ProcessGeneration != generation }), l.err
}

func (startTaskLaunches) ReadClaim(context.Context, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

func (startTaskLaunches) IssueTree(context.Context, string) (string, error) { return "", nil }

func (l startTaskLaunches) TaskClaimLaunches(context.Context, claim.Token) ([]store.SavedTaskLaunch, error) {
	return l.rows, l.err
}

type startTaskAuthority struct {
	eligible bool
	textRead bool
	err      error
	errOf    map[string]error
	asked    int
	current  []store.SavedTaskLaunch
}

func dispatchStatus(status int) error {
	return &dispatch.Error{Status: status, Message: "Dispatch refused the launch"}
}

func (a *startTaskAuthority) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	a.asked++
	current := a.current
	if current == nil {
		current = []store.SavedTaskLaunch{startTaskLaunchRow("", startTaskSession, startTaskGeneration)}
	}
	found := false
	for _, row := range current {
		if row.TaskLaunch != launch {
			continue
		}
		found = true
		if row.Session != session || row.TaskLaunchProof != proof {
			return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusForbidden,
				Code: "RUN_REPORT_FORBIDDEN", Message: "the session, team or binding does not hold this launch"}
		}
		break
	}
	if !found {
		return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusConflict,
			Code: "RUN_REPORT_CONFLICT", Message: "the task launch is not current"}
	}
	if err, named := a.errOf[proof.BindingID]; named {
		return dispatch.TaskLaunchWord{}, err
	}
	if a.err != nil {
		return dispatch.TaskLaunchWord{}, a.err
	}
	if !a.eligible {
		return dispatch.TaskLaunchWord{}, dispatchStatus(http.StatusConflict)
	}
	bound := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	word := dispatch.TaskLaunchWord{Eligible: true, TaskText: &report.SavedTaskText{Text: "", BoundAt: &bound}}
	if a.textRead {
		read := bound.Add(time.Minute)
		word.TaskText.ReadAt = &read
	}
	return word, nil
}

func startTaskLaunchRow(token claim.Token, session string, generation uint64) store.SavedTaskLaunch {
	row := store.SavedTaskLaunch{Claim: token, Session: session, ProcessGeneration: generation}
	row.Issue, row.Task, row.Attempt, row.Launch = startTaskIssue, "build", startTaskAttempt, 1
	row.TeamRun, row.BindingID = "team-1", "binding-1"
	return row
}

func givesWork(context.Context, string) (taskWorkHold, error) { return taskWorkFree, nil }

func TestTheWorkHoldOfAnIssueComesFromTheStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: project, releaseMark: &projectRelease{}}

	hold, err := w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkFree {
		t.Fatalf("control: the hold of a running issue = %q, %v; want none", hold, err)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); !allowed || err != nil {
		t.Fatalf("control: taskLaunchAllowed of a running issue = %t, %v; want true", allowed, err)
	}

	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = $1 where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkStopped {
		t.Fatalf("the hold of a stopped issue = %q, %v; want %q", hold, err, taskWorkStopped)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); allowed || err != nil {
		t.Fatalf("taskLaunchAllowed of a stopped issue = %t, %v; want false, as before", allowed, err)
	}

	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', now(), 'operator', 'the model provider is down')`); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkPaused {
		t.Fatalf("the hold while the project is paused = %q, %v; want %q", hold, err, taskWorkPaused)
	}
	if _, err := st.Pool().Exec(ctx, `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = '' where ended_at is null`); err != nil {
		t.Fatal(err)
	}

	if _, _, err := st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkReleased {
		t.Fatalf("the hold while the project is being released = %q, %v; want %q", hold, err, taskWorkReleased)
	}
	if _, err := st.Pool().Exec(ctx, `update project_releases set ended_at = now() where ended_at is null`); err != nil {
		t.Fatal(err)
	}
	w.releaseMark.mark()
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkReplaced {
		t.Fatalf("the hold while the daemon is being replaced = %q, %v; want %q", hold, err, taskWorkReplaced)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); allowed || err != nil {
		t.Fatalf("taskLaunchAllowed while the daemon is being replaced = %t, %v; want false, as before", allowed, err)
	}
}

func TestTheStartTaskStandInRefusesAsDispatchDoes(t *testing.T) {
	t.Parallel()
	row := startTaskLaunchRow("", startTaskSession, startTaskGeneration)
	for _, tc := range []struct {
		name    string
		launch  claim.TaskLaunch
		session string
		proof   claim.TaskLaunchProof
		ready   bool
		want    int
	}{
		{name: "the exact ready launch", launch: row.TaskLaunch, session: row.Session, proof: row.TaskLaunchProof, ready: true},
		{name: "the launch is not ready", launch: row.TaskLaunch, session: row.Session, proof: row.TaskLaunchProof, want: http.StatusConflict},
		{name: "another session", launch: row.TaskLaunch, session: "someone-else", proof: row.TaskLaunchProof, ready: true, want: http.StatusForbidden},
		{name: "another team", launch: row.TaskLaunch, session: row.Session, proof: claim.TaskLaunchProof{TeamRun: "someone-else", BindingID: row.BindingID}, ready: true, want: http.StatusForbidden},
		{name: "another binding", launch: row.TaskLaunch, session: row.Session, proof: claim.TaskLaunchProof{TeamRun: row.TeamRun, BindingID: "someone-else"}, ready: true, want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			word, err := (&startTaskAuthority{eligible: tc.ready}).TaskLaunchText(t.Context(), tc.launch, tc.session, tc.proof)
			if tc.want == 0 {
				if err != nil || !word.Eligible {
					t.Fatalf("ready launch = %+v, %v", word, err)
				}
				return
			}
			var refused *dispatch.Error
			if !errors.As(err, &refused) || refused.Status != tc.want {
				t.Fatalf("the stand-in answered %+v, %v; want status %d", word, err, tc.want)
			}
		})
	}
}
