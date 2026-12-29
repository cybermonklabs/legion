package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func TestReservationStaysExactThroughObserverReadiness(t *testing.T) {
	for _, tc := range []struct {
		name       string
		disappears bool
	}{
		{"same placeholder", false},
		{"placeholder removed during readiness", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			trace, bin := filepath.Join(root, "trace"), filepath.Join(root, "worker")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec \"$TEST_ALLOCATION_BINARY\" -test.run='^TestAllocationObserverChild$' -- \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_ALLOCATION_BINARY", self)
			t.Setenv("TEST_ALLOCATION_TRACE", trace)
			t.Setenv("TEST_ALLOCATION_MODE", "live")
			entry, journal, _ := testAttempt(t)
			entry.Request = reservationTestRequest(entry.Request)
			entry.Request.StartedAt = time.Now().Truncate(time.Second)
			entry.Request.SourceSHA = reservationTestHead
			var mu sync.Mutex
			var placeholder reservationTestPayload
			checks := reservationTestBoundary(t, entry.Request, func() bool { return false }, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := strings.TrimPrefix(r.URL.Path, "/repos/"+owner+"/"+repo)
				switch {
				case r.Method == http.MethodGet && path == "/commits/"+reservationTestHead+"/check-runs":
					visible := []map[string]any{}
					_, watcherStarted := os.Stat(trace)
					if placeholder.Name != "" && (!tc.disappears || os.IsNotExist(watcherStarted)) {
						visible = append(visible, placeholder.check(reservationTestID, reservationTestApp))
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(visible), "check_runs": visible})
				case r.Method == http.MethodPost && path == "/check-runs":
					if placeholder.Name != "" || json.NewDecoder(r.Body).Decode(&placeholder) != nil {
						t.Error("unexpected reservation write")
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"id":81}`)
				case r.Method == http.MethodGet && path == "/check-runs/81":
					_ = json.NewEncoder(w).Encode(placeholder.check(reservationTestID, reservationTestApp))
				default:
					t.Error("unexpected check request")
					http.NotFound(w, r)
				}
			})
			observers := newAllocationObservers(bin)
			defer observers.close()
			ctrl := controller{journal: journal, worker: execWorker(bin), observers: observers, github: checks, now: time.Now}
			if err := ctrl.reconcile(t.Context(), entry); (err != nil) != tc.disappears {
				t.Errorf("readiness-time reservation result = %v, check disappeared %t", err, tc.disappears)
			}
			contents, err := os.ReadFile(trace)
			if err != nil || !strings.Contains(string(contents), "watch\n") || strings.Contains(string(contents), "create\n") == tc.disappears {
				t.Fatalf("observable native creation did not follow the final exact reservation read: %v", err)
			}
		})
	}
}

func TestReservedCutoffSettlesVerifiedCustodyAndCanReadBackLate(t *testing.T) {
	entry, journal, _, unlock := testAttemptWithUnlock(t)
	defer func() { unlock() }()
	entry.Request.Mode, entry.Request.Job, entry.Request.WorkflowID = "pr", "ci", 397779729
	entry.SubmitStarted = true
	entry.workerIdentity = workerIdentity{ManagerJobUID: "original-manager", WorkerJobUID: "original-worker", PodUID: "original-pod"}
	entry.OriginalArchiveGeneration = 91
	clock := entry.Request.StartedAt.Add(time.Minute)
	checks := &reservedCustodyFixture{observation: "placeholder"}
	ctrl := controller{journal: journal, github: checks, now: func() time.Time { return clock },
		worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
			if op != "cleanup" || req.workerIdentity != entry.workerIdentity {
				t.Fatalf("unexpected original custody operation %s", op)
			}
			checks.cleanups++
			return workerReply{AttemptID: req.AttemptID, State: "absent", workerIdentity: req.workerIdentity}, nil
		}}
	reservation := ctrl.newReservation(entry.Request, entry.AttemptID)
	reservation.CreateStarted, reservation.Verified, reservation.ID = true, true, 81
	entry.Reservation = &reservation
	checks.placeholder = reservation.Placeholder
	verdict := unavailableCheck(entry.Request)
	if err := ctrl.retainReceipt(t.Context(), entry, verdict); err == nil || checks.patches != 1 || checks.cleanups != 0 {
		t.Fatal("the unreadable PATCH prematurely settled or failed to preserve the first result")
	}
	if reopened := readReservationTestAttempt(t, journal, entry.AttemptID); !reopened.PublishStarted || reopened.Receipt == nil || *reopened.Receipt != verdict {
		t.Fatal("the possible completion and unchanged first verdict were not durable")
	}
	clock = entry.Request.StartedAt.Add(97 * time.Minute)
	restored := restartReservationTest(t, &ctrl, &unlock, entry.AttemptID)
	_ = ctrl.reconcile(t.Context(), &restored)
	if !restored.Done || !restored.needsReconciliation() || restored.CheckID != 0 || checks.cleanups != 1 || checks.patches != 1 {
		t.Fatal("an unreadable check stranded independently verified custody after cutoff")
	}
	restored = restartReservationTest(t, &ctrl, &unlock, entry.AttemptID)
	checks.observation = "completed"
	if err := ctrl.reconcile(t.Context(), &restored); err != nil || restored.needsReconciliation() ||
		restored.CheckID != 81 || checks.cleanups != 1 || checks.patches != 1 {
		t.Fatal("late exact completed readback rewrote the check, repeated cleanup, or lost its identity")
	}
}

type reservedCustodyFixture struct {
	testGitHub
	observation            string
	placeholder, completed githubapp.CheckRunPost
	patches, cleanups      int
}

func (g *reservedCustodyFixture) reservationAppID() int64 { return 431 }

func (g *reservedCustodyFixture) readReservedCheck(context.Context, int64) (observedReservedCheck, error) {
	switch g.observation {
	case "placeholder":
		return observedReservedCheck{AppID: 431, CheckRunPost: g.placeholder}, nil
	case "completed":
		return observedReservedCheck{AppID: 431, CheckRunPost: g.completed}, nil
	default:
		return observedReservedCheck{}, errors.New("fixture check read unavailable")
	}
}

func (g *reservedCustodyFixture) completeReservation(_ context.Context, _ int64, verdict githubapp.CheckRunPost) error {
	g.patches++
	g.observation, g.completed = "unavailable", verdict
	return errors.New("fixture lost the PATCH response")
}
