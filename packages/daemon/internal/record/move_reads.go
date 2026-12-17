package record

// MoveRead is one move of a pull request's head, from Before to SHA, whose judgement something
// waits on: an approval that is yes or that a reset which changed no work set to no, a pass that the
// move would otherwise make stale, or a completion at the head a landed merge forward replaced. The
// judgement is owed while Forward is nil; the merge-state read walks the commits of the move
// (MoveJudgement) and the engine judges it by that answer (classify.ForwardMerge) once, as it is a
// fact of the commits. A move that is a forward merge of main resets no approval and keeps each
// pass (spec v129 R13).
type MoveRead struct {
	Before  string `json:"before"`
	SHA     string `json:"sha"`
	Forward *bool  `json:"forward,omitempty"`
}

// MaxMoveReads bounds the move reads a pull request keeps (PullRequest.MoveReads): past it the
// oldest goes, as the oldest move goes past the moves a pull request remembers.
const MaxMoveReads = 32

// MoveJudgement is the merge-state read's answer for one owed move read: whether the move's new
// head is itself a commit of main (HeadOnMain: main's head or an ancestor of it, which merges no
// main into a task's head, such as a linked pull request from main whose head moved when a feature
// merged into main), and the walk of the move from its head back toward the head before it, newest
// first (Steps). The walk goes on at each merge commit's parent that is not main's, and stops at
// the head before, at a commit that is no merge of main, or at a commit GitHub holds no record of,
// which is read with no parents. A read that could not read a commit or a compare for another
// reason answers nothing for the move, which stays owed.
type MoveJudgement struct {
	Before     string      `json:"before"`
	SHA        string      `json:"sha"`
	HeadOnMain bool        `json:"headOnMain,omitempty"`
	Steps      []MergeStep `json:"steps"`
}

// MergeStep is one commit of a move's walk: its parents, and Main, the one of them that is a commit
// of main, the repository's default branch (its head or an ancestor of it), and brings in a commit
// the other parent does not hold. Main is "" where no parent is such a commit, or where both are.
type MergeStep struct {
	SHA     string   `json:"sha"`
	Parents []string `json:"parents"`
	Main    string   `json:"main,omitempty"`
}
