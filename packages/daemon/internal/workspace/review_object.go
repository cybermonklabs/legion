package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

var reviewStagingRoot = "/tmp"

type reviewBounds struct {
	objectBytes int64
	readBytes   int64
	readObjects int
	treeEntries int
	patchBytes  int64
	textBytes   int64
}

var reviewLimits = reviewBounds{
	objectBytes: 64 << 20,
	readBytes:   512 << 20,
	readObjects: 500_000,
	treeEntries: 500_000,
	patchBytes:  64 << 20,
	textBytes:   16 << 20,
}

const reviewChunkObjects = 1024

var (
	errReviewTooLarge      = errors.New("the review reader's bound")
	errReviewObjectMissing = errors.New("missing from the workspace's object store")
	errReviewObjectChanged = errors.New("changed or became unreadable while it was read")
)

func reviewTooLarge(what string, limit int64, unit string) error {
	return fmt.Errorf("%s exceed %w of %d %s", what, errReviewTooLarge, limit, unit)
}

type reviewObjectError struct {
	kind, oid string
	err       error
}

func (e *reviewObjectError) Error() string {
	return fmt.Sprintf("review %s %s: %v", e.kind, e.oid, e.err)
}

func (e *reviewObjectError) Unwrap() error { return e.err }

type reviewObjectStore struct {
	run      Runner
	metadata string
	shallow  string
	objects  string
	repo     ghrepo.Repository
	format   reviewFormat
	limits   reviewBounds
	clock    Clock
	log      func(string)

	verified    map[string]bool
	commits     map[string]reviewCommit
	streams     map[string]*streamCommand
	readBytes   int64
	readObjects int
	entries     int
}

// reviewFormat is the object format of the repository a review reads: Git's name for it and the
// bytes of one object id, 20 for SHA-1 and 32 for SHA-256. The store hashes every object it reads
// in its own metadata repository of that format, fetches into it from origin, which Git refuses
// across formats, and reads commit and tree bodies whose ids have that width.
type reviewFormat struct {
	name  string
	bytes int
}

var (
	reviewSHA1   = reviewFormat{"sha1", 20}
	reviewSHA256 = reviewFormat{"sha256", 32}
)

// valid says whether oid is a whole object id of this format: lower-case hex of its width.
func (f reviewFormat) valid(oid string) bool {
	return len(oid) == 2*f.bytes && commitid.Valid(oid)
}

// reviewFormatOf reads the object format of the commits a review is asked about from the width of
// their ids, which GitHub names in the repository's format: every id must be a whole commit id
// (commitid.Valid) and all of one width.
func reviewFormatOf(ids ...string) (reviewFormat, bool) {
	var format reviewFormat
	for _, id := range ids {
		var of reviewFormat
		switch {
		case !commitid.Valid(id):
			return reviewFormat{}, false
		case len(id) == 2*reviewSHA256.bytes:
			of = reviewSHA256
		default:
			of = reviewSHA1
		}
		if format.name != "" && of != format {
			return reviewFormat{}, false
		}
		format = of
	}
	return format, format.name != ""
}

func reviewReaderRunner(start procgroup.Starter, git string) (Runner, error) {
	if !filepath.IsAbs(git) {
		return nil, fmt.Errorf("review needs an absolute Git executable, got %q", git)
	}
	return NewRunnerIn(start, []string{"LC_ALL=C"}, CommandTimeout, map[string]string{"git": git}), nil
}

func openReviewRead(ctx context.Context, start procgroup.Starter, git, dir string, format reviewFormat) (*reviewObjectStore, error) {
	run, err := reviewReaderRunner(start, git)
	if err != nil {
		return nil, err
	}
	return openReviewObjectStore(ctx, run, dir, format)
}

func openReviewObjectStore(ctx context.Context, run Runner, dir string, format reviewFormat) (*reviewObjectStore, error) {
	workspace, err := layoutWorkspace(dir)
	if err != nil {
		return nil, err
	}
	workspace, err = withLatticeLayout(workspace)
	if err != nil {
		return nil, err
	}
	if workspace.Lattice {
		return openLatticeReviewStore(ctx, run, workspace, format)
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
	if err := store.holdCloneFormat(ctx, gitDir); err != nil {
		store.close()
		return nil, err
	}
	store.objects, store.repo = objects, workspace.Repo
	return store, nil
}

func openLatticeReviewStore(ctx context.Context, run Runner, workspace Workspace, format reviewFormat) (*reviewObjectStore, error) {
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, true); err != nil {
		return nil, err
	}
	cache := filepath.Join(reviewStagingRoot, ".legion-lattice-review-"+workspace.Repo.Owner()+"."+workspace.Repo.Name()+"."+format.name)
	objects := filepath.Join(cache, "objects")
	for _, dir := range []string{cache, objects} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, dir, dir)
		if err != nil {
			return nil, err
		}
		_ = unix.Close(fd)
	}
	store, err := newReviewStore(ctx, run, reviewStagingRoot, format)
	if err != nil {
		return nil, err
	}
	store.objects, store.repo = objects, workspace.Repo
	return store, nil
}

const reviewConfigLimit = 1 << 20

// holdCloneFormat refuses a shared clone whose objects are of another format than the review's
// ids. Git checks a fetch's format against the store's own metadata repository, not against the
// directory GIT_OBJECT_DIRECTORY names, so a fetch of the other format would write a pack the
// clone cannot read. It reads the clone's format as Git does (read_repository_format):
// extensions.objectFormat of the clone's own config file, without its includes, and sha1 where
// the key is unset. It opens the file as review_refs.go opens a ref, refusing a link.
func (store *reviewObjectStore) holdCloneFormat(ctx context.Context, gitDir string) error {
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, gitDir, gitDir)
	if err != nil {
		return fmt.Errorf("read the shared clone's object format: %w", err)
	}
	defer unix.Close(fd)
	file, err := rolefile.OpenRegular(fd, "config", "config", unix.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("read the shared clone's object format: %w", err)
	}
	defer file.Close()
	config, err := rolefile.ReadBounded(file, "config", reviewConfigLimit)
	if err != nil {
		return fmt.Errorf("read the shared clone's object format: %w", err)
	}
	args := []string{"config", "--file", "-", "--get", "extensions.objectformat"}
	result, err := store.gitRun(ctx, store.own(), string(config), args...)
	if err != nil {
		return fmt.Errorf("read the shared clone's object format: %w", err)
	}
	stored := reviewSHA1.name
	switch result.ExitCode {
	case 0:
		stored = strings.TrimSpace(result.Stdout)
	case 1:
	default:
		return fmt.Errorf("read the shared clone's object format: %w", commandFailure(append(reviewGit, args...), result))
	}
	if stored != store.format.name {
		return fmt.Errorf("the shared clone stores %s objects, and the review names %s object IDs", stored, store.format.name)
	}
	return nil
}

func newReviewStore(ctx context.Context, run Runner, root string, format reviewFormat) (*reviewObjectStore, error) {
	if run == nil {
		return nil, errors.New("review needs a Git runner")
	}
	metadata, err := newReviewStaging(root)
	if err != nil {
		return nil, err
	}
	store := &reviewObjectStore{
		run: run, metadata: metadata, shallow: filepath.Join(metadata, "shallow"),
		format: format, limits: reviewLimits, clock: clock.Real(), log: func(line string) { fmt.Fprintln(os.Stderr, line) },
		verified: make(map[string]bool), commits: make(map[string]reviewCommit), streams: make(map[string]*streamCommand),
	}
	if _, err := store.gitOK(ctx, store.own(), "", "init", "--quiet", "--bare", "--template=", "--object-format="+format.name, metadata); err != nil {
		store.close()
		return nil, fmt.Errorf("initialize review Git metadata: %w", err)
	}
	return store, nil
}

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
	store.endStreams()
	_ = os.RemoveAll(store.metadata)
}

func (store *reviewObjectStore) streamGit(ctx context.Context, objects string, args ...string) (*streamCommand, error) {
	key := objects + "\x00" + strings.Join(args, "\x00")
	if stream := store.streams[key]; stream != nil {
		return stream, nil
	}
	starter, ok := store.run.(streamStarter)
	if !ok {
		return nil, nil
	}
	argv := slices.Concat(reviewGit, args)
	stream, err := starter.startStream(ctx, Command{Argv: argv, Env: append(store.env(objects), "GIT_FLUSH=1"), Dir: store.metadata, Timeout: store.run.Timeout()})
	if err != nil || stream == nil {
		return nil, err
	}
	store.streams[key] = stream
	return stream, nil
}

func (store *reviewObjectStore) exchange(ctx context.Context, stream *streamCommand, request string, answer func(*bufio.Reader) error) error {
	err := stream.exchange(ctx, request, answer)
	if err != nil {
		stream.end()
		for key, held := range store.streams {
			if held == stream {
				delete(store.streams, key)
			}
		}
	}
	return err
}

func (store *reviewObjectStore) endStreams() {
	for key, stream := range store.streams {
		stream.end()
		delete(store.streams, key)
	}
}

func (store *reviewObjectStore) own() string {
	return filepath.Join(store.metadata, "objects")
}

func (store *reviewObjectStore) env(objects string) []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"HOME=" + store.metadata, "XDG_CONFIG_HOME=" + store.metadata,
		"GIT_DIR=" + store.metadata, "GIT_COMMON_DIR=" + store.metadata,
		"GIT_SHALLOW_FILE=" + store.shallow,
		"GIT_CEILING_DIRECTORIES=" + store.metadata, "GIT_DEFAULT_HASH=" + store.format.name,
		"GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
	}
}

var reviewGit = slices.Clip(append(slices.Clone(isolatedGit), "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false"))

func (store *reviewObjectStore) gitRun(ctx context.Context, objects, stdin string, args ...string) (Result, error) {
	return store.gitRunBounded(ctx, objects, stdin, 0, args...)
}

func (store *reviewObjectStore) gitRunBounded(ctx context.Context, objects, stdin string, stdoutLimit int64, args ...string) (Result, error) {
	argv := append(reviewGit, args...)
	result, err := store.run.Run(ctx, Command{Argv: argv, Env: store.env(objects), Dir: store.metadata, Stdin: stdin, Timeout: store.run.Timeout(), stdoutLimit: stdoutLimit})
	return result, answered(argv, result, err)
}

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

func (store *reviewObjectStore) read(ctx context.Context, oid, kind string) ([]byte, error) {
	var data []byte
	err := store.readEach(ctx, kind, []string{oid}, false, func(_ int, body []byte) error {
		data = body
		return nil
	})
	return data, err
}

func (store *reviewObjectStore) readEach(ctx context.Context, kind string, oids []string, write bool, each func(i int, data []byte) error) error {
	if len(oids) == 0 {
		return nil
	}
	for _, oid := range oids {
		if !store.format.valid(oid) {
			return fmt.Errorf("invalid review %s object ID %q", kind, oid)
		}
	}
	sizes, err := store.sizes(ctx, kind, oids)
	if err != nil {
		return err
	}
	for start := 0; start < len(oids); {
		end, chunkBytes := start, int64(0)
		for end < len(oids) && end-start < reviewChunkObjects && (end == start || sizes[end] <= store.limits.objectBytes-chunkBytes) {
			chunkBytes += sizes[end]
			end++
		}
		bodies, err := store.readChunk(ctx, store.objects, kind, oids[start:end], sizes[start:end], chunkBytes)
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

func (store *reviewObjectStore) readPackedReviewCommits(ctx context.Context, oids []string) error {
	const (
		kind                 = "commit"
		packHeaderBytes      = 12
		maxObjectHeaderBytes = 10
	)
	if len(oids) == 0 {
		return nil
	}
	for _, oid := range oids {
		if !store.format.valid(oid) {
			return fmt.Errorf("invalid review %s object ID %q", kind, oid)
		}
	}
	sizes, err := store.sizes(ctx, kind, oids)
	if err != nil {
		return err
	}
	own := store.own()
	for start := 0; start < len(oids); {
		end, chunkBytes := start, int64(0)
		packLimit := int64(packHeaderBytes + store.format.bytes)
		for end < len(oids) && sizes[end] <= store.limits.objectBytes-chunkBytes {
			size := sizes[end]
			chunkBytes += size
			zlibBound := size + (size >> 12) + (size >> 14) + (size >> 25) + 13
			packLimit += maxObjectHeaderBytes + zlibBound
			end++
		}
		chunk := oids[start:end]
		pack, err := store.gitOKBounded(ctx, store.objects, strings.Join(chunk, "\n")+"\n", packLimit,
			"pack-objects", "--stdout", "--no-reuse-object", "--no-reuse-delta", "--window=0", "--compression=0")
		if errors.Is(err, errCommandStdoutTooLarge) {
			return reviewTooLarge("the review commit pack bytes", packLimit, "bytes")
		}
		if err != nil {
			return fmt.Errorf("pack review %s objects: %w", kind, err)
		}
		if _, err := store.gitOK(ctx, own, string(pack.stdoutBytes), "index-pack", "--stdin"); err != nil {
			return fmt.Errorf("verify review %s objects: %w", kind, err)
		}
		bodies, err := store.readChunk(ctx, own, kind, chunk, sizes[start:end], chunkBytes)
		if err != nil {
			return err
		}
		for i, body := range bodies {
			oid := chunk[i]
			commit, err := parseReviewCommit(store.format, oid, body)
			if err != nil {
				return &reviewObjectError{kind, oid, err}
			}
			store.commits[oid] = commit
			store.verified[oid] = true
		}
		start = end
	}
	return nil
}

func (store *reviewObjectStore) sizes(ctx context.Context, kind string, oids []string) ([]int64, error) {
	lines, stderr, err := store.objectHeaders(ctx, kind, oids)
	if err != nil {
		return nil, err
	}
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
		if size > store.limits.objectBytes {
			return nil, &reviewObjectError{kind, oid, reviewTooLarge(fmt.Sprintf("its %d bytes", size), store.limits.objectBytes, "bytes")}
		}
		if size > store.limits.readBytes-total {
			return nil, reviewTooLarge("the object bytes this read verifies", store.limits.readBytes, "bytes")
		}
		sizes[i] = size
		total += size
	}
	if store.readObjects+len(oids) > store.limits.readObjects {
		return nil, reviewTooLarge("the objects this read verifies", int64(store.limits.readObjects), "objects")
	}
	if total > store.limits.readBytes-store.readBytes {
		return nil, reviewTooLarge("the object bytes this read verifies", store.limits.readBytes, "bytes")
	}
	store.readObjects += len(oids)
	store.readBytes += total
	return sizes, nil
}

func (store *reviewObjectStore) objectHeaders(ctx context.Context, kind string, oids []string) ([]string, string, error) {
	request := strings.Join(oids, "\n") + "\n"
	stream, err := store.streamGit(ctx, store.objects, "cat-file", "--batch-check")
	if err != nil {
		return nil, "", fmt.Errorf("read review %s objects: %w", kind, err)
	}
	if stream != nil {
		lines := make([]string, 0, len(oids))
		err := store.exchange(ctx, stream, request, func(out *bufio.Reader) error {
			for range oids {
				line, err := streamLine(out)
				if err != nil {
					return err
				}
				lines = append(lines, line)
			}
			return nil
		})
		if err != nil {
			return nil, "", fmt.Errorf("read review %s objects: %w", kind, err)
		}
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasSuffix(line, " missing") }) {
			return lines, "", nil
		}
	}
	result, err := store.gitOK(ctx, store.objects, request, "cat-file", "--batch-check")
	if err != nil {
		return nil, "", fmt.Errorf("read review %s objects: %w", kind, err)
	}
	return strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n"), strings.TrimSpace(result.Stderr), nil
}

func catFileBatchOutputLimit(kind string, oids []string, sizes []int64, bodyBytes int64) int64 {
	var number [20]byte
	for i, oid := range oids {
		digits := len(strconv.AppendInt(number[:0], sizes[i], 10))
		bodyBytes += int64(len(oid) + len(kind) + digits + 4)
	}
	return bodyBytes
}

func (store *reviewObjectStore) readChunk(ctx context.Context, objects, kind string, oids []string, sizes []int64, bodyBytes int64) ([][]byte, error) {
	stream, err := store.streamGit(ctx, objects, "cat-file", "--batch")
	if err != nil {
		return nil, fmt.Errorf("read review %s objects: %w", kind, err)
	}
	if stream != nil {
		return store.readStreamedChunk(ctx, stream, kind, oids, sizes)
	}
	stdoutLimit := catFileBatchOutputLimit(kind, oids, sizes, bodyBytes)
	result, err := store.gitOKBounded(ctx, objects, strings.Join(oids, "\n")+"\n", stdoutLimit, "cat-file", "--batch")
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, fmt.Errorf("read review %s objects: %w", kind, reviewTooLarge("the object batch output", stdoutLimit, "bytes"))
	}
	if err != nil {
		return nil, fmt.Errorf("read review %s objects: %w", kind, err)
	}
	out := result.stdoutBytes
	bodies := make([][]byte, len(oids))
	var frame [96]byte // a 64-digit id, a space, "commit", a space and a size's digits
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

func (store *reviewObjectStore) readStreamedChunk(ctx context.Context, stream *streamCommand, kind string, oids []string, sizes []int64) ([][]byte, error) {
	bodies := make([][]byte, len(oids))
	changed := ""
	err := store.exchange(ctx, stream, strings.Join(oids, "\n")+"\n", func(out *bufio.Reader) error {
		for i, oid := range oids {
			header, err := streamLine(out)
			if err != nil {
				return err
			}
			if header != oid+" "+kind+" "+strconv.FormatInt(sizes[i], 10) {
				changed = oid
				return errReviewObjectChanged
			}
			body := make([]byte, sizes[i]+1)
			if _, err := io.ReadFull(out, body); err != nil {
				return err
			}
			if body[sizes[i]] != '\n' {
				changed = oid
				return errReviewObjectChanged
			}
			bodies[i] = body[:sizes[i]]
		}
		return nil
	})
	if changed != "" {
		return nil, &reviewObjectError{kind, changed, fmt.Errorf("changed or became unreadable while it was read: %s", stream.stderr.String())}
	}
	if err != nil {
		return nil, fmt.Errorf("read review %s objects: %w", kind, err)
	}
	return bodies, nil
}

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
	hashes, err := store.hashObjects(ctx, paths, args)
	if err != nil {
		return fmt.Errorf("verify review %s objects: %w", kind, err)
	}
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

func (store *reviewObjectStore) hashObjects(ctx context.Context, paths, args []string) ([]string, error) {
	request := strings.Join(paths, "\n") + "\n"
	stream, err := store.streamGit(ctx, store.own(), args...)
	if err != nil {
		return nil, err
	}
	if stream == nil {
		result, err := store.gitOK(ctx, store.own(), request, args...)
		if err != nil {
			return nil, err
		}
		return strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n"), nil
	}
	hashes := make([]string, 0, len(paths))
	err = store.exchange(ctx, stream, request, func(out *bufio.Reader) error {
		for range paths {
			line, err := streamLine(out)
			if err != nil {
				return err
			}
			hashes = append(hashes, line)
		}
		return nil
	})
	return hashes, err
}
