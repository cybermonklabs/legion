package agentsocket

import (
	"context"

	"github.com/sjawhar/envoy/agentsession"
)

var _ agentsession.SocketSessionReader = ReadSession

// ReadSession is an agentsession.SocketSessionReader: one GET /session to the socket at path
// through a new Client with its default 10 s bound, giving the session and the form of
// reply_address (ReplyAbsent with no member, ReplyNull for null, ReplyGiven with the string). A
// failed read returns the Client's *Error unchanged, such as not_connected for a socket that does
// not answer within the bound.
func ReadSession(ctx context.Context, path string) (agentsession.SocketSession, error) {
	session, err := New(Options{Path: path}).Session(ctx)
	if err != nil {
		return agentsession.SocketSession{}, err
	}
	answer := agentsession.SocketSession{Session: session.Session, Reply: agentsession.ReplyAbsent}
	if session.ReplyAddress.Present {
		answer.Reply = agentsession.ReplyNull
		if session.ReplyAddress.Value != nil {
			answer.Reply, answer.ReplyAddress = agentsession.ReplyGiven, *session.ReplyAddress.Value
		}
	}
	return answer, nil
}
