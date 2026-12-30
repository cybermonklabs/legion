"""Register the native Codex fork topic schedules in a composed scratch driver. Starts nothing."""
import argparse
from pathlib import Path


SELECTORS = (
    ("fork-topics", "codexForkTopics"),
    ("fork-topics-save-before-register", "codexForkTopicsSaveBeforeRegister"),
    ("fork-topics-new-process", "codexForkTopicsNewProcess"),
    ("loaded-fork-resume", "codexLoadedForkResume"),
    ("loaded-new-resume", "codexLoadedNewResume"),
)


def replace_once(text, anchor, replacement, file):
    count = text.count(anchor)
    if count != 1:
        raise SystemExit(f"REFUSED {file}: expected one anchor {anchor!r}, got {count}")
    return text.replace(anchor, replacement)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lib", type=Path)
    args = parser.parse_args()
    root = args.lib
    fixture = root / "host-records-codex-fork-topics.ts"
    if not fixture.is_file():
        raise SystemExit(f"REFUSED copy the real fixture to {fixture} before registration")
    schedules_file = root / "host-records-codex-schedules.ts"
    scenarios_file = root / "host-records-codex-scenarios.ts"
    schedules = schedules_file.read_text()
    scenarios = scenarios_file.read_text()
    for name, function in SELECTORS:
        if f'name: "{name}"' in schedules or function in scenarios:
            raise SystemExit(f"REFUSED {name} is already registered")
    fixture_text = fixture.read_text()
    for _, function in SELECTORS:
        anchor = f"export async function {function}("
        if fixture_text.count(anchor) != 1:
            raise SystemExit(f"REFUSED {fixture}: missing unique implementation {function}")
    table = "export const codexSchedules: readonly CodexSchedule[] = [\n"
    rows = "".join(
        f'  {{ host: "codex", case: "follows", name: "{name}", placement: ["local"] }},\n'
        for name, _ in SELECTORS
    )
    schedules = replace_once(schedules, table, table + rows, schedules_file)
    imported = 'import { CodexModel } from "./host-records-codex-model";'
    imports = "import {\n" + "".join(
        f"  {function},\n" for _, function in SELECTORS
    ) + '} from "./host-records-codex-fork-topics";\n'
    scenarios = replace_once(scenarios, imported, imports + imported, scenarios_file)
    switch = "      switch (`${schedule.case}/${schedule.name}`) {\n"
    cases = "".join(
        f'        case "follows/{name}":\n'
        f"          await {function}(this, dir);\n"
        "          break;\n"
        for name, function in SELECTORS
    )
    scenarios = replace_once(scenarios, switch, switch + cases, scenarios_file)
    schedules_file.write_text(schedules)
    scenarios_file.write_text(scenarios)
    for name, _ in SELECTORS:
        print(f"registered codex/local/follows/{name}; no --base required")


if __name__ == "__main__":
    main()
