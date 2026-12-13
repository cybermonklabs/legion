#!/usr/bin/env python3
"""Run the three writer-hold forced-order commands of FORCED_STEPS with separate evidence.

WRITER_HOLD_HEAD identifies the PR head, or the checked commit for other events.
RUNNER_TEMP, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT identify the evidence destination and run.
"""

from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile


# Each forced-order profile's command, which .github/scripts/writer_hold_proofs.py requires each
# receipt's argv to equal. -noskip: a skipped forced-order test fails the leg, as a skipped test
# fails each Bazel leg.
FORCED_STEPS = {
    profile: ["packages/envoy/scripts/forced-order.sh", "-C", "packages/envoy/infra", "-noskip"]
    + ([] if profile == "linked" else ["-server", profile])
    + ["./writerhold/", "./streams/"]
    for profile in ("linked", "2.15.3", "2.10.29")
}


def timestamp():
    return datetime.now(timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")


def run_profile(profile, root, work, events):
    private = work / profile
    private.mkdir()
    temporary = private / "work"
    temporary.mkdir()
    environment = dict(os.environ, RUNNER_TEMP=str(private), TMPDIR=str(temporary))
    argv = FORCED_STEPS[profile]
    print(f"writer-hold forced-order {profile}: {shlex.join(argv)}", flush=True)
    started_at = timestamp()
    child = subprocess.run(argv, cwd=root, env=environment, check=False)
    completed_at = timestamp()
    invocation = {
        "profile": profile,
        "argv": argv,
        "started_at": started_at,
        "completed_at": completed_at,
        "exit_code": child.returncode,
        "events": [],
    }
    print(
        f"writer-hold forced-order {profile}: started {started_at}, "
        f"completed {completed_at}, exit {child.returncode}",
        flush=True,
    )
    try:
        files = sorted((private / "go-test-events").rglob("*.jsonl"))
        if len(files) != 1:
            raise ValueError(f"expected one Go event file, found {len(files)}")
        source = files[0]
        if not re.fullmatch(r"forced-order-[A-Za-z0-9]{6}\.jsonl", source.name):
            raise ValueError(f"unexpected Go event filename: {source.name}")
        if source.is_symlink() or not source.is_file() or source.stat().st_size == 0:
            raise ValueError(f"Go event file is not a nonempty regular file: {source}")
        destination = events / source.name
        # Exclusive creation preserves the original basename without replacing another profile's file.
        with source.open("rb") as incoming, destination.open("xb") as outgoing:
            shutil.copyfileobj(incoming, outgoing)
        with destination.open("rb") as copied:
            digest = hashlib.file_digest(copied, "sha256").hexdigest()
        invocation["events"].append({"file": destination.name, "sha256": digest})
    except (OSError, ValueError) as error:
        print(f"::error::writer-hold forced-order {profile}: {error}", file=sys.stderr, flush=True)
        return invocation, False
    return invocation, True


def main():
    if len(sys.argv) != 1:
        raise ValueError("writer_hold_forced_order.py accepts no arguments")
    head = os.environ["WRITER_HOLD_HEAD"]
    run_id = os.environ["GITHUB_RUN_ID"]
    attempt = os.environ["GITHUB_RUN_ATTEMPT"]
    if not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ValueError("WRITER_HOLD_HEAD must contain 40 lowercase hexadecimal digits")
    for name, value in (("GITHUB_RUN_ID", run_id), ("GITHUB_RUN_ATTEMPT", attempt)):
        if not re.fullmatch(r"[1-9][0-9]*", value):
            raise ValueError(f"{name} must contain a positive decimal integer")
    runner_temp = Path(os.environ["RUNNER_TEMP"]).resolve(strict=True)
    events = runner_temp / "go-test-events"
    events.mkdir(exist_ok=True)
    root = Path(__file__).resolve().parents[2]
    manifest = {
        "schema": 1,
        "head": head,
        "run_id": run_id,
        "run_attempt": attempt,
        "invocations": [],
    }
    status = 0
    # An existing manifest is not evidence from this invocation. Do not replace it or rerun its commands.
    with (events / "writer-hold-forced-order.json").open("x", encoding="utf-8") as receipt:
        with tempfile.TemporaryDirectory(prefix="writer-hold-forced-order-", dir=runner_temp) as directory:
            with ThreadPoolExecutor(max_workers=len(FORCED_STEPS)) as pool:
                pending = [
                    (profile, pool.submit(run_profile, profile, root, Path(directory), events))
                    for profile in FORCED_STEPS
                ]
                for profile, future in pending:
                    try:
                        invocation, collected = future.result()
                    except (OSError, ValueError) as error:
                        # No child exit code exists when process creation fails. A missing invocation refuses proof.
                        print(f"::error::writer-hold forced-order {profile}: {error}", file=sys.stderr, flush=True)
                        status = status or 1
                        continue
                    manifest["invocations"].append(invocation)
                    code = invocation["exit_code"]
                    if status == 0 and code != 0:
                        status = code if code > 0 else 128 - code
                    if status == 0 and not collected:
                        status = 1
        json.dump(manifest, receipt, indent=2)
        receipt.write("\n")
    return status


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, OSError, ValueError) as error:
        print(f"::error::writer-hold forced-order: {error}", file=sys.stderr)
        sys.exit(1)
