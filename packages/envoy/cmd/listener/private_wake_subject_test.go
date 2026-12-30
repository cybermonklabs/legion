package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	vaultedKey   = "VAULTED"
	vaultedToken = "vaulted"
	vaultedEvent = "notifications.dispatch.issue.VAULTED.VAULTED-7.comment.created"
	vaultedWake  = "private.VAULTED.notifications.legion.wake"
	sealedKey    = "SEALED"
	sealedWake   = "private.SEALED.notifications.legion.wake"
	openEvent    = "notifications.team.open-event"
)

type privateWakeRig struct {
	*wakeCopiesRig
	list *privateProjects
}

func newPrivateWakeRig(t *testing.T, projects ...string) *privateWakeRig {
	t.Helper()
	rig := &privateWakeRig{wakeCopiesRig: newWakeCopiesRig(t), list: listedCopy(projects...)}
	rig.listAged(0)
	held := rig.deps.delivery.wakeStore
	held.private, held.sessions, held.known = rig.list, rig.harness.sessions, rig.known
	rig.deps.delivery.wakeStore, rig.deps.wakes.store = held, held
	return rig
}

func newUnlistedWakeRig(t *testing.T) *privateWakeRig {
	t.Helper()
	rig := newPrivateWakeRig(t)
	rig.list.view.Store(nil)
	return rig
}

func (rig *privateWakeRig) listAged(age time.Duration) {
	at := time.Now()
	if view := rig.list.view.Load(); view != nil {
		at = view.readAt.Add(age)
	}
	rig.list.now = func() time.Time { return at }
}

func (rig *privateWakeRig) agentInside(t *testing.T, sessionID string) {
	t.Helper()
	rig.agentOf(t, sessionID, vaultedToken)
	registerScoped(t, rig.known, "of-the-vault", []string{vaultedKey}, sessionID)
}

func (rig *privateWakeRig) handStored(t *testing.T, topic string) uint64 {
	t.Helper()
	stored := rig.store(t, listenerTestEnvelope(topic, "event-on-"+topic))
	handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), stored)
	return stored
}

func everyWakeOf(t *testing.T, client *bus.Client, kind, name string) map[string][]wakeCopy {
	t.Helper()
	copies := storedWakeCopies(t, client, kind, name)
	messages, err := readStored(testwait.Context(t), client, contracts.PrivatePrefix+">")
	if err != nil {
		t.Fatalf("read what the stream holds under %s>: %v", contracts.PrivatePrefix, err)
	}
	for _, message := range messages {
		if !bus.IsLegionWakeSubject(message.Subject) {
			continue
		}
		wake := wakeCopy{seq: message.Sequence, subject: message.Subject, msgID: message.MsgID, data: message.Data}
		if err := json.Unmarshal(message.Data, &wake.item); err != nil {
			t.Fatalf("decode the wake at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if err := json.Unmarshal([]byte(wake.item.Payload), &wake.report); err != nil {
			t.Fatalf("decode the payload of the wake at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if wakeNamed(wake.report, kind, name) {
			copies[wake.subject] = append(copies[wake.subject], wake)
		}
	}
	return copies
}

func requireWakesOn(t *testing.T, what string, copies map[string][]wakeCopy, subjects ...string) {
	t.Helper()
	got, want := map[string]int{}, map[string]int{}
	for subject, held := range copies {
		got[subject] = len(held)
	}
	for _, subject := range subjects {
		want[subject] = 1
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the stream holds the wakes %v, want one on each of %v and no other", what, copies, subjects)
	}
}

func unsentWakesOf(t *testing.T, harness listenerDeliveryHarness, reason string) int64 {
	t.Helper()
	return counterValue(t, metricsBody(t, harness), privateWakesUnsentMetric+`{reason="`+reason+`"}`)
}

func requireUnsentWakes(t *testing.T, harness listenerDeliveryHarness, want map[string]int64) {
	t.Helper()
	for _, reason := range []string{unsentListUnread, unsentSessionUnread, unsentEventUnread, unsentProjectsDiffer, unsentRoleProjectsDiffer, unsentHostListener, unsentGivenUp} {
		if got := unsentWakesOf(t, harness, reason); got != want[reason] {
			t.Errorf("%s{reason=%q} = %d, want %d", privateWakesUnsentMetric, reason, got, want[reason])
		}
	}
}

func requireNoPublicTrace(t *testing.T, client *bus.Client, after uint64, words ...string) {
	t.Helper()
	messages, err := readStoredFrom(testwait.Context(t), client, ">", after+1)
	if err != nil {
		t.Fatalf("read what the stream holds after %d: %v", after, err)
	}
	for _, message := range messages {
		if strings.HasPrefix(message.Subject, contracts.PrivatePrefix) {
			continue
		}
		text := strings.ToLower(strings.Join([]string{message.Subject, message.MsgID, string(message.HeaderBlock), string(message.Data)}, "\n"))
		for _, word := range words {
			if strings.Contains(text, strings.ToLower(word)) {
				t.Errorf("the public message at %d on %s names %s: %s", message.Sequence, message.Subject, word, text)
			}
		}
	}
}

func TestTheRuleOfPrivateProjectsNamesTheSubjectsOfAWake(t *testing.T) {
	t.Parallel()
	listed := privateAnswer{projects: []string{vaultedKey, sealedKey}, readable: true}
	none := privateAnswer{readable: true}
	inVaulted := wakeEvent{projects: []string{vaultedKey}}
	lane := wakeEvent{projects: []string{vaultedKey}, lane: true}
	unplaced := wakeEvent{unread: true}
	of := func(owner string, projects ...string) wakeSession {
		read := wakeSession{named: true, owner: owner}
		if len(projects) > 0 {
			read.scopes = []sessionScope{{projects: projects, known: true}}
		}
		return read
	}
	shared := []string{bus.LegionWakeTopic}
	withProject := []string{bus.LegionWakeTopic, wakeRowProjectSubject}
	for _, row := range []struct {
		name     string
		project  wakeProject
		list     privateAnswer
		host     bool
		subjects []string
		reason   string
		waits    bool
	}{
		{name: "the list is unread", project: wakeProject{token: "acme", session: of("ACME")}, reason: unsentListUnread, waits: true},
		{name: "the list is unread, on a private lane", project: wakeProject{event: lane}, reason: unsentListUnread, waits: true},
		{name: "a private lane, two records that name the project", project: wakeProject{event: lane, session: of(vaultedKey, vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a private lane before the list names the project", project: wakeProject{event: lane, session: of(vaultedKey, vaultedKey)}, list: none, subjects: []string{vaultedWake}},
		{name: "a private lane, a session that nothing names", project: wakeProject{event: lane, session: of("")}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry alone", project: wakeProject{event: lane, session: of(vaultedKey)}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, a registration alone", project: wakeProject{event: lane, session: of("", vaultedKey)}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry and a registration that recorded no projects", project: wakeProject{event: lane, session: wakeSession{named: true, owner: vaultedKey, scopes: []sessionScope{{}}}}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry and a registration whose project Dispatch refused", project: wakeProject{event: lane, session: wakeSession{named: true, owner: vaultedKey, scopes: []sessionScope{{projects: []string{vaultedKey}, refused: []string{vaultedKey}, known: true}}}}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry and a registration with no broker token", project: wakeProject{event: lane, session: wakeSession{named: true, owner: vaultedKey, scopes: []sessionScope{{projects: []string{vaultedKey}, known: true, noToken: true}}}}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry that names no project any more and a record that still names it", project: wakeProject{event: lane, session: wakeSession{named: true, owner: vaultedKey, scopes: []sessionScope{{}, {projects: []string{vaultedKey}, known: true}}}}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, another project's agent", project: wakeProject{token: "acme", event: lane, session: of("ACME")}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, two records that differ", project: wakeProject{token: "acme", event: lane, session: of("ACME", vaultedKey)}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an entry and a registration for another project", project: wakeProject{event: lane, session: of(vaultedKey, "ACME")}, list: listed, reason: unsentProjectsDiffer},
		{name: "a private lane, an unread entry", project: wakeProject{event: lane, session: wakeSession{named: true, unread: true, scopes: []sessionScope{{projects: []string{vaultedKey}, known: true}}}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "a private lane, an unread registration", project: wakeProject{event: lane, session: wakeSession{named: true, unread: true, owner: vaultedKey}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "a private lane, an unread entry and a registration for another project", project: wakeProject{event: lane, session: wakeSession{named: true, unread: true, scopes: []sessionScope{{projects: []string{"ACME"}, known: true}}}}, list: listed, reason: unsentProjectsDiffer},
		{name: "a role whose name holds a private project's key", project: wakeProject{event: inVaulted}, list: listed, subjects: []string{vaultedWake}},
		{name: "a role whose name holds another project's private issue", project: roleWakeProject("legion-acme-vaulted-7-tester"), list: listed, reason: unsentRoleProjectsDiffer},
		{name: "a role whose name holds another project's private issue, the list is unread", project: roleWakeProject("legion-acme-vaulted-7-tester"), reason: unsentListUnread, waits: true},
		{name: "a role whose name holds another project's public issue", project: roleWakeProject("legion-acme-other-7-tester"), list: listed, subjects: withProject},
		{name: "a private project's role whose name holds its own issue", project: roleWakeProject("legion-vaulted-vaulted-7-tester"), list: listed, subjects: []string{vaultedWake}},
		{name: "a private project's role whose name holds another project's public issue", project: roleWakeProject("legion-vaulted-acme-7-tester"), list: listed, subjects: []string{vaultedWake}},
		{name: "a private project's role whose name holds another project's private issue", project: roleWakeProject("legion-vaulted-sealed-7-tester"), list: listed, reason: unsentRoleProjectsDiffer},
		{name: "a role under the claim key of another, private project", project: roleWakeProject("SEALED.legion-acme-acme-7-tester"), list: listed, reason: unsentRoleProjectsDiffer},
		{name: "a public subject that names a private project", project: wakeProject{event: inVaulted, session: of(vaultedKey, vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public subject that names a private project, another project's agent", project: wakeProject{token: "acme", event: inVaulted, session: of("ACME")}, list: listed, reason: unsentProjectsDiffer},
		{name: "an event of two private projects, an agent of one that may see both", project: wakeProject{event: wakeEvent{projects: []string{sealedKey, vaultedKey}}, session: of(vaultedKey, vaultedKey, sealedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "an event of two private projects, an agent of one that may see it alone", project: wakeProject{event: wakeEvent{projects: []string{sealedKey, vaultedKey}}, session: of(vaultedKey, vaultedKey)}, list: listed, reason: unsentProjectsDiffer},
		{name: "an event of no readable project, a session that names every private project", project: wakeProject{event: unplaced, session: of(vaultedKey, vaultedKey, sealedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "an event of no readable project, a session that names one private project of two", project: wakeProject{event: unplaced, session: of(vaultedKey, vaultedKey)}, list: listed, reason: unsentEventUnread},
		{name: "an event of no readable project, a public project's agent", project: wakeProject{token: "acme", event: unplaced, session: of("ACME", "ACME")}, list: listed, reason: unsentEventUnread},
		{name: "an event of no readable project, an unread registration", project: wakeProject{event: unplaced, session: wakeSession{named: true, unread: true, owner: vaultedKey}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "an event of no readable project, no private project", project: wakeProject{token: "acme", event: unplaced, session: of("ACME")}, list: none, subjects: withProject},
		{name: "a public subject that names a public project", project: wakeProject{token: "acme", event: wakeEvent{projects: []string{"INFRA"}}, session: of("ACME")}, list: listed, subjects: withProject},
		{name: "a public event, a private project's agent", project: wakeProject{token: vaultedToken, session: of(vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a record alone", project: wakeProject{session: of("", vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a record alone whose project Dispatch refused", project: wakeProject{session: wakeSession{named: true, scopes: []sessionScope{{projects: []string{vaultedKey}, refused: []string{vaultedKey}, known: true}}}}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, an entry that names no project any more and a record that still names one", project: wakeProject{session: wakeSession{named: true, scopes: []sessionScope{{}, {projects: []string{vaultedKey}, known: true}}}}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a record of two private projects", project: wakeProject{session: of("", vaultedKey, "INFRA", sealedKey)}, list: listed, subjects: []string{vaultedWake, sealedWake}},
		{name: "a public event, a public entry and a private record", project: wakeProject{token: "acme", session: of("ACME", vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a public entry that the record names too", project: wakeProject{token: "acme", session: of("ACME", "ACME", vaultedKey)}, list: listed, subjects: withProject},
		{name: "a public event, a session that nothing names", project: wakeProject{session: of("")}, list: listed, subjects: shared},
		{name: "a public event, an unread entry", project: wakeProject{session: wakeSession{named: true, unread: true}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "a public event, an unread entry and a record that names a private and a public project", project: wakeProject{session: wakeSession{named: true, unread: true, scopes: []sessionScope{{projects: []string{vaultedKey, "ACME"}, known: true}}}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "a public event, an unread entry, no private project", project: wakeProject{session: wakeSession{named: true, unread: true}}, list: none, subjects: shared},
		{name: "a host's listener, a private project's wake", project: wakeProject{event: inVaulted}, list: listed, host: true, reason: unsentHostListener},
		{name: "a host's listener, a public wake", project: wakeProject{token: "acme", session: of("ACME")}, list: listed, host: true, subjects: shared},
	} {
		subjects, unsent := wakeSubjects(row.project, row.list, row.host)
		reason, waits := "", false
		if unsent != nil {
			reason, waits = unsent.reason, unsent.waits
		}
		if !slices.Equal(subjects, row.subjects) || reason != row.reason || waits != row.waits {
			t.Errorf("%s: subjects %v, reason %q, held %t; want %v, %q, %t", row.name, subjects, reason, waits, row.subjects, row.reason, row.waits)
		}
	}
}

func TestEverySenderPutsAPrivateProjectsWakeOnItsSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	var raisedFor []string
	for _, producer := range wakeProducers() {
		t.Run(producer.site, func(t *testing.T) {
			raised := producer.raise(t, rig.wakeCopiesRig, vaultedToken)
			raisedFor = append(raisedFor, raised.name)
			copies := everyWakeOf(t, rig.harness.client, raised.kind, raised.name)
			requireWakesOn(t, producer.site, copies, vaultedWake)
			for _, wake := range copies[vaultedWake] {
				if wake.item.Topic != vaultedWake || wake.msgID != bus.ForwardMsgID(wake.item.DedupeKey, vaultedWake) {
					t.Errorf("the wake %v carries another topic or message id than its subject's", wake)
				}
			}
		})
	}
	published := rig.harness.logs.Lines("legion wake report published")
	if !strings.Contains(published, vaultedWake) {
		t.Errorf("no line names the private subject of a stored wake:\n%s", published)
	}
	for line := range strings.Lines(published) {
		if strings.Contains(line, `"role"`) || strings.Contains(line, `"session"`) || strings.Contains(line, `"topic"`) || strings.Contains(line, `"dedupe_key"`) {
			t.Errorf("the line of a private wake names its role, session, topic or dedupe key: %s", line)
		}
	}
	for _, name := range raisedFor {
		if strings.Contains(published, name) {
			t.Errorf("a line of a private wake names %s, which it was raised for", name)
		}
	}
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAPublicEventWakesAPrivateProjectsSessionOnThatProjectsSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey, sealedKey)
	const agent, recorded, ofTwo = "ses_inner_agent", "ses_inner_recorded", "ses_inner_of_two"
	want := map[string][]string{
		agent:               {vaultedWake},
		recorded:            {vaultedWake},
		ofTwo:               {vaultedWake, sealedWake},
		"ses_outside_agent": {bus.LegionWakeTopic, wakeRowProjectSubject},
		"ses_unknown":       {bus.LegionWakeTopic},
	}
	rig.agentOf(t, agent, vaultedToken)
	rig.agentOf(t, "ses_outside_agent", wakeRowProject)
	registerScoped(t, rig.known, "one-project", []string{vaultedKey}, recorded)
	registerScoped(t, rig.known, "two-projects", []string{sealedKey, vaultedKey}, ofTwo)
	for follower := range want {
		putWakeFollower(t, rig.harness, follower, openEvent, true)
	}
	stored := rig.handStored(t, openEvent)
	for follower, subjects := range want {
		requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), subjects...)
	}
	requireNoPublicTrace(t, rig.harness.client, stored, vaultedKey, sealedKey, agent, recorded, ofTwo)
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAPrivateEventWakesOnlyTheSessionsWhoseTwoRecordsNameItsProject(t *testing.T) {
	t.Parallel()
	const inside, entryAlone, recordAlone, outside, differs, unknown = "ses_inner_agent", "ses_entry_alone", "ses_record_alone", "ses_outside_agent", "ses_differs", "ses_unknown"
	followers := []string{inside, entryAlone, recordAlone, outside, differs, unknown}
	for _, row := range []struct{ name, subject string }{
		{"on the project's private lane", contracts.PrivateSubject(vaultedKey, vaultedEvent)},
		{"on a public subject that names the project", vaultedEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, vaultedKey)
			rig.agentInside(t, inside)
			rig.agentOf(t, entryAlone, vaultedToken)
			rig.agentOf(t, outside, wakeRowProject)
			rig.agentOf(t, differs, wakeRowProject)
			registerScoped(t, rig.known, "of-the-vault", []string{vaultedKey}, recordAlone, differs)
			for _, follower := range followers {
				putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
			}
			stored := storeOnSubject(t, rig.harness, row.subject, listenerTestEnvelope(vaultedEvent, "private-event"))
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), stored)
			for _, follower := range followers {
				var subjects []string
				if follower == inside {
					subjects = []string{vaultedWake}
				}
				requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), subjects...)
			}
			requireNoPublicTrace(t, rig.harness.client, stored, append([]string{vaultedKey}, followers...)...)
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: int64(len(followers) - 1)})
		})
	}
}

func (rig *privateWakeRig) wiredCfg() listenerDeliveryHandlerConfig {
	cfg := rig.cfg()
	cfg.private, cfg.known = rig.list, rig.known
	return cfg
}

func TestAStoppedAgentIsWokenByAPrivateEventOnlyWhereItsLastRegistrationLetsItReadTheProject(t *testing.T) {
	t.Parallel()
	const checked, refused, tokenless, old, narrowed = "ses_checked_agent", "ses_refused_agent", "ses_tokenless_agent", "ses_old_check_agent", "ses_narrowed_agent"
	const principal = "person:ada@example.com"
	for _, row := range []struct{ name, subject string }{
		{"on the project's private lane", contracts.PrivateSubject(vaultedKey, vaultedEvent)},
		{"on a public subject that names the project", vaultedEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, vaultedKey)
			named := session.TokenProjects{Named: []string{vaultedKey}}
			registerScope(t, rig.known, session.NewKnownScope(principal, named).WithCredential(true), checked)
			registerScope(t, rig.known, session.NewKnownScope(principal, session.TokenProjects{Named: named.Named, Refused: named.Named}).WithCredential(true), refused)
			registerScope(t, rig.known, session.NewKnownScope(principal, named).WithCredential(false), tokenless)
			entry := session.SessionEntry{MachineID: rig.harness.config.machineID, Projects: named.Named, BrokerToken: true, ProjectsCheckedAt: time.Now().Add(-time.Hour).UnixMilli()}
			if err := rig.harness.sessions.Put(old, entry); err != nil {
				t.Fatalf("register %s: %v", old, err)
			}
			if mailScope(entry, time.Now()).known {
				t.Fatalf("precondition: a check made at %d still counts for mail; want one that is too old", entry.ProjectsCheckedAt)
			}
			sessions := rig.harness.sessions
			if err := sessions.Put(narrowed, session.SessionEntry{MachineID: rig.harness.config.machineID, Projects: named.Named, BrokerToken: true}); err != nil {
				t.Fatalf("register %s: %v", narrowed, err)
			}
			registerScope(t, rig.known, session.NewKnownScope(principal, named).WithCredential(true), narrowed)
			credential, err := sessions.ReadCredential(testwait.Context(t), narrowed)
			if err != nil {
				t.Fatalf("read the credential of %s: %v", narrowed, err)
			}
			if _, narrows, err := sessions.NarrowTokenProjectsWithin(testwait.Context(t), narrowed, credential, session.TokenProjects{}); err != nil || !narrows {
				t.Fatalf("narrow %s to a token of no project: narrowed %t, %v", narrowed, narrows, err)
			}
			if scopes, _, err := lastScopes(sessions, rig.known, narrowed); err != nil || len(scopes) != 2 || scopes[0].known || !slices.Contains(scopes[1].projects, vaultedKey) {
				t.Fatalf("precondition: %s is judged by %+v, %v; want an entry that names nothing and a record that names %s", narrowed, scopes, err, vaultedKey)
			}
			want := map[string][]string{checked: {vaultedWake}, old: {vaultedWake}, refused: nil, tokenless: nil, narrowed: nil}
			for follower := range want {
				rig.agentOf(t, follower, vaultedToken)
				putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
			}
			stored := storeOnSubject(t, rig.harness, row.subject, listenerTestEnvelope(vaultedEvent, "private-event"))
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.wiredCfg()), stored)
			for follower, subjects := range want {
				requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), subjects...)
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: 3})
		})
	}
}

func TestAPrivateEventOnAPublicSubjectWaitsForTheListAsAWakeDoes(t *testing.T) {
	t.Parallel()
	const inside, outside = "ses_inner_agent", "ses_outside_agent"
	for _, age := range []time.Duration{wakeListAge + time.Nanosecond, privateProjectsStale} {
		t.Run(age.String(), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, vaultedKey)
			acks := watchAcks(t, rig.url)
			rig.agentInside(t, inside)
			rig.agentOf(t, outside, wakeRowProject)
			registerScoped(t, rig.known, "of-"+wakeRowProject, []string{strings.ToUpper(wakeRowProject)}, outside)
			for _, follower := range []string{inside, outside} {
				putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
			}
			seq, storedAt := rig.store(t, listenerTestEnvelope(vaultedEvent, "private-event")), time.Now()
			hand := func(delivered uint64) ackRecord {
				handStoredAt(t, rig.harness.client, durableTestHandler(t, rig.wiredCfg()), seq, delivered, storedAt)
				return acks.answer(t, storedAtConsumer, seq, delivered)
			}

			rig.listAged(age)
			if answer := hand(1); !answer.waited(heldWakeDelay(1)) {
				t.Errorf("with a list %s old the listener answered %s, want the message sent back for %s", age, answer, heldWakeDelay(1))
			}
			for _, follower := range []string{inside, outside} {
				requireWakesOn(t, follower+" with the old list", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 2})

			rig.listAged(0)
			if answer := hand(2); !answer.acknowledged() {
				t.Errorf("with a new list the listener answered %s, want the message acknowledged", answer)
			}
			requireWakesOn(t, inside+" with a new list", everyWakeOf(t, rig.harness.client, wakeKindFollowed, inside), vaultedWake)
			requireWakesOn(t, outside+" with a new list", everyWakeOf(t, rig.harness.client, wakeKindFollowed, outside))
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 2, unsentProjectsDiffer: 1})
		})
	}
}

func TestAMessageThatAStoppedFollowerMayNotReadStandsForNoLaterOneOnItsSubject(t *testing.T) {
	t.Parallel()
	const narrow = "ses_narrow_follower"
	rig := newPrivateWakeRig(t, vaultedKey)
	registerScoped(t, rig.known, "person:ada@example.com", []string{"INFRA"}, narrow)
	putWakeFollower(t, rig.harness, narrow, issueWild, true)
	rig.deps.delivery.wakesWithoutProject = newWakesWithoutProjectCounter(rig.harness.metrics)
	handler := durableTestHandler(t, rig.wiredCfg())
	withoutProject := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, rig.harness), wakesWithoutProjectMetric+`{kind="followed_topic",cause="no_entry"}`)
	}
	subject, notice := undeliveredFrame(t, "INFRA", "PUB")
	ack, err := rig.harness.client.JS().Publish(subject, notice)
	if err != nil {
		t.Fatalf("store the notice on %s: %v", subject, err)
	}
	handFollowedMessage(t, rig.harness.client, handler, ack.Sequence)
	requireWakesOn(t, "after a notice of a project that its token does not name", everyWakeOf(t, rig.harness.client, wakeKindFollowed, narrow))
	if counted := withoutProject(); counted != 0 {
		t.Errorf("the listener counted %d wakes of no project for a message that the session may not read, want none", counted)
	}
	handFollowedMessage(t, rig.harness.client, handler, rig.store(t, listenerTestEnvelope(subject, "later-event")))
	requireWakesOn(t, "after a later event on the subject", everyWakeOf(t, rig.harness.client, wakeKindFollowed, narrow), bus.LegionWakeTopic)
	if counted := withoutProject(); counted != 1 {
		t.Errorf("the listener counted %d wakes of no project after the later event, want one", counted)
	}
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAMessageToOneSessionInAPrivateProjectWakesItOnlyWhereItsTwoRecordsNameTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	const inside, outside = "ses_inner_agent", "ses_outside_agent"
	rig.agentInside(t, inside)
	rig.agentOf(t, outside, wakeRowProject)
	for sessionID, subjects := range map[string][]string{inside: {vaultedWake}, outside: nil} {
		item := listenerTestEnvelope(contracts.AgentSubject(vaultedKey, sessionID), "to-"+sessionID)
		stored := storeOnSubject(t, rig.harness, formSubject(t, vaultedKey, sessionID), item)
		handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), stored)
		requireWakesOn(t, sessionID, everyWakeOf(t, rig.harness.client, wakeKindAgent, sessionID), subjects...)
	}
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: 1})
}

func TestAMentionWhoseAddressNamesNoProjectIsAnEventOfTheProjectItsFrameNames(t *testing.T) {
	t.Parallel()
	const (
		privateMention = "mention, the outbox's copy: PRIV's comment"
		publicMention  = "mention, the outbox's copy: PUB's comment"
		unplaced       = "a Dispatch event naming neither a project nor an issue"
		privateWake    = "private.PRIV.notifications.legion.wake"
	)
	for _, sender := range []struct {
		name  string
		raise func(t *testing.T, rig *privateWakeRig, target string, item contracts.Envelope)
	}{
		{"a send through the HTTP API", func(t *testing.T, rig *privateWakeRig, target string, item contracts.Envelope) {
			request := postJSON("/v1/messages/send", messageJSON(t, map[string]any{
				"target_session": target, "source": "dispatch", "message": item.PayloadSummary, "payload": item.Payload,
			}, nil))
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), wakeRowPrincipal)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("Dispatch's send to %s: status %d, body %s; want 200", target, recorder.Code, recorder.Body)
			}
			awaitNoWakeInFlight(t, rig.deps.wakes)
		}},
		{"a stored message", func(t *testing.T, rig *privateWakeRig, _ string, item contracts.Envelope) {
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), rig.store(t, item))
		}},
	} {
		t.Run(sender.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, "PRIV")
			for i, row := range []struct {
				name, frame, project string
				subjects             []string
			}{
				{"the private project's agent", privateMention, "priv", []string{privateWake}},
				{"a public project's agent", privateMention, wakeRowProject, nil},
				{"a public project's agent, a public project's mention", publicMention, wakeRowProject, []string{bus.LegionWakeTopic, wakeRowProjectSubject}},
				{"the private project's agent, no readable project", unplaced, "priv", []string{privateWake}},
				{"a public project's agent, no readable project", unplaced, wakeRowProject, nil},
			} {
				target := fmt.Sprintf("ses_mentioned_%d", i)
				rig.agentOf(t, target, row.project)
				registerScoped(t, rig.known, "of-"+row.project, []string{strings.ToUpper(row.project)}, target)
				item := readdressed(t, row.frame, target)
				item.DedupeKey = "to-" + target
				sender.raise(t, rig, target, item)
				requireWakesOn(t, row.name, everyWakeOf(t, rig.harness.client, wakeKindAgent, target), row.subjects...)
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: 1, unsentEventUnread: 1})
		})
	}
}

func TestAWakeTheEventsProjectRefusesStandsForNoLaterEventOnItsSubject(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, "PRIV")
	const outside = "ses_outside_agent"
	rig.agentOf(t, outside, wakeRowProject)
	putWakeFollower(t, rig.harness, outside, openEvent, true)
	handler := durableTestHandler(t, rig.cfg())
	ofPrivate := readdressed(t, "mention, the outbox's copy: PRIV's comment", outside)
	ofPrivate.Topic = openEvent
	handFollowedMessage(t, rig.harness.client, handler, rig.store(t, ofPrivate))
	requireWakesOn(t, "after a private project's event", everyWakeOf(t, rig.harness.client, wakeKindFollowed, outside))
	handFollowedMessage(t, rig.harness.client, handler, rig.store(t, listenerTestEnvelope(openEvent, "public-event")))
	requireWakesOn(t, "after a public event", everyWakeOf(t, rig.harness.client, wakeKindFollowed, outside), bus.LegionWakeTopic, wakeRowProjectSubject)
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: 1})
}

func TestAPrivateEventWakesEachStoppedFollowerOnceAndShowsNothingInPublic(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	followers := []string{"ses_inner_agent", "ses_inner_second"}
	for _, follower := range followers {
		rig.agentInside(t, follower)
		putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
	}
	stored := storeOnSubject(t, rig.harness, contracts.PrivateSubject(vaultedKey, vaultedEvent), listenerTestEnvelope(vaultedEvent, "private-event"))
	at := time.Now()
	requireNothingInPublic(t, rig.harness, func() {
		for range 2 {
			cfg := rig.cfg()
			cfg.now = func() time.Time { return at }
			cfg.followedWakes = &followedWakeMemo{}
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, cfg), stored)
		}
	})
	for _, follower := range followers {
		requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
	}
	requireUnsentWakes(t, rig.harness, nil)
}

const storedAtConsumer = "listener-stored-at"

func handStoredAt(t *testing.T, client *bus.Client, handler natsgo.MsgHandler, seq, delivered uint64, at time.Time) {
	t.Helper()
	stored, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read stored message %d: %v", seq, err)
	}
	sub, err := client.Conn.SubscribeSync(natsgo.NewInbox())
	if err != nil {
		t.Fatalf("subscribe for the message to be bound to: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	handler(&natsgo.Msg{
		Sub: sub, Subject: stored.Subject, Data: stored.Data,
		Reply: fmt.Sprintf("$JS.ACK.%s.%s.%d.%d.%d.%d.0", bus.Stream, storedAtConsumer, delivered, seq, delivered, at.UnixNano()),
	})
}

func TestAnEventHandledInALaterIntervalWakesItsFollowerOnce(t *testing.T) {
	t.Parallel()
	const follower = "ses_late_follower"
	boundary := time.Now().Truncate(followedWakeInterval)
	storedAt := boundary.Add(-time.Second)
	for _, row := range []struct {
		name      string
		restarted bool
		repeats   int
	}{
		{"by one listener", false, 0},
		{"by a listener that started again", true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t)
			putWakeFollower(t, rig.harness, follower, openEvent, true)
			seq := rig.store(t, listenerTestEnvelope(openEvent, "late-event"))
			for _, handledAt := range []time.Time{storedAt, boundary.Add(time.Second), boundary.Add(time.Hour)} {
				cfg := rig.cfg()
				cfg.now = func() time.Time { return handledAt }
				if row.restarted {
					cfg.followedWakes = &followedWakeMemo{}
				}
				handStoredAt(t, rig.harness.client, durableTestHandler(t, cfg), seq, 1, storedAt)
			}
			copies := everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower)
			requireWakesOn(t, "an event handled in three intervals", copies, bus.LegionWakeTopic)
			for _, wake := range copies[bus.LegionWakeTopic] {
				if want := followedWakeID(follower, openEvent, storedAt); wake.msgID != want {
					t.Errorf("the wake's message id is %q, want %q, of the interval that the event was stored in", wake.msgID, want)
				}
			}
			repeated := strings.Count(rig.harness.logs.Lines("legion wake report was already stored"), "\n")
			if repeated != row.repeats {
				t.Errorf("the listener published the wake again %d times, want %d", repeated, row.repeats)
			}
		})
	}
}

func TestAHeldWakeIsStillOwedAfterALaterIntervalsWakeOnItsTopic(t *testing.T) {
	t.Parallel()
	const follower = "ses_twice_owed_follower"
	rig := newUnlistedWakeRig(t)
	putWakeFollower(t, rig.harness, follower, openEvent, true)
	boundary := time.Now().Truncate(followedWakeInterval)
	earlier, later := boundary.Add(-time.Second), boundary.Add(time.Second)
	now := earlier
	cfg := rig.cfg()
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, cfg)

	held := rig.store(t, listenerTestEnvelope(openEvent, "event-before-the-boundary"))
	handStoredAt(t, rig.harness.client, handler, held, 1, earlier)
	requireWakesOn(t, "while the list is unread", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))

	rig.list.recordRead(nil, "", rig.list.now())
	now = later
	next := rig.store(t, listenerTestEnvelope(openEvent, "event-after-the-boundary"))
	handStoredAt(t, rig.harness.client, handler, next, 1, later)
	handStoredAt(t, rig.harness.client, handler, held, 2, earlier)

	var got []string
	for subject, wakes := range everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower) {
		for _, wake := range wakes {
			got = append(got, subject+" "+wake.msgID)
		}
	}
	want := []string{
		bus.LegionWakeTopic + " " + followedWakeID(follower, openEvent, earlier),
		bus.LegionWakeTopic + " " + followedWakeID(follower, openEvent, later),
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the stream holds the wakes %q, want one of each event's interval: %q", got, want)
	}
}

func TestTheMemoOfFollowedWakesStaysBounded(t *testing.T) {
	t.Parallel()
	memo := &followedWakeMemo{}
	wake := func(interval int64, key followedWakeKey) {
		if pending, first := memo.begin(interval, key); first {
			memo.finish(interval, key, pending, nil)
		}
	}
	key := followedWakeKey{session: "ses_follower", subject: openEvent}
	for interval := range int64(followedWakeIntervals + 1) {
		wake(interval, key)
	}
	wake(0, key)
	if held := len(memo.intervals); held != followedWakeIntervals {
		t.Errorf("the memo holds %d intervals, want %d", held, followedWakeIntervals)
	}
	if memo.stored(0, key) || !memo.stored(1, key) || !memo.stored(followedWakeIntervals, key) {
		t.Errorf("the memo holds the wrong intervals: %d first and %d last of its %d, want 1 and %d",
			slices.Min(slices.Collect(maps.Keys(memo.intervals))), slices.Max(slices.Collect(maps.Keys(memo.intervals))), followedWakeIntervals, followedWakeIntervals)
	}
	for i := range followedWakesKept + 1 {
		wake(followedWakeIntervals, followedWakeKey{session: strconv.Itoa(i), subject: openEvent})
	}
	if held := len(memo.intervals[followedWakeIntervals]); held != followedWakesKept {
		t.Errorf("the memo holds %d wakes of one interval, want %d", held, followedWakesKept)
	}

	now := time.Unix(1_800_000_000, 0)
	reads := 0
	project := func(session string) {
		t.Helper()
		if got := memo.project(now, session, func() wakeProject {
			reads++
			return wakeProject{token: session, session: wakeSession{unread: true}}
		}); got.token != session {
			t.Errorf("the memo answers the project %q for session %s, want its own", got.token, session)
		}
	}
	for i := range followedWakesKept + 1 {
		project(strconv.Itoa(i))
	}
	if held := len(memo.projects); held != followedWakesKept || reads != followedWakesKept+1 {
		t.Errorf("after %d reads the memo holds %d sessions' projects, want %d of %d", reads, held, followedWakesKept, followedWakesKept+1)
	}
	reads = 0
	project("0")
	if reads != 0 {
		t.Errorf("the memo read a project that it holds %d times more, want none", reads)
	}
	project(strconv.Itoa(followedWakesKept))
	if reads != 1 {
		t.Errorf("the memo made %d reads for the session past its bound, want one", reads)
	}
	memo.forgetProjectAt("0", now)
	reads = 0
	project("0")
	project("0")
	if held := len(memo.projects); held != followedWakesKept || reads != 1 {
		t.Errorf("the memo holds %d projects after %d reads of one that it was to forget, want %d after one", held, reads, followedWakesKept)
	}
}

func TestAnUnreadAnswerThatEndsLateEndsNoOtherReadOfTheEntry(t *testing.T) {
	t.Parallel()
	const follower = "ses_follower"
	memo := &followedWakeMemo{}
	first := time.Unix(1_800_000_000, 0)
	memo.project(first, follower, func() wakeProject { return wakeProject{session: wakeSession{unread: true}} })
	next := first.Add(followedWakeInterval)
	end := next.Add(followedUnreadKept)
	memo.project(next, follower, func() wakeProject {
		memo.forgetProjectAt(follower, end)
		return wakeProject{token: "acme"}
	})
	memo.forgetProjectAt(follower, end)
	if got := memo.project(end, follower, func() wakeProject { return wakeProject{token: "read again"} }); got.token != "acme" {
		t.Errorf("%s after the entry was read, the memo answers %q, want the answer of that read, %q", followedUnreadKept, got.token, "acme")
	}
}

func TestAWakeIsHeldWhereTheListWasReadMoreThanTenSecondsAgo(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	acks := watchAcks(t, rig.url)
	const follower = "ses_outside_agent"
	rig.agentOf(t, follower, wakeRowProject)
	putWakeFollower(t, rig.harness, follower, openEvent, true)
	seq, storedAt := rig.store(t, listenerTestEnvelope(openEvent, "event-with-an-old-list")), time.Now()
	hand := func(delivered uint64) ackRecord {
		handStoredAt(t, rig.harness.client, durableTestHandler(t, rig.cfg()), seq, delivered, storedAt)
		return acks.answer(t, storedAtConsumer, seq, delivered)
	}

	rig.listAged(10*time.Second + time.Nanosecond)
	if answer := hand(1); !answer.waited(heldWakeDelay(1)) {
		t.Errorf("with a list older than 10 seconds the listener answered %s, want the message sent back for %s", answer, heldWakeDelay(1))
	}
	requireWakesOn(t, "with a list older than 10 seconds", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
	if projects, readable := rig.list.current(); !readable || !slices.Equal(projects, []string{vaultedKey}) {
		t.Errorf("the list that frames are judged by reads %v, %t; want it still read", projects, readable)
	}

	rig.listAged(10 * time.Second)
	if answer := hand(2); !answer.acknowledged() {
		t.Errorf("with a list 10 seconds old the listener answered %s, want the message acknowledged", answer)
	}
	requireWakesOn(t, "with a list 10 seconds old", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), bus.LegionWakeTopic, wakeRowProjectSubject)
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
}

func TestTheCountOfUnsentWakesIsBoundedInWhatItKeeps(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	unsent := newUnsentWakes(met)
	logs := &lockedBuffer{}
	logger := logging.NewWithWriter("test", logs)
	wake := &unsentWake{reason: unsentListUnread, waits: true}
	at := time.Unix(1_800_000_000, 0).Truncate(followedWakeInterval)
	const past = 2
	for i := range unsentWakesKept + past {
		for range 2 {
			unsent.withheld(logger, wake, "wake-"+strconv.Itoa(i), at)
		}
	}
	if kept := len(unsent.counted); kept != unsentWakesKept {
		t.Errorf("the count keeps %d wakes of one interval, want %d", kept, unsentWakesKept)
	}
	counted := func() int64 {
		t.Helper()
		recorder := httptest.NewRecorder()
		met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return counterValue(t, recorder.Body.String(), privateWakesUnsentMetric+`{reason="`+unsentListUnread+`"}`)
	}
	if got := counted(); got != unsentWakesKept+2*past {
		t.Errorf("the metric counts %d wakes, want each of the first %d once and each past them at both tries", got, unsentWakesKept)
	}
	if lines := strings.Count(logs.String(), privateWakesUnsentLine); lines != 1 {
		t.Errorf("the listener logged %d lines of the interval's unsent wakes, want one", lines)
	}
	unsent.withheld(logger, wake, "wake-0", at.Add(followedWakeInterval))
	if kept := len(unsent.counted); kept != 1 {
		t.Errorf("the count keeps %d wakes at the first of the next interval, want one", kept)
	}

	const unnamed = 3
	projectLogs := &lockedBuffer{}
	projectLogger := logging.NewWithWriter("test", projectLogs)
	withheld := func(i int, at time.Time) {
		project := &unsentWake{reason: unsentListUnread, projects: []string{fmt.Sprintf("PROJECT%dX", i)}, waits: true}
		unsent.withheld(projectLogger, project, "project-wake-"+strconv.Itoa(i), at)
	}
	requireLines := func(what string, named, bound int) {
		t.Helper()
		logged := projectLogs.String()
		if got := strings.Count(logged, privateWakesUnsentLine); got != named {
			t.Errorf("%s: the listener named projects on %d lines, want %d", what, got, named)
		}
		if got := strings.Count(logged, unsentUnnamedLine); got != bound {
			t.Errorf("%s: the listener said on %d lines that it names no further projects, want %d", what, got, bound)
		}
	}
	before, crowded := counted(), at.Add(2*followedWakeInterval)
	for i := range unsentLinesKept + unnamed {
		for range 2 {
			withheld(i, crowded)
		}
	}
	requireLines("in an interval of many projects", unsentLinesKept, 1)
	if kept := len(unsent.logged); kept != unsentLinesKept {
		t.Errorf("the listener keeps %d lines of one interval, want %d", kept, unsentLinesKept)
	}
	if got := counted() - before; got != unsentLinesKept+unnamed {
		t.Errorf("the metric counts %d wakes of the many projects, want each of the %d once", got, unsentLinesKept+unnamed)
	}
	last := fmt.Sprintf("PROJECT%dX", unsentLinesKept)
	if strings.Contains(projectLogs.String(), last) {
		t.Errorf("the listener named %s, the first project past its bound", last)
	}
	withheld(unsentLinesKept, crowded.Add(followedWakeInterval))
	requireLines("in the next interval", unsentLinesKept+1, 1)
	if !strings.Contains(projectLogs.String(), last) {
		t.Errorf("the listener does not name %s in the next interval", last)
	}
}

func TestAWakeHeldForTheUnreadListGoesOnceByItself(t *testing.T) {
	t.Parallel()
	const inside, outside = "ses_inner_agent", "ses_outside_agent"
	for _, row := range []struct {
		name, subject, topic, kind string
		want                       map[string][]string
		differ                     int64
	}{
		{
			name: "a public event", subject: openEvent, topic: openEvent, kind: wakeKindFollowed,
			want: map[string][]string{inside: {vaultedWake}, outside: {bus.LegionWakeTopic, wakeRowProjectSubject}},
		},
		{
			name: "a private event", subject: "private.VAULTED." + vaultedEvent, topic: vaultedEvent, kind: wakeKindFollowed,
			want: map[string][]string{inside: {vaultedWake}, outside: nil}, differ: 1,
		},
		{
			name: "an agent message", subject: contracts.LegacyAgentSubject(inside), topic: contracts.LegacyAgentSubject(inside), kind: wakeKindAgent,
			want: map[string][]string{inside: {vaultedWake}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnlistedWakeRig(t)
			rig.agentInside(t, inside)
			rig.agentOf(t, outside, wakeRowProject)
			if row.kind == wakeKindFollowed {
				for follower := range row.want {
					putWakeFollower(t, rig.harness, follower, row.topic, true)
				}
			}
			ack, err := rig.harness.client.JS().Publish(row.subject, marshalListenerEnvelope(t, listenerTestEnvelope(row.topic, "held-event")))
			if err != nil {
				t.Fatalf("store the event on %s: %v", row.subject, err)
			}
			const durable = "listener-held-wakes"
			startDurable(t, rig.harness, jetStreamDeliveryHandler(rig.cfg()), durable, row.subject)
			testwait.Until(t, "the listener to hold every wake of the event", func() (int64, bool) {
				held := unsentWakesOf(t, rig.harness, unsentListUnread)
				return held, held == int64(len(row.want))
			})
			info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, durable)
			if err != nil {
				t.Fatalf("read the durable %s: %v", durable, err)
			}
			if info.NumAckPending != 1 || info.AckFloor.Stream >= ack.Sequence {
				t.Errorf("the durable holds %d messages with everything through %d acknowledged, want the event at %d still there", info.NumAckPending, info.AckFloor.Stream, ack.Sequence)
			}
			for sessionID := range row.want {
				requireWakesOn(t, sessionID+" while the list is unread", everyWakeOf(t, rig.harness.client, row.kind, sessionID))
			}

			rig.list.recordRead([]string{vaultedKey}, "", rig.list.now())
			awaitDurableState(t, rig.harness.client, durable, 0, ack.Sequence)
			for sessionID, subjects := range row.want {
				requireWakesOn(t, sessionID+" once the list reads", everyWakeOf(t, rig.harness.client, row.kind, sessionID), subjects...)
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: int64(len(row.want)), unsentProjectsDiffer: row.differ})
		})
	}
}

func TestAWakeStillHeldAtItsMessagesLastTryIsCountedAsGivenUp(t *testing.T) {
	t.Parallel()
	rig := newUnlistedWakeRig(t)
	const follower = "ses_outside_agent"
	rig.agentOf(t, follower, wakeRowProject)
	putWakeFollower(t, rig.harness, follower, openEvent, true)
	rig.handStored(t, openEvent)
	requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1, unsentGivenUp: 1})
	if lines := rig.harness.logs.Lines(heldWakesGivenUpLine); strings.Count(lines, "\n") != 1 {
		t.Errorf("the listener logged these lines of the wake it gave up, want one:\n%s", lines)
	}
}

func TestARoleWakeHeldForTheUnreadListGoesOnceOrIsGivenUpAtItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads bool
	}{
		{"the list reads again", true},
		{"the list stays unread", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnlistedWakeRig(t)
			start := time.Unix(1_800_000_000, 0)
			reportClock := clocktest.New(start)
			reporter := newWakeReporter(newTestReportKeeper(t, reportClock), rig.harness.client)
			reporter.store = rig.deps.wakes.store
			rig.deps.wakes = reporter
			role := rig.role(vaultedToken)
			if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
				t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
			}
			reportClock.AwaitArmedAt(t, "the held wake's next try", start.Add(reportRetry))
			requireWakesOn(t, "while the list is unread", everyWakeOf(t, rig.harness.client, wakeKindRole, role))
			if kept := testwait.Until(t, "the listener's line of the held wake", func() (string, bool) {
				lines := rig.harness.logs.Lines(reportKeptLine)
				return lines, lines != ""
			}); strings.Contains(kept, vaultedToken) {
				t.Errorf("the line of the held wake names its role: %s", kept)
			}
			if row.reads {
				rig.list.recordRead([]string{vaultedKey}, "", rig.list.now())
				reportClock.Set(start.Add(reportRetry))
				awaitNoWakeInFlight(t, reporter)
				requireWakesOn(t, "once the list reads", everyWakeOf(t, rig.harness.client, wakeKindRole, role), vaultedWake)
				requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
				return
			}
			last := start.Add(heldWakeMax - reportRetry)
			reportClock.Set(last)
			past := last.Add(2 * reportRetry)
			reportClock.AwaitArmedAt(t, "the last try before the bound to end", past)
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
			reportClock.Set(past)
			awaitNoWakeInFlight(t, reporter)
			requireWakesOn(t, "at the first try past the bound", everyWakeOf(t, rig.harness.client, wakeKindRole, role))
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1, unsentGivenUp: 1})
		})
	}
}

func TestAWakeWaitsUntilTheListenerReadsWhoseSessionItNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject, topic string }{
		{"a public event", openEvent, openEvent},
		{"a private event", contracts.PrivateSubject(vaultedKey, vaultedEvent), vaultedEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, vaultedKey)
			const follower = "ses_inner_agent"
			rig.agentInside(t, follower)
			putWakeFollower(t, rig.harness, follower, row.topic, true)
			cfg := rig.cfg()
			agents := cfg.handoff.agents
			opened := agents.state.Load()
			agents.state.Store(&legionAgentState{unavailable: "not open"})
			stored := storeOnSubject(t, rig.harness, row.subject, listenerTestEnvelope(row.topic, "held-event"))
			const durable = "listener-unread-session"
			startDurable(t, rig.harness, jetStreamDeliveryHandler(cfg), durable, row.subject)
			testwait.Until(t, "the listener to hold the wake", func() (int64, bool) {
				held := unsentWakesOf(t, rig.harness, unsentSessionUnread)
				return held, held == 1
			})
			requireWakesOn(t, "while the entry is unread", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
			agents.state.Store(opened)
			awaitDurableState(t, rig.harness.client, durable, 0, stored)
			requireWakesOn(t, "once the entry reads", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
		})
	}
}

func TestAProjectsSwitchMovesTheNextWakeOfTheSameSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t)
	const follower = "ses_inner_agent"
	rig.agentOf(t, follower, vaultedToken)
	putWakeFollower(t, rig.harness, follower, "notifications.team.>", true)
	public := []string{bus.LegionWakeTopic, contracts.LegionWakeSubject(vaultedToken)}
	for _, step := range []struct {
		topic    string
		private  []string
		subjects []string
	}{
		{"notifications.team.before-the-switch", nil, public},
		{"notifications.team.after-the-switch", []string{vaultedKey}, []string{vaultedWake}},
		{"notifications.team.public-again", nil, public},
	} {
		rig.list.recordRead(step.private, "", rig.list.now())
		rig.handStored(t, step.topic)
		copies := everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower)
		for subject, held := range copies {
			copies[subject] = slices.DeleteFunc(held, func(wake wakeCopy) bool { return wake.report.Topic != step.topic })
			if len(copies[subject]) == 0 {
				delete(copies, subject)
			}
		}
		requireWakesOn(t, step.topic, copies, step.subjects...)
	}
}

func TestAPrivateWakeGoesWhereTheProjectsDaemonReadsIt(t *testing.T) {
	t.Parallel()
	consumers, err := natsgrant.DaemonConsumers(vaultedKey)
	if err != nil {
		t.Fatalf("name the consumers of %s's daemon: %v", vaultedKey, err)
	}
	name := consumernames.DaemonConsumerName(vaultedKey, consumernames.DaemonPrivateWake)
	at := slices.IndexFunc(consumers, func(consumer natsgrant.DaemonConsumer) bool { return consumer.Name == name })
	if at < 0 {
		t.Fatalf("the daemon of %s opens no consumer %s: %+v", vaultedKey, name, consumers)
	}
	if subject := privateWakeSubject(vaultedKey); subject != consumers[at].Filter {
		t.Fatalf("the listener sends %s's private wakes on %s, and its daemon reads %s", vaultedKey, subject, consumers[at].Filter)
	}
}

func TestAPrivateWakePublishesUnderTheListenersAndDispatchsGrants(t *testing.T) {
	t.Parallel()
	const machine = "test-machine"
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: dispatch, password: dispatch, permissions: %s }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine, storeWords)), grantPermissions(natsgrant.Dispatch(machine, storeWords)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	for _, user := range []string{"listener", "dispatch"} {
		t.Run(user, func(t *testing.T) {
			client, err := bus.ConnectOwningStream([]string{asUser(t, uri, user)}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
				bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect as the %s user: %v", user, err)
			}
			t.Cleanup(client.Close)
			role := "legion-vaulted-vaulted-1-" + user
			report := wakeReport{Kind: wakeKindRole, Role: role, At: time.Now().UnixMilli()}
			if err := (wakeStore{private: listedCopy(vaultedKey)}).storeKeyedWake(context.Background(), heldToTheGiveUp(t), client, logging.New("test"),
				report, sweptRoleWakeID(role, time.Now()), roleWakeProject(role)); err != nil {
				t.Fatalf("store the private wake as the %s user: %v", user, err)
			}
			requireWakesOn(t, "the wake of the "+user+" user", everyWakeOf(t, client, wakeKindRole, role), vaultedWake)
		})
	}
}
