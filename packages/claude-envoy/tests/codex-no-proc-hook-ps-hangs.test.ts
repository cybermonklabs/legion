import { describe, expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import {
  AFTER_READS_MS,
  hookDeadline,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { codexSessionRecordFile } from "../src/codex/codex-session-record"
import { shellWord } from "../src/send-arguments"
import { noProcFixture, UNANSWERED_PS } from "./codex-no-proc-fixture"

const { root, standInPs, runTimedPsHook } = noProcFixture()

describe("the SessionStart hook with no /proc and a ps that never answers", () => {
  test("gives ps only what leaves its later steps their time, skips the token command by name, and records nothing", async () => {
    for (const commandFits of [true, false]) {
      const session = `s-budget-${commandFits ? "fits" : "kept"}`
      const data = join(root, session)
      const marker = `${data}.token-ran`
      const config = `${data}.json`
      const hanging = standInPs(`ps-${session}`, `case "$2" in lstart=) ${UNANSWERED_PS} ;; esac`)
      writeFileSync(
        config,
        JSON.stringify({
          dispatch: {
            enabled: true,
            serverUrl: "http://127.0.0.1:9",
            token: `!: > ${shellWord(marker)}; exit 7`,
          },
        }),
      )
      const { exitCode, stdout, stderr } = await runTimedPsHook(
        {
          cwd: root,
          session_id: session,
          source: "startup",
          transcript_path: join(root, "t.jsonl"),
        },
        hanging,
        data,
        "lstart",
        {
          ENVOY_CONFIG_FILE: config,
          ...(commandFits ? { ENVOY_COMMAND_TIMEOUT_MS: "3500" } : {}),
        },
      )
      expect(exitCode).toBe(0)
      expect(existsSync(marker)).toBe(commandFits)
      if (commandFits) {
        expect(stdout).toContain("command exited with status 7")
        expect(stdout).not.toContain("too little of this hook's time was left to run a command")
      } else {
        expect(stdout).toContain(
          "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
        )
      }
      expect(stderr).toContain("(ps did not answer within 12500 ms)")
      expect(stderr).toContain("this session was not recorded")
      expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
      expect(readFileSync(`${hanging}.calls`, "utf8")).toBe(`-o lstart= -p ${process.pid}\n`)
    }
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
