package record

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func repoOrIssues(repo, issueRepo string) string {
	if repo == "" {
		return issueRepo
	}
	return repo
}

type MergeQueueRead struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func (MergeQueueRead) OutboxKind() OutboxKind { return OutboxKindMergeQueueRead }

func (p MergeQueueRead) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

type MergeQueueRemoval struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Unread bool   `json:"unread,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

func (p MergeQueueRemoval) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

func (p MergeQueueRemoval) Message(issue, repo string) string {
	unread := ""
	if p.Unread {
		unread = " The daemon could not read the pull request from GitHub. So it does not know if GitHub merged it."
	}
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s.%s"+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub."+
		" Then act on what you read.",
		issue, repo, p.Number, p.Head, unread)
}

type ConflictConfirm struct {
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	FirstReadAt time.Time `json:"firstReadAt"`
}

func (ConflictConfirm) OutboxKind() OutboxKind { return OutboxKindConflictConfirm }

func (p ConflictConfirm) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

func ConflictNotice(pr *PullRequest) string {
	return fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with %s. The merger handles the conflict during merging.",
		pr.Repo, pr.Number, pr.HeadSHA, pr.Base)
}

type PullRequestLinkRead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Cleared bool   `json:"cleared,omitempty"`
}

func (PullRequestLinkRead) OutboxKind() OutboxKind { return OutboxKindPullRequestLinkRead }

type PullRequestBranchRead struct {
	Generation uint64                  `json:"generation"`
	Repo       string                  `json:"repo"`
	Number     int                     `json:"number"`
	Branches   []string                `json:"branches"`
	Retained   *RetainedReviewPullRead `json:"retained,omitempty"`
}

func (PullRequestBranchRead) OutboxKind() OutboxKind { return OutboxKindPullRequestBranchRead }

type RetainedReviewPullRead struct {
	Task    string                `json:"task"`
	Claim   claim.Token           `json:"claim"`
	Entry   int64                 `json:"entry"`
	Receipt RetainedReviewReceipt `json:"receipt"`
}
