package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// askEventTrees is the trees of each event of the issue's log whose type is eventType and whose
// payload names the ask askID - an ask event by its id, a reply by its ask_id - each read twice:
// as the log answers it under the header, and as a live frame reads the same payload with a
// source-backed reader. Each reading is keyed by what it is. The test fails where the log holds
// no such event.
func askEventTrees(t *testing.T, handler http.Handler, served *server, issueKey, eventType, askID string) map[string]map[string]json.RawMessage {
	t.Helper()
	var events []model.Event
	if err := json.Unmarshal(treesRequest(t, handler, "/api/v1/issues/"+issueKey+"/events?limit=100", true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	readings := map[string]map[string]json.RawMessage{}
	for _, event := range events {
		var names struct {
			ID    string `json:"id"`
			AskID string `json:"ask_id"`
		}
		if event.Type != eventType || json.Unmarshal(eventPayloadJSON(event), &names) != nil ||
			(names.ID != askID && names.AskID != askID) {
			continue
		}
		// The live frame reads the payload afresh, so it is handed the event without the map the
		// log's read filled.
		live := event
		live.Trees = nil
		trees, err := eventDisplayTrees(live, served.liveEventTrees(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		readings[fmt.Sprintf("the log's %s event %d", eventType, event.ID)] = event.Trees
		readings[fmt.Sprintf("a live frame of %s event %d", eventType, event.ID)] = trees
	}
	if len(readings) == 0 {
		t.Fatalf("the log of %s holds no %s event of ask %s", issueKey, eventType, askID)
	}
	return readings
}

// listedAt is the index, in the list read answers at its root, of the item whose id is id.
func listedAt(t *testing.T, read *httptest.ResponseRecorder, id string) string {
	t.Helper()
	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode the list %s: %v", read.Body, err)
	}
	for index, item := range items {
		if item.ID == id {
			return strconv.Itoa(index)
		}
	}
	t.Fatalf("the list holds no %s: %s", id, read.Body)
	return ""
}

// myAnswerRows is the index of each row of the caller's answer history, read under the header,
// by the row's kind (`answer`, `reply`).
func myAnswerRows(t *testing.T, read *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var history struct {
		Rows []struct {
			Kind string `json:"kind"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &history); err != nil {
		t.Fatalf("decode the answer history %s: %v", read.Body, err)
	}
	rows := map[string]string{}
	for index, row := range history.Rows {
		rows[row.Kind] = "rows." + strconv.Itoa(index)
	}
	return rows
}

// A block ask's row holds its question, its option's label and its description as its block's
// flat text, where an escaped dollar is a dollar like any other. Every read draws each of them as
// the characters it holds, on either build: the ask, the Inbox, the issue's ask list, the answer
// history, the ask's events and a reply's event, live or from the log, and the label of an answer
// that stored no rendering of it. A build that creates math reads its input in the math grammar,
// where `$n$` is a formula.
func TestABlockAsksFlatTextsDrawTheirDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const (
		question    = "Pay $n$ now?"
		label       = "Cost $n$ now"
		description = "Pays $m$"
		markdown    = ":::ask{#cost urgency=\"med\"}\nPay \\$n\\$ now?\n\n- Cost \\$n\\$ now: Pays \\$m\\$\n- Wait\n:::\n"
	)
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue, askID := seedBlockAsk(t, handler, "Flat block texts", "cost", markdown, question)
		requireAskTexts := func(t *testing.T, read *httptest.ResponseRecorder, at string) {
			t.Helper()
			requireRowTree(t, read, at+"question_tree", question)
			requireRowTree(t, read, at+"options.0.label_tree", label)
			requireRowTree(t, read, at+"options.0.description_tree", description)
		}
		t.Run("the ask", func(t *testing.T) {
			requireAskTexts(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.")
		})
		t.Run("the inbox", func(t *testing.T) {
			inbox := treesRequest(t, handler, "/api/v1/inbox", true)
			requireAskTexts(t, inbox, listedAt(t, inbox, askID)+".")
		})
		t.Run("the issue's ask list", func(t *testing.T) {
			list := treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/asks?state=all", true)
			requireAskTexts(t, list, listedAt(t, list, askID)+".")
		})
		if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "Which n?", "ask_id": askID}, "alice"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body)
		}
		answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{label}})
		t.Run("the answer history", func(t *testing.T) {
			history := treesRequest(t, handler, "/api/v1/me/answers", true)
			rows := myAnswerRows(t, history)
			for _, kind := range []string{"answer", "reply"} {
				at, held := rows[kind]
				if !held {
					t.Fatalf("the answer history holds no %s row: %s", kind, history.Body)
				}
				requireRowTree(t, history, at+".question_tree", question)
			}
		})
		t.Run("the ask's events", func(t *testing.T) {
			for _, eventType := range []string{"ask.opened", "ask.answered"} {
				for what, trees := range askEventTrees(t, handler, served, issue.Key, eventType, askID) {
					requireFlatTree(t, what+" payload.question", trees["payload.question"], question)
					requireFlatTree(t, what+" payload.options.0.label", trees["payload.options.0.label"], label)
					requireFlatTree(t, what+" payload.options.0.description", trees["payload.options.0.description"], description)
				}
			}
		})
		t.Run("a reply's event", func(t *testing.T) {
			for what, trees := range askEventTrees(t, handler, served, issue.Key, "comment.created", askID) {
				requireFlatTree(t, what+" payload.ask_question", trees["payload.ask_question"], question)
			}
		})
		if _, err := database.Pool.Exec(t.Context(), `delete from ask_chosen_label_sources where ask_id = $1`, askID); err != nil {
			t.Fatalf("delete the answer's stored rendering: %v", err)
		}
		t.Run("a chosen label with no stored rendering", func(t *testing.T) {
			requireRowTree(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.answer.selected_trees.0", label)
			history := treesRequest(t, handler, "/api/v1/me/answers", true)
			requireRowTree(t, history, myAnswerRows(t, history)["answer"]+".answer.selected_trees.0", label)
		})
	})
}

// A block ask's question that holds a formula draws it from its document's question paragraphs:
// on the ask, the answer history, the ask's events and a reply's event, live or from the log, the
// Decisions read's entry and decision, and the question part as the reference graph's node, its
// pin to the ask's first revision and a reference target, it is the formula on a build that creates math, which wrote it as one,
// and on the ordinary build, which wrote `$x$` as text, the characters main draws. A question
// whose paragraphs a person has changed in the room since settlement last wrote the row draws as
// the row's flat text instead.
func TestABlockQuestionsFormulaDrawsFromItsDocument(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const markdown = ":::ask{#q urgency=\"med\"}\nWhat is $x$?\n\n- Yes\n- No\n:::\n"
	eachBuild(t, func(t *testing.T, creating bool) {
		question := "What is $x$?"
		if creating {
			question = "What is x?"
		}
		requireQuestion := func(t *testing.T, what string, tree json.RawMessage) {
			t.Helper()
			if creating {
				requireFormula(t, what, tree, "x")
			} else {
				requireFlatTree(t, what, tree, question)
			}
		}
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue, askID := seedBlockAsk(t, handler, "Block question formula", "q", markdown, question)
		answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Yes"}})
		t.Run("the ask", func(t *testing.T) {
			tree, _ := valueAt(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.question_tree")
			requireQuestion(t, "ask.question_tree", tree)
		})
		t.Run("the answer history", func(t *testing.T) {
			tree, _ := valueAt(t, treesRequest(t, handler, "/api/v1/me/answers", true), "rows.0.question_tree")
			requireQuestion(t, "rows.0.question_tree", tree)
		})
		t.Run("the ask's events", func(t *testing.T) {
			for _, eventType := range []string{"ask.opened", "ask.answered"} {
				for what, trees := range askEventTrees(t, handler, served, issue.Key, eventType, askID) {
					requireQuestion(t, what+" payload.question", trees["payload.question"])
				}
			}
		})
		if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "Which x?", "ask_id": askID}, "alice"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body)
		}
		t.Run("a reply's event", func(t *testing.T) {
			for what, trees := range askEventTrees(t, handler, served, issue.Key, "comment.created", askID) {
				requireQuestion(t, what+" payload.ask_question", trees["payload.ask_question"])
			}
		})
		t.Run("the Decisions read", func(t *testing.T) {
			entry, decision := decisionTextTrees(t, handler, issue.Key, askID)
			requireQuestion(t, "the entry's text_tree", entry)
			requireQuestion(t, "the decision's text_tree", decision)
		})
		t.Run("the question part", func(t *testing.T) {
			part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+askID, "b1")
			requireQuestion(t, "the reference graph's node.text_tree",
				treeAt(t, handler, "/api/v1/references?"+url.Values{"to": {part}}.Encode(), "node.text_tree"))
			requireQuestion(t, "the reference graph's node.pin.text_tree",
				treeAt(t, handler, "/api/v1/references?"+url.Values{"to": {part + "@v1"}}.Encode(), "node.pin.text_tree"))
			requireQuestion(t, "the reference target's text_tree",
				treeAt(t, handler, "/api/v1/reference-targets?"+url.Values{"ref": {part}}.Encode(), "targets.0.text_tree"))
		})
	})
	t.Run("in the settle window", func(t *testing.T) {
		eachBuild(t, func(t *testing.T, creating bool) {
			handler, documents := blockAskHandlerSettlingOnRequest(t)
			_, artifactID, askID := seedMathBlockAskSettlingOnRequest(t, handler, documents, "Question in the settle window", "q", markdown, "What is x?")
			roomTextEdit(t, documents, artifactID, "What is ", "So what is ")
			requireRowTree(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.question_tree", "What is x?")
		})
	})
}

// A block ask whose document holds an element only a newer build knows, which a release with two
// builds writes, reads its row's texts: the ask, the issue's ask list, a reply's event, live or
// from the log, and the Decisions read answer with its question drawn as its row holds it,
// whether the document's room is resident or evicted, rather than failing on the document. The
// document is stamped to read math, so each read reads it, and the events page keeps its
// validator, since the document's state is no failure of its read.
func TestABlockAskBesideNewerContentReadsItsRowsTexts(t *testing.T) {
	t.Parallel()
	const question = "Pay $n$ now?"
	for _, resident := range []bool{true, false} {
		t.Run(fmt.Sprint("resident=", resident), func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue, askID := seedBlockAsk(t, handler, "Beside newer content", "cost",
				":::ask{#cost urgency=\"med\"}\nPay \\$n\\$ now?\n\n- Yes\n- No\n:::\n", question)
			if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
				map[string]any{"body": "Which n?", "ask_id": askID}, "alice"); replied.Code != http.StatusCreated {
				t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body)
			}
			answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Yes"}})
			awaitSettled(t, database, issue.PrimaryArtifactID)
			stampReadsMath(t, database, issue.PrimaryArtifactID)
			service := served.deps.Docs.(*docs.Service)
			if err := service.InjectUnknownElementForTest(t.Context(), issue.PrimaryArtifactID); err != nil {
				t.Fatalf("write an element this build does not know: %v", err)
			}
			if !resident {
				if err := service.Evict(t.Context(), issue.PrimaryArtifactID); err != nil {
					t.Fatalf("evict the document: %v", err)
				}
			}
			requireValidated(t, "the events page", treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/events?limit=100", true))
			requireRowTree(t, treesRequest(t, handler, "/api/v1/asks/"+askID, true), "ask.question_tree", question)
			list := treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/asks?state=all", true)
			requireRowTree(t, list, listedAt(t, list, askID)+".question_tree", question)
			for what, trees := range askEventTrees(t, handler, served, issue.Key, "comment.created", askID) {
				requireFlatTree(t, what+" payload.ask_question", trees["payload.ask_question"], question)
			}
			entry, _ := decisionTextTrees(t, handler, issue.Key, askID)
			requireFlatTree(t, "the Decisions entry's text_tree", entry, question)
		})
	}
}

// previousDrawing is what the tree of a text an edit replaced must draw: the formula whose source
// is formula, or else text as the characters it holds.
type previousDrawing struct {
	formula, text string
}

func requirePreviousDrawing(t *testing.T, what string, tree json.RawMessage, want previousDrawing) {
	t.Helper()
	if want.formula != "" {
		requireFormula(t, what, tree, want.formula)
		return
	}
	requireFlatTree(t, what, tree, want.text)
}

// rewordedBlockAsk is the block ask an edit rewords: find is a word of its question, which the
// document's edits put "So " before.
type rewordedBlockAsk struct {
	handler                           http.Handler
	documents                         *docs.Service
	issueKey, artifactID, askID, find string
}

// An edit of a block ask keeps the document's own source of each text it replaced that held a
// formula, since the row keeps the replaced wording as flat text alone. So the ask's edit history
// and its ask.edited event, live or from the log, draw the question and the option the edit
// replaced as the formulas they held, whether a request reworded the ask or settlement took into
// its row an edit of the document through the edits route or a person's edit in the room; and a
// replaced text that held no formula draws as the characters its row held, on either build.
func TestABlockAsksEditHistoryDrawsWhatTheEditReplaced(t *testing.T) {
	// Not parallel: seedMathBlockAsk and CreateStagedForTest change the process-wide creation policy.
	type replaced struct {
		question, label, description previousDrawing
	}
	blocks := []struct {
		name, markdown, question, find string
		want                           replaced
	}{
		{"formulas", ":::ask{#edited urgency=\"med\"}\nWhat is $x$?\n\n- Pick $y$: Cheap\n- Wait\n:::\n", "What is x?", "What is",
			replaced{previousDrawing{formula: "x"}, previousDrawing{formula: "y"}, previousDrawing{text: "Cheap"}}},
		{"escaped dollars", ":::ask{#edited urgency=\"med\"}\nSpend \\$n\\$ now?\n\n- Cost \\$n\\$ now: Pays \\$m\\$\n- Wait\n:::\n", "Spend $n$ now?", "Spend",
			replaced{previousDrawing{text: "Spend $n$ now?"}, previousDrawing{text: "Cost $n$ now"}, previousDrawing{text: "Pays $m$"}}},
	}
	edits := []struct {
		name   string
		reword func(t *testing.T, ask rewordedBlockAsk)
	}{
		{"an ask edit", func(t *testing.T, ask rewordedBlockAsk) {
			edited := sessionRequest(t, ask.handler, http.MethodPatch, "/api/v1/asks/"+ask.askID, map[string]any{
				"question": "Which is it?", "actor": sessionActor(),
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit the block ask: status=%d body=%s", edited.Code, edited.Body)
			}
		}},
		{"a document edit", func(t *testing.T, ask rewordedBlockAsk) {
			reworded := dispatchRequest(t, ask.handler, http.MethodPost, "/api/v1/artifacts/"+ask.artifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": ask.find, "with": "So " + ask.find}},
			}, "alice")
			if reworded.Code != http.StatusOK {
				t.Fatalf("reword the ask block through the document: status=%d body=%s", reworded.Code, reworded.Body)
			}
			settleDocument(t, ask.handler, ask.artifactID, ask.issueKey, "after-reword")
		}},
		{"a person's edit in the room", func(t *testing.T, ask rewordedBlockAsk) {
			roomTextEdit(t, ask.documents, ask.artifactID, ask.find, "So "+ask.find)
			testwait.Until(t, "settlement to take the room's edit into the ask's row", func() (string, bool) {
				question := readBlockAsk(t, ask.handler, ask.askID).Question
				return question, strings.HasPrefix(question, "So ")
			})
		}},
	}
	eachBuild(t, func(t *testing.T, creating bool) {
		for _, edit := range edits {
			for _, block := range blocks {
				t.Run(edit.name+"/"+block.name, func(t *testing.T) {
					handler, _, _, served := newRegisteredTestServer(t, testServerOptions{browserPeers: true})
					issue, askID := seedMathBlockAsk(t, handler, "Edited "+block.name, "edited", block.markdown, block.question)
					edit.reword(t, rewordedBlockAsk{
						handler: handler, documents: served.deps.Docs.(*docs.Service),
						issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, askID: askID, find: block.find,
					})
					// The single ask's read and the Inbox's thread read the edit apart
					// (loadAskEditsAndRewrite, loadAskEditsByAsk), each from the edit's event.
					read := treesRequest(t, handler, "/api/v1/asks/"+askID, true)
					inbox := treesRequest(t, handler, "/api/v1/inbox", true)
					for _, at := range []struct {
						read *httptest.ResponseRecorder
						edit string
					}{
						{read, "edits.0.previous."},
						{inbox, listedAt(t, inbox, askID) + ".thread.edits.0.previous."},
					} {
						for _, text := range []struct {
							path string
							want previousDrawing
						}{
							{"question_tree", block.want.question},
							{"options.0.label_tree", block.want.label},
							{"options.0.description_tree", block.want.description},
						} {
							tree, _ := valueAt(t, at.read, at.edit+text.path)
							requirePreviousDrawing(t, at.edit+text.path, tree, text.want)
						}
					}
					events := askEventTrees(t, handler, served, issue.Key, "ask.edited", askID)
					if len(events) != 2 {
						t.Fatalf("the ask's edit is %d readings of ask.edited events, want the log's and a live frame's of one", len(events))
					}
					for what, trees := range events {
						for _, text := range []struct {
							path string
							want previousDrawing
						}{
							{"payload.previous.question", block.want.question},
							{"payload.previous.options.0.label", block.want.label},
							{"payload.previous.options.0.description", block.want.description},
						} {
							requirePreviousDrawing(t, what+" "+text.path, trees[text.path], text.want)
						}
					}
				})
			}
		}
	})
}
