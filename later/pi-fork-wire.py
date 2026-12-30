"""Register the real Pi fork fixture or prepare its product-bound negative controls. Starts nothing."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess

READER = "packages/pi-envoy/src/host-records.ts"
TAKEOVER = "packages/pi-envoy/src/record-takeover.ts"
FIXTURE = "scripts/e2e/lib/host-records-pi-fork.ts"
TABLE = "scripts/e2e/lib/host-records-pi-schedules.ts"
PIN = ".omp-pin"
SCHEDULES = {"pi-fork": "piFork", "pi-fork-upgraded": "piForkUpgraded", "pi-fork-fresh": "piForkFresh"}
UPGRADED, FRESH = "pi-fork-upgraded", "pi-fork-fresh"
FILTER = "filter((record) => !isForeign(binding, record))"
REBOUND = "map((record) => rebound(binding, record))"
FOLLOWS = '  const follows: LegacyTakeoverInput["follows"] ='
# Each control removes one rule of the product. `forms` has each text of the rule that a part C commit has had, with the text
# less that rule. `needs` is other text that the product must have, since without it the failure would not come from that rule.
# `reds` has the failure that each selector must show, and `literals` the parts of it that stand in the fixture.
CONTROLS = {
    "copied-records-as-own": {
        "source": READER,
        "forms": {
            "rebound-then-filtered": (
                f"    const own = records\n      .{REBOUND}\n      .{FILTER};\n",
                f"    const own = records.{REBOUND};\n",
            ),
            "filtered": (f"    const own = records.{FILTER};\n", "    const own = records;\n"),
        },
        "needs": {},
        "reds": dict.fromkeys(
            (UPGRADED, FRESH), "The fork in the program that forked to register with the listener"
        ),
        "literals": ("The fork in the program that forked", " to register with the listener"),
        "cause": "Host record belongs to another binding",
        "shows": "only that a fork which reads copied records as its own cannot register",
    },
    "saved-list-not-taken-over": {
        "source": TAKEOVER,
        "forms": {
            "copied-or-older-list": (
                f'{FOLLOWS}\n    state === undefined\n      ? {{ kind: "retain" }}\n'
                '      : { ...state, kind: "replace", topics: rememberedTopics(state.topics) };\n',
                f'{FOLLOWS} {{ kind: "retain" }};\n',
            ),
        },
        "needs": {TAKEOVER: "copiedFollows(binding, entries)"},
        "reds": {
            UPGRADED: "The upgraded session lost topics that it follows",
            FRESH: "The fork in a new program lost topics that it follows",
        },
        "literals": ("The upgraded session", "The fork in a new program", " lost topics that it follows"),
        "cause": None,
        "shows": "that main's saved list reaches the upgraded session, and the copied list the fork's own records",
    },
    "copied-lines-not-found": {
        "source": READER,
        "forms": {
            "search": (
                "    findRepeat: search,\n",
                '    findRepeat: async () => ({ kind: "absent" as const }),\n',
            ),
        },
        # Where takeover records a fork's copied lines as handled, those records hide this control.
        "needs": {TAKEOVER: "rows: copied ? [] : "},
        "reds": dict.fromkeys(
            (UPGRADED, FRESH), "Pi fork shows a copied message 2 times in-the-forking-program"
        ),
        "literals": ("Pi fork shows a copied message ", " times ", '"in-the-forking-program"'),
        "cause": None,
        "shows": "that a repeat of a message which the fork copied is found by its line",
    },
}


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def git(repo, *args):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
    if result.returncode:
        refuse(f"git {' '.join(args[:2])}: {result.stderr.decode().strip()}")
    return result.stdout


def immutable(repo, value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        refuse(f"{value!r} is not an immutable full commit")
    if git(repo, "rev-parse", "--verify", f"{value}^{{commit}}").decode().strip() != value:
        refuse(f"{value} does not identify the supplied commit")


def register(root):
    file = root / "host-records-pi-schedules.ts"
    fixture = root / "host-records-pi-fork.ts"
    if not fixture.is_file():
        refuse(f"copy the real fixture to {fixture} before registration")
    text = file.read_text()
    anchor = 'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";'
    table = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
    for token in (anchor, table):
        if text.count(token) != 1:
            refuse(f"{file} has {text.count(token)} registration anchors for {token!r}")
    if 'name: "pi-fork' in text or "./host-records-pi-fork" in text:
        refuse(f"{file} already registers the fork fixture")
    names = ", ".join(SCHEDULES.values())
    rows = "".join(
        f'  {{ case: "lost-record", name: "{name}", placement: ["local"], base: true, run: {run} }},\n'
        for name, run in SCHEDULES.items()
    )
    changed = text.replace(anchor, f'import {{ {names} }} from "./host-records-pi-fork";\n' + anchor)
    file.write_text(changed.replace(table, table + rows))
    for name in SCHEDULES:
        print(f"registered pi/local/lost-record/{name}; --base and HOST_RECORDS_PI_STORAGE are required")


def fitted(name, sources):
    """The mutation of one control in the product's own text."""
    rule = CONTROLS[name]
    path = rule["source"]
    source = sources[path]
    fits = [form for form, (old, _) in rule["forms"].items() if source.count(old) == 1]
    if len(fits) != 1:
        refuse(f"{name}: {path} fits {fits}, not one of {list(rule['forms'])}; refit before use")
    for needed, text in rule["needs"].items():
        if text not in sources[needed]:
            refuse(f"{name}: {needed} no longer has {text!r}; refit before use")
    old, new = rule["forms"][fits[0]]
    mutated = source.replace(old, new)
    lines = difflib.unified_diff(source.splitlines(True), mutated.splitlines(True), f"a/{path}", f"b/{path}")
    patch = f"diff --git a/{path} b/{path}\n{''.join(lines)}".encode()
    return {"form": fits[0], "old": old, "new": new}, patch


def control(args):
    immutable(args.repo, args.product)
    immutable(args.repo, args.driver)
    changed = git(args.repo, "diff", "--name-only", args.product, args.driver).decode().splitlines()
    foreign = [file for file in changed if not file.startswith("scripts/e2e/")]
    if foreign:
        refuse(f"the driver changes product files: {foreign}")
    sources = {path: git(args.repo, "show", f"{args.product}:{path}").decode() for path in (READER, TAKEOVER)}
    fixture = git(args.repo, "show", f"{args.driver}:{FIXTURE}")
    table = git(args.repo, "show", f"{args.driver}:{TABLE}").decode()
    missing = [name for name in SCHEDULES if f'name: "{name}"' not in table]
    if missing:
        refuse(f"the driver does not register {missing}")
    pin = git(args.repo, "show", f"{args.product}:{PIN}").decode().strip()
    names = args.control or list(CONTROLS)
    prepared = {}
    for name in names:
        absent = [text for text in CONTROLS[name]["literals"] if text.encode() not in fixture]
        if absent:
            refuse(f"{name}: the driver's fixture has no {absent}")
        prepared[name] = fitted(name, sources)
    args.out.mkdir(parents=True, exist_ok=True)
    controls = {}
    for name, (mutation, patch) in prepared.items():
        file = args.out / f"pi-fork-{name}.patch"
        file.write_bytes(patch)
        rule = CONTROLS[name]
        controls[name] = {
            "source": rule["source"],
            "sourceSha256": hashlib.sha256(sources[rule["source"]].encode()).hexdigest(),
            "mutation": {"path": str(file), "sha256": hashlib.sha256(patch).hexdigest(), **mutation},
            "compositionOrder": [str(file)],
            "expectedBehaviorFailure": {f"lost-record/{selector}": red for selector, red in rule["reds"].items()},
            "requiredCauseEvidence": rule["cause"],
            "shows": rule["shows"],
        }
    manifest = {
        "product": args.product,
        "driver": args.driver,
        "driverFixtureSha256": hashlib.sha256(fixture).hexdigest(),
        "ompPin": pin,
        "positiveSelector": "lost-record/pi-fork",
        "composeOn": args.driver,
        "controls": controls,
        "evidence": "the reason in verdict.json holds the failure, and the cause where one is required",
        "notQualified": ["refused", "setup not reached", "missing verdict", "another failure", "positive companion not green"],
        "stores": ["file", "sql"],
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    registration = commands.add_parser("register")
    registration.add_argument("lib", type=Path)
    mutation = commands.add_parser("control")
    mutation.add_argument("--repo", type=Path, required=True)
    mutation.add_argument("--product", required=True)
    mutation.add_argument("--driver", required=True)
    mutation.add_argument("--out", type=Path, required=True)
    mutation.add_argument("--control", action="append", choices=list(CONTROLS), help="default: each control")
    args = parser.parse_args()
    if args.action == "register":
        register(args.lib)
    else:
        control(args)


if __name__ == "__main__":
    main()
