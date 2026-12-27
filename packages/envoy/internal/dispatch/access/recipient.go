package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecipientAccessRequired reports whether the deployment currently has any private project or
// restricted member, without caching.
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (select 1 from public.projects where visibility = 'private')
				or exists (select 1 from public.people where member_kind = 'restricted')
		`).Scan(&required)
	})
	return required, err
}
