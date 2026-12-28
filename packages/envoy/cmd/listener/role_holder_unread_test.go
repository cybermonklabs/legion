package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnAnswerWhoseReadOfTheRolesHolderFailedNamesTheRoleAlone(t *testing.T) {
	t.Parallel()
	const holder, caller, role = "ses_unread_holder", "ses_unread_holder_caller", "unread-holder"
	body := func(fields map[string]any) string {
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	marked := func(fields map[string]any) *http.Request {
		request := postJSON("/v1/messages/send", body(fields))
		return request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
	}
	for _, row := range []struct {
		name     string
		request  func() *http.Request
		read     sessionRead
		answered int32
	}{
		{"GET /v1/roles/<role>", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil)
		}, directGet, 0},
		{"a soft POST /v1/roles/set", func() *http.Request {
			return postJSON("/v1/roles/set", body(map[string]any{"session_id": caller, "role": role, "soft": true}))
		}, leaderRead, 0},
		{"a soft POST /v1/roles/set naming the session it replaces", func() *http.Request {
			return postJSON("/v1/roles/set", body(map[string]any{"session_id": caller, "role": role, "soft": true, "previous_session_id": holder}))
		}, leaderRead, 0},
		{"a publish to the role", func() *http.Request {
			return postJSON("/v1/messages/publish", body(map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": caller, "message": "to the role"}))
		}, directGet, 0},
		{"a marked send to a session the role's claim does not name", func() *http.Request {
			return marked(map[string]any{"target_session": caller, "role": role, "source": "dispatch", "message": "to the role"})
		}, leaderRead, 0},
		{"a marked send to keep for the stopped session the role's claim names", func() *http.Request {
			return marked(map[string]any{"target_session": holder, "role": role, "source": "dispatch", "message": "to the role", "keep_for": "3h"})
		}, leaderRead, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			rig.register(t, caller, nil)
			claimRoles(t, rig.harness.registry, holder, role)
			var reads atomic.Int32
			began := stallSessionReadsWhen(t, rig.deps.consumers, rig.harness.sessions, func(read stalledRead) bool {
				return read.key == holder && reads.Add(1) > row.answered
			})
			fake := clocktest.New(time.Now())
			rig.deps.clock = fake
			logged := len(rig.harness.logs.String())

			recorder := pastStalledRead(t, fake, began, holder, row.read, serveOnItsOwn(rig.mux, row.request()), row.name)

			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
				t.Errorf("status %d, Retry-After %q, body %s; want the 503 with Retry-After 1 of a bus that did not answer", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
			}
			if want := busUnansweredPrefix + ": read the holder session of role " + role; refusal.Error != want {
				t.Errorf("the answer says %q, want %q", refusal.Error, want)
			}
			if raw := recorder.Body.String(); strings.Contains(raw, holder) || strings.Contains(raw, "holder_epoch") {
				t.Errorf("the answer %s names %s or an epoch, want neither: the read that tells who holds the role failed", raw, holder)
			}
			requireUnreadHolderLogged(t, rig.harness.logs.String()[logged:], role, holder)
		})
	}
}

func requireUnreadHolderLogged(t *testing.T, logs, role, holder string) {
	t.Helper()
	for line := range strings.Lines(logs) {
		var record struct {
			Role   string `json:"role"`
			Holder string `json:"holder_session_id"`
			Error  string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Role == role && record.Holder == holder && strings.Contains(record.Error, context.DeadlineExceeded.Error()) {
			return
		}
	}
	t.Errorf("no log line names role %s, its holder %s and the read's failure, so nobody can tell which session was not read:\n%s", role, holder, logs)
}
