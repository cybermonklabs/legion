package issues

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type IssueListIncludes struct {
	Steps        bool `json:"-" dispatch:"private"`
	PlanFacts    bool `json:"-" dispatch:"private"`
	CheckIn      bool `json:"-" dispatch:"private"`
	BillingOwner bool `json:"-" dispatch:"private"`
	DeliveryRank bool `json:"-" dispatch:"private"`
}

func IssueListIncludesOf(named []string) IssueListIncludes {
	return IssueListIncludes{
		Steps:        slices.Contains(named, "steps"),
		PlanFacts:    slices.Contains(named, "plan_facts"),
		CheckIn:      slices.Contains(named, "check_in"),
		BillingOwner: slices.Contains(named, "billing_owner_email"),
	}
}

func (include IssueListIncludes) InSnapshot() bool {
	return include.Steps || include.PlanFacts || include.CheckIn || include.DeliveryRank
}

// ReadDeliveryRank reads the delivery rank of keys from the issues that readable covers, and the time of
// the snapshot tx that it read them in.
func ReadDeliveryRank(ctx context.Context, tx pgx.Tx, keys []string, readable deliveryrank.Readable) (deliveryrank.Loaded, time.Time, error) {
	var readAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
		return deliveryrank.Loaded{}, time.Time{}, err
	}
	loaded, err := deliveryrank.LoadAcross(ctx, tx, keys, readable)
	return loaded, readAt.UTC(), err
}

func IssuesPlanFacts(ctx context.Context, tx pgx.Tx, keys, visibleProjects []string) (map[string]*legionkit.PlanFactsRead, error) {
	if _, err := tx.Exec(ctx, store.LocalSettingSQL, "plan_cache_mode", "force_custom_plan"); err != nil {
		return nil, err
	}
	plans, err := workflowstore.PlansOfIssues(ctx, tx, keys, visibleProjects)
	if err != nil {
		return nil, err
	}
	facts, err := legionkit.PlanFactsOf(ctx, tx, plans)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]*legionkit.PlanFactsRead, len(plans))
	for index, issue := range plans {
		byKey[issue.Issue] = legionkit.NewPlanFactsRead(facts[index])
	}
	return byKey, nil
}

const IssueOrderedColumns = `i.key, i.status, i.rank, i.created_at, i.closed_at`
