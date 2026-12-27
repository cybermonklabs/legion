package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

func loggingGhWrapper(t *testing.T) (dir, log string) {
	t.Helper()
	dir, shims := t.TempDir(), t.TempDir()
	log = filepath.Join(shims, "starts.log")
	legion := filepath.Join(shims, "legion")
	if err := execfile.Write(legion, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellWord(log)+"\nexec "+shellWord(legionCopy(t))+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexec "+shellWord(legion)+" gh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

func TestAGuardedGhCallStartsOneLegionGhAndReadsItsVisibilityWithTheRealGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	for _, tc := range []struct {
		name, slug string
		read       bool
		lsRemotes  int
	}{
		{name: "a private repository of an owner the bundle holds", slug: "acme/widgets", read: true},
		{name: "a repository of an owner the bundle holds no directory for", slug: "other-owner/invented-repo", lsRemotes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub, log := loggingGh(t)
			wrappers, starts := loggingGhWrapper(t)
			bin, lsRemote := t.TempDir(), filepath.Join(t.TempDir(), "ls-remote")
			git := "#!/bin/sh\nfor a; do if [ \"$a\" = ls-remote ]; then echo ls-remote >> " + shellWord(lsRemote) +
				"; printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "; exit 0; fi; done\nexec " + shellWord(fixturegit.CompiledGit(t)) + " \"$@\"\n"
			if err := execfile.Write(filepath.Join(bin, "git"), []byte(git), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"api", "repos/" + tc.slug, "--jq", ".full_name"}
			cmd := legionGhCommand(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + bin + ":" + os.Getenv("PATH"), "GH_STANDIN_VISIBILITY": "private",
				"XDG_STATE_HOME": t.TempDir(), "XDG_DATA_HOME": t.TempDir(), "HOME": t.TempDir(), testRoleStateEnv: t.TempDir(),
				leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			}, args...)
			wrapper := filepath.Join(wrappers, "gh")
			cmd.Path, cmd.Args = wrapper, append([]string{wrapper}, args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil || stdout.String() != "gh ran\n" {
				t.Fatalf("gh %q through the wrapper = %v, stdout %q, stderr %q; want exit 0 and gh's answer", args, err, stdout.String(), stderr.String())
			}
			if got, want := processes(t, starts), []string{"gh " + strings.Join(args, " ")}; !slices.Equal(got, want) {
				t.Errorf("the call started `legion gh` %d times:\n%q\nwant once, the call itself:\n%q", len(got), got, want)
			}
			want := []string{"--help", "api --help", strings.Join(args, " ")}
			if tc.read {
				want = slices.Insert(want, 2, strings.Join(leakguard.VisibilityReadWithHeadersArgs(tc.slug), " "))
			}
			if got := processes(t, log); !slices.Equal(got, want) {
				t.Errorf("the real gh ran as\n%q\nwant\n%q", got, want)
			}
			if got := strings.Count(readRecord(t, lsRemote), "\n"); got != tc.lsRemotes {
				t.Errorf("git's ls-remote ran %d times, want %d", got, tc.lsRemotes)
			}
		})
	}
}

func TestAGuardedCallAndTheGuardsReadThroughLegionGhHandTheRealGhOneEnvironment(t *testing.T) {
	t.Parallel()
	root := pairRoutedBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	for _, tc := range []struct{ slug, owner string }{
		{"sjawhar/legion", "cybermonklabs"},
		{"sjawhar/legion-smoke", "sjawhar"},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			read := strings.Join(leakguard.VisibilityReadWithHeadersArgs(tc.slug), " ")
			environ := filepath.Join(t.TempDir(), "environ")
			stub := filepath.Join(t.TempDir(), "real-gh")
			script := ghStandInHelp(help) +
				"if [ \"$*\" = " + shellWord(read) + " ]; then\n  env | LC_ALL=C sort > " + shellWord(environ) + "\n  echo private\n  exit 0\nfi\n" +
				"echo 'gh ran'\n"
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			env := map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": ghconfig.Dir(root, "cybermonklabs"), "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + os.Getenv("PATH"), "XDG_STATE_HOME": t.TempDir(), testRoleStateEnv: t.TempDir(),
				leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			}
			readBy := func(env map[string]string, want string, args ...string) []string {
				t.Helper()
				if err := os.Remove(environ); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				code, stdout, stderr := legionGhIn(t, dir, env, "", args...)
				if code != 0 || stdout != want {
					t.Fatalf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and %q", args, code, stdout, stderr, want)
				}
				written := readRecord(t, environ)
				if written == "" {
					t.Fatalf("legion gh %q ran no visibility read of %s with the real gh", args, tc.slug)
				}
				entries := strings.Split(strings.TrimSuffix(written, "\n"), "\n")
				return slices.DeleteFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, "GH_CONFIG_DIR=") })
			}
			guardedCall := readBy(env, "gh ran\n", "api", "repos/"+tc.slug, "--jq", ".full_name")
			noAnswer, ok := lookpath.On(env["PATH"], "false")
			if !ok {
				noAnswer = "/bin/false"
			}
			fromPath := map[string]string{
				"GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": noAnswer, "SSH_ASKPASS": noAnswer, "SSH_ASKPASS_REQUIRE": "force",
				leakguard.RunByRealGhVar: "", leakguard.VisibilityReadVar: tc.slug, "GH_HOST": "github.com", "NO_COLOR": "1", "CLICOLOR_FORCE": "0",
			}
			maps.Copy(fromPath, env)
			readThroughLegionGh := readBy(fromPath, "private\n", leakguard.VisibilityReadWithHeadersArgs(tc.slug)...)
			if !slices.Equal(guardedCall, readThroughLegionGh) {
				t.Errorf("the guarded call's guard handed the real gh\n%s\nthe guard's read through `legion gh` handed it\n%s", strings.Join(guardedCall, "\n"), strings.Join(readThroughLegionGh, "\n"))
			}
			for _, want := range []string{
				"LEGION_GH_ROUTED_DIR=" + ghconfig.Dir(root, tc.owner), "GH_PATH=" + filepath.Join(wrappers, "gh"),
				leakguard.RunByRealGhVar + "=" + stub, "GH_PAGER=cat",
				"NO_COLOR=1", "CLICOLOR_FORCE=0", "GIT_TERMINAL_PROMPT=0",
			} {
				if !slices.Contains(guardedCall, want) {
					t.Errorf("the guarded call's guard handed the real gh no %s:\n%s", want, strings.Join(guardedCall, "\n"))
				}
			}
			for _, entry := range guardedCall {
				if strings.HasPrefix(entry, leakguard.VisibilityReadVar+"=") {
					t.Errorf("the guarded call's guard handed the real gh %s, which no read hands it", entry)
				}
			}
		})
	}
}
