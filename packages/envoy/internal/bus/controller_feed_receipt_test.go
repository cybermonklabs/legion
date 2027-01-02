package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAControllerFeedIsReadOnEitherFormOfItsOwnRoleTopicAlone(t *testing.T) {
	t.Parallel()
	role := contracts.ControllerRoleToken("tt")
	feed := contracts.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41", IssuedAt: 1767225600000, DedupeKey: "dispatch-41",
		Payload: `{"id":41,"type":"controller.feed","project":"TT","actor":{"kind":"system","id":"controller-feed"},"notify":true,"quiet":false,"payload":{"project":"TT","changes":[{"kind":"created"}],"text":"TT-1 was created"}}`,
	}
	want := ControllerFeedID{Role: role, Project: "TT", EventID: 41, IssuedAt: feed.IssuedAt, Digest: contracts.ControllerFeedPayloadDigest(feed.Payload)}
	for _, row := range []struct {
		topic string
		read  bool
	}{
		{contracts.RoleTopicPrefix + role, true},
		{contracts.RoleSubject("TT", role), true},
		{contracts.RoleTopicPrefix + "legion-tt-architect", false},
		{contracts.RoleSubject("TT", "legion-tt-architect"), false},
		{contracts.RoleTopicPrefix + contracts.ControllerRoleToken("other"), false},
		{contracts.RoleSubject("OTHER", role), false},
		{contracts.RoleSubject(contracts.NoProject, role), false},
		{contracts.DispatchProjectSubject("TT", "controller.feed"), false},
	} {
		item := feed
		item.Topic = row.topic
		id, read := ControllerFeedOf(item)
		if read != row.read {
			t.Errorf("ControllerFeedOf read the feed on %s: %t, want %t", row.topic, read, row.read)
			continue
		}
		ids := ControllerFeedReceiptIDs(item)
		if !row.read {
			if len(ids) != 0 {
				t.Errorf("the feed on %s, which is read as no feed, has receipt keys %+v", row.topic, ids)
			}
			continue
		}
		if id != want {
			t.Errorf("the feed on %s is read as %+v, want %+v", row.topic, id, want)
		}
		if len(ids) != 2 || ids[0] != want {
			t.Errorf("the feed on %s has receipt keys %+v, want %+v and its manifest's", row.topic, ids, want)
		}
	}
}
