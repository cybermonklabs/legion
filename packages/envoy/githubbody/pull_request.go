package githubbody

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrOmitted: the envelope carries the marker of a body too large for one message
// (github_body_omitted), which names the delivery's object and no fact of it. Its reader reads that
// object from GitHub once, and builds no fact from the marker.
var ErrOmitted = errors.New("the envelope carries the marker of an omitted body")

// PullRequestEvent is a pull_request delivery's body as its readers take it: the action, the heads
// a synchronize moved between (Before, After), a dequeue's reason, and the whole pull request.
type PullRequestEvent struct {
	Action, Before, After, Reason string
	Number                        int64
	Sender                        struct{ Login string }
	Repository                    struct {
		FullName string `json:"full_name"`
	}
	PullRequest PullRequest `json:"pull_request"`
}

// PullRequest is the pull request a pull_request body carries whole. GitHub sends the whole object
// with each delivery, so a field it answers null is null now. Additions, Deletions and ChangedFiles
// are GitHub's counts of the change against its merge base, nil where the body holds none, as a
// review's does. Stack is the GitHub stack the pull request is a layer of, nil for none.
type PullRequest struct {
	Number         int64
	Title, Body    string
	HTMLURL        string `json:"html_url"`
	State          string
	Draft, Merged  bool
	User           struct{ Login string }
	Labels         []struct{ Name string }
	CreatedAt      time.Time               `json:"created_at"`
	UpdatedAt      *time.Time              `json:"updated_at"`
	MergedAt       *time.Time              `json:"merged_at"`
	ClosedAt       *time.Time              `json:"closed_at"`
	MergeCommitSHA *string                 `json:"merge_commit_sha"`
	MergedBy       *struct{ Login string } `json:"merged_by"`
	Additions      *int
	Deletions      *int
	ChangedFiles   *int `json:"changed_files"`
	Head           struct {
		Ref, SHA string
		Repo     *struct {
			FullName string `json:"full_name"`
		}
	}
	Base struct {
		Ref, SHA string
		Repo     struct {
			FullName string `json:"full_name"`
		}
	}
	Stack *struct {
		Number int64
		Base   struct{ Ref string }
	}
}

// PullRequestOf is b's pull_request body decoded. It answers ErrOmitted for a marker, and an error
// for a body of another event or one that does not decode.
func PullRequestOf(b Body) (PullRequestEvent, error) {
	var event PullRequestEvent
	return event, decodeKind(b, "pull_request", &event)
}

// decodeKind decodes b's whole body into dest where b is a body of event: ErrOmitted for a marker,
// and an error for a body of another event or one that does not decode.
func decodeKind(b Body, event string, dest any) error {
	if b.Event != event {
		return fmt.Errorf("the body is of %q, not %q", b.Event, event)
	}
	if b.Omitted != nil {
		return ErrOmitted
	}
	if err := json.Unmarshal(b.Raw, dest); err != nil {
		return fmt.Errorf("decode the %s body: %w", event, err)
	}
	return nil
}
