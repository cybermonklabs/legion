package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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

// ReadsMessageDelivery is ReadsDelivery for a message. What became of one to an agent tells whether anybody has the agent, so those
// alone whose own it is read it whole, and who else may write to the agent reads that a message arrived. state is the state of the
// attempt, and empty for an event without one, which follows an attempt that arrived.
func ReadsMessageDelivery(viewer model.Viewer, target, session, state string, agents AddressedAgents) bool {
	agent, direct := strings.CutPrefix(target, directTarget)
	return ReadsDelivery(viewer, target, session) &&
		(!direct || agents.Own(agent) || agents.mayWrite[agent] && (state == "" || state == model.DeliveryStateSent))
}

const directTarget = "session:"

// AddressedAgents tells what the agents that posts name are to a viewer. The zero value knows none.
type AddressedAgents struct {
	every         bool
	own, mayWrite map[string]bool
}

// Own says that agent is the viewer's own: the session that the viewer is, or one whose newest sign-in names the viewer's person. Every
// agent is a full member's own.
func (agents AddressedAgents) Own(agent string) bool { return agents.every || agents.own[agent] }

// ReadAddressedAgents reads what each agent of ids is to viewer. On an error it still knows the session that viewer is. Whose an agent
// is goes by SessionOfPersonInRequestSQL, since a request can ask.
func ReadAddressedAgents(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (AddressedAgents, error) {
	agents := AddressedAgents{every: viewer.Open || viewer.All, own: map[string]bool{viewer.Session: viewer.Session != ""}, mayWrite: map[string]bool{}}
	if agents.every || len(ids) == 0 {
		return agents, nil
	}
	rows, err := q.Query(ctx, `select named.id, `+SessionOfPersonInRequestSQL("named.id", "$2")+`, `+AddressedSessionClause("named.id", "$3")+`
		from unnest($1::text[]) named(id)`, ids, viewer.Person, VisibilityArgument(viewer))
	if err != nil {
		return agents, fmt.Errorf("read what the agents that posts name are to their reader: %w", err)
	}
	var id string
	var own, mayWrite bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &own, &mayWrite}, func() error {
		agents.own[id] = own || agents.own[id]
		agents.mayWrite[id] = mayWrite
		return nil
	}); err != nil {
		return agents, fmt.Errorf("read what the agents that posts name are to their reader: %w", err)
	}
	return agents, nil
}

// ReceiptClause passes an event of the type typeExpr that tells what became of a delivery, whose payload holds the state stateExpr. It
// is ReadsMessageDelivery for an event of a message, and ReadsDelivery for every other.
func ReceiptClause(typeExpr, targetExpr, sessionExpr, stateExpr, viewerParam string) string {
	agent := `substr(` + targetExpr + `, ` + fmt.Sprint(len(directTarget)+1) + `)`
	return clause("ReceiptClause", `(`+DeliveryClause(targetExpr, sessionExpr, viewerParam)+`
		and case when starts_with(`+typeExpr+`, 'message.') and starts_with(`+targetExpr+`, '`+directTarget+`') then
			`+ViewerFlag(viewerParam, "all")+` or `+ViewerFlag(viewerParam, "open")+`
			or coalesce(`+agent+` = `+viewerParam+`::jsonb->>'session', false) or `+SessionOfPersonInRequestSQL(agent, ViewerPerson(viewerParam))+`
			or coalesce(nullif(`+stateExpr+`, ''), '`+model.DeliveryStateSent+`') = '`+model.DeliveryStateSent+`' and `+AddressedSessionClause(agent, viewerParam)+`
		else true end)`)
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
