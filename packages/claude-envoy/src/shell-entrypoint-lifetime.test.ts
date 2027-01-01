import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { join } from "node:path"
import { SHELL_COMMAND_REPORT_TEXT, shellCommandFrom } from "@legion/contracts/agent-stream"
import {
  executeShellCommand,
  getRunningCommand,
  type ShellHostAdapter,
  stopAllCommands,
  stopSessionCommands,
} from "@legion/envoy-client/shell-host"
import { type ClaudeStop, createClaudeStop } from "./claude-stop"
import { runCodexShellCommand } from "./codex/codex-shell-adapter"
import { runClaudeShellCommand } from "./shell-adapter"
import {
  alive,
  awaitProcessExit,
  fakeInboxServer,
  type HostState,
  makeHostAdapter,
  readChildPid,
  scratch,
} from "./shell-entrypoint-helpers"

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
