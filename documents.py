"""documents.py <dsn>: fills the table of documents up to production's number, by documents.sql, before anything is planted. A second call adds nothing."""
import os, subprocess, sys
dsn, share, want = sys.argv[1], float(os.environ.get('REACH_SCALE', 1)), 158_715; K = os.path.dirname(os.path.abspath(__file__))
def sql(text):
    done = subprocess.run(['psql', dsn, '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t'], input=text, capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:500]}')
    return [line.split('\t') for line in done.stdout.splitlines() if line.strip()]
have = int(sql('select count(*) from public.document_search;')[0][0]); extra = round(want * share) - have
if extra <= 0: print(f'DOCUMENTS {have}, nothing to add'); sys.exit(0)
index = [i[0] for i in sql("select indexdef from pg_indexes where schemaname = 'public' and tablename = 'document_search' and indexdef ilike '%using gin%';")]
text = open(f'{K}/documents.sql').read()
for name, value in dict(extra=str(extra), drop=' '.join(f'drop index public.{i.split()[2]};' for i in index), create='; '.join(index)).items(): text = text.replace('{' + name + '}', value)
for line in sql(text): print('DOCUMENTS', *line)
