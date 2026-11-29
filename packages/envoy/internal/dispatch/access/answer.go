package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Answer is the membership answer for one project and one person (K3), which the secrets broker is
// to read with a token of its own, outside any transaction, through a route a later slice adds: the
// person's member kind as the answer spells it, whether the rule lets that person see the project,
// the project's Slack channels and when the list changed, and whether it is closed to developer
// boxes. The broker refuses developer-box tokens that list a closing or private project. The
// answer names no repositories. The broker signs in only people of its own sign-in domain, so
// the rule reads a person with no people row as a full member but answers their kind as none.
// With no person, visible reports whether the project is public (projectaccess.Client.States).
// An unknown project is ErrProjectNotFound. A project the person cannot see still answers,
// with visible false.
func Answer(ctx context.Context, q Querier, key, person string) (model.AccessAnswer, error) {
	login := model.CanonicalLogin(person)
	answer := model.AccessAnswer{Person: login}
	err := q.QueryRow(ctx, `
		with person as (
			select (select member_kind from people where email = $2) as member_kind
		)
		select p.key, p.visibility, coalesce(p.owner, ''), coalesce(person.member_kind, 'none'),
			case when $2 = '' then p.visibility = 'public'
			else coalesce(`+store.PersonSeesProjectSQL("$2", "coalesce(person.member_kind, 'full')", "p")+`, false) end,
			p.slack_channels, p.slack_channels_changed_at, `+closedToDeveloperBoxesSQL("p")+`
		from projects p, person
		where p.key = $1
	`, key, login).Scan(&answer.Project, &answer.Visibility, &answer.Owner, &answer.MemberKind, &answer.Visible,
		&answer.SlackChannels, &answer.SlackChannelsChangedAt, &answer.ClosedToDeveloperBoxes)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AccessAnswer{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.AccessAnswer{}, fmt.Errorf("read the membership answer of project %s: %w", key, err)
	}
	return answer, nil
}

// PersonAnswer is one person's member kind as the membership answer spells it, and AsOf, the
// database's now() read in the same statement: the time the answer rests on. Held and NotHeldUntil
// are left for the later slice that holds a person's credentials. Its error names the read that
// failed and never the person, as MemberKind's does.
func PersonAnswer(ctx context.Context, q Querier, person string) (model.PersonAnswer, error) {
	login := model.CanonicalLogin(person)
	var kind string
	var asOf time.Time
	if err := q.QueryRow(ctx, `select coalesce((select member_kind from people where email = $1), ''), now()`, login).Scan(&kind, &asOf); err != nil {
		return model.PersonAnswer{}, fmt.Errorf("read a person's member kind: %w", err)
	}
	answer := model.PersonAnswer{Person: login, MemberKind: kind, AsOf: asOf}
	if model.MemberKind(kind) == model.MemberNone {
		answer.MemberKind = model.MemberAnswerNone
	}
	return answer, nil
}
