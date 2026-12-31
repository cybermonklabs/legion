package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionUseRequired reports whether a request has to wait until the use of its session is recorded: once a person is a
// limited member, or of a kind that this build does not know. A private project alone asks for no record. An entry
// written with a token of one project names that project itself. Only what the same session writes later with a token of
// no project depends on the record, in the export of `envoy-dispatch issue-records`: without it, that entry names the
// session. The answer is not cached.
func SessionUseRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from public.people where member_kind is distinct from 'full')`).Scan(&required)
	})
	return required, err
}
