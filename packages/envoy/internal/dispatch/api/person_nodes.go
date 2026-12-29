package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const personNodeTitleRunes = 240

type personNode struct {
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

type personNodes struct {
	Person string       `json:"person"`
	Rows   []personNode `json:"rows"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

var personNodeTies = `
	with authored as (
		select current.from_kind, current.from_id, '` + graphstore.TupleAuthoredBy + `'::text as relation
		from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1
			  and t.kind = '`+graphstore.TupleAuthoredBy+`'`) + `
		) current
		where current.asserted
	), aliases as (
		select current.session
		from (
			` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id as session, t.asserted`,
	`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1
			  and t.kind = '`+graphstore.TupleAliasOf+`' and t.from_kind = '`+graphstore.KindSession+`'`) + `
		) current
		where current.asserted
	), received as (
		select current.from_kind, current.from_id, '` + graphstore.TupleDeliveredTo + `'::text as relation
		from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.to_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindSession+`' and t.to_id in (select session from aliases)
			  and t.kind = '`+graphstore.TupleDeliveredTo+`'`) + `
		) current
		where current.asserted
	)`

const personNodeNotGone = refs.StoredState + ` is distinct from '` + graphstore.StateGone + `'`

var personNodesHeld = personNodeTies + `, related as (
		select from_kind, from_id, array_agg(distinct relation order by relation) as relations
		from (select * from authored union all select * from received) ties
		group by from_kind, from_id
	), held as (
		select r.from_kind, r.from_id, r.relations, ` + relatedStoredColumns + `
		from related r
		` + relatedStoredJoin + `
		where ` + refs.VisibleNode("r.from_kind", "r.from_id", "$2") + `
		  and ` + personNodeNotGone + `
	)`

var (
	relatedStoredJoin, relatedStoredColumns = refs.StoredNodeJoin("r.from_kind", "r.from_id")
	tieStoredJoin, _                        = refs.StoredNodeJoin("tie.from_kind", "tie.from_id")
)

var personPageShownQuery = personNodeTies + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and exists (
		select 1 from (select from_kind, from_id from authored union all select from_kind, from_id from received) tie
		` + tieStoredJoin + `
		where ` + refs.VisibleNode("tie.from_kind", "tie.from_id", "$2") + `
		  and ` + personNodeNotGone + `
	)`

var personNodesQuery = personNodesHeld + `, items as (
		select h.from_kind as kind, c.id::text as id, h.relations, c.body as text, c.created_at, h.stored_state, h.stored_visibility,
		       case
		         when i.key is not null then '/issues/' || i.key || '/comments/' || c.id::text
		         else '/projects/' || a.project_key || '/documents/' || a.slug || '?comment=' || c.id::text
		       end as href,
		       h.from_kind as stored_kind, c.author, c.edited_at, c.deleted_at, c.deleted_by,
		       coalesce(i.project_key, a.project_key) as project
		from held h
		join comments c on h.from_kind = '` + graphstore.KindComment + `' and h.from_id = c.id::text
		left join issues i on i.key = c.issue_key
		left join artifacts a on a.id = c.artifact_id
		where (i.key is not null or a.id is not null)
		union all
		select standing.kind, standing.id, standing.relations, null::text, standing.made_at, standing.stored_state,
		       standing.stored_visibility, '/issues/' || standing.issue_key, standing.stored_kind,
		       null::jsonb, null::timestamptz, null::timestamptz, null::jsonb, standing.project
		from (
			select ` + graphstore.AddressKindSQL("h.from_kind", "h.from_id") + ` as kind, h.from_id as id, h.relations,
			       n.made_at, h.stored_state, h.stored_visibility, ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` as issue_key,
			       h.from_kind as stored_kind, n.project_key as project
			from held h
			join graph_nodes n on n.kind = h.from_kind and n.id = h.from_id
			where ` + graphstore.AddressKindSQL("h.from_kind", "h.from_id") + ` in (` + store.QuoteLiterals(refs.StandingKinds()) + `)
			offset 0
		) standing
		where standing.issue_key is not null
		union all
		select h.from_kind, h.from_id, h.relations, coalesce(n.attributes->>'` + graphstore.AttributeWords + `', ''), n.made_at,
		       h.stored_state, h.stored_visibility, '', h.from_kind, null::jsonb, null::timestamptz, null::timestamptz, null::jsonb, n.project_key
		from held h
		join graph_nodes n on n.kind = h.from_kind and n.id = h.from_id
		where h.from_kind = '` + graphstore.KindInteraction + `'
	)
	select page.total, page.kind, page.id, page.relations, coalesce(page.text, ` + refs.StandingTextSQL("n", "$2") + `, ''),
	       page.created_at, page.href, page.stored_state, page.stored_visibility, page.author, page.edited_at, page.deleted_at, page.deleted_by,
	       ` + refs.ScopeColumnByKind("page.kind", store.CastableUUID("page.id"), "$2") + `
	from (
		select count(*) over () as total, kind, id, relations, text, created_at, href, stored_state, stored_visibility, stored_kind,
		       author, edited_at, deleted_at, deleted_by
		from items
		where cardinality($5::text[]) = 0 or project = any($5::text[])
		order by created_at desc, kind, id desc
		limit $3 offset $4
	) page
	left join graph_nodes n on page.text is null and n.kind = page.stored_kind and n.id = page.id
	order by page.created_at desc, page.kind, page.id desc`

func (s *server) listPersonNodes(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseMyAnswersPage(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, shown, err := s.readPersonNodes(r.Context(), caller, credential, r.PathValue("login"), nil, limit, offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !shown {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	personNodeTitleTrees(r.Context(), read.Rows, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) readPersonNodes(ctx context.Context, caller, credential model.Actor, rawLogin string, projects []string, limit, offset int) (personNodes, bool, error) {
	login := model.CanonicalLogin(rawLogin)
	if projects == nil {
		projects = []string{}
	}
	seen := refs.VisibilityArg(credential)
	reader, err := s.graphReader(ctx, credential)
	if err != nil {
		return personNodes{}, false, err
	}
	viewer, err := refs.ViewerArg(reader)
	if err != nil {
		return personNodes{}, false, err
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return personNodes{}, false, err
	}
	defer tx.Rollback(ctx)
	response := personNodes{Person: login, Rows: []personNode{}, Limit: limit, Offset: offset}
	var shown bool
	if err := tx.QueryRow(ctx, personPageShownQuery, login, seen).Scan(&shown); err != nil {
		return personNodes{}, false, err
	}
	if !shown {
		return response, login == caller.ID, nil
	}
	if s.betweenPersonPageReads != nil {
		s.betweenPersonPageReads()
	}
	rows, err := tx.Query(ctx, personNodesQuery, login, seen, limit, offset, projects, viewer)
	if err != nil {
		return personNodes{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var row personNode
		var body string
		var stored refs.StoredNode
		var editedAt, deletedAt *time.Time
		var author, deletedBy []byte
		var scope *string
		if err := rows.Scan(&response.Total, &row.Kind, &row.ID, &row.Relations, &body, &row.CreatedAt, &row.Href,
			&stored.State, &stored.Visibility, &author, &editedAt, &deletedAt, &deletedBy, &scope); err != nil {
			return personNodes{}, false, err
		}
		row.State, row.Visibility = refs.StoredStateAndVisibility(stored)
		if author != nil {
			var by model.Actor
			if err := json.Unmarshal(author, &by); err != nil {
				return personNodes{}, false, fmt.Errorf("decode the author of comment %s: %w", row.ID, err)
			}
			body = projectStatusComment(ctx, by, body)
		}
		row.Title, row.TitlePiece = refs.FirstLineWithin(body, s.deps.Origins, personNodeTitleRunes)
		row.CreatedAt = row.CreatedAt.UTC()
		if editedAt != nil {
			edited := editedAt.UTC()
			row.EditedAt = &edited
		}
		if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return personNodes{}, false, err
		}
		if row.Kind == graphstore.KindComment {
			row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
		}
		response.Rows = append(response.Rows, row)
	}
	return response, true, rows.Err()
}

type personNodesV2Query struct {
	pageQuery
	Person  *string  `query:"person"`
	Project []string `query:"project"`
}

func (s *server) listPersonNodesV2(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[personNodesV2Query](r)
	if query.Person == nil || strings.TrimSpace(*query.Person) == "" {
		writeError(w, r, apicode.InvalidQuery, "person is required: the login of the person whose nodes this lists")
		return
	}
	projects := []string{}
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !projectKeyPattern.MatchString(project) {
			writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	read, _, err := s.readPersonNodes(r.Context(), caller, credential, *query.Person, projects, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	personNodeTitleTrees(r.Context(), read.Rows, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, newPage(read.Rows, read.Total, query.pageQuery))
}

func personNodeTitleTrees(ctx context.Context, rows []personNode, trees bool) {
	shapeBuilt(ctx, trees, func(reader *displayTreeReader) {
		for index := range rows {
			row := &rows[index]
			reader.firstLineIn(texttrees.ModeOfKind(row.Kind), &row.TitleTree, row.Title, row.TitlePiece)
		}
	})
	for index := range rows {
		row := &rows[index]
		row.TitlePiece = row.TitlePiece && len(row.TitleTree) != 0
	}
}
