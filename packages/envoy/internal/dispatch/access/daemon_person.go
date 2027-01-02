package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// DaemonPersonNotListed is the refusal of a switch to private that would leave out Person, for whom the project's Legion
// daemon signs in.
type DaemonPersonNotListed struct{ Person string }

func (e *DaemonPersonNotListed) Error() string {
	return "this project's Legion daemon signs in for a person who is neither the project's owner nor on its list"
}

// AddDaemonPerson puts the newest person for whom the Legion daemon of the private project key signed in on its list,
// where that person is neither its owner nor on that list: the secrets broker gives the daemon no new token while they do
// not see the project. It adds consented alone, the person whom the caller agreed to add, and answers DaemonPersonNotListed
// for anybody else. Where nobody is left out it changes nothing, and answers the zero record and the zero event.
func AddDaemonPerson(ctx context.Context, tx pgx.Tx, broker *events.Broker, key, consented string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	person, err := readDaemonPersonLeftOut(ctx, tx, key)
	if err != nil || person == "" {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if person != consented {
		return model.ProjectAccess{}, model.Event{}, &DaemonPersonNotListed{Person: person}
	}
	return AddPrincipal(ctx, tx, broker, key, PrincipalPerson, person, by)
}

func readDaemonPersonLeftOut(ctx context.Context, tx pgx.Tx, key string) (string, error) {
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
