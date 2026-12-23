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

func Answer(ctx context.Context, q store.Queryer, key, person string) (model.AccessAnswer, error) {
	login := model.CanonicalLogin(person)
	answer := model.AccessAnswer{Person: login}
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
		return model.AccessAnswer{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.AccessAnswer{}, fmt.Errorf("read the membership answer of project %s: %w", key, err)
	}
	return answer, nil
}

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
