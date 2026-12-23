import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { MOVED_COMMAND_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import {
  type NativeRowSync,
  readClaudeNativeUserRows,
  TranscriptRowMissingError,
} from "../src/claude-transcript"
import {
  type ChannelDeliveryPath,
  type ChannelSession,
  claudeNativeTranscript,
  createChannelDelivery,
  restoredNativeUserRows,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TakenMessage } from "../src/taken-messages"
import {
  createUserTurnRouter,
  NATIVE_WRITE_UNKNOWN_REPLY,
  STOP_WITHDREW_SEND,
  type UserTurnRouter,
} from "../src/user-turn-router"
import { readUserTurnState, type UserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  bridgeRow,
  liveRow,
  openDelivery,
  personSend,
  sessionOptions,
  settled,
  transcriptOf,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
afterEach(resetUserTurnAcceptsForTests)
const scratch = useScratchState()
const SESSION = "ses_claude"
const MESSAGE = "native-message-not-a-uuid"
const KEY = `${MESSAGE}#7`
/** The restored Send of attempt 7 whose frames the restarted pane's channel takes: a frame names
 *  its Dispatch message by a UUID, and the bridge's row of the Send names that and the attempt
 *  (`inboxAttemptUUID`). */
const SEND = "55555555-5555-4555-8555-555555555555"
const SEND_KEY = `${SEND}#7`
/** A person's new Send to the restarted pane, unrelated to anything it restored. */
const FRESH = "66666666-6666-4666-8666-666666666666"

/** The row the Legion bridge writes for the Send of attempt `attempt` of `messageId`. */
function sendRow(messageId: string, attempt: number): string {
  return bridgeRow(inboxAttemptUUID({ messageId, attempt }))
}

for (const mode of ["written", "unreadable", "missing", "no-candidate"] as const) {
  test(`restore reads native rows before routing and fails closed only for candidates (${mode})`, async () => {
    const directory = scratch()
    const file = userTurnStateFile(directory, SESSION)
    await mkdir(dirname(file), { recursive: true })
    await writeFile(
      file,
      JSON.stringify({
        handled: [KEY],
        receipt_states: mode === "no-candidate" ? [] : [[KEY, "reserved"]],
      }),
    )
    const config = join(directory, "claude-config")
    const transcript = transcriptOf(directory)
    await mkdir(dirname(transcript), { recursive: true })
    if (mode === "written") {
      await writeFile(transcript, sendRow(MESSAGE, 7))
    } else if (mode === "unreadable") {
      await mkdir(transcript)
    }
    const read = Promise.withResolvers<void>()
    const recovery = Promise.withResolvers<void>()
    const trace: string[] = []
    let routing: { state: UserTurnState; router: UserTurnRouter } | undefined
    const requests: string[] = []
    const takes: TakenMessage[] = []
    const identity = new SessionIdentity(SESSION, directory)
    const starting = startChannelSession(
      sessionOptions(identity, directory, {
        nativeUserRows: async () => {
          trace.push("read")
          await read.promise
          return await readClaudeNativeUserRows(config, SESSION)
        },
        router: (state, reply) => {
          trace.push("router")
          const router = createUserTurnRouter({
            taken: async (take) => {
              takes.push(take)
            },
            state,
            reply,
            sessionId: () => SESSION,
            session: modSession({
              link: {
                connected: () => false,
                request: async () => {
                  throw new Error("no mod handoff")
                },
              },
              warn: () => undefined,
            }),
            inbox: {
              rows: "attempt",
              notification: async () => {
                throw new Error("the restored native Send was handed over again")
              },
            },
            dispatch: async () =>
              withHandoffRoutes({
                recoverMessageDelivery: async () => {
                  requests.push("recover")
                  await recovery.promise
                  return {
                    message_id: MESSAGE,
                    body: "stored words",
                    delivery: "steer",
                    write_receipt: "pending",
                  }
                },
                confirmMessageDeliveryWritten: async () => {
                  requests.push("written")
                },
              } as unknown as DispatchClient),
            effortPicked: () => undefined,
            refreshSettings: () => undefined,
            warn: () => undefined,
          })
          routing = { state, router }
          return router
        },
      }),
    )
    const stopQueue = (): ChannelDeliveryPath =>
      createChannelDelivery({
        identity,
        routing: () => routing,
        notifier: { notification: async () => "taken" },
        bridgeQueue: true,
        reply: async () => {
          throw new Error("a restored Send got a Stop error")
        },
        stderr: () => undefined,
      })
    try {
      await waitFor(async () => trace.length > 0, "the transcript read before routing")
      expect(trace).toEqual(mode === "no-candidate" ? ["router"] : ["read"])
      read.resolve()
      await starting
      if (mode === "no-candidate") {
        expect(trace).toEqual(["router"])
        expect(routing).toBeDefined()
        expect(requests).toEqual([])
        expect(takes).toEqual([])
        return
      }
      if (routing === undefined) throw new Error("the restored router is absent")
      if (mode !== "written") {
        // A failed read proves neither way: the router stands, the restored candidate alone
        // waits, and a recovery pass asks Dispatch nothing of it while the read keeps failing.
        await routing.router.recover()
        expect(routing.state.nativeWritten(KEY)).toBe(false)
        expect(requests).toEqual([])
        expect(takes).toEqual([])
        expect(await stopQueue().markWaitingPersonMessages().finish([])).toEqual([])
        expect(routing.state.withdrawal(KEY)).toBeUndefined()
        expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "reserved"]])
        return
      }
      expect(routing.state.nativeWritten(KEY)).toBe(true)
      // Claude Code has the restored Send, its own row says, so the session whose record restored
      // it records the Send's take, as the live path records one once the bridge took the Send.
      await waitFor(async () => takes.length > 0, "the take of the restored Send")
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "reserved"]])
      expect(await stopQueue().markWaitingPersonMessages().finish([])).toEqual([])
      expect(routing.state.withdrawal(KEY)).toBeUndefined()
      await waitFor(async () => requests.includes("recover"), "the authorization of attempt 7")
      expect(requests).toEqual(["recover"])
      recovery.resolve()
      await waitFor(
        async () => routing?.state.receiptConfirmed(KEY) === true,
        "the recovered native receipt",
      )
      expect(requests).toEqual(["recover", "written"])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      read.resolve()
      recovery.resolve()
      const session = await starting
      await settled()
      await session.shutdown()
    }
  })
}

/**
 * A restarted Legion pane over a turn file holding `restored`, whose bridge transcript is at
 * `transcript` (`rows` written there before the start; none means no transcript at all) and is
 * read with Claude Code's own reader at each read, counted in `reads`, or with `nativeUserRows`,
 * given that read and the Claude Code config directory the transcript is under. Its router
 * answers on `replies`, records each take in `takes`, hands Sends to the bridge's inbox (`lines`),
 * and asks a Dispatch that answers each recovery accepted and unwritten, settled once a reply to
 * it was posted, here or before the restart where the file holds its attempt confirmed, and for
 * each message of `settled`, which an answer before the restart settled; it records each request
 * in `requests`; `cards` hears each card its channel
 * shows. `replying` runs each reply's post (`post`), as the test orders it, given the pane's
 * routing, also for the pass the restore starts before the pane is returned; `rowSync` makes a
 * Send's row durable before its write is saved, where given.
 */
async function restartedPane(input: {
  readonly restored: Record<string, unknown>
  readonly rows?: readonly string[]
  readonly nativeUserRows?: (
    read: () => Promise<ReadonlySet<string>>,
    config: string,
  ) => Promise<ReadonlySet<string>>
  readonly replying?: (
    post: () => void,
    routing: () => { readonly state: UserTurnState; readonly router: UserTurnRouter } | undefined,
  ) => Promise<void>
  readonly rowSync?: NativeRowSync
  readonly settled?: readonly string[]
}) {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify(input.restored))
  const config = join(directory, "claude-config")
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  if (input.rows !== undefined) await writeFile(transcript, input.rows.map(bridgeRow).join(""))
  const reads: string[] = []
  const requests: string[] = []
  const replies: string[] = []
  const lines: string[] = []
  const cards: string[] = []
  const takes: TakenMessage[] = []
  // Dispatch answers an attempt settled once a reply's reason is stored, as it is for each attempt
  // the file holds confirmed.
  const { receipt_states: receipts = [] } = input.restored as {
    readonly receipt_states?: readonly (readonly [string, string])[]
  }
  const answered = new Set<string>([
    ...receipts
      .filter(([, receipt]) => receipt === "confirmed")
      .map(([key]) => key.slice(0, key.lastIndexOf("#"))),
    ...(input.settled ?? []),
  ])
  let routing: { state: UserTurnState; router: UserTurnRouter } | undefined
  const client = {
    recoverMessageDelivery: async (id: string) => {
      requests.push(`recover ${id}`)
      return {
        message_id: id,
        body: `stored ${id}`,
        delivery: "steer",
        write_receipt: "pending",
        ...(answered.has(id) ? { answered: true } : {}),
      }
    },
    acceptMessageDelivery: async (id: string) => {
      requests.push(`accept ${id}`)
      if (id === SEND) throw new Error("the restored Send must not get a fresh accept")
      return {
        message_id: id,
        body: `stored ${id}`,
        delivery: "steer",
        write_receipt: "pending",
      }
    },
    confirmMessageDeliveryWritten: async (id: string) => {
      requests.push(`written ${id}`)
    },
    deliveryReply: async (
      _resource: string,
      id: string,
      reply: { readonly body?: string; readonly error?: string },
    ) => {
      requests.push(`reply ${id}: ${reply.error ?? reply.body ?? ""}`)
      answered.add(id)
      return {}
    },
  } as unknown as DispatchClient
  const identity = new SessionIdentity(SESSION, directory)
  const { rowSync } = input
  const session: ChannelSession = await startChannelSession(
    sessionOptions(identity, directory, {
      nativeUserRows: async () => {
        reads.push("read")
        const read = () => readClaudeNativeUserRows(config, SESSION)
        return await (input.nativeUserRows?.(read, config) ?? read())
      },
      ...(rowSync === undefined ? {} : { nativeRowSync: () => rowSync }),
      router: (state) => {
        const router = createUserTurnRouter({
          taken: async (take) => {
            takes.push(take)
          },
          state,
          reply: async (delivery, result) => {
            const post = (): void => {
              replies.push(`${delivery.id}: ${result.error ?? result.body ?? ""}`)
              answered.add(delivery.id)
            }
            await (input.replying ?? (async (posting) => posting()))(post, () => routing)
            return undefined
          },
          sessionId: () => identity.id,
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("no mod handoff")
              },
            },
            warn: () => undefined,
          }),
          inbox: {
            rows: "attempt",
            notification: async (line) => {
              lines.push(line.messageId ?? line.content)
              return "taken"
            },
          },
          dispatch: async () => withHandoffRoutes(client),
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          warn: () => undefined,
        })
        routing = { state, router }
        return router
      },
    }),
  )
  const channel = createChannelDelivery({
    identity,
    routing: () => routing,
    notifier: {
      notification: async (line) => {
        cards.push(line.content)
        return "taken"
      },
    },
    bridgeQueue: true,
    reply: async () => {
      throw new Error("the channel posted a refusal of its own")
    },
    stderr: () => undefined,
  })
  return {
    file,
    identity,
    transcript,
    session,
    channel,
    reads,
    requests,
    replies,
    lines,
    cards,
    takes,
    routing: () => routing,
  }
}

// A process held Send A of attempt 7 reserved and handed it to the Legion bridge, then died
// before the bridge answered; the bridge keeps the line. The turn file holds receipt states and
// no records, and the restarted process reads the transcript before the bridge writes A, so the
// read finds no row of it: A may have been handed over, so the restore's pass answers it
// cannot-tell once and hands nothing over, a Stop leaves it, and its frame hands nothing over
// again. The bridge then writes A, and Claude Code's live append of that row carries the bridge's
// id of that attempt (`inboxAttemptUUID`): A's own row, which A's record then rests on, so a sync
// that finds it durable supersedes the cannot-tell answer, which records A's take once, as the
// live path records it, and the next pass posts A's write receipt once. A row of another id that
// says the same, or an assistant row, is no row of A. Controls: the answered record not resting
// on its own row (`restored-answer-unrested`); a supersession that records no take
// (`superseded-take-unrecorded`).
test("a restored Send of a file with no records whose own row the bridge writes after the restore's cannot-tell reply gets one written receipt and one take, and nothing is handed over again", async () => {
  const pane = await restartedPane({
    restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    expect(pane.reads).toEqual(["read"])
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    expect(routing.state.withdrawal(SEND_KEY)).toBeUndefined()
    expect(await pane.channel.enqueue(personSend(SEND, 7), openDelivery)).toBe(true)
    expect(pane.lines).toEqual([])
    expect(pane.cards).toEqual([])

    await appendFile(pane.transcript, sendRow(SEND, 7))
    const row = liveRow(inboxAttemptUUID({ messageId: SEND, attempt: 7 }))
    routing.router.observe({ ...row, uuid: "unrelated-row-with-equal-text" })
    routing.router.observe({ ...row, message: { ...row.message, type: "assistant" } })
    await routing.router.idle()
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
    expect(pane.takes).toEqual([])
    routing.router.observe(row)
    await routing.router.idle()
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(true)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])

    await routing.router.recover()
    await routing.router.recover()
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(pane.requests.filter((request) => request.startsWith("accept"))).toEqual([])
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    expect(pane.lines).toEqual([])
    expect(pane.cards).toEqual([])
    expect(routing.state.withdrawal(SEND_KEY)).toBeUndefined()
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

/** A live append of the bridge's row of the restored Send of attempt 7 (`inboxAttemptUUID`). */
const ownRow = () => liveRow(inboxAttemptUUID({ messageId: SEND, attempt: 7 }))

// The restored Send A of attempt 7, of a file with receipt states and no records, whose restore
// read found no row of it, gets the cannot-tell reply from a pass. A's own row lands while that
// reply posts, or once it posted and before its record is saved, and rests A on that row
// (`restOnOwnRow`). The record step saves the answer posted, the cannot-tell answer posted on that
// row, not a receipt confirmed, and starts at once the sync that supersedes it: one cannot-tell
// reply, then one write receipt at the next pass, and one take, which the row's count recorded.
// Control: a record step that saves whatever record stands as answered, confirming a record that
// rests on the attempt's own row (`posted-record-confirms-standing`).
test.each([
  ["while that reply posts", "while"],
  ["after that reply posted and before its record", "after"],
] as const)(
  "a restored Send of a file with no records whose own row lands %s gets one cannot-tell reply, then one write receipt, and one take",
  async (_when, when) => {
    const pane = await restartedPane({
      restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
      rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
      replying: async (post, routing) => {
        if (when === "while") routing()?.router.observe(ownRow())
        post()
        if (when === "after") routing()?.router.observe(ownRow())
      },
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      await routing.router.recover()
      expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
      await routing.router.idle()
      expect(routing.state.nativeWritten(SEND_KEY)).toBe(true)
      await routing.router.recover()
      await routing.router.recover()
      expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
      expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
      expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
      expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])
      expect(pane.lines).toEqual([])
    } finally {
      await settled()
      await pane.session.shutdown()
    }
  },
)

// The same Send, whose own row lands while its cannot-tell reply posts, and whose superseding sync
// then waits for that row's fsync. That sync is an action on the attempt, so a frame of A that
// comes meanwhile waits for it, then reads A written and takes its write: one write receipt in all,
// and no second at the next pass. Control: a record step that saves whatever record stands as
// answered (`posted-record-confirms-standing`).
test("a frame of a restored Send that comes while the sync superseding its cannot-tell answer runs waits for that sync, and one write receipt posts in all", async () => {
  const fsync = Promise.withResolvers<void>()
  let syncs = 0
  const pane = await restartedPane({
    restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
    replying: async (post, routing) => {
      routing()?.router.observe(ownRow())
      post()
    },
    rowSync: {
      sync: async () => {
        syncs += 1
        await fsync.promise
        return "synced"
      },
      held: async () => false,
      holds: async () => false,
      close: async () => undefined,
    },
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    // A pass that starts while the superseding sync waits for its fsync waits for that sync too
    // (`supersedable`), and the restore's own pass may have ended before this one starts, so the
    // row releases the fsync before it awaits the pass.
    const passing = routing.router.recover()
    await waitFor(async () => syncs === 1, "the sync that supersedes the cannot-tell answer")
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    const frame = pane.channel.enqueue(personSend(SEND, 7), openDelivery)
    await settled()
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toEqual([])
    fsync.resolve()
    expect(await frame).toBe(true)
    await passing
    await routing.router.idle()
    await routing.router.recover()
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    expect(pane.lines).toEqual([])
  } finally {
    fsync.resolve()
    await settled()
    await pane.session.shutdown()
  }
})

/** A turn file a pane whose bridge took receipts saved for the Send of attempt 7: the bridge
 *  answered its line transcript_unread, the cannot-tell reply confirmed its receipt, and the
 *  bridge's settled line came on the attempt's own row, so the watch holds its take. `withdrawn`
 *  adds a Stop's withdrawal, `after-write` one that owes its answer apart from the receipt. */
function takenWatchFile(withdrawn?: "withdrawn" | "after-write"): Record<string, unknown> {
  return {
    handled: [SEND_KEY],
    receipt_states: [[SEND_KEY, "confirmed"]],
    late_writes: [
      {
        key: SEND_KEY,
        uuid: inboxAttemptUUID({ messageId: SEND, attempt: 7 }),
        row: true,
        take: true,
      },
    ],
    ...(withdrawn === undefined
      ? {}
      : { withdrawn: [[SEND_KEY, "stopped"]], withdrawn_recorded_at: [[SEND_KEY, 1]] }),
    ...(withdrawn === "after-write" ? { withdrawn_after_write: [SEND_KEY] } : {}),
  }
}

/** A sync of the restored pane's rows that counts each sync in `syncs`. */
function countedSync(syncs: { count: number }): NativeRowSync {
  return {
    sync: async () => {
      syncs.count += 1
      return "synced"
    },
    held: async () => false,
    holds: async () => false,
    close: async () => undefined,
  }
}

// The pane of `takenWatchFile` comes back beside a bridge that takes no receipts, whose session
// keeps records and no watches, and Dispatch answers the attempt settled, since its reply's reason
// is stored. The restore rests the attempt on the watch's row, its own, by identity, and counts the
// take as native evidence of its write, so the pass alone, with no frame, syncs the row once and
// posts one write receipt. Controls: a restore that keeps the watch and posts its receipt with no
// sync (`record-session-keeps-watches`); one that counts no native evidence for the take, so the
// pass only confirms the record Dispatch answers settled (`taken-watch-unproven`).
test("a watch whose take came, restored by a session that keeps records, gets one sync and one write receipt from its record, and nothing more", async () => {
  const syncs = { count: 0 }
  const pane = await restartedPane({
    restored: takenWatchFile(),
    rows: [inboxAttemptUUID({ messageId: SEND, attempt: 7 })],
    rowSync: countedSync(syncs),
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    await routing.router.idle()
    await routing.router.recover()
    expect(syncs.count).toBe(1)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([])
    expect(pane.lines).toEqual([])
    expect((await readUserTurnState(pane.file)).late_writes).toBeUndefined()
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

// The same pane, where the Send's frame comes back as well: the frame and the passes reach the
// attempt one at a time, so one sync and one write receipt in all. Control:
// `taken-watch-unproven`.
test("a frame of a watched Send whose take came, restored by a session that keeps records, gets one sync and one write receipt in all", async () => {
  const syncs = { count: 0 }
  const pane = await restartedPane({
    restored: takenWatchFile(),
    rows: [inboxAttemptUUID({ messageId: SEND, attempt: 7 })],
    rowSync: countedSync(syncs),
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await pane.channel.enqueue(personSend(SEND, 7), openDelivery)
    await routing.router.idle()
    await routing.router.recover()
    expect(syncs.count).toBe(1)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([])
    expect(pane.lines).toEqual([])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

// A second restart over the file the first one saved once the write receipt posted: the record is
// confirmed, so that restart syncs nothing and posts nothing. Control: `taken-watch-unproven`.
test("a second restart after a restored watch's write receipt posted syncs and posts nothing", async () => {
  const own = inboxAttemptUUID({ messageId: SEND, attempt: 7 })
  const first = { count: 0 }
  const pane = await restartedPane({
    restored: takenWatchFile(),
    rows: [own],
    rowSync: countedSync(first),
  })
  let saved: Record<string, unknown>
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    await routing.router.idle()
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    saved = { ...(await readUserTurnState(pane.file)) }
  } finally {
    await settled()
    await pane.session.shutdown()
  }
  const second = { count: 0 }
  const again = await restartedPane({ restored: saved, rows: [own], rowSync: countedSync(second) })
  try {
    const routing = again.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    await routing.router.idle()
    await routing.router.recover()
    expect(second.count).toBe(0)
    expect(again.requests.filter((request) => request.startsWith("written "))).toEqual([])
    expect(again.replies).toEqual([])
    expect(again.lines).toEqual([])
  } finally {
    await settled()
    await again.session.shutdown()
  }
})

// The same watched Send, which a Stop withdrew and named Not run: the file holds the withdrawal,
// which the restore keeps, so the take is no evidence and no receipt posts, while a withdrawal
// that owes its answer apart from the receipt (`withdrawn_after_write`), whose receipt the
// receipt bridge's session posted at the settled line, gets that one receipt. Controls: a
// restore that counts every take, withdrawn or not (`taken-watch-over-withdrawal`), for the
// first; `taken-watch-unproven` for the second.
test.each([
  ["withdrawn keeps its withdrawal and gets no write receipt", "withdrawn", 0],
  ["withdrawn after its write gets its one write receipt", "after-write", 1],
] as const)(
  "a restored watch whose take came and whose Send a Stop %s",
  async (_name, withdrawn, receipts) => {
    const pane = await restartedPane({
      restored: takenWatchFile(withdrawn),
      rows: [inboxAttemptUUID({ messageId: SEND, attempt: 7 })],
      rowSync: countedSync({ count: 0 }),
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      await routing.router.recover()
      await routing.router.idle()
      await routing.router.recover()
      await routing.router.idle()
      expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(
        receipts,
      )
      expect(routing.state.withdrawal(SEND_KEY)).toBe("stopped")
      expect(pane.lines).toEqual([])
    } finally {
      await settled()
      await pane.session.shutdown()
    }
  },
)

// A pane whose bridge took receipts recorded the write of the Send of attempt 7 and saved it
// written, its receipt waiting for the bridge's take, and the agent's own reply then settled the
// attempt in Dispatch. The pane comes back beside a bridge that takes no receipts: the restore
// reads the transcript for that Send alone, finds its own row, rests the attempt on it and counts
// the recorded write, so the pass syncs that row once and posts one write receipt, though Dispatch
// answers the attempt settled. Controls: a restore that counts no native evidence for such a write,
// so the pass only confirms the record (`take-pending-unproven`); a restore that reads the
// transcript for no such Send, which then has no read to count it on (`take-pending-not-read`).
test("a Send saved written while its receipt awaited the bridge's take, which Dispatch answers settled, gets one sync and one write receipt after a restart that keeps records", async () => {
  const syncs = { count: 0 }
  const pane = await restartedPane({
    restored: {
      handled: [SEND_KEY],
      receipt_states: [[SEND_KEY, "written"]],
      take_pending: [SEND_KEY],
    },
    rows: [inboxAttemptUUID({ messageId: SEND, attempt: 7 })],
    rowSync: countedSync(syncs),
    settled: [SEND],
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    expect(pane.reads).toEqual(["read"])
    await routing.router.idle()
    await routing.router.recover()
    expect(syncs.count).toBe(1)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([])
    expect(pane.lines).toEqual([])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

// The same written Send, where the restore's read of the transcript holds no row of it or fails,
// and the transcript holds no row of it for the pass's own read either, which the stand-in sync
// answers as such a transcript does (`holds`): nothing counts its write, so it rests on its own row
// as a Send no bridge took, and Dispatch's settled answer confirms it with no sync, no write receipt
// and no reply. Control: a restore that counts every such Send written, read or not
// (`take-pending-counted-unread`).
test.each([
  ["holds no row of it", false],
  ["fails", true],
] as const)(
  "a Send saved written while its receipt awaited the bridge's take, whose restore read %s, is not counted written, and Dispatch's settled answer confirms it with no sync",
  async (_name, fails) => {
    const syncs = { count: 0 }
    const pane = await restartedPane({
      restored: {
        handled: [SEND_KEY],
        receipt_states: [[SEND_KEY, "written"]],
        take_pending: [SEND_KEY],
      },
      rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
      ...(fails
        ? {
            nativeUserRows: async () => {
              throw new Error("the transcript is not readable yet")
            },
          }
        : {}),
      rowSync: countedSync(syncs),
      settled: [SEND],
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
      await routing.router.recover()
      await routing.router.idle()
      await routing.router.recover()
      expect(pane.reads).toEqual(["read"])
      expect(syncs.count).toBe(0)
      expect(pane.requests.filter((request) => request === `written ${SEND}`)).toEqual([])
      expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
      expect(pane.replies).toEqual([])
      expect(pane.lines).toEqual([])
    } finally {
      await settled()
      await pane.session.shutdown()
    }
  },
)

// The same written Send, where the restore's read fails and the transcript holds the Send's own row:
// the first pass reads the transcript once, with no wait, finds that row and counts the write, so
// Dispatch's settled answer gets one sync and one write receipt. Control: a pass that reads nothing
// for such a Send (`take-pending-unread-by-pass`).
test("a Send saved written while its receipt awaited the bridge's take, whose restore read fails, is counted by the pass's read of its row and gets one sync and one write receipt", async () => {
  const own = inboxAttemptUUID({ messageId: SEND, attempt: 7 })
  const syncs = { count: 0 }
  const pane = await restartedPane({
    restored: {
      handled: [SEND_KEY],
      receipt_states: [[SEND_KEY, "written"]],
      take_pending: [SEND_KEY],
    },
    rows: [own],
    nativeUserRows: async () => {
      throw new Error("the transcript is not readable yet")
    },
    rowSync: {
      ...countedSync(syncs),
      holds: async (rows) => (typeof rows === "function" ? rows() : rows).has(own),
    },
    settled: [SEND],
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    await routing.router.idle()
    await routing.router.recover()
    expect(pane.reads).toEqual(["read"])
    expect(syncs.count).toBe(1)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([])
    expect(pane.lines).toEqual([])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

/** A sync of the restored pane's rows that counts each sync in `syncs` and finds no row, as a
 *  transcript that lost the row after something counted its write. */
function missingRowSync(syncs: { count: number }): NativeRowSync {
  return {
    sync: async () => {
      syncs.count += 1
      throw new TranscriptRowMissingError()
    },
    held: async () => false,
    holds: async () => false,
    close: async () => undefined,
  }
}

// A write the restore counts on evidence other than a sync of its row, whose sync then finds that
// row missing from the transcript: the pass that meets the missing row saves the cannot-tell answer
// owed, which drops the count, and asks Dispatch once more. A Send still unwritten there gets the
// cannot-tell reply once; a watch whose take came, which Dispatch answers settled, is confirmed
// with nothing posted. No later pass syncs the row again or posts more. Control: a pass that only
// warns of the missing row, as recovery does (`counted-missing-only-warns`).
test.each([
  [
    "a Send saved written while its receipt awaited the bridge's take, unwritten at Dispatch,",
    {
      handled: [SEND_KEY],
      receipt_states: [[SEND_KEY, "written"]],
      take_pending: [SEND_KEY],
    },
    [`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`],
  ],
  ["a watch whose take came, settled at Dispatch,", takenWatchFile(), []],
] as const)(
  "%s whose counted write's sync finds its row missing gets one answer from the pass that meets it",
  async (_name, restored, replies) => {
    const syncs = { count: 0 }
    const pane = await restartedPane({
      restored,
      rows: [inboxAttemptUUID({ messageId: SEND, attempt: 7 })],
      rowSync: missingRowSync(syncs),
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      await routing.router.recover()
      await routing.router.idle()
      expect(pane.replies).toEqual([...replies])
      expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
      const synced = syncs.count
      await routing.router.recover()
      await routing.router.idle()
      expect(syncs.count).toBe(synced)
      expect(pane.replies).toEqual([...replies])
      expect(pane.requests.filter((request) => request === `written ${SEND}`)).toEqual([])
      expect(pane.lines).toEqual([])
    } finally {
      await settled()
      await pane.session.shutdown()
    }
  },
)

// The Send of the rows above whose own row lands while its cannot-tell reply posts, where the
// first sync superseding that answer rejects: the answer stays as it was, and the next pass syncs
// the row again and posts one write receipt. Control: a supersede sync that runs once
// (`supersede-runs-once`).
test("a restored Send whose first sync superseding its posted cannot-tell answer rejects gets one write receipt from the next pass", async () => {
  const rejection = Promise.withResolvers<void>()
  let syncs = 0
  const pane = await restartedPane({
    restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
    replying: async (post, routing) => {
      routing()?.router.observe(ownRow())
      post()
    },
    rowSync: {
      sync: async () => {
        syncs += 1
        if (syncs > 1) return "synced"
        await rejection.promise
        throw new Error("the transcript could not be opened")
      },
      held: async () => false,
      holds: async () => false,
      close: async () => undefined,
    },
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    // The first sync rejects only once the row has seen it start: a pass that starts after it has
    // rejected would start the second sync, which is the next pass's to start.
    const passing = routing.router.recover()
    await waitFor(async () => syncs === 1, "the first sync that supersedes the cannot-tell answer")
    rejection.resolve()
    await passing
    await routing.router.idle()
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    expect(syncs).toBe(1)
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
    await routing.router.recover()
    await routing.router.idle()
    expect(syncs).toBe(2)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
  } finally {
    rejection.resolve()
    await settled()
    await pane.session.shutdown()
  }
})

// The same Send, whose own row lands once its cannot-tell reply has posted and been saved, so the
// row's count records no take, since the reply settled the reservation. The sync the row starts
// rejects, and the next pass syncs the row again: that sync supersedes the answer and records the
// Send's take as the live path records it, and the pass posts one write receipt. Control: a pass
// whose sync records no take (`pass-supersede-take-unrecorded`).
test("a restored Send whose own row lands after its cannot-tell reply, and whose first sync superseding it rejects, gets its take recorded by the pass that posts its write receipt", async () => {
  let syncs = 0
  const pane = await restartedPane({
    restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    rows: [inboxAttemptUUID({ messageId: FRESH, attempt: 1 })],
    rowSync: {
      sync: async () => {
        syncs += 1
        if (syncs === 1) throw new Error("the transcript could not be opened")
        return "synced"
      },
      held: async () => false,
      holds: async () => false,
      close: async () => undefined,
    },
  })
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
    routing.router.observe(ownRow())
    await routing.router.idle()
    expect(syncs).toBe(1)
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
    expect(pane.takes).toEqual([])
    await routing.router.recover()
    await routing.router.idle()
    expect(syncs).toBe(2)
    expect(pane.requests.filter((request) => request === `written ${SEND}`)).toHaveLength(1)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])
    expect(pane.replies).toEqual([`${SEND}: ${NATIVE_WRITE_UNKNOWN_REPLY}`])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

// The restore's read of the bridge transcript fails, so the restored Send A of attempt 7 waits
// unknown, and a Stop withdraws A meanwhile. A's own row then lands live, or the next pass's read
// finds it: either way that row is A's write, so the pass posts A's write receipt once and A's
// take is recorded once, however the row was seen (`UserTurnState.nativeRow`, `readNativeWrites`).
// Control: a live row of a withdrawn reservation counts nothing (`live-row-skips-withdrawn`).
test.each([
  ["by the next pass's read", "read"],
  ["live", "live"],
] as const)(
  "a restored Send a Stop withdrew whose own row is seen %s gets one write receipt and its take",
  async (_how, how) => {
    const pane = await restartedPane({
      restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      await routing.router.recover()
      const failedReads = pane.reads.length
      expect(failedReads).toBeGreaterThanOrEqual(1)
      expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
      await routing.state.withdraw(SEND_KEY, "stopped")
      expect(routing.state.withdrawal(SEND_KEY)).toBeDefined()
      expect(pane.requests).not.toContain(`written ${SEND}`)
      if (how === "live") routing.router.observe(ownRow())
      else await writeFile(pane.transcript, sendRow(SEND, 7))
      await routing.router.recover()
      await routing.router.idle()
      expect(pane.reads.length).toBe(how === "read" ? failedReads + 1 : failedReads)
      expect(pane.requests.filter((request) => request === `written ${SEND}`)).toEqual([
        `written ${SEND}`,
      ])
      expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])
    } finally {
      await settled()
      await pane.session.shutdown()
    }
  },
)

const COMMAND = "native-command"
const COMMAND_KEY = `${COMMAND}#1`
const WITHDRAWN = "native-withdrawn"
const WITHDRAWN_KEY = `${WITHDRAWN}#1`

// The restore's read of the bridge transcript fails: the transcript is not there yet. That read
// proves neither that Claude Code has the restored Send of attempt 7 nor that it does not, so the
// router stands and only that Send waits: no Stop withdraws it, no recovery settles it, and a
// frame of it neither reaches the bridge nor becomes a card. Everything else the restart owes
// recovers meanwhile: the reply of a slash command the process before never answered, and the
// Stop's error reply of a withdrawal whose answer never reached Dispatch. Neither records a take:
// the command's reply says it was not sent, and a Stop withdrew the other. Each recovery pass reads
// the transcript again, and the first read that finds it, with the Send's tagged row in it, counts
// the Send written and records its take, and recovery confirms its write without a restart.
test("a failed transcript read at restore leaves a working router: only the restored Send waits, other recovery goes on, and a later pass's read settles it without a restart", async () => {
  const pane = await restartedPane({
    restored: {
      handled: [SEND_KEY, COMMAND_KEY, WITHDRAWN_KEY],
      commands: [[COMMAND_KEY, "queued"]],
      receipt_states: [
        [SEND_KEY, "reserved"],
        [COMMAND_KEY, "reserved"],
        [WITHDRAWN_KEY, "reserved"],
      ],
      withdrawn: [[WITHDRAWN_KEY, ""]],
      // Recorded long before this restart: Dispatch can no longer record that Stop's answer.
      withdrawn_recorded_at: [[WITHDRAWN_KEY, 0]],
    },
  })
  try {
    const routing = pane.routing()
    expect(routing).toBeDefined()
    if (routing === undefined) throw new Error("the restored router is absent")
    // The restore's own pass, which the call joins where it still runs.
    await routing.router.recover()
    const failedReads = pane.reads.length
    expect(failedReads).toBeGreaterThanOrEqual(2)
    expect(pane.requests).toContain(`reply ${COMMAND}: ${MOVED_COMMAND_REFUSAL}`)
    expect(routing.state.command(COMMAND_KEY)).toBe("answered")
    expect(pane.replies).toEqual([`${WITHDRAWN}: ${STOP_WITHDREW_SEND}`])
    expect(routing.state.receiptConfirmed(WITHDRAWN_KEY)).toBe(true)
    expect(pane.requests.filter((request) => request.includes(SEND))).toEqual([])
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)

    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    expect(routing.state.withdrawal(SEND_KEY)).toBeUndefined()
    await expect(pane.channel.enqueue(personSend(SEND, 7), openDelivery)).rejects.toThrow()
    expect(pane.lines).toEqual([])
    expect(pane.cards).toEqual([])
    expect(pane.requests.filter((request) => request.includes(SEND))).toEqual([])

    expect(await pane.channel.enqueue(personSend(FRESH, 1), openDelivery)).toBe(true)
    expect(pane.lines).toEqual([FRESH])
    expect(routing.state.receiptConfirmed(`${FRESH}#1`)).toBe(true)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: FRESH }])

    // Claude Code's transcript is there now, and holds the bridge's row of the restored Send.
    await writeFile(pane.transcript, sendRow(SEND, 7))
    await routing.router.recover()
    expect(pane.reads.length).toBe(failedReads + 1)
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.requests.filter((request) => request.includes(SEND))).toEqual([
      `recover ${SEND}`,
      `written ${SEND}`,
    ])
    expect(pane.lines).toEqual([FRESH])
    expect(pane.cards).toEqual([])
    expect(routing.state.withdrawal(SEND_KEY)).toBeUndefined()
    expect((await readUserTurnState(pane.file)).receipt_states).toContainEqual([
      SEND_KEY,
      "confirmed",
    ])
    expect(pane.takes).toEqual([
      { sessionId: SESSION, messageId: FRESH },
      { sessionId: SESSION, messageId: SEND },
    ])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

// Under the QA override (ENVOY_SESSION_ID) this session's id is fixed and follows no `/clear`, and
// the transcript of its Claude Code is the one of the native session the mod reports. The
// restore's read fails: the mod reports native session A, whose transcript is not there yet. A
// `/clear` then moves Claude Code to native session B, which the mod reports, while this session's
// id stays. B's transcript is another conversation's, which holds none of the restored record's
// rows: a read of it would make the restored Send known unwritten, and a frame of it would hand it
// to the bridge again. So a recovery pass reads nothing of B, the Send stays unknown, and its frame
// hands nothing over. Once the mod names A again, as a resume of that conversation does, a pass
// reads A's transcript, and the Send's row there counts it written and records its take.
test("under the QA override, a recovery pass reads no other native session's transcript than the one the restore's first read named, so the restored Send stays unknown", async () => {
  let modSessionId = "native-before"
  let reader: ((sessionId: string) => Promise<ReadonlySet<string>>) | undefined
  const pane = await restartedPane({
    restored: { handled: [SEND_KEY], receipt_states: [[SEND_KEY, "reserved"]] },
    nativeUserRows: (_read, config) => {
      reader ??= restoredNativeUserRows(
        claudeNativeTranscript(
          { ENVOY_SESSION_ID: SESSION, CLAUDE_CONFIG_DIR: config },
          () => modSessionId,
        ),
      )
      return reader(SESSION)
    },
  })
  const project = dirname(pane.transcript)
  try {
    const routing = pane.routing()
    if (routing === undefined) throw new Error("the restored router is absent")
    await routing.router.recover()
    expect(routing.state.nativeUnknown(SEND_KEY)).toBe(true)

    modSessionId = "native-after"
    await writeFile(join(project, "native-after.jsonl"), sendRow(FRESH, 1))
    await routing.router.recover()
    expect(routing.state.nativeUnknown(SEND_KEY)).toBe(true)
    expect(routing.state.nativeWritten(SEND_KEY)).toBe(false)
    await expect(pane.channel.enqueue(personSend(SEND, 7), openDelivery)).rejects.toThrow()
    expect(pane.lines).toEqual([])
    expect(pane.cards).toEqual([])
    expect(pane.requests.filter((request) => request.includes(SEND))).toEqual([])
    expect(pane.takes).toEqual([])

    modSessionId = "native-before"
    await writeFile(join(project, "native-before.jsonl"), sendRow(SEND, 7))
    await routing.router.recover()
    expect(routing.state.receiptConfirmed(SEND_KEY)).toBe(true)
    expect(pane.requests.filter((request) => request.includes(SEND))).toEqual([
      `recover ${SEND}`,
      `written ${SEND}`,
    ])
    expect(pane.lines).toEqual([])
    expect(pane.cards).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: SEND }])
  } finally {
    await settled()
    await pane.session.shutdown()
  }
})

for (const moved of [false, true]) {
  test(`overlapping recovery passes share a restored transcript reread and discard it if clear moves the identity (moved=${moved})`, async () => {
    const read = Promise.withResolvers<ReadonlySet<string>>()
    let paneReads = 0
    let recovering: Promise<void> | undefined
    const pane = await restartedPane({
      restored: { handled: [KEY], receipt_states: [[KEY, "reserved"]] },
      nativeUserRows: async () => {
        // The initial restore read fails. Its first recovery read waits, so calls made while it
        // runs must share it rather than start independent reads.
        if (paneReads++ === 0) throw new Error("the transcript is not readable yet")
        return await read.promise
      },
    })
    try {
      const routing = pane.routing()
      if (routing === undefined) throw new Error("the restored router is absent")
      await waitFor(async () => pane.reads.length === 2, "the recovery transcript reread")
      recovering = routing.router.recover()
      expect(routing.router.recover()).toBe(recovering)
      if (moved) pane.identity.set("after-clear")
      read.resolve(new Set([inboxAttemptUUID({ messageId: MESSAGE, attempt: 7 })]))
      await recovering
      expect(pane.reads).toHaveLength(2)
      expect(routing.state.receiptConfirmed(KEY)).toBe(!moved)
      expect(routing.state.nativeWritten(KEY)).toBe(!moved)
      expect(pane.requests).toEqual(moved ? [] : [`recover ${MESSAGE}`, `written ${MESSAGE}`])
      expect(pane.takes).toEqual(moved ? [] : [{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      read.resolve(new Set())
      await (recovering ?? pane.routing()?.router.recover())
      pane.identity.set(SESSION)
      await pane.session.shutdown()
    }
  })
}
