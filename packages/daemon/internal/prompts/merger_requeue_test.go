package prompts

import (
	"strings"
	"testing"
)

// The daemon writes legion-verdict on each merge group's commit of a repository whose base
// requires it, and no check is written while it is down, so a queue whose check times out removes
// the entry as `failed_checks`. That removal is no work to fix. The merger's part therefore, for a
// base whose rules require `legion-verdict`, finds the group commit of the removal (its
// beforeCommit, or where that is empty the newest gh-readonly-queue/ branch the queue made for the
// pull request, from the repository's activity) and counts its legion-verdict runs. With none, it
// enqueues the same head again once the head's own legion-verdict stands, records that enqueue,
// and sends nothing back; with any, the group's checks failed and it decides the failed check as
// before. Each head gets that requeue once: a second such removal of the same head, which its own
// recorded enqueue shows, goes to the architect. A base that does not require `legion-verdict`
// decides every `failed_checks` removal as a failed check, as before, so no group of a repository
// the daemon writes no verdict on is requeued for a check nobody writes. All of it sits in one
// paragraph. This shows the text is in the merger's part, never that a merger follows it.
func TestMergerPromptRequeuesAMissingLegionVerdict(t *testing.T) {
	part := rolePart(t, "merger.md")
	text := strings.Join(strings.Fields(part), " ")
	const missing = "no `legion-verdict` run reached the group commit"
	for _, phrase := range []string{
		"gh api 'repos/<o>/<r>/rules/branches/<base>' --jq '[.[] | select(.type == \"required_status_checks\") | .parameters.required_status_checks[].context] | index(\"legion-verdict\")'",
		"First find that group commit. It is the `beforeCommit` of the removal.",
		"gh api --paginate 'repos/<o>/<r>/activity?activity_type=branch_creation&time_period=day&per_page=100' --jq '.[] | select(.ref | test(\"^refs/heads/gh-readonly-queue/.+/pr-<n>-[0-9a-f]+$\")) | [.timestamp, .after] | @tsv'",
		"gh api 'repos/<o>/<r>/commits/<group commit>/check-runs?check_name=legion-verdict' --jq .total_count",
		"gh api 'repos/<o>/<r>/commits/<head>/check-runs?check_name=legion-verdict' --jq '[.check_runs[] | select(.app.slug == \"<slug>\") | .conclusion]'",
		missing,
		"When it reads `success`, enqueue the same head again (step 4), and record that enqueue in a `dispatch comment` on the issue that names the group commit.",
		"If that command lists no branch, tell the architect with `envoy_publish` to its encoded role token, and quote its output.",
		"- `null`: decide the failed check as *A check that failed* below says.",
		"- Any other count: decide the failed check as *A check that failed* below says.",
		"Decide its cause as *A group check that never reported* below says.",
	} {
		if !strings.Contains(text, phrase) {
			t.Errorf("the merger's part omits %q", phrase)
		}
	}
	var paragraphs []string
	for _, paragraph := range strings.Split(part, "\n\n") {
		if strings.Contains(strings.Join(strings.Fields(paragraph), " "), missing) {
			paragraphs = append(paragraphs, strings.Join(strings.Fields(paragraph), " "))
		}
	}
	if len(paragraphs) != 1 {
		t.Fatalf("the merger's paragraphs naming %q are %q; want one", missing, paragraphs)
	}
	for _, want := range []string{
		"send nothing back",
		"Each head gets one such enqueue.",
		"Read your own `dispatch comment`s on the issue first.",
		"If one already records such an enqueue of this head, enqueue nothing: tell the architect with `envoy_publish` to its encoded role token, name the head and both group commits, and quote the two reads above.",
		"When it reads `success`, enqueue the same head again (step 4)",
	} {
		if !strings.Contains(paragraphs[0], want) {
			t.Errorf("the merger's paragraph naming %q omits %q: %q", missing, want, paragraphs[0])
		}
	}
}
