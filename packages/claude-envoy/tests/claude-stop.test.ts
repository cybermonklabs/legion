import { expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled as waitSettled } from "@legion/test-fixtures/wait"
import type {
  ModCallArguments,
  ModCallName,
  ModCallResults,
  ModWithdrawal,
} from "../hooks/mod-protocol"
import { createClaudeStop, type StopQueueMark } from "../src/claude-stop"
import { type ModStopEvent, type ModStopSession, modSession } from "../src/mod-session"
import type { TmuxPaneInput } from "../src/session-title"
import { settled } from "./channel-session-harness"

restoreEnvironment(["TMUX", "TMUX_PANE"])
const prefix = "claude-stop"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("claude-stop.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
const TURN = "bridge-turn"

interface Request {
  readonly id: string
  readonly kind?: string
  readonly turn?: string
  readonly content?: string
  readonly message?: string
}

async function bridge() {
  const socketPath = join(scratch(), "inbox.sock")
  type InboxRequest = { line: Request; answer: (answer: object) => void }
  const requests: InboxRequest[] = []
  const nextRequest = new Map<number, (request: InboxRequest) => void>()
  const sockets = new Set<Socket>()
  const server = createServer((socket) => {
    sockets.add(socket)
    socket.once("close", () => sockets.delete(socket))
    socket.setEncoding("utf8")
    let buffer = ""
    socket.on("data", (chunk: string) => {
      buffer += chunk
      for (let end = buffer.indexOf("\n"); end >= 0; end = buffer.indexOf("\n")) {
        const line = JSON.parse(buffer.slice(0, end)) as Request
        buffer = buffer.slice(end + 1)
        const request: InboxRequest = {
          line,
          answer: (answer) => socket.write(`${JSON.stringify({ id: line.id, ...answer })}\n`),
        }
        const index = requests.push(request) - 1
        nextRequest.get(index)?.(request)
        nextRequest.delete(index)
      }
    })
  })
  server.listen(socketPath)
  await once(server, "listening")
  const logs: string[] = []
  return {
    logs,
    requests,
    socketPath,
    stop: (inboxSocket: string | undefined, stopSocket: string | undefined) =>
      createClaudeStop({
        inboxSocket,
        stopSocket,
        sessionId: () => SESSION,
        log: (line) => logs.push(line),
        markWaiting: () => ({ finish: () => [] }),
      }),
    async next(index: number) {
      const request = requests[index]
      if (request !== undefined) return request
      const arrival = Promise.withResolvers<InboxRequest>()
      nextRequest.set(index, arrival.resolve)
      return arrival.promise
    },
    async close() {
      for (const socket of sockets) socket.destroy()
      server.close()
    },
  }
}

function messageId(sequence: number): string {
  return `33000000-0000-4000-8000-${String(sequence).padStart(12, "0")}`
}

// If this test fails because it is brittle, delete it.
test("each kind of session answers whether it can be stopped, and why", async () => {
  const rig = await bridge()
  try {
    for (const [name, socket, capability, expected] of [
      ["a current bridge", rig.socketPath, rig.socketPath, true],
      ["a base bridge", rig.socketPath, undefined, false],
      ["a bridge that inherited its parent's path", rig.socketPath, "/other/inbox.sock", false],
      ["no bridge", undefined, rig.socketPath, false],
    ] as const) {
      const state = rig.stop(socket, capability).capability
      expect(state.stoppable, name).toBe(expected)
      if (state.stoppable) expect(state.path, name).toBe("bridge")
      else expect(state.reason, name).not.toBe("")
    }
    process.env["TMUX"] = "/tmux.sock,1234,0"
    process.env["TMUX_PANE"] = "%7"
    expect(rig.stop(rig.socketPath, rig.socketPath).capability).toEqual({
      stoppable: true,
      path: "bridge",
    })
    expect(rig.requests).toEqual([])
  } finally {
    await rig.close()
  }
})

test("no stop line is written where the variable is not set or names another socket", async () => {
  const rig = await bridge()
  try {
    for (const value of [undefined, `${rig.socketPath}/..`, ` ${rig.socketPath}`]) {
      const stop = rig.stop(rig.socketPath, value)
      expect(stop.watchTurns).toBeUndefined()
      expect(await stop.stopTurn(TURN)).toMatchObject({
        outcome: "cannot_stop",
        reason: expect.stringContaining("bridge"),
      })
    }
    await settled()
    expect(rig.requests).toEqual([])
  } finally {
    await rig.close()
  }
})

test("a stop behind the bridge is written as a stop line and answered by its outcome", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const pending = stop.stopTurn(TURN)
    const request = await waitSettled("the stop line at the bridge", rig.next(0))
    expect(request.line).toEqual({ kind: "stop", id: expect.any(String), turn: TURN })
    request.answer({ ok: true, outcome: "nothing" })
    expect(await pending).toEqual({ outcome: "nothing" })
  } finally {
    await rig.close()
  }
})

test("a bridge refusal or malformed stop outcome does not disable Stop", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const refused = stop.stopTurn(TURN)
    const refusal = await waitSettled("the first stop line at the bridge", rig.next(0))
    refusal.answer({ ok: false, error: "malformed" })
    expect(await refused).toEqual({
      outcome: "cannot_stop",
      reason: "the Legion inbox refused the stop: malformed",
    })
    const invalid = stop.stopTurn(TURN)
    const malformed = await waitSettled("the second stop line at the bridge", rig.next(1))
    malformed.answer({ ok: true, outcome: "stopped", withdrawn: [null] })
    expect(await invalid).toEqual({
      outcome: "cannot_stop",
      reason: "the Legion inbox answered the stop with an invalid outcome",
    })
    expect(stop.capability).toEqual({ stoppable: true, path: "bridge" })
  } finally {
    await rig.close()
  }
})

test("a second stop of a turn gets the first's answer", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const first = stop.stopTurn(TURN)
    const request = await waitSettled("the first stop's line at the bridge", rig.next(0))
    const second = stop.stopTurn(TURN)
    expect(second).toBe(first)
    request.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await Promise.all([first, second])).toEqual([
      { outcome: "stopped", withdrawn: [] },
      { outcome: "stopped", withdrawn: [] },
    ])
    expect(rig.requests.map(({ line }) => line.turn)).toEqual([TURN])
  } finally {
    await rig.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a stop the bridge answers not_taken, or does not answer by 3.5 s, is answered cannot_stop with its reason, keeps the turn stoppable, and is logged", async () => {
  const rig = await bridge()
  jest.useFakeTimers()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    for (const [index, answers] of [true, false].entries()) {
      const pending = stop.stopTurn(TURN)
      const request = await settledInRealTime(
        `stop line ${index + 1} at the bridge`,
        rig.next(index),
      )
      if (answers) request.answer({ ok: true, outcome: "not_taken" })
      else {
        jest.advanceTimersByTime(3_499)
        await Promise.resolve()
        expect(rig.logs).toHaveLength(1)
        jest.advanceTimersByTime(1)
      }
      expect(await pending).toMatchObject({
        outcome: "cannot_stop",
        reason: expect.stringContaining("the turn runs on"),
      })
      expect(stop.capability.stoppable).toBe(true)
      expect(rig.logs[index]).toContain('"outcome":"not_taken"')
    }
    const retried = stop.stopTurn(TURN)
    const request = await settledInRealTime("the retried stop line at the bridge", rig.next(2))
    request.answer({ ok: true, outcome: "nothing" })
    expect(await retried).toEqual({ outcome: "nothing" })
  } finally {
    jest.useRealTimers()
    await rig.close()
  }
})

test("each stop is logged with its session, path, turn, outcome, withdrawn ids and time", async () => {
  const rig = await bridge()
  try {
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const request = await waitSettled("the stop line at the bridge", rig.next(0))
    request.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(9)] })
    await pending
    expect(rig.logs).toHaveLength(1)
    const line = rig.logs[0] ?? ""
    expect(line.startsWith("envoy-channel: stop ")).toBe(true)
    expect(JSON.parse(line.slice("envoy-channel: stop ".length))).toEqual({
      session: SESSION,
      path: "bridge",
      turn: TURN,
      outcome: "stopped",
      withdrawn: [messageId(9)],
      ms: expect.any(Number),
    })
  } finally {
    await rig.close()
  }
})

function terminalStop(
  input: {
    readonly mark?: () => StopQueueMark
    readonly key?: TmuxPaneInput["key"]
    readonly interactive?: boolean
    readonly connected?: boolean
    readonly verify?: TmuxPaneInput["verify"]
    readonly sessionId?: () => string
    readonly signal?: AbortSignal
    readonly cancel?: (token: string) => Promise<ModWithdrawal | undefined>
    readonly stopState?: ModStopSession["stopState"]
  } = {},
) {
  const watchers = new Set<(event: ModStopEvent) => void>()
  const armed = Promise.withResolvers<ModCallArguments["session.withdraw"]>()
  const arms: ModCallArguments["session.withdraw"][] = []
  const keyed = Promise.withResolvers<void>()
  const keys: string[] = []
  const cancellations: string[] = []
  const cancelBounds: number[] = []
  const logs: string[] = []
  let state = { interactive: input.interactive ?? true, idle: false, turnId: TURN, unread: [] }
  const mod: ModStopSession = {
    connected: () => input.connected ?? true,
    stopState: input.stopState ?? (async () => state),
    armStop: async (args) => {
      arms.push(args)
      if (args.turnId !== state.turnId) return false
      armed.resolve(args)
      return true
    },
    cancelStop: async (token, timeoutMs) => {
      cancellations.push(token)
      cancelBounds.push(timeoutMs)
      return await input.cancel?.(token)
    },
    watchStopEvents: (report) => {
      watchers.add(report)
      report({ kind: "state", state })
      return () => {
        watchers.delete(report)
      }
    },
  }
  const pane: TmuxPaneInput = {
    verify: input.verify ?? (async () => undefined),
    key:
      input.key ??
      (async (key, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        keys.push(key)
        keyed.resolve()
        return true
      }),
  }
  const stop = createClaudeStop({
    inboxSocket: undefined,
    stopSocket: undefined,
    markWaiting: input.mark ?? (() => ({ finish: () => [] })),
    sessionId: input.sessionId ?? (() => SESSION),
    log: (line) => logs.push(line),
    tmux: { mod, pane },
    ...(input.signal === undefined ? {} : { signal: input.signal }),
  })
  return {
    stop,
    keys,
    cancellations,
    cancelBounds,
    logs,
    armed: armed.promise,
    keyed: keyed.promise,
    arms,
    reportState(snapshot: Extract<ModStopEvent, { kind: "state" }>["state"]) {
      for (const report of watchers) report({ kind: "state", state: snapshot })
    },
    move(nextTurn: string) {
      state = { ...state, turnId: nextTurn }
      for (const report of watchers) report({ kind: "turn-start", turnId: nextTurn })
    },
    complete(event: Omit<Extract<ModStopEvent, { kind: "turn-complete" }>, "kind" | "turnId">) {
      for (const report of watchers) report({ kind: "turn-complete", turnId: TURN, ...event })
    },
  }
}

// If this test fails because it is brittle, delete it.
test("tmux Stop requires an interactive reachable mod and a verified pane, and watches the turn after server restart", async () => {
  const terminal = terminalStop()
  const turns: unknown[] = []
  const dispose = terminal.stop.watchTurns?.((turn) => turns.push(turn))
  await settled()
  expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
  expect(turns).toContainEqual({ running: true, turn: TURN })
  dispose?.()
  for (const unusable of [
    terminalStop({ connected: false }),
    terminalStop({ interactive: false }),
    terminalStop({
      verify: async () => {
        throw new Error("not this process's pane")
      },
    }),
  ]) {
    await settled()
    expect(unusable.stop.capability).toMatchObject({ stoppable: false, reason: expect.any(String) })
  }
})

test("tmux turn watchers see a state report of another turn and a fresh pane verification before Stop is available again", async () => {
  const first = Promise.withResolvers<void>()
  const second = Promise.withResolvers<void>()
  const checks = [first.promise, second.promise]
  const terminal = terminalStop({
    verify: () => checks.shift() ?? Promise.reject(new Error("unexpected pane verification")),
  })
  const reports: unknown[] = []
  const dispose = terminal.stop.watchTurns?.((turn) => {
    reports.push({ turn, capability: terminal.stop.capability })
  })
  try {
    terminal.reportState({
      interactive: true,
      idle: false,
      turnId: "current-main-loop",
      unread: [],
    })
    first.resolve()
    await settled()
    expect(reports.at(-1)).toMatchObject({
      turn: { running: true, turn: "current-main-loop" },
      capability: { stoppable: false },
    })
    second.resolve()
    await settled()
    expect(reports.at(-1)).toEqual({
      turn: { running: true, turn: "current-main-loop" },
      capability: { stoppable: true, path: "tmux" },
    })
  } finally {
    dispose?.()
  }
})

test("a stale turn gets no Esc, including a turn that ends during pane verification", async () => {
  const terminal = terminalStop()
  expect(await terminal.stop.stopTurn("another-turn")).toEqual({ outcome: "nothing" })
  expect(terminal.keys).toEqual([])
  expect(terminal.arms).toEqual([])
  const checked = Promise.withResolvers<void>()
  const resume = Promise.withResolvers<void>()
  const raced = terminalStop({
    key: async (_, { ready, current }) => {
      checked.resolve()
      await resume.promise
      if (await ready()) throw new Error("stale Esc must not reach tmux")
      expect(current()).toBe(false)
      return false
    },
  })
  const stop = raced.stop.stopTurn(TURN)
  await waitSettled("the Esc callback reaching its held boundary", checked.promise)
  raced.complete({ stopReason: "answer" })
  raced.move("another-turn")
  resume.resolve()
  expect(await stop).toEqual({ outcome: "nothing" })
})

test("a tmux stop joins another press, sends one Esc, and waits for the exact aborted completion", async () => {
  const terminal = terminalStop()
  const stop = terminal.stop.stopTurn(TURN)
  expect(terminal.stop.stopTurn(TURN)).toBe(stop)
  await waitSettled("the guarded Esc reaching submission", terminal.keyed)
  const { token } = await waitSettled(
    "the mod accepting the withdrawal reservation",
    terminal.armed,
  )
  let answered = false
  void stop.then(() => {
    answered = true
  })
  await settled()
  expect(terminal.keys).toEqual(["Escape"])
  expect(answered).toBe(false)
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [messageId(10)] } })
  expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(10)] })
  expect(terminal.logs[0]).toContain('"path":"tmux"')
})

test("a tmux stop sends its Esc without waiting for the mod to answer a state call", async () => {
  const terminal = terminalStop({ stopState: () => new Promise(() => {}) })
  await settled()
  const stop = terminal.stop.stopTurn(TURN)
  await waitSettled("the Esc or the stop's answer", Promise.race([terminal.keyed, stop]))
  expect(terminal.keys).toEqual(["Escape"])
  const { token } = await waitSettled("the mod arming the stop", terminal.armed)
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [] } })
  expect(await stop).toEqual({ outcome: "stopped", withdrawn: [] })
})

test("a tmux stop of a session its mod reports not interactive sends no Esc and says why", async () => {
  const terminal = terminalStop({ interactive: false })
  await settled()
  expect(await terminal.stop.stopTurn(TURN)).toEqual({
    outcome: "cannot_stop",
    reason: "the Claude Code session is not interactive",
  })
  expect(terminal.keys).toEqual([])
  expect(terminal.arms).toEqual([])
})

// If this test fails because it is brittle, delete it.
test("a tmux stop whose turn ends naturally or whose key fails restores its marks", async () => {
  const finishes: boolean[] = []
  const mark = () => ({
    finish: (stopped: readonly string[] | undefined) => {
      finishes.push(stopped !== undefined)
      return []
    },
  })
  const terminal = terminalStop({ mark })
  const stop = terminal.stop.stopTurn(TURN)
  await terminal.keyed
  terminal.complete({ stopReason: "answer" })
  expect(await stop).toEqual({ outcome: "nothing" })
  const failed = terminalStop({
    mark,
    key: async (_, { ready, current, beforeWrite }) => {
      expect(await ready()).toBe(true)
      expect(current()).toBe(true)
      beforeWrite()
      throw new Error("the pane went into copy mode")
    },
  })
  expect(await failed.stop.stopTurn(TURN)).toEqual({
    outcome: "cannot_stop",
    reason: "the pane went into copy mode",
  })
  expect(failed.cancellations).toEqual([
    (await waitSettled("the mod accepting the withdrawal reservation", failed.armed)).token,
  ])
  expect(finishes).toEqual([false, false])
})

// If this test fails because it is brittle, delete it.
test("a tmux stop without a completion answers cannot_stop within three seconds and does not send another Esc", async () => {
  jest.useFakeTimers()
  try {
    const terminal = terminalStop()
    const stop = terminal.stop.stopTurn(TURN)
    await terminal.keyed
    jest.advanceTimersByTime(3_000)
    expect(await stop).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringContaining("runs on"),
    })
    expect(terminal.keys).toEqual(["Escape"])
    expect(terminal.logs[0]).toContain('"outcome":"not_taken"')
    const { token } = await settledInRealTime(
      "the mod accepting the withdrawal reservation",
      terminal.armed,
    )
    expect(terminal.cancellations).toEqual([token])
    expect(terminal.cancelBounds).toEqual([1_000])
  } finally {
    jest.useRealTimers()
  }
})

test("a withdrawal the mod committed before the deadline, whose note lands after the timer, answers the stop stopped", async () => {
  jest.useFakeTimers()
  try {
    const cancelled = Promise.withResolvers<void>()
    const committing = Promise.withResolvers<ModWithdrawal | undefined>()
    const finishes: (readonly string[] | undefined)[] = []
    const terminal = terminalStop({
      cancel: () => {
        cancelled.resolve()
        return committing.promise
      },
      mark: () => ({
        finish: (stopped) => {
          finishes.push(stopped)
          return stopped === undefined ? [] : [messageId(12)]
        },
      }),
    })
    const stop = terminal.stop.stopTurn(TURN)
    await settledInRealTime("the guarded Esc reaching submission", terminal.keyed)
    const { token } = await settledInRealTime(
      "the mod accepting the withdrawal reservation",
      terminal.armed,
    )
    jest.advanceTimersByTime(3_000)
    await settledInRealTime("the cancel after the Stop deadline", cancelled.promise)
    expect(terminal.cancelBounds).toEqual([1_000])
    expect(finishes).toEqual([])
    committing.resolve({ token, withdrawn: [messageId(11)] })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(11), messageId(12)] })
    expect(finishes).toEqual([[messageId(11)]])
    expect(terminal.keys).toEqual(["Escape"])
    expect(terminal.logs).toHaveLength(1)
    expect(terminal.logs[0]).toContain('"outcome":"stopped"')
  } finally {
    jest.useRealTimers()
  }
})

test("a withdrawal whose note the mod could not append withdraws nothing and answers cannot_stop with the mod's reason", async () => {
  const reason = "Claude Code did not append the withdrawal note"
  const finishes: (readonly string[] | undefined)[] = []
  const mark = () => ({
    finish: (stopped: readonly string[] | undefined) => {
      finishes.push(stopped)
      return []
    },
  })
  const ended = terminalStop({ mark })
  const stop = ended.stop.stopTurn(TURN)
  await waitSettled("the guarded Esc reaching submission", ended.keyed)
  const { token } = await waitSettled("the mod accepting the withdrawal reservation", ended.armed)
  ended.complete({ stopReason: "aborted", stop: { token, withdrawn: [], error: reason } })
  expect(await stop).toEqual({ outcome: "cannot_stop", reason })
  jest.useFakeTimers()
  try {
    const cancelled = Promise.withResolvers<void>()
    const late = terminalStop({
      mark,
      cancel: async (cancelToken) => {
        cancelled.resolve()
        return { token: cancelToken, withdrawn: [], error: reason }
      },
    })
    const lateStop = late.stop.stopTurn(TURN)
    await late.keyed
    jest.advanceTimersByTime(3_000)
    await settledInRealTime("the late cancel", cancelled.promise)
    expect(await lateStop).toEqual({ outcome: "cannot_stop", reason })
  } finally {
    jest.useRealTimers()
  }
  expect(finishes).toEqual([undefined, undefined])
})

test.each(["turn", "state", "session", "abort", "deadline", "aborted-completion"] as const)(
  "a %s change after withdrawal readiness sends no Esc and cancels the reservation",
  async (change) => {
    const checking = Promise.withResolvers<void>()
    const resume = Promise.withResolvers<void>()
    const abort = new AbortController()
    const finishes: boolean[] = []
    let session = SESSION
    let writes = 0
    if (change === "deadline") jest.useFakeTimers()
    const awaitFact: typeof waitSettled = change === "deadline" ? settledInRealTime : waitSettled
    try {
      const terminal = terminalStop({
        sessionId: () => session,
        signal: abort.signal,
        mark: () => ({
          finish: (stopped) => {
            finishes.push(stopped !== undefined)
            return []
          },
        }),
        key: async (_, { ready, current, beforeWrite }) => {
          expect(await ready()).toBe(true)
          checking.resolve()
          await resume.promise
          if (!current()) return false
          beforeWrite()
          writes += 1
          throw new Error("stale Esc reached submission")
        },
      })
      const stopped = terminal.stop.stopTurn(TURN)
      await awaitFact("withdrawal readiness reaching the held key boundary", checking.promise)
      if (change === "turn") terminal.move("next-turn")
      if (change === "state") {
        terminal.reportState({ interactive: true, idle: false, turnId: "next-turn", unread: [] })
      }
      if (change === "session") session = "another-session"
      if (change === "abort") abort.abort()
      if (change === "deadline") jest.advanceTimersByTime(3_000)
      if (change === "aborted-completion") {
        const { token } = await waitSettled(
          "the mod accepting the withdrawal reservation",
          terminal.armed,
        )
        terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [messageId(10)] } })
      }
      resume.resolve()
      expect(await stopped).toMatchObject({
        outcome: change === "deadline" ? "cannot_stop" : "nothing",
      })
      expect(terminal.arms).toHaveLength(1)
      const reservation = await awaitFact(
        "the mod accepting the withdrawal reservation",
        terminal.armed,
      )
      expect(terminal.cancellations).toEqual([reservation.token])
      expect(writes).toBe(0)
      expect(finishes).toEqual([false])
    } finally {
      resume.resolve()
      if (change === "deadline") jest.useRealTimers()
    }
  },
  150_000,
)

test.each([
  ["a verified pane", false],
  ["a pane check that fails after the press", true],
] as const)(
  "a state report that confirms the running turn does not cancel a Stop in flight, with %s",
  async (_, paneFails) => {
    const written = Promise.withResolvers<void>()
    const paneCheck = Promise.withResolvers<void>()
    let checks = 0
    const terminal = terminalStop({
      verify: async () => {
        checks += 1
        if (paneFails && checks === 2) await paneCheck.promise
      },
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready())) return false
        paneCheck.reject(new Error("tmux did not verify this session's pane"))
        await settled()
        terminal.reportState({ interactive: true, idle: false, turnId: TURN, unread: [] })
        if (!current()) return false
        beforeWrite()
        written.resolve()
        return true
      },
    })
    paneCheck.promise.catch(() => undefined)
    await settled()
    if (paneFails) terminal.move(TURN)
    const stop = terminal.stop.stopTurn(TURN)
    await waitSettled("the Esc or the stop's answer", Promise.race([written.promise, stop]))
    const { token } = await waitSettled("the mod arming the stop", terminal.armed)
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [] } })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn: [] })
  },
)

test.each([
  ["a running", { interactive: true, idle: false, turnId: TURN, unread: [] }],
  ["an idle", { interactive: true, idle: true, unread: [] }],
] as const)(
  "a state report that shows no change of %s session reports the turn again and keeps Stop with no new pane check",
  async (_, snapshot) => {
    let checks = 0
    const terminal = terminalStop({
      verify: async () => {
        checks += 1
      },
    })
    const turns: unknown[] = []
    const dispose = terminal.stop.watchTurns?.((turn) => turns.push(turn))
    try {
      await settled()
      if (snapshot.idle) terminal.complete({ stopReason: "answer" })
      const expected = snapshot.idle ? { running: false } : { running: true, turn: TURN }
      expect(turns.at(-1)).toEqual(expected)
      expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
      const reported = turns.length
      const checked = checks
      terminal.reportState(snapshot)
      expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
      expect(turns.slice(reported)).toEqual([expected])
      await settled()
      expect(checks).toBe(checked)
    } finally {
      dispose?.()
    }
  },
)

test("a state report of the running turn checks a pane that failed its check again, and Stop comes back", async () => {
  let fails = true
  const terminal = terminalStop({
    verify: async () => {
      if (fails) throw new Error("tmux did not verify this session's pane")
    },
  })
  await settled()
  expect(terminal.stop.capability).toMatchObject({ stoppable: false })
  fails = false
  terminal.reportState({ interactive: true, idle: false, turnId: TURN, unread: [] })
  await settled()
  expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
})

test("a state report of the running turn starts no pane check while one is still out", async () => {
  const slow = Promise.withResolvers<void>()
  let checks = 0
  const terminal = terminalStop({
    verify: async () => {
      checks += 1
      if (checks === 1) throw new Error("tmux did not verify this session's pane")
      if (checks === 2) await slow.promise
    },
  })
  await settled()
  expect(terminal.stop.capability).toMatchObject({ stoppable: false })
  terminal.move(TURN)
  expect(checks).toBe(2)
  terminal.reportState({ interactive: true, idle: false, turnId: TURN, unread: [] })
  await settled()
  expect(checks).toBe(2)
  slow.resolve()
  await settled()
  expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
})

test("a state report of the running turn that says the session is not interactive turns Stop off", async () => {
  const terminal = terminalStop()
  await settled()
  expect(terminal.stop.capability).toEqual({ stoppable: true, path: "tmux" })
  terminal.reportState({ interactive: false, idle: false, turnId: TURN, unread: [] })
  expect(terminal.stop.capability).toEqual({
    stoppable: false,
    reason: "the mod has not reported an interactive session",
  })
})

function stateReads(answer: (read: number) => Promise<ModCallResults["session.state"]>) {
  const reads: (number | undefined)[] = []
  let linked = true
  const session = modSession({
    link: {
      connected: () => linked,
      request: <N extends ModCallName>(
        call: N,
        _args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> => {
        if (call !== "session.state") return Promise.reject(new Error(`unexpected call: ${call}`))
        reads.push(options?.timeoutMs)
        return answer(reads.length) as Promise<ModCallResults[N]>
      },
    },
    warn: () => undefined,
  })
  const turns: unknown[] = []
  const stop = createClaudeStop({
    inboxSocket: undefined,
    stopSocket: undefined,
    markWaiting: () => ({ finish: () => [] }),
    sessionId: () => SESSION,
    log: () => undefined,
    tmux: { mod: session, pane: { verify: async () => undefined, key: async () => false } },
  })
  const dispose = stop.watchTurns?.((turn) => turns.push(turn))
  return {
    session,
    stop,
    reads,
    turns,
    unlink() {
      linked = false
      dispose?.()
    },
  }
}

const RUNNING = { interactive: true, idle: false, turnId: TURN, unread: [] }
const unansweredState = (): Promise<never> =>
  Promise.reject(new Error("the mod did not answer session.state"))
const advanced = { each: () => jest.advanceTimersByTime(1_000) }

test("a state read the mod does not answer keeps the Stop it allowed, and reads again with a doubled bound while the mod is linked", async () => {
  jest.useFakeTimers()
  const rig = stateReads(unansweredState)
  try {
    rig.session.observe({
      kind: "hello",
      sessionId: SESSION,
      claudeVersion: "2.1.300",
      interactive: true,
    })
    rig.session.observe({ kind: "turn-start", turnId: TURN })
    await turnsUntil("Stop allowed", () => rig.stop.capability.stoppable)
    rig.session.refreshStopState()
    rig.session.refreshStopState()
    await settled()
    expect(rig.reads).toEqual([1_000, 1_000])
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    jest.advanceTimersByTime(999)
    await settled()
    expect(rig.reads).toEqual([1_000, 1_000])
    await turnsUntil("eight reads of the mod's state", () => rig.reads.length >= 8, advanced)
    expect(rig.reads.slice(0, 8)).toEqual([
      1_000, 1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000,
    ])
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.turns.at(-1)).toEqual({ running: true, turn: TURN })
    rig.unlink()
    const read = rig.reads.length
    jest.advanceTimersByTime(60_000)
    await settled()
    expect(rig.reads).toHaveLength(read)
  } finally {
    rig.unlink()
    jest.useRealTimers()
  }
})

test("a session with no earlier answer reads the mod's state again until it answers, and then allows Stop", async () => {
  jest.useFakeTimers()
  const rig = stateReads((read) => (read < 3 ? unansweredState() : Promise.resolve(RUNNING)))
  try {
    rig.session.refreshStopState()
    await turnsUntil("the third read", () => rig.reads.length >= 3, advanced)
    await turnsUntil("Stop allowed", () => rig.stop.capability.stoppable)
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.turns.at(-1)).toEqual({ running: true, turn: TURN })
    expect(rig.reads).toEqual([1_000, 2_000, 4_000])
  } finally {
    rig.unlink()
    jest.useRealTimers()
  }
})

test("the wait before the mod's state is read again does not hold the process open", async () => {
  const waits: { readonly ms: number; readonly timer: ReturnType<typeof setTimeout> }[] = []
  const realSetTimeout = globalThis.setTimeout
  globalThis.setTimeout = ((...args: Parameters<typeof setTimeout>) => {
    const timer = realSetTimeout(...args)
    waits.push({ ms: args[1] ?? 0, timer })
    return timer
  }) as typeof setTimeout
  const rig = stateReads(unansweredState)
  try {
    rig.session.refreshStopState()
    await turnsUntil("the wait before the next read", () => waits.some(({ ms }) => ms >= 900))
  } finally {
    globalThis.setTimeout = realSetTimeout
    rig.unlink()
  }
  const wait = waits.find(({ ms }) => ms >= 900)
  const holdsTheProcess = wait?.timer.hasRef()
  clearTimeout(wait?.timer)
  expect(holdsTheProcess).toBe(false)
})

test("a state answer that a turn event overtook is read again, so Stop does not wait for a reconnect", async () => {
  jest.useFakeTimers()
  const first = Promise.withResolvers<ModCallResults["session.state"]>()
  const rig = stateReads((read) => (read === 1 ? first.promise : Promise.resolve(RUNNING)))
  try {
    rig.session.refreshStopState()
    rig.session.observe({ kind: "turn-start", turnId: TURN })
    first.resolve(RUNNING)
    await turnsUntil("the second read", () => rig.reads.length >= 2, advanced)
    await turnsUntil("Stop allowed", () => rig.stop.capability.stoppable)
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.reads).toEqual([1_000, 2_000])
  } finally {
    rig.unlink()
    jest.useRealTimers()
  }
})

test("an answer to a state read that a newer refresh superseded is not reported", async () => {
  const older = Promise.withResolvers<ModCallResults["session.state"]>()
  const rig = stateReads((read) => (read === 1 ? older.promise : Promise.resolve(RUNNING)))
  try {
    rig.session.refreshStopState()
    rig.session.refreshStopState()
    await turnsUntil("Stop allowed", () => rig.stop.capability.stoppable)
    older.resolve({ ...RUNNING, turnId: "an-older-turn" })
    await settled()
    expect(rig.turns.at(-1)).toEqual({ running: true, turn: TURN })
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
  } finally {
    rig.unlink()
  }
})
