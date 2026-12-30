"""codex-code-mode-wire.py <scripts/e2e/lib>: gives the assembled driver Codex's code mode and its cases; runs after wire.py"""
import sys

d = sys.argv[1]


def sub(f, a, b):
    p = d + "/" + f
    s = open(p).read()
    assert s.count(a) == 1, (f, a, s.count(a))
    open(p, "w").write(s.replace(a, b))


# The stand-in model: what Codex offered it, and scripts for its answers in code mode.
F = "host-records-codex-model.ts"
sub(
    F,
    'import { envoyCall } from "./host-records-envoy-call";\n',
    'import { codeModeItem, heldAnswer, isCodeMode, offeredTools } from "./host-records-codex-code-mode";\n'
    'import { envoyCall } from "./host-records-envoy-call";\n',
)
sub(
    F,
    "  latest: string;\n  whole: string;\n};\n",
    "  latest: string;\n  whole: string;\n"
    "  /** The tools that Codex offered, each as `type:name`. */\n  offered: string[];\n};\n",
)
sub(
    F,
    "      whole: JSON.stringify(input),\n    };\n",
    "      whole: JSON.stringify(input),\n"
    "      offered: [\n"
    "        ...offeredTools(body.tools),\n"
    "        ...input.flatMap((item) =>\n"
    '          item.type === "additional_tools" ? offeredTools(item.tools) : []\n'
    "        ),\n"
    "      ],\n"
    "    };\n",
)
sub(
    F,
    "    const item = this.item(body, input, latest, number);\n",
    "    const item = this.item(body, input, latest, number, seen.offered);\n",
)
sub(
    F,
    "      tool: item.name,\n    });\n"
    "    const hold = [...this.held].find(([marker]) => latest.includes(marker))?.[1];\n",
    "      tool: item.name,\n      callId: item.call_id,\n      offered: seen.offered,\n    });\n"
    "    const kept = heldAnswer(latest, input);\n"
    "    const hold = [...this.held].find(\n"
    "      ([marker]) => latest.includes(marker) || marker === kept\n"
    "    )?.[1];\n",
)
sub(
    F,
    "  private item(body: Json, input: Json[], latest: string, number: number): Json {\n",
    "  private item(\n    body: Json,\n    input: Json[],\n    latest: string,\n    number: number,\n"
    "    offered: string[]\n  ): Json {\n",
)
sub(
    F,
    "    const step = plan(latest);\n",
    "    const step = plan(latest);\n"
    "    if (isCodeMode())\n"
    "      return (\n"
    '        codeModeItem({ offered, latest, input, number }, step) ?? say("HOST-RECORDS-MODEL-ACK")\n'
    "      );\n",
)

# The host: the feature in config.toml. Without HOST_RECORDS_CODE_MODE=1 the file is what it was.
F = "host-records-codex-host.ts"
sub(
    F,
    'import type { CodexModel } from "./host-records-codex-model";\n',
    'import { codeModeConfig } from "./host-records-codex-code-mode";\n'
    'import type { CodexModel } from "./host-records-codex-model";\n',
)
sub(
    F,
    '        "screen_reader_detection_done = true",\n        "",\n',
    '        "screen_reader_detection_done = true",\n        ...codeModeConfig(),\n        "",\n',
)

# The schedules: a tool call's rows in either mode, a refusal where a script did not run, and the new cases.
F = "host-records-codex-scenarios.ts"
sub(
    F,
    'import { CodexModel } from "./host-records-codex-model";\n',
    'import { isAnsweredRow, isAskedRow, requireNoScriptFault } from "./host-records-codex-code-mode";\n'
    'import { codexCodeMode } from "./host-records-codex-code-mode-cases";\n'
    'import { CodexModel } from "./host-records-codex-model";\n',
)
sub(
    F,
    "          rows.some(\n"
    "            ({ row }) =>\n"
    '              row.payload?.type === "function_call" && row.payload.call_id === `call_${id}`\n'
    "          )\n",
    "          rows.some(({ row }) => isAskedRow(row, id))\n",
)
sub(
    F,
    "          rows.some(\n"
    "            ({ row }) =>\n"
    '              row.payload?.type === "function_call_output" && row.payload.call_id === `call_${tool}`\n'
    "          )\n",
    "          rows.some(({ row }) => isAnsweredRow(row, tool))\n",
)
sub(
    F,
    "          throw new Refusal(`No Codex implementation for ${schedule.case}/${schedule.name}`);\n"
    "      }\n"
    "    } catch (error) {\n"
    "      hasFailed = true;\n"
    "      throw error;\n",
    "          throw new Refusal(`No Codex implementation for ${schedule.case}/${schedule.name}`);\n"
    "      }\n"
    "      requireNoScriptFault();\n"
    "    } catch (error) {\n"
    "      hasFailed = true;\n"
    "      requireNoScriptFault(error);\n"
    "      throw error;\n",
)
NAMES = ("code-mode-first-output", "code-mode-turn-end", "code-mode-escape")
sub(
    F,
    '        case "handled/dropped-hook":\n',
    "".join('        case "handled/%s":\n' % name for name in NAMES)
    + "          await codexCodeMode(this, schedule.name, dir);\n          break;\n"
    + '        case "handled/dropped-hook":\n',
)
F = "host-records-codex-schedules.ts"
row = '  { host: "codex", case: "handled", name: "%s", placement: ["local"] },\n'
sub(F, row % "dropped-hook", row % "dropped-hook" + "".join(row % name for name in NAMES))
print("code mode wired: %d cases" % len(NAMES))
