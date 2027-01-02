//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
)

const twoReleasesWaitingOn = "the owner's answer on the earlier plan"

const twoReleasesBackReason = "a must be done again before its acceptance"

func (r *twoReleasesRun) earlierWait(l *ownerStepsClientLive, worker attestationTask) api.WaitView {
	t := r.t
	t.Helper()
	key := l.key
	wakeAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	declared := l.older(worker.worker, "tool", map[string]any{"host": "omp", "input": map[string]any{"op": "declare_wait",
		"waiting_on": twoReleasesWaitingOn, "wake_at": wakeAt.Format(time.RFC3339)}}, nil)
	r.record(twoReleasesOp{ID: "legion-claims-wait", Daemon: "B", Outcome: earlierOutcome(declared), Detail: declared.String()})
	if !declared.OK {
		t.Fatalf("the earlier tool's declare_wait of %s's task a %s, want the wait recorded", key, declared)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(declared.Answer, &answer); err != nil || answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("the earlier tool's declare_wait of %s's task a answered %s (%v), want the recorded wait", key, declared.Answer, err)
	}
	stands := twoReleasesTaskWait(l, answer.Wait.ID)
	if !stands.Current || stands.EndedAt != nil || stands.Attempt != worker.start.Run || stands.Launch != worker.start.Launch ||
		stands.Session != worker.worker.session || stands.WaitingOn != twoReleasesWaitingOn || !stands.WakeAt.Equal(wakeAt) {
		t.Fatalf("Dispatch records the wait %s of %s as %+v, want it current on task a's attempt %s launch %d in session %s, waiting on %q until %s",
			answer.Wait.ID, key, stands, worker.start.Run, worker.start.Launch, worker.worker.session, twoReleasesWaitingOn, wakeAt.Format(time.RFC3339))
	}
	owed := twoReleasesOwed(l, worker.worker)
	if owed.Wait == nil || owed.Wait.ID != stands.ID {
		t.Fatalf("the owed read of %s's implementer names the wait %+v after the earlier tool's declare_wait, want %s", key, owed.Wait, stands.ID)
	}
	l.note("the earlier tool's declare_wait of %s's implementer %s; Dispatch records the wait %s on task a's attempt %s launch %d in session %s until %s, and the claim's owed read names it",
		key, declared, stands.ID, stands.Attempt, stands.Launch, stands.Session, stands.WakeAt.Format(time.RFC3339))
	return *answer.Wait
}

func (r *twoReleasesRun) earlierNews(l *ownerStepsClientLive, worker attestationTask, wait api.WaitView) {
	t := r.t
	t.Helper()
	key := l.key
	news := l.older(worker.worker, "news", map[string]any{"host": "omp"}, nil)
	outcome := earlierOutcome(news)
	var ended api.WaitNewsResponse
	if news.OK && (len(news.Told) != 1 || json.Unmarshal(news.Told[0], &ended) != nil || !ended.Ended) {
		outcome = "the daemon did not end the wait"
	}
	r.record(twoReleasesOp{ID: "legion-claims-wait-news", Daemon: "B", Outcome: outcome, Detail: news.String()})
	if outcome != "ok" {
		t.Fatalf("the earlier reminder's news on %s's wait %s %s, told %s; want one answer of the daemon that ends the wait", key, wait.ID, news, news.Told)
	}
	over := twoReleasesTaskWait(l, wait.ID)
	if over.Current || over.EndedAt == nil || over.EndReason != report.WaitEndInterrupted {
		t.Fatalf("Dispatch records the wait %s of %s as %+v after the earlier reminder's news, want it ended as %s", wait.ID, key, over, report.WaitEndInterrupted)
	}
	owed := twoReleasesOwed(l, worker.worker)
	if owed.Wait != nil || !owed.Owes {
		t.Fatalf("the owed read of %s's implementer answers %+v after the news ended its wait, want task a owed and no wait", key, owed)
	}
	l.note("the earlier reminder's news on %s's wait %s was answered %s; Dispatch ended the wait at %s (%s), and the claim's owed read names %q and no wait",
		key, wait.ID, news.Told[0], over.EndedAt.Format(time.RFC3339), over.EndReason, owed.Work)
}

func (r *twoReleasesRun) earlierBackward(l *ownerStepsClientLive, architect *stepClaimant, worker attestationTask) {
	t := r.t
	t.Helper()
	key := l.key
	before := readTypedPlan(t, l.reads, key)
	moved := l.older(architect, "tool", map[string]any{"host": "omp", "input": map[string]any{"op": "request_backward_move", "issue": key,
		"to": "implementing", "reason": twoReleasesBackReason, "task": "a"}}, nil)
	r.record(twoReleasesOp{ID: "legion-phase-backward-task-plan", Daemon: "B", Outcome: earlierOutcome(moved), Detail: moved.String()})
	after := readTypedPlan(t, l.reads, key)
	if was, is := twoReleasesSignOffView(before, worker.start.Run), twoReleasesSignOffView(after, worker.start.Run); was != is {
		t.Fatalf("the earlier tool's request_backward_move of %s task a %s, and Dispatch changed:\nbefore %s\nafter  %s", key, moved, was, is)
	}
	l.note("the earlier tool's request_backward_move of %s task a %s; Dispatch holds the same tasks and attempts before and after it", key, moved)
}

func twoReleasesTaskWait(l *ownerStepsClientLive, id string) report.TaskWait {
	t := l.t
	t.Helper()
	view := readTypedPlan(t, l.reads, l.key)
	for _, wait := range view.TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("Dispatch records no wait %s on %s: %+v", id, l.key, view.TaskWaits())
	return report.TaskWait{}
}

func twoReleasesOwed(l *ownerStepsClientLive, c *stepClaimant) api.OwedResponse {
	t := l.t
	t.Helper()
	status, body := l.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}, false)
	var owed api.OwedResponse
	if status != http.StatusOK || json.Unmarshal(body, &owed) != nil {
		t.Fatalf("the owed read of the %s claim %s = %d %s, want 200 with what it owes", c.role, c.token, status, body)
	}
	return owed
}
