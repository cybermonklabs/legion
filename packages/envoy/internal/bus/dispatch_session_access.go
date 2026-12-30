package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// DispatchSessionAccessSubject is where a listener in the cluster asks Dispatch about a session's credential.
const DispatchSessionAccessSubject = "dispatch.session-access.v1"

// DispatchSessionAccessSubjects holds the subject of the cluster and that of each edge (EdgeSessionAccessSubject).
const DispatchSessionAccessSubjects = "dispatch.session-access.>"

// DispatchSessionAccessQueue shares the requests among Dispatch processes.
const DispatchSessionAccessQueue = "dispatch-session-access"

// DispatchSessionAccessReplyPrefix starts each reply subject of a listener in the cluster. No session's grant and no
// edge listener's reaches it.
const DispatchSessionAccessReplyPrefix = "_INBOX_envoy._session_access."

// DispatchSessionAccessEdgeReplyPrefix starts each reply subject of an edge listener, whose machine's token follows
// (EdgeSessionAccessReplyPrefix). An answer there holds no content of an item.
const DispatchSessionAccessEdgeReplyPrefix = "_INBOX_envoy._session_access_edge."

const (
	edgeSessionAccessPrefix = "dispatch.session-access.edge."
	edgeSessionAccessSuffix = ".v1"
)

// EdgeSessionAccessSubject is where the edge listener of machineID asks, which its grant alone publishes.
// ListenerSpelling makes the id one token, so no id reaches another machine's subject.
func EdgeSessionAccessSubject(machineID string) string {
	return edgeSessionAccessPrefix + ListenerSpelling(machineID) + edgeSessionAccessSuffix
}

// EdgeSessionAccessReplyPrefix starts the reply subjects of the edge listener of machineID, which its grant alone
// subscribes. ListenerSpelling makes the id one token, so no id reaches another machine's answers.
func EdgeSessionAccessReplyPrefix(machineID string) string {
	return DispatchSessionAccessEdgeReplyPrefix + ListenerSpelling(machineID) + "."
}

const dispatchSessionAccessTimeout = 5 * time.Second

const dispatchSessionAccessServeTimeout = 4 * time.Second

// ErrAuthorizationAnswerMissing marks the error of a listener that cannot learn whether a receiver may have an item: it
// cannot read whether anything is restricted, Dispatch does not answer, or Dispatch answers ErrItemUndecided. Neither a
// refusal nor any other error that Dispatch answers is one.
var ErrAuthorizationAnswerMissing = errors.New("no answer says whether the receiver may have the item")

// ErrItemUndecided is the ErrAuthorizationAnswerMissing of one item, which Dispatch cannot judge yet while it judges others.
// So an item that waits for it holds back no other item of its receiver.
var ErrItemUndecided = fmt.Errorf("%w: Dispatch cannot judge it yet", ErrAuthorizationAnswerMissing)

const dispatchSessionAccessConcurrent = 16

// DispatchSessionAccessRequest reports a credential use when it holds no item, and otherwise asks without recording a use
// whether the session may receive one: the Item that it holds, or the Named one, which is lost or too large to ask with.
// An answer about a Named item covers no word of it. ServeDispatchSessionAccess sets AtEdge from the subject that the
// request came on: no request can say it of itself.
type DispatchSessionAccessRequest struct {
	Session    string                          `json:"session"`
	Credential *listenerwire.SessionCredential `json:"credential"`
	Item       *contracts.Envelope             `json:"item,omitempty"`
	Named      *listenerwire.SessionAccessItem `json:"named,omitempty"`
	AtEdge     bool                            `json:"-"`
}

func (request DispatchSessionAccessRequest) asks() bool {
	return request.Item != nil || request.Named != nil
}

func (request DispatchSessionAccessRequest) valid() bool {
	return request.Session != "" && (request.Item == nil || request.Named == nil)
}

// DispatchSessionAccessAnswer is Dispatch's answer. Settled is false while a later identical use
// can still place the session. Payload and PayloadSummary replace those of an allowed item for its
// receiver, and each is empty where the item keeps its own. OmitInReplyTo is true where the item's
// InReplyTo names what its receiver may not read; without a Payload the listener takes that reference
// out of the item's own. SeesAll is true where the receiver may read every row, so that nothing in the
// item's envelope is hidden from it either: Dispatch judges the event alone, and an item without a
// Payload can still name a hidden session beside it. Undecided is true where Dispatch cannot judge the
// item yet, and Error is set beside it for a listener that does not read it. An edge listener gets no
// content and no SeesAll: PartHidden is true where its item is refused because a Payload or a
// PayloadSummary would have changed it. A new field stays in the cluster until verdict names it.
type DispatchSessionAccessAnswer struct {
	Allowed        bool   `json:"allowed"`
	Settled        bool   `json:"settled"`
	Payload        string `json:"payload,omitempty"`
	PayloadSummary string `json:"payload_summary,omitempty"`
	OmitInReplyTo  bool   `json:"omit_in_reply_to,omitempty"`
	PartHidden     bool   `json:"part_hidden,omitempty"`
	SeesAll        bool   `json:"sees_all,omitempty"`
	Undecided      bool   `json:"undecided,omitempty"`
	Error          string `json:"error,omitempty"`
}

func (answer DispatchSessionAccessAnswer) verdict() DispatchSessionAccessAnswer {
	changes := answer.Payload != "" || answer.PayloadSummary != ""
	allowed := answer.Allowed && !changes
	return DispatchSessionAccessAnswer{
		Allowed: allowed, Settled: answer.Settled, PartHidden: answer.Allowed && changes, OmitInReplyTo: allowed && answer.OmitInReplyTo,
		Undecided: answer.Undecided, Error: answer.Error,
	}
}

// DispatchSessionAccess asks Dispatch over one client's connection.
type DispatchSessionAccess struct {
	client           *Client
	subject, replies string
	missing          *metrics.Counter
}

// NewDispatchSessionAccess asks over client as a listener in the cluster.
func NewDispatchSessionAccess(client *Client) *DispatchSessionAccess {
	return &DispatchSessionAccess{client: client, subject: DispatchSessionAccessSubject, replies: DispatchSessionAccessReplyPrefix}
}

// NewEdgeDispatchSessionAccess asks over client as the edge listener of machineID.
func NewEdgeDispatchSessionAccess(client *Client, machineID string) *DispatchSessionAccess {
	return &DispatchSessionAccess{client: client, subject: EdgeSessionAccessSubject(machineID), replies: EdgeSessionAccessReplyPrefix(machineID)}
}

const (
	sessionAccessNoAnswer  = "no_answer"
	sessionAccessUndecided = "undecided"
)

// CountMissingAnswers counts on registry each question about an item that ends in ErrAuthorizationAnswerMissing. A caller
// calls it before the first Request.
func (s *DispatchSessionAccess) CountMissingAnswers(registry *metrics.Registry) {
	s.missing = registry.NewCounter("envoy_session_access_answers_missing_total",
		"Questions to Dispatch whether a session may have an item that ended without a decision, by reason: no_answer, Dispatch did not answer in time or could not be asked; undecided, Dispatch answered that it cannot judge the item yet. The item waits, and the question is asked again")
	for _, reason := range []string{sessionAccessNoAnswer, sessionAccessUndecided} {
		s.missing.Declare([2]string{"reason", reason})
	}
}

// Request answers once Dispatch does, and by the end of ctx or of its own limit. An error authorizes nothing. It is a
// MessageTooLargeError where the request does not fit the server's max payload. It is ErrAuthorizationAnswerMissing where
// Dispatch did not answer, but not where ctx ended first, which says nothing of Dispatch, and ErrItemUndecided where
// Dispatch answered that it cannot judge the item yet.
func (s *DispatchSessionAccess) Request(ctx context.Context, request DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	answer, err := s.request(ctx, request)
	if request.asks() && errors.Is(err, ErrAuthorizationAnswerMissing) {
		reason := sessionAccessNoAnswer
		if errors.Is(err, ErrItemUndecided) {
			reason = sessionAccessUndecided
		}
		s.missing.Inc([2]string{"reason", reason})
	}
	return answer, err
}

func (s *DispatchSessionAccess) request(ctx context.Context, request DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return DispatchSessionAccessAnswer{}, err
	}
	question := &nats.Msg{Subject: s.subject, Data: data}
	if err := s.client.checkSend(question); err != nil {
		return DispatchSessionAccessAnswer{}, err
	}
	asking, cancel := clock.WithShownTimeout(s.client.ownClock(), ctx, dispatchSessionAccessTimeout)
	defer cancel()
	message, err := askOnOwnReply(asking, s.client, repliesUnder(s.replies), question)
	if err != nil {
		err = s.client.refused(err, question)
		if ctx.Err() != nil || errors.Is(err, ErrTooLarge) {
			return DispatchSessionAccessAnswer{}, err
		}
		return DispatchSessionAccessAnswer{}, fmt.Errorf("%w: %w", ErrAuthorizationAnswerMissing, err)
	}
	var answer DispatchSessionAccessAnswer
	if err := json.Unmarshal(message.Data, &answer); err != nil {
		return DispatchSessionAccessAnswer{}, fmt.Errorf("session access answer: %w", err)
	}
	if answer.Undecided {
		return DispatchSessionAccessAnswer{}, ErrItemUndecided
	}
	if answer.Error != "" {
		return DispatchSessionAccessAnswer{}, errors.New(answer.Error)
	}
	return answer, nil
}

func dispatchSessionAccessAsker(msg *nats.Msg) (atEdge, own bool) {
	if msg.Subject == DispatchSessionAccessSubject {
		return false, asksUnder(msg, DispatchSessionAccessReplyPrefix)
	}
	machine, own := edgeAsker(msg, edgeSessionAccessPrefix, edgeSessionAccessSuffix, DispatchSessionAccessEdgeReplyPrefix)
	return machine != "", own
}

type sessionAccessPool struct{ atEdge, item bool }

// ServeDispatchSessionAccess answers requests with handle until ctx ends or the returned stop is
// called. It takes client's one core subscription. A request whose subject is no asker's, or whose
// reply address is not that asker's own, is neither judged nor answered. Both are read from the
// message: a push consumer has the server deliver a stored message on any subject, under its stream
// subject and with an acknowledgement for a reply. The edges have slots of their own, so a
// broken-in one keeps no listener of the cluster from an answer. A question about an item that finds
// no free slot is answered as undecided, since that says nothing of the item. The asker learns an
// ErrItemUndecided of handle, and of any other error only that there was one. The context of handle
// ends before the asker's own wait does, so an item that Dispatch cannot judge in time gets
// Dispatch's error, and its listener does not take it for one that nobody answered.
func ServeDispatchSessionAccess(ctx context.Context, client *Client, handle func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error)) (func(), error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	slots := map[sessionAccessPool]chan struct{}{}
	for _, pool := range []sessionAccessPool{{}, {item: true}, {atEdge: true}, {atEdge: true, item: true}} {
		slots[pool] = make(chan struct{}, dispatchSessionAccessConcurrent)
	}
	var running sync.WaitGroup
	var mu sync.Mutex
	stopped := false
	respond := func(msg *nats.Msg, atEdge bool, answer DispatchSessionAccessAnswer) {
		if atEdge {
			answer = answer.verdict()
		}
		if data, err := json.Marshal(answer); err == nil {
			_ = msg.Respond(data)
		}
	}
	serve := func(msg *nats.Msg, request DispatchSessionAccessRequest) {
		call, done := context.WithTimeout(serviceCtx, dispatchSessionAccessServeTimeout)
		defer done()
		answer, err := handle(call, request)
		switch {
		case errors.Is(err, ErrItemUndecided):
			answer = DispatchSessionAccessAnswer{Undecided: true, Error: "session access undecided"}
		case err != nil:
			slog.Warn("session access request failed", slog.String("session_id", request.Session), slog.String("error", err.Error()))
			answer = DispatchSessionAccessAnswer{Error: "session access unavailable"}
		}
		respond(msg, request.AtEdge, answer)
	}
	begin := func(msg *nats.Msg, request DispatchSessionAccessRequest) (busy bool) {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return false
		}
		pool := slots[sessionAccessPool{atEdge: request.AtEdge, item: request.asks()}]
		select {
		case pool <- struct{}{}:
			running.Go(func() {
				defer func() { <-pool }()
				serve(msg, request)
			})
			return false
		default:
			return true
		}
	}
	sub, err := client.SubscribeCore(DispatchSessionAccessSubjects, func(msg *nats.Msg) {
		atEdge, own := dispatchSessionAccessAsker(msg)
		if !own {
			return
		}
		var request DispatchSessionAccessRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || !request.valid() {
			respond(msg, atEdge, DispatchSessionAccessAnswer{Error: "invalid session access request"})
			return
		}
		request.AtEdge = atEdge
		if busy := begin(msg, request); busy {
			respond(msg, atEdge, DispatchSessionAccessAnswer{Undecided: request.asks(), Error: "session access busy"})
		}
	}, DispatchSessionAccessQueue)
	end := sync.OnceFunc(func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		cancel()
		_ = client.UnsubscribeCore(sub)
		running.Wait()
	})
	if err != nil {
		client.releaseFailed(coreSubscription, DispatchSessionAccessSubjects)
		end()
		return nil, err
	}
	detach := context.AfterFunc(ctx, end)
	return func() {
		detach()
		end()
	}, nil
}
