package proxy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// limitRefusal is why a call is refused by the check at its send. It is no *cutCall: the watch did
// not end the call, so the command's connection goes on.
type limitRefusal struct {
	call   call
	status int
	code   string
	why    string
	// removed is how many held values the read took out (readConnection).
	removed int
}

func (e *limitRefusal) Error() string { return e.why }

// underLimit is secret held to limit as well as to the limit of its own read. Neither lifts the other:
// each can have been read before the change that the other one saw.
func underLimit(secret requests.AirlockSecret, limit *requests.ChannelLimit) requests.AirlockSecret {
	switch {
	case limit == nil || !limit.Limited:
	case !secret.Limited:
		secret.Limited, secret.Channels = true, limit.Channels
	default:
		secret.Channels = slices.DeleteFunc(slices.Clone(secret.Channels), func(channel string) bool {
			return !slices.Contains(limit.Channels, channel)
		})
	}
	return secret
}

// asksAtSend is whether a call that carries name to host is checked again at its send (limitAtSend). What a
// call does at Slack cannot be taken back, so each call that a project holds is checked there, also one that
// carries a name which the policy does not mark as a Slack token. No other service's call is.
func asksAtSend(name requests.AirlockGrantName, host string) bool {
	if name.ChannelLimit != nil {
		return true
	}
	return !name.ProjectAsked.IsZero() &&
		(name.Slack || strings.EqualFold(host, slackAPIHost) || strings.EqualFold(host, slackFileHost))
}

// limitAtSend asks again whether Dispatch holds the call's person, whether the grant still gives the call's
// name, and which channels the name may post to, and answers a *limitRefusal where one of these no longer
// allows the call. The person is asked about first and afresh, so the read of the grant decides on that
// answer too. The grant's own read says which projects have to be asked about afresh. secret is the name's
// value under the limits read before, and body the body of r as the proxy read it.
func (s *Server) limitAtSend(ctx context.Context, info connInfo, chosen pair, way string, secret requests.AirlockSecret, r *http.Request, body []byte) error {
	reads, endReads := s.grantReads(ctx)
	defer endReads()
	refused := info.callFor(chosen)
	if status, code, why := s.holdRefusal(projectaccess.Fresh(reads), info.grant.Operator); status != 0 {
		return &limitRefusal{call: refused, status: status, code: code, why: why}
	}
	grant, removed, err := s.readConnection(reads, cmp.Or(info.handledBy, info.password))
	if err != nil {
		status, code, why := s.grantRefusal(reads, "connection", err)
		refused.ended = endedOf(err)
		return &limitRefusal{call: refused, status: status, code: code, why: why, removed: removed}
	}
	name, held := grant.Names[chosen.name]
	if !held {
		return &limitRefusal{call: refused, status: http.StatusForbidden, code: codeNoBoundName, why: chosen.name + " is no longer a name of this grant"}
	}
	secret = underLimit(secret, name.ChannelLimit)
	if !secret.Limited {
		return nil
	}
	if way != proxyrules.WaySwap {
		return &limitRefusal{call: refused, status: http.StatusForbidden, code: codeChannelNotAllowed, why: channelNotAllowed + ": this secret's way is " + way + ", not a header swap"}
	}
	post := r.WithContext(ctx)
	post.Body = io.NopCloser(bytes.NewReader(body))
	if _, _, why := slackPostAllowed(post, secret.Channels); why != "" {
		return &limitRefusal{call: refused, status: http.StatusForbidden, code: codeChannelNotAllowed, why: channelNotAllowed + ": " + why}
	}
	return nil
}

// holdBody reads r's body before anything of r leaves, and puts what it read in its place. A body
// longer than a post under a limit may be is not held: r then streams it and asks mayEnd before its last
// byte, so the service never has a whole call that mayEnd refuses. The start of such a body is answered,
// which is itself too long for a post under a limit. A read that failed fails again where the body is
// read next.
func holdBody(r *http.Request, mayEnd func() error) []byte {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	held, err := io.ReadAll(io.LimitReader(r.Body, maxSlackPostBody+1))
	if err == nil && len(held) <= maxSlackPostBody {
		r.Body = io.NopCloser(bytes.NewReader(held))
		return held
	}
	rest := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(held), r.Body), 32<<10)
	r.Body = &heldEnd{Closer: r.Body, rest: rest, mayEnd: mayEnd}
	return held
}

// heldEnd is a body whose last byte waits for mayEnd.
type heldEnd struct {
	io.Closer
	rest   *bufio.Reader
	mayEnd func() error
	ended  bool
}

func (b *heldEnd) Read(p []byte) (int, error) {
	if !b.ended {
		next, err := b.rest.Peek(2)
		if len(next) == 2 {
			return b.rest.Read(p[:min(len(p), b.rest.Buffered()-1)])
		}
		if !errors.Is(err, io.EOF) {
			return 0, err
		}
		if err := b.mayEnd(); err != nil {
			return 0, err
		}
		b.ended = true
	}
	return b.rest.Read(p)
}
