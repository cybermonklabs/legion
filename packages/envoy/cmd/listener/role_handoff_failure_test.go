package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARoleHandOffThatFailedSaysWhetherItMayBeStored(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied)
	inProcess := fmt.Errorf("%w: nats: duplicate message id is in process", bus.ErrDuplicateInProcess)
	for _, row := range []struct {
		name   string
		tries  []error
		status int
		code   string
	}{
		{"denied while an earlier attempt was in process", []error{inProcess, denied}, http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"denied after a try that went unacknowledged", []error{fmt.Errorf("%w: %w", bus.ErrUnacknowledged, denied)}, http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"control: denied at once", []error{denied}, http.StatusForbidden, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			withPublishRoute(t, rig.deps)
			entry := legionAgentEntry("ses_handoff_failed", "INFRA-204", "tester")
			withLegionAgent(t, rig.deps, entry)
			var tries atomic.Int64
			rig.deps.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
				return bus.StoredAck{}, row.tries[tries.Add(1)-1]
			}
			answer := publishToRoleAs(t, rig.mux, entry.RoleToken)
			var body listenerwire.APIError
			_ = json.Unmarshal(answer.Body.Bytes(), &body)
			if int(tries.Load()) != len(row.tries) || answer.Code != row.status || body.Code != row.code {
				t.Fatalf("after %d tries the publish answered %d %s, want %d with code %q after %d", tries.Load(), answer.Code, answer.Body, row.status, row.code, len(row.tries))
			}
		})
	}
}

func TestARoleHandOffWhoseCopyIsUnreadNamesNoSessionThePrivateRuleHides(t *testing.T) {
	t.Parallel()
	const stopped = "ses_handoff_stopped"
	for _, row := range []struct {
		name, project string
		lineNamed     bool
	}{
		{"a session of a project the sender may not see", "PRIV", false},
		{"control: a session the sender sees, which the listener's line names", "PUB", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			entry := legionAgentEntry(stopped, "INFRA-204", "tester")
			withLegionAgent(t, rig.deps, entry)
			registerScoped(t, rig.deps.known, "named:"+row.project+":agent@example.com", []string{row.project}, stopped)
			rig.makePrivate(t, "PRIV")
			var tries atomic.Int64
			rig.deps.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
				tries.Add(1)
				return bus.StoredAck{Duplicate: true, Sequence: 1 << 40}, nil
			}
			const sender = "ses_handoff_sender"
			answer := rig.call(t, http.MethodPost, rig.namedToken(sender, "INFRA"), "/v1/messages/publish",
				fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"to the role's daemon"}`, contracts.RoleTopicPrefix+entry.RoleToken, sender))
			if tries.Load() != 1 || answer.Code != http.StatusServiceUnavailable {
				t.Fatalf("after %d hand-offs the publish answered %d %s, want 503 after one", tries.Load(), answer.Code, answer.Body)
			}
			if strings.Contains(answer.Body.String(), stopped) {
				t.Fatalf("the answer %d %s names %s, want no session in it", answer.Code, answer.Body, stopped)
			}
			lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeStoredCopyUnreadable)})
			if len(lines) != 1 {
				t.Fatalf("the publish wrote %d lines recorded %s, want one", len(lines), outcomeStoredCopyUnreadable)
			}
			if cause, _ := lines[0]["error"].(string); !strings.Contains(cause, "read sequence") || row.lineNamed && !strings.Contains(cause, stopped) {
				t.Fatalf("the publish's line holds %q, want the stored read's cause, naming %s: %t", cause, stopped, row.lineNamed)
			}
		})
	}
}

func TestARoleHandOffWhoseCopyIsUnreadAfterALostForwardNamesTheRead(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	withPublishRoute(t, rig.deps)
	const holder = "ses_handoff_unread_holder"
	entry := legionAgentEntry("ses_handoff_unread", "INFRA-204", "tester")
	withLegionAgent(t, rig.deps, entry)
	rig.register(t, holder, nil)
	grantRoleClaim(t, rig.mux, holder, entry.RoleToken, "", false)
	rig.deps.delivery.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
		if _, err := rig.deps.registry.Remove(testwait.Context(t), holder, []string{contracts.RoleTopicPrefix + entry.RoleToken}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
			t.Errorf("release role %s: %v", entry.RoleToken, err)
		}
		return nil, fmt.Errorf("%w: nats: connection closed", bus.ErrUnacknowledged)
	}
	rig.deps.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
		return bus.StoredAck{Duplicate: true, Sequence: 1 << 40}, nil
	}
	answer := publishToRoleAs(t, rig.mux, entry.RoleToken)
	var body listenerwire.APIError
	_ = json.Unmarshal(answer.Body.Bytes(), &body)
	if answer.Code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the publish answered %d %s, want 503 %s", answer.Code, answer.Body, listenerwire.CodeMaybeStored)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeStoredCopyUnreadable)}); len(lines) != 1 {
		t.Fatalf("the publish wrote %d lines recorded %s, want one naming the read that failed; it answered %s", len(lines), outcomeStoredCopyUnreadable, answer.Body)
	}
}

func publishToRoleAs(t *testing.T, mux http.Handler, role string) *httptest.ResponseRecorder {
	t.Helper()
	return inventoryMessageCall(t, mux, "publish", map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_handoff_sender", "message": "to the role's daemon",
	}, false, "")
}
