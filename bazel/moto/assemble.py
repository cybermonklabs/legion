"""Assemble moto's runtime: the pinned CPython, each pinned wheel in its site-packages, and the bytecode
of every module.

    python3.12 assemble.py OUT PYTHON_FILE... -- RECORD...

PYTHON_FILE is each file of the interpreter's tree, among them its bin/python3.12, whose tree root
the others are named from. RECORD is each wheel's .dist-info/RECORD: the files it lists, from the
directory that holds the .dist-info, go into site-packages; of a .data directory, only purelib and
platlib do. Two wheels may install one path only with the same bytes. The bytecode checks no source
time or hash, so the runtime starts the same from runfiles of any age.
"""

import compileall
import csv
import filecmp
import py_compile
import shutil
import sys
from pathlib import Path, PurePosixPath


def copy(source, target):
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source, target)


def install(source, target):
    if target.exists():
        if not filecmp.cmp(source, target, shallow=False):
            sys.exit(f"assemble.py: two wheels install different files at {target}")
        return
    copy(source, target)


def installed(entry):
    """Where a RECORD entry goes below site-packages, or None for a file no import reads."""
    parts = PurePosixPath(entry).parts
    if not parts or ".." in parts or entry.startswith("/"):
        sys.exit(f"assemble.py: a RECORD entry names no file of its wheel: {entry!r}")
    if not parts[0].endswith(".data"):
        return PurePosixPath(entry)
    if len(parts) > 2 and parts[1] in ("purelib", "platlib"):
        return PurePosixPath(*parts[2:])
    return None


def main(argv):
    out = Path(argv[0])
    split = argv.index("--")
    python_files, records = [Path(path) for path in argv[1:split]], [Path(path) for path in argv[split + 1:]]
    binaries = [path for path in python_files if path.parent.name == "bin" and path.name.startswith("python3.")]
    if len(binaries) != 1:
        sys.exit(f"assemble.py: want one bin/python3.* among the interpreter's files, got {binaries}")
    root = binaries[0].parent.parent
    for path in python_files:
        copy(path, out / path.relative_to(root))
    site = out / "lib" / binaries[0].name / "site-packages"
    for record in records:
        wheel = record.parent.parent
        with record.open(newline="") as rows:
            for row in csv.reader(rows):
                target = installed(row[0])
                if target:
                    install(wheel / row[0], site / target)
    if not compileall.compile_dir(out / "lib", quiet=1, force=True, stripdir=str(out),
                                  invalidation_mode=py_compile.PycInvalidationMode.UNCHECKED_HASH):
        sys.exit("assemble.py: a module of the runtime does not compile")


if __name__ == "__main__":
    main(sys.argv[1:])
