package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// This file is how `legion project save-workspaces` reads an issue pod's disk. A shell in a pod's
// roles container runs as the launcher's user, outside every role's namespaces, with every role's
// credentials in reach, and the clone's git and jj configuration is every role's to write: a git or
// jj run there obeys whatever program a role named in it. So the pod runs only tar and find, which
// read no configuration, and python3 in isolated mode reading files; every git command that
// touches the pod's objects runs in a container with no network and no credential
// (saveBundleScript), as "Carrying unpushed work out of an issue's pod" in docs/kubernetes.md says.

// projectPods is how a run reaches the project's pods: the list of them, and a command run in a
// pod's roles container, with stdin when it is not nil.
type projectPods interface {
	list(ctx context.Context) ([]projectPod, error)
	exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error
}

// projectPod is one pod that carries the project's label: its name, the issue it holds ("" for a
// pod that holds none, such as the controller's), and its phase.
type projectPod struct {
	name, issue, phase string
}

// The labels the daemon puts on each pod of a project (internal/runtime/sandbox's labelProject and
// labelIssue), and the container whose disk is mounted at sandbox.TreeRoot.
const (
	podProjectLabel = "legion.dev/project"
	podIssueLabel   = "legion.dev/issue"
	podContainer    = "roles"
)

// kubectlPods reaches the pods through kubectl, under its current context or the one named.
type kubectlPods struct {
	context, namespace, project string
}

func (k kubectlPods) args(args ...string) []string {
	var base []string
	if k.context != "" {
		base = append(base, "--context", k.context)
	}
	return slices.Concat(base, []string{"--namespace", k.namespace}, args)
}

func (k kubectlPods) list(ctx context.Context) ([]projectPod, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "kubectl", k.args("get", "pods", "--selector", podProjectLabel+"="+k.project, "--output", "json")...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("kubectl get pods: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var listed struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		return nil, fmt.Errorf("read kubectl's list of pods: %w", err)
	}
	pods := make([]projectPod, 0, len(listed.Items))
	for _, item := range listed.Items {
		pods = append(pods, projectPod{name: item.Metadata.Name, issue: item.Metadata.Labels[podIssueLabel], phase: item.Status.Phase})
	}
	return pods, nil
}

func (k kubectlPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "--stdin")
	}
	args = slices.Concat(args, []string{pod, "--container", podContainer, "--"}, argv)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "kubectl", k.args(args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("kubectl exec %s %s: %w: %s", pod, argv[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// podListingScript writes a tar of the small files that say what the pod's disk holds, its root
// the first argument: each clone's refs, packed refs and the HEAD and gitdir of each of its git
// worktrees, and the .git of each working copy. find follows no symbolic link, and the root is
// refused when it is reached through one.
const podListingScript = `set -eu
root=$1
cd -P "$root"
if [ "$(pwd -P)" != "$root" ]; then echo "$root is reached through a symbolic link" >&2; exit 3; fi
{
  if [ -d repos/github.com ]; then
    find repos/github.com -mindepth 3 -maxdepth 3 -name .git -type d -print | while IFS= read -r git; do
      find "$git" -mindepth 1 -maxdepth 1 -name packed-refs -type f -print0
      if [ -d "$git/refs" ]; then find "$git/refs" -type f -print0; fi
      if [ -d "$git/worktrees" ]; then find "$git/worktrees" -mindepth 2 -maxdepth 2 -type f \( -name HEAD -o -name gitdir \) -print0; fi
    done
  fi
  if [ -d workspaces ]; then find workspaces -mindepth 4 -maxdepth 4 -name .git -type f -print0; fi
} | tar --null --no-recursion -cf - -T -
`

// podObjectsScript writes a tar of the objects of the clone its first argument names, but for
// objects/info, whose alternates would borrow objects from elsewhere.
const podObjectsScript = `set -eu
objects=$1/.git/objects
cd -P "$objects"
if [ "$(pwd -P)" != "$objects" ]; then echo "$objects is reached through a symbolic link" >&2; exit 3; fi
exec tar --hard-dereference --exclude=./info -cf - .
`

// saveBundleScript makes a bundle of the commits a pod holds and origin lacks, in a container with
// no network and no credential: its arguments are the directory it reads and writes, the bare
// clone of origin (read-only), the tar of the pod's objects in that directory, the bundle to
// write there, and each head to bundle. A head the objects lack fails the script.
const saveBundleScript = `set -eu
work=$1 origin=$2 objects=$1/$3 bundle=$1/$4
shift 4
odd=$(tar -tvf "$objects" | awk '$1 !~ /^[-d]/')
if [ -n "$odd" ]; then echo "$objects holds entries that are neither files nor directories: $odd" >&2; exit 3; fi
repo=$(mktemp -d)/pod.git
git init --quiet --bare "$repo"
tar -C "$repo/objects" -xf "$objects"
printf '%s\n' "$origin/objects" > "$repo/objects/info/alternates"
n=0
for head do
  git -C "$repo" update-ref "refs/heads/save-$n" "$head"
  n=$((n + 1))
done
git -C "$repo" bundle create "$bundle" --branches --not --alternate-refs
`

// dockerContainer runs saveBundleScript in a container of image, dir mounted at /w and origin's
// clone, read-only, at /origin.git, as this process's user, with no network, no capability and no
// credential.
func dockerContainer(ctx context.Context, image, dir, origin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", slices.Concat([]string{"run", "--rm", "--interactive",
		"--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--env", "HOME=/tmp",
		"--mount", "type=bind,source=" + dir + ",target=/w",
		"--mount", "type=bind,source=" + origin + ",target=/origin.git,readonly",
		"--entrypoint", "sh", image, "-s", "--", "/w", "/origin.git"}, args)...)
	cmd.Stdin = strings.NewReader(saveBundleScript)
	return cmd.CombinedOutput()
}

// podChangesScript compares each tracked file of the working copy its first argument names with
// the entries of a commit's tree on stdin (`git ls-tree -r -z`), hashing each as a git blob of
// the algorithm its second argument names, and writes `<status>\t<path>\0` for each that differs:
// M, D or T as git status writes them. It reads files alone: no parent directory is followed
// through a symbolic link, and no file is opened that is not a regular file. It exits 3 when the
// working copy's directory is gone.
const podChangesScript = `import hashlib, os, stat, sys

FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC

def directory(root, parent):
    fd = os.dup(root)
    for part in parent.split(b"/") if parent else []:
        try:
            child = os.open(part, FLAGS | os.O_DIRECTORY, dir_fd=fd)
        except (FileNotFoundError, NotADirectoryError, OSError):
            os.close(fd)
            return None
        os.close(fd)
        fd = child
    return fd

def blob(algorithm, size, chunks):
    digest = hashlib.new(algorithm)
    digest.update(b"blob %d\0" % size)
    for chunk in chunks:
        digest.update(chunk)
    return digest.hexdigest().encode()

def judge(fd, name, mode, oid, algorithm):
    if fd is None:
        return b"D"
    try:
        info = os.stat(name, dir_fd=fd, follow_symlinks=False)
    except (FileNotFoundError, NotADirectoryError):
        return b"D"
    if mode == b"120000":
        if not stat.S_ISLNK(info.st_mode):
            return b"T"
        target = os.readlink(name, dir_fd=fd)
        return None if blob(algorithm, len(target), [target]) == oid else b"M"
    if not stat.S_ISREG(info.st_mode):
        return b"T"
    if (mode == b"100755") != bool(info.st_mode & 0o100):
        return b"M"
    file = os.open(name, FLAGS | os.O_NONBLOCK, dir_fd=fd)
    try:
        info = os.fstat(file)
        if not stat.S_ISREG(info.st_mode):
            return b"T"
        chunks = iter(lambda: os.read(file, 1 << 20), b"")
        return None if blob(algorithm, info.st_size, chunks) == oid else b"M"
    finally:
        os.close(file)

def main():
    workspace, algorithm = os.fsencode(sys.argv[1]), sys.argv[2]
    try:
        root = os.open(workspace, FLAGS | os.O_DIRECTORY)
    except FileNotFoundError:
        sys.exit(3)
    out = sys.stdout.buffer
    parent, fd = None, None
    for record in sys.stdin.buffer.read().split(b"\0"):
        if not record:
            continue
        meta, path = record.split(b"\t", 1)
        mode, kind, oid = meta.split(b" ")
        if kind != b"blob":
            continue
        head, _, name = path.rpartition(b"/")
        if head != parent:
            if fd is not None:
                os.close(fd)
            parent, fd = head, directory(root, head)
        status = judge(fd, name, mode, oid, algorithm)
        if status:
            out.write(status + b"\t" + path + b"\0")

main()
`

// readPodChanges runs podChangesScript in pod over the working copy at dir, against commit's tree
// as `git ls-tree -r -z` wrote it, and answers each tracked file that differs, in the tree's
// order, or gone where the directory is.
func readPodChanges(ctx context.Context, pods projectPods, pod, dir, commit string, trees [][]byte, index []indexEntry) (changes []fileChange, gone bool, err error) {
	tree := trees[0]
	algorithm := "sha1"
	if len(commit) == 64 {
		algorithm = "sha256"
	}
	tracked := map[string]bool{}
	for _, record := range bytes.Split(tree, []byte{0}) {
		if _, path, ok := bytes.Cut(record, []byte{'\t'}); ok {
			tracked[string(path)] = true
		}
	}
	var out bytes.Buffer
	err = pods.exec(ctx, pod, bytes.NewReader(tree), &out, "python3", "-I", "-c", podChangesScript, dir, algorithm)
	var exited interface{ ExitCode() int }
	if errors.As(err, &exited) && exited.ExitCode() == 3 {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("compare its files with %s: %w", commit, err)
	}
	for _, record := range bytes.Split(out.Bytes(), []byte{0}) {
		if len(record) == 0 {
			continue
		}
		status, path, ok := bytes.Cut(record, []byte{'\t'})
		if !ok || len(status) != 1 || !bytes.Contains([]byte("MDT"), status) || !tracked[string(path)] {
			return nil, false, fmt.Errorf("the comparison with %s answered a record that names no tracked file: %q", commit, record)
		}
		changes = append(changes, fileChange{status: status[0], path: string(path)})
	}
	return changes, false, nil
}

// podDisk is what the listing of a pod's disk holds: each clone by its repository, and each
// working copy's directory, as the pod sees it, that holds a .git.
type podDisk struct {
	clones map[ghrepo.Repository]*podClone
	copies map[string]bool
}

// podClone is one clone of a pod's disk: its refs, the packed ones under the loose ones, and its
// git worktrees by id.
type podClone struct {
	repo      ghrepo.Repository
	refs      map[string]string
	worktrees map[string]*worktreeRecord
}

// worktreeRecord is one git worktree of a clone: the HEAD and the gitdir its directory holds, and
// the entries of its index.
type worktreeRecord struct {
	head, gitdir string
	index        []indexEntry
}

// indexEntry is one entry of a git index: its path, mode, object and stage, and its intent-to-add
// and skip-worktree flags.
type indexEntry struct {
	path, oid                 string
	mode                      uint32
	stage                     int
	intentToAdd, skipWorktree bool
}

// listingMember is the shape of each file the listing can hold, below the pod's tree root.
var listingMember = regexp.MustCompile(`^(?:repos/github\.com/([^/]+)/([^/]+)/\.git/(packed-refs|refs/.+|worktrees/([^/]+)/(HEAD|gitdir))|workspaces/([^/]+)/([^/]+)/([^/]+)/\.git)$`)

// objectID is the shape of a commit id, of either of git's object formats.
var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// listingFileLimit bounds what the run reads of one file of the listing.
const listingFileLimit = 64 << 20

// listingLimit bounds the listing of one pod's disk (podListingScript): the files it holds are
// refs, pointers and a packed-refs, and a project's pods are read eight at a time, so a disk whose
// listing is larger than this is one no run reads into memory.
const listingLimit = 256 << 20

// boundedBuffer keeps what a pod wrote up to limit bytes and refuses the write that passes it, so
// a file a role made large, or a listing with no end, stops that pod's read instead of this
// process.
type boundedBuffer struct {
	limit int
	held  bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.held.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("the listing passed the %d bytes one pod's disk may list", b.limit)
	}
	return b.held.Write(p)
}

// listPodDisk lists pod's disk with podListingScript and reads the listing.
func listPodDisk(ctx context.Context, pods projectPods, pod string) (podDisk, error) {
	listing := &boundedBuffer{limit: listingLimit}
	if err := pods.exec(ctx, pod, nil, listing, "sh", "-c", podListingScript, "sh", sandbox.TreeRoot); err != nil {
		return podDisk{}, fmt.Errorf("list its clones and working copies: %w", err)
	}
	disk, err := readPodDisk(bytes.NewReader(listing.held.Bytes()))
	if err != nil {
		return podDisk{}, fmt.Errorf("read the listing of its disk: %w", err)
	}
	return disk, nil
}

// readPodDisk reads the tar podListingScript wrote.
func readPodDisk(listing io.Reader) (podDisk, error) {
	disk := podDisk{clones: map[ghrepo.Repository]*podClone{}, copies: map[string]bool{}}
	packed := map[ghrepo.Repository][]byte{}
	archive := tar.NewReader(listing)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return podDisk{}, err
		}
		parts := listingMember.FindStringSubmatch(header.Name)
		if parts == nil || header.Typeflag != tar.TypeReg {
			return podDisk{}, fmt.Errorf("the listing holds %q, which is no file it lists", header.Name)
		}
		if header.Size > listingFileLimit {
			return podDisk{}, fmt.Errorf("%s is %d bytes, more than the %d this run reads", header.Name, header.Size, listingFileLimit)
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			return podDisk{}, err
		}
		if parts[6] != "" {
			if _, err := ghrepo.Parse("working copy repository", parts[6]+"/"+parts[7]); err == nil {
				disk.copies[filepath.Join(workspace.WorkspaceRoot(sandbox.TreeRoot), parts[6], parts[7], parts[8])] = true
			}
			continue
		}
		repo, err := ghrepo.Parse("clone repository", parts[1]+"/"+parts[2])
		if err != nil {
			return podDisk{}, err
		}
		clone := disk.clones[repo]
		if clone == nil {
			clone = &podClone{repo: repo, refs: map[string]string{}, worktrees: map[string]*worktreeRecord{}}
			disk.clones[repo] = clone
		}
		value := strings.TrimSpace(string(content))
		switch {
		case parts[3] == "packed-refs":
			packed[repo] = content
		case parts[4] != "":
			record := clone.worktrees[parts[4]]
			if record == nil {
				record = &worktreeRecord{}
				clone.worktrees[parts[4]] = record
			}
			if parts[5] == "HEAD" {
				record.head = value
			} else {
				record.gitdir = value
			}
		case objectID.MatchString(value):
			clone.refs[parts[3]] = value
		}
	}
	for repo, content := range packed {
		scanner := bufio.NewScanner(bytes.NewReader(content))
		scanner.Buffer(nil, listingFileLimit)
		for scanner.Scan() {
			oid, ref, ok := strings.Cut(scanner.Text(), " ")
			if _, loose := disk.clones[repo].refs[ref]; ok && objectID.MatchString(oid) && strings.HasPrefix(ref, "refs/") && !loose {
				disk.clones[repo].refs[ref] = oid
			}
		}
	}
	return disk, nil
}

// repositories is each repository the disk holds a clone of, in order.
func (d podDisk) repositories() []ghrepo.Repository {
	repos := make([]ghrepo.Repository, 0, len(d.clones))
	for repo := range d.clones {
		repos = append(repos, repo)
	}
	slices.SortFunc(repos, func(a, b ghrepo.Repository) int { return strings.Compare(a.String(), b.String()) })
	return repos
}

// workingCopies is each git worktree of the clone that is a working copy of issue, the issue's
// own or a task's, at the place Location and TaskDir name, with the commit its HEAD names; and a
// failed copySave for each worktree that is none, and for each working copy of the clone's
// repository that no worktree names, since the run cannot say what either holds.
func (c *podClone) workingCopies(disk podDisk, issue string) (copies, refused []copySave) {
	own, err := workspace.Location(sandbox.TreeRoot, c.repo, issue)
	if err != nil {
		return nil, []copySave{{repo: c.repo, name: strings.ToLower(issue), err: err}}
	}
	named := map[string]bool{}
	admin := filepath.Join(workspace.CloneRoot(sandbox.TreeRoot), c.repo.Owner(), c.repo.Name(), ".git", "worktrees")
	for _, id := range slices.Sorted(maps.Keys(c.worktrees)) {
		record := c.worktrees[id]
		gitdir := record.gitdir
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(admin, id, gitdir)
		}
		dir := filepath.Dir(filepath.Clean(gitdir))
		named[dir] = true
		head, err := c.head(record.head)
		part, ours := copyPart(own.Dir, issue, dir)
		if !ours || filepath.Base(gitdir) != ".git" {
			refused = append(refused, copySave{repo: c.repo, name: "worktree " + id, head: head,
				err: fmt.Errorf("its record names %s, which is no working copy of %s, so the run did not read it", terminalText(record.gitdir), issue)})
			continue
		}
		copied := copySave{repo: c.repo, name: filepath.Base(dir), part: part, head: head, index: record.index, err: err, dir: dir}
		if err == nil && head == "" {
			copied.err = errors.New("its HEAD names no commit yet, so the run read none of its files")
		}
		copies = append(copies, copied)
	}
	for _, dir := range slices.Sorted(maps.Keys(disk.copies)) {
		if filepath.Dir(dir) == filepath.Dir(own.Dir) && !named[dir] {
			refused = append(refused, copySave{repo: c.repo, name: filepath.Base(dir),
				err: errors.New("no git worktree of the clone names this working copy, so the run cannot say which commit it stands on")})
		}
	}
	slices.SortFunc(copies, func(a, b copySave) int { return strings.Compare(a.name, b.name) })
	return copies, refused
}

// copyPart is the task part of the working copy at dir, "" for the issue's own at issueDir, and
// whether dir is either: the issue's own, or the one TaskDir names for a task of issue.
func copyPart(issueDir, issue, dir string) (string, bool) {
	if dir == issueDir {
		return "", true
	}
	part, ok := strings.CutPrefix(filepath.Base(dir), strings.ToLower(issue)+".")
	if !ok {
		return "", false
	}
	want, err := workspace.TaskDir(issueDir, legionclaim.TaskBranch(issue, part))
	return part, err == nil && want == dir
}

// head is the commit a worktree's HEAD names: its id, the commit of the ref it names, or "" for a
// HEAD that names none yet (jj writes refs/jj/root, or the root's id, while the working copy has
// no parent but the root).
func (c *podClone) head(value string) (string, error) {
	if ref, symbolic := strings.CutPrefix(value, "ref: "); symbolic {
		return c.refs[ref], nil
	}
	if !objectID.MatchString(value) {
		return "", fmt.Errorf("its HEAD holds %q, which names no commit", terminalText(value))
	}
	if strings.Trim(value, "0") == "" {
		return "", nil
	}
	return value, nil
}
