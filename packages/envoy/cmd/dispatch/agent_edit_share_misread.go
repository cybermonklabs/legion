package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type agentEditCurrentTree struct {
	flagged, unknown bool
	misread          pmdoc.MisreadBlocks
}

func agentEditCurrentTreeOf(state docs.StoredTree, class agentEditClass) agentEditCurrentTree {
	if class != agentEditFlagged && class != agentEditNotFlagged {
		return agentEditCurrentTree{unknown: true}
	}
	misread, err := pmdoc.MisreadBlocksOf(state.Tree)
	if err != nil {
		return agentEditCurrentTree{unknown: true}
	}
	return agentEditCurrentTree{flagged: class == agentEditFlagged, misread: misread}
}

func (c agentEditCurrentTree) holdsAny() bool {
	return c.flagged || c.unknown || c.misread != pmdoc.MisreadBlocks{}
}

type agentEditCurrentReads struct {
	first, last time.Time
}

func (r *agentEditCurrentReads) at(now time.Time) {
	if r.first.IsZero() {
		r.first = now
	}
	r.last = now
}

func (m *agentEditMeasurement) misreadShare(agentEdits int) float64 {
	return agentEditShareOf(m.currentEdits(agentEditCurrentTree.holdsAny), agentEdits)
}

func (m *agentEditMeasurement) currentEdits(holds func(agentEditCurrentTree) bool) int {
	count := 0
	for at := range m.requests {
		if holds(m.requests[at].current) {
			count++
		}
	}
	return count
}

func (m *agentEditMeasurement) reportMisread(out *strings.Builder, agentEdits int) {
	if !m.currentReads.first.IsZero() {
		fmt.Fprintf(out, "%s: current trees read from=%s to=%s\n", agentEditShareLabel,
			m.currentReads.first.UTC().Format(time.RFC3339), m.currentReads.last.UTC().Format(time.RFC3339))
	}
	for _, kind := range []struct {
		name  string
		holds func(agentEditCurrentTree) bool
	}{
		{"reads_as_others", func(c agentEditCurrentTree) bool { return c.misread.ReadsAsOthers }},
		{"mark_twice", func(c agentEditCurrentTree) bool { return c.misread.MarkTwice }},
		{"rendering_refused", func(c agentEditCurrentTree) bool { return c.misread.Refused }},
		{"unknown", func(c agentEditCurrentTree) bool { return c.unknown }},
		{"any", agentEditCurrentTree.holdsAny},
	} {
		edits := m.currentEdits(kind.holds)
		fmt.Fprintf(out, "%s: current trees holding %s edits=%d share=%.2f\n", agentEditShareLabel, kind.name, edits, agentEditShareOf(edits, agentEdits))
	}
}

func agentEditVerbatimBlocks(tree *pmdoc.Node, blocks []int) []int {
	return slices.DeleteFunc(blocks, func(index int) bool {
		return pmdoc.VerbatimTextCause(tree.Children[index], index == 0) != agentEditVerbatimCause
	})
}
