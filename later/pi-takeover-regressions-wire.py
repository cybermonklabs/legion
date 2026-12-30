"""Register live Pi takeover regressions or record an unchanged a284c746 control pair. Starts nothing."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess

BASE = "e513b78e3ce5e4e8634d380a7c1c4c6afdd88197"
CONTROL = "a284c746e1291d489bf8e5fdcd6be17253790366"
FIXTURE = "scripts/e2e/lib/host-records-pi-takeover-regressions.ts"
TAKEOVER = "packages/pi-envoy/src/record-takeover.ts"
SOURCES = (
    TAKEOVER,
    "packages/pi-envoy/extensions/envoy.ts",
    "packages/pi-envoy/src/host-records.ts",
    "packages/envoy-client/src/host/legacy-takeover.ts",
    "packages/envoy-client/src/host/identity.ts",
    "packages/contracts/src/envelope.ts",
)
SELECTORS = [
    f"upgrade/{case}-{store}"
    for case in ("github-source-takeover", "slack-source-takeover", "agent-person-key-second-takeover")
    for store in ("file", "sql")
]
ORACLES = {
    "external": "An external source event handled by main showed again after takeover under a new event_id",
    "person": "Agent-topic card hid an unseen person's message at the second upgrade",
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
        refuse(f"{value} is not the supplied commit")


def register(root):
    fixture = root / Path(FIXTURE).name
    if not fixture.is_file():
        refuse(f"copy the fixture to {fixture} before registration")
    source = fixture.read_text()
    for token in (*ORACLES.values(), "export async function piExternalSourceTakeover(", "export async function piAgentKeyAtSecondTakeover("):
        if source.count(token) != 1:
            refuse(f"{fixture} has {source.count(token)} fixture anchors for {token!r}")
    path = root / "host-records-pi-schedules.ts"
    text = path.read_text()
    anchor = 'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";'
    table = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
    for token in (anchor, table):
        if text.count(token) != 1:
            refuse(f"{path} has {text.count(token)} schedule anchors for {token!r}")
    if 'from "./host-records-pi-takeover-regressions"' in text:
        refuse(f"{path} already imports takeover regressions")
    rows = []
    for source_name in ("github", "slack"):
        for store in ("file", "sql"):
            name = f"{source_name}-source-takeover-{store}"
            if f'name: "{name}"' in text:
                refuse(f"{path} already registers {name}")
            rows.append(f'  {{ case: "upgrade", name: "{name}", placement: ["local"], base: true, run: (scenarios, dir) => piExternalSourceTakeover(scenarios, dir, "{source_name}", "{store}") }},\n')
    for store in ("file", "sql"):
        name = f"agent-person-key-second-takeover-{store}"
        if f'name: "{name}"' in text:
            refuse(f"{path} already registers {name}")
        rows.append(f'  {{ case: "upgrade", name: "{name}", placement: ["local"], base: true, run: (scenarios, dir) => piAgentKeyAtSecondTakeover(scenarios, dir, "{store}") }},\n')
    changed = text.replace(anchor, 'import { piAgentKeyAtSecondTakeover, piExternalSourceTakeover } from "./host-records-pi-takeover-regressions";\n' + anchor)
    path.write_text(changed.replace(table, table + "".join(rows)))
    print(json.dumps({"host": "pi", "placement": "local", "base": BASE, "selectors": SELECTORS}, indent=2))


def product_unchanged(repo, product, driver):
    changed = git(repo, "diff", "--name-only", product, driver).decode().splitlines()
    foreign = [path for path in changed if not path.startswith("scripts/e2e/")]
    if foreign:
        refuse(f"the driver {driver} changes product files relative to {product}: {foreign}")
    facts = []
    for path in SOURCES:
        original = git(repo, "show", f"{product}:{path}")
        if original != git(repo, "show", f"{driver}:{path}"):
            refuse(f"{driver} does not preserve {product}:{path}")
        facts.append({"path": path, "sha256": hashlib.sha256(original).hexdigest()})
    return facts


def controls(args):
    for value in (BASE, CONTROL, args.product, args.driver, args.control_driver):
        immutable(args.repo, value)
    if args.product == CONTROL:
        refuse("the repaired positive product is the known-broken control product")
    positive_sources = product_unchanged(args.repo, args.product, args.driver)
    control_sources = product_unchanged(args.repo, CONTROL, args.control_driver)
    fixture = git(args.repo, "show", f"{args.driver}:{FIXTURE}")
    if fixture != git(args.repo, "show", f"{args.control_driver}:{FIXTURE}"):
        refuse("positive and control drivers do not contain byte-identical takeover fixtures")
    for token in ORACLES.values():
        if fixture.count(token.encode()) != 1:
            refuse(f"the fixture does not have one behavior oracle {token!r}")
    schedules = []
    for driver in (args.driver, args.control_driver):
        text = git(args.repo, "show", f"{driver}:scripts/e2e/lib/host-records-pi-schedules.ts").decode()
        for selector in SELECTORS:
            name = selector.split("/", 1)[1]
            if text.count(f'name: "{name}"') != 1:
                refuse(f"{driver} does not register {selector} exactly once")
        schedules.append({"driver": driver, "sha256": hashlib.sha256(text.encode()).hexdigest()})
    old = git(args.repo, "show", f"{CONTROL}:{TAKEOVER}").decode()
    anchors = (
        "const cards = printedCards(binding, survey);",
        "const traces = personTraces(binding, survey, cards, now);",
        "if (key?.startsWith(personKey) !== true) continue;",
        "const dedupeKey = printed.dedupeKey ?? keysByEvent.get(printed.eventId ?? \"\");",
    )
    for anchor in anchors:
        if old.count(anchor) != 1:
            refuse(f"the known-broken control has {old.count(anchor)} anchors for {anchor!r}")
    args.out.mkdir(parents=True, exist_ok=True)
    for role, driver in (("positive", args.driver), ("control", args.control_driver)):
        (args.out / f"{role}-selections.json").write_text(json.dumps([
            {"product": args.product if role == "positive" else CONTROL,
             "driver": driver, "host": "pi", "placement": "local", "base": BASE,
             "case": selector.split("/", 1)[0], "schedule": selector.split("/", 1)[1]}
            for selector in SELECTORS
        ], indent=2) + "\n")
    manifest = {
        "positiveProduct": args.product,
        "positiveDriver": args.driver,
        "controlProduct": CONTROL,
        "controlDriver": args.control_driver,
        "baseline": BASE,
        "mutation": "none; unchanged reviewer-known-broken a284c746 product with the identical new fixture",
        "fixture": {"path": FIXTURE, "sha256": hashlib.sha256(fixture).hexdigest()},
        "positiveSources": positive_sources,
        "controlSources": control_sources,
        "controlSourceAnchors": list(anchors),
        "scheduleSources": schedules,
        "selectors": SELECTORS,
        "stores": ["file", "sql"],
        "requiredPositiveCompanions": ["fresh external source event shown and committed once", "candidate-handled external source event replayed under a new event_id stays at one row with every other field equal", "fresh genuine person shown and committed once"],
        "qualifiedRed": ORACLES,
        "controlAttribution": {
            "external": {"stage": "replayed-external-source", "field": "imported", "required": "a legacy-unknown completion for the original source/eventId whose conversation evidence row is the original main card"},
            "person": {"stage": "second-upgrade-imports", "field": "attributedPerson", "required": "a legacy-unknown completion for the actual target person resource=message attempt=1 mode=steer target=session:<session>, whose conversation evidence row is attackCardEntry", "positiveRequired": "prematurePerson is empty"},
        },
        "requiredRuntimeEvidence": ["main-handled or authentic-legacy-attempt", "positive-companion", "positive-replay-companion for external cases", "replayed-external-source.imported tied to the original main card for external cases", "settled-effect", "consumer-before-pause with every num_ack_pending=0 for person case", "authentic-agent-key-collision for person case", "rollback-fresh-legacy-state for person case", "second-upgrade-imports with attributedPerson tied to attackCardEntry for a person control red, or prematurePerson empty for repaired pass", "consumer-pause at each transition for person case", "no-earlier-person-effect at each pre-replay stage for person case"],
        "notQualified": ["setup refusal", "timeout", "missing verdict", "missing source header", "replay changed another envelope field", "missing imported completion", "hidden person without matching agent-card legacy evidence", "pending ack before pause", "lost consumer pause", "earlier person effect", "positive companion failed", "another assertion failed"],
        "proofPatch": "none for these cases",
    }
    (args.out / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    print(json.dumps(manifest, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    wire = commands.add_parser("register")
    wire.add_argument("root", type=Path)
    control = commands.add_parser("controls")
    control.add_argument("--repo", type=Path, required=True)
    control.add_argument("--product", required=True)
    control.add_argument("--driver", required=True)
    control.add_argument("--control-driver", required=True)
    control.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if args.command == "register":
        register(args.root)
    else:
        controls(args)


if __name__ == "__main__":
    main()
