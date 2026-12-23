import { expect, jest, test } from "bun:test"
import { once } from "node:events"
import { mkdirSync, rmSync } from "node:fs"
import { rm } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  legacyAgentSubject,
  MOVED_ACCEPTED_SEND_REPLY,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { frameOwnsHandoff, STOP_ANSWER_WINDOW_MS } from "@legion/pi-shared/accept-user-turn"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type {
  ModCallArguments,
  ModCallName,
  ModCallResults,
  ModWithdrawal,
} from "../hooks/mod-protocol"
import { createClaudeStop, type StopQueueMark } from "../src/claude-stop"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import { createInboxNotifier } from "../src/legion-inbox"
import { type ModStopEvent, type ModStopSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TmuxPaneInput } from "../src/session-title"
import type { TakenMessage } from "../src/taken-messages"
import {
  bridgeWithdrewReply,
  createUserTurnRouter,
  HANDOFF_ROUTE_RECHECK_MS,
  NATIVE_WRITE_UNKNOWN_REPLY,
  STOP_WITHDREW_SEND,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import {
  readUserTurnState,
  UNKNOWN_SEND_BOUND_MS,
  type UnreadNativeRows,
  type UserTurnState,
  type UserTurnStateFile,
  userTurnState,
} from "../src/user-turn-state"
import {
  type ClosableDelivery,
  closableDelivery,
  liveRow,
  openDelivery,
  settled,
  waitFor,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"

restoreEnvironment(["TMUX", "TMUX_PANE"])
// Each bridge's inbox socket stands in for `legion claude-bridge`'s, which Go binds
// (packages/daemon/internal/claudebridge/inbox.go) and so holds to the 107 bytes a socket path holds
// on Linux (`socketPathRefusal`); Bun's own server binds past that. So it goes in a directory made
// under TMPDIR when its path fits there and under /tmp otherwise, which says so (`socketRoot`). The
// maker names a directory <prefix>-XXXXXX.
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
  readonly uuid?: string
  readonly turn?: string
  readonly content?: string
  readonly message?: string
  readonly wait_ms?: number
  readonly wait_start?: string
}

/** The bridge rig. `withdrawing`, where given, holds each withdrawal's record back from the
 *  session's turn state until `written` settles, saying `entered` as each one comes.
 *  `atWithdrawal`, where given, runs on the session's turn state as each withdrawal's record
 *  comes, just before the turn state takes it. With `receipts`, Dispatch answers each accept and
 *  each recovery with a pending write receipt, so the session holds a reservation of every Send
 *  it accepted. With `receiptBridge`, the bridge takes receipts (`createInboxNotifier`), and the
 *  session keeps a turn state of receipts; the receipts connection's own lines are not among
 *  `requests`. `recovered`, asked as each recovery comes, gives what Dispatch's recovery answer
 *  says beside that. `restored` is the turn state the server starts from, in `stateFile` where
 *  given, as a restarted server reads a file a server before it wrote. `nativeRows` is the
 *  restore's read of Claude Code's transcript: the user rows it found, or the read that failed,
 *  whose `read` each recovery pass makes again (`userTurnState`). `thread`, where given, is the
 *  attempts Dispatch's thread of a message holds (`DispatchClient.getMessageThread`). `now` is the
 *  clock the turn state times its withdrawals by. A card whose event cut its body is read whole
 *  from a Dispatch whose HTTP answer the rig holds back until the test sends it (`wholeRead`), and
 *  the card holds its place in claude-envoy's queue until then, as a card does while Dispatch is
 *  slow to answer that read. Dispatch holds the handoff of each accept pending where
 *  `handoffPending` says so of its message, and answers each handoff record as `handoff` says:
 *  undefined takes it, and an error refuses it; `handoffsAsked` lists the message of each record
 *  asked for, and `handoffsRecorded` each one taken. `retryAfter` is the router's retry timer of an
 *  owed handoff record. Each Stop's switch point passes only when the test passes it
 *  (`passSwitch`), in the order the Stops came, and `switchArmed` says whether a Stop's switch is
 *  still armed. */
async function bridge(
  beforeAccept?: (id: string) => Promise<void> | Promise<string | undefined>,
  withdrawing?: { readonly entered: () => void; readonly written: Promise<void> },
  options: {
    readonly receipts?: boolean
    readonly receiptBridge?: boolean
    readonly atWithdrawal?: (state: UserTurnState) => void
    readonly restored?: UserTurnStateFile
    readonly stateFile?: string
    readonly now?: () => number
    readonly recovered?: (id: string) => Readonly<Record<string, unknown>>
    readonly nativeRows?: ReadonlySet<string> | UnreadNativeRows
    readonly thread?: (id: string) => readonly number[]
    /** Waits inside each reply, after `replies` records its start. */
    readonly replying?: () => Promise<void>
    /** The bridge reads waiting lines (`INBOX_WAITING_VARIABLE` names its socket). */
    readonly waiting?: boolean
    /** Records each take the router records; none where not given. */
    readonly taken?: UserTurnRouterOptions["taken"]
    readonly handoffPending?: (id: string) => boolean
    readonly handoff?: (id: string) => Error | undefined
    readonly retryAfter?: UserTurnRouterOptions["retryAfter"]
  } = {},
) {
  const socketPath = join(scratch(), "inbox.sock")
  type InboxRequest = {
    line: Request
    answer: (answer: object) => void
    disconnect: () => void
    /** Whether the client closed the connection the line came on. */
    closed: () => boolean
  }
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
        if (line.kind === "receipts" || line.kind === "ack") continue
        const request: InboxRequest = {
          line,
          answer: (answer) => socket.write(`${JSON.stringify({ id: line.id, ...answer })}\n`),
          disconnect: () => socket.destroy(),
          closed: () => socket.destroyed || socket.readableEnded,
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
  const recoveries: string[] = []
  /** Each attempt whose write receipt the session posted, as `<message>#<attempt>`. */
  const written: string[] = []
  const handoffsAsked: string[] = []
  const handoffsRecorded: string[] = []
  const replies: { id: string; body?: string; error?: string }[] = []
  // A guarded bridge, whose guard variable names its own inbox.
  const notifier = createInboxNotifier(
    socketPath,
    socketPath,
    options.receiptBridge === true ? socketPath : undefined,
    options.waiting === true ? { waiting: socketPath } : {},
  )
  const reply: UserTurnRouterOptions["reply"] = async (delivery, result) => {
    replies.push({ id: delivery.id, ...result })
    await options.replying?.()
    return undefined
  }
  const stateFile = options.stateFile ?? join(scratch(), "turns.json")
  const recorded = userTurnState(
    stateFile,
    options.restored ?? { handled: [], commands: [], rows: [] },
    options.now,
    options.nativeRows,
    undefined,
    {
      receiptBridge: options.receiptBridge === true,
      warn: (text) => logs.push(`envoy-channel: ${text}\n`),
    },
  )
  const { atWithdrawal } = options
  let state = recorded
  if (withdrawing !== undefined) {
    state = {
      ...recorded,
      withdraw: async (key, reason) => {
        withdrawing.entered()
        await withdrawing.written
        await recorded.withdraw(key, reason)
      },
    }
  } else if (atWithdrawal !== undefined) {
    state = {
      ...recorded,
      withdraw: (key, reason) => {
        atWithdrawal(recorded)
        return recorded.withdraw(key, reason)
      },
    }
  }
  const router = createUserTurnRouter({
    taken: options.taken ?? (async () => undefined),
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
    dispatch: async () => {
      const stored = (id: string, body: string) => ({
        message_id: id,
        body,
        delivery: "steer",
        ...(options.receipts === true ? { write_receipt: "pending" } : {}),
        ...(options.handoffPending?.(id) === true ? { handoff: "pending" } : {}),
      })
      return withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => {
          accepted.push(id)
          const body = await beforeAccept?.(id)
          return stored(id, body ?? `Dispatch stored ${id}`)
        },
        recoverMessageDelivery: async (id: string) => {
          recoveries.push(id)
          return { ...stored(id, `Dispatch stored ${id}`), ...options.recovered?.(id) }
        },
        confirmMessageDeliveryWritten: async (id: string, attempt: number) => {
          written.push(`${id}#${attempt}`)
        },
        recordMessageDeliveryHandoff: async (id: string) => {
          handoffsAsked.push(id)
          const refusal = options.handoff?.(id)
          if (refusal !== undefined) throw refusal
          handoffsRecorded.push(id)
          return { ...stored(id, `Dispatch stored ${id}`), handoff: "recorded" }
        },
        ...(options.thread === undefined
          ? {}
          : {
              getMessageThread: async (id: string) => {
                const attempts = options.thread?.(id) ?? []
                return {
                  message: {
                    id,
                    deliveries: attempts.map((attempt) => ({ message_id: id, attempt })),
                  },
                  replies: [],
                }
              },
            }),
      } as unknown as DispatchClient)
    },
    reply,
    inbox: notifier,
    warn: (line) => logs.push(line),
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    ...(options.retryAfter === undefined ? {} : { retryAfter: options.retryAfter }),
  })
  type WholeRead = { readonly path: string; readonly answer: () => void }
  const wholeReads: WholeRead[] = []
  const nextWholeRead = new Map<number, (read: WholeRead) => void>()
  const wholeBodies = new DispatchClient(
    "https://dispatch.example",
    bearerCredential("token"),
    (async (input: string | URL | Request) => {
      const { pathname } = new URL(input instanceof Request ? input.url : input.toString())
      const id = pathname.split("/").at(-1) ?? ""
      const answered = Promise.withResolvers<void>()
      const read = { path: pathname, answer: () => answered.resolve() }
      const index = wholeReads.push(read) - 1
      nextWholeRead.get(index)?.(read)
      nextWholeRead.delete(index)
      await answered.promise
      return Response.json({
        message: {
          author: { id: "ses_peer", kind: "session" },
          body: `the whole body of ${id}`,
          broadcast_id: null,
          created_at: "2026-09-30T00:00:00Z",
          deleted_at: null,
          deleted_by: null,
          deliveries: [],
          edited_at: null,
          id,
          in_reply_to: null,
          issue_key: null,
          reply_block: null,
        },
        replies: [],
      })
    }) as typeof fetch,
  )
  /** Each Stop's switch point, in the order the Stops came, while it is armed. */
  const switches: { readonly passed: () => void; armed: boolean }[] = []
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, process.cwd()),
    notifier,
    routing: () => ({ router, state }),
    bridgeQueue: true,
    dispatch: async () => wholeBodies,
    reply,
    stderr: (line) => logs.push(line),
    stopAnswerSwitch: (passed) => {
      const point = { passed, armed: true }
      switches.push(point)
      return () => {
        point.armed = false
      }
    },
  })
  return {
    accepted,
    recoveries,
    written,
    handoffsAsked,
    handoffsRecorded,
    delivery,
    logs,
    notifier,
    replies,
    requests,
    router,
    socketPath,
    state,
    stateFile,
    stop,
    async next(index: number) {
      const request = requests[index]
      if (request !== undefined) return request
      const arrival = Promise.withResolvers<InboxRequest>()
      nextRequest.set(index, arrival.resolve)
      return arrival.promise
    },
    /** The `index`th read of a card's cut body whole that reached Dispatch, once it has. */
    async wholeRead(index: number) {
      const read = wholeReads[index]
      if (read !== undefined) return read
      const arrival = Promise.withResolvers<WholeRead>()
      nextWholeRead.set(index, arrival.resolve)
      return arrival.promise
    },
    /** Passes the switch point of the `index`th Stop, as its timer would: one disarmed stays. */
    passSwitch(index: number) {
      const point = switches[index]
      if (point === undefined) throw new Error(`no Stop ${index} armed a switch point`)
      if (point.armed) point.passed()
    },
    switchArmed: (index: number) => switches[index]?.armed === true,
    close() {
      for (const socket of sockets) socket.destroy()
      server.close()
    },
  }
}

function messageId(sequence: number): string {
  return `33000000-0000-4000-8000-${String(sequence).padStart(12, "0")}`
}

/** A Dispatch message frame to this session. `cut` is that its event carried only the first part
 *  of the body (`body_truncated`): claude-envoy reads the body whole before it writes the card. */
function send(
  sequence: number,
  {
    kind = "user",
    issue = null,
    attempt = 1,
    eventId = `event-${sequence}`,
    cut = false,
  }: {
    kind?: "user" | "session"
    issue?: string | null
    attempt?: number
    eventId?: string
    cut?: boolean
  } = {},
) {
  const id = messageId(sequence)
  const body = `envelope text ${sequence}`
  const actor = { id: kind === "user" ? "alice" : "ses_peer", kind }
  return {
    subject: SUBJECT,
    raw: JSON.stringify({
      event_id: eventId,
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
            ...(cut ? { body_truncated: true } : {}),
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id,
            in_reply_to: null,
            issue_key: issue,
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
        delivery: { attempt, mode: "steer" },
      }),
    }),
  }
}

/** An agent's message to this session whose event cut its body (`send`'s `cut`): its card holds
 *  its place in claude-envoy's own queue while the rig holds Dispatch's answer to the whole-body
 *  read (`wholeRead`), so each frame queued behind it waits in that queue, unwritten. */
function cutCard(sequence: number) {
  return send(sequence, { kind: "session", cut: true })
}

/** Has every save of the turn file `file` fail until the answer is called: a directory takes the
 *  file's path, and no save renames a file over it. Synchronous, so a step of the turn state's
 *  write queue can make it between two saves. */
function refuseSaves(file: string): () => Promise<void> {
  rmSync(file, { force: true })
  mkdirSync(file)
  return () => rm(file, { recursive: true })
}

/** Whether the session's stderr says that a save of a Stop's records failed
 *  (`UserTurnState.withdraw`). */
function stopSaveFailed(logs: readonly string[]): boolean {
  return logs.some((line) => line.startsWith("envoy-channel: could not save a Stop's records"))
}

/** `stopped`, the outcome of a Stop the test answers next, with whether it has come yet. */
function watched<T>(stopped: Promise<T>): { readonly outcome: Promise<T>; answered(): boolean } {
  let answered = false
  const outcome = stopped.then((value) => {
    answered = true
    return value
  })
  return { outcome, answered: () => answered }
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
    expect(request.line).toEqual({
      kind: "stop",
      id: expect.any(String),
      turn: TURN,
      wait_ms: 4_500,
    })
    request.answer({ ok: true, outcome: "nothing" })
    expect(await pending).toEqual({ outcome: "nothing" })
  } finally {
    rig.close()
  }
})

test("a bridge refusal or malformed stop outcome does not disable Stop", async () => {
  const rig = await bridge()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    const refused = stop.stopTurn(TURN)
    const refusal = await rig.next(0)
    refusal.answer({ ok: false, error: "malformed" })
    expect(await refused).toEqual({
      outcome: "cannot_stop",
      reason: "the Legion inbox refused the stop: malformed",
    })
    const invalid = stop.stopTurn(TURN)
    const malformed = await rig.next(1)
    malformed.answer({ ok: true, outcome: "stopped", withdrawn: [null] })
    expect(await invalid).toEqual({
      outcome: "cannot_stop",
      reason: "the Legion inbox answered the stop with an invalid outcome",
    })
    expect(stop.capability).toEqual({ stoppable: true, path: "bridge" })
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
      { outcome: "stopped", withdrawn: [], withdrawn_attempts: [] },
      { outcome: "stopped", withdrawn: [], withdrawn_attempts: [] },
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
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    await acceptance.promise
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
      withdrawn_attempts: [1],
    })
    expect(await sent).toBe("withdrawn")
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

// Dispatch marks Not run the messages a Stop's answer names, so the answer goes out only once the
// session's own record of each withdrawal is on disk: however slow that write, no restart after
// the answer can find the Send unrecorded and write it.
test("a Stop's answer waits until its withdrawal is on disk, however slow the record's write", async () => {
  const acceptance = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const entered = Promise.withResolvers<void>()
  const written = Promise.withResolvers<void>()
  const rig = await bridge(
    async () => {
      acceptance.resolve()
      await release.promise
    },
    { entered: entered.resolve, written: written.promise },
  )
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    await acceptance.promise
    let answered = false
    const stopped = rig
      .stop(rig.socketPath, rig.socketPath)
      .stopTurn(TURN)
      .then((outcome) => {
        answered = true
        return outcome
      })
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    await entered.promise
    await settled()
    expect(answered).toBe(false)
    written.resolve()
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
      withdrawn_attempts: [1],
    })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${messageId(1)}#1`, ""]])
    expect(await sent).toBe("withdrawn")
  } finally {
    release.resolve()
    written.resolve()
    rig.close()
  }
})

// A Stop names nothing of a Send whose line is still on its way to the bridge, and covers it while
// this process's write holds it, so that no frame hands it over after the Stop. The save of that
// cover fails: the cover stays in memory, and the save goes again on the turn file's write queue
// until one lands; only then does the Stop answer, with no error reply. The session then restarts,
// and the line on its way is lost with it: the restart reads the cover as the Stop's unknown mark,
// the frame that comes back hands the bridge nothing, and the cannot-tell reply comes at the Send's
// bound. Controls: a cover save whose failure only logs (`cover-save-logs`); a Stop that answers
// before its save lands (`stop-answers-unsaved`); a save that does not go again (`save-once`).
for (const receiptBridge of [false, true]) {
  test(`a Stop whose save of its cover fails answers once a later save lands, and the covered Send is handed over no more after a session restart, its cannot-tell reply at its bound (${receiptBridge ? "beside a bridge that takes receipts" : "where records are kept"})`, async () => {
    const id = messageId(1)
    const key = `${id}#1`
    const since = Date.now()
    let clock = since
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      receiptBridge,
      now: () => clock,
    })
    const sent = rig.delivery.enqueue(send(1), openDelivery).catch(() => undefined)
    let restored: UserTurnStateFile | undefined
    try {
      await rig.next(0)
      const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
      const stop = await rig.next(1)
      const allowSaves = refuseSaves(rig.stateFile)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
      await until(
        "the Stop's answer or its failed save",
        () => stopped.answered() || stopSaveFailed(rig.logs),
      )
      expect(stopped.answered()).toBe(false)
      expect(rig.state.coveredByStop(key)).toBe(true)
      await allowSaves()
      expect(await stopped.outcome).toEqual({
        outcome: "stopped",
        withdrawn: [],
        withdrawn_attempts: [],
      })
      expect(rig.replies).toEqual([])
      restored = await readUserTurnState(rig.stateFile)
    } finally {
      rig.close()
    }
    // The session restarts from the file this process saved, beside a bridge that lost the line on
    // its way; what this process does as it ends goes to no file the next one reads.
    await sent
    const resumed = await bridge(undefined, undefined, {
      receipts: true,
      receiptBridge,
      now: () => clock,
      restored,
    })
    const cannotTell = () =>
      resumed.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
    try {
      expect(resumed.state.leftUnknownByStop(key)).toBe(true)
      await sendAgain(resumed.requests, () => resumed.delivery.enqueue(send(1), openDelivery))
      expect(resumed.requests).toEqual([])
      clock = since + UNKNOWN_SEND_BOUND_MS - 1
      await resumed.router.recover()
      await resumed.router.idle()
      expect(cannotTell()).toBe(0)
      clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
      await resumed.router.recover()
      await resumed.router.idle()
      expect(cannotTell()).toBe(1)
      expect(resumed.requests).toEqual([])
    } finally {
      resumed.close()
    }
  })
}

// A restarted process holds a Send's reservation whose frame has not come back, and a Stop
// withdraws it by the session's own record. The save of that withdrawal fails: the withdrawal
// stays in memory while the save goes again on the turn file's write queue, so the frame that comes
// back meanwhile reads it and hands the bridge nothing, and the Stop names the Send once a save
// lands, with no error reply. Controls: a failed save that takes the withdrawal back
// (`save-takes-back`); a Stop that answers before its save lands (`stop-answers-unsaved`); a save
// that does not go again (`save-once`).
test("a Stop whose save of its withdrawal of a restored reservation fails keeps the withdrawal, so the frame coming back hands the bridge nothing, and names the Send once a later save lands", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: reservedAttempt(id, 1),
    nativeRows: new Set(),
  })
  try {
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(0)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    expect(rig.state.withdrawal(key)).toBe("")
    await sendAgain(rig.requests, () => rig.delivery.enqueue(send(1), openDelivery))
    expect(rig.requests).toHaveLength(1)
    await allowSaves()
    expect(await stopped.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [id],
      withdrawn_attempts: [1],
    })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[key, ""]])
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(1)
  } finally {
    rig.close()
  }
})

// Beside a bridge that takes receipts, the bridge refuses a Send's line having written nothing,
// and the frame goes back to the relay. A Stop withdraws the reservation by the session's own
// record. A save queued before the Stop's own takes its snapshot once the withdrawal is in memory,
// so it lands the withdrawal, and the Stop's own save then fails. The withdrawal stays in memory,
// so the frame that comes back hands the bridge nothing, and the Stop names the Send once a later
// save lands: the Send never runs, and its one answer is the Stop's, also after a restart.
// Controls: a failed save that takes the withdrawal back (`save-takes-back`); a Stop that answers
// before its save lands (`stop-answers-unsaved`); a save that does not go again (`save-once`).
test("beside a bridge that takes receipts, a Stop's withdrawal that an earlier save landed and whose own save then fails is kept, so the Send never runs, and the Stop names it once a later save lands", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  const stateFile = join(scratch(), "turns.json")
  let allowSaves: (() => Promise<void>) | undefined
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    receiptBridge: true,
    stateFile,
    atWithdrawal: (state) => {
      void state.queuedAtHost(`${messageId(2)}#1`)
      // A step of the write queue between that save and the Stop's own, which starts no command.
      void state.startCommand(
        `${messageId(3)}#1`,
        () => {
          allowSaves ??= refuseSaves(stateFile)
          return false
        },
        () => undefined,
      )
    },
  })
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    ;(await rig.next(0)).answer({ ok: false, error: "Claude Code did not take this delivery" })
    await sent.catch(() => undefined)
    expect(rig.router.canWithdraw(key)).toBe(true)
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(1)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    expect(rig.state.withdrawal(key)).toBe("")
    await sendAgain(rig.requests, () => rig.delivery.enqueue(send(1), openDelivery))
    expect(rig.requests).toHaveLength(2)
    await allowSaves?.()
    expect(await stopped.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [id],
      withdrawn_attempts: [1],
    })
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(2)
  } finally {
    rig.close()
  }
  const restarted = await bridge(undefined, undefined, {
    receipts: true,
    receiptBridge: true,
    restored: await readUserTurnState(stateFile),
    nativeRows: new Set(),
  })
  try {
    await restarted.router.recover()
    await restarted.router.idle()
    expect(restarted.state.withdrawal(key)).toBe("")
    expect(restarted.replies).toEqual([])
    expect(restarted.requests).toEqual([])
  } finally {
    restarted.close()
  }
})

// A Stop withdraws a restored reservation and names it. A second Stop while that Stop reply is
// owed leaves it out, since its scan of restored reservations skips one already withdrawn, and
// records no second withdrawal: the file keeps the first one's reason and time, so the window of
// the Stop answer that may name it never grows, and the Send's Stop reply posts once. Control: a
// later Stop that withdraws an already withdrawn reservation again (`stop-rescans-withdrawn`). The
// Stop that recorded a withdrawal reading canWithdraw yes while its reply is owed is the table
// test's cell ("a Stop's withdrawal whose reply is owed"); a withdrawal made again keeping the
// first one's time is the turn state's row ("a withdrawal made again after a restart keeps…").
test("a second Stop of a Send a first Stop withdrew while its answer is owed records no second withdrawal and posts one Stop reply", async () => {
  let clock = 1_000_000
  const id = messageId(1)
  const key = `${id}#1`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    now: () => clock,
    restored: {
      handled: [key],
      commands: [],
      rows: [],
      receipt_states: [[key, "reserved"]],
      attempts: [{ key, state: "reserved" }],
    },
  })
  try {
    const first = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(0)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await first).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    const recorded = await readUserTurnState(rig.stateFile)
    expect(recorded.withdrawn).toHaveLength(1)
    clock += 1_000
    const second = rig.stop(rig.socketPath, rig.socketPath).stopTurn("bridge-turn-2")
    ;(await rig.next(1)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await second).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    const saved = await readUserTurnState(rig.stateFile)
    expect(saved.withdrawn).toEqual(recorded.withdrawn)
    expect(saved.withdrawn_recorded_at).toEqual(recorded.withdrawn_recorded_at)
    clock += STOP_ANSWER_WINDOW_MS
    await rig.router.recover()
    await rig.router.recover()
    expect(rig.replies.filter(({ error }) => error === STOP_WITHDREW_SEND)).toEqual([
      expect.objectContaining({ id, error: STOP_WITHDREW_SEND }),
    ])
  } finally {
    rig.close()
  }
})

// A process before this one handed Send K to a guarded bridge and saved it `handed`, and the
// bridge still holds K's line; the restore's read of Claude Code's transcript holds no row of K.
// A Stop's bridge answers that it withdrew no line, as where its cancel ended with Claude Code
// starting K. Only the bridge's own answer withdraws a Send handed to it, so the Stop names
// nothing of K, and answers the person at once with K still owed; so does a second Stop. K's own
// row then lands, and the next pass posts K's write receipt once and records its take once, with
// no Stop's reply. Control: a Stop that withdraws a handed record by its own record
// (`stop-withdraws-handed-by-record`).
test("a Stop whose bridge answer leaves out a restored handed Send names nothing of it, nor does a second Stop, and its own row landing after gets one write receipt and one take", async () => {
  const id = messageId(410)
  const key = `${id}#1`
  const takes: TakenMessage[] = []
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: {
      handled: [key],
      commands: [],
      rows: [],
      receipt_states: [[key, "reserved"]],
      attempts: [{ key, state: "handed" }],
    },
    nativeRows: new Set(),
    taken: async (take) => {
      takes.push(take)
    },
  })
  try {
    for (const [index, turn] of [TURN, `${TURN}-2`].entries()) {
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(turn)
      ;(await rig.next(index)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
      expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
      expect(rig.state.withdrawal(key)).toBeUndefined()
    }
    rig.router.observe(liveRow(inboxAttemptUUID({ messageId: id, attempt: 1 })))
    await rig.router.recover()
    await rig.router.idle()
    expect(rig.written).toEqual([key])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: id }])
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

/** Sends a frame again (`again`), and waits until that frame ends or hands the bridge a line, which
 *  `requests` then holds: a frame that hands the Send over again waits for an answer no line of
 *  the row gives. */
async function sendAgain(
  requests: readonly unknown[],
  again: () => Promise<unknown>,
): Promise<void> {
  const before = requests.length
  let ended = false
  void again()
    .catch(() => undefined)
    .finally(() => {
      ended = true
    })
  await until("the frame sent again to end or hand the bridge a line", () => {
    return ended || requests.length > before
  })
}

// A Send whose line went to a guarded bridge on a connection that ended before the bridge answered
// it: the bridge read the line and keeps it, so it may still hand it to Claude Code, and the Send
// stays handed, no Stop's to withdraw by this session's own record. A Stop whose bridge withdrew no
// line names nothing of it and leaves it unknown, resting on its line's own row: its frame that
// comes back hands nothing over again, no pass inside its bound posts its cannot-tell reply, and the
// first pass past it posts one, since no answer of the bridge can come on that ended connection. Its
// own row then lands and supersedes that reply with one write receipt and one take. Controls: an
// unanswered line that puts the record back to reserved, which the Stop withdraws and names
// (`pane-unanswered-unhands`); a Stop that leaves the handed Send as it is, whose frame hands it
// over again (`stop-covers-nothing`); a mark whose reply the first pass after the Stop posts
// (`unknown-mark-posts-at-stop`).
test("a Send whose line's connection ended before the bridge answered is named by no Stop, its frame hands nothing over again, its cannot-tell reply comes at its bound, and its own row then gets one write receipt and one take", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  const takes: TakenMessage[] = []
  // The server stamps each frame's wait start from the wall clock, so the turn state's clock starts
  // there.
  let clock = Date.now()
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    now: () => clock,
    taken: async (take) => {
      takes.push(take)
    },
  })
  const cannotTell = () =>
    rig.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery).catch(() => undefined)
    ;(await rig.next(0)).disconnect()
    await sent
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(1)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    await sendAgain(rig.requests, () => rig.delivery.enqueue(send(1), openDelivery))
    expect(rig.requests).toHaveLength(2)
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS - 1_000
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(0)
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(1)
    rig.router.observe(liveRow(inboxAttemptUUID({ messageId: id, attempt: 1 })))
    await rig.router.recover()
    await rig.router.idle()
    expect(rig.written).toEqual([key])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: id }])
    expect(cannotTell()).toBe(1)
  } finally {
    rig.close()
  }
})

// A Stop comes while a guarded bridge still holds a Send's line unanswered, and withdrew no line.
// The Stop covers the Send while its write holds it. Its bound is the bridge's own: past 30 s from
// the Send's arrival no pass posts a cannot-tell reply while the bridge can still answer the line,
// and when the bridge answers it at its bound, transcript_unread, the next pass posts one, and none
// after. Control: the plugin's own clock ends the wait for the bridge's answer 30 s from the Send's
// arrival, so a pass posts the reply before the bridge answers (`held-send-clock-from-arrival`).
test("a Send a guarded bridge still holds at a Stop that names nothing of it gets its cannot-tell reply when the bridge answers its line at its bound, and none before", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  let clock = Date.now()
  const rig = await bridge(undefined, undefined, { receipts: true, now: () => clock })
  const cannotTell = () =>
    rig.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery).catch(() => undefined)
    const line = await rig.next(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(1)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    for (const _pass of [1, 2]) {
      await rig.router.recover()
      await rig.router.idle()
      expect(cannotTell()).toBe(0)
    }
    line.answer({ ok: false, code: "transcript_unread", error: "the bridge never wrote it" })
    await sent
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(1)
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(1)
    expect(rig.requests).toHaveLength(2)
  } finally {
    rig.close()
  }
})

// A Stop covers a Send whose line a guarded bridge still holds, and the line's connection then ends
// before the bridge answered it: the bridge may still hand the line to Claude Code, so the Send is
// left unknown, as the Stop that covered it leaves it, and its frame that comes back hands nothing
// over again. No answer of the bridge can come on the ended connection, so its cannot-tell reply
// comes from the first pass past its bound. Controls: a Stop that covers no Send a write still
// holds, so the ended connection leaves the Send handed and its frame hands it over again
// (`stop-covers-no-held-send`); a Stop that leaves every handed Send as it is
// (`stop-covers-nothing`); a mark whose reply the first pass after the Stop posts
// (`unknown-mark-posts-at-stop`).
test("a Send a Stop covered while a guarded bridge held its line, whose connection then ended unanswered, is never handed over again and gets its cannot-tell reply at its bound", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  let clock = Date.now()
  const rig = await bridge(undefined, undefined, { receipts: true, now: () => clock })
  const cannotTell = () =>
    rig.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery).catch(() => undefined)
    const line = await rig.next(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(1)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    line.disconnect()
    await sent
    expect(rig.state.withdrawal(key)).toBeUndefined()
    await sendAgain(rig.requests, () => rig.delivery.enqueue(send(1), openDelivery))
    expect(rig.requests).toHaveLength(2)
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(0)
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(1)
  } finally {
    rig.close()
  }
})

// A pane whose bridge took receipts answered attempt 1 of a message cannot-tell, transcript_unread,
// and watched it for the bridge's later line, which never came; the reply confirmed its receipt. The
// pane comes back beside a bridge that takes no receipts, whose session keeps records and no
// watches, and a Stop whose bridge answer withdrew a line of that message finds no candidate of it:
// the restore made the confirmed attempt no Stop's to withdraw, and dropped the watch, so the Stop
// names nothing, and attempt 1, which may have run, never reads Not run. Control: a record session
// that restores the watch, so the Stop takes it as the message's one candidate
// (`record-session-keeps-watches`).
test("a Stop of a message whose attempt a restored file of receipt states watched with neither row nor take, in a session that keeps records, names nothing", async () => {
  const id = messageId(1)
  const key = `${id}#1`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: {
      handled: [key],
      commands: [],
      rows: [],
      receipt_states: [[key, "confirmed"]],
      late_writes: [
        { key, uuid: inboxAttemptUUID({ messageId: id, attempt: 1 }), row: false, take: false },
      ],
    },
  })
  try {
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(0)).answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect((await readUserTurnState(rig.stateFile)).withdrawn ?? []).toEqual([])
    expect(rig.state.withdrawal(key)).toBeUndefined()
  } finally {
    rig.close()
  }
})

// The Stop names a Send only once the session's record of its withdrawal is on disk, since Dispatch
// marks Not run every message the answer names. A save of that record that fails goes again on the
// turn file's write queue until one lands, with the withdrawal kept meanwhile, so the frame, which
// has read it, never writes the Send: the Stop answers once the save lands, naming the Send, and no
// error reply is posted. Controls: a Stop that answers before its save lands
// (`stop-answers-unsaved`); a save that does not go again (`save-once`).
test("a Stop whose save of its withdrawal of a waiting Send fails names the Send once a later save lands, with no error reply", async () => {
  const acceptance = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const rig = await bridge(async () => {
    acceptance.resolve()
    await release.promise
  })
  try {
    const sent = rig.delivery.enqueue(send(1), openDelivery)
    await acceptance.promise
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(0)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    await allowSaves()
    expect(await stopped.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
      withdrawn_attempts: [1],
    })
    expect(await sent).toBe("withdrawn")
    release.resolve()
    // The next line the bridge is handed is this notice: the Send never reached it.
    const notice = rig.delivery.notice("non-person message")
    const next = await rig.next(1)
    expect(next.line.content).toBe("non-person message")
    next.answer({ ok: true })
    await notice
    expect(rig.replies).toEqual([])
  } finally {
    release.resolve()
    rig.close()
  }
})

test("Stop holds an accepted slash command until its atomic host handoff, then withdraws it", async () => {
  const rig = await bridge(async (id) => (id === messageId(2) ? "/compact" : undefined))
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const command = rig.delivery.enqueue(send(2), openDelivery)
    const key = `${messageId(2)}#1`
    await waitFor(async () => rig.state.command(key) === "queued", "the accepted queued command")
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    active.answer({ ok: true })
    expect(await first).toBe(true)
    await settled()
    expect(rig.replies).toEqual([])
    expect(rig.state.command(key)).toBe("queued")
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(2)],
      withdrawn_attempts: [1],
    })
    expect(await command).toBe("withdrawn")
    await rig.state.idle()
    expect(rig.state.command(key)).toBe("queued")
    expect(rig.requests).toHaveLength(2)
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

test("the person's messages waiting in claude-envoy's own queue when the stop came are held, then withdrawn with it", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    // The card behind it holds its place while Dispatch has not answered the read of its cut body,
    // so each frame queued after it waits in claude-envoy's own queue.
    const card = rig.delivery.enqueue(cutCard(7), openDelivery)
    const read = await rig.wholeRead(0)
    const waiting = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence), openDelivery))
    const issue = rig.delivery.enqueue(send(5, { issue: "CORE-1" }), openDelivery)
    const agent = rig.delivery.enqueue(send(6, { kind: "session" }), openDelivery)
    const notice = rig.delivery.notice("non-human phase notice")
    await waitFor(
      async () => rig.accepted.length === 4,
      "all waiting Sends accepted before host writes",
    )
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)

    active.answer({ ok: false, code: "withdrawn" })
    await settled()
    expect(rig.requests).toHaveLength(2)
    expect(rig.accepted).toEqual([1, 2, 3, 4].map(messageId))
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1), messageId(2)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [1, 2, 3, 4].map(messageId),
      withdrawn_attempts: [1, 1, 1, 1],
    })
    expect(await Promise.all(waiting)).toEqual(["withdrawn", "withdrawn", "withdrawn"])
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])

    read.answer()
    const cardLine = await rig.next(2)
    expect(cardLine.line).toMatchObject({
      id: "event-7",
      content: expect.stringContaining(`the whole body of ${messageId(7)}`),
    })
    cardLine.answer({ ok: true })
    for (const [index, id] of [
      [3, "event-5"],
      [4, "event-6"],
    ] as const) {
      const request = await rig.next(index)
      expect(request.line.id).toBe(id)
      expect(request.line.message).toBeUndefined()
      request.answer({ ok: true })
    }
    const phase = await rig.next(5)
    expect(phase.line.content).toBe("non-human phase notice")
    expect(phase.line.message).toBeUndefined()
    phase.answer({ ok: true })
    expect(await Promise.all([card, issue, agent, notice])).toEqual([true, true, true, undefined])
    expect(rig.accepted).toEqual([1, 2, 3, 4].map(messageId))
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual([
      "event-6",
      "event-5",
      "event-7",
    ])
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
      const first = rig.delivery.enqueue(send(1), openDelivery)
      const active = await rig.next(0)
      const card = rig.delivery.enqueue(cutCard(7), openDelivery)
      const read = await rig.wholeRead(0)
      const waiting = [2, 3, 4].map((sequence) =>
        rig.delivery.enqueue(send(sequence), openDelivery),
      )
      const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      active.answer({ ok: true })
      expect(await first).toBe(true)
      await settled()
      expect(rig.requests).toHaveLength(2)
      stop.answer(answer)
      expect((await interrupted).outcome).toBe(
        answer.outcome === "nothing" ? "nothing" : "cannot_stop",
      )
      read.answer()
      const cardLine = await rig.next(2)
      cardLine.answer({ ok: true })
      expect(await card).toBe(true)
      for (const sequence of [2, 3, 4]) {
        const request = await until(
          `Send ${sequence}'s line, which a Stop that did not take leaves in the queue`,
          () => rig.requests[sequence + 1],
        )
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
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const card = rig.delivery.enqueue(cutCard(7), openDelivery)
    const read = await rig.wholeRead(0)
    const before = rig.delivery.enqueue(send(2), openDelivery)
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    const after = rig.delivery.enqueue(send(3), openDelivery)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1), messageId(2)],
      withdrawn_attempts: [1, 1],
    })
    expect(await before).toBe("withdrawn")
    active.answer({ ok: false, code: "withdrawn" })
    expect(await first).toBe("withdrawn")
    read.answer()
    const cardLine = await rig.next(2)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    const next = await rig.next(3)
    expect(next.line).toMatchObject({
      content: `Dispatch stored ${messageId(3)}`,
      message: messageId(3),
    })
    next.answer({ ok: true })
    expect(await after).toBe(true)
  } finally {
    rig.close()
  }
})

// A person's slash command runs through the mod, in no order the bridge keeps, so behind a line the
// bridge has not answered it waits in claude-envoy's own queue for that line's first answer, as
// before the queue wrote lines ahead of their answers, and the plugin announces it to the bridge
// meanwhile: a waiting line on a connection of its own, naming its message and the start of its
// person's wait, which the bridge reports held. Once the line ahead is answered, the command
// starts, and its announcement ends with that connection.
test("a slash command behind a line the bridge has not answered waits, announced, for that line's answer, then starts and ends its announcement", async () => {
  const rig = await bridge(
    async (id) => (id === messageId(2) ? "/compact" : undefined),
    undefined,
    {
      waiting: true,
    },
  )
  let command: Promise<unknown> = Promise.resolve()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    command = rig.delivery.enqueue(send(2), openDelivery)
    void command.catch(() => undefined)
    const key = `${messageId(2)}#1`
    const announced = await rig.next(1)
    expect(announced.line).toMatchObject({ kind: "waiting", message: messageId(2) })
    expect(announced.line.wait_start).toEqual(expect.any(String))
    await settled()
    expect(rig.state.command(key)).toBe("queued")
    expect(announced.closed()).toBe(false)
    active.answer({ ok: true })
    expect(await first).toBe(true)
    await waitFor(
      async () => rig.state.command(key) !== "queued",
      "the command to start once the line ahead is answered",
    )
    await waitFor(async () => announced.closed(), "the command's announcement to end as it starts")
  } finally {
    rig.close()
    await command.catch(() => undefined)
  }
})

// A person's Send queued behind a slash command that waits in claude-envoy's own queue waits there
// too, its line unwritten, so the plugin announces it as it announces the command: a waiting line on
// a connection of its own, under the id and row ids its line will carry and the start of its own
// wait. Once the command starts, the Send's line goes to the bridge with those ids and that start,
// and the Send's announcement ends only once the bridge has answered that line, so the bridge holds
// the line before the announcement ends.
test("a Send queued behind a waiting slash command is announced under its line's ids until the bridge answers its line", async () => {
  const rig = await bridge(
    async (id) => (id === messageId(2) ? "/compact" : undefined),
    undefined,
    {
      waiting: true,
    },
  )
  let command: Promise<unknown> = Promise.resolve()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    command = rig.delivery.enqueue(send(2), openDelivery)
    void command.catch(() => undefined)
    const behind = rig.delivery.enqueue(send(3), openDelivery)
    const waitingOf = (sequence: number) =>
      rig.requests.find(
        ({ line }) => line.kind === "waiting" && line.message === messageId(sequence),
      )
    const lineOf = (sequence: number) =>
      rig.requests.find(
        ({ line }) => line.kind === undefined && line.message === messageId(sequence),
      )
    await waitFor(
      async () => waitingOf(3) !== undefined,
      "the Send behind the command to be announced",
    )
    const announced = waitingOf(3)
    expect(announced?.line).toMatchObject({
      id: messageId(3),
      uuid: inboxAttemptUUID({ messageId: messageId(3), attempt: 1 }),
      message: messageId(3),
      wait_start: expect.any(String),
    })
    await settled()
    expect(lineOf(3)).toBeUndefined()
    active.answer({ ok: true })
    expect(await first).toBe(true)
    await waitFor(async () => lineOf(3) !== undefined, "the Send's line once the command starts")
    const line = lineOf(3)
    expect(line?.line).toMatchObject({
      id: announced?.line.id,
      uuid: announced?.line.uuid,
      wait_start: announced?.line.wait_start,
    })
    await waitFor(
      async () => waitingOf(2)?.closed() === true,
      "the command's announcement to end as it starts",
    )
    expect(announced?.closed()).toBe(false)
    line?.answer({ ok: true })
    expect(await behind).toBe(true)
    await waitFor(
      async () => announced?.closed() === true,
      "the Send's announcement to end once the bridge answered its line",
    )
  } finally {
    rig.close()
    await command.catch(() => undefined)
  }
})

// A Stop withdraws a person's slash command that waits, announced, in claude-envoy's own queue, as
// it withdraws one that waits unannounced: the command never starts, and its announcement ends as
// its frame leaves the queue, so the bridge drops the held line it showed of it.
test("a Stop that withdraws a slash command waiting, announced, behind a line ends the command's announcement", async () => {
  const rig = await bridge(
    async (id) => (id === messageId(2) ? "/compact" : undefined),
    undefined,
    {
      waiting: true,
    },
  )
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const command = rig.delivery.enqueue(send(2), openDelivery)
    const key = `${messageId(2)}#1`
    const announced = await rig.next(1)
    expect(announced.line).toMatchObject({ kind: "waiting", message: messageId(2) })
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(2)
    active.answer({ ok: true })
    expect(await first).toBe(true)
    await settled()
    expect(rig.state.command(key)).toBe("queued")
    expect(announced.closed()).toBe(false)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(2)],
      withdrawn_attempts: [1],
    })
    expect(await command).toBe("withdrawn")
    await waitFor(async () => announced.closed(), "the withdrawn command's announcement to end")
    await rig.state.idle()
    expect(rig.state.command(key)).toBe("queued")
    expect(rig.requests).toHaveLength(3)
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

// The person's wait starts as claude-envoy takes the frame into its queue. A card whose event cut
// its body waits there while Dispatch is read for the whole body, and a Send queued behind it waits
// too: each line gives the start of its own frame's wait (`wait_start`), stamped before that read
// began, not when the line is written once Dispatch answers, so the bridge counts the wait the
// person sees.
test("a card whose cut body is read whole, and a Send queued behind it, give wait starts stamped as each was queued, before that read", async () => {
  const rig = await bridge()
  let card: Promise<unknown> = Promise.resolve()
  let behind: Promise<unknown> = Promise.resolve()
  try {
    const queuedFrom = Date.now()
    card = rig.delivery.enqueue(cutCard(8), openDelivery)
    void card.catch(() => undefined)
    behind = rig.delivery.enqueue(send(9), openDelivery)
    void behind.catch(() => undefined)
    const read = await rig.wholeRead(0)
    const asked = Date.now()
    await waitFor(async () => Date.now() > asked, "the clock to move past the read's start")
    read.answer()
    const cardLine = await rig.next(0)
    const sendLine = await rig.next(1)
    expect([cardLine.line.id, sendLine.line.message]).toEqual(["event-8", messageId(9)])
    for (const { line } of [cardLine, sendLine]) {
      const start = Date.parse(line.wait_start ?? "")
      expect(start).toBeGreaterThanOrEqual(queuedFrom)
      expect(start).toBeLessThanOrEqual(asked)
    }
    cardLine.answer({ ok: true })
    sendLine.answer({ ok: true })
    expect(await card).toBe(true)
    expect(await behind).toBe(true)
  } finally {
    rig.close()
    await card.catch(() => undefined)
    await behind.catch(() => undefined)
  }
})

// The pane hands the bridge each Send once the line before it is written, so the Sends behind the
// line a Stop stops are at the bridge, not in claude-envoy's own queue, when the Stop comes: the
// bridge withdraws them with that line and names them in its answer, and each frame settles
// withdrawn, with no reply. The issue's card, the agent's card and the phase notice behind them
// reach the bridge in their order too, and are taken.
test("a Stop that took withdraws and names the person's messages already at the bridge behind the line it stopped", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const behind = [2, 3, 4].map((sequence) => rig.delivery.enqueue(send(sequence), openDelivery))
    const issue = rig.delivery.enqueue(send(5, { issue: "CORE-1" }), openDelivery)
    const agent = rig.delivery.enqueue(send(6, { kind: "session" }), openDelivery)
    const notice = rig.delivery.notice("non-human phase notice")
    const lines = await Promise.all([0, 1, 2, 3, 4, 5, 6].map((index) => rig.next(index)))
    expect(lines.slice(0, 4).map(({ line }) => line.message)).toEqual([1, 2, 3, 4].map(messageId))
    expect(lines.slice(4, 6).map(({ line }) => [line.id, line.message])).toEqual([
      ["event-5", undefined],
      ["event-6", undefined],
    ])
    expect(lines[6]?.line.content).toBe("non-human phase notice")
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(7)
    for (const { answer } of lines.slice(0, 4)) {
      answer({ ok: false, code: "withdrawn", error: `withdrawn by a stop of turn ${TURN}` })
    }
    for (const { answer } of lines.slice(4)) answer({ ok: true })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [1, 2, 3, 4].map(messageId) })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [1, 2, 3, 4].map(messageId),
      withdrawn_attempts: [1, 1, 1, 1],
    })
    expect(await first).toBe("withdrawn")
    expect(await Promise.all(behind)).toEqual(["withdrawn", "withdrawn", "withdrawn"])
    expect(await Promise.all([issue, agent, notice])).toEqual([true, true, undefined])
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(8)
  } finally {
    rig.close()
  }
})

// The Sends behind the line a Stop stops are at the bridge when the Stop comes. Where there was
// nothing to stop, or the stop did not take, the bridge gives them back to its queue, and each goes
// to Claude Code once, in its order: the pane wrote each line once, and records no withdrawal.
test("the person's messages already at the bridge go on, each once and in order, when there was nothing to stop or the stop did not take", async () => {
  for (const answer of [
    { ok: true, outcome: "nothing" },
    { ok: true, outcome: "not_taken" },
    { ok: false, error: "Claude Code has exited" },
  ]) {
    const rig = await bridge()
    try {
      const sends = [1, 2, 3, 4].map((sequence) =>
        rig.delivery.enqueue(send(sequence), openDelivery),
      )
      const lines = await Promise.all([0, 1, 2, 3].map((index) => rig.next(index)))
      expect(lines.map(({ line }) => line.message)).toEqual([1, 2, 3, 4].map(messageId))
      const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(4)
      stop.answer(answer)
      expect((await interrupted).outcome).toBe(
        answer.outcome === "nothing" ? "nothing" : "cannot_stop",
      )
      for (const line of lines) line.answer({ ok: true })
      expect(await Promise.all(sends)).toEqual([true, true, true, true])
      expect(rig.requests).toHaveLength(5)
      expect(rig.state.withdrawnAttempts()).toEqual([])
    } finally {
      rig.close()
    }
  }
})

// A Send that reaches the bridge after the stop line is no part of what that Stop takes out: the
// Stop names only the Sends whose lines came before it, and the later Send goes on and is taken.
test("a message whose line reaches the bridge after the stop line is not withdrawn", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const before = rig.delivery.enqueue(send(2), openDelivery)
    const [active, beforeLine] = await Promise.all([rig.next(0), rig.next(1)])
    const interrupted = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(2)
    const after = rig.delivery.enqueue(send(3), openDelivery)
    const afterLine = await rig.next(3)
    expect(afterLine.line.message).toBe(messageId(3))
    const reason = `withdrawn by a stop of turn ${TURN}`
    active?.answer({ ok: false, code: "withdrawn", error: reason })
    beforeLine?.answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1), messageId(2)] })
    expect(await interrupted).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1), messageId(2)],
      withdrawn_attempts: [1, 1],
    })
    expect(await first).toBe("withdrawn")
    expect(await before).toBe("withdrawn")
    afterLine.answer({ ok: true })
    expect(await after).toBe(true)
    expect(rig.state.withdrawal(`${messageId(3)}#1`)).toBeUndefined()
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

// Partner of "the bridge refuses the 101st queued person message…" on the pipelined queue: the
// hundred Sends are at the bridge, each line unanswered, not in claude-envoy's own queue. They still
// hold their places against the queue's bound, so the 101st is refused before acceptance; the Stop
// names all 100 the bridge withdrew; and the next Send is accepted and handed over.
test("with 100 person messages' lines waiting at the bridge, the 101st is refused before acceptance, a Stop names all 100, and the next Send is accepted", async () => {
  const rig = await bridge()
  try {
    const ids = Array.from({ length: 100 }, (_, index) => messageId(index + 1))
    const sends = ids.map((_, index) => rig.delivery.enqueue(send(index + 1), openDelivery))
    const lines = await Promise.all(ids.map((_, index) => rig.next(index)))
    expect(lines.map(({ line }) => line.message)).toEqual(ids)
    expect(await rig.delivery.enqueue(send(101), openDelivery)).toBe("refused")
    expect(rig.replies).toEqual([
      {
        id: messageId(101),
        error: expect.stringMatching(/100 queued messages.*send again.*space/i),
      },
    ])
    expect(rig.accepted).toEqual(ids)
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(100)
    const reason = `withdrawn by a stop of turn ${TURN}`
    for (const { answer } of lines) answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: ids })
    expect(await pending).toEqual({
      outcome: "stopped",
      withdrawn: ids,
      withdrawn_attempts: Array(100).fill(1),
    })
    expect(await Promise.all(sends)).toEqual(Array(100).fill("withdrawn"))
    const after = rig.delivery.enqueue(send(102), openDelivery)
    const next = await rig.next(101)
    expect(next.line.message).toBe(messageId(102))
    next.answer({ ok: true })
    expect(await after).toBe(true)
    expect(rig.replies).toHaveLength(1)
  } finally {
    rig.close()
  }
})

// Partner of "a closed relay's reservations neither refuse nor enter the next relay's Stop
// snapshot" on the pipelined queue: the closed relay's hundred Sends are at the bridge, their lines
// unanswered, so none waits in claude-envoy's own queue for a Stop to take. Nor do they count
// against the next relay's queue bound: its Send is accepted and handed over, with no refusal. Its
// answer, which comes before the answers to the hundred lines ahead of it on that connection, is
// its own by its id.
test("a closed relay's Sends whose lines wait at the bridge do not refuse the next relay's Send, which is accepted and handed over", async () => {
  const rig = await bridge()
  let open = true
  const oldRelay = { ...openDelivery, isOpen: () => open }
  try {
    const old = Array.from({ length: 100 }, (_, index) =>
      rig.delivery.enqueue(send(index + 1), oldRelay),
    )
    const returned = Promise.allSettled(old)
    const lines = await Promise.all(old.map((_, index) => rig.next(index)))
    open = false
    const next = rig.delivery.enqueue(send(101), openDelivery)
    const line = await rig.next(100)
    expect(line.line.message).toBe(messageId(101))
    expect(rig.accepted).toHaveLength(101)
    expect(rig.replies).toEqual([])
    line.answer({ ok: true })
    expect(await next).toBe(true)
    for (const { answer } of lines) answer({ ok: true })
    await returned
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

// Partner of the rows whose relay closes on a Send waiting behind a card, on the pipelined queue:
// the Send's line goes to the bridge behind an earlier line the bridge has not answered, and its
// frame starts as that line is written, which ends what its relay's close would post. A relay that
// closes then posts no moved-Send reply, which would say the Send reaches the agent only if the
// session resumes, while the bridge holds its line; the bridge's answer settles the Send.
test("a relay that closes while its Send's line waits at the bridge behind an unanswered line posts no moved-Send reply, and the bridge's answer settles the Send", async () => {
  const rig = await bridge()
  let open = true
  let closeReply: ClosableDelivery["closeReply"]
  const relay = {
    isOpen: () => open,
    // The relay's own lifetime drops the close's reply once the frame starts (`deliverRelayed`).
    started: () => {
      closeReply = undefined
    },
    replyOnClose: (reply: NonNullable<typeof closeReply>) => {
      closeReply = reply
    },
  }
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const sent = rig.delivery.enqueue(send(2), relay)
    const line = await rig.next(1)
    expect(line.line.message).toBe(messageId(2))
    expect(closeReply).toBeUndefined()
    open = false
    active.answer({ ok: true })
    line.answer({ ok: true })
    expect(await Promise.all([first, sent])).toEqual([true, true])
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

// Partner of the restored-attempt Stops on the pipelined queue: the person's retry Z/8 of a
// restored Send Z/7 whose transcript read failed has its line at the bridge, unanswered, when the
// person presses Stop. The bridge withdraws the line, which the session records with the bridge's
// reason as that answer comes, and answers `stopped [Z]`: the Stop names Z/8 alone, whose frame
// still waits on its line, and leaves Z/7 unknown, as when Z/8 waited in claude-envoy's own queue:
// a withdrawal of Z/7 would show a Send that may have run as Not run.
test("a Stop the bridge answers for a message whose restored attempt's transcript read failed, beside a retry whose line waits at the bridge, withdraws and names the retry alone and leaves the restored attempt unknown", async () => {
  const id = messageId(385)
  const restoredKey = `${id}#7`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: reservedAttempt(id, 7),
    nativeRows: unreadTranscript([]),
    thread: () => [7, 8],
  })
  try {
    expect(rig.state.transcriptUnread(restoredKey)).toBe(true)
    const sent = rig.delivery.enqueue(send(385, { attempt: 8 }), openDelivery)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    const reason = `withdrawn by a stop of turn ${TURN}`
    line.answer({ ok: false, code: "withdrawn", error: reason })
    await waitFor(
      async () => rig.state.withdrawal(`${id}#8`) === reason,
      "the bridge's withdrawal of Z/8 recorded with its reason",
    )
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [8] })
    expect(await sent).toBe("withdrawn")
    const saved = await readUserTurnState(rig.stateFile)
    expect(saved.withdrawn).toEqual([[`${id}#8`, reason]])
    expect(saved.unknown_writes).toEqual([restoredKey])
    expect(rig.state.writeUnknown(restoredKey)).toBe(true)
    expect(rig.requests).toHaveLength(2)
  } finally {
    rig.close()
  }
})

// Partner of "a Stop that withdraws more Sends than its answer can name…" on the pipelined queue:
// both of the person's live Sends are at the bridge, their lines unanswered, beside the restored
// reservations. The bridge withdraws both and names them, and the answer names that many, the
// bridge's first; each withdrawal it leaves out is answered with the Stop's error reply at once.
test("a Stop whose bridge names Sends waiting at the bridge beside more restored reservations than its answer can name names that many, the bridge's first, and answers the rest with an error reply at once", async () => {
  const restored = Array.from({ length: AGENT_STREAM_LIMITS.withdrawnMessages }, (_, index) =>
    messageId(500 + index),
  )
  const keys = restored.map((id) => `${id}#1`)
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: {
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key): [string, "reserved"] => [key, "reserved"]),
      attempts: keys.map((key) => ({ key, state: "reserved" as const })),
    },
  })
  const reason = `withdrawn by a stop of turn ${TURN}`
  try {
    const sends = [303, 304].map((sequence) => rig.delivery.enqueue(send(sequence), openDelivery))
    const lines = await Promise.all([rig.next(0), rig.next(1)])
    expect(lines.map(({ line }) => line.message)).toEqual([messageId(303), messageId(304)])
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(2)
    for (const { answer } of lines) answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(303), messageId(304)] })
    const named = [messageId(303), messageId(304), ...restored.slice(0, -2)]
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: named,
      withdrawn_attempts: named.map(() => 1),
    })
    expect(await Promise.all(sends)).toEqual(["withdrawn", "withdrawn"])
    const unnamed = restored.slice(-2)
    await waitFor(
      async () => rig.replies.length >= unnamed.length,
      "the error replies of the withdrawals the answer left out",
    )
    expect(rig.replies).toEqual(
      unnamed.map((id) => expect.objectContaining({ id, error: STOP_WITHDREW_SEND })),
    )
    expect(rig.requests).toHaveLength(3)
  } finally {
    rig.close()
  }
})

test("a stop the bridge answers not_taken, or does not answer by 4.5 s, is answered cannot_stop with its reason, keeps the turn stoppable, and is logged", async () => {
  const rig = await bridge()
  jest.useFakeTimers()
  try {
    const stop = rig.stop(rig.socketPath, rig.socketPath)
    for (const [index, answers] of [true, false].entries()) {
      const pending = stop.stopTurn(TURN)
      const request = await rig.next(index)
      if (answers) request.answer({ ok: true, outcome: "not_taken" })
      else {
        jest.advanceTimersByTime(4_499)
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
})

test("a delivery the bridge withdraws after this server gave up on its stop at 4.5 s is answered on Dispatch with the bridge's reason", async () => {
  const rig = await bridge()
  jest.useFakeTimers()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    await rig.next(1)
    jest.advanceTimersByTime(4_500)
    expect(await pending).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringContaining("the turn runs on"),
    })
    // The bridge took the stop line late and its turn ended interrupted near its own bound, so
    // its `stopped` answer reached no one, and it withdraws the delivery all the same.
    const reason = `withdrawn by a stop of turn ${TURN}`
    active.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await first).toBe("refused")
    expect(rig.replies).toEqual([{ id: messageId(1), error: expect.stringContaining(reason) }])
    expect(rig.delivery.inbox()).toEqual([])
  } finally {
    jest.useRealTimers()
    rig.close()
  }
})

test("a delivery a stop line of another client withdrew is answered on Dispatch with the bridge's reason", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const reason = `withdrawn by a stop of turn ${TURN}`
    active.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await first).toBe("refused")
    expect(rig.replies).toEqual([{ id: messageId(1), error: expect.stringContaining(reason) }])
  } finally {
    rig.close()
  }
})

test("a withdrawal that arrives before this server's stop answers waits for that answer, which names it", async () => {
  const rig = await bridge()
  try {
    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(0)
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    active.answer({ ok: false, code: "withdrawn", error: `withdrawn by a stop of turn ${TURN}` })
    // A line behind the withdrawal on the same connection: once it is answered, the withdrawal
    // has arrived too.
    const behind = rig.notifier.notification({ content: "behind the withdrawal" })
    const line = await rig.next(2)
    line.answer({ ok: true })
    expect(await behind).toBe("taken")
    let settledEarly = false
    void first.then(() => {
      settledEarly = true
    })
    await settled()
    expect(settledEarly).toBe(false)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await pending).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(1)],
      withdrawn_attempts: [1],
    })
    expect(await first).toBe("withdrawn")
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

test("each stop is logged with its session, path, turn, outcome, withdrawn ids and time", async () => {
  const rig = await bridge()
  try {
    // The stop names a Send this server handed the bridge, which the bridge withdrew.
    const sent = rig.delivery.enqueue(send(9), openDelivery)
    const held = await rig.next(0)
    const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const request = await rig.next(1)
    held.answer({ ok: false, code: "withdrawn" })
    request.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(9)] })
    await pending
    expect(await sent).toBe("withdrawn")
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
    const taken = rig.delivery.enqueue(send(201), openDelivery)
    const accepted = await rig.next(0)
    accepted.answer({ ok: true })
    expect(await taken).toBe(true)
    const refusal = rig.delivery.enqueue(send(202), openDelivery)
    const rejected = await rig.next(1)
    rejected.answer({ ok: false, error: "Claude Code did not take the delivery" })
    await expect(refusal).rejects.toThrow("Claude Code did not take")

    const first = rig.delivery.enqueue(send(1), openDelivery)
    const active = await rig.next(2)
    const card = rig.delivery.enqueue(cutCard(203), openDelivery)
    const read = await rig.wholeRead(0)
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
    const stop = await rig.next(3)
    active.answer({ ok: false, code: "withdrawn" })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(1)] })
    expect(await pending).toEqual({
      outcome: "stopped",
      withdrawn: Array.from({ length: 100 }, (_, index) => messageId(index + 1)),
      withdrawn_attempts: Array(100).fill(1),
    })
    expect(await Promise.all([first, ...waiting])).not.toContain(true)
    expect(rig.delivery.inbox().map((entry) => entry.event_id)).toEqual(["event-201"])

    read.answer()
    const cardLine = await rig.next(4)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    const after = rig.delivery.enqueue(send(102), openDelivery)
    const next = await rig.next(5)
    expect(next.line.message).toBe(messageId(102))
    next.answer({ ok: true })
    expect(await after).toBe(true)
    expect(rig.accepted).toEqual(
      [201, 202, ...Array.from({ length: 100 }, (_, i) => i + 1), 102].map(messageId),
    )
  } finally {
    rig.close()
  }
})

test("a closed relay's reservations neither refuse nor enter the next relay's Stop snapshot", async () => {
  const rig = await bridge()
  let open = true
  const oldRelay = { ...openDelivery, isOpen: () => open }
  try {
    const first = rig.delivery.enqueue(send(1), oldRelay)
    const active = await rig.next(0)
    const card = rig.delivery.enqueue(cutCard(102), openDelivery)
    const read = await rig.wholeRead(0)
    const waiting = Array.from({ length: 99 }, (_, index) =>
      rig.delivery.enqueue(send(index + 2), oldRelay),
    )
    const returned = Promise.allSettled(waiting)
    await waitFor(async () => rig.accepted.length === 100, "the old relay's full queue")
    open = false
    const next = rig.delivery.enqueue(send(101), openDelivery)
    await waitFor(async () => rig.accepted.length === 101, "the next relay's early acceptance")
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(101)],
      withdrawn_attempts: [1],
    })
    expect(await next).toBe("withdrawn")
    active.answer({ ok: true })
    expect(await first).toBe(true)
    read.answer()
    const cardLine = await rig.next(2)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    expect((await returned).every(({ status }) => status === "rejected")).toBe(true)
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(3)
  } finally {
    rig.close()
  }
})

// The Legion bridge keeps no record of a Send it withdrew, so the Stop's answer names such a Send
// only once this server's own record of its withdrawal is on disk: Dispatch marks Not run every
// message the answer names. Where that answer never reaches Dispatch, and the Send's own line from
// the bridge is lost with this server, the server that starts next reads the withdrawal and when it
// was recorded, owes its answer once the Stop answer's window has passed, and hands the bridge
// nothing when a frame of the Send comes back.
test("a Send the bridge withdrew is named by the Stop only once its withdrawal is on disk, and after a lost answer and a restart is answered once the answer's window has passed and never handed over again", async () => {
  let clock = 1_000_000
  const written = Promise.withResolvers<void>()
  const id = messageId(301)
  const rig = await bridge(
    undefined,
    { entered: () => undefined, written: written.promise },
    { receipts: true, now: () => clock },
  )
  let sent: Promise<unknown> = Promise.resolve()
  try {
    sent = rig.delivery.enqueue(send(301), openDelivery)
    void sent.catch(() => undefined)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    let answered = false
    const stopped = rig
      .stop(rig.socketPath, rig.socketPath)
      .stopTurn(TURN)
      .then((outcome) => {
        answered = true
        return outcome
      })
    const stop = await rig.next(1)
    // The bridge names the Send it withdrew, and the Send's own line is never answered.
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    await settled()
    expect(answered).toBe(false)
    written.resolve()
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${id}#1`, ""]])
  } finally {
    written.resolve()
    rig.close()
  }
  // This server is gone with the Send's line, and the Stop's answer never reached Dispatch.
  await sent.catch(() => undefined)
  const resumed = await bridge(undefined, undefined, {
    receipts: true,
    restored: await readUserTurnState(rig.stateFile),
    stateFile: rig.stateFile,
    now: () => clock,
  })
  // The file keeps when the withdrawal was recorded: the resumed server waits out the Stop's
  // answer window from then before it owes the answer.
  clock += STOP_ANSWER_WINDOW_MS
  try {
    expect(await resumed.delivery.enqueue(send(301), openDelivery)).toBe("withdrawn")
    expect(resumed.recoveries).toEqual([id])
    expect(resumed.replies).toEqual([expect.objectContaining({ id, error: STOP_WITHDREW_SEND })])
    expect(resumed.requests).toEqual([])
  } finally {
    resumed.close()
  }
})

/** Runs a bridge server whose Send `sequence` the bridge withdrew from its line, with the bridge's
 *  reason, and whose Stop's answer then named it: the Send settles as withdrawn with no reply, and
 *  the turn file holds the withdrawal with that reason, recorded on `now`'s clock. The server is
 *  then gone; this resolves its turn file. */
async function namedBridgeWithdrawal(sequence: number, now: () => number): Promise<string> {
  const id = messageId(sequence)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const rig = await bridge(undefined, undefined, { receipts: true, now })
  try {
    const sent = rig.delivery.enqueue(send(sequence), openDelivery)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    line.answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    expect(await sent).toBe("withdrawn")
    expect(rig.replies).toEqual([])
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${id}#1`, reason]])
  } finally {
    rig.close()
  }
  return rig.stateFile
}

// A Send the bridge withdrew from its line, which the Stop's answer then named, settles in
// silence. The server that starts next reads the withdrawal back with the bridge's reason, and
// cannot know whether that answer reached Dispatch or is still on its way: a frame of the Send that
// comes back inside the Stop answer's window from the saved withdrawal posts nothing, neither the
// bridge's reason nor the Stop's error reply, and hands the bridge nothing. Once the window has
// passed, the frame's accept reads Dispatch's outcome: where Dispatch recorded the Stop's answer
// nothing is posted, and where it never did the Stop's error reply is posted once.
for (const dispatch of ["never records the Stop's answer", "records the Stop's answer"] as const) {
  const recorded = dispatch === "records the Stop's answer"
  test(`a restored bridge withdrawal the Stop named gets no reply from a frame inside the Stop answer's window, and ${recorded ? "none" : "the Stop's error reply once"} after it, where Dispatch ${dispatch}`, async () => {
    let clock = 1_000_000
    const sequence = recorded ? 321 : 320
    const id = messageId(sequence)
    const stateFile = await namedBridgeWithdrawal(sequence, () => clock)
    const resumed = await bridge(undefined, undefined, {
      receipts: true,
      restored: await readUserTurnState(stateFile),
      stateFile,
      now: () => clock,
      ...(recorded ? { recovered: () => ({ answered: true }) } : {}),
    })
    try {
      // Inside the window of the Stop's answer, which may still be on its way to Dispatch.
      clock += STOP_ANSWER_WINDOW_MS - 1
      const outcome = recorded ? true : "withdrawn"
      expect(await resumed.delivery.enqueue(send(sequence), openDelivery)).toBe(outcome)
      expect(resumed.recoveries).toEqual([id])
      expect(resumed.replies).toEqual([])
      expect(resumed.requests).toEqual([])
      // The window has passed.
      clock += 1
      expect(await resumed.delivery.enqueue(send(sequence), openDelivery)).toBe(outcome)
      expect(resumed.replies).toEqual(
        recorded ? [] : [expect.objectContaining({ id, error: STOP_WITHDREW_SEND })],
      )
      expect(resumed.requests).toEqual([])
    } finally {
      resumed.close()
    }
  })
}

// The window of the Stop's answer can pass while a frame's accept waits on Dispatch. The accept
// asked before the answer was owed, so it posts nothing; the frame then reads the restored
// withdrawal owed and, rather than post the bridge's reason, starts a recovery pass of the router.
// That pass reads Dispatch's outcome under the attempt's owner and posts the Stop's error reply
// once.
test("a frame of a restored bridge withdrawal whose Stop answer's window passes during its accept posts no bridge refusal, and a recovery pass posts the Stop's error reply once", async () => {
  let clock = 1_000_000
  const sequence = 322
  const id = messageId(sequence)
  const key = `${id}#1`
  const stateFile = await namedBridgeWithdrawal(sequence, () => clock)
  const resumed = await bridge(undefined, undefined, {
    receipts: true,
    restored: await readUserTurnState(stateFile),
    stateFile,
    now: () => clock,
    // Dispatch answers each recovery once the window of the Stop's answer has passed.
    recovered: () => {
      clock = Math.max(clock, 1_000_000 + STOP_ANSWER_WINDOW_MS)
      return {}
    },
  })
  try {
    expect(await resumed.delivery.enqueue(send(sequence), openDelivery)).toBe("withdrawn")
    await waitFor(
      async () => resumed.state.receiptConfirmed(key),
      "the recovery pass's Stop error reply",
    )
    expect(resumed.replies).toEqual([expect.objectContaining({ id, error: STOP_WITHDREW_SEND })])
    expect(resumed.recoveries).toEqual([id, id])
    expect(resumed.requests).toEqual([])
  } finally {
    resumed.close()
  }
})

// A Stop the bridge answers not_taken did not take, so the bridge gives back every Send it took
// out: it never answers their lines withdrawn, and answers each taken once it ran. The session
// records no withdrawal of such a Send and posts no reply for it, neither the Stop's error reply
// nor the bridge's reason, also once the Stop answer's window has passed, and the Send settles
// taken. Fed the answers a bridge before the release rule gave, the line withdrawn at its durable
// record and then the Stop not_taken, the session records the withdrawal of a Send that ran.
test("a Send a not_taken Stop gave back gets no withdrawal record and no reply", async () => {
  let clock = 1_000_000
  const id = messageId(330)
  const rig = await bridge(undefined, undefined, { receipts: true, now: () => clock })
  try {
    const sent = rig.delivery.enqueue(send(330), openDelivery)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    stop.answer({ ok: true, outcome: "not_taken" })
    expect(await stopped).toMatchObject({ outcome: "cannot_stop" })
    line.answer({ ok: true })
    const outcome = await sent
    clock += STOP_ANSWER_WINDOW_MS
    await settled()
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
    expect(rig.replies).toEqual([])
    expect(outcome).toBe(true)
  } finally {
    rig.close()
  }
})

// The bridge keeps no record of a Send it withdrew, so the Stop names it once this server's own
// record of the withdrawal is on disk. A save of that record that fails goes again until one lands,
// with the withdrawal kept meanwhile: the Stop names the Send then, and its frame settles in
// silence, with neither the bridge's reason nor the Stop's error reply. Controls: a Stop that
// answers before its save lands (`stop-answers-unsaved`); a save that does not go again
// (`save-once`).
test("a Send the bridge withdrew whose withdrawal's save fails is named by the Stop once a later save lands, and its frame settles with no reply", async () => {
  const id = messageId(302)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const rig = await bridge()
  try {
    const sent = rig.delivery.enqueue(send(302), openDelivery)
    const line = await rig.next(0)
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(1)
    const allowSaves = refuseSaves(rig.stateFile)
    line.answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    await allowSaves()
    expect(await stopped.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [id],
      withdrawn_attempts: [1],
    })
    expect(await sent).toBe("withdrawn")
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

/** A bridge rig whose Dispatch holds the accept of `waiting` until the answer is called, once
 *  `accepting` has said it began. */
async function bridgeHoldingAccept(waiting: string) {
  const accepting = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const rig = await bridge(
    async (id) => {
      if (id !== waiting) return undefined
      accepting.resolve()
      await release.promise
      return undefined
    },
    undefined,
    { receipts: true },
  )
  return { rig, accepting: accepting.promise, release: () => release.resolve() }
}

// Dispatch takes a Stop's answer only until its request + 5 s + 60 s and drops a later one in
// silence, so a Stop answers only before its switch point, a margin before that cutoff. Here the
// Stop's records are on disk only past it: the Stop sends no answer, and each Send it withdrew gets
// the Stop's error reply once, whether its frame or the recovery pass the Stop starts posts it,
// while the Send whose line is still on its way, which the Stop only covered, gets none and goes
// on as its line's answer says. No Send is handed over again. Control: a Stop that answers
// whenever its records land (`answers-past-switch`).
test("a Stop whose records are on disk only past its switch point sends no answer, and each Send it withdrew gets the Stop's error reply once, the covered Send none", async () => {
  const covered = messageId(321)
  const atBridge = messageId(322)
  const waiting = messageId(323)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const { rig, accepting, release } = await bridgeHoldingAccept(waiting)
  try {
    const coveredSent = rig.delivery.enqueue(send(321), openDelivery)
    const coveredLine = await rig.next(0)
    const atBridgeSent = rig.delivery.enqueue(send(322), openDelivery)
    const atBridgeLine = await rig.next(1)
    const waitingSent = rig.delivery.enqueue(send(323), openDelivery)
    await accepting
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(2)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [atBridge] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    expect(rig.state.coveredByStop(`${covered}#1`)).toBe(true)
    rig.passSwitch(0)
    await allowSaves()
    expect(await stopped.outcome).toEqual({ outcome: "late" })
    release()
    await waitingSent
    atBridgeLine.answer({ ok: false, code: "withdrawn", error: reason })
    await atBridgeSent
    coveredLine.answer({ ok: true })
    expect(await coveredSent).toBe(true)
    expect(rig.replies).toEqual([
      expect.objectContaining({ id: waiting, error: STOP_WITHDREW_SEND }),
      expect.objectContaining({ id: atBridge, error: STOP_WITHDREW_SEND }),
    ])
    expect(rig.requests).toHaveLength(3)
  } finally {
    release()
    rig.close()
  }
})

// Partner of the row above: the Stop's records are on disk before its switch point, so the Stop
// answers naming each Send it withdrew, its switch is disarmed, and no reply is posted. Control: a
// Stop that sends no answer whenever a save of its records failed (`late-before-switch`).
test("a Stop whose records are on disk before its switch point answers naming each Send it withdrew, and posts no reply", async () => {
  const atBridge = messageId(325)
  const waiting = messageId(326)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const { rig, accepting, release } = await bridgeHoldingAccept(waiting)
  try {
    const atBridgeSent = rig.delivery.enqueue(send(325), openDelivery)
    const atBridgeLine = await rig.next(0)
    const waitingSent = rig.delivery.enqueue(send(326), openDelivery)
    await accepting
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(1)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [atBridge] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    await allowSaves()
    expect(await stopped.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [atBridge, waiting],
      withdrawn_attempts: [1, 1],
    })
    expect(rig.switchArmed(0)).toBe(false)
    expect(await waitingSent).toBe("withdrawn")
    release()
    atBridgeLine.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await atBridgeSent).toBe("withdrawn")
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(2)
  } finally {
    release()
    rig.close()
  }
})

// The bridge answers a stop and the lines it withdrew on separate connections. Here the withdrawn
// line of the Send the Stop withdrew comes while the Stop's records are not on disk, and they land
// only past its switch point: the Stop sends no answer, and the frame, which first waits for its
// own record of the withdrawal, posts the Stop's error reply, not the bridge's reason, since a Stop
// of this server recorded that withdrawal. Without write receipts no recovery pass owes that
// reply, so the frame alone posts it. Controls: a Stop that answers whenever its records land
// (`answers-past-switch`); the bridge's reason for a withdrawal a Stop recorded
// (`bridge-reason-past-switch`).
test("past a Stop's switch point, the bridge's withdrawn line of a Send the Stop recorded gets the Stop's error reply, not the bridge's reason", async () => {
  const atBridge = messageId(329)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const rig = await bridge()
  try {
    const sent = rig.delivery.enqueue(send(329), openDelivery)
    const line = await rig.next(0)
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(1)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [atBridge] })
    line.answer({ ok: false, code: "withdrawn", error: reason })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    rig.passSwitch(0)
    await allowSaves()
    expect(await stopped.outcome).toEqual({ outcome: "late" })
    expect(await sent).toBe("refused")
    expect(rig.replies).toEqual([
      expect.objectContaining({ id: atBridge, error: STOP_WITHDREW_SEND }),
    ])
    expect(rig.requests).toHaveLength(2)
  } finally {
    rig.close()
  }
})

// From a Stop's switch point nothing waits for its answer, though its records are not on disk
// yet: the wait for each Stop still to answer, which a refused line reads (`stopsSettled`) and so
// does a frame the bridge answered withdrawn (`bridgeWithdrew`), ends there. Such a frame cannot
// show it while the turn file takes no save, since it first saves its own record of the bridge's
// withdrawal, which joins the Stop's save, and no later frame or Stop reaches the bridge meanwhile.
// Here the frame is of a Send whose line was on its way when the Stop came, so the Stop only
// covered it, and the bridge then withdrew it at a stop another client of its inbox wrote: no
// Stop of this server recorded that withdrawal, so once the save lands the frame posts the
// bridge's reason, not the Stop's error reply. Control: a Stop waited for until its records land
// (`waits-past-switch`).
test("past a Stop's switch point nothing waits for its answer while its records are not on disk, and a Send it covered that another client's stop withdrew gets the bridge's reason", async () => {
  const other = messageId(328)
  const otherReason = "withdrawn by a stop of turn another-turn"
  const rig = await bridge(undefined, undefined, { receipts: true })
  try {
    const otherSent = rig.delivery.enqueue(send(328), openDelivery)
    const otherLine = await rig.next(0)
    const stopped = watched(rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN))
    const stop = await rig.next(1)
    const allowSaves = refuseSaves(rig.stateFile)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    await until(
      "the Stop's answer or its failed save",
      () => stopped.answered() || stopSaveFailed(rig.logs),
    )
    expect(stopped.answered()).toBe(false)
    expect(rig.state.coveredByStop(`${other}#1`)).toBe(true)
    const stopsSettled = watched(rig.delivery.stopsSettled())
    await settled()
    expect(stopsSettled.answered()).toBe(false)
    rig.passSwitch(0)
    await stopsSettled.outcome
    expect(stopped.answered()).toBe(false)
    otherLine.answer({ ok: false, code: "withdrawn", error: otherReason })
    await allowSaves()
    await stopped.outcome
    expect(await otherSent).toBe("refused")
    expect(rig.replies).toEqual([
      expect.objectContaining({ id: other, error: bridgeWithdrewReply(otherReason) }),
    ])
    expect(rig.requests).toHaveLength(2)
  } finally {
    rig.close()
  }
})

test.each([false, true])(
  "Stop names restored attempt 1 while attempt 2 is handed, withdrawing the newer too: %s",
  async (withdrawNewer) => {
    const id = messageId(310)
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      restored: reservedAttempt(id, 1),
    })
    let sent: Promise<unknown> = Promise.resolve()
    try {
      sent = rig.delivery.enqueue(send(310, { attempt: 2 }), openDelivery)
      void sent.catch(() => undefined)
      const line = await rig.next(0)
      const pending = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: withdrawNewer ? [id] : [] })
      const result = await pending
      const attempts = withdrawNewer ? [2, 1] : [1]
      const expected = {
        outcome: "stopped" as const,
        withdrawn: attempts.map(() => id),
        withdrawn_attempts: attempts,
      }
      expect(result).toEqual(expected)
      expect(parseAgentStreamInterruptAnswer({ v: 1, ...result })).toEqual({ v: 1, ...expected })
      expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual(
        (withdrawNewer ? [1, 2] : [1]).map((attempt) => [`${id}#${attempt}`, ""]),
      )
      line.answer(withdrawNewer ? { ok: false, code: "withdrawn" } : { ok: true })
      expect(await sent).toBe(withdrawNewer ? "withdrawn" : true)
    } finally {
      rig.close()
      await sent.catch(() => undefined)
    }
  },
)

// The process before a restart accepted Send S/1, and a Stop withdrew it there. This session's
// Dispatch was built before write receipts. S/1's frame comes back to the restarted process and
// waits behind a card: its recovery reads the withdrawal, so it hands the bridge nothing, and
// Dispatch answers it accepted with no write receipt. The relay closes while the frame waits. A
// moved Send's reply says the Send can reach the agent if this session resumes, and a withdrawn
// Send never runs, so the closed relay posts no reply on S/1.
test("a relay that closes on the frame of a withdrawn Send, which Dispatch answered without write receipts, posts no moved-Send reply", async () => {
  const id = messageId(340)
  const key = `${id}#1`
  const rig = await bridge(undefined, undefined, {
    restored: {
      ...reservedAttempt(id, 1),
      attempts: [{ key, state: "withdrawn", withdrawal: { reason: "", recorded_at: 1_000_000 } }],
      withdrawn: [[key, ""]],
      withdrawn_recorded_at: [[key, 1_000_000]],
    },
    // Inside the window of the Stop's answer, so S/1 is owed no error reply.
    now: () => 1_001_000,
  })
  const relay = closableDelivery()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  try {
    card = rig.delivery.enqueue(cutCard(341), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    sent = rig.delivery.enqueue(send(340), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => !rig.state.canRecover(key) && relay.closeReply !== undefined,
      "S/1's recovery answered without a write receipt",
    )
    expect(rig.recoveries).toEqual([id])
    // The relay closes: it settles the waiting frame with what the frame left to post on close.
    relay.close()
    expect(await relay.closeReply?.()).toBe("nak")
    expect(rig.replies).toEqual([])
    read.answer()
    const cardLine = await rig.next(0)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    expect(rig.requests).toHaveLength(1)
    expect(rig.state.withdrawal(key)).toBe("")
  } finally {
    rig.close()
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
  }
})

// The process before a restart accepted Send S/1, and this session's Dispatch was built before
// write receipts. A Stop's snapshot holds S/1 as a restored reservation, and S/1's frame comes
// after that snapshot: Dispatch answers its recovery accepted with no write receipt, and the frame
// waits behind a card whose cut body is read whole first, owning S/1's handoff. The relay closes
// while the bridge's answer to the Stop is on its way, and the frame posts the moved Send's reply,
// which says the Send can reach the agent if this session resumes. The Stop then records its
// withdrawals and leaves S/1 to its frame: a withdrawal named now would show S/1 Not run after
// that reply.
test("a Stop leaves alone a restored Send whose frame, accepted after the Stop's snapshot, posted the moved Send's reply as its relay closed", async () => {
  const id = messageId(366)
  const key = `${id}#1`
  const rig = await bridge(undefined, undefined, { restored: reservedAttempt(id, 1) })
  const relay = closableDelivery()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  try {
    card = rig.delivery.enqueue(cutCard(367), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    sent = rig.delivery.enqueue(send(366), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => !rig.state.canRecover(key) && relay.closeReply !== undefined,
      "S/1's recovery answered without a write receipt",
    )
    expect(rig.recoveries).toEqual([id])
    relay.close()
    expect(await relay.closeReply?.()).toBe("nak")
    expect(rig.replies).toEqual([{ id, body: MOVED_ACCEPTED_SEND_REPLY }])
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    read.answer()
    const cardLine = await rig.next(1)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    expect(rig.requests).toHaveLength(2)
    expect(rig.replies).toHaveLength(1)
  } finally {
    rig.close()
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
  }
})

// The bridge retains S/1's line from before the restart. Its returned frame is accepted without
// write receipts after the Stop's snapshot and waits behind a card. The closed relay starts the
// moved Send's reply under S/1's owner before the bridge answers the Stop. Even while that reply
// is being posted, the Stop must leave S/1 alone and count its message covered, not refuse the
// Stop or record a withdrawal that would keep S/1 from ever arriving under that reply. The legacy
// accept retired its reservation, so a later copy reaches the bridge as a card with its words.
test("a bridge-named Stop leaves an attempt alone while its moved Send reply is posting, and its next frame reaches the bridge", async () => {
  const id = messageId(376)
  const key = `${id}#1`
  const releaseReply = Promise.withResolvers<void>()
  const rig = await bridge(undefined, undefined, {
    restored: reservedAttempt(id, 1),
    replying: () => releaseReply.promise,
  })
  const relay = closableDelivery()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  let replay: Promise<unknown> = Promise.resolve()
  try {
    card = rig.delivery.enqueue(cutCard(377), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    sent = rig.delivery.enqueue(send(376), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => frameOwnsHandoff(key) && relay.closeReply !== undefined,
      "S/1's returned frame to own its handoff",
    )
    expect(rig.state.canRecover(key)).toBe(false)
    relay.close()
    const closed = relay.closeReply?.()
    void closed?.catch(() => undefined)
    await waitFor(async () => rig.replies.length === 1, "the moved Send's reply to start")
    expect(rig.replies).toEqual([{ id, body: MOVED_ACCEPTED_SEND_REPLY }])
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
    releaseReply.resolve()
    expect(await closed).toBe("nak")
    read.answer()
    const cardLine = await rig.next(1)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    replay = rig.delivery.enqueue(send(376, { eventId: "event-376-returned" }), openDelivery)
    void replay.catch(() => undefined)
    const next = await rig.next(2)
    expect(next.line.id).toBe("event-376-returned")
    expect(next.line.content).toContain("envelope text 376")
    expect(next.line.message).toBeUndefined()
    next.answer({ ok: true })
    expect(await replay).toBe(true)
    expect(rig.state.withdrawal(key)).toBeUndefined()
    expect(rig.replies).toHaveLength(1)
  } finally {
    releaseReply.resolve()
    rig.close()
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
    await replay.catch(() => undefined)
  }
})

// This session's Dispatch was built before write receipts, so each accept retires its attempt's
// reservation. M/1's frame waits behind a card, and its closed relay posts the moved Send's reply.
// Later the person's retry, M/2, is accepted the same way and hands the bridge its line, and the
// inbox socket closes before the bridge answers: the frame fails, and the bridge keeps the line.
// The bridge withdraws that line and answers a Stop naming M. M/2 holds no reservation and no
// frame here, so nothing identifies its attempt, and M/1's moved reply cannot cover a line that
// may be M/2's: the Stop answers stopped and leaves M out of its answer, which a stderr line says,
// and records no withdrawal.
test("a moved Send reply covers no bridge withdrawal of its message once a frame of a retry came: a Stop naming the message that no attempt here accounts for leaves it out", async () => {
  const id = messageId(378)
  const first = `${id}#1`
  const rig = await bridge()
  const relay = closableDelivery()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  let retried: Promise<unknown> = Promise.resolve()
  try {
    card = rig.delivery.enqueue(cutCard(379), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    sent = rig.delivery.enqueue(send(378), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => frameOwnsHandoff(first) && relay.closeReply !== undefined,
      "M/1's accept without a write receipt",
    )
    expect(rig.state.canRecover(first)).toBe(false)
    relay.close()
    expect(await relay.closeReply?.()).toBe("nak")
    expect(rig.replies).toEqual([{ id, body: MOVED_ACCEPTED_SEND_REPLY }])
    read.answer()
    const cardLine = await rig.next(0)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    retried = rig.delivery.enqueue(
      send(378, { attempt: 2, eventId: "event-378-retry" }),
      openDelivery,
    )
    void retried.catch(() => undefined)
    const line = await rig.next(1)
    expect(line.line.message).toBe(id)
    line.disconnect()
    await expect(retried).rejects.toThrow("closed before it answered")
    expect(rig.state.receiptAttempts()).toEqual([])
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(2)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(leftOutOnce(rig.logs, id)).toBe(true)
    expect(rig.state.withdrawnAttempts()).toEqual([])
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
  } finally {
    rig.close()
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
    await retried.catch(() => undefined)
  }
})

// This session's Dispatch was built before write receipts. A Stop snapshots the restored M/1. M/1's
// returned frame comes after the snapshot, its recovery is accepted with no write receipt, which
// retires its reservation, and it waits behind a card; its relay closes, and the moved Send's
// reply posts. The card ends and M/1's frame with it. A frame of the person's retry, M/2, hands
// the bridge its line. The bridge then answers the Stop: the moved reply is M/1's outcome, and a
// frame of another attempt does not change that, so the Stop neither withdraws nor names M/1.
test("a Stop never withdraws a snapshot-restored attempt whose moved Send reply posted, though a frame of a retry came after the reply", async () => {
  const id = messageId(380)
  const first = `${id}#1`
  const rig = await bridge(undefined, undefined, { restored: reservedAttempt(id, 1) })
  const relay = closableDelivery()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  let retried: Promise<unknown> = Promise.resolve()
  try {
    card = rig.delivery.enqueue(cutCard(381), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    sent = rig.delivery.enqueue(send(380), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => !rig.state.canRecover(first) && relay.closeReply !== undefined,
      "M/1's recovery answered without a write receipt",
    )
    relay.close()
    expect(await relay.closeReply?.()).toBe("nak")
    expect(rig.replies).toEqual([{ id, body: MOVED_ACCEPTED_SEND_REPLY }])
    read.answer()
    const cardLine = await rig.next(1)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    expect(frameOwnsHandoff(first)).toBe(false)
    retried = rig.delivery.enqueue(
      send(380, { attempt: 2, eventId: "event-380-retry" }),
      openDelivery,
    )
    void retried.catch(() => undefined)
    const line = await rig.next(2)
    expect(line.line.message).toBe(id)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(first)).toBeUndefined()
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
    line.answer({ ok: true })
    expect(await retried).toBe(true)
    expect(rig.replies).toHaveLength(1)
  } finally {
    rig.close()
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
    await retried.catch(() => undefined)
  }
})

// This session's Dispatch was built before write receipts. The person's retry, M/2, came first: it
// is accepted, which retires its reservation, and hands the bridge its line, and the inbox socket
// closes before the bridge answers, so the frame fails and the bridge keeps the line. Then M/1's
// frame waits behind a card, its relay closes, and the moved Send's reply posts. The bridge
// withdraws M/2's line and answers a Stop naming M. That line may be M/2's, which no attempt here
// accounts for, so M/1's moved reply covers nothing: the Stop answers stopped and leaves M out.
test("a moved Send reply covers no bridge withdrawal of its message where a frame of a retry came before the reply: the Stop leaves the message out", async () => {
  const id = messageId(382)
  const first = `${id}#1`
  const rig = await bridge()
  const relay = closableDelivery()
  let retried: Promise<unknown> = Promise.resolve()
  let card: Promise<unknown> = Promise.resolve()
  let sent: Promise<unknown> = Promise.resolve()
  try {
    retried = rig.delivery.enqueue(
      send(382, { attempt: 2, eventId: "event-382-retry" }),
      openDelivery,
    )
    void retried.catch(() => undefined)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    line.disconnect()
    await expect(retried).rejects.toThrow("closed before it answered")
    card = rig.delivery.enqueue(cutCard(383), openDelivery)
    void card.catch(() => undefined)
    const read = await rig.wholeRead(0)
    sent = rig.delivery.enqueue(send(382), relay.lifetime)
    void sent.catch(() => undefined)
    await waitFor(
      async () => frameOwnsHandoff(first) && relay.closeReply !== undefined,
      "M/1's accept without a write receipt",
    )
    relay.close()
    expect(await relay.closeReply?.()).toBe("nak")
    expect(rig.replies).toEqual([{ id, body: MOVED_ACCEPTED_SEND_REPLY }])
    read.answer()
    const cardLine = await rig.next(1)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    await expect(sent).rejects.toThrow()
    expect(rig.state.receiptAttempts()).toEqual([])
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(2)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(leftOutOnce(rig.logs, id)).toBe(true)
    expect(rig.state.withdrawnAttempts()).toEqual([])
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
  } finally {
    rig.close()
    await retried.catch(() => undefined)
    await card.catch(() => undefined)
    await sent.catch(() => undefined)
  }
})

/** The turn state a pane's server restarts from where the process before it accepted attempt
 *  `attempt` of message `id`, handed its Send to the bridge and died before it recorded the
 *  bridge's write. */
function reservedAttempt(id: string, attempt: number): UserTurnStateFile {
  const key = `${id}#${attempt}`
  return {
    handled: [key],
    commands: [],
    rows: [],
    receipt_states: [[key, "reserved"]],
    attempts: [{ key, state: "reserved" }],
  }
}

/** The restore's read of Claude Code's transcript, which failed: each recovery pass makes it again,
 *  and that read finds the user rows `rows`. */
function unreadTranscript(rows: readonly string[]): UnreadNativeRows {
  return { read: async () => new Set(rows) }
}

// A pane's process handed the bridge Z/7's Send, and died before it recorded the bridge's write.
// The restarted process's read of Claude Code's transcript failed, so whether Claude Code has Z/7
// is unknown. The person's retry, Z/8, is accepted and handed to the bridge, which queues its line.
// The bridge answers a Stop `stopped [Z]`: the line it withdrew is Z/8's, or Z/7's had Z/7 still
// waited there, and a message's id cannot tell which. So the Stop withdraws and names Z/8, whose
// line this process handed over, and neither withdraws nor names Z/7, which stays unknown: a later
// read of the transcript that finds no row of Z/7 does not make it known, no frame hands it over
// again, and recovery answers it with the cannot-tell reply, which names the unread transcript as
// every cannot-tell reply does (decision 376), so the attempt stays open and a later real reply
// replaces it. A later read that finds Z/7's own row counts it written, and nothing writes it
// again. Control: the reply's reason read from what this process held in memory, none for a
// Stop's mark (`unknown-reply-by-memory`).
for (const found of [false, true] as const) {
  test(`a Stop the bridge answers for a message whose restored attempt's transcript read failed, beside a newer attempt the bridge queued, withdraws and names the newer alone, and a later read that finds ${found ? "the restored attempt's row counts it written" : "no row of the restored attempt leaves it unknown, answered with an error"}, with no second write`, async () => {
    const sequence = found ? 331 : 330
    const id = messageId(sequence)
    const restoredKey = `${id}#7`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      restored: reservedAttempt(id, 7),
      nativeRows: unreadTranscript(found ? [inboxAttemptUUID({ messageId: id, attempt: 7 })] : []),
      thread: () => [7, 8],
    })
    let sent: Promise<unknown> = Promise.resolve()
    try {
      expect(rig.state.nativeUnknown(restoredKey)).toBe(true)
      sent = rig.delivery.enqueue(send(sequence, { attempt: 8 }), openDelivery)
      void sent.catch(() => undefined)
      const line = await rig.next(0)
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
      expect(await stopped).toEqual({
        outcome: "stopped",
        withdrawn: [id],
        withdrawn_attempts: [8],
      })
      expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${id}#8`, ""]])
      line.answer({ ok: false, code: "withdrawn" })
      expect(await sent).toBe("withdrawn")
      await rig.router.recover()
      expect(rig.state.receiptConfirmed(restoredKey)).toBe(true)
      if (found) {
        expect(rig.written).toEqual([restoredKey])
        expect(rig.replies).toEqual([])
      } else {
        expect(rig.written).toEqual([])
        expect(rig.replies).toEqual([
          expect.objectContaining({
            id,
            error: NATIVE_WRITE_UNKNOWN_REPLY,
            reason: "transcript_unread",
          }),
        ])
      }
      // A frame of Z/7 that comes back hands the bridge nothing.
      expect(await rig.delivery.enqueue(send(sequence, { attempt: 7 }), openDelivery)).toBe(true)
      expect(rig.requests).toHaveLength(2)
      expect(rig.written).toEqual(found ? [restoredKey] : [])
    } finally {
      rig.close()
      await sent.catch(() => undefined)
    }
  })
}

// The process stops after the Stop, before recovery. Only Z/8 is withdrawn, and Z/7's saved unknown
// mark prevents another handoff after a restart, even when a transcript read then finds no row. Its
// cannot-tell reply names the unread transcript. Control: as the row above's
// (`unknown-reply-by-memory`).
for (const restart of ["finds no row of it", "fails"] as const) {
  test(`a Stop saves its unknown mark across a restart whose read ${restart}`, async () => {
    const sequence = restart === "fails" ? 334 : 333
    const id = messageId(sequence)
    const restoredKey = `${id}#7`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      restored: reservedAttempt(id, 7),
      nativeRows: unreadTranscript([]),
      thread: () => [7, 8],
    })
    let sent: Promise<unknown> = Promise.resolve()
    try {
      sent = rig.delivery.enqueue(send(sequence, { attempt: 8 }), openDelivery)
      void sent.catch(() => undefined)
      const line = await rig.next(0)
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
      expect(await stopped).toEqual({
        outcome: "stopped",
        withdrawn: [id],
        withdrawn_attempts: [8],
      })
      const saved = await readUserTurnState(rig.stateFile)
      expect(saved.withdrawn).toEqual([[`${id}#8`, ""]])
      expect(saved.unknown_writes).toEqual([restoredKey])
      line.answer({ ok: false, code: "withdrawn" })
      expect(await sent).toBe("withdrawn")
      await rig.state.idle()
    } finally {
      rig.close()
      await sent.catch(() => undefined)
    }
    const restarted = await bridge(undefined, undefined, {
      receipts: true,
      restored: await readUserTurnState(rig.stateFile),
      stateFile: rig.stateFile,
      nativeRows: restart === "fails" ? unreadTranscript([]) : new Set(),
      thread: () => [7, 8],
    })
    try {
      expect(restarted.state.writeUnknown(restoredKey)).toBe(true)
      await restarted.router.recover()
      expect(restarted.state.receiptConfirmed(restoredKey)).toBe(true)
      expect(restarted.replies).toEqual([
        expect.objectContaining({
          id,
          error: NATIVE_WRITE_UNKNOWN_REPLY,
          reason: "transcript_unread",
        }),
      ])
      expect(restarted.written).toEqual([])
      // A frame of Z/7 that comes back hands the bridge nothing.
      expect(await restarted.delivery.enqueue(send(sequence, { attempt: 7 }), openDelivery)).toBe(
        true,
      )
      expect(restarted.requests).toHaveLength(0)
      expect((await readUserTurnState(restarted.stateFile)).unknown_writes).toBeUndefined()
    } finally {
      restarted.close()
    }
  })
}

// The same restored Z/7 with no other unsettled attempt of its message: the line the bridge
// withdrew can only be its own, so the Stop withdraws and names it, its withdrawal on disk first.
// Left alone, the next recovery pass would read the transcript, find no row of Z/7, and hand its
// frame over again, so the Send the person stopped would run.
test("a Stop the bridge answers for a message whose one unsettled attempt is a restored Send whose transcript read failed withdraws and names it, and a later recovery pass and its frame hand it over to nobody", async () => {
  const id = messageId(332)
  const key = `${id}#7`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: reservedAttempt(id, 7),
    nativeRows: unreadTranscript([]),
  })
  try {
    expect(rig.state.nativeUnknown(key)).toBe(true)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [7] })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[key, ""]])
    await rig.router.recover()
    expect(rig.state.nativeUnknown(key)).toBe(false)
    expect(await rig.delivery.enqueue(send(332, { attempt: 7 }), openDelivery)).toBe("withdrawn")
    expect(rig.requests).toHaveLength(1)
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

/** The turn state a pane's server restarts from where the process before it saved the record
 *  `record` of attempt `attempt` of message `id`, a reservation or a handed Send, and died. */
function restoredRecord(
  id: string,
  attempt: number,
  record: Omit<NonNullable<UserTurnStateFile["attempts"]>[number], "key">,
): UserTurnStateFile {
  const key = `${id}#${attempt}`
  return {
    handled: [key],
    commands: [],
    rows: [],
    receipt_states: [[key, "reserved"]],
    attempts: [{ key, ...record }],
  }
}

// The process before this one accepted a Send, saved its reservation and died before its frame
// acted on it, and the restarted process's read of Claude Code's transcript failed. A reservation
// this release saved with no write of it went out (`rv` 1, no `wrote`) was never handed over, so a
// Stop whose bridge withdrew no line withdraws and names it at once, also while the read is
// pending, and its frame after the pass hands the bridge nothing. One an earlier release saved
// (no `rv`) shows nothing of its writes, so it waits for the read: the Stop names nothing of it,
// and once the read finds no row of it, its frame hands it over. Controls: the pending read keeps
// every reservation from a Stop (`pending-read-blocks-reserved`); it keeps no reservation an earlier
// release saved from one (`pending-read-withdraws-earlier-release`).
for (const saved of ["this release", "an earlier release"] as const) {
  test(`a Stop while a restored read is pending ${saved === "this release" ? "withdraws and names at once a reservation this release saved, whose frame then hands nothing over" : "names nothing of a reservation an earlier release saved, whose frame hands it over once the read finds no row of it"}`, async () => {
    const sequence = saved === "this release" ? 470 : 471
    const id = messageId(sequence)
    const key = `${id}#7`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      restored: restoredRecord(
        id,
        7,
        saved === "this release" ? { state: "reserved", rv: 1 } : { state: "reserved" },
      ),
      nativeRows: unreadTranscript([]),
    })
    try {
      expect(rig.state.transcriptUnread(key)).toBe(true)
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      ;(await rig.next(0)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
      if (saved === "this release") {
        expect(await stopped).toEqual({
          outcome: "stopped",
          withdrawn: [id],
          withdrawn_attempts: [7],
        })
        expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[key, ""]])
        await rig.router.recover()
        expect(await rig.delivery.enqueue(send(sequence, { attempt: 7 }), openDelivery)).toBe(
          "withdrawn",
        )
        expect(rig.requests).toHaveLength(1)
      } else {
        expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
        expect(rig.state.withdrawal(key)).toBeUndefined()
        await rig.router.recover()
        const sent = rig.delivery.enqueue(send(sequence, { attempt: 7 }), openDelivery)
        ;(await rig.next(1)).answer({ ok: true })
        expect(await sent).toBe(true)
        expect(rig.requests).toHaveLength(2)
      }
      expect(rig.replies).toEqual([])
    } finally {
      rig.close()
    }
  })
}

// The same restored reservation, which this release saved reserved again after a refusal, where an
// earlier write of it may have written unseen (`wrote` unknown): `rv` 1 alone does not show that
// no write of it ran, so it waits for the read, and the Stop names nothing of it. Control: a Stop
// that reads `rv` alone (`rv-alone`).
test("a Stop while a restored read is pending names nothing of a reservation an earlier write of which may have written unseen", async () => {
  const id = messageId(472)
  const key = `${id}#7`
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: restoredRecord(id, 7, { state: "reserved", rv: 1, wrote: "unknown" }),
    nativeRows: unreadTranscript([]),
  })
  try {
    expect(rig.state.transcriptUnread(key)).toBe(true)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(0)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toBeUndefined()
  } finally {
    rig.close()
  }
})

// The process before this one saved a Send handed and died, and the restarted process's read of
// Claude Code's transcript failed. The bridge may still hold the Send's line, so a Stop whose
// bridge withdrew no line withdraws nothing of it by its record and leaves it unknown instead: no
// frame hands it over after the Stop, no pass inside its bound posts its cannot-tell reply, and
// the first pass past it posts one. Controls: a Stop that withdraws a handed record while the read
// is pending (`pending-read-withdraws-handed`); a Stop that leaves alone a handed Send whose read
// is pending (`cover-skips-pending-read`).
test("a Stop while a restored read is pending leaves a handed Send unknown, which no frame hands over after it and whose cannot-tell reply comes at its bound", async () => {
  const id = messageId(473)
  const key = `${id}#7`
  let clock = Date.now()
  const since = clock
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    now: () => clock,
    restored: restoredRecord(id, 7, { state: "handed", rv: 1, since, wrote: "open" }),
    nativeRows: unreadTranscript([]),
  })
  const cannotTell = () =>
    rig.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
  try {
    expect(rig.state.transcriptUnread(key)).toBe(true)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    ;(await rig.next(0)).answer({ ok: true, outcome: "stopped", withdrawn: [] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(rig.state.withdrawal(key)).toBeUndefined()
    expect((await readUserTurnState(rig.stateFile)).attempts).toEqual([
      expect.objectContaining({ key, state: "cannot-tell", cause: "unknown", since }),
    ])
    clock = since + UNKNOWN_SEND_BOUND_MS - 1_000
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(0)
    await sendAgain(rig.requests, () =>
      rig.delivery.enqueue(send(473, { attempt: 7 }), openDelivery),
    )
    expect(rig.requests).toHaveLength(1)
    clock = since + UNKNOWN_SEND_BOUND_MS + 1
    await rig.router.recover()
    await rig.router.idle()
    expect(cannotTell()).toBe(1)
    expect(rig.requests).toHaveLength(1)
  } finally {
    rig.close()
  }
})

// The restarted process's read of Claude Code's transcript failed, so whether Claude Code has the
// restored Z/7 is unknown. The person's retry, Z/8, is accepted and handed to the bridge, and the
// inbox socket closes before the bridge answers: Z/8's frame rejects and leaves its slot, while the
// bridge keeps its line queued. Before a frame of Z/8 is handed again, the person presses Stop, and
// Z/8 is a reservation the Stop withdraws on its own record, or a frame of it that came again waits
// in the queue behind a card. The bridge answers `stopped [Z]` for Z/8's line. Z/8 is a candidate
// for that line beside Z/7, so the Stop withdraws and names Z/8 alone, and leaves Z/7 unknown: a
// withdrawal of Z/7 would show a Send that may have run as Not run.
for (const retry of ["a reservation", "a frame waiting in the queue"] as const) {
  test(`a Stop the bridge answers for a message whose restored attempt's transcript read failed, beside a retry whose frame failed while the bridge kept its line and which is now ${retry}, withdraws and names the retry alone and leaves the restored attempt unknown`, async () => {
    const queued = retry === "a frame waiting in the queue"
    const sequence = queued ? 364 : 363
    const id = messageId(sequence)
    const restoredKey = `${id}#7`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      restored: reservedAttempt(id, 7),
      nativeRows: unreadTranscript([]),
      thread: () => [7, 8],
    })
    let card: Promise<unknown> = Promise.resolve()
    let again: Promise<unknown> = Promise.resolve()
    try {
      expect(rig.state.transcriptUnread(restoredKey)).toBe(true)
      const sent = rig.delivery.enqueue(send(sequence, { attempt: 8 }), openDelivery)
      const line = await rig.next(0)
      line.disconnect()
      await expect(sent).rejects.toThrow("closed before it answered")
      /** Answers the read of the cut card's body and then the card's line, which Z/8's next frame
       *  waits behind; unset with no such frame. */
      let answerCard: (() => Promise<void>) | undefined
      if (queued) {
        card = rig.delivery.enqueue(cutCard(365), openDelivery)
        void card.catch(() => undefined)
        const read = await rig.wholeRead(0)
        answerCard = async () => {
          read.answer()
          const cardLine = await rig.next(2)
          cardLine.answer({ ok: true })
        }
        again = rig.delivery.enqueue(send(sequence, { attempt: 8 }), openDelivery)
        void again.catch(() => undefined)
        await waitFor(async () => rig.recoveries.includes(id), "the recovery of Z/8's next frame")
      }
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
      expect(await stopped).toEqual({
        outcome: "stopped",
        withdrawn: [id],
        withdrawn_attempts: [8],
      })
      const saved = await readUserTurnState(rig.stateFile)
      expect(saved.withdrawn).toEqual([[`${id}#8`, ""]])
      expect(saved.unknown_writes).toEqual([restoredKey])
      expect(rig.state.withdrawal(restoredKey)).toBeUndefined()
      expect(rig.state.writeUnknown(restoredKey)).toBe(true)
      if (answerCard !== undefined) {
        await answerCard()
        expect(await card).toBe(true)
        expect(await again).toBe("withdrawn")
      }
      expect(rig.requests).toHaveLength(queued ? 3 : 2)
    } finally {
      rig.close()
      await card.catch(() => undefined)
      await again.catch(() => undefined)
    }
  })
}

// A Send's frame handed its line to the bridge, and the inbox socket closed before the bridge
// answered: the frame failed, the bridge kept the line queued, and the server kept the
// reservation. A Stop snapshots that reservation. A returned frame of the attempt comes after the
// snapshot: its recovery answers the accept pending, and it waits behind a card whose cut body is
// read whole first, owning the attempt's handoff. The bridge withdraws the earlier line and
// answers `stopped` naming the message, so that line may be the attempt's own: the Stop withdraws
// the attempt and records it before its answer names it, and the returned frame then reads the
// withdrawal and hands the bridge nothing. Beside a restored attempt of the message whose read of
// the transcript failed, the returned attempt is a candidate for that line, so the restored attempt
// stays unknown.
for (const beside of [false, true] as const) {
  test(`a Stop the bridge answers for a message whose returned frame came after the Stop's snapshot and owns its handoff withdraws and names that attempt${beside ? ", leaves a restored attempt of the message whose transcript read failed unknown" : ""}, and the frame hands the bridge nothing`, async () => {
    const sequence = beside ? 371 : 369
    const id = messageId(sequence)
    const attempt = beside ? 8 : 1
    const key = `${id}#${attempt}`
    const restoredKey = `${id}#7`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      ...(beside
        ? {
            restored: reservedAttempt(id, 7),
            nativeRows: unreadTranscript([]),
            thread: () => [7, 8],
          }
        : {}),
    })
    let card: Promise<unknown> = Promise.resolve()
    let again: Promise<unknown> = Promise.resolve()
    try {
      const sent = rig.delivery.enqueue(send(sequence, { attempt }), openDelivery)
      const line = await rig.next(0)
      line.disconnect()
      await expect(sent).rejects.toThrow("closed before it answered")
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(1)
      card = rig.delivery.enqueue(cutCard(sequence + 1), openDelivery)
      void card.catch(() => undefined)
      const read = await rig.wholeRead(0)
      again = rig.delivery.enqueue(send(sequence, { attempt }), openDelivery)
      void again.catch(() => undefined)
      await waitFor(async () => frameOwnsHandoff(key), "the returned frame's recovered accept")
      expect(rig.recoveries).toEqual([id])
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
      expect(await stopped).toEqual({
        outcome: "stopped",
        withdrawn: [id],
        withdrawn_attempts: [attempt],
      })
      const saved = await readUserTurnState(rig.stateFile)
      expect(saved.withdrawn).toEqual([[key, ""]])
      expect(saved.unknown_writes).toEqual(beside ? [restoredKey] : undefined)
      expect(rig.state.withdrawal(restoredKey)).toBeUndefined()
      read.answer()
      const cardLine = await rig.next(2)
      cardLine.answer({ ok: true })
      expect(await card).toBe(true)
      expect(await again).toBe("withdrawn")
      expect(rig.requests).toHaveLength(3)
    } finally {
      rig.close()
      await card.catch(() => undefined)
      await again.catch(() => undefined)
    }
  })
}

// A retry first accepted after the Stop's snapshot has never had a bridge line. Its frame waits
// behind a card whose cut body is read whole first, queued after an older handed line, or while the
// older restored attempt's transcript is unread. It is not a candidate for the line the bridge
// withdrew. The Stop names the older attempt alone, and the fresh retry goes on to the bridge once
// the earlier channel write ends.
for (const older of ["handed", "unread"] as const) {
  test(`a Stop names only the ${older} older attempt when a fresh retry is accepted after its snapshot`, async () => {
    const live = older === "handed"
    const sequence = live ? 373 : 374
    const id = messageId(sequence)
    const attempt = live ? 2 : 8
    const earlierAttempt = live ? 1 : 7
    const key = `${id}#${attempt}`
    const earlierKey = `${id}#${earlierAttempt}`
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      ...(live ? {} : { restored: reservedAttempt(id, 7), nativeRows: unreadTranscript([]) }),
    })
    let earlier: Promise<unknown> = Promise.resolve()
    let card: Promise<unknown> = Promise.resolve()
    let later: Promise<unknown> = Promise.resolve()
    try {
      /** Answers the older attempt's handed line withdrawn; unset where that attempt is unread. */
      let withdrawEarlier: (() => void) | undefined
      if (live) {
        earlier = rig.delivery.enqueue(send(sequence), openDelivery)
        void earlier.catch(() => undefined)
        const line = await rig.next(0)
        withdrawEarlier = () => line.answer({ ok: false, code: "withdrawn" })
      }
      card = rig.delivery.enqueue(cutCard(375), openDelivery)
      void card.catch(() => undefined)
      const read = await rig.wholeRead(0)
      const stopAt = live ? 1 : 0
      const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
      const stop = await rig.next(stopAt)
      later = rig.delivery.enqueue(send(sequence, { attempt }), openDelivery)
      void later.catch(() => undefined)
      await waitFor(async () => frameOwnsHandoff(key), "the fresh retry's accept")
      expect(rig.state.canRecover(key)).toBe(true)
      stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
      expect(await stopped).toEqual({
        outcome: "stopped",
        withdrawn: [id],
        withdrawn_attempts: [earlierAttempt],
      })
      const saved = await readUserTurnState(rig.stateFile)
      expect(saved.withdrawn).toEqual([[earlierKey, ""]])
      expect(saved.unknown_writes).toBeUndefined()
      expect(rig.state.withdrawal(key)).toBeUndefined()
      if (withdrawEarlier !== undefined) {
        withdrawEarlier()
        expect(await earlier).toBe("withdrawn")
      }
      read.answer()
      const cardLine = await rig.next(stopAt + 1)
      cardLine.answer({ ok: true })
      expect(await card).toBe(true)
      const fresh = await rig.next(stopAt + 2)
      expect(fresh.line.message).toBe(id)
      fresh.answer({ ok: true })
      expect(await later).toBe(true)
      expect(rig.written).toEqual([key])
      expect(rig.requests).toHaveLength(stopAt + 3)
    } finally {
      rig.close()
      await earlier.catch(() => undefined)
      await card.catch(() => undefined)
      await later.catch(() => undefined)
    }
  })
}

// A restarted server restores every reservation its turn state holds, and those count against no
// admission bound, so a Stop can withdraw more Sends than the most one answer names
// (`AGENT_STREAM_LIMITS.withdrawnMessages`, which Dispatch takes no answer past). The answer
// names that many, the bridge's and the queue's first; each other withdrawal stays on disk and is
// owed its answer at once, so the recovery pass that follows posts the Stop's error reply on its
// attempt, not the Stop's answer window later. A repeated Stop names none of them again.
test("a Stop that withdraws more Sends than its answer can name names that many, answers the rest with an error reply at once, and a repeated Stop keeps that bound", async () => {
  const restored = Array.from({ length: AGENT_STREAM_LIMITS.withdrawnMessages }, (_, index) =>
    messageId(400 + index),
  )
  const keys = restored.map((id) => `${id}#1`)
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    restored: {
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key): [string, "reserved"] => [key, "reserved"]),
      attempts: keys.map((key) => ({ key, state: "reserved" as const })),
    },
  })
  const reason = `withdrawn by a stop of turn ${TURN}`
  try {
    const held = rig.delivery.enqueue(send(303), openDelivery)
    const line = await rig.next(0)
    const card = rig.delivery.enqueue(cutCard(306), openDelivery)
    const read = await rig.wholeRead(0)
    const queued = rig.delivery.enqueue(send(304), openDelivery)
    await waitFor(async () => rig.accepted.includes(messageId(304)), "the queued Send's accept")
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    line.answer({ ok: false, code: "withdrawn", error: reason })
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(303)] })
    const named = [messageId(303), messageId(304), ...restored.slice(0, -2)]
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: named,
      withdrawn_attempts: named.map(() => 1),
    })
    expect(named).toHaveLength(AGENT_STREAM_LIMITS.withdrawnMessages)
    expect(await held).toBe("withdrawn")
    expect(await queued).toBe("withdrawn")
    const unnamed = restored.slice(-2)
    await waitFor(
      async () => rig.replies.length >= unnamed.length,
      "the error replies of the withdrawals the answer left out",
    )
    expect(rig.replies).toEqual(
      unnamed.map((id) => expect.objectContaining({ id, error: STOP_WITHDREW_SEND })),
    )
    expect(rig.logs).toContain(
      `envoy-channel: a Stop withdrew 2 more messages than the ${AGENT_STREAM_LIMITS.withdrawnMessages} its answer can name; each is answered with the Stop's error reply\n`,
    )
    read.answer()
    const cardLine = await rig.next(2)
    cardLine.answer({ ok: true })
    expect(await card).toBe(true)
    const later = rig.delivery.enqueue(send(305), openDelivery)
    const laterLine = await rig.next(3)
    const again = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const secondStop = await rig.next(4)
    laterLine.answer({ ok: false, code: "withdrawn", error: reason })
    secondStop.answer({ ok: true, outcome: "stopped", withdrawn: [messageId(305)] })
    expect(await again).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(305)],
      withdrawn_attempts: [1],
    })
    expect(await later).toBe("withdrawn")
    expect(rig.replies).toHaveLength(unnamed.length)
  } finally {
    rig.close()
  }
})

test("a bridge withdrawal keeps its actual reservation when its delivery socket closes after the Stop snapshot", async () => {
  const id = messageId(306)
  const rig = await bridge(undefined, undefined, { receipts: true })
  try {
    const sent = rig.delivery.enqueue(send(306, { attempt: 7 }), openDelivery)
    void sent.catch(() => undefined)
    const line = await rig.next(0)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    // The bridge retains this queued line after its client's socket closes. The delivery
    // rejects and frees its live slot, after the Stop excluded its live host hold from restore.
    line.disconnect()
    await expect(sent).rejects.toThrow("closed before it answered")
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [7] })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${id}#7`, ""]])
    expect(await rig.delivery.enqueue(send(306, { attempt: 7 }), openDelivery)).toBe("withdrawn")
    expect(rig.requests).toHaveLength(2)
    expect(rig.recoveries).toEqual([id])
  } finally {
    rig.close()
  }
})

/** Whether `logs` say once that the Legion bridge withdrew message `id`, which the Stop's answer
 *  left out since no attempt of this session accounts for it. */
function leftOutOnce(logs: readonly string[], id: string): boolean {
  return (
    logs.filter((line) => line.includes(`withdrew message ${id}, which no attempt`)).length === 1
  )
}

// A Stop whose bridge answer names only a message this session cannot identify still answers its
// outcome, and names the Send it withdrew from this queue on its own record. The unknown message
// is left out of the answer, and a stderr line says so. Refused for that message, the Stop would
// answer cannot_stop and answer the queued Send with the Stop's error reply.
test("an unidentifiable bridge withdrawal leaves the Stop stopped, naming its known queued withdrawal and leaving the unknown message out", async () => {
  const accepting = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const id = messageId(307)
  const unknown = messageId(399)
  const rig = await bridge(
    async () => {
      accepting.resolve()
      await release.promise
    },
    undefined,
    { receipts: true },
  )
  try {
    const sent = rig.delivery.enqueue(send(307), openDelivery)
    await accepting.promise
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [unknown] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    expect(leftOutOnce(rig.logs, unknown)).toBe(true)
    release.resolve()
    expect(await sent).toBe("withdrawn")
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[`${id}#1`, ""]])
    expect(rig.replies).toEqual([])
    expect(rig.requests).toHaveLength(1)
  } finally {
    release.resolve()
    rig.close()
  }
})

// A Stop whose bridge answer names a Send this session holds beside a message it cannot identify
// answers stopped, names the Send, and leaves the other message to its own late withdrawal. No
// record of this session holds that message's withdrawal, so the answer does not report it, and a
// stderr line says so. The known Send's withdrawal is on disk before the answer names it, so no
// error reply is posted on it, the bridge's answer withdrawing its line posts nothing more, and a
// frame of its attempt that comes back is answered withdrawn with no line to the bridge. Refused
// for the unknown message, the Stop would answer cannot_stop and name nothing.
test("a Stop whose bridge answer names a known Send beside an unidentifiable message answers stopped, names the known Send, and leaves the other to its late withdrawal", async () => {
  const id = messageId(308)
  const key = `${id}#1`
  const unknown = messageId(398)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const rig = await bridge(undefined, undefined, { receipts: true })
  try {
    const sent = rig.delivery.enqueue(send(308), openDelivery)
    const line = await rig.next(0)
    expect(line.line.message).toBe(id)
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(1)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id, unknown] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    expect((await readUserTurnState(rig.stateFile)).withdrawn).toEqual([[key, ""]])
    expect(leftOutOnce(rig.logs, unknown)).toBe(true)
    line.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await sent).toBe("withdrawn")
    expect(await rig.delivery.enqueue(send(308), openDelivery)).toBe("withdrawn")
    expect(rig.requests).toHaveLength(2)
    expect(rig.accepted).toEqual([id])
    expect(rig.replies).toEqual([])
  } finally {
    rig.close()
  }
})

// A message the bridge withdrew that no attempt of this session accounted for when the Stop's
// answer came is settled by the bridge's own answer of its line. Envoy delivers its frame again
// after the Stop, and this process holds that frame when the bridge answers its line withdrawn, as
// the bridge answers each later line of a Send it withdrew: the frame posts the bridge's withdrawal
// once, and a later copy of the frame posts nothing more and writes no line. Refused for that
// message, the Stop would answer cannot_stop.
test("a message a Stop could not identify gets the bridge's withdrawal reply once, from the frame of it this process holds when the bridge answers its line", async () => {
  const id = messageId(397)
  const reason = `withdrawn by a stop of turn ${TURN}`
  const rig = await bridge(undefined, undefined, { receipts: true })
  try {
    const stopped = rig.stop(rig.socketPath, rig.socketPath).stopTurn(TURN)
    const stop = await rig.next(0)
    stop.answer({ ok: true, outcome: "stopped", withdrawn: [id] })
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [], withdrawn_attempts: [] })
    expect(leftOutOnce(rig.logs, id)).toBe(true)
    const sent = rig.delivery.enqueue(send(397), openDelivery)
    const line = await rig.next(1)
    expect(line.line.message).toBe(id)
    line.answer({ ok: false, code: "withdrawn", error: reason })
    expect(await sent).toBe("refused")
    expect(rig.replies).toEqual([
      expect.objectContaining({ id, error: bridgeWithdrewReply(reason) }),
    ])
    expect(await rig.delivery.enqueue(send(397), openDelivery)).toBe(true)
    expect(rig.requests).toHaveLength(2)
    expect(rig.replies).toHaveLength(1)
  } finally {
    rig.close()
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
    /** What the mod answers a cancel with: the withdrawal it already committed, if any. */
    readonly cancel?: (token: string) => Promise<ModWithdrawal | undefined>
    /** The messages the mod holds an unread row of, as its `session.state` answers. */
    readonly unread?: () => readonly string[]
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
    stopState: async () => ({ ...state, unread: input.unread?.() ?? state.unread }),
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
    markWaiting: input.mark ?? (() => ({ finish: async (_stopped, named = []) => named })),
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

test("tmux turn watchers see link loss and a fresh pane verification before Stop is available again", async () => {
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
    terminal.reportState(undefined)
    expect(reports.at(-1)).toMatchObject({ turn: undefined, capability: { stoppable: false } })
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
  await checked.promise
  raced.complete({ stopReason: "answer" })
  raced.move("another-turn")
  resume.resolve()
  expect(await stop).toEqual({ outcome: "nothing" })
})

test("a tmux stop joins another press, sends one Esc, and waits for the exact aborted completion", async () => {
  const terminal = terminalStop()
  const stop = terminal.stop.stopTurn(TURN)
  expect(terminal.stop.stopTurn(TURN)).toBe(stop)
  await terminal.keyed
  const { token } = await terminal.armed
  let answered = false
  void stop.then(() => {
    answered = true
  })
  await settled()
  expect(terminal.keys).toEqual(["Escape"])
  expect(answered).toBe(false)
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [messageId(10)] } })
  expect(await stop).toEqual({
    outcome: "stopped",
    withdrawn: [messageId(10)],
    withdrawn_attempts: [null],
  })
  expect(terminal.logs[0]).toContain('"path":"tmux"')
})

// The mod's commit names every waiting message the withdrawal was armed with. As on the bridge
// path, the stop's answer names those the queue's records name (`StopQueueMark.finish`), and no
// other: one the queue leaves out, as past the most an answer can name, is not named, so Dispatch
// does not mark it Not run.
test("a tmux stop's answer leaves out each armed waiting message the queue's records leave out", async () => {
  const terminal = terminalStop({
    mark: () => ({
      ids: async () => [20, 21].map((sequence) => ({ id: messageId(sequence), attempt: 1 })),
      finish: async (stopped, named = []) =>
        stopped === undefined ? [] : [...named, { id: messageId(20), attempt: 1 }],
    }),
  })
  const stop = terminal.stop.stopTurn(TURN)
  await terminal.keyed
  const { token, waiting } = await terminal.armed
  expect(waiting).toEqual([messageId(20), messageId(21)])
  terminal.complete({
    stopReason: "aborted",
    stop: { token, withdrawn: [messageId(10), messageId(20), messageId(21)] },
  })
  expect(await stop).toEqual({
    outcome: "stopped",
    withdrawn: [messageId(10), messageId(20)],
    withdrawn_attempts: [null, 1],
  })
})

test("a tmux stop whose turn ends naturally or whose key fails restores its marks", async () => {
  const finishes: boolean[] = []
  const mark = () => ({
    finish: async (stopped: readonly string[] | undefined) => {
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
  expect(failed.cancellations).toEqual([(await failed.armed).token])
  expect(finishes).toEqual([false, false])
})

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
    expect(terminal.cancellations).toEqual([(await terminal.armed).token])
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
        finish: async (stopped, named = []) => {
          finishes.push(stopped)
          return stopped === undefined ? [] : [...named, { id: messageId(12), attempt: 1 }]
        },
      }),
    })
    const stop = terminal.stop.stopTurn(TURN)
    await terminal.keyed
    const { token } = await terminal.armed
    jest.advanceTimersByTime(3_000)
    // The turn ended aborted just before the deadline; the mod's note is still being appended.
    await cancelled.promise
    expect(terminal.cancelBounds).toEqual([1_000])
    expect(finishes).toEqual([])
    committing.resolve({ token, withdrawn: [messageId(11)] })
    expect(await stop).toEqual({
      outcome: "stopped",
      withdrawn: [messageId(11), messageId(12)],
      withdrawn_attempts: [null, 1],
    })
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
    finish: async (stopped: readonly string[] | undefined) => {
      finishes.push(stopped)
      return []
    },
  })
  // At the turn's end: the mod committed the stop's token, but with the error that kept the note out.
  const ended = terminalStop({ mark })
  const stop = ended.stop.stopTurn(TURN)
  await ended.keyed
  const { token } = await ended.armed
  ended.complete({ stopReason: "aborted", stop: { token, withdrawn: [], error: reason } })
  expect(await stop).toEqual({ outcome: "cannot_stop", reason })
  // On a cancel after the timer: the mod answers with the same failed withdrawal.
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
    await cancelled.promise
    expect(await lateStop).toEqual({ outcome: "cannot_stop", reason })
  } finally {
    jest.useRealTimers()
  }
  // Neither stop withdrew a person's message: each gives its marks back.
  expect(finishes).toEqual([undefined, undefined])
})

for (const [scenario, title, attempts, expectedAttempts] of [
  ["single", "tmux Stop resolves a mod-named row's handed attempt, ambiguous: false", [7], [7]],
  [
    "ambiguous",
    "tmux Stop resolves a mod-named row's handed attempt, ambiguous: true",
    [7, 8],
    [null],
  ],
  [
    "card",
    "a tmux Stop after a retry that became a card names the attempt whose unread row the mod withdrew, not the card's",
    [1, 2],
    [1],
  ],
  [
    "restored",
    "a tmux Stop names the retry's unread row the mod withdrew and the restored older attempt it armed, each by its attempt",
    [2],
    [2, 1],
  ],
  ["mixed", "a tmux Stop preserves a known attempt beside an unknown mod row", [7], [7, null]],
] as const) {
  test(title, async () => {
    const ambiguous = scenario === "ambiguous"
    const restored = scenario === "restored"
    const card = scenario === "card"
    const mixed = scenario === "mixed"
    const id = messageId(311)
    const unknown = messageId(312)
    const logs: string[] = []
    const cards: string[] = []
    const unread: string[] = []
    let rows = 0
    const state = userTurnState(join(scratch(), "turns.json"), {
      handled: [],
      commands: [],
      rows: [],
    })
    const session = modSession({
      link: {
        connected: () => true,
        request: async <N extends ModCallName>(call: N, args: ModCallArguments[N]) => {
          if (call !== "session.message") throw new Error(`unexpected call: ${call}`)
          const { message } = args as ModCallArguments["session.message"]
          if (message.kind !== "person") throw new Error("expected a person's message")
          unread.push(message.messageId)
          return { as: "row", uuid: `row-${++rows}` } as ModCallResults[N]
        },
      },
      warn: (line) => logs.push(line),
    })
    const reply: UserTurnRouterOptions["reply"] = async () => {
      throw new Error("no reply expected")
    }
    const router = createUserTurnRouter({
      taken: async () => undefined,
      state,
      session,
      sessionId: () => SESSION,
      dispatch: async () =>
        withHandoffRoutes({
          acceptMessageDelivery: async (_id: string, attempt: number) => {
            if (card && attempt === 2) {
              throw new DispatchServiceError(
                "ACCEPT_ALREADY_ACCEPTED",
                409,
                "attempt 1 was accepted",
              )
            }
            return {
              message_id: id,
              body: "person's words",
              delivery: "steer",
              write_receipt: "pending",
            }
          },
          confirmMessageDeliveryWritten: async () => undefined,
        } as unknown as DispatchClient),
      reply,
      warn: (line) => logs.push(line),
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
    })
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(SESSION, process.cwd()),
      notifier: {
        notification: async (notification) => {
          if (!card) throw new Error("not a card")
          cards.push(notification.content)
        },
      },
      routing: () => ({ router, state }),
      unreadPersonMessages: async () => [...unread],
      reply,
      stderr: (line) => logs.push(line),
    })
    // The restored case uses the router test's reserved attempt 1, but hands the retry to the
    // mod as an unread row rather than a prompt Claude Code already holds.
    if (restored) await state.handle(`${id}#1`)
    for (const attempt of attempts) {
      expect(await delivery.enqueue(send(311, { attempt }), openDelivery)).toBe(true)
    }
    expect(cards).toHaveLength(card ? 1 : 0)
    expect(unread).toHaveLength(ambiguous ? 2 : 1)
    // A row inherited from an earlier server has no handed-attempt record in this process.
    if (mixed) unread.push(unknown)
    const terminal = terminalStop({
      mark: delivery.markWaitingPersonMessages,
      unread: () => unread,
    })
    const pending = terminal.stop.stopTurn(TURN)
    await terminal.keyed
    const { token, waiting } = await terminal.armed
    expect(waiting).toEqual(restored ? [id] : [])
    terminal.complete({
      stopReason: "aborted",
      stop: { token, withdrawn: mixed ? [id, unknown] : [id] },
    })
    const outcome = await pending
    expect(outcome).toEqual({
      outcome: "stopped",
      withdrawn: restored ? [id, id] : mixed ? [id, unknown] : [id],
      withdrawn_attempts: expectedAttempts,
    })
    expect(parseAgentStreamInterruptAnswer({ v: 1, ...outcome })).not.toBeNull()
    if (restored) expect(state.withdrawal(`${id}#1`)).toBe("")
    expect(logs.filter((line) => line.includes("cannot identify one attempt"))).toEqual(
      ambiguous || mixed
        ? [
            `envoy-channel: cannot identify one attempt for mod-withdrawn message ${mixed ? unknown : id}; Stop uses Dispatch's newest-attempt rule\n`,
          ]
        : [],
    )
  })
}

/** A terminal session's queue over a router whose mod takes each person's Send as `write` says,
 *  by default storing it as an unread row (`keep`). `unread` holds the message of each row the mod
 *  stored, and `written` each message the mod was handed, in order. `restored` is an attempt the
 *  session holds reserved from before a restart. `stateFile` resumes that file, and `now` times
 *  its withdrawals. Dispatch answers each accept and each recovery with a pending write receipt;
 *  its thread holds attempt 1 delivered, with no reply, and withdrawn at `withdrawnAt` where given,
 *  as Dispatch records a Stop's answer that named it (`withdrawn_at`). Each recovery of an
 *  attempt waits for `recovering`, then merges `recovered` into its answer. Replies wait for
 *  `replying` before they enter `replies`; `replyAttempts` records their actual attempt keys.
 *  `receipts` records actual native-write confirmation calls, which wait for `confirming`. */
async function terminalSession(
  input: {
    readonly restored?: string
    readonly write?: (
      keep: () => ModCallResults["session.message"],
    ) => Promise<ModCallResults["session.message"]>
    readonly stateFile?: string
    readonly now?: () => number
    readonly replying?: () => void | Promise<void>
    readonly recovering?: () => void | Promise<void>
    readonly recovered?: (id: string) => Readonly<Record<string, unknown>>
    readonly confirming?: () => void | Promise<void>
    readonly withdrawnAt?: string
  } = {},
) {
  const logs: string[] = []
  const replies: { id: string; error?: string; followUp?: boolean }[] = []
  const replyAttempts: string[] = []
  const receipts: string[] = []
  const unread: string[] = []
  const written: ModCallArguments["session.message"][] = []
  const stateFile = input.stateFile ?? join(scratch(), "turns.json")
  const state = userTurnState(
    stateFile,
    await readUserTurnState(stateFile),
    input.now,
    undefined,
    undefined,
    { warn: (text) => logs.push(`envoy-channel: ${text}\n`) },
  )
  const session = modSession({
    link: {
      connected: () => true,
      request: async <N extends ModCallName>(call: N, args: ModCallArguments[N]) => {
        if (call !== "session.message") throw new Error(`unexpected call: ${call}`)
        const message = args as ModCallArguments["session.message"]
        written.push(message)
        const keep = (): ModCallResults["session.message"] => {
          if (message.message.kind !== "person") throw new Error("expected a person's message")
          unread.push(message.message.messageId)
          return { as: "row", uuid: `row-${written.length}` }
        }
        return (await (input.write?.(keep) ?? keep())) as ModCallResults[N]
      },
    },
    warn: (line) => logs.push(line),
  })
  const stored = (id: string) => ({
    message_id: id,
    body: "person's words",
    delivery: "steer",
    write_receipt: "pending",
  })
  const reply: UserTurnRouterOptions["reply"] = async (delivery, result) => {
    replyAttempts.push(`${delivery.id}#${delivery.attempt}`)
    await input.replying?.()
    replies.push({ id: delivery.id, ...result })
    return undefined
  }
  const router = createUserTurnRouter({
    taken: async () => undefined,
    state,
    session,
    sessionId: () => SESSION,
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => stored(id),
        recoverMessageDelivery: async (id: string) => {
          await input.recovering?.()
          return { ...stored(id), ...input.recovered?.(id) }
        },
        confirmMessageDeliveryWritten: async (id: string, attempt: number) => {
          receipts.push(`${id}#${attempt}`)
          await input.confirming?.()
        },
        getMessageThread: async (id: string) => ({
          message: {
            id,
            deliveries: [
              {
                attempt: 1,
                state: "delivered",
                ...(input.withdrawnAt === undefined ? {} : { withdrawn_at: input.withdrawnAt }),
              },
            ],
          },
        }),
        deliveryReply: async (
          _resource: string,
          id: string,
          result: { readonly attempt: number; readonly error?: string },
        ) => {
          replyAttempts.push(`${id}#${result.attempt}`)
          await input.replying?.()
          replies.push({ id, ...(result.error === undefined ? {} : { error: result.error }) })
        },
      } as unknown as DispatchClient),
    reply,
    warn: (line) => logs.push(line),
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
  })
  const stopRecoveries: Promise<void>[] = []
  const stopRouter = {
    ...router,
    recover() {
      const pending = router.recover()
      stopRecoveries.push(pending)
      return pending
    },
  }
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, process.cwd()),
    notifier: {
      notification: async () => {
        throw new Error("not a card")
      },
    },
    routing: () => ({ router: stopRouter, state }),
    unreadPersonMessages: async () => [...unread],
    reply,
    stderr: (line) => logs.push(line),
  })
  if (input.restored !== undefined) await state.handle(input.restored)
  return {
    delivery,
    logs,
    receipts,
    replies,
    replyAttempts,
    router,
    state,
    stateFile,
    stopRecoveries,
    unread,
    written,
  }
}

// The mod's commit at the turn's end withdraws the person's rows it still watches and the waiting
// messages the Stop armed it with, and names apart the rows its note withdrew (`rows`). The Stop's
// snapshot of the unread rows comes before it arms the mod, and a row can leave the watch or join
// it after that snapshot. Here attempt 1 of a message is a restored reservation the Stop arms, and
// the person's retry, attempt 2, is a row the mod was handed. Where a step read the row before the
// commit, the commit withdrew no row of the message though the snapshot held one: the Stop names
// attempt 1 alone, and attempt 2, which the model read and no note told it to drop, is not marked
// Not run. Where the mod stored the row after the snapshot and the commit's note withdrew it, the
// Stop names attempt 2 beside attempt 1. A mod that names no rows leaves the snapshot to decide.
// Each holds whether the commit is answered as the turn's end or as the answer to the Stop's
// cancel.
for (const [window, sequence, title] of [
  [
    "left",
    340,
    "a tmux Stop names no attempt by a row a step read before the mod's commit, which the commit names no row of, though the Stop's snapshot held it",
  ],
  [
    "landed",
    342,
    "a tmux Stop names the attempt of a row the mod stored after the Stop's snapshot and its commit names withdrawn",
  ],
  [
    "older mod",
    344,
    "a tmux Stop whose mod's commit names no rows names the attempt of each row its snapshot held unread",
  ],
] as const) {
  for (const via of ["turn's end", "cancel"] as const) {
    test(`${title}, committed at the ${via}`, async () => {
      const number = sequence + (via === "cancel" ? 1 : 0)
      const id = messageId(number)
      const landed = window === "landed"
      const asked = Promise.withResolvers<void>()
      const land = Promise.withResolvers<void>()
      const session = await terminalSession({
        restored: `${id}#1`,
        write: async (keep) => {
          asked.resolve()
          if (landed) await land.promise
          return keep()
        },
      })
      const retried = session.delivery.enqueue(send(number, { attempt: 2 }), openDelivery)
      if (landed) await asked.promise
      else expect(await retried).toBe(true)
      const rows = window === "older mod" ? {} : { rows: landed ? [id] : [] }
      const commit = (token: string): ModWithdrawal => ({ token, withdrawn: [id], ...rows })
      /** The mod stores the landing row once the Stop has taken its snapshot. */
      const afterSnapshot = async (): Promise<void> => {
        if (!landed) return
        land.resolve()
        expect(await retried).toBe(true)
      }
      const terminal = terminalStop({
        mark: session.delivery.markWaitingPersonMessages,
        unread: () => [...session.unread],
        ...(via === "cancel"
          ? {
              key: async (_, { ready, current, beforeWrite }) => {
                if (!(await ready()) || !current()) return false
                beforeWrite()
                throw new Error("the pane went into copy mode")
              },
              cancel: async (token) => {
                await afterSnapshot()
                return commit(token)
              },
            }
          : {}),
      })
      try {
        const pending = terminal.stop.stopTurn(TURN)
        const { token, waiting } = await terminal.armed
        expect(waiting).toEqual([id])
        if (via === "turn's end") {
          await afterSnapshot()
          await terminal.keyed
          terminal.complete({ stopReason: "aborted", stop: commit(token) })
        }
        const attempts = window === "left" ? [1] : [2, 1]
        expect(await pending).toEqual({
          outcome: "stopped",
          withdrawn: attempts.map(() => id),
          withdrawn_attempts: attempts,
        })
        expect(session.state.withdrawal(`${id}#1`)).toBe("")
        expect(session.state.withdrawal(`${id}#2`)).toBe(window === "left" ? undefined : "")
      } finally {
        land.resolve()
        await retried.catch(() => undefined)
      }
    })
  }
}

// The mod stored the row of a person's Send, attempt 1 of its message, and its answer to that
// write was lost, so the frame returns to the listener with no write recorded. A Stop's note then
// withdraws the row, and the Stop's answer names the attempt the server handed the mod. The note
// keeps no record this server's write path reads, and the mod writes one Envoy event once, which a
// frame of the attempt under another event id passes. So the Stop records the withdrawal in the
// session's turn state before its answer names the attempt, and that frame, which comes before
// Dispatch has recorded the answer, hands the mod nothing.
test("a tmux Stop records the withdrawal of an attempt whose row the mod withdrew before its answer names it, and a frame of that attempt under another event id hands the mod nothing", async () => {
  const sequence = 350
  const id = messageId(sequence)
  const key = `${id}#1`
  const asked = Promise.withResolvers<void>()
  const lost = Promise.withResolvers<void>()
  let writes = 0
  // The first write's answer is lost; any later write is answered as the mod stores it.
  const session = await terminalSession({
    write: async (keep) => {
      const row = keep()
      writes += 1
      if (writes > 1) return row
      asked.resolve()
      await lost.promise
      throw new Error("the mod link closed before the mod answered")
    },
  })
  const first = session.delivery.enqueue(send(sequence), openDelivery)
  void first.catch(() => undefined)
  try {
    await asked.promise
    const terminal = terminalStop({
      mark: session.delivery.markWaitingPersonMessages,
      unread: () => [...session.unread],
    })
    const pending = terminal.stop.stopTurn(TURN)
    const { token, waiting } = await terminal.armed
    expect(waiting).toEqual([])
    await terminal.keyed
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [id], rows: [id] } })
    expect(await pending).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    lost.resolve()
    await expect(first).rejects.toThrow()
    expect(
      await session.delivery.enqueue(
        send(sequence, { eventId: `event-${sequence}-again` }),
        openDelivery,
      ),
    ).toBe("withdrawn")
    expect(session.written).toHaveLength(1)
    expect(session.state.withdrawal(key)).toBe("")
    expect((await readUserTurnState(session.stateFile)).withdrawn).toEqual([[key, ""]])
  } finally {
    lost.resolve()
  }
})

// Dispatch confirmed the native write, but never received the Stop's answer. The saved withdrawal
// owes that answer apart from the write receipt, after its original window, not the restart's.
test("a confirmed unread row whose Stop answer is lost across a restart gets the error reply after the saved window and not before", async () => {
  const sequence = 384
  const id = messageId(sequence)
  const key = `${id}#1`
  const recordedAt = 1_000_000
  let now = recordedAt
  const session = await terminalSession({ now: () => now })
  expect(await session.delivery.enqueue(send(sequence), openDelivery)).toBe(true)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  const terminal = terminalStop({
    mark: session.delivery.markWaitingPersonMessages,
    unread: () => [...session.unread],
  })
  const pending = terminal.stop.stopTurn(TURN)
  const { token } = await terminal.armed
  await terminal.keyed
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [id], rows: [id] } })
  expect(await pending).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
  await session.state.idle()
  // A new server reads the file. Dispatch's thread has no withdrawal, since the answer was lost.
  now += 1_000
  const restarted = await terminalSession({ stateFile: session.stateFile, now: () => now })
  await restarted.router.recover()
  expect(restarted.replies).toEqual([])
  now = recordedAt + STOP_ANSWER_WINDOW_MS - 1
  await restarted.router.recover()
  expect(restarted.replies).toEqual([])
  now += 1
  await restarted.router.recover()
  expect(restarted.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
  expect(restarted.state.receiptConfirmed(key)).toBe(true)
  expect((await readUserTurnState(restarted.stateFile)).receipt_states).toEqual([
    [key, "confirmed"],
  ])
  expect(restarted.state.stopAnswerDue(key)).toBeUndefined()
  await restarted.router.recover()
  expect(restarted.replies).toHaveLength(1)
  expect(restarted.written).toEqual([])
})

// The Stop's answer reached Dispatch, which recorded the withdrawal of the confirmed row. Once the
// saved window has passed, a restarted server's recovery reads that withdrawal in Dispatch's
// thread: it posts no error reply, the withdrawal owes nothing more, and the write receipt stays
// confirmed.
test("a confirmed unread row whose Stop answer reached Dispatch gets no error reply after the saved window", async () => {
  const sequence = 390
  const id = messageId(sequence)
  const key = `${id}#1`
  const recordedAt = 1_000_000
  let now = recordedAt
  const session = await terminalSession({ now: () => now })
  expect(await session.delivery.enqueue(send(sequence), openDelivery)).toBe(true)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  const terminal = terminalStop({
    mark: session.delivery.markWaitingPersonMessages,
    unread: () => [...session.unread],
  })
  const pending = terminal.stop.stopTurn(TURN)
  const { token } = await terminal.armed
  await terminal.keyed
  terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [id], rows: [id] } })
  expect(await pending).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
  await session.state.idle()
  const restarted = await terminalSession({
    stateFile: session.stateFile,
    now: () => now,
    withdrawnAt: "2026-12-11T00:00:05Z",
  })
  expect(restarted.state.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  now = recordedAt + STOP_ANSWER_WINDOW_MS
  await restarted.router.recover()
  expect(restarted.replies).toEqual([])
  expect(restarted.state.stopAnswerDue(key)).toBeUndefined()
  const saved = await readUserTurnState(restarted.stateFile)
  expect(saved.withdrawn_after_write).toBeUndefined()
  expect(saved.receipt_states).toEqual([[key, "confirmed"]])
  expect(restarted.state.receiptConfirmed(key)).toBe(true)
  await restarted.router.recover()
  expect(restarted.replies).toEqual([])
  expect(restarted.written).toEqual([])
})

// The mod stored the row, but its answer comes only after the Stop's commit withdrew the row and
// the Stop named it: the withdrawal is recorded while the Send is still reserved, and the native
// write after it. That withdrawal owes the Stop's answer apart from the write receipt all the
// same, so a restart that lost the answer posts the error reply once the saved window has passed.
test("a row whose write is recorded after the Stop withdrew and named it, and whose Stop answer is lost across a restart, gets the error reply after the saved window and not before", async () => {
  const sequence = 387
  const id = messageId(sequence)
  const key = `${id}#1`
  const recordedAt = 1_000_000
  let now = recordedAt
  const asked = Promise.withResolvers<void>()
  const land = Promise.withResolvers<void>()
  const session = await terminalSession({
    now: () => now,
    write: async (keep) => {
      const row = keep()
      asked.resolve()
      await land.promise
      return row
    },
  })
  const first = session.delivery.enqueue(send(sequence), openDelivery)
  void first.catch(() => undefined)
  try {
    await asked.promise
    const terminal = terminalStop({
      mark: session.delivery.markWaitingPersonMessages,
      unread: () => [...session.unread],
    })
    const pending = terminal.stop.stopTurn(TURN)
    const { token } = await terminal.armed
    await terminal.keyed
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [id], rows: [id] } })
    expect(await pending).toEqual({ outcome: "stopped", withdrawn: [id], withdrawn_attempts: [1] })
    expect(session.state.nativeWritten(key)).toBe(false)
    expect(session.state.receiptConfirmed(key)).toBe(false)
    // The mod's answer lands now, and the router records and confirms the write.
    land.resolve()
    expect(await first).toBe(true)
    await until("the late write's receipt", () => session.state.receiptConfirmed(key))
    await session.state.idle()
    // A new server reads the file. Dispatch's thread has no withdrawal, since the answer was lost.
    now += 1_000
    const restarted = await terminalSession({ stateFile: session.stateFile, now: () => now })
    await restarted.router.recover()
    expect(restarted.replies).toEqual([])
    now = recordedAt + STOP_ANSWER_WINDOW_MS - 1
    await restarted.router.recover()
    expect(restarted.replies).toEqual([])
    now += 1
    await restarted.router.recover()
    expect(restarted.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
    expect(restarted.state.receiptConfirmed(key)).toBe(true)
    expect(restarted.state.stopAnswerDue(key)).toBeUndefined()
    await restarted.router.recover()
    expect(restarted.replies).toHaveLength(1)
    expect(restarted.written).toEqual([])
  } finally {
    land.resolve()
    await first.catch(() => undefined)
  }
})

// The mod stored the row of a person's Send and its answer to that write was lost, so no write of
// the attempt is recorded. A Stop's note withdraws the row, and the save of the Stop's record of
// that withdrawal fails: the record stays in memory and goes again until a save lands, and the
// Stop's answer names the attempt only then, with no error reply. A frame of the attempt under
// another event id reads that record and hands the mod nothing. Controls: a Stop that answers
// before its save lands (`stop-answers-unsaved`); a save that does not go again (`save-once`).
test("a tmux Stop whose save of its record of a row the mod withdrew, whose write is not recorded, fails names the attempt once a later save lands, with no error reply, and a frame of it under another event id hands the mod nothing", async () => {
  const sequence = 360
  const id = messageId(sequence)
  const key = `${id}#1`
  const asked = Promise.withResolvers<void>()
  const lost = Promise.withResolvers<void>()
  let writes = 0
  const session = await terminalSession({
    write: async (keep) => {
      const row = keep()
      writes += 1
      if (writes > 1) return row
      asked.resolve()
      await lost.promise
      throw new Error("the mod link closed before the mod answered")
    },
  })
  const first = session.delivery.enqueue(send(sequence), openDelivery)
  void first.catch(() => undefined)
  try {
    await asked.promise
    const terminal = terminalStop({
      mark: session.delivery.markWaitingPersonMessages,
      unread: () => [...session.unread],
    })
    const pending = watched(terminal.stop.stopTurn(TURN))
    const { token } = await terminal.armed
    await terminal.keyed
    const allowSaves = refuseSaves(session.stateFile)
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn: [id], rows: [id] } })
    await until(
      "the Stop's answer or its failed save",
      () => pending.answered() || stopSaveFailed(session.logs),
    )
    expect(pending.answered()).toBe(false)
    expect(session.state.withdrawal(key)).toBe("")
    await allowSaves()
    expect(await pending.outcome).toEqual({
      outcome: "stopped",
      withdrawn: [id],
      withdrawn_attempts: [1],
    })
    expect(session.state.nativeWritten(key)).toBe(false)
    lost.resolve()
    await expect(first).rejects.toThrow()
    expect(
      await session.delivery.enqueue(
        send(sequence, { eventId: `event-${sequence}-again` }),
        openDelivery,
      ),
    ).toBe("withdrawn")
    expect(session.written).toHaveLength(1)
    await session.router.recover()
    expect(session.replies).toEqual([])
    expect((await readUserTurnState(session.stateFile)).withdrawn).toEqual([[key, ""]])
  } finally {
    lost.resolve()
    await first.catch(() => undefined)
  }
})

/** As many messages as a Stop's answer can name (`AGENT_STREAM_LIMITS.withdrawnMessages`), none of
 *  whose attempts this session holds: rows the mod's note names before another row, which the
 *  answer names as given, so that it leaves that other row out. */
function fullAnswer(): string[] {
  return Array.from({ length: AGENT_STREAM_LIMITS.withdrawnMessages }, (_, index) =>
    messageId(600_000 + index),
  )
}

// The mod's commit names, before the row its note withdrew, as many rows as the Stop's answer can
// name, so the answer leaves that row out. The row is recorded withdrawn. It owes an answer apart
// from its confirmed write receipt (`stopAnswerDue`), so the recovery pass the Stop starts posts
// its error reply at once.
test("a tmux Stop whose answer is full answers a row the mod withdrew, whose write is confirmed, with the Stop's error reply", async () => {
  const id = messageId(361)
  const full = fullAnswer()
  const key = `${id}#1`
  const session = await terminalSession()
  expect(await session.delivery.enqueue(send(361), openDelivery)).toBe(true)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  const terminal = terminalStop({
    mark: session.delivery.markWaitingPersonMessages,
    unread: () => [...session.unread],
  })
  const pending = terminal.stop.stopTurn(TURN)
  const { token } = await terminal.armed
  await terminal.keyed
  terminal.complete({
    stopReason: "aborted",
    stop: { token, withdrawn: [...full, id], rows: [...full, id] },
  })
  expect(await pending).toEqual({
    outcome: "stopped",
    withdrawn: full,
    withdrawn_attempts: full.map(() => null),
  })
  expect(session.state.withdrawal(key)).toBe("")
  await waitFor(
    async () => session.replies.length > 0,
    "the Stop's error reply on the row its full answer left out",
  )
  expect(session.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
})

test("an unnamed confirmed row's error post fails once and is posted by the next recovery pass", async () => {
  const sequence = 385
  const id = messageId(sequence)
  const full = fullAnswer()
  const key = `${id}#1`
  let posts = 0
  const session = await terminalSession({
    now: () => 1_000_000,
    replying: () => {
      posts++
      if (posts === 1) throw new Error("Dispatch is unavailable")
    },
  })
  expect(await session.delivery.enqueue(send(sequence), openDelivery)).toBe(true)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  const terminal = terminalStop({
    mark: session.delivery.markWaitingPersonMessages,
    unread: () => [...session.unread],
  })
  const pending = terminal.stop.stopTurn(TURN)
  const { token } = await terminal.armed
  await terminal.keyed
  terminal.complete({
    stopReason: "aborted",
    stop: { token, withdrawn: [...full, id], rows: [...full, id] },
  })
  expect((await pending).outcome).toBe("stopped")
  await until("the first Stop error post to fail", () =>
    session.logs.some((line) => line.includes("Dispatch is unavailable")),
  )
  // Join the pass the Stop started before asking the next pass to retry the post.
  await session.stopRecoveries[0]
  expect(posts).toBe(1)
  expect(session.replies).toEqual([])
  await session.router.recover()
  expect(posts).toBe(2)
  expect(session.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
  expect(session.state.receiptConfirmed(key)).toBe(true)
  expect(session.state.stopAnswerDue(key)).toBeUndefined()
  expect((await readUserTurnState(session.stateFile)).receipt_states).toEqual([[key, "confirmed"]])
  await session.router.recover()
  expect(posts).toBe(2)
  expect(session.written).toHaveLength(1)
})

// The Stop's commit withdraws a row whose write the mod has not yet answered, and names before it
// as many rows as the Stop's answer can name, so the row is unnamed. The mod's answer lands after
// the recovery pass the Stop started has taken the attempt and before that pass reaches Dispatch:
// the pass then finds the write recorded and confirms it rather than answering the withdrawal.
// The withdrawal still owes the Stop's error reply apart from that receipt, and the next pass
// posts it.
test("an unnamed row whose write lands before the Stop's recovery pass reaches Dispatch still gets the Stop's error reply", async () => {
  const sequence = 388
  const id = messageId(sequence)
  const full = fullAnswer()
  const key = `${id}#1`
  const asked = Promise.withResolvers<void>()
  const land = Promise.withResolvers<void>()
  const reached = Promise.withResolvers<void>()
  const proceed = Promise.withResolvers<void>()
  const session = await terminalSession({
    now: () => 1_000_000,
    write: async (keep) => {
      const row = keep()
      asked.resolve()
      await land.promise
      return row
    },
    recovering: async () => {
      reached.resolve()
      await proceed.promise
    },
  })
  const first = session.delivery.enqueue(send(sequence), openDelivery)
  void first.catch(() => undefined)
  try {
    await asked.promise
    const terminal = terminalStop({
      mark: session.delivery.markWaitingPersonMessages,
      unread: () => [...session.unread],
    })
    const pending = terminal.stop.stopTurn(TURN)
    const { token } = await terminal.armed
    await terminal.keyed
    terminal.complete({
      stopReason: "aborted",
      stop: { token, withdrawn: [...full, id], rows: [...full, id] },
    })
    expect((await pending).outcome).toBe("stopped")
    expect(session.state.withdrawal(key)).toBe("")
    await reached.promise
    // The mod's answer lands while the pass waits for Dispatch: the router records the write at
    // once, and confirms it once the pass lets the attempt go.
    land.resolve()
    await until("the late write's record", () => session.state.nativeWritten(key))
    proceed.resolve()
    expect(await first).toBe(true)
    await session.stopRecoveries[0]
    expect(session.state.receiptConfirmed(key)).toBe(true)
    await session.router.recover()
    expect(session.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
    expect(session.state.receiptConfirmed(key)).toBe(true)
    expect(session.state.stopAnswerDue(key)).toBeUndefined()
    await session.router.recover()
    expect(session.replies).toHaveLength(1)
    expect(session.written).toHaveLength(1)
  } finally {
    land.resolve()
    proceed.resolve()
    await first.catch(() => undefined)
  }
})

// Recovery owns the attempt while it posts the unnamed Stop's error. The mod's delayed write
// answer records native evidence immediately, but its receipt waits behind that owner. Neither
// the posted-error record nor the shared withdrawal's answered callback may confirm that receipt.
for (const failedReceipt of [false, true]) {
  test(
    failedReceipt
      ? "an unnamed row keeps its native receipt across a failed confirmation and restart after the Stop error posts"
      : "an unnamed row acknowledged while the Stop error post waits confirms its native write once and settles the Stop once",
    async () => {
      const sequence = failedReceipt ? 9_002 : 9_000
      const id = messageId(sequence)
      const key = `${id}#1`
      const full = fullAnswer()
      const asked = Promise.withResolvers<void>()
      const land = Promise.withResolvers<void>()
      const posting = Promise.withResolvers<void>()
      const release = Promise.withResolvers<void>()
      const session = await terminalSession({
        now: () => 1_000_000,
        write: async (keep) => {
          const row = keep()
          asked.resolve()
          await land.promise
          return row
        },
        replying: async () => {
          posting.resolve()
          await release.promise
        },
        confirming: () => {
          if (failedReceipt) throw new Error("the native receipt could not be posted")
        },
      })
      const first = session.delivery.enqueue(send(sequence), openDelivery)
      void first.catch(() => undefined)
      try {
        await asked.promise
        const terminal = terminalStop({
          mark: session.delivery.markWaitingPersonMessages,
          unread: () => [...session.unread],
        })
        const pending = terminal.stop.stopTurn(TURN)
        const { token } = await terminal.armed
        await terminal.keyed
        terminal.complete({
          stopReason: "aborted",
          stop: { token, withdrawn: [...full, id], rows: [...full, id] },
        })
        expect((await pending).outcome).toBe("stopped")
        await posting.promise
        expect(session.replyAttempts).toEqual([key])
        expect(session.receipts).toEqual([])
        expect(session.state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
        land.resolve()
        await until("the held post's native write", () => session.state.nativeWritten(key))
        await session.state.idle()
        const observed = await readUserTurnState(session.stateFile)
        expect(observed.receipt_states).toEqual([[key, "written"]])
        expect(observed.withdrawn_after_write).toEqual([key])
        expect(session.receipts).toEqual([])
        release.resolve()
        if (failedReceipt) {
          await expect(first).rejects.toThrow("the native receipt could not be posted")
        } else {
          expect(await first).toBe(true)
        }
        await session.stopRecoveries[0]
        await session.state.idle()
        expect(session.receipts).toEqual([key])
        expect(session.replyAttempts).toEqual([key])
        expect(session.replies).toEqual([{ id, error: STOP_WITHDREW_SEND, followUp: false }])
        expect(session.written).toHaveLength(1)
        const saved = await readUserTurnState(session.stateFile)
        expect(saved.receipt_states).toEqual([[key, failedReceipt ? "written" : "confirmed"]])
        expect(saved.withdrawn_after_write).toBeUndefined()
        expect(session.state.receiptConfirmed(key)).toBe(!failedReceipt)
        expect(session.state.stopAnswerDue(key)).toBeUndefined()
        const recovered = failedReceipt
          ? await terminalSession({
              stateFile: session.stateFile,
              now: () => 1_000_000,
              // Dispatch kept the Stop error, but not the failed native receipt.
              recovered: () => ({ answered: true }),
            })
          : session
        expect(recovered.state.nativeWritten(key)).toBe(failedReceipt)
        expect(recovered.state.stopAnswerDue(key)).toBeUndefined()
        await recovered.router.recover()
        expect(recovered.state.receiptConfirmed(key)).toBe(true)
        expect(recovered.state.stopAnswerDue(key)).toBeUndefined()
        const confirmed = await readUserTurnState(recovered.stateFile)
        expect(confirmed.receipt_states).toEqual([[key, "confirmed"]])
        expect(confirmed.withdrawn_after_write).toBeUndefined()
        if (failedReceipt) {
          expect(recovered.receipts).toEqual([key])
          expect(recovered.replies).toEqual([])
          expect(recovered.replyAttempts).toEqual([])
          expect(recovered.written).toEqual([])
        }
        await recovered.router.recover()
        expect(recovered.receipts).toEqual([key])
        expect(recovered.replyAttempts).toEqual(failedReceipt ? [] : [key])
        expect(recovered.written).toHaveLength(failedReceipt ? 0 : 1)
        expect(session.replyAttempts).toEqual([key])
        expect(session.written).toHaveLength(1)
      } finally {
        land.resolve()
        release.resolve()
        await first.catch(() => undefined)
        await session.stopRecoveries[0]
      }
    },
  )
}

test("a withdrawn written frame settled by recovery skips redundant receipt confirmation and leaves its Stop duty to the owned thread check", async () => {
  const sequence = 9_004
  const id = messageId(sequence)
  const key = `${id}#1`
  const session = await terminalSession({
    restored: key,
    recovered: () => ({ answered: true }),
  })
  await session.state.recordNativeWrite(key)
  await session.state.withdraw(key, "")
  session.state.withdrawalUnnamed(key)
  await session.state.idle()
  let confirmations = 0
  session.state.confirmReceipt = async () => {
    confirmations++
    throw new Error("an already settled frame tried to confirm its receipt again")
  }
  expect(await session.delivery.enqueue(send(sequence), openDelivery)).toBe(true)
  expect(confirmations).toBe(0)
  expect(session.receipts).toEqual([key])
  expect(session.replies).toEqual([])
  expect(session.written).toEqual([])
  expect(session.state.receiptConfirmed(key)).toBe(true)
  expect(session.state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  expect((await readUserTurnState(session.stateFile)).withdrawn_after_write).toEqual([key])
  await session.router.recover()
  expect(session.replies).toEqual([{ id, error: STOP_WITHDREW_SEND }])
  expect(session.replyAttempts).toEqual([key])
  expect(session.state.stopAnswerDue(key)).toBeUndefined()
  expect((await readUserTurnState(session.stateFile)).withdrawn_after_write).toBeUndefined()
  await session.router.recover()
  expect(session.replyAttempts).toEqual([key])
  expect(session.receipts).toEqual([key])
  expect(confirmations).toBe(0)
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
    return undefined
  }
  const state = userTurnState(join(scratch(), "turns.json"), {
    handled: [],
    commands: [],
    rows: [],
  })
  const router = createUserTurnRouter({
    taken: async () => undefined,
    state,
    sessionId: () => SESSION,
    session,
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => {
          accepted.push(id)
          return { message_id: id, body: `Dispatch stored ${id}`, delivery: "steer" }
        },
      } as unknown as DispatchClient),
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
    await terminal.keyed
    const { token } = await terminal.armed
    const after = delivery.enqueue(send(102), openDelivery)
    await settled()
    expect(accepted).toHaveLength(1)
    const withdrawn = rows.splice(0)
    terminal.complete({ stopReason: "aborted", stop: { token, withdrawn } })
    expect(await stop).toEqual({
      outcome: "stopped",
      withdrawn,
      withdrawn_attempts: [...Array(99).fill(null), 1],
    })
    expect(withdrawn).toHaveLength(100)
    expect(await after).toBe(true)
    expect(accepted).toEqual([100, 102].map(messageId))
  } finally {
    // The router records each delivered row in a write this row does not await, and that write
    // makes the row's directory again where it is gone (`writeAtomicStateFile`): it settles before
    // the directory's `afterEach` removes it.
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
    try {
      const terminal = terminalStop({
        sessionId: () => session,
        signal: abort.signal,
        mark: () => ({
          finish: async (stopped) => {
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
      await checking.promise
      if (change === "turn") terminal.move("next-turn")
      if (change === "state") terminal.reportState(undefined)
      if (change === "session") session = "another-session"
      if (change === "abort") abort.abort()
      if (change === "deadline") jest.advanceTimersByTime(3_000)
      if (change === "aborted-completion") {
        terminal.complete({
          stopReason: "aborted",
          stop: { token: (await terminal.armed).token, withdrawn: [messageId(10)] },
        })
      }
      resume.resolve()
      expect(await stopped).toMatchObject({
        outcome: change === "deadline" ? "cannot_stop" : "nothing",
      })
      expect(terminal.arms).toHaveLength(1)
      expect(terminal.cancellations).toEqual([(await terminal.armed).token])
      expect(writes).toBe(0)
      expect(finishes).toEqual([false])
    } finally {
      resume.resolve()
      if (change === "deadline") jest.useRealTimers()
    }
  },
)

/** The router's retry timer of an owed handoff record as a row drives it: each wait the router asks
 *  is listed in `waits`, and its try runs only at `fire`. */
function manualRetries() {
  const waits: number[] = []
  const pending: (() => void)[] = []
  return {
    waits,
    waiting: () => pending.length,
    retryAfter: (retry: () => void, ms: number): void => {
      waits.push(ms)
      pending.push(retry)
    },
    fire: (): void => {
      for (const retry of pending.splice(0)) retry()
    },
  }
}

/** Dispatch's router's answer to a route its build does not serve (`writeNoRoute`), as a Dispatch
 *  older than the handoff record answers that record. */
function noHandoffRoute(): DispatchServiceError {
  return new DispatchServiceError("NO_ROUTE", 404, "no route for POST /api/v1/messages/handoff", {
    hint: "GET /api/v2 lists every route",
  })
}

/** Resolves once the rig's held handoff record waits for its next try, or a line reached the
 *  bridge. */
async function heldOrWritten(
  rig: Awaited<ReturnType<typeof bridge>>,
  retries: ReturnType<typeof manualRetries>,
): Promise<void> {
  await until(
    "the held record's next try, or a line at the bridge",
    () => retries.waiting() > 0 || rig.requests.length > 0,
  )
}

// In a session that keeps records, an owed handoff record Dispatch's router answers 404 NO_ROUTE
// holds its frame in place, so a later Send queued behind it waits unwritten; at
// HANDOFF_ROUTE_RECHECK_MS the frame is handed over and the later Send follows, in order, and the
// record is asked again late until Dispatch takes it, which stderr names. Controls: the
// fail-and-resend form, under which the frame fails and the later Send goes first; one that never
// records the Send after the bound.
test("in a session that keeps records, a Send whose owed handoff record Dispatch's router answers 404 NO_ROUTE holds its place with a later Send behind it, goes at HANDOFF_ROUTE_RECHECK_MS with the later Send after it, and gets its record late", async () => {
  let now = Date.now()
  const start = now
  const retries = manualRetries()
  let refusal: () => Error | undefined = noHandoffRoute
  const rig = await bridge(undefined, undefined, {
    receipts: true,
    now: () => now,
    handoffPending: (id) => id === messageId(1),
    handoff: () => refusal(),
    retryAfter: retries.retryAfter,
  })
  try {
    const sends = [
      rig.delivery.enqueue(send(1), openDelivery),
      rig.delivery.enqueue(send(2), openDelivery),
    ]
    await heldOrWritten(rig, retries)
    expect(rig.requests).toEqual([])
    now = start + HANDOFF_ROUTE_RECHECK_MS - 1
    retries.fire()
    await until("the record asked again", () => rig.handoffsAsked.length === 2)
    await heldOrWritten(rig, retries)
    expect(rig.requests).toEqual([])
    now = start + HANDOFF_ROUTE_RECHECK_MS
    retries.fire()
    const first = await rig.next(0)
    expect(first.line.message).toBe(messageId(1))
    expect(rig.handoffsRecorded).toEqual([])
    expect(retries.waiting()).toBe(1)
    refusal = () => undefined
    retries.fire()
    await until("the late record", () => rig.handoffsRecorded.length > 0)
    expect(rig.handoffsRecorded).toEqual([messageId(1)])
    first.answer({ ok: true })
    const later = await rig.next(1)
    expect(later.line.message).toBe(messageId(2))
    later.answer({ ok: true })
    await Promise.all(sends)
    expect(
      rig.logs.filter(
        (line) => line.includes("took the handoff record") && line.includes(messageId(1)),
      ),
    ).toHaveLength(1)
  } finally {
    rig.close()
  }
})

// So does every failure of the record that says nothing of whether Dispatch can take it, with no
// bound: a rate limit, an authentication failure, a 5xx, a timeout and a Dispatch that is down each
// hold the frame in place past the route's bound, on the same timer, so no later Send overtakes
// it, and both go in order once Dispatch takes the record, the later Send after a record of its
// own. Control: a version that gives up on every refusal.
for (const [answer, error] of [
  [
    "Dispatch's 429",
    () => new DispatchServiceError("RATE_LIMITED", 429, "too many requests", {}, 1_000),
  ],
  [
    "Dispatch's 401",
    () =>
      new DispatchServiceError("UNAUTHENTICATED", 401, "the session's credentials are not taken"),
  ],
  ["Dispatch's 500", () => new DispatchServiceError("INTERNAL", 500, "internal server error")],
  ["a timeout", () => new DOMException("The operation timed out.", "TimeoutError")],
  ["no answer from a Dispatch that is down", () => new TypeError("fetch failed")],
] as const) {
  test(`in a session that keeps records, a Send whose owed handoff record is answered with ${answer} holds its place past the route's bound with a later Send behind it, and both go in order once Dispatch takes the record`, async () => {
    let now = Date.now()
    const retries = manualRetries()
    let refusal: Error | undefined = error()
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      now: () => now,
      handoffPending: (id) => id === messageId(1),
      handoff: () => refusal,
      retryAfter: retries.retryAfter,
    })
    try {
      const sends = [
        rig.delivery.enqueue(send(1), openDelivery),
        rig.delivery.enqueue(send(2), openDelivery),
      ]
      await heldOrWritten(rig, retries)
      now += HANDOFF_ROUTE_RECHECK_MS
      for (const asked of [2, 3]) {
        retries.fire()
        await until("the record asked again", () => rig.handoffsAsked.length === asked)
        await heldOrWritten(rig, retries)
      }
      expect(rig.requests).toEqual([])
      expect(retries.waits).toHaveLength(3)
      refusal = undefined
      retries.fire()
      const first = await rig.next(0)
      expect(first.line.message).toBe(messageId(1))
      first.answer({ ok: true })
      const later = await rig.next(1)
      expect(later.line.message).toBe(messageId(2))
      later.answer({ ok: true })
      await Promise.all(sends)
      expect(rig.handoffsRecorded).toEqual([messageId(1), messageId(2)])
      expect(rig.replies).toEqual([])
      expect(
        rig.logs.filter(
          (line) =>
            line.includes("has no route for a Send's handoff record") ||
            line.includes("refused the handoff record"),
        ),
      ).toEqual([])
    } finally {
      rig.close()
    }
  })
}

// Dispatch's own refusal of the record for good gives the Send up there too: its frame settles with
// nothing handed over, its reservation retired with no reply owed, stderr names the cause, and the
// later Send goes on, after a record of its own.
for (const [refusal, error] of [
  [
    "404 MESSAGE_NOT_FOUND",
    () => new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found"),
  ],
  [
    "403 ACCEPT_FORBIDDEN",
    () =>
      new DispatchServiceError(
        "ACCEPT_FORBIDDEN",
        403,
        "only the session that accepted this attempt records its handoff",
      ),
  ],
] as const) {
  test(`in a session that keeps records, a Send whose handoff record Dispatch refuses with its own ${refusal} is given up unhanded with no reply, and the later Send goes on`, async () => {
    const retries = manualRetries()
    const rig = await bridge(undefined, undefined, {
      receipts: true,
      handoffPending: (id) => id === messageId(1),
      handoff: (id) => (id === messageId(1) ? error() : undefined),
      retryAfter: retries.retryAfter,
    })
    try {
      const first = rig.delivery.enqueue(send(1), openDelivery)
      let settledFirst: unknown
      void first.then((outcome) => {
        settledFirst = outcome
      })
      const second = rig.delivery.enqueue(send(2), openDelivery)
      const later = await rig.next(0)
      expect(later.line.message).toBe(messageId(2))
      expect(settledFirst).toBe("refused")
      later.answer({ ok: true })
      await second
      expect(rig.requests).toHaveLength(1)
      expect(rig.handoffsAsked).toEqual([messageId(1), messageId(2)])
      expect(retries.waits).toEqual([])
      expect(rig.state.canRecover(`${messageId(1)}#1`)).toBe(false)
      expect(rig.replies).toEqual([])
      const said = rig.logs.filter((line) => line.includes("refused the handoff record"))
      expect(said).toHaveLength(1)
      expect(said[0]).toContain(messageId(1))
    } finally {
      rig.close()
    }
  })
}
