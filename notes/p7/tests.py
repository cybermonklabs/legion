D='/legion/scratch/tmp/fd/p7/n/'
def put(s,old,new):
    assert s.count(old)==1,(s.count(old),old[:90]); return s.replace(old,new)
s=open(D+'base_message_index.go').read()
s=put(s,"""// what the base's write settles for the message in the same writes: its row of the whole
// grammar's queue (refs_grammar_owed), which the base's reconciliation of the message's own
// references settles, and its rows of the forms' queues, refs_forms_owed first and then the
// queues a delete from it relays into. A body equal to the one last indexed writes no block.
""","""// what the base's write settles for the message in the same writes: its rows of refs_forms_owed
// first, and then those of the base's other queues of references that stand in w
// (standingQueues). A body equal to the one last indexed writes no block.
""")
s=put(s,"""		with grammar as (delete from refs_grammar_owed where kind = 'message' and id = $1::uuid),
		     forms as (delete from refs_forms_owed where kind = 'message' and id = $1::uuid)
""","""		with forms as (delete from refs_forms_owed where kind = 'message' and id = $1::uuid)
""")
a=s.index("	return exec(\"settle the relayed forms queues\""); b=s.index("}\n",a)+2
s=s[:a]+"""	queues, err := standingQueues(ctx, w, "refs_grammar_owed", "refs_decisions_forms_seed_owed", "refs_decisions_forms_owed",
		"refs_store_forms_owed", "refs_result_forms_owed")
	if err != nil {
		return err
	}
	for _, queue := range queues {
		if err := exec("settle "+queue, `delete from `+queue+` where kind = 'message' and id = $1::uuid`, id); err != nil {
			return err
		}
	}
	return nil
}

// standingQueues returns those of the base's queues of references that w's schema has, in the order
// given: a later migration drops each of them but refs_forms_owed.
func standingQueues(ctx context.Context, w BaseMessageWriter, queues ...string) ([]string, error) {
	rows, err := w.Query(ctx, `
		select name from unnest($1::text[]) with ordinality as queue (name, place)
		where to_regclass('public.' || name) is not null order by place`, queues)
	if err != nil {
		return nil, fmt.Errorf("read which queues of references stand: %w", err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which queues of references stand: %w", err)
	}
	return standing, nil
}
"""+s[b:]
open(D+'x.base_message_index.go','w').write(s)
m=open(D+'message_shapes.go').read()
a=m.index("	w.exec(\"the mark of block_grammar_owed\""); last="	w.exec(\"the mark of refs_one_source_seed_owed\""
b=m.index("\n",m.index(last))+1
m=m[:a]+"""	queues, err := standingQueues(w.ctx, w.database.Pool, "block_grammar_owed", "refs_grammar_owed", "refs_forms_owed",
		"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_result_forms_owed", "refs_store_forms_owed",
		"refs_one_source_owed", "refs_one_source_seed_owed")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, queue := range queues {
		w.exec("the mark of "+queue, `insert into `+queue+` (kind, id) values ('message', $1) on conflict do nothing`, owed)
	}
"""+m[b:]
open(D+'x.message_shapes.go','w').write(m)
c=open(D+'release_one_capture.go').read()
for q in ("refs_grammar_owed","block_grammar_owed","refs_decisions_forms_owed","refs_result_forms_owed","refs_store_forms_owed","refs_decisions_forms_seed_owed","refs_one_source_owed","refs_one_source_seed_owed"):
    lines=[l for l in c.splitlines(True) if l.startswith('\t"%s":'%q)]; assert len(lines)==1,q
    c=c.replace(lines[0],'')
open(D+'x.release_one_capture.go','w').write(c)
t=open(D+'moved_posts_copy_test.go').read()
a=t.index("	marks := `select count(*) from (select kind, id from block_grammar_owed"); b=t.index("	thread := shapes[storetest.ShapeReplyToAReply]",a)
t=t[:a]+"""	const marks = `select count(*) from refs_forms_owed where kind = 'comment' and id = $1`
	if owed := queryOne[int](t, ctx, database, "the owed marks", marks, shapes[storetest.ShapeOwedMark][0]); owed == 0 {
		t.Error("refs_forms_owed does not owe the comment of the message that every queue owes")
	}
"""+t[b:]
open(D+'x.moved_posts_copy_test.go','w').write(t)
