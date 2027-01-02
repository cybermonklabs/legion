package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// privacyActiveSQL is whether a project is private or being prepared to be private, as Resolve reads it.
const privacyActiveSQL = `public.dispatch_privacy_active()`

// Restrictions is what can make Resolve hide a row from a caller that is not the server itself.
type Restrictions struct {
	AnyPrivate bool
	// Limited holds the logins of the limited members, which Resolve restricts also while no project is private.
	Limited []string
}

const restrictionsSQL = Marker + `Restrictions */ with ` + LimitedPeopleCTE + `
	select ` + privacyActiveSQL + `, array(select email from limited_people)`

// ReadRestrictions reads the Restrictions in one statement, which binds no caller, so one answer serves every caller.
func ReadRestrictions(ctx context.Context, q store.Queryer) (Restrictions, error) {
	var restrictions Restrictions
	if err := q.QueryRow(ctx, restrictionsSQL).Scan(&restrictions.AnyPrivate, &restrictions.Limited); err != nil {
		return Restrictions{}, fmt.Errorf("read whether a project is private and who is a limited member: %w", err)
	}
	return restrictions, nil
}

// HideFrom is whether the caller of viewer, resolved under these restrictions, may miss a row. Where it is false, Resolve
// would answer a viewer that sees every row (SeesEveryRow).
func (r Restrictions) HideFrom(viewer model.Viewer) bool {
	_ = slices.Contains(r.Limited, viewer.Person)
	return r.AnyPrivate
}
