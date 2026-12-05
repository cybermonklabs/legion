package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// personNodeTitleRunes is how much of a row's text the page shows: its first line, cut here so
// the answer carries a title and not a whole comment, by refs.FirstLineWithin, which moves the cut
// back before a reference that crosses it, except where text.HeadRefs says the cut by length
// stands.
const personNodeTitleRunes = 240

// personNode is one thing on a person's page: a node they are tied to, which of the two ties it
// is, and where a reader opens it.
type personNode struct {
	// Kind is the node's kind, as the store keys it.
	Kind string `json:"kind"`
	// ID is the node's id, as the store keys it.
	ID string `json:"id"`
	// Relations are the tuple kinds that put this node on the page, sorted: authored_by,
	// delivered_to, or both where the person wrote a thing that was delivered back to a
	// session of theirs.
	Relations []string `json:"relations"`
	// Title is the first line of the node's text, cut to personNodeTitleRunes. A comment its
	// author deleted keeps its row with the title "", the body the delete cleared. TitleTree is
	// that line read as the document a reader is shown, present only for a caller that sent
	// `Dispatch-Trees: 1`: the page draws the row's line through the one renderer every body is
	// drawn with, so without the tree beside it the browser would parse the line itself. It
	// stands on this row rather than on a read shape of its own because no event payload carries
	// a person's node row.
	Title     string            `json:"title"`
	TitleTree model.DisplayTree `json:"title_tree,omitempty"`
	// CreatedAt is when the node was written, which is the order the page reads in.
	CreatedAt time.Time `json:"created_at"`
	// Href is the dashboard path the row opens, as askItemRefExpression answers one for an ask.
	Href string `json:"href"`
	// EditedAt is when the comment's author last edited it, so the page marks it as edited;
	// absent on a comment nobody edited.
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy mark a comment its author deleted, as every read of the post
	// carries them (model.DeletedPostMark), so the page draws the deleted line in its place.
	// Both are absent on a comment that stands.
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
}

// personNodes is one page of a person's nodes, newest first.
type personNodes struct {
	Person string       `json:"person"`
	Rows   []personNode `json:"rows"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

// personNodesTied is what both statements of the page read first: the nodes one person is tied
// to, each with the relations that tie it there. $1 is the canonical login.
//
// Both arms read the tuples whose far end is the person's node or a session of theirs, which is
// the inbound read graph_tuples_as_of_in serves, and each keeps the newest tuple per far end
// while that newest one asserts - the current-tuple rule graphstore.CurrentIn and
// graphstore.CurrentOut read a node by, spliced here as graphstore.CurrentTupleRead.
//
//   - authored: the authored_by tuples into the person. A thing a session wrote stays that
//     session's, so it is on no person's page: a session is nobody's until a credential proves
//     it, and proving it says who received a delivery, not who wrote a comment.
//   - received: the delivered_to tuples into each session the server itself proved this
//     person's (the alias_of tuples into them, graphstore.TupleAliasOf). A delivery ends at a
//     session or a role and never at a person, so the alias is the one way a delivery reaches
//     a person at all.
var personNodesTied = `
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
	), related as (
		select from_kind, from_id, array_agg(distinct relation order by relation) as relations
		from (select * from authored union all select * from received) ties
		group by from_kind, from_id
	)`

// personPageShownQuery is whether the page of the person $1 names answers anyone but that person
// (R15 of this change): the store holds the person, not gone, and visible to the reader
// whose acting credential is bound at $2 (refs.VisibilityArg), and the person is tied to at least
// one node, not gone, that the reader may see (personNodesTied). Each tied node is held to the
// predicate of its own kind, read off the one row the store holds of it (refs.VisibleRow), and a
// node the store holds no row of is visible, as refs.VisibleKind reads one. A node of a kind the
// registry holds no predicate for counts for nobody, as VisibleKind refuses one: $3 is every kind
// it holds one for (personPageKinds), so a kind a later release adds ties nobody to a page here
// until this build registers it. A person whose only node is reserved for its author therefore
// has a page that author alone opens.
var personPageShownQuery = personNodesTied + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and exists (
		select 1
		from related r
		left join graph_nodes tied on tied.kind = r.from_kind and tied.id = r.from_id
		where r.from_kind = any($3::text[])
		  and (tied.kind is null
		       or (tied.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow("tied", "$2") + `))
	)`

// personPageKinds is every node kind the registry holds a predicate for (refs.VisibilityKinds),
// which personPageShownQuery binds at $3. It is read once: refs fills its registry before this
// package initializes, and nothing moves it afterwards.
var personPageKinds = refs.VisibilityKinds()

// personNodesQuery pages the nodes one person is tied to (personNodesTied). $2 is the acting
// credential the visibility predicate is bound at (refs.VisibilityArg), $3 and $4 the page, and
// $5 the projects a /api/v2 read keeps, empty for every project (GET /api/v1 binds it empty).
//
// The items arm resolves each tied node into the row a reader opens. A node of a kind this build
// cannot open is skipped rather than refused, exactly as refs.resolveNodes skips an end a newer
// build wrote: today the store ties a person to comments, and a kind a later child moves joins
// here when this build learns to open it. The visibility predicate of that kind is bound from
// the registry (refs.VisibleKind), so a comment its author keeps to themselves is on no other
// person's page.
//
// Each row carries its comment's marks, as every read of a post does: edited_at where its author
// edited it, and deleted_at and deleted_by where its author deleted it. A deleted comment keeps
// its row, and its text is the empty body the delete left. An edit or a delete of a comment
// delivers from the comment's own node (the outbox's deliveredItem), so the delivered_to tuples
// it writes fold into the comment's one row in related, and no correction is a row of its own.
var personNodesQuery = personNodesTied + `, items as (
		select r.from_kind as kind, c.id::text as id, r.relations, c.body as text, c.created_at,
		       c.edited_at, c.deleted_at, c.deleted_by,
		       case
		         when i.key is not null then '/issues/' || i.key || '/comments/' || c.id::text
		         else '/projects/' || a.project_key || '/documents/' || a.slug || '?comment=' || c.id::text
		       end as href,
		       coalesce(i.project_key, a.project_key) as project
		from related r
		join comments c on r.from_kind = '` + graphstore.KindComment + `' and r.from_id = c.id::text
		left join issues i on i.key = c.issue_key
		left join artifacts a on a.id = c.artifact_id
		where (i.key is not null or a.id is not null)
		  and ` + refs.VisibleKind(graphstore.KindComment, "c.id::text", "$2") + `
	)
	select count(*) over () as total, kind, id, relations, text, created_at, href, edited_at, deleted_at, deleted_by
	from items
	where cardinality($5::text[]) = 0 or project = any($5::text[])
	order by created_at desc, kind, id desc
	limit $3 offset $4`

// listPersonNodes answers GET /api/v1/people/{login}/nodes: what one person wrote and what
// reached them, newest first, as readPersonNodes reads it for both versions.
//
// It is a named read of the graph and no traversal: the route takes the person and a page, and
// takes no kind, no filter and no edge to walk, so no caller chooses what the store is asked.
// The whole route belongs to people - its declaration states model.ScopePerson, and gateRouteScopes
// refuses a credential the deployment configured with 403 OAUTH_SCOPE_REQUIRED before this
// handler runs - and every row it answers passes the visibility predicate of its own kind.
//
// The page answers 200 only where the person holds at least one node the reader may see, each
// through its own kind's predicate, or where the reader is that person (personPageShownQuery).
// Any other login answers 404, with the body a login nobody holds answers, byte for byte: the
// read says nothing about whether that person exists, has signed in or wrote anything, and a
// person whose only node is reserved for its author - a node a later release writes, beside
// which this one serves during a roll and alone after a rollback - has no page anybody else can
// open. The caller's own login is the one exception, answered 200 with what they may see, none
// at all where they hold nothing: a person who has written nothing and been reached by nothing
// opens their own page from the signed-in login, and telling them they are who they signed in as
// tells them nothing new.
//
// The decision and the list run in one read-only transaction at repeatable read, as
// schemanodes.Read's reads do, so the list reads the snapshot the decision read: a write that
// commits between the two - one that moves the person's only visible node gone, or reserves it
// for its author - is read by neither, and the reader is answered the page as it stood when the
// route decided, never 200 with no rows for a person the route decided holds a node they may see.
func (s *server) listPersonNodes(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseMyAnswersPage(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, shown, err := s.readPersonNodes(r.Context(), caller, r.PathValue("login"), nil, limit, offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !shown {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	shapePersonNodeTitles(read.Rows, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, read)
}

// shapePersonNodeTitles fills each row's TitleTree where the caller asked for the trees, and
// leaves every row as it stood where it did not. A title is a cut of a stored text - the first
// line of a comment's, a message's or an ask's text (personNodeTitleRunes) - which no writer
// stores a tree of, so each is read where it stands (shapeBuilt), neither asked of the table nor
// stored in it, and in the mode of the node it was cut from, the row's own kind
// (texttrees.ModeOfKind): a comment's first line draws as that comment draws it, an agent's
// `<!-- legion: … -->` footer in it as nothing.
func shapePersonNodeTitles(rows []personNode, trees bool) {
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range rows {
			reader.textIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].TitleTree, rows[index].Title)
		}
	})
}

// readPersonNodes is the page of the person rawLogin names as caller may read it, keeping the
// rows of projects alone where it names any, as listPersonNodes describes it. shown is false for
// a page the caller may not open, which reads no row: GET /api/v1/people/{login}/nodes answers it
// 404 NOT_FOUND, and GET /api/v2/nodes, whose person is a filter, the empty page a filter value
// that names nothing answers.
func (s *server) readPersonNodes(ctx context.Context, caller model.Actor, rawLogin string, projects []string, limit, offset int) (personNodes, bool, error) {
	login := model.CanonicalLogin(rawLogin)
	if projects == nil {
		projects = []string{}
	}
	// The acting credential is marshalled once and bound by both reads: it is one value for
	// the request, and the two statements name the same reader.
	seen := refs.VisibilityArg(caller)
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return personNodes{}, false, err
	}
	// The transaction reads only, so its end is a rollback whatever happened.
	defer tx.Rollback(ctx)
	response := personNodes{Person: login, Rows: []personNode{}, Limit: limit, Offset: offset}
	var shown bool
	if err := tx.QueryRow(ctx, personPageShownQuery, login, seen, personPageKinds).Scan(&shown); err != nil {
		return personNodes{}, false, err
	}
	if !shown {
		// caller.ID is the acting person's canonical login (actingPerson), the form login takes
		// above, so a login spelled in another case is still the reader's own.
		return response, login == caller.ID, nil
	}
	// The test seam: a case commits a write here, between the decision and the list (server
	// betweenPersonPageReads). Nothing but a test sets it.
	if s.betweenPersonPageReads != nil {
		s.betweenPersonPageReads()
	}
	rows, err := tx.Query(ctx, personNodesQuery, login, seen, limit, offset, projects)
	if err != nil {
		return personNodes{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var row personNode
		var body string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&response.Total, &row.Kind, &row.ID, &row.Relations, &body, &row.CreatedAt, &row.Href,
			&editedAt, &deletedAt, &deletedBy); err != nil {
			return personNodes{}, false, err
		}
		row.Title = refs.FirstLineWithin(body, s.deps.Origins, personNodeTitleRunes)
		row.CreatedAt = row.CreatedAt.UTC()
		if editedAt != nil {
			edited := editedAt.UTC()
			row.EditedAt = &edited
		}
		if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return personNodes{}, false, err
		}
		response.Rows = append(response.Rows, row)
	}
	return response, true, rows.Err()
}

// personNodesV2Query is GET /api/v2/nodes's query: the page, the person whose nodes it lists,
// required, and the projects whose rows it keeps, repeatable, none keeping every project's (R1.3).
type personNodesV2Query struct {
	pageQuery
	// Person is the login of the person whose nodes the list holds: the nodes they wrote and
	// the nodes delivered to a session of theirs. It is required.
	Person *string `query:"person"`
	// Project keeps the nodes of these projects; none is every project.
	Project []string `query:"project"`
}

// listPersonNodesV2 answers GET /api/v2/nodes: the page GET /api/v1/people/{login}/nodes reads
// (readPersonNodes), of the person the person filter names, in the envelope, kept to the projects
// the query names. A person whose page the caller may not open, a login nobody holds among them,
// names no node the caller may see, so the list is empty, as GET /api/v2/issues answers a project
// or a ref that names nothing.
func (s *server) listPersonNodesV2(w http.ResponseWriter, r *http.Request) {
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
		if !dispatchwire.IsProjectKey(project) {
			writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	read, _, err := s.readPersonNodes(r.Context(), caller, *query.Person, projects, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	shapePersonNodeTitles(read.Rows, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, newPage(read.Rows, read.Total, query.pageQuery))
}
