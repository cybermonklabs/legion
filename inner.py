"""inner.py <replay.json>: SQL that runs the comparison of one recent search of every kind and project, with the plan inside the function: its scans, sorts, workers and times."""
import json, sys
rows = [r for r in json.load(open(sys.argv[1])) if r['mode'] == 'meaning' and r['project'] == 'none' and r['kinds'] == 'all' and int(r['n']) < 1001]; row = max(rows, key=lambda r: r['as_of'])
print("load 'auto_explain'; set auto_explain.log_min_duration = 0; set auto_explain.log_nested_statements = on; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set auto_explain.log_settings = on; set auto_explain.log_timing = on; set client_min_messages = log;")
vector = '[' + ','.join(repr(float(v)) for v in row['vector']) + ']'
print("select model as model from public.embeddings where kind = 'issue' and embedding is not null limit 1 \\gset")
for turn in range(2):
    for kind in ('message_block', 'ask_part', 'issue'): print(f"select 'INNER row {row['n']}, {kind}, turn {turn + 1}', count(*) from public.search_texts_nearest('{kind}', :'model', '{row['as_of']}', null, '{vector}'::vector);")
