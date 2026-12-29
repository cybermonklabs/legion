package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
)

func TestAFirstFillCutWhileGitIndexedItsDownloadKeepsThePackForTheNextFill(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pack := wholePackOf(t, run.remote)
	downloaded := pack[:len(pack)-sha1.Size]
	cutting := &cutWhileIndexing{recordingRunner: run, left: downloaded}
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }

	err := Fetch(context.Background(), cutting, req)
	if err == nil || !strings.Contains(err.Error(), "command timed out") {
		t.Fatalf("Fetch whose bound cut git while it indexed the download = %v, want the cut", err)
	}
	if held := filesHolding(t, req.Root, downloaded); len(held) != 1 {
		t.Fatalf("after the cut the volume holds the downloaded pack in %q, want it kept in one file; logged %q", held, logged)
	}

	if err := Fetch(context.Background(), cutting, req); err != nil {
		t.Fatalf("the next Fetch: %v (logged %q)", err, logged)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if packs, want := packsIn(t, cache), []string{"pack-" + hex.EncodeToString(pack[len(pack)-sha1.Size:]) + ".pack"}; !slices.Equal(packs, want) {
		t.Errorf("the cache holds the packs %q, want only the kept download, %q", packs, want)
	}
	if fills := fetchesInto(cutting.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once: the next fill downloaded the pack again", fills)
	}
	if main, want := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")); main != want {
		t.Errorf("the cache's main is %s, want the remote's %s", main, want)
	}
	if held := filesHolding(t, req.Root, downloaded); len(held) != 1 || filepath.Dir(held[0]) != filepath.Join(cache, "objects", "pack") {
		t.Errorf("after the next fill the download is in %q, want it only in the cache's packs", held)
	}
}

func TestAKeptDownloadWhoseIndexingIsCutStaysKeptForTheFillAfter(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pack := wholePackOf(t, run.remote)
	downloaded := pack[:len(pack)-sha1.Size]
	cutting := &cutWhileIndexing{recordingRunner: run, left: downloaded}
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	if err := Fetch(context.Background(), cutting, req); err == nil {
		t.Fatal("the cut first fill succeeded, so this case proves nothing")
	}

	indexing := &cutsIndexPack{Runner: cutting}
	err := Fetch(context.Background(), indexing, req)
	if err == nil || !strings.Contains(err.Error(), "command timed out") || !indexing.cut {
		t.Fatalf("Fetch whose index of the kept download ran past its bound = %v (index-pack cut: %t), want the cut", err, indexing.cut)
	}
	if indexing.timeout != CacheIndexTimeout {
		t.Errorf("git indexed the kept download under a bound of %s, want CacheIndexTimeout, %s", indexing.timeout, CacheIndexTimeout)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if held := filesHolding(t, req.Root, downloaded); len(held) != 1 || filepath.Dir(held[0]) != keptDownload(cache) {
		t.Fatalf("after the cut index the download is in %q, want it kept in %s; logged %q", held, keptDownload(cache), logged)
	}

	if err := Fetch(context.Background(), cutting, req); err != nil {
		t.Fatalf("the fill after: %v (logged %q)", err, logged)
	}
	if packs, want := packsIn(t, cache), []string{"pack-" + hex.EncodeToString(pack[len(pack)-sha1.Size:]) + ".pack"}; !slices.Equal(packs, want) {
		t.Errorf("the cache holds the packs %q, want only the kept download, %q", packs, want)
	}
	if fills := fetchesInto(cutting.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once", fills)
	}
}

type cutsIndexPack struct {
	Runner
	cut     bool
	timeout time.Duration
}

func (r *cutsIndexPack) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] != "git" || !slices.Contains(command.Argv, "index-pack") {
		return r.Runner.Run(ctx, command)
	}
	r.cut, r.timeout = true, command.Timeout
	return Result{ExitCode: -1, TimedOut: true}, nil
}

func TestAKeptDownloadGitCannotIndexIsDroppedAndTheFillDownloadsAgain(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pack := wholePackOf(t, run.remote)
	cutting := &cutWhileIndexing{recordingRunner: run, left: pack[:len(pack)/2]}
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	if err := Fetch(context.Background(), cutting, req); err == nil {
		t.Fatal("the cut first fill succeeded, so this case proves nothing")
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if _, err := os.Stat(filepath.Join(keptDownload(cache), keptPackFile)); err != nil {
		t.Fatalf("the cut fill kept no download, so this case proves nothing: %v (logged %q)", err, logged)
	}

	logged = nil
	if err := Fetch(context.Background(), cutting, req); err != nil {
		t.Fatalf("the next Fetch: %v (logged %q)", err, logged)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.HasPrefix(line, "dropped the download kept at "+keptDownload(cache)+": git could not index it: ")
	}) {
		t.Errorf("the next Fetch logged %q, want the drop of the download git could not index", logged)
	}
	if fills := fetchesInto(cutting.Calls(), cache+cloneSuffix); fills != 2 {
		t.Errorf("git fetched into a fresh clone %d times, want twice: the cut fill, then a whole download", fills)
	}
	if _, err := os.Lstat(keptDownload(cache)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped download is still at %s (%v)", keptDownload(cache), err)
	}
	if main, want := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+run.remote, "rev-parse", "main")); main != want {
		t.Errorf("the cache's main is %s, want the remote's %s", main, want)
	}
}

func TestADownloadAKilledFillLeftIsKeptForTheNextFill(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pack := wholePackOf(t, run.remote)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	left := cache + cloneSuffix + "12345"
	main := strings.TrimSpace(runSetup(t, req.Root, "git", "--git-dir="+run.remote, "rev-parse", "refs/heads/main"))
	writeFiles(t, left, map[string]string{
		downloadTipFile: "refs/heads/main " + main + "\n",
		filepath.Join("objects", "pack", "tmp_pack_killed"): string(pack[:len(pack)-sha1.Size]),
	})
	if err := os.Chmod(filepath.Join(left, "objects", "pack", "tmp_pack_killed"), 0o444); err != nil {
		t.Fatal(err)
	}

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v (logged %q)", err, logged)
	}
	if packs, want := packsIn(t, cache), []string{"pack-" + hex.EncodeToString(pack[len(pack)-sha1.Size:]) + ".pack"}; !slices.Equal(packs, want) {
		t.Errorf("the cache holds the packs %q, want only the download the killed fill left, %q (logged %q)", packs, want, logged)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 0 {
		t.Errorf("git fetched into a fresh clone %d times, want none: the fill downloaded the pack again", fills)
	}
	if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the killed fill's clone is still at %s (%v)", left, err)
	}
}

func TestAFillWhoseGitFailedWithinItsBoundKeepsNoDownload(t *testing.T) {
	t.Parallel()
	req := fetchRequest(t)
	killed := killedFetch{Runner: newLocalRunner(t)}
	if err := Fetch(context.Background(), &killed, req); err == nil || !strings.Contains(err.Error(), "killed mid-transfer") {
		t.Fatalf("Fetch = %v, want the killed fetch's failure", err)
	}
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if _, err := os.Lstat(keptDownload(cache)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a fill whose git failed before its bound kept a download at %s (%v)", keptDownload(cache), err)
	}
	if held := filesHolding(t, req.Root, []byte("PACK half a pack")); len(held) != 0 {
		t.Errorf("the volume still holds the failed fill's partial pack in %q", held)
	}
}

func TestAKeptDownloadOfAnotherBranchIsDropped(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pack := wholePackOf(t, run.remote)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	main := strings.TrimSpace(runSetup(t, req.Root, "git", "--git-dir="+run.remote, "rev-parse", "refs/heads/main"))
	writeFiles(t, keptDownload(cache), map[string]string{keptTipFile: "refs/heads/trunk " + main + "\n", keptPackFile: string(pack)})

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v (logged %q)", err, logged)
	}
	if want := "dropped the download kept at " + keptDownload(cache) + ": it is of refs/heads/trunk, and GitHub's default branch is refs/heads/main"; !slices.Contains(logged, want) {
		t.Errorf("Fetch logged %q, want %q", logged, want)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once", fills)
	}
	if _, err := os.Lstat(keptDownload(cache)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped download is still at %s (%v)", keptDownload(cache), err)
	}
}

type cutWhileIndexing struct {
	*recordingRunner
	left []byte
	cut  bool
}

func (r *cutWhileIndexing) Run(ctx context.Context, command Command) (Result, error) {
	if r.cut || command.Argv[0] != "git" || !slices.Contains(command.Argv, "fetch") {
		return r.recordingRunner.Run(ctx, command)
	}
	r.cut = true
	r.recordingRunner.mu.Lock()
	r.recordingRunner.commands = append(r.recordingRunner.commands, Command{Argv: slices.Clone(command.Argv), Dir: command.Dir, Timeout: command.Timeout})
	r.recordingRunner.mu.Unlock()
	if err := os.WriteFile(filepath.Join(gitDirOf(command.Argv), "objects", "pack", "tmp_pack_cut"), r.left, 0o444); err != nil {
		return Result{}, err
	}
	return Result{ExitCode: -1, TimedOut: true}, nil
}

func wholePackOf(t *testing.T, gitDir string) []byte {
	t.Helper()
	pack := fixturegit.Runner{TB: t, Env: setupEnvironment()}.Out(t.TempDir(), "git", "--git-dir="+gitDir, "pack-objects", "--all", "--stdout", "-q")
	if !strings.HasPrefix(pack, "PACK") || len(pack) <= 12+sha1.Size {
		t.Fatalf("git pack-objects wrote %d bytes, not a pack", len(pack))
	}
	return []byte(pack)
}

func filesHolding(t *testing.T, root string, content []byte) []string {
	t.Helper()
	var held []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.HasPrefix(body, content) {
			held = append(held, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func packsIn(t *testing.T, gitDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(gitDir, "objects", "pack"))
	if err != nil {
		t.Fatal(err)
	}
	var packs []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			packs = append(packs, entry.Name())
		}
	}
	return packs
}

func fetchesInto(calls []Command, prefix string) int {
	fetches := 0
	for _, call := range calls {
		if call.Argv[0] == "git" && slices.Contains(call.Argv, "fetch") && strings.HasPrefix(gitDirOf(call.Argv), prefix) {
			fetches++
		}
	}
	return fetches
}
