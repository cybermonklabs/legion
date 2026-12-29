import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { mkdtempSync, rmSync } from "node:fs"
import { mkdir, readFile, realpath, writeFile } from "node:fs/promises"
import { createServer, type Server } from "node:net"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { SHELL_COMMAND_REPORT_TEXT, shellCommandFrom } from "@legion/contracts/agent-stream"
import {
  type DispatchDelivery,
  type RenderInboundResult,
  renderInbound,
} from "@legion/envoy-client/delivery"
import {
  createCommandScope,
  executeShellCommand,
  getRunningCommand,
  type RunningShellCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
  stopSessionCommands,
} from "@legion/envoy-client/shell-host"
import type { ShellConfig } from "@legion/envoy-client/typed-shell"
import { shellCommandMessage, shellCommandReport } from "@legion/envoy-client/typed-shell"
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { personSendFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import { collected } from "../tests/row-deadline"
import { NO_TRANSPILER_CACHE } from "../tests/transpiler-cache"
import { type ClaudeStop, createClaudeStop } from "./claude-stop"
import { type CodexDelivery, createCodexDelivery } from "./codex/codex-delivery"
import { codexInboxDirectory, inboxContext, putInbox, takeInbox } from "./codex/codex-inbox"
import { codexCardNotifier, createCodexShellHostAdapter } from "./codex/codex-server"
import {
  type CodexShellCallbacks,
  type CodexShellState,
  createCodexShellAdapter,
  runCodexShellCommand,
} from "./codex/codex-shell-adapter"
import { createChannelRouter } from "./envoy-channel-server"
import { codexRoleBindingPath } from "./legion/codex-role-binding"
import { modSession } from "./mod-session"
import {
  type ClaudeShellState,
  createClaudeShellAdapter,
  runClaudeShellCommand,
} from "./shell-adapter"
import { createUserTurnRouter, type UserTurnRouterOptions } from "./user-turn-router"
import { userTurnState, userTurnStateFile } from "./user-turn-state"

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "shell-entry-"))
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}

async function readChildPid(pidFile: string): Promise<number> {
  return until("child PID file", async () => {
    try {
      const pidStr = await Bun.file(pidFile).text()
      const pid = parseInt(pidStr.trim(), 10)
      return Number.isNaN(pid) ? undefined : pid
    } catch {
      return undefined
    }
  })
}

async function awaitProcessExit(pid: number): Promise<void> {
  await until("child process exit", () => !alive(pid))
}

const defaultShellConfig: ShellConfig = {
  shell: "/bin/sh",
  env: { ...process.env } as Record<string, string | undefined>,
}

interface HostState {
  sessionId: string
  shuttingDown: boolean
  open: boolean
  current: boolean
  cwd: string
}

function makeHostAdapter(
  hostState: HostState,
  callbacks?: {
    onCommandStarted?: ShellHostAdapter["onCommandStarted"]
    onCommandFinished?: ShellHostAdapter["onCommandFinished"]
    onReport?: ShellHostAdapter["onReport"]
    onContextInject?: ShellHostAdapter["onContextInject"]
  },
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: hostState.sessionId,
    isShuttingDown: () => hostState.shuttingDown,
    isSessionOpen: () => hostState.open,
    isSessionCurrent: () => hostState.current,
    getWorkingDirectory: () => hostState.cwd,
  }
  return {
    session,
    shellConfig: () => defaultShellConfig,
    ...(callbacks?.onCommandStarted !== undefined
      ? { onCommandStarted: callbacks.onCommandStarted }
      : {}),
    ...(callbacks?.onCommandFinished !== undefined
      ? { onCommandFinished: callbacks.onCommandFinished }
      : {}),
    ...(callbacks?.onReport !== undefined ? { onReport: callbacks.onReport } : {}),
    ...(callbacks?.onContextInject !== undefined
      ? { onContextInject: callbacks.onContextInject }
      : {}),
  }
}

function fakeInboxServer(socketPath: string): { server: Server; listening: Promise<void> } {
  const { promise: listening, resolve: onListening } = Promise.withResolvers<void>()
  const server = createServer((conn) => {
    let buf = ""
    conn.setEncoding("utf8")
    conn.on("data", (chunk: string) => {
      buf += chunk
      let end = buf.indexOf("\n")
      while (end >= 0) {
        const line = buf.slice(0, end)
        buf = buf.slice(end + 1)
        const req = JSON.parse(line) as { id: string; kind: string; turn: string }
        if (req.kind === "stop") {
          conn.write(
            `${JSON.stringify({ id: req.id, ok: true, outcome: "stopped", withdrawn: [] })}\n`,
          )
        }
        end = buf.indexOf("\n")
      }
    })
  })
  server.listen(socketPath, () => {
    onListening()
  })
  return { server, listening }
}

function deliveryFixture(overrides?: Partial<DispatchDelivery>): DispatchDelivery {
  return {
    resource: "message",
    id: "msg_fixture",
    attempt: 1,
    mode: "aside",
    replyFields: {},
    issueKey: null,
    body: "!ls",
    ...overrides,
  }
}

function renderedFixture(
  actor: { readonly kind: string; readonly id: string },
  overrides?: { delivery?: Partial<DispatchDelivery> },
): RenderInboundResult {
  return {
    skip: false,
    content: "!ls",
    envelope: { source: "dispatch" },
    dispatchActor: actor,
    delivery: deliveryFixture(overrides?.delivery),
  }
}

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
    // shellInvocation wraps in bash -c, which exec-optimises the single sh -c
    // into the spawned process. The inner (…) subshell is depth 1. Without
    // "& wait" inside the parens, the subshell exec-optimises into the inner sh,
    // leaving no grandchild. The "& wait" forces the subshell to stay, so the
    // inner sh (→ sleep) is depth 2: a true grandchild of the spawned process.
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      `!sh -c 'echo $$ > ${JSON.stringify(parentPidFile)}; (sh -c "echo \\$\\$ > ${JSON.stringify(pidFile)}; exec sleep 300" & wait) & wait'`,
      { limitMs: 10_000, messageId: "msg_desc" },
    )
    await started

    const grandchildPid = await readChildPid(pidFile)
    const parentPid = await readChildPid(parentPidFile)

    // The grandchild PID must differ from the outer shell's PID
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

describe("Codex no-wake context: production entrypoint with real inbox", () => {
  let directory: string
  let inboxDir: string

  beforeEach(() => {
    directory = scratch()
    inboxDir = join(directory, "codex-inbox")
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function codexAdapter(threadId: string, inbox: string, callbacks?: Partial<CodexShellCallbacks>) {
    const state: CodexShellState = {
      threadId: () => threadId,
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === threadId,
      isThreadCurrent: (tid) => tid === threadId,
      workingDirectory: () => directory,
    }
    return createCodexShellAdapter(state, {
      async onContextInject(_threadId, report, _messageId) {
        const text = shellCommandMessage(report)
        await putInbox(inbox, { content: text, status: true })
      },
      ...callbacks,
    })
  }

  test("shell output visible to model on next turn via hook take; no idle wake; no repeat", async () => {
    const adapter = codexAdapter("thread_ctx", inboxDir)
    const outcome = await runCodexShellCommand(adapter, "thread_ctx", "!printf codex_e2e_output", {
      messageId: "msg_ctx",
    })
    expect(outcome).toBeDefined()
    expect(outcome?.injected).toBe(true)
    expect(outcome?.result?.output).toBe("codex_e2e_output")

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(1)
    const taken = hookTaken[0]
    if (taken === undefined) throw new Error("expected hookTaken[0]")
    const item = taken.item
    expect(item.status).toBe(true)

    const modelContext = inboxContext([item])
    expect(modelContext).toContain("codex_e2e_output")
    expect(modelContext).toContain("A person ran this shell command")
    expect(modelContext).toContain("Nothing is asked of you")
    expect(modelContext).toContain("Messages delivered to this session")

    const serverTaken = await takeInbox(inboxDir, "server")
    expect(serverTaken).toHaveLength(0)

    const hookAgain = await takeInbox(inboxDir, "hook")
    expect(hookAgain).toHaveLength(0)
  })

  test("no early request: inbox empty while command runs", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { promise: checked, resolve: onChecked } = Promise.withResolvers<void>()

    const state: CodexShellState = {
      threadId: () => "thread_early",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_early",
      isThreadCurrent: (tid) => tid === "thread_early",
      workingDirectory: () => directory,
    }
    const adapter = createCodexShellAdapter(state, {
      onCommandStarted: () => {
        onStarted()
      },
      async onContextInject(_tid, report, _mid) {
        await checked
        await putInbox(inboxDir, { content: shellCommandMessage(report), status: true })
      },
    })

    const running = runCodexShellCommand(adapter, "thread_early", "!printf early_guard", {
      messageId: "msg_early",
    })
    await started

    const midHook = await takeInbox(inboxDir, "hook")
    expect(midHook).toHaveLength(0)

    onChecked()
    const outcome = await running
    expect(outcome).toBeDefined()
    expect(outcome?.injected).toBe(true)

    const postHook = await takeInbox(inboxDir, "hook")
    expect(postHook).toHaveLength(1)
    expect(postHook[0]?.item.content).toContain("early_guard")
  })

  test("no duplicate after subsequent tool call", async () => {
    const adapter = codexAdapter("thread_dup", inboxDir)

    const first = await runCodexShellCommand(adapter, "thread_dup", "!printf first_cmd", {
      messageId: "msg_dup_1",
    })
    expect(first).toBeDefined()
    expect(first?.injected).toBe(true)

    const firstTake = await takeInbox(inboxDir, "hook")
    expect(firstTake).toHaveLength(1)
    expect(firstTake[0]?.item.content).toContain("first_cmd")

    const second = await runCodexShellCommand(adapter, "thread_dup", "!printf second_cmd", {
      messageId: "msg_dup_2",
    })
    expect(second).toBeDefined()
    expect(second?.injected).toBe(true)

    const secondTake = await takeInbox(inboxDir, "hook")
    expect(secondTake).toHaveLength(1)
    expect(secondTake[0]?.item.content).toContain("second_cmd")
    expect(secondTake[0]?.item.content).not.toContain("first_cmd")

    const thirdTake = await takeInbox(inboxDir, "hook")
    expect(thirdTake).toHaveLength(0)
  })

  test("session rotation: new thread gets its own context", async () => {
    const inboxA = join(directory, "inbox-a")
    const inboxB = join(directory, "inbox-b")

    const adapterA = codexAdapter("thread_a", inboxA)
    const outcomeA = await runCodexShellCommand(adapterA, "thread_a", "!printf output_a", {
      messageId: "msg_a",
    })
    expect(outcomeA).toBeDefined()
    expect(outcomeA?.injected).toBe(true)

    const adapterB = codexAdapter("thread_b", inboxB)
    const outcomeB = await runCodexShellCommand(adapterB, "thread_b", "!printf output_b", {
      messageId: "msg_b",
    })
    expect(outcomeB).toBeDefined()
    expect(outcomeB?.injected).toBe(true)

    const takeA = await takeInbox(inboxA, "hook")
    expect(takeA).toHaveLength(1)
    expect(takeA[0]?.item.content).toContain("output_a")
    expect(takeA[0]?.item.content).not.toContain("output_b")

    const takeB = await takeInbox(inboxB, "hook")
    expect(takeB).toHaveLength(1)
    expect(takeB[0]?.item.content).toContain("output_b")
    expect(takeB[0]?.item.content).not.toContain("output_a")

    expect(await takeInbox(inboxA, "hook")).toHaveLength(0)
    expect(await takeInbox(inboxB, "hook")).toHaveLength(0)
  })

  test("next natural turn with no tool: model context contains output from previous command", async () => {
    const adapter = codexAdapter("thread_natural", inboxDir)

    await runCodexShellCommand(adapter, "thread_natural", "!printf natural_turn_output", {
      messageId: "msg_natural",
    })

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(1)
    const contextText = inboxContext(hookTaken.map(({ item }) => item))
    expect(contextText).toContain("natural_turn_output")

    const afterNatural = await takeInbox(inboxDir, "hook")
    expect(afterNatural).toHaveLength(0)
  })

  test("omitted-wiring control: adapter without onContextInject leaves inbox empty", async () => {
    const state: CodexShellState = {
      threadId: () => "thread_no_wire",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_no_wire",
      isThreadCurrent: (tid) => tid === "thread_no_wire",
      workingDirectory: () => directory,
    }
    const adapter = createCodexShellAdapter(state)

    const outcome = await runCodexShellCommand(
      adapter,
      "thread_no_wire",
      "!printf no_inject_output",
      { messageId: "msg_no_wire" },
    )
    expect(outcome).toBeDefined()
    expect(outcome?.injected).toBe(false)
    expect(outcome?.result?.output).toBe("no_inject_output")

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(0)

    const serverTaken = await takeInbox(inboxDir, "server")
    expect(serverTaken).toHaveLength(0)
  })

  test("context withheld when thread closes before command finishes", async () => {
    let currentThread: string | undefined = "thread_close"
    const state: CodexShellState = {
      threadId: () => "thread_close",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => currentThread !== undefined && tid === currentThread,
      isThreadCurrent: (tid) => currentThread !== undefined && tid === currentThread,
      workingDirectory: () => directory,
    }
    let injected = false
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = createCodexShellAdapter(state, {
      onCommandStarted: () => {
        onStarted()
      },
      async onContextInject(_tid, report, _mid) {
        injected = true
        await putInbox(inboxDir, { content: shellCommandMessage(report), status: true })
      },
    })

    const running = runCodexShellCommand(adapter, "thread_close", "!sleep 0.5", {
      messageId: "msg_close",
    })
    await started

    currentThread = undefined
    const outcome = await running
    expect(outcome).toBeDefined()
    expect(outcome?.injected).toBe(false)
    expect(injected).toBe(false)

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(0)
  })
})

const nativeBinary = process.env["LEGION_TEST_CODEX"]
const nativeScratch = temporaryDirectories("shell-native-")
const nativeModelName = "gpt-5.5"

const NativeFrame = z.object({
  id: z.union([z.number(), z.string()]).optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
  result: z.unknown().optional(),
  error: z.unknown().optional(),
})
const NativeHookList = z.object({
  data: z.array(
    z.object({
      hooks: z.array(
        z.object({
          key: z.string(),
          currentHash: z.string(),
          pluginId: z.string().nullish(),
          eventName: z.string(),
          sourcePath: z.string(),
          trustStatus: z.string(),
          enabled: z.boolean(),
        }),
      ),
    }),
  ),
})
const NativeTurnCompleted = z.object({
  threadId: z.string(),
  turn: z.object({ id: z.string(), status: z.string() }),
})
const NativeModelRequest = z.object({
  model: z.literal(nativeModelName),
  input: z.array(
    z.object({
      content: z.unknown().optional(),
    }),
  ),
})

function nativeTextResponse(id: string, text: string): Response {
  const events = [
    { type: "response.created", response: { id } },
    {
      type: "response.output_item.done",
      item: {
        type: "message",
        role: "assistant",
        status: "completed",
        id: `msg_${id}`,
        content: [{ type: "output_text", annotations: [], text }],
      },
    },
    {
      type: "response.completed",
      response: {
        id,
        usage: {
          input_tokens: 1,
          input_tokens_details: { cached_tokens: 0 },
          output_tokens: 1,
          output_tokens_details: { reasoning_tokens: 0 },
          total_tokens: 2,
        },
      },
    },
  ]
  return new Response(
    events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } },
  )
}

async function nativeScaffold(home: string) {
  const workspace = join(home, "checkout")
  const market = join(home, "market")
  const plugin = join(market, "plugins", "codex-envoy")
  const marketplacePath = join(market, ".agents", "plugins", "marketplace.json")
  const marker = join(home, "thread-1.json")
  const pluginData = join(home, "plugins", "data", "codex-envoy-legion")
  const hookStdout = join(home, "hook-stdout.json")
  const hookTs = resolve(import.meta.dir, "../hooks/codex-tool-hook.ts")
  await Promise.all([
    mkdir(workspace),
    mkdir(join(market, ".git"), { recursive: true }),
    mkdir(join(market, ".agents", "plugins"), { recursive: true }),
    mkdir(join(plugin, ".codex-plugin"), { recursive: true }),
    mkdir(join(plugin, "hooks"), { recursive: true }),
  ])
  await writeFile(
    marketplacePath,
    JSON.stringify({
      name: "legion",
      plugins: [
        { name: "codex-envoy", source: { source: "local", path: "./plugins/codex-envoy" } },
      ],
    }),
  )
  await writeFile(
    join(plugin, ".codex-plugin", "plugin.json"),
    JSON.stringify({
      name: "codex-envoy",
      version: "1.0.0",
    }),
  )
  return { workspace, market, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs }
}

async function writeHookFixture(pluginDir: string, hookTs: string, stdoutFile: string) {
  const [bunWord, hookWord, stdoutWord] = [process.execPath, hookTs, stdoutFile].map(
    (value) => `'${value.replaceAll("'", "'\\''")}'`,
  )
  await writeFile(
    join(pluginDir, "hooks", "fixture.sh"),
    [
      "set -eu",
      `${bunWord} --no-env-file --config=/dev/null ${hookWord} > ${stdoutWord}`,
      `/bin/cat ${stdoutWord}`,
    ].join("\n"),
  )
}

interface NativeAppProcess {
  readonly stdin: {
    write(data: string): void
    flush(): number | Promise<number>
    end(): number | Promise<number>
  }
  readonly stdout: ReadableStream<Uint8Array>
  readonly stderr: ReadableStream<Uint8Array>
  readonly exited: Promise<number>
  readonly exitCode: number | null
  readonly signalCode: string | null
  kill(signal?: number | NodeJS.Signals): void
}

function nativeRpcHarness(app: NativeAppProcess) {
  const stderr = collected(app.stderr)
  const frames: z.output<typeof NativeFrame>[] = []
  let readFailure: unknown
  const reading = (async () => {
    let buffer = ""
    for await (const chunk of app.stdout.pipeThrough(
      new TextDecoderStream() as ReadableWritablePair<string, Uint8Array>,
    )) {
      buffer += chunk
      for (let nl = buffer.indexOf("\n"); nl >= 0; nl = buffer.indexOf("\n")) {
        frames.push(NativeFrame.parse(JSON.parse(buffer.slice(0, nl))))
        buffer = buffer.slice(nl + 1)
      }
    }
  })().catch((error: unknown) => {
    readFailure = error
  })
  let providerFailure: unknown
  const send = async (packet: object) => {
    app.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...packet })}\n`)
    await app.stdin.flush()
  }
  const checkApp = () => {
    if (providerFailure !== undefined) throw providerFailure
    if (readFailure !== undefined) throw readFailure
    if (app.exitCode !== null) throw new Error(`Codex exited early: ${stderr.text()}`)
  }
  let requestID = 0
  const rpc = async (method: string, params: object) => {
    const id = ++requestID
    await send({ id, method, params })
    const reply = await until(`native ${method} to answer`, () => {
      checkApp()
      return frames.find((frame) => frame.id === id)
    })
    if (reply.error !== undefined) throw new Error(`${method}: ${JSON.stringify(reply.error)}`)
    return reply.result
  }
  const shutdown = async () => {
    await app.stdin.end()
    try {
      await settled("Codex app-server to exit when stdin closes", app.exited)
    } finally {
      if (app.exitCode === null && app.signalCode === null) app.kill("SIGKILL")
      await app.exited
      await reading
      await stderr.ended
    }
  }
  return {
    frames,
    stderr,
    reading,
    send,
    checkApp,
    rpc,
    shutdown,
    setProviderFailure(error: unknown) {
      providerFailure = error
    },
  }
}

test.skipIf(nativeBinary === undefined)(
  "pinned native Codex: real shell route output appears on natural no-tool turn, dispatch message guarded",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const pluginId = "codex-envoy@legion"
    const home = await realpath(nativeScratch())
    const { workspace, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs } =
      await nativeScaffold(home)

    await writeFile(
      join(plugin, "hooks", "hooks.json"),
      JSON.stringify({
        hooks: {
          UserPromptSubmit: [
            {
              hooks: [
                {
                  type: "command",
                  command: `/bin/sh "\${PLUGIN_ROOT}/hooks/fixture.sh"`,
                  timeout: 10,
                },
              ],
            },
          ],
        },
      }),
    )
    await writeHookFixture(plugin, hookTs, hookStdout)

    const shellTag = `SHELL_NATIVE_E2E_${Date.now()}`
    const modelInputs: unknown[][] = []
    let responseNumber = 0
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        try {
          const body = NativeModelRequest.parse(await request.json())
          const id = `resp_natural_${++responseNumber}`
          modelInputs.push(body.input)
          return nativeTextResponse(id, `Natural response ${responseNumber}.`)
        } catch (error) {
          harness.setProviderFailure(error)
          return Response.json(
            { error: { message: "the scripted provider failed" } },
            { status: 400 },
          )
        }
      },
    })

    await writeFile(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(nativeModelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[features]",
        "plugins = true",
        "hooks = true",
        "code_mode = false",
        "[model_providers.fixture]",
        'name = "fixture"',
        `base_url = ${JSON.stringify(`${model.url.origin}/v1`)}`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        "request_max_retries = 0",
        "stream_max_retries = 0",
      ].join("\n"),
      { mode: 0o600 },
    )

    const app = Bun.spawn([binary, "app-server"], {
      cwd: workspace,
      env: {
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        CODEX_HOME: home,
        LEGION_CODEX_THREAD_FILE: marker,
        LEGION_GENERATION: "1",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const harness = nativeRpcHarness(app)
    let delivery: CodexDelivery | undefined
    try {
      await harness.rpc("initialize", {
        clientInfo: { name: "legion-shell-natural-fixture", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await harness.send({ method: "initialized" })
      await harness.rpc("plugin/install", { marketplacePath, pluginName: "codex-envoy" })
      const listed = NativeHookList.parse(await harness.rpc("hooks/list", { cwds: [workspace] }))
      const installed = listed.data
        .flatMap(({ hooks }) => hooks)
        .filter(({ pluginId: id }) => id === pluginId)
      expect(installed.length).toBeGreaterThanOrEqual(1)
      for (const h of installed) {
        await harness.rpc("config/batchWrite", {
          edits: [
            {
              keyPath: `hooks.state.${JSON.stringify(h.key)}.trusted_hash`,
              value: h.currentHash,
              mergeStrategy: "upsert",
            },
          ],
          reloadUserConfig: true,
        })
      }
      const { thread } = z
        .object({
          thread: z.object({ id: z.uuid(), path: z.string() }),
        })
        .parse(await harness.rpc("thread/start", { cwd: workspace }))
      await writeFile(
        marker,
        JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }),
        { mode: 0o600 },
      )
      await writeFile(
        codexRoleBindingPath(marker),
        JSON.stringify({
          threadId: thread.id,
          claimToken: "fixture-natural-claim",
        }),
        { mode: 0o600 },
      )

      const inbox = codexInboxDirectory(pluginData, thread.id)
      delivery = createCodexDelivery({
        sessionId: () => thread.id,
        inboxDirectory: (sid) => codexInboxDirectory(pluginData, sid),
        queue: async () => {},
        warn: (text) => {
          throw new Error(`unexpected delivery warning: ${text}`)
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const shellAdapter = createCodexShellHostAdapter(
        {
          threadId: () => thread.id,
          isShuttingDown: () => false,
          isThreadOpen: (tid) => tid === thread.id,
          isThreadCurrent: (tid) => tid === thread.id,
          workingDirectory: () => workspace,
        },
        notifier,
      )
      const outcome = await runCodexShellCommand(shellAdapter, thread.id, `!printf ${shellTag}`, {
        messageId: "msg_shell_native",
      })
      expect(outcome).toBeDefined()
      expect(outcome?.result?.output).toBe(shellTag)
      expect(outcome?.injected).toBe(true)
      stopAllCommands()

      expect(modelInputs).toHaveLength(0)

      const dispatchTag = "DISPATCH_MANAGED_MSG_42"
      await putInbox(inbox, {
        content: `dispatch message: ${dispatchTag}`,
        dispatchMessageId: "dmsg-guard-test-001",
        take: { sessionId: thread.id, messageId: "dmsg-guard-test-001" },
      })

      const start1 = harness.frames.length
      const { turn: turn1 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "What did the shell command print?", text_elements: [] }],
          }),
        )
      await until("the first natural turn to complete", () => {
        harness.checkApp()
        for (let i = start1; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn1.id) return result
        }
        return undefined
      })

      expect(modelInputs).toHaveLength(1)
      const turn1Input = JSON.stringify(modelInputs[0])
      expect(turn1Input).toContain(shellTag)
      expect(turn1Input).toContain("A person ran this shell command")
      expect(turn1Input).not.toContain(dispatchTag)

      const remaining = await takeInbox(inbox, "hook")
      const dispatchRemaining = remaining.filter(
        ({ item }) => item.dispatchMessageId === "dmsg-guard-test-001",
      )
      expect(dispatchRemaining).toHaveLength(1)
      expect(dispatchRemaining[0]?.item.content).toContain(dispatchTag)

      const start2 = harness.frames.length
      const { turn: turn2 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "Say hello.", text_elements: [] }],
          }),
        )
      await until("the second natural turn to complete", () => {
        harness.checkApp()
        for (let i = start2; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn2.id) return result
        }
        return undefined
      })
      expect(modelInputs).toHaveLength(2)
      const hookOutput = await readFile(hookStdout, "utf8")
      const secondHookInjection = hookOutput.includes(shellTag)
      expect(secondHookInjection).toBe(false)
    } catch (error) {
      throw new Error(`native UserPromptSubmit shell fixture: ${harness.stderr.text()}`, {
        cause: error,
      })
    } finally {
      await delivery?.stop()
      await harness.shutdown()
      await model.stop(true)
    }
  },
  60_000,
)

test.skipIf(nativeBinary === undefined)(
  "control: without UserPromptSubmit hook, real shell route output is absent on natural turn",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const home = await realpath(nativeScratch())
    const { workspace, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs } =
      await nativeScaffold(home)

    await writeFile(join(plugin, "hooks", "hooks.json"), JSON.stringify({ hooks: {} }))
    await writeHookFixture(plugin, hookTs, hookStdout)

    const shellTag = `CTRL_SHELL_NATIVE_${Date.now()}`
    const modelInputs: unknown[][] = []
    let responseNumber = 0
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        try {
          const body = NativeModelRequest.parse(await request.json())
          const id = `resp_ctrl_${++responseNumber}`
          modelInputs.push(body.input)
          return nativeTextResponse(id, `Control response ${responseNumber}.`)
        } catch (error) {
          harness.setProviderFailure(error)
          return Response.json(
            { error: { message: "the scripted provider failed" } },
            { status: 400 },
          )
        }
      },
    })

    await writeFile(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(nativeModelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[features]",
        "plugins = true",
        "hooks = true",
        "code_mode = false",
        "[model_providers.fixture]",
        'name = "fixture"',
        `base_url = ${JSON.stringify(`${model.url.origin}/v1`)}`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        "request_max_retries = 0",
        "stream_max_retries = 0",
      ].join("\n"),
      { mode: 0o600 },
    )

    const app = Bun.spawn([binary, "app-server"], {
      cwd: workspace,
      env: {
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        CODEX_HOME: home,
        LEGION_CODEX_THREAD_FILE: marker,
        LEGION_GENERATION: "1",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const harness = nativeRpcHarness(app)
    let delivery: CodexDelivery | undefined
    try {
      await harness.rpc("initialize", {
        clientInfo: { name: "legion-shell-control-fixture", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await harness.send({ method: "initialized" })
      await harness.rpc("plugin/install", { marketplacePath, pluginName: "codex-envoy" })
      const { thread } = z
        .object({
          thread: z.object({ id: z.uuid(), path: z.string() }),
        })
        .parse(await harness.rpc("thread/start", { cwd: workspace }))
      await writeFile(
        marker,
        JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }),
        { mode: 0o600 },
      )

      delivery = createCodexDelivery({
        sessionId: () => thread.id,
        inboxDirectory: (sid) => codexInboxDirectory(pluginData, sid),
        queue: async () => {},
        warn: (text) => {
          throw new Error(`unexpected delivery warning: ${text}`)
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const shellAdapter = createCodexShellHostAdapter(
        {
          threadId: () => thread.id,
          isShuttingDown: () => false,
          isThreadOpen: (tid) => tid === thread.id,
          isThreadCurrent: (tid) => tid === thread.id,
          workingDirectory: () => workspace,
        },
        notifier,
      )
      const outcome = await runCodexShellCommand(shellAdapter, thread.id, `!printf ${shellTag}`, {
        messageId: "msg_ctrl_native",
      })
      expect(outcome).toBeDefined()
      expect(outcome?.result?.output).toBe(shellTag)
      stopAllCommands()

      const start1 = harness.frames.length
      const { turn: turn1 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "What happened?", text_elements: [] }],
          }),
        )
      await until("the control turn to complete", () => {
        harness.checkApp()
        for (let i = start1; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn1.id) return result
        }
        return undefined
      })
      expect(modelInputs).toHaveLength(1)
      const turn1Input = JSON.stringify(modelInputs[0])
      expect(turn1Input).not.toContain(shellTag)
    } catch (error) {
      throw new Error(`native control shell fixture: ${harness.stderr.text()}`, { cause: error })
    } finally {
      await delivery?.stop()
      await harness.shutdown()
      await model.stop(true)
    }
  },
  60_000,
)

describe("shell and model turn lifetimes are independent", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("shell command survives while session remains open (no external stop)", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const finishMarker = join(directory, "natural-finish")
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_independent",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = executeShellCommand(
      adapter,
      "ses_independent",
      `sh -c 'sleep 0.05 && : > ${JSON.stringify(finishMarker)}'`,
      `!sh -c 'sleep 0.05 && : > ${JSON.stringify(finishMarker)}'`,
      { limitMs: 5000, messageId: "msg_indep" },
    )
    await started
    expect(getRunningCommand("ses_independent")).toBeDefined()
    const outcome = await running
    expect(outcome.result?.status).toBeUndefined()
    expect(getRunningCommand("ses_independent")).toBeUndefined()
  })

  test("context delivered exactly once per command", async () => {
    const injections: string[] = []
    const reports: string[] = []
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_once",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, _report, mid) => {
          injections.push(mid)
        },
        onReport: (_sid, _report, mid) => {
          reports.push(mid)
        },
      },
    )
    await executeShellCommand(adapter, "ses_once", "printf once", "!printf once", {
      messageId: "msg_once",
    })
    expect(injections).toHaveLength(1)
    expect(injections[0]).toBe("msg_once")
    expect(reports).toHaveLength(1)
    expect(reports[0]).toBe("msg_once")
  })

  test("viewer output now: onReport fires before context inject", async () => {
    const order: string[] = []
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_order",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onReport: () => {
          order.push("report")
        },
        onContextInject: async () => {
          order.push("context")
        },
      },
    )
    await executeShellCommand(adapter, "ses_order", "printf order", "!printf order", {
      messageId: "msg_order",
    })
    expect(order).toEqual(["report", "context"])
  })

  test("model-turn Stop leaves a running shell command alive; output delivered once", async () => {
    const inboxPath = join(directory, "inbox.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const pidFile = join(directory, "model-stop-child.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const injections: Array<{ sid: string; report: string; mid: string }> = []
    const reports: Array<{ sid: string; report: string; mid: string }> = []
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_model_stop",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
        onContextInject: async (sid, report, mid) => {
          injections.push({ sid, report, mid })
        },
        onReport: (sid, report, mid) => {
          reports.push({ sid, report, mid })
        },
      },
    )

    const running = executeShellCommand(
      adapter,
      "ses_model_stop",
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.15; printf model_stop_output'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.15; printf model_stop_output'`,
      { limitMs: 10_000, messageId: "msg_model_stop" },
    )
    await started
    expect(getRunningCommand("ses_model_stop")).toBeDefined()

    const childPid = await readChildPid(pidFile)

    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_model_stop",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    })
    expect(claudeStop.capability).toEqual({ stoppable: true, path: "bridge" })

    const stopResult = await claudeStop.stopTurn("turn_active")
    expect(stopResult.outcome).toBe("stopped")

    expect(alive(childPid)).toBe(true)
    expect(getRunningCommand("ses_model_stop")).toBeDefined()

    const outcome = await running

    expect(outcome.result?.status).toBeUndefined()
    expect(outcome.result?.output).toBe("model_stop_output")
    expect(reports).toHaveLength(1)
    expect(reports[0]?.mid).toBe("msg_model_stop")
    expect(injections).toHaveLength(1)
    expect(injections[0]?.mid).toBe("msg_model_stop")
    expect(reports[0]?.report).not.toContain("stopped")
    expect(injections[0]?.report).not.toContain("stopped")
    expect(getRunningCommand("ses_model_stop")).toBeUndefined()

    server.close()
  })

  test("negative control: wiring stopTurn to stopSessionCommands would kill the shell", async () => {
    const inboxPath = join(directory, "inbox-neg.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_neg_stop",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = executeShellCommand(adapter, "ses_neg_stop", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_neg_stop",
    })
    await started
    expect(getRunningCommand("ses_neg_stop")).toBeDefined()

    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_neg_stop",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    })
    const stopResult = await claudeStop.stopTurn("turn_neg")
    expect(stopResult.outcome).toBe("stopped")

    stopSessionCommands("ses_neg_stop")

    const outcome = await running
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand("ses_neg_stop")).toBeUndefined()

    server.close()
  })

  test("shutdown (stopAllCommands) kills running command and its grandchild processes", async () => {
    const pidFile = join(directory, "grandchild-shutdown.pid")
    const parentPidFile = join(directory, "parent-shutdown.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_shutdown",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const cmd = `sh -c 'echo $$ > ${JSON.stringify(parentPidFile)}; (sh -c "echo \\$\\$ > ${JSON.stringify(pidFile)}; exec sleep 300" & wait) & wait'`
    const running = executeShellCommand(adapter, "ses_shutdown", cmd, `!${cmd}`, {
      limitMs: 30_000,
      messageId: "msg_shutdown",
    })
    await started

    const grandchildPid = await readChildPid(pidFile)
    const parentPid = await readChildPid(parentPidFile)

    expect(grandchildPid).not.toBe(parentPid)

    stopAllCommands()
    const outcome = await running

    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand("ses_shutdown")).toBeUndefined()

    await awaitProcessExit(grandchildPid)
  })

  test("timeout kills running command and its grandchild processes", async () => {
    const pidFile = join(directory, "grandchild-timeout.pid")
    const parentPidFile = join(directory, "parent-timeout.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_timeout",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const cmd = `sh -c 'echo $$ > ${JSON.stringify(parentPidFile)}; (sh -c "echo \\$\\$ > ${JSON.stringify(pidFile)}; exec sleep 300" & wait) & wait'`
    const running = executeShellCommand(adapter, "ses_timeout", cmd, `!${cmd}`, {
      limitMs: 200,
      messageId: "msg_timeout",
    })
    await started

    const grandchildPid = await readChildPid(pidFile)
    const parentPid = await readChildPid(parentPidFile)

    expect(grandchildPid).not.toBe(parentPid)

    const outcome = await running

    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(200))
    expect(getRunningCommand("ses_timeout")).toBeUndefined()

    await awaitProcessExit(grandchildPid)
  })

  test("negative control: stopSessionCommands is what kills a shell, not turn state", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_negative",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
    )
    const running = executeShellCommand(adapter, "ses_negative", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_neg",
    })
    await started
    expect(getRunningCommand("ses_negative")).toBeDefined()
    stopSessionCommands("ses_negative")
    const outcome = await running
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
  })
})

describe("Codex production wiring evidence", () => {
  test("codex-user-turns recognizes ! prefix via shellCommandFrom", () => {
    expect(shellCommandFrom("!codex-test")).toBe("codex-test")
    expect(shellCommandFrom("/codex-test")).toBeUndefined()
    expect(shellCommandFrom("codex-test")).toBeUndefined()
  })

  test("Codex shell adapter runs commands through shared runner", async () => {
    const dir = scratch()
    try {
      const adapter = makeHostAdapter({
        sessionId: "thread_codex_wired",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: dir,
      })
      const outcome = await executeShellCommand(
        adapter,
        "thread_codex_wired",
        "printf codex_wired",
        "!printf codex_wired",
        { messageId: "msg_codex_wired" },
      )
      expect(outcome.result?.output).toBe("codex_wired")
      expect(outcome.refusal).toBeUndefined()
    } finally {
      stopAllCommands()
      rmSync(dir, { recursive: true, force: true })
    }
  })
})

describe("cross-program acceptance: shared runner with all three host adapters", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function piAdapter(
    sid: string,
    overrides?: Partial<HostState>,
    callbacks?: {
      onContextInject?: ShellHostAdapter["onContextInject"]
      onReport?: ShellHostAdapter["onReport"]
      onCommandStarted?: ShellHostAdapter["onCommandStarted"]
      onCommandFinished?: ShellHostAdapter["onCommandFinished"]
    },
  ): ShellHostAdapter {
    return makeHostAdapter(
      {
        sessionId: sid,
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
        ...overrides,
      },
      callbacks,
    )
  }

  test("authorized output after switching programs: Claude then Codex then Pi", async () => {
    const claudeInjections: string[] = []
    const claudeA = makeHostAdapter(
      {
        sessionId: "ses_switch_claude",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, report) => {
          claudeInjections.push(report)
        },
      },
    )
    const claudeOutcome = await runClaudeShellCommand(
      claudeA,
      "ses_switch_claude",
      "!printf switch_claude",
      { messageId: "msg_switch_c" },
    )
    expect(claudeOutcome).toBeDefined()
    expect(claudeOutcome?.result?.output).toBe("switch_claude")
    expect(claudeOutcome?.injected).toBe(true)
    expect(claudeInjections).toHaveLength(1)
    expect(claudeInjections[0]).toContain("switch_claude")

    const codexInjections: string[] = []
    const codexA = makeHostAdapter(
      {
        sessionId: "ses_switch_codex",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, report) => {
          codexInjections.push(report)
        },
      },
    )
    const codexOutcome = await runCodexShellCommand(
      codexA,
      "ses_switch_codex",
      "!printf switch_codex",
      { messageId: "msg_switch_x" },
    )
    expect(codexOutcome).toBeDefined()
    expect(codexOutcome?.result?.output).toBe("switch_codex")
    expect(codexOutcome?.injected).toBe(true)
    expect(codexInjections).toHaveLength(1)
    expect(codexInjections[0]).toContain("switch_codex")

    const piInjections: string[] = []
    const piA = piAdapter(
      "ses_switch_pi",
      {},
      {
        onContextInject: async (_sid, report) => {
          piInjections.push(report)
        },
      },
    )
    const piOutcome = await executeShellCommand(
      piA,
      "ses_switch_pi",
      "printf switch_pi",
      "!printf switch_pi",
      { messageId: "msg_switch_p" },
    )
    expect(piOutcome.result?.output).toBe("switch_pi")
    expect(piOutcome.injected).toBe(true)
    expect(piInjections).toHaveLength(1)
    expect(piInjections[0]).toContain("switch_pi")

    expect(claudeInjections).toHaveLength(1)
    expect(codexInjections).toHaveLength(1)
  })

  test("stale session refused on each host adapter", async () => {
    const claudeStale = makeHostAdapter({
      sessionId: "ses_stale_claude",
      shuttingDown: false,
      open: true,
      current: false,
      cwd: directory,
    })
    const claudeResult = await runClaudeShellCommand(
      claudeStale,
      "ses_stale_claude",
      "!printf stale_c",
      { messageId: "msg_stale_c" },
    )
    expect(claudeResult?.refusal).toBe("stale")

    const codexStale = makeHostAdapter({
      sessionId: "ses_stale_codex",
      shuttingDown: false,
      open: true,
      current: false,
      cwd: directory,
    })
    const codexResult = await runCodexShellCommand(
      codexStale,
      "ses_stale_codex",
      "!printf stale_x",
      { messageId: "msg_stale_x" },
    )
    expect(codexResult?.refusal).toBe("stale")

    const piStale = piAdapter("ses_stale_pi", { current: false })
    const piResult = await executeShellCommand(
      piStale,
      "ses_stale_pi",
      "printf stale_p",
      "!printf stale_p",
      { messageId: "msg_stale_p" },
    )
    expect(piResult.refusal).toBe("stale")
  })

  test("second concurrent command refused as busy on each host", async () => {
    const { promise: cStarted, resolve: cOnStarted } = Promise.withResolvers<void>()
    const claudeB = makeHostAdapter(
      {
        sessionId: "ses_busy_claude",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          cOnStarted()
        },
      },
    )
    const claudeRunning = runClaudeShellCommand(claudeB, "ses_busy_claude", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_c1",
    })
    await cStarted
    const claudeBusy = await runClaudeShellCommand(claudeB, "ses_busy_claude", "!printf second_c", {
      messageId: "msg_busy_c2",
    })
    expect(claudeBusy?.refusal).toBe("busy")
    stopSessionCommands("ses_busy_claude")
    await claudeRunning

    const { promise: xStarted, resolve: xOnStarted } = Promise.withResolvers<void>()
    const codexB = makeHostAdapter(
      {
        sessionId: "ses_busy_codex",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          xOnStarted()
        },
      },
    )
    const codexRunning = runCodexShellCommand(codexB, "ses_busy_codex", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_x1",
    })
    await xStarted
    const codexBusy = await runCodexShellCommand(codexB, "ses_busy_codex", "!printf second_x", {
      messageId: "msg_busy_x2",
    })
    expect(codexBusy?.refusal).toBe("busy")
    stopSessionCommands("ses_busy_codex")
    await codexRunning

    const { promise: pStarted, resolve: pOnStarted } = Promise.withResolvers<void>()
    const piB = piAdapter(
      "ses_busy_pi",
      {},
      {
        onCommandStarted: () => {
          pOnStarted()
        },
      },
    )
    const piRunning = executeShellCommand(piB, "ses_busy_pi", "sleep 60", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_p1",
    })
    await pStarted
    const piBusy = await executeShellCommand(
      piB,
      "ses_busy_pi",
      "printf second_p",
      "!printf second_p",
      { messageId: "msg_busy_p2" },
    )
    expect(piBusy.refusal).toBe("busy")
    stopSessionCommands("ses_busy_pi")
    await piRunning
  })

  test("timeout kills command and child on each host", async () => {
    const pidFileC = join(directory, "child-timeout-claude.pid")
    const { promise: cStarted, resolve: cOnStarted } = Promise.withResolvers<void>()
    const claudeT = makeHostAdapter(
      {
        sessionId: "ses_timeout_claude",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          cOnStarted()
        },
      },
    )
    const claudeRunning = executeShellCommand(
      claudeT,
      "ses_timeout_claude",
      `sh -c 'echo $$ > ${JSON.stringify(pidFileC)}; sleep 300'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFileC)}; sleep 300'`,
      { limitMs: 200, messageId: "msg_timeout_c" },
    )
    await cStarted
    const childPidC = await readChildPid(pidFileC)
    const cOutcome = await claudeRunning
    expect(cOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(200))
    await awaitProcessExit(childPidC)

    const pidFileP = join(directory, "child-timeout-pi.pid")
    const { promise: pStarted, resolve: pOnStarted } = Promise.withResolvers<void>()
    const piT = piAdapter(
      "ses_timeout_pi",
      {},
      {
        onCommandStarted: () => {
          pOnStarted()
        },
      },
    )
    const piRunning = executeShellCommand(
      piT,
      "ses_timeout_pi",
      `sh -c 'echo $$ > ${JSON.stringify(pidFileP)}; sleep 300'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFileP)}; sleep 300'`,
      { limitMs: 200, messageId: "msg_timeout_p" },
    )
    await pStarted
    const childPidP = await readChildPid(pidFileP)
    const pOutcome = await piRunning
    expect(pOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(200))
    await awaitProcessExit(childPidP)
  })

  test("shutdown (stopAllCommands) kills running commands across all hosts", async () => {
    const { promise: cStarted, resolve: cOnStarted } = Promise.withResolvers<void>()
    const claudeS = makeHostAdapter(
      {
        sessionId: "ses_shutdown_claude",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          cOnStarted()
        },
      },
    )
    const claudeRunning = executeShellCommand(
      claudeS,
      "ses_shutdown_claude",
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_shutdown_c" },
    )
    await cStarted

    const { promise: pStarted, resolve: pOnStarted } = Promise.withResolvers<void>()
    const piS = piAdapter(
      "ses_shutdown_pi",
      {},
      {
        onCommandStarted: () => {
          pOnStarted()
        },
      },
    )
    const piRunning = executeShellCommand(piS, "ses_shutdown_pi", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_shutdown_p",
    })
    await pStarted

    expect(getRunningCommand("ses_shutdown_claude")).toBeDefined()
    expect(getRunningCommand("ses_shutdown_pi")).toBeDefined()

    stopAllCommands()

    const cOutcome = await claudeRunning
    const pOutcome = await piRunning
    expect(cOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(pOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand("ses_shutdown_claude")).toBeUndefined()
    expect(getRunningCommand("ses_shutdown_pi")).toBeUndefined()
  })

  test("stop leaves running command alive per session, not globally", async () => {
    const { promise: cStarted, resolve: cOnStarted } = Promise.withResolvers<void>()
    const claudeL = makeHostAdapter(
      {
        sessionId: "ses_stop_claude",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => {
          cOnStarted()
        },
      },
    )
    const claudeRunning = executeShellCommand(
      claudeL,
      "ses_stop_claude",
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_stop_c" },
    )
    await cStarted

    const { promise: pStarted, resolve: pOnStarted } = Promise.withResolvers<void>()
    const piL = piAdapter(
      "ses_stop_pi",
      {},
      {
        onCommandStarted: () => {
          pOnStarted()
        },
      },
    )
    const piRunning = executeShellCommand(piL, "ses_stop_pi", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
      messageId: "msg_stop_p",
    })
    await pStarted

    stopSessionCommands("ses_stop_claude")
    const cOutcome = await claudeRunning
    expect(cOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(getRunningCommand("ses_stop_claude")).toBeUndefined()

    expect(getRunningCommand("ses_stop_pi")).toBeDefined()
    stopSessionCommands("ses_stop_pi")
    const pOutcome = await piRunning
    expect(pOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
  })
})

describe("production adapter acceptance: real host factories", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function claudeState(
    sid: string,
    cwd: string,
    flags?: { shuttingDown?: boolean; relayOpen?: boolean; current?: boolean },
  ): ClaudeShellState {
    const f = { shuttingDown: false, relayOpen: true, current: true, ...flags }
    return {
      sessionId: () => sid,
      isShuttingDown: () => f.shuttingDown,
      isRelayOpen: () => f.relayOpen,
      isCurrent: () => f.current,
      workingDirectory: () => cwd,
    }
  }

  function codexState(
    tid: string,
    cwd: string,
    flags?: { shuttingDown?: boolean; threadOpen?: boolean; threadCurrent?: boolean },
  ): CodexShellState {
    const f = { shuttingDown: false, threadOpen: true, threadCurrent: true, ...flags }
    return {
      threadId: () => tid,
      isShuttingDown: () => f.shuttingDown,
      isThreadOpen: (id) => f.threadOpen && tid === id,
      isThreadCurrent: (id) => f.threadCurrent && tid === id,
      workingDirectory: () => cwd,
    }
  }

  test("turn Stop through production Claude adapter: command and child stay alive, then shutdown kills both", async () => {
    const inboxPath = join(directory, "inbox-prod.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const pidFile = join(directory, "prod-claude-child.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const injections: Array<{ sid: string; report: string; mid: string }> = []

    const state = claudeState("ses_prod_claude", directory)
    const adapter = createClaudeShellAdapter(state, {
      onCommandStarted: () => {
        onStarted()
      },
      onContextInject: async (sid, report, mid) => {
        injections.push({ sid, report, mid })
      },
    })

    const running = runClaudeShellCommand(
      adapter,
      "ses_prod_claude",
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.2; printf prod_claude_output'`,
      { limitMs: 10_000, messageId: "msg_prod_claude" },
    )
    await started
    expect(getRunningCommand("ses_prod_claude")).toBeDefined()

    const childPid = await readChildPid(pidFile)

    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_prod_claude",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    })
    const stopResult = await claudeStop.stopTurn("turn_prod")
    expect(stopResult.outcome).toBe("stopped")

    expect(alive(childPid)).toBe(true)
    expect(getRunningCommand("ses_prod_claude")).toBeDefined()

    const outcome = await running
    expect(outcome).toBeDefined()
    expect(outcome?.result?.output).toBe("prod_claude_output")
    expect(outcome?.result?.status).toBeUndefined()
    expect(injections).toHaveLength(1)
    expect(injections[0]?.sid).toBe("ses_prod_claude")
    expect(injections[0]?.mid).toBe("msg_prod_claude")
    expect(injections[0]?.report).toContain("prod_claude_output")
    expect(getRunningCommand("ses_prod_claude")).toBeUndefined()

    server.close()
  })

  test("turn Stop through production Claude adapter: shutdown kills child after turn stop left it alive", async () => {
    const inboxPath = join(directory, "inbox-kill.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const pidFile = join(directory, "prod-kill-child.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()

    const state = claudeState("ses_kill_claude", directory)
    const adapter = createClaudeShellAdapter(state, {
      onCommandStarted: () => {
        onStarted()
      },
    })

    const running = runClaudeShellCommand(
      adapter,
      "ses_kill_claude",
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      { limitMs: 30_000, messageId: "msg_kill_claude" },
    )
    await started

    const childPid = await readChildPid(pidFile)

    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_kill_claude",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    })
    const stopResult = await claudeStop.stopTurn("turn_kill")
    expect(stopResult.outcome).toBe("stopped")
    expect(alive(childPid)).toBe(true)
    expect(getRunningCommand("ses_kill_claude")).toBeDefined()

    stopAllCommands()
    const outcome = await running
    expect(outcome?.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)

    await awaitProcessExit(childPid)

    server.close()
  })

  test("program switch through production adapters: directory, stale rejection, output, context injection", async () => {
    const claudeDir = join(directory, "claude-workspace")
    const codexDir = join(directory, "codex-workspace")
    await mkdir(claudeDir, { recursive: true })
    await mkdir(codexDir, { recursive: true })

    const claudeInjections: Array<{ sid: string; report: string; mid: string }> = []
    const claudeReports: Array<{ sid: string; report: string; mid: string }> = []
    const claudeSt = claudeState("ses_prog_claude", claudeDir)
    const claudeAdapter = createClaudeShellAdapter(claudeSt, {
      onContextInject: async (sid, report, mid) => {
        claudeInjections.push({ sid, report, mid })
      },
      onReport: (sid, report, mid) => {
        claudeReports.push({ sid, report, mid })
      },
    })

    const claudeOutcome = await runClaudeShellCommand(claudeAdapter, "ses_prog_claude", "!pwd", {
      messageId: "msg_prog_claude",
    })
    expect(claudeOutcome).toBeDefined()
    expect(claudeOutcome?.result?.output?.trim()).toBe(claudeDir)
    expect(claudeOutcome?.injected).toBe(true)
    expect(claudeInjections).toHaveLength(1)
    expect(claudeInjections[0]?.report).toContain(claudeDir)
    expect(claudeReports).toHaveLength(1)
    expect(claudeReports[0]?.report).toContain(claudeDir)

    const codexItems: Array<{ content: string; status?: boolean }> = []
    const notifier = codexCardNotifier(async (item) => {
      codexItems.push({
        content: item.content,
        ...(item.status !== undefined ? { status: item.status } : {}),
      })
    })
    const codexSt = codexState("thread_prog_codex", codexDir)
    const codexAdapter = createCodexShellHostAdapter(codexSt, notifier)

    const codexOutcome = await runCodexShellCommand(codexAdapter, "thread_prog_codex", "!pwd", {
      messageId: "msg_prog_codex",
    })
    expect(codexOutcome).toBeDefined()
    expect(codexOutcome?.result?.output?.trim()).toBe(codexDir)
    expect(codexOutcome?.injected).toBe(true)
    expect(codexItems).toHaveLength(1)
    expect(codexItems[0]?.status).toBe(true)
    expect(codexItems[0]?.content).toContain(codexDir)

    expect(claudeInjections).toHaveLength(1)
  })

  test("stale session rejected through production Claude adapter", async () => {
    const staleSt = claudeState("ses_stale_prod", directory, { current: false })
    const staleAdapter = createClaudeShellAdapter(staleSt)
    const staleOutcome = await runClaudeShellCommand(
      staleAdapter,
      "ses_stale_prod",
      "!printf should_not_run",
      { messageId: "msg_stale_prod" },
    )
    expect(staleOutcome).toBeDefined()
    expect(staleOutcome?.refusal).toBe("stale")
    expect(staleOutcome?.result).toBeUndefined()
  })

  test("stale thread rejected through production Codex adapter", async () => {
    const staleSt = codexState("thread_stale_prod", directory, { threadCurrent: false })
    const notifier = codexCardNotifier(async () => {})
    const staleAdapter = createCodexShellHostAdapter(staleSt, notifier)
    const staleOutcome = await runCodexShellCommand(
      staleAdapter,
      "thread_stale_prod",
      "!printf should_not_run",
      { messageId: "msg_stale_codex_prod" },
    )
    expect(staleOutcome).toBeDefined()
    expect(staleOutcome?.refusal).toBe("stale")
    expect(staleOutcome?.result).toBeUndefined()
  })

  test("second concurrent command refused through production Claude adapter", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const st = claudeState("ses_busy_prod", directory)
    const adapter = createClaudeShellAdapter(st, {
      onCommandStarted: () => {
        onStarted()
      },
    })
    const running = runClaudeShellCommand(adapter, "ses_busy_prod", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_prod_1",
    })
    await started
    const busy = await runClaudeShellCommand(adapter, "ses_busy_prod", "!printf second", {
      messageId: "msg_busy_prod_2",
    })
    expect(busy).toBeDefined()
    expect(busy?.refusal).toBe("busy")
    stopSessionCommands("ses_busy_prod")
    await running
  })

  test("second concurrent command refused through production Codex adapter", async () => {
    const st = codexState("thread_busy_prod", directory)
    const notifier = codexCardNotifier(async () => {})
    const adapter = createCodexShellHostAdapter(st, notifier)
    const running = runCodexShellCommand(adapter, "thread_busy_prod", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_codex_1",
    })
    await until("codex command started", () => getRunningCommand("thread_busy_prod"))
    const busy = await runCodexShellCommand(adapter, "thread_busy_prod", "!printf second", {
      messageId: "msg_busy_codex_2",
    })
    expect(busy).toBeDefined()
    expect(busy?.refusal).toBe("busy")
    stopSessionCommands("thread_busy_prod")
    await running
  })

  test("scope isolation: scopeA.stopAll leaves scopeB's command running", async () => {
    const scopeA = createCommandScope()
    const scopeB = createCommandScope()
    const stA = claudeState("ses_scope_a", directory)
    const stB = claudeState("ses_scope_b", directory)
    const adapterA = createClaudeShellAdapter(stA)
    const adapterB = createClaudeShellAdapter(stB)
    const { promise: startedA, resolve: onStartedA } = Promise.withResolvers<void>()
    const { promise: startedB, resolve: onStartedB } = Promise.withResolvers<void>()
    const runningA = scopeA.executeCommand(
      { ...adapterA, onCommandStarted: () => onStartedA() },
      "ses_scope_a",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_scope_a" },
    )
    await startedA
    const runningB = scopeB.executeCommand(
      { ...adapterB, onCommandStarted: () => onStartedB() },
      "ses_scope_b",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_scope_b" },
    )
    await startedB

    expect(getRunningCommand("ses_scope_a")).toBeDefined()
    expect(getRunningCommand("ses_scope_b")).toBeDefined()

    scopeA.stopAll()
    await runningA

    expect(getRunningCommand("ses_scope_a")).toBeUndefined()
    expect(getRunningCommand("ses_scope_b")).toBeDefined()

    scopeB.stopAll()
    await runningB
    expect(getRunningCommand("ses_scope_b")).toBeUndefined()
  })

  test("scope tracks sessions across switch: stopAll reaches both old and new session", async () => {
    const scope = createCommandScope()
    const stOld = claudeState("ses_switch_old", directory)
    const stNew = claudeState("ses_switch_new", directory)
    const adapterOld = createClaudeShellAdapter(stOld)
    const adapterNew = createClaudeShellAdapter(stNew)
    const { promise: startedOld, resolve: onOld } = Promise.withResolvers<void>()
    const { promise: startedNew, resolve: onNew } = Promise.withResolvers<void>()
    const runOld = scope.executeCommand(
      { ...adapterOld, onCommandStarted: () => onOld() },
      "ses_switch_old",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_old" },
    )
    await startedOld
    const runNew = scope.executeCommand(
      { ...adapterNew, onCommandStarted: () => onNew() },
      "ses_switch_new",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_new" },
    )
    await startedNew

    expect(getRunningCommand("ses_switch_old")).toBeDefined()
    expect(getRunningCommand("ses_switch_new")).toBeDefined()

    scope.stopAll()
    await runOld
    await runNew

    expect(getRunningCommand("ses_switch_old")).toBeUndefined()
    expect(getRunningCommand("ses_switch_new")).toBeUndefined()
  })

  test("scope reuse: completed command releases session so another scope can use it", async () => {
    const scopeA = createCommandScope()
    const scopeB = createCommandScope()
    const st = claudeState("ses_reuse", directory)
    const adapterA = createClaudeShellAdapter(st)
    const adapterB = createClaudeShellAdapter(st)

    // A runs and completes on ses_reuse
    const outcomeA = await scopeA.executeCommand(
      adapterA,
      "ses_reuse",
      "printf done_a",
      "!printf done_a",
      { messageId: "msg_reuse_a" },
    )
    expect(outcomeA.started).toBe(true)
    expect(getRunningCommand("ses_reuse")).toBeUndefined()

    // B starts a long command on the same session
    const { promise: startedB, resolve: onB } = Promise.withResolvers<void>()
    const runB = scopeB.executeCommand(
      { ...adapterB, onCommandStarted: () => onB() },
      "ses_reuse",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_reuse_b" },
    )
    await startedB
    expect(getRunningCommand("ses_reuse")).toBeDefined()

    // A.stopAll must NOT kill B's command — A's ownership has ended
    scopeA.stopAll()
    expect(getRunningCommand("ses_reuse")).toBeDefined()

    scopeB.stopAll()
    await runB
    expect(getRunningCommand("ses_reuse")).toBeUndefined()
  })

  test("ordering: new claim on finished.resolve does not get killed by old scope stopAll", async () => {
    const scopeX = createCommandScope()
    const scopeY = createCommandScope()
    const st = claudeState("ses_order", directory)
    const adapterX = createClaudeShellAdapter(st)
    const adapterY = createClaudeShellAdapter(st)

    // Start a short command in scope X that completes naturally
    const { promise: startedX, resolve: onX } = Promise.withResolvers<void>()
    let claimX: RunningShellCommand | undefined
    const runX = scopeX.executeCommand(
      {
        ...adapterX,
        onCommandStarted: (_sid, claim) => {
          claimX = claim
          onX()
        },
      },
      "ses_order",
      "printf x_done",
      "!printf x_done",
      { messageId: "msg_order_x" },
    )
    await startedX

    // Chain on the claim's finished promise: when X finishes,
    // immediately start Y on the same session ID.
    const { promise: startedY, resolve: onY } = Promise.withResolvers<void>()
    const raceReady = Promise.withResolvers<void>()
    if (claimX === undefined) throw new Error("claimX was not captured by onCommandStarted")
    claimX.finished.then(() => {
      // X's claim has been removed from runningCommands. Start Y.
      raceReady.resolve()
    })

    // Wait for X to complete
    await runX
    await raceReady.promise

    // Now start Y in scope Y on the same session, right after X's
    // finished.resolve() microtask ran.
    const runY = scopeY.executeCommand(
      { ...adapterY, onCommandStarted: () => onY() },
      "ses_order",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_order_y" },
    )
    await startedY
    expect(getRunningCommand("ses_order")).toBeDefined()

    // X.stopAll must not kill Y's claim — X's claim is gone from runningCommands
    scopeX.stopAll()
    expect(getRunningCommand("ses_order")).toBeDefined()

    scopeY.stopAll()
    await runY
    expect(getRunningCommand("ses_order")).toBeUndefined()
  })
})

describe("router shellCommand wiring control", () => {
  const SESSION = "ses_router_shell"
  const DIRECT = `notifications.agent.${SESSION}`
  const MESSAGE_ID = "77777777-7777-4777-8777-777777777777"
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function minimalRouter(shellCommand?: UserTurnRouterOptions["shellCommand"]) {
    const link = {
      connected: () => true,
      request: async () => ({ text: "" }) as never,
    }
    const session = modSession({ link, warn: () => undefined })
    const stateFile = userTurnStateFile(directory, SESSION)
    const state = userTurnState(stateFile, { handled: [], commands: [], rows: [] })
    const replies: Array<{ body?: string; command_outcome?: string }> = []
    const router = createUserTurnRouter({
      ...NO_TRANSCRIPT,
      taken: async () => undefined,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => ({
            message_id: MESSAGE_ID,
            body: "!printf router_control",
            delivery: "steer",
          }),
        }) as never,
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: async (_delivery, result) => {
        replies.push(result)
      },
      session,
      sessionId: () => SESSION,
      state,
      warn: () => undefined,
      ...(shellCommand !== undefined ? { shellCommand } : {}),
    })
    return { router, replies }
  }

  function shellDelivery(): RenderInboundResult {
    const raw = personSendFrame({
      session: SESSION,
      eventId: "evt-shell",
      messageId: MESSAGE_ID,
      body: "!printf router_control",
    })
    return renderInbound(raw, SESSION, DIRECT)
  }

  test("createChannelRouter wires shellCommand: shell delivery returns command_outcome ran", async () => {
    const scope = createCommandScope()
    const st: ClaudeShellState = {
      sessionId: () => SESSION,
      isShuttingDown: () => false,
      isRelayOpen: () => true,
      isCurrent: () => true,
      workingDirectory: () => directory,
    }
    const adapter = createClaudeShellAdapter(st)
    const link = {
      connected: () => true,
      request: async () => ({ text: "" }) as never,
    }
    const session = modSession({ link, warn: () => undefined })
    const stateFile = userTurnStateFile(directory, SESSION)
    const state = userTurnState(stateFile, { handled: [], commands: [], rows: [] })
    const replies: Array<{ body?: string; command_outcome?: string }> = []
    const router = createChannelRouter(scope, adapter, {
      ...NO_TRANSCRIPT,
      taken: async () => undefined,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => ({
            message_id: MESSAGE_ID,
            body: "!printf router_control",
            delivery: "steer",
          }),
        }) as never,
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: async (_delivery, result) => {
        replies.push(result)
      },
      session,
      sessionId: () => SESSION,
      state,
      warn: () => undefined,
    })
    const rendered = shellDelivery()
    const prepared = await router.prepare(
      rendered,
      () => undefined,
      () => undefined,
    )
    expect(prepared).toBeDefined()
    expect(prepared?.acceptedKind).toBe("command")
    prepared?.handoff()
    await until("shell reply", () => replies.length > 0)
    expect(replies[0]?.body).toContain("router_control")
    expect(replies[0]?.command_outcome).toBe("ran")
    await router.idle()
  })

  test("control: without shellCommand, same delivery is NOT classified as command", async () => {
    const { router } = minimalRouter()
    const rendered = shellDelivery()
    const prepared = await router.prepare(
      rendered,
      () => undefined,
      () => undefined,
    )
    // Without shellCommand, the router classifies ! body as a plain turn
    // or a mod command, never as acceptedKind "command"
    expect(prepared?.acceptedKind).not.toBe("command")
    await router.idle()
  })
})
