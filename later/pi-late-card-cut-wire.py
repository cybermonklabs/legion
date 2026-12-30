"""Register the two late-command cut schedules in an assembled driver. Starts nothing and changes no product file."""
import argparse
from pathlib import Path

FIXTURE = "host-records-pi-late-card-cut.ts"
RUNNERS = {
    "late-command-killed-after-refusal": "piLateCommandKilledAfterRefusal",
    "late-command-killed-after-handover": "piLateCommandKilledAfterHandOver",
}


def refuse(text):
    raise SystemExit(f"REFUSED {text}")


def replace(text, old, new, label):
    if text.count(old) != 1:
        refuse(f"{label} has {text.count(old)} exact anchors for {old!r}; refit without guessing")
    return text.replace(old, new)


def wire(root):
    schedules = root / "host-records-pi-schedules.ts"
    gate = root / "host-records-dispatch-gate.ts"
    if not (root / FIXTURE).is_file():
        refuse(f"copy the fixture to {root / FIXTURE} first")
    if "readonly acceptReads:" not in gate.read_text():
        refuse(f"{gate} does not keep Dispatch's answers; run pi-own-picture-stop-wire.py register first")
    text = schedules.read_text()
    for name, runner in RUNNERS.items():
        if name in text or runner in text:
            refuse(f"handled/{name} is already registered")
    anchor = 'import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";'
    text = replace(text, anchor,
        f'import {{ {", ".join(RUNNERS.values())} }} from "./{FIXTURE.removesuffix(".ts")}";\n{anchor}',
        str(schedules))
    table = 'const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [\n'
    rows = "".join(
        f'  {{ case: "handled", name: "{name}", placement: ["local"], run: {runner} }},\n'
        for name, runner in RUNNERS.items())
    text = replace(text, table, table + rows, str(schedules))
    schedules.write_text(text)
    print(f"registered pi/local/handled/{{{','.join(RUNNERS)}}}; no gate or product changes")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    registration = actions.add_parser("register")
    registration.add_argument("lib", type=Path)
    wire(parser.parse_args().lib)


if __name__ == "__main__":
    main()
