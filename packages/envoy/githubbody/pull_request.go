package githubbody

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var ErrOmitted = errors.New("the envelope carries the marker of an omitted body")

type PullRequestEvent struct {
	Action, Before, After, Reason string
	Number                        int64
	Sender                        struct{ Login string }
	Repository                    struct {
		FullName string `json:"full_name"`
	}
	PullRequest PullRequest `json:"pull_request"`
}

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

func PullRequestOf(b Body) (PullRequestEvent, error) {
	var event PullRequestEvent
	return event, decodeKind(b, "pull_request", &event)
}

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
