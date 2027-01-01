"""fiverule.py <replay.json> <five.jsonl> <blocks-five.tsv> <records- prefix> <first> <other>: judges a lane that asks all searches at five at a time and none alone.
The other side holds if (1) each of its answers is the first side's, in every counted pass, (2) p95 over every search asked is lower on it in at least 10 of the 12 counted passes, and (3) no search is slower on it in at least 11 of the 12 passes and also by over 5 in 100 at the median of the passes' shares. A read that fails, is degraded or is missing is not the same answer.
The lane counts only if no more than 1 in 100 reads of either side waited for a meaning slot, by the server's own record of each search, and VOID (lines '<five|both> TAB <reason>') names no reason. A lane that does not count gives no verdict."""
import collections, json, math, os, statistics as st, sys
rows = {str(x['n']): x for x in json.load(open(sys.argv[1]))}; five = [json.loads(l) for l in open(sys.argv[2])]; blocks, prefix, first, other = sys.argv[3:7]; P = int(os.environ.get('PASSES', 12))
at = lambda v, q: sorted(v)[max(0, math.ceil(q * len(v)) - 1)] if v else math.nan; fine = lambda x: x['status'] == 200 and not x['degraded']; took = lambda x: x['ms'] if x['status'] == 200 else max(10000, x['ms'])
void = [l.rstrip('\n').split('\t')[1] for l in (open(os.environ['VOID']) if os.path.exists(os.environ.get('VOID', '')) else []) if l.split('\t')[0] in ('five', 'both')]; wrong = [l.rstrip('\n').split('\t')[1] for l in (open(os.environ['VOID']) if os.path.exists(os.environ.get('VOID', '')) else []) if l.split('\t')[0] == 'wrong']
held = {(x['server'], x['turn'], str(x['n'])): x for x in five}; asked = sorted({str(x['n']) for x in five}, key=int); passes = range(1, P + 1)
if len(held) != len(five): void.append('a read stands twice')
if set(asked) != set(rows): void.append(f'{len(asked)} searches were asked of {len(rows)}')
gone = [(s, t, n) for s in (first, other) for t in range(P + 1) for n in rows if (s, t, n) not in held]
if gone: void.append(f'{len(gone)} reads are missing, such as {gone[0]}')
if P != 12: void.append(f'{P} passes, and the rule wants 12')
orders = {(s, t): [n for _, n in sorted((x.get('place', -1), str(x['n'])) for x in five if x['server'] == s and x['turn'] == t)] for s in (first, other) for t in range(P + 1)}
if any('place' not in x for x in five): void.append('the order of the passes was not recorded')
elif any(orders[first, t] != orders[other, t] for t in range(P + 1)) or len({tuple(orders[first, t]) for t in range(P + 1)}) != P + 1: void.append('the passes do not each have a new order that is the same for both sides')
else: print(f'ORDERS: {P + 1} passes, each with an order of its own, the same for both sides')
for s in (first, other):
    waits, lost, mine = {}, 0, [x for x in five if x['server'] == s and x['turn']]; steps = {}
    for line in open(f'{prefix}{s}.tsv'):
        id, _, _, _, said = line.rstrip('\n').split('\t'); steps[id] = [] if said in ('', '\\N') else json.loads(said.replace('\\\\', '\\'))
    for x in mine:
        if x['search'] not in steps: lost += 1; continue
        w = [y['us'] / 1000 for y in steps[x['search']] if y['name'] == 'meaning_slot']
        if w: waits[x['turn'], x['n']] = sum(w)
    print(f"SLOTS {s}: {len(waits)} of {len(mine)} reads waited for a meaning slot, longest {max(waits.values(), default=0):.0f} ms; {lost} reads have no record")
    if len(waits) + lost > .01 * len(mine): void.append(f'{len(waits)} reads of {s} waited for a slot and {lost} have no record, of {len(mine)}: more than 1 in 100')
v = collections.defaultdict(dict); [v[l[1]].update({l[0]: [int(a) for a in l[2:]]}) for l in (x.rstrip('\n').split('\t') for x in open(blocks))]
for db, x in v.items():
    if len(x) == 2: got, had = (x['last'][i] - x['first'][i] for i in (0, 1)); print(f"BLOCKS {db[6:]}, counted passes: {got:,} from outside the shared buffers, {had:,} found in them, {got / max(got + had, 1):.4%} from outside{'' if got <= .001 * (got + had) else ': MORE THAN 1 IN 1,000'}")
real = lambda n: int(n) <= 166
for s in (first, other):
    for what, some in (('the recorded searches alone', real), ('with those that name an issue as production mixes them', lambda n: real(n) or 'mix' in rows[n]), ('all', lambda n: True), ('the recorded ones without 35', lambda n: real(n) and n != '35'), ('the recorded ones without 24 and 35', lambda n: real(n) and n not in ('24', '35'))):
        r = [x for x in five if x['server'] == s and x['turn'] and some(str(x['n']))]; ms = [took(x) for x in r]; print(f"TIMES {s}, {what}: {len({x['n'] for x in r})} searches, {len(r)} reads, {sum(x['status'] != 200 for x in r)} failed, {sum(x['degraded'] for x in r)} degraded, median {at(ms, .5)}, p95 {at(ms, .95)} (R6: 1,000), p99 {at(ms, .99)} (R6: 2,500), longest {max(ms, default=math.nan)} ms, {sum(a > 1000 for a in ms)} over 1,000. A first look, not the deciding run")
bad = [n for n in rows if len({held[s, t, n]['sha'] if fine(held[s, t, n]) else f'no answer {s} {t}' for s in (first, other) for t in passes if (s, t, n) in held}) != 1]
hit = lambda n: any((x.get('total') or 0) > 0 for x in (held.get((first, t, n), {}) for t in passes)); print(f"ANSWERS: {len(rows) - len(bad)} of {len(rows)} searches answer the same on both sides in every counted pass, {sum(hit(n) for n in rows if n not in bad)} of them with a hit; not the same: {bad[:12]}")
p95 = [tuple(at([took(held[s, t, n]) for n in rows if (s, t, n) in held], .95) for s in (first, other)) for t in passes]; lower = sum(b < a for a, b in p95); print(f"PASSES p95 of all {len(rows)}: {' '.join(f'{a}/{b}' for a, b in p95)}; lower on {other} in {lower} of {P}")
alone = [tuple(at([took(held[s, t, n]) for n in rows if real(n) and (s, t, n) in held], .95) for s in (first, other)) for t in passes]; print(f"PASSES p95 of the recorded ones, in no rule: {' '.join(f'{a}/{b}' for a, b in alone)}; lower on {other} in {sum(b < a for a, b in alone)} of {P}")
slow, fast = [], []
for n in rows:
    p = [(took(held[first, t, n]), took(held[other, t, n])) for t in passes if (first, t, n) in held and (other, t, n) in held]; m = st.median(b / max(a, 1) for a, b in p) if p else math.nan; told = f"{n} {m:.2f} ({st.median(a for a, _ in p):.0f} to {st.median(b for _, b in p):.0f} ms, {sum(b > a for a, b in p)} passes)" if p else n
    if sum(b > a for a, b in p) >= 11 and m > 1.05: slow.append(told)
    if sum(b < a for a, b in p) >= 11 and m < .95: fast.append(told)
print(f"SLOWER on {other} in at least 11 passes and by over 5 in 100: {'; '.join(slow) or 'none'}"); print(f"FASTER by the same test, in no rule: {len(fast)}: {'; '.join(fast)}")
good = not bad and not wrong and lower >= 10 and not slow; [print(f'NOT RIGHT: {w}') for w in wrong]; [print(f'THE LANE DOES NOT COUNT: {w}') for w in void]
print(f"THE RULE for {other} beside {first}: same answers {'no' if bad or wrong else 'yes'}; p95 lower in {lower} of {P}, wanted 10; slower searches {len(slow)}, wanted 0: {'NO VERDICT, the lane does not count' if void else 'HOLDS' if good else 'DOES NOT HOLD'}"); sys.exit(2 if void else 0 if good else 1)
