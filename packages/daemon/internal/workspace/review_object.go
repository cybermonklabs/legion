package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// reviewStagingRoot is where a review read makes its own Git directory: the configuration and
// attributes its Git reads, the files each object is hashed from, and the objects a diff renders
// from. It is a fixed path, never TMPDIR. In an issue pod /tmp is the reviewer's own directory,
// which role-init mounts for that role alone, while TMPDIR names scratch that every role writes. In
// tmux every role runs as one user, so this directory keeps workspace Git configuration and drivers
// out of the read; it does not keep one role's processes from another's.
var reviewStagingRoot = "/tmp"

// reviewBounds is what one review read may hold or do before it refuses. The reader asks Git for
// an object's size before it asks for its bytes, reads at most objectBytes through one command, and
// stops Git's rendered patch or listing as it reaches patchBytes. A sibling role that rewrites the
// shared store between the object commands makes the read fail; it cannot change what the read
// verifies.
type reviewBounds struct {
	objectBytes int64 // the largest object, and the most object bytes one command reads
	readBytes   int64 // the object bytes one read verifies, in all
	readObjects int   // the objects one read verifies, including cached ancestry headers
	treeEntries int   // the tree entries one diff compares or one listing reads
	patchBytes  int64 // the rendered diff or listing
	textBytes   int64 // a larger file diffs as binary
}

var reviewLimits = reviewBounds{
	objectBytes: 64 << 20,
	readBytes:   512 << 20,
	readObjects: 500_000,
	treeEntries: 500_000,
	patchBytes:  64 << 20,
	textBytes:   16 << 20,
}

// reviewChunkObjects is the most objects one cat-file or hash-object command takes.
const reviewChunkObjects = 1024

var (
	// errReviewTooLarge marks a read refused at one of its bounds (reviewLimits).
	errReviewTooLarge = errors.New("the review reader's bound")
	// errReviewObjectMissing marks an object the shared store does not hold and reported no error
	// reading: Git reports a corrupt loose object as missing too, and says so on stderr.
	errReviewObjectMissing = errors.New("missing from the workspace's object store")
)

func reviewTooLarge(what string, limit int64, unit string) error {
	return fmt.Errorf("%s exceed %w of %d %s", what, errReviewTooLarge, limit, unit)
}

// reviewObjectError is the refusal of one object of a batch.
type reviewObjectError struct {
	kind, oid string
	err       error
}

func (e *reviewObjectError) Error() string {
	return fmt.Sprintf("review %s %s: %v", e.kind, e.oid, e.err)
}

func (e *reviewObjectError) Unwrap() error { return e.err }

// reviewObjectStore reads the workspace's shared object store through Git metadata of its own,
// with every Git command started by run. Every object it hands a caller has bytes Git hashed to the
// object's ID; Git's hash detects a SHA-1 collision attack, which a hash computed here would not.
// format is the read's object format (reviewFormat): its metadata's, and that of every ID it takes,
// whether given or read from a tree or a commit's header.
type reviewObjectStore struct {
	run      Runner
	metadata string // the read's own bare Git directory, under a trusted staging root
	objects  string // the workspace's shared object directory
	repo     ghrepo.Repository
	format   commitid.Format

	verified    map[string]bool
	commits     map[string][]string // verified commit parent headers, bounded by readObjects
	readBytes   int64
	readObjects int
	entries     int
}

// reviewFormat is the object format of a review read of head, the head the daemon recorded at the
// launch: the format head is a full commit id of (commitid.FormatOf), never the one the
// workspace's configuration names, which a role can rewrite (reviewObjectStore.env). base must be
// a full commit id of the same format.
func reviewFormat(base, head string) (commitid.Format, error) {
	format, ok := commitid.FormatOf(head)
	if based, baseOK := commitid.FormatOf(base); !ok || !baseOK || based != format {
		return commitid.Format{}, fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
	}
	return format, nil
}

// isID is whether oid is a full object ID of the read's format.
func (store *reviewObjectStore) isID(oid string) bool {
	format, ok := commitid.FormatOf(oid)
	return ok && format == store.format
}

// reviewReaderRunner runs the reader's Git with none of the reviewer's environment: the variables
// each command sets (reviewObjectStore.env) and the runner's own pins are all it gets. start
// starts each command (execRunner.start), and the caller names it: `legion review-read`'s is
// procgroup.NoReaper.
func reviewReaderRunner(start procgroup.Starter, git string) (Runner, error) {
	if !filepath.IsAbs(git) {
		return nil, fmt.Errorf("review needs an absolute Git executable, got %q", git)
	}
	return NewRunnerIn(start, []string{"LC_ALL=C"}, CommandTimeout, map[string]string{"git": git}), nil
}

// openReviewRead is the store a review read of the workspace dir reads through: Git is the
// executable git, each command started with start (reviewReaderRunner), over the shared object
// store of dir (openReviewObjectStore), in format.
func openReviewRead(ctx context.Context, start procgroup.Starter, git, dir string, format commitid.Format) (*reviewObjectStore, error) {
	run, err := reviewReaderRunner(start, git)
	if err != nil {
		return nil, err
	}
	return openReviewObjectStore(ctx, run, dir, format)
}

// openReviewObjectStore is a store in format over the shared object store of the workspace dir,
// whose Git metadata is made beneath the fixed trusted review staging root.
func openReviewObjectStore(ctx context.Context, run Runner, dir string, format commitid.Format) (*reviewObjectStore, error) {
	workspace, err := layoutWorkspace(dir)
	if err != nil {
		return nil, err
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return nil, err
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	objects := filepath.Join(gitDir, "objects")
	for _, path := range []string{gitDir, objects} {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("review object store path %q is not a directory", path)
		}
	}
	store, err := newReviewStore(ctx, run, reviewStagingRoot, format)
	if err != nil {
		return nil, err
	}
	store.objects, store.repo = objects, workspace.Repo
	return store, nil
}

// newReviewStore makes the read's own bare Git directory under root, in format, with Git started
// by run.
func newReviewStore(ctx context.Context, run Runner, root string, format commitid.Format) (*reviewObjectStore, error) {
	if run == nil {
		return nil, errors.New("review needs a Git runner")
	}
	metadata, err := newReviewStaging(root)
	if err != nil {
		return nil, err
	}
	store := &reviewObjectStore{run: run, metadata: metadata, format: format, verified: make(map[string]bool), commits: make(map[string][]string)}
	if _, err := store.gitOK(ctx, store.own(), "", "init", "--quiet", "--bare", "--template=", "--object-format="+format.Name(), metadata); err != nil {
		store.close()
		return nil, fmt.Errorf("initialize review Git metadata: %w", err)
	}
	return store, nil
}

// newReviewStaging makes the read's own directory under root. Git reads that directory's
// configuration and attributes and hashes the files written there, so root must be a directory
// no other user can put an entry of: owned by this user or by root, and writable by no one else
// unless, as /tmp is, only an entry's owner may replace that entry. The path goes to Git one per
// line (verifyChunk), so it may hold no newline.
func newReviewStaging(root string) (string, error) {
	if !filepath.IsAbs(root) || strings.ContainsRune(root, '\n') {
		return "", fmt.Errorf("review staging directory %q is no absolute path", root)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("review staging directory: %w", err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.IsDir():
		return "", fmt.Errorf("review staging directory %s is no directory", root)
	case !ok || owner.Uid != 0 && int(owner.Uid) != os.Geteuid():
		return "", fmt.Errorf("review staging directory %s belongs to another user", root)
	case info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0:
		return "", fmt.Errorf("review staging directory %s lets other users replace its entries", root)
	}
	return os.MkdirTemp(root, "legion-review-read-")
}

func (store *reviewObjectStore) close() {
	_ = os.RemoveAll(store.metadata)
}

// own is the read's own object directory, which holds only objects Git wrote as it hashed them
// (verifyChunk).
func (store *reviewObjectStore) own() string {
	return filepath.Join(store.metadata, "objects")
}

// env is the Git environment of each command the store runs, over whatever the runner's own
// environment holds: no system, global or workspace configuration or attributes, the read's own
// Git directory as both its own and its common directory, objects from objects alone, and the
// read's own object format, the recorded head's, never the one the workspace's configuration
// names, which a role can rewrite. So the shallow file, the info/grafts and the replace refs Git
// would take a commit's parents from are the read's own, of which it makes none, and Git takes no
// replace ref and fetches no missing object from a promisor either. reviewGit says which files of
// objects Git is kept from reading, and which it still reads.
func (store *reviewObjectStore) env(objects string) []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"HOME=" + store.metadata, "XDG_CONFIG_HOME=" + store.metadata,
		"GIT_DIR=" + store.metadata, "GIT_COMMON_DIR=" + store.metadata,
		"GIT_CEILING_DIRECTORIES=" + store.metadata, "GIT_DEFAULT_HASH=" + store.format.Name(),
		"GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
	}
}

// reviewGit is the command line every Git of the reader's starts with, before its subcommand:
// isolatedGit, and the two settings that keep files of the shared object directory, which every
// role that writes the workspace can replace, from deciding what Git reads.
// core.commitGraph=false: no commit-graph (objects/info/commit-graph, or the chain under
// objects/info/commit-graphs), from which Git would take each commit's parents, date and root tree
// in place of the commit's own object. core.multiPackIndex=false: no multi-pack-index
// (objects/pack/multi-pack-index), from which Git would take where each object's bytes are. Both
// reach every object directory objects/info/alternates names too.
//
// Git still reads the loose objects, each pack and its index, and objects/info/alternates, which
// names more object directories it reads the same way; no setting of Git's passes over them. None
// of them decides what the reader answers: every object the reader uses is one Git hashed to its
// ID (verifyChunk), Git's listing of commits orders the ancestry walk but adds none of its edges
// (walk), and Git's choice of a merge base is taken only where it is one the verified headers give
// (mergeBase). Its capacity is its length, so an append to it copies.
var reviewGit = slices.Clip(append(slices.Clone(isolatedGit), "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false"))

// gitRun runs one Git command through the store's runner, reading objects from objects, and
// answers its result whatever its exit status; err is a command that answered no status.
func (store *reviewObjectStore) gitRun(ctx context.Context, objects, stdin string, args ...string) (Result, error) {
	return store.gitRunBounded(ctx, objects, stdin, 0, args...)
}

func (store *reviewObjectStore) gitRunBounded(ctx context.Context, objects, stdin string, stdoutLimit int64, args ...string) (Result, error) {
	argv := append(reviewGit, args...)
	result, err := store.run.Run(ctx, Command{Argv: argv, Env: store.env(objects), Dir: store.metadata, Stdin: stdin, Timeout: store.run.Timeout(), stdoutLimit: stdoutLimit})
	return result, answered(argv, result, err)
}

// gitOK is gitRun for a command that must exit 0.
func (store *reviewObjectStore) gitOK(ctx context.Context, objects, stdin string, args ...string) (Result, error) {
	return store.gitOKBounded(ctx, objects, stdin, 0, args...)
}

func (store *reviewObjectStore) gitOKBounded(ctx context.Context, objects, stdin string, stdoutLimit int64, args ...string) (Result, error) {
	result, err := store.gitRunBounded(ctx, objects, stdin, stdoutLimit, args...)
	if err == nil && result.ExitCode != 0 {
		err = commandFailure(append(reviewGit, args...), result)
	}
	return result, err
}

// read answers the verified object oid of type kind.
func (store *reviewObjectStore) read(ctx context.Context, oid, kind string) ([]byte, error) {
	var data []byte
	err := store.readEach(ctx, kind, []string{oid}, false, func(_ int, body []byte) error {
		data = body
		return nil
	})
	return data, err
}

// readEach reads the objects oids, each of type kind, from the shared store and hands each to each,
// in order, once Git hashed its bytes to its ID. With write, Git also writes each into the read's
// own object store as it hashes it, for the diff to render from (importChanges, render).
func (store *reviewObjectStore) readEach(ctx context.Context, kind string, oids []string, write bool, each func(i int, data []byte) error) error {
	if len(oids) == 0 {
		return nil
	}
	for _, oid := range oids {
		if !store.isID(oid) {
			return fmt.Errorf("invalid review %s object ID %q", kind, oid)
		}
	}
	sizes, err := store.sizes(ctx, kind, oids)
	if err != nil {
		return err
	}
	for start := 0; start < len(oids); {
		end, chunkBytes := start, int64(0)
		for end < len(oids) && end-start < reviewChunkObjects && (end == start || sizes[end] <= reviewLimits.objectBytes-chunkBytes) {
			chunkBytes += sizes[end]
			end++
		}
		bodies, err := store.readChunk(ctx, kind, oids[start:end], sizes[start:end], chunkBytes)
		if err != nil {
			return err
		}
		if err := store.verifyChunk(ctx, kind, oids[start:end], bodies, write); err != nil {
			return err
		}
		for i, body := range bodies {
			store.verified[oids[start+i]] = true
			if err := each(start+i, body); err != nil {
				return err
			}
		}
		start = end
	}
	return nil
}

// sizes asks Git each object's type and size before any byte of it is read, and refuses the batch
// at any bound it would cross.
func (store *reviewObjectStore) sizes(ctx context.Context, kind string, oids []string) ([]int64, error) {
	result, err := store.gitOK(ctx, store.objects, strings.Join(oids, "\n")+"\n", "cat-file", "--batch-check")
	if err != nil {
		return nil, fmt.Errorf("read review %s objects: %w", kind, err)
	}
	stderr := strings.TrimSpace(result.Stderr)
	lines := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if len(lines) != len(oids) {
		return nil, fmt.Errorf("read review %s objects: Git answered %d of %d: %s", kind, len(lines), len(oids), stderr)
	}
	sizes := make([]int64, len(oids))
	var total int64
	for i, line := range lines {
		oid := oids[i]
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == oid && fields[1] == "missing" && stderr == "":
			return nil, &reviewObjectError{kind, oid, errReviewObjectMissing}
		case len(fields) == 2 && fields[0] == oid && fields[1] == "missing":
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("unreadable: %s", stderr)}
		case len(fields) != 3 || fields[0] != oid:
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("unexpected object header %q", line)}
		case fields[1] != kind:
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("it is a %s", fields[1])}
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("unexpected object size %q", fields[2])}
		}
		if size > reviewLimits.objectBytes {
			return nil, &reviewObjectError{kind, oid, reviewTooLarge(fmt.Sprintf("its %d bytes", size), reviewLimits.objectBytes, "bytes")}
		}
		if size > reviewLimits.readBytes-total {
			return nil, reviewTooLarge("the object bytes this read verifies", reviewLimits.readBytes, "bytes")
		}
		sizes[i] = size
		total += size
	}
	if store.readObjects+len(oids) > reviewLimits.readObjects {
		return nil, reviewTooLarge("the objects this read verifies", int64(reviewLimits.readObjects), "objects")
	}
	if total > reviewLimits.readBytes-store.readBytes {
		return nil, reviewTooLarge("the object bytes this read verifies", reviewLimits.readBytes, "bytes")
	}
	store.readObjects += len(oids)
	store.readBytes += total
	return sizes, nil
}

// catFileBatchOutputLimit counts the validated object bytes and Git's response framing.
func catFileBatchOutputLimit(kind string, oids []string, sizes []int64, bodyBytes int64) int64 {
	var number [20]byte
	for i, oid := range oids {
		digits := len(strconv.AppendInt(number[:0], sizes[i], 10))
		bodyBytes += int64(len(oid) + len(kind) + digits + 4) // two spaces and two newlines
	}
	return bodyBytes
}

// readChunk reads the objects oids, whose sizes Git reported, through one cat-file command.
func (store *reviewObjectStore) readChunk(ctx context.Context, kind string, oids []string, sizes []int64, bodyBytes int64) ([][]byte, error) {
	stdoutLimit := catFileBatchOutputLimit(kind, oids, sizes, bodyBytes)
	result, err := store.gitOKBounded(ctx, store.objects, strings.Join(oids, "\n")+"\n", stdoutLimit, "cat-file", "--batch")
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, fmt.Errorf("read review %s objects: %w", kind, reviewTooLarge("the object batch output", stdoutLimit, "bytes"))
	}
	if err != nil {
		return nil, fmt.Errorf("read review %s objects: %w", kind, err)
	}
	out := result.stdoutBytes
	bodies := make([][]byte, len(oids))
	var frame [80]byte
	for i, oid := range oids {
		headerEnd := bytes.IndexByte(out, '\n')
		header := append(frame[:0], oid...)
		header = append(header, ' ')
		header = append(header, kind...)
		header = strconv.AppendInt(append(header, ' '), sizes[i], 10)
		if headerEnd < 0 || !bytes.Equal(out[:headerEnd], header) {
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("changed or became unreadable while it was read: %s", strings.TrimSpace(result.Stderr))}
		}
		body := out[headerEnd+1:]
		size := sizes[i]
		if size >= int64(len(body)) || body[size] != '\n' {
			return nil, &reviewObjectError{kind, oid, fmt.Errorf("changed or became unreadable while it was read: %s", strings.TrimSpace(result.Stderr))}
		}
		bodies[i] = body[:size]
		out = body[size+1:]
	}
	if len(out) != 0 {
		return nil, fmt.Errorf("read review %s objects: Git answered more than was asked", kind)
	}
	return bodies, nil
}

// verifyChunk writes each body into the read's own directory and has one hash-object command hash
// them all as objects of type kind, refusing any whose hash is not its ID. With write, that command
// also writes each into the read's own object store. A file changed between its write and Git's
// read hashes to another ID and is refused the same way.
func (store *reviewObjectStore) verifyChunk(ctx context.Context, kind string, oids []string, bodies [][]byte, write bool) error {
	switch kind {
	case "blob", "tree", "commit":
	default:
		return fmt.Errorf("unsupported Git object type %q", kind)
	}
	dir := filepath.Join(store.metadata, "verify")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	paths := make([]string, len(bodies))
	for i, body := range bodies {
		paths[i] = filepath.Join(dir, strconv.Itoa(i))
		if err := os.WriteFile(paths[i], body, 0o600); err != nil {
			return fmt.Errorf("stage review %s %s: %w", kind, oids[i], err)
		}
	}
	args := []string{"hash-object", "--no-filters", "-t", kind, "--stdin-paths"}
	if write {
		args = append(args, "-w")
	}
	result, err := store.gitOK(ctx, store.own(), strings.Join(paths, "\n")+"\n", args...)
	if err != nil {
		return fmt.Errorf("verify review %s objects: %w", kind, err)
	}
	hashes := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if len(hashes) != len(oids) {
		return fmt.Errorf("verify review %s objects: Git hashed %d of %d", kind, len(hashes), len(oids))
	}
	for i, oid := range oids {
		if hashes[i] != oid {
			return &reviewObjectError{kind, oid, errors.New("its bytes do not match its object ID")}
		}
	}
	return nil
}
