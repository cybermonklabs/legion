//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const releasedGoalWakeControl = "LEGION_E2E_RELEASED_GOAL_WAKE_CONTROL"

func TestReleasedArchitectTakesItsGoalWakeInIssuePod(t *testing.T) {
	const title = "Released architect goal wake"
	const task = "The architect is waiting for an owner item. Reply READY and do not use tools."
	const plan = `# Plan

:::plan_task{#requested}
Check the requested work.
:::

:::plan_task{#other}
Check unrelated work on the same issue.
:::
`
	control := os.Getenv(releasedGoalWakeControl)
	if control != "" && control != "wrong-item" {
		t.Fatalf("%s = %q, want empty or wrong-item", releasedGoalWakeControl, control)
	}
	p := newFirstMessageIssuePod(t, title)
	r, issue := p.rig, p.issue
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "plan.md", "content": plan}, nil)
	r.cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 1
	seedFirstMessagePod(t, r, issue, title, phase.Admitted, claim.RoleArchitect, task)
	p.boot(t, func(o *overrides) { o.idleTick = 5 * time.Second })

	ctx := testwait.Context(t)
	token := r.token(issue, claim.RoleArchitect)
	r.awaitReady(token)
	initial := firstMessagePodClaim(t, r, token)
	p.requirePod(t, initial)
	sessions := p.openSessions(t)
	r.await("the real host to take the starting task", 3*time.Minute, func() bool {
		return r.standin.turnsHolding(task) > 0
	})
	r.await("the architect to hold its Dispatch goal", 2*time.Minute, func() bool {
		read := readReleasedWakeItems(t, r, issue)
		return read.Goal != nil && read.Goal.Holder.Session == initial.Session
	})
	before := readReleasedWakeItems(t, r, issue)
	if !before.LegionManaged || before.Goal == nil || before.Goal.ID == "" || before.Goal.EndedAt != nil || before.Goal.Holder.Kind != "architect_role" {
		t.Fatalf("%s did not read an active architect goal: %+v", issue, before)
	}
	if requested, other := before.item(t, "requested"), before.item(t, "other"); requested.ID == other.ID {
		t.Fatalf("the two owner items share %q", requested.ID)
	}

	oldPod := initial.Locator.Sandbox
	var releasedAt time.Time
	r.await("the architect's claim to be released and its original pod deleted", 8*time.Minute, func() bool {
		c, found := firstMessageRecordedClaim(t, r, token)
		if !found || !c.Released() || c.Locator != nil {
			return false
		}
		if c.Session != initial.Session || c.SessionFile != initial.SessionFile {
			t.Fatalf("release changed the architect's session or file: (%s, %s) to (%s, %s)", initial.Session, initial.SessionFile, c.Session, c.SessionFile)
		}
		pod, err := p.client.CoreV1().Pods(oldPod.Namespace).Get(ctx, oldPod.Name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatalf("read the released pod: %v", err)
		}
		if err == nil && string(pod.UID) != oldPod.PodUID {
			t.Fatalf("pod %s was replaced before the goal wake", oldPod.Name)
		}
		if !apierrors.IsNotFound(err) {
			return false
		}
		releasedAt = time.Now()
		return true
	})
	wakeBaseline := firstMessageLastWake(r, token, true)
	t.Logf("released %s: deleted pod %s, retained session %s", token, oldPod.PodUID, initial.Session)

	soon := time.Now().UTC().Add(5 * time.Second).Truncate(time.Microsecond)
	requestedAt, otherAt := soon, soon.Add(time.Hour)
	if control == "wrong-item" {
		requestedAt, otherAt = otherAt, requestedAt
	}
	checkInReleasedWake(t, r, issue, before, requestedAt, otherAt)
	after := readReleasedWakeItems(t, r, issue)
	if after.Goal == nil || after.Goal.ID != before.Goal.ID {
		t.Fatalf("the check-in changed the issue's goal: before %+v, after %+v", before.Goal, after.Goal)
	}
	for block, at := range map[string]time.Time{"requested": requestedAt, "other": otherAt} {
		old, next := before.item(t, block), after.item(t, block)
		if next.ID != old.ID || next.Revision != old.Revision+1 || next.State != "waiting" || !next.CheckAt.Equal(at) {
			t.Fatalf("%s after the check-in = %+v; want the same item at revision %d waiting until %s", block, next, old.Revision+1, at)
		}
	}
	requested := after.item(t, "requested")
	var wake releasedWakePayload
	var recordedID string
	r.await("Dispatch to record the due time wait", 3*time.Minute, func() bool {
		for _, e := range scratchEventsOf(t, r.scratch.base, issue) {
			if e.Type != "goal.wake" {
				continue
			}
			if err := json.Unmarshal(e.Payload, &wake); err != nil {
				t.Fatalf("decode Dispatch's wake event %d: %v", e.ID, err)
			}
			if e.ID <= 0 || wake.WakeID == "" || wake.GoalID != before.Goal.ID || wake.Issue != issue || wake.Reason != "check_due" {
				t.Fatalf("bad due wake on %s: event %d, %+v", issue, e.ID, wake)
			}
			recordedID = strconv.FormatInt(e.ID, 10)
			return true
		}
		return false
	})
	// A keep written by Dispatch's outbox can be picked up by the listener's five-minute sweep.
	r.await("the daemon to acknowledge the listener's kept role wake", 7*time.Minute, func() bool {
		seq := firstMessageLastWake(r, token, true)
		return seq > wakeBaseline && wakeAcked(ctx, r.nats.js, r.cfg.Project, seq)
	})

	resumed := firstMessagePodClaim(t, r, token)
	p.requirePod(t, resumed)
	if resumed.Session != initial.Session || resumed.SessionFile != initial.SessionFile || resumed.Locator.Sandbox.PodUID == oldPod.PodUID {
		t.Fatalf("wake resumed session %s (%s) in pod %s; want original session %s (%s) in a replacement for pod %s",
			resumed.Session, resumed.SessionFile, resumed.Locator.Sandbox.PodUID, initial.Session, initial.SessionFile, oldPod.PodUID)
	}
	var copy storedMessage
	var envelope releasedWakeEnvelope
	roleTopic := "notifications.role." + string(token)
	r.await("the listener's targeted copy of the due wake in the continued session", 3*time.Minute, func() bool {
		for _, stored := range r.storedFor(resumed.Session) {
			var frame releasedWakeEnvelope
			if json.Unmarshal(stored.data, &frame) != nil || frame.Source != "dispatch" || frame.SourceEventID != recordedID {
				continue
			}
			var event struct {
				Type    string              `json:"type"`
				Payload releasedWakePayload `json:"payload"`
			}
			if err := json.Unmarshal([]byte(frame.Payload), &event); err != nil {
				t.Fatalf("decode the listener's dispatch frame: %v", err)
			}
			if event.Type != "goal.wake" || event.Payload != wake || frame.Topic != roleTopic || frame.EventID == "" || frame.KeptAt < releasedAt.UnixMilli() {
				t.Fatalf("session %s stored the wrong copy of Dispatch event %s: %+v, %+v", resumed.Session, recordedID, frame, event)
			}
			copy, envelope = stored, frame
			return true
		}
		return false
	})

	cards := func() []string {
		body, found, err := ompsessions.Read(ctx, sessions, initial.SessionFile)
		if err != nil || !found {
			t.Fatalf("read continued session %s (%s): found=%t error=%v", initial.Session, initial.SessionFile, found, err)
		}
		read := sessionsReadTranscript(body)
		for _, input := range read.inputs {
			if strings.Contains(input, task) {
				return read.envoy
			}
		}
		t.Fatalf("continued transcript %s no longer contains the architect's original task", initial.SessionFile)
		return nil
	}
	var shown string
	r.await("Oh My Pi to write the targeted wake card in the continued transcript", 3*time.Minute, func() bool {
		for _, card := range cards() {
			if releasedWakeCardField(card, "id", envelope.EventID) {
				shown = card
				return true
			}
		}
		return false
	})
	for field, value := range map[string]string{"type": "goal.wake", "goal_id": wake.GoalID, "issue": issue, "item_id": wake.ItemID,
		"revision": strconv.FormatInt(wake.Revision, 10), "wake_id": wake.WakeID, "reason": "check_due"} {
		if !releasedWakeCardField(shown, field, value) {
			t.Fatalf("the continued session's wake card does not name %s=%s:\n%s", field, value, shown)
		}
	}
	t.Logf("session %s continued in pod %s; Dispatch event %s reached it as Envoy event %s, goal %s, item %s revision %d, wake %s",
		resumed.Session, resumed.Locator.Sandbox.PodUID, recordedID, envelope.EventID, wake.GoalID, wake.ItemID, wake.Revision, wake.WakeID)
	if control == "wrong-item" {
		other := after.item(t, "other")
		if wake.ItemID != other.ID || wake.Revision != other.Revision {
			t.Fatalf("control fixture did not deliver the other item %s revision %d: %+v", other.ID, other.Revision, wake)
		}
	}
	if wake.ItemID != requested.ID || wake.Revision != requested.Revision {
		t.Fatalf("wrong goal wake reached the continued session: item %s revision %d; want requested item %s revision %d", wake.ItemID, wake.Revision, requested.ID, requested.Revision)
	}

	// Replay the listener's exact frame on its original session subject with a new stream sequence.
	// Reusing the publish id would let JetStream drop it before the real host sees it.
	stream, err := r.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	original, err := stream.GetMsg(ctx, copy.seq)
	if err != nil {
		t.Fatalf("read the original session frame at %d: %v", copy.seq, err)
	}
	replay, err := r.nats.js.Publish(ctx, original.Subject, original.Data)
	if err != nil || replay.Duplicate || replay.Sequence <= copy.seq {
		t.Fatalf("store a second stream delivery of event %s: ack=%+v error=%v", envelope.EventID, replay, err)
	}
	r.await("the resumed host's session consumer to acknowledge the second delivery", 3*time.Minute, func() bool {
		consumer, err := stream.Consumer(ctx, "s-"+resumed.Session)
		if err != nil {
			return false
		}
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= replay.Sequence
	})
	count := 0
	for _, card := range cards() {
		if releasedWakeCardField(card, "id", envelope.EventID) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("continued session wrote %d cards for event %s (deliveries %d and %d), want one", count, envelope.EventID, copy.seq, replay.Sequence)
	}
	t.Logf("Oh My Pi acknowledged both deliveries (%d and %d) and wrote one card for wake %s", copy.seq, replay.Sequence, wake.WakeID)
}

type releasedWakePayload struct {
	GoalID   string `json:"goal_id"`
	Issue    string `json:"issue"`
	ItemID   string `json:"item_id"`
	Revision int64  `json:"revision"`
	WakeID   string `json:"wake_id"`
	Reason   string `json:"reason"`
}

type releasedWakeEnvelope struct {
	Source        string `json:"source"`
	Topic         string `json:"topic"`
	SourceEventID string `json:"source_event_id"`
	EventID       string `json:"event_id"`
	Payload       string `json:"payload"`
	KeptAt        int64  `json:"kept_at"`
}

type releasedWakeItem struct {
	ID       string    `json:"item_id"`
	Block    string    `json:"block_id"`
	Kind     string    `json:"kind"`
	State    string    `json:"state"`
	Revision int64     `json:"revision"`
	CheckAt  time.Time `json:"check_at"`
}

type releasedWakeItems struct {
	LegionManaged bool `json:"legion_managed"`
	Goal          *struct {
		ID      string     `json:"goal_id"`
		EndedAt *time.Time `json:"ended_at"`
		Holder  struct {
			Kind    string `json:"kind"`
			Session string `json:"session_id"`
		} `json:"holder"`
	} `json:"goal"`
	Items []releasedWakeItem `json:"items"`
}

func readReleasedWakeItems(t *testing.T, r *rig, issue string) releasedWakeItems {
	t.Helper()
	var answer releasedWakeItems
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v2/issues/"+issue+"/items", nil, &answer)
	return answer
}

func (items releasedWakeItems) item(t *testing.T, block string) releasedWakeItem {
	t.Helper()
	for _, item := range items.Items {
		if item.Block == block && item.Kind == "owner" && item.ID != "" && item.Revision > 0 {
			return item
		}
	}
	t.Fatalf("no durable owner item for block %q: %+v", block, items.Items)
	return releasedWakeItem{}
}

func checkInReleasedWake(t *testing.T, r *rig, issue string, before releasedWakeItems, requestedAt, otherAt time.Time) {
	t.Helper()
	changes := make([]map[string]any, 0, 2)
	for block, at := range map[string]time.Time{"requested": requestedAt, "other": otherAt} {
		item := before.item(t, block)
		changes = append(changes, map[string]any{"item_id": item.ID, "revision": item.Revision,
			"state": "waiting", "waits_on": map[string]string{"kind": "time"}, "check_at": at})
	}
	status, body, err := dispatchExchange(scratchDispatchClient, r.scratch.base, http.MethodPost, "/api/v2/issues/"+issue+"/plan-updates",
		map[string]any{"note": "Record two time waits while the architect is released.", "changes": changes}, func(req *http.Request) {
			signedInAsThePerson(req)
			req.Header.Set("Idempotency-Key", "released-wake-"+issue)
		})
	if err != nil || status != http.StatusOK {
		t.Fatalf("write the time waits for %s: status=%d body=%s error=%v", issue, status, body, err)
	}
}

func releasedWakeCardField(card, key, value string) bool {
	want := key + ": " + value
	for line := range strings.SplitSeq(card, "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}
