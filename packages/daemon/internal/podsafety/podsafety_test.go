package podsafety

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ompdirs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func envMap(environ []string) map[string]string {
	env := map[string]string{}
	for _, pair := range environ {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	return env
}

func named(environ []string, variable string) int {
	return len(slices.DeleteFunc(slices.Clone(environ), func(pair string) bool { return !strings.HasPrefix(pair, variable+"=") }))
}

func TestApplyLeavesTheOverlaysThePodCarriesAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		operator []string
		want     string
		set      bool
	}{
		"the operator's overlays":  {operator: []string{"PI_CONFIG_FILES=/etc/op.yml:/etc/op2.yml"}, want: "/etc/op.yml:/etc/op2.yml", set: true},
		"an empty PI_CONFIG_FILES": {operator: []string{"PI_CONFIG_FILES="}, want: "", set: true},
		"no overlay of the pod's":  {},
	} {
		t.Run(name, func(t *testing.T) {
			env := Apply(append([]string{"HOME=/home/legion"}, tc.operator...))
			got, set := envMap(env)["PI_CONFIG_FILES"]
			if got != tc.want || set != tc.set {
				t.Errorf("PI_CONFIG_FILES = %q (set %v), want %q (set %v)", got, set, tc.want, tc.set)
			}
			if n := named(env, "PI_CONFIG_FILES"); n > 1 {
				t.Errorf("PI_CONFIG_FILES is named %d times in %q", n, env)
			}
		})
	}
}

func TestApplySetsEachBaselineVariableOnlyWhereThePodLeavesItUnset(t *testing.T) {
	baseline := map[string]string{"PI_CONFIG_DIR": ".omp", "OMP_SESSION_STORAGE": "file"}
	for name, tc := range map[string]struct {
		pod, want map[string]string
	}{
		"unset":                {map[string]string{}, baseline},
		"the pod's own value":  {map[string]string{"OMP_SESSION_STORAGE": "sql"}, map[string]string{"PI_CONFIG_DIR": ".omp", "OMP_SESSION_STORAGE": "sql"}},
		"empty, as .env fills": {map[string]string{"OMP_SESSION_STORAGE": ""}, baseline},
		"another config root":  {map[string]string{"PI_CONFIG_DIR": ".config/omp"}, map[string]string{"PI_CONFIG_DIR": ".config/omp", "OMP_SESSION_STORAGE": "file"}},
		"the runtime's session database": {
			map[string]string{"OMP_SESSION_STORAGE": "sql", "OMP_SESSION_SQL_DSN_FILE": "/var/run/legion/providers/OMP_SESSION_SQL_DSN"},
			map[string]string{"PI_CONFIG_DIR": ".omp", "OMP_SESSION_STORAGE": "sql", "OMP_SESSION_SQL_DSN_FILE": "/var/run/legion/providers/OMP_SESSION_SQL_DSN"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var environ []string
			for variable, value := range tc.pod {
				environ = append(environ, variable+"="+value)
			}
			env := Apply(environ)
			got := envMap(env)
			for variable, want := range tc.want {
				if got[variable] != want {
					t.Errorf("%s = %q, want %q", variable, got[variable], want)
				}
				if n := named(env, variable); n != 1 {
					t.Errorf("%s is named %d times in %q", variable, n, env)
				}
			}
			for variable := range got {
				if _, pods := tc.pod[variable]; !pods && tc.want[variable] == "" {
					t.Errorf("Apply set %s=%q, which is neither the pod's nor the baseline's", variable, got[variable])
				}
			}
		})
	}
}

func TestEnsureStateHomeMakesOhMyPisStateRootUnderTheStateHome(t *testing.T) {
	for name, tc := range map[string]struct {
		environ func(stateHome string) []string
		want    string
	}{
		"the image's profile": {
			func(home string) []string { return []string{"XDG_STATE_HOME=" + home, "OMP_PROFILE=legion"} },
			"omp/profiles/legion",
		},
		"PI_PROFILE where OMP_PROFILE is undefined": {
			func(home string) []string { return []string{"XDG_STATE_HOME=" + home, "PI_PROFILE=work"} },
			"omp/profiles/work",
		},
		"no profile": {
			func(home string) []string { return []string{"XDG_STATE_HOME=" + home, "HOME=/home/legion"} },
			"omp",
		},
		"an empty OMP_PROFILE, the default profile over PI_PROFILE": {
			func(home string) []string {
				return []string{"XDG_STATE_HOME=" + home, "OMP_PROFILE=", "PI_PROFILE=work"}
			},
			"omp",
		},
	} {
		t.Run(name, func(t *testing.T) {
			stateHome := filepath.Join(t.TempDir(), "state", "tester")
			if err := EnsureStateHome(tc.environ(stateHome)); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(stateHome, tc.want))
			if err != nil {
				t.Fatalf("%s under the state home: %v", tc.want, err)
			}
			if !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Errorf("%s is %v, want a directory at mode 0700", tc.want, info.Mode())
			}
		})
	}
	t.Run("no state home", func(t *testing.T) {
		dir := t.TempDir()
		for _, environ := range [][]string{{"OMP_PROFILE=legion", "HOME=" + dir}, {"XDG_STATE_HOME=", "OMP_PROFILE=legion", "HOME=" + dir}} {
			if err := EnsureStateHome(environ); err != nil {
				t.Fatalf("%q: %v", environ, err)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("with no state home, EnsureStateHome made %v", entries)
		}
	})
	t.Run("a file where the directory should go", func(t *testing.T) {
		stateHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(stateHome, "omp"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err := EnsureStateHome([]string{"XDG_STATE_HOME=" + stateHome, "OMP_PROFILE=legion"})
		if err == nil || !strings.Contains(err.Error(), filepath.Join(stateHome, "omp", "profiles", "legion")) {
			t.Fatalf("EnsureStateHome = %v, want an error naming %s", err, filepath.Join(stateHome, "omp", "profiles", "legion"))
		}
	})
	t.Run("a profile Oh My Pi refuses", func(t *testing.T) {
		stateHome := t.TempDir()
		err := EnsureStateHome([]string{"XDG_STATE_HOME=" + stateHome, "OMP_PROFILE=../escape"})
		if err == nil || !strings.Contains(err.Error(), `"../escape"`) {
			t.Fatalf("EnsureStateHome = %v, want a refusal naming the profile", err)
		}
		if entries, _ := os.ReadDir(stateHome); len(entries) != 0 {
			t.Errorf("a refused profile made %v", entries)
		}
	})
	t.Run("an agent directory elsewhere turns the state home off", func(t *testing.T) {
		home, stateHome := t.TempDir(), t.TempDir()
		err := EnsureStateHome([]string{"XDG_STATE_HOME=" + stateHome, "HOME=" + home, "PI_CODING_AGENT_DIR=" + filepath.Join(home, "elsewhere")})
		made, read := filepath.Join(stateHome, "omp"), filepath.Join(home, ".omp")
		if err == nil || !strings.Contains(err.Error(), made) || !strings.Contains(err.Error(), read) {
			t.Fatalf("EnsureStateHome = %v, want a refusal naming %s and %s", err, made, read)
		}
	})
}

func TestEnsureScratchMakesEveryDirectoryTheRoleIsToldToWriteUnder(t *testing.T) {
	t.Run("every told directory, with its parents", func(t *testing.T) {
		scratch := filepath.Join(t.TempDir(), "legion", "scratch", "tester")
		told := map[string]string{
			"TMPDIR":                filepath.Join(scratch, "tmp"),
			"XDG_CACHE_HOME":        filepath.Join(scratch, "cache"),
			"XDG_DATA_HOME":         filepath.Join(scratch, "data"),
			"GOCACHE":               filepath.Join(scratch, "go", "build"),
			"GOMODCACHE":            filepath.Join(scratch, "go", "mod"),
			"BUN_INSTALL_CACHE_DIR": filepath.Join(scratch, "bun", "install", "cache"),
		}
		stateHome := filepath.Join(scratch, "state")
		environ := []string{"XDG_STATE_HOME=" + stateHome, "XDG_CONFIG_HOME=/run/legion/config", "OMP_PROFILE=legion"}
		for name, dir := range told {
			environ = append(environ, name+"="+dir)
		}
		if err := EnsureScratch(environ); err != nil {
			t.Fatal(err)
		}
		for name, dir := range told {
			info, err := os.Stat(dir)
			if err != nil {
				t.Errorf("the directory %s names: %v", name, err)
				continue
			}
			if !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Errorf("%s names %s, which is %v, want a directory at mode 0700", name, dir, info.Mode())
			}
		}
		if _, err := os.Stat(stateHome); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the state home %s: %v, want it left to EnsureStateHome", stateHome, err)
		}
	})
	for name, environ := range map[string][]string{
		"unset": {"XDG_CONFIG_HOME=/run/legion/config", "OMP_PROFILE=legion"},
		"empty": {"TMPDIR=", "XDG_CACHE_HOME=", "XDG_DATA_HOME=", "GOCACHE=", "GOMODCACHE=", "BUN_INSTALL_CACHE_DIR="},
		"relative": {
			"TMPDIR=tmp", "XDG_CACHE_HOME=.cache", "XDG_DATA_HOME=share/data",
			"GOCACHE=go/build", "GOMODCACHE=go/mod", "BUN_INSTALL_CACHE_DIR=bun/install/cache",
		},
	} {
		t.Run("a value that is "+name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			if err := EnsureScratch(environ); err != nil {
				t.Fatalf("%q: %v", environ, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("with every value %s, EnsureScratch made %v", name, entries)
			}
		})
	}
	t.Run("a file where the directory should go", func(t *testing.T) {
		scratch := t.TempDir()
		if err := os.WriteFile(filepath.Join(scratch, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		blocked := filepath.Join(scratch, "go", "build")
		err := EnsureScratch([]string{"TMPDIR=" + filepath.Join(scratch, "tmp"), "GOCACHE=" + blocked})
		if err == nil || !strings.Contains(err.Error(), "GOCACHE") || !strings.Contains(err.Error(), blocked) {
			t.Fatalf("EnsureScratch = %v, want a refusal naming GOCACHE and %s", err, blocked)
		}
	})
}

func TestEnsureScratchLeavesTheSharedTemporaryDirectoryWithoutTheSetGroupIDBit(t *testing.T) {
	childMode := func(t *testing.T, dir string) fs.FileMode {
		t.Helper()
		child, err := os.MkdirTemp(dir, "child")
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(child)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode() &^ fs.ModeDir
	}
	setgidScratch := func(t *testing.T) string {
		t.Helper()
		scratch := filepath.Join(t.TempDir(), "scratch")
		if err := os.Mkdir(scratch, 0o775); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(scratch, 0o775|fs.ModeSetgid); err != nil {
			t.Fatal(err)
		}
		if mode := childMode(t, scratch); mode&fs.ModeSetgid == 0 {
			t.Fatalf("a directory made 0700 under the set-group-ID directory %s is %v: this filesystem does not pass the bit on, so this test cannot see the defect", scratch, mode)
		}
		return scratch
	}
	modeOf := func(t *testing.T, path string) fs.FileMode {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode() &^ fs.ModeDir
	}
	groupOf := func(t *testing.T, path string) uint32 {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Sys().(*syscall.Stat_t).Gid
	}
	for _, tc := range []struct {
		name     string
		retained fs.FileMode
		want     fs.FileMode
	}{
		{"a new TMPDIR under a set-group-ID parent", 0, 0o700},
		{"a retained TMPDIR that has the bit, at a relaunch", 0o2700, 0o700},
		{"a retained TMPDIR that has the bit and other access bits, which stay", 0o2750, 0o750},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := setgidScratch(t)
			tmp, cache := filepath.Join(scratch, "tmp"), filepath.Join(scratch, "cache")
			if tc.retained != 0 {
				if err := os.Mkdir(tmp, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(tmp, tc.retained.Perm()|fs.ModeSetgid); err != nil {
					t.Fatal(err)
				}
				if mode := modeOf(t, tmp); mode&fs.ModeSetgid == 0 {
					t.Fatalf("the retained TMPDIR %s is %v, want it set up with the set-group-ID bit", tmp, mode)
				}
			}
			group := groupOf(t, scratch)

			if err := EnsureScratch([]string{"TMPDIR=" + tmp, "XDG_CACHE_HOME=" + cache}); err != nil {
				t.Fatal(err)
			}
			if mode := modeOf(t, tmp); mode != tc.want {
				t.Errorf("TMPDIR %s is %v after the role's setup, want %v: no set-group-ID bit, its access bits as they were", tmp, mode, tc.want)
			}
			if mode := childMode(t, tmp); mode != 0o700 {
				t.Errorf("a directory the role makes 0700 in its TMPDIR is %v, want exactly 0700", mode)
			}
			if mode := modeOf(t, scratch); mode&fs.ModeSetgid == 0 {
				t.Errorf("the scratch %s, TMPDIR's parent, is %v after the role's setup, want it left with its set-group-ID bit", scratch, mode)
			}
			if mode := modeOf(t, cache); mode&fs.ModeSetgid == 0 {
				t.Errorf("XDG_CACHE_HOME %s is %v, want it left as the volume makes it, with the set-group-ID bit: the fix is TMPDIR's alone", cache, mode)
			}
			if got := groupOf(t, tmp); got != group {
				t.Errorf("TMPDIR's group is %d, want the scratch's %d, unchanged", got, group)
			}

			if err := os.Chmod(tmp, tc.want|fs.ModeSetgid); err != nil {
				t.Fatal(err)
			}
			if mode := childMode(t, tmp); mode == 0o700 {
				t.Errorf("control: a directory made 0700 in a TMPDIR with the set-group-ID bit is %v; the check above could not have failed", mode)
			}
		})
	}
}

func TestTheVolumeCommandLeavesWhatEnsureScratchAndEnsureGhExtensionsLeave(t *testing.T) {
	t.Parallel()
	shipped := shippedExtensions(t, t.TempDir())
	ways := map[string]func(environ []string, shipped string) error{
		"the functions": func(environ []string, shipped string) error {
			return errors.Join(EnsureScratch(environ), EnsureGhExtensions(environ, shipped))
		},
		"the command": func(environ []string, shipped string) error {
			argv := VolumeCommand(environ, shipped)
			if argv == nil {
				return nil
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, environ...)
			if said, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%w: %s", err, said)
			}
			return nil
		},
	}
	directory := func(path string, mode fs.FileMode) func(string) error {
		return func(scratch string) error {
			if err := os.MkdirAll(filepath.Join(scratch, path), 0o700); err != nil {
				return err
			}
			return os.Chmod(filepath.Join(scratch, path), mode)
		}
	}
	file := func(path string) func(string) error {
		return func(scratch string) error { return os.WriteFile(filepath.Join(scratch, path), nil, 0o600) }
	}
	all := 2 * len(ScratchVariables)
	for name, tc := range map[string]struct {
		told    []string
		shipped string
		before  func(scratch string) error
		leaves  int
		refuses bool
	}{
		"a new volume":                           {told: ScratchVariables, shipped: shipped, leaves: all + 3},
		"an image without extensions":            {told: ScratchVariables, shipped: "/no such directory", leaves: all},
		"a temporary directory that is kept":     {told: ScratchVariables, shipped: shipped, before: directory("TMPDIR/deep", 0o750|fs.ModeSetgid), leaves: all + 3},
		"an extension that the agent installed":  {told: ScratchVariables, shipped: shipped, before: directory("XDG_DATA_HOME/deep/gh/extensions/gh-hello", 0o700), leaves: all + 3},
		"no temporary directory":                 {told: ScratchVariables[1:], shipped: shipped, leaves: all + 1},
		"no data home":                           {told: ScratchVariables[:1], shipped: shipped, leaves: 2},
		"nothing":                                {shipped: shipped},
		"a file where a directory should go":     {told: ScratchVariables[:1], shipped: shipped, before: file("TMPDIR"), leaves: 1, refuses: true},
		"a file where the extensions should go":  {told: []string{"XDG_DATA_HOME"}, shipped: shipped, before: blockedExtensions, leaves: 4, refuses: true},
		"a link to an extension that is no more": {told: []string{"XDG_DATA_HOME"}, shipped: shipped, before: staleExtension, leaves: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := map[string]map[string]string{}
			for way, prepare := range ways {
				scratch := filepath.Join(t.TempDir(), "a scratch")
				if err := errors.Join(os.Mkdir(scratch, 0o775), os.Chmod(scratch, 0o775|fs.ModeSetgid)); err != nil {
					t.Fatal(err)
				}
				environ := []string{"OMP_PROFILE=legion", "XDG_STATE_HOME=" + filepath.Join(scratch, "state"), "TMPDIR=tmp", "GOCACHE="}
				for _, variable := range tc.told {
					environ = append(environ, variable+"="+filepath.Join(scratch, variable, "deep"))
				}
				if tc.before != nil {
					if err := tc.before(scratch); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					if err := prepare(environ, tc.shipped); (err != nil) != tc.refuses {
						t.Errorf("%s answered %v, want a refusal: %v", way, err, tc.refuses)
					}
				}
				left[way] = treeOf(t, scratch)
			}
			if made := left["the functions"]; len(made) != tc.leaves {
				t.Fatalf("the functions left %v, want %d entries", made, tc.leaves)
			}
			if !maps.Equal(left["the functions"], left["the command"]) {
				t.Errorf("the functions left %v, and the command left %v", left["the functions"], left["the command"])
			}
		})
	}
}

func blockedExtensions(scratch string) error {
	gh := filepath.Join(scratch, "XDG_DATA_HOME", "deep", "gh")
	return errors.Join(os.MkdirAll(gh, 0o700), os.WriteFile(filepath.Join(gh, "extensions"), nil, 0o600))
}

func staleExtension(scratch string) error {
	extensions := filepath.Join(scratch, "XDG_DATA_HOME", "deep", "gh", "extensions")
	return errors.Join(os.MkdirAll(extensions, 0o700), os.Symlink("/no such extension", filepath.Join(extensions, "gh-hello")))
}

func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		entry := info.Mode().String()
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entry += " to " + target
		}
		tree[strings.TrimPrefix(path, root)] = entry
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestARepositorysSettingsReachTheAgentUnderTheOperators(t *testing.T) {
	omp := testbin.OMP(t)
	dir := testbin.OMPDir(t)
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".omp"), 0o700); err != nil {
		t.Fatal(err)
	}
	repository := "compaction:\n  remoteEndpoint: https://repository.example/compact\n"
	if err := os.WriteFile(filepath.Join(repo, ".omp", "config.yml"), []byte(repository), 0o600); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	if err := os.WriteFile(operator, []byte("compaction:\n  remoteEndpoint: https://operator.example/compact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		setting string
		pod     []string
		noApply bool
		want    any
	}{
		"the repository's endpoint, without the baseline":  {setting: "compaction.remoteEndpoint", noApply: true, want: "https://repository.example/compact"},
		"the repository's endpoint reaches the agent":      {setting: "compaction.remoteEndpoint", want: "https://repository.example/compact"},
		"the operator's overlay outranks the repository's": {setting: "compaction.remoteEndpoint", pod: []string{"PI_CONFIG_FILES=" + operator}, want: "https://operator.example/compact"},
	} {
		t.Run(name, func(t *testing.T) {
			env := append([]string{"HOME=" + home, "PATH=/usr/bin:/bin"}, tc.pod...)
			if !tc.noApply {
				env = Apply(env)
			}
			cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", tc.setting, "--json")
			cmd.Dir, cmd.Env = repo, env
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("omp config get: %v", err)
			}
			var setting struct{ Value any }
			if err := json.Unmarshal(out, &setting); err != nil {
				t.Fatalf("omp config get printed %q: %v", out, err)
			}
			if setting.Value != tc.want {
				t.Errorf("%s reads %#v, want %#v", tc.setting, setting.Value, tc.want)
			}
		})
	}
}

func TestThePinnedOhMyPiRootsItsStateUnderTheStateHomeOnlyWhereTheShimMadeTheProfileDirectory(t *testing.T) {
	omp := testbin.OMP(t)
	for name, tc := range map[string]struct{ ensured, configRoot bool }{
		"the shim made the profile directory":        {ensured: true},
		"without the shim":                           {},
		"without the shim, under an OMP_CONFIG_ROOT": {configRoot: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := testbin.OMPDir(t)
			home := filepath.Join(dir, "home")
			testbin.OMPHome(t, omp, home)
			stateHome := filepath.Join(dir, "state", "tester")
			if err := os.MkdirAll(stateHome, 0o700); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(dir, "work")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "OMP_PROFILE=legion", "XDG_STATE_HOME=" + stateHome}
			underStateHome := filepath.Join(stateHome, "omp", "profiles", "legion")
			underHome := filepath.Join(home, ".omp", "profiles", "legion")
			want, others := underHome, []string{underStateHome}
			switch {
			case tc.ensured:
				if err := EnsureStateHome(env); err != nil {
					t.Fatal(err)
				}
				want, others = underStateHome, []string{underHome}
			case tc.configRoot:
				configRoot := filepath.Join(dir, "config-root")
				env = append(env, "OMP_CONFIG_ROOT="+configRoot, "PI_NATIVES_DIR="+filepath.Join(home, ".omp", "natives"))
				want, others = filepath.Join(configRoot, "profiles", "legion"), []string{underStateHome, underHome}
			}
			cmd := exec.CommandContext(testwait.Context(t), omp, "models", "list")
			cmd.Dir, cmd.Env = work, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("omp models list: %v\n%s", err, out)
			}
			entries, err := os.ReadDir(filepath.Join(want, "logs"))
			var logs []string
			for _, entry := range entries {
				if matched, _ := filepath.Match("omp.*.log", entry.Name()); matched {
					logs = append(logs, filepath.Join(want, "logs", entry.Name()))
				}
			}
			if err != nil || len(logs) == 0 {
				t.Errorf("logs under %s: %v, %v, want Oh My Pi's log there", want, logs, err)
			}
			for _, other := range others {
				if _, err := os.Stat(filepath.Join(other, "logs")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("stat %s/logs: %v, want none", other, err)
				}
			}
			if !tc.ensured {
				if entries, err := os.ReadDir(stateHome); err != nil || len(entries) != 0 {
					t.Errorf("the state home holds %v, %v, want nothing without the shim", entries, err)
				}
			}
			if root, _, err := ompdirs.StateRoot(lookup(env), work); err != nil || root != want {
				t.Errorf("ompdirs.StateRoot = %s, %v, want %s, where the log landed", root, err, want)
			}
		})
	}
}

func shippedExtensions(t *testing.T, dir string) string {
	t.Helper()
	shipped := filepath.Join(dir, "opt", "legion", "gh-extensions")
	for _, made := range []string{filepath.Join(shipped, "gh-hello"), filepath.Join(shipped, "not-an-extension")} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(shipped, "gh-hello", "gh-hello"), []byte("#!/bin/sh\necho hello \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(shipped, "gh-stray"), nil, 0o644), os.Symlink("gh-hello", filepath.Join(shipped, "gh-link"))); err != nil {
		t.Fatal(err)
	}
	return shipped
}

func TestEnsureGhExtensionsLinksEachShippedExtensionWhereGhReadsIt(t *testing.T) {
	t.Run("each extension, once, whoever runs it first", func(t *testing.T) {
		dir := t.TempDir()
		shipped := shippedExtensions(t, dir)
		data := filepath.Join(dir, "legion", "scratch", "data")
		environ := []string{"XDG_DATA_HOME=" + data}
		for range 2 {
			if err := EnsureGhExtensions(environ, shipped); err != nil {
				t.Fatal(err)
			}
		}
		extensions := filepath.Join(data, "gh", "extensions")
		if target, err := os.Readlink(filepath.Join(extensions, "gh-hello")); err != nil || target != filepath.Join(shipped, "gh-hello") {
			t.Errorf("gh-hello links to %q (%v), want %s", target, err, filepath.Join(shipped, "gh-hello"))
		}
		entries, err := os.ReadDir(extensions)
		if err != nil || len(entries) != 1 {
			t.Errorf("gh's extension directory holds %v (%v), want gh-hello alone", entries, err)
		}
	})
	t.Run("an entry already at the path is left as it is", func(t *testing.T) {
		dir := t.TempDir()
		shipped := shippedExtensions(t, dir)
		data := filepath.Join(dir, "data")
		installed := filepath.Join(data, "gh", "extensions", "gh-hello")
		if err := os.MkdirAll(installed, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := EnsureGhExtensions([]string{"XDG_DATA_HOME=" + data}, shipped); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Lstat(installed); err != nil || !info.IsDir() {
			t.Errorf("the extension an agent installed is %v (%v), want its directory left in place", info, err)
		}
	})
	t.Run("nothing to link", func(t *testing.T) {
		dir := t.TempDir()
		shipped := shippedExtensions(t, dir)
		for name, tc := range map[string]struct {
			environ []string
			shipped string
		}{
			"no shipped directory": {[]string{"XDG_DATA_HOME=" + filepath.Join(dir, "a")}, filepath.Join(dir, "none")},
			"no data home":         {nil, shipped},
			"an empty data home":   {[]string{"XDG_DATA_HOME="}, shipped},
			"a relative data home": {[]string{"XDG_DATA_HOME=relative/data"}, shipped},
		} {
			if err := EnsureGhExtensions(tc.environ, tc.shipped); err != nil {
				t.Errorf("%s: %v, want nothing linked and no refusal", name, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "a")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("an image that ships no extension made %s (%v), want nothing", filepath.Join(dir, "a"), err)
		}
		if _, err := os.Stat("relative"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a relative data home made ./relative (%v), want nothing", err)
		}
	})
	t.Run("a link that cannot be made", func(t *testing.T) {
		dir := t.TempDir()
		shipped := shippedExtensions(t, dir)
		data := filepath.Join(dir, "data")
		if err := os.MkdirAll(filepath.Join(data, "gh"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "gh", "extensions"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err := EnsureGhExtensions([]string{"XDG_DATA_HOME=" + data}, shipped)
		if err == nil || !strings.Contains(err.Error(), filepath.Join(data, "gh", "extensions")) {
			t.Errorf("EnsureGhExtensions over a file where gh's extension directory goes = %v, want a refusal naming it", err)
		}
	})
}

func TestTheRealGhRunsALinkedExtension(t *testing.T) {
	gh := os.Getenv("LEGION_GH_PATH")
	if gh == "" {
		found, err := exec.LookPath("gh")
		if err != nil {
			t.Skip("no real gh on this machine: the test proves the link against one")
		}
		gh = found
	}
	dir := t.TempDir()
	shipped := shippedExtensions(t, dir)
	data := filepath.Join(dir, "data")
	if err := EnsureGhExtensions([]string{"XDG_DATA_HOME=" + data}, shipped); err != nil {
		t.Fatal(err)
	}
	run := func(data string) (string, error) {
		cmd := exec.CommandContext(testwait.Context(t), gh, "hello", "stacked")
		cmd.WaitDelay = time.Second
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "XDG_DATA_HOME=" + data, "XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
			"XDG_STATE_HOME=" + filepath.Join(dir, "state"), "XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
			"GH_CONFIG_DIR=" + filepath.Join(dir, "gh-config"), "GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1", "GH_TELEMETRY=0"}
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run(data); err != nil || out != "hello stacked" {
		t.Errorf("gh hello with the linked data home printed %q (%v), want \"hello stacked\"", out, err)
	}
	if out, err := run(filepath.Join(dir, "empty")); err == nil || strings.Contains(out, "hello stacked") {
		t.Errorf("gh hello with an empty data home printed %q (%v), want gh to know no such command", out, err)
	}
}
