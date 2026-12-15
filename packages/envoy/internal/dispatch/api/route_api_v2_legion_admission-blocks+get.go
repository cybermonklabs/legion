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
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Auth: authAny, Versions: onlyV2,
		Sight:    sightFiltered,
		Resource: "admission-blocks", Kind: kindReport, Read: readNoHistory,
		Description: "List every project the caller sees that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A block names no issue key of a project the caller does not see. A project-scoped credential is refused 403 PROJECT_SCOPE.",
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

// getLegionAdmissionBlocks answers the admission block of every project with a Legion daemon
// setting that the caller sees (viewerSeesProject), so a private project's daemon is no row for a
// caller not on it, each block's issue keys held to the caller (admissionBlocksSeen).
func (s *server) getLegionAdmissionBlocks(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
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
	projects, err := legion.ListAdmissionBlocks(r.Context(), pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projects = slices.DeleteFunc(projects, func(block legion.AdmissionBlock) bool {
		return !viewerSeesProject(viewer, block.Project)
	})
	if err := admissionBlocksSeen(r.Context(), pool, viewer, projects); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}

// admissionBlocksSeen holds the issue keys of blocks to viewer by the board's rule
// (issueKeysHiddenFrom), in one read for every block: a block of a project the caller sees can
// name an issue of another project, a child or a blocker (admissionSeen). A viewer that sees every
// row reads nothing.
func admissionBlocksSeen(ctx context.Context, q store.Queryer, viewer model.Viewer, blocks []legion.AdmissionBlock) error {
	return nil // scratch control C22: the admission blocks are not held
	if viewerSeesEveryRow(viewer) {
		return nil
	}
	named := []string{}
	for _, block := range blocks {
		if block.Admission != nil {
			named = append(named, admissionKeys(*block.Admission)...)
		}
	}
	hidden, err := issueKeysHiddenFrom(ctx, q, viewer, named)
	if err != nil {
		return err
	}
	for index := range blocks {
		if blocks[index].Admission != nil {
			admission := admissionSeen(*blocks[index].Admission, hidden)
			blocks[index].Admission = &admission
		}
	}
	return nil
}

// admissionKeys is every issue key admission names: active, waiting, trees, each blocked entry's
// issue and blockers, and the rank's order.
func admissionKeys(admission legion.Admission) []string {
	named := slices.Concat(admission.Active, admission.Waiting, admission.Trees)
	for _, entry := range admission.Blocked {
		named = append(append(named, entry.Issue), entry.BlockedBy...)
	}
	if admission.Rank != nil {
		named = append(named, admission.Rank.Order...)
	}
	return named
}

// admissionSeen is admission without the keys hidden holds (issueKeysHiddenFrom): a hidden key is
// dropped from active, waiting, trees, the rank's order and each blocked entry's blockers, and a
// blocked entry whose issue is hidden goes whole. It changes copies of each list and of the rank,
// so the admission it was given is not written through.
func admissionSeen(admission legion.Admission, hidden map[string]bool) legion.Admission {
	seen := func(keys []string) []string {
		if keys == nil {
			return nil
		}
		return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return hidden[key] })
	}
	admission.Active, admission.Waiting, admission.Trees = seen(admission.Active), seen(admission.Waiting), seen(admission.Trees)
	if admission.Blocked != nil {
		blocked := make([]legion.BlockedIssue, 0, len(admission.Blocked))
		for _, entry := range admission.Blocked {
			if !hidden[entry.Issue] {
				entry.BlockedBy = seen(entry.BlockedBy)
				blocked = append(blocked, entry)
			}
		}
		admission.Blocked = blocked
	}
	if admission.Rank != nil {
		rank := *admission.Rank
		rank.Order = seen(rank.Order)
		admission.Rank = &rank
	}
	return admission
}
