package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// HandTo asks another person an open ask. The ask names no person where the assignee of its
// issue is asked, since that is who an ask of the issue waits on. A person is asked now, so the
// hand-on clears the turn a question opened on for agents (asks.turn); a reply's turn stays. It fails
// with Unread where the person does not read the ask's project.
func HandTo(ctx context.Context, u *Unsent, lock store.OwnerLock, id, login string, who model.Actor) (Ask, *Event, error) {
	current, err := u.take(ctx, lock, id, true)
	if err != nil {
		return Ask{}, nil, err
	}
	var waitedOn string
	var assignee *string
	var now time.Time
	var everyoneReads bool
	if err := u.writes.Tx().QueryRow(ctx, `
		select `+rows.AskedOfPersonExpression+`, i.assignee, now(), `+EveryoneReadsSQL+`
		from asks a`+rows.AskedOfPersonJoins+`
		where a.id = $1
	`, id).Scan(&waitedOn, &assignee, &now, &everyoneReads); err != nil {
		return Ask{}, nil, fmt.Errorf("read who ask %s waits on: %w", id, err)
	}
	if !everyoneReads {
		asked := current.ask
		asked.AskedOf = &login
		if err := RefuseUnread(ctx, u.writes.Tx(), asked); err != nil {
			return Ask{}, nil, err
		}
	}
	handedOnBy := model.CanonicalLogin(who.ID)
	next := current
	next.ask.AskedOf, next.ask.AskedOfBy, next.ask.AskedOfAt = &login, &handedOnBy, &now
	if assignee != nil && *assignee == login {
		next.ask.AskedOf = nil
	}
	if err := u.queueOpen(ctx, "hand on", id, `
		update asks set asked_of = $2, asked_of_by = $3, asked_of_at = $4, turn = null where id = $1 and state = '`+rows.StateOpen+`'
	`, next.ask.AskedOf, handedOnBy, now); err != nil {
		return Ask{}, nil, err
	}
	u.change(next)
	ask := next.whole()
	payload := model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, current.scope)
	payload.ThreadLogins = events.MovedLogins(nil, waitedOn, login)
	return ask, handOut(u, ask, model.AskAskedOf, who, payload, Event{}), nil
}
