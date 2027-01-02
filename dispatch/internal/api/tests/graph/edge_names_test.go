//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs/refstest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type namedLinks struct {
	parent, child, blocker model.Issue
	root, middle, leaf     model.Comment
	onBlock                model.Comment
	question               model.Ask
	first, onFirst         model.Comment
	head, onHead           model.Comment
}

func (links namedLinks) ids() map[string]string {
	return map[string]string{
		"parent": links.parent.Key, "child": links.child.Key, "blocker": links.blocker.Key,
		"parent's document": links.parent.PrimaryArtifactID, "child's document": links.child.PrimaryArtifactID,
		"blocker's document": links.blocker.PrimaryArtifactID,
		"root":               links.root.ID, "middle": links.middle.ID, "leaf": links.leaf.ID, "on block": links.onBlock.ID,
		"question": links.question.ID, "first": links.first.ID, "on first": links.onFirst.ID,
		"head": links.head.ID, "on head": links.onHead.ID,
	}
}

func (links namedLinks) query(t *testing.T, node, kinds string) url.Values {
	t.Helper()
	ids := links.ids()
	direction, address, _ := strings.Cut(node, "=")
	parts := strings.Split(address, "/")
	for index, part := range parts {
		if id, named := ids[part]; named {
			parts[index] = id
		}
	}
	query, err := url.ParseQuery("kind=" + kinds)
	if err != nil {
		t.Fatalf("read the kinds %q: %v", kinds, err)
	}
	if query.Get("kind") == "" {
		query.Del("kind")
	}
	query.Set(direction, strings.Join(parts, "/"))
	return query
}

func (links namedLinks) requireEdges(t *testing.T, handler http.Handler, target, list string, want []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var edges []model.GraphEdge
	if err := json.Unmarshal(apitest.DecodeBody[map[string]json.RawMessage](t, response)[list], &edges); err != nil {
		t.Fatalf("GET %s: read its %s: %v in %s", target, list, err, response.Body.String())
	}
	names := map[string]string{}
	for name, id := range links.ids() {
		names[id] = name
	}
	got := []string{}
	for _, edge := range edges {
		kind, node := edge.Kind, edge.Node.ID
		if edge.DependencyKind != "" {
			kind += "(" + edge.DependencyKind + ")"
		}
		for id, name := range names {
			node = strings.ReplaceAll(node, id, name)
		}
		got = append(got, kind+" "+node)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("GET %s:\n got %q\nwant %q", target, got, want)
	}
}

func createNamedLinks(t *testing.T, handler http.Handler, database *store.Store) namedLinks {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := func(fields map[string]any) model.Issue {
		fields["project"] = "CORE"
		return apitest.CreateIssue(t, handler, fields, "alice")
	}
	links := namedLinks{parent: issue(map[string]any{"title": "Harbour plan"}), blocker: issue(map[string]any{"title": "Dredge survey"})}
	links.child = issue(map[string]any{"title": "Crew rota", "parent": links.parent.Key, "blocked_by": []string{links.blocker.Key}})
	comment := func(input map[string]any) model.Comment {
		return apitest.CreateThreadComment(t, handler, links.parent.Key, input, "alice")
	}
	links.root = comment(map[string]any{"body": "The root."})
	links.middle = comment(map[string]any{"body": "Alpha.\n\nBeta.", "reply_to": links.root.ID})
	links.leaf = comment(map[string]any{"body": "On the reply.", "reply_to": links.middle.ID})
	links.onBlock = comment(map[string]any{"body": "On beta.", "reply_to": links.middle.ID, "reply_to_block": "b2"})
	links.question = apitest.CreatePartAsk(t, handler, links.parent.Key, "Which berth?")
	links.first = comment(map[string]any{"body": "North.\n\nSouth.", "ask_id": links.question.ID})
	links.onFirst = comment(map[string]any{"body": "South, then.", "reply_to": links.first.ID, "reply_to_block": "b2"})
	links.head = comment(map[string]any{"body": "East.\n\nWest."})
	links.onHead = comment(map[string]any{"body": "West, then.", "reply_to": links.head.ID, "reply_to_block": "b2"})
	if _, err := database.Pool.Exec(context.Background(), `
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('CORE', 'example/core', 'main', 1, '{"kind":"user","id":"alice"}') returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb) returning id
		), made as (
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select 'CORE', c.id, c.id, '', c.parent, snapshot.id, source.id
			from source, snapshot, (values ('store', null), ('api', null), ('rows', 'store')) c (id, parent)
		)
		insert into component_depends (project_key, from_id, to_id, kind) values ('CORE', 'api', 'store', 'build')
	`); err != nil {
		t.Fatalf("store the components: %v", err)
	}
	return links
}

var graphEdgesAnswers = []struct {
	name    string
	restate func(testing.TB, *store.Store)
	direct  bool
}{
	{name: "the view of today", restate: func(testing.TB, *store.Store) {}},
	{name: "a view with the names that stay", restate: refstest.NameEdgesOnce},
	{name: "a view with one link for a reply", restate: refstest.LinkRepliesDirectly, direct: true},
	{name: "a view with both", restate: func(t testing.TB, database *store.Store) {
		refstest.NameEdgesOnce(t, database)
		refstest.LinkRepliesDirectly(t, database)
	}, direct: true},
}

// TestEachLinkIsAnsweredUnderTheNameItWasAskedBy holds both references routes to one answer for a
// link whichever of its two names graph_edges holds: /api/v1 by the names of today alone, and
// /api/v2 by the name the request asked, the old one where it asked both or none.
func TestEachLinkIsAnsweredUnderTheNameItWasAskedBy(t *testing.T) {
	t.Parallel()
	const (
		parent  = "to=dispatch://parent"
		blocker = "to=dispatch://blocker"
		child   = "from=dispatch://child"
		spec    = "from=dispatch://child/spec"
		stored  = "to=dispatch://CORE/component/store"
		api     = "from=dispatch://CORE/component/api"
		root    = "to=dispatch://parent/comment/root"
		middle  = "to=dispatch://parent/comment/middle"
		reply   = "from=dispatch://parent/comment/middle"
		leaf    = "from=dispatch://parent/comment/leaf"
		onBlock = "from=dispatch://parent/comment/on block"
		onFirst = "from=dispatch://parent/comment/on first"
		onHead  = "from=dispatch://parent/comment/on head"
	)
	none := []string{}
	cases := []struct {
		node, kinds string
		v1, v2      []string
		direct      []string
	}{
		{node: parent, v1: []string{"attached_to parent's document", "child_of child"}, v2: []string{"attached_to parent's document", "child_of child"}},
		{node: parent, kinds: "child_of", v1: []string{"child_of child"}, v2: []string{"child_of child"}},
		{node: parent, kinds: "attached_to", v1: []string{"attached_to parent's document"}, v2: []string{"attached_to parent's document"}},
		{node: parent, kinds: "part_of", v1: none, v2: []string{"part_of child", "part_of parent's document"}},
		{node: parent, kinds: "part_of,child_of", v1: []string{"child_of child"}, v2: []string{"child_of child", "part_of parent's document"}},
		{node: parent, kinds: "attached_to,part_of", v1: []string{"attached_to parent's document"}, v2: []string{"attached_to parent's document", "part_of child"}},
		{node: parent, kinds: "needs", v1: none, v2: none},

		{node: blocker, v1: []string{"attached_to blocker's document", "blocked_by child"}, v2: []string{"attached_to blocker's document", "blocked_by child"}},
		{node: blocker, kinds: "blocked_by", v1: []string{"blocked_by child"}, v2: []string{"blocked_by child"}},
		{node: blocker, kinds: "needs", v1: none, v2: []string{"needs child"}},
		{node: blocker, kinds: "needs,blocked_by", v1: []string{"blocked_by child"}, v2: []string{"blocked_by child"}},
		{node: blocker, kinds: "needs,depends_on", v1: none, v2: []string{"needs child"}},

		{node: child, v1: []string{"blocked_by blocker", "child_of parent"}, v2: []string{"blocked_by blocker", "child_of parent"}},
		{node: child, kinds: "needs,part_of", v1: none, v2: []string{"needs blocker", "part_of parent"}},
		{node: child, kinds: "child_of,needs", v1: []string{"child_of parent"}, v2: []string{"child_of parent", "needs blocker"}},

		{node: spec, v1: []string{"attached_to child"}, v2: []string{"attached_to child"}},
		{node: spec, kinds: "attached_to", v1: []string{"attached_to child"}, v2: []string{"attached_to child"}},
		{node: spec, kinds: "part_of", v1: none, v2: []string{"part_of child"}},

		{node: stored, v1: []string{"depends_on(build) CORE/api", "part_of CORE/rows"}, v2: []string{"depends_on(build) CORE/api", "part_of CORE/rows"}},
		{node: stored, kinds: "depends_on", v1: []string{"depends_on(build) CORE/api"}, v2: []string{"depends_on(build) CORE/api"}},
		{node: stored, kinds: "needs", v1: none, v2: []string{"needs(build) CORE/api"}},
		{node: stored, kinds: "needs&dependency_kind=build", v1: none, v2: []string{"needs(build) CORE/api"}},
		{node: stored, kinds: "needs&dependency_kind=runtime", v1: none, v2: none},
		{node: stored, kinds: "&dependency_kind=build", v1: []string{"depends_on(build) CORE/api"}, v2: []string{"depends_on(build) CORE/api"}},
		{node: stored, kinds: "part_of", v1: []string{"part_of CORE/rows"}, v2: []string{"part_of CORE/rows"}},
		{node: api, v1: []string{"depends_on(build) CORE/store"}, v2: []string{"depends_on(build) CORE/store"}},
		{node: api, kinds: "needs", v1: none, v2: []string{"needs(build) CORE/store"}},

		{node: middle, v1: []string{"answers leaf", "replies_to on block"}, v2: []string{"answers leaf", "replies_to on block"}},
		{node: middle, kinds: "answers", v1: []string{"answers leaf", "answers on block"}, v2: []string{"answers leaf", "answers on block"}},
		{node: middle, kinds: "answers,replies_to", v1: []string{"answers leaf", "replies_to on block"}, v2: []string{"answers leaf", "replies_to on block"}},
		{node: middle, kinds: "replies_to", v1: []string{"replies_to on block"}, v2: []string{"replies_to leaf", "replies_to on block"}, direct: []string{"replies_to leaf", "replies_to on block"}},

		{node: root, v1: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, v2: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, direct: []string{"replies_to middle"}},
		{node: root, kinds: "answers", v1: []string{"answers middle"}, v2: []string{"answers middle"}},
		{node: root, kinds: "answers,replies_to", v1: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, v2: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, direct: []string{"replies_to middle"}},
		{node: reply, kinds: "answers,replies_to", v1: []string{"replies_to root"}, v2: []string{"replies_to root"}},
		{node: root, kinds: "replies_to", v1: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, v2: []string{"replies_to leaf", "replies_to middle", "replies_to on block"}, direct: []string{"replies_to middle"}},

		{node: leaf, v1: []string{"answers middle", "replies_to root"}, v2: []string{"answers middle", "replies_to root"}, direct: []string{"answers middle"}},
		{node: leaf, kinds: "answers", v1: []string{"answers middle"}, v2: []string{"answers middle"}},
		{node: leaf, kinds: "replies_to", v1: []string{"replies_to root"}, v2: []string{"replies_to middle", "replies_to root"}, direct: []string{"replies_to middle"}},
		{node: onBlock, kinds: "answers", v1: []string{"answers middle"}, v2: []string{"answers middle"}},
		{node: onBlock, kinds: "replies_to", v1: []string{"replies_to comment/middle#b2", "replies_to root"}, v2: []string{"replies_to comment/middle#b2", "replies_to root"}, direct: []string{"replies_to comment/middle#b2"}},
		{node: onFirst, kinds: "replies_to", v1: []string{"replies_to comment/first#b2", "replies_to question"}, v2: []string{"replies_to comment/first#b2", "replies_to question"}},
		{node: onFirst, kinds: "answers", v1: []string{"answers first"}, v2: []string{"answers first"}},
		{node: onHead, kinds: "replies_to", v1: []string{"replies_to comment/head#b2", "replies_to head"}, v2: []string{"replies_to comment/head#b2", "replies_to head"}},
	}
	for _, view := range graphEdgesAnswers {
		t.Run(view.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			links := createNamedLinks(t, handler, database)
			view.restate(t, database)
			for _, tc := range cases {
				v1, v2 := tc.v1, tc.v2
				if view.direct && tc.direct != nil {
					v1, v2 = tc.direct, tc.direct
				}
				query := links.query(t, tc.node, tc.kinds)
				links.requireEdges(t, handler, "/api/v1/references?"+query.Encode(), "edges", v1)
				links.requireEdges(t, handler, "/api/v2/references?"+query.Encode(), "items", v2)
				if tc.node != parent && tc.node != blocker || tc.kinds == "" {
					continue
				}
				query.Set("surface", "header")
				query.Set("node_kind", "issue,artifact,comment")
				links.requireEdges(t, handler, "/api/v2/reference-rows?"+query.Encode(), "items", v2)
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/reference-row-count?"+query.Encode(), nil, "alice")
				if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != fmt.Sprintf(`{"count":%d}`, len(v2)) {
					t.Errorf("count the rows of %s with kind=%s: status=%d body=%s, want %d", tc.node, tc.kinds, response.Code, response.Body.String(), len(v2))
				}
			}
			for key, want := range map[string]int{links.parent.Key: 2, links.child.Key: 1, links.blocker.Key: 2} {
				apitest.RequireIssueBacklinkCount(t, handler, key, want)
			}
		})
	}
}
