#!/usr/bin/env python3
"""Map the verifier's deleted-path census to a run's observed results.

Usage: summarize.py <run-output-dir> [<removed-tests.tsv>]
Prints results, including failures, skips, missing tests and missing comparison outputs.
Does not reinterpret a nonzero comparison exit as a pass.
"""
import gzip
import hashlib
from pathlib import Path
import re
import sys


def text(path):
    if path.exists():
        return path.read_text(errors="replace")
    compressed = Path(str(path) + ".gz")
    if compressed.exists():
        with gzip.open(compressed, "rt", errors="replace") as stream:
            return stream.read()
    return None


def main():
    root = Path(sys.argv[1])
    census = Path(sys.argv[2]) if len(sys.argv) > 2 else Path(__file__).with_name("step6-removed-tests.tsv")
    required = []
    for row in census.read_text().splitlines():
        fields = row.split("\t")
        if len(fields) >= 5 and fields[3:5] == ["base:y", "conf:y"] and fields[2] == "kept-file":
            required.append(fields[0])
    required.append("TestTheGateAnswersAPanicInItsReParse")
    for commit in ["1df7a8a2", "38030052"]:
        print(f"## {commit}")
        run = root / commit
        log = text(run / "go-tests.log") or ""
        for name in sorted(required):
            if name.startswith("Benchmark"):
                matches = re.findall(rf"^{re.escape(name)}(?:-\d+)?\s+.*$", log, re.MULTILINE)
            else:
                matches = re.findall(rf"^--- (?:PASS|FAIL|SKIP): {re.escape(name)} \([^\n]*$", log, re.MULTILINE)
            print(name + "\t" + (" | ".join(matches) if matches else "MISSING RESULT"))
        for name in ["delimiter", "exhaustive", "indented-code", "leaf-marks", "reference", "url"]:
            path = run / "corpora" / f"{name}.jsonl"
            contents = text(path)
            print(f"generator {name}\t" + (f"{len(contents.splitlines())} documents" if contents is not None else "MISSING OUTPUT"))
        for name in ["corpus.jsonl", "engine.jsonl", "engine-readonly.jsonl", "base.jsonl", "head.jsonl", "base-engine.jsonl", "head-engine.jsonl", "report.jsonl", "compare.log"]:
            path = run / "differential" / name
            contents = text(path)
            print(f"comparison {name}\t" + (f"{len(contents.splitlines())} lines; decoded sha256 {hashlib.sha256(contents.encode()).hexdigest()}" if contents is not None else "MISSING OUTPUT"))
        print("gate lines:")
        compare = text(run / "differential" / "compare.log") or ""
        for line in compare.splitlines():
            if line.startswith("GATE "):
                print(line)
    print("## command exit codes")
    print(text(root / "exits.tsv") or "MISSING EXIT CODES")
    print("## third recapture")
    print(text(root / "recapture3" / "compare.txt") or "MISSING COMPARISON")


if __name__ == "__main__":
    main()
