package githubbody

import "encoding/json"

type PushEvent struct {
	Ref, Before, After, Compare string
	Forced, Created, Deleted    bool
	Pusher                      struct{ Name string }
	Sender                      struct{ Login string }
	HeadCommit                  *struct{ Message string } `json:"head_commit"`
	Commits                     []json.RawMessage
	Repository                  struct {
		FullName      string          `json:"full_name"`
		DefaultBranch string          `json:"default_branch"`
		PushedAt      json.RawMessage `json:"pushed_at"`
	}
}

func PushOf(b Body) (PushEvent, error) {
	var event PushEvent
	return event, decodeKind(b, "push", &event)
}
