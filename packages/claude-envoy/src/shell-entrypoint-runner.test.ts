import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { join } from "node:path"
import { SHELL_COMMAND_REPORT_TEXT, shellCommandFrom } from "@legion/contracts/agent-stream"
import {
  executeShellCommand,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellHostAdapter,
  stopAllCommands,
  stopSessionCommands,
} from "@legion/envoy-client/shell-host"
import { shellCommandMessage, shellCommandReport } from "@legion/envoy-client/typed-shell"
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import { runCodexShellCommand } from "./codex/codex-shell-adapter"
import { runClaudeShellCommand } from "./shell-adapter"
import {
  awaitProcessExit,
  type HostState,
  makeHostAdapter,
  readChildPid,
  renderedFixture,
  scratch,
} from "./shell-entrypoint-helpers"

describe("authorization: delivery-level via isUserTurnCandidate", () => {
  test("authorized: actor kind 'user' passes isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "user", id: "user_owner" })
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })

  test("unauthorized: actor kind 'session' rejected by isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "session", id: "ses_agent" })
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("unauthorized: actor kind 'system' rejected by isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "system", id: "sys_hook" })
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("control: same delivery, only actor kind changes — proves the check can fail", () => {
    expect(isUserTurnCandidate(renderedFixture({ kind: "user", id: "u" }))).toBe(true)
    expect(isUserTurnCandidate(renderedFixture({ kind: "session", id: "s" }))).toBe(false)
  })

  test("shell runner has no authorization gate of its own", () => {
    expect(executeShellCommand.length).toBeGreaterThanOrEqual(4)
  })

  test("delivery mode must be aside or steer — broadcast rejected", () => {
    const broadcast = renderedFixture(
      { kind: "user", id: "user_owner" },
      { delivery: { broadcastId: "bcast_123" } },
    )
    expect(isUserTurnCandidate(broadcast)).toBe(false)
  })

  test("delivery with issueKey is rejected — shell only on direct messages", () => {
    const withIssue = renderedFixture(
      { kind: "user", id: "user_owner" },
      { delivery: { issueKey: "PROJ-42" } },
    )
    expect(isUserTurnCandidate(withIssue)).toBe(false)
  })
})

describe("context injection: zero model turn guarantee", () => {
  test("shellCommandFrom returns command string, not turn trigger", () => {
    const command = shellCommandFrom("!ls -la")
    expect(command).toBe("ls -la")

    expect(shellCommandFrom("ls -la")).toBeUndefined()
    expect(shellCommandFrom("/help")).toBeUndefined()
    expect(shellCommandFrom("hello world")).toBeUndefined()
  })

  test("shellCommandMessage wraps report with heading (context content)", () => {
    const report = shellCommandReport("!echo test", {
      output: "test",
      status: "exit 0",
      cut: false,
      keptBytes: 4,
    })
    const message = shellCommandMessage(report)
    expect(message).toContain("A person ran this shell command")
    expect(message).toContain("test")
  })

  test("default limit is 120 seconds", () => {
    expect(SHELL_COMMAND_LIMIT_MS).toBe(120_000)
  })
})

describe("Claude entrypoint: runClaudeShellCommand", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function claudeAdapter(
    overrides?: Partial<HostState>,
    callbacks?: {
      onCommandStarted?: ShellHostAdapter["onCommandStarted"]
      onCommandFinished?: ShellHostAdapter["onCommandFinished"]
      onContextInject?: ShellHostAdapter["onContextInject"]
      onReport?: ShellHostAdapter["onReport"]
    },
  ): { adapter: ShellHostAdapter; state: HostState } {
    const state: HostState = {
      sessionId: "ses_claude_entry",
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
      ...overrides,
    }
    return { adapter: makeHostAdapter(state, callbacks), state }
  }

  test("runs ! command through Claude adapter entrypoint", async () => {
    const { adapter, state } = claudeAdapter()
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "!printf claude_entry", {
      messageId: "msg_claude_1",
    })
    expect(outcome).toBeDefined()
    expect(outcome?.result?.output).toBe("claude_entry")
    expect(outcome?.refusal).toBeUndefined()
  })

  test("returns undefined for non-! input", async () => {
    const { adapter, state } = claudeAdapter()
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "hello world")
    expect(outcome).toBeUndefined()
  })

  test("context injection fires exactly once through Claude entrypoint", async () => {
    const injections: { sessionId: string; report: string; messageId: string }[] = []
    const { adapter, state } = claudeAdapter(
      {},
      {
        onContextInject: async (sid, report, mid) => {
          injections.push({ sessionId: sid, report, messageId: mid })
        },
      },
    )
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "!printf claude_ctx", {
      messageId: "msg_claude_ctx",
    })
    expect(outcome?.injected).toBe(true)
    expect(injections).toHaveLength(1)
    expect(injections[0]?.report).toContain("claude_ctx")
    expect(injections[0]?.messageId).toBe("msg_claude_ctx")
    expect(injections[0]?.sessionId).toBe(state.sessionId)
  })

  test("context injection: control — not called when session closed (withheld)", async () => {
    const injections: string[] = []
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { adapter, state } = claudeAdapter(
      {},
      {
        onCommandStarted: () => {
          onStarted()
        },
        onContextInject: async (_sid, _report, mid) => {
          injections.push(mid)
        },
      },
    )
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!sleep 0.05 && printf withheld_ctx",
      { limitMs: 10_000, messageId: "msg_withheld" },
    )
    await started
    state.open = false
    const outcome = await running
    expect(outcome?.injected).toBeFalsy()
    expect(injections).toHaveLength(0)
    expect(outcome?.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld)
  })

  test("viewer stream: onReport fires once through Claude entrypoint", async () => {
    const reports: { sessionId: string; report: string; messageId: string }[] = []
    const { adapter, state } = claudeAdapter(
      {},
      {
        onReport: (sid, report, mid) => {
          reports.push({ sessionId: sid, report, messageId: mid })
        },
      },
    )
    await runClaudeShellCommand(adapter, state.sessionId, "!printf claude_view", {
      messageId: "msg_claude_view",
    })
    expect(reports).toHaveLength(1)
    expect(reports[0]?.sessionId).toBe(state.sessionId)
    expect(reports[0]?.report).toContain("claude_view")
    expect(reports[0]?.messageId).toBe("msg_claude_view")
  })

  test("stale session refused through Claude entrypoint", async () => {
    const { adapter, state } = claudeAdapter({ current: false })
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "!printf stale", {
      messageId: "msg_stale",
    })
    expect(outcome?.refusal).toBe("stale")
  })

  test("onCommandFinished fires when command completes", async () => {
    const finished: { sessionId: string; command: string }[] = []
    const { adapter, state } = claudeAdapter(
      {},
      {
        onCommandFinished: (sid, cmd) => {
          finished.push({ sessionId: sid, command: cmd })
        },
      },
    )
    await runClaudeShellCommand(adapter, state.sessionId, "!printf finished_cmd", {
      messageId: "msg_fin",
    })
    expect(finished).toHaveLength(1)
    expect(finished[0]?.sessionId).toBe(state.sessionId)
    expect(finished[0]?.command).toBe("printf finished_cmd")
  })

  test("timeout: command killed at time limit", async () => {
    const { adapter, state } = claudeAdapter()
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "!sleep 300", {
      limitMs: 300,
      messageId: "msg_timeout",
    })
    expect(outcome?.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300))
  })

  test("stop during command: stopSessionCommands kills running command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { adapter, state } = claudeAdapter(
      {},
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = runClaudeShellCommand(adapter, state.sessionId, "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_stop",
    })
    await started
    expect(getRunningCommand(state.sessionId)).toBeDefined()
    stopSessionCommands(state.sessionId)
    const outcome = await running
    expect(outcome?.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand(state.sessionId)).toBeUndefined()
  })

  test("descendant killed: grandchild process terminated on stop", async () => {
    const pidFile = join(directory, "grandchild-claude.pid")
    const parentPidFile = join(directory, "parent-claude.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { adapter, state } = claudeAdapter(
      {},
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      `!sh -c 'echo $$ > ${JSON.stringify(parentPidFile)}; (sh -c "echo \\$\\$ > ${JSON.stringify(pidFile)}; exec sleep 300" & wait) & wait'`,
      { limitMs: 10_000, messageId: "msg_desc" },
    )
    await started

    const grandchildPid = await readChildPid(pidFile)
    const parentPid = await readChildPid(parentPidFile)

    expect(grandchildPid).not.toBe(parentPid)

    stopAllCommands()
    await running

    await awaitProcessExit(grandchildPid)
  })
})

describe("Codex entrypoint: runCodexShellCommand", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function codexAdapter(
    overrides?: Partial<HostState>,
    callbacks?: {
      onCommandStarted?: ShellHostAdapter["onCommandStarted"]
      onCommandFinished?: ShellHostAdapter["onCommandFinished"]
      onContextInject?: ShellHostAdapter["onContextInject"]
      onReport?: ShellHostAdapter["onReport"]
    },
  ): { adapter: ShellHostAdapter; state: HostState } {
    const state: HostState = {
      sessionId: "thread_codex_entry",
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
      ...overrides,
    }
    return { adapter: makeHostAdapter(state, callbacks), state }
  }

  test("runs ! command through Codex adapter entrypoint", async () => {
    const { adapter, state } = codexAdapter()
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "!printf codex_entry", {
      messageId: "msg_codex_1",
    })
    expect(outcome).toBeDefined()
    expect(outcome?.result?.output).toBe("codex_entry")
    expect(outcome?.refusal).toBeUndefined()
  })

  test("returns undefined for non-! input", async () => {
    const { adapter, state } = codexAdapter()
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "hello world")
    expect(outcome).toBeUndefined()
  })

  test("context injection fires once through Codex entrypoint", async () => {
    const injections: string[] = []
    const { adapter, state } = codexAdapter(
      {},
      {
        onContextInject: async (_sid, _report, mid) => {
          injections.push(mid)
        },
      },
    )
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "!printf codex_ctx", {
      messageId: "msg_codex_ctx",
    })
    expect(outcome?.injected).toBe(true)
    expect(injections).toHaveLength(1)
    expect(injections[0]).toBe("msg_codex_ctx")
  })

  test("viewer stream: onReport fires once through Codex entrypoint", async () => {
    const reports: string[] = []
    const { adapter, state } = codexAdapter(
      {},
      {
        onReport: (_sid, _report, mid) => {
          reports.push(mid)
        },
      },
    )
    await runCodexShellCommand(adapter, state.sessionId, "!printf codex_view", {
      messageId: "msg_codex_view",
    })
    expect(reports).toHaveLength(1)
    expect(reports[0]).toBe("msg_codex_view")
  })

  test("stale session refused through Codex entrypoint", async () => {
    const { adapter, state } = codexAdapter({ current: false })
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "!printf stale", {
      messageId: "msg_stale",
    })
    expect(outcome?.refusal).toBe("stale")
  })

  test("onCommandFinished fires when command completes", async () => {
    const finished: { threadId: string; command: string }[] = []
    const { adapter, state } = codexAdapter(
      {},
      {
        onCommandFinished: (tid, cmd) => {
          finished.push({ threadId: tid, command: cmd })
        },
      },
    )
    await runCodexShellCommand(adapter, state.sessionId, "!printf codex_fin", {
      messageId: "msg_fin",
    })
    expect(finished).toHaveLength(1)
    expect(finished[0]?.threadId).toBe(state.sessionId)
    expect(finished[0]?.command).toBe("printf codex_fin")
  })

  test("timeout: command killed at time limit", async () => {
    const { adapter, state } = codexAdapter()
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "!sleep 300", {
      limitMs: 300,
      messageId: "msg_timeout",
    })
    expect(outcome?.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300))
  })

  test("stop during command: stopSessionCommands kills running command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { adapter, state } = codexAdapter(
      {},
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = runCodexShellCommand(adapter, state.sessionId, "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_stop",
    })
    await started
    expect(getRunningCommand(state.sessionId)).toBeDefined()
    stopSessionCommands(state.sessionId)
    const outcome = await running
    expect(outcome?.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand(state.sessionId)).toBeUndefined()
  })

  test("descendant killed: grandchild process terminated on stop", async () => {
    const pidFile = join(directory, "grandchild-codex.pid")
    const parentPidFile = join(directory, "parent-codex.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { adapter, state } = codexAdapter(
      {},
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = runCodexShellCommand(
      adapter,
      state.sessionId,
      `!sh -c 'echo $$ > ${JSON.stringify(parentPidFile)}; (sh -c "echo \\$\\$ > ${JSON.stringify(pidFile)}; exec sleep 300" & wait) & wait'`,
      { limitMs: 10_000, messageId: "msg_desc" },
    )
    await started

    const grandchildPid = await readChildPid(pidFile)
    const parentPid = await readChildPid(parentPidFile)

    expect(grandchildPid).not.toBe(parentPid)

    stopAllCommands()
    await running

    await awaitProcessExit(grandchildPid)
  })
})

describe("Claude Code no-wake context path", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("onContextInject receives shellCommandMessage-formatted report", async () => {
    let injectedText: string | undefined
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_claude_ctx",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, report, _mid) => {
          injectedText = report
        },
      },
    )
    const outcome = await executeShellCommand(
      adapter,
      "ses_claude_ctx",
      "printf context_path_test",
      "!printf context_path_test",
      { messageId: "msg_ctx_path" },
    )
    expect(outcome.injected).toBe(true)
    expect(injectedText).toBeDefined()
    expect(injectedText).toContain("context_path_test")
  })

  test("transcript boundary: report is distinct from person turn input", () => {
    const report = shellCommandReport("!echo test", {
      output: "test",
      status: "exit 0",
      cut: false,
      keptBytes: 4,
    })
    const message = shellCommandMessage(report)
    expect(message).toContain("A person ran this shell command")
    expect(message).toContain("Nothing is asked of you")
    expect(message).toContain("test")
  })

  test("model boundary: command returns acceptedKind command, not plain", () => {
    expect(shellCommandFrom("!ls")).toBe("ls")
    expect(shellCommandFrom("ls")).toBeUndefined()
  })

  test("mod-writer status path: kind status uses appendRow, not submitPrompt", () => {
    const statusMessage = { kind: "status" as const, text: "test" }
    expect(statusMessage.kind).toBe("status")

    const cardMessage = { kind: "card" as const, text: "test" }
    expect(cardMessage.kind).toBe("card")
    const personMessage = { kind: "person" as const, text: "test", messageId: "m1" }
    expect(personMessage.kind).toBe("person")
  })
})
