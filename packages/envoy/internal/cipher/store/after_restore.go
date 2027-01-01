package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// restoredRights is what a restored database holds that would let somebody in who has lost the access
// since the backup, with the statement that takes it away. A new kind of token or grant belongs here,
// and so does a kept answer of Dispatch that lets somebody in.
//
// The answers that refuse somebody stay: they are the only thing that keeps a person out while Dispatch
// cannot be asked. The launcher credentials stay too, since each token from them is made only after
// Dispatch was asked, and with them their refresh tokens: a refresh with one that has ended counts as a
// reuse and ends the credential.
var restoredRights = []struct{ what, statement string }{
	{"access tokens ended", `update oauth_access_tokens set active = false where active`},
	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
	{"result grants deleted", `delete from result_grants`},
	{"approve grants deleted", `delete from approve_grants`},
	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
	{`kept answers "not held" deleted`, `delete from person_standing where not held`},
	{"kept answers about projects deleted", `delete from project_standing`},
	// The set of group members a sync told the broker (groups.Directory) goes too: it may list a
	// person a group dropped after the backup, and every decision that names a group reads it. The
	// head forgets the set's as_of, as before any sync, so the set reads as told by no sync
	// (broker_group_members_age_seconds NaN) and the sync's next write is taken whatever its
	// as_of. The revision moves, as it does at each change of the set's content.
	{"group member lists deleted", `delete from group_member_lists`},
	{"group members' set forgotten", `update group_members_head
		set revision = revision + 1, as_of = null, written_at = now(), written_by = 'after-restore'
		where as_of is not null`},
}

// RightsTaken is one kind of right that TakeRestoredRights took away, and of how many rows.
type RightsTaken struct {
	What string
	Rows int64
}

// TakeRestoredRights takes the restored rights away, all of them or none, before the first broker starts
// on a restored database. Dispatch tells the broker of a loss once, so nothing here knows of a loss from
// after the backup.
func (s *Store) TakeRestoredRights(ctx context.Context) ([]RightsTaken, error) {
	taken := make([]RightsTaken, len(restoredRights))
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for i, right := range restoredRights {
			tag, err := tx.Exec(ctx, right.statement)
			if err != nil {
				return err
			}
			taken[i] = RightsTaken{right.what, tag.RowsAffected()}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return taken, nil
}
