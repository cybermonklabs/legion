package nodes

import (
	"context"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// row is one node of a list whose pages Go cuts. at is its place among the addresses of ids.
type row struct {
	target refs.Target
	name   refs.TargetName
	at     int64
}

func (r row) place() keyset.Place {
	var created keyset.Value
	if made := r.name.Node.MadeAt; made != nil {
		created = keyset.IntegerValue(made.UnixMicro())
	}
	return keyset.Place{created, keyset.TextValue(r.kind()), keyset.TextValue(r.id()), keyset.IntegerValue(r.at)}
}

func (r row) kind() string {
	switch r.target.Kind {
	case graphstore.KindLensBlock:
		return ops.KindFinding
	case refs.ItemAsk.BlockKind():
		return graphstore.KindAsk
	case refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind():
		return refs.BlockNodeKind
	}
	if r.name.Node.Kind == "" {
		return r.target.Kind
	}
	return r.name.Node.Kind
}

func (r row) id() string {
	if r.name.Node.ID == "" {
		return r.target.ID
	}
	return r.name.Node.ID
}

// listed is the page of the nodes that targets name. It leaves each one that the reader does not see out of
// the whole list, so that the page is full and total counts what the reader can reach.
func (read reading) listed(ctx context.Context, targets []refs.Target) (ops.NodeList, error) {
	names, err := refs.TargetNames(ctx, read.Deps.Store.Pool, read.who, targets, read.Deps.Origins)
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := make([]row, 0, len(targets))
	for _, target := range targets {
		if name, found := names[target]; found && !name.Gone {
			rows = append(rows, row{target: target, name: name})
		}
	}
	total := len(rows)
	rows, next := keyset.Sort(read.page.Page, rows, row.place)
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	return pageOf(items, total, next), nil
}

func pageOf(items []ops.Node, total int, next *string) ops.NodeList {
	return ops.NodeList{List: dispatchwire.List[ops.Node]{Items: items, Total: total, Next: next}}
}

func (read reading) items(ctx context.Context, rows []row) ([]ops.Node, error) {
	items, pieces := make([]ops.Node, len(rows)), make([]bool, len(rows))
	var blocks []graphkit.BlockTree
	for index, r := range rows {
		items[index], pieces[index] = read.item(r)
		if block := items[index].Block; block != nil && r.name.DeletedAt == nil && r.name.Node.Kind != "" {
			blocks = append(blocks, graphkit.BlockTree{Target: r.target, Tree: &block.TextTree})
		}
	}
	if err := read.documents(ctx, rows, items); err != nil {
		return nil, err
	}
	if err := (&graph.Server{Server: read.Server}).FillNodes(ctx, read.who, items, read.trees); err != nil {
		return nil, err
	}
	if err := graphkit.Of(read.Server).BlockTrees(ctx, read.who, blocks, read.trees); err != nil {
		return nil, err
	}
	texttrees.ShapeBuilt(read.wantsTrees, func(reader *texttrees.Reader) {
		for index := range items {
			item := &items[index]
			if item.State != graphstore.StateGone && (item.Kind == ops.KindFinding || graphkit.NamedInMarkdown(item.Kind)) {
				reader.FirstLineIn(texttrees.ModeOfKind(item.Kind), &item.TitleTree, item.Title, pieces[index])
			}
		}
	})
	return items, nil
}

func (read reading) item(r row) (item ops.Node, piece bool) {
	node, name := r.name.Node, r.name
	title, cut := refs.FirstLineWithin(name.Name, read.Deps.Origins, refs.BlockExcerptRunes)
	item = ops.Node{
		Kind: r.kind(), ID: r.id(), Address: node.Ref, Title: title, State: node.State, Visibility: node.Visibility,
		IssueKey: node.IssueKey, EditedAt: name.EditedAt, DeletedAt: name.DeletedAt, DeletedBy: name.DeletedBy,
	}
	if item.Address == "" {
		item.Address = refs.StoreRef(r.target.Kind, r.target.ID)
	}
	if item.State == "" {
		item.State = graphstore.StateLive
	}
	if node.MadeAt != nil {
		made := node.MadeAt.UTC()
		item.CreatedAt = &made
	}
	if len(node.MadeBy) > 0 {
		item.Author = authorOf(node.MadeBy[0])
	}
	item.Href = hrefOf(item.Address, item.IssueKey)
	switch item.Kind {
	case graphstore.KindIssue:
		item.Issue = &ops.Issue{Status: name.Status}
	case refs.BlockNodeKind:
		item.Block = &ops.Block{}
	case graphstore.KindAsk:
		if name.AskPart != "" {
			item.Ask = &ops.Ask{Part: name.AskPart}
		}
	}
	return item, cut || name.Piece
}

func authorOf(actor model.Actor) *ops.Author {
	kind, id, ok := graphstore.AuthorOf(actor)
	if !ok || !graphstore.AddressFits(id) {
		return nil
	}
	return &ops.Author{Kind: kind, ID: id}
}
