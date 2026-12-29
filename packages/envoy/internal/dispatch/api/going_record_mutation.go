package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

// keepRecord records what a record route wrote for the plan row that asked for it, in the
// route's own transaction and under its own lock, with the values the row changed so that an
// Undo can put them back. A value the person read that has changed since refuses the write, so
// an approved row never writes over a later change by somebody else. It does nothing where no
// plan row asked for the write.
func (m *goingRouteMutation) keepRecord(ctx context.Context, tx pgx.Tx, item string,
	before, after map[string]json.RawMessage, status int) error {
	if m == nil {
		return nil
	}
	if item != m.item || len(m.fields) == 0 {
		return errGoingMutation
	}
	for _, field := range m.fields {
		if !goingplan.SameValue(before[field], m.recordBefore[field]) {
			return errIssueChanged()
		}
	}
	effect := &goingplan.Effect{
		Kind: goingRecordKind, Item: item, Fields: slices.Clone(m.fields),
		Before: goingSettingValues(before, m.fields), After: goingSettingValues(after, m.fields),
	}
	switch m.record {
	case goingRecordDocument:
		effect.Artifact = item
	case goingRecordThread:
		effect.Comment = item
	}
	return m.keep(ctx, tx, effect, status)
}

// keepRecordDone records a record row whose write cannot be put back: the row lands with no
// effect, as the follower and document-edit rows do.
func (m *goingRouteMutation) keepRecordDone(ctx context.Context, tx pgx.Tx, item string, status int) error {
	if m == nil {
		return nil
	}
	if item != m.item {
		return errGoingMutation
	}
	return m.keep(ctx, tx, nil, status)
}

// goingRecordValue is one value of a record row, as the row's before and after hold it.
func goingRecordValue(field string, value any) map[string]json.RawMessage {
	return map[string]json.RawMessage{field: goingValue(value)}
}
