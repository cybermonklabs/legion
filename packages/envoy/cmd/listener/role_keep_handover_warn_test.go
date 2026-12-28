package main

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const keptRoleLeftLine = "listener kept role drain left the lane to the role's next claim"

func requireLeftLines(t *testing.T, logs, role string, want int, fields map[string]any, cause string) {
	t.Helper()
	lines := linesIn(logs, keptRoleLeftLine, map[string]any{"role": role})
	if len(lines) != want {
		t.Fatalf("the handover logged %d lines %q for role %s, want %d:\n%s", len(lines), keptRoleLeftLine, role, want, logs)
	}
	if want == 0 {
		return
	}
	assertRecordFields(t, lines[0], map[string]any{"level": "WARN"})
	assertRecordFields(t, lines[0], fields)
	assertRecordErrorCarries(t, lines[0], cause)
}

func TestAHandoverWhoseHolderLookupFailedSaysSoWhereItsWalkDrainedTheLane(t *testing.T) {
	t.Parallel()
	const walked = "listener kept role drain walked the role's copies with no holder because the holder lookup failed"
	for _, test := range []struct {
		name       string
		fail       bool
		wantWalked int
	}{
		{name: "the holder lookup fails", fail: true, wantWalked: 1},
		{name: "control: the holder lookup answers the live holder"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness, sessionClock := heldSessionHarness(t, setupPublishTestClient(t))
			const (
				role   = "kept-holder-unresolved-drained"
				holder = "ses_kept_holder_unresolved_drained"
				sender = "ses_kept_holder_unresolved_sender"
			)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
			item.SourceSession = sender
			held, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
			if err != nil {
				t.Fatalf("keep the copy: %v; the listener log says why:\n%s", err, harness.logs.String())
			}
			claimRoleBeyondTheSessionCacheOn(t, harness, sessionClock.Now, holder, role)
			failure := errors.New("the session bucket's read did not answer")
			if test.fail {
				swapSessionBucket(t, nil, harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
					return bucketThatFails{KeyValue: kv, err: failure}
				})
			}

			ctx := testwait.Context(t)
			pastItsHour := func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
			outcomes, err := handOverKeptLanes(ctx, harness.config, []keptLane{{role: role}}, pastItsHour, heldKeptRoleGuard(t, harness.config.roleKeepDrains, role))
			if err != nil {
				t.Fatalf("hand over role %s's kept lane: %v\n%s", role, err, harness.logs.String())
			}
			handover := outcomes[0].handover
			if !test.fail && handover.resolved != roles.Live {
				t.Fatalf("the control's handover resolved role %s's holder as %v, want %v: its walk did not have the holder:\n%s",
					role, handover.resolved, roles.Live, harness.logs.String())
			}
			stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
			if err != nil {
				t.Fatalf("read role %s's drain cursor: %v", role, err)
			}
			if stored.Cursor.Kept < held.sequence {
				t.Fatalf("role %s's drain cursor is at %d, want it past the copy at %d: the walk did not drain the lane:\n%s",
					role, stored.Cursor.Kept, held.sequence, harness.logs.String())
			}

			lines := linesIn(harness.logs.String(), walked, map[string]any{"role": role})
			if len(lines) != test.wantWalked {
				t.Fatalf("the handover logged %d lines %q for role %s, want %d:\n%s", len(lines), walked, role, test.wantWalked, harness.logs.String())
			}
			if test.wantWalked == 0 {
				return
			}
			assertRecordFields(t, lines[0], map[string]any{
				"level": "WARN",
				"read":  "listener kept role message could not resolve the role's holder",
				"bound": float64(roleKeepHolderWindow),
			})
			assertRecordErrorCarries(t, lines[0], failure.Error())
		})
	}
}
