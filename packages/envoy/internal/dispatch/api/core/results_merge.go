package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type MergeTimeFills struct {
	Refreshed  map[MergeRow]bool                `json:"-" dispatch:"private"`
	Learned    map[RefreshedRead]RefreshedMerge `json:"-" dispatch:"private"`
	ReadOnly   bool                             `json:"-" dispatch:"private"`
	Answers    *delivery.HeadAnswers            `json:"-" dispatch:"private"`
	Messages   *delivery.CommitMessageReads     `json:"-" dispatch:"private"`
	Generation uint64                           `json:"-" dispatch:"private"`
}

type MergeRow struct {
	Repo   string `json:"-" dispatch:"private"`
	Number int    `json:"-" dispatch:"private"`
}

// RefreshedRead is a refreshed row as a read takes it from a walk (delivery.MergedPullRequestOf),
// with the walk's source without case.
type RefreshedRead struct {
	Row  MergeRow             `json:"-" dispatch:"private"`
	From store.RepositoryWalk `json:"-" dispatch:"private"`
}

type RefreshedMerge struct {
	Pull  delivery.MergedPullRequest `json:"-" dispatch:"private"`
	Found bool                       `json:"-" dispatch:"private"`
}

type HoldRead struct {
	Answer   delivery.HoldAnswer `json:"-" dispatch:"private"`
	NoReader bool                `json:"-" dispatch:"private"`
}
