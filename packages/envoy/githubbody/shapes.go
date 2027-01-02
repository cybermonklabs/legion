package githubbody

import (
	"encoding/json"
	"time"
)

// The fields a pull request's, a review's and a push's own envelopes carry (ProjectSlim): the
// fields their remaining readers take, with the identity Of reads (action, and the repository's
// full_name, name and owner's login). Their readers are Dispatch's merge window, which decodes them
// with PullRequestOf, ReviewOf and PushOf (internal/dispatch/delivery/window_apply.go,
// windowPullRequestFields, windowReviewFields, windowPushFields and windowPushOwesCodeOwners),
// Dispatch's review intake, which decodes a review with ReviewOf for GitHub's ids of the review's
// pull request, repository and author, the author's type and the pull request's updated_at
// (internal/dispatch/delivery/review_notice.go, recordReviewNotice), and the deploy probe of the
// listener's bodies, which reads a pull request's action. The review intake takes the review's
// text from the envelope's capped payload, not from this cut, so a long review keeps its cut small.
// A reader of anything else of these reads the delivery's body copy (Project). They leave out the
// html_url of a pull request or a review and a push's compare, which ctx-memory reads as the mark
// of a whole body: it builds no record from an envelope whose body lacks them, and reads the
// delivery from its body copy. An issue, a comment and a sub-issue change carry their whole
// projection (Project) on their own envelopes, and have no copy.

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
			ID     int64
			Type   string
			Login  string
			NodeID string `json:"node_id"`
		}
	}
	PullRequest struct {
		ID        int64
		Number    int64
		UpdatedAt *time.Time `json:"updated_at"`
		Head      struct{ SHA string }
	} `json:"pull_request"`
	Repository struct {
		ID       int64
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
// over pull_as_issue and review_built (src/source/github/records.rs:61-121, 177-209, 485-511), and
// an edited pull request's changes in edits_text (src/source/github/bus/changes.rs:397-403).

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
	Changes      ctxChanges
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

// The fields every envelope of an issue, an issue comment, a review comment or a sub_issues delivery
// carries (Project), and no others: those ctx-memory v0.4.32-15 reads to build the delivery's
// record, so that it reads none of these objects from GitHub. ctx reads the action, and the
// repository's full_name and id and the installation's id, in Event::parse
// (src/source/github/bus.rs:556-634); the item's number, a comment's id, and of a sub_issues
// delivery the issue of the delivery's own repository, in Item::new
// (src/source/github/bus/changes.rs:254-306); the rest in issue_built, comment_built,
// review_comment_built and their helpers (src/source/github/records.rs:61-108, 140-175, 211-246,
// 446-456, 476-525); an issue's created_at in Omitted::partial (src/source/github/bus.rs:612-633)
// and an edited issue's changes in edits_text (src/source/github/bus/changes.rs:397-403). A field
// tagged githubbody:"required" is one without which ctx would build a wrong record or none from a
// body it takes for whole, so a body without it goes as the github_body_omitted marker
// (ErrIncomplete). The repository's full_name and id, the installation's id and an issue's
// created_at are not required: ctx falls back to the payload's, GitHub sends an installation only
// to an App, and ctx reads an issue whose body lacks its created_at from GitHub. An author or an
// issue's body that GitHub sends as null stays null.
//
// Of a sub_issues delivery only the issue of the delivery's repository: its parent where GitHub
// sends the delivery to the parent's repository (sub_issue_added, sub_issue_removed), its sub-issue
// where to the sub-issue's (parent_issue_added, parent_issue_removed). The other issue can be of
// another repository, which a reader of the delivery's repository may not see.

type issuesFields struct {
	Action       string   `githubbody:"required"`
	Issue        ctxIssue `githubbody:"required"`
	Changes      ctxChanges
	Repository   ctxRepository
	Installation struct{ ID int64 }
}

type issueCommentFields struct {
	Action string `githubbody:"required"`
	Issue  struct {
		Number int64 `githubbody:"required"`
	} `githubbody:"required"`
	Comment      ctxComment `githubbody:"required"`
	Repository   ctxRepository
	Installation struct{ ID int64 }
}

type reviewCommentFields struct {
	Action      string `githubbody:"required"`
	PullRequest struct {
		Number int64 `githubbody:"required"`
	} `json:"pull_request" githubbody:"required"`
	Comment      ctxComment `githubbody:"required"`
	Repository   ctxRepository
	Installation struct{ ID int64 }
}

// subIssueFields is a sub_issues delivery to the parent's repository.
type subIssueFields struct {
	Action       string   `githubbody:"required"`
	ParentIssue  ctxIssue `json:"parent_issue" githubbody:"required"`
	Repository   ctxRepository
	Installation struct{ ID int64 }
}

// parentIssueFields is a sub_issues delivery to the sub-issue's repository.
type parentIssueFields struct {
	Action       string   `githubbody:"required"`
	SubIssue     ctxIssue `json:"sub_issue" githubbody:"required"`
	Repository   ctxRepository
	Installation struct{ ID int64 }
}

// ctxRepository is the repository as Event::parse reads it. Its full_name is also all Of reads of
// a body that names one.
type ctxRepository struct {
	ID       int64
	FullName string `json:"full_name"`
}

// ctxIssue is an issue as issue_built reads it, its pull_request only for being there.
type ctxIssue struct {
	Number    int64   `githubbody:"required"`
	Title     string  `githubbody:"required"`
	Body      *string `githubbody:"required"`
	HTMLURL   string  `json:"html_url" githubbody:"required"`
	State     string  `githubbody:"required"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at" githubbody:"required"`
	User      *author `githubbody:"required"`
	Assignees []struct {
		Login string `githubbody:"required"`
	} `githubbody:"required"`
	PullRequest *struct{} `json:"pull_request"`
}

type ctxChanges struct {
	Title, Body *struct{}
}

// ctxComment is a comment as comment_built and review_comment_built read it.
type ctxComment struct {
	ID        int64   `githubbody:"required"`
	Body      string  `githubbody:"required"`
	HTMLURL   string  `json:"html_url" githubbody:"required"`
	CreatedAt string  `json:"created_at" githubbody:"required"`
	UpdatedAt string  `json:"updated_at" githubbody:"required"`
	User      *author `githubbody:"required"`
}

type author struct {
	Login string `githubbody:"required"`
	ID    int64  `githubbody:"required"`
	Type  string `githubbody:"required"`
}
