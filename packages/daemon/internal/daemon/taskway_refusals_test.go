package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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
	if strings.Contains(answer.Reason, "Ask again") || !strings.Contains(answer.Reason, "architect") {
		t.Fatalf("the agent hears %q, want it sent to its architect, and not to ask about a refused launch again", answer.Reason)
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

func TestADroppedAgentStateNamesItsGenerationAndPodOnce(t *testing.T) {
	t.Parallel()
	logged := &syncBuffer{}
	runs := newTaskwayRuns()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, recordsRuns{}, time.Now,
		slog.New(slog.NewJSONHandler(logged, nil)))
	for range 2 {
		runs.AgentStateTold(token, "pod-7", 3, shimwire.LauncherChild{Generation: 7})
	}
	text := logged.String()
	if strings.Count(text, "taskway: dropped a state of another run") != 1 || !strings.Contains(text, `"generation":7`) ||
		!strings.Contains(text, `"pod":"pod-7"`) {
		t.Fatalf("the dropped state was not logged once: %s", text)
	}
	runs.AgentStateTold(token, "pod-6", 3, shimwire.LauncherChild{Generation: 7})
	if strings.Count(logged.String(), "taskway: dropped a state of another run") != 2 {
		t.Fatalf("another pod's state was suppressed: %s", logged.String())
	}
}

func TestAnAgentsSessionIsComparedWithItsRegisteredSession(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		for _, same := range []bool{false, true} {
			t.Run(fmt.Sprintf("registration after state=%t/matching=%t", late, same), func(t *testing.T) {
				logged := &syncBuffer{}
				token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
				registry := taskway.NewRegistry()
				registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
				runs := newTaskwayRuns()
				runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, recordsRuns{}, time.Now,
					slog.New(slog.NewJSONHandler(logged, nil)))
				c := supervise.Claim{Token: token, Generation: 8}
				if !late {
					c.Session = "registered-session"
				}
				runs.decide(startTaskLaunches{}, func(claim.Token) (supervise.Claim, bool) {
					return c, true
				}, givesWork, &startTaskAuthority{})
				session := "reported-session"
				if same {
					session = "registered-session"
				}
				child := shimwire.LauncherChild{Generation: 8,
					Agent: &shimwire.LauncherAgent{Session: session, Conversation: session}}
				runs.AgentStateTold(token, "pod-8", 3, child)
				if late {
					if logged.String() != "" {
						t.Fatalf("an unregistered session was compared: %s", logged.String())
					}
					c.Session = "registered-session"
					(&workflowRuntime{agentRuns: runs}).claimDurableState(c, supervise.StateLaunching)
				}
				runs.AgentStateTold(token, "pod-8", 3, child)
				text := logged.String()
				if same && text != "" || !same && (strings.Count(text, "taskway: the agent session differs from its registration") != 1 ||
					!strings.Contains(text, "registered-session") || !strings.Contains(text, "reported-session")) {
					t.Fatalf("the registered session comparison log = %s", text)
				}
			})
		}
	}
}

func TestAStateOfTodaysWayIsNotLoggedAsAnotherAgentRun(t *testing.T) {
	t.Parallel()
	logged := &syncBuffer{}
	runs := newTaskwayRuns()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
		recordsRuns{}, time.Now, slog.New(slog.NewJSONHandler(logged, nil)))
	runs.AgentStateTold(token, "legacy-pod", 1, shimwire.LauncherChild{Generation: 1})
	if strings.Contains(logged.String(), "dropped a state of another run") {
		t.Fatalf("a legacy process was reported as a broken agent run: %s", logged.String())
	}
}
