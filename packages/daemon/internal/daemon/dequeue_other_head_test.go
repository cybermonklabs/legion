package daemon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A dequeue whose merge evidence names a head the record does not hold is no confirmed merge of
// the pull request at the head the issue merges: the event and the record disagree, so the daemon
// must not record the merge from the event alone. It reads the pull request, or leaves the merge
// to its own webhook, as it does for any other removal at another head.
func TestADequeueAtAnotherHeadIsNoConfirmedMerge(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	issue := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	rig.boot(t)
	rig.github.answer(issue.number, dequeueMerged)
	reads := rig.github.reads(issue.number)
	other := dequeueHead(9000 + issue.number)
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "dequeued", "repo": startedAgainRepo, "number": strconv.Itoa(issue.number),
		"title": "the issue the merge queue let go", "author": "legion-implement[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, issue.number),
		"head_sha": other, "sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(issue.key),
		"head_repo": startedAgainRepo, "base_ref": "main", "merged": "true", "merge_commit_sha": dequeueHead(7000 + issue.number),
		"merged_at": time.Now().UTC().Format(time.RFC3339), "reason": "MERGE", "state": "closed",
		"updated_at": time.Now().UTC().Format(time.RFC3339), "body": "Dispatch: " + issue.key,
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(startedAgainRepo, "/", "."), issue.number)
	eventID := rig.cfg.Project + "-dequeued-other-head-" + issue.key
	publishDaemonGrantEnvelope(t, rig.js, subject, "github", eventID, string(payload))
	rig.await(t, "the daemon to apply the dequeue", func() bool {
		var taken bool
		_ = rig.pool.QueryRow(t.Context(), "select exists(select 1 from processed_events where source = 'github' and event_id = $1)", eventID).Scan(&taken)
		return taken
	})
	// A merge recorded from the event alone lands within the apply; a read, if one is made, lands
	// within the outbox's next tries.
	time.Sleep(2 * time.Second)
	var state, head string
	if err := rig.pool.QueryRow(t.Context(), "select state, head_sha from pull_requests where repo = $1 and number = $2",
		startedAgainRepo, issue.number).Scan(&state, &head); err != nil {
		t.Fatal(err)
	}
	if state == string(record.PullRequestMerged) && rig.github.reads(issue.number) == reads {
		t.Fatalf("a dequeue at head %s, which the record (at %s) does not hold, recorded the merge at %s with no read of the pull request", other, issue.head, head)
	}
}
