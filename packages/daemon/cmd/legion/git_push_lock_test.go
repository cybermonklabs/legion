package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const pushLockTestRef = "refs/heads/legion/work"

const pushLockStandIn = `log=$PUSH_LOCK_LOG
printf '%s\n' "$*" >> "$log"
[ "$1" = api ] && [ "$2" = --path ] || exit 96
if [ -n "${PUSH_LOCK_DOWN-}" ]; then
  echo 'dispatch: Dispatch did not answer' >&2
  exit 1
fi
case "$3" in
/api/v2/push-locks\?*ref=refs%2Fheads%2Flegion%2Fwork*repository=acme%2Fwidgets*)
  printf '{"locks":[{"repository":"acme/widgets","ref":"refs/heads/legion/work","issue":"ACME-1","task":"work","attempt":"fix-attempt","check":"build","source_attempt":"work-attempt","caller_holds":%s}]}\n' "$PUSH_LOCK_HOLDS" ;;
/api/v2/push-locks\?*) printf '{"locks":[]}\n' ;;
*) exit 95 ;;
esac
`

type pushLockFixture struct {
	t                          *testing.T
	git, legion, remote, repo  string
	log, standIns, podWrapper  string
	paneWrapper                string
	before, after, otherBefore string
}

func newPushLockFixture(t *testing.T) *pushLockFixture {
	t.Helper()
	f := &pushLockFixture{t: t, git: fixturegit.CompiledGit(t), legion: trailerLegion(t)}
	f.remote = filepath.Join(t.TempDir(), "acme", "widgets.git")
	f.gitRun("", "init", "--quiet", "--bare", f.remote)
	f.repo = trailerRepo(t, f.git)
	f.gitRun(f.repo, "commit", "--quiet", "--allow-empty", "-m", "base")
	f.gitRun(f.repo, "branch", "legion/work")
	f.gitRun(f.repo, "remote", "add", "origin", f.remote)
	f.gitRun(f.repo, "push", "--quiet", "origin", "main", "legion/work")
	f.before = f.remoteRef(pushLockTestRef)
	f.gitRun(f.repo, "checkout", "--quiet", "legion/work")
	f.gitRun(f.repo, "commit", "--quiet", "--allow-empty", "-m", "the checker's change")
	f.after = f.gitOut(f.repo, "rev-parse", "HEAD")
	f.gitRun(f.repo, "branch", "other")
	f.standIns = t.TempDir()
	f.log = filepath.Join(f.standIns, "dispatch-calls")
	writeTrailerScript(t, filepath.Join(f.standIns, "dispatch"), pushLockStandIn)
	pod := t.TempDir()
	f.podWrapper = filepath.Join(pod, "git")
	writeTrailerScript(t, f.podWrapper, "exec "+shellprefix.Literal(f.legion)+" git --real "+shellprefix.Literal(f.git)+" -- \"$@\"\n")
	f.paneWrapper = filepath.Join(trailerWrapperDir(t, f.legion), "git")
	return f
}

func (f *pushLockFixture) env(path string, set ...string) []string {
	return trailerEnv(f.t, path+":"+f.standIns+":"+trailerPath(f.git), append([]string{"PUSH_LOCK_LOG=" + f.log}, set...)...)
}

func (f *pushLockFixture) gitRun(dir string, args ...string) {
	f.t.Helper()
	if dir == "" {
		dir = f.t.TempDir()
	}
	if code, _, stderr := trailerRun(f.t, dir, trailerEnv(f.t, trailerPath(f.git)), "", f.git, args...); code != 0 {
		f.t.Fatalf("git %q = %d: %s", args, code, stderr)
	}
}

func (f *pushLockFixture) gitOut(dir string, args ...string) string {
	f.t.Helper()
	code, stdout, stderr := trailerRun(f.t, dir, trailerEnv(f.t, trailerPath(f.git)), "", f.git, args...)
	if code != 0 {
		f.t.Fatalf("git %q = %d: %s", args, code, stderr)
	}
	return strings.TrimSpace(stdout)
}

func (f *pushLockFixture) remoteRef(ref string) string {
	f.t.Helper()
	_, stdout, _ := trailerRun(f.t, f.remote, trailerEnv(f.t, trailerPath(f.git)), "", f.git, "rev-parse", "--verify", "--quiet", ref)
	return strings.TrimSpace(stdout)
}

func (f *pushLockFixture) asked() string {
	f.t.Helper()
	read, err := os.ReadFile(f.log)
	if err != nil {
		return ""
	}
	return string(read)
}

func TestLegionGitJudgesEachPushByTheRefsItWouldChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		gone bool
	}{
		{name: "a push of the branch", args: []string{"push", "origin", "legion/work"}},
		{name: "a push with -c before it", args: []string{"-c", "push.default=nothing", "push", "origin", "legion/work"}},
		{name: "a push of another branch to its name", args: []string{"push", "origin", "other:refs/heads/legion/work"}},
		{name: "a push of HEAD to its name", args: []string{"push", "origin", "HEAD:refs/heads/legion/work"}},
		{name: "a forced push", args: []string{"push", "--force", "origin", "legion/work"}},
		{name: "a push with a + refspec", args: []string{"push", "origin", "+legion/work"}},
		{name: "a push of every branch", args: []string{"push", "--all", "origin"}},
		{name: "a mirror push", args: []string{"push", "--mirror", "origin"}},
		{name: "a delete by an empty source", args: []string{"push", "origin", ":legion/work"}, gone: true},
		{name: "a delete by --delete", args: []string{"push", "--delete", "origin", "legion/work"}, gone: true},
		{name: "a send-pack", args: []string{"send-pack", "REMOTE", "refs/heads/legion/work"}},
	} {
		for _, form := range []string{"pod", "pane"} {
			t.Run(form+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newPushLockFixture(t)
				wrapper := f.podWrapper
				if form == "pane" {
					wrapper = f.paneWrapper
				}
				args := make([]string, len(tc.args))
				for i, arg := range tc.args {
					args[i] = strings.ReplaceAll(arg, "REMOTE", f.remote)
				}
				want := f.after
				if tc.gone {
					want = ""
				}
				code, _, stderr := trailerRun(t, f.repo, f.env(filepath.Dir(wrapper), "PUSH_LOCK_HOLDS=false"), "", wrapper, args...)
				if code == 0 || !strings.Contains(stderr, "legion git: refused: the CI fix fix-attempt (task work of ACME-1, failed check build) holds refs/heads/legion/work of acme/widgets") {
					t.Fatalf("git %q from an agent that does not run the fix = %d, want a refusal that names the fix: %s", args, code, stderr)
				}
				if got := f.remoteRef(pushLockTestRef); got != f.before {
					t.Fatalf("the refused push moved %s to %q, want %s", pushLockTestRef, got, f.before)
				}
				if asked := f.asked(); !strings.Contains(asked, "ref=refs%2Fheads%2Flegion%2Fwork") || !strings.Contains(asked, "repository=acme%2Fwidgets") {
					t.Fatalf("legion git asked Dispatch %q, want the push's destination ref and repository", asked)
				}
				code, _, stderr = trailerRun(t, f.repo, f.env(filepath.Dir(wrapper), "PUSH_LOCK_HOLDS=true"), "", wrapper, args...)
				if code != 0 {
					t.Fatalf("git %q from the fix's agent = %d, want the push: %s", args, code, stderr)
				}
				if got := f.remoteRef(pushLockTestRef); got != want {
					t.Fatalf("the fix agent's push left %s at %q, want %q", pushLockTestRef, got, want)
				}
			})
		}
	}
}

func TestLegionGitLetsAnAgentPushItsOwnBranchDuringAFix(t *testing.T) {
	t.Parallel()
	f := newPushLockFixture(t)
	code, _, stderr := trailerRun(t, f.repo, f.env(filepath.Dir(f.podWrapper), "PUSH_LOCK_HOLDS=false"), "", f.podWrapper, "push", "origin", "other")
	if code != 0 {
		t.Fatalf("the checker's push of its own branch = %d: %s", code, stderr)
	}
	if got := f.remoteRef("refs/heads/other"); got != f.after {
		t.Fatalf("refs/heads/other is %q after the push, want %s", got, f.after)
	}
	if asked := f.asked(); !strings.Contains(asked, "ref=refs%2Fheads%2Fother") || strings.Contains(asked, "legion%2Fwork") {
		t.Fatalf("legion git asked Dispatch %q, want the one ref the push changes", asked)
	}
}

func TestLegionGitRefusesAPushWhenDispatchDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newPushLockFixture(t)
	code, _, stderr := trailerRun(t, f.repo, f.env(filepath.Dir(f.podWrapper), "PUSH_LOCK_DOWN=1"), "", f.podWrapper, "push", "origin", "other")
	if code == 0 || !strings.Contains(stderr, "legion git: refused: Dispatch did not answer the push-lock read; push again later") {
		t.Fatalf("a push while Dispatch does not answer = %d, want the refusal: %s", code, stderr)
	}
	if got := f.remoteRef("refs/heads/other"); got != "" {
		t.Fatalf("the refused push made refs/heads/other at %s", got)
	}
	if reads := strings.Count(f.asked(), "api --path"); reads < 3 {
		t.Fatalf("legion git read the push locks %d times before it refused, want its retries", reads)
	}
}

func TestLegionGitJudgesAJJPushThroughTheGitWrapper(t *testing.T) {
	t.Parallel()
	f := newPushLockFixture(t)
	jj := fixturegit.CompiledJJ(t)
	clone := filepath.Join(t.TempDir(), "jj")
	jjEnv := func(set ...string) []string {
		return f.env(filepath.Dir(f.podWrapper), append([]string{"JJ_CONFIG=/dev/null", "JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid"}, set...)...)
	}
	jjRun := func(set string, args ...string) (int, string) {
		t.Helper()
		code, _, stderr := trailerRun(t, filepath.Dir(clone), jjEnv(set), "", jj, append([]string{"-R", clone, "--config", "git.executable-path=" + f.podWrapper}, args...)...)
		return code, stderr
	}
	if code, _, stderr := trailerRun(t, filepath.Dir(clone), jjEnv(), "", jj, "git", "clone", f.remote, clone); code != 0 {
		t.Fatalf("jj git clone = %d: %s", code, stderr)
	}
	for _, args := range [][]string{{"bookmark", "track", "legion/work", "--remote=origin"}, {"new", "legion/work", "-m", "the checker's jj change"}, {"bookmark", "set", "legion/work", "-r", "@"}} {
		if code, stderr := jjRun("PUSH_LOCK_HOLDS=false", args...); code != 0 {
			t.Fatalf("jj %q = %d: %s", args, code, stderr)
		}
	}
	code, stderr := jjRun("PUSH_LOCK_HOLDS=false", "git", "push", "--bookmark", "legion/work")
	if code == 0 || !strings.Contains(f.asked(), "ref=refs%2Fheads%2Flegion%2Fwork") {
		t.Fatalf("jj git push from an agent that does not run the fix = %d after legion git asked Dispatch %q, want a refusal of the asked ref: %s", code, f.asked(), stderr)
	}
	if got := f.remoteRef(pushLockTestRef); got != f.before {
		t.Fatalf("the refused jj push moved %s to %q, want %s", pushLockTestRef, got, f.before)
	}
	if code, stderr := jjRun("PUSH_LOCK_HOLDS=true", "git", "push", "--bookmark", "legion/work"); code != 0 {
		t.Fatalf("jj git push from the fix's agent = %d: %s", code, stderr)
	}
	if got := f.remoteRef(pushLockTestRef); got == f.before || got == "" {
		t.Fatalf("the fix agent's jj push left %s at %q", pushLockTestRef, got)
	}
}
