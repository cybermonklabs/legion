package api

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	treeResultKind  = "result"
	treeFindingKind = "finding"
	treeProseKind   = "prose"
)

func validTreeView(view string) bool {
	return view == "" || view == treeViewSpec || view == treeViewVerification || view == treeViewDecisions || treeScope(view)
}

func treeScope(view string) bool {
	return view == treeViewConversation || view == treeViewGraph
}

func (q treeQuery) wantsFrame() bool {
	return treeScope(q.view) || q.frame
}

// Conversation has one kind set, interpreted by the same kind predicates as a kind filter.
// An installed criterion joins it without declaring a block type the schema does not serve.
var treeConversationKinds = []string{
	graphstore.KindAsk, treeMemoType, "check", graphstore.KindComment, refs.DecisionSupertag,
	treeFindingKind, graphstore.KindIssue, graphstore.KindLens, graphstore.KindMessage,
	treeProseKind, refs.ReadingSupertag, "requirement", graphstore.KindRisk,
}

func (q treeQuery) selectsConversationKind(kind string) bool {
	return slices.Contains(q.kinds, kind) || treeScope(q.view)
}

// treeSelectableKinds are the kinds a kind filter tells apart beside the schema's typed blocks, in
// the order a refusal lists them after those (treeKinds).
var treeSelectableKinds = []string{
	graphstore.KindComment, graphstore.KindMessage, graphstore.KindIssue,
	graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint, treeResultKind,
	treeFindingKind, treeProseKind,
}

// treeStandingKinds are the kinds of treeSelectableKinds a standing node is selected as
// (selectsKind): a constraint, a lens, a risk and a finding of a lens.
var treeStandingKinds = []string{graphstore.KindConstraint, graphstore.KindLens, graphstore.KindRisk, treeFindingKind}

func treeKinds() []string {
	return slices.Concat(pmdoc.TypedBlockNames(), treeSelectableKinds)
}

// Schema types come from the installed manifest, not a second list of producer kinds.
func validTreeKind(kind string) bool {
	return kind != "" && kind != refs.BlockNodeKind && (pmdoc.IsTypedBlock(kind) || slices.Contains(treeSelectableKinds, kind))
}

// Standing candidates are loaded once for either fixed scope or an explicit standing kind.
func (q *treeQuery) selectsStanding() bool {
	return treeScope(q.view) || slices.ContainsFunc(q.kinds, func(kind string) bool { return slices.Contains(treeStandingKinds, kind) })
}

func (q *treeQuery) selectQuery(values url.Values) error {
	if values.Has("version") {
		return errorf(apicode.InvalidQuery, "version is not a tree query parameter")
	}
	if values.Has("kind") && (values.Has("view") || values.Has("v")) {
		return errorf(apicode.InvalidQuery, "kind filters the read with no view and no v")
	}
	if values.Has("view") {
		q.view = values.Get("view")
		if q.view == "" || !validTreeView(q.view) {
			return errorf(apicode.InvalidQuery, "view must be conversation, graph, spec, verification or decisions; plan is not served")
		}
	}
	if values.Has("frame") {
		if q.view == "" || len(values["kind"]) != 0 {
			return errorf(apicode.InvalidQuery, "frame requires view and no kind")
		}
		frame, ok := parseNumericBool(values.Get("frame"))
		if !ok {
			return errorf(apicode.InvalidQuery, "frame takes 1 or 0 (true or false)")
		}
		// A fixed scope always answers its frame, so only a filter view records one.
		q.frame = frame && !treeScope(q.view)
	}
	if values.Has("v") {
		if !values.Has("view") {
			return errorf(apicode.InvalidQuery, "v names a version of a view's query node: give view beside it")
		}
		if _, ok := parseVersionNumber(values.Get("v")); !ok {
			return errorf(apicode.InvalidQuery, "v must be a version number, from 1 to %d", maxIntegerColumn)
		}
		return errorf(apicode.InvalidQuery, "v selects historical content, which this route does not serve")
	}
	for _, kind := range values["kind"] {
		if !validTreeKind(kind) {
			return errorf(apicode.InvalidQuery, "kind %q is no kind the read tells apart: give one in each kind= of %s", kind, strings.Join(treeKinds(), ", "))
		}
		q.kinds = append(q.kinds, kind)
	}
	slices.Sort(q.kinds)
	q.kinds = slices.Compact(q.kinds)
	return nil
}

func (b *issueTreeBuilder) selectsKind(target refs.Target, candidate *issueTreeCandidate, kinds []string) bool {
	kind := candidate.node.Supertag
	if _, _, finding := graphstore.ParseFindingID(target.ID); finding {
		kind = treeFindingKind
	} else if target.Kind == refs.BlockNodeKind {
		if kind == graphstore.KindAsk {
			return false // Only the ask UUID is a selectable ask identity.
		} else if !pmdoc.IsTypedBlock(kind) {
			kind = treeProseKind
		}
	} else {
		kind = target.Kind
	}
	if !slices.Contains(kinds, kind) && !(kind == "criterion" && pmdoc.IsTypedBlock(kind) && b.selection.view == treeViewConversation) {
		return false
	}
	switch kind {
	case treeMemoType:
		return isOpeningMemo(target, candidate)
	case graphstore.KindIssue:
		return target != b.issue
	}
	return true
}

// isOpeningMemo reports whether candidate, standing for target, is the requested issue's memo: the
// callout its spec opens with (treeClassMemo), never a descendant's.
func isOpeningMemo(target refs.Target, candidate *issueTreeCandidate) bool {
	return target.Kind == refs.BlockNodeKind && candidate.sibling.class == treeClassMemo && candidate.node.Issue == ""
}

// treeViewSelects is the membership rule shared by selection and visible main-kind totals.
// A foreign block loaded only to place evidence remains context, not a descendant statement.
func (b *issueTreeBuilder) treeViewSelects(view string, target refs.Target, candidate *issueTreeCandidate) bool {
	own := candidate.node.Issue == ""
	switch view {
	case treeViewSpec:
		return isOpeningMemo(target, candidate) || own && b.evidence.requirements[target]
	case treeViewVerification:
		return own && (b.evidence.checks[target] || b.evidence.results[target])
	case treeViewDecisions:
		return own && b.evidence.decisions[target]
	case treeViewConversation:
		if !own && target.Kind != graphstore.KindIssue && !b.evidence.foreignChecks[target] {
			return false
		}
		return b.selectsKind(target, candidate, treeConversationKinds)
	case treeViewGraph:
		return own || target.Kind == graphstore.KindIssue || b.evidence.foreignChecks[target] || b.evidence.foreignTasks[target] || b.evidence.results[target]
	}
	return b.selectsKind(target, candidate, b.selection.kinds)
}

// selectTree keeps membership and compulsory context in the shared candidate set before comments
// on returned text are admitted. Context requirements stay in the walk, so zero-check views page
// and count them through the ordinary planner, rather than leaving them in an unreachable map.
func (b *issueTreeBuilder) selectTree() error {
	q := b.selection
	if q.view == "" && len(q.kinds) == 0 {
		return nil
	}
	kept := map[refs.Target]string{}
	for target, candidate := range b.nodes {
		own := candidate.node.Issue == ""
		selected := b.treeViewSelects(q.view, target, candidate)
		switch q.view {
		case treeViewSpec:
			if b.evidence.specContext[target] {
				kept[target] = treeRoleContext
			}
		case treeViewVerification:
			// Descendant checks remain context, the Verification view's existing answer.
			if b.evidence.requirements[target] || b.evidence.served[target] || b.evidence.foreignChecks[target] || !own && b.evidence.results[target] {
				kept[target] = treeRoleContext
			}
		}
		if q.wantsFrame() && isOpeningMemo(target, candidate) {
			candidate.node.Memo = true
			if !selected {
				b.evidence.memo[target] = true
				kept[target] = treeRoleContext
			}
		}
		if selected {
			role := treeRoleTree
			if q.view != "" {
				role = treeRoleQuery
			}
			kept[target] = role
		}
	}
	// Unselected visible ancestors retain their positions in the same preorder. A context
	// imported by a relation does not import its own parent or relation context.
	visited := map[refs.Target]bool{}
	for target, role := range kept {
		if role == treeRoleContext && !b.evidence.placed(target) {
			continue
		}
		parent := b.nodes[target].parent
		clear(visited)
		for !visited[parent] {
			visited[parent] = true
			candidate := b.nodes[parent]
			if candidate == nil {
				if above, hidden := b.above[parent]; hidden {
					parent = above
					continue
				}
				// A context-only parent still places its child under the issue in walk.
				if parent != b.issue {
					parent = b.issue
					continue
				}
				break
			}
			if _, held := kept[parent]; !held {
				kept[parent] = treeRoleContext
			}
			if parent == b.issue {
				break
			}
			parent = candidate.parent
		}
	}
	// Coverage context is not membership: selecting a check never selects its results.
	// Existing requirement nodes become detached context only when this filter did not select
	// them or need them as an ancestor. Verification's own requirements remain walk entries.
	if len(q.kinds) != 0 || treeScope(q.view) {
		for target, role := range kept {
			if role != treeRoleContext {
				for _, requirement := range b.evidence.checkServes[target] {
					if _, selected := kept[requirement]; !selected {
						b.retainTreeContext(target, requirement)
					}
				}
			}
		}
	}
	if q.view == treeViewSpec || q.view == treeViewVerification {
		if err := b.keepTreeShapers(kept); err != nil {
			return fmt.Errorf("read shaping context: %w", err)
		}
	}
	for target, candidate := range b.nodes {
		if role, held := kept[target]; held {
			candidate.node.Role = role
		} else {
			delete(b.nodes, target)
		}
	}
	return nil
}

func (b *issueTreeBuilder) retainTreeContext(from, target refs.Target) {
	if candidate := b.nodes[target]; candidate != nil {
		node := candidate.node
		node.Role, node.Parent, node.RepliesToBlock = treeRoleContext, nil, nil
		b.contexts[target] = node
		if !slices.Contains(b.evidence.names[from], target) {
			b.evidence.names[from] = append(b.evidence.names[from], target)
		}
	}
}
