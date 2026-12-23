#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import re
import sys
from pathlib import Path

ROOTS = (Path("packages/dispatch/web/src"), Path("packages/proof-editor/src"))
# The one module a reader's place is read and written through, in its two files.
PLACE = Path("packages/dispatch/web/src/features/doc/readers-place.ts")
OFFSET = Path("packages/dispatch/web/src/lib/readers-offset.ts")
MODULE = (PLACE, OFFSET)

READ = re.compile(
    r"\bscrollY\b|\bpageYOffset\b|\bdocumentElement\??\.scrollTop\b|\bscrollingElement\b"
)
# An assignment: an `=` that is no comparison and no arrow, or any compound one - `+=`, `*=`,
# `**=`, `??=`, `||=`, `>>>=` and the rest.
ASSIGN = r"\s*(?:\*\*|\?\?|\|\||&&|>>>|<<|>>|[-+*/%&|^])?=(?![=>])"
# `scrollTop` by name or by bracketed name.
TOP = r"""(?:\.scrollTop|\[\s*["'`]scrollTop["'`]\s*\])"""
# The calls that move a scroll, written once: the call by name and the call by bracketed name
# are both built from this one list.
NAMES = r"(?:scrollTo|scrollBy|scrollIntoView|scrollIntoViewIfNeeded|scroll)"
# A call, plain or optional, or made through `.call` or `.apply`.
CALL = r"\s*(?:(?:\?\.|\.)\s*(?:call|apply)\s*)?(?:\?\.)?\("
WRITE = re.compile(
    TOP + ASSIGN
    + r"|" + TOP + r"\s*(?:\+\+|--)"
    # `++` or `--` before the receiver, which is a name, a member chain or an index of one: a
    # name begins it and each `]` closes a `[` of its own, so `rows[++i].scrollTop` is the read
    # it is.
    + r"|(?:\+\+|--)\s*[\w$][\w$.]*(?:\[[^\]]*\][\w$.]*)*" + TOP + r"(?![\w$])"
    + r"|\b" + NAMES + CALL
    + r"""|\[\s*["'`]""" + NAMES + r"""["'`]\s*\]""" + CALL
)
# Where a line opens a comment: `//`, `/*`, JSX's `{/*`, or a run of `*` only where whitespace,
# a `/` or the line's end follows it, so a generator method (`*walk() {`) is code.
OPENER = re.compile(r"^\s*(?://|\{/\*|/\*|\*+(?![^\s/]))")
# Text in a comment: a reason has some, where an empty `//`, a `/**/`, or a line holding only
# the ` */`, ` **/` or JSX `*/}` that closes a comment has none - and what a closer ends was
# written about whatever stood before the site under it.
TEXT = re.compile(r"\w")


def is_test(path: Path) -> bool:
    return ".test." in path.name or "__tests__" in path.parts


def code_of(line: str) -> str:
    """The code a line holds once the comments it begins with are taken off: all of it for a
    line that opens no comment, the rest after each `/* … */` or `*/` that closes on it, and
    nothing for a line that is comment to its end."""
    rest = line
    while (opener := OPENER.match(rest)) is not None:
        token = opener.group().lstrip()
        if token == "//":
            return ""
        # A closer begins after an opening `/*`, never inside it (`/*/` closes nothing), and may
        # be the last `*` of a run that continues a comment opened above (` **/`).
        start = opener.end() if token.endswith("/*") else opener.end() - len(token)
        closer = rest.find("*/", start)
        if closer == -1:
            return ""
        # A `}` after the closer, spaces aside, is the end of JSX's `{/* … */}`, whether its
        # `{/*` opened on this line or on one above. A comment this line opens with a bare `/*`
        # is no JSX comment, so a `}` after it is code and the line is no reason.
        rest = rest[closer + 2 :]
        if token.startswith("{") or not token.startswith("/"):
            rest = re.sub(r"^\s*\}", "", rest)
    return rest


def is_reason(line: str) -> bool:
    return code_of(line).strip() == "" and TEXT.search(line) is not None


roots = ", ".join(str(root) for root in ROOTS)
module = " and ".join(str(path) for path in MODULE)

# A root that is not there holds no file, so a scan of it finds no site and would end in the
# clean scan below over code it never read. The module's files are the ones the scan leaves out
# and the ones every refusal sends a site to, so they have to be there too.
missing = [(root, "directory", "ROOTS") for root in ROOTS if not root.is_dir()]
missing += [(path, "file", "MODULE") for path in MODULE if not path.is_file()]
if missing:
    for path, kind, name in missing:
        print(f"::error::{path}: no such {kind}, though this check names it in {name}")
        print(f"{path}: no such {kind} (named in {name})", file=sys.stderr)
    print(
        "\nThis check reads every .ts and .tsx file under each root in ROOTS and holds each scroll "
        "site there to the module in MODULE. A root that is not there reads as one with no site in "
        "it, so the scan would pass over code it never read. Where a root or the module moved or "
        "was renamed, name it where it now stands in .github/scripts/check-readers-place.sh.",
        file=sys.stderr,
    )
    sys.exit(1)

files = 0
sites = 0
bare: list[tuple[Path, int, str, str]] = []

for root in ROOTS:
    for path in sorted(root.rglob("*")):
        if path.suffix not in (".ts", ".tsx") or not path.is_file():
            continue
        if path in MODULE or is_test(path):
            continue
        files += 1
        lines = path.read_text().splitlines()
        for index, line in enumerate(lines):
            code = code_of(line)
            reads = READ.search(code)
            writes = WRITE.search(code)
            if reads is None and writes is None:
                continue
            sites += 1
            if index > 0 and is_reason(lines[index - 1]):
                continue
            what = "reads where the reader is" if reads is not None else "writes a scroll"
            bare.append((path, index + 1, what, line.strip()))

# Every root is there and none of them holds a file this reads: a scan of nothing is no clean
# scan either.
if files == 0:
    print(f"::error::read no .ts or .tsx file under {roots}")
    print(
        f"Read no .ts or .tsx file under {roots}, tests and {module} aside: a scan that reads no "
        "file finds no site to refuse, so it says nothing of the tree.",
        file=sys.stderr,
    )
    sys.exit(1)

if bare:
    print(
        f"{len(bare)} of {sites} scroll sites outside {module} carry no reason on the line "
        "above them:",
        file=sys.stderr,
    )
    for path, line, what, text in bare:
        print(f"::error file={path},line={line}::{path}:{line}: {what} outside {module}")
        print(f"  {path}:{line} ({what})", file=sys.stderr)
        print(f"    {text}", file=sys.stderr)
    print(
        f"\nEach one is a reading of where a reader is, or a write that moves them, taken outside "
        f"the one module that knows which box scrolls the document. Take it through {module}: read "
        "with `whereTheReaderIs(whatScrolls(element))`, `scrollportTop` or `scrollportHeight`, and "
        "write with `moveTheScroll`, `moveTheBox`, `putTheBoxAt` or `placeInView`, each of which "
        "records where the page's own place-keeping left that box so a landing correction can tell "
        "it from the reader (`refocus-when-settled.ts`). Where the site really is not the page's "
        "place-keeping - a ProseMirror transaction's own `scrollIntoView()` flag, the editor's "
        "focus scroll inside its own DOM, a popover's or a panel's own scroll box - write that "
        "reason on the line directly above it.",
        file=sys.stderr,
    )
    sys.exit(1)

print(
    f"every one of the {sites} scroll sites outside {module} carries a reason "
    f"({files} files under {roots}, tests aside)"
)
PY
