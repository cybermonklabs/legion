package textcheck

// internal/store's followed_topic_way_back_test.go runs the committed copy beside it and reads no
// text outside its package; this file holds the copy to the guide. textcheck_test's data holds the
// copy, through //packages/daemon:tree, and the guide and the rollback files
// (//:docs/kubernetes.md and //:reads_daemon_textcheck), all in BUILD.bazel, so a change to one of
// them reaches this test.

import "testing"

func TestTheFollowedTopicWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/followed_topic_way_back_extract.txt",
		"Rolling back the release that wakes a role on a followed topic",
		`update outbox set payload = jsonb_set(payload, '{wakeKind}', '"agent_message"')`)
}
