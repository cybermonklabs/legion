package api

var (
	goingCommentWords = map[string]string{
		"body": "comment", "reply_to": "in reply to", "ask_id": "ask", "after": "after", "delivery": "delivery", "occurrence": "occurrence",
		"quote": "quote", "reply_to_block": "part replied to", "responds_to": "responds to", "turn": "turn", "under": "under",
	}
	goingAskWords = map[string]string{
		"after": "after", "asked_of": "people asked", "kind": "kind of ask", "multiple": "several answers allowed",
		"responds_to": "responds to", "under": "under", "delete_count": "count of deletes",
	}
	goingMessageWords = map[string]string{
		"body": "message", "connected_only": "only while connected", "delivery": "delivery", "in_reply_to": "in reply to",
		"in_reply_to_block": "part replied to", "occurrence": "occurrence", "quote": "quote", "target": "recipient",
	}
	goingUploadWords = map[string]string{"content": "content", "delete_count": "count of deletes", "primary": "primary"}
	goingResultWords = map[string]string{
		"check": "check", "commit": "commit", "excluded": "excluded", "failed": "failed", "negative_control": "negative control",
		"observed": "observed", "role": "role", "run": "run", "run_branch": "run branch", "skipped": "skipped", "surface": "surface",
	}
	goingReleaseWords = map[string]string{
		"task": "task", "attempt": "attempt", "release_id": "release", "team_run": "team run", "verified_team_stop": "verified team stop",
	}
	goingSourceWords = map[string]string{"owner": "repository owner", "repo": "repository"}
	goingFollowWords = map[string]string{"session_id": "agent session"}
	goingMarkWords   = map[string]string{
		"kind": "kind of item", "id": "item", "cleared_before": "cleared before", "dismissed": "dismissed", "last_read_seq": "last event read",
		"newest_reply": "newest reply", "pinned": "pinned", "read_through": "read through", "read_version": "version read", "seq": "event", "version": "version",
	}
	goingPersonWords = map[string]string{"email": "person"}
)
