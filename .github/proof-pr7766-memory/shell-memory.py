#!/usr/bin/env python3
"""Temporary tester measurement of the real whole-class ShellCheck task."""
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import time

out = Path(os.environ["MEMORY_OUT"])
out.mkdir(parents=True, exist_ok=True)
metrics = out / "processes"
metrics.mkdir()
head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
assert head == os.environ["PROOF_H"], head
paths = subprocess.check_output(["git", "ls-files", "-z"])
attrs = subprocess.check_output(["git", "check-attr", "-z", "--stdin", "quality-class"], input=paths).split(b"\0")
assert attrs.pop() == b"" and len(attrs) % 3 == 0
expected = {os.fsdecode(attrs[i]) for i in range(0, len(attrs), 3) if attrs[i + 2] == b"shell"}
assert expected, "the shell class is empty"
real = Path(subprocess.check_output(["mise", "which", "shellcheck"], text=True).strip()).resolve()
print(subprocess.check_output([str(real), "--version"], text=True), flush=True)
original_digest = hashlib.sha256(real.read_bytes()).hexdigest()
original = real.with_name(real.name + ".measured-original")
assert not original.exists()
real.rename(original)
wrapper = """#!/usr/bin/env bash
record=$(mktemp "$SHELLCHECK_METRICS/process.XXXXXX") || exit 125
printf '%s\\0' "$@" > "$record.args"
/usr/bin/time -v -o "$record.time" -- "$SHELLCHECK_ORIGINAL" "$@"
status=$?
printf '%s\\n' "$status" > "$record.exit"
exit "$status"
"""
env = dict(os.environ)
env.pop("MISE_AFFECTED_BASE", None)
env.update(SHELLCHECK_METRICS=str(metrics), SHELLCHECK_ORIGINAL=str(original), LC_ALL="C", MISE_TASK_CACHE="off", MISE_TASK_RUN_AUTO_INSTALL="false")
command = ["mise", "run", "check:shellcheck"]
(out / "command.txt").write_text("MISE_AFFECTED_BASE unset; " + shlex.join(command) + "\n")
started = time.monotonic()
try:
    real.write_text(wrapper)
    real.chmod(0o755)
    with (out / "task.log").open("w") as log:
        result = subprocess.run(command, env=env, stdout=log, stderr=subprocess.STDOUT, check=False)
finally:
    real.unlink(missing_ok=True)
    original.rename(real)
elapsed = time.monotonic() - started
rows = []
for args_path in sorted(metrics.glob("*.args")):
    base = Path(str(args_path)[:-5])
    arguments = [os.fsdecode(v) for v in args_path.read_bytes().split(b"\0")[:-1]]
    timing = Path(str(base) + ".time").read_text()
    peak = re.search(r"Maximum resident set size \(kbytes\): (\d+)", timing)
    code = int(Path(str(base) + ".exit").read_text())
    rows.append({"arguments": arguments, "file": arguments[-1], "exit": code, "peak_rss_kib": int(peak.group(1)) if peak else None, "time_record": str(base) + ".time"})
seen = {row["file"] for row in rows}
summary = {"head": head, "runner_arch": os.environ.get("RUNNER_ARCH"), "command": command, "task_exit": result.returncode, "elapsed_seconds": elapsed, "expected_files": len(expected), "measured_processes": len(rows), "missing_files": sorted(expected - seen), "extra_files": sorted(seen - expected), "max_rss_kib": max((r["peak_rss_kib"] or 0 for r in rows), default=0), "original_sha256": original_digest, "restored_sha256": hashlib.sha256(real.read_bytes()).hexdigest(), "processes": rows}
(out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
print((out / "task.log").read_text(), flush=True)
print(json.dumps({k: v for k, v in summary.items() if k != "processes"}, indent=2), flush=True)
assert result.returncode == 0, "whole-class task failed"
assert len(rows) == len(expected) and seen == expected, "missing, duplicate or extra process measurement"
assert all(r["exit"] == 0 and r["peak_rss_kib"] and r["peak_rss_kib"] > 0 for r in rows), "a process failed, was killed, or has no memory reading"
assert summary["restored_sha256"] == original_digest
