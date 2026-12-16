package bussig

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

// kubeletDir lays dir out as the kubelet lays out a ConfigMap volume: the files in a directory of
// their own, ..data a link to that directory, and each name a link through ..data.
func kubeletDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	version := filepath.Join(dir, "..2026_12_20_00_00_00.000000001")
	if err := os.Mkdir(version, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, version, files)
	if err := os.Symlink(filepath.Base(version), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	for _, lane := range Lanes() {
		for _, name := range []string{lane.KeysName, lane.SignedFromName} {
			if err := os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// kubeletSwap replaces the files of a kubeletDir as the kubelet does: a new version directory, a
// ..data_tmp link to it, then a rename of ..data_tmp over ..data.
func kubeletSwap(t *testing.T, dir, version string, files map[string]string) {
	t.Helper()
	versionDir := filepath.Join(dir, version)
	if err := os.Mkdir(versionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, versionDir, files)
	if err := os.Symlink(version, filepath.Join(dir, "..data_tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
}

func TestTrustLoadsKeysAndCutoverFromItsDirectory(t *testing.T) {
	t.Parallel()
	a, b, d := testSigner(t, "github-a"), testSigner(t, "github-b"), testSigner(t, "dispatch")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"GITHUB_ENVELOPE_KEYS":        a.KeyID() + "," + b.KeyID() + "\n",
		"GITHUB_ENVELOPE_SIGNED_FROM": " 2026-12-20T00:00:00.250Z\n",
		"DISPATCH_EVENT_KEYS":         d.KeyID(),
		"DISPATCH_EVENT_SIGNED_FROM":  "",
	})
	trust, err := LoadTrust(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	github := trust.Lane(GitHubEnvelopes)
	if github.Keys.Len() != 2 || !github.SignedFrom.Equal(testCutover.Add(250*time.Millisecond)) {
		t.Errorf("github lane: %d keys, cutover %s; want 2 keys and %s", github.Keys.Len(), github.SignedFrom, testCutover.Add(250*time.Millisecond))
	}
	dispatch := trust.Lane(DispatchEvents)
	if dispatch.Keys.Len() != 1 || !dispatch.SignedFrom.IsZero() {
		t.Errorf("dispatch lane: %d keys, cutover %s; want 1 key and none", dispatch.Keys.Len(), dispatch.SignedFrom)
	}
	if len(trust.Revision) != 12 {
		t.Errorf("revision %q, want 12 hex characters", trust.Revision)
	}
	writeFiles(t, dir, map[string]string{"DISPATCH_EVENT_SIGNED_FROM": "2026-12-21T00:00:00Z"})
	changed, err := LoadTrust(dir)
	if err != nil {
		t.Fatalf("load after a change: %v", err)
	}
	if changed.Revision == trust.Revision {
		t.Errorf("a changed cutover kept revision %q", trust.Revision)
	}
}

func TestAMissingFileIsAnEmptyValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-a").KeyID()})
	trust, err := LoadTrust(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if trust.Lane(GitHubEnvelopes).Keys.Len() != 1 || !trust.Lane(GitHubEnvelopes).SignedFrom.IsZero() {
		t.Errorf("github lane %+v, want one key and no cutover", trust.Lane(GitHubEnvelopes))
	}
	if trust.Lane(DispatchEvents).Keys.Len() != 0 || !trust.Lane(DispatchEvents).SignedFrom.IsZero() {
		t.Errorf("dispatch lane %+v, want no key and no cutover", trust.Lane(DispatchEvents))
	}
}

func TestACutoverWithNoKeyIsRefusedAtLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"DISPATCH_EVENT_SIGNED_FROM": "2026-12-20T00:00:00Z"})
	if _, err := LoadTrust(dir); err == nil || !strings.Contains(err.Error(), "DISPATCH_EVENT_SIGNED_FROM") {
		t.Fatalf("load a cutover with no key: %v, want a refusal naming DISPATCH_EVENT_SIGNED_FROM", err)
	}
}

func TestATrustValueNotInItsFormIsRefused(t *testing.T) {
	t.Parallel()
	id := testSigner(t, "github-a").KeyID()
	for name, files := range map[string]map[string]string{
		"cutover with an offset":      {"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T01:00:00+01:00"},
		"cutover finer than a milli":  {"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00.0001Z"},
		"cutover with a comma":        {"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00,250Z"},
		"cutover with twelve digits":  {"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00.000000000001Z"},
		"cutover that is no time":     {"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "tomorrow"},
		"key in standard base64":      {"GITHUB_ENVELOPE_KEYS": strings.NewReplacer("-", "+", "_", "/").Replace(id) + "+/"},
		"key list with a short entry": {"DISPATCH_EVENT_KEYS": id + "," + id[:20]},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, files)
		if _, err := LoadTrust(dir); err == nil {
			t.Errorf("%s: loaded, want a refusal", name)
		}
	}
}

// A reload reads every file from the one generation ..data names, never through the names beside
// it, which the kubelet points at ..data but which a read can reach across a swap.
func TestAReloadReadsTheGenerationTheDataLinkNames(t *testing.T) {
	t.Parallel()
	a, b := testSigner(t, "github-a"), testSigner(t, "github-b")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"GITHUB_ENVELOPE_KEYS": a.KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"})
	kubeletSwap(t, dir, "..2026_12_20_00_01_00.000000002", map[string]string{"GITHUB_ENVELOPE_KEYS": b.KeyID()})
	trust, err := LoadTrust(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := trustSpec{"github": {seeds: []string{"github-b"}}}.trust(t)
	if trust.Revision != want.Revision {
		t.Fatalf("loaded %+v, want the generation ..data names: %+v", trust.Lane(GitHubEnvelopes), want.Lane(GitHubEnvelopes))
	}
}

func TestEachReloadReadsOneConfigMapGeneration(t *testing.T) {
	t.Parallel()
	enforcing := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-a").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"}
	counting := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-b").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": ""}
	whole := map[string]bool{
		trustSpec{"github": {seeds: []string{"github-a"}, signedFrom: testCutover}}.trust(t).Revision: true,
		trustSpec{"github": {seeds: []string{"github-b"}}}.trust(t).Revision:                          true,
	}
	dir := kubeletDir(t, enforcing)
	swapped := make(chan error, 1)
	go func() {
		previous := "..2026_12_20_00_00_00.000000001"
		for i := range 1000 {
			files := counting
			if i%2 == 1 {
				files = enforcing
			}
			version := fmt.Sprintf("..generation_%03d", i)
			if err := os.Mkdir(filepath.Join(dir, version), 0o700); err != nil {
				swapped <- err
				return
			}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(dir, version, name), []byte(text), 0o600); err != nil {
					swapped <- err
					return
				}
			}
			if err := os.Symlink(version, filepath.Join(dir, "..data_tmp")); err != nil {
				swapped <- err
				return
			}
			if err := os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")); err != nil {
				swapped <- err
				return
			}
			if err := os.RemoveAll(filepath.Join(dir, previous)); err != nil {
				swapped <- err
				return
			}
			previous = version
		}
		swapped <- nil
	}()
	for done := false; !done; {
		select {
		case err := <-swapped:
			if err != nil {
				t.Fatalf("swap a generation: %v", err)
			}
			done = true
		default:
		}
		trust, err := LoadTrust(dir)
		if err != nil {
			t.Fatalf("load across a swap: %v", err)
		}
		if !whole[trust.Revision] {
			t.Fatalf("loaded %+v, which no one generation holds", trust.Lane(GitHubEnvelopes))
		}
	}
}

func TestEachReloadReadsOneDirectoryAcrossItsReplacement(t *testing.T) {
	t.Parallel()
	enforcing := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-a").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"}
	counting := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-b").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": ""}
	whole := map[string]bool{
		trustSpec{"github": {seeds: []string{"github-a"}, signedFrom: testCutover}}.trust(t).Revision: true,
		trustSpec{"github": {seeds: []string{"github-b"}}}.trust(t).Revision:                          true,
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "trust")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, enforcing)
	replaced := make(chan error, 1)
	go func() {
		for i := range 1000 {
			files := counting
			if i%2 == 1 {
				files = enforcing
			}
			staging, old := filepath.Join(parent, fmt.Sprintf("staging_%03d", i)), filepath.Join(parent, fmt.Sprintf("old_%03d", i))
			if err := os.Mkdir(staging, 0o700); err != nil {
				replaced <- err
				return
			}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(staging, name), []byte(text), 0o600); err != nil {
					replaced <- err
					return
				}
			}
			for _, step := range []func() error{
				func() error { return os.Rename(dir, old) },
				func() error { return os.Rename(staging, dir) },
				func() error { return os.RemoveAll(old) },
			} {
				if err := step(); err != nil {
					replaced <- err
					return
				}
			}
		}
		replaced <- nil
	}()
	for done := false; !done; {
		select {
		case err := <-replaced:
			if err != nil {
				t.Fatalf("replace the directory: %v", err)
			}
			done = true
		default:
		}
		trust, err := LoadTrust(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("load across a replacement: %v", err)
		}
		if !whole[trust.Revision] {
			t.Fatalf("loaded %+v, which no one directory held", trust.Lane(GitHubEnvelopes))
		}
	}
}

// A writer outside Kubernetes may lay the directory out as the kubelet does but replace the
// generation ..data names under the same name, so a read that held the old one reads again.
func TestEachReloadReadsOneGenerationAcrossItsReplacement(t *testing.T) {
	t.Parallel()
	enforcing := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-a").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"}
	counting := map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-b").KeyID(), "GITHUB_ENVELOPE_SIGNED_FROM": ""}
	whole := map[string]bool{
		trustSpec{"github": {seeds: []string{"github-a"}, signedFrom: testCutover}}.trust(t).Revision: true,
		trustSpec{"github": {seeds: []string{"github-b"}}}.trust(t).Revision:                          true,
	}
	dir := kubeletDir(t, enforcing)
	generation := filepath.Join(dir, "..2026_12_20_00_00_00.000000001")
	replaced := make(chan error, 1)
	go func() {
		for i := range 1000 {
			files := counting
			if i%2 == 1 {
				files = enforcing
			}
			staging, old := filepath.Join(dir, fmt.Sprintf("..staging_%03d", i)), filepath.Join(dir, fmt.Sprintf("..old_%03d", i))
			if err := os.Mkdir(staging, 0o700); err != nil {
				replaced <- err
				return
			}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(staging, name), []byte(text), 0o600); err != nil {
					replaced <- err
					return
				}
			}
			for _, step := range []func() error{
				func() error { return os.Rename(generation, old) },
				func() error { return os.Rename(staging, generation) },
				func() error { return os.RemoveAll(old) },
			} {
				if err := step(); err != nil {
					replaced <- err
					return
				}
			}
		}
		replaced <- nil
	}()
	for done := false; !done; {
		select {
		case err := <-replaced:
			if err != nil {
				t.Fatalf("replace the generation: %v", err)
			}
			done = true
		default:
		}
		trust, err := LoadTrust(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("load across a replacement: %v", err)
		}
		if !whole[trust.Revision] {
			t.Fatalf("loaded %+v, which no one generation held", trust.Lane(GitHubEnvelopes))
		}
	}
}

func TestLosingTheWatchedParentIsLogged(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	dir := filepath.Join(parent, "trust")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	if _, err := WatchTrust(testwait.Context(t), dir, slog.New(slog.NewJSONHandler(&logs, nil))); err != nil {
		t.Fatalf("watch: %v", err)
	}
	if err := os.Rename(parent, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	logtest.AwaitLogged(t, &logs, "the line that says the trust watch is lost", TrustWatchLostLine, parent)
}

func TestAReplacedTrustDirectoryKeepsReloading(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "trust")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"DISPATCH_EVENT_KEYS": testSigner(t, "dispatch").KeyID()})
	var logs logtest.Buffer
	source, err := WatchTrust(testwait.Context(t), dir, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	first := source.Current()
	if err := os.Rename(dir, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	logtest.AwaitLogged(t, &logs, "the line that says the directory is gone", TrustDirGoneLine, dir)
	staging := filepath.Join(parent, "staging")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, staging, map[string]string{"GITHUB_ENVELOPE_KEYS": testSigner(t, "github-a").KeyID()})
	if err := os.Rename(staging, dir); err != nil {
		t.Fatal(err)
	}
	second := testwait.Until(t, "the trust of the directory put back", func() (Trust, bool) {
		current := source.Current()
		return current, current.Revision != first.Revision && current.Lane(GitHubEnvelopes).Keys.Len() == 1
	})
	writeFiles(t, parent, map[string]string{"keys": testSigner(t, "dispatch").KeyID()})
	if err := os.Rename(filepath.Join(parent, "keys"), filepath.Join(dir, "DISPATCH_EVENT_KEYS")); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a change inside the directory put back", func() (Trust, bool) {
		current := source.Current()
		return current, current.Revision != second.Revision
	})
}

// An overflow of the watch's queue may have dropped the replacement of the directory or of its
// parent, which ends that watch, so a watch error watches both again before it reads the directory.
func TestAWatchErrorWatchesTheDirectoryAndItsParentAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	source, err := watchTrust(testwait.Context(t), dir, slog.New(&logtest.Recorder{}), watcher)
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	first := source.Current()
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := watcher.Remove(path); err != nil {
			t.Fatalf("drop the watch of %s: %v", path, err)
		}
	}
	watcher.Errors <- fsnotify.ErrEventOverflow
	testwait.Until(t, "the directory and its parent watched again", func() ([]string, bool) {
		watched := watcher.WatchList()
		return watched, slices.Contains(watched, dir) && slices.Contains(watched, filepath.Dir(dir))
	})
	staged := filepath.Join(t.TempDir(), "keys")
	writeFiles(t, filepath.Dir(staged), map[string]string{"keys": testSigner(t, "dispatch").KeyID()})
	if err := os.Rename(staged, filepath.Join(dir, "DISPATCH_EVENT_KEYS")); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the trust of a change after the watch error", func() (Trust, bool) {
		current := source.Current()
		return current, current.Revision != first.Revision
	})
}

func TestANamedPipeIsRefusedAsATrustDirectory(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "trust")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	testwait.Returns(t, "a load of a named pipe", func() { _, err = LoadTrust(fifo) })
	if err == nil {
		t.Fatal("loaded a named pipe as a trust directory")
	}
}

func TestAMissingTrustDirectoryIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := LoadTrust(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("loaded a directory that does not exist")
	}
}

func TestAConfigMapSwapReloadsTheTrust(t *testing.T) {
	t.Parallel()
	a, b := testSigner(t, "github-a"), testSigner(t, "github-b")
	dir := kubeletDir(t, map[string]string{"GITHUB_ENVELOPE_KEYS": a.KeyID()})
	source, err := WatchTrust(testwait.Context(t), dir, slog.New(&logtest.Recorder{}))
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	first := source.Current()
	if first.Lane(GitHubEnvelopes).Keys.Len() != 1 {
		t.Fatalf("first trust holds %d github keys, want 1", first.Lane(GitHubEnvelopes).Keys.Len())
	}
	kubeletSwap(t, dir, "..2026_12_20_00_01_00.000000002", map[string]string{
		"GITHUB_ENVELOPE_KEYS":        a.KeyID() + "," + b.KeyID(),
		"GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z",
	})
	got := testwait.Until(t, "the swapped ConfigMap's trust", func() (Trust, bool) {
		current := source.Current()
		return current, current.Revision != first.Revision
	})
	if got.Lane(GitHubEnvelopes).Keys.Len() != 2 || !got.Lane(GitHubEnvelopes).SignedFrom.Equal(testCutover) {
		t.Fatalf("reloaded github lane %+v, want two keys and the cutover", got.Lane(GitHubEnvelopes))
	}
}

func TestAFileRenamedIntoTheDirectoryReloadsTheTrust(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source, err := WatchTrust(testwait.Context(t), dir, slog.New(&logtest.Recorder{}))
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	first := source.Current()
	staged := filepath.Join(t.TempDir(), "keys")
	writeFiles(t, filepath.Dir(staged), map[string]string{"keys": testSigner(t, "dispatch").KeyID()})
	if err := os.Rename(staged, filepath.Join(dir, "DISPATCH_EVENT_KEYS")); err != nil {
		t.Fatal(err)
	}
	got := testwait.Until(t, "the renamed file's trust", func() (Trust, bool) {
		current := source.Current()
		return current, current.Revision != first.Revision
	})
	if got.Lane(DispatchEvents).Keys.Len() != 1 {
		t.Fatalf("reloaded dispatch lane %+v, want one key", got.Lane(DispatchEvents))
	}
}

func TestAMalformedReloadKeepsTheLastGoodTrust(t *testing.T) {
	t.Parallel()
	id := testSigner(t, "github-a").KeyID()
	dir := kubeletDir(t, map[string]string{"GITHUB_ENVELOPE_KEYS": id, "GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"})
	var logs logtest.Buffer
	source, err := WatchTrust(testwait.Context(t), dir, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	first := source.Current()
	kubeletSwap(t, dir, "..2026_12_20_00_01_00.000000002", map[string]string{"GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"})
	logtest.AwaitLogged(t, &logs, "the refused reload's line", ReloadRefusedLine, dir)
	if got := source.Current(); got.Revision != first.Revision || got.Lane(GitHubEnvelopes).Keys.Len() != 1 {
		t.Fatalf("after a refused reload the trust is %+v, want the last good one, revision %s", got, first.Revision)
	}
	if lines := strings.Count(logs.String(), ReloadRefusedLine); lines != 1 {
		t.Fatalf("%d refused reload lines, want 1:\n%s", lines, logs.String())
	}
}

func TestWatchTrustRefusesAMalformedFirstLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"GITHUB_ENVELOPE_SIGNED_FROM": "2026-12-20T00:00:00Z"})
	if _, err := WatchTrust(testwait.Context(t), dir, slog.New(&logtest.Recorder{})); err == nil {
		t.Fatal("watched a directory whose first load is refused")
	}
}
