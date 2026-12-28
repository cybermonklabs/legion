package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const (
	// usesHeldRetry is how long ApplyPolicyChange waits, holding nothing, before it runs again
	// after errUseHeld, and usesHeldLimit how long it goes on doing so. Each transaction that holds
	// a request or a grant without the policy head is a decision, a cancel or a revoke, which lasts
	// milliseconds once nothing holds the head it waits for.
	usesHeldRetry = 50 * time.Millisecond
	usesHeldLimit = 10 * time.Second
)

// errUseHeld is a request or a grant of a name the change takes away that another transaction holds.
var errUseHeld = errors.New("another transaction holds a request or a grant of a name this change takes away")

// removedNames is each name change takes away, with how: a removed credential, a profile removed
// itself or left by the removal of its credential, and a profile the change moves to another
// credential, which is another profile under the old name. It reads the profiles as they are before
// the change's items are written. A profile written again on its own credential is not one: whether
// its grants stand is the release's to say, from what the row now holds.
func removedNames(ctx context.Context, tx pgx.Tx, change policyrev.PolicyChange) (map[string]string, error) {
	const removed = "removed from the policy"
	names, written := map[string]string{}, make(map[string]string, len(change.Put.Profiles))
	var profiles, credentials []string
	for _, key := range change.Removed {
		switch key.Item {
		case "profile":
			profiles = append(profiles, key.Key)
		case "credential":
			credentials, names[key.Key] = append(credentials, key.Key), removed
		}
	}
	for _, row := range change.Put.Profiles {
		profiles, written[row.Name] = append(profiles, row.Name), row.Credential
	}
	if len(profiles) == 0 && len(credentials) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select name, credential from cedar_profiles
		where removed_revision is null and (name = any($1::text[]) or credential = any($2::text[]))`, profiles, credentials)
	if err != nil {
		return nil, err
	}
	var name, credential string
	_, err = pgx.ForEachRow(rows, []any{&name, &credential}, func() error {
		to, kept := written[name]
		switch {
		case kept && to != credential:
			names[name] = "moved to another credential"
		case !kept || slices.Contains(credentials, credential):
			names[name] = removed
		}
		return nil
	})
	return names, err
}

// The two reads of what a name's removal ends, each with the first of the names it holds. Both read
// the names of a request by request_secrets' primary key, for the few rows that are pending or
// live, since they run while the policy head is held: the aggregate keeps the planner from turning
// them into a read of every request that ever named one.
const (
	pendingUses = `select r.id::text, a.name from requests r
		cross join lateral (select min(s.name) as name from request_secrets s where s.request_id=r.id and s.name = any($1::text[])) a
		where r.state='pending' and a.name is not null order by r.id for no key update of r nowait`
	liveUses = `select g.id::text, a.name from grants g
		cross join lateral (select min(s.name) as name from request_secrets s where s.request_id=g.request_id and s.name = any($1::text[])) a
		where g.revoked_at is null and (g.expires_at is null or g.expires_at > now()) and a.name is not null
		order by g.id for no key update of g nowait`
)

// lockUses locks the rows query reads for names and answers their ids by name, and errUseHeld where
// another transaction holds one of them.
func lockUses(ctx context.Context, tx pgx.Tx, query string, names []string) (map[string][]string, error) {
	uses := map[string][]string{}
	rows, err := tx.Query(ctx, query, names)
	if err == nil {
		var id, name string
		_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error {
			uses[name] = append(uses[name], id)
			return nil
		})
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "55P03" { // lock_not_available, which nowait answers
		return nil, errUseHeld
	}
	return uses, err
}

// endUsesOf ends, as actor, each request that waits for one of names and each live grant of one, in
// the transaction that takes the names away at revision. Each end says which name went and how, and
// names no other of them, since who reads it may not be one who may know of that other. It answers
// the grant-log line of each end, for its caller to log once the transaction has committed.
//
// Its caller holds the policy head. With no names it ends nothing, and takes no lock.
func endUsesOf(ctx context.Context, tx pgx.Tx, names map[string]string, actor string, revision int64) ([]GrantLogEvent, error) {
	if len(names) == 0 {
		return nil, nil
	}
	sorted := slices.Sorted(maps.Keys(names))
	pending, err := lockUses(ctx, tx, pendingUses, sorted)
	if err != nil {
		return nil, err
	}
	live, err := lockUses(ctx, tx, liveUses, sorted)
	if err != nil {
		return nil, err
	}
	var lines []GrantLogEvent
	for _, name := range sorted {
		reason := name + " was " + names[name]
		if len(pending[name]) != 0 {
			end := RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: reason,
				AuditDetail: map[string]any{"reason": reason}, PolicyRevision: revision}
			ended, err := EndPendingRequests(ctx, tx, RequestsByIDs, pending[name], end)
			if err != nil {
				return nil, fmt.Errorf("end the requests that wait for %s: %w", name, err)
			}
			for _, r := range ended {
				lines = append(lines, end.LogEvent(r.EnrollmentID, r.ID))
			}
		}
		if len(live[name]) != 0 {
			ended, err := EndGrants(ctx, tx, live[name], actor, map[string]any{
				"reason": reason, "policy_revision": policyrev.Head{Revision: revision}.RevisionString()})
			if err != nil {
				return nil, fmt.Errorf("end the grants of %s: %w", name, err)
			}
			lines = append(lines, ended...)
		}
	}
	return lines, nil
}
