#!/usr/bin/env python3
"""Register the real Pi accepted-before-note cut, or prepare its exact-candidate negative control."""
import argparse
import difflib
import hashlib
import json
import re
import subprocess
from pathlib import Path

BASE = "e513b78e3ce5e4e8634d380a7c1c4c6afdd88197"
PIN = "18.18.6-sami.20261226-233647"
FIXTURE = "host-records-pi-accepted-upgrade.ts"
TAKEOVER = "packages/pi-envoy/src/record-takeover.ts"
NAMES = (
    ("accepted-before-note", "file", "plain"),
    ("accepted-before-note-on-the-database", "sql", "plain"),
    ("accepted-command-before-note", "file", "command"),
    ("accepted-command-before-note-on-the-database", "sql", "command"),
)
TABLE = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
IMPORT = 'import { piAcceptedUpgrade } from "./host-records-pi-accepted-upgrade";\n'
# The first form was read in non-final candidate 4c522497; the second is older source.
# Neither is asserted to be the final candidate. Unknown source is refused.
RULES = (
    (
        '          ...(end === undefined ? {} : { evidence: evidenceOf(id, row) }),',
        '          evidence: evidenceOf(id, row),',
    ),
    (
        '          ...(row !== undefined || settled.has(id) ? { taken: evidenceOf(id, row) } : {}),',
        '          taken: evidenceOf(id, row),',
    ),
)


def refuse(text):
    raise SystemExit(f"REFUSED {text}")


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True, text=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.strip()}")
    return result.stdout


def commit(value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        refuse(f"{value!r} is not a full candidate commit")
    return value


def register(args):
    fixture = args.lib / FIXTURE
    if not fixture.is_file():
        refuse(f"copy the fixture to {fixture} before registration")
    gate = (args.lib / "host-records-dispatch-gate.ts").read_text()
    required = (
        '| "answers-accepts-late"',
        'readonly acceptReads:',
        '  private async wholeAnswer(',
        'const whole = Buffer.concat(parts);',
        'read.endedAt = Date.now();',
        'taken = this.wholeAnswer(response, acceptRead);',
        'if (taken !== undefined)',
        'answer.end(whole);',
    )
    for anchor in required:
        if gate.count(anchor) != 1:
            refuse(f"the transparent buffered gate has {gate.count(anchor)} anchors for {anchor!r}; run the repaired pi-own-picture-stop-wire.py register first")
    schedule = args.lib / "host-records-pi-schedules.ts"
    source = schedule.read_text()
    if IMPORT in source or any(f'name: "{name}"' in source for name, _, _ in NAMES):
        refuse("a Pi accepted-upgrade schedule is already registered")
    if source.count(TABLE) != 1:
        refuse("the Pi schedule table has no unique insertion point")
    rows = "".join(
        f'  {{ case: "upgrade", name: "{name}", placement: ["local"], base: true, '
        f'run: (scenarios, dir) => piAcceptedUpgrade(scenarios, dir, "{storage}", "{kind}") }},\n'
        for name, storage, kind in NAMES
    )
    schedule.write_text(IMPORT + source.replace(TABLE, TABLE + rows))
    for name, storage, kind in NAMES:
        print(f"registered pi/local/upgrade/{name} storage={storage} words={kind} base={BASE} pin={PIN}")


def matrix(args):
    candidate = commit(args.candidate)
    if git(args.repo, "show", f"{BASE}:.omp-pin").strip() != f"github:cybermonklabs/oh-my-pi@{PIN}":
        refuse("the base source does not name the inspected real-main Oh My Pi release")
    pin = git(args.repo, "show", f"{candidate}:.omp-pin").strip()
    if pin != f"github:cybermonklabs/oh-my-pi@{PIN}":
        refuse(f"candidate pin {pin!r} differs from real main; the parent must supply a separate old binary before these rows can run")
    print(f"# Candidate {candidate}; local only; each selector runs steer and aside in separate real sessions.")
    print("# SQL selectors explicitly request exclusive SQL; file selectors explicitly request file storage.")
    schedules = " ".join(f"upgrade/{name}" for name, _, _ in NAMES)
    print(f"pi-accepted-upgrade|pi|{BASE}|||{schedules}|")


def control(args):
    candidate = commit(args.candidate)
    source = git(args.repo, "show", f"{candidate}:{TAKEOVER}")
    fitting = [(rule, mutation) for rule, mutation in RULES if source.count(rule) == 1]
    if len(fitting) != 1:
        refuse(f"{candidate} has {len(fitting)} known attempt-only takeover rules, not one; read final C and refit without guessing")
    ((rule, mutation),) = fitting
    patch = f"diff --git a/{TAKEOVER} b/{TAKEOVER}\n" + "".join(
        difflib.unified_diff(source.splitlines(True), source.replace(rule, mutation).splitlines(True),
                             f"a/{TAKEOVER}", f"b/{TAKEOVER}")
    )
    args.out.mkdir(parents=True, exist_ok=True)
    path = args.out / "attempt-counts-as-taken.patch"
    if path.exists() or (args.out / "attempt-counts-as-taken.json").exists():
        refuse("the output already holds this control; choose a new directory")
    manifest = {
        "candidate": candidate,
        "base": BASE,
        "basePin": PIN,
        "source": TAKEOVER,
        "sourceSha256": hashlib.sha256(source.encode()).hexdigest(),
        "patch": str(path),
        "sha256": hashlib.sha256(patch.encode()).hexdigest(),
        "removes": rule.strip(),
        "introduces": mutation.strip(),
        "fault": "The legacy attempt key alone suppresses the real accepted message before it ever showed or ran.",
        "qualifyingFaultCodes": {"plain": ["missing"], "command": ["not-known"]},
        "requires": [
            "Apply only this product patch to the exact candidate; keep the driver and the real main base unchanged.",
            "Build through the parent's approved route, then run the same local selector and storage as the plain candidate.",
            "accepted-before-note.json must have complete: true for both steer and aside.",
            "For each mode, upgraded.json takeover must hold a kind === 'completion' record with sessionId === upgraded.json session, payload.identity.source === 'dispatch', payload.identity.person.resource === 'message', payload.identity.person.id === accepted-before-note.json id, payload.identity.person.attempt === 1, payload.identity.person.mode === that mode, payload.outcome.kind === 'legacy-unknown', and payload.outcome.evidence.kind === 'take'.",
            "Both modes must have the selector's qualifying fault code, not merely a missing completion or a timeout.",
            "Neither mode may have an error, refused === true, nonempty refusals, or a setup, settlement, healthy-companion, journal, dispatch, restart-replay, or envelope fault.",
            "For command selectors, base-warmup.json and healthy-command.json must each show one real execution with Dispatch command_outcome ran; for all selectors, healthy-plain.json must show one shown, confirmed plain message.",
            "The matching unmodified final candidate must pass with the same driver, binary, base, storage, and mode.",
        ],
        "run": False,
    }
    path.write_text(patch)
    (args.out / "attempt-counts-as-taken.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(required=True)
    wiring = actions.add_parser("register")
    wiring.add_argument("lib", type=Path)
    wiring.set_defaults(action=register)
    rows = actions.add_parser("matrix")
    rows.add_argument("--repo", type=Path, required=True)
    rows.add_argument("--candidate", required=True)
    rows.set_defaults(action=matrix)
    mutation = actions.add_parser("control")
    mutation.add_argument("--repo", type=Path, required=True)
    mutation.add_argument("--candidate", required=True)
    mutation.add_argument("--out", type=Path, required=True)
    mutation.set_defaults(action=control)
    args = parser.parse_args()
    args.action(args)


if __name__ == "__main__":
    main()
