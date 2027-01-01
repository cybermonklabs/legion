package going

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// EarlierPlanRow says that a row of a stored plan names a write of the command bar as a server
// before the dispatch tool stored it: the row reads as it was stored, and the plan that holds it
// cannot be approved (GOING_PLAN_FROM_EARLIER).
func EarlierPlanRow(row goingplan.Row) bool { return !goingplan.IsCall(row.Tool) }

func earlierPlan(plan *goingplan.Plan) bool {
	for _, row := range plan.Rows {
		if EarlierPlanRow(row) {
			return true
		}
	}
	return false
}

var goingReversibleKinds = []string{"call", "made", "create", "claim", "field"}

const goingNoUndoWords = "Undo cannot take back this run here: it made a change before an update of Dispatch " +
	"in a form this update cannot reverse. Change it back where it was made."

func earlierLanding(landings []goingplan.Landing) bool {
	for _, l := range landings {
		if l.Effect != nil && l.Reversal == nil && !slices.Contains(goingReversibleKinds, l.Effect.Kind) {
			return true
		}
	}
	return false
}

func goingRunFromEarlier() error {
	return core.Errorf(apicode.GoingPlanFromEarlier, goingNoUndoWords)
}

func goingPlanFromEarlier() error {
	return core.Errorf(apicode.GoingPlanFromEarlier,
		"this plan was made before an update of Dispatch, so it cannot be approved now: discard it, and ask again to get a new plan")
}

func (b *PlanBackend) releaseEarlierRow(ctx context.Context, row *goingplan.Row) error {
	var args goingtools.Arguments
	if json.Unmarshal(row.Arguments, &args) != nil {
		return PlanTargetRefusal()
	}
	var item, issue string
	switch row.Class {
	case goingtools.CreatePlain:
		key, err := b.project(ctx, args.Text("project"))
		if err != nil {
			return err
		}
		item = key
	case goingtools.Field, goingtools.Claim:
		named, err := b.IssueForAPI(ctx, args.Text("issue"))
		if err != nil {
			return err
		}
		item, issue = named.Key, named.Key
	case goingtools.DocumentEdit:
		var err error
		if item, issue, err = b.earlierItem(ctx, "/api/v2/artifacts/", row.Item); err != nil {
			return err
		}
		if named := args.Text("issue"); named != "" {
			target, err := b.IssueForAPI(ctx, named)
			if err != nil {
				return err
			}
			if target.Key != issue {
				return PlanTargetRefusal()
			}
		}
	case goingtools.Link:
		var err error
		if item, issue, err = b.earlierItem(ctx, "/api/v2/asks/", args.Text("ask")); err != nil {
			return err
		}
	default:
		return PlanTargetRefusal()
	}
	if item == "" || item != row.Item || issue != row.Issue {
		return PlanTargetRefusal()
	}
	return row.FilterRelationships(ctx, b.VisibleIssues)
}

func (b *PlanBackend) earlierItem(ctx context.Context, under, id string) (string, string, error) {
	if id == "" {
		return "", "", PlanTargetRefusal()
	}
	status, body, _, err := b.Get(ctx, under+url.PathEscape(id))
	if err != nil {
		return "", "", err
	}
	var held struct {
		ID       string  `json:"id"`
		IssueKey *string `json:"issue_key"`
		Issue    *struct {
			Key string `json:"key"`
		} `json:"issue"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &held) != nil || held.ID != id {
		return "", "", PlanTargetRefusal()
	}
	switch {
	case held.IssueKey != nil:
		return held.ID, *held.IssueKey, nil
	case held.Issue != nil:
		return held.ID, held.Issue.Key, nil
	}
	return held.ID, "", nil
}
