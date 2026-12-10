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

// Answer reads the membership answer for one project and one person (K3). The secrets broker
// reads it with a token of its own. The answer includes the person's member kind, whether they
// can see the project, the project's Slack channels, when that list last changed, and whether
// the project is closed to developer boxes: the broker refuses developer-box tokens that list a
// closing or private project.
// It names no repositories. A person without a people row reads as a full member, as at the
// broker, which signs in only people of its own domain. The answer still names their kind none.
// Without a person, the rule makes visible true only for a public project, as the broker reads it
// (projectaccess.Client.States). An unknown project is ErrProjectNotFound; a project the person
// cannot see still answers, with visible false.
func Answer(ctx context.Context, q store.Queryer, key, person string) (model.AccessAnswer, error) {
	login := model.CanonicalLogin(person)
	answer := model.AccessAnswer{Person: login}
	err := q.QueryRow(ctx, `
		with person as (
			select (select member_kind from people where email = $2) as member_kind
		)
		select p.key, p.visibility, coalesce(p.owner, ''), coalesce(person.member_kind, 'none'),
			case when $2 = '' then p.visibility = 'public'
			else coalesce(`+store.PersonSeesProjectSQL("$2", "coalesce(person.member_kind, 'full')", "p")+`, false) end,
			p.slack_channels, p.slack_channels_changed_at, `+ClosedToDeveloperBoxesSQL("p")+`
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
