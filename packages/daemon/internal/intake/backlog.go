package intake

// BacklogSaved is the save a move to backlog owes, made: every working copy of Issue at
// Generation holds nothing origin does not hold. Heads are the working-copy commits the save
// pushed, which a launch of the issue at that generation restores; none where it pushed nothing.
type BacklogSaved struct {
	Issue      string
	Generation uint64
	Heads      []string
}

func (f BacklogSaved) namedIssue() (string, bool) { return f.Issue, true }

// BacklogSaveFailed is a save a move to backlog owes that failed, and why.
type BacklogSaveFailed struct {
	Issue      string
	Generation uint64
	Failure    string
}

func (f BacklogSaveFailed) namedIssue() (string, bool) { return f.Issue, true }
