package issues

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	issues      map[string]MilestoneIssue
	asks        map[string]MilestoneAsk
	waitTargets map[string]workflowstore.MilestoneWaitTarget
	local       map[string]*workflowstore.Milestone
}

func readMilestoneSummaries(ctx context.Context, q store.Queryer, owner string, records []workflowstore.Milestone, changes map[string]*MilestoneInput) (milestoneSummaries, error) {
	keys, members := milestoneIssueKeys(records, changes)
	var qualified []string
	for ref := range milestoneWaitRefs(records, changes) {
		issue, _ := splitMilestoneWait(owner, ref)
		if issue == owner {
			keys[owner] = true
		} else {
			qualified = append(qualified, ref)
		}
	}
	issues, err := milestoneIssueSummaries(ctx, q, keys, members)
	if err != nil {
		return milestoneSummaries{}, err
	}
	asks, err := milestoneAskSummaries(ctx, q, milestoneAskKeys(records, changes))
	if err != nil {
		return milestoneSummaries{}, err
	}
	targets, err := milestoneWaitTargets(ctx, q, qualified)
	return milestoneSummaries{issues: issues, asks: asks, waitTargets: targets}, err
}
