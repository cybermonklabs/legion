#!/usr/bin/env python3
"""Compare the tests of a merge base with those of a head, from go test -json reports.

usage: kept.py --packages P1,P2,... --base BASE.jsonl... --head HEAD.jsonl...

A test (top-level or subtest) passes in a set of reports when one report says `pass` for it and
none says `fail`. A subtest's name can hold a part a run makes; these parts are known and
normalized before the two sides are compared, in this order: a UUID (read as `UUID`), as in
`internal/dispatch/api`'s `.../api/v1/asks/9d830ad1-e287-4256-83d7-3754ba50f509`; a time with its
date, written plainly or percent-encoded (`2026-11-29_16:55:06.732860089_+0000_UTC`,
`2026-11-29T16:55:06Z` or `2026-12-17T07%3A01%3A48.095406Z`, each read as `TIME`); an id
of 8 or more lower-case hex digits that no letter or digit touches (read as `HEX`); the shard of a
partition (`world_3_of_8` read as `world_N_of_8`), as in `internal/dispatch/api`'s
`TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter/worlds/world_3_of_8/...`, whose
rows a run deals to its worlds at random; and the port of a loopback or any-address host
(`127.0.0.1:<port>`, `localhost:<port>`, `[::1]:<port>`, `0.0.0.0:<port>`, or the same with `_` in
place of `:`, read as `<host>:PORT` or `<host>_PORT`), as in `internal/cipher/helper`'s
`TestABrokerCallErrorNamesNoCredentialTheURLCarries/http://127.0.0.1:35329`. Any other change of
name is a loss. Prints `LOST <pkg> <test> head=<absent|fail|skip|unfinished>` for each test that
passes at the base and does not pass at the head (a subtest's line names its whole path, as
normalized); `GONE <pkg> <test> base=<skip|fail|unfinished>` for each test that the base reports
and does not pass, and that the head does not report at all, so a test or a `t.Run` case that
skipped at the base and that the change removes or renames is named too; `NEW <pkg> <test>` for
each top-level test that passes at the head alone; `UNKNOWN <pkg> <side>` for a named package with
no passing or failing test on that side and no report that it has no test files (go test's
package-level skip); and last `KEPT base_top=<n> head_top=<n> lost_top=<n> lost_sub=<n> gone=<n>
unknown=<n>`. Exit 0 only when nothing is lost, nothing is gone and nothing is unknown. A LOST
`head=absent` line or a GONE line that the pull request body lists as removed or renamed with its
reason is the reader's to excuse; a `head=skip` line never is. Names lose the module prefix.

A folded name is a normalized name that two or more cases of one report hold, such as two subtests
that differ only in their port. The reader judges a folded name by its cases, counted in each
report (one report is one go test run of the package): a side's cases are the most cases one of
its reports holds, and its passing cases the most cases one of its reports passes, a case passing
in a report when that report says `pass` for it and no `fail`. It prints `LOST <pkg> <test>
head=skip pass=<head>/<base>` where the head has fewer passing cases than the base and a report
of the head skips more cases of it than a report of the base does, so a skip keeps its mark and
is never excused, `LOST <pkg> <test> head=fewer pass=<head>/<base>` where the head has fewer
passing cases and skips no more of them, or
`head=fail pass=<head>/<base>` where a report of the head fails a case of it, and `GONE <pkg>
<test> base=cases cases=<head>/<base>` where more cases are missing at the head than passing
cases are lost. A name that no report folds is judged as version 5 judges it.
Version 6 adds the folded names to version 5. Version 7 prints head=skip for a folded name whose
head skips a case, where version 6 printed head=fewer. Version 8 normalizes the UUID, the time, the
8-digit hex id, the shard and the `_` port beside version 7's port, and changes no other line.
Version 9 normalizes a lower-case hex id of 8 or more digits (`HEX`), where version 8 normalized
only 8 digits (`HEX8`), and changes no other line.
Version 10 reads a percent-encoded time as version 9 reads a plain one, `%3A` for `:` and `%2B`
for `+` in either case, so a subtest named by a URL that carries a time, as
`internal/dispatch/api`'s `TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead//api/v1/search/results?as_of=2026-12-17T07%3A01%3A48.095406Z&q=…`
is, normalizes as one named by a plain time does. It changes no other line.
"""
import collections, json, re, sys

PREFIX = "github.com/sjawhar/envoy/"
UUID = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
# A time in a subtest name that is part of a URL is percent-encoded: `:` as %3A and `+` as %2B,
# in either case, as net/url writes them. COLON and PLUS read both forms, so TIME reads an
# encoded time as it reads a plain one.
COLON = r"(?::|%3[Aa])"
PLUS = r"(?:[+]|%2[Bb])"
TIME = re.compile(
    r"\d{4}-\d{2}-\d{2}[T_ ]\d{2}" + COLON + r"\d{2}" + COLON + r"\d{2}(\.\d+)?"
    r"(Z|[_ ]?(" + PLUS + r"|-)\d{2}" + COLON + r"?\d{2}([_ ][A-Z]{3,4})?)?"
)
HEX = re.compile(r"(?<![0-9A-Za-z])[0-9a-f]{8,}(?![0-9A-Za-z])")
SHARD = re.compile(r"(?<![0-9A-Za-z])([A-Za-z]+)_\d+_of_(\d+)(?![0-9A-Za-z])")
LOOPBACK_PORT = re.compile(r"(127\.0\.0\.1|localhost|\[::1\]|0\.0\.0\.0)([:_])\d+")


def normal(name):
    name = UUID.sub("UUID", name)
    name = TIME.sub("TIME", name)
    name = HEX.sub("HEX", name)
    name = SHARD.sub(r"\1_N_of_\2", name)
    return LOOPBACK_PORT.sub(r"\1\2PORT", name)


def read(paths, only):
    state = collections.defaultdict(set)
    # cases[(pkg, name)] is one dict per report: raw name -> its actions in that report.
    cases = collections.defaultdict(list)
    for path in paths:
        raw = collections.defaultdict(lambda: collections.defaultdict(set))
        for line in open(path, errors="replace"):
            if not line.startswith("{"):
                continue
            try:
                e = json.loads(line)
            except ValueError:
                continue
            p, t, a = e.get("Package", "").removeprefix(PREFIX), e.get("Test"), e.get("Action")
            if p in only and t and a in ("run", "pass", "fail", "skip"):
                state[(p, normal(t))].add(a)
                raw[(p, normal(t))][t].add(a)
            elif p in only and not t and a == "skip":
                state[(p, None)].add("notests")
        for key, names in raw.items():
            cases[key].append(names)
    return state, cases


args = sys.argv[1:]
try:
    only = set(args[args.index("--packages") + 1].split(","))
    base_paths = args[args.index("--base") + 1 : args.index("--head")]
    head_paths = args[args.index("--head") + 1 :]
except (ValueError, IndexError):
    sys.exit("usage: kept.py --packages P1,P2,... --base BASE.jsonl... --head HEAD.jsonl...")
(base, base_cases), (head, head_cases) = read(base_paths, only), read(head_paths, only)
passes = lambda s: "pass" in s and "fail" not in s
folded = {k for c in (base_cases, head_cases) for k, reports in c.items() if any(len(r) > 1 for r in reports)}
count = lambda reports: max((len(r) for r in reports), default=0)
passing = lambda reports: max((sum(passes(s) for s in r.values()) for r in reports), default=0)
skipping = lambda reports: max((sum("skip" in s and not passes(s) for s in r.values()) for r in reports), default=0)
unknown = 0
for side, st in (("base", base), ("head", head)):
    for p in sorted(only):
        tested = any(k[0] == p and k[1] and ("pass" in s or "fail" in s) for k, s in st.items())
        if not tested and (p, None) not in st:
            unknown += 1
            print(f"UNKNOWN {p} {side}")
lost_top = lost_sub = 0


def lose(key, line):
    global lost_top, lost_sub
    if "/" in key[1]:
        lost_sub += 1
    else:
        lost_top += 1
    print(line)


for key in sorted(k for k, s in base.items() if k[1] and passes(s) and k not in folded):
    h = head.get(key, set())
    if passes(h):
        continue
    why = "absent" if not h else "fail" if "fail" in h else "skip" if "skip" in h else "unfinished"
    lose(key, f"LOST {key[0]} {key[1]} head={why}")
gone = 0
for key in sorted(k for k, s in base.items() if k[1] and not passes(s) and not head.get(k) and k not in folded):
    s = base[key]
    gone += 1
    print(f"GONE {key[0]} {key[1]} base={'fail' if 'fail' in s else 'skip' if 'skip' in s else 'unfinished'}")
for key in sorted(k for k in folded if k in base):
    b, h = base_cases[key], head_cases.get(key, [])
    pb, ph, nb, nh = passing(b), passing(h), count(b), count(h)
    if ph < pb:
        why = "skip" if skipping(h) > skipping(b) else "fewer"
        lose(key, f"LOST {key[0]} {key[1]} head={why} pass={ph}/{pb}")
    elif pb and "fail" in head.get(key, set()):
        lose(key, f"LOST {key[0]} {key[1]} head=fail pass={ph}/{pb}")
    if nb - nh > max(pb - ph, 0):
        gone += 1
        print(f"GONE {key[0]} {key[1]} base=cases cases={nh}/{nb}")
for key in sorted(k for k, s in head.items() if k[1] and passes(s) and "/" not in k[1] and not passes(base.get(k, set()))):
    print(f"NEW {key[0]} {key[1]}")
top = lambda st: sum(passes(s) for k, s in st.items() if k[1] and "/" not in k[1])
print(f"KEPT base_top={top(base)} head_top={top(head)} lost_top={lost_top} lost_sub={lost_sub} gone={gone} unknown={unknown}")
sys.exit(0 if lost_top == lost_sub == gone == unknown == 0 else 1)
