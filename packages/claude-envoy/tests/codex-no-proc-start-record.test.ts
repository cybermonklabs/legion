import { describe, expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  AFTER_READS_MS,
  hookDeadline,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { codexServersDirectory, registerServer } from "../src/codex/codex-owner"
import { codexSessionRecordFile, sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { shellWord } from "../src/send-arguments"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, answering, hookHanging, startOnly, runCodexHook } = noProcFixture()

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

describe("the SessionStart hook with no /proc and a ps that answers the start but never the arguments", () => {
  test("records nothing and says why", async () => {
    const data = join(root, "args-unread-start")
    const session = "s-args-unread-start"
    const { exitCode, stderr } = await runCodexHook(
      "session-start",
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      startOnly,
      data,
    )
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(
      /envoy: this session was not recorded, because the arguments of codex process \d+ cannot be read \(ps did not answer within \d+ ms\); it gets no Envoy messages/,
    )
    expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(false)
  })
})

describe("the SessionStart hook with no /proc in a shared app server", () => {
  test("takes no owner whose pid answers but whose recorded start is not the one ps gives, and starts the standby", async () => {
    const data = join(root, "owner-pid-reused")
    const session = "s-owner-pid-reused"
    const servers = codexServersDirectory(data, process.pid)
    await registerServer(servers, process.pid, "ps:Fri Nov 20 21:00:00 2026")
    const { exitCode, stderr } = await runCodexHook(
      "session-start",
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      answering,
      data,
    )
    expect(exitCode).toBe(0)
    expect(stderr).not.toContain("was not recorded")
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(true)
    expect(existsSync(codexStandbyLogFile(servers))).toBe(true)
  })
})
