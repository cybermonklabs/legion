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

const (
	suppliedPlanWitnessIssue    = "EXAMPLE-11"
	suppliedPlanWitnessArtifact = "0d1cd0de-8a2a-4b0e-9f2a-3f7b1c2d4e5f"
	suppliedPlanWitnessPlan     = "7c9a1b2c-3d4e-4f50-8a6b-9c0d1e2f3a4b"
	suppliedPlanWitnessSelector = "supplied-plan-architect"
	suppliedPlanWitnessWriter   = "legion-daemon:EXAMPLE"
	suppliedPlanWitnessProject  = "EXAMPLE"
	suppliedPlanWitnessSelected = int64(4201)
)

var suppliedPlanWitnessAt = time.Date(2027, 1, 2, 9, 30, 0, 0, time.UTC)

func suppliedPlanWitnessGraph() []suppliedPlanTask {
	return []suppliedPlanTask{
		{ID: "i", Role: "implementer", Needs: []string{}, Attests: []string{}, Merges: new(false)},
		{ID: "r", Role: "reviewer", Needs: []string{"i"}, Attests: []string{"i"}},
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
}

func TestSuppliedPlanWitnessRefusesAViewThatOmitsMerges(t *testing.T) {
	t.Parallel()
	want := suppliedPlanWitnessGraph()
	event := suppliedPlanWitnessEvent(t, suppliedPlanWitnessTasks(true))
	if graph := suppliedPlanEventGraph(event); sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the event view without the implementer's merges reads as the supplied graph %s", suppliedPlanGraphText(graph))
	}
	_, graph, err := suppliedPlanDocumentGraph(suppliedPlanWitnessIssue, suppliedPlanWitnessDocument(t, true))
	if err != nil {
		t.Fatal(err)
	}
	if sameSuppliedPlanGraph(graph, want) {
		t.Errorf("the version 1 view without the implementer's merges reads as the supplied graph %s", suppliedPlanGraphText(graph))
	}
}
