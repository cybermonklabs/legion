"""Register the real Pi fixture for the second copy of a task child's unanswered line. Starts nothing.

Run it after `pi-child-save-wire.py register`, whose import and rows it extends.
"""
import argparse
from pathlib import Path

NAME = "pi-child-repeat"
RUN = "piChildRepeat"
FIXTURE = "host-records-pi-child-save.ts"
# What each copied file must hold, so that an older copy refuses here and not in a host run.
NEEDS = {
    FIXTURE: f"export async function {RUN}(",
    "host-records-pi-child-save-hold.ts": 'pi.on("session_shutdown"',
}
IMPORT = 'import { piChildSave, piEndedChild } from "./host-records-pi-child-save";\n'
ROW = '  { case: "lost-record", name: "pi-ended-child", placement: ["local"], run: piEndedChild },\n'


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def register(root):
    for name, needed in NEEDS.items():
        file = root / name
        if not file.is_file():
            refuse(f"copy {name} to {root} before registration")
        if file.read_text().count(needed) != 1:
            refuse(f"{file} is not the version with {needed!r}")
    file = root / "host-records-pi-schedules.ts"
    text = file.read_text()
    if f'name: "{NAME}"' in text or RUN in text:
        refuse(f"{file} already registers {NAME}")
    for anchor in (IMPORT, ROW):
        if text.count(anchor) != 1:
            refuse(f"{file} has {text.count(anchor)} registration anchors for {anchor!r}; run pi-child-save-wire.py register first")
    changed = text.replace(IMPORT, IMPORT.replace("{ piChildSave", f"{{ {RUN}, piChildSave"))
    row = f'  {{ case: "lost-record", name: "{NAME}", placement: ["local"], run: {RUN} }},\n'
    file.write_text(changed.replace(ROW, ROW + row))
    print(f"registered pi/local/lost-record/{NAME}; requires HOST_RECORDS_PI_STORAGE=file or sql")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    commands.add_parser("register").add_argument("lib", type=Path)
    register(parser.parse_args().lib)


if __name__ == "__main__":
    main()
