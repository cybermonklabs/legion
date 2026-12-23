//go:build e2e

package daemon

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("engine-replay", testEngineReplay) }

func testEngineReplay(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.status_changed")
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	for _, target := range []string{"todo", "backlog"} {
		status, answer := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]string{"status": target}, asPerson)
		if status != http.StatusOK {
			t.Fatalf("move %s to %s: HTTP %d: %s", issue, target, status, answer)
		}
	}
	credentials := rankCredentials{t: t}
	token, key, _ := credentials.mintWithKey(ciphertest.Introspection{
		Session: "legion-daemon:LEGION", Scope: "legion-status", Person: "smoke@example.test",
		ProjectScope: "named", Projects: []string{"LEGION"},
	})
	home := t.TempDir()
	tokenFile, keyFile := filepath.Join(home, "token"), filepath.Join(home, "key.pem")
	writeProofFile(t, tokenFile, token+"\n")
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, keyFile, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	read := func(after int64) engineevent.EngineEventsPage {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "bun", "run", "packages/envoy-client/bin/dispatch.ts",
			"engine", "events", "--project", "LEGION", "--after", strconv.FormatInt(after, 10))
		cmd.Dir = r.root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
			"DISPATCH_URL=" + d.base, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=legion-daemon:LEGION",
			"DISPATCH_STATE_DIR=" + home, "DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile}
		answer, err := cmd.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Fatalf("dispatch engine events after %d: %v: %s", after, err, exit.Stderr)
			}
			t.Fatal(err)
		}
		var page engineevent.EngineEventsPage
		if err := json.Unmarshal(answer, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := read(0)
	if len(page.Events) != 2 || page.NextAfter != 2 {
		t.Fatalf("replay = %+v, want two status facts through cursor 2", page)
	}
	if later := read(1); len(later.Events) != 1 || later.NextAfter != 2 || string(later.Events[0]) != string(page.Events[1]) {
		t.Fatalf("replay after cursor 1 did not return only the same second fact: %+v", later)
	}
	r.restartDispatch()
	subject := "notifications.dispatch.engine.LEGION." + issue + ".issue.status_changed"
	for i, raw := range page.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.IssueKey != issue || event.Mode != "a1" || event.RunEpoch != 1 || event.EventSeq != int64(i)+1 {
			t.Fatalf("unexpected status fact: %s", raw)
		}
		observed := tap.await(subject, event.EventID)
		if observed.EventSeq != event.EventSeq || tap.count(subject, event.EventID) != 1 {
			t.Fatalf("restarted outbox did not deliver %s once at sequence %d: %+v", event.EventID, event.EventSeq, observed)
		}
	}
}
