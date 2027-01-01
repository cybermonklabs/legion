//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

// GoingCall is the request that one call of a going action makes, and the catalogue row it takes.
type GoingCall struct {
	Route core.GoingRoute
	Path  string
	Body  map[string]any
}

// GoingCallOf is the request of a call that session makes of action, at the catalogue's row that
// the arguments fill.
func GoingCallOf(catalogue core.GoingCatalogue, action string, arguments map[string]any, session string) (GoingCall, error) {
	entry, held := catalogue.Lookup(action)
	if !held {
		return GoingCall{}, fmt.Errorf("the catalogue holds no action %s", action)
	}
	given := make(goingtools.Arguments, len(arguments))
	for name, value := range arguments {
		if err := given.Put(name, value); err != nil {
			return GoingCall{}, fmt.Errorf("%s: encode the argument %s: %w", action, name, err)
		}
	}
	if reason := cmp.Or(core.CheckGoingArguments(entry.Request, given), going.CheckGoingOneOf(action, given)); reason != "" {
		return GoingCall{}, fmt.Errorf("%s: %s", action, reason)
	}
	route, path, chosen := going.ChooseGoingRoute(entry, given, session)
	if !chosen {
		return GoingCall{}, fmt.Errorf("%s: %s", action, going.GoingNoRouteReason(entry))
	}
	call := GoingCall{Route: route, Path: path}
	if err := json.Unmarshal(going.GoingRequestBody(entry, route, given).JSON(), &call.Body); err != nil {
		return GoingCall{}, fmt.Errorf("%s: read its body: %w", action, err)
	}
	return call, nil
}
