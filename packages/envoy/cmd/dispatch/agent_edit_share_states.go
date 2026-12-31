package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type agentEditState struct {
	known        bool
	fromMarkdown bool
	flagged      bool
	causes       []string
	writers      []string
}

func agentEditFlag(state docs.StoredTree) agentEditState {
	if state.Tree == nil {
		return agentEditState{}
	}
	flag := agentEditFlagTree(state.Tree)
	flag.fromMarkdown = state.FromMarkdown
	return flag
}

func agentEditFlagTree(tree *pmdoc.Node) agentEditState {
	flag := agentEditState{known: true}
	for at, block := range tree.Children {
		cause := pmdoc.VerbatimTextCause(block, at == 0)
		if cause != agentEditVerbatimCause {
			continue
		}
		flag.flagged = true
		if !slices.Contains(flag.causes, cause) {
			flag.causes = append(flag.causes, cause)
		}
		for _, writer := range pmdoc.VerbatimTextWriters(block, at == 0) {
			if slices.Contains(agentEditWriters[:], writer) && !slices.Contains(flag.writers, writer) {
				flag.writers = append(flag.writers, writer)
			}
		}
	}
	return flag
}

type agentEditClass int

const (
	agentEditFlagged agentEditClass = iota
	agentEditNotFlagged
	agentEditNoStateRead
	agentEditStateRefused
	agentEditClasses
)

func agentEditClassOf(state docs.StoredTree) agentEditClass {
	switch {
	case state.Refused != "":
		return agentEditStateRefused
	case state.Tree == nil:
		return agentEditNoStateRead
	case agentEditFlagTree(state.Tree).flagged:
		return agentEditFlagged
	}
	return agentEditNotFlagged
}

type agentEditNarrowedState struct {
	known          bool
	fromMarkdown   bool
	flagged        bool
	unmarkedChange bool
	htmlBlockStart int
	folded         bool
	undecided      bool
	foldReason     agentEditFoldReason
	otherRenderer  bool
}

func agentEditNarrowedFlag(state docs.StoredTree) agentEditNarrowedState {
	if state.FromMarkdown {
		blocks, folded, err := pmdoc.NarrowedMarkdownBlocks(state.Markdown)
		narrowed := agentEditNarrowedState{
			known: err == nil, fromMarkdown: true, flagged: err == nil && len(blocks) > 0,
			folded: folded, otherRenderer: state.OtherRenderer,
		}
		switch {
		case !narrowed.known || state.Tree == nil:
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
		case narrowed.flagged:
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldMarkdownChanged
			narrowed.htmlBlockStart = agentEditHTMLBlockStart(state.Tree)
		default:
			narrowed.readBack(state)
		}
		return narrowed
	}
	switch {
	case state.Refused != "":
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldRefused}
	case state.Tree == nil:
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldNoState}
	}
	blocks, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree)
	if err != nil {
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldRefused}
	}
	narrowed := agentEditNarrowedState{known: true, flagged: len(agentEditVerbatimBlocks(state.Tree, blocks)) > 0, folded: folded}
	if narrowed.flagged {
		narrowed.htmlBlockStart = agentEditHTMLBlockStart(state.Tree)
	}
	return narrowed
}

var agentEditHTMLStartKinds = [...]int{1, 2, 3, 5}

const (
	agentEditHTMLDeclarationKind = 4
	agentEditHTMLStartKindCount  = 6
)

func agentEditHTMLBlockStart(tree *pmdoc.Node) int {
	start, declaration := 0, false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "html" {
			return true
		}
		attrs, _ := node.Attrs.Core.(pmdoc.HTMLAttrs)
		value := attrs.Value.Value()
		switch kind := pmdoc.HTMLBlockStartOutlivingABlankLine(value); {
		case kind == agentEditHTMLDeclarationKind:
			declaration = true
		case kind > 0 && (start == 0 || kind < start):
			start = kind
		}
		return true
	})
	if start == 0 && declaration {
		return agentEditHTMLDeclarationKind
	}
	return start
}

func (narrowed *agentEditNarrowedState) readBack(state docs.StoredTree) {
	rendering, _, _, err := pmdoc.RenderWithLayout(state.Tree)
	switch {
	case err != nil:
		narrowed.known = false
		narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
	case !pmdoc.SameRendering(rendering, state.Markdown):
		narrowed.unmarkedChange = true
		narrowed.undecided, narrowed.foldReason = true, agentEditFoldMarkdownChanged
	default:
		if _, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree); err == nil {
			narrowed.folded = narrowed.folded || folded
		} else {
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
		}
	}
}

func agentEditNarrowedClassOf(state docs.StoredTree) agentEditClass {
	if !state.FromMarkdown {
		return agentEditNoStateRead
	}
	switch blocks, _, err := pmdoc.NarrowedMarkdownBlocks(state.Markdown); {
	case err != nil:
		return agentEditStateRefused
	case len(blocks) > 0:
		return agentEditFlagged
	}
	return agentEditNotFlagged
}

type agentEditStates struct {
	folded, foldedFlagged     int
	markdown, markdownFlagged int
	unread                    int
}

func (r *agentEditRequest) read(cursors []int64, states map[int64]agentEditState) {
	if len(cursors) == 0 {
		r.reasons[agentEditNoState] = true
		return
	}
	for _, cursor := range cursors {
		state := states[cursor]
		switch {
		case !state.known:
			r.states.unread++
			continue
		case state.fromMarkdown:
			r.states.markdown++
			if state.flagged {
				r.states.markdownFlagged++
			}
		default:
			r.states.folded++
			if state.flagged {
				r.states.foldedFlagged++
			}
		}
		if !state.flagged {
			continue
		}
		for _, cause := range state.causes {
			if !slices.Contains(r.causes, cause) {
				r.causes = append(r.causes, cause)
			}
		}
	}
}

func (r *agentEditRequest) settle(markdownStands bool) {
	flagged := r.states.foldedFlagged + r.states.markdownFlagged
	unflagged := r.states.folded - r.states.foldedFlagged
	unknown := r.states.unread
	if markdownStands {
		unflagged += r.states.markdown - r.states.markdownFlagged
	} else {
		unknown += r.states.markdown - r.states.markdownFlagged
	}
	if unknown > 0 {
		r.reasons[agentEditUnknownState] = true
	}
	if flagged > 0 && unflagged > 0 {
		r.reasons[agentEditStatesDiffer] = true
	}
	r.flagged = !r.uncertain() && flagged > 0
}

func (r *agentEditRequest) unknownToTheFold() bool {
	return r.states.markdown+r.states.unread > 0 &&
		(r.states.foldedFlagged <= 0 || r.states.folded <= r.states.foldedFlagged)
}

func (r *agentEditRequest) exactToTheFold() bool {
	if r.states.markdown+r.states.unread > 0 || r.states.folded == 0 {
		return false
	}
	if r.states.foldedFlagged > 0 && r.states.folded > r.states.foldedFlagged {
		return false
	}
	return !r.reasons[agentEditCallerKind] && !r.reasons[agentEditReference]
}

type agentEditNarrowed struct {
	states         agentEditNarrowedStates
	reasons        [agentEditReasons]bool
	flagged        bool
	folded         bool
	undecided      bool
	reason         agentEditFoldReason
	currentUnknown bool
}

type agentEditNarrowedStates struct {
	exact, exactFlagged       int
	markdown, markdownFlagged int
	markdownUnmarked          int
	unread                    int
}

type agentEditFoldReason int

const (
	agentEditFoldMarkdownChanged agentEditFoldReason = iota
	agentEditFoldNoState
	agentEditFoldRefused
	agentEditFoldReasons
)

var agentEditFoldReasonNames = [agentEditFoldReasons]string{"markdown_changed", "no_state", "refused"}

func (r *agentEditRequest) readNarrowed(cursors []int64, states map[int64]agentEditNarrowedState) {
	var undecided [agentEditFoldReasons]bool
	if len(cursors) == 0 {
		r.narrowed.reasons[agentEditNoState] = true
		undecided[agentEditFoldNoState] = true
	}
	for _, cursor := range cursors {
		state := states[cursor]
		switch {
		case !state.known:
			r.narrowed.states.unread++
		case state.fromMarkdown:
			r.narrowed.states.markdown++
			switch {
			case state.flagged:
				r.narrowed.states.markdownFlagged++
			case state.unmarkedChange:
				r.narrowed.states.markdownUnmarked++
			}
		default:
			r.narrowed.states.exact++
			if state.flagged {
				r.narrowed.states.exactFlagged++
			}
		}
		r.narrowed.folded = r.narrowed.folded || state.folded
		if state.undecided {
			undecided[state.foldReason] = true
		}
	}
	if at := slices.Index(undecided[:], true); at >= 0 {
		r.narrowed.undecided, r.narrowed.reason = true, agentEditFoldReason(at)
	}
}

func (r *agentEditRequest) settleNarrowed(markdownStands bool) {
	flagged := r.narrowed.states.exactFlagged + r.narrowed.states.markdownFlagged
	unflagged := r.narrowed.states.exact - r.narrowed.states.exactFlagged
	unknown := r.narrowed.states.unread + r.narrowed.states.markdownUnmarked
	stood := r.narrowed.states.markdown - r.narrowed.states.markdownFlagged - r.narrowed.states.markdownUnmarked
	if markdownStands {
		unflagged += stood
	} else {
		unknown += stood
	}
	if unknown > 0 {
		r.narrowed.reasons[agentEditUnknownState] = true
	}
	if flagged > 0 && unflagged > 0 {
		r.narrowed.reasons[agentEditStatesDiffer] = true
	}
	r.narrowed.flagged = !r.narrowedUncertain() && flagged > 0
}

func (r *agentEditRequest) narrowedUncertain() bool {
	return slices.Contains(r.narrowed.reasons[:], true)
}

func (r *agentEditRequest) narrowedReason() agentEditReason {
	return agentEditReason(slices.Index(r.narrowed.reasons[:], true))
}

func (r *agentEditRequest) narrowedExactToTheFold() bool {
	if r.narrowed.states.markdown+r.narrowed.states.unread > 0 || r.narrowed.states.exact == 0 {
		return false
	}
	if r.narrowed.states.exactFlagged > 0 && r.narrowed.states.exact > r.narrowed.states.exactFlagged {
		return false
	}
	return !r.reasons[agentEditCallerKind] && !r.reasons[agentEditReference]
}
