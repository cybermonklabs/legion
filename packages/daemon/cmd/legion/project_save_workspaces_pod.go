package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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
	"strconv"
	"strings"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// This file is how `legion project save-workspaces` reads an issue pod's disk. A shell in a pod's
// roles container runs as the launcher's user, outside every role's namespaces, with every role's
// credentials in reach, and the clone's git and jj configuration is every role's to write: a git or
// jj run there obeys whatever program a role named in it. So nothing the pod runs reads that
// configuration: sh and tar copy the clone's objects out (podObjectsScript), and python3 in
// isolated mode lists the disk (podListingScript) and compares the working copies
// (podChangesScript), reading files alone and opening each directory below the disk's root
// without following a link. Every git command that reads the pod's raw objects runs in a container
// with no network and no credential (saveBundleScript), and the clone in the work directory reads
// only the objects `git index-pack --strict` checked as they entered it, as "Carrying unpushed
// work out of an issue's pod" in docs/kubernetes.md says.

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

// podPythonLoader is the program python3 runs in a pod: it reads a script from stdin, as many
// bytes as its first argument says, and runs it with the arguments after. kubectl exec sends each
// argument in its request's URL, which a proxy in front of the API server may cut short, so no
// script goes there however long it grows.
const podPythonLoader = "import sys; exec(sys.stdin.buffer.read(int(sys.argv.pop(1))))"

// podPython runs script with args in pod's python3, in isolated mode, its stdin the rest of stdin
// after the script.
func podPython(ctx context.Context, pods projectPods, pod string, stdin io.Reader, stdout io.Writer, script string, args ...string) error {
	input := io.Reader(strings.NewReader(script))
	if stdin != nil {
		input = io.MultiReader(input, stdin)
	}
	return pods.exec(ctx, pod, input, stdout, slices.Concat([]string{"python3", "-I", "-c", podPythonLoader, strconv.Itoa(len(script))}, args)...)
}

// podScriptPrelude opens directories of the pod's disk for podListingScript and podChangesScript:
// the root from / one name at a time, and each directory below relative to the one above with
// O_NOFOLLOW, so the kernel resolves no path that passes through a link a role made. opendir
// answers None where nothing, or something that is no directory, is there; a link, and any other
// error, fail the script with the path and the error on stderr.
const podScriptPrelude = `import errno, os, stat, sys

FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK

def shown(path):
    text = os.fsdecode(path)
    return text if text.isprintable() else ascii(text)

def why(err):
    return err.strerror or str(err)

def fail(message):
    sys.stderr.write(message + "\n")
    sys.exit(1)

def plain(path):
    names = path.split(b"/")
    if names[0] != b"" or any(name in (b"", b".", b"..") for name in names[1:]):
        return None
    return names[1:]

def opendir(fd, name, path):
    try:
        return os.open(name, FLAGS | os.O_DIRECTORY, dir_fd=fd)
    except OSError as err:
        error = err
    try:
        mode = os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode
    except FileNotFoundError:
        return None
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))
    if stat.S_ISLNK(mode):
        fail("%s is a symbolic link, which this run does not follow" % shown(path))
    if not stat.S_ISDIR(mode):
        return None
    fail("%s: %s" % (shown(path), why(error)))

def openroot(root):
    names = plain(root)
    if not names:
        fail("%s is no absolute path of plain names" % shown(root))
    fd = os.open(b"/", FLAGS | os.O_DIRECTORY)
    for i, name in enumerate(names):
        child = opendir(fd, name, b"/" + b"/".join(names[:i + 1]))
        if child is None:
            fail("%s is no directory" % shown(root))
        os.close(fd)
        fd = child
    return fd
`

// podListingScript writes to stdout a tar of the small files that say what the pod's disk holds,
// its root the first argument: each clone's packed refs and refs, the HEAD, gitdir and index of
// each of its git worktrees, and the .git of each working copy. A link where the layout has a
// directory fails it, and a file it would list that is no regular file is left out, as find -type
// f leaves it out. Any other error, a file larger than its second argument, and a file that
// changed size while it was read fail it too, so a listing that ends with exit 0 is a whole one.
const podListingScript = podScriptPrelude + `import tarfile

LIMIT = int(sys.argv[2])

def names(fd, path):
    try:
        return sorted(os.listdir(fd))
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))

def member(out, fd, name, path):
    try:
        if not stat.S_ISREG(os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode):
            return
        file = os.open(name, FLAGS, dir_fd=fd)
    except FileNotFoundError:
        return
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))
    try:
        info = os.fstat(file)
        if not stat.S_ISREG(info.st_mode):
            return
        if info.st_size > LIMIT:
            fail("%s is %d bytes, more than the %d this run reads of a file" % (shown(path), info.st_size, LIMIT))
        entry = tarfile.TarInfo(path)
        entry.size = info.st_size
        try:
            out.addfile(entry, os.fdopen(file, "rb", buffering=0, closefd=False))
            grew = os.read(file, 1)
        except OSError as err:
            fail("%s: %s" % (shown(path), err.strerror or "it changed size while it was read"))
        if grew:
            fail("%s changed size while it was read" % shown(path))
    finally:
        os.close(file)

def refs(out, fd, path):
    for name in names(fd, path):
        child = path + "/" + name
        try:
            mode = os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode
        except FileNotFoundError:
            continue
        except OSError as err:
            fail("%s: %s" % (shown(child), why(err)))
        if not stat.S_ISDIR(mode):
            member(out, fd, name, child)
            continue
        sub = opendir(fd, name, child)
        if sub is not None:
            refs(out, sub, child)
            os.close(sub)

def below(fd, path, depth, found):
    if depth == 0:
        found(fd, path)
        return
    for name in names(fd, path):
        child = opendir(fd, name, path + "/" + name)
        if child is not None:
            below(child, path + "/" + name, depth - 1, found)
            os.close(child)

def worktree(out, fd, path):
    for name in ("HEAD", "gitdir", "index"):
        member(out, fd, name, path + "/" + name)

def clone(out, fd, path):
    git = opendir(fd, ".git", path + "/.git")
    if git is None:
        return
    path += "/.git"
    member(out, git, "packed-refs", path + "/packed-refs")
    sub = opendir(git, "refs", path + "/refs")
    if sub is not None:
        refs(out, sub, path + "/refs")
        os.close(sub)
    sub = opendir(git, "worktrees", path + "/worktrees")
    if sub is not None:
        below(sub, path + "/worktrees", 1, lambda record, at: worktree(out, record, at))
        os.close(sub)
    os.close(git)

def main():
    root = openroot(os.fsencode(sys.argv[1]))
    out = tarfile.open(fileobj=sys.stdout.buffer, mode="w|", format=tarfile.PAX_FORMAT)
    repos = opendir(root, "repos", "repos")
    hosted = None if repos is None else opendir(repos, "github.com", "repos/github.com")
    if hosted is not None:
        below(hosted, "repos/github.com", 2, lambda fd, path: clone(out, fd, path))
    workspaces = opendir(root, "workspaces", "workspaces")
    if workspaces is not None:
        below(workspaces, "workspaces", 3, lambda fd, path: member(out, fd, ".git", path + "/.git"))
    out.close()
    sys.stdout.buffer.flush()

main()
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

// podChangesScript compares the working copy its second argument names, below the disk's root its
// first, with what stdin says each path should hold, hashing files as git blobs of the algorithm
// its third argument names. Each record of stdin is `<D or -> <mode> <id>[ <mode> <id>]\t<path>\0`:
// the entries of the trees that hold the path, the one its letter is computed against first, and
// D where the path's absence is a deletion. For each path the working copy matches no entry of it
// writes `<status>\0<path>\0<reason>\0`: M, D or T as git status writes them, or ? with why the
// file could not be compared. A regular file matches a blob of its bytes, of its bytes with each
// CRLF as LF (git's normalization of a text file), or of the Git LFS pointer of its bytes; each is
// hashed as it is read, so no file is held in memory. It reads files alone: no directory is opened
// through a link, and no file is opened that is not a regular file. It exits 3 when the working
// copy's directory is gone.
const podChangesScript = podScriptPrelude + `import hashlib

CHUNK = 1 << 20
LFS = b"version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n"

class Changed(Exception):
    pass

def chunks(file):
    os.lseek(file, 0, os.SEEK_SET)
    while True:
        chunk = os.read(file, CHUNK)
        if not chunk:
            return
        yield chunk

def blob(algorithm, size, parts):
    digest = hashlib.new(algorithm)
    digest.update(b"blob %d\0" % size)
    for part in parts:
        digest.update(part)
    return digest.hexdigest().encode()

def lf(parts):
    held = b""
    for part in parts:
        part = held + part
        held = part[-1:] if part.endswith(b"\r") else b""
        yield part[:len(part) - len(held)].replace(b"\r\n", b"\n")
    yield held

def ids(file, size, algorithm):
    raw = hashlib.new(algorithm)
    raw.update(b"blob %d\0" % size)
    read, crlf, last = 0, 0, b""
    for chunk in chunks(file):
        raw.update(chunk)
        read += len(chunk)
        crlf += chunk.count(b"\r\n") + (last == b"\r" and chunk[:1] == b"\n")
        last = chunk[-1:]
    if read != size:
        raise Changed()
    yield raw.hexdigest().encode()
    content = hashlib.sha256()
    def hashed(parts):
        for part in parts:
            content.update(part)
            yield part
    if crlf:
        yield blob(algorithm, size - crlf, lf(hashed(chunks(file))))
    else:
        for _ in hashed(chunks(file)):
            pass
    pointer = LFS % (content.hexdigest().encode(), size)
    yield blob(algorithm, len(pointer), [pointer])

def judge(fd, name, entries, deletion, algorithm):
    try:
        info = os.stat(name, dir_fd=fd, follow_symlinks=False)
    except (FileNotFoundError, NotADirectoryError):
        info = None
    except OSError as err:
        return b"?", "it could not be read: " + why(err)
    if info is None or stat.S_ISDIR(info.st_mode):
        return b"D" if deletion else None, ""
    mode = entries[0][0]
    if stat.S_ISLNK(info.st_mode):
        try:
            target = os.readlink(name, dir_fd=fd)
        except OSError as err:
            return b"?", "its link could not be read: " + why(err)
        if (b"120000", blob(algorithm, len(target), [target])) in entries:
            return None, ""
        return b"M" if mode == b"120000" else b"T", ""
    if not stat.S_ISREG(info.st_mode):
        return b"T", ""
    kind = b"100755" if info.st_mode & 0o100 else b"100644"
    wanted = [oid for each, oid in entries if each == kind]
    if wanted:
        try:
            file = os.open(name, FLAGS, dir_fd=fd)
        except OSError as err:
            return b"?", "it could not be read: " + why(err)
        try:
            opened = os.fstat(file)
            if not stat.S_ISREG(opened.st_mode):
                return b"T", ""
            if any(oid in wanted for oid in ids(file, opened.st_size, algorithm)):
                return None, ""
        except Changed:
            return b"?", "it changed while it was read"
        except OSError as err:
            return b"?", "it could not be read: " + why(err)
        finally:
            os.close(file)
    return b"M" if mode in (b"100644", b"100755") else b"T", ""

def directory(root, parent):
    fd = os.dup(root)
    for name in parent.split(b"/") if parent else []:
        try:
            child = os.open(name, FLAGS | os.O_DIRECTORY, dir_fd=fd)
        except (FileNotFoundError, NotADirectoryError):
            child = None
        except OSError as err:
            if err.errno != errno.ELOOP:
                os.close(fd)
                return None, "its directory %s could not be read: %s" % (shown(parent), why(err))
            child = None
        os.close(fd)
        if child is None:
            return None, ""
        fd = child
    return fd, ""

def main():
    root, workspace, algorithm = os.fsencode(sys.argv[1]), os.fsencode(sys.argv[2]), sys.argv[3]
    base, names = plain(root), plain(workspace)
    if not base or not names or len(names) <= len(base) or names[:len(base)] != base:
        fail("%s is no directory below %s" % (shown(workspace), shown(root)))
    fd = openroot(root)
    names = names[len(base):]
    for i, name in enumerate(names):
        child = opendir(fd, name, b"/".join(names[:i + 1]))
        if child is None:
            sys.exit(3)
        os.close(fd)
        fd = child
    out = sys.stdout.buffer
    parent, parentfd, unread = None, None, ""
    for record in sys.stdin.buffer.read().split(b"\0"):
        if not record:
            continue
        meta, path = record.split(b"\t", 1)
        fields = meta.split(b" ")
        entries = list(zip(fields[1::2], fields[2::2]))
        deletion = fields[0] == b"D"
        if not plain(b"/" + path):
            status, reason = b"?", "its path names no file below the working copy"
        else:
            head, _, name = path.rpartition(b"/")
            if head != parent:
                if parentfd is not None:
                    os.close(parentfd)
                parent = head
                parentfd, unread = directory(fd, head)
            if parentfd is not None:
                status, reason = judge(parentfd, name, entries, deletion, algorithm)
            elif unread:
                status, reason = b"?", unread
            else:
                status, reason = b"D" if deletion else None, ""
        if status:
            out.write(b"%s\0%s\0%s\0" % (status, path, reason.encode("utf-8", "replace")))

main()
`

// gitlinkMode is the mode of a tree entry that is a submodule's commit.
const gitlinkMode = "160000"

// lsTreeEntry is the mode and object of one entry of a tree, as `git ls-tree` writes them.
type lsTreeEntry struct {
	mode, oid string
}

// treeKinds is each mode and type of entry `git ls-tree -r` writes: the blobs of a file, an
// executable file and a link, and a submodule's commit.
var treeKinds = map[string]bool{"100644 blob": true, "100755 blob": true, "120000 blob": true, gitlinkMode + " commit": true}

// readTree reads a tree as `git ls-tree -r -z --full-tree` writes it: each entry by its path, and
// the paths in the tree's order.
func readTree(tree []byte) (map[string]lsTreeEntry, []string, error) {
	entries := map[string]lsTreeEntry{}
	var paths []string
	for _, record := range bytes.Split(tree, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		meta, path, ok := bytes.Cut(record, []byte{'\t'})
		fields := strings.Fields(string(meta))
		if !ok || len(path) == 0 || len(fields) != 3 || !treeKinds[fields[0]+" "+fields[1]] || !objectID.MatchString(fields[2]) {
			return nil, nil, fmt.Errorf("the tree holds a record this run cannot read: %q", record)
		}
		entries[string(path)] = lsTreeEntry{mode: fields[0], oid: fields[2]}
		paths = append(paths, string(path))
	}
	return entries, paths, nil
}

// inTree reports whether tree holds e's path with e's mode and object.
func (e indexEntry) inTree(tree map[string]lsTreeEntry) bool {
	entry, ok := tree[e.path]
	return ok && entry.oid == e.oid && entry.mode == strconv.FormatUint(uint64(e.mode), 8)
}

// readPodChanges runs podChangesScript in pod over the working copy at dir, and answers each file
// that differs from what the copy's commits and index hold, in path order, or gone where the
// directory is. trees[0] is the tree of commit, the copy's HEAD, and trees[1], where given, the
// tree of the copy's own bookmark that origin holds as HEAD's child, each as `git ls-tree -r -z
// --full-tree` wrote it; index is the entries of the copy's git index.
//
// A path of a tree is listed only where the working copy matches no tree: a file equal to an
// entry of any tree is clean, and a missing one is D only where every tree holds it and its index
// entry is not skip-worktree. Its letter is computed against trees[0]'s entry, or trees[1]'s where
// trees[0] has none, and a submodule's gitlink is ?, since the run reads none of its files. Of the
// index, a path no tree holds is A, an unmerged path is U, and an entry that matches no tree's,
// and is not intent-to-add, is M.
func readPodChanges(ctx context.Context, pods projectPods, pod, dir, commit string, trees [][]byte, index []indexEntry) (changes []fileChange, gone bool, err error) {
	for _, entry := range index {
		if entry.unread != "" {
			return nil, false, errors.New(entry.unread)
		}
	}
	if len(trees) == 0 {
		return nil, false, errors.New("the run has no tree to compare its files with")
	}
	algorithm := "sha1"
	if len(commit) == 64 {
		algorithm = "sha256"
	}
	held := make([]map[string]lsTreeEntry, len(trees))
	seen := map[string]bool{}
	var paths []string
	for i, tree := range trees {
		var order []string
		if held[i], order, err = readTree(tree); err != nil {
			return nil, false, fmt.Errorf("compare its files with %s: %w", commit, err)
		}
		for _, path := range order {
			if !seen[path] {
				seen[path] = true
				paths = append(paths, path)
			}
		}
	}
	staged, unmerged := map[string]indexEntry{}, map[string]bool{}
	for _, entry := range index {
		if entry.stage > 0 {
			unmerged[entry.path] = true
		} else {
			staged[entry.path] = entry
		}
	}

	listed, compared := map[string]fileChange{}, map[string]bool{}
	var plan bytes.Buffer
	for _, path := range paths {
		if unmerged[path] {
			continue
		}
		absence := "D"
		if staged[path].skipWorktree {
			absence = "-"
		}
		var candidates []string
		for _, tree := range held {
			entry, ok := tree[path]
			if !ok {
				absence = "-"
				continue
			}
			if entry.mode == gitlinkMode {
				listed[path] = fileChange{status: '?', path: path, reason: "it is a submodule, whose files this run does not read"}
			}
			candidates = append(candidates, entry.mode, entry.oid)
		}
		if _, ok := listed[path]; !ok {
			compared[path] = true
			fmt.Fprintf(&plan, "%s %s\t%s\x00", absence, strings.Join(candidates, " "), path)
		}
	}
	var out bytes.Buffer
	err = podPython(ctx, pods, pod, &plan, &out, podChangesScript, sandbox.TreeRoot, dir, algorithm)
	var exited interface{ ExitCode() int }
	if errors.As(err, &exited) && exited.ExitCode() == 3 {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("compare its files with %s: %w", commit, err)
	}
	fields := bytes.Split(out.Bytes(), []byte{0})
	if len(fields)%3 != 1 {
		return nil, false, fmt.Errorf("the comparison with %s answered records this run cannot read: %q", commit, out.Bytes())
	}
	for i := 0; i+3 < len(fields); i += 3 {
		status, path, reason := fields[i], string(fields[i+1]), string(fields[i+2])
		if len(status) != 1 || !bytes.Contains([]byte("MDT?"), status) || !compared[path] || (status[0] == '?') != (reason != "") {
			return nil, false, fmt.Errorf("the comparison with %s answered a record that names no file it compared: %q", commit, fields[i:i+3])
		}
		delete(compared, path)
		listed[path] = fileChange{status: status[0], path: path, reason: reason}
	}
	for _, entry := range index {
		_, known := listed[entry.path]
		switch {
		case entry.stage > 0:
			listed[entry.path] = fileChange{status: 'U', path: entry.path}
		case known:
		case !seen[entry.path]:
			listed[entry.path] = fileChange{status: 'A', path: entry.path}
		case !entry.intentToAdd && !slices.ContainsFunc(held, entry.inTree):
			listed[entry.path] = fileChange{status: 'M', path: entry.path}
		}
	}
	return slices.SortedFunc(maps.Values(listed), func(a, b fileChange) int { return strings.Compare(a.path, b.path) }), false, nil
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
// and skip-worktree flags. An index the run could not read is the one entry whose unread says
// why, so its copy's comparison is refused rather than read without what the index holds.
type indexEntry struct {
	path, oid                 string
	mode                      uint32
	stage                     int
	intentToAdd, skipWorktree bool
	unread                    string
}

// The extended flags of an index entry (versions 3 and 4): the two git defines.
const (
	indexIntentToAdd  = 0x2000
	indexSkipWorktree = 0x4000
)

// errIndexCut is an index that ends inside an entry or an extension.
var errIndexCut = errors.New("it ends inside an entry or an extension")

// readIndex reads a git index of version 2, 3 or 4 whose object ids are size bytes long
// (gitformat-index), or says why the run cannot: a malformed index, or one holding an extension
// git requires its reader to understand, as a split or a sparse index does, whose entries are not
// all in it.
func readIndex(data []byte, size int) ([]indexEntry, error) {
	if len(data) < 12+size || string(data[:4]) != "DIRC" {
		return nil, errors.New("it is no git index")
	}
	version := binary.BigEndian.Uint32(data[4:8])
	if version < 2 || version > 4 {
		return nil, fmt.Errorf("it is of version %d, and the run reads versions 2 to 4", version)
	}
	body, sum := data[:len(data)-size], data[len(data)-size:]
	// Under index.skipHash git writes zeros where the checksum would be.
	if slices.ContainsFunc(sum, func(b byte) bool { return b != 0 }) && !bytes.Equal(sum, indexChecksum(body, size)) {
		return nil, errors.New("its checksum does not match its content")
	}
	// An entry is its stat data (40 bytes), its object id and its flags, then its path.
	fixed := 40 + size + 2
	count := binary.BigEndian.Uint32(data[8:12])
	entries := make([]indexEntry, 0, min(int(count), len(body)/fixed))
	at, previous := 12, ""
	for range count {
		entry := body[at:]
		if len(entry) < fixed {
			return nil, errIndexCut
		}
		flags := binary.BigEndian.Uint16(entry[fixed-2:])
		e := indexEntry{mode: binary.BigEndian.Uint32(entry[24:28]), oid: hex.EncodeToString(entry[40 : 40+size]), stage: int(flags>>12) & 3}
		name := fixed
		if flags&0x4000 != 0 {
			if version < 3 {
				return nil, errors.New("an entry of a version 2 index sets the extended flag")
			}
			if len(entry) < name+2 {
				return nil, errIndexCut
			}
			extended := binary.BigEndian.Uint16(entry[name:])
			if extended&^(indexIntentToAdd|indexSkipWorktree) != 0 {
				return nil, fmt.Errorf("an entry sets the flags %#04x, which the run does not know", extended)
			}
			e.intentToAdd, e.skipWorktree = extended&indexIntentToAdd != 0, extended&indexSkipWorktree != 0
			name += 2
		}
		var next int
		if version == 4 {
			// A path of version 4 is how many bytes to drop from the end of the path before, then
			// what follows them.
			strip, n := indexVarint(entry[name:])
			if n == 0 || strip > uint64(len(previous)) {
				return nil, errors.New("an entry's path drops more than the path before it holds")
			}
			end := bytes.IndexByte(entry[name+n:], 0)
			if end < 0 {
				return nil, errIndexCut
			}
			e.path = previous[:len(previous)-int(strip)] + string(entry[name+n:name+n+end])
			next = at + name + n + end + 1
		} else {
			end := bytes.IndexByte(entry[name:], 0)
			if end < 0 {
				return nil, errIndexCut
			}
			e.path = string(entry[name : name+end])
			// Versions 2 and 3 pad an entry with NULs to a multiple of 8 bytes.
			if next = at + (name+end+8)&^7; next > len(body) {
				return nil, errIndexCut
			}
		}
		if length := int(flags & 0xfff); length < 0xfff && length != len(e.path) {
			return nil, fmt.Errorf("the entry of %q is not as long as its flags say", e.path)
		}
		if !indexPath(e.path) {
			return nil, fmt.Errorf("an entry names %q, which is no path of a file", e.path)
		}
		switch e.mode {
		case 0o100644, 0o100755, 0o120000, 0o160000:
		default:
			return nil, fmt.Errorf("the entry of %q has the mode %o, which no file has", e.path, e.mode)
		}
		entries = append(entries, e)
		at, previous = next, e.path
	}
	for at < len(body) {
		if len(body)-at < 8 {
			return nil, errIndexCut
		}
		signature := body[at : at+4]
		if signature[0] < 'A' || signature[0] > 'Z' {
			return nil, fmt.Errorf("it holds the extension %q, which git requires its reader to understand, as a split or a sparse index does, so not all its entries are in it", signature)
		}
		length := binary.BigEndian.Uint32(body[at+4:])
		if uint64(length) > uint64(len(body)-at-8) {
			return nil, errIndexCut
		}
		at += 8 + int(length)
	}
	return entries, nil
}

// indexChecksum is the checksum of an index whose object ids are size bytes long.
func indexChecksum(body []byte, size int) []byte {
	if size == sha256.Size {
		sum := sha256.Sum256(body)
		return sum[:]
	}
	sum := sha1.Sum(body)
	return sum[:]
}

// indexVarint reads the number a version 4 index writes before a path's suffix, and answers it
// and how many bytes it takes, 0 for none.
func indexVarint(b []byte) (value uint64, n int) {
	if len(b) == 0 {
		return 0, 0
	}
	value = uint64(b[0] & 0x7f)
	for n = 1; b[n-1]&0x80 != 0; n++ {
		if n == len(b) || value > 1<<48 {
			return 0, 0
		}
		value = (value+1)<<7 | uint64(b[n]&0x7f)
	}
	return value, n
}

// indexPath reports whether path is one an index entry can name: relative, of names that are
// neither empty, "." nor "..".
func indexPath(path string) bool {
	for name := range strings.SplitSeq(path, "/") {
		if name == "" || name == "." || name == ".." {
			return false
		}
	}
	return true
}

// objectSize is how many bytes an object id of the clone takes: SHA-256's where a ref or a
// worktree's HEAD names an id of 64 hex digits, and SHA-1's otherwise.
func (c *podClone) objectSize() int {
	for _, oid := range c.refs {
		if len(oid) == 2*sha256.Size {
			return sha256.Size
		}
	}
	for _, record := range c.worktrees {
		if len(record.head) == 2*sha256.Size && objectID.MatchString(record.head) {
			return sha256.Size
		}
	}
	return sha1.Size
}

// listingMember is the shape of each file the listing can hold, below the pod's tree root.
var listingMember = regexp.MustCompile(`^(?:repos/github\.com/([^/]+)/([^/]+)/\.git/(packed-refs|refs/.+|worktrees/([^/]+)/(HEAD|gitdir|index))|workspaces/([^/]+)/([^/]+)/([^/]+)/\.git)$`)

// objectID is the shape of a commit id, of either of git's object formats.
var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// listingFileLimit bounds one file of the listing: the pod refuses a larger one before it writes
// any of it (podListingScript), and readPodDisk refuses one the listing holds anyway.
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
	if err := podPython(ctx, pods, pod, nil, listing, podListingScript, sandbox.TreeRoot, strconv.Itoa(listingFileLimit)); err != nil {
		return podDisk{}, fmt.Errorf("list its clones and working copies: %w", err)
	}
	disk, err := readPodDisk(bytes.NewReader(listing.held.Bytes()))
	if err != nil {
		return podDisk{}, fmt.Errorf("read the listing of its disk: %w", err)
	}
	return disk, nil
}

// readPodDisk reads the tar podListingScript wrote. A worktree's index is read once the clone's
// refs say how long its object ids are.
func readPodDisk(listing io.Reader) (podDisk, error) {
	disk := podDisk{clones: map[ghrepo.Repository]*podClone{}, copies: map[string]bool{}}
	packed := map[ghrepo.Repository][]byte{}
	type indexFile struct {
		clone  *podClone
		record *worktreeRecord
		data   []byte
	}
	var indexes []indexFile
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
		switch {
		case parts[3] == "packed-refs":
			packed[repo] = content
		case parts[4] != "":
			record := clone.worktrees[parts[4]]
			if record == nil {
				record = &worktreeRecord{}
				clone.worktrees[parts[4]] = record
			}
			switch parts[5] {
			case "HEAD":
				record.head = strings.TrimSpace(string(content))
			case "gitdir":
				record.gitdir = strings.TrimSpace(string(content))
			default:
				indexes = append(indexes, indexFile{clone: clone, record: record, data: content})
			}
		default:
			if value := strings.TrimSpace(string(content)); objectID.MatchString(value) {
				clone.refs[parts[3]] = value
			}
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
	for _, index := range indexes {
		entries, err := readIndex(index.data, index.clone.objectSize())
		if err != nil {
			entries = []indexEntry{{unread: fmt.Sprintf("the run cannot read its git index: %v", err)}}
		}
		index.record.index = entries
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
