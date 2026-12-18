#!/usr/bin/env python3
"""The WAL of one trial Job, for R3's clone-strategy record. Never merged.

Usage: measure/wal.py <out dir>...

For each Job's out dir (measure/trial.sh's): the WAL the Job's shared server wrote over the test
steps (wal.tsv's positions, from the last sample at or before the tests' start to the first at or
after their end), and for each target that ran, its window (the BEP's test attempt start and
duration) with the shared server's WAL over it, interpolated between samples, and the number of
other targets whose windows overlap it. The shared server counts every binary's WAL, so a window's
figure is the server's over that window, not bytes the binary owns. A target's own server serves
that binary alone and is read from its log's checkpoint lines (own_wal): the WAL from the first
logged checkpoint's redo position to the last checkpoint's position, its shutdown checkpoint when
the server stopped cleanly; WAL written before the first checkpoint is not in it.
"""

import bisect
import json
import pathlib
import re
import sys
import zipfile
from datetime import datetime, timezone

CHECKPOINT = re.compile(rb"checkpoint complete:.*?distance=(\d+) kB.*?lsn=([0-9A-F]+)/([0-9A-F]+), redo lsn=([0-9A-F]+)/([0-9A-F]+)")
SHUTDOWN = re.compile(rb"database system is shut down")


def parse(stamp):
    return datetime.strptime(stamp, "%Y-%m-%dT%H:%M:%S.%fZ").replace(tzinfo=timezone.utc).timestamp()


def windows(bep):
    found = {}
    for line in open(bep, encoding="utf-8"):
        event = json.loads(line)
        result = event.get("testResult")
        label = event.get("id", {}).get("testResult", {}).get("label")
        if result and label:
            start = int(result.get("testAttemptStartMillisEpoch", 0)) / 1000
            seconds = int(result.get("testAttemptDurationMillis", 0)) / 1000
            found[label] = (start, start + seconds, result.get("status"))
    return found


def position(samples, when):
    times = [t for t, _ in samples]
    i = bisect.bisect_left(times, when)
    if i <= 0:
        return samples[0][1]
    if i >= len(samples):
        return samples[-1][1]
    (t0, p0), (t1, p1) = samples[i - 1], samples[i]
    return p0 + (p1 - p0) * (when - t0) / (t1 - t0) if t1 > t0 else p1


def own_wal(target_dir):
    """The target's own server's WAL, from its log beside test.log (Bazel's --config=ci leaves the
    undeclared outputs unzipped) or in outputs.zip: from the first checkpoint's redo position to the
    last checkpoint's position, with the sum of the checkpoints' distances beside it."""
    logs = [(p.name, p.read_bytes()) for p in sorted(target_dir.glob("postgres-*.log"))]
    for archive in sorted(target_dir.glob("outputs.zip")):
        with zipfile.ZipFile(archive) as z:
            logs += [(n, z.read(n)) for n in z.namelist() if re.search(r"postgres-\d+\.log$", n)]
    for name, text in logs:
        found = CHECKPOINT.findall(text)
        if not found:
            continue
        lsns = [(int(a, 16) << 32) + int(b, 16) for _, a, b, _, _ in found]
        redos = [(int(c, 16) << 32) + int(d, 16) for _, _, _, c, d in found]
        return {"log": name, "checkpoints": len(found),
                "wal_mib": round((max(lsns) - min(redos)) / 2**20, 1),
                "distance_sum_mib": round(sum(int(k) for k, *_ in found) / 1024, 1),
                "shut_down": bool(SHUTDOWN.search(text))}
    return None


def main():
    for out in map(pathlib.Path, sys.argv[1:]):
        run = (out / "run.txt").read_text(errors="replace")
        began = parse(re.search(r"tests started (\S+)", run).group(1))
        ended = parse(re.search(r"tests ended (\S+)", run).group(1))
        samples = []
        if (out / "wal.tsv").exists():
            for line in open(out / "wal.tsv"):
                parts = line.split()
                if len(parts) == 2:
                    samples.append((parse(parts[0]), int(parts[1])))
        report = {"job": str(out), "shared_server": None, "targets": {}}
        if samples:
            before = [p for t, p in samples if t <= began] or [samples[0][1]]
            after = [p for t, p in samples if t >= ended] or [samples[-1][1]]
            report["shared_server"] = {"wal_mib_over_test_steps": round((after[0] - before[-1]) / 2**20, 1),
                                       "samples": len(samples)}
        spans = windows(out / "bep.json")
        for label, (start, end, status) in sorted(spans.items()):
            row = {"status": status, "seconds": round(end - start, 1),
                   "overlapping": sum(1 for other, (s, e, _) in spans.items() if other != label and s < end and e > start)}
            if samples:
                row["shared_server_wal_mib_in_window"] = round((position(samples, end) - position(samples, start)) / 2**20, 1)
            package = label.lstrip("/").split(":")[0] + "/" + label.split(":")[1]
            own = own_wal(out / "testlogs" / package)
            if own:
                row["own_server"] = own
            report["targets"][label] = row
        print(json.dumps(report, indent=1))


if __name__ == "__main__":
    main()
