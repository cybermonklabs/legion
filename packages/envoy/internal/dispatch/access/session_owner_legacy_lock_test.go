package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/accessrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const previousSessionOwnersExclusive = `select count(pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext(lost.login)))
		from (select distinct tied.login from unnest($1::text[]) as tied (login) order by tied.login offset 0) as lost`

func TestSessionOwnerLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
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
			Previous:   previousSessionOwnersExclusive,
			Args:       []any{[]string{carol}},
			Current:    currentExclusive,
			Bindings:   storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast | storetest.LegacyTextArrayUnnest,
		},
		{
			Name:       "TieSession against previous exclusive",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/store/accessrule/access_rule.go:lockSessionOwnersSQL",
			Previous:   previousSessionOwnersExclusive,
			Args:       []any{[]string{carol}},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				if _, err := TieSessionIn(ctx, tx, "ses_mixed_release", carol, ProofHeld); err != nil {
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

func TestSessionOwnersTakeDistinctLoginsInEarlierOrder(t *testing.T) {
	t.Parallel()
	t.Log("previous production statement: 854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/store/accessrule/access_rule.go:lockSessionOwnersSQL")
	for _, binding := range []string{"ordinary", "public text-array unnest"} {
		t.Run(binding, func(t *testing.T) {
			database := storetest.Open(t)
			prefix := ""
			if binding == "public text-array unnest" {
				database = storetest.WithLegacyTextArrayUnnest(t, database)
				prefix = "legacy:"
			}
			for _, currentGates := range []bool{false, true} {
				t.Run(fmt.Sprintf("current-gates=%t", currentGates), func(t *testing.T) {
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					previous := func(ctx context.Context, tx pgx.Tx, logins []string) error {
						_, err := tx.Exec(ctx, previousSessionOwnersExclusive, logins)
						return err
					}
					current := func(ctx context.Context, tx pgx.Tx, logins []string) error {
						return accessrule.RecordReachedProjects(ctx, tx, []string{"PRIV"}, logins)
					}
					hold, wait := previous, current
					if currentGates {
						hold, wait = current, previous
					}
					type gate struct {
						raw      string
						login    string
						identity string
						hash     int32
						tx       pgx.Tx
					}
					var gates []gate
					for _, raw := range []string{carol, "dave@example.com", alice, bob} {
						gate := gate{raw: raw, login: prefix + raw}
						if err := database.Pool.QueryRow(ctx, `
							select pg_catalog.format('%s:%s:2',
								pg_catalog.hashtext('dispatch-session-owner')::pg_catalog.int8 & 4294967295,
								pg_catalog.hashtext($1::pg_catalog.text)::pg_catalog.int8 & 4294967295),
								pg_catalog.hashtext($1::pg_catalog.text)
						`, gate.login).Scan(&gate.identity, &gate.hash); err != nil {
							t.Fatal(err)
						}
						gates = append(gates, gate)
					}
					slices.SortFunc(gates, func(a, b gate) int { return strings.Compare(a.login, b.login) })
					var hashes []int32
					var identities []string
					for _, gate := range gates {
						hashes = append(hashes, gate.hash)
						identities = append(identities, gate.identity)
					}
					if slices.IsSorted(hashes) {
						t.Fatalf("the resolved login order must differ from hash order: %v", hashes)
					}
					slices.Sort(identities)
					if len(slices.Compact(identities)) != len(gates) {
						t.Fatalf("the distinct logins must have distinct advisory identities: %v", identities)
					}
					for index := range gates {
						tx, err := database.Pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = tx.Rollback(context.Background()) }()
						gates[index].tx = tx
						if err := hold(ctx, tx, []string{gates[index].raw}); err != nil {
							t.Fatal(err)
						}
						if got := sessionOwnerAdvisoryIdentities(t, tx, store.BackendPID(tx), true); !slices.Equal(got, []string{gates[index].identity}) {
							t.Fatalf("the gate for %s holds %v, want only two-int4 identity %s", gates[index].login, got, gates[index].identity)
						}
					}
					waiter, err := storetest.SingleConnection(t, database).Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = waiter.Rollback(context.Background()) }()
					pid := store.BackendPID(waiter)
					done := make(chan error, 1)
					exited := make(chan struct{})
					go func() {
						defer close(exited)
						done <- wait(ctx, waiter, []string{"dave@example.com", bob, alice, carol, bob, "dave@example.com"})
					}()
					defer func() {
						cancel()
						for _, gate := range gates {
							_ = gate.tx.Rollback(context.Background())
						}
						<-exited
					}()
					var want []string
					var released string
					for _, gate := range gates {
						waiting := testwait.UntilBeforeAnswer(t, "the bulk owner lock to request its next identity", "the bulk owner lock", done, func() ([]string, bool) {
							pending := sessionOwnerAdvisoryIdentities(t, gate.tx, pid, false)
							return pending, len(pending) != 0 && !slices.Contains(pending, released)
						})
						if !slices.Equal(waiting, []string{gate.identity}) {
							t.Fatalf("the waiter for %s requests %v, want only two-int4 identity %s", gate.login, waiting, gate.identity)
						}
						if got := sessionOwnerAdvisoryIdentities(t, gate.tx, pid, true); !slices.Equal(got, want) {
							t.Fatalf("the waiter holds %v before login %s, want only earlier identities %v", got, gate.login, want)
						}
						if err := gate.tx.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
						want = append(want, gate.identity)
						slices.Sort(want)
						released = gate.identity
					}
					if err := testwait.Receive(t, "the bulk owner lock after every login gate releases", done); err != nil {
						t.Fatal(err)
					}
					if got := sessionOwnerAdvisoryIdentities(t, waiter, pid, true); !slices.Equal(got, want) {
						t.Fatalf("the completed waiter holds %v, want distinct two-int4 identities %v", got, want)
					}
					if err := waiter.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func sessionOwnerAdvisoryIdentities(t *testing.T, observer pgx.Tx, pid uint32, granted bool) []string {
	t.Helper()
	rows, err := observer.Query(t.Context(), `
		select pg_catalog.format('%s:%s:%s', classid, objid, objsubid) collate "C" as identity
		from pg_catalog.pg_locks
		where pid = $1 and locktype = 'advisory' and granted = $2
		order by identity
	`, pid, granted)
	if err != nil {
		t.Fatal(err)
	}
	identities, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return identities
}
