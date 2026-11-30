package textcheck

// internal/runtime/tmux/deployment_block_test.go reads no text outside its own package and has
// no row: runtime_tmux_block_extract.txt, the copy of the deployment guide's `runtime.tmux`
// table it reads its rows from, stands in its own directory, and this row is what holds that
// copy to the guide, in the text-check job (dispatch://INFRA-1413).
//ci:reads docs/deployment.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheRuntimeTmuxBlockExtractIsTheGuidesTable
//ci:reads packages/daemon/internal/runtime/tmux/runtime_tmux_block_extract.txt `packages/daemon/internal/textcheck/waiting_line_texts_test.go#readExtract` reads it as ../runtime/tmux/runtime_tmux_block_extract.txt for TestTheRuntimeTmuxBlockExtractIsTheGuidesTable, the committed copy it holds the guide's `runtime.tmux` table to (quotedBody)

import (
	"slices"
	"strings"
	"testing"
)

// The `runtime.tmux` table of the deployment guide - the table under its `## The runtime.tmux
// block` heading, which lists every variable the tmux runtime sets on a pane, sets to the empty
// value or keeps the daemon's own out of, each with its reason - is held to the runtime by
// internal/runtime/tmux's TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves, which
// holds the table's rows to the runtime's own lists.
// That comparison is in two halves, because a test that reads the guide puts the guide in its
// job's filter — a declared read applies to every compiled source file of a run — and a
// documentation-only edit would then start the whole daemon Go lane. The product half reads
// internal/runtime/tmux/runtime_tmux_block_extract.txt, a copy of the heading and its table
// committed beside it; this half holds that copy to the guide. Neither half alone is the
// guarantee: together they are the one a single test would give. It is the pattern of the
// troubleshooting page's refusal table (troubleshooting_refusals_doc_test.go, INFRA-1413).
//
// What it proves: the guide has the copy's heading as a line of its own, and the section under
// it, to the next `## ` heading, holds the copy's table as one passage of whole lines and no
// table row outside it, both as the guide is written and as it renders (tableOfThePage), so that
// a heading or a row an HTML comment holds, which the rendered guide does not show, fails rather
// than passing as the table. What it does not: that a row names a variable the runtime acts on,
// which is the product half's.
const (
	// The committed copy, read from the package whose test reads it, and the guide, read under
	// ../../../.. by shippedText.
	runtimeTmuxBlockExtract = "../runtime/tmux/runtime_tmux_block_extract.txt"
	deploymentGuide         = "docs/deployment.md"
)

// The committed copy of the deployment guide's `runtime.tmux` table is the guide's own heading
// and table, line for line. An edit to the guide alone fails here: a heading renamed, or a row
// reworded, added or deleted, would otherwise never reach internal/runtime/tmux's check, which
// reads the copy and not the guide. The failure prints what the guide carries now, so the fix is
// a paste.
func TestTheRuntimeTmuxBlockExtractIsTheGuidesTable(t *testing.T) {
	heading, table, _ := strings.Cut(quotedBody(t, runtimeTmuxBlockExtract), "\n")
	rows := strings.Split(strings.TrimLeft(table, "\n"), "\n")
	if !strings.HasPrefix(heading, "## ") || slices.ContainsFunc(rows, func(row string) bool { return !strings.HasPrefix(row, "|") }) {
		t.Fatalf("%s carries no heading line and table under its `#` header: what stands there is the "+
			"guide's `## ` heading, a blank line and the table's rows, which internal/runtime/tmux's "+
			"TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves reads", runtimeTmuxBlockExtract)
	}
	err := tableOfThePage(shippedText(t, deploymentGuide), heading, rows)
	if err != nil {
		t.Errorf("%s is no longer the table under %q in %s, which internal/runtime/tmux's "+
			"TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves reads it for: %v\n"+
			"repaste the copy from the guide as it reads now, or take out the comment the failure names, in "+
			"the same commit as the edit that changed it",
			runtimeTmuxBlockExtract, heading, deploymentGuide, err)
	}
}
