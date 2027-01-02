//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Task E (INFRA-9487) c-silence, root-process death. Ported from the 89b3b074/9dfd0ee9 kit
// (/work/.tmp/silence-auto.f8Xhip/kits/root-death) to the C1'/C2 compositions.
//
// ROOT_DEATH_FAILURE_FIELDS=require (default) requires the recovered architect's original structured
// failure (cause died, detail, death description, four limits). =record logs what arrived and does not
// require it: a composition without Task B's root branch sends the root architect no structured failure.
//
//nolint:paralleltest // The live controller rig changes the process environment.
func TestTheControllerStaysQuietWhenARealRootArchitectProcessDiesLive(t *testing.T) {
	requireFields := os.Getenv("ROOT_DEATH_FAILURE_FIELDS") != "record"
	t.Logf("root death fixture: structured failure fields required=%t, delivery gate env CONTROLLER_INBOUND_DELIVERY_GATE=%q",
		requireFields, os.Getenv("CONTROLLER_INBOUND_DELIVERY_GATE"))
	r := startControllerInboundRigWithSetup(t, controllerInboundScript, "ROOTFAULT", nil, func(r *controllerInboundRig) {
		// The production default (config keytable.go launch_failure_limit 3). With 1, the first death holds the
		// relaunch for an hour (run 20270102T111610Z-6142e94a2f54-a211: "launched again when the oldest of those
		// failures is an hour old"), so no replacement can hold the role.
		r.cfg.LaunchFailureLimit = 3
		r.cfg.PromptFailureLimit = 3
		r.cfg.PromptRetireLimit = 5
	})
	controller := r.controllerSession()
	former := r.inboundRoleSession(r.architect)
	marker := "root-process-death-" + randomSuffix(t)
	modelRequests := func(controller bool, fragment string) int {
		r.standin.mu.Lock()
		defer r.standin.mu.Unlock()
		hits := 0
		for _, body := range r.standin.turnBodies {
			if strings.Contains(body, marker+"-before") == controller && strings.Contains(body, fragment) {
				hits++
			}
		}
		return hits
	}
	r.boardQuietBarrier(r.controller, controller, marker+"-before")
	r.awaitInboundIdle(r.controller)
	if modelRequests(true, marker+"-before") == 0 {
		t.Fatal("the controller did not receive the before-death barrier at its model")
	}
	controllerBefore, _ := r.heldClaim(r.controller)

	r.standin.holdTurn()
	t.Cleanup(r.standin.releaseTurn)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.architect)+"/deliver", api.DeliverRequest{Task: marker + "-outstanding"}, true)
	if status != http.StatusOK {
		t.Fatalf("queue the root architect's outstanding task: HTTP %d %s", status, body)
	}
	r.await("the architect to start its held model request", paneReady, func() bool {
		return modelRequests(false, marker+"-outstanding") == 1
	})
	custody, err := r.st.HasTaskClaim(t.Context(), r.architect)
	if err != nil || custody {
		t.Fatalf("the held model request must have no native task custody at process death: custody=%t error=%v", custody, err)
	}
	original := r.rt.current(r.architect)
	if original == nil || !original.running() {
		t.Fatal("the root role has no running process")
	}
	pid := rigChildRunning(original.pid, r.omp)
	if pid == 0 {
		t.Fatal("the root role has no Oh My Pi child process")
	}
	start, running, err := startTicks(pid)
	if err != nil || !running || start == 0 {
		t.Fatalf("the real Oh My Pi child %d has no live process identity: %v", pid, err)
	}
	if holder, state, err := r.roleHolder(r.architect); err != nil || state != notify.StateLive || holder != former {
		t.Fatalf("before process death, architect role held by %q in %q (%v), want %s live", holder, state, err, former)
	}
	formerClaim, _ := r.heldClaim(r.architect)
	beforeKill := map[string]bool{}
	var lastSeqBefore uint64
	for _, stored := range r.storedFor(former) {
		if id := rigEventID(stored.data); id != "" {
			beforeKill[id] = true
		}
		lastSeqBefore = max(lastSeqBefore, stored.seq)
	}
	if current, live, err := startTicks(pid); err != nil || current != start || !live {
		t.Fatalf("the architect process changed identity before the kill: %v", err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.standin.releaseTurn()
	t.Logf("killed original Oh My Pi process %d (%d) in architect session %s with a real model request outstanding", pid, start, former)
	var architect string
	var successorPID int
	r.await("a replacement process to hold the root architect role live", paneReady, func() bool {
		next := r.rt.current(r.architect)
		holder, state, err := r.roleHolder(r.architect)
		if next == nil || next == original || !next.running() || err != nil || state != notify.StateLive || holder == "" {
			return false
		}
		child := rigChildRunning(next.pid, r.omp)
		if child == 0 {
			return false
		}
		ticks, live, err := startTicks(child)
		if err != nil || !live || ticks == 0 || child == pid && ticks == start {
			return false
		}
		successorPID = child
		architect = holder
		return true
	})
	t.Logf("replacement Oh My Pi process %d holds the root architect role in %s", successorPID, architect)
	kind := "worker-died"
	var received rigNotice
	r.await("the recovered root architect to receive the true process failure", paneReady, func() bool {
		got := r.noticesFor(architect, kind)
		if len(got) > 1 {
			t.Fatalf("the recovered root architect got %d %s receipts, want one", len(got), kind)
		}
		if len(got) == 0 {
			return false
		}
		received = got[0]
		return true
	})
	var envelope struct {
		EventID string `json:"event_id"`
		Payload string `json:"payload"`
	}
	var notice record.Notice
	if err := json.Unmarshal(received.data, &envelope); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil {
		t.Fatal(err)
	}
	failure := notice.Failure
	if received.seq == 0 || envelope.EventID == "" || notice.Role != claim.RoleArchitect {
		t.Fatalf("recovered architect %s got sequence %d event %s role %q, want an architect worker-died event", architect, received.seq, envelope.EventID, notice.Role)
	}
	structured := failure != nil && failure.Cause == string(supervise.CauseDied) && failure.Detail != "" && failure.Death != "" &&
		failure.Deaths.Count == 1 && failure.LaunchFailures.Limit == r.cfg.LaunchFailureLimit && failure.Deaths.Limit == r.cfg.LaunchFailureLimit &&
		failure.PromptFailures.Limit == r.cfg.PromptFailureLimit && failure.PromptRetires.Limit == r.cfg.PromptRetireLimit
	if requireFields && !structured {
		t.Fatalf("recovered architect %s got sequence %d event %s failure %+v, want the recorded process death and all four limits", architect, received.seq, envelope.EventID, failure)
	}
	t.Logf("recovered root architect structured failure fields present=%t failure=%+v reason=%q", structured, failure, notice.Reason)
	architectTranscript := r.boardQuietTranscript(r.architect, architect)
	r.await("the recovered architect's card and model receipt of its failure", paneReady, func() bool {
		event := "id: " + envelope.EventID + "\n"
		return len(rigCards(architectTranscript, event)) == 1 && modelRequests(false, `id: `+envelope.EventID+`\n`) > 0
	})
	t.Logf("recovered root architect %s got event %s at sequence %d in its model input with failure %+v", architect, envelope.EventID, received.seq, failure)

	successorClaim, _ := r.heldClaim(r.architect)
	t.Logf("resumed plugin session: holder %s (former %s), session file %s (former %s)",
		architect, former, successorClaim.SessionFile, formerClaim.SessionFile)
	if successorClaim.SessionFile == "" || successorClaim.SessionFile != formerClaim.SessionFile {
		t.Errorf("the recovered architect's plugin session file is %q, want the resumed %q", successorClaim.SessionFile, formerClaim.SessionFile)
	}
	redelivered, after := 0, 0
	for _, stored := range r.storedFor(architect) {
		if architect == former && stored.seq <= lastSeqBefore {
			continue
		}
		after++
		if id := rigEventID(stored.data); id != "" && beforeKill[id] {
			redelivered++
			t.Errorf("successor %s got old event %s again at sequence %d", architect, id, stored.seq)
		}
	}
	t.Logf("no old notice to the successor: %d envelopes before the kill, %d after it, %d of them repeated", len(beforeKill), after, redelivered)
	if len(beforeKill) == 0 || after == 0 {
		t.Errorf("old-notice comparison saw %d envelopes before and %d after the kill, want both non-zero", len(beforeKill), after)
	}

	r.await("the controller death-copy outbox to settle", paneReady, func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox
			where issue=$1 and kind='controller_notice' and payload->>'kind'=$2)`, r.rootIssue, kind).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	r.boardQuietBarrier(r.controller, controller, marker+"-after")
	r.awaitInboundIdle(r.controller)
	if modelRequests(true, marker+"-after") == 0 {
		t.Fatal("no controller model request contains both of its ordinary barriers")
	}
	if controllerAfter, _ := r.heldClaim(r.controller); controllerAfter.Session != controllerBefore.Session || controllerAfter.SessionFile != controllerBefore.SessionFile {
		t.Errorf("the controller changed session across the death: %s %s -> %s %s", controllerBefore.Session, controllerBefore.SessionFile, controllerAfter.Session, controllerAfter.SessionFile)
	}
	if n := modelRequests(true, `    kind: `+kind+`\n`); n != 0 {
		t.Errorf("a controller model request contains an automatic worker-died notice (%d requests)", n)
	}
	r.boardQuietAssert(r.controller, controller, record.NoticeKind(kind))
	for _, copy := range r.noticesFor(controller, kind) {
		id := rigEventID(copy.data)
		if id == "" || modelRequests(true, `id: `+id+`\n`) == 0 {
			t.Fatalf("restored controller death copy %s at sequence %d did not reach its model", id, copy.seq)
		}
		t.Logf("restored controller death copy %s at sequence %d reached its model in %s", id, copy.seq, controller)
	}
	t.Logf("controller %s processed both ordinary barriers around the actual root architect death", controller)
}
