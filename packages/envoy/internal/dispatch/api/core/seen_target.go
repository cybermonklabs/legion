package core

import (
	"context"
	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var (
	seenAskStatement = `select a.sees from ` + askrows.Sight("$2") + ` a where a.id = $1`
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

func MarkHidden(r *http.Request, ids, issues []string) *http.Request {
	return r.WithContext(access.Hide(r.Context(), ids, issues))
}

// NoThreadText is what a mark's route says of a thread that is not there for its caller.
func NoThreadText(id string) string {
	return "no ask, root comment or root message has the id " + id
}
