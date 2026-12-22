package shim_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A project release deletes every issue pod with its disk, and asks a pod's roles to push first
// only when the pod's workspace holds the issue's unpushed work. Each case is a real workspace with
// a remote, read by the real shim as the release reads it, and the answer is held to the read's two
// facts: the line the shim wrote is the frame's own members and nothing else, so no commit, file or
// description of the workspace rides along. The read runs no git and sends no commit: every git
// the shim starts is recorded (recordingGit), and the read's record stays empty.
// Both fixture groups keep every head visible (git.abandon-unreachable-commits = false), and
// check the relevant heads with requireVisibleHead before asking the shim.
//
// The first cases are in the layout a pod's provisioning makes (unpushedWorkspace). The first is what
// every pod reads when its roles have pushed everything: the pod's shared clone holds a workspace
// of its own whose working copy is an empty commit no remote holds, and a read that did not
// subtract each commit with no change and no description would count it.
//
// The cases after them are made as TestWorkspaceWorkReadsTheIssuePodLayout makes its own
// (workFixture). They distinguish clone-made heads from heads left by a fetch, and cover both
// issue trailers as additional evidence before the issue's pull request merges.
func TestTheShimReadsUnpushedWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		// work leaves the case's work in the pod's issue workspace, or in its shared clone.
		work         func(f *unpushedWorkspace)
		want         shim.Unpushed
		legacyBundle bool
	}{
		{
			name:         "a working copy with no change on the pushed issue branch reads as nothing unpushed",
			work:         func(*unpushedWorkspace) {},
			legacyBundle: true,
		},
		{
			name: "a working-copy change reads as one commit with the working copy marked changed",
			work: func(f *unpushedWorkspace) { f.write(filepath.Join(f.ws, "work.txt"), "work\n") },
			want: shim.Unpushed{Commits: 1, WorkingCopyChanged: true},
		},
		{
			name: "an unpushed commit under a working copy with no change reads as one commit",
			work: func(f *unpushedWorkspace) {
				f.write(filepath.Join(f.ws, "work.txt"), "work\n")
				f.run(f.ws, "jj", "commit", "-R", f.ws, "-m", "unpushed work")
			},
			want: shim.Unpushed{Commits: 1},
		},
		{
			name: "a commit pushed to the issue's branch reads as nothing unpushed",
			work: func(f *unpushedWorkspace) {
				f.write(filepath.Join(f.ws, "work.txt"), "work\n")
				f.run(f.ws, "jj", "commit", "-R", f.ws, "-m", "pushed work")
				f.run(f.ws, "jj", "bookmark", "set", "-R", f.ws, "legion/"+unpushedIssue, "-r", "@-")
				f.run(f.ws, "jj", "git", "push", "-R", f.ws, "--bookmark", "legion/"+unpushedIssue)
			},
		},
		{
			name: "a commit pushed to another branch of the remote reads as nothing unpushed",
			work: func(f *unpushedWorkspace) {
				f.write(filepath.Join(f.ws, "work.txt"), "work\n")
				f.run(f.ws, "jj", "commit", "-R", f.ws, "-m", "work on another branch")
				f.run(f.ws, "jj", "git", "push", "-R", f.ws, "--named", "side=@-")
			},
		},
		{
			// Something wrote a file into the shared clone's own working copy: a commit is left
			// out of the count only when it has no change and no description, whichever
			// workspace's working copy it is, and this one has a change.
			name: "a change in the shared clone's own working copy reads as one commit",
			work: func(f *unpushedWorkspace) {
				f.run(f.clone, "jj", "sparse", "set", "--add", "clone-only.txt", "-R", f.clone)
				f.write(filepath.Join(f.clone, "clone-only.txt"), "written in the shared clone\n")
				f.run(f.clone, "jj", "status", "-R", f.clone)
			},
			want: shim.Unpushed{Commits: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnpushedWorkspace(t)
			f.run(f.clone, "jj", "config", "set", "-R", f.clone, "--repo", "git.abandon-unreachable-commits", "false")
			tc.work(f)
			for _, dir := range []string{f.ws, f.clone} {
				visible := workFixture{t: t, home: f.home, clone: f.clone, ws: dir}
				head := visible.commit("@")
				visible.requireVisibleHead(head, "the case's working-copy head in "+dir)
				t.Logf("visible head %s in %s", head, dir)
			}
			if tc.legacyBundle {
				f.requireLegacyBundleWithNoChanges()
			}
			requireUnpushed(t, f.home, f.ws, f.env, unpushedRequest("read-1"), tc.want)
		})
	}

	for _, tc := range []struct {
		name string
		// head leaves the case's head in the issue workspace's clone, with no working copy and no
		// bookmark on it, and answers its commit.
		head   func(f *workFixture) string
		merged bool
		want   int
	}{
		{
			// The trailer's session differs from unpushedSession only where that one has a `.`,
			// so a read that left the `.` unquoted in its pattern would count it.
			name: "a described head a fetch left after the remote deleted its branch, whose Omp-Session trailer names another session, reads as nothing unpushed",
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "another issue's work\n\nOmp-Session: "+anotherSession)
			},
		},
		{
			name: "a described head with no bookmark and no working copy whose Omp-Session trailer names a session given for the issue reads as one commit",
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "the issue's work\n\nOmp-Session: "+unpushedSession)
			},
			want: 1,
		},
		{
			name: "a described head with no bookmark and no working copy whose Dispatch trailer names the issue reads as one commit",
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "the issue's work\n\nDispatch: "+workIssue)
			},
			want: 1,
		},
		{
			// Another issue whose key starts with this one's: the trailer's whole value must be
			// the issue's key.
			name: "a described head with no bookmark and no working copy whose Dispatch trailer names another issue reads as nothing unpushed",
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "another issue's work\n\nDispatch: "+workIssue+"0")
			},
		},
		{
			name:   "the head whose Omp-Session trailer names a session given for the issue reads as nothing unpushed once the pull request merged",
			merged: true,
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "the issue's work\n\nOmp-Session: "+unpushedSession)
			},
		},
		{
			name:   "the head whose Dispatch trailer names the issue reads as nothing unpushed once the pull request merged",
			merged: true,
			head: func(f *workFixture) string {
				return fetchLeftHead(f, "the issue's work\n\nDispatch: "+workIssue)
			},
		},
		{
			name: "a head with a change and no description, with no bookmark and no working copy, reads as one commit",
			head: func(f *workFixture) string { return f.sideHead() },
			want: 1,
		},
		{
			name: "a commit held only by a local tag is work",
			head: func(f *workFixture) string {
				head := describedSideHead(f, "local tag only")
				f.git(f.clone, "tag", "local-only", head)
				f.jj(f.clone, "git", "import", "-R", f.clone)
				if got := f.jjRead(`tags() & ` + head); got != head {
					f.t.Fatalf("the local tag does not reach %s: %q", head, got)
				}
				return head
			},
			want: 1,
		},
		{
			name: "a fetched origin tag makes its commit clean",
			head: func(f *workFixture) string {
				head := describedSideHead(f, "published tag")
				f.git(f.clone, "push", "--quiet", "origin", head+":refs/tags/remote-only")
				f.jj(f.clone, "git", "fetch", "-R", f.clone)
				if got := f.jjRead(`remote_tags(remote=exact:"origin") & ` + head); got != head {
					f.t.Fatalf("the origin tag does not reach %s: %q", head, got)
				}
				return head
			},
		},
		{
			name: "a deleted local tag leaves its imported side head as work",
			head: func(f *workFixture) string {
				tree := f.git(f.clone, "rev-parse", "main^{tree}")
				head := f.git(f.clone, "commit-tree", tree, "-p", "main", "-m", "local imported work")
				f.git(f.clone, "tag", "local-temporary", head)
				f.jj(f.clone, "git", "import", "-R", f.clone)
				f.git(f.clone, "tag", "-d", "local-temporary")
				f.jj(f.clone, "git", "import", "-R", f.clone)
				return head
			},
			want: 1,
		},
		{
			name:   "a described clone-made head is work after the pull request merged",
			merged: true,
			head:   func(f *workFixture) string { return describedSideHead(f, "later local work") },
			want:   1,
		},
		{
			name: "a clone-made head with a matching trailer is counted once",
			head: func(f *workFixture) string {
				return describedSideHead(f, "local and attributed\n\nDispatch: "+workIssue)
			},
			want: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnpushedWorkFixture(t)
			f.requireVisibleHead(tc.head(f), "the case's head")
			request := shimwire.ReadUnpushed{ID: "read-1", Issue: workIssue, Merged: tc.merged,
				Sessions: []string{unpushedSession, "ses_reviewer"}, TimeoutMs: 120_000}
			requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{Commits: tc.want})
		})
	}

	t.Run("a shim with no workspace to read refuses the read by name", func(t *testing.T) {
		path := socketPath(t)
		daemon := listen(t, path)
		child := newOMP(t)
		cfg := config(t, path, child)
		cfg.Env = append(fixtureenv.Isolated(t.TempDir()), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker, "FAKE_OMP_LOG="+child.log)
		run(t, cfg, newClock())
		p := daemon.accept(t)
		p.open(t)
		got := readUnpushed(t, p, unpushedRequest("read-2"))
		const refusal = "worker-shim: LEGION_WORKSPACE is not set; no workspace to read for unpushed work"
		if got.OK || got.Error != refusal {
			t.Fatalf("the shim answered %#v, want a refusal reading %q and no answer that nothing is unpushed", got, refusal)
		}
	})
}

// The project release's read counts a file a task's agent edited in its task's working copy and
// no jj command has recorded yet, as the workspace read does
// (TestWorkspaceWorkSnapshotsEveryTasksUnsnapshottedEdit): a task's working copy is another jj
// workspace of the issue's clone, beside the issue's own (workspace.TaskDir), and the count reads
// every working copy of the clone (working_copies()) only as its last snapshot left it, so the read
// records each task's first. The clean read before the edit is the row's own check that the task's
// working copy holds no work until the edit.
//
// The fault it catches is a release that deletes a pod with its disk while a task's working copy
// holds an edit no remote has (its control: the read without the record of each task's working
// copy, which counts the edit as nothing unpushed).
func TestTheUnpushedReadCountsAnEditNoJJRecordedInATasksWorkingCopy(t *testing.T) {
	f := newUnpushedWorkFixture(t)
	name := strings.ToLower(workIssue) + ".read"
	dir := filepath.Join(filepath.Dir(f.ws), name)
	f.jj(f.clone, "workspace", "add", "-R", f.clone, "--name", name, "-r", "main@origin", dir)
	request := shimwire.ReadUnpushed{ID: "read-1", Issue: workIssue, TimeoutMs: 120_000}
	requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{})

	f.writeIn(dir, "task-edit.txt")
	requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{Commits: 1})
}

// unpushedIssue is the issue the fixture's pod works on, whose branch the remote holds.
const unpushedIssue = "ACME-945"

// unpushedSession is a session the read is given as one a claim of the issue holds. Its `.` is the
// one character a session id can hold (claim.SessionIDRule) that a regular expression reads as
// more than itself, and anotherSession is another issue's session that differs from it only there.
const (
	unpushedSession = "019a3f2e.implementer"
	anotherSession  = "019a3f2eXimplementer"
)

// unpushedRequest is the read-unpushed the release sends for the pod's issue: no session names,
// the pull request not merged, and a budget of two minutes.
func unpushedRequest(id string) shimwire.ReadUnpushed {
	return shimwire.ReadUnpushed{ID: id, Issue: unpushedIssue, TimeoutMs: 120_000}
}

// unpushedWorkspace is an issue pod's workspace in the layout provisioning makes, and the remote it was
// cloned from: a bare remote holding the default branch and the issue's branch; the pod's shared
// clone, made as workspace's issuePodClone makes one (`jj git init --colocate`, its sparse
// patterns cleared and its first snapshot abandoned), which leaves the
// clone's own `default` workspace on an empty working copy no remote holds; and the issue's
// workspace added to that clone on the issue's branch with no files and then checked out, as
// Provision adds one. Every command is real git or jj under fixtureenv.Isolated of a home of the
// fixture's own and names the directory it runs in (docs/testing.md).
type unpushedWorkspace struct {
	t                       *testing.T
	home, remote, clone, ws string
	env                     []string
}

func newUnpushedWorkspace(t *testing.T) *unpushedWorkspace {
	t.Helper()
	requireJJAndGit(t)
	root := t.TempDir()
	f := &unpushedWorkspace{
		t: t, home: filepath.Join(root, "home"), remote: filepath.Join(root, "remote"),
		clone: filepath.Join(root, "clone"), ws: filepath.Join(root, "ws"),
	}
	// The pushes run under the git first on PATH, which in an issue pod is Legion's wrapper and
	// runs the leak guard before it writes; the fixture carries a stand-in of the check that
	// clears every write.
	f.env = append(fixtureenv.Isolated(f.home),
		"JJ_USER=tester", "JJ_EMAIL=tester@example.test",
		"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.test",
		"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.test",
		"PUBLIC_LEAK_CHECK="+leakguardtest.Write(t, root, leakguardtest.Passes))
	seed := filepath.Join(root, "seed")
	for _, dir := range []string{f.remote, seed, f.home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.run(f.remote, fixturegit.InitBare(f.remote, "")...)
	f.run(f.remote, "git", "--git-dir="+f.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	f.run(seed, fixturegit.InitWorkTree(seed, "main")...)
	f.write(filepath.Join(seed, "f.txt"), "one\n")
	f.run(seed, "git", "add", "-A")
	f.run(seed, "git", "commit", "--quiet", "-m", "one")
	f.run(seed, "git", "remote", "add", "origin", f.remote)
	f.run(seed, "git", "push", "--quiet", "origin", "main", "main:refs/heads/legion/"+unpushedIssue)

	f.run(root, "git", "clone", "--quiet", "--no-checkout", f.remote, f.clone)
	f.run(root, fixturegit.JJInit(f.clone, true)...)
	f.run(f.clone, "jj", "sparse", "set", "--clear", "-R", f.clone)
	f.run(f.clone, "jj", "abandon", "@", "-R", f.clone)
	f.run(f.clone, "jj", "bookmark", "track", "main@origin", "legion/"+unpushedIssue+"@origin", "-R", f.clone)
	f.run(f.clone, "jj", "workspace", "add", f.ws, "--name", unpushedIssue, "--revision", "legion/"+unpushedIssue+"@origin",
		"--sparse-patterns", "empty", "-R", f.clone)
	f.run(f.ws, "jj", "sparse", "reset", "-R", f.ws)
	return f
}

// The retired bundle builder included each unpushed tip, even an empty working copy.
// Reproduce its tip selection and bundle invocation on the same fixture as the new read.
func (f *unpushedWorkspace) requireLegacyBundleWithNoChanges() {
	f.t.Helper()
	const tipsRevset = `heads((::visible_heads() | ::@) ~ ::(remote_bookmarks() | tags()))`
	const refPrefix = "refs/legion-bundle/"
	read := func(revset string) []string {
		return strings.Fields(f.run(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "-r", revset,
			"--no-graph", "-T", `commit_id ++ "\n"`))
	}
	tips := read(tipsRevset)
	if len(tips) == 0 {
		f.t.Fatal("legacy bundle selection found no tips in the clean fixture")
	}
	for i, tip := range tips {
		ref := refPrefix + strconv.Itoa(i)
		f.run(f.clone, "git", "update-ref", ref, tip)
		defer f.run(f.clone, "git", "update-ref", "-d", ref)
	}
	path := filepath.Join(f.t.TempDir(), "legacy.bundle")
	bases := read(`trunk() | remote_bookmarks(exact:"legion/` + unpushedIssue + `")`)
	if len(bases) == 0 {
		f.t.Fatal("legacy bundle fixture has no pushed base")
	}
	f.run(f.clone, append([]string{"git", "bundle", "create", path, "--glob=" + refPrefix, "--not"}, bases...)...)
	heads := f.run(f.clone, "git", "bundle", "list-heads", path)
	if !strings.Contains(heads, refPrefix) {
		f.t.Fatalf("the legacy bundle carried no heads: %q", heads)
	}
	f.t.Logf("legacy bundle carried %d tip(s) on the clean fixture, where the release must report no unpushed work", len(tips))
}

// unpushedShim is the real shim of a role of a pod, run on the issue workspace ws under the
// fixture's own home, and the daemon's end of its stream. record is where every git the shim starts
// is written (recordingGit).
func unpushedShim(t *testing.T, home, ws string) (p *peer, record string) {
	t.Helper()
	record = recordingGit(t)
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(unpushedEnv(home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+ws)
	run(t, cfg, newClock())
	p = daemon.accept(t)
	p.open(t)
	return p, record
}

// unpushedEnv is the environment a read of a fixture's workspace runs jj under: the fixture's
// isolated home and jj's identity, which unpushedShim gives the shim too.
func unpushedEnv(home string) []string {
	return append(fixtureenv.Isolated(home), "JJ_USER=tester", "JJ_EMAIL=tester@example.test")
}

func requireUnpushed(t *testing.T, home, ws string, env []string, request shimwire.ReadUnpushed, want shim.Unpushed) {
	t.Helper()
	p, record := unpushedShim(t, home, ws)
	got := readUnpushed(t, p, request)
	if !got.OK || got.Commits != want.Commits || got.WorkingCopyChanged != want.WorkingCopyChanged {
		t.Fatalf("the shim answered %#v, want %d unpushed commits and a working copy changed=%v", got, want.Commits, want.WorkingCopyChanged)
	}
	// The read a test's stand-in agent answers with is the shim's own.
	if direct, err := shim.ReadUnpushed(context.Background(), procgroup.NoReaper, ws, env, request); err != nil || direct != want {
		t.Fatalf("shim.ReadUnpushed = %#v, %v; want %#v", direct, err, want)
	}
	if calls := gitRecord(t, record); calls != "" {
		t.Fatalf("the read ran git, which it must not:\n%s", calls)
	}
}

// requireJJAndGit fails the test where jj or git is not on PATH, where newWorkFixture skips: a
// case of this test that skipped would read as one that held.
func requireJJAndGit(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"jj", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required: %v", tool, err)
		}
	}
}

// newUnpushedWorkFixture is newWorkFixture, failing where jj or git is not on PATH rather than
// skipping (requireJJAndGit).
func newUnpushedWorkFixture(t *testing.T) *workFixture {
	t.Helper()
	requireJJAndGit(t)
	return newWorkFixture(t)
}

func describedSideHead(f *workFixture, message string) string {
	f.t.Helper()
	f.jj(f.ws, "describe", "-R", f.ws, "-m", message)
	return f.sideHead()
}

// fetchLeftHead is a commit described with message that the pod's clone holds only because a
// fetch left it: a second clone pushes it on a branch of its own, the pod's clone fetches it, the
// second clone deletes the branch on the remote, and the pod's clone fetches again. Legion's clones
// keep the commit the deleted branch left, visible and with no bookmark, as they keep the one a
// moved branch leaves (case 9 of TestWorkspaceWorkReadsTheIssuePodLayout).
func fetchLeftHead(f *workFixture, message string) string {
	f.t.Helper()
	other := filepath.Join(f.root, "other")
	f.git(f.root, "clone", "--quiet", f.remote, other)
	f.git(other, "checkout", "--quiet", "-b", "feature")
	f.writeIn(other, "foreign.txt")
	f.git(other, "add", "-A")
	f.git(other, "commit", "--quiet", "-m", message)
	foreign := f.git(other, "rev-parse", "HEAD")
	f.git(other, "push", "--quiet", "origin", "feature")
	f.jj(f.clone, "git", "fetch", "-R", f.clone)
	f.git(other, "push", "--quiet", "--delete", "origin", "feature")
	f.jj(f.clone, "git", "fetch", "-R", f.clone)
	return foreign
}

func (f *unpushedWorkspace) write(path, content string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *unpushedWorkspace) run(dir string, args ...string) string {
	f.t.Helper()
	return fixturegit.Runner{TB: f.t, Env: f.env}.Run(dir, args...)
}

func readUnpushed(t *testing.T, p *peer, request shimwire.ReadUnpushed) shimwire.ReadUnpushedResult {
	t.Helper()
	p.send(t, request)
	got, line := shimAnswer[shimwire.ReadUnpushedResult](t, p, request.ID)
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	members, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(members, line) {
		t.Fatalf("the shim answered\n%s\nwhich carries more than the frame's members\n%s", line, members)
	}
	return got
}

// shimAnswer is the shim's next answer of type T, to the request id, and the line it came on. The
// answer runs jj or git over a real workspace, which in a loaded pod can take longer than the
// shared wait peer.next reads a frame within, so this waits for minutes.
func shimAnswer[T shimwire.Frame](t *testing.T, p *peer, id string) (T, []byte) {
	t.Helper()
	if err := p.conn.SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		t.Fatalf("set a read deadline: %v", err)
	}
	for {
		line, err := p.r.ReadLine()
		if err != nil {
			var none T
			t.Fatalf("read the shim's answer to %s: %v", id, err)
			return none, nil
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode a frame from the shim: %v", err)
		}
		if answer, ok := frame.(T); ok {
			return answer, bytes.Clone(line)
		}
	}
}

// recordingGit puts first on the test process's PATH a git that writes each command it is given
// to the record it answers, then runs the git that was first before it. Any git the read starts,
// itself or through the jj it runs, is found on that PATH, so the record holds every git the read
// starts.
func recordingGit(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "git-record")
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{record, real} {
		if strings.Contains(path, "'") {
			t.Fatalf("%s cannot be quoted in the recording git", path)
		}
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >>'" + record + "'\nexec '" + real + "' \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatalf("write the recording git: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return record
}

func gitRecord(t *testing.T, record string) string {
	t.Helper()
	body, err := os.ReadFile(record)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the git record: %v", err)
	}
	return string(body)
}

func TestTheReleaseShimLeavesOutRecordedSquashMergedHeads(t *testing.T) {
	f := newUnpushedWorkFixture(t)
	f.write("squashed.txt")
	f.jj(f.ws, "commit", "-R", f.ws, "-m", "the pull request's change\n\nDispatch: "+workIssue)
	merged := f.commit("@-")
	f.jj(f.ws, "bookmark", "set", "-R", f.ws, "legion/"+workIssue, "-r", "@-")
	f.jj(f.ws, "git", "push", "-R", f.ws, "--bookmark", "legion/"+workIssue)
	origin := "--git-dir=" + f.remote
	squash := f.git(f.root, origin, "commit-tree", merged+"^{tree}", "-p", "main", "-m", "Squashed feature")
	f.git(f.root, origin, "update-ref", "refs/heads/main", squash)
	f.git(f.root, origin, "update-ref", "-d", "refs/heads/legion/"+workIssue)
	f.jj(f.clone, "git", "fetch", "-R", f.clone)

	p, git := unpushedShim(t, f.home, f.ws)
	read := func(t *testing.T, named, pullRequestMerged bool, want int) {
		t.Helper()
		fields := ""
		if named {
			fields = `,"mergedHeads":["` + merged + `"]`
		}
		p.sendLine(t, `{"type":"read-unpushed","id":"squashed","issue":"`+workIssue+`","timeoutMs":120000,"merged":`+strconv.FormatBool(pullRequestMerged)+fields+`}`)
		got, _ := shimAnswer[shimwire.ReadUnpushedResult](t, p, "squashed")
		if err := got.Validate(); err != nil {
			t.Fatal(err)
		}
		if !got.OK || got.Commits != want || got.WorkingCopyChanged {
			t.Fatalf("read named=%t, merged=%t: %+v, want %d commits and a clean working copy", named, pullRequestMerged, got, want)
		}
	}
	if got := f.commit("@-"); got != merged {
		t.Fatalf("empty working copy is not based on the squash-merged head: %s", got)
	}
	t.Run("without registered heads the old commit is visible", func(t *testing.T) { read(t, false, true, 1) })
	t.Run("recorded head under the empty working copy", func(t *testing.T) { read(t, true, true, 0) })
	t.Run("recorded heads also exclude the attribution union", func(t *testing.T) { read(t, true, false, 0) })

	empty := f.commit("@")
	f.jj(f.ws, "new", "-R", f.ws, "main@origin")
	if f.jjRead("visible() & commit_id("+empty+")") != "" {
		f.jj(f.ws, "abandon", "-R", f.ws, "commit_id("+empty+")")
	}
	f.requireVisibleHead(merged, "original squash-merged side head")
	t.Run("without registered heads the old side head counts", func(t *testing.T) { read(t, false, true, 1) })
	t.Run("recorded clone-made side head", func(t *testing.T) { read(t, true, true, 0) })

	f.jj(f.ws, "new", "-R", f.ws, merged)
	f.write("new-after-merge.txt")
	f.jj(f.ws, "describe", "-R", f.ws, "-m", "new unpublished work")
	newHead := f.commit("@")
	f.jj(f.ws, "new", "-R", f.ws, "main@origin")
	f.requireVisibleHead(newHead, "new side head above the squash-merged head")
	t.Run("new work above an excluded head still counts", func(t *testing.T) { read(t, true, true, 1) })
	if calls := gitRecord(t, git); calls != "" {
		t.Fatalf("the release read ran git:\n%s", calls)
	}
}

func TestReadUnpushedAtTheSessionBound(t *testing.T) {
	f := newUnpushedWorkFixture(t)
	sessions := make([]string, 256)
	for i := range sessions {
		prefix := strconv.Itoa(i)
		sessions[i] = prefix + strings.Repeat(".", 128-len(prefix))
	}
	last := len(sessions) - 1
	wrong := sessions[last]
	exact := wrong[:len(wrong)-1] + "X"
	head := fetchLeftHead(f, "unpublished work\n\nOmp-Session: "+exact)
	f.requireVisibleHead(head, "the attributed fetched head after branch deletion")

	t.Run("last name missing", func(t *testing.T) {
		request := shimwire.ReadUnpushed{ID: "missing", Issue: workIssue, Sessions: sessions[:last], TimeoutMs: 120_000}
		requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{})
	})
	t.Run("a dot is not a wildcard", func(t *testing.T) {
		request := shimwire.ReadUnpushed{ID: "wrong", Issue: workIssue, Sessions: sessions, TimeoutMs: 120_000}
		requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{})
	})
	sessions[last] = exact
	t.Run("the exact last name counts", func(t *testing.T) {
		request := shimwire.ReadUnpushed{ID: "exact", Issue: workIssue, Sessions: sessions, TimeoutMs: 120_000}
		requireUnpushed(t, f.home, f.ws, unpushedEnv(f.home), request, shim.Unpushed{Commits: 1})
	})
	t.Run("one name over the bound is refused", func(t *testing.T) {
		p, _ := unpushedShim(t, f.home, f.ws)
		request := shimwire.ReadUnpushed{ID: "over", Issue: workIssue, Sessions: append(sessions, "extra"), TimeoutMs: 120_000}
		line, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		p.sendLine(t, string(line))
		got, _ := shimAnswer[shimwire.ReadUnpushedResult](t, p, request.ID)
		if err := got.Validate(); err != nil {
			t.Fatal(err)
		}
		if got.OK || !strings.Contains(got.Error, "names 257 sessions, limit 256") {
			t.Fatalf("the shim answered %+v, want a 257-name refusal", got)
		}
	})
}
