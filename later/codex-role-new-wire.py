"""Register the paired Codex `/new` role schedules in a driver copy, or emit their one product mutation. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

SOURCE = "packages/claude-envoy/src/codex/codex-take-rule.ts"
FIXTURE = "scripts/e2e/lib/host-records-codex-role-new.ts"
HELD = ("new-thread-role-held", "codexNewThreadRoleHeld")
ABSENT = ("new-thread-role-absent", "codexNewThreadRoleAbsent")
SELECTORS = (HELD, ABSENT)
RED = "A message that Codex did not have at /new did not reach the new session that holds the role"
HELPERS = (
    "interface Mail {",
    "const AFTER_THE_RUN_SECS = ",
    "function unloadThreadsAfter(",
    "const QUEUE_LOOK_MS = ",
    "function threadsThatShow(",
    "async function shownOnce(",
    "async function bringAgain(",
    "function isQueued(",
)
RULE = '''  if (isPod || role === "held") return "next"
  return role === "none" ? "leave" : "wait"
'''
HELD_AS_NONE = '''  if (isPod) return "next"
  return role === "not known" ? "wait" : "leave"
'''


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def replace_once(text, before, after, label):
    if text.count(before) != 1:
        refuse(f"{label}: expected one exact anchor, got {text.count(before)}: {before!r}")
    return text.replace(before, after)


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.decode().strip()}")
    return result.stdout


def immutable(repo, commit):
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        refuse(f"{commit!r} is not an immutable full commit")
    if git(repo, "rev-parse", "--verify", f"{commit}^{{commit}}").decode().strip() != commit:
        refuse(f"{commit} does not identify the supplied commit")


def exported(text, declaration, label):
    if text.count(f"\nexport {declaration}") == 1 and f"\n{declaration}" not in text:
        return text
    return replace_once(text, f"\n{declaration}", f"\nexport {declaration}", label)


def wire(root):
    fixture = root / Path(FIXTURE).name
    if not fixture.is_file():
        refuse(f"copy {Path(FIXTURE).name} to {root} before registration")
    fixture_text = fixture.read_text()
    schedules_file = root / "host-records-codex-schedules.ts"
    scenarios_file = root / "host-records-codex-scenarios.ts"
    pod_file = root / "host-records-codex-pod.ts"
    schedules = schedules_file.read_text()
    scenarios = scenarios_file.read_text()
    pod = pod_file.read_text()
    for name, function in SELECTORS:
        if f'name: "{name}"' in schedules or function in scenarios:
            refuse(f"{name} is already registered")
        if fixture_text.count(f"export async function {function}(") != 1:
            refuse(f"{fixture} has no unique implementation of {function}")
    for declaration in HELPERS:
        pod = exported(pod, declaration, pod_file)
    table = "export const codexSchedules: readonly CodexSchedule[] = [\n"
    rows = "".join(
        f'  {{ host: "codex", case: "handled", name: "{name}", placement: ["local"] }},\n'
        for name, _ in SELECTORS
    )
    schedules = replace_once(schedules, table, table + rows, schedules_file)
    imported = 'import { CodexModel } from "./host-records-codex-model";'
    functions = ", ".join(function for _, function in SELECTORS)
    scenarios = replace_once(scenarios, imported,
        f'import {{ {functions} }} from "./host-records-codex-role-new";\n' + imported,
        scenarios_file)
    switch = "      switch (`${schedule.case}/${schedule.name}`) {\n"
    cases = "".join(
        f'        case "handled/{name}":\n          await {function}(this, dir);\n          break;\n'
        for name, function in SELECTORS
    )
    scenarios = replace_once(scenarios, switch, switch + cases, scenarios_file)
    schedules_file.write_text(schedules)
    scenarios_file.write_text(scenarios)
    pod_file.write_text(pod)
    print(json.dumps({"host": "codex", "placement": "local", "store": "file", "base": None,
        "selectors": [f"handled/{name}" for name, _ in SELECTORS], "startsHosts": False}, indent=2))


def control(args):
    immutable(args.repo, args.product)
    source_bytes = git(args.repo, "show", f"{args.product}:{SOURCE}")
    source = source_bytes.decode()
    opening = "export function decideTake("
    if source.count(opening) != 1 or source.index(opening) > source.find(RULE):
        refuse("the product no longer has the reviewed role rule at the end of decideTake")
    changed = replace_once(source, RULE, HELD_AS_NONE, SOURCE)
    patch = (f"diff --git a/{SOURCE} b/{SOURCE}\n" + "".join(difflib.unified_diff(
        source.splitlines(True), changed.splitlines(True), f"a/{SOURCE}", f"b/{SOURCE}"))).encode()
    fixture = Path(__file__).with_name(Path(FIXTURE).name).read_bytes()
    if fixture.count(RED.encode()) != 1:
        refuse("the sibling fixture no longer names the qualified behavioral red exactly once")
    args.out.mkdir(parents=True, exist_ok=True)
    destination = args.out / "codex-held-role-as-none.patch"
    destination.write_bytes(patch)
    selection = {"host": "codex", "placement": "local", "store": "file", "base": None,
        "case": "handled", "env": {}}
    manifest = {
        "product": args.product, "source": SOURCE,
        "sourceSha256": hashlib.sha256(source_bytes).hexdigest(),
        "mutatedSourceSha256": hashlib.sha256(changed.encode()).hexdigest(),
        "patch": str(destination), "patchSha256": hashlib.sha256(patch).hexdigest(),
        "fixture": {"path": FIXTURE, "sha256": hashlib.sha256(fixture).hexdigest()},
        "mutation": "decideTake: outside a pod a held role answers leave, as no role does; a pod and an unknown role answer as before",
        "selections": [{**selection, "schedule": HELD[0]}],
        "unchangedCompanion": {**selection, "schedule": ABSENT[0]},
        "expectedRed": RED,
        "qualifiedCause": [
            "the unmodified positive at the same product head passed, or failed only with The new session showed a message more than once",
            "role-new.jsonl has before-the-first-prompt and once-the-new-session-is-served, each with the same stopped queue run in state T",
            "the new-session row names the new thread as the holder of the claimed role, in the same Codex process",
            "the fresh role mail has one row in the new thread",
            "in after-the-fresh-role-mail the topic message has no row, no attempt and no queue run in either thread, and no frame to the new session",
            "the red names topic; it can name others too, since the listener's own copies of direct and role mail do not pass this rule",
        ],
        "notQualified": ["setup refusal", "build or pack failure", "the queue run ended before the new session was served",
            "the fresh role mail did not show", "a red that does not name topic", "a message shown more than once",
            "any other assertion"],
        "runtimeRun": False,
        "composition": "apply only to a separately recorded control product; overlay the byte-identical driver; never apply to the positive product",
        "proofPatchRequired": False,
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    command = commands.add_parser("wire")
    command.add_argument("lib", type=Path)
    command = commands.add_parser("control")
    command.add_argument("--repo", required=True, type=Path)
    command.add_argument("--product", required=True)
    command.add_argument("--out", required=True, type=Path)
    args = parser.parse_args()
    if args.command == "wire":
        wire(args.lib)
    else:
        control(args)


if __name__ == "__main__":
    main()
