package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const task3PackageDir = "vendor/packages/dep"

const task3PackageLakefile = `name = "quartz"

[[require]]
name = "dep"
path = "vendor/packages/dep"

[[lean_lib]]
name = "Quartz"
`

const task3PackageManifest = `{
  "version": "1.3.0",
  "packagesDir": ".lake/packages",
  "packages": [
    {"type": "path", "scope": "", "name": "dep", "manifestFile": "lake-manifest.json",
     "inherited": false, "dir": "vendor/packages/dep", "copy": false, "configFile": "lakefile.toml"}
  ],
  "name": "quartz",
  "lakeDir": ".lake",
  "fixedToolchain": false
}
`

const task3LakeLog = `case " $* " in
    *' --no-build '*) printf '%s\n' checked >> "$lake_log" ;;
    *' build '*) printf '%s\n' built >> "$lake_log" ;;
esac
`

func TestLayerRestoreSkipsSetupJSON(t *testing.T) {
	h := task3History(t, nil)
	root := task3BuildFixture(t, h, nil)
	layer := task3Layer(t, root, []string{".lake"}, map[string]string{".lake/a.olean": "keep", ".lake/a.setup.json": "omit"})
	entry := task3EnvironmentAt(h, h.base)
	task3SetImage(t, &entry, layer)
	log := filepath.Join(t.TempDir(), "layer.log")
	lake := task3LakeScript(t, log, `case " $* " in
    *' --no-build '*)
        test "$(cat .lake/a.olean)" = keep || exit 23
        test ! -e .lake/a.setup.json || exit 24
        printf '%s\n' payload_checked >> "$lake_log"
        ;;
esac
`)
	config := task3CLIConfig{registry: task3Registry(t, entry), layers: map[string][]byte{entry.Layer: layer}, lakeBin: lake}
	row := task3Land(t, h, map[string]string{task3Witness: task3Clean}, config)
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
	task3WantLog(t, log, "checked", "payload_checked")
}

func TestLayerRefusedWhenStaleListIsWider(t *testing.T) {
	h := task3History(t, map[string]string{
		"Quartz.lean":           "import Quartz.Unchanged\n",
		"Quartz/Unchanged.lean": "def untouched := 1\n",
	})
	root := task3BuildFixture(t, h, nil)
	artifact := filepath.Join(root, ".lake/build/lib/lean/Quartz/Unchanged.olean")
	if err := os.Remove(artifact); err != nil {
		t.Fatalf("plant missing output for unchanged module: %v", err)
	}
	layer := task3Layer(t, root, []string{".lake"}, map[string]string{".lake/rejected.marker": "layer"})
	entry := task3EnvironmentAt(h, h.base)
	task3SetImage(t, &entry, layer)
	log := filepath.Join(t.TempDir(), "layer.log")
	lake := task3LakeScript(t, log, `case " $* " in
    *' --no-build '*)
        test -f .lake/rejected.marker || exit 25
        printf '%s\n' tried_layer >> "$lake_log"
        "$real_lake" "$@" > "$lake_log.stdout" 2> "$lake_log.stderr"
        status=$?
        printf '%s\n' "$status" > "$lake_log.status"
        cat "$lake_log.stdout"
        cat "$lake_log.stderr" >&2
        exit "$status"
        ;;
    *' build '*)
        test ! -e .lake/rejected.marker || exit 26
        printf '%s\n' clean_build >> "$lake_log"
        ;;
esac
`)
	config := task3CLIConfig{registry: task3Registry(t, entry), layers: map[string][]byte{entry.Layer: layer}, lakeBin: lake}
	row := task3Land(t, h, map[string]string{task3Witness: task3Clean}, config)
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
	task3WantLog(t, log, "checked", "tried_layer", "built", "clean_build")
	status, err := os.ReadFile(log + ".status")
	if err != nil || strings.TrimSpace(string(status)) == "0" {
		t.Fatalf("want real Lake to refuse the stale layer, status %q: %v", status, err)
	}
	stdout, outErr := os.ReadFile(log + ".stdout")
	stderr, errErr := os.ReadFile(log + ".stderr")
	if err := errors.Join(outErr, errErr); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stdout, []byte("Quartz.Unchanged")) && !bytes.Contains(stderr, []byte("Quartz.Unchanged")) {
		t.Fatalf("Lake did not report the unchanged module as stale:\n%s\n%s", stdout, stderr)
	}
}

func TestChildEnvironmentHasNoSecrets(t *testing.T) {
	secrets := []string{"GITHUB_TOKEN", "EVENT_JOBS_CLICKHOUSE_PASSWORD"}
	controlEnv := []string{"PATH=" + os.Getenv("PATH")}
	for _, key := range secrets {
		t.Setenv(key, "fixture-value")
		controlEnv = append(controlEnv, key+"=fixture-value")
	}
	log := filepath.Join(t.TempDir(), "environment")
	lean := task3Script(t, `if [ "$1" = --run ] && [ "$3" = read ]; then
    env -0 | cut -z -d = -f 1 | tr '\000' '\n' > `+task3ShellQuote(log)+`
    printf '{"v":1,"file":"%s","module":"%s","header_errors":0,"errors":0,"import_ms":0,"elab_ms":0,"declarations":[{"kind":"theorem","name":"witness","const":"thm","count":0,"syntax_count":0}],"custom_command_theorems":[]}\n' "$4" "$5"
    exit
fi
exec `+task3ShellQuote(task3Tool(t, "lean"))+` "$@"
`)
	control := exec.CommandContext(t.Context(), lean, "--run", "Reader.lean", "read", task3Witness, "Quartz.Witness", "{}")
	control.Env = controlEnv
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("run reader environment control: %v\n%s", err, out)
	}
	for _, key := range secrets {
		if !slices.Contains(task3EnvKeys(t, log), key) {
			t.Fatalf("reader control could not observe planted %s", key)
		}
	}
	h := task3History(t, nil)
	row := task3Land(t, h, map[string]string{task3Witness: task3Clean}, task3CLIConfig{leanBin: lean})
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
	keys := task3EnvKeys(t, log)
	if !slices.Contains(keys, "PATH") {
		t.Fatalf("no PATH in reader environment (read %d keys)", len(keys))
	}
	for _, key := range secrets {
		if slices.Contains(keys, key) {
			t.Errorf("reader inherited %s", key)
		}
	}
}

func TestWriterRetainsRestoredLakeTreeAcrossRuns(t *testing.T) {
	h := task3History(t, nil)
	entry := task3EnvironmentAt(h, h.base)
	const layerOnly = ".lake/verified-layer-only"
	layer := task3Layer(t, task3BuildFixture(t, h, nil), []string{".lake"}, map[string]string{layerOnly: "retained from OCI"})
	task3SetImage(t, &entry, layer)
	log := filepath.Join(t.TempDir(), "layer.log")
	config := task3CLIConfig{
		lakeBin: task3LakeScript(t, log, `case " $* " in
  *' --no-build '*) ;;
  *' Quartz '*) printf '%s\n' 'unexpected cold build' >> "$lake_log" ;;
esac
`),
		registry: task3Registry(t, entry), layers: map[string][]byte{entry.Layer: layer},
		layerLog: log, keptWriterDir: t.TempDir(),
	}
	before := h.remote.commitOn(h.base, factsAt(1), "Change the root module", map[string]string{
		"Quartz.lean": "-- The root module changed after the layer was built.\n",
	})
	first := h.remote.commitOn(before, factsAt(2), "Add the first theorem", map[string]string{task3Witness: task3Clean})
	const secondFile = "Quartz/Other.lean"
	second := h.remote.commitOn(first, factsAt(3), "Add the second theorem", map[string]string{
		secondFile: "theorem other : True := True.intro\n",
	})

	row := task3ReadRows(t, h, config, task3Pair{before, first})[0]
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
	expectRestores := func(want int) {
		t.Helper()
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "unexpected cold build\n") {
			t.Fatalf("the expected restored tree fell back to a cold library build: %s", data)
		}
		if n := strings.Count(string(data), entry.Layer+"\n"); n != want {
			t.Fatalf("restored the Lake layer %d times, want %d across writer runs", n, want)
		}
	}
	expectRestores(1)
	row = task3ReadRows(t, h, config, task3Pair{first, second})[0]
	task3RequireAddedDecl(t, row, secondFile, "theorem", "other", 0)
	expectRestores(1)

	markers, err := filepath.Glob(filepath.Join(config.keptWriterDir, "merge-proofs-trees", "*", "*", "ready"))
	if err != nil || len(markers) != 1 {
		t.Fatalf("expected one ready writer tree, got %v: %v", markers, err)
	}
	restored, err := os.ReadFile(filepath.Join(filepath.Dir(markers[0]), "tree", layerOnly))
	if err != nil || string(restored) != "retained from OCI" {
		t.Fatalf("layer-only file must be present in the checkout after a fresh writer opens it, got %q: %v", restored, err)
	}
	if err := os.Remove(markers[0]); err != nil {
		t.Fatal(err)
	}
	row = task3ReadRows(t, h, config, task3Pair{first, second})[0]
	task3RequireAddedDecl(t, row, secondFile, "theorem", "other", 0)
	expectRestores(2)
}

func TestLeanReadColdDiskExhaustionStopsBeforeRetry(t *testing.T) {
	h := task3History(t, nil)
	sha := h.remote.commitOn(h.base, factsAt(1), "Add a theorem", map[string]string{task3Witness: task3Clean})
	log := filepath.Join(t.TempDir(), "lake.log")
	lake := task3LakeScript(t, log, `case " $* " in
  *' Quartz '*) printf '%s\n' 'error: resource exhausted (error code: 28, no space left on device)' >&2; exit 1 ;;
esac
`)
	var rows bytes.Buffer
	err := task3RunCLIResult(t, h, []task3Pair{{h.base, sha}}, task3CLIConfig{lakeBin: lake},
		strings.NewReader(h.base+" "+sha+"\n"), &rows)
	if !errors.Is(err, syscall.ENOSPC) || rows.Len() != 0 {
		t.Fatalf("cold disk failure must abort without proof rows: %v, %s", err, &rows)
	}
	calls, err := os.ReadFile(log)
	if err != nil || string(calls) != "built\n" {
		t.Fatalf("must stop after the failing root-library build, got %q: %v", calls, err)
	}
}

func TestLeanReadColdSourceDiagnosticDoesNotAbort(t *testing.T) {
	h := task3History(t, nil)
	log := filepath.Join(t.TempDir(), "lake.log")
	lake := task3LakeScript(t, log, `case " $* " in
  *' Quartz '*) printf '%s\n' 'error: Quartz/Witness.lean:1:1: fixture: input/output error' >&2; exit 1 ;;
esac
`)
	row := task3Land(t, h, map[string]string{task3Witness: task3Clean}, task3CLIConfig{lakeBin: lake})
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
}

func TestReportedLakeDiskError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
		want   error
	}{
		// Both pinned Lake releases (r24 and r26) produced these build errors
		// when the corresponding faults were injected into a file flush.
		{"full device", "error: resource exhausted (error code: 28, no space left on device)\n", syscall.ENOSPC},
		{"hardware fault", "error: hardware fault (error code: 5)\n", syscall.EIO},
		{"disk quota", "error: unknown system error -122 (error code: 122)\n", syscall.EDQUOT},
		{"uncaught exception", "uncaught exception: resource exhausted (error code: 28, no space left on device)\n", syscall.ENOSPC},
		{"source diagnostic", "error: Quartz/Witness.lean:1:1: hardware fault (error code: 5)\n", nil},
		{"different error number", "error: hardware fault (error code: 28)\n", nil},
		{"different log level", "warning: hardware fault (error code: 5)\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reportedLakeDiskError([]byte(tc.output)); got != tc.want {
				t.Fatalf("disk error = %v, want %v", got, tc.want)
			}
		})
	}
}

func task3EnvKeys(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("reader never wrote its environment: %v", err)
	}
	return strings.Fields(string(data))
}

func TestLakePackagesMaterializedBeforeBuild(t *testing.T) {
	dep, first, _ := task3Dependency(t)
	for _, restored := range []bool{true, false} {
		name := "cold"
		if restored {
			name = "restored"
		}
		t.Run(name, func(t *testing.T) {
			h := task3PackageHistory(t, first)
			entry := task3EnvironmentAt(h, h.base)
			entry.PackageSources.Packages = []task3Package{task3PackagePin(dep, first)}
			layers := map[string][]byte{}
			log := filepath.Join(t.TempDir(), "lake.log")
			if restored {
				files := task3DependencyFiles()
				root := task3BuildFixture(t, h, files)
				layer := task3Layer(t, root, []string{".lake", task3PackageDir + "/.lake"}, nil)
				task3SetImage(t, &entry, layer)
				layers[entry.Layer] = layer
				source := task3Layer(t, "", nil, files)
				digest := task3Digest(source)
				entry.PackageSources.Layer = &digest
				layers[digest] = source
			}
			lake := task3LakeScript(t, log, `test -f vendor/packages/dep/lakefile.toml || exit 27
printf '%s\n' package_present >> "$lake_log"
`)
			lean := task3Script(t, `if [ "$2" = --run ] && [ "$4" = options ]; then
    test -f "$5/vendor/packages/dep/lakefile.toml" || exit 27
    printf '%s\n' options_package_present >> `+task3ShellQuote(log)+`
fi
exec `+task3ShellQuote(task3Tool(t, "lean"))+` "$@"
`)
			row := task3Land(t, h, map[string]string{task3Witness: "import Dep\ntheorem witness : True := available\n"}, task3CLIConfig{
				registry: task3Registry(t, entry), layers: layers, leanBin: lean, lakeBin: lake, layerLog: log,
			})
			task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)
			task3WantLog(t, log, "options_package_present")
			if restored {
				task3WantLog(t, log, *entry.PackageSources.Layer, "checked", "package_present")
			} else {
				task3WantLog(t, log, "built", "package_present")
			}
		})
	}
}

func TestMissingLakePackageIsEnvironmentUnavailable(t *testing.T) {
	dep, first, _ := task3Dependency(t)
	h := task3PackageHistory(t, first)
	sha := h.remote.commitOn(h.base, factsAt(1), "Add two clients", map[string]string{
		task3Witness:              "import Dep\ntheorem witness : True := available\n",
		"Quartz/Independent.lean": "theorem independent : True := True.intro\n",
	})
	entry := task3EnvironmentAt(h, h.base)
	missing := task3PackagePin(dep, first)
	missing.URL += ".missing"
	entry.PackageSources.Packages = []task3Package{missing}
	pair := task3Pair{h.base, sha}
	row := task3ReadRows(t, h, task3CLIConfig{registry: task3Registry(t, entry)}, pair)[0]
	if len(row.files) != 2 {
		t.Fatalf("want the two affected files: %s", row.Files)
	}
	for _, path := range []string{task3Witness, "Quartz/Independent.lean"} {
		got := task3FindFile(t, row, path)
		if got.Status != "added" || got.OldPath != "" || got.Before != nil {
			t.Fatalf("want added file identity for %s: %s", path, row.Files)
		}
		task3RequireUncertain(t, row, got, "after", "lean_environment_unavailable")
	}
	entry.PackageSources.Packages = []task3Package{task3PackagePin(dep, first)}
	control := task3ReadRows(t, h, task3CLIConfig{registry: task3Registry(t, entry)}, pair)[0]
	for _, path := range []string{task3Witness, "Quartz/Independent.lean"} {
		got := task3FindFile(t, control, path)
		task3RequireComplete(t, control, got)
		if got.After == nil || *got.After != 0 {
			t.Fatalf("present package control want a certain count of zero: %s", control.Files)
		}
	}
}

func TestEnvKeyIncludesPackagePins(t *testing.T) {
	dep, first, second := task3Dependency(t)
	h := task3PackageHistory(t, first)
	initial := h.remote.commitOn(h.base, factsAt(1), "Read first package pin", map[string]string{
		task3Witness: "import Dep\ntheorem witness : True := available\n",
	})
	next := h.remote.commitOn(initial, factsAt(2), "Change package pin", map[string]string{
		"vendor/fetch-packages.sh": "#!/bin/sh\n# Pinned dep " + second + "\n",
		task3Witness:               "import Dep\ntheorem witness : (0 : Nat) = 0 := available\n",
	})
	oldEntry := task3EnvironmentAt(h, h.base)
	oldEntry.PackageSources.Packages = []task3Package{task3PackagePin(dep, first)}
	newEntry := task3EnvironmentAt(h, next)
	newEntry.PackageSources.Packages = []task3Package{task3PackagePin(dep, second)}
	if oldEntry.FetchBlob == nil || newEntry.FetchBlob == nil || *oldEntry.FetchBlob == *newEntry.FetchBlob {
		t.Fatal("fixture did not change the Git blob for the package pins")
	}
	log := filepath.Join(t.TempDir(), "lake.log")
	lake := task3LakeScript(t, log, `case " $* " in
    *' build '*)
        case "$(cat vendor/packages/dep/version)" in
            first)
                mkdir -p .lake || exit 28
                touch .lake/first-pin.marker || exit 28
                printf '%s\n' first_pin >> "$lake_log"
                ;;
            second)
                test ! -e .lake/first-pin.marker || exit 28
                printf '%s\n' second_pin >> "$lake_log"
                ;;
            *) exit 28 ;;
        esac
        ;;
esac
`)
	pairs := []task3Pair{{h.base, initial}, {initial, next}}
	rows := task3ReadRows(t, h, task3CLIConfig{registry: task3Registry(t, oldEntry, newEntry), lakeBin: lake}, pairs...)
	task3RequireAddedDecl(t, rows[0], task3Witness, "theorem", "witness", 0)
	got := task3OnlyFile(t, rows[1], task3Witness, task3Witness, "modified")
	task3RequireComplete(t, rows[1], got)
	if got.Before == nil || *got.Before != 0 || got.After == nil || *got.After != 0 || task3DeclCount(t, got, "after", "theorem", "witness") != 0 {
		t.Fatalf("want both versions certain in their own environment: %s", rows[1].Files)
	}
	task3WantLog(t, log, "first_pin", "second_pin")
	unreviewed := task3ReadRows(t, h, task3CLIConfig{registry: task3Registry(t, oldEntry)}, task3Pair{h.base, next})[0]
	task3RequireUncertain(t, unreviewed, task3FindFile(t, unreviewed, task3Witness), "after", "lean_environment_unavailable")
}

func TestEnvironmentKeyReadOncePerPass(t *testing.T) {
	h := task3History(t, nil)
	same := h.remote.commitOn(h.base, factsAt(1), "Add a theorem", map[string]string{task3Witness: task3Clean})
	t.Setenv("EVENT_JOBS_LEAN_WORK", t.TempDir())
	t.Setenv("EVENT_JOBS_LEAN_ENVIRONMENTS", task3Registry(t, task3EnvironmentAt(h, h.base)))
	env, err := newLeanEnvFromSettings()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.close(); err != nil {
			t.Error(err)
		}
	})
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "git.log")
	env.git.git = task3Script(t, "printf '%s\\n' \"$*\" >> "+task3ShellQuote(log)+"\nexec "+task3ShellQuote(git)+" \"$@\"\n")
	shallow := filepath.Join(t.TempDir(), "shallow")
	h.remote.git(h.remote.work, nil, "clone", "--quiet", "--shared", "--no-checkout", h.remote.work, shallow)
	if err := os.WriteFile(filepath.Join(shallow, ".git", "shallow"), []byte(h.base+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, pass := range []struct {
		dir  string
		want int
	}{{h.remote.work, 2}, {h.remote.work, 4}, {shallow, 8}} {
		read := &repoRead{dir: pass.dir, repo: codeRepository{name: h.remote.work}}
		_, environments := env.resolvePairs(t.Context(), read, []mergePair{{FirstParent: h.base, SHA: same}})
		for _, commit := range []string{h.base, same} {
			if got := environments[commit]; got.reason != "" || got.entry == nil {
				t.Fatalf("pass %d: %s must resolve to the registered environment, got reason %q", i+1, commit, got.reason)
			}
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(calls), "ls-tree"); n != pass.want {
			t.Fatalf("after pass %d the environment files were read %d times, want %d:\n%s", i+1, n, pass.want, calls)
		}
	}
}

type task3Package struct {
	Dir    string `json:"dir"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
}

type task3PackageSources struct {
	Layer    *string        `json:"layer"`
	Packages []task3Package `json:"packages"`
}

type task3Environment struct {
	Repository     string              `json:"repository"`
	Toolchain      string              `json:"toolchain"`
	LakefileBlobs  []string            `json:"lakefile_blobs"`
	ManifestBlob   string              `json:"manifest_blob"`
	FetchBlob      *string             `json:"fetch_script_blob"`
	PackageSources task3PackageSources `json:"package_sources"`
	Image          string              `json:"image"`
	Layer          string              `json:"layer"`
	StartCommit    string              `json:"start_commit"`
	Libraries      []string            `json:"libraries"`
}

func task3EnvironmentAt(h *proofHistory, commit string) task3Environment {
	r := h.remote
	paths := []string{"lake-manifest.json", "lakefile.lean", "lakefile.toml", "vendor/fetch-packages.sh", "Kernel.lean", "Batteries/Tactic/Lemma.lean"}
	blobs := map[string]string{}
	for line := range strings.Lines(r.git(r.work, nil, append([]string{"ls-tree", commit, "--"}, paths...)...)) {
		meta, path, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		blobs[path] = strings.Fields(meta)[2]
	}
	blob := func(path string) string { return blobs[path] }
	entry := task3Environment{
		Repository: r.work, Toolchain: strings.TrimSpace(r.git(r.work, nil, "show", commit+":lean-toolchain")),
		LakefileBlobs: []string{}, ManifestBlob: blob("lake-manifest.json"), StartCommit: commit,
		PackageSources: task3PackageSources{Packages: []task3Package{}}, Libraries: []string{"Quartz"},
	}
	for _, path := range []string{"lakefile.lean", "lakefile.toml"} {
		if id := blob(path); id != "" {
			entry.LakefileBlobs = append(entry.LakefileBlobs, id)
		}
	}
	if id := blob("vendor/fetch-packages.sh"); id != "" {
		entry.FetchBlob = &id
	}
	if blob("Kernel.lean") != "" {
		entry.Libraries = []string{"Kernel"}
	}
	if blob("Batteries/Tactic/Lemma.lean") != "" {
		entry.Libraries = append(entry.Libraries, "Batteries")
	}
	return entry
}

func task3Registry(t *testing.T, entries ...task3Environment) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "environments.json")
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func task3RunCLI(t *testing.T, h *proofHistory, pairs []task3Pair, config task3CLIConfig, in io.Reader, out io.Writer) {
	t.Helper()
	if err := task3RunCLIResult(t, h, pairs, config, in, out); err != nil {
		t.Fatal(err)
	}
}

func task3RunCLIResult(t *testing.T, h *proofHistory, pairs []task3Pair, config task3CLIConfig, in io.Reader, out io.Writer) error {
	t.Helper()
	if config.registry == "" {
		seen := map[string]bool{}
		var entries []task3Environment
		for _, pair := range pairs {
			for _, sha := range []string{pair.parent, pair.sha} {
				entry := task3EnvironmentAt(h, sha)
				key := entry.Toolchain + " " + strings.Join(entry.LakefileBlobs, " ") + " " + entry.ManifestBlob
				if !seen[key] {
					entries = append(entries, entry)
					seen[key] = true
				}
			}
		}
		config.registry = task3Registry(t, entries...)
	}
	t.Setenv("EVENT_JOBS_LEAN_WORK", t.TempDir())
	t.Setenv("EVENT_JOBS_LEAN_READERS", fmt.Sprint(max(config.readers, 1)))
	t.Setenv("EVENT_JOBS_LEAN_TREES", "1")
	t.Setenv("EVENT_JOBS_LEAN_ENVIRONMENTS", config.registry)
	makeReader := newLeanEnvFromSettings
	if config.keptWriterDir != "" {
		makeReader = func() (*leanEnv, error) { return newWriterLeanEnvFromSettings(config.keptWriterDir) }
	}
	env, err := makeReader()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := env.close(); err != nil {
			t.Error(err)
		}
	}()
	dir := task3ToolchainDir(t, config)
	env.toolchainFor = func(pin string) (leanToolchain, bool) {
		toolchain, ok := leanToolchainFor(pin)
		if ok && pin == task3R24 {
			toolchain.Dir = dir
		}
		return toolchain, ok
	}
	if config.readerTimeout > 0 {
		env.readerTimeout = config.readerTimeout
	}
	env.openLayer = func(_ context.Context, image, digest string) (io.ReadCloser, string, error) {
		data, ok := config.layers[digest]
		if !ok {
			return nil, "", fmt.Errorf("fixture has no layer %s in %s", digest, image)
		}
		if config.layerLog != "" {
			log, err := os.OpenFile(config.layerLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, "", err
			}
			_, err = fmt.Fprintln(log, digest)
			if err := errors.Join(err, log.Close()); err != nil {
				return nil, "", err
			}
		}
		return io.NopCloser(bytes.NewReader(data)), "application/vnd.oci.image.layer.v1.tar+gzip", nil
	}
	return runMergeProofsWithEnv(t.Context(), h.remote.work, in, out, env)
}

func task3ToolchainDir(t *testing.T, config task3CLIConfig) string {
	t.Helper()
	leanPath, err := filepath.EvalSymlinks(task3Tool(t, "lean"))
	if err != nil {
		t.Fatal(err)
	}
	sysroot := filepath.Dir(filepath.Dir(leanPath))
	if config.leanBin == "" && config.lakeBin == "" {
		return sysroot
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []struct{ name, override string }{{"lean", config.leanBin}, {"lake", config.lakeBin}} {
		target := tool.override
		if target == "" {
			target = task3Tool(t, tool.name)
		}
		if err := os.Symlink(target, filepath.Join(bin, tool.name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"include", "lib", "share", "src"} {
		if err := os.Symlink(filepath.Join(sysroot, path), filepath.Join(dir, path)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func task3LakeScript(t *testing.T, log, extra string) string {
	t.Helper()
	return task3Script(t, "lake_log="+task3ShellQuote(log)+"\nreal_lake="+task3ShellQuote(task3Tool(t, "lake"))+"\n"+task3LakeLog+extra+"exec \"$real_lake\" \"$@\"\n")
}

func task3WantLog(t *testing.T, path string, inOrder ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Lake invocation log: %v", err)
	}
	lines := strings.Fields(string(data))
	for _, event := range inOrder {
		i := slices.Index(lines, event)
		if i < 0 {
			t.Fatalf("Lake log = %q, want %v in order, missing %q", data, inOrder, event)
		}
		lines = lines[i+1:]
	}
}

func task3BuildFixture(t *testing.T, h *proofHistory, dependencies map[string]string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "warm")
	r := h.remote
	r.git(r.work, nil, "clone", "--quiet", "--no-local", "--no-checkout", r.work, root)
	r.git(root, nil, "checkout", "--quiet", "--detach", h.base)
	task3WriteDependency(t, root, dependencies)
	cmd := exec.CommandContext(t.Context(), task3Tool(t, "lake"), "build", "Quartz")
	cmd.Dir = root
	cmd.Env = gitTestEnvironment(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build tiny warm-layer fixture: %v\n%s", err, out)
	}
	return root
}

func task3Layer(t *testing.T, root string, dirs []string, extras map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	compressed := gzip.NewWriter(&buf)
	archive := tar.NewWriter(compressed)
	for _, dir := range dirs {
		err := fs.WalkDir(os.DirFS(root), dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("unexpected non-regular layer fixture %s", path)
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			header, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			header.Name = path
			content, err := os.ReadFile(filepath.Join(root, path))
			if err != nil {
				return err
			}
			if err := archive.WriteHeader(header); err != nil {
				return err
			}
			_, err = archive.Write(content)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(extras)) {
		text := extras[path]
		if err := archive.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(archive, text); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), compressed.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func task3Digest(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }

func task3SetImage(t *testing.T, entry *task3Environment, layer []byte) {
	t.Helper()
	entry.Layer = task3Digest(layer)
	entry.Image = "registry.example/fixture/image@" + task3Digest([]byte("fixture manifest"))
}

func task3PackageHistory(t *testing.T, pin string) *proofHistory {
	t.Helper()
	return task3History(t, map[string]string{
		"lakefile.toml":            task3PackageLakefile,
		"lake-manifest.json":       task3PackageManifest,
		"Quartz.lean":              "import Dep\n",
		"vendor/fetch-packages.sh": "#!/bin/sh\n# Pinned dep " + pin + "\n",
	})
}

func task3DependencyFiles() map[string]string {
	return map[string]string{
		task3PackageDir + "/lakefile.toml": "name = \"dep\"\n\n[[lean_lib]]\nname = \"Dep\"\n",
		task3PackageDir + "/Dep.lean":      "theorem available : True := True.intro\n",
		task3PackageDir + "/version":       "first\n",
	}
}

func task3Dependency(t *testing.T) (*survivalRemote, string, string) {
	t.Helper()
	dep := newSurvivalRemote(t, "example/dep")
	files := map[string]string{}
	for path, text := range task3DependencyFiles() {
		files[strings.TrimPrefix(path, task3PackageDir+"/")] = text
	}
	first := dep.commit(factsAt(0), "First package version", files)
	second := dep.commit(factsAt(1), "Second package version", map[string]string{
		"Dep.lean": "theorem available : (0 : Nat) = 0 := rfl\n", "version": "second\n",
	})
	dep.push(second)
	dep.git(dep.work, nil, "push", "-q", dep.bare, first+":refs/tags/first")
	return dep, first, second
}

func task3PackagePin(dep *survivalRemote, sha string) task3Package {
	return task3Package{Dir: task3PackageDir, URL: "file://" + dep.bare, Commit: sha}
}

func task3WriteDependency(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMergeProofsRefusesAPairThatIsNoWholeObjectID(t *testing.T) {
	t.Parallel()
	for _, whole := range []string{strings.Repeat("a", 40), strings.Repeat("a", 64)} {
		for name, id := range map[string]string{
			"a capital letter": "A" + whole[1:],
			"one digit short":  whole[1:],
			"one digit long":   whole + "a",
			"no hex digit":     "g" + whole[1:],
		} {
			for _, pair := range []string{id + " " + whole, whole + " " + id} {
				err := runMergeProofsWithEnv(t.Context(), t.TempDir(), strings.NewReader(pair+"\n"), io.Discard, &leanEnv{})
				if err == nil || !strings.HasPrefix(err.Error(), "line 1: ") {
					t.Errorf("a pair with %s in a %d-digit id: %v, want its line refused", name, len(whole), err)
				}
			}
		}
	}
}

func TestMergeProofsTakesAKeptCommitIDInLowerCaseAlone(t *testing.T) {
	t.Parallel()
	source := mergeProofSource{Repository: "example/proofs", RepositoryID: 7}
	row := func(sha, firstParent string) error {
		kept := mergeProofStoreRow{Repo: source.Repository, RepositoryID: &source.RepositoryID, PRState: noPull, RunAt: factsAt(1).Format(millisLayout)}
		kept.SHA, kept.FirstParent, kept.Evidence, kept.Files = sha, firstParent, noProofSources, []mergeProofFile{}
		return kept.validate(source)
	}
	for _, whole := range []string{strings.Repeat("a", 40), strings.Repeat("a", 64)} {
		for place, take := range map[string]func(id string) error{
			"the pin of a Lake package": func(id string) error {
				return leanRegistryEntry{Sources: leanPackageSources{Packages: []leanPackagePin{
					{Dir: task3PackageDir, URL: "https://example.test/dep", Commit: id},
				}}}.validatePackages()
			},
			"an attempt of the journal": func(id string) error {
				dir := t.TempDir()
				data := fmt.Sprintf(`{"version":1,"attempts":{%q:{"count":1}}}`, id)
				if err := os.WriteFile(filepath.Join(dir, "merge-proofs-journal-7.json"), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := openMergeProofJournal(dir, source.RepositoryID)
				return err
			},
			"the commit of a stored row":       func(id string) error { return row(id, whole) },
			"the first parent of a stored row": func(id string) error { return row(whole, id) },
		} {
			for id, taken := range map[string]bool{whole: true, "A" + whole[1:]: false} {
				if err := take(id); (err == nil) != taken {
					t.Errorf("%s, %s: %v, want taken %t", place, id, err, taken)
				}
			}
		}
	}
}

func TestALeanEntryWhoseStartCommitCannotBeReadIsNamedInTheLog(t *testing.T) {
	h := task3History(t, nil)
	sha := h.remote.commitOn(h.base, factsAt(1), "Add a theorem", map[string]string{task3Witness: "theorem witness : True := True.intro\n"})
	if strings.ToUpper(h.base) == h.base {
		t.Fatalf("premise: the base commit %s holds no letter", h.base)
	}
	for name, start := range map[string]string{
		"a capital letter":              strings.ToUpper(h.base),
		"a commit that the clone lacks": strings.Repeat("1", 40),
	} {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			entry := task3EnvironmentAt(h, h.base)
			entry.StartCommit = start
			t.Setenv("EVENT_JOBS_LEAN_WORK", t.TempDir())
			t.Setenv("EVENT_JOBS_LEAN_READERS", "1")
			t.Setenv("EVENT_JOBS_LEAN_TREES", "1")
			t.Setenv("EVENT_JOBS_LEAN_ENVIRONMENTS", task3Registry(t, entry))
			env, err := newLeanEnvFromSettings()
			if err != nil {
				t.Fatal(err)
			}
			env.toolchainFor = func(pin string) (leanToolchain, bool) { return leanToolchain{Pin: pin}, true }
			var out bytes.Buffer
			err = runMergeProofsWithEnv(t.Context(), h.remote.work, strings.NewReader(h.base+" "+sha+"\n"), &out, env)
			if err := errors.Join(err, env.close()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), `"reason":"lean_environment_unavailable"`) {
				t.Errorf("the row of a commit whose only entry is refused = %s, want its environment unavailable", out.String())
			}
			if want := "repository=" + h.remote.work + " start_commit=" + start + " error="; !strings.Contains(logged.String(), want) {
				t.Errorf("the log names no refused entry, want %q in it:\n%s", want, logged.String())
			}
		})
	}
}
