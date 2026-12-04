package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// StoredWait is what an issue's close waits for, as it is stored on the issue's row
// (issues.close_wait, Issue.CloseWait). Since when the issue waits is the row's own column
// (Issue.CloseWaitSince), so it is not kept here twice. Each item says since when it stands.
// Entered is the time of the issue's newest entry into verifying, after which alone a read of the
// checks counts. Ended is the change that ended last, said once in the version written when it
// ended. Withdrawn is each reported defect the owning architect withdrew, with the reason, that no
// version already stored has said: the withdrawals ClearWaitWithdrawals takes out once a version
// holding them has been stored. Closed is when the issue closed, set in the last version only.
type StoredWait struct {
	Entered      time.Time        `json:"entered"`
	Checks       []WaitCheck      `json:"checks,omitempty"`
	Production   *WaitProduction  `json:"production,omitempty"`
	Beneath      []WaitIssue      `json:"beneath,omitempty"`
	OpenChildren []WaitIssue      `json:"openChildren,omitempty"`
	Defects      []WaitReason     `json:"defects,omitempty"`
	NextChange   *WaitChange      `json:"nextChange,omitempty"`
	Unread       *WaitUnread      `json:"unread,omitempty"`
	Unapproved   *WaitUnapproved  `json:"unapproved,omitempty"`
	Ended        *WaitChangeEnd   `json:"ended,omitempty"`
	Withdrawn    []WaitWithdrawal `json:"withdrawn,omitempty"`
	Closed       *time.Time       `json:"closed,omitempty"`
}

// WaitCheck is one check of the issue's Verification document whose state is not a pass: its
// block id, its `when`, and Dispatch's answer and reason for it.
type WaitCheck struct {
	ID     string    `json:"id"`
	When   string    `json:"when"`
	Answer string    `json:"answer"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

// WaitProduction is the production check where it holds the close: its state (awaiting_change,
// opening, open, not_run, defect, earlier_merge), the generation and the merge commit it is of,
// and its outcome, or the time of its next look while it has none.
type WaitProduction struct {
	State      string       `json:"state"`
	Generation uint64       `json:"generation"`
	MergeSHA   string       `json:"merge,omitempty"`
	Outcome    CheckOutcome `json:"outcome,omitempty"`
	NextLookAt *time.Time   `json:"nextLookAt,omitempty"`
	Since      time.Time    `json:"since"`
}

// WaitIssue is an issue the close waits for: one beneath it in the workflow, or a child Dispatch
// holds open, with its status.
type WaitIssue struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

// WaitReason is one reason of a next change, or a reported defect that holds the close: its id,
// its kind, its text, the check it is about, where it names one, and, for a reported defect, the
// role that reported it and the head of the pull request it saw the defect at.
type WaitReason struct {
	ID    int64      `json:"id"`
	Kind  DefectKind `json:"kind"`
	Text  string     `json:"text"`
	Check string     `json:"check,omitempty"`
	Role  claim.Role `json:"role,omitempty"`
	Head  string     `json:"head,omitempty"`
	Since time.Time  `json:"since"`
}

// WaitWithdrawal is a reported defect the owning architect withdrew: its id, its text, the
// withdrawal's reason and when it was made.
type WaitWithdrawal struct {
	ID     int64     `json:"id"`
	Text   string    `json:"text"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// WaitChange is the next change of the issue that is open: its generation and each reason it
// carries.
type WaitChange struct {
	Generation uint64       `json:"generation"`
	Reasons    []WaitReason `json:"reasons"`
	Since      time.Time    `json:"since"`
}

// WaitUnread says the newest read of Dispatch's states does not count, and why: no read yet, a
// failed read, a read before the newest entry into verifying, or a read that names another merge.
type WaitUnread struct {
	Cause string    `json:"cause"`
	Since time.Time `json:"since"`
}

// WaitUnapproved names each check removed or reworded since the approved version of the
// Verification document, which a person must approve.
type WaitUnapproved struct {
	Checks []string  `json:"checks"`
	Since  time.Time `json:"since"`
}

// WaitChangeEnd is a next change that ended, and how: merged as its pull request (PullRequest is
// its number), or ended with no pull request (PullRequest is 0).
type WaitChangeEnd struct {
	Generation  uint64    `json:"generation"`
	PullRequest int       `json:"pullRequest,omitempty"`
	At          time.Time `json:"at"`
}
