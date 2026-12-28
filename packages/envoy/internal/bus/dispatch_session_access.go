package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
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

const dispatchSessionAccessConcurrent = 16

// DispatchSessionAccessRequest reports a credential use when Item is nil, and otherwise
// authorizes an item without recording a use. ServeDispatchSessionAccess sets AtEdge from the
// subject that the request came on: no request can say it of itself.
type DispatchSessionAccessRequest struct {
	Session    string                          `json:"session"`
	Credential *listenerwire.SessionCredential `json:"credential"`
	Item       *contracts.Envelope             `json:"item,omitempty"`
	AtEdge     bool                            `json:"-"`
}

// DispatchSessionAccessAnswer is Dispatch's answer. Settled is false while a later identical use
// can still place the session. Payload and PayloadSummary replace those of an allowed item for its
// receiver, and each is empty where the item keeps its own. OmitInReplyTo is true where the item's
// InReplyTo names what its receiver may not read; without a Payload the listener takes that reference
// out of the item's own (contracts.WithoutReplyParent). An edge listener gets neither content:
// PartHidden is true where its item is refused because one of the two would have changed it.
type DispatchSessionAccessAnswer struct {
	Allowed        bool   `json:"allowed"`
	Settled        bool   `json:"settled"`
	Payload        string `json:"payload,omitempty"`
	PayloadSummary string `json:"payload_summary,omitempty"`
	OmitInReplyTo  bool   `json:"omit_in_reply_to,omitempty"`
	PartHidden     bool   `json:"part_hidden,omitempty"`
	Error          string `json:"error,omitempty"`
}

// verdict is what the answer tells an edge listener. It names each field that it keeps, so a new one that holds
// content stays in the cluster until someone adds it here.
func (answer DispatchSessionAccessAnswer) verdict() DispatchSessionAccessAnswer {
	changes := answer.Payload != "" || answer.PayloadSummary != ""
	allowed := answer.Allowed && !changes
	return DispatchSessionAccessAnswer{
		Allowed: allowed, Settled: answer.Settled, PartHidden: answer.Allowed && changes, OmitInReplyTo: allowed && answer.OmitInReplyTo,
		Error: answer.Error,
	}
}

// DispatchSessionAccess asks Dispatch over one client's connection.
type DispatchSessionAccess struct {
	client           *Client
	subject, replies string
}

// NewDispatchSessionAccess asks over client as a listener in the cluster.
func NewDispatchSessionAccess(client *Client) *DispatchSessionAccess {
	return &DispatchSessionAccess{client: client, subject: DispatchSessionAccessSubject, replies: DispatchSessionAccessReplyPrefix}
}

// NewEdgeDispatchSessionAccess asks over client as the edge listener of machineID.
func NewEdgeDispatchSessionAccess(client *Client, machineID string) *DispatchSessionAccess {
	return &DispatchSessionAccess{client: client, subject: EdgeSessionAccessSubject(machineID), replies: EdgeSessionAccessReplyPrefix(machineID)}
}

// Request answers once Dispatch does. An error authorizes nothing.
func (s *DispatchSessionAccess) Request(ctx context.Context, request DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchSessionAccessTimeout)
	defer cancel()
	var answer DispatchSessionAccessAnswer
	data, err := json.Marshal(request)
	if err != nil {
		return answer, err
	}
	conn := s.client.Connection()
	if conn == nil {
		return answer, errors.New("session access: no NATS connection")
	}
	reply := s.replies + rand.Text()
	sub, err := conn.SubscribeSync(reply)
	if err != nil {
		return answer, Reconnecting(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(s.subject, reply, data); err != nil {
		return answer, Reconnecting(err)
	}
	msg, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return answer, err
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return DispatchSessionAccessAnswer{}, fmt.Errorf("session access answer: %w", err)
	}
	if answer.Error != "" {
		return DispatchSessionAccessAnswer{}, errors.New(answer.Error)
	}
	return answer, nil
}

// dispatchSessionAccessAsker reads who asks from the subject that msg itself carries, and whether its reply address is
// one of that asker's own. The subscription that msg came on says neither: a push consumer has the server deliver a
// stored message on any subject, under its stream subject and with an acknowledgement for a reply.
func dispatchSessionAccessAsker(msg *nats.Msg) (atEdge, own bool) {
	replies := DispatchSessionAccessReplyPrefix
	if msg.Subject != DispatchSessionAccessSubject {
		machine, edge := strings.CutPrefix(msg.Subject, edgeSessionAccessPrefix)
		machine, whole := strings.CutSuffix(machine, edgeSessionAccessSuffix)
		if !edge || !whole || machine == "" || strings.Contains(machine, ".") {
			return false, false
		}
		atEdge, replies = true, DispatchSessionAccessEdgeReplyPrefix+machine+"."
	}
	token, own := strings.CutPrefix(msg.Reply, replies)
	return atEdge, own && token != "" && !strings.Contains(token, ".")
}

// ServeDispatchSessionAccess answers requests with handle until the returned stop is called. It
// takes client's one core subscription. A request whose subject is no asker's, or whose reply
// address is not that asker's own, is neither judged nor answered.
func ServeDispatchSessionAccess(ctx context.Context, client *Client, handle func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error)) (func(), error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	reportSlots := make(chan struct{}, dispatchSessionAccessConcurrent)
	itemSlots := make(chan struct{}, dispatchSessionAccessConcurrent)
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
	serve := func(msg *nats.Msg, atEdge bool) {
		var request DispatchSessionAccessRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || request.Session == "" {
			respond(msg, atEdge, DispatchSessionAccessAnswer{Error: "invalid session access request"})
			return
		}
		request.AtEdge = atEdge
		call, done := context.WithTimeout(serviceCtx, dispatchSessionAccessTimeout)
		defer done()
		answer, err := handle(call, request)
		if err != nil {
			slog.Warn("session access request failed", slog.String("session_id", request.Session), slog.String("error", err.Error()))
			answer = DispatchSessionAccessAnswer{Error: "session access unavailable"}
		}
		respond(msg, atEdge, answer)
	}
	sub, err := client.SubscribeCore(DispatchSessionAccessSubjects, func(msg *nats.Msg) {
		atEdge, own := dispatchSessionAccessAsker(msg)
		if !own {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		slots := reportSlots
		var request DispatchSessionAccessRequest
		if json.Unmarshal(msg.Data, &request) == nil && request.Item != nil {
			slots = itemSlots
		}
		select {
		case slots <- struct{}{}:
			running.Go(func() {
				defer func() { <-slots }()
				serve(msg, atEdge)
			})
		default:
			respond(msg, atEdge, DispatchSessionAccessAnswer{Error: "session access busy"})
		}
	}, DispatchSessionAccessQueue)
	if err != nil {
		cancel()
		return nil, err
	}
	return func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		cancel()
		_ = sub.Unsubscribe()
		running.Wait()
	}, nil
}
