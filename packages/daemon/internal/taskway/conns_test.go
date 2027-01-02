package taskway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

const (
	agentToken claim.Token = "legion-legion-legion-301-implementer"
	shimToken  claim.Token = "legion-legion-legion-301-reviewer"
)

var agentRun = Run{Generation: 7, PodUID: "pod-1"}

type fakeConn struct {
	runtime.Conn
	prompts int
}

func (c *fakeConn) Prompt(context.Context, runtime.Send, string) error { c.prompts++; return nil }
func (c *fakeConn) Sequence() uint64                                   { return 3 }

type fakeConns struct{ conn *fakeConn }

func (c fakeConns) Conn(token claim.Token) (runtime.Conn, bool) {
	if c.conn == nil {
		return nil, false
	}
	return c.conn, true
}

type fakeRuns map[claim.Token]Run

func (r fakeRuns) AgentRun(token claim.Token) (Run, bool) {
	run, ok := r[token]
	return run, ok
}

type fakeLauncher struct {
	gone       bool
	turn       string
	sequence   uint64
	enrollment string
	token      string
	asked      []Run
	orders     []string
	reason     string
	err        error
}

func (l *fakeLauncher) AgentConnection(_ claim.Token, _ string, _ uint64) (uint64, bool) {
	if l.gone {
		return 0, false
	}
	return l.sequence, true
}

func (l *fakeLauncher) AgentTurn(_ claim.Token, _ string, _ uint64) (string, bool) {
	if l.gone {
		return "", false
	}
	return l.turn, true
}

func (l *fakeLauncher) AgentEnrollment(_ context.Context, _ claim.Token, podUID string, generation uint64, enrollmentID string) error {
	l.asked, l.enrollment = append(l.asked, Run{Generation: generation, PodUID: podUID}), enrollmentID
	return l.err
}

func (l *fakeLauncher) AgentPodToken(_ context.Context, _ claim.Token, podUID string, generation uint64) (string, error) {
	l.asked = append(l.asked, Run{Generation: generation, PodUID: podUID})
	return l.token, l.err
}

func (l *fakeLauncher) AgentCancelTurn(_ context.Context, _ claim.Token, podUID string, generation uint64, turn string) (bool, error) {
	l.asked, l.orders = append(l.asked, Run{Generation: generation, PodUID: podUID}), append(l.orders, "cancel "+turn)
	return l.err == nil, l.err
}

func (l *fakeLauncher) AgentCompact(_ context.Context, _ claim.Token, podUID string, generation uint64, instructions string) (bool, string, error) {
	l.asked, l.orders = append(l.asked, Run{Generation: generation, PodUID: podUID}), append(l.orders, "compact "+instructions)
	return l.err == nil && l.reason == "", l.reason, l.err
}

func (l *fakeLauncher) AgentControllerStart(_ context.Context, _ claim.Token, podUID string, generation uint64) error {
	l.asked, l.orders = append(l.asked, Run{Generation: generation, PodUID: podUID}), append(l.orders, "start")
	return l.err
}

func layer(t *testing.T, launcher *fakeLauncher) (runtime.Conns, *fakeConn) {
	t.Helper()
	inner := &fakeConn{}
	return Conns(fakeConns{conn: inner}, fakeRuns{agentToken: agentRun}, launcher), inner
}

func agentConnOf(t *testing.T, conns runtime.Conns) runtime.Conn {
	t.Helper()
	conn, ok := conns.Conn(agentToken)
	if !ok {
		t.Fatal("the layer holds no connection for a claim whose run was ordered with an agent program")
	}
	return conn
}

func TestAClaimOfTheOldWayKeepsItsOwnConnection(t *testing.T) {
	t.Parallel()
	conns, inner := layer(t, &fakeLauncher{sequence: 9})
	conn, ok := conns.Conn(shimToken)
	if !ok || conn != runtime.Conn(inner) {
		t.Fatalf("Conn of a claim of the old way = %v, %t; want the connection beneath the layer", conn, ok)
	}
	if err := conn.Prompt(context.Background(), runtime.NewSend("d-1"), "take this task"); err != nil || inner.prompts != 1 {
		t.Fatalf("the old way's send = %v with %d prompts; want it carried through", err, inner.prompts)
	}
}

func TestAnAgentRunWhoseLauncherIsGoneHoldsNoConnection(t *testing.T) {
	t.Parallel()
	conns := Conns(fakeConns{}, fakeRuns{agentToken: agentRun}, &fakeLauncher{gone: true})
	if conn, ok := conns.Conn(agentToken); ok {
		t.Fatalf("Conn = %v, true; want no connection while the pod's launcher is away", conn)
	}
}

// A claim that left this way, or whose launcher now runs another generation, must not lose the
// connection it has: the layer then answers with the one beneath it.
func TestARecordOfARunTheLauncherNoLongerHasLeavesTheConnectionBeneathIt(t *testing.T) {
	t.Parallel()
	conns, inner := layer(t, &fakeLauncher{gone: true})
	conn, ok := conns.Conn(agentToken)
	if !ok || conn != runtime.Conn(inner) {
		t.Fatalf("Conn = %v, %t; want the connection beneath the layer", conn, ok)
	}
}

func TestTheRegistryKeepsTheNewestRunOfAClaim(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	if _, ok := r.AgentRun(agentToken); ok {
		t.Fatal("a claim with no record reads a run")
	}
	r.Ordered(agentToken, Run{Generation: 7, PodUID: "pod-1"})
	r.Ordered(agentToken, Run{Generation: 6, PodUID: "pod-0"})
	if run, ok := r.AgentRun(agentToken); !ok || run.Generation != 7 {
		t.Fatalf("after a word of an older run the claim reads %+v, %t; want generation 7", run, ok)
	}
	r.Ordered(agentToken, Run{Generation: 8, PodUID: "pod-2"})
	if run, _ := r.AgentRun(agentToken); run.Generation != 8 || run.PodUID != "pod-2" {
		t.Fatalf("after the next order the claim reads %+v, want generation 8 in pod-2", run)
	}
	r.Forget(agentToken)
	if _, ok := r.AgentRun(agentToken); ok {
		t.Fatal("a forgotten claim still reads a run")
	}
}

func TestTheLayerSendsNoTaskAndCompactsNothing(t *testing.T) {
	t.Parallel()
	conns, inner := layer(t, &fakeLauncher{sequence: 9})
	conn := agentConnOf(t, conns)
	err := conn.Prompt(context.Background(), runtime.NewSend("d-1"), "take this task")
	if err == nil {
		t.Error("the layer took a send; want it refused, because this agent reads its task from Dispatch")
	}
	if errors.Is(err, runtime.ErrPromptRefused) || runtime.RefusalOutcome(err) != runtime.OutcomeUnrecognised {
		t.Errorf("the refusal %v reads as an answer of the agent, so a compaction that runs would count as a turn with work", err)
	}
	if err := conn.Compact(context.Background(), "", time.Minute); err == nil {
		t.Error("the layer took a compaction; want it refused")
	}
	if err := conn.Shutdown(context.Background()); err == nil {
		t.Error("the layer took a shutdown; want it refused")
	}
	if inner.prompts != 0 {
		t.Errorf("%d sends reached the connection beneath the layer, want none", inner.prompts)
	}
}

func TestTheLayerReadsTheTurnOfTheLaunchersAgent(t *testing.T) {
	t.Parallel()
	for _, turn := range []string{"", "turn-1"} {
		conns, _ := layer(t, &fakeLauncher{sequence: 9, turn: turn})
		state, err := agentConnOf(t, conns).GetState(context.Background())
		if err != nil || state.IsStreaming != (turn != "") {
			t.Fatalf("GetState with the turn %q = %+v, %v; want IsStreaming=%t", turn, state, err, turn != "")
		}
	}
}

func TestTheLayerCarriesTheLoginToTheLauncherWithItsRun(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{sequence: 9, token: "a-pod-token"}
	conns, _ := layer(t, launcher)
	conn := agentConnOf(t, conns)
	if err := conn.AgentSecretsEnrollment(context.Background(), "enrollment-1"); err != nil {
		t.Fatal(err)
	}
	token, err := conn.AgentSecretsToken(context.Background())
	if err != nil || token != "a-pod-token" {
		t.Fatalf("AgentSecretsToken = %q, %v; want the launcher's answer", token, err)
	}
	if launcher.enrollment != "enrollment-1" || len(launcher.asked) != 2 {
		t.Fatalf("the launcher was asked %+v for enrollment %q; want both calls", launcher.asked, launcher.enrollment)
	}
	for _, run := range launcher.asked {
		if run != agentRun {
			t.Fatalf("a call named the run %+v, want %+v: a launcher refuses a request that is not its present run", run, agentRun)
		}
	}
}

func TestTheLayerLeavesTheWorkspaceToTheLauncherAndCountsNoModels(t *testing.T) {
	t.Parallel()
	conns, _ := layer(t, &fakeLauncher{sequence: 9})
	conn := agentConnOf(t, conns)
	if _, err := conn.WorkspaceWork(context.Background(), "LEGION-301", time.Minute, nil); !errors.Is(err, runtime.ErrShimCannotReadWorkspace) || !errors.Is(err, ErrLauncherReadsWorkspace) {
		t.Errorf("WorkspaceWork = %v, want ErrShimCannotReadWorkspace and ErrLauncherReadsWorkspace, which send the reader to the launcher", err)
	}
	if _, err := conn.ReadUnpushed(context.Background(), runtime.UnpushedRead{Issue: "LEGION-301"}, time.Minute); !errors.Is(err, runtime.ErrShimCannotReadWorkspace) || !errors.Is(err, ErrLauncherReadsWorkspace) {
		t.Errorf("ReadUnpushed = %v, want ErrShimCannotReadWorkspace and ErrLauncherReadsWorkspace", err)
	}
	if _, err := conn.ModelTotals(context.Background()); !errors.Is(err, stream.ErrNoModelTotals) {
		t.Errorf("ModelTotals = %v, want ErrNoModelTotals, which the workflow reads as a run that is not counted", err)
	}
}

func TestTheLayersSequenceIsTheLaunchersConnection(t *testing.T) {
	t.Parallel()
	conns, _ := layer(t, &fakeLauncher{sequence: 11})
	if got := agentConnOf(t, conns).Sequence(); got != 11 {
		t.Fatalf("Sequence = %d, want the launcher connection's own number 11", got)
	}
}
