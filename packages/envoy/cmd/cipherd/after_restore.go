package main

import (
	"context"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

const afterRestoreCommand = "after-restore"

// restoredAccess is what a restored database holds that would let somebody in who has lost the access
// since the backup, with the statement that takes it away. The answers that refuse somebody stay: they
// are the only thing that keeps a person out while Dispatch cannot be asked. The launcher credentials
// stay too, since each token from them is made only after Dispatch was asked, and with them their
// refresh tokens: a refresh with one that has ended counts as a reuse and ends the credential.
var restoredAccess = []struct{ taken, statement string }{
	{"access tokens ended", `update oauth_access_tokens set active = false where active`},
	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
	{"result grants deleted", `delete from result_grants`},
	{"approve grants deleted", `delete from approve_grants`},
	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
	{`kept answers "not held" deleted`, `delete from person_standing where not held`},
	{"kept answers about projects deleted", `delete from project_standing`},
}

// afterRestore takes the restored access away, all of it or nothing, before the first broker starts on
// a restored database. Dispatch tells the broker of a loss once, so a loss from after the backup is
// known to no one here.
func afterRestore(ctx context.Context, stdout, stderr io.Writer) int {
	st, database, code := commandStore(ctx, afterRestoreCommand, stderr)
	if st == nil {
		return code
	}
	defer st.Close()
	taken := make([]int64, len(restoredAccess))
	err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
		for i, access := range restoredAccess {
			tag, err := tx.Exec(ctx, access.statement)
			if err != nil {
				return fmt.Errorf("%s: %w", access.taken, err)
			}
			taken[i] = tag.RowsAffected()
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: nothing was changed: %v\n", afterRestoreCommand, database, err)
		return exitUnknown
	}
	for i, access := range restoredAccess {
		fmt.Fprintf(stdout, "%s: %d\n", access.taken, taken[i])
	}
	return 0
}
