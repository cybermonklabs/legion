package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
	for issue := 1; issue <= 800; issue++ {
		project := "AA"
		if issue > 400 {
			project = "INFRA"
		}
		key := fmt.Sprintf("%s-%d", project, issue)
		for _, tail := range []string{"", ".>"} {
			filters = append(filters,
				"notifications.dispatch.issue."+key+tail,
				"notifications.dispatch.issue."+project+"."+key+tail,
				"private.*.notifications.dispatch.issue."+key+tail,
				"private."+project+".notifications.dispatch.issue."+project+"."+key+tail,
			)
		}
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
	if len(want) != 6406 {
		t.Fatalf("the case built %d filters, want 6406", len(want))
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
