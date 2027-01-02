package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	projectswire "github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// Answer is the membership answer for one project and one person (K3), which the secrets broker
// reads with a token of its own, outside any transaction, through GET
// /api/internal/projects/{key}/membership: the person's member kind as the answer spells it, whether the rule
// lets that person see the project, and the project's Slack channels with when that list last
// changed. It names no repositories. A person no people row holds reads as the broker reads them,
// a full member, since the broker signs in only people of its own sign-in domain; the answer still
// names their kind none. A question naming no person reads as the rule reads a viewer with no
// person: it sees the project only when the project is public, so visible says whether it is, as
// the broker reads it (projectaccess.Client.States). An unknown project is ErrProjectNotFound; a
// project the person cannot see still answers, with visible false.
func Answer(ctx context.Context, q store.Queryer, key, person string) (projectswire.AccessAnswer, error) {
	login := model.CanonicalLogin(person)
	answer := projectswire.AccessAnswer{Person: login}
	err := q.QueryRow(ctx, `
		with person as (
			select (select member_kind from people where email = $2) as member_kind
		)
		select p.key, p.visibility, coalesce(p.owner, ''), coalesce(person.member_kind, 'none'),
			case when $2 = '' then p.visibility = 'public'
			else coalesce(`+accessrule.PersonSeesProjectSQL("$2", "coalesce(person.member_kind, 'full')", "p")+`, false) end,
			p.slack_channels, p.slack_channels_changed_at
		from projects p, person
		where p.key = $1
	`, key, login).Scan(&answer.Project, &answer.Visibility, &answer.Owner, &answer.MemberKind, &answer.Visible,
		&answer.SlackChannels, &answer.SlackChannelsChangedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectswire.AccessAnswer{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return projectswire.AccessAnswer{}, fmt.Errorf("read the membership answer of project %s: %w", key, err)
	}
	return answer, nil
}

// PersonAnswer is one person's member kind as the membership answer spells it, and AsOf, the
// database's now() read in the same statement: the time the answer rests on. Held and NotHeldUntil
// are the route's to set (api's access_answer.go). Its error names the read that failed and never
// the person (TestNoAccessErrorNamesAPerson).
func PersonAnswer(ctx context.Context, q store.Queryer, person string) (projectswire.PersonAnswer, error) {
	login := model.CanonicalLogin(person)
	var kind string
	var asOf time.Time
	if err := q.QueryRow(ctx, `select coalesce((select member_kind from people where email = $1), ''), now()`, login).Scan(&kind, &asOf); err != nil {
		return projectswire.PersonAnswer{}, fmt.Errorf("read a person's member kind: %w", err)
	}
	answer := projectswire.PersonAnswer{Person: login, MemberKind: kind, AsOf: asOf}
	if model.MemberKind(kind) == model.MemberNone {
		answer.MemberKind = model.MemberAnswerNone
	}
	return answer, nil
}
