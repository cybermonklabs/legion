"""Register the Claude Code Send, Retry and Stop fixture in a driver's scripts/e2e/lib. Starts nothing."""
import argparse
from pathlib import Path

FIXTURE = "host-records-claude-retry-stop.ts"
NAMES = ("retried-then-stopped", "retried-then-stopped-by-bridge", "stopped-on-its-line")
IMPORT_AFTER = '} from "./host-records-claude-later-copies";\n'
IMPORT = 'import { claudeRetriedThenStopped, claudeStoppedOnItsLine } from "./host-records-claude-retry-stop";\n'
RUN_AFTER = '      "other-mode-after-the-upgrade": claudeOtherModeAfterTheUpgrade,\n'
RUN = (
    '      "retried-then-stopped": claudeRetriedThenStopped,\n'
    '      "stopped-on-its-line": claudeStoppedOnItsLine,\n'
)
SCHEDULE_AFTER = '  { case: "stop", name: "stop-unechoed", placement: ["local"] },\n'
SCHEDULES = "".join(f'  {{ case: "stop", name: "{name}", placement: ["local"] }},\n' for name in NAMES)


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def changed(file, edits):
    text = file.read_text()
    if "claudeRetriedThenStopped" in text or f'"{NAMES[0]}"' in text:
        refuse(f"{file} already registers the fixture")
    for anchor, addition in edits:
        if text.count(anchor) != 1:
            refuse(f"{file} has {text.count(anchor)} places for {anchor.strip()!r}, not one")
        text = text.replace(anchor, anchor + addition)
    return text


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lib", type=Path)
    lib = parser.parse_args().lib
    if not (lib / FIXTURE).is_file():
        refuse(f"copy the fixture to {lib / FIXTURE} first")
    scenarios = lib / "host-records-scenarios.ts"
    options = lib / "host-records-options.ts"
    # Both texts are made before either file is written, so a refusal leaves the driver as it was.
    new_scenarios = changed(scenarios, ((IMPORT_AFTER, IMPORT), (RUN_AFTER, RUN)))
    new_options = changed(options, ((SCHEDULE_AFTER, SCHEDULES),))
    scenarios.write_text(new_scenarios)
    options.write_text(new_options)
    for name in NAMES:
        print(f"registered claude/local/stop/{name}")


if __name__ == "__main__":
    main()
