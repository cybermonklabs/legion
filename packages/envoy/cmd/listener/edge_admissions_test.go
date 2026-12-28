package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

func TestAnEdgeForgetsTheAdmissionOfASessionWhoseRecordIsGone(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	sessions := rig.harness.sessions
	admissions := &rig.deps.consumers.admissions
	relays := &sessionRelays{delivery: rig.deps.consumers, sessions: sessions}
	const live, deregistered, unwritten = "ses_admitted_live", "ses_admitted_deregistered", "ses_admitted_unwritten"
	for _, sessionID := range []string{live, deregistered} {
		if err := sessions.Put(sessionID, session.SessionEntry{MachineID: "edge-a", SelfSubscribed: true, Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}
	for _, sessionID := range []string{live, deregistered, unwritten} {
		admissions.admit(sessionID, []string{"PRIV"})
	}
	if err := sessions.Delete(context.Background(), deregistered); err != nil {
		t.Fatalf("deregister %s: %v", deregistered, err)
	}
	if _, err := sessions.Get(live); err != nil {
		t.Fatalf("the session cache does not hold %s (%v): the kept row would test nothing", live, err)
	}
	for _, sessionID := range []string{deregistered, unwritten} {
		if _, err := sessions.Get(sessionID); err == nil {
			t.Fatalf("the session cache still holds %s: the prune would have nothing to forget", sessionID)
		}
	}
	requireAdmitted := func(when string, want map[string]bool) {
		t.Helper()
		for sessionID, admitted := range want {
			projects, got := admissions.of(sessionID)
			if got != admitted {
				t.Errorf("%s, %s is admitted: %t (projects %v); want %t", when, sessionID, got, projects, admitted)
			}
		}
	}

	relays.pruneAdmissions(time.Now())
	requireAdmitted("after a pass within the grace (control)", map[string]bool{live: true, deregistered: true, unwritten: true})

	relays.pruneAdmissions(time.Now().Add(2 * edgeAdmissionGrace))
	requireAdmitted("after a pass past the grace", map[string]bool{live: true, deregistered: false, unwritten: false})

	admissions.admit(deregistered, []string{"PRIV"})
	if projects, admitted := admissions.of(deregistered); !admitted || len(projects) != 1 || projects[0] != "PRIV" {
		t.Errorf("%s admitted again reads %v, %t; want [PRIV], true", deregistered, projects, admitted)
	}
}

// TestAnEdgeWaitsForEveryRegistrationThatNarrowedASession: two registrations of one session narrow
// its projects and overlap. The projects stand only once both have ended.
func TestAnEdgeWaitsForEveryRegistrationThatNarrowedASession(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_narrowed_twice"
	var admissions edgeAdmissions
	admissions.admit(sessionID, []string{"INFRA", "OSS"})
	first, second := admissions.narrow(sessionID, []string{"OSS", "PRIV"}), admissions.narrow(sessionID, []string{"OSS"})
	for _, step := range []struct {
		name   string
		end    func()
		stands bool
	}{
		{"while both run", func() {}, false},
		{"once the first has ended", first, false},
		{"once the first has ended a second time", first, false},
		{"once both have ended", second, true},
	} {
		step.end()
		if projects, stands, admitted := admissions.standing(sessionID); stands != step.stands || !admitted || !slices.Equal(projects, []string{"OSS"}) {
			t.Errorf("%s the projects %v stand: %t, admitted: %t; want OSS, %t, true", step.name, projects, stands, admitted, step.stands)
		}
	}
}
