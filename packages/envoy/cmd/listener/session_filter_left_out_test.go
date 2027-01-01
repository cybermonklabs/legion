package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

//nolint:paralleltest // it swaps the clock and memory of registrationLeftOutLogs, the one left-out limiter every registration handler in the process shares (leftOutLogLimiter.isolate), and asserts on the WARN lines that limiter gates.
func TestATopicTheFilterLeavesOutIsNamedLoggedAndKeptOutOfTheRow(t *testing.T) {
	const (
		outside  = "*.team.foo"
		pairFoo  = "notifications.envoy.exceptions.foo.*"
		pairBar  = "notifications.envoy.exceptions.*.bar"
		merged   = "notifications.envoy.exceptions.>"
		kept     = "notifications.team.deploy"
		leftLine = "listener left a topic out of the session's consumer filter"
		sesA     = "ses_left_out_a"
		sesB     = "ses_left_out_b"
		sesC     = "ses_left_out_c"
		counted  = "ses_left_out_counted"
	)
	matched := map[string]string{outside: "notifications.team.foo", pairFoo: "notifications.envoy.exceptions.foo.bar", pairBar: "notifications.envoy.exceptions.foo.bar"}
	reason := map[string]string{outside: "begin with the literal notifications.", pairFoo: merged, pairBar: merged}
	for topic, subject := range matched {
		if !bus.SubjectContains(topic, subject) {
			t.Fatalf("%s does not match %s, so the recipient check below could not see it", topic, subject)
		}
	}
	if !bus.StreamCaptures(matched[outside]) {
		t.Fatalf("no stream subject captures %s, so a publish on it is refused and carries no count", matched[outside])
	}

	t.Cleanup(registrationLeftOutLogs.isolate(nil))
	rig := newRecipientRig(t)
	registry := rig.harness.registry
	register := func(t *testing.T, sessionID string, topics ...string) interestSubscribeAnswer {
		t.Helper()
		var answer interestSubscribeAnswer
		if err := json.Unmarshal([]byte(rig.post(t, "/v1/interests/subscribe", consumerRegistration(sessionID, "e", topics...))), &answer); err != nil {
			t.Fatalf("decode the registration's answer: %v", err)
		}
		return answer
	}
	named := func(t *testing.T, answer interestSubscribeAnswer, leftOut ...string) {
		t.Helper()
		for _, topic := range leftOut {
			var found []string
			for _, warning := range answer.Warnings {
				if strings.HasPrefix(warning, topic+" was not registered: ") {
					found = append(found, warning)
				}
			}
			if len(found) != 1 || !strings.Contains(found[0], reason[topic]) {
				t.Errorf("warnings %q name %s %d times, want once, as not registered because of %s", answer.Warnings, topic, len(found), reason[topic])
			}
		}
		for _, warning := range answer.Warnings {
			if strings.HasPrefix(warning, kept+" ") {
				t.Errorf("warnings %q name %s, which the filter keeps", answer.Warnings, kept)
			}
		}
	}
	logged := func(t *testing.T, logs, sessionID, from string, leftOut ...string) {
		t.Helper()
		for _, topic := range leftOut {
			lines := linesIn(logs, leftLine, map[string]any{"session_id": sessionID, "topic": topic, "from": from})
			if len(lines) != 1 || lines[0]["level"] != "WARN" {
				t.Errorf("the log holds %v for %s and %s from %s, want one WARN line %q:\n%s", lines, sessionID, topic, from, leftLine, logs)
				continue
			}
			wantKind, wantMerged := "merges_into_private", any(merged)
			if topic == outside {
				wantKind, wantMerged = "no_notifications_prefix", nil
			}
			if lines[0]["kind"] != wantKind || lines[0]["merged"] != wantMerged {
				t.Errorf("the WARN line for %s from %s has kind %v and merged %v, want %s and %v", topic, from, lines[0]["kind"], lines[0]["merged"], wantKind, wantMerged)
			}
		}
	}
	recipients := func(t *testing.T, subject string) int {
		t.Helper()
		total, _ := recipientCounts(t.Context(), rig.deps, subject, recipientSender, true)
		if total == nil {
			t.Fatalf("a publish on %s carries no count, so the count cannot be read", subject)
		}
		return *total
	}
	outOfRow := func(t *testing.T, sessionID, keptTopic string, leftOut ...string) {
		t.Helper()
		row, _, err := registry.RefreshAt(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("read the interest row of %s: %v", sessionID, err)
		}
		for _, topic := range leftOut {
			if slices.Contains(row.Topics, topic) {
				t.Errorf("the interest row of %s holds %v, %s among them", sessionID, row.Topics, topic)
			}
		}
		if !slices.Contains(row.Topics, keptTopic) {
			t.Errorf("the interest row of %s holds %v, without %s", sessionID, row.Topics, keptTopic)
		}
		for _, topic := range leftOut {
			if slices.ContainsFunc(registry.MatchAllMachines(matched[topic]), func(interest store.Interest) bool { return interest.SessionID == sessionID }) {
				t.Errorf("a publish on %s finds %s's row through %s", matched[topic], sessionID, topic)
			}
		}
		if got := recipients(t, keptTopic); got != 1 {
			t.Errorf("a publish on %s, which %s alone follows, counts %d recipients, want 1", keptTopic, sessionID, got)
		}
	}

	t.Run("a registration that names a topic with a wildcard first token", func(t *testing.T) {
		const keptA = kept + "-a"
		before := rig.harness.logs.Len()
		answer := register(t, sesA, outside, keptA)
		named(t, answer, outside)
		logged(t, rig.harness.logs.String()[before:], sesA, "registration", outside)
		outOfRow(t, sesA, keptA, outside)
		if got := recipients(t, matched[outside]); got != 0 {
			t.Errorf("a publish on %s counts %d recipients, want none: only %s's %s matches it", matched[outside], got, sesA, outside)
		}
		filters := rig.filters(t, sesA)
		if slices.Contains(filters, outside) || !slices.Contains(filters, keptA) {
			t.Errorf("the consumer of %s filters on %v, want %s and not %s", sesA, filters, keptA, outside)
		}
	})

	t.Run("an earlier build's row that holds both kinds", func(t *testing.T) {
		const keptB = kept + "-b"
		leftOut := []string{outside, pairFoo, pairBar}
		register(t, sesB, keptB)
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("open the interest bucket: %v", err)
		}
		earlier, err := json.Marshal(store.Interest{SessionID: sesB, MachineID: "test-machine", UpdatedAt: contracts.NowMillis(), Topics: append([]string{contracts.LegacyAgentSubject(sesB), keptB}, leftOut...)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(sesB, earlier); err != nil {
			t.Fatalf("store %s's row as an earlier build stored it: %v", sesB, err)
		}
		ctx := testwait.Context(t)
		before := rig.harness.logs.Len()
		if _, outcome, _ := rig.deps.consumers.storedFilterStep(ctx, registry, sesB, "left-out test", rig.deps.consumers.bucketRow(registry, rig.deps.sessions, sesB, "left-out test")); outcome != filterWriteLanded {
			t.Errorf("storedFilterStep for %s answered %v, want a write that landed", sesB, outcome)
		}
		logged(t, rig.harness.logs.String()[before:], sesB, "stored_row", leftOut...)

		before = rig.harness.logs.Len()
		answer := register(t, sesB, keptB)
		named(t, answer, leftOut...)
		logged(t, rig.harness.logs.String()[before:], sesB, "registration", leftOut...)
		outOfRow(t, sesB, keptB, leftOut...)
	})

	t.Run("an earlier build's row and record before the session's next registration", func(t *testing.T) {
		const keptC = kept + "-c"
		earlier := []string{contracts.LegacyAgentSubject(sesC), keptC, outside, pairFoo, pairBar}
		rig.register(t, counted, []string{matched[outside]})
		if _, err := registry.Upsert(store.Interest{SessionID: sesC, MachineID: "other-machine"}, earlier); err != nil {
			t.Fatalf("store %s's row as an earlier build stored it: %v", sesC, err)
		}
		recordKnown(t, rig.known, session.KnownSession{SessionID: sesC, Title: "an earlier build's session", Topics: earlier})
		testwait.Until(t, fmt.Sprintf("the caches to hold %s's earlier row and record with its left-out topics", sesC), func() (string, bool) {
			row, cached := registry.CachedInterest(sesC)
			record, known := rig.known.Get(sesC)
			ready := cached && known && slices.Contains(row.Topics, outside) && slices.Contains(record.Topics, outside) &&
				slices.Contains(row.Topics, pairFoo) && slices.Contains(row.Topics, pairBar)
			return fmt.Sprintf("row %v (%t), record %v (%t)", row.Topics, cached, record.Topics, known), ready
		})
		if got := recipients(t, keptC); got != 1 {
			t.Errorf("a publish on %s, which %s alone follows, counts %d recipients, want 1, so the count does not see the session", keptC, sesC, got)
		}
		if got := recipients(t, matched[pairFoo]); got != 0 {
			t.Errorf("a publish on %s counts %d recipients, want none: only %s's %s and %s match it", matched[pairFoo], got, sesC, pairFoo, pairBar)
		}
		assertCounts(t, rig.publish(t, matched[outside], "left-out-count"), 1, 1)
	})
}

//nolint:paralleltest // it swaps the clock and memory of registrationLeftOutLogs, the one left-out limiter every registration handler in the process shares (leftOutLogLimiter.isolate), and asserts on the WARN lines that limiter gates.
func TestAFifthKindPairANewerBuildsSubjectsCaptureIsLeftOutOfTheRegistration(t *testing.T) {
	const (
		newer    = "notifications.envoy.exceptions.*.*"
		pairFoo  = "notifications.envoy.exceptions.foo.*"
		pairBar  = "notifications.envoy.exceptions.*.bar"
		merged   = "notifications.envoy.exceptions.>"
		subject  = "notifications.envoy.exceptions.foo.bar"
		kept     = "notifications.team.deploy-newer"
		leftLine = "listener left a topic out of the session's consumer filter"
		sesNewer = "ses_left_out_newer"
	)
	pair := []string{pairFoo, pairBar}
	for _, topic := range append([]string{subject}, pair...) {
		if bus.StreamCaptures(topic) {
			t.Fatalf("this build captures %s itself, so no newer build's subject is what keeps it", topic)
		}
	}
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url, newer)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	readDeployedCaptureAfterReconnect(t, client, true, append([]string{subject}, pair...)...)
	for _, topic := range append([]string{subject}, pair...) {
		if client.ReachesNoSession(topic) {
			t.Fatalf("the listener's client reads %s as reaching no session, so the registration would split it off as uncaptured", topic)
		}
	}
	t.Cleanup(registrationLeftOutLogs.isolate(nil))
	rig := &recipientRig{knownSessionRig: newKnownSessionRigOn(t, client, url)}

	before := rig.harness.logs.Len()
	var answer interestSubscribeAnswer
	if err := json.Unmarshal([]byte(rig.post(t, "/v1/interests/subscribe", consumerRegistration(sesNewer, "e", pairFoo, pairBar, kept))), &answer); err != nil {
		t.Fatalf("decode the registration's answer: %v", err)
	}
	logs := rig.harness.logs.String()[before:]
	for _, topic := range pair {
		var found []string
		for _, warning := range answer.Warnings {
			if strings.HasPrefix(warning, topic+" was not registered: ") {
				found = append(found, warning)
			}
		}
		if len(found) != 1 || !strings.Contains(found[0], merged) || found[0] == listenerwire.UncapturedTopicWarning(topic, sesNewer) {
			t.Errorf("warnings %q name %s %d times, want once, with the merge into %s", answer.Warnings, topic, len(found), merged)
		}
		lines := linesIn(logs, leftLine, map[string]any{"session_id": sesNewer, "topic": topic, "from": "registration"})
		if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["kind"] != "merges_into_private" || lines[0]["merged"] != merged {
			t.Errorf("the log holds %v for %s, want one WARN line %q of kind merges_into_private, merged %s:\n%s", lines, topic, leftLine, merged, logs)
		}
	}
	row, _, err := rig.harness.registry.RefreshAt(context.Background(), sesNewer)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", sesNewer, err)
	}
	for _, topic := range pair {
		if slices.Contains(row.Topics, topic) {
			t.Errorf("the interest row of %s holds %v, %s among them", sesNewer, row.Topics, topic)
		}
	}
	if !slices.Contains(row.Topics, kept) {
		t.Errorf("the interest row of %s holds %v, without %s", sesNewer, row.Topics, kept)
	}
	assertCounts(t, rig.publish(t, kept, "newer-kept"), 1, 1)
	total, connected := recipientCounts(t.Context(), rig.deps, subject, recipientSender, true)
	if total == nil || connected == nil {
		t.Fatalf("a message on %s carries no counts, so they cannot be read", subject)
	}
	if *total != 0 || *connected != 0 {
		t.Errorf("a message on %s counts %d recipients, %d of them connected, want none: only the left-out %v match it", subject, *total, *connected, pair)
	}
}

func TestOlderClientShortTopicIsRefusedRatherThanSilentlyRegistered(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_legacy_short_topic"
	const short = "github.acme.widgets.pr.7.>"
	const canonical = "notifications.github.acme.widgets.pr.7.>"
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", short))
	var interest interestSubscribeAnswer
	if err := json.Unmarshal([]byte(answer.raw), &interest); err != nil {
		t.Fatalf("decode answer %s: %v", answer.raw, err)
	}
	for _, topic := range []string{short, canonical} {
		if slices.Contains(interest.Topics, topic) {
			t.Errorf("answered topics %v include %s, which an older client cannot safely follow", interest.Topics, topic)
		}
	}
	if !slices.ContainsFunc(answer.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, short+" was not registered:")
	}) {
		t.Fatalf("warnings %v, want refusal naming %s", answer.Warnings, short)
	}
	row, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read registered interest: %v", err)
	}
	if slices.Contains(row.Topics, short) || slices.Contains(row.Topics, canonical) {
		t.Fatalf("stored topics %v contain the unprefixed or rewritten topic", row.Topics)
	}
}

func TestOlderClientEdgeRefusalNamesItsShortTopic(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_legacy_short_edge"
	token := rig.personToken(sessionID, "PRIV")
	const short = "github.acme.priv.>"
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, short), "topic_not_in_project", short)
}

func TestNoSessionFollowsAPrivateProjectsWake(t *testing.T) {
	t.Parallel()
	const wake = "private.PRIV.notifications.legion.wake"
	wildcards := []string{"private.*.notifications.legion.wake", "private.>"}
	requireLeftOut := func(t *testing.T, rig *sessionConsumerRig, sessionID, answered string, topics ...string) {
		t.Helper()
		var answer interestSubscribeAnswer
		if err := json.Unmarshal([]byte(answered), &answer); err != nil {
			t.Fatalf("decode answer %s: %v", answered, err)
		}
		row, err := rig.harness.registry.Get(t.Context(), sessionID)
		if err != nil {
			t.Fatalf("read registered interest: %v", err)
		}
		for _, topic := range topics {
			if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, topic+" was not registered:") }) {
				t.Errorf("warnings %q, want one that %s was not registered", answer.Warnings, topic)
			}
			if slices.Contains(row.Topics, topic) {
				t.Errorf("stored topics %q hold %s", row.Topics, topic)
			}
		}
		for _, filter := range rig.filters(t, sessionID) {
			if bus.SubjectsOverlap(filter, bus.PrivateLegionWakeSubjects()) {
				t.Errorf("the consumer of %s filters %s, which takes a private project's wake", sessionID, filter)
			}
		}
	}
	t.Run("a shared listener", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		const sessionID = "ses_follows_private_wakes"
		topics := append([]string{wake}, wildcards...)
		requireLeftOut(t, rig, sessionID, rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...)).raw, topics...)
	})
	t.Run("an edge listener that serves the project", func(t *testing.T) {
		t.Parallel()
		rig := newEdgeRig(t)
		const sessionID = "ses_edge_private_wakes"
		token := rig.personToken(sessionID, "PRIV")
		requireTopicRefusal(t, rig.subscribe(t, token, sessionID, wildcards...), "topic_not_in_project", wildcards...)
		answer := rig.subscribe(t, token, sessionID, wake)
		requireStatus(t, answer, http.StatusOK, "a registration for the wake of the session's own project")
		requireLeftOut(t, rig.sessionConsumerRig, sessionID, answer.Body.String(), wake)
	})
}

func TestUnsubscribeRemovesTheExactShortTopicInAnEarlierInterestRow(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_older_interest_remove"
	const short = "github.acme.widgets.pr.7.>"
	const full = "notifications.github.acme.widgets.pr.7.>"
	const keep = "notifications.team.deploys"
	direct := contracts.LegacyAgentSubject(sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", keep))
	kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	older, err := json.Marshal(store.Interest{
		SessionID: sessionID,
		MachineID: "test-machine",
		UpdatedAt: contracts.NowMillis(),
		Topics:    []string{direct, keep, short, full},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(sessionID, older); err != nil {
		t.Fatal(err)
	}
	checkRow := func(want []string) {
		t.Helper()
		row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(row.Topics, want) {
			t.Fatalf("stored topics = %q, want %q", row.Topics, want)
		}
	}
	checkRow([]string{direct, keep, short, full})
	rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+full+`"]}`)
	checkRow([]string{direct, keep, short})
	rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+full+`","`+short+`"]}`)
	checkRow([]string{direct, keep})
}
