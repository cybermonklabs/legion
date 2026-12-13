package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The daemon's body check and its Markdown write run against a real Dispatch built from this tree,
// serving a database of the test's own. The check answers what the route that takes the post
// answers: a body Dispatch's message route refuses is refused by the check under the same code and
// in the same words (PostMessage is the write the outbox makes), and a body the check takes is
// posted. The write hands Dispatch the tree close-wait.md is built as (record.CloseWaitDocument),
// with ids and a reason that hold backticks, brackets and line breaks, and Dispatch's serializer
// answers Markdown it would store unchanged; a tree outside its schema is Dispatch's own refusal,
// never ErrRouteMissing.
func TestTheDaemonsBodyCheckAndMarkdownWriteReadScratchDispatchsAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := dispatch.New(d.base, dispatch.BearerTransport(d.token, transport))

	for _, tc := range []struct {
		name, body, code string
		decision         bool
	}{
		{name: "a block past the block bound", body: strings.Repeat("x", dispatchbody.BlockUnits+1), code: "CAP_EXCEEDED"},
		{name: "more blocks than a body holds", body: strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks+1), "\n\n"), code: "CAP_EXCEEDED"},
		{name: "an ask block", body: "The plan is wrong.\n\n:::ask{urgency=\"med\"}\nWhich table should the plan name?\n\n- users: the old one\n- accounts: the new one\n:::\n",
			code: "DECISION_BLOCK_IN_BODY", decision: true},
	} {
		refusal, err := client.CheckBody(ctx, tc.body)
		if err != nil || refusal == nil || refusal.Code != tc.code || refusal.DecisionBlock() != tc.decision || refusal.Message == "" {
			t.Errorf("CheckBody of %s = %+v, %v; want Dispatch's %s in its words", tc.name, refusal, err, tc.code)
			continue
		}
		var posted *dispatch.Error
		if err := client.PostMessage(ctx, issue, tc.body, ""); !errors.As(err, &posted) || posted.Code != refusal.Code || posted.Message != refusal.Message {
			t.Errorf("PostMessage of %s = %v; want the refusal the check gave, %s %q", tc.name, err, refusal.Code, refusal.Message)
		}
	}

	const taken = "The close waits for the merge.\n\n```\nfenced\n```\n"
	if refusal, err := client.CheckBody(ctx, taken); err != nil || refusal != nil {
		t.Errorf("CheckBody of a body Dispatch takes = %+v, %v; want no refusal and no error", refusal, err)
	}
	if err := client.PostMessage(ctx, issue, taken, ""); err != nil {
		t.Errorf("PostMessage of the body the check took = %v; want it posted", err)
	}

	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	wait, err := json.Marshal(record.StoredWait{Entered: since,
		Checks:     []record.WaitCheck{{ID: "c-after", When: "after_merge", Answer: "no_result", Since: since}, {ID: "`a`b c", When: "after_merge", Answer: "no_result", Since: since}},
		Unapproved: &record.WaitUnapproved{Checks: []string{"x``y", "edge`"}, Since: since},
		Unread:     &record.WaitUnread{Cause: "the read failed: [click](https://evil.example)\n- c-x: ``` fenced", Since: since}})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := record.CloseWaitDocument(record.Issue{Key: issue, CloseWait: wait})
	if err != nil {
		t.Fatalf("build close-wait.md: %v", err)
	}
	markdown, err := client.WriteMarkdown(ctx, tree)
	if err != nil {
		t.Fatalf("WriteMarkdown of close-wait.md's tree = %v; want Dispatch's Markdown for it", err)
	}
	for _, want := range []string{"# What the close of " + issue + " waits for", "c-after", "evil.example"} {
		if !strings.Contains(markdown, want) {
			t.Errorf("the Markdown Dispatch wrote lacks %q:\n%s", want, markdown)
		}
	}
	var stored struct {
		Markdown string `json:"markdown"`
	}
	dispatchCall(t, d.base, http.MethodPost, "/api/v2/markdown-round-trips", map[string]string{"markdown": markdown}, &stored)
	if stored.Markdown != markdown {
		t.Errorf("Dispatch would store the Markdown it wrote as other text:\nwrote\n%s\nwould store\n%s", markdown, stored.Markdown)
	}

	var refused *dispatch.Error
	_, err = client.WriteMarkdown(ctx, dispatchbody.Node{Type: "doc", Content: []dispatchbody.Node{{Type: "no_such_node"}}})
	if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || errors.Is(err, dispatch.ErrRouteMissing) {
		t.Errorf("WriteMarkdown of a tree outside the schema = %v; want Dispatch's 400, never ErrRouteMissing", err)
	}
}
