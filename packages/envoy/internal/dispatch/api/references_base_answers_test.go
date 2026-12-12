//go:build !race

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// baseAnswerReaderTable is every reader TestTheReferenceReadsAnswerAsTheBaseAnswers reads as, by
// its name in R3's matrix (r3Readers): the fixture builds each one's credential and resolves it
// as the routes do (baseAnswerFixture.resolveReaders).
var baseAnswerReaderTable = []string{
	readerListedMember, readerUnlistedMember, readerListedLimited, readerUnlistedLimited,
	readerNamingAgent, readerOtherAgent, readerPersonsToken, readerBrowser,
	readerAuthor, readerOtherReader, readerNobody,
}

// baseAnswerFormTable is every form TestTheReferenceReadsAnswerAsTheBaseAnswers compares, each by
// its name in TestEveryFormOfTheReferenceReadsIsMeasuredAndCompared's inventory: the backlinks
// read's route forms, which all send refs.Closure's statements and are compared through one
// closure read of each issue; the graph edge read's forms, `edges <direction> <kind>` and its
// variants (sizeEdgeVariants), each read for every node of that kind; and the two reads of
// GET /api/v1/artifacts/{id}/references, for every document.
var baseAnswerFormTable = []string{
	"GET /api/v1/issues/{key}/references versions absent",
	"GET /api/v1/issues/{key}/references versions=all",
	"GET /api/v1/issues/{key}/references versions=latest",
	"GET /api/v2/issues/{key}/references relation=members",
	"GET /api/v2/issues/{key}/references relation=links",
	"GET /api/v2/issues/{key}/references relation=linked_from",

	"edges in artifact", "edges in artifact since", "edges in artifact kind=mentions", "edges in artifact kind=replies_to", "edges in artifact since kind=mentions", "edges in artifact since kind=replies_to",
	"edges out artifact", "edges out artifact since", "edges out artifact kind=mentions", "edges out artifact kind=replies_to", "edges out artifact since kind=mentions", "edges out artifact since kind=replies_to",
	"edges in ask", "edges in ask since", "edges in ask kind=mentions", "edges in ask kind=replies_to", "edges in ask since kind=mentions", "edges in ask since kind=replies_to",
	"edges out ask", "edges out ask since", "edges out ask kind=mentions", "edges out ask kind=replies_to", "edges out ask since kind=mentions", "edges out ask since kind=replies_to",
	"edges in ask_block", "edges in ask_block since", "edges in ask_block kind=mentions", "edges in ask_block kind=replies_to", "edges in ask_block since kind=mentions", "edges in ask_block since kind=replies_to",
	"edges out ask_block", "edges out ask_block since", "edges out ask_block kind=mentions", "edges out ask_block kind=replies_to", "edges out ask_block since kind=mentions", "edges out ask_block since kind=replies_to",
	"edges in block", "edges in block since", "edges in block kind=mentions", "edges in block kind=replies_to", "edges in block since kind=mentions", "edges in block since kind=replies_to",
	"edges out block", "edges out block since", "edges out block kind=mentions", "edges out block kind=replies_to", "edges out block since kind=mentions", "edges out block since kind=replies_to",
	"edges in comment", "edges in comment since", "edges in comment kind=mentions", "edges in comment kind=replies_to", "edges in comment since kind=mentions", "edges in comment since kind=replies_to",
	"edges out comment", "edges out comment since", "edges out comment kind=mentions", "edges out comment kind=replies_to", "edges out comment since kind=mentions", "edges out comment since kind=replies_to",
	"edges in comment_block", "edges in comment_block since", "edges in comment_block kind=mentions", "edges in comment_block kind=replies_to", "edges in comment_block since kind=mentions", "edges in comment_block since kind=replies_to",
	"edges out comment_block", "edges out comment_block since", "edges out comment_block kind=mentions", "edges out comment_block kind=replies_to", "edges out comment_block since kind=mentions", "edges out comment_block since kind=replies_to",
	"edges in component", "edges in component since", "edges in component kind=mentions", "edges in component kind=replies_to", "edges in component since kind=mentions", "edges in component since kind=replies_to",
	"edges out component", "edges out component since", "edges out component kind=mentions", "edges out component kind=replies_to", "edges out component since kind=mentions", "edges out component since kind=replies_to",
	"edges in constraint", "edges in constraint since", "edges in constraint kind=mentions", "edges in constraint kind=replies_to", "edges in constraint since kind=mentions", "edges in constraint since kind=replies_to",
	"edges out constraint", "edges out constraint since", "edges out constraint kind=mentions", "edges out constraint kind=replies_to", "edges out constraint since kind=mentions", "edges out constraint since kind=replies_to",
	"edges in interaction", "edges in interaction since", "edges in interaction kind=mentions", "edges in interaction kind=replies_to", "edges in interaction since kind=mentions", "edges in interaction since kind=replies_to",
	"edges out interaction", "edges out interaction since", "edges out interaction kind=mentions", "edges out interaction kind=replies_to", "edges out interaction since kind=mentions", "edges out interaction since kind=replies_to",
	"edges in issue", "edges in issue since", "edges in issue kind=mentions", "edges in issue kind=replies_to", "edges in issue since kind=mentions", "edges in issue since kind=replies_to",
	"edges out issue", "edges out issue since", "edges out issue kind=mentions", "edges out issue kind=replies_to", "edges out issue since kind=mentions", "edges out issue since kind=replies_to",
	"edges in lens", "edges in lens since", "edges in lens kind=mentions", "edges in lens kind=replies_to", "edges in lens since kind=mentions", "edges in lens since kind=replies_to",
	"edges out lens", "edges out lens since", "edges out lens kind=mentions", "edges out lens kind=replies_to", "edges out lens since kind=mentions", "edges out lens since kind=replies_to",
	"edges in lens_block", "edges in lens_block since", "edges in lens_block kind=mentions", "edges in lens_block kind=replies_to", "edges in lens_block since kind=mentions", "edges in lens_block since kind=replies_to",
	"edges out lens_block", "edges out lens_block since", "edges out lens_block kind=mentions", "edges out lens_block kind=replies_to", "edges out lens_block since kind=mentions", "edges out lens_block since kind=replies_to",
	"edges in lens_kind", "edges in lens_kind since", "edges in lens_kind kind=mentions", "edges in lens_kind kind=replies_to", "edges in lens_kind since kind=mentions", "edges in lens_kind since kind=replies_to",
	"edges out lens_kind", "edges out lens_kind since", "edges out lens_kind kind=mentions", "edges out lens_kind kind=replies_to", "edges out lens_kind since kind=mentions", "edges out lens_kind since kind=replies_to",
	"edges in message", "edges in message since", "edges in message kind=mentions", "edges in message kind=replies_to", "edges in message since kind=mentions", "edges in message since kind=replies_to",
	"edges out message", "edges out message since", "edges out message kind=mentions", "edges out message kind=replies_to", "edges out message since kind=mentions", "edges out message since kind=replies_to",
	"edges in message_block", "edges in message_block since", "edges in message_block kind=mentions", "edges in message_block kind=replies_to", "edges in message_block since kind=mentions", "edges in message_block since kind=replies_to",
	"edges out message_block", "edges out message_block since", "edges out message_block kind=mentions", "edges out message_block kind=replies_to", "edges out message_block since kind=mentions", "edges out message_block since kind=replies_to",
	"edges in page", "edges in page since", "edges in page kind=mentions", "edges in page kind=replies_to", "edges in page since kind=mentions", "edges in page since kind=replies_to",
	"edges out page", "edges out page since", "edges out page kind=mentions", "edges out page kind=replies_to", "edges out page since kind=mentions", "edges out page since kind=replies_to",
	"edges in person", "edges in person since", "edges in person kind=mentions", "edges in person kind=replies_to", "edges in person since kind=mentions", "edges in person since kind=replies_to",
	"edges out person", "edges out person since", "edges out person kind=mentions", "edges out person kind=replies_to", "edges out person since kind=mentions", "edges out person since kind=replies_to",
	"edges in result", "edges in result since", "edges in result kind=mentions", "edges in result kind=replies_to", "edges in result since kind=mentions", "edges in result since kind=replies_to",
	"edges out result", "edges out result since", "edges out result kind=mentions", "edges out result kind=replies_to", "edges out result since kind=mentions", "edges out result since kind=replies_to",
	"edges in risk", "edges in risk since", "edges in risk kind=mentions", "edges in risk kind=replies_to", "edges in risk since kind=mentions", "edges in risk since kind=replies_to",
	"edges out risk", "edges out risk since", "edges out risk kind=mentions", "edges out risk kind=replies_to", "edges out risk since kind=mentions", "edges out risk since kind=replies_to",
	"edges in role", "edges in role since", "edges in role kind=mentions", "edges in role kind=replies_to", "edges in role since kind=mentions", "edges in role since kind=replies_to",
	"edges out role", "edges out role since", "edges out role kind=mentions", "edges out role kind=replies_to", "edges out role since kind=mentions", "edges out role since kind=replies_to",
	"edges in session", "edges in session since", "edges in session kind=mentions", "edges in session kind=replies_to", "edges in session since kind=mentions", "edges in session since kind=replies_to",
	"edges out session", "edges out session since", "edges out session kind=mentions", "edges out session kind=replies_to", "edges out session since kind=mentions", "edges out session since kind=replies_to",

	"artifact outgoing",
	"edges in artifact whole documents kind=mentions",
}

// baseAnswerWorkers is how many reads a comparison runs at once, each on a connection of the
// fixture's pool.
const baseAnswerWorkers = 4

// TestTheReferenceReadsAnswerAsTheBaseAnswers is R3's first clause of dispatch://INFRA-7284: for
// every reader of R3's matrix, the backlinks read (refs.Closure), the graph edge read (refs.Edges)
// in every form and the two reads of a document's references (refs.Outgoing, refs.ReferencedBy)
// answer, byte for byte as JSON, what the same reads answer when the merge base's statements are
// sent in place of the head's (references_merge_base_test.go's baseStatements). It compares them on
// a fixture written through the API (baseAnswerFixture), and again after each write of the table
// below, each a subtest that writes and then compares everything once more. The comparison is not
// vacuous: the answers it compares hold a row of each node kind the fixture writes, in each list.
//
// At the commit that wrote it the head's statements were the base's, so it passed by
// construction; it holds every later change of those statements to the base's answers.
func TestTheReferenceReadsAnswerAsTheBaseAnswers(t *testing.T) {
	t.Parallel()
	f := newBaseAnswerFixture(t)
	seen := f.compareEverything(t, "the fixture as written")
	requireNoVacuousComparison(t, seen)

	a, b := f.a.Key, f.b.Key
	for _, row := range []struct {
		name  string
		write func(t *testing.T, compare func(stage string))
	}{
		{"link-added", func(t *testing.T, compare func(string)) {
			f.insertParagraph(t, a, "plan-md", "An added paragraph cites dispatch://PUB/artifact/"+f.handbook.Slug+".")
			f.insertParagraph(t, b, "notes-md", "An added paragraph cites dispatch://"+a+"/artifact/plan-md.")
			compare("a mention added to a document of the issue and to another issue's document")
		}},
		{"link-removed", func(t *testing.T, compare func(string)) {
			f.deleteParagraph(t, a, "plan-md", f.plan.Artifact.ID, "An added paragraph cites")
			f.deleteParagraph(t, b, "notes-md", f.notes.Artifact.ID, "An added paragraph cites")
			compare("both added mentions removed")
		}},
		{"block-removed", func(t *testing.T, compare func(string)) {
			editSpec(t, f.handler, a, []map[string]any{{"op": "delete", "block": "r3"}})
			compare("a version without the linked block r3")
		}},
		{"block-restored", func(t *testing.T, compare func(string)) {
			editSpec(t, f.handler, a, []map[string]any{{"op": "insert", "after": "end", "markdown": baseAnswerR3}})
			compare("a version holding r3 again")
		}},
		{"item-block", func(t *testing.T, compare func(string)) {
			requireEdit(t, "the reply's block links", editCommentAs(t, f.handler, f.blockReply.ID, "A reply to the first paragraph, citing dispatch://"+b+".", nil, nil))
			compare("a comment's block edited to link")
			requireEdit(t, "the reply's block links no more", editCommentAs(t, f.handler, f.blockReply.ID, "A reply to the first paragraph.", nil, nil))
			compare("the comment's block edited to link no more")
		}},
		{"held", func(t *testing.T, compare func(string)) {
			uploadDocument(t, f.handler, "/api/v1/issues/"+b, "held.md", "The held document cites dispatch://"+a+".\n")
			compare("a document whose mention its block holds")
		}},
		{"listed", func(t *testing.T, compare func(string)) {
			editSpec(t, f.handler, a, []map[string]any{{"op": "retype", "block": "r1", "type": "callout"}})
			compare("r1 retyped to a callout, which the plan's pointer at it does not list")
		}},
		{"reserved", func(t *testing.T, compare func(string)) {
			reserved := createThreadComment(t, f.handler, b, map[string]any{"body": "Reserved for its author, citing dispatch://" + a + "/spec."}, "alice")
			f.reserve(t, f.database.Pool, "comment", reserved.ID, "comment", "alice")
			compare("a comment reserved for its author that links to the issue")
		}},
		{"document-moved", func(t *testing.T, compare func(string)) {
			// No route moves a document between owners, so the move is the one column the
			// document's owner is: artifacts' trigger gives it the ref_key of its new owner.
			seedExec(t, f.database, "attach the handbook to the issue", `update artifacts set issue_key = $1 where id = $2::uuid`, a, f.handbook.ID)
			compare("the handbook attached to the issue")
			seedExec(t, f.database, "detach the handbook", `update artifacts set issue_key = null where id = $1::uuid`, f.handbook.ID)
			compare("the handbook detached again")
		}},
		{"deleted", func(t *testing.T, compare func(string)) {
			if response := dispatchRequest(t, f.handler, http.MethodDelete, "/api/v1/comments/"+f.citing.ID, nil, "alice"); response.Code >= 300 {
				t.Fatalf("delete the comment that links: status=%d body=%s", response.Code, response.Body.String())
			}
			compare("the comment that links deleted")
		}},
	} {
		// Each row reads what the rows before it wrote, whether or not their answers matched.
		t.Run(row.name, func(t *testing.T) {
			row.write(t, func(stage string) { f.compareEverything(t, stage) })
		})
	}
}

// TestALinkFromANodeTheReaderMayNotReadChangesNoAnswer is R3's second clause: a link from a node
// the reader may not read changes no answer. For each reader of R3's matrix, and the reader that
// proves no author among them, it reads every form, then plants links to the fixture's issue from
// nodes reserved for another author - a comment, a document, a block of a public document and a
// block of a public comment, each a node main hides from that reader (graphstore.AuthorIsSQL) - and
// reads again, in one transaction it rolls back: the answer with the links equals the answer
// without them, at the head and through the base's statements alike. Each form is read for the
// nodes the links touch, the issue, the document and the comment that hold the planted blocks, and
// for the first node of its kind beside them.
func TestALinkFromANodeTheReaderMayNotReadChangesNoAnswer(t *testing.T) {
	t.Parallel()
	f := newBaseAnswerFixture(t)
	tasks := f.plantedTasks(t)
	t.Run("a node reserved for another author", func(t *testing.T) {
		f.eachGroup(t, func(group baseAnswerGroup, index int) {
			author := "alice"
			if group.proves("alice") {
				author = "bob"
			}
			f.inRollback(t, group, func(tx pgx.Tx) {
				window := f.window(t, tx)
				before := f.answerAll(t, tx, group, tasks, window, "before the links")
				// The control: the links are there for their author, so it is the author rule
				// alone that keeps them out of the reader's answers.
				issueIn := edgeFormQuery(t, "edges in issue", f.a.Key, window)
				authorBefore := f.edgeCount(t, tx, author, issueIn)
				f.plantReserved(t, tx, author, index, window.through)
				if got := f.edgeCount(t, tx, author, issueIn); got != authorBefore+baseAnswerPlanted {
					t.Errorf("%s: %s reads %d edges into %s with the links, %d without: the %d planted links are not there for their author",
						group.label(), author, got, f.a.Key, authorBefore, baseAnswerPlanted)
				}
				after := f.answerAll(t, tx, group, tasks, window, "with the links")
				for at, task := range tasks {
					for side, pair := range [][2][]byte{{before[at].head, after[at].head}, {before[at].base, after[at].base}} {
						if !bytes.Equal(pair[0], pair[1]) {
							t.Errorf("%s: the %s answer of %s for %s changes with links from nodes reserved for %s:\n%s",
								group.label(), []string{"head's", "base's"}[side], task.form, task.subject, author, answerDiff(pair[0], pair[1]))
						}
					}
				}
			})
		})
	})
	// main's references reads do not hide a node of a private project the reader does not see:
	// refs/visibility.go's visibleWhere has no project term, so such a node is listed to every
	// reader. dispatch://INFRA-3862's row-level security, not this issue, is what hides it. Until
	// then this case holds the head to the base alone, with the link planted.
	t.Run("a private project's node, which main's reads do not hide and INFRA-3862's row-level security will", func(t *testing.T) {
		f.eachGroup(t, func(group baseAnswerGroup, index int) {
			f.inRollback(t, group, func(tx pgx.Tx) {
				window := f.window(t, tx)
				f.plantPrivate(t, tx, window.through)
				for at, answer := range f.answerAll(t, tx, group, tasks, window, "with a private project's link") {
					if !bytes.Equal(answer.head, answer.base) {
						t.Errorf("%s: the head answers %s for %s otherwise than the base, with a private project's link planted:\n%s",
							group.label(), tasks[at].form, tasks[at].subject, answerDiff(answer.base, answer.head))
					}
				}
			})
		})
	})
}

// baseAnswerR3 is the requirement r3 of the issue's spec, which cites the second issue.
const baseAnswerR3 = ":::requirement{#r3}\nA requirement that cites dispatch://PUB-1.\n:::\n"

// The people of the fixture beside alice, the author of every write and of the reserved nodes,
// and bob, who reads them as another reader.
const (
	baseAnswerListedMember    = "carol@example.com"
	baseAnswerUnlistedMember  = "dave@example.com"
	baseAnswerListedLimited   = "erin@example.com"
	baseAnswerUnlistedLimited = "frank@example.com"
	baseAnswerBrowser         = "grace@example.com"
)

// baseAnswerGroup is the readers of R3's matrix whose credentials, as the routes record them, bind
// one refs.VisibilityArg, the one value of a reader that reaches the statements, so one comparison
// reads for all of them.
type baseAnswerGroup struct {
	names []string
	who   model.Actor
}

func (g baseAnswerGroup) label() string { return strings.Join(g.names, "; ") }

// proves reports whether the group's credential proves the person login, by the one author rule
// (graphstore.SameAuthor): a person's personal token proves her as her cookie does, though the two
// bind different refs.VisibilityArg values.
func (g baseAnswerGroup) proves(login string) bool {
	return graphstore.SameAuthor(model.Actor{Kind: "user", ID: login}, g.who)
}

func visibilityArgBytes(who model.Actor) []byte {
	if arg, ok := refs.VisibilityArg(who).([]byte); ok {
		return arg
	}
	return []byte("null")
}

// baseAnswerFixture is the data both tests read, written through the API on a server of its own:
// a public project PUB and a private one PRIV. PUB-1 is the cited issue and PUB-2 the issue whose
// references are read, with a child PUB-3; PRIV-1 is a private issue citing PUB-2. PUB-2's spec
// holds requirements r1 to r3 (r3 citing PUB-1) and a paragraph citing the handbook, a PUB
// document no issue holds; its plan points at r1 and r2, and r2 is retyped to a callout, so the
// one pointer is listed and the other is not. A requirement r4, cited from elsewhere, is removed by
// a later version, and so is the second block of a comment. Both issues hold documents, comments,
// messages and asks that cite each other's issue, documents, blocks, items and items' blocks, a
// thread of replies (a reply, a reply to it, a reply to a block, an ask's thread and a reply to an
// ask's part, a message's reply and a reply to its block), and a comment and a document block
// reserved for alice.
type baseAnswerFixture struct {
	handler  http.Handler
	database *store.Store
	readPool *store.Pool
	deps     Deps
	served   *server
	groups   []baseAnswerGroup

	a, b, child, private       model.Issue
	handbook                   model.Artifact
	plan, notes                uploadedArtifact
	thread, blockReply, citing model.Comment
	publicHolder               model.Comment
	question                   model.Ask
	message                    model.Message
	issues                     []string
}

func newBaseAnswerFixture(t *testing.T) *baseAnswerFixture {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour})
	f := &baseAnswerFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served}
	handler := f.handler
	seedPeople(t, f.database, baseAnswerListedMember, baseAnswerUnlistedMember, baseAnswerListedLimited, baseAnswerUnlistedLimited, baseAnswerBrowser)
	createReferenceAPIProject(t, handler, "PUB")
	createReferenceAPIProject(t, handler, "PRIV")

	f.b = f.issue(t, "PUB", "The cited issue", "", "")
	f.handbook = createProjectDocument(t, handler, "PUB", "handbook.md", "# Handbook\n\nThe handbook cites dispatch://"+f.b.Key+".\n")
	handbook := "dispatch://PUB/artifact/" + f.handbook.Slug
	f.a = f.issue(t, "PUB", "The issue whose references are read", ":::requirement{#r1}\nThe first requirement.\n:::\n\n"+
		":::requirement{#r2}\nThe second requirement.\n:::\n\n"+baseAnswerR3+"\n"+
		":::requirement{#r4}\nA requirement a later version removes, citing dispatch://"+f.b.Key+".\n:::\n\n"+
		"The spec cites "+handbook+".\n", "")
	if f.b.Key != "PUB-1" || f.a.Key != "PUB-2" {
		t.Fatalf("the issues are %s and %s, want PUB-1 and PUB-2, which baseAnswerR3 names", f.b.Key, f.a.Key)
	}
	a, b := f.a.Key, f.b.Key
	f.child = f.issue(t, "PUB", "A child of the issue", "The child cites dispatch://"+a+"/spec#b-r2.\n", a)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.handbook.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "It cites dispatch://" + a + " too.\n"}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("cite the issue from the handbook: status=%d body=%s", response.Code, response.Body.String())
	}
	f.plan = uploadDocument(t, handler, "/api/v1/issues/"+a, "plan.md",
		":::plan_task{#t1 serves=\"dispatch://"+a+"/spec#b-r1\"}\nServes the first requirement.\n:::\n\n"+
			":::plan_task{#t2 serves=\"dispatch://"+a+"/spec#b-r2\"}\nServes the second requirement.\n:::\n\n"+
			"The plan cites dispatch://"+b+".\n")
	editSpec(t, handler, a, []map[string]any{{"op": "retype", "block": "r2", "type": "callout"}})
	f.notes = uploadDocument(t, handler, "/api/v1/issues/"+b, "notes.md",
		"Notes on dispatch://"+a+"/spec#b-r1 and dispatch://"+a+"/spec#b-r4.\n\n"+
			"The notes cite dispatch://"+a+" and dispatch://"+a+"/artifact/plan-md.\n")
	aside := uploadDocument(t, handler, "/api/v1/issues/"+b, "aside.md", "An aside citing dispatch://"+a+".\n")

	f.thread = createThreadComment(t, handler, a, map[string]any{
		"body": "The first paragraph cites dispatch://" + b + ".\n\nThe second paragraph cites " + handbook + ".",
	}, "alice")
	reply := createThreadComment(t, handler, a, map[string]any{"body": "A reply citing dispatch://" + a + "/spec#b-r1.", "reply_to": f.thread.ID}, "alice")
	createThreadComment(t, handler, a, map[string]any{"body": "A reply to the reply.", "reply_to": reply.ID}, "alice")
	f.blockReply = createThreadComment(t, handler, a, map[string]any{"body": "A reply to the first paragraph.", "reply_to": f.thread.ID, "reply_to_block": "b1"}, "alice")
	f.message = createIssueMessage(t, handler, a, map[string]any{"body": "A message citing dispatch://" + b + " and dispatch://" + a + "/spec#b-r3."}, "alice")
	createIssueMessage(t, handler, a, map[string]any{"body": "A reply to the message.", "in_reply_to": f.message.ID}, "alice")
	createIssueMessage(t, handler, a, map[string]any{"body": "A reply to its block.", "in_reply_to": f.message.ID, "in_reply_to_block": "b1"}, "alice")
	f.question = f.ask(t, a, "Should the plan cite dispatch://"+b+"?", "Yes, per "+handbook, nil)
	createThreadComment(t, handler, a, map[string]any{"body": "An answer in the ask's thread.", "ask_id": f.question.ID}, "alice")
	createThreadComment(t, handler, a, map[string]any{"body": "On the first option.", "ask_id": f.question.ID, "reply_to_block": "b2"}, "alice")

	f.citing = createThreadComment(t, handler, b, map[string]any{"body": "It cites dispatch://" + a + "/comment/" + f.thread.ID + "#b-b1, dispatch://" + a + "/comment/" + f.thread.ID + "#b-b2, dispatch://" + a + "/spec and dispatch://" + a + "/spec#b-r4."}, "alice")
	createThreadComment(t, handler, b, map[string]any{"body": "On dispatch://" + a + "/ask/" + f.question.ID + "#b-b2, dispatch://" + a + "/ask/" + f.question.ID + ", dispatch://" + a + "/message/" + f.message.ID + " and dispatch://" + a + "/message/" + f.message.ID + "#b-b1."}, "alice")
	f.publicHolder = createThreadComment(t, handler, b, map[string]any{"body": "A public comment that cites nothing."}, "alice")
	cited := createIssueMessage(t, handler, b, map[string]any{"body": "A message on the cited issue, citing dispatch://" + a + " and dispatch://" + a + "/spec."}, "alice")
	// Anchored to the notes, so the notes are read with an ask among their citers' edges.
	asked := f.ask(t, b, "Does dispatch://"+a+" hold?", "Yes", map[string]any{"artifact": "notes-md", "quote": "The notes cite"})
	createThreadComment(t, handler, a, map[string]any{
		"body": "Back to dispatch://" + b + "/comment/" + f.citing.ID + ", dispatch://" + b + "/message/" + cited.ID + ", dispatch://" + b + "/ask/" + asked.ID + " and dispatch://PUB/component/web.",
	}, "alice")
	reserved := createThreadComment(t, handler, b, map[string]any{"body": "Only its author sees this, citing dispatch://" + a + "."}, "alice")
	f.reserve(t, f.database.Pool, "comment", reserved.ID, "comment", "alice")
	for text, id := range blockIDsByText(t, handler, aside.Artifact.ID) {
		if strings.Contains(text, "An aside") {
			f.reserve(t, f.database.Pool, "block", b+"/aside-md#"+id, "paragraph", "alice")
		}
	}

	f.private = f.issue(t, "PRIV", "A private issue", "The private spec cites dispatch://"+a+".\n", "")
	createThreadComment(t, handler, f.private.Key, map[string]any{"body": "A private comment citing dispatch://" + a + " and dispatch://" + b + "/artifact/notes-md."}, "alice")

	// The blocks a later version removes: r4, which the notes and a comment cite, and the
	// comment's second block, which another comment cites.
	editSpec(t, handler, a, []map[string]any{{"op": "delete", "block": "r4"}})
	requireEdit(t, "drop the thread's second block", editCommentAs(t, handler, f.thread.ID, "The first paragraph cites dispatch://"+b+".", nil, nil))

	f.issues = []string{b, a, f.child.Key, f.private.Key}
	f.grantAccess(t)
	f.resolveReaders(t, rig)
	// Only answers are under comparison here; generic plans let the repeated reads reuse
	// their plans across subjects and credentials.
	f.readPool = planCacheStore(t, f.database, "force_generic_plan", baseAnswerWorkers).Pool
	return f
}

// issue creates an issue of project titled title with spec (none if empty) under parent (none
// if empty).
func (f *baseAnswerFixture) issue(t *testing.T, project, title, spec, parent string) model.Issue {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if spec != "" {
		body["spec"] = spec
	}
	if parent != "" {
		body["parent"] = parent
	}
	return createdIssue(t, "create "+title, createIssueRequest(t, f.handler, body))
}

// ask asks question on the issue key with the options option and "No", anchored where anchor is
// not nil: its parts are the question b1 and the options b2 and b3.
func (f *baseAnswerFixture) ask(t *testing.T, key, question, option string, anchor map[string]any) model.Ask {
	t.Helper()
	body := map[string]any{"question": question, "options": []map[string]string{{"label": option}, {"label": "No"}}}
	if anchor != nil {
		body["anchor"] = anchor
	}
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("ask %q on %s: status=%d body=%s", question, key, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response)
}

// insertParagraph adds a paragraph holding text at the end of the issue key's document slug.
func (f *baseAnswerFixture) insertParagraph(t *testing.T, key, slug, text string) {
	t.Helper()
	editIssueDocument(t, f.handler, key, slug, []map[string]any{{"op": "insert", "after": "end", "markdown": text + "\n"}})
}

// deleteParagraph deletes the block of the issue key's document slug whose text holds holding.
func (f *baseAnswerFixture) deleteParagraph(t *testing.T, key, slug, artifactID, holding string) {
	t.Helper()
	for text, id := range blockIDsByText(t, f.handler, artifactID) {
		if strings.Contains(text, holding) {
			editIssueDocument(t, f.handler, key, slug, []map[string]any{{"op": "delete", "block": id}})
			return
		}
	}
	t.Fatalf("%s/%s holds no block holding %q", key, slug, holding)
}

// reserve reserves the node kind id for login, as the store writes a node a route asked
// `author` for: no route asks for it yet (TestNoReadAnswersANodeTheActingPersonMayNotSee).
func (f *baseAnswerFixture) reserve(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, kind, id, supertag, login string) {
	t.Helper()
	if _, err := q.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1, $2, $3, $4, 'live', now(), jsonb_build_object('kind', 'user', 'id', $5::text), 0)
		on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by
	`, kind, id, supertag, graphstore.VisibilityAuthor, login); err != nil {
		t.Errorf("reserve %s %s for %s: %v", kind, id, login, err)
	}
}

// grantAccess makes PRIV private, with alice its owner, lists carol and erin on it, and makes erin
// and frank limited members, writing each with the store's own functions: no route of the test
// server writes a member kind, and the access routes need a credential the rest of the fixture
// does not.
func (f *baseAnswerFixture) grantAccess(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, f.deps.Events, "PRIV", "alice", by); err != nil {
		t.Fatalf("give PRIV to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, f.deps.Events, "PRIV", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	for _, person := range []string{baseAnswerListedMember, baseAnswerListedLimited} {
		if _, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "PRIV", access.PrincipalPerson, person, by); err != nil {
			t.Fatalf("list %s on PRIV: %v", person, err)
		}
	}
	if _, err := tx.Exec(ctx, `update people set member_kind = $1 where email = any($2)`,
		string(model.MemberRestricted), []string{baseAnswerListedLimited, baseAnswerUnlistedLimited}); err != nil {
		t.Fatalf("make erin and frank limited members: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access write: %v", err)
	}
}

// resolveReaders builds the credential of each reader of baseAnswerReaderTable and resolves it as
// every references route resolves its caller (optionalActor, then Recorded), and groups the
// readers by the one value of theirs the statements bind.
func (f *baseAnswerFixture) resolveReaders(t *testing.T, rig *brokerTokenRig) {
	t.Helper()
	target := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+f.a.Key)
	caller := newBrokerCaller(t)
	agent := func(token, session, project string) func() *http.Request {
		// A job's named token: a session, the job's identity, no person and one project, the one
		// shape of a token that names a project and no person (ciphertoken's sessionCaller).
		answer := liveJobNamedToken(caller.jkt)
		answer.Session, answer.Projects = session, []string{project}
		rig.broker.Says(token, answer)
		return func() *http.Request { return caller.presenting(t, http.MethodGet, target, token, nil) }
	}
	signedIn := func(login string) func() *http.Request {
		return func() *http.Request { return newDispatchRequest(t, http.MethodGet, target, nil, login) }
	}
	bearer := func(token string) func() *http.Request {
		return func() *http.Request {
			request := newDispatchRequest(t, http.MethodGet, target, nil, "")
			request.Header.Set("Authorization", "Bearer "+token)
			return request
		}
	}
	credentials := map[string]func() *http.Request{
		readerListedMember:    signedIn(baseAnswerListedMember),
		readerUnlistedMember:  signedIn(baseAnswerUnlistedMember),
		readerListedLimited:   signedIn(baseAnswerListedLimited),
		readerUnlistedLimited: signedIn(baseAnswerUnlistedLimited),
		readerNamingAgent:     agent("a-token-naming-PRIV", "ses_a1a1a1a1a1a1", "PRIV"),
		readerOtherAgent:      agent("a-token-naming-PUB", "ses_b2b2b2b2b2b2", "PUB"),
		readerPersonsToken:    bearer(personalTokenOwnedBy(t, f.database, "alice", model.Scopes...)),
		readerBrowser:         signedIn(baseAnswerBrowser),
		readerAuthor:          signedIn("alice"),
		readerOtherReader:     signedIn("bob"),
		readerNobody:          bearer("agent-token"),
	}
	byArg := map[string]int{}
	for _, name := range baseAnswerReaderTable {
		build, known := credentials[name]
		if !known {
			t.Fatalf("T2's table reads as %q, whose credential the fixture does not build", name)
		}
		actor, _, err := f.served.optionalActor(build())
		if err != nil {
			t.Fatalf("resolve the credential of %s: %v", name, err)
		}
		who := actor.Recorded()
		switch name {
		case readerNobody:
			if who != (model.Actor{}) {
				t.Fatalf("%s resolves as %+v, want the zero actor", name, who)
			}
		case readerNamingAgent, readerOtherAgent:
			if who.Owner != nil || who.Kind != "session" || !who.Proven {
				t.Fatalf("%s resolves as %+v, want a proven session with no person", name, who)
			}
		case readerPersonsToken:
			if who.Owner == nil || *who.Owner != "alice" {
				t.Fatalf("%s resolves as %+v, want a token acting for alice", name, who)
			}
		}
		arg := string(visibilityArgBytes(who))
		if at, held := byArg[arg]; held {
			f.groups[at].names = append(f.groups[at].names, name)
			continue
		}
		byArg[arg] = len(f.groups)
		f.groups = append(f.groups, baseAnswerGroup{names: []string{name}, who: who})
	}
}

// baseAnswerWindow is the since window a since form reads: after the lowest source_seq of the
// graph's edges, so the bound leaves an edge out, up to the newest event, which stands for the safe
// horizon the route bounds a since read at (readReferences) on a database no other writer holds.
type baseAnswerWindow struct{ since, through int64 }

func (f *baseAnswerFixture) window(t *testing.T, q store.Queryer) baseAnswerWindow {
	t.Helper()
	var window baseAnswerWindow
	if err := q.QueryRow(context.Background(), `
		select coalesce((select min(source_seq) from graph_edges where source_seq is not null), 0),
		       coalesce((select max(id) from events), 0)
	`).Scan(&window.since, &window.through); err != nil {
		t.Errorf("read the since window: %v", err)
	}
	return window
}

// baseAnswerTask is one read of one subject in one form: read sends it through q as who, and the
// base's statements stand in for the head's under the shim mode, with key or query.
type baseAnswerTask struct {
	form, subject string
	mode          baseShimMode
	key           string
	query         func(window baseAnswerWindow) refs.Query
	read          func(ctx context.Context, q store.Queryer, who model.Actor, query refs.Query) (any, error)
}

// baseAnswerSubjects is every node of the fixture, by the direction it is read in and its kind:
// each end graph_edges names, every row of each table a node kind is read from, and every node
// of the store's own kinds, each by the id an edge carries on that end (a document by its ref_key
// on the to end and its uuid on the from end).
func (f *baseAnswerFixture) subjects(t *testing.T, q store.Queryer) map[string]map[string][]string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		with directions (direction) as (values ('in'), ('out')),
		nodes (kind, direction, id) as (
			select to_kind, 'in', to_id from graph_edges
			union select from_kind, 'out', from_id from graph_edges
			union select 'artifact', 'in', ref_key from artifacts
			union select 'artifact', 'out', id::text from artifacts
			union select 'issue', direction, key from issues, directions
			union select 'block', direction, node_id from document_blocks, directions
			union select 'comment', direction, id::text from comments, directions
			union select 'comment_block', direction, node_id from comment_blocks, directions
			union select 'message', direction, id::text from messages, directions
			union select 'message_block', direction, node_id from message_blocks, directions
			union select 'ask', direction, id::text from asks, directions
			union select 'ask_block', direction, node_id from ask_blocks, directions
			union select kind, direction, id from graph_nodes, directions where kind = any($1)
		)
		select kind, direction, id from nodes where id is not null order by kind, direction, id
	`, []string{graphstore.KindPerson, graphstore.KindSession, graphstore.KindRole, graphstore.KindPage})
	if err != nil {
		t.Fatalf("read the fixture's nodes: %v", err)
	}
	subjects := map[string]map[string][]string{"in": {}, "out": {}}
	for rows.Next() {
		var kind, direction, id string
		if err := rows.Scan(&kind, &direction, &id); err != nil {
			t.Fatalf("scan a node of the fixture: %v", err)
		}
		subjects[direction][kind] = append(subjects[direction][kind], id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the fixture's nodes: %v", err)
	}
	return subjects
}

// documents is every document of the fixture, by uuid and ref_key.
func (f *baseAnswerFixture) documents(t *testing.T, q store.Queryer) [][2]string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select id::text, ref_key from artifacts order by ref_key`)
	if err != nil {
		t.Fatalf("read the fixture's documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var document [2]string
		return document, row.Scan(&document[0], &document[1])
	})
	if err != nil {
		t.Fatalf("read the fixture's documents: %v", err)
	}
	return documents
}

// edgeFormQuery is the query the references routes build for the form, of the graph edge read
// (`edges <direction> <kind>[ whole documents][ since][ kind=<edge kind>]`), for the node id, as
// readReferences reads it: since bounded by the window, kind= naming that edge kind alone, and
// the route's default exclusions where the form names no kind (routeEdgeExclusions).
func edgeFormQuery(t testing.TB, form, id string, window baseAnswerWindow) refs.Query {
	fields := strings.Fields(form)
	if len(fields) < 3 || fields[0] != "edges" {
		t.Errorf("%q is no form of the graph edge read", form)
		return refs.Query{}
	}
	query := refs.Query{Origins: testOrigins, Direction: fields[1], Kind: fields[2], ID: id}
	rest := strings.Join(fields[3:], " ")
	if after, whole := strings.CutPrefix(rest, "whole documents"); whole {
		query.WholeDocuments, rest = true, strings.TrimSpace(after)
	}
	if after, since := strings.CutPrefix(rest, "since"); since {
		from, through := window.since, window.through
		query.Since, query.Through, rest = &from, &through, strings.TrimSpace(after)
	}
	if kind, named := strings.CutPrefix(rest, "kind="); named {
		query.Kinds, rest = []string{kind}, ""
	}
	if rest != "" {
		t.Errorf("the form %q names %q, which no route parameter sends", form, rest)
	}
	query.ExcludeKinds = routeEdgeExclusions(query.Direction, query.Kind, query.Kinds)
	return query
}

// tasks is every read of baseAnswerFormTable, each for each subject of its form: the backlinks
// read of each issue once for every backlinks form, each edge form for every node of its kind,
// and the two reads of a document's references for every document.
func (f *baseAnswerFixture) tasks(t *testing.T, q store.Queryer) []baseAnswerTask {
	t.Helper()
	subjects, documents := f.subjects(t, q), f.documents(t, q)
	var tasks []baseAnswerTask
	var backlinks []string
	for _, form := range baseAnswerFormTable {
		switch {
		case strings.HasPrefix(form, "GET "):
			backlinks = append(backlinks, form)
		case form == "artifact outgoing":
			for _, document := range documents {
				id := document[0]
				tasks = append(tasks, baseAnswerTask{form: form, subject: document[1], mode: baseShimPassThrough,
					query: func(baseAnswerWindow) refs.Query { return refs.Query{} },
					read: func(ctx context.Context, q store.Queryer, who model.Actor, _ refs.Query) (any, error) {
						return refs.Outgoing(ctx, q, who, id)
					}})
			}
		case form == "edges in artifact whole documents kind=mentions":
			// GET /api/v1/artifacts/{id}/references' referenced_by: refs.ReferencedBy sends this
			// form, the one read that sets WholeDocuments.
			for _, document := range documents {
				refKey := document[1]
				tasks = append(tasks, baseAnswerTask{form: form, subject: refKey, mode: baseShimEdges,
					query: func(window baseAnswerWindow) refs.Query { return edgeFormQuery(t, form, refKey, window) },
					read: func(ctx context.Context, q store.Queryer, who model.Actor, _ refs.Query) (any, error) {
						return refs.ReferencedBy(ctx, q, who, refKey, testOrigins)
					}})
			}
		default:
			fields := strings.Fields(form)
			for _, id := range subjects[fields[1]][fields[2]] {
				tasks = append(tasks, baseAnswerTask{form: form, subject: fields[2] + " " + id, mode: baseShimEdges,
					query: func(window baseAnswerWindow) refs.Query { return edgeFormQuery(t, form, id, window) },
					read: func(ctx context.Context, q store.Queryer, who model.Actor, query refs.Query) (any, error) {
						return refs.Edges(ctx, q, who, query)
					}})
			}
		}
	}
	if len(backlinks) > 0 {
		for _, key := range f.issues {
			tasks = append(tasks, baseAnswerTask{form: strings.Join(backlinks, "; "), subject: "issue " + key, mode: baseShimClosure, key: key,
				query: func(baseAnswerWindow) refs.Query { return refs.Query{} },
				read: func(ctx context.Context, q store.Queryer, who model.Actor, _ refs.Query) (any, error) {
					return refs.Closure(ctx, q, who, key, testOrigins)
				}})
		}
	}
	return tasks
}

// baseAnswerPair is one task's answer at the head and through the base's statements, as JSON.
type baseAnswerPair struct {
	head, base []byte
	value      any
}

// answer reads task as group through q at the head and through the base's statements.
func (f *baseAnswerFixture) answer(t *testing.T, q store.Queryer, group baseAnswerGroup, task baseAnswerTask, window baseAnswerWindow, stage string) baseAnswerPair {
	ctx := context.Background()
	query := task.query(window)
	label := stage + ": " + group.label() + " reads " + task.form + " of " + task.subject
	head, err := task.read(ctx, q, group.who, query)
	if err != nil {
		t.Errorf("%s at the head: %v", label, err)
		return baseAnswerPair{}
	}
	shim := &baseStatements{t: t, q: q, label: label, mode: task.mode, who: group.who, key: task.key, query: query}
	base, err := task.read(ctx, shim, group.who, query)
	if err != nil {
		t.Errorf("%s through the base's statements: %v", label, err)
		return baseAnswerPair{}
	}
	shim.done()
	headJSON, err := json.Marshal(head)
	if err != nil {
		t.Errorf("%s: encode the head's answer: %v", label, err)
	}
	baseJSON, err := json.Marshal(base)
	if err != nil {
		t.Errorf("%s: encode the base's answer: %v", label, err)
	}
	return baseAnswerPair{head: headJSON, base: baseJSON, value: head}
}

// answerAll reads every task as group through q, one after another, as a transaction reads.
func (f *baseAnswerFixture) answerAll(t *testing.T, q store.Queryer, group baseAnswerGroup, tasks []baseAnswerTask, window baseAnswerWindow, stage string) []baseAnswerPair {
	answers := make([]baseAnswerPair, len(tasks))
	for index, task := range tasks {
		answers[index] = f.answer(t, q, group, task, window, stage)
	}
	return answers
}

// compareEverything reads every task as every group at the head and through the base's
// statements, baseAnswerWorkers at once, and fails naming the reader, the form and the subject of
// each answer the two give differently, with the difference. It answers the node kinds of the
// rows the head answered, by list.
func (f *baseAnswerFixture) compareEverything(t *testing.T, stage string) map[string]map[string]bool {
	t.Helper()
	pool := f.readPool
	tasks, window := f.tasks(t, pool), f.window(t, pool)
	var mu sync.Mutex
	seen := map[string]map[string]bool{}
	jobs := make(chan [2]int)
	var workers sync.WaitGroup
	for range baseAnswerWorkers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range jobs {
				group, task := f.groups[job[0]], tasks[job[1]]
				answer := f.answer(t, pool, group, task, window, stage)
				if answer.head == nil {
					continue
				}
				if !bytes.Equal(answer.head, answer.base) {
					t.Errorf("%s: %s reads %s of %s otherwise than the base:\n%s", stage, group.label(), task.form, task.subject, answerDiff(answer.base, answer.head))
				}
				mu.Lock()
				noteKinds(seen, task, answer.value)
				mu.Unlock()
			}
		}()
	}
	for group := range f.groups {
		for task := range tasks {
			jobs <- [2]int{group, task}
		}
	}
	close(jobs)
	workers.Wait()
	t.Logf("%s: compared %d reads for each of %d readers' credentials", stage, len(tasks), len(f.groups))
	return seen
}

// noteKinds adds the node kind of each row of answer to seen, under the list it is a row of.
func noteKinds(seen map[string]map[string]bool, task baseAnswerTask, answer any) {
	note := func(list, kind string) {
		if seen[list] == nil {
			seen[list] = map[string]bool{}
		}
		seen[list][kind] = true
	}
	switch answer := answer.(type) {
	case refs.References:
		for _, link := range answer.Links {
			note("links", link.Node.Kind)
		}
		for _, link := range answer.LinkedFrom {
			note("linked_from", link.Node.Kind)
		}
	case []model.GraphEdge:
		for _, edge := range answer {
			note("edges "+edge.Direction, edge.Node.Kind)
		}
	case []model.OutgoingReference:
		for _, reference := range answer {
			note("outgoing", reference.Kind)
		}
	case []model.ReferencedBy:
		for _, reference := range answer {
			note("referenced_by", reference.Kind)
		}
	}
}

// requireNoVacuousComparison fails unless the answers compared hold a row of each node kind the
// fixture writes in each list that can answer it: a backlinks list names a block by its document
// or its item, an outgoing reference never names an item, and a document's citer is never an
// issue nor a block.
func requireNoVacuousComparison(t *testing.T, seen map[string]map[string]bool) {
	t.Helper()
	for _, list := range []struct {
		name  string
		kinds []string
	}{
		{"links", []string{"issue", "artifact", "comment", "message", "ask"}},
		{"linked_from", []string{"artifact", "comment", "message", "ask"}},
		{"edges in", []string{"issue", "artifact", "block", "comment", "message", "ask"}},
		{"edges out", []string{"issue", "artifact", "block", "comment", "message", "ask"}},
		{"outgoing", []string{"issue", "artifact", "block"}},
		{"referenced_by", []string{"artifact", "comment", "message", "ask"}},
	} {
		for _, kind := range list.kinds {
			if !seen[list.name][kind] {
				t.Errorf("no answer compared holds a row of kind %s in %s, so the comparison proves nothing of it (it held %v)", kind, list.name, sortedKeys(seen[list.name]))
			}
		}
	}
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// eachGroup runs read for every group, baseAnswerWorkers at once, each with its index.
func (f *baseAnswerFixture) eachGroup(t *testing.T, read func(group baseAnswerGroup, index int)) {
	t.Helper()
	slots := make(chan struct{}, baseAnswerWorkers)
	var groups sync.WaitGroup
	for index, group := range f.groups {
		groups.Add(1)
		slots <- struct{}{}
		go func() {
			defer groups.Done()
			defer func() { <-slots }()
			read(group, index)
		}()
	}
	groups.Wait()
}

// inRollback runs read in a transaction of its own, which it rolls back, so what read plants is
// gone after it.
func (f *baseAnswerFixture) inRollback(t *testing.T, group baseAnswerGroup, read func(tx pgx.Tx)) {
	ctx := context.Background()
	tx, err := f.readPool.Begin(ctx)
	if err != nil {
		t.Errorf("%s: begin: %v", group.label(), err)
		return
	}
	defer tx.Rollback(ctx)
	read(tx)
}

// plantedTasks is every read the planted links could change, and one read of every other form:
// the backlinks of the issue, every form of the issue, of the notes that hold the planted block,
// of the comment that holds the planted comment block, and of the first node of each form's kind,
// and the reads of the notes' and the spec's references.
func (f *baseAnswerFixture) plantedTasks(t *testing.T) []baseAnswerTask {
	t.Helper()
	touched := map[string]bool{
		"issue " + f.a.Key:                true,
		"issue " + f.b.Key:                true,
		"artifact " + f.notes.Artifact.ID: true,
		"comment " + f.publicHolder.ID:    true,
		f.notes.Artifact.RefKey:           true,
		f.a.Key + "/spec":                 true,
	}
	firsts := map[string]bool{}
	var tasks []baseAnswerTask
	for _, task := range f.tasks(t, f.database.Pool) {
		if touched[task.subject] || !firsts[task.form] {
			firsts[task.form] = true
			tasks = append(tasks, task)
		}
	}
	return tasks
}

// baseAnswerPlanted is how many links plantReserved plants.
const baseAnswerPlanted = 4

// edgeCount is how many edges refs.Edges answers login through q for query, at the head.
func (f *baseAnswerFixture) edgeCount(t *testing.T, q store.Queryer, login string, query refs.Query) int {
	edges, err := refs.Edges(context.Background(), q, model.Actor{Kind: "user", ID: login}, query)
	if err != nil {
		t.Errorf("read %s %s %s as %s: %v", query.Direction, query.Kind, query.ID, login, err)
	}
	return len(edges)
}

// plantReserved plants, in tx, links to the fixture's issue from four nodes reserved for login: a
// comment of the cited issue, a document of it, a block of its public notes and a block of its
// public comment, each link stamped at through so a since form reads it. index keeps the planted
// rows of two readers' transactions apart.
func (f *baseAnswerFixture) plantReserved(t *testing.T, tx pgx.Tx, login string, index int, through int64) {
	ctx := context.Background()
	author := `{"kind":"user","id":"` + login + `"}`
	a, b := f.a.Key, f.b.Key
	suffix := fmt.Sprintf("hidden-%d", index)
	scan := func(what, statement string, args ...any) string {
		var value string
		if err := tx.QueryRow(ctx, statement, args...).Scan(&value); err != nil {
			t.Errorf("plant %s: %v", what, err)
		}
		return value
	}
	exec := func(what, statement string, args ...any) {
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Errorf("plant %s: %v", what, err)
		}
	}
	comment := scan("a reserved comment", `insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'A reserved comment.') returning id::text`, b, author)
	f.reserve(t, tx, "comment", comment, "comment", login)
	exec("the reserved comment's link", `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('comment', $1, 'issue', $2, $3)`, comment, a, through)

	var document, documentRef string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ($1, 'PUB', $2, $2, 'doc', $3::jsonb)
		returning id::text, ref_key
	`, b, suffix, author).Scan(&document, &documentRef); err != nil {
		t.Errorf("plant a reserved document: %v", err)
	}
	f.reserve(t, tx, "artifact", documentRef, "artifact", login)
	exec("the reserved document's link", `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('artifact', $1, 'issue', $2, $3)`, document, a, through)

	block := f.notes.Artifact.RefKey + "#" + suffix
	exec("a reserved block of the notes", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2, $3, 'paragraph', '', 'A reserved block.', 1, now())
	`, f.notes.Artifact.ID, suffix, block)
	f.reserve(t, tx, "block", block, "paragraph", login)
	exec("the reserved block's link", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', 1, $5)
	`, f.notes.Artifact.ID, suffix, block, a, through)

	commentBlock := "comment/" + f.publicHolder.ID + "#" + suffix
	exec("a reserved block of the public comment", `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
		values ($1::uuid, $2, $3, 1000, 'paragraph', 'sha', 'A reserved block.', now(), 1, now())
	`, f.publicHolder.ID, suffix, commentBlock)
	f.reserve(t, tx, "comment_block", commentBlock, "paragraph", login)
	exec("the reserved comment block's link", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, source_seq)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', $5)
	`, f.publicHolder.ID, suffix, commentBlock, a, through)
}

// plantPrivate plants, in tx, a link to the fixture's issue from a new comment of the private
// project's issue, a node every reader's statements read as visible today.
func (f *baseAnswerFixture) plantPrivate(t *testing.T, tx pgx.Tx, through int64) {
	ctx := context.Background()
	var comment string
	if err := tx.QueryRow(ctx, `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A private comment.') returning id::text`,
		f.private.Key).Scan(&comment); err != nil {
		t.Errorf("plant a private project's comment: %v", err)
		return
	}
	if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('comment', $1, 'issue', $2, $3)`,
		comment, f.a.Key, through); err != nil {
		t.Errorf("plant the private comment's link: %v", err)
	}
}

// answerDiff is the lines of the indented JSON of want and got that differ, each `-` for want's
// and `+` for got's, with the line before and after each run of them.
func answerDiff(want, got []byte) string {
	lines := func(raw []byte) []string {
		var indented bytes.Buffer
		if err := json.Indent(&indented, raw, "", "  "); err != nil {
			return []string{string(raw)}
		}
		return strings.Split(indented.String(), "\n")
	}
	a, b := lines(want), lines(got)
	// The longest common subsequence of the two, by dynamic programming over their suffixes.
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	type line struct {
		mark byte
		text string
	}
	var all []line
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			all = append(all, line{' ', a[i]})
			i, j = i+1, j+1
		case j < len(b) && (i == len(a) || common[i][j+1] >= common[i+1][j]):
			all = append(all, line{'+', b[j]})
			j++
		default:
			all = append(all, line{'-', a[i]})
			i++
		}
	}
	var out strings.Builder
	shown := 0
	for index, l := range all {
		near := l.mark != ' ' ||
			(index > 0 && all[index-1].mark != ' ') ||
			(index+1 < len(all) && all[index+1].mark != ' ')
		if !near {
			continue
		}
		if shown == 120 {
			out.WriteString("…\n")
			break
		}
		out.WriteByte(l.mark)
		out.WriteString(" " + l.text + "\n")
		shown++
	}
	return out.String()
}
