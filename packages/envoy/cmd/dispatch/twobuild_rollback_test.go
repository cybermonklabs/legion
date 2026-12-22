//go:build twobuild

// The rollback of this release to the previous one, and the roll forward (Verification v12's
// c-rollback), server half: on a database this tree migrated, documents made through this tree's
// writers - documents that hold widened content, a document whose list was made and then removed,
// a document that never held any, and a document whose list is stored as a guarded part waiting for
// its predecessor - meet the previous release (DISPATCH_PREVIOUS_BUILD) alone, whose writes and
// passes change no floored document, and then this tree again, which gets each one back with its
// derived state. The steps it has are subtests of the one flow, run in order: the flow runs whole,
// `-run '^TestTheRollback$'`. Its browser rows, which pair this tree's page with a server of the
// previous release, are packages/dispatch/e2e/creation-hold-rollback.multiprocess.e2e.ts's.

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rollbackEnv is the environment of the rollback's processes: the rolling deploy's (deployEnv),
// with the settlement delay settle, so a process settles a document's owed settlement only where a
// step lets it.
func rollbackEnv(settle time.Duration) map[string]string {
	env := deployEnv()
	env["DISPATCH_TEST_SETTLE_DELAY"] = settle.String()
	return env
}

// rollbackWord is a word only the widened document's list holds, which coverage and search find.
const rollbackWord = "zymurgyrollback"

// previousReleaseWord is a word only the never-widened document the previous release uploads
// holds, which its search worker indexes.
const previousReleaseWord = "quillwortprevious"

// documentFingerprint is what a floored document holds that the previous release must not change:
// its decoded stored state, and the bytes of its stored rows and the guarded columns of its derived
// rows. An owed mark, a version or an excerpt version set to null, is no guarded column, and the
// excerpt columns of its mention rows are left out with it.
func documentFingerprint(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select string_agg(version::text || ':' || md5(update), ',' order by version) from doc_updates where artifact_id = $1),
			(select string_agg(name || ':' || version::text || ':' || md5(state), ',' order by name, version) from doc_snapshots where artifact_id = $1),
			(select string_agg(ceiling::text || ':' || md5(state), ',' order by ceiling) from doc_checkpoints where artifact_id = $1),
			(select string_agg(number::text || ':' || md5(markdown), ',' order by number) from artifact_versions where artifact_id = $1),
			(select string_agg(concat_ws(':', block_id, type, text_sha256, md5(excerpt), changed_version::text, node_id), ',' order by block_id) from document_blocks where artifact_id = $1),
			(select string_agg(concat_ws(':', block_id, version::text, md5(text)), ',' order by block_id, version) from document_block_texts where artifact_id = $1),
			(select string_agg(concat_ws(':', block_id, to_kind, to_id, kind, created_version::text), ',' order by block_id, to_kind, to_id, kind) from block_refs where artifact_id = $1),
			(select string_agg(concat_ws(':', client::text, clock::text, length::text), ',' order by client, clock) from doc_guarded_ranges where artifact_id = $1))`,
		artifactID).Scan(&rows); err != nil {
		t.Fatalf("read the stored rows of %s: %v", artifactID, err)
	}
	return checkedPageStored(t, database, artifactID).GetXmlFragment(fragmentXML).ToXML() + "\n" + rows
}

// agedRows counts the document's stored updates older than the store's compaction age, which a
// compaction folds into one.
func agedRows(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var aged int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1 and created_at < now() - interval '50 minutes'`, artifactID).Scan(&aged); err != nil {
		t.Fatalf("read the aged rows of %s: %v", artifactID, err)
	}
	return aged
}

// ageForCompaction brings each document's stored rows past the compaction age and frees this
// hour's compaction sweep, so the next process to boot folds every document a compaction may fold,
// by its own code. Both builds record a sweep's pass in two duty_passes rows, the lease's name and
// the name with its period (duty's passKey), and either row serves the hour. A document's owed
// settlement stays owed.
func ageForCompaction(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range documents {
		if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`, id); err != nil {
			t.Fatalf("age the rows of %s: %v", id, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `delete from duty_passes where lease = 'document-compaction' or lease like 'document-compaction/%'`); err != nil {
		t.Fatalf("free this hour's compaction sweep: %v", err)
	}
}

// queueSearchItems leaves each document a search-item queue row, as a write of the head leaves one
// that its worker has not taken yet, so the next process to serve takes those rows before any of
// its own writes' rows.
func queueSearchItems(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	for _, id := range documents {
		if _, err := database.Pool.Exec(context.Background(), `insert into search_items_queue (kind, item_id) values ('document', $1)`, id); err != nil {
			t.Fatalf("queue the search row of %s: %v", id, err)
		}
	}
}

// searchQueueRead is what a search worker has left: the rows search_items_queue holds, and
// whether a document's search row holds a word.
type searchQueueRead struct {
	queued  int
	indexed bool
}

func readSearchQueue(t *testing.T, database *store.Store, artifactID, word string) searchQueueRead {
	t.Helper()
	var read searchQueueRead
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from search_items_queue),
		       exists (select 1 from search_items where kind = 'document' and id = $1 and strpos(text, $2) > 0)`,
		artifactID, word).Scan(&read.queued, &read.indexed); err != nil {
		t.Fatalf("read the search queue and the search row of %s: %v", artifactID, err)
	}
	return read
}

// repairUpload sends content as the document name of issue key through p as a page's repair
// upload is sent: the person's login, the page's Dispatch-Login, and the precondition naming the
// document's token where withBase is set, none otherwise. idempotency is the attempt's key, "" for
// none.
func repairUpload(t *testing.T, p *dispatchProcess, key, name, content string, withBase bool, idempotency string) httpAnswer {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	body := map[string]any{"name": name, "content": content}
	if withBase {
		body["precondition"] = p.uploadBase(t, artifacts, name)
	}
	header := asUser(dispatchTestLogin)
	header.Set(contracts.DispatchLoginHeader, dispatchTestLogin)
	if idempotency != "" {
		header.Set("Idempotency-Key", idempotency)
	}
	return p.send(t, http.MethodPost, artifacts, jsonBody(t, body), header)
}

// The rollback and the roll forward, server half. Through this tree's writers, alone on a database
// it migrated: a widened spec whose list cites the never-widened issue, a widened document an
// upload made, a document whose list an upload made and a later upload removed, a never-widened
// spec, and a spec whose list a page stored as a guarded part waiting for a predecessor it holds
// back. With a process of each build live, the head's process answers each page repair upload of a
// floored document, with and without a precondition, with the conflict naming the roll. The
// previous release then boots alone: its compaction folds the never-widened document's aged rows,
// which two later edits wrote; its search worker takes the queue row each document was left with
// and indexes a never-widened document it uploads; and its older client's writes, its edits route,
// an accepted suggestion and its repair upload change no floored document; the guarded part stays
// stored.
// This tree boots again: the widened spec is editable and coverage, references and search include
// its list; the predecessor lands the part; once the owed settlements are committed its compaction
// folds the floored documents with no guard refusal; and with no previous release live a page's
// unconditioned repair upload sent again under the previous release's key is refused, while an
// agent's is stored.
func TestTheRollback(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "a rollback to a release that cannot read the widened content")
	head := d.twoBuilds.startCurrent(t, rollbackEnv(time.Hour))
	awaitCreationRead(t, head, dispatchTestLogin, shownAllowed, holdBound(t, head), "with this tree alone")

	neverKey, neverID := d.document(t, head, "Never widened", deploySeed)
	widenedKey, widenedID := d.document(t, head, "A widened spec",
		"Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n- Listed for "+rollbackWord+", citing "+neverKey+".\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n")
	for _, words := range []string{"A first later edit.", "A second later edit."} {
		if answer := editsWrite(t, head, widenedID, []map[string]any{{"op": "insert", "after": "block:d1", "markdown": words}}); answer.status != http.StatusOK {
			t.Fatalf("a later edit of the widened spec: %s", answer)
		}
	}
	for _, words := range []string{"A first later edit of the never-widened spec.", "A second later edit of the never-widened spec."} {
		if answer := editsWrite(t, head, neverID, []map[string]any{{"op": "insert", "after": "block:d1", "markdown": words}}); answer.status != http.StatusOK {
			t.Fatalf("a later edit of the never-widened spec: %s", answer)
		}
	}
	made, uploadedID := uploadWrite(t, head, widenedKey, "widened-notes", deployWidenedSeed)
	if made.status != http.StatusCreated {
		t.Fatalf("the upload of a widened document: %s", made)
	}
	made, removedID := uploadWrite(t, head, widenedKey, "removed-notes", deployWidenedSeed)
	if made.status != http.StatusCreated {
		t.Fatalf("the upload of a document holding a list: %s", made)
	}
	if removed, _ := uploadWrite(t, head, widenedKey, "removed-notes", deploySeed); removed.status != http.StatusCreated {
		t.Fatalf("the upload that removes the list: %s", removed)
	}
	_, partID := d.document(t, head, "A guarded part", deploySeed)
	sender := writableDeployClient(t, head, "a head page", dispatchTestLogin, partID, d.head)
	const partWords = "Listed in a guarded part."
	predecessor, part := heldPart(t, crdt.EncodeStateAsUpdateV1(sender.document(), nil), 941, 942, "rollback-requirement",
		func(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int) { insertList(txn, holder, at, partWords) })
	sender.requireAcknowledged(t, sender.send(t, "the list's part", part))
	testwait.Until(t, "the part's markers, with the read that allowed it", func() (int, bool) {
		markers, read := guardedMarkers(t, d.database, partID)
		return read, markers > 0 && read == markers
	})
	floored := map[string]string{"the widened spec": widenedID, "the widened upload": uploadedID, "the document whose list was removed": removedID, "the document with the guarded part": partID}
	for what, id := range floored {
		// The guarded part's floor is judged by what the previous release does to the part
		// (guarded part kept), not here.
		if id != partID {
			requireFloor(t, d.database, id, what)
		}
	}

	previous := d.twoBuilds.startPrevious(t, rollbackEnv(time.Hour))
	awaitCreationRead(t, head, dispatchTestLogin, shownRoll, holdBound(t, head), "with the previous release live")
	t.Run("repair upload while mixed", func(t *testing.T) {
		for _, document := range []struct{ what, name, id string }{{"the widened upload", "widened-notes", uploadedID}, {"the document whose list was removed", "removed-notes", removedID}} {
			before := documentFingerprint(t, d.database, document.id)
			for _, withBase := range []bool{false, true} {
				answer := repairUpload(t, head, widenedKey, document.name, "Repaired.\n", withBase, "")
				requireCreationHeld(t, answer, shownRoll, "the head's answer to a page's repair upload of "+document.what)
			}
			if after := documentFingerprint(t, d.database, document.id); after != before {
				t.Fatalf("the refused repair uploads changed %s:\nbefore %s\nafter  %s", document.what, before, after)
			}
		}
	})
	stop(t, head, previous)

	before := map[string]string{}
	for _, id := range floored {
		before[id] = documentFingerprint(t, d.database, id)
	}
	ageForCompaction(t, d.database, neverID, widenedID, uploadedID, removedID, partID)
	if aged := agedRows(t, d.database, neverID); aged < 2 {
		t.Fatalf("the never-widened document holds %d aged rows, want more than one, so its compaction has rows to fold", aged)
	}
	queueSearchItems(t, d.database, neverID, widenedID, uploadedID, removedID, partID)
	previous = d.twoBuilds.startPrevious(t, rollbackEnv(time.Hour))
	const repairKey = "the-previous-release-repair"

	t.Run("the previous release's passes", func(t *testing.T) {
		// A bound, not the test's own give-up: a compaction the storage guard refuses never
		// folds, which is the failure a control looks for, and the steps after this one need the
		// binary's time. The previous release sweeps at its boot, ageForCompaction having freed
		// the hour, and its compaction queue retries a room it found busy within minutes.
		deadline := time.Now().Add(5 * time.Minute)
		aged := testwait.Until(t, "the previous release's compaction to fold the never-widened document", func() (int, bool) {
			aged := agedRows(t, d.database, neverID)
			return aged, aged <= 1 || time.Now().After(deadline)
		})
		if aged > 1 {
			t.Fatalf("the previous release left %d aged rows of the never-widened document unfolded after 5m", aged)
		}
	})

	t.Run("the previous release's search worker", func(t *testing.T) {
		made, notesID := uploadWrite(t, previous, neverKey, "never-notes", "# Never widened\n\nUploaded by the previous release: "+previousReleaseWord+".\n")
		if made.status != http.StatusCreated {
			t.Fatalf("the previous release's upload of a never-widened document: %s", made)
		}
		// A bound, not the test's own give-up: a queue row the storage guard keeps the worker from
		// taking stays at the head of the queue, and every batch that takes it fails.
		deadline := time.Now().Add(2 * time.Minute)
		read := testwait.Until(t, "the previous release's search worker to take every queue row", func() (searchQueueRead, bool) {
			read := readSearchQueue(t, d.database, notesID, previousReleaseWord)
			return read, (read.queued == 0 && read.indexed) || time.Now().After(deadline)
		})
		if read.queued != 0 || !read.indexed {
			t.Fatalf("after 2m the search-item queue holds %d rows, and the search row of the previous release's upload holds %s: %t; want no row left and the word held",
				read.queued, previousReleaseWord, read.indexed)
		}
	})

	t.Run("the previous release changes no floored document", func(t *testing.T) {
		for what, id := range map[string]string{"the widened spec": widenedID, "the widened upload": uploadedID} {
			older, refusal := tryDeployClient(t, previous, "an older client on "+what, dispatchTestLogin, id, d.older)
			switch {
			case refusal != "":
				t.Logf("the previous release did not take an older client's socket on %s: %s", what, refusal)
			case older.scope() != "read-write":
				t.Logf("the previous release admitted an older client on %s %q", what, older.scope())
			default:
				at := older.topLevelIndex(t, "requirement")
				root := older.root()
				older.send(t, "a deletion of the requirement", older.edit(t, "a deletion of the requirement", func(txn *crdt.Transaction) { root.Delete(txn, at, 1) }))
			}
			answer := previous.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits",
				jsonBody(t, map[string]any{"ops": []map[string]any{{"op": "delete", "block": "requirement"}}, "actor": rollActor()}), agentBearer())
			t.Logf("the previous release's edits route removing the widened block of %s: %s", what, answer)
		}
		suggested := previous.send(t, http.MethodPost, "/api/v1/issues/"+widenedKey+"/comments", jsonBody(t, map[string]any{
			"body": "A suggestion.", "anchor": map[string]any{"artifact": "spec", "quote": "We chose Friday."},
			"suggestion": map[string]string{"replace_with": "We chose Monday."},
		}), asUser(dispatchTestLogin))
		var comment struct {
			ID string `json:"id"`
		}
		if suggested.status == http.StatusCreated {
			decodeAnswer(t, suggested, &comment)
			accepted := previous.send(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", "{}", asUser(dispatchTestLogin))
			t.Logf("the previous release's accept of a suggestion on the widened spec: %s", accepted)
		} else {
			t.Logf("the previous release's suggestion on the widened spec: %s", suggested)
		}
		repaired := repairUpload(t, previous, widenedKey, "widened-notes", "Repaired by the previous release.\n", false, repairKey)
		t.Logf("the previous release's repair upload of the widened upload: %s", repaired)
		testwait.Span(t, readOnlyEditSettle, "the previous release answers each of these writes before its settlement "+
			"of the document, which runs in its own process after the answer, so no state shows that nothing more "+
			"will be stored; a change the previous release made would be stored within the span")
		for _, id := range []string{widenedID, uploadedID} {
			if after := documentFingerprint(t, d.database, id); after != before[id] {
				t.Errorf("the previous release changed %s:\nbefore %s\nafter  %s", id, before[id], after)
			}
		}
		if !strings.Contains(previous.Output.String(), store.StorageGuardRefused) {
			t.Errorf("the previous release's output names no refusal by the storage guard (%s)", store.StorageGuardRefused)
		}
	})

	t.Run("the document whose list was removed", func(t *testing.T) {
		older := writableDeployClient(t, previous, "an older client on the document whose list was removed", dispatchTestLogin, removedID, d.older)
		at := older.topLevelIndex(t, "requirement")
		root := older.root()
		older.send(t, "a deletion of the requirement", older.edit(t, "a deletion of the requirement", func(txn *crdt.Transaction) { root.Delete(txn, at, 1) }))
		testwait.Span(t, readOnlyEditSettle, "the previous release's room takes the frame and its store refuses the "+
			"append under the storage guard, which answers the page nothing, and the server runs in a process "+
			"of its own, so no state shows that the edit will never be stored; an append the store took would "+
			"be stored within the span")
		if after := documentFingerprint(t, d.database, removedID); after != before[removedID] {
			t.Fatalf("the previous release stored the older client's deletion:\nbefore %s\nafter  %s", before[removedID], after)
		}
	})

	t.Run("guarded part kept", func(t *testing.T) {
		older := writableDeployClient(t, previous, "an older client on the document with the guarded part", dispatchTestLogin, partID, d.older)
		older.send(t, "the predecessor", predecessor)
		testwait.Span(t, readOnlyEditSettle, "the previous release's room takes the frame and its store refuses the "+
			"append under the storage guard, which answers the page nothing, and the server runs in a process "+
			"of its own, so no state shows that the edit will never be stored; an append the store took would "+
			"be stored within the span")
		if markers, _ := guardedMarkers(t, d.database, partID); markers == 0 {
			t.Fatal("the store holds no marker of the guarded part after the previous release took its predecessor")
		}
		if after := documentFingerprint(t, d.database, partID); after != before[partID] {
			t.Fatalf("the previous release changed the document with the guarded part:\nbefore %s\nafter  %s", before[partID], after)
		}
	})
	stop(t, previous)

	head = d.twoBuilds.startCurrent(t, rollbackEnv(time.Second))
	t.Run("roll-forward-readers", func(t *testing.T) {
		if answer := editsWrite(t, head, widenedID, []map[string]any{{"op": "insert", "after": "block:d1", "markdown": "Edited after the roll forward."}}); answer.status != http.StatusOK {
			t.Fatalf("an edit of the widened spec after the roll forward: %s", answer)
		}
		awaitStored(t, d.database, widenedID, "Edited after the roll forward.")
		for _, reader := range []struct{ what, path, holds string }{
			{"coverage", "/api/v1/issues/" + widenedKey + "/coverage", rollbackWord},
			{"references", "/api/v1/artifacts/" + widenedID + "/references", neverKey},
			{"search", "/api/v1/search?q=" + rollbackWord, widenedID},
		} {
			testwait.Until(t, reader.what+" to include the widened content", func() (string, bool) {
				answer := head.send(t, http.MethodGet, reader.path, "", asReaderOfAsks(dispatchTestLogin))
				return answer.String(), answer.status == http.StatusOK && strings.Contains(string(answer.body), reader.holds)
			})
		}
	})

	t.Run("part-lands-after-roll-forward", func(t *testing.T) {
		landings := len(landingLines(t, head))
		c := writableDeployClient(t, head, "a head page after the roll forward", dispatchTestLogin, partID, d.head)
		c.requireAcknowledged(t, c.send(t, "the predecessor", predecessor))
		testwait.Until(t, "the guarded part to land", func() (string, bool) {
			text := head.documentText(t, partID)
			return text, strings.Contains(text, partWords)
		})
		if lines := awaitLandingLines(t, head, landings); len(lines) != 1 || lines[0].writer != "guarded part" {
			t.Fatalf("the head wrote the landing lines %v, want one of the guarded part", lines)
		}
	})

	t.Run("roll-forward-folds", func(t *testing.T) {
		folded := []string{widenedID, uploadedID, removedID}
		testwait.Until(t, "the head to commit the floored documents' owed settlements", func() (string, bool) {
			for _, id := range folded {
				if settlementOwed(t, d.database, id) {
					return id + " owes its settlement", false
				}
			}
			return "none owes its settlement", true
		})
		stop(t, head)
		ageForCompaction(t, d.database, folded...)
		head = d.twoBuilds.startCurrent(t, rollbackEnv(time.Second))
		testwait.Until(t, "the head's compaction to fold each floored document's old rows", func() (map[string]int, bool) {
			aged := map[string]int{}
			done := true
			for _, id := range folded {
				aged[id] = agedRows(t, d.database, id)
				done = done && aged[id] <= 1
			}
			return aged, done
		})
		if refusals := head.logLines(`"schema":"` + store.GuardRefusedSchema + `"`); len(refusals) > 0 {
			t.Fatalf("the head's own writes met the storage guard: %q", refusals)
		}
	})
	// The head roll-forward-folds starts ends with that step (cmdtest.Start kills a process as its
	// test ends), so the step after runs on a head started here.
	head = d.twoBuilds.startCurrent(t, rollbackEnv(time.Second))

	t.Run("resent repair after roll forward", func(t *testing.T) {
		resentBefore := documentFingerprint(t, d.database, uploadedID)
		answer := repairUpload(t, head, widenedKey, "widened-notes", "Repaired by the previous release.\n", false, repairKey)
		if held, conflict := creationHeldShown(answer); !conflict {
			t.Fatalf("a page's unconditioned repair upload sent again under the previous release's key: %s, want 409 CREATION_HELD", answer)
		} else {
			t.Logf("the refusal shows %s", shownText(held))
		}
		if after := documentFingerprint(t, d.database, uploadedID); after != resentBefore {
			t.Fatalf("the refused repair upload changed the widened upload:\nbefore %s\nafter  %s", resentBefore, after)
		}
		stored := head.send(t, http.MethodPost, "/api/v1/issues/"+widenedKey+"/artifacts",
			jsonBody(t, map[string]any{"name": "widened-notes", "content": "Replaced by an agent.\n", "actor": rollActor()}), agentBearer())
		if stored.status != http.StatusCreated {
			t.Fatalf("an agent's unconditioned replacement of the widened upload: %s, want it stored", stored)
		}
		awaitStored(t, d.database, uploadedID, "Replaced by an agent.")
	})
}
