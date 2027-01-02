package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// MilestoneIssue is the summary of a visible issue grouped in a milestone.
type MilestoneIssue struct {
	Key       string     `json:"key"`
	Title     string     `json:"title"`
	Status    string     `json:"status" closedset:"issue_status"`
	ClosedAt  *time.Time `json:"closed_at" required:"true"`
	DueDate   *string    `json:"due_date" required:"true" format:"date"`
	StartedAt *time.Time `json:"started_at" required:"true"`
}

// MilestoneWaitsInput replaces the visible milestone and issue waits, and visible ask waits when supplied.
type MilestoneWaitsInput struct {
	Milestones []string `json:"milestones" required:"true" nullable:"false" description:"Bare milestone IDs for this issue and KEY/id for other issues."`
	Issues     []string `json:"issues" required:"true" nullable:"false"`
	Asks       []string `json:"asks,omitempty" nullable:"false"`
}

// MilestoneWaitsRead gives the visible waits and counts the waits left out.
type MilestoneWaitsRead struct {
	workflowstore.MilestoneWaits
	MilestoneDetails  []MilestoneWaitDetail `json:"milestone_details" nullable:"false"`
	OmittedMilestones int                   `json:"omitted_milestones" required:"true"`
	OmittedIssues     int                   `json:"omitted_issues" required:"true"`
	OmittedAsks       int                   `json:"omitted_asks" required:"true"`
}

func milestoneIssueSummaries(ctx context.Context, q store.Queryer, keys map[string]bool, members []string) (map[string]MilestoneIssue, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	actor, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return nil, core.ErrNoAdmittedCaller
	}
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `select i.key, i.title, i.status, i.closed_at, i.due_date::text,
		(select case when e.type = 'issue.created' then i.created_at else e.created_at end
		 from events e where i.key = any($4::text[]) and e.issue_key = i.key
		   and e.type like 'issue.%' and e.type in `+asof.IssueStateList()+`
		   and e.payload->>'status' = any($5::text[])
		 order by e.created_at, e.id limit 1)
		from issues i where i.key = any($1) and `+refs.VisibleKind("issue", "i.key", "$2")+
		` and `+access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$3")),
		slices.Collect(maps.Keys(keys)), refs.VisibilityArg(actor), credential, members, model.IssueStatusesInFlight)
	if err != nil {
		return nil, fmt.Errorf("read visible milestone issues: %w", err)
	}
	byKey := make(map[string]MilestoneIssue, len(keys))
	var issue MilestoneIssue
	_, err = pgx.ForEachRow(rows, []any{&issue.Key, &issue.Title, &issue.Status, &issue.ClosedAt, &issue.DueDate, &issue.StartedAt}, func() error {
		if !access.HidesIssue(ctx, issue.Key) {
			byKey[issue.Key] = issue
		}
		return nil
	})
	return byKey, err
}

func milestoneIssueKeys(records []workflowstore.Milestone, changes map[string]*MilestoneInput) (map[string]bool, []string) {
	keys, members := map[string]bool{}, map[string]bool{}
	add := func(items []string) {
		for _, key := range items {
			keys[key] = true
		}
	}
	addMembers := func(items []string) {
		add(items)
		for _, key := range items {
			members[key] = true
		}
	}
	for _, record := range records {
		addMembers(record.Issues)
		add(record.WaitsFor.Issues)
	}
	for _, change := range changes {
		if change == nil {
			continue
		}
		if change.Issues != nil {
			addMembers(*change.Issues)
		}
		if change.WaitsFor != nil {
			add(change.WaitsFor.Issues)
		}
	}
	return keys, slices.Collect(maps.Keys(members))
}

func visibleMilestoneIssues(keys []string, summaries map[string]MilestoneIssue) []string {
	visible := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, seen := summaries[key]; seen {
			visible = append(visible, key)
		}
	}
	return visible
}

func checkMilestoneIssueNames(keys []string) error {
	for i, key := range keys {
		key = strings.ToUpper(strings.TrimSpace(key))
		if key == "" || strings.ContainsRune(key, 0) {
			return core.Errorf(apicode.MilestoneInput, "give issue keys such as OPS-4")
		}
		keys[i] = key
	}
	return nil
}

func (input *MilestoneInput) checkIssueLinks(parent, id string, assigned map[string]string, summaries map[string]MilestoneIssue) error {
	if input.Issues != nil {
		for _, key := range *input.Issues {
			if _, seen := summaries[key]; !seen {
				return core.IssueNotFoundOf(pgx.ErrNoRows, key)
			}
			switch other := assigned[key]; {
			case key == parent:
				return core.Errorf(apicode.MilestoneInput, "a milestone cannot include its own issue %q", key)
			case other == id:
				return core.Errorf(apicode.MilestoneInput, "issue %q occurs more than once", key)
			case other != "":
				return core.Errorf(apicode.MilestoneIssueConflict, "issue %q is already in milestone %q. Remove it from that milestone's issues list to move it", key, other)
			}
			assigned[key] = id
		}
	}
	if input.WaitsFor != nil {
		for _, key := range input.WaitsFor.Issues {
			if key == parent {
				return core.Errorf(apicode.MilestoneInput, "a milestone cannot wait for its own issue %q", key)
			}
			if _, seen := summaries[key]; !seen {
				return core.IssueNotFoundOf(pgx.ErrNoRows, key)
			}
		}
	}
	return nil
}

func (input *MilestoneInput) checkAskWaits(summaries map[string]MilestoneAsk) error {
	if input.WaitsFor != nil {
		for _, id := range input.WaitsFor.Asks {
			if _, seen := summaries[id]; !seen {
				return askroutes.NoAsk(id)
			}
		}
	}
	return nil
}

func (input *MilestoneInput) applyIssueLinks(record *workflowstore.Milestone, summaries milestoneSummaries) []string {
	var dropped []string
	if input.Issues != nil {
		kept := make(map[string]bool, len(*input.Issues))
		for _, key := range *input.Issues {
			kept[key] = true
		}
		for _, key := range record.Issues {
			if _, visible := summaries.issues[key]; visible && !kept[key] {
				dropped = append(dropped, key)
			}
		}
		record.Issues = replaceVisibleMilestoneLinks(record.Issues, *input.Issues, summaries.issues)
	}
	if input.WaitsFor != nil {
		record.WaitsFor.Issues = replaceVisibleMilestoneLinks(record.WaitsFor.Issues, input.WaitsFor.Issues, summaries.issues)
		if input.WaitsFor.Asks != nil {
			record.WaitsFor.Asks = replaceVisibleMilestoneLinks(record.WaitsFor.Asks, input.WaitsFor.Asks, summaries.asks)
		}
	}
	return dropped
}

func replaceVisibleMilestoneLinks[T any](before, replacement []string, summaries map[string]T) []string {
	merged := make([]string, 0, max(len(before), len(replacement)))
	for _, old := range before {
		if _, visible := summaries[old]; !visible {
			merged = append(merged, old)
		} else if len(replacement) > 0 {
			merged = append(merged, replacement[0])
			replacement = replacement[1:]
		}
	}
	return append(merged, replacement...)
}

func (input *MilestoneInput) checkWaitInput(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if input.WaitsFor == nil || input.WaitsFor.Milestones == nil || input.WaitsFor.Issues == nil {
		return core.Errorf(apicode.MilestoneInput, "waits_for must give both arrays, milestones and issues")
	}
	if unknown := core.UndeclaredMembers(input.WaitsFor, raw); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown waits_for fields: %s", strings.Join(unknown, ", "))
	}
	if err := checkMilestoneIssueNames(input.WaitsFor.Issues); err != nil {
		return err
	}
	var sent struct {
		Asks json.RawMessage `json:"asks"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return core.Errorf(apicode.MilestoneInput, "waits_for must be an object")
	}
	if string(sent.Asks) == "null" {
		return core.Errorf(apicode.MilestoneInput, "waits_for asks must be an array of ask IDs. Give [] to clear it")
	}
	for i, id := range input.WaitsFor.Asks {
		canonical, valid := access.CanonicalID(id)
		if !valid {
			return askroutes.NoAsk(id)
		}
		input.WaitsFor.Asks[i] = canonical
	}
	for _, wait := range []struct {
		kind string
		ids  []string
	}{
		{"issue", input.WaitsFor.Issues},
		{"milestone", input.WaitsFor.Milestones},
		{"ask", input.WaitsFor.Asks},
	} {
		seen := make(map[string]bool, len(wait.ids))
		for _, id := range wait.ids {
			if id == "" {
				return core.Errorf(apicode.MilestoneInput, "waits_for must give a %s ID", wait.kind)
			}
			if seen[id] {
				return core.Errorf(apicode.MilestoneInput, "waits_for %s %q occurs more than once", wait.kind, id)
			}
			seen[id] = true
		}
	}
	return nil
}
