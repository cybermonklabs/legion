package main

import (
	"encoding/json"
	"fmt"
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
// a later pass are those of a session with no record, and no pass ever copies a message of it, though
// both sessions register as one principal later. The missing session's own handover is copied then, and
// a hidden one's after a claim made again. A hidden session of the claimant's own principal hands over.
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
	for _, page := range handoverPendingRecords(t, rig.harness.logs.String()) {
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
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PRIV"}, own)
	if warnings := rig.claimNaming(t, rig.personToken(claimantOf(own), gatePerson), claimantOf(own), roleOf(own), own); strings.Contains(strings.Join(warnings, " "), "message") {
		t.Errorf("a claim that names a hidden session of its own principal warns %q, want nothing of its messages", warnings)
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
		if n, want := copied(id), map[bool]int{true: 1}[id == missing]; n != want {
			t.Errorf("%s's own subject holds %d messages of %s once both register as one principal, want %d", claimantOf(id), n, id, want)
		}
	}
	if warnings := rig.claimNaming(t, rig.personToken(claimantOf(stopped), gatePerson), claimantOf(stopped), roleOf(stopped), stopped); strings.Contains(strings.Join(warnings, " "), "message") {
		t.Errorf("a claim that names a session of its own principal warns %q, want nothing of its messages", warnings)
	}
	passToTheEnd()
	if n := copied(stopped); n != 1 {
		t.Errorf("%s's own subject holds %d messages of %s after a claim whose handover stands, want 1", claimantOf(stopped), n, stopped)
	}
}

func dropPrincipal(t *testing.T, rig *gateRig, sessionID string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's known-session record: %v", sessionID, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatalf("decode %s: %v", entry.Value(), err)
	}
	delete(fields, "principal")
	delete(fields, "principal_recorded")
	value, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(sessionID, value); err != nil {
		t.Fatalf("write %s's known-session record: %v", sessionID, err)
	}
	testwait.Eventually(t, "the leader's record of "+sessionID+" with no principal", func() bool {
		record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
		return err == nil && found && !record.PrincipalRecorded
	})
}
