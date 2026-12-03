import { expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeStop } from "../src/claude-stop"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { createInboxNotifier } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { settled } from "./channel-session-harness"

restoreEnvironment(["TMUX", "TMUX_PANE"])
const scratch = temporaryDirectories("claude-stop")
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

async function bridge(beforeAccept?: (id: string) => Promise<void>) {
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
  const router = createUserTurnRouter({
    state: userTurnState(join(scratch(), "turns.json"), { handled: [], rows: [] }),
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
          if (beforeAccept !== undefined) await beforeAccept(id)
          return { message_id: id, body: `Dispatch stored ${id}`, delivery: "steer" }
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
    router: () => router,
    bridgeQueue: true,
    reply,
    stderr: (line) => logs.push(line),
  })
  return {
    accepted,
    delivery,
    logs,
    replies,
    requests,
    socketPath,
    stop,
    async next(index: number) {
      const request = requests[index]
      if (request !== undefined) return request
      const arrival = Promise.withResolvers<InboxRequest>()
      nextRequest.set(index, arrival.resolve)
      return arrival.promise
    },
    close() {
      for (const socket of sockets) socket.destroy()
      server.close()
    },
  }
}

function messageId(sequence: number): string {
  return `33000000-0000-4000-8000-${String(sequence).padStart(12, "0")}`
}

function send(
  sequence: number,
  { kind = "user", issue = null }: { kind?: "user" | "session"; issue?: string | null } = {},
) {
  const id = messageId(sequence)
  const body = `envelope text ${sequence}`
  const actor = { id: kind === "user" ? "alice" : "ses_peer", kind }
  return {
    subject: SUBJECT,
    raw: JSON.stringify({
      event_id: `event-${sequence}`,
      source: "dispatch",
      source_event_id: `source-${sequence}`,
      topic: SUBJECT,
      dedupe_key: `delivery-${sequence}`,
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
        delivery: { attempt: 1, mode: "steer" },
      }),
    }),
  }
}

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
    rig.close()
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
    rig.close()
  }
})

test("a stop behind the bridge is written as a stop line and answered by its outcome", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const pending = stop.stopTurn(TURN)
    const request = await rig.next(0)
    expect(request.line).toEqual({ kind: "stop", id: expect.any(String), turn: TURN })
    request.answer({ ok: true, outcome: "nothing" })
    expect(await pending).toEqual({ outcome: "nothing" })
  } finally {
    rig.close()
  }
})

test("a second stop of a turn gets the first's answer", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const first = stop.stopTurn(TURN)
    const request = await rig.next(0)
    const second = stop.stopTurn(TURN)
    expect(second).toBe(first)
    request.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await Promise.all([first, second])).toEqual([
      { outcome: "stopped", withdrawn: [] },
      { outcome: "stopped", withdrawn: [] },
    ])
    expect(rig.requests.map(({ line }) => line.turn)).toEqual([TURN])
  } finally {
    rig.close()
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
    const sent = rig.delivery.enqueue(send(1))
    await acceptance.promise
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await sent).toBe(false)
    release.resolve()
    const notice = rig.delivery.notice("non-person message")
    const next = await rig.next(1)
    expect(next.line.content).toBe("non-person message")
    next.answer({ ok: true })
    await notice
  } finally {
    release.resolve()
    rig.close()
  }
})

test("the person's messages waiting in claude-envoy's own queue when the stop came are held, then withdrawn with it", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1))
    const active = await rig.next(0)
    const waiting = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence)))
    const issue = rig.delivery.enqueue(send(5, { issue: "CORE-1" }))
    const agent = rig.delivery.enqueue(send(6, { kind: "session" }))
    const notice = rig.delivery.notice("non-human phase notice")
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)

    active.answer({ ok: false, code: "withdrawn" })
    expect(await first).toBe(false)
    await settled()
    expect(rig.requests).toHaveLength(2)
    expect(rig.accepted).toEqual([messageId(1)])
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1), messageId(2)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [1, 2, 3, 4].map(messageId),
    })
    expect(await Promise.all(waiting)).toEqual([false, false, false])

    for (const [index, id] of [[2, "event-5"], [3, "event-6"]] as const) {
      const request = await rig.next(index)
      expect(request.line.id).toBe(id)
      expect(request.line.message).toBeUndefined()
      request.answer({ ok: true })
    }
    const phase = await rig.next(4)
    expect(phase.line.content).toBe("non-human phase notice")
    expect(phase.line.message).toBeUndefined()
    phase.answer({ ok: true })
    expect(await Promise.all([issue, agent, notice])).toEqual([true, true, undefined])
    expect(rig.accepted).toEqual([messageId(1)])
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-6", "event-5"])
  } finally {
    rig.close()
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
      const first = rig.delivery.enqueue(send(1))
      const active = await rig.next(0)
      const waiting = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence)))
      const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      active.answer({ ok: true })
      expect(await first).toBe(true)
      await settled()
      expect(rig.requests).toHaveLength(2)
      stop.answer(answer)
      expect((await interrupted).outcome).toBe(answer.outcome === "nothing" ? "nothing" : "cannot_stop")
      for (const sequence of [2, 3, 4]) {
        const request = await rig.next(sequence)
        expect(request.line.message).toBe(messageId(sequence))
        request.answer({ ok: true })
      }
      expect(await Promise.all(waiting)).toEqual([true, true, true])
    } finally {
      rig.close()
    }
  }
})

test("a message that arrives after the stop is not withdrawn", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1))
    const active = await rig.next(0)
    const before = rig.delivery.enqueue(send(2))
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    const after = rig.delivery.enqueue(send(3))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await interrupted).toEqual({ outcome: "stopped", withdrawn: [messageId(1), messageId(2)] })
    expect(await before).toBe(false)
    active.answer({ ok: false, code: "withdrawn" })
    expect(await first).toBe(false)
    const next = await rig.next(2)
    expect(next.line).toMatchObject({ content: `Dispatch stored ${messageId(3)}`, message: messageId(3) })
    next.answer({ ok: true })
    expect(await after).toBe(true)
  } finally {
    rig.close()
  }
})

test("a stop the bridge answers not_taken, or does not answer by 3.5 s, is answered cannot_stop with its reason, keeps the turn stoppable, and is logged", async () => {
  const rig = await bridge()
  jest.useFakeTimers()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    for (const [index, answers] of [true, false].entries()) {
      const pending = stop.stopTurn(TURN)
      const request = await rig.next(index)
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
    // A timeout closed the stop socket and did not cache its answer; a later press can work.
    const retried = stop.stopTurn(TURN)
    const request = await rig.next(2)
    request.answer({ ok: true, outcome: "nothing" })
    expect(await retried).toEqual({ outcome: "nothing" })
  } finally {
    jest.useRealTimers()
    rig.close()
  }
}, 10_000)

test("each stop is logged with its session, path, turn, outcome, withdrawn ids and time", async () => {
  const rig = await bridge()
  try {
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const request = await rig.next(0)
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
    rig.close()
  }
})

test("the bridge refuses the 101st queued person message before acceptance, names all 100 on Stop, and accepts the next Send", async () => {
  const rig = await bridge()
  try {
    const taken = rig.delivery.enqueue(send(201))
    const accepted = await rig.next(0)
    accepted.answer({ ok: true })
    expect(await taken).toBe(true)
    const refusal = rig.delivery.enqueue(send(202))
    const rejected = await rig.next(1)
    rejected.answer({ ok: false, error: "Claude Code did not take the delivery" })
    await expect(refusal).rejects.toThrow("Claude Code did not take")

    const first = rig.delivery.enqueue(send(1))
    const active = await rig.next(2)
    const waiting = Array.from({ length: 99 }, (_, index) => rig.delivery.enqueue(send(index + 2)))
    expect(await rig.delivery.enqueue(send(101))).toBe(false)
    expect(rig.replies).toEqual([
      { id: messageId(101), error: expect.stringMatching(/100 queued messages.*send again.*space/i) },
    ])
    expect(rig.requests).toHaveLength(3)
    expect(rig.accepted).toEqual([201, 202, 1].map(messageId))

    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(3)
    active.answer({ ok: false, code: "withdrawn" })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await pending).toEqual({
      outcome: "stopped",
      withdrawn: Array.from({ length: 100 }, (_, index) => messageId(index + 1)),
    })
    expect(await Promise.all([first, ...waiting])).not.toContain(true)
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-201"])

    const after = rig.delivery.enqueue(send(102))
    const next = await rig.next(4)
    expect(next.line.message).toBe(messageId(102))
    next.answer({ ok: true })
    expect(await after).toBe(true)
    expect(rig.accepted).toEqual([201, 202, 1, 102].map(messageId))
  } finally {
    rig.close()
  }
})
