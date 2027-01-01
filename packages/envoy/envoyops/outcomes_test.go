package envoyops_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest/seam"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	followed       = "notifications.team.example"
	claimed        = "example-lead"
	interestUpdate = int64(42)
)

// routes counts a case's requests by fake and route, such as "socket GET /session" or "listener
// POST /v1/roles/set". A route with no request is absent.
func routes(r *envoyopstest.Rig) map[string]int {
	out := map[string]int{}
	if r.Socket != nil {
		for _, request := range r.Socket.Requests() {
			out["socket "+request.Method+" "+request.Path]++
		}
	}
	for _, request := range r.Listener.Requests() {
		out["listener "+request.Method+" "+request.Path]++
	}
	return out
}

func wantRoutes(t *testing.T, r *envoyopstest.Rig, want map[string]int) {
	t.Helper()
	if got := routes(r); !maps.Equal(got, want) {
		t.Errorf("requests by route %v; want %v", got, want)
	}
}

func wantOwn(t *testing.T, err error, code string) *envoyops.Error {
	t.Helper()
	var refusal *envoyops.Error
	if !errors.As(err, &refusal) || refusal.Code != code || refusal.Applied != listenerclient.AppliedNo {
		t.Fatalf("error %v; want %s with applied no", err, code)
	}
	return refusal
}

func openConfig(t *testing.T, config envoyops.Config) *envoyops.Ops {
	t.Helper()
	ops, err := envoyops.New(config)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return ops
}

func interestOf(session string) string {
	return `{"session_id":"` + session + `","machine_id":"m","dir":"/w","topics":["` + followed + `"],"updated_at":42}`
}

func scriptSocketRoutes(r *envoyopstest.Rig) {
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + followed + `"],"already":[],"refused":[],"warnings":[]}`})
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["` + followed + `"],"kept":[]}`})
	r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"` + claimed + `","warnings":[]}`})
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
}

// scriptListenerRoutes answers the listener's interest and role routes as the listener does for
// a role whose live holder is holder, or that no session holds when holder is empty. POST
// /v1/roles/set with no soft flag and no condition takes the role whoever holds it, as
// store.SetRoleWithPrevious does: only a soft or conditional claim is refused with 409.
func scriptListenerRoutes(r *envoyopstest.Rig, holder string) {
	for _, session := range []string{sessionA, sessionB} {
		r.Listener.Script(http.MethodGet, "/v1/interests/"+session, listenerclienttest.Answer{Body: interestOf(session)})
	}
	r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: interestOf(sessionA)})
	r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["` + followed + `"]}`})
	if holder == "" {
		r.Listener.Script(http.MethodGet, "/v1/roles/"+claimed, listenerclienttest.Answer{Status: http.StatusNotFound, Body: `{"error":"role has no live holder","reason":"vacant","claim_revision":0}`})
	} else {
		r.Listener.Script(http.MethodGet, "/v1/roles/"+claimed, listenerclienttest.Answer{Body: `{"role":"` + claimed + `","holder":"` + holder + `","holder_state":"connected","machine_id":"m","claim_revision":1}`})
	}
	r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["notifications.role.` + claimed + `"],"updated_at":7,"holder_epoch":3}`})
}

func wantTradesFor(t *testing.T, r *envoyopstest.Rig, session string) {
	t.Helper()
	if got := r.Broker.Sessions(); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != session }) {
		t.Errorf("trades named %q; want only %s", got, session)
	}
}

func wantNoTrade(t *testing.T, r *envoyopstest.Rig) {
	t.Helper()
	if got := r.Broker.Sessions(); len(got) != 0 {
		t.Errorf("trades named %q; want none", got)
	}
}

// Spec v58 R17 row P1: a local write's result comes from the socket's answer and one GET
// /session. The socket answers A and then B: the operation reads the session once, on its own
// connection, and so never sees B.
func TestALocalOperationReadsTheSessionOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, request string
		run           func(context.Context, *envoyops.Ops) (*agentsocket.Session, error)
	}{
		{"Follow", "socket POST /subscribe", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			result, err := ops.Follow(ctx, []string{followed})
			return result.Session, err
		}},
		{"Unfollow", "socket POST /unsubscribe", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{followed}})
			return nil, err
		}},
		{"Unfollow all", "socket POST /unsubscribe", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{All: true})
			return nil, err
		}},
		{"ClaimRole", "socket POST /role", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			result, err := ops.ClaimRole(ctx, claimed)
			return result.Session, err
		}},
		{"Inbox", "socket GET /inbox", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			_, err := ops.Inbox(ctx, 10)
			return nil, err
		}},
		{"Topics", "", func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			_, err := ops.Topics(ctx)
			return nil, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			scriptSocketRoutes(r)
			session, err := tc.run(t.Context(), open(t, r))
			if err != nil {
				t.Fatalf("%s: %v; want the answer under the first session read, A", tc.name, err)
			}
			if session != nil && session.Session != sessionA {
				t.Errorf("%s returned session %s; want A, the session its write was checked against", tc.name, session.Session)
			}
			want := map[string]int{"socket GET /session": 1}
			if tc.request != "" {
				want[tc.request] = 1
			}
			wantRoutes(t, r, want)
		})
	}
}

// The one session read of a local operation is checked as every session read is: a socket
// session that is no session id, or a given reply address that is empty, refuses the operation
// before its request goes out.
func TestALocalOperationRefusesAMalformedSocketSessionBeforeItsRequest(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		name   string
		answer agentsockettest.Answer
	}{
		{"a session that is no session id", envoyopstest.SocketSession("not-a-session", "")},
		{"an empty reply address", envoyopstest.SocketSession(sessionA, `,"reply_address":""`)},
	} {
		for _, tc := range localOperations() {
			t.Run(answer.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t).WithSocket(t, "", answer.answer)
				scriptSocketRoutes(r)
				wantOwn(t, tc.run(t.Context(), open(t, r)), envoyops.CodeInvalidSocketSession)
				wantRoutes(t, r, map[string]int{"socket GET /session": 1})
				if got := len(r.Socket.Effects()); got != 0 {
					t.Errorf("%d stored effects at the socket; want none", got)
				}
			})
		}
	}
}

func localOperations() []operation {
	return []operation{
		{"Follow", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Follow(ctx, []string{followed})
			return err
		}},
		{"Unfollow", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{followed}})
			return err
		}},
		{"ClaimRole", func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.ClaimRole(ctx, claimed); return err }},
		{"Inbox", func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.Inbox(ctx, 10); return err }},
	}
}

// Spec v58 R41 on both outcomes, without a socket, in a detected session. Its yes refuses the five
// local operations with NO_SOCKET and no request; declined, Follow, Unfollow, Topics and ClaimRole
// use the listener's interest and role routes under the session's login, and Unfollow of every
// topic and Inbox still refuse.
func TestTheLocalOperationsWithoutASocketUnderEachOutcomeOfR41(t *testing.T) {
	t.Parallel()
	type call struct {
		name string
		run  func(context.Context, *envoyops.Ops) (any, error)
		// route is the listener route the declined outcome takes; empty refuses on both.
		route  string
		verify func(t *testing.T, r *envoyopstest.Rig, result any)
	}
	requestBody := func(t *testing.T, r *envoyopstest.Rig, path string) map[string]any {
		t.Helper()
		requests := r.Requests(path)
		if len(requests) != 1 {
			t.Fatalf("%d requests to %s; want one", len(requests), path)
		}
		return body(t, requests[0].Body)
	}
	calls := []call{
		{"Follow", func(ctx context.Context, ops *envoyops.Ops) (any, error) { return ops.Follow(ctx, []string{followed}) }, "listener POST /v1/interests/subscribe",
			func(t *testing.T, r *envoyopstest.Rig, result any) {
				got := result.(envoyops.FollowResult)
				if got.Listener == nil || got.Listener.Value.SessionID != sessionA || !slices.Equal(got.Listener.Value.Topics, []string{followed}) || got.Session != nil {
					t.Errorf("result %+v; want the listener's interest record of A and nothing from a socket", got)
				}
				if sent := requestBody(t, r, "/v1/interests/subscribe"); sent["session_id"] != sessionA || !slices.Equal(stringsOf(sent["topics"]), []string{followed}) {
					t.Errorf("subscribe body %v; want session A and the topic", sent)
				}
			}},
		{"Unfollow", func(ctx context.Context, ops *envoyops.Ops) (any, error) {
			return ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{followed}})
		}, "listener POST /v1/interests/unsubscribe",
			func(t *testing.T, r *envoyopstest.Rig, result any) {
				got := result.(envoyops.UnfollowResult)
				if got.Listener == nil || !slices.Equal(got.Listener.Value.Removed, []string{followed}) {
					t.Errorf("result %+v; want the listener's removed topic", got)
				}
				if sent := requestBody(t, r, "/v1/interests/unsubscribe"); sent["session_id"] != sessionA || !slices.Equal(stringsOf(sent["topics"]), []string{followed}) {
					t.Errorf("unsubscribe body %v; want session A and the topic", sent)
				}
			}},
		{"Unfollow all", func(ctx context.Context, ops *envoyops.Ops) (any, error) {
			return ops.Unfollow(ctx, envoyops.UnfollowInput{All: true})
		}, "", nil},
		{"Topics", func(ctx context.Context, ops *envoyops.Ops) (any, error) { return ops.Topics(ctx) }, "listener GET /v1/interests/" + sessionA,
			func(t *testing.T, r *envoyopstest.Rig, result any) {
				got := result.(envoyops.TopicsResult)
				if !slices.Equal(got.Topics, []agentsocket.Topic{{Topic: followed, Source: "registry"}}) || got.Listener == nil || got.Listener.Value.UpdatedAt != interestUpdate {
					t.Errorf("result %+v; want the listener's topic with source registry and its record", got)
				}
			}},
		{"ClaimRole", func(ctx context.Context, ops *envoyops.Ops) (any, error) { return ops.ClaimRole(ctx, claimed) }, "listener POST /v1/roles/set",
			func(t *testing.T, r *envoyopstest.Rig, result any) {
				got := result.(envoyops.ClaimResult)
				if got.Listener == nil || got.Listener.Value.HolderEpoch != 3 || got.Session != nil {
					t.Errorf("result %+v; want the listener's claim answer and nothing from a socket", got)
				}
				if sent := requestBody(t, r, "/v1/roles/set"); sent["session_id"] != sessionA || sent["role"] != claimed {
					t.Errorf("role set body %v; want session A and the role", sent)
				}
			}},
		{"Inbox", func(ctx context.Context, ops *envoyops.Ops) (any, error) { return ops.Inbox(ctx, 10) }, "", nil},
	}
	for _, outcome := range []struct {
		name     string
		declined bool
	}{{"yes", false}, {"declined", true}} {
		for _, c := range calls {
			t.Run(outcome.name+"/a detected session/"+c.name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t).UnderOhMyPi(sessionA)
				scriptListenerRoutes(r, "")
				config := r.Config()
				config.SocketlessListener = outcome.declined
				result, err := c.run(t.Context(), openConfig(t, config))
				if !outcome.declined || c.route == "" {
					wantOwn(t, err, envoyops.CodeNoSocket)
					wantRoutes(t, r, map[string]int{})
					wantNoTrade(t, r)
					return
				}
				if err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				wantRoutes(t, r, map[string]int{c.route: 1})
				wantTradesFor(t, r, sessionA)
				c.verify(t, r, result)
			})
		}
	}
	for _, place := range []struct {
		name, code string
		rig        func(*envoyopstest.Rig) envoyops.Config
	}{
		{"a timer", envoyops.CodeNoSession, func(r *envoyopstest.Rig) envoyops.Config { return r.Config() }},
		{"an agent session of unknown identity", envoyops.CodeUnknownIdentity, func(r *envoyopstest.Rig) envoyops.Config {
			r.Processes = agentsessiontest.UnderOhMyPi
			r.Env["AGENT_SECRETS_SESSION"] = sessionC
			config := r.Config()
			config.Detect = seam.UnknownIdentity
			return config
		}},
	} {
		for _, c := range calls {
			t.Run("declined/"+place.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t)
				scriptListenerRoutes(r, "")
				config := place.rig(r)
				config.SocketlessListener = true
				_, err := c.run(t.Context(), openConfig(t, config))
				want := place.code
				if c.route == "" {
					want = envoyops.CodeNoSocket
				}
				wantOwn(t, err, want)
				wantRoutes(t, r, map[string]int{})
				wantNoTrade(t, r)
			})
		}
	}
	t.Run("declined/with a socket", func(t *testing.T) {
		t.Parallel()
		for _, c := range calls {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			scriptSocketRoutes(r)
			scriptListenerRoutes(r, "")
			config := r.Config()
			config.SocketlessListener = true
			if _, err := c.run(t.Context(), openConfig(t, config)); err != nil {
				t.Errorf("%s with a socket: %v", c.name, err)
			}
			for route := range routes(r) {
				if route != "socket GET /session" && !slices.Contains([]string{"socket POST /subscribe", "socket POST /unsubscribe", "socket POST /role", "socket GET /inbox"}, route) {
					t.Errorf("%s with a socket requested %s; want the socket's routes only", c.name, route)
				}
			}
		}
	})
}

func stringsOf(value any) []string {
	values, _ := value.([]any)
	out := make([]string, 0, len(values))
	for _, v := range values {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// Spec v58 R42: ClaimRole takes a role whether another session (B) holds it or no session does,
// with a socket (through POST /role) and without one under R41 declined (through the listener's
// plain POST /v1/roles/set, which writes over the holder). It reads no holder first, so it neither
// reads GET /v1/roles/ROLE nor refuses.
func TestClaimRoleTakesAHeldRole(t *testing.T) {
	t.Parallel()
	const (
		session = "socket GET /session"
		post    = "socket POST /role"
		set     = "listener POST /v1/roles/set"
	)
	for _, tc := range []struct {
		name               string
		socket, socketless bool
		holder             string
		want               map[string]int
	}{
		{"socket/a role B holds", true, false, sessionB, map[string]int{session: 1, post: 1}},
		{"socket/a free role", true, false, "", map[string]int{session: 1, post: 1}},
		{"no socket/a role B holds", false, true, sessionB, map[string]int{set: 1}},
		{"no socket/a free role", false, true, "", map[string]int{set: 1}},
		{"no socket and R41's yes", false, false, sessionB, map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t)
			if tc.socket {
				r.WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
				scriptSocketRoutes(r)
			} else {
				r.UnderOhMyPi(sessionA)
			}
			scriptListenerRoutes(r, tc.holder)
			config := r.Config()
			config.SocketlessListener = tc.socketless
			result, err := openConfig(t, config).ClaimRole(t.Context(), claimed)
			defer wantRoutes(t, r, tc.want)
			if !tc.socket && !tc.socketless {
				wantOwn(t, err, envoyops.CodeNoSocket)
				return
			}
			if err != nil {
				t.Fatalf("ClaimRole: %v", err)
			}
			if tc.socket {
				if result.Session == nil || result.Session.Session != sessionA || result.Answer.Role != claimed || result.Listener != nil {
					t.Errorf("result %+v; want the socket's answer for A", result)
				}
				return
			}
			if result.Listener == nil || result.Listener.Value.HolderEpoch != 3 || result.Session != nil {
				t.Errorf("result %+v; want the listener's claim answer", result)
			}
			requests := r.Requests("/v1/roles/set")
			if len(requests) != 1 {
				t.Fatalf("%d requests to /v1/roles/set; want one", len(requests))
			}
			if sent := body(t, requests[0].Body); sent["session_id"] != sessionA || sent["role"] != claimed || sent["soft"] != nil || sent["if_claim_revision"] != nil {
				t.Errorf("role set body %v; want session A and the role with no soft flag or condition", sent)
			}
		})
	}
}

// Interest reads GET /v1/interests/SESSION of the calling session under that session's login:
// the socket's session over every variable, else the detected session.
func TestInterestReadsTheCallingSessionsRecordUnderItsLogin(t *testing.T) {
	t.Parallel()
	t.Run("with a socket", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, "")).UnderOhMyPi(sessionB)
		r.Env["AGENT_SECRETS_SESSION"] = sessionC
		scriptListenerRoutes(r, "")
		result, err := open(t, r).Interest(t.Context())
		if err != nil || result.Value.SessionID != sessionA || result.Value.UpdatedAt != interestUpdate || string(result.Raw) != interestOf(sessionA) {
			t.Fatalf("Interest = %+v (%s), %v; want A's record as the listener sent it", result.Value, result.Raw, err)
		}
		wantRoutes(t, r, map[string]int{"socket GET /session": 1, "listener GET /v1/interests/" + sessionA: 1})
		wantTradesFor(t, r, sessionA)
	})
	t.Run("a detected session", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t).UnderOhMyPi(sessionB)
		scriptListenerRoutes(r, "")
		result, err := open(t, r).Interest(t.Context())
		if err != nil || result.Value.SessionID != sessionB {
			t.Fatalf("Interest = %+v, %v; want B's record", result.Value, err)
		}
		wantRoutes(t, r, map[string]int{"listener GET /v1/interests/" + sessionB: 1})
		wantTradesFor(t, r, sessionB)
	})
	t.Run("a timer", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		scriptListenerRoutes(r, "")
		_, err := open(t, r).Interest(t.Context())
		wantOwn(t, err, envoyops.CodeNoSession)
		wantRoutes(t, r, map[string]int{})
		wantNoTrade(t, r)
	})
	t.Run("an agent session of unknown identity", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		r.Processes = agentsessiontest.UnderOhMyPi
		r.Env["AGENT_SECRETS_SESSION"] = sessionC
		scriptListenerRoutes(r, "")
		_, err := openWith(t, r, seam.UnknownIdentity).Interest(t.Context())
		wantOwn(t, err, envoyops.CodeUnknownIdentity)
		wantRoutes(t, r, map[string]int{})
		wantNoTrade(t, r)
	})
}

// Spec v58 R15 on both outcomes. Its yes reads the whole matching set from the listener once, with
// the query it returns, and writes nothing. Declined (Config.PreviewWithoutRead), it makes no
// connection: no listener request, no socket request and no credential trade. It returns the
// selectors the send would use. Without a socket they leave out the detected session. With a
// socket the caller's session comes from GET /session, which the preview does not read, so
// ExcludeIDs is empty and SocketSessionExcluded says that the send leaves that session out.
func TestPreviewBroadcastUnderEachOutcomeOfR15(t *testing.T) {
	t.Parallel()
	const (
		session  = "socket GET /session"
		sessions = "listener GET /v1/sessions"
	)
	here := listenerwire.SessionsQuery{Machine: envoyopstest.Machine, OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{sessionA}}
	socketHere := here
	socketHere.ExcludeIDs = nil
	filtered := envoyops.BroadcastInput{Filter: envoyops.SessionFilter{Dir: "/work", Title: "example", Subagents: true, IncludeUnresponsive: true}, AllMachines: true}
	for _, tc := range []struct {
		name            string
		socket, without bool
		in              envoyops.BroadcastInput
		want            map[string]int
		query           listenerwire.SessionsQuery
		socketExcluded  bool
	}{
		{"yes/no socket", false, false, envoyops.BroadcastInput{}, map[string]int{sessions: 1}, here, false},
		{"yes/socket", true, false, envoyops.BroadcastInput{}, map[string]int{session: 1, sessions: 1}, here, false},
		{"declined/no socket", false, true, envoyops.BroadcastInput{}, map[string]int{}, here, false},
		{"declined/socket", true, true, envoyops.BroadcastInput{}, map[string]int{}, socketHere, true},
		{"declined/filters", false, true, filtered, map[string]int{}, listenerwire.SessionsQuery{Dir: "/work", Title: "example", IncludeUnresponsive: true, OmitUntitled: true, ExcludeIDs: []string{sessionA}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t)
			if tc.socket {
				r.WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			} else {
				r.UnderOhMyPi(sessionA)
			}
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"}]`})
			config := r.Config()
			config.PreviewWithoutRead = tc.without
			preview, err := openConfig(t, config).PreviewBroadcast(t.Context(), tc.in)
			if err != nil {
				t.Fatalf("PreviewBroadcast: %v", err)
			}
			wantRoutes(t, r, tc.want)
			if !reflect.DeepEqual(preview.Query, tc.query) {
				t.Errorf("query %+v; want %+v", preview.Query, tc.query)
			}
			if preview.SocketSessionExcluded != tc.socketExcluded {
				t.Errorf("SocketSessionExcluded %t; want %t", preview.SocketSessionExcluded, tc.socketExcluded)
			}
			if r.Socket != nil && len(r.Socket.Effects()) != 0 {
				t.Errorf("%d stored effects at the socket; want none", len(r.Socket.Effects()))
			}
			if tc.without {
				if preview.Sessions != nil {
					t.Errorf("sessions %+v; want none from a preview that reads nothing", *preview.Sessions)
				}
				wantNoTrade(t, r)
				return
			}
			if preview.Sessions == nil || len(preview.Sessions.Items) != 1 || preview.Sessions.Items[0].SessionID != sessionB || preview.Sessions.Total != 1 {
				t.Fatalf("sessions %+v; want the listener's one session B", preview.Sessions)
			}
			if got := r.Requests("/v1/sessions")[0].Query; !maps.EqualFunc(got, preview.Query.Values(), slices.Equal[[]string]) {
				t.Errorf("the read's query %v; want the preview's %v", got, preview.Query.Values())
			}
			wantTradesFor(t, r, sessionA)
		})
	}
	for _, without := range []bool{false, true} {
		t.Run(fmt.Sprintf("an agent session of unknown identity/declined %t", without), func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t)
			r.Processes = agentsessiontest.UnderOhMyPi
			r.Env["AGENT_SECRETS_SESSION"] = sessionC
			config := r.Config()
			config.Detect, config.PreviewWithoutRead = seam.UnknownIdentity, without
			_, err := openConfig(t, config).PreviewBroadcast(t.Context(), envoyops.BroadcastInput{})
			wantOwn(t, err, envoyops.CodeUnknownIdentity)
			wantRoutes(t, r, map[string]int{})
			wantNoTrade(t, r)
		})
	}
}

// A broadcast preview's JSON is {"query"}, the send's query keys and values, with "items" and
// "total" when the preview read the listener and "socket_session_excluded": true when the send
// also leaves out the session that the agent socket names.
func TestABroadcastPreviewsJSONShowsTheQueryAndWhatItRead(t *testing.T) {
	t.Parallel()
	query := listenerwire.SessionsQuery{Machine: "m", Title: "a title", OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{sessionA}}
	const wantQuery = `{"exclude_ids":"` + sessionA + `","machine":"m","subagents":"false","title":"a title","untitled":"false"}`
	read := &listenerclient.SessionsList{Items: []listenerwire.SessionInfo{{SessionID: sessionB}}, Total: 1}
	items, _ := json.Marshal(read.Items)
	for _, tc := range []struct {
		name    string
		preview envoyops.BroadcastPreview
		want    map[string]string
	}{
		{"read", envoyops.BroadcastPreview{Query: query, Sessions: read}, map[string]string{"query": wantQuery, "items": string(items), "total": "1"}},
		{"no read", envoyops.BroadcastPreview{Query: query}, map[string]string{"query": wantQuery}},
		{"no read with a socket", envoyops.BroadcastPreview{Query: query, SocketSessionExcluded: true}, map[string]string{"query": wantQuery, "socket_session_excluded": "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(tc.preview)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(raw, &members); err != nil {
				t.Fatalf("%s: %v; want a JSON object", raw, err)
			}
			got := map[string]string{}
			for key, value := range members {
				got[key] = string(value)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("JSON %s; want the members %v", raw, tc.want)
			}
		})
	}
}
