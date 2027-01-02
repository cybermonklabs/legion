package agentsession

import (
	"context"
	"errors"
	"fmt"
)

// ReplyState is the form of reply_address in the socket's GET /session answer.
type ReplyState uint8

const (
	// ReplyAbsent is an answer without reply_address, from an older socket: a direct message
	// names the session.
	ReplyAbsent ReplyState = iota
	// ReplyGiven is a reply_address string: a direct message names it.
	ReplyGiven
	// ReplyNull is reply_address null: a direct message names no session.
	ReplyNull
)

// SocketSession is the part of the socket's GET /session answer that names the session: the
// session, the form of reply_address and, for ReplyGiven, its value.
type SocketSession struct {
	Session      string
	Reply        ReplyState
	ReplyAddress string
}

// SocketSessionReader reads GET /session from the socket at path socket.
type SocketSessionReader func(ctx context.Context, socket string) (SocketSession, error)

var (
	// ErrSocketSessionUnavailable is the cause when the caller gave no SocketSessionReader.
	ErrSocketSessionUnavailable = errors.New("this program cannot read the agent socket's session")
	// ErrGoHarnessWithoutSocket is the environment's usage error: the Go harness kind without
	// a socket.
	ErrGoHarnessWithoutSocket = errors.New(SocketKindVar + "=" + GoHarnessKind + " is set without " + SocketVar)
	// ErrNoSocket is WithSocketSession on a Detection without a socket.
	ErrNoSocket = errors.New(SocketVar + " is not set, so no socket names the session")
	// ErrInvalidSocketSession is a GET /session answer whose session is not a session id, or
	// whose reply address is given and empty.
	ErrInvalidSocketSession = errors.New("the agent socket's GET /session answer names no valid session")
)

// SocketSessionError is a failed read of the session of the socket at path Socket. No session
// variable stands in for the socket's answer.
type SocketSessionError struct {
	Socket string
	Err    error
}

func (e *SocketSessionError) Error() string {
	return fmt.Sprintf("read the session of the agent socket %s (%s): %v; no session variable stands in for it", e.Socket, SocketVar, e.Err)
}

func (e *SocketSessionError) Unwrap() error { return e.Err }

// WithSocketSession is d with the owner session and reply address of the socket's answer: the
// reply address is the session when the answer has none, the given string, or none for null.
func (d Detection) WithSocketSession(answer SocketSession) (Detection, error) {
	if d.Socket == "" {
		return d, ErrNoSocket
	}
	id, ok := SessionID(answer.Session)
	if !ok {
		return d, ErrInvalidSocketSession
	}
	reply := ""
	switch answer.Reply {
	case ReplyAbsent:
		reply = id
	case ReplyGiven:
		if answer.ReplyAddress == "" {
			return d, ErrInvalidSocketSession
		}
		reply = answer.ReplyAddress
	case ReplyNull:
	default:
		return d, fmt.Errorf("%w: reply_address of unknown form %d", ErrInvalidSocketSession, answer.Reply)
	}
	d.Session, d.ReplyAddress = id, reply
	d.Reason = SocketVar + " is set: the socket names the session " + id
	switch {
	case reply == "":
		d.Reason += " and no reply address"
	case reply != id:
		d.Reason += " and the reply address " + reply
	}
	return d, nil
}

// Resolve is Detect, then, with a socket, the socket's session read by read. A failed read is a
// *SocketSessionError, and the Detection names no session. Without a socket, read is not called;
// the Go harness kind without a socket is ErrGoHarnessWithoutSocket.
func Resolve(ctx context.Context, lookup Lookup, ancestry Ancestry, read SocketSessionReader) (Detection, error) {
	d := Detect(lookup, ancestry)
	if d.Socket == "" {
		if d.GoHarness {
			return d, ErrGoHarnessWithoutSocket
		}
		return d, nil
	}
	if read == nil {
		return d, &SocketSessionError{Socket: d.Socket, Err: ErrSocketSessionUnavailable}
	}
	answer, err := read(ctx, d.Socket)
	if err != nil {
		return d, &SocketSessionError{Socket: d.Socket, Err: err}
	}
	resolved, err := d.WithSocketSession(answer)
	if err != nil {
		return d, &SocketSessionError{Socket: d.Socket, Err: err}
	}
	return resolved, nil
}
