package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// readsRoleFile is a launch's read of role's file of acme/widgets at branch through files, held to
// the text want.
func readsRoleFile(t *testing.T, files *repositoryRoles, branch string, role claim.Role, want string) {
	t.Helper()
	if got, err := files.read(context.Background(), ghrepo.MustParse("acme/widgets"), branch, role); err != nil || got.Text != want {
		t.Fatalf("a launch's read of the %s's file = %q, %v; want %q", role, got.Text, err, want)
	}
}

// assertReads holds what GitHub was asked by step to heads reads of a branch's head and one read of
// a role file at each of refs, in order.
func (g *roleFileGitHub) assertReads(t *testing.T, step string, heads int, refs ...string) {
	t.Helper()
	var asked []string
	for _, read := range g.contentsReads() {
		asked = append(asked, read.ref)
	}
	if got := len(g.branchReads()); got != heads || !slices.Equal(asked, refs) {
		t.Fatalf("%s, GitHub was asked %d heads and the file at %q; want %d heads and the file at %q", step, got, asked, heads, refs)
	}
}

// whileReadingHead has fn run during the next head read GitHub answers (duringHeadRead).
func (g *roleFileGitHub) whileReadingHead(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.duringHeadRead = fn
}

// serveLater has GitHub answer the next times contents reads at commit 404, as it may for a commit
// it has not stored yet (unserved).
func (g *roleFileGitHub) serveLater(commit string, times int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unserved == nil {
		g.unserved = map[string]int{}
	}
	g.unserved[commit] = times
}

// A launch reads its repository's role file of GitHub only once a push has moved the default
// branch on from the commit the daemon last learned it stands at. Until a push to the branch has
// come since a launch first read it, nothing says the daemon hears the branch's pushes, so each
// launch reads the branch's head, and the file at it only where the daemon holds no copy of that
// role's file read there. After one, a launch reads the head once, and the launches after it read
// nothing while no push comes, but another role's launch, which reads only its own file at that
// commit. A push that moves the branch on from that commit names the commit the branch stands at,
// in any spelling of the repository's name, so the next launch reads only the file at it and never
// the branch's head, and the same push delivered again changes nothing.
func TestARoleFileIsReadOfGitHubOnlyAfterAPushMovesItsBranch(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/"
	const before, after, tester = "Rules before the merge.\n", "Rules after the merge.\n", "# Tester\n"
	github := newRoleFileGitHub(t, map[string]string{
		path + "implementer.md@" + mainHead: before, path + "implementer.md@" + movedHead: after, path + "tester.md": tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)

	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	github.assertReads(t, "before any push to main", 2, mainHead)

	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	github.assertReads(t, "at the first launch after a push to main", 3, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleTester, tester)
	github.assertReads(t, "while no push moves main", 3, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("Acme/Widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	github.assertReads(t, "after a push moved main on", 3, mainHead, mainHead, movedHead)

	implementer := func(commit string) roleFileLine { return roleFileLine{role: claim.RoleImplementer, commit: commit} }
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), implementer(mainHead), implementer(mainHead), implementer(mainHead), implementer(mainHead),
		implementer(mainHead), roleFileLine{role: claim.RoleTester, commit: mainHead}, implementer(movedHead), implementer(movedHead))
}

// A push names the commit the default branch stands at only where it moved the branch on from the
// commit the daemon holds for it. One that did not, such as a push delivered after a later one, as
// Dispatch's redelivery of a failed delivery can be, or the first after a push that never came,
// leaves the daemon holding no commit of the branch, so the next launch reads the branch's head, and
// the file at it where the daemon holds no copy read there; so does a push that deleted the branch,
// after which a read of the head naming a commit is asked again. An hour after the daemon last
// learned the branch's commit, a launch reads the head again, so a push that never comes leaves a
// launch on an older file for at most that hour.
func TestALaunchReadsTheBranchsHeadAfterAPushThatDoesNotFollowItsCommitOrAnHour(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/merger.md"
	const atMain, atThird = "Merge at main's head.\n", "Merge at the third head.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: atMain, path + "@" + thirdHead: atThird})
	files, _, _ := recordingRoleFiles(github)
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	files.now = func() time.Time { return now }
	readsRoleFile(t, files, "main", claim.RoleMerger, atMain)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleMerger, atMain)
	github.assertReads(t, "once a push to main came", 2, mainHead)

	github.moveBranch("main", thirdHead)
	files.pushed("acme/widgets", "main", movedHead, thirdHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "after main's pushes came out of order", 3, mainHead, thirdHead)

	now = now.Add(time.Hour - time.Second)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "just under an hour after the daemon learned main's commit", 3, mainHead, thirdHead)
	now = now.Add(time.Second)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "an hour after the daemon learned main's commit", 4, mainHead, thirdHead)

	files.pushed("acme/widgets", "main", thirdHead, record.NoCommit)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "after a push deleted main", 6, mainHead, thirdHead)
}

// A push that comes while a launch reads the branch's head can move the branch past the commit
// GitHub answers that read with, which then names a commit other than the newest push the daemon
// heard: the daemon learns nothing from that answer, and the launch asks GitHub for the head again a
// few seconds later and takes the file at the commit GitHub names then, which the daemon learns,
// since it is the pushed one.
func TestAHeadReadAPushOvertakesIsAskedAgain(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	const before, after = "Review before the merge.\n", "Review after the merge.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: before, path + "@" + movedHead: after})
	files, _, waits := recordingRoleFiles(github)

	readsRoleFile(t, files, "main", claim.RoleReviewer, before)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	github.whileReadingHead(func() {
		github.heads["main"] = movedHead
		files.pushed("acme/widgets", "main", mainHead, movedHead)
	})
	readsRoleFile(t, files, "main", claim.RoleReviewer, after)
	readsRoleFile(t, files, "main", claim.RoleReviewer, after)
	github.assertReads(t, "after a push came during a read of main's head", 3, mainHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launches waited %v, want the one wait before the launch read main's head again", *waits)
	}
}

// The controller's role file and its repository's skills are held as a worker's file is: read once
// at a commit, and the launches after that read, the first after a push to the default branch among
// them, read neither again while no push moves the branch, and are given the skills that read held.
func TestTheControllerReadsNothingOfGitHubBetweenPushes(t *testing.T) {
	t.Parallel()
	const file, skill = "# Controller\n", "---\nname: filing\n---\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": file})
	github.hold(map[string]string{
		trunkHead:    `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp"}]}`,
		"omp":        `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills"}]}`,
		"omp-skills": `{"tree":[{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill"}]}`,
	}, map[string]string{"filing-skill": skill})
	want := []api.RepositorySkillFile{{Path: ".omp/skills/filing/SKILL.md", Content: []byte(skill)}}
	var logs bytes.Buffer
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", nil }, &logs)
	start := func(step string) {
		t.Helper()
		if read, err := files.controllerRepository(context.Background()); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
			t.Fatalf("%s, controllerRepository = %q, %+v, %v; want the file and %+v", step, read.Role, read.Skills, err, want)
		}
	}

	start("before any push to trunk")
	trees, blobs := github.treesAndBlobsRead()
	files.pushed("acme/widgets", "trunk", earlierHead, trunkHead)
	start("at the first launch after a push to trunk")
	start("while no push moves trunk")
	start("while no push moves trunk")
	github.assertReads(t, "while no push moves trunk", 2, trunkHead)
	if againTrees, againBlobs := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(againBlobs) != len(blobs) {
		t.Fatalf("while no push moves trunk, the controller's launches read the trees %q and the blobs %q, want none",
			againTrees[len(trees):], againBlobs[len(blobs):])
	}
}

// The daemon's own workflow tells its role files each push it applies to a base, once the push's
// fact commits: a push to a repository's default branch that follows the commit a launch's read of
// the branch's head learned names the commit the next launch reads the role file at, where GitHub's
// head would answer the commit before it. The role files' reads of branches' heads keep their
// answers in the workflow's own ETags, so a head that has not moved costs GitHub's 304.
func TestTheDaemonsWorkflowTellsItsRoleFilesThePushesItApplies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	w := bootedTickWorkflow(t, pool)
	widgets := ghrepo.MustParse("acme/widgets")
	launch := func() {
		t.Helper()
		if _, err := w.roleFiles.read(ctx, widgets, "main", claim.RoleImplementer); err != nil {
			t.Fatalf("a launch's read of the implementer's file: %v", err)
		}
	}

	launch()
	applyFact(t, pool, "github", "push-onto-main-1", intake.BasePush{Repo: "acme/widgets", Branch: "main", Before: earlierHead,
		After: repositoriesGitHubHead}, w.handlers...)
	launch()
	applyFact(t, pool, "github", "push-onto-main-2", intake.BasePush{Repo: "acme/widgets", Branch: "main", Before: repositoriesGitHubHead,
		After: movedHead}, w.handlers...)
	launch()

	if w.roleFiles.etags == nil || w.roleFiles.etags != w.etags {
		t.Fatalf("the workflow's role files keep their head reads' answers in %p, want the workflow's own ETags %p", w.roleFiles.etags, w.etags)
	}
	if read := w.roleFiles.keptFile(roleFileKey(widgets, claim.RoleImplementer)); read.commit != movedHead {
		t.Fatalf("the launch after the second push read the role file at %s, want %s, the commit the push left main at", read.commit, movedHead)
	}
}

// pushedRolePath is acme/widgets' implementer file, which holds textBeforePush at mainHead and
// textAfterPush at movedHead where a test's GitHub holds both, and reviewerRolePath its reviewer's.
const (
	pushedRolePath   = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	reviewerRolePath = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	textBeforePush   = "Rules before the push.\n"
	textAfterPush    = "Rules after the push.\n"
)

// recordingRoleFiles is a reader of role files over github whose logs it returns, and each wait
// of which before it asks GitHub again is recorded in waits and ends at once.
func recordingRoleFiles(github *roleFileGitHub) (files *repositoryRoles, logs *bytes.Buffer, waits *[]time.Duration) {
	logs, waits = &bytes.Buffer{}, &[]time.Duration{}
	files = newTestRoleFiles(github, nil, logs)
	files.wait = func(d time.Duration) <-chan time.Time {
		*waits = append(*waits, d)
		ended := make(chan time.Time, 1)
		ended <- time.Time{}
		return ended
	}
	return files, logs, waits
}

// pushedPastMain is a reader of acme/widgets' role files, over a GitHub holding held, whose
// launches of the implementer learned that main stands at mainHead and hold the copy read there,
// after which a push moved main on to movedHead, where GitHub's head of main stands too, so the
// next launch reads only the file at movedHead. GitHub has been asked main's head twice and the
// implementer's file at mainHead once. Its waits are recordingRoleFiles'.
func pushedPastMain(t *testing.T, held map[string]string) (github *roleFileGitHub, files *repositoryRoles, logs *bytes.Buffer, waits *[]time.Duration) {
	t.Helper()
	github = newRoleFileGitHub(t, held)
	files, logs, waits = recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	return github, files, logs, waits
}

// atBothHeads is a GitHub's implementer file at mainHead and at movedHead.
func atBothHeads() map[string]string {
	return map[string]string{pushedRolePath + "@" + mainHead: textBeforePush, pushedRolePath + "@" + movedHead: textAfterPush}
}

// assertNoWaitNorWarning fails where the reads by step waited before asking GitHub again or logged
// a WARN.
func assertNoWaitNorWarning(t *testing.T, step string, logs *bytes.Buffer, waits *[]time.Duration) {
	t.Helper()
	if len(*waits) != 0 {
		t.Errorf("%s, the reads waited %v before asking GitHub again, want no wait", step, *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Errorf("%s, the reads warned %q, want nothing", step, warned)
	}
}

// A 404 for the file at the commit a push named, which says GitHub knows no such commit, with no
// read of the branch's head before it, is no answer: GitHub can be sent a push before it serves the
// commit. The launch waits a few seconds, asks once more and takes the file GitHub answers then.
func TestALaunchAsksAgainForAFileGitHubAnswered404ForAtAPushedCommit(t *testing.T) {
	t.Parallel()
	github, files, _, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 1)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)

	github.assertReads(t, "after a 404 at the pushed commit", 2, mainHead, movedHead, movedHead)
	if len(*waits) != 1 || (*waits)[0] < time.Second || (*waits)[0] > 10*time.Second {
		t.Fatalf("the launch waited %v before it asked again, want one wait of a few seconds", *waits)
	}
}

// A second answer that GitHub knows no such commit leaves the file's absence at the pushed commit
// unknown, never read as no file: the launch is given the last good copy, and the daemon logs the
// WARN of a failed read, naming that copy's commit and the pushed one. The daemon no longer takes
// the pushed commit as the branch's, so the next launch reads the branch's head and the file at it.
func TestASecond404AtAPushedCommitKeepsTheLastCopyAndTheNextLaunchReadsTheHead(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after two 404s at the pushed commit", 2, mainHead, movedHead, movedHead)
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{role: claim.RoleImplementer, commit: mainHead, also: []string{movedHead}})

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the launch after it", 3, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launches waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
}

// A role with no copy whose file GitHub twice answers it knows no such commit for, at the commit a
// push named, reads the branch's head and the file at it in the same launch, which goes ahead, and
// the daemon no longer takes the pushed commit as the branch's: the next launch of another role
// reads the head and the file too.
func TestARoleWithNoCopyReadsTheHeadWhereGitHubTwiceKnowsNoPushedCommit(t *testing.T) {
	t.Parallel()
	const reviewer = "# Reviewer\n"
	held := atBothHeads()
	held[reviewerRolePath] = reviewer
	github, files, logs, waits := pushedPastMain(t, held)
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleReviewer, reviewer)
	github.assertReads(t, "after two 404s at the pushed commit for a role with no copy", 3, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launch waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Fatalf("the launch warned %q, want nothing: it fell back to no copy", warned)
	}

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the implementer's launch after it", 4, mainHead, movedHead, movedHead, movedHead, movedHead)
	if whole, want := github.headsAnsweredWhole(), []string{mainHead, movedHead}; !slices.Equal(whole, want) {
		t.Fatalf("GitHub answered main's head whole at %q, want %q: the reviewer's read of the head after the 404s asks on condition too", whole, want)
	}
}

// A launch that asks once more where GitHub knows no such commit never takes the answer of a read
// that asks once. A role with no copy whose file GitHub twice answers it knows no such commit for,
// at the commit a push named, reads the branch's head and asks for the file at it once; a launch of
// that role that comes while that read is in flight holds no commit of the branch any more, reads
// the head, and asks for the file itself rather than wait for that read, so GitHub's third answer
// that it knows no such commit, whichever launch it goes to, is followed by a wait and one more
// read for the second launch, which gets the file.
func TestALaunchThatAsksAgainNeverTakesTheAnswerOfAReadThatAsksOnce(t *testing.T) {
	t.Parallel()
	const reviewer = "# Reviewer\n"
	held := atBothHeads()
	held[reviewerRolePath] = reviewer
	github, files, _, _ := pushedPastMain(t, held)
	// The two launches below wait on goroutines of their own, so their waits end at once and are
	// recorded nowhere.
	files.wait = func(time.Duration) <-chan time.Time {
		ended := make(chan time.Time, 1)
		ended <- time.Time{}
		return ended
	}
	github.serveLater(movedHead, 3)
	answer := make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(release)
	// The first launch reads main's head only after GitHub twice knew no pushed commit, and GitHub
	// holds its answer to every read of the reviewer's file from that read of the head on.
	github.whileReadingHead(func() { github.heldPath, github.heldUntil = reviewerRolePath, answer })
	launch := func() <-chan string {
		text := make(chan string, 1)
		go func() {
			role, err := files.read(context.Background(), ghrepo.MustParse("acme/widgets"), "main", claim.RoleReviewer)
			if err != nil {
				text <- "the read failed: " + err.Error()
				return
			}
			text <- role.Text
		}()
		return text
	}

	before := len(github.contentsReads())
	first := launch()
	testwait.Eventually(t, "the first launch to ask once for reviewer.md at the commit main's head names",
		func() bool { return len(github.contentsReads()) == before+3 })
	second := launch()
	testwait.Eventually(t, "the second launch to ask GitHub for reviewer.md itself while the first launch's read is in flight",
		func() bool { return len(github.contentsReads()) == before+4 })
	release()
	if text := testwait.Receive(t, "the second launch", second); text != reviewer {
		t.Fatalf("the launch beside a read that asks once gave %q, want %q", text, reviewer)
	}
	if text := testwait.Receive(t, "the first launch", first); text != reviewer && !strings.Contains(text, "knows no such commit") {
		t.Fatalf("the launch that asked once gave %q, want the file or the failed read of a commit GitHub knows not", text)
	}
}

// A plain 404 for a role's file at the commit the daemon holds is no file, whichever role's read of
// the branch's head taught the daemon that commit: a role with no file and no copy, launched once
// another role learned the commit, reads the file once, waits for nothing, logs no WARN, and goes
// ahead with no file.
func TestARoleWithNoFileGetsNoFileAtTheCommitAnotherRoleLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{pushedRolePath: textBeforePush})
	files, logs, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)

	readsRoleFile(t, files, "main", claim.RoleReviewer, "")

	github.assertReads(t, "after the reviewer's launch", 2, mainHead, mainHead)
	assertNoWaitNorWarning(t, "at the reviewer's launch", logs, waits)
}

// A push that deletes a role file leaves no file at the commit it names: the next launch reads the
// file there once and goes ahead with no file, never with the text the deleted file held.
func TestAPushThatDeletesARoleFileGivesTheNextLaunchNoFile(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, map[string]string{pushedRolePath + "@" + mainHead: textBeforePush})

	readsRoleFile(t, files, "main", claim.RoleImplementer, "")

	github.assertReads(t, "after the push that deleted the file", 2, mainHead, movedHead)
	assertNoWaitNorWarning(t, "at the launch after the deletion", logs, waits)
}

// Two roles with no file, launched in turn after a push that follows the commit the daemon holds,
// each read the file at the pushed commit once, and their second launches read nothing.
func TestTwoRolesWithNoFileReadNothingAtTheirSecondLaunchesAfterAPush(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{})
	files, logs, waits := recordingRoleFiles(github)
	launchBoth := func() {
		t.Helper()
		readsRoleFile(t, files, "main", claim.RoleTester, "")
		readsRoleFile(t, files, "main", claim.RoleReviewer, "")
	}

	launchBoth()
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	launchBoth()
	github.assertReads(t, "once a push to main came", 3, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's first launch after the push", 3, mainHead, mainHead, movedHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's second launch after the push", 3, mainHead, mainHead, movedHead, movedHead)
	assertNoWaitNorWarning(t, "at the launches after the push", logs, waits)
}

// A read of the branch's head teaches the daemon the commit only where it names the commit of the
// newest push the daemon heard, since GitHub can answer a read just after a push from before it.
// After GitHub twice answers it knows no commit a push named, the next launch's read of the head can
// still name the commit before the push, as can the read it makes again a few seconds later: that
// launch takes the file there, and the daemon learns nothing, so the launch after GitHub serves the
// pushed commit reads the file the push left, here none, and never the deleted file's text.
func TestAHeadReadThatLagsAPushGitHubTwiceKnewNoCommitOfIsNotLearned(t *testing.T) {
	t.Parallel()
	github, files, _, _ := pushedPastMain(t, map[string]string{pushedRolePath + "@" + mainHead: textBeforePush})
	github.serveLater(movedHead, 2)
	github.moveBranch("main", mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
}

// The first push the daemon hears to a branch after a launch read it names the commit a read of the
// head teaches it: a read that names the commit before that push, as GitHub can answer just after
// it, and still names it when the launch asks again a few seconds later, gives that launch the file
// there and teaches the daemon nothing, so the launch after GitHub serves the pushed commit reads
// the file at it.
func TestAHeadReadThatLagsTheFirstPushHeardIsNotLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, _ := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", mainHead, movedHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
}

// After a read of the branch's head, a 404 saying GitHub knows no such commit is no answer for the
// file, as at a commit a push named: GitHub can name a branch's new head before it serves the files
// at it. The launch asks once more a few seconds later, and a second such answer fails the read:
// the launch is given the last good copy with the WARN of a failed read, the daemon keeps no file at
// that commit and learns nothing from the read, and the next launch reads the head and the file
// again.
func TestNoSuchCommitForTheFileAtAHeadReadsCommitIsAFailedRead(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, logs, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{role: claim.RoleImplementer, commit: mainHead, also: []string{movedHead}})
	if len(*waits) != 1 {
		t.Fatalf("the launch waited %v, want the one wait before the second read of the file at the head's commit", *waits)
	}
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the launch after the failed read", 3, mainHead, movedHead, movedHead, movedHead)
}

// A 404 for a role file with a message GitHub gives neither for a file the commit does not hold
// ("Not Found") nor for a commit it does not serve yet ("No commit found for the ref") leaves the
// file unknown, never a missing file the daemon keeps: the launch goes ahead with no file, the
// daemon logs a WARN naming the commit, and it keeps no copy at that commit, so each launch reads
// the file again until GitHub answers it.
func TestA404WithAnUnknownMessageIsNoFileEachLaunchReadsAgain(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, atBothHeads())
	github.answerFiles(http.StatusNotFound)

	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
	unknown := roleFileLine{role: claim.RoleImplementer, commit: movedHead}
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), unknown, unknown)
	github.answerFiles(http.StatusOK)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "once GitHub answers the file", 2, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait: only a 404 saying GitHub knows no such commit is asked again", *waits)
	}
}

// An hour after the newest push the daemon heard to a branch, a read of the head that names another
// commit names a push the daemon never heard, not GitHub's lag of a few seconds after a push: the
// daemon learns that commit with no second read, and the launches after it read nothing of GitHub.
func TestAnHourAfterTheNewestPushAHeadReadNamingAnotherCommitIsLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, waits := recordingRoleFiles(github)
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	files.now = func() time.Time { return now }
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)

	github.moveBranch("main", movedHead)
	now = now.Add(time.Hour)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "an hour after the newest push the daemon heard", 3, mainHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait an hour after the newest push", *waits)
	}
}

// An unsure answer, GitHub's 404 for a role file with a message it gives neither for a missing file
// nor for an unknown commit, is kept as no copy at all, the controller's among them: the launch
// after the default branch moved, which GitHub gives that answer, goes ahead with no file, and a
// later read that fails, here Dispatch's list of the project's default repository, is answered from
// the controller's last good file, never from the unsure answer.
func TestAnUnsureAnswerNeverReplacesTheControllersLastGoodFile(t *testing.T) {
	t.Parallel()
	const controller = "Answer requests in the thread.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": controller})
	refusal := error(nil)
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", refusal }, &bytes.Buffer{})
	ctx := context.Background()

	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller = %q, %v; want the default repository's file", role.Text, err)
	}
	github.moveBranch("trunk", movedHead)
	github.answerFiles(http.StatusNotFound)
	if role, err := files.controller(ctx); err != nil || role.Text != "" {
		t.Fatalf("controller while GitHub's 404 names neither a missing file nor an unknown commit = %q, %v; want no file", role.Text, err)
	}
	refusal = errors.New("the project list answered 503")
	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller while Dispatch refuses, after an unsure answer = %q, %v; want the last good file", role.Text, err)
	}
}

// A push that Dispatch's redelivery sweep brings after later pushes, here two, is no newer than
// they are: one that moved the branch to a commit one of the roleBranchPushMemory latest pushes
// moved it from leaves the newest push as it was, so the next read of the head, which names the
// newest push's commit, is learned with no second read, and the launch after it reads nothing.
func TestAPushRedeliveredAfterTwoLaterOnesLeavesTheNewestPush(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{pushedRolePath: textBeforePush})
	files, _, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", thirdHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	files.pushed("acme/widgets", "main", movedHead, thirdHead)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after a push redelivered behind two later ones", 2, mainHead, thirdHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait: the head names the newest push's commit", *waits)
	}
}

// A push that moves the branch on from the newest push's commit is newer than that push, though it
// moves the branch to a commit an earlier push moved it from, as a revert by force-push does: no
// redelivered older push starts from the newest one's commit. With no commit held, a read of the
// head that lags the revert and still names the reverted commit is asked again and teaches the
// daemon nothing, so the launch after GitHub serves the revert reads the file the revert left.
func TestAForcePushBackFromTheNewestPushIsNewestWhereAHeadReadLagsIt(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, _ := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	files.pushed("acme/widgets", "main", movedHead, mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.moveBranch("main", mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
}

// A revert by force-push that comes while a launch reads the branch's head, which GitHub answers
// with the reverted commit, is the newest push, so that answer is asked again and the launch takes
// the file the revert left, as does the launch after it.
func TestAForcePushBackFromTheNewestPushIsNewestWhereAHeadReadRacesIt(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, _ := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	github.whileReadingHead(func() {
		github.heads["main"] = mainHead
		files.pushed("acme/widgets", "main", movedHead, mainHead)
	})

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
}

// A revert by force-push from the commit the daemon holds follows that commit, so it names the
// commit the branch stands at: the next launch reads only the file there, with no read of the head
// and no wait.
func TestAForcePushBackFromTheHeldCommitNamesTheCommitItLeftTheBranchAt(t *testing.T) {
	t.Parallel()
	github, files, _, waits := pushedPastMain(t, atBothHeads())
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.moveBranch("main", mainHead)
	files.pushed("acme/widgets", "main", movedHead, mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after a force push back from the held commit", 2, mainHead, movedHead, mainHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait", *waits)
	}
}
