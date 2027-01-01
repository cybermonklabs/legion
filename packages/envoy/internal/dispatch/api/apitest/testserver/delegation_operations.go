//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *DelegationAPIRig) RequireRecordedOperation(t *testing.T, operation apitest.DelegationOperation, response *httptest.ResponseRecorder) string {
	t.Helper()
	status := http.StatusCreated
	if operation.Kind == "resolution" {
		status = http.StatusOK
	}
	apitest.RequireDelegationStatus(t, operation.Name, response, status)
	var written struct {
		ID         string       `json:"id"`
		Author     model.Actor  `json:"author"`
		Resolved   bool         `json:"resolved"`
		ResolvedBy *model.Actor `json:"resolved_by"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil || written.ID == "" {
		t.Fatalf("decode %s's write: %s (%v)", operation.Name, response.Body.String(), err)
	}
	if operation.Kind == "resolution" {
		if !written.Resolved || written.ResolvedBy == nil {
			t.Fatalf("resolution = %s; want resolved_by", response.Body.String())
		}
		rig.RequireActor(t, operation.Name+" response resolver", *written.ResolvedBy)
		if written.Author.Kind != "user" || written.Author.ID != "alice" {
			t.Fatalf("resolution replaced the original author: %+v", written.Author)
		}
	} else {
		rig.RequireActor(t, operation.Name+" response", written.Author)
	}

	path := "/api/v1/comments/" + written.ID
	if operation.Kind == "message" {
		path = "/api/v1/messages/" + written.ID
	}
	read := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireDelegationStatus(t, operation.Name+" read", read, http.StatusOK)
	var thread struct {
		Comment struct {
			Author     model.Actor  `json:"author"`
			ResolvedBy *model.Actor `json:"resolved_by"`
		} `json:"comment"`
		Message model.Message   `json:"message"`
		Replies []model.Message `json:"replies"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &thread); err != nil {
		t.Fatal(err)
	}
	switch operation.Kind {
	case "resolution":
		if thread.Comment.ResolvedBy == nil {
			t.Fatalf("resolution read has no resolver: %s", read.Body.String())
		}
		rig.RequireActor(t, operation.Name+" read resolver", *thread.Comment.ResolvedBy)
	case "message":
		actor, found := thread.Message.Author, thread.Message.ID == written.ID
		for _, reply := range thread.Replies {
			if reply.ID == written.ID {
				actor, found = reply.Author, true
			}
		}
		if !found {
			t.Fatalf("message read omitted %s: %s", written.ID, read.Body.String())
		}
		rig.RequireActor(t, operation.Name+" read", actor)
	default:
		rig.RequireActor(t, operation.Name+" read", thread.Comment.Author)
	}
	rig.RequireOperationEvent(t, operation, written.ID)
	return written.ID
}

func (rig *DelegationAPIRig) RequireOperationEvent(t *testing.T, operation apitest.DelegationOperation, id string) json.RawMessage {
	t.Helper()
	const profiledCase = "TestDelegationForbiddenOperations/strict_primary_and_secondary_project_targets"
	profile := strings.HasPrefix(t.Name(), profiledCase+"/")
	var started time.Time
	if profile {
		pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("dispatch_case", profiledCase, "delegation_phase", "read event log")))
		started = time.Now()
	}
	read := rig.AsPerson(t, http.MethodGet, "/api/v1/events/log?limit=1000", nil)
	if profile {
		httpTime := time.Since(started)
		pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("dispatch_case", profiledCase, "delegation_phase", "decode and match event")))
		started := time.Now()
		defer func() {
			t.Logf("strict delegation event verification: HTTP=%d decode_match=%d bytes=%d", httpTime.Nanoseconds(), time.Since(started).Nanoseconds(), read.Body.Len())
			pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("dispatch_case", profiledCase)))
		}()
	}
	apitest.RequireDelegationStatus(t, operation.Name+" event log", read, http.StatusOK)
	logged := apitest.DecodeBody[[]struct {
		Type    string          `json:"type"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}](t, read)
	for _, event := range logged {
		if event.Type != operation.Event {
			continue
		}
		var payload struct {
			ID         string       `json:"id"`
			Author     model.Actor  `json:"author"`
			ResolvedBy *model.Actor `json:"resolved_by"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ID != id {
			continue
		}
		rig.RequireActor(t, operation.Name+" event actor", event.Actor)
		if operation.Kind == "resolution" {
			if payload.ResolvedBy == nil {
				t.Fatalf("resolution event has no resolved_by: %s", event.Payload)
			}
			rig.RequireActor(t, operation.Name+" event resolver", *payload.ResolvedBy)
		} else {
			rig.RequireActor(t, operation.Name+" event payload author", payload.Author)
		}
		return event.Payload
	}
	t.Fatalf("no %s event for %s in %s", operation.Event, id, read.Body.String())
	return nil
}
