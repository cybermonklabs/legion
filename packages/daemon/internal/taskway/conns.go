package taskway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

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

// Conns answers for a claim whose present run was ordered with an agent program, and leaves every
// other claim to the connections beneath it.
func Conns(inner runtime.Conns, runs Runs, launcher Launcher) runtime.Conns {
	return agentConns{inner: inner, runs: runs, launcher: launcher}
}

type agentConns struct {
	inner    runtime.Conns
	runs     Runs
	launcher Launcher
}

func (c agentConns) Conn(token claim.Token) (runtime.Conn, bool) {
	run, ok := c.runs.AgentRun(token)
	if !ok {
		return c.inner.Conn(token)
	}
	sequence, connected := c.launcher.AgentConnection(token, run.PodUID, run.Generation)
	if !connected {
		return c.inner.Conn(token)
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
		return runtime.ConnState{}, fmt.Errorf("read whether %s is in a turn: %w", c.token, stream.ErrClosed)
	}
	return runtime.ConnState{IsStreaming: turn != ""}, nil
}

// ErrLauncherReadsWorkspace marks a read this layer leaves to the launcher of the pod. A caller that
// has no fall back of its own for ErrShimCannotReadWorkspace reads it to ask the launcher instead.
var ErrLauncherReadsWorkspace = errors.New("the launcher of this run reads its pod's workspace")

func (c agentConn) workspaceRefusal() error {
	return fmt.Errorf("%w: %w of %s", runtime.ErrShimCannotReadWorkspace, ErrLauncherReadsWorkspace, c.token)
}

func (c agentConn) WorkspaceWork(context.Context, string, time.Duration, []string) (runtime.WorkspaceWork, error) {
	return runtime.WorkspaceWork{}, c.workspaceRefusal()
}

func (c agentConn) ReadUnpushed(context.Context, runtime.UnpushedRead, time.Duration) (runtime.UnpushedWork, error) {
	return runtime.UnpushedWork{}, c.workspaceRefusal()
}

func (c agentConn) ModelTotals(context.Context) (runtime.LaunchTotals, error) {
	return runtime.LaunchTotals{Generation: c.run.Generation}, fmt.Errorf("read the model totals of %s: %w", c.token, stream.ErrNoModelTotals)
}

func (c agentConn) AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error {
	return c.launcher.AgentEnrollment(ctx, c.token, c.run.PodUID, c.run.Generation, enrollmentID)
}

func (c agentConn) AgentSecretsToken(ctx context.Context) (string, error) {
	return c.launcher.AgentPodToken(ctx, c.token, c.run.PodUID, c.run.Generation)
}

// SupportsGitHubRoleStep is false: the launcher answers for this run, so the daemon sends it no
// GitHub role step, and the agent's gh keeps the owner credential route the launch provisioned.
func (c agentConn) SupportsGitHubRoleStep() bool { return false }

func (c agentConn) GitHubSessionStep(context.Context, string, string, string, bool) error {
	return c.refusal("start a Cipher GitHub session")
}

func (c agentConn) Sequence() uint64 { return c.sequence }

var _ runtime.Conn = agentConn{}
