//go:build e2e && linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const killWorldNextTask = "Write the next line of work."

func (w *killWorld) turnTheSettingOff() {
	w.t.Helper()
	var given killWorldDaemon
	body, err := os.ReadFile(w.given)
	if err := errors.Join(err, json.Unmarshal(body, &given)); err != nil {
		w.t.Fatal(err)
	}
	given.Config.ACPRoles = nil
	body, err = json.Marshal(given)
	if err := errors.Join(err, os.WriteFile(w.given, body, 0o600)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *killWorld) nameSlot(role claim.Role, generation uint64) {
	var token claim.Token
	if err := w.pool.QueryRow(context.Background(), `select token from claims where issue = $1 and role = $2 and generation = $3 and session = ''`,
		w.key, string(role), generation).Scan(&token); err != nil {
		return
	}
	slot, named := token.Slot()
	if !named {
		return
	}
	w.agents.mu.Lock()
	defer w.agents.mu.Unlock()
	if dir := w.agents.private[idleRigKey(w.key, string(slot))]; dir != "" {
		w.agents.private[idleRigKey(w.key, string(role))] = dir
	}
}

func TestATaskInTheNewWayWhoseSettingGoesOff(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.way.plan = strings.NewReplacer("ISSUE", w.key, ` agent="writer"`, "").Replace(killWorldTwoTasks)
	before := w.toTheTurn(killWorldBeforeWork)
	first, _ := w.taskClaim()
	w.killDaemon()
	w.turnTheSettingOff()
	w.startDaemon()
	time.Sleep(10 * time.Second)
	after := w.seeTask()
	if !slices.Equal(after.Processes, before.Processes) || after.Launcher != before.Launcher || after.Session != before.Session {
		t.Errorf("after the setting went off the world holds %+v, before %+v; want the same processes and conversation", after, before)
	}
	w.releaseAgent(killWorldBeforeWork)
	w.comes("Dispatch counts the report of the living agent run", func() bool { return len(w.countedReports()) == 1 })
	t.Logf("%s Dispatch counts %+v", time.Now().UTC().Format(time.TimeOnly), w.countedReports())
	var next api.OperatorClaim
	w.comes("the next task has an agent of its own", func() bool {
		for _, held := range w.d.claims() {
			if held.Role == claim.RoleImplementer && held.Token != first.Token && held.Session != "" {
				next = held
			}
		}
		return next.Token != ""
	})
	t.Logf("%s the next task has the claim %s, generation %d, session %s", time.Now().UTC().Format(time.TimeOnly), next.Token, next.Generation, next.Session)
	w.comes("the agent of today's way gets the next task as its message", func() bool {
		return idleRigCount(w.agents.prompts(w.key, string(claim.RoleImplementer)), killWorldNextTask) == 1
	})
	if session := w.agents.role(w.key, string(claim.RoleImplementer)).Session; session != next.Session {
		t.Errorf("the agent of today's way has the session %q and the claim %q", session, next.Session)
	}
	if runs := w.agentRuns(); len(runs) != 1 {
		t.Errorf("the launcher started the agent program %d times, want once: %+v", len(runs), runs)
	}
	if done := readKillWorldLines[killWorldLaunch](t, filepath.Join(w.way.shared, "work.jsonl")); len(done) != 1 {
		t.Errorf("the living agent run did %+v, want its one task once", done)
	}
	if counted := w.countedReports(); len(counted) != 1 {
		t.Errorf("Dispatch counts %+v, want the report of the living agent run alone", counted)
	}
	if ends := w.turnEnds(); !slices.ContainsFunc(ends, func(e killWorldEnd) bool { return e.Session == before.Session && e.Reason == "completed" }) {
		t.Errorf("the daemon has the ends %+v, want the end of the living agent run's turn", ends)
	}
}
