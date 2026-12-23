package answerswindow

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const personWordsEvent = `e.actor->>'kind' = 'user' and e.type in ` + model.PersonWordsEventTypesSQL

func sessionOf(topic string) string {
	session := `substring(` + topic + ` from '^` + regexp.QuoteMeta(native.DispatchAgentPrefix) + `(?:_|[A-Z][A-Z0-9]{1,9})\.([-/_=A-Za-z0-9]+)$')`
	return `case
	            when ` + topic + ` like '` + contracts.AgentTopicPrefix + `%' then substr(` + topic + `, length('` + contracts.AgentTopicPrefix + `') + 1)
	            when octet_length(` + session + `) <= ` + fmt.Sprint(native.NativeSessionIDMaxBytes) + ` then ` + session + `
	        end`
}

var DeliveredPersonEvent = personWordsEvent + `
	  and exists (select 1 from unnest(e.published_destinations) reached (topic)
	              where ` + sessionOf("reached.topic") + ` is not null)`

const Length = 72 * time.Hour

var StartQuery = `
	select max(e.created_at) - ` + fmt.Sprintf("interval '%d seconds'", int64(Length/time.Second)) + `
	from events e
	where ` + DeliveredPersonEvent

var SessionsQuery = `
	select reached.session,
	       count(*) filter (where e.created_at >= $1),
	       count(*) filter (where e.created_at < $1)
	from events e
	cross join lateral (
	    select distinct ` + sessionOf("d.topic") + ` as session
	    from unnest(e.published_destinations) d (topic)
	) reached
	where ` + personWordsEvent + `
	  and reached.session is not null
	group by 1
	order by 1`

type Subject struct {
	Session      string
	InWindow     int
	BeforeWindow int
}

func (s Subject) String() string {
	if s.Session == "" {
		return "none: the seed holds no session for it at this scale"
	}
	return fmt.Sprintf("%s with %d deliveries in the window and %d before it", s.Session, s.InWindow, s.BeforeWindow)
}

type Subjects struct {
	Since             time.Time
	Old, Most, Fewest Subject
}

func Read(ctx context.Context, q store.Queryer) (Subjects, error) {
	var subjects Subjects
	var since *time.Time
	if err := q.QueryRow(ctx, StartQuery).Scan(&since); err != nil {
		return Subjects{}, fmt.Errorf("read the answers window's start: %w", err)
	}
	if since == nil {
		return subjects, nil
	}
	subjects.Since = since.UTC()
	rows, err := q.Query(ctx, SessionsQuery, subjects.Since)
	if err != nil {
		return Subjects{}, fmt.Errorf("count the deliveries of each session: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Subject, error) {
		var subject Subject
		return subject, row.Scan(&subject.Session, &subject.InWindow, &subject.BeforeWindow)
	})
	if err != nil {
		return Subjects{}, fmt.Errorf("count the deliveries of each session: %w", err)
	}
	for _, session := range sessions {
		if session.BeforeWindow > subjects.Old.BeforeWindow {
			subjects.Old = session
		}
	}
	for _, session := range sessions {
		if session.Session != subjects.Old.Session && session.InWindow > subjects.Most.InWindow {
			subjects.Most = session
		}
	}
	for _, session := range sessions {
		if session.Session == subjects.Old.Session || session.Session == subjects.Most.Session || session.InWindow == 0 {
			continue
		}
		if subjects.Fewest.Session == "" || session.InWindow < subjects.Fewest.InWindow {
			subjects.Fewest = session
		}
	}
	return subjects, nil
}
