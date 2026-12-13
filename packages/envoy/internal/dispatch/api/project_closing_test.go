package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

// TestSwitchRefusedWhileDevboxTokenLive drives the unmounted switch handler under each caller's
// viewer. Only the owner can switch, and the same closing state must survive the broker's count.
func TestSwitchRefusedWhileDevboxTokenLive(t *testing.T) {
	t.Parallel()

	const key, other = "CLOSE", "BACK"
	database := storetest.Open(t)
	var keyRequests, otherRequests, live atomic.Int32
	var unavailable, restartClosing atomic.Bool
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	broker := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerClosingRegressionFence(t, w, r, unavailable.Load()) {
			return
		}
		project := r.URL.Query().Get("project")
		switch project {
		case key:
			keyRequests.Add(1)
		case other:
			otherRequests.Add(1)
		default:
			t.Errorf("broker request named unexpected project %q", project)
		}
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/admin/machine-tokens?project="+project {
			t.Errorf("broker request = %s %s, want GET count of %s", r.Method, r.URL.RequestURI(), project)
		}
		if r.Header.Get("Authorization") != "Bearer "+credentialTestAccountToken {
			t.Error("broker count did not present Dispatch's account bearer")
		}
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if project == key && restartClosing.Swap(false) {
			// Replace both timestamps during the count, keeping the new state old enough for the retry.
			if _, err := database.Pool.Exec(r.Context(), `
				update projects set closing_since = closing_since + interval '1 second',
					closing_seen_at = closing_seen_at + interval '1 second' where key = $1
			`, project); err != nil {
				t.Errorf("restart closing %s during its broker count: %v", project, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		count := live.Load()
		var last *time.Time
		if count > 0 {
			last = &expiry
		}
		WriteJSON(w, http.StatusOK, map[string]any{"project": project, "live_tokens": count, "last_expires_at": last, "counted": "outside", "daemon_listed": false})
	})}}
	broker.Start()
	testcleanup.Add(t, broker.Close)

	confirmers := closingRegressionConfirmers()
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database, agentSecretsURL: broker.URL, closingConfirmers: confirmers})
	createSuggestionProject(t, handler, key)
	createSuggestionProject(t, handler, other)
	by := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}
	member := by
	member.ID = "bob"
	listOnProject(t, database, key, "person", member.ID)
	ctx := t.Context()
	ownerCtx := store.WithViewer(ctx, personViewer(t, database, by.ID))
	switchPrivate := func(ctx context.Context, project string, actor model.Actor) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/api/v1/projects/"+project+"/access", nil)
		response := httptest.NewRecorder()
		served.answerSwitchToPrivate(response, r, project, actor)
		return response
	}
	readClosing := func(project string, wantVisibility string) *time.Time {
		t.Helper()
		var since *time.Time
		var visibility string
		err := database.Pool.QueryRow(ctx, `select closing_since, visibility from projects where key = $1`, project).Scan(&since, &visibility)
		if err != nil || visibility != wantVisibility {
			t.Fatalf("read closing state of %s: visibility %q, error %v; want %q", project, visibility, err, wantVisibility)
		}
		return since
	}
	checkMembership := func(project, person string, closed bool) {
		t.Helper()
		answer, err := access.Answer(ctx, database.Pool, project, person)
		if err != nil || answer.ClosedToDeveloperBoxes != closed {
			t.Fatalf("membership answer for %s on %s = %+v, %v; want closed_to_developer_boxes %t", person, project, answer, err, closed)
		}
		raw, err := json.Marshal(answer)
		if err != nil || !strings.Contains(string(raw), `"closed_to_developer_boxes":`+strconv.FormatBool(closed)) {
			t.Fatalf("membership JSON for %s on %s = %s, %v; want closed_to_developer_boxes %t", person, project, raw, err, closed)
		}
	}

	memberCtx := store.WithViewer(ctx, personViewer(t, database, member.ID))
	expectRefusal(t, "non-owner's switch to private", switchPrivate(memberCtx, key, member), http.StatusForbidden, "PROJECT_OWNER_REQUIRED", "only the project's owner can change its access")
	if first, second := keyRequests.Load(), otherRequests.Load(); first != 0 || second != 0 {
		t.Fatalf("the non-owner's switch sent %d broker count requests for %s and %d for %s, want none", first, key, second, other)
	}
	if since := readClosing(key, model.ProjectPublic); since != nil {
		t.Fatalf("the non-owner's switch started closing %s at %s, want no closing state", key, since)
	}
	checkMembership(key, member.ID, false)

	expectRefusal(t, "first switch "+key, switchPrivate(ownerCtx, key, by), http.StatusConflict, "OUTSIDE_TOKENS_LIVE", key)
	if readClosing(key, model.ProjectPublic) == nil {
		t.Fatal("the first switch did not commit the closing start time")
	}
	checkMembership(key, by.ID, true)
	if _, err := database.Pool.Exec(ctx, `
		update projects set closing_since = statement_timestamp() - interval '62 seconds',
			closing_seen_at = statement_timestamp() - interval '61 seconds' where key = $1
	`, key); err != nil {
		t.Fatalf("age the closing state: %v", err)
	}
	stageClosingRegressionProofs(t, database, key, confirmers)
	live.Store(1)
	expectRefusal(t, "switch with one live token", switchPrivate(ownerCtx, key, by), http.StatusConflict, "OUTSIDE_TOKENS_LIVE", key, "counts 1 live", expiry.Format(time.RFC3339))
	unavailable.Store(true)
	expectRefusal(t, "switch during broker outage", switchPrivate(ownerCtx, key, by), http.StatusServiceUnavailable, "OUTSIDE_TOKENS_UNAVAILABLE", key)
	since := readClosing(key, model.ProjectPublic)
	if since == nil {
		t.Fatal("the broker outage cleared the closing state")
	}
	unavailable.Store(false)
	live.Store(0)
	restartClosing.Store(true)
	expectRefusal(t, "switch after the closing state changed during the broker count", switchPrivate(ownerCtx, key, by), http.StatusConflict, "OUTSIDE_TOKENS_LIVE", "the closing state of "+key+" changed")
	wantRestart := since.Add(time.Second)
	if restarted := readClosing(key, model.ProjectPublic); restarted == nil || !restarted.Equal(wantRestart) {
		t.Fatalf("the refused switch left closing_since for %s at %v, want the restarted closing time %s", key, restarted, wantRestart)
	}
	stageClosingRegressionProofs(t, database, key, confirmers)

	response := switchPrivate(ownerCtx, key, by)
	if response.Code != http.StatusOK {
		t.Fatalf("retry of the restarted closing state with zero live tokens = %d %s, want 200", response.Code, response.Body.String())
	}
	project := decodeBody[model.ProjectAccess](t, response)
	if project.Project != key || project.Visibility != model.ProjectPrivate || project.ClosingSince != nil {
		t.Fatalf("the completed switch did not answer %s as private with no closing state: %+v", key, project)
	}
	if since := readClosing(key, model.ProjectPrivate); since != nil {
		t.Fatalf("the completed switch left closing_since for %s at %s, want null", key, since)
	}
	checkMembership(key, by.ID, true)

	expectRefusal(t, "first switch "+other, switchPrivate(ownerCtx, other, by), http.StatusConflict, "OUTSIDE_TOKENS_LIVE")
	checkMembership(other, by.ID, true)
	if err := access.WriteWithBucket(ownerCtx, deps.Store.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, _, err := access.SetVisibility(ownerCtx, tx, bucket, deps.Events, other, model.ProjectPublic, by)
		return err
	}); err != nil {
		t.Fatalf("set the closing project public: %v", err)
	}
	if readClosing(other, model.ProjectPublic) != nil {
		t.Fatal("setting the project public did not clear its closing state")
	}
	checkMembership(other, by.ID, false)

	// A Slack channel belongs to one closing or private project: a switch of BACK naming a channel
	// CLOSE, now private, names is refused before it starts BACK's closing state, with the
	// shared-channel refusal's own answer, and asks the broker nothing.
	if _, err := database.Pool.Exec(ctx, `update projects set slack_channels = '{C0SHARED001}' where key = any($1)`, []string{key, other}); err != nil {
		t.Fatalf("name one Slack channel on %s and %s: %v", key, other, err)
	}
	asked := otherRequests.Load()
	expectRefusal(t, "switch "+other+" naming "+key+"'s Slack channel", switchPrivate(ownerCtx, other, by), http.StatusConflict, "SLACK_CHANNEL_SHARED", "C0SHARED001")
	if readClosing(other, model.ProjectPublic) != nil {
		t.Fatalf("the refused switch left %s closing", other)
	}
	if second := otherRequests.Load(); second != asked {
		t.Fatalf("the refused switch asked the broker for %s's count: %d requests, want %d as before", other, second, asked)
	}

	// A private project the owner does not see names a channel too: VEILED, which bob owns and
	// lists nobody else. The switch of BACK naming VEILED's channel runs as dispatch_app under the
	// owner's viewer, resolved now that projects are private, which row security hides VEILED from;
	// it is refused all the same, naming no project, and asks the broker nothing.
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility, slack_channels)
		values ('VEILED', 'Veiled', $1, 'private', '{C0HIDDEN01}')`, member.ID); err != nil {
		t.Fatalf("add the private project VEILED: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set slack_channels = '{C0HIDDEN01}' where key = $1`, other); err != nil {
		t.Fatalf("name VEILED's Slack channel on %s: %v", other, err)
	}
	unseen := personViewer(t, database, by.ID)
	if unseen.SeesProject("VEILED") || !unseen.AnyPrivate {
		t.Fatalf("the owner's viewer %+v sees VEILED, or reads no private project", unseen)
	}
	asked = otherRequests.Load()
	expectRefusal(t, "switch "+other+" naming the Slack channel of VEILED, which its owner does not see",
		switchPrivate(store.WithViewer(ctx, unseen), other, by), http.StatusConflict, "SLACK_CHANNEL_SHARED",
		"C0HIDDEN01 is listed by a closing or private project you cannot see")
	if readClosing(other, model.ProjectPublic) != nil {
		t.Fatalf("the refused switch left %s closing", other)
	}
	if second := otherRequests.Load(); second != asked {
		t.Fatalf("the refused switch asked the broker for %s's count: %d requests, want %d as before", other, second, asked)
	}
}
