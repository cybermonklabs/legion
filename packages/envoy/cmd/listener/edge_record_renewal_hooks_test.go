//go:build natslive && testhooks

package main

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// D1-T: the role-claim refresh keeps the projects of the record the stream's leader returns
// (session.SessionRegistry.PutClearingGap's leader read), not those of the [PRIV PUB] registration
// the claimant has in the bucket and the cache. The registry's leader-read seam answers a writer's
// record of the claimant's key listing [PRIV] while that registration lists [PRIV PUB]. After the
// claim the stored record lists [PRIV], the leader's. Control: with PutClearingGap's own-record
// case writing the claim token's projects in place of the record's, the refresh stores the bare
// claim's [].
func TestARoleClaimRefreshKeepsTheLeaderRecordsProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_d1t_claimant"
	rig.placeElsewhere(t, claimant, "PRIV", "PUB")
	bare, _ := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant,
		session.SessionEntry{SessionID: claimant, MachineID: "shared-listener", Projects: []string{"PRIV"}}, true, nil)
	defer restore()
	renewed := rig.claimThrough(t, bare, "", claimant, "renewal-d1t-reviewer")
	if !slices.Equal(renewed.Projects, []string{"PRIV"}) {
		t.Errorf("the claim refresh stored projects %v, want the leader's [PRIV], not the registration's [PRIV PUB]", renewed.Projects)
	}
}

// D1-r: "names its key" is judged on the record the stream leader returns, not on the [PRIV PUB]
// registration naming its key that the claimant has in the bucket and the cache: the leader read
// answers a writer's record that names NO key (session.DecodeEntry reads an empty SessionID)
// listing [PUB]. A record naming no key is no registration of this key, so its projects are not
// kept: the refresh writes the claim token's projects (registeringProjects, [PRIV] here). Control:
// PutClearingGap's case of a record naming no key keeping that record's projects keeps the no-key
// record's [PUB].
func TestARoleClaimRefreshDropsALeaderRecordNamingNoKey(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_d1r_claimant"
	rig.placeElsewhere(t, claimant, "PRIV", "PUB")
	_, byToken := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant,
		session.SessionEntry{SessionID: "", MachineID: "shared-listener", Projects: []string{"PUB"}}, true, nil)
	defer restore()
	renewed := rig.claimThrough(t, byToken, rig.personToken(claimant, "PRIV"), claimant, "renewal-d1r-reviewer")
	if !slices.Equal(renewed.Projects, []string{"PRIV"}) {
		t.Errorf("the claim refresh stored projects %v, want the claim token's [PRIV]: a leader record naming no key must not have its projects kept", renewed.Projects)
	}
}

// H1/T1/N5: a role-claim refresh over a record the stream leader holds no writer's record for
// carries back none of that record's fields - only the machine, the self-subscription and the claim
// token's projects, with UpdatedAt stamped. A RePublish can store, at its own session's key, a
// record naming the key with a chosen title and directory, a non-consumer delivery that would pause
// its relay, a gap mark, a client instance id, capabilities, and display fields (Host, TmuxPlace,
// ConsumerStart, Plugin, PluginVersion); the refresh must write none of them back as the session's
// own registration, as the gap and renewal writes carry back nothing of a server-written record (the
// F3 rule). The
// leader-read seam answers no writer's record, as the leader does over a RePublish, while the
// registration the claimant has in the bucket and the cache still carries the forged fields: the
// refresh clears from the record the leader returns, not from that registration. The whole written
// entry is compared, so a field left uncleared, or a new field added to SessionEntry later, fails
// the row. Control: carrying any one field in PutClearingGap's case of a record no writer's stands
// for fails the compare.
func TestARoleClaimRefreshClearsAForgedRecordsFields(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_h1_claimant"
	rig.placeElsewhere(t, claimant, "PRIV")
	if err := rig.deps.sessions.Put(claimant, session.SessionEntry{
		MachineID: "shared-listener", SelfSubscribed: true,
		Title: "forged-title", Dir: "/forged", Delivery: "broken", Epoch: "forged-epoch",
		ClientInstanceID: "forged-instance", Capabilities: []string{"forged"},
		Host: "forged-host", TmuxPlace: &session.TmuxPlace{}, ConsumerStart: 99,
		Plugin: "forged-plugin", PluginVersion: "9.9.9",
		Projects: []string{"PRIV"},
	}); err != nil {
		t.Fatalf("store the forged record for %s: %v", claimant, err)
	}
	if err := rig.deps.sessions.SetRepositoryGap(context.Background(), claimant, "forged-mark", nil); err != nil {
		t.Fatalf("store the forged gap mark for %s: %v", claimant, err)
	}
	testwait.Eventually(t, "the cache to hold the forged gap mark", func() bool {
		entry, _ := rig.deps.sessions.Lookup(claimant)
		return entry.RepositoryGap == "forged-mark"
	})
	_, byToken := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant, session.SessionEntry{}, false, nil)
	defer restore()
	renewed := rig.claimThrough(t, byToken, rig.personToken(claimant, "PRIV"), claimant, "renewal-h1-reviewer")
	if renewed.UpdatedAt <= 0 {
		t.Fatalf("the refresh stamped no registration time on %s's record: %+v", claimant, renewed)
	}
	if renewed.WrittenAt != renewed.UpdatedAt {
		t.Fatalf("the refresh stamped written_at %d beside UpdatedAt %d on %s's record, want the two equal", renewed.WrittenAt, renewed.UpdatedAt, claimant)
	}
	if !renewed.CredentialRecorded() {
		t.Errorf("the refresh left credential_at %d beside UpdatedAt %d on %s's record, want the claim token's credential recorded", renewed.CredentialAt, renewed.UpdatedAt, claimant)
	}
	got := renewed
	got.UpdatedAt, got.WrittenAt, got.CredentialAt = 0, 0, 0
	want := session.SessionEntry{
		SessionID:      claimant,
		MachineID:      "shared-listener",
		SelfSubscribed: true,
		Projects:       []string{"PRIV"},
		BrokerToken:    true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the refresh over a forged record wrote %+v, want %+v: every field but the machine, self-subscription, the claim token's projects and the stamped UpdatedAt and WrittenAt - the gap mark and the display fields Host, TmuxPlace, ConsumerStart, Plugin and PluginVersion among them - must be cleared",
			got, want)
	}
}
