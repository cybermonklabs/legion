//go:build linux

package main

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
)

// TestTesterStockGHAcrossGrantEnd runs the stock gh CLI (GH_TESTER_BIN) through a real
// `agent-secrets github-session` socket: once before the grant's half-life, once after it, and
// once after the successor's end with nothing in between. It logs the grant requests the broker
// received after each call.
func TestTesterStockGHAcrossGrantEnd(t *testing.T) {
	gh := os.Getenv("GH_TESTER_BIN")
	if gh == "" {
		t.Fatal("set GH_TESTER_BIN to a stock gh binary")
	}
	t.Run("active across two grants", func(t *testing.T) {
		t.Parallel()
		stand, ledger, dir, exited, stop, diagnostics := startTesterSession(t, 6*time.Second)
		first := ledger.released(0)
		testerGH(t, gh, dir, stand, ledger, "before-half-life", true)
		sleepUntil(first.pastHalfLife())
		testerGH(t, gh, dir, stand, ledger, "after-half-life", true)
		ledger.waitReleases(t, 2)
		second := ledger.released(1)
		sleepUntil(second.expires.Add(500 * time.Millisecond))
		select {
		case <-exited:
			t.Fatalf("the session exited across the grant end: %s", diagnostics)
		default:
		}
		testerGH(t, gh, dir, stand, ledger, "after-successor-end", true)
		if seen := ledger.counts(stand); seen.fresh != 2 || seen.replacing != 1 || seen.releases != 3 {
			t.Errorf("fresh=%d replacing=%d releases=%d; want 2, 1, 3", seen.fresh, seen.replacing, seen.releases)
		}
		_ = stop.Close()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatal("the session did not stop")
		}
	})
	t.Run("revoked before half-life then idle across the end", func(t *testing.T) {
		t.Parallel()
		stand, ledger, dir, exited, stop, diagnostics := startTesterSession(t, 6*time.Second)
		first := ledger.released(0)
		testerGH(t, gh, dir, stand, ledger, "before-revoke", true)
		signer := ledger.signer
		c := newClient(cipheraddr.New(stand.rig.URL))
		if _, err := c.doProof(t.Context(), signer, "POST", "/v1/grants/"+first.grant+"/revoke", []byte(`{"session_id":"receiver-test-session"}`)); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		sleepUntil(first.expires.Add(500 * time.Millisecond))
		running := true
		select {
		case <-exited:
			running = false
		default:
		}
		t.Logf("TESTER-E1-SURFACE revoked-idle running_after_end=%t diagnostics=%q", running, diagnostics.String())
		if running {
			testerGH(t, gh, dir, stand, ledger, "after-end-of-revoked-grant", false)
		}
		_ = stop.Close()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatal("the session did not stop")
		}
	})
	t.Run("operator revoke with its withhold before half-life then idle across the end", func(t *testing.T) {
		t.Parallel()
		// An operator's revoke (RevokeByApprover) ends the grant and withholds the names it got
		// automatically from the session. This writes both: the session's own revoke and the
		// withheld_secrets row the operator's withhold writes.
		stand, ledger, dir, exited, stop, diagnostics := startTesterSession(t, 6*time.Second)
		first := ledger.released(0)
		testerGH(t, gh, dir, stand, ledger, "before-operator-revoke", true)
		signer := ledger.signer
		c := newClient(cipheraddr.New(stand.rig.URL))
		if _, err := c.doProof(t.Context(), signer, "POST", "/v1/grants/"+first.grant+"/revoke", []byte(`{"session_id":"receiver-test-session"}`)); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if _, err := stand.rig.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1, $2)`, signer.enrollmentID, pilotReadProfile); err != nil {
			t.Fatalf("withhold %s: %v", pilotReadProfile, err)
		}
		sleepUntil(first.expires.Add(500 * time.Millisecond))
		testerGH(t, gh, dir, stand, ledger, "after-end-of-operator-revoked-grant", false)
		running := true
		select {
		case <-exited:
			running = false
		case <-time.After(3 * time.Second):
		}
		t.Logf("TESTER-E1-WITHHELD running_3s_after=%t diagnostics=%q", running, diagnostics.String())
		if running {
			t.Errorf("the session still runs after its first request past the end of a grant its operator revoked and withheld")
			_ = stop.Close()
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("the session did not stop")
			}
		}
	})
	t.Run("successor refused because the broker ended the grant first", func(t *testing.T) {
		t.Parallel()
		// The broker ends the replaced grant as the successor request reaches it, as a broker
		// whose clock runs ahead of the session's does in the last moments of the grant.
		hold := func(rig *ciphertest.Rig, r *http.Request, replaces string) {
			if replaces == "" {
				return
			}
			if _, err := rig.Store.Pool.Exec(r.Context(), `update grants set expires_at = now() - interval '1 second' where id = $1`, replaces); err != nil {
				t.Errorf("end the replaced grant: %v", err)
			}
		}
		stand, ledger, dir, exited, stop, diagnostics := startTesterSessionHold(t, 6*time.Second, hold)
		first := ledger.released(0)
		testerGH(t, gh, dir, stand, ledger, "before-half-life", true)
		sleepUntil(first.pastHalfLife())
		testerGH(t, gh, dir, stand, ledger, "after-half-life-broker-ended", false)
		running := true
		select {
		case <-exited:
			running = false
		case <-time.After(3 * time.Second):
		}
		t.Logf("TESTER-E1-SKEW running_3s_after_successor=%t diagnostics=%q", running, diagnostics.String())
		if running {
			sleepUntil(first.expires.Add(500 * time.Millisecond))
			testerGH(t, gh, dir, stand, ledger, "after-end-broker-ended", false)
			_ = stop.Close()
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("the session did not stop")
			}
		}
	})
}

// testerLedger is a githubSessionLedger with the signer of the session it watches.
type testerLedger struct {
	*githubSessionLedger
	signer *fileSigner
}

// startTesterSession starts a broker whose releases end each grant life after the release and a
// session against it, and answers the runtime directory, a channel closed when the session exits,
// the session's stdin closer and its diagnostics.
func startTesterSession(t *testing.T, life time.Duration) (*githubSessionStand, testerLedger, string, chan struct{}, *os.File, interface{ String() string }) {
	t.Helper()
	return startTesterSessionHold(t, life, nil)
}

// startTesterSessionHold is startTesterSession with hold run on each grant request, given the
// broker's rig, before the broker handles it.
func startTesterSessionHold(t *testing.T, life time.Duration, hold func(*ciphertest.Rig, *http.Request, string)) (*githubSessionStand, testerLedger, string, chan struct{}, *os.File, interface{ String() string }) {
	t.Helper()
	ledger := &githubSessionLedger{t: t, life: life}
	if hold != nil {
		ledger.hold = func(r *http.Request, replaces string) { hold(ledger.rig.Load(), r, replaces) }
	}
	stand := newGitHubSessionStand(t, ledger.observe)
	ledger.rig.Store(stand.rig)
	id, key := stand.rig.NewSession(t, stand.rig.Operator)
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, stand.rig.URL, writeKeyDir(t, key, id), dir, pilotReadProfile, "SSL_CERT_FILE="+stand.ca)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	return stand, testerLedger{githubSessionLedger: ledger, signer: &fileSigner{key: key, enrollmentID: id}}, dir, exited, stop, diagnostics
}

// testerGH runs `gh api repos/example-org/example-repo` with dir as its configuration, and logs
// the outcome and the ledger's counts after it.
func testerGH(t *testing.T, gh, dir string, stand *githubSessionStand, ledger testerLedger, what string, want bool) {
	t.Helper()
	c := exec.CommandContext(t.Context(), gh, "api", strings.TrimPrefix(pilotPath, "/"))
	c.Dir = dir
	c.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GH_CONFIG_DIR=" + dir, "GH_TOKEN=", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_TELEMETRY=false"}
	out, err := c.CombinedOutput()
	seen := ledger.counts(stand)
	t.Logf("TESTER-E1-SURFACE %s at=%s gh_err=%v out=%q fresh=%d replacing=%d releases=%d mint_total=%d upstream=%d upstream_304=%d",
		what, time.Now().UTC().Format(time.RFC3339Nano), err, strings.TrimSpace(string(out)), seen.fresh, seen.replacing, seen.releases, seen.mintTotal, seen.upstream, seen.notModified)
	if ok := err == nil && strings.TrimSpace(string(out)) == `{"marker":"pilot read"}`; want && !ok {
		t.Errorf("%s: gh api answered %q, %v; want the pilot read", what, out, err)
	}
}
