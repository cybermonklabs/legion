package main

import "time"

// shadowRecordGroup is one group of the session's record: every staging of one of the bot's
// groups (its first run, its second runs and its split halves), each member it tested with the
// train's merge of that head and main's runs at the merge and its parent, and whether it counts.
type shadowRecordGroup struct {
	closedObject
	Stagings []shadowRecordStaging `json:"stagings"`
	Members  []shadowRecordMember  `json:"members"`
	Counted  bool                  `json:"counted"`
	// Reason is the code of why a group does not count; a counted group gives none.
	Reason string `json:"reason,omitempty"`
}

// shadowRecordStaging is a staging of a record group as the record gives it: its commit, its
// outcome and, for a failed staging, the cause the record judges.
type shadowRecordStaging struct {
	closedObject
	ID           string `json:"id"`
	Commit       string `json:"commit"`
	Result       string `json:"result,omitempty"`
	Cause        string `json:"cause,omitempty"`
	CauseMembers []int  `json:"cause_members,omitempty"`
}

// shadowRecordMember is a member at its tested head, whether the train merged that head, and,
// for a merge, its merge commit, that commit's first parent and main's runs at both.
type shadowRecordMember struct {
	closedObject
	Number      int            `json:"number"`
	Head        string         `json:"head"`
	Merged      bool           `json:"merged"`
	MergeCommit string         `json:"merge_commit,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	MergeRun    *shadowMainRun `json:"merge_run,omitempty"`
	ParentRun   *shadowMainRun `json:"parent_run,omitempty"`
}

// shadowMainRun is a full run of main at one commit. Failures nil means the run's failures were
// not read; an empty list means it has none.
type shadowMainRun struct {
	closedObject
	Run      string              `json:"run"`
	Commit   string              `json:"commit"`
	Failures *[]shadowRunFailure `json:"failures,omitempty"`
}

// shadowRunFailure is a failed target of a run, with the records of its failed-test file.
type shadowRunFailure struct {
	closedObject
	Label   string   `json:"label"`
	Status  string   `json:"status"`
	Records []string `json:"records,omitempty"`
}

// shadowPlanted names the group with the planted fault: one of its stagings, the member the
// fault is in, the cause the bot must give, and the Dispatch comment that gave both before the
// group started.
type shadowPlanted struct {
	closedObject
	Staging string `json:"staging"`
	Member  int    `json:"member"`
	Cause   string `json:"cause"`
	Comment string `json:"comment"`
}

// shadowPull is a pull request as GitHub gives it: whether and when it merged, its head and its
// merge commit.
type shadowPull struct {
	Number         int        `json:"number"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	Head           shadowSHA  `json:"head"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
}

type shadowSHA struct {
	SHA string `json:"sha"`
}

// shadowCommit is a git commit as GitHub gives it, with its parents in order.
type shadowCommit struct {
	SHA     string      `json:"sha"`
	Parents []shadowSHA `json:"parents"`
}

// shadowComment is a Dispatch comment: its issue, its times, its author and its body.
type shadowComment struct {
	ID        string       `json:"id"`
	IssueKey  *string      `json:"issue_key"`
	CreatedAt time.Time    `json:"created_at"`
	EditedAt  *time.Time   `json:"edited_at"`
	DeletedAt *time.Time   `json:"deleted_at"`
	Author    shadowAuthor `json:"author"`
	Body      string       `json:"body"`
}

// shadowAuthor is the actor that wrote a comment. Dispatch leaves proven out when it is false.
type shadowAuthor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Proven bool   `json:"proven" strict:"optional"`
}

// shadowRelease is a GitHub release: its tag, when it was published, and whether it is a draft.
type shadowRelease struct {
	Tag         string     `json:"tag_name"`
	PublishedAt *time.Time `json:"published_at"`
	Draft       bool       `json:"draft"`
}
