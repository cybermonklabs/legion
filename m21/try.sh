set -u
DB=i10507_impl8_copy; B="${LEGION_TEST_PG_DSN}"; Q="select 1"
psql "$B" -qXc "drop database if exists $DB" -c "create database $DB" >/dev/null; U=$(python3 -I -c "
import sys,urllib.parse as u
p=u.urlsplit(sys.argv[1]); print(u.urlunsplit((p.scheme,p.netloc,'/'+sys.argv[2],p.query,'')))" "$B" "$DB")
for v in old new; do
  echo "== $v"
  { echo "begin;"
    for q in refs_grammar_owed block_grammar_owed refs_decisions_forms_owed refs_decisions_forms_seed_owed refs_store_forms_owed refs_result_forms_owed refs_one_source_owed refs_one_source_seed_owed refs_forms_owed; do echo "create table $q (kind text not null, id uuid not null, enqueued_at timestamptz not null default now(), primary key (kind, id));"; done
    echo "create table refs_one_source_seed_cursor (kind text primary key, done_at timestamptz); insert into refs_one_source_seed_cursor select k, now() from unnest(array['ask','comment','message','artifact']) k;"
    echo "create table asks (id uuid); create table comments (id uuid, moved boolean); create table messages (id uuid, issue_key text); create table artifacts (id uuid); create table artifact_versions (artifact_id uuid, markdown text);"
    echo "insert into comments values ('00000000-0000-4000-8000-0000000000c2', true);"
    echo "insert into refs_one_source_seed_owed (kind, id) values ('message','00000000-0000-4000-8000-0000000000c2'), ('message','00000000-0000-4000-8000-0000000000e9');"
    cat $v.sql
    echo "select kind || ':' || right(id::text, 2) as owed from refs_forms_owed order by 1; rollback;"
  } | psql "$U" -qXAt -v ON_ERROR_STOP=1 2>&1 | grep -v '^$'
done
psql "$B" -qXc "drop database $DB"
