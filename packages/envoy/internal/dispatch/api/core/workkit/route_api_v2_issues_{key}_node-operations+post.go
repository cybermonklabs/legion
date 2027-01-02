package workkit

type NodeChangedBody struct {
	Code            string `json:"code"`
	Error           string `json:"error"`
	Node            string `json:"node"`
	CurrentRevision string `json:"current_revision"`
}

type RequirementHasChecksBody struct {
	Code   string   `json:"code"`
	Error  string   `json:"error"`
	Checks []string `json:"checks" nullable:"false"`
}
