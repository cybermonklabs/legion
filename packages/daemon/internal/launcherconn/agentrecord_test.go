package launcherconn

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type recordedRun struct {
	token      claim.Token
	podUID     string
	generation uint64
	keeps      string
}

type recordingAgentRuns struct {
	AgentRuns
	limits shimwire.LauncherCallLimits
	runs   []recordedRun
	err    error
}

func (r *recordingAgentRuns) Ordered(_ context.Context, token claim.Token, podUID string, generation uint64, conversation string) error {
	r.runs = append(r.runs, recordedRun{token: token, podUID: podUID, generation: generation, keeps: conversation})
	return r.err
}

func (r *recordingAgentRuns) CallLimits() shimwire.LauncherCallLimits { return r.limits }

func (r *recordingAgentRuns) AgentStateTold(claim.Token, string, uint64, shimwire.LauncherChild) {}

func agentStartCommand() shimwire.LauncherStart {
	return shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"/bin/true"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "implementer", Directory: "/work", Conversation: "conv-1"}}
}

func launchersOfAnAgentPod(t *testing.T, runs AgentRuns, programs []string, sendsReports bool) (*Launchers, *Session) {
	t.Helper()
	d := testLaunchers()
	d.AgentRuns = runs
	session := d.Accept(workerToken, testTree, time.Time{},
		shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "launcher-1", AgentPrograms: programs, SendsReports: sendsReports, DispatchTaskStart: true})
	return d, session
}

func TestASelectedAgentIsCheckedBeforeConfirmingOrRecordingAnOrder(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"older launcher", "missing preparation", "other program", "installed fallback", "other selection", "matching"} {
		t.Run(fault, func(t *testing.T) {
			refused := errors.New("recorder reached")
			runs := &recordingAgentRuns{err: refused}
			d, session := launchersOfAnAgentPod(t, runs, []string{shimwire.AgentProgramClaudeCode}, true)
			session.PreparesHarnesses, session.PreparedAgentClaude = true, fault != "older launcher"
			cmd := agentStartCommand()
			cmd.Agent.RoleType = cmd.Agent.Role
			cmd.Agent.Executable = shimwire.ClaudeRuntimeExecutable
			cmd.PreparedHarness = "prepared"
			h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.1", SHA256: strings.Repeat("a", 64)}
			switch fault {
			case "missing preparation":
				cmd.PreparedHarness = ""
			case "other program":
				cmd.Agent.Program = "other"
			case "installed fallback":
				cmd.Agent.Executable = "installed"
			case "other selection":
				h.Tool = "omp"
			}
			cmd.Env = h.Environment()
			confirmed := false
			err := d.StartChecked(t.Context(), workerToken, session, cmd, nil, func() error {
				confirmed = true
				return nil
			})
			if fault == "matching" {
				if !errors.Is(err, refused) || !confirmed || len(runs.runs) != 1 || runs.runs[0].keeps != cmd.Agent.Conversation {
					t.Fatalf("matching order confirmed %v, records %d, error %v", confirmed, len(runs.runs), err)
				}
			} else if err == nil || confirmed || len(runs.runs) != 0 {
				t.Fatalf("incompatible order confirmed %v, records %d, error %v", confirmed, len(runs.runs), err)
			}
		})
	}
}

func TestAnOrderOfTheNewWayIsRefusedWhereItsLauncherTakesNoRunOfTheProgram(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		programs     []string
		sendsReports bool
	}{
		{name: "a launcher that names none", sendsReports: true},
		{name: "a launcher that names another program", programs: []string{"some-other-program"}, sendsReports: true},
		{name: "a launcher that gives the agent's reports to the daemon", programs: []string{shimwire.AgentProgramClaudeCode}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &recordingAgentRuns{}
			d, session := launchersOfAnAgentPod(t, runs, tc.programs, tc.sendsReports)
			err := d.Start(t.Context(), workerToken, session, agentStartCommand())
			if !errors.Is(err, runtime.ErrProgramMissing) || !strings.Contains(err.Error(), shimwire.AgentProgramClaudeCode) {
				t.Fatalf("the start = %v, want %v that names %s", err, runtime.ErrProgramMissing, shimwire.AgentProgramClaudeCode)
			}
			if len(runs.runs) != 0 {
				t.Errorf("a refused start recorded the runs %+v", runs.runs)
			}
		})
	}
}

func TestAnOrderOfTheNewWayIsNotSentBeforeItsRunIsRecorded(t *testing.T) {
	t.Parallel()
	unwritten := errors.New("the store did not take the run")
	runs := &recordingAgentRuns{err: unwritten}
	d, session := launchersOfAnAgentPod(t, runs, []string{shimwire.AgentProgramClaudeCode}, true)
	err := d.Start(t.Context(), workerToken, session, agentStartCommand())
	if !errors.Is(err, unwritten) {
		t.Fatalf("the start of a run whose record was not written = %v, want %v", err, unwritten)
	}
	var notWritten RequestNotWritten
	if !errors.As(err, &notWritten) {
		t.Fatalf("the recorder refused before Start, but the daemon cannot tell whether it wrote the request: %v", err)
	}
	want := recordedRun{token: workerToken, podUID: "pod-1", generation: 7, keeps: "conv-1"}
	if len(runs.runs) != 1 || runs.runs[0] != want {
		t.Fatalf("the daemon recorded %+v, want one record %+v before the order goes out", runs.runs, want)
	}
}

func TestTheOrderOfAnAgentHasTheLimitsOfItsCalls(t *testing.T) {
	t.Parallel()
	limits := shimwire.LauncherCallLimits{ToolSeconds: 120, WaitSeconds: 240, ModelSeconds: 480}
	d, session := launchersOfAnAgentPod(t, &recordingAgentRuns{limits: limits}, []string{shimwire.AgentProgramClaudeCode}, true)
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = d.Start(ctx, workerToken, session, agentStartCommand()) }()
	line, err := shimwire.NewReader(peer).ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.Decode(line)
	if order, ok := frame.(shimwire.LauncherStart); err != nil || !ok || order.Agent == nil || order.Agent.CallLimits != limits {
		t.Fatalf("the launcher was sent %s (%v), want the limits %+v in the order", line, err, limits)
	}
}

func TestAStartOfTodaysWayRecordsNoAgentRun(t *testing.T) {
	t.Parallel()
	runs := &recordingAgentRuns{}
	d, session := launchersOfAnAgentPod(t, runs, []string{shimwire.AgentProgramClaudeCode}, true)
	command := agentStartCommand()
	command.Agent = nil
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	_ = d.Start(ctx, workerToken, session, command)
	if len(runs.runs) != 0 {
		t.Fatalf("a start of today's way recorded the runs %+v", runs.runs)
	}
}
