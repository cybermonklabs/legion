package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSessionOwnerLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	const previousExclusive = `select count(pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext(lost.login)))
		from (select distinct tied.login from unnest($1::text[]) as tied (login) order by tied.login offset 0) as lost`
	const previousShared = `with locked as (
		select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))
	), written as (
		insert into session_owners (session_id, login)
		select $1, $2 from locked
		where not exists (
			select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
		returning 1
	)
	select count(*), (select ` + events.AnnounceSessionAccess + ` from written limit 1) from written`
	currentExclusive := func(ctx context.Context, tx pgx.Tx) error {
		return accessrule.RecordReachedProjects(ctx, tx, []string{"PRIV"}, []string{carol})
	}
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name:       "exclusive",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/store/accessrule/access_rule.go:lockSessionOwnersSQL",
			Previous:   previousExclusive,
			Args:       []any{[]string{carol}},
			Current:    currentExclusive,
			Bindings:   storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
		{
			Name:       "TieSession against previous exclusive",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/store/accessrule/access_rule.go:lockSessionOwnersSQL",
			Previous:   previousExclusive,
			Args:       []any{[]string{carol}},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				if err := TieSession(ctx, tx, "ses_mixed_release", carol); err != nil {
					return err
				}
				var tied bool
				if err := tx.QueryRow(ctx, `select exists(select from session_owners where session_id = 'ses_mixed_release' and login = $1)`, carol).Scan(&tied); err != nil {
					return err
				}
				if !tied {
					return errors.New("TieSession returned without recording the session's owner")
				}
				return nil
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
		{
			Name:       "previous TieSession against current exclusive",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/access/store.go:TieSession",
			Previous:   previousShared,
			Args:       []any{"ses_previous_release", carol, "dispatch-session-owner"},
			Current:    currentExclusive,
			Bindings:   storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
	})
}
