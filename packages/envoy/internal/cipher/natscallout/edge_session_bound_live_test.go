//go:build natslive

package natscallout

// edge_session_bound_live_test.go holds the auth service's half of the binding of an edge-bound
// session to the token that registered it (dispatch://INFRA-8301, plan task a-callout): the hub
// grants an edge connection only the delivery subject and the receipts spelled with the token the
// connection presents (natsgrant.EdgeSession), so a connection whose token did not register a
// session gets no subject of it, and the server refuses its subscribe and its receipt by name.
// It runs on the in-process hub (testnats.StartWithCalloutServer) and the real auth service, with
// a stand-in Dispatch answering GET /api/v1/whoami as task a-dispatch writes its body.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// edgeBoundMachine and edgeBoundAccount are the edge's entry in BROKER_NATS_SERVICES, of the
	// edge-session kind, which names no project: edge-session/<machine id>/*=<account>.
	edgeBoundMachine = "example-edge"
	edgeBoundAccount = "system:serviceaccount:example-ns:example-edge"
	// edgeBoundLife is the user life the hub gives each edge connection (Deps.EdgeSessionLife): a
	// few seconds, as task a-callout says a test sets it, and above what the rows take between a
	// connect and their last frame, so no row's frame meets the reconnect at the user's end.
	edgeBoundLife = 10 * time.Second
)

// edgeWhoami is a stand-in Dispatch: GET /api/v1/whoami answers each agent token the test names
// with the body Dispatch writes for a person's agent token (whoamiAgent, with task a-dispatch's
// token_id and projects), and 401 for every other bearer. It counts the asks of each token.
type edgeWhoami struct {
	server *httptest.Server

	mu      sync.Mutex
	answers map[string][]byte
	asked   map[string]int
}

func newEdgeWhoami(t *testing.T) *edgeWhoami {
	t.Helper()
	w := &edgeWhoami{answers: map[string][]byte{}, asked: map[string]int{}}
	w.server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.mu.Lock()
		w.asked[token]++
		body, known := w.answers[token]
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/whoami" || !known {
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = rw.Write([]byte(`{"code":"UNAUTHORIZED","error":"unknown credential"}`))
			return
		}
		_, _ = rw.Write(body)
	}))
	t.Cleanup(w.server.Close)
	return w
}

// agent makes Dispatch answer token as a person's agent token: owner's, of id tokenID, seeing
// projects now.
func (w *edgeWhoami) agent(t *testing.T, token, owner, tokenID string, projects ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"cut": nil, "kind": "agent", "owner": owner, "project": nil, "scopes": []string{"person"},
		"service": nil, "session": nil, "sign_in_required": false,
		"token_id": tokenID, "projects": projects,
	})
	require.NoError(t, err)
	w.mu.Lock()
	w.answers[token] = body
	w.mu.Unlock()
}

// askedAbout is how many times Dispatch was asked about token.
func (w *edgeWhoami) askedAbout(token string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.asked[token]
}

// newEdgeAgentToken is a fresh token of a personal agent token's form: dsp_ and 43 base64url
// characters.
func newEdgeAgentToken(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	return "dsp_" + base64.RawURLEncoding.EncodeToString(raw)
}

// edgeDecision is one connection the auth service admitted, by the agent token it presented.
type edgeDecision struct {
	token    string
	decision Decision
}

// edgeDecisions keeps each admitted decision with the CONNECT's token field, so a row reads the
// grant the service answered a given agent token with: two connections naming one session are one
// user name, and only the token tells them apart.
type edgeDecisions struct {
	mu   sync.Mutex
	kept []edgeDecision
}

func (d *edgeDecisions) wrap(decide decideFunc) decideFunc {
	return func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := decide(ctx, deps, services, req)
		if err == nil {
			d.mu.Lock()
			d.kept = append(d.kept, edgeDecision{token: req.Token, decision: decision})
			d.mu.Unlock()
		}
		return decision, err
	}
}

// of is every decision admitted for token.
func (d *edgeDecisions) of(token string) []Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	var found []Decision
	for _, kept := range d.kept {
		if kept.token == token {
			found = append(found, kept.decision)
		}
	}
	return found
}

// edgeBoundConn is an edge connection for one session: the edge-session credential of task
// a-callout (user edge-session/<session id>, the edge's platform token as the password, the agent
// token as the token), the server's asynchronous errors kept. It reconnects as the edge's does, so
// a user that reaches the end of its life is decided again and its subscriptions sent again.
type edgeBoundConn struct {
	*nats.Conn
	errs *serverErrors
}

func connectEdgeBound(t *testing.T, url, session, agentToken string) (*edgeBoundConn, error) {
	t.Helper()
	platform, err := hourLong(edgeBoundAccount).Read()
	require.NoError(t, err)
	errs := &serverErrors{}
	nc, err := nats.Connect(url,
		nats.UserInfo("edge-session/"+session, platform), nats.Token(agentToken),
		nats.ErrorHandler(errs.handle), nats.Timeout(5*time.Second),
		nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond))
	if err != nil {
		return nil, err
	}
	t.Cleanup(nc.Close)
	return &edgeBoundConn{Conn: nc, errs: errs}, nil
}

// TestEdgeSessionBoundGrantSpellsTheConnectingToken: token T1 registered session S, so the shared
// listener sends S's frames on notifications.envoy.deliver.<T1 id>.S and takes their receipts on
// <inbox>.<T1 id>.S.<token> (bus.EdgeDeliverSubject, bus.EdgeSessionReplySubject). T2 is the same
// person's second token, seeing the same project, so only the binding tells the two apart.
//
//   - T1's connection naming S is admitted as edge-session/<machine>/S, receives a frame on its
//     subject and publishes its receipt, which reaches the shared listener's inbox, with no
//     violation.
//   - T2's connection naming S is admitted (its token is accepted), but its grant names no subject
//     of T1's spelling and no subject of S's plain spelling; the server refuses its subscribe to
//     notifications.envoy.deliver.<T1 id>.S and to notifications.envoy.deliver.S, and its publish
//     of a receipt on <inbox>.<T1 id>.S.<token>, each by name; the frame published to S reaches
//     T1's connection and not T2's, and T2's receipt reaches no inbox.
//
// The negative control: a grant of the delivery subject of the session a connection names,
// whatever token registered it, fails each T2 row naming the session and the subject.
func TestEdgeSessionBoundGrantSpellsTheConnectingToken(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada"
		project = "PRIV"
		session = "ses_edge_bound"
		t1ID    = "tok-edge-bound-one"
		t2ID    = "tok-edge-bound-two"
	)
	dispatch := newEdgeWhoami(t)
	t1, t2 := newEdgeAgentToken(t), newEdgeAgentToken(t)
	dispatch.agent(t, t1, person, t1ID, project)
	dispatch.agent(t, t2, person, t2ID, project)

	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	everything := []string{">"}
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: everything, Subscribe: everything})
	listed, err := config.ParseNATSServices("edge-session/" + edgeBoundMachine + "/*=" + edgeBoundAccount)
	require.NoError(t, err, "BROKER_NATS_SERVICES with the edge-session entry edge-session/%s/*=%s", edgeBoundMachine, edgeBoundAccount)
	settings := serviceSettings(t, url, keys)
	settings.Services = listed
	decisions := &edgeDecisions{}
	startServiceWith(t, settings, Deps{
		ServiceToken: readUnsignedToken,
		AgentTokens: agenttoken.New(agenttoken.Options{
			DispatchURL: dispatch.server.URL, HTTPClient: dispatch.server.Client(), Clock: clock.Real(),
		}),
		EdgeSessionLife: edgeBoundLife,
		Metrics:         NewMetrics(metrics.New()),
	}, decisions.wrap(Decide))

	ownSubject := bus.EdgeDeliverSubject(t1ID, session)
	require.Equal(t, "notifications.envoy.deliver."+t1ID+"."+session, ownSubject,
		"the delivery subject of session %s bound to token %s", session, t1ID)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	// The admin stands in for the shared listener that relays S: it publishes S's frames with a
	// receipt subject under an inbox of its own and reads every receipt that reaches that inbox.
	inbox := nats.NewInbox()
	receipts, err := admin.SubscribeSync(inbox + ".>")
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	publishFrame := func(t *testing.T, data string) string {
		t.Helper()
		reply := bus.EdgeSessionReplySubject(inbox, t1ID, session)
		require.True(t, strings.HasPrefix(reply, inbox+"."+t1ID+"."+session+"."),
			"the receipt subject %q of session %s bound to token %s, want %s.%s.%s.<token>", reply, session, t1ID, inbox, t1ID, session)
		require.NoError(t, admin.PublishMsg(&nats.Msg{Subject: ownSubject, Reply: reply, Data: []byte(data)}))
		require.NoError(t, admin.Flush())
		return reply
	}

	// T1, the token that registered S, receives S's frames and answers them.
	own, err := connectEdgeBound(t, url, session, t1)
	require.NoError(t, err, "the hub refused the connection of token %s naming session %s, the session it registered:\n%s", t1ID, session, server.Log())
	cid, err := own.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "edge-session/"+edgeBoundMachine+"/"+session, authorizedUser(t, server, cid),
		"the user the hub admitted token %s's connection for session %s as", t1ID, session)
	ownFrames, err := own.SubscribeSync(ownSubject)
	require.NoError(t, err)
	require.NoError(t, own.Flush())
	publishFrame(t, "first frame of "+session)
	first, err := ownFrames.NextMsg(5 * time.Second)
	require.NoError(t, err, "token %s's connection received no frame of session %s on %s:\n%s", t1ID, session, ownSubject, own.errs.String())
	require.Equal(t, "first frame of "+session, string(first.Data))
	require.NoError(t, own.Publish(first.Reply, []byte("done")))
	require.NoError(t, own.Flush())
	receipt, err := receipts.NextMsg(5 * time.Second)
	require.NoError(t, err, "the receipt token %s's connection sent for session %s on %s reached no inbox:\n%s", t1ID, session, first.Reply, own.errs.String())
	require.Equal(t, first.Reply, receipt.Subject)
	require.False(t, own.errs.seen("Permissions Violation"), "the server refused requests of token %s's connection for session %s, the session it registered:\n%s", t1ID, session, own.errs.String())

	// T2, which did not register S, names S.
	other, err := connectEdgeBound(t, url, session, t2)
	require.NoError(t, err, "the hub refused the connection of token %s naming session %s; its token is accepted, and its grant, not its admission, keeps S from it:\n%s", t2ID, session, server.Log())
	testwait.Eventually(t, "Dispatch to be asked about token "+t2ID, func() bool { return dispatch.askedAbout(t2) > 0 })

	t.Run("its grant names no subject of the session", func(t *testing.T) {
		granted := decisions.of(t2)
		require.NotEmpty(t, granted, "no decision admitted token %s's connection for session %s", t2ID, session)
		ofS := []string{
			ownSubject,
			bus.EdgeSessionReplySubject(inbox, t1ID, session),
			bus.DeliverSubject(session),
			bus.SessionReplySubject(inbox, session),
		}
		for _, decision := range granted {
			for _, entry := range slices.Concat(decision.Grant.Subscribe, decision.Grant.Publish) {
				for _, subject := range ofS {
					if natsserver.SubjectsCollide(entry, subject) {
						t.Errorf("the hub granted token %s's connection naming session %s the entry %q, which reaches %s, a subject of session %s that token %s registered",
							t2ID, session, entry, subject, session, t1ID)
					}
				}
			}
		}
	})

	t.Run("the server refuses its subscribe to the session's delivery subject", func(t *testing.T) {
		for _, subject := range []string{ownSubject, bus.DeliverSubject(session)} {
			_, err := other.SubscribeSync(subject)
			require.NoError(t, err)
			require.NoError(t, other.Flush())
			awaitEdgeRefusal(t, other.errs, `Permissions Violation for Subscription to "`+subject+`"`,
				"token "+t2ID+"'s subscribe to "+subject+", a delivery subject of session "+session)
		}
	})

	t.Run("a frame of the session reaches only the registering token's connection", func(t *testing.T) {
		stray, err := other.SubscribeSync(ownSubject)
		require.NoError(t, err)
		require.NoError(t, other.Flush())
		publishFrame(t, "second frame of "+session)
		second, err := ownFrames.NextMsg(5 * time.Second)
		require.NoError(t, err, "token %s's connection received no second frame of session %s", t1ID, session)
		require.Equal(t, "second frame of "+session, string(second.Data))
		require.NoError(t, own.Publish(second.Reply, []byte("done")))
		require.NoError(t, own.Flush())
		_, err = receipts.NextMsg(5 * time.Second)
		require.NoError(t, err, "the receipt of session %s's second frame reached no inbox", session)
		if msg, err := stray.NextMsg(time.Second); err == nil {
			t.Fatalf("token %s's connection, which did not register session %s, received its frame %q on %s", t2ID, session, msg.Data, msg.Subject)
		}
	})

	t.Run("the server refuses its receipt for the session's frame", func(t *testing.T) {
		reply := bus.EdgeSessionReplySubject(inbox, t1ID, session)
		require.NoError(t, other.Publish(reply, []byte("done")))
		require.NoError(t, other.Flush())
		awaitEdgeRefusal(t, other.errs, `Permissions Violation for Publish to "`+reply+`"`,
			"token "+t2ID+"'s receipt on "+reply+", a receipt subject of session "+session)
		if msg, err := receipts.NextMsg(time.Second); err == nil {
			t.Fatalf("token %s's receipt on %s, for session %s which token %s registered, reached the shared listener's inbox", t2ID, msg.Subject, session, t1ID)
		}
	})

	require.False(t, own.errs.seen("Permissions Violation"), "the server refused requests of token %s's connection for session %s, the session it registered:\n%s", t1ID, session, own.errs.String())
}

// edgeRefusalWait bounds the wait for the server's refusal of a request a connection just sent:
// the server answers it on the connection's own socket at once, as awaitViolation's bound in
// callout_test.go says, so a grant that admits the request fails the row in seconds rather than
// at the step's deadline.
const edgeRefusalWait = 10 * time.Second

// awaitEdgeRefusal waits up to edgeRefusalWait for errs to hold want, failing the test naming
// what the server served.
func awaitEdgeRefusal(t *testing.T, errs *serverErrors, want, what string) {
	t.Helper()
	deadline := time.Now().Add(edgeRefusalWait)
	for !errs.seen(want) {
		if time.Now().After(deadline) {
			t.Fatalf("the server served %s: no %q within %s; it sent:\n%s", what, want, edgeRefusalWait, errs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
