"""copyread.py <replay.json> <dsn>: 1 where the rounded copy is not ready, or where the vector of one search may not read it"""
import json, subprocess, sys
rows = [r for r in json.load(open(sys.argv[1])) if r.get('vector')]
sql = "create temp table q (n text, v public.vector);\ncopy q from stdin;\n" + ''.join(f"{r['n']}\t[{','.join(map(str, r['vector']))}]\n" for r in rows) + r"""\.
select concat_ws(' ', 'ready', public.search_vectors_ready(), '| set ready', f.ready, 'paused', f.paused, 'the triggers of now', f.triggers is not distinct from public.search_vectors_triggers()) from public.search_vectors_fill f;
select concat_ws(' ', k, 'may be read by', count(*) filter (where public.search_vectors_hold(k, v)), 'of', count(*)) from q, unnest(array['ask_part', 'issue', 'message_block']) k group by k order by k;
"""
done = subprocess.run(['psql', sys.argv[2], '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=sql, text=True, capture_output=True); said = done.stdout.strip().split('\n')
print(' | '.join(said), done.stderr.strip()[:200])
sys.exit(not (done.returncode == 0 and len(rows) > 0 and len(said) == 4 and said[0].startswith('ready t ') and all(s.endswith(f'may be read by {len(rows)} of {len(rows)}') for s in said[1:])))
