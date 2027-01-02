package mergebot

// BuildReportMember is the pull request head in the tested staging.
type BuildReportMember struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// BuildTestCase is a test case as identified in a Bazel target report.
type BuildTestCase struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// BuildTargetReport is the evidence of one planned test target.
type BuildTargetReport struct {
	Target        string              `json:"target"`
	Result        string              `json:"result"`
	Cached        bool                `json:"cached"`
	External      bool                `json:"external"`
	Cases         []BuildTestCase     `json:"cases" nullable:"false"`
	Failure       string              `json:"failure,omitempty"`
	MissingOutput bool                `json:"missing_output,omitempty"`
	Members       []BuildReportMember `json:"members" nullable:"false"`
}

// BuildTargetSelection records the selected tests of a full staging run.
type BuildTargetSelection struct {
	Commit      string              `json:"commit"`
	Base        string              `json:"base"`
	Reached     []string            `json:"reached" nullable:"false"`
	Universe    []string            `json:"universe" nullable:"false"`
	NotSelected []string            `json:"not_selected" nullable:"false"`
	Members     []BuildReportMember `json:"members" nullable:"false"`
}

// BuildTargetReportBatch is the target evidence of one staging push.
type BuildTargetReportBatch struct {
	Run       string                `json:"run"`
	Commit    string                `json:"commit"`
	Reports   []BuildTargetReport   `json:"reports" nullable:"false"`
	Selection *BuildTargetSelection `json:"selection"`
}
