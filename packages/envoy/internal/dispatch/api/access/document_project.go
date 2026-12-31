package access

import (
	"context"
	"fmt"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

func HoldsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

const documentProjectsByID = `select id::text, project_key from public.artifacts where id = any($1::uuid[]) and project_key is not null`

func (s *Server) hiddenDocuments(ctx context.Context, documents []string) (map[string]bool, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	ctx = asof.WithoutCut(ctx)
	rows, err := s.Deps.Store.Pool.Query(ctx, documentProjectsByID, documents)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the documents a request names: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Key, Project string }])
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	reads, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, object := range projects {
		if !reads.Reads(object.Project) {
			hidden[object.Key] = true
		}
	}
	return hidden, nil
}
