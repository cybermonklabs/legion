package report

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TaskLifecycleInput is one stored event in an issue's sequence.
type TaskLifecycleInput struct {
	ID      int64              `json:"id"`
	Seq     int64              `json:"seq"`
	Type    string             `json:"type"`
	Actor   TaskLifecycleActor `json:"actor"`
	Payload json.RawMessage    `json:"payload"`
}

// TaskLifecycleFold accumulates one issue's stop facts.
type TaskLifecycleFold struct {
	TaskLifecycle
	Bound                        bool
	ParentSeq, LabelSeq, OwnStop int64
}

type taskLifecyclePayload struct {
	Status            string          `json:"status"`
	Parent            string          `json:"parent"`
	Labels            []string        `json:"labels"`
	Changed           []string        `json:"changed"`
	WriterRole        string          `json:"status_role"`
	Rights            bool            `json:"status_rights"`
	LegionLabelChange string          `json:"legion_label_change"`
	TodoAfterStop     json.RawMessage `json:"todo_after_stop"`
	Close             struct {
		Disposition string `json:"disposition"`
	} `json:"close"`
}

// Apply takes the next event in sequence order.
func (f *TaskLifecycleFold) Apply(issue string, input TaskLifecycleInput) error {
	event := &TaskLifecycleEvent{ID: input.ID, Seq: input.Seq, Actor: input.Actor}
	var payload taskLifecyclePayload
	switch input.Type {
	case "issue.stopped":
		var notice struct {
			By    string `json:"by"`
			BySeq int64  `json:"by_seq"`
			Cause string `json:"cause"`
		}
		if err := json.Unmarshal(input.Payload, &notice); err != nil {
			return err
		}
		event.By, event.BySeq, event.Cause = notice.By, notice.BySeq, notice.Cause
	case "issue.updated", "issue.closed":
		if err := json.Unmarshal(input.Payload, &payload); err != nil {
			return err
		}
		event.Status, event.Parent, event.WriterRole = payload.Status, payload.Parent, payload.WriterRole
		event.Labeled = slices.ContainsFunc(payload.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
	default:
		return nil
	}
	f.fold(issue, input.Type, event, payload)
	if input.Type == "issue.updated" && slices.Contains(payload.Changed, "parent") {
		f.ParentSeq = event.Seq
	}
	if payload.LegionLabelChange != "" {
		f.LabelSeq = event.Seq
	}
	if event.By == issue && (event.Cause == "backlog" || event.Cause == "label_removed") {
		f.OwnStop = event.Seq
	}
	return nil
}

func (f *TaskLifecycleFold) fold(issue, kind string, event *TaskLifecycleEvent, payload taskLifecyclePayload) {
	moved := slices.Contains(payload.Changed, "status")
	person := event.Actor.Kind == "user" && event.Actor.ID != ""
	controller := event.WriterRole == "controller"
	switch kind {
	case "issue.closed":
		f.CloseSeq = event.Seq
		f.UnattributedTodo = nil
		if payload.Close.Disposition == "cancelled" {
			event.Cause = "cancelled"
		}
	case "issue.updated":
		switch {
		case payload.LegionLabelChange == "removed":
			event.Cause = "label_removed"
		case event.Status == "backlog" && payload.Rights && !moved:
			event.Cause, event.ExplicitStop = "backlog", true
		case moved && slices.Contains([]string{"backlog", "icebox", "triage"}, event.Status):
			event.Cause = "backlog"
		}
	}
	if event.Cause != "" {
		if kind != "issue.stopped" {
			event.By, event.BySeq = issue, event.Seq
		}
		f.Last = event
		f.UnattributedTodo = nil
		if event.WriterRole == "managing_parent" && !event.ExplicitStop && event.Cause == "backlog" {
			return
		}
		if f.Holding == nil {
			f.Holding = event
		}
		if f.Holding.By == event.By || kind == "issue.stopped" {
			f.HoldSeq = event.Seq
		}
		if f.Holding != event && sessionOwnsLifecycleStop(f.Holding, issue) &&
			(kind == "issue.stopped" || event.Actor != f.Holding.Actor || controller) {
			if kind != "issue.stopped" && (person || controller) {
				f.Holding = event
			} else {
				held := *f.Holding
				held.Actor, held.WriterRole = TaskLifecycleActor{}, ""
				f.Holding = &held
			}
		}
		return
	}
	if kind == "issue.updated" && (slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != "") {
		f.UnattributedTodo = nil
	}
	if kind != "issue.updated" || event.Status != "todo" || f.Holding == nil {
		return
	}
	if moved {
		f.UnattributedTodo = nil
	}
	proof, _ := strconv.ParseInt(string(payload.TodoAfterStop), 10, 64)
	child := f.Bound && payload.Parent != ""
	if !child && moved && !controller && event.Actor.Kind == "session" {
		project, ok := contracts.IssueProject(issue)
		if ok && event.Actor.ID == contracts.LegionDaemonSessionPrefix+project {
			f.UnattributedTodo = &TaskLifecycleEventRef{ID: event.ID, Seq: event.Seq}
			return
		}
	}
	if person && proof > 0 && proof == f.HoldSeq {
		event.StopProof = proof
	} else if !moved || !person && !(child && (controller || sessionOwnsLifecycleStop(f.Holding, issue) && event.Actor == f.Holding.Actor)) {
		return
	}
	event.By, event.BySeq, event.ClearsSeq = f.Holding.By, f.Holding.BySeq, f.HoldSeq
	f.Holding, f.Resumed, f.HoldSeq = nil, event, 0
	f.UnattributedTodo = nil
}

func sessionOwnsLifecycleStop(event *TaskLifecycleEvent, issue string) bool {
	return event.By == issue && event.Actor.Kind == "session" && event.Actor.ID != "" && event.WriterRole != "controller"
}
