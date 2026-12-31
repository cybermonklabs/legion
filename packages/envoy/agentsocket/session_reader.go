package agentsocket

import (
	"context"

	"github.com/sjawhar/envoy/agentsession"
)

var (
	_ agentsession.SocketSessionReader = ReadSession
	_ agentsession.SocketSessionReader = (*Client)(nil).ReadSession
)

// ReadSession is an agentsession.SocketSessionReader: one GET /session to the socket at path
// through a new Client with its default 10 s bound. A failed read returns the Client's *Error
// unchanged, such as not_connected for a socket that does not answer within the bound, or
// CANCELLED when ctx ends first.
func ReadSession(ctx context.Context, path string) (agentsession.SocketSession, error) {
	return New(Options{Path: path}).ReadSession(ctx, path)
}

// ReadSession is an agentsession.SocketSessionReader that reads the session through c, so that the
// session c binds is the one the caller resolves, and a later answer for another session is
// SESSION_CHANGED. It reads only c's own socket: for another socket it sends nothing and returns
// invalid.
func (c *Client) ReadSession(ctx context.Context, socket string) (agentsession.SocketSession, error) {
	if socket != c.options.Path {
		return agentsession.SocketSession{}, &Error{Code: "invalid", Applied: "no", Detail: "this client reads the socket " + c.options.Path + ", not " + socket}
	}
	session, err := c.Session(ctx)
	if err != nil {
		return agentsession.SocketSession{}, err
	}
	return session.SocketSession(), nil
}

// SocketSession gives the session and the form of reply_address: ReplyAbsent with no member,
// ReplyNull for null, ReplyGiven with the string.
func (s Session) SocketSession() agentsession.SocketSession {
	answer := agentsession.SocketSession{Session: s.Session, Reply: agentsession.ReplyAbsent}
	if s.ReplyAddress.Present {
		answer.Reply = agentsession.ReplyNull
		if s.ReplyAddress.Value != nil {
			answer.Reply, answer.ReplyAddress = agentsession.ReplyGiven, *s.ReplyAddress.Value
		}
	}
	return answer
}
