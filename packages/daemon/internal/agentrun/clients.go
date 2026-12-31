package agentrun

import (
	"cmp"
	"net"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

type nobody struct{}

func (nobody) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (nobody) Close() error              { return nil }
func (nobody) Addr() net.Addr            { return nil }

type asked struct{ *runner }

func (a asked) Stop(turn string) {
	a.watchers.Go(func() {
		a.stop(a.life, launcherwire.StopRequest{Conversation: a.current(), Turn: turn}, launcherwire.StopTimeout, a.journal.Stop)
	})
}

func (t *turn) messageID() string {
	if t.kind == journal.KindProgram {
		return ""
	}
	return cmp.Or(t.message, t.id)
}

func (t *turn) stopReason() acp.StopReason {
	switch {
	case t.stopped, t.ending.Reason == launcherwire.EndReasonStopped:
		return acp.StopReasonCancelled
	case t.ending.Reason == launcherwire.EndReasonCompleted:
		return cmp.Or(t.reason, acp.StopReasonEndTurn)
	case t.ending.Reason == launcherwire.EndReasonFailed:
		return legionacp.StopReasonFailed
	default:
		return legionacp.StopReasonInterrupted
	}
}
