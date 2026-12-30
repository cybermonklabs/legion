package access

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SwitchCondition asks one database prerequisite about the exact preparing revision.
// An empty missing name means done. A check closes over any observation time it needs.
type SwitchCondition func(context.Context, pgx.Tx, string, int64) (missing string, err error)

// SwitchConditions supplies the checks outside the switch record. Checks run before the
// project lock so a row-security check can hold its share lock first. Confirm verifies the
// counted entry after the project's lock, within one second. Missing checks hold completion.
type SwitchConditions struct {
	Events  *events.Broker
	Stores  []string
	Checks  []SwitchCondition
	Confirm func(context.Context) (bool, error)
}

// FinishedSwitch reports completion, its unmet conditions and its event to publish after commit.
// Superseded means that revision is no longer the project's current private preparation, so no
// later call can finish it. Unconfirmed says why Confirm did not verify the entry.
type FinishedSwitch struct {
	Finished    bool
	Superseded  bool
	Missing     []string
	Unconfirmed error
	Event       model.Event
}

var errEntryChanged = errors.New("the entry on Envoy's list is not the one that was counted")

// UnacknowledgedStoresSQL selects, in order, each of stores that has not acknowledged revision of
// the project key. Each argument is an SQL expression, never a value.
func UnacknowledgedStoresSQL(stores, key, revision string) string {
	return `select expected.store from unnest(` + stores + `::text[]) as expected(store)
		where not exists (select 1 from project_privacy_acks ack
			where ack.project_key = ` + key + ` and ack.revision = ` + revision + ` and ack.store = expected.store)
		order by expected.store`
}

// FinishSwitch commits only revision's current private preparation, preserving its historical row.
func FinishSwitch(ctx context.Context, tx pgx.Tx, key string, revision int64, conditions SwitchConditions) (FinishedSwitch, error) {
	var result FinishedSwitch
	if len(conditions.Checks) == 0 {
		result.Missing = append(result.Missing, "Dispatch's own check")
	}
	for _, check := range conditions.Checks {
		if check == nil {
			result.Missing = append(result.Missing, "Dispatch's own check")
			continue
		}
		missing, err := check(ctx, tx, key, revision)
		if err != nil {
			return result, err
		}
		if missing != "" {
			result.Missing = append(result.Missing, missing)
		}
	}
	if err := lockProject(ctx, tx, key); err != nil {
		return result, err
	}
	projects, err := readPrivacy(ctx, tx, map[string]int64{key: revision}, `named.key is not null`)
	if err != nil {
		return result, err
	}
	now := projects[key]
	if !now.Exists || !now.Private || now.Newest != revision || now.NewestState != switchPreparing {
		return FinishedSwitch{Superseded: true}, nil
	}
	if len(conditions.Stores) == 0 {
		result.Missing = append(result.Missing, "privacy stores")
	} else {
		rows, err := tx.Query(ctx, UnacknowledgedStoresSQL("$3", "$1", "$2"), key, revision, conditions.Stores)
		if err != nil {
			return result, fmt.Errorf("read project %s's privacy acknowledgements: %w", key, err)
		}
		missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return result, err
		}
		result.Missing = append(result.Missing, missing...)
	}
	if len(result.Missing) > 0 {
		slices.Sort(result.Missing)
		result.Missing = slices.Compact(result.Missing)
		return result, nil
	}
	if conditions.Events == nil {
		return result, fmt.Errorf("finish project %s's switch: no event broker", key)
	}
	if conditions.Confirm == nil {
		result.Missing = []string{"Envoy"}
		return result, nil
	}
	confirmCtx, cancel := context.WithTimeout(ctx, time.Second)
	confirmed, err := conditions.Confirm(confirmCtx)
	err = cmp.Or(err, confirmCtx.Err())
	cancel()
	if err == nil && !confirmed {
		err = errEntryChanged
	}
	if err != nil {
		result.Missing, result.Unconfirmed = []string{"Envoy"}, err
		return result, nil
	}
	if err := addSwitch(ctx, tx, key, switchCommitted, restorer); err != nil {
		return result, err
	}
	_, result.Event, err = appendProjectChange(ctx, tx, conditions.Events, key, model.AccessPrivateSwitchChanged, "", restorer)
	result.Finished = err == nil
	return result, err
}

// RestartSwitch appends a preparation after an entry loss only while the exact rows read still
// stand under the project's lock. A newer person's decision is never replaced.
func RestartSwitch(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, revision int64, state string) (model.Event, bool, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return model.Event{}, false, err
	}
	projects, err := readPrivacy(ctx, tx, map[string]int64{key: 0}, `named.key is not null`)
	if err != nil {
		return model.Event{}, false, err
	}
	now := projects[key]
	if !now.Private || now.Newest != revision || now.NewestState != state {
		return model.Event{}, false, nil
	}
	if err := addSwitch(ctx, tx, key, switchPreparing, restorer); err != nil {
		return model.Event{}, false, err
	}
	_, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessPrivateSwitchChanged, "", restorer)
	return event, err == nil, err
}
