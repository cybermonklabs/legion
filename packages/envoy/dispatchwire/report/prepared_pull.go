package report

// PreparedPullCheckInput names the branch that a retained task holds and the inputs that it holds it
// for. A nil Number asks for the pull request of the branch, whichever it is.
type PreparedPullCheckInput struct {
	Repository string            `json:"repository" required:"true"`
	Branch     string            `json:"branch" required:"true"`
	Number     *int              `json:"number,omitempty" nullable:"false" min:"1"`
	Head       *string           `json:"head,omitempty" nullable:"false"`
	Task       string            `json:"task" required:"true"`
	Generation int64             `json:"generation" required:"true" min:"1"`
	Attempt    *int              `json:"attempt" required:"true" nullable:"false" min:"0"`
	Inputs     map[string]string `json:"inputs" required:"true" nullable:"false"`
}

// PreparedPullCheckResult holds the pull request, or the reason why the task may not use one.
type PreparedPullCheckResult struct {
	Reason                     string        `json:"reason"`
	Pull                       *PreparedPull `json:"pull,omitempty"`
	PreparedPlacementSupported bool          `json:"prepared_placement_supported,omitempty"`
}

// PreparedPull is an open pull request at one head.
type PreparedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	BaseRef    string `json:"base_ref"`
}
