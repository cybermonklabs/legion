"""Register the Claude Code fork-topics fixture in a driver's scripts/e2e/lib. Starts nothing."""
import argparse
from pathlib import Path

FIXTURE = "host-records-claude-fork-topics.ts"
NAMES = (
    "fork-keeps-topics",
    "fork-killed-before-registration",
    "clear-after-fork",
    "fork-in-a-new-process",
)
IMPORT_AFTER = 'import { cutOffTurns } from "./host-records-claude-cut-off";\n'
IMPORT = 'import { claudeForkTopics } from "./host-records-claude-fork-topics";\n'
RUN_BEFORE = '    if (schedule.name === "cut-off-turn") {\n'
RUN = """    const forkTopics = claudeForkTopics[schedule.name];
    if (forkTopics !== undefined) {
      await this.inOwnSessions(() => forkTopics(this, dir));
      return;
    }
"""
SCHEDULE_AFTER = '  { case: "follows", name: "new-session", placement: ["local", "pod"] },\n'
SCHEDULES = "".join(
    f'  {{ case: "follows", name: "{name}", placement: ["local"] }},\n' for name in NAMES
)


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def changed(file, edits):
    text = file.read_text()
    if "claudeForkTopics" in text or f'name: "{NAMES[0]}"' in text:
        refuse(f"{file} already registers the fixture")
    for anchor, replacement in edits:
        if text.count(anchor) != 1:
            refuse(f"{file} has {text.count(anchor)} places for {anchor.strip()!r}, not one")
        text = text.replace(anchor, replacement)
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
    new_scenarios = changed(
        scenarios, ((IMPORT_AFTER, IMPORT_AFTER + IMPORT), (RUN_BEFORE, RUN + RUN_BEFORE))
    )
    new_options = changed(options, ((SCHEDULE_AFTER, SCHEDULE_AFTER + SCHEDULES),))
    scenarios.write_text(new_scenarios)
    options.write_text(new_options)
    for name in NAMES:
        print(f"registered claude/local/follows/{name}")


if __name__ == "__main__":
    main()
