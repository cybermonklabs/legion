import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { SHELL_COMMAND_REPORT_TEXT } from "@legion/contracts/agent-stream"
import { renderInbound } from "@legion/envoy-client/delivery"
import { createCommandScope } from "@legion/envoy-client/shell-host"
import { personSendFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import { codexCardNotifier, createCodexShellHostAdapter } from "./codex/codex-server"
import type { CodexShellState } from "./codex/codex-shell-adapter"
import { createChannelRouter } from "./envoy-channel-server"
import { modSession } from "./mod-session"
import { type ClaudeShellState, createClaudeShellAdapter } from "./shell-adapter"
import {
  executeShellCommand,
  scratch,
  stopAllCommands,
  testCommands,
} from "./shell-entrypoint-helpers"
import { userTurnState, userTurnStateFile } from "./user-turn-state"

describe("shutdown gated reply: answersPosted waits for shell reply cycle", () => {
  const SESSION = "ses_gated_shell"
  const DIRECT = `notifications.agent.${SESSION}`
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

  test("answersPosted does not resolve before shell reply is registered", async () => {
    const scope = createCommandScope(testCommands)
    const st: ClaudeShellState = {
      sessionId: () => SESSION,
      isShuttingDown: () => false,
      isCurrent: () => true,
      workingDirectory: () => directory,
    }
    const adapter = createClaudeShellAdapter(st, undefined, () => process.env)
    const link = {
      connected: () => true,
      request: async () => ({ text: "" }) as never,
    }
    const session = modSession({ link, warn: () => undefined })
    const stateFile = userTurnStateFile(directory, SESSION)
    const state = userTurnState(stateFile, { handled: [], commands: [], rows: [] })
    const replies: Array<{ body?: string; command_outcome?: string }> = []
    const { promise: replyStarted, resolve: startReply } = Promise.withResolvers<void>()
    const { promise: replyGate, resolve: releaseReply } = Promise.withResolvers<void>()
    const router = createChannelRouter(scope, adapter, {
      ...NO_TRANSCRIPT,
      taken: async () => undefined,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => ({
            message_id: MESSAGE_ID,
            body: "!sh -c 'printf gated_output'",
            delivery: "steer",
          }),
        }) as never,
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: async (_delivery, result) => {
        startReply()
        await replyGate
        replies.push(result)
      },
      session,
      sessionId: () => SESSION,
      state,
      warn: () => undefined,
    })

    const raw = personSendFrame({
      session: SESSION,
      eventId: "evt-gated",
      messageId: MESSAGE_ID,
      body: "!sh -c 'printf gated_output'",
    })
    const rendered = renderInbound(raw, SESSION, DIRECT)
    const prepared = await router.prepare(
      rendered,
      () => undefined,
      () => undefined,
    )
    expect(prepared).toBeDefined()
    expect(prepared?.acceptedKind).toBe("command")
    prepared?.handoff()

    let answersSettled = false
    const answersWait = router.answersPosted().then(() => {
      answersSettled = true
    })

    await replyStarted
    expect(scope.getRunning(SESSION)).toBeUndefined()
    expect(answersSettled).toBe(false)

    releaseReply()
    await answersWait
    expect(answersSettled).toBe(true)
    expect(replies.length).toBe(1)
    expect(replies[0]?.body).toContain("gated_output")
    expect(replies[0]?.command_outcome).toBe("ran")

    await router.idle()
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
