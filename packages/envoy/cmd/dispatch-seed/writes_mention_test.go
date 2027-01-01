package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// writesMention reads every mention the grammar could resolve, resolved or not: a reference, a bare
// issue key and a `#id`, and no key that runs on into a word.
func TestWritesMentionReadsEveryMentionTheGrammarCouldResolve(t *testing.T) {
	t.Parallel()
	origins := text.ServerOrigins("https://dispatch.example", nil, nil)
	for body, writes := range map[string]bool{
		"A reviewer reads the dispatch thread and checks the decision": false,
		"Ship it with ACME-1x builds":                                  false,
		"Read dispatch://AB-12 first":                                  true,
		"Read dispatch://AB-1":                                         true,
		"Ship it with ACME-1":                                          true,
		"See #b-q1 above":                                              true,
	} {
		if got := writesMention(body, origins); got != writes {
			t.Errorf("writesMention(%q) = %v, want %v", body, got, writes)
		}
	}
}
