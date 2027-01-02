package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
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

// Attempt is an attempt to deliver a post to Target. Session is the session that it reached, and empty where it reached nobody. State is
// empty for an event without one, which follows an attempt that arrived. AsMessage says that the post was sent to Target as a message is
// (SentPosts).
type Attempt struct {
	AsMessage              bool
	Target, Session, State string
}

// ReadBy says that viewer may read what became of the attempt: as ReadsDelivery says, and for a message by what its agent is to viewer
// too. What became of a message to an agent tells whether anybody has the agent, so those alone whose own it is read it whole, and who
// else may write to the agent reads that the message arrived. Where Target is empty, since nothing tells whom the message was for, a
// full member reads what became of it, and the session that it reached.
func (attempt Attempt) ReadBy(viewer model.Viewer, agents AddressedAgents) bool {
	if !attempt.AsMessage {
		return ReadsDelivery(viewer, attempt.Target, attempt.Session)
	}
	if attempt.Target == "" {
		return agents.every || attempt.Session != "" && attempt.Session == viewer.Session
	}
	agent, direct := strings.CutPrefix(attempt.Target, directTarget)
	return ReadsDelivery(viewer, attempt.Target, attempt.Session) &&
		(!direct || agents.Own(agent) || agents.mayWrite[agent] && (attempt.State == "" || attempt.State == model.DeliveryStateSent))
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

type postRecipient struct{ post, target string }

// SentPosts tells whether a post was sent to a recipient as a message is, or to tell them of a comment. An attempt at a message waits
// where nobody has the agent, and an attempt to tell an agent of a comment fails. The zero value knows no post.
type SentPosts struct{ asMessage map[postRecipient]bool }

// AsMessage is also true where it isn't known, since of a message a reader learns the least.
func (sent SentPosts) AsMessage(post, target string) bool {
	asMessage, known := sent.asMessage[postRecipient{post, target}]
	return asMessage || !known
}

// SentAsMessageSQL is SentPosts.AsMessage for the post postExpr and the recipient targetExpr.
func SentAsMessageSQL(postExpr, targetExpr string) string {
	return `coalesce((select bool_or(sent.queues_unknown_session) from comment_deliveries sent
		where sent.comment_id = ` + postExpr + ` and sent.target = ` + targetExpr + `), true)`
}

// ReadSentPosts reads how each post of ids was sent to each of its recipients. An id that is no post's has none.
func ReadSentPosts(ctx context.Context, q store.Queryer, ids []string) (SentPosts, error) {
	posts := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if post, err := uuid.Parse(id); err == nil {
			posts = append(posts, post)
		}
	}
	sent := SentPosts{asMessage: map[postRecipient]bool{}}
	if len(posts) == 0 {
		return sent, nil
	}
	rows, err := q.Query(ctx, `select comment_id::text, target, bool_or(queues_unknown_session) from comment_deliveries
		where comment_id = any($1::uuid[]) group by comment_id, target`, posts)
	if err != nil {
		return SentPosts{}, fmt.Errorf("read how posts were sent: %w", err)
	}
	var to postRecipient
	var asMessage bool
	if _, err := pgx.ForEachRow(rows, []any{&to.post, &to.target, &asMessage}, func() error {
		sent.asMessage[to] = asMessage
		return nil
	}); err != nil {
		return SentPosts{}, fmt.Errorf("read how posts were sent: %w", err)
	}
	return sent, nil
}

// ReceiptClause is Attempt.ReadBy, where an attempt of which nothing tells whom it was for counts as one at a message.
func ReceiptClause(messageExpr, targetExpr, sessionExpr, stateExpr, viewerParam string) string {
	agent := `substr(` + targetExpr + `, ` + fmt.Sprint(len(directTarget)+1) + `)`
	return clause("ReceiptClause", `(`+DeliveryClause(targetExpr, sessionExpr, viewerParam)+`
		and case when `+ViewerFlag(viewerParam, "all")+` or `+ViewerFlag(viewerParam, "open")+` then true
			when nullif(`+targetExpr+`, '') is null then coalesce(nullif(`+sessionExpr+`, '') = `+viewerParam+`::jsonb->>'session', false)
			when not starts_with(`+targetExpr+`, '`+directTarget+`') then true
			when `+messageExpr+` then coalesce(`+agent+` = `+viewerParam+`::jsonb->>'session', false) or `+SessionOfPersonInRequestSQL(agent, ViewerPerson(viewerParam))+`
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
