package intake

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// WaitDeclared carries the run the authenticated phase worker was read working, or the issue of
// an authenticated architect declaring its own wait without a phase run.
type WaitDeclared struct {
	Run            record.StepRef
	ArchitectIssue string
	Claim          claim.Token
	Session        string
	ID             string
	WaitingOn      string
	WakeAt         time.Time
	At             time.Time
	TakenEntry     int64
	TakenDelivery  string
}

func (f WaitDeclared) namedIssue() (string, bool) {
	if f.ArchitectIssue != "" {
		return f.ArchitectIssue, true
	}
	return f.Run.Issue(), true
}

// WaitNews names the declaration of its claim that received news, by the whole wait id, which may
// contain a slash. A replacement declaration is unaffected.
type WaitNews struct {
	Issue   string
	Claim   claim.Token
	Session string
	ID      string
}

func (f WaitNews) namedIssue() (string, bool) { return f.Issue, true }

// WaitDue is the durable timer of one declaration, including a timer recovered after a restart.
type WaitDue struct {
	Issue string
	ID    string
}

func (f WaitDue) namedIssue() (string, bool) { return f.Issue, true }
