import { beforeAll, describe, expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  AFTER_READS_MS,
  hookDeadline,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { codexSessionRecordFile } from "../src/codex/codex-session-record"
import { shellWord } from "../src/send-arguments"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, standInPs, runCodexHook } = noProcFixture()

const hookHanging = join(root, "ps-hangs-hook")

beforeAll(() => {
  standInPs("ps-hangs-hook", "exec sleep 60")
})

describe("the SessionStart hook with no /proc and a ps that never answers", () => {
  test("gives ps only what leaves its later steps their time, skips the token command by name, and records nothing", async () => {
    const data = join(root, "hook-data")
    const marker = join(root, "token-command-ran")
    const config = join(root, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: "http://127.0.0.1:9",
          token: `!touch ${shellWord(marker)}; sleep 30; printf token`,
        },
      }),
    )
    const { exitCode, stdout, stderr } = await runCodexHook(
      "session-start",
      {
        cwd: root,
        session_id: "s-budget",
        source: "startup",
        transcript_path: join(root, "t.jsonl"),
      },
      hookHanging,
      data,
      { ENVOY_CONFIG_FILE: config },
    )
    expect(exitCode).toBe(0)
    const waited = /\((ps did not answer within (\d+) ms|no time was left to run ps)\)/.exec(stderr)
    expect(waited).not.toBeNull()
    expect(Number(waited?.[2] ?? 0)).toBeLessThanOrEqual(
      hookDeadline(SESSION_START_HOOK_TIMEOUT_MS) - AFTER_READS_MS,
    )
    expect(stderr).toContain("this session was not recorded")
    expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
    expect(stdout).toContain(
      "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
    )
    expect(existsSync(marker)).toBe(false)
    const calls = existsSync(`${hookHanging}.calls`)
      ? readFileSync(`${hookHanging}.calls`, "utf8").trim().split("\n").length
      : 0
    expect(calls).toBeLessThanOrEqual(1)
  })
})
