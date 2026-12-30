"""gate.py <rows.json> <count.jsonl> <dir>: for the small database: rows that hold their load there, in three forms, to see what the counting of the real server makes of them:
as they are; with one asked for one text more than it finds, where a text of it counts twice; and with the same row asked for too many."""
import json, sys
from twice import counted_twice
rows, count, out = json.load(open(sys.argv[1])), {r['n']: r for r in map(json.loads, open(sys.argv[2]))}, sys.argv[3]
good = [r for r in rows if r['n'] in count and int(r['n']) <= 1000 and r['union_known'] and (c := count[r['n']])['status'] == 200 and (c['total'] or 0) >= r['matching'] and (c['total_by_words'] or 0) >= r['by_words'] and not (r['words_known'] and not r['by_words'] and c['total_by_words'])]
pick = [r for r in good if r['mode'] == 'meaning' and count[r['n']]['total'] >= 100 and count[r['n']]['total_by_words'] + r['found_by_meaning'] >= count[r['n']]['total'] + count[r['n']]['total'] // 50 + 2]
if not pick: sys.exit('PROVES NOTHING: no row of the small database has a text that counts twice')
one = min(pick, key=lambda r: count[r['n']]['total']); some = [one] + [r for r in good if r is not one][:9]; total = count[one['n']]['total']
for name, want in (('whole', one['matching']), ('one', total + 1), ('many', total + total // 50 + 2)): json.dump([dict(r, matching=want) if r is one else r for r in some], open(f'{out}/gate-{name}.json', 'w'))
print(f"GATE {len(some)} rows; row {one['n']} finds {total}: {count[one['n']]['total_by_words']} by words, {one['found_by_meaning']} by meaning; asked for {one['matching']}, {total + 1} and {total + total // 50 + 2}")
