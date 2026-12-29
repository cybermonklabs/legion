//go:build testhooks

package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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

func stopPrepareContractChild(t *testing.T, request prepareContractStopRequest) prepareContractStopEvent {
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
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestPrepareStopsAtRenameWithRegistrationAlreadyVisible$")
	cmd.Dir = request.Checkout
	cmd.Env = append(cmd.Environ(), prepareContractStopEnv+"="+string(data))
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	readEvent, writeEvent, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readEvent.Close()
	defer writeEvent.Close()
	cmd.ExtraFiles = []*os.File{writeEvent}
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writeEvent.Close()
	var event prepareContractStopEvent
	eventErr := json.NewDecoder(readEvent).Decode(&event)
	if eventErr != nil {
		_ = cmd.Process.Kill()
		waitErr := cmd.Wait()
		t.Fatalf("prepare did not reach the requested rename boundary: %v (child exit %v)\n%s", eventErr, waitErr, output.String())
	}
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	if killErr != nil {
		t.Fatalf("kill child at %+v: %v (child exit %v)\n%s", event, killErr, waitErr, output.String())
	}
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("prepare child exit = %v, want SIGKILL at %+v\n%s", waitErr, event, output.String())
	}
	return event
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
	installBoundary = func(stage, base string, renamed bool) {
		if renamed != request.AfterRename {
			return
		}
		if err := json.NewEncoder(events).Encode(prepareContractStopEvent{Stage: stage, Base: base, Renamed: renamed}); err != nil {
			t.Fatal(err)
		}
		var block [1]byte
		_, err := os.Stdin.Read(block[:])
		t.Fatalf("rename boundary was released before the parent killed prepare: %v", err)
	}
	t.Cleanup(func() { installBoundary = nil })
	c := Consumer{
		Root: request.Root, Objects: Store{Client: client}, CodeGraph: request.CodeGraph,
		Buckets: BucketPair{"example": objectTestBucket},
	}
	result, err := c.prepareRepo(t.Context(), request.Checkout, objectTestRepo, objectTestRepositoryID, request.Engine, []string{objectTestBucket})
	t.Fatalf("prepare returned %+v, %v before the requested process stop", result, err)
}
