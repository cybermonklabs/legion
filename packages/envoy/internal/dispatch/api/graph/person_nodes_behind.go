package graph

import (
	"context"
	"fmt"
	"slices"
	"time"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// PersonNodeList is one page of a person's nodes, with their names and how the person is tied to each.
// Total counts the whole list, and Next is the place behind the page where another one follows. A comment
// that stands on no issue and in no project has no page to open at, and is left out of Targets.
type PersonNodeList struct {
	Targets   []refs.Target
	Names     map[refs.Target]refs.TargetName
	Relations map[refs.Target][]string
	Total     int
	Next      *string
}

type listedPersonNode struct {
	kind, id  string
	relations []string
	createdAt time.Time
}

func (node listedPersonNode) place() keyset.Place {
	return ops.PlaceOf(&node.createdAt, false, node.kind, node.id, 0)
}

func (node listedPersonNode) target() refs.Target {
	if node.kind == ops.KindFinding {
		return refs.Target{Kind: graphstore.KindLensBlock, ID: node.id}
	}
	return refs.Target{Kind: node.kind, ID: node.id}
}

const personNodesSince = `coalesce($4::timestamptz, 'infinity')`

func personNodeKindListed(kind string) string {
	return `(case ` + kind + ` when '` + graphstore.KindLensBlock + `' then '` + ops.KindFinding + `' else ` + kind + ` end)`
}

const personNodesKeptEnd = `
	select counted.total, coalesce(kind, ''), coalesce(id, ''), relations, coalesce(created_at, 'epoch')
	from (
		select (select count(*) from others) - (select count(*) from projects join hidden on hidden.project_key = projects.project_key)
		       + (select coalesce(sum(hours.entries), 0)::bigint from projects
		          join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key) as total
	) counted
	left join chosen on true
	order by `

const personNodesHidingEnd = `, related as materialized (
		select from_id, array_agg(distinct relation order by relation) as relations
		from ties
		where case when from_kind = '` + graphstore.KindComment + `' then from_id in (select id from chosen where kind = '` + graphstore.KindComment + `') end
		group by from_id
	)
	select counted.total, coalesce(kind, ''), coalesce(id, ''), coalesce(chosen.relations, related.relations), coalesce(created_at, 'epoch')
	from (
		select (select count(*) from others) + (select coalesce(sum(comments), 0)::bigint from places where listed) as total
	) counted
	left join chosen on true
	left join related on chosen.kind = '` + graphstore.KindComment + `' and related.from_id = chosen.id
	order by `

var personNodesHidingPlaced = personNodesHidingSources(` and ` + refs.PlacedClause("n", "$6"))

func personNodesChosenFrom(offset, order string) string {
	return `, chosen as (
		select * from (select ` + personNodeKindListed("kind") + ` as kind, id, relations, created_at from listed) listed
		order by ` + order + `
		limit $3 offset ` + offset + `
	)`
}

func personNodesKeptFrom(order string) string {
	return personNodesKeptSources + personNodesKeptListed + personNodesChosenFrom(personNodesKeptOffset, order) + personNodesKeptEnd + order
}

func personNodesHidingFrom(order string) string {
	return personNodesHidingPlaced + personNodesHidingListed + personNodesChosenFrom("$4::bigint", order) + personNodesHidingEnd + order
}

func personNodesKeptBehind(behind, order string) string {
	return personNodesKeptSources + `, comments_behind as (
		select page.* from projects
		cross join lateral (
			select * from (
				select '` + graphstore.KindComment + `'::text as kind, kept.id, ` + personNodeRelations + ` as relations, kept.at as created_at
				from person_nodes kept
				where kept.login = $1 and kept.project_key = projects.project_key and kept.at <= ` + personNodesSince + `
			) written
			where id not in (select hidden.id from hidden) and ` + behind + `
			order by ` + order + `
			limit $3
		) page
	), chosen as (
		select * from (
			select kind, id, relations, created_at from comments_behind
			union all
			select * from (select ` + personNodeKindListed("kind") + ` as kind, id, relations, created_at from others) other where ` + behind + `
		) listed
		order by ` + order + `
		limit $3
	)` + personNodesKeptEnd + order
}

func personNodesHidingBehind(behind, order string) string {
	return personNodesHidingPlaced + `, chosen as (
		select * from (
			(select * from (
				select '` + graphstore.KindComment + `'::text as kind, id, null::text[] as relations, created_at
				from written
				where (coalesce(issue_key, ''), coalesce(artifact_id::text, '')) not in (
					select coalesce(issue_key, ''), coalesce(artifact_id::text, '') from places where listed is not true)
				  and created_at <= ` + personNodesSince + `
			) comment where ` + behind + `
			order by ` + order + `
			limit $3)
			union all
			select * from (select ` + personNodeKindListed("kind") + ` as kind, id, relations, created_at from others) other where ` + behind + `
		) listed
		order by ` + order + `
		limit $3
	)` + personNodesHidingEnd + order
}

// ListPersonNodes reads the nodes of a person that page asks for, or those behind the first offset ones where
// offset is not nil. The list of a person whom the reader credential does not see is empty. A node whose
// own address answers the reader nothing is left out. The statement names the time that the page begins at
// beside its place, since the condition behind the place alone does not start the index there.
func (s *Server) ListPersonNodes(ctx context.Context, credential model.Actor, login string, projects []string, page resource.PlacePage, offset *int) (PersonNodeList, error) {
	read, err := s.openPersonRead(ctx, credential, login)
	if err != nil {
		return PersonNodeList{}, err
	}
	defer read.tx.Rollback(ctx)
	if !read.shown {
		return PersonNodeList{}, nil
	}
	var list PersonNodeList
	nodes, total, err := s.personNodesOn(ctx, read, projects, page, offset)
	if err != nil {
		return PersonNodeList{}, fmt.Errorf("read the nodes of a person: %w", err)
	}
	list.Total = total
	nodes, list.Next = keyset.Cut(page.Page, nodes, listedPersonNode.place)
	list.Relations = make(map[refs.Target][]string, len(nodes))
	for _, node := range nodes {
		list.Targets = append(list.Targets, node.target())
		list.Relations[node.target()] = node.relations
	}
	if list.Names, err = refs.TargetNamesInScope(ctx, read.tx, read.reader, list.Targets, s.Deps.Origins); err != nil {
		return PersonNodeList{}, err
	}
	list.Targets = slices.DeleteFunc(list.Targets, func(target refs.Target) bool {
		node := list.Names[target].Node
		return target.Kind == graphstore.KindComment && node.IssueKey == nil && node.Project == ""
	})
	return list, nil
}

func (s *Server) personNodesOn(ctx context.Context, read personRead, projects []string, page resource.PlacePage, offset *int) (nodes []listedPersonNode, total int, err error) {
	arguments := []any{read.login, read.seen, page.Fetch(), nil, projects, read.viewer}
	if read.hides {
		arguments = append(arguments, read.sessions)
	}
	behind, place := page.Behind(len(arguments) + 1)
	order, query := page.Order.Terms(), ""
	switch {
	case offset != nil && read.hides:
		query = personNodesHidingFrom(order)
	case offset != nil:
		query = personNodesKeptFrom(order)
	case read.hides:
		query = personNodesHidingBehind(behind, order)
	default:
		query = personNodesKeptBehind(behind, order)
	}
	if offset != nil {
		arguments[3] = *offset
	} else if len(place) != 0 {
		arguments[3] = place[0]
	}
	s.Hooks.BeforePersonPageRows()
	rows, err := read.tx.Query(ctx, query, append(arguments, place...)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var node listedPersonNode
		if err := rows.Scan(&total, &node.kind, &node.id, &node.relations, &node.createdAt); err != nil {
			return nil, 0, err
		}
		if node.kind != "" {
			nodes = append(nodes, node)
		}
	}
	return nodes, total, rows.Err()
}
