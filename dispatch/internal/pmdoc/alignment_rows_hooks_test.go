//go:build testhooks

package pmdoc

import (
	"strings"
	"testing"
)

func TestAMoveAcrossRulesKeepsTheIDsAndStandInsOfTheUnchangedTail(t *testing.T) {
	t.Parallel()
	_, _, live, _ := liveMarkdown(t, alignRowsAcrossRulesLive)
	parsed, written, stands, _ := alignRowsAtBudget(t, live, alignRowsAcrossRulesUpload, alignBudget)
	livePaths, nextPaths := blockPaths(live), blockPaths(parsed)
	liveAt, nextAt := map[string]*Node{}, map[string]*Node{}
	for block, path := range livePaths {
		liveAt[path] = block
	}
	for block, path := range nextPaths {
		nextAt[path] = block
	}
	for _, path := range []string{"6", "7", "8", "9"} {
		held, uploaded := liveAt[path], nextAt[path]
		if uploaded.ID() != held.ID() {
			t.Errorf("unchanged block %s (%q) has id %q after the upload, want its live id %q", path, TextContent(held), uploaded.ID(), held.ID())
		}
		if stands[held] != uploaded {
			t.Errorf("unchanged block %s (%q) stands in as %q, want %s", path, TextContent(held), nextPaths[stands[held]], path)
		}
	}
	compared := StripAnchorMarks(live)
	next, err := parseUnstamped(alignRowsAcrossRulesUpload, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	got := alignProbedForTest(compared, next, written, alignBudget, alignOptions{owners: true})
	if len(got.owners) > 0 {
		t.Errorf("a part wrote outside its own free blocks: %s", strings.Join(got.owners, "; "))
	}
	if failure := partOrderAgrees(compared, next, written, got); failure != "" {
		t.Error(failure)
	}
	if failure, _ := theWholeSearchAgrees(compared, next, written, got); failure != "" {
		t.Error(failure)
	}
}

func TestACutPrefixBudgetExhaustionGrantsNoCutSuffixStandIns(t *testing.T) {
	t.Parallel()
	const (
		liveText   = "# Title\n\n---\n\nX\n\nUnique1\n\n---\n\nUnique2\n\nX\n"
		uploadText = "# Title\n\nX\n\n---\n\nUnique1\n\n---\n\nUnique2\n\nX\n"
	)
	_, _, live, _ := liveMarkdown(t, liveText)
	compared := StripAnchorMarks(live)
	next, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	written := writtenBlockIDs(next)
	full := alignProbedForTest(compared, next, written, alignBudget, alignOptions{owners: true})
	if full.fellBack || full.degraded > 0 {
		t.Fatalf("full budget fellBack=%t degraded=%d, want strict completion", full.fellBack, full.degraded)
	}
	if len(full.owners) > 0 {
		t.Fatalf("full budget wrote outside part ownership: %s", strings.Join(full.owners, "; "))
	}
	if len(full.parts) != 1 || len(full.parts[0].residualLive) >= len(full.parts[0].live) {
		t.Fatalf("full budget did not cut a suffix on the fixture: parts=%+v", full.parts)
	}
	livePaths, nextPaths := blockPaths(compared), blockPaths(next)
	liveAt, nextAt := map[string]*Node{}, map[string]*Node{}
	for block, path := range livePaths {
		liveAt[path] = block
	}
	for block, path := range nextPaths {
		nextAt[path] = block
	}
	for _, check := range []struct{ path, text string }{{"3", "Unique1"}, {"5", "Unique2"}} {
		if TextContent(liveAt[check.path]) != check.text || TextContent(nextAt[check.path]) != check.text {
			t.Fatalf("block %s holds %q live and %q uploaded, want %q in both", check.path, TextContent(liveAt[check.path]), TextContent(nextAt[check.path]), check.text)
		}
	}
	exercised := 0
	for budget := 0; budget < full.charged; budget++ {
		got := alignProbedForTest(compared, next, written, budget, alignOptions{owners: true})
		if len(got.owners) > 0 {
			t.Fatalf("budget %d wrote outside part ownership: %s", budget, strings.Join(got.owners, "; "))
		}
		for _, path := range []string{"3", "5"} {
			if pair, ok := got.pairs[liveAt[path]]; !ok || pair.next != nextAt[path] || !pair.standsIn {
				t.Errorf("budget %d: written-unique block %s inside the cut suffix pairs as %+v (paired %t), want a stand-in on uploaded block %s", budget, path, pair, ok, path)
			}
		}
		for _, part := range got.parts {
			if part.strictComplete || len(part.residualLive) >= len(part.live) {
				continue
			}
			exercised++
			for _, block := range part.live {
				if !got.undecided[block] {
					t.Errorf("budget %d: fallen-back cut block %s is not marked undecided", budget, livePaths[block])
				}
				if pair, ok := got.pairs[block]; ok && pair.standsIn {
					t.Errorf("budget %d: fallen-back cut block %s still grants a stand-in", budget, livePaths[block])
				}
			}
		}
	}
	if exercised == 0 {
		t.Fatalf("no budget below %d hit cut followed by prefix exhaustion", full.charged)
	}
}
