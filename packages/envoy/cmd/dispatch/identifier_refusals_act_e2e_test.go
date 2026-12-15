//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

func init() {
	registerIdentifierStackEnv(func(t *testing.T, role string, env map[string]string) {
		t.Helper()
		stand := modeltest.New(t,
			modeltest.Rule{
				Contains: "You write a text again for its reader.",
				Reply:    modeltest.Reply{Text: `{"question":"Which option should proceed?","options":[{"label":"Option A","description":"Take option A."}],"multiple":false}`},
			},
			modeltest.Rule{
				Contains: "You define words for a reader.",
				Reply:    modeltest.Reply{Text: `{"definitions":[{"words":"transaction","meaning":"A unit of work that commits all writes together.","links":[]}]}`},
			},
		)
		env["DISPATCH_TEST_MODEL_URL"] = stand.URL
		env["DISPATCH_REWRITE_DEFINE_MODEL_KIND"] = "anthropic"
		env["DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT"] = "stand-in-rewrite-define"
		env["DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE"] = "1000000"
	})
	registerIdentifierGitHubEntries(
		"r02-delete-api-v1-projects-key-spec-sources-owner-repo-q-session-person-token",
		"r02-delete-api-v1-projects-key-spec-sources-owner-repo-q-session-broker-own-session",
		"r02-delete-api-v1-projects-key-spec-sources-owner-repo-q-session-broker-other-session",
	)
}

const (
	actRowSideLeft  = "ACTCRLEFTA"
	actRowSideRight = "ACTCRRIGHTB"
	// actRowControlLeft and actRowControlRight are the side tokens of the ordinary, LF and CRLF
	// values, which no lone-CR value shares: H logs an accepted value (the access log's caller, an
	// interrupt's acting_session), and each enforcement build's stop scans its stderr for
	// actRowSideLeft and actRowSideRight.
	actRowControlLeft  = "ACTOKLEFTA"
	actRowControlRight = "ACTOKRIGHTB"

	actRowOtherSession         = "0195d1a0-3242-7000-8000-00000000a2e9"
	actRowFollowerTarget       = "0195d1a0-3242-7000-8000-00000000a2f1"
	actRowSubscriberTarget     = "0195d1a0-3242-7000-8000-00000000a2f2"
	actRowBroadcastTarget      = "0195d1a0-3242-7000-8000-00000000a2f3"
	actRowInterruptTarget      = "0195d1a0-3242-7000-8000-00000000a2f4"
	actRowMessageTarget        = "0195d1a0-3242-7000-8000-00000000a2f5"
	actRowRewordSession        = "0195d1a0-3242-7000-8000-00000000a2f6"
	actRowApproveBrokerToken   = "actrow-broker-approve-only-token"
	actRowApproveBrokerSession = "0195d1a0-3242-7000-8000-00000000a2b1"
)

type actRowCredKind int

const (
	actRowCredPersonal actRowCredKind = iota
	actRowCredBrokerOwn
	actRowCredBrokerOther
)

type actRowStackState struct {
	mu                      sync.Mutex
	personalApproveToken    string
	personalApproveWarmedAt time.Time
	approveBrokerRegistered bool
	brokerRelaysRegistered  bool
	interruptSubscribed     bool
	broadcastRegistered     bool
	readFixtures            *actRowReadFixtures
}

type actRowReadFixtures struct {
	IssueKey        string
	PrimaryDocID    string
	ProjectDocID    string
	ProjectDocSlug  string
	AgentDocID      string
	AskID           string
	CommentID       string
	MessageID       string
	BroadcastID     string
	DefinitionID    string
	AgentTokenID    string
	DecisionBlockID string
	DecisionDocID   string
	DecisionSHA256  string
	ThreadID        string
}

var (
	actRowStackStatesMu sync.Mutex
	actRowStackStates   = map[*identifierRoleStack]*actRowStackState{}
)

func actRowStateFor(stack *identifierRoleStack) *actRowStackState {
	actRowStackStatesMu.Lock()
	defer actRowStackStatesMu.Unlock()
	st := actRowStackStates[stack]
	if st == nil {
		st = &actRowStackState{}
		actRowStackStates[stack] = st
	}
	return st
}

func actRowEnsurePersonalApproveToken(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.personalApproveToken == "" {
		h := stack.credentialHeaders(t, credPersonCookie, http.MethodPost, "/api/v1/me/agent-tokens")
		h.Set("User-Agent", "actrow-mint-approve-"+stack.Role)
		body := `{"name":"actrow-approve","scopes":["person","approve"]}`
		ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Process.url("/api/v1/me/agent-tokens"), idRefCanonicalHost, h, body)
		if ans.status != http.StatusCreated {
			t.Fatalf("%s mint personal person+approve token: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(ans.body, &out); err != nil || out.Token == "" {
			t.Fatalf("%s decode minted person+approve token: err=%v body=%s", stack.Role, err, string(ans.body))
		}
		st.personalApproveToken = out.Token
		actRowNoteTokenName(stack, "actrow-approve")
	}
	// Touch last_used_at before the refusal effect snapshot so authentication within the
	// one-minute update window does not mutate agent_tokens during a refused request.
	if time.Since(st.personalApproveWarmedAt) > 30*time.Second {
		h := http.Header{
			"Authorization": {"Bearer " + st.personalApproveToken},
			"User-Agent":    {"actrow-warm-approve-" + stack.Role},
		}
		ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Process.url("/api/v1/whoami"), idRefCanonicalHost, h, "")
		if ans.status != http.StatusOK {
			t.Fatalf("%s warm personal person+approve token: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		st.personalApproveWarmedAt = time.Now()
	}
	return st.personalApproveToken
}

func actRowEnsureApproveBrokerToken(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.approveBrokerRegistered {
		return
	}
	stack.Rig.broker.Says(actRowApproveBrokerToken, ciphertoken.Introspection{
		Active:       true,
		Session:      actRowApproveBrokerSession,
		Person:       idRefPersonEmail,
		ProjectScope: ciphertoken.ProjectScopePerson,
		Scope:        ciphertoken.ScopeApprove,
		ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   stack.Rig.agentCaller.JKT(),
	})
	st.approveBrokerRegistered = true
}

func actRowEnsureBrokerRelays(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	if stack.Probes == nil || stack.Probes.BrokerFront == nil {
		return
	}
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.brokerRelaysRegistered {
		return
	}
	writeJSON := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}
	}
	bf := stack.Probes.BrokerFront
	bf.RegisterRelay(http.MethodGet, "/v1/pending", writeJSON(`{"pending":[]}`))
	bf.RegisterRelay(http.MethodGet, "/v1/grants", writeJSON(`{"grants":[]}`))
	bf.RegisterRelay(http.MethodGet, "/v1/launcher-credentials", writeJSON(`{"credentials":[]}`))
	bf.RegisterRelay(http.MethodGet, "/v1/person-signins", writeJSON(`{"signins":[]}`))
	bf.RegisterRelay(http.MethodGet, "/.well-known/oauth-authorization-server", writeJSON(`{"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["dispatch"]}`))
	bf.RegisterRelay(http.MethodPost, "/v1/machine-logins/lookup", writeJSON(
		`{"record_id":"actrow-record","kind":"launcher_credential","state":"pending","approver":"`+idRefPersonEmail+`","machine_account":null,"thumbprint":null,"enrollment":null,"session":{},"identifiers":["box-1"],"service":null,"dispatch_scopes":null,"reason":"e2e","lifetime_seconds":3600,"rules_version":"v1","expires_at":"2030-01-01T00:00:00Z","requested_at":"2026-01-01T00:00:00Z","decided":null}`,
	))
	bf.RegisterRelay(http.MethodPost, "/v1/credential-requests/actrow-record/approve", writeJSON(`{"credential_id":"actrow-cred-1","state":"approved"}`))
	bf.RegisterRelay(http.MethodPost, "/v1/credential-requests/actrow-record/deny", writeJSON(`{"state":"denied"}`))
	bf.RegisterRelay(http.MethodPost, "/v1/credential-requests/actrow-record/dismiss", writeJSON(`{"record_id":"actrow-record","dismissed_by":"`+idRefPersonEmail+`","dismissed_at":"2026-01-01T00:00:00Z"}`))
	bf.RegisterRelay(http.MethodPost, "/v1/grants/actrow-record/revoke-by-approver", writeJSON(`{"state":"revoked"}`))
	bf.RegisterRelay(http.MethodPost, "/v1/launcher-credentials/actrow-record/revoke-by-approver", writeJSON(`{"state":"revoked"}`))
	bf.RegisterRelay(http.MethodPost, "/v1/person-signins/actrow-record/revoke", writeJSON(`{"state":"revoked","tokens_ended":1}`))
	st.brokerRelaysRegistered = true
}

func actRowBrokerSessionFor(needsApprove bool) string {
	if needsApprove {
		return actRowApproveBrokerSession
	}
	return idRefBrokerSession
}

func actRowApplyCredential(t *testing.T, stack *identifierRoleStack, req *identifierBuiltRequest, kind actRowCredKind, needsApprove bool) {
	t.Helper()
	actRowEnsureBrokerRelays(t, stack)
	if req.Headers == nil {
		req.Headers = http.Header{}
	}
	switch kind {
	case actRowCredPersonal:
		if needsApprove {
			tok := actRowEnsurePersonalApproveToken(t, stack)
			req.Credential = credUnauthenticated
			req.Headers.Set("Authorization", "Bearer "+tok)
		} else {
			req.Credential = credPersonalPerson
		}
	case actRowCredBrokerOwn, actRowCredBrokerOther:
		if needsApprove {
			actRowEnsureApproveBrokerToken(t, stack)
			signed := stack.Rig.agentCaller.Signed(t, req.Method, idRefCanonicalOrigin+req.Path, actRowApproveBrokerToken)
			req.Credential = credUnauthenticated
			req.Headers.Set("Authorization", signed.Header.Get("Authorization"))
			req.Headers.Set("DPoP", signed.Header.Get("DPoP"))
		} else {
			req.Credential = credBrokerPerson
		}
	}
}

func actRowCredKindFromBranch(branch string) actRowCredKind {
	switch {
	case strings.HasSuffix(branch, "broker-own-session"):
		return actRowCredBrokerOwn
	case strings.HasSuffix(branch, "broker-other-session"):
		return actRowCredBrokerOther
	default:
		return actRowCredPersonal
	}
}

func actRowSessionValue(form string, kind actRowCredKind, ownSession string) (string, []identifierSideTokenPair) {
	switch kind {
	case actRowCredPersonal:
		switch form {
		case "leading":
			return "\r" + actRowSideLeft + "-" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return actRowSideLeft + "-" + actRowSideRight + "\r", []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "only":
			return "\r", nil
		case "ordinary":
			return actRowControlLeft + "-clean-" + actRowControlRight, nil
		case "lf":
			return actRowControlLeft + "\n" + actRowControlRight, nil
		case "crlf":
			return actRowControlLeft + "\r\n" + actRowControlRight, nil
		}
	case actRowCredBrokerOwn:
		switch form {
		case "leading":
			return "\r" + ownSession, nil
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return ownSession + "\r", nil
		case "only":
			return "\r", nil
		case "ordinary":
			return ownSession, nil
		case "lf":
			return ownSession + "\n", nil
		case "crlf":
			return ownSession + "\r\n", nil
		}
	case actRowCredBrokerOther:
		switch form {
		case "leading":
			return "\r" + actRowSideLeft + "-" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return actRowSideLeft + "-" + actRowSideRight + "\r", []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "only":
			return "\r", nil
		case "ordinary":
			return actRowOtherSession, nil
		case "lf":
			return actRowControlLeft + "\n" + actRowControlRight, nil
		case "crlf":
			return actRowControlLeft + "\r\n" + actRowControlRight, nil
		}
	}
	panic("actRowSessionValue: unsupported form " + form)
}

func actRowAppendQueryParam(path, key, val string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + key + "=" + url.QueryEscape(val)
}

func actRowExtraTables(effects []string) []string {
	var tables []string
	for _, eff := range effects {
		if eff == "" || eff == "request_keys" || eff == "accesslog-note" || strings.Contains(eff, ":") {
			continue
		}
		if isSafeSQLIdent(eff) && !slices.Contains(tables, eff) {
			tables = append(tables, eff)
		}
	}
	return tables
}

func actRowMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(b)
}

func actRowSendAs(t *testing.T, stack *identifierRoleStack, cred identifierCredentialKind, method, path, body string) httpAnswer {
	t.Helper()
	h := stack.credentialHeaders(t, cred, method, path)
	h.Set("User-Agent", "actrow-seed-"+stack.Role)
	return doHTTPRequest(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
}

func actRowRegisterListenerSession(t *testing.T, stack *identifierRoleStack, sessionID, title string, topics []string) {
	t.Helper()
	if topics == nil {
		topics = []string{}
	}
	body := actRowMustJSON(t, map[string]any{
		"session_id":      sessionID,
		"topics":          topics,
		"dir":             "/work/actrow",
		"title":           title,
		"capabilities":    []string{"aside", "btw", "steer"},
		"self_subscribed": true,
		"delivery":        map[string]any{"consumer": true, "epoch": "e1"},
	})
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), "", h, body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s register listener session %s: status=%d body=%s", stack.Role, sessionID, ans.status, string(ans.body))
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		list := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Listener.url("/v1/sessions"), "", http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
		if list.status == http.StatusOK {
			if sessions, err := parseNativeListenerSessions(list.body); err == nil {
				for _, sess := range sessions {
					if sess.SessionID == sessionID {
						return
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s listener never listed session %s within 15s", stack.Role, sessionID)
}

func actRowEnsureBroadcastSession(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.broadcastRegistered {
		actRowRegisterListenerSession(t, stack, actRowBroadcastTarget, "actrow-broadcast", nil)
		st.broadcastRegistered = true
	}
	return actRowBroadcastTarget
}

func actRowEnsureInterruptResponder(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.interruptSubscribed {
		subject := contracts.AgentStreamControlSubject(actRowInterruptTarget)
		_, err := stack.Probes.NATSConn.Subscribe(subject, func(msg *natsgo.Msg) {
			stack.Probes.recordAgentStreamFrame(msg)
			if msg.Reply == "" {
				return
			}
			_ = stack.Probes.NATSConn.Publish(msg.Reply, []byte(`{"v":1,"outcome":"stopped","withdrawn":[]}`))
		})
		if err != nil {
			t.Fatalf("%s subscribe interrupt responder %s: %v", stack.Role, subject, err)
		}
		if err := stack.Probes.NATSConn.Flush(); err != nil {
			t.Fatalf("%s flush interrupt responder: %v", stack.Role, err)
		}
		st.interruptSubscribed = true
	}
	return actRowInterruptTarget
}

// identifierAgentRelay watches one session's conversation on a hook stack's in-memory agent relay
// (agentstream.Memory) through the agent view of a live socket a signed-in page holds
// (api.relayAgentConversation). The publish hook hands a frame only to the views attached when it
// runs and keeps none, so a frame no view took is an effect nothing else can read. It keeps each
// agent frame the view sends after its first answer, in order, as the agent-relay call log.
type identifierAgentRelay struct {
	session string
	dial    func(ctx context.Context) (*gws.Conn, error)
	// arrived holds at most one signal: its reader reads the frames and the end under mu.
	arrived chan struct{}

	mu       sync.Mutex
	conn     *gws.Conn
	openedAt time.Time
	views    int64
	ended    error
	frames   []map[string]any
}

// identifierLiveAgentFrame is a live socket's frame as a relay viewer reads it: an agent frame
// (api.LiveAgentFrame), the end of its view (api.LiveEnded) or a refusal (api.LiveError).
type identifierLiveAgentFrame struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub"`
	Event  string          `json:"event"`
	Data   json.RawMessage `json:"data"`
	Code   string          `json:"code"`
	Reason string          `json:"reason"`
}

const identifierAgentRelaySub = "idref-agent-relay"

const (
	// identifierAgentRelayAnswerWait outlasts the wait for a session's replay (api
	// agentStreamReplayTimeout, 2 s) that comes before a view's first answer.
	identifierAgentRelayAnswerWait = 15 * time.Second
	// identifierAgentRelaySettleBound bounds a settle of a viewer's frames as settleListenerWakes's
	// bound bounds its own.
	identifierAgentRelaySettleBound = 10 * time.Second
	// identifierAgentRelayRenewAge is how old a viewer's socket may grow before the settle that opens
	// a window opens it again: Dispatch closes a live socket at an age it draws from
	// contracts.LiveSocketMinAge up (api randomLiveSocketAge), and what is left of that age outlasts
	// any window.
	identifierAgentRelayRenewAge = contracts.LiveSocketMinAge - 10*time.Minute
	// identifierAgentRelayRenewGrace is how long past a lapse of the viewer's sign-in confirmation a
	// settle waits for the viewer to open again.
	identifierAgentRelayRenewGrace = 15 * time.Second
	// identifierSignInConfirmationAge is how long a person's sign-in confirmation stands
	// (identity.MembershipMaxAge, an hour at W, B and H). The first request after it lapses
	// refreshes it and writes the person's people row, and a live socket's heartbeat resolves its
	// cookie again (api.whileCallerResolves), so a viewer's heartbeat inside a window would write
	// that row there.
	identifierSignInConfirmationAge = time.Hour
)

// watchAgentRelay opens a viewer of session's conversation on s, a hook stack, before any case
// opens a window on s.
func (s *identifierRoleStack) watchAgentRelay(t *testing.T, session string) *identifierAgentRelay {
	t.Helper()
	cookie := s.Creds.PersonCookie
	target := "ws" + strings.TrimPrefix(s.Process.url("/ws/live"), "http") + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	relay := &identifierAgentRelay{session: session, arrived: make(chan struct{}, 1), dial: func(ctx context.Context) (*gws.Conn, error) {
		conn, response, err := gws.DefaultDialer.DialContext(ctx, target, http.Header{
			"Cookie": {cookie.Name + "=" + cookie.Value}, "Origin": {idRefCanonicalOrigin}, "Host": {idRefCanonicalHost},
		})
		if err != nil && response != nil {
			err = fmt.Errorf("%w (%s)", err, response.Status)
		}
		return conn, err
	}}
	ctx, cancel := context.WithTimeout(context.Background(), identifierAgentRelayAnswerWait)
	defer cancel()
	if err := relay.open(ctx); err != nil {
		t.Fatalf("%s watch the agent relay of session %s: %v", s.Role, session, err)
	}
	t.Cleanup(relay.close)
	return relay
}

// open subscribes a new live socket to r's session's agent view in place of the socket r held.
func (r *identifierAgentRelay) open(ctx context.Context) error {
	r.mu.Lock()
	old := r.conn
	r.conn, r.ended = nil, errors.New("the viewer is opening again")
	r.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	conn, err := r.dial(ctx)
	if err != nil {
		return fmt.Errorf("open a live socket: %w", err)
	}
	if err := r.subscribe(ctx, conn); err != nil {
		_ = conn.Close()
		return err
	}
	r.mu.Lock()
	r.conn, r.openedAt, r.ended = conn, time.Now(), nil
	r.views++
	r.mu.Unlock()
	go r.read(conn)
	return nil
}

// subscribe subscribes conn to r's session's agent view and reads up to the view's first answer,
// its responder verdict, which the view sends once its subscription to the relay is in place.
func (r *identifierAgentRelay) subscribe(ctx context.Context, conn *gws.Conn) error {
	if err := conn.WriteJSON(map[string]any{
		"type": "subscribe", "sub": identifierAgentRelaySub, "view": map[string]string{"kind": "agent", "session_id": r.session},
	}); err != nil {
		return fmt.Errorf("subscribe the agent view: %w", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(identifierAgentRelayAnswerWait)
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		return err
	}
	for {
		var frame identifierLiveAgentFrame
		if err := conn.ReadJSON(&frame); err != nil {
			return fmt.Errorf("read the agent view's first answer: %w", err)
		}
		switch {
		case frame.Sub != identifierAgentRelaySub:
		case frame.Type == "agent" && frame.Event == "responder":
			return conn.SetReadDeadline(time.Time{})
		default:
			return fmt.Errorf("the agent view answered its subscribe with a %s frame (code=%q reason=%q)", frame.Type, frame.Code, frame.Reason)
		}
	}
}

// read takes each frame Dispatch sends conn's agent view until conn ends or a later open takes its
// place.
func (r *identifierAgentRelay) read(conn *gws.Conn) {
	for {
		var frame identifierLiveAgentFrame
		err := conn.ReadJSON(&frame)
		if err == nil && frame.Sub != identifierAgentRelaySub {
			continue
		}
		if !r.take(conn, frame, err) {
			_ = conn.Close()
			return
		}
	}
}

// take keeps frame, an agent frame of conn's view, or ends the viewer on err or on any other frame
// of the view. It answers whether conn is still the viewer's socket and open.
func (r *identifierAgentRelay) take(conn *gws.Conn, frame identifierLiveAgentFrame, err error) bool {
	r.mu.Lock()
	if r.conn != conn {
		r.mu.Unlock()
		return false
	}
	switch {
	case err != nil:
		r.ended = err
	case frame.Type == "agent":
		r.frames = append(r.frames, map[string]any{"session": r.session, "event": frame.Event, "data": identifierEffectPayload(frame.Data)})
	default:
		r.ended = fmt.Errorf("the view sent a %s frame (code=%q reason=%q)", frame.Type, frame.Code, frame.Reason)
	}
	open := r.ended == nil
	r.mu.Unlock()
	select {
	case r.arrived <- struct{}{}:
	default:
	}
	return open
}

// settle waits until no frame has reached the viewer for identifierWakeSettle. The publish hook
// queues a frame on each view before it answers (agentstream.Memory.Publish, api.runTestHook), and
// each view writes its queue to its socket on a goroutine of its own, so a frame a request
// published can still be on its way when the request's answer comes. A viewer that ended fails
// the settle: a frame published after its end reached no view.
func (r *identifierAgentRelay) settle(ctx context.Context) error {
	r.mu.Lock()
	kept := len(r.frames)
	r.mu.Unlock()
	quiet := time.NewTimer(identifierWakeSettle)
	defer quiet.Stop()
	bound := time.NewTimer(identifierAgentRelaySettleBound)
	defer bound.Stop()
	for still := false; ; {
		r.mu.Lock()
		next, ended := len(r.frames), r.ended
		r.mu.Unlock()
		switch {
		case ended != nil:
			return fmt.Errorf("the agent relay viewer of session %s ended: %w", r.session, ended)
		case next != kept:
			kept, still = next, false
			quiet.Reset(identifierWakeSettle)
		case still:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("settle the agent relay viewer of session %s: %w", r.session, ctx.Err())
		case <-bound.C:
			return fmt.Errorf("agent relay frames for session %s still arriving after %s (%d kept)", r.session, identifierAgentRelaySettleBound, kept)
		case <-quiet.C:
			still = true
		case <-r.arrived:
		}
	}
}

// probe settles r and writes its counts into probes: the frames it kept, and how many times it
// subscribed, so that a window across which it subscribed again, after an end that could have lost
// a frame, reads as changed.
func (r *identifierAgentRelay) probe(ctx context.Context, probes map[string]int64) error {
	if err := r.settle(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	probes["agent_relay_frames"] = int64(len(r.frames))
	probes["agent_relay_views"] = r.views
	return nil
}

func (r *identifierAgentRelay) calls() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any{}, r.frames...)
}

func (r *identifierAgentRelay) close() {
	r.mu.Lock()
	conn := r.conn
	r.conn, r.ended = nil, errors.New("the viewer was closed")
	r.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// identifierAgentRelayRenewal is what the settle before a window does with a relay viewer whose
// sign-in confirmation lapses in lapse and whose socket is socketAge old: it waits out a lapse
// within lead, since the viewer's heartbeat would refresh the confirmation inside the window;
// otherwise it opens the viewer again where its socket ended, could reach
// identifierAgentRelayRenewAge within lead, or its confirmation has lapsed, which the new socket's
// upgrade then refreshes outside any window.
func identifierAgentRelayRenewal(lapse, socketAge, lead time.Duration, ended bool) (wait time.Duration, reopen bool) {
	if lapse > 0 && lapse <= lead {
		return lapse, false
	}
	return 0, ended || lapse <= 0 || socketAge+lead >= identifierAgentRelayRenewAge
}

// renewAgentRelay readies s's relay viewer, where s has one, for a window that a settle with lead
// opens (identifierAgentRelayRenewal), and answers how long the settle waits.
func (s *identifierRoleStack) renewAgentRelay(ctx context.Context, lead time.Duration) (time.Duration, error) {
	if s.Probes == nil || s.Probes.AgentRelay == nil {
		return 0, nil
	}
	relay := s.Probes.AgentRelay
	lapse, err := s.signInConfirmationLapse(ctx)
	if err != nil {
		return 0, err
	}
	relay.mu.Lock()
	socketAge, ended := time.Since(relay.openedAt), relay.ended != nil
	relay.mu.Unlock()
	wait, reopen := identifierAgentRelayRenewal(lapse, socketAge, lead, ended)
	if !reopen {
		return wait, nil
	}
	if err := relay.open(ctx); err != nil {
		return 0, fmt.Errorf("open the viewer of session %s again: %w", relay.session, err)
	}
	if lapse > 0 {
		return 0, nil
	}
	if lapse, err = s.signInConfirmationLapse(ctx); err != nil {
		return 0, err
	}
	if lapse <= lead {
		return 0, fmt.Errorf("the viewer's new socket left its sign-in confirmation lapsing in %s", lapse)
	}
	return 0, nil
}

// signInConfirmationLapse is how long until the sign-in confirmation of the person a relay viewer
// signs in as lapses, on the database's clock, as identity.Membership reads its age.
func (s *identifierRoleStack) signInConfirmationLapse(ctx context.Context) (time.Duration, error) {
	var ageMillis *int64
	if err := s.Pool.QueryRow(ctx, `SELECT (extract(epoch FROM now() - confirmed_at) * 1000)::bigint FROM people WHERE email = $1`, idRefPersonEmail).Scan(&ageMillis); err != nil {
		return 0, fmt.Errorf("read the sign-in confirmation of the viewer's person: %w", err)
	}
	if ageMillis == nil {
		return 0, errors.New("the viewer's person holds no sign-in confirmation")
	}
	return identifierSignInConfirmationAge - time.Duration(*ageMillis)*time.Millisecond, nil
}

// TestIdentifierAgentFramesReachTheirCallLogs holds the agent-stream and agent-relay probes to the
// frames they take, with no stack: each frame reaches its call log, where a frame that differs
// between two sides differs; a relay frame taken between the two snapshots of a refusal changes
// their counter; a viewer that ended fails its settle; and the settle before a window waits out a
// sign-in confirmation that would lapse inside it and opens again a viewer that could end inside it.
func TestIdentifierAgentFramesReachTheirCallLogs(t *testing.T) {
	t.Parallel()
	const session, otherSession = "0195d1a0-3242-7000-8000-00000000a2f7", "0195d1a0-3242-7000-8000-00000000a2f8"
	const frame = `{"v":1,"type":"actrow"}`
	compare := func(w, b *identifierRequestEffectDelta) identifierComparisonResult {
		answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte(`{"ok":true}`), RequestEffects: d}
		}
		return compareIdentifierAnswersUnrecorded(answer(w), answer(b), identifierComparisonConfig{Mode: compareWToB})
	}
	t.Run("stop-frames", func(t *testing.T) {
		t.Parallel()
		delta := func(turn string) *identifierRequestEffectDelta {
			probes := &identifierExternalProbes{AgentStreamStops: new(atomic.Int64)}
			snapshot := func() identifierEffectSnapshot {
				return identifierEffectSnapshot{Probes: map[string]int64{"agent_stream_stops": probes.AgentStreamStops.Load()}, Calls: captureIdentifierProbeCalls(probes)}
			}
			before := snapshot()
			probes.recordAgentStreamFrame(&natsgo.Msg{
				Subject: contracts.AgentStreamControlSubject(session), Data: []byte(`{"v":1,"type":"interrupt","turnId":"` + turn + `"}`),
			})
			d, err := identifierRequestEffectsDelta(before, snapshot())
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		w := delta("turn-a")
		if len(w.Calls["agent-stream"]) != 1 || w.Probes["agent_stream_stops"] != 1 {
			t.Fatalf("a frame a responder took must reach the agent-stream call log and the stop counter: calls=%v probes=%v", w.Calls, w.Probes)
		}
		if res := compare(w, delta("turn-a")); !res.Equal {
			t.Fatalf("one frame alike on both sides must compare equal: %v", res.Differences)
		}
		if res := compare(w, delta("turn-b")); res.Equal {
			t.Fatal("a stop frame whose turn differs between the sides must differ")
		}
	})
	t.Run("relay-frames", func(t *testing.T) {
		t.Parallel()
		capture := func(viewed, published string) (before, after identifierEffectSnapshot) {
			relay := &identifierAgentRelay{session: viewed, arrived: make(chan struct{}, 1)}
			probes := &identifierExternalProbes{AgentRelay: relay}
			snapshot := func() identifierEffectSnapshot {
				snap := identifierEffectSnapshot{Probes: map[string]int64{}}
				if err := relay.probe(context.Background(), snap.Probes); err != nil {
					t.Fatal(err)
				}
				snap.Calls = captureIdentifierProbeCalls(probes)
				return snap
			}
			before = snapshot()
			if published != "" {
				relay.take(nil, identifierLiveAgentFrame{Type: "agent", Sub: identifierAgentRelaySub, Event: "frame", Data: json.RawMessage(published)}, nil)
			}
			return before, snapshot()
		}
		before, after := capture(session, frame)
		if diffs := identifierSnapshotProbeDiffs(before, after, nil); !slices.ContainsFunc(diffs, func(d string) bool {
			return strings.HasPrefix(d, "probe agent_relay_frames changed")
		}) {
			t.Fatalf("a relay frame a refused request published must fail its no-effect check: %v", diffs)
		}
		delta := func(viewed, published string) *identifierRequestEffectDelta {
			d, err := identifierRequestEffectsDelta(capture(viewed, published))
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		w := delta(session, frame)
		if len(w.Calls["agent-relay"]) != 1 {
			t.Fatalf("a frame the viewer kept must reach the agent-relay call log: %v", w.Calls)
		}
		if res := compare(w, delta(session, frame)); !res.Equal {
			t.Fatalf("one relay frame alike on both sides must compare equal: %v", res.Differences)
		}
		for name, b := range map[string]*identifierRequestEffectDelta{
			"frame":         delta(session, `{"v":1,"type":"changed"}`),
			"other-session": delta(otherSession, frame),
			"no-frame":      delta(session, ""),
		} {
			if res := compare(w, b); res.Equal {
				t.Errorf("%s: a relay frame that differs between the sides must differ", name)
			}
		}
	})
	t.Run("an-ended-viewer-fails-its-settle", func(t *testing.T) {
		t.Parallel()
		relay := &identifierAgentRelay{session: session, arrived: make(chan struct{}, 1)}
		if relay.take(nil, identifierLiveAgentFrame{}, io.ErrUnexpectedEOF) {
			t.Fatal("a read that failed must end the viewer")
		}
		if err := relay.settle(context.Background()); err == nil || !strings.Contains(err.Error(), session) {
			t.Fatalf("a viewer whose socket ended must fail its settle, naming its session: %v", err)
		}
	})
	t.Run("renewal-before-a-window", func(t *testing.T) {
		t.Parallel()
		const lead = 30 * time.Second
		for _, tc := range []struct {
			name             string
			lapse, socketAge time.Duration
			ended            bool
			wait             time.Duration
			reopen           bool
		}{
			{"fresh", 50 * time.Minute, time.Minute, false, 0, false},
			{"confirmation-lapses-within-lead", 20 * time.Second, time.Minute, false, 20 * time.Second, false},
			{"confirmation-lapsed", -time.Second, time.Minute, false, 0, true},
			{"socket-could-reach-its-age", 50 * time.Minute, identifierAgentRelayRenewAge - lead, false, 0, true},
			{"socket-ended", 50 * time.Minute, time.Minute, true, 0, true},
		} {
			if wait, reopen := identifierAgentRelayRenewal(tc.lapse, tc.socketAge, lead, tc.ended); wait != tc.wait || reopen != tc.reopen {
				t.Errorf("%s: wait=%s reopen=%t, want wait=%s reopen=%t", tc.name, wait, reopen, tc.wait, tc.reopen)
			}
		}
	})
}

type actRowSeededIssue struct {
	Key          string
	PrimaryDocID string
}

func actRowSeedIssue(t *testing.T, env *identifierCaseEnv, title string) actRowSeededIssue {
	t.Helper()
	env.Stack.ensureSeedProject(t, env.Project)
	body := actRowMustJSON(t, map[string]any{
		"project": env.Project,
		"title":   fmt.Sprintf("%s %d", title, env.Seq),
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed issue: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
	var out struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("%s decode seeded issue: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) {
		r.ProjectKey = env.Project
		r.IssueKey = out.Key
		r.PrimaryDocID = out.PrimaryArtifactID
	})
	actRowNoteIssueKey(env.Stack, out.Key)
	return actRowSeededIssue{Key: out.Key, PrimaryDocID: out.PrimaryArtifactID}
}

func actRowSeedIssueDoc(t *testing.T, env *identifierCaseEnv, issueKey, name, content string) (id, slug string) {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed issue doc %s: status=%d body=%s", env.Stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode seeded issue doc: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = out.Artifact.ID })
	return out.Artifact.ID, out.Artifact.Slug
}

func actRowSeedEmptyIssueDoc(t *testing.T, env *identifierCaseEnv, issueKey, name string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{"name": name})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed empty issue doc %s: status=%d body=%s", env.Stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode seeded empty issue doc: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = out.Artifact.ID })
	return out.Artifact.ID
}

func actRowSeedProjectDoc(t *testing.T, env *identifierCaseEnv, name, content string) (id, slug string) {
	t.Helper()
	env.Stack.ensureSeedProject(t, env.Project)
	body := actRowMustJSON(t, map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/projects/"+env.Project+"/artifacts", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed project doc %s: status=%d body=%s", env.Stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode seeded project doc: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = out.Artifact.ID })
	return out.Artifact.ID, out.Artifact.Slug
}

func actRowSeedAsk(t *testing.T, env *identifierCaseEnv, issueKey, question string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"question": question,
		"options": []map[string]string{
			{"label": "Yes", "description": "Proceed"},
			{"label": "No", "description": "Hold"},
		},
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed ask on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded ask: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.AskID = out.ID })
	actRowNoteAsk(env.Stack, issueKey, question, out.ID, actRowGetCase(env.Seq, env.Stack).PrimaryDocID)
	return out.ID
}

func actRowSeedPersonComment(t *testing.T, env *identifierCaseEnv, issueKey, text string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body": text,
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed person comment on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded comment: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.CommentID = out.ID })
	actRowNoteComment(env.Stack, issueKey, text, out.ID)
	return out.ID
}

func actRowSeedSuggestionComment(t *testing.T, env *identifierCaseEnv, issueKey, docSlug string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body":       "Replace quick with brisk.",
		"anchor":     map[string]any{"artifact": docSlug, "quote": "quick"},
		"suggestion": map[string]string{"replace_with": "brisk"},
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed suggestion comment on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded suggestion comment: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.CommentID = out.ID })
	actRowNoteComment(env.Stack, issueKey, "Replace quick with brisk.", out.ID)
	return out.ID
}

func actRowSeedPersonMessage(t *testing.T, env *identifierCaseEnv, issueKey, text string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body": text,
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed person message on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded message: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.MessageID = out.ID })
	return out.ID
}

func actRowSeedAgentToken(t *testing.T, env *identifierCaseEnv, label string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"name":   fmt.Sprintf("actrow-target-%s-%d", label, env.Seq),
		"scopes": []string{"person"},
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/me/agent-tokens", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed target agent token: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
	var out struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" || out.Token == "" {
		t.Fatalf("%s decode seeded agent token: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.AgentTokenID, r.AgentTokenSecret = out.ID, out.Token })
	actRowNoteTokenName(env.Stack, fmt.Sprintf("actrow-target-%s-%d", label, env.Seq))
	return out.ID
}

func actRowSeedDecision(t *testing.T, env *identifierCaseEnv, issueKey, blockID string) (docID, textSHA string) {
	t.Helper()
	content := fmt.Sprintf(":::decision{#%s}\nKeep this decision for testing.\n:::\n", blockID)
	docID, _ = actRowSeedIssueDoc(t, env, issueKey, fmt.Sprintf("decisions-%d.md", env.Seq), content)
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodGet, "/api/v1/issues/"+issueKey+"/decisions", "")
	if ans.status != http.StatusOK {
		t.Fatalf("%s read issue decisions for %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		Decisions []struct {
			BlockID    string `json:"block_id"`
			TextSHA256 string `json:"text_sha256"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil {
		t.Fatalf("%s decode decisions for %s: %v", env.Stack.Role, issueKey, err)
	}
	for _, d := range out.Decisions {
		if d.BlockID == blockID {
			return docID, d.TextSHA256
		}
	}
	t.Fatalf("%s decision block %s not found in %s", env.Stack.Role, blockID, string(ans.body))
	return "", ""
}

func actRowSeedSpecSource(t *testing.T, env *identifierCaseEnv) {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"branch": idRefGitHubBranch,
		"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	path := fmt.Sprintf("/api/v1/projects/%s/spec-sources/%s/%s", env.Project, idRefGitHubOwner, idRefGitHubRepo)
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, path, body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s seed spec source: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
}

func actRowSeedNodeForIssue(t *testing.T, env *identifierCaseEnv, issueKey string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"kind": "trade-off",
		"on":   "dispatch://" + issueKey + "/spec",
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/lenses", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create node-state lens: status=%d", env.Stack.Role, ans.status)
	}
	var out struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" || out.Address == "" {
		t.Fatalf("%s decode node-state lens: err=%v", env.Stack.Role, err)
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) {
		r.NodeID = out.ID
		r.NodeAddress = out.Address
	})
	return url.PathEscape(out.Address)
}

func actRowSeedProposedNode(t *testing.T, env *identifierCaseEnv, issueKey string) string {
	t.Helper()
	nodeID := actRowSeedNodeForIssue(t, env, issueKey)
	body := actRowMustJSON(t, map[string]any{"state": "proposed"})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/nodes/"+nodeID+"/state", body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s move node %s to proposed: status=%d body=%s", env.Stack.Role, nodeID, ans.status, string(ans.body))
	}
	return nodeID
}

type actRowEntryDef struct {
	ID           string
	Method       string
	Pattern      string
	Field        string
	Branch       string
	Forms        []string
	NeedsApprove bool
}

type actRowRouteBuilder func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string, credKind actRowCredKind, sessionVal string, sideTokens []identifierSideTokenPair) identifierBuiltRequest

var (
	actRowFormsPerson     = []string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"}
	actRowFormsBrokerOwn  = []string{"leading", "trailing", "only", "interior", "ordinary", "lf", "crlf"}
	actRowFormsBrokerOth  = []string{"leading", "interior", "trailing", "ordinary", "lf", "crlf"}
	actRowFormsRewordQ    = []string{"leading", "trailing", "only", "interior", "ordinary", "lf", "crlf"}
	actRowFormsRewordActP = []string{"only", "interior", "leading", "trailing", "ordinary", "lf", "crlf"}
	actRowFormsRewordActB = []string{"leading", "trailing", "interior", "only", "ordinary", "lf", "crlf"}
	actRowFormsRead       = []string{"ordinary", "lf", "crlf"}
)

func actRowExpectWarning(entry identifierInventoryEntry, form string) (bool, string) {
	if form == "ordinary" || form == "lf" || form == "crlf" {
		return false, ""
	}
	if _, answered := entry.AnsweredBy[form]; answered {
		return true, "actor.id"
	}
	if entry.Field == "?session" {
		return true, "session"
	}
	return true, "actor.id"
}

func actRowAssertAccessLogNote(t testing.TB, stack *identifierRoleStack, userAgent string, status int, credKind actRowCredKind, ownSess, sentSession string) {
	t.Helper()
	if status < 200 || status >= 300 || userAgent == "" {
		return
	}
	parsed, err := parseDispatchLogOutput([]byte(stack.Process.Output.String()))
	if err != nil {
		t.Errorf("%s parse logs for accesslog-note: %v", stack.Role, err)
		return
	}
	wantKind := "token"
	wantCaller := idRefPersonEmail
	trimmed := strings.TrimSpace(sentSession)
	if credKind != actRowCredPersonal {
		wantKind = "session"
		wantCaller = ownSess
	} else if trimmed != "" {
		wantKind = "session"
		wantCaller = trimmed
	}
	for i := len(parsed.Access) - 1; i >= 0; i-- {
		line := parsed.Access[i]
		if line.UserAgent != userAgent {
			continue
		}
		if line.CallerKind != wantKind || line.Caller != wantCaller {
			t.Errorf("%s accesslog-note for %s: got caller_kind=%q caller=%q, want caller_kind=%q caller=%q",
				stack.Role, userAgent, line.CallerKind, line.Caller, wantKind, wantCaller)
		}
		return
	}
	t.Errorf("%s accesslog-note: no access log line found for user_agent=%q", stack.Role, userAgent)
}

func actRowRegisterDefs(defs []actRowEntryDef, routeFn actRowRouteBuilder) {
	for _, d := range defs {
		def := d
		registerIdentifierEntryBuilder(
			def.ID,
			identifierEntryKey{
				Method:  def.Method,
				Pattern: def.Pattern,
				Field:   def.Field,
				Branch:  def.Branch,
			},
			def.Forms,
			func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
				t.Helper()
				caseEnv := *env
				if entry.Method != http.MethodGet && entry.Method != http.MethodHead {
					caseEnv.Project = fmt.Sprintf("A%d", env.Seq)
				}
				credKind := actRowCredKindFromBranch(entry.Branch)
				ownSess := actRowBrokerSessionFor(def.NeedsApprove)
				val, sideToks := actRowSessionValue(form, credKind, ownSess)
				req := routeFn(t, &caseEnv, entry, form, credKind, val, sideToks)
				if req.Method == "" {
					req.Method = entry.Method
				}
				if len(req.ExtraTables) == 0 {
					req.ExtraTables = actRowExtraTables(entry.Effects)
				}
				if len(req.SideTokens) == 0 && len(sideToks) > 0 {
					req.SideTokens = sideToks
				}
				if req.ExpectedWarningRoute == "" {
					req.ExpectedWarningRoute = entry.Method + " " + entry.Pattern
				}
				if req.ExpectedWarningField == "" {
					expectW, warnField := actRowExpectWarning(entry, form)
					req.ExpectWarning = expectW
					req.ExpectedWarningField = warnField
				}
				if entry.Keyed && req.IdempotencyKey == "" {
					req.IdempotencyKey = fmt.Sprintf("actrow-%s-%s-%d", entry.ID, form, env.Seq)
				}
				actRowApplyCredential(t, env.Stack, &req, credKind, def.NeedsApprove)
				hasAccessLogNote := slices.Contains(entry.Effects, "accesslog-note")
				if hasAccessLogNote && req.UserAgent == "" {
					req.UserAgent = fmt.Sprintf("actrow-%s-%s-%s-%d", env.Stack.Role, entry.ID, form, env.Seq)
				}
				if hasAccessLogNote && req.AfterWarningWrite == nil {
					ua := req.UserAgent
					req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
						actRowAssertAccessLogNote(t, stack, ua, ans.status, credKind, ownSess, val)
					}
				}
				if req.ExchangeHook.Read == nil {
					req.ExchangeHook = actRowAgentPinHook(entry, env.Seq)
				}
				if req.AfterComparison == nil {
					bindFn := actRowBindRouteComparison(entry, env.Seq)
					req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
						bindFn(t, built, leftStack, rightStack, leftAns, rightAns, binder)
						if hasAccessLogNote {
							actRowAssertAccessLogNote(t, rightStack, built.UserAgent, rightAns.status, credKind, ownSess, val)
						}
					}
				}
				return req
			},
		)
	}
}
