"""choose.py <verdict of the lane of 5> <lane.jsonl> <server>: which of the two joined heads the whole workload runs at, by decision 151b1852. Time alone chooses: a limit missed, or a search cut off at 10 s. Any other fault chooses nothing, also beside a missed limit. Ends 0 for the head without the table, 5 for the one with it, 1 where the lane decides nothing."""
import json, re, sys
text, reads, server = open(sys.argv[1]).read(), [r for r in map(json.loads, open(sys.argv[2])) if r['server'] == sys.argv[3] and r['turn']], sys.argv[3]
limits = re.findall(r'^(PASS|FAIL) (\S+ p9[59]): ([\d,]+) ms', text, re.M); other = [l for l in re.findall(r'^FAIL (.*)$', text, re.M) if not re.match(r'\S+ p9[59]: ', l)]
cut, wrong = [r for r in reads if r['status'] == 'closed'], [r for r in reads if r['status'] not in (200, 'closed')]; missed = [f'{n} {ms} ms' for ok, n, ms in limits if ok == 'FAIL']
degraded = [r for r in reads if r['degraded'] and r['status'] == 200]; other = [o for o in other if not (cut and not wrong and re.match(r'\S+ failed: ', o)) and not (cut and not wrong and not degraded and o.startswith('supplementary searches failed'))]
def end(code, word): print(f'CHOICE {word}'); sys.exit(code)
if len(limits) != 4: end(1, f'none: the lane gives {len(limits)} of its 4 limits')
if wrong or degraded or other: end(1, f'none: the lane is no proof of either, whatever its times: {other}{f", {len(wrong)} reads answered {sorted({str(r['status']) for r in wrong})}" if wrong else ""}{f", {len(degraded)} degraded" if degraded else ""}')
if missed or cut: end(5, f'the head with the table: without it {missed or "p95 and p99 hold"}{f", {len(cut)} reads cut off at 10 s" if cut else ""}')
end(0, f'the head without the table: {", ".join(f"{n} {ms} ms" for _, n, ms in limits)}')
