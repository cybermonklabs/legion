package daemon

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A forged issue notice names a revision Dispatch never reaches. The task issue worker refuses it
// and returns it to JetStream after NakDelay, again and again (intake/task_issue.go:925-929, 941-944).
// R72 (spec.md:493): a missed update cannot strand eligible work. So a genuine notice of another
// issue, published after the forged one on the same consumer, must still be read and settled.
func TestAForgedIssueNoticeHoldsUpNoLaterNoticeOfAnotherIssue(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	forgedKey, genuineKey := r.key(1), r.key(2)
	for _, key := range []string{forgedKey, genuineKey} {
		r.seedRoot(r.rootAt(key, phase.Implementing))
	}
	var genuineReads atomic.Int64
	var genuineRevision atomic.Int64
	genuineRevision.Store(1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, forgedKey):
			writeCutoverSnapshot(t, w, r.cfg.Project, forgedKey, 1)
		case cutoverSnapshot(req, genuineKey):
			genuineReads.Add(1)
			writeHeadOfLineSnapshot(t, w, r.cfg.Project, genuineKey, genuineRevision.Load())
		default:
			return false
		}
		return true
	})
	r.boot()

	unsettled := func(key string) int {
		return len(r.lines("intake: the issue worker could not settle the notification", map[string]any{"issue": key}))
	}
	consumer := func() (ackPending int, pending, floor uint64) {
		ctx := testwait.Context(t)
		stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatalf("open the notification stream: %v", err)
		}
		held, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-dispatch")
		if err != nil {
			return -1, 0, 0
		}
		info := held.CachedInfo()
		return info.NumAckPending, info.NumPending, info.AckFloor.Stream
	}

	forged := r.issueUpdated(forgedKey, "in_progress", 50)
	forgedSeq := r.publish(forged)
	testwait.Eventually(t, "the forged notice of "+forgedKey+" returned to JetStream twice", func() bool { return unsettled(forgedKey) >= 2 })

	genuineRevision.Store(2)
	genuine := r.issueUpdated(genuineKey, "in_progress", 2)
	r.store(genuine)
	genuineSeq := r.publish(genuine)
	published := time.Now()
	testwait.Eventually(t, "the genuine notice of "+genuineKey+" settled while the forged one is still held", func() bool {
		ackPending, pending, floor := consumer()
		return genuineReads.Load() > 0 && ackPending == 1 && pending == 0 && floor < forgedSeq
	})
	took := time.Since(published)
	if n := unsettled(genuineKey); n != 0 {
		t.Fatalf("the worker could not settle the genuine notice of %s %d times, want none", genuineKey, n)
	}
	before := unsettled(forgedKey)
	time.Sleep(3 * time.Second)
	ackPending, pending, floor := consumer()
	after := unsettled(forgedKey)
	if ackPending != 1 || pending != 0 || floor >= forgedSeq || after <= before {
		t.Fatalf("after 3s: ack pending %d, pending %d, ack floor %d (forged at %d, genuine at %d), forged returns %d -> %d; want the forged notice alone held and still returned",
			ackPending, pending, floor, forgedSeq, genuineSeq, before, after)
	}
	t.Logf("liveness: the genuine notice at stream %d settled %s after publication; the forged notice at stream %d was returned %d times so far and holds the ack floor at %d",
		genuineSeq, took.Round(time.Millisecond), forgedSeq, after, floor)
}

func writeHeadOfLineSnapshot(t *testing.T, w http.ResponseWriter, project, issue string, revision int64) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"issue": issue, "project": project, "revision": revision, "repository": liveRepo, "open": true,
		"status": "in_progress", "labeled": true,
		"approval":  map[string]any{"required": false, "approved": true, "revision": revision, "cited": []any{}},
		"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
		"parent":    nil, "children": []any{}, "asks": []any{}, "plan": nil,
		"tasks": []any{}, "attempts": []any{}, "failure_rounds": []any{}, "checks": []any{},
		"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
	}); err != nil {
		t.Errorf("write workflow snapshot for %s: %v", issue, err)
	}
}
