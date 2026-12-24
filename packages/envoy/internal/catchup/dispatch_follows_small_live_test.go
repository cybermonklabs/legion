//go:build natslive

package catchup_test

import (
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A followers read whose second form is a form of another topic is refused bad_request before it
// is admitted: the replica lists nothing, takes no topic's slot and counts the request under no
// reason of envoy_catchup_follows_refusals_total, and a read of the first topic's forms, sent next,
// is answered.
func TestAFollowersReadOfTwoTopicsIsRefusedBeforeAnyRead(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	followsFixture(t, d.r, "ses_a", followsForms[0]+".>")
	followsFixture(t, d.r, "ses_b", "notifications.dispatch.issue.VLX.VLX-4423.>")
	listings := 0
	restore := catchup.AnswerFollowsListingForTest(d.a.service, func(_ context.Context, _ string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		listings++
		return list()
	})
	defer restore()
	before := metricText(d.a.service)
	answer := followers(t, d, followsRequest(followsForms[0], "notifications.dispatch.issue.VLX.VLX-4423"))
	if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Fatalf("a read of the forms of two topics answered %s, want bad_request", encoded(answer))
	}
	if listings != 0 {
		t.Errorf("a read of the forms of two topics made %d listings, want none", listings)
	}
	if got := catchup.FollowsInFlightForTest(d.a.service); got != 0 {
		t.Errorf("a read of the forms of two topics left %d topics in flight, want none", got)
	}
	if after := metricText(d.a.service); refusalsSeries(after) != refusalsSeries(before) {
		t.Errorf("a read of the forms of two topics moved %s from\n%s\nto\n%s", catchup.FollowsRefusalsSeries, refusalsSeries(before), refusalsSeries(after))
	}
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	if len(page.Followers) != 1 || page.Followers[0].SessionID != "ses_a" {
		t.Fatalf("the read of the first topic's forms answered %+v, want ses_a alone", page.Followers)
	}
}

// refusalsSeries is every line of envoy_catchup_follows_refusals_total in text, a replica's metrics.
func refusalsSeries(text string) string {
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, catchup.FollowsRefusalsSeries+"{") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// A followers read holds its topic's slot until its answer is published: while the test holds the
// first read's answer after it is built and before it is published, the topic stays in flight, a
// read of the topic's old form alone is refused unavailable and counted under in_flight; once the
// first answer is published, the slot is free and the next read of the topic is answered.
func TestAFollowersReadHoldsItsTopicUntilItsAnswerIsPublished(t *testing.T) {
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var holding atomic.Bool
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{
		FollowsPublishing: func(ctx context.Context) {
			if !holding.CompareAndSwap(false, true) {
				return
			}
			reached <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	}})
	followsFixture(t, d.r, "ses_a", followsForms[0]+".>")
	first := followsRequest(followsForms...)
	answer := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, first))
	testwait.Receive(t, "the first followers answer, built and not yet published", reached)
	if got := catchup.FollowsInFlightForTest(d.a.service); got != 1 {
		t.Fatalf("while the first answer waits to be published, %d topics are in flight, want 1", got)
	}
	followsUnavailable(t, followers(t, d, followsRequest(followsForms[1])))
	if !strings.Contains(metricText(d.a.service), catchup.FollowsRefusalsSeries+`{reason="in_flight"} 1`) {
		t.Fatalf("the read refused while the first answer waited to be published was not counted under in_flight:\n%s", refusalsSeries(metricText(d.a.service)))
	}
	close(release)
	got := testwait.Receive(t, "the first followers answer", answer)
	if got.err != nil || got.answer.RequestID != first.RequestID || got.answer.Result == nil {
		t.Fatalf("the first followers read answered %+v, want its page", got)
	}
	testwait.Until(t, "the first read to release its topic", func() (int, bool) {
		n := catchup.FollowsInFlightForTest(d.a.service)
		return n, n == 0
	})
	followsPage(t, followers(t, d, followsRequest(followsForms...)))
}

func TestAFollowersReadUsesEveryMatchingIndex(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	own, old := followsForms[0]+".>", followsForms[1]+".>"
	broad, pattern := "notifications.dispatch.>", "notifications.dispatch.issue.*.INFRA-12.>"
	followsFixture(t, d.r, "ses_a", own)
	followsFixture(t, d.r, "ses_a", old)
	followsFixture(t, d.r, "ses_b", broad)
	followsFixture(t, d.r, "ses_c", pattern)
	for _, topic := range []string{followsForms[0], "notifications.dispatch.issue.*.OTHER.>"} {
		followsFixture(t, d.r, "ses_no_match", topic)
	}
	for _, state := range []string{"unfollowed", "retired", "lost", "unknown"} {
		cid := followsFixture(t, d.r, "ses_"+state, own)
		h := d.r.writer.Head("ses_"+state, cid)
		value := *h.Value
		switch state {
		case "unfollowed":
			value.Follows = []string{}
		case "retired":
			value.Status = listenerwire.CatchupStatusRetired
			value.Change.Kind = listenerwire.CatchupChangeRetirement
			value.Change.Topics = []listenerwire.CatchupHeadTouch{}
		case "lost":
			value.Lost = listenerwire.CatchupLostKept
		case "unknown":
			value.Registration.Identity = listenerwire.CatchupHeadIdentity{Origin: "unrelated", Revision: new(uint64(1))}
			value.Registration.ContextRetirementPair.Stream = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: value.Registration.Identity, ContextRetirementPair: *value.Registration.ContextRetirementPair}
		}
		d.r.writer.Landed("ses_"+state, cid, d.r.writer.WriteHead("ses_"+state, cid, value, h.Revision))
	}
	cid := followsFixture(t, d.r, "ses_d", own)
	h := d.r.writer.Head("ses_d", cid)
	pauseHeadSource(t, d.r, 1)
	defer resumeHeadSource(t, d.r, 1)
	value := *h.Value
	value.Change.ID, value.Change.Kind = newChangeID(), listenerwire.CatchupChangeFollow
	d.r.writer.WriteHead("ses_d", cid, value, h.Revision)
	listings := map[string]int{}
	restore := catchup.AnswerFollowsListingForTest(d.a.service, func(_ context.Context, filter string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		listings[filter]++
		return list()
	})
	defer restore()
	before := d.bucketLast()
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	want := []listenerwire.CatchupDispatchFollower{{SessionID: "ses_a", Removable: true, Topics: []string{old, own}}, {SessionID: "ses_b", Topics: []string{broad}}, {SessionID: "ses_c", Topics: []string{pattern}}, {SessionID: "ses_d", Removable: true, Topics: []string{own}}}
	if !reflect.DeepEqual(page.Followers, want) {
		t.Fatalf("followers = %+v, want %+v", page.Followers, want)
	}
	if d.bucketLast() != before {
		t.Fatal("followers wrote the bucket")
	}
	expected := map[string]int{"$KV.envoy_context_records.w.>": 1}
	for _, topic := range []string{"notifications.>", "notifications.dispatch.>", "notifications.dispatch.issue.>", "notifications.dispatch.issue.INFRA.>", own, old} {
		digest, _ := native.TopicDigest(topic)
		expected["$KV.envoy_context_records.f."+digest+".*"] = 1
	}
	if !reflect.DeepEqual(listings, expected) {
		t.Fatalf("followers listings %v, want filtered indexes %v", listings, expected)
	}
}
