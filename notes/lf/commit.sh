set -eu; cd /legion/scratch/tmp/fd; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m; G=/legion/repos/github.com/cybermonklabs/legion/.git; P=packages/envoy/internal/dispatch/store; mkdir -p lg
python3 -I - <<'PY'
D='/legion/scratch/tmp/fd/'
rd=lambda f:open(D+f).read()
def one(s,a,b):
    assert s.count(a)==1,(s.count(a),a[:70]); return s.replace(a,b)
good="No such migration gives a lock back through a savepoint, since the test cannot see what it waits for after that.\n"
r=one(rd('lk/README.md'),"it opens with `lock table … nowait` for all of them, one statement for each mode, and the runner tries again after a refusal.\n","it opens with one `lock table … nowait` for all of them, in one mode, and the runner tries again after a refusal.\n"+good)
open(D+'lg/README.md','w').write(r)
l=one(rd('lk/lock_form_migrations.txt'),"""in one of the lock forms: one table under a
# lock_timeout of at most 3 s, or several at once with nowait. The test
""","""in one of the lock forms of README.md. The test
""")
open(D+'lg/lock_form_migrations.txt','w').write(l)
PY
cat > lg/msg <<'M'
test(envoy): a table replaced under its own name is no dropped one (INFRA-10507)

A migration that drops a busy table and makes a relation of the same name still stops the requests that read that name, so
the lock test counts the table as standing. Four more cases hold conditions of the test that no case held.

The guide says that a migration takes several tables in one statement and one mode, and that it gives no lock back.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
M
printf '%s\t%s\n' $P/migration_lock_forms_test.go lf/migration_lock_forms_test.go $P/migration_lock_forms_generator_test.go lf/migration_lock_forms_generator_test.go $P/README.md lg/README.md $P/testdata/lock_form_migrations.txt lg/lock_form_migrations.txt > lg/edits.tsv
A=$(cat lkc5); L=$(bash bin/mk.sh $A lg/edits.tsv lg/msg $A); bash bin/mk.sh $L lf/edits.tsv lf/msg $L > lfc3.new; mv lfc3.new lfc3
echo "points $L directory $(cat lfc3)"; git --git-dir=$G diff --stat $A $L | cat; git --git-dir=$G diff --stat $L $(cat lfc3) | cat; git --git-dir=$G diff $L $(cat lfc3) -- $P/README.md $P/testdata | grep '^[-+]' | cut -c1-200
