package issues

// MilestoneWaitsInput replaces the milestone and visible issue waits, and visible ask waits when supplied.
type MilestoneWaitsInput struct {
	Milestones []string `json:"milestones" required:"true" nullable:"false"`
	Issues     []string `json:"issues" required:"true" nullable:"false"`
	Asks       []string `json:"asks,omitzero" nullable:"false"`
}

// MilestoneChange is the change of one milestone that dispatch milestone sends in the member
// milestones of PATCH /api/v2/issues/{key}: the fields that set changes, done for close and reopen,
// and the due date of update. ExpectedAt and DueDate send JSON null to clear the value.
type MilestoneChange struct {
	Name       *string              `json:"name,omitempty"`
	Order      *int                 `json:"order,omitempty"`
	Tasks      *[]string            `json:"tasks,omitempty"`
	Issues     *[]string            `json:"issues,omitempty"`
	WaitsFor   *MilestoneWaitsInput `json:"waits_for,omitempty"`
	ExpectedAt Clearable[string]    `json:"expected_at,omitzero"`
	Done       *bool                `json:"done,omitempty"`
	DueDate    Clearable[string]    `json:"due_date,omitzero"`
}

// MilestonesInput is the body of PATCH /api/v2/issues/{key} that writes milestones: the writer,
// and the change of each milestone by its id, nil to remove the milestone.
type MilestonesInput struct {
	Actor      *Actor                      `json:"actor,omitempty"`
	Milestones map[string]*MilestoneChange `json:"milestones"`
}

// MilestoneRead is one milestone of an issue as Dispatch answers it, in the members that dispatch
// milestone prints. Times stay the text the server sent.
type MilestoneRead struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	Order           int                 `json:"order"`
	Tasks           []string            `json:"tasks"`
	MissingTasks    []string            `json:"missing_tasks"`
	DoneAt          *string             `json:"done_at"`
	Issues          []string            `json:"issues"`
	OmittedIssues   int                 `json:"omitted_issues"`
	WaitsFor        *MilestoneWaitsRead `json:"waits_for"`
	ExpectedAt      *string             `json:"expected_at"`
	ExpectedFirstAt *string             `json:"expected_first_at"`
	ExpectedSetAt   *string             `json:"expected_set_at"`
	ExpectedSetBy   *Actor              `json:"expected_set_by"`
	DueDate         *string             `json:"due_date"`
	DueDateBy       *Actor              `json:"due_date_by"`
	DueDateSetAt    *string             `json:"due_date_set_at"`
}

// MilestoneWaitsRead names the visible waits of a milestone and counts the issues and asks left out.
type MilestoneWaitsRead struct {
	Milestones    []string `json:"milestones"`
	Issues        []string `json:"issues"`
	Asks          []string `json:"asks"`
	OmittedIssues int      `json:"omitted_issues"`
	OmittedAsks   int      `json:"omitted_asks"`
}

// MilestoneWritten is one milestone as a write left it: whether the write created it, and the
// tasks and visible member issues that it dropped.
type MilestoneWritten struct {
	MilestoneRead
	Created       *bool    `json:"created,omitempty"`
	DroppedTasks  []string `json:"dropped_tasks,omitempty"`
	DroppedIssues []string `json:"dropped_issues,omitempty"`
}

// MilestoneList is the member milestones of GET /api/v2/issues/{key}?include=milestones.
type MilestoneList struct {
	Milestones []MilestoneRead `json:"milestones"`
}

// MilestonesWritten is the answer of a PATCH /api/v2/issues/{key} that writes milestones, in the
// members that dispatch milestone reads: the milestones after the write, and the change of each id
// sent. A server with no milestones answers the issue alone, with no milestones_change.
type MilestonesWritten struct {
	MilestoneList
	MilestonesChange map[string]MilestoneWritten `json:"milestones_change"`
}
