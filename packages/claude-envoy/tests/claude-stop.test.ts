import { expect, jest, test } from "bun:test"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled as waitSettled } from "@legion/test-fixtures/wait"
import type {
  ModCallArguments,
  ModCallName,
  ModCallResults,
  ModWithdrawal,
} from "../hooks/mod-protocol"
import { createClaudeStop, type StopQueueMark } from "../src/claude-stop"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { type ModStopEvent, type ModStopSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TmuxPaneInput } from "../src/session-title"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery, settled, waitFor } from "./channel-session-harness"
import { NO_TRANSCRIPT } from "./no-transcript"

restoreEnvironment(["TMUX", "TMUX_PANE"])
const scratch = temporaryDirectories("claude-stop")
const SESSION = "ses_claude"
const SUBJECT = legacyAgentSubject(SESSION)
const TURN = "main-loop-turn"

function messageId(sequence: number): string {
  return `33000000-0000-4000-8000-${String(sequence).padStart(12, "0")}`
}

function send(
  sequence: number,
  {
    kind = "user",
    issue = null,
    attempt = 1,
    mode = "steer",
  }: {
    kind?: "user" | "session"
    issue?: string | null
    attempt?: number
    mode?: "steer" | "aside"
  } = {},
) {
  const id = messageId(sequence)
  const body = `envelope text ${sequence}`
  const actor = { id: kind === "user" ? "alice" : "ses_peer", kind }
  const again = attempt === 1 ? "" : `-attempt-${attempt}`
  return {
    subject: SUBJECT,
    raw: JSON.stringify({
      event_id: `event-${sequence}${again}`,
      source: "dispatch",
      source_event_id: `source-${sequence}${again}`,
      topic: SUBJECT,
      dedupe_key: `delivery-${sequence}${again}`,
      issued_at: 1_760_000_000_000,
      payload_summary: body,
      payload: JSON.stringify({
        event: {
          actor,
          issue_key: issue,
          payload: {
            author: actor,
            body,
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id,
            in_reply_to: null,
            issue_key: issue,
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
        delivery: { attempt, mode },
      }),
    }),
  }
}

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

test("tmux counts the mod's unread rows after server reconnect, refuses 101 before accept, and holds the next Send until the note", async () => {
  const rows = Array.from({ length: 99 }, (_, index) => messageId(index + 1))
  const accepted: string[] = []
  const refused: string[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request: async <N extends ModCallName>(call: N, args: ModCallArguments[N]) => {
        if (call !== "session.message") throw new Error(`unexpected call: ${call}`)
        const { message } = args as ModCallArguments["session.message"]
        if (message.kind !== "person") throw new Error("expected a person")
        rows.push(message.messageId)
        return { as: "row", uuid: `row-${message.messageId}` } as ModCallResults[N]
      },
    },
    warn: () => undefined,
  })
  const reply: UserTurnRouterOptions["reply"] = async (message, result) => {
    expect(result.error).toMatch(/100 queued messages/)
    refused.push(message.id)
  }
  const state = userTurnState(join(scratch(), "turns.json"), {
    handled: [],
    commands: [],
    rows: [],
  })
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    tell: () => undefined,
    taken: async () => undefined,
    state,
    sessionId: () => SESSION,
    session,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (id: string) => {
          accepted.push(id)
          return { message_id: id, body: `Dispatch stored ${id}`, delivery: "steer" }
        },
      }) as unknown as DispatchClient,
    reply,
    warn: () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
  })
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, process.cwd()),
    notifier: {
      notification: async () => {
        throw new Error("not a card")
      },
    },
    routing: () => ({ router, state }),
    unreadPersonMessages: async () => [...rows],
    reply,
    stderr: () => undefined,
  })
  try {
    expect(await delivery.enqueue(send(100), openDelivery)).toBe(true)
    expect(await delivery.enqueue(send(101), openDelivery)).toBe("refused")
    expect(accepted).toEqual([messageId(100)])
    expect(refused).toEqual([messageId(101)])
    const terminal = terminalStop({ mark: delivery.markWaitingPersonMessages })
    const stop = terminal.stop.stopTurn(TURN)
    await waitSettled("the guarded Esc reaching submission", terminal.keyed)
    const { token } = await waitSettled(
      "the mod accepting the withdrawal reservation",
      terminal.armed,
    )
    const after = delivery.enqueue(send(102), openDelivery)
    await settled()
    expect(accepted).toHaveLength(1)
    const withdrawn = rows.splice(0)
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn } })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn })
    expect(withdrawn).toHaveLength(100)
    expect(await after).toBe(true)
    expect(accepted).toEqual([100, 102].map(messageId))
  } finally {
    await router.idle()
  }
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

function admissionRig(
  answer: (read: number, timeoutMs: number) => Promise<readonly string[]>,
  beforeAccept?: (call: number) => Promise<void>,
  {
    body = (id) => `Dispatch stored ${id}`,
    write = async (id) => ({ as: "row", uuid: `row-${id}` }),
  }: {
    readonly body?: (id: string) => string
    readonly write?: (id: string) => Promise<ModCallResults["session.message"]>
  } = {},
) {
  const reads: number[] = []
  const written: string[] = []
  const accepted: string[] = []
  const replies: { readonly id: string; readonly error: string | undefined }[] = []
  const notices: string[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request: async <N extends ModCallName>(call: N, args: ModCallArguments[N]) => {
        if (call !== "session.message") throw new Error(`unexpected call: ${call}`)
        const { message } = args as ModCallArguments["session.message"]
        if (message.kind !== "person") throw new Error("expected a person")
        written.push(message.messageId)
        return (await write(message.messageId)) as ModCallResults[N]
      },
    },
    warn: () => undefined,
  })
  const reply: UserTurnRouterOptions["reply"] = async (message, result) => {
    replies.push({ id: message.id, error: result.error })
  }
  const state = userTurnState(join(scratch(), "turns.json"), {
    handled: [],
    commands: [],
    rows: [],
  })
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    taken: async () => undefined,
    state,
    sessionId: () => SESSION,
    session,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (id: string) => {
          accepted.push(id)
          await beforeAccept?.(accepted.length)
          return { message_id: id, body: body(id), delivery: "steer" }
        },
      }) as unknown as DispatchClient,
    reply,
    tell: () => undefined,
    warn: () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
  })
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, process.cwd()),
    notifier: {
      notification: async ({ content }) => {
        notices.push(content)
      },
    },
    routing: () => ({ router, state }),
    unreadPersonMessages: (timeoutMs: number) => {
      reads.push(timeoutMs)
      return answer(reads.length, timeoutMs)
    },
    reply,
    stderr: () => undefined,
  })
  return { delivery, router, state, reads, written, accepted, replies, notices }
}

function unansweredUnread(timeoutMs: number | undefined): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>()
  setTimeout(() => reject(new Error("the mod did not answer session.state")), timeoutMs ?? 1_000)
  return promise
}

function outcomeOf<T>(promise: Promise<T>) {
  const seen: { settled?: { readonly value: T } | { readonly error: unknown } } = {}
  void promise.then(
    (value) => {
      seen.settled = { value }
    },
    (error: unknown) => {
      seen.settled = { error }
    },
  )
  return seen
}

test("a Send whose state read the mod does not answer is read again with a doubled bound and delivered, not given back", async () => {
  jest.useFakeTimers()
  const rig = admissionRig((read, timeoutMs) =>
    read === 1 ? unansweredUnread(timeoutMs) : Promise.resolve([]),
  )
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await turnsUntil("message 1's delivery", () => first.settled !== undefined, advanced)
    expect(first.settled).toEqual({ value: true })
    expect(rig.reads).toEqual([1_000, 2_000])
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
    jest.useRealTimers()
  }
})

test("a Stop takes back a Send whose admission still waits for the mod's state, without waiting for the read", async () => {
  jest.useFakeTimers()
  const rig = admissionRig((_read, timeoutMs) => unansweredUnread(timeoutMs))
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await settled()
    const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
    const stop = terminal.stop.stopTurn(TURN)
    let keyed = false
    void terminal.keyed.then(() => {
      keyed = true
    })
    await turnsUntil("the Esc while the admission's read is unanswered", () => keyed)
    const armed = await settledInRealTime("the mod's withdrawal reservation", terminal.armed)
    expect(armed.waiting).toEqual([])
    terminal.complete({
      stopReason: "aborted",
      stop: { token: armed.token, withdrawn: [...armed.waiting] },
    })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await first).toBe("withdrawn")
    const behind = rig.delivery.notice("a notice behind the withdrawn Send")
    await settledInRealTime("the notice behind the withdrawn Send", behind)
    expect(rig.notices).toEqual(["a notice behind the withdrawn Send"])
    expect(rig.reads).toEqual([1_000])
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
    jest.useRealTimers()
  }
})

test.each([
  ["withdraws it", [messageId(1)], "withdrawn", []],
  [
    "withdraws nothing",
    undefined,
    "refused",
    [
      {
        id: messageId(1),
        error:
          "Claude Code did not run this message: the session did not report its waiting messages for over a minute. Send it again to run it.",
      },
    ],
  ],
] as const)(
  "a Send whose state reads end unanswered during a Stop that %s waits for that Stop's end",
  async (_name, stopped, outcome, replies) => {
    jest.useFakeTimers()
    const rig = admissionRig((_read, timeoutMs) => unansweredUnread(timeoutMs))
    try {
      const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
      await settled()
      const mark = rig.delivery.markWaitingPersonMessages()
      let seconds = 0
      await turnsUntil("90 s past the first state read", () => seconds >= 90, {
        each: () => {
          seconds += 1
          jest.advanceTimersByTime(1_000)
        },
      })
      expect(rig.reads).toHaveLength(6)
      expect(first.settled).toBeUndefined()
      expect(rig.replies).toEqual([])
      expect(mark.finish(stopped)).toEqual(stopped ?? [])
      await turnsUntil("message 1's outcome", () => first.settled !== undefined, advanced)
      expect(first.settled).toEqual({ value: outcome })
      expect(rig.replies).toEqual([...replies])
      expect(rig.written).toEqual([])
    } finally {
      await rig.router.idle()
      jest.useRealTimers()
    }
  },
)

test("a redelivery of a Send that a Stop took back while it waited for its admission is not delivered", async () => {
  jest.useFakeTimers()
  const rig = admissionRig((read, timeoutMs) =>
    read === 1 ? unansweredUnread(timeoutMs) : Promise.resolve([]),
  )
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await settled()
    const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
    const stop = terminal.stop.stopTurn(TURN)
    const armed = await settledInRealTime("the mod's withdrawal reservation", terminal.armed)
    terminal.complete({
      stopReason: "aborted",
      stop: { token: armed.token, withdrawn: [...armed.waiting] },
    })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await first).toBe("withdrawn")
    const again = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await turnsUntil("the redelivery's outcome", () => again.settled !== undefined, advanced)
    expect(again.settled).toEqual({ value: "withdrawn" })
    expect(rig.reads).toEqual([1_000])
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
    jest.useRealTimers()
  }
})

test.each([
  ["Use Send instead: attempt 2 of a withdrawn Aside, as a Send", "aside", 1, 2],
  ["Retry: attempt 2 in the same mode", "steer", 1, 2],
  ["Send again: a new message with the same words", "steer", 2, 1],
] as const)(
  "after a Stop takes back a Send that waited for its admission, the person's next send runs (%s)",
  async (_button, firstMode, nextSequence, nextAttempt) => {
    jest.useFakeTimers()
    const rig = admissionRig((read, timeoutMs) =>
      read === 1 ? unansweredUnread(timeoutMs) : Promise.resolve([]),
    )
    try {
      const first = rig.delivery.enqueue(send(1, { mode: firstMode }), openDelivery)
      await settled()
      const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
      const stop = terminal.stop.stopTurn(TURN)
      const armed = await settledInRealTime("the mod's withdrawal reservation", terminal.armed)
      terminal.complete({
        stopReason: "aborted",
        stop: { token: armed.token, withdrawn: [...armed.waiting] },
      })
      expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
      expect(await first).toBe("withdrawn")
      const next = outcomeOf(
        rig.delivery.enqueue(
          send(nextSequence, { attempt: nextAttempt, mode: "steer" }),
          openDelivery,
        ),
      )
      await turnsUntil("the next send's outcome", () => next.settled !== undefined, advanced)
      expect(next.settled).toEqual({ value: true })
      expect(rig.accepted).toEqual([messageId(nextSequence)])
      expect(rig.written).toEqual([messageId(nextSequence)])
      const again = outcomeOf(rig.delivery.enqueue(send(1, { mode: firstMode }), openDelivery))
      await turnsUntil("attempt 1's redelivery", () => again.settled !== undefined, advanced)
      expect(again.settled).toEqual({ value: "withdrawn" })
      expect(rig.written).toEqual([messageId(nextSequence)])
      expect(rig.replies).toEqual([])
    } finally {
      await rig.router.idle()
      jest.useRealTimers()
    }
  },
)

test("an attempt the person sends while a Stop runs is delivered when its relay gives it back and Envoy delivers it again", async () => {
  const accepting = Promise.withResolvers<void>()
  const rig = admissionRig(
    async () => [],
    async (call) => {
      if (call === 1) await accepting.promise
    },
  )
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1, { mode: "aside" }), openDelivery))
    await waitFor(async () => rig.accepted.length === 1, "attempt 1 at its accept")
    const mark = rig.delivery.markWaitingPersonMessages()
    const waiting = (await mark.ids?.()) ?? []
    expect(waiting).toEqual([messageId(1)])
    let open = true
    const during = outcomeOf(
      rig.delivery.enqueue(send(1, { attempt: 2 }), { ...openDelivery, isOpen: () => open }),
    )
    await settled()
    open = false
    expect(mark.finish(waiting)).toEqual([messageId(1)])
    accepting.resolve()
    await waitFor(
      async () => first.settled !== undefined && during.settled !== undefined,
      "attempt 1's withdrawal and attempt 2's first delivery",
    )
    expect(first.settled).toEqual({ value: "withdrawn" })
    expect(during.settled).toHaveProperty("error")
    expect(rig.written).toEqual([])
    const again = outcomeOf(rig.delivery.enqueue(send(1, { attempt: 2 }), openDelivery))
    await waitFor(async () => again.settled !== undefined, "attempt 2's next delivery")
    expect(again.settled).toEqual({ value: true })
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("a Send whose relay closes while its state read is held is given back, and its next delivery runs as the person's Send", async () => {
  const held = Promise.withResolvers<readonly string[]>()
  const rig = admissionRig((read) => (read === 1 ? held.promise : Promise.resolve([])))
  try {
    let open = true
    const first = outcomeOf(rig.delivery.enqueue(send(1), { ...openDelivery, isOpen: () => open }))
    await settled()
    open = false
    held.resolve([])
    await waitFor(async () => first.settled !== undefined, "the first delivery's end")
    expect(first.settled).toHaveProperty("error")
    expect(rig.accepted).toEqual([])
    const again = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await waitFor(async () => again.settled !== undefined, "the next delivery's end")
    expect(again.settled).toEqual({ value: true })
    expect(rig.accepted).toEqual([messageId(1)])
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.notices).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test.each([
  [99, "withdrawn", []],
  [
    100,
    "refused",
    [
      {
        id: messageId(101),
        error:
          "This session already holds 100 queued messages. Send again after the queue has space.",
      },
    ],
  ],
] as const)(
  "a Stop whose mod takes back %i queued messages names a Send still waiting for its admission only while its answer holds at most 100 ids",
  async (rows, outcome, replies) => {
    jest.useFakeTimers()
    const rig = admissionRig((_read, timeoutMs) => unansweredUnread(timeoutMs))
    try {
      const waiting = outcomeOf(rig.delivery.enqueue(send(101), openDelivery))
      await settled()
      const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
      const stop = terminal.stop.stopTurn(TURN)
      const armed = await settledInRealTime("the mod's withdrawal reservation", terminal.armed)
      const queued = Array.from({ length: rows }, (_, index) => messageId(index + 1))
      terminal.complete({
        stopReason: "aborted",
        stop: { token: armed.token, withdrawn: [...queued, ...armed.waiting] },
      })
      expect(await stop).toEqual({
        outcome: "stopped",
        withdrawn: outcome === "withdrawn" ? [...queued, messageId(101)] : queued,
      })
      await turnsUntil("message 101's outcome", () => waiting.settled !== undefined, advanced)
      expect(waiting.settled).toEqual({ value: outcome })
      expect(rig.replies).toEqual([...replies])
      expect(rig.reads).toEqual([1_000])
      expect(rig.accepted).toEqual([])
      expect(rig.written).toEqual([])
    } finally {
      await rig.router.idle()
      jest.useRealTimers()
    }
  },
)

test("a Send whose state reads the mod never answers is refused after the longest bound, and Dispatch's record says why", async () => {
  jest.useFakeTimers()
  const rig = admissionRig((_read, timeoutMs) => unansweredUnread(timeoutMs))
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await turnsUntil("message 1's refusal", () => first.settled !== undefined, advanced)
    expect(first.settled).toEqual({ value: "refused" })
    expect(rig.reads).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000])
    expect(rig.replies).toEqual([
      {
        id: messageId(1),
        error:
          "Claude Code did not run this message: the session did not report its waiting messages for over a minute. Send it again to run it.",
      },
    ])
    jest.advanceTimersByTime(120_000)
    await settled()
    expect(rig.reads).toHaveLength(6)
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
  } finally {
    await rig.router.idle()
    jest.useRealTimers()
  }
})

test("the wait before a Send's state read is read again does not hold the process open", async () => {
  const waits: { readonly ms: number; readonly timer: ReturnType<typeof setTimeout> }[] = []
  const realSetTimeout = globalThis.setTimeout
  globalThis.setTimeout = ((...args: Parameters<typeof setTimeout>) => {
    const timer = realSetTimeout(...args)
    waits.push({ ms: args[1] ?? 0, timer })
    return timer
  }) as typeof setTimeout
  const rig = admissionRig(() => Promise.reject(new Error("the mod is not linked")))
  try {
    void rig.delivery.enqueue(send(1), openDelivery).catch(() => undefined)
    await turnsUntil("the wait before the next read", () => waits.some(({ ms }) => ms >= 900))
  } finally {
    globalThis.setTimeout = realSetTimeout
  }
  const wait = waits.find(({ ms }) => ms >= 900)
  const holdsTheProcess = wait?.timer.hasRef()
  for (const { timer } of waits) clearTimeout(timer)
  expect(holdsTheProcess).toBe(false)
})

function heldFirstWrite(body?: (id: string) => string) {
  const first = Promise.withResolvers<ModCallResults["session.message"]>()
  const rig = admissionRig(async () => [], undefined, {
    ...(body === undefined ? {} : { body }),
    write: async (id) =>
      id === messageId(1) ? await first.promise : { as: "row", uuid: `row-${id}` },
  })
  return {
    ...rig,
    shows: () => first.resolve({ as: "row", uuid: `row-${messageId(1)}` }),
    withdraws: (deny: string) => first.resolve({ as: "row", deny, withdrawn: true }),
    atTheMod: () => waitFor(async () => rig.written.length === 1, "message 1 at the mod"),
  }
}

async function pressStop(mark: () => StopQueueMark) {
  const terminal = terminalStop({ mark })
  const stop = terminal.stop.stopTurn(TURN)
  const { token } = await waitSettled("the mod's withdrawal reservation", terminal.armed)
  return {
    stop,
    endsTurn: () => terminal.complete({ stopReason: "answer" }),
    withdraws: (...withdrawn: readonly string[]) =>
      terminal.complete({ stopReason: "aborted", stop: { token, withdrawn } }),
  }
}

test("a Stop withdraws a person's message that still waits for Dispatch's acceptance", async () => {
  const release = Promise.withResolvers<void>()
  const rig = admissionRig(
    async () => [],
    () => release.promise,
  )
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    await waitFor(async () => rig.accepted.length === 1, "the message at Dispatch's acceptance")
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    press.withdraws()
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await sent).toBe("withdrawn")
    release.resolve()
    await rig.delivery.notice("non-person message")
    expect(rig.notices).toEqual(["non-person message"])
    expect(rig.written).toEqual([])
  } finally {
    release.resolve()
    await rig.router.idle()
  }
})

test("a Stop holds an accepted slash command until its handoff, then withdraws it", async () => {
  const rig = heldFirstWrite((id) => (id === messageId(2) ? "/compact" : `Dispatch stored ${id}`))
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await rig.atTheMod()
    const command = rig.delivery.enqueue(send(2), openDelivery)
    const key = `${messageId(2)}#1`
    await waitFor(async () => rig.state.command(key) === "queued", "the accepted queued command")
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    rig.shows()
    expect(await first).toBe(true)
    await settled()
    expect(rig.replies).toEqual([])
    expect(rig.state.command(key)).toBe("queued")
    press.withdraws()
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(2)] })
    expect(await command).toBe("withdrawn")
    await rig.state.idle()
    expect(rig.state.command(key)).toBe("queued")
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("the person's messages that wait in claude-envoy's own queue at a Stop are held, then withdrawn with it, and the rest go on", async () => {
  const rig = heldFirstWrite()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await rig.atTheMod()
    const waiting = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence), openDelivery))
    const issue = rig.delivery.enqueue(send(5, { issue: "CORE-1" }), openDelivery)
    const agent = rig.delivery.enqueue(send(6, { kind: "session" }), openDelivery)
    const notice = rig.delivery.notice("a notice of the plugin")
    await waitFor(async () => rig.accepted.length === 4, "all waiting Sends accepted")
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)

    rig.withdraws("a Stop withdrew it")
    await settled()
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.notices).toEqual([])
    press.withdraws(messageId(1), messageId(2))
    expect(await press.stop).toEqual({
      outcome: "stopped",
      withdrawn: [1, 2, 3, 4].map(messageId),
    })
    expect(await Promise.all([first, ...waiting])).toEqual([
      "withdrawn",
      "withdrawn",
      "withdrawn",
      "withdrawn",
    ])
    expect(await Promise.all([issue, agent, notice])).toEqual([true, true, undefined])
    expect(rig.notices).toEqual([
      expect.stringContaining("envelope text 5"),
      expect.stringContaining("envelope text 6"),
      "a notice of the plugin",
    ])
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.accepted).toEqual([1, 2, 3, 4].map(messageId))
    expect(rig.replies).toEqual([])
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-6", "event-5"])
  } finally {
    await rig.router.idle()
  }
})

test.each(["the turn had ended", "the Esc failed"] as const)(
  "the person's messages that wait in claude-envoy's own queue go on in order after a Stop that took nothing back, since %s",
  async (why) => {
    const rig = heldFirstWrite()
    try {
      const first = rig.delivery.enqueue(send(1), openDelivery)
      await rig.atTheMod()
      const waiting = [2, 3, 4].map((sequence) =>
        rig.delivery.enqueue(send(sequence), openDelivery),
      )
      await waitFor(async () => rig.accepted.length === 4, "all waiting Sends accepted")
      const mark = rig.delivery.markWaitingPersonMessages
      const failing = Promise.withResolvers<boolean>()
      const press =
        why === "the turn had ended"
          ? await pressStop(mark)
          : {
              stop: terminalStop({ mark, key: () => failing.promise }).stop.stopTurn(TURN),
              endsTurn: () => failing.reject(new Error("the pane went into copy mode")),
            }
      rig.shows()
      expect(await first).toBe(true)
      await settled()
      expect(rig.written).toEqual([messageId(1)])
      press.endsTurn()
      expect((await press.stop).outcome).toBe(
        why === "the turn had ended" ? "nothing" : "cannot_stop",
      )
      expect(await Promise.all(waiting)).toEqual([true, true, true])
      expect(rig.written).toEqual([1, 2, 3, 4].map(messageId))
    } finally {
      await rig.router.idle()
    }
  },
)

test("a Stop that names a message takes back both its attempt at the mod and its newer attempt behind it, with no reply", async () => {
  const rig = heldFirstWrite()
  try {
    const first = rig.delivery.enqueue(send(1, { mode: "aside" }), openDelivery)
    await rig.atTheMod()
    const second = rig.delivery.enqueue(send(1, { attempt: 2 }), openDelivery)
    await settled()
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    press.withdraws(messageId(1))
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await second).toBe("withdrawn")
    rig.withdraws("a Stop withdrew it")
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("the mod's withdrawal of a later attempt of a message a Stop named is refused with a reply, not passed over", async () => {
  const answers: ModCallResults["session.message"][] = [
    { as: "row", uuid: "row-first" },
    { as: "row", deny: "the person stopped the turn", withdrawn: true },
  ]
  const rig = admissionRig(async () => [], undefined, {
    write: async () => answers.shift() ?? { as: "row", deny: "a third write" },
  })
  try {
    expect(await rig.delivery.enqueue(send(1), openDelivery)).toBe(true)
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    press.withdraws(messageId(1))
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await rig.delivery.enqueue(send(1, { attempt: 2 }), openDelivery)).toBe("refused")
    expect(rig.replies).toEqual([
      { id: messageId(1), error: expect.stringMatching(/a Stop withdrew it/) },
    ])
  } finally {
    await rig.router.idle()
  }
})

test("a message that the mod withdraws with no Stop of this session is answered on Dispatch with the mod's reason", async () => {
  const rig = heldFirstWrite()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await rig.atTheMod()
    const reason = "the person stopped the turn"
    rig.withdraws(reason)
    expect(await first).toBe("refused")
    expect(rig.replies).toEqual([{ id: messageId(1), error: expect.stringContaining(reason) }])
    expect(rig.delivery.inbox()).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("a withdrawal that arrives before the Stop's own answer waits for that answer, which names it", async () => {
  const rig = heldFirstWrite()
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await rig.atTheMod()
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    rig.withdraws("a Stop withdrew it")
    await settled()
    expect(first.settled).toBeUndefined()
    press.withdraws(messageId(1))
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    await waitFor(async () => first.settled !== undefined, "the message's end")
    expect(first.settled).toEqual({ value: "withdrawn" })
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("each Stop is logged with its session, path, turn, outcome, withdrawn ids and time", async () => {
  const terminal = terminalStop()
  const stop = terminal.stop.stopTurn(TURN)
  const { token } = await waitSettled("the mod's withdrawal reservation", terminal.armed)
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [messageId(9)] } })
  await stop
  expect(terminal.logs).toHaveLength(1)
  const line = terminal.logs[0] ?? ""
  expect(line.startsWith("envoy-channel: stop ")).toBe(true)
  expect(JSON.parse(line.slice("envoy-channel: stop ".length))).toEqual({
    session: SESSION,
    path: "tmux",
    turn: TURN,
    outcome: "stopped",
    withdrawn: [messageId(9)],
    ms: expect.any(Number),
  })
})

test("the 101st queued person's message is refused before acceptance, a Stop names all 100, and the next Send goes on", async () => {
  const rig = heldFirstWrite()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await rig.atTheMod()
    const waiting = Array.from({ length: 99 }, (_, index) =>
      rig.delivery.enqueue(send(index + 2), openDelivery),
    )
    expect(await rig.delivery.enqueue(send(101), openDelivery)).toBe("refused")
    expect(rig.replies).toEqual([
      {
        id: messageId(101),
        error: expect.stringMatching(/100 queued messages.*send again.*space/i),
      },
    ])
    const all = Array.from({ length: 100 }, (_, index) => messageId(index + 1))
    await waitFor(async () => rig.accepted.length === 100, "all admitted messages accepted")
    expect(rig.accepted).toEqual(all)
    expect(rig.written).toEqual([messageId(1)])

    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    rig.withdraws("a Stop withdrew it")
    press.withdraws(messageId(1))
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: all })
    expect(await Promise.all([first, ...waiting])).not.toContain(true)
    expect(rig.delivery.inbox()).toEqual([])

    expect(await rig.delivery.enqueue(send(102), openDelivery)).toBe(true)
    expect(rig.written).toEqual([1, 102].map(messageId))
  } finally {
    await rig.router.idle()
  }
})

test("a closed relay's reservations neither refuse nor enter the next relay's Stop", async () => {
  const rig = heldFirstWrite()
  let open = true
  const oldRelay = { ...openDelivery, isOpen: () => open }
  try {
    const first = rig.delivery.enqueue(send(1), oldRelay)
    await rig.atTheMod()
    const returned = Promise.allSettled(
      Array.from({ length: 99 }, (_, index) => rig.delivery.enqueue(send(index + 2), oldRelay)),
    )
    await waitFor(async () => rig.accepted.length === 100, "the old relay's full queue")
    open = false
    const next = rig.delivery.enqueue(send(101), openDelivery)
    await waitFor(async () => rig.accepted.length === 101, "the next relay's early acceptance")
    const press = await pressStop(rig.delivery.markWaitingPersonMessages)
    press.withdraws()
    expect(await press.stop).toEqual({ outcome: "stopped", withdrawn: [messageId(101)] })
    expect(await next).toBe("withdrawn")
    rig.shows()
    expect(await first).toBe(true)
    expect((await returned).every(({ status }) => status === "rejected")).toBe(true)
    expect(rig.replies).toEqual([])
    expect(rig.written).toEqual([messageId(1)])
  } finally {
    await rig.router.idle()
  }
})
