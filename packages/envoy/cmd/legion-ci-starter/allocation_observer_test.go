package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
)

func TestAllocationObserverProcess(t *testing.T) {
	for _, fixture := range []struct {
		name string
		want []string
	}{
		{"live", []string{"watch", "submit", "create", "stop"}},
		{"service shutdown", []string{"watch", "submit", "create", "stop"}},
		{"shutdown during readiness", []string{"watch", "stop"}},
		{"reporter cancels during readiness", []string{"watch", "stop"}},
		{"reporter cancels after readiness", []string{"watch", "stop"}},
		{"attempt deadline", []string{"watch", "submit", "create", "stop"}},
		{"stale readiness", []string{"watch"}},
		{"closed readiness", []string{"watch"}},
		{"uncertain create", []string{"watch", "submit", "create", "observe"}},
		{"resumed capture", []string{"capture", "stop", "capture", "stop"}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			root := t.TempDir()
			trace := filepath.Join(root, "trace")
			bin := filepath.Join(root, "worker")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec \"$TEST_ALLOCATION_BINARY\" -test.run='^TestAllocationObserverChild$' -- \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_ALLOCATION_BINARY", self)
			t.Setenv("TEST_ALLOCATION_TRACE", trace)
			t.Setenv("TEST_ALLOCATION_MODE", fixture.name)
			entry, journal, now := testAttempt(t)
			entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
			// Use a live clock for the subprocess deadline, then the admitted request for reconcile.
			entry.Request.StartedAt = time.Now()
			if fixture.name == "attempt deadline" {
				entry.Request.StartedAt = entry.Request.StartedAt.Add(2*time.Second - 97*time.Minute)
			}
			now = func() time.Time { return entry.Request.StartedAt.Add(time.Minute) }
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			observers := newAllocationObservers(bin)
			defer observers.close()
			checks := &allocationProcessGitHub{}
			switch fixture.name {
			case "shutdown during readiness":
				observers.recheckEvery = 10 * time.Millisecond
				checks.whenWatching = func() error {
					cancel()
					return context.Canceled
				}
			case "reporter cancels during readiness":
				observers.recheckEvery = 10 * time.Millisecond
				checks.whenWatching = func() error { return delivery.ErrServiceCIAttemptStale }
			case "reporter cancels after readiness":
				observers.recheckEvery = time.Hour
				checks.whenWatching = func() error { return delivery.ErrServiceCIAttemptStale }
			}
			checks.trace = trace
			ctrl := controller{journal: journal, worker: execWorker(bin), observers: observers, github: checks, now: now}
			if fixture.name == "resumed capture" {
				entry.SubmitStarted = true
				entry.workerIdentity = workerIdentity{ManagerJobUID: "original-manager", WorkerJobUID: "original-worker", PodUID: "original-pod"}
				if err := journal.save(entry); err != nil {
					t.Fatal(err)
				}
				restored, err := journal.read(entry.AttemptID + ".json")
				if err != nil {
					t.Fatal(err)
				}
				entry = &restored
				ctrl.worker = func(_ context.Context, op string, req workerRequest) (workerReply, error) {
					if op != "observe" || !reflect.DeepEqual(req, entry.workerRequest) {
						t.Fatal("resumed capture used a different allocation or repeated submission")
					}
					return workerReply{AttemptID: req.AttemptID, State: "running", workerIdentity: req.workerIdentity}, nil
				}
			}
			err = ctrl.reconcile(ctx, entry)
			wantSuccess := fixture.name == "live" || fixture.name == "service shutdown" ||
				fixture.name == "attempt deadline" || fixture.name == "resumed capture"
			if (err == nil) != wantSuccess {
				t.Fatalf("unexpected reconciliation outcome: %v", err)
			}
			if !entry.SubmitStarted {
				t.Fatal("submission was not durably claimed first")
			}
			switch fixture.name {
			case "live", "service shutdown", "attempt deadline":
				observer := observers.running[entry.AttemptID]
				if observer == nil || entry.ManagerJobUID != "fixture-manager" {
					t.Fatal("observer or original manager reply is missing")
				}
				select {
				case <-observer.done:
					t.Fatal("submit exit stopped the allocation observer")
				default:
				}
				if fixture.name == "service shutdown" {
					cancel()
					observers.close()
					break
				}
				if fixture.name != "attempt deadline" {
					observers.stop(entry.AttemptID)
				}
				select {
				case <-observer.done:
				case <-ctx.Done():
					t.Fatal("watcher did not exit on stdin EOF")
				}
			case "uncertain create":
				if entry.ManagerJobUID != "" {
					t.Fatal("an unacknowledged CREATE supplied a manager UID")
				}
				restored, err := journal.read(entry.AttemptID + ".json")
				if err != nil {
					t.Fatal(err)
				}
				if err := ctrl.reconcile(ctx, &restored); err != nil {
					t.Fatal(err)
				}
			case "resumed capture":
				var previous *allocationObserver
				for count := 1; count <= 2; count++ {
					observer := observers.running[entry.AttemptID]
					if observer == nil || observer == previous {
						t.Fatal("the recovered allocation did not start a new capture")
					}
					for {
						data, err := os.ReadFile(trace)
						if err == nil && strings.Count(string(data), "capture\n") == count {
							break
						}
						if err != nil && !os.IsNotExist(err) {
							t.Fatal(err)
						}
						select {
						case <-ctx.Done():
							t.Fatal("the resumed capture never read its request")
						case <-time.After(10 * time.Millisecond):
						}
					}
					if err := ctrl.reconcile(ctx, entry); err != nil || observers.running[entry.AttemptID] != observer {
						t.Fatalf("reconciliation replaced a live capture: %v", err)
					}
					observers.stop(entry.AttemptID)
					select {
					case <-observer.done:
					case <-ctx.Done():
						t.Fatal("the resumed capture was not reaped")
					}
					previous = observer
					if count == 1 {
						if err := ctrl.reconcile(ctx, entry); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			observers.close()
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Fields(string(data)); !reflect.DeepEqual(got, fixture.want) {
				t.Fatalf("subprocess events %v, want %v", got, fixture.want)
			}
		})
	}
}

type allocationProcessGitHub struct {
	testGitHub
	trace        string
	whenWatching func() error
}

func (g *allocationProcessGitHub) recheck(context.Context, delivery.AdmittedServiceCIRequest) error {
	if g.whenWatching != nil {
		if _, err := os.Stat(g.trace); err == nil {
			return g.whenWatching()
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func TestAllocationObserverChild(t *testing.T) {
	trace := os.Getenv("TEST_ALLOCATION_TRACE")
	if trace == "" {
		return
	}
	defer func() {
		if !t.Failed() {
			os.Exit(0)
		}
	}()
	record := func(stage string) {
		file, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := fmt.Fprintln(file, stage)
		if writeErr != nil || file.Close() != nil {
			t.Fatal("could not record fixture stage")
		}
	}
	mode := os.Getenv("TEST_ALLOCATION_MODE")
	verb := os.Args[len(os.Args)-1]
	if verb == "capture-logs" {
		if _, err := syscall.GetsockoptInt(3, syscall.SOL_SOCKET, syscall.SO_TYPE); err == nil {
			t.Fatal("resumed capture inherited a submit socket")
		}
		input := bufio.NewReader(os.Stdin)
		line, err := input.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var request struct {
			AttemptID     string          `json:"attempt_id"`
			ManagerJobUID string          `json:"manager_job_uid"`
			WorkerJobUID  string          `json:"worker_job_uid"`
			PodUID        string          `json:"pod_uid"`
			Request       json.RawMessage `json:"request"`
		}
		if err := json.Unmarshal(line, &request); err != nil || request.ManagerJobUID != "original-manager" ||
			request.WorkerJobUID != "original-worker" || request.PodUID != "original-pod" {
			t.Fatal("capture did not bind the original request and durable allocation")
		}
		record("capture")
		// Opening the stream can delay readiness. Reconciliation must be able to return and stop it.
		if _, err := io.Copy(io.Discard, input); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]string{
			"state": "capture_ready", "attempt_id": request.AttemptID, "request_sha256": files.SHA256(request.Request),
		}); err != nil {
			t.Fatal(err)
		}
		record("stop")
		return
	}
	if verb == "watch-allocations" {
		input := bufio.NewReader(os.Stdin)
		line, err := input.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		record("watch")
		if mode == "closed readiness" {
			return
		}
		var req struct {
			AttemptID string          `json:"attempt_id"`
			Request   json.RawMessage `json:"request"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			t.Fatal(err)
		}
		sha := files.SHA256(req.Request)
		if mode == "stale readiness" {
			sha = strings.Repeat("0", 64)
		}
		writeReadiness := func() {
			if err := json.NewEncoder(os.Stdout).Encode(map[string]string{
				"state": "watch_ready", "attempt_id": req.AttemptID, "request_sha256": sha,
			}); err != nil {
				t.Fatal(err)
			}
		}
		drainOnStop := func() {
			if _, err := io.Copy(io.Discard, input); err != nil {
				t.Fatal(err)
			}
			if mode == "reporter cancels during readiness" {
				writeReadiness()
			}
			record("stop")
		}
		if mode == "shutdown during readiness" || mode == "reporter cancels during readiness" {
			drainOnStop()
			return
		}
		writeReadiness()
		if mode == "stale readiness" {
			_, _ = io.Copy(io.Discard, input)
			return
		}
		if mode == "reporter cancels after readiness" {
			drainOnStop()
			return
		}
		socket := os.NewFile(3, "observer control")
		defer socket.Close()
		message, err := bufio.NewReader(socket).ReadString('\n')
		if err != nil || strings.TrimSpace(message) != strings.TrimSpace(string(line)) {
			t.Fatal("submit forwarded another envelope")
		}
		record("create")
		if mode == "uncertain create" {
			return
		}
		if err := json.NewEncoder(socket).Encode(workerReply{AttemptID: req.AttemptID, State: "pending",
			workerIdentity: workerIdentity{ManagerJobUID: "fixture-manager"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, input); err != nil {
			t.Fatal(err)
		}
		record("stop")
		return
	}
	if verb == "submit" {
		record("submit")
		envelope, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		socket := os.NewFile(3, "submit control")
		defer socket.Close()
		if _, err := socket.Write(append(envelope, '\n')); err != nil {
			t.Fatal(err)
		}
		var reply workerReply
		if err := json.NewDecoder(socket).Decode(&reply); err != nil {
			if mode == "uncertain create" {
				os.Exit(1)
			}
			t.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(reply); err != nil {
			t.Fatal(err)
		}
		return
	}
	if verb == "observe" && mode == "uncertain create" {
		record("observe")
		var req workerRequest
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(workerReply{AttemptID: req.AttemptID, State: "pending"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("unexpected fixture worker operation")
}
