package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The repository paths the check reads: Dispatch's store migrations, and the script that names
// the release production ran before the change.
const (
	migrationsDir = "packages/envoy/internal/dispatch/store/migrations"
	releaseScript = "packages/envoy/scripts/build-dispatch-build.sh"
)

// releaseTrees are the trees whose non-test Go and SQL the newest release's reads and writes come
// from: the Dispatch server's command and its packages, read at the release's commit.
var releaseTrees = []string{"packages/envoy/cmd/dispatch", "packages/envoy/internal/dispatch"}

// change is what a check compares: the head, its merge base with main and the forward migrations
// the head adds, in version order.
type change struct {
	Root  string
	Head  string
	Main  string
	Base  string
	Added []pgmigrate.Migration
}

// repository runs git in one checkout.
type repository struct{ dir string }

// git runs git in r.dir, -C r.dir and its working directory both, with args and answers its
// standard output, or an error carrying its standard error.
func (r repository) git(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.dir}, args...)...)
	cmd.Dir = r.dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (r repository) commit(ctx context.Context, revision string) (string, error) {
	out, err := r.git(ctx, "rev-parse", "--verify", "--quiet", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit of %s: %w", revision, r.dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// readChange reads the change in the checkout at dir: its head, origin/main, their merge base, and
// the forward migrations the head adds to Dispatch's store since that base. The base is the merge
// base with main on a pull request and in a merge group alike, never merge_group.base_sha, which a
// queue builds on the group ahead, so a diff from it holds this group's entry alone
// (.github/ci-notes/ci.md, "The commit a change is measured against").
func readChange(ctx context.Context, dir string) (change, error) {
	top, err := repository{dir}.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return change{}, fmt.Errorf("find the repository: %w", err)
	}
	r := repository{strings.TrimSpace(string(top))}
	c := change{Root: r.dir}
	if c.Head, err = r.commit(ctx, "HEAD"); err != nil {
		return change{}, err
	}
	if c.Main, err = r.commit(ctx, "origin/main"); err != nil {
		return change{}, fmt.Errorf("the checkout has no origin/main to measure the change against; fetch main and the release tags: %w", err)
	}
	base, err := r.git(ctx, "merge-base", "HEAD", "origin/main")
	if err != nil {
		return change{}, fmt.Errorf("the merge base of HEAD and origin/main: %w", err)
	}
	c.Base = strings.TrimSpace(string(base))
	names, err := r.git(ctx, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", c.Base, "HEAD", "--", migrationsDir+"/*.up.sql")
	if err != nil {
		return change{}, fmt.Errorf("list the forward migrations HEAD adds: %w", err)
	}
	var paths []string
	for _, name := range strings.Split(strings.TrimRight(string(names), "\x00"), "\x00") {
		if name != "" {
			paths = append(paths, name)
		}
	}
	if len(paths) == 0 {
		return c, nil
	}
	added := fstest.MapFS{}
	texts, err := r.blobs(ctx, "HEAD", paths)
	if err != nil {
		return change{}, err
	}
	for i, p := range paths {
		added["migrations/"+path.Base(p)] = &fstest.MapFile{Data: texts[i]}
	}
	if c.Added, err = pgmigrate.Load(added, "migrations"); err != nil {
		return change{}, fmt.Errorf("the forward migrations HEAD adds: %w", err)
	}
	return c, nil
}

// readTree reads every file of dir at commit, by name, as the existing edited-migrations check
// reads a base's migrations: listed with git ls-tree and read from git's objects, never from the
// working tree, which may have deleted or edited them.
func (r repository) readTree(ctx context.Context, commit, dir string) (map[string][]byte, error) {
	listing, err := r.git(ctx, "ls-tree", "-z", "--name-only", commit+":"+dir)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	var names []string
	for _, name := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = path.Join(dir, name)
	}
	texts, err := r.blobs(ctx, commit, paths)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(names))
	for i, name := range names {
		files[name] = texts[i]
	}
	return files, nil
}

// blobs reads each of paths at commit through one git cat-file --batch, in the order given.
func (r repository) blobs(ctx context.Context, commit string, paths []string) ([][]byte, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var request strings.Builder
	for _, p := range paths {
		if strings.ContainsAny(p, "\n") {
			return nil, fmt.Errorf("read %q at %s: a path with a line break cannot be read through git cat-file --batch", p, commit)
		}
		request.WriteString(commit + ":" + p + "\n")
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", r.dir, "cat-file", "--batch")
	cmd.Dir = r.dir
	cmd.Stdin = strings.NewReader(request.String())
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file --batch at %s: %w: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	reader := bufio.NewReader(bytes.NewReader(out))
	texts := make([][]byte, len(paths))
	for i, p := range paths {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("read %s at %s: git cat-file answered no header: %w", p, commit, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("read %s at %s: git cat-file answered %q", p, commit, strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("read %s at %s: git cat-file answered the size %q", p, commit, fields[2])
		}
		texts[i] = make([]byte, size)
		if _, err := io.ReadFull(reader, texts[i]); err != nil {
			return nil, fmt.Errorf("read %s at %s: %w", p, commit, err)
		}
		if _, err := reader.Discard(1); err != nil {
			return nil, fmt.Errorf("read %s at %s: %w", p, commit, err)
		}
	}
	return texts, nil
}

// readBaseSet reads the base's migration directory, every file as the base commit holds it, as a
// set laid out as the runner reads one (its files under migrations/), and the base's forward
// migrations in the runner's order.
func readBaseSet(ctx context.Context, root, base string) (fstest.MapFS, []pgmigrate.Migration, error) {
	files, err := repository{root}.readTree(ctx, base, migrationsDir)
	if err != nil {
		return nil, nil, err
	}
	set := fstest.MapFS{}
	for name, text := range files {
		set["migrations/"+name] = &fstest.MapFile{Data: text}
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		return nil, nil, fmt.Errorf("load the base's migrations: %w", err)
	}
	return set, migrations, nil
}

// resolveRelease asks the script CI's two-build job asks for the release production ran before
// the change: the newest legion-envoy-v* tag that is an ancestor of the merge base of HEAD and
// origin/main. It answers the release's commit and the script's note naming the tag.
func resolveRelease(ctx context.Context, root string) (commit, note string, err error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "bash", path.Join(root, releaseScript), "--previous-release", "--resolve")
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("%s --previous-release --resolve: %w: %s", releaseScript, err, strings.TrimSpace(stderr.String()))
	}
	commit = strings.TrimSpace(stdout.String())
	if _, err := (repository{root}).commit(ctx, commit); err != nil {
		return "", "", fmt.Errorf("%s --previous-release --resolve printed %q: %w", releaseScript, commit, err)
	}
	return commit, strings.TrimSpace(stderr.String()), nil
}
