import argparse
import re
import sys
from decimal import Decimal
from pathlib import Path


sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "coverage"))
from reconcile import json_lines, only, read_archive, read_arm, require_same


ROOTS = ("browser-phase-d57/", "browser-inbox-d57/")
STUB = "e2e_spec_inbox_threads_stub"
EDITOR = "e2e_spec_editor_flush_part_1"
INBOX = "e2e_spec_inbox_threads"
INBOX_TARGET = "e2e_full_shard_49001"


def probe_files(path):
    files = {}
    for name, data in read_archive(path).items():
        for prefix in ROOTS:
            name = name.removeprefix(prefix)
        assert name not in files, name
        files[name.replace(f"/dispatch/{INBOX}/", f"/dispatch/{INBOX_TARGET}/")] = data
    return files


def target_event(files, arm, label):
    events = [
        e for e in json_lines(files[f"{arm}/bep.json"])
        if e.get("id", {}).get("testResult", {}).get("label") == f"//packages/dispatch:{label}"
    ]
    return only(events, f"{arm} {label} Bazel result")["testResult"]


def inventory(files, arm, label, expected_selection, expected_placement, count):
    selected, placed, terminal, targets = read_arm(files, arm, {label})
    require_same(expected_selection, selected, f"{arm} original selection")
    require_same(expected_placement, placed, f"{arm} original placement")
    status, _, _, stdout_passes = targets[label]
    if status == "PASSED":
        require_same(expected_placement, terminal, f"{arm} original terminal population")
    assert placed.total() == count
    duration = target_event(files, arm, label)["testAttemptDurationMillis"]
    print(f"{arm}: {status}; {selected.total()} selected; {count} placed; "
          f"{stdout_passes.total()} stdout passes; {terminal.total()} native passes; "
          f"{duration} target milliseconds")
    return status


def marker_offsets(files, arm):
    path = f"{arm}/testlogs/packages/dispatch/{EDITOR}/test.log"
    log = files[path].decode()
    observed = {phase: Decimal(stamp) for stamp, phase in re.findall(r"browser phase (\d+\.\d+) ([^\r\n]+)", log)}
    required = [
        "runner entry", "resolve built inputs", "reserve store ports", "start SeaweedFS",
        "readiness done; prepare Playwright", "two-tab callback starts", "two-tab document fixture ready",
        "request the 45-second hold", "the hold request returned",
    ]
    first = observed.get("runner entry")
    for key in required:
        stamp = observed.get(key)
        print(f"{arm} {key}: {'UNKNOWN' if stamp is None or first is None else f'{stamp-first:.3f} seconds after runner entry'}")
    if first is not None and required[-1] in observed:
        assert all(key in observed for key in required), f"{arm}: incomplete phase timeline"
        clocks = [observed[key] for key in required]
        assert clocks == sorted(clocks), f"{arm}: out-of-order phase clocks"
    setup = [(Decimal(ts), name) for ts, name in re.findall(r"^startup phase (\d+\.\d+) (.+)$", log, re.MULTILINE)]
    if first is not None:
        for timestamp, name in setup:
            print(f"{arm} {name}: {timestamp-first:.3f} seconds after runner entry")
    print(f"{arm}: {sum('Postgres files ready' in name for _, name in setup)} recorded stack starts")


def main():
    p = argparse.ArgumentParser()
    p.add_argument("original", type=Path)
    p.add_argument("probe", type=Path)
    p.add_argument("kind", choices=("editor", "editor-staged", "inbox"))
    p.add_argument("--withhold-terminal", action="store_true")
    args = p.parse_args()
    historical = read_archive(args.original)
    current = probe_files(args.probe)
    if args.withhold_terminal:
        control = {"editor": "stub/", "editor-staged": "editor-staged/", "inbox": "original/"}[args.kind]
        key = only([n for n in current if n.startswith(control) and "/blob-report/" in n and n.endswith(".zip")], f"{control} terminal control")
        del current[key]
    if args.kind == "editor":
        stub, _, _, _ = read_arm(historical, "recovered", {STUB})
        editor, placed, _, _ = read_arm(historical, "match", {EDITOR})
        inventory(current, "stub", STUB, stub, stub, 4)
        for arm in ("editor-original", "editor-deferred"):
            inventory(current, arm, EDITOR, editor, placed, 1)
            marker_offsets(current, arm)
    elif args.kind == "editor-staged":
        editor, placed, _, _ = read_arm(historical, "match", {EDITOR})
        for arm in ("editor-staged", "editor-staged-repeat"):
            status = inventory(current, arm, EDITOR, editor, placed, 1)
            marker_offsets(current, arm)
            assert status == "PASSED", f"{arm} returned {status}"
            check = only([
                data for k, data in current.items()
                if k.startswith(f"{arm}/") and k.endswith("/file-store-check.txt")
            ], f"{arm} no-growth result").decode()
            assert "step=check\nstatus=0" in check, check
    else:
        inbox, _, _, _ = read_arm(historical, "load", {INBOX})
        for arm in ("original", "in-place"):
            inventory(current, arm, INBOX_TARGET, inbox, inbox, 3)
            print(current[f"{arm}/first-load.log"].decode().rstrip())


if __name__ == "__main__":
    main()
