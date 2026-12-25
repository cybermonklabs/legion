package intake

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type WaitDeclared struct {
	Run           record.StepRef
	Claim         claim.Token
	Generation    uint64
	Session       string
	ID            string
	WaitingOn     string
	WakeAt        time.Time
	At            time.Time
	TakenEntry    int64
	TakenDelivery string
}

func (f WaitDeclared) namedIssue() (string, bool) { return f.Run.Issue(), true }

type WaitNews struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	Session    string
	ID         string
}

func (f WaitNews) namedIssue() (string, bool) { return f.Issue, true }

type WaitDue struct {
	Issue string
	ID    string
}

func (f WaitDue) namedIssue() (string, bool) { return f.Issue, true }
