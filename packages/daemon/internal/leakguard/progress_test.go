package leakguard

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// bloblessPush is a push from a blobless clone (bloblessClone) of one commit that adds heldLine to
// notes.md, which holds parent in the commit's parent; the clone's promisor, origin, also the
// push's destination, holds that parent. The clone lacks the parent's notes.md, so the read of the
// line the commit adds asks git for it, and git fetches it from origin (Guard.fileLines). It also
// answers that blob.
func bloblessPush(t *testing.T, parent string) (fixturegit.Runner, PushRequest, string) {
	t.Helper()
	fixture, repo, promisor, base, parentFile := bloblessClone(t, parent)
	head := commitOver(t, fixture, repo, base, "notes.md", parent+heldLine, "a line for the runner")
	return fixture, mainPush(repo, base, head, "origin", promisor), parentFile
}

// bloblessClone is repo, a blobless clone, holding no blob at all, of promisor, whose main is one
// commit, base, of notes.md holding parent. The clone lacks that file, parentFile.
func bloblessClone(t *testing.T, parent string) (fixture fixturegit.Runner, repo, promisor, base, parentFile string) {
	t.Helper()
	root := t.TempDir()
	fixture = fixturegit.Isolated(t, t.TempDir())
	seed := filepath.Join(root, "seed")
	repo = filepath.Join(root, "repo")
	fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	noAutoMaintenance(fixture, "git", seed)
	base = commitHeldFile(t, fixture, seed, "notes.md", parent)
	promisor = destinationAt(t, fixture, seed, "main")
	fixture.Run(promisor, "git", "config", "uploadpack.allowFilter", "true")
	fixture.Run(promisor, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	fixture.Run(root, "git", "clone", "--quiet", "--no-checkout", "--filter=blob:none", "file://"+promisor, repo)
	noAutoMaintenance(fixture, "git", repo)
	parentFile = fixture.Run(repo, "git", "rev-parse", base+":notes.md")
	if !lacks(fixture, repo, parentFile) {
		t.Fatalf("the clone holds the parent's notes.md, %s, so a read of it would fetch nothing", short(parentFile))
	}
	return fixture, repo, promisor, base, parentFile
}

// commitOver is a commit in repo over base whose tree is one file, name, holding text. It is made
// without a checkout, which would fetch base's files.
func commitOver(t *testing.T, fixture fixturegit.Runner, repo, base, name, text, message string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	blob := fixture.Run(repo, "git", "hash-object", "-w", file)
	tree := fixture.Run(repo, "sh", "-c", `printf '100644 blob %s\t%s\n' "$1" "$2" | git mktree`, "_", blob, name)
	return fixture.Run(repo, "git", "commit-tree", tree, "-p", base, "-m", message)
}

// lacks is whether the repository in dir lacks object, read without the lazy fetch that would take
// it from a promisor (fetchesNothing).
func lacks(fixture fixturegit.Runner, dir, object string) bool {
	_, err := fixture.With(fetchesNothing...).Try(dir, "git", "cat-file", "-e", object)
	return err != nil
}

// promisorThrough points the clone in dir at bin/upload-pack as its promisor's upload-pack, a
// script of body.
func promisorThrough(t *testing.T, fixture fixturegit.Runner, dir, body string) {
	t.Helper()
	bin := t.TempDir()
	writeProgram(t, bin, "upload-pack", body)
	fixture.Run(dir, "git", "config", "remote.origin.uploadpack", shQuote(filepath.Join(bin, "upload-pack")))
}

// recordingPromisor points the clone in dir at an upload-pack that adds a line to the file it
// answers for each call, then runs the real one (uploadPack).
func recordingPromisor(t *testing.T, fixture fixturegit.Runner, dir string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "upload-pack.log")
	promisorThrough(t, fixture, dir, "echo called >> "+shQuote(log)+"\nexec "+shQuote(uploadPack(fixture, dir))+" \"$@\"\n")
	return log
}

// uploadPack is the real git-upload-pack beside the fixture's git, as git in dir finds it.
func uploadPack(fixture fixturegit.Runner, dir string) string {
	return filepath.Join(fixture.Run(dir, "git", "--exec-path"), "git-upload-pack")
}

// In a blobless clone the read of what a push adds takes each file it lacks from the clone's
// promisor through git's own fetch, and reads the line the commit adds. The promisor's
// upload-pack runs through a recorder, which shows the fetch was made.
func TestAPushReadInABloblessCloneFetchesWhatItLacksFromItsPromisor(t *testing.T) {
	t.Parallel()
	fixture, req, parentFile := bloblessPush(t, "one\n")
	log := recordingPromisor(t, fixture, req.Dir)
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	wantReport(t, guard.Push(bound(t), req), heldReport)
	if countLines(t, log) == 0 {
		t.Error("the read of the push never ran the promisor's upload-pack, so it fetched nothing")
	}
	if lacks(fixture, req.Dir, parentFile) {
		t.Errorf("the clone still lacks the parent's notes.md, %s, after the read", short(parentFile))
	}
}

// The read of a commit's identities, parents and message (Guard.commitFields) fetches no file in a
// blobless clone. The commit moves notes.md, which the clone lacks, to moved.md and changes one of
// its 400 lines: git show computes the commit's diff even with --no-patch, and its rename detection
// would fetch notes.md to compare the two. The promisor's upload-pack runs through a recorder,
// which no call reaches, and the clone still lacks notes.md after the read.
func TestACommitsIdentityReadInABloblessCloneFetchesNoFile(t *testing.T) {
	t.Parallel()
	var text strings.Builder
	for line := range 400 {
		text.WriteString("line " + strconv.Itoa(line) + "\n")
	}
	fixture, repo, _, base, parentFile := bloblessClone(t, text.String())
	edited := strings.Replace(text.String(), "line 7\n", "line seven\n", 1)
	head := commitOver(t, fixture, repo, base, "moved.md", edited, "notes moved")
	log := recordingPromisor(t, fixture, repo)
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	fields, err := guard.commitFields(bound(t), repo, head)
	if err != nil {
		t.Fatal(err)
	}
	if fields[3] != base || fields[4] != "notes moved\n" {
		t.Errorf("the read answered the parents %q and the message %q, want %q and %q", fields[3], fields[4], base, "notes moved\n")
	}
	if calls := countLines(t, log); calls != 0 {
		t.Errorf("the read ran the promisor's upload-pack %d times, want none: it fetched a file", calls)
	}
	if !lacks(fixture, repo, parentFile) {
		t.Errorf("the clone holds notes.md, %s, after the read, which fetched it", short(parentFile))
	}
}

// A promisor that sends the file the clone lacks slowly, its one fetch lasting more than three
// times the stall bound, is still sending: the pack git receives grows the whole time
// (objects/pack/tmp_pack_*), though the git that asked for the file answers nothing until it is
// whole. The read takes the file and reads the line the commit adds, and nothing stops it. At a
// bound of 30 s the promisor sends at most 4 KiB a second of a parent of about 560 KiB of text
// that hardly compresses, about 420 KiB in the pack, and its upload-pack writes when its fetch
// started and ended, so the row reads that the one fetch lasted more than 90 s. The watch's own
// rule is the synctest rows' (progress_watch_test.go); this row shows that git writes a pack as a
// lazy fetch receives it, and that the guard counts it.
func TestAPushReadWhosePromisorSendsSlowlyIsNotStopped(t *testing.T) {
	t.Parallel()
	const stall = 30 * time.Second
	noise := make([]byte, 416<<10)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	var parent strings.Builder
	for text := base64.StdEncoding.EncodeToString(noise); text != ""; text = text[min(76, len(text)):] {
		parent.WriteString(text[:min(76, len(text))] + "\n")
	}
	fixture, req, _ := bloblessPush(t, parent.String())
	times := filepath.Join(t.TempDir(), "times")
	promisorThrough(t, fixture, req.Dir, fmt.Sprintf(`date +%%s%%N >> %[1]s
export LC_ALL=C
exec 3>&1
%[2]s "$@" | while :; do
	said=$(dd bs=4096 count=1 2>&1 >&3)
	case $said in "0+0 records in"*) break ;; esac
	sleep 1
done
date +%%s%%N >> %[1]s
`, shQuote(times), shQuote(uploadPack(fixture, req.Dir))))
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.pushReadStallBound = stall
	wantReport(t, guard.Push(testwait.Context(t), req), heldReport)
	text, err := os.ReadFile(times)
	if err != nil {
		t.Fatal(err)
	}
	stamps := strings.Fields(string(text))
	if len(stamps) != 2 {
		t.Fatalf("the promisor wrote the times %q, want one fetch's start and end", stamps)
	}
	began, errBegan := strconv.ParseInt(stamps[0], 10, 64)
	ended, errEnded := strconv.ParseInt(stamps[1], 10, 64)
	if errBegan != nil || errEnded != nil {
		t.Fatalf("the promisor wrote the times %q, want nanoseconds", stamps)
	}
	if took := time.Duration(ended - began); took <= 3*stall {
		t.Fatalf("the promisor's one fetch took %s, no longer than three times the stall bound of %s, so the row proves nothing", took.Round(time.Millisecond), stall)
	}
}

// A blobless clone whose promisor takes the fetch and never answers: git's fetch of the file the
// clone lacks has no bound of its own, so without one of the guard's the push would wait until a
// signal. The push names a rule file, so the guard first fetches the files it reads in one batch
// (Guard.prefetch), and that fetch is the one that waits. It is stopped once it has made no
// progress for the guard's stall bound, before the caller's deadline, and refuses the push as a
// setup failure that names the promisor, the bound, the command that shows whether the promisor
// answers, and the fetch that waited, before the shared check runs: the check would wait on the
// same promisor. Where the batch fetch fails at once and the promisor then stalls, the read of the
// records is the one that waits, and it is stopped and named the same way. Each push takes no less
// than the bound, and ends within the bound and a margin for the stop after the promisor's
// stalled call started: the last progress comes before git starts that fetch. The stop ends the
// promisor's process group.
func TestAPushReadWhosePromisorNeverAnswersIsRefusedAtTheStallBound(t *testing.T) {
	t.Parallel()
	const stall, margin = 30 * time.Second, 15 * time.Second
	for _, row := range []struct {
		name string
		// failsFirst is whether the promisor fails its first call, the batch fetch, at once.
		failsFirst bool
		// read is what the stall names after its own sentence, up to the stopped git's time.
		read  func(req PushRequest) string
		check bool
	}{
		{name: "the batch fetch", read: func(PushRequest) string { return "from origin: git fetch ran " }},
		{name: "the read of the records", failsFirst: true, check: true, read: func(req PushRequest) string {
			return "the parent of commit " + short(req.Updates[0].LocalSHA) + "'s file notes.md could not be read: git cat-file ran "
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture, req, _ := bloblessPush(t, "one\n")
			// The stand-in takes git's connection and answers nothing, reading none of git's
			// request, as a promisor whose server hangs; its sleep is in the process group of the
			// git the guard started, which a stop must end.
			dir := t.TempDir()
			pids, called, checked := filepath.Join(dir, "sleep"), filepath.Join(dir, "called"), filepath.Join(dir, "checked")
			hangs := "sleep 86400 &\necho $! >" + shQuote(pids) + "\nwait\n"
			if row.failsFirst {
				hangs = "if [ ! -e " + shQuote(called) + " ]; then : >" + shQuote(called) + "; exit 1; fi\n" + hangs
			}
			promisorThrough(t, fixture, req.Dir, hangs)
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), ": >"+shQuote(checked)+"\n"+passes), Public)
			guard.pushReadStallBound = stall
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			t.Cleanup(cancel)
			began := time.Now()
			err := guard.Push(ctx, req)
			returned := time.Now()
			if ctx.Err() != nil {
				t.Fatalf("the caller's deadline stopped the push (%v), want the stall bound to: %v", ctx.Err(), err)
			}
			failed := setupFailure(t, err)
			if failed.Why != "what the push adds could not be read" || failed.Err == nil {
				t.Fatalf("the setup failure says %q, want that what the push adds could not be read, and why", failed.Error())
			}
			said := failed.Err.Error()
			stalled := "this partial clone's promisor remote, origin, which git fetches each object the clone lacks from, sent nothing for " + spoken(stall) +
				"; `git ls-remote origin` shows whether it answers, and the push can be made again once it does: "
			stop := " and was stopped after " + spoken(stall) + " with no answer"
			if !strings.HasPrefix(said, stalled+row.read(req)) || !strings.HasSuffix(said, stop) {
				t.Errorf("the setup failure says %q, want %q, then the git that waited, %q, its time, and %q", failed.Error(), stalled, row.read(req), stop)
			}
			if _, statErr := os.Stat(checked); (statErr == nil) != row.check {
				t.Errorf("the shared check ran: %v, want %v", statErr == nil, row.check)
			}
			if took := returned.Sub(began); took < stall {
				t.Errorf("the push returned %s after it started, sooner than the stall bound of %s", took.Round(time.Millisecond), stall)
			}
			started, statErr := os.Stat(pids)
			if statErr != nil {
				t.Fatalf("the promisor's stand-in never wrote its sleep's pid, so the read never fetched: %v", statErr)
			}
			if waited := returned.Sub(started.ModTime()); waited > stall+margin {
				t.Errorf("the push returned %s after the promisor's stand-in started, later than the stall bound of %s and %s for the stop", waited.Round(time.Millisecond), stall, margin)
			}
			sleepEnded(t, pids)
		})
	}
}

// A stall names the remotes git fetches an object the clone lacks from, in the order git 2.47.3
// asks them: each remote whose promisor setting git reads as true, a name with a dot, a key with
// no value and a number among them, or that has a partial clone filter, in the configuration's
// order, then the remote extensions.partialClone names, which git asks last though its promisor
// setting comes first; each once. A remote whose promisor is false or empty is none, and a
// repository with no promisor remote names none. Several remotes are named without the command
// that checks one.
func TestAStallNamesThePromisorRemotesGitFetchesFrom(t *testing.T) {
	t.Parallel()
	fixture := fixturegit.Isolated(t, t.TempDir())
	partial, full := t.TempDir(), t.TempDir()
	for _, repo := range []string{partial, full} {
		fixture.Run(repo, fixturegit.InitWorkTree("", "main")...)
	}
	for _, setting := range [][2]string{
		{"core.repositoryformatversion", "1"},
		{"remote.named.promisor", "true"},
		{"remote.origin.promisor", "true"},
		{"remote.off.promisor", "false"},
		{"remote.with.dot.promisor", "yes"},
		{"remote.named.url", "file:///nowhere"},
		{"extensions.partialClone", "named"},
		{"remote.empty.promisor", ""},
		{"remote.two.promisor", "2"},
		{"remote.filtered.partialclonefilter", "blob:none"},
	} {
		fixture.Run(partial, "git", "config", setting[0], setting[1])
	}
	config, err := os.OpenFile(filepath.Join(partial, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.WriteString("[remote \"novalue\"]\n\tpromisor\n")
	if closeErr := config.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	const stall = 2 * time.Minute
	for _, row := range []struct {
		repo, want string
	}{
		{partial, "this partial clone's promisor remotes, origin, with.dot, two, filtered, novalue, named, which git fetches each object the clone lacks from, sent nothing for 120 s; the push can be made again once they answer"},
		{full, "no git of the read answered for 120 s"},
	} {
		if got := guard.stallWhy(bound(t), row.repo, stall); got != row.want {
			t.Errorf("a stall in %s says %q, want %q", row.repo, got, row.want)
		}
	}
}

// A pack that finishes between two of the watch's samples, while the git that asked for it is
// still silent, is progress (packWatch.arriving): index-pack renames a whole pack from tmp_pack_* to
// pack-<hash>.pack, and a git that compares what it fetched answers later, so the sample that finds
// the pack gone starts the bound again. Each row runs a watch of 2 s, shorter than packSampleEvery,
// so the watch samples when its bound would run out, over a pack directory of its own, read from
// disk as a push's is (packsArriving), and a fetch that writes tmp_pack_x every 300 ms for 2.7 s,
// then renames it at 2.8 s or leaves it. The first sample, at 2 s, finds the pack arriving; the
// next, a bound after the write it found, finds it gone. A git that answers 1.5 s after the pack is
// whole, after that sample, keeps the read; the controls are stopped: a pack that stops growing, and
// a whole pack nothing answers after.
func TestAPackThatFinishesBetweenTwoSamplesIsProgress(t *testing.T) {
	t.Parallel()
	const bound, write, writes = 2 * time.Second, 300 * time.Millisecond, 9
	for _, row := range []struct {
		name            string
		renamed, answer bool
	}{
		{"a whole pack, then an answer 1.5 s later", true, true},
		{"a pack that stops growing", false, false},
		{"a whole pack nothing answers after", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			packs := t.TempDir()
			read, stop := watchProgress(context.Background(), bound, packsArriving(packs, bound))
			defer stop()
			arriving := filepath.Join(packs, "tmp_pack_x")
			for range writes {
				time.Sleep(write)
				appendBytes(t, arriving, 1024)
			}
			time.Sleep(write / 3)
			if row.renamed {
				if err := os.Rename(arriving, filepath.Join(packs, "pack-x.pack")); err != nil {
					t.Fatal(err)
				}
			}
			if row.answer {
				time.Sleep(1500 * time.Millisecond)
				if read.Err() != nil {
					t.Fatalf("the watch ended the read after the pack was whole, before the git that asked for it answered: %v", context.Cause(read))
				}
				watchOf(read).progressed()
				return
			}
			testwait.Receive(t, "the watch to end the read of a pack nothing answers after", read.Done())
			if got := stalledBy(read); got != bound {
				t.Errorf("the read's end names the bound %s, want %s (cause %v)", got, bound, context.Cause(read))
			}
		})
	}
}

// appendBytes adds n bytes to the file at path, made where it is not there.
func appendBytes(t *testing.T, path string, n int) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(make([]byte, n))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
}
