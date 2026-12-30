package sessionlist

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// Held is a session's stored list. The label of each connection that was let in by it is made of ID.
type Held struct {
	Session string
	ID      string
	List    List
}

// Subject is the authority that the list was held with. The member kind and the hold belong to each
// connection of the session, so it has neither.
func (l List) Subject() rights.Subject {
	var person, service string
	switch kind, identity, _ := strings.Cut(l.Identity, ":"); kind {
	case "person":
		person = identity
	case "service":
		service = identity
	}
	return sessionpath.SubjectOf(person, service, l.Access, l.Projects)
}

// ReadHeld answers every stored list as tx sees it, one for each session, whatever its number of
// connections. It locks none.
func (s Store) ReadHeld(ctx context.Context, tx pgx.Tx) ([]Held, error) {
	rows, err := tx.Query(ctx, `select held.session, held.id, held.access, held.projects, held.identity from `+s.table()+` held order by held.session`)
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the held lists: %w", err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Held, error) {
		var h Held
		err := row.Scan(&h.Session, &h.ID, &h.List.Access, &h.List.Projects, &h.List.Identity)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the held lists: %w", err)
	}
	return held, nil
}
