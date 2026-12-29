package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestNewQuestionBlocksOpenTheirAsksAfterTheVersionInTheDocumentsOrder(t *testing.T) {
	t.Parallel()
	const blocks = ":::ask{#zebra}\nFirst in the text?\n:::\n\nBetween.\n\n:::ask{#apple}\nSecond in the text?\n:::\n\n:::ask{#mango}\nThird in the text?\n:::\n"
	for _, write := range []struct {
		name string
		make func(t *testing.T, rig outsideRig, issue outsideIssue)
	}{
		{"typed in a browser", func(t *testing.T, rig outsideRig, issue outsideIssue) {
			peer := connectBrowserPeer(t, rig.documents, issue.Spec)
			peer.appendParagraph(t, blocks)
			peer.barrier(t)
			peer.closeAndWait(t)
		}},
		{"uploaded", func(t *testing.T, rig outsideRig, issue outsideIssue) {
			uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", "A spec.\n\n"+blocks)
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

func TestAQuestionBlockPutBackInOtherWordsHasTheLinksOfANewOne(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := outsideSession("session-puts-it-back")
	named := createOutsideIssue(t, rig.handler, "BACK", "The issue that the words name", "Named.\n")
	reworded := outsideAskBlock("way", "Does dispatch://"+named.Key+" come first?")
	links := func(t *testing.T, title string, write func(issue outsideIssue)) []string {
		t.Helper()
		issue := createOutsideIssue(t, rig.handler, "BACK", title, "A spec.\n")
		write(issue)
		asks := outsideAsksOf(t, rig.handler, issue.Key, "open")
		if len(asks) != 1 || !strings.Contains(asks[0].Question, named.Key) {
			t.Fatalf("%s: the open asks are %s, want one that names %s", title, asJSON(t, asks), named.Key)
		}
		var links []string
		for _, edge := range graphEdges(t, rig.handler, url.Values{"to": {"dispatch://" + named.Key}}).Edges {
			if edge.Node.ID == asks[0].ID || strings.HasPrefix(edge.Node.Ref, "dispatch://"+issue.Key+"/") {
				links = append(links, edge.Kind+" from "+edge.Node.Kind)
			}
		}
		slices.Sort(links)
		return links
	}
	insert := func(issue outsideIssue, block string) {
		session.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", outsideInsert(block), http.StatusOK)
		rig.settle(t, issue.Spec)
	}

	fresh := links(t, "A new block", func(issue outsideIssue) { insert(issue, reworded) })
	back := links(t, "A block put back", func(issue outsideIssue) {
		insert(issue, outsideAskBlock("way", "Which way?"))
		removeBlockAsABrowserDoes(t, rig.documents, issue.Spec, "way")
		rig.settle(t, issue.Spec)
		peer := connectBrowserPeer(t, rig.documents, issue.Spec)
		peer.appendParagraph(t, reworded)
		peer.barrier(t)
		peer.closeAndWait(t)
		rig.settle(t, issue.Spec)
	})

	if len(fresh) == 0 || !slices.Equal(back, fresh) {
		t.Fatalf("the question put back in other words links to the issue by %q, want %q, as a new question does", back, fresh)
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
			peer.appendParagraph(t, "Typed later.\n")
			peer.barrier(t)
			peer.closeAndWait(t)
		}, map[string]outsideActor{"written": first.actor()}},
		{"a session edits elsewhere after a browser typed it", func(t *testing.T, issue outsideIssue) {
			peer := connectBrowserPeer(t, rig.documents, issue.Spec)
			peer.appendParagraph(t, outsideAskBlock("written", "Which transport?"))
			peer.barrier(t)
			insert(t, issue, first, "Edited later.\n")
			peer.closeAndWait(t)
		}, map[string]outsideActor{"written": alice}},
		{"two sessions each wrote one", func(t *testing.T, issue outsideIssue) {
			insert(t, issue, first, outsideAskBlock("written", "Which transport?"))
			insert(t, issue, second, outsideAskBlock("beside", "Which region?"))
		}, map[string]outsideActor{"written": first.actor(), "beside": second.actor()}},
		{"two people typed at once, and Dispatch cannot tell which of them", func(t *testing.T, issue outsideIssue) {
			one, other := connectBrowserPeer(t, rig.documents, issue.Spec), connectOutsideBrowser(t, rig, issue.Spec, "bob")
			one.appendParagraph(t, "Alice typed.\n")
			one.barrier(t)
			other.appendParagraph(t, "Bob typed.\n")
			other.barrier(t)
			one.appendParagraph(t, outsideAskBlock("written", "Which transport?"))
			one.barrier(t)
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
				t.Fatalf("%d asks and %d ask.opened, want %d of each: %s", len(asks), len(events), len(row.want), asJSON(t, asks))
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
	requireOneReason := func(when string) {
		t.Helper()
		if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
			t.Fatalf("%s a block with an option of no label has opened %s, want no ask", when, asJSON(t, asks))
		}
		invalid := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "block.invalid")
		if len(invalid) != 1 || invalid[0].Payload.BlockID != "path" || invalid[0].Payload.Reason != reason {
			t.Fatalf("%s the block.invalid events are %+v, want one, of the block, with the reason %q", when, invalid, reason)
		}
	}
	rig.settle(t, issue.Spec)
	requireOneReason("after its first settlement")
	peer := connectBrowserPeer(t, rig.documents, issue.Spec)
	peer.appendParagraph(t, "Typed elsewhere.\n")
	peer.barrier(t)
	peer.closeAndWait(t)
	rig.settle(t, issue.Spec)
	requireOneReason("after a save elsewhere")

	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", spec("Hold: Wait."))
	rig.settle(t, issue.Spec)
	asks := outsideAsksOf(t, rig.handler, issue.Key, "all")
	if len(asks) != 1 || asks[0].State != "open" || asks[0].Question != "Which path?" ||
		asJSON(t, asks[0].Options) != `[{"label":"Ship","description":"Release it."},{"label":"Hold","description":"Wait."}]` {
		t.Fatalf("the repaired block opened %s, want one open ask with both options", asJSON(t, asks))
	}
}

func TestAnAskWhoseBlockCannotBeReadStatesEachReasonOnceInTheGraph(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const noQuestion, noLabel = `ask block "path" has an empty question`, `ask block "path" has an option without a label`
	issue := createOutsideIssue(t, rig.handler, "REASONS", "A block that a browser breaks", "A spec.\n\n"+outsideAskBlock("path", "Which path?\n\n- Ship: Release it."))
	rig.settle(t, issue.Spec)
	ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "all"), "path").ID
	write := func(question, option string) func(*pmdoc.Node) error {
		return func(tree *pmdoc.Node) error {
			for _, block := range tree.Children {
				if block.ID() != "path" {
					continue
				}
				block.Children[0].Children = nil
				if question != "" {
					block.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: question}}
				}
				block.Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: option}}
				return nil
			}
			return errors.New("the document holds no block path")
		}
	}

	for _, step := range []struct {
		name   string
		change func(*pmdoc.Node) error
		want   []string
	}{
		{"the question taken out", write("", "Ship: Release it."), []string{"states " + noQuestion}},
		{"a save elsewhere", func(tree *pmdoc.Node) error {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Typed elsewhere."}}})
			return nil
		}, []string{"states " + noQuestion}},
		{"the question back and the label taken out", write("Which path?", ": Release it."), []string{"states " + noQuestion, "states " + noLabel}},
		{"the label back", write("Which path?", "Ship: Release it."), []string{"states " + noQuestion, "states " + noLabel, "takes back " + noLabel}},
	} {
		peer := connectBrowserPeer(t, rig.documents, issue.Spec)
		peer.edit(t, step.change)
		peer.barrier(t)
		peer.closeAndWait(t)
		rig.settle(t, issue.Spec)

		rows, err := rig.database.Pool.Query(t.Context(), `
			select case when asserted then 'states ' else 'takes back ' end || to_id
			from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'invalid' order by seq
		`, ask)
		if err != nil {
			t.Fatalf("after %s read the reasons in the graph: %v", step.name, err)
		}
		reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("after %s read the reasons in the graph: %v", step.name, err)
		}
		if !slices.Equal(reasons, step.want) {
			t.Fatalf("after %s the graph has the reasons %q, want %q", step.name, reasons, step.want)
		}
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
			t.Fatalf("%s the document has the open asks %s, want three", when, asJSON(t, asks))
		}
		for index, option := range outsideAskOfBlock(t, asks, "nine").Options {
			if want := (outsideOption{Label: fmt.Sprintf("Option %d", index+1), Description: fmt.Sprintf("Number %d.", index+1)}); option != want {
				t.Errorf("%s option %d of nine = %+v, want %+v", when, index+1, option, want)
			}
		}
		if options := outsideAskOfBlock(t, asks, "nine").Options; len(options) != 9 {
			t.Errorf("%s the block of nine options asks with %d", when, len(options))
		}
		if options := asJSON(t, outsideAskOfBlock(t, asks, "equal").Options); options != `[{"label":"Ship","description":"Now."},{"label":"Ship","description":"Later."}]` {
			t.Errorf("%s the block of two equal labels asks with %s", when, options)
		}
		if question := outsideAskOfBlock(t, asks, "long").Question; question != long {
			t.Errorf("%s the question of 1,001 characters has %d, want it whole", when, len(question))
		}
	}
	requireThree("once settled")

	versions := len(documentVersions(t, rig.handler, issue.Spec))
	peer := connectBrowserPeer(t, rig.documents, issue.Spec)
	peer.appendParagraph(t, "A later edit.\n")
	peer.barrier(t)
	peer.closeAndWait(t)
	rig.settle(t, issue.Spec)

	if after := len(documentVersions(t, rig.handler, issue.Spec)); after != versions+1 {
		t.Fatalf("the later edit left %d versions, want %d", after, versions+1)
	}
	if text := versionMarkdown(t, rig.handler, issue.Spec, versions+1); !strings.HasSuffix(text, "\nA later edit.\n") {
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
		t.Fatalf("the approval request answers %s, want a question that names carol", asJSON(t, requested))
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

func TestAnAskAnchoredInARetiredDocumentIsRefusedAndMarksNothing(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "RETIRED", "Ask on a retired document", "A spec.\n")
	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "notes.md", "The quick brown fox.\n").Artifact.ID
	design := createProjectDocument(t, rig.handler, "RETIRED", "Design notes", "The quick brown fox.\n")
	rig.settle(t, notes)
	rig.settle(t, design.ID)
	retireTestDocument(t, rig.database, notes)
	retireTestDocument(t, rig.database, design.ID)
	updates := func() [2]int {
		ofNotes, _, _ := documentMutationCounts(t, rig.database, notes)
		ofDesign, _, _ := documentMutationCounts(t, rig.database, design.ID)
		return [2]int{ofNotes, ofDesign}
	}
	events, stored := len(outsideEventsOf(t, rig.handler, issue.Key)), updates()

	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ target, artifact string }{
			{"/issues/" + issue.Key + "/asks", "notes-md"},
			{"/artifacts/" + design.ID + "/asks", design.Slug},
		} {
			requireAgreementRefusal(t, version+" ask anchored in the retired "+row.artifact,
				outsideSession("session-asks-the-retired").send(t, rig.handler, http.MethodPost, "/api/"+version+row.target, map[string]any{
					"question": "Why brown?", "anchor": map[string]any{"artifact": row.artifact, "quote": "brown"},
				}), http.StatusConflict, "DOCUMENT_RETIRED")
		}
	}

	if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Errorf("the refused asks left %s on the issue, want none", asJSON(t, asks))
	}
	if asks := outsideRead[outsideAskPage](t, rig.handler, "/api/v2/artifacts/"+design.ID+"/asks?state=all"); asks.Total != 0 {
		t.Errorf("the refused asks left %s on the document, want none", asJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Errorf("the refused asks appended %d events, want none", after-events)
	}
	if after := updates(); after != stored {
		t.Errorf("the refused asks took the stored updates of the retired documents from %v to %v, want none added: a mark is one", stored, after)
	}
	for _, document := range []string{notes, design.ID} {
		if versions := len(documentVersions(t, rig.handler, document)); versions != 1 {
			t.Errorf("the refused asks left the retired document %s at %d versions, want 1", document, versions)
		}
	}
}

func TestAReopenedIssueShowsACopyOfAnEarlierWordingAsBeforeItsClose(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		roll  bool
		shows string
	}{
		{name: "one build serves", shows: "copied_from="},
		{name: "two builds serve", roll: true, shows: `state="open"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			if test.roll {
				registerTwoBuilds(t, rig.database)
			}
			alice := outsidePerson("alice")
			issue := createOutsideIssue(t, rig.handler, "EARLIER", "A copy of a reworded question", "A spec.\n\n"+outsideAskBlock("way", "Which way?"))
			rig.settle(t, issue.Spec)
			copied := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "copy.md", "A copy.\n\n"+outsideAskBlock("way", "Which way?")).Artifact.ID
			rig.settle(t, copied)
			alice.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way now?"}}}, http.StatusOK)
			rig.settle(t, issue.Spec)
			shown := func() string {
				t.Helper()
				return askDirective(t, liveTree(t, rig.documents, copied), "way")
			}
			before := shown()
			if !strings.Contains(before, test.shows) {
				t.Fatalf("the copy reads %s before the close, want %s in it", before, test.shows)
			}

			for _, status := range []string{"done", "todo"} {
				alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": status}, http.StatusOK)
			}

			if after := shown(); after != before {
				t.Errorf("the copy reads %s once its issue opened again, want %s as before the close", after, before)
			}
		})
	}
}

func TestAReopenedIssueOpensItsRequestInTurnWithItsQuestions(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice, session := outsidePerson("alice"), outsideSession("session-asks")
	// Asks open again in the order of their ids, which are random. An issue shows the turn only
	// where the request's id stands between those of its questions, as in half of all issues.
	const issues = 20
	var issue outsideIssue
	var request string
	var asks []string
	for tried := 0; request == "" || slices.Max(asks) == request || slices.Min(asks) == request; tried++ {
		if tried == issues {
			t.Fatalf("none of %d issues has its request between its questions", issues)
		}
		issue = createOutsideIssue(t, rig.handler, "TURN", fmt.Sprintf("A request between questions, %d", tried), "A spec.\n")
		request = decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
		asks = []string{request}
		for _, question := range []string{"Which way?", "Which day?", "Which crew?"} {
			asks = append(asks, decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": question}, http.StatusCreated)).ID)
		}
	}
	slices.Sort(asks)
	alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
	closed := len(outsideEventsOf(t, rig.handler, issue.Key))

	alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "todo"}, http.StatusOK)

	var opened []string
	for _, event := range outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key)[closed:], "ask.opened") {
		opened = append(opened, event.Payload.ID)
	}
	if !slices.Equal(opened, asks) {
		t.Errorf("the reopening opened %v, want %v: the request %s between the questions", opened, asks, request)
	}
}

// While an older build serves, the close of an issue shows in its documents how each question ended.
// It takes that from the question's row, which an older build reads too, and not from the graph.
func TestACloseShowsHowEachQuestionEndedByItsRow(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice := outsidePerson("alice")
	issue := createOutsideIssue(t, rig.handler, "SWEEP", "Closed beside an older build",
		"A spec.\n\n"+outsideAskBlock("way", "Which way?")+"\n\n"+outsideAskBlock("day", "Which day?"))
	rig.settle(t, issue.Spec)
	asks := outsideAsksOf(t, rig.handler, issue.Key, "all")
	answered, open := outsideAskOfBlock(t, asks, "way").ID, outsideAskOfBlock(t, asks, "day").ID
	alice.must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+answered+"/state",
		map[string]any{"state": "answered", "text": "North.", "expected_edited_at": nil}, http.StatusOK)
	putAsksAtOdds(t, rig.database, answered, open)
	registerTwoBuilds(t, rig.database)

	alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)

	for block, state := range map[string]string{"way": `state="answered"`, "day": `state="resolved"`} {
		if shown := askDirective(t, liveTree(t, rig.documents, issue.Spec), block); !strings.Contains(shown, state) {
			t.Errorf("the closed issue's document shows %s, want %s in it, as the question's row says", shown, state)
		}
	}
}
