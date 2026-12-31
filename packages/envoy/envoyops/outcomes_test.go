package envoyops_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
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
// a role whose live holder is holder, or that no session holds when holder is empty: POST
// /v1/roles/set takes a free role or one the caller (A) holds, and refuses another holder's with
// the 409 of cmd/listener's role set handler, whose error is store.ErrRoleHeld's text.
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
	if holder == "" || holder == sessionA {
		r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["notifications.role.` + claimed + `"],"updated_at":7,"holder_epoch":3}`})
	} else {
		r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Status: http.StatusConflict, Body: `{"error":"role ` + claimed + ` is held by ` + holder + `","role":"` + claimed + `","holder":"` + holder + `"}`})
	}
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
				if got.Listener == nil || got.Listener.Value.SessionID != sessionA || !slices.Equal(got.Listener.Value.Topics, []string{followed}) || got.Session != nil || got.UpdatedAt != nil {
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
				if !slices.Equal(got.Topics, []agentsocket.Topic{{Topic: followed, Source: "registry"}}) || got.Listener == nil || got.Listener.Value.UpdatedAt != interestUpdate || got.UpdatedAt != nil {
					t.Errorf("result %+v; want the listener's topic with source registry and its record", got)
				}
			}},
		{"ClaimRole", func(ctx context.Context, ops *envoyops.Ops) (any, error) { return ops.ClaimRole(ctx, claimed) }, "listener POST /v1/roles/set",
			func(t *testing.T, r *envoyopstest.Rig, result any) {
				got := result.(envoyops.ClaimResult)
				if got.Listener == nil || got.Listener.Value.HolderEpoch != 3 || got.Session != nil || got.UpdatedAt != nil {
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

// Spec v58 R42 on both outcomes, for a role that another session (B) holds, a free role and, when
// declined, a role the caller (A) holds, with a socket and without one (R41 declined). Its yes
// takes the role through POST /role and reads no holder; declined, the holder is read first, a
// role another session holds is refused with today's text and no write, and the result keeps
// updated_at from the listener's interest record.
func TestClaimRoleUnderEachOutcomeOfR42(t *testing.T) {
	t.Parallel()
	const (
		session  = "socket GET /session"
		holder   = "listener GET /v1/roles/" + claimed
		post     = "socket POST /role"
		interest = "listener GET /v1/interests/" + sessionA
		set      = "listener POST /v1/roles/set"
	)
	for _, tc := range []struct {
		name               string
		socket, socketless bool
		declined           bool
		holder             string
		want               map[string]int
		code               string
	}{
		{"socket/yes/a role B holds", true, false, false, sessionB, map[string]int{session: 1, post: 1}, ""},
		{"socket/yes/a free role", true, false, false, "", map[string]int{session: 1, post: 1}, ""},
		{"socket/declined/a role B holds", true, false, true, sessionB, map[string]int{session: 1, holder: 1}, envoyops.CodeRoleHeld},
		{"socket/declined/a free role", true, false, true, "", map[string]int{session: 2, holder: 1, post: 1, interest: 1}, ""},
		{"socket/declined/a role the caller holds", true, false, true, sessionA, map[string]int{session: 2, holder: 1, post: 1, interest: 1}, ""},
		{"no socket/yes/a role B holds", false, true, false, sessionB, map[string]int{set: 1}, envoyops.CodeRoleHeld},
		{"no socket/yes/a free role", false, true, false, "", map[string]int{set: 1}, ""},
		{"no socket/declined/a role B holds", false, true, true, sessionB, map[string]int{holder: 1}, envoyops.CodeRoleHeld},
		{"no socket/declined/a free role", false, true, true, "", map[string]int{holder: 1, set: 1}, ""},
		{"no socket and R41's yes/declined", false, false, true, sessionB, map[string]int{}, envoyops.CodeNoSocket},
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
			config.SocketlessListener, config.RefuseHeldRole = tc.socketless, tc.declined
			result, err := openConfig(t, config).ClaimRole(t.Context(), claimed)
			defer wantRoutes(t, r, tc.want)
			if tc.code != "" {
				refusal := wantOwn(t, err, tc.code)
				if want := "role " + claimed + " is held by " + sessionB; tc.code == envoyops.CodeRoleHeld && refusal.Detail != want {
					t.Errorf("detail %q; want today's text %q", refusal.Detail, want)
				}
				if r.Socket != nil && len(r.Socket.Effects()) != 0 {
					t.Errorf("%d stored effects at the socket; want none", len(r.Socket.Effects()))
				}
				return
			}
			if err != nil {
				t.Fatalf("ClaimRole: %v", err)
			}
			switch {
			case tc.socket && tc.declined:
				if result.Session == nil || result.Session.Session != sessionA || result.Answer.Role != claimed || result.UpdatedAt == nil || *result.UpdatedAt != interestUpdate {
					t.Errorf("result %+v; want the socket's answer for A and updated_at %d from the interest record", result, interestUpdate)
				}
			case tc.socket:
				if result.Session == nil || result.Session.Session != sessionA || result.Answer.Role != claimed || result.UpdatedAt != nil {
					t.Errorf("result %+v; want the socket's answer for A and no updated_at", result)
				}
			default:
				if result.Listener == nil || result.Listener.Value.HolderEpoch != 3 || result.Session != nil || result.UpdatedAt != nil {
					t.Errorf("result %+v; want the listener's claim answer", result)
				}
			}
		})
	}
}

// Under R42 declined, each result that comes from GET /session keeps updated_at from the listener's
// interest record (Follow and Topics, besides ClaimRole); its yes reads no interest record.
// Unfollow and Inbox give no result from GET /session and read none on either outcome.
func TestAResultFromTheSessionReadKeepsUpdatedAtOnlyWhenR42IsDeclined(t *testing.T) {
	t.Parallel()
	const interest = "listener GET /v1/interests/" + sessionA
	for _, tc := range []struct {
		name    string
		request string
		takes   bool
		run     func(context.Context, *envoyops.Ops) (*int64, error)
	}{
		{"Follow", "socket POST /subscribe", true, func(ctx context.Context, ops *envoyops.Ops) (*int64, error) {
			result, err := ops.Follow(ctx, []string{followed})
			return result.UpdatedAt, err
		}},
		{"Topics", "", true, func(ctx context.Context, ops *envoyops.Ops) (*int64, error) {
			result, err := ops.Topics(ctx)
			return result.UpdatedAt, err
		}},
		{"Unfollow", "socket POST /unsubscribe", false, func(ctx context.Context, ops *envoyops.Ops) (*int64, error) {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{followed}})
			return nil, err
		}},
		{"Inbox", "socket GET /inbox", false, func(ctx context.Context, ops *envoyops.Ops) (*int64, error) {
			_, err := ops.Inbox(ctx, 10)
			return nil, err
		}},
	} {
		for _, declined := range []bool{false, true} {
			name := tc.name + "/yes"
			if declined {
				name = tc.name + "/declined"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
				scriptSocketRoutes(r)
				scriptListenerRoutes(r, "")
				config := r.Config()
				config.RefuseHeldRole = declined
				updated, err := tc.run(t.Context(), openConfig(t, config))
				if err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				want := map[string]int{"socket GET /session": 1}
				if tc.request != "" {
					want[tc.request] = 1
				}
				if declined && tc.takes {
					want[interest] = 1
					if updated == nil || *updated != interestUpdate {
						t.Errorf("updated_at %v; want %d from the interest record", updated, interestUpdate)
					}
				} else if updated != nil {
					t.Errorf("updated_at %d; want none", *updated)
				}
				wantRoutes(t, r, want)
			})
		}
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
