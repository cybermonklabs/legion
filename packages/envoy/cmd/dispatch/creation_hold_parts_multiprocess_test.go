//go:build multiprocess

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// creationHoldPartSeed is a document that holds no widened content: a paragraph and a requirement.
const creationHoldPartSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n"

// creationHoldPart is, on a copy of state, a requirement a writer (client 911) puts at the
// document's start (predecessor), the list a second client (912) puts into it (part), and the
// writer's document holding both.
func creationHoldPart(t *testing.T, state []byte, text string) (predecessor, part []byte, writer *crdt.Doc) {
	t.Helper()
	writer = checkedPageCopy(t, state, 911)
	fragment := writer.GetXmlFragment("prosemirror")
	requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	predecessor = docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, 0, requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Parked.", nil)
	})
	maker := checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(writer, nil), 912)
	made := maker.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement)
	part = docspeer.Transact(maker, func(tx *crdt.Transaction) {
		list, item, itemParagraph, itemRun := crdt.NewYXmlElement("bullet_list"), crdt.NewYXmlElement("list_item"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		made.InsertElement(tx, made.Len(), list)
		list.InsertElement(tx, 0, item)
		item.InsertElement(tx, 0, itemParagraph)
		itemParagraph.InsertText(tx, 0, itemRun)
		itemRun.Insert(tx, 0, text, nil)
	})
	checkedPageApply(t, writer, part)
	return predecessor, part, writer
}

// A part stored through one process while creation is allowed, and caught up by the other
// process's room, lands there while creation is held, with the read that stored it on that
// process's landing line: D1 declares N+1 as the part is stored through A, B's room catches up the
// part's row, D1 then declares below N and a live process of the release before registers, and the
// predecessor, sent to B, lands the part on B, which stores it and writes one landing line naming
// D1 at N+1. On a second document, the reconnect's sync of a page that holds the predecessor and
// the part, sent to B's room that caught the part up, is stored, with no refusal and no kept edit.
func TestAPartCaughtUpByASecondProcessLandsThereWhileHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newCheckedPageStack(t)
	project := uniqueProjectKey(t, "HLD")
	s.pair.a.createProject(t, project, "Parts the creation hold judges")
	if _, err := s.pair.database.Pool.Exec(ctx, `insert into legion_settings (project, state_url, created_by) values ($1, 'https://daemon.example', '{"kind":"user","id":"alice"}')`, project); err != nil {
		t.Fatal(err)
	}
	declare := func(contract int) {
		t.Helper()
		if _, err := s.pair.database.Pool.Exec(ctx, `
			insert into legion_daemon_declarations (project, contract, declared_at, renewed_at) values ($1, $2, now(), now())
			on conflict (project) do update set contract = excluded.contract, declared_at = now(), renewed_at = now()`, project, contract); err != nil {
			t.Fatal(err)
		}
	}
	declare(creationhold.GateBlocksFromDispatch + 1)
	documentOf := func(title string) string {
		_, id := s.pair.a.createIssueIn(t, project, title, creationHoldPartSeed)
		return id
	}
	landing, reconnecting := documentOf("A part that lands on B"), documentOf("A reconnect's sync to B")

	type stored struct {
		predecessor, part []byte
		writer            *crdt.Doc
		onB               *statusPeer
	}
	parts := map[string]*stored{}
	for _, id := range []string{landing, reconnecting} {
		onB := openStatusPeer(t, s.pair.b, "carol", id)
		sender := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
		predecessor, part, writer := creationHoldPart(t, crdt.EncodeStateAsUpdateV1(sender.doc, nil), "Parked through A while allowed.")
		if answer := sender.answer(t, sendCheckedPageUpdate(t, sender, "the part", part, false)); answer != editAcknowledged {
			t.Fatalf("A answered the part %s, want acknowledged", answer)
		}
		testwait.Until(t, "the part's markers, with the read that allowed it", func() (int, bool) {
			var read int
			err := s.pair.database.Pool.QueryRow(ctx, `select count(read_at) from doc_guarded_ranges where artifact_id = $1`, id).Scan(&read)
			return read, err == nil && read > 0
		})
		// A later edit through A reaches B's page only once B's room has caught up past the part's row.
		after := sender.send(t, "Written after the part.")
		if answer := sender.answer(t, after); answer != editAcknowledged {
			t.Fatalf("A answered the edit after the part %s", answer)
		}
		testwait.Until(t, "B's page to receive the edit after the part", func() (bool, bool) {
			held := strings.Contains(onB.doc.GetXmlFragment("prosemirror").ToXML(), "Written after the part.")
			return held, held
		})
		parts[id] = &stored{predecessor: predecessor, part: part, writer: writer, onB: onB}
	}
	declare(creationhold.GateBlocksFromDispatch - 1)
	if _, err := s.pair.database.Pool.Exec(ctx, `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', 19, 19, (select max(owner_lock_protocol) from server_processes), now() + interval '1 hour')`); err != nil {
		t.Fatalf("register a live process of the release before: %v", err)
	}

	onB := parts[landing].onB
	if answer := onB.answer(t, sendCheckedPageUpdate(t, onB, "the predecessor", parts[landing].predecessor, true)); answer != editAcknowledged {
		t.Fatalf("B answered the predecessor %s, want acknowledged", answer)
	}
	requireCheckedPageOpen(t, onB, "the page on B that sent the predecessor")
	testwait.Until(t, "B to store the landed part", func() (bool, bool) {
		held := strings.Contains(s.pair.b.documentText(t, landing), "Parked through A while allowed.")
		return held, held
	})
	lines := s.pair.b.logLines("dispatch_first_widened_content", "guarded part")
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprint(creationhold.GateBlocksFromDispatch+1)) {
		t.Fatalf("B wrote the landing lines %q, want one of the guarded part naming D1 at %d", lines, creationhold.GateBlocksFromDispatch+1)
	}

	page := openStatusPeer(t, s.pair.b, "dave", reconnecting)
	sync := crdt.EncodeStateAsUpdateV1(parts[reconnecting].writer, nil)
	if answer := page.answer(t, sendCheckedPageUpdate(t, page, "the reconnect's sync", sync, true)); answer != editAcknowledged {
		t.Fatalf("B answered the reconnect's sync carrying the stored part %s, want acknowledged", answer)
	}
	requireCheckedPageOpen(t, page, "the reconnecting page on B")
	testwait.Until(t, "B to store the reconnect's part", func() (bool, bool) {
		held := strings.Contains(s.pair.b.documentText(t, reconnecting), "Parked through A while allowed.")
		return held, held
	})
}
