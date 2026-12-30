package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func (s *server) backgroundModelRecord(ctx context.Context, subject reviewer.Subject) (reviewer.Record, error) {
	restricted, err := access.RecipientAccessRequired(ctx, s.Deps.System.Pool)
	if err != nil {
		return reviewer.Record{}, err
	}
	if !restricted {
		return reviewer.BuildRecord(ctx, s.Deps.Store, subject)
	}
	var project string
	if subject.AskID != "" {
		err = s.Deps.System.Pool.QueryRow(ctx, `select coalesce(project_key, '') from asks where id = $1::uuid`,
			subject.AskID).Scan(&project)
	} else {
		err = s.Deps.System.Pool.QueryRow(ctx, `select coalesce(subject_project, '') from artifacts where id = $1::uuid`,
			subject.DocumentID).Scan(&project)
	}
	if err != nil {
		return reviewer.Record{}, err
	}
	if project == "" {
		return reviewer.Record{}, errors.New("the model context's subject has no project")
	}
	subject.ReaderWordsProject = &project
	viewer := model.Viewer{Sees: []string{project}, Restricted: true, AnyPrivate: true}
	return reviewer.BuildRecord(s.RequestContext(core.WithHeldViewer(ctx, viewer)), s.Deps.Store, subject)
}
