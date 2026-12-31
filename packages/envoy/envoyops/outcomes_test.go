package envoyops_test

import (
	"context"
	"encoding/json"
	"errors"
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

// Spec v96 R42: ClaimRole takes a role whether another session (B) holds it or no session does,
// through the socket's POST /role. It reads no holder first, so it neither reads GET
// /v1/roles/ROLE nor refuses. Without a socket it refuses (R41).
func TestClaimRoleTakesAHeldRole(t *testing.T) {
	t.Parallel()
	const (
		session = "socket GET /session"
		post    = "socket POST /role"
	)
	for _, tc := range []struct {
		name   string
		socket bool
		holder string
		want   map[string]int
	}{
		{"socket/a role B holds", true, sessionB, map[string]int{session: 1, post: 1}},
		{"socket/a free role", true, "", map[string]int{session: 1, post: 1}},
		{"no socket", false, sessionB, map[string]int{}},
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
			result, err := openConfig(t, r.Config()).ClaimRole(t.Context(), claimed)
			defer wantRoutes(t, r, tc.want)
			if !tc.socket {
				wantOwn(t, err, envoyops.CodeNoSocket)
				return
			}
			if err != nil {
				t.Fatalf("ClaimRole: %v", err)
			}
			if result.Session == nil || result.Session.Session != sessionA || result.Answer.Role != claimed {
				t.Errorf("result %+v; want the socket's answer for A", result)
			}
		})
	}
}

// Spec v96 R15: the preview reads the whole matching set from the listener once, with the query
// it returns and no limit, and writes nothing, with a socket and without one, and with the
// filters of the send. In an agent session of unknown identity it refuses before any request.
func TestPreviewBroadcastReadsTheWholeSetOnce(t *testing.T) {
	t.Parallel()
	const (
		session  = "socket GET /session"
		sessions = "listener GET /v1/sessions"
	)
	here := listenerwire.SessionsQuery{Machine: envoyopstest.Machine, OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{sessionA}}
	filtered := envoyops.BroadcastInput{Filter: envoyops.SessionFilter{Dir: "/work", Title: "example", Subagents: true, IncludeUnresponsive: true}, AllMachines: true}
	for _, tc := range []struct {
		name   string
		socket bool
		in     envoyops.BroadcastInput
		want   map[string]int
		query  listenerwire.SessionsQuery
	}{
		{"no socket", false, envoyops.BroadcastInput{}, map[string]int{sessions: 1}, here},
		{"socket", true, envoyops.BroadcastInput{}, map[string]int{session: 1, sessions: 1}, here},
		{"filters", false, filtered, map[string]int{sessions: 1}, listenerwire.SessionsQuery{Dir: "/work", Title: "example", IncludeUnresponsive: true, OmitUntitled: true, ExcludeIDs: []string{sessionA}}},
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
			preview, err := openConfig(t, r.Config()).PreviewBroadcast(t.Context(), tc.in)
			if err != nil {
				t.Fatalf("PreviewBroadcast: %v", err)
			}
			wantRoutes(t, r, tc.want)
			if !reflect.DeepEqual(preview.Query, tc.query) {
				t.Errorf("query %+v; want %+v", preview.Query, tc.query)
			}
			if r.Socket != nil && len(r.Socket.Effects()) != 0 {
				t.Errorf("%d stored effects at the socket; want none", len(r.Socket.Effects()))
			}
			if preview.Sessions == nil || len(preview.Sessions.Items) != 1 || preview.Sessions.Items[0].SessionID != sessionB || preview.Sessions.Total != 1 {
				t.Fatalf("sessions %+v; want the listener's one session B", preview.Sessions)
			}
			if got := r.Requests("/v1/sessions")[0].Query; !maps.EqualFunc(got, preview.Query.Values(), slices.Equal[[]string]) || got.Has("limit") {
				t.Errorf("the read's query %v; want the preview's %v and no limit", got, preview.Query.Values())
			}
			wantTradesFor(t, r, sessionA)
		})
	}
	t.Run("an agent session of unknown identity", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		r.Processes = agentsessiontest.UnderOhMyPi
		r.Env["AGENT_SECRETS_SESSION"] = sessionC
		config := r.Config()
		config.Detect = seam.UnknownIdentity
		_, err := openConfig(t, config).PreviewBroadcast(t.Context(), envoyops.BroadcastInput{})
		wantOwn(t, err, envoyops.CodeUnknownIdentity)
		wantRoutes(t, r, map[string]int{})
		wantNoTrade(t, r)
	})
}

// A broadcast preview's JSON is {"query","items","total"}, query holding the send's query keys and
// values, and {"query"} alone beside a read that failed.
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
		{"a failed read", envoyops.BroadcastPreview{Query: query}, map[string]string{"query": wantQuery}},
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
