package main

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

func TestAKeptMessageOfAPrivateRoleWaitsForAHolderWithTheProjectAlsoWhereItLooksLikeARepeat(t *testing.T) {
	t.Parallel()
	const (
		role   = "PRIV.kept-repeat"
		holder = "ses_kept_repeat_holder"
		next   = "ses_kept_repeat_next"
	)
	for _, row := range []struct {
		name string
		took bool
		then string
		want map[string]int
	}{
		{"the holder took it and has the project again", true, holder, map[string]int{holder: 1}},
		{"the holder took it and a session with the project takes the role", true, next, map[string]int{holder: 1, next: 1}},
		{"the listener tried it before and the holder has the project again", false, holder, map[string]int{holder: 1}},
		{"the listener tried it before and a session with the project takes the role", false, next, map[string]int{next: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, harness := testwait.Context(t), newListenerDeliveryHarness(t)
			cfg := harness.config
			cfg.privateProjects = listedCopy("PRIV").current
			claims := func(sessionID string, projects ...string) {
				t.Helper()
				entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
				entry.SetTokenProjects(session.TokenProjects{Named: projects, CheckedAt: time.Now().UnixMilli()})
				claimRoleWith(t, harness, sessionID, role, entry)
			}
			item := passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "a message of PRIV")
			keep := func() uint64 {
				t.Helper()
				item.EventID = id.New()
				kept, err := keepRoleMessage(cfg, role, item, bus.Keep{Keyed: true})
				if err != nil {
					t.Fatalf("keep the message; the listener's log says why:\n%s", harness.logs.String())
				}
				return kept.sequence
			}
			requireHanded := func(when string, want map[string]int) {
				t.Helper()
				for _, sessionID := range []string{holder, next} {
					stored, err := readStored(ctx, harness.client, contracts.LegacyAgentSubject(sessionID))
					if err != nil {
						t.Fatal(err)
					}
					if len(stored) != want[sessionID] {
						t.Fatalf("%s %s was handed the message %d times, want %d:\n%s", when, sessionID, len(stored), want[sessionID], harness.logs.String())
					}
				}
			}
			requireLeft := func(when string, want bool) {
				t.Helper()
				if head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role}); err != nil || head.left != want {
					t.Fatalf("%s the lane has a message left: %t (%v), want %t:\n%s", when, head.left, err, want, harness.logs.String())
				}
			}

			took := map[string]int{}
			if row.took {
				claims(holder, "PRIV")
				keep()
				runKeptRoleDrain(ctx, cfg, role)
				took[holder] = 1
				requireHanded("while its entry names PRIV", took)
				requireLeft("after the first hand-over", false)
			}
			key := bus.MsgIDKey(item).String()
			if !row.took {
				attempt, err := cfg.ledger.Attempt(key, holder)
				if err == nil {
					err = cfg.ledger.Record(attempt)
				}
				if err != nil {
					t.Fatalf("UNKNOWN: record an earlier forward of the message to %s in the delivery ledger: %v", holder, err)
				}
			}
			if !ledgerDelivered(t, cfg, key, holder) {
				t.Fatal("the listener does not remember a forward of the message, so the drain meets no repeat")
			}

			claims(holder, "INFRA")
			sequence := keep()
			runKeptRoleDrain(ctx, cfg, role)
			requireHanded("while the holder's entry does not name PRIV", took)
			requireLeft("while the holder's entry does not name PRIV", true)
			if _, retries := cfg.roleKeepDrains.unread.Load(role); retries || !cfg.roleKeepDrains.idle(role) {
				t.Fatalf("the message at %d waits for a holder with the project, and the listener goes on trying it", sequence)
			}

			claims(row.then, "PRIV")
			for range 2 {
				runKeptRoleDrain(ctx, cfg, role)
				requireHanded("once the holder's entry names PRIV", row.want)
				requireLeft("once the holder's entry names PRIV", false)
			}
			if failed := linesIn(harness.logs.String(), "listener kept role drain failed", nil); len(failed) != 0 {
				t.Fatalf("a wait is reported as a failed drain: %v", failed)
			}
		})
	}
}

func TestAKeptMessageOfAPrivateRoleWaitsWhereItsHoldersEntryIsGone(t *testing.T) {
	t.Parallel()
	const role, holder = "PRIV.kept-no-entry", "ses_kept_no_entry"
	ctx, harness := testwait.Context(t), newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.privateProjects = listedCopy("PRIV").current
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	entry.SetTokenProjects(session.TokenProjects{Named: []string{"PRIV"}, CheckedAt: time.Now().UnixMilli()})
	claimRoleWith(t, harness, holder, role, entry)
	kept, err := keepRoleMessage(cfg, role, passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "a message of PRIV"), bus.Keep{Keyed: true})
	if err != nil {
		t.Fatal(err)
	}
	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.sessions.Delete(ctx, holder); err != nil {
		t.Fatalf("delete the holder's entry: %v", err)
	}
	result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder, entry, head, time.Now, func(report func()) { report() })
	if err != nil || result.end != roleKeepCopyWaits || result.waiting != kept.sequence || result.forwarded != 0 {
		t.Fatalf("the walk ended %+v (%v), want it to wait at %d", result, err, kept.sequence)
	}
}

func TestAKeptMessageOfAPrivateRoleThatWaitedReachesItsHolderOnceItsEntryNamesTheProject(t *testing.T) {
	t.Parallel()
	const role, holder = "PRIV.kept-waited", "ses_kept_waited_holder"
	ctx, harness := testwait.Context(t), newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.privateProjects = listedCopy("PRIV").current
	claims := func(projects ...string) {
		t.Helper()
		entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
		entry.SetTokenProjects(session.TokenProjects{Named: projects, CheckedAt: time.Now().UnixMilli()})
		claimRoleWith(t, harness, holder, role, entry)
	}
	handed := func(when string, want int) {
		t.Helper()
		stored, err := readStored(ctx, harness.client, contracts.LegacyAgentSubject(holder))
		if err != nil {
			t.Fatal(err)
		}
		if len(stored) != want {
			t.Fatalf("%s the holder was handed the message %d times, want %d:\n%s", when, len(stored), want, harness.logs.String())
		}
	}
	claims("INFRA")
	item := passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "a message of PRIV")
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{Keyed: true}); err != nil {
		t.Fatalf("keep the message; the listener's log says why:\n%s", harness.logs.String())
	}
	runKeptRoleDrain(ctx, cfg, role)
	handed("while the holder's entry does not name PRIV", 0)
	if ledgerAttempted(t, cfg, bus.MsgIDKey(item).String(), holder) {
		t.Errorf("the drain that waited for a holder with the project left its attempt of the message open in the delivery ledger")
	}

	claims("PRIV")
	runKeptRoleDrain(ctx, cfg, role)
	handed("once the holder's entry names PRIV", 1)
}

func TestAKeptDrainThatCannotReadTheHoldersProjectsLeavesNoAttemptOpen(t *testing.T) {
	t.Parallel()
	const role, holder = "PRIV.kept-unread-projects", "ses_kept_unread_projects"
	ctx, harness := testwait.Context(t), newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.privateProjects = listedCopy("PRIV").current
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	entry.SetTokenProjects(session.TokenProjects{Named: []string{"PRIV"}, CheckedAt: time.Now().UnixMilli()})
	claimRoleWith(t, harness, holder, role, entry)
	item := passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "a message of PRIV")
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{Keyed: true}); err != nil {
		t.Fatalf("keep the message; the listener's log says why:\n%s", harness.logs.String())
	}
	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	closed := setupPublishTestClient(t)
	if cfg.sessions, err = session.OpenSessionRegistry(ctx, closed.Conn, session.WithSessionReplicas(1)); err != nil {
		t.Fatalf("open the session registry that loses its connection: %v", err)
	}
	t.Cleanup(cfg.sessions.StopWatch)
	closed.Close()
	result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder, entry, head, time.Now, func(report func()) { report() })
	if err == nil || result.end != roleKeepDrainFailed || !strings.Contains(err.Error(), "read the projects of role") {
		t.Fatalf("UNKNOWN: the walk ended %+v (%v), want it to fail reading the holder's projects", result, err)
	}
	if ledgerAttempted(t, cfg, bus.MsgIDKey(item).String(), holder) {
		t.Errorf("the walk that could not read the holder's projects left its attempt of the message open in the delivery ledger")
	}
}
