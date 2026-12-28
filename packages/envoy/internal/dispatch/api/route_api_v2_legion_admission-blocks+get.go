package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Caller: callerRule{Kind: callerUnscoped}, Versions: onlyV2,
		Sight:    sightUntilPrivate,
		Resource: "admission-blocks", Kind: kindReport, Read: readNoHistory,
		Description: "List every project that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A project-scoped credential is refused 403 PROJECT_SCOPE.",
		Handler:     s.getLegionAdmissionBlocks,
		Shape:       routeShape{Status: http.StatusOK, Response: legionAdmissionBlocksResponse{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.AdmissionBlocksScoped, Code: apicode.ProjectScope},
		},
	}
})

type legionAdmissionBlocksResponse struct {
	Projects []legion.AdmissionBlock `json:"projects" nullable:"false"`
}

func (s *server) getLegionAdmissionBlocks(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projects, err := legion.ListAdmissionBlocks(r.Context(), pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if projects, err = admissionBlocksSeen(r.Context(), pool, reader, projects); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}

func admissionBlocksSeen(ctx context.Context, q store.Queryer, reader model.Viewer, projects []legion.AdmissionBlock) ([]legion.AdmissionBlock, error) {
	misses, err := missesProject(ctx, q, reader)
	if err != nil || !misses {
		return projects, err
	}
	projects = slices.DeleteFunc(projects, func(block legion.AdmissionBlock) bool { return !viewerReads(reader, block.Project) })
	var keys []string
	for _, block := range projects {
		keys = append(keys, legionAdmissionIssueKeys(block.Admission)...)
	}
	seen, err := seenIssues(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	var holders []string
	for _, block := range projects {
		filterLegionAdmission(block.Admission, seen)
		if block.Admission != nil && block.Admission.P0Holders != nil {
			holders = append(holders, block.Admission.Active...)
		}
	}
	p0, err := p0Among(ctx, q, holders)
	if err != nil {
		return nil, err
	}
	for index, block := range projects {
		projects[index].ObservedAt = nil
		if block.Admission == nil || block.Admission.P0Holders == nil {
			continue
		}
		held := 0
		for _, key := range block.Admission.Active {
			if p0[key] {
				held++
			}
		}
		block.Admission.P0Holders = &held
	}
	return projects, nil
}
