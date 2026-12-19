#!/usr/bin/env bash
# Every reading of where a reader is, and every write that moves them, goes through
# packages/dispatch/web/src/features/doc/readers-place.ts, or through
# packages/dispatch/web/src/lib/readers-offset.ts, which holds the one reading and the record of
# the page's own moves apart from the keyboard registry `readers-place.ts` reaches, so that
# programs with no Vite types, and `lib/`, which imports nothing from `features/`, can import them.
#
# That module takes the box that scrolls the document - `whatScrolls`, the page itself being its
# `null` case - and it records where the page's own place-keeping left that box (`moveTheScroll`,
# `moveTheBox`, `putTheBoxAt`, `placeInView`, read back by `thePageLeftItThere`). Both halves are
# load-bearing. A surface that reads `window.scrollY` is right only while the page is the box that
# scrolls: in the Inbox's reading column the window's offset is a number the reader never moves, so
# a place recorded from it is the wrong place and a test of whether the reader is at the top
# answers the page's top rather than the column's. A surface that writes a scroll directly leaves
# no record, so the landing correction that watches the same box (`refocus-when-settled.ts`) reads
# the page's own correction as the reader taking the column over, stops watching, and leaves the
# reader wherever a late-drawn diagram or panel pushed them.
#
# Nothing in the type system says so. Each of these is one plain line, every browser offers it on
# every element, and the two packages had eighty-two of them between them, seventy-nine with no
# reason above them, at `main` af1d34ae, the commit this branch stands on, counted there by the
# patterns below: each one read right on the page it was written for and wrongly on the other
# surface.
# Closing a class of defect in the tree does not keep it closed, so this check holds the tree to
# the one module.
#
# Its reach is the product code of the two packages: every .ts and .tsx file under
# packages/dispatch/web/src and packages/proof-editor/src, less the module itself. A root or the
# module that is not there fails the check by name, and so does a scan that reads no file at all:
# a root that moved holds no file to refuse, and would read as a clean scan of nothing. It reads
# each line of those files on its own, and on it refuses
#   * a read of `scrollY` or `pageYOffset` by any spelling - `window.scrollY`, or the bare name
#     a destructuring leaves behind (`const { scrollY } = window`) - a read of
#     `documentElement.scrollTop` or `documentElement?.scrollTop`, or a mention of
#     `scrollingElement`, which is that same box of the page under another name: these are "how
#     far down the page the reader is";
#   * a write of `scrollTop`, by name (`.scrollTop`) or by bracketed name (`["scrollTop"]`),
#     with `=` or any compound assignment (`+=`, `-=`, `*=`, `**=`, `??=`, `||=`, `&&=` and the
#     rest), the `=` ending its own line included where a formatter has put a long value on the
#     next one, with `++` or `--` after it, or with `++` or `--` before it where the receiver is
#     a name, a member chain or an index of one (`++box.scrollTop`, `--rows[i]["scrollTop"]`);
#     and
#   * a call of `scrollTo(`, `scrollBy(`, `scrollIntoView(`, `scrollIntoViewIfNeeded(` or
#     `scroll(` - the alias of `scrollTo`, on a receiver or on none - by name or by bracketed
#     name (`window["scrollTo"](`), each of them made plainly, optionally (`scrollIntoView?.(`)
#     or through `.call(` or `.apply(`, which are the ways a scroll is moved. The five names are
#     written once (`NAMES`, below), and both forms are built from that one list.
# `check-readers-place.test.sh` holds the cases for these spellings, and is the list of them.
# Reads of `element.scrollTop` other than the document element's are left alone, a comparison
# (`box.scrollTop >= n`) among them: that is a box's own geometry, which `whereTheReaderIs` is
# itself written in terms of and which a scroller may legitimately measure (`use-live-follow.ts`
# asks how far from its live end it stands).
# One further shape is outside the rule rather than missed by it: `scrollLeft` is how far across
# a box stands, which is not where a reader is in a document. A `scroll(` with no receiver is
# read as a site, because `scroll({ top: 0 })` on its own is the window's own alias, and a local
# function of that name is renamed rather than excused - the tree holds none today.
#
# What it does not read. A text check is as wide as its patterns, and JavaScript has more
# spellings of a property than a pattern over one line lists, so these pass it unrefused:
#   * `++` or `--` before a receiver written through a non-null `!`, parentheses or a call -
#     `++ref.current!.scrollTop`, `++(box).scrollTop`, `++(el as HTMLElement).scrollTop`,
#     `++g().scrollTop` - where the same step after any of those receivers is refused; neither
#     package holds such a step today;
#   * a site the formatter has split over two lines so that neither line holds a shape it reads;
#   * a call taken off its receiver without being made (`const go = window.scrollTo`, a
#     `.bind(`); and
#   * every other spelling the three kinds it refuses do not name - a property name computed at
#     run time, `Reflect.set`, a name held in a variable of its own.
# A spelling outside what it reads is the reviewer's to catch, not this check's: it is widened
# to one only where the tree holds a live site of it.
#
# Test files are not among the files it reads - `*.test.ts`, `*.test.tsx`, and anything under a
# `__tests__` directory. A unit test of this behaviour is the browser: its harness defines
# `window.scrollY`, writes `scrollTop` to stand for the reader's own hand on the scrollbar, and
# asserts on both to say where the page left the reader. Those sites - 520 of them in the change
# that adds this check - are the measurement rather than the thing measured, and 424 of them
# carry no reason above them, so a check that refused them would be answered by 424 reason lines
# that each said "this is a test", which buys a reader nothing. A test cannot introduce the
# defect either: the class is a surface reading or writing the wrong box, and no test ships.
#
# The escape is the one the fireEvent gate has (`check-fireevent-reasons.sh`): a comment on the
# line directly above the site, saying why this site is not the page's place-keeping. Three
# kinds of site have one in the change that adds this check, each a scroll it really makes:
# a ProseMirror transaction's own `scrollIntoView()` flag, applied to the text the reader has
# just typed (packages/proof-editor/src/ask-content.ts and trailing-newline-input.ts); the
# editor's own focus scroll of a mark or a block (`focusMark` and `focusBlock`,
# packages/proof-editor/src/lib.ts); and a scroll of a box no place-keeping of the page watches -
# a popover's, a drawer's or an open panel's own scroll box (features/agent-view/
# ReferenceTriggers.tsx, features/issue-page/identity-block.ts,
# `packages/dispatch/web/src/components/AnchoredPanel.tsx#scrollToShow`). Why each is not the
# page's place-keeping is written above each site, and only there, since that line is what this
# check reads.
# The window is one line rather than the five the fireEvent gate allows, because each of these
# sites is a statement of its own and the reason has to stand against the site it excuses: a
# reason five lines up is a reason for whatever was there when it was written.
#
# What it buys and what it does not. It makes an unexamined reading or write, in any of the
# spellings it reads, impossible to add: the only way one lands is under a line of prose a
# reviewer can read and judge. Any comment with a word in it satisfies the check, so whether a
# reason is a true one is the reviewer's to judge, as it is for the fireEvent gate. A gate
# checks what a program can check.
#
# A comment is a line whose trimmed text begins with `//`, `/*`, JSX's `{/*`, or a run of `*`
# that whitespace, a `/` or the line's end follows, and nothing else is: a `//` inside a string,
# a `*` in arithmetic, or the `*` of a generator method (`*walk() {`) is code in both places
# this reads a line - on the site's own line, where a URL would otherwise make the site prose,
# and on the line above it, where the same URL would otherwise count as a reason. A comment that
# closes on its line gives the rest of the line back to code: what follows a `/* … */` or the
# `*/` of a comment opened above (`/* fine */ window.scrollTo(0, 0);`) is read as code in both
# places too, so a site there is counted and the line is no reason for the one under it. The `}`
# that ends JSX's `{/* … */}` goes with the `*/` before it, wherever the `{/*` opened, so a JSX
# reason written over two lines is a reason as one written on a single line is. A site written
# inside a real comment is prose and is not counted, which is what lets this file's own siblings
# name `scrollIntoView(` while explaining a rule. A comment with no word in it is no
# reason: an empty `//` or `/**/`, and a line holding nothing but the ` */`, ` **/` or JSX `*/}`
# that closes a comment, since what that ends was written about whatever stood above the site,
# so a site under it is bare.
#
# Run from anywhere: .github/scripts/check-readers-place.sh
# CI runs it as //.github/scripts:check_readers_place, and its tests as
# //.github/scripts:check_readers_place_test, each in a test leg of ci.yaml.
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
