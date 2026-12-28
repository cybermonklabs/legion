package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func readsRoleFile(t *testing.T, files *repositoryRoles, branch string, role claim.Role, want string) {
	t.Helper()
	if got, err := files.read(context.Background(), ghrepo.MustParse("acme/widgets"), branch, role); err != nil || got.Text != want {
		t.Fatalf("a launch's read of the %s's file = %q, %v; want %q", role, got.Text, err, want)
	}
}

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

func (g *roleFileGitHub) whileReadingHead(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.duringHeadRead = fn
}

func (g *roleFileGitHub) serveLater(commit string, times int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unserved == nil {
		g.unserved = map[string]int{}
	}
	g.unserved[commit] = times
}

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
	github.assertReads(t, "before any push to main", 2, mainHead, mainHead)

	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	github.assertReads(t, "at the first launch after a push to main", 3, mainHead, mainHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleTester, tester)
	github.assertReads(t, "while no push moves main", 3, mainHead, mainHead, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("Acme/Widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	github.assertReads(t, "after a push moved main on", 3, mainHead, mainHead, mainHead, mainHead, movedHead)

	implementer := func(commit string) roleFileLine { return roleFileLine{role: claim.RoleImplementer, commit: commit} }
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), implementer(mainHead), implementer(mainHead), implementer(mainHead), implementer(mainHead),
		implementer(mainHead), roleFileLine{role: claim.RoleTester, commit: mainHead}, implementer(movedHead), implementer(movedHead))
}

func TestALaunchReadsTheBranchsHeadAfterAPushThatDoesNotFollowItsCommitOrAnHour(t *testing.T) {
	t.Parallel()
	for _, zero := range []string{strings.Repeat("0", 40), strings.Repeat("0", 64)} {
		t.Run(fmt.Sprintf("a deletion to %d zeros", len(zero)), func(t *testing.T) {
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
			github.assertReads(t, "once a push to main came", 2, mainHead, mainHead)

			github.moveBranch("main", thirdHead)
			files.pushed("acme/widgets", "main", movedHead, thirdHead)
			files.pushed("acme/widgets", "main", mainHead, movedHead)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			github.assertReads(t, "after main's pushes came out of order", 3, mainHead, mainHead, thirdHead)

			now = now.Add(time.Hour - time.Second)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			github.assertReads(t, "just under an hour after the daemon learned main's commit", 3, mainHead, mainHead, thirdHead)
			now = now.Add(time.Second)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			github.assertReads(t, "an hour after the daemon learned main's commit", 4, mainHead, mainHead, thirdHead, thirdHead)

			files.pushed("acme/widgets", "main", thirdHead, zero)
			readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
			github.assertReads(t, "after a push deleted main", 6, mainHead, mainHead, thirdHead, thirdHead, thirdHead)
		})
	}
}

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
	files.pushed("acme/widgets", "trunk", earlierHead, trunkHead)
	start("at the first launch after a push to trunk")
	trees, blobs := github.treesAndBlobsRead()
	start("while no push moves trunk")
	start("while no push moves trunk")
	github.assertReads(t, "while no push moves trunk", 2, trunkHead, trunkHead)
	if againTrees, againBlobs := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(againBlobs) != len(blobs) {
		t.Fatalf("while no push moves trunk, the controller's launches read the trees %q and the blobs %q, want none",
			againTrees[len(trees):], againBlobs[len(blobs):])
	}
}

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

	if read := w.roleFiles.keptFile(roleFileKey(widgets, claim.RoleImplementer)); read.commit != movedHead {
		t.Fatalf("the launch after the second push read the role file at %s, want %s, the commit the push left main at", read.commit, movedHead)
	}
}

const (
	pushedRolePath   = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	reviewerRolePath = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	textBeforePush   = "Rules before the push.\n"
	textAfterPush    = "Rules after the push.\n"
)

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

func atBothHeads() map[string]string {
	return map[string]string{pushedRolePath + "@" + mainHead: textBeforePush, pushedRolePath + "@" + movedHead: textAfterPush}
}

func assertNoWaitNorWarning(t *testing.T, step string, logs *bytes.Buffer, waits *[]time.Duration) {
	t.Helper()
	if len(*waits) != 0 {
		t.Errorf("%s, the reads waited %v before asking GitHub again, want no wait", step, *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Errorf("%s, the reads warned %q, want nothing", step, warned)
	}
}

func TestALaunchAsksAgainForAFileGitHubAnswered404ForAtAPushedCommit(t *testing.T) {
	t.Parallel()
	github, files, _, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 1)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)

	github.assertReads(t, "after a 404 at the pushed commit", 2, mainHead, mainHead, movedHead, movedHead)
	if len(*waits) != 1 || (*waits)[0] < time.Second || (*waits)[0] > 10*time.Second {
		t.Fatalf("the launch waited %v before it asked again, want one wait of a few seconds", *waits)
	}
}

func TestASecond404AtAPushedCommitKeepsTheLastCopyAndTheNextLaunchReadsTheHead(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after two 404s at the pushed commit", 2, mainHead, mainHead, movedHead, movedHead)
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{role: claim.RoleImplementer, commit: mainHead, also: []string{movedHead}})

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the launch after it", 3, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launches waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
}

func TestARoleWithNoCopyReadsTheHeadWhereGitHubTwiceKnowsNoPushedCommit(t *testing.T) {
	t.Parallel()
	const reviewer = "# Reviewer\n"
	held := atBothHeads()
	held[reviewerRolePath] = reviewer
	github, files, logs, waits := pushedPastMain(t, held)
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleReviewer, reviewer)
	github.assertReads(t, "after two 404s at the pushed commit for a role with no copy", 3, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launch waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Fatalf("the launch warned %q, want nothing: it fell back to no copy", warned)
	}

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the implementer's launch after it", 4, mainHead, mainHead, movedHead, movedHead, movedHead, movedHead)
}

func TestRegisterPlanRoleReadsForgetOnlyTheRejectedHead(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	const fuzzer = dir + "/fuzzer.md"
	for _, tc := range []struct {
		name, failedPath string
		pushed           bool
	}{
		{"listing", dir, false},
		{"file", fuzzer, false},
		{"listing with newer push", dir, true},
		{"file with newer push", fuzzer, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newRoleFileGitHub(t, map[string]string{
				dir:                      `[{"name":"fuzzer.md","type":"file","size":48}]`,
				fuzzer + "@" + mainHead:  "---\ntype: testing\n---\n# Kept owner copy\n",
				fuzzer + "@" + movedHead: "---\ntype: testing\n---\n# Rejected commit\n",
				fuzzer + "@" + thirdHead: "---\ntype: testing\n---\n# Current head\n",
			})
			files, _, waits := recordingRoleFiles(github)
			ctx := context.Background()
			widgets := ghrepo.MustParse("acme/widgets")
			if roles, err := files.definedRoles(ctx, widgets, "main"); err != nil || len(roles) != 1 || roles[0].Prompt != "# Kept owner copy\n" {
				t.Fatalf("owner role reads = %+v, %v; want a known earlier copy", roles, err)
			}
			files.pushed(widgets.String(), "main", earlierHead, mainHead)
			if roles, err := files.definedRoles(ctx, widgets, "main"); err != nil || len(roles) != 1 {
				t.Fatalf("owner role reads after push = %+v, %v; want one role", roles, err)
			}
			files.pushed(widgets.String(), "main", mainHead, movedHead)
			github.moveBranch("main", thirdHead)
			github.mu.Lock()
			github.unservedPath = tc.failedPath
			github.mu.Unlock()
			github.serveLater(movedHead, 4)
			if tc.pushed {
				wait := files.wait
				files.wait = func(d time.Duration) <-chan time.Time {
					files.pushed(widgets.String(), "main", movedHead, thirdHead)
					return wait(d)
				}
			}
			headsBefore, readsBefore := len(github.branchReads()), len(github.contentsReads())
			roles, refused, err := files.definitions(ctx, widgets, "main", []string{"fuzzer"})
			wantErr := "read .legion/roles/fuzzer.md of acme/widgets at " + movedHead
			if tc.failedPath == dir {
				wantErr = "read .legion/roles/fuzzer.md of acme/widgets: list .legion/roles of acme/widgets at " + movedHead
			}
			wantErr += ": GitHub answered that it knows no such commit, which may be one it does not serve yet"
			if err == nil || err.Error() != wantErr || len(roles) != 0 || len(refused) != 0 {
				t.Fatalf("definition on rejected head = %+v, %+v, %v; want no roles and %q", roles, refused, err, wantErr)
			}
			var paths []string
			for _, read := range github.contentsReads()[readsBefore:] {
				paths = append(paths, read.path)
				if read.ref != movedHead {
					t.Errorf("failing request read ref %q, want only %s", read.ref, movedHead)
				}
			}
			wantPaths := []string{dir, dir}
			if tc.failedPath == fuzzer {
				wantPaths = []string{dir, fuzzer, fuzzer}
			}
			if !slices.Equal(paths, wantPaths) || len(github.branchReads()) != headsBefore || len(*waits) != 1 {
				t.Fatalf("failing request read %v and waited %v; want %v with one wait and no branch-head read", paths, *waits, wantPaths)
			}

			roles, refused, err = files.definitions(ctx, widgets, "main", []string{"fuzzer"})
			if err != nil || len(refused) != 0 || len(roles) != 1 || roles[0].Prompt != "# Current head\n" {
				t.Fatalf("caller retry = %+v, %+v, %v; want only the current head's role", roles, refused, err)
			}
			wantHeadReads := 2
			if tc.pushed {
				wantHeadReads = 0
			}
			if got := len(github.branchReads()) - headsBefore; got != wantHeadReads {
				t.Fatalf("caller retry read the branch head %d times; want %d", got, wantHeadReads)
			}
		})
	}
}

func TestARoleWithNoFileGetsNoFileAtTheCommitAnotherRoleLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{pushedRolePath: textBeforePush})
	files, logs, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)

	readsRoleFile(t, files, "main", claim.RoleReviewer, "")

	github.assertReads(t, "after the reviewer's launch", 2, mainHead, mainHead, mainHead)
	assertNoWaitNorWarning(t, "at the reviewer's launch", logs, waits)
}

func TestAPushThatDeletesARoleFileGivesTheNextLaunchNoFile(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, map[string]string{pushedRolePath + "@" + mainHead: textBeforePush})

	readsRoleFile(t, files, "main", claim.RoleImplementer, "")

	github.assertReads(t, "after the push that deleted the file", 2, mainHead, mainHead, movedHead)
	assertNoWaitNorWarning(t, "at the launch after the deletion", logs, waits)
}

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
	github.assertReads(t, "once a push to main came", 3, mainHead, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's first launch after the push", 3, mainHead, mainHead, mainHead, movedHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's second launch after the push", 3, mainHead, mainHead, mainHead, movedHead, movedHead)
	assertNoWaitNorWarning(t, "at the launches after the push", logs, waits)
}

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
	github.assertReads(t, "once GitHub answers the file", 2, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait: only a 404 saying GitHub knows no such commit is asked again", *waits)
	}
}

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
	github.assertReads(t, "an hour after the newest push the daemon heard", 3, mainHead, mainHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait an hour after the newest push", *waits)
	}
}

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
	github.answerFiles(http.StatusNotFound)
	if role, err := files.controller(ctx); err != nil || role.Text != "" {
		t.Fatalf("controller while GitHub's 404 names neither a missing file nor an unknown commit = %q, %v; want no file", role.Text, err)
	}
	refusal = errors.New("the project list answered 503")
	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller while Dispatch refuses, after an unsure answer = %q, %v; want the last good file", role.Text, err)
	}
}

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

func TestAForcePushBackFromTheHeldCommitNamesTheCommitItLeftTheBranchAt(t *testing.T) {
	t.Parallel()
	github, files, _, waits := pushedPastMain(t, atBothHeads())
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.moveBranch("main", mainHead)
	files.pushed("acme/widgets", "main", movedHead, mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after a force push back from the held commit", 2, mainHead, mainHead, movedHead, mainHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait", *waits)
	}
}
