package repocache

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pjbgf/sha1cd"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/repocache/objectsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// objectProcesses is how many `git cat-file` processes the cache keeps for its object reads; a
// call past them waits for one to come free, within its own deadline. Each costs a process and
// the clone's pack indexes it maps, and starting one per call costs a fork and an exec, which
// gVisor makes slow, on every blob a pod reads.
var objectProcesses = 8

// manifestCopies is how many of the default branch's newest first-parent commits the cache keeps
// a manifest of on its volume: a pod opens one of the newest commits, and listing a large tree
// takes git seconds that the copy saves.
const manifestCopies = 8

// manifestDir is where on its volume the cache keeps those copies, beside the clone and outside
// it, so /tar never streams one: one file <commit>.gz per commit, gzip of the `git ls-tree -r -t -l
// -z --full-tree` output as git printed it.
const manifestDir = ".legion-manifests"

// objectRead, when set, runs for each object a Read reads from git, with its hex id: a test's seam.
// Nil outside tests.
var objectRead func(id string)

// objectService is lattice.objects.v1.Objects over the cache's clone (K1): the default branch's
// commits, trees and blobs, each read from git and hashed as it is read; Read sends an object as
// K1's chunks, and Tree and CommitTree answer only once the object's bytes give its id (sendChunks,
// readOne). A repository name that is not owner/name, or an id that is not 20 bytes, is
// INVALID_ARGUMENT; another repository, and every object the clone does not hold, is NOT_FOUND; an
// object the clone holds as another kind than the call asks for is FAILED_PRECONDITION
// (kindMismatch); and every call is UNAVAILABLE until the cache has a narrowed clone to serve. Its
// calls reach it through authorized, as /tar's do, so a call without the cache's token never gets
// here.
type objectService struct {
	objectsv1.UnimplementedObjectsServer
	c *cache
}

// objectsHandler serves the cache's gRPC calls: the Objects service alone.
func (c *cache) objectsHandler() http.Handler {
	server := grpc.NewServer()
	objectsv1.RegisterObjectsServer(server, &objectService{c: c})
	return server
}

// serving is why the cache does not serve repo now, or nil: a name that is not owner/name as K1
// defines it is INVALID_ARGUMENT (repoName), and another repository NOT_FOUND, both before any
// object is read.
func (s *objectService) serving(repo string) error {
	if !repoName(repo) {
		return status.Errorf(codes.InvalidArgument, "the repository name %q is not owner/name", repo)
	}
	if !strings.EqualFold(repo, s.c.opts.Repo.String()) {
		return status.Errorf(codes.NotFound, "this repository cache holds %s, not %q", s.c.opts.Repo, repo)
	}
	if !s.c.health.Load().Ready {
		return status.Error(codes.Unavailable, "the repository cache has no clone to serve yet")
	}
	return nil
}

// repoName is whether name is `owner/name` as K1 defines it: each part of letters, digits, '-',
// '_' and '.', starting with no '-', and neither "." nor "..". It is wider than GitHub's own rule
// for an owner, so a name GitHub could never give is NOT_FOUND here, as K1's other servers answer
// it, not INVALID_ARGUMENT.
func repoName(name string) bool {
	owner, repo, ok := strings.Cut(name, "/")
	return ok && repoPart(owner) && repoPart(repo)
}

func repoPart(part string) bool {
	if part == "" || part == "." || part == ".." || part[0] == '-' {
		return false
	}
	for _, c := range []byte(part) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// objectHex is raw, an object id as the service carries it, in hex.
func objectHex(raw []byte) (string, error) {
	if len(raw) != 20 {
		return "", status.Errorf(codes.InvalidArgument, "an object id is 20 bytes, not %d", len(raw))
	}
	return hex.EncodeToString(raw), nil
}

// objectHexes is every id of raw in hex, in order.
func objectHexes(raw [][]byte) ([]string, error) {
	ids := make([]string, len(raw))
	for i, id := range raw {
		var err error
		if ids[i], err = objectHex(id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// grpcError is err as a call answers it: a status as it is, a context's end as its code, and any
// other failure, the cache's own, as INTERNAL.
func grpcError(err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// kindMismatch answers a call that asks for an object of kind asked, on an id the clone holds as
// kind found: FAILED_PRECONDITION naming the id and both kinds. It is neither NOT_FOUND, a missing
// id, nor INVALID_ARGUMENT, a malformed request: the request was sound and the object is there, as
// another kind.
func kindMismatch(id, found, asked string) error {
	return status.Errorf(codes.FailedPrecondition, "%s is a %s, not the %s asked for", id, found, asked)
}

// readOne is the object id, of kind want, read whole and checked against its id: a commit or a tree
// the service parses.
func (s *objectService) readOne(ctx context.Context, id, want string) ([]byte, error) {
	var body []byte
	err := s.c.objects.stream(ctx, []string{id}, func(_ int, info objectInfo, read io.Reader) error {
		if !info.found {
			return status.Errorf(codes.NotFound, "%s: %s holds no such object", id, s.c.opts.Repo)
		}
		if info.kind != want {
			return kindMismatch(id, info.kind, want)
		}
		object, err := io.ReadAll(read)
		if err != nil {
			return err
		}
		if err := verifyObject(info.kind, id, object); err != nil {
			return err
		}
		body = object
		return nil
	})
	return body, grpcError(err)
}

func (s *objectService) CommitTree(ctx context.Context, request *objectsv1.CommitTreeRequest) (*objectsv1.CommitTreeResponse, error) {
	if err := s.serving(request.GetRepo()); err != nil {
		return nil, err
	}
	id, err := objectHex(request.GetCommitId())
	if err != nil {
		return nil, err
	}
	body, err := s.readOne(ctx, id, "commit")
	if err != nil {
		return nil, err
	}
	line, _, _ := bytes.Cut(body, []byte("\n"))
	tree, ok := bytes.CutPrefix(line, []byte("tree "))
	raw, err := hex.DecodeString(string(tree))
	if !ok || err != nil || len(raw) != 20 {
		return nil, status.Errorf(codes.Internal, "the commit %s names no tree on its first line", id)
	}
	return &objectsv1.CommitTreeResponse{TreeId: raw}, nil
}

// Tree sends one directory's entries, sizes filled, as K1's TreeChunk messages: the first carries
// the tree's id, entry count and body's length, and each carries entries of at most chunkSize
// bytes, counted as each entry's encoding and the tag and length that frame it in the chunk. The
// tree is read whole and checked against its id before any entry is sent (readOne), so a tree whose
// bytes do not give its id ends the stream with DATA_LOSS naming it and no chunk; a tree with an
// entry that no chunk holds is FAILED_PRECONDITION naming the tree and the entry, also before any
// chunk. A directory's and a gitlink's entry size stays 0.
func (s *objectService) Tree(request *objectsv1.TreeRequest, stream grpc.ServerStreamingServer[objectsv1.TreeChunk]) error {
	if err := s.serving(request.GetRepo()); err != nil {
		return err
	}
	id, err := objectHex(request.GetTreeId())
	if err != nil {
		return err
	}
	ctx := stream.Context()
	body, err := s.readOne(ctx, id, "tree")
	if err != nil {
		return err
	}
	entries, err := parseTree(body)
	if err != nil {
		return status.Errorf(codes.Internal, "the tree %s: %v", id, err)
	}
	var sized []int
	var blobs []string
	for i, entry := range entries {
		if entry.Kind == objectsv1.EntryKind_FILE || entry.Kind == objectsv1.EntryKind_EXEC || entry.Kind == objectsv1.EntryKind_LINK {
			sized, blobs = append(sized, i), append(blobs, hex.EncodeToString(entry.Id))
		}
	}
	infos, err := s.c.objects.infos(ctx, blobs)
	if err != nil {
		return grpcError(err)
	}
	for i, at := range sized {
		if !infos[i].found {
			return status.Errorf(codes.NotFound, "%s, of the tree %s: %s holds no such object", blobs[i], id, s.c.opts.Repo)
		}
		entries[at].Size = uint64(infos[i].size)
	}
	sizes := make([]int, len(entries))
	for i, entry := range entries {
		n := proto.Size(entry)
		n += 1 + protowire.SizeVarint(uint64(n))
		if n > chunkSize {
			return status.Errorf(codes.FailedPrecondition, "tree %s: entry %q (a %d-byte name) is %d bytes on the wire, more than a chunk's %d",
				id, entry.Name[:min(len(entry.Name), 64)], len(entry.Name), n, chunkSize)
		}
		sizes[i] = n
	}
	// The body's length is that of the bytes readOne checked against the id, so it is the tree as
	// git stores it, not the entries encoded again, and a client can cap the entries' bytes with it
	// and start the tree's hash at the first chunk.
	chunk := &objectsv1.TreeChunk{TreeId: request.GetTreeId(), Count: uint64(len(entries)), Size: uint64(len(body))}
	size := proto.Size(chunk)
	for i, entry := range entries {
		if size+sizes[i] > chunkSize && len(chunk.Entries) > 0 {
			if err := stream.Send(chunk); err != nil {
				return err
			}
			chunk, size = &objectsv1.TreeChunk{}, 0
		}
		chunk.Entries = append(chunk.Entries, entry)
		size += sizes[i]
	}
	return stream.Send(chunk)
}

func (s *objectService) Manifest(request *objectsv1.ManifestRequest, stream grpc.ServerStreamingServer[objectsv1.ManifestEntry]) error {
	if err := s.serving(request.GetRepo()); err != nil {
		return err
	}
	id, err := objectHex(request.GetCommitId())
	if err != nil {
		return err
	}
	ctx := stream.Context()
	infos, err := s.c.objects.infos(ctx, []string{id})
	if err != nil {
		return grpcError(err)
	}
	switch {
	case !infos[0].found:
		return status.Errorf(codes.NotFound, "%s: %s holds no such commit", id, s.c.opts.Repo)
	case infos[0].kind != "commit":
		return kindMismatch(id, infos[0].kind, "commit")
	}
	send := func(entry *objectsv1.ManifestEntry) error { return stream.Send(entry) }
	copied, err := os.Open(filepath.Join(s.c.opts.Root, manifestDir, id+".gz"))
	if errors.Is(err, fs.ErrNotExist) {
		return grpcError(s.c.listing(ctx, id, func(listing io.Reader) error { return streamListing(listing, send) }))
	}
	if err != nil {
		return grpcError(err)
	}
	defer func() { _ = copied.Close() }()
	unzipped, err := gzip.NewReader(copied)
	if err != nil {
		return grpcError(fmt.Errorf("the manifest copy of %s: %w", id, err))
	}
	return grpcError(streamListing(unzipped, send))
}

func (s *objectService) Read(request *objectsv1.ReadRequest, stream grpc.ServerStreamingServer[objectsv1.Object]) error {
	if err := s.serving(request.GetRepo()); err != nil {
		return err
	}
	ids, err := objectHexes(request.GetIds())
	if err != nil {
		return err
	}
	return grpcError(s.c.objects.stream(stream.Context(), ids, func(i int, info objectInfo, body io.Reader) error {
		id := ids[i]
		if !info.found {
			return status.Errorf(codes.NotFound, "%s: %s holds no such object", id, s.c.opts.Repo)
		}
		if objectRead != nil {
			objectRead(id)
		}
		served, ok := servedKinds[info.kind]
		if !ok {
			return kindMismatch(id, info.kind, "commit, tree or blob")
		}
		return sendChunks(stream.Send, id, request.GetIds()[i], info.kind, served, info.size, body)
	}))
}

func (s *objectService) Has(ctx context.Context, request *objectsv1.HasRequest) (*objectsv1.HasResponse, error) {
	if err := s.serving(request.GetRepo()); err != nil {
		return nil, err
	}
	ids, err := objectHexes(request.GetIds())
	if err != nil {
		return nil, err
	}
	infos, err := s.c.objects.infos(ctx, ids)
	if err != nil {
		return nil, grpcError(err)
	}
	present := make([]bool, len(infos))
	for i, info := range infos {
		_, served := servedKinds[info.kind]
		present[i] = info.found && served
	}
	return &objectsv1.HasResponse{Present: present}, nil
}

// servedKinds are the kinds of git object the service answers, as git names them: a tag is none, so
// Read of a tag is FAILED_PRECONDITION and Has answers it absent.
var servedKinds = map[string]objectsv1.ObjectKind{
	"commit": objectsv1.ObjectKind_COMMIT, "tree": objectsv1.ObjectKind_TREE, "blob": objectsv1.ObjectKind_BLOB,
}

// verifyObject is DATA_LOSS naming id where body is not the git object id of kind, or nil: git's
// header and then body must give id (checkSum). git hands a loose object's bytes out unchecked, so
// a disk that flipped a bit, or a planted file, reaches a client only through this check.
func verifyObject(kind, id string, body []byte) error {
	h := objectHash(kind, int64(len(body)))
	_, _ = h.Write(body)
	return checkSum(id, h)
}

// verifyStream is DATA_LOSS naming id where the stream of parts does not give id, or nil
// (checkSum).
func verifyStream(id string, parts ...[]byte) error {
	h := sha1cd.New()
	for _, part := range parts {
		_, _ = h.Write(part)
	}
	return checkSum(id, h)
}

// objectHash is the hash of a git object of kind and size with git's header written, so the body's
// bytes go after it as they come.
func objectHash(kind string, size int64) hash.Hash {
	h := sha1cd.New()
	_, _ = fmt.Fprintf(h, "%s %d\x00", kind, size)
	return h
}

// checkSum is DATA_LOSS naming id where h, a sha1cd hash, does not sum to id, or nil: its SHA-1,
// computed with collision detection as git computes it, must be id, and no known collision pattern
// may be met on the way, whatever the digest.
func checkSum(id string, h hash.Hash) error {
	sum, collided := h.(sha1cd.CollisionResistantHash).CollisionResistantSum(nil)
	if collided {
		return status.Errorf(codes.DataLoss, "%s: its bytes hold a known SHA-1 collision pattern", id)
	}
	if got := hex.EncodeToString(sum); got != id {
		return status.Errorf(codes.DataLoss, "%s: its bytes are the object %s", id, got)
	}
	return nil
}

// chunkSize is the most bytes of an object one chunk of Read carries (K1).
const chunkSize = 1 << 20

// sendChunks sends the object id (raw, as the call names it), of git's kind gitKind served as kind
// and of size bytes read from body, as K1's chunks: the first carries id, kind and size, each carries
// at most chunkSize bytes, and an empty object is one chunk with no data. It hashes the bytes as it
// reads them and holds the last chunk back until their sum is id, so no more than two chunks are in
// memory and a corrupt object never reaches a client whole: one of a single chunk sends nothing,
// and the stream ends with DATA_LOSS naming id.
func sendChunks(send func(*objectsv1.Object) error, id string, raw []byte, gitKind string, kind objectsv1.ObjectKind, size int64, body io.Reader) error {
	h := objectHash(gitKind, size)
	held := &objectsv1.Object{Id: raw, Kind: kind, Size: uint64(size)}
	for left, first := size, true; left > 0; first = false {
		data := make([]byte, min(left, chunkSize))
		if _, err := io.ReadFull(body, data); err != nil {
			return fmt.Errorf("read %s from git cat-file: %w", id, err)
		}
		_, _ = h.Write(data)
		left -= int64(len(data))
		if first {
			held.Data = data
			continue
		}
		if err := send(held); err != nil {
			return err
		}
		held = &objectsv1.Object{Data: data}
	}
	if err := checkSum(id, h); err != nil {
		return err
	}
	return send(held)
}

// entryKind is the kind of a tree entry of mode, as git reads a mode (canon_mode): a directory, a
// link, a gitlink, and otherwise a file, executable where its owner may run it.
func entryKind(mode []byte) (objectsv1.EntryKind, error) {
	value, err := strconv.ParseUint(string(mode), 8, 32)
	if err != nil {
		return 0, fmt.Errorf("the mode %q", mode)
	}
	switch value & 0o170000 {
	case 0o040000:
		return objectsv1.EntryKind_DIR, nil
	case 0o120000:
		return objectsv1.EntryKind_LINK, nil
	case 0o160000:
		return objectsv1.EntryKind_GITLINK, nil
	case 0o100000:
		if value&0o100 != 0 {
			return objectsv1.EntryKind_EXEC, nil
		}
		return objectsv1.EntryKind_FILE, nil
	}
	return 0, fmt.Errorf("the mode %q is no kind git stores", mode)
}

// parseTree is a tree object's entries, in its order, each with the mode bytes the tree holds and
// its size left 0: each `<mode> <name>`, a NUL, then the 20 bytes of its id.
func parseTree(body []byte) ([]*objectsv1.TreeEntry, error) {
	var entries []*objectsv1.TreeEntry
	for len(body) > 0 {
		head, rest, ok := bytes.Cut(body, []byte{0})
		mode, name, spaced := bytes.Cut(head, []byte(" "))
		if !ok || !spaced || len(rest) < 20 {
			return nil, fmt.Errorf("an entry ends at byte %d of its tree", len(head))
		}
		kind, err := entryKind(mode)
		if err != nil {
			return nil, err
		}
		entries = append(entries, &objectsv1.TreeEntry{Name: bytes.Clone(name), Kind: kind, Id: bytes.Clone(rest[:20]), Mode: bytes.Clone(mode)})
		body = rest[20:]
	}
	return entries, nil
}

// streamListing sends each entry of listing, `git ls-tree -r -t -l -z --full-tree` output, in its
// order: `<mode> <type> <id> <size>`, a tab and the path, each entry ended by a NUL, the size `-`
// for a tree and a gitlink.
func streamListing(listing io.Reader, send func(*objectsv1.ManifestEntry) error) error {
	records := bufio.NewReaderSize(listing, 256<<10)
	for {
		record, err := records.ReadSlice(0)
		if errors.Is(err, bufio.ErrBufferFull) {
			long := bytes.Clone(record)
			for errors.Is(err, bufio.ErrBufferFull) {
				record, err = records.ReadSlice(0)
				long = append(long, record...)
			}
			record = long
		}
		if errors.Is(err, io.EOF) && len(record) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read a manifest: %w", err)
		}
		entry, err := manifestEntry(record[:len(record)-1])
		if err != nil {
			return err
		}
		if err := send(entry); err != nil {
			return err
		}
	}
}

// manifestEntry is one entry of a listing, its NUL taken off.
func manifestEntry(record []byte) (*objectsv1.ManifestEntry, error) {
	meta, path, ok := bytes.Cut(record, []byte("\t"))
	fields := bytes.Fields(meta)
	if !ok || len(fields) != 4 {
		return nil, fmt.Errorf("a manifest entry reads %q", record)
	}
	kind, err := entryKind(fields[0])
	if err != nil {
		return nil, err
	}
	id := make([]byte, 20)
	if n, err := hex.Decode(id, fields[2]); err != nil || n != 20 {
		return nil, fmt.Errorf("a manifest entry names the id %q", fields[2])
	}
	var size uint64
	if !bytes.Equal(fields[3], []byte("-")) {
		if size, err = strconv.ParseUint(string(fields[3]), 10, 64); err != nil {
			return nil, fmt.Errorf("a manifest entry names the size %q", fields[3])
		}
	}
	return &objectsv1.ManifestEntry{Path: bytes.Clone(path), Kind: kind, Id: id, Size: size}, nil
}

// listing runs `git ls-tree -r -t -l -z --full-tree` of commit on the clone, as a process the cache
// starts and waits for itself (children), and hands its output to consume as it comes: a large
// tree's listing is gigabytes, which no Result holds. A consume that fails ends the process.
func (c *cache) listing(ctx context.Context, commit string, consume func(io.Reader) error) error {
	argv, env := workspace.CacheGitCommand(c.dir, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", commit)
	cmd := exec.Command(c.opts.Git, argv[1:]...)
	cmd.Env, cmd.Dir = env, c.dir
	listing, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	if err := c.children.start(cmd); err != nil {
		return fmt.Errorf("start git ls-tree on %s: %w", c.dir, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	consumed := consume(listing)
	if consumed != nil {
		_ = cmd.Process.Kill()
	}
	_, _ = io.Copy(io.Discard, listing)
	stop()
	waited := c.children.wait(cmd)
	switch {
	case consumed != nil:
		return consumed
	case ctx.Err() != nil:
		return ctx.Err()
	case waited != nil:
		return fmt.Errorf("git ls-tree of %s on %s: %w: %s", commit, c.dir, waited, stderr)
	}
	return nil
}

// keepManifests runs after each refresh, once the cache serves: it copies the manifest of each of
// the default branch's newest manifestCopies first-parent commits that it holds no copy of, and
// removes every other file of manifestDir, a copy a killed process left half written among them.
// Each failure is logged and leaves that commit without a copy, which Manifest then lists afresh.
// A stop of the cache ends the copies and is no failure, so it logs none of its own (endedByStop);
// one that fails for another cause while the stop is under way still logs.
func (c *cache) keepManifests(ctx context.Context) {
	if !c.health.Load().Ready {
		return
	}
	newest, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "rev-list", "--first-parent", "--max-count="+strconv.Itoa(manifestCopies), "HEAD")
	if err != nil {
		if !endedByStop(ctx, err) {
			c.opts.Log("list the commits to keep manifests of: " + oneLine(err))
		}
		return
	}
	commits := strings.Fields(newest.Stdout)
	dir := filepath.Join(c.opts.Root, manifestDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.opts.Log("make " + dir + ": " + oneLine(err))
		return
	}
	held := map[string]bool{}
	for _, commit := range commits {
		held[commit+".gz"] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.opts.Log("read " + dir + ": " + oneLine(err))
		return
	}
	present := map[string]bool{}
	for _, entry := range entries {
		if held[entry.Name()] {
			present[entry.Name()] = true
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			c.opts.Log("remove the manifest copy " + entry.Name() + ": " + oneLine(err))
		}
	}
	for _, commit := range commits {
		if present[commit+".gz"] {
			continue
		}
		if err := c.copyManifest(ctx, dir, commit); err != nil {
			if endedByStop(ctx, err) {
				return
			}
			c.opts.Log("copy the manifest of " + commit + ": " + oneLine(err))
		}
	}
}

// endedByStop is whether err is the cache's own stop rather than a failure of its own: the
// cancellation itself, or the end of a command the cancel killed, which the runner answers as the
// signal that ended it (procgroup.Ended), never as the context's error. A signal counts only
// while the context has ended, so a command another signal ended is logged.
func endedByStop(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || ctx.Err() != nil && procgroup.Ended(err).Signal != ""
}

// copyManifest writes the manifest of commit into dir as <commit>.gz, through a temporary file it
// renames into place once whole, so a reader finds a whole copy or none.
func (c *cache) copyManifest(ctx context.Context, dir, commit string) error {
	temp, err := os.CreateTemp(dir, ".tmp-"+commit+"-")
	if err != nil {
		return err
	}
	written := false
	defer func() {
		if !written {
			_ = temp.Close()
			_ = os.Remove(temp.Name())
		}
	}()
	zipped, err := gzip.NewWriterLevel(temp, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if err := c.listing(ctx, commit, func(listing io.Reader) error { _, err := io.Copy(zipped, listing); return err }); err != nil {
		return err
	}
	if err := zipped.Close(); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	written = true
	if err := os.Rename(temp.Name(), filepath.Join(dir, commit+".gz")); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return nil
}

// children are the processes the cache starts outside its runner and waits for itself, its
// object reads' git, by process id. As its container's PID 1 the cache reaps every orphan
// (reapOrphans), and these are its children, not orphans: one reaped there would leave its wait
// an error and its process id free for another process while the cache still signals it.
type children struct {
	mu   sync.Mutex
	pids map[int]bool
}

// start starts cmd and holds its process id, both under the lock the reaper reads them under, so
// the reaper never sees the process before it is held.
func (c *children) start(cmd *exec.Cmd) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	c.pids[cmd.Process.Pid] = true
	return nil
}

// wait waits for cmd, then lets its process id go.
func (c *children) wait(cmd *exec.Cmd) error {
	err := cmd.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pids, cmd.Process.Pid)
	return err
}

// stderrTail keeps the last stderrBytes a process wrote to its standard error, which its failure
// names.
type stderrTail struct {
	mu   sync.Mutex
	tail []byte
}

const stderrBytes = 4 << 10

func (s *stderrTail) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tail = append(s.tail, p...)
	if over := len(s.tail) - stderrBytes; over > 0 {
		s.tail = s.tail[over:]
	}
	return len(p), nil
}

func (s *stderrTail) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(string(s.tail))
}

// catFiles is the cache's pool of `git cat-file --batch-command --buffer` processes on its clone,
// at most cap(slots) of them, each kept running between calls (idle). A process started before the
// last refresh (generation) is ended rather than used again: a fetch or a repack changes the
// clone's packs, and the processes' maps of the old ones would hold their disk room.
type catFiles struct {
	git, dir   string
	children   *children
	idle       chan *catFile
	slots      chan struct{}
	generation atomic.Uint64
	mu         sync.Mutex
	closed     bool
}

// newCatFiles is a pool of at most n processes of git on dir.
func newCatFiles(git, dir string, n int, own *children) *catFiles {
	return &catFiles{git: git, dir: dir, children: own, idle: make(chan *catFile, n), slots: make(chan struct{}, n)}
}

// catFile is one process of the pool, read through out, written through in; generation is the
// pool's when it started.
type catFile struct {
	cmd        *exec.Cmd
	in         io.WriteCloser
	out        *bufio.Reader
	stderr     *stderrTail
	generation uint64
}

// objectInfo is what git answered of one object: its kind and size, or found false.
type objectInfo struct {
	kind  string
	size  int64
	found bool
}

// acquire is a process of the pool's current generation: an idle one, or one started while the
// pool holds fewer than its bound, or else the next one to come free, until ctx ends.
func (f *catFiles) acquire(ctx context.Context) (*catFile, error) {
	for {
		f.mu.Lock()
		closed := f.closed
		f.mu.Unlock()
		if closed {
			return nil, status.Error(codes.Unavailable, "the repository cache is stopping")
		}
		select {
		case p := <-f.idle:
			if p.generation == f.generation.Load() {
				return p, nil
			}
			f.discard(p)
			continue
		default:
		}
		select {
		case p := <-f.idle:
			if p.generation == f.generation.Load() {
				return p, nil
			}
			f.discard(p)
		case f.slots <- struct{}{}:
			p, err := f.start()
			if err != nil {
				<-f.slots
				return nil, err
			}
			return p, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// start starts a process on the clone.
func (f *catFiles) start() (*catFile, error) {
	generation := f.generation.Load()
	argv, env := workspace.CacheGitCommand(f.dir, "cat-file", "--batch-command", "--buffer")
	cmd := exec.Command(f.git, argv[1:]...)
	cmd.Env, cmd.Dir = env, f.dir
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	if err := f.children.start(cmd); err != nil {
		return nil, fmt.Errorf("start git cat-file on %s: %w", f.dir, err)
	}
	return &catFile{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 64<<10), stderr: stderr, generation: generation}, nil
}

// release gives p back to the pool once a call has read every answer it asked for; a process of an
// older generation, or one the pool no longer keeps, is ended instead.
func (f *catFiles) release(p *catFile) {
	f.mu.Lock()
	keep := !f.closed && p.generation == f.generation.Load()
	if keep {
		f.idle <- p
	}
	f.mu.Unlock()
	if !keep {
		f.discard(p)
	}
}

// discard ends p and frees its slot: a process whose answers a call did not read whole, which a
// later call would read as its own, and one the pool no longer keeps.
func (f *catFiles) discard(p *catFile) {
	_ = p.cmd.Process.Kill()
	_ = f.children.wait(p.cmd)
	<-f.slots
}

// renew ends every idle process: the clone's packs changed, and a process started before reads
// them through maps of the packs it found.
func (f *catFiles) renew() {
	f.generation.Add(1)
	f.drain()
}

// close ends every idle process and every busy one as it comes back.
func (f *catFiles) close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.drain()
}

func (f *catFiles) drain() {
	for {
		select {
		case p := <-f.idle:
			f.discard(p)
		default:
			return
		}
	}
}

// ask writes verb for each of ids, then a flush, in a goroutine of its own, and answers a wait for
// that write's end and its error: git answers a batch at its flush, and its answers fill the pipe
// before it reads the whole batch, so the writing and the reading run at once.
func (p *catFile) ask(verb string, ids []string) (wait func() error) {
	written := make(chan error, 1)
	go func() {
		w := bufio.NewWriterSize(p.in, 64<<10)
		for _, id := range ids {
			_, _ = w.WriteString(verb)
			_ = w.WriteByte(' ')
			_, _ = w.WriteString(id)
			_ = w.WriteByte('\n')
		}
		_, _ = w.WriteString("flush\n")
		written <- w.Flush()
	}()
	return func() error { return <-written }
}

// header is git's answer's first line for id: its kind and size, or found false.
func (p *catFile) header(id string) (objectInfo, error) {
	line, err := p.out.ReadString('\n')
	if err != nil {
		return objectInfo{}, fmt.Errorf("git cat-file stopped answering: %w: %s", err, p.stderr)
	}
	line = strings.TrimSuffix(line, "\n")
	if line == id+" missing" {
		return objectInfo{}, nil
	}
	fields := strings.Fields(line)
	if len(fields) != 3 || fields[0] != id {
		return objectInfo{}, fmt.Errorf("git cat-file answered %q for %s", line, id)
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return objectInfo{}, fmt.Errorf("git cat-file answered %q for %s", line, id)
	}
	return objectInfo{kind: fields[1], size: size, found: true}, nil
}

// infos is git's kind and size of each of ids, in order.
func (f *catFiles) infos(ctx context.Context, ids []string) ([]objectInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	p, err := f.acquire(ctx)
	if err != nil {
		return nil, err
	}
	written := p.ask("info", ids)
	infos := make([]objectInfo, len(ids))
	for i, id := range ids {
		if infos[i], err = p.header(id); err != nil {
			f.discard(p)
			_ = written() // the killed process's broken pipe
			return nil, err
		}
	}
	if err := written(); err != nil {
		f.discard(p)
		return nil, err
	}
	f.release(p)
	return infos, nil
}

// stream reads each of ids from git, in order, and hands each to each as it comes: its place, git's
// kind and size of it (found false where git holds none), and its bytes as a reader of exactly that
// size, which each reads to its end. An each that fails, or that leaves bytes unread, ends the read.
func (f *catFiles) stream(ctx context.Context, ids []string, each func(i int, info objectInfo, body io.Reader) error) error {
	if len(ids) == 0 {
		return nil
	}
	p, err := f.acquire(ctx)
	if err != nil {
		return err
	}
	written := p.ask("contents", ids)
	fail := func(err error) error {
		f.discard(p)
		_ = written() // the killed process's broken pipe
		return err
	}
	for i, id := range ids {
		info, err := p.header(id)
		if err != nil {
			return fail(err)
		}
		body := &io.LimitedReader{R: p.out, N: info.size}
		if err := each(i, info, body); err != nil {
			return fail(err)
		}
		if info.found {
			if body.N != 0 {
				return fail(fmt.Errorf("the read of %s left %d of its %d bytes unread", id, body.N, info.size))
			}
			if end, err := p.out.ReadByte(); err != nil || end != '\n' {
				return fail(fmt.Errorf("git cat-file ended %s without its newline: %v: %s", id, err, p.stderr))
			}
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
	}
	if err := written(); err != nil {
		f.discard(p)
		return err
	}
	f.release(p)
	return nil
}
