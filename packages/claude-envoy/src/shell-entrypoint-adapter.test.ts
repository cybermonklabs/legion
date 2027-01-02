import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { mkdir } from "node:fs/promises"
import { join } from "node:path"
import { SHELL_COMMAND_REPORT_TEXT } from "@legion/contracts/agent-stream"
import { type RenderInboundResult, renderInbound } from "@legion/envoy-client/delivery"
import { createCommandScope, type RunningShellCommand } from "@legion/envoy-client/shell-host"
import { until } from "@legion/test-fixtures/wait"
import { personSendFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import { type ClaudeStop, createClaudeStop } from "./claude-stop"
import { codexCardNotifier, createCodexShellHostAdapter } from "./codex/codex-server"
import { type CodexShellState, createCodexShellAdapter } from "./codex/codex-shell-adapter"
import { createChannelRouter } from "./envoy-channel-server"
import { modSession } from "./mod-session"
import { type ClaudeShellState, createClaudeShellAdapter } from "./shell-adapter"
import {
  alive,
  awaitProcessExit,
  executeShellCommand,
  fakeInboxServer,
  readChildPid,
  runTestShellLine,
  scratch,
  stopAllCommands,
  testCommands,
} from "./shell-entrypoint-helpers"
import { createUserTurnRouter, type UserTurnRouterOptions } from "./user-turn-router"
import { userTurnState, userTurnStateFile } from "./user-turn-state"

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
    flags?: { shuttingDown?: boolean; current?: boolean },
  ): ClaudeShellState {
    const f = { shuttingDown: false, current: true, ...flags }
    return {
      sessionId: () => sid,
      isShuttingDown: () => f.shuttingDown,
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

  test.each(["claude", "codex"] as const)(
    "%s leaves a launcher session's shell to the launcher",
    async (host) => {
      const sid = "managed"
      const env: Record<string, string> = {
        SHELL: "/bin/sh",
        LEGION_ROLE: "tester",
        KUBERNETES_SERVICE_HOST: "localhost",
      }
      const starts: string[] = []
      const callbacks = { onCommandStarted: (id: string) => starts.push(id) }
      const adapter =
        host === "claude"
          ? createClaudeShellAdapter(claudeState(sid, directory), callbacks, () => env)
          : createCodexShellAdapter(codexState(sid, directory), callbacks, () => env)
      const run = () =>
        executeShellCommand(adapter, sid, "printf private_marker", "!printf private_marker")
      env["ENVOY_LAUNCHER_SOCKET"] = join(directory, "launcher.sock")
      const refused = await run()
      expect(starts).toEqual([])
      expect(refused.started).toBe(false)
      expect(refused.report).toContain("launcher")
      expect(refused.report).toStartWith("!printf private_marker\n\nThe command was not run: ")
      expect(testCommands.get(sid)).toBeUndefined()
      env["ENVOY_LAUNCHER_SOCKET"] = ""
      for (const marker of [
        "LEGION_CODEX_THREAD_FILE",
        "LEGION_CLAUDE_INBOX",
        "LEGION_CODEX_QUEUE_REMOTE",
      ]) {
        env[marker] = join(directory, "worker")
        const guarded = await run()
        expect(guarded.started).toBe(false)
        expect(guarded.refusal).toBe("managed")
        expect(starts).toEqual([])
        delete env[marker]
      }
      expect((await run()).result?.output).toBe("private_marker")
      expect(starts).toEqual([sid])
    },
  )

  test("turn Stop through production Claude adapter: command and child stay alive, then shutdown kills both", async () => {
    const inboxPath = join(directory, "inbox-prod.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const pidFile = join(directory, "prod-claude-child.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const injections: Array<{ sid: string; report: string; mid: string }> = []

    const state = claudeState("ses_prod_claude", directory)
    const adapter = createClaudeShellAdapter(
      state,
      {
        onCommandStarted: () => {
          onStarted()
        },
        onContextInject: async (sid, report, mid) => {
          injections.push({ sid, report, mid })
        },
      },
      () => process.env,
    )

    const running = runTestShellLine(
      adapter,
      "ses_prod_claude",
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.2; printf prod_claude_output'`,
      { limitMs: 10_000, messageId: "msg_prod_claude" },
    )
    await started
    expect(testCommands.get("ses_prod_claude")).toBeDefined()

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
    expect(testCommands.get("ses_prod_claude")).toBeDefined()

    const outcome = await running
    expect(outcome).toBeDefined()
    expect(outcome?.result?.output).toBe("prod_claude_output")
    expect(outcome?.result?.status).toBeUndefined()
    expect(injections).toHaveLength(1)
    expect(injections[0]?.sid).toBe("ses_prod_claude")
    expect(injections[0]?.mid).toBe("msg_prod_claude")
    expect(injections[0]?.report).toContain("prod_claude_output")
    expect(testCommands.get("ses_prod_claude")).toBeUndefined()

    server.close()
  })

  test("turn Stop through production Claude adapter: shutdown kills child after turn stop left it alive", async () => {
    const inboxPath = join(directory, "inbox-kill.sock")
    const { server, listening } = fakeInboxServer(inboxPath)
    await listening

    const pidFile = join(directory, "prod-kill-child.pid")
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()

    const state = claudeState("ses_kill_claude", directory)
    const adapter = createClaudeShellAdapter(
      state,
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
      () => process.env,
    )

    const running = runTestShellLine(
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
    expect(testCommands.get("ses_kill_claude")).toBeDefined()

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
    const claudeAdapter = createClaudeShellAdapter(
      claudeSt,
      {
        onContextInject: async (sid, report, mid) => {
          claudeInjections.push({ sid, report, mid })
        },
        onReport: (sid, report, mid) => {
          claudeReports.push({ sid, report, mid })
        },
      },
      () => process.env,
    )

    const claudeOutcome = await runTestShellLine(claudeAdapter, "ses_prog_claude", "!pwd", {
      messageId: "msg_prog_claude",
    })
    expect(claudeOutcome).toBeDefined()
    expect(claudeOutcome?.result?.output?.trim()).toBe(claudeDir)
    expect(await claudeOutcome?.contextDelivered).toBe(true)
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
    const codexAdapter = createCodexShellHostAdapter(codexSt, notifier, () => process.env)

    const codexOutcome = await runTestShellLine(codexAdapter, "thread_prog_codex", "!pwd", {
      messageId: "msg_prog_codex",
    })
    expect(codexOutcome).toBeDefined()
    expect(codexOutcome?.result?.output?.trim()).toBe(codexDir)
    expect(await codexOutcome?.contextDelivered).toBe(true)
    expect(codexItems).toHaveLength(1)
    expect(codexItems[0]?.status).toBe(true)
    expect(codexItems[0]?.content).toContain(codexDir)

    expect(claudeInjections).toHaveLength(1)
  })

  test("stale session rejected through production Claude adapter", async () => {
    const staleSt = claudeState("ses_stale_prod", directory, { current: false })
    const staleAdapter = createClaudeShellAdapter(staleSt, undefined, () => process.env)
    const staleOutcome = await runTestShellLine(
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
    const staleAdapter = createCodexShellHostAdapter(staleSt, notifier, () => process.env)
    const staleOutcome = await runTestShellLine(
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
    const adapter = createClaudeShellAdapter(
      st,
      {
        onCommandStarted: () => {
          onStarted()
        },
      },
      () => process.env,
    )
    const running = runTestShellLine(adapter, "ses_busy_prod", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_prod_1",
    })
    await started
    const busy = await runTestShellLine(adapter, "ses_busy_prod", "!printf second", {
      messageId: "msg_busy_prod_2",
    })
    expect(busy).toBeDefined()
    expect(busy?.refusal).toBe("busy")
    testCommands.get("ses_busy_prod")?.stop()
    await running
  })

  test("second concurrent command refused through production Codex adapter", async () => {
    const st = codexState("thread_busy_prod", directory)
    const notifier = codexCardNotifier(async () => {})
    const adapter = createCodexShellHostAdapter(st, notifier, () => process.env)
    const running = runTestShellLine(adapter, "thread_busy_prod", "!sleep 60", {
      limitMs: 10_000,
      messageId: "msg_busy_codex_1",
    })
    await until("codex command started", () => testCommands.get("thread_busy_prod"))
    const busy = await runTestShellLine(adapter, "thread_busy_prod", "!printf second", {
      messageId: "msg_busy_codex_2",
    })
    expect(busy).toBeDefined()
    expect(busy?.refusal).toBe("busy")
    testCommands.get("thread_busy_prod")?.stop()
    await running
  })

  test("scope isolation: scopeA.stopAll leaves scopeB's command running", async () => {
    const scopeA = createCommandScope(testCommands)
    const scopeB = createCommandScope(testCommands)
    const stA = claudeState("ses_scope_a", directory)
    const stB = claudeState("ses_scope_b", directory)
    const adapterA = createClaudeShellAdapter(stA, undefined, () => process.env)
    const adapterB = createClaudeShellAdapter(stB, undefined, () => process.env)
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

    expect(testCommands.get("ses_scope_a")).toBeDefined()
    expect(testCommands.get("ses_scope_b")).toBeDefined()

    scopeA.stopAll()
    await runningA

    expect(testCommands.get("ses_scope_a")).toBeUndefined()
    expect(testCommands.get("ses_scope_b")).toBeDefined()

    scopeB.stopAll()
    await runningB
    expect(testCommands.get("ses_scope_b")).toBeUndefined()
  })

  test("scope tracks sessions across switch: stopAll reaches both old and new session", async () => {
    const scope = createCommandScope(testCommands)
    const stOld = claudeState("ses_switch_old", directory)
    const stNew = claudeState("ses_switch_new", directory)
    const adapterOld = createClaudeShellAdapter(stOld, undefined, () => process.env)
    const adapterNew = createClaudeShellAdapter(stNew, undefined, () => process.env)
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

    expect(testCommands.get("ses_switch_old")).toBeDefined()
    expect(testCommands.get("ses_switch_new")).toBeDefined()

    scope.stopAll()
    await runOld
    await runNew

    expect(testCommands.get("ses_switch_old")).toBeUndefined()
    expect(testCommands.get("ses_switch_new")).toBeUndefined()
  })

  test("scope reuse: completed command releases session so another scope can use it", async () => {
    const scopeA = createCommandScope(testCommands)
    const scopeB = createCommandScope(testCommands)
    const st = claudeState("ses_reuse", directory)
    const adapterA = createClaudeShellAdapter(st, undefined, () => process.env)
    const adapterB = createClaudeShellAdapter(st, undefined, () => process.env)

    const outcomeA = await scopeA.executeCommand(
      adapterA,
      "ses_reuse",
      "printf done_a",
      "!printf done_a",
      { messageId: "msg_reuse_a" },
    )
    expect(outcomeA.started).toBe(true)
    expect(testCommands.get("ses_reuse")).toBeUndefined()

    const { promise: startedB, resolve: onB } = Promise.withResolvers<void>()
    const runB = scopeB.executeCommand(
      { ...adapterB, onCommandStarted: () => onB() },
      "ses_reuse",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_reuse_b" },
    )
    await startedB
    expect(testCommands.get("ses_reuse")).toBeDefined()

    scopeA.stopAll()
    expect(testCommands.get("ses_reuse")).toBeDefined()

    scopeB.stopAll()
    await runB
    expect(testCommands.get("ses_reuse")).toBeUndefined()
  })

  test("ordering: new claim on finished.resolve does not get killed by old scope stopAll", async () => {
    const scopeX = createCommandScope(testCommands)
    const scopeY = createCommandScope(testCommands)
    const st = claudeState("ses_order", directory)
    const adapterX = createClaudeShellAdapter(st, undefined, () => process.env)
    const adapterY = createClaudeShellAdapter(st, undefined, () => process.env)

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

    const { promise: startedY, resolve: onY } = Promise.withResolvers<void>()
    const raceReady = Promise.withResolvers<void>()
    if (claimX === undefined) throw new Error("claimX was not captured by onCommandStarted")
    claimX.finished.then(() => {
      raceReady.resolve()
    })

    await runX
    await raceReady.promise

    const runY = scopeY.executeCommand(
      { ...adapterY, onCommandStarted: () => onY() },
      "ses_order",
      "sleep 60",
      "!sleep 60",
      { limitMs: 10_000, messageId: "msg_order_y" },
    )
    await startedY
    expect(testCommands.get("ses_order")).toBeDefined()

    scopeX.stopAll()
    expect(testCommands.get("ses_order")).toBeDefined()

    scopeY.stopAll()
    await runY
    expect(testCommands.get("ses_order")).toBeUndefined()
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
    expect(prepared?.acceptedKind).not.toBe("command")
    await router.idle()
  })
})

describe("shell environment: host values vs server additions through production adapters", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function claudeState(sid: string, cwd: string): ClaudeShellState {
    return {
      sessionId: () => sid,
      isShuttingDown: () => false,
      isCurrent: () => true,
      workingDirectory: () => cwd,
    }
  }

  function codexState(tid: string, cwd: string): CodexShellState {
    return {
      threadId: () => tid,
      isShuttingDown: () => false,
      isThreadOpen: (id) => id === tid,
      isThreadCurrent: (id) => id === tid,
      workingDirectory: () => cwd,
    }
  }

  test("Claude adapter with hostEnv: host value present, server-only absent", async () => {
    const PROBE = `PROBE_HOST_CLAUDE_${Date.now()}`
    const SERVER = `PROBE_SERVER_CLAUDE_${Date.now()}`
    const hostEnv: Record<string, string | undefined> = {
      ...process.env,
      [PROBE]: "host_value",
    }
    process.env[SERVER] = "server_only"
    try {
      const adapter = createClaudeShellAdapter(
        claudeState("ses_env_claude", directory),
        undefined,
        () => hostEnv,
      )

      const outcome = await executeShellCommand(
        adapter,
        "ses_env_claude",
        `printf "%s,%s" "$${PROBE}" "$${SERVER}"`,
        "!printf env_claude",
        { limitMs: 10_000 },
      )
      expect(outcome.started).toBe(true)
      expect(outcome.result?.output).toContain("host_value")
      expect(outcome.result?.output).not.toContain("server_only")
    } finally {
      delete process.env[SERVER]
    }
  })

  test("Claude adapter given the plugin environment exposes its private test value", async () => {
    const SERVER = `PROBE_LEAK_CLAUDE_${Date.now()}`
    process.env[SERVER] = "leaked_value"
    try {
      const adapter = createClaudeShellAdapter(
        claudeState("ses_leak_claude", directory),
        undefined,
        () => process.env,
      )

      const outcome = await executeShellCommand(
        adapter,
        "ses_leak_claude",
        `printf "%s" "$${SERVER}"`,
        "!printf leak_claude",
        { limitMs: 10_000 },
      )
      expect(outcome.started).toBe(true)
      expect(outcome.result?.output).toContain("leaked_value")
    } finally {
      delete process.env[SERVER]
    }
  })

  test("Codex adapter with hostEnv: host value present, server-only absent", async () => {
    const PROBE = `PROBE_HOST_CODEX_${Date.now()}`
    const SERVER = `PROBE_SERVER_CODEX_${Date.now()}`
    const hostEnv: Record<string, string | undefined> = {
      ...process.env,
      [PROBE]: "host_value",
    }
    process.env[SERVER] = "server_only"
    try {
      const adapter = createCodexShellAdapter(
        codexState("thread_env_codex", directory),
        undefined,
        () => hostEnv,
      )

      const outcome = await executeShellCommand(
        adapter,
        "thread_env_codex",
        `printf "%s,%s" "$${PROBE}" "$${SERVER}"`,
        "!printf env_codex",
        { limitMs: 10_000 },
      )
      expect(outcome.started).toBe(true)
      expect(outcome.result?.output).toContain("host_value")
      expect(outcome.result?.output).not.toContain("server_only")
    } finally {
      delete process.env[SERVER]
    }
  })

  test("Codex adapter given the plugin environment exposes its private test value", async () => {
    const SERVER = `PROBE_LEAK_CODEX_${Date.now()}`
    process.env[SERVER] = "leaked_value"
    try {
      const adapter = createCodexShellAdapter(
        codexState("thread_leak_codex", directory),
        undefined,
        () => process.env,
      )

      const outcome = await executeShellCommand(
        adapter,
        "thread_leak_codex",
        `printf "%s" "$${SERVER}"`,
        "!printf leak_codex",
        { limitMs: 10_000 },
      )
      expect(outcome.started).toBe(true)
      expect(outcome.result?.output).toContain("leaked_value")
    } finally {
      delete process.env[SERVER]
    }
  })

  test("Codex record reassignment: codexShell adapter uses live threadId, not stale capture", async () => {
    let currentThread = "thread_original"
    const state: CodexShellState = {
      threadId: () => currentThread,
      isShuttingDown: () => false,
      isThreadOpen: (id) => id === currentThread,
      isThreadCurrent: (id) => id === currentThread,
      workingDirectory: () => directory,
    }
    const adapter = createCodexShellAdapter(state, undefined, () => process.env)

    const outcome1 = await executeShellCommand(
      adapter,
      "thread_original",
      "printf thread_a",
      "!printf thread_a",
      { limitMs: 10_000 },
    )
    expect(outcome1.started).toBe(true)
    expect(outcome1.result?.output).toBe("thread_a")

    currentThread = "thread_switched"

    const refusal = await executeShellCommand(
      adapter,
      "thread_original",
      "printf stale",
      "!printf stale",
      { limitMs: 10_000 },
    )
    expect(refusal.started).toBe(false)
    expect(refusal.refusal).toBe("stale")
  })
})
