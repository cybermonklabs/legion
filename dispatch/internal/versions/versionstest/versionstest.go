// Package versionstest writes many document versions at once, for tests and for the seed command.
package versionstest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/versions"
)

var errUnsetForm = errors.New("versionstest: the zero Form names no schema. Use HeadForm, BaseForm or the Form ReadForm answers")

// Form is a schema's version form and whether its form rows hold a version's task run starts.
type Form struct {
	versions.Form

	TaskRunStarts bool
}

// HeadForm is the form of the newest schema.
var HeadForm = Form{Form: versions.HeadForm, TaskRunStarts: true}

// BaseForm is the form of a schema from before the version form.
var BaseForm = Form{Form: versions.BaseForm}

// ReadForm answers the form of the schema that q reads.
func ReadForm(ctx context.Context, q versions.Querier) (Form, error) {
	var has, taskRunStarts bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1
			  from pg_class
			 where oid = to_regclass($1)
			   and relkind in ('r', 'p')
		), exists (
			select 1
			  from pg_attribute
			 where attrelid = to_regclass($1)
			   and attname = 'task_run_starts' and attnum > 0 and not attisdropped
		)`, "artifact_version_forms").Scan(&has, &taskRunStarts)
	if err != nil {
		return Form{}, fmt.Errorf("read artifact_version_forms from catalog: %w", err)
	}
	if has {
		return Form{Form: versions.HeadForm, TaskRunStarts: taskRunStarts}, nil
	}
	return BaseForm, nil
}

func CopyColumns(form Form) []string {
	columns := [...]string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at", "schema_version", "task_run_starts"}
	if !form.HasTextForm() {
		return columns[:7]
	}
	if !form.TaskRunStarts {
		return columns[:8]
	}
	return columns[:]
}

func CopyRow(form Form, id, artifactID string, number int, markdown, authors string, named bool, createdAt time.Time, schemaVersion int, taskRunStarts map[string]int) ([]any, error) {
	if form.Form == (versions.Form{}) {
		return nil, errUnsetForm
	}
	if form.HasTextForm() {
		if err := versions.CheckSchemaVersion(schemaVersion); err != nil {
			return nil, err
		}
		if form.TaskRunStarts {
			return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion, taskRunStarts}, nil
		}
		return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion}, nil
	}
	return []any{id, artifactID, number, markdown, authors, named, createdAt}, nil
}

type Copier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

const makeCopiedVersions = `
	create temporary table if not exists artifact_versions_copied (
		id uuid, artifact_id uuid, number integer, markdown text, authors jsonb, named boolean,
		created_at timestamptz, schema_version integer, task_run_starts jsonb
	) on commit drop`

const writeCopiedVersionsPrefix = `
	with copied as (
		delete from pg_temp.artifact_versions_copied returning *
	), written as (
		insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
		select id, artifact_id, number, markdown, authors, named, created_at from copied order by number desc
		returning id
	)`

const writeCopiedVersions = writeCopiedVersionsPrefix + `
	insert into public.artifact_version_forms (version_id, schema_version)
	select copied.id, copied.schema_version from copied join written on written.id = copied.id`

const writeCopiedVersionsWithTaskRuns = writeCopiedVersionsPrefix + `
	insert into public.artifact_version_forms (version_id, schema_version, task_run_starts)
	select copied.id, copied.schema_version, copied.task_run_starts from copied join written on written.id = copied.id`

func CopyVersions(ctx context.Context, tx Copier, form Form, rows [][]any) error {
	if form.Form == (versions.Form{}) {
		return errUnsetForm
	}
	if !form.HasTextForm() {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artifact_versions"}, CopyColumns(form), pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("copy the version rows: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, makeCopiedVersions); err != nil {
		return fmt.Errorf("make the table the version rows are copied into: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pg_temp", "artifact_versions_copied"}, CopyColumns(form), pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("copy the version rows: %w", err)
	}
	statement := writeCopiedVersions
	if form.TaskRunStarts {
		statement = writeCopiedVersionsWithTaskRuns
	}
	if _, err := tx.Exec(ctx, statement); err != nil {
		return fmt.Errorf("write the copied version rows with their form rows: %w", err)
	}
	return nil
}
