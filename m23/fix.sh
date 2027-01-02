# fix.sh: on top of m23/head5b: the copy reads the unfinished kinds first, its test, and the number before the rule
set -eu
M=/legion/scratch/tmp/m23; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$M/indexf; P=packages/envoy/internal/dispatch/store
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
J=$(cat $M/head5b); git show $J:$P/refs_forms_owed_rule_migrations_test.go > $M/rule_test.go
git show $J:$P/migrations/20270101050002_refs_forms_owed_takes_waiting_texts.up.sql | cmp - $M/cand/20270101050002_refs_forms_owed_takes_waiting_texts.up.sql
python3 -I - <<'P'
p='/legion/scratch/tmp/m23/rule_test.go'; t=open(p).read()
a='beforeTheRefsFormsRule        = 20270101049999'; assert t.count(a)==1; t=t.replace(a,'beforeTheRefsFormsRule        = 20270101045899')
n='''func TestTheFormsQueueTakesTheLastBatchOfASeedThatEndsDuringTheCopy(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	seedCoreWithADefaultAssignee(t, database)
	fixture := writeOwedTexts(t, database)
	for _, statement := range append(deleteEach(queuesNoBuildDrains),
		`delete from refs_forms_owed`,
		`update refs_one_source_seed_cursor set done_at = now() where kind <> 'artifact'`,
		`create function end_the_seed() returns trigger language plpgsql as $$
		begin
			insert into refs_one_source_seed_owed (kind, id) select 'artifact', id from artifacts on conflict do nothing;
			update refs_one_source_seed_cursor set done_at = now() where kind = 'artifact';
			return null;
		end;
		$$`,
		`create trigger end_the_seed before insert on refs_forms_owed for each statement execute function end_the_seed()`,
	) {
		execFixture(t, t.Context(), database, "end the seed once the copy has read the queues", statement)
	}

	migrateThrough(t, database, refsFormsOwedTakesWaitingRows)

	assertOwedIn(t, database, "refs_forms_owed", owedSource{"artifact", fixture.document})
}

'''
b='func deleteEach(tables []string) []string {\n'; assert t.count(b)==1; open(p,'w').write(t.replace(b,n+b))
P
gofmt -l $M/rule_test.go
rm -f $GIT_INDEX_FILE; git read-tree $J
git update-index --cacheinfo 100644,$(git hash-object -w $M/rule_test.go),$P/refs_forms_owed_rule_migrations_test.go
git update-index --cacheinfo 100644,$(git hash-object -w $M/copy.new.sql),$P/migrations/20270101050002_refs_forms_owed_takes_waiting_texts.up.sql
K=$(git commit-tree $(git write-tree) -p $J -F $M/msgfix); [ ${#K} = 40 ]; echo $K > $M/headfix; git diff --stat $J $K | cat; echo "fixed $K"
