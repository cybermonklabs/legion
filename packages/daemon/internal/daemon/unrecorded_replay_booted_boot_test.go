package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The boot rule, through startDaemon: a kept review whose read fails never holds back the boot. Two
// issues each
// link a pull request the daemon does not record; one of them, on a branch of no task, has a
// person's review kept by a first boot, whose author's permission the daemon reads before the
// recording applies it (resolveKeptReview; the review App's own review reads nothing, so no read of
// it can fail). The daemon stops, a claim the daemon suspended is recorded for the other issue's
// phase, and GitHub fails every read of the kept review's author's permission. The daemon boots
// again:
//   - its boot fact (DaemonBooted) applies, the other pull request is recorded by the boot's read of
//     links, and the suspended claim starts;
//   - the pull request whose kept review cannot be read has no row, and its review stays kept;
//   - once GitHub answers the read, the link read the boot queued for it records the pull request
//     and applies the review once;
//   - the decoder's index then holds that pull request's head branch, which the boot left out with
//     its read (workflowRuntime.booted sets the heads of the reads that applied): a push to the
//     branch is the pull request's push, recorded on its row, and not a base push.
//
// Control: let the boot roll back on the failing read (workflowRuntime.booted's
// intake.BootWithout taken away), and the boot fact never applies within the bound. Control: take
// away the head the link read sets once it has committed (outbox.pullRequestLinkRead's linkHead),
// and the push is a base push, which records nothing on the row.
func TestABootLeavesOutAPullRequestWhoseKeptReviewCannotBeRead(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	failing := b.row(replayRowSpec{name: "a kept review whose author's permission cannot be read", at: phase.Reviewing, reviewer: true, branch: "contrib/u1-held-review"})
	other := b.row(replayRowSpec{name: "a linked pull request beside it", at: phase.Implementing})
	b.boot(nil)
	failing.runs(t)
	other.runs(t)
	review := failing.publishKind("review", "")
	failing.awaitMark("github", review)
	if got := failing.kept(); !slices.Equal(got, []string{"review"}) {
		t.Fatalf("kept facts of #%d = %v, want the person's review", failing.number, got)
	}
	b.stop()

	session := "ses_suspended_" + randomSuffix(t)[:6]
	st, err := testpg.OpenStore(context.Background(), b.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if _, err := st.AdmitClaim(context.Background(), supervise.Claim{Token: other.implementer, Project: b.project, Tree: other.key, Issue: other.key,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
		Session: session, SessionFile: t.TempDir() + "/" + session + ".jsonl"}); err != nil {
		t.Fatalf("record %s's implementer as the daemon suspended it: %v", other.key, err)
	}
	st.Close()
	writePrompt(t, b.cfg, other.implementer)
	for _, r := range []*replayRow{failing, other} {
		r.pull.open()
		r.pull.arm()
		b.showLinks(r)
	}
	failing.pull.failPermission(http.StatusInternalServerError)

	b.boot(nil)
	other.awaitRecorded("#" + other.key + " recorded by the boot's read of links")
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "the start of "+string(other.implementer)+", which the daemon suspended", func() bool {
		for _, call := range b.rt.Calls() {
			if (call.Method == "Resume" || call.Method == "Spawn") && call.Spec.Claim == other.implementer {
				return true
			}
		}
		return false
	})
	if body, permission := failing.pull.reads(); permission == 0 || body != 0 {
		t.Fatalf("the boot read the kept review's author's permission %d times and its body %d times, want the failed permission read this test is of and no body read", permission, body)
	}
	if failing.recorded() {
		t.Fatalf("#%d is recorded while its kept review's permission read fails, want no row", failing.number)
	}
	if got := failing.kept(); !slices.Equal(got, []string{"review"}) {
		t.Fatalf("kept facts of #%d after the boot = %v, want the review still kept", failing.number, got)
	}

	failing.pull.failPermission(0)
	failing.awaitRecorded("#" + failing.key + " recorded by the link read the boot queued")
	failing.settle()
	if got := failing.kept(); len(got) != 0 {
		t.Fatalf("kept facts of #%d after its recording = %v, want none", failing.number, got)
	}
	reviews := 0
	for _, name := range failing.applies() {
		if name == "review" {
			reviews++
		}
	}
	if reviews != 1 {
		t.Fatalf("the kept review applied %d times, want once: the facts applied %q", reviews, failing.applies())
	}
	if got := failing.record(); len(got.Reviews) != 1 || !hasReplayPersonApproval(got) {
		t.Fatalf("#%d's stored reviews after the queued read = %+v, want the writer's approval once", failing.number, got.Reviews)
	}

	// The link read sets the head once it has committed, and only then finishes its outbox row.
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "the finish of the link read of #"+failing.key, func() bool {
		var left int
		if err := b.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`, failing.key,
			string(record.OutboxKindPullRequestLinkRead)).Scan(&left); err != nil {
			t.Fatalf("count the link reads of %s: %v", failing.key, err)
		}
		return left == 0
	})
	push, err := json.Marshal(map[string]string{"kind": "push", "repo": failing.spelled, "ref": "refs/heads/" + failing.branch,
		"before": failing.head, "after": failing.live, "pusher": "a-person", "sender": "a-person"})
	if err != nil {
		t.Fatal(err)
	}
	pushed := failing.key + "/push"
	b.publish(fmt.Sprintf("notifications.github.%s.push.branch.%s", strings.ReplaceAll(failing.spelled, "/", "."), failing.branch), "github", pushed, string(push))
	failing.awaitMark("github", pushed)
	var recorded bool
	if err := b.pool.QueryRow(context.Background(), `select pushes @> jsonb_build_array(jsonb_build_object('sha', $3::text)) from pull_requests
		where lower(repo) = lower($1) and number = $2`, failing.repo, failing.number, failing.live).Scan(&recorded); err != nil {
		t.Fatalf("read the pushes of #%d: %v", failing.number, err)
	}
	if !recorded {
		t.Fatalf("the push to %s is not recorded on #%d: the decoder's index holds no head branch of the pull request the boot left out", failing.branch, failing.number)
	}
	t.Logf("the boot rule: boots %s, then %s", b.bootTook.Round(time.Millisecond), b.secondBoot.Round(time.Millisecond))
}
