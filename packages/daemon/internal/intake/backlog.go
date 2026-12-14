package intake

// BacklogSaved is the save a move to backlog owes, made: every working copy of Issue at
// Generation holds nothing origin does not hold. Pushed says the save pushed work, which a launch
// of the issue at that generation restores.
type BacklogSaved struct {
	Issue      string
	Generation uint64
	Pushed     bool
}

func (f BacklogSaved) namedIssue() (string, bool) { return f.Issue, true }

// BacklogSaveFailed is a save a move to backlog owes that failed, and why.
type BacklogSaveFailed struct {
	Issue      string
	Generation uint64
	Failure    string
}

func (f BacklogSaveFailed) namedIssue() (string, bool) { return f.Issue, true }
