package codegraphbases

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
)

func TestPublishSourcesRefusesDelayedWriteAfterSchedulerReset(t *testing.T) {
	for _, tc := range []struct {
		name        string
		initialized bool
	}{
		{name: "initialized_before_reset", initialized: true},
		{name: "create_only_conflict_before_reset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			fake, store := newObjectTestStore(t)
			const object = SourcesObjectName
			const objectPath = "/storage/v1/b/" + objectTestBucket + "/o/" + object
			var original int64
			initialStatus := http.StatusNotFound
			if tc.initialized {
				original = fake.put(object, []byte(`{"revision":3,"sources":[]}`))
				initialStatus = http.StatusOK
			}
			match := strconv.FormatInt(original, 10)
			delayedUpload, runDelayedUpload := make(chan struct{}), make(chan struct{})
			lostWrite, resetComplete := make(chan struct{}), make(chan struct{})
			var uploads atomic.Int32
			var statuses []int
			var deletedBody string
			fake.handleRequest = func(w http.ResponseWriter, req *http.Request) bool {
				firstUpload := req.Method == http.MethodPost && uploads.Add(1) == 1
				if firstUpload {
					close(delayedUpload)
					select {
					case <-runDelayedUpload:
					case <-req.Context().Done():
						return true
					}
				}
				response := httptest.NewRecorder()
				fake.mu.Lock()
				if req.Method == http.MethodDelete && req.URL.Path == objectPath {
					fake.requests = append(fake.requests, storageTestRequest{kind: "delete", name: object})
					live := fake.live[object]
					deletedBody = string(fake.objects[object][live])
					if live == 0 {
						storageTestHTTPError(response, http.StatusNotFound, "test list was already missing")
					} else {
						delete(fake.live, object)
						response.WriteHeader(http.StatusNoContent)
					}
				} else {
					fake.serveLocked(response, req)
				}
				statuses = append(statuses, response.Code)
				fake.mu.Unlock()
				if firstUpload {
					if response.Code != http.StatusPreconditionFailed {
						t.Errorf("delayed write returned HTTP %d, want a real 412 from the newer winner", response.Code)
					}
					close(lostWrite)
					select {
					case <-resetComplete:
					case <-req.Context().Done():
						return true
					}
				}
				for header, values := range response.Header() {
					w.Header()[header] = values
				}
				w.WriteHeader(response.Code)
				_, _ = response.Body.WriteTo(w)
				return true
			}

			type outcome struct {
				changed bool
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				changed, err := store.PublishSources(ctx, objectTestBucket, Sources{Revision: 4})
				done <- outcome{changed, err}
			}()
			await := func(stage <-chan struct{}, before string) {
				t.Helper()
				select {
				case <-stage:
				case early := <-done:
					t.Fatalf("delayed writer returned before %s: %+v", before, early)
				case <-ctx.Done():
					t.Fatalf("waiting for %s: %v", before, ctx.Err())
				}
			}
			await(delayedUpload, "its first conditional upload")
			if changed, err := store.PublishSources(ctx, objectTestBucket, Sources{Revision: 5}); !changed || err != nil {
				t.Fatalf("newer writer did not publish before the delayed request: changed=%t err=%v", changed, err)
			}
			close(runDelayedUpload)
			await(lostWrite, "the delayed write's conditional loss")
			if err := store.Client.Bucket(objectTestBucket).Object(object).Delete(ctx); err != nil {
				t.Fatalf("scheduler reset could not delete its current test list: %v", err)
			}
			close(resetComplete)
			var result outcome
			select {
			case result = <-done:
			case <-ctx.Done():
				t.Fatalf("delayed writer never completed after the scheduler reset: %v", ctx.Err())
			}

			fake.mu.Lock()
			actualStatuses := slices.Clone(statuses)
			live := fake.live[object]
			deleted := deletedBody
			fake.mu.Unlock()
			requests := fake.history()
			read := storageTestRequest{kind: "media", name: object}
			write := storageTestRequest{kind: "upload", name: object, generation: match}
			wantRequests := []storageTestRequest{read, read, write, write, {kind: "delete", name: object}, read}
			wantStatuses := []int{initialStatus, initialStatus, http.StatusOK, http.StatusPreconditionFailed, http.StatusNoContent, http.StatusNotFound}
			if len(requests) < len(wantRequests) || len(actualStatuses) < len(wantStatuses) ||
				!slices.Equal(requests[:len(wantRequests)], wantRequests) || !slices.Equal(actualStatuses[:len(wantStatuses)], wantStatuses) ||
				deleted != `{"revision":5,"sources":[]}` {
				t.Fatalf("fixture missed ordered loss, scheduler DELETE and retry: requests=%v statuses=%v deleted=%q", requests, actualStatuses, deleted)
			}
			if result.changed || result.err == nil || errors.Is(result.err, storage.ErrObjectNotExist) || live != 0 ||
				!slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) {
				t.Fatalf("delayed writer recreated the test list after scheduler deletion: changed=%t err=%v live=%d requests=%v statuses=%v", result.changed, result.err, live, requests, actualStatuses)
			}
			if changed, err := store.PublishSources(ctx, objectTestBucket, Sources{Revision: 1}); !changed || err != nil {
				t.Fatalf("the scheduler's fresh writer could not initialize the cleared list: changed=%t err=%v", changed, err)
			}
			list, _, err := store.ReadSources(ctx, objectTestBucket)
			if err != nil || list.Revision != 1 {
				t.Fatalf("read back the scheduler's new revision: %+v, %v", list, err)
			}
		})
	}
}
