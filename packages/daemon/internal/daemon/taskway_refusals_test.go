package daemon

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestAForbiddenStartTaskNamesDispatchsRefusal(t *testing.T) {
	t.Parallel()
	logged := &syncBuffer{}
	refused := &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN", Message: "the session does not hold this launch"}
	row := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	rig := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, &startTaskAuthority{err: refused})
	rig.runs.log = slog.New(slog.NewJSONHandler(logged, nil))
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	rig.ask(t, startTaskGeneration, startTaskSession)
	if !strings.Contains(answer.Reason, refused.Code) || !strings.Contains(answer.Reason, refused.Message) {
		t.Fatalf("the agent hears %q, want Dispatch's code and words", answer.Reason)
	}
	if strings.Count(logged.String(), refused.Message) != 1 {
		t.Fatalf("Dispatch's refusal was not logged once: %s", logged.String())
	}
}

func TestTheAgentHearsOfARefusalAlsoWhenDispatchDoesNotAnswerAboutAnotherLaunch(t *testing.T) {
	t.Parallel()
	const words = "the binding does not hold this launch"
	refused := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	other := refused
	other.Launch, other.BindingID = 2, "binding-2"
	for name, rows := range map[string][]store.SavedTaskLaunch{
		"the refusal comes first": {refused, other},
		"the refusal comes last":  {other, refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			authority := &startTaskAuthority{eligible: true, current: rows, errOf: map[string]error{
				refused.BindingID: &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN", Message: words},
				other.BindingID:   errors.New("connection refused"),
			}}
			answer := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: rows}, authority).ask(t, startTaskGeneration, startTaskSession)
			if answer.State != shimwire.StartTaskWait || !strings.Contains(answer.Reason, words) {
				t.Fatalf("got the answer %+v, want wait with the words of the refusal", answer)
			}
		})
	}
}

func TestARefusedLaunchDoesNotHideTheCurrentOne(t *testing.T) {
	t.Parallel()
	refused := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	current := refused
	current.Launch, current.BindingID = 2, "binding-2"
	rows := []store.SavedTaskLaunch{refused, current}
	authority := &startTaskAuthority{eligible: true, current: rows,
		errOf: map[string]error{refused.BindingID: &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}}}
	answer := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: rows}, authority).ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskMayStart || answer.Launch.BindingID != current.BindingID {
		t.Fatalf("got the answer %+v, want may-start with the launch that Dispatch calls current", answer)
	}
}
