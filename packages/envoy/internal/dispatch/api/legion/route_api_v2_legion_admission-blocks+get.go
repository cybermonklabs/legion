package legion

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Caller: core.CallerRule{Kind: core.CallerUnscopedForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOpenOnlyForAPI,
		Resource: "admission-blocks", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "List every project that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A project-scoped credential is refused 403 PROJECT_SCOPE.",
		Handler:     (&Server{Server: s}).getLegionAdmissionBlocks,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: legionAdmissionBlocksResponse{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
		},
	}
})

type legionAdmissionBlocksResponse struct {
	Projects []legion.AdmissionBlock `json:"projects" nullable:"false"`
}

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
	core.WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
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
		keys = append(keys, admissionIssueKeys(block.Admission)...)
	}
	seen, err := core.SeenIssues(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	p0, err := p0SlotHolders(ctx, q, admissions...)
	if err != nil {
		return nil, err
	}
	for index, admission := range admissions {
		filterAdmission(admission, seen, p0)
		projects[index].ObservedAt = nil
	}
	return projects, nil
}

func admissionIssueKeys(admission *legion.Admission) []string {
	if admission == nil {
		return nil
	}
	keys := slices.Concat(admission.Active, admission.Waiting, admission.Trees)
	for _, blocked := range admission.Blocked {
		keys = append(keys, blocked.Issue)
		keys = append(keys, blocked.BlockedBy...)
	}
	for _, held := range admission.Held {
		keys = append(keys, held.Issue)
	}
	if admission.Rank != nil {
		keys = append(keys, admission.Rank.Order...)
	}
	return keys
}

func p0SlotHolders(ctx context.Context, q store.Queryer, admissions ...*legion.Admission) (map[string]bool, error) {
	p0 := map[string]bool{}
	var holders []string
	for _, admission := range admissions {
		if admission != nil && admission.P0Holders != nil {
			holders = append(holders, admission.Active...)
		}
	}
	if len(holders) == 0 {
		return p0, nil
	}
	rows, err := q.Query(ctx, `select issue_key from issue_resolved where issue_key = any($1) and priority = 0`, holders)
	if err != nil {
		return nil, fmt.Errorf("read which slot holders are P0: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which slot holders are P0: %w", err)
	}
	for _, key := range found {
		p0[key] = true
	}
	return p0, nil
}

const withheldRankReason = "The daemon has no current delivery rank."

func filterAdmission(admission *legion.Admission, seen, p0 map[string]bool) {
	if admission == nil {
		return
	}
	hidden := func(key string) bool { return !seen[key] }
	admission.Active = without(admission.Active, hidden)
	if admission.P0Holders != nil {
		held := 0
		for _, key := range admission.Active {
			if p0[key] {
				held++
			}
		}
		admission.P0Holders = &held
	}
	admission.Waiting = without(admission.Waiting, hidden)
	admission.Trees = without(admission.Trees, hidden)
	admission.Blocked = without(admission.Blocked, func(blocked legion.BlockedIssue) bool {
		return hidden(blocked.Issue)
	})
	for index := range admission.Blocked {
		blocked := &admission.Blocked[index]
		blocked.BlockedBy = without(blocked.BlockedBy, hidden)
	}
	admission.Held = without(admission.Held, func(held legion.HeldIssue) bool {
		return hidden(held.Issue)
	})
	if admission.Rank != nil {
		admission.Rank.Order = slices.DeleteFunc(admission.Rank.Order, hidden)
		if admission.Rank.Unread != nil {
			admission.Rank.Unread.Reason = withheldRankReason
		}
	}
}

func without[T any](items []T, hidden func(T) bool) []T {
	kept := slices.DeleteFunc(items, hidden)
	if len(kept) == 0 {
		return nil
	}
	return kept
}
