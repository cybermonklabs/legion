package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/logtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func TestC_R17PersistsMismatchLeaseGenerationAcrossHandoff(t *testing.T) {
	for _, origin := range []string{"alreadyexists-adoption", "direct-reconciliation-adoption"} {
		t.Run(origin, func(t *testing.T) {
			f := newS5ManagerRig(t, s5ManagerSetup{})
			var logs logtest.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })

			original := f.job(s5ManagerOriginalUID, false, "101")
			original.Spec.Template.Spec.Containers[0].Args[1] = "changed-before-handoff"
			annotation := f.sealed.Annotations[codegraphJobSpecAnnotation]
			if annotation == "" || original.Annotations[codegraphJobSpecAnnotation] != annotation {
				t.Fatal("fixture did not preserve the sealed spec annotation")
			}
			wantHash, err := codegraphJobSpecHash(f.sealed)
			if err != nil {
				t.Fatal(err)
			}
			firstHash, err := codegraphJobSpecHash(original)
			if err != nil || firstHash == wantHash {
				t.Fatalf("changed argument did not produce a distinct spec digest: %x, %v", firstHash, err)
			}
			expected, observed := fmt.Sprintf("%x", wantHash), fmt.Sprintf("%x", firstHash)

			steps := []s5ManagerStep{{verb: "LIST", job: original}}
			if origin == "alreadyexists-adoption" {
				steps = []s5ManagerStep{{verb: "LIST"},
					{verb: http.MethodGet, status: http.StatusNotFound},
					{verb: http.MethodPost, status: http.StatusConflict},
				}
			}
			recheck := original.DeepCopy()
			recheck.ResourceVersion = "102"
			steps = append(steps, s5ManagerStep{verb: http.MethodGet, job: original},
				s5ManagerStep{verb: http.MethodGet, job: original},
				s5ManagerStep{verb: http.MethodGet, job: recheck},
				s5ManagerStep{verb: http.MethodDelete, status: http.StatusConflict},
			)
			firstLease, err := tickMismatchUnderWatchedLease(t, f, steps...)
			var mismatch *codegraphsched.JobSpecMismatch
			if !errors.As(err, &mismatch) || !apierrors.IsConflict(err) || mismatch.UID != s5ManagerOriginalUID ||
				mismatch.ExpectedHash != expected || mismatch.ObservedHash != observed || mismatch.ObservedAnnotation != annotation {
				t.Fatalf("first holder did not report the original spec mismatch and refused deletion: %v", err)
			}
			fields := strings.Fields(logs.Lines("msg=job-spec-mismatch"))
			for _, want := range []string{fmt.Sprintf("lease_generation=%d", firstLease), "uid=" + s5ManagerOriginalUID,
				"expected=" + expected, "observed=" + observed, "found_annotation=" + annotation} {
				if !slices.Contains(fields, want) {
					t.Fatalf("original mismatch log lacks %q: %v", want, fields)
				}
			}
			if f.state().finished != nil {
				t.Fatal("the first holder closed the attempt despite the refused deletion")
			}

			afterHandoff := recheck.DeepCopy()
			afterHandoff.Spec.Template.Spec.Containers[0].Args[1] = "changed-after-handoff"
			f.now = f.now.Add(time.Second)
			secondLease, err := tickMismatchUnderWatchedLease(t, f, s5ManagerStep{verb: "LIST", job: afterHandoff},
				s5ManagerStep{verb: http.MethodGet, job: afterHandoff},
				s5ManagerStep{verb: http.MethodGet, job: afterHandoff},
				s5ManagerStep{verb: http.MethodDelete, status: http.StatusAccepted},
			)
			if err != nil || secondLease <= firstLease {
				t.Fatalf("successor did not settle under a newer lease: first=%d successor=%d error=%v", firstLease, secondLease, err)
			}

			f.now = f.now.Add(time.Minute)
			if _, err := tickMismatchUnderWatchedLease(t, f, s5ManagerStep{verb: "LIST"},
				s5ManagerStep{verb: http.MethodPost, status: http.StatusCreated, kind: codegraphsched.KindInitializeIndex, attempt: 2},
			); err != nil {
				t.Fatalf("retry after the mismatch: %v", err)
			}
			var retryName string
			if err := f.db.QueryRow(t.Context(), `select job_name from codegraph_attempts
				where run_id = $1 and attempt_number = 2 and job_created_at is not null`, f.request.RunID).Scan(&retryName); err != nil || retryName == f.request.Name {
				t.Fatalf("retry did not create a new Job name: original=%q retry=%q error=%v", f.request.Name, retryName, err)
			}

			var generation int64
			var uid, attemptUID, savedExpected, savedObserved, savedAnnotation, outcome string
			var finished *time.Time
			err = f.db.QueryRow(t.Context(), `select coalesce((request #>> '{JobMismatch,LeaseGeneration}')::bigint, 0),
				request #>> '{JobMismatch,UID}', request->>'JobUID', request #>> '{JobMismatch,ExpectedHash}',
				request #>> '{JobMismatch,ObservedHash}', request #>> '{JobMismatch,ObservedAnnotation}', outcome, finished_at
				from codegraph_attempts where job_name = $1 and run_id = $2`, f.request.Name, f.request.RunID).
				Scan(&generation, &uid, &attemptUID, &savedExpected, &savedObserved, &savedAnnotation, &outcome, &finished)
			if err != nil || finished == nil || outcome != "job-spec-mismatch" || uid != s5ManagerOriginalUID || attemptUID != uid ||
				savedExpected != expected || savedObserved != observed || savedAnnotation != annotation {
				t.Fatalf("closed attempt lost its original mismatch: uid=%q attempt UID=%q expected=%q observed=%q annotation=%q outcome=%q finished=%v error=%v",
					uid, attemptUID, savedExpected, savedObserved, savedAnnotation, outcome, finished, err)
			}
			if generation != firstLease {
				t.Fatalf("persisted mismatch lease generation = %d, want original %d (successor %d)", generation, firstLease, secondLease)
			}
		})
	}
}

func tickMismatchUnderWatchedLease(t *testing.T, f *s5ManagerRig, steps ...s5ManagerStep) (int64, error) {
	t.Helper()
	leases, ok := f.db.(duty.Leases)
	if !ok {
		t.Fatal("fixture does not provide real PostgreSQL leases")
	}
	var generation int64
	err := f.manager(steps, func() error {
		var tickErr error
		if !duty.ExclusiveWatched(t.Context(), nil, leases, f.db, codegraphLease, f.now, 0,
			func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
				generation = duty.WatchedLeaseGeneration(ctx)
				scheduler := codegraphsched.NewTestOnly(f.db, f.ports, func() time.Time { return f.now })
				tickErr = scheduler.TickOwned(ctx, checkOwner)
				return f.now
			}) || generation <= 0 {
			t.Fatalf("scheduler tick did not complete a watched pass with a nonzero generation: generation=%d error=%v", generation, tickErr)
		}
		return tickErr
	})
	return generation, err
}
