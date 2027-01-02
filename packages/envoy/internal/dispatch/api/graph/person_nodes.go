package graph

import (
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"context"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"time"
)

func (s *Server) listPersonNodes(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, shown, err := s.ReadPersonNodes(r.Context(), caller, credential, r.PathValue("login"), nil, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !shown {
		core.WriteError(w, r, apicode.NotFound, "not found")
		return
	}
	PersonNodeTitleTrees(read.Rows, texttrees.Wanted(r))
	routing.WriteJSON(w, http.StatusOK, read)
}

const personNodeTitleRunes = 240

type PersonNode struct {
	Kind       string                   `json:"kind"`
	ID         string                   `json:"id"`
	Relations  []string                 `json:"relations"`
	Title      string                   `json:"title"`
	TitlePiece bool                     `json:"title_piece,omitempty" description:"True where title is a piece of the node's text rather than its start, so a U+FEFF it starts with is its first character, as title_tree reads it. Absent where title starts the node's text, whose one leading U+FEFF is a byte order mark. Sent only beside title_tree, for a caller that sent Dispatch-Trees: 1."`
	TitleTree  displaymodel.DisplayTree `json:"title_tree,omitempty"`
	CreatedAt  time.Time                `json:"created_at"`
	Href       string                   `json:"href"`
	State      string                   `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility,omitempty" enum:"project,author"`
	EditedAt   *time.Time               `json:"edited_at,omitempty"`
	DeletedAt  *time.Time               `json:"deleted_at,omitempty"`
	DeletedBy  *model.Actor             `json:"deleted_by,omitempty"`
	model.NamedDocument
}

type PersonNodes struct {
	Person string       `json:"person"`
	Rows   []PersonNode `json:"rows"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

var personSessionsQuery = `
	with recursive sessions(session, asserted) as (
		(select t.from_id, t.asserted from graph_tuples t
		where ` + core.PersonNodeProof + `
		order by t.from_id, t.seq desc limit 1)
		union all
		select later.from_id, later.asserted from sessions cross join lateral (
			select t.from_id, t.asserted from graph_tuples t
			where ` + core.PersonNodeProof + ` and t.from_id > sessions.session
			order by t.from_id, t.seq desc limit 1
		) later
	) select session from sessions where asserted`

// personNodeTies reads the nodes that the person wrote and those that were delivered to one of the sessions that the
// parameter sessions lists.
func personNodeTies(sessions string) string {
	return `
	with ties as (
		select from_kind, from_id, '` + graphstore.TupleAuthoredBy + `'::text as relation from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1 and t.kind = '`+graphstore.TupleAuthoredBy+`'`) + `
		) current where asserted
		union all
		select from_kind, from_id, '` + graphstore.TupleDeliveredTo + `' from (
			` + graphstore.CurrentTupleRead(`t.to_id, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindSession+`' and t.kind = '`+graphstore.TupleDeliveredTo+`'
			  and t.to_id = any(`+sessions+`::text[])`) + `
		) current where asserted
	)`
}

const personNodeNotGone = refs.StoredState + ` is distinct from '` + graphstore.StateGone + `'`

var tieStoredJoin, _ = refs.StoredNodeJoin("tie.from_kind", "tie.from_id")

// personPageShownHidingQuery asks for a node that the reader sees by the rules of personNodesHidingQuery, so that a person
// whose every node is hidden is answered as one who isn't there. It asks for every kind, those that the list leaves out too.
// A comment and a message go by the row of the comment, since the node of a direct post doesn't name the session that wrote it.
// The node of any other kind stores all that its own rule asks for.
var personPageShownHidingQuery = personNodeTies("$4") + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and exists (
		select 1 from ties tie
		` + tieStoredJoin + `
		where ` + refs.VisibleNode("tie.from_kind", "tie.from_id", "$2") + `
		  and ` + personNodeNotGone + `
		  and (case when tie.from_kind in ('` + graphstore.KindComment + `', '` + graphstore.KindMessage + `')
		    then exists (select 1 from ` + store.RowByKey("comments", "c", "id", store.CastableUUID("tie.from_id")) + ` where ` + access.PostClause("c", "$3") + `)
		    else exists (select 1 from graph_nodes n where n.kind = tie.from_kind and n.id = tie.from_id
		      and ` + access.StoreNodeClause("n", "$3") + `
		      and (` + graphstore.AddressKindSQL("n.kind", "n.id") + ` not in (` + store.QuoteLiterals(refs.StandingKinds()) + `)
		        or ` + access.IssueProjectClause(refs.StandingIssueSQL("n.kind", "n.id", "$3"), "$3") + `)) end)
	)`

var personNodesPageColumns = `select page.total, page.kind, page.id, page.relations,
	       coalesce(case page.kind
	         when '` + graphstore.KindComment + `' then comment.body
	         when '` + graphstore.KindInteraction + `' then stored.attributes->>'` + graphstore.AttributeWords + `'
	         else ` + refs.StandingTextSQL("stored", "$2") + `
	       end, ''),
	       page.created_at,
	       case
	         when page.kind <> '` + graphstore.KindComment + `' then coalesce('/issues/' || page.issue_key, '')
	         when comment.issue_key is not null then '/issues/' || comment.issue_key || '/comments/' || page.id
	         else '/projects/' || comment.project_key || '/documents/' || comment.slug || '?comment=' || page.id
	       end,
	       page.stored_state, page.stored_visibility, comment.edited_at, comment.deleted_at, comment.deleted_by,
	       ` + refs.ScopeColumnByKind("page.kind", store.CastableUUID("page.id"), "$2")

func personNodesPageTexts(body string) string {
	return `left join lateral (
		select ` + body + `, c.issue_key, c.edited_at, c.deleted_at, c.deleted_by, owner.project_key, owner.slug
		from ` + store.RowByKey("comments", "c", "id", store.CanonicalUUID("page.id")) + `
		left join artifacts owner on owner.id = c.artifact_id
		where page.kind = '` + graphstore.KindComment + `'
		limit 1
	) comment on true
	left join lateral (
		select n.kind, n.id, n.attributes from graph_nodes n
		where page.kind <> '` + graphstore.KindComment + `' and n.kind = page.stored_kind and n.id = page.id
		limit 1
	) stored on true
	`
}

// personNodesByOffset is the order that an offset counts in, over the columns of row. Where addressed is set,
// it is the order of ops.Paging, so that the page behind a place goes on from a page by offset.
func personNodesByOffset(row string, addressed bool) string {
	kind, id := row+`kind`, row+`id`
	if addressed {
		kind, id = personNodeKindListed(kind)+` collate "C"`, id+` collate "C"`
	}
	return `order by ` + row + `created_at desc, ` + kind + `, ` + id + ` desc`
}

func personNodesHidingSources(addressed bool) string {
	placed := ""
	if addressed {
		placed = ` and ` + refs.PlacedClause("n", "$6")
	}
	return personNodeTies("$7") + `, unlike as (
		` + refs.UnlikeComments("$2") + `
	), written as (
		select c.id::text as id, c.created_at, c.issue_key, c.artifact_id
		from comments c
		where c.id = any(array(
			select tie.id from (
				select ` + store.CastableUUID("from_id") + ` as id, from_id from ties where from_kind = '` + graphstore.KindComment + `' offset 0
			) tie where tie.id::text = tie.from_id))
		  and c.id::text not in (select id from unlike where stored_state = '` + graphstore.StateGone + `' or seen is false)
		  and ` + access.ItemClause("c", "$6") + `
	), others as (
		select * from (
			select ` + graphstore.AddressKindSQL("n.kind", "n.id") + ` as kind, n.id, h.relations, n.made_at as created_at, n.kind as stored_kind,
			       ` + refs.StoredRowOf("n") + `,
			       case when n.kind <> '` + graphstore.KindInteraction + `' then ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` end as issue_key,
			       n.project_key
			from (
				select from_kind, from_id, array_agg(distinct relation order by relation) as relations
				from ties
				where ` + graphstore.AddressKindSQL("from_kind", "from_id") + ` in (` + store.QuoteLiterals(core.PersonNodeKindsBesideComments) + `)
				group by from_kind, from_id
			) h
			join graph_nodes n on n.kind = h.from_kind and n.id = h.from_id
			where n.state <> '` + graphstore.StateGone + `'
			  and ` + refs.VisibleRow("n", "$2") + `
			  and ` + access.StoreNodeClause("n", "$6") + placed + `
			offset 0
		) stored
		where (stored.kind = '` + graphstore.KindInteraction + `' or (stored.issue_key is not null and ` + access.IssueProjectClause("stored.issue_key", "$6") + `))
		  and ` + fmt.Sprintf(core.InAskedProjects, `stored.project_key`) + `
	), places as (
		select place.issue_key, place.artifact_id, place.comments,
		       (i.key is not null or a.id is not null) and ` + fmt.Sprintf(core.InAskedProjects, `coalesce(i.project_key, a.project_key)`) + ` as listed
		from (select issue_key, artifact_id, count(*) as comments from written group by issue_key, artifact_id) place
		left join issues i on i.key = place.issue_key
		left join artifacts a on a.id = place.artifact_id
	)`
}

func personNodesHidingQuery(addressed bool) string {
	return personNodesHidingSources(addressed) + `, chosen as (
		select * from (
			(select '` + graphstore.KindComment + `'::text as kind, id, null::text[] as relations, created_at, '` + graphstore.KindComment + `'::text as stored_kind,
			        null::text as stored_state, null::text as stored_visibility, null::text as issue_key
			from written
			where (coalesce(issue_key, ''), coalesce(artifact_id::text, '')) not in (
				select coalesce(issue_key, ''), coalesce(artifact_id::text, '') from places where listed is not true)
			order by created_at desc, id desc
			limit $3::bigint + least($4::bigint, 9223372036854775807 - $3::bigint))
			union all
			select kind, id, relations, created_at, stored_kind, stored_state, stored_visibility, issue_key from others
		) listed
		` + personNodesByOffset("", addressed) + `
		limit $3 offset $4
	), related as materialized (
		select from_id, array_agg(distinct relation order by relation) as relations
		from ties
		where case when from_kind = '` + graphstore.KindComment + `' then from_id in (select id from chosen where kind = '` + graphstore.KindComment + `') end
		group by from_id
	)
	` + personNodesPageColumns + `
	from (
		select (select count(*) from others) + (select coalesce(sum(comments), 0)::bigint from places where listed) as total,
		       chosen.kind, chosen.id, coalesce(chosen.relations, related.relations) as relations, chosen.created_at, chosen.stored_kind,
		       coalesce(chosen.stored_state, unlike.stored_state) as stored_state,
		       coalesce(chosen.stored_visibility, unlike.stored_visibility) as stored_visibility, chosen.issue_key
		from chosen
		left join related on chosen.kind = '` + graphstore.KindComment + `' and related.from_id = chosen.id
		left join unlike on chosen.kind = '` + graphstore.KindComment + `' and unlike.id = chosen.id
	) page
	` + personNodesPageTexts(refs.StatusCommentBodySQL("c.body", "c.author", "$6")+` as body`) + personNodesByOffset("page.", addressed)
}

type personRead struct {
	tx           pgx.Tx
	login        string
	reader       model.Actor
	seen, viewer any
	hides        bool
	sessions     []string
	shown        bool
}

func (s *Server) openPersonRead(ctx context.Context, credential model.Actor, rawLogin string) (read personRead, err error) {
	read = personRead{login: model.CanonicalLogin(rawLogin), seen: refs.VisibilityArg(credential)}
	if read.reader, err = s.GraphReader(ctx, credential); err != nil {
		return read, err
	}
	viewer, err := refs.ViewerArg(read.reader)
	if err != nil {
		return read, err
	}
	read.viewer = viewer
	if read.tx, err = s.Deps.Store.Pool.Snapshot(ctx); err != nil {
		return read, err
	}
	defer func() {
		if err != nil {
			_ = read.tx.Rollback(ctx)
		}
	}()
	isShown, asked := personPageShownKeptQuery, []any{read.login, read.seen}
	if read.hides = !access.SeesEveryRow(*read.reader.Viewer); read.hides {
		if read.sessions, err = s.seenSessionsOfPerson(ctx, read.tx, read.login, *read.reader.Viewer); err != nil {
			return read, err
		}
		isShown, asked = personPageShownHidingQuery, append(asked, read.viewer, read.sessions)
	}
	defer core.AuthTimeOf(ctx).Span()()
	return read, read.tx.QueryRow(ctx, isShown, asked...).Scan(&read.shown)
}

func (s *Server) ReadPersonNodes(ctx context.Context, caller, credential model.Actor, rawLogin string, projects []string, limit, offset int) (PersonNodes, bool, error) {
	if projects == nil {
		projects = []string{}
	}
	read, err := s.openPersonRead(ctx, credential, rawLogin)
	if err != nil {
		return PersonNodes{}, false, err
	}
	defer read.tx.Rollback(ctx)
	response := PersonNodes{Person: read.login, Rows: []PersonNode{}, Limit: limit, Offset: offset}
	if !read.shown {
		return response, read.login == caller.ID, nil
	}
	response.Rows, response.Total, err = s.personRowsFrom(ctx, read, false, projects, limit, offset)
	return response, true, err
}

func (s *Server) personRowsFrom(ctx context.Context, read personRead, addressed bool, projects []string, limit, offset int) ([]PersonNode, int, error) {
	query, listed := personNodesKeptQuery(addressed), []any{read.login, read.seen, limit, offset, projects, read.viewer}
	if read.hides {
		query, listed = personNodesHidingQuery(addressed), append(listed, read.sessions)
	}
	s.Hooks.BeforePersonPageRows()
	rows, err := read.tx.Query(ctx, query, listed...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	listedRows, total := []PersonNode{}, 0
	for rows.Next() {
		var row PersonNode
		var body string
		var stored refs.StoredNode
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		var scope *string
		if err := rows.Scan(&total, &row.Kind, &row.ID, &row.Relations, &body, &row.CreatedAt, &row.Href,
			&stored.State, &stored.Visibility, &editedAt, &deletedAt, &deletedBy, &scope); err != nil {
			return nil, 0, err
		}
		row.State, row.Visibility = refs.StoredStateAndVisibility(stored)
		row.Title, row.TitlePiece = refs.FirstLineWithin(body, s.Deps.Origins, personNodeTitleRunes)
		row.CreatedAt = row.CreatedAt.UTC()
		if editedAt != nil {
			edited := editedAt.UTC()
			row.EditedAt = &edited
		}
		if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return nil, 0, err
		}
		if row.DeletedBy != nil {
			row.DeletedBy = new(core.VisibleActor(ctx, "", *row.DeletedBy))
		}
		if row.Kind == graphstore.KindComment {
			row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
		}
		listedRows = append(listedRows, row)
	}
	return listedRows, total, rows.Err()
}

func (s *Server) seenSessionsOfPerson(ctx context.Context, tx pgx.Tx, login string, viewer model.Viewer) ([]string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := tx.Query(ctx, personSessionsQuery, login)
	if err != nil {
		return nil, fmt.Errorf("query the sessions of a person: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the sessions of a person: %w", err)
	}
	seen, err := s.ProjectVisibleSessions(ctx, tx, sessions, viewer)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessions, func(session string) bool { return !seen[session] }), nil
}

func PersonNodeTitleTrees(rows []PersonNode, trees bool) {
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			row := &rows[index]
			reader.FirstLineIn(texttrees.ModeOfKind(row.Kind), &row.TitleTree, row.Title, row.TitlePiece)
		}
	})
	for index := range rows {
		row := &rows[index]
		row.TitlePiece = row.TitlePiece && len(row.TitleTree) != 0
	}
}
