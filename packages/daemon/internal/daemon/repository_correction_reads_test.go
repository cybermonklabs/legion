package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func onStranger(t *testing.T, w *workflowRuntime, key, branch string) {
	t.Helper()
	got := recordedIssue(t, w, key)
	if got == nil || got.Repo != strangerNamed || got.GitHubRepo != strangerNamed || got.DefaultBranch != branch {
		t.Fatalf("%s = %+v, want it on %s at %s, GitHub's own spelling and default branch", key, got, strangerNamed, branch)
	}
	if got.RepoCorrection == nil || got.RepoCorrection.Before != "acme/widgets" {
		t.Fatalf("the correction of %s = %+v, want acme/widgets left", key, got.RepoCorrection)
	}
	if got.RepoChange != nil {
		t.Fatalf("%s still waits on %+v, want nothing waiting", key, got.RepoChange)
	}
	if got.Generation != correctionGeneration {
		t.Fatalf("%s is at generation %d, want %d: a correction takes no new generation", key, got.Generation, correctionGeneration)
	}
}

func onWidgets(t *testing.T, w *workflowRuntime, key string) record.Issue {
	t.Helper()
	got := recordedIssue(t, w, key)
	if got == nil || got.Repo != "acme/widgets" || got.DefaultBranch != "main" || got.RepoCorrection != nil {
		t.Fatalf("%s = %+v, want it still on acme/widgets at main, uncorrected", key, got)
	}
	return *got
}

func waitingNote(role string) string {
	return "Legion did not move this issue off acme/widgets: the " + role + " App is not installed on " + strangerRepo + ". Install it on " + strangerRepo +
		", or set another repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name). " +
		"Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on " + strangerRepo + "."
}

type changingGitHub struct {
	branch atomic.Pointer[string]
	reads  atomic.Int64
}

const (
	answeredRepo  = "kappa/gizmos"
	answeredNamed = "Kappa/Gizmos"
)

func newChangingGitHub(t *testing.T, branch string) (*changingGitHub, string) {
	t.Helper()
	g := &changingGitHub{}
	g.rename(branch)
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		var name, head string
		switch strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/")) {
		case "acme/widgets":
			name, head = "acme/widgets", "main"
		case "zeta/tools":
			name, head = "zeta/tools", "main"
		case answeredRepo:
			name, head = answeredNamed, "main"
		case strangerRepo:
			g.reads.Add(1)
			name, head = strangerNamed, *g.branch.Load()
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"full_name":"` + name + `","default_branch":"` + head + `"}`))
	}})
	return g, url
}

func (g *changingGitHub) rename(branch string) { g.branch.Store(&branch) }

func changingRig(t *testing.T, installs *installations, opts ...func(*workflowRuntime)) (*workflowRuntime, *repositoryDispatch, *changingGitHub) {
	t.Helper()
	github, url := newChangingGitHub(t, "trunk")
	w, client, _, _ := repositoryRigWith(t, installs, append([]func(*workflowRuntime){func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, url, defaultBranchTTL, time.Now)
	}}, opts...)...)
	return w, client, github
}

func keepAnEntry(t *testing.T, w *workflowRuntime, client *repositoryDispatch) {
	t.Helper()
	deliver(t, w, client, issue("LEGION-1100", strangerRepo, "todo", true, "", 1))
	if got := recordedIssue(t, w, "LEGION-1100"); got == nil || got.Repo != strangerNamed || got.DefaultBranch != "trunk" {
		t.Fatalf("LEGION-1100 = %+v, want it admitted on %s at trunk, which keeps the read", got, strangerNamed)
	}
	if read, held := w.repositories.lookup(strangerRepo); !held || read.DefaultBranch != "trunk" {
		t.Fatalf("lookup(%s) = %+v (%t), want the repository state to keep it at trunk", strangerRepo, read, held)
	}
	if kept, read := w.defaultBranches.Kept(strangerRepo); !read || kept.DefaultBranch != "trunk" {
		t.Fatalf("defaultBranches keeps %+v (%v) for %s, want trunk", kept, read, strangerRepo)
	}
}

func TestRepositoryCorrectionFollowsAnEventOntoARepositoryBothAppsAreInstalledOn(t *testing.T) {
	t.Parallel()
	w, client, installs, stream := preparationRig(t, &installations{})
	const first, second = "LEGION-1001", "LEGION-1002"
	recordCorrectionRoot(t, w.pool, w.records, first, first, 0)
	recordCorrectionRoot(t, w.pool, w.records, second, second, 1)
	heard := "notifications.github." + strings.ReplaceAll(strangerNamed, "/", ".") + ".pr.>"

	deliver(t, w, client, issue(first, strangerRepo, "in_progress", true, "", 2))
	onStranger(t, w, first, "trunk")
	if notes := repositoryNotes(t, w, first); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none: its record followed Dispatch onto a repository both Apps are installed on", first, notes)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, heard) {
		t.Fatalf("GitHub filters = %v, want %s heard from the correction that names it", filters, heard)
	}

	deliver(t, w, client, issue(second, strangerRepo, "in_progress", true, "", 2))
	onStranger(t, w, second, "trunk")
	for _, role := range []string{"implement " + strangerRepo, "review " + strangerRepo} {
		if reads := installs.reads(role); reads != 2 {
			t.Fatalf("the two corrections made %d reads of %q, want one each: a correction writes no kept read", reads, role)
		}
	}
}

func TestRepositoryCorrectionWaitsWhileARoleAppIsNotInstalledAndTheNextEventAppliesIt(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setMissing(true, "review "+strangerRepo)
	w, client, installs, _ := preparationRig(t, installs)
	const key = "LEGION-1011"
	recordCorrectionRoot(t, w.pool, w.records, key, key, 0)

	deliver(t, w, client, issue(key, strangerRepo, "in_progress", true, "", 2))
	deliver(t, w, client, issue(key, strangerRepo, "in_progress", true, "", 3))
	got := onWidgets(t, w, key)
	want := record.RepositoryChange{Pending: strangerRepo, Reason: "the review App is not installed on " + strangerRepo}
	if got.RepoChange == nil || *got.RepoChange != want {
		t.Fatalf("the waiting change of %s = %+v, want %+v", key, got.RepoChange, want)
	}
	if notes := repositoryNotes(t, w, key); len(notes) != 1 || notes[0] != waitingNote("review") {
		t.Fatalf("notes on %s = %q, want it told once, saying %q", key, notes, waitingNote("review"))
	}
	if reads := installs.reads("review " + strangerRepo); reads != 2 {
		t.Fatalf("the two events made %d reads of the review App's installation, want one each: no refusal is kept", reads)
	}

	installs.setMissing(false, "review "+strangerRepo)
	deliver(t, w, client, issue(key, strangerRepo, "in_progress", true, "", 4))
	onStranger(t, w, key, "trunk")
}

func TestRepositoryCorrectionWritesGitHubsAnswerAtTheCorrection(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1041"
	for _, tc := range []struct {
		name    string
		change  func(github *changingGitHub, installs *installations)
		correct func(t *testing.T, w *workflowRuntime, client *repositoryDispatch)
		branch  string
		waits   *record.RepositoryChange
		note    string
		seq     int64
	}{
		{name: "a default branch renamed since the read was kept",
			change:  func(github *changingGitHub, _ *installations) { github.rename("release/v2") },
			correct: deliverCorrection,
			branch:  "release/v2"},
		{name: "an App uninstalled since the read was kept",
			change:  func(_ *changingGitHub, installs *installations) { installs.setMissing(true, "review "+strangerRepo) },
			correct: deliverCorrection,
			waits:   &record.RepositoryChange{Pending: strangerRepo, Reason: "the review App is not installed on " + strangerRepo},
			note:    waitingNote("review")},
		{name: "a read GitHub does not answer",
			change: func(_ *changingGitHub, installs *installations) {
				installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
			},
			correct: deliverCorrection,
			seq:     2},
		{name: "a hand-over the outbox prepares",
			change:  func(github *changingGitHub, _ *installations) { github.rename("release/v2") },
			correct: handOverCorrection,
			branch:  "release/v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &installations{}
			w, client, github := changingRig(t, installs, quickInstallReads)
			recordCorrectionRoot(t, w.pool, w.records, key, key, 0)
			keepAnEntry(t, w, client)
			tc.change(github, installs)

			tc.correct(t, w, client)
			if tc.branch != "" {
				onStranger(t, w, key, tc.branch)
				return
			}
			got := onWidgets(t, w, key)
			if (got.RepoChange == nil) != (tc.waits == nil) || got.RepoChange != nil && *got.RepoChange != *tc.waits {
				t.Fatalf("the waiting change of %s = %+v, want %+v", key, got.RepoChange, tc.waits)
			}
			notes := repositoryNotes(t, w, key)
			if tc.note == "" && len(notes) != 0 || tc.note != "" && (len(notes) != 1 || notes[0] != tc.note) {
				t.Fatalf("notes on %s = %q, want %q", key, notes, tc.note)
			}
			if tc.seq != 0 && got.LastDispatchSeq != tc.seq {
				t.Fatalf("%s is at Dispatch sequence %d, want %d: the event applies though its correction writes nothing",
					key, got.LastDispatchSeq, tc.seq)
			}
		})
	}
}

func deliverCorrection(t *testing.T, w *workflowRuntime, client *repositoryDispatch) {
	t.Helper()
	deliver(t, w, client, issue("LEGION-1041", strangerRepo, "in_progress", true, "", 2))
}

func handOverCorrection(t *testing.T, w *workflowRuntime, _ *repositoryDispatch) {
	t.Helper()
	ctx := context.Background()
	handover, err := w.prepareHandover(ctx, intake.Handover{Issue: "LEGION-1041", ResolvedRepo: strangerRepo})
	if err != nil {
		t.Fatalf("prepare the hand-over: %v", err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := w.records.Issue(ctx, tx, "LEGION-1041")
		if err != nil {
			return err
		}
		return w.engine.ApplyRepositoryChange(ctx, tx, *stored, intake.DispatchIssue{
			Key:                   "LEGION-1041",
			ResolvedRepo:          handover.ResolvedRepo,
			RepositoryRead:        handover.RepositoryRead,
			RepositoryRefusal:     handover.RepositoryRefusal,
			RepositoryRefusalKind: handover.RepositoryRefusalKind,
		})
	}); err != nil {
		t.Fatalf("apply the hand-over's correction: %v", err)
	}
}

func TestACorrectionGitHubDidNotAnswerIsFollowedOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1041"
	for _, tc := range []struct {
		name    string
		correct func(t *testing.T, w *workflowRuntime, client *repositoryDispatch)
		seq     int64
	}{
		{name: "a live event", correct: deliverCorrection, seq: 2},
		{name: "a hand-over the outbox prepares", correct: handOverCorrection, seq: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &installations{}
			implement := "implement " + strangerRepo
			installs.setFailing(errors.New("GitHub answered 502"), implement)
			w, client, _ := changingRig(t, installs, quickInstallReads)
			recordCorrectionRoot(t, w.pool, w.records, key, key, 0)
			client.show(issue(key, strangerRepo, "in_progress", true, "", 2))

			tc.correct(t, w, client)
			read := installs.reads(implement)
			if !testwait.Holds(testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll, func() bool { return installs.reads(implement) >= read+2 }) {
				t.Errorf("%s's implement App was read %d times in all, %d of them after the correction, want the follow to read it again "+
					"on its backoff while GitHub does not answer", strangerRepo, installs.reads(implement), installs.reads(implement)-read)
			}
			got := onWidgets(t, w, key)
			if got.RepoChange != nil {
				t.Fatalf("%s waits on %+v, want nothing waiting: a read GitHub did not answer is no refusal", key, got.RepoChange)
			}
			if notes := repositoryNotes(t, w, key); len(notes) != 0 {
				t.Fatalf("notes on %s = %q, want none: a read GitHub did not answer says nothing", key, notes)
			}
			if got.LastDispatchSeq != tc.seq {
				t.Fatalf("%s is at Dispatch sequence %d, want %d", key, got.LastDispatchSeq, tc.seq)
			}

			installs.setFailing(nil, implement)
			testwait.Eventually(t, key+" corrected onto "+strangerNamed+" with no event of it and no boot", func() bool {
				got := recordedIssue(t, w, key)
				return got != nil && got.Repo == strangerNamed
			})
			onStranger(t, w, key, "trunk")
			if notes := repositoryNotes(t, w, key); len(notes) != 0 {
				t.Fatalf("notes on %s = %q, want none: its record followed Dispatch onto a repository both Apps are installed on", key, notes)
			}
			testwait.Eventually(t, "the follow settled once GitHub answered", func() bool {
				return w.followApplied.Load() >= w.followRequested.Load()
			})
		})
	}
}

func TestAFollowOwedForOneIssueReadsAnotherAskedForWhileItIsOwed(t *testing.T) {
	t.Parallel()
	const first, second = "LEGION-1091", "LEGION-1092"
	installs := &installations{}
	stranger, answered := "implement "+strangerRepo, "implement "+answeredRepo
	installs.setFailing(errors.New("GitHub answered 502"), stranger, answered)
	w, client, _ := changingRig(t, installs, quickInstallReads)
	recordCorrectionRoot(t, w.pool, w.records, first, first, 0)
	recordCorrectionRoot(t, w.pool, w.records, second, second, 1)

	deliver(t, w, client, issue(first, strangerRepo, "in_progress", true, "", 2))
	read := installs.reads(stranger)
	testwait.Eventually(t, "the follow owed for "+first+" reading "+strangerRepo+" again", func() bool { return installs.reads(stranger) >= read+2 })
	deliver(t, w, client, issue(second, answeredRepo, "in_progress", true, "", 2))
	installs.setFailing(nil, answered)
	testwait.Eventually(t, second+" corrected onto "+answeredNamed+" with no event of it", func() bool {
		got := recordedIssue(t, w, second)
		return got != nil && got.Repo == answeredNamed
	})
	if got := recordedIssue(t, w, second); got.DefaultBranch != "main" || got.RepoCorrection == nil || got.RepoCorrection.Before != "acme/widgets" {
		t.Fatalf("%s = %+v, want it on %s at main, having left acme/widgets", second, got, answeredNamed)
	}
	if got := onWidgets(t, w, first); got.RepoChange != nil {
		t.Fatalf("%s waits on %+v, want nothing waiting: GitHub still does not answer for %s", first, got.RepoChange, strangerRepo)
	}
	if applied, asked := w.followApplied.Load(), w.followRequested.Load(); applied >= asked {
		t.Fatalf("the follow is applied (%d of %d) with %s unread, want it owed for that issue", applied, asked, first)
	}

	installs.setFailing(nil, stranger)
	testwait.Eventually(t, "the follow settled once GitHub answered for both repositories", func() bool {
		return w.followApplied.Load() >= w.followRequested.Load()
	})
	onStranger(t, w, first, "trunk")
	for _, key := range []string{first, second} {
		if notes := repositoryNotes(t, w, key); len(notes) != 0 {
			t.Fatalf("notes on %s = %q, want none", key, notes)
		}
	}
}

func TestAnAskOfAnIssueAFollowIsOwedForWaitsTheFollowsClock(t *testing.T) {
	t.Parallel()
	const owed, added = "LEGION-1096", "LEGION-1097"
	installs := &installations{}
	implement := "implement " + strangerRepo
	installs.setFailing(errors.New("GitHub answered 502"), implement)
	w, client, _ := changingRig(t, installs)
	for i, key := range []string{owed, added} {
		recordCorrectionRoot(t, w.pool, w.records, key, key, i)
	}
	client.show(issue(owed, strangerRepo, "in_progress", true, "", 1), issue(added, strangerRepo, "in_progress", true, "", 1))
	owes := func(key string) bool {
		w.followMu.Lock()
		defer w.followMu.Unlock()
		return w.followOwed[key]
	}

	w.requestFollowOf(owed)
	testwait.Eventually(t, "a pass leaving "+owed+" owed, GitHub not having answered", func() bool {
		return installs.reads(implement) >= 1 && owes(owed)
	})
	read, asked := installs.reads(implement), w.followRequested.Load()
	w.requestFollowOf(owed)
	if follows := w.followRequested.Load() - asked; follows != 1 {
		t.Fatalf("the second ask of %s counted %d follows, want one", owed, follows)
	}
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return installs.reads(implement) > read }) {
		t.Fatalf("the second ask of %s started a pass at once (%d reads of %s after it), want none before the follow's clock",
			owed, installs.reads(implement)-read, strangerRepo)
	}

	w.requestFollowOf(added)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "a pass at once for "+added+", which no pass owed", func() bool {
		return installs.reads(implement) > read
	})
}

func TestTheBootsListingLeavesARepositoryCorrectionToTheFollowAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &bootCountedInstallations{installations: &installations{}}
	w, client, github := changingRig(t, installs.installations, func(w *workflowRuntime) { w.installs = installs })
	w.bootID = "correction-boot"
	const key = "LEGION-1031"
	recordCorrectionRoot(t, w.pool, w.records, key, key, 0)
	keepAnEntry(t, w, client)
	github.rename("release/v2")
	client.show(issue(key, strangerRepo, "in_progress", true, "", 1))
	follows := w.followRequested.Load()
	before := installs.reads("implement " + strangerRepo)

	if err := w.reconcile(context.WithValue(ctx, bootReconcile{}, true)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reads := installs.atBoot.Load(); reads != 0 {
		t.Fatalf("the boot's listing made %d installation reads, want none: it runs inside the boot's bounded reconcile", reads)
	}
	if asked := w.followRequested.Load(); asked == follows {
		t.Fatal("the boot's listing asked for no follow, want one for the change it left unread")
	}
	testwait.Eventually(t, key+" corrected onto "+strangerNamed+" by the follow after the boot", func() bool {
		got := recordedIssue(t, w, key)
		return got != nil && got.Repo == strangerNamed
	})
	onStranger(t, w, key, "release/v2")
	if notes := repositoryNotes(t, w, key); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none", key, notes)
	}
	if reads := installs.reads("implement "+strangerRepo) - before; reads != 1 {
		t.Fatalf("%s's implement App was read %d times after the boot began, want once, by the follow", strangerRepo, reads)
	}
}

type slowInstallations struct {
	*installations
	wait time.Duration
	hang atomic.Bool
	cut  atomic.Int64
}

func (i *slowInstallations) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	if !strings.EqualFold(repo.String(), strangerRepo) {
		return i.installations.InstalledOn(ctx, role, repo)
	}
	var answered <-chan time.Time
	if !i.hang.Load() {
		answered = time.After(i.wait)
	}
	select {
	case <-answered:
		return i.installations.InstalledOn(ctx, role, repo)
	case <-ctx.Done():
		i.cut.Add(1)
		return false, ctx.Err()
	}
}

func (i *slowInstallations) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return i.InstalledOn(ctx, role, repo)
}

//nolint:paralleltest // the follow's reads of fifteen issues must fit calls.attempt (two seconds) of real time, which the load of the package's parallel tests on a 4-CPU runner can take from them.
func TestAFollowReadsARepositoryOnceForEveryIssueItMovesOntoIt(t *testing.T) {
	calls := productionAppCalls()
	calls.attempt = 2 * time.Second
	installs := &slowInstallations{installations: &installations{}, wait: 100 * time.Millisecond}
	w, client, github := changingRig(t, installs.installations, func(w *workflowRuntime) { w.installs, w.appCalls = installs, &calls })
	keys := make([]string, 15)
	for i := range keys {
		keys[i] = fmt.Sprintf("LEGION-%d", 1051+i)
		recordCorrectionRoot(t, w.pool, w.records, keys[i], keys[i], i)
		client.show(issue(keys[i], strangerRepo, "in_progress", true, "", 1))
	}

	w.requestFollow()
	follows := w.followRequested.Load()
	applied := testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), testwait.Poll, func() bool { return w.followApplied.Load() >= follows })
	for _, role := range []string{"implement " + strangerRepo, "review " + strangerRepo} {
		if reads := installs.reads(role); reads != 1 {
			t.Errorf("the follow made %d reads of %q for %d issues, want one: every issue of the pass takes the first one's", reads, role, len(keys))
		}
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Errorf("the follow read %s's name and default branch %d times for %d issues, want once", strangerRepo, reads, len(keys))
	}
	if !applied {
		t.Fatalf("the follow never committed: each of its passes ran out of its bound of %s", calls.attempt)
	}
	for _, key := range keys {
		onStranger(t, w, key, "trunk")
		if notes := repositoryNotes(t, w, key); len(notes) != 0 {
			t.Fatalf("notes on %s = %q, want none: its record followed Dispatch onto a repository both Apps are installed on", key, notes)
		}
	}
}

//nolint:paralleltest // the pass after GitHub answers must read and correct three issues within calls.attempt (half a second) of real time, which the load of the package's parallel tests on a 4-CPU runner can take from it.
func TestAFollowWhoseBoundEndsWhileItReadsARepositoryWritesNothingAndIsMadeAgain(t *testing.T) {
	calls := productionAppCalls()
	calls.attempt = 500 * time.Millisecond
	installs := &slowInstallations{installations: &installations{}}
	installs.hang.Store(true)
	w, client, _ := changingRig(t, installs.installations, quickInstallReads, func(w *workflowRuntime) { w.installs, w.appCalls = installs, &calls })
	keys := []string{"LEGION-1071", "LEGION-1072", "LEGION-1073"}
	for i, key := range keys {
		recordCorrectionRoot(t, w.pool, w.records, key, key, i)
		client.show(issue(key, strangerRepo, "in_progress", true, "", 1))
	}

	w.requestFollow()
	follows := w.followRequested.Load()
	testwait.Eventually(t, "two passes of the follow cut short by their bound", func() bool { return installs.cut.Load() >= 2 })
	if applied := w.followApplied.Load(); applied >= follows {
		t.Fatalf("the follow is applied (%d of %d) with every pass cut short, want it owed", applied, follows)
	}
	for _, key := range keys {
		if got := onWidgets(t, w, key); got.RepoChange != nil {
			t.Fatalf("%s waits on %+v, want nothing waiting: a read its bound cut short is no refusal", key, got.RepoChange)
		}
		if notes := repositoryNotes(t, w, key); len(notes) != 0 {
			t.Fatalf("notes on %s = %q, want none: a read its bound cut short says nothing", key, notes)
		}
	}
	if waiting := w.unreadReasons(); len(waiting) != 0 {
		t.Fatalf("the daemon leaves %q unread, want nothing: GitHub did not fail to answer, the pass's bound ended", waiting)
	}

	installs.hang.Store(false)
	testwait.Eventually(t, "the follow applied once GitHub answers", func() bool { return w.followApplied.Load() >= follows })
	for _, key := range keys {
		onStranger(t, w, key, "trunk")
		if notes := repositoryNotes(t, w, key); len(notes) != 0 {
			t.Fatalf("notes on %s = %q, want none", key, notes)
		}
	}
}

//nolint:paralleltest // a pass must read the records, list the issues, prepare three of them and commit their corrections within calls.attempt (half a second) of real time, which the load of the package's parallel tests on a 4-CPU runner can take from it.
func TestAFollowWhoseBoundEndsWritesWhatItPreparedAndLeavesTheRestOwed(t *testing.T) {
	calls := productionAppCalls()
	calls.attempt = 500 * time.Millisecond
	const refusedRepo = "lambda/gadgets"
	installs := &slowInstallations{installations: &installations{}}
	installs.setMissing(true, "review "+refusedRepo)
	installs.hang.Store(true)
	w, client, _ := changingRig(t, installs.installations, quickInstallReads, func(w *workflowRuntime) { w.installs, w.appCalls = installs, &calls })
	const anchored, answered, refused, cut = "LEGION-1081", "LEGION-1082", "LEGION-1083", "LEGION-1084"
	for i, key := range []string{anchored, answered, refused, cut} {
		recordCorrectionRoot(t, w.pool, w.records, key, key, i)
	}
	client.show(issue(anchored, "zeta/tools", "in_progress", true, "", 1), issue(answered, answeredRepo, "in_progress", true, "", 1),
		issue(refused, refusedRepo, "in_progress", true, "", 1), issue(cut, strangerRepo, "in_progress", true, "", 1))

	w.requestFollow()
	follows := w.followRequested.Load()
	testwait.Eventually(t, "the corrections the cut pass prepared written", func() bool {
		got := recordedIssue(t, w, answered)
		return got != nil && got.Repo == answeredNamed
	})
	if got := recordedIssue(t, w, anchored); got == nil || got.Repo != "zeta/tools" || got.DefaultBranch != "main" || got.RepoCorrection == nil {
		t.Fatalf("%s = %+v, want it corrected onto zeta/tools at main with the pass that moved %s", anchored, got, answered)
	}
	if got := recordedIssue(t, w, answered); got.GitHubRepo != answeredNamed || got.DefaultBranch != "main" || got.RepoChange != nil {
		t.Fatalf("%s = %+v, want it on %s at main, GitHub's answer, with nothing waiting", answered, got, answeredNamed)
	}
	want := record.RepositoryChange{Pending: refusedRepo, Reason: "the review App is not installed on " + refusedRepo}
	if got := onWidgets(t, w, refused); got.RepoChange == nil || *got.RepoChange != want {
		t.Fatalf("the waiting change of %s = %+v, want %+v", refused, got.RepoChange, want)
	}
	if notes := repositoryNotes(t, w, refused); len(notes) != 1 {
		t.Fatalf("notes on %s = %q, want it told once that its change waits", refused, notes)
	}
	if got := onWidgets(t, w, cut); got.RepoChange != nil {
		t.Fatalf("%s waits on %+v, want nothing waiting: a read its bound cut short is no refusal", cut, got.RepoChange)
	}
	if notes := repositoryNotes(t, w, cut); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none: a read its bound cut short says nothing", cut, notes)
	}
	if applied := w.followApplied.Load(); applied >= follows {
		t.Fatalf("the follow is applied (%d of %d) with %s unread, want it owed for that issue", applied, follows, cut)
	}
	if waiting := w.unreadReasons(); len(waiting) != 0 {
		t.Fatalf("the daemon leaves %q unread, want nothing: GitHub did not fail to answer, the pass's bound ended", waiting)
	}

	testwait.Eventually(t, "a second pass cut short by its bound", func() bool { return installs.cut.Load() >= 2 })
	installs.hang.Store(false)
	testwait.Eventually(t, "the follow applied once GitHub answers", func() bool { return w.followApplied.Load() >= follows })
	onStranger(t, w, cut, "trunk")
	if notes := repositoryNotes(t, w, cut); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none", cut, notes)
	}
	for _, role := range []string{"implement " + answeredRepo, "review " + refusedRepo} {
		if reads := installs.reads(role); reads != 1 {
			t.Errorf("the follow made %d reads of %q, want one, by the cut pass: every pass after it reads only the issue it left", reads, role)
		}
	}
	if notes := repositoryNotes(t, w, refused); len(notes) != 1 {
		t.Fatalf("notes on %s = %q, want it told once", refused, notes)
	}
}

func TestAFollowMovingTwoIssuesOntoARepositoryMissingAnAppSharesItsRefusal(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setMissing(true, "review "+strangerRepo)
	w, client, github := changingRig(t, installs)
	keys := []string{"LEGION-1091", "LEGION-1092"}
	for i, key := range keys {
		recordCorrectionRoot(t, w.pool, w.records, key, key, i)
		client.show(issue(key, strangerRepo, "in_progress", true, "", 1))
	}

	w.requestFollow()
	followsSettled(t, w)
	want := record.RepositoryChange{Pending: strangerRepo, Reason: "the review App is not installed on " + strangerRepo}
	for _, key := range keys {
		if got := onWidgets(t, w, key); got.RepoChange == nil || *got.RepoChange != want {
			t.Fatalf("the waiting change of %s = %+v, want %+v", key, got.RepoChange, want)
		}
		if notes := repositoryNotes(t, w, key); len(notes) != 1 || notes[0] != waitingNote("review") {
			t.Fatalf("notes on %s = %q, want it told once, saying %q", key, notes, waitingNote("review"))
		}
	}
	for _, role := range []string{"implement " + strangerRepo, "review " + strangerRepo} {
		if reads := installs.reads(role); reads != 1 {
			t.Errorf("the follow made %d reads of %q for %d issues, want one: the second issue takes the first one's refusal",
				reads, role, len(keys))
		}
	}
	if reads := github.reads.Load(); reads != 1 {
		t.Errorf("the follow read %s's name and default branch %d times for %d issues, want once", strangerRepo, reads, len(keys))
	}
}

func TestAFollowThatMovesARecordOffARepositoryReadsTheLiveRecordsAgain(t *testing.T) {
	t.Parallel()
	w, client, _ := changingRig(t, &installations{})
	const key = "LEGION-1095"
	bare := w.records.(projectRecords).Store
	recordCorrectionRoot(t, w.pool, bare, key, key, 0)
	correctRecord(t, w.pool, bare, key, answeredNamed, "main", time.Now().UTC())
	cached := func(repo string) bool { return slices.Contains(repositoryNames(w.cacheRepositories()), repo) }
	w.wakeLive()
	testwait.Eventually(t, answeredNamed+" in the cache set before the follow", func() bool { return cached(answeredNamed) })
	client.show(issue(key, strangerRepo, "in_progress", true, "", 1))

	w.requestFollow()
	followsSettled(t, w)
	if got := recordedIssue(t, w, key); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s = %+v, want it moved onto %s by the follow", key, got, strangerNamed)
	}
	left := ghrepo.MustParse(answeredNamed)
	testwait.Eventually(t, answeredNamed+" out of the cache set and the live set, and "+strangerNamed+" cached", func() bool {
		return !cached(answeredNamed) && !w.repositories.isLive(left) && cached(strangerNamed)
	})
}

const sequenceKey = "LEGION-1121"

func followAtTheRecordsSequence(t *testing.T) (*workflowRuntime, record.Issue) {
	t.Helper()
	w, client, _ := changingRig(t, &installations{})
	recordCorrectionRoot(t, w.pool, w.records, sequenceKey, sequenceKey, 0)
	deliver(t, w, client, issue(sequenceKey, "acme/widgets", "in_progress", true, "", 2))
	if got := onWidgets(t, w, sequenceKey); got.LastDispatchSeq != 2 {
		t.Fatalf("after its event %s is at Dispatch sequence %d, want the event's 2", sequenceKey, got.LastDispatchSeq)
	}
	client.show(issue(sequenceKey, strangerRepo, "in_progress", true, "", 2))
	w.requestFollow()
	followsSettled(t, w)
	return w, *recordedIssue(t, w, sequenceKey)
}

func TestAFollowAtTheRecordsOwnSequenceCorrectsTheRecord(t *testing.T) {
	t.Parallel()
	w, got := followAtTheRecordsSequence(t)
	onStranger(t, w, sequenceKey, "trunk")
	if got.LastDispatchSeq != 2 {
		t.Fatalf("after the follow %s is at Dispatch sequence %d, want the event's 2: a correction moves no sequence", sequenceKey, got.LastDispatchSeq)
	}
	if notes := repositoryNotes(t, w, sequenceKey); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none: its record followed Dispatch onto a repository both Apps are installed on", sequenceKey, notes)
	}
}

func TestAnEventDeliveredAgainAtTheRecordsSequenceLeavesTheFollowsCorrection(t *testing.T) {
	t.Parallel()
	w, followed := followAtTheRecordsSequence(t)
	onStranger(t, w, sequenceKey, "trunk")
	event := intake.DispatchIssue{Key: sequenceKey, Seq: 2, Type: "issue.updated", Status: "in_progress", Title: sequenceKey,
		Rank: "A" + sequenceKey, HandedOver: true, ResolvedRepo: "acme/widgets"}
	prepared, err := prepareAsDelivered(t, w, event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", sequenceKey+"-delivered-again", prepared, w.handlers...); err != nil {
		t.Fatal(err)
	}

	onStranger(t, w, sequenceKey, "trunk")
	got := recordedIssue(t, w, sequenceKey)
	if c := got.RepoCorrection; !c.At.Equal(followed.RepoCorrection.At) {
		t.Fatalf("the correction of %s = %+v, want the follow's %+v: no later correction", sequenceKey, c, followed.RepoCorrection)
	}
	if got.LastDispatchSeq != 2 {
		t.Fatalf("%s is at Dispatch sequence %d, want 2", sequenceKey, got.LastDispatchSeq)
	}
	if notes := repositoryNotes(t, w, sequenceKey); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none", sequenceKey, notes)
	}
}
