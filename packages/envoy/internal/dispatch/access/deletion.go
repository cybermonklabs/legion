package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrProjectInUse refuses the delete of a project that Legion works on.
var ErrProjectInUse = errors.New("the address of the project's Legion daemon is set")

// DeletedError says that project Key is deleted. Its text names no person, as no error of this
// package does; the API names who deleted the project, from Deletion and ByName, to a caller who
// sees the project.
type DeletedError struct {
	Key      string
	Deletion model.ProjectDeletion
	ByName   string
}

func (e *DeletedError) Error() string {
	return fmt.Sprintf("project %s was deleted at %s", e.Key, e.Deletion.DeletedAt.UTC().Format(time.RFC3339))
}

// Live answers nil while project key is not deleted, and a *DeletedError once it is.
func Live(ctx context.Context, q store.Queryer, key string) error {
	deleted := DeletedError{Key: key}
	err := q.QueryRow(ctx, `
		select d.deleted_at, d.deleted_by, coalesce(nullif(person.name, ''), d.deleted_by->>'id')
		from project_deletions d left join people person on person.email = d.deleted_by->>'id'
		where d.project_key = $1
	`, key).Scan(&deleted.Deletion.DeletedAt, &deleted.Deletion.DeletedBy, &deleted.ByName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether project %s is deleted: %w", key, err)
	}
	return &deleted
}

// AnyDeleted is whether a project is deleted at all. Most of the time none is, and then a write needs no read of its own project.
func AnyDeleted(ctx context.Context, q store.Queryer) (bool, error) {
	var deleted bool
	if err := q.QueryRow(ctx, `select exists (select from project_deletions)`).Scan(&deleted); err != nil {
		return false, fmt.Errorf("read whether a project is deleted: %w", err)
	}
	return deleted, nil
}

// ReadDeletion answers who deleted project key and when, and nil while nobody has.
func ReadDeletion(ctx context.Context, q store.Queryer, key string) (*model.ProjectDeletion, error) {
	var deleted *DeletedError
	err := Live(ctx, q, key)
	if errors.As(err, &deleted) {
		return &deleted.Deletion, nil
	}
	return nil, err
}

// QueueDeletion queues on b the read of who deleted the project that projectSQL gives over $1, and when. A project that nobody
// deleted leaves into as it is.
func QueueDeletion(b *pgx.Batch, projectSQL, argument string, into **model.ProjectDeletion) {
	b.Queue(`select d.deleted_at, d.deleted_by from public.project_deletions d where d.project_key = (`+projectSQL+`)`, argument).QueryRow(func(row pgx.Row) error {
		var deletion model.ProjectDeletion
		err := row.Scan(&deletion.DeletedAt, &deletion.DeletedBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		*into = &deletion
		return err
	})
}

// NotDeletedSQL passes a row of the project that keyExpr names unless the project is deleted.
func NotDeletedSQL(keyExpr string) string {
	return `not exists (select from public.project_deletions deleted where deleted.project_key = ` + keyExpr + `)`
}

// DeleteProject marks project key as deleted by by in tx and appends its project.access_changed. It
// removes no row of the project. The caller holds the project's owner lock (LockForAccessWrite).
func DeleteProject(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, by model.Actor) (model.Event, error) {
	if err := Live(ctx, tx, key); err != nil {
		return model.Event{}, err
	}
	marked, err := tx.Exec(ctx, `
		insert into project_deletions (project_key, deleted_at, deleted_by)
		select $1, clock_timestamp(), $2
		where not exists (select 1 from legion_settings where project = $1)
	`, key, by.Recorded())
	if err != nil {
		return model.Event{}, fmt.Errorf("mark project %s as deleted: %w", key, err)
	}
	if marked.RowsAffected() == 0 {
		return model.Event{}, fmt.Errorf("%w: %s", ErrProjectInUse, key)
	}
	_, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessProjectDeleted, "", by)
	return event, err
}

// RestoreProject takes the mark of DeleteProject off project key in tx and appends its
// project.access_changed. For a project that is not deleted it writes nothing and answers an event
// with no id. The caller holds the project's owner lock (LockForAccessWrite).
func RestoreProject(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, by model.Actor) (model.Event, error) {
	restored, err := tx.Exec(ctx, `delete from project_deletions where project_key = $1`, key)
	if err != nil {
		return model.Event{}, fmt.Errorf("restore project %s: %w", key, err)
	}
	if restored.RowsAffected() == 0 {
		return model.Event{}, nil
	}
	_, event, err := appendProjectChange(ctx, tx, ev, key, model.AccessProjectRestored, "", by)
	return event, err
}
