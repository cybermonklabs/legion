package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The architect's boot rule (dispatch://INFRA-9065/comment/08fa6f6d-512e-43a5-9a25-aabb4d4af84f),
// through startDaemon: a kept review whose read fails never holds back the boot. Two issues each
// link a pull request the daemon does not record; one of them has the review App's review kept,
// whose body the listener truncated, kept by a first boot. The daemon stops, a claim the daemon
// suspended is recorded for the other issue's phase, and GitHub fails every read of the kept
// review's body. The daemon boots again:
//   - its boot fact (DaemonBooted) applies, the other pull request is recorded by the boot's read of
//     links, and the suspended claim starts;
//   - the pull request whose kept review cannot be read has no row, and its review stays kept;
//   - once GitHub answers the read, the link read the boot queued for it records the pull request
//     and applies the review once.
//
// Control: let the boot roll back on the failing read (intake.ApplyFact's bootWithout taken away),
// and the boot fact never applies within the bound.
func TestABootLeavesOutAPullRequestWhoseKeptReviewCannotBeRead(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	failing := b.row(replayRowSpec{name: "a kept review whose body cannot be read", at: phase.Reviewing, reviewer: true})
	other := b.row(replayRowSpec{name: "a linked pull request beside it", at: phase.Implementing})
	b.boot(nil)
	failing.runs(t)
	other.runs(t)
	review := failing.publishKind("review-truncated", "")
	failing.awaitMark("github", review)
	if got := failing.kept(); !slices.Equal(got, []string{"review"}) {
		t.Fatalf("kept facts of #%d = %v, want the review App's review", failing.number, got)
	}
	b.stop()

	session := "ses_suspended_" + randomSuffix(t)[:6]
	st, err := store.Open(context.Background(), b.cfg.PostgresDSN)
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
	failing.pull.failBodies(http.StatusInternalServerError)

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
	if body, _ := failing.pull.reads(); body == 0 {
		t.Fatalf("the boot made no read of the kept review's body, want the failed read this test is of")
	}
	if failing.recorded() {
		t.Fatalf("#%d is recorded while its kept review's body read fails, want no row", failing.number)
	}
	if got := failing.kept(); !slices.Equal(got, []string{"review"}) {
		t.Fatalf("kept facts of #%d after the boot = %v, want the review still kept", failing.number, got)
	}

	failing.pull.failBodies(0)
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
	t.Logf("the boot rule: boots %s, then %s", b.bootTook.Round(time.Millisecond), b.secondBoot.Round(time.Millisecond))
}
