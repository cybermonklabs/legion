// Package envoyops holds the Envoy messaging operations that the envoy command and envoy mcp
// serve share: finding sessions, direct messages, broadcasts, publications, topic subscriptions,
// the inbox and roles.
//
// New resolves the caller's environment once: the session predicate (agentsession.Detect) and,
// with ENVOY_AGENT_SOCKET, one agentsocket.Client that the Ops keeps for its lifetime, so the first
// valid GET /session binds it and a later different session refuses every call (SESSION_CHANGED).
// Each operation that needs the session reads it with agentsession.Resolve through that client,
// converting the answer as agentsocket.ReadSession does, so the binding holds from the first read.
// A local operation's socket call (Follow, Unfollow, ClaimRole, Inbox) reads GET /session once, on
// its own connection (spec R17 P1): agentsocket.Client.WithCheck resolves that answer before the
// call's request goes out. Topics is that one read. A listener write (Send, Publish, Broadcast)
// reads the session for its credential and again just before the write (agentsocket PrepareWrite).
// The listener settings (envoysettings) and the listener client (listenerclient) are made on the
// first operation that calls the listener, for the owner session, and kept: a traded broker
// credential renews itself inside listenerclient's transport.
//
// With a socket, GET /session, subscribe, unsubscribe, role and inbox go to the socket; send,
// publish, the session list, the session record, the role lookup and the interest record go to the
// listener with the socket's session and that session's credential. Without a socket, Follow,
// Unfollow, Topics, ClaimRole and Inbox fail with NO_SOCKET and send nothing, to the socket or the
// listener (spec R41's yes); under Config.SocketlessListener (R41 declined) Follow, Unfollow of
// named topics, Topics and ClaimRole go to the listener's interest and role routes as the detected
// session. The sends and reads the listener permits still go to it, and ViewSelf reads the
// detected session's record from it. ClaimRole takes a role another session holds (spec R42): the
// socket's POST /role does, and so does the listener's role set that SocketlessListener uses.
//
// A direct message (Send and each write of Broadcast) names the reply address as source_session:
// the socket's reply_address (absent: the session; a string: it; null: none), else the detected
// session. Publish names the owner session, never an alias. With no session, a message names no
// source_session. Every message has source agent. A socket session whose GET /session carries a
// registration_error refuses every listener message (REGISTRATION_FAILED) before any request. In
// a Go harness message turn, a write to the reply grant's destination carries the grant's key
// (agentsocket.GrantIdempotencyKey), a broadcast's write too, and a write elsewhere is refused
// before any request.
//
// Without a socket, an agent session whose identity cannot be read (Detection.UnknownIdentity)
// sends nothing as a process with no session: every write, ViewSelf, PreviewBroadcast and every
// call that would trade a broker credential or go with no credential fail with UNKNOWN_IDENTITY;
// a read with a bearer still goes to the listener.
//
// The package reads no process environment and prints nothing: the caller passes the lookup,
// the ancestry and the transport. Errors are *listenerclient.Error, *agentsocket.Error or *Error.
package envoyops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/slackpost"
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
	// UserAgent goes on every listener, broker and agent socket request.
	UserAgent string
	// SocketTimeout bounds each call to the agent socket; zero is agentsocket's 10 s.
	SocketTimeout time.Duration
	// Transport carries the listener requests; nil is http.DefaultTransport.
	Transport http.RoundTripper
	// Detect replaces agentsession.Detect as the session predicate that New runs; nil is
	// agentsession.Detect. With a socket the socket's GET /session still names the session.
	Detect func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection
	// SocketlessListener chooses the outcome of spec R41 for a caller with no socket. False, the
	// default, is R41's yes: Follow, Unfollow, Topics, ClaimRole and Inbox fail with NO_SOCKET and
	// send nothing. True is R41 declined: Follow, Unfollow and Topics use the listener's interest
	// routes and ClaimRole its role route, under the detected session's login, as today's tools
	// do; Unfollow of every topic and Inbox still fail with NO_SOCKET, since no listener route
	// keeps the session's own inbox or returns an inbox. With a socket it changes nothing.
	SocketlessListener bool
	// PreviewWithoutRead chooses the outcome of spec R15. False, the default, is R15's yes:
	// PreviewBroadcast reads the whole matching set from the listener once and writes nothing.
	// True is R15 declined: PreviewBroadcast makes no connection, to the listener or to the
	// socket, and returns only the selectors the send would use.
	PreviewWithoutRead bool
}

// Ops runs the operations for one caller. It is safe for concurrent use.
type Ops struct {
	config    Config
	detection agentsession.Detection
	socket    *agentsocket.Client

	mu       sync.Mutex
	settings *envoysettings.Settings
	clients  map[string]*listenerclient.Caller
}

// New runs the session predicate and, with a socket, makes the one socket client; it reads no
// socket, file or network. ENVOY_AGENT_SOCKET_KIND=go-harness without ENVOY_AGENT_SOCKET is an
// error (GO_HARNESS_WITHOUT_SOCKET).
func New(config Config) (*Ops, error) {
	if config.Lookup == nil {
		config.Lookup = func(string) (string, bool) { return "", false }
	}
	detect := config.Detect
	if detect == nil {
		detect = agentsession.Detect
	}
	detection := detect(config.Lookup, config.Ancestry)
	if detection.Socket == "" && detection.GoHarness {
		return nil, &Error{Code: CodeGoHarnessWithoutSocket, Detail: agentsession.ErrGoHarnessWithoutSocket.Error(), Applied: listenerclient.AppliedNo}
	}
	o := &Ops{config: config, detection: detection, clients: map[string]*listenerclient.Caller{}}
	if detection.Socket != "" {
		kind := ""
		if detection.GoHarness {
			kind = agentsession.GoHarnessKind
		}
		o.socket = agentsocket.New(agentsocket.Options{Path: detection.Socket, Kind: kind, Timeout: config.SocketTimeout, UserAgent: config.UserAgent})
	}
	return o, nil
}

type resolved struct {
	detection agentsession.Detection
	socket    *agentsocket.Session
}

func (o *Ops) resolve(ctx context.Context) (resolved, error) {
	if o.socket == nil {
		return resolved{detection: o.detection}, nil
	}
	var held agentsocket.Session
	read := func(ctx context.Context, _ string) (agentsession.SocketSession, error) {
		session, err := o.socket.Session(ctx)
		if err != nil {
			return agentsession.SocketSession{}, err
		}
		held = session
		return session.SocketSession(), nil
	}
	detection, err := agentsession.Resolve(ctx, o.config.Lookup, o.config.Ancestry, read)
	if err != nil {
		return resolved{}, o.socketSessionError(err)
	}
	return resolved{detection: detection, socket: &held}, nil
}

func (o *Ops) socketSessionError(err error) error {
	var refusal *agentsocket.Error
	if errors.As(err, &refusal) {
		copied := *refusal
		copied.Detail = refusal.Detail + " (reading the session of the agent socket " + o.detection.Socket + "; no session variable stands in for it)"
		return &copied
	}
	return &Error{Code: CodeInvalidSocketSession, Detail: err.Error(), Applied: listenerclient.AppliedNo}
}

// checked is what the check of one local operation saw: whether it ran, and the session it
// resolved from the GET /session answer of the operation's own connection.
type checked struct {
	ran      bool
	resolved resolved
}

// checkedSocket is the socket client for the call of one local operation (spec R17 P1: one GET
// /session). The call's own connection reads GET /session, the client's binding checks it, and
// then the check resolves it as resolve does (agentsession.Resolve: a malformed session is
// INVALID_SOCKET_SESSION) before the call's request goes out.
func (o *Ops) checkedSocket(ctx context.Context) (*agentsocket.Client, *checked) {
	got := &checked{}
	view := o.socket.WithCheck(func(session agentsocket.Session) error {
		got.ran = true
		detection, err := agentsession.Resolve(ctx, o.config.Lookup, o.config.Ancestry, func(context.Context, string) (agentsession.SocketSession, error) {
			return session.SocketSession(), nil
		})
		if err != nil {
			return o.socketSessionError(err)
		}
		got.resolved = resolved{detection: detection, socket: &session}
		return nil
	})
	return view, got
}

// failed is a local operation's error: a failure before its check ran failed to read the session,
// and says so as resolve does; any other is the call's error as it came.
func (o *Ops) failed(got *checked, err error) error {
	if err != nil && !got.ran {
		return o.socketSessionError(err)
	}
	return err
}

// detectedSession is the session a caller with no socket acts as. In an agent session of unknown
// identity it fails with UNKNOWN_IDENTITY, and with no session with NO_SESSION.
func (o *Ops) detectedSession() (string, error) {
	if o.unknownIdentity() {
		return "", o.identityRefusal()
	}
	if o.detection.Session == "" {
		return "", o.noSession()
	}
	return o.detection.Session, nil
}

// socketless is the listener client and session of a local operation with no socket under spec
// R41 declined (Config.SocketlessListener): the detected session and its login.
func (o *Ops) socketless(ctx context.Context) (*listenerclient.Caller, string, error) {
	session, err := o.detectedSession()
	if err != nil {
		return nil, "", err
	}
	client, err := o.listener(ctx, session)
	return client, session, err
}

func (o *Ops) interest(ctx context.Context, session string) (listenerclient.Result[listenerwire.InterestRow], error) {
	client, err := o.listener(ctx, session)
	if err != nil {
		return listenerclient.Result[listenerwire.InterestRow]{}, err
	}
	return client.Interest(ctx, session)
}

func registrationRefusal(r resolved) error {
	if r.socket == nil || r.socket.RegistrationError == "" {
		return nil
	}
	return &Error{Code: CodeRegistrationFailed, Detail: "the agent socket reports that this session is not registered with Envoy (" + r.socket.RegistrationError + "), so nothing was sent", Applied: listenerclient.AppliedNo}
}

func (o *Ops) loadSettings() (envoysettings.Settings, error) {
	if o.settings != nil {
		return *o.settings, nil
	}
	loaded, err := envoysettings.Load(o.config.Lookup, o.config.SettingsPath)
	if err != nil {
		return envoysettings.Settings{}, &Error{Code: CodeSettings, Detail: err.Error(), Applied: listenerclient.AppliedNo}
	}
	if !loaded.Enabled {
		return envoysettings.Settings{}, &Error{Code: CodeEnvoyOff, Detail: "Envoy is off: " + loaded.OffReason, Applied: listenerclient.AppliedNo}
	}
	o.settings = &loaded
	return loaded, nil
}

func (o *Ops) listener(ctx context.Context, owner string) (*listenerclient.Caller, error) {
	o.mu.Lock()
	if client := o.clients[owner]; client != nil {
		o.mu.Unlock()
		return client, nil
	}
	settings, err := o.loadSettings()
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	bearer, err := bearerOf(ctx, settings)
	if err != nil {
		return nil, err
	}
	if bearer == "" && o.unknownIdentity() {
		return nil, o.identityRefusal()
	}
	lookup := o.config.Lookup
	client, err := listenerclient.NewCaller(ctx, listenerclient.Options{
		BaseURL:      settings.URL,
		UserAgent:    o.config.UserAgent,
		Bearer:       bearer,
		Lookup:       func(name string) string { value, _ := lookup(name); return value },
		OwnerSession: owner,
		Managed:      o.detection.Socket != "",
		Transport:    o.config.Transport,
	})
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if stored := o.clients[owner]; stored != nil {
		return stored, nil
	}
	o.clients[owner] = client
	return client, nil
}

func bearerOf(ctx context.Context, settings envoysettings.Settings) (string, error) {
	bearer, err := settings.Bearer(ctx)
	switch {
	case err == nil:
		return bearer, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	default:
		return "", &Error{Code: CodeSettings, Detail: err.Error(), Applied: listenerclient.AppliedNo}
	}
}

func messageBody(m Message, key, source string) listenerwire.MessageBody {
	return listenerwire.MessageBody{
		SourceSession: source, Message: m.Text, IdempotencyKey: key,
		InReplyTo: m.InReplyTo, Supersedes: m.Supersedes, Urgency: m.Urgency, ExpectsReply: m.ExpectsReply, ExpiresAt: m.ExpiresAt,
	}
}

func invalid(detail string) *Error {
	return &Error{Code: CodeInvalidRequest, Detail: detail, Applied: listenerclient.AppliedNo}
}

func (o *Ops) unknownIdentity() bool { return o.socket == nil && o.detection.UnknownIdentity }

func (o *Ops) identityRefusal() error {
	return &Error{Code: CodeUnknownIdentity, Detail: "this agent session's identity cannot be read (" + o.detection.Reason + "), and envoy sends nothing as a process with no session. Run it where " + agentsession.SocketVar + " names the session's agent socket, which names the session", Applied: listenerclient.AppliedNo}
}

func (o *Ops) noSocket(what string) error {
	return &Error{Code: CodeNoSocket, Detail: what + " belongs to the session's local program, and " + agentsession.SocketVar + " names no agent socket, so nothing was sent: " + o.detection.Reason, Applied: listenerclient.AppliedNo}
}

func (o *Ops) prepareWrite(ctx context.Context, r resolved, route, destination, key string) (*listenerclient.Caller, string, error) {
	if o.unknownIdentity() {
		return nil, "", o.identityRefusal()
	}
	if err := registrationRefusal(r); err != nil {
		return nil, "", err
	}
	if r.socket != nil && o.detection.GoHarness {
		if _, err := agentsocket.CheckWrite(*r.socket, agentsocket.Write{Route: route, Destination: destination, Key: key}); err != nil {
			return nil, "", err
		}
	}
	client, err := o.listener(ctx, r.detection.Session)
	if err != nil {
		return nil, "", err
	}
	if r.socket != nil {
		prepared, err := o.socket.PrepareWrite(ctx, agentsocket.Write{Route: route, Destination: destination, Key: key})
		if errors.Is(err, agentsession.ErrInvalidSocketSession) {
			return nil, "", o.socketSessionError(err)
		}
		if err != nil {
			return nil, "", err
		}
		key = prepared.Key
	}
	return client, key, nil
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
// the socket's turn and reply grant decide the key and whether the message may go. A keyed send
// whose first attempt gets no answer is sent once more with the same key. A kept message (KEPT)
// and a taken key (KEY_TAKEN) return the listener's result beside the *listenerclient.Error:
// Raw, Status and Headers, and for KEPT the decoded Value.
func (o *Ops) Send(ctx context.Context, in SendInput) (listenerclient.Result[listenerwire.SendResponse], error) {
	var none listenerclient.Result[listenerwire.SendResponse]
	if strings.TrimSpace(in.Session) == "" {
		return none, invalid("a direct message needs a target session")
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return none, err
	}
	client, key, err := o.prepareWrite(ctx, r, "envoy.send", in.Session, in.Message.IdempotencyKey)
	if err != nil {
		return none, err
	}
	return client.Send(ctx, listenerwire.SendRequest{MessageBody: messageBody(in.Message, key, r.detection.ReplyAddress), TargetSession: in.Session})
}

// PublishInput is one publication to Topic. A nil Keep sends no keep member; Payload is the
// publication's payload member.
type PublishInput struct {
	Topic   string
	Message Message
	Keep    *bool
	Payload *string
}

// Publish publishes one message to a topic, naming the owner session as source_session. A kept
// message (KEPT) and a taken key (KEY_TAKEN) return the listener's result beside the
// *listenerclient.Error: Raw, Status and Headers, and for KEPT the decoded Value.
func (o *Ops) Publish(ctx context.Context, in PublishInput) (listenerclient.Result[listenerwire.PublishResponse], error) {
	var none listenerclient.Result[listenerwire.PublishResponse]
	if strings.TrimSpace(in.Topic) == "" {
		return none, invalid("a publication needs a topic")
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return none, err
	}
	client, key, err := o.prepareWrite(ctx, r, "envoy.publish", in.Topic, in.Message.IdempotencyKey)
	if err != nil {
		return none, err
	}
	body := messageBody(in.Message, key, r.detection.Session)
	body.Payload = in.Payload
	return client.Publish(ctx, listenerwire.PublishRequest{MessageBody: body, Topic: in.Topic, Keep: in.Keep})
}

func (f SessionFilter) query() listenerwire.SessionsQuery {
	return listenerwire.SessionsQuery{
		Machine: f.Machine, Dir: f.Dir, Title: f.Title, IncludeUnresponsive: f.IncludeUnresponsive,
		OmitSubagents: !f.Subagents, OmitUntitled: !f.Untitled,
	}
}

// listQuery is the filter's query, with Local resolved to this machine.
func (o *Ops) listQuery(f SessionFilter) (listenerwire.SessionsQuery, error) {
	query := f.query()
	if !f.Local {
		return query, nil
	}
	if strings.TrimSpace(f.Machine) != "" {
		return query, invalid("select this machine or name a machine, not both")
	}
	machine, err := o.thisMachine()
	query.Machine = machine
	return query, err
}

// thisMachine is the name of this machine that the session selectors use (spec v58 line 2031):
// ENVOY_MACHINE_ID, else HOSTNAME, else the host name, which is what hostname prints.
func (o *Ops) thisMachine() (string, error) {
	if machine, _ := o.config.Lookup("ENVOY_MACHINE_ID"); strings.TrimSpace(machine) != "" {
		return strings.TrimSpace(machine), nil
	}
	if machine, _ := o.config.Lookup("HOSTNAME"); strings.TrimSpace(machine) != "" {
		return strings.TrimSpace(machine), nil
	}
	hostname := o.config.Hostname
	if hostname == nil {
		hostname = os.Hostname
	}
	if name, err := hostname(); err == nil && strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name), nil
	}
	return "", invalid("this machine has no name to select its sessions: set ENVOY_MACHINE_ID or HOSTNAME, name a machine or select every machine")
}

func (o *Ops) reader(ctx context.Context) (resolved, *listenerclient.Caller, error) {
	r, err := o.resolve(ctx)
	if err != nil {
		return resolved{}, nil, err
	}
	client, err := o.listener(ctx, r.detection.Session)
	return r, client, err
}

// SessionFilter holds the listener's selectors of GET /v1/sessions. Machine empty is every
// machine, and Local selects this machine (ENVOY_MACHINE_ID, else HOSTNAME, else the host name)
// in its place; Subagents and Untitled false leave out subagent and untitled sessions.
type SessionFilter struct {
	Machine             string
	Local               bool
	Dir                 string
	Title               string
	Subagents           bool
	Untitled            bool
	IncludeUnresponsive bool
}

// ListSessions reads one page of at most limit sessions (1 to listenerwire.MaxSessionPageLimit).
// The result's Raw is the page's bytes, a bare JSON array.
func (o *Ops) ListSessions(ctx context.Context, filter SessionFilter, limit int) (listenerclient.Result[[]listenerwire.SessionInfo], error) {
	var none listenerclient.Result[[]listenerwire.SessionInfo]
	if limit < 1 || limit > listenerwire.MaxSessionPageLimit {
		return none, invalid("the page limit must be from 1 to 1000")
	}
	query, err := o.listQuery(filter)
	if err != nil {
		return none, err
	}
	_, client, err := o.reader(ctx)
	if err != nil {
		return none, err
	}
	query.Limit = limit
	return client.Sessions(ctx, query)
}

// ListAllSessions reads every session of the filter in one answer with no limit, as
// listenerclient.AllSessions does.
func (o *Ops) ListAllSessions(ctx context.Context, filter SessionFilter) (listenerclient.SessionsList, error) {
	query, err := o.listQuery(filter)
	if err != nil {
		return listenerclient.SessionsList{}, err
	}
	_, client, err := o.reader(ctx)
	if err != nil {
		return listenerclient.SessionsList{}, err
	}
	return client.AllSessions(ctx, query)
}

func record(ctx context.Context, client *listenerclient.Caller, session string) (*SessionRecord, error) {
	result, err := client.Sessions(ctx, listenerwire.SessionsQuery{IDs: []string{session}, IncludeUnresponsive: true})
	if err != nil {
		return nil, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(result.Raw, &rows); err != nil {
		return nil, &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener's session list could not be read", Applied: listenerclient.AppliedNo, Status: result.Status}
	}
	for i, value := range result.Value {
		if value.SessionID == session && i < len(rows) {
			return &SessionRecord{Value: value, Raw: rows[i]}, nil
		}
	}
	return nil, nil
}

// SessionRecord is one session as the listener lists it: the decoded value and its bytes.
type SessionRecord struct {
	Value listenerwire.SessionInfo
	Raw   json.RawMessage
}

// ViewSession reads one session from the listener, unresponsive sessions included. A session
// the listener does not list is SESSION_NOT_FOUND.
func (o *Ops) ViewSession(ctx context.Context, session string) (SessionRecord, error) {
	if strings.TrimSpace(session) == "" {
		return SessionRecord{}, invalid("name a session")
	}
	_, client, err := o.reader(ctx)
	if err != nil {
		return SessionRecord{}, err
	}
	found, err := record(ctx, client, session)
	if err != nil {
		return SessionRecord{}, err
	}
	if found == nil {
		return SessionRecord{}, &Error{Code: CodeSessionNotFound, Detail: "the listener lists no session " + session, Applied: listenerclient.AppliedNo}
	}
	return *found, nil
}

func (o *Ops) noSession() error {
	return &Error{Code: CodeNoSession, Detail: "this process names no Envoy session: " + o.detection.Reason, Applied: listenerclient.AppliedNo}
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

// ViewSelf reads the calling session. With no session it fails with NO_SESSION, and in an agent
// session of unknown identity with UNKNOWN_IDENTITY.
func (o *Ops) ViewSelf(ctx context.Context) (Self, error) {
	if o.socket != nil {
		r, err := o.resolve(ctx)
		if err != nil {
			return Self{}, err
		}
		return Self{Session: r.detection.Session, ReplyAddress: r.detection.ReplyAddress, Reason: r.detection.Reason, Socket: r.socket}, nil
	}
	if o.unknownIdentity() {
		return Self{}, o.identityRefusal()
	}
	if o.detection.Session == "" {
		return Self{}, o.noSession()
	}
	client, err := o.listener(ctx, o.detection.Session)
	if err != nil {
		return Self{}, err
	}
	found, err := record(ctx, client, o.detection.Session)
	if err != nil {
		return Self{}, err
	}
	return Self{Session: o.detection.Session, ReplyAddress: o.detection.ReplyAddress, Reason: o.detection.Reason, Record: found}, nil
}

func (o *Ops) broadcastQuery(r resolved, in BroadcastInput) (listenerwire.SessionsQuery, error) {
	query := in.Filter.query()
	if in.Filter.Local && (strings.TrimSpace(in.Filter.Machine) != "" || in.AllMachines) {
		return query, invalid("select this machine, name a machine or select every machine, only one")
	}
	if query.Machine == "" && !in.AllMachines {
		machine, err := o.thisMachine()
		if err != nil {
			return query, err
		}
		query.Machine = machine
	}
	if r.detection.Session != "" {
		query.ExcludeIDs = []string{r.detection.Session}
	}
	return query, nil
}

// BroadcastInput is one broadcast: the filter's sessions on this machine (ENVOY_MACHINE_ID, else
// HOSTNAME, else the host name) unless Filter.Machine names one or AllMachines is set, without the
// caller's own session. An empty InvocationID is a random UUID; each recipient's key is
// listenerclient.BroadcastKey(InvocationID, recipient).
type BroadcastInput struct {
	Filter       SessionFilter
	AllMachines  bool
	InvocationID string
	Message      Message
}

// BroadcastPreview is what a broadcast's preview shows: Query, the selectors of the send's GET
// /v1/sessions, and Sessions, the whole matching set the preview read, which is nil under
// Config.PreviewWithoutRead. SocketSessionExcluded says that the send also leaves out the session
// that the agent socket names, which a preview without a read cannot name in Query. Its JSON is
// {"query"}, each query key the send gives the listener with its value, with "items" and "total"
// when Sessions is set and "socket_session_excluded": true when SocketSessionExcluded is.
type BroadcastPreview struct {
	Query                 listenerwire.SessionsQuery
	Sessions              *listenerclient.SessionsList
	SocketSessionExcluded bool
}

// MarshalJSON encodes the preview as its type's comment says.
func (p BroadcastPreview) MarshalJSON() ([]byte, error) {
	query := map[string]string{}
	for key, values := range p.Query.Values() {
		query[key] = strings.Join(values, ",")
	}
	if p.Sessions != nil {
		return json.Marshal(struct {
			Query map[string]string `json:"query"`
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}{query, p.Sessions.RawItems(), p.Sessions.Total})
	}
	return json.Marshal(struct {
		Query                 map[string]string `json:"query"`
		SocketSessionExcluded bool              `json:"socket_session_excluded,omitempty"`
	}{query, p.SocketSessionExcluded})
}

// PreviewBroadcast shows the broadcast's recipients and writes nothing (spec R15). Under R15's
// yes it reads the whole matching set from the listener once, as the send will. Under
// Config.PreviewWithoutRead it makes no connection, to the listener or to the socket, and returns
// only Query: without a socket Query leaves out the detected session; with one, the session comes
// from the socket's GET /session, which the preview does not read, so Query cannot name it and
// SocketSessionExcluded is true. In an agent session of unknown identity it fails with
// UNKNOWN_IDENTITY, since it cannot leave out the caller.
func (o *Ops) PreviewBroadcast(ctx context.Context, in BroadcastInput) (BroadcastPreview, error) {
	if o.unknownIdentity() {
		return BroadcastPreview{}, o.identityRefusal()
	}
	if o.config.PreviewWithoutRead {
		query, err := o.broadcastQuery(resolved{detection: o.detection}, in)
		if err != nil {
			return BroadcastPreview{}, err
		}
		return BroadcastPreview{Query: query, SocketSessionExcluded: o.socket != nil}, nil
	}
	r, client, err := o.reader(ctx)
	if err != nil {
		return BroadcastPreview{}, err
	}
	query, err := o.broadcastQuery(r, in)
	if err != nil {
		return BroadcastPreview{}, err
	}
	list, err := client.AllSessions(ctx, query)
	if err != nil {
		return BroadcastPreview{Query: query}, err
	}
	return BroadcastPreview{Query: query, Sessions: &list}, nil
}

// BroadcastStep is the write to one recipient: Answer when it was sent, else Err. Its JSON is
// {"session_id","key","answer"} for a sent step, answer being the listener's bytes as they came,
// and {"session_id","key","applied","problem"} for a failed one, problem being Problem(Err)
// completed with problem.Complete.
type BroadcastStep struct {
	Session string
	Key     string
	Answer  *listenerclient.Result[listenerwire.SendResponse]
	Err     error
}

// MarshalJSON encodes the step as its type's comment says.
func (s BroadcastStep) MarshalJSON() ([]byte, error) {
	if s.Err == nil {
		answer := json.RawMessage("null")
		if s.Answer != nil && json.Valid(s.Answer.Raw) {
			answer = s.Answer.Raw
		}
		return json.Marshal(struct {
			Session string          `json:"session_id"`
			Key     string          `json:"key"`
			Answer  json.RawMessage `json:"answer"`
		}{s.Session, s.Key, answer})
	}
	return json.Marshal(struct {
		Session string          `json:"session_id"`
		Key     string          `json:"key"`
		Applied string          `json:"applied"`
		Problem problem.Problem `json:"problem"`
	}{s.Session, s.Key, s.Applied(), problem.Complete(Problem(s.Err))})
}

// Applied says whether the step's write took effect: yes for a sent step, else its error's
// applied value (yes for a kept message, unknown when the write may have landed).
func (s BroadcastStep) Applied() string {
	if s.Err == nil {
		return listenerclient.AppliedYes
	}
	var listener *listenerclient.Error
	var socket *agentsocket.Error
	var own *Error
	switch {
	case errors.As(s.Err, &listener):
		return listener.Applied
	case errors.As(s.Err, &socket):
		return socket.Applied
	case errors.As(s.Err, &own):
		return own.Applied
	}
	return listenerclient.AppliedUnknown
}

// BroadcastResult is a broadcast's outcome: the invocation id, the total of the listing it sent
// to, and each recipient's step, sent or failed. Its JSON is {"invocation_id","total","sent",
// "failed"}, with an empty list for no step.
type BroadcastResult struct {
	InvocationID string          `json:"invocation_id"`
	Total        int             `json:"total"`
	Sent         []BroadcastStep `json:"sent"`
	Failed       []BroadcastStep `json:"failed"`
}

// MarshalJSON encodes the result as its type's comment says.
func (r BroadcastResult) MarshalJSON() ([]byte, error) {
	type plain BroadcastResult
	out := plain(r)
	if out.Sent == nil {
		out.Sent = []BroadcastStep{}
	}
	if out.Failed == nil {
		out.Failed = []BroadcastStep{}
	}
	return json.Marshal(out)
}

// BroadcastError is a broadcast that wrote and whose writes did not all succeed: Result holds
// every step. Problem gives its steps, each {step: session id, applied, key}.
type BroadcastError struct {
	Result BroadcastResult
}

func (e *BroadcastError) Error() string {
	return fmt.Sprintf("the broadcast sent to %d of %d sessions", len(e.Result.Sent), len(e.Result.Sent)+len(e.Result.Failed))
}

// Broadcast reads the recipients again and sends to each, with each recipient's own key, or in a
// Go harness message turn the reply grant's key to the grant's destination. A failure before the
// first write is the error; a failed write is a step in Failed, the others still go, and the
// error is a *BroadcastError holding the same result. In an agent session of unknown identity it
// fails with UNKNOWN_IDENTITY before any request.
func (o *Ops) Broadcast(ctx context.Context, in BroadcastInput) (BroadcastResult, error) {
	invocation := in.InvocationID
	if invocation == "" {
		invocation = uuid.NewString()
	}
	if _, err := listenerclient.BroadcastKey(invocation, ""); err != nil {
		return BroadcastResult{InvocationID: invocation}, err
	}
	result := BroadcastResult{InvocationID: invocation}
	if o.unknownIdentity() {
		return result, o.identityRefusal()
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return result, err
	}
	if err := registrationRefusal(r); err != nil {
		return result, err
	}
	client, err := o.listener(ctx, r.detection.Session)
	if err != nil {
		return result, err
	}
	query, err := o.broadcastQuery(r, in)
	if err != nil {
		return result, err
	}
	list, err := client.AllSessions(ctx, query)
	if err != nil {
		return result, err
	}
	result.Total = list.Total
	for _, recipient := range list.Items {
		key, _ := listenerclient.BroadcastKey(invocation, recipient.SessionID)
		step := BroadcastStep{Session: recipient.SessionID, Key: key}
		if r.socket != nil {
			prepared, err := o.socket.PrepareWrite(ctx, agentsocket.Write{Route: "envoy.send", Destination: recipient.SessionID})
			if errors.Is(err, agentsession.ErrInvalidSocketSession) {
				err = o.socketSessionError(err)
			}
			if err != nil {
				step.Err = err
				result.Failed = append(result.Failed, step)
				continue
			}
			if prepared.Key != "" {
				key, step.Key = prepared.Key, prepared.Key
			}
		}
		answer, err := client.Send(ctx, listenerwire.SendRequest{MessageBody: messageBody(in.Message, key, r.detection.ReplyAddress), TargetSession: recipient.SessionID})
		if err != nil {
			step.Err = err
			result.Failed = append(result.Failed, step)
			continue
		}
		step.Answer = &answer
		result.Sent = append(result.Sent, step)
	}
	if len(result.Failed) > 0 {
		return result, &BroadcastError{Result: result}
	}
	return result, nil
}

// FollowResult is a subscription's answer. With a socket: the socket's answer and the GET
// /session answer that the write's own connection read and checked the write against. Under
// Config.SocketlessListener without a socket: Listener, the listener's answer, and no Answer or
// Session.
type FollowResult struct {
	Answer   agentsocket.SubscribeAnswer
	Session  *agentsocket.Session
	Listener *listenerclient.Result[listenerwire.SubscribeResponse]
}

// Follow adds topics to the calling session's subscriptions and keeps the rest. Without a socket
// it fails with NO_SOCKET unless Config.SocketlessListener, which subscribes through the listener.
func (o *Ops) Follow(ctx context.Context, topics []string) (FollowResult, error) {
	if len(topics) == 0 {
		return FollowResult{}, invalid("name a topic to follow")
	}
	if o.socket == nil {
		if !o.config.SocketlessListener {
			return FollowResult{}, o.noSocket("a topic subscription")
		}
		client, session, err := o.socketless(ctx)
		if err != nil {
			return FollowResult{}, err
		}
		answer, err := client.Subscribe(ctx, listenerwire.SubscribeRequest{SessionID: session, Topics: topics, Capabilities: []string{}})
		if err != nil {
			return FollowResult{}, err
		}
		return FollowResult{Listener: &answer}, nil
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Subscribe(ctx, topics)
	return FollowResult{Answer: answer, Session: got.resolved.socket}, o.failed(got, err)
}

// UnfollowInput names the topics to remove, or All for every topic the session may remove. It
// must name topics or set All, not both.
type UnfollowInput struct {
	Topics []string
	All    bool
}

// UnfollowResult is an unsubscription's answer: the socket's, or under Config.SocketlessListener
// without a socket the listener's (Listener) and no Answer.
type UnfollowResult struct {
	Answer   agentsocket.UnsubscribeAnswer
	Listener *listenerclient.Result[listenerwire.UnsubscribeResponse]
}

// Unfollow removes topics from the calling session's subscriptions. Without a socket it fails with
// NO_SOCKET unless Config.SocketlessListener, which removes named topics through the listener;
// removing every topic still needs the socket, which keeps the session's own topics.
func (o *Ops) Unfollow(ctx context.Context, in UnfollowInput) (UnfollowResult, error) {
	if in.All == (len(in.Topics) > 0) {
		return UnfollowResult{}, invalid("name the topics to remove or remove all of them, not both")
	}
	topics := in.Topics
	if in.All {
		topics = nil
	}
	if o.socket == nil {
		if !o.config.SocketlessListener || in.All {
			return UnfollowResult{}, o.noSocket("a topic subscription")
		}
		client, session, err := o.socketless(ctx)
		if err != nil {
			return UnfollowResult{}, err
		}
		answer, err := client.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: session, Topics: topics})
		if err != nil {
			return UnfollowResult{}, err
		}
		return UnfollowResult{Listener: &answer}, nil
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Unsubscribe(ctx, topics)
	return UnfollowResult{Answer: answer}, o.failed(got, err)
}

// TopicsResult is the calling session's subscriptions. With a socket: as its GET /session answer
// lists them. Under Config.SocketlessListener without a socket: the topics of the listener's
// interest record (Listener), each with the source registry, and no Refused or RegistrationError.
type TopicsResult struct {
	Topics            []agentsocket.Topic
	Refused           []agentsocket.TopicRefusal
	RegistrationError string
	Listener          *listenerclient.Result[listenerwire.InterestRow]
}

// Topics reads the calling session's subscriptions. Without a socket it fails with NO_SOCKET
// unless Config.SocketlessListener, which reads the listener's interest record.
func (o *Ops) Topics(ctx context.Context) (TopicsResult, error) {
	if o.socket == nil {
		if !o.config.SocketlessListener {
			return TopicsResult{}, o.noSocket("the list of topic subscriptions")
		}
		client, session, err := o.socketless(ctx)
		if err != nil {
			return TopicsResult{}, err
		}
		row, err := client.Interest(ctx, session)
		if err != nil {
			return TopicsResult{}, err
		}
		topics := make([]agentsocket.Topic, 0, len(row.Value.Topics))
		for _, topic := range row.Value.Topics {
			topics = append(topics, agentsocket.Topic{Topic: topic, Source: "registry"})
		}
		return TopicsResult{Topics: topics, Listener: &row}, nil
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return TopicsResult{}, err
	}
	return TopicsResult{Topics: r.socket.Topics, Refused: r.socket.Refused, RegistrationError: r.socket.RegistrationError}, nil
}

// Inbox reads at most limit messages (1 to 50) of the calling session's local program, newest
// first. It needs a socket, under either outcome of spec R41.
func (o *Ops) Inbox(ctx context.Context, limit int) (agentsocket.InboxAnswer, error) {
	if o.socket == nil {
		return agentsocket.InboxAnswer{}, o.noSocket("the inbox")
	}
	if limit < 1 || limit > 50 {
		return agentsocket.InboxAnswer{}, invalid("the inbox limit must be from 1 to 50")
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Inbox(ctx, limit)
	return answer, o.failed(got, err)
}

// ViewRole reads a role's live holder from the listener. A role with no live holder is
// ROLE_NOT_HELD, returned with the lookup that holds the listener's refusal.
func (o *Ops) ViewRole(ctx context.Context, role string) (listenerclient.RoleLookup, error) {
	if strings.TrimSpace(role) == "" {
		return listenerclient.RoleLookup{}, invalid("name a role")
	}
	_, client, err := o.reader(ctx)
	if err != nil {
		return listenerclient.RoleLookup{}, err
	}
	lookup, err := client.Role(ctx, role)
	if err != nil {
		return lookup, err
	}
	if lookup.NoHolder != nil {
		return lookup, &Error{Code: CodeRoleNotHeld, Detail: "the role " + role + " has no live holder (" + string(lookup.NoHolder.Reason) + ")", Applied: listenerclient.AppliedNo}
	}
	return lookup, nil
}

// ClaimResult is a role change's answer. With a socket: the socket's answer and the GET /session
// answer that the write's own connection read and checked the write against. Under
// Config.SocketlessListener without a socket: Listener, the listener's answer of POST
// /v1/roles/set, and no Answer or Session.
type ClaimResult struct {
	Answer   agentsocket.RoleAnswer
	Session  *agentsocket.Session
	Listener *listenerclient.Result[listenerwire.RoleSetResponse]
}

// Interest reads the calling session's interest record from the listener (GET
// /v1/interests/SESSION) under that session's login: with a socket, the session its GET /session
// names; without one, the detected session. With no session it fails with NO_SESSION, and in an
// agent session of unknown identity with UNKNOWN_IDENTITY.
func (o *Ops) Interest(ctx context.Context) (listenerclient.Result[listenerwire.InterestRow], error) {
	var session string
	if o.socket != nil {
		r, err := o.resolve(ctx)
		if err != nil {
			return listenerclient.Result[listenerwire.InterestRow]{}, err
		}
		session = r.detection.Session
	} else {
		detected, err := o.detectedSession()
		if err != nil {
			return listenerclient.Result[listenerwire.InterestRow]{}, err
		}
		session = detected
	}
	return o.interest(ctx, session)
}

// ClaimRole takes a role for the calling session, also a role that another session holds (spec
// R42), through the socket's POST /role. Without a socket it fails with NO_SOCKET unless
// Config.SocketlessListener, which claims the role through the listener's POST /v1/roles/set with
// no soft flag and no condition; the listener writes such a claim over another session's
// (store.Registry.SetRoleWithPrevious refuses only a soft or conditional claim). It reads no
// holder first.
func (o *Ops) ClaimRole(ctx context.Context, role string) (ClaimResult, error) {
	if strings.TrimSpace(role) == "" {
		return ClaimResult{}, invalid("name a role")
	}
	if o.socket == nil {
		if !o.config.SocketlessListener {
			return ClaimResult{}, o.noSocket("a role claim")
		}
		client, session, err := o.socketless(ctx)
		if err != nil {
			return ClaimResult{}, err
		}
		answer, err := client.SetRole(ctx, listenerwire.RoleSetRequest{SessionID: session, Role: role})
		if err != nil {
			return ClaimResult{}, err
		}
		return ClaimResult{Listener: &answer}, nil
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Role(ctx, role)
	return ClaimResult{Answer: answer, Session: got.resolved.socket}, o.failed(got, err)
}

// CompletionRequest is the GET /v1/sessions request that completes a session id. It carries the
// configured bearer when there is one and never trades a credential.
func (o *Ops) CompletionRequest(ctx context.Context) (*http.Request, error) {
	o.mu.Lock()
	settings, err := o.loadSettings()
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	bearer, err := bearerOf(ctx, settings)
	if err != nil {
		return nil, err
	}
	if bearer == "" && o.unknownIdentity() {
		return nil, o.identityRefusal()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(settings.URL, "/")+"/v1/sessions?limit=20", nil)
	if err != nil {
		return nil, invalid("the listener address could not make a request")
	}
	if o.config.UserAgent != "" {
		request.Header.Set("User-Agent", o.config.UserAgent)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	return request, nil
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
	CodeUnknownIdentity        = "UNKNOWN_IDENTITY"
)

// Problem is the one problem for an error of an operation: *Error, *listenerclient.Error,
// *agentsocket.Error, *slackpost.Error or *BroadcastError, with code, detail, status, applied,
// retryable, the key or invocation id to send again, the request id, the expected fields or the
// resend instruction as a hint, and a broadcast's steps. A socket's own answer keeps its words as
// the detail. Another error is FAILED with its text.
func Problem(err error) problem.Problem {
	var own *Error
	var listener *listenerclient.Error
	var socket *agentsocket.Error
	var slack *slackpost.Error
	var broadcast *BroadcastError
	var p problem.Problem
	switch {
	case errors.As(err, &broadcast):
		return broadcastProblem(broadcast.Result)
	case errors.As(err, &own):
		p = problem.Problem{Code: own.Code, Detail: sentence(own.Detail), Applied: problem.Applied(own.Applied), IdempotencyKey: own.Key}
	case errors.As(err, &listener):
		p = problem.Problem{Code: listener.Code, Detail: sentence(listener.Detail), Status: listener.Status, Applied: problem.Applied(listener.Applied), IdempotencyKey: listener.IdempotencyKey, RequestID: listener.RequestID}
		if listener.Retryable {
			retryable := true
			p.Retryable = &retryable
		}
		switch {
		case listener.Applied == listenerclient.AppliedUnknown:
			p.Hint = "The message may have landed. Send it again with the same idempotency key and inputs: the listener does not deliver one key twice."
		case len(listener.Expected) > 0:
			p.Hint = "The listener expects: " + strings.Join(listener.Expected, ", ") + "."
		}
	case errors.As(err, &socket):
		detail := socket.Detail
		if socket.Status == 0 {
			detail = sentence(detail)
		}
		retryable := socket.Retryable
		p = problem.Problem{Code: socket.Code, Detail: detail, Status: socket.Status, Applied: problem.Applied(socket.Applied), Retryable: &retryable}
		if socket.Applied == listenerclient.AppliedUnknown {
			p.Hint = "The agent socket may have applied the change, and it is not sent again. Read the session's state before you repeat it."
		}
	case errors.As(err, &slack):
		// A slackpost.Error's Detail is the Bun poster's whole message, printed as it is.
		p = problem.Problem{Code: string(slack.Code), Detail: slack.Detail, Applied: problem.AppliedNo}
		if slack.SlackError != "" {
			p.Problems = []string{"Slack answered " + slack.SlackError + "."}
		}
		if slack.MayHavePosted() {
			p.Applied = problem.AppliedUnknown
			p.Hint = "The post may have landed, and posting again may post it twice. Look in the channel before you post again."
		}
	default:
		p = problem.Problem{Code: "FAILED", Detail: sentence(err.Error())}
	}
	return p
}

// broadcastProblem lists every step. Each failed step whose message may have landed (unknown) or
// whose answer was lost after the write (answer_lost) gets the session send that recovers it with
// its key: the listener does not deliver one key twice, and gives a landed message's receipt back.
// Only an unknown step makes the broadcast's outcome unknown.
func broadcastProblem(result BroadcastResult) problem.Problem {
	p := problem.Problem{Code: "BROADCAST_INCOMPLETE", InvocationID: result.InvocationID}
	var failures, reruns []string
	resent := map[problem.Applied]bool{}
	for _, step := range result.Sent {
		p.Steps = append(p.Steps, problem.Step{Step: step.Session, Applied: problem.AppliedYes, Key: step.Key})
	}
	for _, step := range result.Failed {
		applied := problem.Applied(step.Applied())
		p.Steps = append(p.Steps, problem.Step{Step: step.Session, Applied: applied, Key: step.Key})
		failures = append(failures, step.Session+": "+Problem(step.Err).Code)
		if applied == problem.AppliedUnknown {
			p.Applied = problem.AppliedUnknown
		}
		if applied == problem.AppliedUnknown || applied == problem.AppliedAnswerLost {
			resent[applied] = true
			reruns = append(reruns, "envoy session send "+step.Session+" --idempotency-key "+step.Key)
		}
	}
	p.Detail = fmt.Sprintf("The broadcast sent to %d of %d sessions; these failed: %s.", len(result.Sent), len(result.Sent)+len(result.Failed), strings.Join(failures, "; "))
	if len(reruns) > 0 {
		var whose []string
		for _, applied := range []problem.Applied{problem.AppliedUnknown, problem.AppliedAnswerLost} {
			if resent[applied] {
				whose = append(whose, string(applied))
			}
		}
		p.Hint = "A message may have landed. Send the same message again to each recipient whose step is " + strings.Join(whose, " or ") + ", with that step's key (" + strings.Join(reruns, "; ") + "): the listener does not deliver one key twice."
	}
	return p
}

// sentence ends text with a period and capitalises its first word only when that word is made of
// letters, so a detail that starts with an identifier (a variable, a topic, a file) keeps it as
// written.
func sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}
	word, _, _ := strings.Cut(text, " ")
	word = strings.TrimRight(word, ",;:")
	if word != "" && strings.IndexFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }) < 0 {
		first, size := utf8.DecodeRuneInString(text)
		text = string(unicode.ToUpper(first)) + text[size:]
	}
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}
