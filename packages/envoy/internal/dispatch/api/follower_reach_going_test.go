package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestGoingPlanLookupHidesUnreachableFollowers(t *testing.T) {
	t.Parallel()
	fixture := newFollowerReachFixture(t, false)
	for _, id := range []string{privateFollower, publicFollower, unregisteredFollower} {
		seedExec(t, fixture.database, "stored ask follower", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, fixture.askID, id)
	}
	for _, tc := range []struct {
		name string
		sees []string
		want []string
	}{
		{"owner", []string{"TEST", privateTestProject}, []string{privateFollower, publicFollower}},
		{"restricted", []string{"TEST"}, []string{publicFollower}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := model.Viewer{Person: followerReader, Sees: tc.sees, AnyPrivate: true, Open: true}
			lookup := &planBackend{server: fixture.server, q: fixture.database.Pool, viewer: viewer, visibility: access.VisibilityArgument(viewer)}
			_, err := lookup.read(t.Context(), "ask_followers", fixture.askID)
			var unread *planFollowerRead
			if !errors.As(err, &unread) {
				t.Fatalf("request listener facts for stored ask followers: %v", err)
			}
			var reach planFollowerReach
			if err := fixture.server.pinPlanFollowerReach(t.Context(), &reach, *unread); err != nil {
				t.Fatalf("read listener facts for stored ask followers: %v", err)
			}
			tx, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			lookup.q = tx
			lookup.followerReach = &reach
			body, err := lookup.read(t.Context(), "ask_followers", fixture.askID)
			if err != nil {
				t.Fatalf("read stored ask followers: %v", err)
			}
			var result struct{ Followers []model.AskFollower }
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(result.Followers))
			for _, follower := range result.Followers {
				got = append(got, follower.SessionID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("stored ask follower lookup named %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGoingPlanFollowerReachLeavesTheRunLockAvailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift bool
	}{
		{name: "same followers"},
		{name: "follower row changes", drift: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			released, release := heldUntilReleased(t)
			defer release()
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/legion/agents/sessions/"+publicFollower {
					WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "unknown legion agent " + publicFollower})
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+publicFollower || r.URL.Query().Get("view") != listenerwire.SessionReachView {
					http.NotFound(w, r)
					return
				}
				if requests.Add(1) == 1 {
					entered <- struct{}{}
				}
				select {
				case <-released:
				case <-r.Context().Done():
					return
				}
				WriteJSON(w, http.StatusOK, listenerwire.SessionReach{
					SessionID: publicFollower, Revision: "plan-fixture-revision", Projects: []string{"TEST"},
					Roles: []string{}, Topics: []string{},
				})
			}))
			t.Cleanup(listener.Close)
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: 10 * time.Second})
			issue := createInteractionIssue(t, mux, "TEST", "An ask with a follower", "before")
			first := createChangeableAsk(t, mux, issue.Key).ID
			second := createChangeableAsk(t, mux, issue.Key).ID
			for _, id := range []string{first, second} {
				seedExec(t, db, "store the bound session's follow", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, id, publicFollower)
			}
			run := e4StartRun(t, mux, db, "alice")
			_, request := e4Lease(t, served, run)
			request.Proposal = &agentwire.PlanProposal{Summary: "Review two follows", Changes: []agentwire.PlanChange{
				{Tool: "dispatch_follow", Arguments: json.RawMessage(`{"ask":"` + first + `"}`)},
				{Tool: "dispatch_unfollow", Arguments: json.RawMessage(`{"ask":"` + second + `"}`), Needs: []int{0}},
			}}
			backend := func(ctx context.Context, q queryer, actor model.Actor) (*planBackend, error) {
				b, err := served.goingPlanBackend(ctx, q, actor)
				if err == nil {
					b.lookups.SessionID = publicFollower
				}
				return b, err
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			worker := &AgentListener{s: served}
			result := make(chan e4PlanCallResult, 1)
			go func() {
				answer, refused := worker.planCallWithBackend(ctx, request, backend)
				got := e4PlanCallResult{answer: answer}
				if refused != nil {
					got.err = refused
				}
				result <- got
			}()
			select {
			case <-entered:
			case got := <-result:
				t.Fatalf("plan ended before its listener read: %s, %v", got.answer.Body, got.err)
			case <-ctx.Done():
				t.Fatal("plan did not reach the listener")
			}
			var lockedRun string
			if err := db.Pool.QueryRow(ctx, `select id::text from going_runs where id = $1 and author_login = 'alice'
				for no key update nowait`, run).Scan(&lockedRun); err != nil || lockedRun != run {
				t.Errorf("run lease row while the listener response is paused: locked %q, error %v", lockedRun, err)
			}
			if tc.drift {
				seedExec(t, db, "replace the follower timestamp during the listener read",
					`update ask_followers set since = since + interval '1 second' where ask_id = $1 and session_id = $2`, first, publicFollower)
			}
			release()
			var got e4PlanCallResult
			select {
			case got = <-result:
			case <-ctx.Done():
				t.Fatal("plan did not finish after releasing the listener")
			}
			if tc.drift {
				e4RequirePlanRefusal(t, got.answer, got.err, agentwire.CodeCallRefused, "")
				if n := countRows(t, db, `select count(*) from going_plans where run_id = $1`, run); n != 0 {
					t.Errorf("plan stored across follower drift: %d rows", n)
				}
				return
			}
			var answer agentwire.PlanAnswer
			if got.err != nil || got.answer.Status != http.StatusOK || json.Unmarshal(got.answer.Body, &answer) != nil || len(answer.Rows) != 2 {
				t.Fatalf("plan answer = %d %s, %v", got.answer.Status, got.answer.Body, got.err)
			}
			for i, id := range []string{first, second} {
				if answer.Rows[i].Item != id || string(answer.Rows[i].Now) != `{"following":true}` {
					t.Errorf("plan row %d = %+v, want ask %s with following=true", i, answer.Rows[i], id)
				}
			}
			reads := requests.Load()
			if reads != 1 {
				t.Errorf("listener read the shared follower %d times, want 1", reads)
			}
			replay, refusal := worker.planCallWithBackend(ctx, request, backend)
			if refusal != nil || replay.Status != http.StatusOK || string(replay.Body) != string(got.answer.Body) || requests.Load() != reads {
				t.Errorf("saved plan replay = %d %s, %v, listener reads %d -> %d", replay.Status, replay.Body, refusal, reads, requests.Load())
			}
		})
	}
}
