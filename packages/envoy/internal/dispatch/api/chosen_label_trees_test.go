package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The labels of one ask's options, each holding markdown of its own, so a tree read from one
// label is never the tree of another and a list in the wrong order fails.
const (
	chosenBrass  = "The **brass** sextant"
	chosenCopper = "The `copper` astrolabe"
	chosenBronze = "The *bronze* quadrant"
	// renamedBronze is what the ask's third option is called once the answer that chose
	// chosenBronze has been replaced: that earlier answer names an option the ask no longer
	// holds.
	renamedBronze = "The ~~bronze~~ iron quadrant"
)

// chosenLabelAsk is an ask answered twice: first with chosenBronze, then with chosenBrass and
// chosenCopper, after which its bronze option is renamed. It answers the issue's key and the
// ask's id.
func chosenLabelAsk(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CHSN", "Navigation instruments", "# Spec\n\nThe plan.\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which navigation instrument takes the altitude?",
		"multiple": true,
		"options": []map[string]string{
			{"label": chosenBrass}, {"label": chosenCopper}, {"label": chosenBronze},
		},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := decodeBody[model.Ask](t, created).ID
	first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{chosenBronze}})
	answerSearchAsk(t, handler, askID, map[string]any{
		"selected":           []string{chosenBrass, chosenCopper},
		"text":               "Both, **checked** against each other.",
		"expected_answer_at": timestampValue(first.At),
	})
	// An answered ask cannot be reworded through the API, while a document's ask block can
	// change under its answers; the row is renamed in place to stand for that.
	if _, err := database.Pool.Exec(context.Background(),
		`update asks set options = jsonb_set(options, '{2,label}', to_jsonb($2::text)) where id = $1`,
		askID, renamedBronze,
	); err != nil {
		t.Fatalf("rename the bronze option: %v", err)
	}
	return handler, issue.Key, askID
}

// Every read that answers a chosen option's label to the dashboard answers, beside the answer's
// `selected`, a `selected_trees` list holding the tree of the label at the same index: the
// tree pmdoc.ReadForDisplay makes of exactly that label, present under `Dispatch-Trees: 1` and
// absent without it. The reads are the caller's answer history (the Answers page), one ask with
// its thread of answers (an ask card's earlier answers, one of which chose an option the ask no
// longer holds), an issue's ask list, and a search hit's ask (the palette's `Chose …` line). The
// route table's own 200 schema declares each list where the answer carries it.
func TestEveryReadOfAnAnswerCarriesTheTreeOfEachLabelItChose(t *testing.T) {
	t.Parallel()
	handler, issueKey, askID := chosenLabelAsk(t)
	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)

	for _, test := range []struct{ name, pattern, target, answer string }{
		// Newest first: the second answer, then the first.
		{"the caller's answer history, the current answer", "/api/v1/me/answers", "/api/v1/me/answers",
			"rows.0.answer"},
		{"the caller's answer history, an answer that chose a renamed option", "/api/v1/me/answers",
			"/api/v1/me/answers", "rows.1.answer"},
		// Oldest first: the earlier answer, whose option the ask no longer holds, then the current.
		{"one ask's earlier answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "answers.0"},
		{"one ask's current answer in its thread", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "answers.1"},
		{"one ask's own answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.answer"},
		{"the issue's ask list", "/api/v1/issues/{key}/asks", "/api/v1/issues/" + issueKey + "/asks",
			"0.answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireChosenLabelTrees(t, handler, test.target, test.answer)
			requireTreeInAnswerSchema(t, document, test.pattern, test.answer+".selected_trees.0")
		})
	}

	t.Run("a search hit's ask", func(t *testing.T) {
		target := "/api/v1/search?q=" + "altitude&limit=50"
		hits := rawSearchResults(t, treesRequest(t, handler, target, false))
		at := -1
		for index, hit := range hits {
			if rawString(t, hit["kind"]) == "ask" && rawString(t, hit["id"]) == askID {
				at = index
			}
		}
		if at < 0 {
			t.Fatalf("GET %s answered no hit of ask %s: %v", target, askID, hits)
		}
		requireChosenLabelTrees(t, handler, target, "results."+strconv.Itoa(at)+".ask.answer")
		requireTreeInAnswerSchema(t, document, "/api/v1/search", "results.0.ask.answer.selected_trees.0")
	})
}

// requireChosenLabelTrees states that the answer standing at answerPath of target's body carries,
// under the header and only there, the tree of each label it chose at that label's own index,
// and no tree beyond its labels. The labels are read from the answer itself.
func requireChosenLabelTrees(t *testing.T, handler http.Handler, target, answerPath string) {
	t.Helper()
	raw, held := valueAt(t, treesRequest(t, handler, target, false), answerPath+".selected")
	if !held {
		t.Fatalf("GET %s carries no %s.selected", target, answerPath)
	}
	var labels []string
	if err := json.Unmarshal(raw, &labels); err != nil || len(labels) == 0 {
		t.Fatalf("GET %s: %s.selected is %s, want the labels the answer chose", target, answerPath, raw)
	}
	for index := range labels {
		at := strconv.Itoa(index)
		requireDisplayTree(t, handler, target, answerPath+".selected."+at, answerPath+".selected_trees."+at)
	}
	trees, _ := valueAt(t, treesRequest(t, handler, target, true), answerPath+".selected_trees")
	var list []json.RawMessage
	if err := json.Unmarshal(trees, &list); err != nil || len(list) != len(labels) {
		t.Errorf("GET %s: %s.selected_trees is %s, want one tree for each of %q", target, answerPath, trees, labels)
	}
}

// An ask.answered event that replaced an answer carries the tree of each label the replaced
// answer chose in its trees map, under `payload.previous_answer.selected.<n>`: the Activity tab's
// `was:` line draws them, and one of them names an option the ask no longer holds, so no option
// in the payload stands for it. The REST log carries them under the header alone, and a live
// frame's own reading of the same payload answers the same keys.
func TestAReplacedAnswersEventCarriesTheTreeOfEachLabelItChose(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CHEV", "Navigation instruments", "# Spec\n\nThe plan.\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which navigation instrument takes the altitude?",
		"multiple": true,
		"options":  []map[string]string{{"label": chosenBrass}, {"label": chosenCopper}, {"label": chosenBronze}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := decodeBody[model.Ask](t, created).ID
	first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{chosenBronze, chosenCopper}})
	answerSearchAsk(t, handler, askID, map[string]any{
		"selected": []string{chosenBrass}, "expected_answer_at": timestampValue(first.At),
	})
	if _, err := database.Pool.Exec(context.Background(),
		`update asks set options = jsonb_set(options, '{2,label}', to_jsonb($2::text)) where id = $1`,
		askID, renamedBronze,
	); err != nil {
		t.Fatalf("rename the bronze option: %v", err)
	}
	want := map[string]json.RawMessage{
		"payload.previous_answer.selected.0": pmdoc.DisplayJSON(chosenBronze, pmdoc.DisplayLatest),
		"payload.previous_answer.selected.1": pmdoc.DisplayJSON(chosenCopper, pmdoc.DisplayLatest),
	}

	target := "/api/v1/issues/" + issue.Key + "/events"
	if bare := treesRequest(t, handler, target, false); strings.Contains(bare.Body.String(), `"trees"`) {
		t.Errorf("GET %s without the header carries trees: %s", target, bare.Body.String())
	}
	var events []model.Event
	if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	replaced := 0
	for _, event := range events {
		var payload struct {
			PreviousAnswer *model.AskAnswer `json:"previous_answer"`
		}
		if event.Type != "ask.answered" || json.Unmarshal(eventPayloadJSON(event), &payload) != nil ||
			payload.PreviousAnswer == nil {
			continue
		}
		replaced++
		requireChosenLabelEventTrees(t, "the event log", event.Trees, want)
		// The live frame reads the payload afresh, so it is handed the event without the map the
		// log's read filled: the two share that map, and a reading that answered nothing would
		// otherwise pass on the log's trees.
		live := event
		live.Trees = nil
		liveTrees, err := eventDisplayTrees(live, served.liveEventTrees(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		requireChosenLabelEventTrees(t, "a live frame", liveTrees, want)
	}
	if replaced != 1 {
		t.Fatalf("the event log carried %d ask.answered events that replaced an answer, want 1", replaced)
	}
}

// requireChosenLabelEventTrees states that trees holds want's tree under each of want's keys, and
// no tree of a label beyond them: the current answer's labels are drawn from their options.
func requireChosenLabelEventTrees(t *testing.T, what string, trees, want map[string]json.RawMessage) {
	t.Helper()
	for path, tree := range want {
		if !bytes.Equal(trees[path], tree) {
			t.Errorf("%s: trees[%s] = %s, want %s", what, path, trees[path], tree)
		}
	}
	for path := range trees {
		if _, wanted := want[path]; !wanted && strings.Contains(path, ".selected.") {
			t.Errorf("%s: trees[%s] is the tree of a label no draw reads from the payload", what, path)
		}
	}
}

func TestChosenLabelsKeepTheirGrammarAndNeverPairAcrossSlots(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	corpus, _ := apiMathReadingCorpus(t)
	selected := []string{"$u", "v$", strings.TrimSuffix(corpus, "\n")}
	for _, creating := range []bool{false, true} {
		func() {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			handler, _ := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "SLOTS", "Independent labels", "The spec.")
			options := make([]map[string]string, len(selected))
			for index, label := range selected {
				options[index] = map[string]string{"label": label}
			}
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Which formulas?", "multiple": true, "options": options}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create ask: %d %s", created.Code, created.Body)
			}
			askID := decodeBody[model.Ask](t, created).ID
			answerSearchAsk(t, handler, askID, map[string]any{"selected": selected})
			target := "/api/v1/asks/" + askID
			bare := treesRequest(t, handler, target, false)
			if _, held := valueAt(t, bare, "ask.answer.selected_trees"); held {
				t.Fatal("a read without Dispatch-Trees carries selected trees")
			}
			read := treesRequest(t, handler, target, true)
			for index, label := range selected {
				raw, held := valueAt(t, read, "ask.answer.selected_trees."+strconv.Itoa(index))
				if !held {
					t.Fatalf("no tree for chosen slot %d: %s", index, read.Body)
				}
				want := 0
				if creating && index == 2 {
					want = 4
				}
				if got := len(mathCutTreeSources(t, displaymodel.DisplayTree(raw))); got != want {
					t.Fatalf("creating=%t slot %d draws %d formulas, want %d: %s", creating, index, got, want, raw)
				}
				if index < 2 {
					var tree footnotedTreeNode
					if err := json.Unmarshal(raw, &tree); err != nil || len(tree.Content) != 1 ||
						len(tree.Content[0].Content) != 1 || tree.Content[0].Content[0].Text != label {
						t.Fatalf("ordinary chosen slot %d changed its characters: %s", index, raw)
					}
				}
			}
		}()
	}
}

// requireRowTree states that the tree at path of read is the row's text drawn as the characters it
// holds (requireFlatTree).
func requireRowTree(t *testing.T, read *httptest.ResponseRecorder, path, text string) {
	t.Helper()
	tree, _ := valueAt(t, read, path)
	requireFlatTree(t, path, tree, text)
}

// requireFlatTree states that tree, the tree what names, is text drawn as the characters it holds,
// each dollar drawing as itself. The tree it compares with is read in the base grammar on every
// build, never in this build's, so a build that creates math and reads `$n$` as a formula fails
// it.
func requireFlatTree(t *testing.T, what string, tree json.RawMessage, text string) {
	t.Helper()
	want := builtDisplayTree(pmdoc.TextSum(text), text, pmdoc.DisplayLatest, pmdoc.DisplayFlatTextGrammar())
	if tree == nil || !jsonEqual(t, tree, string(want)) || len(mathCutTreeSources(t, displaymodel.DisplayTree(tree))) != 0 {
		t.Fatalf("%s drew %s, want the plain text %q", what, tree, text)
	}
}

// requireFormulaTree states that the tree at path of read holds one formula, whose source is
// source.
func requireFormulaTree(t *testing.T, read *httptest.ResponseRecorder, path, source string) {
	t.Helper()
	tree, _ := valueAt(t, read, path)
	requireFormula(t, path, tree, source)
}

// requireFormula states that tree, the tree what names, holds one formula, whose source is
// source.
func requireFormula(t *testing.T, what string, tree json.RawMessage, source string) {
	t.Helper()
	if tree == nil {
		t.Fatalf("%s drew no tree, want the formula %q", what, source)
	}
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(sources) != 1 || sources[0] != source {
		t.Fatalf("%s drew %s, want the formula %q", what, tree, source)
	}
}

// Two options share one flat label, one whose label holds a formula and one whose label holds
// none. An answer naming that label snapshots the first of the two in document order: the formula,
// or the plain label with no math grammar. After the lines trade places a new answer snapshots the
// other one, while the earlier answer keeps what it stored, on every read that carries it. The ask
// is answered, so settlement writes its decided wording back over the trade, and the documents
// settle only when the test asks, so the answer and the reads land before that. Until then the
// document's options are no longer the row's and each option draws its row's flat label, the
// formula option's too; once settlement has written the decided wording back, the formula option
// draws its formula again.
func TestADuplicateLabelSnapshotsItsFirstOptionInDocumentOrder(t *testing.T) {
	// Not parallel: seedMathBlockAskSettlingOnRequest and CreateStagedForTest change the
	// process-wide creation policy.
	handler, documents := blockAskHandlerSettlingOnRequest(t)
	const formulaLine, plainLine = "- Pick $x$ now: Formula", "- Pick x now: Plain"
	ask := func(first, second string) string {
		return ":::ask{#price urgency=\"med\"}\nWhich price?\n\n" + first + "\n" + second + "\n:::\n"
	}
	issueKey, artifactID, askID := seedMathBlockAskSettlingOnRequest(t, handler, documents, "Duplicate labels", "price", ask(formulaLine, plainLine), "Which price?")
	first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pick x now"}})
	func() {
		defer pmdoc.CreateStagedForTest()()
		agentUploadAs(t, handler, issueKey, "spec.md", ask(plainLine, formulaLine), nil)
	}()
	answerSearchAsk(t, handler, askID, map[string]any{
		"selected": []string{"Pick x now"}, "expected_answer_at": timestampValue(first.At),
	})
	askTarget := "/api/v1/asks/" + askID
	read := treesRequest(t, handler, askTarget, true)
	requireRowTree(t, read, "ask.options.0.label_tree", "Pick x now")
	requireRowTree(t, read, "ask.options.1.label_tree", "Pick x now")
	requireRowTree(t, read, "ask.answer.selected_trees.0", "Pick x now")
	requireFormulaTree(t, read, "answers.0.selected_trees.0", "x")
	answers := treesRequest(t, handler, "/api/v1/me/answers", true)
	requireRowTree(t, answers, "rows.0.answer.selected_trees.0", "Pick x now")
	requireFormulaTree(t, answers, "rows.1.answer.selected_trees.0", "x")
	requireRowTree(t, treesRequest(t, handler, "/api/v1/issues/"+issueKey+"/asks", true), "0.answer.selected_trees.0", "Pick x now")
	search := treesRequest(t, handler, "/api/v1/search?q=price&limit=50", true)
	found := false
	for index, hit := range rawSearchResults(t, search) {
		if rawString(t, hit["kind"]) == "ask" && rawString(t, hit["id"]) == askID {
			found = true
			requireRowTree(t, search, "results."+strconv.Itoa(index)+".ask.answer.selected_trees.0", "Pick x now")
		}
	}
	if !found {
		t.Fatal("the native ask was absent from search")
	}
	bare := treesRequest(t, handler, askTarget, false)
	if strings.Contains(bare.Body.String(), `"selected_trees"`) || strings.Contains(bare.Body.String(), `"math_inline"`) {
		t.Fatalf("a header-off ask read exposed label renderings: %s", bare.Body)
	}
	documents.SettleNow(artifactID)
	testwait.Until(t, "settlement to write the answered ask's decided wording back", func() (string, bool) {
		markdown := documentMarkdown(t, handler, artifactID)
		return markdown, strings.Contains(markdown, formulaLine+"\n"+plainLine)
	})
	settled := treesRequest(t, handler, askTarget, true)
	requireFormulaTree(t, settled, "ask.options.0.label_tree", "x")
	requireRowTree(t, settled, "ask.options.1.label_tree", "Pick x now")
}

// A block ask whose options hold no formula draws its options, the labels its answer chose and its
// earlier answers as the row's plain label and description, not the marks and links of the
// document's option line. That holds on a build that creates math too, which writes every line in
// the math grammar, and a label whose escaped dollars hold no formula is stored as the plain label
// with no math grammar, so its dollars stay text.
func TestBaseNativeLabelsDrawAsTheirRowsDo(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			handler, _ := blockAskHandler(t)
			_, askID := seedBlockAsk(t, handler, "Base native labels", "plain",
				":::ask{#plain urgency=\"med\"}\nWhich label?\n\n"+
					"- **Pick** [now](https://price.test/base): A **bold** reason\n"+
					"- Cost \\$n\\$ now\n:::\n",
				"Which label?")
			first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pick now"}})
			answerSearchAsk(t, handler, askID, map[string]any{
				"selected": []string{"Cost $n$ now"}, "expected_answer_at": timestampValue(first.At),
			})
			read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
			requireRowTree(t, read, "ask.options.0.label_tree", "Pick now")
			requireRowTree(t, read, "ask.options.0.description_tree", "A bold reason")
			requireRowTree(t, read, "answers.0.selected_trees.0", "Pick now")
			requireRowTree(t, read, "ask.options.1.label_tree", "Cost $n$ now")
			requireRowTree(t, read, "ask.answer.selected_trees.0", "Cost $n$ now")
		})
	}
}

// An option whose label and description hold escaped dollars and no formula draws each as the
// characters it holds on either build, in a block that holds no formula and in one where the next
// option's label holds one: its row's flat text, which a build that creates math would read as a
// formula in its input grammar.
func TestAnOptionsEscapedDollarsDrawAsTheirCharacters(t *testing.T) {
	// Not parallel: seedMathBlockAsk and CreateStagedForTest change the process-wide creation policy.
	const costLine = "- Cost \\$n\\$ now: Pays \\$m\\$\n"
	eachBuild(t, func(t *testing.T, creating bool) {
		aloneHandler, _ := blockAskHandler(t)
		_, alone := seedBlockAsk(t, aloneHandler, "Escaped dollars alone", "cost",
			":::ask{#cost urgency=\"med\"}\nWhich cost?\n\n"+costLine+"- Wait\n:::\n", "Which cost?")
		besideHandler, _ := blockAskHandler(t)
		_, beside := seedMathBlockAsk(t, besideHandler, "Escaped dollars beside a formula", "cost",
			":::ask{#cost urgency=\"med\"}\nWhich cost?\n\n"+costLine+"- Pick $x^2$ now\n:::\n", "Which cost?")
		besideRead := treesRequest(t, besideHandler, "/api/v1/asks/"+beside, true)
		for _, read := range []*httptest.ResponseRecorder{treesRequest(t, aloneHandler, "/api/v1/asks/"+alone, true), besideRead} {
			requireRowTree(t, read, "ask.options.0.label_tree", "Cost $n$ now")
			requireRowTree(t, read, "ask.options.0.description_tree", "Pays $m$")
		}
		requireFormulaTree(t, besideRead, "ask.options.1.label_tree", "x^2")
	})
}

func TestChosenLabelSourcesAtACutCannotReadALaterAnswersRendering(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	world, takeCut := newAsOfThreadWorld(t, "LABELCUT")
	var askID string
	var first model.AskAnswer
	func() {
		defer pmdoc.CreateStagedForTest()()
		created := asOfSessionWrite(t, world.handler, http.MethodPost, "/api/v1/issues/"+world.issue+"/asks",
			map[string]any{"question": "Which formula?", "options": []map[string]string{{"label": "$x$"}, {"label": "$y$"}}})
		askID = decodeBody[model.Ask](t, created).ID
		first = answerSearchAsk(t, world.handler, askID, map[string]any{"selected": []string{"$x$"}})
	}()
	cut := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, cut.Time())
	answerSearchAsk(t, world.handler, askID, map[string]any{
		"selected": []string{"$y$"}, "expected_answer_at": timestampValue(first.At),
	})
	world.settle(t)
	target := "/api/v1/asks/" + askID
	earlier, _ := valueAt(t, treesRequest(t, world.handler, withAsOf(t, target, cut), true), "ask.answer.selected_trees.0")
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(earlier)); len(sources) != 1 || sources[0] != "x" {
		t.Fatalf("the cut did not retain its answer's creating-grammar label: %s", earlier)
	}
	current, _ := valueAt(t, treesRequest(t, world.handler, target, true), "ask.answer.selected_trees.0")
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(current)); len(sources) != 0 || !strings.Contains(string(current), "$y$") {
		t.Fatalf("the present answer borrowed the earlier rendering: %s", current)
	}
	var events []model.Event
	eventTarget := withAsOf(t, "/api/v1/issues/"+world.issue+"/events", cut)
	if err := json.Unmarshal(treesRequest(t, world.handler, eventTarget, true).Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != "ask.answered" {
			continue
		}
		found = true
		tree := event.Trees["payload.options.0.label"]
		if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(sources) != 1 || sources[0] != "x" {
			t.Fatalf("the event at the cut borrowed a later answer's rendering: %s", tree)
		}
	}
	if !found {
		t.Fatal("the event log at the cut carries no answer")
	}
}

func TestNativeOptionTreesAtACutReadTheDocumentsVersionThen(t *testing.T) {
	// Not parallel: CreateStagedForTest seeds native formulas on a read-only build.
	handler, database := blockAskHandler(t)
	const before = ":::ask{#price urgency=\"med\"}\nWhich price?\n\n" +
		"- [Pay $x$](https://price.test/before)\n:::\n"
	var issueKey, askID string
	func() {
		defer pmdoc.CreateStagedForTest()()
		issue, id := seedBlockAsk(t, handler, "Native options at a cut", "price", before, "Which price?")
		issueKey, askID = issue.Key, id
	}()
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	func() {
		defer pmdoc.CreateStagedForTest()()
		agentUploadAs(t, handler, issueKey, "spec.md",
			strings.ReplaceAll(before, "https://price.test/before", "https://price.test/after"), nil)
	}()
	target := "/api/v1/asks/" + askID
	for _, test := range []struct{ target, link string }{
		{target, "https://price.test/after"},
		{withAsOf(t, target, cut), "https://price.test/before"},
	} {
		tree, _ := valueAt(t, treesRequest(t, handler, test.target, true), "ask.options.0.label_tree")
		if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(sources) != 1 || sources[0] != "x" ||
			!strings.Contains(string(tree), test.link) {
			t.Fatalf("%s did not read its own version's native label: %s", test.target, tree)
		}
	}
}

func TestChosenLabelEventsKeepNativeCurrentAndPreviousAnswerSources(t *testing.T) {
	// Not parallel: CreateStagedForTest seeds native formulas.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const before = ":::ask{#price urgency=\"med\"}\nWhich price?\n\n- **Pay** [$x$](https://price.test/first)\n- Wait\n:::\n"
	var issueKey, askID string
	func() {
		defer pmdoc.CreateStagedForTest()()
		issue, id := seedBlockAsk(t, handler, "Event label sources", "price", before, "Which price?")
		issueKey, askID = issue.Key, id
	}()
	first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pay x"}})
	func() {
		defer pmdoc.CreateStagedForTest()()
		after := strings.ReplaceAll(before, "https://price.test/first", "https://price.test/second")
		after = strings.ReplaceAll(after, "**Pay**", "*Pay*")
		after = strings.ReplaceAll(after, "- *Pay* [$x$](https://price.test/second)\n- Wait", "- Wait\n- *Pay* [$x$](https://price.test/second)")
		agentUploadAs(t, handler, issueKey, "spec.md", after, nil)
	}()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Pay x"}, "expected_answer_at": timestampValue(first.At),
	}, "alice")
	request.Header.Set(displayTreesHeader, "1")
	written := httptest.NewRecorder()
	handler.ServeHTTP(written, request)
	if written.Code != http.StatusOK {
		t.Fatalf("answer with trees: %d %s", written.Code, written.Body)
	}
	secondAsk := decodeBody[model.Ask](t, written)
	if secondAsk.Answer == nil {
		t.Fatal("the write returned no answer")
	}
	second := *secondAsk.Answer
	writeTree, _ := valueAt(t, written, "answer.selected_trees.0")
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(writeTree)); len(sources) != 1 || sources[0] != "x" ||
		!strings.Contains(string(writeTree), "https://price.test/second") {
		t.Fatalf("the write read no committed native snapshot: %s", writeTree)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ask_chosen_label_sources (ask_id, answered_at, answered_by, sources)
		select ask_id, answered_at, 'bob', jsonb_set(sources, '{0,markdown}', '"Wrong answerer"')
		from ask_chosen_label_sources where ask_id = $1 and answered_at = $2 and answered_by = 'alice'`,
		askID, second.At); err != nil {
		t.Fatalf("seed another answerer's source at the same time: %v", err)
	}
	canonical := second
	canonical.User = "ALICE"
	canonicalRead, err := served.newShapedAsk(t.Context(), model.Ask{
		ID: askID, Answer: &canonical, BlockID: secondAsk.BlockID, BlockArtifactID: secondAsk.BlockArtifactID,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if tree := canonicalRead.Answer.SelectedTrees[0]; !strings.Contains(string(tree), "https://price.test/second") {
		t.Fatalf("canonical answer identity lost its source: %s", tree)
	}
	var listed []model.Event
	if err := json.Unmarshal(treesRequest(t, handler, "/api/v1/issues/"+issueKey+"/events", true).Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, event := range listed {
		var payload askEventTexts
		if event.Type != "ask.answered" || json.Unmarshal(eventPayloadJSON(event), &payload) != nil || payload.PreviousAnswer == nil {
			continue
		}
		found++
		if payload.ID != askID || payload.Answer == nil || !payload.Answer.At.Equal(second.At) || !payload.PreviousAnswer.At.Equal(first.At) {
			t.Fatalf("the event has the wrong answer identities: %+v", payload)
		}
		// The answer can land before or after settlement writes the reordered options to the row.
		chosen := slices.IndexFunc(payload.Options, func(option model.AskOption) bool { return option.Label == "Pay x" })
		if chosen < 0 {
			t.Fatalf("the event's options hold no chosen label: %+v", payload.Options)
		}
		for _, live := range []bool{false, true} {
			trees := event.Trees
			if live {
				clean := event
				clean.Trees = nil
				encoded, err := encodeLiveEvent(clean, served.liveEventTrees(t.Context()))
				if err != nil {
					t.Fatal(err)
				}
				var decoded model.Event
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(eventPayloadJSON(decoded), eventPayloadJSON(event)) {
					t.Fatalf("live encoding changed payload bytes")
				}
				trees = decoded.Trees
			}
			for _, want := range []struct{ path, link, mark string }{
				{"payload.options." + strconv.Itoa(chosen) + ".label", "https://price.test/second", `"emphasis"`},
				{"payload.previous_answer.selected.0", "https://price.test/first", `"strong"`},
			} {
				tree := trees[want.path]
				if math := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(math) != 1 || math[0] != "x" ||
					!strings.Contains(string(tree), want.link) || !strings.Contains(string(tree), want.mark) {
					t.Errorf("live=%t %s lost its exact answer's native label: %s", live, want.path, tree)
				}
			}
		}
	}
	if found != 1 {
		t.Fatalf("found %d replacement events, want 1", found)
	}
}

func TestChosenLabelEventsKeepCreatingGrammarOnAnOrdinaryRead(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the input grammar.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "EVGRAM", "Event grammar", "The spec.")
	var askID string
	func() {
		defer pmdoc.CreateStagedForTest()()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which formula?", "options": []map[string]string{{"label": "**Pay** [$x$](https://price.test/creating)"}},
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create ask: %d %s", created.Code, created.Body)
		}
		askID = decodeBody[model.Ask](t, created).ID
		answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"**Pay** [$x$](https://price.test/creating)"}})
	}()
	var events []model.Event
	if err := json.Unmarshal(treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/events", true).Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != "ask.answered" {
			continue
		}
		found = true
		live := event
		live.Trees = nil
		liveTrees, err := eventDisplayTrees(live, served.liveEventTrees(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		for _, tree := range []json.RawMessage{event.Trees["payload.options.0.label"], liveTrees["payload.options.0.label"]} {
			if math := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(math) != 1 || math[0] != "x" ||
				!strings.Contains(string(tree), `"strong"`) || !strings.Contains(string(tree), "https://price.test/creating") {
				t.Fatalf("ordinary event read changed the captured grammar: %s", tree)
			}
		}
	}
	if !found {
		t.Fatal("no answered event")
	}
}

// A store that cannot answer the read of an answer's stored label renderings, a read main does not
// make, fails nothing: every read that would draw the answer's labels from them - a label holding a
// `$`, whose snapshot may read math (labelsMayReadMath), and a block ask's - draws each label as
// its own text, as main does, and the events pages that drew so go out with no validator of the
// feed's own, kept by no one (a route that tags its answers, tagAnswers, tags such a page with the
// hash of its bytes alone); a write's response and the live relay draw the same; search keeps each
// block ask hit's one read; and a reply that quotes a block ask's answer part is matched in the
// part as main matches it. A stored rendering that does not match its answer fails none either
// (TestAChosenLabelSourceThatDoesNotMatchItsAnswerDrawsTheLabelsFlat).
func TestAFailedReadOfChosenLabelSourcesDrawsTheLabelsAsTheirOwnText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "SRCFAIL", "Unread source", "The spec.")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which price?", "options": []map[string]string{{"label": "Pay $x$"}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: %d %s", created.Code, created.Body)
	}
	askID := decodeBody[model.Ask](t, created).ID
	answer := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pay $x$"}})
	blockIssue, blockAsk := seedBlockAsk(t, handler, "Unread block source", "price",
		":::ask{#price urgency=\"med\"}\nWhich price now?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which price now?")
	answerSearchAsk(t, handler, blockAsk, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use it"})
	answerParts := askPartIDs(t, database, blockAsk)[refs.AskAnswerPart]
	if len(answerParts) != 1 {
		t.Fatalf("the answered block ask holds the answer parts %v, want one", answerParts)
	}
	var event model.Event
	if err := database.Pool.QueryRow(t.Context(), `select payload from events where type = 'ask.answered' and payload->>'id' = $1`, askID).Scan(&event.Payload); err != nil {
		t.Fatal(err)
	}
	event.Type = "ask.answered"
	// On this data the search draws the block ask's hit as the one read of its cut: its document
	// and its stored labels read no math, and its answer's words read alike in either grammar.
	oneRead := blockAskSnippet(t, handler, blockAsk)
	if _, err := database.Pool.Exec(t.Context(), "alter table ask_chosen_label_sources rename to unavailable_chosen_sources"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/api/v1/asks/" + askID, "/api/v1/issues/" + issue.Key + "/asks", "/api/v1/asks/" + blockAsk,
		"/api/v1/me/answers", "/api/v1/search?q=price&limit=50",
		"/api/v1/issues/" + issue.Key + "/events", "/api/v1/issues/" + blockIssue.Key + "/events",
		"/api/v2/asks/" + askID, "/api/v2/issues/" + issue.Key + "/events",
	} {
		response := treesRequest(t, handler, target, true)
		bytesSum := sha256.Sum256(response.Body.Bytes())
		if etag := response.Header().Get("ETag"); strings.Contains(target, "/events") && etag != "" && etag != quotedTag(bytesSum[:]) {
			t.Errorf("%s drew its labels without their stored renderings and carries the feed's ETag %q, want none or its bytes' hash", target, etag)
		}
	}
	requireFlatTree(t, "the plain ask's chosen label", treeAt(t, handler, "/api/v1/asks/"+askID, "ask.answer.selected_trees.0"), "Pay $x$")
	requireFlatTree(t, "the block ask's chosen label", treeAt(t, handler, "/api/v1/asks/"+blockAsk, "ask.answer.selected_trees.0"), "Pick $n$")
	if snippet := blockAskSnippet(t, handler, blockAsk); !jsonEqual(t, snippet, string(oneRead)) {
		t.Errorf("the search drew the block ask's snippet %s, want the one read of its cut, %s, which it drew before the failure", snippet, oneRead)
	}
	if _, err := served.newShapedAsk(t.Context(), model.Ask{ID: askID, Answer: &answer}, true); err != nil {
		t.Errorf("a write's response failed on a read main does not make: %v", err)
	}
	if _, err := encodeLiveEvent(event, served.liveEventTrees(t.Context())); err != nil {
		t.Errorf("the live relay failed on a read main does not make: %v", err)
	}
	quoted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+blockIssue.Key+"/comments", map[string]any{
		"body": "On the answer.", "ask_id": blockAsk, "reply_to_block": answerParts[0], "quote": "Use it",
	}, "alice")
	if quoted.Code != http.StatusCreated {
		t.Errorf("a reply quoting the answer part failed on a read main does not make: status=%d body=%s", quoted.Code, quoted.Body.String())
	}
}

// blockAskSnippet is the snippet tree the search for "price" draws for the hit of the block ask
// askID, failing where the search holds no such hit or draws it no tree.
func blockAskSnippet(t *testing.T, handler http.Handler, askID string) json.RawMessage {
	t.Helper()
	type searchHit struct {
		ID          string          `json:"id"`
		SnippetTree json.RawMessage `json:"snippet_tree"`
	}
	hits := decodeBody[struct {
		Results []searchHit `json:"results"`
	}](t, treesRequest(t, handler, "/api/v1/search?q=price&limit=50", true)).Results
	at := slices.IndexFunc(hits, func(hit searchHit) bool { return hit.ID == askID })
	if at < 0 || len(hits[at].SnippetTree) == 0 {
		t.Fatalf("the search's hits %+v hold no snippet tree of the block ask %s", hits, askID)
	}
	return hits[at].SnippetTree
}

type failingNativeLabelDocs struct {
	docs.API
}

func (f failingNativeLabelDocs) AskRenderings(context.Context, string, []string) (map[string]docs.AskBlockRendering, error) {
	return nil, fmt.Errorf("extract native labels: %w", pmdoc.ErrPanic)
}

// A read of a block ask whose document's extraction fails - here a panic of the native read, of a
// document whose stamp reads math, so every build reads it - draws the ask's texts from its row
// rather than failing the read, as a server that reads no document for them does, and the failure
// is logged with the document's id (drawsFromRows).
func TestANativeExtractionFailureDrawsTheAsksRowTexts(t *testing.T) {
	// Not parallel: captureDebugLog swaps the default logger, and seedMathBlockAsk changes the
	// process-wide creation policy.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue, askID := seedMathBlockAsk(t, handler, "Unread native source", "price",
		":::ask{#price urgency=\"med\"}\nWhich price?\n\n- **Pay**\n:::\n", "Which price?")
	logged := captureDebugLog(t)
	served.deps.Docs = failingNativeLabelDocs{API: served.deps.Docs}
	read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
	requireRowTree(t, read, "ask.question_tree", "Which price?")
	requireRowTree(t, read, "ask.options.0.label_tree", "Pay")
	if line := logged.Lines("read a document's block asks failed"); !strings.Contains(line, "artifact="+issue.PrimaryArtifactID) {
		t.Fatalf("logged %q for the failed native read, want a line naming artifact %s; the log:\n%s", line, issue.PrimaryArtifactID, logged.String())
	}
}

// mathOptionAsk is transportAsk with a formula in its first option, so a read that drew that
// option from anything but the row would draw the formula, and escaped dollars in its second,
// whose flat label a build that creates math would read as a formula.
const mathOptionAsk = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n\n" +
	"- REST $r$: Matches the platform\n- gRPC \\$g\\$: Adds streaming\n:::\n"

// seedMathBlockAsk is seedBlockAsk on a build that creates math, so the block's formula is a math
// node in the stored document; the reads that follow run on the build the caller sets.
func seedMathBlockAsk(t *testing.T, handler http.Handler, title, blockID, markdown, question string) (struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}, string) {
	t.Helper()
	defer pmdoc.CreateStagedForTest()()
	return seedBlockAsk(t, handler, title, blockID, markdown, question)
}

// blockAskHandlerSettlingOnRequest is blockAskHandlerWithDocuments with documents that settle
// only when the test asks (docs.Service.SettleNow), so a room edit after the seed stays unsettled,
// its ask row unchanged, for as long as the test reads.
func blockAskHandlerSettlingOnRequest(t *testing.T) (http.Handler, *docs.Service) {
	t.Helper()
	var documentService *docs.Service
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	return handler, documentService
}

// seedMathBlockAskSettlingOnRequest is seedMathBlockAsk on blockAskHandlerSettlingOnRequest's
// handler: it settles the written block itself.
func seedMathBlockAskSettlingOnRequest(t *testing.T, handler http.Handler, documents *docs.Service, title, blockID, markdown, question string) (string, string, string) {
	t.Helper()
	defer pmdoc.CreateStagedForTest()()
	issue := createInteractionIssue(t, handler, "TEST", title, "Context\n")
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	documents.SettleNow(issue.PrimaryArtifactID)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, question)
	return issue.Key, issue.PrimaryArtifactID, blockAskID(t, handler, issue.Key, blockID)
}

// roomTextEdit is a person's edit in the room of the document artifactID names: the first text
// that holds from holds to in its place.
func roomTextEdit(t *testing.T, documents *docs.Service, artifactID, from, to string) {
	t.Helper()
	peer := connectBrowserPeer(t, documents, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		var edited bool
		var walk func(node *pmdoc.Node)
		walk = func(node *pmdoc.Node) {
			if node.Type == "text" && strings.Contains(node.Text, from) && !edited {
				node.Text, edited = strings.Replace(node.Text, from, to, 1), true
			}
			for _, child := range node.Children {
				walk(child)
			}
		}
		walk(tree)
		if !edited {
			return fmt.Errorf("the document holds no text %q", from)
		}
		return nil
	})
	peer.barrier(t)
}

// An answer is checked against the ask row, as on main, so no state of the live document refuses
// it or fails a read of the ask: neither a block whose option a person renamed, or whose option's
// description a person edited, in the room before settlement writes the row, nor a block
// settlement cannot parse, nor an answered ask's block that a person removed. Each option then
// draws from its row, the new answer stores its label with no math grammar, so its escaped
// dollars draw as themselves, and the earlier answer keeps the rendering it stored when it was
// given.
func TestAnAnswerIsTakenWhateverTheDocumentHoldsOfItsBlock(t *testing.T) {
	// Not parallel: seedMathBlockAsk changes the process-wide creation policy.
	for _, state := range []struct {
		name string
		// unsettled holds settlement until the test asks, so the room's edit leaves the row as it
		// was while the test answers and reads.
		unsettled bool
		change    func(t *testing.T, handler http.Handler, documents *docs.Service, issueKey, artifactID string)
	}{
		{"option renamed in the settle window", true, func(t *testing.T, _ http.Handler, documents *docs.Service, _, artifactID string) {
			roomTextEdit(t, documents, artifactID, "gRPC", "HTTP/3")
		}},
		{"description edited in the settle window", true, func(t *testing.T, _ http.Handler, documents *docs.Service, _, artifactID string) {
			roomTextEdit(t, documents, artifactID, "Adds streaming", "Adds bidirectional streaming")
		}},
		{"unparseable block", false, func(t *testing.T, _ http.Handler, documents *docs.Service, _, artifactID string) {
			peer := connectBrowserPeer(t, documents, artifactID)
			testcleanup.Add(t, peer.close)
			peer.edit(t, func(tree *pmdoc.Node) error {
				for _, block := range tree.Children {
					if block.ID() != "decision" {
						continue
					}
					for _, list := range block.Children {
						if list.Type == "bullet_list" {
							list.Children = append(list.Children, &pmdoc.Node{Type: "list_item", Children: []*pmdoc.Node{{Type: "paragraph"}}})
							return nil
						}
					}
				}
				return fmt.Errorf("the document holds no option list in block %q", "decision")
			})
			peer.barrier(t)
		}},
		{"removed block", false, func(t *testing.T, handler http.Handler, documents *docs.Service, issueKey, artifactID string) {
			removeBlockAsABrowserDoes(t, documents, artifactID, "decision")
			settleDocument(t, handler, artifactID, issueKey, "after-answered-block-removal")
		}},
	} {
		for _, creating := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/creating=%t", state.name, creating), func(t *testing.T) {
				if creating {
					defer pmdoc.CreateStagedForTest()()
				}
				var handler http.Handler
				var documents *docs.Service
				var issueKey, artifactID, askID string
				if state.unsettled {
					handler, documents = blockAskHandlerSettlingOnRequest(t)
					issueKey, artifactID, askID = seedMathBlockAskSettlingOnRequest(t, handler, documents, "Answer beside "+state.name, "decision", mathOptionAsk, "Which transport?")
				} else {
					handler, _, documents = blockAskHandlerWithDocuments(t)
					issue, id := seedMathBlockAsk(t, handler, "Answer beside "+state.name, "decision", mathOptionAsk, "Which transport?")
					issueKey, artifactID, askID = issue.Key, issue.PrimaryArtifactID, id
				}
				first := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"REST r"}})
				state.change(t, handler, documents, issueKey, artifactID)
				answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"gRPC $g$"}, "expected_answer_at": timestampValue(first.At)})
				for _, target := range []string{"/api/v1/asks/" + askID, "/api/v2/asks/" + askID, "/api/v1/issues/" + issueKey + "/asks"} {
					if read := treesRequest(t, handler, target, true); read.Code != http.StatusOK {
						t.Fatalf("%s returned %d %s", target, read.Code, read.Body)
					}
				}
				read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
				requireRowTree(t, read, "ask.options.0.label_tree", "REST r")
				requireRowTree(t, read, "ask.options.1.label_tree", "gRPC $g$")
				requireRowTree(t, read, "ask.answer.selected_trees.0", "gRPC $g$")
				requireFormulaTree(t, read, "answers.0.selected_trees.0", "r")
			})
		}
	}
}

// An answer that stored no rendering - one given before the snapshot table, or whose row is gone -
// reads its label's own text, never the document's current option line, on either build.
func TestAnAnswerWithNoStoredRenderingReadsItsLabelsOwnText(t *testing.T) {
	// Not parallel: seedMathBlockAsk and CreateStagedForTest change the process-wide creation policy.
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			handler, database := blockAskHandler(t)
			_, askID := seedMathBlockAsk(t, handler, "Snapshot-less answer", "price",
				":::ask{#price urgency=\"med\"}\nWhich price?\n\n- [Pay $x$](https://price.test/pay) now\n- Wait\n:::\n", "Which price?")
			answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pay x now"}})
			if _, err := database.Pool.Exec(context.Background(), `delete from ask_chosen_label_sources where ask_id = $1`, askID); err != nil {
				t.Fatalf("delete the answer's stored rendering: %v", err)
			}
			requireRowTree(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.answer.selected_trees.0", "Pay x now")
		})
	}
}

// An option's label and description each draw from the document's line only where that text
// itself holds a formula, on either build: a formula in one never draws the other's marks and
// links. So an answer that chose the label `**Wait** [here](…)`, beside the description `costs $b$`,
// draws its chosen label as the plain text `Wait here`.
func TestAnOptionsLabelAndDescriptionDrawApart(t *testing.T) {
	// Not parallel: seedMathBlockAsk and CreateStagedForTest change the process-wide creation policy.
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			handler, _ := blockAskHandler(t)
			_, askID := seedMathBlockAsk(t, handler, "Label and description apart", "price",
				":::ask{#price urgency=\"med\"}\nWhich price?\n\n"+
					"- Pay $a$: A **bold** [note](https://price.test/note)\n"+
					"- **Wait** [here](https://price.test/wait): costs $b$\n:::\n",
				"Which price?")
			answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Wait here"}})
			read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
			requireFormulaTree(t, read, "ask.options.0.label_tree", "a")
			requireRowTree(t, read, "ask.options.0.description_tree", "A bold note")
			requireRowTree(t, read, "ask.options.1.label_tree", "Wait here")
			requireFormulaTree(t, read, "ask.options.1.description_tree", "b")
			chosen, _ := valueAt(t, read, "ask.answer.selected_trees.0")
			requireTree(t, "ask.answer.selected_trees.0", chosen, `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Wait here"}]}]}`)
		})
	}
}

// A plain ask's label that holds a `$` stores its rendering with the answer, and the table's row
// for that answer - the same ask, time and answerer - is the answer's own: a second write of it
// keeps the row it holds and fails nothing, so only a store error fails the answer.
func TestAChosenLabelSourcesRowTheAnswerHoldsAlreadyFailsNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "DUPROW", "Held rendering", "The spec.")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Which price?", "options": []map[string]string{{"label": "Pay $5"}, {"label": "Wait"}}}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: %d %s", created.Code, created.Body)
	}
	askID := decodeBody[model.Ask](t, created).ID
	answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pay $5"}})
	var at time.Time
	var by string
	var held []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select answered_at, answered_by, sources from ask_chosen_label_sources where ask_id = $1::uuid`, askID).Scan(&at, &by, &held); err != nil {
		t.Fatalf("read the answer's stored rendering: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), chosenLabelSourcesInsertSQL, askID, at, by, `[]`); err != nil {
		t.Fatalf("write the answer's rendering again: %v, want the held row kept and no failure", err)
	}
	var kept []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select sources from ask_chosen_label_sources where ask_id = $1::uuid`, askID).Scan(&kept); err != nil {
		t.Fatalf("read the answer's stored rendering again: %v", err)
	}
	if !bytes.Equal(kept, held) {
		t.Fatalf("the second write changed the stored rendering from %s to %s, want it kept", held, kept)
	}
}
