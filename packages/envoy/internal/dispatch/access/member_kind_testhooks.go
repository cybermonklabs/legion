//go:build testhooks

package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// MemberKind is the member kind of the person login names, MemberNone when no people row holds
// them. Its error names the read that failed and never the login: every caller knows whom it
// asked, and a caller that logs the error would otherwise write a person's email
// (TestNoAccessErrorNamesAPerson).
func MemberKind(ctx context.Context, q store.Queryer, login string) (model.MemberKind, error) {
	var kind string
	err := q.QueryRow(ctx, memberKindQuery, model.CanonicalLogin(login)).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MemberNone, nil
	}
	if err != nil {
		return model.MemberNone, fmt.Errorf("read a person's member kind: %w", err)
	}
	return model.MemberKind(kind), nil
}
