package issues

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

// MilestoneAsk describes the current state of an issue's ask that a milestone waits for.
type MilestoneAsk struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	State     string  `json:"state" closedset:"ask_state"`
	Recipient *string `json:"recipient" required:"true"`
	IssueKey  string  `json:"issue_key"`
}

func milestoneAskKeys(records []workflowstore.Milestone, changes map[string]*MilestoneInput) map[string]bool {
	keys := make(map[string]bool)
	for _, record := range records {
		for _, id := range record.WaitsFor.Asks {
			keys[id] = true
		}
	}
	for _, change := range changes {
		if change != nil && change.WaitsFor != nil {
			for _, id := range change.WaitsFor.Asks {
				keys[id] = true
			}
		}
	}
	return keys
}

var milestoneAskQuery = `with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select a.id::text, a.question, a.state, a.person, a.issue_key from ` +
	askrows.Seen("(select arg from ask_visibility)", askrows.ID, askrows.Question, askrows.State, askrows.Person, askrows.IssueKey) +
	` a where a.id = any($1::uuid[]) and a.issue_key is not null and ` + refs.VisibleKind("ask", "a.id::text", "$3") +
	` and ` + refs.VisibleKind("issue", "a.issue_key", "$3")

func milestoneAskSummaries(ctx context.Context, q store.Queryer, keys map[string]bool) (map[string]MilestoneAsk, error) {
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
	rows, err := q.Query(ctx, milestoneAskQuery, slices.Collect(maps.Keys(keys)), credential, refs.VisibilityArg(actor))
	if err != nil {
		return nil, fmt.Errorf("read visible milestone asks: %w", err)
	}
	byID := make(map[string]MilestoneAsk, len(keys))
	var ask MilestoneAsk
	_, err = pgx.ForEachRow(rows, []any{&ask.ID, &ask.Title, &ask.State, &ask.Recipient, &ask.IssueKey}, func() error {
		if !access.HidesTarget(ctx, ask.ID, ask.IssueKey) {
			byID[ask.ID] = ask
		}
		return nil
	})
	return byID, err
}

func visibleMilestoneAsks(ids []string, summaries map[string]MilestoneAsk) ([]string, []MilestoneAsk) {
	visible := make([]string, 0, len(ids))
	details := make([]MilestoneAsk, 0, len(ids))
	for _, id := range ids {
		if ask, seen := summaries[id]; seen {
			visible = append(visible, id)
			details = append(details, ask)
		}
	}
	return visible, details
}

type milestoneSummaries struct {
	issues map[string]MilestoneIssue
	asks   map[string]MilestoneAsk
}

func readMilestoneSummaries(ctx context.Context, q store.Queryer, records []workflowstore.Milestone, changes map[string]*MilestoneInput) (milestoneSummaries, error) {
	issues, err := milestoneIssueSummaries(ctx, q, milestoneIssueKeys(records, changes))
	if err != nil {
		return milestoneSummaries{}, err
	}
	asks, err := milestoneAskSummaries(ctx, q, milestoneAskKeys(records, changes))
	return milestoneSummaries{issues: issues, asks: asks}, err
}
