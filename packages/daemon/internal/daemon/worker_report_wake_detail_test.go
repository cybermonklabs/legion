package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func storedReports(t *testing.T, js jetstream.JetStream, subject string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	var reports []string
	for next := uint64(1); ; {
		message, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return reports
		}
		if err != nil {
			t.Fatalf("read the next message on %s from %d: %v", subject, next, err)
		}
		reports = append(reports, fmt.Sprintf("%s %v %s", message.Subject, message.Header, message.Data))
		next = message.Sequence + 1
	}
}

func TestNoWorkerReportHoldsTheDetailOfAWake(t *testing.T) {
	t.Parallel()
	const documented, checked = "document-topic", "failing-check"
	const slugMarker, checkMarker = "markedslugq7x", "markedcheckq7x"
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{parallelStarts: true, outboxSweep: idleRigTick},
		idleRigSeed{name: documented, roles: implementer}, idleRigSeed{name: checked, roles: implementer, pull: true})
	byDocument, byCheck := rig.issue(documented), rig.issue(checked)
	topic := "notifications.dispatch.document." + rig.cfg.Project + "." + slugMarker + ".comment.created"
	rig.agents.setPlan(byDocument.key, string(byDocument.role), idleRigPlan{TakeTurn: true, Topics: []string{topic}})
	rig.launchIssues(rig.issues...)
	rig.awaitReleased(rig.issues...)
	rig.markPrompts()
	worker := notify.WorkerTopic(rig.project)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("tasks since the releases: %s was given %q; %s was given %q", documented, idleRigTexts(rig.newPrompts(byDocument)),
			checked, idleRigTexts(rig.newPrompts(byCheck)))
		for _, line := range strings.Split(rig.logs.String(), "\n") {
			if strings.Contains(line, "wake: ") || strings.Contains(line, "settlement") {
				t.Logf("the daemon: %s", line)
			}
		}
		for _, report := range storedReports(t, rig.js, worker) {
			t.Logf("a worker report: %s", report)
		}
	})
	requireTasked := func(issue idleRigIssue, words string) {
		t.Helper()
		if !testwait.Holds(time.Minute, idleRigPoll, func() bool {
			return slices.ContainsFunc(rig.newPrompts(issue), func(prompt idleRigMessage) bool { return strings.Contains(prompt.Text, words) })
		}) {
			t.Errorf("no task of %s holds %q within a minute of its wake", issue.name, words)
		}
	}

	comment, err := json.Marshal(map[string]any{
		"id": 9001, "issue_key": nil, "project": rig.cfg.Project, "seq": 9001, "type": "comment.created",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"id": "comment-9001", "body": "a comment on a document the session follows"},
	})
	if err != nil {
		t.Fatalf("encode the document's comment: %v", err)
	}
	publishEnvelopeOn(t, rig.js, topic, "dispatch", "dispatch-9001", string(comment))
	rig.awaitResumed(byDocument, 2)
	requireTasked(byDocument, topic)

	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	settlement, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(idleRigPullNumber(byCheck.key)), "sha": idleRigHead(byCheck.key),
		"check_runs": []map[string]any{{"name": checkMarker, "id": 1}}, "generation": 1,
		"snapshot": byCheck.key + "-settled", "settled_at": time.Now().UnixMilli(),
		"failed": group(checkMarker), "passed": group(), "running": group(), "queued": group(), "cancelled": group(), "skipped": group(),
		"failing_checks": []string{checkMarker},
	})
	if err != nil {
		t.Fatalf("encode the settlement: %v", err)
	}
	rig.publish(fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), idleRigPullNumber(byCheck.key)),
		"github", "checks-"+byCheck.key, string(settlement))
	rig.awaitResumed(byCheck, 2)
	requireTasked(byCheck, idleRigHead(byCheck.key)[:12]+" failed "+checkMarker)

	wakes := []struct{ kind, marker string }{{"wake followed_topic", slugMarker}, {"wake checks", checkMarker}}
	var reports []string
	testwait.Holds(time.Minute, idleRigPoll, func() bool {
		reports = storedReports(t, rig.js, worker)
		var queued int
		if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'worker_event' or kind like 'state%'`).Scan(&queued); err != nil {
			t.Fatalf("count the queued reports: %v", err)
		}
		return queued == 0 && !slices.ContainsFunc(wakes, func(wake struct{ kind, marker string }) bool {
			return !strings.Contains(strings.Join(reports, "\n"), wake.kind)
		})
	})
	reports = storedReports(t, rig.js, worker)
	t.Logf("%d reports on %s", len(reports), worker)
	for _, wake := range wakes {
		if !strings.Contains(strings.Join(reports, "\n"), wake.kind) {
			t.Errorf("no report on %s names a %s, so this test proves nothing for it", worker, wake.kind)
		}
		for _, report := range reports {
			if strings.Contains(report, wake.kind) {
				t.Logf("a report of %q: %s", wake.kind, report)
			}
			if strings.Contains(report, wake.marker) {
				t.Errorf("a report on %s holds %q, the detail of a %s: %s", worker, wake.marker, wake.kind, report)
			}
		}
		for _, report := range storedReports(t, rig.js, notify.StateTopic(rig.project)) {
			if strings.Contains(report, wake.marker) {
				t.Errorf("a report on %s holds %q, the detail of a %s: %s", notify.StateTopic(rig.project), wake.marker, wake.kind, report)
			}
		}
	}
}
