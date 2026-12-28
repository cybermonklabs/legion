package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsIssueInheritance, store.OwnerFiltersIssueKeys},
		Method:     http.MethodGet, Pattern: "/legion/admission-blocks", Caller: callerRule{Kind: callerUnscoped}, Versions: onlyV2,
		Sight:    sightFiltered,
		Resource: "admission-blocks", Kind: kindReport, Read: readNoHistory,
		Description: "List every project that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. For a caller who may not see every project, the observation time is null, and a block names only the issues that they may see, and its p0Holders counts the P0 issues among the active ones that they may see. A project-scoped credential is refused 403 PROJECT_SCOPE.",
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
	ctx := r.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projects, err := legion.ListAdmissionBlocks(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	misses, err := callerMissesProject(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for index := range projects {
		projects[index].ObservedAt = nil
	}
	if misses {
		var keys []string
		for _, project := range projects {
			keys = append(keys, legionAdmissionIssueKeys(project.Admission)...)
		}
		keys, err = seenIssueKeys(ctx, tx, keys)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		seen := make(map[string]bool, len(keys))
		for _, key := range keys {
			seen[key] = true
		}
		var holders []string
		for _, project := range projects {
			filterLegionAdmission(project.Admission, seen)
			if project.Admission != nil && project.Admission.P0Holders != nil {
				holders = append(holders, project.Admission.Active...)
			}
		}
		p0, err := p0Among(ctx, tx, holders)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for index, project := range projects {
			projects[index].ObservedAt = nil
			if project.Admission == nil || project.Admission.P0Holders == nil {
				continue
			}
			held := 0
			for _, key := range project.Admission.Active {
				if p0[key] {
					held++
				}
			}
			project.Admission.P0Holders = &held
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}
