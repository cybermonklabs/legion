//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GoingRig struct {
	Server   *api.ServerForTest
	Database *store.Store
}

func (rig GoingRig) Record(t *testing.T, words string) going.GoingRequestForTest {
	t.Helper()
	request, err := api.ServerRecordGoingRequestForTest(rig.Server, context.Background(), apitest.GoingAsker, "TEST", words)
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	return request
}

func (rig GoingRig) Frames(t *testing.T, requestID string) []string {
	t.Helper()
	stored, _, err := api.ServerReadGoingStreamForTest(rig.Server, context.Background(), requestID, 0)
	if err != nil {
		t.Fatalf("read the run's frames: %v", err)
	}
	rendered := make([]string, 0, len(stored))
	for _, frame := range stored {
		data, err := json.Marshal(frame.Event.Data)
		if err != nil {
			t.Fatalf("marshal frame %d: %v", frame.Sequence, err)
		}
		rendered = append(rendered, fmt.Sprintf("%d %s %s", frame.Sequence, frame.Event.Name, data))
	}
	return rendered
}

func (rig GoingRig) Age(t *testing.T, requestID string, created, ends time.Duration) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update going_requests
		set created_at = now() - make_interval(secs => $2), ends_at = now() - make_interval(secs => $3)
		where id = $1::uuid
	`, requestID, created.Seconds(), ends.Seconds()); err != nil {
		t.Fatalf("age the run: %v", err)
	}
}

func (rig GoingRig) Stage(t *testing.T, requestID string, created, ends time.Time) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update going_requests set created_at = $2, ends_at = $3 where id = $1::uuid
	`, requestID, created, ends); err != nil {
		t.Fatalf("stage the run: %v", err)
	}
}
