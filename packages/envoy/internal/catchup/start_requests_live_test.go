//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	startAnswerWait   = 10 * time.Second
	startNoAnswerWait = 2 * time.Second
)

var startCallers = rigConfig{daemonTokens: []string{infraToken}, dispatchIdentities: []string{dispatchIdentity}}

type startRequest struct {
	name    string
	conn    *natsgo.Conn
	subject string
	body    func() []byte
	refusal func(*natsgo.Msg) (string, error)
	// storedRead is whether only a replica that covers a rate slot takes the request.
	storedRead bool
}

func startRequests(t *testing.T, r *rig, c *contextClient) []startRequest {
	t.Helper()
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
	after := uint64(0)
	session := func(verb listenerwire.CatchupVerb, refusal func(*natsgo.Msg) (string, error), body func() []byte) startRequest {
		return startRequest{name: string(verb), conn: c.conn, subject: c.subject(verb), body: body, refusal: refusal, storedRead: verb == listenerwire.CatchupVerbRead}
	}
	requests := []startRequest{
		session(listenerwire.CatchupVerbRegister, contextRefusal[listenerwire.CatchupRegisterResult], func() []byte {
			return encode(t, c.registerRequest(betaTopic))
		}),
		session(listenerwire.CatchupVerbTail, wireRefusal[listenerwire.CatchupTailAnswer], func() []byte {
			return encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()})
		}),
		session(listenerwire.CatchupVerbFollow, contextRefusal[native.ContextCommitAnswer], func() []byte {
			return encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}})
		}),
		session(listenerwire.CatchupVerbUnfollow, contextRefusal[native.ContextCommitAnswer], func() []byte {
			return encode(t, listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}})
		}),
		session(listenerwire.CatchupVerbTexts, wireRefusal[listenerwire.CatchupTextsAnswer], func() []byte {
			return encode(t, listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: topicDigests(t, []string{betaTopic})})
		}),
		session(listenerwire.CatchupVerbCatchup, wireRefusal[listenerwire.CatchupCatchupAnswer], func() []byte {
			return encode(t, own(newRequestID(), 0))
		}),
		session(listenerwire.CatchupVerbInherited, wireRefusal[listenerwire.CatchupInheritedAnswer], func() []byte {
			return encode(t, listenerwire.CatchupInheritedRequest{Request: newRequestID(), Progress: native.ProgressReport{}})
		}),
		session(listenerwire.CatchupVerbCharge, wireRefusal[listenerwire.CatchupChargeAnswer], func() []byte {
			return encode(t, listenerwire.CatchupChargeRequest{RequestID: newRequestID(), Source: senderbudget.AgentSource})
		}),
		session(listenerwire.CatchupVerbDeadLetter, wireRefusal[listenerwire.CatchupDeadLetterAnswer], func() []byte {
			return encode(t, listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxStreamID: r.writer.MailboxIdentity(), MailboxSeq: copied, StoredAt: r.storedAt(copied), Reason: "host_refused"})
		}),
		session(listenerwire.CatchupVerbRead, wireRefusal[listenerwire.CatchupStoredReadAnswer], func() []byte {
			return encode(t, readAfter(betaTopic, r.writer.NotificationsIdentity(), 0, 1))
		}),
		{
			name: "daemon read", storedRead: true, conn: r.cluster.Connect(t, 0, r.cluster.Daemon(t, infraToken)), subject: must(native.DaemonReadSubject(infraToken)),
			refusal: wireRefusal[listenerwire.CatchupDaemonReadAnswer],
			body: func() []byte {
				return encode(t, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: c.sid, ContextID: c.ctx, StreamID: r.writer.MailboxIdentity(), AfterSeq: &after, Max: 1})
			},
		},
		{
			name: "replay", conn: r.operator, subject: must(listenerwire.CatchupReplaySubject(replayOperator)),
			refusal: wireRefusal[listenerwire.CatchupReplayAnswer],
			body: func() []byte {
				return encode(t, listenerwire.CatchupReplayRequest{RequestID: newRequestID(), SessionID: c.sid, ContextID: c.ctx})
			},
		},
	}
	dispatch := r.cluster.Connect(t, 0, r.cluster.Dispatch(t, dispatchIdentity))
	requests = append(requests,
		startRequest{
			name: "Dispatch follows", conn: dispatch, subject: followsEndpoint(t), refusal: wireRefusal[listenerwire.CatchupDispatchFollowsAnswer],
			body: func() []byte { return encode(t, followsRequest(followsForms...)) },
		},
		startRequest{
			name: "Dispatch unfollow", conn: dispatch, subject: dispatchEndpoint(t), refusal: wireRefusal[listenerwire.CatchupDispatchUnfollowAnswer],
			body: func() []byte { return encode(t, removal(c.sid, newChangeID(), issueProjectForm)) },
		},
		session(listenerwire.CatchupVerbRetire, contextRefusal[native.ContextCommitAnswer], func() []byte {
			return encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()})
		}),
	)
	for _, verb := range listenerwire.AllCatchupVerbs {
		if !slices.ContainsFunc(requests, func(request startRequest) bool { return request.name == string(verb) }) {
			t.Fatalf("the verb %s has no request here: add one of its type", verb)
		}
	}
	return requests
}

func wireRefusal[Ans listenerwire.CatchupWireType](msg *natsgo.Msg) (string, error) {
	if err := decodes[Ans](msg.Data); err != nil {
		return "", err
	}
	var answer struct {
		Refusal *listenerwire.CatchupRefusal `json:"refusal"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Refusal == nil {
		return "", err
	}
	return string(answer.Refusal.Code), nil
}

func contextRefusal[R contextResult](msg *natsgo.Msg) (string, error) {
	reply, err := decodeContextReply[R](msg)
	switch {
	case err != nil:
		return "", err
	case reply.Refusal != nil:
		return reply.Refusal.Refused, nil
	case reply.Challenge != nil:
		return "with the " + reply.Challenge.Challenge.Reason + " challenge", nil
	}
	return reply.Error, nil
}

func (q startRequest) ask(t *testing.T, c *contextClient) (refusal string) {
	t.Helper()
	c.r.idleOf(c.sid, c.ctx)
	ctx, cancel := context.WithTimeout(testwait.Context(t), startAnswerWait)
	defer cancel()
	msg, err := q.conn.RequestWithContext(ctx, q.subject, q.body())
	if err != nil {
		t.Errorf("the %s request was not answered: %v", q.name, err)
		return ""
	}
	if refusal, err = q.refusal(msg); err != nil {
		t.Errorf("the %s request was answered %q, no answer of its type: %v", q.name, msg.Data, err)
	}
	return refusal
}

func answersEachRequest(t *testing.T, r *rig, covered bool) {
	t.Helper()
	r = r.on(t)
	c := r.contextOf(0, rigSession, 1)
	c.registered(betaTopic)
	for _, request := range startRequests(t, r, c) {
		if request.storedRead && !covered {
			continue
		}
		refusal := request.ask(t, c)
		for range unavailableRetries {
			if refusal != string(listenerwire.CatchupRefusalUnavailable) {
				break
			}
			refusal = request.ask(t, c)
		}
		if refusal != "" {
			t.Errorf("while the replica serves, the %s request was refused %s, want its result", request.name, refusal)
		}
	}
}

func answersNoRequest(t *testing.T, r *rig, what string) {
	t.Helper()
	r = r.on(t)
	requests := startRequests(t, r, r.contextOf(0, rigSession, 1))
	ctx, cancel := context.WithTimeout(testwait.Context(t), startNoAnswerWait)
	defer cancel()
	type outcome struct {
		msg *natsgo.Msg
		err error
	}
	outcomes := make([]chan outcome, len(requests))
	for i, request := range requests {
		outcomes[i] = make(chan outcome, 1)
		body := request.body()
		go func() {
			msg, err := request.conn.RequestWithContext(ctx, request.subject, body)
			outcomes[i] <- outcome{msg, err}
		}()
	}
	for i, request := range requests {
		got := testwait.Receive(t, "the end of the "+request.name+" request", outcomes[i])
		if errors.Is(got.err, natsgo.ErrNoResponders) {
			continue
		}
		answer := "with no answer"
		if got.msg != nil {
			answer = string(got.msg.Data)
		}
		t.Errorf("%s, the %s request ended %s (%v), want no responder", what, request.name, answer, got.err)
	}
}
