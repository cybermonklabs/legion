package envoybus

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrAuthorizationAnswerMissing marks a send that the listener stored nowhere because no answer says whether its receiver
// may have it. It ends once the answer is back, so the wait for it is no failure of the send.
var ErrAuthorizationAnswerMissing error = bus.ErrAuthorizationAnswerMissing

// ErrItemUndecided is what a judge of one item answers where nobody can say yet whether the receiver may have it, while
// other items can be judged. It is an ErrAuthorizationAnswerMissing: the item waits, does not run out, and holds back no other.
// A judge answers a refusal where one part of its rule refuses already, since a wait would show the writer what a refusal hides.
var ErrItemUndecided error = bus.ErrItemUndecided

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
	return bus.SessionCredential(c).Equal(bus.SessionCredential(other))
}

// Clone answers a copy that shares no mutable credential evidence with c.
func (c SessionCredential) Clone() SessionCredential {
	return SessionCredential(bus.SessionCredential(c).Clone())
}

// SessionAccessRegistration is a session's receiving registration. A null credential is unknown.
type SessionAccessRegistration struct {
	SessionID           string             `json:"session_id"`
	Credential          *SessionCredential `json:"credential"`
	Registration        string             `json:"registration"`
	RegisteredAt        int64              `json:"registered_at,omitempty"`
	TranscriptSources   json.RawMessage    `json:"transcript_sources,omitempty"`
	TranscriptSourcesAt int64              `json:"transcript_sources_at,omitempty"`
}

type SessionAccess struct {
	client *bus.Client
}

// SessionAccessRequest reports a credential use when Item is nil, and otherwise authorizes an item
// without recording a use. AtEdge is true where an edge listener asks: the subject of its request
// says so, and its body cannot.
type SessionAccessRequest struct {
	Session    string
	Credential *SessionCredential
	Item       *listenerwire.Envelope
	AtEdge     bool
}

// SessionAccessAnswer is Dispatch's answer. Settled is false while a later identical use can still
// place the session. Payload and PayloadSummary replace those of an allowed item for its receiver,
// and each is empty where the item keeps its own. OmitInReplyTo is true where the item's InReplyTo
// names what its receiver may not read. SeesAll is true where the receiver may read every row: the
// listener then keeps the item's envelope, which Dispatch does not judge. No edge listener gets it.
type SessionAccessAnswer struct {
	Allowed, Settled        bool
	Payload, PayloadSummary string
	OmitInReplyTo, SeesAll  bool
}

func ConnectSessionAccess(name string, urls []string, environment func(string) (string, bool)) (*SessionAccess, error) {
	client, err := connectInBackground(name, urls, environment)
	if err != nil {
		return nil, err
	}
	return &SessionAccess{client: client}, nil
}

// Serve answers requests with handle until the returned stop is called. A listener learns that
// handle failed, and not its error.
func (s *SessionAccess) Serve(ctx context.Context, handle func(context.Context, SessionAccessRequest) (SessionAccessAnswer, error)) (func(), error) {
	return bus.ServeDispatchSessionAccess(ctx, s.client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		asked := SessionAccessRequest{Session: request.Session, Item: request.Item, AtEdge: request.AtEdge}
		if request.Credential != nil {
			asked.Credential = new(SessionCredential(request.Credential.Clone()))
		}
		answer, err := handle(ctx, asked)
		return bus.DispatchSessionAccessAnswer{
			Allowed: answer.Allowed, Settled: answer.Settled,
			Payload: answer.Payload, PayloadSummary: answer.PayloadSummary, OmitInReplyTo: answer.OmitInReplyTo, SeesAll: answer.SeesAll,
		}, err
	})
}

func (s *SessionAccess) Close() { s.client.Close() }
