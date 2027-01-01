package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
)

const MaxKeptMissingProjects = 10_000

const keepProjectStandingSQL = `insert into project_standing (person, project, visibility, visible, asked_at) values ($1, $2, nullif($3, ''), $4, $5)
	on conflict (person, project) do update set visibility = excluded.visibility, visible = excluded.visible, asked_at = excluded.asked_at
	where project_standing.asked_at < excluded.asked_at`

// endOlderAnswersSQL locks the people's answers in the order in which a loss of the project locks them
// (oauthstore's hideLostProjects), so that the two never wait for each other.
const endOlderAnswersSQL = `with older as materialized (select person from project_standing
		where project = $1 and person <> '' and asked_at < $2 order by person for update)
	delete from project_standing kept using older where kept.project = $1 and kept.person = older.person`

// keepThatItExistsSQL keeps that a project exists, and whether it is public, in the row that also answers a
// question without a person. A new row shows the project to no such question, since the loss that overtook
// the yes can be the one that made the project private. An older one goes on showing a public project: a
// loss of the project would have hidden it by now.
const keepThatItExistsSQL = `insert into project_standing (person, project, visibility, visible, asked_at) values ('', $1, $2, false, $3)
	on conflict (person, project) do update set visibility = excluded.visibility,
		visible = project_standing.visible and excluded.visibility = 'public', asked_at = excluded.asked_at
	where project_standing.asked_at < excluded.asked_at
		or (project_standing.visibility is null and project_standing.asked_at = excluded.asked_at)`

// endOldestMissingSQL ends the oldest answers that there is no such project, past the $1 newest. It skips one
// that is locked, which the next such answer ends: whoever holds it can wait for the rows of the project
// that this transaction has just written.
const endOldestMissingSQL = `with beyond as materialized (
		select project from project_standing where person = '' and visibility is null
		order by asked_at desc, project desc offset $1),
	free as materialized (
		select missing.project from project_standing missing join beyond on beyond.project = missing.project
		where missing.person = '' and missing.visibility is null
			and not exists (select 1 from project_standing hidden
				where hidden.project = missing.project and hidden.person <> '' and hidden.asked_at < missing.asked_at)
		for update of missing skip locked)
	delete from project_standing missing using free where missing.project = free.project and missing.person = ''`

// KeepProjectStanding keeps Dispatch's answer for person and project, which was asked for when their
// counts were counts. An answer that shows the project, and one that there is none, which hides nothing,
// it keeps only while they still are those: a loss can have hidden the project since, by a row with an
// older time. Else it answers accesscount.ErrMoved, and keeps of a yes only that the project exists and
// whether it was public, which no loss takes back.
func (s *Store) KeepProjectStanding(ctx context.Context, person, project string, standing ProjectStanding, counts accesscount.Counts) error {
	if standing.Visible {
		return s.keepShownProject(ctx, person, project, standing, counts)
	}
	if standing.Visibility != "" {
		_, err := s.Pool.Exec(ctx, keepProjectStandingSQL, person, project, standing.Visibility, standing.Visible, standing.AskedAt)
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if moved, err := overtaken(ctx, tx, person, project, counts); err != nil {
			return err
		} else if moved {
			return accesscount.ErrMoved
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, keepMissingProjectLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, keepProjectStandingSQL, "", project, "", false, standing.AskedAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, endOlderAnswersSQL, project, standing.AskedAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, endOldestMissingSQL, MaxKeptMissingProjects)
		return err
	})
}

// overtaken says whether access was lost since the counts of the question about project were counts. Its
// caller runs it before it touches a row, as a loss raises the counts before it does.
func overtaken(ctx context.Context, tx pgx.Tx, person, project string, counts accesscount.Counts) (bool, error) {
	names := accesscount.Question(project, person)
	now, err := accesscount.Share(ctx, tx, names)
	return slices.ContainsFunc(names, func(name accesscount.Name) bool { return now[name] != counts[name] }), err
}

func (s *Store) keepShownProject(ctx context.Context, person, project string, standing ProjectStanding, counts accesscount.Counts) error {
	moved := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) (err error) {
		if moved, err = overtaken(ctx, tx, person, project, counts); err != nil {
			return err
		}
		if moved {
			_, err := tx.Exec(ctx, keepThatItExistsSQL, project, standing.Visibility, standing.AskedAt)
			return err
		}
		_, err = tx.Exec(ctx, keepProjectStandingSQL, person, project, standing.Visibility, standing.Visible, standing.AskedAt)
		return err
	})
	if err == nil && moved {
		return accesscount.ErrMoved
	}
	return err
}

const keepMissingProjectLock = "project-standing:missing"

type ProjectStanding struct {
	Visibility string
	Visible    bool
	AskedAt    time.Time
}

func (s *Store) KeptProjectStanding(ctx context.Context, person, project string) (standing ProjectStanding, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `select coalesce(last.visibility, ''), last.visible, last.asked_at from (
			select visibility, visible, asked_at from project_standing
			where project = $2 and (person = $1 or (person = '' and visibility is null))
			order by asked_at desc limit 1) last
		where not exists (
			select 1 from project_standing later
			where later.project = $2 and later.asked_at >= last.asked_at
				and case when last.visibility is null then later.visibility is not null
					when last.visibility = 'public' then later.visibility = 'private'
					else false end)`, person, project).Scan(&standing.Visibility, &standing.Visible, &standing.AskedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProjectStanding{}, false, nil
	}
	if err != nil {
		return ProjectStanding{}, false, err
	}
	return standing, true, nil
}
