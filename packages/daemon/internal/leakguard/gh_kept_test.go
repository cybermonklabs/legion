package leakguard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func keptGuard(t *testing.T, script string) (*Guard, string) {
	t.Helper()
	base := t.TempDir()
	return New(Options{
		Check:           leakguardtest.Write(t, t.TempDir(), script),
		Visibility:      answers(Public, nil),
		RoleState:       t.TempDir(),
		Env:             withRules(t, fixtureenv.Isolated(t.TempDir())),
		PrivateCopyBase: base,
	}), base
}

func keptDirs(t *testing.T, base string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(base, "gh-files-*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestAGhCallRefusesAFileNoRegularFileWithoutWaitingOnIt(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "body.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, passes)
	args := []string{"pr", "comment", "1", "--body-file", fifo}
	ctx := bound(t)
	done := make(chan error, 1)
	go func() {
		_, err := guard.GhCall(ctx, GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: fifo, Option: "--body-file"}}, Repo: "invented-org/invented-repo"})
		done <- err
	}()
	select {
	case err := <-done:
		failed := setupFailure(t, err)
		if said := failed.Error(); !strings.Contains(said, fifo) || !strings.Contains(said, "no regular file") {
			t.Errorf("the refusal reads %q, want it to name %s as no regular file", said, fifo)
		}
	case <-time.After(20 * time.Second):
		if writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			writer.Close()
		}
		t.Fatalf("GhCall(%q) did not return in 20 s: it waited for a writer to the FIFO, which no guard deadline bounds", args)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}

func TestASharedRefusalOfAKeptFileNamesTheCallersFile(t *testing.T) {
	t.Parallel()
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("a body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, "for a; do\n  case $a in */gh-files-*) echo \"refusing argument 5 file $a\" ;; esac\ndone\nexit 3\n")
	args := []string{"pr", "comment", "1", "--body-file", body}
	_, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: body, Option: "--body-file"}}, Repo: "invented-org/invented-repo"})
	refused := refusal(t, err)
	if len(refused.Lines) != 1 || refused.Lines[0] != "refusing argument 5 file "+body {
		t.Errorf("the refusal reads %q, want the check's one line with the caller's path %s in place of the kept copy's", refused.Lines, body)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}

func TestTheKeptFilesOfAGhCallAreBoundTogetherAsTheSharedCheckBoundsThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	half := filepath.Join(dir, "half.md")
	other := filepath.Join(dir, "other.md")
	for _, path := range []string{half, other} {
		file, err := os.Create(path)
		if err == nil {
			err = file.Truncate(maxGhKept/2 + 1)
		}
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(paths ...string) error {
		base := t.TempDir()
		guard := New(Options{
			Check: leakguardtest.Write(t, t.TempDir(), passes), Visibility: answers(Public, nil), RoleState: t.TempDir(),
			Env: fixtureenv.Isolated(t.TempDir()), PrivateCopyBase: base,
		})
		args := []string{"api", "repos/invented-org/invented-repo/dispatches"}
		var files []GhFileArgument
		for _, path := range paths {
			args = append(args, "-F", "field=@"+path)
			files = append(files, GhFileArgument{Index: len(args) - 1, Path: path, Option: "--field"})
		}
		answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: files, Repo: "invented-org/invented-repo"})
		answer.Close()
		if dirs := keptDirs(t, base); len(dirs) != 0 {
			t.Errorf("the call left %q", dirs)
		}
		return err
	}
	if err := call(half); err != nil {
		t.Fatalf("one file of %d bytes = %v, want it kept and sent: each file is under the bound", maxGhKept/2+1, err)
	}
	failed := setupFailure(t, call(half, other))
	if said := failed.Error(); !strings.Contains(said, other) || !strings.Contains(said, "takes the files the call sends past 67108864 bytes") {
		t.Fatalf("two files of %d bytes = %q, want the second refused for taking the call past the shared check's 64 MiB", maxGhKept/2+1, said)
	}
}

func sizedFile(t *testing.T, path string, size int64) {
	t.Helper()
	file, err := os.Create(path)
	if err == nil {
		err = file.Truncate(size)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnAssetPastTheKeptBoundIsRefusedNamingItsSizeAndTheBound(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	for _, tc := range []struct {
		name string
		size int64
		kept bool
	}{
		{"an asset within the bound", 64 << 10, true},
		{"an asset past the bound", maxGhKept + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asset := filepath.Join(t.TempDir(), "build.tgz")
			sizedFile(t, asset, tc.size)
			record := filepath.Join(t.TempDir(), "checked")
			guard, base := keptGuard(t, "for a; do\n  p=${a%%#*}\n  if [ -f \"$p\" ]; then printf '%s\\n' \"$p\" >>"+shQuote(record)+"; fi\ndone\nexit 0\n")
			word := asset + "#Linux build"
			args := []string{"release", "create", "v1", word, "-R", repo}
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: asset, Asset: true}}, Sent: &GhSent{}, Repo: repo})
			sent := ""
			if answer.Args != nil {
				sent = answer.Args[3]
			}
			answer.Close()
			if dirs := keptDirs(t, base); len(dirs) != 0 {
				t.Errorf("the call left %q", dirs)
			}
			checked, readErr := os.ReadFile(record)
			read := strings.TrimSuffix(string(checked), "\n")
			if !tc.kept {
				said := setupFailure(t, err).Error()
				for _, want := range []string{asset, "67108865 bytes", "67108864 bytes", "gh release upload", "release workflow"} {
					if !strings.Contains(said, want) {
						t.Errorf("an asset of %d bytes was refused with %q, want the refusal to name %q: the asset, its size, the bound, and what to do instead", tc.size, said, want)
					}
				}
				if !os.IsNotExist(readErr) {
					t.Errorf("the check read %q (%v), want it never run: the call is refused before the check", read, readErr)
				}
				return
			}
			if err != nil || readErr != nil {
				t.Fatalf("GhCall(%q) with an asset of %d bytes = %v, and the check's record %v; want it passed", args, tc.size, err, readErr)
			}
			if read == asset || !strings.HasPrefix(read, base+string(filepath.Separator)) || sent != read+"#Linux build" {
				t.Errorf("the check read %q and gh was handed %q, want both at one kept copy under %s", read, sent, base)
			}
		})
	}
}

func TestTheDeploymentRulesReadAnAssetAsGitleaksReadsTheWholeAsset(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	content := "the " + leakguardtest.PairName + " notes " + strings.Repeat("x", maxGhFile) + " a " + leakguardtest.PairWord + " aside\n"
	whole := refusal(t, fixtureRules(t).Check(bound(t), "the whole asset", Record{Label: "the whole asset", Text: content}))
	if !slices.ContainsFunc(whole.Lines, func(line string) bool { return strings.Contains(line, leakguardtest.PairClass) }) {
		t.Fatalf("gitleaks over the whole asset reported %q, want %q: this test proves nothing unless the whole input holds a match", whole.Lines, leakguardtest.PairClass)
	}
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	guard := New(Options{
		Visibility: answers(Public, nil), RoleState: t.TempDir(),
		Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: base,
	})
	args := []string{"release", "create", "v1", path + "#notes", "-R", repo}
	answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: path, Asset: true}}, Sent: &GhSent{}, Repo: repo})
	answer.Close()
	refused := refusal(t, err)
	if !slices.ContainsFunc(refused.Lines, func(line string) bool {
		return strings.Contains(line, filepath.Base(path)) && strings.Contains(line, leakguardtest.PairClass)
	}) {
		t.Errorf("GhCall(%q) under the deployment rules alone was refused with %q, want a line naming %s and %q, the match gitleaks finds in the whole asset across its first 1 MiB", args, refused.Lines, filepath.Base(path), leakguardtest.PairClass)
	}
}

func TestTheDeploymentRulesReadEachFileTheCallKeeps(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	escaped := strings.Replace(leakguardtest.RulesHost, ".", `\u002e`, 1)
	filler := strings.Repeat(strings.Repeat("x", 99)+"\n", maxGhFile/100+1)
	release := func(path string) []string { return []string{"release", "create", "v1", path + "#notes", "-R", repo} }
	for _, tc := range []struct {
		name, base, content string
		args                func(path string) []string
		named               GhFileArgument
		refused             bool
	}{
		{name: "a secret's --env-file", base: "secrets.env", content: "HOST=" + leakguardtest.RulesHost + "\n",
			args:  func(path string) []string { return []string{"secret", "set", "-R", repo, "--env-file", path} },
			named: GhFileArgument{Index: 5, Option: "--env-file"}, refused: true},
		{name: "a pull request's --recover, read as JSON", base: "recover.json",
			content: `{"Title":"a title","Body":"the runner answers at ` + escaped + `"}`,
			args:    func(path string) []string { return []string{"pr", "create", "-R", repo, "--recover", path} },
			named:   GhFileArgument{Index: 5, Option: "--recover"}, refused: true},
		{name: "a release asset longer than the 1 MiB the rules read of a file", base: "notes.txt",
			content: filler + "the runner answers at " + leakguardtest.RulesHost + "\n", args: release,
			named: GhFileArgument{Index: 3, Asset: true}, refused: true},
		{name: "a clean release asset longer than the 1 MiB the rules read of a file", base: "notes.txt",
			content: filler, args: release, named: GhFileArgument{Index: 3, Asset: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), tc.base)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			base := t.TempDir()
			guard := New(Options{
				Visibility: answers(Public, nil), RoleState: t.TempDir(),
				Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: base,
			})
			named := tc.named
			named.Path = path
			args := tc.args(path)
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{named}, Sent: &GhSent{}, Repo: repo})
			answer.Close()
			if dirs := keptDirs(t, base); len(dirs) != 0 {
				t.Errorf("the call left %q", dirs)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("GhCall(%q) under the deployment rules alone = %v, want it passed: the rules refuse no asset for its size", args, err)
				}
				return
			}
			refused := refusal(t, err)
			if !slices.ContainsFunc(refused.Lines, func(line string) bool {
				return strings.Contains(line, filepath.Base(path)) && strings.Contains(line, leakguardtest.RulesHostClass)
			}) {
				t.Errorf("GhCall(%q) under the deployment rules alone was refused with %q, want a line naming %s and %q", args, refused.Lines, filepath.Base(path), leakguardtest.RulesHostClass)
			}
		})
	}
}

func TestARefusalOfAGhSecretPrintsNoMatchedBytes(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	const named = "HOST=" + leakguardtest.RulesHost + "\n"
	for _, tc := range []struct {
		name   string
		args   func(path string) []string
		file   bool
		masked bool
	}{
		{"a secret's --env-file", func(path string) []string { return []string{"secret", "set", "-R", repo, "--env-file", path} }, true, true},
		{"a secret's --body", func(string) []string {
			return []string{"-R", repo, "secret", "set", "HOST", "--body", "the runner answers at " + leakguardtest.RulesHost}
		}, false, true},
		{"a variable's --env-file", func(path string) []string { return []string{"variable", "set", "-R", repo, "--env-file", path} }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "values.env")
			if err := os.WriteFile(path, []byte(named), 0o600); err != nil {
				t.Fatal(err)
			}
			guard := New(Options{
				Visibility: answers(Public, nil), RoleState: t.TempDir(),
				Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: t.TempDir(),
			})
			args := tc.args(path)
			var files []GhFileArgument
			if tc.file {
				files = []GhFileArgument{{Index: 5, Path: path, Option: "--env-file"}}
			}
			answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: files, Sent: &GhSent{}, Repo: repo})
			answer.Close()
			refused := refusal(t, err)
			if !slices.ContainsFunc(refused.Lines, func(line string) bool { return strings.Contains(line, leakguardtest.RulesHostClass) }) {
				t.Fatalf("GhCall(%q) was refused with %q, want a line of %q", args, refused.Lines, leakguardtest.RulesHostClass)
			}
			for _, line := range refused.Lines {
				shows := strings.Contains(line, "still-meadow")
				switch {
				case tc.masked && (shows || !strings.Contains(line, "[redacted]")):
					t.Errorf("GhCall(%q) printed %q, want the match of a gh secret call as [redacted], with none of its bytes", args, line)
				case !tc.masked && !shows:
					t.Errorf("GhCall(%q) printed %q, want the match shown: only a gh secret call's refusal is masked", args, line)
				}
			}
		})
	}
}

func TestTheDeploymentRulesScanAnAssetForAtMostTheirBound(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("a clean note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(limit time.Duration) error {
		base := t.TempDir()
		guard := New(Options{
			Visibility: answers(Public, nil), RoleState: t.TempDir(),
			Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: base,
		})
		guard.ghAssetScanBound = limit
		args := []string{"release", "create", "v1", path + "#notes", "-R", repo}
		answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: path, Asset: true}}, Sent: &GhSent{}, Repo: repo})
		answer.Close()
		if dirs := keptDirs(t, base); len(dirs) != 0 {
			t.Errorf("the call left %q", dirs)
		}
		return err
	}
	if err := call(0); err != nil {
		t.Fatalf("a clean asset under the default bound = %v, want it passed", err)
	}
	said := setupFailure(t, call(time.Nanosecond)).Error()
	if !strings.Contains(said, path) || !strings.Contains(said, "was not scanned to its end in 1ns") {
		t.Errorf("a clean asset whose scan ran past a bound of 1ns = %q, want a refusal naming %s and the bound", said, path)
	}
}

func TestANewlineDenseAssetIsRefusedQuicklyInBoundedMemory(t *testing.T) {
	const repo = "invented-org/invented-repo"
	const most = 256 << 20
	block := strings.Repeat("\n", 1<<19) + "the runner answers at " + leakguardtest.RulesHost + "\n"
	content := strings.Repeat(block, (maxGhKept-4096)/len(block))
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := strings.Count(content, "\n")
	content = ""
	guard := New(Options{
		Visibility: answers(Public, nil), RoleState: t.TempDir(),
		Env: withRules(t, fixtureenv.Isolated(t.TempDir())), PrivateCopyBase: t.TempDir(),
	})
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	peak := before.HeapAlloc
	stop, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			var now runtime.MemStats
			runtime.ReadMemStats(&now)
			peak = max(peak, now.HeapAlloc)
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	started := time.Now()
	args := []string{"release", "create", "v1", path + "#notes", "-R", repo}
	answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: path, Asset: true}}, Sent: &GhSent{}, Repo: repo})
	took := time.Since(started)
	answer.Close()
	close(stop)
	<-sampled
	grew := peak - before.HeapAlloc
	t.Logf("an asset of %d line feeds: the call took %s, and the heap grew by at most %d MiB", lines, took.Round(time.Millisecond), grew>>20)
	said := setupFailure(t, err).Error()
	if !strings.Contains(said, path) || !strings.Contains(said, fmt.Sprintf("%d line feeds", lines)) {
		t.Errorf("GhCall(%q) was refused with %q, want the refusal of an asset of %d line feeds, before any scan", args, said, lines)
	}
	if grew > most || took > 30*time.Second {
		t.Errorf("the call took %s and the heap grew by %d MiB, want at most 30s and %d MiB: an asset of %d line feeds is refused before gitleaks indexes them", took, grew>>20, most>>20, lines)
	}
}

func TestAnAssetIsScannedInWindowsOfWholeLinesThatOverlapByTheRulesSpan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		span, most int
	}{
		{"no more line feeds than one scan holds", "a\nb\nc\n", 2, 3},
		{"no overlap", strings.Repeat("ab\n", 20), 0, 4},
		{"an overlap of two lines", strings.Repeat("line\n", 50) + "tail", 2, 6},
		{"a line longer than the rest", "x\n" + strings.Repeat("y", 100) + "\nz\n" + strings.Repeat("w\n", 20), 1, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windows, ok := ghAssetWindows(tc.text, tc.span, tc.most)
			if !ok || len(windows) == 0 {
				t.Fatalf("ghAssetWindows(span %d, most %d) = %+v, %v; want windows", tc.span, tc.most, windows, ok)
			}
			at := 0
			for _, w := range windows {
				before := strings.Count(tc.text[:w.start], "\n")
				switch {
				case w.start != at || w.from > w.start || w.end < w.start:
					t.Errorf("window %+v does not start where the last one ended, %d", w, at)
				case w.from > 0 && tc.text[w.from-1] != '\n':
					t.Errorf("window %+v starts inside a line", w)
				case strings.Count(tc.text[w.from:w.end], "\n") > tc.most:
					t.Errorf("window %+v holds %d line feeds, want at most %d", w, strings.Count(tc.text[w.from:w.end], "\n"), tc.most)
				case strings.Count(tc.text[w.from:w.start], "\n") != min(tc.span, before) && len(windows) > 1:
					t.Errorf("window %+v overlaps the last one by %d lines, want %d", w, strings.Count(tc.text[w.from:w.start], "\n"), min(tc.span, before))
				case w.line != 1+strings.Count(tc.text[:w.from], "\n"):
					t.Errorf("window %+v starts at line %d, want %d", w, w.line, 1+strings.Count(tc.text[:w.from], "\n"))
				}
				at = w.end
			}
			if at != len(tc.text) {
				t.Errorf("the windows end at %d, want the asset's end, %d", at, len(tc.text))
			}
			var starts []int
			for i := 0; i < len(tc.text); i = strings.IndexByte(tc.text[i:]+"\n", '\n') + i + 1 {
				starts = append(starts, i)
			}
			for i, first := range starts {
				last := min(i+tc.span, len(starts)-1)
				end := strings.IndexByte(tc.text[starts[last]:]+"\n", '\n') + starts[last] + 1
				end = min(end, len(tc.text))
				if !slices.ContainsFunc(windows, func(w ghAssetWindow) bool { return w.from <= first && end <= w.end }) {
					t.Errorf("no window holds lines %d to %d whole, %q, so a match across %d line feeds there could be split", i+1, last+1, tc.text[first:end], tc.span)
				}
			}
		})
	}
	for _, tc := range []struct {
		span int
		ok   bool
	}{{-1, false}, {3, false}, {2, true}} {
		if _, ok := ghAssetWindows(strings.Repeat("\n", 10), tc.span, 4); ok != tc.ok {
			t.Errorf("ghAssetWindows(10 line feeds, span %d, most 4) ok = %v, want %v: a span over half of what one scan holds, or no bound, cannot be overlapped", tc.span, ok, tc.ok)
		}
	}
	if windows, ok := ghAssetWindows(strings.Repeat("\n", 4), -1, 4); !ok || len(windows) != 1 {
		t.Errorf("ghAssetWindows(4 line feeds, span -1, most 4) = %+v, %v; want the whole asset in one scan", windows, ok)
	}
}

func TestTheRulesLineSpanIsTheMostLineFeedsOneMatchCanHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rules string
		span  int
	}{
		{leakguardtest.Rules, 2},
		{"[[rules]]\nid = \"a\"\nregex = '''velloran[^\\n]*mistgrove'''\n", 0},
		{"[[rules]]\nid = \"a\"\nregex = '''(?s)velloran.{0,5}mistgrove'''\n", 5},
		{"[[rules]]\nid = \"a\"\nregex = '''velloran\\n\\n?mistgrove'''\n", 2},
		{"[[rules]]\nid = \"a\"\nregex = '''velloran\\s+mistgrove'''\n", -1},
		{"[[rules]]\nid = \"a\"\nregex = '''velloran'''\n[[rules.required]]\nid = \"b\"\nwithinLines = 3\n[[rules]]\nid = \"b\"\nregex = '''mistgrove\\n'''\n", 4},
		{"[[rules]]\nid = \"a\"\nregex = '''velloran'''\n[[rules.required]]\nid = \"b\"\n[[rules]]\nid = \"b\"\nregex = '''mistgrove'''\n", -1},
	} {
		rules, err := LoadRules([]byte(tc.rules))
		if err != nil {
			t.Fatalf("LoadRules(%q) = %v", tc.rules, err)
		}
		if rules.lineSpan != tc.span {
			t.Errorf("the rules %q span %d line feeds, want %d", tc.rules, rules.lineSpan, tc.span)
		}
	}
}

func TestAnAssetOfMoreLineFeedsThanOneScanHoldsIsRefusedWhateverTheRules(t *testing.T) {
	t.Parallel()
	const repo = "invented-org/invented-repo"
	unbounded := filepath.Join(t.TempDir(), "rules.toml")
	if err := os.WriteFile(unbounded, []byte("[[rules]]\nid = \"a\"\ndescription = \"names the pair across lines\"\nregex = '''velloran\\s+mistgrove'''\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rules := range []struct {
		name string
		env  func(t *testing.T) []string
	}{
		{"the fixture rules, whose matches hold at most two line feeds", func(t *testing.T) []string { return withRules(t, fixtureenv.Isolated(t.TempDir())) }},
		{"a rule that matches across any number of lines", func(t *testing.T) []string {
			return append(fixtureenv.Isolated(t.TempDir()), RulesFileVar+"="+unbounded)
		}},
	} {
		t.Run(rules.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				lines   int
				refused bool
			}{{maxGhAssetLines, false}, {maxGhAssetLines + 1, true}} {
				path := filepath.Join(t.TempDir(), "notes.txt")
				if err := os.WriteFile(path, []byte(strings.Repeat("\n", tc.lines)), 0o600); err != nil {
					t.Fatal(err)
				}
				guard := New(Options{Visibility: answers(Public, nil), RoleState: t.TempDir(), Env: rules.env(t), PrivateCopyBase: t.TempDir()})
				args := []string{"release", "create", "v1", path, "-R", repo}
				answer, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 3, Path: path, Asset: true}}, Sent: &GhSent{}, Repo: repo})
				answer.Close()
				if !tc.refused {
					if err != nil {
						t.Errorf("an asset of %d line feeds = %v, want it scanned whole and passed", tc.lines, err)
					}
					continue
				}
				said := setupFailure(t, err).Error()
				for _, want := range []string{path, fmt.Sprintf("%d line feeds", tc.lines), fmt.Sprintf("%d", maxGhAssetLines), "split it", "release workflow"} {
					if !strings.Contains(said, want) {
						t.Errorf("an asset of %d line feeds was refused with %q, want the refusal to name %q: the asset, its line feeds, the limit, and what to do instead", tc.lines, said, want)
					}
				}
			}
		})
	}
}
