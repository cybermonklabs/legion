package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AgentStateSuspended is the state that the lists of agents give a session while the owner of its actor holds it
// suspended (POST /api/v2/sessions/owner-record) and the Envoy listener does not list it live.
const AgentStateSuspended = "suspended"

// AgentSuspendedText tells the reader of a list of agents when a session is suspended and who sees it so.
const AgentSuspendedText = "state is suspended for a session whose actor's owner holds it suspended (POST " +
	"/api/v2/sessions/owner-record) while the listener lists it unresponsive or no longer lists it, under the same " +
	"session_id; a live session is live whatever its owner's record says. A suspended row keeps the session's " +
	"registration where that names the projects of the owner's record; otherwise it has the record's title, its " +
	"machine group as host and machine_label, no dir, machine, role or capability, last_seen 0 and from_record true. " +
	"The session's own person sees a suspended session, and another caller only where the owner's record names at " +
	"least one project, each project it names exists, and the caller sees each of them; where the caller does not " +
	"see the owner's record of a suspended session, no row of that session is listed."

// AgentSuspendedSinceText tells the reader of a list of agents what suspended_since holds.
const AgentSuspendedSinceText = "suspended_since is the RFC 3339 time since when a suspended session is suspended, as " +
	"its actor's owner recorded it, and is left out of every other row."

// SuspendedRecord is the owner's record of a suspended session as a list of agents reads it. Shown says whether the
// caller sees the session by that record; where it does not, the record holds the session's id alone.
type SuspendedRecord struct {
	SessionID string
	Shown     bool
	Title     string
	HostLabel string
	Projects  []string
	Since     time.Time
}

// SuspendedRecordShownClause passes an owner's record, a row of owner_session_records named record, to the viewer that
// viewerParam binds: the record's own person, and a viewer for whom a running session's row with the record's
// projects would show (access.RosterFieldsClause), where the record names at least one project and every project it
// names exists. It reads projects, which a request cannot read whole, so it runs as the tables' owner.
func SuspendedRecordShownClause(viewerParam string) string {
	return `(record.person = ` + access.ViewerPerson(viewerParam) + `
		or cardinality(record.projects) > 0
		and not exists (select 1 from unnest(record.projects) as named (key)
			where not exists (select 1 from public.projects known where known.key = named.key))
		and ` + access.RosterFieldsClause("record.session_id", "to_jsonb(record.projects)", viewerParam) + `)`
}

var suspendedRecordsStatement = `
	select record.session_id, judged.shown,
		case when judged.shown then record.title else '' end,
		case when judged.shown then record.host_label else '' end,
		case when judged.shown then record.projects else '{}' end,
		case when judged.shown then record.suspended_since end
	from public.owner_session_records record
	cross join lateral (select coalesce(` + SuspendedRecordShownClause("$1") + `, false) as shown) judged
	where record.state = 'suspended' and ($2::text[] is null or record.session_id = any($2::text[]))`

// SuspendedRecords answers the owner's records of suspended sessions by their ids, those of ids or every one where ids
// is nil, each with whether the caller of ctx sees it, judged by the caller's projects as they stand now.
func (s *Server) SuspendedRecords(ctx context.Context, ids []string) (map[string]SuspendedRecord, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	records := map[string]SuspendedRecord{}
	defer AuthTimeOf(ctx).Span()()
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerListsSuspendedSessions, func(q store.Queryer) error {
		rows, err := q.Query(ctx, suspendedRecordsStatement, access.VisibilityArgument(viewer), ids)
		if err != nil {
			return err
		}
		var record SuspendedRecord
		var since *time.Time
		_, err = pgx.ForEachRow(rows, []any{&record.SessionID, &record.Shown, &record.Title, &record.HostLabel, &record.Projects, &since}, func() error {
			held := record
			held.Projects = slices.Clone(record.Projects)
			if since != nil {
				held.Since = since.UTC()
			}
			records[held.SessionID] = held
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the owners' records of suspended sessions: %w", err)
	}
	return records, nil
}

// SeesSuspendedSession is whether the caller of ctx sees session by the owner's record that holds it suspended.
func (s *Server) SeesSuspendedSession(ctx context.Context, session string) (bool, error) {
	records, err := s.SuspendedRecords(ctx, []string{session})
	return records[session].Shown, err
}

// WithSuspended answers the roster that a list of agents reads, and never stores: r with the owners' records of
// suspended sessions over its rows. A live row stands. A record that the caller sees turns any other row of its
// session suspended, with the row's registration where that names the record's projects and with the record's title
// and machine group where it does not, and lists a session that r does not list. A record that the caller does not
// see takes its session's row out, also from a read of the session by its id (Hides). A roster that is not answered
// stays as it is.
func (r RouteRoster) WithSuspended(records map[string]SuspendedRecord) RouteRoster {
	if !r.Answered || len(records) == 0 {
		return r
	}
	sessions := make([]envoy.Session, 0, len(r.Sessions)+len(records))
	suspended, hidden := map[string]time.Time{}, map[string]bool{}
	for _, session := range r.Sessions {
		record, held := records[session.SessionID]
		switch {
		case !held || session.State == envoy.StateLive:
			sessions = append(sessions, session)
		case !record.Shown:
			hidden[session.SessionID] = true
		default:
			sessions = append(sessions, record.over(session))
			suspended[session.SessionID] = record.Since
		}
	}
	for _, id := range slices.Sorted(maps.Keys(records)) {
		record := records[id]
		switch {
		case r.Lists(id):
		case !record.Shown:
			hidden[id] = true
		default:
			sessions = append(sessions, record.session())
			suspended[id] = record.Since
		}
	}
	listing := buildRouteRoster(sessions)
	listing.Reason, listing.RetryAfter, listing.Err = r.Reason, r.RetryAfter, r.Err
	listing.sight, listing.settled, listing.sent = r.sight, r.settled, r.sent
	listing.suspended, listing.hidden = suspended, hidden
	return listing
}

func (record SuspendedRecord) over(session envoy.Session) envoy.Session {
	registered := []string{}
	if session.Projects != nil {
		registered = slices.Compact(slices.Sorted(slices.Values(*session.Projects)))
	}
	if !slices.Equal(registered, record.Projects) {
		return record.session()
	}
	session.State = AgentStateSuspended
	return session
}

func (record SuspendedRecord) session() envoy.Session {
	return envoy.Session{
		SessionID: record.SessionID, Title: record.Title, Host: record.HostLabel, MachineLabel: record.HostLabel,
		Roles: []string{}, Capabilities: []string{}, State: AgentStateSuspended, FromRecord: true,
	}
}

// SuspendedSince answers since when the owner's record that the roster lists session by holds it suspended, where
// it does.
func (r RouteRoster) SuspendedSince(session string) (time.Time, bool) {
	since, held := r.suspended[session]
	return since, held
}

// Hides is whether a record that the caller does not see holds session suspended, which takes every row of the
// session out of a list of agents.
func (r RouteRoster) Hides(session string) bool { return r.hidden[session] }
