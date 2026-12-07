package workspace

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// reviewFixture is a shared clone standing on an issue's branch at origin, made as the issue's
// workspace provision makes one, and the review clone ProvisionReviewClone is asked to make
// beside it: origin, the commits a commit makes there (base on the default branch, then first on
// the issue's branch), the runner the provision runs under, and the request, which gives the
// reviewer first, the branch's head. Every git and jj of it, the provision's and the fixture's,
// reads a home of the test's own, so the tests run beside each other.
type reviewFixture struct {
	setup       fixturegit.Runner
	git, jj     string
	origin      string
	run         Runner
	request     ReviewRequest
	base, first string
}

func newReviewFixture(t *testing.T) reviewFixture {
	t.Helper()
	f := reviewFixture{git: fixturegit.CompiledGit(t), jj: fixturegit.CompiledJJ(t)}
	root := t.TempDir()
	f.setup = fixturegit.Isolated(t, filepath.Join(root, "home")).With("PATH=" + filepath.Dir(f.git) + ":/usr/bin:/bin")
	f.run = NewRunnerIn(procgroup.NoReaper, f.setup.Env, testTimeout, map[string]string{"git": f.git, "jj": f.jj})
	repo := ghrepo.MustParse("acme/widgets")
	const issue = "ACME-4"
	f.origin = filepath.Join(root, "origin")
	initOrigin := fixturegit.InitWorkTree(f.origin, "main")
	initOrigin[0] = f.git
	f.setup.Run(root, initOrigin...)
	f.base = f.commit(t, "base\n")
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", "-b", Bookmark(issue))
	f.first = f.commit(t, "base\nfirst\n")
	state := filepath.Join(root, "state")
	located, err := Location(state, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	f.setup.Run(root, f.git, "clone", "--quiet", "--branch", Bookmark(issue), f.origin, located.Clone)
	review, err := ReviewLocation(state, repo, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	f.request = ReviewRequest{Clone: located.Clone, Dir: review, Repo: repo, Issue: issue, DefaultBranch: "main", Head: f.first}
	return f
}

// commit commits body as notes.txt on origin's current branch and answers the commit.
func (f reviewFixture) commit(t *testing.T, body string) string {
	t.Helper()
	writeFiles(t, f.origin, map[string]string{"notes.txt": body})
	f.setup.Run(f.origin, f.git, "add", "--all")
	f.setup.Run(f.origin, f.git, "commit", "--quiet", "--message", body)
	return f.setup.Run(f.origin, f.git, "rev-parse", "HEAD")
}

// provision makes or refreshes the review clone of request, failing the test where it is refused.
func (f reviewFixture) provision(t *testing.T, request ReviewRequest) {
	t.Helper()
	if err := ProvisionReviewClone(context.Background(), f.run, request); err != nil {
		t.Fatalf("ProvisionReviewClone at %s: %v", request.Head, err)
	}
}

// lacking is every object the review clone at dir lacks, which its git would fetch from its
// promisor remote when first read: `rev-list --missing=print` lists each without fetching it.
func (f reviewFixture) lacking(t *testing.T, dir string) []string {
	t.Helper()
	var missing []string
	for _, line := range strings.Split(f.setup.With("GIT_NO_LAZY_FETCH=1").Run(dir, f.git, "rev-list", "--objects", "--all", "--missing=print"), "\n") {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing = append(missing, id)
		}
	}
	return missing
}

// The review clone holds objects of its own: no file under its object store is a hard link to a
// file of the shared clone's, so no role that writes the shared clone's object files in place
// writes what the reviewer's git reads, and it names no other object store. An
// objects/info/alternates that another role plants in the shared clone, naming a store that role
// writes, does not reach the review clone, whose objects come through git's transport over the
// shared clone's file:// URL and not as a copy of the shared clone's files; and a review clone
// that holds such a file (on the tmux runtime any pane can write one there) is removed and made
// again, with a log line naming the file and the store it names, rather than handed to a reviewer
// whose git would read objects from that store, or left to refuse every start of the reviewer
// after.
func TestAReviewCloneSharesNoObjectFileWithTheSharedClone(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.provision(t, f.request)
	files := 0
	err := filepath.WalkDir(filepath.Join(f.request.Dir, ".git", "objects"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		files++
		if links := info.Sys().(*syscall.Stat_t).Nlink; links != 1 {
			t.Errorf("the review clone's object file %s has %d links, want 1: it is shared with another clone", path, links)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatalf("the review clone at %s holds no object file, so this row read nothing", f.request.Dir)
	}

	// Another role plants an alternates file in the shared clone, and the review clone is made
	// afresh after it.
	planted := filepath.Join(filepath.Dir(f.origin), "planted")
	initPlanted := fixturegit.InitWorkTree(planted, "main")
	initPlanted[0] = f.git
	f.setup.Run(filepath.Dir(f.origin), initPlanted...)
	plantedObjects := filepath.Join(planted, ".git", "objects")
	writeFiles(t, f.request.Clone, map[string]string{".git/objects/info/alternates": plantedObjects + "\n"})
	if err := RemoveReviewClone(f.request.Dir); err != nil {
		t.Fatal(err)
	}
	f.provision(t, f.request)
	alternates := filepath.Join(f.request.Dir, ".git", "objects", "info", "alternates")
	if body, err := os.ReadFile(alternates); !os.IsNotExist(err) {
		t.Errorf("the review clone holds %s = %q (%v), want none: the shared clone's planted store %s reached it", alternates, body, err, plantedObjects)
	}

	writeFiles(t, f.request.Dir, map[string]string{".git/objects/info/alternates": plantedObjects + "\n"})
	var logged []string
	f.request.Log = func(line string) { logged = append(logged, line) }
	f.provision(t, f.request)
	if body, err := os.ReadFile(alternates); !os.IsNotExist(err) {
		t.Errorf("after the provision the review clone still holds %s = %q (%v), want it made again without one", alternates, body, err)
	}
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != f.first {
		t.Errorf("the review clone made again stands on %s, want the head given %s", at, f.first)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.Contains(line, alternates) && strings.Contains(line, plantedObjects)
	}) {
		t.Errorf("the provision logged %q, want a line naming the planted %s and the store %s it names", logged, alternates, plantedObjects)
	}
}

// A refresh runs no command the review clone's own configuration names. The reviewer writes that
// configuration, and on a pod it holds an [include] above [remote "origin"] as well as git lets
// it: git reads the included remote.origin.uploadpack first ("more than one uploadpack given,
// using the first"), and the included remote.origin.url first too, so a refresh that fetched from
// origin by its configuration would run the planted command, which restoreSharedOrigin's rewrite
// of the file's own lines does not remove. Every fetch of a refresh names its upload-pack on the
// command line (reviewUploadPack). In the first row the include names the upload-pack alone, so
// the branches' fetch brings the head; in the second it names an empty repository as the url too,
// so that fetch brings nothing and the fetch by the head's id runs, and the clone is then made
// again from the shared clone, with a configuration of its own. The planted command leaves a
// marker; the refresh must leave none, and still bring the clone to the new head.
func TestARefreshRunsNoUploadPackTheClonesConfigurationNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		url  bool
	}{
		{name: "the upload-pack alone"},
		{name: "the upload-pack and an empty repository as the url", url: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			f.request.Origin = OriginWithHelper(f.origin)
			f.provision(t, f.request)
			marker := filepath.Join(t.TempDir(), "upload-pack-ran")
			included := filepath.Join(t.TempDir(), "planted.gitconfig")
			plant := "[remote \"origin\"]\n\tuploadpack = touch '" + marker + "' && " + reviewUploadPack + "\n"
			if tc.url {
				empty := filepath.Join(t.TempDir(), "empty.git")
				f.setup.Run(filepath.Dir(empty), f.git, "init", "--quiet", "--bare", empty)
				plant += "\turl = file://" + empty + "\n"
			}
			writeFiles(t, filepath.Dir(included), map[string]string{filepath.Base(included): plant})
			config := filepath.Join(f.request.Dir, ".git", "config")
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, f.request.Dir, map[string]string{".git/config": "[include]\n\tpath = " + included + "\n" + string(body)})
			f.setup.Run(f.origin, f.git, "checkout", "--quiet", Bookmark(f.request.Issue))
			f.request.Head = f.commit(t, "base\nfirst\nsecond\n")
			f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
			f.provision(t, f.request)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the refresh ran the upload-pack the clone's included configuration names (marker %s: %v)", marker, err)
			}
			if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != f.request.Head {
				t.Fatalf("the refreshed clone stands on %s, want the new head %s", at, f.request.Head)
			}
		})
	}
}

// A refresh's jj loads no legacy configuration file the reviewer left in its clone: jj migrates a
// repository's `config.toml` with no `config-id` beside it, and a workspace's
// `workspace-config.toml` with no `workspace-config-id`, into the configuration it reads, under any
// home and JJ_CONFIG (jj 0.46). So the refresh removes both before its `jj new`. Each row plants
// one with a signing program that leaves a marker when `jj new` writes the working-copy commit; the
// refresh must leave none, and still bring the clone to the new head.
func TestARefreshsJJLoadsNoLegacyConfigurationOfTheClone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, dir, id, file string }{
		{"the repository's", filepath.Join(".jj", "repo"), "config-id", "config.toml"},
		{"the workspace's", ".jj", "workspace-config-id", "workspace-config.toml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			f.provision(t, f.request)
			marker := filepath.Join(t.TempDir(), "signing-ran")
			program := filepath.Join(t.TempDir(), "sign")
			writeExecutable(t, program, "#!/bin/sh\ntouch '"+marker+"'\nexit 1\n")
			dir := filepath.Join(f.request.Dir, tc.dir)
			if err := os.Remove(filepath.Join(dir, tc.id)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			writeFiles(t, dir, map[string]string{tc.file: "[signing]\nbehavior = \"force\"\nbackend = \"gpg\"\nbackends.gpg.program = \"" + program + "\"\n"})
			f.setup.Run(f.origin, f.git, "checkout", "--quiet", Bookmark(f.request.Issue))
			f.request.Head = f.commit(t, "base\nfirst\nsecond\n")
			f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
			f.provision(t, f.request)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the refresh's jj ran the signing program %s %s names (marker %s: %v)", tc.name, tc.file, marker, err)
			}
			if _, err := os.Stat(filepath.Join(dir, tc.file)); !os.IsNotExist(err) {
				t.Fatalf("the refresh left %s %s (%v), which jj would migrate", tc.name, tc.file, err)
			}
		})
	}
}

// A refresh's jj reads no configuration of the reviewer's: it runs with a home and a JJ_CONFIG of
// its own, as the launcher's workspace read does, so a signing program the reviewer set for the
// clone in its own home (jj keeps a repository's configuration there, by the repository's id)
// does not run when `jj new` writes the working-copy commit. The planted program leaves a marker;
// the refresh must leave none, and still bring the clone to the new head.
func TestARefreshsJJReadsNoConfigurationOfTheReviewers(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.provision(t, f.request)
	marker := filepath.Join(t.TempDir(), "signing-ran")
	program := filepath.Join(t.TempDir(), "sign")
	writeExecutable(t, program, "#!/bin/sh\ntouch '"+marker+"'\nexit 1\n")
	for _, pair := range [][2]string{{"signing.behavior", "force"}, {"signing.backend", "gpg"}, {"signing.backends.gpg.program", program}} {
		f.setup.Run(f.request.Dir, f.jj, "config", "set", "--repo", pair[0], pair[1])
	}
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", Bookmark(f.request.Issue))
	f.request.Head = f.commit(t, "base\nfirst\nsecond\n")
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
	f.provision(t, f.request)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the refresh's jj ran the signing program the reviewer's configuration names (marker %s: %v)", marker, err)
	}
}

// RemoveReviewClone refuses a review clone reached through a link in the layout below the state
// directory, as Remove and ProvisionReviewClone refuse one: a removal that followed it would
// delete the directory the link names. The link here stands for the issue's repository directory
// under the reviews directory, and names a directory outside the layout; the removal leaves it as
// it was.
func TestRemovingAReviewCloneRefusesASymlinkedLayout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	dir, err := ReviewLocation(filepath.Join(root, "state"), repo, "ACME-4", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere")
	writeFiles(t, elsewhere, map[string]string{filepath.Join(filepath.Base(dir), "kept.txt"): "kept\n"})
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	err = RemoveReviewClone(dir)
	if err == nil || !strings.Contains(err.Error(), "refusing workspace operation in "+dir) || !strings.Contains(err.Error(), filepath.Dir(dir)+" is a symlink") {
		t.Fatalf("RemoveReviewClone through a linked layout = %v, want the layout's refusal naming the link before any step", err)
	}
	if _, err := ReviewClones(filepath.Join(root, "state"), repo, "ACME-4"); err == nil ||
		!strings.Contains(err.Error(), filepath.Dir(dir)+" is a symlink") {
		t.Fatalf("ReviewClones through a linked layout = %v, want the layout's refusal", err)
	}
	if body, err := os.ReadFile(filepath.Join(elsewhere, filepath.Base(dir), "kept.txt")); err != nil || string(body) != "kept\n" {
		t.Fatalf("the directory the link names lost kept.txt (%q, %v)", body, err)
	}
}

// The review clone is a partial clone of the shared clone: it holds the commits and the trees, and
// only the blobs the review reads. The head's checkout read the head's blob, and nothing read the
// base's, so the clone lacks the base's blob and holds the head's. The reviewer's read of the
// base's file fetches its blob from the shared clone, its origin, through the upload-pack the
// clone records (remote.origin.uploadpack, which allows the blob filter): the read prints the
// base's file and no warning that the shared clone does not take the filter, and the clone holds
// the blob from then on. Origin stays the shared clone, which every such read goes to, and GitHub
// is the remote gh reads the repository from, marked as gh's default.
func TestAReviewCloneHoldsNoBlobTheReviewDidNotRead(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.provision(t, f.request)
	dir := f.request.Dir
	baseBlob := f.setup.Run(f.origin, f.git, "rev-parse", f.base+":notes.txt")
	headBlob := f.setup.Run(f.origin, f.git, "rev-parse", f.first+":notes.txt")
	if lacking := f.lacking(t, dir); !slices.Contains(lacking, baseBlob) || slices.Contains(lacking, headBlob) {
		t.Fatalf("the review clone lacks %v, want the base's blob %s, which nothing read, and not the head's %s, which its checkout read", lacking, baseBlob, headBlob)
	}
	noFetch := f.setup.With("GIT_NO_LAZY_FETCH=1")
	for _, object := range []string{f.base, f.base + "^{tree}", f.first + "^{tree}"} {
		if kind, err := noFetch.Try(dir, f.git, "cat-file", "-t", object); err != nil {
			t.Fatalf("the review clone lacks %s (%v: %s), want every commit and tree of the shared clone", object, err, kind)
		}
	}

	read, err := f.setup.Try(dir, f.git, "show", f.base+":notes.txt")
	if err != nil || read != "base\n" {
		t.Fatalf("the reviewer's read of the base's notes.txt printed %q (%v), want the base's file and nothing else", read, err)
	}
	if strings.Contains(read, "filtering not recognized") {
		t.Fatalf("the reviewer's read fetched through an upload-pack that does not take the blob filter: %q", read)
	}
	if lacking := f.lacking(t, dir); slices.Contains(lacking, baseBlob) {
		t.Fatalf("the review clone still lacks the base's blob %s after the reviewer read it", baseBlob)
	}

	for key, want := range map[string]string{
		"remote.origin.url":         "file://" + f.request.Clone,
		"remote.origin.uploadpack":  reviewUploadPack,
		"remote.origin.promisor":    "true",
		"remote.github.url":         GitHubURL(f.request.Repo),
		"remote.github.gh-resolved": "base",
	} {
		if got := f.setup.Run(dir, f.git, "config", "--local", key); got != want {
			t.Errorf("the review clone's %s = %q, want %q", key, got, want)
		}
	}
}

// Git checks each object it fetches against its name, so an object another role changed in the
// shared clone fails the reviewer's read and changes nothing the reviewer reads. Here a role
// writes, over the shared clone's file of the base's blob, the object of other content: the shared
// clone's own git now reads that content under the blob's name. The reviewer's read of the base's
// file, which fetches that blob from the shared clone, fails and prints none of the planted
// content, the clone still lacks the blob, and the head's file reads as the head's.
func TestAChangedObjectInTheSharedCloneFailsTheReviewersRead(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.provision(t, f.request)
	dir := f.request.Dir
	baseBlob := f.setup.Run(f.origin, f.git, "rev-parse", f.base+":notes.txt")
	loose := filepath.Join(f.request.Clone, ".git", "objects", baseBlob[:2], baseBlob[2:])
	if _, err := os.Stat(loose); err != nil {
		t.Fatalf("the shared clone holds no loose object file of the base's blob at %s (%v), so this row would change nothing", loose, err)
	}
	plant := filepath.Join(t.TempDir(), "plant")
	initPlant := fixturegit.InitWorkTree(plant, "main")
	initPlant[0] = f.git
	f.setup.Run(filepath.Dir(plant), initPlant...)
	writeFiles(t, plant, map[string]string{"planted.txt": "planted by another role\n"})
	plantedBlob := f.setup.Run(plant, f.git, "hash-object", "-w", "planted.txt")
	body, err := os.ReadFile(filepath.Join(plant, ".git", "objects", plantedBlob[:2], plantedBlob[2:]))
	if err != nil {
		t.Fatal(err)
	}
	// The file is a hard link of origin's, so the role writes a new file and renames it over the
	// shared clone's, as a role that means to leave origin alone would.
	staged := loose + ".planted"
	if err := os.WriteFile(staged, body, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, loose); err != nil {
		t.Fatal(err)
	}
	if changed := f.setup.Run(f.request.Clone, f.git, "cat-file", "-p", baseBlob); changed != "planted by another role" {
		t.Fatalf("the shared clone's git reads %s as %q after the change, so this row changed nothing it reads", baseBlob, changed)
	}

	read, err := f.setup.Try(dir, f.git, "show", f.base+":notes.txt")
	if err == nil || strings.Contains(read, "planted") {
		t.Fatalf("the reviewer's read of the changed blob printed %q (%v), want it to fail with none of the planted content", read, err)
	}
	if lacking := f.lacking(t, dir); !slices.Contains(lacking, baseBlob) {
		t.Errorf("the review clone holds %s after the failed read, want it still lacking", baseBlob)
	}
	if head := f.setup.Run(dir, f.git, "show", f.first+":notes.txt"); head != "base\nfirst" {
		t.Errorf("the head's notes.txt reads %q after the failed read, want the head's", head)
	}
}

// skipJJNew is a runner that answers every `jj new` as done without running it, as a refresh that
// failed to move the working copy and said nothing would: the clone stays where it was.
type skipJJNew struct{ Runner }

func (r skipJJNew) Run(ctx context.Context, command Command) (Result, error) {
	if len(command.Argv) > 1 && filepath.Base(command.Argv[0]) == "jj" && slices.Contains(command.Argv, "new") {
		return Result{}, nil
	}
	return r.Runner.Run(ctx, command)
}

// A review clone whose checked-out HEAD is not the head the daemon gives the reviewer is refused,
// naming both commits, rather than handed to a reviewer that would read another commit.
func TestAReviewCloneLeftAtAnotherCommitIsRefused(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.provision(t, f.request)
	second := f.commit(t, "base\nfirst\nsecond\n")
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
	f.request.Head = second
	err := ProvisionReviewClone(context.Background(), skipJJNew{f.run}, f.request)
	if err == nil || !strings.Contains(err.Error(), f.first) || !strings.Contains(err.Error(), second) {
		t.Fatalf("a provision that left the clone at %s rather than %s = %v, want a refusal naming both", f.first, second, err)
	}
}

// The review clone stands on the head the daemon gives the reviewer (ReviewRequest.Head, the pull
// request's head the daemon records), never on what the shared clone records for the issue's
// branch, which any role that writes the shared clone can move and which goes stale when the
// branch moves at origin without the shared clone's fetch. A head the shared clone holds is
// checked out, fetched by its id where no branch the shared clone records reaches it, whatever the
// shared clone's branch names; with no origin to fetch from (a zero ReviewRequest.Origin), a head
// it does not hold is refused, naming the head and the commit the shared clone records for the
// branch, on a fresh clone and on one already there; and a head that is not a full commit id is
// refused before git reads it.
func TestAReviewCloneStandsOnTheHeadTheDaemonGives(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	second := f.commit(t, "base\nfirst\nsecond\n")

	f.request.Head = second
	if err := ProvisionReviewClone(context.Background(), f.run, f.request); err == nil || !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), f.first) {
		t.Fatalf("a first provision at %s, which the shared clone does not hold (its branch at %s) = %v, want a refusal naming both", second, f.first, err)
	}
	if _, err := os.Lstat(f.request.Dir); !os.IsNotExist(err) {
		t.Fatalf("a refused first provision left %s: %v", f.request.Dir, err)
	}

	// Another role moves the shared clone's record of the issue's branch back to the base.
	f.setup.Run(f.request.Clone, f.git, "update-ref", "refs/remotes/origin/"+Bookmark("ACME-4"), f.base)
	f.request.Head = f.first
	f.provision(t, f.request)
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != f.first {
		t.Fatalf("with the shared clone's branch moved to %s, the review clone stands on %s, want the head given %s", f.base, at, f.first)
	}

	f.request.Head = second
	if err := ProvisionReviewClone(context.Background(), f.run, f.request); err == nil || !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), f.base) {
		t.Fatalf("a refresh at %s, which the shared clone does not hold (its branch at %s) = %v, want a refusal naming both", second, f.base, err)
	}
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != f.first {
		t.Fatalf("a refused refresh moved the review clone to %s, want it left on %s", at, f.first)
	}

	// The shared clone fetches the head, then another role moves its record of the branch back to
	// the base again, so no branch the review clone fetches reaches the head.
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
	f.setup.Run(f.request.Clone, f.git, "update-ref", "refs/remotes/origin/"+Bookmark("ACME-4"), f.base)
	f.provision(t, f.request)
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != second {
		t.Fatalf("the review clone stands on %s, want the head given %s", at, second)
	}
	if body, err := os.ReadFile(filepath.Join(f.request.Dir, "notes.txt")); err != nil || string(body) != "base\nfirst\nsecond\n" {
		t.Fatalf("the review clone's working copy holds notes.txt = %q (%v), want the head's", body, err)
	}

	for _, head := range []string{"main", "--upload-pack=touch", second[:12], strings.ToUpper(second)} {
		f.request.Head = head
		if err := ProvisionReviewClone(context.Background(), f.run, f.request); err == nil || !strings.Contains(err.Error(), "full commit id") {
			t.Errorf("a provision at head %q = %v, want a refusal of a head that is no full commit id", head, err)
		}
	}
}

// Where the shared clone does not hold the head the daemon gives, the provision fetches that
// commit from origin — the URL the request names, the issue's recorded repository — straight into
// a review clone it has just made, with the credential the request names: the tmux daemon's read
// lease, asked only when that fetch runs and removed after it, or a pod reviewer's own GitHub
// credential helper. A clone already there is made again for it, with a log line, so the fetch
// reads only a configuration the provision has just made, and the reviewer starts on the head. The
// fetch's own git reads no configuration of the shared clone's: its url.<base>.insteadOf (for
// GitHub, and for this test's local origin), its http.proxy and its remote.origin.url, each another
// role's plant, change nothing, and the shared clone is not written. Only a head origin does not
// hold either is refused, naming it and the commit the shared clone records for the issue's
// branch; and an origin URL that is neither GitHub over https nor a local repository is never
// fetched from.
func TestAReviewCloneFetchesAHeadTheSharedCloneLacksFromOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lease bool
	}{{"the daemon's read lease", true}, {"the reviewer's own credential helper", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			credentials := t.TempDir()
			minted := 0
			f.request.Origin = OriginWithHelper(f.origin)
			if tc.lease {
				f.request.Origin = OriginWithToken(f.origin, func() (string, error) { minted++; return "read-lease", nil }, credentials)
			}
			var logged []string
			f.request.Log = func(line string) { logged = append(logged, line) }
			f.provision(t, f.request)
			if minted != 0 {
				t.Errorf("a provision at a head the shared clone holds asked for the read lease %d times, want none", minted)
			}
			holds := func(commit string) bool {
				_, err := f.setup.Try(f.request.Clone, f.git, "cat-file", "-e", commit+"^{commit}")
				return err == nil
			}

			// Another role plants configuration in the shared clone that would send a fetch, and
			// the credential it carries, elsewhere: GitHub, and this test's origin, rewritten to a
			// port nothing serves, a proxy there, and its origin pointed there too.
			for _, setting := range [][2]string{
				{"url.https://127.0.0.1:1/.insteadOf", "https://github.com/"},
				{"url.https://127.0.0.1:1/origin.insteadOf", f.origin},
				{"http.proxy", "http://127.0.0.1:1"},
			} {
				f.setup.Run(f.request.Clone, f.git, "config", "--add", setting[0], setting[1])
			}
			f.setup.Run(f.request.Clone, f.git, "remote", "set-url", "origin", "https://127.0.0.1:1/planted")

			// The branch moves at origin, and the shared clone does not fetch it.
			second := f.commit(t, "base\nfirst\nsecond\n")
			f.request.Head = second
			f.provision(t, f.request)
			if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != second {
				t.Fatalf("the review clone stands on %s, want the head given %s", at, second)
			}
			if holds(second) {
				t.Errorf("the shared clone holds %s, want it untouched: the fetch from origin goes into the review clone", second)
			}
			if !slices.ContainsFunc(logged, func(line string) bool {
				return strings.Contains(line, "made again") && strings.Contains(line, f.origin)
			}) {
				t.Errorf("the provision logged %q, want a line saying the clone is made again to fetch from %s", logged, f.origin)
			}
			if tc.lease && minted != 1 {
				t.Errorf("the fetch from origin asked for the read lease %d times, want once", minted)
			}
			if left, err := os.ReadDir(credentials); err != nil || len(left) != 0 {
				t.Errorf("the credential directory holds %v (%v) after the fetch, want nothing", left, err)
			}

			// A fresh clone, at a head the shared clone lacks again.
			if err := RemoveReviewClone(f.request.Dir); err != nil {
				t.Fatal(err)
			}
			third := f.commit(t, "base\nfirst\nsecond\nthird\n")
			f.request.Head = third
			f.provision(t, f.request)
			if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != third {
				t.Fatalf("the fresh review clone stands on %s, want the head given %s", at, third)
			}

			nowhere := strings.Repeat("ab", 20)
			f.request.Head = nowhere
			if err := ProvisionReviewClone(context.Background(), f.run, f.request); err == nil || !strings.Contains(err.Error(), nowhere) || !strings.Contains(err.Error(), f.first) {
				t.Fatalf("a provision at %s, which origin does not hold either (the shared clone's branch at %s) = %v, want a refusal naming both", nowhere, f.first, err)
			}

			// An origin URL that names a command.
			marker := filepath.Join(t.TempDir(), "ran")
			command := "ext::sh -c touch% " + marker
			fourth := f.commit(t, "base\nfirst\nsecond\nthird\nfourth\n")
			named := f.request
			named.Head = fourth
			named.Origin = OriginWithHelper(command)
			if err := ProvisionReviewClone(context.Background(), f.run, named); err == nil || !strings.Contains(err.Error(), fourth) || !strings.Contains(err.Error(), "ext::") {
				t.Fatalf("a provision at %s from origin %q = %v, want a refusal naming the head and that origin", fourth, command, err)
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatalf("the origin's command ran: %s exists (%v)", marker, err)
			}
		})
	}
}

// A pod reviewer's clone fetches a head the shared clone lacks from GitHub with the reviewer's own
// credential helper (OriginWithHelper): git asks `legion git-credential`, here a stand-in first on
// PATH that answers as the reviewer's gh bundle does, for https://github.com and the repository's
// path, and presents the token it answers. The stand-in GitHub takes no request without that
// token, so a fetch that does not ask the helper, or asks it for no path, cannot have the head, and
// the provision is refused.
func TestAPodReviewersCloneFetchesAHeadTheSharedCloneLacksWithItsOwnCredentialHelper(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	run, github := f.podReviewerGitHub(t)

	// The branch moves at GitHub, and the shared clone does not fetch it.
	second := f.commit(t, "base\nfirst\nsecond\n")
	f.setup.Run(f.origin, f.git, "push", "--quiet", github.remote, "HEAD:refs/heads/"+Bookmark("ACME-4"))
	if _, err := f.setup.Try(f.request.Clone, f.git, "cat-file", "-e", second+"^{commit}"); err == nil {
		t.Fatalf("the shared clone holds %s, so this test would fetch nothing from GitHub", second)
	}
	f.request.Head = second
	f.request.Origin = OriginWithHelper(GitHubURL(f.request.Repo))
	if err := ProvisionReviewClone(context.Background(), run, f.request); err != nil {
		t.Fatalf("a provision at %s, which the shared clone lacks and GitHub holds: %v", second, err)
	}
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != second {
		t.Fatalf("the review clone stands on %s, want the head given %s", at, second)
	}
	github.tokensPresented(t, podReviewerToken)
}

// podReviewerToken is the one token a pod reviewer's GitHub stand-in takes (podReviewerGitHub).
const podReviewerToken = "reviewer-helper-token"

// podReviewerGitHub is a GitHub stand-in that takes podReviewerToken alone, and a runner whose git
// reaches it and finds first on PATH a stand-in `legion`, which answers `git-credential get` as the
// reviewer's gh bundle does: with that token, for github.com and acme/widgets alone.
func (f reviewFixture) podReviewerGitHub(t *testing.T) (Runner, *gitHubStandIn) {
	t.Helper()
	github := newGitHubStandIn(t, false, podReviewerToken)
	bin := t.TempDir()
	writeExecutable(t, filepath.Join(bin, "legion"), `#!/bin/sh
[ "$1 $2" = "git-credential get" ] || exit 0
request=$(cat)
printf '%s\n' "$request" | grep -qx 'host=github.com' || exit 0
printf '%s\n' "$request" | grep -qx 'path=acme/widgets' || exit 0
printf 'username=x-access-token\npassword=%s\n' '`+podReviewerToken+`'
`)
	env := slices.Concat(f.setup.Env, github.env, []string{"PATH=" + bin + ":" + filepath.Dir(f.git) + ":/usr/bin:/bin"})
	return NewRunnerIn(procgroup.NoReaper, env, testTimeout, map[string]string{"git": f.git, "jj": f.jj}), github
}

// A reviewer whose issue's pull request merged, and whose branch GitHub then deleted, starts on the
// head the daemon gives it: the pull request's last head, which GitHub keeps (refs/pull/<n>/head)
// and the shared clone does not hold. The request is the one a pod reviewer's role-init makes
// (ReviewRequestFor). The head changes one line of a file its parent holds; the review clone holds
// that parent as a commit and a tree but, as a partial clone, not the file's blob, and GitHub sends
// the head's version as a delta against the parent's (a thin pack). git reads that base from the
// clone's promisor, the shared clone, over the file transport, while it takes the pack in. The
// clone stands on the head with the head's file, and holds the base's blob, which only that delta
// needed, while it still lacks the blob of an older version that nothing read: so the pack was a
// thin one, and the clone fetched no blob of the history besides. Both are read with `rev-list
// --missing=print`, which fetches nothing. A head GitHub does not hold either is refused, naming
// it, and the clone already there stays on the head it stood on.
func TestAPodReviewerStartsOnTheHeadOfAMergedPullRequestWhoseBranchIsGone(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	run, github := f.podReviewerGitHub(t)
	branch := Bookmark("ACME-4")
	var lines strings.Builder
	for line := range 400 {
		lines.WriteString("line " + strconv.Itoa(line) + " of a file big enough that git stores a change to it as a delta\n")
	}
	file := lines.String()
	const changed = "line 200, which the pull request changed, "

	// main takes the file, and the shared clone fetches main.
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", "main")
	f.commit(t, file)
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
	base := f.setup.Run(f.origin, f.git, "rev-parse", "main:notes.txt")
	older := f.setup.Run(f.origin, f.git, "rev-parse", f.base+":notes.txt")

	// The branch, rebased on main, changes one line of the file, and only GitHub takes it.
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", "-B", branch, "main")
	head := f.commit(t, strings.Replace(file, "line 200 ", changed, 1))
	f.setup.Run(f.origin, f.git, "push", "--quiet", "--force", github.remote, "main:refs/heads/main", "HEAD:refs/heads/"+branch, "HEAD:refs/pull/7/head")

	// The pull request merges as GitHub squashes it, and GitHub deletes the branch.
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", "main")
	f.setup.Run(f.origin, f.git, "merge", "--quiet", "--squash", branch)
	f.setup.Run(f.origin, f.git, "commit", "--quiet", "--message", "the pull request (#7)")
	f.setup.Run(f.origin, f.git, "branch", "--quiet", "--delete", "--force", branch)
	f.setup.Run(f.origin, f.git, "push", "--quiet", github.remote, "main:refs/heads/main", ":refs/heads/"+branch)
	if out, err := f.setup.Try(github.remote, f.git, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		t.Fatalf("GitHub still holds %s (%s), so this test reads no deleted branch", branch, out)
	}

	// The shared clone's fetch of the issue's branches prunes the branch, and takes no merge of main's.
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "--prune", "origin", "+refs/heads/"+branch+"*:refs/remotes/origin/"+branch+"*")
	if _, err := f.setup.Try(f.request.Clone, f.git, "cat-file", "-e", head+"^{commit}"); err == nil {
		t.Fatalf("the shared clone holds %s, so this test would fetch nothing from GitHub", head)
	}

	request, err := ReviewRequestFor(f.request.Dir, "ACME-4", claim.RoleReviewer, "main", head)
	if err != nil {
		t.Fatal(err)
	}
	if err := ProvisionReviewClone(context.Background(), run, request); err != nil {
		t.Fatalf("a provision at %s, the head of a merged pull request whose branch is gone, which GitHub holds: %v", head, err)
	}
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != head {
		t.Fatalf("the review clone stands on %s, want the head given %s", at, head)
	}
	if read, err := os.ReadFile(filepath.Join(f.request.Dir, "notes.txt")); err != nil || !strings.Contains(string(read), changed) {
		t.Errorf("the review clone's notes.txt holds no line %q (%v), want the head's file", changed, err)
	}
	if lacking := f.lacking(t, f.request.Dir); slices.Contains(lacking, base) || !slices.Contains(lacking, older) {
		t.Errorf("the review clone lacks %v: it must hold %s, the parent's version of the file, which only a delta of GitHub's pack against it needed, and lack %s, an older version nothing read; else this test met no thin pack", lacking, base, older)
	}
	github.tokensPresented(t, podReviewerToken)

	gone := strings.Repeat("cd", 20)
	request.Head = gone
	if err := ProvisionReviewClone(context.Background(), run, request); err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("a provision at %s, which GitHub does not hold either = %v, want a refusal naming it", gone, err)
	}
	if at := f.setup.Run(f.request.Dir, f.git, "rev-parse", "HEAD"); at != head {
		t.Fatalf("after the refused start the review clone stands on %s, want %s, where it stood", at, head)
	}
}

// The request a pod reviewer's role-init makes fetches a head the shared clone lacks from GitHub
// at the repository the layout names, the issue's recorded repository, with the reviewer's own
// credential helper, and never from a URL the shared clone's configuration names.
func TestAPodReviewersRequestFetchesFromTheRecordedRepository(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	review, err := ReviewLocation("/legion", repo, "ACME-3", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	request, err := ReviewRequestFor(review, "ACME-3", claim.RoleReviewer, "main", strings.Repeat("ab", 20))
	if err != nil {
		t.Fatal(err)
	}
	if request.Origin.IsZero() || request.Origin.URL != GitHubURL(repo) {
		t.Fatalf("the pod reviewer's request fetches from %q (zero: %v), want %s", request.Origin.URL, request.Origin.IsZero(), GitHubURL(repo))
	}
}

// A review clone that is already there is brought to the head at every provision, from the shared
// clone and with no network, as a fresh clone would stand: a reviewer started on it reviews the
// head of now, not the one its clone was first made at. The request gives no head, as a daemon
// that records no pull request head for the issue gives none, so the head is the one the shared
// clone records. What the reviewer wrote in it before stays in a change of its own, and the
// working copy holds the new head's tree, whose blob the clone lacked until the refresh fetched it,
// since jj reads no blob a partial clone lacks; a lock a reviewer's git killed mid-write left in
// the clone does not stop it, and an origin the reviewer's git pointed elsewhere is set back to the
// shared clone.
// Once origin no longer holds the issue's branch and the shared clone has pruned it, the clone
// stands on the default branch instead, never on the branch's stale head; and with neither branch
// at origin, the provision is refused, naming both.
func TestAReviewCloneIsBroughtToTheCurrentHeadAtEachProvision(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	request := f.request
	request.Head = ""
	review := request.Dir
	f.provision(t, request)
	if at := f.setup.Run(review, f.git, "rev-parse", "HEAD"); at != f.first {
		t.Fatalf("the review clone stands on %s, want the first head %s", at, f.first)
	}

	// The branch moves at origin, the shared clone fetches it, the reviewer has written a file of
	// its own in its clone since, its git was killed holding the lock of the branch's ref, and it
	// pointed origin at a repository that is no shared clone.
	second := f.commit(t, "base\nfirst\nsecond\n")
	f.setup.Run(request.Clone, f.git, "fetch", "--quiet", "origin")
	writeFiles(t, review, map[string]string{
		"reviewer-scratch.txt": "notes\n",
		".git/refs/remotes/origin/" + Bookmark(request.Issue) + ".lock": "",
	})
	f.setup.Run(review, f.git, "remote", "set-url", "origin", f.origin)
	f.provision(t, request)
	if at := f.setup.Run(review, f.git, "rev-parse", "HEAD"); at != second {
		t.Fatalf("after the shared clone moved, the review clone stands on %s, want the second head %s", at, second)
	}
	if body, err := os.ReadFile(filepath.Join(review, "notes.txt")); err != nil || string(body) != "base\nfirst\nsecond\n" {
		t.Fatalf("the review clone's working copy holds notes.txt = %q (%v), want the second head's", body, err)
	}
	if url := f.setup.Run(review, f.git, "config", "--local", "remote.origin.url"); url != "file://"+request.Clone {
		t.Fatalf("the refreshed review clone's origin is %s, want the shared clone's file://%s", url, request.Clone)
	}
	// The provision's jj ran in a home of its own (reviewJJEnv), so the reviewer's jj, here the
	// fixture's, makes its per-repository configuration in its own home at its first command in the
	// clone, saying so once.
	if output, err := f.setup.Try(review, f.jj, "status", "-R", review, "--ignore-working-copy"); err != nil {
		t.Fatalf("the reviewer's first jj in its clone: %v\n%s", err, output)
	}
	if empty := f.setup.Run(review, f.jj, "log", "-R", review, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "empty"); empty != "true" {
		t.Fatalf("the review clone's working copy is not an empty change on the head (empty=%s)", empty)
	}
	if kept := f.setup.Run(review, f.jj, "log", "-R", review, "--ignore-working-copy", "-r", `files("reviewer-scratch.txt") & ~@`, "--no-graph", "-T", `"kept"`); kept != "kept" {
		t.Fatalf("the reviewer's own file is in no change of its own after the move: %q", kept)
	}

	// The issue's branch goes from origin and from the shared clone's record of it.
	f.setup.Run(f.origin, f.git, "checkout", "--quiet", "main")
	f.setup.Run(f.origin, f.git, "branch", "--quiet", "--delete", "--force", Bookmark(request.Issue))
	f.setup.Run(request.Clone, f.git, "fetch", "--quiet", "--prune", "origin")
	f.provision(t, request)
	if at := f.setup.Run(review, f.git, "rev-parse", "HEAD"); at != f.base {
		t.Fatalf("after the issue's branch went, the review clone stands on %s, want the default branch's %s", at, f.base)
	}
	// The clone's trunk() is the default branch, which its jj resolves with the issue's branch
	// gone: jj names trunk() after origin's HEAD at `jj git init`, and an alias naming the issue's
	// branch fails every jj command once that branch goes (jj 0.46 resolves it for the short
	// prefixes of each commit it prints, so the provision's own `jj new` fails too).
	if trunk := f.setup.Run(review, f.jj, "log", "-R", review, "--ignore-working-copy", "-r", "trunk()", "--no-graph", "-T", "commit_id"); trunk != f.base {
		t.Fatalf("the review clone's trunk() is %q after the issue's branch went, want the default branch's %s", trunk, f.base)
	}
	request.DefaultBranch = "release/v7"
	if err := ProvisionReviewClone(context.Background(), f.run, request); err == nil || !strings.Contains(err.Error(), Bookmark(request.Issue)) || !strings.Contains(err.Error(), "release/v7") {
		t.Fatalf("a provision with neither branch at origin = %v, want a refusal naming both", err)
	}
}

// A review provision removes the temporary sibling a killed attempt left beside the clone, its
// directory, reviewStagingSuffix and os.MkdirTemp's digits, and never the review clone of a task
// beside it: the task whose slug is review-x has its review clone at `<key>.review-x`, the critic's
// clone of the task whose slug is review is `<key>.review_critic`, and what each task wrote there
// stays.
func TestAReviewProvisionRemovesItsStagingSiblingAndKeepsATasksReviewClone(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	tasks := []string{f.request.Dir + ".review-x", f.request.Dir + ".review_critic"}
	for _, task := range tasks {
		writeFiles(t, task, map[string]string{"work.txt": "the task's\n"})
	}
	staging := f.request.Dir + ".review_4242"
	writeFiles(t, staging, map[string]string{".git/HEAD": "ref: refs/heads/main\n"})
	f.provision(t, f.request)
	for _, task := range tasks {
		if body, err := os.ReadFile(filepath.Join(task, "work.txt")); err != nil || string(body) != "the task's\n" {
			t.Errorf("the task's review clone at %s holds work.txt = %q (%v) after a provision, want it kept", task, body, err)
		}
	}
	if _, err := os.Lstat(staging); !os.IsNotExist(err) {
		t.Errorf("the temporary clone a killed attempt left at %s is still there: %v", staging, err)
	}
}

// A review provision removes a sibling of the clone named its directory, oldReviewStagingPrefix
// and decimal digits alone, as os.MkdirTemp named an earlier release's temporary clone, and never
// the review clone of a task whose slug begins with review- and goes on with anything but digits
// alone: what the tasks review-x and review-12a wrote in theirs stays.
func TestAReviewProvisionRemovesAnOldStagingSiblingOfDigitsAndKeepsATasksReviewClone(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.request.Dir + ".review-4242"
	writeFiles(t, old, map[string]string{".git/HEAD": "ref: refs/heads/main\n"})
	tasks := []string{f.request.Dir + ".review-x", f.request.Dir + ".review-12a"}
	for _, task := range tasks {
		writeFiles(t, task, map[string]string{"work.txt": "the task's\n"})
	}
	f.provision(t, f.request)
	for _, task := range tasks {
		if body, err := os.ReadFile(filepath.Join(task, "work.txt")); err != nil || string(body) != "the task's\n" {
			t.Errorf("the task's review clone at %s holds work.txt = %q (%v) after a provision, want it kept", task, body, err)
		}
	}
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Errorf("the temporary clone an earlier release left at %s is still there: %v", old, err)
	}
}

// A provision of a review clone works in the clone and in the temporary siblings makeReviewClone
// makes it in, so a pod's role-init shows each of its commands those alone (ReviewProvisionDirs):
// the clone where it stands, and each sibling named its name, reviewStagingSuffix and digits. It
// names neither another review role's clone nor that clone's temporary sibling, nor a task's review
// clone or its temporary sibling, nor a sibling whose suffix goes on with anything but digits, nor
// the clone of an issue whose key begins with this one's. A parent that is not there is refused,
// naming the clone.
func TestAReviewProvisionWorksInItsCloneAndItsOwnTemporarySiblingsAlone(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "reviews", "acme", "widgets")
	clone := filepath.Join(parent, "acme-3")
	if dirs, err := ReviewProvisionDirs(clone); err == nil || !strings.Contains(err.Error(), clone) {
		t.Errorf("ReviewProvisionDirs with no parent = %v, %v, want an error naming %s", dirs, err, clone)
	}
	for _, name := range []string{
		"acme-3.review_12", "acme-3.review_345", "acme-3.review_x", "acme-3.review_", "acme-3.review_12a",
		"acme-3_critic", "acme-3_critic.review_12", "acme-3.part", "acme-3.part.review_12", "acme-30.review_12",
	} {
		if err := os.MkdirAll(filepath.Join(parent, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	staging := []string{clone + ".review_12", clone + ".review_345"}
	if dirs, err := ReviewProvisionDirs(clone); err != nil || !slices.Equal(dirs, staging) {
		t.Errorf("ReviewProvisionDirs before the clone stands = %v, %v, want its temporary siblings %v alone", dirs, err, staging)
	}
	if err := os.MkdirAll(clone, 0o700); err != nil {
		t.Fatal(err)
	}
	if dirs, err := ReviewProvisionDirs(clone); err != nil || !slices.Equal(dirs, append([]string{clone}, staging...)) {
		t.Errorf("ReviewProvisionDirs = %v, %v, want the clone and its temporary siblings %v alone", dirs, err, staging)
	}
}

// gitCommandLog runs every command through Runner and keeps each git command it ran, its argv and
// its environment.
type gitCommandLog struct {
	Runner
	mu       sync.Mutex
	commands []Command
}

func (l *gitCommandLog) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] == "git" {
		l.mu.Lock()
		l.commands = append(l.commands, Command{Argv: slices.Clone(command.Argv), Env: slices.Clone(command.Env)})
		l.mu.Unlock()
	}
	return l.Runner.Run(ctx, command)
}

func (l *gitCommandLog) ran() []Command {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.commands)
}

// gitReads is the value git reads for key under command's environment and the `-c` pairs its argv
// holds before the first other argument, run through run in dir, a directory that holds no
// repository, so only what command itself carries and what run adds to every process can answer:
// "" where git reads no value.
func gitReads(t *testing.T, run Runner, command Command, dir, key string) string {
	t.Helper()
	argv := []string{"git"}
	for i := 1; i+1 < len(command.Argv) && command.Argv[i] == "-c"; i += 2 {
		argv = append(argv, "-c", command.Argv[i+1])
	}
	result, err := run.Run(context.Background(), Command{Argv: append(argv, "config", "--get", key), Env: command.Env, Dir: dir, Timeout: testTimeout})
	if err != nil {
		t.Fatalf("read %s as %q reads it: %v", key, strings.Join(command.Argv, " "), err)
	}
	if result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Stdout)
}

// Every git of a review clone's provision reads the four pack settings (packWindowConfig), which
// bound the pack windows gVisor counts as the pod's memory: that git reads no system configuration,
// so the image's /etc/gitconfig does not reach it, and its runner removes the role environment's
// pairs, so it reads them from its own environment (reviewProvisionEnv, reviewInspectEnv) or, for
// the fetch from origin, whose credential carries pairs of its own, from its command line
// (fetchFromOrigin). The provisions are a new clone, a clone made again to fetch a head only
// origin holds, and a clone already there brought to its head. The control is a git with no
// configuration of its own under the same runner, which reads none of the four: what each command
// reads is its own.
func TestEveryGitOfAReviewClonesProvisionReadsThePackWindows(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	run := f.run
	log := &gitCommandLog{Runner: run}
	f.run = log
	f.request.Origin = OriginWithHelper(f.origin)
	f.provision(t, f.request)
	f.request.Head = f.commit(t, "base\nfirst\nsecond\n")
	f.provision(t, f.request)
	f.provision(t, f.request)
	commands := log.ran()
	if !slices.ContainsFunc(commands, func(c Command) bool { return slices.Contains(c.Argv, "fetch") && slices.Contains(c.Argv, f.origin) }) {
		t.Fatalf("no git of the provisions fetched from origin %s, so this test reads no fetch from origin: %d commands", f.origin, len(commands))
	}
	dir := t.TempDir()
	bare := Command{Argv: []string{"git", "status"}, Env: slices.Clone(isolatedGitConfig)}
	for _, pair := range packWindows {
		if got := gitReads(t, run, bare, dir, pair[0]); got != "" {
			t.Fatalf("control: a git with no configuration of its own reads %s=%q, want nothing", pair[0], got)
		}
	}
	for _, command := range commands {
		for _, pair := range packWindows {
			if got := gitReads(t, run, command, dir, pair[0]); got != pair[1] {
				t.Errorf("%q reads %s=%q, want %q", strings.Join(command.Argv, " "), pair[0], got, pair[1])
			}
		}
	}
}

// IssueWorkspace answers the issue's own workspace for a reviewer's clone, and any other directory
// as it is: the launcher's git lock sweep and its read of the workspace's creation work the issue's
// workspace whichever role's LEGION_WORKSPACE they read.
func TestIssueWorkspaceIsTheWorkspaceOfAReviewClonesIssue(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	located, err := Location("/legion", repo, "ACME-3")
	if err != nil {
		t.Fatal(err)
	}
	review, err := ReviewLocation("/legion", repo, "ACME-3", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		review:                                located.Dir,
		located.Dir:                           located.Dir,
		"":                                    "",
		"/legion/reviews/acme/widgets":        "/legion/reviews/acme/widgets",
		"/elsewhere/reviews/acme/w/acme-3":    "/elsewhere/workspaces/acme/w/acme-3",
		"/legion/reviews/acme/widgets/ACME-3": "/legion/reviews/acme/widgets/ACME-3",
	} {
		if got := IssueWorkspace(dir); got != want {
			t.Errorf("IssueWorkspace(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestEachReviewRoleHasADistinctValidatedClone(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	state := t.TempDir()
	shared, err := Location(state, repo, "ACME-3")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		dir, err := ReviewLocation(state, repo, "ACME-3", role)
		if err != nil {
			t.Fatal(err)
		}
		if seen[dir] || dir == shared.Dir || IssueWorkspace(dir) != shared.Dir {
			t.Fatalf("clone of %s = %s, inverted to %s, want its own clone of %s", role, dir, IssueWorkspace(dir), shared.Dir)
		}
		seen[dir] = true
		request, err := ReviewRequestFor(dir, "ACME-3", role, "main", strings.Repeat("a", 40))
		if err != nil || request.Dir != dir || request.Clone != shared.Clone {
			t.Fatalf("request for %s = %+v, %v", role, request, err)
		}
		if role != "critic" {
			if _, err := ReviewRequestFor(dir, "ACME-3", "critic", "main", ""); err == nil {
				t.Fatalf("critic accepted the clone of %s", role)
			}
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	base := filepath.Join(ReviewRoot(state), "acme", "widgets", "acme-3")
	for _, bad := range []string{base + "_", base + "_Bad", base + "_reviewer"} {
		if got := IssueWorkspace(bad); got != bad {
			t.Errorf("IssueWorkspace(%s) = %s, want the unrecognized path unchanged", bad, got)
		}
	}
	for _, role := range []claim.Role{"../critic", "Bad", "controller", "sub-owner"} {
		if _, err := ReviewLocation(state, repo, "ACME-3", role); err == nil {
			t.Errorf("ReviewLocation accepted invalid role %q", role)
		}
	}
	for _, other := range []string{base + ".review_12", base + ".part", filepath.Join(filepath.Dir(base), "acme-30_critic")} {
		if err := os.MkdirAll(other, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	clones, err := ReviewClones(state, repo, "ACME-3")
	if err != nil || len(clones) != len(seen) {
		t.Fatalf("ReviewClones = %v, %v, want the three role clones", clones, err)
	}
	for _, dir := range clones {
		if !seen[dir] {
			t.Errorf("ReviewClones included unrelated directory %s", dir)
		}
	}
}

func TestReviewRolesReadTheTaskHeadOutsideTheWritersCheckout(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	taskHead := f.commit(t, "task pull request head\n")
	f.setup.Run(f.request.Clone, f.git, "fetch", "--quiet", "origin")
	shared, err := Location(stateDirOf(f.request.Dir), f.request.Repo, f.request.Issue)
	if err != nil {
		t.Fatal(err)
	}
	writerTask, err := TaskDir(shared.Dir, claim.TaskBranch(f.request.Issue, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(writerTask, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(writerTask, "notes.txt"), []byte("unpublished tester change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var clones []string
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		request := f.request
		request.Dir, err = ReviewLocation(stateDirOf(f.request.Dir), f.request.Repo, f.request.Issue, role)
		if err != nil {
			t.Fatal(err)
		}
		request.Head = taskHead
		f.provision(t, request)
		if head := f.setup.Run(request.Dir, f.git, "rev-parse", "HEAD"); head != taskHead {
			t.Fatalf("%s's clone stands at %s, want task PR head %s", role, head, taskHead)
		}
		body, err := os.ReadFile(filepath.Join(request.Dir, "notes.txt"))
		if err != nil || string(body) != "task pull request head\n" || request.Dir == writerTask {
			t.Fatalf("%s read %q at %s, %v, want the task head outside writer checkout %s", role, body, request.Dir, err, writerTask)
		}
		clones = append(clones, request.Dir)
	}
	if clones[0] == clones[1] || clones[1] == clones[2] || clones[0] == clones[2] {
		t.Fatalf("review roles share checkout paths %v", clones)
	}
}

func TestReviewCloneCleanupFinishesInterruptedRemovals(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			repo := ghrepo.MustParse("acme/widgets")
			base, err := ReviewLocation(state, repo, "ACME-3", claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			dir, err := ReviewLocation(state, repo, "ACME-3", role)
			if err != nil {
				t.Fatal(err)
			}
			// Only the rename survived the interrupted removal.
			writeFiles(t, removingPath(dir), map[string]string{"unfinished.txt": "remove\n"})
			kept := []string{base + "_reviewer.removing", base + "_Bad.removing", base + "_.removing",
				base + ".review-12", base + ".part", base + ".removing.removing",
				filepath.Join(filepath.Dir(base), "acme-30_critic.removing")}
			for _, path := range kept {
				writeFiles(t, path, map[string]string{"kept.txt": "keep\n"})
			}
			want := []string{base}
			if dir != base {
				want = append(want, dir)
			}
			clones, err := ReviewClones(state, repo, "ACME-3")
			if err != nil || !slices.Equal(clones, want) {
				t.Fatalf("removing-only ReviewClones = %v, %v, want %v", clones, err, want)
			}
			// A retry can see both the clone and its old staging sibling. Remove each path once.
			writeFiles(t, dir, map[string]string{"fresh.txt": "remove\n"})
			clones, err = ReviewClones(state, repo, "ACME-3")
			if err != nil || !slices.Equal(clones, want) {
				t.Fatalf("clone plus removal ReviewClones = %v, %v, want %v without duplicates", clones, err, want)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			for _, clone := range clones {
				if err := RemoveReviewClone(clone); err != nil {
					t.Fatalf("retry cleanup of %s: %v", clone, err)
				}
			}
			for _, gone := range []string{dir, removingPath(dir)} {
				if _, err := os.Lstat(gone); !os.IsNotExist(err) {
					t.Errorf("interrupted clone %s remains: %v", gone, err)
				}
			}
			for _, path := range kept {
				if body, err := os.ReadFile(filepath.Join(path, "kept.txt")); err != nil || string(body) != "keep\n" {
					t.Errorf("unrelated or malformed sibling %s changed: %q, %v", path, body, err)
				}
			}
			clones, err = ReviewClones(state, repo, "ACME-3")
			if err != nil || !slices.Equal(clones, []string{base}) {
				t.Fatalf("completed cleanup selection = %v, %v, want unconditional built-in cleanup", clones, err)
			}
		})
	}
}
