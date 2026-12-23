package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestFollowerMentionReachUsesTheRecordedWriter(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	const (
		privateRoleTarget    = "role:" + privateFollowerRole
		privateSessionTarget = "session:" + privateFollower
		publicSessionTarget  = "session:" + publicFollower
		privateAlias         = "reviewer-alias"
		privateController    = "legion-privdaemon-controller"
	)
	capabilities := []string{"steer"}
	private := fakeSession{capabilities: capabilities}
	public := fakeSession{capabilities: capabilities}
	listener := newQueueingListener(t, map[string]fakeSession{privateFollower: private, publicFollower: public})
	behind, err := url.Parse(listener.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	privateRow, publicRow := liveRow(privateFollower, private), liveRow(publicFollower, public)
	privateRow["roles"] = []string{privateFollowerRole}
	var registryUnavailable, registryChecked atomic.Bool
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{privateRow, publicRow})
		case r.Method == http.MethodGet && (r.URL.Path == "/v1/roles/"+privateFollowerRole ||
			r.URL.Path == "/v1/roles/"+privateAlias || r.URL.Path == "/v1/roles/"+privateController):
			_ = json.NewEncoder(w).Encode(listenerwire.RoleHolder{Role: r.URL.Path[len("/v1/roles/"):], Holder: privateFollower, Capabilities: capabilities})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/legion/agents/sessions/"+publicFollower:
			if registryUnavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				registryChecked.Store(true)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "unknown legion agent " + publicFollower})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/legion/agents/sessions/"+privateFollower:
			_ = json.NewEncoder(w).Encode(listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{RoleToken: privateFollowerRole}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			t.Errorf("a mention of the live holder tried to publish on a role topic")
			w.WriteHeader(http.StatusNotFound)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, front.Close)
	testClock := clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(f.clockOffset.Load())) })
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{store: f.database, envoyURL: front.URL, clock: testClock})
	path := "/api/v1/issues/TEST-1/comments"
	body := map[string]any{
		"body": "Please investigate.",
		"mentions": []map[string]string{
			{"target": privateRoleTarget}, {"target": privateSessionTarget}, {"target": publicSessionTarget},
		},
	}

	// The same two private targets deliver for an authorized writer. A lookup failure or
	// blanket suppression of private targets cannot satisfy the restricted writer's checks.
	ownerComment := decodeMentionedComment(t, keyedRequest(t, handler, http.MethodPost, path, body, followerOwner, "mention-owner"))
	if attempts := settledCommentDeliveries(t, f.database, ownerComment.ID); len(attempts) != 3 || !allSent(attempts) {
		t.Fatalf("authorized writer's attempts = %+v; want all three sent", attempts)
	}
	if got := len(listener.sentTo(privateFollower)); got != 2 {
		t.Fatalf("authorized writer's private sends = %d; want 2 (session and role)", got)
	}

	for _, road := range []string{"create", "keyed-replay", "delivery-sweep", "explicit-retry-by-private-owner"} {
		t.Run(road, func(t *testing.T) {
			privateBefore, publicBefore := len(listener.sentTo(privateFollower)), len(listener.sentTo(publicFollower))
			key := "mention-reader-" + road
			comment := decodeMentionedComment(t, keyedRequest(t, handler, http.MethodPost, path, body, followerReader, key))
			settledCommentDeliveries(t, f.database, comment.ID)
			attemptNumber := 1
			if road != "create" {
				privateBefore, publicBefore = len(listener.sentTo(privateFollower)), len(listener.sentTo(publicFollower))
			}
			switch road {
			case "keyed-replay", "delivery-sweep":
				// Stage attempts a previous process could have left before checking reach.
				// Replay takes already-pinned attempts; the sweep must also check a role it resolves now.
				seedExec(t, f.database, "owed mention attempts", `update comment_deliveries
					set state = 'pending', claimed_at = null, error = null, resolve_error = null, envelope_id = null,
					    created_at = now() - interval '2 minutes',
					    session_id = case when target = $2 then $3 when $4 then $5 end
					where comment_id = $1`, comment.ID, publicSessionTarget, publicFollower, road == "keyed-replay", privateFollower)
				strandIntentsOf(t, f.database, comment.ID)
				if road == "keyed-replay" {
					repeat := keyedRequest(t, handler, http.MethodPost, path, body, followerReader, key)
					if got := decodeMentionedComment(t, repeat); got.ID != comment.ID || !replayed(repeat) {
						t.Fatalf("repeat returned comment %s; want keyed replay of %s", got.ID, comment.ID)
					}
				}
			case "explicit-retry-by-private-owner":
				attemptNumber = 2
				for _, target := range []string{privateRoleTarget, privateSessionTarget, publicSessionTarget} {
					retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
						map[string]string{"delivery": "steer", "target": target}, followerOwner)
					if retry.Code != http.StatusCreated {
						t.Fatalf("retry %s: %d %s", target, retry.Code, retry.Body.String())
					}
				}
			}

			var targets []string
			for _, attempt := range settledCommentDeliveries(t, f.database, comment.ID) {
				if attempt.Attempt != attemptNumber {
					continue
				}
				targets = append(targets, attempt.Target)
				if attempt.Target == publicSessionTarget {
					if attempt.State != "sent" || deref(attempt.SessionID) != publicFollower {
						t.Errorf("reachable mention of %s settled %q to %q; want sent to %s", attempt.Target, attempt.State, deref(attempt.SessionID), publicFollower)
					}
				} else if attempt.State != "failed" || attempt.EnvelopeID != nil || deref(attempt.Error) == "" {
					t.Errorf("denied mention of %s settled %q with envelope %v and error %q; want failed without an envelope", attempt.Target, attempt.State, attempt.EnvelopeID, deref(attempt.Error))
				}
			}
			if want := []string{privateRoleTarget, privateSessionTarget, publicSessionTarget}; !slices.Equal(targets, want) {
				t.Errorf("targets with attempt %d = %v; want %v", attemptNumber, targets, want)
			}
			if private, public := len(listener.sentTo(privateFollower))-privateBefore, len(listener.sentTo(publicFollower))-publicBefore; private != 0 || public != 1 {
				t.Errorf("listener took %d private sends and %d public sends; want zero private and one public", private, public)
			}
		})
	}

	t.Run("checks the holder independently of the role name", func(t *testing.T) {
		before := len(listener.sentTo(privateFollower))
		for _, row := range []struct{ writer, want string }{
			{followerReader, "failed"},
			{followerOwner, "sent"},
		} {
			comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"body": "Please review.", "mentions": []map[string]string{{"target": "role:" + privateAlias}},
			}, row.writer))
			attempts := settledCommentDeliveries(t, f.database, comment.ID)
			if len(attempts) != 1 || attempts[0].State != row.want {
				t.Errorf("%s's mention of the role alias: %+v; want one %s attempt", row.writer, attempts, row.want)
			}
		}
		if got := len(listener.sentTo(privateFollower)) - before; got != 1 {
			t.Errorf("role alias gave its holder %d copies; want only the authorized writer's", got)
		}
	})

	t.Run("authorization outage stays pending and retries", func(t *testing.T) {
		before := len(listener.sentTo(publicFollower))
		registryUnavailable.Store(true)
		defer registryUnavailable.Store(false)
		comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "Please review.", "mentions": []map[string]string{{"target": publicSessionTarget}},
		}, followerReader))
		relayBesideOnce(t, f.database)
		waitUntil(t, "the mention checked the recipient's registry record", registryChecked.Load)
		attempts := waitForCommentDeliveries(t, f.database, comment.ID, "one mention attempt", func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 1
		})
		if attempts[0].State != "pending" || attempts[0].EnvelopeID != nil || len(listener.sentTo(publicFollower)) != before {
			t.Fatalf("attempt during authorization outage: %+v; want pending without a send", attempts[0])
		}
		registryUnavailable.Store(false)
		attempts = settledCommentDeliveries(t, f.database, comment.ID)
		if len(attempts) != 1 || attempts[0].State != "sent" || attempts[0].EnvelopeID == nil {
			t.Errorf("attempts after authorization recovered: %+v; want original attempt sent", attempts)
		}
		if got := len(listener.sentTo(publicFollower)) - before; got != 1 {
			t.Errorf("listener took %d sends after authorization recovered; want one", got)
		}
	})

	t.Run("sweep-keeps-the-comments-own-project", func(t *testing.T) {
		ctx := t.Context()
		by := model.Actor{Kind: "user", ID: followerOwner}
		tx, err := f.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, privateTestProject, access.PrincipalPerson, followerReader, by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// This writer could write on the private issue when the comment was made. Once
		// their grant is gone, reach to the comment's own project still follows the owner.
		privatePath := "/api/v1/issues/" + privateTestProject + "-1/comments"
		comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, privatePath, map[string]any{
			"body":     "Please review.",
			"mentions": []map[string]string{{"target": privateRoleTarget}},
		}, followerReader))
		if attempts := settledCommentDeliveries(t, f.database, comment.ID); len(attempts) != 1 || !allSent(attempts) {
			t.Fatalf("private comment attempts before access was removed = %+v; want one sent", attempts)
		}
		tx, err = f.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := access.RemovePrincipal(ctx, tx, deps.Events, privateTestProject, access.PrincipalPerson, followerReader, by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		viewer, err := access.RecordedViewer(ctx, f.database.Pool, model.Actor{Kind: "user", ID: followerReader})
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(viewer.Sees, privateTestProject) {
			t.Fatalf("the recorded writer still sees %s after losing access", privateTestProject)
		}
		before := len(listener.sentTo(privateFollower))
		seedExec(t, f.database, "owed mention on private issue", `update comment_deliveries
			set state = 'pending', claimed_at = null, envelope_id = null, created_at = now() - interval '2 minutes'
			where comment_id = $1`, comment.ID)
		strandIntentsOf(t, f.database, comment.ID)
		if attempts := settledCommentDeliveries(t, f.database, comment.ID); len(attempts) != 1 || !allSent(attempts) {
			t.Errorf("private comment attempts after the sweep = %+v; want one sent", attempts)
		}
		if got := len(listener.sentTo(privateFollower)) - before; got != 1 {
			t.Errorf("sweep sent %d mentions on the private issue; want 1", got)
		}
	})

	t.Run("a mention addressed to the controller still delivers", func(t *testing.T) {
		if _, err := legion.PutSettings(t.Context(), f.database.Pool, privateTestProject, "http://localhost/state", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatal(err)
		}
		seedExec(t, f.database, "controller project name", `insert into legion_observations (project, issue_key, field, value)
			values ($1, $2, $3, '{"project":"privdaemon"}')`, privateTestProject, legion.AdmissionKey, legion.FieldSettings)
		f.clockOffset.Add(int64(6 * time.Second))
		before := len(listener.sentTo(privateFollower))
		comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "Please investigate.", "mentions": []map[string]string{
				{"target": "role:" + privateController}, {"target": privateSessionTarget}, {"target": privateRoleTarget},
			},
		}, followerReader))
		attempts := settledCommentDeliveries(t, f.database, comment.ID)
		states := make(map[string]string, len(attempts))
		for _, attempt := range attempts {
			states[attempt.Target] = attempt.State
		}
		if len(attempts) != 3 || states[privateRoleTarget] != "failed" ||
			states["role:"+privateController] != "sent" || states[privateSessionTarget] != "sent" {
			t.Errorf("attempts = %+v; want only the mentions addressed to the controller to deliver", attempts)
		}
		if got := len(listener.sentTo(privateFollower)) - before; got != 2 {
			t.Errorf("controller took %d copies; want two (its configured role and its session)", got)
		}
	})
}

func TestFollowerStoppedMentionChecksReachBeforeDeliveryResolution(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	post := func(writer string) string {
		t.Helper()
		r := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments", map[string]any{
			"body":     "Please check this when you return.",
			"mentions": []map[string]string{{"target": "session:" + stoppedFollower}},
		}, writer)
		return decodeMentionedComment(t, r).ID
	}
	control := settledCommentDeliveries(t, f.database, post(followerOwner))
	if len(control) != 1 || control[0].State != "queued" ||
		deref(control[0].SessionID) != stoppedFollower || control[0].EnvelopeID == nil {
		t.Fatalf("authorized writer's stopped mention = %+v; want one queued envelope", control)
	}
	before := f.stoppedResolutions.Load()
	if before == 0 || len(f.listener.sentTo(stoppedFollower)) != 1 {
		t.Fatalf("authorized writer resolved %d times and sent %d copies; want a resolution and one copy",
			before, len(f.listener.sentTo(stoppedFollower)))
	}

	denied := settledCommentDeliveries(t, f.database, post(followerReader))
	if len(denied) != 1 || denied[0].State != "failed" || denied[0].EnvelopeID != nil || deref(denied[0].Error) == "" {
		t.Errorf("restricted writer's stopped mention = %+v; want one failed attempt without an envelope", denied)
	}
	if got := f.stoppedResolutions.Load() - before; got != 0 {
		t.Errorf("the denied mention was resolved %d times; want no delivery resolution", got)
	}
	if got := len(f.listener.sentTo(stoppedFollower)); got != 1 {
		t.Errorf("the restricted writer added %d copies to the stopped session; want none", got-1)
	}
}
