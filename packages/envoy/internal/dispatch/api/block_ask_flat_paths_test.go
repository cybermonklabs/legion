package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// requireTree states that tree, the tree what names, is want, a tree the test writes out.
func requireTree(t *testing.T, what string, tree json.RawMessage, want string) {
	t.Helper()
	if tree == nil || !jsonEqual(t, tree, want) {
		t.Fatalf("%s drew %s, want %s", what, tree, want)
	}
}

// A block ask's search snippet draws an option's label from its document only where the label
// holds a formula of its own. On a build that creates math, which writes every line in the math
// grammar, a hit whose question holds the formula `$y$` is drawn from its pieces, and its option
// `**Pay** now` draws as the characters of its row's flat label, with no strong mark, beside the
// separators of its fields drawn as their characters. On the ordinary build the hit draws the one
// read of its snippet.
func TestABlockAsksSnippetDrawsALabelWithNoFormulaWithoutItsMarks(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, _ := blockAskHandler(t)
		question := "Price $y$ quarterly?"
		if creating {
			question = "Price y quarterly?"
		}
		_, askID := seedBlockAsk(t, handler, "Snippet marks", "pay",
			":::ask{#pay urgency=\"med\"}\nPrice $y$ quarterly?\n\n- **Pay** now\n- Wait\n:::\n", question)
		hit := searchHitOf(t, handler, "quarterly", askID, nil)
		if !creating {
			requireSingleSnippetRead(t, "the snippet tree", hit)
			return
		}
		requireTree(t, "the snippet tree", json.RawMessage(hit.SnippetTree), `{"type":"doc","content":[{"type":"paragraph","content":[`+
			`{"type":"text","text":"Price "},{"type":"math_inline","content":[{"type":"text","text":"y"}]},{"type":"text","text":" "},`+
			`{"type":"text","marks":[{"type":"searchHighlight"}],"text":"quarterly"},{"type":"text","text":"?"},`+
			`{"type":"text","text":" Pay now Wait"},{"type":"text","text":" "},{"type":"text","text":" "}]}]}`)
	})
}

// An edit of a block ask keeps the document's own source of a replaced text only where that text
// holds a formula of its own. So on a build that creates math, which writes every line in the math
// grammar, the edit history draws a replaced question `**Pay** now?`, option label `**Pay** now`
// and description `A **bold** reason`, none of which holds a formula, as the characters their row
// held, with no strong mark, as the ordinary build draws them.
func TestAnEditHistoryDrawsAReplacedTextWithNoFormulaWithoutItsMarks(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, _ := blockAskHandler(t)
		_, askID := seedBlockAsk(t, handler, "Edited marks", "edited",
			":::ask{#edited urgency=\"med\"}\n**Pay** now?\n\n- **Pay** now: A **bold** reason\n- Wait\n:::\n", "Pay now?")
		edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
			"question": "Which is it?", "actor": sessionActor(),
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("edit the block ask: status=%d body=%s", edited.Code, edited.Body)
		}
		read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
		for _, text := range []struct{ path, want string }{
			{"edits.0.previous.question_tree", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pay now?"}]}]}`},
			{"edits.0.previous.options.0.label_tree", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pay now"}]}]}`},
			{"edits.0.previous.options.0.description_tree", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"A bold reason"}]}]}`},
		} {
			tree, _ := valueAt(t, read, text.path)
			requireTree(t, text.path, tree, text.want)
		}
	})
}

// An edge's excerpt at a block ask's answer part is a head of the part, and where it stops inside
// a chosen label that label draws as the flat text it is a head of, since no rendering the answer
// stored is a rendering of the head. So on either build the excerpt of an answer that chose a label
// longer than the excerpt, `Pick \$n\$ x…` in its document, draws `$n$` as the characters it holds.
func TestAnAnswerPartsLabelThatAnExcerptCutsDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		label := "Pick $n$ " + strings.Repeat("x", 600)
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Cut label", "which",
			":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$ "+strings.Repeat("x", 600)+"\n- No\n:::\n", "Which one?")
		answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{label}})
		answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
		if len(answers) != 1 {
			t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
		}
		citing := createReferenceAPIIssue(t, handler, "TEST").Key
		comment := createReferenceAPIComment(t, handler, citing, "See "+refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, answers[0])+".").ID
		edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
		requireTree(t, "the edge's excerpt at the answer part", referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#"+answers[0])),
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick $n$ `+strings.Repeat("x", 471)+`"}]}]}`)
	})
}

// An answer that stored no rendering of its chosen labels - an answer whose labels hold no formula,
// as here even where its document reads math, one given before the renderings were stored, or one
// whose row is gone - draws each label in its answer part as the flat text it is a copy of. So on a
// build that creates math the part of an answer that chose `Pick \$n\$` with the words
// `Use $x$` draws the label's `$n$` as the characters it holds beside the words' formula, as the
// answer part draws with the rendering stored (answeredPartTrees), and on the ordinary build the
// one reading of the whole part.
func TestAnAnswerPartsLabelWithNoStoredRenderingDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Unstored label", "which",
			":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which one?")
		answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use $x$"})
		answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
		if len(answers) != 1 {
			t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
		}
		var stored int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from ask_chosen_label_sources where ask_id = $1`, ask).Scan(&stored); err != nil {
			t.Fatalf("count the answer's stored label renderings: %v", err)
		}
		if stored != 0 {
			t.Fatalf("the answer whose label holds no formula stored %d rendering(s) of it, want none", stored)
		}
		part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, answers[0])
		requireAnswerPartTree(t, "the part's text", treeAt(t, handler, "/api/v1/references?"+url.Values{"to": {part}}.Encode(), "node.text_tree"), creating)
	})
}

// A block question's flat text holds a task-form comment where its document writes the task's
// line as escaped text, and an edge's excerpt at the question part leaves that comment out of the
// flat text it draws where the document gives the question no formula and a line of the excerpt
// after the task closes the task's paragraph. So on either build a question written
// `Ship \$n\$ now?` draws its `$n$` as the characters it holds there, beside the task's box and
// with no html node.
func TestABlockQuestionsExcerptWithoutItsCommentDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, _ := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Question task", "ship",
			":::ask{#ship urgency=\"med\"}\nShip \\$n\\$ now?\n\n\\- [x] \\<!-- -->\n\nDone.\n\n- Yes\n- No\n:::\n", "Ship $n$ now?\n\n- [x] <!-- -->\n\nDone.")
		citing := createReferenceAPIIssue(t, handler, "TEST").Key
		comment := createReferenceAPIComment(t, handler, citing, "See "+refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, "b1")+".").ID
		edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
		requireTree(t, "the edge's excerpt at the question part", referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#b1")),
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship $n$ now?"}]},`+
				`{"type":"bullet_list","content":[{"type":"list_item","attrs":{"checked":true,"spread":false},"content":[{"type":"paragraph"}]}]},`+
				`{"type":"paragraph","content":[{"type":"text","text":"Done."}]}]}`)
	})
}

// A copy of a block ask's question whose read of the asks' places fails - here because the column
// of the documents' renderer stamps it reads is gone - draws as the flat text it is a copy of, its
// caller having read the ask as a block ask, and the failure is logged. So on either build the
// question `Cost \$n\$ now?`, as the batched reference read draws its question part's text, draws
// its `$n$` as the characters it holds.
func TestABlockQuestionWhosePlacesReadFailsDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy, and captureLog
	// the default logger.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Unread places", "cost",
			":::ask{#cost urgency=\"med\"}\nCost \\$n\\$ now?\n\n- Yes\n- No\n:::\n", "Cost $n$ now?")
		if _, err := database.Pool.Exec(t.Context(), `alter table artifact_versions rename column renderer_version to unread_renderer_version`); err != nil {
			t.Fatalf("make the documents' stamps unreadable: %v", err)
		}
		testcleanup.Add(t, func() {
			if _, err := database.Pool.Exec(context.Background(), `alter table artifact_versions rename column unread_renderer_version to renderer_version`); err != nil {
				t.Errorf("make the documents' stamps readable again: %v", err)
			}
		})
		logged := captureLog(t)
		question := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, "b1")
		requireTree(t, "the question part's reference target", treeAt(t, handler, "/api/v1/reference-targets?"+url.Values{"ref": {question}}.Encode(), "targets.0.text_tree"),
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Cost $n$ now?"}]}]}`)
		if logged.Lines("read the block asks whose question a read copies failed") == "" {
			t.Fatalf("no warning says the read of the asks' places failed: %s", logged.String())
		}
	})
}
