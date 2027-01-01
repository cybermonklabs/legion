import { expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { clockDelay, type NativeClock } from "@legion/envoy-client/native/clock"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import type {
  ModCallArguments,
  ModCallName,
  ModCallResults,
  ModWithdrawal,
} from "../hooks/mod-protocol"
import { createClaudeStop, type StopQueueMark } from "../src/claude-stop"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { createInboxNotifier } from "../src/legion-inbox"
import { type ModStopEvent, type ModStopSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TmuxPaneInput } from "../src/session-title"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery, settled, waitFor } from "./channel-session-harness"
import { NO_TRANSCRIPT } from "./no-transcript"

restoreEnvironment(["TMUX", "TMUX_PANE"])
const prefix = "claude-stop"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("claude-stop.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
const SUBJECT = legacyAgentSubject(SESSION)
const TURN = "bridge-turn"

interface Request {
  readonly id: string
  readonly kind?: string
  readonly turn?: string
  readonly content?: string
  readonly message?: string
}

async function bridge(beforeAccept?: (id: string) => Promise<void> | Promise<string | undefined>) {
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
  const stop = (inboxSocket: string | undefined, stopSocket: string | undefined) =>
    createClaudeStop({
      inboxSocket,
      stopSocket,
      sessionId: () => SESSION,
      log: (line) => logs.push(line),
      markWaiting: delivery.markWaitingPersonMessages,
    })
  const logs: string[] = []
  const accepted: string[] = []
  const replies: { id: string; error?: string }[] = []
  const notifier = createInboxNotifier(socketPath)
  const reply: UserTurnRouterOptions["reply"] = async (delivery, result) => {
    replies.push({ id: delivery.id, ...result })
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
    session: modSession({
      link: {
        connected: () => false,
        request: async () => {
          throw new Error("a bridge turn must not use the mod")
        },
      },
      warn: () => undefined,
    }),
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (id: string) => {
          accepted.push(id)
          const body = await beforeAccept?.(id)
          return { message_id: id, body: body ?? `Dispatch stored ${id}`, delivery: "steer" }
        },
      }) as unknown as DispatchClient,
    reply,
    inbox: notifier.notification,
    warn: (line) => logs.push(line),
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
  })
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, process.cwd()),
    notifier,
    routing: () => ({ router, state }),
    bridgeQueue: true,
    reply,
    stderr: (line) => logs.push(line),
  })
  return {
    accepted,
    delivery,
    logs,
    notifier,
    replies,
    requests,
    socketPath,
    state,
    stop,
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
      await state.idle()
    },
  }
}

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

test("Stop withdraws a person message still waiting for Dispatch acceptance", async () => {
  const acceptance = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const rig = await bridge(async () => {
    acceptance.resolve()
    await release.promise
  })
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    await waitSettled("the delivery reaching Dispatch's acceptance", acceptance.promise)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(0))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await sent).toBe("withdrawn")
    release.resolve()
    const notice = rig.delivery.notice("non-person message")
    const next = await waitSettled("the notice at the bridge", rig.next(1))
    expect(next.line.content).toBe("non-person message")
    next.answer({ ok: true })
    await notice
  } finally {
    release.resolve()
    await rig.close()
  }
})

test("Stop holds an accepted slash command until its atomic host handoff, then withdraws it", async () => {
  const rig = await bridge(async (id) => (id === messageId(2) ? "/compact" : undefined))
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const command = rig.delivery.enqueue(send(2), openDelivery)
    const key = `${messageId(2)}#1`
    await waitFor(async () => rig.state.command(key) === "queued", "the accepted queued command")
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    active.answer({ ok: true })
    expect(await first).toBe(true)
    await settled()
    expect(rig.replies).toEqual([])
    expect(rig.state.command(key)).toBe("queued")
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [messageId(2)] })
    expect(await command).toBe("withdrawn")
    await rig.state.idle()
    expect(rig.state.command(key)).toBe("queued")
    expect(rig.requests).toHaveLength(2)
    expect(rig.replies).toEqual([])
  } finally {
    await rig.close()
  }
})

test("the person's messages waiting in claude-envoy's own queue when the stop came are held, then withdrawn with it", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const waiting = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence), openDelivery))
    const issue = rig.delivery.enqueue(send(5, { issue: "CORE-1" }), openDelivery)
    const agent = rig.delivery.enqueue(send(6, { kind: "session" }), openDelivery)
    const notice = rig.delivery.notice("non-human phase notice")
    await waitFor(
      async () => rig.accepted.length === 4,
      "all waiting Sends accepted before host writes",
    )
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))

    active.answer({ ok: false, code: "withdrawn" })
    await settled()
    expect(rig.requests).toHaveLength(2)
    expect(rig.accepted).toEqual([1, 2, 3, 4].map(messageId))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1), messageId(2)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [1, 2, 3, 4].map(messageId),
    })
    expect(await Promise.all(waiting)).toEqual(["withdrawn", "withdrawn", "withdrawn"])
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])

    for (const [index, id] of [
      [2, "event-5"],
      [3, "event-6"],
    ] as const) {
      const request = await waitSettled(`${id}'s delivery at the bridge`, rig.next(index))
      expect(request.line.id).toBe(id)
      expect(request.line.message).toBeUndefined()
      request.answer({ ok: true })
    }
    const phase = await waitSettled("the phase notice at the bridge", rig.next(4))
    expect(phase.line.content).toBe("non-human phase notice")
    expect(phase.line.message).toBeUndefined()
    phase.answer({ ok: true })
    expect(await Promise.all([issue, agent, notice])).toEqual([true, true, undefined])
    expect(rig.accepted).toEqual([1, 2, 3, 4].map(messageId))
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-6", "event-5"])
  } finally {
    await rig.close()
  }
})

test("they go on in order when there was nothing to stop, or the stop did not take", async () => {
  for (const answer of [
    { ok: true, outcome: "nothing" },
    { ok: true, outcome: "not_taken" },
    { ok: false, error: "Claude Code has exited" },
  ]) {
    const rig = await bridge()
    try {
      const first = rig.delivery.enqueue(send(1), openDelivery)
      const active = await waitSettled("the first delivery at the bridge", rig.next(0))
      const waiting = [2, 3, 4].map((sequence) =>
        rig.delivery.enqueue(send(sequence), openDelivery),
      )
      const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await waitSettled("the stop line at the bridge", rig.next(1))
      active.answer({ ok: true })
      expect(await first).toBe(true)
      await settled()
      expect(rig.requests).toHaveLength(2)
      stop.answer(answer)
      expect((await interrupted).outcome).toBe(
        answer.outcome === "nothing" ? "nothing" : "cannot_stop",
      )
      for (const sequence of [2, 3, 4]) {
        const request = await waitSettled(
          `message ${sequence}'s delivery at the bridge`,
          rig.next(sequence),
        )
        expect(request.line.message).toBe(messageId(sequence))
        request.answer({ ok: true })
      }
      expect(await Promise.all(waiting)).toEqual([true, true, true])
    } finally {
      await rig.close()
    }
  }
})

test("a message that arrives after the stop is not withdrawn", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const before = rig.delivery.enqueue(send(2), openDelivery)
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    const after = rig.delivery.enqueue(send(3), openDelivery)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1), messageId(2)],
    })
    expect(await before).toBe("withdrawn")
    active.answer({ ok: false, code: "withdrawn" })
    expect(await first).toBe("withdrawn")
    const next = await waitSettled("message 3's delivery at the bridge", rig.next(2))
    expect(next.line).toMatchObject({
      content: `Dispatch stored ${messageId(3)}`,
      message: messageId(3),
    })
    next.answer({ ok: true })
    expect(await after).toBe(true)
  } finally {
    await rig.close()
  }
})

test("a Stop that names a message takes back both its attempt open at the bridge and its newer attempt waiting behind it, with no reply", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1, { mode: "aside" }), openDelivery)
    const active = await waitSettled("attempt 1 at the bridge", rig.next(0))
    const second = rig.delivery.enqueue(send(1, { attempt: 2 }), openDelivery)
    await settled()
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await interrupted).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await second).toBe("withdrawn")
    active.answer({ ok: false, code: "withdrawn" })
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])
  } finally {
    await rig.close()
  }
})

test("the bridge's withdrawal of a later attempt of a message a Stop named is refused with a reply, not passed over", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const taken = await waitSettled("attempt 1 at the bridge", rig.next(0))
    taken.answer({ ok: true })
    expect(await first).toBe(true)
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await interrupted).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    const next = rig.delivery.enqueue(send(1, { attempt: 2 }), openDelivery)
    const second = await waitSettled("attempt 2 at the bridge", rig.next(2))
    expect(second.line.message).toBe(messageId(1))
    second.answer({ ok: false, code: "withdrawn" })
    expect(await next).toBe("refused")
    expect(rig.replies).toEqual([
      { id: messageId(1), error: expect.stringMatching(/the Legion bridge withdrew it/) },
    ])
  } finally {
    await rig.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a stop the bridge answers not_taken, or does not answer by 3.5 s, is answered cannot_stop with its reason, keeps the turn stoppable, and is logged", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    for (const [index, answers] of [true, false].entries()) {
      const began = performance.now()
      const pending = stop.stopTurn(TURN)
      const request = await waitSettled(`stop line ${index + 1} at the bridge`, rig.next(index))
      expect(rig.logs).toHaveLength(index)
      if (answers) request.answer({ ok: true, outcome: "not_taken" })
      expect(await waitSettled("the bridge stop outcome", pending)).toMatchObject({
        outcome: "cannot_stop",
        reason: expect.stringContaining("the turn runs on"),
      })
      if (!answers) expect(Math.round(performance.now() - began)).toBeGreaterThanOrEqual(3_500)
      expect(stop.capability.stoppable).toBe(true)
      expect(rig.logs[index]).toContain('"outcome":"not_taken"')
    }
    const retried = stop.stopTurn(TURN)
    const request = await waitSettled("the retried stop line at the bridge", rig.next(2))
    request.answer({ ok: true, outcome: "nothing" })
    expect(await retried).toEqual({ outcome: "nothing" })
  } finally {
    await rig.close()
  }
})

test("a delivery the bridge withdraws after this server gave up on its stop at 3.5 s is answered on Dispatch with the bridge's reason", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    await waitSettled("the unanswered stop line at the bridge", rig.next(1))
    expect(await waitSettled("the bridge stop giving up", pending)).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringContaining("the turn runs on"),
    })
    const reason = `withdrawn by a stop of turn ${TURN}`
    active.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await first).toBe("refused")
    expect(rig.replies).toEqual([{ id: messageId(1), error: expect.stringContaining(reason) }])
    expect(rig.delivery.inbox()).toEqual([])
  } finally {
    await rig.close()
  }
})

test("a delivery a stop line of another client withdrew is answered on Dispatch with the bridge's reason", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const reason = `withdrawn by a stop of turn ${TURN}`
    active.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await first).toBe("refused")
    expect(rig.replies).toEqual([{ id: messageId(1), error: expect.stringContaining(reason) }])
  } finally {
    await rig.close()
  }
})

test("a withdrawal that arrives before this server's stop answers waits for that answer, which names it", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    active.answer({ ok: false, code: "withdrawn", error: `withdrawn by a stop of turn ${TURN}` })
    const behind = rig.notifier.notification({ content: "behind the withdrawal" })
    const line = await waitSettled("the line behind the withdrawal at the bridge", rig.next(2))
    line.answer({ ok: true })
    expect(await behind).toBe("taken")
    let settledEarly = false
    void first.then(() => {
      settledEarly = true
    })
    await settled()
    expect(settledEarly).toBe(false)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await pending).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])
  } finally {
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

test("the bridge refuses the 101st queued person message before acceptance, names all 100 on Stop, and accepts the next Send", async () => {
  const rig = await bridge()
  try {
    const taken = rig.delivery.enqueue(send(201), openDelivery)
    const accepted = await waitSettled("message 201's delivery at the bridge", rig.next(0))
    accepted.answer({ ok: true })
    expect(await taken).toBe(true)
    const refusal = rig.delivery.enqueue(send(202), openDelivery)
    const rejected = await waitSettled("message 202's delivery at the bridge", rig.next(1))
    rejected.answer({ ok: false, error: "Claude Code did not take the delivery" })
    await expect(refusal).rejects.toThrow("Claude Code did not take")

    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await waitSettled("message 1's delivery at the bridge", rig.next(2))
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
    expect(rig.requests).toHaveLength(3)
    await waitFor(
      async () => rig.accepted.length === 102,
      "all admitted messages accepted without host writes",
    )
    expect(rig.accepted).toEqual(
      [201, 202, ...Array.from({ length: 100 }, (_, i) => i + 1)].map(messageId),
    )

    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(3))
    active.answer({ ok: false, code: "withdrawn" })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await pending).toEqual({
      outcome: "stopped",
      withdrawn: Array.from({ length: 100 }, (_, index) => messageId(index + 1)),
    })
    expect(await Promise.all([first, ...waiting])).not.toContain(true)
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-201"])

    const after = rig.delivery.enqueue(send(102), openDelivery)
    const next = await waitSettled("message 102's delivery at the bridge", rig.next(4))
    expect(next.line.message).toBe(messageId(102))
    next.answer({ ok: true })
    expect(await after).toBe(true)
    expect(rig.accepted).toEqual(
      [201, 202, ...Array.from({ length: 100 }, (_, i) => i + 1), 102].map(messageId),
    )
  } finally {
    await rig.close()
  }
})

test("a closed relay's reservations neither refuse nor enter the next relay's Stop snapshot", async () => {
  const rig = await bridge()
  let open = true
  const oldRelay = { ...openDelivery, isOpen: () => open }
  try {
    const first = rig.delivery.enqueue(send(1), oldRelay)
    const active = await waitSettled("the first delivery at the bridge", rig.next(0))
    const waiting = Array.from({ length: 99 }, (_, index) =>
      rig.delivery.enqueue(send(index + 2), oldRelay),
    )
    const returned = Promise.allSettled(waiting)
    await waitFor(async () => rig.accepted.length === 100, "the old relay's full queue")
    open = false
    const next = rig.delivery.enqueue(send(101), openDelivery)
    await waitFor(async () => rig.accepted.length === 101, "the next relay's early acceptance")
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await waitSettled("the stop line at the bridge", rig.next(1))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [messageId(101)] })
    expect(await next).toBe("withdrawn")
    active.answer({ ok: true })
    expect(await first).toBe(true)
    expect((await returned).every(({ status }) => status === "rejected")).toBe(true)
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(2)
  } finally {
    await rig.close()
  }
})

function terminalStop(
  input: {
    readonly clock?: NativeClock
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
    ...(input.clock === undefined ? {} : { clock: input.clock }),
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
  const clock = manualClock({ start: 0 })
  const terminal = terminalStop({ clock: clock.scope("terminal") })
  const stop = terminal.stop.stopTurn(TURN)
  await waitSettled("the guarded Esc reaching submission", terminal.keyed)
  await clock.advance(2_999)
  expect(terminal.cancellations).toEqual([])
  expect(terminal.logs).toEqual([])
  await clock.advance(3_000)
  expect(await waitSettled("the terminal stop timing out", stop)).toMatchObject({
    outcome: "cannot_stop",
    reason: expect.stringContaining("runs on"),
  })
  expect(terminal.keys).toEqual(["Escape"])
  expect(terminal.logs[0]).toContain('"outcome":"not_taken"')
  const { token } = await waitSettled(
    "the mod accepting the withdrawal reservation",
    terminal.armed,
  )
  expect(terminal.cancellations).toEqual([token])
  expect(terminal.cancelBounds).toEqual([1_000])
})

test("a withdrawal the mod committed before the deadline, whose note lands after the timer, answers the stop stopped", async () => {
  const clock = manualClock({ start: 0 })
  const cancelled = Promise.withResolvers<void>()
  const committing = Promise.withResolvers<ModWithdrawal | undefined>()
  const finishes: (readonly string[] | undefined)[] = []
  const terminal = terminalStop({
    clock: clock.scope("terminal"),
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
  try {
    await waitSettled("the guarded Esc reaching submission", terminal.keyed)
    const { token } = await waitSettled(
      "the mod accepting the withdrawal reservation",
      terminal.armed,
    )
    await clock.advance(3_000)
    await waitSettled("the cancel after the Stop deadline", cancelled.promise)
    expect(terminal.cancelBounds).toEqual([1_000])
    expect(finishes).toEqual([])
    committing.resolve({ token, withdrawn: [messageId(11)] })
    expect(await stop).toEqual({ outcome: "stopped", withdrawn: [messageId(11), messageId(12)] })
    expect(finishes).toEqual([[messageId(11)]])
    expect(terminal.keys).toEqual(["Escape"])
    expect(terminal.logs).toHaveLength(1)
    expect(terminal.logs[0]).toContain('"outcome":"stopped"')
  } finally {
    committing.resolve(undefined)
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
  const clock = manualClock({ start: 0 })
  const cancelled = Promise.withResolvers<void>()
  const late = terminalStop({
    clock: clock.scope("terminal"),
    mark,
    cancel: async (cancelToken) => {
      cancelled.resolve()
      return { token: cancelToken, withdrawn: [], error: reason }
    },
  })
  const lateStop = late.stop.stopTurn(TURN)
  await waitSettled("the guarded Esc reaching submission", late.keyed)
  await clock.advance(3_000)
  await waitSettled("the late cancel", cancelled.promise)
  expect(await lateStop).toEqual({ outcome: "cannot_stop", reason })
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
    const checked = Promise.withResolvers<void>()
    const abort = new AbortController()
    const finishes: boolean[] = []
    let session = SESSION
    let writes = 0
    const clock = manualClock({ start: 0 })
    try {
      const terminal = terminalStop({
        clock: clock.scope("terminal"),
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
          try {
            if (!current()) return false
            beforeWrite()
            writes += 1
            throw new Error("stale Esc reached submission")
          } finally {
            checked.resolve()
          }
        },
      })
      const stopped = terminal.stop.stopTurn(TURN)
      await waitSettled("withdrawal readiness reaching the held key boundary", checking.promise)
      if (change === "turn") terminal.move("next-turn")
      if (change === "state") {
        terminal.reportState({ interactive: true, idle: false, turnId: "next-turn", unread: [] })
      }
      if (change === "session") session = "another-session"
      if (change === "abort") abort.abort()
      if (change === "deadline") await clock.advance(3_000)
      if (change === "aborted-completion") {
        const { token } = await waitSettled(
          "the mod accepting the withdrawal reservation",
          terminal.armed,
        )
        terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [messageId(10)] } })
      }
      resume.resolve()
      await waitSettled("the key rechecking the reservation", checked.promise)
      expect(await stopped).toMatchObject({
        outcome: change === "deadline" ? "cannot_stop" : "nothing",
      })
      expect(terminal.arms).toHaveLength(1)
      const reservation = await waitSettled(
        "the mod accepting the withdrawal reservation",
        terminal.armed,
      )
      expect(terminal.cancellations).toEqual([reservation.token])
      expect(writes).toBe(0)
      expect(finishes).toEqual([false])
    } finally {
      resume.resolve()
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

function stateReads(
  answer: (read: number) => Promise<ModCallResults["session.state"]>,
  stateRetryClock?: NativeClock,
) {
  const reads: (number | undefined)[] = []
  let linked = true
  const session = modSession({
    ...(stateRetryClock === undefined ? {} : { stateRetryClock }),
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

test("a state read the mod does not answer keeps the Stop it allowed, and reads again with a doubled bound while the mod is linked", async () => {
  const clock = manualClock({ start: 0 })
  const rig = stateReads(unansweredState, clock.scope("mod"))
  try {
    rig.session.observe({
      kind: "hello",
      sessionId: SESSION,
      claudeVersion: "2.1.300",
      interactive: true,
    })
    rig.session.observe({ kind: "turn-start", turnId: TURN })
    await until("Stop allowed", () => rig.stop.capability.stoppable)
    rig.session.refreshStopState()
    rig.session.refreshStopState()
    await settled()
    expect(rig.reads).toEqual([1_000, 1_000])
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    await clock.advance(999)
    expect(rig.reads).toEqual([1_000, 1_000])
    await clock.advance(1_000)
    expect(rig.reads).toEqual([1_000, 1_000, 2_000])
    await clock.advance(61_000)
    expect(rig.reads).toEqual([1_000, 1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000])
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.turns.at(-1)).toEqual({ running: true, turn: TURN })
    rig.unlink()
    const read = rig.reads.length
    await clock.advance(121_000)
    expect(rig.reads).toHaveLength(read)
  } finally {
    rig.unlink()
  }
})

test("a session with no earlier answer reads the mod's state again until it answers, and then allows Stop", async () => {
  const clock = manualClock({ start: 0 })
  const rig = stateReads(
    (read) => (read < 3 ? unansweredState() : Promise.resolve(RUNNING)),
    clock.scope("mod"),
  )
  try {
    rig.session.refreshStopState()
    await clock.advance(3_000)
    await until("Stop allowed", () => rig.stop.capability.stoppable)
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.turns.at(-1)).toEqual({ running: true, turn: TURN })
    expect(rig.reads).toEqual([1_000, 2_000, 4_000])
  } finally {
    rig.unlink()
  }
})

test("the wait before the mod's state is read again does not hold the process open", async () => {
  const clock = manualClock({ start: 0 })
  const rig = stateReads(unansweredState, clock.scope("mod"))
  try {
    rig.session.refreshStopState()
    const retry = await clock.armed("mod state retry", { owner: "mod/state-read", due: 1_000 })
    expect(retry.keepsAlive).toBe(false)
  } finally {
    rig.unlink()
  }
})

test("a state answer that a turn event overtook is read again, so Stop does not wait for a reconnect", async () => {
  const clock = manualClock({ start: 0 })
  const first = Promise.withResolvers<ModCallResults["session.state"]>()
  const rig = stateReads(
    (read) => (read === 1 ? first.promise : Promise.resolve(RUNNING)),
    clock.scope("mod"),
  )
  try {
    rig.session.refreshStopState()
    rig.session.observe({ kind: "turn-start", turnId: TURN })
    first.resolve(RUNNING)
    await clock.advance(1_000)
    await until("Stop allowed", () => rig.stop.capability.stoppable)
    expect(rig.stop.capability).toEqual({ stoppable: true, path: "tmux" })
    expect(rig.reads).toEqual([1_000, 2_000])
  } finally {
    rig.unlink()
  }
})

test("an answer to a state read that a newer refresh superseded is not reported", async () => {
  const older = Promise.withResolvers<ModCallResults["session.state"]>()
  const rig = stateReads((read) => (read === 1 ? older.promise : Promise.resolve(RUNNING)))
  try {
    rig.session.refreshStopState()
    rig.session.refreshStopState()
    await until("Stop allowed", () => rig.stop.capability.stoppable)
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
  unreadRetryClock?: NativeClock,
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
        return { as: "row", uuid: `row-${message.messageId}` } as ModCallResults[N]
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
      notification: async ({ content }) => {
        notices.push(content)
      },
    },
    routing: () => ({ router, state }),
    unreadPersonMessages: (timeoutMs: number) => {
      reads.push(timeoutMs)
      return answer(reads.length, timeoutMs)
    },
    ...(unreadRetryClock === undefined ? {} : { unreadRetryClock }),
    reply,
    stderr: () => undefined,
  })
  return { delivery, router, reads, written, accepted, replies, notices }
}

async function unansweredUnread(clock: NativeClock, timeoutMs: number): Promise<never> {
  await clockDelay(clock, timeoutMs, { name: "unanswered unread state", owner: "state-request" })
  throw new Error("the mod did not answer session.state")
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
  const clock = manualClock({ start: 0 })
  const rig = admissionRig(
    (read, timeoutMs) => (read === 1 ? unansweredUnread(clock, timeoutMs) : Promise.resolve([])),
    undefined,
    clock.scope("admission"),
  )
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await until("the first unread-state request", () => rig.reads.length === 1)
    await clock.advance(999)
    expect(rig.reads).toEqual([1_000])
    expect(first.settled).toBeUndefined()
    await clock.advance(1_000)
    await until("message 1's delivery", () => first.settled !== undefined)
    expect(first.settled).toEqual({ value: true })
    expect(rig.reads).toEqual([1_000, 2_000])
    expect(rig.written).toEqual([messageId(1)])
    expect(rig.replies).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("a Stop takes back a Send whose admission still waits for the mod's state, without waiting for the read", async () => {
  const held = Promise.withResolvers<readonly string[]>()
  const rig = admissionRig(() => held.promise)
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await until("the first unread-state request", () => rig.reads.length === 1)
    const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
    const stop = terminal.stop.stopTurn(TURN)
    await waitSettled("the Esc while the admission's read is unanswered", terminal.keyed)
    const armed = await waitSettled("the mod's withdrawal reservation", terminal.armed)
    expect(armed.waiting).toEqual([])
    terminal.complete({
      stopReason: "aborted",
      stop: { token: armed.token, withdrawn: [...armed.waiting] },
    })
    expect(await waitSettled("the Stop completing while the read is held", stop)).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
    })
    expect(await waitSettled("the Send withdrawing while the read is held", first)).toBe(
      "withdrawn",
    )
    const behind = rig.delivery.notice("a notice behind the withdrawn Send")
    await waitSettled("the notice behind the withdrawn Send", behind)
    expect(rig.notices).toEqual(["a notice behind the withdrawn Send"])
    expect(rig.reads).toEqual([1_000])
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
    expect(rig.replies).toEqual([])
  } finally {
    held.resolve([])
    await rig.router.idle()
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
    const clock = manualClock({ start: 0 })
    const rig = admissionRig(
      (_read, timeoutMs) => unansweredUnread(clock, timeoutMs),
      undefined,
      clock.scope("admission"),
    )
    try {
      const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
      await until("the first unread-state request", () => rig.reads.length === 1)
      const mark = rig.delivery.markWaitingPersonMessages()
      await clock.advance(90_000)
      expect(rig.reads).toHaveLength(6)
      expect(first.settled).toBeUndefined()
      expect(rig.replies).toEqual([])
      expect(mark.finish(stopped)).toEqual(stopped ?? [])
      await until("message 1's outcome", () => first.settled !== undefined)
      expect(first.settled).toEqual({ value: outcome })
      expect(rig.replies).toEqual([...replies])
      expect(rig.written).toEqual([])
    } finally {
      await rig.router.idle()
    }
  },
)

test("a redelivery of a Send that a Stop took back while it waited for its admission is not delivered", async () => {
  const held = Promise.withResolvers<readonly string[]>()
  const rig = admissionRig((read) => (read === 1 ? held.promise : Promise.resolve([])))
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    await until("the first unread-state request", () => rig.reads.length === 1)
    const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
    const stop = terminal.stop.stopTurn(TURN)
    const armed = await waitSettled("the mod's withdrawal reservation", terminal.armed)
    terminal.complete({
      stopReason: "aborted",
      stop: { token: armed.token, withdrawn: [...armed.waiting] },
    })
    expect(await waitSettled("the Stop completing while the read is held", stop)).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
    })
    expect(await waitSettled("the first Send withdrawing", first)).toBe("withdrawn")
    const again = rig.delivery.enqueue(send(1), openDelivery)
    expect(await waitSettled("the same attempt being refused again", again)).toBe("withdrawn")
    expect(rig.reads).toEqual([1_000])
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
    expect(rig.replies).toEqual([])
  } finally {
    held.resolve([])
    await rig.router.idle()
  }
})

test.each([
  ["Use Send instead: attempt 2 of a withdrawn Aside, as a Send", "aside", 1, 2],
  ["Retry: attempt 2 in the same mode", "steer", 1, 2],
  ["Send again: a new message with the same words", "steer", 2, 1],
] as const)(
  "after a Stop takes back a Send that waited for its admission, the person's next send runs (%s)",
  async (_button, firstMode, nextSequence, nextAttempt) => {
    const clock = manualClock({ start: 0 })
    const rig = admissionRig(
      (read, timeoutMs) => (read === 1 ? unansweredUnread(clock, timeoutMs) : Promise.resolve([])),
      undefined,
      clock.scope("admission"),
    )
    try {
      const first = rig.delivery.enqueue(send(1, { mode: firstMode }), openDelivery)
      await until("the first unread-state request", () => rig.reads.length === 1)
      const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
      const stop = terminal.stop.stopTurn(TURN)
      const armed = await waitSettled("the mod's withdrawal reservation", terminal.armed)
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
      await clock.advance(1_000)
      await until("the next Send's outcome", () => next.settled !== undefined)
      expect(next.settled).toEqual({ value: true })
      expect(rig.accepted).toEqual([messageId(nextSequence)])
      expect(rig.written).toEqual([messageId(nextSequence)])
      const again = outcomeOf(rig.delivery.enqueue(send(1, { mode: firstMode }), openDelivery))
      await until("attempt 1's redelivery", () => again.settled !== undefined)
      expect(again.settled).toEqual({ value: "withdrawn" })
      expect(rig.written).toEqual([messageId(nextSequence)])
      expect(rig.replies).toEqual([])
    } finally {
      await rig.router.idle()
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
    const held = Promise.withResolvers<readonly string[]>()
    const rig = admissionRig(() => held.promise)
    try {
      const waiting = outcomeOf(rig.delivery.enqueue(send(101), openDelivery))
      await until("the first unread-state request", () => rig.reads.length === 1)
      const terminal = terminalStop({ mark: rig.delivery.markWaitingPersonMessages })
      const stop = terminal.stop.stopTurn(TURN)
      const armed = await waitSettled("the mod's withdrawal reservation", terminal.armed)
      const queued = Array.from({ length: rows }, (_, index) => messageId(index + 1))
      terminal.complete({
        stopReason: "aborted",
        stop: { token: armed.token, withdrawn: [...queued, ...armed.waiting] },
      })
      expect(await stop).toEqual({
        outcome: "stopped",
        withdrawn: outcome === "withdrawn" ? [...queued, messageId(101)] : queued,
      })
      await until("message 101's outcome", () => waiting.settled !== undefined)
      expect(waiting.settled).toEqual({ value: outcome })
      expect(rig.replies).toEqual([...replies])
      expect(rig.reads).toEqual([1_000])
      expect(rig.accepted).toEqual([])
      expect(rig.written).toEqual([])
    } finally {
      held.resolve([])
      await rig.router.idle()
    }
  },
)

test("a Send whose state reads the mod never answers is refused after the longest bound, and Dispatch's record says why", async () => {
  const clock = manualClock({ start: 0 })
  const rig = admissionRig(
    (_read, timeoutMs) => unansweredUnread(clock, timeoutMs),
    undefined,
    clock.scope("admission"),
  )
  try {
    const first = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
    await until("the first unread-state request", () => rig.reads.length === 1)
    await clock.advance(60_999)
    expect(first.settled).toBeUndefined()
    expect(rig.replies).toEqual([])
    await clock.advance(61_000)
    await until("message 1's refusal", () => first.settled !== undefined)
    expect(first.settled).toEqual({ value: "refused" })
    expect(rig.reads).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000])
    expect(rig.replies).toEqual([
      {
        id: messageId(1),
        error:
          "Claude Code did not run this message: the session did not report its waiting messages for over a minute. Send it again to run it.",
      },
    ])
    await clock.advance(181_000)
    expect(rig.reads).toHaveLength(6)
    expect(rig.accepted).toEqual([])
    expect(rig.written).toEqual([])
  } finally {
    await rig.router.idle()
  }
})

test("the wait before a Send's state read is read again does not hold the process open", async () => {
  const clock = manualClock({ start: 0 })
  const rig = admissionRig(
    () => Promise.reject(new Error("the mod is not linked")),
    undefined,
    clock.scope("admission"),
  )
  const delivery = outcomeOf(rig.delivery.enqueue(send(1), openDelivery))
  const retry = await clock.armed("unread state retry", {
    owner: "admission/unread-state",
    due: 1_000,
  })
  expect(retry.keepsAlive).toBe(false)
  const mark = rig.delivery.markWaitingPersonMessages()
  expect(mark.finish([messageId(1)])).toEqual([messageId(1)])
  await until("the Send's withdrawal", () => delivery.settled !== undefined)
  expect(delivery.settled).toEqual({ value: "withdrawn" })
  await until("the unread-state retry to be cancelled", () => clock.pending().length === 0)
})
