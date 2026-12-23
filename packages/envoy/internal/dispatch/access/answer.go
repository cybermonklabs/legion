package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// Answer is the membership answer for one project and one person (K3), which the secrets broker
// reads with a token of its own, outside any transaction, through GET
// /api/v1/projects/{key}/membership: the person's member kind as the answer spells it, whether the rule
// lets that person see the project, and the project's Slack channels with when that list last
// changed. It names no repositories. A person no people row holds reads as the broker reads them,
// a full member, since the broker signs in only people of its own sign-in domain; the answer still
// names their kind none. A question naming no person reads as the rule reads a viewer with no
// person: it sees the project only when the project is public, so visible says whether it is, as
// the broker reads it (projectaccess.Client.States). An unknown project is ErrProjectNotFound; a
// project the person cannot see still answers, with visible false. A project with no state row is
// ErrProjectVisibilityStateMissing.
func Answer(ctx context.Context, q store.Queryer, key, person string) (model.AccessAnswer, error) {
	login := model.CanonicalLogin(person)
	answer := model.AccessAnswer{Person: login}
	var closing *bool
	var revision *int64
	err := q.QueryRow(ctx, `
		with person as (
			select (select member_kind from people where email = $2) as member_kind
		)
		select p.key, p.visibility, coalesce(p.owner, ''), coalesce(person.member_kind, 'none'),
			case when $2 = '' then p.visibility = 'public'
			else coalesce(`+accessrule.PersonSeesProjectSQL("$2", "coalesce(person.member_kind, 'full')", "p")+`, false) end,
			p.slack_channels, p.slack_channels_changed_at, s.closing, s.visibility_revision
		from projects p
		cross join person
		left join project_visibility_states s on s.project_key = p.key
		where p.key = $1
	`, key, login).Scan(&answer.Project, &answer.Visibility, &answer.Owner, &answer.MemberKind, &answer.Visible,
		&answer.SlackChannels, &answer.SlackChannelsChangedAt, &closing, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AccessAnswer{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.AccessAnswer{}, fmt.Errorf("read the membership answer of project %s: %w", key, err)
	}
	if closing == nil || revision == nil {
		return model.AccessAnswer{}, fmt.Errorf("%w: %s", ErrProjectVisibilityStateMissing, key)
	}
	answer.Closing, answer.VisibilityRevision = *closing, *revision
	return answer, nil
}

// PersonAnswer is one person's member kind as the membership answer spells it, and AsOf, the
// database's now() read in the same statement: the time the answer rests on. Held and NotHeldUntil
// are the route's to set (api's access_answer.go). Its error names the read that failed and never
// the person, as MemberKind's does.
func PersonAnswer(ctx context.Context, q store.Queryer, person string) (model.PersonAnswer, error) {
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
