"""Register the accepted-before-note schedules in an assembled driver, or write their control's patch. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

PLAIN = "host-records-claude-accepted-before-note"
COMMAND = "host-records-claude-accepted-command"
# The file and the runner of each schedule. Each also runs in the bridge, under its name with -by-bridge.
SCHEDULES = {
    "killed-after-accept-before-note": (PLAIN, "claudeKilledAfterAcceptBeforeNote"),
    "killed-after-accept-before-note-command": (COMMAND, "claudeKilledAfterAcceptedCommand"),
}
NAMES = [name + ending for name in SCHEDULES for ending in ("", "-by-bridge")]

IMPORT_BEFORE = 'import { claudeDelayedCommand } from "./host-records-command-delay-claude";\n'
IMPORTS = "".join(
    f'import {{ {runner} }} from "./{fixture}";\n' for fixture, runner in SCHEDULES.values()
)
RUN_AFTER = '      "killed-after-the-note": claudeKilledAfterTheNote,\n'
RUNS = "".join(f'      "{name}": {runner},\n' for name, (_, runner) in SCHEDULES.items())
ROWS_BEFORE = '  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
ROWS = "".join(
    f'  {{ case: "upgrade", name: "{name}", placement: ["local"], base: true }},\n' for name in NAMES
)

TAKEOVER = "packages/claude-envoy/src/claude-record-takeover.ts"
MUTATION = "attempt-counts-as-taken"
# The rule that an attempt without the base's note was not taken, in the two forms that were read, and without it.
RULES = (
    (
        "        if (!taken.has(id) || waiting.has(key) || (state === undefined && !isTakenAttempt))\n",
        "        if (waiting.has(key) || (state === undefined && !isTakenAttempt))\n",
    ),
    (
        "          ...(taken.has(id) && !waiting.has(key)\n",
        "          ...(!waiting.has(key)\n",
    ),
)
# The fault that the control has to give in both modes of each selector.
RED = {
    "upgrade/killed-after-accept-before-note": "missing",
    "upgrade/killed-after-accept-before-note-by-bridge": "missing",
    "upgrade/killed-after-accept-before-note-command": "not-told",
    "upgrade/killed-after-accept-before-note-command-by-bridge": "not-told",
}


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def changed(file, edits):
    text = file.read_text()
    if any(f'"{name}"' in text for name in NAMES):
        refuse(f"{file} already registers one of the schedules")
    for anchor, replacement in edits:
        if text.count(anchor) != 1:
            refuse(f"{file} has {text.count(anchor)} places for {anchor.strip()!r}, not one")
        text = text.replace(anchor, replacement)
    return text


def register(args):
    for fixture, _ in SCHEDULES.values():
        if not (args.lib / f"{fixture}.ts").is_file():
            refuse(f"copy the fixture to {args.lib / fixture}.ts first")
    gate = (args.lib / "host-records-dispatch-gate.ts").read_text()
    if '| "answers-accepts-late"' not in gate:
        refuse("the gate cannot hold Dispatch's acceptance back; run wire.py first")
    if gate.count("  private async wholeAnswer(") != 1:
        refuse("the gate does not buffer Dispatch's acceptance whole; run the repaired pi-own-picture-stop-wire.py register first")
    scenarios = args.lib / "host-records-scenarios.ts"
    options = args.lib / "host-records-options.ts"
    # Both texts are made before either file is written, so a refusal leaves the driver as it was.
    new_scenarios = changed(
        scenarios, ((IMPORT_BEFORE, IMPORTS + IMPORT_BEFORE), (RUN_AFTER, RUN_AFTER + RUNS))
    )
    new_options = changed(options, ((ROWS_BEFORE, ROWS + ROWS_BEFORE),))
    scenarios.write_text(new_scenarios)
    options.write_text(new_options)
    for name in NAMES:
        print(f"registered claude/local/upgrade/{name}")


def git(repo, *args):
    done = subprocess.run(["git", "-C", str(repo), *args], capture_output=True, text=True)
    if done.returncode != 0:
        refuse(f"git {' '.join(args[:2])}: {done.stderr.strip()}")
    return done.stdout


def control(args):
    if not re.fullmatch(r"[0-9a-f]{40}", args.candidate):
        refuse(f"{args.candidate!r} is not a full commit")
    source = git(args.repo, "show", f"{args.candidate}:{TAKEOVER}")
    fitting = [(rule, less) for rule, less in RULES if source.count(rule) == 1]
    if len(fitting) != 1:
        refuse(f"{args.candidate} has {len(fitting)} known forms of the rule in {TAKEOVER}, not one; read it again")
    ((rule, less),) = fitting
    patch = f"diff --git a/{TAKEOVER} b/{TAKEOVER}\n" + "".join(
        difflib.unified_diff(
            source.splitlines(True),
            source.replace(rule, less).splitlines(True),
            f"a/{TAKEOVER}",
            f"b/{TAKEOVER}",
        )
    )
    args.out.mkdir(parents=True, exist_ok=True)
    file = args.out / f"{MUTATION}.patch"
    file.write_text(patch)
    manifest = {
        "candidate": args.candidate,
        "patch": str(file),
        "sha256": hashlib.sha256(patch.encode()).hexdigest(),
        "removes": rule.strip(),
        "red": RED,
        "requires": [
            "accepted-before-note.json has complete: true for steer and for aside",
            "accepted-before-note-verdict.jsonl has the selector's fault code for steer and for aside",
            "neither mode has the fault code session, unsettled or an error",
            "upgraded.json seen.takeover holds a completion for the message with payload.outcome.kind === 'legacy-unknown' and payload.outcome.evidence.kind === 'take'",
            "the same selector, driver, base and Claude Code version is green on the candidate itself",
        ],
        "run": False,
    }
    (args.out / f"{MUTATION}.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(required=True)
    registration = actions.add_parser("register")
    registration.add_argument("lib", type=Path)
    registration.set_defaults(action=register)
    mutation = actions.add_parser("control")
    mutation.add_argument("--repo", type=Path, required=True)
    mutation.add_argument("--candidate", required=True)
    mutation.add_argument("--out", type=Path, required=True)
    mutation.set_defaults(action=control)
    args = parser.parse_args()
    args.action(args)


if __name__ == "__main__":
    main()
