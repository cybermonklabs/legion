package documents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func currentOneOut(kind, id, link string) string {
	return `select newest.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+link+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `) newest
		where newest.asserted order by newest.seq desc limit 1`
}

var (
	folderColumns = `n.id, coalesce(n.attributes ->> 'name', ''), coalesce(n.project_key, ''), n.made_by, n.made_at,
		(` + currentOneOut(`'`+graphstore.KindFolder+`'`, `n.id`, graphstore.TupleFiledIn) + `)`

	issueFoldersStatement = `select ` + folderColumns + `, $1::text
		from (` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindFolder+`'`) + `) owned
		join graph_nodes n on n.kind = '` + graphstore.KindFolder + `' and n.id = owned.from_id
		where owned.asserted and n.state <> '` + graphstore.StateGone + `'
		order by n.made_at, n.id`

	folderStatement = `select ` + folderColumns + `, owner.to_id
		from graph_nodes n
		cross join lateral (` + currentOneOut(`'`+graphstore.KindFolder+`'`, `n.id`, graphstore.TuplePartOf) + `) owner
		where n.kind = '` + graphstore.KindFolder + `' and n.id = $1 and n.state <> '` + graphstore.StateGone + `'`

	filedDocumentsStatement = `select placed.to_id, a.id::text, a.ref_key,
			not exists (select from artifact_retirements r where r.artifact_id = a.id)
		from artifacts a
		cross join lateral (` + currentOneOut(`'`+graphstore.KindArtifact+`'`, `a.ref_key`, graphstore.TupleFiledIn) + `) placed
		where a.issue_key = $1
		  and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		order by a.created_at, a.id`

	documentFolderStatement = `select (` + currentOneOut(`'`+graphstore.KindArtifact+`'`, `$1::text`, graphstore.TupleFiledIn) + `)`
)

func scanFolder(row pgx.Row) (model.Folder, error) {
	var folder model.Folder
	var madeBy []byte
	var madeAt time.Time
	var issue *string
	if err := row.Scan(&folder.ID, &folder.Name, &folder.Project, &madeBy, &madeAt, &folder.ParentID, &issue); err != nil {
		return model.Folder{}, err
	}
	if err := json.Unmarshal(madeBy, &folder.CreatedBy); err != nil {
		return model.Folder{}, fmt.Errorf("read who made folder %s: %w", folder.ID, err)
	}
	if issue != nil {
		folder.IssueKey = *issue
	}
	folder.CreatedAt, folder.Documents = madeAt.UTC(), []string{}
	return folder, nil
}

func issueFolders(ctx context.Context, q core.Queryer, issue string) ([]model.Folder, error) {
	rows, err := q.Query(ctx, issueFoldersStatement, issue)
	if err != nil {
		return nil, fmt.Errorf("read the folders of %s: %w", issue, err)
	}
	folders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Folder, error) { return scanFolder(row) })
	if err != nil {
		return nil, fmt.Errorf("read the folders of %s: %w", issue, err)
	}
	filed, err := filedDocuments(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	for index := range folders {
		for _, document := range filed[folders[index].ID] {
			if document.shown {
				folders[index].Documents = append(folders[index].Documents, document.id)
			}
		}
	}
	return folders, nil
}

func readFolder(ctx context.Context, q core.Queryer, id string) (model.Folder, bool, error) {
	folder, err := scanFolder(q.QueryRow(ctx, folderStatement, id))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return model.Folder{}, false, nil
	case err != nil:
		return model.Folder{}, false, fmt.Errorf("read folder %s: %w", id, err)
	}
	return folder, true, nil
}

type filedDocument struct {
	id, refKey string
	shown      bool
}

func filedDocuments(ctx context.Context, q core.Queryer, issue string) (map[string][]filedDocument, error) {
	rows, err := q.Query(ctx, filedDocumentsStatement, issue)
	if err != nil {
		return nil, fmt.Errorf("read the documents filed in the folders of %s: %w", issue, err)
	}
	filed := map[string][]filedDocument{}
	var folder string
	var document filedDocument
	if _, err := pgx.ForEachRow(rows, []any{&folder, &document.id, &document.refKey, &document.shown}, func() error {
		filed[folder] = append(filed[folder], document)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the documents filed in the folders of %s: %w", issue, err)
	}
	return filed, nil
}

func documentFolder(ctx context.Context, q core.Queryer, refKey string) (*string, error) {
	var folder *string
	if err := q.QueryRow(ctx, documentFolderStatement, refKey).Scan(&folder); err != nil {
		return nil, fmt.Errorf("read the folder of document %s: %w", refKey, err)
	}
	return folder, nil
}
