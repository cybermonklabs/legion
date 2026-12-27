package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func (s *server) backgroundModelRecord(ctx context.Context, subject reviewer.Subject) (reviewer.Record, error) {
	restricted, err := access.RecipientAccessRequired(ctx, s.deps.System.Pool)
	if err != nil {
		return reviewer.Record{}, err
	}
	if !restricted {
		return reviewer.BuildRecord(ctx, s.deps.Store, subject)
	}
	project, err := modelRecordProject(ctx, s.deps.System.Pool, subject)
	if err != nil {
		return reviewer.Record{}, err
	}
	if project == "" {
		return reviewer.Record{}, errors.New("the model context's subject has no project")
	}
	subject.ReaderWordsProject = &project
	viewer := model.Viewer{Sees: []string{project}, Restricted: true, AnyPrivate: true}
	return reviewer.BuildRecord(s.requestContext(withHeldViewer(ctx, viewer)), s.deps.Store, subject)
}

// modelRecordProject reads no stored key of the subject's row: an old row has none until the key fill reaches it.
func modelRecordProject(ctx context.Context, q queryer, subject reviewer.Subject) (string, error) {
	if subject.AskID != "" {
		return readAskProject(ctx, q, subject.AskID)
	}
	var project string
	err := q.QueryRow(ctx, `
		select coalesce(i.project_key, a.project_key, '')
		from artifacts a
		left join issues i on i.key = a.issue_key
		where a.id = $1::uuid
	`, subject.DocumentID).Scan(&project)
	return project, err
}
