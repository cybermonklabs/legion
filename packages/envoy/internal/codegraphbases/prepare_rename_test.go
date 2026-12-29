//go:build testhooks

package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/api/option"
)

const prepareContractStopEnv = "CODEGRAPHBASES_PREPARE_RENAME_STOP"

type prepareContractStopRequest struct {
	Root, Checkout, Engine, CodeGraph, Endpoint string
	AfterRename                                 bool
}

type prepareContractStopEvent struct {
	Stage, Base string
	Renamed     bool
}

func TestPrepareStopsAtRenameWithRegistrationAlreadyVisible(t *testing.T) {
	if request := os.Getenv(prepareContractStopEnv); request != "" {
		prepareContractStopChild(t, []byte(request))
		return
	}
	fake, objects := newObjectTestStore(t)
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	defer server.Close()
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	fixture := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("sealed database fixture"))
	fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{fixture.entry}})
	for _, after := range []bool{false, true} {
		name := "before rename"
		if after {
			name = "after rename"
		}
		t.Run(name, func(t *testing.T) {
			c := prepareContractConsumer(t, objects)
			repoDir := prepareContractRepo(c, engine.index.Hash)
			stage := filepath.Join(repoDir, "staging", fixture.entry.Generation)
			base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
			request := prepareContractStopRequest{
				Root: c.Root, Checkout: checkout, Engine: engine.index.Hash, CodeGraph: c.CodeGraph,
				Endpoint: server.URL + "/storage/v1/", AfterRename: after,
			}
			event := stopPrepareContractChild(t, request)
			if want := (prepareContractStopEvent{Stage: stage, Base: base, Renamed: after}); event != want {
				t.Fatalf("stopped at %+v, want %+v", event, want)
			}
			assertPrepareContractRegistration(t, repoDir, checkout, fixture)
			lifecycleExists(t, stage, !after)
			lifecycleExists(t, base, after)
			lifecycleExists(t, filepath.Join(repoDir, "newest"), false)
			if after {
				assertPrepareContractBase(t, base, fixture)
			} else {
				assertPrepareContractBase(t, stage, fixture)
			}
			if err := c.GC(t.Context(), engine.index.Hash); err != nil {
				t.Fatal(err)
			}
			assertPrepareContractNoStaging(t, repoDir)
			lifecycleExists(t, base, after)
			var wantDownload int64
			if !after {
				wantDownload = fixture.entry.Database.Size
			}
			prepareContractRun(t, c, checkout, fixture, wantDownload)
			assertPrepareContractBase(t, base, fixture)
		})
	}
}

func TestPrepareKeepsLiveStageDuringCollection(t *testing.T) {
	const rawSize = 80 << 20
	fake, objects := newObjectTestStore(t)
	checkout, revision := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	archive, raw := capacityArchive(t, rawSize)
	d := seedCapacityBase(t, fake, engine, 4, revision, archive, raw)
	fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{d.entry}})
	c := capacityConsumer(t, objects)
	repoDir := prepareContractRepo(c, engine.index.Hash)
	for _, name := range []string{"bases", "overlays"} {
		if err := os.MkdirAll(filepath.Join(repoDir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if room, err := hasFreeSpace(c.Root, rawSize); err != nil || !room {
		t.Fatalf("D needs room for 80 MiB plus the free space reserve: room=%t, %v", room, err)
	}
	stage := filepath.Join(repoDir, "staging", d.entry.Generation)
	base := filepath.Join(repoDir, "bases", d.entry.Generation)
	stageDB := filepath.Join(stage, "codegraph.db")
	stageLock := filepath.Join(stage, "staging.lock")
	request := prepareContractStopRequest{Root: c.Root, Checkout: checkout, Engine: engine.index.Hash, CodeGraph: c.CodeGraph}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	collect := func() {
		t.Helper()
		if err := c.GC(ctx, engine.index.Hash); err != nil {
			t.Fatal(err)
		}
	}

	start := len(fake.history())
	interrupted, releaseInterrupted := startPrepareContractDownload(t, fake, d.entry.Database, request)
	interrupted.waitForFileSize(t, stageDB, 1, rawSize-1)
	assertCapacityDownloads(t, fake.history()[start:], d.entry)
	assertPrepareContractHeldLock(t, stageLock)
	interrupted.kill(t, "during D's first transfer")
	releaseInterrupted()
	lifecycleExists(t, stage, true)
	lifecycleExists(t, base, false)
	collect()
	assertPrepareContractNoStaging(t, repoDir)

	start = len(fake.history())
	live, releaseLive := startPrepareContractDownload(t, fake, d.entry.Database, request)
	live.waitForFileSize(t, stageDB, 1, rawSize-1)
	assertCapacityDownloads(t, fake.history()[start:], d.entry)
	assertPrepareContractHeldLock(t, stageLock)
	staged, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	collect()
	assertPrepareContractSameDir(t, stage, staged, "GC during D's live transfer")
	lifecycleExists(t, base, false)

	fetchLock, err := lockRepo(ctx, c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer fetchLock.Close()
	releaseLive()
	supplier := objectTestBucket + "\n"
	source := filepath.Join(stage, "source-bucket")
	live.waitForFileSize(t, source, int64(len(supplier)), int64(len(supplier)))
	if got, err := os.ReadFile(source); err != nil || string(got) != supplier {
		t.Fatalf("completed D transfer source bucket = %q, %v, want %q", got, err, supplier)
	}
	if err := c.gcRepoLocked(ctx, engine.index.Hash, objectTestRepo, fetchLock); err != nil {
		t.Fatalf("GC after D's transfer while the installer waits for fetch.lock: %v", err)
	}
	assertPrepareContractSameDir(t, stage, staged, "GC after D's transfer")
	lifecycleExists(t, base, false)
	if err := fetchLock.Close(); err != nil {
		t.Fatal(err)
	}

	var event prepareContractStopEvent
	live.decode(t, &event)
	if want := (prepareContractStopEvent{Stage: stage, Base: base}); event != want {
		t.Fatalf("D reached %+v, want %+v", event, want)
	}
	assertPrepareContractHeldLock(t, filepath.Join(c.Root, objectTestRepo, "fetch.lock"))
	waitCtx, stopWaiting := context.WithTimeout(ctx, 100*time.Millisecond)
	waitErr := c.GC(waitCtx, engine.index.Hash)
	stopWaiting()
	if !errors.Is(waitErr, context.DeadlineExceeded) || waitErr.Error() != context.DeadlineExceeded.Error() {
		t.Fatalf("GC while D is stopped at rename = %v, want deadline waiting for fetch.lock", waitErr)
	}
	assertPrepareContractSameDir(t, stage, staged, "GC waiting at D's rename boundary")
	lifecycleExists(t, base, false)
	if _, err := live.stdin.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var installed Prepared
	live.decode(t, &installed)
	<-live.done
	if live.err != nil {
		t.Fatalf("D's prepare exited with %v\n%s", live.err, live.output.String())
	}
	want := Prepared{Generation: d.entry.Generation, Store: filepath.Join(c.Root, engine.index.Hash), DownloadedBytes: d.entry.Database.Size}
	if installed != want {
		t.Fatalf("D's prepare returned %+v, want %+v", installed, want)
	}
	assertCapacityDownloads(t, fake.history()[start:], d.entry)
	collect()
	assertPrepareContractSameDir(t, base, staged, "D's installed base")
	assertCapacityStore(t, repoDir, map[string]int64{d.entry.Generation: rawSize}, rawSize)
	assertPrepareContractRegistration(t, repoDir, checkout, d)
	if got, err := os.ReadFile(filepath.Join(base, "manifest.json")); err != nil || !bytes.Equal(got, d.manifest) {
		t.Fatalf("D's installed manifest = %q, %v, want %q", got, err, d.manifest)
	}
	db, err := os.Open(filepath.Join(base, "codegraph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, db)
	if got := (Digest{Size: size, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}); err != nil || got != raw {
		t.Fatalf("D's installed database digest = %+v, %v, want %+v", got, err, raw)
	}
}

func startPrepareContractDownload(t *testing.T, fake *objectTestServer, ref ObjectRef, request prepareContractStopRequest) (*prepareContractChild, func()) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	signalStarted := sync.OnceFunc(func() { close(started) })
	resume := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+objectTestBucket+"/o/"+ref.Object ||
			query.Get("alt") != "media" || query.Get("generation") != strconv.FormatInt(ref.ObjectGeneration, 10) {
			fake.serve(w, r)
			return
		}
		response := httptest.NewRecorder()
		fake.serve(response, r)
		body := response.Body.Bytes()
		if response.Code != http.StatusOK || len(body) < 2 {
			t.Errorf("cannot gate D's database response: status=%d, bytes=%d", response.Code, len(body))
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for name, values := range response.Header() {
			w.Header()[name] = values
		}
		mid := len(body) / 2
		if _, err := w.Write(body[:mid]); err != nil {
			t.Errorf("write D's first database bytes: %v", err)
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush D's first database bytes: %v", err)
			return
		}
		signalStarted()
		select {
		case <-release:
			_, _ = w.Write(body[mid:])
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(resume)
	request.Endpoint = server.URL + "/storage/v1/"
	child := startPrepareContractChild(t, request)
	select {
	case <-started:
	case <-child.done:
		t.Fatalf("prepare exited before requesting D's named database version: %v\n%s", child.err, child.output.String())
	}
	return child, resume
}

func assertPrepareContractSameDir(t *testing.T, path string, want os.FileInfo, phase string) {
	t.Helper()
	got, err := os.Stat(path)
	if err != nil || !got.IsDir() || !os.SameFile(want, got) {
		t.Fatalf("%s did not preserve D's staging directory at %s: %v", phase, path, err)
	}
}

func assertPrepareContractHeldLock(t *testing.T, path string) {
	t.Helper()
	fd, err := tryGenerationLock(path)
	if err == nil {
		_ = unix.Close(fd)
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("lock %s is not held by prepare: %v", path, err)
	}
}

func stopPrepareContractChild(t *testing.T, request prepareContractStopRequest) prepareContractStopEvent {
	t.Helper()
	child := startPrepareContractChild(t, request)
	var event prepareContractStopEvent
	child.decode(t, &event)
	child.kill(t, fmt.Sprintf("at %+v", event))
	return event
}

type prepareContractChild struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.WriteCloser
	events *json.Decoder
	output bytes.Buffer
	done   chan struct{}
	err    error
}

func startPrepareContractChild(t *testing.T, request prepareContractStopRequest) *prepareContractChild {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestPrepareStopsAtRenameWithRegistrationAlreadyVisible$")
	cmd.Dir = request.Checkout
	cmd.Env = append(cmd.Environ(), prepareContractStopEnv+"="+string(data))
	child := &prepareContractChild{cmd: cmd, cancel: cancel, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &child.output, &child.output
	readEvent, writeEvent, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readEvent.Close() })
	defer writeEvent.Close()
	cmd.ExtraFiles = []*os.File{writeEvent}
	child.events = json.NewDecoder(readEvent)
	child.stdin, err = cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writeEvent.Close()
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-child.done
	})
	return child
}

func (child *prepareContractChild) decode(t *testing.T, event any) {
	t.Helper()
	if err := child.events.Decode(event); err != nil {
		child.cancel()
		<-child.done
		t.Fatalf("prepare did not report its rename boundary or result: %v (child exit %v)\n%s", err, child.err, child.output.String())
	}
}

func (child *prepareContractChild) kill(t *testing.T, phase string) {
	t.Helper()
	killErr := child.cmd.Process.Kill()
	<-child.done
	if killErr != nil {
		t.Fatalf("kill prepare %s: %v (child exit %v)\n%s", phase, killErr, child.err, child.output.String())
	}
	var exit *exec.ExitError
	if !errors.As(child.err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("prepare exit %s = %v, want SIGKILL\n%s", phase, child.err, child.output.String())
	}
}

func (child *prepareContractChild) waitForFileSize(t *testing.T, file string, minimum, maximum int64) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := os.Stat(file)
		if err == nil && info.Size() >= minimum && info.Size() <= maximum {
			return
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-child.done:
			t.Fatalf("prepare exited before %s reached %d to %d bytes: %v\n%s", file, minimum, maximum, child.err, child.output.String())
		}
	}
}

func prepareContractStopChild(t *testing.T, data []byte) {
	t.Helper()
	var request prepareContractStopRequest
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	events := os.NewFile(3, "rename-boundary")
	unix.CloseOnExec(3)
	defer events.Close()
	client, err := NewClient(t.Context(), option.WithEndpoint(request.Endpoint), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	reached := false
	installBoundary = func(stage, base string, renamed bool) {
		if renamed != request.AfterRename {
			return
		}
		if err := json.NewEncoder(events).Encode(prepareContractStopEvent{Stage: stage, Base: base, Renamed: renamed}); err != nil {
			t.Fatal(err)
		}
		reached = true
		var resume [1]byte
		if _, err := io.ReadFull(os.Stdin, resume[:]); err != nil {
			t.Fatalf("wait for parent to release rename boundary: %v", err)
		}
	}
	t.Cleanup(func() { installBoundary = nil })
	c := Consumer{
		Root: request.Root, Objects: Store{Client: client}, CodeGraph: request.CodeGraph,
		Buckets: BucketPair{"example": objectTestBucket},
	}
	result, err := c.prepareRepo(t.Context(), request.Checkout, objectTestRepo, objectTestRepositoryID, request.Engine, []string{objectTestBucket})
	if err != nil || !reached {
		t.Fatalf("prepare returned %+v, %v without completing the requested rename stop", result, err)
	}
	if err := json.NewEncoder(events).Encode(result); err != nil {
		t.Fatal(err)
	}
}
