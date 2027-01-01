package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestARoleClaimTakesANameThatEveryReplyPrefixReads(t *testing.T) {
	t.Parallel()
	const (
		longestName      = 255
		longestMachineID = 246
	)
	machine := strings.Repeat("m", longestMachineID)
	if bus.CheckListenerMachineID(machine) != nil || bus.CheckListenerMachineID(machine+"m") == nil {
		t.Fatalf("control: want %d bytes the longest machine id that Dispatch runs as", longestMachineID)
	}
	name := strings.Repeat("r", longestName)
	for _, row := range []struct{ name, role string }{
		{"a name alone", name},
		{"a name after its project", "NAME." + name},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_role_name_bound"
			rig := newConditionalClaimRig(t, sessionID)
			if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, row.role)); recorder.Code != http.StatusOK {
				t.Fatalf("the claim of a name of %d bytes: status %d, body %s; want 200", longestName, recorder.Code, recorder.Body.String())
			}
			path, err := bus.DialReplyPath([]string{testnats.URL(t)}, natsgrant.DispatchOutboxInbox(machine), nil, bus.WithName(t.Name()))
			if err != nil {
				t.Fatalf("dial the reply path of the longest machine id: %v", err)
			}
			t.Cleanup(path.Close)
			reader, err := path.OpenKeyReader(testwait.Context(t), bus.RoleClaimBucket)
			if err != nil {
				t.Fatalf("open the role bucket on the reply path: %v", err)
			}
			entry, err := reader.Get(row.role)
			if err != nil || !strings.Contains(string(entry.Value()), sessionID) {
				t.Fatalf("the reply path of the longest machine id reads the claim of a name of %d bytes as %v, %v; want the claim of %s", longestName, entry, err, sessionID)
			}

			longer := row.role + "r"
			recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, longer))
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the answer to the claim of a name of %d bytes: %v; body %s", longestName+1, err, recorder.Body.String())
			}
			if recorder.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, fmt.Sprintf("%d bytes", longestName)) || !slices.Equal(refusal.Expected, []string{"role"}) {
				t.Fatalf("the claim of a name of %d bytes: status %d, error %q, expected %v; want 400 naming the bound of %d bytes and the field role",
					longestName+1, recorder.Code, refusal.Error, refusal.Expected, longestName)
			}
			if revision := rig.bucketRevision(longer); revision != 0 {
				t.Fatalf("the refused claim of a name of %d bytes stands at revision %d, want none written", longestName+1, revision)
			}
		})
	}
	t.Run("a stored claim of a longer name", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_longer_role_name"
		longer := strings.Repeat("s", longestName+45)
		rig := newRoleClaimRenewalRigOn(t)
		rig.seed(longer, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
		rig.clock.Advance(contracts.SessionHeartbeat)

		rig.register(sessionID, holdingProcess)

		if renewed, want := rig.stored(longer).RenewedAt, rig.clock.Now().UnixMilli(); renewed != want {
			t.Fatalf("a registration renewed the claim of a name of %d bytes at %d, want its own moment, %d", len(longer), renewed, want)
		}
		routes := http.NewServeMux()
		registerV1Routes(routes, rig.deps, "test-machine", logging.New("test"))
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`, sessionID, contracts.RoleTopicPrefix+longer, holdingProcess))))
		if recorder.Code != http.StatusOK {
			t.Fatalf("the release of a name of %d bytes: status %d, body %s; want 200", len(longer), recorder.Code, recorder.Body.String())
		}
		if holder := rig.stored(longer).HolderSessionID; holder != "" {
			t.Fatalf("after its release a name of %d bytes is held by %q, want nobody", len(longer), holder)
		}
	})
}

func TestAMessageForARoleTooLongToClaimIsRefusedOnlyWhileNobodyHoldsIt(t *testing.T) {
	t.Parallel()
	const (
		principal   = "system:serviceaccount:dispatch:example-dispatch"
		target      = "ses_long_role_target"
		sender      = "ses_long_role_sender"
		longestName = 255
	)
	rig := newKnownSessionRig(t, answeredPublishes(t))
	useDispatchPrincipal(rig.deps, principal)
	wakes := reportWakes(t, rig.deps)
	client := rig.harness.client
	rig.register(t, target, nil)
	tooLong := func(letter string) string { return strings.Repeat(letter, longestName+1) }
	post := func(path, principal string, body map[string]any) *httptest.ResponseRecorder {
		request := postJSON(path, messageJSON(t, body, nil))
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), principal)))
		return recorder
	}
	publish := func(role string) *httptest.ResponseRecorder {
		return post("/v1/messages/publish", "", map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "message": "for the role",
		})
	}
	send := func(role string) *httptest.ResponseRecorder {
		return post("/v1/messages/send", principal, map[string]any{
			"target_session": target, "role": role, "source": "dispatch", "source_session": sender, "message": "for the role",
		})
	}
	keptFor := func(t *testing.T, role string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		var kept markedSendAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &kept); err != nil || recorder.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("a message for a role of %d bytes that a session can take: status %d, body %s; want 202 kept", len(role), recorder.Code, recorder.Body.String())
		}
		waitForKeptRoleMessage(t, client, role, kept.EventID)
	}

	t.Run("control: nobody holds a role of the longest name", func(t *testing.T) {
		role := strings.Repeat("a", longestName)
		keptFor(t, role, publish(role))
		keptFor(t, role, send(role))
	})
	t.Run("nobody holds it, and it is published to", func(t *testing.T) {
		role := tooLong("b")
		recorder := publish(role)
		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusNotFound || refusal.Reason != "unclaimed" {
			t.Fatalf("a publish to a role of %d bytes that nobody holds: status %d, body %s; want 404 unclaimed", len(role), recorder.Code, recorder.Body.String())
		}
		assertNothingKept(t, client, role)
	})
	t.Run("nobody holds it, and a send is marked with it", func(t *testing.T) {
		role := tooLong("c")
		recorder := send(role)
		refusal := requireRefusalNaming(t, "a send marked with a role that nobody holds or can claim", recorder.Code, recorder.Body.String(), http.StatusBadRequest, "role")
		if !strings.Contains(refusal.Error, fmt.Sprintf("%d bytes", longestName)) {
			t.Errorf("the refusal reads %q, want it to name the bound of %d bytes", refusal.Error, longestName)
		}
		assertNothingKept(t, client, role)
		requireNoWake(t, rig.deps.wakes, wakes, wakeKindRole, role)
	})
	t.Run("nobody holds it, and its message comes on the role's own subject", func(t *testing.T) {
		role := tooLong("d")
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "long-role-lane")
		if _, _, _, live := resolveCoreRoleHolder(*rig.deps.delivery, item, role, item.Topic, 1); live {
			t.Fatalf("control: a role of %d bytes that nobody claimed has a live holder", len(role))
		}
		assertNothingKept(t, client, role)
	})
	t.Run("a stored claim's holder is live", func(t *testing.T) {
		role, holder := tooLong("e"), "ses_long_role_live"
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		recorder := publish(role)
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.Holder != holder {
			t.Fatalf("a publish to a role of %d bytes that %s holds live: status %d, body %s; want 200 naming it", len(role), holder, recorder.Code, recorder.Body.String())
		}
		keptFor(t, role, send(role))
	})
	t.Run("a stored claim's holder has gone", func(t *testing.T) {
		role, holder := tooLong("f"), "ses_long_role_gone"
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		if err := rig.deps.sessions.Delete(testwait.Context(t), holder); err != nil {
			t.Fatalf("end %s's session: %v", holder, err)
		}
		keptFor(t, role, publish(role))
		keptFor(t, role, send(role))
	})
}
