package agentrun

import (
	"cmp"
	"log/slog"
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

type admitting struct {
	net.Listener
	admit func(net.Conn) error
	log   *slog.Logger
}

func (l admitting) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		refused := l.admit(conn)
		if refused == nil {
			return conn, nil
		}
		_ = conn.Close()
		l.log.Warn("the socket for the agent's clients refused a connection", "error", refused)
	}
}

type asked struct{ *runner }

func sourcesOf(conversation journal.Conversation) legionacp.Sources {
	if conversation.New {
		return legionacp.Sources{Kind: legionacp.SourcesNone}
	}
	return legionacp.Sources{Kind: legionacp.SourcesIncomplete, Sessions: []string{}}
}

func (a asked) Stop(turn string) {
	a.watchers.Go(func() {
		a.stop(a.life, launcherwire.StopRequest{Conversation: a.current(), Turn: turn}, launcherwire.StopTimeout)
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
	case t.stopped, t.settled && t.ending.Reason != launcherwire.EndReasonCompleted, t.ending.Reason == launcherwire.EndReasonStopped:
		return acp.StopReasonCancelled
	case t.ending.Reason == launcherwire.EndReasonCompleted && t.reason != "":
		return t.reason
	default:
		return stopReason(*t.ending)
	}
}

func stopReason(ending journal.Ending) acp.StopReason {
	switch ending.Reason {
	case launcherwire.EndReasonCompleted:
		return acp.StopReasonEndTurn
	case launcherwire.EndReasonStopped:
		return acp.StopReasonCancelled
	case launcherwire.EndReasonFailed:
		if ending.Error.Code == journal.CodeModelRefused {
			return acp.StopReasonRefusal
		}
		return legionacp.StopReasonFailed
	default:
		return legionacp.StopReasonInterrupted
	}
}
