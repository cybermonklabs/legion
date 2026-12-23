package main

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// lintStub writes a golangci-lint into a directory of the test's that prints version for version
// --short and, for any other command line, appends to the file log its working directory, each
// argument on a line and then an empty line, copies the file that -c names to the file copied, and
// runs then, a shell script. It returns the executable, log and copied.
func lintStub(t *testing.T, version, then string) (exe, log, copied string) {
	t.Helper()
	bin := t.TempDir()
	log, copied = filepath.Join(bin, "calls.log"), filepath.Join(bin, "copied.yml")
	exe = writeStub(t, bin, golangciName, `if [ "$1" = version ]; then echo '`+version+`'; exit 0; fi
pwd -P >> '`+log+`'
printf '%s\n' "$@" '' >> '`+log+`'
if [ "$2" = -c ]; then cp "$3" '`+copied+`'; fi
`+then)
	return exe, log, copied
}

// treeBytes gives every file under root and its bytes, by its path.
func treeBytes(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(file)
		files[file] = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// lintRepo is check's fixture with write's outputs written and the pin of golangci-lint.
func lintRepo(t *testing.T) string {
	t.Helper()
	files := checkFiles()
	files[golangciPinFile] = "package tools\n\nconst GolangciVersion = \"v2.15.0\"\n"
	root := writeRepo(t, moduleRepo(checkModules(), files))
	mustWrite(t, root)
	return root
}

func TestTheBuildHoldsThePinnedModuleToTheReleaseItPins(t *testing.T) {
	t.Parallel()
	pinnedGoMod := func(require string) string {
		return "module github.com/sjawhar/legion/tools/pinned/golangci-lint\n\ngo 1.26.0\n" + require
	}
	for _, tc := range []struct {
		name, goMod string
		// want is what the refusal holds, none where the release is the pinned one.
		want []string
	}{
		{"the pinned release", pinnedGoMod("\nrequire " + golangciModulePath + " v2.15.0\n"), nil},
		{"another release", pinnedGoMod("\nrequire (\n\t" + golangciModulePath + " v2.14.0\n\tgithub.com/example/other v1.0.0\n)\n"),
			[]string{golangciModule + "/go.mod builds golangci-lint v2.14.0", golangciPinFile + " pins v2.15.0", "move the two together"}},
		{"no requirement of golangci-lint", pinnedGoMod(""),
			[]string{golangciModule + "/go.mod builds golangci-lint no release", golangciPinFile + " pins v2.15.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := lintRepo(t)
			putFiles(t, root, map[string]string{golangciModule + "/go.mod": tc.goMod})
			repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
			if err != nil {
				t.Fatal(err)
			}
			err = pinnedGolangci(repo)
			if tc.want == nil {
				if err != nil {
					t.Errorf("pinnedGolangci: %v; want nil for the pinned release", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("pinnedGolangci gives nil; want a refusal holding %q", tc.want)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("pinnedGolangci says %q; want it to hold %q", err, part)
				}
			}
			// build-golangci-lint and lint, with no --golangci-lint, refuse before they build.
			exe := filepath.Join(t.TempDir(), golangciName)
			for _, args := range [][]string{{"build-golangci-lint", exe}, {"lint"}} {
				status, stdout, stderr := runCommandOutput(t, root, args...)
				if status != 1 || !strings.Contains(stderr, tc.want[0]) || strings.Contains(stdout, "building golangci-lint") {
					t.Errorf("%q exits %d, prints %q and says %q; want 1, %q, and no build", args, status, stdout, stderr, tc.want[0])
				}
			}
			if _, err := os.Stat(exe); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("build-golangci-lint left %s (%v); want no executable", exe, err)
			}
		})
	}
}

func TestLintRunsGolangciLintWithTheFilledCopy(t *testing.T) {
	t.Parallel()

	t.Run("a run with no finding", func(t *testing.T) {
		t.Parallel()
		root := lintRepo(t)
		exe, log, copied := lintStub(t, "2.15.0", "echo 'the stub found nothing'\n")
		before := treeBytes(t, root)
		status, stdout, stderr := runCommandOutput(t, root, "lint", "--golangci-lint", exe)
		if status != 0 || stderr != "" {
			t.Fatalf("lint exits %d: %s; want 0", status, stderr)
		}
		if want := "golangci-lint: " + exe + ", version 2.15.0\nthe stub found nothing\nthe stub found nothing\n"; stdout != want {
			t.Errorf("lint prints %q; want the executable, its version and the stub's output of each of its two runs, %q", stdout, want)
		}
		if after := treeBytes(t, root); !maps.Equal(before, after) {
			t.Errorf("lint changed the checkout")
		}

		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		calls := strings.Split(strings.TrimSuffix(string(data), "\n\n"), "\n\n")
		envoy, err := filepath.EvalSymlinks(filepath.Join(root, tables.EnvoyTree))
		if err != nil {
			t.Fatal(err)
		}
		repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
		if err != nil {
			t.Fatal(err)
		}
		patterns, err := loadingPatterns(repo)
		if err != nil {
			t.Fatal(err)
		}
		// The untagged run lints the production build; the second, with testhooks, the test hooks'
		// own files.
		builds := [][]string{nil, {"--build-tags", "testhooks"}}
		if len(calls) != len(builds) {
			t.Fatalf("the stub ran %d times: %q; want one run for each build, %q", len(calls), calls, builds)
		}
		for i, build := range builds {
			lines := strings.Split(calls[i], "\n")
			if len(lines) < 5+len(build) || lines[0] != envoy || lines[1] != "run" || lines[2] != "-c" || !slices.Equal(lines[4:4+len(build)], build) {
				t.Fatalf("run %d of the stub ran as %q; want run -c <file> %q <patterns> in %s", i+1, lines, build, envoy)
			}
			if file := lines[3]; strings.HasPrefix(file, root) || strings.HasPrefix(file, envoy) {
				t.Errorf("-c names %s, inside the checkout; want a temporary file", file)
			} else if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("-c names %s, which is there after lint: %v; want it removed", file, err)
			}
			if got := lines[4+len(build):]; len(patterns) < 4 || !slices.Equal(got, patterns) {
				t.Errorf("run %d of the stub got the patterns %q; want those that patterns prints, %q", i+1, got, patterns)
			}
		}

		filled, err := os.ReadFile(copied)
		if err != nil {
			t.Fatal(err)
		}
		m, err := buildModel(repo)
		if err != nil {
			t.Fatal(err)
		}
		want, err := fillSections(lintFile, []byte(handLintFile), m.Rules, m.Exclusions)
		if err != nil {
			t.Fatal(err)
		}
		if string(filled) != string(want) {
			t.Errorf("the file that -c names is\n%s\nwant the committed file with the sections that fillSections prints for write's model:\n%s", filled, want)
		}
		sections, err := readSections(lintFile, filled)
		if err != nil {
			t.Fatal(err)
		}
		if len(sections.rules) == 0 || len(sections.exclusions) == 0 {
			t.Errorf("the file that -c names holds %d rules and %d exclusions between its markers; want both sections filled", len(sections.rules), len(sections.exclusions))
		}
		if got := outsideMarkers(string(filled)); got != handLintFile {
			t.Errorf("the file that -c names is, outside its markers,\n%s\nwant the committed file:\n%s", got, handLintFile)
		}
	})

	for _, tc := range []struct {
		name, then string
		// want is the text that lint's stdout and its error each hold.
		stdout, stderr string
	}{
		{"a run with a finding", "echo 'internal/dispatch/asks/asks.go:3:8: a finding (depguard)'\nexit 1\n",
			"internal/dispatch/asks/asks.go:3:8: a finding (depguard)", "golangci-lint reports the findings above"},
		{"a run that fails", "echo 'Error: cannot read the config' >&2\nexit 3\n", "Error: cannot read the config", "golangci-lint exited 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := lintRepo(t)
			exe, _, _ := lintStub(t, "2.15.0", tc.then)
			status, stdout, stderr := runCommandOutput(t, root, "lint", "--golangci-lint="+exe)
			if status != 1 || !strings.Contains(stdout, tc.stdout) || !strings.Contains(stderr, tc.stderr) {
				t.Errorf("lint exits %d, prints %q and says %q; want 1, the stub's output %q and %q", status, stdout, stderr, tc.stdout, tc.stderr)
			}
		})
	}

	t.Run("a package missing from the markers", func(t *testing.T) {
		t.Parallel()
		root := lintRepo(t)
		removeFiles(t, root, fixtureMarkers+"/internal--cistore")
		exe, log, _ := lintStub(t, "2.15.0", "exit 0\n")
		status, stdout, stderr := runCommandOutput(t, root, "lint", "--golangci-lint", exe)
		if want := tables.EnvoyTree + "/internal/cistore: the second list covers it and the first does not"; status != 1 || !strings.Contains(stderr, "check found") || !strings.Contains(stderr, want) {
			t.Errorf("lint exits %d: %s; want 1, with check naming %q", status, stderr, want)
		}
		if _, err := os.Stat(log); err != nil || !strings.Contains(stdout, "golangci-lint: "+exe) {
			t.Errorf("the stub ran golangci-lint run: %v, and lint printed %q; want golangci-lint run after the check that failed", err, stdout)
		}
	})

	t.Run("two markers whose patterns are swapped, with and without --exact", func(t *testing.T) {
		t.Parallel()
		root := lintRepo(t)
		swapMarkers(t, root)
		exe, _, _ := lintStub(t, "2.15.0", "exit 0\n")
		if status, stderr := runCommand(t, root, "lint", "--golangci-lint", exe); status != 0 {
			t.Errorf("lint exits %d: %s; want 0, as check passes", status, stderr)
		}
		status, stderr := runCommand(t, root, "lint", "--golangci-lint", exe, "--exact")
		if want := lintPackagesDir + "/cmd--dispatch differs from the marker that write writes"; status != 1 || !strings.Contains(stderr, want) {
			t.Errorf("lint --exact exits %d: %s; want 1, naming %q as check --exact does", status, stderr, want)
		}
	})

	type refusal struct {
		name    string
		version string
		// after changes the fixture after write ran.
		after func(t *testing.T, root string)
		want  []string
	}
	refusals := []refusal{
		{name: "another release of golangci-lint", version: "2.14.0", want: []string{"is the release 2.14.0", "pins v2.15.0"}},
		{name: "notes with an order problem", version: "2.15.0", after: func(t *testing.T, root string) {
			modules := checkModules()
			modules["asks"].deps = append(modules["asks"].deps, "dispatch-posts")
			putFiles(t, root, moduleNotes(modules))
		}, want: []string{"the depends_on edges of the module notes make a cycle: dispatch-asks -> dispatch-posts -> dispatch-asks", "golangci-lint did not run"}},
		{name: "a rule written by hand with the name of a rule that lint fills in", version: "2.15.0", after: func(t *testing.T, root string) {
			editText(t, root, fixtureLint, func(text string) string {
				return strings.Replace(text, "        hand-written-before:\n", "        "+orderPrefix+"lib:\n", 1)
			})
		}, want: []string{lintFile + " does not read as YAML once written", orderPrefix + "lib", "golangci-lint did not run"}},
		{name: "markers that load no package", version: "2.15.0", after: func(t *testing.T, root string) {
			editList(t, root, func(string) string { return "./internal/dispatch/zzgone/...\n" })
		}, want: []string{"hold no pattern that covers a package, so the lint would load nothing"}},
	}
	for _, marker := range []string{rulesSection.begin, rulesSection.end, exclusionsSection.begin, exclusionsSection.end} {
		refusals = append(refusals, refusal{name: "a lint file without " + marker, version: "2.15.0", after: func(t *testing.T, root string) {
			editText(t, root, fixtureLint, func(text string) string {
				var kept []string
				for line := range strings.Lines(text) {
					if strings.TrimSpace(line) != marker {
						kept = append(kept, line)
					}
				}
				return strings.Join(kept, "")
			})
		}, want: []string{lintFile, marker, "absent", "golangci-lint did not run"}})
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := lintRepo(t)
			if tc.after != nil {
				tc.after(t, root)
			}
			exe, log, _ := lintStub(t, tc.version, "exit 0\n")
			before := treeBytes(t, root)
			status, stderr := runCommand(t, root, "lint", "--golangci-lint", exe)
			if status != 1 {
				t.Errorf("lint exits %d: %s; want 1", status, stderr)
			}
			for _, part := range tc.want {
				if !strings.Contains(stderr, part) {
					t.Errorf("lint says %q; want it to hold %q", stderr, part)
				}
			}
			if _, err := os.Stat(log); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the stub ran golangci-lint run (%v); want lint to refuse before it", err)
			}
			if after := treeBytes(t, root); !maps.Equal(before, after) {
				t.Errorf("a lint that refused changed the checkout")
			}
		})
	}
}
