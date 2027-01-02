// Package nodelist holds the handler of GET /api/v2/nodes, the list of the graph's nodes
// (packages/envoy/dispatchops/nodes declares it). It stands above the packages graph and issues, since a
// node of the list can be of either.
package nodelist

import (
	"context"
	"fmt"
	"time"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// Operations binds the operations on the nodes to handlers that run on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(ops.List, handlers{server}.list, routing.Hooks{})}
}

const personReadBound = 80 * time.Second

type handlers struct{ server func() *core.Server }

type reading struct {
	*core.Server
	in          *ops.ListInput
	page        resource.PlacePage
	caller, who model.Actor
	wantsTrees  bool
	trees       *texttrees.Reader
}

func (h handlers) list(ctx context.Context, in *ops.ListInput) (*ops.ListAnswer, error) {
	way, err := selectedWay(in.Address().Query())
	if err != nil {
		return nil, err
	}
	page, err := ops.Paging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	admitted, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	caller, ok := admitted.(model.Actor)
	if !ok {
		return nil, fmt.Errorf("the admitted caller of GET /nodes is a %T", admitted)
	}
	request, _ := routing.RequestOf(ctx)
	if way == ofPerson {
		httpanswer.DeclareReadBound(request.Writer(), personReadBound)
	}
	server := h.server()
	ctx = core.WithRequestViewer(refs.WithResultNodes(ctx), caller)
	who, err := server.GraphReader(ctx, caller)
	if err != nil {
		return nil, err
	}
	if way != ofIssue {
		if err := core.FullMemberRefusal("GET /api/v2/nodes answers a restricted member the nodes of an issue alone: ask with issue, not with "+way, *who.Viewer); err != nil {
			return nil, err
		}
	}
	wantsTrees := texttrees.WantedBy(request.Headers)
	read := reading{
		Server: server, in: in, page: page, caller: caller, who: who.Reader(),
		wantsTrees: wantsTrees, trees: server.ReadDisplayTrees(ctx, wantsTrees),
	}
	var list ops.NodeList
	switch way {
	case byAddress:
		list, err = read.byAddress(ctx)
	case ofIssue:
		list, err = read.ofIssue(ctx)
	case onNode:
		list, err = read.onNode(ctx)
	case ofPerson:
		list, err = read.ofPerson(ctx)
	}
	if err != nil {
		return nil, err
	}
	read.trees.Resolve()
	return &ops.ListAnswer{Body: list}, nil
}
