import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { join } from "node:path"
import { SHELL_COMMAND_REPORT_TEXT } from "@legion/contracts/agent-stream"
import { type ClaudeStop, createClaudeStop } from "./claude-stop"
import {
  alive,
  awaitProcessExit,
  executeShellCommand,
  fakeInboxServer,
  makeHostAdapter,
  readChildPid,
  scratch,
  stopAllCommands,
  testCommands,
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
    expect(testCommands.get("ses_independent")).toBeDefined()
    const outcome = await running
    expect(outcome.result?.status).toBeUndefined()
    expect(testCommands.get("ses_independent")).toBeUndefined()
  })

  test("a slow shell handoff leaves the next command free", async () => {
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const adapter = makeHostAdapter(
      { sessionId: "held", shuttingDown: false, open: true, current: true, cwd: directory },
      {
        onContextInject: async () => {
          entered.resolve()
          await release.promise
        },
      },
    )
    const first = executeShellCommand(adapter, "held", "printf first", "!printf first", {
      messageId: "slow",
    })
    try {
      await entered.promise
      expect(testCommands.has("held")).toBe(false)
      expect((await first).report).toContain("first")
      const second = await executeShellCommand(adapter, "held", "printf second", "!printf second")
      expect(second.started).toBe(true)
      expect(second.report).toContain("second")
    } finally {
      release.resolve()
      expect(await (await first).contextDelivered).toBe(true)
    }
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
    expect(testCommands.get("ses_model_stop")).toBeDefined()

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
    expect(testCommands.get("ses_model_stop")).toBeDefined()

    const outcome = await running

    expect(outcome.result?.status).toBeUndefined()
    expect(outcome.result?.output).toBe("model_stop_output")
    expect(reports).toHaveLength(1)
    expect(reports[0]?.mid).toBe("msg_model_stop")
    expect(injections).toHaveLength(1)
    expect(injections[0]?.mid).toBe("msg_model_stop")
    expect(reports[0]?.report).not.toContain("stopped")
    expect(injections[0]?.report).not.toContain("stopped")
    expect(testCommands.get("ses_model_stop")).toBeUndefined()

    server.close()
  })

  test("negative control: wiring stopTurn to stopping the command would kill the shell", async () => {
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
    expect(testCommands.get("ses_neg_stop")).toBeDefined()

    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_neg_stop",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    })
    const stopResult = await claudeStop.stopTurn("turn_neg")
    expect(stopResult.outcome).toBe("stopped")

    testCommands.get("ses_neg_stop")?.stop()

    const outcome = await running
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
    expect(testCommands.get("ses_neg_stop")).toBeUndefined()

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
    expect(testCommands.get("ses_shutdown")).toBeUndefined()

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
    expect(testCommands.get("ses_timeout")).toBeUndefined()

    await awaitProcessExit(grandchildPid)
  })

  test("negative control: stopping the command is what kills a shell, not turn state", async () => {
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
    expect(testCommands.get("ses_negative")).toBeDefined()
    testCommands.get("ses_negative")?.stop()
    const outcome = await running
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped)
  })
})
