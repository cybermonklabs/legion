"""made-level.py <list> <folder> db=: brings z_places.documents_made level with the documents whose rows of words another trial changed (log-shape.py saves new versions into words_filled and documents_filled alone). The made words (zqk...) of each stay as they are. Then it compares every word and its places of these documents, and of one document in 97, between the list in documents_made and the rows in words_filled. CONTROL: one place of one word changed must be seen. It ends 1 if a document differs, 2 if it proves nothing."""
import os, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db']))
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', g.stderr[:300], flush=True); sys.exit(2)
    return g.stdout.strip()
psql("""drop table if exists z_places.made_changed; create table z_places.made_changed as
select m.artifact_id, f.words_no, f.number, f.created_at, m.words_no as was_no, f.search, (select string_agg(' ' || u.lexeme || ':' || array_to_string(u.positions, ','), '') from unnest(m.search) u where u.lexeme >= 'zqk' and u.lexeme < 'zql') as more
  from z_places.documents_made m join z_places.documents_filled f using (artifact_id) where f.number <> m.number or f.created_at <> m.created_at or pg_column_size(f.search) > pg_column_size(m.search);
analyze z_places.made_changed;""")
moved = psql('select count(*) from z_places.made_changed where words_no is distinct from was_no')
if moved != '0':  # a trial that gives each version a new number: the rows of the made words move with their document
    psql("update z_places.words_filled w set no = c.words_no from z_places.made_changed c where w.no = c.was_no and c.words_no is distinct from c.was_no and w.word >= 'zqk' and w.word < 'zql';"); print('NEW NUMBERS of their own:', moved, 'documents, the rows of their made words moved with them', flush=True)
print('CHANGED since the made copy was written:', psql('select count(*) from z_places.made_changed'), 'documents of', psql('select count(*) from z_places.documents_made'), flush=True)
psql("update z_places.documents_made m set search = (c.search::text || coalesce(c.more, ''))::tsvector, words_no = c.words_no from z_places.made_changed c where c.artifact_id = m.artifact_id; vacuum (analyze) z_places.documents_made;")
CHECK = """with d as (select m.words_no as no, {search} as search from z_places.documents_made m where m.words_no % 97 = 5 or m.words_no in (select words_no from z_places.made_changed)),
 h as (select w.no, count(*) as n, sum(hashtextextended(w.word || chr(1) || w.places, 7377)::numeric) as s from z_places.words_filled w where w.no = any(array(select no from d)) group by w.no),
 v as (select d.no, count(*) as n, sum(hashtextextended(u.lexeme || chr(1) || coalesce(array_to_string(u.positions[g:g + 63], ','), ''), 7377)::numeric) as s from d cross join lateral unnest(d.search) u cross join lateral generate_series(1, greatest(coalesce(array_length(u.positions, 1), 1), 1), 64) g group by d.no)
 select count(*) filter (where h.s is distinct from v.s or h.n is distinct from v.n), count(*) from h full join v using (no)"""
differ, looked = psql(CHECK.format(search='m.search')).split('\t'); one = psql('select min(words_no) from z_places.documents_made where words_no % 97 = 5')
seen, _ = psql(CHECK.format(search=f"case when m.words_no = {one} then m.search || 'zzcontrol:1'::tsvector else m.search end")).split('\t')
print(f'EVERY WORD AND ITS PLACES, list against rows: {differ} of {looked} documents differ | CONTROL, one word more in one document: {seen} differ', flush=True); psql('drop table z_places.made_changed')
if int(seen) != int(differ) + 1: print('PROVES NOTHING: the control was not seen'); sys.exit(2)
sys.exit(1 if differ != '0' else 0)
