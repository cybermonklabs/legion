package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStallNoticeSynchronizeBurstReadsTheNewestHead(t *testing.T) {
	t.Parallel()
	const newer = "new-code"
	rig := newReadRig(t, captureOnMain(phase.Testing, "testing"), func(int32) pullAnswer {
		return pullAnswer{body: strings.Replace(cleanPull.body, `"sha":"code"`, `"sha":"`+newer+`"`, 1)}
	})
	older := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1",
		Base: "main", Before: "initial-code", HeadSHA: "code", UpdatedAt: captureHeadUpdated.Add(time.Minute)}
	latest := older
	latest.Before, latest.HeadSHA, latest.UpdatedAt = older.HeadSHA, newer, older.UpdatedAt.Add(time.Minute)

	// Do not let the reader take the kick before all four deliveries arrive. Give even identical
	// copies distinct delivery IDs so intake deduplication cannot hide the lifecycle check.
	applyFact(t, rig.pool, "github", "sync-newer", latest, rig.w.handlers...)
	applyFact(t, rig.pool, "github", "sync-older", older, rig.w.handlers...)
	applyFact(t, rig.pool, "github", "sync-newer-copy", latest, rig.w.handlers...)
	applyFact(t, rig.pool, "github", "sync-older-copy", older, rig.w.handlers...)
	if standing, pr := capturePhase(t, rig.pool); standing != phase.Testing || pr.HeadSHA != newer || !pr.HeadUpdatedAt.Equal(latest.UpdatedAt) {
		t.Fatalf("after the burst the issue is %s and the pull request is %+v; want testing at %s (%s)", standing, pr, newer, latest.UpdatedAt)
	}
	if running, waiting := ladders(rig.w); running != 0 || waiting != 1 || rig.reads.Load() != 0 {
		t.Fatalf("before opening the read gate: running %d, waiting %d, reads %d; want 0, 1, 0", running, waiting, rig.reads.Load())
	}
	read := pullReadOf("acme/widgets", 86)
	if follow, ok := rig.w.mergeStateQueued[read]; !ok || follow != nil {
		t.Fatalf("queued %s/%d as a follow of %+v (present %t); want a fresh ladder", read.repo, read.number, follow, ok)
	}
	rig.reading(t)
	testwait.Eventually(t, "the one ladder to apply GitHub's clean answer to the new head", func() bool {
		_, pr := capturePhase(t, rig.pool)
		running, waiting := ladders(rig.w)
		return pr.HeadSHA == newer && pr.Mergeability == record.MergeabilityMergeable &&
			pr.MergeState == record.MergeStateClean && running == 0 && waiting == 0
	})
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("GitHub read %d times, want exactly one read for the coalesced ladder", got)
	}
	if due, _, found := secondReadRow(t, rig.pool); found {
		t.Fatalf("the obsolete head left a conflict confirmation due at %s", due)
	}
}

func TestStallNoticeBasePushDebtIgnoresEqualButNotOlderCommits(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureOnMain(phase.Testing, "testing"), func(int32) pullAnswer { return conflictingPull })
	pull := pullReadOf("acme/widgets", 86)
	assertDebt := func(want uint64, base string) {
		t.Helper()
		w := rig.w
		read := w.baseReads[w.baseReadOf[pull]]
		if read == nil {
			t.Fatalf("no pending base read for %v after %s", pull, base)
		}
		owed, ok := read.owed[pull]
		if !ok || !owed.climb || owed.once || uint64(owed.asked) != want || rig.reads.Load() != 0 {
			t.Fatalf("pending base read for %v at %s = %+v (present %t); want unserved ladder request %d", pull, base, owed, ok, want)
		}
		if _, pr := capturePhase(t, rig.pool); pr.BaseMoved != base || pr.HeadSHA != "code" {
			t.Fatalf("record after the base delivery: base marker %s, head %s; want %s and code", pr.BaseMoved, pr.HeadSHA, base)
		}
	}
	for _, event := range []struct {
		id, commit string
		asks       uint64
	}{
		{"newer-base", "base-C2", 1},
		{"new-delivery-of-equal-base", "base-C2", 1},
		{"older-base-late", "base-C1", 2},
	} {
		applyFact(t, rig.pool, "github", event.id, intake.BasePush{Repo: "acme/widgets", Branch: "main", After: event.commit}, rig.w.handlers...)
		assertDebt(event.asks, event.commit)
	}
	rig.reading(t)
	testwait.Eventually(t, "the coalesced base ladder to record its first conflict answer and end", func() bool {
		_, pr := capturePhase(t, rig.pool)
		running, waiting := ladders(rig.w)
		return pr.BaseMoved == "" && pr.ConflictRead != nil && pr.ConflictRead.Head == "code" && running == 0 && waiting == 0
	})
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("the newest debt ran %d GitHub reads; want one", got)
	}
}
