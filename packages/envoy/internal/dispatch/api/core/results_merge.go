package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

type MergeTimeFills struct {
	Refreshed  map[MergeRow]RefreshedMerge  `json:"-" dispatch:"private"`
	ReadOnly   bool                         `json:"-" dispatch:"private"`
	Answers    *delivery.HeadAnswers        `json:"-" dispatch:"private"`
	Messages   *delivery.CommitMessageReads `json:"-" dispatch:"private"`
	Generation uint64                       `json:"-" dispatch:"private"`
}

type MergeRow struct {
	Repo   string `json:"-" dispatch:"private"`
	Number int    `json:"-" dispatch:"private"`
}

type RefreshedMerge struct {
	Pull  delivery.MergedPullRequest `json:"-" dispatch:"private"`
	Found bool                       `json:"-" dispatch:"private"`
}

type HoldRead struct {
	Answer   delivery.HoldAnswer `json:"-" dispatch:"private"`
	NoReader bool                `json:"-" dispatch:"private"`
}
