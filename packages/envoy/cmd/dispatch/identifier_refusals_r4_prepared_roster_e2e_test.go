//go:build e2e

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func init() {
	for _, name := range []string{
		"first-fetch", "own-cache", "other-process", "known-title", "uncached", "drain",
		"late-loser", "winner-read-failure", "store-failure", "pre-H-row", "ttl", "silence",
		"refill", "cancel", "lifetime", "shared-name", "layout", "exact-members", "transient-subscriber",
	} {
		registerR4Case(r4Case{
			Name: "roster/" + name, PRow: "P15", DRows: []string{"D24", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedRoster(t, h, name) },
		})
	}
}

// r4PreparedRosterSession is one native registration a roster case makes: the four members P15
// prepares (title, dir, window name, layout) and the exact members it must leave alone.
type r4PreparedRosterSession struct {
	id, host, title, dir         string
	socket, serverPID, tmuxName  string
	windowID, windowName, paneID string
	layout                       string
	capabilities                 []string
	// late sessions register in the middle of the case rather than before it.
	late bool
}

func (s r4PreparedRosterSession) fields() map[string]any {
	return map[string]any{
		"title": s.title, "dir": s.dir, "host": s.host, "capabilities": s.capabilities,
		"tmux_place": map[string]any{
			"socket": s.socket, "server_pid": s.serverPID, "session_name": s.tmuxName,
			"window_id": s.windowID, "window_index": 1, "window_name": s.windowName,
			"pane_id": s.paneID, "pane_index": 0, "layout": s.layout, "zoomed": false,
		},
	}
}

func (s r4PreparedRosterSession) prepared() []string {
	return []string{s.title, s.dir, s.windowName, s.layout}
}

// r4PreparedRosterMembers names, in prepared()'s order, the members P15 prepares.
var r4PreparedRosterMembers = []string{"title", "dir", "window_name", "layout"}

func r4PreparedRosterSessions(name string) []r4PreparedRosterSession {
	place := func(id, host, title, dir, window, layout string, pane int) r4PreparedRosterSession {
		return r4PreparedRosterSession{
			id: id, host: host, title: title, dir: dir,
			socket: "/tmp/r4-tmux/default", serverPID: "4242", tmuxName: "r4-tmux",
			windowID: fmt.Sprintf("@%d", pane), windowName: window, paneID: fmt.Sprintf("%%%d", pane),
			layout: layout, capabilities: []string{"aside"},
		}
	}
	sessions := []r4PreparedRosterSession{
		place("r4p-roster-lone", "r4-host", "R4ROSTERA\rR4ROSTERB", "/work/R4DIRA\rR4DIRB", "R4WINA\rR4WINB", "bb62,80x24,0,0\r,1", 1),
		place("r4p-roster-mixed", "r4-host", "R4MIXA\r\r\nR4MIXB", "/work/R4MIX\r\r\ndir", "R4MIXWIN\r\r\nX", "bb62,80x24,0,0\r\r\n,2", 2),
		place("r4p-roster-plain", "r4-host", "R4 plain title", "/work/r4-plain", "r4-plain", "bb62,80x24,0,0,3", 3),
		place("r4p-roster-lf", "r4-host", "R4LFA\nR4LFB", "/work/R4LF\ndir", "R4LFWIN\nX", "bb62,80x24,0,0\n,4", 4),
		place("r4p-roster-crlf", "r4-host", "R4CRLFA\r\nR4CRLFB", "/work/R4CRLF\r\ndir", "R4CRLFWIN\r\nX", "bb62,80x24,0,0\r\n,5", 5),
		place("r4p-roster-literal", "r4-host", `R4LITA\rR4LITB`, `/work/R4LIT\rdir`, `R4LITWIN\rX`, `bb62,80x24,0,0\r,6`, 6),
	}
	// Each exact member holds a lone CR in a session of its own, so the listener's admission or
	// refusal of one member leaves the others exercised. Each holds a distinctive token on each
	// side of its lone CR, which the stop scan matches (r4PreparedRosterProtected).
	exact := func(id string, pane int, set func(*r4PreparedRosterSession)) r4PreparedRosterSession {
		session := place(id, "r4-host", "R4 "+id, "/work/"+id, id, fmt.Sprintf("bb62,80x24,0,0,%d", pane), pane)
		set(&session)
		return session
	}
	sessions = append(sessions,
		exact("r4p-roster-exact-host", 7, func(s *r4PreparedRosterSession) { s.host = "R4HOSTA\rR4HOSTB" }),
		exact("r4p-roster-exact-socket", 8, func(s *r4PreparedRosterSession) { s.socket = "/tmp/R4SOCKA\rR4SOCKB" }),
		exact("r4p-roster-exact-server-pid", 9, func(s *r4PreparedRosterSession) { s.serverPID = "R4PIDA\rR4PIDB" }),
		exact("r4p-roster-exact-session-name", 10, func(s *r4PreparedRosterSession) { s.tmuxName = "R4TSESSA\rR4TSESSB" }),
		exact("r4p-roster-exact-window-id", 11, func(s *r4PreparedRosterSession) { s.windowID = "@R4WIDA\rR4WIDB" }),
		exact("r4p-roster-exact-pane-id", 12, func(s *r4PreparedRosterSession) { s.paneID = "%R4PANEA\rR4PANEB" }),
		exact("r4p-roster-exact-capability", 13, func(s *r4PreparedRosterSession) { s.capabilities = []string{"aside", "R4CAPA\rR4CAPB"} }),
	)
	switch name {
	case "shared-name":
		sessions = append(sessions,
			place("r4p-roster-shared-cr", "r4-shared-host", "R4 shared cr", "/work/R4SHARED\rdir", "r4-shared-cr", "bb62,80x24,0,0,20", 20),
			place("r4p-roster-shared-lf", "r4-shared-host", "R4 shared lf", "/work/R4SHARED\ndir", "r4-shared-lf", "bb62,80x24,0,0,21", 21))
	case "layout":
		jsonForm := func(separator string, pane int) string {
			return fmt.Sprintf(`{"V":2,%s"L":{"t":"p","w":80,"h":24,"x":0,"y":0,"I":"%%%d"}}`, separator, pane)
		}
		for index, form := range []struct{ name, separator string }{
			{"lone", "\r"}, {"mixed", "\r\r\n"}, {"lf", "\n"}, {"crlf", "\r\n"}, {"literal", `\r`}, {"plain", ""},
		} {
			pane := 30 + index
			sessions = append(sessions, place("r4p-roster-json-"+form.name, "r4-layout-host", "R4 json "+form.name, "/work/r4-json-"+form.name, "r4-json-"+form.name, jsonForm(form.separator, pane), pane))
		}
	case "late-loser":
		late := place("r4p-roster-late", "r4-host", "R4LATEA\rR4LATEB", "/work/R4LATE\rdir", "R4LATEWIN\rX", "bb62,80x24,0,0\r,40", 40)
		late.late = true
		sessions = append(sessions, late)
	}
	return sessions
}

// r4PreparedRosterIDForms are session ids the native listener is asked to register: a lone CR
// and its controls. Each admission or refusal is compared; an admitted id is an exact member.
var r4PreparedRosterIDForms = []struct{ label, id string }{
	{"id-lone", "R4RIDA\rR4RIDB"},
	{"id-crlf", "r4p-roster-id\r\ncrlf"},
	{"id-lf", "r4p-roster-id\nlf"},
	{"id-literal", `r4p-roster-id\rliteral`},
}

// r4PreparedRosterHook is every roster case's hook on the stack's listener proxy: it counts
// Dispatch's session-list reads and hands each request to the case's current hook.
type r4PreparedRosterHook struct {
	mu    sync.Mutex
	inner func(w http.ResponseWriter, r *http.Request) bool
	reads atomic.Int64
}

func r4PreparedIsSessionList(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/v1/sessions"
}

func (h *r4PreparedRosterHook) serve(w http.ResponseWriter, r *http.Request) bool {
	if r4PreparedIsSessionList(r) {
		h.reads.Add(1)
	}
	h.mu.Lock()
	inner := h.inner
	h.mu.Unlock()
	return inner != nil && inner(w, r)
}

func (h *r4PreparedRosterHook) set(inner func(w http.ResponseWriter, r *http.Request) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inner = inner
}

// holdAll holds every session-list read until release or the read's own end, signalling each on
// held as it arrives, and on ended where its own end, before release, lets it go.
func (h *r4PreparedRosterHook) holdAll() (held, ended <-chan struct{}, release func()) {
	heldCh, endedCh := make(chan struct{}, 8), make(chan struct{}, 8)
	releaseCh := make(chan struct{})
	var once sync.Once
	h.set(func(w http.ResponseWriter, r *http.Request) bool {
		if !r4PreparedIsSessionList(r) {
			return false
		}
		heldCh <- struct{}{}
		select {
		case <-releaseCh:
		case <-r.Context().Done():
			endedCh <- struct{}{}
			return true
		}
		return false
	})
	return heldCh, endedCh, func() {
		once.Do(func() {
			close(releaseCh)
			h.set(nil)
		})
	}
}

// holdFirstAnswered takes the listener's answer to the first session-list read at once, from
// target, and holds that answer until release, so the read's candidate is the list as it was
// when the read was made. Later reads pass.
func (h *r4PreparedRosterHook) holdFirstAnswered(target string) (<-chan struct{}, func()) {
	held := make(chan struct{})
	releaseCh := make(chan struct{})
	var first, once sync.Once
	h.set(func(w http.ResponseWriter, r *http.Request) bool {
		if !r4PreparedIsSessionList(r) {
			return false
		}
		taken := false
		first.Do(func() { taken = true })
		if !taken {
			return false
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target+r.URL.RequestURI(), nil)
		if err != nil {
			close(held)
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		req.Header = r.Header.Clone()
		// The listener front records each call's Host, which the comparison holds to the address
		// Dispatch dials (effectEndpoints), this hook's, as the forwarding proxy keeps it.
		req.Host = r.Host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			close(held)
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		close(held)
		select {
		case <-releaseCh:
		case <-r.Context().Done():
			return true
		}
		for key, values := range resp.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return true
	})
	return held, func() {
		once.Do(func() {
			close(releaseCh)
			h.set(nil)
		})
	}
}

// TestPreparedRosterHeldReadReachesItsTargetUnderTheHookHost holds the read holdFirstAnswered takes,
// and a read the hook lets through after it, to one Host at their target: the hook's, the address
// Dispatch dials (effectEndpoints), to which the comparison holds the Host the stack's listener
// front records for each call. The held read is sent again from the hook, so without the hook's
// Host it reaches the target under the target's own address.
func TestPreparedRosterHeldReadReachesItsTargetUnderTheHookHost(t *testing.T) {
	t.Parallel()
	hosts := make(chan string, 2)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts <- r.Host
		_, _ = io.WriteString(w, "[]")
	}))
	t.Cleanup(target.Close)
	proxy := r4PreparedStartHookProxy(t, target.URL)
	hook := &r4PreparedRosterHook{}
	proxy.Set(hook.serve)
	held, release := hook.holdFirstAnswered(target.URL)
	defer release()
	hookURL, err := url.Parse(proxy.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	read := func() error {
		resp, err := client.Get(proxy.server.URL + "/v1/sessions?include=unresponsive")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		return err
	}
	reached := func(label string) {
		t.Helper()
		select {
		case got := <-hosts:
			if got != hookURL.Host {
				t.Errorf("%s reached its target under Host %q, not the hook's %q", label, got, hookURL.Host)
			}
		default:
			t.Fatalf("%s reached no target", label)
		}
	}
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("the first read ended before the hook held it: %v", err)
	}
	reached("the held read")
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := read(); err != nil {
		t.Fatal(err)
	}
	reached("a read the hook lets through")
}

// r4PreparedRosterRun is one program's observation of one roster case. claims is, by answer name,
// the program's envoy_roles record of each role a claim of the case was granted.
type r4PreparedRosterRun struct {
	t        *testing.T
	obs      *r4Observation
	hook     *r4PreparedRosterHook
	admitted []string
	claims   map[string]identifierWToBRoleClaim
}

// r4PreparedRosterAdmission adds ans, the native listener's answer to a registration or role claim
// sent by method inside an R4 window, which ended at end, to obs whole as name
// (r4PreparedObserveListenerAnswer), an admission and a refusal alike, with own, the stream values
// it binds to (r4PreparedRosterOwn), and the rows that window changed beside it
// (r4ObserveWindow). Its machine_id binds through the roster's own binding of both listeners' ids
// (r4PreparedRosterBindGenerated), so own names no machine.
func r4PreparedRosterAdmission(t *testing.T, obs *r4Observation, name, method string, own r4PreparedListenerOwn, ans httpAnswer, end time.Time, delta *identifierRequestEffectDelta) {
	r4PreparedObserveListenerAnswer(t, obs, name, method, own, ans, end)
	r4ObserveWindow(obs, name, delta)
}

// r4PreparedRosterOwn is what a listener's answer on s's notification stream binds to: the
// stream's identity, and the consumer starts it allowed from before (the stream's last sequence
// read before the request was sent) to now.
func r4PreparedRosterOwn(t *testing.T, s *r4PreparedStack, before uint64) r4PreparedListenerOwn {
	t.Helper()
	return r4PreparedListenerOwn{stream: r4PreparedStreamIdentity(t, s), starts: [2]int64{int64(before) + 1, int64(r4PreparedStreamHead(t, s)) + 1}}
}

func (r *r4PreparedRosterRun) register(s *r4PreparedStack, label, id string, fields map[string]any) {
	window := beginR4Window(r.t, s.Pool, r.obs.Role+" native registration")
	before := r4PreparedStreamHead(r.t, s)
	ans := r4PreparedTryRegister(r.t, s, id, fields)
	end := time.Now()
	r4PreparedRosterAdmission(r.t, r.obs, "register:"+label, http.MethodPost, r4PreparedRosterOwn(r.t, s, before), ans, end, window.end(r.t))
	r4PreparedKeepSent(r.obs, "register:"+label, r4ListenerSubscribeSent(r4PreparedRegisterBody(id, fields)))
	r4PreparedEvidence(r.t, []string{"D24"}, fmt.Sprintf("role=%s native registration %s status=%d code=%s", r.obs.Role, label, ans.status, ans.code()))
	if ans.status == http.StatusOK {
		r.admitted = append(r.admitted, id)
	}
}

func (r *r4PreparedRosterRun) claim(s *r4PreparedStack, label, sessionID, role string) {
	window := beginR4Window(r.t, s.Pool, r.obs.Role+" native role claim")
	before := r4PreparedStreamHead(r.t, s)
	ans := doHTTPRequest(r.t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/roles/set"), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}, "Content-Type": {"application/json"}},
		r4PreparedJSON(r.t, map[string]any{"session_id": sessionID, "role": role}))
	end := time.Now()
	r4PreparedRosterAdmission(r.t, r.obs, "role:"+label, http.MethodPost, r4PreparedRosterOwn(r.t, s, before), ans, end, window.end(r.t))
	r4PreparedEvidence(r.t, []string{"D24"}, fmt.Sprintf("role=%s native role claim %s status=%d code=%s", r.obs.Role, label, ans.status, ans.code()))
	if ans.status == http.StatusOK {
		if r.claims == nil {
			r.claims = map[string]identifierWToBRoleClaim{}
		}
		r.claims["role:"+label] = r4NativeRoleClaimRecord(r.t, s.Probes.NATSJetStream, role)
	}
}

// TestPreparedRosterComparesEachMemberOfAListenerAnswer holds a roster case's native registration
// answer to being compared whole: two equal refusals compare equal, and a refusal whose body
// carries a member the other build's does not is a difference at that member.
func TestPreparedRosterComparesEachMemberOfAListenerAnswer(t *testing.T) {
	start := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)
	observe := func(role string, offset time.Duration, body string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = identifierTimeWindow{Start: start.Add(offset), End: start.Add(offset + 3*time.Second)}
		win := identifierTimeWindow{Start: start.Add(offset + time.Second), End: start.Add(offset + 2*time.Second)}
		delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Window: win}
		ans := httpAnswer{status: http.StatusBadRequest, header: http.Header{"Content-Type": {"application/json"}}, body: []byte(body)}
		r4PreparedRosterAdmission(t, obs, "register:lone", http.MethodPost, r4PreparedListenerOwn{}, ans, win.End, delta)
		return obs
	}
	const refusal = `{"error":"session_id is invalid","code":"SESSION_ID_INPUT","field":"session_id"}`
	b := observe("B", 0, refusal)
	compare := func(h *r4Observation) identifierComparisonResult {
		t.Helper()
		cfg := r4Control(r4ComparisonConfig{})
		if err := r4PreparedBindObservations(&cfg, b, h); err != nil {
			t.Fatal(err)
		}
		return compareR4BToH(*b, *h, cfg)
	}
	if res := compare(observe("H", time.Minute, refusal)); !res.Equal {
		t.Fatalf("two equal listener refusals compared unequal: %v", res.Differences)
	}
	extra := `{"error":"session_id is invalid","code":"SESSION_ID_INPUT","field":"session_id","detail":"R4ROSTERA\rR4ROSTERB"}`
	if res := compare(observe("H", time.Minute, extra)); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "detail") }) {
		t.Fatalf("an extra member of the listener's refusal was not reported: %v", res.Differences)
	}
}

// r4PreparedRosterMachineID is the machine id of a second native listener a roster case starts on
// the stack's NATS: the listener names every row it registers with its own machine id, so only a
// listener configured with such an id can put a lone CR in a roster row's machine_id.
const r4PreparedRosterMachineID = "R4MACHA\rR4MACHB"

// r4PreparedRosterLoneRole is the role a roster case asks the native listener to set with a lone CR.
const r4PreparedRosterLoneRole = "R4ROLEA\rR4ROLEB"

// r4PreparedRosterProtected is the side tokens of every exact member a roster case seeds with a
// lone CR: the identifiers the listener and Dispatch keep byte for byte, which each enforcement
// build's stop scans its stderr for. The prepared members (title, dir, window name, layout) are
// display text H gives its lone CR as LF, so their tokens are no leak.
func r4PreparedRosterProtected(sessions []r4PreparedRosterSession) []identifierSideTokenPair {
	var tokens []identifierSideTokenPair
	add := func(field, value string) {
		tokens = append(tokens, r4NativeLoneCRTokens(field, value)...)
	}
	for _, s := range sessions {
		add("session_id", s.id)
		add("host", s.host)
		add("tmux_place.socket", s.socket)
		add("tmux_place.server_pid", s.serverPID)
		add("tmux_place.session_name", s.tmuxName)
		add("tmux_place.window_id", s.windowID)
		add("tmux_place.pane_id", s.paneID)
		for _, capability := range s.capabilities {
			add("capabilities[]", capability)
		}
	}
	for _, form := range r4PreparedRosterIDForms {
		add("session_id", form.id)
	}
	add("role", r4PreparedRosterLoneRole)
	add("machine_id", r4PreparedRosterMachineID)
	return tokens
}

// TestIdentifierRosterExactMembersReachTheStopScan holds the tokens a roster case protects to the
// stop scan with no stack: H's stop fails on a late line holding any exact member's token and
// passes a prepared member's title with its lone CR given as LF.
func TestIdentifierRosterExactMembersReachTheStopScan(t *testing.T) {
	rig := &identifierSharedRig{}
	rig.protectTokens(r4PreparedRosterProtected(r4PreparedRosterSessions("exact-members"))...)
	for _, token := range []string{"R4HOSTA", "R4SOCKB", "R4PIDA", "R4TSESSB", "R4WIDA", "R4PANEB", "R4CAPA", "R4RIDB", "R4ROLEA", "R4MACHB"} {
		late := `time=2026-12-15T10:00:01.000Z level=WARN msg="dispatch: roster read" member="` + token + `"`
		if identifierStopFailures(t, "H", rig, identifierExitedProcess(late)) == 0 {
			t.Errorf("H's stop passed a late line holding the exact member token %s", token)
		}
	}
	prepared := `time=2026-12-15T10:00:01.000Z level=INFO msg="dispatch: roster read" title="R4ROSTERA\nR4ROSTERB"`
	if failures := identifierStopFailures(t, "H", rig, identifierExitedProcess(prepared)); failures != 0 {
		t.Errorf("H's stop failed %d check(s) on a prepared member's title, which H gives as LF", failures)
	}
}

// machineListener starts the role's native listener with r4PreparedRosterMachineID on the stack's
// NATS, records whether it comes up or exits, and when it comes up registers a session through it,
// so the stack's own listener lists that row with the lone-CR machine id.
func (r *r4PreparedRosterRun) machineListener(s *r4PreparedStack, input identifierRoleInput) {
	r.t.Helper()
	bustest.ProvisionURL(r.t, s.NATSURL, 1)
	held := cmdtest.HoldPort(r.t)
	home := r.t.TempDir()
	cmd := exec.Command(input.ListenerBin)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + r4PreparedRosterMachineID, "NATS_URLS=" + s.NATSURL,
		"ENVOY_API_TOKEN=" + idRefListenerAPIToken, "ENVOY_OIDC_ISSUER=" + s.harness.Rig.issuerURL,
		"ENVOY_OIDC_AUDIENCE=" + idRefListenerAudience, "ENVOY_DISPATCH_PRINCIPAL=" + idRefDispatchPrincipal,
		"ENVOY_UNPLACEABLE_RETRY_WINDOW=0s", "ENVOY_CONSUMER_NAMES=fixed",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	proc := newNativeListenerProcess(r.t, "r4-machine-"+r.obs.Role, input, s.harness.Rig, cmd, held.Port)
	client := &http.Client{Timeout: 2 * time.Second}
	state, exit := "", 0
	var healthz httpAnswer
	deadline := time.Now().Add(r4PreparedWait)
	r4PreparedPoll(r.t, r.obs.Role+" lone-CR machine-id listener starting or exiting", r4PreparedWait, func() (string, bool) {
		select {
		case <-proc.Exited:
			state, exit = "exited", proc.Cmd.ProcessState.ExitCode()
			return "", true
		default:
		}
		resp, err := client.Get(proc.url("/healthz"))
		if err != nil {
			// A read at the poll's bound is its last: one that timed out ends the poll as every
			// timed-out call to a listener ends.
			if !time.Now().Before(deadline) {
				if failure := identifierListenerCallFailure(r.t, http.MethodGet, proc.url("/healthz"), err); failure != "" {
					r.t.Fatal(failure)
				}
			}
			return err.Error(), false
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		hz, err := parseNativeListenerHealthz(body)
		if resp.StatusCode == http.StatusOK && err == nil && hz.Status == "healthy" && hz.SessionCacheReady {
			state, healthz = "healthy", httpAnswer{status: resp.StatusCode, header: resp.Header, body: body}
			return "", true
		}
		return fmt.Sprintf("healthz status=%d", resp.StatusCode), false
	})
	r4PreparedEvidence(r.t, []string{"D24"}, fmt.Sprintf("role=%s native listener with lone-CR machine id state=%s exit=%d", r.obs.Role, state, exit))
	if state != "healthy" {
		r4PreparedObserveRow(r.obs, "admission", "machine-id-listener", map[string]any{"exit": json.Number(strconv.Itoa(exit))})
		return
	}
	r4PreparedObserveListenerAnswer(r.t, r.obs, "machine-id-listener", http.MethodGet, r4PreparedListenerOwn{stream: r4PreparedStreamIdentity(r.t, s)}, healthz, time.Now())
	r.t.Cleanup(func() {
		if !proc.dumpSent.Load() {
			proc.Terminate(r.t)
		}
	})
	const sessionID = "r4p-roster-exact-machine"
	body := map[string]any{
		"session_id": sessionID, "dir": "/work/" + sessionID, "host": "r4-host", "title": "R4 " + sessionID,
		"topics": []string{"notifications.agent." + sessionID}, "capabilities": []string{"aside"},
		"delivery": map[string]bool{"consumer": true},
	}
	window := beginR4Window(r.t, s.Pool, r.obs.Role+" machine-id registration")
	before := r4PreparedStreamHead(r.t, s)
	ans := doHTTPRequest(r.t, s.DirectHTTP, http.MethodPost, proc.url("/v1/interests/subscribe"), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, r4PreparedJSON(r.t, body))
	end := time.Now()
	r4PreparedRosterAdmission(r.t, r.obs, "register:"+sessionID, http.MethodPost, r4PreparedRosterOwn(r.t, s, before), ans, end, window.end(r.t))
	r4PreparedKeepSent(r.obs, "register:"+sessionID, r4ListenerSubscribeSent(body))
	if ans.status == http.StatusOK {
		r.admitted = append(r.admitted, sessionID)
	}
}

// read sends one GET of path, on the route pattern names, and adds its answer with the exchange it
// came back on (r4PreparedObserveCallAnswer), its window and the listener session reads it made to
// the run's observation as step.
func (r *r4PreparedRosterRun) read(step string, s *r4PreparedStack, path, pattern string) httpAnswer {
	r.t.Helper()
	before := r.hook.reads.Load()
	win := identifierTimeWindow{Start: time.Now()}
	ans, exchange, clocks, effects := s.windowedCallExchanged(r.t, credPersonalPerson, http.MethodGet, path, "", nil)
	win.End = time.Now()
	r4PreparedObserveCallAnswer(r.obs, step, s, http.MethodGet, path, pattern, ans, win, clocks, exchange)
	r4ObserveWindow(r.obs, step, r4PreparedWindowSettings(effects, s))
	r.obs.Probes[step+"|listener_session_reads"] = r.hook.reads.Load() - before
	return ans
}

// async starts one agents read of path, on the route pattern names, whose answer the case collects
// (r4PreparedObserveCallAnswer) once done closes, and opens its R4 window; the case closes the
// window with end once the read and every write the case waits for after it are done, and the
// window's rows go on the read's answer. The answer records no exchange, so it keeps exact framing:
// each read a case holds is of /api/v1/agents, a route whose framing nothing derives.
func (r *r4PreparedRosterRun) async(step string, s *r4PreparedStack, path, pattern string, ctx context.Context) (done <-chan struct{}, end func()) {
	closed := make(chan struct{})
	req := r4PreparedRequest(r.t, s, http.MethodGet, path).WithContext(ctx)
	window := beginR4Window(r.t, s.Pool, r.obs.Role+" held agents read")
	identifierRecordPresentation(req.URL.String(), req.Header)
	win := identifierTimeWindow{Start: time.Now()}
	observe := func(ans httpAnswer) {
		r4PreparedObserveCallAnswer(r.obs, step, s, http.MethodGet, path, pattern, ans, identifierTimeWindow{Start: win.Start, End: time.Now()}, nil, nil)
	}
	go func() {
		defer close(closed)
		resp, err := s.DirectHTTP.Do(req)
		if err != nil {
			observe(httpAnswer{})
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		observe(httpAnswer{status: resp.StatusCode, header: resp.Header, body: body})
	}()
	return closed, func() { r4ObserveWindow(r.obs, step, r4PreparedWindowSettings(window.end(r.t), s)) }
}

func (r *r4PreparedRosterRun) rows(table string, s *r4PreparedStack) {
	r4PreparedObserveRows(r.t, r.obs, table, []string{"id"}, s, `
		select row_to_json(r)::text from (
			select id, answered, sessions, sent_at,
			       case when answered then (expires_at - sent_at)::text end as lifetime,
			       reason, retry_after, reason_sent_at = sent_at as reason_current
			from route_roster
		) r`)
}

// r4PreparedRosterStatesReads are the agent states reads of each roster step, by the suffix of
// their answer's name, each sent on its route's pattern with the admitted sessions' ids as its query.
var r4PreparedRosterStatesReads = []struct{ suffix, pattern string }{
	{"states", "/api/v2/agents/states"}, {"states-v1", "/api/v1/agents/states"},
}

// reads is one step's every copy of the roster: the v1 and v2 agents lists, the v1 and v2 agent
// states of every admitted session, and the stored route_roster row after them.
func (r *r4PreparedRosterRun) reads(step string, s *r4PreparedStack) {
	r.read(step+"|v1", s, "/api/v1/agents", "/api/v1/agents")
	r.read(step+"|v2", s, "/api/v2/agents", "/api/v2/agents")
	query := url.Values{}
	for _, id := range r.admitted {
		query.Add("id", id)
	}
	for _, states := range r4PreparedRosterStatesReads {
		r.read(step+"|"+states.suffix, s, states.pattern+"?"+query.Encode(), states.pattern)
	}
	r.rows(step+"|route_roster", s)
}

func r4PreparedRoster(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	raw := r4ExpectsRaw(h)
	sessions := r4PreparedRosterSessions(name)
	h.Rig.protectTokens(r4PreparedRosterProtected(sessions)...)

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs, _ = r4PreparedRosterObserve(t, h, *roles.Warning, *roles.Warning, name, sessions)
	}
	var bFixture identifierWToBFixture
	if roles.Base != nil {
		bObs, bFixture = r4PreparedRosterObserve(t, h, *roles.Base, *roles.Base, name, sessions)
	}
	writer := roles.Head
	if name == "pre-H-row" && roles.Base != nil {
		writer = *roles.Base
	}
	hObs, hFixture := r4PreparedRosterObserve(t, h, roles.Head, writer, name, sessions)

	r4PreparedRosterCheckModels(t, name, raw, wObs, bObs, hObs)
	for _, obs := range []*r4Observation{wObs, bObs, hObs} {
		r4PreparedRosterCheckETags(t, name, obs)
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	left, leftMachine := bObs, "B"
	if left == nil {
		left, leftMachine = wObs, "W"
	}
	var permitted []r4PermittedTransform
	for _, session := range sessions {
		for index, value := range session.prepared() {
			for _, permit := range r4PreparedPermitCopies("P15-"+r4PreparedRosterMembers[index], left, value) {
				if r4PreparedRosterPrepares(permit.Location) {
					permitted = append(permitted, permit)
				}
			}
		}
	}
	if writer.Name != roles.Head.Name {
		// B stored the roster row the head's reader serves and then refreshes.
		permitted = r4PreparedWithoutStoredImages(permitted, "route_roster")
	}
	// Each listener names its rows with the machine id its stack configured from the writer's role
	// (startNativeListenerProcess), so the programs' machine ids are known before any answer.
	machineOf := func(writerRole string) string {
		return "idref-" + strings.ToLower(writerRole+"-roster-"+name)
	}
	// The list holds B's new agents routes to the roster B's listener stand-in answered, to its
	// Retry-After and to the status it refuses the list with; production mode compares W with the
	// head, so there the head's stand-in's.
	rightFixture := bFixture
	if bObs == nil {
		rightFixture = hFixture
	}
	wToB := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
		c.Fixture.Roster, c.Fixture.RetryAfter = rightFixture.Roster, rightFixture.RetryAfter
		c.Fixture.SessionListStatus = rightFixture.SessionListStatus
		c.Fixture.RoleClaims = rightFixture.RoleClaims
	})
	bToH := r4ComparisonConfig{Permitted: permitted}
	if bObs != nil {
		for _, label := range slices.Sorted(maps.Keys(bFixture.RoleClaims)) {
			if right, granted := hFixture.RoleClaims[label]; granted {
				r4NativeBindClaimMember(t, &bToH, "$.holder_epoch", "envoy_roles holder_epoch",
					strconv.FormatUint(bFixture.RoleClaims[label].HolderEpoch, 10), strconv.FormatUint(right.HolderEpoch, 10), label)
			}
		}
	}
	for _, pair := range []struct {
		cfg                       *r4ComparisonConfig
		left, right               *r4Observation
		leftMachine, rightMachine string
	}{
		{&wToB, wObs, bObs, machineOf("W"), machineOf("B")},
		{&bToH, left, hObs, machineOf(leftMachine), machineOf(writer.Name)},
	} {
		if pair.left == nil || pair.right == nil {
			continue
		}
		if err := r4PreparedRosterBindGenerated(pair.cfg, pair.left, pair.right, pair.leftMachine, pair.rightMachine); err != nil {
			t.Errorf("roster/%s: %s-to-%s generated values do not pair: %v", name, pair.left.Role, pair.right.Role, err)
		}
	}
	if bObs == nil {
		for answerName, answer := range hObs.Answers {
			if r4PreparedRosterPrepares(r4JSONLocation(answerName, "$")) && r4PreparedRosterPreparedHoldsLoneCR(answer.Body) {
				t.Errorf("roster/%s: P answer %s serves a prepared member with a raw lone CR", name, answerName)
			}
		}
	}
	r4PreparedCompareFor(t, h, "roster/"+name, wObs, nil, bObs, hObs, wToB, bToH)
}

// r4PreparedRosterTagged names the agents answers the conditional-read layer may tag.
func r4PreparedRosterTagged(answerName string) bool {
	return strings.HasSuffix(answerName, "|v1") || strings.HasSuffix(answerName, "|v2") || strings.HasSuffix(answerName, "|states") || strings.HasSuffix(answerName, "|states-v1")
}

// r4PreparedBodyTag is the tag Dispatch's conditional-read layer derives for an answer: the quoted
// hex SHA-256 of the bytes it sends (api/conditional_reads.go, taggingWriter.finish and quotedTag),
// which are after any content coding and exclude HTTP chunk framing.
func r4PreparedBodyTag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// r4PreparedRosterCheckETags holds every tagged agents answer of obs to the tag derived from its own
// held bytes, whether or not another program's tag is equal, so a body a preparation changed must
// carry its own body's tag. The client asks for no content coding, so the observed body is the
// sent bytes. An answer other than a 200 carries neither a tag nor the tagged Cache-Control, since
// the layer holds and tags only a 200 JSON answer and these routes set no tag of their own.
func r4PreparedRosterCheckETags(t *testing.T, name string, obs *r4Observation) {
	t.Helper()
	if obs == nil {
		return
	}
	for answerName, answer := range obs.Answers {
		if !r4PreparedRosterTagged(answerName) {
			continue
		}
		tag := answer.Header.Get("ETag")
		if answer.Status != http.StatusOK {
			if tag != "" || answer.Header.Get("Cache-Control") != "" {
				t.Errorf("roster/%s %s on %s: status %d carries ETag %q and Cache-Control %q", name, answerName, obs.Role, answer.Status, tag, answer.Header.Get("Cache-Control"))
			}
			continue
		}
		if tag == "" {
			r4PreparedEvidence(t, []string{"D24"}, fmt.Sprintf("case=%s role=%s answer=%s untagged 200", name, obs.Role, answerName))
			continue
		}
		if want := r4PreparedBodyTag(answer.Body); tag != want {
			t.Errorf("roster/%s %s on %s: ETag %s is not the SHA-256 of the answer's own body (%s)", name, answerName, obs.Role, tag, want)
		}
	}
}

// tagStates reads each agents route of one step again in the layer's other answer
// states and holds each state to its own derivation: a conditional read that names the plain tag
// answers 304 with that tag, the tagged Cache-Control and no body, Content-Type, Content-Encoding
// or Content-Length; a gzip read's tag is the hash of its gzip bytes, which decode to the plain
// body; a HEAD read carries the plain body's tag and no body. An untagged route is recorded and its
// tag states are left unexercised.
func (r *r4PreparedRosterRun) tagStates(s *r4PreparedStack) {
	t := r.t
	t.Helper()
	query := url.Values{}
	for _, id := range r.admitted {
		query.Add("id", id)
	}
	for _, route := range []struct{ name, path string }{
		{"v1", "/api/v1/agents"}, {"v2", "/api/v2/agents"}, {"states", "/api/v2/agents/states?" + query.Encode()},
		{"states-v1", "/api/v1/agents/states?" + query.Encode()},
	} {
		plain := s.call(t, credPersonalPerson, http.MethodGet, route.path, "", nil)
		tag := plain.header.Get("ETag")
		if plain.status != http.StatusOK || tag == "" {
			r4PreparedEvidence(t, []string{"D24"}, fmt.Sprintf("role=%s route=%s status=%d tagged=%t: conditional, gzip and HEAD states unexercised", r.obs.Role, route.name, plain.status, tag != ""))
			continue
		}
		if want := r4PreparedBodyTag(plain.body); tag != want {
			t.Errorf("%s %s plain: ETag %s is not the hash of its body (%s)", r.obs.Role, route.name, tag, want)
		}
		conditional := s.call(t, credPersonalPerson, http.MethodGet, route.path, "", http.Header{"If-None-Match": {tag}})
		if conditional.status != http.StatusNotModified || len(conditional.body) != 0 || conditional.header.Get("ETag") != tag ||
			conditional.header.Get("Cache-Control") != "private, no-cache" ||
			conditional.header.Get("Content-Type") != "" || conditional.header.Get("Content-Encoding") != "" || conditional.header.Get("Content-Length") != "" {
			t.Errorf("%s %s conditional: status=%d body=%d etag=%q cache-control=%q type=%q encoding=%q length=%q", r.obs.Role, route.name,
				conditional.status, len(conditional.body), conditional.header.Get("ETag"), conditional.header.Get("Cache-Control"),
				conditional.header.Get("Content-Type"), conditional.header.Get("Content-Encoding"), conditional.header.Get("Content-Length"))
		}
		gzipped := s.call(t, credPersonalPerson, http.MethodGet, route.path, "", http.Header{"Accept-Encoding": {"gzip"}})
		coding := gzipped.header.Get("Content-Encoding")
		if want := r4PreparedBodyTag(gzipped.body); gzipped.header.Get("ETag") != want {
			t.Errorf("%s %s gzip: ETag %s is not the hash of its %q bytes (%s)", r.obs.Role, route.name, gzipped.header.Get("ETag"), coding, want)
		}
		if coding == "gzip" {
			reader, err := gzip.NewReader(bytes.NewReader(gzipped.body))
			decoded, readErr := io.ReadAll(reader)
			if err != nil || readErr != nil || !bytes.Equal(decoded, plain.body) {
				t.Errorf("%s %s gzip: the gzip bytes do not decode to the plain body (err=%v read=%v)", r.obs.Role, route.name, err, readErr)
			}
		}
		head := s.call(t, credPersonalPerson, http.MethodHead, route.path, "", nil)
		if head.status != http.StatusOK || len(head.body) != 0 || head.header.Get("ETag") != tag {
			t.Errorf("%s %s HEAD: status=%d body=%d etag=%q, want 200, no body and the plain tag %s", r.obs.Role, route.name, head.status, len(head.body), head.header.Get("ETag"), tag)
		}
		r4PreparedEvidence(t, []string{"D24"}, fmt.Sprintf("role=%s route=%s tag states exercised: plain 200, conditional 304, gzip (coding=%q), HEAD", r.obs.Role, route.name, coding))
	}
}

// r4PreparedRosterPrepares reports whether a location is a copy P15 prepares: a roster the
// program fetched from the listener itself. A row that B wrote and its copies (steps named
// stored...), the native listener's own answers (its admissions and refusals of registrations and
// role claims, and the lone-CR machine listener's /healthz or exit) and the transient subscriber
// list, which reads the listener directly, stay exact. A row a window changed goes by the answer
// whose window it is, a row the case read by its table.
func r4PreparedRosterPrepares(location r4Location) bool {
	name := location.Answer
	if name == "" {
		name = location.Table
	}
	listener := location.Kind != r4LocTableColumn &&
		(strings.HasPrefix(name, "register:") || strings.HasPrefix(name, "role:") || name == "machine-id-listener")
	return !listener && name != "admission" && !strings.HasPrefix(name, "stored") && !strings.HasPrefix(name, "subscribers")
}

func r4PreparedRosterPreparedHoldsLoneCR(body []byte) bool {
	var rows []map[string]any
	if json.Unmarshal(body, &rows) != nil {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		if json.Unmarshal(body, &page) != nil {
			return false
		}
		rows = page.Items
	}
	for _, row := range rows {
		title, _ := row["title"].(string)
		dir, _ := row["dir"].(string)
		place, _ := row["tmux_place"].(map[string]any)
		window, _ := place["window_name"].(string)
		layout, _ := place["layout"].(string)
		for _, value := range []string{title, dir, window, layout} {
			if r4PreparedHoldsLoneCR(value) {
				return true
			}
		}
	}
	return false
}

func r4PreparedRosterBindGenerated(cfg *r4ComparisonConfig, left, right *r4Observation, leftMachine, rightMachine string) error {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	var walk func(path string, l, r any, ids map[string]string) error
	walk = func(path string, l, r any, ids map[string]string) error {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok {
				return nil
			}
			for key, member := range lv {
				other, ok := rv[key]
				if !ok {
					continue
				}
				ls, lsok := member.(string)
				rs, rsok := other.(string)
				if key == "machine_id" && lsok && rsok && ls != rs {
					if ls != leftMachine || rs != rightMachine {
						return fmt.Errorf("%s.machine_id is not the two listeners' configured machine ids", path)
					}
					ids[path+"."+key] = "listener ENVOY_MACHINE_ID"
					if err := cfg.IDBinder.BindPair(ls, rs, "listener ENVOY_MACHINE_ID"); err != nil {
						return err
					}
					continue
				}
				if err := walk(path+"."+key, member, other, ids); err != nil {
					return err
				}
			}
		case []any:
			rv, ok := r.([]any)
			if !ok {
				return nil
			}
			for index := range min(len(lv), len(rv)) {
				if err := walk(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index], ids); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for name, leftAnswer := range left.Answers {
		rightAnswer, ok := right.Answers[name]
		if !ok {
			continue
		}
		lb, lerr := decodeStrictJSON(leftAnswer.Body)
		rb, rerr := decodeStrictJSON(rightAnswer.Body)
		if lerr != nil || rerr != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.IDPaths == nil {
			answerCfg.IDPaths = map[string]string{}
		}
		if err := walk("$", lb, rb, answerCfg.IDPaths); err != nil {
			return fmt.Errorf("answer %s: %w", name, err)
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
	for table, leftRows := range left.Tables {
		rightRows := right.Tables[table]
		for index := range min(len(leftRows), len(rightRows)) {
			root := fmt.Sprintf("table:%s[%s]", table, leftRows[index].Key)
			for column, value := range leftRows[index].Columns {
				if err := walk(root+"."+column, value, rightRows[index].Columns[column], cfg.TableIDPaths); err != nil {
					return fmt.Errorf("table %s: %w", table, err)
				}
			}
		}
	}
	return nil
}

// r4PreparedRosterRetryAfter is the Retry-After the refill case's listener stand-in sends with its
// refusal of the session list.
const r4PreparedRosterRetryAfter = "7"

// r4PreparedRosterSilenceStatus is the status, with no body, the silence case's listener stand-in
// answers each session-list read with.
const r4PreparedRosterSilenceStatus = http.StatusBadGateway

// r4PreparedRosterObserve is role's observation of roster case name, with writer storing the
// roster where it differs, and the fixture values the compatibility list reads from the case's
// listener stand-in: every session row the listener holds at the case's end, as its own GET
// /v1/sessions answers them, the Retry-After its refusal sends ("" where it sends none) and the
// status of its bodiless refusal (zero where it sends none).
func r4PreparedRosterObserve(t *testing.T, h *identifierRefusalsHarness, role, writer r4PreparedRole, name string, sessions []r4PreparedRosterSession) (*r4Observation, identifierWToBFixture) {
	t.Helper()
	obs := r4PreparedNewObservation(role.Name)
	var fixture identifierWToBFixture
	env := map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_ROSTER_TTL": "1h"}
	switch name {
	case "uncached":
		env["DISPATCH_TEST_ROSTER_UNCACHED"] = "1"
	case "ttl":
		env["DISPATCH_TEST_ROUTE_ROSTER_TTL"] = "2s"
	}
	a := r4PreparedStart(t, h, writer, r4PreparedStackOptions{Listener: true, Env: env, Label: "roster-" + name})
	defer a.stop(t)
	// Each Dispatch process of the case by the part it plays, which names its log streams.
	processes := map[string]*r4PreparedStack{"process": a}
	hook := &r4PreparedRosterHook{}
	a.Hook.Set(hook.serve)
	run := &r4PreparedRosterRun{t: t, obs: obs, hook: hook}

	issueKey := ""
	if name == "transient-subscriber" {
		issueKey = r4PreparedCreateIssue(t, a, "R4 roster subscriber")
	}
	for _, session := range sessions {
		if session.late {
			continue
		}
		fields := session.fields()
		if issueKey != "" && session.id == "r4p-roster-lone" {
			fields["topics"] = []string{"notifications.agent." + session.id, "notifications.dispatch.issue." + issueKey + ".>"}
		}
		run.register(a, session.id, session.id, fields)
	}
	for _, form := range r4PreparedRosterIDForms {
		run.register(a, form.label, form.id, map[string]any{"title": "R4 id form " + form.label})
	}
	run.claim(a, "clean", "r4p-roster-plain", "r4-roster-role")
	run.claim(a, "lone-cr", "r4p-roster-plain", r4PreparedRosterLoneRole)
	if name == "exact-members" {
		run.machineListener(a, writer.Input)
	}
	ctx := context.Background()

	switch name {
	case "first-fetch", "shared-name", "layout":
		run.reads("first", a)
		if name == "first-fetch" {
			run.tagStates(a)
		}
	case "exact-members":
		run.reads("first", a)
		for _, id := range run.admitted {
			run.read("known|"+strconv.Itoa(len(id))+"|"+r4PreparedDigest(id)[:12], a, "/api/v1/agents/known?id="+url.QueryEscape(id), "/api/v1/agents/known")
		}
	case "own-cache":
		run.reads("fetch", a)
		run.reads("own", a)
	case "other-process":
		second := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-other"})
		defer second.stop(t)
		processes["other"] = second
		run.reads("fetch", a)
		run.reads("other", second)
	case "known-title":
		run.reads("fetch", a)
		for _, session := range sessions {
			run.read("known|"+session.id, a, "/api/v1/agents/known?id="+url.QueryEscape(session.id), "/api/v1/agents/known")
		}
	case "uncached":
		run.reads("uncached", a)
		run.read("uncached-again|v1", a, "/api/v1/agents", "/api/v1/agents")
	case "drain":
		held, _, release := hook.holdAll()
		defer release()
		done, end := run.async("drain|v1", a, "/api/v1/agents", "/api/v1/agents", ctx)
		<-held
		// The read's shared fetch is held; the drain asks the listener on the read's own request,
		// which this hook no longer holds.
		hook.set(nil)
		a.Process.Terminate(t)
		<-done
		release()
		a.Process.WaitExit(t, "roster drain stop")
		end()
	case "late-loser":
		second := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-winner"})
		defer second.stop(t)
		processes["winner"] = second
		held, release := hook.holdFirstAnswered(a.Probes.ListenerProxy.URL())
		defer release()
		done, end := run.async("late|v1", a, "/api/v1/agents", "/api/v1/agents", ctx)
		<-held
		for _, session := range sessions {
			if session.late {
				run.register(a, session.id, session.id, session.fields())
			}
		}
		// The other process's fetch starts after the held one and stores first, so the held
		// fetch's candidate, the list before the late registration, loses on sent_at.
		run.reads("winner", second)
		release()
		<-done
		end()
		run.rows("late|route_roster", a)
	case "winner-read-failure":
		held, _, release := hook.holdAll()
		defer release()
		done, end := run.async("candidate|v1", a, "/api/v1/agents", "/api/v1/agents", ctx)
		<-held
		// A newer row whose one session cannot decode: the held fetch loses the sent_at race, and
		// its read of that winner fails, so it serves its own candidate. The row expires as the
		// product stores an answered row, its sent_at plus the stack's TTL (bindRosterExpiry).
		ttl, err := identifierSettingDuration(a.env, identifierRouteRosterTTLSetting, identifierRouteRosterTTL)
		if err != nil {
			t.Fatalf("roster/%s TTL setting: %v", name, err)
		}
		if _, err := a.Pool.Exec(ctx, `
			insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":123}]'::jsonb, now(), now() + make_interval(secs => $1::float8))
			on conflict (id) do update set answered = true, sessions = excluded.sessions,
				sent_at = excluded.sent_at, expires_at = excluded.expires_at`, ttl.Seconds()); err != nil {
			t.Fatalf("seed unreadable winner: %v", err)
		}
		release()
		<-done
		end()
		run.rows("candidate|route_roster", a)
	case "store-failure":
		if _, err := a.Pool.Exec(ctx, `
			create or replace function r4p15_refuse_roster() returns trigger language plpgsql as $$
			begin raise exception 'r4p15 roster store refused'; end $$;
			create trigger r4p15_refuse_roster_tr before insert or update on route_roster
				for each row execute function r4p15_refuse_roster();`); err != nil {
			t.Fatalf("install roster store refusal: %v", err)
		}
		second := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-store-fail-other"})
		defer second.stop(t)
		processes["other"] = second
		run.reads("refused", a)
		run.read("refused-again|v1", a, "/api/v1/agents", "/api/v1/agents")
		run.reads("refused-other", second)
	case "pre-H-row":
		// The writer is B, or the role itself where no B runs: it stores the row the reader, a
		// process of the role under test on the same database, serves until the row's refresh.
		run.reads("stored-by-writer", a)
		reader := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-reader"})
		defer reader.stop(t)
		processes["reader"] = reader
		run.reads("stored", reader)
		if _, err := a.Pool.Exec(ctx, `update route_roster set expires_at = sent_at`); err != nil {
			t.Fatalf("expire stored roster: %v", err)
		}
		run.reads("refresh", reader)
	case "ttl":
		run.reads("fetch", a)
		r4PreparedPoll(t, "stored roster expiry", r4PreparedWait, func() (string, bool) {
			var expired bool
			_ = a.Pool.QueryRow(ctx, `select expires_at < now() from route_roster`).Scan(&expired)
			return "not expired", expired
		})
		run.reads("refresh", a)
	case "silence", "refill":
		hook.set(func(w http.ResponseWriter, r *http.Request) bool {
			if !r4PreparedIsSessionList(r) {
				return false
			}
			if name == "refill" {
				w.Header().Set("Retry-After", r4PreparedRosterRetryAfter)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"the session list is refilling","code":"refilling"}`))
				return true
			}
			w.WriteHeader(r4PreparedRosterSilenceStatus)
			return true
		})
		run.reads("silent", a)
	case "cancel":
		held, _, release := hook.holdAll()
		cancelCtx, cancel := context.WithCancel(ctx)
		done, end := run.async("cancelled|v1", a, "/api/v1/agents", "/api/v1/agents", cancelCtx)
		<-held
		cancel()
		<-done
		release()
		r4PreparedPoll(t, "cancelled read's fetch storing the roster", r4PreparedWait, func() (string, bool) {
			var stored bool
			_ = a.Pool.QueryRow(ctx, `select exists (select 1 from route_roster)`).Scan(&stored)
			return "no stored roster", stored
		})
		// The cancelled read has no answer of its own to compare; its window's rows are compared.
		delete(obs.Answers, "cancelled|v1")
		end()
		run.rows("cancelled|route_roster", a)
		run.reads("after", a)
	case "lifetime":
		// The case tests a process stopped while its read is held: the read is seen held at the
		// hook before the stop, and let go only once the stop has ended it there.
		held, ended, release := hook.holdAll()
		defer release()
		done, end := run.async("lifetime|v1", a, "/api/v1/agents", "/api/v1/agents", ctx)
		select {
		case <-held:
		case <-time.After(r4PreparedWait):
			t.Fatalf("roster/lifetime setup: %s's agents read was not seen held at the listener hook before the stop", role.Name)
		}
		a.Process.Terminate(t)
		select {
		case <-ended:
		case <-time.After(r4PreparedWait):
			t.Fatalf("roster/lifetime setup: %s's stop did not end its held read", role.Name)
		}
		release()
		<-done
		a.Process.WaitExit(t, "roster lifetime stop")
		end()
		run.rows("lifetime|route_roster", a)
	case "transient-subscriber":
		run.reads("fetch", a)
		run.read("subscribers|v1", a, "/api/v1/issues/"+url.PathEscape(issueKey)+"/subscribers", "/api/v1/issues/{key}/subscribers")
		run.read("subscribers|v2", a, "/api/v2/issues/"+url.PathEscape(issueKey)+"/subscribers", "/api/v2/issues/{key}/subscribers")
	default:
		t.Fatalf("unknown roster case %s", name)
	}
	for part, s := range processes {
		lines := map[string]string{}
		for stream, msg := range r4PreparedRosterLines {
			lines[part+"|"+stream] = msg
		}
		r4PreparedObserveLines(t, obs, s, 0, lines)
	}
	r4PreparedObserveSources(t, obs, a)
	switch name {
	case "refill":
		fixture.RetryAfter = r4PreparedRosterRetryAfter
	case "silence":
		fixture.SessionListStatus = r4PreparedRosterSilenceStatus
	}
	roster := r4PreparedListenerRead(t, a, "/v1/sessions?include=unresponsive")
	rows, err := decodeStrictJSON(roster.body)
	list, isList := rows.([]any)
	if roster.status != http.StatusOK || err != nil || !isList {
		t.Fatalf("roster/%s: %s's listener session list status=%d err=%v", name, role.Name, roster.status, err)
	}
	for _, row := range list {
		session, _ := row.(map[string]any)
		fixture.Roster = append(fixture.Roster, session)
	}
	fixture.RoleClaims = run.claims
	return obs, fixture
}

// r4PreparedRosterLines are the lines Dispatch logs as it reads and stores the route roster
// (api/issue_route_status.go) and as a roster read fails its handler (api/handler_errors.go).
var r4PreparedRosterLines = map[string]string{
	"roster-store":   "dispatch: store the listener's answer; this process alone reads it",
	"routes-unknown": "dispatch: routes read unknown",
	"handler-fault":  "dispatch: API handler failed",
}

// r4PreparedRosterCheckModels runs the web app's own machine-page and Agents-filter functions over
// every v1 agents answer: the machine list, each machine's address, Agents link, filter, grouping
// (sharedName among it), window choices and each layout's parse. H's model must be the model of
// B's answer (W's in production mode, which runs no B) with the four prepared members written as
// the preparation writes them, except where the answer served a row B stored; W's must be B's.
// Where raw is set, the rehearsal head's model must be the model of B's answer as B served it.
func r4PreparedRosterCheckModels(t *testing.T, name string, raw bool, w, b, h *r4Observation) {
	t.Helper()
	left := b
	if left == nil {
		left = w
	}
	for answerName, hAnswer := range h.Answers {
		// The subscribers list is not an agents list; the machine pages never read it.
		if !strings.HasSuffix(answerName, "|v1") || strings.HasPrefix(answerName, "subscribers") || hAnswer.Status != http.StatusOK {
			continue
		}
		base, baseRole := hAnswer.Body, h.Role
		if left != nil {
			lAnswer, ok := left.Answers[answerName]
			if !ok || lAnswer.Status != http.StatusOK {
				continue
			}
			base, baseRole = lAnswer.Body, left.Role
			if b != nil && w != nil {
				if wAnswer, ok := w.Answers[answerName]; ok && wAnswer.Status == http.StatusOK {
					wModel, bModel := r4PreparedMachineModel(t, wAnswer.Body), r4PreparedMachineModel(t, lAnswer.Body)
					if !bytes.Equal(wModel, bModel) {
						t.Errorf("roster/%s %s: the machine pages' model of W's agents (sha=%s) is not B's (sha=%s)", name, answerName, r4PreparedDigest(string(wModel))[:16], r4PreparedDigest(string(bModel))[:16])
					}
				}
			}
		}
		want := base
		prepares := r4PreparedRosterPrepares(r4JSONLocation(answerName, "$"))
		if prepares && !raw {
			want = r4PreparedRosterPrepareAgents(t, base)
		}
		got, wantModel := r4PreparedMachineModel(t, hAnswer.Body), r4PreparedMachineModel(t, want)
		if !bytes.Equal(got, wantModel) {
			if prepares && raw {
				rules := make([]string, len(r4PreparedRosterMembers))
				for index, member := range r4PreparedRosterMembers {
					rules[index] = "P15-" + member
				}
				t.Errorf("roster/%s %s: kept protection (R4 rules %s): the machine pages' model of %s's agents (sha=%s) is not the model of %s's agents as served (sha=%s)", name, answerName, strings.Join(rules, ", "), h.Role, r4PreparedDigest(string(got))[:16], baseRole, r4PreparedDigest(string(wantModel))[:16])
			} else {
				t.Errorf("roster/%s %s: the machine pages' model of %s's agents (sha=%s) is not the model of %s's agents with the prepared members (sha=%s)", name, answerName, h.Role, r4PreparedDigest(string(got))[:16], baseRole, r4PreparedDigest(string(wantModel))[:16])
			}
		}
		r4PreparedEvidence(t, []string{"D24"}, fmt.Sprintf("case=%s answer=%s machine model", name, answerName), "model_sha="+r4PreparedDigest(string(got)))
	}
}

// r4PreparedRosterPrepareAgents is a v1 agents answer with each row's title, dir, window name and
// layout as H stores them, each lone CR written as LF.
func r4PreparedRosterPrepareAgents(t *testing.T, body []byte) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var rows []map[string]any
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("decode agents answer: %v", err)
	}
	for _, row := range rows {
		for _, member := range []string{"title", "dir"} {
			if value, ok := row[member].(string); ok {
				row[member] = r4PreparedLineFeeds(value)
			}
		}
		if place, ok := row["tmux_place"].(map[string]any); ok {
			for _, member := range []string{"window_name", "layout"} {
				if value, ok := place[member].(string); ok {
					place[member] = r4PreparedLineFeeds(value)
				}
			}
		}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

const r4PreparedMachineModelScript = `
import { chosenWindowId, machineGrouping, machineList, windowChoice } from "%[1]s/packages/dispatch/web/src/features/machines/machine-model.ts";
import { parseTmuxLayout } from "%[1]s/packages/dispatch/web/src/features/machines/tmux-layout.ts";
import { buildMachinePath, parseMachinePath } from "%[1]s/packages/dispatch/web/src/features/refs/routes.ts";
import { agentsAddress, matchesFilters } from "%[1]s/packages/dispatch/web/src/features/agents/agent-search.ts";

const agents = JSON.parse(await Bun.stdin.text());
const machines = machineList(agents).map((summary) => {
  const grouping = machineGrouping(agents, summary.machine);
  const path = buildMachinePath(summary.machine);
  return {
    summary,
    path,
    parsedPath: parseMachinePath(path) ?? null,
    agentsLink: agentsAddress({ machines: [summary.machine] }),
    filtered: agents
      .filter((agent) => matchesFilters(agent, "live", { groups: [], machines: [summary.machine], roles: [] }, [], []))
      .map((agent) => agent.session_id),
    sharedName: grouping.sharedName,
    noneInTmux: grouping.noneInTmux,
    servers: grouping.servers.map((server) => ({
      host: server.host,
      socket: server.socket,
      serverPid: server.serverPid,
      showHost: server.showHost,
      showPid: server.showPid,
      sessions: server.sessions.map((session) => ({
        name: session.name,
        windows: session.windows.map((window) => {
          const choice = windowChoice(server, window.windowId);
          return {
            windowId: window.windowId,
            windowName: window.windowName,
            layout: window.layout ?? null,
            parsed: window.layout === undefined ? null : parseTmuxLayout(window.layout) ?? null,
            choice,
            chosen: chosenWindowId(choice, server) ?? null,
            panes: window.panes.map((pane) => ({
              paneId: pane.paneId,
              session: pane.session.session_id,
              others: pane.otherSessions.map((other) => other.session_id),
            })),
          };
        }),
      })),
    })),
  };
});
const layouts = agents.map((agent) => ({
  session: agent.session_id,
  parsed: agent.tmux_place?.layout === undefined ? null : parseTmuxLayout(agent.tmux_place.layout) ?? null,
}));
console.log(JSON.stringify({ machines, layouts }));
`

// r4PreparedMachineModel is the web app's machine-page model of one v1 agents answer, computed by
// the app's own modules under Bun.
func r4PreparedMachineModel(t *testing.T, agents []byte) []byte {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the web app's machine-page model: %v", err)
	}
	root := r4PreparedRepoRoot(t)
	script := filepath.Join(t.TempDir(), "machine-model.ts")
	if err := os.WriteFile(script, []byte(fmt.Sprintf(r4PreparedMachineModelScript, root)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bun, script)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(agents)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("machine-page model: %v\n%s", err, stderr.String())
	}
	return bytes.TrimSpace(out)
}

func r4PreparedRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "packages/dispatch/web/src/features/machines/machine-model.ts")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no repository root above the test's directory holds the web app")
		}
		dir = parent
	}
}

func r4PreparedRequest(t *testing.T, s *r4PreparedStack, method, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, s.Process.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = idRefCanonicalHost
	for key, values := range s.credentialHeaders(t, credPersonalPerson, method, path) {
		req.Header[key] = values
	}
	req.Header.Set("User-Agent", s.harness.nextUserAgent("r4p-roster-"+s.Role))
	return req
}

// TestPreparedRosterStatesReadsReachTheListWithTheirRequest holds each roster step's agent states
// reads (r4PreparedRosterStatesReads) to reach the compatibility list with the request each was
// sent as (r4PreparedObserveCallAnswer): the personal person's GET on its states route. W's router
// 404 is then WB-9a's witness of a new read route; a read kept without its request witnesses
// nothing, so WB-9a is never chosen.
func TestPreparedRosterStatesReadsReachTheListWithTheirRequest(t *testing.T) {
	t.Parallel()
	const query = "id=r4p-roster-a"
	stack := &r4PreparedStack{identifierRoleStack: &identifierRoleStack{Process: &dispatchProcess{port: 1}}}
	header := http.Header{"Content-Type": {"application/json"}}
	observe := func(role string, answer func(pattern string) httpAnswer) *r4Observation {
		obs := r4PreparedNewObservation(role)
		for _, states := range r4PreparedRosterStatesReads {
			r4PreparedObserveCallAnswer(obs, "fetch|"+states.suffix, stack, http.MethodGet, states.pattern+"?"+query, states.pattern, answer(states.pattern), identifierTimeWindow{}, nil, nil)
		}
		return obs
	}
	w := observe("W", func(pattern string) httpAnswer {
		code, hint := "NO_ROUTE", "GET /api/v2 lists every route"
		if strings.HasPrefix(pattern, "/api/v1/") {
			code, hint = "NOT_FOUND", "GET /api/v1 lists every route"
		}
		body := `{"code":"` + code + `","error":"no route for GET ` + pattern + `","hint":"` + hint + `"}` + "\n"
		return httpAnswer{status: http.StatusNotFound, header: header, body: []byte(body)}
	})
	b := observe("B", func(string) httpAnswer {
		return httpAnswer{status: http.StatusOK, header: header, body: []byte(`{"items":[],"total":0,"limit":100,"offset":0}` + "\n")}
	})
	listCase := func(w, b *r4Observation) identifierWToBObservationCase {
		cfg := r4WToBForCase("roster/known-title", r4ComparisonConfig{})
		cfg.Mode = compareWToB
		return identifierWToBObservationCaseOf(cfg, *w, *b)
	}
	// witnessed is the answer's case and whether W's answer witnesses WB-9a's new read route.
	witnessed := func(t *testing.T, c identifierWToBObservationCase, name string) (identifierWToBCase, bool) {
		t.Helper()
		answer, ok := identifierWToBObservationAnswer(c, name)
		if !ok {
			t.Fatalf("%s: the list finds the answer on only one side", name)
		}
		_, _, newRead := wtobNewReadAnswers(&answer)
		return answer, newRead
	}
	c, bare := listCase(w, b), listCase(r4PreparedWithoutSent(w), r4PreparedWithoutSent(b))
	for _, states := range r4PreparedRosterStatesReads {
		name := "fetch|" + states.suffix
		answer, newRead := witnessed(t, c, name)
		if r := answer.Request; r.Method != http.MethodGet || r.Pattern != states.pattern || r.Path != states.pattern || r.RawQuery != query || r.Credential != credPersonalPerson {
			t.Errorf("%s reaches the list as %+v, not as the personal person's read it was sent as", name, r)
		}
		if !newRead {
			t.Errorf("%s: W's router 404 must witness WB-9a's new read route", name)
		}
		if _, newRead := witnessed(t, bare, name); newRead {
			t.Errorf("%s kept without its request must witness no new read route", name)
		}
	}
}

// TestPreparedRosterStatesReadsFrameEachBuildByItsOwnBytes holds each roster step's agent states
// reads to reach the W-to-B comparison with the exchange each came back on, as read records it
// (callExchanged, r4PreparedObserveCallAnswer). W's router 404, which fits net/http's buffer and so
// carries its Content-Length, and B's page, which does not and so is chunked, are each held to the
// framing its own bytes give it, and the list leaves no Content-Length difference. A Content-Length
// that B's bytes do not give it still differs, and the same pair kept with no exchange keeps exact
// framing, so its Content-Length presence still differs.
func TestPreparedRosterStatesReadsFrameEachBuildByItsOwnBytes(t *testing.T) {
	t.Parallel()
	stack := &r4PreparedStack{identifierRoleStack: &identifierRoleStack{
		Process: &dispatchProcess{port: 1}, ClockAlignment: &identifierProcessAlignment{GoVersion: identifierFramingServerGo},
	}}
	query := url.Values{}
	var roster []map[string]any
	var items []string
	for i := range 16 {
		id := fmt.Sprintf("r4p-roster-%02d", i)
		query.Add("id", id)
		roster = append(roster, map[string]any{
			"session_id": id, "title": "R4 roster session " + id, "dir": "/work/" + id, "machine_id": "r4p-machine", "host": "r4p-host",
			"roles": []any{}, "capabilities": []any{"btw"}, "state": "live", "last_seen": json.Number("1797571690734"),
		})
		items = append(items, `{"session_id":"`+id+`","title":"R4 roster session `+id+`","dir":"/work/`+id+
			`","machine_id":"r4p-machine","host":"r4p-host","roles":[],"capabilities":["btw"],"state":"live","last_seen":null}`)
	}
	page := []byte(`{"items":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `,"limit":100,"offset":0}` + "\n")
	if len(page) <= identifierBufferBeforeChunkingLength {
		t.Fatalf("B's page is %d bytes, which net/http's buffer holds whole", len(page))
	}
	observe := func(role string, answer func(pattern string) (httpAnswer, []string)) *r4Observation {
		obs := r4PreparedNewObservation(role)
		for _, states := range r4PreparedRosterStatesReads {
			path := states.pattern + "?" + query.Encode()
			ans, transferEncoding := answer(states.pattern)
			exchange := stack.beginClockBracket(t, http.MethodGet, path).exchanged(http.Header{}, transferEncoding)
			if exchange.Route != states.pattern {
				t.Fatalf("GET %s reaches framed route %q, want %q", states.pattern, exchange.Route, states.pattern)
			}
			r4PreparedObserveCallAnswer(obs, "fetch|"+states.suffix, stack, http.MethodGet, path, states.pattern, ans, identifierTimeWindow{}, nil, exchange)
		}
		return obs
	}
	w := observe("W", func(pattern string) (httpAnswer, []string) {
		code, hint, header := "NO_ROUTE", "GET /api/v2 lists every route", http.Header{"Link": {wtobLinkV2ServiceDesc}}
		if strings.HasPrefix(pattern, "/api/v1/") {
			code, hint, header = "NOT_FOUND", "GET /api/v1 lists every route", http.Header{"Deprecation": {wtobDeprecation}, "Link": {wtobLinkV1Index}}
		}
		body := `{"code":"` + code + `","error":"no route for GET ` + pattern + `","hint":"` + hint + `"}` + "\n"
		header.Set("Content-Type", "application/json")
		header.Set("Content-Length", strconv.Itoa(len(body)))
		header.Set("X-Content-Type-Options", "nosniff")
		return httpAnswer{status: http.StatusNotFound, header: header, body: []byte(body)}, nil
	})
	// pageAnswer is B's tagged page on each states route: chunked, or where sized, with the
	// Content-Length of its bytes.
	pageAnswer := func(sized bool) func(pattern string) (httpAnswer, []string) {
		return func(pattern string) (httpAnswer, []string) {
			header := http.Header{"Link": {wtobLinkV2ServiceDesc}, "Vary": slices.Clone(wtobVaryLines)}
			if strings.HasPrefix(pattern, "/api/v1/") {
				header.Set("Deprecation", wtobDeprecation)
				header.Set("Link", `</api/v2/agents/states>; rel="successor-version"`)
			}
			header.Set("Cache-Control", "private, no-cache")
			header.Set("Content-Type", "application/json")
			header.Set("Etag", computeBodyETag(page))
			header.Set("X-Content-Type-Options", "nosniff")
			var transferEncoding []string
			if sized {
				header.Set("Content-Length", strconv.Itoa(len(page)))
			} else {
				transferEncoding = []string{"chunked"}
			}
			return httpAnswer{status: http.StatusOK, header: header, body: page}, transferEncoding
		}
	}
	compare := func(left, right *r4Observation) identifierComparisonResult {
		cfg := r4WToBForCase("roster/known-title", r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
			c.Fixture.Roster = roster
		}))
		cfg.Mode = compareWToB
		return compareR4ObservationsUnrecorded(*left, *right, cfg)
	}
	// differs reports whether res differs at every states read for reason.
	differs := func(res identifierComparisonResult, reason string) bool {
		for _, states := range r4PreparedRosterStatesReads {
			prefix := "answer:fetch|" + states.suffix + ": "
			if !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, prefix) && strings.Contains(d, reason) }) {
				return false
			}
		}
		return !res.Equal
	}
	unexchanged := func(obs *r4Observation) *r4Observation {
		out := *obs
		out.Answers = make(map[string]identifierObservedAnswer, len(obs.Answers))
		for name, answer := range obs.Answers {
			answer.Exchange = nil
			out.Answers[name] = answer
		}
		return &out
	}

	chunked := observe("B", pageAnswer(false))
	res := compare(w, chunked)
	if !res.Equal {
		t.Fatalf("W's router 404 and B's chunked page, each with its exchange, must compare equal under the list: %v", res.Differences)
	}
	for _, states := range r4PreparedRosterStatesReads {
		at := "answer:fetch|" + states.suffix + ":header:Content-Length"
		for _, side := range []string{"left", "right"} {
			if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
				return b.Path == at && b.Kind == "derived-get-framing" && strings.HasPrefix(b.Source, side+" GET "+states.pattern+" (")
			}) {
				t.Errorf("%s: the %s side's framing is not derived from its own bytes: %+v", at, side, res.Bindings)
			}
		}
	}
	if res := compare(w, observe("B", pageAnswer(true))); !differs(res, "right GET framing") {
		t.Errorf("B's page with a Content-Length its own %d bytes do not give it must differ at each states read: %v", len(page), res.Differences)
	}
	if res := compare(unexchanged(w), unexchanged(chunked)); !differs(res, "header:Content-Length presence mismatch: left=true right=false") {
		t.Errorf("the pair kept with no exchange must keep exact framing and differ in Content-Length presence: %v", res.Differences)
	}
}
