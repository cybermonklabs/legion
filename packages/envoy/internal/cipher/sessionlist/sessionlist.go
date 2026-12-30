// Package sessionlist holds the one list of projects that a session's connections have at a time. Mail
// is copied by the session's list, so with two at once a program would get mail that it may not see, or
// miss mail that it should get.
package sessionlist

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// Store holds the lists and the looks in the login's database, in the tables of Schema. Looks is whether
// something looks for the connections of a Look: only then a login that Hold refuses asks for one.
// Access is Dispatch's access list, nil on a stack without a Dispatch. Hold stores a list with the writes
// that wait in Writes, and alone where it is nil.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
	Looks  bool
	Access *people.Access
	Writes *logindb.Writes
}

// List is what a session's token may see: the token's project_scope claim as it stands, never its
// OAuth scopes, the keys of its projects, and the person or service behind it (sessionpath.HolderOf).
// The order of Projects and a key named twice say nothing, and nil is the empty list.
//
// Omitted contains verified issuer omissions used only for request comparison, never project rights.
// Member describes effective authority; its empty value is unknown. Changing either without
// changing the requested keys does not establish another request.
// Judged is the hash of the applied access list that judged the sign-in, never a token claim.
type List struct {
	Access   string
	Projects []string
	Identity string
	Omitted  []string
	Member   rights.Member
	Judged   string
}

// Of is the list of a token that is introspected as answer.
func Of(answer oauthwire.Introspection) List {
	return List{Access: answer.ProjectScope, Projects: answer.Projects, Identity: sessionpath.HolderOf(answer.Person, answer.Service)}
}

// The parts of a List that Hold and Differs name, in this order.
const (
	DiffersInProjects = "projects"
	DiffersInAccess   = "access"
	DiffersInIdentity = "identity"
)

var reserveBuild string

var reserve = reserveAfterALogin(reserveBuild)

func reserveAfterALogin(build string) time.Duration {
	if build == "" {
		return sessionpath.ReserveAfterALogin
	}
	d, err := time.ParseDuration(build)
	if err != nil || d <= 0 {
		panic(fmt.Sprintf("sessionlist: reserveBuild %q is not a positive duration", build))
	}
	return d
}

func (s Store) table() string { return pgx.Identifier{s.Schema, "session_lists"}.Sanitize() }

func (l List) projects() []string {
	keys := append([]string{}, l.Projects...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (l List) requested() []string {
	return (rights.Subject{Granted: l.Projects, Omitted: l.Omitted}).Requested()
}

const requestedProjects = `(case when held.requested_stamp = held.stamp then held.requested_projects else held.projects end)`
const effectiveMember = `(case when held.requested_stamp = held.stamp then held.member else '' end)`
const sameRequest = `(held.access = excluded.access and ` + requestedProjects + ` = excluded.requested_projects and held.identity = excluded.identity)`
const same = `(` + sameRequest + ` and held.projects = excluded.projects and ` + effectiveMember + ` = excluded.member)`

func (s Store) holdStatement() string {
	return `with access as (` + people.SelectReading(s.Schema, "$10") + `), stored as (
		insert into ` + s.table() + ` as held (session, id, access, projects, identity, ends_at, requested_projects, member, requested_stamp)
		select $1::text, $2::text, $3::text, $4::text[], $5::text, clock_timestamp() + $6::interval, $7::text[], $8::text, gen_random_uuid()
		where $9::text is null or $9 = (select hash from access)
		on conflict (session) do update set
			id = case when ` + same + ` then held.id else excluded.id end,
			access = excluded.access, projects = excluded.projects, identity = excluded.identity,
			ends_at = case when ` + sameRequest + ` then greatest(held.ends_at, excluded.ends_at) else excluded.ends_at end,
			requested_projects = excluded.requested_projects, member = excluded.member, requested_stamp = excluded.requested_stamp
		where ` + sameRequest + ` or held.ends_at <= clock_timestamp()
			or exists (select from ` + s.looks() + ` look where look.session = held.session and look.stamp = held.stamp and look.finished_at is not null)
		returning id)
		select stored.id, access.* from (values (true)) asked left join stored on true left join access on true`
}

func (s Store) differsStatement() string {
	return `select ` + requestedProjects + ` <> $2, held.access <> $3, held.identity <> $4 from ` + s.table() + ` as held
		where held.session = $1 and held.ends_at > clock_timestamp()`
}

// PrepareHold prepares the statements of Hold and Differs on conn, so that a login waits for one answer a
// statement on it: pgx finds a statement again that was prepared with its text as its name.
func (s Store) PrepareHold(ctx context.Context, conn *pgx.Conn) error {
	for _, statement := range []string{s.holdStatement(), s.differsStatement(), s.refuseStatement()} {
		if _, err := conn.Prepare(ctx, statement, statement); err != nil {
			return fmt.Errorf("sessionlist: prepare the statements of a login: %w", err)
		}
	}
	return nil
}

// Hold stores l as the session's list for lasts and the reserve, and answers its id. The same request
// keeps the later end, and the id too unless Projects or Member have changed: an id names one state of
// what the session may see, so an older label never leads to a newer one. While another request is held,
// Hold stores no list, answers the parts that differ and asks for a Look, or leaves the open one as it is.
// A finished Look lets one other list in, where no login took the held one after its find: the stamp that
// both compare is read from the row that this statement has locked. Hold answers an id, or the parts, or
// an error, and never none of them: where the other list goes between the two statements it starts again,
// until ctx ends.
//
// With Access, a different applied hash stores nothing and answers people.Changed with the current
// reading. The caller judges that reading and retries within its existing sign-in deadline.
func (s Store) Hold(ctx context.Context, session string, l List, lasts time.Duration) (id string, differs []string, err error) {
	for {
		id, err := s.store(ctx, session, l, lasts)
		if err != nil || id != "" {
			return id, nil, err
		}
		differs, err := s.refuse(ctx, session, l)
		if err != nil || differs != nil {
			return "", differs, err
		}
	}
}

func (s Store) store(ctx context.Context, session string, l List, lasts time.Duration) (string, error) {
	projects := l.projects()
	requested := projects
	if len(l.Omitted) != 0 {
		requested = l.requested()
	}
	var judged *string
	if s.Access != nil {
		judged = &l.Judged
	}
	var id *string
	reading := s.Access.Reading()
	write := logindb.Write{
		Table: "session_lists", Session: session, SQL: s.holdStatement(),
		Args: []any{session, logindb.NewID(), l.Access, projects, l.Identity, lasts + reserve, requested, l.Member, judged, reading.Known()},
		Read: logindb.Row(append([]any{&id}, reading.Into()...)...),
	}
	if err := write.Send(ctx, s.Pool, s.Writes); err != nil {
		return "", fmt.Errorf("sessionlist: hold the session's list: %w", err)
	}
	now := reading.State()
	switch {
	case now != nil && now.Unread != nil:
		return "", now.Unread
	case id != nil:
		return *id, nil
	case now != nil && now.Hash != l.Judged:
		return "", &people.Changed{State: *now}
	}
	return "", nil
}

// Differs answers the parts in which l differs from the list that is held now, nil where none is
// held or the same one is.
func (s Store) Differs(ctx context.Context, session string, l List) ([]string, error) {
	return s.differs(ctx, s.differsStatement(), session, l)
}

func (s Store) refuse(ctx context.Context, session string, l List) ([]string, error) {
	ctx, end, err := logindb.Ask(ctx)
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	defer end()
	if !s.Looks {
		return s.Differs(ctx, session, l)
	}
	return s.differs(ctx, s.refuseStatement(), session, l)
}

func (s Store) differs(ctx context.Context, statement, session string, l List) ([]string, error) {
	var projects, access, identity bool
	err := s.Pool.QueryRow(ctx, statement, session, l.requested(), l.Access, l.Identity).Scan(&projects, &access, &identity)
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

// Sweep deletes the lists that are over, the oldest first and at most 10,000. It leaves a row that a login
// has locked to a later sweep: that login can be renewing its list, and a sweep that waits for one row
// while it has others locked could hold up a batch of logins.
func (s Store) Sweep(ctx context.Context) error {
	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select session from `+s.table()+`
		where ends_at <= clock_timestamp() order by ends_at limit $1 for update skip locked)
		delete from `+s.table()+` held using over where held.session = over.session`)
	if err != nil {
		return fmt.Errorf("sessionlist: delete the lists that are over: %w", err)
	}
	return nil
}
