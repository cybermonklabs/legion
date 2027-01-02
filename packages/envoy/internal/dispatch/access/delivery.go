package access

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// ReadsDelivery says that viewer may read what became of a delivery to target that reached session, which is empty for one that
// reached nobody. What became of a delivery to a role tells whether anybody holds the role, so it follows the projects that the role's
// name gives. One that nobody has made counts as a project that viewer doesn't read, so that no answer about a role tells which
// projects there are. The session that the delivery reached reads its own. A route to a role tells the same as a delivery to it, and
// session is then the one that holds the role.
func ReadsDelivery(viewer model.Viewer, target, session string) bool {
	role, routed := strings.CutPrefix(target, "role:")
	return !routed || session != "" && session == viewer.Session || SeesEveryRow(viewer) ||
		!slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return !viewer.Reads(project) })
}

// WriterReachesRole says whether what viewer writes may go to whoever holds role: always for an open viewer, and for a limited
// member where the role's name gives a project and the member reads each one that it gives.
func WriterReachesRole(viewer model.Viewer, role string) bool {
	if viewer.Open {
		return true
	}
	projects := legionclaim.RoleProjects(role)
	return len(projects) > 0 && !slices.ContainsFunc(projects, func(project string) bool { return !viewer.Reads(project) })
}

// DeliveryClause is ReadsDelivery in SQL.
func DeliveryClause(targetExpr, sessionExpr, viewerParam string) string {
	keys := store.RoleProjectKeysSQL(`substr(` + targetExpr + `, 6)`)
	return clause("DeliveryClause", `(case when starts_with(`+targetExpr+`, 'role:') then
		coalesce(nullif(`+sessionExpr+`, '') = `+viewerParam+`::jsonb->>'session', false) or `+EveryRowSeen(viewerParam)+`
		or not exists (select 1 from unnest(array[`+strings.Join(keys[:], ", ")+`]) named(key)
			where named.key is not null and not `+ProjectClause("named.key", viewerParam)+`)
		else true end)`)
}
