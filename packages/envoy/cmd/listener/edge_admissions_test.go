package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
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
		admissions.admitUnstored(sessionID, []string{"PRIV"})()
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

	admissions.admitUnstored(deregistered, []string{"PRIV"})()
	if projects, admitted := admissions.of(deregistered); !admitted || len(projects) != 1 || projects[0] != "PRIV" {
		t.Errorf("%s admitted again reads %v, %t; want [PRIV], true", deregistered, projects, admitted)
	}
}

func TestAnOlderEntryNeitherReplacesNorNarrowsAnAdmission(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_admitted_order"
	admissions := &edgeAdmissions{}
	requireNames := func(when string, want ...string) {
		t.Helper()
		if projects, _ := admissions.of(sessionID); !slices.Equal(projects, want) {
			t.Fatalf("%s the admission names %v, want %v", when, projects, want)
		}
	}
	admissions.admitAt(sessionID, []string{"INFRA", "PRIV"}, 8)
	admissions.admitAt(sessionID, []string{"OSS"}, 7)
	requireNames("after the claim of an older entry", "INFRA", "PRIV")
	overtaken := admissions.held(sessionID)
	admissions.admitAt(sessionID, []string{"INFRA", "PRIV"}, 9)
	if admissions.narrow(sessionID, overtaken, []string{"INFRA"}, 8) {
		t.Fatal("a narrowing that read an earlier admission reports that it narrowed the newer one")
	}
	requireNames("after a narrowing that read an earlier admission", "INFRA", "PRIV")
	if !admissions.narrow(sessionID, admissions.held(sessionID), []string{"INFRA"}, 10) {
		t.Fatal("a narrowing that read this admission reports that a newer one replaced it")
	}
	requireNames("after a narrowing that read this admission", "INFRA")
	admissions.admitClaim(sessionID, []string{"INFRA", "PRIV"}, 9, false)
	requireNames("after a refused claim that read the entry before it was narrowed", "INFRA")
	admissions.admitClaim(sessionID, []string{"INFRA", "PRIV"}, 9, true)
	requireNames("after a claim that landed on the entry before it was narrowed", "INFRA")
	beforeTheClaim := admissions.held(sessionID)
	admissions.admitClaim(sessionID, []string{"INFRA", "PRIV"}, 11, true)
	if admissions.narrow(sessionID, beforeTheClaim, []string{"INFRA"}, 10) {
		t.Fatal("a narrowing of the entry before the one that a claim left reports that it narrowed the claim's admission")
	}
	requireNames("after a narrowing of the entry before the one that a claim left", "INFRA", "PRIV")
	if !admissions.narrow(sessionID, beforeTheClaim, []string{"INFRA"}, 12) {
		t.Fatal("a narrowing of the entry that a claim left reports that the claim's admission replaced it")
	}
	requireNames("after a narrowing of the entry that a claim left", "INFRA")
	ended := admissions.admitUnstored(sessionID, []string{"INFRA", "PRIV"})
	admissions.admitAt(sessionID, []string{"INFRA", "PRIV"}, 9)
	if admissions.narrow(sessionID, admissions.held(sessionID), []string{"INFRA"}, 10) {
		t.Fatal("a narrowing reports that it narrowed the admission of a session with a registration under way")
	}
	ended()
	if !admissions.narrow(sessionID, admissions.held(sessionID), []string{"INFRA"}, 10) {
		t.Fatal("a narrowing after that registration ended reports that a newer one replaced it")
	}
	admissions.admitUnstored(sessionID, []string{"PRIV"})()
	requireNames("after a registration that has not written its entry", "PRIV")
	admissions.admitAt(sessionID, []string{"OSS"}, 3)
	requireNames("after a claim of an entry in a bucket made again", "OSS")
}

func TestAClaimDuringRegistrationsIsAdmittedOnceTheLastOneEnded(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_admitted_claim"
	admissions := &edgeAdmissions{}
	stored := func([]string) (uint64, bool) { return 9, true }
	requireNames := func(when string, want ...string) {
		t.Helper()
		if projects, _ := admissions.of(sessionID); !slices.Equal(projects, want) {
			t.Fatalf("%s the admission names %v, want %v", when, projects, want)
		}
	}
	first := admissions.admitUnstored(sessionID, []string{"INFRA", "OSS"})
	last := admissions.admitUnstored(sessionID, []string{"INFRA", "PRIV"})
	admissions.admitClaim(sessionID, []string{"INFRA"}, 8, true)
	first()
	if admissions.admitClaimedMeanwhile(sessionID, stored) {
		t.Fatal("the claim is admitted while a registration is under way")
	}
	requireNames("with one registration left", "INFRA", "PRIV")
	last()
	if !admissions.admitClaimedMeanwhile(sessionID, stored) {
		t.Fatal("the claim is not admitted after the last registration ended")
	}
	requireNames("after the last registration ended", "INFRA")

	admissions.admitUnstored(sessionID, []string{"INFRA", "PRIV"})()
	if admissions.admitClaimedMeanwhile(sessionID, stored) {
		t.Fatal("the claim is admitted a second time, over a later registration")
	}
	again := admissions.admitUnstored(sessionID, []string{"INFRA", "PRIV"})
	admissions.admitClaim(sessionID, []string{"INFRA"}, 8, true)
	again()
	if admissions.admitClaimedMeanwhile(sessionID, func([]string) (uint64, bool) { return 0, false }) {
		t.Fatal("the claim is admitted where the entry names other projects")
	}
	requireNames("where the entry names other projects", "INFRA", "PRIV")
}

func TestAWithdrawnAdmissionGivesBackTheOneItReplaced(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_admission_withdrawn"
	theirs := []string{"PRIV"}
	for _, row := range []struct {
		name   string
		before []string
		act    func(*edgeAdmissions)
		want   []string
	}{
		{"an earlier admission", []string{"INFRA"}, func(a *edgeAdmissions) { a.withdrawUnstored(sessionID) }, []string{"INFRA"}},
		{"none", nil, func(a *edgeAdmissions) { a.withdrawUnstored(sessionID) }, nil},
		{"a stored registration keeps its own", []string{"INFRA"}, func(a *edgeAdmissions) {
			a.admitAt(sessionID, theirs, 2)
			a.withdrawUnstored(sessionID)
		}, theirs},
		{"another registration under way keeps its own", []string{"INFRA"}, func(a *edgeAdmissions) {
			defer a.admitUnstored(sessionID, []string{"OSS"})()
			a.withdrawUnstored(sessionID)
		}, []string{"OSS"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			admissions := &edgeAdmissions{}
			if row.before != nil {
				admissions.admitAt(sessionID, row.before, 1)
			}
			turn := admissions.held(sessionID)
			ended := admissions.admitUnstored(sessionID, theirs)
			row.act(admissions)
			ended()
			got, admitted := admissions.of(sessionID)
			if !slices.Equal(got, row.want) || admitted != (row.want != nil) {
				t.Errorf("the session is admitted %t with %v, want %v", admitted, got, row.want)
			}
			if slices.Equal(row.want, row.before) && admissions.held(sessionID) != turn {
				t.Errorf("the admission given back has turn %d, want its own %d", admissions.held(sessionID), turn)
			}
		})
	}
}
