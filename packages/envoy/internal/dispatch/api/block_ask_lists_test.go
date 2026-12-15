package api

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The block ask the tests below write escapes each dollar of its question and options, so its
// row stores their flat text, `$n$` among it, which an ordinary build draws as the characters it
// is. The ask the API opens beside it is authored, so its `$x$` is a formula on a build that
// creates math.
const (
	blockAskListsMarkdown = ":::ask{#cost urgency=\"med\" multiple=\"false\"}\nCost \\$n\\$ now?\n\n" +
		"- Pay \\$n\\$: Spend \\$n\\$ today.\n- Wait: Hold off.\n:::\n"
	blockAskListsQuestion = "Cost $n$ now?"
	plainAskListsQuestion = "Cost $x$ now?"
)

// blockAskListsFixture is one issue whose spec holds the block ask above (block) beside an ask
// the API opened (plain).
type blockAskListsFixture struct {
	handler      http.Handler
	database     *store.Store
	issue        string
	block, plain string
}

// newBlockAskListsFixture writes the block ask into a new issue's spec as a session, waits for
// settlement to index it, and opens the API ask beside it.
func newBlockAskListsFixture(t *testing.T) blockAskListsFixture {
	t.Helper()
	handler, database := blockAskHandler(t)
	issue, block := seedBlockAsk(t, handler, "Block ask lists", "cost", blockAskListsMarkdown, blockAskListsQuestion)
	plain := createAnswerListAsk(t, handler, issue.Key, plainAskListsQuestion)
	return blockAskListsFixture{handler: handler, database: database, issue: issue.Key, block: block, plain: plain.ID}
}

// eachBlockAskListsBuild runs read once on a build that creates no math and once on one that does.
func eachBlockAskListsBuild(t *testing.T, read func(t *testing.T, creating bool)) {
	t.Helper()
	for _, creating := range []bool{false, true} {
		t.Run("creating="+strconv.FormatBool(creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			read(t, creating)
		})
	}
}

// The Inbox's subject of a block ask's thread is the first line of the ask's question, its
// block's flat text, so its tree draws `$n$` as text on every build, as an ordinary build draws
// it; the subject of an API ask's thread is authored, and its `$x$` is a formula on a build that
// creates math.
func TestTheInboxSubjectOfABlockAsksThreadDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	fixture := newBlockAskListsFixture(t)
	for _, answer := range []struct {
		id   string
		body map[string]any
	}{
		{fixture.block, map[string]any{"selected": []string{"Wait"}}},
		{fixture.plain, map[string]any{"text": "Yes."}},
	} {
		if response := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+answer.id+"/answer", answer.body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("alice's answer of %s: status=%d body=%s", answer.id, response.Code, response.Body.String())
		}
		sessionComment(t, fixture.handler, "/api/v1/issues/"+fixture.issue+"/comments", map[string]any{"body": "Noted.", "ask_id": answer.id})
	}
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		page := decodeBody[displaymodel.MyRepliesResponse](t, treesRequest(t, fixture.handler, "/api/v1/me/replies", true))
		block := replyRow(t, page, fixture.block)
		if block.Subject != blockAskListsQuestion {
			t.Fatalf("the block ask's subject is %q, want %q", block.Subject, blockAskListsQuestion)
		}
		requireFlatTree(t, "the block ask's subject tree", json.RawMessage(block.SubjectTree), block.Subject)
		plain := replyRow(t, page, fixture.plain)
		if plain.Subject != plainAskListsQuestion {
			t.Fatalf("the API ask's subject is %q, want %q", plain.Subject, plainAskListsQuestion)
		}
		requireDollarTree(t, json.RawMessage(plain.SubjectTree), creating)
	})
}

// A candidate of an ambiguous ask prefix carries the first line of its question: a block ask's is
// its block's flat text, drawn with `$n$` as text on every build, and an authored ask's `$x$` is a
// formula on a build that creates math.
func TestAnAmbiguousAskPrefixDrawsABlockAsksFirstLineWithItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	fixture := newBlockAskListsFixture(t)
	prefix := fixture.block[:8]
	sibling := prefix + "-0000-4000-8000-000000000001"
	seedAsk(t, fixture.database, fixture.issue, sibling, plainAskListsQuestion)
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		candidates := ambiguousCandidates(t, fixture.handler, "/api/v1/asks/"+prefix, false, true)
		for _, candidate := range candidates {
			switch candidate.ID {
			case fixture.block:
				if candidate.FirstLine != blockAskListsQuestion {
					t.Fatalf("the block ask's first line is %q, want %q", candidate.FirstLine, blockAskListsQuestion)
				}
				requireFlatTree(t, "the block ask's first line tree", json.RawMessage(candidate.FirstLineTree), candidate.FirstLine)
			case sibling:
				requireDollarTree(t, json.RawMessage(candidate.FirstLineTree), creating)
			default:
				t.Fatalf("candidate %+v, want %s or %s", candidate, fixture.block, sibling)
			}
		}
	})
}

// snippetText is the snippet a search answer's HTML snippet was marked from (markSnippet), its
// matches between the first sentinel pair, which a text that holds no private-use character is
// read with.
func snippetText(marked string) string {
	return html.UnescapeString(strings.NewReplacer("<mark>", markStart, "</mark>", markEnd).Replace(marked))
}

// A search hit of a block ask cuts its snippet from the ask's flat text, its question and options
// with their escapes gone, so its tree draws `$n$` as text on every build, as an ordinary build
// draws it; an API ask's `$x$` is a formula in its snippet on a build that creates math.
func TestASearchHitOfABlockAskDrawsItsSnippetsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	fixture := newBlockAskListsFixture(t)
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		response := decodeBody[displaymodel.SearchResponse](t, treesRequest(t, fixture.handler, "/api/v1/search?q=cost", true))
		seen := map[string]bool{}
		for _, result := range response.Results {
			if result.Kind != "ask" {
				continue
			}
			seen[result.ID] = true
			switch result.ID {
			case fixture.block:
				snippet := snippetText(result.Snippet)
				if !strings.Contains(snippet, "$n$") {
					t.Fatalf("the block ask's snippet %q holds no $n$", snippet)
				}
				want := pmdoc.DisplaySnippetJSON(snippet, markStart, markEnd, pmdoc.DisplayLatest, pmdoc.DisplayFlatTextGrammar())
				if got := sameShape(t, json.RawMessage(result.SnippetTree)); !bytes.Equal(got, sameShape(t, want)) {
					t.Fatalf("the block ask's snippet tree is\n\t%s\nwant the base grammar's tree of %q\n\t%s", got, snippet, want)
				}
			case fixture.plain:
				requireDollarTree(t, json.RawMessage(result.SnippetTree), creating)
			}
		}
		if !seen[fixture.block] || !seen[fixture.plain] {
			t.Fatalf("the search for cost found the asks %v, want %s and %s", seen, fixture.block, fixture.plain)
		}
	})
}

// A block ask's text is read in the base grammar on every build, which can draw no formula across
// the bounded window ts_headline reads, so its snippet is set back into that window, as an
// ordinary build sets it, where an authored ask's text holding a dollar is set back into the
// whole text on a build that creates math.
func TestASearchHitOfABlockAskSetsItsSnippetBackIntoTheBoundedWindow(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	database := storetest.Open(t)
	source := "Cost $n$ now? " + strings.Repeat("a ", 3000) + "Pay $n$"
	window := source[1500:5500]
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		statement := `select ` + searchSnippetSourceSQL() + `
from (select $1::text as text, null::integer as stamp, $3::boolean as block_ask) txt
cross join (select $2::text as text) src
cross join (select 'ask'::text as kind) r`
		for _, row := range []struct {
			name         string
			block, whole bool
		}{
			{"block ask", true, false},
			{"authored ask", false, creating},
		} {
			var got string
			if err := database.Pool.QueryRow(context.Background(), statement, source, window, row.block).Scan(&got); err != nil {
				t.Fatal(err)
			}
			want := window
			if row.whole {
				want = source
			}
			if got != want {
				t.Errorf("the %s's snippet source has %d bytes, want %d (whole: %t)", row.name, len(got), len(want), row.whole)
			}
		}
	})
}

// A Define of a decision block's words shows its options as the card draws them, from the
// block's flat text: `Spend $n$ today.` keeps its dollars on every build, so the words a math
// grammar would draw of it, "Spend n today.", are no words of the block's and get no side
// question, while the words as written do.
func TestADefineShowsADecisionBlocksOptionsWithTheirDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	rig := newRewriteRig(t, []string{"btw", "steer"})
	id := rig.uploadBlock(rewriteDocument(`Spend \$n\$ today.`))
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		for _, row := range []struct {
			words string
			asked bool
		}{
			{"Spend $n$ today.", true},
			{"Spend n today.", false},
		} {
			if _, asked := rig.defineAsks(map[string]any{"ask_id": id, "words": []string{row.words}}); asked != row.asked {
				t.Errorf("a Define of %q sent a side question: %t, want %t", row.words, asked, row.asked)
			}
		}
	})
}

// Where the record of a decision block keeps its ask row's question, the version it reads giving
// none, a Define shows that question, read as the record reads it back (pmdoc.FlatTextRead,
// reviewer's blockQuestion), the block's options and the original wording a rewrite left as the
// block's flat text they are: in the base grammar on every build.
func TestADefineShowsADecisionBlocksRowWordingWithItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	askID := "00000000-0000-4000-8000-000000000001"
	where := defineSubject{
		subject:  reviewer.Subject{Text: reviewer.Text{Kind: reviewer.KindDecisionBlock}},
		askID:    &askID,
		original: &model.TextWording{Body: "Was $n$ dear?"},
	}
	record := reviewer.Record{Text: reviewer.Text{
		Kind: reviewer.KindDecisionBlock, Body: blockAskListsQuestion, BodyRead: pmdoc.FlatTextRead(),
		Options: []model.AskOption{{Label: "Pay $n$", Description: "Spend $n$ today."}},
	}}
	const kept = "Cost $n$ now? Pay $n$ Spend $n$ today. Was $n$ dear?"
	eachBlockAskListsBuild(t, func(t *testing.T, creating bool) {
		got, err := (&server{}).definedText(context.Background(), where, record, model.Actor{Kind: "user", ID: "alice"})
		if err != nil {
			t.Fatalf("definedText: %v", err)
		}
		if want := kept + " " + kept; got != want {
			t.Fatalf("the decision block's own text is %q, want each part kept and shown as %q", got, want)
		}
	})
}
