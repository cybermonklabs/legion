// Package envoyops holds the Envoy messaging operations that the envoy command and envoy mcp
// serve share: finding sessions, direct messages, broadcasts, publications, topic subscriptions,
// the inbox and roles.
//
// New resolves the caller's environment once: the session predicate (agentsession.Detect) and,
// with ENVOY_AGENT_SOCKET, one agentsocket.Client that the Ops keeps for its lifetime, so the first
// valid GET /session binds it and a later different session refuses every call (SESSION_CHANGED).
// Each operation that needs the session reads it through that client with agentsession.Resolve.
// The listener settings (envoysettings) and the listener client (listenerclient) are made on the
// first operation that calls the listener, for the owner session, and kept: a traded broker
// credential renews itself inside listenerclient's transport.
//
// With a socket, GET /session, subscribe, unsubscribe, role and inbox go to the socket; send,
// publish, the session list, the session record and the role lookup go to the listener with the
// socket's session and that session's credential. Without a socket, the subscription and role
// operations and ViewSelf use the listener's routes for the detected session, and fail with
// NO_SESSION when none is detected; Inbox fails with NO_SOCKET.
//
// A direct message (Send and each write of Broadcast) names the reply address as source_session:
// the socket's reply_address (absent: the session; a string: it; null: none), else the detected
// session. Publish names the owner session, never an alias. With no session, a message names no
// source_session. Every message has source agent. A socket session whose GET /session carries a
// registration_error refuses every listener message (REGISTRATION_FAILED) before any request.
//
// The package reads no process environment and prints nothing: the caller passes the lookup,
// the ancestry and the transport. Errors are *listenerclient.Error, *agentsocket.Error or *Error.
package envoyops

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

// Config is what the caller gives: its environment, its ancestry and how to reach the listener.
type Config struct {
	// Lookup reads the caller's environment; envoyops reads no other environment.
	Lookup func(name string) (value string, ok bool)
	// Ancestry reads the caller's process ancestry for the session predicate.
	Ancestry agentsession.Ancestry
	// Hostname names this machine for Broadcast's default machine when ENVOY_MACHINE_ID is
	// unset; nil uses os.Hostname.
	Hostname func() (string, error)
	// SettingsPath replaces the envoy.json chain with this one file when it is not empty.
	SettingsPath string
	// UserAgent goes on every listener and broker request.
	UserAgent string
	// SocketTimeout bounds each call to the agent socket; zero is agentsocket's 10 s.
	SocketTimeout time.Duration
	// Transport carries the listener requests; nil is http.DefaultTransport.
	Transport http.RoundTripper
}

// Ops runs the operations for one caller. It is safe for concurrent use.
type Ops struct {
	config    Config
	detection agentsession.Detection
	socket    *agentsocket.Client
}

// New runs the session predicate and, with a socket, makes the one socket client; it reads no
// socket, file or network. ENVOY_AGENT_SOCKET_KIND=go-harness without ENVOY_AGENT_SOCKET is an
// error (GO_HARNESS_WITHOUT_SOCKET).
func New(config Config) (*Ops, error) {
	return nil, notBuilt()
}

// Detection is what the session predicate decided at New. With a socket, its Session and
// ReplyAddress are empty: the socket's GET /session names them on each operation.
func (o *Ops) Detection() agentsession.Detection { return o.detection }

// Message is the body and the metadata of one direct message or publication. An empty
// IdempotencyKey is a random lower-case UUID; Broadcast ignores it and keys each recipient.
type Message struct {
	Text           string
	IdempotencyKey string
	InReplyTo      *string
	Supersedes     *string
	Urgency        *string
	ExpectsReply   json.RawMessage
	ExpiresAt      *int64
}

// SendInput is one direct message to Session.
type SendInput struct {
	Session string
	Message Message
}

// Send sends one direct message, naming the reply address as source_session. In a Go harness
// the socket's turn and reply grant decide the key and whether the message may go, and a lost
// answer is not repeated.
func (o *Ops) Send(ctx context.Context, in SendInput) (listenerclient.Result[listenerwire.SendResponse], error) {
	return listenerclient.Result[listenerwire.SendResponse]{}, notBuilt()
}

// PublishInput is one publication to Topic. A nil Keep sends no keep member; Payload is the
// publication's payload member.
type PublishInput struct {
	Topic   string
	Message Message
	Keep    *bool
	Payload *string
}

// Publish publishes one message to a topic, naming the owner session as source_session.
func (o *Ops) Publish(ctx context.Context, in PublishInput) (listenerclient.Result[listenerwire.PublishResponse], error) {
	return listenerclient.Result[listenerwire.PublishResponse]{}, notBuilt()
}

// SessionFilter holds the listener's selectors of GET /v1/sessions. Machine empty is every
// machine; Subagents and Untitled false leave out subagent and untitled sessions.
type SessionFilter struct {
	Machine             string
	Dir                 string
	Title               string
	Subagents           bool
	Untitled            bool
	IncludeUnresponsive bool
}

// ListSessions reads one page of at most limit sessions (1 to listenerwire.MaxSessionPageLimit).
// The result's Raw is the page's bytes, a bare JSON array.
func (o *Ops) ListSessions(ctx context.Context, filter SessionFilter, limit int) (listenerclient.Result[[]listenerwire.SessionInfo], error) {
	return listenerclient.Result[[]listenerwire.SessionInfo]{}, notBuilt()
}

// ListAllSessions reads every page of the filter's sessions, as listenerclient.AllSessions does.
func (o *Ops) ListAllSessions(ctx context.Context, filter SessionFilter) (listenerclient.SessionsList, error) {
	return listenerclient.SessionsList{}, notBuilt()
}

// SessionRecord is one session as the listener lists it: the decoded value and its bytes.
type SessionRecord struct {
	Value listenerwire.SessionInfo
	Raw   json.RawMessage
}

// ViewSession reads one session from the listener, unresponsive sessions included. A session
// the listener does not list is SESSION_NOT_FOUND.
func (o *Ops) ViewSession(ctx context.Context, session string) (SessionRecord, error) {
	return SessionRecord{}, notBuilt()
}

// Self is the calling session: the owner session, the reply address (empty: none) and what
// decided. With a socket, Socket is its GET /session answer; without one, Record is the
// listener's record of the session, or nil when the listener does not list it.
type Self struct {
	Session      string
	ReplyAddress string
	Reason       string
	Socket       *agentsocket.Session
	Record       *SessionRecord
}

// ViewSelf reads the calling session. With no session it fails with NO_SESSION.
func (o *Ops) ViewSelf(ctx context.Context) (Self, error) {
	return Self{}, notBuilt()
}

// BroadcastInput is one broadcast: the filter's sessions on this machine (ENVOY_MACHINE_ID, else
// the host name) unless Filter.Machine names one or AllMachines is set, without the caller's own
// session. An empty InvocationID is a random UUID; each recipient's key is
// listenerclient.BroadcastKey(InvocationID, recipient).
type BroadcastInput struct {
	Filter       SessionFilter
	AllMachines  bool
	InvocationID string
	Message      Message
}

// PreviewBroadcast reads every page of the broadcast's recipients and writes nothing.
func (o *Ops) PreviewBroadcast(ctx context.Context, in BroadcastInput) (listenerclient.SessionsList, error) {
	return listenerclient.SessionsList{}, notBuilt()
}

// BroadcastStep is the write to one recipient: Answer when it was sent, else Err.
type BroadcastStep struct {
	Session string
	Key     string
	Answer  *listenerclient.Result[listenerwire.SendResponse]
	Err     error
}

// Applied says whether the step's write took effect: yes for a sent step, else its error's
// applied value (yes for a kept message, unknown when the write may have landed).
func (s BroadcastStep) Applied() string { return "" }

// BroadcastResult is a broadcast's outcome: the invocation id, the total of the listing it sent
// to, and each recipient's step, sent or failed.
type BroadcastResult struct {
	InvocationID string
	Total        int
	Sent         []BroadcastStep
	Failed       []BroadcastStep
}

// Broadcast reads the recipients again and sends to each. A failure before the first write is
// the error; a failed write is a step in Failed, and the others still go.
func (o *Ops) Broadcast(ctx context.Context, in BroadcastInput) (BroadcastResult, error) {
	return BroadcastResult{}, notBuilt()
}

// FollowResult is a subscription's answer in the socket's form. On the listener path Listener
// holds the listener's answer.
type FollowResult struct {
	Answer   agentsocket.SubscribeAnswer
	Listener *listenerclient.Result[listenerwire.SubscribeResponse]
}

// Follow adds topics to the calling session's subscriptions and keeps the rest.
func (o *Ops) Follow(ctx context.Context, topics []string) (FollowResult, error) {
	return FollowResult{}, notBuilt()
}

// UnfollowInput names the topics to remove, or All for every topic the session may remove. It
// must name topics or set All, not both.
type UnfollowInput struct {
	Topics []string
	All    bool
}

// UnfollowResult is an unsubscription's answer in the socket's form. On the listener path
// Listener holds the listener's answer.
type UnfollowResult struct {
	Answer   agentsocket.UnsubscribeAnswer
	Listener *listenerclient.Result[listenerwire.UnsubscribeResponse]
}

// Unfollow removes topics from the calling session's subscriptions.
func (o *Ops) Unfollow(ctx context.Context, in UnfollowInput) (UnfollowResult, error) {
	return UnfollowResult{}, notBuilt()
}

// TopicsResult is the calling session's subscriptions. On the listener path every topic's
// source is registry and Listener holds the listener's interest record.
type TopicsResult struct {
	Topics            []agentsocket.Topic
	Refused           []agentsocket.TopicRefusal
	RegistrationError string
	Listener          *listenerclient.Result[listenerwire.InterestRow]
}

// Topics reads the calling session's subscriptions.
func (o *Ops) Topics(ctx context.Context) (TopicsResult, error) {
	return TopicsResult{}, notBuilt()
}

// Inbox reads at most limit messages (1 to 50) of the calling session's local program, newest
// first. It needs a socket.
func (o *Ops) Inbox(ctx context.Context, limit int) (agentsocket.InboxAnswer, error) {
	return agentsocket.InboxAnswer{}, notBuilt()
}

// ViewRole reads a role's live holder from the listener. A role with no live holder is
// ROLE_NOT_HELD, returned with the lookup that holds the listener's refusal.
func (o *Ops) ViewRole(ctx context.Context, role string) (listenerclient.RoleLookup, error) {
	return listenerclient.RoleLookup{}, notBuilt()
}

// ClaimResult is a role change's answer in the socket's form. On the listener path Listener
// holds the listener's answer.
type ClaimResult struct {
	Answer   agentsocket.RoleAnswer
	Listener *listenerclient.Result[listenerwire.RoleSetResponse]
}

// ClaimRole takes a role for the calling session.
func (o *Ops) ClaimRole(ctx context.Context, role string) (ClaimResult, error) {
	return ClaimResult{}, notBuilt()
}

// CompletionRequest is the GET /v1/sessions request that completes a session id. It carries the
// configured bearer when there is one and never trades a credential.
func (o *Ops) CompletionRequest(ctx context.Context) (*http.Request, error) {
	return nil, notBuilt()
}

// Error is a refusal of this package: Code says what, Detail says it in words with no secret,
// Applied is a listenerclient.Applied* value, and Key is the idempotency key or invocation id
// the caller sends again, when there is one.
type Error struct {
	Code    string
	Detail  string
	Applied string
	Key     string
}

func (e *Error) Error() string { return "envoy: " + e.Code + ": " + e.Detail }

// The codes of Error.
const (
	CodeNoSession              = "NO_SESSION"
	CodeNoSocket               = "NO_SOCKET"
	CodeEnvoyOff               = "ENVOY_OFF"
	CodeSettings               = "SETTINGS_INVALID"
	CodeRegistrationFailed     = "REGISTRATION_FAILED"
	CodeSessionNotFound        = "SESSION_NOT_FOUND"
	CodeRoleNotHeld            = "ROLE_NOT_HELD"
	CodeInvalidSocketSession   = "INVALID_SOCKET_SESSION"
	CodeGoHarnessWithoutSocket = "GO_HARNESS_WITHOUT_SOCKET"
	CodeInvalidRequest         = "INVALID_REQUEST"
)

func notBuilt() *Error {
	return &Error{Code: "NOT_BUILT", Detail: "this operation is not built in this step", Applied: listenerclient.AppliedNo}
}
