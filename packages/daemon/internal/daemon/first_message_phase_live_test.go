//go:build e2e

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestFirstMessagePrecedesPhaseWorkLive(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-phase.sh", "First-message phase proof", nil)
	issue := firstMessageIssue(t, r, "First-message phase proof", true)
	client := firstMessageTaskClient(t, r, r.scratch.base)
	seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, false)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
	tester := r.token(issue, claim.RoleTester)
	r.boot()
	r.awaitReady(r.token(issue, claim.RoleImplementer))

	r.front.blockRole(tester)
	text := "FIRST-PHASE-MESSAGE-" + issue
	wake := firstMessageLastWake(r, tester, true)
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "phase-first-"+issue, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester, true, wake)
	assertNoFirstMessageClaim(t, r, tester)

	firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
	var pid int
	r.await("the authorized tester process to reach its held role registration", 3*time.Minute, func() bool {
		if pane := r.rt.current(tester); pane != nil && r.front.heldRole(tester) {
			pid = pane.pid
			return pid > 0
		}
		return false
	})
	r.front.unblockRole(tester)
	firstMessageAwaitInput(t, r, tester, text)
	attempt, launch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleTester)
	r.await("the authorized testing work to reach the same tester session", 3*time.Minute, func() bool {
		held, found := r.heldClaim(tester)
		if !found || held.SessionFile == "" {
			return false
		}
		body, err := os.ReadFile(held.SessionFile)
		return err == nil && strings.Contains(string(body), attempt.ID) && strings.Contains(string(body), " as tester.")
	})
	after := r.claim(tester)
	if current := r.rt.current(tester); current == nil || current.pid != pid || after.Session != launch.Session {
		t.Fatalf("the tester receiving both inputs is not Dispatch's session %s in process %d: %+v", launch.Session, pid, after)
	}
	firstMessageAwaitKeptTaskInput(t, r, tester, text)
}

func pointFirstMessageModel(t *testing.T, r *rig, base string) {
	t.Helper()
	models := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml")
	body, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), r.standin.url) != 1 {
		t.Fatalf("profile does not name the rig model once: %s", body)
	}
	writeProofFile(t, models, strings.Replace(string(body), r.standin.url, base, 1))
}
