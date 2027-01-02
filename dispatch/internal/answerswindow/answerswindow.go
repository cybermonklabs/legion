package answerswindow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
)

const personWordsEvent = `e.actor->>'kind' = 'user' and e.type in ` + model.PersonWordsEventTypesSQL

var DeliveredPersonEvent = personWordsEvent + `
	  and exists (select 1 from unnest(e.published_destinations) reached (topic)
	              where ` + subjectnames.AgentSessionSQL("reached.topic") + ` is not null)`

const Length = 72 * time.Hour

func startQuery(deliveries string) string {
	return `
	select max(e.created_at) - ` + fmt.Sprintf("interval '%d seconds'", int64(Length/time.Second)) + `
	from ` + deliveries + ` e
	where ` + DeliveredPersonEvent
}

// SessionsQuery counts each session's deliveries in the window that starts at $1 and before it, from deliveries, which
// is what EventDeliveryRelation names.
func SessionsQuery(deliveries string) string {
	return `
	select reached.session,
	       count(*) filter (where e.created_at >= $1),
	       count(*) filter (where e.created_at < $1)
	from ` + deliveries + ` e
	cross join lateral (
	    select distinct ` + subjectnames.AgentSessionSQL("d.topic") + ` as session
	    from unnest(e.published_destinations) d (topic)
	) reached
	where ` + personWordsEvent + `
	  and reached.session is not null
	group by 1
	order by 1`
}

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
	deliveries, err := EventDeliveryRelation(ctx, q)
	if err != nil {
		return Subjects{}, err
	}
	var since *time.Time
	if err := q.QueryRow(ctx, startQuery(deliveries)).Scan(&since); err != nil {
		return Subjects{}, fmt.Errorf("read the answers window's start: %w", err)
	}
	if since == nil {
		return subjects, nil
	}
	subjects.Since = since.UTC()
	rows, err := q.Query(ctx, SessionsQuery(deliveries), subjects.Since)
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

// EventDeliveryRelation names the relation of q's database that holds each event's delivery values under the names of
// the event's own columns: the view event_delivery, or events itself in the schema of a release from before that view.
func EventDeliveryRelation(ctx context.Context, q store.Queryer) (string, error) {
	var view bool
	if err := q.QueryRow(ctx, `select to_regclass('public.event_delivery') is not null`).Scan(&view); err != nil {
		return "", fmt.Errorf("look for the view event_delivery: %w", err)
	}
	if view {
		return "event_delivery", nil
	}
	return "events", nil
}
