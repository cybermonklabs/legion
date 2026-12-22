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

// A controller publication sends the registered controller's session to Dispatch at the stored
// revision, as both its status binding and its P0 and settings binding, with no setting to turn
// the second off: Dispatch admits that session's broker credential to those writes only while it
// holds the bindings, so every start publishes them. A project with no registered controller
// sends null for both.
func TestControllerPublicationSendsTheRegisteredSession(t *testing.T) {
	t.Parallel()
	const session = "controller-session"
	pool := isolatedOutboxPool(t)
	read := func(t *testing.T) int64 {
		t.Helper()
		var revision int64
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			_, revision, err = store.ControllerPublication(ctx, tx, "legion")
			return err
		}); err != nil {
			t.Fatalf("read the stored controller publication: %v", err)
		}
		return revision
	}
	publish := func(t *testing.T) dispatch.ProjectControllerPublication {
		t.Helper()
		runner := newOutbox(pool, record.NewStore(), &outboxDispatch{}, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
			"legion", "LEGION", t.TempDir(), "", nil, nil, false, quietLogger())
		var projects []string
		var sent []dispatch.ProjectControllerPublication
		runner.putProjectController = func(_ context.Context, project string, publication dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error) {
			projects = append(projects, project)
			sent = append(sent, publication)
			return dispatch.ProjectControllerRecord{Session: publication.Session, StatusSession: publication.StatusSession, Revision: &publication.Revision}, nil
		}
		if err := runner.publishProjectController(t.Context(), "LEGION"); err != nil {
			t.Fatalf("publish the controller: %v", err)
		}
		if len(sent) != 1 || projects[0] != "LEGION" {
			t.Fatalf("publications %+v to %v, want one of LEGION", sent, projects)
		}
		return sent[0]
	}

	t.Run("no controller", func(t *testing.T) {
		if sent := publish(t); sent.Session != nil || sent.StatusSession != nil || sent.Revision != read(t) {
			t.Fatalf("published %+v, want null session and status_session at revision %d", sent, read(t))
		}
	})
	registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", session)
	t.Run("registered controller", func(t *testing.T) {
		sent := publish(t)
		if sent.Session == nil || *sent.Session != session || sent.StatusSession == nil || *sent.StatusSession != session || sent.Revision != read(t) {
			t.Fatalf("published %+v, want session and status_session %q at revision %d", sent, session, read(t))
		}
	})
}

// The publication every broker daemon now makes binds the registered controller for status writes
// and for P0: it reopens a child under a closed parent and makes its own project's work P0, and a
// session that is not the registered controller still reopens nothing.
func TestTheControllerPublicationLetsTheControllerReopenAndSetP0(t *testing.T) {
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
	runner.putProjectController = client.PutProjectController
	if err := runner.publishProjectController(ctx, project); err != nil {
		t.Fatalf("publish the default controller to scratch Dispatch: %v", err)
	}
	var published dispatch.ProjectControllerRecord
	person(http.MethodGet, "/api/v1/projects/"+project+"/controller", nil, &published)
	if published.Session == nil || *published.Session != session || published.StatusSession == nil || *published.StatusSession != session ||
		published.Revision == nil || *published.Revision <= 0 {
		t.Fatalf("publication returned %+v, want both bindings naming %q at a positive revision", published, session)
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
	patch(session, parent.Key, `{"priority":0}`, http.StatusOK, "")
	person(http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]string{"status": "done"}, nil)
	patch("unregistered-controller", child.Key, `{"status":"todo"}`, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	patch(session, child.Key, `{"status":"todo"}`, http.StatusOK, "")
	for _, issue := range []struct{ key, want string }{{child.Key, "todo"}, {parent.Key, "in_progress"}} {
		if got := scratchIssueOf(t, board.base, issue.key); got.Status != issue.want {
			t.Fatalf("%s has status %s after reopening the child, want %s", issue.key, got.Status, issue.want)
		}
	}
}
