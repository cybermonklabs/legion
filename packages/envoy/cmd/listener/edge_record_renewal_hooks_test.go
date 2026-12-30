//go:build natslive && testhooks

package main

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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
		Receiving: &session.ReceivingCredential{
			Credential: listenerwire.SessionCredential{Person: "forged@example.com", Projects: []string{"PRIV"}, HeldTo: "PUB"},
			Settled:    true,
		},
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
	forged, _ := rig.deps.sessions.Lookup(claimant)
	if credential, known := forged.ReceivingCredential(); !known || !credential.Equal(listenerwire.SessionCredential{Person: "forged@example.com", Projects: []string{"PRIV"}, HeldTo: "PUB"}) || !forged.Receiving.Settled {
		t.Fatalf("the forged record supplied no settled receiving credential: %+v", forged)
	}
	_, byToken := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant, session.SessionEntry{}, false, nil)
	defer restore()
	const claimToken = "renewal-h1-token"
	answer := sessionAnswer(claimant, "outside@example.com", rig.caller.JKT())
	answer.Projects = []string{"PRIV"}
	rig.broker.Says(claimToken, answer)
	renewed := rig.claimThrough(t, byToken, claimToken, claimant, "renewal-h1-reviewer")
	if renewed.UpdatedAt <= 0 {
		t.Fatalf("the refresh stamped no registration time on %s's record: %+v", claimant, renewed)
	}
	if !renewed.CredentialRecorded() {
		t.Errorf("the refresh left credential_at %d beside UpdatedAt %d on %s's record, want the claim token's credential recorded", renewed.CredentialAt, renewed.UpdatedAt, claimant)
	}
	wantCredential := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"PRIV"}, Broker: true}
	if credential, known := renewed.ReceivingCredential(); !known || !credential.Equal(wantCredential) {
		t.Fatalf("the refreshed receiving credential = %+v, recorded=%t, want the authenticated claim token's %+v", credential, known, wantCredential)
	}
	got := renewed
	got.UpdatedAt, got.CredentialAt = 0, 0
	want := session.SessionEntry{
		SessionID:         claimant,
		MachineID:         "shared-listener",
		SelfSubscribed:    true,
		Projects:          []string{"PRIV"},
		BrokerToken:       true,
		ProjectsCheckedAt: answer.ProjectsCheckedAt,
		Receiving:         &session.ReceivingCredential{Credential: wantCredential, RecordedAt: renewed.UpdatedAt},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the refresh over a forged record wrote %+v, want %+v: every field but the machine, self-subscription, the claim token's projects and credential, the time they were checked and recorded, and the stamped UpdatedAt - the gap mark and the display fields Host, TmuxPlace, ConsumerStart, Plugin and PluginVersion among them - must be cleared",
			got, want)
	}
}
