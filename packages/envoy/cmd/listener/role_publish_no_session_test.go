package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	natsgo "github.com/nats-io/nats.go"
)

func noSessionPublish(role, message string) string {
	return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","message":"` + message + `"}`
}

func requireDeliveredTo(t *testing.T, d *listenerDeps, frames <-chan contracts.Envelope, role, holder, body string) {
	t.Helper()
	recorder, answer := publishToRole(t, d, role, body)
	if recorder.Code != http.StatusOK || answer.Kept || answer.Holder != holder {
		t.Fatalf("the publish with no source session answered %d %s, want 200 naming the live holder %s with nothing kept",
			recorder.Code, recorder.Body.String(), holder)
	}
	if frame := expectFrames(t, frames, 1)[0]; frame.EventID != answer.EventID {
		t.Fatalf("the holder was forwarded event %s, want the answered %s", frame.EventID, answer.EventID)
	}
	if count := storedForwards(t, d.client, contracts.LegacyAgentSubject(holder)); count != 1 {
		t.Fatalf("the stream holds %d messages on %s's agent subject, want the one forward of the publish", count, holder)
	}
	noFurtherFrame(t, d.client.Conn, holder, frames)
	assertNothingKept(t, d.client, role)
}

func TestAPublishWithNoSourceSessionToAHeldRoleIsDelivered(t *testing.T) {
	t.Parallel()
	d, _, _ := heldSessionKeptRoleDeps(t)
	const role, holder = "no-session-held", "ses_no_session_held"
	claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
	frames := startStandIn(t, testnats.URL(t), holder)
	requireDeliveredTo(t, d, frames, role, holder, noSessionPublish(role, "for the live holder"))
}

func TestAPublishWithNoSourceSessionToARoleWithNoLiveHolderIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		role     string
		holder   string
		register func(t *testing.T, d *listenerDeps, held *clocktest.Fake, holder string)
		reason   roles.State
		state    session.State
	}{
		{
			name:     "nobody claims the role",
			role:     "no-session-unclaimed",
			register: func(*testing.T, *listenerDeps, *clocktest.Fake, string) {},
			reason:   roles.Unclaimed,
		},
		{
			name:     "the holder is gone",
			role:     "no-session-gone",
			holder:   "ses_no_session_gone",
			register: func(*testing.T, *listenerDeps, *clocktest.Fake, string) {},
			reason:   roles.Lapsed,
			state:    session.Gone,
		},
		{
			name:   "the holder is unresponsive",
			role:   "no-session-unresponsive",
			holder: "ses_no_session_unresponsive",
			register: func(t *testing.T, d *listenerDeps, held *clocktest.Fake, holder string) {
				t.Helper()
				storeSessionHeartbeat(t, d.client, holder, held.Now().Add(-(session.LiveWindow + time.Minute)))
			},
			reason: roles.Lapsed,
			state:  session.Unresponsive,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, client, held := heldSessionKeptRoleDeps(t)
			tc.register(t, d, held, tc.holder)
			if tc.holder != "" {
				if _, _, err := d.registry.SetRole(tc.holder, "test-machine", tc.role, false); err != nil {
					t.Fatalf("claim %s for %s: %v", tc.role, tc.holder, err)
				}
			}
			probe := exceptionProbe(t, client)

			recorder, _ := publishThrough(d, noSessionPublish(tc.role, "nobody can take this now"))

			if recorder.Code != http.StatusNotFound {
				t.Fatalf("the publish with no source session to %s answered %d %s, want 404 with nothing kept",
					tc.role, recorder.Code, recorder.Body.String())
			}
			var refusal listenerwire.RoleRefusal
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
			}
			if refusal.Reason != tc.reason || refusal.Holder != tc.holder || refusal.HolderState != tc.state {
				t.Fatalf("the refusal is %s, want reason %s naming holder %q in state %q", recorder.Body.String(), tc.reason, tc.holder, tc.state)
			}
			for _, words := range []string{tc.role, "nothing was kept", "source_session", "no notice"} {
				if !strings.Contains(refusal.Error, words) {
					t.Fatalf("the refusal's error is %q, want it to name %q: the role, that nothing was kept, and why", refusal.Error, words)
				}
			}
			if strings.Contains(recorder.Body.String(), `"kept"`) {
				t.Fatalf("the refusal %s carries a kept field, want none", recorder.Body.String())
			}
			message, err := probe.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("the refusal raised no exception: %v", err)
			}
			var exception contracts.Envelope
			if err := json.Unmarshal(message.Data, &exception); err != nil {
				t.Fatalf("decode the exception envelope: %v", err)
			}
			if payload := exceptionPayloadOf(t, exception); payload.Reason != string(tc.reason) || payload.RecipientSession != tc.holder {
				t.Fatalf("the exception payload = %+v, want reason %s naming %q", payload, tc.reason, tc.holder)
			}
			assertNothingKept(t, client, tc.role)
			if held, err := d.registry.RoleHolder(tc.role); err != nil || held != tc.holder {
				t.Fatalf("the role's claim after the refusal = %q, %v; want %q, untouched", held, err, tc.holder)
			}
		})
	}
}

func TestARefusedPublishToABareRoleNameNamesWhereTheRoleIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		roles []string
		held  string
	}{
		{"nobody holds a role of the name", []string{"ACME.tester"}, ""},
		{"one project's role is held", []string{"ACME.tester", "ACME.reviewer"},
			"; a role of this name is held as notifications.role.ACME.reviewer"},
		{"two projects' roles are held", []string{"INFRA.reviewer", "ACME.reviewer"},
			"; a role of this name is held as notifications.role.ACME.reviewer and as notifications.role.INFRA.reviewer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := heldSessionKeptRoleDeps(t)
			for i, role := range row.roles {
				claimRoleInView(t, d, fmt.Sprintf("ses_bare_name_%d", i), role)
			}
			recorder, _ := publishThrough(d, noSessionPublish("reviewer", "please review"))
			requireBareRoleRefusal(t, recorder, row.held)
		})
	}
}

func claimRoleInView(t *testing.T, d *listenerDeps, holder, role string) {
	t.Helper()
	claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
	awaitRoleInView(t, d, holder, role)
}

func awaitRoleInView(t *testing.T, d *listenerDeps, holder, role string) {
	t.Helper()
	testwait.Eventually(t, "the listener's copy of the claims to name "+holder+" for "+role, func() bool {
		held, err := d.registry.RolesHeldBy(holder)
		return err == nil && slices.Contains(held, role)
	})
}

func requireBareRoleRefusal(t *testing.T, recorder *httptest.ResponseRecorder, held string) {
	t.Helper()
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusNotFound {
		t.Fatalf("the publish to a bare role name answered %d %s (%v), want 404", recorder.Code, recorder.Body.String(), err)
	}
	if said, _, _ := strings.Cut(refusal.Error, "; nothing was kept"); said != "no holder for role reviewer"+held {
		t.Fatalf("the refusal says %q, want %q", said, "no holder for role reviewer"+held)
	}
}

func TestAPublishWithNoSourceSessionKeepsForTheNextHolderWhenEnabled(t *testing.T) {
	t.Parallel()
	const (
		role    = "no-session-unclaimed"
		holder  = "ses_no_session_next_holder"
		message = "keep this for the next holder"
	)
	yes, no := true, false
	for _, tc := range []struct {
		name       string
		role       string
		handoff    *bool
		wantStatus int
	}{
		{name: "unclaimed", role: role, wantStatus: http.StatusAccepted},
		{name: "stopped agent with handoff omitted", role: finishedLegionRole, wantStatus: http.StatusAccepted},
		{name: "stopped agent with handoff true", role: finishedLegionRole, handoff: &yes, wantStatus: http.StatusOK},
		{name: "stopped agent with handoff false", role: finishedLegionRole, handoff: &no, wantStatus: http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, client := keptRoleDeps(t)
			d.keepRoleWithoutSourceSession = true
			if tc.role == finishedLegionRole {
				withFinishedHandoff(t, d)
			}
			body, err := json.Marshal(listenerwire.PublishRequest{
				Topic: contracts.RoleTopicPrefix + tc.role,
				MessageBody: listenerwire.MessageBody{
					Source: "agent", Message: message, Handoff: tc.handoff,
				},
			})
			if err != nil {
				t.Fatalf("encode publish: %v", err)
			}
			recorder, _ := publishThrough(d, string(body))
			if recorder.Code != tc.wantStatus {
				t.Fatalf("publish with no source session answered %d %s, want %d",
					recorder.Code, recorder.Body.String(), tc.wantStatus)
			}
			var answer listenerwire.PublishResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode publish answer: %v", err)
			}
			if tc.wantStatus == http.StatusOK {
				count, data := handoffs(t, client, finishedRoleSession)
				if answer.Kept || answer.Recipient != finishedRoleSession || count != 1 {
					t.Fatalf("publish answered %s and stored %d hand-offs, want one hand-off to %s and nothing kept",
						recorder.Body.String(), count, finishedRoleSession)
				}
				if wire := decodeHandoff(t, data); wire.TargetSession != finishedRoleSession || wire.RoleToken != tc.role {
					t.Fatalf("stored hand-off targets %s for role %s, want %s for role %s",
						wire.TargetSession, wire.RoleToken, finishedRoleSession, tc.role)
				}
				assertNothingKept(t, client, tc.role)
				return
			}
			if tc.role == finishedLegionRole {
				if count, _ := handoffs(t, client, finishedRoleSession); count != 0 {
					t.Fatalf("the stream holds %d hand-offs for %s, want none", count, finishedRoleSession)
				}
			}
			if !answer.Kept || answer.KeptReason != roles.Unclaimed || answer.Recipient != "" {
				t.Fatalf("publish answered %s, want kept for an unclaimed role with no hand-off recipient", recorder.Body.String())
			}
			kept, stored, ok := readKeptRoleCopy(t, client, tc.role)
			if !ok || kept.EventID != answer.EventID || kept.SourceSession != "" || kept.PayloadSummary != message {
				t.Fatalf("kept copy = %+v (found: %t), want answered event %s with the message and no source session",
					kept, ok, answer.EventID)
			}
			if want := stored.Add(time.Hour).UnixMilli(); answer.KeptUntil != want {
				t.Fatalf("kept_until = %d, want %d (one hour from storage)", answer.KeptUntil, want)
			}

			frames := startStandIn(t, testnats.URL(t), holder)
			claimRole(t, d, holder, tc.role)
			frame := expectFrames(t, frames, 1)[0]
			if frame.EventID != kept.EventID || frame.PayloadSummary != message || frame.KeptAt == nil || *frame.KeptAt != stored.UnixMilli() {
				t.Fatalf("next holder received %+v, want event %s kept at %s", frame, kept.EventID, stored)
			}
		})
	}
}

func TestAPublishWithASourceSessionToARoleWithNoLiveHolderIsStillKept(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	const role = "no-session-control-kept"
	recorder, answer := publishToRole(t, d, role,
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_no_session_control_sender","message":"keep this for the next holder"}`)
	if recorder.Code != http.StatusAccepted || !answer.Kept || answer.KeptReason != string(roles.Unclaimed) {
		t.Fatalf("the publish with a source session to an unheld role answered %d %s, want 202 kept unclaimed", recorder.Code, recorder.Body.String())
	}
	if kept := waitForKeptRoleMessage(t, client, role, answer.EventID); kept.SourceSession != "ses_no_session_control_sender" {
		t.Fatalf("the kept copy names source session %q, want the sender's", kept.SourceSession)
	}
}

type claimlessRoleKV struct {
	natsgo.KeyValue
	role string
}

func (kv claimlessRoleKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

func TestAPublishWithNoSourceSessionReadsTheHolderFromTheLeaderWhileACopyIsBehind(t *testing.T) {
	t.Parallel()
	t.Run("the role bucket's copy holds no claim", func(t *testing.T) {
		t.Parallel()
		d, _, _ := heldSessionKeptRoleDeps(t)
		const role, holder = "no-session-claim-behind", "ses_no_session_claim_behind"
		claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
		frames := startStandIn(t, testnats.URL(t), holder)
		base := registryRoleKV(t, d.registry)
		setRegistryRoleKV(t, d.registry, claimlessRoleKV{KeyValue: base, role: role})
		t.Cleanup(func() { setRegistryRoleKV(t, d.registry, base) })
		if claim, err := d.registry.RoleClaim(context.Background(), role); err != nil || claim.HolderSessionID != "" {
			t.Fatalf("UNKNOWN: a direct get of %s's claim answers %+v, %v, not a copy holding no claim, so the row tests nothing", role, claim, err)
		}
		requireDeliveredTo(t, d, frames, role, holder, noSessionPublish(role, "the leader names my holder"))
	})

	t.Run("the session bucket's copy holds no registration", func(t *testing.T) {
		t.Parallel()
		d, _, held := heldSessionKeptRoleDeps(t)
		const role, holder = "no-session-session-behind", "ses_no_session_session_behind"
		d.sessions.StopWatch()
		storeSessionHeartbeat(t, d.client, holder, held.Now())
		if _, _, err := d.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
		frames := startStandIn(t, testnats.URL(t), holder)
		swapSessionBucket(t, d.consumers, d.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
			return laggingFollowerBucket{KeyValue: kv, gets: &atomic.Int64{}}
		})
		if _, state := d.sessions.Lookup(holder); state == session.Live {
			t.Fatalf("UNKNOWN: the session cache holds %s live, so the row tests nothing", holder)
		}
		if _, err := d.sessions.Refresh(context.Background(), holder); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("UNKNOWN: a direct get of %s answers %v, not the not-found of a copy behind, so the row tests nothing", holder, err)
		}
		requireDeliveredTo(t, d, frames, role, holder, noSessionPublish(role, "the leader holds my registration"))
	})
}

func TestANoSessionResolutionNeverJudgesTheCachedHolder(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var reads atomic.Int64
	start := time.Now().Truncate(time.Millisecond)
	cachedAt := start.Add(-session.LiveWindow + time.Millisecond)
	clock := func() time.Time {
		if !armed.Load() {
			return cachedAt
		}
		if reads.Add(1) == 1 {
			return start
		}
		return start.Add(2 * time.Millisecond)
	}
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t), session.WithSessionClock(clock))
	const holder, role = "ses_cache_lapse", "cache-lapse"
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	harness.sessions.StopWatch()
	storeSessionHeartbeat(t, harness.client, holder, start)
	if entry, state := harness.sessions.Lookup(holder); entry.UpdatedAt != cachedAt.UnixMilli() || state != session.Live {
		t.Fatalf("UNKNOWN: the cache holds %+v in state %s, not the old registration live, so the row tests nothing", entry, state)
	}
	bounds := clocktest.New(time.Now())
	ctx := testwait.Context(t)
	armed.Store(true)
	result, err := roles.ResolveHolder(ctx, leaderRoleClaims{harness.registry}, leaderHolderSessions{harness.sessions, bounds}, role)
	armed.Store(false)
	if err != nil {
		t.Fatalf("resolve %s: %v", role, err)
	}
	leader, err := bucketSessionEntry(ctx, bounds, harness.sessions, holder, roleHolderReadTimeout)
	if err != nil {
		t.Fatalf("read %s from the leader: %v", holder, err)
	}
	if state := session.StateOf(leader, start.Add(2*time.Millisecond), session.LiveWindow, session.GoneHorizon); state != session.Live {
		t.Fatalf("UNKNOWN: the leader's registration of %s reads %s, not live, so the row tests nothing", holder, state)
	}
	if result.State != roles.Live {
		t.Fatalf("the resolution of %s is %s/%s from registration %d, want live from the leader's %d",
			role, result.State, result.HolderState, result.Entry.UpdatedAt, leader.UpdatedAt)
	}
}
