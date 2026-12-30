"""choose.py <verdict of the lane of 5> <lane.jsonl> <server>: which of the two joined heads the whole workload runs at, by decision 151b1852 and dispatch://INFRA-7377/comment/be23bdea-7303-453d-91b9-de89892b337d. Time alone chooses: p95 or p99 over its limit, or a search that its own time ended (limits.py). Any other fault chooses nothing, also beside a missed limit. Ends 0 for the head without the table, 5 for the one with it, 1 where the lane decides nothing."""
from limits import timed_out
import collections, json, re, sys
text, reads, server = open(sys.argv[1]).read(), [r for r in map(json.loads, open(sys.argv[2])) if r['server'] == sys.argv[3] and r['turn']], sys.argv[3]
limits = re.findall(r'^(PASS|FAIL) (\S+ p9[59]): ([\d,]+) ms', text, re.M); missed = [f'{n} {ms} ms' for ok, n, ms in limits if ok == 'FAIL']
other = [l for l in re.findall(r'^FAIL (.*)$', text, re.M) if not re.match(r'\S+ p9[59]: |\S+ failed: |\S+ degraded: |supplementary searches failed or degraded: ', l)]  # what the reads themselves say of a failed or a degraded one is judged below, each by its reason
ended = [r for r in reads if timed_out(r)]; faults = [r for r in reads if not timed_out(r) and (r['status'] != 200 or r['degraded'])]; named = lambda some: ', '.join(f'{n} {what}' for what, n in sorted(collections.Counter(f"{r['status']} {r.get('why') or ''}".strip() for r in some).items()))
def end(code, word): print(f'CHOICE {word}'); sys.exit(code)
if not re.search(r'^VERDICT (pass|fail)', text, re.M): end(1, 'none: the lane has no verdict')
if len(limits) != 4: end(1, f'none: the lane gives {len(limits)} of its 4 limits')
if other or faults: end(1, f"none: the lane is no proof of either, whatever its times: {other}{', faults: ' + named(faults) if faults else ''}")
if missed or ended: end(5, f"the head with the table: without it {missed or 'p95 and p99 hold'}{', ended by time: ' + named(ended) if ended else ''}")
end(0, f'the head without the table: {", ".join(f"{n} {ms} ms" for _, n, ms in limits)}')
