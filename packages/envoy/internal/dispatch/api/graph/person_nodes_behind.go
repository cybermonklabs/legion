package graph

import (
	"context"
	"fmt"
	"time"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
)

// ListedPersonNode is a node in a person's list, with how the person is tied to it. Its kind is the one that
// the list of nodes gives it.
type ListedPersonNode struct {
	Kind, ID  string
	Relations []string
	CreatedAt time.Time
}

// Place is the node's place in the order of the list.
func (node ListedPersonNode) Place() keyset.Place {
	return keyset.Place{
		keyset.IntegerValue(node.CreatedAt.UnixMicro()), keyset.TextValue(node.Kind), keyset.TextValue(node.ID), keyset.IntegerValue(0),
	}
}

const (
	personNodeKindListed = `case kind when '` + graphstore.KindLensBlock + `' then '` + ops.KindFinding + `' else kind end`

	// The plan reads each project's comments from this time back. The condition behind the page's place alone
	// does not start the index there.
	personNodesFrom = `coalesce($4::timestamptz, 'infinity')`
)

func personNodesKeptBehind(behind, order string) string {
	return personNodesKeptSources + `, comments_behind as (
		select page.* from projects
		cross join lateral (
			select * from (
				select '` + graphstore.KindComment + `'::text as kind, kept.id, ` + personNodeRelations + ` as relations, kept.at as created_at
				from person_nodes kept
				where kept.login = $1 and kept.project_key = projects.project_key and kept.at <= ` + personNodesFrom + `
			) written
			where id not in (select hidden.id from hidden) and ` + behind + `
			order by ` + order + `
			limit $3
		) page
	), chosen as (
		select * from (
			select kind, id, relations, created_at from comments_behind
			union all
			select * from (select ` + personNodeKindListed + ` as kind, id, relations, created_at from others) other where ` + behind + `
		) listed
		order by ` + order + `
		limit $3
	)
	select counted.total, coalesce(kind, ''), coalesce(id, ''), relations, coalesce(created_at, 'epoch')
	from (
		select (select count(*) from others) - (select count(*) from projects join hidden on hidden.project_key = projects.project_key)
		       + (select coalesce(sum(hours.entries), 0)::bigint from projects
		          join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key) as total
	) counted
	left join chosen on true
	order by ` + order
}

func personNodesHidingBehind(behind, order string) string {
	return personNodesHidingSources + `, chosen as (
		select * from (
			(select * from (
				select '` + graphstore.KindComment + `'::text as kind, id, null::text[] as relations, created_at
				from written
				where (coalesce(issue_key, ''), coalesce(artifact_id::text, '')) not in (
					select coalesce(issue_key, ''), coalesce(artifact_id::text, '') from places where listed is not true)
				  and created_at <= ` + personNodesFrom + `
			) comment where ` + behind + `
			order by ` + order + `
			limit $3)
			union all
			select * from (select ` + personNodeKindListed + ` as kind, id, relations, created_at from others) other where ` + behind + `
		) listed
		order by ` + order + `
		limit $3
	), related as materialized (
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
	order by ` + order
}

// PersonNodesBehind reads the nodes of a person that page asks for, one more than it answers, and how many
// nodes the whole list has. The list of a person whom the reader credential does not see is empty.
func (s *Server) PersonNodesBehind(ctx context.Context, credential model.Actor, login string, projects []string, page resource.PlacePage) (nodes []ListedPersonNode, total int, err error) {
	read, err := s.openPersonRead(ctx, credential, login)
	if err != nil {
		return nil, 0, err
	}
	defer read.tx.Rollback(ctx)
	if !read.shown {
		return nil, 0, nil
	}
	query, arguments := personNodesKeptBehind, []any{read.login, read.seen, page.Fetch(), nil, projects, read.viewer}
	if read.hides {
		query, arguments = personNodesHidingBehind, append(arguments, read.sessions)
	}
	behind, place := page.Behind(len(arguments) + 1)
	if len(place) != 0 {
		arguments[3] = place[0]
	}
	s.Hooks.BeforePersonPageRows()
	rows, err := read.tx.Query(ctx, query(behind, page.Order.Terms()), append(arguments, place...)...)
	if err != nil {
		return nil, 0, fmt.Errorf("read the nodes of a person: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var node ListedPersonNode
		if err := rows.Scan(&total, &node.Kind, &node.ID, &node.Relations, &node.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan a node of a person: %w", err)
		}
		if node.Kind != "" {
			nodes = append(nodes, node)
		}
	}
	return nodes, total, rows.Err()
}

// PersonNodesFrom reads at most limit nodes of a person behind the first offset ones, as PersonNodesBehind
// does.
func (s *Server) PersonNodesFrom(ctx context.Context, credential model.Actor, login string, projects []string, limit, offset int) ([]ListedPersonNode, int, error) {
	read, _, err := s.ReadPersonNodes(ctx, credential, credential, login, projects, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	nodes := make([]ListedPersonNode, len(read.Rows))
	for index, row := range read.Rows {
		nodes[index] = ListedPersonNode{Kind: row.Kind, ID: row.ID, Relations: row.Relations, CreatedAt: row.CreatedAt}
		if row.Kind == graphstore.KindLensBlock {
			nodes[index].Kind = ops.KindFinding
		}
	}
	return nodes, read.Total, nil
}
