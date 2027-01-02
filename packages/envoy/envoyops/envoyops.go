// Package envoyops holds the Envoy messaging operations that the envoy command and envoy mcp
// serve share: finding sessions, direct messages, broadcasts, publications, topic subscriptions,
// the inbox and roles.
//
// New resolves the caller's environment once: the session predicate (agentsession.Detect) and,
// with ENVOY_AGENT_SOCKET, one agentsocket.Client that the Ops keeps for its lifetime, so the first
// valid GET /session binds it and a later different session refuses every call (SESSION_CHANGED).
// Each operation that needs the session reads it with agentsession.Resolve through that client,
// converting the answer as agentsocket.ReadSession does, so the binding holds from the first read.
// A local read (Inbox, Topics) reads GET /session once, on its own connection (spec R17 P1):
// agentsocket.Client.WithCheck resolves that answer before the call's request goes out. A local
// write (Follow, Unfollow, ClaimRole) first pins the owner with one read and then reads GET
// /session again on the write's own connection. A listener write (Send, Publish, Broadcast) pins
// the owner for its credential, and its write permit reads GET /session again before every
// attempt, a retry included (listenerclient.WithWritePermit), so a changed session, a failed
// registration, a turn that is over or a grant that no longer permits the write sends nothing more.
// The listener settings (envoysettings) and the listener client (listenerclient) are made on the
// first operation that calls the listener, for the owner session, and kept: a traded broker
// credential renews itself inside listenerclient's transport.
//
// With a socket, GET /session, subscribe, unsubscribe, role and inbox go to the socket; send,
// publish, the session list, the session record and the role lookup go to the listener with the
// socket's session and that session's credential. Without a socket, Follow, Unfollow, Topics,
// ClaimRole and Inbox fail with NO_SOCKET and send nothing, to the socket or the listener (spec
// R41). The sends and reads the listener permits still go to it, and ViewSelf reads the detected
// session's record from it. ClaimRole takes a role another session holds through the socket's POST
// /role (spec R42). A local operation's result is the socket's answer and makes no listener
// request.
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
	"net/url"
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
	Lookup        func(name string) (value string, ok bool)
	Ancestry      agentsession.Ancestry
	Hostname      func() (string, error)
	SettingsPath  string
	UserAgent     string
	SocketTimeout time.Duration
	Transport     http.RoundTripper
	Detect        func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection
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
	session, err := o.socket.Session(ctx)
	if err != nil {
		return resolved{}, o.socketSessionError(err)
	}
	return o.detectionOf(ctx, session)
}

func (o *Ops) detectionOf(ctx context.Context, session agentsocket.Session) (resolved, error) {
	detection, err := agentsession.Resolve(ctx, o.config.Lookup, o.config.Ancestry, func(context.Context, string) (agentsession.SocketSession, error) {
		return session.SocketSession(), nil
	})
	if err != nil {
		return resolved{}, o.socketSessionError(err)
	}
	return resolved{detection: detection, socket: &session}, nil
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

type checked struct {
	ran      bool
	resolved resolved
}

func (o *Ops) checkedSocket(ctx context.Context) (*agentsocket.Client, *checked) {
	got := &checked{}
	view := o.socket.WithCheck(func(session agentsocket.Session) error {
		got.ran = true
		r, err := o.detectionOf(ctx, session)
		got.resolved = r
		return err
	})
	return view, got
}

func (o *Ops) failed(got *checked, err error) error {
	if err != nil && !got.ran {
		return o.socketSessionError(err)
	}
	return err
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
	options := o.callerOptions(settings, owner)
	if err := o.callCredential(ctx, settings, &options); err != nil {
		return nil, err
	}
	client, err := listenerclient.NewCaller(ctx, options)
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

func (o *Ops) callerOptions(settings envoysettings.Settings, owner string) listenerclient.Options {
	lookup := o.config.Lookup
	return listenerclient.Options{
		BaseURL:      settings.Listener().String(),
		Proxy:        settings.Proxy(),
		UserAgent:    o.config.UserAgent,
		Lookup:       func(name string) string { value, _ := lookup(name); return value },
		OwnerSession: owner,
		Managed:      o.detection.Socket != "",
		Transport:    o.config.Transport,
	}
}

func (o *Ops) callCredential(ctx context.Context, settings envoysettings.Settings, options *listenerclient.Options) error {
	if options.Managed {
		return nil
	}
	bearer, err := settings.Bearer(ctx)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return ctx.Err()
	default:
		return &Error{Code: CodeSettings, Detail: err.Error(), Applied: listenerclient.AppliedNo}
	}
	if bearer == "" && o.unknownIdentity() {
		return o.identityRefusal()
	}
	options.Bearer = bearer
	return nil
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
	return &Error{Code: CodeUnknownIdentity, Detail: "this agent session's identity cannot be read (" + o.detection.Reason + "), and envoy sends nothing as a process with no session. Run it where " + agentsession.SocketVar + " names the session's agent socket, which names the session, or set " + strings.Join(agentsession.SessionVariables(o.detection.Harness), " or ") + " to the session's id", Applied: listenerclient.AppliedNo}
}

func (o *Ops) noSocket(what string) error {
	return &Error{Code: CodeNoSocket, Detail: what + " belongs to the session's local program, and " + agentsession.SocketVar + " names no agent socket, so nothing was sent: " + o.detection.Reason, Applied: listenerclient.AppliedNo}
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
// whose first attempt gets no answer is sent once more with the same key. A kept message (KEPT,
// which Stored reports) and a taken key (KEY_TAKEN) return the listener's result beside the
// *listenerclient.Error: Raw, Status and Headers, and for KEPT the decoded Value.
func (o *Ops) Send(ctx context.Context, in SendInput) (listenerclient.Result[listenerwire.SendResponse], error) {
	var none listenerclient.Result[listenerwire.SendResponse]
	if strings.TrimSpace(in.Session) == "" {
		return none, invalid("a direct message needs a target session")
	}
	p, err := o.writePermit(ctx)
	if err != nil {
		return none, err
	}
	write := agentsocket.Write{Route: "envoy.send", Destination: in.Session, Key: in.Message.IdempotencyKey}
	ready, err := p.clear(ctx, write)
	if err != nil {
		return none, err
	}
	write.Key = ready.key
	client, err := p.caller(ctx)
	if err != nil {
		return none, err
	}
	result, err := client.Send(p.at(ctx, write), listenerwire.SendRequest{MessageBody: messageBody(in.Message, ready.key, ready.resolved.detection.ReplyAddress), TargetSession: in.Session})
	return result, failure(err, "envoy session send", in.Session, ready)
}

// Stored says whether err is the listener's 202 answer to a send or a publish: the listener stored
// the message and no live session took it. The envoy command counts it as done (exit 0) and prints
// the listener's bytes, which the result beside err holds, and Broadcast counts such a step in
// BroadcastResult.Stored.
func Stored(err error) bool {
	var listener *listenerclient.Error
	return errors.As(err, &listener) && listener.Code == "KEPT"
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
// message (KEPT, which Stored reports) and a taken key (KEY_TAKEN) return the listener's result
// beside the *listenerclient.Error: Raw, Status and Headers, and for KEPT the decoded Value.
func (o *Ops) Publish(ctx context.Context, in PublishInput) (listenerclient.Result[listenerwire.PublishResponse], error) {
	var none listenerclient.Result[listenerwire.PublishResponse]
	if strings.TrimSpace(in.Topic) == "" {
		return none, invalid("a publication needs a topic")
	}
	p, err := o.writePermit(ctx)
	if err != nil {
		return none, err
	}
	write := agentsocket.Write{Route: "envoy.publish", Destination: in.Topic, Key: in.Message.IdempotencyKey}
	ready, err := p.clear(ctx, write)
	if err != nil {
		return none, err
	}
	write.Key = ready.key
	client, err := p.caller(ctx)
	if err != nil {
		return none, err
	}
	body := messageBody(in.Message, ready.key, ready.resolved.detection.Session)
	body.Payload = in.Payload
	result, err := client.Publish(p.at(ctx, write), listenerwire.PublishRequest{MessageBody: body, Topic: in.Topic, Keep: in.Keep})
	return result, failure(err, "envoy topic publish", in.Topic, ready)
}

func (f SessionFilter) query() listenerwire.SessionsQuery {
	return listenerwire.SessionsQuery{
		Machine: f.Machine, Dir: f.Dir, Title: f.Title, IncludeUnresponsive: f.IncludeUnresponsive,
		OmitSubagents: !f.Subagents, OmitUntitled: !f.Untitled,
	}
}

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
	return &Error{Code: CodeNoSession, Detail: "this process names no Envoy session: " + o.detection.Reason + ". Run it in an agent session (omp, claude or codex), or where " + agentsession.SocketVar + " names an agent session's socket", Applied: listenerclient.AppliedNo}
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
// /v1/sessions, and Sessions, the whole matching set the preview read, which is nil only beside
// the error of a read that failed. Its JSON is {"query","items","total"}, query holding each query
// key the send gives the listener with its value, and only {"query"} when Sessions is nil.
type BroadcastPreview struct {
	Query    listenerwire.SessionsQuery
	Sessions *listenerclient.SessionsList
}

// MarshalJSON encodes the preview as its type's comment says.
func (p BroadcastPreview) MarshalJSON() ([]byte, error) {
	query := map[string]string{}
	for key, values := range p.Query.Values() {
		query[key] = strings.Join(values, ",")
	}
	if p.Sessions == nil {
		return json.Marshal(struct {
			Query map[string]string `json:"query"`
		}{query})
	}
	return json.Marshal(struct {
		Query map[string]string `json:"query"`
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}{query, p.Sessions.RawItems(), p.Sessions.Total})
}

// PreviewBroadcast shows the broadcast's recipients and writes nothing (spec R15): it reads the
// whole matching set from the listener once, with no limit and the query the send will give. In
// an agent session of unknown identity it fails with UNKNOWN_IDENTITY, since it cannot leave out
// the caller.
func (o *Ops) PreviewBroadcast(ctx context.Context, in BroadcastInput) (BroadcastPreview, error) {
	if o.unknownIdentity() {
		return BroadcastPreview{}, o.identityRefusal()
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
	list = (&permit{o: o, pinned: r, client: client}).previewed(list)
	return BroadcastPreview{Query: query, Sessions: &list}, nil
}

// BroadcastStep is the write to one recipient: Answer when it was sent or stored, else Err. Its
// JSON is {"session_id","key","answer"} for a sent or stored step, answer being the listener's
// bytes as they came, and {"session_id","key","applied","problem"} for a failed one, problem being
// Problem(Err) completed with problem.Complete.
type BroadcastStep struct {
	Session string
	Key     string
	Answer  *listenerclient.Result[listenerwire.SendResponse]
	Err     error
	grant   bool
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

// Applied says whether the step's write took effect: yes for a sent or stored step, else its
// error's applied value (unknown when the write may have landed).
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
// to, and each recipient's step: sent, stored (a 202 answer: the listener stored the message and
// no live session took it) or failed. Its JSON is {"invocation_id","total","sent","stored",
// "failed"}, with an empty list for no step.
type BroadcastResult struct {
	InvocationID string          `json:"invocation_id"`
	Total        int             `json:"total"`
	Sent         []BroadcastStep `json:"sent"`
	Stored       []BroadcastStep `json:"stored"`
	Failed       []BroadcastStep `json:"failed"`
}

// MarshalJSON encodes the result as its type's comment says.
func (r BroadcastResult) MarshalJSON() ([]byte, error) {
	type plain BroadcastResult
	out := plain(r)
	if out.Sent == nil {
		out.Sent = []BroadcastStep{}
	}
	if out.Stored == nil {
		out.Stored = []BroadcastStep{}
	}
	if out.Failed == nil {
		out.Failed = []BroadcastStep{}
	}
	return json.Marshal(out)
}

// BroadcastError is a broadcast that wrote and whose writes were not each sent or stored: Result
// holds every step. Problem gives its steps, each {step: session id, applied, key}.
type BroadcastError struct {
	Result BroadcastResult
}

func (e *BroadcastError) Error() string {
	return fmt.Sprintf("the broadcast sent to %d of %d sessions", len(e.Result.Sent), e.Result.steps())
}

// Broadcast reads the recipients again and sends to each, with each recipient's own key, or in a
// Go harness message turn the reply grant's key to the grant's destination. A failure before the
// first write is the error; a 202 answer is a step in Stored, not a failure; a failed write is a
// step in Failed, the others still go, and the error is a *BroadcastError holding the same result. In an agent session of unknown identity it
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
	p, err := o.writePermit(ctx)
	if err != nil {
		return result, err
	}
	client, err := p.caller(ctx)
	if err != nil {
		return result, err
	}
	query, err := o.broadcastQuery(p.pinned, in)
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
		write := agentsocket.Write{Route: "envoy.send", Destination: recipient.SessionID}
		ready, err := p.clear(ctx, write)
		if err != nil {
			step.Err = err
			result.Failed = append(result.Failed, step)
			continue
		}
		if ready.key != "" {
			key, step.Key = ready.key, ready.key
		}
		write.Key, step.grant = key, ready.grant
		answer, err := client.Send(p.at(ctx, write), listenerwire.SendRequest{MessageBody: messageBody(in.Message, key, ready.resolved.detection.ReplyAddress), TargetSession: recipient.SessionID})
		switch {
		case Stored(err):
			step.Answer = &answer
			result.Stored = append(result.Stored, step)
		case err != nil:
			step.Err = failure(err, "envoy session send", recipient.SessionID, ready)
			result.Failed = append(result.Failed, step)
		default:
			step.Answer = &answer
			result.Sent = append(result.Sent, step)
		}
	}
	if len(result.Failed) > 0 {
		return result, &BroadcastError{Result: result}
	}
	return result, nil
}

func (r BroadcastResult) steps() int { return len(r.Sent) + len(r.Stored) + len(r.Failed) }

// FollowResult is a subscription's answer: the socket's answer and the GET /session answer that
// the write's own connection read and checked the write against.
type FollowResult struct {
	Answer  agentsocket.SubscribeAnswer
	Session *agentsocket.Session
}

// Follow adds topics to the calling session's subscriptions and keeps the rest. Without a socket
// it fails with NO_SOCKET.
func (o *Ops) Follow(ctx context.Context, topics []string) (FollowResult, error) {
	if len(topics) == 0 {
		return FollowResult{}, invalid("name a topic to follow")
	}
	if o.socket == nil {
		return FollowResult{}, o.noSocket("a topic subscription")
	}
	if _, err := o.resolve(ctx); err != nil {
		return FollowResult{}, err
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

// UnfollowResult is an unsubscription's answer, the socket's.
type UnfollowResult struct {
	Answer agentsocket.UnsubscribeAnswer
}

// Unfollow removes topics from the calling session's subscriptions. Without a socket it fails with
// NO_SOCKET.
func (o *Ops) Unfollow(ctx context.Context, in UnfollowInput) (UnfollowResult, error) {
	if in.All == (len(in.Topics) > 0) {
		return UnfollowResult{}, invalid("name the topics to remove or remove all of them, not both")
	}
	topics := in.Topics
	if in.All {
		topics = nil
	}
	if o.socket == nil {
		return UnfollowResult{}, o.noSocket("a topic subscription")
	}
	if _, err := o.resolve(ctx); err != nil {
		return UnfollowResult{}, err
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Unsubscribe(ctx, topics)
	return UnfollowResult{Answer: answer}, o.failed(got, err)
}

// TopicsResult is the calling session's subscriptions, as its GET /session answer lists them.
type TopicsResult struct {
	Topics            []agentsocket.Topic
	Refused           []agentsocket.TopicRefusal
	RegistrationError string
}

// Topics reads the calling session's subscriptions. Without a socket it fails with NO_SOCKET.
func (o *Ops) Topics(ctx context.Context) (TopicsResult, error) {
	if o.socket == nil {
		return TopicsResult{}, o.noSocket("the list of topic subscriptions")
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return TopicsResult{}, err
	}
	return TopicsResult{Topics: r.socket.Topics, Refused: r.socket.Refused, RegistrationError: r.socket.RegistrationError}, nil
}

// Inbox reads at most limit messages (1 to 50) of the calling session's local program, newest
// first. Without a socket it fails with NO_SOCKET.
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
		return lookup, &Error{Code: CodeRoleNotHeld, Detail: "the role " + role + " has no live holder (" + string(lookup.NoHolder.Reason) + ")", Applied: listenerclient.AppliedNo, Status: lookup.Status, RequestID: lookup.RequestID}
	}
	return lookup, nil
}

// ClaimResult is a role change's answer: the socket's answer and the GET /session answer that the
// write's own connection read and checked the write against.
type ClaimResult struct {
	Answer  agentsocket.RoleAnswer
	Session *agentsocket.Session
}

// ClaimRole takes a role for the calling session, also a role that another session holds (spec
// R42), through the socket's POST /role. It reads no holder first. Without a socket it fails with
// NO_SOCKET.
func (o *Ops) ClaimRole(ctx context.Context, role string) (ClaimResult, error) {
	if strings.TrimSpace(role) == "" {
		return ClaimResult{}, invalid("name a role")
	}
	if o.socket == nil {
		return ClaimResult{}, o.noSocket("a role claim")
	}
	if _, err := o.resolve(ctx); err != nil {
		return ClaimResult{}, err
	}
	socket, got := o.checkedSocket(ctx)
	answer, err := socket.Role(ctx, role)
	return ClaimResult{Answer: answer, Session: got.resolved.socket}, o.failed(got, err)
}

// CompletionRequest is the GET /v1/sessions request that completes a session id, and the proxy it
// goes through (envoysettings.Settings.Proxy; nil goes direct). It carries only a credential that
// needs no file read, no command and no trade (envoysettings.CompletionBearer), and it gives an
// error, so no request, when the call would need one, and on a managed session, whose calls need
// the session's login. The settings read ends when ctx ends.
func (o *Ops) CompletionRequest(ctx context.Context) (*http.Request, *url.URL, error) {
	type loaded struct {
		settings envoysettings.Settings
		err      error
	}
	done := make(chan loaded, 1)
	go func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		settings, err := o.loadSettings()
		done <- loaded{settings, err}
	}()
	var settings envoysettings.Settings
	select {
	case got := <-done:
		if got.err != nil {
			return nil, nil, got.err
		}
		settings = got.settings
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	options := o.callerOptions(settings, "")
	var ready bool
	options.Bearer, ready = settings.CompletionBearer()
	if ready && options.Bearer == "" && o.unknownIdentity() {
		return nil, nil, o.identityRefusal()
	}
	bearer, ok := listenerclient.CompletionCredential(options, ready)
	if !ok {
		return nil, nil, &Error{Code: "NOT_SIGNED_IN", Detail: "completion carries no credential that needs a file read, a command or a broker trade, so it sends nothing", Applied: listenerclient.AppliedNo}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(settings.URL, "/")+"/v1/sessions?limit=20", nil)
	if err != nil {
		return nil, nil, invalid("the listener address could not make a request")
	}
	if o.config.UserAgent != "" {
		request.Header.Set("User-Agent", o.config.UserAgent)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	return request, options.Proxy, nil
}

// Error is a refusal of this package: Code says what, Detail says it in words with no secret,
// Applied is a listenerclient.Applied* value, Key is the idempotency key or invocation id the
// caller sends again, when there is one, and Status and RequestID are those of the listener's
// answer that the refusal reports, when there is one.
type Error struct {
	Code      string
	Detail    string
	Applied   string
	Key       string
	Status    int
	RequestID string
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
	var write *writeFailure
	var p problem.Problem
	switch {
	case errors.As(err, &broadcast):
		return broadcastProblem(broadcast.Result)
	case errors.As(err, &own):
		p = problem.Problem{Code: own.Code, Detail: sentence(own.Detail), Status: own.Status, Applied: problem.Applied(own.Applied), IdempotencyKey: own.Key, RequestID: own.RequestID}
	case errors.As(err, &listener):
		p = problem.Problem{Code: listener.Code, Detail: sentence(listener.Detail), Status: listener.Status, Applied: problem.Applied(listener.Applied), IdempotencyKey: listener.IdempotencyKey, RequestID: listener.RequestID}
		if listener.Retryable {
			retryable := true
			p.Retryable = &retryable
		}
		granted := errors.As(err, &write) && write.grant
		if granted {
			p.IdempotencyKey = ""
		}
		switch {
		case listener.Applied == listenerclient.AppliedUnknown && granted:
			p.Hint = "The message may have landed. It went with the reply grant's key, which only the Go harness may send again: send nothing again for this turn."
		case listener.Applied == listenerclient.AppliedUnknown && write != nil && p.IdempotencyKey != "":
			p.Hint = "The message may have landed. Send it again with the same idempotency key, the same message and the same target, while the listener still holds the key: " + write.command + " " + write.target + " --idempotency-key " + p.IdempotencyKey + ". The listener does not deliver one key twice."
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

func broadcastProblem(result BroadcastResult) problem.Problem {
	p := problem.Problem{Code: "BROADCAST_INCOMPLETE", InvocationID: result.InvocationID}
	var outcomes, reruns []string
	resent := map[problem.Applied]bool{}
	keyOf := func(step BroadcastStep) string {
		if step.grant {
			return ""
		}
		return step.Key
	}
	for _, step := range result.Sent {
		p.Steps = append(p.Steps, problem.Step{Step: step.Session, Applied: problem.AppliedYes, Key: keyOf(step)})
		outcomes = append(outcomes, step.Session+": sent")
	}
	for _, step := range result.Stored {
		p.Steps = append(p.Steps, problem.Step{Step: step.Session, Applied: problem.AppliedYes, Key: keyOf(step)})
		outcomes = append(outcomes, step.Session+": stored, not delivered yet")
	}
	for _, step := range result.Failed {
		applied := problem.Applied(step.Applied())
		code := Problem(step.Err).Code
		p.Steps = append(p.Steps, problem.Step{Step: step.Session, Applied: applied, Key: keyOf(step)})
		switch {
		case applied == problem.AppliedYes:
			outcomes = append(outcomes, step.Session+": stored, not delivered yet ("+code+")")
		case applied == problem.AppliedUnknown || applied == problem.AppliedAnswerLost:
			outcomes = append(outcomes, step.Session+": unknown ("+code+")")
		default:
			outcomes = append(outcomes, step.Session+": failed ("+code+")")
		}
		if applied == problem.AppliedUnknown {
			p.Applied = problem.AppliedUnknown
		}
		if (applied == problem.AppliedUnknown || applied == problem.AppliedAnswerLost) && keyOf(step) != "" {
			resent[applied] = true
			reruns = append(reruns, "envoy session send "+step.Session+" --idempotency-key "+step.Key)
		}
	}
	p.Detail = fmt.Sprintf("The broadcast sent to %d of %d sessions", len(result.Sent), result.steps())
	if len(result.Stored) > 0 {
		p.Detail += fmt.Sprintf(" and stored %d", len(result.Stored))
	}
	p.Detail += ": " + strings.Join(outcomes, "; ") + "."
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
