"""Register real Codex torn-sent upgrade schedules or emit one D-bound mutation. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

BASE = "a42a01bc43a6fd2a63a8c226335e6c8e3605a841"
SOURCE = "packages/claude-envoy/src/codex/codex-inbox.ts"
FIXTURE = "scripts/e2e/lib/host-records-codex-torn-sent-upgrade.ts"
SELECTORS = (
    ("torn-sent-upgrade", "codexTornSentUpgrade"),
    ("torn-sent-return-and-back", "codexTornSentReturnAndBack"),
)
RED = "A torn sent file prevented valid old history and pending mail from migrating"
RULE = '''    } catch (error) {
      if (!unreadSentFiles.has(file)) {
        unreadSentFiles.add(file)
        process.stderr.write(
          `envoy: skipping unreadable Codex queue history ${file} — ${messageFor(error)}\\n`,
        )
      }
      continue
    }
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


def wire(root):
    fixture = root / Path(FIXTURE).name
    if not fixture.is_file():
        refuse(f"copy {Path(FIXTURE).name} to {root} before registration")
    fixture_text = fixture.read_text()
    schedules_file = root / "host-records-codex-schedules.ts"
    scenarios_file = root / "host-records-codex-scenarios.ts"
    schedules = schedules_file.read_text()
    scenarios = scenarios_file.read_text()
    for name, function in SELECTORS:
        if f'name: "{name}"' in schedules or function in scenarios:
            refuse(f"{name} is already registered")
        if fixture_text.count(f"export async function {function}(") != 1:
            refuse(f"{fixture} has no unique implementation of {function}")
    table = "export const codexSchedules: readonly CodexSchedule[] = [\n"
    rows = "".join(
        f'  {{ host: "codex", case: "upgrade", name: "{name}", placement: ["local"], base: true }},\n'
        for name, _ in SELECTORS
    )
    schedules = replace_once(schedules, table, table + rows, schedules_file)
    imported = 'import { CodexModel } from "./host-records-codex-model";'
    functions = ", ".join(function for _, function in SELECTORS)
    scenarios = replace_once(scenarios, imported,
        f'import {{ {functions} }} from "./host-records-codex-torn-sent-upgrade";\n' + imported,
        scenarios_file)
    switch = "      switch (`${schedule.case}/${schedule.name}`) {\n"
    cases = "".join(
        f'        case "upgrade/{name}":\n          await {function}(this, dir);\n          break;\n'
        for name, function in SELECTORS
    )
    scenarios = replace_once(scenarios, switch, switch + cases, scenarios_file)
    schedules_file.write_text(schedules)
    scenarios_file.write_text(scenarios)
    print(json.dumps({"host": "codex", "placement": "local", "store": "file", "base": BASE,
        "selectors": [f"upgrade/{name}" for name, _ in SELECTORS], "startsHosts": False}, indent=2))


def control(args):
    immutable(args.repo, args.product)
    source_bytes = git(args.repo, "show", f"{args.product}:{SOURCE}")
    source = source_bytes.decode()
    opening = "export async function sentRuns(directory: string): Promise<readonly (OwnRun | LegacyRun)[]> {"
    if source.count(opening) != 1 or source.count(RULE) != 1:
        refuse("D no longer has the reviewed single malformed-file catch inside sentRuns")
    function_start = source.index(opening)
    next_function = source.index("\nfunction record(", function_start)
    catch_at = source.index(RULE)
    if not function_start < catch_at < next_function:
        refuse("the malformed-file isolation catch is outside sentRuns")
    # Keep the exact one-time diagnostic and every read/validation/run-identity branch.
    # Only refusing the single bad file becomes refusing the whole migration.
    changed_rule = replace_once(RULE, "      continue\n", "      throw error\n", "sentRuns catch")
    changed = replace_once(source, RULE, changed_rule, SOURCE)
    patch = (f"diff --git a/{SOURCE} b/{SOURCE}\n" + "".join(difflib.unified_diff(
        source.splitlines(True), changed.splitlines(True), f"a/{SOURCE}", f"b/{SOURCE}"))).encode()
    fixture = Path(__file__).with_name(Path(FIXTURE).name).read_bytes()
    if fixture.count(RED.encode()) != 1:
        refuse("the sibling fixture no longer names the qualified behavioral red exactly once")
    args.out.mkdir(parents=True, exist_ok=True)
    destination = args.out / "codex-torn-sent-no-isolation.patch"
    destination.write_bytes(patch)
    selections = [{"host": "codex", "placement": "local", "store": "file", "base": BASE,
        "case": "upgrade", "schedule": name, "env": {}} for name, _ in SELECTORS]
    manifest = {
        "product": args.product, "base": BASE, "source": SOURCE,
        "sourceSha256": hashlib.sha256(source_bytes).hexdigest(),
        "mutatedSourceSha256": hashlib.sha256(changed.encode()).hexdigest(),
        "patch": str(destination), "patchSha256": hashlib.sha256(patch).hexdigest(),
        "fixture": {"path": FIXTURE, "sha256": hashlib.sha256(fixture).hexdigest()},
        "mutation": "sentRuns per-file catch: continue -> throw error; preserve the once-per-file warning",
        "notTheBroadQueuePatch": "no codex-takes, hook batches, run IDs, queue ordering, or other source change",
        "selections": selections,
        "expectedRed": RED,
        "qualifiedCause": [
            "old-release-stopped-and-torn records actual old queue argv, matching native input and UserMessage companion, real target/sibling paths and original bytes",
            "target's final byte alone is truncated after killOwned ends the old host; valid sibling/replay/turn files survive",
            "head-failed records DeadlineError, live real plugin, and current-generation native resume prompt",
            "one actual MCP stderr warning naming the exact torn path is read from Codex logs SQLite",
            "valid sibling import absent and pending independent-topic/role rows both absent",
            "all torn target bytes and valid sibling bytes remain unchanged at failure",
        ],
        "notQualified": ["setup refusal", "build or pack failure", "missing old queue run", "arbitrary unread path",
            "wrong target digest", "missing native input/companion", "unattributed timeout", "missing warning",
            "different assertion", "earlier positive companion failed"],
        "positiveCompanions": ["valid sibling person-row names exact legacy run ID/digest/at",
            "valid old shown messages stay at one row under new-sequence and direct replay",
            "damaged targets with surviving handled/taken evidence stay at one row and settle under both redeliveries",
            "pending independent-topic and role mail show once", "fresh session/person/topic/role mail show once",
            "returnAndBack imports rollback follows, handles fresh old mail and preserves owed/not-owed behavior"],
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
