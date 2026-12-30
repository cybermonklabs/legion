from pathlib import Path
import sys

root = Path(sys.argv[1])


def replace(name, old, new):
    path = root / name
    text = path.read_text()
    assert text.count(old) == 1, (name, old, text.count(old))
    path.write_text(text.replace(old, new))


replace('host-records-codex-schedules.ts',
        'export const codexSchedules: readonly CodexSchedule[] = [\n',
        'export const codexSchedules: readonly CodexSchedule[] = [\n'
        '  { host: "codex", case: "handled", name: "cut-off-turn", placement: ["local"] },\n')
replace('host-records-codex-scenarios.ts',
        'import { CodexModel } from "./host-records-codex-model";',
        'import { codexCutOffTurn } from "./host-records-codex-cut-off";\n'
        'import { CodexModel } from "./host-records-codex-model";')
replace('host-records-codex-scenarios.ts',
        '      switch (`${schedule.case}/${schedule.name}`) {\n',
        '      switch (`${schedule.case}/${schedule.name}`) {\n'
        '        case "handled/cut-off-turn":\n'
        '          await codexCutOffTurn(this, dir);\n'
        '          break;\n')
# One C-u, as in goBack, clears one line. A card that came back to the composer would have many.
replace('host-records-codex-host.ts',
        '  private async waitForComposer(): Promise<void> {\n',
        '  /** Clears the composer until it is blank or shows only Codex\'s own hint, so that the next words are typed alone. */\n'
        '  async emptyComposer(): Promise<void> {\n'
        '    await until(\n'
        '      "the Codex composer to be empty",\n'
        '      async () => {\n'
        '        await this.sendKeys("C-u");\n'
        '        const held = await this.composerText();\n'
        '        return held === "" || held?.startsWith("Ask Codex") ? true : undefined;\n'
        '      },\n'
        '      30_000\n'
        '    );\n'
        '  }\n'
        '  private async waitForComposer(): Promise<void> {\n')
