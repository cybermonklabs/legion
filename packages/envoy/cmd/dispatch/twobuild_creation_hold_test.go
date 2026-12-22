//go:build twobuild

// The rolling deploy of this release beside the previous one (Verification v12's
// c-rolling-deploy): a process P of the previous release (DISPATCH_PREVIOUS_BUILD) and processes of
// this tree on one database, driven through test clients that present this release's schema
// version and the previous release's creatable version, as the head page does, older clients that
// present both of the previous release's numbers, the server writers' routes, and the test hooks
// that hold a process's admission re-check and fail a read of the creation hold
// (twobuild_creation_hold_harness_test.go). No document gets its first widened content while
// creation is held, pages of this release stay writable, and a refused edit is answered so the page
// keeps it. Each case is a subtest of its own that starts its own processes on a database of its
// own, so `-run '^TestTheRollingDeploy/case4$'` runs it alone; its steps are its subtests, run in
// the case's order. The steps a browser must show (the editor's decline line, typing, the kept-edits
// panel) are packages/dispatch/e2e/typed-block-lists.creation.e2e.ts's, and case 8 but its step u
// is e2e/creation-hold-daemons.multiprocess.e2e.ts's.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rollingDeploy is one case's two builds: the pair on a database of the case's own, the numbers
// the head page and an older page present, and the project the case's documents are in.
type rollingDeploy struct {
	*twoBuilds
	head, older schemaNumbers
	project     string
}

// newRollingDeploy opens the case's two builds and reserves processes slots for the most Dispatch
// processes it runs at once, after the lane's database template is resolved.
func newRollingDeploy(t *testing.T, processes int) *rollingDeploy {
	t.Helper()
	b := newTwoBuilds(t)
	dispatchSlots.reserve(t, processes)
	manifest := readManifest(t, b.build.path("pmdoc", "schema", "blocks.json"))
	d := &rollingDeploy{twoBuilds: b, head: headPageNumbers(manifest), older: olderPageNumbers(manifest)}
	t.Logf("the head page presents %d/%d, an older page %d/%d; the previous release is %s", d.head.version, d.head.creatable, d.older.version, d.older.creatable, b.build.commit)
	return d
}

func (d *rollingDeploy) startPrevious(t *testing.T) *dispatchProcess {
	t.Helper()
	return d.twoBuilds.startPrevious(t, deployEnv())
}

func (d *rollingDeploy) startCurrent(t *testing.T) *dispatchProcess {
	t.Helper()
	return d.twoBuilds.startCurrent(t, deployEnv())
}

// document creates, through p, an issue of the case's project whose spec is seed, and answers its
// key and its spec's id.
func (d *rollingDeploy) document(t *testing.T, p *dispatchProcess, title, seed string) (string, string) {
	t.Helper()
	if d.project == "" {
		d.project = uniqueProjectKey(t, "ROLL")
		p.createProject(t, d.project, "The rolling deploy")
	}
	return p.createIssueIn(t, d.project, title, seed)
}

// holdBound is how long a step waits for a change of the creation state a process reads or
// admits by: the hold's read is fresh on each request, and a re-check follows within a window, so
// three windows and a margin for a loaded runner pass well before it.
func holdBound(t *testing.T, p *dispatchProcess) time.Duration {
	t.Helper()
	return 3*recheckWindow(t, p) + 20*time.Second
}

// killPrevious kills p, a process of the previous release, without its deregistration, as a
// crashed process leaves the registry: its row stays, with a heartbeat that goes stale.
func killPrevious(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the previous release's process: %v", err)
	}
	p.WaitExit(t, "SIGKILL")
}

// widenedInRequirement is the update c makes to put content into its document's requirement:
// insert writes it at the requirement's end.
func widenedInRequirement(t *testing.T, c *deployClient, what string, insert func(*crdt.Transaction, *crdt.YXmlFragment, int)) []byte {
	t.Helper()
	requirement := c.element(t, "requirement")
	return c.edit(t, what, func(txn *crdt.Transaction) { insert(txn, &requirement.YXmlFragment, requirement.Len()) })
}

// listInRequirement is the update c makes to put a bullet list of words into its document's
// requirement.
func listInRequirement(t *testing.T, c *deployClient, words string) []byte {
	t.Helper()
	return widenedInRequirement(t, c, "a list inside the requirement", func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
		insertList(txn, holder, at, words)
	})
}

// paragraphAtEnd is the update c makes to add a paragraph of words at its document's end.
func paragraphAtEnd(t *testing.T, c *deployClient, words string) []byte {
	t.Helper()
	root := c.root()
	return c.edit(t, "a paragraph", func(txn *crdt.Transaction) { insertParagraph(txn, root, root.Len(), words) })
}

// ───── the server writers ───────────────────────────────────────────────────

// serverWriter is one server writer of the plan's writer inventory, reached through a process's
// API. prepare makes, through p, in a project of its own, what the write starts from, which reads
// no creation hold, and answers the write: widened, it gives a document its first widened content
// (deployWidened's heading inside the requirement); otherwise it writes a list inside the decision
// and a heading at the top level, neither of which is widened content.
type serverWriter struct {
	name    string
	prepare func(t *testing.T, p *dispatchProcess, widened bool) serverWrite
}

// serverWrite is one prepared write: its project, and write, which answers the API's answer and
// the document it wrote, made or meant to make.
type serverWrite struct {
	project string
	write   func() (httpAnswer, string)
}

// serverWriteProject makes a project of its own for one prepared write.
func serverWriteProject(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	project := uniqueProjectKey(t, "WRT")
	p.createProject(t, project, "A server writer's document")
	return project
}

// deployPlainOps writes a list inside deploySeed's decision and a heading beside it at the
// document's own level.
var deployPlainOps = []map[string]any{
	{"op": "insert", "into": "block:d1", "markdown": "- Listed in the decision."},
	{"op": "insert", "after": "block:d1", "markdown": "## Latency"},
}

// editsWrite is a write of ops through the edits route, as the agent's session.
func editsWrite(t *testing.T, p *dispatchProcess, id string, ops []map[string]any) httpAnswer {
	t.Helper()
	return p.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, map[string]any{"ops": ops, "actor": rollActor()}), agentBearer())
}

// uploadWrite posts content as the document name of issue key, over the version it holds now where
// it holds one, as the agent's session, and answers the API's answer and the document's id.
func uploadWrite(t *testing.T, p *dispatchProcess, key, name, content string) (httpAnswer, string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	body := map[string]any{"name": name, "content": content, "actor": rollActor()}
	if base := p.uploadBase(t, artifacts, name); base != nil {
		body["precondition"] = base
	}
	answer := p.send(t, http.MethodPost, artifacts, jsonBody(t, body), agentBearer())
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status == http.StatusCreated {
		decodeAnswer(t, answer, &uploaded)
	}
	return answer, uploaded.Artifact.ID
}

// decodeAnswer decodes answer's body into into, failing the test where it does not decode.
func decodeAnswer(t *testing.T, answer httpAnswer, into any) {
	t.Helper()
	if err := json.Unmarshal(answer.body, into); err != nil {
		t.Fatalf("decode %s: %v", answer, err)
	}
}

// unloadableHistory makes the document's stored history one update ygo cannot decode, so a rebuild
// from supplied Markdown has a history to replace.
func unloadableHistory(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the corruption: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
		`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, id); err != nil {
			t.Fatalf("make the document's history unloadable: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the corruption: %v", err)
	}
}

// serverWriters is every server writer of the writer inventory a process's API reaches: the edits
// route, the edits route's insert of a reading into a decision, a suggestion's accept, a
// replacement of a document's whole text, a new document's seed through an upload and through an
// issue's create, and a rebuild from supplied Markdown.
func serverWriters(d *rollingDeploy) []serverWriter {
	text := func(widened bool) string {
		if widened {
			return deployWidened
		}
		return deployPlain
	}
	issue := func(t *testing.T, p *dispatchProcess, project string) (string, string) {
		t.Helper()
		return p.createIssueIn(t, project, "A server writer's document", deploySeed)
	}
	return []serverWriter{
		{name: "the edits route", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			_, id := issue(t, p, project)
			ops := deployPlainOps
			if widened {
				ops = []map[string]any{{"op": "insert", "into": "block:requirement", "markdown": "## Latency"}}
			}
			return serverWrite{project: project, write: func() (httpAnswer, string) { return editsWrite(t, p, id, ops), id }}
		}},
		{name: "a reading the edits route inserts into a decision", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			_, id := issue(t, p, project)
			ops := deployPlainOps
			if widened {
				ops = []map[string]any{{"op": "insert", "into": "block:d1", "markdown": ":::reading{#r1}\nThe agent reads it as Friday.\n\n## Latency\n:::"}}
			}
			return serverWrite{project: project, write: func() (httpAnswer, string) { return editsWrite(t, p, id, ops), id }}
		}},
		{name: "a suggestion's accept", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			key, id := issue(t, p, project)
			quote, with := "We chose Friday.", "We chose Friday.\n\n- Listed in the decision."
			if widened {
				quote, with = "Required.", "Required.\n\n## Latency"
			}
			created := p.send(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", jsonBody(t, map[string]any{
				"body": "A suggestion.", "anchor": map[string]any{"artifact": "spec", "quote": quote},
				"suggestion": map[string]string{"replace_with": with},
			}), asUser(dispatchTestLogin))
			var comment struct {
				ID string `json:"id"`
			}
			if created.status != http.StatusCreated {
				t.Fatalf("the suggestion over %q: %s", quote, created)
			}
			decodeAnswer(t, created, &comment)
			return serverWrite{project: project, write: func() (httpAnswer, string) {
				return p.send(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", "{}", asUser(dispatchTestLogin)), id
			}}
		}},
		{name: "a replacement of the whole text", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			key, _ := issue(t, p, project)
			made, id := uploadWrite(t, p, key, "notes", deploySeed)
			if made.status != http.StatusCreated {
				t.Fatalf("the upload of a document of no widened content: %s", made)
			}
			return serverWrite{project: project, write: func() (httpAnswer, string) {
				answer, _ := uploadWrite(t, p, key, "notes", text(widened))
				return answer, id
			}}
		}},
		{name: "a new document's upload", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			key, _ := issue(t, p, project)
			return serverWrite{project: project, write: func() (httpAnswer, string) { return uploadWrite(t, p, key, "seeded", text(widened)) }}
		}},
		{name: "a new issue's spec", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			return serverWrite{project: project, write: func() (httpAnswer, string) {
				answer := p.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
					"project": project, "title": "A spec a writer seeds", "spec": text(widened), "force": true, "actor": rollActor(),
				}), agentBearer())
				var created struct {
					PrimaryArtifactID string `json:"primary_artifact_id"`
				}
				if answer.status == http.StatusCreated {
					decodeAnswer(t, answer, &created)
				}
				return answer, created.PrimaryArtifactID
			}}
		}},
		{name: "a rebuild from supplied markdown", prepare: func(t *testing.T, p *dispatchProcess, widened bool) serverWrite {
			project := serverWriteProject(t, p)
			_, id := issue(t, p, project)
			unloadableHistory(t, d.database, id)
			return serverWrite{project: project, write: func() (httpAnswer, string) {
				return p.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", jsonBody(t, map[string]string{"markdown": text(widened)}), asUser(dispatchTestLogin)), id
			}}
		}},
	}
}

// projectRows is what a project's documents hold in the store: its documents, their stored
// updates and their read floors.
type projectRows struct{ documents, updates, floors int }

func (d *rollingDeploy) projectRows(t *testing.T, project string) projectRows {
	t.Helper()
	var rows projectRows
	if err := d.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifacts where project_key = $1),
		       (select count(*) from doc_updates u join artifacts a on a.id = u.artifact_id where a.project_key = $1),
		       (select count(*) from document_read_floors f join artifacts a on a.id = f.artifact_id where a.project_key = $1)`,
		project).Scan(&rows.documents, &rows.updates, &rows.floors); err != nil {
		t.Fatalf("read the rows of project %s: %v", project, err)
	}
	return rows
}

// requireHeldWrite runs w, a prepared write of widened content, and fails the test unless it
// answers 409 CREATION_HELD with want and stores nothing: its project holds the documents, the
// updates and the read floors it held before.
func (d *rollingDeploy) requireHeldWrite(t *testing.T, w serverWrite, want creationhold.Shown) {
	t.Helper()
	before := d.projectRows(t, w.project)
	answer, _ := w.write()
	requireCreationHeld(t, answer, want, "the write of a document's first widened content")
	if after := d.projectRows(t, w.project); after != before {
		t.Fatalf("the refused write left its project holding %+v, before %+v", after, before)
	}
}

// requireTakenWrite runs w and fails the test unless it answers 2xx and its document then holds
// what it wrote, with a read floor where widened and none otherwise.
func (d *rollingDeploy) requireTakenWrite(t *testing.T, p *dispatchProcess, w serverWrite, widened bool) {
	t.Helper()
	answer, id := w.write()
	if answer.status/100 != 2 || id == "" {
		t.Fatalf("the write: %s, want it taken", answer)
	}
	words := "Listed in the decision."
	if widened {
		words = "Latency"
	}
	if text := p.documentText(t, id); !strings.Contains(text, words) {
		t.Fatalf("the taken write's document reads %q, without %q", text, words)
	}
	if widened {
		requireFloor(t, d.database, id, "after a taken write of widened content")
	} else {
		requireNoFloor(t, d.database, id, "after a taken write of no widened content")
	}
}

// ───── the cases ────────────────────────────────────────────────────────────

func TestTheRollingDeploy(t *testing.T) {
	t.Parallel()
	t.Run("case1", rollingDeployCase1)
	t.Run("case2", rollingDeployCase2)
	t.Run("case3", rollingDeployCase3)
	t.Run("case4", rollingDeployCase4)
	t.Run("case5", rollingDeployCase5)
	t.Run("case6", rollingDeployCase6)
	t.Run("case7", rollingDeployCase7)
	t.Run("case8u", rollingDeployCase8u)
}

// Case 1: P and A live on one database. A head page on each is admitted writable, and their
// paragraph edits, comments and answers are stored and relayed. A list inside a decision and a
// heading at the top level are stored and relayed with no read floor and no landing line. A frame
// sent past the editor that puts a list, a heading or a code block inside a requirement is refused
// by the creation hold, naming the roll, and nothing of it is stored; the next edit is. An older
// client admitted on A is read-only.
func rollingDeployCase1(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds, and an older client of it,")
	previous := d.startPrevious(t)
	current := d.startCurrent(t)
	registered := pageNumbers(t, d.twoBuilds)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "with P live")
	key, id := d.document(t, current, "Both builds write", deploySeed)

	t.Run("writable on both", func(t *testing.T) {
		if registered[previous].creatable != d.head.creatable {
			t.Errorf("P registered creatable %d, and the head page presents %d: the previous release's own", registered[previous].creatable, d.head.creatable)
		}
		onA := dialDeployClient(t, current, "the head page on A", dispatchTestLogin, id, d.head)
		onP := dialDeployClient(t, previous, "the head page on P", "bob", id, d.head)
		for _, c := range []*deployClient{onA, onP} {
			if scope := c.scope(); scope != "read-write" {
				t.Fatalf("%s presenting %d/%d was admitted %q, want read-write", c.name, d.head.version, d.head.creatable, scope)
			}
		}
		onA.requireAcknowledged(t, onA.send(t, "a paragraph", paragraphAtEnd(t, onA, "Typed on A.")))
		onP.requireAcknowledged(t, onP.send(t, "a paragraph", paragraphAtEnd(t, onP, "Typed on P.")))
		onA.awaitHolds(t, "Typed on P.")
		onP.awaitHolds(t, "Typed on A.")
		awaitStored(t, d.database, id, "Typed on A.")
		awaitStored(t, d.database, id, "Typed on P.")

		for _, p := range []*dispatchProcess{current, previous} {
			other := previous
			if p == previous {
				other = current
			}
			words := "Commented through the " + d.buildName(p) + "."
			if answer := p.send(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", jsonBody(t, map[string]string{"body": words}), asUser(dispatchTestLogin)); answer.status != http.StatusCreated {
				t.Fatalf("a comment through the %s: %s", d.buildName(p), answer)
			}
			testwait.Until(t, "the comment to read through the other build", func() (string, bool) {
				listed := other.send(t, http.MethodGet, "/api/v1/issues/"+key+"/comments", "", asUser(dispatchTestLogin))
				return listed.String(), listed.status == http.StatusOK && strings.Contains(string(listed.body), words)
			})
			asked := seedAgentCall(t, current, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Which build answers this " + d.buildName(p) + "?", "options": []map[string]string{{"label": "This one"}, {"label": "The other"}}, "actor": rollActor(),
			}, http.StatusCreated)
			var ask struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(asked, &ask); err != nil || ask.ID == "" {
				t.Fatalf("decode the ask: %v: %s", err, asked)
			}
			answerWords := "Answered through the " + d.buildName(p) + "."
			if answered := p.send(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", jsonBody(t, map[string]any{"text": answerWords, "expected_edited_at": nil}), asUser(dispatchTestLogin)); answered.status != http.StatusOK {
				t.Fatalf("the answer through the %s: %s", d.buildName(p), answered)
			}
			testwait.Until(t, "the answer to read through the other build", func() (string, bool) {
				read := other.send(t, http.MethodGet, "/api/v1/asks/"+ask.ID, "", asUser(dispatchTestLogin))
				return read.String(), read.status == http.StatusOK && strings.Contains(string(read.body), answerWords)
			})
		}
	})

	t.Run("outside the four types", func(t *testing.T) {
		onA := writableDeployClient(t, current, "a test client on A", dispatchTestLogin, id, d.head)
		onP := writableDeployClient(t, previous, "a test client on P", "bob", id, d.head)
		decision := onA.element(t, "d1")
		listed := onA.edit(t, "a list inside the decision", func(txn *crdt.Transaction) {
			insertList(txn, &decision.YXmlFragment, decision.Len(), "Listed in the decision on A.")
		})
		onA.requireAcknowledged(t, onA.send(t, "a list inside the decision", listed))
		root := onP.root()
		heading := onP.edit(t, "a heading at the top level", func(txn *crdt.Transaction) { insertHeading(txn, root, 0, "A heading on P") })
		onP.requireAcknowledged(t, onP.send(t, "a heading at the top level", heading))
		onA.awaitHolds(t, "A heading on P")
		onP.awaitHolds(t, "Listed in the decision on A.")
		awaitStored(t, d.database, id, "Listed in the decision on A.")
		awaitStored(t, d.database, id, "A heading on P")
		requireNoFloor(t, d.database, id, "after a list inside a decision and a top-level heading")
		if lines := landingLines(t, current); len(lines) != 0 {
			t.Fatalf("A wrote %d landing lines for content outside the four types, want none: %v", len(lines), lines[0])
		}
		for _, c := range []*deployClient{onA, onP} {
			if c.ended() {
				t.Fatalf("the room closed %s (close frame %d) after content outside the four types", c.name, c.closeFrame())
			}
		}
	})

	t.Run("one row per input", func(t *testing.T) {
		for _, input := range []struct {
			name, words string
			insert      func(*crdt.Transaction, *crdt.YXmlFragment, int, string)
		}{
			{"a list", "Listed past the editor.", func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, words string) {
				insertList(txn, holder, at, words, "A second item.", "A third item.")
			}},
			{"a heading", "A heading past the editor", insertHeading},
			{"a code block", "code past the editor", insertCodeBlock},
		} {
			c := writableDeployClient(t, current, "a test client sending "+input.name, dispatchTestLogin, id, d.head)
			update := widenedInRequirement(t, c, input.name+" inside the requirement", func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
				input.insert(txn, holder, at, input.words)
			})
			c.requireHoldRefusal(t, c.send(t, input.name+" inside the requirement", update), shownRoll)
			requireNotStored(t, d.database, id, input.words, input.name+" refused")
		}
		requireNoFloor(t, d.database, id, "after the refused first widened content")
		next := writableDeployClient(t, current, "the person's next edit", dispatchTestLogin, id, d.head)
		next.requireAcknowledged(t, next.send(t, "a paragraph", paragraphAtEnd(t, next, "The next edit.")))
		awaitStored(t, d.database, id, "The next edit.")
	})

	t.Run("older client", func(t *testing.T) {
		older := dialDeployClient(t, current, "an older client on A", "carol", id, d.older)
		if scope := older.scope(); scope != "readonly" {
			t.Fatalf("A admitted an older client presenting %d/%d %q, want readonly", d.older.version, d.older.creatable, scope)
		}
		older.send(t, "a paragraph", paragraphAtEnd(t, older, "Written by the older client."))
		testwait.Span(t, readOnlyEditSettle, "a read-only socket's update is dropped with no answer, so no state "+
			"or later action on that socket shows the refusal, and the server processes run outside synctest; "+
			"an update the room accepted would be stored within the span")
		requireNotStored(t, d.database, id, "Written by the older client.", "after the older client's edit")
	})
}

// Case 2: while P is live, every server writer of the writer inventory that would give a document
// holding none its first widened content answers 409 CREATION_HELD naming the roll and stores
// nothing; writes that add no widened content succeed and leave no read floor.
func rollingDeployCase2(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds")
	d.startPrevious(t)
	current := d.startCurrent(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "with P live")
	for _, writer := range serverWriters(d) {
		t.Run(writer.name, func(t *testing.T) {
			d.requireHeldWrite(t, writer.prepare(t, current, true), shownRoll)
			d.requireTakenWrite(t, current, writer.prepare(t, current, false), false)
		})
	}
}

// Case 3: with A's fleet read failed through the test hook, each case-2 writer answers the same
// retryable conflict, the hold unread, and no server error, and stores nothing.
func rollingDeployCase3(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds")
	d.startPrevious(t)
	current := d.startCurrent(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "with P live")
	for _, writer := range serverWriters(d) {
		t.Run(writer.name, func(t *testing.T) {
			type prepared struct {
				write  serverWrite
				before projectRows
			}
			type written struct {
				answer httpAnswer
				write  prepared
			}
			got := armedHoldRead(t, current, "fleet", func() prepared {
				w := writer.prepare(t, current, true)
				return prepared{write: w, before: d.projectRows(t, w.project)}
			}, func(w prepared) written {
				answer, _ := w.write.write()
				return written{answer: answer, write: w}
			}, func(w written) bool {
				held, conflict := creationHeldShown(w.answer)
				return !conflict || held.State != creationhold.StateHeld
			})
			if got.answer.status/100 == 5 {
				t.Fatalf("the write while the fleet read fails: %s, a server error, want the conflict", got.answer)
			}
			requireCreationHeld(t, got.answer, shownUnread, "the write while the fleet read fails")
			if after := d.projectRows(t, got.write.write.project); after != got.write.before {
				t.Fatalf("the refused write left its project holding %+v, before %+v", after, got.write.before)
			}
		})
	}
}

// Case 4: P is killed, so its registry row stays with a stale heartbeat. Once the heartbeat has
// left the live window the row no longer holds creation, though it stays. With the fleet read
// failed, a head page's first list gets the busy close and nothing is stored; sent again with the
// read restored, it is stored and relayed. After a re-check a page admitted while P was live is
// closed and admitted again with creation allowed, its first list is stored and relayed, and the
// case-2 writes succeed.
func rollingDeployCase4(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds")
	previous := d.startPrevious(t)
	current := d.startCurrent(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "with P live")
	_, heldID := d.document(t, current, "A page admitted while P is live", deploySeed)
	whileHeld := writableDeployClient(t, current, "a head page admitted while P is live", dispatchTestLogin, heldID, d.head)
	whileHeld.requireWord(t, shownRoll, "while P is live")
	killPrevious(t, previous)

	t.Run("a stale row stops holding at the live window", func(t *testing.T) {
		awaitCreationRead(t, current, dispatchTestLogin, shownAllowed, holdBound(t, current), "once P's heartbeat left the live window")
		if rows := registryRows(t, d.database, d.build.commit); rows == 0 {
			t.Fatalf("the registry holds no row of P's commit %s once creation is allowed, want P's stale row, which only a prune removes", d.build.commit)
		}
	})

	t.Run("busy then stored", func(t *testing.T) {
		type page struct {
			id             string
			sender, reader *deployClient
			frame          *deployFrame
		}
		const words = "Listed while the fleet read fails."
		sent := armedHoldRead(t, current, "fleet", func() *page {
			_, id := d.document(t, current, "A first list while the fleet read fails", deploySeed)
			sender := writableDeployClient(t, current, "a head page", dispatchTestLogin, id, d.head)
			reader := writableDeployClient(t, current, "a second head page", "bob", id, d.head)
			return &page{id: id, sender: sender, reader: reader}
		}, func(p *page) *page {
			p.frame = p.sender.send(t, "a first list", listInRequirement(t, p.sender, words))
			p.sender.answer(t, p.frame)
			return p
		}, func(p *page) bool { return p.sender.ended() })
		sent.sender.requireBusyClose(t, sent.frame)
		requireNotStored(t, d.database, sent.id, words, "after the busy close")
		requireNoFloor(t, d.database, sent.id, "after the busy close")
		if sent.reader.holds(words) {
			t.Fatal("the room relayed the list it closed the page busy for")
		}

		before := len(landingLines(t, current))
		sent.sender.reconnect(t, current)
		if state := sent.sender.handshake(t); state != editAcknowledged {
			t.Fatalf("the room answered the reconnect that sends the list again %s, want acknowledged", state)
		}
		awaitStored(t, d.database, sent.id, words)
		sent.reader.awaitHolds(t, words)
		requireFloor(t, d.database, sent.id, "after the list is stored")
		if refusal, refused := sent.sender.refusal(t); refused {
			t.Fatalf("the room refused the list sent again: %s", refusal.raw)
		}
		if lines := awaitLandingLines(t, current, before); len(lines) != 1 || lines[0].writer != "document socket" {
			t.Fatalf("A wrote the landing lines %v for the stored list, want one of the document socket", lines)
		}
	})

	t.Run("after a re-check", func(t *testing.T) {
		ended, code := whileHeld.awaitEndWithin(holdBound(t, current))
		if !ended || code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("the page admitted while P was live: ended %t, close frame %d, want the re-check's close %d", ended, code, contracts.DocumentAdmissionRevokedCloseCode)
		}
		whileHeld.reconnect(t, current)
		whileHeld.requireWord(t, shownAllowed, "admitted again after the re-check")
		reader := writableDeployClient(t, current, "a second head page", "bob", heldID, d.head)
		const words = "Listed after the re-check."
		whileHeld.requireAcknowledged(t, whileHeld.send(t, "a first list", listInRequirement(t, whileHeld, words)))
		awaitStored(t, d.database, heldID, words)
		reader.awaitHolds(t, words)
		for _, writer := range serverWriters(d) {
			t.Run(writer.name, func(t *testing.T) {
				d.requireTakenWrite(t, current, writer.prepare(t, current, true), true)
			})
		}
	})
}

// deployWidenedSeed is deploySeed with a list inside the requirement: a document that holds widened
// content from its first version.
const deployWidenedSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n- Listed when the document was made.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n\n:::check{#check}\nChecked.\n:::\n"

// Case 5: P starts again with A's re-check held from before P registers. A test client admitted on
// A while creation was allowed sends a first list: the room refuses it with the roll, and an API
// write of a heading inside a requirement gets the conflict; nothing is stored. Released, a
// re-check closes a page admitted while allowed, which is admitted writable again with creation
// held; its first list is refused with the hold, it is not closed again by the next two passes, and
// its later edits are stored. A list inside a check of a document that holds widened content is
// stored.
func rollingDeployCase5(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds")
	current := d.startCurrent(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownAllowed, holdBound(t, current), "before P starts")
	_, firstID := d.document(t, current, "Admitted allowed, held now", deploySeed)
	_, keptID := d.document(t, current, "Kept, not looping", deploySeed)
	_, widenedID := d.document(t, current, "A document that holds a list", deployWidenedSeed)
	first := writableDeployClient(t, current, "a test client admitted while allowed", dispatchTestLogin, firstID, d.head)
	first.requireWord(t, shownAllowed, "before P starts")
	page := writableDeployClient(t, current, "a head page admitted while allowed", dispatchTestLogin, keptID, d.head)
	page.requireWord(t, shownAllowed, "before P starts")
	// A pass that read creation allowed comes first, so a server write that took the roll from the
	// last re-check rather than its own read would take allowed.
	awaitRecheck(t, current)
	holdRecheck(t, current)
	d.startPrevious(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "once P registered")

	t.Run("admitted allowed, held now", func(t *testing.T) {
		const words = "Listed by a client admitted while allowed."
		first.requireHoldRefusal(t, first.send(t, "a first list", listInRequirement(t, first, words)), shownRoll)
		requireNotStored(t, d.database, firstID, words, "after the refusal")
		requireNoFloor(t, d.database, firstID, "after the refusal")
		answer := editsWrite(t, current, firstID, []map[string]any{{"op": "insert", "into": "block:requirement", "markdown": "## Latency"}})
		requireCreationHeld(t, answer, shownRoll, "an API write to A of a heading inside a requirement")
		requireNotStored(t, d.database, firstID, "Latency", "after the refused API write")
		requireNoFloor(t, d.database, firstID, "after the refused API write")
	})

	t.Run("after a re-check", func(t *testing.T) {
		releaseRecheck(t, current)
		ended, code := page.awaitEndWithin(holdBound(t, current))
		if !ended || code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("the page admitted while allowed: ended %t, close frame %d, want the re-check's close %d", ended, code, contracts.DocumentAdmissionRevokedCloseCode)
		}
		page.reconnect(t, current)
		if scope := page.scope(); scope != "read-write" {
			t.Fatalf("the page was admitted %q after the re-check, want read-write", scope)
		}
		page.requireWord(t, shownRoll, "admitted again after the re-check")
	})

	t.Run("kept, not looping", func(t *testing.T) {
		const words = "Listed while held."
		page.requireHoldRefusal(t, page.send(t, "a first list", listInRequirement(t, page, words)), shownRoll)
		page.reconnectKeeping(t, current)
		if scope := page.scope(); scope != "read-write" {
			t.Fatalf("the page was admitted %q after the refusal, want read-write", scope)
		}
		from := recheckCounts(t, current).Passes
		testwait.Until(t, "two re-check passes after the page's admission", func() (int64, bool) {
			passes := recheckCounts(t, current).Passes
			return passes, passes >= from+3
		})
		if page.ended() {
			t.Fatalf("a re-check closed the page again after its refusal (close frame %d), want it open", page.closeFrame())
		}
		page.requireAcknowledged(t, page.send(t, "a later paragraph", paragraphAtEnd(t, page, "Written after the refusal.")))
		awaitStored(t, d.database, keptID, "Written after the refusal.")
		requireNotStored(t, d.database, keptID, words, "after the page's later edit")
	})

	t.Run("a list inside a check of a widened document", func(t *testing.T) {
		c := writableDeployClient(t, current, "a test client on a document that holds a list", dispatchTestLogin, widenedID, d.head)
		check := c.element(t, "check")
		listed := c.edit(t, "a list inside the check", func(txn *crdt.Transaction) {
			insertList(txn, &check.YXmlFragment, check.Len(), "Listed in the check while held.")
		})
		c.requireAcknowledged(t, c.send(t, "a list inside the check", listed))
		awaitStored(t, d.database, widenedID, "Listed in the check while held.")
	})
}

// Case 6: with P gone, an older client is admitted read-only on A. A head writer's list inside a
// requirement is stored and relayed to it; its deletion of that requirement, as an update and
// again in its reconnect's sync, is neither stored nor relayed.
func rollingDeployCase6(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 1)
	skipBesideThisRelease(t, d.build, "an older client, which presents the previous release's numbers,")
	current := d.startCurrent(t)
	_, id := d.document(t, current, "An older client beside a list", deploySeed)
	older := dialDeployClient(t, current, "an older client on A", "carol", id, d.older)
	if scope := older.scope(); scope != "readonly" {
		t.Errorf("A admitted the older client %q, want readonly", scope)
	}
	watcher := writableDeployClient(t, current, "a head page on A", dispatchTestLogin, id, d.head)
	const words = "Listed by a head writer."
	if answer := editsWrite(t, current, id, []map[string]any{{"op": "insert", "into": "block:requirement", "markdown": "- " + words}}); answer.status != http.StatusOK {
		t.Fatalf("a head writer's list inside the requirement: %s", answer)
	}
	older.awaitHolds(t, words)
	at := older.topLevelIndex(t, "requirement")
	root := older.root()
	older.send(t, "a deletion of the requirement", older.edit(t, "a deletion of the requirement", func(txn *crdt.Transaction) { root.Delete(txn, at, 1) }))
	for _, when := range []string{"its update", "its reconnect's sync"} {
		if when == "its reconnect's sync" {
			older.reconnect(t, current)
		}
		testwait.Span(t, readOnlyEditSettle, "a read-only socket's update is dropped with no answer, so no state "+
			"or later action on that socket shows the refusal, and the server processes run outside synctest; "+
			"an update the room accepted would be stored within the span")
		if !storedWords(t, d.database, id, words) {
			t.Fatalf("A stored the older client's deletion, sent as %s", when)
		}
		if !watcher.holds(words) {
			t.Fatalf("A relayed the older client's deletion, sent as %s", when)
		}
	}
}

// heldPart is, on a copy of state, a requirement a writer (client writer) puts at the document's
// end, the predecessor, and the update a second client (maker) makes over it, the part, whose place
// depends on the predecessor; part writes into the requirement.
func heldPart(t *testing.T, state []byte, writer, maker crdt.ClientID, id string, part func(*crdt.Transaction, *crdt.YXmlFragment, int)) (predecessor, made []byte) {
	t.Helper()
	written := checkedPageCopy(t, state, writer)
	root := written.GetXmlFragment(fragmentXML)
	predecessor = docspeer.Transact(written, func(txn *crdt.Transaction) {
		insertRequirement(txn, root, root.Len(), id, "Waiting for its predecessor.")
	})
	making := checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(written, nil), maker)
	requirement := elementWithID(t, making, id)
	made = docspeer.Transact(making, func(txn *crdt.Transaction) { part(txn, &requirement.YXmlFragment, requirement.Len()) })
	return predecessor, made
}

// mergedUpdates is updates as one update, as one frame carries them.
func mergedUpdates(t *testing.T, updates ...[]byte) []byte {
	t.Helper()
	merged, err := crdt.MergeUpdatesV1(updates...)
	if err != nil {
		t.Fatalf("merge the updates: %v", err)
	}
	return merged
}

// Case 7: with P gone, a head page's list inside a requirement waits for a predecessor it holds
// back and is stored as a guarded part, its read floor first. The page adds an item inside it,
// unsent; P starts, the re-check closes the page, and its reconnect's sync carries the predecessor,
// the part and the item: all stored, the part lands, a second page receives it, no refusal and no
// refused client is left, and the landing line carries the rows the read that stored the part saw.
// With P live, a frame whose list waits for a predecessor gets the busy close and nothing is
// stored; the predecessor sent, the frame again is refused as a first list. With P gone, a part of
// a paragraph is stored; its IDs sent with their predecessor and other content, a block outside
// the schema and then, with P live, a list, are refused, and the part stays stored and unlanded.
// The same holds, P gone again, for a part of a list, which is stored with this release's read.
func rollingDeployCase7(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "the roll the previous release holds")
	current := d.startCurrent(t)
	daemon := uniqueProjectKey(t, "DMN")
	current.createProject(t, daemon, "A Legion daemon's project")
	nameDaemon(t, current, daemon)
	seedDeclaration(t, d.database, daemon, creationhold.GateBlocksFromDispatch+1, time.Hour)
	awaitCreationRead(t, current, dispatchTestLogin, shownAllowed, holdBound(t, current), "with P gone and the daemon at N+1")

	t.Run("part lands in order", func(t *testing.T) {
		_, id := d.document(t, current, "A part lands in order", deploySeed)
		page := writableDeployClient(t, current, "a head page", dispatchTestLogin, id, d.head)
		second := writableDeployClient(t, current, "a second head page", "bob", id, d.head)
		root := page.root()
		page.edit(t, "a requirement, held back", func(txn *crdt.Transaction) {
			insertRequirement(txn, root, root.Len(), "parked-requirement", "Parked.")
		})
		parked := page.element(t, "parked-requirement")
		part := page.edit(t, "a list inside it", func(txn *crdt.Transaction) {
			insertList(txn, &parked.YXmlFragment, parked.Len(), "Parked through the page.")
		})
		page.requireAcknowledged(t, page.send(t, "the list's part", part))
		var readAt time.Time
		testwait.Until(t, "the part's markers, with the read that allowed it", func() (int, bool) {
			markers, read := guardedMarkers(t, d.database, id)
			return read, markers > 0 && read == markers
		})
		if err := d.database.Pool.QueryRow(context.Background(), `select min(read_at) from doc_guarded_ranges where artifact_id = $1`, id).Scan(&readAt); err != nil {
			t.Fatalf("read the part's read time: %v", err)
		}
		requireFloor(t, d.database, id, "once the part is stored")
		if text := current.documentText(t, id); strings.Contains(text, "Parked through the page.") {
			t.Fatalf("the part landed before its predecessor: %q", text)
		}
		list := parked.Children()[1].(*crdt.YXmlElement)
		page.edit(t, "an item inside the part's list, kept unsent", func(txn *crdt.Transaction) {
			insertListItem(txn, list, list.Len(), "Added while the part waits.")
		})
		// The read that judges a landing now would see the daemon below N: the line must carry the
		// read that stored the part, which saw it at N+1.
		seedDeclaration(t, d.database, daemon, creationhold.GateBlocksFromDispatch-1, time.Hour)
		before := len(landingLines(t, current))
		d.startPrevious(t)
		ended, code := page.awaitEndWithin(holdBound(t, current))
		if !ended || code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("the page once P started: ended %t, close frame %d, want the re-check's close %d", ended, code, contracts.DocumentAdmissionRevokedCloseCode)
		}
		page.reconnect(t, current)
		if state := page.handshake(t); state != editAcknowledged {
			t.Fatalf("the room answered the reconnect's sync carrying the predecessor, the part and the added item %s, want acknowledged", state)
		}
		testwait.Until(t, "the part and the added item to be stored", func() (string, bool) {
			text := current.documentText(t, id)
			return text, strings.Contains(text, "Parked through the page.") && strings.Contains(text, "Added while the part waits.")
		})
		if ended, _ := second.awaitEndWithin(holdBound(t, current)); ended {
			second.reconnect(t, current)
		}
		second.awaitHolds(t, "Parked through the page.")
		second.awaitHolds(t, "Added while the part waits.")
		if page.ended() {
			t.Fatalf("the room closed the reconnected page (close frame %d)", page.closeFrame())
		}
		if refusal, refused := page.refusal(t); refused {
			t.Fatalf("the room refused the reconnect's sync: %s", refusal.raw)
		}
		if refused := refusedClients(t, d.database, id); refused != 0 {
			t.Fatalf("the store holds %d refused clients of the document, want none", refused)
		}
		lines := awaitLandingLines(t, current, before)
		want := []landingDaemon{{project: daemon, contract: fmt.Sprint(creationhold.GateBlocksFromDispatch + 1)}}
		if len(lines) != 1 || lines[0].writer != "guarded part" || daemonsText(lines[0].rows) != daemonsText(want) {
			t.Fatalf("A wrote the landing lines %v, want one of the guarded part whose rows are %s, the read that stored the part", lines, daemonsText(want))
		}
		if lines[0].at.Before(readAt.Truncate(time.Millisecond)) {
			t.Fatalf("the landing line's time %s is before the read that judged the part, %s", lines[0].at, readAt)
		}
		t.Logf("the part was read at %s and the landing line carries %s", readAt.Format(time.RFC3339Nano), lines[0].at.Format(time.RFC3339Nano))
	})
	// A process ends with the step that started it (cmdtest.Start kills it as its test ends), so the
	// P that stays live through the parking and that the resent IDs' step stops is started here, and
	// the daemon is set back to N+1 here, whatever that step reached.
	seedDeclaration(t, d.database, daemon, creationhold.GateBlocksFromDispatch+1, time.Hour)
	d.startPrevious(t)
	awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "with P live and the daemon at N+1 again")

	t.Run("parking while held", func(t *testing.T) {
		_, id := d.document(t, current, "Parking while held", deploySeed)
		sender := writableDeployClient(t, current, "a test client", dispatchTestLogin, id, d.head)
		const words = "Listed after a held predecessor."
		predecessor, part := heldPart(t, crdt.EncodeStateAsUpdateV1(sender.document(), nil), 921, 922, "parking-requirement",
			func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) { insertList(txn, holder, at, words) })
		sender.requireBusyClose(t, sender.send(t, "a list whose place waits for a held predecessor", part))
		if markers, _ := guardedMarkers(t, d.database, id); markers != 0 {
			t.Fatalf("the store holds %d markers of the part it closed the page busy for, want none", markers)
		}
		requireNoFloor(t, d.database, id, "after the busy close")
		requireNotStored(t, d.database, id, words, "after the busy close")
		sender.reconnect(t, current)
		sender.requireAcknowledged(t, sender.send(t, "the predecessor", predecessor))
		sender.requireHoldRefusal(t, sender.send(t, "the list again", part), shownRoll)
		requireNotStored(t, d.database, id, words, "after the refusal")
	})

	t.Run("resent IDs", func(t *testing.T) {
		// resend stores, on a fresh document, maker's part of content inside a requirement writer
		// puts at the document's end and the test client holds back, its markers carrying a read
		// where withRead is set, then sends the part's IDs with that predecessor and other content: a
		// block outside the schema, then, once P has started, a list. Each is refused, and the part
		// stays stored and unlanded. P is gone when it is called and live when it returns.
		resend := func(kind, stored string, writer, maker crdt.ClientID, withRead bool, content func(*crdt.Transaction, *crdt.YXmlFragment, int)) {
			t.Helper()
			_, id := d.document(t, current, "Resent IDs of a "+kind+"'s part", deploySeed)
			c := writableDeployClient(t, current, "a test client", dispatchTestLogin, id, d.head)
			state := crdt.EncodeStateAsUpdateV1(c.document(), nil)
			block := "resent-" + kind + "-requirement"
			predecessor, part := heldPart(t, state, writer, maker, block, content)
			c.requireAcknowledged(t, c.send(t, "a "+kind+"'s part", part))
			testwait.Until(t, "the "+kind+"'s part to be stored with its markers", func() (string, bool) {
				markers, read := guardedMarkers(t, d.database, id)
				return fmt.Sprintf("%d markers, %d with a read", markers, read), markers > 0 && (!withRead || read == markers)
			})
			unlanded := func(when string) {
				t.Helper()
				if markers, _ := guardedMarkers(t, d.database, id); markers == 0 {
					t.Fatalf("%s: the store holds no marker of the %s's part, want it still stored", when, kind)
				}
				if text := current.documentText(t, id); strings.Contains(text, stored) || strings.Contains(text, "Waiting for its predecessor.") {
					t.Fatalf("%s: the document reads %q, want the %s's part unlanded and its predecessor unstored", when, text, kind)
				}
			}
			other := func(differing func(*crdt.Transaction, *crdt.YXmlFragment, int)) []byte {
				_, made := heldPart(t, state, writer, maker, block, differing)
				return mergedUpdates(t, predecessor, made)
			}
			unlanded("before the first send")
			outside := other(func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
				item := crdt.NewYXmlElement("list_item")
				holder.InsertElement(txn, at, item)
				insertParagraph(txn, &item.YXmlFragment, 0, "An item outside every rule.")
			})
			c.requireRefused(t, c.send(t, "the part's IDs with a block outside the schema", outside))
			unlanded("after the block outside the schema")
			d.startPrevious(t)
			awaitCreationRead(t, current, dispatchTestLogin, shownRoll, holdBound(t, current), "once P started")
			unlanded("before the list")
			c.reconnectKeeping(t, current)
			listed := other(func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
				insertList(txn, holder, at, "A list with the part's IDs.")
			})
			c.requireRefused(t, c.send(t, "the part's IDs with a list", listed))
			requireNotStored(t, d.database, id, "A list with the part's IDs.", "after the list")
			unlanded("after the list")
		}

		stop(t, d.previous())
		awaitCreationRead(t, current, dispatchTestLogin, shownAllowed, holdBound(t, current), "with P gone")
		resend("paragraph", "A paragraph whose predecessor is held.", 931, 932, false,
			func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
				insertParagraph(txn, holder, at, "A paragraph whose predecessor is held.")
			})

		// A part that may hold a block is stored with the read that allowed it, and lands whatever
		// the hold is then, so a resend taken by its IDs alone would land; a paragraph's part carries
		// no read, so only this part shows the resend judged as new content.
		stop(t, d.previous())
		awaitCreationRead(t, current, dispatchTestLogin, shownAllowed, holdBound(t, current), "with P gone again")
		resend("list", "A list whose predecessor is held.", 933, 934, true,
			func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) {
				insertList(txn, holder, at, "A list whose predecessor is held.")
			})
	})
}

// Case 8, step u: D1 and D2 at N are named, D3 is named through a head process H and a first list
// is refused through it naming D3; H's re-check is held and no socket is admitted on it from D3's
// removal on. A process of the previous release removes D3's row and stops, deregistering. A test
// client admitted on H before the removal then gives a fresh document its first list: it is stored,
// and its landing line's rows name D1 and D2 and not D3, the read that judged the landing; the read
// route serves whether creation is held and why.
func rollingDeployCase8u(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	head := d.startCurrent(t)
	d1, d2, d3 := uniqueProjectKey(t, "DONE"), uniqueProjectKey(t, "DTWO"), uniqueProjectKey(t, "DTRE")
	for _, project := range []string{d1, d2, d3} {
		head.createProject(t, project, "A Legion daemon's project")
	}
	for _, project := range []string{d1, d2} {
		nameDaemon(t, head, project)
		seedDeclaration(t, d.database, project, creationhold.GateBlocksFromDispatch, time.Hour)
	}
	awaitCreationRead(t, head, dispatchTestLogin, shownAllowed, holdBound(t, head), "with D1 and D2 at N")
	_, freshID := d.document(t, head, "A fresh document", deploySeed)
	_, refusedID := d.document(t, head, "A first list refused naming D3", deploySeed)
	nameDaemon(t, head, d3)
	heldByD3 := shownDaemons(creationhold.ShownDaemon{Project: d3, Cause: creationhold.CauseNone})
	awaitCreationRead(t, head, dispatchTestLogin, heldByD3, holdBound(t, head), "once D3 is named")
	requireCreationHeld(t, editsWrite(t, head, refusedID, []map[string]any{{"op": "insert", "into": "block:requirement", "markdown": "- Listed while D3 holds."}}),
		heldByD3, "a first list through H while D3 is named")
	client := writableDeployClient(t, head, "a test client admitted before D3's removal", dispatchTestLogin, freshID, d.head)
	client.requireWord(t, heldByD3, "while D3 is named")
	holdRecheck(t, head)
	before := len(landingLines(t, head))

	previous := d.startPrevious(t)
	unnameDaemon(t, previous, d3)
	stop(t, previous)
	testwait.Until(t, "the previous release's process to deregister", func() (int, bool) {
		rows := registryRows(t, d.database, d.build.commit)
		return rows, rows == 0
	})
	awaitCreationRead(t, head, dispatchTestLogin, shownAllowed, holdBound(t, head), "once D3's row is removed and P deregistered")

	const words = "Listed once D3 is gone."
	client.requireAcknowledged(t, client.send(t, "a first list", listInRequirement(t, client, words)))
	awaitStored(t, d.database, freshID, words)
	lines := awaitLandingLines(t, head, before)
	n := fmt.Sprint(creationhold.GateBlocksFromDispatch)
	want := []landingDaemon{{project: d1, contract: n}, {project: d2, contract: n}}
	if d2 < d1 {
		want[0], want[1] = want[1], want[0]
	}
	if len(lines) != 1 || lines[0].writer != "document socket" || daemonsText(lines[0].rows) != daemonsText(want) {
		t.Fatalf("H wrote the landing lines %v, want one of the document socket whose rows are %s and name no %s", lines, daemonsText(want), d3)
	}
	releaseRecheck(t, head)
}
