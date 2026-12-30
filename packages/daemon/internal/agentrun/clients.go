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
		a.stop(a.life, launcherwire.StopRequest{Conversation: a.current(), Turn: turn})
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
	case t.stopped:
		return acp.StopReasonCancelled
	case t.ending.Reason == launcherwire.EndReasonCompleted && t.reason != "":
		return t.reason
	default:
		return stopReason(t.ending.Reason)
	}
}

func stopReason(reason launcherwire.EndReason) acp.StopReason {
	switch reason {
	case launcherwire.EndReasonCompleted:
		return acp.StopReasonEndTurn
	case launcherwire.EndReasonStopped:
		return acp.StopReasonCancelled
	case launcherwire.EndReasonFailed:
		return legionacp.StopReasonFailed
	default:
		return legionacp.StopReasonInterrupted
	}
}
