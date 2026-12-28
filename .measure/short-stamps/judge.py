# judge.py <folder> <repeats> <rounds> <receipts> <sides> <case>...: prints each time and judges this tree with every project public.
# The other sides are the control and what somebody wants to know, so their times fail nothing.
import json, sys
from collections import defaultdict
from statistics import median

# What the slowest request may take, and what the p95 may take where the case is an ordinary write. The check of an ordinary
# write wants 300 requests for each route, so the p95 here is a hint.
MOST = 2000
# An edit of every block is slow on main too, so it is judged beside main: how far its middle and its slowest request may be above
# main's. The first case is a document that the tree wrote itself. A control has to miss the first limit there, and runs in no
# other case. The other two are documents that main wrote: while the key fill has not begun, and while it is at graph_tuples.
CONTROLS = ("control", "planned")
BESIDE = "edit-all-of-1000-blocks"
OVER_MAIN = {BESIDE: (500, 500), "old-edit-all-of-1000-blocks": (1250, 1500), "nodes-filled-edit-all-of-1000-blocks": (500, 500)}
# A case that somebody wants to know, without a limit.
NUMBERS = ("old-edit-100-of-1000-blocks",)
P95 = {"create-169-blocks": 500, "create-23-blocks": 500}
LEAST = 20
# A process is slower with each request where its last five take this many times its first five.
SLOWER = 1.5
STAMPS = {"main": 0, "public": 8, "private": 8, "control": 0, "planned": 0}
work, repeats, rounds, receipts, SIDES, cases = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4], sys.argv[5].split(), sys.argv[6:]

def of_main(case): return case.startswith(("old-", "nodes-filled-"))
def key_fill(case): return "is paused" if case.startswith("old-") else "is at graph_tuples" if of_main(case) else "done"
def sides(case): return [side for side in SIDES if (side not in CONTROLS or case == BESIDE) and not (side == "private" and of_main(case))]
def p95(times): return sorted(times)[max(0, -(-95 * len(times) // 100) - 1)]

def lines(kind):
    for line in open(f"{work}/{kind}.jsonl"):
        side, number, encoded = line.rstrip("\n").split("\t", 2)
        yield side, int(number), json.loads(encoded)

fills = defaultdict(set)
took, short, private, roles, rows = defaultdict(list), defaultdict(set), defaultdict(set), defaultdict(set), defaultdict(set)
for side, number, line in lines("timed"):
    if "elapsed_ms" in line:
        took[side, line["case"], number].append(line["elapsed_ms"])
        fills[side, key_fill(line["case"])].add(line["key_fills"])
        short[side].add(line["short_stamps"]); private[side].add(line["private_projects"]); roles[side].add(line["roles"])
        rows[line["case"], side].add(tuple(line[name] for name in ("graph_nodes", "graph_tuples", "block_refs", "document_block_texts")))

broken, slower, within = [], [], True
print("\nTIME of each request in ms, in the order of the requests")
for case in cases:
    for side in sides(case):
        for number in range(1, rounds + 1):
            times = took[side, case, number]
            print(f"{case} {side:<7} round {number}: {' '.join(f'{t:.0f}' for t in times)}")
            if len(times) != repeats: broken.append(f"{case} {side} round {number} has {len(times)} times, want {repeats}")

print(f"\n{'case':<38}{'side':<8}{'median':>8}{'p95':>8}{'least':>8}{'most':>8}{'to main':>9}  last five to first five, by round")
middle = {}
for case in cases:
    for side in sides(case):
        times = sorted(t for number in range(1, rounds + 1) for t in took[side, case, number])
        if not times: continue
        middle[case, side] = median(times)
        drift = [median(t[-5:]) / median(t[:5]) for number in range(1, rounds + 1) if (t := took[side, case, number])]
        to_main = f"{middle[case, side] / middle[case, 'main']:.2f}" if (case, "main") in middle else ""
        print(f"{case:<38}{side:<8}{median(times):>8.0f}{p95(times):>8.0f}{times[0]:>8.0f}{times[-1]:>8.0f}{to_main:>9}  {' '.join(f'{d:.2f}' for d in drift)}")
        if side == "public" and min(drift) > SLOWER: slower.append(f"{case} {side} is slower with each request: its last five take {min(drift):.2f} times its first five in each round, the limit is {SLOWER}")

print("\nROWS that a request adds: graph_nodes, graph_tuples, block_refs, document_block_texts")
for case in cases:
    print(f"{case:<38}" + "  ".join(f"{side} {' or '.join(map(str, sorted(rows[case, side])))}" for side in sides(case)))

print("\nSTATE by side: short stamps, private projects, request roles")
for side in SIDES: print(f"{side:<8}{sorted(short[side])} {sorted(private[side])} {sorted(roles[side])}")
installed = all(short[side] == {STAMPS[side]} for side in SIDES)
if not installed: broken.append(f"the sides do not hold the stamps that they are named for: want { {side: STAMPS[side] for side in SIDES} }")
named = {side: {role for held in roles[side] for role in held.split()} for side in SIDES}
state = all(private[side] == {1} and "dispatch_app" in named[side] and "dispatch_open" not in named[side] if side == "private" else
            private[side] == {0} and "dispatch_app" not in named[side] for side in SIDES)
for (side, want), found in sorted(fills.items()): print(f"key fill of {side}, where it has to be '{want}': {' and '.join(sorted(found)) or 'none'}")
state = state and all(found == {"none on this tree" if side == "main" else want} for (side, want), found in fills.items())
if not state: broken.append("a side is not in the state that it is named for: only private has a private project, only its requests take the role dispatch_app, and the key fill is as the case says")

print()
for case in cases:
    if case in NUMBERS and took[("public", case, 1)] and took[("main", case, 1)]:
        every = {side: [t for number in range(1, rounds + 1) for t in took[side, case, number]] for side in ("main", "public")}
        print(f"NUMBER {case}: the middle of {len(every['public'])} is {median(every['public']) - median(every['main']):+.0f} ms beside main, and the slowest {max(every['public']) - max(every['main']):+.0f} ms, no limit")
    for side in ["public"] if case not in OVER_MAIN and case not in NUMBERS else []:
        times = [t for number in range(1, rounds + 1) for t in took[side, case, number]]
        above = [t for t in times if t > MOST]
        print(f"LIMIT {case} {side}: the slowest of {len(times)} took {max(times, default=0):.0f} ms of {MOST} ms, {'NOT HELD' if above or len(times) < LEAST else 'held'}")
        if above: broken.append(f"{case} {side} is above its limit of {MOST} ms in {len(above)} of {len(times)} requests")
        if len(times) < LEAST: broken.append(f"{case} {side} was made {len(times)} times, want at least {LEAST}")
        late = case in P95 and times and p95(times) > P95[case]
        if case in P95 and times: print(f"LIMIT {case} {side}: p95 {p95(times):.0f} ms of {P95[case]} ms, {'NOT HELD' if late else 'held'}")
        if late: broken.append(f"{case} {side} has a p95 above its limit of {P95[case]} ms")
        within = within and not above and len(times) >= LEAST and not late

control = False
for beside, (most_middle, most_slowest) in OVER_MAIN.items():
    if beside not in cases: continue
    every = {side: [t for number in range(1, rounds + 1) for t in took[side, beside, number]] for side in sides(beside)}
    over = {side: (median(times) - median(every["main"]), max(times) - max(every["main"])) for side, times in every.items() if times and every["main"]}
    for side, (middle_over, slowest_over) in over.items():
        if side != "main": print(f"BESIDE main, {beside} {side}: the middle of {len(every[side])} is {middle_over:+.0f} ms, limit {most_middle}, and the slowest {slowest_over:+.0f} ms, limit {most_slowest}")
    held = "public" in over and over["public"][0] <= most_middle and over["public"][1] <= most_slowest and min(len(every[side]) for side in ("main", "public")) >= LEAST
    if not held: broken.append(f"{beside} is above a limit beside main, or was made fewer than {LEAST} times")
    within = within and held
    if beside != BESIDE: continue
    missed = [side for side in CONTROLS if side in over and over[side][0] > most_middle]
    control = bool(missed)
    print(f"CONTROL that misses the limit: {' and '.join(missed) or 'none'}")
    if not control: broken.append(f"each control holds the limit of {BESIDE}, so the limit does not see the stamps")

own, tables = defaultdict(list), defaultdict(list)
for side, _, line in lines("counted"):
    if "function" in line: own[line["case"], side].append(line)
    if "table" in line: tables[line["case"], side].append(line)
for case, side in own:
    print(f"\nCOST {case} {side}, one request while the server counts its functions\n{'own ms':>10}{'calls':>8}{'us/call':>9}  function")
    for f in sorted(own[case, side], key=lambda f: -f.get("self_ms", 0))[:10]:
        print(f"{f.get('self_ms', 0):>10.1f}{f.get('calls', 0):>8}{1000 * f.get('self_ms', 0) / max(f.get('calls', 0), 1):>9.0f}  {f['function'][:110]}")
    written = lambda t: t.get("inserted", 0) + t.get("updated", 0) + t.get("deleted", 0)
    print("  written: " + ", ".join(f"{t['table']} +{t.get('inserted', 0)} ~{t.get('updated', 0)} -{t.get('deleted', 0)}" for t in sorted(tables[case, side], key=written, reverse=True)[:8]))

spent = {kind: defaultdict(lambda: defaultdict(float)) for kind in ("traced", "custom")}
for kind in spent:
    for side, _, line in lines(kind):
        if "statement" in line: spent[kind][line["case"], side, line["statement"]][line["repeat"]] += line["total_ms"]
def usual(kind, key, numbers): return median(spent[kind][key][number] for number in numbers) if key in spent[kind] else 0
first, last, grown = range(1, 6), range(max(1, repeats - 4), repeats + 1), {}
for case, side in dict.fromkeys(key[:2] for key in spent["traced"]):
    print(f"\nSTATEMENTS {case} {side}, ms in one request: the middle of the first five, of the last five, and of the last five where each plan knows the values")
    took_by = [(usual("traced", key, first), usual("traced", key, last), usual("custom", key, last), key[2]) for key in list(spent["traced"]) if key[:2] == (case, side)]
    print(f"{sum(t[0] for t in took_by):>8.1f}{sum(t[1] for t in took_by):>8.1f}{sum(t[2] for t in took_by):>8.1f}  all of them")
    for early, late, custom, text in sorted(took_by, key=lambda t: -max(t[:3]))[:14]:
        print(f"{early:>8.1f}{late:>8.1f}{custom:>8.1f}  {text[:190]}")
        if late > 20 + min(early, custom): grown[text] = max(grown.get(text, 0), late - min(early, custom))
for text in sorted(grown, key=grown.get, reverse=True): print(f"\nGROWN by {grown[text]:.0f} ms: {text}")

steady = not slower and all(len(took[side, case, number]) == repeats for case in cases for side in sides(case) for number in range(1, rounds + 1))
with open(receipts, "a") as out:
    for name, good in (("installed", installed), ("state", state), ("steady", steady), ("limits", within), ("control", control)):
        if good: out.write(name + "\n")
for fault in broken + slower: print(f"BROKEN {fault}")
sys.exit(1 if broken or slower else 0)
