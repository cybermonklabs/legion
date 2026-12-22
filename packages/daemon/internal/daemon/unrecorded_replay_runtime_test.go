package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The runtime-level runs of c-unrecorded-replay's R6 behaviours that no startDaemon test covers yet.
// Each fails when its behaviour breaks while every remaining test passes, so it stays until it is
// ported to the startDaemon rig.

// linkRead applies the read of #86 linked from CAPTURE-1 at point, under event id read, as the
// outbox's link read applies it, #86 open at head on branch.
func (r *replayRig) linkRead(read, branch, head string, point intake.StreamPoint) error {
	if _, err := r.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
		on conflict do nothing`); err != nil {
		return err
	}
	fact := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: head,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main", URL: "https://github.com/acme/widgets/pull/86",
		StreamAt: point}
	_, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:86:"+read, fact, r.w.handlers...)
	return err
}

// The comparison of an unpositioned head read must still take the pull request's identity key.
// Otherwise it can overtake a kept settlement before the pull request is recorded.
//
//nolint:paralleltest // intake.UseTestHooks sets process-wide hooks.
func TestRuntimeAFollowHeadSynchronizeWaitsBehindAKeptSettlement(t *testing.T) {
	order := newKindRig(t, "settlement")
	pool, w := order.pool, order.w
	if err := order.deliver(5, "checks-86", replayFact("settlement")); err != nil {
		t.Fatalf("keep the check settlement: %v", err)
	}
	const recorderID = "link-read:CAPTURE-1:86:serialize"
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	restore := intake.UseTestHooks(intake.TestHooks{Unserialized: true, AfterPullRequestKeys: func(_ context.Context, _, eventID string, _ intake.Fact) {
		if eventID == recorderID {
			once.Do(func() { close(held); <-release })
		}
	}})
	defer restore()
	recorded, followed := make(chan error, 1), make(chan error, 1)
	go func() {
		recorded <- order.linkRead("serialize", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11})
	}()
	select {
	case <-held:
	case err := <-recorded:
		t.Fatalf("the recorder ended before its hold: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the recorder never reached its hold")
	}
	go func() {
		head := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead}
		_, err := intake.ApplyFact(context.Background(), w.pool, "github", "head-read:86", head, w.handlers...)
		followed <- err
	}()
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		select {
		case err := <-followed:
			followed <- err
			return true
		default:
			return identityLockWaiters(t, pool) > 0
		}
	}) {
		t.Fatal("the followHead synchronize neither waited on #86's identity nor committed")
	}
	close(release)
	for name, done := range map[string]chan error{"the recorder": recorded, "the followHead synchronize": followed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	if want, got := []string{"link read", "settlement of " + captureHead[:7], "synchronize to " + replayMovedHead[:7]}, order.applies(); !slices.Equal(got, want) {
		t.Fatalf("the facts applied in order %q, want %q: the kept settlement must precede the followHead synchronize", got, want)
	}
	if _, pr := capturePhase(t, pool); pr == nil || pr.HeadSHA != replayMovedHead {
		t.Fatalf("#86 = %+v, want it at the followed head %s", pr, replayMovedHead)
	}
}
