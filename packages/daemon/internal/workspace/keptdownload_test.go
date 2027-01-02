package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
)

func TestAFirstFillCutWhileGitIndexedItsDownloadKeepsThePackForTheNextFill(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			pack := wholePackOf(t, run.remote)
			size := len(origin.head) / 2
			downloaded := pack[:len(pack)-size]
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
			if packs, want := packsIn(t, cache), []string{"pack-" + hex.EncodeToString(pack[len(pack)-size:]) + ".pack"}; !slices.Equal(packs, want) {
				t.Errorf("the cache holds the packs %q, want only the kept download, %q", packs, want)
			}
			if fills := fetchesInto(cutting.Calls(), cache+cloneSuffix); fills != 1 {
				t.Errorf("git fetched into a fresh clone %d times, want once: the next fill downloaded the pack again", fills)
			}
			if main := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); main != origin.head {
				t.Errorf("the cache's main is %s, want the remote's %s", main, origin.head)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--show-object-format")); got != format {
				t.Errorf("the kept download's cache has format %q; want %s", got, format)
			}
			if held := filesHolding(t, req.Root, downloaded); len(held) != 1 || filepath.Dir(held[0]) != filepath.Join(cache, "objects", "pack") {
				t.Errorf("after the next fill the download is in %q, want it only in the cache's packs", held)
			}
		})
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

func TestAKeptDownloadThatLacksTheHistoryOfItsTipIsDropped(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha1")
	tip := origin.commit("LATER.md", "a later file\n")
	origin.head = tip
	pack := packLackingOneBlob(t, origin.work, tip, "LATER.md")
	run := origin.runner()
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	writeFiles(t, keptDownload(cache), map[string]string{keptTipFile: "refs/heads/main " + tip + "\n", keptPackFile: string(pack)})

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v (logged %q)", err, logged)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.HasPrefix(line, "dropped the download kept at "+keptDownload(cache)+": it does not hold the whole history of refs/heads/main's tip "+tip+": ")
	}) {
		t.Errorf("Fetch logged %q, want the drop of the download that lacks its tip's history", logged)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once: the whole branch downloaded again", fills)
	}
	checks := 0
	for _, call := range run.Calls() {
		if slices.Contains(call.Argv, "rev-list") && slices.Contains(call.Argv, "--objects") {
			checks++
			if call.Timeout != CacheIndexTimeout {
				t.Errorf("the history check ran under a bound of %s, want CacheIndexTimeout, %s", call.Timeout, CacheIndexTimeout)
			}
		}
	}
	if checks != 1 {
		t.Errorf("git rev-list --objects ran %d times, want once", checks)
	}
	runSetup(t, cache, "git", "--git-dir="+cache, "fsck", "--connectivity-only", "--no-progress")
}

func packLackingOneBlob(t *testing.T, work, tip, path string) []byte {
	t.Helper()
	git := func(stdin string, args ...string) []byte {
		command := exec.Command("git", args...)
		command.Dir, command.Env, command.Stdin = work, setupEnvironment(), strings.NewReader(stdin)
		out, err := command.Output()
		if err != nil {
			t.Fatalf("git %s: %v", strings.Join(args, " "), err)
		}
		return out
	}
	blob := strings.TrimSpace(string(git("", "rev-parse", tip+":"+path)))
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(git("", "rev-list", "--objects", tip))), "\n") {
		if id, _, _ := strings.Cut(line, " "); id != blob {
			ids = append(ids, id)
		}
	}
	pack := git(strings.Join(ids, "\n")+"\n", "pack-objects", "--stdout", "-q")
	if !bytes.HasPrefix(pack, []byte("PACK")) || len(ids) < 3 {
		t.Fatalf("git pack-objects of %d objects without the blob %s wrote %d bytes, not a pack", len(ids), blob, len(pack))
	}
	return pack
}

func TestAHistoryCheckThatAPodStopInterruptsKeepsThePackForTheNextFill(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha1")
	command := exec.Command("git", "pack-objects", "--revs", "--stdout", "-q")
	command.Dir, command.Env, command.Stdin = origin.work, setupEnvironment(), strings.NewReader(origin.head+"\n")
	pack, err := command.Output()
	if err != nil || !bytes.HasPrefix(pack, []byte("PACK")) {
		t.Fatalf("git pack-objects of %s wrote %d bytes: %v", origin.head, len(pack), err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	run := stoppedWhileCheckingHistory{origin.runner(), stop}
	req := fetchRequest(t)
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	tip := "refs/heads/main " + origin.head + "\n"
	writeFiles(t, keptDownload(cache), map[string]string{keptTipFile: tip, keptPackFile: string(pack)})

	if err := Fetch(ctx, run, req); err == nil {
		t.Fatal("Fetch whose pod stopped during the history check succeeded, want its error")
	}
	kept, err := os.ReadFile(filepath.Join(keptDownload(cache), keptPackFile))
	if err != nil || !bytes.Equal(kept, pack) {
		t.Errorf("after the stop the kept pack holds %d bytes (%v), want the %d bytes of the pack again", len(kept), err, len(pack))
	}
	if got, err := os.ReadFile(filepath.Join(keptDownload(cache), keptTipFile)); err != nil || string(got) != tip {
		t.Errorf("after the stop the kept tip is %q (%v), want %q", got, err, tip)
	}
}

type stoppedWhileCheckingHistory struct {
	*recordingRunner
	stop context.CancelFunc
}

func (r stoppedWhileCheckingHistory) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] == "git" && slices.Contains(command.Argv, "rev-list") && slices.Contains(command.Argv, "--objects") {
		r.stop()
		return Result{ExitCode: -1}, nil
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestAHistoryCheckASignalStopsDropsThePackAndSaysSo(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha1")
	command := exec.Command("git", "pack-objects", "--revs", "--stdout", "-q")
	command.Dir, command.Env, command.Stdin = origin.work, setupEnvironment(), strings.NewReader(origin.head+"\n")
	pack, err := command.Output()
	if err != nil || !bytes.HasPrefix(pack, []byte("PACK")) {
		t.Fatalf("git pack-objects of %s wrote %d bytes: %v", origin.head, len(pack), err)
	}
	run := killedWhileCheckingHistory{origin.runner()}
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	writeFiles(t, keptDownload(cache), map[string]string{keptTipFile: "refs/heads/main " + origin.head + "\n", keptPackFile: string(pack)})

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch: %v (logged %q)", err, logged)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.HasPrefix(line, "dropped the download kept at "+keptDownload(cache)+": a signal stopped git before it checked the whole history of refs/heads/main's tip "+origin.head+", ")
	}) {
		t.Errorf("Fetch logged %q, want the drop that names the signal, not missing history", logged)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once", fills)
	}
}

type killedWhileCheckingHistory struct{ *recordingRunner }

func (r killedWhileCheckingHistory) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] == "git" && slices.Contains(command.Argv, "rev-list") && slices.Contains(command.Argv, "--objects") {
		return Result{ExitCode: -1}, nil
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestAKeptDownloadWhoseTipCannotBeReadIsDropped(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := fetchRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	if err := os.MkdirAll(filepath.Join(keptDownload(cache), keptTipFile), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := Fetch(context.Background(), run, req); err != nil {
		t.Fatalf("Fetch with a kept tip that is a directory: %v (logged %q)", err, logged)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.HasPrefix(line, "dropped the download kept at "+keptDownload(cache)+": its tip cannot be read: ")
	}) {
		t.Errorf("Fetch logged %q, want the drop of the download whose tip cannot be read", logged)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 1 {
		t.Errorf("git fetched into a fresh clone %d times, want once", fills)
	}
	if _, err := os.Lstat(keptDownload(cache)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped download is still at %s (%v)", keptDownload(cache), err)
	}
}

func TestAHistoryCheckItsBoundCutsKeepsThePackForTheNextFill(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha1")
	command := exec.Command("git", "pack-objects", "--revs", "--stdout", "-q")
	command.Dir, command.Env, command.Stdin = origin.work, setupEnvironment(), strings.NewReader(origin.head+"\n")
	pack, err := command.Output()
	if err != nil || !bytes.HasPrefix(pack, []byte("PACK")) {
		t.Fatalf("git pack-objects of %s wrote %d bytes: %v", origin.head, len(pack), err)
	}
	run := cutWhileCheckingHistory{origin.runner()}
	req := fetchRequest(t)
	cache := filepath.Join(req.Root, "acme", "widgets.git")
	tip := "refs/heads/main " + origin.head + "\n"
	writeFiles(t, keptDownload(cache), map[string]string{keptTipFile: tip, keptPackFile: string(pack)})

	if err := Fetch(context.Background(), run, req); !errors.Is(err, errCutByBound) {
		t.Fatalf("Fetch with its history check cut = %v, want an error the bound caused", err)
	}
	kept, err := os.ReadFile(filepath.Join(keptDownload(cache), keptPackFile))
	if err != nil || !bytes.Equal(kept, pack) {
		t.Errorf("after the cut the kept pack holds %d bytes (%v), want the %d bytes of the pack again", len(kept), err, len(pack))
	}
	if got, err := os.ReadFile(filepath.Join(keptDownload(cache), keptTipFile)); err != nil || string(got) != tip {
		t.Errorf("after the cut the kept tip is %q (%v), want %q", got, err, tip)
	}
	if fills := fetchesInto(run.Calls(), cache+cloneSuffix); fills != 0 {
		t.Errorf("git fetched into a fresh clone %d times, want none", fills)
	}
}

type cutWhileCheckingHistory struct{ *recordingRunner }

func (r cutWhileCheckingHistory) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] == "git" && slices.Contains(command.Argv, "rev-list") && slices.Contains(command.Argv, "--objects") {
		return Result{ExitCode: -1, TimedOut: true}, nil
	}
	return r.recordingRunner.Run(ctx, command)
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
