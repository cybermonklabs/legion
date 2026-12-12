package record

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type WorkerEvent struct {
	Project string            `json:"project"`
	Run     string            `json:"run"`
	At      time.Time         `json:"at"`
	Events  []WorkerEventItem `json:"events"`
}

type WorkerEventItem supervise.WorkerEvent

func (e WorkerEventItem) MarshalJSON() ([]byte, error) {
	type identity struct {
		Kind    string `json:"kind"`
		Issue   string `json:"issue"`
		Role    string `json:"role"`
		Session string `json:"session"`
	}
	id := identity{e.Kind, e.Issue, e.Role, e.Session}
	switch e.Kind {
	case "launch":
		return json.Marshal(struct {
			identity
			Model   string `json:"model"`
			Release string `json:"release"`
			Image   string `json:"image,omitempty"`
			Start   string `json:"start"`
			Resumes string `json:"resumes,omitempty"`
		}{id, e.Model, e.Release, e.Image, e.Start, e.Resumes})
	case "prompt":
		return json.Marshal(struct {
			identity
			Reason string `json:"reason"`
		}{id, e.Reason})
	case "prompt_result":
		return json.Marshal(struct {
			identity
			Outcome string `json:"outcome"`
		}{id, e.Outcome})
	case "release":
		return json.Marshal(struct {
			identity
			Pod string `json:"pod"`
		}{id, e.Pod})
	default:
		return json.Marshal(id)
	}
}

func (WorkerEvent) OutboxKind() OutboxKind { return OutboxKindWorkerEvent }
