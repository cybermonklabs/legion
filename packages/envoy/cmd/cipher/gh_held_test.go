// packages/envoy/cmd/cipher/gh_held_test.go
//
// The session's held grant of agent-secrets gh (gh_held.go): one release per session, read from the
// key dir, checked live against the caller's own grants, renewed before it ends, released anew
// when it has ended, and refused where the release is incomplete or the broker cannot be reached.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// TestFirstCallReleasesOnceAndLaterCallsReadTheHeldRelease: three calls of one session hold one
// grant: the first asks the broker for the profiles, sorted, for 12 hours, and the next two read
// the held release from the key dir, mode 0600, and ask nothing; each runs gh with GH_TOKEN the
// grant's placeholder, which is its proxy password.
func TestFirstCallReleasesOnceAndLaterCallsReadTheHeldRelease(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	for range 3 {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	asks := broker.asksOnly(t, 1)
	if want := slices.Sorted(slices.Values(ghTestProfiles)); !slices.Equal(asks[0].names, want) || asks[0].lifetime == nil || *asks[0].lifetime != 12*3600 || asks[0].replaces != nil {
		t.Errorf("the ask named %q for %v seconds, replacing %v; want %q for 43200 seconds, replacing nothing", asks[0].names, asks[0].lifetime, asks[0].replaces, want)
	}
	placeholder := broker.passwordOf(t, "grant-1")
	runs := gh.runs(t)
	if len(runs) != 3 {
		t.Fatalf("gh ran %d times, want 3", len(runs))
	}
	for i, run := range runs {
		if run.env["GH_TOKEN"] != placeholder {
			t.Errorf("run %d: GH_TOKEN is not the grant's placeholder", i+1)
		}
	}
	info, err := os.Stat(filepath.Join(keyDir, ghTestHeldFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the held release %s: %v, mode %v; want a file of mode 0600", ghTestHeldFile, err, info)
	}
}

// heldOf is the held release of the key dir's own session in keyDir, as the file holds it.
func heldOf(t *testing.T, keyDir string) map[string]any {
	t.Helper()
	return heldAt(t, keyDir, ghTestHeldFile)
}

// heldAt is the held release at file under keyDir, as the file holds it.
func heldAt(t *testing.T, keyDir, file string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(keyDir, file))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]any{}
	if err := json.Unmarshal(data, &held); err != nil {
		t.Fatalf("the held release is no JSON object: %v", err)
	}
	return held
}

// rewriteHeld writes held as the held release of the key dir's own session in keyDir.
func rewriteHeld(t *testing.T, keyDir string, held map[string]any) {
	t.Helper()
	rewriteHeldAt(t, keyDir, ghTestHeldFile, held)
}

// rewriteHeldAt writes held as the held release at file under keyDir.
func rewriteHeldAt(t *testing.T, keyDir, file string, held map[string]any) {
	t.Helper()
	data, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, file), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// signingHelper is an agent-secrets-helper for one session of enrollment at broker: it answers
// the sign op with a proof of a key of its own, naming that enrollment and a runtime id, and the
// sign-request op with a request object signed by the same key, as the real helper does for the
// session a caller is in. It answers whoever asks, since a test's calls are all that reach it.
func signingHelper(t *testing.T, enrollment, broker string) string {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signer := &fileSigner{key: key, enrollmentID: enrollment}
	answer := func(req helper.Request) helper.Response {
		switch req.Op {
		case "sign":
			signed, err := signer.Sign(req.Method, req.URL)
			if err != nil {
				return helper.Response{Code: "SIGN_FAILED", Error: err.Error()}
			}
			return helper.Response{OK: true, Proof: signed, EnrollmentID: enrollment, RuntimeID: "runtime-" + enrollment}
		case "sign-request":
			object, err := signer.SignRequestObject(cipheraddr.New(broker), req.Secrets, req.Reason, req.LifetimeSeconds, req.Locations)
			if err != nil {
				return helper.Response{Code: "SIGN_FAILED", Error: err.Error()}
			}
			return helper.Response{OK: true, RequestObject: object}
		}
		return helper.Response{Code: helper.CodeBadRequest, Error: "this helper answers sign and sign-request alone"}
	}
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req helper.Request
			_ = json.Unmarshal(line, &req)
			data, _ := json.Marshal(answer(req))
			_, _ = conn.Write(append(data, '\n'))
			conn.Close()
		}
	}()
	return sock
}

// TestEachHelperSessionHoldsItsOwnGrant: two sessions of one machine that sign through the
// agent-secrets-helper share the key dir and hold one grant each, since a grant is its
// enrollment's and the airlock refuses a call under another enrollment's. When one enrollment goes
// dormant — the helper ended it, so its grants stay unrevoked and the broker no longer lists them
// as its own — that session's next call releases a new grant, and the other session's next call
// still runs under its own live grant and asks the broker nothing.
func TestEachHelperSessionHoldsItsOwnGrant(t *testing.T) {
	t.Parallel()
	binary, broker, gh := buildAgentSecrets(t), newGhStandIn(t), newFakeGh(t)
	keys := t.TempDir() // no key.pem: the chain falls through to the helper
	sessions := map[string]string{}
	for _, enrollment := range []string{"enrollment-a", "enrollment-b"} {
		sessions[enrollment] = signingHelper(t, enrollment, broker.URL())
	}
	call := func(enrollment string) {
		t.Helper()
		runGhStep(t, binary, broker.URL(), keys, ghStepEnv(gh, "", "AGENT_SECRETS_HELPER_SOCK="+sessions[enrollment]), 0,
			ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	call("enrollment-a")
	call("enrollment-b")
	asks := broker.asksOnly(t, 2)
	if asks[0].replaces != nil || asks[1].replaces != nil {
		t.Fatalf("the asks replaced %v and %v, want a request of each session's own", asks[0].replaces, asks[1].replaces)
	}
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	if runs := gh.runs(t); len(runs) != 2 || runs[0].env["GH_TOKEN"] != first || runs[1].env["GH_TOKEN"] != second {
		t.Fatalf("gh ran %d times; want twice, each session under a grant of its own", len(runs))
	}

	// Both releases are read live again, and enrollment-a's is dormant.
	for _, enrollment := range []string{"enrollment-a", "enrollment-b"} {
		file := ghHeldFileOf(enrollment)
		held := heldAt(t, keys, file)
		held["checked_at"] = time.Now().Add(-61 * time.Second).UTC().Format(time.RFC3339Nano)
		rewriteHeldAt(t, keys, file, held)
	}
	broker.set(func(s *ghStandIn) { s.dormant["enrollment-a"] = true })
	call("enrollment-a")
	asks = broker.asksOnly(t, 3)
	if asks[2].replaces != nil {
		t.Errorf("the dormant session's ask replaced %s, want a request of its own", *asks[2].replaces)
	}
	call("enrollment-b")
	broker.asksOnly(t, 3)
	runs := gh.runs(t)
	if len(runs) != 4 || runs[2].env["GH_TOKEN"] != broker.passwordOf(t, "grant-3") || runs[3].env["GH_TOKEN"] != second {
		t.Errorf("gh ran %d times; want four, the third under the new grant-3 and the fourth still under grant-2", len(runs))
	}
}

// TestAHelperSessionNotEnrolledIsRefusedWithTheHelpersReason: a session that signs through the
// agent-secrets-helper and is still enrolling, or is refused enrollment, gets the helper's own
// NOT_ENROLLED answer, its reason word for word, exit 1, and no gh run and no broker call. The
// refusal does not tell the agent to restart the helper: a restart enrolls nothing, and it ends
// the broker identity of the machine's other unnamed sessions.
func TestAHelperSessionNotEnrolledIsRefusedWithTheHelpersReason(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), t.TempDir(), newFakeGh(t)
	const reason = "this session is still enrolling; last attempt: 2026-12-20T16:00:00Z refused RESTRICTED_MEMBER_ENROLLS_NOTHING"
	sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotEnrolled, Error: reason})
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "AGENT_SECRETS_HELPER_SOCK="+sock), 1,
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if !strings.Contains(stderr, helper.CodeNotEnrolled) || !strings.Contains(stderr, reason) {
		t.Errorf("stderr %q; want the helper's %s and its reason %q", stderr, helper.CodeNotEnrolled, reason)
	}
	if strings.Contains(stderr, "restart the helper") {
		t.Errorf("stderr %q tells the agent to restart the helper, which enrolls nothing", stderr)
	}
	if runs := gh.runs(t); len(runs) != 0 {
		t.Errorf("gh ran %d times, want never", len(runs))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

func TestGhRefusesIfTheHelpersSocketGoesAway(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), t.TempDir(), newFakeGh(t)
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	probe := make(chan error, 1)
	go func() {
		probe <- func() error {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return err
			}
			defer conn.Close()
			var req helper.Request
			if err := json.NewDecoder(conn).Decode(&req); err != nil {
				return err
			}
			if req.Op != "sign" || req.URL != identityProbeURL {
				return fmt.Errorf("helper got %s %s, want the sign probe", req.Op, req.URL)
			}
			// Unlink the socket before confirming the session, so only the next probe finds it gone.
			if err := ln.Close(); err != nil {
				return err
			}
			return json.NewEncoder(conn).Encode(helper.Response{OK: true})
		}()
	}()

	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "AGENT_SECRETS_HELPER_SOCK="+sock), 1,
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if !strings.Contains(stderr, sock) || !strings.Contains(stderr, "its socket is gone") {
		t.Fatalf("stderr %q; want the helper's path and that its socket is gone", stderr)
	}
	if err := <-probe; err != nil {
		t.Fatal(err)
	}
	if runs := gh.runs(t); len(runs) != 0 {
		t.Errorf("gh ran %d times, want never", len(runs))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestHeldReleaseRenewsBeforeAWatchCanOutliveIt: a held grant with under 4 hours left is replaced
// before a call runs: the step asks for a successor of it (--replaces), gh runs under the
// successor's placeholder, and the old grant is not ended, so a watch still running under it keeps
// its placeholder until that grant's own end. Under the successor, the next call asks nothing.
func TestHeldReleaseRenewsBeforeAWatchCanOutliveIt(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.lifetimes = []time.Duration{3*time.Hour + 59*time.Minute} })
	for range 3 {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "view", "9")...)
	}
	asks := broker.asksOnly(t, 2)
	if asks[0].replaces != nil || asks[1].replaces == nil || *asks[1].replaces != "grant-1" || asks[1].lifetime == nil || *asks[1].lifetime != 12*3600 {
		t.Errorf("the asks replaced %v and %v, the second for %v seconds; want nothing, then grant-1 for 43200 seconds", asks[0].replaces, asks[1].replaces, asks[1].lifetime)
	}
	runs := gh.runs(t)
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	if len(runs) != 3 || runs[0].env["GH_TOKEN"] != first || runs[1].env["GH_TOKEN"] != second || runs[2].env["GH_TOKEN"] != second {
		t.Fatalf("gh ran %d times; want three, the first under grant-1 and the next two under its successor grant-2", len(runs))
	}
	if _, calls := broker.recorded(); slices.ContainsFunc(calls, func(call string) bool { return strings.HasSuffix(call, "/revoke") }) {
		t.Errorf("the step ended a grant: %q; the replaced grant must stay live", calls)
	}
}

// TestASuccessorTheBrokerGaveNoneIsAskedForAgainOnlyAfterFiveMinutes: where a held grant has under
// 4 hours left and the broker gives it no successor, the call runs under the held grant, and no
// call asks again for 5 minutes; the first call after them asks once more. The broker gives none
// three ways: it refuses one that would end no later (SUCCESSOR_NOT_LATER), as a policy that caps
// the grant's lifetime does; it fails (500); or the successor waits for a person.
func TestASuccessorTheBrokerGaveNoneIsAskedForAgainOnlyAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for _, answer := range []string{ghSuccessorNotLater, ghSuccessorError, ghSuccessorPending} {
		broker, keyDir, gh := newGhStandIn(t), newKeyDir(t), newFakeGh(t)
		broker.set(func(s *ghStandIn) {
			s.lifetimes, s.successorAnswer = []time.Duration{3*time.Hour + 59*time.Minute}, answer
		})
		call := func() {
			runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
		}
		call()
		call()
		call()
		asks, calls := broker.recorded()
		if len(asks) != 2 || asks[1].replaces == nil || *asks[1].replaces != "grant-1" {
			t.Fatalf("%s: the broker took %d asks (calls %q); want 2, the second a successor of grant-1", answer, len(asks), calls)
		}
		held := heldOf(t, keyDir)
		missedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(held["successor_missed_at"]))
		if err != nil {
			t.Fatalf("%s: the held release records the ask that got no successor at %v: %v; want a time", answer, held["successor_missed_at"], err)
		}
		held["successor_missed_at"] = missedAt.Add(-5*time.Minute - time.Second).Format(time.RFC3339Nano)
		rewriteHeld(t, keyDir, held)
		call()
		asks, calls = broker.recorded()
		if len(asks) != 3 || asks[2].replaces == nil || *asks[2].replaces != "grant-1" {
			t.Errorf("%s: after 5 minutes the broker took %d asks (calls %q); want a third, a successor of grant-1", answer, len(asks), calls)
		}
		placeholder := broker.passwordOf(t, "grant-1")
		for i, run := range gh.runs(t) {
			if run.env["GH_TOKEN"] != placeholder {
				t.Errorf("%s: run %d is not under grant-1, the grant the broker gave no successor", answer, i+1)
			}
		}
	}
}

// TestAnEndedHeldGrantIsNeverRunUnder: a held grant whose end has passed is not run under, even
// while the broker's last read of it and its last ask for a successor are recent: the call
// releases a new grant and runs gh under it.
func TestAnEndedHeldGrantIsNeverRunUnder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	call := func() {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
	}
	call()
	held := heldOf(t, keyDir)
	now := time.Now().UTC()
	held["expires_at"] = now.Add(-time.Second).Format(time.RFC3339Nano)
	held["checked_at"] = now.Format(time.RFC3339Nano)
	held["successor_missed_at"] = now.Format(time.RFC3339Nano)
	rewriteHeld(t, keyDir, held)
	call()
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces != nil {
		t.Errorf("the second ask replaced %s, want a request of its own: the held grant has ended", *asks[1].replaces)
	}
	if runs := gh.runs(t); len(runs) != 2 || runs[1].env["GH_TOKEN"] != broker.passwordOf(t, "grant-2") {
		t.Errorf("gh ran %d times; want twice, the second under grant-2, not the ended grant-1", len(runs))
	}
}

// TestEachCallWritesTheTrustBundleItRuns: the trust bundle gh reads is written by each call under
// its own runtime directory, so a call whose runtime directory differs from the call that took the
// grant, or was emptied since (a container restart), still gets a bundle that exists.
func TestEachCallWritesTheTrustBundleItRuns(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	first, second := t.TempDir(), t.TempDir()
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "XDG_RUNTIME_DIR="+first), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if err := os.RemoveAll(first); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "XDG_RUNTIME_DIR="+second), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	broker.asksOnly(t, 1)
	runs := gh.runs(t)
	if len(runs) != 2 {
		t.Fatalf("gh ran %d times, want twice", len(runs))
	}
	bundle := runs[1].env["SSL_CERT_FILE"]
	if info, err := os.Stat(bundle); err != nil || !info.Mode().IsRegular() || !strings.HasPrefix(bundle, second+"/") {
		t.Errorf("the second call's SSL_CERT_FILE %q: %v; want a bundle that exists under its own runtime directory %s", bundle, err, second)
	}
}

// TestAnIncompleteReleaseIsRefused: a release with no proxy password, or with no bound host, which
// gh cannot run under through the airlock, is refused with a line saying nothing ran, gh does not
// run, and nothing is held.
func TestAnIncompleteReleaseIsRefused(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for name, change := range map[string]func(*ghStandIn){
		"no proxy password": func(s *ghStandIn) { s.noPassword = true },
		"no bound host":     func(s *ghStandIn) { s.noHosts = true },
	} {
		broker, keyDir, gh := newGhStandIn(t), newKeyDir(t), newFakeGh(t)
		broker.set(change)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "nothing ran") {
			t.Errorf("%s: stderr %q; want the refusal of an incomplete release", name, stderr)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: gh ran %d times, want never", name, len(runs))
		}
		if _, err := os.Stat(filepath.Join(keyDir, ghTestHeldFile)); err == nil {
			t.Errorf("%s: the incomplete release was held", name)
		}
	}
}

// TestEndedGrantIsReleasedAnewWithinAMinute: once the broker ends the held grant, a call within a
// minute of the last read of it still runs under it, asking nothing; the first call after that
// minute reads the request, finds its grant ended, and releases a new grant, with no --replaces.
func TestEndedGrantIsReleasedAnewWithinAMinute(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	call := func() {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
	}
	call()
	broker.revoke("grant-1")
	call()
	broker.asksOnly(t, 1)
	held := heldOf(t, keyDir)
	held["checked_at"] = time.Now().Add(-61 * time.Second).UTC().Format(time.RFC3339Nano)
	rewriteHeld(t, keyDir, held)
	call()
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces != nil {
		t.Errorf("the new release replaced %s, want a request of its own", *asks[1].replaces)
	}
	runs := gh.runs(t)
	if len(runs) != 3 || runs[1].env["GH_TOKEN"] != broker.passwordOf(t, "grant-1") || runs[2].env["GH_TOKEN"] != broker.passwordOf(t, "grant-2") {
		t.Errorf("gh ran %d times; want three, the second still under grant-1 and the third under grant-2", len(runs))
	}
	if _, calls := broker.recorded(); !slices.Contains(calls, "GET /v1/enrollments/self") {
		t.Errorf("the broker took %q, want a read of the caller's own grants", calls)
	}
}

func TestLiveGrantReadIsReusedWithinAMinute(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	call := func() {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	call()
	_, prior := broker.recorded()
	held := heldOf(t, keyDir)
	held["checked_at"] = time.Now().Add(-61 * time.Second).UTC().Format(time.RFC3339Nano)
	rewriteHeld(t, keyDir, held)
	for i := range 2 {
		call()
		_, calls := broker.recorded()
		reads := 0
		for _, request := range calls[len(prior):] {
			if request == "GET /v1/enrollments/self" {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("after %d call(s), read the grant %d times since it went stale, want once", i+1, reads)
		}
	}
	broker.asksOnly(t, 1)
}

// TestConcurrentCallsRenewOnce: ten calls that start together while the held grant has under 4
// hours left ask the broker for one successor between them, and each runs gh under the grant the
// held release names when it reads it: the old grant or its successor, never a third.
func TestConcurrentCallsRenewOnce(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.lifetimes = []time.Duration{3*time.Hour + 59*time.Minute} })
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	broker.set(func(s *ghStandIn) { s.askDelay = 300 * time.Millisecond })
	var calls []*call
	for range 10 {
		calls = append(calls, startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...))
	}
	for i, c := range calls {
		if exit := c.end(t); exit != 0 {
			t.Errorf("call %d: exit %d, stderr %q", i, exit, c.stderr.String())
		}
	}
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces == nil || *asks[1].replaces != "grant-1" {
		t.Errorf("the second ask replaced %v, want grant-1", asks[1].replaces)
	}
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	for i, run := range gh.runs(t) {
		if token := run.env["GH_TOKEN"]; token != first && token != second {
			t.Errorf("run %d is under neither grant-1 nor its successor", i+1)
		}
	}
}

// TestConcurrentFirstCallsReleaseOnce: ten calls that start together with no held release ask the
// broker once between them, and each runs gh under that one grant.
func TestConcurrentFirstCallsReleaseOnce(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.askDelay = 300 * time.Millisecond })
	var calls []*call
	for range 10 {
		calls = append(calls, startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...))
	}
	for i, c := range calls {
		if exit := c.end(t); exit != 0 {
			t.Errorf("call %d: exit %d, stderr %q", i, exit, c.stderr.String())
		}
	}
	broker.asksOnly(t, 1)
	placeholder := broker.passwordOf(t, "grant-1")
	runs := gh.runs(t)
	if len(runs) != 10 {
		t.Fatalf("gh ran %d times, want 10", len(runs))
	}
	for i, run := range runs {
		if run.env["GH_TOKEN"] != placeholder {
			t.Errorf("run %d is not under grant-1", i+1)
		}
	}
}

// TestNoBrokerFailsWithItsError: with no held release and a broker that cannot be reached, the
// step exits non-zero naming the broker it could not reach, and gh never runs: there is no direct
// path.
func TestNoBrokerFailsWithItsError(t *testing.T) {
	t.Parallel()
	binary, keyDir, gh := buildAgentSecrets(t), newKeyDir(t), newFakeGh(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + listener.Addr().String()
	listener.Close()
	stdout, stderr, exit := runAgentSecrets(t, binary, gone, keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit == 0 || !strings.Contains(stderr, "AGENT_SECRETS_URL") {
		t.Errorf("exit %d, stdout %q, stderr %q; want a failure naming the broker AGENT_SECRETS_URL names", exit, stdout, stderr)
	}
	if runs := gh.runs(t); len(runs) != 0 {
		t.Errorf("gh ran %d times, want never", len(runs))
	}
}
