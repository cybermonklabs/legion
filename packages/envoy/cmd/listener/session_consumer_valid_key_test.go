package main

import (
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const validKeyIssues = 1600

func validKey(issue int) (project, key string) {
	project = "AA"
	if issue > validKeyIssues/2 {
		project = "INFRA"
	}
	return project, fmt.Sprintf("%s-%d", project, issue)
}

func validKeyTopics() []string {
	topics := make([]string, 0, validKeyIssues)
	for issue := 1; issue <= validKeyIssues; issue++ {
		_, key := validKey(issue)
		topics = append(topics, "notifications.dispatch.issue."+key+".>")
	}
	return topics
}

// validKeyFilters spells each form as a literal, since a list built from contracts.TopicForms would
// repeat a fault of the expansion it is compared with.
func validKeyFilters(sessionID string) []string {
	filters := []string{
		"notifications.agent." + sessionID,
		"notifications.agent.*." + sessionID,
		"notifications.dispatch.agent.*." + sessionID,
		"notifications.envoy.brokerwake." + sessionID,
		"notifications.envoy.notice.*." + sessionID,
		"notifications.github._._.merge_state." + sessionID + ".>",
	}
	for issue := 1; issue <= validKeyIssues; issue++ {
		project, key := validKey(issue)
		filters = append(filters,
			"notifications.dispatch.issue."+key+".>",
			"notifications.dispatch.issue."+project+"."+key+".>",
			"private."+project+".notifications.dispatch.issue."+project+"."+key+".>",
		)
	}
	slices.Sort(filters)
	return filters
}

//nolint:paralleltest // it requires the server to answer one consumer create within 4 s.
func TestTheServerCreatesAConsumerOfTheLargestValidKeyFilterListInTime(t *testing.T) {
	const sessionID = "ses_valid_keys"
	setupPublishTestClient(t)
	consumers := setupSessionConsumers(t, nil).consumers
	ctx := testwait.Context(t)
	want := validKeyFilters(sessionID)
	if len(want) != 4806 {
		t.Fatalf("the case built %d filters, want 4806", len(want))
	}

	started := time.Now()
	_, create, err := consumers.Prepare(ctx, sessionID, want, 0, 0, false)
	prepared := time.Since(started)
	if err != nil {
		t.Fatalf("prepare the consumer: %v", err)
	}
	if create == nil {
		t.Fatal("Prepare planned no create, though the session has no consumer")
	}

	started = time.Now()
	_, err = create.Send(ctx)
	answered := time.Since(started)
	t.Logf("%d filters: the server answered the create in %s; preparing it, one reduction included, took %s", len(want), answered, prepared)
	if err != nil {
		t.Fatalf("create a consumer with %d filters: %v", len(want), err)
	}
	if bound := sessionConsumerCallTimeout - consumerCreateInfoShare; answered > bound {
		t.Errorf("the server answered the create of a consumer with %d filters in %s, want at most the %s a registration's create has", len(want), answered, bound)
	}

	info, err := consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer back: %v", err)
	}
	stored := slices.Sorted(slices.Values(info.Config.FilterSubjects))
	if !slices.Equal(stored, want) {
		missing := slices.DeleteFunc(slices.Clone(want), func(filter string) bool { return slices.Contains(stored, filter) })
		t.Fatalf("the server holds %d filters, want the %d sent; %d of them are missing, the first %q", len(stored), len(want), len(missing), missing[:min(len(missing), 4)])
	}
}

//nolint:paralleltest // the server compares every two of the 4806 filters at each write, which takes seconds of one processor, and this test makes three writes.
func TestARelayRestartOverTheLargestValidKeyFilterListBringsTheUnconfirmedMessageAgain(t *testing.T) {
	const sessionID = "ses_valid_keys_restarted"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", validKeyTopics()...))
	if got, want := rig.filters(t, sessionID), validKeyFilters(sessionID); !slices.Equal(got, want) {
		t.Fatalf("the registration left the consumer %d filters, want the %d of the largest valid list", len(got), len(want))
	}
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	ctx := testwait.Context(t)
	var made time.Time
	testwait.Until(t, "the message to await its ack with no pull request waiting", func() (string, bool) {
		info, err := rig.consumers.Info(ctx, sessionID)
		if err != nil {
			t.Fatalf("read the consumer: %v", err)
		}
		made = info.Created
		return fmt.Sprintf("NumAckPending %d, NumWaiting %d", info.NumAckPending, info.NumWaiting), info.NumAckPending == 1 && info.NumWaiting == 0
	})

	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAcked(t, rig.consumers, sessionID, heldSeq)
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer after the restart: %v", err)
	}
	if !info.Created.Equal(made) || info.Config.AckWait != bus.SessionConsumerAckWait {
		t.Fatalf("after the restart the consumer is the one made at %s with an ack wait of %s, want the one made at %s with %s", info.Created, info.Config.AckWait, made, bus.SessionConsumerAckWait)
	}
}

//nolint:paralleltest // it counts the allocations of the whole process while the listener handles one registration.
func TestARegistrationThatChangesTheLargestValidKeyFilterListSplitsNoFilterForEachPair(t *testing.T) {
	const sessionID = "ses_valid_keys_changed"
	rig := newSessionConsumerRig(t)
	topics := validKeyTopics()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics[1:]...))
	want := validKeyFilters(sessionID)
	if got := rig.filters(t, sessionID); len(got) != len(want)-3 {
		t.Fatalf("the first registration left the consumer %d filters, want the largest valid list less the three of one follow, %d", len(got), len(want)-3)
	}

	var asked, compared runtime.MemStats
	updates := 0
	rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
		runtime.ReadMemStats(&compared)
		updates++
		return nil
	})
	body := consumerRegistration(sessionID, "epoch-1", topics...)
	runtime.ReadMemStats(&asked)
	answer := rig.subscribe(t, body)
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration that adds a follow answered %s, want consumer delivery", answer.raw)
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("the registration that adds a follow left the consumer %d filters, want the %d of the largest valid list", len(got), len(want))
	}
	if updates != 1 {
		t.Fatalf("the registration that adds a follow updated the consumer %d times, want once", updates)
	}
	allocations, pairs := compared.Mallocs-asked.Mallocs, uint64(len(want)*len(want)/2)
	t.Logf("%d allocations before the update of %d filters, which make %d pairs", allocations, len(want), pairs)
	if allocations > pairs/2 {
		t.Fatalf("the registration made %d allocations before it sent the update of %d filters, want at most half of their %d pairs: it splits filters again for each pair it compares", allocations, len(want), pairs)
	}
}
