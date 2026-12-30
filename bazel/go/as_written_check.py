"""Every rule that reads the Go sources of its deps must read them as a person wrote them.

A rule that takes the srcs or embedsrcs out of a GoArchive and keeps the source files alone gets
nothing of a package under //bazel/go:record, where a package's sources are the recorder's
rewritten copies and those are generated. The silence is the danger: the rule still builds, and its
output is short by every first-party package. bazel/go/record.bzl's AS_WRITTEN transition is the
cure, and this check holds each such rule to it.

The list of rules is derived from the sources, not kept by hand: a new reader fails the check until
it takes the transition, and this file names none of them.

Usage: as_written_check.py <.bzl file>...
"""

import re
import sys

# A rule implementation reads a GoArchive through one of these, and reads the source files of what
# it finds through the other. Both are needed: a rule that reads an archive for its export data or
# its import path alone is no reader of sources.
ARCHIVE = re.compile(r"\bGoArchive\b|\bgo_archive\(")
SOURCES = re.compile(r"\.srcs\b|\._embedsrcs\b|\.embedsrcs\b")
# A rule's attributes, from `attrs = {` to the line that closes it at the same depth.
RULE = re.compile(r"^(\w+) = rule\($", re.M)


def blocks(text):
    """(name, the text of the rule call) for each top-level `<name> = rule(` of a .bzl file."""
    for match in RULE.finditer(text):
        depth, at = 0, match.end() - 1
        for i in range(at, len(text)):
            if text[i] == "(":
                depth += 1
            elif text[i] == ")":
                depth -= 1
                if depth == 0:
                    yield match.group(1), text[match.start() : i + 1]
                    break


def implementations(text):
    """name -> its text, for each top-level function of a .bzl file."""
    held = {}
    starts = [(m.start(), m.group(1)) for m in re.finditer(r"^def (\w+)\(", text, re.M)]
    starts.append((len(text), None))
    for (at, name), (next_at, _) in zip(starts, starts[1:]):
        held[name] = text[at:next_at]
    return held


def reached(held, start):
    """The text of start and of every top-level function of the file it reaches.

    docs/site/cipher_reference.bzl reads the archive in a helper that two rule implementations
    share, so a read of the implementation alone sees neither of them.
    """
    seen, queue, text = set(), [start], []
    while queue:
        name = queue.pop()
        if name in seen or name not in held:
            continue
        seen.add(name)
        text.append(held[name])
        queue.extend(re.findall(r"\b(\w+)\(", held[name]))
    return "".join(text)


def faults(path, text):
    """Each rule of this file that reads Go sources and does not read them as written."""
    held = implementations(text)
    # A rule can hold its attributes in a dict of the file's own, which two rules then share.
    dicts = {m.group(1): text[m.start():text.index("\n}\n", m.start())] for m in re.finditer(r"^(\w+) = \{$", text, re.M)}
    found = []
    for name, block in blocks(text):
        match = re.search(r"implementation = (\w+)", block)
        body = reached(held, match.group(1)) if match else ""
        if not (ARCHIVE.search(body) and SOURCES.search(body)):
            continue
        found.append(name)
        attrs = block + "".join(dicts[held] for held in dicts if re.search(r"\b%s\b" % held, block))
        if "cfg = AS_WRITTEN" not in attrs:
            yield (
                "%s: %s reads the Go sources of its deps and takes no AS_WRITTEN transition, so "
                "under //bazel/go:record it is given none of a first-party package. Put "
                "`cfg = AS_WRITTEN` on the attribute it reads and `| AS_WRITTEN_ATTRS` on its "
                "attrs, from //bazel/go:record.bzl." % (path, name)
            ), name
        else:
            yield None, name


def main(paths):
    bad, seen = [], []
    for path in paths:
        with open(path, encoding="utf-8") as f:
            text = f.read()
        for fault, name in faults(path, text):
            seen.append("%s:%s" % (path, name))
            if fault:
                bad.append(fault)
    if not seen:
        print("as_written_check: no rule of the %d files reads Go sources from a GoArchive, which "
              "cannot be: say which files were given." % len(paths), file=sys.stderr)
        return 1
    print("as_written_check: rules that read the Go sources of their deps: %s" % ", ".join(sorted(seen)))
    for fault in bad:
        print(fault, file=sys.stderr)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
