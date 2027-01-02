package nodes

import (
	"context"
	"slices"
	"strings"
	"time"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const personReadBound = 80 * time.Second

func (read reading) ofPerson(ctx context.Context) (ops.NodeList, error) {
	if _, err := read.in.Callers().Person(); err != nil {
		return ops.NodeList{}, err
	}
	if strings.TrimSpace(read.in.Person) == "" {
		return ops.NodeList{}, refused(ofPerson, "person takes the login of the person whose nodes to list")
	}
	projects := []string{}
	for _, value := range read.in.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			return ops.NodeList{}, apicode.RefuseInput("project", apicode.InvalidProject, "%s", core.ProjectKeyProblem("project", project))
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	if request, held := routing.RequestOf(ctx); held {
		httpanswer.DeclareReadBound(request.Writer(), personReadBound)
	}
	server := &graph.Server{Server: read.Server}
	var nodes []graph.ListedPersonNode
	var total int
	var err error
	atOffset := read.in.Address().Query().Has("offset")
	if atOffset {
		nodes, total, err = server.PersonNodesFrom(ctx, read.caller, read.in.Person, projects, read.page.Fetch(), read.in.Offset)
	} else {
		nodes, total, err = server.PersonNodesBehind(ctx, read.caller, read.in.Person, projects, read.page)
	}
	if err != nil {
		return ops.NodeList{}, err
	}
	nodes, next := keyset.Cut(read.page.Page, nodes, graph.ListedPersonNode.Place)
	targets, relations := make([]refs.Target, len(nodes)), make(map[refs.Target][]string, len(nodes))
	for index, node := range nodes {
		kind := node.Kind
		if kind == ops.KindFinding {
			kind = graphstore.KindLensBlock
		}
		targets[index] = refs.Target{Kind: kind, ID: node.ID}
		relations[targets[index]] = node.Relations
	}
	names, err := refs.TargetNames(ctx, read.Deps.Store.Pool, read.who, targets, read.Deps.Origins)
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := rowsOf(targets, names)
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	for index, r := range rows {
		items[index].Relations = relations[r.target]
	}
	list := pageOf(items, total, next)
	if atOffset {
		list.Limit, list.Offset = &read.page.Limit, &read.in.Offset
	}
	return list, nil
}
