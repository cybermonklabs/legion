package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// WorkerEvent is the payload of a worker lane row and the message it publishes on
// notifications.legion.<token>.worker (legionWorkerMessage in packages/contracts).
type WorkerEvent struct {
	Project string            `json:"project"`
	Run     string            `json:"run"`
	At      time.Time         `json:"at"`
	Events  []WorkerEventItem `json:"events"`
}

type WorkerEventItem supervise.WorkerEvent

// MarshalJSON writes each kind's fields and no other, a launch's model and a release's pod
// even when empty, as the contract's per-kind shapes read them.
func (e WorkerEventItem) MarshalJSON() ([]byte, error) {
	type identity struct {
		Kind    string `json:"kind"`
		Issue   string `json:"issue"`
		Role    string `json:"role"`
		Session string `json:"session"`
	}
	id := identity{e.Kind, e.Issue, e.Role, e.Session}
	switch e.Kind {
	case supervise.WorkerEventLaunch:
		return json.Marshal(struct {
			identity
			Model   string `json:"model"`
			Release string `json:"release"`
			Image   string `json:"image,omitempty"`
			Start   string `json:"start"`
			Resumes string `json:"resumes,omitempty"`
		}{id, e.Model, e.Release, e.Image, e.Start, e.Resumes})
	case supervise.WorkerEventPrompt, supervise.WorkerEventPromptRefused:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
			Reason   string `json:"reason"`
		}{id, e.Delivery, e.Send, e.Reason})
	case supervise.WorkerEventPromptResult:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
			Outcome  string `json:"outcome"`
		}{id, e.Delivery, e.Send, e.Outcome})
	case supervise.WorkerEventPromptConfirmed:
		return json.Marshal(struct {
			identity
			Delivery string `json:"delivery"`
			Send     string `json:"send"`
		}{id, e.Delivery, e.Send})
	case supervise.WorkerEventRelease:
		return json.Marshal(struct {
			identity
			Pod string `json:"pod"`
		}{id, e.Pod})
	default:
		return json.Marshal(id)
	}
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
		case supervise.WorkerEventLaunch:
			if event.Release == "" ||
				(event.Start != "fresh" && event.Start != "resume") ||
				(event.Start == "resume") != (event.Resumes != "") {
				return errors.New("worker launch requires its release and a fresh or resumed session")
			}
		case supervise.WorkerEventPrompt, supervise.WorkerEventPromptRefused:
			if event.Delivery == "" || event.Send == "" || event.Reason == "" {
				return fmt.Errorf("worker %s requires its delivery, its send and its reason", event.Kind)
			}
		case supervise.WorkerEventPromptResult:
			if event.Delivery == "" || event.Send == "" || event.Outcome == "" {
				return errors.New("worker prompt result requires its delivery, its send and its outcome")
			}
		case supervise.WorkerEventPromptConfirmed:
			if event.Delivery == "" || event.Send == "" {
				return errors.New("worker prompt confirmation requires its delivery and its send")
			}
		case supervise.WorkerEventRelease, supervise.WorkerEventEnd:
		default:
			return fmt.Errorf("unknown worker event kind %q", event.Kind)
		}
	}
	return nil
}

func (WorkerEvent) OutboxKind() OutboxKind { return OutboxKindWorkerEvent }
