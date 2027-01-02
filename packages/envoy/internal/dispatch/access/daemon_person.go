package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// DaemonPersonNotListed is the refusal of a switch to private that would leave out Person, for whom the project's Legion
// daemon signs in.
type DaemonPersonNotListed struct{ Person string }

func (e *DaemonPersonNotListed) Error() string {
	return "this project's Legion daemon signs in for a person who is neither the project's owner nor on its list"
}

// ReadDaemonPersonLeftOut answers the newest person for whom the Legion daemon of the private project key signed in, where
// that person is neither its owner nor on its list, and "" where nobody is left out. The secrets broker gives the daemon
// no new token while that person does not see the project.
func ReadDaemonPersonLeftOut(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var person string
	err := store.AsOwner(ctx, tx, store.OwnerManagesProjectAccess, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			select daemon.login
			from projects p, (select login from (`+newestSessionOwners("$2")+`) newest order by login limit 1) daemon
			where p.key = $1 and (`+accessrule.PersonSeesProjectSQL("daemon.login", "'full'", "p")+`) is not true
		`, key, contracts.LegionDaemonSessionPrefix+key).Scan(&person)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read for whom the Legion daemon of project %s signs in: %w", key, err)
	}
	return person, nil
}
