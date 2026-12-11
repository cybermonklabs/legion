package textcheck

import "testing"

func TestTheFollowedTopicWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/followed_topic_way_back_extract.txt",
		"Rolling back the release that wakes a role on a followed topic",
		`update outbox set payload = jsonb_set(payload, '{wakeKind}', '"agent_message"')`)
}
