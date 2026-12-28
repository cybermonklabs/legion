package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch boots the daemon through run over a root that waits on a
// person's answer to its question, while Dispatch holds the answer that the daemon missed while it was down. No event
// arrives after the boot, so only the boot can apply the answer: it ends the root's wait.
func TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 16
	key := r.key(1)
	r.caughtUpRoot(key, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 6}}, 9)
	r.openQuestion(key, "ask-"+key, 6)
	r.store(r.askAnswered(key, "ask-"+key, 9, busPerson))

	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })

	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return r.recorded(key).Awaiting == nil }) {
		t.Fatalf("a minute after the boot, with no event since, the root is %s; want the person's answer applied and the wait ended",
			waitShown(r.recorded(key)))
	}
	if !r.processedAs(catchUpSource, catchUpMark(key, 1, 9)) {
		t.Fatalf("processed_events holds no (%s, %s), want the boot's catch-up to have applied the answer", catchUpSource, catchUpMark(key, 1, 9))
	}
}
