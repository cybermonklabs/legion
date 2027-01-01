"""ownrule.py <replay.json> <one.jsonl> <five.jsonl> <blocks-one.tsv> <blocks-five.tsv> <first side> <other side>...: the rule agreed before the run.
Another side holds beside the first if every compared answer is the same, no search is slower in every counted round and by over 5 in 100 at its median one at a time, and p95 five at a time over every search asked there is lower in at least five of six passes.
An answer that is no 200 or is degraded is compared with nothing and is named.
VOID names a file with a line '<one|five|both> TAB <reason>' for each reason found outside why a lane does not count; a read that is missing is added from here. A lane that does not count gives no HOLDS and no MISSES. A line 'wrong TAB <reason>' says that the answers themselves are not right. More than 1 in 1,000 blocks from outside the buffers makes no lane void: it is said beside each verdict. ROUNDS and PASSES: the counted rounds and passes that were asked for."""
import collections, json, math, os, statistics as st, sys
import rt
rows = {str(x['n']): x for x in json.load(open(sys.argv[1]))}; read = lambda p: [json.loads(l) for l in open(p)] if os.path.exists(p) else []; one, five = read(sys.argv[2]), read(sys.argv[3]); names = sys.argv[6:]; first = names[0]
for x in five: x['group'] = 'row'
at = lambda ms, q: sorted(ms)[max(0, math.ceil(q * len(ms)) - 1)] if ms else math.inf; took = lambda x: x['ms'] if x['status'] == 200 else max(10_000, x['ms']); fine = lambda x: x['status'] == 200 and not x['degraded']; key = lambda x: (x['group'], str(x['n']))
void = {'one': [], 'five': []}; wrong, outside = [], []
for line in open(os.environ['VOID']) if os.path.exists(os.environ.get('VOID', '')) else ():
    lane, why = line.rstrip('\n').split('\t')
    if lane == 'wrong': wrong.append(why); continue
    for l in ('one', 'five') if lane == 'both' else (lane,): void[l].append(why)
for lane, reads, turns, asked in (('one', one, int(os.environ.get('ROUNDS', 6)), {key(x) for x in one}), ('five', five, int(os.environ.get('PASSES', 6)), {('row', n) for n in rows})):
    held = collections.Counter((x['server'], x['turn'], key(x)) for x in reads); want = {(s, t, k) for s in names for t in range(turns + 1) for k in asked}; gone = want - set(held); more = [k for k, n in held.items() if n > 1 or k not in want]
    if not reads: void[lane].append('it was not asked')
    elif gone or more: void[lane].append(f'{len(gone)} of {len(want)} reads are missing and {len(more)} are too many, the first missing {min(gone) if gone else None}')
def kind(k):
    row = rows.get(k[1].split(' in row ')[-1].split(' from ')[0]); return 'only words left out' if k[0] == 'leave' else 'naming an issue' if row and 'named' in row else 'by meaning' if row and row['mode'] == 'meaning' and 'keywords_only' not in row['target'] else 'by words'
def hit(x): return (x.get('hits') if x.get('hits') is not None else x.get('total') or 0) > 0
for name, reads in (('ONE AT A TIME', one), ('FIVE AT A TIME', five)):
    for x in reads:
        if not fine(x): print(f"NOT WELL {name}: {x['server']} round {x['turn']} {' '.join(key(x))}: status {x['status']}, degraded {x['degraded']}, {x['ms']} ms, {x.get('why') or 'no reason kept'}")
    for what, some in (('', lambda x: x['group'] in ('named', 'every') and int(x['n']) <= 1000 or x['group'] == 'row' and rt.real(rows[str(x['n'])])), (', naming an issue', lambda x: x['group'] in ('named', 'row') and int(x['n']) > 2000), (', further pages', lambda x: x['group'] == 'page'), (', only words left out', lambda x: x['group'] == 'leave')):
        for side in names:
            mine = [x for x in reads if x['server'] == side and x['turn'] and some(x)]; ms = [took(x) for x in mine]
            if mine: print(f"TIMES {name}{what}, {side}: {len({key(x) for x in mine})} searches, {len(mine)} reads, {sum(x['status'] != 200 for x in mine)} failed, {sum(x['degraded'] for x in mine)} degraded, median {st.median(ms):.0f}, p95 {at(ms, .95)}, p99 {at(ms, .99)}, longest {max(ms)} ms")
for path, name, lane in ((sys.argv[4], 'ONE AT A TIME', 'one'), (sys.argv[5], 'FIVE AT A TIME', 'five')):
    held = collections.defaultdict(dict)
    for line in open(path) if os.path.exists(path) else (): label, db, got, had = line.rstrip('\n').split('\t'); held[db][label] = int(got), int(had)
    for db in ('z_own_' + side for side in names):
        v = held[db]
        if len(v) != 2: void[lane].append(f'the blocks of {db[6:]} were not counted'); continue
        got, had = (v['last'][i] - v['first'][i] for i in (0, 1)); outside.extend([(lane, db[6:])] if got > .001 * (got + had) else []); print(f"BLOCKS {name} {db[6:]}, counted rounds: {got:,} from outside the shared buffers, {had:,} found in them, {got / max(got + had, 1):.4%} from outside: {'no more than 1 in 1,000' if got <= .001 * (got + had) else 'MORE THAN 1 IN 1,000, so its times do not stand for those of a server of its own'}")
for lane, why in void.items(): print(f"THE LANE {'ONE' if lane == 'one' else 'FIVE'} AT A TIME {'DOES NOT COUNT: ' + '; '.join(why) if why else 'counts'}")
def verdict(good, otherwise, *lanes): return ('DOES NOT COUNT' if any(void[l] for l in lanes) else 'HOLDS' if good else otherwise) + ''.join(f' (more than 1 in 1,000 blocks of {side} came from outside the buffers {dict(one="one at a time", five="at five")[l]})' for l, side in outside if l in lanes)
SHARES = (.045, .088)  # production's past-time searches from 21 to 31 December: 36 of 800 name an issue without 25 December, 80 of 911 with it, when one burst brought 42
def weighed(reads, q, SHARE):
    named = sum(int(x['n']) > 2000 for x in reads); w = SHARE / (1 - SHARE) * (len(reads) - named) / named; held, all_ = 0, (len(reads) - named) / (1 - SHARE)
    for ms, n in sorted((took(x), int(x['n'])) for x in reads):
        held += w if n > 2000 else 1
        if held >= q * all_ - 1e-6: return ms
for side in names:
    for what, some in (('the recorded searches alone', lambda n: rt.real(rows[n])), ('with the 8 as production asks', lambda n: rt.real(rows[n]) or 'mix' in rows[n]), ('together with all that name an issue', lambda n: rt.real(rows[n]) or int(n) > 2000)):
        mine = [x for x in five if x['server'] == side and x['turn'] and some(x['n'])]; ms = [took(x) for x in mine]; lost = [x for x in mine if x['status'] != 200]; dull = [x for x in mine if x['status'] == 200 and x['degraded']]; n = len({x['n'] for x in mine}); passes = {x['turn'] for x in mine}
        if what[0] in 'tw' and not what.startswith('the ') and not any(int(x['n']) > 2000 for x in mine): print(f'LIMITS {side}, {what}: NOT ASKED'); continue
        if not mine or len(mine) != n * len(passes): print(f'LIMITS {side}, {what}: NOT TO BE SAID, {len(mine)} reads of {n} searches in {len(passes)} passes'); continue
        good = at(ms, .95) <= 1000 and at(ms, .99) <= 2500 and not lost and not dull
        print(f"LIMITS {side}, {what}: {n} searches, {len(mine)} reads, five at a time, p95 {at(ms, .95)} (limit 1,000), p99 {at(ms, .99)} (limit 2,500), {len(lost)} failed, {len(dull)} degraded: {verdict(good, 'MISSES', 'five')}, each pass p95 {[at([took(x) for x in mine if x['turn'] == t], .95) for t in sorted(passes)]}. A first look and not the deciding run")
        for SHARE in SHARES if what[1] == 'o' else ():
            a, b = weighed(mine, .95, SHARE), weighed(mine, .99, SHARE); print(f"LIMITS {side}, together as production mixes them, {SHARE:.1%} naming an issue: p95 {a} (limit 1,000), p99 {b} (limit 2,500), {len(lost)} failed, {len(dull)} degraded: {verdict(a <= 1000 and b <= 2500 and not lost and not dull, 'MISSES', 'five')}. A first look and not the deciding run")
bad = False
for other in names[1:]:
    told = []; same = not wrong; [print(f'NOT RIGHT: {why}') for why in wrong]
    for name, reads in (('one at a time', one), ('five at a time', five)):
        said = collections.defaultdict(lambda: collections.defaultdict(set)); hits = collections.Counter(); full = set()
        for x in reads:
            if fine(x): said[key(x)][x['server']].add(x['sha']); full |= {key(x)} if hit(x) else set()
        both = [k for k, v in said.items() if v[first] and v[other]]; unlike = [k for k in both if said[k][first] != said[k][other] or len(said[k][first]) != 1]; gone = {key(x) for x in reads if x['server'] in (first, other)} - set(both); same &= bool(both) and not unlike and not gone
        kinds = collections.Counter(kind(k) for k in both); kf = collections.Counter(kind(k) for k in both if k in full); print(f"ANSWERS {name}, {other} beside {first}: {len(both)} searches compared, {len(unlike)} unlike or unsteady {sorted(unlike)[:12] or ''}, {len(gone)} not to be compared {sorted(gone)[:12] or ''}; " + ', '.join(f'{k} {n}, {kf[k]} with a hit' for k, n in sorted(kinds.items())))
    pairs = collections.defaultdict(lambda: collections.defaultdict(dict))
    for x in one: pairs[key(x)][x['turn']][x['server']] = took(x)
    share, slow = [], []; rounds = sorted({x['turn'] for x in one if x['turn']})
    for k, v in pairs.items():
        p = [(v[t][first], v[t][other]) for t in rounds if first in v[t] and other in v[t]]; r = [b / max(a, 1) for a, b in p]; share += r if k[0] != 'leave' else []
        if p and all(b > a for a, b in p) and st.median(r) > 1.05: slow.append(f"{' '.join(k)} {st.median(a for a, _ in p):.0f} to {st.median(b for _, b in p):.0f} ms")
    print(f"PAIRS {other} beside {first}: {len(share)} pairs, median of the shares {st.median(share) if share else math.nan:.3f}, slower in each of {len(rounds)} rounds and by over 5 in 100: {'; '.join(slow) or 'none'}")
    passes = sorted({x['turn'] for x in five if x['turn']}); p95 = lambda side, t, out=(), only=False: at([took(x) for x in five if x['server'] == side and x['turn'] == t and x['n'] not in out and (not only or rt.real(rows[str(x['n'])]))], .95); each = [(p95(first, t), p95(other, t)) for t in passes]; lower = sum(b < a for a, b in each)
    alone = [(p95(first, t, (), True), p95(other, t, (), True)) for t in passes]
    print(f"PASSES {other} beside {first}, p95 of all {len({x['n'] for x in five})} searches asked at five: {' '.join(f'{a}/{b}' for a, b in each)}; lower in {lower} of {len(each)}. The recorded ones alone, in no rule: {' '.join(f'{a}/{b}' for a, b in alone)}; lower in {sum(b < a for a, b in alone)} of {len(alone)}; those without row 35: {' '.join('%s/%s' % (p95(first, t, ('35',), True), p95(other, t, ('35',), True)) for t in passes)}")
    good = same and not slow and len(rounds) == 6 and len(each) == 6 and lower >= 5 and not void['one'] and not void['five']; bad |= not good
    print(f"THE AGREED RULE {other} beside {first}: same answers {'yes' if same else 'NO'}; none slower in every round {'yes' if not slow else 'NO'}; p95 at five lower in {lower} of {len(each)} passes, wanted 5 of 6: {verdict(good, 'DOES NOT HOLD', 'one', 'five')}. Not part of the rule: failed searches in the counted rounds, {first} {sum(x['status'] != 200 and x['turn'] > 0 for x in one + five if x['server'] == first)}, {other} {sum(x['status'] != 200 and x['turn'] > 0 for x in one + five if x['server'] == other)}")
print('A LANE DOES NOT COUNT, see above' if void['one'] or void['five'] else 'BOTH LANES COUNT'); sys.exit(bad)
