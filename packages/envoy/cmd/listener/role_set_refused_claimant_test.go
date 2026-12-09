package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An edge listener's role claim names a session an earlier listener stored past the read bound of
// its key (testnats.LegacyKeys' unreadable key): the session copy lists that key from the stream,
// so the copy holds the record and the claim's lookup answers it, though no read of the bucket
// could. The claim is refused 413 before it records the claimant's admission (edgeAdmissions) and
// before it writes the claim or the claimant's refreshed entry. The status alone does not show
// that order, so the test reads the admission map and the claim record: both stay as they were
// before the request.
//
// The claim goes through the broker-authenticated route of an edge listener that serves PRIV, for
// a role of PRIV, so that a claim past the key check would record the admission of its token.
func TestARoleClaimNamingACachedKeyPastTheReadBoundIsRefusedBeforeItsAdmissionIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	ctx := testwait.Context(t)
	const role = "legion-priv-priv-31-tester"
	_, unreadable := testnats.LegacyKeys(bus.SessionBucket, "c")
	claimKey, _ := rig.deps.registry.ClaimedRole(role)

	raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	value, err := json.Marshal(session.SessionEntry{
		SelfSubscribed: true, MachineID: "earlier-listener", Dir: "/test/legacy", Title: "legacy",
		UpdatedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the claimant's entry: %v", err)
	}
	if _, err := raw.Put(unreadable, value); err != nil {
		t.Fatalf("store the %d-byte session id as an earlier listener did: %v", len(unreadable), err)
	}
	testwait.Eventually(t, fmt.Sprintf("the session cache to hold the %d-byte session id", len(unreadable)), func() bool {
		_, err := rig.deps.sessions.Get(unreadable)
		return err == nil
	})
	if err := rig.deps.sessions.RefusesKey(unreadable); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a read of the %d-byte session id is refused with %v, want bus.ErrTooLarge: the key is not past the read bound", len(unreadable), err)
	}

	requireNoAdmission := func(when string) {
		t.Helper()
		if projects, admitted := rig.deps.consumers.admissions.of(unreadable); admitted {
			t.Fatalf("%s, this replica holds an admission of the %d-byte session id on projects %v, want none", when, len(unreadable), projects)
		}
	}
	requireNoClaim := func(when string) {
		t.Helper()
		claim, err := rig.deps.registry.RoleClaim(ctx, claimKey)
		if err != nil {
			t.Fatalf("read the claim of %s %s: %v", role, when, err)
		}
		if claim.Revision != 0 || claim.HolderSessionID != "" {
			t.Fatalf("%s, the claim of %s names a holder of %d bytes at revision %d, want none", when, role, len(claim.HolderSessionID), claim.Revision)
		}
	}
	requireNoAdmission("before the claim")
	requireNoClaim("before the claim")

	const token = "access-token-of-a-claimant-past-the-read-bound"
	answer := sessionAnswer(unreadable, "outside@example.com", rig.caller.JKT())
	answer.Projects = []string{"PRIV"}
	rig.broker.Says(token, answer)
	claim := rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, unreadable, role))

	requireNoAdmission("after the refused claim")
	requireNoClaim("after the refused claim")
	requireStatus(t, claim, http.StatusRequestEntityTooLarge, "the claim of "+role+" naming a cached session id past the read bound")
}
