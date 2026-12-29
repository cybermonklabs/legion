package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// namespacedAgentSecrets is the role's own agent-secrets while this test runs. Its renewer writes
// the enrolment it was started for, and the enrolments whose name begins with refused wait for the
// test and then end as the broker's permanent refusal does.
const namespacedAgentSecrets = `#!/bin/sh
case "$1" in
  keygen)
    [ "$2" = "--out" ] || exit 64
    umask 077; printf 'fake key\n' >"$3/key.pem" || exit 70
    printf '%s\n' "` + loginThumbprint + `"
    exit 0 ;;
  renew)
    id=$(cat "$AGENT_SECRETS_KEY_DIR/enrollment")
    printf '%s\n' "$id" >>"$LOGIN_TEST_RECORD"
    case "$id" in
      refused*)
        while [ ! -e "$LOGIN_TEST_RELEASE" ]; do sleep 0.05; done
        printf 'the broker refused enrolment %s\n' "$id" >&2
        exit 76 ;;
    esac
    exec sleep 600 ;;
esac
exit 65
`

type namespacedLogin struct {
	rig    *roleCommandRig
	login  *AgentLogin
	said   *syncBuffer
	delays chan time.Time
	record string
}

func newNamespacedLogin(t *testing.T, r *roleCommandRig) *namespacedLogin {
	t.Helper()
	binary := filepath.Join(r.stateDir(), agentSecretsBinary)
	if err := execfile.Write(r.roleState(agentSecretsBinary), []byte(namespacedAgentSecrets), 0o755); err != nil {
		t.Fatal(err)
	}
	tokenFile := podTokenFileOf(r.m.cfg)
	if err := os.MkdirAll(filepath.Dir(tokenFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(loginPodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + r.stateDir() + ":/usr/bin:/bin",
		agentSecretsKeyDirVariable + "=" + filepath.Join(r.m.cfg.fixedRoot(), RoleAgentSecretsDir),
		"LOGIN_TEST_RECORD=" + filepath.Join(r.stateDir(), "renew.log"),
		"LOGIN_TEST_RELEASE=" + filepath.Join(r.stateDir(), "release"),
	}
	login := NewAgentLogin(r.m, shimwire.LauncherStart{ID: "start-5", Generation: 5, Argv: []string{"/bin/sh"}, Env: env,
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: r.role, RoleType: r.role, Directory: "/workspace"}})
	if login == nil {
		t.Fatal("a start of the new way got no login")
	}
	said, delays := &syncBuffer{}, make(chan time.Time)
	login.binary = binary
	login.logf = func(format string, args ...any) { fmt.Fprintf(said, format+"\n", args...) }
	login.after = func(time.Duration) <-chan time.Time { return delays }
	t.Cleanup(login.Close)
	if _, err := login.Open(context.Background(), env); err != nil {
		t.Fatalf("Open as the role in its own namespaces: %v; the launcher's log: %s", err, r.m.log.stderr.(*lockedBuffer).String())
	}
	r.m.mu.Lock()
	r.m.child.login = login
	r.m.mu.Unlock()
	return &namespacedLogin{rig: r, login: login, said: said, delays: delays, record: r.roleState("renew.log")}
}

func (n *namespacedLogin) enrol(t *testing.T, enrollmentID string) {
	t.Helper()
	if got := n.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "req-" + enrollmentID, EnrollmentID: enrollmentID, Generation: 5}); !got.OK {
		t.Fatalf("the enrolment %s answered %+v, want it taken", enrollmentID, got)
	}
}

// renewers is how many renewers of that enrolment ran as the role.
func (n *namespacedLogin) renewers(t *testing.T, enrollmentID string) int {
	t.Helper()
	body, err := os.ReadFile(n.record)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(body), enrollmentID+"\n")
}

func (n *namespacedLogin) awaitRenewer(t *testing.T, enrollmentID string) {
	t.Helper()
	waitFor(t, "the renewer of "+enrollmentID+" to run as the role", func() bool {
		return n.renewers(t, enrollmentID) == 1
	})
}

func (n *namespacedLogin) release(t *testing.T, held bool) {
	t.Helper()
	path := n.rig.roleState("release")
	if !held {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (n *namespacedLogin) startsNoRenewerAgain(t *testing.T, what string) {
	t.Helper()
	select {
	case <-time.After(500 * time.Millisecond):
	case n.delays <- time.Now():
		t.Fatalf("the launcher waits to start the renewer of %s again; its log: %s", what, n.said)
	}
}

func TestANamespacedRenewerRefusedForGoodEndsAndTheEnrolmentAfterItGetsItsOwn(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	r.startProgram(t)
	n := newNamespacedLogin(t, r)

	n.release(t, true)
	n.enrol(t, "refused-1")
	waitFor(t, "the launcher says that the renewer was refused for good", func() bool {
		return strings.Contains(n.said.String(), "permanently refused")
	})
	n.startsNoRenewerAgain(t, "refused-1")
	n.enrol(t, "refused-1")
	n.startsNoRenewerAgain(t, "refused-1, sent again")
	if ran := n.renewers(t, "refused-1"); ran != 1 {
		t.Fatalf("%d renewers ran for the enrolment the broker refused for good, want the first alone; the log: %s", ran, n.said)
	}

	n.release(t, false)
	n.enrol(t, "refused-2")
	n.awaitRenewer(t, "refused-2")
	n.release(t, true)
	n.enrol(t, "pod-second")
	n.awaitRenewer(t, "pod-second")
	if ran := n.renewers(t, "refused-2"); ran != 1 {
		t.Fatalf("%d renewers ran for the enrolment that is no longer this run's, want the first alone; the log: %s", ran, n.said)
	}

	n.enrol(t, "pod-third")
	n.awaitRenewer(t, "pod-third")
	if ran := n.renewers(t, "pod-second"); ran != 1 {
		t.Fatalf("%d renewers ran for the enrolment before the one this run holds, want the first alone; the log: %s", ran, n.said)
	}
	n.login.Close()
	if ran := n.renewers(t, "pod-third"); ran != 1 {
		t.Fatalf("%d renewers ran for the enrolment this run held, want the one; the log: %s", ran, n.said)
	}
}
