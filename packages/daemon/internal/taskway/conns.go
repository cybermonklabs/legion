package taskway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ErrClosed says that the launcher of a run is not connected.
var ErrClosed = errors.New("the launcher is not connected")

// ErrNoModelTotals says that the count of a run's model calls is not read over its connection.
var ErrNoModelTotals = errors.New("a launcher does not count the model calls of its agent")

// Run is a claim's run that was ordered with an agent program. A launcher refuses a request that
// does not name the run it has now.
type Run struct {
	Generation uint64
	PodUID     string
}

// Runs says which claims run that way now.
type Runs interface {
	AgentRun(token claim.Token) (Run, bool)
}

// Launcher is what a pod's launcher answers for such a run. The sandbox runtime holds it.
type Launcher interface {
	AgentConnection(token claim.Token, podUID string, generation uint64) (sequence uint64, connected bool)
	AgentTurn(token claim.Token, podUID string, generation uint64) (turn string, connected bool)
	AgentEnrollment(ctx context.Context, token claim.Token, podUID string, generation uint64, enrollmentID string) error
	AgentPodToken(ctx context.Context, token claim.Token, podUID string, generation uint64) (string, error)
	AgentCancelTurn(ctx context.Context, token claim.Token, podUID string, generation uint64, turn string) (cancelled bool, err error)
	AgentCompact(ctx context.Context, token claim.Token, podUID string, generation uint64, instructions string) (compacted bool, reason string, err error)
}

// Conns answers for a claim whose present run was ordered, over the connection of its launcher.
func Conns(runs Runs, launcher Launcher) runtime.Conns {
	return agentConns{runs: runs, launcher: launcher}
}

type agentConns struct {
	runs     Runs
	launcher Launcher
}

func (c agentConns) Conn(token claim.Token) (runtime.Conn, bool) {
	run, ok := c.runs.AgentRun(token)
	if !ok {
		return nil, false
	}
	sequence, connected := c.launcher.AgentConnection(token, run.PodUID, run.Generation)
	if !connected {
		return nil, false
	}
	return agentConn{token: token, run: run, sequence: sequence, launcher: c.launcher}, true
}

// agentConn carries what the launcher answers for its agent, and refuses what belongs to the way in
// which the daemon speaks to an agent itself.
type agentConn struct {
	token    claim.Token
	run      Run
	sequence uint64
	launcher Launcher
}

func (c agentConn) refusal(what string) error {
	return fmt.Errorf("%s of %s: its launcher runs the agent's program, and the daemon does not %s such a run",
		what, c.token, what)
}

func (c agentConn) Prompt(context.Context, runtime.Send, string) error {
	return fmt.Errorf("send a task to %s: its launcher runs the agent's program, and the agent reads its task from Dispatch", c.token)
}

func (c agentConn) Compact(context.Context, string, time.Duration) error {
	return c.refusal("compact the conversation")
}

func (c agentConn) Shutdown(context.Context) error { return c.refusal("shut down the agent") }

func (c agentConn) GetState(context.Context) (runtime.ConnState, error) {
	turn, connected := c.launcher.AgentTurn(c.token, c.run.PodUID, c.run.Generation)
	if !connected {
		return runtime.ConnState{}, fmt.Errorf("read whether %s is in a turn: %w", c.token, ErrClosed)
	}
	return runtime.ConnState{IsStreaming: turn != ""}, nil
}

func (c agentConn) ModelTotals(context.Context) (runtime.LaunchTotals, error) {
	return runtime.LaunchTotals{Generation: c.run.Generation}, fmt.Errorf("read the model totals of %s: %w", c.token, ErrNoModelTotals)
}

func (c agentConn) AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error {
	return c.launcher.AgentEnrollment(ctx, c.token, c.run.PodUID, c.run.Generation, enrollmentID)
}

func (c agentConn) AgentSecretsToken(ctx context.Context) (string, error) {
	return c.launcher.AgentPodToken(ctx, c.token, c.run.PodUID, c.run.Generation)
}

func (c agentConn) Sequence() uint64 { return c.sequence }

var _ runtime.Conn = agentConn{}
