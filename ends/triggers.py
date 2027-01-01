import collections, re, sys  # triggers.py <output of insert-cost.sql>: the time in the trigger for each kind's largest and median item
took, whole, k = collections.defaultdict(list), collections.defaultdict(list), None
for l in open(sys.argv[1], errors='replace'):
    if m := re.match(r'== (.*), run \d', l): k = m[1]
    if k and (m := re.search(r'Trigger search_text_versions_inserted.*?: time=([\d.]+)', l)): took[k].append(float(m[1]))
    if k and (m := re.search(r'Execution Time: ([\d.]+) ms', l)): whole[k].append(float(m[1]))
if not took: sys.exit('PROVES NOTHING: no trigger ran')
for k, v in took.items():
    v.sort(); w = sorted(whole[k]); print(f"{'HOLDS' if v[len(v) // 2] <= 50 else 'MISSES'} 50 ms by the median: {k}: trigger {v} ms, whole insert {w} ms")
