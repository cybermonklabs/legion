//go:build testhooks

package issuestate_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/platform"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const cliFoldReason = "The receiving issue carries the remaining verification."

func TestDispatchCLIFoldReplay(t *testing.T) {
	t.Parallel()
	t.Run("requires the original sequence", func(t *testing.T) {
		t.Parallel()
		fixture := newIssueFoldCLI(t)
		fixture.requireCloseCount(t, 0)
		before := issuestatetest.ChildStatusSnapshotOf(t, fixture.rig, fixture.child)

		run, patches := fixture.fold(t, 0, false)
		closed := fixture.close.Events(t, "issue.closed")
		if run.Code == 0 || len(patches) != 0 || closed != 0 {
			t.Fatalf("fold without --expected-sequence sent %d PATCH requests and persisted %d issue.closed events: %s; want refusal before PATCH", len(patches), closed, run)
		}
		output := strings.ToLower(run.Stdout + run.Stderr)
		if !strings.Contains(output, "--expected-sequence") || !strings.Contains(output, "last_seq") || !strings.Contains(output, "same") {
			t.Fatalf("fold without --expected-sequence: %s; want instructions to take last_seq from the child's read and reuse the same sequence on a retry", run)
		}
		issuestatetest.RequireChildStatusUnchanged(t, fixture.rig, before, fixture.child)
	})

	t.Run("lost reply and stale replay", func(t *testing.T) {
		t.Parallel()
		fixture := newIssueFoldCLI(t)
		fixture.requireCloseCount(t, 0)
		sequence := apitest.IssueLastSeq(t, fixture.rig.Database, fixture.child)

		first, dropped := fixture.fold(t, sequence, true)
		if len(dropped) == 0 || dropped[0].status != http.StatusOK || first.Code == 0 {
			t.Fatalf("lose the successful fold reply: real PATCH responses %+v, CLI %s", dropped, first)
		}
		t.Logf("withheld %d PATCH replies after the first real PATCH answered %d; the CLI exited %d", len(dropped), dropped[0].status, first.Code)
		fixture.requireCloseCount(t, 1)
		fixture.requireFoldMark(t, sequence)
		fixture.ExpireKey(t, dropped[0].key)
		closed := issuestatetest.ChildStatusSnapshotOf(t, fixture.rig, fixture.child)

		retry, replay := fixture.fold(t, sequence, false)
		if retry.Code != 0 || len(replay) != 1 || replay[0].status != http.StatusOK {
			t.Fatalf("repeat the same fold after its reply was lost: real PATCH responses %+v, CLI %s", replay, retry)
		}
		fixture.requireCloseCount(t, 1)
		issuestatetest.RequireChildStatusUnchanged(t, fixture.rig, closed, fixture.child)

		testserver.SetChildStatusAsPerson(t, fixture.rig, fixture.child, "testing")
		freshSequence := apitest.IssueLastSeq(t, fixture.rig.Database, fixture.child)
		if freshSequence <= sequence {
			t.Fatalf("reopened sequence %d must be newer than original %d", freshSequence, sequence)
		}
		refold, written := fixture.fold(t, freshSequence, false)
		if refold.Code != 0 || len(written) != 1 || written[0].status != http.StatusOK {
			t.Fatalf("repeat the fold with the reopened issue's sequence: real PATCH responses %+v, CLI %s", written, refold)
		}
		fixture.requireCloseCount(t, 2)
		fixture.requireFoldMark(t, freshSequence)
		refolded := issuestatetest.ChildStatusSnapshotOf(t, fixture.rig, fixture.child)
		fixture.ExpireKey(t, replay[0].key)

		stale, refused := fixture.fold(t, sequence, false)
		if stale.Code == 0 || !strings.Contains(stale.Stdout+stale.Stderr, "ISSUE_CHANGED") || len(refused) != 1 || refused[0].status != http.StatusConflict {
			t.Fatalf("repeat the original command after the identical refold: real PATCH responses %+v, CLI %s; want 409 ISSUE_CHANGED", refused, stale)
		}
		var answer apitest.RefusalAnswer
		if err := json.Unmarshal([]byte(refused[0].body), &answer); err != nil || answer.Code != "ISSUE_CHANGED" {
			t.Fatalf("stale PATCH answered 409 %q; want ISSUE_CHANGED", refused[0].body)
		}
		fixture.requireCloseCount(t, 2)
		issuestatetest.RequireChildStatusUnchanged(t, fixture.rig, refolded, fixture.child)
	})
}

type issueFoldCLI struct {
	rig           *testserver.LegionStatusRig
	server        *httptest.Server
	child, target string
	home          string
	credentialEnv []string
	close         testserver.CloseRig
	mu            sync.Mutex
	dropReplies   bool
	patches       []cliFoldPatch
}

type cliFoldPatch struct {
	key    string
	status int
	body   string
}

func newIssueFoldCLI(t *testing.T) *issueFoldCLI {
	t.Helper()
	fixture := &issueFoldCLI{home: t.TempDir()}
	fixture.server = httptest.NewUnstartedServer(http.HandlerFunc(fixture.Serve))
	t.Cleanup(fixture.server.Close)
	origin := "http://" + fixture.server.Listener.Addr().String()
	rig := testserver.ChildStatusRigOn(t, testserver.TestServerOptions{ServedOrigins: []string{origin}})
	fixture.rig = rig
	parent := issuestatetest.NewFoldParentAtTesting(t, rig, apitest.ChildStatusArchitect)
	fixture.child = rig.Issue(t, nil, parent, "testing")
	fixture.target = rig.Issue(t, nil, "", "in_progress")
	fixture.close = testserver.CloseRig{RouteTour: &testserver.RouteTour{Database: rig.Database, Served: rig.Served}, Issue: fixture.child}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the CLI proof key: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	token := "token." + caller.JKT()
	answer := apitest.LiveNamedToken(caller.JKT())
	answer.Session = apitest.ChildStatusArchitect
	rig.Broker.Says(token, answer)
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("encode the CLI proof key: %v", err)
	}
	keyFile := filepath.Join(fixture.home, "key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o600); err != nil {
		t.Fatalf("write the CLI proof key: %v", err)
	}
	fixture.credentialEnv = []string{
		"DISPATCH_BROKER_TOKEN_FILE=" + apitest.AccountTokenFile(t, token),
		"DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile,
	}
	fixture.server.Start()
	return fixture
}

func (f *issueFoldCLI) Serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPatch || r.URL.Path != "/api/v2/issues/"+f.child {
		f.rig.Handler.ServeHTTP(w, r)
		return
	}
	key := r.Header.Get(contracts.IdempotencyKeyHeader)
	response := httptest.NewRecorder()
	f.rig.Handler.ServeHTTP(response, r)
	f.mu.Lock()
	f.patches = append(f.patches, cliFoldPatch{key: key, status: response.Code, body: response.Body.String()})
	drop := f.dropReplies && f.patches[0].status == http.StatusOK
	f.mu.Unlock()
	if drop {
		panic(http.ErrAbortHandler)
	}
	for name, values := range response.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(response.Code)
	_, _ = w.Write(response.Body.Bytes())
}

func (f *issueFoldCLI) fold(t *testing.T, sequence int, dropReplies bool) (apitest.CliRun, []cliFoldPatch) {
	t.Helper()
	f.mu.Lock()
	f.dropReplies, f.patches = dropReplies, nil
	f.mu.Unlock()
	args := []string{"issue-update", "--issue", f.child, "--status", "done", "--folded-into", f.target, "--reason", cliFoldReason}
	if sequence != 0 {
		args = append(args, "--expected-sequence", strconv.Itoa(sequence))
	}
	run := apitest.RunDispatchCLIWithCredential(t, f.server.URL, apitest.ChildStatusArchitect, f.home, f.credentialEnv, args...)
	f.mu.Lock()
	defer f.mu.Unlock()
	return run, f.patches
}

func (f *issueFoldCLI) requireCloseCount(t *testing.T, wantEvents int) {
	t.Helper()
	events, requests := f.close.Events(t, "issue.closed"), f.close.CloseRecords(t)
	if events != wantEvents || requests != 0 {
		t.Fatalf("%s has %d issue.closed events and %d verified close requests; want %d events and no verified close requests", f.child, events, requests, wantEvents)
	}
	t.Logf("%s has %d issue.closed events and %d verified close requests", f.child, events, requests)
}

func (f *issueFoldCLI) requireFoldMark(t *testing.T, sequence int) {
	t.Helper()
	payload := apitest.NewestEventPayload[struct {
		Close model.IssueCloseMark `json:"close"`
	}](t, f.rig.Database, "issue.closed", f.child)
	mark := payload.Close
	if mark.Disposition != model.IssueCloseCancelled || mark.FoldedInto != f.target || mark.Reason != cliFoldReason ||
		mark.ExpectedSeq != int64(sequence) || mark.RequestID != nil || mark.Actor.Kind != "session" ||
		mark.Actor.ID != apitest.ChildStatusArchitect || !mark.Actor.Proven {
		t.Fatalf("stored fold %+v; want cancellation into %s with original sequence %d, the supplied reason and the proven architect", mark, f.target, sequence)
	}
}

func (f *issueFoldCLI) ExpireKey(t *testing.T, key string) {
	t.Helper()
	if key == "" {
		t.Fatal("the CLI PATCH reached Dispatch without an Idempotency-Key")
	}
	pool := f.rig.Database.Pool
	changed, err := pool.Exec(t.Context(), `update request_keys set created_at = now() - make_interval(secs => $2) - interval '1 minute' where idempotency_key = $1`, key, contracts.IdempotencyKeyTTL.Seconds())
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("age the real request key %s: %v, %v; want one row", key, changed, err)
	}
	if err := platform.SweepRequestKeysForTest(t.Context(), pool); err != nil {
		t.Fatalf("sweep the expired request key %s: %v", key, err)
	}
	var retained int
	if err := pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("expired request key %s still has %d rows: %v", key, retained, err)
	}
}
