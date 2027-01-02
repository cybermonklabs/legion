"""lanesteps.py <lane.jsonl> <records.tsv> <out.tsv>: keeps the server's own records of that lane's searches, and says for each server and pass how many took their second connection. 1 where a server asks for one and never gets it: that is not how the program runs"""
import collections, json, statistics as st, sys
reads = {}
for one in map(json.loads, open(sys.argv[1])):
    if one.get('search'): reads[one['search']] = one
held = collections.defaultdict(lambda: collections.defaultdict(list)); waits = collections.defaultdict(list); known = collections.Counter(); bad = 0
with open(sys.argv[3], 'w') as out:
    for line in open(sys.argv[2]):
        id, shape, total, embed, steps = line.rstrip('\n').split('\t')
        if id not in reads: continue
        out.write(line); one = reads[id]; known[one['server']] += 1
        for step in (json.loads(steps.replace('\\\\', '\\')) if steps not in ('', '\\N') else []):
            if step['name'] == 'second_connection': held[one['server']][one['turn']].append(step['outcome'])
            if step['name'] == 'meaning_slot': waits[one['server']].append(step['us'] / 1000)
for server in sorted({one['server'] for one in reads.values()}):
    asked = sum(one['server'] == server for one in reads.values()); print(f'STEPS {server}: {known[server]} of {asked} searches have their record'); passes = held[server]
    if known[server] < .98 * asked: print(f'PROVES NOTHING: {asked - known[server]} searches of {server} have no record, so nothing is known of their second connection'); bad = 1
    if waits[server]: print(f"STEPS {server}: {len(waits[server])} searches stood in line for a place, median {st.median(waits[server]):.0f} ms, longest {max(waits[server]):.0f} ms")
    if not passes: print(f'STEPS {server}: no search asks for a second connection'); continue
    for turn in sorted(passes): print(f"STEPS {server} pass {turn}: second connection " + ', '.join(f'{outcome} {count}' for outcome, count in sorted(collections.Counter(passes[turn]).items())))
    got = sum(outcome == 'ok' for turn in passes for outcome in passes[turn] if turn)
    want = sum(len(passes[turn]) for turn in passes if turn)
    if got and got < .9 * want: print(f'LOOK: only {got} of {want} searches of {server} got their second connection in the counted passes')
    if not got: print(f'PROVES NOTHING: no search of {server} got its second connection in a counted pass'); bad = 1
sys.exit(bad)
