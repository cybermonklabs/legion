import { expect, test } from "bun:test"
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { askSideQuestion } from "../src/codex/codex-cli"

test("a side question's own app server starts without Codex's request_user_input tool", async () => {
  const root = mkdtempSync(join(tmpdir(), "codex-side-question-args-"))
  try {
    const argsFile = join(root, "args")
    const codex = join(root, "codex")
    writeFileSync(codex, `#!/bin/sh\nprintf '%s\\n' "$@" > '${argsFile}'\nexit 3\n`)
    chmodSync(codex, 0o755)

    await expect(
      askSideQuestion(
        { executable: codex, codexHome: root, env: { PATH: process.env["PATH"] } },
        "thread-1",
        "which?",
        async () => join(root, "models.json"),
        5_000,
      ),
    ).rejects.toThrow("exited 3")

    expect(readFileSync(argsFile, "utf8").trim().split("\n")).toEqual([
      "-c",
      "tools.experimental_request_user_input.enabled=false",
      "-c",
      "features.send_message_to_user_async=false",
      "-c",
      `model_catalog_json=${JSON.stringify(join(root, "models.json"))}`,
      "app-server",
      "--disable",
      "plugins",
      "--disable",
      "hooks",
    ])
  } finally {
    rmSync(root, { recursive: true, force: true })
  }
})

test("a refused preflight starts no side-question app server", async () => {
  const root = mkdtempSync(join(tmpdir(), "codex-side-question-refused-"))
  try {
    const codex = join(root, "codex")
    writeFileSync(codex, "#!/bin/sh\nexit 9\n", { mode: 0o700 })
    await expect(
      askSideQuestion(
        { executable: codex, codexHome: root, env: { PATH: process.env["PATH"] } },
        "thread-1",
        "which?",
        async () => {
          throw new Error("managed configuration sets the catalog")
        },
      ),
    ).rejects.toThrow(/^managed configuration sets the catalog$/)
  } finally {
    rmSync(root, { recursive: true, force: true })
  }
})

test("a side fork whose own configuration became managed refuses before starting a turn", async () => {
  const root = mkdtempSync(join(tmpdir(), "codex-side-question-late-"))
  try {
    const codex = join(root, "codex")
    const methods = join(root, "methods")
    const managed = { tools: { experimental_request_user_input: { enabled: true } } }
    const config = {
      config: {
        features: { send_message_to_user_async: false },
        model_catalog_json: join(root, "models.json"),
      },
      origins: Object.fromEntries(
        [
          "tools.experimental_request_user_input.enabled",
          "features.send_message_to_user_async",
          "model_catalog_json",
        ].map((key) => [key, { name: { type: "sessionFlags" } }]),
      ),
      layers: [
        {
          name: { type: "sessionFlags" },
          config: {
            tools: { experimental_request_user_input: { enabled: false } },
            features: { send_message_to_user_async: false },
            model_catalog_json: join(root, "models.json"),
          },
        },
        { name: { type: "system" }, config: managed },
      ],
    }
    writeFileSync(
      codex,
      `#!${process.execPath}
import { appendFileSync } from "node:fs"
import { createInterface } from "node:readline"
const input = createInterface({ input: process.stdin })
for await (const line of input) {
  const { id, method } = JSON.parse(line)
  if (id === undefined) continue
  appendFileSync(${JSON.stringify(methods)}, method + "\\n")
  const result = {
    initialize: {},
    "thread/fork": { thread: { id: "side", cwd: ${JSON.stringify(root)} } },
    "config/read": ${JSON.stringify(config)},
    "configRequirements/read": { requirements: null },
    "turn/start": { turn: { id: "turn" } },
  }[method]
  console.log(JSON.stringify({ id, result }))
  if (method === "turn/start") {
    console.log(JSON.stringify({ method: "turn/completed", params: {
      threadId: "side", turn: { id: "turn", status: "completed" },
    } }))
  }
}
`,
      { mode: 0o700 },
    )
    await expect(
      askSideQuestion(
        { executable: codex, codexHome: root, env: { PATH: process.env["PATH"] } },
        "thread-1",
        "which?",
        async () => join(root, "models.json"),
        5_000,
      ),
    ).rejects.toThrow("Start Codex with `dispatch codex` to use Dispatch.")
    const observed = readFileSync(methods, "utf8").trim().split("\n")
    expect(observed.slice(0, 2)).toEqual(["initialize", "thread/fork"])
    expect(observed.slice(2).sort()).toEqual(["config/read", "configRequirements/read"])
  } finally {
    rmSync(root, { recursive: true, force: true })
  }
})
