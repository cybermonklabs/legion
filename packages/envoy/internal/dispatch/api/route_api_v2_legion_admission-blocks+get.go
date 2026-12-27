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
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys},
		Method:     http.MethodGet, Pattern: "/legion/admission-blocks", Auth: authAny, Versions: onlyV2,
		Sight:    sightFiltered,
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
	if !s.requireAuthenticated(w, r) {
		return
	}
	if _, scoped := s.callerProject(r); scoped {
		writeError(w, r, apicode.ProjectScope, "a project-scoped credential cannot list Legion admission blocks")
		return
	}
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
	if viewerHidesRows(ctx) {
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
		var active []string
		for _, project := range projects {
			filterLegionAdmission(project.Admission, seen)
			if project.Admission != nil && project.Admission.P0Holders != nil {
				active = append(active, project.Admission.Active...)
			}
		}
		resolved, err := readResolvedPriorities(ctx, tx, active)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for _, project := range projects {
			if project.Admission != nil && project.Admission.P0Holders != nil {
				count := countVisibleP0Holders(project.Admission.Active, resolved)
				project.Admission.P0Holders = &count
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}
