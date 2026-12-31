package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) goingBesideLeft(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	beside := effect.Beside
	if beside == nil || !slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool { return field.Field == "status" && field.OK }) {
		return nil, nil
	}
	var left []goingplan.UndoField
	if len(beside.Withdrawn) != 0 {
		var closed int
		if err := tx.QueryRow(ctx, `select count(*) from asks a where a.id = any($1::uuid[]) and not (`+askrows.RowOpenOf("a")+`)`,
			beside.Withdrawn).Scan(&closed); err != nil {
			return nil, err
		}
		if closed != 0 {
			left = append(left, goingplan.UndoField{Field: "questions", Message: fmt.Sprintf("the close withdrew %d that Undo does not open again", closed)})
		}
	}
	if held := beside.Released; held != nil {
		issue, err := s.LoadIssue(ctx, tx, effect.Item)
		if err != nil {
			return nil, err
		}
		if claim := issue.Claim; claim == nil || claim.Actor.Kind != held.Kind || model.CanonicalLogin(claim.Actor.ID) != model.CanonicalLogin(held.ID) {
			left = append(left, goingplan.UndoField{Field: "claim", Message: "released by the close; Undo does not take it again"})
		}
	}
	return left, nil
}
