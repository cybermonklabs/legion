package sessionlist

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Look is one look for the connections of a session whose program asks for another list of projects than
// the held one. Each server of the hub is asked two times whether it holds any. Once each has answered
// both times that it holds none, the look is finished, and Hold takes the other list before the held one
// is over, unless a login took the held one after the find.
//
// Generation names this look alone, so that an answer to one from before changes nothing. Age is the time
// since the find, by the database's clock. First and Second are the servers that hold no connection, by
// their answers to each question.
type Look struct {
	Generation    string
	Session       string
	Age           time.Duration
	First, Second []string
}

// Question is one of the two that a Look asks each server.
type Question int

// The two questions. A server is asked the second one only once its answer to the first is stored, so no
// answer counts for both.
const (
	First Question = iota + 1
	Second
)

func (q Question) column() string {
	if q == First {
		return "first_absent"
	}
	return "second_absent"
}

const settle = 5 * time.Second

// Owed answers which of servers have to be asked each question now, the ones again that gave no answer. The
// second one waits for 5 seconds after the find: a login that was judged just before it shows at the hub
// only once the hub has its answer, which is within the hub's auth_timeout.
func (l Look) Owed(servers []string) (first, second []string) {
	for _, server := range servers {
		switch {
		case !slices.Contains(l.First, server):
			first = append(first, server)
		case l.Age >= settle && !slices.Contains(l.Second, server):
			second = append(second, server)
		}
	}
	return first, second
}

func (s Store) looks() string { return pgx.Identifier{s.Schema, "session_list_looks"}.Sanitize() }

func (s Store) refuseStatement() string {
	return `with held as (
			select ` + requestedProjects + ` <> $2 as projects, held.access <> $3 as access, held.identity <> $4 as identity, held.stamp from ` + s.table() + ` as held
			where held.session = $1 and held.ends_at > clock_timestamp()
		), asked as (
			insert into ` + s.looks() + ` as look (session) select $1::text from held where held.projects or held.access or held.identity
			on conflict (session) do update set
				generation = excluded.generation, found_at = null, stamp = null, first_absent = '{}', second_absent = '{}', finished_at = null
			where look.stamp <> (select held.stamp from held)
		)
		select held.projects, held.access, held.identity from held`
}

// OpenLooks answers the looks that are not finished, once it has written down when the new ones were found
// and with which stamp of the held list. It deletes each look that says nothing any more: a login took the
// held list after its find, or that list is over or replaced.
func (s Store) OpenLooks(ctx context.Context) ([]Look, error) {
	if _, err := s.Pool.Exec(ctx, `delete from `+s.looks()+` look where not exists (select from `+s.table()+` held
		where held.session = look.session and held.ends_at > clock_timestamp() and (look.stamp is null or look.stamp = held.stamp))`); err != nil {
		return nil, fmt.Errorf("sessionlist: delete the looks that say nothing any more: %w", err)
	}
	if _, err := s.Pool.Exec(ctx, `update `+s.looks()+` look set found_at = clock_timestamp(), stamp = held.stamp from `+s.table()+` held
		where look.found_at is null and held.session = look.session`); err != nil {
		return nil, fmt.Errorf("sessionlist: find the new looks: %w", err)
	}
	rows, err := s.Pool.Query(ctx, `select generation::text, session, clock_timestamp() - found_at, first_absent, second_absent from `+s.looks()+`
		where found_at is not null and finished_at is null order by session`)
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the open looks: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Look, error) {
		var l Look
		err := row.Scan(&l.Generation, &l.Session, &l.Age, &l.First, &l.Second)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the open looks: %w", err)
	}
	return open, nil
}

// Absent stores that servers answered the look's question, and that they hold no connection of its session.
func (s Store) Absent(ctx context.Context, generation string, asked Question, servers []string) error {
	if _, err := s.Pool.Exec(ctx, `update `+s.looks()+` set `+asked.column()+` = array(select distinct unnest(`+asked.column()+` || $2::text[]))
		where generation = $1`, generation, servers); err != nil {
		return fmt.Errorf("sessionlist: store the servers without a connection: %w", err)
	}
	return nil
}

// EndLook ends the look without a result, also a finished one, since a server showed a connection of its
// session. The next login that Hold refuses asks for a new one.
func (s Store) EndLook(ctx context.Context, generation string) error {
	if _, err := s.Pool.Exec(ctx, `delete from `+s.looks()+` where generation = $1`, generation); err != nil {
		return fmt.Errorf("sessionlist: end a look: %w", err)
	}
	return nil
}

// FinishLooks finishes each look for which all of servers, the servers of the hub, have answered both
// questions.
func (s Store) FinishLooks(ctx context.Context, servers []string) error {
	if _, err := s.Pool.Exec(ctx, `update `+s.looks()+` set finished_at = clock_timestamp()
		where finished_at is null and first_absent @> $1 and second_absent @> $1`, servers); err != nil {
		return fmt.Errorf("sessionlist: finish the looks without a connection: %w", err)
	}
	return nil
}
