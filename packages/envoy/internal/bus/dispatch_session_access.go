package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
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

// ErrAuthorizationAnswerMissing marks the error of a listener that cannot learn whether a receiver may have an item: it
// cannot read whether anything is restricted, Dispatch does not answer, or Dispatch answers ErrItemUndecided. Neither a
// refusal nor any other error that Dispatch answers is one.
var ErrAuthorizationAnswerMissing = errors.New("no answer says whether the receiver may have the item")

// ErrItemUndecided is the ErrAuthorizationAnswerMissing of one item, which Dispatch cannot judge yet while it judges others.
// So an item that waits for it holds back no other item of its receiver.
var ErrItemUndecided = fmt.Errorf("%w: Dispatch cannot judge it yet", ErrAuthorizationAnswerMissing)

const dispatchSessionAccessConcurrent = 16

// SessionCredential is the credential facts a session receives under.
type SessionCredential struct {
	Person     string                 `json:"person"`
	Projects   []string               `json:"projects"`
	Broker     bool                   `json:"broker"`
	HeldTo     string                 `json:"held_to,omitempty"`
	SessionUse *oauthwire.NumberedUse `json:"session_use,omitempty"`
}

// Equal reports whether both name the same credential facts and exact broker evidence.
func (c SessionCredential) Equal(other SessionCredential) bool {
	return c.Person == other.Person && c.Broker == other.Broker && c.HeldTo == other.HeldTo &&
		slices.Equal(c.Projects, other.Projects) && reflect.DeepEqual(c.SessionUse, other.SessionUse)
}

// Clone answers a copy that shares no mutable credential evidence with c.
func (c SessionCredential) Clone() SessionCredential {
	c.Projects = slices.Clone(c.Projects)
	if c.SessionUse == nil {
		return c
	}
	use := *c.SessionUse
	use.Principal = cloneCredentialFact(use.Principal)
	use.Person = cloneCredentialFact(use.Person)
	use.Service = cloneCredentialFact(use.Service)
	use.HeldFor = cloneCredentialFact(use.HeldFor)
	use.ProjectScope = cloneCredentialFact(use.ProjectScope)
	use.Projects = cloneCredentialFact(use.Projects)
	if use.Projects != nil {
		*use.Projects = slices.Clone(*use.Projects)
	}
	use.FirstTokenAt = cloneCredentialFact(use.FirstTokenAt)
	use.Principals = slices.Clone(use.Principals)
	use.UseNumber = cloneCredentialFact(use.UseNumber)
	use.CoveredBy = slices.Clone(use.CoveredBy)
	if use.Own != nil {
		own := *use.Own
		own.SessionSHA256 = cloneCredentialFact(own.SessionSHA256)
		own.Person = cloneCredentialFact(own.Person)
		own.Projects = cloneCredentialFact(own.Projects)
		if own.Projects != nil {
			*own.Projects = slices.Clone(*own.Projects)
		}
		own.TranscriptSources = slices.Clone(own.TranscriptSources)
		own.Registration = cloneCredentialFact(own.Registration)
		own.RegisteredAt = cloneCredentialFact(own.RegisteredAt)
		own.TranscriptSourcesAt = cloneCredentialFact(own.TranscriptSourcesAt)
		use.Own = &own
	}
	c.SessionUse = &use
	return c
}

func cloneCredentialFact[T any](fact *T) *T {
	if fact == nil {
		return nil
	}
	return new(*fact)
}

// SessionAccessRegistration is a session's receiving registration, which listenerwire.SessionAccessView
// answers. A null credential is unknown.
type SessionAccessRegistration struct {
	SessionID           string             `json:"session_id"`
	Credential          *SessionCredential `json:"credential"`
	Registration        string             `json:"registration"`
	RegisteredAt        int64              `json:"registered_at,omitempty"`
	TranscriptSources   json.RawMessage    `json:"transcript_sources,omitempty"`
	TranscriptSourcesAt int64              `json:"transcript_sources_at,omitempty"`
}

// DispatchSessionAccessRequest reports a credential use when Item is nil, and otherwise
// authorizes an item without recording a use. ServeDispatchSessionAccess sets AtEdge from the
// subject that the request came on: no request can say it of itself.
type DispatchSessionAccessRequest struct {
	Session    string              `json:"session"`
	Credential *SessionCredential  `json:"credential"`
	Item       *contracts.Envelope `json:"item,omitempty"`
	AtEdge     bool                `json:"-"`
}

// DispatchSessionAccessAnswer is Dispatch's answer. Settled is false while a later identical use
// can still place the session. Payload and PayloadSummary replace those of an allowed item for its
// receiver, and each is empty where the item keeps its own. OmitInReplyTo is true where the item's
// InReplyTo names what its receiver may not read; without a Payload the listener takes that reference
// out of the item's own. SeesAll is true where the receiver may read every row, so that nothing in the
// item's envelope is hidden from it either: Dispatch judges the event alone, and an item without a
// Payload can still name a hidden session beside it. An edge listener gets no content and no SeesAll:
// PartHidden is true where its item is refused because a Payload or a PayloadSummary would have changed
// it. A new field stays in the cluster until verdict names it.
type DispatchSessionAccessAnswer struct {
	Allowed        bool   `json:"allowed"`
	Settled        bool   `json:"settled"`
	Payload        string `json:"payload,omitempty"`
	PayloadSummary string `json:"payload_summary,omitempty"`
	OmitInReplyTo  bool   `json:"omit_in_reply_to,omitempty"`
	PartHidden     bool   `json:"part_hidden,omitempty"`
	SeesAll        bool   `json:"sees_all,omitempty"`
	Error          string `json:"error,omitempty"`
}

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

// Request answers once Dispatch does, and by the end of ctx or of its own limit. An error authorizes nothing.
func (s *DispatchSessionAccess) Request(ctx context.Context, request DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchSessionAccessTimeout)
	defer cancel()
	data, err := json.Marshal(request)
	if err != nil {
		return DispatchSessionAccessAnswer{}, err
	}
	message, err := RequestOnConnectionWithoutWait(ctx, s.client, func(ctx context.Context) (*nats.Msg, error) {
		conn := s.client.Connection()
		if conn == nil {
			return nil, errors.New("session access: no NATS connection")
		}
		return askOnce(ctx, conn, s.replies, &nats.Msg{Subject: s.subject, Data: data})
	})
	if err != nil {
		return DispatchSessionAccessAnswer{}, err
	}
	var answer DispatchSessionAccessAnswer
	if err := json.Unmarshal(message.Data, &answer); err != nil {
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

// sessionAccessPool names the requests that share one set of slots. The edges have slots of their own, so a broken-in
// one keeps no listener of the cluster from an answer.
type sessionAccessPool struct{ atEdge, item bool }

// ServeDispatchSessionAccess answers requests with handle until the returned stop is called. It
// takes client's one core subscription. A request whose subject is no asker's, or whose reply
// address is not that asker's own, is neither judged nor answered.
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
		call, done := context.WithTimeout(serviceCtx, dispatchSessionAccessTimeout)
		defer done()
		answer, err := handle(call, request)
		if err != nil {
			slog.Warn("session access request failed", slog.String("session_id", request.Session), slog.String("error", err.Error()))
			answer = DispatchSessionAccessAnswer{Error: "session access unavailable"}
		}
		respond(msg, request.AtEdge, answer)
	}
	// begin serves a request in a slot of its pool, and answers false where the pool has none free.
	begin := func(msg *nats.Msg, request DispatchSessionAccessRequest) bool {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return true
		}
		pool := slots[sessionAccessPool{atEdge: request.AtEdge, item: request.Item != nil}]
		select {
		case pool <- struct{}{}:
			running.Go(func() {
				defer func() { <-pool }()
				serve(msg, request)
			})
			return true
		default:
			return false
		}
	}
	sub, err := client.SubscribeCore(DispatchSessionAccessSubjects, func(msg *nats.Msg) {
		atEdge, own := dispatchSessionAccessAsker(msg)
		if !own {
			return
		}
		var request DispatchSessionAccessRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || request.Session == "" {
			respond(msg, atEdge, DispatchSessionAccessAnswer{Error: "invalid session access request"})
			return
		}
		request.AtEdge = atEdge
		if !begin(msg, request) {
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
		_ = client.UnsubscribeCore(sub)
		running.Wait()
	}, nil
}
