package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The refusals of CreateProject beside ErrOwnerNotAllowed.
var (
	ErrProjectExists = errors.New("a project has this key")
	ErrRankOrderHeld = errors.New("a delivery-rank setting is stored for this key, which no project has")
)

// NewProject is a project to create, whose default assignee becomes its owner.
type NewProject struct {
	Key, Name, DefaultAssignee string
}

// CreatedProject is a project as its create wrote it, with its default assignee in the stored form.
type CreatedProject struct {
	model.Project
	DefaultAssignee string
}

// CreateProject creates a project of the default visibility under its owner lock and appends
// project.created in tx.
func CreateProject(ctx context.Context, tx pgx.Tx, ev *events.Broker, project NewProject, by model.Actor) (CreatedProject, model.Event, error) {
	return createProject(ctx, tx, ev, project, false, by)
}

// ProjectRefusal is the error that CreateProject would refuse project with, read with no lock, and
// nil where it would create the project.
func ProjectRefusal(ctx context.Context, q store.Queryer, project NewProject) error {
	if err := keyRefusal(ctx, q, project.Key, false); err != nil {
		return err
	}
	_, err := OwnerAllowedRead(ctx, q, project.DefaultAssignee)
	return err
}

func keyRefusal(ctx context.Context, q store.Queryer, key string, again bool) error {
	var exists, ranked bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where key = $1), exists (select 1 from project_rank_orders where project_key = $1)
	`, key).Scan(&exists, &ranked); err != nil {
		return fmt.Errorf("read what holds the key %s: %w", key, err)
	}
	switch {
	case exists:
		return fmt.Errorf("%w: %s", ErrProjectExists, key)
	case ranked && !again:
		return fmt.Errorf("%w: %s", ErrRankOrderHeld, key)
	}
	return nil
}

func createProject(ctx context.Context, tx pgx.Tx, ev *events.Broker, project NewProject, again bool, by model.Actor) (CreatedProject, model.Event, error) {
	refused := func(err error) (CreatedProject, model.Event, error) { return CreatedProject{}, model.Event{}, err }
	if err := lockProject(ctx, tx, project.Key); err != nil {
		return refused(err)
	}
	if err := keyRefusal(ctx, tx, project.Key, again); err != nil {
		return refused(err)
	}
	owner, err := OwnerAllowed(ctx, tx, project.DefaultAssignee)
	if err != nil {
		return refused(err)
	}
	insert := `insert into projects (key, name, default_assignee) values ($1, $2, $3)`
	if again {
		insert = `insert into projects (key, name, default_assignee, visibility) values ($1, $2, $3, 'private')`
	}
	var created CreatedProject
	var visibility string
	err = tx.QueryRow(ctx, insert+`
		returning key, name, gated_steps, default_repo, proven_sessions, default_assignee, created_at, visibility
	`, project.Key, project.Name, owner).Scan(
		&created.Key, &created.Name, &created.GatedSteps, &created.DefaultRepo, &created.ProvenSessions, &created.DefaultAssignee, &created.CreatedAt, &visibility)
	if store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		return refused(fmt.Errorf("%w: %s", ErrProjectExists, project.Key))
	}
	if err != nil {
		return refused(fmt.Errorf("create project %s: %w", project.Key, err))
	}
	if _, err := tx.Exec(ctx, `insert into project_rank_orders (project_key) values ($1) on conflict do nothing`, created.Key); err != nil {
		return refused(fmt.Errorf("store the delivery-rank setting of project %s: %w", created.Key, err))
	}
	// Every close reads the project keys, which name the issue keys its words find (lineWordsFor).
	if err := store.RunWrite(ctx, tx, store.OweCloseInputs(ctx, store.CloseInputs{Input: model.CloseInputProjectKeys, Everywhere: true})); err != nil {
		return refused(err)
	}
	event, err := ev.Append(ctx, tx, model.ProjectCreated.New(model.Event{ProjectKey: &created.Key}, by,
		model.ProjectCreatedPayload{Project: created.Project, Visibility: visibility}))
	if err != nil {
		return refused(fmt.Errorf("append project.created: %w", err))
	}
	payload, err := model.ProjectCreated.Payload(event)
	if err != nil {
		return refused(fmt.Errorf("read the appended project.created: %w", err))
	}
	created.RankRevision = payload.RankRevision
	return created, event, nil
}
