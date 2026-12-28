package githubbody

import "time"

// ReviewEvent is a pull_request_review delivery's body as its readers take it: the review whole,
// its body included, and the pull request it names, with that pull request's head when GitHub sent
// the delivery, which need not be the commit the review was given on (CommitID).
type ReviewEvent struct {
	Action string
	Review struct {
		ID          int64
		NodeID      string `json:"node_id"`
		Body, State string
		CommitID    string     `json:"commit_id"`
		HTMLURL     string     `json:"html_url"`
		SubmittedAt *time.Time `json:"submitted_at"`
		User        struct {
			Login  string
			NodeID string `json:"node_id"`
		}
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

// ReviewOf is b's pull_request_review body decoded. It answers ErrOmitted for a marker, and an error
// for a body of another event or one that does not decode.
func ReviewOf(b Body) (ReviewEvent, error) {
	var event ReviewEvent
	return event, decodeKind(b, "pull_request_review", &event)
}
