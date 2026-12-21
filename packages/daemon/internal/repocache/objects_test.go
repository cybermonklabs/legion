package repocache

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/repocache/objectsv1"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// bearerToken is a gRPC call's credential: the metadata `authorization: Bearer <token>`, sent only
// over TLS.
type bearerToken string

func (b bearerToken) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(b)}, nil
}

func (bearerToken) RequireTransportSecurity() bool { return true }

// objects is a client of c's Objects service over TLS with the cache's CA, presenting bearer on
// every call, or no credential when bearer is empty.
func (c *running) objects(t *testing.T, bearer string) objectsv1.ObjectsClient {
	t.Helper()
	options := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: c.ca, MinVersion: tls.VersionTLS12}))}
	if bearer != "" {
		options = append(options, grpc.WithPerRPCCredentials(bearerToken(bearer)))
	}
	conn, err := grpc.NewClient(strings.TrimPrefix(c.url, "https://"), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return objectsv1.NewObjectsClient(conn)
}

// rawID is a hex object id as the service's bytes.
func rawID(t *testing.T, id string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != 20 {
		t.Fatalf("%q is no git object id: %v", id, err)
	}
	return raw
}

// out is a fixture git command's standard output in dir, untrimmed: an object's raw bytes.
func out(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir()).Out(dir, append([]string{"git"}, args...)...)
}

// pushTree pushes one commit onto the remote's main whose tree shape makes and stages in a clone's
// work tree, and returns its id.
func pushTree(t *testing.T, remote, message string, shape func(work string)) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	git(t, filepath.Dir(work), "clone", "--quiet", remote, work)
	shape(work)
	git(t, work, "commit", "--quiet", "-m", message)
	git(t, work, "push", "--quiet", "origin", "HEAD:main")
	return git(t, work, "rev-parse", "HEAD")
}

// writeFiles writes each file of files, by its slash-separated path under dir, with its mode.
func writeFiles(t *testing.T, dir string, files map[string]os.FileMode) {
	t.Helper()
	for name, mode := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("bytes of "+name+"\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// layeredTree shapes and stages a work tree with every kind of entry a manifest names: files at the
// root and three directories down, an empty file, an executable, a symbolic link, and a gitlink,
// which is staged after the rest since `git add --all` drops an index entry whose path the work
// tree lacks.
func layeredTree(t *testing.T) func(work string) {
	return func(work string) {
		writeFiles(t, work, map[string]os.FileMode{
			"README.md": 0o644, "bin/run.sh": 0o755, "deep/a/b/c.txt": 0o644, "deep/a/d.txt": 0o644, "z.txt": 0o644,
		})
		if err := os.WriteFile(filepath.Join(work, "empty"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("README.md", filepath.Join(work, "link")); err != nil {
			t.Fatal(err)
		}
		git(t, work, "add", "--all")
		git(t, work, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("ab", 20)+",vendor/lib")
	}
}

// lsTree is what `git ls-tree -r -t -l -z --full-tree` prints for commit in the bare repository at
// dir, as manifest entries, parsed here and not by the cache.
func lsTree(t *testing.T, dir, commit string) []*objectsv1.ManifestEntry {
	t.Helper()
	listing := out(t, dir, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", commit)
	kinds := map[string]objectsv1.EntryKind{
		"100644": objectsv1.EntryKind_FILE, "100755": objectsv1.EntryKind_EXEC, "120000": objectsv1.EntryKind_LINK,
		"040000": objectsv1.EntryKind_DIR, "160000": objectsv1.EntryKind_GITLINK,
	}
	var entries []*objectsv1.ManifestEntry
	for _, record := range strings.Split(strings.TrimSuffix(listing, "\x00"), "\x00") {
		meta, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			t.Fatalf("ls-tree printed %q", record)
		}
		kind, known := kinds[fields[0]]
		if !known {
			t.Fatalf("ls-tree printed the mode %s", fields[0])
		}
		var size uint64
		if fields[3] != "-" {
			n, err := strconv.ParseUint(fields[3], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			size = n
		}
		entries = append(entries, &objectsv1.ManifestEntry{Path: []byte(path), Kind: kind, Id: rawID(t, fields[2]), Size: size})
	}
	return entries
}

// manifest is every entry the cache's Manifest streams for commit.
func manifest(t *testing.T, client objectsv1.ObjectsClient, commit string) []*objectsv1.ManifestEntry {
	t.Helper()
	stream, err := client.Manifest(testwait.Context(t), &objectsv1.ManifestRequest{Repo: "acme/widgets", CommitId: rawID(t, commit)})
	if err != nil {
		t.Fatal(err)
	}
	var entries []*objectsv1.ManifestEntry
	for {
		entry, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return entries
		}
		if err != nil {
			t.Fatalf("Manifest of %s: %v", commit, err)
		}
		entries = append(entries, entry)
	}
}

// sameEntries is whether a and b list the same entries in the same order, and the first that
// differs.
func sameEntries(a, b []*objectsv1.ManifestEntry) (bool, string) {
	for i := range max(len(a), len(b)) {
		if i >= len(a) || i >= len(b) {
			return false, "the lengths " + strconv.Itoa(len(a)) + " and " + strconv.Itoa(len(b))
		}
		x, y := a[i], b[i]
		if !bytes.Equal(x.Path, y.Path) || x.Kind != y.Kind || !bytes.Equal(x.Id, y.Id) || x.Size != y.Size {
			return false, "entry " + strconv.Itoa(i) + ": " + x.String() + " against " + y.String()
		}
	}
	return true, ""
}

// The manifest of a commit is what `git ls-tree -r -t -l -z --full-tree` prints for it, entry for
// entry and in its order: each tree before its contents, a file's and a link's size, 0 for a
// directory and a gitlink. It holds for a commit among the last 8 of the default branch, which the
// cache serves from its gzip copy on its volume, and for an older one, which it lists afresh; the
// cache keeps exactly those 8. Control: the copy of the newest commit replaced with an older
// commit's listing makes the manifest differ from git's.
func TestManifestEqualsLsTree(t *testing.T) {
	remote := newRemote(t)
	layered := pushTree(t, remote, "layered", layeredTree(t))
	var head string
	for i := range 9 {
		head = advance(t, remote, "later-"+strconv.Itoa(i))
	}
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	last8 := strings.Fields(git(t, remote, "rev-list", "--first-parent", "--max-count=8", "main"))
	if len(last8) != 8 || last8[0] != head || slices.Contains(last8, layered) {
		t.Fatalf("the remote's last 8 commits are %q, want 8 from %s without %s", last8, head, layered)
	}
	copies := filepath.Join(c.opts.Root, manifestDir)
	var held []string
	if !testwait.Holds(testTimeout, testwait.Poll, func() bool {
		entries, _ := os.ReadDir(copies)
		held = held[:0]
		for _, entry := range entries {
			held = append(held, strings.TrimSuffix(entry.Name(), ".gz"))
		}
		return slices.Equal(slices.Sorted(slices.Values(held)), slices.Sorted(slices.Values(last8)))
	}) {
		t.Fatalf("the cache keeps manifests of %q, want the last 8 commits %q", held, last8)
	}

	client := c.objects(t, c.bearer(t))
	for _, commit := range []string{head, layered} {
		want := lsTree(t, remote, commit)
		if len(want) == 0 {
			t.Fatalf("UNKNOWN: git listed no entry of %s", commit)
		}
		if same, first := sameEntries(manifest(t, client, commit), want); !same {
			t.Errorf("the manifest of %s differs from git ls-tree at %s", commit, first)
		}
	}
	kinds := map[objectsv1.EntryKind]bool{}
	for _, entry := range lsTree(t, remote, layered) {
		kinds[entry.Kind] = true
	}
	if len(kinds) != 5 {
		t.Fatalf("the fixture's tree holds the kinds %v, want all five", kinds)
	}

	older := out(t, remote, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", layered)
	var planted bytes.Buffer
	zipped := gzip.NewWriter(&planted)
	if _, err := zipped.Write([]byte(older)); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copies, head+".gz"), planted.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if same, _ := sameEntries(manifest(t, client, head), lsTree(t, remote, head)); same {
		t.Error("control: the manifest of the newest commit still equals git's with its copy replaced by an older commit's listing; the comparison or the copy is not read")
	}
}

// A cache stopped while it copies manifests ends the copies and logs none of them as failed, so no
// line of a cache's stop names a commit: the stop is the cache's own, not a failure of the copy.
// The stop comes as the cache lists the commits to copy (the runner's rev-list, which runs on),
// so each copy after it starts with the cache's context already ended. A copy that fails for a
// cause of its own, its listing's git missing, is still logged, naming its commit, whether the
// cache runs on (the control: the log check can fire) or is stopped: only the stop's own error is
// no failure.
func TestAStoppedCacheLogsNoManifestCopyAsFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		stop, missingGit bool
		logged           bool
	}{
		{"stopped while it lists the commits", true, false, false},
		{"a copy whose git is missing, the cache running", false, true, true},
		{"a copy whose git is missing, the cache stopped", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			remote := newRemote(t)
			head := advance(t, remote, "later")
			run := newTestRunner(t, remote)
			opts := testOptions(t, run)
			listed, stopped := make(chan struct{}), make(chan struct{})
			run.instead("--max-count="+strconv.Itoa(manifestCopies), func(ctx context.Context, command workspace.Command) (workspace.Result, error) {
				result, err := run.runner.Run(context.WithoutCancel(ctx), command)
				close(listed)
				<-stopped
				return result, err
			})
			if tc.missingGit {
				opts.Git = filepath.Join(t.TempDir(), "no-git")
			}
			c := start(t, opts)
			testwait.Receive(t, "the cache to list the commits to keep manifests of", listed)
			if tc.stop {
				c.cancel()
			}
			close(stopped)
			var copies []string
			if !testwait.Holds(testTimeout, testwait.Poll, func() bool {
				copies = copies[:0]
				for _, line := range c.log.all() {
					if strings.HasPrefix(line, "copy the manifest of ") {
						copies = append(copies, line)
					}
				}
				if !tc.stop {
					return len(copies) > 0
				}
				select {
				case err := <-c.done:
					c.done <- err
					return true
				default:
					return false
				}
			}) {
				t.Fatalf("the cache never ended its copies: log %q", c.log.all())
			}
			if tc.logged != (len(copies) > 0) || tc.logged && !strings.Contains(copies[0], head) {
				t.Errorf("the cache logged the copies %q, want %v of them, each naming its commit (the newest is %s)", copies, tc.logged, head)
			}
		})
	}
}

// A stop that kills the commit listing itself logs nothing: the runner answers a command a cancel
// killed as the signal that ended it, not as the context's error, so the cache tells a stop from
// a failure by its context (endedByStop). The listing here runs under the cache's own context and
// takes long enough for the stop to reach it. The control is the same listing failing for a cause
// of its own while the cache runs on: that is logged, naming the step.
func TestAStopThatKillsTheCommitListingLogsNothing(t *testing.T) {
	t.Parallel()
	const line = "list the commits to keep manifests of: "
	for _, tc := range []struct {
		name   string
		stop   bool
		logged bool
	}{
		{"a stop that kills the listing", true, false},
		{"a listing that fails while the cache runs", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			remote := newRemote(t)
			advance(t, remote, "later")
			run := newTestRunner(t, remote)
			listing := make(chan struct{})
			run.instead("--max-count="+strconv.Itoa(manifestCopies), func(ctx context.Context, command workspace.Command) (workspace.Result, error) {
				close(listing)
				if !tc.stop {
					return workspace.Result{}, errors.New("the repository is gone")
				}
				// A real git the cache's own cancel kills, as its rev-list is killed: it reads a
				// standard input that stays open for the context's life, so the cancel ends it
				// and the run answers the signal, never the context's error.
				git, err := exec.LookPath("git")
				if err != nil {
					return workspace.Result{}, err
				}
				killed := exec.CommandContext(ctx, git, "hash-object", "--stdin")
				killed.Stdin = blockingReader{ctx.Done()}
				return workspace.Result{}, killed.Run()
			})
			c := start(t, testOptions(t, run))
			testwait.Receive(t, "the cache to list the commits to keep manifests of", listing)
			if tc.stop {
				c.cancel()
			}
			var logged []string
			if !testwait.Holds(testTimeout, testwait.Poll, func() bool {
				logged = logged[:0]
				for _, entry := range c.log.all() {
					if strings.HasPrefix(entry, line) {
						logged = append(logged, entry)
					}
				}
				if !tc.stop {
					return len(logged) > 0
				}
				select {
				case err := <-c.done:
					c.done <- err
					return true
				default:
					return false
				}
			}) {
				t.Fatalf("the cache never ended its listing: log %q", c.log.all())
			}
			if tc.logged != (len(logged) > 0) {
				t.Errorf("the cache logged %q, want %v line of %q", logged, tc.logged, line)
			}
		})
	}
}

// blockingReader reads nothing until done closes, and then ends: a command's standard input that
// holds it open for as long as its context lives.
type blockingReader struct{ done <-chan struct{} }

func (r blockingReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}

// The runner answers a command a cancel killed as the signal that ended it, never as the
// context's error: the fact endedByStop is written for, which no test of the cache's log can show
// by itself.
func TestAKilledCommandAnswersItsSignalNotTheContextsError(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	killed := exec.CommandContext(ctx, git, "hash-object", "--stdin")
	killed.Stdin = blockingReader{ctx.Done()}
	if err := killed.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	err = killed.Wait()
	switch {
	case err == nil:
		t.Fatal("the killed git answered no error")
	case errors.Is(err, context.Canceled):
		t.Errorf("the killed git answered the context's error (%v): endedByStop would need none of its signal arm", err)
	case procgroup.Ended(err).Signal == "":
		t.Errorf("the killed git answered %v, which names no signal: endedByStop cannot tell this stop from a failure", err)
	}
	if !endedByStop(ctx, err) {
		t.Errorf("endedByStop of the killed git's %v is false, want the cache to read it as its own stop", err)
	}
	if endedByStop(t.Context(), err) {
		t.Errorf("endedByStop of the same error under a live context is true, want a failure to be logged")
	}
}

// readObject is one object as a client takes it from Read: its id, kind and size from its first
// chunk, its bytes gathered over its chunks, and each chunk's data size.
type readObject struct {
	id     string
	kind   objectsv1.ObjectKind
	size   uint64
	body   []byte
	chunks []int
}

// chunkedRead is what a client took from one Read stream: each object whole and verified, the
// object whose chunks the stream ended within (nil if none), and what ended the stream (nil at
// its end).
type chunkedRead struct {
	objects []readObject
	partial *readObject
	err     error
}

// gitKinds is git's name of each kind the service sends.
var gitKinds = map[objectsv1.ObjectKind]string{
	objectsv1.ObjectKind_COMMIT: "commit", objectsv1.ObjectKind_TREE: "tree", objectsv1.ObjectKind_BLOB: "blob",
}

// readChunked reads a Read stream as K1 requires of a client: each object's chunks are gathered up
// to the size its first chunk names, and its id is checked over all of them, git's header first,
// before the object is taken. A chunk out of shape, or an object whose bytes do not give its id,
// fails the test.
func readChunked(t *testing.T, stream grpc.ServerStreamingClient[objectsv1.Object]) chunkedRead {
	t.Helper()
	var read chunkedRead
	var current *readObject
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			if current != nil {
				t.Errorf("the stream ended within %s, after %d of its %d bytes", current.id, len(current.body), current.size)
			}
			return read
		}
		if err != nil {
			read.partial, read.err = current, err
			return read
		}
		if current == nil {
			if len(chunk.Id) != 20 || gitKinds[chunk.Kind] == "" {
				t.Fatalf("an object's first chunk carries the id %x and the kind %s", chunk.Id, chunk.Kind)
			}
			current = &readObject{id: hex.EncodeToString(chunk.Id), kind: chunk.Kind, size: chunk.Size}
		} else if len(chunk.Id) != 0 || chunk.Kind != objectsv1.ObjectKind_OBJECT_KIND_UNSPECIFIED || chunk.Size != 0 {
			t.Fatalf("a later chunk of %s carries an id, a kind or a size: %v", current.id, chunk)
		}
		if len(chunk.Data) > 1<<20 {
			t.Fatalf("a chunk of %s carries %d bytes, over 1 MiB", current.id, len(chunk.Data))
		}
		current.body = append(current.body, chunk.Data...)
		current.chunks = append(current.chunks, len(chunk.Data))
		if uint64(len(current.body)) > current.size {
			t.Fatalf("the chunks of %s carry %d bytes, over its size %d", current.id, len(current.body), current.size)
		}
		if uint64(len(current.body)) < current.size {
			continue
		}
		sum := sha1.Sum(append([]byte(gitKinds[current.kind]+" "+strconv.FormatUint(current.size, 10)+"\x00"), current.body...))
		if hex.EncodeToString(sum[:]) != current.id {
			t.Fatalf("the client refuses %s: its chunks give %x", current.id, sum)
		}
		read.objects = append(read.objects, *current)
		current = nil
	}
}

// Read streams each object asked for, in the order asked, as K1's chunks: one chunk for an object
// of at most 1 MiB, the empty blob as one chunk with no data, each with its kind and its bytes
// exactly as git holds them, which the client verifies. An object whose bytes do not give its id
// sends nothing: the stream ends with DATA_LOSS naming it. Control: git itself hands out the bad
// object's bytes, so it is the cache that refuses them.
func TestReadReturnsVerifiedBytes(t *testing.T) {
	remote := newRemote(t)
	head := pushTree(t, remote, "layered", layeredTree(t))
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	tree := git(t, remote, "rev-parse", head+"^{tree}")
	blob := git(t, remote, "rev-parse", head+":deep/a/b/c.txt")
	empty := git(t, remote, "rev-parse", head+":empty")
	want := []struct {
		id   string
		kind objectsv1.ObjectKind
		body string
	}{
		{blob, objectsv1.ObjectKind_BLOB, out(t, remote, "cat-file", "blob", blob)},
		{empty, objectsv1.ObjectKind_BLOB, ""},
		{tree, objectsv1.ObjectKind_TREE, out(t, remote, "cat-file", "tree", tree)},
		{head, objectsv1.ObjectKind_COMMIT, out(t, remote, "cat-file", "commit", head)},
	}
	ids := make([][]byte, 0, len(want))
	for _, w := range want {
		ids = append(ids, rawID(t, w.id))
	}
	client := c.objects(t, c.bearer(t))
	stream, err := client.Read(testwait.Context(t), &objectsv1.ReadRequest{Repo: "acme/widgets", Ids: ids})
	if err != nil {
		t.Fatal(err)
	}
	read := readChunked(t, stream)
	if read.err != nil || len(read.objects) != len(want) {
		t.Fatalf("Read answered %d objects and %v, want %d and its end", len(read.objects), read.err, len(want))
	}
	for i, w := range want {
		got := read.objects[i]
		if got.id != w.id || got.kind != w.kind || string(got.body) != w.body || len(got.chunks) != 1 {
			t.Errorf("object %d is %s %s of %d bytes in %d chunks, want %s %s of %d bytes as git holds it, in one chunk", i, got.id, got.kind, len(got.body), len(got.chunks), w.id, w.kind, len(w.body))
		}
	}

	bad := plantLooseObject(t, c.dir(), "blob", []byte("these bytes are not the object's\n"))
	if got := out(t, c.dir(), "cat-file", "blob", bad); got != "these bytes are not the object's\n" {
		t.Fatalf("control: git hands out %q for the planted object, want its bytes, so a refusal would be the cache's", got)
	}
	stream, err = client.Read(testwait.Context(t), &objectsv1.ReadRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, blob), rawID(t, bad), rawID(t, head)}})
	if err != nil {
		t.Fatal(err)
	}
	read = readChunked(t, stream)
	if len(read.objects) != 1 || read.objects[0].id != blob || read.partial != nil || status.Code(read.err) != codes.DataLoss || !strings.Contains(read.err.Error(), bad) {
		t.Fatalf("Read of a good object, then a bad one, answered %d objects, a partial %v and %v; want the good object, no chunk of %s, and DATA_LOSS naming it", len(read.objects), read.partial, read.err, bad)
	}
}

// largeBlob is size random bytes: no prefix of it repeats, so a chunk out of place would change
// the bytes a client gathers.
func largeBlob(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

// A blob of 2.5 MiB comes over Read as three chunks of 1 MiB, 1 MiB and 0.5 MiB, the first alone
// carrying its id, kind and size, and the client that gathers and verifies them holds git's exact
// bytes. Control: git's own bytes of the blob are what the client compares with, and a server that
// sent the blob in one message would answer one chunk.
func TestReadStreamsALargeBlobInChunks(t *testing.T) {
	remote := newRemote(t)
	data := largeBlob(t, 5<<19)
	head := pushTree(t, remote, "large", func(work string) {
		if err := os.WriteFile(filepath.Join(work, "large.bin"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, work, "add", "--all")
	})
	blob := git(t, remote, "rev-parse", head+":large.bin")
	if held := out(t, remote, "cat-file", "blob", blob); held != string(data) {
		t.Fatalf("control: git holds %d bytes of the blob, want the %d written", len(held), len(data))
	}
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	stream, err := c.objects(t, c.bearer(t)).Read(testwait.Context(t), &objectsv1.ReadRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, blob), rawID(t, head)}})
	if err != nil {
		t.Fatal(err)
	}
	read := readChunked(t, stream)
	if read.err != nil || len(read.objects) != 2 {
		t.Fatalf("Read answered %d objects and %v, want the blob, the commit and the stream's end", len(read.objects), read.err)
	}
	got := read.objects[0]
	if got.id != blob || got.kind != objectsv1.ObjectKind_BLOB || got.size != uint64(len(data)) || !bytes.Equal(got.body, data) {
		t.Errorf("the blob came as %s %s of size %d with %d bytes, want %s, a blob of git's %d bytes", got.id, got.kind, got.size, len(got.body), blob, len(data))
	}
	if want := []int{1 << 20, 1 << 20, 1 << 19}; !slices.Equal(got.chunks, want) {
		t.Errorf("the blob came in chunks of %v bytes, want %v", got.chunks, want)
	}
	if read.objects[1].id != head || len(read.objects[1].chunks) != 1 {
		t.Errorf("the object after the blob came as %s in %d chunks, want the commit %s in one", read.objects[1].id, len(read.objects[1].chunks), head)
	}
}

// A corrupt object larger than one chunk never reaches a client whole: the cache sends its chunks
// as it hashes them but holds the last back, and ends the stream with DATA_LOSS naming the object
// once the bytes do not give its id, so the client holds fewer bytes than the object's size and
// takes none of them. Control: git hands out all of its bytes.
func TestReadNeverSendsACorruptObjectWhole(t *testing.T) {
	remote := newRemote(t)
	head := git(t, remote, "rev-parse", "main")
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	data := largeBlob(t, 5<<19)
	bad := plantLooseObject(t, c.dir(), "blob", data)
	if got := out(t, c.dir(), "cat-file", "blob", bad); got != string(data) {
		t.Fatalf("control: git hands out %d bytes of the planted object, want all %d, so a refusal would be the cache's", len(got), len(data))
	}
	stream, err := c.objects(t, c.bearer(t)).Read(testwait.Context(t), &objectsv1.ReadRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, head), rawID(t, bad), rawID(t, head)}})
	if err != nil {
		t.Fatal(err)
	}
	read := readChunked(t, stream)
	if len(read.objects) != 1 || read.objects[0].id != head {
		t.Fatalf("Read took %d whole objects before the bad one, want the commit %s alone", len(read.objects), head)
	}
	if status.Code(read.err) != codes.DataLoss || !strings.Contains(read.err.Error(), bad) {
		t.Fatalf("Read of the corrupt object ended with %v, want DATA_LOSS naming %s", read.err, bad)
	}
	if read.partial == nil || read.partial.id != bad || uint64(len(read.partial.body)) >= read.partial.size || !slices.Equal(read.partial.chunks, []int{1 << 20, 1 << 20}) {
		t.Fatalf("the client holds %+v of the corrupt object, want its first two chunks of 1 MiB and not its last", read.partial)
	}
}

// plantLooseObject writes body as a loose object of kind under a random id in the bare repository
// at dir, so its bytes do not give its id, and answers the id.
func plantLooseObject(t *testing.T, dir, kind string, body []byte) string {
	t.Helper()
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(raw)
	var compressed bytes.Buffer
	zipped := zlib.NewWriter(&compressed)
	if _, err := zipped.Write(append([]byte(kind+" "+strconv.Itoa(len(body))+"\x00"), body...)); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "objects", id[:2], id[2:])
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, compressed.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	return id
}

// A stream that holds a published SHA-1 collision, either file of the SHA-mbles pair
// (https://sha-mbles.github.io, which sha1cd's own tests read), is refused with DATA_LOSS naming the
// id, though its plain SHA-1 is that very id. No git object can carry such a pattern behind git's
// header, since no attack under that header is published, so the stream checked is the raw file,
// through verifyStream, which verifyObject runs on every object Read and Tree answer; Read answers
// that DATA_LOSS with no bytes of the object (TestReadReturnsVerifiedBytes). Control: the pair is a
// collision, two different files with one plain SHA-1, and a stream of the same length with one
// byte changed passes the check for its own plain SHA-1.
func TestACollisionPatternIsRefused(t *testing.T) {
	first, err := os.ReadFile(filepath.Join("testdata", "sha-mbles-1.bin"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join("testdata", "sha-mbles-2.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) || sha1.Sum(first) != sha1.Sum(second) {
		t.Fatal("control: the pair must be two different files with one plain SHA-1, or it is no collision")
	}
	sum := sha1.Sum(first)
	id := hex.EncodeToString(sum[:])
	for name, stream := range map[string][]byte{"sha-mbles-1.bin": first, "sha-mbles-2.bin": second} {
		if err := verifyStream(id, stream); status.Code(err) != codes.DataLoss || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "collision") {
			t.Errorf("verifyStream of %s for its plain SHA-1 %s = %v, want DATA_LOSS naming the id and the collision", name, id, err)
		}
	}
	plain := bytes.Clone(first)
	plain[len(plain)-1] ^= 0xff
	plainSum := sha1.Sum(plain)
	if err := verifyStream(hex.EncodeToString(plainSum[:]), plain); err != nil {
		t.Errorf("control: verifyStream of a stream with no collision, for its plain SHA-1, = %v, want nil", err)
	}
}

// Has answers, in the order asked, whether the cache holds each object. Control: the id it answers
// absent is one git does not hold either.
func TestHasAnswersPresence(t *testing.T) {
	remote := newRemote(t)
	head := pushTree(t, remote, "layered", layeredTree(t))
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	blob := git(t, remote, "rev-parse", head+":README.md")
	absent := strings.Repeat("0123456789", 4)
	if _, err := fixturegit.Isolated(t, t.TempDir()).Try(c.dir(), "git", "cat-file", "-e", absent); err == nil {
		t.Fatalf("control: git holds %s, which the test takes as absent", absent)
	}
	answer, err := c.objects(t, c.bearer(t)).Has(testwait.Context(t), &objectsv1.HasRequest{
		Repo: "acme/widgets", Ids: [][]byte{rawID(t, blob), rawID(t, absent), rawID(t, head)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{true, false, true}; !slices.Equal(answer.Present, want) {
		t.Errorf("Has answered %v, want %v", answer.Present, want)
	}
}

// A call that presents no token, or another token, is refused as /tar refuses it, HTTP 401, which
// gRPC reads as UNAUTHENTICATED, and the cache reads no object for it. Control: the same call with
// the cache's token is answered, and the cache reads the object.
func TestObjectsRefuseWithoutToken(t *testing.T) {
	remote := newRemote(t)
	head := git(t, remote, "rev-parse", "main")
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	var mu sync.Mutex
	var reads []string
	objectRead = func(id string) { mu.Lock(); defer mu.Unlock(); reads = append(reads, id) }
	t.Cleanup(func() { objectRead = nil })
	request := &objectsv1.ReadRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, head)}}
	for _, bearer := range []string{"", "not-the-cache-token"} {
		stream, err := c.objects(t, bearer).Read(testwait.Context(t), request)
		if err == nil {
			_, err = stream.Recv()
		}
		if status.Code(err) != codes.Unauthenticated || !strings.Contains(err.Error(), "401") {
			t.Errorf("a Read presenting %q answered %v, want UNAUTHENTICATED from HTTP 401", bearer, err)
		}
	}
	mu.Lock()
	refused := len(reads)
	mu.Unlock()
	if refused != 0 {
		t.Errorf("the cache read %d objects for calls it refused, want none", refused)
	}
	stream, err := c.objects(t, c.bearer(t)).Read(testwait.Context(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := stream.Recv(); err != nil || hex.EncodeToString(got.Id) != head {
		t.Fatalf("control: a Read with the cache's token answered %v (%v), want %s", got, err, head)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(reads, []string{head}) {
		t.Errorf("control: the cache read %q for the call it answered, want %s", reads, head)
	}
}

// A call that names another repository, or an object the repository does not hold, is NOT_FOUND
// naming it; one whose repository name is not owner/name as K1 defines it (each part letters,
// digits, '-', '_' and '.', starting with no '-', and neither "." nor ".."), or whose id is not 20
// bytes, is INVALID_ARGUMENT, and the cache reads no object for it. Control: a name of every
// character K1 allows, which is no repository the cache holds, is NOT_FOUND, not INVALID_ARGUMENT,
// and the same object asked of this repository is answered.
func TestObjectsRefuseOtherRepo(t *testing.T) {
	remote := newRemote(t)
	head := git(t, remote, "rev-parse", "main")
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	client := c.objects(t, c.bearer(t))
	ctx := testwait.Context(t)
	if _, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: "acme/gadgets", CommitId: rawID(t, head)}); status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), "acme/gadgets") {
		t.Errorf("CommitTree of acme/gadgets answered %v, want NOT_FOUND naming acme/gadgets", err)
	}
	stream, err := client.Read(ctx, &objectsv1.ReadRequest{Repo: "acme/gadgets", Ids: [][]byte{rawID(t, head)}})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), "acme/gadgets") {
		t.Errorf("Read of acme/gadgets answered %v, want NOT_FOUND naming acme/gadgets", err)
	}
	var mu sync.Mutex
	var reads []string
	objectRead = func(id string) { mu.Lock(); defer mu.Unlock(); reads = append(reads, id) }
	t.Cleanup(func() { objectRead = nil })
	for _, name := range []string{"widgets", "acme/widgets/extra", "", "-acme/widgets", "acme/-widgets", "acme/.", "acme/..", "./widgets", "acme/wid gets", "acme/widgets!", "acme/"} {
		if _, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: name, CommitId: rawID(t, head)}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("CommitTree of the repository name %q answered %v, want INVALID_ARGUMENT", name, err)
		}
		stream, err := client.Read(ctx, &objectsv1.ReadRequest{Repo: name, Ids: [][]byte{rawID(t, head)}})
		if err == nil {
			_, err = stream.Recv()
		}
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("Read of the repository name %q answered %v, want INVALID_ARGUMENT", name, err)
		}
	}
	mu.Lock()
	if len(reads) != 0 {
		t.Errorf("the cache read %q for calls with names K1 refuses, want nothing", reads)
	}
	mu.Unlock()
	if _, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: "a.b_c-1/d.e_f-2", CommitId: rawID(t, head)}); status.Code(err) != codes.NotFound {
		t.Errorf("control: CommitTree of a.b_c-1/d.e_f-2, a name K1 allows, answered %v, want NOT_FOUND", err)
	}
	if _, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: "acme/widgets", CommitId: rawID(t, head)[:19]}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("CommitTree of a 19-byte id answered %v, want INVALID_ARGUMENT", err)
	}
	absent := strings.Repeat("fedcba9876", 4)
	if _, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: "acme/widgets", CommitId: rawID(t, absent)}); status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), absent) {
		t.Errorf("CommitTree of a commit outside the repository answered %v, want NOT_FOUND naming %s", err, absent)
	}
	answer, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: "acme/widgets", CommitId: rawID(t, head)})
	if want := git(t, remote, "rev-parse", head+"^{tree}"); err != nil || hex.EncodeToString(answer.GetTreeId()) != want {
		t.Errorf("control: CommitTree of acme/widgets answered %x (%v), want the tree %s", answer.GetTreeId(), err, want)
	}
}

// askObject makes one call of the Objects service on one id, as a client makes it, and reads the
// answer whole: what ended the call, or nil where it was answered. Has answers an absent id with
// no error, so only a malformed request ends it.
func askObject(ctx context.Context, client objectsv1.ObjectsClient, call, repo string, id []byte) error {
	switch call {
	case "CommitTree":
		_, err := client.CommitTree(ctx, &objectsv1.CommitTreeRequest{Repo: repo, CommitId: id})
		return err
	case "Has":
		_, err := client.Has(ctx, &objectsv1.HasRequest{Repo: repo, Ids: [][]byte{id}})
		return err
	case "Tree":
		stream, err := client.Tree(ctx, &objectsv1.TreeRequest{Repo: repo, TreeId: id})
		if err != nil {
			return err
		}
		return drain(stream.Recv)
	case "Manifest":
		stream, err := client.Manifest(ctx, &objectsv1.ManifestRequest{Repo: repo, CommitId: id})
		if err != nil {
			return err
		}
		return drain(stream.Recv)
	case "Read":
		stream, err := client.Read(ctx, &objectsv1.ReadRequest{Repo: repo, Ids: [][]byte{id}})
		if err != nil {
			return err
		}
		return drain(stream.Recv)
	}
	return fmt.Errorf("the Objects service has no call %q", call)
}

// drain receives with recv until the stream ends, and returns what ended it: nil at its end.
func drain[T any](recv func() (T, error)) error {
	for {
		if _, err := recv(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// kindCache is a ready cache whose clone holds a commit of layeredTree, and the ids of an object of
// each kind in it: the commit, its tree, a blob of it, and a tag of the commit.
type kindCache struct {
	c                       *running
	client                  objectsv1.ObjectsClient
	commit, tree, blob, tag string
}

// newKindCache starts a kindCache. The cache fetches with --no-tags, so the tag is written into its
// clone. Control: git holds each id as the kind the field names.
func newKindCache(t *testing.T) kindCache {
	t.Helper()
	remote := newRemote(t)
	head := pushTree(t, remote, "layered", layeredTree(t))
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	k := kindCache{
		c: c, client: c.objects(t, c.bearer(t)), commit: head,
		tree: git(t, remote, "rev-parse", head+"^{tree}"), blob: git(t, remote, "rev-parse", head+":README.md"),
	}
	k.tag = gitStdin(t, c.dir(), "object "+head+"\ntype commit\ntag v1\ntagger A U Thor <author@example.com> 0 +0000\n\nv1\n", "hash-object", "-t", "tag", "-w", "--stdin")
	for id, kind := range map[string]string{k.commit: "commit", k.tree: "tree", k.blob: "blob", k.tag: "tag"} {
		if got := git(t, c.dir(), "cat-file", "-t", id); got != kind {
			t.Fatalf("control: the clone holds %s as a %s, want a %s", id, got, kind)
		}
	}
	return k
}

// A call on an id the repository holds as another kind than the call asks for is
// FAILED_PRECONDITION naming the id, the kind found and the kind asked for: CommitTree and Manifest
// ask for a commit, Tree for a tree, and Read for a commit, a tree or a blob, so a tag. Control:
// git holds each id as the kind named (newKindCache), and each call on an id of the kind it asks for
// is answered.
func TestObjectsKindMismatchIsFailedPrecondition(t *testing.T) {
	k := newKindCache(t)
	ctx := testwait.Context(t)
	for _, c := range []struct{ call, id, found, asked string }{
		{"CommitTree", k.tree, "tree", "commit"},
		{"CommitTree", k.blob, "blob", "commit"},
		{"Manifest", k.tree, "tree", "commit"},
		{"Manifest", k.blob, "blob", "commit"},
		{"Tree", k.commit, "commit", "tree"},
		{"Tree", k.blob, "blob", "tree"},
		{"Read", k.tag, "tag", "commit, tree or blob"},
	} {
		err := askObject(ctx, k.client, c.call, "acme/widgets", rawID(t, c.id))
		if want := c.id + " is a " + c.found + ", not the " + c.asked + " asked for"; status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), want) {
			t.Errorf("%s of the %s %s answered %v, want FAILED_PRECONDITION saying %q", c.call, c.found, c.id, err, want)
		}
	}
	for call, id := range map[string]string{"CommitTree": k.commit, "Manifest": k.commit, "Tree": k.tree, "Read": k.blob} {
		if err := askObject(ctx, k.client, call, "acme/widgets", rawID(t, id)); err != nil {
			t.Errorf("control: %s of %s, an id of the kind it asks for, answered %v", call, id, err)
		}
	}
}

// A malformed request is INVALID_ARGUMENT on every call: an id that is not 20 bytes, or a
// repository name that is not owner/name. A well-formed request is never INVALID_ARGUMENT, whatever
// the kind of the object it names. Control: each call with the repository's name and a 20-byte id of
// the kind it asks for is answered.
func TestObjectsMalformedRequestIsInvalidArgument(t *testing.T) {
	k := newKindCache(t)
	ctx := testwait.Context(t)
	for call, id := range map[string]string{"CommitTree": k.commit, "Manifest": k.commit, "Tree": k.tree, "Read": k.blob, "Has": k.blob} {
		raw := rawID(t, id)
		for _, bad := range []struct {
			what, repo string
			id         []byte
		}{
			{"an empty id", "acme/widgets", nil},
			{"a 19-byte id", "acme/widgets", raw[:19]},
			{"a 21-byte id", "acme/widgets", append(slices.Clone(raw), 0)},
			{"the repository name acme/-widgets", "acme/-widgets", raw},
		} {
			if err := askObject(ctx, k.client, call, bad.repo, bad.id); status.Code(err) != codes.InvalidArgument {
				t.Errorf("%s with %s answered %v, want INVALID_ARGUMENT", call, bad.what, err)
			}
		}
		if err := askObject(ctx, k.client, call, "acme/widgets", raw); err != nil {
			t.Errorf("control: %s of %s, well formed and of the kind it asks for, answered %v", call, id, err)
		}
	}
	for call, id := range map[string]string{"CommitTree": k.tree, "Manifest": k.blob, "Tree": k.blob, "Read": k.tag} {
		if err := askObject(ctx, k.client, call, "acme/widgets", rawID(t, id)); status.Code(err) == codes.InvalidArgument {
			t.Errorf("%s of %s, a well-formed request for an object of another kind, answered %v", call, id, err)
		}
	}
}

// An id the repository does not hold is NOT_FOUND naming it on every call that reads an object, and
// Has answers it absent; a tree entry that names an object the repository lacks is NOT_FOUND naming
// that object; and an id the repository holds is never NOT_FOUND, whatever its kind. Control: git
// finds neither missing id in the clone, finds each held one, and Has answers a held blob present.
func TestObjectsAbsentIDIsNotFound(t *testing.T) {
	k := newKindCache(t)
	ctx := testwait.Context(t)
	isolated := fixturegit.Isolated(t, t.TempDir())
	absent, gone := strings.Repeat("fedcba9876", 4), strings.Repeat("0123456789", 4)
	lacking := gitStdin(t, k.c.dir(), "100644 blob "+gone+"\tgone.txt\n", "mktree", "--missing")
	for _, id := range []string{absent, gone} {
		if _, err := isolated.Try(k.c.dir(), "git", "cat-file", "-e", id); err == nil {
			t.Fatalf("control: the clone holds %s, which the test takes as missing", id)
		}
	}
	for _, call := range []string{"CommitTree", "Manifest", "Tree", "Read"} {
		if err := askObject(ctx, k.client, call, "acme/widgets", rawID(t, absent)); status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), absent) {
			t.Errorf("%s of %s, which the repository does not hold, answered %v, want NOT_FOUND naming it", call, absent, err)
		}
	}
	answer, err := k.client.Has(ctx, &objectsv1.HasRequest{Repo: "acme/widgets", Ids: [][]byte{rawID(t, absent), rawID(t, k.blob)}})
	if err != nil || !slices.Equal(answer.GetPresent(), []bool{false, true}) {
		t.Errorf("Has of %s and the blob %s answered %v (%v), want [false true]", absent, k.blob, answer.GetPresent(), err)
	}
	if err := askObject(ctx, k.client, "Tree", "acme/widgets", rawID(t, lacking)); status.Code(err) != codes.NotFound || !strings.Contains(err.Error(), gone) {
		t.Errorf("Tree of %s, whose entry names %s, which the repository lacks, answered %v, want NOT_FOUND naming %s", lacking, gone, err, gone)
	}
	for call, id := range map[string]string{"CommitTree": k.tree, "Manifest": k.blob, "Tree": k.blob, "Read": k.tag} {
		if _, err := isolated.Try(k.c.dir(), "git", "cat-file", "-e", id); err != nil {
			t.Fatalf("control: the clone does not hold %s: %v", id, err)
		}
		if err := askObject(ctx, k.client, call, "acme/widgets", rawID(t, id)); status.Code(err) == codes.NotFound {
			t.Errorf("%s of %s, which the repository holds as another kind, answered %v", call, id, err)
		}
	}
}

// treeRead is what a client took from one Tree stream: the entries, the first chunk's body size,
// each chunk's entry count and encoded entry bytes, and what ended the stream (nil at its end).
type treeRead struct {
	entries []*objectsv1.TreeEntry
	size    uint64
	chunks  []int
	bytes   []int
	err     error
}

// readTree reads a Tree stream for tree as K1 requires of a client: the first chunk names the tree,
// its entry count and its body's size and no later one does, and once every entry has come the
// client writes them back as the tree's bytes, each `<mode> <name>`, a NUL and its id, and takes
// them only if those bytes give the tree's id. A stream that breaks those rules fails the test; one
// that ends with an error before its first chunk answers that error and no entry.
func readTree(t *testing.T, client objectsv1.ObjectsClient, tree string) treeRead {
	t.Helper()
	stream, err := client.Tree(testwait.Context(t), &objectsv1.TreeRequest{Repo: "acme/widgets", TreeId: rawID(t, tree)})
	if err != nil {
		return treeRead{err: err}
	}
	var read treeRead
	var count uint64
	for first := true; ; first = false {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if !first {
				t.Fatalf("the stream of %s ended with %v after %d chunks, want a check before any entry", tree, err, len(read.chunks))
			}
			return treeRead{err: err}
		}
		if first {
			if hex.EncodeToString(chunk.TreeId) != tree {
				t.Fatalf("the first chunk names the tree %x, want %s", chunk.TreeId, tree)
			}
			count, read.size = chunk.Count, chunk.Size
		} else if len(chunk.TreeId) != 0 || chunk.Count != 0 || chunk.Size != 0 {
			t.Fatalf("chunk %d of %s carries a tree id (%x), a count (%d) or a size (%d), which only the first carries", len(read.chunks), tree, chunk.TreeId, chunk.Count, chunk.Size)
		}
		size := 0
		for _, entry := range chunk.Entries {
			size += proto.Size(entry)
		}
		read.entries = append(read.entries, chunk.Entries...)
		read.chunks, read.bytes = append(read.chunks, len(chunk.Entries)), append(read.bytes, size)
	}
	if uint64(len(read.entries)) != count {
		t.Fatalf("the stream of %s carried %d entries, and its first chunk counted %d", tree, len(read.entries), count)
	}
	var body []byte
	for _, entry := range read.entries {
		body = append(append(append(append(body, entry.Mode...), ' '), entry.Name...), 0)
		body = append(body, entry.Id...)
	}
	if sum := sha1.Sum(append([]byte("tree "+strconv.Itoa(len(body))+"\x00"), body...)); hex.EncodeToString(sum[:]) != tree {
		t.Fatalf("the client refuses the entries of %s: written back they give %x", tree, sum)
	}
	return read
}

// treeSize is the length in bytes of the tree's body as git stores it in the repository at dir,
// read with `git cat-file -s`.
func treeSize(t *testing.T, dir, tree string) uint64 {
	t.Helper()
	size, err := strconv.ParseUint(git(t, dir, "cat-file", "-s", tree), 10, 64)
	if err != nil {
		t.Fatalf("git's size of the tree %s: %v", tree, err)
	}
	return size
}

// Tree answers one directory's entries in git's order, each with its kind and id as git lists
// them, the mode bytes the tree holds (40000 for a directory, as git writes it), and the size of
// each file and link, 0 for a directory and a gitlink; the client that writes the entries back
// gets the tree's id. Control: git's own listing is the comparison, and its raw tree bytes hold
// the mode the client writes back.
func TestTreeAnswersOneDirectoryWithSizes(t *testing.T) {
	remote := newRemote(t)
	head := pushTree(t, remote, "layered", layeredTree(t))
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	var want []*objectsv1.ManifestEntry
	for _, entry := range lsTree(t, remote, head) {
		if !bytes.Contains(entry.Path, []byte("/")) {
			want = append(want, entry)
		}
	}
	tree := git(t, remote, "rev-parse", head+"^{tree}")
	if raw := out(t, remote, "cat-file", "tree", tree); !strings.Contains(raw, "40000 bin\x00") {
		t.Fatalf("control: git's tree %s holds no `40000 bin` entry: %q", tree, raw)
	}
	read := readTree(t, c.objects(t, c.bearer(t)), tree)
	if read.err != nil || len(read.entries) != len(want) || len(want) == 0 || len(read.chunks) != 1 {
		t.Fatalf("Tree answered %d entries in %d chunks and %v, want git's %d in one chunk", len(read.entries), len(read.chunks), read.err, len(want))
	}
	if size := treeSize(t, remote, tree); read.size != size {
		t.Errorf("the chunk of %s sizes its body at %d bytes, want git's %d", tree, read.size, size)
	}
	for i, entry := range read.entries {
		if w := want[i]; !bytes.Equal(entry.Name, w.Path) || entry.Kind != w.Kind || !bytes.Equal(entry.Id, w.Id) || entry.Size != w.Size {
			t.Errorf("entry %d is %v, want %v", i, entry, w)
		}
	}
}

// gitStdin is a fixture git command's trimmed standard output in dir, stdin on its standard input,
// under the isolated environment every fixture git runs in.
func gitStdin(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, fixturegit.Isolated(t, t.TempDir()).Env, strings.NewReader(stdin)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %q in %s: %v", args, dir, err)
	}
	return strings.TrimSpace(string(output))
}

// pushWideTree makes on the remote a commit on main whose root tree holds n entries of one blob,
// each named by its number padded to 100 bytes, with git mktree, and returns the tree's id.
func pushWideTree(t *testing.T, remote string, n int) string {
	t.Helper()
	blob := gitStdin(t, remote, "wide\n", "hash-object", "-w", "--stdin")
	var listing strings.Builder
	for i := range n {
		fmt.Fprintf(&listing, "100644 blob %s\t%0100d\n", blob, i)
	}
	tree := gitStdin(t, remote, listing.String(), "mktree")
	parent := git(t, remote, "rev-parse", "main")
	commit := git(t, remote, "commit-tree", tree, "-p", parent, "-m", "wide")
	git(t, remote, "update-ref", "refs/heads/main", commit)
	return tree
}

// A directory whose entries take more than 1 MiB comes as several chunks, each of at most 1 MiB of
// entries, whose entries, written back, give the tree's id. Control: a server that sent them in
// one chunk would answer one chunk of more than 1 MiB.
func TestTreeStreamsAWideDirectoryInChunks(t *testing.T) {
	remote := newRemote(t)
	const n = 12000
	tree := pushWideTree(t, remote, n)
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	read := readTree(t, c.objects(t, c.bearer(t)), tree)
	if read.err != nil || len(read.entries) != n {
		t.Fatalf("Tree answered %d entries and %v, want %d", len(read.entries), read.err, n)
	}
	if len(read.chunks) < 2 {
		t.Errorf("Tree answered %d entries in %d chunks of %v bytes, want more than one chunk", n, len(read.chunks), read.bytes)
	}
	for i, size := range read.bytes {
		if size > 1<<20 {
			t.Errorf("chunk %d carries %d bytes of entries, over 1 MiB", i, size)
		}
	}
}

// A tree sent in several chunks carries its body's length, `git cat-file -s` of the tree, on the
// first chunk alone, and 0 on each later one (readTree refuses a later chunk that carries a size).
// Control: git sizes the tree past the 1 MiB one chunk holds, so the stream has later chunks to
// carry 0 and the size is no count of the first chunk's entries.
func TestTreeSizesItsBodyOnTheFirstChunk(t *testing.T) {
	remote := newRemote(t)
	tree := pushWideTree(t, remote, 12000)
	want := treeSize(t, remote, tree)
	if want <= chunkSize {
		t.Fatalf("control: git sizes the tree %s at %d bytes, want more than a chunk's %d", tree, want, chunkSize)
	}
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	read := readTree(t, c.objects(t, c.bearer(t)), tree)
	if read.err != nil || len(read.chunks) < 2 {
		t.Fatalf("Tree of %s answered %d chunks and %v, want more than one chunk", tree, len(read.chunks), read.err)
	}
	if read.size != want {
		t.Errorf("the first of the %d chunks of %s sizes its body at %d bytes, want git's %d", len(read.chunks), tree, read.size, want)
	}
}

// A tree whose bytes do not give its id sends no entry: the stream ends with DATA_LOSS naming it
// before any chunk. Control: git's cat-file, which the cache reads through, hands out the planted
// tree's bytes, so the refusal is the cache's.
func TestTreeRefusesACorruptTree(t *testing.T) {
	remote := newRemote(t)
	head := git(t, remote, "rev-parse", "main")
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	good := out(t, c.dir(), "cat-file", "tree", head+"^{tree}")
	bad := plantLooseObject(t, c.dir(), "tree", []byte(good))
	if held := out(t, c.dir(), "cat-file", "tree", bad); held != good {
		t.Fatalf("control: git hands out %d bytes of the planted tree %s, want its %d", len(held), bad, len(good))
	}
	read := readTree(t, c.objects(t, c.bearer(t)), bad)
	if status.Code(read.err) != codes.DataLoss || !strings.Contains(read.err.Error(), bad) || len(read.entries) != 0 {
		t.Fatalf("Tree of the corrupt tree answered %d entries and %v, want none and DATA_LOSS naming %s", len(read.entries), read.err, bad)
	}
}

// longNameTree writes into the bare repository at dir a tree of two entries of one blob, "a" and a
// name of size bytes, with git mktree, and returns the tree's id and the long name's first bytes.
func longNameTree(t *testing.T, dir string, size int) (tree, prefix string) {
	t.Helper()
	blob := gitStdin(t, dir, "long\n", "hash-object", "-w", "--stdin")
	name := strings.Repeat("n", size)
	tree = gitStdin(t, dir, "100644 blob "+blob+"\ta\n100644 blob "+blob+"\t"+name+"\n", "mktree")
	return tree, name[:32]
}

// A tree with an entry that no 1 MiB chunk holds, here a name of 1 MiB, is FAILED_PRECONDITION
// naming the tree and the entry, and no chunk is sent: the entry would break the chunk bound, and
// a client cannot check the tree without it. Control: the same tree with a name that fits in a
// chunk is answered whole.
func TestTreeRefusesAnEntryNoChunkHolds(t *testing.T) {
	remote := newRemote(t)
	c := start(t, testOptions(t, newTestRunner(t, remote)))
	c.ready(t)
	client := c.objects(t, c.bearer(t))
	tree, prefix := longNameTree(t, c.dir(), 1<<20)
	read := readTree(t, client, tree)
	if status.Code(read.err) != codes.FailedPrecondition || !strings.Contains(read.err.Error(), tree) || !strings.Contains(read.err.Error(), prefix) || len(read.entries) != 0 {
		t.Fatalf("Tree of a tree with a 1 MiB name answered %d entries and %v, want none and FAILED_PRECONDITION naming %s and the entry", len(read.entries), read.err, tree)
	}
	fits, _ := longNameTree(t, c.dir(), 1<<20-200)
	if read := readTree(t, client, fits); read.err != nil || len(read.entries) != 2 {
		t.Fatalf("control: Tree of the same tree with a name that fits answered %d entries and %v, want both", len(read.entries), read.err)
	}
}
