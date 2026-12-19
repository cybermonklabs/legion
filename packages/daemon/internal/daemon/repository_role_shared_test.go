package daemon

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests of a read of a role file that launches share (repositoryRoles.atCommit): overlapping
// launches at one commit, a launch whose context ends while it leads or waits, a failed read, the
// start order of two reads, the bound on each request of a read, the controller's answer, and a
// fork's read; with the helpers that start a launch and see that it waits.

// Launches that overlap at one commit share one read of their role's file: while GitHub has not
// answered it, a launch that asks for the same file at that commit waits for that answer rather
// than asking again, and each launch gets the file's text. The launch that asked logs that it read
// the file, and each that waited that it took another launch's read. A launch of another role at
// that commit reads its own file meanwhile, waiting on none of theirs.
func TestOverlappingLaunchesAtOneCommitShareOneRead(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	release := github.holdFile(path)
	t.Cleanup(release)
	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first tester's launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) == 1 })
	second, third := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester), launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second and third testers' launches to wait for the first's read", func() bool { return second.waiting() && third.waiting() })
	if text := testwait.Receive(t, "the reviewer's launch", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleReviewer).text); text != "" {
		t.Fatalf("the reviewer's launch beside the testers' held read gave %q, want no text, its file being missing", text)
	}
	release()
	for _, launch := range []roleLaunch{first, second, third} {
		if got := testwait.Receive(t, "a tester's launch", launch.text); got != tester {
			t.Fatalf("a tester's launch gave %q, want %q", got, tester)
		}
	}
	var asked int
	for _, read := range github.contentsReads() {
		if read.path == path {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("3 overlapping launches asked GitHub for tester.md %d times, want once", asked)
	}
	// The log's own words, not the constants that hold them, so the words a launch logs are what is
	// checked.
	var reads, shared int
	for _, line := range roleLogLines(&logs, "INFO") {
		switch {
		case !strings.Contains(line, "role=tester"):
		case strings.Contains(line, "legion launch reads the repository role file at the commit its default branch stands at"):
			reads++
		case strings.Contains(line, "legion launch takes the repository role file another launch's read gave at the commit its default branch stands at"):
			shared++
		}
	}
	if reads != 1 || shared != 2 {
		t.Fatalf("the testers' launches logged %d reads and %d shared reads of tester.md, want one read and two that took it", reads, shared)
	}
}

// A launch whose context ends while the read of its role file it made is in flight stops with that
// end, and leaves the file to the launch that waited for that read, which reads it again itself and
// gets it.
func TestAnOverlappingLaunchWhoseContextEndsLeavesTheReadToTheOthers(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	ctx, cancel := context.WithCancel(context.Background())
	ending := launchRead(ctx, files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	beside := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", beside.waiting)
	cancel()
	if text := testwait.Receive(t, "the launch whose context ended", ending.text); !strings.Contains(text, context.Canceled.Error()) {
		t.Fatalf("the launch whose context ended gave %q, want its context's end", text)
	}
	testwait.Eventually(t, "the launch beside it to ask GitHub for tester.md itself", func() bool { return len(github.contentsReads()) >= 2 })
	release()
	if text := testwait.Receive(t, "the launch beside it", beside.text); text != tester {
		t.Fatalf("the launch beside one whose context ended gave %q, want %q", text, tester)
	}
	if reads := len(github.contentsReads()); reads != 2 {
		t.Fatalf("GitHub was asked for tester.md %d times, want twice: the read whose launch ended, and the one beside it", reads)
	}
}

// A launch whose own context ends while it waits for another launch's read of its role file stops
// waiting at once, with that end, and the read it waited for goes on and answers its own launch.
func TestALaunchWhoseContextEndsWhileItWaitsStopsWaiting(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	reading := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	ctx, cancel := context.WithCancel(context.Background())
	waiting := launchRead(ctx, files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", waiting.waiting)
	cancel()
	if text := testwait.ReceiveWithin(t, 10*time.Second, "the waiting launch whose context ended",
		"a waiting launch stops with its context's end, not with the read it waited for", waiting.text); !strings.Contains(text, context.Canceled.Error()) {
		t.Fatalf("the waiting launch whose context ended gave %q, want its context's end", text)
	}
	release()
	if text := testwait.Receive(t, "the launch that read", reading.text); text != tester {
		t.Fatalf("the launch that read gave %q, want %q", text, tester)
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("GitHub was asked for tester.md %d times, want once", reads)
	}
}

// A read that fails for a reason of GitHub's, here a 502, answers each launch that waited for it as
// it answers its own: none asks GitHub again, and each with no copy fails as that launch does.
func TestLaunchesThatWaitForAFailedReadShareItsFailure(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path: "# Tester rules\n"})
	github.answerFiles(http.StatusBadGateway)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	second, third := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester), launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second and third launches to wait for the first's read", func() bool { return second.waiting() && third.waiting() })
	release()
	for _, launch := range []roleLaunch{first, second, third} {
		if text := testwait.Receive(t, "a tester's launch", launch.text); !strings.Contains(text, "502") {
			t.Fatalf("a launch with no copy beside a read GitHub answered 502 gave %q, want that failure", text)
		}
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("three overlapping launches asked GitHub for tester.md %d times after its 502, want once", reads)
	}
}

// widgetsRepo is acme/widgets, the repository whose role files the launches below read.
var widgetsRepo = ghrepo.MustParse("acme/widgets")

// roleLaunch is a launch's read started by launchRead: text is the text it gets, or what failed it,
// and waiting says whether its goroutine waits now for another launch's read of the file.
type roleLaunch struct {
	text    <-chan string
	waiting func() bool
}

// launchRead starts a launch's read under ctx of repo's role file for role at branch.
func launchRead(ctx context.Context, files *repositoryRoles, repo ghrepo.Repository, branch string, role claim.Role) roleLaunch {
	text, header := make(chan string, 1), make(chan string, 1)
	go func() {
		header <- goroutineHeader()
		read, err := files.read(ctx, repo, branch, role)
		if err != nil {
			text <- "the read failed: " + err.Error()
			return
		}
		text <- read.Text
	}()
	name := <-header
	return roleLaunch{text: text, waiting: func() bool { return waitsForARead(name) }}
}

// waitsWithin waits up to ten seconds for launches to wait for another launch's read, as what says,
// so a launch that never waits fails its test in seconds rather than at the test binary's deadline.
func waitsWithin(t *testing.T, what string, waiting func() bool) {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, what, waiting)
}

// The frames a goroutine dump writes for a launch inside atCommit and inside readAt (frameOf).
var (
	atCommitFrame = frameOf((*repositoryRoles).atCommit)
	readAtFrame   = frameOf((*repositoryRoles).readAt)
)

// waitsForARead is whether the goroutine whose dump starts with header (goroutineStack) waits for
// another launch's read of a role file: blocked in a select (atCommit's wait for the read's end)
// inside atCommit, and not inside readAt, whose HTTP calls block in selects of their own.
func waitsForARead(header string) bool {
	g, found := goroutineStack(header)
	return found && strings.HasPrefix(strings.TrimPrefix(g, header), "select") && strings.Contains(g, atCommitFrame) &&
		!strings.Contains(g, readAtFrame)
}

// A read of a role file that ends after a read of the same file that started later keeps nothing:
// while GitHub holds its answer to a launch's read at the commit the branch stood at, the branch
// moves, and the next launch reads the file at the new commit and keeps it; the held read's answer,
// once GitHub gives it, answers its own launch and leaves the newer copy kept, so the launch after
// both, at the new commit, asks GitHub for no file.
func TestASlowReadOfAnOlderCommitNeverReplacesANewerCopy(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + releaseHead: "# Before\n", path + "@" + movedHead: "# After\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFileAt(path, releaseHead)
	t.Cleanup(release)

	slow := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md at the commit release/v7.1 stands at", func() bool { return len(github.contentsReads()) >= 1 })
	github.moveBranch("release/v7.1", movedHead)
	if text := testwait.Receive(t, "the launch after the branch moved", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester).text); text != "# After\n" {
		t.Fatalf("the launch after release/v7.1 moved gave %q, want the file at the new commit", text)
	}
	release()
	if text := testwait.Receive(t, "the held launch", slow.text); text != "# Before\n" {
		t.Fatalf("the launch whose read GitHub held gave %q, want the file at the commit it read", text)
	}
	if kept := files.keptFile(roleFileKey(widgetsRepo, claim.RoleTester)); kept.commit != movedHead {
		t.Fatalf("after a held read of %s ended, the copy kept is at %s, want the newer copy at %s", releaseHead, kept.commit, movedHead)
	}
	if text := testwait.Receive(t, "the launch after both", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester).text); text != "# After\n" {
		t.Fatalf("the launch after both gave %q, want the file at the new commit", text)
	}
	if reads := len(github.contentsReads()); reads != 2 {
		t.Fatalf("GitHub was asked for tester.md %d times, want twice: once at each commit", reads)
	}
}

// A read of a role file that GitHub stalls ends at its bound: the launch that asked and the launch
// waiting on its read both get the read's failure, that it ran past its bound, well before GitHub
// would answer, and GitHub is asked for the file once.
func TestAStalledSharedReadEndsAtItsBoundForEveryLaunchOnIt(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path: "# Tester rules\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	files.readBound = 2 * time.Second
	release := github.holdFile(path)
	t.Cleanup(release)

	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	beside := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", beside.waiting)
	for _, launch := range []roleLaunch{first, beside} {
		text := testwait.ReceiveWithin(t, 10*time.Second, "a launch on the stalled read",
			"a read GitHub stalls ends at its bound for every launch on it", launch.text)
		if !strings.Contains(text, errRoleReadBound.Error()) {
			t.Fatalf("a launch on a read GitHub stalled gave %q, want the read's failure: %v", text, errRoleReadBound)
		}
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("GitHub was asked for tester.md %d times, want once", reads)
	}
}

// The bound on a read of a role file is on each of its requests, never on the whole read: a
// controller's walk of its repository's skills whose requests are each answered well within the
// bound, but whose total is past it, gives the controller every skill.
func TestAControllerWalkOfManyHealthyRequestsIsNeverCutByTheBound(t *testing.T) {
	t.Parallel()
	const skills = 6
	var blobs atomic.Int64
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+mainHead+`","type":"commit"}}`)
		case strings.Contains(r.URL.Path, "/contents/"):
			_, _ = io.WriteString(w, "# Controller rules\n")
		case strings.HasSuffix(r.URL.Path, "/git/trees/"+mainHead):
			_, _ = io.WriteString(w, `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp"}]}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/omp"):
			_, _ = io.WriteString(w, `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"skills"}]}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/skills"):
			var entries []string
			for n := range skills {
				entries = append(entries, `{"path":"skill-`+strconv.Itoa(n)+`/SKILL.md","mode":"100644","type":"blob","sha":"blob-`+strconv.Itoa(n)+`"}`)
			}
			_, _ = io.WriteString(w, `{"tree":[`+strings.Join(entries, ",")+`]}`)
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			blobs.Add(1)
			select {
			case <-time.After(55 * time.Millisecond):
				_, _ = io.WriteString(w, "# A skill\n")
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}})
	files := newTestRoleFiles(&roleFileGitHub{url: url}, nil, &bytes.Buffer{})
	files.readBound = 240 * time.Millisecond
	file, err := files.readFile(context.Background(), widgetsRepo, "main", claim.RoleController)
	if err != nil || len(file.skills) != skills {
		t.Fatalf("a controller walk of %d skills, each answered in 55 ms against a bound of 240 ms, gave %d skills after %d blob reads, %v; want every skill: the bound is on each request, not on the whole walk",
			skills, len(file.skills), blobs.Load(), err)
	}
}

// The controller's answer is guarded as the copy of its repository's controller file is: a read of
// the controller's file at an older commit, which GitHub answers after a read at the commit the
// default branch moved to, leaves both the copy and the controller's answer at the newer commit, so
// a controller is never given skills older than the file its repository's copy holds.
func TestAnOlderControllerReadNeverReplacesTheControllersNewerAnswer(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/controller.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + trunkHead: "# Before\n", path + "@" + movedHead: "# After\n"})
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", nil }, &bytes.Buffer{})
	release := github.holdFileAt(path, trunkHead)
	t.Cleanup(release)

	older := make(chan error, 1)
	go func() {
		_, err := files.controllerRepository(context.Background())
		older <- err
	}()
	testwait.Eventually(t, "the older controller read to ask GitHub for controller.md", func() bool { return len(github.contentsReads()) >= 1 })
	github.moveBranch("trunk", movedHead)
	if newer, err := files.controllerRepository(context.Background()); err != nil || newer.Role != "# After\n" {
		t.Fatalf("the controller read after trunk moved gave %q, %v; want the file at the new commit", newer.Role, err)
	}
	release()
	if err := testwait.Receive(t, "the older controller read", older); err != nil {
		t.Fatalf("the older controller read failed: %v", err)
	}
	copied, answer := files.keptFile(roleFileKey(widgetsRepo, claim.RoleController)), files.keptFile(controllerRoleKey)
	if copied.commit != movedHead || answer.commit != movedHead {
		t.Fatalf("after an older controller read ended, the repository's copy is at %s and the controller's answer at %s, want both at %s",
			copied.commit, answer.commit, movedHead)
	}
}

// A launch of a fork waits for no read of another repository's role file: while GitHub holds its
// answer to a read of acme/widgets' tester.md at a commit, a launch of octo/widgets, whose branch
// stands at the same commit, asks GitHub for its own tester.md and gets its own text.
func TestAForksLaunchWaitsForNoReadOfAnotherRepository(t *testing.T) {
	t.Parallel()
	const acmePath = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{acmePath: "# Acme's tester\n", "/repos/octo/widgets/contents/.legion/roles/tester.md": "# Octo's tester\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(acmePath)
	t.Cleanup(release)

	acme := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "acme/widgets' launch to ask GitHub for its tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	octo := launchRead(context.Background(), files, ghrepo.MustParse("octo/widgets"), "release/v7.1", claim.RoleTester)
	if text := testwait.ReceiveWithin(t, 10*time.Second, "octo/widgets' launch",
		"a fork's launch reads its own file and waits for no read of another repository's", octo.text); text != "# Octo's tester\n" {
		t.Fatalf("octo/widgets' launch gave %q, want its own tester.md", text)
	}
	release()
	if text := testwait.Receive(t, "acme/widgets' launch", acme.text); text != "# Acme's tester\n" {
		t.Fatalf("acme/widgets' launch gave %q, want its own tester.md", text)
	}
}
