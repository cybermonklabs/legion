package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func outsideAskOfBlock(t testing.TB, asks []outsideAsk, block string) outsideAsk {
	t.Helper()
	for _, ask := range asks {
		if ask.BlockID == block {
			return ask
		}
	}
	t.Fatalf("no ask of the question block %s among %s", block, outsideJSON(t, asks))
	return outsideAsk{}
}

func typeOutsideBlocks(t *testing.T, peer *syncedPeer, markdown string) {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse what the browser types: %v", err)
	}
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, typed.Children...)
		return nil
	})
	peer.barrier(t)
}

func TestNewQuestionBlocksOpenTheirAsksAfterTheVersionInTheDocumentsOrder(t *testing.T) {
	t.Parallel()
	const blocks = ":::ask{#zebra}\nFirst in the text?\n:::\n\nBetween.\n\n:::ask{#apple}\nSecond in the text?\n:::\n\n:::ask{#mango}\nThird in the text?\n:::\n"
	for _, write := range []struct {
		name string
		make func(t *testing.T, rig outsideRig, issue outsideIssue)
	}{
		{"typed in a browser", func(t *testing.T, rig outsideRig, issue outsideIssue) {
			peer := connectBrowserPeer(t, rig.documents, issue.Spec)
			typeOutsideBlocks(t, peer, blocks)
			peer.closeAndWait(t)
		}},
		{"uploaded", func(t *testing.T, rig outsideRig, issue outsideIssue) {
			uploadOutsideDocument(t, rig.handler, issue.Key, "spec.md", "A spec.\n\n"+blocks)
		}},
		{"inserted by an edit", func(t *testing.T, rig outsideRig, issue outsideIssue) {
			outsideSession("session-inserts-blocks").must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", outsideInsert(blocks), http.StatusOK)
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			issue := createOutsideIssue(t, rig.handler, "ORDER", "The order of events", "A spec.\n")
			rig.settle(t, issue.Spec)
			before := len(outsideEventsOf(t, rig.handler, issue.Key))

			write.make(t, rig, issue)
			rig.settle(t, issue.Spec)

			lines := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)[before:])
			if want := []string{"artifact.version", "ask.opened zebra", "ask.opened apple", "ask.opened mango"}; !slices.Equal(lines, want) {
				t.Fatalf("the events of the write = %q, want %q", lines, want)
			}
		})
	}
}

func TestAQuestionBlockBelongsToWhoeverWroteIt(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := outsideSession("session-writes-the-first"), outsideSession("session-writes-the-second")
	alice, settlement := outsidePerson("alice").actor(), outsideActor{Kind: "system", ID: "document-settlement"}
	insert := func(t *testing.T, issue outsideIssue, who outsideCaller, markdown string) {
		t.Helper()
		who.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", outsideInsert(markdown), http.StatusOK)
	}
	for index, row := range []struct {
		name  string
		write func(t *testing.T, issue outsideIssue)
		want  map[string]outsideActor
	}{
		{"a browser types elsewhere after a session wrote it", func(t *testing.T, issue outsideIssue) {
			peer := connectBrowserPeer(t, rig.documents, issue.Spec)
			insert(t, issue, first, outsideAskBlock("written", "Which transport?"))
			typeOutsideBlocks(t, peer, "Typed later.\n")
			peer.closeAndWait(t)
		}, map[string]outsideActor{"written": first.actor()}},
		{"a session edits elsewhere after a browser typed it", func(t *testing.T, issue outsideIssue) {
			peer := connectBrowserPeer(t, rig.documents, issue.Spec)
			typeOutsideBlocks(t, peer, outsideAskBlock("written", "Which transport?"))
			insert(t, issue, first, "Edited later.\n")
			peer.closeAndWait(t)
		}, map[string]outsideActor{"written": alice}},
		{"two sessions each wrote one", func(t *testing.T, issue outsideIssue) {
			insert(t, issue, first, outsideAskBlock("written", "Which transport?"))
			insert(t, issue, second, outsideAskBlock("beside", "Which region?"))
		}, map[string]outsideActor{"written": first.actor(), "beside": second.actor()}},
		{"two people typed at once, and Dispatch cannot tell which of them", func(t *testing.T, issue outsideIssue) {
			one, other := connectBrowserPeer(t, rig.documents, issue.Spec), connectOutsideBrowser(t, rig, issue.Spec, "bob")
			typeOutsideBlocks(t, one, "Alice typed.\n")
			typeOutsideBlocks(t, other, "Bob typed.\n")
			typeOutsideBlocks(t, one, outsideAskBlock("written", "Which transport?"))
			one.closeAndWait(t)
			other.closeAndWait(t)
		}, map[string]outsideActor{"written": settlement}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "WRITER", fmt.Sprintf("Who wrote it %d", index), "A spec.\n")
			rig.settle(t, issue.Spec)

			row.write(t, issue)
			rig.settle(t, issue.Spec)

			asks, events := outsideAsksOf(t, rig.handler, issue.Key, "all"), outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.opened")
			if len(asks) != len(row.want) || len(events) != len(row.want) {
				t.Fatalf("%d asks and %d ask.opened, want %d of each: %s", len(asks), len(events), len(row.want), outsideJSON(t, asks))
			}
			for _, event := range events {
				if event.Actor != row.want[event.Payload.BlockID] {
					t.Errorf("ask.opened of %s is by %+v, want %+v", event.Payload.BlockID, event.Actor, row.want[event.Payload.BlockID])
				}
			}
			for block, writer := range row.want {
				ask, follows := outsideAskOfBlock(t, asks, block), []string{}
				if writer.Kind == "session" {
					follows = append(follows, writer.ID)
				}
				if ask.Author != writer || !slices.Equal(ask.followers(), follows) {
					t.Errorf("the ask of %s is by %+v and followed by %v, want by %+v and followed by %v", block, ask.Author, ask.followers(), writer, follows)
				}
			}
		})
	}
}

func connectOutsideBrowser(t *testing.T, rig outsideRig, document, login string) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, rig.documents, document)
	if login != "alice" {
		peer.closeAndWait(t)
		peer.headers = http.Header{"X-Dispatch-User": {login}}
		peer.connect(t)
	}
	return peer
}

func TestAQuestionBlockThatCannotBeAnAskKeepsItsReasonAndOpensOnceRepaired(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const reason = `ask block "path" has an option without a label`
	spec := func(option string) string {
		return "A spec.\n\n" + outsideAskBlock("path", "Which path?\n\n- Ship: Release it.\n- "+option)
	}
	issue := createOutsideIssue(t, rig.handler, "BROKEN", "A block with no label", spec(": No label."))
	rig.settle(t, issue.Spec)
	peer := connectBrowserPeer(t, rig.documents, issue.Spec)
	typeOutsideBlocks(t, peer, "Typed elsewhere.\n")
	peer.closeAndWait(t)
	rig.settle(t, issue.Spec)

	if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Fatalf("a block with an option of no label opened %s, want no ask", outsideJSON(t, asks))
	}
	invalid := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "block.invalid")
	if len(invalid) != 1 || invalid[0].Payload.BlockID != "path" || invalid[0].Payload.Reason != reason {
		t.Fatalf("the block.invalid events = %+v, want one, of the block, with the reason %q", invalid, reason)
	}

	uploadOutsideDocument(t, rig.handler, issue.Key, "spec.md", spec("Hold: Wait."))
	rig.settle(t, issue.Spec)
	asks := outsideAsksOf(t, rig.handler, issue.Key, "all")
	if len(asks) != 1 || asks[0].State != "open" || asks[0].Question != "Which path?" ||
		outsideJSON(t, asks[0].Options) != `[{"label":"Ship","description":"Release it."},{"label":"Hold","description":"Wait."}]` {
		t.Fatalf("the repaired block opened %s, want one open ask with both options", outsideJSON(t, asks))
	}
}

func TestADocumentOpensQuestionBlocksPastTheLimitsOfARoutesAskAndSavesALaterEdit(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	var nine []string
	for index := range 9 {
		nine = append(nine, fmt.Sprintf("- Option %d: Number %d.", index+1, index+1))
	}
	long := strings.Repeat("w", 1000) + "?"
	issue := createOutsideIssue(t, rig.handler, "LIMITS", "Three question blocks", "A spec.\n\n"+
		outsideAskBlock("nine", "Which of nine?\n\n"+strings.Join(nine, "\n"))+"\n"+
		outsideAskBlock("equal", "Which of two?\n\n- Ship: Now.\n- Ship: Later.")+"\n"+
		outsideAskBlock("long", long))
	rig.settle(t, issue.Spec)

	requireThree := func(when string) {
		t.Helper()
		asks := outsideAsksOf(t, rig.handler, issue.Key, "open")
		if len(asks) != 3 {
			t.Fatalf("%s the document has the open asks %s, want three", when, outsideJSON(t, asks))
		}
		for index, option := range outsideAskOfBlock(t, asks, "nine").Options {
			if want := (outsideOption{Label: fmt.Sprintf("Option %d", index+1), Description: fmt.Sprintf("Number %d.", index+1)}); option != want {
				t.Errorf("%s option %d of nine = %+v, want %+v", when, index+1, option, want)
			}
		}
		if options := outsideAskOfBlock(t, asks, "nine").Options; len(options) != 9 {
			t.Errorf("%s the block of nine options asks with %d", when, len(options))
		}
		if options := outsideJSON(t, outsideAskOfBlock(t, asks, "equal").Options); options != `[{"label":"Ship","description":"Now."},{"label":"Ship","description":"Later."}]` {
			t.Errorf("%s the block of two equal labels asks with %s", when, options)
		}
		if question := outsideAskOfBlock(t, asks, "long").Question; question != long {
			t.Errorf("%s the question of 1,001 characters has %d, want it whole", when, len(question))
		}
	}
	requireThree("once settled")

	versions := outsideVersionsOf(t, rig.handler, issue.Spec)
	peer := connectBrowserPeer(t, rig.documents, issue.Spec)
	typeOutsideBlocks(t, peer, "A later edit.\n")
	peer.closeAndWait(t)
	rig.settle(t, issue.Spec)

	if after := outsideVersionsOf(t, rig.handler, issue.Spec); after != versions+1 {
		t.Fatalf("the later edit left %d versions, want %d", after, versions+1)
	}
	if text := outsideRead[struct {
		Markdown string `json:"markdown"`
	}](t, rig.handler, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", issue.Spec, versions+1)).Markdown; !strings.HasSuffix(text, "\nA later edit.\n") {
		t.Fatalf("the new version ends %q, want the later edit", text[max(0, len(text)-80):])
	}
	requireThree("after a later edit")
}

func TestAPersonNamedInADocumentsQuestionOrAnApprovalsSummaryIsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	seedPeople(t, rig.database, mentionCarol)
	session := outsideSession("session-names-carol")
	named := createOutsideIssue(t, rig.handler, "NAMES", "Carol is named", "A spec.\n\n"+
		outsideAskBlock("named", "Can "+carolLink+" check the rollout?\n\n- Yes: "+carolLink+" can.\n- No: Later."))
	rig.settle(t, named.Spec)
	block := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, named.Key, "open"), "named")
	if block.Question != "Can @Carol check the rollout?" {
		t.Fatalf("the block's question = %q, want it to name carol", block.Question)
	}
	session.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+named.Spec+"/edits",
		outsideInsert(outsideAskBlock("later", "Does "+carolLink+" agree?")), http.StatusOK)
	rig.settle(t, named.Spec)
	requested := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", named.Spec),
		map[string]any{"summary": "Carol, " + carolLink + ", wrote the rollout."}, http.StatusCreated))
	if requested.Ask == nil || !strings.Contains(requested.Ask.Question, carolLink) {
		t.Fatalf("the approval request answers %s, want a question that names carol", outsideJSON(t, requested))
	}

	threads := func() []string {
		t.Helper()
		read := decodeBody[struct {
			Items []struct {
				ThreadID string `json:"thread_id"`
			} `json:"items"`
		}](t, outsidePerson(mentionCarol).must(t, rig.handler, http.MethodGet, "/api/v2/me/threads?state=unread", nil, http.StatusOK))
		inbox := decodeBody[struct {
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}](t, outsidePerson(mentionCarol).must(t, rig.handler, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, http.StatusOK))
		ids := []string{}
		for _, item := range read.Items {
			ids = append(ids, item.ThreadID)
		}
		if inbox.Counts.ThreadsUnread != len(ids) {
			t.Fatalf("carol's Inbox counts %d unread threads and lists %v", inbox.Counts.ThreadsUnread, ids)
		}
		return ids
	}
	if listed := threads(); len(listed) != 0 {
		t.Fatalf("carol's Inbox lists %v, want nothing for being named in a document's question or an approval's summary", listed)
	}
	asked := decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+named.Key+"/asks",
		map[string]any{"question": "Can " + carolLink + " check the rollout?"}, http.StatusCreated))
	if listed := threads(); !slices.Equal(listed, []string{asked.ID}) {
		t.Fatalf("carol's Inbox lists %v once a question on the issue names her, want that question %s alone", listed, asked.ID)
	}
}

func storedOutsideUpdates(t *testing.T, rig outsideRig, documents ...string) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from doc_updates where artifact_id = any($1::uuid[])`, documents).Scan(&count); err != nil {
		t.Fatalf("count the stored updates of %v: %v", documents, err)
	}
	return count
}

func TestAnAskAnchoredInARetiredDocumentIsRefusedAndMarksNothing(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "RETIRED", "Ask on a retired document", "A spec.\n")
	notes := uploadOutsideDocument(t, rig.handler, issue.Key, "notes.md", "The quick brown fox.\n")
	design := createProjectDocument(t, rig.handler, "RETIRED", "Design notes", "The quick brown fox.\n")
	rig.settle(t, notes)
	rig.settle(t, design.ID)
	retireTestDocument(t, rig.database, notes)
	retireTestDocument(t, rig.database, design.ID)
	events, updates := len(outsideEventsOf(t, rig.handler, issue.Key)), storedOutsideUpdates(t, rig, notes, design.ID)

	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ target, artifact string }{
			{"/issues/" + issue.Key + "/asks", "notes-md"},
			{"/artifacts/" + design.ID + "/asks", design.Slug},
		} {
			requireOutsideRefusal(t, version+" ask anchored in the retired "+row.artifact,
				outsideSession("session-asks-the-retired").send(t, rig.handler, http.MethodPost, "/api/"+version+row.target, map[string]any{
					"question": "Why brown?", "anchor": map[string]any{"artifact": row.artifact, "quote": "brown"},
				}), http.StatusConflict, "DOCUMENT_RETIRED")
		}
	}

	if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Errorf("the refused asks left %s on the issue, want none", outsideJSON(t, asks))
	}
	if asks := outsideRead[outsideAskPage](t, rig.handler, "/api/v2/artifacts/"+design.ID+"/asks?state=all"); asks.Total != 0 {
		t.Errorf("the refused asks left %s on the document, want none", outsideJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Errorf("the refused asks appended %d events, want none", after-events)
	}
	if after := storedOutsideUpdates(t, rig, notes, design.ID); after != updates {
		t.Errorf("the refused asks stored %d updates of the retired documents, want none: a mark is one", after-updates)
	}
	for _, document := range []string{notes, design.ID} {
		if versions := outsideVersionsOf(t, rig.handler, document); versions != 1 {
			t.Errorf("the refused asks left the retired document %s at %d versions, want 1", document, versions)
		}
	}
}
