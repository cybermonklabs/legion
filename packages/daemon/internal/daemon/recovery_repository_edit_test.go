package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnEditOfAnUnrecordedIssuesRepositoryDuringARecoveryIsApplied(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1800"
	h := newHeldEditRecovery(t, key)
	h.edit(t, key, "orbit/gadgets", 2)
	h.letGo(t)
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once the held recovery ended, want it unrecorded: the recovery's listing showed it on zeta/tools at sequence 1, "+
			"and its pass took its set while GitHub had not answered for zeta/tools, so it deferred the issue (deferUnreadIssues)",
			key, recordedAs(t, h.w, key))
	}
	listed := h.client.listingCount()
	testwait.Eventually(t, "a recovery that listed the edit ended", func() bool { return h.client.listingCount() > listed })
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once a recovery that listed the edit ended, want it unrecorded while GitHub does not answer for orbit/gadgets",
			key, recordedAs(t, h.w, key))
	}
	h.installs.setFailing(nil, "implement orbit/gadgets")
	testwait.Eventually(t, key+" recorded once GitHub answers for orbit/gadgets", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "orbit/gadgets" || got.LastDispatchSeq != 2 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it recorded on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestTwoEditsOfAnUnrecordedIssuesRepositoryDuringARecoveryRecordItAtTheNewer(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1802"
	h := newHeldEditRecovery(t, key)
	h.edit(t, key, "orbit/gadgets", 2)
	h.edit(t, key, "zeta/tools", 3)
	h.letGo(t)
	testwait.Eventually(t, key+" recorded once GitHub answers for zeta/tools", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 3 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it recorded on zeta/tools at sequence 3, the second edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestAnEditOfARecoveredIssuesRepositoryIsFollowedOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools", "implement orbit/gadgets")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	const key = "LEGION-1801"
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	serveAndRecover(t, w, installs)
	if got := recordedIssue(t, w, key); got == nil || got.Repo != "zeta/tools" || got.LastDispatchSeq != 1 {
		t.Fatalf("%s is %s, want it recovered on zeta/tools at sequence 1", key, recordedAs(t, w, key))
	}
	deliver(t, w, client, issue(key, "orbit/gadgets", "todo", true, "", 2))
	if got := recordedIssue(t, w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 2 || repoNoteOf(t, w, key) != nil {
		t.Fatalf("%s is %s, want it on zeta/tools at sequence 2 with no repository note while GitHub does not answer for orbit/gadgets",
			key, recordedAs(t, w, key))
	}
	installs.setFailing(nil, "implement orbit/gadgets")
	testwait.Eventually(t, key+" on orbit/gadgets once GitHub answers for it", func() bool {
		got := recordedIssue(t, w, key)
		return got != nil && got.Repo == "orbit/gadgets"
	})
	if got := recordedIssue(t, w, key); got.LastDispatchSeq != 2 || repoNoteOf(t, w, key) != nil {
		t.Fatalf("%s is %s, want it on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, w, key))
	}
}

func TestAnEditPreparedBeforeARecoveryRecordedTheIssueIsFollowed(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1803"
	h := newHeldEditRecovery(t, key)
	releaseNext := h.client.holdListing()
	t.Cleanup(releaseNext)
	h.installs.setFailing(nil, "implement zeta/tools")
	h.release()
	testwait.Eventually(t, "the next recovery's listing held", func() bool { return h.client.heldListingCount() == 2 })
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once the held recovery ended, want it unrecorded: its listing showed it on zeta/tools while GitHub "+
			"had not answered for zeta/tools as the pass took its set, so the pass deferred it", key, recordedAs(t, h.w, key))
	}
	h.installs.setFailing(nil, "implement orbit/gadgets")
	edit := issue(key, "orbit/gadgets", "todo", true, "", 2)
	prepared := prepareEvent(t, h.w, h.client, edit)
	if prepared.PreparedAgainst != "" || prepared.RepositoryRead != nil {
		t.Fatalf("the edit prepared while %s had no record = %+v, want no stamp of a record and no read for a correction", key, prepared)
	}
	releaseNext()
	testwait.Eventually(t, key+" recorded by the next recovery's listing", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 1 {
		t.Fatalf("%s is %s, want the next recovery's listing, read before the edit, to record it on zeta/tools at sequence 1",
			key, recordedAs(t, h.w, key))
	}
	applyEvent(t, h.w, edit, prepared)
	testwait.Eventually(t, key+" on orbit/gadgets with no further event of it and no boot", func() bool {
		got := recordedIssue(t, h.w, key)
		return got != nil && got.Repo == "orbit/gadgets"
	})
	if got := recordedIssue(t, h.w, key); got.LastDispatchSeq != 2 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestAChildARecoveryFoundNewerThanItsListingIsRecordedByTheNextPass(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := &heldRefresher{gate: make(chan struct{})}
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.hold, heldUntilLetGo(t))
	const root, parent, child = "LEGION-1809", "LEGION-1810", "LEGION-1811"
	liveRoot(t, w, client, root)
	deliver(t, w, client, issue(child, "zeta/tools", "todo", false, parent, 1))
	if got := recordedIssue(t, w, child); got != nil {
		t.Fatalf("%s is %s while its parent is unrecorded and GitHub does not answer for zeta/tools, want it unrecorded", child, recordedAs(t, w, child))
	}
	refresher.park(t, w)
	installs.setFailing(nil, "implement zeta/tools")
	release := client.holdListing()
	t.Cleanup(release)
	refresher.release(t, w)
	testwait.Eventually(t, "the recovery's listing held", func() bool { return client.heldListingCount() == 1 })
	listed := client.listingCount()
	deliver(t, w, client, issue(child, "zeta/tools", "todo", false, parent, 2))
	deliver(t, w, client, issue(parent, "acme/widgets", "todo", false, root, 1))
	if got := recordedIssue(t, w, parent); got == nil || got.Tree != root {
		t.Fatalf("%s is %s, want it recorded in %s's tree by its own event", parent, recordedAs(t, w, parent), root)
	}
	if got := recordedIssue(t, w, child); got != nil {
		t.Fatalf("%s is %s after its event at 2, applied while its parent was unrecorded, want it unrecorded", child, recordedAs(t, w, child))
	}
	releaseNext := client.holdListing()
	t.Cleanup(releaseNext)
	release()
	testwait.Eventually(t, "the held recovery ended", func() bool {
		return len(w.recoveringReasons()) == 0 || client.listingCount() > listed
	})
	if len(w.recoveringReasons()) == 0 && recordedIssue(t, w, child) == nil {
		t.Fatalf("the held recovery let zeta/tools go with %s unrecorded: its listing, at 1, was older than the child's event at 2, and no later pass lists it", child)
	}
	releaseNext()
	testwait.Eventually(t, child+" recorded by a later recovery", func() bool { return recordedIssue(t, w, child) != nil })
	if got := recordedIssue(t, w, child); got.Repo != "zeta/tools" || got.Tree != root || got.LastDispatchSeq != 2 {
		t.Fatalf("%s is %s in tree %s, want it recorded on zeta/tools in %s's tree at sequence 2", child, recordedAs(t, w, child), got.Tree, root)
	}
}

type heldEditRecovery struct {
	w        *workflowRuntime
	client   *repositoryDispatch
	installs *installations
	release  func()
}

func newHeldEditRecovery(t *testing.T, key string) heldEditRecovery {
	t.Helper()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools", "implement orbit/gadgets")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, heldUntilLetGo(t))
	release := client.holdListing()
	t.Cleanup(release)
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s is %s while GitHub does not answer for zeta/tools, want it unrecorded", key, recordedAs(t, w, key))
	}
	testwait.Eventually(t, "the recovery's listing held", func() bool { return client.heldListingCount() == 1 })
	return heldEditRecovery{w: w, client: client, installs: installs, release: release}
}

func heldUntilLetGo(t *testing.T) func(*workflowRuntime) {
	t.Helper()
	calls := productionAppCalls()
	calls.attempt = testwait.Remaining(t)
	return func(w *workflowRuntime) { w.appCalls = &calls }
}

func (h heldEditRecovery) edit(t *testing.T, key, repo string, seq int64) {
	t.Helper()
	deliver(t, h.w, h.client, issue(key, repo, "todo", true, "", seq))
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s after the edit to %s while GitHub does not answer for it, want it unrecorded", key, recordedAs(t, h.w, key), repo)
	}
}

func (h heldEditRecovery) letGo(t *testing.T) {
	t.Helper()
	h.installs.setFailing(nil, "implement zeta/tools")
	listed := h.client.listingCount()
	h.release()
	testwait.Eventually(t, "the held recovery ended", func() bool { return h.client.listingCount() > listed })
}

func recordedAs(t *testing.T, w *workflowRuntime, key string) string {
	t.Helper()
	got := recordedIssue(t, w, key)
	if got == nil {
		return "unrecorded"
	}
	said := "no repository note"
	if note := repoNoteOf(t, w, key); note != nil {
		said = fmt.Sprintf("the repository note at %s %q", note.ResolvedRepo, note.Note)
	}
	return fmt.Sprintf("recorded on %s at sequence %d, with %s", got.Repo, got.LastDispatchSeq, said)
}

func repoNoteOf(t *testing.T, w *workflowRuntime, key string) *record.RepoNote {
	t.Helper()
	var note *record.RepoNote
	if err := store.TransactWith(context.Background(), w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		note, err = w.records.RepoNote(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return note
}
