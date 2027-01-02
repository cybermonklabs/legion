import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { SHELL_COMMAND_REPORT_TEXT } from "@legion/contracts/agent-stream"
import { codexCardNotifier, createCodexShellHostAdapter } from "./codex/codex-server"
import type { CodexShellState } from "./codex/codex-shell-adapter"
import { createClaudeShellAdapter } from "./shell-adapter"
import { executeShellCommand, scratch, stopAllCommands } from "./shell-entrypoint-helpers"

describe("a shutdown while a shell command runs", () => {
  const SESSION = "ses_gated_shell"
  const MESSAGE_ID = "88888888-8888-4888-8888-888888888888"
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("Claude Code reports the output withheld when shutdown begins during a command", async () => {
    let stopping = false
    let injected = false
    const adapter = createClaudeShellAdapter(
      {
        sessionId: () => SESSION,
        isShuttingDown: () => stopping,
        isCurrent: () => !stopping,
        workingDirectory: () => directory,
      },
      {
        onCommandStarted: () => {
          stopping = true
        },
        onContextInject: async () => {
          injected = true
        },
      },
      () => process.env,
    )
    const result = await executeShellCommand(
      adapter,
      SESSION,
      "printf visible",
      "!printf visible",
      {
        messageId: MESSAGE_ID,
      },
    )
    expect(result.started).toBe(true)
    expect(result.report).toContain("visible")
    expect(result.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld)
    expect(await result.contextDelivered).toBe(false)
    expect(injected).toBe(false)
  })
})

describe("post-inject thread mismatch: failed delivery when thread changes during delivery", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("thread change during notification delivery sets failed delivery", async () => {
    let currentThread = "thread_inject_a"
    const notifications: string[] = []
    const state: CodexShellState = {
      threadId: () => currentThread,
      isShuttingDown: () => false,
      isThreadOpen: (id) => id === currentThread,
      isThreadCurrent: (id) => id === currentThread,
      workingDirectory: () => directory,
    }
    const notifier = codexCardNotifier(async (item) => {
      notifications.push(item.content)
      currentThread = "thread_inject_b"
    })
    const adapter = createCodexShellHostAdapter(state, notifier, () => process.env)

    const outcome = await executeShellCommand(
      adapter,
      "thread_inject_a",
      "printf inject_check",
      "!printf inject_check",
      { limitMs: 10_000, messageId: "mid_inject_check" },
    )
    expect(outcome.started).toBe(true)
    expect(notifications.length).toBe(1)
    expect(notifications[0]).toContain("inject_check")
    expect(await outcome.contextDelivered).toBe(false)
    expect(outcome.report).not.toContain(SHELL_COMMAND_REPORT_TEXT.withheld)
  })
})
