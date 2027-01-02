package nodes

import (
	"context"
	"slices"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const includeMadeBy = "made_by"

type row struct {
	target refs.Target
	name   refs.TargetName
	at     int64
	asked  *graphkit.NamedTarget
	answer displaymodel.ReferenceTarget
}

func rowOf(target refs.Target, name refs.TargetName) row {
	return row{target: target, name: name, answer: displaymodel.ReferenceTarget{
		Name: name.Name, Status: name.Status, AskPart: name.AskPart,
		EditedAt: name.EditedAt, DeletedAt: name.DeletedAt, DeletedBy: name.DeletedBy,
	}}
}

func (r row) resolved() bool { return r.name.Node.Kind != "" }

func (r row) place() keyset.Place {
	var created keyset.Value
	if made := r.name.Node.MadeAt; made != nil {
		created = keyset.IntegerValue(made.UnixMicro())
	}
	return keyset.Place{created, keyset.TextValue(r.kind()), keyset.TextValue(r.id()), keyset.IntegerValue(r.at)}
}

func (r row) kind() string {
	if r.target.Kind == "" && r.asked != nil {
		return r.asked.Ref.Kind
	}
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

func (read reading) listed(ctx context.Context, targets []refs.Target) (ops.NodeList, error) {
	names, err := refs.TargetNames(ctx, read.StoreOf(ctx).Pool, read.who, targets, read.Deps.Origins)
	if err != nil {
		return ops.NodeList{}, err
	}
	rows := rowsOf(targets, names)
	total := len(rows)
	rows, next := keyset.Sort(read.page.Page, rows, row.place)
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	return pageOf(items, total, next), nil
}

func rowsOf(targets []refs.Target, names map[refs.Target]refs.TargetName) []row {
	rows := make([]row, 0, len(targets))
	for _, target := range targets {
		if name, found := names[target]; found && !name.Gone {
			rows = append(rows, rowOf(target, name))
		}
	}
	return rows
}

func pageOf(items []ops.Node, total int, next *string) ops.NodeList {
	return ops.NodeList{List: dispatchwire.List[ops.Node]{Items: items, Total: total, Next: next}}
}

func (read reading) items(ctx context.Context, rows []row) ([]ops.Node, error) {
	items, pieces := make([]ops.Node, len(rows)), make([]bool, len(rows))
	var blocks []graphkit.BlockText
	for index, r := range rows {
		items[index], pieces[index] = read.item(ctx, r)
		if block := items[index].Block; block != nil && !r.answer.Gone && r.answer.DeletedAt == nil {
			blocks = append(blocks, graphkit.BlockText{Target: r.target, Text: &block.Text, Tree: &block.TextTree})
		}
	}
	if err := read.documents(ctx, rows, items); err != nil {
		return nil, err
	}
	if err := (&graph.Server{Server: read.Server}).FillNodes(ctx, read.who, items, read.trees); err != nil {
		return nil, err
	}
	if err := graphkit.Of(read.Server).ReadBlockTexts(ctx, read.who, blocks, read.trees); err != nil {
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

func (read reading) item(ctx context.Context, r row) (item ops.Node, piece bool) {
	node, answer := r.name.Node, r.answer
	title, piece := r.name.Line, r.name.LinePiece
	if answer.Name != r.name.Name {
		title, piece = refs.Title(answer.Name, read.Deps.Origins)
	}
	item = ops.Node{
		Kind: r.kind(), ID: r.id(), Address: node.Ref, Title: title, State: node.State, Visibility: node.Visibility,
		IssueKey: node.IssueKey, EditedAt: answer.EditedAt, DeletedAt: answer.DeletedAt,
	}
	if answer.DeletedBy != nil {
		item.DeletedBy = new(core.VisibleActor(ctx, node.Project, *answer.DeletedBy))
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
		made := core.VisibleActor(ctx, node.Project, node.MadeBy[0])
		item.Author = authorOf(made)
		if slices.Contains(read.in.Include, includeMadeBy) {
			item.MadeBy = &made
		}
	}
	if read.in.Person != "" && item.Kind == graphstore.KindComment {
		item.QuestionDocument = ops.TextScope{TextScope: node.QuestionDocument}
	}
	switch {
	case item.Kind == graphstore.KindIssue && answer.Status != "":
		item.Issue = &ops.Issue{Status: answer.Status}
	case item.Kind == refs.BlockNodeKind && read.in.Kind != kindDecision:
		item.Block = &ops.Block{ChangedVersion: node.ChangedVersion}
	case r.target.Kind == refs.ItemAsk.BlockKind():
		item.Block = &ops.Block{ChangedVersion: node.ChangedVersion}
		if answer.AskPart != "" {
			item.Ask = &ops.Ask{Part: answer.AskPart}
		}
	}
	r.markAsked(&item)
	item.Href = hrefOf(item.Address, item.IssueKey)
	return item, piece
}

func authorOf(actor model.Actor) *ops.Author {
	kind, id, ok := graphstore.AuthorOf(actor)
	if !ok || !graphstore.AddressFits(id) {
		return nil
	}
	return &ops.Author{Kind: kind, ID: id}
}
