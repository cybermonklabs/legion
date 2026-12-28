"""plain_passes.py <artifact dir>: do the stops of the sends begin inside the timer's passes?

The rule was fixed before the run. A send is slow above 1 s. Slow sends that follow each other within 0.2 s are one
stop, since one stall delays many sends. A pass counts on the server that leads the mailbox stream. The repair counts
as the cause if at least twice as many stops begin inside a pass as the passes' share of the time says, and chance
gives that many in less than 1 of 100 runs. Above a share of 0.4 the chance decides alone, since twice as many may
not exist. With fewer than 10 stops the same rule reads the stops above 0.3 s.
A pass counts from 0.2 s before it begins, for the stops and for its share of the time alike: a send that was on its
way when the pass began is held up by it too.
The passes are cleared only if they can explain at most a third of the stops, with 19 in 20: from the highest share
of hits that fits the count, less what the time alone gives. Between the two the question stays open.
Only the measured load of question 1 counts: elsewhere the program stops a server on purpose.
"""
import bisect
import csv
import datetime
import glob
import math
import re
import sys

SPAN = 0.2
LEAST = 10
MOST = 0.4
CLEAR = 1 / 3
LOAD = re.compile(r"\S+ (steady|busy|after the busiest)")


def when(text):
    return datetime.datetime.fromisoformat(text).timestamp()


def table(path):
    with open(path) as file:
        return list(csv.DictReader(file, delimiter="\t"))


def at_least(hits, tries, share):
    """The chance of `hits` or more in `tries`, each with the chance `share`."""
    return sum(math.comb(tries, k) * share**k * (1 - share) ** (tries - k) for k in range(hits, tries + 1))


def explained(hits, tries, share):
    """The most of the stops that the passes can explain, with 19 in 20."""
    low, high = hits / tries, 1.0
    for _ in range(50):
        middle = (low + high) / 2
        low, high = (middle, high) if 1 - at_least(hits + 1, tries, middle) > 0.05 else (low, middle)
    return max(0.0, (high - share) / (1 - share))


def stops(sends, bound):
    found = []
    for due, answered in sends:
        if answered - due <= bound:
            continue
        if found and due < found[-1][1] + SPAN:
            found[-1][1] = max(found[-1][1], answered)
            found[-1][2] += 1
        else:
            found.append([due, answered, 1])
    return found


def main(directory):
    servers = [row for row in table(directory + "/servers.tsv") if row["server"] == "n1"]
    for before, row in zip(servers, servers[1:]):
        row["leader"] = row["leader"] or before["leader"]
    seen = [int(row["at"]) / 1e9 for row in servers]
    lines = {"PASS": [], "FLUSH": []}
    for path in glob.glob(directory + "/**/n[123]*.log", recursive=True):
        name = re.search(r"(n\d)[^/]*$", path)[1]
        with open(path, errors="replace") as file:
            for line in file:
                kind = line.split(" ", 1)[0]
                if kind not in lines or " stream=PLAIN_MAIL " not in line:
                    continue
                values = dict(part.split("=", 1) for part in line.split() if "=" in part)
                end = when(line.split()[1])
                lines[kind].append((name, end - int(values["total_ms"]) / 1e3, end, values))
    if not lines["PASS"]:
        sys.exit("no pass is logged: this is not the measured server, so there is no result")

    def leader(moment):
        return servers[min(len(servers) - 1, max(0, bisect.bisect(seen, moment) - 1))]["leader"]

    phases = {}
    for row in table(directory + "/copies.tsv"):
        if LOAD.fullmatch(row["phase"]) and row["due"]:
            answered = int(row["publish_answered"]) if row["publish_answered"] else int(row["due"]) + 300 * 10**9
            phases.setdefault(row["phase"], []).append((int(row["due"]) / 1e9, answered / 1e9))
    judged = {}
    for phase, sends in phases.items():
        sends.sort()
        first, last = sends[0][0], sends[-1][0]
        step = 0.1
        moments = [first + step * i for i in range(int((last - first) / step) + 1)]
        ends = {name: sorted((start - SPAN, end) for server, start, end, _ in lines["PASS"] if server == name) for name in ("n1", "n2", "n3")}

        def inside(moment, name):
            return any(start <= moment < end for start, end in ends.get(name, ()))

        share = sum(inside(moment, leader(moment)) for moment in moments) / len(moments)
        flushes = sorted(end - start for _, start, end, _ in lines["FLUSH"] if first <= end <= last)
        longest = f"{flushes[-1]:.2f}" if flushes else "under 0.001"
        print(f"{phase}: {len(sends)} sends, passes run on the leader {share:.1%} of the time, longest flush {longest} s")
        for bound in (1.0, 0.3):
            found = stops(sends, bound)
            hits = sum(inside(start, leader(start)) for start, _, _ in found)
            held = sum(count for start, _, count in found if inside(start, leader(start)))
            print(f"  above {bound} s: {len(found)} stops with {sum(row[2] for row in found)} sends; {hits} stops with {held} sends begin inside a pass")
            total = judged.setdefault(phase.split(" ", 1)[0], {}).setdefault(bound, [0, 0, 0.0])
            total[0] += len(found)
            total[1] += hits
            total[2] += share * len(found)
    for setting, bounds in judged.items():
        bound = 1.0 if bounds[1.0][0] >= LEAST else 0.3
        tries, hits, expected = bounds[bound]
        if tries < LEAST:
            print(f"PASSES {setting}: NOT TO BE JUDGED, only {tries} stops above {bound} s")
            continue
        share = expected / tries
        if at_least(tries, tries, share) >= 0.01:
            print(f"PASSES {setting}: NOT TO BE JUDGED, passes run {share:.1%} of the time, too much for {tries} stops to say anything")
            continue
        chance = at_least(hits, tries, share)
        most = explained(hits, tries, share)
        if chance < 0.01 and (share > MOST or hits >= 2 * expected):
            verdict = "CAUSED BY THE PASSES"
        elif most <= CLEAR:
            verdict = "the passes are cleared"
        else:
            verdict = "OPEN: neither shown nor cleared"
        print(
            f"PASSES {setting}: {verdict}: {hits} of {tries} stops above {bound} s begin inside a pass, by the time alone {expected:.1f};"
            f" passes run {share:.1%} of the time, chance {chance:.4f}; they can explain {most:.0%} of the stops at most"
        )


main(sys.argv[1])
