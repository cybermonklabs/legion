//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

//nolint:paralleltest // it resets and backdates knownBucketNotOpenWarnings, the one package-level memory of when the listener last warned that the known-session bucket is not open, which every registration through such a listener reads and writes (warnKnownBucketNotOpen).
func TestARegistrationThroughAListenerWhoseKnownSessionBucketIsNotOpenIsAdmittedWithAWarning(t *testing.T) {
	const line = "listener registered a session with no principal recorded"
	rig := newGateRig(t)
	routeClock := clocktest.Held()
	rig.deps.clock = routeClock
	token := rig.personToken(gateClaimant, gatePerson)
	rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
	rig.registerOn(t, token, gateClaimant)
	open := rig.deps.known
	rig.deps.known = &session.KnownSessions{}
	t.Cleanup(func() { rig.deps.known = open })
	knownBucketNotOpenWarnings.mu.Lock()
	knownBucketNotOpenWarnings.last, knownBucketNotOpenWarnings.held = time.Time{}, 0
	knownBucketNotOpenWarnings.mu.Unlock()
	before, found, err := open.Read(testwait.Context(t), gateClaimant)
	if err != nil || !found || before.Principal != "person:"+gatePerson {
		t.Fatalf("%s's record before the registrations = %+v, found %t, %v; the case needs it naming person:%s", gateClaimant, before, found, err, gatePerson)
	}
	logged := func() []string {
		var lines []string
		for _, entry := range strings.Split(rig.harness.logs.String(), "\n") {
			if strings.Contains(entry, line) {
				lines = append(lines, entry)
			}
		}
		return lines
	}
	registerWarned := func(t *testing.T, title string) {
		t.Helper()
		recorder := rig.registerTitled(t, token, gateClaimant, title)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the registration answered %d %s; want 200", recorder.Code, recorder.Body.String())
		}
		var answer listenerwire.SubscribeResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the registration's answer %s: %v", recorder.Body.String(), err)
		}
		if !slices.Contains(answer.Warnings, knownBucketNotOpenWarning) {
			t.Errorf("the registration's warnings are %q; want %q", answer.Warnings, knownBucketNotOpenWarning)
		}
		if entry, err := rig.harness.sessions.Get(gateClaimant); err != nil || entry.Title != title {
			t.Errorf("the session's entry after the registration = %+v, %v; want the title %q", entry, err, title)
		}
	}

	t.Run("case: each registration is admitted with the warning, and writes no record", func(t *testing.T) {
		registerWarned(t, "registered with the bucket shut")
		registerWarned(t, "a heartbeat with the bucket shut")
		after, found, err := open.Read(testwait.Context(t), gateClaimant)
		if err != nil || !found || after.Principal != before.Principal || after.LastSeen != before.LastSeen || after.Title != before.Title {
			t.Errorf("%s's record after the registrations = %+v, found %t, %v; want it as it was, %+v", gateClaimant, after, found, err, before)
		}
	})
	t.Run("case: the listener logs the registrations once a minute, counting what it held back", func(t *testing.T) {
		if lines := logged(); len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], `"held_back":0`) {
			t.Fatalf("the listener logged %q for two registrations within a minute; want one WARN line holding back none", lines)
		}
		routeClock.Advance(2 * time.Minute)
		registerWarned(t, "registered a minute later")
		if lines := logged(); len(lines) != 2 || !strings.Contains(lines[1], `"held_back":1`) {
			t.Errorf("the listener logged %q once a minute had passed; want a second line holding back one", lines)
		}
	})
	t.Run("case: a claim naming the session it replaces stands, warns why, and hands nothing over", func(t *testing.T) {
		warning, warned := gateWarning(rig.claimOn(t, token))
		if !warned || !strings.Contains(warning, knownBucketNotOpenRefusal) {
			t.Errorf("the claim's warning is %q; want one naming %s and saying %q", warning, gateReplaced, knownBucketNotOpenRefusal)
		}
		if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
			t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
		}
	})
	t.Run("control: a registration through the store whose bucket is open records its principal, with no such warning", func(t *testing.T) {
		rig.deps.known = open
		recorder := rig.registerTitled(t, token, gateClaimant, "registered with the bucket open")
		if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), "is not recorded, since this listener's known-session bucket") {
			t.Fatalf("the registration answered %d %s; want 200 with no warning of a shut bucket", recorder.Code, recorder.Body.String())
		}
		after, found, err := open.Read(testwait.Context(t), gateClaimant)
		if err != nil || !found || after.Title != "registered with the bucket open" || after.Principal != "person:"+gatePerson || !after.PrincipalRecorded {
			t.Errorf("%s's record after the registration = %+v, found %t, %v; want it written, naming person:%s", gateClaimant, after, found, err, gatePerson)
		}
	})
	t.Run("case: a session that registered with the bucket shut over a record another person's admission cleared is refused", func(t *testing.T) {
		const shut, role = "ses_gate_registered_shut_cleared", "gate-shut-cleared-role"
		shutToken := rig.personToken(shut, gatePerson)
		rig.deps.known = open
		if recorder := rig.registerTitled(t, shutToken, shut, "registered with the bucket open"); recorder.Code != http.StatusOK {
			t.Fatalf("%s's registration with the bucket open answered %d %s; want 200", shut, recorder.Code, recorder.Body.String())
		}
		open.SetRegistrationWriteFault(func(_ context.Context, id string, _ []byte) error {
			if id != shut {
				return nil
			}
			return bus.ErrRefused
		})
		rig.registerTitled(t, rig.personToken(shut, gateOther), shut, "registered as another person")
		open.SetRegistrationWriteFault(nil)
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || !found || record.Principal != "" || record.PrincipalRecorded {
			t.Fatalf("%s's record after another person's registration whose record write the bucket refused = %+v, found %t, %v; the case needs one whose principal that registration's admission cleared", shut, record, found, err)
		}

		rig.deps.known = &session.KnownSessions{}
		recorder := rig.registerTitled(t, shutToken, shut, "registered with the bucket shut")
		var registered listenerwire.SubscribeResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &registered) != nil || !slices.Contains(registered.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("%s's registration with the bucket shut answered %d %s; want 200 with the warning %q", shut, recorder.Code, recorder.Body.String(), knownBucketNotOpenWarning)
		}
		rig.deps.known = open
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || !found || record.Principal != "" || record.PrincipalRecorded {
			t.Fatalf("%s's record after its registration with the bucket shut = %+v, found %t, %v; the case needs the cleared one, naming no principal", shut, record, found, err)
		}

		claim, err := json.Marshal(map[string]any{"session_id": gateClaimant, "role": role, "previous_session_id": shut})
		if err != nil {
			t.Fatal(err)
		}
		recorder = rig.postOn(t, token, "/v1/roles/set", string(claim))
		var answer roleSetResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil {
			t.Fatalf("%s claims %s naming %s: status %d %s; want 200", gateClaimant, role, shut, recorder.Code, recorder.Body.String())
		}
		want := "no message of " + shut + " is handed over to this session: the record of " + shut + " names no principal that a registration through a listener of this build recorded"
		if !slices.Contains(answer.Warnings, want) {
			t.Errorf("the claim's warnings are %q; want %q", answer.Warnings, want)
		}
		if n := rig.handoverRecords(t, role, shut, gateClaimant); n != 0 {
			t.Errorf("role %s holds %d handover records from %s to %s; want none", role, n, shut, gateClaimant)
		}
	})
	t.Run("case: a session that registered with the bucket shut has no record after an interest change, so a claim naming it is pending", func(t *testing.T) {
		const shut, role, topic = "ses_gate_registered_shut", "gate-shut-role", "notifications.team.gate-shut"
		shutToken := rig.personToken(shut, gatePerson)
		rig.deps.known = &session.KnownSessions{}
		registration, err := json.Marshal(map[string]any{
			"session_id":      shut,
			"self_subscribed": true,
			"title":           "registered with the bucket shut",
			"topics":          []string{topic},
			"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + shut},
		})
		if err != nil {
			t.Fatal(err)
		}
		recorder := rig.postOn(t, shutToken, "/v1/interests/subscribe", string(registration))
		var registered listenerwire.SubscribeResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &registered) != nil || !slices.Contains(registered.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("%s's registration with the bucket shut answered %d %s; want 200 with the warning %q", shut, recorder.Code, recorder.Body.String(), knownBucketNotOpenWarning)
		}
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || found {
			t.Fatalf("%s's record after its registration with the bucket shut = %+v, found %t, %v; the case needs none", shut, record, found, err)
		}

		rig.deps.known = open
		change, err := json.Marshal(map[string]any{"session_id": shut, "topics": []string{topic}})
		if err != nil {
			t.Fatal(err)
		}
		if recorder := rig.postOn(t, shutToken, "/v1/interests/unsubscribe", string(change)); recorder.Code != http.StatusOK {
			t.Fatalf("%s's interest change answered %d %s; want 200", shut, recorder.Code, recorder.Body.String())
		}
		if record, found, err := open.Read(testwait.Context(t), shut); err != nil || found {
			t.Fatalf("%s's record after its interest change = %+v, found %t, %v; want none: a write that is no registration creates no record", shut, record, found, err)
		}

		claim, err := json.Marshal(map[string]any{"session_id": gateClaimant, "role": role, "previous_session_id": shut})
		if err != nil {
			t.Fatal(err)
		}
		recorder = rig.postOn(t, token, "/v1/roles/set", string(claim))
		var answer roleSetResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil {
			t.Fatalf("%s claims %s naming %s: status %d %s; want 200", gateClaimant, role, shut, recorder.Code, recorder.Body.String())
		}
		if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, shut) }) ||
			slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, "no message of "+shut) }) {
			t.Errorf("the claim's warnings are %q; want one naming %s that does not refuse its handover", answer.Warnings, shut)
		}
		if n := rig.handoverRecords(t, role, shut, gateClaimant); n != 1 {
			t.Errorf("role %s holds %d handover records from %s to %s; want exactly one, pending", role, n, shut, gateClaimant)
		}
	})
}
