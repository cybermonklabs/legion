package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Withdrew keeps the ids of the open questions the close of the row's issue withdrew, for the
// row's landing. A close of another issue in the same write is no change of the row's.
func (m *GoingRouteMutation) Withdrew(key string, withdrawn []asks.Ask) {
	if m != nil && m.Item == key {
		m.withdrawn = AskIDs(withdrawn)
	}
}

func (m *GoingRouteMutation) beside(before, after model.Issue) *goingplan.Beside {
	beside := goingplan.Beside{Withdrawn: m.withdrawn}
	if before.Claim != nil && after.Claim == nil && !slices.Contains(m.Fields, "claim") {
		beside.Released = &goingplan.Holder{Kind: before.Claim.Actor.Kind, ID: before.Claim.Actor.ID}
	}
	if len(beside.Withdrawn) == 0 && beside.Released == nil {
		return nil
	}
	return &beside
}

func (b *PlanBackend) sayBeside(ctx context.Context, shown *goingplan.Observation) error {
	if shown.Keeps != goingtools.Field || shown.Issue == "" {
		return nil
	}
	var before, after struct {
		Status *string `json:"status"`
	}
	if json.Unmarshal(shown.Before, &before) != nil || json.Unmarshal(shown.After, &after) != nil ||
		after.Status == nil || *after.Status != "done" || before.Status == nil || *before.Status == "done" {
		return nil
	}
	issue, err := b.Issue(ctx, shown.Issue)
	if err != nil || issue.ClosedAt != nil {
		return err
	}
	var open int
	if err := b.Q.QueryRow(ctx, `select count(*) from asks a where a.issue_key = $1 and `+askrows.RowOpenOf("a"), issue.Key).Scan(&open); err != nil {
		return err
	}
	var also []string
	switch {
	case open == 1:
		also = append(also, "withdraws 1 open question")
	case open > 1:
		also = append(also, fmt.Sprintf("withdraws %d open questions", open))
	}
	if issue.Claim != nil {
		also = append(also, "releases the claim")
	}
	if len(also) != 0 {
		shown.Says = strings.TrimSuffix(shown.Says, ".") + ". Also " + strings.Join(also, " and ") + "."
	}
	return nil
}
