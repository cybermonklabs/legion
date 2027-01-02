package access

import (
	"strings"
	"unicode"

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

// CommentPartiesSQL names those whom a reader of the post idExpr of a direct conversation has to be allowed to see: the author of
// its first post, the session that it is addressed to and, while a project is private or a person may be limited, the session that
// wrote the post and the one that wrote the first. An agent that works for a person writes as that person, so the authors do not
// name its session.
//
// No condition on a post's id holds a coalesce. PostgreSQL takes one for a leak, so under the row policies it would read every
// comment in place of the one that the index names.
//
// Two sessions need not see the others then, and stand there as "reader:session:<id>" too: the one that the conversation is
// addressed to, which goes on working with what it was sent, and the one that wrote the post. An agent that began a conversation
// with a hidden one is neither for its answers, and does not read them.
func CommentPartiesSQL(idExpr string) string {
	return fragment("CommentPartiesSQL", directPartiesSQL(idExpr, `(`+writingSession("direct_post.author")+`, true, true),`))
}

// ConversationPartiesSQL names those whom a reader of what the session that a direct conversation is addressed to answered in it
// has to be allowed to see. idExpr is the id of any post of the conversation. What became of the attempts to deliver a post
// belongs to that session as its answers do, also for the agent that wrote the post and reads it.
func ConversationPartiesSQL(idExpr string) string {
	return fragment("ConversationPartiesSQL", directPartiesSQL(idExpr, ""))
}

func directPartiesSQL(idExpr, writer string) string {
	return `(select case when not (select public.dispatch_privacy_active() or ` + store.MayHideSQL + `) then held.parties
			else held.parties || array(
				select distinct stands.party
				from (values ` + writer + `
					(` + writingSession("direct_root.author") + `, true, false),
					(direct_root.direct_session_id, false, true)) named(session, wrote, reads)
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(held.parties)
				order by stands.party) end
		from comments direct_post
		join comments direct_root on direct_root.id = case when direct_post.reply_to is null then direct_post.id else direct_post.reply_to end
		cross join lateral (select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || ` + canonicalLoginSQL(`direct_root.author->>'id'`) + `
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || ` + canonicalLoginSQL(`direct_root.author->>'owner'`) + `
			end,
			'session:' || direct_root.direct_session_id], null) as parties) held
		where direct_post.id = (` + idExpr + `))::text[]`
}

func writingSession(actor string) string {
	return `coalesce(nullif(` + actor + `->'act'->>'session', ''), case when ` + actor + `->>'kind' = 'session' then nullif(` + actor + `->>'id', '') end)`
}

func partiesClause(parties, viewerParam string) string {
	return `(` + EveryRowSeen(viewerParam) + ` or (select ` + PartyClause("stated.parties", viewerParam) + ` from (select ` + parties + ` as parties offset 0) stated))`
}

// CommentClause passes a comment, the comments row alias names: one of an issue or a document by
// ownedClause, its owner's own rule, and one of neither, a direct post, by its parties
// (CommentPartiesSQL).
func CommentClause(alias, ownedClause, viewerParam string) string {
	return clause("CommentClause", `(case when `+alias+`.issue_key is null and `+alias+`.artifact_id is null
		then `+DirectPostClause(alias+`.id`, viewerParam)+`
		else `+ownedClause+` end)`)
}

// DirectPostClause passes the post idExpr of a direct conversation by its parties (CommentPartiesSQL). A viewer who is not open
// also has to see the project that the post stands in (DirectProjectClause).
func DirectPostClause(idExpr, viewerParam string) string {
	return `(` + partiesClause(CommentPartiesSQL(idExpr), viewerParam) + ` and ` + DirectProjectClause(idExpr, viewerParam) + `)`
}

// DirectProjectClause passes the direct post idExpr, a uuid, unless the viewer is not open and the post stands in a project that
// they do not see. A post stands in the project of its writer, or of the agent that it is addressed to. An open viewer is judged by
// the agents of the conversation alone, which a private project hides.
func DirectProjectClause(idExpr, viewerParam string) string {
	return clause("DirectProjectClause", `(`+ViewerFlag(viewerParam, "open")+` or not exists (
		select from comments placed
		where placed.id = (`+idExpr+`) and placed.project_key is not null and not `+ProjectClause("placed.project_key", viewerParam)+`
		offset 0))`)
}

// PostClause is CommentClause of a comment of any kind, with ItemClause as its owner's rule.
func PostClause(alias, viewerParam string) string {
	return CommentClause(alias, ItemClause(alias, viewerParam), viewerParam)
}

// ConversationClause passes a direct conversation, the row of any post of it at alias, when the viewer may read what the session
// that it is addressed to answers in it (ConversationPartiesSQL). A list or a count of conversations asks it, and not PostClause of
// the first post, which an agent reads that wrote to one whose answers it may not read. What became of the attempts to deliver a
// post asks it too. For a comment of an issue or a document it is PostClause.
func ConversationClause(alias, viewerParam string) string {
	return clause("ConversationClause", `(case when `+alias+`.issue_key is null and `+alias+`.artifact_id is null
		then `+partiesClause(ConversationPartiesSQL(alias+`.id`), viewerParam)+`
		else `+ItemClause(alias, viewerParam)+` end)`)
}

// DirectEventClause passes an event of a direct conversation as the post that it is of (CommentPartiesSQL). Four events of a message
// and four of a comment say what the post is. Every other one says what became of it, and has to pass by ConversationPartiesSQL too:
// an agent may read what it wrote to an agent that it may not see, and a post by an agent that the viewer may not see can stand in a
// conversation of agents that they may. So an event that is new here is kept back until this names it. typeExpr is the event's type
// and postExpr the id of its post, which a message of an older build shares with the comment that it is kept as.
func DirectEventClause(typeExpr, postExpr, viewerParam string) string {
	post := `(select ` + store.CastableUUID(postExpr) + `)`
	return clause("DirectEventClause", `(`+DirectPostClause(post, viewerParam)+`
		and case when (`+typeExpr+` like 'message.%' or `+typeExpr+` like 'comment.%') and `+typeExpr+` not in ('`+strings.Join([]string{
		model.MessageCreated.Type(), model.MessageAnswered.Type(), model.MessageEdited.Type(), model.MessageDeleted.Type(),
		model.CommentCreated.Type(), model.CommentAnswered.Type(), model.CommentEdited.Type(), model.CommentDeleted.Type(),
	}, `', '`)+`')
			then `+partiesClause(ConversationPartiesSQL(post), viewerParam)+` else true end)`)
}

// ItemClause passes a comment or an ask, the row alias names, as ItemOwnerClause passes its owner,
// with no read of the issue it belongs to. The two can differ only over an issue_key or an
// artifact_id that no row holds, which the foreign keys on both columns exclude.
func ItemClause(alias, viewerParam string) string {
	return clause("ItemClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else exists (select 1 from artifacts owner_document where owner_document.id = `+alias+`.artifact_id
			and `+DocumentClause("owner_document", viewerParam)+` offset 0) end)`)
}

func canonicalLoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + whiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

var whiteSpaceSQL = func() string {
	var set strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	return set.String()
}()

// ResultClause passes a check result, the check_results row resultExpr names, when the viewer sees
// both issues it names: the issue it was recorded on and the issue that holds its check.
func ResultClause(resultExpr, viewerParam string) string {
	return clause("ResultClause", IssueProjectClause(resultExpr+`.issue_key`, viewerParam)+
		` and (`+resultExpr+`.check_issue_key is null or `+IssueProjectClause(resultExpr+`.check_issue_key`, viewerParam)+`)`)
}

// RepeatedResultClause is ResultClause for a reader of what a result says. A carried pass repeats the run, the surface and
// the negative control of an earlier pass of its check, so it passes where the viewer also sees such a pass with the same
// words. That pass can be a carried one itself, so the clause follows them to one that repeats none.
func RepeatedResultClause(resultExpr, viewerParam string) string {
	const members = `id, check_artifact_id, check_block_id, commit_sha, carried_from, run, surface, negative_control, event_seq, created_at`
	of := func(row string) string { return row + `.` + strings.ReplaceAll(members, `, `, `, `+row+`.`) }
	return clause("RepeatedResultClause", ResultClause(resultExpr, viewerParam)+` and (`+resultExpr+`.carried_from is null or exists (
		with recursive repeated(`+members+`) as (
			select `+of(resultExpr)+`
			union
			select `+of(`earlier`)+`
			from repeated later
			join check_results earlier on earlier.check_artifact_id = later.check_artifact_id and earlier.check_block_id = later.check_block_id
			where earlier.verdict = 'pass' and earlier.commit_sha = later.carried_from
				and earlier.run = later.run and earlier.surface = later.surface and earlier.negative_control = later.negative_control
				and case when earlier.event_seq is null or later.event_seq is null
					then (earlier.created_at, earlier.id) < (later.created_at, later.id)
					else earlier.event_seq < later.event_seq end
				and `+IssueProjectClause(`earlier.issue_key`, viewerParam)+`
		)
		select from repeated where repeated.carried_from is null))`)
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
