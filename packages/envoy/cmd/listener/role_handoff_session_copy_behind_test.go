package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type sessionTakenRole struct {
	observer  *listenerDeps
	role      string
	heardNext <-chan contracts.Envelope
}

func takeRoleThroughAnotherListener(t *testing.T, stopped, next string, behind bool) sessionTakenRole {
	t.Helper()
	claimant, observer := trailingListeners(t)
	onStillClock(claimant, clocktest.New(time.Now()))
	observer.confirmed = newConfirmedRecord(t)
	entry := legionAgentEntry(stopped, "INFRA-206", "reviewer")
	withLegionAgent(t, observer, entry)
	claimRole(t, claimant, stopped, entry.RoleToken)
	if err := claimant.sessions.Delete(context.Background(), stopped); err != nil {
		t.Fatalf("remove %s's session record: %v", stopped, err)
	}
	heardNext := startStandIn(t, testnats.URL(t), next)
	claimRole(t, claimant, next, entry.RoleToken)
	if behind {
		behindForSession(t, observer, next)
	} else if _, err := observer.sessions.Get(next); err == nil {
		t.Fatalf("the observer's session cache holds %s, so the resolutions' reads of the bucket are not under test", next)
	}
	return sessionTakenRole{observer: observer, role: entry.RoleToken, heardNext: heardNext}
}

func (taken sessionTakenRole) requireNoHandoff(t *testing.T, stopped, next string) {
	t.Helper()
	if count, _ := handoffs(t, taken.observer.client, stopped); count != 0 {
		t.Fatalf("the stream holds %d hand-offs for %s, want none: %s took %s over and holds it live, so the message is its", count, stopped, next, taken.role)
	}
}

func (taken sessionTakenRole) requireReachedNext(t *testing.T, next, eventID string) {
	t.Helper()
	if heard := testwait.Receive(t, "the session "+next+" that took the role to receive the role message "+eventID, taken.heardNext); heard.EventID != eventID {
		t.Fatalf("the session %s that took the role received %s, want the role message %s", next, heard.EventID, eventID)
	}
}

func TestARolePublishReachesTheSessionThatTookTheRoleFromAStoppedAgentWhileTheSessionsCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind bool
		status int
		kept   bool
	}{
		{"the session bucket's copy is behind the new holder's registration", true, http.StatusAccepted, true},
		{"control: the session bucket's copy is current", false, http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stopped, next = "ses_publish_sessions_behind_stopped", "ses_publish_sessions_behind_next"
			taken := takeRoleThroughAnotherListener(t, stopped, next, tc.behind)

			encoded, err := json.Marshal(roleMessage(taken.role, "ses_publish_sessions_behind_sender", "what did the review find?"))
			if err != nil {
				t.Fatal(err)
			}
			recorder, _ := publishThrough(taken.observer, string(encoded))
			taken.requireNoHandoff(t, stopped, next)
			var answer keptPublishAnswer
			if recorder.Code != tc.status || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.Kept != tc.kept {
				t.Fatalf("a publish to %s after %s took the role over from %s: status %d, body %s; want %d with kept %t",
					taken.role, next, stopped, recorder.Code, recorder.Body.String(), tc.status, tc.kept)
			}
			taken.requireReachedNext(t, next, answer.EventID)
		})
	}
}

func TestAMarkedSendReachesTheSessionThatTookTheRoleFromAStoppedAgentWhileTheSessionsCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the session bucket's copy is behind the new holder's registration", true},
		{"control: the session bucket's copy is current", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stopped, next = "ses_marked_sessions_behind_stopped", "ses_marked_sessions_behind_next"
			const principal = "system:serviceaccount:dispatch:example-dispatch"
			taken := takeRoleThroughAnotherListener(t, stopped, next, tc.behind)
			useDispatchPrincipal(taken.observer, principal)
			mux := http.NewServeMux()
			mux.Handle("/v1/messages/send", sendHandler(taken.observer, logging.New("test")))

			got := sendMarkedByDispatch(t, mux, principal, stopped, taken.role, "what did the review find?")
			taken.requireNoHandoff(t, stopped, next)
			if got.status != http.StatusAccepted || !got.Kept {
				t.Fatalf("a send marked with %s to %s after %s took the role over: status %d, body %s; want 202 kept for %s",
					taken.role, stopped, next, got.status, got.raw, next)
			}
			taken.requireReachedNext(t, next, got.EventID)
		})
	}
}

func TestAMarkedSendWithKeepForReachesItsLiveTargetWhileTheSessionsCopyIsBehind(t *testing.T) {
	t.Parallel()
	const stopped, target = "ses_marked_keep_behind_stopped", "ses_marked_keep_behind_target"
	taken := takeRoleThroughAnotherListener(t, stopped, target, true)
	if _, state := taken.observer.sessions.Lookup(target); state == session.Live {
		t.Fatalf("the observer already sees %s live in its cache", target)
	}
	post := keepFrameRoutes(t, taken.observer)
	response := post("send", map[string]any{
		"role": taken.role, "target_session": target, "source": "dispatch",
		"message": "what did the review find?", "keep_for": "3h",
	})
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK ||
		answer.Recipient != target || answer.RecipientState != session.Live {
		t.Fatalf("marked send to %s: status %d, body %s (%v); want 200 naming the live recipient", target, response.Code, response.Body.String(), err)
	}
	taken.requireReachedNext(t, target, answer.EventID)
	taken.requireNoHandoff(t, stopped, target)
}
