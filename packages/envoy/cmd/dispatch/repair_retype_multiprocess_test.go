//go:build multiprocess

package main

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const retypeWord = "retypeword"

func retypeSpec(name string) string {
	var spec strings.Builder
	for i := range 5 {
		fmt.Fprintf(&spec, "## Part %s-%d\n\nFirst %s%s%dfirst of the part.\n\nSecond %s%s%dsecond of the part.\n\n- item %s%s%done\n- item %s%s%dtwo\n\n",
			name, i, retypeWord, name, i, retypeWord, name, i, retypeWord, name, i, retypeWord, name, i)
	}
	return spec.String()
}

func retypeWords(text string) []string {
	var words []string
	for _, field := range strings.Fields(text) {
		if strings.Contains(field, retypeWord) {
			words = append(words, field)
		}
	}
	slices.Sort(words)
	return slices.Compact(words)
}

// retypeSame deletes each block that holds one of words and types the same Markdown again at once, in the same place.
func retypeSame(editor *docstest.Peer, within bool, words ...string) error {
	var fresh func(*pmdoc.Node) *pmdoc.Node
	fresh = func(node *pmdoc.Node) *pmdoc.Node {
		typed := &pmdoc.Node{Type: node.Type, Text: node.Text}
		for _, child := range node.Children {
			typed.Children = append(typed.Children, fresh(child))
		}
		return typed
	}
	var holding func(*pmdoc.Node, string) bool
	holding = func(node *pmdoc.Node, word string) bool { return strings.Contains(pmdoc.TextContent(node), word) }
	taken := map[string]*pmdoc.Node{}
	for _, word := range words {
		if err := rewriteDocument(editor, func(tree *pmdoc.Node) error {
			parent := tree
			index := slices.IndexFunc(parent.Children, func(n *pmdoc.Node) bool { return holding(n, word) })
			if index < 0 {
				return fmt.Errorf("no block holds %q", word)
			}
			if within {
				parent = parent.Children[index]
				index = slices.IndexFunc(parent.Children, func(n *pmdoc.Node) bool { return holding(n, word) })
			}
			old := parent.Children[index]
			taken[word] = fresh(old)
			parent.Children = slices.Delete(parent.Children, index, index+1)
			return nil
		}); err != nil {
			return err
		}
		if err := rewriteDocument(editor, func(tree *pmdoc.Node) error { return retypeInsert(tree, within, word, taken[word]) }); err != nil {
			return err
		}
	}
	return nil
}

// retypeInsert puts a block back where the order of the words puts it.
func retypeInsert(tree *pmdoc.Node, within bool, word string, node *pmdoc.Node) error {
	part := word[len(retypeWord) : strings.LastIndexAny(word, "0123456789")+1]
	heading := slices.IndexFunc(tree.Children, func(n *pmdoc.Node) bool {
		return n.Type == "heading" && strings.Contains(pmdoc.TextContent(n), part[:len(part)-1]+"-"+part[len(part)-1:])
	})
	if heading < 0 {
		return fmt.Errorf("no heading of the part %q", part)
	}
	offset := map[string]int{"first": 1, "second": 2}[word[strings.LastIndexAny(word, "0123456789")+1:]]
	if within {
		list := tree.Children[heading+3]
		at := 0
		if strings.HasSuffix(word, "two") {
			at = 1
		}
		list.Children = slices.Insert(list.Children, min(at, len(list.Children)), node)
		return nil
	}
	if offset == 0 {
		return fmt.Errorf("no place for %q", word)
	}
	tree.Children = slices.Insert(tree.Children, heading+offset, node)
	return nil
}

func retypeWindows(t *testing.T, db *store.Store, artifact string) (map[string]string, []string) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select coalesce(q.id, e.id), coalesce(q.text_snapshot, e.text_snapshot), coalesce(q.covers, e.covers)
		from (select * from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1) e
		full join (select * from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1) q using (kind, id)`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	var blocks []string
	var id, text string
	var covers []string
	if _, err := pgx.ForEachRow(rows, []any{&id, &text, &covers}, func() error {
		texts[id] = text
		blocks = append(blocks, covers...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(blocks)
	return texts, blocks
}

func retypeHeld(texts map[string]string) []string {
	all := make([]string, 0, len(texts))
	for _, text := range texts {
		all = append(all, text)
	}
	return retypeWords(strings.Join(all, " "))
}

func retypeMissing(want, held []string) []string {
	var missing []string
	for _, word := range want {
		if !slices.Contains(held, word) {
			missing = append(missing, word)
		}
	}
	return missing
}

const retypeSettled = `select ` + `not exists (select from document_block_versions where version is null or windows_owed_at is not null)
	and not exists (select from comment_block_state where owed_at is not null or windows_owed_at is not null)
	and not exists (select from search_upkeep_marks where source = any($1))
	and not exists (select from doc_settlements_pending)
	and (select marking and activated_at is not null from search_upkeep_state where id)`

const retypeRepaired = `select completed_at is not null from embedding_window_membership_repair where id`

func retypeSetUp(t *testing.T, names []string) (*dispatchPair, map[string]string) {
	t.Helper()
	pair := newPair(t)
	db := pair.database
	env := map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}
	pair.start(t, env)
	pair.a.createProject(t, "RTYP", "Retyped paragraphs")
	documents := map[string]string{}
	for _, name := range names {
		_, documents[name] = pair.a.createIssueIn(t, "RTYP", "Document "+name, retypeSpec(name))
	}
	waitForBlockIndex(t, db, "the documents to be indexed and windowed", retypeSettled, upkeep.OwnSources)
	waitForBlockIndex(t, db, "the first repair to complete", retypeRepaired)
	if artifact, ok := documents["empty"]; ok {
		editor := pair.openSyncedEditor(t, pair.b, "bob", artifact, pair.b.documentText(t, artifact))
		head := storedHead(t, pair, artifact)
		if err := rewriteDocument(editor, func(tree *pmdoc.Node) error {
			tree.Children = slices.Insert(tree.Children, 2, &pmdoc.Node{Type: "paragraph"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		pair.waitStoredPast(t, artifact, head, 10*time.Second, "the empty paragraph")
		waitForBlockIndex(t, db, "the empty paragraph to settle", retypeSettled, upkeep.OwnSources)
		var bare, empty int
		var readErr error
		fragment := editor.Doc.GetXmlFragment("prosemirror")
		testwait.Eventually(t, "the empty paragraph to have an ID in the editor", func() bool {
			empty = 0
			editor.Doc.Transact(func(txn *crdt.Transaction) {
				var tree *pmdoc.Node
				if tree, readErr = pmdoc.ReadInTransaction(txn, fragment); readErr == nil {
					bare = pmdoc.BlockIDRepairCount(tree)
					for _, child := range tree.Children {
						if child.Type == "paragraph" && len(child.Children) == 0 && child.ID() != "" {
							empty++
						}
					}
				}
			})
			return readErr == nil && bare == 0 && empty == 1
		})
		t.Logf("the settled document has %d empty paragraph with an ID, and %d blocks without one", empty, bare)
	}
	stop(t, pair.a, pair.b)
	upkeepExec(t, db, `create table test_repair_hold (what text primary key);
		create function test_hold_repair() returns trigger language plpgsql as $$ begin
			if exists (select from test_repair_hold where what = 'start') then raise exception 'the test holds the repair'; end if;
			if new.completed_at is not null and exists (select from test_repair_hold where what = 'end') then raise exception 'the test keeps the repair open'; end if;
			return new; end $$;
		create trigger test_hold_repair before update on embedding_window_membership_repair for each row execute function test_hold_repair();
		create table test_window_writes (at timestamptz default clock_timestamp(), xid xid8 default pg_current_xact_id(), op text, owner text, id text, text text);
		create function test_record_window() returns trigger language plpgsql as $$ begin
			if tg_op = 'DELETE' then insert into test_window_writes (op, owner, id) values (tg_table_name || ' ' || tg_op, split_part(old.id, '#', 1), old.id); return null; end if;
			insert into test_window_writes (op, owner, id, text) values (tg_table_name || ' ' || tg_op, split_part(new.id, '#', 1), new.id, new.text_snapshot); return null; end $$;
		create trigger test_record_window after insert or update or delete on embeddings for each row execute function test_record_window();
		create trigger test_record_window after insert or update or delete on embedding_queue for each row execute function test_record_window();
		create function test_record_settled() returns trigger language plpgsql as $$ begin
			insert into test_window_writes (op, owner) values ('repair settled', old.id::text); return null; end $$;
		create trigger test_record_settled after delete on embedding_window_membership_owed for each row execute function test_record_settled()`)
	upkeepExec(t, db, `update embedding_window_membership_repair set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default where id`)
	upkeepExec(t, db, `update embeddings set covers = array_replace(covers, covers[cardinality(covers)], 'obsolete') where kind = 'document_block' and cardinality(covers) > 1`)
	upkeepExec(t, db, `insert into test_repair_hold values ('start')`)
	return pair, documents
}

func retypeHistory(t *testing.T, db *store.Store, artifact string, missing []string) string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select format('%s xid %s %s %s repair=%s: %s', to_char(w.at, 'HH24:MI:SS.MS'), w.xid, w.op, split_part(w.id, '#', 2),
		exists (select from test_window_writes r where r.xid = w.xid and r.op = 'repair settled' and r.owner = w.owner), left(replace(w.text, E'\n', ' '), 260))
		from test_window_writes w where w.owner = $1 order by w.at desc limit 60`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("missing %v; its window writes, the newest first:\n%s", missing, strings.Join(lines, "\n"))
}

// TestTheRepairKeepsARetypedParagraph lets a person delete paragraphs and type the same words again in
// live documents, holds their settlement back, and then lets the server's own repair run.
func TestTheRepairKeepsARetypedParagraph(t *testing.T) {
	names := []string{"same", "twice", "item", "whole", "deleted", "added", "untouched", "empty"}
	pair, documents := retypeSetUp(t, names)
	db := pair.database
	const settleDelay = 15 * time.Second
	env := map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}
	pair.startSettling(t, env, settleDelay, settleDelay)
	before, editors := map[string]map[string]string{}, map[string]*docstest.Peer{}
	for _, name := range names {
		before[name], _ = retypeWindows(t, db, documents[name])
		if missing := retypeMissing(retypeWords(retypeSpec(name)), retypeHeld(before[name])); len(missing) != 0 {
			t.Fatalf("%s misses %v before the repair", name, missing)
		}
		if edited := name != "untouched" && name != "empty"; edited {
			editors[name] = pair.openSyncedEditor(t, pair.b, "bob", documents[name], pair.b.documentText(t, documents[name]))
		}
	}
	word := func(name, rest string) string { return retypeWord + name + rest }
	edits := map[string]func() error{
		"same": func() error { return retypeSame(editors["same"], false, word("same", "2second")) },
		"twice": func() error {
			return retypeSame(editors["twice"], false, word("twice", "1first"), word("twice", "3second"))
		},
		"item": func() error { return retypeSame(editors["item"], true, word("item", "2two")) },
		"whole": func() error {
			return retypeSame(editors["whole"], false, word("whole", "4first"), word("whole", "4second"))
		},
		"deleted": func() error { deleteParagraph(t, editors["deleted"], word("deleted", "2second")); return nil },
		"added": func() error {
			return rewriteDocument(editors["added"], func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "A new " + word("added", "9new") + " paragraph."}}})
				return nil
			})
		},
	}
	edited := time.Now()
	for _, name := range names {
		if edits[name] == nil {
			continue
		}
		if err := edits[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		waitForSettlementOwed(t, db, documents[name], true)
	}
	for _, name := range []string{"same", "twice", "item", "whole"} {
		var bare int
		var readErr error
		fragment := editors[name].Doc.GetXmlFragment("prosemirror")
		editors[name].Doc.Transact(func(txn *crdt.Transaction) {
			var tree *pmdoc.Node
			if tree, readErr = pmdoc.ReadInTransaction(txn, fragment); readErr == nil {
				bare = pmdoc.BlockIDRepairCount(tree)
			}
		})
		if readErr != nil || bare == 0 {
			t.Fatalf("%s: %d blocks without an ID, %v: this case proves nothing", name, bare, readErr)
		}
		_, stored, _ := latestVersion(t, db, documents[name])
		testwait.Eventually(t, name+"'s live text to equal the stored version again", func() bool { return pair.a.documentText(t, documents[name]) == stored })
	}
	upkeepExec(t, db, `delete from test_repair_hold`)
	released := time.Now()
	t.Logf("the repair may run %s after the first edit; the typed blocks have no ID in the editors", released.Sub(edited).Round(time.Millisecond))
	pending := func(name string) bool {
		return upkeepSQLBool(t, db, `select exists (select from doc_settlements_pending where artifact_id = $1::uuid)`, documents[name])
	}
	owed := func(name string) bool {
		return upkeepSQLBool(t, db, `select exists (select from embedding_window_membership_owed where kind = 'document' and id = $1::uuid and reason is null)`, documents[name])
	}
	reported := map[string]bool{}
	for time.Since(released) < 8*time.Second {
		upkeepExec(t, db, `select pg_notify('dispatch_test_block_index', '')`)
		for _, name := range names {
			texts, _ := retypeWindows(t, db, documents[name])
			want := retypeWords(retypeSpec(name))
			if missing := retypeMissing(want, retypeHeld(texts)); len(missing) != 0 && !reported[name] {
				reported[name] = true
				t.Errorf("%s lost a paragraph %s after the repair began, settlement pending %t: %s", name, time.Since(released).Round(time.Millisecond), pending(name), retypeHistory(t, db, documents[name], missing))
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	seeded := upkeepSQLBool(t, db, `select seed_kind = 4 from embedding_window_membership_repair where id`)
	for _, name := range names {
		t.Logf("8 s after the repair began: %s owed %t, settlement pending %t", name, owed(name), pending(name))
	}
	if !seeded || owed("untouched") || owed("empty") {
		t.Errorf("the repair did not run while the settlements waited: seeded %t, untouched owed %t, empty owed %t", seeded, owed("untouched"), owed("empty"))
	}
	waitForBlockIndex(t, db, "every settlement, index and window pass to end", retypeSettled, upkeep.OwnSources)
	waitForBlockIndex(t, db, "the repair to complete", retypeRepaired)
	retypeJudge(t, pair, documents, names)
}

func retypeJudge(t *testing.T, pair *dispatchPair, documents map[string]string, names []string) {
	t.Helper()
	db := pair.database
	for _, name := range names {
		var reason string
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select coalesce(reason, 'no reason yet') from embedding_window_membership_owed where kind = 'document' and id = $1::uuid), '')`, documents[name]).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if reason != "" {
			t.Errorf("the repair left %s listed: %s", name, reason)
		}
	}
	if upkeepSQLBool(t, db, `select exists (select from embedding_window_membership_owed)`) {
		t.Error("the repair left an owner listed")
	}
	after := map[string]map[string]string{}
	for _, name := range names {
		texts, blocks := retypeWindows(t, db, documents[name])
		after[name] = texts
		live := pair.a.documentText(t, documents[name])
		if missing := retypeMissing(retypeWords(live), retypeHeld(texts)); len(missing) != 0 {
			t.Errorf("%s has no window of a paragraph of its text at the end: %s", name, retypeHistory(t, db, documents[name], missing))
		}
		if slices.Contains(blocks, "obsolete") {
			t.Errorf("%s keeps a wrong block ID at the end: %v", name, blocks)
		}
	}
	upkeepExec(t, db, `update document_block_versions set windows_owed_at = now()`)
	waitForBlockIndex(t, db, "every document to be windowed anew", retypeSettled, upkeep.OwnSources)
	for _, name := range names {
		anew, _ := retypeWindows(t, db, documents[name])
		if fmt.Sprint(anew) != fmt.Sprint(after[name]) {
			t.Errorf("%s: newly written windows differ from those the repair left:\nanew  %v\nafter %v", name, anew, after[name])
		}
	}
}

// TestTheRepairKeepsRetypedParagraphsUnderChance lets eight people delete and retype paragraphs at
// random moments while the repair lists and settles their documents again and again.
func TestTheRepairKeepsRetypedParagraphsUnderChance(t *testing.T) {
	names := []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh"}
	pair, documents := retypeSetUp(t, names)
	db := pair.database
	const settleDelay = 1200 * time.Millisecond
	env := map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}
	pair.startSettling(t, env, settleDelay, settleDelay)
	upkeepExec(t, db, `insert into test_repair_hold values ('end')`)
	upkeepExec(t, db, `delete from test_repair_hold where what = 'start'`)
	until := time.Now().Add(60 * time.Second)
	var people sync.WaitGroup
	var mu sync.Mutex
	edits := 0
	for i, name := range names {
		editor := pair.openSyncedEditor(t, []*dispatchProcess{pair.a, pair.b}[i%2], "bob", documents[name], pair.b.documentText(t, documents[name]))
		people.Add(1)
		go func() {
			defer people.Done()
			random := rand.New(rand.NewSource(int64(7301 + i)))
			for time.Now().Before(until) {
				part := random.Intn(5)
				var err error
				switch random.Intn(3) {
				case 0:
					err = retypeSame(editor, false, fmt.Sprintf("%s%s%dfirst", retypeWord, name, part))
				case 1:
					err = retypeSame(editor, false, fmt.Sprintf("%s%s%dsecond", retypeWord, name, part))
				case 2:
					err = retypeSame(editor, true, fmt.Sprintf("%s%s%dtwo", retypeWord, name, part))
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
					return
				}
				mu.Lock()
				edits++
				mu.Unlock()
				time.Sleep(time.Duration(200+random.Intn(3500)) * time.Millisecond)
			}
		}()
	}
	rounds := 0
	for time.Now().Before(until) {
		upkeepExec(t, db, `insert into embedding_window_membership_owed (kind, id) select 'document', id::uuid from unnest($1::text[]) id on conflict do nothing`,
			func() (ids []string) {
				for _, id := range documents {
					ids = append(ids, id)
				}
				return ids
			}())
		upkeepExec(t, db, `select pg_notify('dispatch_test_block_index', '')`)
		rounds++
		time.Sleep(60 * time.Millisecond)
	}
	people.Wait()
	upkeepExec(t, db, `delete from test_repair_hold`)
	waitForBlockIndex(t, db, "every settlement, index and window pass to end", retypeSettled, upkeep.OwnSources)
	waitForBlockIndex(t, db, "the repair to complete", retypeRepaired)
	var settled, beside int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) filter (where op = 'repair settled'), count(distinct xid) filter (where op <> 'repair settled') from test_window_writes`).Scan(&settled, &beside); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d paragraphs deleted and typed again, %d listings, %d documents settled by the repair, %d transactions wrote windows", edits, rounds, settled, beside)
	if edits < 60 || settled < 60 {
		t.Errorf("only %d edits and %d repairs: too few to prove anything", edits, settled)
	}
	retypeJudge(t, pair, documents, names)
}
