package intake

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// WaitDeclared carries the run the authenticated claim was read working, not a pre-run identity.
// The workflow reads that same stored run again before it records the declaration.
type WaitDeclared struct {
	Run           record.StepRef
	Claim         claim.Token
	Session       string
	ID            string
	WaitingOn     string
	WakeAt        time.Time
	At            time.Time
	TakenEntry    int64
	TakenDelivery string
}

func (f WaitDeclared) namedIssue() (string, bool) { return f.Run.Issue(), true }

// WaitNews names the declaration of its claim that received news, by the whole wait id, which may
// hold any character. A replacement declaration is unaffected.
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
