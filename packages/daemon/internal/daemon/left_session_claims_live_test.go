//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const leftClaimsWait = 20 * time.Second

const leftClaimsReader = "ses-left-claims-reader"

type leftSessionClaimsLive struct {
	*personHandoverRig
	checkout, cliHome string
	listener          string
	client            *http.Client
	failedAt          string
}

//nolint:paralleltest // a live proof whose daemon, scratch Dispatch and listener run on the one NATS server LEGION_E2E_NATS_URL names, and which writes the file LEGION_E2E_DAEMON_LOG names and the dispatch.log and listener.log beside it, which a proof beside it would share.
func TestLeftSessionClaimsLive(t *testing.T) {
	r := newLeftSessionClaimsLive(t)
	r.step("a-fresh-session-releases-the-left-session", r.freshSessionReleasesTheLeftSession)
}

func newLeftSessionClaimsLive(t *testing.T) *leftSessionClaimsLive {
	t.Helper()
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker for Dispatch's events, the listener and the daemon's intake; scripts/e2e/left-session-claims.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	checkout := liveCLICheckout(t)
	logs := t.TempDir()
	daemonLog := os.Getenv(liveDaemonLogEnv)
	if daemonLog != "" {
		logs = filepath.Dir(daemonLog)
	}
	listener := startSessionsListener(t, logs, natsURL)
	board := scratchDispatchOptions{natsURL: natsURL, root: checkout, env: []string{"ENVOY_URL=" + listener}}
	if daemonLog != "" {
		board.log = evidenceFile(t, filepath.Join(logs, "dispatch.log"))
	}
	rig := newPersonHandoverRigOn(t, board, 1)
	rig.cfg.Gates.Design = config.DesignGateOff.Steps()
	if daemonLog != "" {
		rig.daemonLog = evidenceFile(t, daemonLog)
	}
	r := &leftSessionClaimsLive{personHandoverRig: rig, checkout: checkout, cliHome: t.TempDir(), listener: listener,
		client: &http.Client{Timeout: 10 * time.Second}}
	r.boot()
	r.note("Dispatch %s (database of its own, events on %s, ENVOY_URL %s), project %s; the Envoy listener on the same broker; daemon %s, design gate off",
		r.baseURL, natsURL, listener, r.cfg.Project, r.d.base)
	return r
}

func (r *leftSessionClaimsLive) step(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.d.t, r.failedAt = t, t, ""
		started := time.Now()
		defer func() {
			r.t, r.d.t = parent, parent
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

func (r *leftSessionClaimsLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func (r *leftSessionClaimsLive) within(assertion, what string, read func() (string, bool)) {
	r.t.Helper()
	bound := testwait.Bounded(r.t, leftClaimsWait, time.Second)
	last := ""
	if testwait.Holds(bound, 250*time.Millisecond, func() bool {
		var held bool
		last, held = read()
		return held
	}) {
		return
	}
	if assertion == "" {
		r.t.Fatalf("waited %s for %s; the last read saw %s", bound, what, last)
	}
	r.fails(assertion, "waited %s for %s; the last read saw %s", bound, what, last)
}

func (r *leftSessionClaimsLive) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

func (r *leftSessionClaimsLive) freshSessionReleasesTheLeftSession() {
	root := r.create(asSession, "Invoice archive migration", map[string]any{"labels": []string{"legion"}})
	s1, s2 := leftClaimsSession(root.Key, "s1"), leftClaimsSession(root.Key, "s2")
	architect := r.rootInPlanning(root, s1)
	r.claimAs(root.Key, s1)
	r.endSession(s1)
	launched := r.launches(string(architect))
	r.controllerFreshSession(root.Key)
	testwait.Eventually(r.t, "the daemon to launch the architect of "+root.Key+" again after the fresh session", func() bool {
		return r.launches(string(architect)) > launched
	})
	r.bringUp(lastLaunch(r.t, r.rt, architect), s2)
	if got := r.d.claim(architect); got.Session != s2 {
		r.t.Fatalf("after the fresh session and the new launch's registration, %s records session %q, want %s", architect, got.Session, s2)
	}
	r.note("the controller's fresh_session on %s's architect answered 200; the daemon launched it again, and %s now records session %s, which claims nothing",
		root.Key, architect, s2)
	released := r.releasedByTheDaemon("released", root.Key, s1)
	r.note("read back: %s's %s", root.Key, describeClaimEvent(released))
	r.wantClaimedByNobody("claimed-by-nobody", root.Key)
}

func leftClaimsSession(root, name string) string {
	return "ses-" + strings.ToLower(root) + "-" + name
}

func (r *leftSessionClaimsLive) rootInPlanning(root scratchIssue, session string) claim.Token {
	t := r.t
	t.Helper()
	setDispatchStatus(t, r.baseURL, root.Key, "todo")
	settled(t, r.d, "admit "+root.Key+" into a slot", func(s api.State) bool { return slices.Contains(s.Admission.Active, root.Key) })
	architect := r.architectToken(root.Key)
	testwait.Eventually(t, "the daemon to launch the architect of "+root.Key, func() bool { return r.launches(string(architect)) > 0 })
	secret := r.bringUp(lastLaunch(t, r.rt, architect), session)
	awaitDispatchStatus(t, r.baseURL, root.Key, "in_progress")
	grant := sessionGrants(t, r.d, session, secret, root.Key)
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: root.Key, ArtifactID: root.PrimaryArtifactID, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", root.Key, status, answer)
	}
	settled(t, r.d, "start the planning of "+root.Key+" once its architect registered its design", func(s api.State) bool {
		return s.Issues[root.Key].Phase == phase.Planning
	})
	r.note("%s is in planning with a slot; its architect's claim %s is registered as session %s", root.Key, architect, session)
	return architect
}

func (r *leftSessionClaimsLive) bringUp(launch runtime.SpawnSpec, session string) string {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s as session %s = %d; body %s", launch.Claim, session, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s from %s: %v", launch.Claim, body, err)
	}
	r.onTheListener(session, string(launch.Claim))
	return registered.Secret
}

func (r *leftSessionClaimsLive) onTheListener(session, title string) {
	t := r.t
	t.Helper()
	status, answer := r.listenerCall(http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": session, "title": title, "topics": []string{}, "capabilities": []string{}, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": session + "-epoch"},
	})
	var registered struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &registered) != nil || registered.Delivery == nil || registered.Delivery.Mode != "consumer" {
		t.Fatalf("the listener's registration of %s = %d %s, want 200 with its own consumer's delivery", session, status, answer)
	}
	r.within("", "the listener to read "+session+" live", func() (string, bool) {
		status, answer := r.registryRead(session)
		var info struct {
			State string `json:"state"`
		}
		return fmt.Sprintf("%d %s", status, answer), status == http.StatusOK && json.Unmarshal(answer, &info) == nil && info.State == "live"
	})
}

func (r *leftSessionClaimsLive) endSession(session string) {
	t := r.t
	t.Helper()
	if status, answer := r.listenerCall(http.MethodDelete, "/v1/sessions/"+url.PathEscape(session), nil); status != http.StatusOK {
		t.Fatalf("the listener's DELETE of %s's registration = %d %s, want 200", session, status, answer)
	}
	var last string
	r.within("", "the listener to read "+session+" gone", func() (string, bool) {
		status, answer := r.registryRead(session)
		last = fmt.Sprintf("%d %s", status, answer)
		return last, status == http.StatusNotFound
	})
	r.note("%s's process ended: DELETE /v1/sessions/%s answered 200, and GET /v1/registry/%s?include=unresponsive answers %s, so Dispatch reads it gone",
		session, session, session, last)
}

func (r *leftSessionClaimsLive) registryRead(session string) (int, []byte) {
	r.t.Helper()
	return r.listenerCall(http.MethodGet, "/v1/registry/"+url.PathEscape(session)+"?include=unresponsive", nil)
}

func (r *leftSessionClaimsLive) listenerCall(method, path string, body any) (int, []byte) {
	t := r.t
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, r.listener+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.client.Do(request)
	if err != nil {
		t.Fatalf("the listener's %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the listener's answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, answer
}

func (r *leftSessionClaimsLive) claimAs(key, session string) {
	t := r.t
	t.Helper()
	out, code := r.cli(session, "claim", "--issue", key)
	printed := string(out.stdout) + string(out.stderr)
	if code != 0 || !strings.Contains(printed, key+": claimed by you since ") {
		t.Fatalf("dispatch claim --issue %s as %s exited %d printing %q, want the claim", key, session, code, printed)
	}
	if holds := r.dispatchHolder(key); holds == nil || *holds != (scratchActor{Kind: "session", ID: session}) {
		t.Fatalf("Dispatch shows %s's claim held by %+v after dispatch claim as %s", key, holds, session)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(printed), "\n")
	r.note("dispatch claim --issue %s as %s: %s", key, session, line)
}

func (r *leftSessionClaimsLive) controllerFreshSession(key string) {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller grant = %d; body %s", status, body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatalf("decode the controller grant %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/fresh-session",
		api.ClaimRequest{GrantID: grant.GrantID, Issue: key, Role: string(claim.RoleArchitect)}, false); status != http.StatusOK {
		t.Fatalf("the controller's fresh_session on %s's architect = %d, want 200; body %s", key, status, body)
	}
}

type leftClaimPayload struct {
	Previous *struct {
		Actor scratchActor `json:"actor"`
	} `json:"previous_claim"`
	Reason string `json:"reason"`
}

func describeClaimEvent(event scratchEvent) string {
	var payload leftClaimPayload
	_ = json.Unmarshal(event.Payload, &payload)
	previous := "nobody"
	if payload.Previous != nil {
		previous = payload.Previous.Actor.Kind + ":" + payload.Previous.Actor.ID
	}
	return fmt.Sprintf("event %d %s by %s:%s of %s's claim (%s)", event.Seq, event.Type, event.Actor.Kind, event.Actor.ID, previous, payload.Reason)
}

func (r *leftSessionClaimsLive) releasedByTheDaemon(assertion, key, session string) scratchEvent {
	r.t.Helper()
	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(r.cfg.Project)}
	held := scratchActor{Kind: "session", ID: session}
	var released scratchEvent
	r.within(assertion, fmt.Sprintf("Dispatch's events of %s to hold an issue.released by %s:%s of session:%s's claim", key, daemon.Kind, daemon.ID, session), func() (string, bool) {
		var seen []string
		for _, event := range r.issueEvents(key) {
			if event.Type != "issue.claimed" && event.Type != "issue.released" {
				continue
			}
			seen = append(seen, describeClaimEvent(event))
			var payload leftClaimPayload
			if event.Type == "issue.released" && event.Actor == daemon && json.Unmarshal(event.Payload, &payload) == nil &&
				payload.Previous != nil && payload.Previous.Actor == held {
				released = event
				return strings.Join(seen, "; "), true
			}
		}
		if len(seen) == 0 {
			return "no claim event", false
		}
		return "the claim events " + strings.Join(seen, "; "), false
	})
	return released
}

func (r *leftSessionClaimsLive) wantClaimedByNobody(assertion, key string) {
	r.t.Helper()
	if line := r.claimedBy(key); line != "Claimed by: nobody" {
		r.fails(assertion, "dispatch read --issue %s prints %q after the release, want %q", key, line, "Claimed by: nobody")
	}
	r.note("read back: dispatch read --issue %s prints \"Claimed by: nobody\"", key)
}

func (r *leftSessionClaimsLive) claimedBy(key string) string {
	t := r.t
	t.Helper()
	out, code := r.cli(leftClaimsReader, "read", "--issue", key)
	if code != 0 {
		t.Fatalf("dispatch read --issue %s exited %d: %s%s", key, code, out.stdout, out.stderr)
	}
	for line := range strings.Lines(string(out.stdout)) {
		if trimmed := strings.TrimRight(line, "\n"); strings.HasPrefix(trimmed, "Claimed by: ") {
			return trimmed
		}
	}
	t.Fatalf("dispatch read --issue %s printed no `Claimed by:` line:\n%s", key, out.stdout)
	return ""
}

func (r *leftSessionClaimsLive) cli(session string, args ...string) (cliOutput, int) {
	r.t.Helper()
	return cliShell{t: r.t, dir: r.cliHome, session: session, base: r.baseURL, token: scratchAgentToken}.bun(nil, dispatchCLI(r.checkout), args...)
}

func (r *leftSessionClaimsLive) dispatchHolder(key string) *scratchActor {
	r.t.Helper()
	var read struct {
		Claim *struct {
			Actor scratchActor `json:"actor"`
		} `json:"claim"`
	}
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	if read.Claim == nil {
		return nil
	}
	return &read.Claim.Actor
}
