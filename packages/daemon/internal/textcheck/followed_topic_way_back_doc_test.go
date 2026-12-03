package textcheck

// internal/store's followed_topic_way_back_test.go runs the committed copy beside it and reads no
// text outside its package; these lines hold the copy to the guide, in the text-check job.

import "testing"

func TestTheFollowedTopicWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/followed_topic_way_back_extract.txt",
		"Rolling back the release that wakes a role on a followed topic",
		`update outbox set payload = jsonb_set(payload, '{wakeKind}', '"agent_message"')`)
}
