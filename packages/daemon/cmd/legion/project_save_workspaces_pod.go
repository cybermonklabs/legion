package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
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

	"google.golang.org/protobuf/encoding/protowire"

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

// projectPods is how a run reaches the project's pods: the list of them, a command run in a pod's
// roles container, with stdin when it is not nil, and the project's kept volumes.
type projectPods interface {
	list(ctx context.Context) ([]projectPod, error)
	exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error
	keptVolumes(ctx context.Context) ([]keptVolume, error)
}

// projectPod is one pod carrying the project's label and its recorded checker digest, if any.
type projectPod struct {
	name, issue, phase string
	claims             []string
	checker            string
	checkerErr         string
}

// keptVolume is the claim of an issue's kept volume (a microVM pod's under keep_volume), by its
// name and its issue label, which outlives the issue's pods: work on it that no running pod mounts
// is on no disk the run reads.
type keptVolume struct {
	name, issue string
}

// The labels the daemon puts on each pod of a project (internal/runtime/sandbox's labelProject and
// labelIssue) and on a kept volume's claim (its labelVolume, volumeKept), the container whose disk
// is mounted at sandbox.TreeRoot, and the two annotations that record the shared leak check a pod
// runs: the digest its template was built under (leakCheckerAnnotation), and, for a kept pod built
// under no setting and served a check later, the digest the daemon pushed into that very pod,
// recorded on its owning Sandbox by the pod's uid (leakCheckPushedAnnotation).
const (
	podProjectLabel              = "legion.dev/project"
	podIssueLabel                = "legion.dev/issue"
	keptVolumeLabel              = "legion.dev/volume=kept"
	podContainer                 = "roles"
	podLeakCheckerAnnotation     = "legion.dev/leak-checker-manifest-sha256"
	podLeakCheckPushedAnnotation = "legion.dev/leak-check-pushed-manifest-sha256"
)

// podLeakChecker reads the recorded manifest digest for this pod, if one is available.
func podLeakChecker(annotations map[string]string, uid string, sandbox map[string]string) string {
	if digest, ok := annotations[podLeakCheckerAnnotation]; ok {
		return digest
	}
	raw, ok := sandbox[podLeakCheckPushedAnnotation]
	if !ok {
		return ""
	}
	var pushed struct {
		Pod            string `json:"pod"`
		ManifestSHA256 string `json:"manifestSHA256"`
	}
	if err := json.Unmarshal([]byte(raw), &pushed); err != nil || pushed.Pod == "" || pushed.Pod != uid {
		return ""
	}
	return pushed.ManifestSHA256
}

// podCheckerConflict reports a push record that belongs to a different pod.
func podCheckerConflict(uid string, annotations map[string]string) string {
	raw := annotations[podLeakCheckPushedAnnotation]
	if raw == "" {
		return ""
	}
	var pushed struct {
		Pod string `json:"pod"`
	}
	if json.Unmarshal([]byte(raw), &pushed) == nil && pushed.Pod != "" && pushed.Pod != uid {
		return "its Sandbox's pushed checker record names another pod, so this pod's checker cannot be determined"
	}
	return ""
}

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

// get is `kubectl get <kind>` of the objects the selector names, decoded into into.
func (k kubectlPods) get(ctx context.Context, kind, selector string, into any) error {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "kubectl", k.args("get", kind, "--selector", selector, "--output", "json")...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("kubectl get %s: %w: %s", kind, err, strings.TrimSpace(stderr.String()))
	}
	if err := json.Unmarshal(stdout.Bytes(), into); err != nil {
		return fmt.Errorf("read kubectl's list of %s: %w", kind, err)
	}
	return nil
}

// podListItem is one pod in kubectl's JSON: enough of it to list the project's pods and read the
// shared leak check each runs.
type podListItem struct {
	Metadata struct {
		Name            string            `json:"name"`
		UID             string            `json:"uid"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
		OwnerReferences []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			UID        string `json:"uid"`
			Controller bool   `json:"controller"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		Volumes []struct {
			PersistentVolumeClaim *struct {
				ClaimName string `json:"claimName"`
			} `json:"persistentVolumeClaim"`
		} `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// sandboxOwner is the name of the Sandbox that owns the pod, or "" where no owner reference is a
// Sandbox: the object that records the digest the daemon pushed into a kept pod served a check
// later (podLeakCheckPushedAnnotation).
func (item podListItem) sandboxOwner() (string, string) {
	for _, ref := range item.Metadata.OwnerReferences {
		if ref.Kind == "Sandbox" && ref.Controller {
			return ref.Name, ref.UID
		}
	}
	return "", ""
}

func (k kubectlPods) list(ctx context.Context) ([]projectPod, error) {
	var listed struct {
		Items []podListItem `json:"items"`
	}
	if err := k.get(ctx, "pods", podProjectLabel+"="+k.project, &listed); err != nil {
		return nil, err
	}
	// A pod's template digest takes precedence over any Sandbox push record.
	var sandboxes map[string]sandboxCheckerRecord
	if slices.ContainsFunc(listed.Items, func(item podListItem) bool {
		_, recorded := item.Metadata.Annotations[podLeakCheckerAnnotation]
		return !recorded && item.Metadata.Labels[podIssueLabel] != ""
	}) {
		read, err := k.projectSandboxes(ctx)
		if err != nil {
			return nil, err
		}
		sandboxes = read
	}
	pods := make([]projectPod, 0, len(listed.Items))
	for _, item := range listed.Items {
		var annotations map[string]string
		if _, recorded := item.Metadata.Annotations[podLeakCheckerAnnotation]; !recorded && item.Metadata.Labels[podIssueLabel] != "" {
			name, uid := item.sandboxOwner()
			owner, found := sandboxes[name]
			if name == "" || uid == "" || item.Metadata.UID == "" || !found || owner.uid != uid {
				return nil, fmt.Errorf("pod %s: its owning Sandbox could not be identified, so its leak checker cannot be determined", item.Metadata.Name)
			}
			annotations = owner.annotations
		}
		pod := projectPod{name: item.Metadata.Name, issue: item.Metadata.Labels[podIssueLabel], phase: item.Status.Phase,
			checker:    podLeakChecker(item.Metadata.Annotations, item.Metadata.UID, annotations),
			checkerErr: podCheckerConflict(item.Metadata.UID, annotations)}
		for _, volume := range item.Spec.Volumes {
			if volume.PersistentVolumeClaim != nil {
				pod.claims = append(pod.claims, volume.PersistentVolumeClaim.ClaimName)
			}
		}
		pods = append(pods, pod)
	}
	return pods, nil
}

type sandboxCheckerRecord struct {
	uid         string
	annotations map[string]string
}

func (k kubectlPods) projectSandboxes(ctx context.Context) (map[string]sandboxCheckerRecord, error) {
	var listed struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				UID         string            `json:"uid"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := k.get(ctx, "sandboxes", podProjectLabel+"="+k.project, &listed); err != nil {
		return nil, err
	}
	sandboxes := make(map[string]sandboxCheckerRecord, len(listed.Items))
	for _, item := range listed.Items {
		sandboxes[item.Metadata.Name] = sandboxCheckerRecord{uid: item.Metadata.UID, annotations: item.Metadata.Annotations}
	}
	return sandboxes, nil
}

func (k kubectlPods) keptVolumes(ctx context.Context) ([]keptVolume, error) {
	var listed struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := k.get(ctx, "persistentvolumeclaims", podProjectLabel+"="+k.project+","+keptVolumeLabel, &listed); err != nil {
		return nil, err
	}
	volumes := make([]keptVolume, 0, len(listed.Items))
	for _, item := range listed.Items {
		volumes = append(volumes, keptVolume{name: item.Metadata.Name, issue: item.Metadata.Labels[podIssueLabel]})
	}
	return volumes, nil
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
// O_NOFOLLOW, so the kernel resolves no path that passes through a link a role made. Since
// gVisor opens the directory a link names under O_NOFOLLOW, where Linux refuses it, unlike then
// compares what each open found with an lstat of its name. opendir answers None where nothing,
// or something that is no directory, is there; a link, a name that holds another directory than
// the one opened, and any other error, fail the script with the path and the error on stderr.
const podScriptPrelude = `import errno, os, stat, sys

FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK
LINK = "is a symbolic link, which this run does not follow"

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

def unlike(fd, name, file, kind):
    # gVisor's open with O_DIRECTORY follows a link despite O_NOFOLLOW, so the open alone proves
    # nothing; the lstat comes after it, so a name swapped before the open or after it fails too.
    try:
        named, opened = os.stat(name, dir_fd=fd, follow_symlinks=False), os.fstat(file)
    except OSError as err:
        return "could not be read: " + why(err)
    if stat.S_ISLNK(named.st_mode):
        return LINK
    if not kind(named.st_mode) or (named.st_dev, named.st_ino) != (opened.st_dev, opened.st_ino):
        return "changed while this run opened it"
    return None

def opendir(fd, name, path):
    try:
        child = os.open(name, FLAGS | os.O_DIRECTORY, dir_fd=fd)
    except OSError as err:
        error = err
    else:
        reason = unlike(fd, name, child, stat.S_ISDIR)
        if reason is None:
            return child
        os.close(child)
        fail("%s %s" % (shown(path), reason))
    try:
        mode = os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode
    except FileNotFoundError:
        return None
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))
    if stat.S_ISLNK(mode):
        fail("%s %s" % (shown(path), LINK))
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
// its root the first argument. Of each clone: its HEAD; its loose refs and then its packed refs, as
// git reads them, since a git pack-refs writes packed-refs before it deletes a loose ref, so one
// read or the other finds each ref however the two fall; refs/stash's reflog; the HEAD, gitdir,
// index and own refs of each of its git worktrees; and of jj's repository the kinds of its
// operation stores, the heads of its operation log and, for each head, the operation and the view
// it names (the protobuf field 1 of an operation, its view id), from which the run reads jj's
// visible heads. Of each directory at workspaces/<owner>/<name>/<dir>: its .git where that is a
// file, its .jj/repo pointer, and a directory entry for a .git or a .jj of any other kind, which
// says only that it is there. A link where the layout has a directory fails it, and a file it
// would list that is no regular file is left out, as find -type f leaves it out. Any other
// error, a file larger than its second argument, a file that changed size while it was read, and
// a name that no longer holds the file or directory its open found fail it too, so a listing that
// ends with exit 0 is a whole one.
const podListingScript = podScriptPrelude + `import io, tarfile

LIMIT = int(sys.argv[2])

def names(fd, path):
    try:
        return sorted(os.listdir(fd))
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))

def member(out, fd, name, path, keep=False):
    try:
        if not stat.S_ISREG(os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode):
            return None
        file = os.open(name, FLAGS, dir_fd=fd)
    except FileNotFoundError:
        return None
    except OSError as err:
        fail("%s: %s" % (shown(path), why(err)))
    try:
        reason = unlike(fd, name, file, stat.S_ISREG)
        if reason:
            fail("%s %s" % (shown(path), reason))
        info = os.fstat(file)
        if info.st_size > LIMIT:
            fail("%s is %d bytes, more than the %d this run reads of a file" % (shown(path), info.st_size, LIMIT))
        entry = tarfile.TarInfo(path)
        entry.size = info.st_size
        try:
            if keep:
                parts, held = [], 0
                while held <= info.st_size:
                    part = os.read(file, info.st_size + 1 - held)
                    if not part:
                        break
                    parts.append(part)
                    held += len(part)
                if held != info.st_size:
                    fail("%s changed size while it was read" % shown(path))
                data = b"".join(parts)
                out.addfile(entry, io.BytesIO(data))
                return data
            out.addfile(entry, os.fdopen(file, "rb", buffering=0, closefd=False))
            grew = os.read(file, 1)
        except OSError as err:
            fail("%s: %s" % (shown(path), err.strerror or "it changed size while it was read"))
        if grew:
            fail("%s changed size while it was read" % shown(path))
    finally:
        os.close(file)
    return None

def marker(out, path):
    entry = tarfile.TarInfo(path)
    entry.type = tarfile.DIRTYPE
    out.addfile(entry)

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

def directory(fd, name, path, read):
    sub = opendir(fd, name, path)
    if sub is not None:
        read(sub, path)
        os.close(sub)

def worktree(out, fd, path):
    for name in ("HEAD", "gitdir", "index"):
        member(out, fd, name, path + "/" + name)
    directory(fd, "refs", path + "/refs", lambda sub, at: refs(out, sub, at))

def git(out, fd, path):
    member(out, fd, "HEAD", path + "/HEAD")
    directory(fd, "refs", path + "/refs", lambda sub, at: refs(out, sub, at))
    member(out, fd, "packed-refs", path + "/packed-refs")
    directory(fd, "logs", path + "/logs", lambda logs, at: directory(logs, "refs", at + "/refs",
        lambda sub, at: member(out, sub, "stash", at + "/stash")))
    directory(fd, "worktrees", path + "/worktrees",
        lambda sub, at: below(sub, at, 1, lambda record, where: worktree(out, record, where)))

def varint(data, at):
    value, shift = 0, 0
    while at < len(data) and shift < 64:
        byte = data[at]
        at += 1
        value |= (byte & 0x7f) << shift
        shift += 7
        if byte < 0x80:
            return value, at
    return None, at

def viewid(operation):
    at = 0
    while at < len(operation):
        key, at = varint(operation, at)
        if key is None:
            return None
        wire = key & 7
        if wire == 0:
            value, at = varint(operation, at)
            if value is None:
                return None
        elif wire == 1:
            at += 8
        elif wire == 5:
            at += 4
        elif wire == 2:
            size, at = varint(operation, at)
            if size is None or at + size > len(operation):
                return None
            if key >> 3 == 1:
                return operation[at:at + size]
            at += size
        else:
            return None
    return None

def hexname(name):
    return 0 < len(name) <= 256 and all(c in "0123456789abcdef" for c in name)

def view(out, fd, path):
    opened = []
    def sub(parent, name):
        child = None if parent is None else opendir(parent[0], name, parent[1] + "/" + name)
        if child is None:
            return None
        opened.append(child)
        return child, parent[1] + "/" + name
    stores = {kind: sub((fd, path), kind) for kind in ("op_heads", "op_store")}
    for store in stores.values():
        if store is not None:
            member(out, store[0], "type", store[1] + "/type")
    heads, operations, views = sub(stores["op_heads"], "heads"), sub(stores["op_store"], "operations"), sub(stores["op_store"], "views")
    listed = set()
    for name in [] if heads is None else names(*heads):
        if not hexname(name):
            continue
        member(out, heads[0], name, heads[1] + "/" + name)
        operation = None if operations is None else member(out, operations[0], name, operations[1] + "/" + name, keep=True)
        named = None if operation is None else viewid(operation)
        if named and views is not None and named.hex() not in listed:
            listed.add(named.hex())
            member(out, views[0], named.hex(), views[1] + "/" + named.hex())
    for child in opened:
        os.close(child)

def clone(out, fd, path):
    directory(fd, ".git", path + "/.git", lambda sub, at: git(out, sub, at))
    jj = opendir(fd, ".jj", path + "/.jj")
    if jj is not None:
        marker(out, path + "/.jj")
        directory(jj, "repo", path + "/.jj/repo", lambda repo, at: view(out, repo, at))
        os.close(jj)

def workcopy(out, fd, path):
    for name in (".git", ".jj"):
        at = path + "/" + name
        try:
            mode = os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode
        except FileNotFoundError:
            continue
        except OSError as err:
            fail("%s: %s" % (shown(at), why(err)))
        if name == ".git" and stat.S_ISREG(mode):
            member(out, fd, name, at)
            continue
        marker(out, at)
        if name == ".jj" and stat.S_ISDIR(mode):
            directory(fd, name, at, lambda sub, where: member(out, sub, "repo", where + "/repo"))

def main():
    root = openroot(os.fsencode(sys.argv[1]))
    out = tarfile.open(fileobj=sys.stdout.buffer, mode="w|", format=tarfile.PAX_FORMAT)
    directory(root, "repos", "repos", lambda repos, at: directory(repos, "github.com", at + "/github.com",
        lambda hosted, where: below(hosted, where, 2, lambda fd, path: clone(out, fd, path))))
    directory(root, "workspaces", "workspaces", lambda workspaces, at: below(workspaces, at, 3, lambda fd, path: workcopy(out, fd, path)))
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

// saveBundleScript makes a bundle of the objects a pod holds and origin lacks, in a container with
// no network and no credential: its arguments are the directory it reads and writes, the bare
// clone of origin (read-only), the tar of the pod's objects in that directory, the bundle to
// write there, and each head to bundle. Its scratch repository takes origin's object format, which
// is the pod's clone's. A head is put under refs/save/<n> rather than a branch, since an annotated
// tag's object can be one and git keeps a branch for a commit alone. A head the objects lack fails
// the script.
const saveBundleScript = `set -eu
work=$1 origin=$2 objects=$1/$3 bundle=$1/$4
shift 4
odd=$(tar -tvf "$objects" | awk '$1 !~ /^[-d]/')
if [ -n "$odd" ]; then echo "$objects holds entries that are neither files nor directories: $odd" >&2; exit 3; fi
repo=$(mktemp -d)/pod.git
git init --quiet --bare --object-format="$(git -C "$origin" rev-parse --show-object-format)" "$repo"
tar -C "$repo/objects" -xf "$objects"
printf '%s\n' "$origin/objects" > "$repo/objects/info/alternates"
n=0
for head do
  git -C "$repo" update-ref "refs/save/$n" "$head"
  n=$((n + 1))
done
git -C "$repo" bundle create "$bundle" --glob=refs/save --not --alternate-refs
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
// file could not be compared. A regular file matches a blob of its bytes or of the Git LFS pointer
// of its bytes; each is hashed as it is read, so no file is held in memory. It reads files alone:
// no directory is opened through a link, and no file is read that is not the regular file its
// name holds, a file whose name changed while it was opened being ? too.
// It exits 3 when the working copy's directory is gone.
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

def ids(file, size, algorithm):
    raw = hashlib.new(algorithm)
    raw.update(b"blob %d\0" % size)
    read = 0
    for chunk in chunks(file):
        raw.update(chunk)
        read += len(chunk)
    if read != size:
        raise Changed()
    yield raw.hexdigest().encode()
    content = hashlib.sha256()
    for chunk in chunks(file):
        content.update(chunk)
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
            reason = unlike(fd, name, file, stat.S_ISREG)
            if reason:
                return b"?", "it " + reason
            opened = os.fstat(file)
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
        else:
            reason = unlike(fd, name, child, stat.S_ISDIR)
            if reason:
                os.close(child)
                if reason != LINK:
                    os.close(fd)
                    return None, "its directory %s %s" % (shown(parent), reason)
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
// directory is. trees[0] is the tree of commit, the copy's HEAD, and each tree after it that of a
// commit origin holds whose files count as saved: the copy's own bookmark that origin holds as
// HEAD's child, and jj's working-copy commit the run saved in HEAD's place; each as `git ls-tree
// -r -z --full-tree` wrote it. index is the entries of the copy's git index.
//
// A path of a tree is listed only where the working copy matches no tree: a file equal to an
// entry of any tree is clean, and a missing one is D only where every tree holds it and its index
// entry is not skip-worktree. Its letter is computed against the entry of the first tree that holds
// it, and a submodule's gitlink is ?, since the run reads none of its files. Of the
// index, a path no tree holds is A, an unmerged path is U, and an entry that matches no tree's,
// and is not intent-to-add, is M.
func readPodChanges(ctx context.Context, pods projectPods, pod, dir, commit string, trees [][]byte, index []indexEntry) (changes []fileChange, gone bool, err error) {
	for _, entry := range index {
		if entry.unread != "" {
			return nil, false, errors.New(entry.unread)
		}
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
// directory at workspaces/<owner>/<name>/<dir>, as the pod sees it, that holds a .git or a .jj.
type podDisk struct {
	clones map[ghrepo.Repository]*podClone
	copies map[string]copyMarks
}

// copyMarks is what the listing read of a directory that holds a .git or a .jj: whether its .git
// is there, and as a file (a git worktree's pointer); whether its .jj is there; and the content of
// its .jj/repo where that is a file, jj's pointer to the repository the workspace belongs to.
type copyMarks struct {
	git, gitFile, jj bool
	jjRepo           string
}

// podClone is one clone of a pod's disk: the content of its HEAD; its refs, the packed ones under
// the loose ones; the commit of each entry of refs/stash's reflog, oldest first, where `git stash`
// keeps stash@{1} and older; its git worktrees by id; and jj's repository where it has a .jj.
type podClone struct {
	repo      ghrepo.Repository
	head      string
	refs      map[string]string
	stash     []string
	worktrees map[string]*worktreeRecord
	jj        *jjRepository
}

// worktreeRecord is one git worktree of a clone: the HEAD and the gitdir its directory holds, the
// refs of its own (refs/bisect, refs/worktree and the like), and the entries of its index.
type worktreeRecord struct {
	head, gitdir string
	refs         map[string]string
	index        []indexEntry
}

// jjRepository is what the listing holds of a clone's .jj/repo: the kinds its two operation stores
// write, the heads of its operation log, and each operation and view the listing read by its id.
type jjRepository struct {
	opHeadsKind, opStoreKind string
	heads                    []string
	operations, views        map[string][]byte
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
			drop, n := indexVarint(entry[name:])
			if n == 0 || drop > uint64(len(previous)) {
				return nil, errors.New("an entry's path drops more than the path before it holds")
			}
			end := bytes.IndexByte(entry[name+n:], 0)
			if end < 0 {
				return nil, errIndexCut
			}
			e.path = previous[:len(previous)-int(drop)] + string(entry[name+n:name+n+end])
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

// listingMember is the shape of each entry the listing can hold, below the pod's tree root: of a
// clone (owner, name), a file of its .git (the file; a worktree's id and its file), the .jj
// directory, or a file of jj's repository; of a working copy (owner, name, directory), its .git,
// its .jj or its .jj/repo.
var listingMember = regexp.MustCompile(`^(?:repos/github\.com/([^/]+)/([^/]+)/(?:\.git/(HEAD|packed-refs|refs/.+|logs/refs/stash|worktrees/([^/]+)/(HEAD|gitdir|index|refs/.+))|(\.jj)|\.jj/repo/(op_heads/type|op_store/type|op_heads/heads/[0-9a-f]+|op_store/operations/[0-9a-f]+|op_store/views/[0-9a-f]+))|workspaces/([^/]+)/([^/]+)/([^/]+)/(\.git|\.jj|\.jj/repo))$`)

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
// refs say how long its object ids are. Each entry is a regular file but the directory entries the
// listing writes for a clone's .jj and a working copy's .git or .jj of another kind than a file.
func readPodDisk(listing io.Reader) (podDisk, error) {
	disk := podDisk{clones: map[ghrepo.Repository]*podClone{}, copies: map[string]copyMarks{}}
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
		name, marker := header.Name, header.Typeflag == tar.TypeDir
		if marker {
			name = strings.TrimSuffix(name, "/")
		}
		parts := listingMember.FindStringSubmatch(name)
		markable := parts != nil && (parts[6] != "" || parts[11] == ".git" || parts[11] == ".jj")
		if parts == nil || (marker && !markable) || (!marker && (header.Typeflag != tar.TypeReg || parts[6] != "")) {
			return podDisk{}, fmt.Errorf("the listing holds %q, which is no file it lists", header.Name)
		}
		if header.Size > listingFileLimit {
			return podDisk{}, fmt.Errorf("%s is %d bytes, more than the %d this run reads", header.Name, header.Size, listingFileLimit)
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			return podDisk{}, err
		}
		if parts[8] != "" {
			dir := filepath.Join(workspace.WorkspaceRoot(sandbox.TreeRoot), parts[8], parts[9], parts[10])
			marks := disk.copies[dir]
			switch parts[11] {
			case ".git":
				marks.git, marks.gitFile = true, !marker
			case ".jj":
				marks.jj = true
			default:
				marks.jj, marks.jjRepo = true, string(content)
			}
			disk.copies[dir] = marks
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
		case parts[6] != "" || parts[7] != "":
			readJJFile(clone, parts[7], content)
		case parts[3] == "HEAD":
			clone.head = value
		case parts[3] == "packed-refs":
			packed[repo] = content
		case parts[3] == "logs/refs/stash":
			clone.stash = reflogCommits(content)
		case parts[4] != "":
			record := clone.worktrees[parts[4]]
			if record == nil {
				record = &worktreeRecord{refs: map[string]string{}}
				clone.worktrees[parts[4]] = record
			}
			switch parts[5] {
			case "HEAD":
				record.head = value
			case "gitdir":
				record.gitdir = value
			case "index":
				indexes = append(indexes, indexFile{clone: clone, record: record, data: content})
			default:
				if objectID.MatchString(value) {
					record.refs[parts[5]] = value
				}
			}
		default:
			if objectID.MatchString(value) {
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

// readJJFile records one entry of the listing below a clone's .jj: the .jj directory itself where
// file is "", else a file of .jj/repo by its path there.
func readJJFile(clone *podClone, file string, content []byte) {
	if clone.jj == nil {
		clone.jj = &jjRepository{operations: map[string][]byte{}, views: map[string][]byte{}}
	}
	j := clone.jj
	dir, id := filepath.Split(file)
	switch {
	case file == "op_heads/type":
		j.opHeadsKind = strings.TrimSpace(string(content))
	case file == "op_store/type":
		j.opStoreKind = strings.TrimSpace(string(content))
	case dir == "op_heads/heads/":
		j.heads = append(j.heads, id)
	case dir == "op_store/operations/":
		j.operations[id] = content
	case dir == "op_store/views/":
		j.views[id] = content
	}
}

// reflogCommits is the commit each line of a reflog moved its ref to, in the reflog's order,
// oldest first: the second field of `<old> <new> <identity> <time> <zone>\t<message>`.
func reflogCommits(log []byte) []string {
	var commits []string
	for line := range strings.SplitSeq(string(log), "\n") {
		fields := strings.Fields(strings.SplitN(line, "\t", 2)[0])
		if len(fields) > 1 && objectID.MatchString(fields[1]) && strings.Trim(fields[1], "0") != "" {
			commits = append(commits, fields[1])
		}
	}
	return commits
}

// The kinds of jj's two operation stores, as their type files name them, which jjHeads reads.
const (
	jjOpHeadsKind = "simple_op_heads_store"
	jjOpStoreKind = "simple_op_store"
)

// jjHeads is each commit jj shows as a visible head: the head_ids (field 1) of the view each head
// of jj's operation log names (an operation's field 1), as jj 0.46's op_store.proto has them, for
// each head the log has, since jj merges divergent heads when it next loads them. A visible head
// can be a working copy's commit, a bookmark's, a side head no working copy or bookmark reaches,
// or a commit a fetch left visible; a commit jj hid is none, though refs/jj/keep holds it in git.
// A head that is a workspace's working-copy commit (the view's wc_commit_ids, field 8) is named
// for that workspace, since its change is also the copy's edits the report lists. A clone with no
// .jj has no head; one that holds refs/jj/* has had one, and jj's view of its commits is gone, so
// that is an error, as is a view that cannot be read.
func (c *podClone) jjHeads() ([]tip, error) {
	j := c.jj
	if j == nil {
		for ref := range c.refs {
			if strings.HasPrefix(ref, "refs/jj/") {
				return nil, fmt.Errorf("it holds jj's ref %s and no .jj, so jj's view of its commits cannot be read", terminalText(ref))
			}
		}
		return nil, nil
	}
	if j.opHeadsKind != jjOpHeadsKind || j.opStoreKind != jjOpStoreKind {
		return nil, fmt.Errorf("its jj operation stores are of the kinds %q and %q, and the run reads %s and %s alone", j.opHeadsKind, j.opStoreKind, jjOpHeadsKind, jjOpStoreKind)
	}
	if len(j.heads) == 0 {
		return nil, errors.New("jj's operation log names no head")
	}
	var heads []tip
	for _, op := range j.heads {
		operation, ok := j.operations[op]
		if !ok {
			return nil, fmt.Errorf("jj's operation %s, a head of its operation log, is not there", op)
		}
		named, err := protoBytes(operation, 1)
		if err != nil || len(named) != 1 || len(named[0]) == 0 {
			return nil, fmt.Errorf("jj's operation %s names no one view (%v)", op, err)
		}
		view, ok := j.views[hex.EncodeToString(named[0])]
		if !ok {
			return nil, fmt.Errorf("jj's view %x, which its operation %s names, is not there", named[0], op)
		}
		ids, err := protoBytes(view, 1)
		if err != nil {
			return nil, fmt.Errorf("jj's view %x cannot be read: %w", named[0], err)
		}
		workspaces, err := jjWorkingCopies(view)
		if err != nil {
			return nil, fmt.Errorf("jj's view %x cannot be read: %w", named[0], err)
		}
		for _, id := range ids {
			commit := hex.EncodeToString(id)
			if !objectID.MatchString(commit) {
				return nil, fmt.Errorf("jj's view %x names a head of %d bytes, which is no commit id", named[0], len(id))
			}
			if strings.Trim(commit, "0") == "" || slices.ContainsFunc(heads, func(t tip) bool { return t.commit == commit }) {
				continue
			}
			name := "jj head"
			if owner, ok := workspaces[commit]; ok {
				name = "jj working copy of workspace " + owner
			}
			heads = append(heads, tip{name: name, commit: commit})
		}
	}
	return heads, nil
}

// jjWorkingCopies is the workspace of each working-copy commit a jj view names, by the commit: the
// entries of its wc_commit_ids map (field 8), each a key (field 1) and a commit id (field 2).
func jjWorkingCopies(view []byte) (map[string]string, error) {
	entries, err := protoBytes(view, 8)
	if err != nil {
		return nil, err
	}
	workspaces := map[string]string{}
	for _, entry := range entries {
		keys, err := protoBytes(entry, 1)
		if err != nil {
			return nil, err
		}
		commits, err := protoBytes(entry, 2)
		if err != nil {
			return nil, err
		}
		if len(keys) == 1 && len(commits) == 1 {
			workspaces[hex.EncodeToString(commits[0])] = string(keys[0])
		}
	}
	return workspaces, nil
}

// protoBytes is each value of the length-delimited field number of the protobuf message msg, in
// order, or why msg is no message.
func protoBytes(msg []byte, number protowire.Number) ([][]byte, error) {
	var values [][]byte
	for len(msg) > 0 {
		field, kind, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		msg = msg[n:]
		if field == number && kind == protowire.BytesType {
			value, n := protowire.ConsumeBytes(msg)
			if n < 0 {
				return nil, protowire.ParseError(n)
			}
			values = append(values, value)
			msg = msg[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(field, kind, msg); n < 0 {
			return nil, protowire.ParseError(n)
		}
		msg = msg[n:]
	}
	return values, nil
}

// jjWorkingCopy is the commit jj's view names as the working copy of workspace, or "" where it
// names none, the view cannot be read, or the views of the operation log's heads disagree.
func (c *podClone) jjWorkingCopy(workspace string) string {
	j := c.jj
	if j == nil {
		return ""
	}
	found := ""
	for _, op := range j.heads {
		named, err := protoBytes(j.operations[op], 1)
		if err != nil || len(named) != 1 {
			return ""
		}
		copies, err := jjWorkingCopies(j.views[hex.EncodeToString(named[0])])
		if err != nil {
			return ""
		}
		for commit, owner := range copies {
			if owner != workspace {
				continue
			}
			if found != "" && found != commit {
				return ""
			}
			found = commit
		}
	}
	return found
}

// tip is a commit a clone's refs or jj's view name, by what the report calls it.
type tip struct {
	name, commit string
}

// tips is every commit the clone holds that a ref of it or jj names, but for what the
// remote-tracking refs and jj's keep refs name (refs/remotes/*, refs/jj/*): its own HEAD where that names a commit
// rather than a ref; each ref, a branch, a tag, refs/stash, refs/notes/* or any other; each ref of
// a git worktree's own; the HEAD of each git worktree outside the workspaces layout
// (outsideLayout); each entry of refs/stash's reflog; and each head jj shows (jjHeads). An
// outside worktree's HEAD, a stash entry or a jj head whose commit an earlier tip names is that
// tip. The error is jjHeads', with every other tip answered beside it.
func (c *podClone) tips() ([]tip, error) {
	var tips []tip
	if objectID.MatchString(c.head) && strings.Trim(c.head, "0") != "" {
		tips = append(tips, tip{name: "HEAD", commit: c.head})
	}
	for _, ref := range slices.Sorted(maps.Keys(c.refs)) {
		if !strings.HasPrefix(ref, "refs/remotes/") && !strings.HasPrefix(ref, "refs/jj/") {
			tips = append(tips, tip{name: refName(ref), commit: c.refs[ref]})
		}
	}
	ids := slices.Sorted(maps.Keys(c.worktrees))
	for _, id := range ids {
		refs := c.worktrees[id].refs
		for _, ref := range slices.Sorted(maps.Keys(refs)) {
			tips = append(tips, tip{name: "worktree " + id + "'s ref " + ref, commit: refs[ref]})
		}
	}
	named := func(commit string) bool {
		return slices.ContainsFunc(tips, func(t tip) bool { return t.commit == commit })
	}
	for _, id := range ids {
		if head, err := c.commitOf(c.worktrees[id].head); c.outsideLayout(id) && err == nil && head != "" && !named(head) {
			tips = append(tips, tip{name: "worktree " + id + "'s HEAD", commit: head})
		}
	}
	for i, commit := range c.stash {
		if !named(commit) {
			tips = append(tips, tip{name: fmt.Sprintf("stash@{%d}", len(c.stash)-1-i), commit: commit})
		}
	}
	heads, err := c.jjHeads()
	for _, head := range heads {
		if !named(head.commit) {
			tips = append(tips, head)
		}
	}
	return tips, err
}

// refName is what the report calls ref: a branch or a tag by its name, any other ref whole.
func refName(ref string) string {
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return "branch " + name
	}
	if name, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		return "tag " + name
	}
	return "ref " + ref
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

// unnamedCopies is each directory of the disk that holds a .git or a .jj and that no git worktree
// of any clone on the disk names: a working copy whose record a role removed, a jj workspace no
// git worktree was made for, or one of a repository the disk holds no clone of. The run cannot say
// which commit such a copy stands on, or compare its files.
func (d podDisk) unnamedCopies() []string {
	named := map[string]bool{}
	for _, clone := range d.clones {
		for id := range clone.worktrees {
			named[clone.recordDir(id)] = true
		}
	}
	var unnamed []string
	for _, dir := range slices.Sorted(maps.Keys(d.copies)) {
		if !named[dir] {
			unnamed = append(unnamed, dir)
		}
	}
	return unnamed
}

// recordGitdir is the .git the record of the clone's git worktree id names, as the pod sees it.
func (c *podClone) recordGitdir(id string) string {
	gitdir := c.worktrees[id].gitdir
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(workspace.CloneRoot(sandbox.TreeRoot), c.repo.Owner(), c.repo.Name(), ".git", "worktrees", id, gitdir)
	}
	return filepath.Clean(gitdir)
}

// recordDir is the working copy the record of the clone's git worktree id names.
func (c *podClone) recordDir(id string) string {
	return filepath.Dir(c.recordGitdir(id))
}

// outsideLayout reports whether the record of the clone's git worktree id names the .git of a
// directory outside the workspaces layout, such as the scratch checkout the worker image's
// pre-push step makes below TMPDIR (packages/daemon/docker/githooks/prepush-check), whose record a
// kill or its cleanup's bound can leave. The daemon gives no working copy there, so the run reads
// it as an outside copy (copySave) rather than failing the pod.
func (c *podClone) outsideLayout(id string) bool {
	root, dir := workspace.WorkspaceRoot(sandbox.TreeRoot), c.recordDir(id)
	return filepath.Base(c.recordGitdir(id)) == ".git" && dir != root && !strings.HasPrefix(dir, root+"/")
}

// workingCopies is each git worktree of the clone that is a working copy of issue, the issue's
// own or a task's, at the place Location and TaskDir name, or an outside copy (outsideLayout),
// with the commit its HEAD names; and a failed copySave for each other worktree, since the run
// cannot say what it holds. A copy whose .jj names another repository than the clone's own fails
// too: jj's commits there are in no view the run reads.
func (c *podClone) workingCopies(disk podDisk, issue string) (copies, refused []copySave) {
	own, err := workspace.Location(sandbox.TreeRoot, c.repo, issue)
	if err != nil {
		return nil, []copySave{{repo: c.repo, name: strings.ToLower(issue), err: err}}
	}
	for _, id := range slices.Sorted(maps.Keys(c.worktrees)) {
		record := c.worktrees[id]
		gitdir, dir := c.recordGitdir(id), c.recordDir(id)
		head, err := c.commitOf(record.head)
		copied := copySave{repo: c.repo, name: filepath.Base(dir), head: head, index: record.index, err: err, dir: dir}
		if c.outsideLayout(id) {
			copied.name, copied.outside = "worktree "+id, true
		} else if part, ours := copyPart(own.Dir, issue, dir); ours && filepath.Base(gitdir) == ".git" {
			copied.part = part
		} else {
			refused = append(refused, copySave{repo: c.repo, name: "worktree " + id, head: head,
				err: fmt.Errorf("its record names %s, which is no working copy of %s, so the run did not read it", terminalText(record.gitdir), issue)})
			continue
		}
		switch marks := disk.copies[dir]; {
		case err == nil && marks.jj && !c.jjPointer(dir, marks.jjRepo):
			copied.err = fmt.Errorf("its .jj/repo names %s, not the clone's own jj repository, so jj's commits there are in no view the run reads", terminalText(cmp.Or(marks.jjRepo, "nothing")))
		case err == nil && head == "":
			if !copied.outside && marks.jj {
				copied.head = c.jjWorkingCopy(filepath.Base(dir))
			}
			if copied.head == "" {
				copied.err = errors.New("its HEAD names no commit yet, so the run read none of its files")
			}
		}
		copies = append(copies, copied)
	}
	slices.SortFunc(copies, func(a, b copySave) int { return strings.Compare(a.name, b.name) })
	return copies, refused
}

// jjPointer reports whether pointer, the .jj/repo of the jj workspace at dir, names the clone's own
// jj repository as jj writes it: the absolute path, or `..`s then plain names below the workspace's
// .jj. The listing opened every directory of that path below the disk's root without following a
// link, so the path as written is the directory jj opens.
func (c *podClone) jjPointer(dir, pointer string) bool {
	want := filepath.Join(workspace.CloneRoot(sandbox.TreeRoot), c.repo.Owner(), c.repo.Name(), ".jj", "repo")
	absolute := filepath.IsAbs(pointer)
	names := strings.Split(pointer, "/")
	if absolute {
		names = names[1:]
	}
	climbing := !absolute
	for _, name := range names {
		switch {
		case name == ".." && climbing:
		case name == "" || name == "." || name == "..":
			return false
		default:
			climbing = false
		}
	}
	if absolute {
		return pointer == want
	}
	return filepath.Join(dir, ".jj", pointer) == want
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

// commitOf is the commit a worktree's HEAD names: its id, the commit of the ref it names, or "" for
// a HEAD that names none yet (jj writes refs/jj/root, or the root's id, while the working copy has
// no parent but the root).
func (c *podClone) commitOf(value string) (string, error) {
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
