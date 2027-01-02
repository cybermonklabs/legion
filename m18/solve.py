import re, pathlib, shutil, sys

ROOT = pathlib.Path('/legion/scratch/tmp/m18')
R, X, S = ROOT / 'r', ROOT / 'x', ROOT / 's'
E = 'packages/envoy/'
I = E + 'internal/dispatch/'
HUNK = re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n', re.S)
out = {}


def load(path):
    if path not in out:
        src = R / path
        if not src.exists():
            src = X / path
        if not src.exists():
            src = ROOT / 'extra' / path
        out[path] = src.read_text()
    return out[path]


def hunks(path, *picks):
    text = load(path)
    found = HUNK.findall(text)
    assert len(found) == len(picks), (path, len(found), len(picks))
    it = iter(zip(found, picks))

    def one(_):
        (ours, _base, main), pick = next(it)
        if pick == 'ours':
            return ours
        if pick == 'main':
            return main
        return pick(ours, main) if callable(pick) else pick
    out[path] = HUNK.sub(one, text)


def sub(path, old, new, count=1):
    text = load(path)
    assert text.count(old) == count, (path, old[:90], text.count(old))
    out[path] = text.replace(old, new)


# --- refs/rebuild.go
p = I + 'refs/rebuild.go'
hunks(p,
      '''var (
	listOwedStatement = `
		select o.kind, o.id::text, o.enqueued_at from refs_forms_owed o
		where ` + formsRowListed + `
''',
      '''	listOwedAfterStatement = `
		select o.kind, o.id::text, o.enqueued_at from refs_forms_owed o
		where ` + formsRowListed + ` and (o.enqueued_at, o.kind, o.id) > ($2, $3, $4::uuid)
''',
      '''// CountOwed is how many rows of refs_forms_owed this build has to read. It leaves out a message's row, as
// the lists do: only the release before drains one, and a pass that counted it would never find the queue empty.
func CountOwed(ctx context.Context, q store.Queryer) (int, error) {
''',
      '''	if err := q.QueryRow(ctx, `select count(*) from refs_forms_owed where `+formsRowListed).Scan(&owed); err != nil {
		return 0, fmt.Errorf("count what refs_forms_owed owes an index: %w", err)
''')
sub(p, '''var formsRuleKnown = "rule <= " + strconv.Itoa(RefsFormsRule)
''', '''var (
	formsRuleKnown = "rule <= " + strconv.Itoa(RefsFormsRule)
	formsRowListed = formsRuleKnown + " and kind <> '" + string(ItemMessage) + "'"
)
''')

# --- refs/item_blocks.go
hunks(I + 'refs/item_blocks.go', '''	args := []any{i.itemID, i.revision, i.nextBlock, i.bodySHA256}
	if i.settleForms {
''')

# --- docs/refs_forms.go
sub(I + 'docs/refs_forms.go', 'case "comment", "ask", "message"', 'case "comment", "ask"')

# --- docs/block_index.go
hunks(I + 'docs/block_index.go',
      '''// blockIndexDocumentBatch is how many owed documents one block-index tick reads, and how many one
// pass of the forms duty indexes; blockIndexItemBatch how many comments and asks owed a block index
// of their own blocks the first reads, and how many rows of refs_forms_owed the second;
''',
      '''// (document_block_versions_owed, document_block_versions_store_owed, comment_block_state_owed,
// ask_block_state_owed), and the window arm's reads through the markers' own
// (document_block_versions_windows_owed, comment_block_state_windows_owed,
''',
      '''// own (RunObjectNodes); then one batch of the documents owed a block index past cursors.Documents
// (a document id; empty is the start), after those whose pass the tick before left unfinished
// (cursors.Unfinished), and one batch of the comments and asks owed a block index of their own
// blocks, oldest owed_at first (refs.IndexOwedItemBlocks), each in its own transaction and each
// under the item's owner lock, taken before it reads the item, so it waits for a write of that item
// rather than writing over the one that write planned - a direct post has no owner, so it takes the
// post's row instead (refs.LockCommentOwners), which keeps it apart from the forms drain of the
// post, and a document's pass reads before the lock and commits in batches (runBlockPass) - and
// then one batch of the owners whose embedding windows do not stand for their blocks (windowDrift)
// and one slice of the window owners whose whole-text embeddings rows the windows have replaced
// (retireWholeText). No arm lists a message: every stored message is a comment with the same id,
// which owes an index of its own text. The item blocks run before the windows, so an item that
// batch indexed - which leaves its windows to this arm (refs.ItemIndexing.Queue) - is windowed by
// this tick rather than the next. The documents are listed by keyset, so a document it skips never
// holds back the ones past it: the tick's Cursor moves past every document its batch lists,
// indexed, unfinished or not, and goes back to the start once a batch lists fewer than a full one,
// and the window and retirement arms walk their owners the same way. A document or an item it
// cannot index for a reason of its own is logged and left owed, so one never holds back the rest of
// its batch. liveAhead is the documents the calling loop's earlier ticks found live ahead, which
// this tick counts again without reading and keeps up to date.
''',
      'ours')

# --- store/timed_batch.go
hunks(I + 'store/timed_batch.go',
      '''// Three passes size their batches by it: the BM25 counts fill (FillBM25CountsWhen) and the release
// pass that gives the messages' search items to their comments (FileMovedPosts) against
// BM25CountsFillBatchTarget, and the search word counts walk (FillSearchWordCounts) against
// SearchWordCountsFillBatchTarget.
''')


# --- loadtest/seedfinish.go
def seedfinish(ours, main):
    o, m = ours.splitlines(True), main.splitlines(True)
    assert o[0].startswith('\tsqlBlockIndexTables') and o[1].startswith('\tsqlBlockIndexOwed') and m[2].startswith('\tsqlWindowsTables')
    assert len(o) == 3 and len(m) == 3
    owed = o[1].replace("kind <> 'artifact'", "kind not in ('artifact', 'message')")
    assert owed != o[1]
    return o[0] + owed + m[2]


hunks(E + 'loadtest/seedfinish.go', seedfinish)

# --- hnswfreeze/freezetest/seed.go
hunks(I + 'hnswfreeze/freezetest/seed.go',
      '''			not exists(select from refs_forms_owed where kind <> 'message') and not exists(select from search_items_queue),
			exists(select from text_tree_rebuild where version=$1 and done)`, pmdoc.DisplayTreeVersionNow()).Scan(&queues, &tree); err != nil {
''', 'ours')

# --- cmd/dispatch tests
p = E + 'cmd/dispatch/freeze_warm_test.go'


def checks(ours, main):
    print('FREEZE OURS', repr(ours), '\nFREEZE MAIN', repr(main))
    lines = [l.replace('"message_windows_empty", ', '').replace('"message_windows_empty",', '') for l in ours.splitlines(True)]
    return ''.join(l for l in lines if l.strip())


n = len(HUNK.findall(load(p)))
hunks(p, '''			and not exists(select from refs_forms_owed where kind <> 'message')
''', *[checks] * (n - 1))

hunks(E + 'cmd/dispatch/multiprocess_test.go', lambda ours, main: ours + ''.join(
    l for l in main.splitlines(True) if '"moved-posts"' in l))
hunks(E + 'cmd/dispatch/twobuild_excerpts_test.go', '', '')
p = E + 'cmd/dispatch/twobuild_worker_leases_test.go'
sub(p, '''	previousRefsFormsLease        = "refs-forms-result"
''', '''	previousRefsFormsLease        = "refs-forms-one-source"
	resultRefsFormsLease          = "refs-forms-result"
''')
sub(p, 'previousRefsFormsLease, storeRefsFormsLease,', 'previousRefsFormsLease, resultRefsFormsLease, storeRefsFormsLease,')

# --- api tests
p = I + 'api/tests/documents/item_blocks_test.go'
hunks(p, '''	owed := apitest.OweRefsForms(t, database, "comment", message.ID)
''', '''			if indexed, err := refs.ReindexOwed(t.Context(), database.Pool.Begin, apitest.OweRefsForms(t, database, "comment", older), apitest.TestOrigins); err != nil || !indexed {
				t.Fatalf("reindex the comment = %v (%v), want it indexed", indexed, err)
''')
p = I + 'api/tests/search/expert_press_trace_test.go'
hunks(p, lambda ours, main: ours.replace('expertPressSendName:          24 +', 'expertPressSendName:          33 +'))
assert 'expertPressSendName:          33 +' in out[p]
sub(I + 'api/tests/rest/item_row_owner_lock_test.go', 'refs.Owed{Queue: refs.RefsFormsOwed, Kind:', 'refs.Owed{Kind:')
sub(I + 'refs/owner_lock_test.go', 'Owed{Queue: RefsFormsOwed, Kind:', 'Owed{Kind:')

# --- BUILD files
hunks(I + 'docs/BUILD.bazel', '''        "//packages/envoy/internal/dispatch/upkeep",
''')
hunks(I + 'refs/BUILD.bazel', 'ours')
t = load(I + 'refs/BUILD.bazel')
assert 'refs_one_source' not in t, 'one-source file left in refs/BUILD.bazel'

# --- docs tests
hunks(I + 'docs/block_index_test.go', '''	if got := refsFrom(t, database, "comment", message); !reflect.DeepEqual(got, messageRefs) {
		t.Fatalf("the block index's tick changed the refs of the message's comment: %#v -> %#v", messageRefs, got)
''')
sub(I + 'docs/moved_owed_test.go', 'tick.OwedItemBlocks == 0 && tick.OwedItems == 0 && tick.OwedTexts == 0 && forms.OwedTexts == 0',
    'tick.OwedItemBlocks == 0 && forms.OwedTexts == 0')
sub(I + 'docs/refs_forms_drain_test.go', 'assertRef(t, database, "message", message, "ask", ask, refsGrammarWritten)',
    'assertRef(t, database, "comment", message, "ask", ask, refsGrammarWritten)')

# --- store tests
hunks(I + 'store/block_index_migrations_test.go', 'ours')
p = I + 'store/queue_trigger_owners_test.go'
hunks(p, '''		stored: "forms:comment:c2"},
	{name: "a message queues its forms and its comment's", function: "refs_forms_owe()",
		write:   `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'See CORE-2')`,
		stored:  "forms:message:e1",
		bridged: "forms:comment:e1 forms:message:e1"},
''', '')
p = I + 'store/refs_forms_migrations_test.go'
hunks(p, '''	twin, directTwin := fixture.twin(), fixture.directTwin()
	assertOwedIn(t, store, queue, document, scope, comment, ask, message, twin, directTwin)
''')
sub(p, '''	document, image, ask, comment, message, direct string
}
''', '''	document, image, ask, comment, message, direct string
}

func (f owedTextsFixture) twin() owedSource { return owedSource{"comment", f.message} }

func (f owedTextsFixture) directTwin() owedSource { return owedSource{"comment", f.direct} }
''')
p = I + 'docs/moved_window_marks_test.go'
sub(p, ' && index.Items == 0 {', ' {')
p = I + 'store/refs_forms_owed_rule_migrations_test.go'
sub(p, 'owed: "block:message:e1 grammar:message:e1"', 'owed: "block:comment:e1 block:message:e1 grammar:comment:e1 grammar:message:e1"', 2)
sub(p, '''		owedSource{"artifact", fixture.document}, owedSource{"ask", fixture.ask}, owedSource{"message", fixture.message})
''', '''		owedSource{"artifact", fixture.document}, owedSource{"ask", fixture.ask}, owedSource{"message", fixture.message},
		fixture.twin(), fixture.directTwin())
''')

# --- our copy migration owes a moved post's comment where the seed did not reach the messages
p = I + 'store/migrations/20270101050002_refs_forms_owed_takes_waiting_texts.up.sql'
sub(p, '''  -- names. Nothing seeds that queue from now on, so each text of a kind the seed did not finish is owed.
  insert into refs_forms_owed (kind, id)
  select text.kind, text.id from (
    select 'ask' as kind, id from asks
    union all
    select 'comment', id from comments
    union all
    select 'message', id from messages where issue_key is not null
    union all
    select 'artifact', a.id from artifacts a
    where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
  ) text
  where text.kind = any (array(select seed.kind from refs_one_source_seed_cursor seed where seed.done_at is null))
''', '''  -- names. Nothing seeds that queue from now on, so each text of a kind the seed did not finish is owed. A
  -- message is read as the comment with its id: the comments that stand are owed here, and a message whose
  -- comment the copy of the posts has not made yet hands its own row over when it is made.
  insert into refs_forms_owed (kind, id)
  select text.kind, text.id from (
    select 'ask' as seeded, 'ask' as kind, id from asks
    union all
    select 'comment', 'comment', id from comments
    union all
    select 'message', 'message', id from messages where issue_key is not null
    union all
    select 'message', 'comment', id from comments where moved
    union all
    select 'artifact', 'artifact', a.id from artifacts a
    where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
  ) text
  where text.seeded = any (array(select seed.kind from refs_one_source_seed_cursor seed where seed.done_at is null))
''')

# --- the schema of the release that drops the messages
p = I + 'store/testdata/dropped_schema.sql'
t = load(p)
for name in ('refs_decisions_forms_relay', 'refs_result_forms_relay', 'refs_store_forms_relay', 'refs_one_source_relay'):
    t, k = re.subn(r'create or replace function ' + name + r'\(\)\n.*?\nend;\n\$function\$;\n\n?', '', t, flags=re.S)
    assert k == 1, name
out[p] = t
sub(p, 'drop function if exists refs_decisions_forms_owe_inserted_message_block_refs();\n', '')

sub(I + 'store/queue_trigger_owners_test.go', """}

func queueSQL(""", """}

// storedByTheSet is what a write stores in a database of every migration, whose bridge makes a message's comment and
// copies what its message owes.
func storedByTheSet(stored, bridged string) string {
	return cmp.Or(bridged, stored)
}

func queueSQL(""")

# --- the counts of the queue leave out the rows that only the release before drains
for path, old, new, k in (
    (E + 'cmd/dispatch/memory_harness_test.go', '(select count(*) from refs_forms_owed),', "(select count(*) from refs_forms_owed where kind <> 'message'),", 1),
    (E + 'cmd/dispatch/stale_window_covers_test.go', 'not exists (select from refs_forms_owed)', "not exists (select from refs_forms_owed where kind <> 'message')", 1),
    (E + 'cmd/dispatch/twobuild_versions_test.go', '(select count(*) from refs_forms_owed),', "(select count(*) from refs_forms_owed where kind <> 'message'),", 1),
    (E + 'loadtest/replay.sh', "refs_forms_owed where kind <> 'artifact'", "refs_forms_owed where kind not in ('artifact', 'message')", 3),
    (E + 'loadtest/cluster/cluster.sh', "refs_forms_owed where kind <> 'artifact'", "refs_forms_owed where kind not in ('artifact', 'message')", 1),
    (E + 'loadtest/job/ask-comparison-run.sh', 'exists (select from refs_forms_owed)', "exists (select from refs_forms_owed where kind <> 'message')", 1),
    (E + 'ARCHITECTURE.md', """  The scopes of documents go to `refs_grammar_owed` too, where the release before this queue held them looks for them; this build writes that queue and never reads it.
""", """  The scopes of documents go to `refs_grammar_owed` too, where the release before this queue held them looks for them; this build writes that queue and never reads it.
  A message's row is for the release before alone: this build reads a message as the comment with its id, and leaves the message's row out of each list and count of the queue.
""", 1),
    ('scripts/e2e/docs/hnsw-freeze-seed.md', '- The reference queue, `refs_forms_owed`, is empty.', '- The reference queue, `refs_forms_owed`, holds no row but those of the kind `message`, which no current server drains.', 1),
):
    sub(path, old, new, k)

sub(E + 'cmd/dispatch/dropped_schema_test.go', """// forms-index settle, the path of refs_result_forms_relay, runs with no error; the head
""", """// forms-index settle runs with no error; the head
""")

if S.exists():
    shutil.rmtree(S)
for path, text in out.items():
    assert '<<<<<<<' not in text and '>>>>>>>' not in text and '|||||||' not in text, path
    dst = S / path
    dst.parent.mkdir(parents=True, exist_ok=True)
    dst.write_text(text)
print(len(out), 'files solved')
