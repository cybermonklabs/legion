//go:build natslive

package catchup_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
