package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrAuthorizationAnswerMissing marks a send that the listener stored nowhere because no answer says whether its receiver
// may have it (listenerwire.CodeAuthorizationAnswerMissing). It ends once the answer is back, so the wait for it is no
// failure of the send.
var ErrAuthorizationAnswerMissing = bus.ErrAuthorizationAnswerMissing

// ErrItemUndecided is what a judge of one item answers where nobody can say yet whether the receiver may have it, while
// other items can be judged. It is an ErrAuthorizationAnswerMissing: the item waits, does not run out, and holds back no other.
// A judge answers a refusal where one part of its rule refuses already, since a wait would show the writer what a refusal hides.
var ErrItemUndecided = bus.ErrItemUndecided

type SessionAccess struct {
	client *bus.Client
}

// SessionAccessRequest reports a credential use when it holds no item, and otherwise asks without recording a use
// whether the session may receive one: the Item that it holds, or the Named one, which is lost or too large to ask with.
// An answer about a Named item covers no word of it. AtEdge is true where an edge listener asks: the subject of its
// request says so, and its body cannot.
type SessionAccessRequest struct {
	Session    string
	Credential *listenerwire.SessionCredential
	Item       *listenerwire.Envelope
	Named      *listenerwire.SessionAccessItem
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

// Serve answers requests with handle until ctx ends or the returned stop is called. A listener
// learns that handle failed, and not its error, unless it is ErrItemUndecided.
func (s *SessionAccess) Serve(ctx context.Context, handle func(context.Context, SessionAccessRequest) (SessionAccessAnswer, error)) (func(), error) {
	return bus.ServeDispatchSessionAccess(ctx, s.client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		answer, err := handle(ctx, SessionAccessRequest(request))
		return bus.DispatchSessionAccessAnswer{
			Allowed: answer.Allowed, Settled: answer.Settled,
			Payload: answer.Payload, PayloadSummary: answer.PayloadSummary, OmitInReplyTo: answer.OmitInReplyTo, SeesAll: answer.SeesAll,
		}, err
	})
}

func (s *SessionAccess) Close() { s.client.Close() }
