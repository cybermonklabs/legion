package dispatchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// PageLimit is the limit that Page assumes for a query that names none. Dispatch has a limit of its own
// for each list.
const PageLimit = 200

// Page is Dispatch's answer to a list query over rows. No query asks for the first page.
func Page[T any](query url.Values, rows []T) dispatchwire.Page[T] {
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil {
		limit = PageLimit
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	from := min(offset, len(rows))
	return dispatchwire.Page[T]{Items: append([]T{}, rows[from:min(from+limit, len(rows))]...), Total: len(rows), Limit: limit, Offset: offset}
}

// RawPage is a page whose items are these bytes, whatever they hold.
func RawPage(items []byte) []byte {
	var rows []json.RawMessage
	_ = json.Unmarshal(items, &rows)
	return fmt.Appendf(nil, `{"items":%s,"total":%d,"limit":%d,"offset":0}`, items, len(rows), PageLimit)
}

// SelectedTasks is Dispatch's answer to the tasks of a plan that a write selects.
func SelectedTasks(written []report.PlanTaskInput) []report.PlanTask {
	selected := make([]report.PlanTask, len(written))
	for i, task := range written {
		selected[i] = report.PlanTask{
			ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
			Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
			Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
			ChildIssue: task.ChildIssue, FixesDefect: task.FixesDefect,
		}
	}
	return selected
}

// AttemptTask is the definition that Dispatch saves with an attempt of a plan's task.
func AttemptTask(task report.PlanTask) report.AttemptPlanTask {
	return report.AttemptPlanTask{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, QualifiedNeeds: task.QualifiedNeeds, DependencyInputs: task.DependencyInputs,
		FixesDefect: task.FixesDefect, Text: task.Text, Guidance: task.Guidance, RolePrompt: task.RolePrompt,
	}
}

// PlannedTask is the task of a plan whose attempt was saved with this definition.
func PlannedTask(task report.AttemptPlanTask) report.PlanTask {
	return report.PlanTask{
		ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
		Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
		Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
		ChildIssue: task.ChildIssue, QualifiedNeeds: task.QualifiedNeeds, DependencyInputs: task.DependencyInputs,
		FixesDefect: task.FixesDefect, Text: task.Text, Guidance: task.Guidance, RolePrompt: task.RolePrompt,
	}
}

func NoStoredEvents(t testing.TB, standIn, key string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch events: it cannot read back event %d of %s", standIn, id, key)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

func NoStoredEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
		return NoStoredEvents(t, standIn, key, id)
	}
}

func NoStoredProjectEvents(t testing.TB, standIn, project string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch project events: it cannot read back event %d of %s", standIn, id, project)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

func NoStoredProjectEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		return NoStoredProjectEvents(t, standIn, project, id)
	}
}

type Feed struct {
	mu     sync.Mutex
	events map[feedKey]json.RawMessage
}

type feedKey struct {
	key string
	id  int64
}

func (f *Feed) Store(key string, id int64, event json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = map[feedKey]json.RawMessage{}
	}
	f.events[feedKey{key, id}] = event
}

func (f *Feed) Read(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	event, ok := f.events[feedKey{key, id}]
	return event, ok, nil
}

const Contract = 1

func VersionBlocksFixture(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

func WithoutBlocks(t testing.TB, body []byte) []byte {
	t.Helper()
	return changedAnswer(t, body, func(answer map[string]any) { delete(answer, "blocks") })
}

func LeavingOut(t testing.TB, body []byte, ids ...string) []byte {
	t.Helper()
	return changedAnswer(t, body, func(answer map[string]any) {
		blocks, _ := answer["blocks"].([]any)
		answer["blocks"] = slices.DeleteFunc(blocks, func(block any) bool {
			listed, _ := block.(map[string]any)
			id, _ := listed["id"].(string)
			return slices.Contains(ids, id)
		})
	})
}

func changedAnswer(t testing.TB, body []byte, change func(answer map[string]any)) []byte {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	change(answer)
	changed, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the changed answer: %v", err)
	}
	return changed
}
