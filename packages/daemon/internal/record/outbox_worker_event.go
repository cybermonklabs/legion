package record

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// WorkerEvent is the payload of a worker lane row and the message it publishes on
// notifications.legion.<token>.worker (legionWorkerMessage in packages/contracts). Project is the
// Dispatch project of its events' issue: the daemon's own, or, for a claim the daemon runs of
// another project's issue, that issue's project (internal/daemon's queueWorkerEvent); the row
// itself stays on the daemon project's lane.
type WorkerEvent struct {
	Project string              `json:"project"`
	Run     string              `json:"run"`
	At      time.Time           `json:"at"`
	Events  []workerevent.Event `json:"events"`
}

func (e WorkerEvent) validate() error {
	if e.Project == "" || e.Run == "" || e.At.IsZero() || len(e.Events) == 0 {
		return errors.New("worker event requires project, run, time and events")
	}
	for _, event := range e.Events {
		if event.Issue == "" || event.Role == "" || event.Session == "" {
			return errors.New("worker event requires issue, role and session")
		}
		switch event.Kind {
		case workerevent.Launch:
			if event.Release == "" ||
				(event.Start != workerevent.StartFresh && event.Start != workerevent.StartResume) ||
				(event.Start == workerevent.StartResume) != (event.Resumes != "") {
				return errors.New("worker launch requires its release and a fresh or resumed session")
			}
		case workerevent.Prompt, workerevent.PromptRefused:
			if event.Delivery == "" || event.Send == "" || event.Reason == "" {
				return fmt.Errorf("worker %s requires its delivery, its send and its reason", event.Kind)
			}
		case workerevent.PromptResult:
			if event.Delivery == "" || event.Send == "" || event.Outcome == "" {
				return errors.New("worker prompt result requires its delivery, its send and its outcome")
			}
		case workerevent.PromptConfirmed:
			if event.Delivery == "" || event.Send == "" {
				return errors.New("worker prompt confirmation requires its delivery and its send")
			}
		case workerevent.Release, workerevent.End:
		default:
			return fmt.Errorf("unknown worker event kind %q", event.Kind)
		}
	}
	return nil
}

func (WorkerEvent) OutboxKind() OutboxKind { return OutboxKindWorkerEvent }
