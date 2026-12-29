package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// goingSettingKind marks a landing of a row that changed how Dispatch is set up rather than an
// issue: a project, who owns it and who sees it, or a person's membership.
const goingSettingKind = "setting"

// keepSetting records what a setting route wrote for the plan row that asked for it, in the
// route's own transaction and under its own lock. A value the person read that has changed
// since refuses the write, so an approved row never writes over a later change by somebody
// else. It does nothing where no plan row asked for the write.
func (m *goingRouteMutation) keepSetting(ctx context.Context, tx pgx.Tx, item, person string,
	before, after map[string]json.RawMessage, status int) error {
	if m == nil {
		return nil
	}
	if item != m.item || len(m.fields) == 0 {
		return errGoingMutation
	}
	for _, field := range m.fields {
		if !goingplan.SameValue(before[field], m.settingBefore[field]) {
			return errIssueChanged()
		}
	}
	return m.keep(ctx, tx, &goingplan.Effect{
		Kind: goingSettingKind, Item: item, Person: person, Fields: slices.Clone(m.fields),
		Before: goingSettingValues(before, m.fields), After: goingSettingValues(after, m.fields),
	}, status)
}

func goingSettingValues(values map[string]json.RawMessage, fields []string) map[string]json.RawMessage {
	kept := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		kept[field] = values[field]
	}
	return kept
}

// goingProjectValues reads the settings a project carries, as a setting row names them.
func goingProjectValues(ctx context.Context, q queryer, key string) (map[string]json.RawMessage, error) {
	var assignee string
	var repository *string
	var proven bool
	if err := q.QueryRow(ctx, `select default_assignee, default_repo, proven_sessions from projects where key = $1`, key).
		Scan(&assignee, &repository, &proven); err != nil {
		return nil, err
	}
	return map[string]json.RawMessage{
		"default_assignee":   goingValue(assignee),
		"default_repository": goingValue(repository),
		"proven_sessions":    goingValue(proven),
	}, nil
}

// goingAccessValues reads a project's access record as a setting row names it. person is the
// login a row adds to the list or takes off it, and is empty for a row that names nobody.
func goingAccessValues(record model.ProjectAccess, person string) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"owner":      goingValue(record.Owner),
		"visibility": goingValue(record.Visibility),
		"listed":     goingValue(person != "" && slices.Contains(record.People, person)),
	}
}

func goingMemberValues(kind string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"member_kind": goingValue(kind)}
}
