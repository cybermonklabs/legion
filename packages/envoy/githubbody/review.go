package githubbody

import "time"

type ReviewEvent struct {
	Action string
	Review struct {
		ID          int64
		Body, State string
		CommitID    string     `json:"commit_id"`
		HTMLURL     string     `json:"html_url"`
		SubmittedAt *time.Time `json:"submitted_at"`
		User        struct{ Login string }
	}
	PullRequest struct {
		Number int64
		Title  string
		Head   struct{ SHA string }
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	}
}

func ReviewOf(b Body) (ReviewEvent, error) {
	var event ReviewEvent
	return event, decodeKind(b, "pull_request_review", &event)
}
