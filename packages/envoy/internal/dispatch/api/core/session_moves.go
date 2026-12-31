package core

import (
	"context"

	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type sessionMoveCurrent struct {
	Sandbox    string    `json:"-" dispatch:"private"`
	Person     string    `json:"-" dispatch:"private"`
	Generation time.Time `json:"-" dispatch:"private"`
}

func CurrentSessionMove(ctx context.Context, q Queryer, session string) (sessionMoveCurrent, error) {
	var current sessionMoveCurrent
	var submicro int16
	err := q.QueryRow(ctx, `
        select sandbox_uid::text, person, generation, generation_submicro from session_moves
        where session_id = $1 and consumed_at is not null
        order by generation desc, generation_submicro desc, consumed_at desc, sandbox_uid desc limit 1`,
		session).Scan(&current.Sandbox, &current.Person, &current.Generation, &submicro)
	if errors.Is(err, pgx.ErrNoRows) {
		return sessionMoveCurrent{}, nil
	}
	current.Generation = current.Generation.Add(time.Duration(submicro))
	return current, err
}

func provesBoxSession(actor model.Actor) bool {
	return actor.Kind == "session" && actor.Proven && actor.Owner != nil && model.CanonicalLogin(*actor.Owner) != "" &&
		actor.Credential != nil && actor.ID != "" && actor.Credential.Session == actor.ID && !actor.Credential.Delegated &&
		!actor.Credential.PersonPod && actor.Credential.BoxMachine != "" &&
		actor.Credential.Holds(model.ScopePerson)
}
