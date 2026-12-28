package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs: a claim may name any session as
// the one it replaces. Where the private rule hides that session, the claim's warnings and the notice of
// a later pass are those of a session with no record. A pass copies the messages of each once both sessions
// register as one principal, and waits while the named session holds the role. The operators' line and count
// are for the session with no record alone.
func TestAClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs(t *testing.T) {
	t.Parallel()
	const missing, stopped, running, unrecorded, holder = "ses_handover_missing", "ses_handover_stopped", "ses_handover_running", "ses_handover_unrecorded", "ses_handover_holder"
	const runningAlone, holderAlone, returned, own = "ses_handover_running_alone", "ses_handover_holder_alone", "ses_handover_returned", "ses_handover_own"
	previous := []string{missing, stopped, running, unrecorded, holder, runningAlone, holderAlone, returned}
	live, holders := []string{running, holder, runningAlone, holderAlone}, []string{holder, holderAlone}
	claimantOf := func(id string) string { return id + "_claimant" }
	roleOf := func(id string) string { return "role-" + strings.ReplaceAll(id, "_", "-") }
	rig := newGateRig(t)
	countHandoversPending(rig.deps.delivery, rig.harness.metrics)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.deps.privateProjects = listedCopy("PRIV")
	rig.deps.privateProjects.stale = time.Hour
	registerScoped(t, rig.deps.known, "person:other@example.com", []string{"PRIV"}, stopped, running, unrecorded, holder, returned)
	dropPrincipal(t, rig, unrecorded)
	for _, id := range live {
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Projects: []string{"PRIV"}, BrokerToken: true}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	giveRole := func(id string) {
		if _, _, err := rig.deps.registry.SetRole(id, "shared-listener", roleOf(id), false); err != nil {
			t.Fatalf("give %s its role: %v", id, err)
		}
	}
	for _, id := range holders {
		giveRole(id)
	}
	for _, id := range append([]string{own}, previous...) {
		rig.storeOn(t, contracts.LegacyAgentSubject(id))
		rig.registerOn(t, rig.personToken(claimantOf(id), gatePerson), claimantOf(id))
	}

	told := map[string]string{}
	for _, id := range previous {
		warnings := rig.claimNaming(t, rig.personToken(claimantOf(id), gatePerson), claimantOf(id), roleOf(id), id)
		if id == returned {
			giveRole(id)
		}
		rig.sweepPass()
		notice := rig.requireOneNoticeOf(t, claimantOf(id), id)
		told[id] = strings.NewReplacer(claimantOf(id), "<claimant>", roleOf(id), "<role>", id, "<previous>").
			Replace(utcTimes.ReplaceAllString(fmt.Sprintf("%q\n%s", warnings, notice), "<time>"))
	}
	for _, id := range previous[1:] {
		if told[id] != told[missing] {
			t.Errorf("a claim that names %s is told\n%s\nwant what one that names a missing session is told\n%s", id, told[id], told[missing])
		}
	}
	pages := handoverPendingRecords(t, rig.harness.logs.String())
	if n := handoversPendingOn(t, rig.harness); len(pages) == 0 || n != int64(len(pages)) {
		t.Errorf("the passes page %d times and count %d held handovers, want the same number, and one at least for the missing session, whose message waits", len(pages), n)
	}
	for _, page := range pages {
		if page.Previous != missing {
			t.Errorf("a pass pages for %s, whose messages no pass hands over: %+v", page.Previous, page)
		}
	}

	for _, id := range live {
		if err := rig.deps.sessions.Delete(testwait.Context(t), id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
	}
	copied := func(id string) (n int) {
		for _, held := range rig.stored(t, contracts.LegacyAgentSubject(claimantOf(id))) {
			if held.item.Source != "envoy" {
				n++
			}
		}
		return n
	}
	names := func(warnings []string, id string) bool {
		return slices.ContainsFunc(warnings, func(warning string) bool { return strings.Contains(warning, id) })
	}
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PRIV"}, own)
	if warnings := rig.claimNaming(t, rig.personToken(claimantOf(own), gatePerson), claimantOf(own), roleOf(own), own); names(warnings, own) {
		t.Errorf("a claim that names a hidden session of its own principal warns %q, want nothing of that session", warnings)
	}
	passToTheEnd := func() {
		for range 2 {
			rig.sweepPass()
		}
	}
	registerAs(t, rig.deps.known, "person:"+gatePerson, previous...)
	passToTheEnd()
	if n, notices := copied(own), rig.envoyNotices(t, claimantOf(own)); n != 1 || len(notices) != 0 {
		t.Errorf("%s's own subject holds %d messages of %s and the notices %v, want 1 and none: both register as one principal", claimantOf(own), n, own, notices)
	}
	for _, id := range previous {
		if n, want := copied(id), map[bool]int{false: 1}[id == returned]; n != want {
			t.Errorf("%s's own subject holds %d messages of %s once both register as one principal, want %d", claimantOf(id), n, id, want)
		}
	}
	if warnings := rig.claimNaming(t, rig.personToken(claimantOf(stopped), gatePerson), claimantOf(stopped), roleOf(stopped), stopped); names(warnings, stopped) {
		t.Errorf("a claim made again that names a session of its own principal warns %q, want nothing of that session", warnings)
	}
	passToTheEnd()
	if n := copied(stopped); n != 1 {
		t.Errorf("%s's own subject holds %d messages of %s after the claim made again, want the 1 that was copied", claimantOf(stopped), n, stopped)
	}
}

// TestAClaimMadeWithoutTheListOfPrivateProjectsLosesNoHandover: while the listener cannot read which
// projects are private, a claim that names a public session with no known-session record, a hidden one or a
// missing one gets one warning and one notice. The public session's message is handed over all the same
// once its record names the claimant's principal. A session of a project that the token names, and one of
// the claimant's own principal, need no list.
func TestAClaimMadeWithoutTheListOfPrivateProjectsLosesNoHandover(t *testing.T) {
	t.Parallel()
	const missing, public, hidden, hiddenAlone = "ses_unlisted_missing", "ses_unlisted_public", "ses_unlisted_hidden", "ses_unlisted_hidden_alone"
	const ownProject, ownPrincipal = "ses_unlisted_own_project", "ses_unlisted_own_principal"
	unjudged := []string{missing, public, hidden, hiddenAlone}
	claimantOf := func(id string) string { return id + "_claimant" }
	roleOf := func(id string) string { return "role-" + strings.ReplaceAll(id, "_", "-") }
	rig := newGateRig(t)
	countHandoversPending(rig.deps.delivery, rig.harness.metrics)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.deps.privateProjects = listedCopy("PRIV")
	rig.deps.privateProjects.stale = time.Hour
	registerScoped(t, rig.deps.known, "person:other@example.com", []string{"PRIV"}, hidden)
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PRIV"}, ownPrincipal)
	for id, project := range map[string]string{public: "PUB", hiddenAlone: "PRIV", ownProject: "INFRA"} {
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Projects: []string{project}, BrokerToken: true}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	token := func(id string) string {
		if id == ownProject {
			return rig.personPodToken(claimantOf(id), gatePerson, "INFRA")
		}
		return rig.personToken(claimantOf(id), gatePerson)
	}
	for _, id := range append([]string{ownProject, ownPrincipal}, unjudged...) {
		rig.storeOn(t, contracts.LegacyAgentSubject(id))
		rig.registerOn(t, token(id), claimantOf(id))
	}

	rig.deps.privateProjects = newPrivateProjects(nil, rig.harness.config.logger)
	told := map[string]string{}
	for _, id := range unjudged {
		warnings := rig.claimNaming(t, token(id), claimantOf(id), roleOf(id), id)
		rig.sweepPass()
		notice := rig.requireOneNoticeOf(t, claimantOf(id), id)
		told[id] = strings.NewReplacer(claimantOf(id), "<claimant>", roleOf(id), "<role>", id, "<previous>").
			Replace(utcTimes.ReplaceAllString(fmt.Sprintf("%q\n%s", warnings, notice), "<time>"))
		if told[id] != told[missing] {
			t.Errorf("a claim that names %s is told\n%s\nwant what one that names a missing session is told\n%s", id, told[id], told[missing])
		}
	}
	for _, id := range []string{ownProject, ownPrincipal} {
		rig.claimNaming(t, token(id), claimantOf(id), roleOf(id), id)
		if held, err := rig.harness.client.TakeoverRecords(testwait.Context(t), roleOf(id)); err != nil || len(held) != 1 || held[0].Record.NotShown {
			t.Errorf("a claim that names %s wrote %+v (%v), want one record with no mark", id, held, err)
		}
	}

	for _, id := range []string{public, ownProject} {
		if err := rig.deps.sessions.Delete(testwait.Context(t), id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
	}
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PUB"}, public)
	for range 2 {
		rig.sweepPass()
	}
	for id, want := range map[string]int{public: 1, ownPrincipal: 1, missing: 0, hidden: 0, hiddenAlone: 0, ownProject: 0} {
		copied := 0
		for _, held := range rig.stored(t, contracts.LegacyAgentSubject(claimantOf(id))) {
			if held.item.Source != "envoy" {
				copied++
			}
		}
		if copied != want {
			t.Errorf("%s's own subject holds %d messages of %s, want %d", claimantOf(id), copied, id, want)
		}
	}
}

func dropPrincipal(t *testing.T, rig *gateRig, sessionID string) {
	t.Helper()
	rewriteStoredWithout(t, rig.harness.client.JS(), bus.KnownSessionBucket, sessionID, "principal", "principal_recorded")
	testwait.Eventually(t, "the leader's record of "+sessionID+" with no principal", func() bool {
		record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
		return err == nil && found && !record.PrincipalRecorded
	})
}
