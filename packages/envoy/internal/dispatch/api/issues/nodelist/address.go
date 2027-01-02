package nodelist

import (
	"context"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

func (read reading) byAddress(ctx context.Context) (ops.NodeList, error) {
	sent := read.in.Ref
	if len(sent) > contracts.NodeAddressesMax {
		return ops.NodeList{}, refused(byAddress, "ref takes at most %d addresses, and the request sends %d", contracts.NodeAddressesMax, len(sent))
	}
	kit := graphkit.Of(read.Server)
	named, err := kit.NamedTargets(ctx, read.who, sent)
	if err != nil {
		return ops.NodeList{}, misread(byAddress, err)
	}
	rows := make([]row, len(named))
	for index := range named {
		rows[index] = row{target: named[index].Target, name: named[index].Name, at: int64(index), asked: &named[index]}
	}
	rows, next := keyset.Sort(read.page.Page, rows, row.place)
	chosen := make([]graphkit.NamedTarget, len(rows))
	for index := range rows {
		chosen[index] = *rows[index].asked
	}
	answers, err := kit.AnswerNamed(ctx, read.who, chosen, read.trees)
	if err != nil {
		return ops.NodeList{}, err
	}
	for index := range rows {
		rows[index].answer = answers[index]
	}
	items, err := read.items(ctx, rows)
	if err != nil {
		return ops.NodeList{}, err
	}
	return pageOf(items, len(named), next), nil
}

func (r row) markAsked(item *ops.Node) {
	if r.asked == nil {
		return
	}
	item.Ref, item.Ambiguous = r.asked.Raw, r.asked.Ambiguous
	if !r.resolved() {
		item.Address = r.asked.Raw
	}
	if r.answer.Gone && !r.asked.IndexOwed {
		item.State = graphstore.StateGone
	}
	if block := item.Block; block != nil {
		block.IndexOwed, block.Pin = r.asked.IndexOwed, r.answer.Pin
	}
}
