package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type suppliedPlanLogEvent struct {
	Type      string    `json:"type"`
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Project string `json:"project"`
		Proven  bool   `json:"proven"`
	} `json:"actor"`
	Payload struct {
		Issue           string `json:"issue"`
		ID              string `json:"id"`
		ArtifactID      string `json:"artifact_id"`
		Version         int    `json:"version"`
		Source          string `json:"source"`
		Generation      int    `json:"generation"`
		SelectorSession string `json:"selector_session,omitempty"`
		Tasks           []struct {
			ID      string    `json:"id"`
			Role    string    `json:"role"`
			Type    string    `json:"type,omitempty"`
			Needs   *[]string `json:"needs,omitempty"`
			Attests []string  `json:"attests,omitempty"`
			Merges  *bool     `json:"merges,omitempty"`
		} `json:"tasks"`
	} `json:"payload"`
}

type suppliedPlanLogRow struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	IssueKey  *string         `json:"issue_key"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

type suppliedPlanStepRecord struct {
	ID        string     `json:"id"`
	Issue     string     `json:"issue"`
	Task      string     `json:"task"`
	Step      int        `json:"step"`
	Kind      string     `json:"kind"`
	StartedAt *time.Time `json:"started_at"`
}

func suppliedPlanLogIssue(row suppliedPlanLogRow) (string, error) {
	switch row.Type {
	case "plan.recorded", "step.recorded":
		var record struct {
			Issue string `json:"issue"`
		}
		if err := json.Unmarshal(row.Payload, &record); err != nil {
			return "", fmt.Errorf("event %d: %w", row.ID, err)
		}
		if row.IssueKey != nil && *row.IssueKey != record.Issue {
			return "", fmt.Errorf("event %d names the issue %q at its top and %q in its payload", row.ID, *row.IssueKey, record.Issue)
		}
		return record.Issue, nil
	case report.Event, report.TaskChangedEvent:
		if row.IssueKey != nil {
			return *row.IssueKey, nil
		}
	}
	return "", nil
}

type suppliedPlanTask struct {
	ID      string   `json:"id"`
	Role    string   `json:"role"`
	Needs   []string `json:"needs"`
	Attests []string `json:"attests"`
	Merges  *bool    `json:"merges"`
}

func suppliedPlanEventGraph(event suppliedPlanLogEvent) []suppliedPlanTask {
	graph := make([]suppliedPlanTask, 0, len(event.Payload.Tasks))
	for _, task := range event.Payload.Tasks {
		node := suppliedPlanTask{ID: task.ID, Role: task.Role, Needs: []string{}, Attests: []string{}, Merges: task.Merges}
		if task.Needs != nil {
			node.Needs = *task.Needs
		}
		if task.Attests != nil {
			node.Attests = task.Attests
		}
		graph = append(graph, node)
	}
	return graph
}

type suppliedPlanVersion struct {
	Markdown string `json:"markdown"`
	Number   int    `json:"number"`
	Blocks   *[]struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		BlockID    string `json:"block_id"`
		Attributes []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"attributes"`
	} `json:"blocks"`
}

func suppliedPlanLinks(issue, value string) []string {
	links := []string{}
	for _, link := range strings.Fields(value) {
		link = strings.TrimPrefix(link, "dispatch://"+issue+"/artifact/plan-md")
		links = append(links, strings.TrimPrefix(link, "#b-"))
	}
	return links
}

func suppliedPlanDocumentGraph(issue string, answer json.RawMessage) (suppliedPlanVersion, []suppliedPlanTask, error) {
	var version suppliedPlanVersion
	if err := json.Unmarshal(answer, &version); err != nil {
		return version, nil, err
	}
	if version.Blocks == nil {
		return version, nil, errors.New("the version read listed no blocks")
	}
	var graph []suppliedPlanTask
	for _, block := range *version.Blocks {
		if block.Type != "plan_task" {
			continue
		}
		node := suppliedPlanTask{ID: block.ID, Needs: []string{}, Attests: []string{}}
		for _, attribute := range block.Attributes {
			if !slices.Contains([]string{"role", "needs", "attests", "merges"}, attribute.Name) {
				continue
			}
			var value string
			if err := json.Unmarshal(attribute.Value, &value); err != nil {
				return version, nil, fmt.Errorf("task %s attribute %s: %w", block.ID, attribute.Name, err)
			}
			switch attribute.Name {
			case "role":
				node.Role = value
			case "needs":
				node.Needs = suppliedPlanLinks(issue, value)
			case "attests":
				node.Attests = suppliedPlanLinks(issue, value)
			case "merges":
				merges, err := strconv.ParseBool(value)
				if err != nil {
					return version, nil, fmt.Errorf("task %s merges %q", block.ID, value)
				}
				node.Merges = &merges
			}
		}
		graph = append(graph, node)
	}
	return version, graph, nil
}

func suppliedPlanDocumentKeys(version suppliedPlanVersion) map[string]string {
	keys := map[string]string{}
	if version.Blocks == nil {
		return keys
	}
	for _, block := range *version.Blocks {
		if block.Type == "plan_task" && block.BlockID != "" {
			keys[block.ID] = block.BlockID
		}
	}
	return keys
}

func sameSuppliedPlanGraph(got, want []suppliedPlanTask) bool {
	byID := func(a, b suppliedPlanTask) int { return strings.Compare(a.ID, b.ID) }
	return slices.EqualFunc(slices.SortedFunc(slices.Values(got), byID), slices.SortedFunc(slices.Values(want), byID),
		func(a, b suppliedPlanTask) bool {
			return a.ID == b.ID && a.Role == b.Role && sameSuppliedPlanMerges(a.Merges, b.Merges) &&
				slices.Equal(a.Needs, b.Needs) && slices.Equal(a.Attests, b.Attests)
		})
}

func sameSuppliedPlanMerges(got, want *bool) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

func suppliedPlanGraphText(graph []suppliedPlanTask) string {
	parts := make([]string, 0, len(graph))
	for _, task := range graph {
		merges := "absent"
		if task.Merges != nil {
			merges = strconv.FormatBool(*task.Merges)
		}
		parts = append(parts, fmt.Sprintf("{%s role=%s needs=%v attests=%v merges=%s}", task.ID, task.Role, task.Needs, task.Attests, merges))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

var errSuppliedPlanLogIncomplete = errors.New("the log is incomplete")

type suppliedPlanIssueEvent struct {
	ID       int64  `json:"id"`
	Seq      int64  `json:"seq"`
	Type     string `json:"type"`
	IssueKey string `json:"issue_key"`
	Payload  struct {
		Status  string   `json:"status"`
		Changed []string `json:"changed"`
		Close   *struct {
			Disposition string `json:"disposition"`
		} `json:"close"`
	} `json:"payload"`
}

func suppliedPlanStatusChange(event suppliedPlanIssueEvent) bool {
	return event.Type == "issue.closed" || event.Type == "issue.reopened" || slices.Contains(event.Payload.Changed, "status")
}

type suppliedPlanWitness struct {
	issue, artifact, planID, selector string
	writer, project                   string
	graph                             []suppliedPlanTask
	receipt, run, step, task          string
	started                           *time.Time
}

func (w suppliedPlanWitness) selectionHolds(event suppliedPlanLogEvent) error {
	if event.Type != "plan.recorded" || event.ID <= 0 || event.CreatedAt.IsZero() {
		return fmt.Errorf("the selection of %s is no recorded plan event: type %q, id %d, at %s", w.issue, event.Type, event.ID, event.CreatedAt)
	}
	if event.Actor.Kind != "session" || !event.Actor.Proven || event.Actor.ID != w.writer || event.Actor.Project != w.project {
		return fmt.Errorf("event %d names the actor %+v, want the proven session %s of %s", event.ID, event.Actor, w.writer, w.project)
	}
	if event.Payload.Issue != w.issue || event.Payload.ID != w.planID || event.Payload.ArtifactID != w.artifact ||
		event.Payload.Version != 1 || event.Payload.Generation != 1 || event.Payload.Source != "owner" ||
		event.Payload.SelectorSession != w.selector {
		return fmt.Errorf("event %d binds the issue %s, the plan %s, version %d of the document %s, %s generation %d and the selector %q; want %s, %s, version 1 of %s, owner generation 1 and %q",
			event.ID, event.Payload.Issue, event.Payload.ID, event.Payload.Version, event.Payload.ArtifactID,
			event.Payload.Source, event.Payload.Generation, event.Payload.SelectorSession,
			w.issue, w.planID, w.artifact, w.selector)
	}
	if graph := suppliedPlanEventGraph(event); !sameSuppliedPlanGraph(graph, w.graph) {
		return fmt.Errorf("event %d holds the task graph %s, want %s", event.ID, suppliedPlanGraphText(graph), suppliedPlanGraphText(w.graph))
	}
	return nil
}

func (w suppliedPlanWitness) logHolds(selection suppliedPlanLogEvent, rows []suppliedPlanLogRow) error {
	if w.step == "" || w.task == "" || w.started == nil {
		return fmt.Errorf("the witness of %s names no positional step, task and start to find in its log", w.issue)
	}
	held, accepted, positioned := false, w.receipt == "", false
	for _, row := range rows {
		owner, err := suppliedPlanLogIssue(row)
		if err != nil {
			return err
		}
		if owner != w.issue {
			continue
		}
		switch row.Type {
		case "plan.recorded":
			held = held || row.ID == selection.ID
		case report.Event:
			if row.ID <= selection.ID || !row.CreatedAt.After(selection.CreatedAt) {
				return fmt.Errorf("event %d of %s reports a run at or before the selection %d of %s",
					row.ID, w.issue, selection.ID, selection.CreatedAt.Format(time.RFC3339Nano))
			}
			var wake report.Wake
			if err := json.Unmarshal(row.Payload, &wake); err != nil {
				return fmt.Errorf("event %d of %s: %w", row.ID, w.issue, err)
			}
			accepted = accepted || wake.Receipt == w.receipt && wake.Run == w.run
		case "step.recorded":
			var step suppliedPlanStepRecord
			if err := json.Unmarshal(row.Payload, &step); err != nil {
				return fmt.Errorf("event %d of %s: %w", row.ID, w.issue, err)
			}
			if row.ID <= selection.ID || step.StartedAt != nil && !step.StartedAt.After(selection.CreatedAt) {
				return fmt.Errorf("event %d of %s records a step at or before the selection %d of %s",
					row.ID, w.issue, selection.ID, selection.CreatedAt.Format(time.RFC3339Nano))
			}
			if step.ID != w.step {
				continue
			}
			if step.StartedAt == nil || step.Issue != w.issue || step.Task != w.task || step.Step != 1 || step.Kind != "step" ||
				!step.StartedAt.Equal(*w.started) {
				return fmt.Errorf("event %d of %s is not the first step of the task %s started at %s: issue %s, task %q, step %d, kind %q, started %v",
					row.ID, w.issue, w.task, w.started.Format(time.RFC3339Nano), step.Issue, step.Task, step.Step, step.Kind, step.StartedAt)
			}
			positioned = true
		}
	}
	switch {
	case !held:
		return fmt.Errorf("%w: %s holds no selection event %d", errSuppliedPlanLogIncomplete, w.issue, selection.ID)
	case !accepted:
		return fmt.Errorf("%w: %s holds no accepted report %s of the run %s", errSuppliedPlanLogIncomplete, w.issue, w.receipt, w.run)
	case !positioned:
		return fmt.Errorf("%w: %s holds no positional step %s", errSuppliedPlanLogIncomplete, w.issue, w.step)
	}
	return nil
}

func (w suppliedPlanWitness) closeHolds(status string, events []suppliedPlanIssueEvent, logThrough int64) error {
	var closes []suppliedPlanIssueEvent
	for _, event := range events {
		if event.Type == "issue.closed" {
			closes = append(closes, event)
		}
	}
	if len(closes) != 1 {
		return fmt.Errorf("the events of %s hold %d issue.closed events, want its one verified close", w.issue, len(closes))
	}
	closed, disposition := closes[0], ""
	if closed.Payload.Close != nil {
		disposition = closed.Payload.Close.Disposition
	}
	if closed.ID <= 0 || closed.IssueKey != w.issue || disposition != "verified" {
		return fmt.Errorf("the issue.closed event %d names the issue %q and the disposition %q, want %s closed verified",
			closed.ID, closed.IssueKey, disposition, w.issue)
	}
	for _, event := range events {
		if event.ID > closed.ID && suppliedPlanStatusChange(event) {
			return fmt.Errorf("event %d of %s, %s, changes its status after its verified close %d", event.ID, w.issue, event.Type, closed.ID)
		}
	}
	if status != "done" {
		return fmt.Errorf("%s is %q in the read after its events, want done", w.issue, status)
	}
	if logThrough < closed.ID {
		return fmt.Errorf("%w: the event log of %s stops at event %d, before its verified close %d",
			errSuppliedPlanLogIncomplete, w.issue, logThrough, closed.ID)
	}
	return nil
}

func suppliedPlanEarlyStep(t *testing.T, issue string, selection suppliedPlanLogEvent, rows []suppliedPlanLogRow) []suppliedPlanLogRow {
	t.Helper()
	at := selection.CreatedAt.Add(-time.Second)
	payload, err := json.Marshal(map[string]any{
		"id": "an-early-step", "issue": issue, "task": "i", "step": 1, "kind": "step", "started_at": at,
	})
	if err != nil {
		t.Fatal(err)
	}
	early := suppliedPlanLogRow{ID: selection.ID - 1, Type: "step.recorded", IssueKey: &issue, CreatedAt: at, Payload: payload}
	return append(slices.Clone(rows), early)
}

func suppliedPlanWithoutStep(rows []suppliedPlanLogRow, id string) []suppliedPlanLogRow {
	return slices.DeleteFunc(slices.Clone(rows), func(row suppliedPlanLogRow) bool {
		var step suppliedPlanStepRecord
		return row.Type == "step.recorded" && json.Unmarshal(row.Payload, &step) == nil && step.ID == id
	})
}

func suppliedPlanWithoutClose(events []suppliedPlanIssueEvent) []suppliedPlanIssueEvent {
	return slices.DeleteFunc(slices.Clone(events), func(event suppliedPlanIssueEvent) bool { return event.Type == "issue.closed" })
}

const (
	suppliedPlanWitnessIssue    = "EXAMPLE-11"
	suppliedPlanWitnessArtifact = "0d1cd0de-8a2a-4b0e-9f2a-3f7b1c2d4e5f"
	suppliedPlanWitnessPlan     = "7c9a1b2c-3d4e-4f50-8a6b-9c0d1e2f3a4b"
	suppliedPlanWitnessSelector = "supplied-plan-architect"
	suppliedPlanWitnessWriter   = "legion-daemon:EXAMPLE"
	suppliedPlanWitnessProject  = "EXAMPLE"
	suppliedPlanWitnessReceipt  = "3f2e1d0c-4b5a-4698-8071-2a3b4c5d6e7f"
	suppliedPlanWitnessRun      = "5a4b3c2d-1e0f-4a9b-8c7d-6e5f4a3b2c1d"
	suppliedPlanWitnessStep     = "9e8d7c6b-5a49-4382-9170-0f1e2d3c4b5a"
	suppliedPlanWitnessSelected = int64(4201)
	suppliedPlanWitnessClosed   = int64(4301)
)

var suppliedPlanWitnessAt = time.Date(2027, 1, 2, 9, 30, 0, 0, time.UTC)

func suppliedPlanWitnessGraph() []suppliedPlanTask {
	return []suppliedPlanTask{
		{ID: "i", Role: "implementer", Needs: []string{}, Attests: []string{}, Merges: new(false)},
		{ID: "r", Role: "reviewer", Needs: []string{"i"}, Attests: []string{"i"}},
	}
}

func suppliedPlanWitnessOf() suppliedPlanWitness {
	started := suppliedPlanWitnessAt.Add(time.Minute)
	return suppliedPlanWitness{
		issue: suppliedPlanWitnessIssue, artifact: suppliedPlanWitnessArtifact, planID: suppliedPlanWitnessPlan,
		selector: suppliedPlanWitnessSelector, writer: suppliedPlanWitnessWriter, project: suppliedPlanWitnessProject,
		graph:   suppliedPlanWitnessGraph(),
		receipt: suppliedPlanWitnessReceipt, run: suppliedPlanWitnessRun, step: suppliedPlanWitnessStep,
		task: "i", started: &started,
	}
}

func suppliedPlanWitnessJSON(t *testing.T, value, into any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

func suppliedPlanWitnessTasks(omitMerges bool) []map[string]any {
	implementer := map[string]any{"id": "i", "role": "implementer", "type": "implementation", "needs": nil, "attests": nil, "merges": false}
	if omitMerges {
		delete(implementer, "merges")
	}
	return []map[string]any{implementer, {"id": "r", "role": "reviewer", "needs": []string{"i"}, "attests": []string{"i"}}}
}

func suppliedPlanWitnessEvent(t *testing.T, tasks []map[string]any) suppliedPlanLogEvent {
	t.Helper()
	var event suppliedPlanLogEvent
	suppliedPlanWitnessJSON(t, map[string]any{
		"type": "plan.recorded", "id": suppliedPlanWitnessSelected, "created_at": suppliedPlanWitnessAt,
		"actor": map[string]any{
			"kind": "session", "id": suppliedPlanWitnessWriter, "project": suppliedPlanWitnessProject, "proven": true,
		},
		"payload": map[string]any{
			"issue": suppliedPlanWitnessIssue, "id": suppliedPlanWitnessPlan, "artifact_id": suppliedPlanWitnessArtifact,
			"version": 1, "source": "owner", "generation": 1, "selector_session": suppliedPlanWitnessSelector, "tasks": tasks,
		},
	}, &event)
	return event
}

func suppliedPlanWitnessDocument(t *testing.T, omitMerges bool) json.RawMessage {
	t.Helper()
	link := "dispatch://" + suppliedPlanWitnessIssue + "/artifact/plan-md#b-i"
	implementer := []map[string]any{{"name": "role", "value": "implementer"}, {"name": "merges", "value": "false"}}
	if omitMerges {
		implementer = implementer[:1]
	}
	raw, err := json.Marshal(map[string]any{
		"markdown": "Implement the supplied widget.\n\nReview the supplied widget.\n", "number": 1,
		"blocks": []map[string]any{
			{"id": "i", "type": "plan_task", "block_id": suppliedPlanWitnessIssue + "/plan-md#b-i@1", "attributes": implementer},
			{"id": "r", "type": "plan_task", "block_id": suppliedPlanWitnessIssue + "/plan-md#b-r@1", "attributes": []map[string]any{
				{"name": "role", "value": "reviewer"}, {"name": "needs", "value": link}, {"name": "attests", "value": link},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func suppliedPlanWitnessRow(t *testing.T, id int64, kind string, at time.Time, payload map[string]any) suppliedPlanLogRow {
	t.Helper()
	issue := suppliedPlanWitnessIssue
	row := suppliedPlanLogRow{ID: id, Type: kind, IssueKey: &issue, CreatedAt: at}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	row.Payload = raw
	return row
}

func suppliedPlanWitnessLog(t *testing.T, selection suppliedPlanLogEvent) []suppliedPlanLogRow {
	t.Helper()
	witness := suppliedPlanWitnessOf()
	return []suppliedPlanLogRow{
		suppliedPlanWitnessRow(t, selection.ID, "plan.recorded", selection.CreatedAt, map[string]any{
			"issue": witness.issue, "id": suppliedPlanWitnessPlan,
		}),
		suppliedPlanWitnessRow(t, selection.ID+2, "step.recorded", witness.started.Add(time.Second), map[string]any{
			"id": witness.step, "issue": witness.issue, "task": witness.task, "step": 1, "kind": "step", "started_at": witness.started,
		}),
		suppliedPlanWitnessRow(t, selection.ID+3, report.Event, witness.started.Add(2*time.Minute), map[string]any{
			"run": witness.run, "receipt": witness.receipt,
		}),
	}
}

func suppliedPlanWitnessIssueEvent(t *testing.T, id, seq int64, kind string, payload map[string]any) suppliedPlanIssueEvent {
	t.Helper()
	var event suppliedPlanIssueEvent
	suppliedPlanWitnessJSON(t, map[string]any{
		"id": id, "seq": seq, "type": kind, "issue_key": suppliedPlanWitnessIssue, "payload": payload,
	}, &event)
	return event
}

func suppliedPlanWitnessHistory(t *testing.T, disposition string) []suppliedPlanIssueEvent {
	t.Helper()
	return []suppliedPlanIssueEvent{
		suppliedPlanWitnessIssueEvent(t, suppliedPlanWitnessSelected-100, 1, "issue.created", map[string]any{"status": "backlog"}),
		suppliedPlanWitnessIssueEvent(t, suppliedPlanWitnessSelected-50, 2, "issue.updated", map[string]any{
			"status": "in_progress", "changed": []string{"labels", "status"},
		}),
		suppliedPlanWitnessIssueEvent(t, suppliedPlanWitnessClosed, 3, "issue.closed", map[string]any{
			"status": "done", "close": map[string]any{"disposition": disposition},
		}),
	}
}

func TestSuppliedPlanWitnessReadsTheSuppliedGraphInEitherView(t *testing.T) {
	t.Parallel()
	want := suppliedPlanWitnessGraph()
	event := suppliedPlanWitnessEvent(t, suppliedPlanWitnessTasks(false))
	if graph := suppliedPlanEventGraph(event); !sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the event view reads %s, want %s", suppliedPlanGraphText(graph), suppliedPlanGraphText(want))
	}
	version, graph, err := suppliedPlanDocumentGraph(suppliedPlanWitnessIssue, suppliedPlanWitnessDocument(t, false))
	if err != nil || version.Number != 1 || !sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the version 1 view reads %s (%v), want %s", suppliedPlanGraphText(graph), err, suppliedPlanGraphText(want))
	}
	if keys := suppliedPlanDocumentKeys(version); keys["i"] != suppliedPlanWitnessIssue+"/plan-md#b-i@1" {
		t.Errorf("the version 1 view pins the task i to %q, want the document's own block key", keys["i"])
	}
	if err := suppliedPlanWitnessOf().selectionHolds(event); err != nil {
		t.Errorf("the witness refuses the supplied selection: %v", err)
	}
}

func TestSuppliedPlanWitnessRefusesAViewThatOmitsMerges(t *testing.T) {
	t.Parallel()
	want := suppliedPlanWitnessGraph()
	event := suppliedPlanWitnessEvent(t, suppliedPlanWitnessTasks(true))
	if graph := suppliedPlanEventGraph(event); sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the event view without the implementer's merges reads as the supplied graph %s", suppliedPlanGraphText(graph))
	}
	if err := suppliedPlanWitnessOf().selectionHolds(event); err == nil {
		t.Error("the witness admits a selection whose implementer states no merges")
	}
	_, graph, err := suppliedPlanDocumentGraph(suppliedPlanWitnessIssue, suppliedPlanWitnessDocument(t, true))
	if err != nil {
		t.Fatal(err)
	}
	if sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the version 1 view without the implementer's merges reads as the supplied graph %s", suppliedPlanGraphText(graph))
	}
}

func TestSuppliedPlanWitnessRefusesASelectionWithoutItsEvidence(t *testing.T) {
	t.Parallel()
	witness := suppliedPlanWitnessOf()
	for _, test := range []struct {
		name   string
		change func(*suppliedPlanLogEvent)
	}{
		{"another actor", func(event *suppliedPlanLogEvent) { event.Actor.ID = "supplied-plan-worker" }},
		{"an unproven actor", func(event *suppliedPlanLogEvent) { event.Actor.Proven = false }},
		{"an actor of another project", func(event *suppliedPlanLogEvent) { event.Actor.Project = "OTHER" }},
		{"another document", func(event *suppliedPlanLogEvent) { event.Payload.ArtifactID = suppliedPlanWitnessPlan }},
		{"another version", func(event *suppliedPlanLogEvent) { event.Payload.Version = 2 }},
		{"another plan", func(event *suppliedPlanLogEvent) { event.Payload.ID = suppliedPlanWitnessArtifact }},
		{"no selector", func(event *suppliedPlanLogEvent) { event.Payload.SelectorSession = "" }},
		{"another graph", func(event *suppliedPlanLogEvent) { event.Payload.Tasks[1].Role = "implementer" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := suppliedPlanWitnessEvent(t, suppliedPlanWitnessTasks(false))
			test.change(&event)
			if err := witness.selectionHolds(event); err == nil {
				t.Errorf("the witness admits a selection with %s", test.name)
			}
		})
	}
}

func TestSuppliedPlanWitnessRefusesALogMissingOrMisplacingItsRows(t *testing.T) {
	t.Parallel()
	witness := suppliedPlanWitnessOf()
	event := suppliedPlanWitnessEvent(t, suppliedPlanWitnessTasks(false))
	sealed := suppliedPlanWitnessLog(t, event)
	if err := witness.logHolds(event, sealed); err != nil {
		t.Fatalf("the witness refuses the sealed log: %v", err)
	}
	metadata := append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID+5, "step.recorded", witness.started.Add(5*time.Minute), map[string]any{
		"id": "a-metadata-step", "issue": witness.issue, "task": witness.task, "step": 2, "kind": "step",
	}))
	if err := witness.logHolds(event, metadata); err != nil {
		t.Errorf("the witness refuses a log with a metadata step that names no start after the selection: %v", err)
	}
	direct := witness
	direct.receipt, direct.run = "", ""
	if err := direct.logHolds(event, sealed[:2]); err != nil {
		t.Errorf("the witness refuses a log with its selection and positional step and no report: %v", err)
	}
	if err := direct.logHolds(event, sealed[:1]); err == nil {
		t.Error("the witness admits a log with its selection and no positional step")
	}
	direct.step = ""
	if err := direct.logHolds(event, sealed[:1]); err == nil {
		t.Error("the witness admits a log with no positional step when it names none")
	}
	early, late := witness.started.Add(-time.Hour), witness.started.Add(time.Minute)
	work := func(id int64, started time.Time) suppliedPlanLogRow {
		return suppliedPlanWitnessRow(t, id, "step.recorded", late, map[string]any{
			"id": "another-step", "issue": witness.issue, "task": "r", "step": 1, "kind": "step", "started_at": started,
		})
	}
	for _, test := range []struct {
		name string
		rows func() []suppliedPlanLogRow
	}{
		{"a positional step before the selection", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID-1, "step.recorded", early, map[string]any{
				"id": suppliedPlanWitnessStep, "issue": witness.issue, "task": witness.task, "step": 1, "kind": "step", "started_at": early,
			}))
		}},
		{"a step numbered before the selection that starts after it", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), work(event.ID-1, late))
		}},
		{"a step numbered after the selection that starts before it", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), work(event.ID+9, early))
		}},
		{"a launch step with no start", func() []suppliedPlanLogRow {
			rows := slices.Clone(sealed)
			rows[1] = suppliedPlanWitnessRow(t, rows[1].ID, "step.recorded", rows[1].CreatedAt, map[string]any{
				"id": suppliedPlanWitnessStep, "issue": witness.issue, "task": witness.task, "step": 1, "kind": "step",
			})
			return rows
		}},
		{"a report numbered before the selection that arrives after it", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID-2, report.Event, late, map[string]any{
				"run": witness.run, "receipt": witness.receipt,
			}))
		}},
		{"a report numbered after the selection that arrives before it", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID+9, report.Event, early, map[string]any{
				"run": witness.run, "receipt": witness.receipt,
			}))
		}},
		{"another run's report numbered before the selection", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID-3, report.Event, late, map[string]any{
				"run": "another-run", "receipt": "another-receipt",
			}))
		}},
		{"another run's report that arrives before the selection", func() []suppliedPlanLogRow {
			return append(slices.Clone(sealed), suppliedPlanWitnessRow(t, event.ID+9, report.Event, early, map[string]any{
				"run": "another-run", "receipt": "another-receipt",
			}))
		}},
		{"no accepted report", func() []suppliedPlanLogRow { return slices.Delete(slices.Clone(sealed), 2, 3) }},
		{"no positional step", func() []suppliedPlanLogRow { return slices.Delete(slices.Clone(sealed), 1, 2) }},
		{"no selection", func() []suppliedPlanLogRow { return slices.Delete(slices.Clone(sealed), 0, 1) }},
		{"a positional step of another task", func() []suppliedPlanLogRow {
			rows := slices.Clone(sealed)
			rows[1] = suppliedPlanWitnessRow(t, rows[1].ID, "step.recorded", rows[1].CreatedAt, map[string]any{
				"id": suppliedPlanWitnessStep, "issue": witness.issue, "task": "r", "step": 1, "kind": "step", "started_at": witness.started,
			})
			return rows
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := witness.logHolds(event, test.rows()); err == nil {
				t.Errorf("the witness admits a log with %s", test.name)
			}
		})
	}
}

func TestSuppliedPlanWitnessRefusesAnIssueWithoutItsOneVerifiedClose(t *testing.T) {
	t.Parallel()
	witness := suppliedPlanWitnessOf()
	closed := suppliedPlanWitnessHistory(t, "verified")
	if err := witness.closeHolds("done", closed, suppliedPlanWitnessClosed); err != nil {
		t.Fatalf("the witness refuses an issue closed verified, read done through a log that reaches the close: %v", err)
	}
	later := func(kind string, payload map[string]any) []suppliedPlanIssueEvent {
		return append(slices.Clone(closed), suppliedPlanWitnessIssueEvent(t, suppliedPlanWitnessClosed+1, 4, kind, payload))
	}
	other := suppliedPlanWitnessHistory(t, "verified")
	other[2].IssueKey = "EXAMPLE-12"
	for _, test := range []struct {
		name    string
		status  string
		events  []suppliedPlanIssueEvent
		through int64
	}{
		{"no close", "done", suppliedPlanWithoutClose(closed), suppliedPlanWitnessClosed},
		{"two closes", "done", later("issue.closed", map[string]any{
			"status": "done", "close": map[string]any{"disposition": "verified"},
		}), suppliedPlanWitnessClosed + 1},
		{"a log that stops before the close", "done", closed, suppliedPlanWitnessClosed - 1},
		{"an ordinary close", "done", suppliedPlanWitnessHistory(t, "ordinary"), suppliedPlanWitnessClosed},
		{"a cancelled close", "done", suppliedPlanWitnessHistory(t, "cancelled"), suppliedPlanWitnessClosed},
		{"a close that states no disposition", "done", func() []suppliedPlanIssueEvent {
			events := slices.Clone(closed)
			events[2].Payload.Close = nil
			return events
		}(), suppliedPlanWitnessClosed},
		{"the close of another issue", "done", other, suppliedPlanWitnessClosed},
		{"a reopen after the close", "done", later("issue.reopened", map[string]any{"status": "todo"}), suppliedPlanWitnessClosed + 1},
		{"a status change after the close", "done", later("issue.updated", map[string]any{
			"status": "in_progress", "changed": []string{"status"},
		}), suppliedPlanWitnessClosed + 1},
		{"an issue read as not done", "in_progress", closed, suppliedPlanWitnessClosed},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := witness.closeHolds(test.status, test.events, test.through); err == nil {
				t.Errorf("the witness admits an issue with %s", test.name)
			}
		})
	}
}
