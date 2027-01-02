"""Remove each Go row of bazel/test-case-exceptions.tsv whose case no tracked *_test.go declares.

A stale row keeps an exception for a case that no longer exists, and a later case of the same name
would run under it without its cap check, so //bazel/casecap:check fails on one and prints this
command. It removes each such row and its line in the target's cap fragment.

The Go census (bazel/casecap/census/main.go -declared) parses each tracked *_test.go of the working
tree, whatever its build constraint, and takes a case as the pinned rules_go test main or go test
does. A deletion that is not committed yet counts, and text in a string or a comment is no case. A
file whose name starts with a dot, or with _ other than _cgo, declares nothing, since neither compiles
it. A case whose parameter does not name testing's type through its file's own import of testing
counts unless the file alone shows that no build makes it testing's. The command reads the table
with the inventory's parser, and checks all it will write before it writes anything. It refuses,
and changes nothing, when it cannot read the declared cases or reads none (a tracked *_test.go
whose name it reads outside a sparse checkout, among them); when the inventory's parser
rejects the table; when a path to the table or a fragment passes through a symbolic link; when a
fragment of a target with a stale row is not exactly the lines of that target's rows in the table,
as the inventory requires; when removing the rows would leave a fragment empty (the target's BUILD
file then declares a fragment that must go); and when a file it must write is not writable or its
new text cannot be written beside it. It replaces the files only when every new text is written, the
table last. If a replacement fails, it puts each old text back; an old text that cannot go back
stays beside its file, and the error names it. A fragment that already holds only the rows to
keep, as a run that stopped before the table leaves it, counts as the target's rows.

Usage, at the root of the checkout: python3 bazel/casecap/prune_stale.py
From another directory, give the script's path: it finds the checkout from the path of the script.
LEGION_CASECAP_CENSUS may name a built census binary to run in place of `go run` over its source; the
Bazel tests of //bazel/casecap set it.
"""

import contextlib
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
from collections import defaultdict
from pathlib import Path

if __name__ == "__main__":
    # Run as a script, the tool imports the inventory's parser from the bazel directory.
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from casecap.graph import HEADER, fragment_text, read_rows  # noqa: E402

COMMAND = "python3 bazel/casecap/prune_stale.py"
TABLE = Path("bazel/test-case-exceptions.tsv")
FRAGMENTS = Path("bazel/casecap/fragments")
CENSUS = "./bazel/casecap/census/main.go"
PART = r"[A-Za-z0-9_.+=,@~-]+"
LABEL = re.compile(rf"//((?:{PART}/)*{PART})?:((?:{PART}/)*{PART})")


class Refused(Exception):
    pass


def run_census(root, args, data):
    """The standard output of the Go census, run in root with args on data.

    A census binary named by a relative path is found from the caller's directory, not root's."""
    binary = os.environ.get("LEGION_CASECAP_CENSUS")
    if binary and os.sep in binary:
        binary = os.path.abspath(binary)
    command = [binary, *args] if binary else ["go", "run", str(Path(root).resolve() / CENSUS), *args]
    try:
        census = subprocess.run(
            command, input=data, env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
            cwd=root, capture_output=True, check=False,
        )
    except OSError as error:
        raise Refused(f"the census did not run: {error}") from error
    if census.returncode != 0:
        raise Refused(
            f"the census exited {census.returncode}: {census.stderr.decode(errors='replace').strip()}"
        )
    return census.stdout


def declared_go_cases(root):
    """Each Go case that a tracked *_test.go of root's working tree declares."""
    try:
        listed = subprocess.run(
            ["git", "ls-files", "-z", "-t", "--", "*.go"], cwd=root, capture_output=True, check=False,
        )
    except OSError as error:
        raise Refused(f"declared Go cases UNKNOWN: git did not run: {error}") from error
    if listed.returncode != 0:
        raise Refused(
            f"declared Go cases UNKNOWN: git ls-files exited {listed.returncode}: "
            f"{listed.stderr.decode(errors='replace').strip()}"
        )
    # Neither go test nor the rules_go builder compiles a file whose name starts with a dot, or with _
    # other than _cgo, so it declares no case.
    entries = [
        (tag, name) for tag, _, name in (entry.partition(b" ") for entry in listed.stdout.split(b"\0") if entry)
        if not os.path.basename(name).startswith(b".")
        and not (os.path.basename(name).startswith(b"_") and not os.path.basename(name).startswith(b"_cgo"))
    ]
    # A sparse checkout leaves a tracked file out of the working tree without deleting it.
    tests_outside = [
        os.fsdecode(name) for tag, name in entries
        if tag == b"S" and name.endswith(b"_test.go") and not (root / os.fsdecode(name)).is_file()
    ]
    if tests_outside:
        raise Refused(
            f"declared Go cases UNKNOWN: {len(tests_outside)} tracked *_test.go files are outside the "
            f"sparse checkout, such as {tests_outside[0]}"
        )
    # A tracked file that the working tree deletes declares nothing.
    files = [
        os.fsdecode(name) for _, name in entries
        if name.endswith(b"_test.go") and (root / os.fsdecode(name)).is_file()
    ]
    data = b"".join(os.fsencode(file) + b"\0" for file in files)
    try:
        output = run_census(root, ["-declared"], data)
    except Refused as error:
        raise Refused(f"declared Go cases UNKNOWN: {error}") from error
    lines = output.split(b"\n")
    if lines.pop():
        raise Refused("declared Go cases UNKNOWN: the census output does not end with a line break")
    names = {line.rpartition(b"\t")[2].decode() for line in lines}
    if not names:
        raise Refused(
            f"declared Go cases UNKNOWN: the census read {len(files)} tracked *_test.go files "
            f"under {root} and found no case"
        )
    return names


def plain_path(root, path):
    """Refuse a path under root that is, or passes through, a symbolic link."""
    for step in (path, *path.parents):
        if step != Path(".") and (root / step).is_symlink():
            raise Refused(f"{path}: {step} is a symbolic link")


def fragment_of(label):
    match = LABEL.fullmatch(label)
    if not match or any(part in (".", "..") for part in f"{match[1] or ''}/{match[2]}".split("/")):
        raise Refused(f"{TABLE}: {label!r} is not a main repository target")
    package, name = match[1], match[2]
    return FRAGMENTS / package / f"{name}.tsv" if package else FRAGMENTS / f"{name}.tsv"


def plan(root):
    """The new text of each file to write, and the (label, case) rows it removes."""
    declared = declared_go_cases(root)
    plain_path(root, TABLE)
    content = (root / TABLE).read_bytes()
    # The inventory splits the table at line feeds alone: a Bun title may hold any other line break.
    lines = content.split(b"\n")
    if lines[0] != HEADER.encode() or lines.pop():
        raise Refused(f"{TABLE}: not the header {HEADER!r} and rows, each ended by a line feed")
    try:
        rows = read_rows(content, TABLE)
    except ValueError as error:
        raise Refused(f"the inventory's parser rejects the table: {error}") from error
    caps = defaultdict(dict)
    for (label, _, case), row in rows.items():
        caps[label][case] = row.cap
    kept, removed = [lines[0]], defaultdict(list)
    for line in lines[1:]:
        fields = line.decode().split("\t")
        if fields[1:2] == ["go"] and json.loads(fields[2])[0] not in declared:
            removed[fields[0]].append(fields[2])
        else:
            kept.append(line)
    writes = {}
    for label, cases in sorted(removed.items()):
        fragment = fragment_of(label)
        plain_path(root, fragment)
        if not (root / fragment).is_file():
            raise Refused(f"{fragment}: missing, and {label} has {len(cases)} stale Go rows")
        left = {case: cap for case, cap in caps[label].items() if case not in cases}
        # The inventory holds the fragment to exactly the table's rows of its target. A run that
        # stopped after it replaced the fragment and before the table left it at the rows to keep.
        if (root / fragment).read_bytes() not in (
            fragment_text(caps[label]).encode(), fragment_text(left).encode(),
        ):
            raise Refused(
                f"{fragment}: not the {len(caps[label])} lines of {label}'s rows in {TABLE}; "
                "run bazel/test-inventory.sh"
            )
        if not left:
            raise Refused(
                f"{fragment}: removing the {len(cases)} stale Go rows of {label} would empty it; "
                f"remove the fragment and its cap from {label}'s BUILD file by hand"
            )
        writes[fragment] = fragment_text(left).encode()
    if removed:
        # The table comes last, so a run that stops leaves its stale rows for the next run to find.
        writes[TABLE] = b"".join(line + b"\n" for line in kept)
    return writes, [(label, case) for label, cases in sorted(removed.items()) for case in cases]


class Unfinished(Exception):
    pass


def discard(names):
    for name in names:
        with contextlib.suppress(OSError):
            os.unlink(name)


def link_beside(path):
    """A second link to path, under a short new name in its directory: a name made from path's own
    could pass the length that the file system allows."""
    for _ in range(100):
        name = path.parent / f".prune-old-{secrets.token_hex(4)}"
        try:
            os.link(path, name)
        except FileExistsError:
            continue
        return name
    raise FileExistsError(f"no free name beside {path}")


def write_all(root, writes):
    """Write every file of writes or none. Each new text goes to a new file beside its path, and each
    old text keeps a second link beside it, both under short names. Only when all are written does
    each new file replace its path, within its own directory, in the order of writes, the table
    last. If a replacement fails, each old text goes back. One that cannot stays beside its file and
    the error names it; the table then still holds the stale rows, and the next run finishes the
    work."""
    for path in writes:
        if not os.access(root / path, os.W_OK):
            raise Refused(f"{path}: not writable")
    staged = []
    try:
        for path, data in writes.items():
            target = root / path
            with tempfile.NamedTemporaryFile(dir=target.parent, prefix=".prune-new-", delete=False) as file:
                staged.append([file.name, None, target])
                file.write(data)
            shutil.copymode(target, file.name)
            staged[-1][1] = link_beside(target)
    except OSError as error:
        discard(name for new, old, _ in staged for name in (new, old) if name)
        raise Refused(f"{path}: cannot write it: {error}") from error
    for done, (new, _, target) in enumerate(staged):
        try:
            os.replace(new, target)
        except OSError as error:
            # Each old text goes back on its own: one that cannot must not keep the next from going back.
            lost = []
            for _, old, changed in staged[:done]:
                try:
                    os.replace(old, changed)
                except OSError as undo:
                    lost.append((changed, old, undo))
            kept = {old for _, old, _ in lost}
            discard(name for new, old, _ in staged for name in (new, old) if name not in kept)
            if lost:
                raise Unfinished(
                    f"{target.relative_to(root)}: cannot replace it: {error}; "
                    + "; ".join(
                        f"nor could it put back the old text of {changed.relative_to(root)}, kept as "
                        f"{old.relative_to(root)}, because {undo}"
                        for changed, old, undo in lost
                    )
                    + f"; the table still holds the stale rows, so run {COMMAND} again to finish"
                ) from error
            raise Refused(f"{target.relative_to(root)}: cannot replace it: {error}") from error
    discard(old for _, old, _ in staged)


def main():
    root = Path(__file__).resolve().parents[2]
    try:
        writes, removed = plan(root)
        write_all(root, writes)
    except Refused as error:
        print(f"prune_stale: {error}; changed nothing", file=sys.stderr)
        return 1
    except Unfinished as error:
        print(f"prune_stale: {error}", file=sys.stderr)
        return 1
    for label, case in removed:
        print(f"removed {label} go {case}")
    if removed:
        print(f"removed {len(removed)} stale Go rows of {len({label for label, _ in removed})} targets")
    else:
        print("no stale Go rows")
    return 0


if __name__ == "__main__":
    sys.exit(main())
