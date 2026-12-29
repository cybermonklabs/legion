import { beforeAll, describe, expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, standInPs, runCodexHook } = noProcFixture()

const hanging = join(root, "ps-hangs")

beforeAll(() => {
  standInPs("ps-hangs", "exec sleep 60")
})

describe("the SessionStart hook's Dispatch error with no /proc and a ps that never answers", () => {
  test("adds the command budget's note to no Dispatch error but a command it did not run", async () => {
    const data = join(root, "note-not-command")
    const config = join(root, "envoy-blank-token.json")
    writeFileSync(
      config,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: "http://127.0.0.1:9", token: "a b" },
      }),
    )
    const { exitCode, stdout } = await runCodexHook(
      "session-start",
      {
        cwd: root,
        session_id: "s-note",
        source: "startup",
        transcript_path: join(root, "t.jsonl"),
      },
      hanging,
      data,
      { ENVOY_CONFIG_FILE: config },
    )
    expect(exitCode).toBe(0)
    expect(stdout).toContain("Dispatch authored-ask summary unavailable: ")
    expect(stdout).not.toContain("too little of this hook's time was left to run a command")
  })
})
