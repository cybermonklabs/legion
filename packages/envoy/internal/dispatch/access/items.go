package access

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

// IssueKeyHiddenClause is true of an issue key the viewer may not read: a key an issue holds, by
// that issue's project (IssueProjectClause), and a key no issue holds, by the project its prefix
// names, so that a key of a project the viewer may not read is hidden whether or not an issue
// holds it and a reader cannot tell a hidden issue from a missing one.
func IssueKeyHiddenClause(keyExpr, viewerParam string) string {
	return clause("IssueKeyHiddenClause", `(case when exists (select 1 from issues held_issue where held_issue.key = `+keyExpr+`)
		then not `+IssueProjectClause(keyExpr, viewerParam)+`
		else `+unseenProjectSQL(`array[substring(`+keyExpr+` from '^(.*)-[^-]*$')]`, viewerParam)+` end)`)
}

// ProjectKeyHiddenClause is true of a key that names a project which the viewer may not read. A key that no project
// holds, or null, hides nothing.
func ProjectKeyHiddenClause(keyExpr, viewerParam string) string {
	return clause("ProjectKeyHiddenClause", unseenProjectSQL(`array[`+keyExpr+`]`, viewerParam))
}

// RepositoryHiddenClause is true of a repository, as refs.ExternalRepo writes it, that is the default repository of no
// project which the viewer may read, so that the viewer may not read it. A viewer that sees every row still reads only a
// repository that some project has as its default repository.
func RepositoryHiddenClause(repoExpr, viewerParam string) string {
	return clause("RepositoryHiddenClause", `not exists (select 1 from projects repository_project
		where repository_project.default_repo = `+repoExpr+` and (`+EveryRowSeen(viewerParam)+`
			or `+ProjectClause("repository_project.key", viewerParam)+`))`)
}

// MissesListedProjectClause is true of a viewer whose credential lists a project that the viewer doesn't see, such as one
// that the person of the credential has left. The list alone can't tell that from one they never were in. The list of a
// token that lost a project no longer names it, so the projects that such a token was issued for count. What such a
// credential wrote outside any project can hold that project's words.
func MissesListedProjectClause(viewerParam string) string {
	return clause("MissesListedProjectClause", unseenProjectSQL(`array(select jsonb_array_elements_text(
		coalesce(nullif(`+viewerParam+`::jsonb->'issued', 'null'), nullif(`+viewerParam+`::jsonb->'lists', 'null'))))`, viewerParam))
}

// unseenProjectSQL asks the tables' owner, since a request under the row policies can't tell a hidden project from a key that
// no project holds. A statement bound at a cut judges by the projects of the present.
func unseenProjectSQL(keys, viewerParam string) string {
	return `(not ` + ViewerFlag(viewerParam, "all") + ` and public.dispatch_projects_unseen(` + keys + `,
		array(select jsonb_array_elements_text(` + viewerParam + `::jsonb->'sees'))))`
}

func ItemOwnerClause(issueExpr, artifactExpr, viewerParam string) string {
	project := `coalesce(` + issueProjectSQL(issueExpr) + `,
		(select item_document.project_key from artifacts item_document where item_document.id = ` + artifactExpr + `))`
	session := `(select item_file.session_id from artifacts item_file where item_file.id = ` + artifactExpr + `)`
	return clause("ItemOwnerClause", OwnedRowClause(project, session, viewerParam))
}

func OwnedRowClause(projectExpr, sessionExpr, viewerParam string) string {
	file := `(case when (` + sessionExpr + `) is not null then array['session:' || (` + sessionExpr + `)] end)::text[]`
	return clause("OwnedRowClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		else `+PartyClause(file, viewerParam)+` end)`)
}

func ConversationFilePostClause(projectExpr, sessionExpr, viewerParam string) string {
	return clause("ConversationFilePostClause", `(case when `+projectExpr+` is null then `+sessionExpr+` is not null
		else `+ProjectClause(projectExpr, viewerParam)+` end)`)
}

func DocumentClause(alias, viewerParam string) string {
	return clause("DocumentClause", `(case when `+alias+`.project_key is not null then `+ProjectClause(alias+`.project_key`, viewerParam)+
		` else `+PartyClause(`array['session:' || `+alias+`.session_id]`, viewerParam)+` end)`)
}

// ItemClause passes a comment or an ask, the row alias names, as ItemOwnerClause passes its owner,
// with no read of the issue it belongs to. The two can differ only over an issue_key or an
// artifact_id that no row holds, which the foreign keys on both columns exclude.
func ItemClause(alias, viewerParam string) string {
	return clause("ItemClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else exists (select 1 from artifacts owner_document where owner_document.id = `+alias+`.artifact_id
			and `+DocumentClause("owner_document", viewerParam)+` offset 0) end)`)
}

// MessagePartiesSQL is the parties by which DirectMessageClause passes the direct message idExpr.
//
// The parties are null while a project is private where the statement may not read the conversation's first message: a request
// that row security holds from that one cannot name who wrote it, and null parties pass no reader (PartyClause). A post between
// the two that the request may not read changes nothing, since ConversationFirstSQL finds the first message past it.
func MessagePartiesSQL(idExpr string) string {
	return postPartiesSQL("message", "messages", `case when post.target like 'session:_%' then substr(post.target, 9) end`, idExpr)
}

// ConversationFirstSQL is the id of the post that began the direct conversation of the post postExpr, a uuid, and null where
// Dispatch stores no such post. kind is "message" or "comment", the form that the post is kept in. It names the first post also
// for a request that row security holds from that one or from a post between the two, and says nothing else about any of them.
// Every statement that a request can run asks it here and follows no answers itself: a walk that ends at a hidden row would take
// that row for the end of the conversation.
func ConversationFirstSQL(kind, postExpr string) string {
	return `public.dispatch_conversation_first('` + kind + `', ` + postExpr + `)`
}

func postPartiesSQL(kind, table, addressed, idExpr string) string {
	return `(select case when coalesce(cardinality(post_node.parties), 0) = 0
				or not (select public.dispatch_privacy_active() or ` + store.MayHideSQL + `)
			then post_node.parties
			else (
				with began as (
					select ` + ConversationFirstSQL(kind, store.CastableUUID("post_node.id")) + ` as id offset 0
				), root as (
					select post.author, ` + addressed + ` as addressed from ` + table + ` post where post.id = (select id from began)
				), named as (
					select ` + writingSession("post_node.made_by") + ` as session, true as wrote, true as reads
					union all
					select ` + writingSession("author") + `, true, false from root
					union all
					select addressed, false, true from root
				)
				select case when (select id from began) is null or exists (select from root) then post_node.parties || array(
					select distinct stands.party from named
					cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
					where named.session is not null and stands.holds and stands.party <> all(post_node.parties)
					order by stands.party) end) end
		from graph_nodes post_node
		where post_node.kind = '` + kind + `' and post_node.id = ` + idExpr + `)::text[]`
}

// ConversationPartiesSQL names those whom a reader of an answer in a direct conversation has to be allowed to see, where the agent
// that the conversation is addressed to wrote the answer: the parties by which DirectMessageClause passes that answer. rootIDExpr is
// the id of the conversation's first message. The agent that wrote it reads that message, and stands here without the exemption.
func ConversationPartiesSQL(rootIDExpr string) string {
	return `(select case when coalesce(cardinality(root_node.parties), 0) = 0
				or not (select public.dispatch_privacy_active() or ` + store.MayHideSQL + `)
			then root_node.parties
			else root_node.parties || array(
				select distinct stands.party from (select ` + store.CastableUUID("root_node.id") + ` as id offset 0) first_message
				join messages began on began.id = first_message.id
				cross join lateral (values ('session:' || ` + writingSession("began.author") + `),
					(case when began.target like 'session:_%' then began.target end),
					(case when began.target like 'session:_%' then 'reader:' || began.target end)) stands(party)
				where stands.party <> all(root_node.parties)
				order by stands.party) end
		from graph_nodes root_node
		where root_node.kind = 'message' and root_node.id = ` + rootIDExpr + `)::text[]`
}

func writingSession(actor string) string {
	return `coalesce(nullif(` + actor + `->'act'->>'session', ''), case when ` + actor + `->>'kind' = 'session' then nullif(` + actor + `->>'id', '') end)`
}

// DirectMessageClause passes the direct message idExpr by those whom its reader has to be allowed to see: the parties of its
// conversation and, while a project is private or a person may be limited, the session that wrote it and the one that wrote the
// conversation's first message. The stored parties name the author and the target of the first message, and an agent that works for a person writes
// as that person, so they do not name its session.
//
// Two sessions need not see the others then, and stand there as "reader:session:<id>" too: the one that the conversation is
// addressed to, which goes on working with what it was sent, and the one that wrote the message. An agent that began a
// conversation with a hidden one is neither for its answers, and does not read them.
//
// A viewer who is not open also has to see the project that the message stands in (DirectProjectClause).
func DirectMessageClause(idExpr, viewerParam string) string {
	return `(` + partiesClause(MessagePartiesSQL(idExpr), viewerParam) + ` and ` + DirectProjectClause("messages", idExpr, viewerParam) + `)`
}

// DirectProjectClause passes the direct post idExpr, a row of table ("messages" or "comments"), unless the viewer is not open and
// the post stands in a project that they do not see. A post stands in the project of its writer, or of the agent that it is
// addressed to. An open viewer is judged by the agents of the conversation alone, which a private project hides.
func DirectProjectClause(table, idExpr, viewerParam string) string {
	return clause("DirectProjectClause", `(`+ViewerFlag(viewerParam, "open")+` or not exists (
		select from (select `+store.CastableUUID(idExpr)+` as id offset 0) judged
		join `+table+` placed on placed.id = judged.id
		where placed.project_key is not null and not `+ProjectClause("placed.project_key", viewerParam)+`
		offset 0))`)
}

func partiesClause(parties, viewerParam string) string {
	return `(` + EveryRowSeen(viewerParam) + ` or (select ` + PartyClause("stated.parties", viewerParam) + ` from (select ` + parties + ` as parties offset 0) stated))`
}

// DirectPostPartiesSQL is the parties of the post of a direct conversation with the id of idExpr, which is kept as a message or as a
// comment, by the rule of MessagePartiesSQL for both. It is null for a post that has no node.
func DirectPostPartiesSQL(idExpr string) string {
	return `coalesce(` + MessagePartiesSQL(idExpr) + `, ` + postPartiesSQL("comment", "comments", `nullif(post.direct_session_id, '')`, idExpr) + `)`
}

// AttemptPartiesSQL names those whom a reader of what became of an attempt to deliver the direct message idExpr has to be allowed
// to see. That belongs to the agent that the conversation is addressed to, as its answer does, so it has the parties of the
// conversation (ConversationPartiesSQL), also for an agent that wrote the message and reads it. A message of which only the node is
// stored is its own conversation.
func AttemptPartiesSQL(idExpr string) string {
	return ConversationPartiesSQL(`coalesce(` + ConversationFirstSQL("message", store.CastableUUID(idExpr)) + `::text, ` + idExpr + `)`)
}

// DirectEventClause passes an event of a direct conversation as the post that it is of, which is kept as a message or as a comment.
// Four events of a message say what the message is. Every other one says what became of it, and has to pass as AttemptClause passes
// that too: an agent may read what it wrote to an agent that it may not see, and a post by an agent that the viewer may not see can
// stand in a conversation of agents that they may. So an event that is new here is kept back until this names it. typeExpr is the
// event's type and postExpr the id of its post.
func DirectEventClause(typeExpr, postExpr, viewerParam string) string {
	return clause("DirectEventClause", `(`+partiesClause(DirectPostPartiesSQL(postExpr), viewerParam)+`
		and `+DirectProjectClause("messages", postExpr, viewerParam)+` and `+DirectProjectClause("comments", postExpr, viewerParam)+`
		and case when `+typeExpr+` like 'message.%' and `+typeExpr+` not in ('`+strings.Join([]string{
		model.MessageCreated.Type(), model.MessageAnswered.Type(), model.MessageEdited.Type(), model.MessageDeleted.Type(),
	}, `', '`)+`')
			then `+partiesClause(AttemptPartiesSQL(postExpr), viewerParam)+` else true end)`)
}

// AttemptClause passes what became of the attempts to deliver the message at alias. That belongs to the agent that the conversation
// is addressed to, as its answer does, so it has the parties of the conversation (ConversationPartiesSQL), also for an agent that
// wrote the message and reads it. A message of which only the node is stored is its own conversation. For the message of an issue
// it is MessageClause.
func AttemptClause(alias, viewerParam string) string {
	return clause("AttemptClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else `+partiesClause(AttemptPartiesSQL(alias+`.id::text`), viewerParam)+` end)`)
}

func MessageClause(alias, viewerParam string) string {
	return clause("MessageClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else `+DirectMessageClause(alias+`.id::text`, viewerParam)+` end)`)
}

// ConversationClause passes a direct conversation, the row of its first message at alias, when the viewer may read an answer in it
// from the agent that it is addressed to (ConversationPartiesSQL). A list or a count of conversations asks it, and not MessageClause
// of the first message, which an agent reads that wrote to one whose answers it may not read. For the message of an issue it is
// MessageClause.
func ConversationClause(alias, viewerParam string) string {
	return clause("ConversationClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else `+partiesClause(ConversationPartiesSQL(alias+`.id::text`), viewerParam)+` end)`)
}

// ResultClause passes a check result, the check_results row resultExpr names, when the viewer sees
// both issues it names: the issue it was recorded on and the issue that holds its check.
func ResultClause(resultExpr, viewerParam string) string {
	return clause("ResultClause", IssueProjectClause(resultExpr+`.issue_key`, viewerParam)+
		` and (`+resultExpr+`.check_issue_key is null or `+IssueProjectClause(resultExpr+`.check_issue_key`, viewerParam)+`)`)
}

// StoreNodeClause passes a node the graph store holds alone, the graph_nodes row at alias: by the project where the row
// names one, else by its conversation's party rule where it names parties. Null and empty parties alike name none (a
// scope write can store either). A node of neither passes for every reader, except a question that was asked of the command
// bar: it can hold a hidden project's words, and nobody can tell from its row. So unless the reader sees every row, it passes
// a person at their own sign-in and the session that asked it, unless that session's list names a project that it doesn't
// see (MissesListedProjectClause), and no other agent or token of the person. The caller of the clause holds such a
// question to its author.
func StoreNodeClause(alias, viewerParam string) string {
	return clause("StoreNodeClause", `(case when `+alias+`.project_key is not null then `+ProjectClause(alias+`.project_key`, viewerParam)+`
		when coalesce(cardinality(`+alias+`.parties), 0) > 0 then `+PartyClause(alias+`.parties`, viewerParam)+`
		when `+alias+`.kind = 'interaction' then `+unplacedQuestionClause(alias, viewerParam)+`
		else true end)`)
}

// The first test isn't "not ViewerFlag(private)", which would also pass a viewer that doesn't say whether a project is
// private. A run that a person started names their login as its maker, and a session can carry the same name, so the
// maker's kind counts too.
func unplacedQuestionClause(alias, viewerParam string) string {
	return `(` + viewerParam + `::jsonb->>'private' = 'false' and ` + ViewerFlag(viewerParam, "open") + ` or ` + ViewerFlag(viewerParam, "all") + ` or ` + ViewerFlag(viewerParam, "own_sign_in") + `
			or ` + alias + `.made_by->>'kind' = 'session' and ` + alias + `.made_by->>'id' = ` + viewerParam + `::jsonb->>'session'
				and not ` + MissesListedProjectClause(viewerParam) + `)`
}

func issueProjectSQL(keyExpr string) string {
	return `(select clause_issue.project_key from issues clause_issue where clause_issue.key = ` + keyExpr + `)`
}

// KeyProjectSQL is the project of the issue keyExpr names, read from the key with no read of the
// issue: an issue's key is its project's key, a hyphen and its number, which the trigger
// issues_key_has_project_prefix holds over every update. It is for a key a foreign key keeps an
// issue's, such as a comment's issue_key: it answers the prefix of any other text as a project,
// whether or not an issue holds that key.
func KeyProjectSQL(keyExpr string) string { return `split_part(` + keyExpr + `, '-', 1)` }
