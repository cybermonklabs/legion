package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const anyMemberLimitedSQL = `exists (select 1 from public.people where member_kind is distinct from 'full')`

// AnyMemberLimited reports whether the deployment currently has a restricted member, without caching.
func AnyMemberLimited(ctx context.Context, q store.Queryer) (bool, error) {
	var limited bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+anyMemberLimitedSQL).Scan(&limited)
	})
	return limited, err
}

// RecipientAccessRequired reports whether the deployment currently has a project that is private or
// being made private, or a restricted member, without caching.
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select public.dispatch_privacy_active()
				or `+anyMemberLimitedSQL).Scan(&required)
	})
	return required, err
}
