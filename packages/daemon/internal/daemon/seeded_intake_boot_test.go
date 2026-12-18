package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A legacy checkpoint with no Dispatch cursor uses the boot's listing and catch-up, not old log history.
func TestSeededMissingDurableUsesBootCatchUpWithoutReplayingHistory(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	root := r.key(1)
	r.cfg.AdmissionCap = 16
	r.caughtUpRoot(root, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + root, Since: record.EventMark{Seq: 6}}, 9)
	r.openQuestion(root, "ask-"+root, 6)

	// This event predates the daemon and is present only in the global log.
	r.board.place(r.key(99), "todo", "", false)
	r.board.sequence(r.key(99), "A1", 7)
	historical := r.issueUpdated(r.key(99), "todo", 7)
	r.store(historical)
	answer := r.askAnswered(root, "ask-"+root, 9, busPerson)
	r.store(answer)
	r.board.feed(root, 9)

	for n := range 8 {
		r.publishEnvelope(fmt.Sprintf("notifications.seeded.%d", n), map[string]any{"event_id": fmt.Sprintf("old-%d", n)})
	}
	retained := r.publish(answer)
	if retained != 9 {
		t.Fatalf("retained stream sequence = %d, want 9", retained)
	}
	stream, err := r.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(context.Background(), jetstream.WithPurgeSequence(retained)); err != nil {
		t.Fatalf("purge the missing range: %v", err)
	}
	consumer := "legion-go-" + r.cfg.Project + "-dispatch"
	if _, err := r.st.Pool().Exec(context.Background(), `insert into intake_epochs
		(consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at) values ($1, 1, 0, 3, $2, now())`, consumer, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("seed the legacy consumer position: %v", err)
	}
	r.board.startCountingReads()
	r.boot()
	r.handled(retained)
	var from, to int64
	var reason string
	var resolved bool
	if err := r.st.Pool().QueryRow(context.Background(), `select gap_from, gap_to, gap_reason, gap_resolved_at is not null
		from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&from, &to, &reason, &resolved); err != nil {
		t.Fatalf("read the recovered seeded gap: %v", err)
	}
	if from != 4 || to != 8 || reason != "retention" || !resolved {
		t.Fatalf("seeded gap = %d–%d %q resolved=%t, want resolved retention gap 4–8", from, to, reason, resolved)
	}
	if reads := r.board.pathReads("/api/v1/issues"); reads == 0 {
		t.Fatal("boot did not read the Dispatch issue listing")
	}
	mark := catchUpMark(root, 1, 9)
	testwait.Eventually(t, "boot catch-up applied the waiting root's answer", func() bool { return r.processedAs("daemon", mark) })
	if r.processed(historical.ID) {
		t.Fatalf("pre-daemon global-log event dispatch-%d was applied by seeded recovery", historical.ID)
	}
}
