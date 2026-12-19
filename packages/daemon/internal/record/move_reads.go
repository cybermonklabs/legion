package record

// MoveRead is one move of a pull request's head, from Before to SHA, whose judgement something
// waits on: an approval that is yes, a passed task's pass, or a completion at the head a landed merge
// forward replaced. The judgement is owed while Forward is nil; the merge-state read reads SHA's
// parents and compares each with the base, and the engine judges the move by that answer
// (classify.ForwardMerge) once, as it is a fact of the commits. A move that is a forward merge of the
// base resets no approval and keeps each pass (spec v117 R13).
type MoveRead struct {
	Before  string `json:"before"`
	SHA     string `json:"sha"`
	Forward *bool  `json:"forward,omitempty"`
}

// MaxMoveReads bounds the move reads a pull request keeps (PullRequest.MoveReads): past it the
// oldest goes, as the oldest move goes past the moves a pull request remembers.
const MaxMoveReads = 32

// MoveJudgement is the merge-state read's answer for one owed move read: the parents of its head
// commit, and those of them that are the base's head or an ancestor of it. A read that could not
// read the commit or a compare answers nothing for the move, which stays owed.
type MoveJudgement struct {
	Before      string   `json:"before"`
	SHA         string   `json:"sha"`
	Parents     []string `json:"parents"`
	BaseParents []string `json:"baseParents"`
}
