package core

import (
	"context"
	"fmt"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	seenAskStatement = `select ` + access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2") + ` from public.asks a where a.id = $1`
)

func ReadAskSeen(ctx context.Context, q Queryer, id string, viewer model.Viewer) (bool, bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return ScanSeen(q.QueryRow(ctx, seenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

func ScanSeen(row pgx.Row, what string) (bool, bool, error) {
	var sees bool
	if err := row.Scan(&sees); err != nil {
		if Unaddressed(err) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("read whether the caller sees %s: %w", what, err)
	}
	return true, sees, nil
}

type hiddenKey struct{}

type hiddenNames struct {
	ids, issues []string
}

func MarkHidden(r *http.Request, ids, issues []string) *http.Request {
	return r.WithContext(WithHidden(r.Context(), ids, issues))
}

func WithHidden(ctx context.Context, ids, issues []string) context.Context {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return context.WithValue(ctx, hiddenKey{}, hiddenNames{
		ids: slices.Concat(held.ids, ids), issues: slices.Concat(held.issues, issues),
	})
}

func HidesID(ctx context.Context, id string) bool {
	held, marked := ctx.Value(hiddenKey{}).(hiddenNames)
	if !marked || len(held.ids) == 0 {
		return false
	}
	canonical, ok := PostgresUUID(id)
	return ok && slices.Contains(held.ids, canonical)
}

func HidesIssue(ctx context.Context, key string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return slices.Contains(held.issues, key)
}

func HidesPathTarget(ctx context.Context, path PathValues) bool {
	return HidesID(ctx, path.PathValue("id")) || HidesIssue(ctx, path.PathValue("key"))
}
