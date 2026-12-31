package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionUseRequired reports whether a request has to wait until the use of its session is recorded: once a person is a
// limited member, or of a kind that this build does not know. A private project alone asks for no record. An agent whose
// first use is missing counts as one of no project until its next use, so the issue records of another project can name
// its session that long. No other answer shows more without the record. The answer is not cached.
func SessionUseRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from public.people where member_kind is distinct from 'full')`).Scan(&required)
	})
	return required, err
}
