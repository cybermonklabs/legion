//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func tableRows(t *testing.T, stdout string) (header []string, rows [][]string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	header = strings.Fields(lines[0])
	for _, line := range lines[1:] {
		rows = append(rows, strings.Fields(line))
	}
	return header, rows
}

func loggedInElsewhere(t *testing.T, rig *ciphertest.Rig, host string) (*helper.Broker, string) {
	t.Helper()
	polls := clocktest.New(time.Now())
	b := &helper.Broker{URL: cipheraddr.New(rig.URL), OperatorFile: rig.OperatorFile, MachineFile: filepath.Join(t.TempDir(), "machine.json"), HTTP: http.DefaultClient, Clock: polls}
	t.Cleanup(b.Close)
	code, err := b.Login(testwait.Context(t), host)
	if err != nil {
		t.Fatalf("log %s in: %v", host, err)
	}
	id := rig.DecideMachineLogin(t, code, true)
	pollDecidedLogin(t, polls, 5*time.Second, b)
	testwait.Until(t, host+"'s login to install its credential (the helper's login state)", func() (string, bool) {
		return fmt.Sprintf("%+v", b.LoginStatus()), b.HasCredential()
	})
	return b, id
}

func TestMachineListAndRevokeUnderTheMachinesLogin(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	machine := func(args ...string) (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.URL, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock}, append([]string{"machine"}, args...)...)
	}
	laptop, laptopID := loggedInElsewhere(t, rig, "example-host-laptop")

	stdout, stderr, exit := machine("list")
	if exit != 0 || !strings.Contains(stdout, "testhost") {
		t.Fatalf("machine list: %d %q %q", exit, stdout, stderr)
	}
	header, rows := tableRows(t, stdout)
	if want := []string{"CREDENTIAL_ID", "HOST", "APPROVED_BY", "ISSUED", "EXPIRES", "STATE"}; !slices.Equal(header, want) || len(rows) != 2 {
		t.Fatalf("machine list = %q, want the header %v and two rows", stdout, want)
	}
	if laptopRow := rows[0]; laptopRow[0] != laptopID || laptopRow[1] != "example-host-laptop" || laptopRow[2] != rig.Operator || laptopRow[5] != "ok" {
		t.Fatalf("machine list's first row = %v, want the laptop's login %s, newest first", laptopRow, laptopID)
	}
	own := rows[1][0]
	if rows[1][1] != "testhost" || rows[1][5] != "ok" {
		t.Fatalf("machine list's second row = %v, want this machine's login", rows[1])
	}

	stdout, stderr, exit = machine("list", "--json")
	status, page := rig.UI(t, http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(rig.Operator), nil)
	if exit != 0 || status != http.StatusOK || stdout != string(page) {
		t.Fatalf("machine list --json: exit %d, stdout %q, stderr %q; want Dispatch's page's body %q", exit, stdout, stderr, page)
	}

	at := " at " + brokerSource(cipheraddr.New(rig.URL)).String() + "\n"
	if stdout, stderr, exit := machine("revoke", laptopID); exit != 0 || stdout != "revoked "+laptopID+at || stderr != "" {
		t.Fatalf("machine revoke the laptop: exit %d, stdout %q, stderr %q", exit, stdout, stderr)
	}
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := laptop.EnrollSessionKey(testwait.Context(t), "laptop-box", thumbprint, nil, nil); err == nil || laptop.HasCredential() {
		t.Fatalf("the laptop enrolling after its login was revoked: %v, credential held %v; want the broker's refusal", err, laptop.HasCredential())
	}
	if stdout, _, _ := machine("list"); strings.Contains(stdout, laptopID) || !strings.Contains(stdout, own) {
		t.Fatalf("machine list after revoking the laptop = %q, want this machine's login alone", stdout)
	}

	const ownWarning = "agent-secrets machine revoke: revoking this machine's own login ends every session it enrolled, this one's broker access included\n"
	if stdout, stderr, exit := machine("revoke", strings.ToUpper(own)); exit != 0 || stdout != "revoked "+strings.ToUpper(own)+at || stderr != ownWarning {
		t.Fatalf("machine revoke this machine's own login in upper case: exit %d, stdout %q, stderr %q; want %q", exit, stdout, stderr, ownWarning)
	}
	refused := "agent-secrets machine list: the launcher credential is not valid (LAUNCHER_INVALID); this machine's launcher credential at " + brokerSource(cipheraddr.New(rig.URL)).String() + " is expired or revoked; run: agent-secrets machine login, and have a human approve it\n"
	if stdout, stderr, exit := machine("list"); exit != 1 || stdout != "" || stderr != refused {
		t.Fatalf("machine list after revoking this machine's own login: exit %d, stdout %q, stderr %q; want 1, %q", exit, stdout, stderr, refused)
	}
}

func TestGrantListAndRevokeUnderTheMachinesLogin(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	grant := func(args ...string) (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.URL, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock}, append([]string{"grant"}, args...)...)
	}
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	runtimeID := "grant-box-" + t.Name()
	enrolled, err := helper.CallContext(testwait.Context(t), h.sock, helper.Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: thumbprint})
	if err != nil || !enrolled.OK {
		t.Fatalf("enroll-session-key: %+v %v", enrolled, err)
	}
	keyDir := writeKeyDir(t, boxKey, enrolled.EnrollmentID)
	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--json")
	var granted RequestResult
	if err := json.Unmarshal([]byte(stdout), &granted); exit != 0 || err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("request TEST_AUTO_SECRET from the box: exit %d, stdout %q, stderr %q; want it granted at once", exit, stdout, stderr)
	}
	grantID := *granted.GrantID

	stdout, stderr, exit = grant("list")
	header, rows := tableRows(t, stdout)
	if want := []string{"GRANT_ID", "SECRETS", "GRANTED", "APPROVER", "DECIDED_BY", "SESSION", "OPERATOR", "EXPIRES"}; exit != 0 || !slices.Equal(header, want) || len(rows) != 1 {
		t.Fatalf("grant list: exit %d, stdout %q, stderr %q; want the header %v and one row", exit, stdout, stderr, want)
	}
	if row := rows[0]; !slices.Equal(row[:7], []string{grantID, "TEST_AUTO_SECRET", "automatic", "-", "-", "session/" + runtimeID, rig.Operator}) {
		t.Fatalf("grant list's row = %v, want the session key's automatic grant %s", row, grantID)
	}

	stdout, stderr, exit = grant("list", "--json")
	status, page := rig.UI(t, http.MethodGet, "/v1/grants?approver="+url.QueryEscape(rig.Operator), nil)
	if exit != 0 || status != http.StatusOK || stdout != string(page) {
		t.Fatalf("grant list --json: exit %d, stdout %q, stderr %q; want the Live grants page's body %q", exit, stdout, stderr, page)
	}

	if stdout, stderr, exit := grant("revoke", grantID); exit != 0 || stdout != "revoked "+grantID+" at "+brokerSource(cipheraddr.New(rig.URL)).String()+"\n" || stderr != "" {
		t.Fatalf("grant revoke: exit %d, stdout %q, stderr %q", exit, stdout, stderr)
	}
	if _, err := newClient(cipheraddr.New(rig.URL)).GrantValues(testwait.Context(t), &fileSigner{key: boxKey, enrollmentID: enrolled.EnrollmentID}, grantID, releaseCall{}); err == nil {
		t.Fatal("the box read the revoked grant's values")
	}
	if stdout, _, _ := grant("list"); strings.Contains(stdout, grantID) {
		t.Fatalf("grant list after the revoke = %q, want the grant gone", stdout)
	}
	if stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--json", "--reason", "asking again after the operator's revoke"); exit != exitPending {
		t.Fatalf("the box asking again after the operator's revoke: exit %d, stdout %q, stderr %q; want it waiting for approval (%d)", exit, stdout, stderr, exitPending)
	}
	if stdout, stderr, exit := grant("revoke", uuid.NewString()); exit != 1 || stdout != "" || !strings.Contains(stderr, "(NOT_FOUND)") {
		t.Fatalf("grant revoke of an unknown grant: exit %d, stdout %q, stderr %q; want 1 naming NOT_FOUND", exit, stdout, stderr)
	}
}

func TestMachineAndGrantCommandsRefusedInsideASession(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, broker := realHelper(t)
	for _, args := range [][]string{{"machine", "list"}, {"machine", "revoke", uuid.NewString()}, {"grant", "list"}} {
		code, stdout, stderr := runInSession(t, binary, sock, broker, args...)
		prefix := "agent-secrets " + args[0] + " " + args[1] + ": IN_SESSION: pid "
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, prefix) || !strings.HasSuffix(stderr, "is inside a registered machine session, which acts on itself alone; run machine and grant commands from your own shell\n") {
			t.Fatalf("%v inside a session: exit %d, stdout %q, stderr %q; want 1 and IN_SESSION", args, code, stdout, stderr)
		}
	}
}

func TestMachineAndGrantCommandsOnAMachineNotLoggedIn(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker := "http://" + testport.Refused(t)
	_, sock := serveRealHelper(t, broker, "ada@example.com")
	for _, args := range [][]string{{"machine", "list"}, {"machine", "revoke", uuid.NewString()}, {"grant", "list"}, {"grant", "revoke", uuid.NewString()}} {
		stdout, stderr, exit := runAgentSecrets(t, binary, broker, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + sock}, args...)
		want := "agent-secrets " + args[0] + " " + args[1] + ": this machine's agent-secrets-helper holds no credential at the secrets broker (the helper: no machine credential; run: agent-secrets machine login, and have a human approve it)\n"
		if exit != 1 || stdout != "" || stderr != want {
			t.Fatalf("%v with no machine login: exit %d, stdout %q, stderr %q; want 1, %q", args, exit, stdout, stderr, want)
		}
	}
}

type grantSessionResult struct {
	Code   int    `json:"code"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

func TestGrantSessionHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("AGENT_SECRETS_GRANT_HELPER") == "" {
		t.Fatal("AGENT_SECRETS_GRANT_HELPER is unset: the parent sets it when it starts this child")
	}
	binary := os.Getenv("AGENT_SECRETS_GRANT_BINARY")
	resultsPath := os.Getenv("AGENT_SECRETS_GRANT_RESULTS")
	in := bufio.NewScanner(os.Stdin)
	var results []byte
	for in.Scan() {
		var args []string
		if json.Unmarshal(in.Bytes(), &args) != nil {
			continue
		}
		cmd := exec.Command(binary, args...)
		var so, se strings.Builder
		cmd.Stdout, cmd.Stderr = &so, &se
		_ = cmd.Run()
		line, _ := json.Marshal(grantSessionResult{Code: cmd.ProcessState.ExitCode(), Stdout: so.String(), Stderr: se.String()})
		results = append(append(results, line...), '\n')
		_ = writeFileAtomic(resultsPath, results)
	}
}

type grantSession struct {
	t           *testing.T
	stdin       io.WriteCloser
	resultsPath string
	seen        int
}

func startGrantSession(t *testing.T, binary, sock, url string) *grantSession {
	t.Helper()
	return startNamedGrantSession(t, binary, sock, url, "")
}

func startNamedGrantSession(t *testing.T, binary, sock, url, session string) *grantSession {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	results := filepath.Join(home, "results")
	if err := os.WriteFile(results, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"register", "--exec", "--wait", "5"}
	if session != "" {
		args = append(args, "--session-id", session)
	}
	cmd := exec.Command(binary, append(args, "--", self, "-test.run", "^TestGrantSessionHelper$")...)
	cmd.Env = append(append(os.Environ(), hostIsolation(t)...),
		"AGENT_SECRETS_GRANT_HELPER=1",
		"AGENT_SECRETS_GRANT_BINARY="+binary,
		"AGENT_SECRETS_GRANT_RESULTS="+results,
		"AGENT_SECRETS_HELPER_SOCK="+sock,
		"AGENT_SECRETS_URL="+url,
		"AGENT_SECRETS_KEY_DIR=",
		"XDG_RUNTIME_DIR="+t.TempDir(),
		"HOME="+home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	stopOnInputClose(t, "the grant session to exit once its input closed", cmd, stdin, waited)
	return &grantSession{t: t, stdin: stdin, resultsPath: results}
}

func stopOnInputClose(t *testing.T, what string, cmd *exec.Cmd, stdin io.Closer, waited <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		defer func() {
			select {
			case <-waited:
			default:
				_ = cmd.Process.Kill()
				<-waited
			}
		}()
		_ = stdin.Close()
		testwait.Receive(t, what, waited)
	})
}

func (s *grantSession) run(args ...string) grantSessionResult {
	s.t.Helper()
	line, err := json.Marshal(args)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.stdin.Write(append(line, '\n')); err != nil {
		s.t.Fatalf("sending %v to the session: %v", args, err)
	}
	s.seen++
	lines := testwait.Until(s.t, fmt.Sprintf("the session's result for %v (the results file's lines)", args), func() ([]string, bool) {
		data, _ := os.ReadFile(s.resultsPath)
		if len(data) == 0 {
			return nil, false
		}
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		return lines, len(lines) >= s.seen
	})
	var res grantSessionResult
	if err := json.Unmarshal([]byte(lines[s.seen-1]), &res); err != nil {
		s.t.Fatalf("the session's result for %v was %q: %v", args, lines[s.seen-1], err)
	}
	return res
}

func (s *grantSession) requestAutoSecret() string {
	s.t.Helper()
	res := s.run("request", "TEST_AUTO_SECRET", "--json")
	var granted RequestResult
	if err := json.Unmarshal([]byte(res.Stdout), &granted); res.Code != 0 || err != nil || granted.State != "granted" || granted.GrantID == nil {
		s.t.Fatalf("request TEST_AUTO_SECRET inside the session: exit %d, stdout %q, stderr %q; want it granted at once", res.Code, res.Stdout, res.Stderr)
	}
	return *granted.GrantID
}

func TestGrantRevokeInsideASessionEndsItsOwnGrant(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	grantOutside := func(args ...string) (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.URL, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock}, append([]string{"grant"}, args...)...)
	}

	session := startGrantSession(t, binary, h.sock, rig.URL)
	grantID := session.requestAutoSecret()
	if stdout, _, exit := grantOutside("list"); exit != 0 || !strings.Contains(stdout, grantID) {
		t.Fatalf("grant list outside the session before the revoke: exit %d, stdout %q; want it to list %s", exit, stdout, grantID)
	}

	res := session.run("grant", "revoke", grantID)
	want := "revoked " + grantID + " at " + brokerSource(cipheraddr.New(rig.URL)).String() + "\n"
	if res.Code != 0 || res.Stdout != want || res.Stderr != "" {
		t.Fatalf("grant revoke inside the session: exit %d, stdout %q, stderr %q; want 0 and %q", res.Code, res.Stdout, res.Stderr, want)
	}
	if stdout, _, exit := grantOutside("list"); exit != 0 || strings.Contains(stdout, grantID) {
		t.Fatalf("grant list after the revoke: exit %d, stdout %q; want %s gone", exit, stdout, grantID)
	}
}

func TestGrantRevokeInsideASessionRefusesAnotherEnrollmentsGrant(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	grantOutside := func(args ...string) (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.URL, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock}, append([]string{"grant"}, args...)...)
	}

	holder := startGrantSession(t, binary, h.sock, rig.URL)
	grantID := holder.requestAutoSecret()

	other := startGrantSession(t, binary, h.sock, rig.URL)
	res := other.run("grant", "revoke", grantID)
	if want := notYoursStderr(grantID); res.Code != 1 || res.Stdout != "" || res.Stderr != want {
		t.Fatalf("another session's grant revoke: exit %d, stdout %q, stderr %q; want 1 and exactly %q", res.Code, res.Stdout, res.Stderr, want)
	}
	if stdout, _, exit := grantOutside("list"); exit != 0 || !strings.Contains(stdout, grantID) {
		t.Fatalf("grant list after the refused revoke: exit %d, stdout %q; want %s still live", exit, stdout, grantID)
	}
}

func TestJudgeReleasesItsOwnScopedBrokerGrant(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if _, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("the fixture machine login exited %d: %s", exit, stderr)
	}
	parent := startNamedGrantSession(t, binary, h.sock, rig.URL, "parent-fixture")
	judge := startNamedGrantSession(t, binary, h.sock, rig.URL, "judge-fixture")
	asked := parent.run("request", "TEST_SECRET", "--reason", "parent fixture only", "--ttl", "2m", "--json")
	var parentRequest RequestResult
	if err := json.Unmarshal([]byte(asked.Stdout), &parentRequest); asked.Code != exitPending || err != nil || parentRequest.RecordID == nil {
		t.Fatalf("parent fixture request exited %d: %s", asked.Code, asked.Stderr)
	}
	rig.Decide(t, *parentRequest.RecordID, true)

	blocked := judge.run("TEST_SECRET", "--reason", "judge fixture control", "--ttl", "2m", "--wait", "0s", "--", "sh", "-c", "printf inherited")
	if blocked.Code != exitPending || blocked.Stdout != "" || strings.Contains(blocked.Stderr, parentRequest.RequestID) {
		t.Fatalf("judge asking for the parent's secret exited %d with stdout %q, want its own pending decision and no child", blocked.Code, blocked.Stdout)
	}

	asked = judge.run("request", "TEST_AUTO_SECRET", "--reason", "judge fixture grant", "--ttl", "2m", "--json")
	var judgeRequest RequestResult
	if err := json.Unmarshal([]byte(asked.Stdout), &judgeRequest); asked.Code != 0 || err != nil || judgeRequest.GrantID == nil ||
		judgeRequest.LifetimeSeconds == nil || *judgeRequest.LifetimeSeconds != 120 {
		t.Fatalf("judge fixture grant exited %d, want its own two-minute grant: %s", asked.Code, asked.Stderr)
	}

	const probe = `test -n "$TEST_AUTO_SECRET" && test -z "${TEST_SECRET:-}" && printf judge`
	released := judge.run("TEST_AUTO_SECRET", "--reason", "judge fixture use", "--ttl", "2m", "--wait", "0s", "--", "sh", "-c", probe)
	if released.Code != 0 || released.Stdout != "judge" {
		t.Fatalf("judge fixture child exited %d, want only the judge's authorized secret: %s", released.Code, released.Stderr)
	}

	var session, grantReason, callReason string
	var names, command []byte
	err := rig.Store.Pool.QueryRow(testwait.Context(t), `
		select e.session_id, a.detail->'names', a.detail->'command', a.detail->>'reason', a.detail->>'call_reason'
		from audit a join enrollments e on e.id = a.enrollment_id
		where a.kind = 'grant.used' and a.grant_id = $1 and a.request_id = $2`,
		*judgeRequest.GrantID, judgeRequest.RequestID).Scan(&session, &names, &command, &grantReason, &callReason)
	if err != nil {
		t.Fatalf("read judge fixture grant audit: %v", err)
	}
	var releasedNames, releasedCommand []string
	if session != "judge-fixture" || json.Unmarshal(names, &releasedNames) != nil || json.Unmarshal(command, &releasedCommand) != nil ||
		!slices.Equal(releasedNames, []string{"TEST_AUTO_SECRET"}) || !slices.Equal(releasedCommand, []string{"sh", "-c", probe}) ||
		grantReason != "judge fixture grant" || callReason != "judge fixture use" {
		t.Fatalf("judge fixture audit: session %q names %q command %q grant reason %q call reason %q", session, names, command, grantReason, callReason)
	}
}
