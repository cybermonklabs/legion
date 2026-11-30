package api

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The order of the tree read's answer: the nodes it keeps in the tree's order, each node before
// its children and each parent's children as the walk orders them (arrange), the read with kind's
// and a view's nodes out of that order (kindOrder, viewOrder), and the context last, in kind order
// and then id order (contextOrder).

// The classes of leadClass, in the order they stand.
const (
	leadItemBlock = iota
	leadMemo
	leadNone
)

// leadClass is where a child stands among its siblings ahead of the tree's order of siblings
// (refs.CompareSiblings), as the walk orders them: a conversation item's own blocks first, then the
// issue's memo (docs' treeWalk.memoFirst), and every other child after them.
func (b *issueTreeBuilder) leadClass(target refs.Target) int {
	switch {
	case isItemBlockKind(target.Kind):
		return leadItemBlock
	case b.isMemo(target):
		return leadMemo
	}
	return leadNone
}

// isMemo reports whether target is the issue's memo: the walk's memo, its first child where that
// child is a callout (docs' IssueTree.Memo).
func (b *issueTreeBuilder) isMemo(target refs.Target) bool {
	return b.tree.Memo >= 0 && b.entries[target].walk == b.tree.Memo
}

// compareSiblings orders two children of one parent as the walk does (docs' treeWalk.ordered): a
// conversation item's own blocks and the issue's memo first, in the order the walk gave them
// (leadClass), then the rest in the tree's order of siblings (refs.CompareSiblings): the
// conversation nodes by when each was made, two asks of one time by their places - the band of the
// document that holds each one's block (the spec, the room's own fragment, the Verification
// document, the plan, then every other document), of one band the document created first, then
// the block's place in its document - the ranked ones by rank, the others by when each was made,
// each tie by the lower address, every comparison byte for byte.
func (b *issueTreeBuilder) compareSiblings(left, right refs.Target) int {
	leftLead, rightLead := b.leadClass(left), b.leadClass(right)
	if leftLead != rightLead {
		return leftLead - rightLead
	}
	l, r := b.entries[left], b.entries[right]
	if leftLead != leadNone {
		return l.walk - r.walk
	}
	return refs.CompareSiblings(
		refs.TreeChild{Node: left, Rank: l.rank, Ranked: l.ranked, MadeAt: l.madeAt, Place: l.place},
		refs.TreeChild{Node: right, Rank: r.rank, Ranked: r.ranked, MadeAt: r.madeAt, Place: r.place})
}

// arrange is the nodes members holds but the context in the tree's order: the issue's node, each
// node before its children, a node's own children in the walk's order and after them each node
// lifted to it from under a node the answer leaves out, in the tree's order of siblings
// (compareSiblings); then each node whose parent is a node members does not hold - the walk's
// second part, under a node of an issue above, and a node reached through serves whose issue's
// node the answer does not hold - or a context node, which the answer orders apart (contextOrder),
// as a comment on the text of another issue's node of its context (readOtherText), each with its
// subtree, in the walk's order and then the order the others were read in. Where members holds no
// issue's node, as a comments_before read, each node whose parent it does not hold stands at the
// top, by when each was made and then by its address, each with its subtree.
func (b *issueTreeBuilder) arrange(members map[refs.Target]bool) []refs.Target {
	direct := map[refs.Target][]refs.Target{}
	lifted := map[refs.Target][]refs.Target{}
	var outside []refs.Target
	for _, target := range b.candidates() {
		if !members[target] || target == b.root() || b.inContext[target] {
			continue
		}
		parent := b.effective[target]
		switch {
		case !members[parent] || b.inContext[parent]:
			outside = append(outside, target)
		case parent == b.entries[target].parent:
			direct[parent] = append(direct[parent], target)
		default:
			lifted[parent] = append(lifted[parent], target)
		}
	}
	for parent := range direct {
		slices.SortStableFunc(direct[parent], func(left, right refs.Target) int {
			l, r := b.entries[left], b.entries[right]
			if l.walk >= 0 && r.walk >= 0 {
				return l.walk - r.walk
			}
			return b.compareSiblings(left, right)
		})
	}
	for parent := range lifted {
		slices.SortStableFunc(lifted[parent], b.compareSiblings)
	}
	var order []refs.Target
	taken := map[refs.Target]bool{}
	var take func(target refs.Target)
	take = func(target refs.Target) {
		if taken[target] {
			return
		}
		taken[target] = true
		order = append(order, target)
		for _, child := range direct[target] {
			take(child)
		}
		for _, child := range lifted[target] {
			take(child)
		}
	}
	if members[b.root()] {
		take(b.root())
	} else {
		slices.SortStableFunc(outside, func(left, right refs.Target) int {
			return cmp.Or(b.entries[left].madeAt.Compare(b.entries[right].madeAt), refs.CompareAddresses(left, right))
		})
	}
	for _, target := range outside {
		take(target)
	}
	return order
}

// ordered is the answer's nodes but the context in its order (arrange): of the read with no view,
// the skeleton's; of the read with kind, the nodes of the skeleton it takes (kindOrder); of a view,
// the nodes it answers (viewOrder). A comments_before read with a view or kinds then holds the
// comments of its page and the nodes under them alone (underPage), which a read with neither has
// kept alone already (keepCommentsAlone), arranged as such a read stands them.
func (b *issueTreeBuilder) ordered() []refs.Target {
	order := b.arrange(b.kept)
	switch {
	case b.view == "" && len(b.kinds) == 0:
		return order
	case b.view == "":
		order = b.kindOrder(order)
	default:
		order = b.viewOrder(order)
	}
	if b.before != nil {
		return b.arrange(b.underPage(order))
	}
	return order
}

// viewOrder is the view's answer out of order, the whole tree's in its order: each node the view
// answers (inView), in its role, and each comment of a thread on the text of a node it answers
// (carriedText), a context node it carries among them (readContext), with its blocks, as context,
// of the view's comment page alone (pageViewComments). The plan view orders them by their
// positions in the one order of the whole tree, the issue's node first where that order holds it.
// Each node it answers as context that a has_kind, constrained_by, changed_by_run or decided_by
// tuple names, such as a constraint of the issue a tie brings in (readTies), it takes out of that
// order (untie).
func (b *issueTreeBuilder) viewOrder(order []refs.Target) []refs.Target {
	in := make(map[refs.Target]bool, len(order)+len(b.context))
	for _, target := range b.context {
		in[target] = true
	}
	var viewed []refs.Target
	for _, target := range order {
		role, answered := b.inView(target)
		if !answered {
			if _, carried := b.carriedText(target, in); carried {
				role, answered = treeRoleContext, true
			}
		}
		if answered {
			b.entries[target].role = role
			in[target] = true
			viewed = append(viewed, target)
		}
	}
	viewed = b.pageViewComments(viewed)
	if b.view == graphstore.QueryPlan {
		if _, held := b.plans[b.root()]; held {
			b.entries[b.root()].role = treeRoleContext
			viewed = append([]refs.Target{b.root()}, slices.DeleteFunc(viewed, func(target refs.Target) bool { return target == b.root() })...)
		}
		slices.SortStableFunc(viewed, func(left, right refs.Target) int {
			return cmp.Compare(b.planPosition(left), b.planPosition(right))
		})
	}
	return b.untie(viewed, b.inContext)
}

// planPosition is where a node of the plan view stands in the one order of the whole tree: its
// position, an issue's its start half's, and past every placed node for one the order gives none.
func (b *issueTreeBuilder) planPosition(target refs.Target) int {
	plan := b.plans[target]
	switch {
	case plan == nil:
	case plan.Position != nil:
		return *plan.Position
	case plan.Start != nil && plan.Start.Position != nil:
		return *plan.Start.Position
	}
	return 1 << 30
}

// contextOrder is the context nodes in kind order and then id order, each once, byte for byte: of
// the read with kind, those a tuple of a node of its answer names (kindContext) alone; of a view,
// its fixed context and the person or session a decided_by of a node it answers names, and no
// decider of a decision the view does not answer (R8: a view's context is a fixed set); and of
// either, each node of the walk it took out of the walk's order (untie).
func (b *issueTreeBuilder) contextOrder() []refs.Target {
	var deciders map[refs.Target]bool
	if b.view != "" {
		deciders = map[refs.Target]bool{}
		for _, target := range b.order {
			for _, relation := range b.facts[target].Relations {
				if relation.Kind == graphstore.TupleDecidedBy {
					deciders[relation.To] = true
				}
			}
		}
	}
	// ordered is b.order as a set, built the first time a context node of the answer is tested
	// against it, so a read whose context holds none builds none.
	var ordered map[refs.Target]bool
	var context []refs.Target
	for _, target := range b.context {
		if len(b.kinds) > 0 && !b.kindContext[target] {
			continue
		}
		if deciders != nil && (target.Kind == graphstore.KindPerson || target.Kind == graphstore.KindSession) && !deciders[target] {
			continue
		}
		if !b.kept[target] || b.entries[target].role != treeRoleContext {
			continue
		}
		if ordered == nil {
			ordered = make(map[refs.Target]bool, len(b.order))
			for _, held := range b.order {
				ordered[held] = true
			}
		}
		if !ordered[target] {
			context = append(context, target)
		}
	}
	context = append(context, b.untied...)
	slices.SortFunc(context, func(left, right refs.Target) int {
		return cmp.Or(strings.Compare(left.Kind, right.Kind), strings.Compare(left.ID, right.ID))
	})
	return context
}

// contextTie reports whether a tuple of kind places a context node in the paged answer: a
// has_kind, constrained_by, changed_by_run or decided_by (R8).
func contextTie(kind string) bool {
	switch kind {
	case graphstore.TupleHasKind, graphstore.TupleConstrainedBy, graphstore.TupleChangedByRun, graphstore.TupleDecidedBy:
		return true
	}
	return false
}

// untie is order, the nodes of the walk the read with kind or a view answers, without each node
// it marks as context that a tie (contextTie) of a node of order or of context names, which it
// keeps in untied for contextOrder to answer beside the context, so window places it on the first
// page that holds such a tie naming it and not at its place in the walk (R8). A node the read
// answers as a node of the tree or of the view's query keeps its place, whatever tie names it.
func (b *issueTreeBuilder) untie(order []refs.Target, context map[refs.Target]bool) []refs.Target {
	if b.before != nil {
		return order
	}
	named := map[refs.Target]bool{}
	name := func(target refs.Target) {
		for _, relation := range b.facts[target].Relations {
			if contextTie(relation.Kind) {
				named[relation.To] = true
			}
		}
	}
	for _, target := range order {
		name(target)
	}
	for target := range context {
		name(target)
	}
	return slices.DeleteFunc(order, func(target refs.Target) bool {
		if !named[target] || b.entries[target].role != treeRoleContext {
			return false
		}
		b.untied = append(b.untied, target)
		return true
	})
}
