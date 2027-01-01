package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/accessrule"
)

// loseProjects records what the write that tx made took from people: each project of keys that one of them
// no longer sees stays on the sessions tied to them that can have reached it
// (accessrule.RecordReachedProjects), and the secrets broker gets a note of it (noteLostProject).
func loseProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if err := accessrule.RecordReachedProjects(ctx, tx, keys, people); err != nil {
		return err
	}
	for _, key := range keys {
		if err := noteLostProject(ctx, tx, key, people); err != nil {
			return err
		}
	}
	return nil
}

// noteLostProject writes a note for the secrets broker of each of people who does not see project key
// after the write that tx made. A person with no people row is judged as a full member, as Answer
// judges them for the broker.
func noteLostProject(ctx context.Context, tx pgx.Tx, key string, people []string) error {
	if _, err := tx.Exec(ctx, `
		insert into access_losses (person, project)
		select lost.person, p.key
		from projects p cross join unnest($2::text[]) lost(person)
		left join people known on known.email = lost.person
		where p.key = $1 and not coalesce(`+
		accessrule.PersonSeesProjectSQL("lost.person", "coalesce(known.member_kind, 'full')", "p")+`, false)
	`, key, people); err != nil {
		return fmt.Errorf("note who lost project %s: %w", key, err)
	}
	return nil
}

// noteLimited writes a note for the secrets broker that login became a restricted member. The broker
// has to know it also where login lost no project: a token of a full member can name none.
func noteLimited(ctx context.Context, tx pgx.Tx, login string) error {
	if _, err := tx.Exec(ctx, `insert into access_losses (person, limited) values ($1, true)`, login); err != nil {
		return fmt.Errorf("note a member made restricted: %w", err)
	}
	return nil
}

// noteTurnedPrivate writes a note for the secrets broker that project key is private from now on, for
// everybody: a token from before that can name it.
func noteTurnedPrivate(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `insert into access_losses (project) values ($1)`, key); err != nil {
		return fmt.Errorf("note that project %s turned private: %w", key, err)
	}
	return nil
}
