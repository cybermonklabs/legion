package legion

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OutsideTaskGrantsRow is the row that reads the tasks of other projects' issues that the project's teams hold.
func OutsideTaskGrantsRow(s *core.Server) core.RouteRow { return outsideTaskGrantsRow(s) }

// ProjectAdmissionBlockRow is the row of the admission blocks, for one project that the path names.
func ProjectAdmissionBlockRow(s *core.Server) core.RouteRow {
	row := admissionBlocksRow(s)
	row.Sight = routing.SightUntilPrivate
	row.Refusals = append(slices.Clone(row.Refusals), core.ProjectMissingRefusal)
	return row
}

// ReadProjectAdmissionBlock reads the newest admission block of the request's project, without a block
// where Dispatch stored none, and writes the refusal where it answers false.
func (s *Server) ReadProjectAdmissionBlock(w http.ResponseWriter, r *http.Request) (*legion.AdmissionBlock, bool) {
	ctx, key := r.Context(), r.PathValue("key")
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	reader, err := s.RequestViewer(ctx)
	if err == nil {
		_, err = s.LoadProject(ctx, pool, key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	blocks, err := legion.ListAdmissionBlocks(ctx, pool)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	blocks = slices.DeleteFunc(blocks, func(block legion.AdmissionBlock) bool { return block.Project != key })
	if blocks, err = admissionBlocksSeen(ctx, pool, reader, blocks); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if len(blocks) == 0 {
		return &legion.AdmissionBlock{Project: key}, true
	}
	return &blocks[0], true
}
