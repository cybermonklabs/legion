"""Add the two fixed Claude 2.1.311 main-preservation Stop rows to an assembled scratch driver. Starts nothing."""
import argparse
from pathlib import Path

FIXTURE = "host-records-claude-main-stop.ts"
NAMES = ("main-early", "main-late")
IMPORT_ANCHOR = 'import { stopUnechoed } from "./host-records-claude-stop";\n'
IMPORT = 'import { claudeMainStop } from "./host-records-claude-main-stop";\n'
RUN_ANCHOR = '    if (schedule.case === "stop" &&\n        ["still-in-envoy", "still-in-envoy-by-bridge"].includes(schedule.name)) {\n'
RUN = '''    if (schedule.case === "stop" &&
        (schedule.name === "main-early" || schedule.name === "main-late")) {
      const cut = schedule.name;
      await this.inOwnSessions(() => claudeMainStop(this, dir, cut));
      return;
    }
'''
SCHEDULE_ANCHOR = '  { case: "stop", name: "stop-unechoed", placement: ["local"] },\n'
SCHEDULES = ''.join(
    f'  {{ case: "stop", name: "{name}", placement: ["local"], claude: "2.1.311" }},\n'
    for name in NAMES
)
FILTER_ANCHOR = '        (item.claude === undefined || isClaudeAtLeast(selection.claude, item.claude))\n'
FILTER = '''        (!["main-early", "main-late"].includes(item.name) ||
          (item.host === "claude" && selection.claude === "2.1.311")) &&
'''


def refuse(message):
    raise SystemExit(f"REFUSED {message}")


def replace_once(text, anchor, replacement, file):
    count = text.count(anchor)
    if count != 1:
        refuse(f"{file} has {count} exact anchors for {anchor.strip()!r}, not one")
    return text.replace(anchor, replacement, 1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lib", type=Path)
    lib = parser.parse_args().lib.resolve()
    fixture = lib / FIXTURE
    if not fixture.is_file() or fixture.is_symlink():
        refuse(f"copy the owned regular fixture file to {fixture} first")
    scenarios = lib / "host-records-scenarios.ts"
    options = lib / "host-records-options.ts"
    texts = {}
    for file in (scenarios, options):
        if not file.is_file() or file.is_symlink():
            refuse(f"{file} is not a regular assembled-driver input")
        text = file.read_text()
        if "claudeMainStop" in text or any(f'"{name}"' in text for name in NAMES):
            refuse(f"{file} already names a main Stop row")
        texts[file] = text
    scenario_text = replace_once(
        texts[scenarios], IMPORT_ANCHOR, IMPORT_ANCHOR + IMPORT, scenarios
    )
    scenario_text = replace_once(scenario_text, RUN_ANCHOR, RUN + RUN_ANCHOR, scenarios)
    option_text = replace_once(
        texts[options], SCHEDULE_ANCHOR, SCHEDULE_ANCHOR + SCHEDULES, options
    )
    option_text = replace_once(option_text, FILTER_ANCHOR, FILTER + FILTER_ANCHOR, options)
    scenarios.write_text(scenario_text)
    options.write_text(option_text)
    for name in NAMES:
        print(f"registered claude/local/stop/{name} on exactly Claude Code 2.1.311")


if __name__ == "__main__":
    main()
