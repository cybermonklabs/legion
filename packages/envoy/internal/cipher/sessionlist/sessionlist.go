// Package sessionlist holds the one list of projects that a session's connections have at a time. Mail
// is copied by the session's list, so with two at once a program would get mail that it may not see, or
// miss mail that it should get.
package sessionlist

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store holds the lists in the login's database, in the table of Schema.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
}

// List is what a session's token may see: the token's project_scope claim as it stands, never its
// OAuth scopes, the keys of its projects, and the person or service behind it (sessionpath.HolderOf).
// The order of Projects and a key named twice say nothing, and nil is the empty list.
type List struct {
	Access   string
	Projects []string
	Identity string
}

// The parts of a List that Hold and Differs name, in this order.
const (
	DiffersInProjects = "projects"
	DiffersInAccess   = "access"
	DiffersInIdentity = "identity"
)

// The linker sets reserveBuild in a test build, so that a test need not wait that long.
var reserveBuild = "2m"

// The login ends by the hub's clock and lasts is counted by the auth service's, so a list is held for
// reserve after the login's end.
var reserve = parseReserve(reserveBuild)

func parseReserve(value string) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		panic(fmt.Sprintf("sessionlist: reserveBuild %q is not a positive duration", value))
	}
	return d
}

func (s Store) table() string { return pgx.Identifier{s.Schema, "session_lists"}.Sanitize() }

// projects is never nil: a nil slice is stored as null, which the column refuses.
func (l List) projects() []string {
	keys := append([]string{}, l.Projects...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

const same = `(held.access = excluded.access and held.projects = excluded.projects and held.identity = excluded.identity)`

// Hold stores l as the session's list for lasts and the reserve, and answers its id. The same list
// keeps its id and the later end. While another list is held, Hold stores nothing and answers the
// parts that differ. It answers an id, or the parts, or an error, and never none of them: where the
// other list goes between the two statements it starts again, until ctx ends.
func (s Store) Hold(ctx context.Context, session string, l List, lasts time.Duration) (id string, differs []string, err error) {
	for {
		id, err := s.store(ctx, session, l, lasts)
		if err != nil || id != "" {
			return id, nil, err
		}
		differs, err := s.Differs(ctx, session, l)
		if err != nil || differs != nil {
			return "", differs, err
		}
	}
}

func (s Store) store(ctx context.Context, session string, l List, lasts time.Duration) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `insert into `+s.table()+` as held (session, id, access, projects, identity, ends_at)
		values ($1, $2, $3, $4, $5, clock_timestamp() + $6::interval)
		on conflict (session) do update set
			id = case when `+same+` then held.id else excluded.id end,
			access = excluded.access, projects = excluded.projects, identity = excluded.identity,
			ends_at = case when `+same+` then greatest(held.ends_at, excluded.ends_at) else excluded.ends_at end
		where `+same+` or held.ends_at <= clock_timestamp()
		returning id`, session, newID(), l.Access, l.projects(), l.Identity, lasts+reserve).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("sessionlist: hold the session's list: %w", err)
	}
	return id, nil
}

// Differs answers the parts in which l differs from the list that is held now, nil where none is
// held or the same one is.
func (s Store) Differs(ctx context.Context, session string, l List) ([]string, error) {
	var projects, access, identity bool
	err := s.Pool.QueryRow(ctx, `select held.projects <> $2, held.access <> $3, held.identity <> $4 from `+s.table()+` as held
		where held.session = $1 and held.ends_at > clock_timestamp()`, session, l.projects(), l.Access, l.Identity).Scan(&projects, &access, &identity)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	var differs []string
	for _, part := range []struct {
		name    string
		differs bool
	}{{DiffersInProjects, projects}, {DiffersInAccess, access}, {DiffersInIdentity, identity}} {
		if part.differs {
			differs = append(differs, part.name)
		}
	}
	return differs, nil
}

func newID() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

const sweepBatch = 1000

// Sweep deletes the lists that are over, the oldest first and at most 10,000. It asks for their end
// once more at the delete: a login can renew its list while the delete waits for the row.
func (s Store) Sweep(ctx context.Context) error {
	for range 10 {
		tag, err := s.Pool.Exec(ctx, `delete from `+s.table()+` where session in (select session from `+s.table()+`
			where ends_at <= clock_timestamp() order by ends_at limit $1) and ends_at <= clock_timestamp()`, sweepBatch)
		if err != nil {
			return fmt.Errorf("sessionlist: delete the lists that are over: %w", err)
		}
		if tag.RowsAffected() < sweepBatch {
			return nil
		}
	}
	return nil
}
