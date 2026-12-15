//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldStandInClaude is the Claude Code `legion claude-bridge` runs here: it answers the bridge's
// initialize, as cmd/legion's startClaudeBridge stand-in does, and then waits, so the bridge runs
// as it does beside an idle session.
const heldStandInClaude = `#!/bin/sh
IFS= read -r initialize || exit 3
case "$initialize" in
  *'"subtype":"initialize"'*'"request_id":"'*)
    request_id=${initialize#*\"request_id\":\"}
    request_id=${request_id%%\"*}
    printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id"
    ;;
  *) exit 3 ;;
esac
exec sleep 86400
`

// heldRefusalLine opens the line the bridge prints on its pane when Dispatch refuses its session's
// held count (claudebridge's heldReports.post).
const heldRefusalLine = "Dispatch refused this session's held count: "

// heldCountBody is the body the bridge posts for its session's held count (claudebridge's
// heldSessionBody).
type heldCountBody struct {
	Actor  map[string]string `json:"actor"`
	Count  int               `json:"count"`
	Reason string            `json:"reason,omitempty"`
}

// TestAPaneBearerProvesNoBridgeSessionToHeldReports answers whether a held report that `legion
// claude-bridge` sends with a tmux pane's credential proves the bridge's Claude Code session, in a
// project that records proven sessions. Under tmux the pane's DISPATCH_TOKEN_FILE is the copy of
// the daemon's dispatch_token_file that boot writes for every pane (runtime.WriteDispatchTokenFile),
// here the deployment's shared agent token, and the bridge presents it as a bearer
// (claudeBridgeHeldTransport). In a pod under DISPATCH_TOKEN_BROKER=1 the bridge trades the role's
// pod identity at the broker for a token naming its session instead, the control. The session is
// one of P's through the implementer role P's daemon publishes for it on P's issue, one of the
// ways Dispatch's held rule finds a session's projects (refuseUnprovenHeldReport).
//
// The bridge built from this checkout runs behind a stand-in Claude Code, and its start-up report
// of the session's held count, and the report it makes as it ends, are read at the proxy: with P's
// proven_sessions on, the pane's bearer is refused 403 HELD_NOT_PROVEN, which the bridge prints on
// the pane, and the broker's token is taken; with it off, the pane's bearer is taken. The bridge's
// body with a positive count, the report a held Send makes, is then sent under each credential and
// Dispatch's session_holds row, which the live view's held line reads, read after each: under the
// proof rule the pane's report stores nothing and the broker's stores its count, and with the rule
// off the pane's stores its count, so the refusal is the project's proof rule alone.
func TestAPaneBearerProvesNoBridgeSessionToHeldReports(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	legion := buildProofLegion(t, r.root, t.TempDir())
	role := r.registeredRole("bridge")
	route := "/api/v2/agents/" + role.session + "/held-reports"
	paneToken := r.file("pane-dispatch-token", r.dispatch.token)
	paneEnv := []string{"HOME=" + role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + r.url, "DISPATCH_TOKEN_FILE=" + paneToken}
	podEnv := r.environment(role, "")

	proven := func(on bool) {
		t.Helper()
		method := http.MethodDelete
		if on {
			method = http.MethodPut
		}
		r.call(method, "/api/v1/projects/"+rigP+"/proven-sessions", true, nil, http.StatusOK, nil)
	}
	proven(true)
	subject, _ := r.daemonSubject()
	daemon, _ := r.daemonClient(subject)
	if err := daemon.PutRoleHolders(ctx, r.pIssue, []dispatch.RoleHolder{{Role: "implementer", Session: role.session}}); err != nil {
		t.Fatalf("P's daemon publishing %s as the implementer of %s: %v", role.session, r.pIssue, err)
	}

	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	stored := func() string {
		t.Helper()
		var count int
		var reason *string
		err := db.QueryRow(ctx, `select held_count, held_reason from session_holds where session_id = $1`, role.session).Scan(&count, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no row"
		}
		if err != nil {
			t.Fatalf("read %s's session_holds row: %v", role.session, err)
		}
		if reason == nil {
			return strconv.Itoa(count)
		}
		return strconv.Itoa(count) + " " + *reason
	}

	columns := []string{"step", "credential", "proven_sessions", "request", "Authorization", "token's session", "status", "code", "session_holds after"}
	var rows [][]string
	row := func(step, credential string, on bool, record proxyRecord) {
		session := ""
		if record.Scheme == "DPoP" {
			session = r.introspect(record.Token).Session
		}
		rows = append(rows, []string{step, credential, strconv.FormatBool(on), record.Method + " " + record.Route,
			record.Scheme, session, strconv.Itoa(record.Status), record.Code, stored()})
	}
	require := func(step string, record proxyRecord, scheme string, status int, code string) {
		t.Helper()
		if record.Method != http.MethodPost || record.Route != route || record.Scheme != scheme || record.Status != status || record.Code != code {
			t.Errorf("%s: %s %s under %s answered %d %q, want POST %s under %s answered %d %q",
				step, record.Method, record.Route, record.Scheme, record.Status, record.Code, route, scheme, status, code)
		}
		if scheme == "DPoP" {
			if session := r.introspect(record.Token).Session; session != role.session {
				t.Errorf("%s: the broker's token names session %q, want the bridge's %s", step, session, role.session)
			}
		}
	}
	requireStored := func(step, want string) {
		t.Helper()
		if got := stored(); got != want {
			t.Errorf("%s: session_holds holds %q for %s, want %q", step, got, role.session, want)
		}
	}

	bridge := func(step, credential string, on bool, env []string, scheme string, status int, code string) string {
		t.Helper()
		mark := r.proxy.count()
		run := startHeldBridge(t, legion, role.session, role.home, env)
		first := testwait.Until(t, "the "+step+" bridge's start-up held report", func() (proxyRecord, bool) {
			run.alive("its start-up held report")
			reports := heldReportsTo(r.proxy.since(mark), route)
			if len(reports) == 0 {
				return proxyRecord{}, false
			}
			return reports[0], true
		})
		require(step+", the start-up report", first, scheme, status, code)
		if status/100 != 2 {
			testwait.Eventually(t, "the "+step+" bridge's line naming Dispatch's refusal", func() bool {
				run.alive("its line naming Dispatch's refusal")
				return strings.Contains(run.logged(), heldRefusalLine)
			})
		}
		run.hangUp()
		reports := heldReportsTo(r.proxy.since(mark), route)
		for i, record := range reports {
			require(fmt.Sprintf("%s, report %d of %d", step, i+1, len(reports)), record, scheme, status, code)
			row(fmt.Sprintf("%s, report %d of %d", step, i+1, len(reports)), credential, on, record)
		}
		logged := run.logged()
		if refused := strings.Contains(logged, heldRefusalLine); refused != (status/100 != 2) {
			t.Errorf("%s: the bridge's pane shows a refusal %t, want %t:\n%s", step, refused, status/100 != 2, logged)
		}
		requireStored(step, "no row")
		return logged
	}

	paneRefused := bridge("pane bridge, proof rule on", "pane DISPATCH_TOKEN_FILE (shared agent token)", true, paneEnv, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN")
	for _, want := range []string{"403", "HELD_NOT_PROVEN"} {
		if !strings.Contains(paneRefused, want) {
			t.Errorf("the pane bridge's refusal line does not name %s:\n%s", want, paneRefused)
		}
	}
	bridge("pod bridge, proof rule on", "broker trade (DISPATCH_TOKEN_BROKER=1)", true, podEnv, "DPoP", http.StatusOK, "")

	paneTransport := heldBearerFile{file: paneToken}
	brokerTransport := r.heldBrokerTransport(role)
	report := func(transport http.RoundTripper, count int, reason string) proxyRecord {
		t.Helper()
		body, err := json.Marshal(heldCountBody{Actor: map[string]string{"id": role.session, "kind": "session"}, Count: count, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		records := r.during(func() {
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+route, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(request)
			if err != nil {
				t.Fatalf("post %s: %v", route, err)
			}
			_ = response.Body.Close()
		})
		reports := heldReportsTo(records, route)
		if len(reports) != 1 {
			t.Fatalf("one post of %s reached the proxy as %d held reports", route, len(reports))
		}
		return reports[0]
	}
	steps := []struct {
		step, credential string
		on               bool
		transport        http.RoundTripper
		count            int
		reason, scheme   string
		status           int
		code, stored     string
	}{
		{"pane bearer, held Send", "pane DISPATCH_TOKEN_FILE (shared agent token)", true, paneTransport, 4, "behind_undecided", "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", "no row"},
		{"broker token, held Send", "broker trade (DISPATCH_TOKEN_BROKER=1)", true, brokerTransport, 4, "behind_undecided", "DPoP", http.StatusOK, "", "4 behind_undecided"},
		{"pane bearer, clear", "pane DISPATCH_TOKEN_FILE (shared agent token)", true, paneTransport, 0, "", "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", "4 behind_undecided"},
		{"broker token, clear", "broker trade (DISPATCH_TOKEN_BROKER=1)", true, brokerTransport, 0, "", "DPoP", http.StatusOK, "", "no row"},
		{"pane bearer, held Send, proof rule off", "pane DISPATCH_TOKEN_FILE (shared agent token)", false, paneTransport, 4, "behind_undecided", "Bearer", http.StatusOK, "", "4 behind_undecided"},
		{"pane bearer, clear, proof rule off", "pane DISPATCH_TOKEN_FILE (shared agent token)", false, paneTransport, 0, "", "Bearer", http.StatusOK, "", "no row"},
	}
	ruleOn := true
	for _, s := range steps {
		if s.on != ruleOn {
			proven(s.on)
			ruleOn = s.on
		}
		record := report(s.transport, s.count, s.reason)
		require(s.step, record, s.scheme, s.status, s.code)
		requireStored(s.step, s.stored)
		row(fmt.Sprintf("%s (count %d)", s.step, s.count), s.credential, s.on, record)
	}
	paneTaken := bridge("pane bridge, proof rule off", "pane DISPATCH_TOKEN_FILE (shared agent token)", false, paneEnv, "Bearer", http.StatusOK, "")

	p := r.report("Held reports of a tmux pane's bearer and of the broker's token")
	p.say("Session %s is the implementer of %s, which P's daemon published under its broker token, so P is one of its projects. The pane's DISPATCH_TOKEN_FILE holds the deployment's shared agent token; the pod's bridge trades its role's pod identity at the broker. Each `bridge` step runs `legion claude-bridge` built from this checkout behind a stand-in Claude Code; every other step posts the bridge's own body for the session's held count.", role.session, r.pIssue)
	p.table("Held reports", columns, rows)
	p.say("What the pane bridge printed with the proof rule on:")
	p.quote(paneRefused)
	p.say("What the pane bridge printed with the proof rule off:")
	p.quote(paneTaken)
	p.write("held-proof")
	// A remote or CI run keeps go test's output and not TMPDIR, and this table is the row's answer.
	t.Log(p.text.String())
}

// heldReportsTo is every record of records that posts to route.
func heldReportsTo(records []proxyRecord, route string) []proxyRecord {
	var reports []proxyRecord
	for _, record := range records {
		if record.Method == http.MethodPost && record.Route == route {
			reports = append(reports, record)
		}
	}
	return reports
}

// heldBearerFile presents the token in file as a bearer, as the bridge does under tmux with the
// pane's DISPATCH_TOKEN_FILE (cmd/legion's heldBearerTransport).
type heldBearerFile struct{ file string }

func (b heldBearerFile) RoundTrip(request *http.Request) (*http.Response, error) {
	data, err := os.ReadFile(b.file)
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	presented := request.Clone(request.Context())
	presented.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(data)))
	return http.DefaultTransport.RoundTrip(presented)
}

// heldBrokerTransport presents a token the broker issues for role's session, traded with role's
// pod identity and key, as the bridge does in a pod under DISPATCH_TOKEN_BROKER=1 (cmd/legion's
// claudeBridgeHeldTransport).
func (r *dispatchBrokerRig) heldBrokerTransport(role *rigRole) http.RoundTripper {
	r.t.Helper()
	getenv := getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: role.subject,
		cipherclient.KeyDirVar: role.keyDir,
	})
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.URL), Key: key, Subject: identity, Session: role.session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return cipherclient.NewTokenTransport(client, http.DefaultTransport)
}

// heldBridge is one run of `legion claude-bridge`: its process, the file its stderr, the pane's
// text, goes to, and a channel closed once it exits.
type heldBridge struct {
	t       *testing.T
	command *exec.Cmd
	stderr  string
	exited  chan struct{}
}

// startHeldBridge starts legion's claude-bridge for session in env, behind heldStandInClaude, under
// a TMPDIR with room for its inbox's socket and a Claude configuration directory of its own. env
// is the whole of the pane's environment besides those two, so no variable of the test's own, and
// no session table it names, reaches the bridge.
func startHeldBridge(t *testing.T, legion, session, dir string, env []string) *heldBridge {
	t.Helper()
	scratch := t.TempDir()
	claude := filepath.Join(scratch, "claude")
	if err := execfile.Write(claude, []byte(heldStandInClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(scratch, "claude-config")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, err := os.Create(filepath.Join(scratch, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	b := &heldBridge{t: t, stderr: filepath.Join(scratch, "stderr"), exited: make(chan struct{})}
	stderr, err := os.Create(b.stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	b.command = exec.Command(legion, "claude-bridge", "--", claude, "--resume", session)
	b.command.Dir = dir
	b.command.Env = append(append([]string(nil), env...),
		"TMPDIR="+testtmp.Dir(t, claudebridge.InboxLongestPath), "CLAUDE_CONFIG_DIR="+config)
	b.command.Stdout, b.command.Stderr = stdout, stderr
	// Its own process group, so the cleanup kills Claude Code with it whatever the bridge did.
	b.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := b.command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.command.Start(); err != nil {
		t.Fatalf("start legion claude-bridge: %v", err)
	}
	go func() {
		_ = b.command.Wait()
		close(b.exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-b.command.Process.Pid, syscall.SIGKILL)
		<-b.exited
		_ = stdin.Close()
	})
	return b
}

func (b *heldBridge) logged() string {
	raw, _ := os.ReadFile(b.stderr)
	return string(raw)
}

// alive fails the test where the bridge has exited before what it was awaited for.
func (b *heldBridge) alive(what string) {
	b.t.Helper()
	select {
	case <-b.exited:
		b.t.Fatalf("the bridge exited (%v) before %s:\n%s", b.command.ProcessState, what, b.logged())
	default:
	}
}

// hangUp gives the bridge SIGHUP, as a tmux pane's processes get when the pane goes, and waits for
// it to exit.
func (b *heldBridge) hangUp() {
	b.t.Helper()
	if err := b.command.Process.Signal(syscall.SIGHUP); err != nil {
		b.t.Fatal(err)
	}
	select {
	case <-b.exited:
	case <-time.After(testwait.Bounded(b.t, time.Minute, 30*time.Second)):
		b.t.Fatalf("the bridge did not exit within a minute of SIGHUP:\n%s", b.logged())
	}
}
