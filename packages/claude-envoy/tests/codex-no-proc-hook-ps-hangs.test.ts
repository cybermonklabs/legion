import { beforeAll, describe, expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { shellQuote as shellWord } from "@legion/envoy-client/shell-quote"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import {
  AFTER_READS_MS,
  hookDeadline,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { codexSessionRecordFile } from "../src/codex/codex-session-record"
import { noProcFixture, UNANSWERED_PS } from "./codex-no-proc-fixture"

const { root, standInPs, runTimedPsHook } = noProcFixture()

const hookHanging = join(root, "ps-hangs-hook")

beforeAll(() => {
  standInPs("ps-hangs-hook", `case "$2" in lstart=) ${UNANSWERED_PS} ;; esac`)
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
    const { exitCode, stdout, stderr } = await runTimedPsHook(
      {
        cwd: root,
        session_id: "s-budget",
        source: "startup",
        transcript_path: join(root, "t.jsonl"),
      },
      hookHanging,
      data,
      "lstart",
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

test("the bundled SessionStart hook keeps its production deadline and initial process-read budget", () => {
  const sessionStart = codexHooks.hooks.SessionStart.flatMap(({ hooks }) => hooks).filter((hook) =>
    hook.command.endsWith('codex-hook.js" session-start'),
  )
  expect(sessionStart.map(({ timeout }) => timeout)).toEqual([20])
  expect(SESSION_START_HOOK_TIMEOUT_MS).toBe(20_000)
  const deadline = hookDeadline(SESSION_START_HOOK_TIMEOUT_MS)
  expect(deadline).toBe(19_000)
  expect(deadline - AFTER_READS_MS).toBe(12_500)
})
