//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	registerIdentifierStackEnv(func(t *testing.T, role string, env map[string]string) {
		t.Helper()
		stand := modeltest.New(t,
			modeltest.Rule{
				Contains: actRowRewritePrompt,
				// A rewrite case's own call takes the held rule the case scripts (actRowHoldRewrite).
				Match: func(r modeltest.Request) bool { return !strings.Contains(r.Text, actRowRewriteHoldMark) },
				Reply: modeltest.Reply{Text: actRowRewriteReply},
			},
			modeltest.Rule{
				Contains: "You define words for a reader.",
				Reply:    modeltest.Reply{Text: `{"definitions":[{"words":"transaction","meaning":"A unit of work that commits all writes together.","links":[]}]}`},
			},
		)
		actRowRewriteModelsMu.Lock()
		actRowRewriteModels[role] = stand
		actRowRewriteModelsMu.Unlock()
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
	GoingRunID      string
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
		stack.noteTokenExpiry(t, "actrow-approve", out.Token)
	}
	// Touch last_used_at before the refusal effect snapshot so authentication within the
	// one-minute update window does not mutate agent_tokens during a refused request.
	if time.Since(st.personalApproveWarmedAt) > 30*time.Second {
		h := http.Header{
			"Authorization": {"Bearer " + st.personalApproveToken},
			"User-Agent":    {stack.nextUserAgent("actrow-warm-approve-" + stack.Role)},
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
	identifierBrokerSays(stack.Rig.broker, actRowApproveBrokerToken, ciphertoken.Introspection{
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

// actRowOwnSessionLoneCRReason is why a broker-own-session row's leading and trailing forms carry
// no side token (identifierBuiltRequest.UnprotectedLoneCR).
const actRowOwnSessionLoneCRReason = "the value is the caller's own session id with a lone CR beside it, which every build logs as the request's caller, " +
	"so no side token of it can be protected; identifier_refusals_act_e2e_test.go:256 (actRowOwnSessionLoneCR) checks that the value with its CR removed is the session the request's broker credential proves"

// actRowOwnSessionLoneCR is actRowOwnSessionLoneCRReason for value, a broker-own-session form's,
// once it holds that value with its lone CR removed is the session the broker answers for the
// request's credential: the rig's broker token's (identifierSharedRig.brokerAnswer), or the
// approve-only token's (actRowEnsureApproveBrokerToken).
func actRowOwnSessionLoneCR(t testing.TB, stack *identifierRoleStack, needsApprove bool, value string) string {
	t.Helper()
	proved := stack.Rig.brokerAnswer.Session
	if needsApprove {
		proved = actRowApproveBrokerSession
	}
	if strings.ReplaceAll(value, "\r", "") != proved {
		t.Fatalf("a broker-own-session lone-CR form spells no session its broker credential proves (value sha256=%s)", sha256HexString(value))
	}
	return actRowOwnSessionLoneCRReason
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

// actRowSettingsWrite reports whether entry's route is a write of B's settings scope
// (identifierSettingsWrites); every act-family entry of PATCH /api/v2/projects/{key} writes
// default_assignee or proven_sessions, the two fields of it B puts behind that scope.
func actRowSettingsWrite(entry identifierInventoryEntry) bool {
	route := entry.Method + " " + entry.Pattern
	return identifierSettingsWrites[route] || route == "PATCH /api/v2/projects/{key}"
}

// actRowApplySettingsCredential is actRowApplyCredential for a write of B's settings scope. The
// personal branch presents idref-settings, the one personal token that holds settings on B and H.
// A broker branch's project names the broker token's session as its controller, seeded before the
// window on every stack, so that B's controller rule admits the token as main at 298a7f84 admitted
// it by its person scope (OAuthAlternative: controllerRule, route_api_v1_projects_{key}_default-assignee+put.go:23,
// route_api_v1_projects_{key}_proven-sessions+delete.go:21 and
// route_api_v1_projects_{key}_spec-sources_{owner}_{repo}+delete.go:16, Alternative: controllerRule,
// route_api_v2_projects_{key}+patch.go:55,57 at B d00d0711; the rule's read,
// api/project_controller.go:73,84-98 there). W gates these writes by the person scope alone, which
// the broker token holds, so the seeded row changes no answer of W's.
func actRowApplySettingsCredential(t *testing.T, stack *identifierRoleStack, req *identifierBuiltRequest, kind actRowCredKind) {
	t.Helper()
	actRowEnsureBrokerRelays(t, stack)
	if req.Headers == nil {
		req.Headers = http.Header{}
	}
	if kind == actRowCredPersonal {
		req.Credential = credPersonalSettings
		return
	}
	req.Credential = credBrokerPerson
	parts := strings.Split(strings.Trim(req.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "projects" {
		t.Fatalf("%s %s names no project whose controller the broker branch needs", req.Method, req.Path)
	}
	if _, err := stack.Pool.Exec(context.Background(), `
		INSERT INTO project_controllers (project_key, session, written_at) VALUES ($1, $2, now())
		ON CONFLICT (project_key) DO UPDATE SET session = EXCLUDED.session, written_at = EXCLUDED.written_at`,
		parts[3], idRefBrokerSession); err != nil {
		t.Fatalf("%s seed the broker's session as the controller of %s: %v", stack.Role, parts[3], err)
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
	h.Set("User-Agent", stack.nextUserAgent("actrow-seed-"+stack.Role))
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
	testwait.Until(t, fmt.Sprintf("%s listener to list session %s", stack.Role, sessionID), func() (string, bool) {
		list := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Listener.url("/v1/sessions"), "", http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
		if list.status == http.StatusOK {
			if sessions, err := parseNativeListenerSessions(list.body); err == nil {
				for _, sess := range sessions {
					if sess.SessionID == sessionID {
						return "", true
					}
				}
			}
		}
		return fmt.Sprintf("status=%d", list.status), false
	})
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
// agent frame the view sends after its first answer, in order, as the agent-relay call log, and
// keeps the view open until its stack stops: where Dispatch closes the socket at its age, it opens
// the view again at once, as a page does.
//
// Nothing marks a frame's delivery. The publish answers, and writes its access line, once every
// process serving the database has handed the frame to each attached view's queue
// (api.runTestHookEverywhere, accesslog's deferred write), and each view writes its queue to its
// socket on a goroutine of its own (api.relayAgentConversation). So a snapshot settles the view
// for a quiet period, and records what it read as a mark that a later frame is held to
// (reportLate).
type identifierAgentRelay struct {
	session  string
	role     string
	database string
	dial     func(ctx context.Context) (*gws.Conn, error)
	// output is the log of the process the view is on, whose access lines name each publish it
	// answered.
	output func() string
	// owner fails the test that started the stack, which outlives every case on it.
	owner func(format string, args ...any)
	// arrived holds at most one signal: its reader reads the frames and the end under mu.
	arrived chan struct{}

	mu        sync.Mutex
	conn      *gws.Conn
	views     int64
	reopening bool
	closed    bool
	ended     error
	frames    []map[string]any
	// published counts the frame events among frames, the session's own frames: a publish hands
	// a view one at most.
	published int
	marks     []*identifierAgentRelayMark
	watched   map[identifierAgentRelayCase]bool

	// checkMu serializes reportLate, which alone reads and sets a mark's late.
	checkMu sync.Mutex

	// scanMu guards the scan of output for publishes: how far it has read, and where each
	// publish's access line ends.
	scanMu    sync.Mutex
	scanned   int
	publishes []int
}

// identifierAgentRelayMark is what one snapshot read of a relay viewer: the frame events that had
// reached it, how far each process serving its database had logged, and the case that took it.
type identifierAgentRelayMark struct {
	label  string
	frames int
	logged map[*identifierAgentRelay]int
	// owner is the case that took the snapshot while it runs, and nil once it has ended.
	owner identifierAgentRelayCase
	late  bool
}

// identifierAgentRelayCase is the test a snapshot runs in.
type identifierAgentRelayCase interface {
	Name() string
	Errorf(format string, args ...any)
	Cleanup(func())
}

type identifierAgentRelayCaseKey struct{}

// identifierAgentRelayCaseContext is ctx naming c as the case the snapshots it reaches run in.
func identifierAgentRelayCaseContext(ctx context.Context, c identifierAgentRelayCase) context.Context {
	return context.WithValue(ctx, identifierAgentRelayCaseKey{}, c)
}

// identifierAgentRelays is each relay viewer by its stack's database: a publish on any process
// serving a database reaches the views on all of them (api.runTestHookEverywhere).
var identifierAgentRelays = struct {
	mu   sync.Mutex
	byDB map[string][]*identifierAgentRelay
}{byDB: map[string][]*identifierAgentRelay{}}

// identifierPublishRoutes are the publish hook's routes as an access line names them, at W, B and
// H (api.testHookV2Pattern derives the second from the first).
var identifierPublishRoutes = map[string]bool{
	"/api/v1/agents/{session_id}/stream/_test/publish": true,
	"/api/v2/_test/agents/{session_id}/stream/publish": true,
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
	// identifierAgentRelayRefreshGrace is how long past a lapse of the viewer's sign-in
	// confirmation a settle waits for the viewer's heartbeat to refresh it: the live socket's
	// heartbeat (api defaultStreamHeartbeat, 15 s at W, B and H) and as long again.
	identifierAgentRelayRefreshGrace = 30 * time.Second
	// identifierSignInConfirmationAge is how long a person's sign-in confirmation stands
	// (identity.MembershipMaxAge, an hour at W, B and H). The first request after it lapses
	// refreshes it and writes the person's people row, and a live socket's heartbeat resolves its
	// cookie again (api.whileCallerResolves), so a viewer's heartbeat inside a window would write
	// that row there.
	identifierSignInConfirmationAge = time.Hour
)

// newIdentifierAgentRelay is a viewer of session's conversation on the process role names, which
// serves database and logs to output, not yet open.
func newIdentifierAgentRelay(session, role, database string, output func() string, owner func(format string, args ...any)) *identifierAgentRelay {
	r := &identifierAgentRelay{
		session: session, role: role, database: database, output: output, owner: owner,
		arrived: make(chan struct{}, 1), watched: map[identifierAgentRelayCase]bool{},
	}
	identifierAgentRelays.mu.Lock()
	defer identifierAgentRelays.mu.Unlock()
	identifierAgentRelays.byDB[database] = append(identifierAgentRelays.byDB[database], r)
	return r
}

// watchAgentRelay opens a viewer of session's conversation on s, a hook stack, before any case
// opens a window on s.
func (s *identifierRoleStack) watchAgentRelay(t *testing.T, session string) *identifierAgentRelay {
	t.Helper()
	cookie := s.Creds.PersonCookie
	target := "ws" + strings.TrimPrefix(s.Process.url("/ws/live"), "http") + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	relay := newIdentifierAgentRelay(session, s.Role, identifierDatabaseKey(s.DatabaseURL), s.Process.Output.String, t.Errorf)
	relay.dial = func(ctx context.Context) (*gws.Conn, error) {
		conn, response, err := gws.DefaultDialer.DialContext(ctx, target, http.Header{
			"Cookie": {cookie.Name + "=" + cookie.Value}, "Origin": {idRefCanonicalOrigin}, "Host": {idRefCanonicalHost},
		})
		if err != nil && response != nil {
			err = fmt.Errorf("%w (%s)", err, response.Status)
		}
		return conn, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), identifierAgentRelayAnswerWait)
	defer cancel()
	if err := relay.open(ctx); err != nil {
		t.Fatalf("%s watch the agent relay of session %s: %v", s.Role, session, err)
	}
	t.Cleanup(relay.close)
	return relay
}

// open subscribes a new live socket to r's session's agent view, and makes it r's socket.
func (r *identifierAgentRelay) open(ctx context.Context) error {
	conn, err := r.dial(ctx)
	if err == nil {
		if err = r.subscribe(ctx, conn); err != nil {
			_ = conn.Close()
		}
	}
	r.mu.Lock()
	r.reopening = false
	switch {
	case err != nil && r.ended != nil:
		err = fmt.Errorf("%w, and the view did not open again: %w", r.ended, err)
		r.ended = err
	case err != nil:
		r.ended = err
	case r.closed:
		_ = conn.Close()
		err = r.ended
	default:
		r.conn, r.ended = conn, nil
		r.views++
	}
	r.mu.Unlock()
	r.signal()
	if err != nil {
		return err
	}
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

// read takes each frame Dispatch sends conn's agent view until conn ends, and opens the view again
// where take found it closed at its age.
func (r *identifierAgentRelay) read(conn *gws.Conn) {
	for {
		var frame identifierLiveAgentFrame
		err := conn.ReadJSON(&frame)
		if err == nil && frame.Sub != identifierAgentRelaySub {
			continue
		}
		if r.take(conn, frame, err) {
			continue
		}
		_ = conn.Close()
		r.mu.Lock()
		again := r.reopening && r.conn == nil && !r.closed
		r.mu.Unlock()
		if again {
			ctx, cancel := context.WithTimeout(context.Background(), identifierAgentRelayAnswerWait)
			_ = r.open(ctx)
			cancel()
		}
		return
	}
}

// take keeps frame, an agent frame of conn's view, or ends the viewer on err or on any other frame
// of the view. Where Dispatch closed the socket at its age (contracts.LiveSocketMaxAgeClose, on
// which a page opens it again at once) the viewer is opening again instead, which a settle waits
// through. It answers whether conn is still the viewer's socket and open.
func (r *identifierAgentRelay) take(conn *gws.Conn, frame identifierLiveAgentFrame, err error) bool {
	r.mu.Lock()
	if r.conn != conn || r.closed {
		r.mu.Unlock()
		return false
	}
	switch {
	case gws.IsCloseError(err, contracts.LiveSocketMaxAgeClose):
		r.conn, r.ended, r.reopening = nil, err, true
	case err != nil:
		r.ended = err
	case frame.Type == "agent":
		r.frames = append(r.frames, map[string]any{"session": r.session, "event": frame.Event, "data": identifierEffectPayload(frame.Data)})
		if frame.Event == "frame" {
			r.published++
		}
	default:
		r.ended = fmt.Errorf("the view sent a %s frame (code=%q reason=%q)", frame.Type, frame.Code, frame.Reason)
	}
	open := r.ended == nil
	r.mu.Unlock()
	r.signal()
	return open
}

func (r *identifierAgentRelay) signal() {
	select {
	case r.arrived <- struct{}{}:
	default:
	}
}

// settle waits until no frame has reached the viewer for identifierWakeSettle, through any opening
// of the view again. Nothing Dispatch writes marks that a published frame has reached a view (see
// identifierAgentRelay), so the wait is a quiet period. A viewer that ended fails the settle: a
// frame published after its end reached no view.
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
		next, ended, reopening := len(r.frames), r.ended, r.reopening
		r.mu.Unlock()
		switch {
		case reopening:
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

// probe settles r, reports its earlier snapshots' late frames, and marks this snapshot: it writes
// r's counts into probes, the frames it kept and how many times it subscribed, so that a window
// across which it subscribed again reads as changed. The case ctx names checks its own snapshots
// again as it ends.
func (r *identifierAgentRelay) probe(ctx context.Context, probes map[string]int64) error {
	if err := r.settle(ctx); err != nil {
		return err
	}
	r.reportLate()
	c, _ := ctx.Value(identifierAgentRelayCaseKey{}).(identifierAgentRelayCase)
	name := "a snapshot no case named"
	if c != nil {
		name = c.Name()
	}
	m := &identifierAgentRelayMark{label: fmt.Sprintf("%s (snapshot at %s)", name, time.Now().UTC().Format(time.RFC3339Nano)), owner: c, logged: map[*identifierAgentRelay]int{}}
	// Each log's length is read before the frames: a publish logged in between then counts as
	// after the snapshot, which can only hide a late frame, never invent one.
	for _, p := range r.peers() {
		m.logged[p] = len(p.output())
	}
	r.mu.Lock()
	m.frames = r.published
	r.marks = append(r.marks, m)
	probes["agent_relay_frames"] = int64(len(r.frames))
	probes["agent_relay_views"] = r.views
	watch := c != nil && !r.watched[c]
	if watch {
		r.watched[c] = true
	}
	r.mu.Unlock()
	if watch {
		c.Cleanup(func() { r.endCase(c) })
	}
	return nil
}

func (r *identifierAgentRelay) peers() []*identifierAgentRelay {
	identifierAgentRelays.mu.Lock()
	defer identifierAgentRelays.mu.Unlock()
	return slices.Clone(identifierAgentRelays.byDB[r.database])
}

// scan reads the access lines r's process has logged since the last scan, and keeps where each
// publish it answered 200 ends.
func (r *identifierAgentRelay) scan() {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	out := r.output()
	end := strings.LastIndexByte(out, '\n') + 1
	for r.scanned < end {
		next := r.scanned + strings.IndexByte(out[r.scanned:end], '\n') + 1
		fields := parseSlogTextLine(out[r.scanned:next])
		if fields["msg"] == identifierAccessLogMessage && fields["status"] == "200" && identifierPublishRoutes[fields["route"]] {
			r.publishes = append(r.publishes, next)
		}
		r.scanned = next
	}
}

// publishedAfter counts the publishes of the last scan whose access line ends past offset of r's
// log.
func (r *identifierAgentRelay) publishedAfter(offset int) int {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	i, _ := slices.BinarySearch(r.publishes, offset+1)
	return len(r.publishes) - i
}

// reportLate fails, naming it, each case whose snapshot a frame published before it reached only
// afterwards. A publish hands a view one frame at most, so where more frames reached the view after
// a snapshot than the processes serving its database answered publishes since, one of them was
// published before the snapshot. A keyed replay of a publish logs the same answer and hands no view
// a frame, which can only hide a late frame. The case fails while it runs, and the stack's test
// fails naming it once it has ended.
func (r *identifierAgentRelay) reportLate() {
	r.checkMu.Lock()
	defer r.checkMu.Unlock()
	peers := r.peers()
	for _, p := range peers {
		p.scan()
	}
	r.mu.Lock()
	arrived, marks := r.published, slices.Clone(r.marks)
	r.mu.Unlock()
	for _, m := range marks {
		if m.late || arrived <= m.frames {
			continue
		}
		published := 0
		for _, p := range peers {
			published += p.publishedAfter(m.logged[p])
		}
		if arrived-m.frames <= published {
			continue
		}
		m.late = true
		r.mu.Lock()
		report := r.owner
		if m.owner != nil {
			report = m.owner.Errorf
		}
		r.mu.Unlock()
		report("%s: the agent relay viewer of session %s on %s received %d frame(s) after this snapshot read its frames, while the processes serving its database answered %d publish(es) since: a frame published before the snapshot arrived after its window was compared",
			m.label, r.session, r.role, arrived-m.frames, published)
	}
}

// endCase reports late frames, after a settle, while c still runs, and leaves later ones of c's
// snapshots to the stack's test.
func (r *identifierAgentRelay) endCase(c identifierAgentRelayCase) {
	_ = r.settle(context.Background())
	r.reportLate()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.marks {
		if m.owner == c {
			m.owner = nil
		}
	}
	delete(r.watched, c)
}

func (r *identifierAgentRelay) calls() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any{}, r.frames...)
}

// close reports late frames, after a settle, and then closes the view: it runs as the test that
// started the stack ends, once every case on the stack has.
func (r *identifierAgentRelay) close() {
	_ = r.settle(context.Background())
	r.reportLate()
	r.mu.Lock()
	conn := r.conn
	r.conn, r.closed, r.ended = nil, true, errors.New("the viewer was closed")
	r.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// identifierSignInConfirmationOwed reports whether the settle before a window waits on a person's
// sign-in confirmation that lapses in lapse: from lead before the lapse until a refresh has renewed
// it, so the refresh's write falls outside the window.
func identifierSignInConfirmationOwed(lapse, lead time.Duration) bool {
	return lapse <= lead
}

// signInConfirmationBusy is what the settle before a window on s still waits for of the sign-in
// confirmation of the person s signed in as, "" where nothing, with how long until it lapses. Where
// it lapses within lead (identifierSignInConfirmationOwed), a stack with a relay viewer waits until
// the viewer's heartbeat refreshes it, and a stack with none, once it has lapsed, sends one cookie
// request of its own outside any window (refreshSignInConfirmation): Dispatch refreshes a lapsed
// confirmation on the first cookie request it serves (identity.Membership.Confirm), so a request a
// window compares would otherwise make that refresh, its people row write and the statements it
// counts on the request's access line, on one side and not the other. A stack that signed no
// person in owes none.
func (s *identifierRoleStack) signInConfirmationBusy(ctx context.Context, lead time.Duration) (string, time.Duration, error) {
	relay := s.Probes != nil && s.Probes.AgentRelay != nil
	if s.Creds.PersonCookie == nil && !relay {
		return "", 0, nil
	}
	lapse, err := s.signInConfirmationLapse(ctx)
	switch {
	case err != nil:
		return "", 0, err
	case !identifierSignInConfirmationOwed(lapse, lead):
		return "", lapse, nil
	case relay:
		return fmt.Sprintf("the agent relay viewer's sign-in confirmation lapses in %s, until its heartbeat refreshes it", lapse.Round(time.Millisecond)), lapse, nil
	case lapse > 0:
		return fmt.Sprintf("the person's sign-in confirmation lapses in %s, after which one cookie request outside the window refreshes it", lapse.Round(time.Millisecond)), lapse, nil
	}
	if err := s.refreshSignInConfirmation(ctx); err != nil {
		return "", lapse, err
	}
	return "a cookie request outside the window refreshed the person's lapsed sign-in confirmation, to be read again", lapse, nil
}

// refreshSignInConfirmation sends GET /api/v1/whoami with s's person cookie, which Dispatch
// serves only once it has confirmed the person's membership, refreshing a lapsed confirmation.
func (s *identifierRoleStack) refreshSignInConfirmation(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Process.url("/api/v1/whoami"), nil)
	if err != nil {
		return err
	}
	req.Host = idRefCanonicalHost
	req.Header.Set("Cookie", s.Creds.PersonCookie.Name+"="+s.Creds.PersonCookie.Value)
	req.Header.Set("User-Agent", "idref-sign-in-refresh")
	resp, err := s.DirectHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("refresh the person's sign-in confirmation: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("refresh the person's sign-in confirmation: GET /api/v1/whoami answered %d", resp.StatusCode)
	}
	return nil
}

// identifierSignInLapseInWindow is the failure of a window that opens on a stack whose person's
// sign-in confirmation lapses within the window's bound, nil where it does not: a cookie request
// the window compares would refresh it there.
func identifierSignInLapseInWindow(role string, lapse, bound time.Duration) error {
	if lapse > bound {
		return nil
	}
	return fmt.Errorf("%s: the person's sign-in confirmation lapses in %s, inside the window's bound %s, so a cookie request the window compares would refresh it there", role, lapse.Round(time.Millisecond), bound)
}

// signInConfirmationLapse is how long until the sign-in confirmation of the person s signed in as
// lapses, on the database's clock, read as Dispatch reads its age: now() - confirmed_at as an
// interval scanned to the microsecond (peoplestore's Membership), so a lapse of 0 or less is a
// confirmation Dispatch refreshes on the next cookie request (identifierSignInLapseOf).
func (s *identifierRoleStack) signInConfirmationLapse(ctx context.Context) (time.Duration, error) {
	var age *time.Duration
	if err := s.Pool.QueryRow(ctx, `SELECT now() - confirmed_at FROM people WHERE email = $1`, idRefPersonEmail).Scan(&age); err != nil {
		return 0, fmt.Errorf("read the sign-in confirmation of the stack's person: %w", err)
	}
	if age == nil {
		return 0, errors.New("the stack's person holds no sign-in confirmation")
	}
	return identifierSignInLapseOf(*age), nil
}

// identifierSignInLapseOf is how long until a confirmation of age lapses: 0 or less once Dispatch's
// rule, an age below identity.MembershipMaxAge stands (identity/membership.go), no longer holds.
func identifierSignInLapseOf(age time.Duration) time.Duration {
	return identifierSignInConfirmationAge - age
}

// TestIdentifierSignInLapseReadsTheAgeAsDispatchDoes holds signInConfirmationLapse's reading to
// Dispatch's rule on interval literals, with no clock: an age of 59:59.9996 scanned as Dispatch
// scans it leaves 400µs and is not lapsed, as Dispatch's rule says, and an hour exactly is lapsed.
// Its control reads the same age to the millisecond, rounded, as the reading once did: that
// reading calls the confirmation lapsed while Dispatch's rule says it stands, so a cookie request
// sent on it may refresh nothing.
func TestIdentifierSignInLapseReadsTheAgeAsDispatchDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, c := range []struct {
		age    string
		lapsed bool
	}{
		{"59 minutes 59.9996 seconds", false},
		{"1 hour", true},
	} {
		var age time.Duration
		var dispatchLapsed bool
		var millis int64
		if err := database.Pool.QueryRow(ctx, `SELECT $1::interval, $1::interval >= interval '1 hour', (extract(epoch FROM $1::interval) * 1000)::bigint`, c.age).Scan(&age, &dispatchLapsed, &millis); err != nil {
			t.Fatal(err)
		}
		if dispatchLapsed != c.lapsed {
			t.Fatalf("%s: Dispatch's rule reads lapsed=%v, want %v", c.age, dispatchLapsed, c.lapsed)
		}
		if lapsed := identifierSignInLapseOf(age) <= 0; lapsed != dispatchLapsed {
			t.Errorf("%s: the reading says lapsed=%v (lapse %s), Dispatch's rule %v", c.age, lapsed, identifierSignInLapseOf(age), dispatchLapsed)
		}
		if rounded := identifierSignInLapseOf(time.Duration(millis)*time.Millisecond) <= 0; rounded != dispatchLapsed {
			t.Logf("control: the age %s read to the millisecond, rounded, says lapsed=%v while Dispatch's rule says %v", c.age, rounded, dispatchLapsed)
		} else if !c.lapsed {
			t.Errorf("control: the age %s read to the millisecond agrees with Dispatch's rule, so the control shows nothing", c.age)
		}
	}
}

// TestIdentifierSettleUntilSignInStandsRefreshesALapseALaterWaitBroughtNear holds the R4 window's
// settle loop (identifierSettleUntilSignInStands) on a stand-in clock, with a 30 s lead and a 20 s
// window: the confirmation lapses 35 s out, so the settle's own reading owes nothing, and a 25 s
// wait the settle then makes, for a listener_ready report, leaves it 10 s. Settled once, as
// openR4Window did, the window's opening check fails naming that lapse. With the loop, the second
// pass waits for the lapse and refreshes it once, and the opening check passes. A confirmation that
// no refresh renews fails the loop on its third pass, named.
func TestIdentifierSettleUntilSignInStandsRefreshesALapseALaterWaitBroughtNear(t *testing.T) {
	t.Parallel()
	const lead, bound, later = 30 * time.Second, 20 * time.Second, 25 * time.Second
	for _, c := range []struct {
		name    string
		loop    bool
		renews  bool
		opening string
		failed  string
	}{
		{name: "settled once", loop: false, renews: true, opening: "the person's sign-in confirmation lapses in 10s, inside the window's bound 20s"},
		{name: "settled until the confirmation stands", loop: true, renews: true},
		{name: "a refresh that renews nothing", loop: true, renews: false, failed: "still lapses in"},
	} {
		t.Run(c.name, func(t *testing.T) {
			now, confirmed := time.Duration(0), 35*time.Second-identifierSignInConfirmationAge
			lapse := func() time.Duration { return identifierSignInLapseOf(now - confirmed) }
			refreshes := 0
			settle := func() {
				for passes := 0; identifierSignInConfirmationOwed(lapse(), lead) && passes < 4; passes++ {
					if left := lapse(); left > 0 {
						now += left
						continue
					}
					refreshes++
					if c.renews {
						confirmed = now
					}
				}
				now += later
			}
			read := func() (time.Duration, bool, error) { return lapse(), true, nil }
			if !c.loop {
				settle()
			} else if passes, err := identifierSettleUntilSignInStands(lead, settle, read); c.failed != "" {
				if err == nil || !strings.Contains(err.Error(), c.failed) {
					t.Fatalf("a confirmation no refresh renews must fail the loop, named: passes=%d err=%v", passes, err)
				}
				return
			} else if err != nil || passes != 2 {
				t.Fatalf("the loop must end on its second pass: passes=%d err=%v", passes, err)
			}
			err := identifierSignInLapseInWindow("T", lapse(), bound)
			if c.opening != "" {
				if err == nil || !strings.Contains(err.Error(), c.opening) {
					t.Fatalf("control: a window settled once must fail its opening check naming the lapse: %v", err)
				}
				t.Logf("control (settled once): %v", err)
				return
			}
			if err != nil || refreshes != 1 {
				t.Fatalf("a window settled until the confirmation stands must open: refreshes=%d err=%v", refreshes, err)
			}
		})
	}
}

// identifierFakeLog is a process log a test writes.
type identifierFakeLog struct {
	mu   sync.Mutex
	text string
}

func (l *identifierFakeLog) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text += line
}

func (l *identifierFakeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text
}

// identifierFakeRelayCase is a case a test ends itself, keeping what it was failed with.
type identifierFakeRelayCase struct {
	name     string
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (c *identifierFakeRelayCase) Name() string { return c.name }

func (c *identifierFakeRelayCase) Errorf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.errs = append(c.errs, fmt.Sprintf(format, args...))
}

func (c *identifierFakeRelayCase) Cleanup(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanups = append(c.cleanups, f)
}

func (c *identifierFakeRelayCase) end() {
	c.mu.Lock()
	cleanups := slices.Clone(c.cleanups)
	c.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

// failedNaming reports whether c was failed with a report naming the case name took a snapshot in.
func (c *identifierFakeRelayCase) failedNaming(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.errs, func(e string) bool { return strings.HasPrefix(e, name+" (snapshot at ") })
}

// TestIdentifierAgentFramesReachTheirCallLogs holds the agent-stream and agent-relay probes to the
// frames they take, with no stack: each frame reaches its call log, where a frame that differs
// between two sides differs; a relay frame taken between the two snapshots of a refusal changes
// their counter; a viewer that ended fails its settle; a frame published before a snapshot that
// reaches the viewer after it fails the case that took the snapshot, naming it; and the settle
// before a window waits on a sign-in confirmation that would lapse inside it.
func TestIdentifierAgentFramesReachTheirCallLogs(t *testing.T) {
	t.Parallel()
	const session, otherSession = "0195d1a0-3242-7000-8000-00000000a2f7", "0195d1a0-3242-7000-8000-00000000a2f8"
	const frame = `{"v":1,"type":"actrow"}`
	const publish = `time=2026-12-15T00:00:00.000Z level=INFO msg="dispatch: request" method=POST route=/api/v1/agents/{session_id}/stream/_test/publish path=/api/v1/agents/` + session + `/stream/_test/publish status=200 bytes=12` + "\n"
	var databases atomic.Int64
	newRelay := func(t *testing.T, viewed string, log *identifierFakeLog) *identifierAgentRelay {
		return newIdentifierAgentRelay(viewed, "H-hook", fmt.Sprintf("%s/%d", t.Name(), databases.Add(1)), log.String, t.Errorf)
	}
	delivered := func(data string) identifierLiveAgentFrame {
		return identifierLiveAgentFrame{Type: "agent", Sub: identifierAgentRelaySub, Event: "frame", Data: json.RawMessage(data)}
	}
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
			log := &identifierFakeLog{}
			relay := newRelay(t, viewed, log)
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
				log.add(publish)
				relay.take(nil, delivered(published), nil)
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
		relay := newRelay(t, session, &identifierFakeLog{})
		if relay.take(nil, identifierLiveAgentFrame{}, io.ErrUnexpectedEOF) {
			t.Fatal("a read that failed must end the viewer")
		}
		if err := relay.settle(context.Background()); err == nil || !strings.Contains(err.Error(), session) {
			t.Fatalf("a viewer whose socket ended must fail its settle, naming its session: %v", err)
		}
	})
	t.Run("a-frame-after-its-window-was-compared-fails", func(t *testing.T) {
		t.Parallel()
		refused := strings.Replace(publish, "status=200", "status=400", 1)
		for _, tc := range []struct {
			name                        string
			logged, ownAfter, peerAfter string
			late                        bool
		}{
			{"published-before-the-snapshot", publish, "", "", true},
			{"refused-after-the-snapshot", publish, refused, "", true},
			{"published-after-the-snapshot", "", publish, "", false},
			{"published-after-the-snapshot-on-another-process-of-the-database", "", "", publish, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				own, peer := &identifierFakeLog{}, &identifierFakeLog{}
				owner := &identifierFakeRelayCase{name: "owner"}
				relay := newIdentifierAgentRelay(session, "H-hook", t.Name(), own.String, owner.Errorf)
				newIdentifierAgentRelay(session, "B-hook", t.Name(), peer.String, owner.Errorf)
				c := &identifierFakeRelayCase{name: "TestIdentifierRefusalsLive/refusal-build/" + tc.name}
				own.add(tc.logged)
				if err := relay.probe(identifierAgentRelayCaseContext(context.Background(), c), map[string]int64{}); err != nil {
					t.Fatal(err)
				}
				own.add(tc.ownAfter)
				peer.add(tc.peerAfter)
				relay.take(nil, delivered(frame), nil)
				c.end()
				if c.failedNaming(c.name) != tc.late {
					t.Fatalf("case failed naming its snapshot = %t, want %t: %v", c.failedNaming(c.name), tc.late, c.errs)
				}
				if len(owner.errs) != 0 {
					t.Fatalf("a late frame found while its case runs fails that case, not the stack's test: %v", owner.errs)
				}
			})
		}
		t.Run("found-after-its-case-ended", func(t *testing.T) {
			t.Parallel()
			log := &identifierFakeLog{}
			owner := &identifierFakeRelayCase{name: "owner"}
			relay := newIdentifierAgentRelay(session, "H-hook", t.Name(), log.String, owner.Errorf)
			c := &identifierFakeRelayCase{name: "TestIdentifierRefusalsLive/refusal-build/ended"}
			log.add(publish)
			if err := relay.probe(identifierAgentRelayCaseContext(context.Background(), c), map[string]int64{}); err != nil {
				t.Fatal(err)
			}
			c.end()
			relay.take(nil, delivered(frame), nil)
			relay.close()
			if len(c.errs) != 0 || !owner.failedNaming(c.name) {
				t.Fatalf("a frame that reaches the viewer after its case ended must fail the stack's test naming the case: case=%v owner=%v", c.errs, owner.errs)
			}
		})
	})
	t.Run("confirmation-wait-before-a-window", func(t *testing.T) {
		t.Parallel()
		const lead = 30 * time.Second
		for _, tc := range []struct {
			name  string
			lapse time.Duration
			owed  bool
		}{
			{"fresh", 50 * time.Minute, false},
			{"lapses-within-lead", 20 * time.Second, true},
			{"lapsed-and-not-yet-refreshed", -time.Second, true},
		} {
			if owed := identifierSignInConfirmationOwed(tc.lapse, lead); owed != tc.owed {
				t.Errorf("%s: owed=%t, want %t", tc.name, owed, tc.owed)
			}
		}
	})
}

// TestIdentifierSettleRefreshesTheSignInConfirmationBeforeTheWindow holds the settle before a
// window on a stack with no relay viewer (signInConfirmationBusy) to the person's hourly sign-in
// refresh, against a stand-in that refreshes a confirmation an hour old on a cookie request as
// identity.Membership.Confirm does: with the confirmation lapsing within the settle's lead, the
// settle waits for the lapse, sends one cookie request of its own and reads the refresh, so the
// window's opening check (identifierSignInLapseInWindow) passes and the window's own cookie request
// writes no people row. Its control opens the window with no settle: the opening check fails
// naming the lapse, and the window's cookie request makes the refresh inside the window.
func TestIdentifierSettleRefreshesTheSignInConfirmationBeforeTheWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var refreshes atomic.Int64
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("dsession"); err != nil || cookie.Value != "t1-session" || r.URL.Path != "/api/v1/whoami" {
			http.Error(w, "unknown session", http.StatusUnauthorized)
			return
		}
		tag, err := pool.Exec(r.Context(), `UPDATE people SET (confirmed_at, refresh_token) = (now(), $2)
			WHERE email = $1 AND confirmed_at <= now() - interval '1 hour'`, idRefPersonEmail, "renewed")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		refreshes.Add(tag.RowsAffected())
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(front.Close)
	s := &identifierRoleStack{Role: "T1", Pool: pool, Process: &dispatchProcess{port: front.Listener.Addr().(*net.TCPAddr).Port},
		DirectHTTP: front.Client(), Creds: identifierCredentials{PersonCookie: &http.Cookie{Name: "dsession", Value: "t1-session"}}}
	if _, err := pool.Exec(ctx, `INSERT INTO people (email, refresh_token, confirmed_at) VALUES ($1, 'signed-in', now())`, idRefPersonEmail); err != nil {
		t.Fatal(err)
	}
	lapseIn := func(d time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE people SET (refresh_token, confirmed_at) = ($3, now() - interval '1 hour' + make_interval(secs => $2)) WHERE email = $1`,
			idRefPersonEmail, d.Seconds(), "signed-in"); err != nil {
			t.Fatal(err)
		}
	}
	row := func() string {
		t.Helper()
		var confirmed time.Time
		var token string
		if err := pool.QueryRow(ctx, `SELECT confirmed_at, refresh_token FROM people WHERE email = $1`, idRefPersonEmail).Scan(&confirmed, &token); err != nil {
			t.Fatal(err)
		}
		return confirmed.UTC().Format(time.RFC3339Nano) + " " + token
	}
	const lead, bound = 30 * time.Second, 20 * time.Second
	opening := func() error {
		t.Helper()
		lapse, err := s.signInConfirmationLapse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return identifierSignInLapseInWindow(s.Role, lapse, bound)
	}

	lapseIn(2 * time.Second)
	var waited []string
	if !identifierAwait(lead, func() bool {
		reason, _, err := s.signInConfirmationBusy(ctx, lead)
		if err != nil {
			t.Fatal(err)
		}
		if reason != "" && !slices.Contains(waited, reason) {
			waited = append(waited, reason)
		}
		return reason == ""
	}) {
		t.Fatalf("the settle still waits on the person's sign-in confirmation after %s: %q", lead, waited)
	}
	if refreshes.Load() != 1 || len(waited) < 2 || !strings.Contains(waited[0], "lapses in") || !strings.Contains(waited[len(waited)-1], "refreshed") {
		t.Fatalf("the settle must wait for the lapse and then refresh the confirmation once with a cookie request of its own: refreshes=%d waited=%q", refreshes.Load(), waited)
	}
	if err := opening(); err != nil {
		t.Fatalf("a window opening after the settle's refresh: %v", err)
	}
	before := row()
	if err := s.refreshSignInConfirmation(ctx); err != nil {
		t.Fatal(err)
	}
	if after := row(); after != before || refreshes.Load() != 1 {
		t.Fatalf("the window's cookie request refreshed the confirmation the settle had refreshed: %s -> %s, refreshes=%d", before, after, refreshes.Load())
	}

	lapseIn(2 * time.Second)
	err = opening()
	if err == nil || !strings.Contains(err.Error(), "the person's sign-in confirmation lapses in") {
		t.Fatalf("a window opening with no settle while the confirmation lapses within its bound must fail naming the lapse, got %v", err)
	}
	if !identifierAwait(lead, func() bool {
		lapse, err := s.signInConfirmationLapse(ctx)
		return err == nil && lapse <= 0
	}) {
		t.Fatal("the confirmation never lapsed")
	}
	before = row()
	if err := s.refreshSignInConfirmation(ctx); err != nil {
		t.Fatal(err)
	}
	if after := row(); after == before || refreshes.Load() != 2 {
		t.Fatalf("with no settle the window's cookie request must make the refresh inside the window: %s -> %s, refreshes=%d", before, after, refreshes.Load())
	}
	t.Logf("must-fail control, a window opened with no settle: %v; the window's cookie request then refreshed the confirmation inside it", err)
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
	// The upload appends artifact.created and then writes the document's graph node with that event
	// as its cause (api/artifacts.go:1199-1229 at B ccd91893, :1210-1240 at H: graphstore.QueueCaused
	// over LatestEvent, which graphstore/append.go:262 at B and H writes as the id the events
	// sequence last drew), so the node's before image in the delete's window names this event on
	// each side.
	var eventID string
	if err := env.Stack.Pool.QueryRow(context.Background(),
		`SELECT id::text FROM events WHERE type = 'artifact.created' AND payload->'artifact'->>'id' = $1`, out.Artifact.ID).Scan(&eventID); err != nil {
		t.Fatalf("%s read the artifact.created event of seeded empty issue doc %s: %v", env.Stack.Role, out.Artifact.ID, err)
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID, r.ArtifactEventID = out.Artifact.ID, eventID })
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

// actRowSeedAnswer answers the ask askID as the person in the browser and returns the id of the
// ask.answered event that records the answer, the id an agreement with it names.
func actRowSeedAnswer(t *testing.T, env *identifierCaseEnv, askID string) int64 {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s seed answer of ask %s: status=%d body=%s", env.Stack.Role, askID, ans.status, string(ans.body))
	}
	var eventID int64
	var answeredAt time.Time
	if err := env.Stack.Pool.QueryRow(context.Background(),
		`SELECT id, (payload->'answer'->>'at')::timestamptz FROM events WHERE type = 'ask.answered' AND payload->>'id' = $1 ORDER BY id DESC LIMIT 1`, askID).Scan(&eventID, &answeredAt); err != nil {
		t.Fatalf("%s read the answer event of ask %s: %v", env.Stack.Role, askID, err)
	}
	// An agreement with the answer stores the answer's at as answer_at (api's answer_agreements.go),
	// a time from before the request, so that copy binds to it (actRowBindSeedTimes).
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) {
		next := make(map[string]time.Time, len(r.SeedTimes)+1)
		maps.Copy(next, r.SeedTimes)
		next["events.payload.answer.at"] = answeredAt
		r.SeedTimes = next
	})
	env.Stack.quiesce(t, "after seed answer of ask "+askID)
	return eventID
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
		registerIdentifierWritingBuilder(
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
				if actRowSettingsWrite(entry) {
					if def.NeedsApprove {
						t.Fatalf("%s: a settings write has no approval form", entry.ID)
					}
					actRowApplySettingsCredential(t, env.Stack, &req, credKind)
				} else {
					actRowApplyCredential(t, env.Stack, &req, credKind, def.NeedsApprove)
				}
				if credKind == actRowCredBrokerOwn && len(sideToks) == 0 && r4StringHoldsLoneCR(val) && strings.Trim(val, "\r") != "" {
					req.UnprotectedLoneCR = actRowOwnSessionLoneCR(t, env.Stack, def.NeedsApprove, val)
				}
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
					req.ExchangeHook = actRowExchangeHook(entry, env.Seq)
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
