package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// RecipientActor builds the authenticated actor for a receiving registration credential.
func RecipientActor(sessionID, person string, projects []string, broker bool, heldTo string) model.Actor {
	credential := &model.Credential{Projects: slices.Clone(projects)}
	if broker {
		credential.Session = sessionID
	}
	actor := model.Actor{
		Kind:       "session",
		ID:         sessionID,
		Credential: credential,
	}
	if login := model.CanonicalLogin(person); login != "" {
		actor.Owner = &login
	}
	if heldTo != "" {
		actor.Project = &heldTo
	}
	return actor
}

// ViewerMayRead reports whether an already-resolved viewer may read an item with projects and parties.
func ViewerMayRead(viewer model.Viewer, projects, parties []string) bool {
	hasProject := false
	for _, project := range projects {
		if project == "" {
			continue
		}
		hasProject = true
		sees := slices.Contains(viewer.Sees, project)
		if project == store.EveryProjectTarget {
			sees = viewer.EveryProject
		}
		if !viewer.All && !sees {
			return false
		}
	}
	if hasProject {
		return true
	}
	if viewer.All || viewer.Open {
		return true
	}
	return viewer.Person != "" && partyContainsPerson(parties, viewer.Person)
}

func partyContainsPerson(parties []string, person string) bool {
	canonical := model.CanonicalLogin(person)
	if canonical == "" {
		return false
	}
	for _, party := range parties {
		login, ok := strings.CutPrefix(party, "person:")
		if ok && model.CanonicalLogin(login) == canonical {
			return true
		}
	}
	return false
}

// RecipientMayRead judges an authenticated receiving credential against every stored project and
// party of an item using canonical Resolve.
func RecipientMayRead(ctx context.Context, q store.Queryer, credential model.Actor, projects, parties []string) (bool, error) {
	viewer, err := Resolve(ctx, q, credential)
	if err != nil {
		return false, err
	}
	return ViewerMayRead(viewer, projects, parties), nil
}

// RecipientAccessRequired reports whether the deployment currently requires recipient checks,
// including a project's latest closing preparation, without caching.
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+accessrule.PrivacyRequiredSQL).Scan(&required)
	})
	return required, err
}

// RecipientMayReadStored evaluates the canonical row predicate in the same statement that resolves
// the receiving credential. The queryer must be the system pool or the item's write transaction.
// target is what a comment or a message is addressed to, or what the text of an answer's event names:
// the stored writer must then see the receiving session as well (WriterSeesSQL). An empty target asks
// nothing about the writer. A session that an answer names can have no credential yet, because it has
// not registered. Its writer's sight alone decides then, and the listener judges the session when it
// delivers the copy.
//
// An entry that waits for a session's private-project use is envoybus.ErrItemUndecided for a receiver that nothing else
// refuses: not the row's known projects, home and parties, and not its writer's sight. Two such entries are read at once,
// and only by a credential that proves its session: an old entry that a stored accept, answer or error of that session
// shows it had reached, and a new entry that names that session while nothing but the origin of a transcript is unknown.
// The mark of a person as the writer decides no delivery, since each session of the person has it.
//
// An entry that still waited for a session when a restore closed it is never decided, so it is refused and its item ends.
// An old entry that had reached its session waits for nothing and stays readable to it.
func RecipientMayReadStored(ctx context.Context, q store.Queryer, credential model.Actor, table, id, target string) (bool, error) {
	identity, err := recipientRowIdentity(table)
	if err != nil {
		return false, err
	}
	if credential.Credential == nil {
		if table == "events" && target != "" {
			return WriterSeesSession(ctx, q, table, id, target, credential.ID)
		}
		required, err := RecipientAccessRequired(ctx, q)
		return !required && err == nil, err
	}
	argument, err := CredentialArgument(credential)
	if err != nil {
		return false, err
	}
	arguments := []any{id, argument}
	reached, addressed := "false", "false"
	if credential.Kind == "session" && credential.ID != "" && credential.Credential.Session == credential.ID && slices.Contains(waitingEntryTables, table) {
		arguments = append(arguments, credential.ID)
		reached, addressed = waitingEntryNames(table, fmt.Sprintf("$%d::text", len(arguments)))
	}
	waiting, err := waitingEntryAnswer(table, "recipient.viewer", reached, addressed)
	if err != nil {
		return false, err
	}
	sees := "true"
	if target != "" {
		sees, arguments = bindWriterSeesSession(table, target, credential.ID, arguments)
	}
	answer := recipientRefused
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `with recipient as (select `+ResolveArgumentSQL("$2")+` as viewer)
			select coalesce((select case when not `+sees+` then '`+recipientRefused+`'
				when `+storedRowReadable(table, "item", "recipient.viewer", provenSessionMarks("recipient.viewer"))+` then '`+recipientAllowed+`'
				else `+waiting+` end
				from public.`+table+` item cross join recipient where `+identity+`), '`+recipientRefused+`')`, arguments...).Scan(&answer)
	})
	if err != nil {
		return false, err
	}
	if answer == recipientUndecided {
		return false, envoybus.ErrItemUndecided
	}
	return answer == recipientAllowed, nil
}

const (
	recipientAllowed   = "allowed"
	recipientRefused   = "refused"
	recipientUndecided = "undecided"
)

var waitingEntryTables = []string{"messages", "comments", "definitions"}

func waitingEntryNames(table, session string) (reached, addressed string) {
	proves := func(actor string) string {
		return actor + ` @> jsonb_build_object('kind', 'session', 'id', ` + session + `, 'proven', true)`
	}
	switch table {
	case "messages":
		return `exists(select from public.message_deliveries delivery
				left join public.messages reply on reply.id = delivery.reply_id
				where delivery.message_id = item.id and (` + proves("reply.author") + ` or ` + proves("delivery.error_author") + `
					or delivery.accepted_at is not null and delivery.session_id = ` + session + ` and exists(select from public.events receipt
						where receipt.type like 'message.%' and receipt.type = 'message.accepted'
							and coalesce(receipt.payload->>'message_id', receipt.payload->>'id') = item.id::text
							and receipt.payload->>'attempt' = delivery.attempt::text
							and receipt.payload->>'session_id' = ` + session + ` and ` + proves("receipt.actor") + `)))`,
			`item.target = 'session:' || ` + session
	case "comments":
		return `exists(select from public.comment_deliveries delivery
				left join public.comments reply on reply.id = delivery.reply_id
				where delivery.comment_id = item.id and (` + proves("reply.author") + ` or ` + proves("delivery.error_author") + `))`,
			`exists(select from public.comment_mentions mention
				where mention.comment_id = item.id and mention.target = 'session:' || ` + session + `)`
	default:
		return "false", `item.agent_question is not null and item.writer = ` + session
	}
}

func waitingEntryAnswer(table, viewerParam, reached, addressed string) (string, error) {
	wait, err := store.SessionUseWaitSQL(table, "item")
	if err != nil {
		return "", err
	}
	known, err := store.SessionUseKnownTargetsSQL(table, "item")
	if err != nil {
		return "", err
	}
	closed, err := store.SessionUseClosedSQL(table, "item")
	if err != nil {
		return "", err
	}
	return `(select case when waiting.cause is null then '` + recipientRefused + `'
			when not exists(select from jsonb_populate_record(item, jsonb_build_object('` + store.RowSecurityClasses[table].TargetColumn() + `', ` + known + `)) known
				where ` + storedRowReadable(table, "known", viewerParam, provenSessionMarks(viewerParam)) + `) then '` + recipientRefused + `'
			when waiting.cause = 'old' and ` + reached + ` then '` + recipientAllowed + `'
			when ` + closed + ` then '` + recipientRefused + `'
			when waiting.cause = 'origin' and ` + addressed + ` then '` + recipientAllowed + `'
			else '` + recipientUndecided + `' end
		from (select ` + wait + ` as cause offset 0) waiting)`, nil
}

// WriterSeesSession reads what WriterSeesSQL says. The queryer must be the system pool or a transaction of it.
func WriterSeesSession(ctx context.Context, q store.Queryer, table, id, target, session string) (bool, error) {
	identity, err := recipientRowIdentity(table)
	if err != nil {
		return false, err
	}
	clause, arguments := bindWriterSeesSession(table, target, session, []any{id})
	var sees bool
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select coalesce((select `+clause+`
			from public.`+table+` item where `+identity+`), false)`, arguments...).Scan(&sees)
	})
	return sees, err
}

// bindWriterSeesSession is writerSeesSession over parameters that it adds to arguments. PostgreSQL refuses a parameter
// that its statement never reads, and writerProjects reads no target of an event.
func bindWriterSeesSession(table, target, session string, arguments []any) (string, []any) {
	arguments = append(arguments, session)
	sessionParam := fmt.Sprintf("$%d::text", len(arguments))
	if table == "events" {
		return writerSeesSession(table, "", sessionParam), arguments
	}
	arguments = append(arguments, target)
	return writerSeesSession(table, fmt.Sprintf("$%d::text", len(arguments)), sessionParam), arguments
}

// WriterSeesSQL is whether the stored writer of the comment or message id may see session now. target is what the
// post is addressed to. The server's own post reaches every session: its notices must arrive.
func WriterSeesSQL(table, id, target, session string) string {
	return `coalesce((select ` + writerSeesSession(table, target, session) + `
		from public.` + table + ` item where item.id = ` + id + `), false)`
}

// WriterSeesTargetSQL is whether the stored writer of the comment or message id may see what the post is addressed
// to: the session that target names, or the project that a Legion role's name works for.
func WriterSeesTargetSQL(table, id, target string) string {
	return `coalesce((select ` + writerSees(table, target, `case when `+target+` like 'session:%'
			then `+SessionClause("substring("+target+" from 9)", "writer.viewer")+`
			else `+RoleProjectClause(roleProjectSQL("substring("+target+" from 6)"), "writer.viewer")+` end`) + `
		from public.` + table + ` item where item.id = ` + id + `), false)`
}

func writerSeesSession(table, target, session string) string {
	return writerSees(table, target, SessionClause(session, "writer.viewer"))
}

// writerSees is clause over writer.viewer, the viewer that the writer of item is now. A writer whose credential is
// gone sees nothing.
func writerSees(table, target, clause string) string {
	return `(coalesce(item.` + writerActor(table) + `->>'kind', '') = 'system' or coalesce((select ` + clause + `
		from (select ` + ResolveArgumentSQL("held.credential") + ` as viewer
			from (select ` + writerCredential(table, target) + ` as credential offset 0) held
			where held.credential is not null offset 0) writer), false))`
}

func writerActor(table string) string {
	if table == "events" {
		return "actor"
	}
	return "author"
}

// writerKeys are the person of the credential that wrote item, and the one project that the credential is held to. A
// comment takes its keys from its issue or its document and stores none of its writer, so its author names them.
func writerKeys(table string) (person, project string) {
	if table == "comments" {
		return `coalesce(item.author->>'owner', case item.author->>'kind' when 'user' then item.author->>'id' end)`,
			`item.author->>'project'`
	}
	return "item.writer_person", "item.writer_project"
}

// writerCredential is the credential that wrote item, with the grants of now: the row's person and the list of
// writerProjects. It resolves as a broker's, because only a person who came through the broker can have written
// without a people row, and that person counts as a full member.
func writerCredential(table, target string) string {
	person, _ := writerKeys(table)
	return `(select jsonb_build_object('person', nullif(lower(` + person + `), ''), 'broker', true,
			'agent', cardinality(credential.projects) > 0, 'listed', credential.projects)
		from (select ` + writerProjects(table, target) + ` as projects) credential
		where credential.projects is not null)`
}

// writerProjects is the list of the credential that wrote item, null once that credential is gone. A row records the
// project of a credential that is held to one. Any other list is on the first intent of the post for target, an empty one
// for a credential that lists none: whoever tries the post again, its writer is the one who wrote it. An event has no
// intent, and a post of an earlier build has no list there, so for those the list of a personal token is the token's own.
// A revoked token's event reaches nobody, while its post keeps the list, as a post with a list on its intent does. Nobody
// knows the list of any other post of an earlier build, so its writer counts as one held to the post's own project.
func writerProjects(table, target string) string {
	_, project := writerKeys(table)
	list := func(state, otherwise string) string {
		return `case when nullif(` + project + `, '') is null and item.` + writerActor(table) + `->'act' ? 'token_id'
			then (select token.projects from public.agent_tokens token
				where token.id::text = item.` + writerActor(table) + `->'act'->>'token_id'` + state + `)
			else ` + otherwise + ` end`
	}
	kinds := `'` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `'`
	switch table {
	case "events":
		return list(` and token.revoked_at is null`, `array_remove(array[nullif(`+project+`, '')], null)`)
	case "comments":
		kinds = `'` + model.IntentPostComment + `'`
	}
	return `coalesce(
			(select sent.writer_projects from public.delivery_intents sent
				where sent.post_kind in (` + kinds + `) and sent.post_id = item.id
				order by sent.target = ` + target + ` desc, sent.attempt limit 1),
			` + list("", `array[coalesce(nullif(`+project+`, ''), item.project_key, '')]`) + `)`
}

// RecipientStoredHasProject reports whether a stored row names any project. The mark of an undecided session is none.
func RecipientStoredHasProject(ctx context.Context, q store.Queryer, table, id string) (bool, error) {
	class, ok := store.RowSecurityClasses[table]
	if !ok || !class.Keyed() {
		return false, fmt.Errorf("recipient access: unsupported keyed table %q", table)
	}
	identity, err := recipientRowIdentity(table)
	if err != nil {
		return false, err
	}
	project := `item.` + class.KeyColumn() + ` is not null and item.` + class.KeyColumn() + ` <> ''`
	if class.HasTargets() {
		if class.EachTarget {
			project += ` or exists(select from unnest(item.` + class.TargetColumn() + `) target where target is not null and target <> '' and not public.session_use_undecided(target))`
		} else {
			project += ` or (item.` + class.TargetColumn() + ` is not null and item.` + class.TargetColumn() + ` <> '')`
		}
	}
	var scoped bool
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists(select from public.`+table+` item where `+identity+` and (`+project+`))`, id).Scan(&scoped)
	})
	return scoped, err
}

func recipientRowIdentity(table string) (string, error) {
	switch table {
	case "issues":
		return `item.key = $1::text`, nil
	case "events":
		return `item.id = $1::text::bigint`, nil
	case "comments", "messages", "asks", "artifacts", "broadcasts", "delivery_intents", "definitions":
		return `item.id = $1::text::uuid`, nil
	default:
		return "", fmt.Errorf("recipient access: unsupported table %q", table)
	}
}
