#!/usr/bin/env python3
"""Build the comment that ends INFRA-8446's split hunks line by line.

Usage: range_comment.py REPO CARRIED_ITEMS_TSV HEAD CLEANUP LINK NODESPANS OUT_DIR

A split hunk is a hunk of a closed pull request that holds a comment item ended by R3's fifth end
with LINK, the comment this script writes (dispatch://INFRA-8446/comment/bde7e76d-cd89-4d57-b4e7-2cdf7ede8a6a).
Each hunk is numbered as W3 numbers it: file by file in
`git diff --no-ext-diff --no-color --unified=3 -M <merge base> <closed head>`. Every + and - line of a
split hunk gets exactly one end, by the architect's rule (Envoy 2d16a4f7, 2026-12-23):

- a line of a comment group takes the end of the comment item that starts that group;
- a code line takes the end of the item of the innermost statement, composite-literal element or
  declaration that holds it, matched by the item's start line;
- a deleted statement that has no item, because the closed head moved it, takes the end of the
  item at the closed head that holds it, and its range says where;
- a blank line or brace of a declaration with no item of its own takes the end of that
  declaration's items when they agree, and a blank line outside every node, or one whose
  declaration's items disagree, takes the end of the nearest code items of its sign before and
  after it when they agree; it never takes the end of a comment.

RULED holds the architect's ends for the lines these rules leave open (Envoy 0da95b77,
2026-12-23); the script refuses a ruling for a line the rules decide, so a changed table cannot
carry one silently. A line no rule or ruling decides is listed in OUT_DIR/unresolved.txt and gets
no end, and the script exits 1. OUT_DIR/comment.md is the comment; OUT_DIR/hunk-ends.tsv gives each
split hunk's set of ends, which must equal the set of its items' ends.
"""
import collections
import csv
import pathlib
import re
import subprocess
import sys
import tempfile

HEADS = {"5701": "940ad3a2b1fb", "5734": "26bc6a24f5f9", "5052": "9f9fed491c1e", "5200": "d6289a6f2de7"}
HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")
DECISION = "dispatch://INFRA-3570/comment/333376da-cccf-4154-a532-ebf31669adc3"
RULED = {
    ("5200", 3, "+", 176): ("1", ""),
    ("5200", 10, "-", 301): ("1", ""),
    ("5200", 10, "-", 348): ("1", "the closed head moved these words to +459, inside an added comment that ends by the fifth end"),
}


def git(repo, *args):
    return subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, check=True).stdout


def parse_diff(diff):
    files, cur, hunk, old, new = {}, None, 0, 0, 0
    for line in diff.split("\n"):
        if line.startswith("diff --git "):
            cur, hunk = {"old": None, "new": None, "hunks": {}}, 0
            continue
        if cur is None:
            continue
        if hunk == 0 and line.startswith("--- "):
            cur["old"] = line[4:].removeprefix("a/")
            continue
        if hunk == 0 and line.startswith("+++ "):
            cur["new"] = line[4:].removeprefix("b/")
            files[cur["new"] if cur["new"] != "/dev/null" else cur["old"]] = cur
            continue
        m = HUNK_RE.match(line)
        if m:
            old, new, hunk = int(m[1]), int(m[3]), hunk + 1
            cur["hunks"][hunk] = []
            continue
        if hunk == 0 or line == "":
            continue
        if line[0] == "-":
            cur["hunks"][hunk].append(("-", old, line[1:]))
            old += 1
        elif line[0] == "+":
            cur["hunks"][hunk].append(("+", new, line[1:]))
            new += 1
        elif line[0] == " ":
            old, new = old + 1, new + 1
    return files


def spans(nodespans, repo, commit, path):
    with tempfile.NamedTemporaryFile("w", suffix=".go") as f:
        src = git(repo, "show", f"{commit}:{path}")
        f.write(src)
        f.flush()
        out = subprocess.run([nodespans, f.name], capture_output=True, text=True, check=True).stdout
    nodes = []
    for row in out.splitlines():
        kind, a, b = row.split("\t")
        nodes.append((kind, int(a), int(b)))
    return nodes, src.split("\n")


def norm(lines):
    return " ".join(" ".join(lines).split())


class Side:
    def __init__(self, nodes, lines, items):
        self.comments = [(a, b) for k, a, b in nodes if k == "comment"]
        self.code = [(a, b) for k, a, b in nodes if k != "comment"]
        self.lines = lines
        self.items = items  # start line -> [item]

    def group(self, n):
        return next(((a, b) for a, b in self.comments if a <= n <= b), None)

    def holding(self, n):
        return sorted(((a, b) for a, b in self.code if a <= n <= b), key=lambda s: s[1] - s[0])

    def code_items(self, start):
        return [i for i in self.items.get(start, []) if not i["kind"].startswith("comment")]

    def comment_items(self, a, b):
        return [i for s, its in self.items.items() if a <= s <= b for i in its if i["kind"].startswith("comment")]


def one_end(items):
    ends = {i["end"] for i in items}
    return ends.pop() if len(ends) == 1 else None


def assign(lines, sides):
    """Each diff line's (end, note, items): items are those that decide its end; end is None, with
    the reason as note, where no rule decides it."""
    out = []
    for sign, n, text in lines:
        side = sides[sign]
        grp = side.group(n)
        if grp and (text.strip().startswith("//") or text.strip().startswith("/*") or grp[0] < n <= grp[1]):
            its = side.comment_items(*grp)
            end = one_end(its)
            out.append((end, "", its) if end else (None, f"comment group {grp[0]}-{grp[1]} has {len(its)} items, ends {sorted({i['end'] for i in its})}", []))
            continue
        holding = side.holding(n)
        decided = None
        if sign == "-" and holding and not side.code_items(holding[0][0]):
            a, b = holding[0]
            text_here = norm(side.lines[a - 1:b])
            head = sides["+"]
            kept = [(x, y) for x, y in head.code if norm(head.lines[x - 1:y]) == text_here]
            for x, y in kept:
                its = head.code_items(x)
                if its and one_end(its):
                    decided = (one_end(its), f"the closed head moved it to +{x}" if x == y else f"the closed head moved it to +{x} to +{y}", its)
                    break
            if decided is None and kept:
                out.append((None, f"-{a} to -{b} is kept at the closed head ({kept}) where no item starts", []))
                continue
        brace = text.strip() == "" or set(text.strip()) <= set("{}()[],;")
        if decided is None and holding and not side.code_items(holding[0][0]) and brace:
            # a brace or blank line of a node with no item of its own (a declaration whose header is
            # unchanged): the code items inside that node, else the nearest code items around it
            a, b = holding[0]
            inside = [i for s in range(a, b + 1) for i in side.code_items(s)]
            end = one_end(inside)
            decided = (end, "", inside) if end else ("?nearest", "", [])
        if decided is None:
            for a, b in holding:
                its = side.code_items(a)
                if its:
                    end = one_end(its)
                    decided = (end, "", its) if end else (None, f"node {a}-{b} has items of ends {sorted({i['end'] for i in its})}", [])
                    break
        if decided is None and not holding and text.strip() == "":
            decided = ("?nearest", "", [])
        if decided and decided[0] not in (None, "?nearest") and grp and grp[0] == n:
            # a code line with a trailing comment: its parts' ends
            trailing = side.comment_items(*grp)
            if one_end(trailing) == "5" and decided[0] == "1":
                decided = ("1", "adapted: the cleanup drops its trailing comment, which ends by the fifth end", decided[2] + trailing)
            elif one_end(trailing) != decided[0]:
                decided = (None, f"its code takes end {decided[0]} and its trailing comment ends {sorted({i['end'] for i in trailing})}", [])
        out.append(decided if decided else (None, f"held by {holding[:1]} with no item" if holding else "no node holds it and it is not blank", []))
    # a blank line or brace no item decides: the nearest code-item lines of its sign, before and after it, agreeing
    for k, (end, note, _) in enumerate(out):
        if end != "?nearest":
            continue
        sign = lines[k][0]
        code = lambda j: lines[j][0] == sign and out[j][0] not in (None, "?nearest") and not sides[sign].group(lines[j][1])
        before = next((j for j in range(k - 1, -1, -1) if code(j)), None)
        after = next((j for j in range(k + 1, len(lines)) if code(j)), None)
        donors = [out[j] for j in (before, after) if j is not None]
        ends = {d[0] for d in donors}
        out[k] = (ends.pop(), "", [i for d in donors for i in d[2]]) if len(ends) == 1 else (None, f"between code items of ends {[d[0] for d in donors]}", [])
    return out


def evidence(end, items):
    """What a range of end 2 or 3 rests on, read for that range alone: its items' groups, the `main`
    commits that hold them and the comments that record those ends."""
    if end not in ("2", "3"):
        return ""
    groups = sorted({f"#{i['pr']}/{i['group']}" for i in items})
    commits = sorted({c for i in items for c in i["main_commit"].split(";") if c})
    links = sorted({l for i in items for l in i["link"].split() if l})
    parts = [", ".join(groups)]
    if commits:
        parts.append("`main` " + ", ".join(f"`{c[:12]}`" for c in commits))
    if links:
        parts.append(", ".join(links))
    return "; ".join(parts)


def ranges(lines, ends):
    out = []
    for (sign, n, _), (end, note, items) in zip(lines, ends):
        note = "; ".join(p for p in (note, evidence(end, items)) if p)
        if out and out[-1]["sign"] == sign and out[-1]["end"] == end and out[-1]["b"] == n - 1 and note == out[-1]["note"]:
            out[-1]["b"] = n
        else:
            out.append({"sign": sign, "a": n, "b": n, "end": end, "note": note})
    return out


END_WORDS = {
    "1": "end 1",
    "2": "end 2",
    "3": "end 3",
    "4": "end 4",
    "5": "end 5",
}


def main():
    repo, items_path, head, cleanup, link, nodespans, out_dir = sys.argv[1:8]
    out_dir = pathlib.Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    with open(items_path) as f:
        items = list(csv.DictReader(f, delimiter="\t"))
    by_hunk = collections.defaultdict(list)
    for it in items:
        by_hunk[(it["pr"], it["file"], int(it["hunk"]))].append(it)
    split = sorted(k for k, v in by_hunk.items()
                   if any(i["end"] == "5" and i["link"] == link and i["kind"] == "comment" for i in v))
    bases = {pr: git(repo, "merge-base", "origin/main", HEADS[pr]).strip() for pr in sorted({k[0] for k in split})}
    diffs = {pr: parse_diff(git(repo, "diff", "--no-ext-diff", "--no-color", "--unified=3", "-M", bases[pr], HEADS[pr])) for pr in bases}
    unresolved, body, tsv, used = [], [], ["pr\tfile\thunk\tends\titem_ends"], set()
    for pr, file, hunk in split:
        change = diffs[pr][file]
        lines = change["hunks"][hunk]
        sides = {}
        for sign, commit, path in (("-", bases[pr], change["old"]), ("+", HEADS[pr], change["new"])):
            nodes, src = spans(nodespans, repo, commit, path)
            starts = collections.defaultdict(list)
            for it in by_hunk[(pr, file, hunk)]:
                if (it["deleted"] == "true") == (sign == "-"):
                    starts[int(it["old_line"] if sign == "-" else it["new_line"])].append(it)
            sides[sign] = Side(nodes, src, starts)
        ends = assign(lines, sides)
        for k, (sign, n, text) in enumerate(lines):
            ruled = RULED.get((pr, hunk, sign, n))
            if ruled is None:
                continue
            used.add((pr, hunk, sign, n))
            if ends[k][0] is not None:
                unresolved.append(f"#{pr} {file} hunk {hunk} {sign}{n}: ruled end {ruled[0]}, but the rules give end {ends[k][0]}")
            else:
                ends[k] = (ruled[0], ruled[1], [])
        for (sign, n, text), (end, note, _) in zip(lines, ends):
            if end is None:
                unresolved.append(f"#{pr} {file} hunk {hunk} {sign}{n}: {note}: {text.strip()[:100]}")
        got = sorted({e for e, _, _ in ends if e})
        want = sorted({i["end"] for i in by_hunk[(pr, file, hunk)]})
        tsv.append(f"{pr}\t{file}\t{hunk}\t{','.join(got)}\t{','.join(want)}")
        if got != want:
            unresolved.append(f"#{pr} {file} hunk {hunk}: range ends {got} differ from its items' ends {want}")
        parts = []
        for r in ranges(lines, ends):
            where = f"{r['sign']}{r['a']}" if r["a"] == r["b"] else f"{r['sign']}{r['a']} to {r['sign']}{r['b']}"
            what = END_WORDS.get(r["end"], "no end") if r["end"] else "no end"
            parts.append(f"{where} {what}" + (f" ({r['note']})" if r["note"] else ""))
        body.append((pr, file, hunk, parts))
    for key in sorted(set(RULED) - used):
        unresolved.append(f"ruling {key} names no line of a split hunk")
    pathlib.Path(out_dir, "hunk-ends.tsv").write_text("\n".join(tsv) + "\n")
    pathlib.Path(out_dir, "unresolved.txt").write_text("".join(u + "\n" for u in unresolved))
    text = [
        "**R3's ends of the carried hunks this pull request holds in part, line by line.** "
        f"A person directed that the merge bring back no comment `main`'s cleanup removed, and that the cleanup apply to this pull request ([their words]({DECISION})). "
        + (f"At #10646's head `{head}`, the comment cleanup, " if head == cleanup else f"At #10646's head `{head}`, after the comment cleanup `{cleanup}`, ")
        + "each hunk below keeps its code and loses the comment lines it added. "
        "Each hunk is numbered as the ledger numbers it, file by file in `git diff --no-ext-diff --unified=3 -M <merge base> <closed head>`, "
        "and each of its added lines (+N, at the closed head) and removed lines (-N, at the merge base) is in exactly one range.",
        "",
        f"- End 5: an added comment line the head no longer holds; the person's answered decision refuses it ({DECISION}).",
        f"- End 1: held at the head, an added line by its code there and a removed line by its absence; the comment cleanup `{cleanup[:12]}` adapts the hunk by removing its comment lines, and the ledger's line for the hunk's group names that commit and why.",
        "- End 2 or 3: the range's items, their hunk group and the `main` commit that holds them, and the comment that records that end.",
        "- A blank line or brace takes the end of the statement or declaration that holds it, a deleted statement the closed head moved takes the end of the item that holds it there, and a line the rules leave open takes the end the architect ruled (Envoy 0da95b77).",
        "",
        "Merge bases: " + ", ".join(f"`{b}` (#{', #'.join(p for p in bases if bases[p] == b)})" for b in sorted(set(bases.values()))) + ".",
    ]
    for pr in sorted({k[0] for k in split}):
        text += ["", f"**#{pr}**, closed head `{HEADS[pr]}`:", ""]
        for p, file, hunk, parts in body:
            if p == pr:
                text.append(f"- `{file}`, hunk {hunk}: " + "; ".join(parts) + ".")
    pathlib.Path(out_dir, "comment.md").write_text("\n".join(text) + "\n")
    print(f"{len(split)} split hunks, {len(unresolved)} unresolved; comment {len(chr(10).join(text))} characters")
    sys.exit(1 if unresolved else 0)


if __name__ == "__main__":
    main()
