package issues

// ParentStatusConflictIssue is an issue whose status a change would put out of line with that of its
// parent or its children. Relation says what it is to the issue that the change is about.
type ParentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status" closedset:"issue_status"`
	Relation string `json:"relation"`
	Of       string `json:"-" dispatch:"private"`
	Reason   string `json:"-" dispatch:"private"`
	Project  string `json:"-" dispatch:"private"`
	Private  bool   `json:"-" dispatch:"private"`
}

// ParentStatusConflictBody refuses such a change.
type ParentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []ParentStatusConflictIssue `json:"issues"`
}
