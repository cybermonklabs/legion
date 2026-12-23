package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyIssue = "DEMO-1"

// issueCopy provisions DEMO-1's workspace on v, as an issue pod's workspace-init does, and gives
// the volume's environment what a role of the issue holds instead: LEGION_WORKSPACE naming that
// workspace, and no provisioning credential. The clone's origin becomes the volume's remote, which
// the role's own git fetches from, and a git first on the role's PATH allows the file transport by
// which that remote is reached (allowFileTransport).
func (v *issueVolume) issueCopy(t *testing.T) string {
	t.Helper()
	v.provisionEnv()
	v.provisioned(t, workingCopyIssue)
	delete(v.env, provisionTokenFileEnv)
	v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "remote", "set-url", "origin", v.env["WINIT_REMOTE"])
	v.allowFileTransport(t)
	ws := v.workspace(workingCopyIssue)
	v.env["LEGION_WORKSPACE"] = ws
	return ws
}

// allowFileTransport puts a git first on the role's PATH that allows the file transport too, by
// which the volume's remote is reached: a task copy's fetch runs under provisioning's runner, which
// allows git the https transport alone (GIT_ALLOW_PROTOCOL), the one a pod's origin is reached by.
func (v *issueVolume) allowFileTransport(t *testing.T) {
	t.Helper()
	roleBin := t.TempDir()
	allowFile := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\" exec \"$WINIT_REAL_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(roleBin, "git"), []byte(allowFile), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = roleBin + string(filepath.ListSeparator) + v.env["PATH"]
}

// remoteCommit is the commit ref names in the volume's remote.
func (v *issueVolume) remoteCommit(t *testing.T, ref string) string {
	t.Helper()
	return v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "rev-parse", ref)
}

// commitAt is the commit rev names in the working copy dir, read without a snapshot, so the read
// changes nothing it reads.
func (v *issueVolume) commitAt(t *testing.T, dir, rev string) string {
	t.Helper()
	return v.jj(t, "log", "-r", rev, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", dir)
}

// lastOperation is the newest operation of the repository whose working copy dir is: a command
// that changed nothing jj records leaves it as it was.
func (v *issueVolume) lastOperation(t *testing.T, dir string) string {
	t.Helper()
	return v.jj(t, "op", "log", "--no-graph", "--limit", "1", "-T", "id", "--ignore-working-copy", "-R", dir)
}

// workingCopy runs `legion working-copy args…` inside this test process with the volume's
// environment, as a role of the issue runs it.
func (v *issueVolume) workingCopy(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = runIn(context.Background(), append([]string{"legion", "working-copy"}, args...), &out, &errs, v.process())
	return code, out.String(), errs.String()
}

// taskVolume is a volume whose remote holds DEMO-1's task branch legion/DEMO-1.a, a commit adding
// task.txt over main, and DEMO-1's provisioned workspace, which a role of the issue runs in. It
// answers the volume, the issue's workspace, the task's branch, the directory of the task's
// working copy beside the workspace and the branch's head on origin.
func taskVolume(t *testing.T) (v *issueVolume, ws, branch, task, head string) {
	t.Helper()
	v = newIssueVolume(t).withRemote(t, "main")
	branch = "legion/" + workingCopyIssue + ".a"
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/"+branch, "task.txt", "the task\n")
	head = v.remoteCommit(t, "refs/heads/"+branch)
	ws = v.issueCopy(t)
	task = filepath.Join(filepath.Dir(ws), strings.ToLower(workingCopyIssue)+".a")
	return v, ws, branch, task, head
}

// A task on a branch of its own offers `legion working-copy --branch legion/<KEY>.<part>`, which
// the role runs in its own turn: it makes the task's working copy beside the issue's workspace,
// where every role of the task works, on the branch as origin has it, and prints its directory
// alone. A second run, the task's next role's, finds the copy whole, changes nothing jj records
// and prints the same directory. Outside an issue pod (no shimwire.WarmCodegraphEnv) it starts no
// CodeGraph build.
func TestWorkingCopyMakesATaskCopyAndAgainChangesNothing(t *testing.T) {
	t.Parallel()
	v, ws, branch, task, head := taskVolume(t)

	run := func(round int) {
		t.Helper()
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" {
			t.Fatalf("legion working-copy run %d = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s alone", round, code, stdout, stderr, task)
		}
	}

	run(1)
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v; want the branch's file", body, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "task.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the issue's workspace holds task.txt (%v), want the task's file in the task's working copy alone", err)
	}
	operation, at := v.lastOperation(t, task), v.commitAt(t, task, "@")

	run(2)
	if again, atAgain := v.lastOperation(t, task), v.commitAt(t, task, "@"); again != operation || atAgain != at {
		t.Fatalf("the second run moved the repository from operation %s to %s and the working copy from %s to %s, want neither moved", operation, again, at, atAgain)
	}
	if calls := v.codegraphCalls(t); calls != nil {
		t.Fatalf("outside an issue pod the command ran codegraph %q, want none", calls)
	}
}

// Every role of a task runs the task's `legion working-copy --branch legion/<KEY>.<part>` in its
// own turn, and each is given the one working copy of the task, a workspace of the issue's shared
// clone: the tester and the reviewer reuse the copy the implementer made, and an edit the
// implementer left in it, unpushed and not yet recorded by any jj command, is there for them after
// their runs, as it was written.
func TestEveryRoleOfATaskReusesItsOneWorkingCopy(t *testing.T) {
	t.Parallel()
	v, _, branch, task, _ := taskVolume(t)
	const edit, written = "implemented.txt", "the implementer's edit\n"

	for _, role := range []string{"implementer", "tester", "reviewer"} {
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" || stderr != "" {
			t.Fatalf("the %s's legion working-copy = exit %d, stdout %q, stderr %q; want exit 0 and the task's one working copy %s", role, code, stdout, stderr, task)
		}
		if role == "implementer" {
			if err := os.WriteFile(filepath.Join(task, edit), []byte(written), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if body, err := os.ReadFile(filepath.Join(task, edit)); err != nil || string(body) != written {
			t.Fatalf("after the %s's run the implementer's edit reads %q, %v; want it as the implementer left it", role, body, err)
		}
	}
	if common, want := v.git(t, "-C", task, "rev-parse", "--path-format=absolute", "--git-common-dir"), filepath.Join(v.clone(), ".git"); common != want {
		t.Fatalf("the task's working copy %s keeps its objects in %s, want the shared clone's %s", task, common, want)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v; want the task branch's file", body, err)
	}
}

// A task's working copy registered in the shared clone with no file and no checkout marker (its
// workspace added with no sparse pattern, `jj workspace add --sparse-patterns empty`, as
// workspace.ProvisionTask adds one before its checkout, by a release that wrote no marker or by
// hand, and its checkout never run) is checked out where it stands by the task's `legion
// working-copy --branch legion/<KEY>.<part>`: its files are there, it stands on the branch's head,
// and its working-copy commit is the one it was registered with, not one of a workspace added
// again. A second run finds it whole and changes nothing jj records. A copy that carries the marker
// is reset and added again instead, which internal/workspace's
// TestProvisionTaskRemovesItsCheckoutMarkerAndRecoversAnUnfinishedCheckout holds.
//
// The fault it catches: a ProvisionTask that checks out only a copy it added or one it found
// marked (prepareCheckoutMarker answering `marked` rather than true for an existing copy with no
// pattern, or finishCheckout run under `!exists` rather than `unfinished`) leaves the copy with
// no file, and the first run's read of task.txt fails.
func TestWorkingCopyChecksOutATaskCopyWhoseCheckoutDidNotRun(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	clone := v.clone()
	v.jj(t, "git", "fetch", "--branch", branch, "--ignore-working-copy", "-R", clone)
	v.jj(t, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", clone)
	v.jj(t, "workspace", "add", task, "--name", filepath.Base(task), "--revision", head, "--sparse-patterns", "empty", "-R", clone)
	if _, err := os.Stat(filepath.Join(task, "task.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the registered working copy %s holds task.txt before any run (%v), want no file: the test's own premise", task, err)
	}
	if marked, err := workspace.HasCheckoutMarker(task); err != nil || marked {
		t.Fatalf("the registered working copy %s carries a checkout marker (%t, %v), want none: the test's own premise", task, marked, err)
	}
	registered := v.commitAt(t, task, "@")

	run := func(round int) {
		t.Helper()
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" {
			t.Fatalf("legion working-copy run %d = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s alone", round, code, stdout, stderr, task)
		}
	}

	run(1)
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v after the run; want the branch's file, its checkout finished", body, err)
	}
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
	if at := v.commitAt(t, task, "@"); at != registered {
		t.Fatalf("the task's working copy is commit %s after the run, want %s, the one it was registered with: a copy with no marker is checked out where it stands, not added again", at, registered)
	}
	operation := v.lastOperation(t, task)

	run(2)
	if again, at := v.lastOperation(t, task), v.commitAt(t, task, "@"); again != operation || at != registered {
		t.Fatalf("the second run moved the repository from operation %s to %s and the working copy from %s to %s, want neither moved", operation, again, registered, at)
	}
}

// In an issue pod the role's shim builds its workspace's CodeGraph index and says so in the
// agent's environment, LEGION_WARM_CODEGRAPH=1 (shimwire.WarmCodegraphEnv); there the command
// starts the same build of the task's working copy it makes, detached (`legion worker-shim host
// warm-codegraph-pod-run`), with its log in the role's TMPDIR, and prints the directory without
// waiting for it.
//
// The command runs as the built `legion`: the build it starts runs the binary it runs in, which
// inside this test process would be the test binary.
func TestWorkingCopyInAPodStartsTheTaskCopysCodegraphBuild(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v, ws, branch, task, _ := taskVolume(t)

	cmd := exec.CommandContext(testwait.Context(t), legion, "working-copy", "--branch", branch)
	cmd.Dir = ws
	cmd.Env = append(v.process().environ, "LEGION_WARM_CODEGRAPH=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stdout.String() != task+"\n" {
		t.Fatalf("legion working-copy in a pod = %v, stdout %q, stderr %q; want exit 0 and the task's working copy %s", err, stdout.String(), stderr.String(), task)
	}
	v.awaitCodegraphBuild(t, task, 1)
	if calls := v.codegraphCalls(t); !slices.Contains(calls, "init") {
		t.Fatalf("the CodeGraph build ran codegraph %q, want its init of the new working copy", calls)
	}
}

// awaitCodegraphBuild waits for the round-th detached CodeGraph build of the working copy dir to
// end: its line in the log the build keeps in the role's TMPDIR, and its lease released, after
// which the build writes nothing more in the working copy.
func (v *issueVolume) awaitCodegraphBuild(t *testing.T, dir string, round int) {
	t.Helper()
	log := filepath.Join(v.tmp, "codegraph-warm-"+filepath.Base(dir)+".log")
	lease := filepath.Join(dir, ".codegraph", "legion-warm.lock")
	testwait.Eventually(t, fmt.Sprintf("the CodeGraph build %d of %s to end (%s)", round, dir, log), func() bool {
		body, _ := os.ReadFile(log)
		_, err := os.Stat(lease)
		return strings.Count(string(body), dir+" built the index") >= round && errors.Is(err, os.ErrNotExist)
	})
}

// `legion working-copy --branch legion/<KEY>` names the issue's own branch, whose working copy is
// the issue's workspace: it prints that directory and changes nothing.
func TestWorkingCopyOfTheIssuesOwnBranchIsTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", "refs/heads/legion/"+workingCopyIssue, "refs/heads/main")
	ws := v.issueCopy(t)
	operation := v.lastOperation(t, ws)

	code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue)
	if code != 0 || stdout != ws+"\n" || stderr != "" {
		t.Fatalf("legion working-copy --branch legion/%s = exit %d, stdout %q, stderr %q; want exit 0 and the issue's workspace %s", workingCopyIssue, code, stdout, stderr, ws)
	}
	if again := v.lastOperation(t, ws); again != operation {
		t.Fatalf("the command moved the repository from operation %s to %s, want it left as it was", operation, again)
	}
}

// mergedIssue is DEMO-1's workspace, provisioned at the pull request head that adds change.txt,
// and the remote after that pull request was squash-merged into main and the branch was made again
// at main for the issue's next change: the workspace's bookmark on origin moved by the merge. It
// answers the volume, the workspace and the pull request's head.
func mergedIssue(t *testing.T) (v *issueVolume, ws, head string) {
	t.Helper()
	v = newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/legion/"+workingCopyIssue, "change.txt", "the change\n")
	head = v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)
	ws = v.issueCopy(t)
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the provisioned workspace stands on %s, want the branch's head %s", parent, head)
	}
	squash := v.git(t, "--git-dir="+remote, "commit-tree", head+"^{tree}", "-p", "refs/heads/main", "-m", "the change (#1)")
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/main", squash)
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/legion/"+workingCopyIssue, squash)
	return v, ws, head
}

// useRefCreateEndpoint directs git to the fixture repository while making the command's
// GitHub ref-create call use the fixture's GitHub CLI. Only a create of an absent ref can
// succeed through this endpoint.
func (v *issueVolume) useRefCreateEndpoint(t *testing.T) {
	t.Helper()
	const url = "https://github.com/acme/widgets.git"
	remote := v.env["WINIT_REMOTE"]
	gitDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
	v.git(t, gitDir, "config", "url."+remote+".insteadOf", url)
	v.git(t, gitDir, "config", "remote.origin.url", url)
	bin := t.TempDir()
	gh := `#!/bin/sh
set -eu
test "$1" = api
shift
ref= sha= method= api=
while test "$#" -gt 0; do
	case "$1" in
		-X|--method) method=$2; shift ;;
		-f|-F|--raw-field|--field) case "$2" in
			ref=*) ref=${2#ref=} ;;
			sha=*) sha=${2#sha=} ;;
			*) exit 4 ;;
		esac; shift ;;
		repos/acme/widgets/git/refs) api=$1 ;;
		*) exit 4 ;;
	esac
	shift
done
test "$method" = POST
test -n "$api" && test -n "$ref" && test -n "$sha"
if test -n "${WINIT_REF_CREATE_RACE-}"; then
	"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$ref" "$WINIT_REF_CREATE_RACE" ""
fi
if test -n "${WINIT_REF_CREATE_ERROR-}"; then
	printf 'gh: %s (HTTP 422)\n' "$WINIT_REF_CREATE_ERROR" >&2
	exit 1
fi
"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$ref" "$sha" ""
printf '{"ref":"%s","object":{"sha":"%s"}}\n' "$ref" "$sha"
`
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = bin + string(filepath.ListSeparator) + v.env["PATH"]
}

func TestWorkingCopyMovesOriginAndTheWorkspaceAfterASquash(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"deleted branch", "kept branch", "ancestor of the merged head"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v, ws, before := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			gitDir := "--git-dir=" + v.env["WINIT_REMOTE"]
			want := v.remoteCommit(t, "refs/heads/main")
			switch name {
			case "deleted branch":
				v.git(t, gitDir, "update-ref", "-d", ref)
			case "kept branch":
				v.git(t, gitDir, "update-ref", ref, before)
			case "ancestor of the merged head":
				v.git(t, gitDir, "update-ref", ref, before+"^")
			}
			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", before)
			if code != 0 || stdout != ws+"\n" {
				t.Fatalf("working-copy after squash: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
			}
			if got := v.remoteCommit(t, ref); got != want {
				t.Errorf("origin %s = %s; want squash commit %s", branch, got, want)
			}
			if got := v.commitAt(t, ws, "@-"); got != want {
				t.Errorf("workspace parent = %s; want squash commit %s", got, want)
			}
		})
	}
}

func TestWorkingCopyFallsBackWhenTheMergeBaseBranchDisappears(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantRef string
	}{
		{"recorded default takes precedence over live HEAD", "refs/heads/main"},
		{"live HEAD when recorded default is gone", "refs/heads/release"},
		{"live HEAD when no default was recorded", "refs/heads/release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			remote := v.env["WINIT_REMOTE"]
			gitDir := "--git-dir=" + remote
			cloneDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
			v.git(t, cloneDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/release", "release.txt", "the live default\n")
			v.git(t, gitDir, "symbolic-ref", "HEAD", "refs/heads/release")
			switch tc.name {
			case "live HEAD when recorded default is gone":
				v.git(t, gitDir, "update-ref", "-d", "refs/heads/main")
				v.git(t, gitDir, "update-ref", "-d", ref)
			case "live HEAD when no default was recorded":
				v.git(t, cloneDir, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
				v.git(t, gitDir, "update-ref", ref, head)
			default:
				v.git(t, gitDir, "update-ref", ref, head)
			}
			want := v.remoteCommit(t, tc.wantRef)

			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "deleted-merge-base", "--merged-head", head)
			if code != 0 || stdout != ws+"\n" {
				t.Fatalf("working-copy with a deleted merge base: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
			}
			if got := v.remoteCommit(t, ref); got != want {
				t.Errorf("origin %s = %s; want fallback %s at %s", branch, got, tc.wantRef, want)
			}
			if got := v.commitAt(t, ws, "@-"); got != want {
				t.Errorf("workspace parent = %s; want fallback %s at %s", got, tc.wantRef, want)
			}
		})
	}
}

func TestWorkingCopyRefusesToMoveABranchOnAnUnrecognizedOrigin(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", ref, head)

	// issueCopy has replaced origin with a different repository (a bare repo at a
	// local path). It has the right branch and tip but is not the issue's origin.
	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	if got := v.remoteCommit(t, ref); got != head {
		t.Errorf("unrecognized origin's %s moved from %s to %s", branch, head, got)
	}
	if got := v.commitAt(t, ws, "@-"); got != head {
		t.Errorf("workspace parent = %s; want it left at %s", got, head)
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "origin does not name the GitHub repository acme/widgets") {
		t.Fatalf("working-copy on an unrecognized origin: exit %d, stdout %q, stderr %q; want a repository refusal", code, stdout, stderr)
	}
}

func TestWorkingCopyConfirmsARefCreateRaceBeforeStarting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message  string
		created, start bool
	}{
		{"concurrent ref exists", "Reference already exists", true, true},
		{"reported ref is absent", "Reference already exists", false, false},
		{"422 for a different reason", "Reference does not point to a valid object", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			remote := v.env["WINIT_REMOTE"]
			gitDir := "--git-dir=" + remote
			v.git(t, gitDir, "update-ref", "-d", ref)
			v.commitAddingAFile(t, remote, head, "refs/heads/racing-create", "racing.txt", "someone else's work\n")
			later := v.remoteCommit(t, "refs/heads/racing-create")
			v.env["WINIT_REF_CREATE_ERROR"] = tc.message
			if tc.created {
				v.env["WINIT_REF_CREATE_RACE"] = later
			}

			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
			if tc.created {
				if got := v.remoteCommit(t, ref); got != later {
					t.Errorf("concurrent ref = %s; want its creator's commit %s", got, later)
				}
			} else if got := v.git(t, gitDir, "for-each-ref", "--format=%(objectname)", ref); got != "" {
				t.Errorf("origin %s = %s; want no ref", branch, got)
			}
			if tc.start {
				if code != 0 || stdout != ws+"\n" {
					t.Fatalf("working-copy after a concurrent create: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
				}
				if got := v.commitAt(t, ws, "@-"); got != later {
					t.Errorf("workspace parent = %s; want the concurrent ref's commit %s", got, later)
				}
			} else {
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.message) {
					t.Fatalf("working-copy after a failed create: exit %d, stdout %q, stderr %q; want the create error %q", code, stdout, stderr, tc.message)
				}
				if got := v.commitAt(t, ws, "@-"); got != head {
					t.Errorf("workspace parent = %s; want it left at %s", got, head)
				}
			}
		})
	}
}

func TestWorkingCopyCreatesMissingBranchesAtTheRequestedStart(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"legion/" + workingCopyIssue, "legion/" + workingCopyIssue + ".a"} {
		for _, from := range []bool{false, true} {
			name := branch + "/default"
			if from {
				name = branch + "/from"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				v := newIssueVolume(t).withRemote(t, "main")
				remote := v.env["WINIT_REMOTE"]
				ws := v.issueCopy(t)
				v.useRefCreateEndpoint(t)
				v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/release", "release.txt", "the new default\n")
				v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/input", "input.txt", "the task input\n")
				v.git(t, "--git-dir="+remote, "symbolic-ref", "HEAD", "refs/heads/release")
				want := v.remoteCommit(t, "refs/heads/release")
				other := v.remoteCommit(t, "refs/heads/input")
				args := []string{"--branch", branch}
				if from {
					want, other = other, want
					args = append(args, "--from", want)
				}
				dir := ws
				if strings.HasSuffix(branch, ".a") {
					dir = filepath.Join(filepath.Dir(ws), strings.ToLower(workingCopyIssue)+".a")
				}
				assertStart := func(args ...string) {
					t.Helper()
					code, stdout, stderr := v.workingCopy(args...)
					if code != 0 || stdout != dir+"\n" {
						t.Fatalf("working-copy %q: exit %d, stdout %q, stderr %q; want %s", args, code, stdout, stderr, dir)
					}
					if got := v.remoteCommit(t, "refs/heads/"+branch); got != want {
						t.Errorf("origin %s = %s; want %s", branch, got, want)
					}
					if got := v.commitAt(t, dir, "@-"); got != want {
						t.Errorf("working-copy parent = %s; want %s", got, want)
					}
				}
				assertStart(args...)
				assertStart("--branch", branch, "--from", other)
			})
		}
	}
}

func TestWorkingCopyKeepsLaterWorkAfterASquash(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	v.useRefCreateEndpoint(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], head, ref, "later.txt", "work after the merged head\n")
	later := v.remoteCommit(t, ref)

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	if code != 0 || stdout != ws+"\n" {
		t.Fatalf("working-copy after later work: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
	}
	if got := v.remoteCommit(t, ref); got != later {
		t.Errorf("origin %s = %s; want later work %s", branch, got, later)
	}
	if got := v.commitAt(t, ws, "@-"); got != later {
		t.Errorf("workspace parent = %s; want later work %s", got, later)
	}
}

func TestWorkingCopyDoesNotOverwriteAPushAfterItReadsTheBranch(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	v.useRefCreateEndpoint(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	remote := v.env["WINIT_REMOTE"]
	v.git(t, "--git-dir="+remote, "update-ref", ref, head)
	v.commitAddingAFile(t, remote, head, "refs/heads/racing-push", "racing.txt", "work pushed meanwhile\n")
	later := v.remoteCommit(t, "refs/heads/racing-push")
	squash := v.remoteCommit(t, "refs/heads/main")
	bin := t.TempDir()
	witness := filepath.Join(t.TempDir(), "racing-head")
	script := `#!/bin/sh
set -eu
if [ "$2" = push ]; then
	"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$WINIT_RACE_REF" "$WINIT_RACE_HEAD"
	printf '%s\n' "$WINIT_RACE_HEAD" > "$WINIT_RACE_WITNESS"
fi
GIT_ALLOW_PROTOCOL="${GIT_ALLOW_PROTOCOL-}:file" exec "$WINIT_REAL_GIT" "$@"
`
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = bin + string(filepath.ListSeparator) + v.env["PATH"]
	v.env["WINIT_RACE_REF"] = ref
	v.env["WINIT_RACE_HEAD"] = later
	v.env["WINIT_RACE_WITNESS"] = witness

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	injected, err := os.ReadFile(witness)
	if err != nil || strings.TrimSpace(string(injected)) != later {
		t.Fatalf("fixture did not push the racing head %s: witness %q, error %v", later, injected, err)
	}
	if got := v.remoteCommit(t, ref); got != later {
		if got == squash {
			t.Errorf("origin %s overwrote the racing push with the squash commit %s", branch, got)
		} else {
			t.Errorf("origin %s = %s; want the push that raced the lease, %s", branch, got, later)
		}
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "stale info") {
		t.Fatalf("working-copy raced a push: exit %d, stdout %q, stderr %q; want a stale lease refusal", code, stdout, stderr)
	}
	if got := v.commitAt(t, ws, "@-"); got != head {
		t.Errorf("workspace parent = %s after the refused push; want %s", got, head)
	}
}

// A next change's task names `legion working-copy --branch legion/<KEY> --base <base>
// --merged-head <head>`, which the role runs in its own turn: run in the issue's workspace, which
// stands on the head before the merge moved the branch on origin, it starts that workspace on the
// branch's new head (workspace.StartAtBranch), prints the workspace's directory, and says the move
// on stderr. The daemon moves nothing.
//
// Where origin's base holds a commit the branch does not, one merged into the base after the pull
// request, stderr says so after the move, naming the base and the branch, so the role merges the
// base before it starts (StartedAt.BehindBase); where the base is level with the branch, as the
// squash merge alone leaves it, stderr says the move and nothing more. The faults they catch:
// startWorkingCopy dropping its BehindBase line, or StartAtBranch fetching the branch alone and so
// reading the base where provisioning left it, fails the row with the base ahead; the line printed
// whatever BehindBase holds, or StartAtBranch's read of the base dropping its `~ ::<head>`, fails
// the row with the base level.
func TestWorkingCopyStartsTheIssuesWorkspaceAtItsBranchAfterAMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ahead bool
	}{
		{name: "the base level with the branch"},
		{name: "the base ahead of the branch", ahead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			from := v.commitAt(t, ws, "@")
			merged := v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)
			moved := fmt.Sprintf("The working copy %s moved from commit %s to %s, the head of legion/%s after the merge.\n", ws, from, merged, workingCopyIssue)
			behind := fmt.Sprintf("Branch main on origin holds commits that legion/%s does not hold. Merge main into legion/%s before you start this task.\n", workingCopyIssue, workingCopyIssue)
			if tc.ahead {
				v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/main", "later.txt", "merged after the change\n")
			}

			code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue, "--base", "main", "--merged-head", head)
			if code != 0 || stdout != ws+"\n" || !strings.Contains(stderr, moved) || strings.Contains(stderr, behind) != tc.ahead {
				t.Fatalf("legion working-copy = exit %d, stdout %q, stderr %q; want exit 0, the workspace %s, %q on stderr, and %q there only where the base is ahead (%t)",
					code, stdout, stderr, ws, moved, behind, tc.ahead)
			}
			if parent := v.commitAt(t, ws, "@-"); parent != merged {
				t.Fatalf("the workspace stands on %s after the start, want the merged branch's head %s", parent, merged)
			}
		})
	}
}

// Work in the issue's workspace that no bookmark holds would be lost once a move left it behind, so
// the start refuses, naming that work and the jj command that saves it, and moves nothing.
func TestWorkingCopyRefusesToLeaveWorkBehind(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", ref, head)
	left := filepath.Join(ws, "left.txt")
	if err := os.WriteFile(left, []byte("work no bookmark holds\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	work := v.commitAt(t, ws, "@")
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") ||
		!strings.Contains(stderr, work) || !strings.Contains(stderr, "bookmark create") {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s and the jj command that saves it", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if got := v.remoteCommit(t, ref); got != head {
		t.Fatalf("the refused start moved origin %s to %s, want it left on %s", branch, got, head)
	}
	if body, err := os.ReadFile(left); err != nil || string(body) != "work no bookmark holds\n" {
		t.Fatalf("the work left behind reads %q, %v after the refusal, want it as it was written", body, err)
	}
}

// The way out the refusal names works: a role whose workspace holds work no bookmark holds runs
// the next change's start, which refuses and leaves the work where it was; it then runs the
// `jj bookmark create` the refusal printed, as printed but for the name it chooses in place of
// `<name>`, in its workspace with its own environment; and it runs the same start again, which
// exits 0 and stands the workspace on the branch's head after the merge. The bookmark holds the
// work: the file reads as it was written, and its commit's parent is the head the workspace stood
// on before. A third run changes neither.
//
// The fault it catches is a refusal whose command does not save the work: a bookmark on another
// revision (`-r @-` in place of `-r @`) leaves the work unheld, so the second start refuses
// again; a command that runs in another repository, or names no bookmark, leaves the work unheld
// too, or reads back no left.txt at the saved revision.
func TestWorkingCopyStartsOnceTheRefusalsBookmarkSavesTheWork(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	const written, name = "work no bookmark holds\n", "saved_work"
	if err := os.WriteFile(filepath.Join(ws, "left.txt"), []byte(written), 0o644); err != nil {
		t.Fatal(err)
	}
	start := []string{"--branch", "legion/" + workingCopyIssue, "--base", "main", "--merged-head", head}
	merged := v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)

	code, stdout, stderr := v.workingCopy(start...)
	work := v.commitAt(t, ws, "@")
	if code != 1 || stdout != "" || !strings.Contains(stderr, work) {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if body, err := os.ReadFile(filepath.Join(ws, "left.txt")); err != nil || string(body) != written {
		t.Fatalf("the work left behind reads %q, %v after the refusal, want it as it was written", body, err)
	}
	_, rest, found := strings.Cut(stderr, "`jj bookmark create ")
	remedy, _, closed := strings.Cut(rest, "`")
	if !found || !closed || !strings.Contains(remedy, "'<name>'") {
		t.Fatalf("the refusal %q names no `jj bookmark create '<name>' …` to save the work", stderr)
	}
	save := fixturegit.Runner{TB: t, Env: v.process().environ}
	if out, err := save.Try(ws, "sh", "-c", "jj bookmark create "+strings.Replace(remedy, "'<name>'", name, 1)); err != nil {
		t.Fatalf("the refusal's command `jj bookmark create %s` with the name %s = %v (%s), want the work saved", remedy, name, err, out)
	}

	holds := func(round string) {
		t.Helper()
		if parent := v.commitAt(t, ws, "@-"); parent != merged {
			t.Fatalf("after the %s start the workspace stands on %s, want the branch's head after the merge, %s", round, parent, merged)
		}
		if saved := v.commitAt(t, ws, name); saved != work {
			t.Fatalf("after the %s start bookmark %s stands on %s, want the work %s", round, name, saved, work)
		}
		// root: names the file from the workspace's root: the helper runs in the volume's root,
		// outside the workspace, where a bare left.txt names no path of the repository.
		if body := v.runner(t).Out(v.root, v.realJJ, "file", "show", "-r", name, `root:"left.txt"`, "--ignore-working-copy", "-R", ws); body != written {
			t.Fatalf("after the %s start left.txt at bookmark %s reads %q, want %q as it was written", round, name, body, written)
		}
		if parent := v.commitAt(t, ws, name+"-"); parent != head {
			t.Fatalf("after the %s start the saved work's parent is %s, want %s, the head the workspace stood on", round, parent, head)
		}
	}
	for _, round := range []string{"second", "third"} {
		if code, stdout, stderr := v.workingCopy(start...); code != 0 || stdout != ws+"\n" {
			t.Fatalf("the %s legion working-copy, with the work saved = exit %d, stdout %q, stderr %q; want exit 0 and the workspace %s", round, code, stdout, stderr, ws)
		}
		holds(round)
	}
}

// Each call the command cannot act on is refused before any jj runs: no --branch, --base without
// --merged-head, --base with a task's branch, a branch of another issue, and a role with no
// LEGION_WORKSPACE. The first two are usage refusals.
func TestWorkingCopyRefusesWhatItCannotActOn(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name        string
		args        []string
		noWorkspace bool
		code        int
		says        string
	}{
		{name: "no --branch", args: []string{"--base", "main", "--merged-head", head}, code: 2, says: "--branch"},
		{name: "--base without --merged-head", args: []string{"--branch", "legion/" + workingCopyIssue, "--base", "main"}, code: 2, says: "--merged-head"},
		{name: "--from with --base", args: []string{"--branch", "legion/" + workingCopyIssue, "--from", head, "--base", "main", "--merged-head", head}, code: 2, says: "--from"},
		{name: "--base with a task's branch", args: []string{"--branch", "legion/" + workingCopyIssue + ".a", "--base", "main", "--merged-head", head}, code: 1,
			says: "use --branch legion/DEMO-1 with --base and --merged-head. To open task branch legion/DEMO-1.a, omit --base and --merged-head"},
		{name: "a branch of another issue", args: []string{"--branch", "legion/OTHER-2.a"}, code: 1, says: "legion/OTHER-2.a"},
		{name: "no LEGION_WORKSPACE", args: []string{"--branch", "legion/" + workingCopyIssue + ".a"}, noWorkspace: true, code: 1, says: "LEGION_WORKSPACE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t)
			if !tc.noWorkspace {
				v.env["LEGION_WORKSPACE"] = v.workspace(workingCopyIssue)
			}
			code, stdout, stderr := v.workingCopy(tc.args...)
			if code != tc.code || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") || !strings.Contains(stderr, tc.says) {
				t.Fatalf("legion working-copy %q = exit %d, stdout %q, stderr %q; want exit %d and a refusal naming %q", tc.args, code, stdout, stderr, tc.code, tc.says)
			}
			if calls := v.jjCalls(t); calls != nil {
				t.Fatalf("the refused call ran jj %q, want none", calls)
			}
		})
	}
}
