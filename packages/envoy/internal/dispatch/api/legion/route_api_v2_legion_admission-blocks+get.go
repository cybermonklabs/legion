package legion

import (
	"context"
	"net/http"
	"slices"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Caller: core.CallerRule{Kind: core.CallerUnscopedForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightUntilPrivateForAPI,
		Resource: "admission-blocks", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "List every project that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A project-scoped credential is refused 403 PROJECT_SCOPE.",
		Handler:     (&Server{Server: s}).getLegionAdmissionBlocks,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: legionwire.AdmissionBlocks{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.AdmissionBlocksScoped, Code: apicode.ProjectScope},
		},
		RefusalForm: core.RefusalProblem,
	}
})

func (s *Server) getLegionAdmissionBlocks(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	projects, err := legion.ListAdmissionBlocks(r.Context(), pool)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if projects, err = admissionBlocksSeen(r.Context(), pool, reader, projects); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := legionwire.AdmissionBlocks{Projects: make([]legionwire.AdmissionBlock, len(projects))}
	for index, block := range projects {
		answer.Projects[index] = legionwire.AdmissionBlock{Project: block.Project, Admission: block.Admission.Served(), ObservedAt: block.ObservedAt}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func admissionBlocksSeen(ctx context.Context, q store.Queryer, reader model.Viewer, projects []legion.AdmissionBlock) ([]legion.AdmissionBlock, error) {
	misses, err := core.MissesProject(ctx, q, reader)
	if err != nil || !misses {
		return projects, err
	}
	projects = slices.DeleteFunc(projects, func(block legion.AdmissionBlock) bool { return !reader.Reads(block.Project) })
	var keys []string
	admissions := make([]*legion.Admission, len(projects))
	for index, block := range projects {
		admissions[index] = block.Admission
		keys = append(keys, core.LegionAdmissionIssueKeys(block.Admission)...)
	}
	seen, err := core.SeenIssues(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	p0, err := core.P0SlotHolders(ctx, q, admissions...)
	if err != nil {
		return nil, err
	}
	for index, admission := range admissions {
		core.FilterLegionAdmission(admission, seen, p0)
		projects[index].ObservedAt = nil
	}
	return projects, nil
}
