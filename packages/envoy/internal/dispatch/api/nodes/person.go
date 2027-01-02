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
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	var offset *int
	if read.in.Address().Query().Has("offset") {
		offset = &read.in.Offset
	}
	listed, err := (&graph.Server{Server: read.Server}).ListPersonNodes(ctx, read.caller, read.who, read.in.Person, projects, read.page, offset)
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := rowsOf(listed.Targets, listed.Names)
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	for index, r := range rows {
		items[index].Relations = listed.Relations[r.target]
	}
	list := pageOf(items, listed.Total, listed.Next)
	if offset != nil {
		list.Limit, list.Offset = &read.page.Limit, offset
	}
	return list, nil
}
