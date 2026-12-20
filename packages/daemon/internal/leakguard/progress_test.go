package leakguard

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// bloblessPush is a push from a blobless clone, holding no blob at all, of one commit that adds
// heldLine to notes.md, which holds parent in the commit's parent; the clone's promisor, origin,
// also the push's destination, holds that parent. The clone lacks the parent's notes.md, so the
// read of the line the commit adds asks git for it, and git fetches it from origin
// (Guard.fileLines). It also answers that blob.
func bloblessPush(t *testing.T, parent string) (fixturegit.Runner, PushRequest, string) {
	t.Helper()
	root := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	seed, repo := filepath.Join(root, "seed"), filepath.Join(root, "repo")
	fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	noAutoMaintenance(fixture, "git", seed)
	base := commitHeldFile(t, fixture, seed, "notes.md", parent)
	promisor := destinationAt(t, fixture, seed, "main")
	fixture.Run(promisor, "git", "config", "uploadpack.allowFilter", "true")
	fixture.Run(promisor, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	fixture.Run(root, "git", "clone", "--quiet", "--no-checkout", "--filter=blob:none", "file://"+promisor, repo)
	noAutoMaintenance(fixture, "git", repo)
	// The commit is made without a checkout, which would fetch the parent's file.
	ours := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(ours, []byte(parent+heldLine), 0o600); err != nil {
		t.Fatal(err)
	}
	blob := fixture.Run(repo, "git", "hash-object", "-w", ours)
	tree := fixture.Run(repo, "sh", "-c", `printf '100644 blob %s\tnotes.md\n' "$1" | git mktree`, "_", blob)
	head := fixture.Run(repo, "git", "commit-tree", tree, "-p", base, "-m", "a line for the runner")
	parentFile := fixture.Run(repo, "git", "rev-parse", base+":notes.md")
	if _, err := fixture.With("GIT_NO_LAZY_FETCH=1").Try(repo, "git", "cat-file", "-e", parentFile); err == nil {
		t.Fatalf("the clone holds the parent's notes.md, %s, so the read would fetch nothing", short(parentFile))
	}
	return fixture, mainPush(repo, base, head, "origin", promisor), parentFile
}

// promisorThrough points the clone of req at bin/upload-pack as its promisor's upload-pack, a
// script of body.
func promisorThrough(t *testing.T, fixture fixturegit.Runner, req PushRequest, body string) {
	t.Helper()
	bin := t.TempDir()
	writeProgram(t, bin, "upload-pack", body)
	fixture.Run(req.Dir, "git", "config", "remote.origin.uploadpack", shQuote(filepath.Join(bin, "upload-pack")))
}

// uploadPack is the real git-upload-pack beside the fixture's git.
func uploadPack(fixture fixturegit.Runner, req PushRequest) string {
	return filepath.Join(fixture.Run(req.Dir, "git", "--exec-path"), "git-upload-pack")
}

// In a blobless clone the read of what a push adds takes each file it lacks from the clone's
// promisor through git's own fetch, and reads the line the commit adds. The promisor's
// upload-pack runs through a recorder, which shows the fetch was made.
func TestAPushReadInABloblessCloneFetchesWhatItLacksFromItsPromisor(t *testing.T) {
	t.Parallel()
	fixture, req, parentFile := bloblessPush(t, "one\n")
	log := filepath.Join(t.TempDir(), "upload-pack.log")
	promisorThrough(t, fixture, req, "echo called >> "+shQuote(log)+"\nexec "+shQuote(uploadPack(fixture, req))+" \"$@\"\n")
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.stallBound = time.Minute
	wantReport(t, guard.Push(bound(t), req), heldReport)
	if countLines(t, log) == 0 {
		t.Error("the read of the push never ran the promisor's upload-pack, so it fetched nothing")
	}
	if _, err := fixture.With("GIT_NO_LAZY_FETCH=1").Try(req.Dir, "git", "cat-file", "-e", parentFile); err != nil {
		t.Errorf("the clone still lacks the parent's notes.md, %s, after the read: %v", short(parentFile), err)
	}
}

// A promisor that sends the file the clone lacks slowly, its one fetch taking longer in total than
// the product's stall bound of 2 minutes, is still sending: the pack git receives grows the whole
// time, though the git that asked for the file answers nothing until it is whole. The read takes
// the file and reads the line the commit adds, and nothing stops it. The promisor sends at most
// 4 KiB a second of a parent of about 770 KiB of text that hardly compresses, about 580 KiB in
// the pack, and its upload-pack writes when its fetch started and ended, so the row reads that one
// fetch outlasted the bound.
func TestAPushReadWhosePromisorSendsSlowlyIsNotStopped(t *testing.T) {
	t.Parallel()
	stall := pushReadStallBound
	noise := make([]byte, 576<<10)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	var parent strings.Builder
	for text := base64.StdEncoding.EncodeToString(noise); text != ""; text = text[min(76, len(text)):] {
		parent.WriteString(text[:min(76, len(text))] + "\n")
	}
	fixture, req, _ := bloblessPush(t, parent.String())
	times := filepath.Join(t.TempDir(), "times")
	promisorThrough(t, fixture, req, "date +%s%N >> "+shQuote(times)+"\nexport LC_ALL=C\nexec 3>&1\n"+
		shQuote(uploadPack(fixture, req))+" \"$@\" | while :; do\n"+
		"\tsaid=$(dd bs=4096 count=1 2>&1 >&3)\n"+
		"\tcase $said in \"0+0 records in\"*) break ;; esac\n"+
		"\tsleep 1\n"+
		"done\ndate +%s%N >> "+shQuote(times)+"\n")
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.stallBound = stall
	ctx, cancel := context.WithTimeout(context.Background(), 3*stall)
	t.Cleanup(cancel)
	wantReport(t, guard.Push(ctx, req), heldReport)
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
	if took := time.Duration(ended - began); took <= stall {
		t.Fatalf("the promisor's one fetch took %s, no longer than the stall bound of %s, so the row proves nothing", took.Round(time.Millisecond), stall)
	}
}

// A blobless clone whose promisor takes the fetch and never answers: git's fetch of the file the
// clone lacks has no bound of its own, so without one of the guard's the push would wait until a
// signal. The read is stopped once it has made no progress for the guard's stall bound, before the
// caller's deadline, and refuses the push as a setup failure that names the promisor, the bound
// and the read that waited. The push takes no less than the bound, and ends within the bound and a
// margin for the stop after the promisor started: the last progress, the batch's answer for the
// commit's own file, comes before git starts the fetch. The stop ends the promisor's process group.
func TestAPushReadWhosePromisorNeverAnswersIsRefusedAtTheStallBound(t *testing.T) {
	t.Parallel()
	const stall, margin = 30 * time.Second, 15 * time.Second
	fixture, req, _ := bloblessPush(t, "one\n")
	// The stand-in takes git's request and never answers, as a promisor whose server hangs; its
	// sleep is in the process group of the git the guard started, which a stop must end.
	pids := filepath.Join(t.TempDir(), "sleep")
	promisorThrough(t, fixture, req, "sleep 86400 &\necho $! >"+shQuote(pids)+"\nwait\n")
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.stallBound = stall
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
	stalled := "this partial clone's promisor remote, origin, which git fetches each object the clone lacks from, sent nothing for " + spoken(stall) + ": "
	read := "the parent of commit " + short(req.Updates[0].LocalSHA) + "'s file notes.md could not be read: git cat-file ran "
	stop := " and was stopped after " + spoken(stall) + " with no answer"
	if !strings.HasPrefix(said, stalled+read) || !strings.HasSuffix(said, stop) {
		t.Errorf("the setup failure says %q, want %q, then the read that waited, %q, its time, and %q", failed.Error(), stalled, read, stop)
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
}

// A stall names the remotes git fetches an object the clone lacks from, in the order git asks them:
// the remote extensions.partialClone names, then each remote whose promisor setting git reads as
// true, a name with a dot, a key with no value and a number among them, each once. A remote whose
// promisor is false or empty is none, and a repository with no promisor remote names none.
func TestAStallNamesThePromisorRemotesGitFetchesFrom(t *testing.T) {
	t.Parallel()
	fixture := fixturegit.Isolated(t, t.TempDir())
	partial, full := t.TempDir(), t.TempDir()
	for _, repo := range []string{partial, full} {
		fixture.Run(repo, fixturegit.InitWorkTree("", "main")...)
	}
	for _, setting := range [][2]string{
		{"core.repositoryformatversion", "1"},
		{"remote.origin.promisor", "true"},
		{"remote.off.promisor", "false"},
		{"remote.with.dot.promisor", "yes"},
		{"remote.named.url", "file:///nowhere"},
		{"extensions.partialClone", "named"},
		{"remote.empty.promisor", ""},
		{"remote.two.promisor", "2"},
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
		{partial, "this partial clone's promisor remotes, named, origin, with.dot, two, novalue, which git fetches each object the clone lacks from, sent nothing for 120 s"},
		{full, "no git of the read answered for 120 s"},
	} {
		if got := guard.stallWhy(bound(t), row.repo, stall); got != row.want {
			t.Errorf("a stall in %s says %q, want %q", row.repo, got, row.want)
		}
	}
}
