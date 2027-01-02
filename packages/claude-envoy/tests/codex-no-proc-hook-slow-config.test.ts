import { beforeAll, describe, expect, test } from "bun:test"
import assert from "node:assert/strict"
import { closeSync, constants, existsSync, fstatSync, openSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { COMMAND_TIMEOUT_MS } from "@legion/envoy-client/envoy-config"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { shellQuote as shellWord } from "@legion/envoy-client/shell-quote"
import { until } from "@legion/test-fixtures/wait"
import {
  hookDeadline,
  OPEN_ASKS_TIMEOUT_MS,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, standInPs, runCodexHook } = noProcFixture()

const own = join(root, "ps-own")

beforeAll(() => {
  standInPs(
    "ps-own",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex" ;; esac',
  )
})

describe("the SessionStart hook with no /proc and a config read slower than the hook's margin", () => {
  test("starts no token command once the read has left less than the command's bound and the asks read, and names the budget", async () => {
    const data = join(root, "slow-config-read")
    const marker = join(root, "slow-read-token-command-ran")
    const fifo = join(root, "envoy-slow-read.json")
    const readerOpened = join(root, "config-reader-opened")
    expect(Bun.spawnSync(["mkfifo", fifo]).exitCode).toBe(0)
    const config = JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "http://127.0.0.1:9",
        token: `!touch ${shellWord(marker)}; printf token`,
      },
    })
    const commandAndAsksMs = COMMAND_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
    const readMs = hookDeadline(SESSION_START_HOOK_TIMEOUT_MS) - commandAndAsksMs + 1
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
      {
        preload: `
import { existsSync } from "node:fs"
Object.defineProperty(performance, "now", {
  value: () => existsSync(${JSON.stringify(readerOpened)}) ? ${readMs} : 0,
})
`,
        async whileRunning(hook) {
          const writer = await until("the hook to open the config FIFO for reading", () => {
            if (hook.exitCode !== null || hook.signalCode !== null) return "hook exited"
            try {
              return openSync(fifo, constants.O_WRONLY | constants.O_NONBLOCK)
            } catch (error) {
              if (hasErrnoCode(error, "ENXIO")) return false
              throw error
            }
          })
          assert(typeof writer === "number", "the hook exited before opening the config FIFO")
          try {
            // The writer could only open after the real reader opened. Cross the command
            // cutoff before the reader can receive any of the JSON, not before it starts.
            writeFileSync(readerOpened, "")
            writeFileSync(writer, config)
          } finally {
            closeSync(writer)
            assert.throws(
              () => fstatSync(writer),
              { code: "EBADF" },
              "the config FIFO writer is closed",
            )
          }
        },
      },
    )
    expect(exitCode).toBe(0)
    expect(existsSync(marker)).toBe(false)
    expect(stdout).toContain(
      "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
    )
  })
})
