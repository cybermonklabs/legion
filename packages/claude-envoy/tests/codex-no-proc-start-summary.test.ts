import { describe, expect, test } from "bun:test"
import { existsSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { COMMAND_TIMEOUT_MS } from "@legion/envoy-client/envoy-config"
import { settled } from "@legion/test-fixtures/wait"
import {
  hookDeadline,
  OPEN_ASKS_TIMEOUT_MS,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { shellWord } from "../src/send-arguments"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, hanging, own, runCodexHook } = noProcFixture()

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

describe("the SessionStart hook with no /proc and a config read slower than the hook's margin", () => {
  test("starts no token command once the read has left less than the command's bound and the asks read, and names the budget", async () => {
    const data = join(root, "slow-config-read")
    const marker = join(root, "slow-read-token-command-ran")
    const fifo = join(root, "envoy-slow-read.json")
    expect(Bun.spawnSync(["mkfifo", fifo]).exitCode).toBe(0)
    const config = JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "http://127.0.0.1:9",
        token: `!touch ${shellWord(marker)}; printf token`,
      },
    })
    const commandAndAsksMs = COMMAND_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
    const readMs = hookDeadline(SESSION_START_HOOK_TIMEOUT_MS) - commandAndAsksMs + 2_000
    const writer = Bun.spawn([
      "sh",
      "-c",
      'sleep "$1" && printf %s "$2" > "$3"',
      "sh",
      String(readMs / 1_000),
      config,
      fifo,
    ])
    try {
      const { exitCode, stdout } = await runCodexHook(
        "session-start",
        {
          cwd: root,
          session_id: "s-slow-read",
          source: "startup",
          transcript_path: join(root, "t.jsonl"),
        },
        own,
        data,
        { ENVOY_CONFIG_FILE: fifo },
      )
      expect(exitCode).toBe(0)
      expect(existsSync(marker)).toBe(false)
      expect(stdout).toContain(
        "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
      )
    } finally {
      writer.kill("SIGKILL")
      await settled("the config writer's exit", writer.exited)
    }
  })
})
