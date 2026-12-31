package sandbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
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
	runs []recordedRun
	err  error
}

func (r *recordingAgentRuns) Ordered(_ context.Context, token claim.Token, podUID string, generation uint64, conversation string) error {
	r.runs = append(r.runs, recordedRun{token: token, podUID: podUID, generation: generation, keeps: conversation})
	return r.err
}

func agentStartCommand() shimwire.LauncherStart {
	return shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"/bin/true"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "implementer", Directory: "/work", Conversation: "conv-1"}}
}

func launchersOfAnAgentPod(t *testing.T, runs AgentRuns, programs []string) (*launchers, *launcherSession) {
	t.Helper()
	d := newLaunchers(testLeakCheck, nil, nil, nil, nil, nil, runs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	session := d.accept(workerToken, testTree, time.Time{},
		shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "launcher-1", AgentPrograms: programs})
	return d, session
}

func TestAnOrderOfTheNewWayIsRefusedWhereItsLauncherRunsNoSuchProgram(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		programs []string
	}{
		{name: "a launcher that names none"},
		{name: "a launcher that names another program", programs: []string{"some-other-program"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &recordingAgentRuns{}
			d, session := launchersOfAnAgentPod(t, runs, tc.programs)
			err := d.start(t.Context(), workerToken, session, agentStartCommand())
			if err == nil || !strings.Contains(err.Error(), shimwire.AgentProgramClaudeCode) {
				t.Fatalf("the start = %v, want a refusal that names %s", err, shimwire.AgentProgramClaudeCode)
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
	d, session := launchersOfAnAgentPod(t, runs, []string{shimwire.AgentProgramClaudeCode})
	err := d.start(t.Context(), workerToken, session, agentStartCommand())
	if !errors.Is(err, unwritten) {
		t.Fatalf("the start of a run whose record was not written = %v, want %v", err, unwritten)
	}
	want := recordedRun{token: workerToken, podUID: "pod-1", generation: 7, keeps: "conv-1"}
	if len(runs.runs) != 1 || runs.runs[0] != want {
		t.Fatalf("the daemon recorded %+v, want one record %+v before the order goes out", runs.runs, want)
	}
}

func TestAStartOfTodaysWayRecordsNoAgentRun(t *testing.T) {
	t.Parallel()
	runs := &recordingAgentRuns{}
	d, session := launchersOfAnAgentPod(t, runs, []string{shimwire.AgentProgramClaudeCode})
	command := agentStartCommand()
	command.Agent = nil
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	_ = d.start(ctx, workerToken, session, command)
	if len(runs.runs) != 0 {
		t.Fatalf("a start of today's way recorded the runs %+v", runs.runs)
	}
}

func TestAnUnsupportedAgentProgramIsRefusedBeforeTaskConfirmation(t *testing.T) {
	t.Parallel()
	for _, agent := range []bool{true, false} {
		name := "the new way refuses before confirming"
		if !agent {
			name = "the old way still confirms"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := agentOrderSpec(t)
			if !agent {
				spec.AgentProgram = ""
			}
			g.launcher(spec.Claim)
			var confirmed bool
			refused := errors.New("the task confirmation refused")
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
				confirmed = true
				return refused
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if agent {
				if confirmed || err == nil || !strings.Contains(err.Error(), shimwire.AgentProgramClaudeCode) {
					t.Fatalf("unsupported program: confirmed %t, error %v; want refusal before confirmation", confirmed, err)
				}
			} else if !confirmed || !errors.Is(err, refused) {
				t.Fatalf("legacy start: confirmed %t, error %v; want the confirmation refusal", confirmed, err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Fatalf("a refused start sent commands %q", commands)
			}
		})
	}
}
