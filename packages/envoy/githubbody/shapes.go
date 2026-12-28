package githubbody

import (
	"encoding/json"
	"time"
)

// The fields a delivery's own envelopes carry (ProjectSlim): the fields their remaining readers
// take, with the identity Of reads (action, and the repository's full_name, name and owner's
// login). Their readers are Dispatch's merge window, which decodes them with PullRequestOf,
// ReviewOf and PushOf (internal/dispatch/delivery/window_apply.go, windowPullRequestFields,
// windowReviewFields, windowPushFields and windowPushOwesCodeOwners), and the deploy probe of the
// listener's bodies, which reads a pull request's action. A reader of anything else reads the
// delivery's body copy (Project). They leave out the html_url of a pull request or a review and a
// push's compare, which ctx-memory reads as the mark of a whole body: it builds no record from an
// envelope whose body lacks them, and reads the delivery from its body copy.

func init() { delete(slimProjections["pull_request"].fields, "action") }

type slimPullRequestEvent struct {
	Action, Before, Reason string
	Number                 int64
	Sender                 struct{ Login string }
	Repository             struct {
		FullName string `json:"full_name"`
	}
	PullRequest struct {
		Number        int64
		State         string
		Draft, Merged bool
		UpdatedAt     *time.Time `json:"updated_at"`
		Additions     *int
		Deletions     *int
		ChangedFiles  *int `json:"changed_files"`
		Head          struct {
			Ref, SHA string
			Repo     *struct {
				FullName string `json:"full_name"`
			}
		}
		Base struct {
			Ref  string
			Repo struct {
				FullName string `json:"full_name"`
			}
		}
		Stack *struct {
			Number int64
			Base   struct{ Ref string }
		}
	} `json:"pull_request"`
}

type slimReviewEvent struct {
	Action string
	Review struct {
		ID          int64
		NodeID      string `json:"node_id"`
		State       string
		CommitID    string     `json:"commit_id"`
		SubmittedAt *time.Time `json:"submitted_at"`
		User        struct {
			Login  string
			NodeID string `json:"node_id"`
		}
	}
	PullRequest struct {
		Number int64
		Head   struct{ SHA string }
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	}
}

type slimPushEvent struct {
	Ref, Before, After       string
	Forced, Created, Deleted bool
	Commits                  []struct{ Added, Removed, Modified []string }
	Repository               struct {
		FullName string          `json:"full_name"`
		PushedAt json.RawMessage `json:"pushed_at"`
	}
}

// The fields a delivery's body copy carries beside those its decoder reads (Project): those
// ctx-memory v0.4.32-3 reads to build the delivery's records that no decoder reads. ctx reads
// repository.id and installation.id in Event::parse (src/source/github/bus.rs:625-634), the id of
// a pull request in Item::new (src/source/github/bus/changes.rs:303), and a pull request's url,
// author's id and type and assignees' logins, and a review author's id and type, in issue_built
// over pull_as_issue and review_built (src/source/github/records.rs:61-121, 177-209, 485-511).

type pullRequestCopyFields struct {
	PullRequest struct {
		ID   int64
		URL  string
		User struct {
			ID   int64
			Type string
		}
		Assignees []struct{ Login string }
	} `json:"pull_request"`
	Repository   struct{ ID int64 }
	Installation struct{ ID int64 }
}

type reviewCopyFields struct {
	Review struct {
		User struct {
			ID   int64
			Type string
		}
	}
	Repository   struct{ ID int64 }
	Installation struct{ ID int64 }
}

type pushCopyFields struct {
	Repository   struct{ ID int64 }
	Installation struct{ ID int64 }
}
