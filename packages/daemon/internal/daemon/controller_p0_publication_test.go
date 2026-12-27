package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestControllerPublicationSendsTheSessionOnlyUnderControllerP0(t *testing.T) {
	t.Parallel()
	const session = "controller-session"
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", session)
	var revision int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, revision, err = store.ControllerPublication(ctx, tx, "legion")
		return err
	}); err != nil {
		t.Fatalf("read the stored controller publication: %v", err)
	}
	for _, tc := range []struct {
		name string
		on   bool
	}{{"off", false}, {"on", true}} {
		t.Run(tc.name, func(t *testing.T) {
			runner := newOutbox(pool, record.NewStore(), &outboxDispatch{}, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
				"legion", "LEGION", t.TempDir(), "", nil, nil, false, quietLogger())
			runner.controllerP0 = tc.on
			var publications int
			var sent dispatch.ProjectControllerPublication
			runner.putProjectController = func(_ context.Context, project string, publication dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error) {
				if project != "LEGION" {
					t.Fatalf("published to project %s, want LEGION", project)
				}
				publications++
				sent = publication
				return dispatch.ProjectControllerRecord{Session: sent.Session, StatusSession: sent.StatusSession, Revision: &sent.Revision}, nil
			}
			if err := runner.publishProjectController(t.Context(), "LEGION"); err != nil {
				t.Fatalf("publish the controller: %v", err)
			}
			if publications != 1 || sent.Revision != revision {
				t.Fatalf("published %d times with revision %d, want once at revision %d", publications, sent.Revision, revision)
			}
			if sent.StatusSession == nil || *sent.StatusSession != session {
				t.Fatalf("status_session = %v, want %q", sent.StatusSession, session)
			}
			switch got := sent.Session; {
			case tc.on && (got == nil || *got != session):
				t.Fatalf("controller_p0 on published session %v, want %q", got, session)
			case !tc.on && got != nil:
				t.Fatalf("controller_p0 off published session %q, want null", *got)
			}
		})
	}
}
<<<<<<< HEAD

func TestDefaultControllerPublicationLetsTheControllerReopenButNotSetP0(t *testing.T) {
	t.Parallel()
	const project, session = "PUB", "registered-controller"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	person := func(method, path string, body, answer any) {
		t.Helper()
		dispatchCallAs(t, board.base, method, path, body, answer, asPerson)
	}
	person(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Publication proof"}, nil)
	var parent, child scratchIssue
	person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Maintain the release manifest"}, &parent)
	person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Verify the installer checksum", "parent": parent.Key}, &child)
	person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "done"}, nil)
	board.stop()
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	board.start()

	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	broker := sharedScratchBroker()
	identity := broker.withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), project, session)
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	runner := newOutbox(pool, record.NewStore(), client, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
		"pub", project, t.TempDir(), "", nil, nil, false, quietLogger())
	runner.putProjectController, runner.controllerP0 = client.PutProjectController, cfg.ControllerP0
	if err := runner.publishProjectController(ctx, project); err != nil {
		t.Fatalf("publish the default controller to scratch Dispatch: %v", err)
	}
	var published dispatch.ProjectControllerRecord
	person(http.MethodGet, "/api/v1/projects/"+project+"/controller", nil, &published)
	if published.Session != nil || published.Revision == nil || *published.Revision <= 0 {
		t.Fatalf("default publication returned %+v, want a positive revision without a P0 binding", published)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	role := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	patch := func(session, issue, body string, wantStatus int, wantCode string) {
		t.Helper()
		token := broker.mint(session, project, false, keyThumbprint(t, key))
		request, err := http.NewRequestWithContext(ctx, http.MethodPatch, board.base+"/api/v1/issues/"+issue, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := role.Do(request)
		if err != nil {
			t.Fatalf("send the broker-authenticated PATCH: %v", err)
		}
		defer response.Body.Close()
		var answer struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Fatalf("read the PATCH answer: %v", err)
		}
		if response.StatusCode != wantStatus || answer.Code != wantCode {
			t.Fatalf("PATCH %s as %s with %s got %d %s, want %d %s", issue, session, body, response.StatusCode, answer.Code, wantStatus, wantCode)
		}
	}
	patch(session, parent.Key, `{"priority":0}`, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	person(http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]string{"status": "done"}, nil)
	patch("unregistered-controller", child.Key, `{"status":"todo"}`, http.StatusConflict, "ISSUE_CLOSED")
	patch(session, child.Key, `{"status":"todo"}`, http.StatusOK, "")
	for _, issue := range []struct{ key, want string }{{child.Key, "todo"}, {parent.Key, "in_progress"}} {
		if got := scratchIssueOf(t, board.base, issue.key); got.Status != issue.want {
			t.Fatalf("%s has status %s after reopening the child, want %s", issue.key, got.Status, issue.want)
		}
	}
}
||||||| 51a11bc9573c
=======

func TestDefaultControllerPublicationLetsTheControllerReopenButNotSetP0(t *testing.T) {
	t.Parallel()
	const project, session = "PUB", "registered-controller"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	person := func(method, path string, body, answer any) {
		t.Helper()
		dispatchCallAs(t, board.base, method, path, body, answer, asPerson)
	}
	person(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Publication proof"}, nil)
	var parent, child scratchIssue
	person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Maintain the release manifest"}, &parent)
	person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Verify the installer checksum", "parent": parent.Key}, &child)
	person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "done"}, nil)
	board.stop()
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	board.start()

	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	broker := sharedScratchBroker()
	identity := broker.withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), project, session)
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	runner := newOutbox(pool, record.NewStore(), client, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
		"pub", project, t.TempDir(), "", nil, nil, false, quietLogger())
	runner.putProjectController, runner.controllerP0 = client.PutProjectController, cfg.ControllerP0
	if err := runner.publishProjectController(ctx, project); err != nil {
		t.Fatalf("publish the default controller to scratch Dispatch: %v", err)
	}
	var published dispatch.ProjectControllerRecord
	person(http.MethodGet, "/api/v1/projects/"+project+"/controller", nil, &published)
	if published.Session != nil || published.Revision == nil || *published.Revision <= 0 {
		t.Fatalf("default publication returned %+v, want a positive revision without a P0 binding", published)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	role := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	patch := func(session, issue, body string, wantStatus int, wantCode string) {
		t.Helper()
		token := broker.mint(session, project, false, keyThumbprint(t, key))
		request, err := http.NewRequestWithContext(ctx, http.MethodPatch, board.base+"/api/v1/issues/"+issue, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := role.Do(request)
		if err != nil {
			t.Fatalf("send the broker-authenticated PATCH: %v", err)
		}
		defer response.Body.Close()
		var answer struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Fatalf("read the PATCH answer: %v", err)
		}
		if response.StatusCode != wantStatus || answer.Code != wantCode {
			t.Fatalf("PATCH %s as %s with %s got %d %s, want %d %s", issue, session, body, response.StatusCode, answer.Code, wantStatus, wantCode)
		}
	}
	patch(session, parent.Key, `{"priority":0}`, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	person(http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]string{"status": "done"}, nil)
	patch("unregistered-controller", child.Key, `{"status":"todo"}`, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	patch(session, child.Key, `{"status":"todo"}`, http.StatusOK, "")
	for _, issue := range []struct{ key, want string }{{child.Key, "todo"}, {parent.Key, "in_progress"}} {
		if got := scratchIssueOf(t, board.base, issue.key); got.Status != issue.want {
			t.Fatalf("%s has status %s after reopening the child, want %s", issue.key, got.Status, issue.want)
		}
	}
}
>>>>>>> 3cb3e25b5c220036f22fe68ba282f8caece6c965
