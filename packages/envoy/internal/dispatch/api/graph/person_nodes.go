package graph

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"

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
	core.WriteJSON(w, http.StatusOK, read)
}

type personNodesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Person         *string  `query:"person"`
	Project        []string `query:"project"`
}

func (s *Server) listPersonNodesV2(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[personNodesV2Query](r)
	if query.Person == nil || strings.TrimSpace(*query.Person) == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "person is required: the login of the person whose nodes this lists")
		return
	}
	projects := []string{}
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	read, _, err := s.ReadPersonNodes(r.Context(), caller, credential, *query.Person, projects, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	PersonNodeTitleTrees(read.Rows, texttrees.Wanted(r))
	core.WriteJSON(w, http.StatusOK, core.NewPage(read.Rows, read.Total, query.PageQuery))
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

const personNodeRelations = `array_remove(array[case when kept.wrote then '` + graphstore.TupleAuthoredBy + `' end, case when kept.received then '` + graphstore.TupleDeliveredTo + `' end], null)`

const personNodeProjects = `placed(project_key) as (
		(select project_key from person_node_hours where login = $1 order by project_key limit 1)
		union all
		select later.project_key from placed cross join lateral (
			select project_key from person_node_hours where login = $1 and project_key > placed.project_key order by project_key limit 1
		) later
	)`

const personNodeNotGone = refs.StoredState + ` is distinct from '` + graphstore.StateGone + `'`

var keptStoredJoin, _ = refs.StoredNodeJoin("kept.kind", "kept.id")

var personPageShownQuery, personPageShownHidingQuery = personPageShown(false), personPageShown(true)

// The hiding form asks for a node that the reader sees by the rules of the list below, so that a person whose every node
// is hidden is answered as one who isn't there. It asks for every kind, those that the list leaves out too. A comment and a
// message go by their own row, since the node of a direct message doesn't name the session that wrote it. The node of any
// other kind stores all that its own rule asks for. A counted comment is one of a project, so its project decides.
func personPageShown(hides bool) string {
	projectSight, sight := "", ""
	if hides {
		projectSight = `
		where ` + access.ProjectClause("counted.project_key", "$3")
		sight = `
		  and (case kept.kind
		    when '` + graphstore.KindComment + `'
		    then exists (select 1 from comments c where c.id = ` + store.CastableUUID("kept.id") + ` and ` + access.ItemClause("c", "$3") + `)
		    when '` + graphstore.KindMessage + `'
		    then exists (select 1 from messages m where m.id = ` + store.CastableUUID("kept.id") + ` and ` + access.MessageClause("m", "$3") + `)
		    else exists (select 1 from graph_nodes n where n.kind = kept.kind and n.id = kept.id
		      and ` + access.StoreNodeClause("n", "$3") + `
		      and (` + graphstore.AddressKindSQL("n.kind", "n.id") + ` not in (` + store.QuoteLiterals(refs.StandingKinds()) + `)
		        or ` + access.IssueProjectClause(refs.StandingIssueSQL("n.kind", "n.id", "$3"), "$3") + `)) end)`
	}
	kept := `
		select 1 from person_nodes kept
		` + keptStoredJoin + `
		where kept.login = $1 and ` + refs.VisibleNode("kept.kind", "kept.id", "$2") + `
		  and ` + personNodeNotGone
	return `
	with recursive ` + personNodeProjects + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and (exists (
		select 1 from placed counted
		cross join lateral (` + kept + ` and kept.project_key = counted.project_key limit 1) visible` + projectSight + `
	) or exists (` + kept + ` and kept.project_key is null` + sight + `
	))`
}

const (
	inAskedProjects = `(cardinality($5::text[]) = 0 or %s = any($5::text[]))`

	personNodesPageEnd = `$3::bigint + least($4::bigint, 9223372036854775807 - $3::bigint)`

	personNodesFirstBin = `timestamptz '2000-01-01 00:00:00+00'`
)

var (
	personNodesQuery       = personNodesShowing(false)
	personNodesHidingQuery = personNodesShowing(true)
)

func personNodesShowing(hides bool) string {
	body, projectSight, nodeSight, issueSight := "c.body", "", "", ""
	if hides {
		body = refs.StatusCommentBodySQL("c.body", "c.author", "$6")
		projectSight = " and " + access.ProjectClause("counted.project_key", "$6")
		nodeSight = " and " + access.StoreNodeClause("n", "$6")
		issueSight = " and " + access.IssueProjectClause("stored.issue_key", "$6")
	}
	return `with recursive ` + personNodeProjects + `, unlike as materialized (
		` + refs.UnlikeComments("$2") + `
	), hidden as materialized (
		select kept.id, kept.project_key, date_bin('1 hour', kept.at, ` + personNodesFirstBin + `) as hour
		from unlike
		join person_nodes kept on kept.kind = '` + graphstore.KindComment + `' and kept.id = unlike.id and kept.login = $1
		where unlike.stored_state = '` + graphstore.StateGone + `' or unlike.seen is false
	), others as materialized (
		select stored.* from (
			select ` + graphstore.AddressKindSQL("n.kind", "n.id") + ` as kind, n.id, ` + personNodeRelations + ` as relations, n.made_at as created_at, n.kind as stored_kind,
			       ` + refs.StoredRowOf("n") + `,
			       case when n.kind <> '` + graphstore.KindInteraction + `' then ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` end as issue_key
			from person_nodes kept
			join graph_nodes n on n.kind = kept.kind and n.id = kept.id
			where kept.login = $1 and kept.project_key is null and kept.listed and kept.kind <> '` + graphstore.KindComment + `' and n.state <> '` + graphstore.StateGone + `'
			  and ` + fmt.Sprintf(inAskedProjects, `n.project_key`) + `
			  and ` + refs.VisibleRow("n", "$2") + nodeSight + `
			offset 0
		) stored
		where stored.kind = '` + graphstore.KindInteraction + `' or (stored.issue_key is not null` + issueSight + `)
	), projects as materialized (
		select counted.project_key from placed counted
		where ` + fmt.Sprintf(inAskedProjects, `counted.project_key`) + projectSight + `
	), days as materialized (
		select day, sum(entries) over (order by day desc)::bigint as passed
		from (
			select date_bin('24 hours', hour, ` + personNodesFirstBin + `) as day, sum(entries)::bigint as entries
			from (
				select hours.hour, hours.entries from projects
				join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key
				union all
				select hidden.hour, -1 from projects join hidden on hidden.project_key = projects.project_key
			) counted
			group by 1
		) summed
	), start_day as materialized (
		select coalesce(max(passed), 0) as passed, coalesce(min(day), 'infinity') as before
		from days where passed + (select count(*) from others) <= $4::bigint
	), cells as materialized (
		select hours.hour, hours.project_key, hours.entries - coalesce(less.entries, 0) as entries
		from projects
		join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key and hours.entries > 0
		  and hours.hour < (select before from start_day)
		  and hours.hour >= coalesce((select max(day) from days where passed >= ` + personNodesPageEnd + `), '-infinity')
		left join (select project_key, hour, count(*) as entries from hidden group by 1, 2) less
		  on less.project_key = hours.project_key and less.hour = hours.hour
	), walked as materialized (
		select hour, (select passed from start_day) + sum(sum(entries)) over (order by hour desc) as passed from cells group by hour
	), start as materialized (
		select coalesce(max(passed), (select passed from start_day))::bigint as passed,
		       coalesce(min(hour), (select before from start_day)) as before
		from walked where passed + (select count(*) from others) <= $4::bigint
	), needed as materialized (
		select hour, project_key from cells
		where entries > 0 and hour < (select before from start)
		  and hour >= coalesce((select max(hour) from walked where passed >= ` + personNodesPageEnd + `), '-infinity')
	), listed as (
		select '` + graphstore.KindComment + `'::text as kind, kept.id, ` + personNodeRelations + ` as relations, kept.at as created_at,
		       '` + graphstore.KindComment + `'::text as stored_kind, null::text as stored_state, null::text as stored_visibility, null::text as issue_key
		from (
			select placed.id, placed.at, placed.wrote, placed.received
			from needed
			cross join lateral (
				select kept.id, kept.at, kept.wrote, kept.received from person_nodes kept
				where kept.login = $1 and kept.project_key = needed.project_key
				  and kept.at >= needed.hour and kept.at < needed.hour + interval '1 hour'
				offset 0
			) placed
			where placed.id not in (select id from hidden)
			order by placed.at desc, placed.id desc
			limit ` + personNodesPageEnd + ` - (select passed from start)
		) kept
		union all
		select kind, id, relations, created_at, stored_kind, stored_state, stored_visibility, issue_key from others
	), chosen as (
		select * from listed
		order by created_at desc, kind, id desc
		limit $3 offset $4::bigint - (select passed from start)
	)
	select page.total, page.kind, page.id, page.relations,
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
	       ` + refs.ScopeColumnByKind("page.kind", store.CastableUUID("page.id"), "$2") + `
	from (
		select (select count(*) from others) + (select coalesce(max(passed), 0) from days) as total,
		       chosen.kind, chosen.id, chosen.relations, chosen.created_at, chosen.stored_kind,
		       coalesce(chosen.stored_state, unlike.stored_state) as stored_state,
		       coalesce(chosen.stored_visibility, unlike.stored_visibility) as stored_visibility, chosen.issue_key
		from chosen
		left join unlike on chosen.kind = '` + graphstore.KindComment + `' and unlike.id = chosen.id
	) page
	left join lateral (
		select ` + body + ` as body, c.issue_key, c.edited_at, c.deleted_at, c.deleted_by, owner.project_key, owner.slug
		from comments c
		left join artifacts owner on owner.id = c.artifact_id
		where page.kind = '` + graphstore.KindComment + `' and c.id::text = page.id
		limit 1
	) comment on true
	left join lateral (
		select n.kind, n.id, n.attributes from graph_nodes n
		where page.kind <> '` + graphstore.KindComment + `' and n.kind = page.stored_kind and n.id = page.id
		limit 1
	) stored on true
	order by page.created_at desc, page.kind, page.id desc`
}

func (s *Server) ReadPersonNodes(ctx context.Context, caller, credential model.Actor, rawLogin string, projects []string, limit, offset int) (PersonNodes, bool, error) {
	login := model.CanonicalLogin(rawLogin)
	if projects == nil {
		projects = []string{}
	}
	seen := refs.VisibilityArg(credential)
	reader, err := s.GraphReader(ctx, credential)
	if err != nil {
		return PersonNodes{}, false, err
	}
	viewer, err := refs.ViewerArg(reader)
	if err != nil {
		return PersonNodes{}, false, err
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return PersonNodes{}, false, err
	}
	defer tx.Rollback(ctx)
	response := PersonNodes{Person: login, Rows: []PersonNode{}, Limit: limit, Offset: offset}
	query, isShown, asked := personNodesQuery, personPageShownQuery, []any{login, seen}
	if !access.SeesEveryRow(*reader.Viewer) {
		query, isShown, asked = personNodesHidingQuery, personPageShownHidingQuery, append(asked, viewer)
	}
	var shown bool
	stop := core.AuthTimeOf(ctx).Span()
	err = tx.QueryRow(ctx, isShown, asked...).Scan(&shown)
	stop()
	if err != nil {
		return PersonNodes{}, false, err
	}
	if !shown {
		return response, login == caller.ID, nil
	}
	s.Hooks.BeforePersonPageRows()
	rows, err := tx.Query(ctx, query, login, seen, limit, offset, projects, viewer)
	if err != nil {
		return PersonNodes{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var row PersonNode
		var body string
		var stored refs.StoredNode
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		var scope *string
		if err := rows.Scan(&response.Total, &row.Kind, &row.ID, &row.Relations, &body, &row.CreatedAt, &row.Href,
			&stored.State, &stored.Visibility, &editedAt, &deletedAt, &deletedBy, &scope); err != nil {
			return PersonNodes{}, false, err
		}
		row.State, row.Visibility = refs.StoredStateAndVisibility(stored)
		row.Title, row.TitlePiece = refs.FirstLineWithin(body, s.Deps.Origins, personNodeTitleRunes)
		row.CreatedAt = row.CreatedAt.UTC()
		if editedAt != nil {
			edited := editedAt.UTC()
			row.EditedAt = &edited
		}
		if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return PersonNodes{}, false, err
		}
		if row.DeletedBy != nil {
			row.DeletedBy = new(core.VisibleActor(ctx, "", *row.DeletedBy))
		}
		if row.Kind == graphstore.KindComment {
			row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
		}
		response.Rows = append(response.Rows, row)
	}
	return response, true, rows.Err()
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
