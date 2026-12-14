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

// BacklogReleased is the close of the pod of an issue a backlog paused at Generation, made once it
// found nothing unsaved: the pause's work is safe, so its slot comes back.
type BacklogReleased struct {
	Issue      string
	Generation uint64
}

func (f BacklogReleased) namedIssue() (string, bool) { return f.Issue, true }
