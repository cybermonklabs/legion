#!/usr/bin/env python3
"""Apply one guarded textual mutation per target; never choose a near match."""
import argparse
import hashlib
import json
from pathlib import Path


def apply(root, changes, reverse=False):
    root = Path(root).resolve()
    prepared = {}
    for change in changes:
        relative, old, new = change
        target = root / relative
        if root not in target.resolve().parents:
            raise SystemExit(f"target escapes overlay: {relative}")
        if reverse:
            old, new = new, old
        data = prepared.get(target, target.read_text())
        count = data.count(old)
        if count != 1:
            raise SystemExit(f"{relative}: expected exactly one guarded occurrence, found {count}; regenerate at this head")
        prepared[target] = data.replace(old, new, 1)
    for target, data in prepared.items():
        target.write_text(data)
        print(f"{target.relative_to(root)}: applied exactly once; sha256={hashlib.sha256(target.read_bytes()).hexdigest()}")


def main(changes):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", nargs="?")
    parser.add_argument("--reverse", action="store_true")
    parser.add_argument("--files", action="store_true")
    args = parser.parse_args()
    if args.files:
        print(json.dumps([item[0] for item in changes]))
        return
    if not args.checkout:
        parser.error("checkout is required")
    apply(args.checkout, changes, args.reverse)
