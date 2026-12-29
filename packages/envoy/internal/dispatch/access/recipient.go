package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecipientAccessRequiredSQL is whether something may be hidden from somebody: a project is private or being made private,
// or a member is restricted. Its statement has to run as the tables' owner.
const RecipientAccessRequiredSQL = `public.dispatch_privacy_active()
				or exists (select 1 from public.people where member_kind is distinct from 'full')`

// RecipientAccessRequired reports whether the deployment currently has a project that is private or
// being made private, or a restricted member, without caching.
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+RecipientAccessRequiredSQL).Scan(&required)
	})
	return required, err
}
