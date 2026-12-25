package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	strangerRepo  = "stranger/tools"
	strangerNamed = "Stranger/Tools"
)

func preparationRig(t *testing.T, installs *installations, opts ...func(*workflowRuntime)) (*workflowRuntime, *repositoryDispatch, *installations, jetstream.Stream) {
	t.Helper()
	return repositoryRigWith(t, installs, append([]func(*workflowRuntime){preparationGitHub(t)}, opts...)...)
}

func preparationGitHub(t *testing.T) func(*workflowRuntime) {
	t.Helper()
	github := newNamedGitHub(t, map[string]string{
		"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main", strangerRepo: strangerNamed + "@trunk",
	})
	return func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github.url, defaultBranchTTL, time.Now)
	}
}

func handedOver(key, resolved string, seq int64) (dispatch.Issue, intake.DispatchIssue) {
	return dispatch.Issue{Key: key, Status: "todo", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: resolved, LastSeq: seq},
		intake.DispatchIssue{Key: key, Seq: seq, Status: "todo", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: resolved}
}

func TestAnIssueOnARepositoryNoRecordNamesIsRecordedWithGitHubsSpellingAndAdmitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, client, installs, _ := preparationRig(t, &installations{})
	engine, admission := rigHandlers(w)
	issue, fact := handedOver("LEGION-901", strangerRepo, 1)
	client.issue = issue

	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-901 on %s = %v, want it prepared on what GitHub answers", strangerRepo, err)
	}
	if prepared.RepositoryRefusal != "" {
		t.Fatalf("the prepared event refuses %q, want it recorded: both Apps are installed", prepared.RepositoryRefusal)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-901", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	got := recordedIssue(t, w, "LEGION-901")
	if got == nil || got.Repo != strangerNamed || got.GitHubRepo != strangerNamed || got.DefaultBranch != "trunk" {
		t.Fatalf("LEGION-901 = %+v, want it recorded on %s@trunk, GitHub's own spelling", got, strangerNamed)
	}
	if got.Phase != phase.Admitted {
		t.Fatalf("LEGION-901 is in phase %s, want it admitted", got.Phase)
	}
	if notes := repositoryNotes(t, w, "LEGION-901"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-901 = %q, want none: it was admitted", notes)
	}
	for _, role := range []string{"implement " + strangerRepo, "review " + strangerRepo} {
		if reads := installs.reads(role); reads != 1 {
			t.Fatalf("the preparation made %d reads of %q, want one", reads, role)
		}
	}
}

func TestTwoIssuesOnOneRecordedRepositoryMakeOneSetOfReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var named atomic.Int64
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		path := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/"))
		branch := map[string]string{"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main", strangerRepo: strangerNamed + "@trunk"}[path]
		if branch == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		if path == strangerRepo {
			named.Add(1)
		}
		name, head, _ := strings.Cut(branch, "@")
		_, _ = w.Write([]byte(`{"full_name":"` + name + `","default_branch":"` + head + `"}`))
	}})
	installs := &installations{}
	w, client, installs, _ := repositoryRigWith(t, installs, func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github, defaultBranchTTL, time.Now)
	})
	engine, admission := rigHandlers(w)
	for i, key := range []string{"LEGION-911", "LEGION-912"} {
		issue, fact := handedOver(key, strangerRepo, int64(i+1))
		client.issue = issue
		prepared, err := prepareAsDelivered(t, w, fact)
		if err != nil {
			t.Fatalf("prepare %s: %v", key, err)
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-"+key, prepared, engine, admission); err != nil {
			t.Fatal(err)
		}
		if got := recordedIssue(t, w, key); got == nil || got.Repo != strangerNamed {
			t.Fatalf("%s = %+v, want it recorded on %s", key, got, strangerNamed)
		}
	}
	if reads := installs.reads("implement " + strangerRepo); reads != 1 {
		t.Fatalf("the two issues made %d installation reads of %s, want one set of reads", reads, strangerRepo)
	}
	if reads := named.Load(); reads != 1 {
		t.Fatalf("the two issues read the name and default branch of %s %d times, want once", strangerRepo, reads)
	}
}

func TestAnIssueWaitsWhileGitHubHasNotAnsweredForItsRepositoryAndIsAdmittedWhenItDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
	w, client, installs, _ := preparationRig(t, installs, quickInstallReads)
	engine, admission := rigHandlers(w)
	issue, fact := handedOver("LEGION-921", strangerRepo, 1)
	client.issue = issue
	client.mu.Lock()
	client.listed = []dispatch.IssueSummary{
		{Key: "LEGION-921", Status: "todo", Title: "LEGION-921", Rank: "A", HandedOver: true, ResolvedRepo: strangerRepo, LastSeq: 1},
	}
	client.mu.Unlock()

	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-921 = %v, want it prepared to be applied and acknowledged", err)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-921", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-921"); got != nil {
		t.Fatalf("LEGION-921 recorded as %+v while GitHub does not answer for %s", got, strangerRepo)
	}
	if notes := repositoryNotes(t, w, "LEGION-921"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-921 = %q while it waits, want none", notes)
	}
	if waiting := w.unreadReasons(); len(waiting) != 1 || !strings.HasPrefix(waiting[0], strangerRepo+": ") {
		t.Fatalf("the daemon waits on %q, want %s alone", waiting, strangerRepo)
	}

	installs.setFailing(nil, "implement "+strangerRepo)
	testwait.Eventually(t, "LEGION-921 admitted on "+strangerNamed+" with no one moving it", func() bool {
		got := recordedIssue(t, w, "LEGION-921")
		return got != nil && got.Repo == strangerNamed
	})
	if notes := repositoryNotes(t, w, "LEGION-921"); len(notes) != 0 {
		t.Fatalf("notes on LEGION-921 = %q, want none: it was left, then recovered", notes)
	}
	testwait.Eventually(t, "the daemon waiting on no repository", func() bool { return len(w.unreadReasons()) == 0 })
}

func TestAnIssueLeftUnreadIsAdmittedWhenAnotherIssuesPreparationGetsGitHubsAnswer(t *testing.T) {
	t.Parallel()
	failing := &installations{}
	failing.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
	var over atomic.Bool
	w, client, installs, _ := preparationRig(t, failing, func(w *workflowRuntime) {
		w.recheckAfter = func(time.Duration) <-chan time.Time {
			if failing.reads("implement "+strangerRepo) >= 2 {
				over.Store(true)
			}
			return nil
		}
	})
	const left, answered = "LEGION-961", "LEGION-962"
	deliver(t, w, client, issue(left, strangerRepo, "todo", true, "", 1))
	testwait.Eventually(t, "the recovery GitHub fails again is over", over.Load)
	if got := recordedIssue(t, w, left); got != nil {
		t.Fatalf("%s recorded as %+v while GitHub does not answer for %s", left, got, strangerRepo)
	}

	installs.setFailing(nil, "implement "+strangerRepo)
	deliver(t, w, client, issue(answered, strangerRepo, "todo", true, "", 1))
	if got := recordedIssue(t, w, answered); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s = %+v, want it recorded on %s once GitHub answers", answered, got, strangerNamed)
	}
	if !within(10*time.Second, func() bool {
		got := recordedIssue(t, w, left)
		return got != nil && got.Repo == strangerNamed
	}) {
		t.Fatalf("%s = %+v after GitHub answered at %s's preparation, want it recovered and admitted on %s with no event of its own",
			left, recordedIssue(t, w, left), answered, strangerNamed)
	}
	if notes := repositoryNotes(t, w, left); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none: it was left, then recovered", left, notes)
	}
	testwait.Eventually(t, "nothing left unread and nothing left to recover", func() bool {
		return len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	})
}

func TestARecoveryGitHubFailsAgainTellsNoArchitectAndKeepsItsReleaseWaits(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
	refresher := newRefresherFake()
	w, client, installs, _ := preparationRig(t, installs, quickInstallReads, refresher.install)
	const tree, root, parent, child = "LEGION-963", "LEGION-964", "LEGION-965", "LEGION-966"
	liveRoot(t, w, client, tree)
	client.show(issue(parent, strangerRepo, "backlog", false, tree, 1), issue(child, strangerRepo, "todo", false, parent, 1))
	before := len(treeNotices(t, w, tree))
	deliver(t, w, client, issue(root, strangerRepo, "todo", true, "", 1))
	if !w.awaitRecovery(strangerRepo, tree, child, parent) {
		t.Fatalf("the wait for %s on %s was refused while the daemon holds it unread", child, strangerRepo)
	}
	refresher.settle(t)
	listings := client.listingCount()
	refresher.tick(t)
	if client.listingCount() == listings {
		t.Fatalf("the refresher's run of the recovery listed nothing while GitHub fails for %s, want a recovery GitHub fails again", strangerRepo)
	}
	if got := treeNotices(t, w, tree)[before:]; len(got) != 0 {
		t.Fatalf("notices to %s's architect while GitHub does not answer for %s = %q, want none: nothing was recovered", tree, strangerRepo, got)
	}
	if got := recordedIssue(t, w, root); got != nil {
		t.Fatalf("%s recorded as %+v while GitHub does not answer for %s", root, got, strangerRepo)
	}

	installs.setFailing(nil, "implement "+strangerRepo)
	refresher.tick(t)
	if got := recordedIssue(t, w, root); got == nil || len(w.unreadReasons()) != 0 || len(w.recoveringReasons()) != 0 {
		t.Fatalf("%s = %+v with unread %q and to recover %q after the recovery's run once GitHub answers, want it admitted and nothing left",
			root, got, w.unreadReasons(), w.recoveringReasons())
	}
	if got := recordedIssue(t, w, child); got != nil {
		t.Fatalf("%s recorded as %+v under backlog %s", child, got, parent)
	}
	notices := treeNotices(t, w, tree)[before:]
	if len(notices) != 1 || !strings.Contains(notices[0], "child-release-stalled") ||
		!strings.Contains(notices[0], "GitHub answered for "+strangerRepo+" again, or GitHub's answer for another name answers for it, and the daemon recovered its issues") ||
		!strings.Contains(notices[0], child+" (its parent "+parent+" is not recorded: release "+parent+" first, then "+child+")") {
		t.Fatalf("notices to %s's architect once GitHub answered for %s = %q, want one naming %s and %s: the wait was kept for the recovery that answered",
			tree, strangerRepo, notices, child, parent)
	}
	refresher.run(t, 10*w.reads().retry.Max)
	if got := treeNotices(t, w, tree)[before:]; len(got) != 1 {
		t.Fatalf("notices after the recovery = %d, want the one only", len(got))
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once recovered, want none: nothing is left to recover", armed)
	}
}

func TestARepositoryLeftUnreadIsLetGoOnceNoTodoIssueIsLeftOnIt(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
	refresher := newRefresherFake()
	w, client, installs, _ := preparationRig(t, installs, quickInstallReads, refresher.install)
	const key = "LEGION-967"
	deliver(t, w, client, issue(key, strangerRepo, "todo", true, "", 1))
	if waiting := w.unreadReasons(); len(waiting) != 1 || !strings.HasPrefix(waiting[0], strangerRepo+": ") {
		t.Fatalf("the daemon waits on %q, want %s alone", waiting, strangerRepo)
	}
	refresher.settle(t)

	deliver(t, w, client, issue(key, strangerRepo, "backlog", true, "", 2))
	if waited := refresher.tick(t); waited > 10*time.Second {
		t.Fatalf("the refresher's next run came %s after the issue left todo, want it within 10 s", waited)
	}
	if waiting := w.unreadReasons(); len(waiting) != 0 {
		t.Fatalf("the daemon still waits on %q after the refresher's next run with no todo issue left on %s, want the repository let go", waiting, strangerRepo)
	}
	listings, reads := client.listingCount(), installs.reads("implement "+strangerRepo)
	refresher.run(t, 10*w.reads().retry.Max)
	if got := client.listingCount(); got != listings {
		t.Fatalf("Dispatch listed %d times more once %s was let go, want none", got-listings, strangerRepo)
	}
	if got := installs.reads("implement " + strangerRepo); got != reads {
		t.Fatalf("%s read %d times more once it was let go, want none", strangerRepo, got-reads)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once %s was let go, want none: nothing is left unread", armed, strangerRepo)
	}
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s recorded as %+v, want it left in backlog", key, got)
	}

	installs.setFailing(nil, "implement "+strangerRepo)
	deliver(t, w, client, issue(key, strangerRepo, "todo", true, "", 3))
	if got := recordedIssue(t, w, key); got == nil || got.Repo != strangerNamed {
		t.Fatalf("%s = %+v, want it admitted on %s at its move back to todo", key, got, strangerNamed)
	}
}

func TestLettingARepositoryGoTellsTheArchitectOfTheChildrenNothingWillRecord(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement "+strangerRepo)
	refresher := newRefresherFake()
	w, client, installs, _ := preparationRig(t, installs, quickInstallReads, refresher.install)
	const tree, root, parent, stalled, recorded = "LEGION-973", "LEGION-974", "LEGION-975", "LEGION-976", "LEGION-977"
	liveRoot(t, w, client, tree)
	client.show(issue(parent, strangerRepo, "backlog", false, tree, 1), issue(stalled, strangerRepo, "backlog", false, parent, 1))
	deliver(t, w, client, issue(root, strangerRepo, "todo", true, "", 1))
	if waiting := w.unreadReasons(); len(waiting) != 1 || !strings.HasPrefix(waiting[0], strangerRepo+": ") {
		t.Fatalf("the daemon waits on %q, want %s alone", waiting, strangerRepo)
	}
	if !w.awaitRecovery(strangerRepo, tree, stalled, parent) || !w.awaitRecovery(strangerRepo, tree, recorded, tree) {
		t.Fatalf("a wait on %s was refused while the daemon holds it unread", strangerRepo)
	}
	deliver(t, w, client, issue(recorded, "acme/widgets", "todo", false, tree, 1))
	if got := recordedIssue(t, w, recorded); got == nil || got.Tree != tree {
		t.Fatalf("%s = %+v, want it recorded in %s's tree on acme/widgets", recorded, got, tree)
	}
	refresher.settle(t)
	before := len(treeNotices(t, w, tree))

	deliver(t, w, client, issue(root, strangerRepo, "backlog", true, "", 2))
	if waited := refresher.tick(t); waited > 10*time.Second {
		t.Fatalf("the refresher's next run came %s after the root left todo, want it within 10 s", waited)
	}
	if len(treeNotices(t, w, tree)) == before {
		t.Fatalf("%s's architect was told nothing after the refresher's next run once %s's root left todo (unread: %q), want the children nothing will record named",
			tree, strangerRepo, w.unreadReasons())
	}
	notices := treeNotices(t, w, tree)[before:]
	if len(notices) != 1 || !strings.Contains(notices[0], "child-release-stalled") ||
		!strings.Contains(notices[0], "the daemon no longer waits for GitHub to answer for "+strangerRepo+", because no todo issue labelled for Legion or under a parent of its own project names it now") ||
		!strings.Contains(notices[0], stalled+" (backlog in Dispatch now, and its parent "+parent+" is not recorded: release "+parent+" first, then "+stalled+")") || strings.Contains(notices[0], recorded) {
		t.Fatalf("notices to %s's architect once %s was let go = %q, want one naming %s with its Dispatch status, not %s",
			tree, strangerRepo, notices, stalled, recorded)
	}
	w.recoveringMu.Lock()
	left, unread := len(w.releaseWaits[strangerRepo]), len(w.unread)
	w.recoveringMu.Unlock()
	if left != 0 || unread != 0 {
		t.Fatalf("%d release waits are left on %s and %d repositories are left unread, want both gone with the telling", left, strangerRepo, unread)
	}
	refresher.run(t, 10*w.reads().retry.Max)
	if got := treeNotices(t, w, tree)[before:]; len(got) != 1 {
		t.Fatalf("notices after %s was let go = %d, want the one only", strangerRepo, len(got))
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed the waits %v once %s was let go, want none: nothing is left unread", armed, strangerRepo)
	}
}

func TestALetGoNoticeSaysWhyTheRepositoryWasLetGoAndWhatToReleaseFirst(t *testing.T) {
	t.Parallel()
	const tree, parent, child = "LEGION-985", "LEGION-986", "LEGION-987"
	noTodo := "the daemon no longer waits for GitHub to answer for " + strangerRepo + ", because no todo issue labelled for Legion or under a parent of its own project names it now"
	backlog := child + " (backlog in Dispatch now: release it again once it is todo)"
	for _, tc := range []struct {
		name                 string
		shown                []dispatch.Issue
		parent               string
		opening, line, never string
	}{
		{name: "no todo issue is left on it", parent: tree,
			shown:   []dispatch.Issue{issue(child, strangerRepo, "backlog", false, tree, 1)},
			opening: noTodo, line: backlog, never: "is not recorded: release"},
		{name: "a todo child filed under its unrecorded parent's repository", parent: parent,
			shown:   []dispatch.Issue{issue(parent, strangerRepo, "backlog", false, tree, 1), issue(child, "acme/widgets", "todo", false, parent, 1)},
			opening: noTodo, line: child + " (todo in Dispatch now, and its parent " + parent + " is not recorded: release " + parent + " first, then " + child + ")",
			never: "release it again once it is todo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w, client, _, _ := preparationRig(t, &installations{})
			liveRoot(t, w, client, tree)
			client.show(tc.shown...)
			listing, err := client.ListIssues(ctx, "LEGION", nil)
			if err != nil {
				t.Fatal(err)
			}
			before := len(treeNotices(t, w, tree))
			dropped := []letGo{{repo: strangerRepo, waits: map[string]releaseWait{child: {tree: tree, parent: tc.parent}}}}
			if err := w.tellLetGoWaits(ctx, dropped, listing); err != nil {
				t.Fatalf("tell the let-go waits: %v", err)
			}
			notices := treeNotices(t, w, tree)[before:]
			if len(notices) != 1 || !strings.Contains(notices[0], tc.opening) || !strings.Contains(notices[0], tc.line) || strings.Contains(notices[0], tc.never) {
				t.Fatalf("notices to %s's architect = %q, want one opening %q and naming %q, never %q", tree, notices, tc.opening, tc.line, tc.never)
			}
		})
	}
}

func TestARepositoryARoleAppIsNotInstalledOnIsRefusedAndAdmittedAtTheNextPreparation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, client, installs, _ := preparationRig(t, &installations{missing: map[string]bool{"review " + strangerRepo: true}})
	engine, admission := rigHandlers(w)
	issue, fact := handedOver("LEGION-931", strangerRepo, 1)
	client.issue = issue

	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-931 = %v, want it prepared with its refusal", err)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-931", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-931"); got != nil {
		t.Fatalf("LEGION-931 recorded as %+v, want it refused: the review App is not installed on %s", got, strangerRepo)
	}
	notes := repositoryNotes(t, w, "LEGION-931")
	if len(notes) != 1 || !strings.Contains(notes[0], "the review App is not installed on "+strangerRepo) ||
		!strings.Contains(notes[0], "neither as installed nor as present") {
		t.Fatalf("notes on LEGION-931 = %q, want one naming the App and what GitHub answered", notes)
	}

	installs.setMissing(false, "review "+strangerRepo)
	prepared, err = prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-931 once the App is installed = %v, want it prepared", err)
	}
	if prepared.RepositoryRefusal != "" {
		t.Fatalf("the second preparation refuses %q, want the refusal kept nowhere", prepared.RepositoryRefusal)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-931-again", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-931"); got == nil || got.Repo != strangerNamed || got.Phase != phase.Admitted {
		t.Fatalf("LEGION-931 = %+v, want it admitted on %s at the next preparation", got, strangerNamed)
	}
}

func TestRecordingAnIssueOnANewRepositoryHearsItInTheSamePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, client, _, stream := preparationRig(t, &installations{})
	engine, admission := rigHandlers(w)
	heard := "notifications.github." + strings.ReplaceAll(strangerNamed, "/", ".") + ".pr.>"
	if filters := githubFilterSubjects(t, stream); slices.Contains(filters, heard) {
		t.Fatalf("GitHub filters = %v before any record, want %s unheard", filters, heard)
	}
	if cached := repositoryNames(w.cacheRepositories()); slices.Contains(cached, strangerNamed) {
		t.Fatalf("the repository caches follow %v before any record, want %s among none of them", cached, strangerNamed)
	}
	if _, listed := liveEntry(w, strangerNamed); listed {
		t.Fatalf("the state lists %s before any record names it", strangerNamed)
	}
	issue, fact := handedOver("LEGION-941", strangerRepo, 1)
	client.issue = issue

	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-941", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	if got := recordedIssue(t, w, "LEGION-941"); got == nil || got.Repo != strangerNamed {
		t.Fatalf("LEGION-941 = %+v, want it recorded on %s", got, strangerNamed)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, heard) {
		t.Fatalf("GitHub filters = %v, want %s heard from the record that names it", filters, heard)
	}
	if cached := repositoryNames(w.cacheRepositories()); !slices.Contains(cached, strangerNamed) {
		t.Fatalf("the repository caches follow %v, want %s among them: a live record names it", cached, strangerNamed)
	}
	if _, listed := liveEntry(w, strangerNamed); !listed {
		t.Fatalf("the state does not list %s, want it listed: a live record names it", strangerNamed)
	}
}

func TestALaunchAddsItsRepositoryToTheCacheSetAndTheHeardSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _, installs, stream := preparationRig(t, &installations{})
	putOutboxIssue(t, w.pool, w.records.(projectRecords).Store, doneOn("LEGION-942", "LEGION", strangerNamed, "trunk"))
	heard := "notifications.github." + strings.ReplaceAll(strangerNamed, "/", ".") + ".pr.>"
	if slices.Contains(repositoryNames(w.cacheRepositories()), strangerNamed) || slices.Contains(githubFilterSubjects(t, stream), heard) {
		t.Fatalf("%s cached or heard before the launch, want neither: no live record names it and the boot did not read its record", strangerNamed)
	}
	repo, branch, err := launchedRepository(ctx, w, "LEGION-942")
	if err != nil || repo.String() != strangerNamed || branch != "trunk" {
		t.Fatalf("issueLaunchRepository = %s@%s, %v; want the record's %s@trunk", repo, branch, err, strangerNamed)
	}
	if reads := installs.reads("implement " + strangerNamed); reads != 1 {
		t.Fatalf("the launch made %d reads of the implement App's installation on %s, want its preparation's one", reads, strangerNamed)
	}
	if cached := repositoryNames(w.cacheRepositories()); !slices.Contains(cached, strangerNamed) {
		t.Fatalf("the cache set after the launch = %v, want %s in it", cached, strangerNamed)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, heard) {
		t.Fatalf("GitHub filters after the launch = %v, want %s heard", filters, heard)
	}
}

func TestTheStateListsARepositoryOnlyALiveRecordNamesAfterARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _, _, _ := preparationRig(t, &installations{})
	put := func(at phase.Phase, status string) {
		t.Helper()
		putOutboxIssue(t, w.pool, w.records.(projectRecords).Store, record.Issue{Key: "LEGION-968", Tree: "LEGION-968", Project: "LEGION", Title: "a tree on a repository no other record names",
			Phase: at, Generation: 1, Status: status, Rank: "A", Repo: strangerNamed, DefaultBranch: "trunk", GitHubRepo: strangerNamed})
		if _, err := w.heardAtBoot(ctx); err != nil {
			t.Fatal(err)
		}
	}
	put(phase.Implementing, "in_progress")
	if _, listed := liveEntry(w, strangerNamed); !listed {
		t.Fatalf("the state does not list %s after a boot over a live record on it, want it listed", strangerNamed)
	}
	put(phase.Done, "done")
	if _, listed := liveEntry(w, strangerNamed); listed {
		t.Fatalf("the state lists %s after a boot over a done record on it, want it listed no longer", strangerNamed)
	}
}

func TestTheStateListsNoRepositoryOfAnIssueLegionNeverRecords(t *testing.T) {
	t.Parallel()
	w, client, installs, _ := preparationRig(t, &installations{})
	const key, parent = "LEGION-969", "LEGION-970"
	deliver(t, w, client, issue(key, strangerRepo, "todo", false, parent, 1))
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s recorded as %+v, want a child under an unrecorded parent left alone", key, got)
	}
	if reads := installs.reads("implement " + strangerRepo); reads != 1 {
		t.Fatalf("the preparation made %d reads of %s's installation, want one: it reads GitHub as any issue admission would record does", reads, strangerRepo)
	}
	if read, recorded := w.repositories.lookup(strangerRepo); !recorded || read.Name.String() != strangerNamed {
		t.Fatalf("lookup(%s) = %+v, %v; want the read the preparation kept", strangerRepo, read, recorded)
	}
	if _, listed := liveEntry(w, strangerNamed); listed {
		t.Fatalf("the state lists %s, want it unlisted: no record names it", strangerNamed)
	}
}

func TestAPersonsOwnTodoIssueOnARepositoryNoRecordNamesAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	var named atomic.Int64
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		path := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/"))
		if path == strangerRepo {
			named.Add(1)
		}
		branch := map[string]string{"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main", strangerRepo: strangerNamed + "@trunk"}[path]
		if branch == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		name, head, _ := strings.Cut(branch, "@")
		_, _ = w.Write([]byte(`{"full_name":"` + name + `","default_branch":"` + head + `"}`))
	}})
	w, client, installs, _ := repositoryRigWith(t, &installations{}, func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github, defaultBranchTTL, time.Now)
	})
	const key = "LEGION-985"
	deliver(t, w, client, issue(key, strangerRepo, "todo", false, "", 1))
	deliver(t, w, client, issue(key, strangerRepo, "todo", false, "", 2))
	if reads := installs.reads("implement "+strangerRepo) + installs.reads("review "+strangerRepo); reads != 0 {
		t.Fatalf("two events of a person's own todo issue on %s made %d installation reads, want none: nothing records the issue", strangerRepo, reads)
	}
	if reads := named.Load(); reads != 0 {
		t.Fatalf("two events of a person's own todo issue on %s read its name and default branch %d times, want none", strangerRepo, reads)
	}
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s recorded as %+v, want a person's own issue left alone", key, got)
	}
	if entry := w.repositories.entryOf(strangerRepo); entry != (repositoryEntry{}) {
		t.Fatalf("%s's entry = %+v, want none kept: no read was made", strangerRepo, entry)
	}
	if waiting := w.unreadReasons(); len(waiting) != 0 {
		t.Fatalf("the daemon waits on %q, want nothing left unread: no recovery would record the issue", waiting)
	}
}

type bootReconcile struct{}

type bootCountedInstallations struct {
	*installations
	atBoot atomic.Int64
}

func (i *bootCountedInstallations) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	if ctx.Value(bootReconcile{}) != nil {
		i.atBoot.Add(1)
	}
	return i.installations.InstalledOn(ctx, role, repo)
}

func (i *bootCountedInstallations) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return i.InstalledOn(ctx, role, repo)
}

func TestTheBootsListingAsksGitHubNothingForARepositoryNoRecordNamesAndItsRecoveryAdmitsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &bootCountedInstallations{installations: &installations{}}
	w, client, _, _, _ := bootingRepositoryRig(t, installs.installations, preparationGitHub(t), func(w *workflowRuntime) { w.installs = installs })
	w.bootID = "new-repository-listing-boot"
	const handed, persons, loose = "LEGION-981", "LEGION-982", "loose/notes"
	client.show(issue(handed, strangerRepo, "todo", true, "", 1), issue(persons, loose, "todo", false, "", 1))
	if err := w.reconcile(context.WithValue(ctx, bootReconcile{}, true)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	startRefresher(t, w)
	if reads := installs.atBoot.Load(); reads != 0 {
		t.Fatalf("the boot's listing made %d installation reads, want none: it runs inside the boot's bounded reconcile", reads)
	}
	waitUntilBootRepositoryReady(t, w, strangerRepo)
	assertUnprovedBootRepositoryHold(t, w, handed)
	applyGivenUpBootSnapshots(t, w, map[string]int64{handed: 1})
	testwait.Eventually(t, handed+" admitted on "+strangerNamed+" by the recovery after the boot", func() bool {
		got := recordedIssue(t, w, handed)
		return got != nil && got.Repo == strangerNamed
	})
	if notes := repositoryNotes(t, w, handed); len(notes) != 0 {
		t.Fatalf("notes on %s = %q, want none: it was left, then recovered", handed, notes)
	}
	testwait.Eventually(t, "nothing left unread and nothing left to recover", func() bool {
		return len(w.unreadReasons()) == 0 && len(w.recoveringReasons()) == 0
	})
	if reads := installs.reads("implement " + strangerRepo); reads != 1 {
		t.Fatalf("%s's implement App was read %d times, want once, by the recovery", strangerRepo, reads)
	}
	if reads := installs.reads("implement "+loose) + installs.reads("review "+loose); reads != 0 {
		t.Fatalf("%s, which only a person's own todo issue names, was read %d times, want none", loose, reads)
	}
	if got := recordedIssue(t, w, persons); got != nil {
		t.Fatalf("%s recorded as %+v, want a person's own issue left alone", persons, got)
	}
}

func TestThePerIssueReadLooksUpARepositoryOnlyARecordNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var listed []string
	var mu atomic.Pointer[[]string]
	mu.Store(&listed)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if repo, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls"); ok {
			asked := append(slices.Clone(*mu.Load()), repo)
			mu.Store(&asked)
		}
		_, _ = w.Write([]byte(`[]`))
	}})
	w, _, _, _ := preparationRig(t, &installations{})
	w.tokens, w.githubAPI = roleTokens{}, github
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: "LEGION-951", Tree: "LEGION-951", Project: "LEGION", Title: "on a repository no other record names",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: strangerNamed, DefaultBranch: "trunk", GitHubRepo: strangerNamed})

	if _, err := w.readIssuePullRequest(ctx, "LEGION-951", ""); err != nil {
		t.Fatal(err)
	}
	asked := *mu.Load()
	if want := []string{strangerNamed}; !slices.Equal(asked, want) {
		t.Fatalf("the read asked GitHub for %v, want %v: the repository the issue's own record names", asked, want)
	}
}
