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
        5_000,
      ),
    ).rejects.toThrow("exited 3")

    expect(readFileSync(argsFile, "utf8").trim().split("\n")).toEqual([
      "-c",
      "tools.experimental_request_user_input.enabled=false",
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
