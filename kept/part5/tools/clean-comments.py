"""Write tests/models/way-a/way_a.qnt from a snapshot of way A's model.

usage: python3 -I clean-comments.py <snapshot.qnt> <out.qnt> [<rewrites.txt>]

It changes comments only: it drops or rewrites what cites a Dispatch issue, a document's version, a person or a
file outside the repository. It fails, and writes nothing, when a citation is left or when the text without
comments differs from the snapshot's.
"""
import re
import sys
import textwrap

WIDTH = 120
HEX = r"[0-9a-f]{8}"
ATOM = (
    r"(?:dispatch://\S+?(?=[\s,;)]|$)|the draft|[Dd]raft(?: v\d+)?|version \d+|v\d+|INFRA-\d+(?:'s)?|" + HEX + r"|"
    r"torx#\d+(?: \(NATS [\d.]+\))?|issue \d+|R\d+|BRIEF\d+|"
    r"(?:points?|lines?|rows?|steps?|items?|rules?|cases?|row) [\w-]+(?:(?:, | and | to )\d+)*|"
    r"\"[^\"]*\"|of|and|in|with|by|on|at|\d\d:\d\dZ|decision \(\w\)|case|form|,|;|:|\s)"
)
CITES = re.compile(r"dispatch://|INFRA-|draft|\bv\d+\b|torx|\b" + HEX + r"\b|\bitem \d|BRIEF")
GROUP = re.compile(r" ?\(([^()]*(?:\(NATS [\d.]+\)[^()]*)?)\)")
LEFT = re.compile(
    r"dispatch://|INFRA-\d|\b[Dd]raft|\bv\d{2,3}\b|\bversion \d+|\bout/|run-wa|-wa/|\.sh\b|\.txt\b|\.log\b|(?<!README)\.md\b|torx|"
    r"[Rr]ound \d|\b[Ii]ssue \d|BRIEF|[Cc]aller|[Mm]odeler|\b(?=[0-9a-f]*\d)(?=[0-9a-f]*[a-f])" + HEX + r"\b|"
    r"\b[Ii]tem \d|December|/legion/|\b[HL]\d+-\d|today's|\(the page,|\d\d:\d[\dx]Z|\b(?:modes|sessions)/|fails on the form|on the form it"
)


def drop_groups(text):
    def one(match):
        inner = match.group(1)
        if CITES.search(inner) and re.fullmatch(ATOM + "+", inner):
            return ""
        return match.group(0)

    return GROUP.sub(one, text)


def prefix(match):
    return match.group(1) if CITES.search(match.group(0).lower()) or CITES.search(match.group(0)) else match.group(0)


def paragraphs(lines):
    """Yield (first line, lines, indent, bullet, text) for each paragraph of whole-line comments."""
    i = 0
    while i < len(lines):
        head = re.match(r"^(\s*)//(\s*)(.*)$", lines[i])
        if not head or not head.group(3) or head.group(3).startswith("-*-"):
            i += 1
            continue
        indent, gap, text = head.groups()
        bullet = "- " if text.startswith("- ") else ""
        texts, start = [text], i
        i += 1
        while i < len(lines) and not text.startswith("----"):
            more = re.match(r"^(\s*)//(\s*)(.*)$", lines[i])
            if not more or more.group(1) != indent or not more.group(3) or more.group(3).startswith("- "):
                break
            if len(more.group(2)) != len(gap) + (len(bullet) if len(texts) > 1 or bullet else 0):
                break
            texts.append(more.group(3))
            i += 1
        yield start, i, indent, gap, bullet, " ".join(texts)


def wrap(indent, gap, bullet, text):
    first = f"{indent}//{gap}"
    return textwrap.wrap(text, WIDTH, initial_indent=first, subsequent_indent=first + " " * len(bullet),
                         break_long_words=False, break_on_hyphens=False)


def code(lines):
    out = []
    for line in lines:
        bare = re.sub(r"//.*$", "", line).rstrip()
        if bare or not line.strip():
            out.append(bare)
    return "\n".join(out)


def main():
    source = open(sys.argv[1]).read()
    lines = source.split("\n")
    rewrites = []
    if len(sys.argv) > 3:
        for row in open(sys.argv[3]).read().split("\n"):
            if row and not row.startswith("#"):
                old, new = row.split(" => ", 1)
                rewrites.append((old, new))
    used = [0] * len(rewrites)

    def edit(text):
        before = text
        text = drop_groups(text)
        text = re.sub(r"(^|(?<=[.:] )|(?<=\) ))(?:" + ATOM + r")+: (?=\w)", prefix, text)
        text = re.sub(r"INFRA-\d+'s (?:" + HEX + r"(?:, | and )?)*(?=[a-z])", "", text)
        for n, (old, new) in enumerate(rewrites):
            if old not in text and text != before:
                text = re.sub(r" +([:,.;])(?=\s|$)", r"\1", text)
            if old in text:
                used[n] += text.count(old)
                text = text.replace(old, new)
        text = re.sub(r"\b(the|The) draft\b", r"\1 design", re.sub(r" +([:,.;])(?=\s|$)", r"\1", text)) if text != before else re.sub(r"\b(the|The) draft\b", r"\1 design", text)
        return text

    out, at = [], 0
    for start, end, indent, gap, bullet, text in paragraphs(lines):
        out += lines[at:start]
        new = edit(text)
        if new == text:
            out += lines[start:end]
        elif new:
            out += wrap(indent, gap, bullet, new[:1].upper() + new[1:] if text[:1] != new[:1] and not re.match(r"[a-z]\w*\d|[a-z]+[A-Z]", new) else new)
        at = end
    out += lines[at:]
    for i, line in enumerate(out):
        if "//" in line and line.split("//")[0].strip():
            head, tail = line.split("//", 1)
            out[i] = head + "//" + edit(tail)
    problems = [f"{i + 1}: {line.strip()[:200]}" for i, line in enumerate(out) if "//" in line and LEFT.search(line.split("//", 1)[1])]
    problems += [f"unused rewrite: {old[:120]}" for n, (old, _) in zip(used, rewrites) if n == 0]
    if code(lines) != code(out):
        problems.append("the text without comments differs")
    if problems and "-v" in sys.argv:
        for _, _, _, _, _, text in paragraphs(out):
            if LEFT.search(text):
                print("P\t" + text)
    if problems:
        sys.exit("\n".join(problems) + f"\n{len(problems)} problems; nothing written")
    open(sys.argv[2], "w").write("\n".join(out))


main()
