#!/usr/bin/env python3
"""R4's statement comparison of TestSearchAnswersMainsRowsOrderTotalAndReachable: the base's and
the head's executions, as measure/statements.py --json writes them. Never merged.

Usage: measure/search_r4.py <base executions json> <head executions json>

Each search statement (`with q as ...`) is classed by its family (its first 60 characters) and by
the reference settings of its transaction, the statements since the `begin` on its backend:
`set local enable_indexscan = off` (the exact reference before #9677), the `do $$` block that drops
the approximate indexes (#9677's), or neither (the route's own settings). Each class prints its
count, its summed seconds, and its count by limit ($3) and offset ($6) where the log holds bound
parameters. Then the reference statements' settings counts, and each other statement text whose
summed seconds on either side are at least 1 s.
"""

import collections
import json
import re
import sys

SETTINGS = ("set local enable_indexscan = off", "set local enable_bitmapscan = off",
            "set local statement_timeout = 0", "do $$ declare approximate record")
UNKEPT = "delete from embeddings where kind in ('document_block', 'comment_block')"


def classes(rows):
    transaction = collections.defaultdict(list)
    out = collections.defaultdict(lambda: [0, 0.0, collections.Counter()])
    other = collections.defaultdict(lambda: [0, 0.0])
    settings = collections.Counter()
    for row in rows:
        text, ms = row["text"], row["prepare_ms"] + row["execute_ms"]
        if text == "begin":
            transaction[row["pid"]] = []
            continue
        for setting in SETTINGS:
            if text.startswith(setting):
                settings[setting] += 1
        if text.startswith("set local") or text.startswith("do $$"):
            transaction[row["pid"]].append(text)
            continue
        if text.startswith("with q as"):
            held = transaction[row["pid"]]
            if any(t.startswith("set local enable_indexscan = off") for t in held):
                mark = "indexscan off"
            elif any(t.startswith("do $$ declare approximate record") for t in held):
                mark = "approximate indexes dropped"
            else:
                mark = "route settings"
            entry = out[(text[:60], mark)]
            entry[0] += 1
            entry[1] += ms
            limit = re.search(r"\$3 = '(\d+)'", row["params"])
            offset = re.search(r"\$6 = '(\d+)'", row["params"])
            entry[2][(limit.group(1) if limit else "not logged", offset.group(1) if offset else "not logged")] += 1
            continue
        key = UNKEPT if text.startswith(UNKEPT) else text[:70]
        other[key][0] += 1
        other[key][1] += ms
    return out, other, settings


def main():
    sides = {}
    for name, path in (("base", sys.argv[1]), ("head", sys.argv[2])):
        rows = json.load(open(path))
        total = sum(r["prepare_ms"] + r["execute_ms"] for r in rows)
        sides[name] = classes(rows)
        print(f"{name}: {len(rows)} executions, {total / 1000:.1f} s of statements, "
              f"{len({r['db'] for r in rows})} databases")
    print("\n## search statements: side, count, seconds, family, transaction's reference settings, by (limit, offset)")
    for name, (out, _, _) in sides.items():
        for (family, mark), (count, ms, by) in sorted(out.items(), key=lambda kv: -kv[1][1]):
            print(f"{name}\t{count}\t{ms / 1000:.1f}\t{family}\t{mark}\t{dict(sorted(by.items()))}")
    print("\n## reference settings sent")
    for setting in SETTINGS:
        print(f"{setting}\tbase {sides['base'][2][setting]}\thead {sides['head'][2][setting]}")
    print("\n## other statements of at least 1 s on either side: base count, s; head count, s; text")
    keys = set(sides["base"][1]) | set(sides["head"][1])
    for key in sorted(keys, key=lambda k: -max(sides["base"][1].get(k, [0, 0])[1], sides["head"][1].get(k, [0, 0])[1])):
        b, h = sides["base"][1].get(key, [0, 0.0]), sides["head"][1].get(key, [0, 0.0])
        if max(b[1], h[1]) >= 1000:
            print(f"{b[0]}\t{b[1] / 1000:.1f}\t{h[0]}\t{h[1] / 1000:.1f}\t{key}")


if __name__ == "__main__":
    main()
