package githubbody

import "encoding/json"

// PushEvent is a push delivery's body as its readers take it: the ref, the heads it moved between,
// whether it was forced, its pusher and sender, its head commit's message, its commits whole (each
// with the paths it added, removed and modified), and the repository with its default branch and
// GitHub's time of the push. PushedAt is as GitHub sent it: a number of seconds for a push, a string
// in other bodies.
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

// PushOf is b's push body decoded. It answers ErrOmitted for a marker, and an error for a body of
// another event or one that does not decode.
func PushOf(b Body) (PushEvent, error) {
	var event PushEvent
	return event, decodeKind(b, "push", &event)
}
