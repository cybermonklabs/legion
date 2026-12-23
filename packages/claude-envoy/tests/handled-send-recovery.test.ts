/**
 * A person's Send that a release before write receipts (the earlier release) accepted while its
 * Legion pane stopped, and never handed over, comes back to the session restarted under a release
 * with write receipts. The earlier release records each attempt handled before it asks Dispatch
 * and saves no reservation, its bridge kept no journal, and its closing relay posts the moved-Send
 * reply for a frame it never handed over. The frame is taken from Dispatch's existing acceptance
 * as the person's own turn where nothing reached Claude Code, as a turn or as a card, and the
 * moved-Send reply answered it or nothing did, whenever Envoy still brings the frame. A Send the
 * earlier release recorded handled and never accepted, as a stop between the two leaves it, is
 * taken from the one accept such an attempt gets, which states so, where Dispatch shows it
 * unanswered. Where a row of Claude Code's transcript holds its words, which nothing but the words
 * ties to the Send, whether Claude Code has it cannot be told: it goes neither as the turn nor as a
 * card, and gets the cannot-tell reply; where the transcript cannot be read, the frame stays
 * unresolved, announced to the bridge undecided, until a read decides it. One whose attempt another
 * answer settled reaches Claude Code in no form. A frame of an attempt a release with write
 * receipts handled keeps its card and asks Dispatch nothing.
 */
import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { appendFileSync } from "node:fs"
import { mkdir, writeFile } from "node:fs/promises"
import { createServer } from "node:net"
import { dirname, join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS, MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import {
  resetUserTurnAcceptsForTests,
  UserTurnAcceptanceUnresolvedError,
} from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { NativeSendText } from "../src/claude-transcript"
import {
  type ChannelDelivery,
  createChannelDelivery,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import { createInboxNotifier } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import {
  createUserTurnRouter,
  NATIVE_WRITE_UNKNOWN_REPLY,
  type UserTurnRouter,
} from "../src/user-turn-router"
import {
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import {
  liveRow,
  openDelivery,
  personSend,
  sessionOptions,
  settled,
  transcriptOf,
  waitFor,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
afterEach(resetUserTurnAcceptsForTests)
// The inbox's unix socket stands in for the bridge's, which holds to the 107 bytes a socket path
// holds on Linux, so each directory is made where that path fits (`socketRoot`).
const prefix = "handled-sends"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("handled-send-recovery.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
/** The person's Send S2, sent at the first sign of its pane's stop. */
const S2 = "11ae5c89-897e-41b3-bed6-20c5c014fc1d"
/** Its attempt's own row id, which a guarded bridge writes its line under (`inboxAttemptUUID`). */
const OWN_ROW = inboxAttemptUUID({ messageId: S2, attempt: 1 })
/** When Dispatch stored S2. */
const CREATED_AT = "2026-12-15T12:11:10.405741Z"
const CREATED_MS = Date.parse(CREATED_AT)
/** The body Dispatch stored, which the person's turn carries; the frame says other words. */
const STORED = "stored words"
/** When Dispatch stored S2 and opened its attempt, for a late frame: a minute short of Envoy's
 *  duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`) before this process started, the latest a
 *  resumed session still gets the frame, and long past the listener's gone horizon. */
const LATE_CREATED_AT = new Date(
  performance.timeOrigin - DELIVERY_DUPLICATE_WINDOW_MS + 60_000,
).toISOString()
const LATE_MS = Date.parse(LATE_CREATED_AT)

/** A reply on S2's attempt, by `author`, a session id. */
interface Reply {
  readonly author: string
  readonly body: string
}

/** Dispatch as the restarted pane sees it: `requests` hears each request, `replies` each answer
 *  the session posts, and `accepts` the options of each accept it makes. */
interface DispatchFake {
  readonly requests: string[]
  readonly replies: DeliveryReplyArgs[]
  readonly accepts: unknown[]
  client(): DispatchClient
}

/**
 * Dispatch after the earlier release accepted S2's attempt 1 with no write receipt (`legacy`),
 * after this release accepted it, its write receipt pending (`receipt`), or with no acceptance of
 * it at all (`none`), storing `body` as its words at `createdAt`, when it also opened the attempt.
 * Its thread of S2 holds the attempt, this session's, answered by `reply` where one is given, or
 * holding the reason `replyReason` of an error reply that settled nothing, with `attempt`'s fields
 * over it, and recovery answers with `recovered`'s fields over the acceptance. An accept answers
 * with the acceptance Dispatch holds, as it answers a repeat accept of this session's acceptance,
 * and an accept of an attempt no session accepted answers as a Dispatch with write receipts does,
 * the receipt pending; it fails with `acceptRefusal` where one is given, and where `acceptLost`
 * its answer never comes back, as a connection that closes before the answer leaves it. A read of
 * the thread fails where `threadFails` says so.
 */
function dispatchFake(input: {
  readonly acceptance: "legacy" | "receipt" | "none"
  readonly reply?: Reply | undefined
  readonly replyReason?: "transcript_unread"
  readonly body?: string | undefined
  readonly createdAt?: string
  readonly threadFails?: () => boolean
  readonly attempt?: Record<string, unknown>
  readonly recovered?: Record<string, unknown>
  readonly acceptRefusal?: Error
  readonly acceptLost?: true
}): DispatchFake {
  const receipt = input.acceptance === "legacy" ? {} : { write_receipt: "pending" }
  const fake: DispatchFake = {
    requests: [],
    replies: [],
    accepts: [],
    client(): DispatchClient {
      const replyId = input.reply === undefined ? null : "the-reply"
      const stored = (id: string, attempt: number) => ({
        accepted_as: "user_turn",
        attempt,
        body: input.body ?? STORED,
        delivery: "steer",
        message_id: id,
        reply_id: replyId,
        ...(replyId === null ? {} : { answered: true }),
      })
      return {
        acceptMessageDelivery: async (
          id: string,
          attempt: number,
          _actor: unknown,
          options: unknown,
        ) => {
          fake.requests.push(`accept ${id}#${attempt}`)
          fake.accepts.push(options)
          if (input.acceptRefusal !== undefined) throw input.acceptRefusal
          if (input.acceptLost) {
            throw new DispatchWriteUnsettledError(
              new Error("the connection closed before Dispatch's answer came back"),
              1,
              "accept-key",
            )
          }
          return { ...stored(id, attempt), ...receipt }
        },
        recoverMessageDelivery: async (id: string, attempt: number) => {
          fake.requests.push(`recover ${id}#${attempt}`)
          if (input.acceptance === "none") {
            throw new DispatchServiceError(
              "RECOVER_NO_ACCEPTANCE",
              409,
              "this session has no acceptance of this attempt to recover",
            )
          }
          return { ...stored(id, attempt), ...receipt, ...input.recovered }
        },
        getMessageThread: async (id: string) => {
          fake.requests.push(`thread ${id}`)
          if (input.threadFails?.() === true) {
            throw new DispatchServiceError("INTERNAL", 503, "Dispatch could not read the thread")
          }
          return {
            message: {
              id,
              body: input.body ?? STORED,
              created_at: input.createdAt ?? CREATED_AT,
              deliveries: [
                {
                  attempt: 1,
                  message_id: id,
                  session_id: SESSION,
                  reply_id: replyId,
                  state: "sent",
                  created_at: input.createdAt ?? CREATED_AT,
                  ...(input.acceptance === "none"
                    ? { accepted_as: null, accepted_at: null }
                    : { accepted_as: "user_turn", accepted_at: input.createdAt ?? CREATED_AT }),
                  ...(input.acceptance === "receipt" ? receipt : {}),
                  ...(input.replyReason === undefined ? {} : { reply_reason: input.replyReason }),
                  ...input.attempt,
                },
              ],
            },
            replies:
              input.reply === undefined
                ? []
                : [
                    {
                      id: replyId,
                      author: { id: input.reply.author, kind: "session" },
                      body: input.reply.body,
                      in_reply_to: id,
                    },
                  ],
          }
        },
        confirmMessageDeliveryWritten: async (id: string, attempt: number) => {
          fake.requests.push(`written ${id}#${attempt}`)
          return stored(id, attempt)
        },
      } as unknown as DispatchClient
    },
  }
  return fake
}

/** A line the bridge stand-in took. */
interface BridgeLine {
  readonly id: string
  readonly uuid: string
  readonly legacy_uuid?: string
  readonly message?: string
  readonly content: unknown
}

/** A waiting line the bridge stand-in read (`ChannelNotifier.announce`), and whether its
 *  connection has closed, which ends that announcement. */
interface Announcement {
  readonly line: Record<string, unknown>
  ended: boolean
}

/** A stand-in for a guarded Legion bridge's inbox in front of Claude Code's `transcript`: it
 *  writes each line as a user row under the line's id and answers it taken, or, where it `cannot
 *  tell`, writes nothing and answers `transcript_unread`, as its first start after a bridge that
 *  kept no journal answers a line whose words a restored row holds. A waiting line it keeps as an
 *  announcement, writing and answering nothing, until its connection closes. */
async function bridgeStandIn(transcript: string, answer: "takes" | "cannot tell" = "takes") {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: BridgeLine[] = []
  const announcements: Announcement[] = []
  const server = createServer((socket) => {
    socket.setEncoding("utf8")
    let buffered = ""
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const read = JSON.parse(buffered.slice(0, end)) as Record<string, unknown>
        buffered = buffered.slice(end + 1)
        if (read["kind"] === "waiting") {
          const announcement: Announcement = { line: read, ended: false }
          announcements.push(announcement)
          socket.on("close", () => {
            announcement.ended = true
          })
          continue
        }
        const line = read as unknown as BridgeLine
        lines.push(line)
        if (answer === "cannot tell") {
          socket.write(`${JSON.stringify({ id: line.id, ok: false, code: "transcript_unread" })}\n`)
          continue
        }
        appendFileSync(
          transcript,
          `${JSON.stringify({ type: "user", uuid: line.uuid, message: { role: "user", content: line.content } })}\n`,
        )
        socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
      }
    })
  })
  server.listen(socketPath)
  await once(server, "listening")
  return { socketPath, lines, announcements, close: () => server.close() }
}

/** The restarted pane: the directory its turn file and Claude Code's transcript are in, the lines
 *  its bridge stand-in took and the frames announced to it, its channel, the router's warnings,
 *  and the takes of Dispatch messages it records. `messageOf` is the Dispatch message the session
 *  tells the live view a row is. */
interface RestartedPane {
  readonly directory: string
  readonly lines: readonly BridgeLine[]
  readonly announcements: readonly Announcement[]
  readonly channel: ChannelDelivery
  readonly warnings: readonly string[]
  readonly takes: readonly string[]
  readonly messageOf: (row: string) => string | undefined
  router(): UserTurnRouter
  state(): UserTurnState
  close(): Promise<void>
}

/**
 * The pane restarted under a release with write receipts over a turn file that holds S2's attempt
 * handled and no reservation, beside a guarded bridge that kept no journal of it: the earlier
 * release's file, or one a release with write receipts wrote (`wrote`) when it kept the attempt as
 * its card and retired its reservation, or `turnFile` in place of the earlier release's. Where
 * `wrote` is "nothing", the pane is a new pod's, whose turn file died with the old pod's disk:
 * there is no file. Where `after` names a pane already closed, the plugin restarts in that pane,
 * over the turn file and the transcript its process left. Its router reads `sends` as the person's
 * words Claude Code's transcript holds, or each read of them from `sends` where it is a read, and
 * its bridge stand-in answers each line as `bridge` says, and reads waiting lines where `waiting`
 * says so.
 */
async function restartedPane(
  fake: DispatchFake,
  sends: readonly NativeSendText[] | (() => Promise<readonly NativeSendText[]>),
  options: {
    readonly wrote?: "the earlier release" | "this release" | "nothing"
    readonly turnFile?: Record<string, unknown>
    readonly after?: RestartedPane
    readonly bridge?: "takes" | "cannot tell"
    readonly waiting?: true
  } = {},
): Promise<RestartedPane> {
  const directory = options.after?.directory ?? scratch()
  const file = userTurnStateFile(directory, SESSION)
  const transcript = transcriptOf(directory)
  if (options.after === undefined) {
    if (options.wrote === "this release") {
      const before = userTurnState(file, await readUserTurnState(file))
      await before.handle(`${S2}#1`)
      await before.retireReservation(`${S2}#1`)
    } else if (options.wrote !== "nothing") {
      await mkdir(dirname(file), { recursive: true })
      await writeFile(
        file,
        JSON.stringify(options.turnFile ?? { handled: [`${S2}#1`], commands: [], rows: [] }),
      )
    }
    await mkdir(dirname(transcript), { recursive: true })
    await writeFile(transcript, "")
  }
  const bridge = await bridgeStandIn(transcript, options.bridge)
  const notifier = createInboxNotifier(
    bridge.socketPath,
    bridge.socketPath,
    undefined,
    options.waiting === true ? { waiting: bridge.socketPath } : {},
  )
  const identity = new SessionIdentity(SESSION, directory)
  const warnings: string[] = []
  const takes: string[] = []
  let routing: { readonly state: UserTurnState; readonly router: UserTurnRouter } | undefined
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      router: (state) => {
        const router = createUserTurnRouter({
          taken: async ({ messageId }) => {
            takes.push(messageId)
          },
          state,
          reply: async (_delivery, result) => {
            fake.replies.push(result)
            return {}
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
          inbox: notifier,
          dispatch: async () => withHandoffRoutes(fake.client()),
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          nativeSends: typeof sends === "function" ? sends : async () => sends,
          warn: (line) => {
            warnings.push(line)
          },
        })
        routing = { state, router }
        return router
      },
    }),
  )
  const channel = createChannelDelivery({
    identity,
    routing: () => routing,
    notifier,
    bridgeQueue: true,
    reply: async () => {
      throw new Error("the channel posted a refusal of its own")
    },
    stderr: () => undefined,
  })
  return {
    directory,
    lines: bridge.lines,
    announcements: bridge.announcements,
    channel,
    warnings,
    takes,
    messageOf: (row: string) => session.messageOf(row),
    router(): UserTurnRouter {
      if (routing === undefined) throw new Error("the pane's router is absent")
      return routing.router
    },
    state(): UserTurnState {
      if (routing === undefined) throw new Error("the pane's router is absent")
      return routing.state
    },
    async close() {
      await settled()
      await session.shutdown()
      bridge.close()
    },
  }
}

/** The request a frame of S2 reads Dispatch's acceptance with: a recovery, where the turn file
 *  holds the attempt handled, or a first accept, in a new pod whose turn file is gone. */
type AcceptanceRead = "recover" | "accept"

/** S2's frame, brought back to `pane`, reaches Claude Code once, as the person's own turn: one
 *  line under its attempt's own row id carrying the stored body `body`, whose row is tagged as S2,
 *  from Dispatch's existing acceptance alone, read by `read`, and with nothing posted on the
 *  attempt. */
async function expectPersonTurn(
  pane: RestartedPane,
  fake: DispatchFake,
  body = STORED,
  read: AcceptanceRead = "recover",
): Promise<void> {
  expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
  expect(pane.lines.map(({ uuid, message, content }) => ({ uuid, message, content }))).toEqual([
    { uuid: OWN_ROW, message: S2, content: body },
  ])
  pane.router().observe(liveRow(OWN_ROW, body))
  await waitFor(async () => pane.messageOf(OWN_ROW) === S2, "S2's row tagged as S2")
  expect(fake.requests).toEqual([`${read} ${S2}#1`, `thread ${S2}`])
  expect(fake.replies).toEqual([])
}

/** S2's frame, brought back to `pane`, keeps its card: one line that names no person's message
 *  and carries the frame's own words, with no accept made of the attempt. */
async function expectCard(pane: RestartedPane): Promise<void> {
  expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
  expect(pane.lines).toHaveLength(1)
  const [line] = pane.lines
  expect(line?.message).toBeUndefined()
  expect(String(line?.content)).toContain("frame words")
  expect(pane.warnings).toContain(
    `a frame names the Dispatch attempt 1 of message ${S2}, which this session has already delivered; it arrives as a card`,
  )
}

/** The cannot-tell reply with its reason, as the session posts it on S2's attempt. */
const CANNOT_TELL_REPLY: DeliveryReplyArgs = {
  error: NATIVE_WRITE_UNKNOWN_REPLY,
  reason: "transcript_unread",
  followUp: false,
}

/** S2's frame, brought back to `pane`, cannot be told: it hands the bridge nothing, as a turn or as
 *  a card, and records no write and no take, and S2's attempt gets the cannot-tell reply once where
 *  `posted`: where nothing answered the attempt, and where this session's own moved-Send reply did,
 *  which that reply replaces at Dispatch; where an earlier cannot-tell reply answered it, Dispatch
 *  keeps that answer and nothing is posted. Dispatch's thread is read twice: by the accept step,
 *  after `read`, and again under the attempt's owner before the reply. A later frame of the
 *  attempt, and a recovery pass, hand nothing over, post nothing more and ask Dispatch nothing. */
async function expectCannotTell(
  pane: RestartedPane,
  fake: DispatchFake,
  posted: boolean,
  read: AcceptanceRead = "recover",
): Promise<void> {
  expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
  const asked = [`${read} ${S2}#1`, `thread ${S2}`, `thread ${S2}`]
  expect(pane.lines).toEqual([])
  expect(fake.requests).toEqual(asked)
  expect(fake.replies).toEqual(posted ? [CANNOT_TELL_REPLY] : [])
  expect(pane.takes).toEqual([])
  expect(pane.state().nativeWritten(`${S2}#1`)).toBe(false)
  expect(pane.warnings).toEqual([])
  await pane.channel.enqueue(personSend(S2, 1), openDelivery)
  await pane.router().recover()
  expect(pane.lines).toEqual([])
  expect(fake.requests).toEqual(asked)
  expect(fake.replies).toEqual(posted ? [CANNOT_TELL_REPLY] : [])
  expect(pane.takes).toEqual([])
}

// S2 was accepted during the stop grace and never handed over: the closing relay posted the
// moved-Send reply, which says the Send can reach the agent if the session resumes.
test("a Send the earlier release accepted and answered with this session's moved-Send reply reaches Claude Code once, as the person's own turn", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const pane = await restartedPane(fake, [])
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

/** This session's moved-Send reply, as the earlier release's closing relay posted it on S2. */
const OWN_MOVED_REPLY: Reply = { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY }

// A pod replacement takes the turn file with the old pod's disk, so the new pod holds no record of
// S2 handled and makes a first accept of it. Dispatch answers that accept with the earlier
// release's acceptance, which names this session's moved-Send reply: that reply says only that the
// relay closed before Claude Code had S2, so it settles nothing.
test("a Send the earlier release accepted and answered with this session's moved-Send reply reaches Claude Code once, as the person's own turn, in a new pod whose turn file is gone", async () => {
  const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY })
  const pane = await restartedPane(fake, [], { wrote: "nothing" })
  try {
    await expectPersonTurn(pane, fake, STORED, "accept")
  } finally {
    await pane.close()
  }
})

// Another session's moved-Send reply, or this session's real reply, is an answer the person has
// read: in the new pod too, S2 runs in no form, neither as the person's turn nor as a card, and
// nothing is posted.
test("a Send whose attempt anything but this session's moved-Send reply answered reaches Claude Code in no form in a new pod whose turn file is gone, and nothing is posted", async () => {
  for (const reply of [
    { author: "ses_other", body: MOVED_ACCEPTED_SEND_REPLY },
    { author: SESSION, body: "Shipped." },
  ]) {
    const fake = dispatchFake({ acceptance: "legacy", reply })
    const pane = await restartedPane(fake, [], { wrote: "nothing" })
    try {
      expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
      expect(pane.lines).toEqual([])
      expect(fake.requests).toEqual([`accept ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
      expect(pane.takes).toEqual([])
    } finally {
      await pane.close()
    }
  }
})

// In the new pod, a row of S2's words in Claude Code's transcript may be S2's: whether Claude Code
// has it cannot be told, so it goes neither as the turn nor as a card, and the cannot-tell reply
// takes the place of this session's moved-Send reply, once.
test("a Send answered with this session's moved-Send reply whose words Claude Code's transcript holds cannot be told in a new pod whose turn file is gone, and gets the cannot-tell reply once", async () => {
  const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY })
  const pane = await restartedPane(fake, [{ text: ` ${STORED}\n`, at: CREATED_MS }], {
    wrote: "nothing",
  })
  try {
    await expectCannotTell(pane, fake, true, "accept")
  } finally {
    await pane.close()
  }
})

// In the new pod, a read of Dispatch's thread that fails tells nothing of S2: its frame stays
// unresolved, with no turn and no card and nothing posted, announced to the bridge undecided, and a
// recovery pass meanwhile asks Dispatch nothing of it. The redelivery reads the acceptance and the
// thread again, and the read that succeeds makes S2 the person's own turn, once.
test("a Send answered with this session's moved-Send reply stays unresolved and announced undecided in a new pod whose turn file is gone while Dispatch's thread cannot be read, and the first good read decides it once", async () => {
  let threads = 0
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: OWN_MOVED_REPLY,
    threadFails: () => ++threads === 1,
  })
  const pane = await restartedPane(fake, [], { wrote: "nothing", waiting: true })
  try {
    await expect(pane.channel.enqueue(personSend(S2, 1), openDelivery)).rejects.toBeInstanceOf(
      UserTurnAcceptanceUnresolvedError,
    )
    await pane.router().recover()
    expect(pane.lines).toEqual([])
    expect(fake.requests).toEqual([`accept ${S2}#1`, `thread ${S2}`])
    expect(fake.replies).toEqual([])
    await waitFor(async () => pane.announcements.length > 0, "S2 announced to the bridge")
    expect(pane.announcements[0]?.line).toMatchObject({
      kind: "waiting",
      id: S2,
      reason: "undecided_input",
    })
    fake.requests.splice(0)
    await expectPersonTurn(pane, fake)
    await waitFor(
      async () => pane.announcements.every(({ ended }) => ended),
      "S2's announcement to end",
    )
    expect(pane.announcements).toHaveLength(1)
  } finally {
    await pane.close()
  }
})

// In the new pod the answer of S2's first accept never comes back, so S2's reservation stays and
// its frame goes back to the listener, which delivers it again until the session acknowledges it.
// A recovery pass that comes first reads the earlier release's acceptance, which names this
// session's moved-Send reply. The pass can hand nothing to Claude Code, so it leaves S2 to that
// frame, which makes S2 the person's own turn, once.
test("a Send the earlier release accepted and answered with this session's moved-Send reply reaches Claude Code once, as the person's own turn, in a new pod where its first accept's answer is lost and a recovery pass comes before its frame comes back", async () => {
  const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY, acceptLost: true })
  const pane = await restartedPane(fake, [], { wrote: "nothing" })
  try {
    await expect(pane.channel.enqueue(personSend(S2, 1), openDelivery)).rejects.toBeInstanceOf(
      UserTurnAcceptanceUnresolvedError,
    )
    await pane.router().recover()
    expect(pane.lines).toEqual([])
    expect(fake.requests).toEqual([`accept ${S2}#1`, `recover ${S2}#1`])
    expect(fake.replies).toEqual([])
    fake.requests.splice(0)
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

// In the new pod a read of Dispatch's thread fails, so S2's frame stays undecided, and the plugin
// restarts before the listener brings the frame back. The restarted process decides the frame by
// Dispatch's thread and the transcript, as for a Send the earlier release handled, from what the
// turn file holds: S2 becomes the person's own turn, once, and never a card.
test("a Send answered with this session's moved-Send reply that stayed undecided in a new pod whose turn file is gone reaches Claude Code once, as the person's own turn, after the plugin restarts", async () => {
  let threads = 0
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: OWN_MOVED_REPLY,
    threadFails: () => ++threads === 1,
  })
  const first = await restartedPane(fake, [], { wrote: "nothing" })
  try {
    await expect(first.channel.enqueue(personSend(S2, 1), openDelivery)).rejects.toBeInstanceOf(
      UserTurnAcceptanceUnresolvedError,
    )
    expect(first.lines).toEqual([])
    expect(fake.requests).toEqual([`accept ${S2}#1`, `thread ${S2}`])
  } finally {
    await first.close()
  }
  // A restarted process starts the accept step's in-memory records afresh.
  resetUserTurnAcceptsForTests()
  fake.requests.splice(0)
  const pane = await restartedPane(fake, [], { after: first })
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

// Once S2's turn reached Claude Code, in a new pod whose turn file is gone or in the pane the
// earlier release left, Envoy can bring its frame again, as where the frame's answer never reached
// the listener. The turn file holds S2 handled before receipts, Dispatch still names this
// session's moved-Send reply, and Claude Code's transcript now holds the row the bridge wrote of
// S2, which the session recorded delivered: the frame hands nothing over, as a turn or as a card,
// and posts nothing, in the same process and after a restart. S2 ran once, and the moved-Send
// reply, which told the person the Send could reach the agent, stays true.
test("a Send the earlier release accepted and answered with this session's moved-Send reply hands nothing over and posts nothing when its frame comes again after its turn reached Claude Code, in the same process and after a restart", async () => {
  for (const [wrote, read] of [
    ["nothing", "accept"],
    ["the earlier release", "recover"],
  ] as const) {
    const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY })
    let written: readonly BridgeLine[] = []
    const transcript = async (): Promise<readonly NativeSendText[]> =>
      written.map(({ content }) => ({ text: String(content), at: Date.now() }))
    const first = await restartedPane(fake, transcript, { wrote })
    try {
      await expectPersonTurn(first, fake, STORED, read)
      written = [...first.lines]
      fake.requests.splice(0)
      expect(await first.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
      await first.router().recover()
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
      expect(first.lines).toHaveLength(1)
      expect(first.warnings).toEqual([])
    } finally {
      await first.close()
    }
    // A restarted process starts the accept step's in-memory records afresh.
    resetUserTurnAcceptsForTests()
    fake.requests.splice(0)
    const pane = await restartedPane(fake, transcript, { after: first })
    try {
      expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
      await pane.router().recover()
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
      expect(pane.lines).toEqual([])
      expect(pane.warnings).toEqual([])
    } finally {
      await pane.close()
    }
  }
})

/** The row Claude Code wrote, under an id of its own, of an input that said S2's words. */
const SAME_WORDS_ROW = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"

// A release before write receipts links a row to the person's Send it waits for by the row's words
// alone (`observe` in 7.3.0, 8.3.3 and `main`), and its bridge writes the Send's line under an id
// of Claude Code's own. An input of S2's words came while S2 waited for its row, that release
// recorded the input's row as S2's, and the pane died before the bridge wrote S2's own line: the
// turn file holds that row as S2's, and nothing but the words ties it to S2. Or the row it linked
// was S2's own, and the transcript lost it in a hard stop before Claude Code made it durable, so
// the transcript holds no row of S2's words now. Either way, after the relaunch whether Claude
// Code has S2 cannot be told, so S2 goes neither as the turn nor as a card, nothing records it
// written or taken, and its attempt, which nothing answered, gets the cannot-tell reply once.
// Controls: a check that counts any row the file holds as S2's takes S2 as it stands, so the
// person reads it delivered though it may never have run; a check that leaves a row linked by
// words to the transcript's words hands S2 over as the person's turn where the row is lost, so S2
// may run twice.
test.each([
  ["the transcript holds that row", [{ text: STORED, at: CREATED_MS + 1_000 }]],
  ["the transcript lost that row", []],
] as const)(
  "a Send an earlier release linked a row to by its words alone gets the cannot-tell reply after the relaunch and runs in no form, where %s",
  async (_name, transcript) => {
    const fake = dispatchFake({ acceptance: "legacy" })
    const pane = await restartedPane(fake, transcript, {
      turnFile: {
        handled: [`${S2}#1`],
        commands: [],
        rows: [{ row: SAME_WORDS_ROW, message_id: S2 }],
      },
    })
    try {
      expect(pane.messageOf(SAME_WORDS_ROW)).toBe(S2)
      await expectCannotTell(pane, fake, true)
    } finally {
      await pane.close()
    }
  },
)

/** The row id the bridge handed S2's line over again under, after Claude Code dropped the line at a
 *  Stop's cancel (`row_uuids`). */
const REHANDED_ROW = "0b7e4d2a-9c31-4e58-b6f0-2d8a1c5e7f93"
/** The row Claude Code's mod answered a terminal session's write of S2 with, under an id of its
 *  own. */
const MOD_ROW = "c2a9e7f1-5b3d-4c86-9e04-7a1f3b6d8e25"

// The turn file a release with write receipts left ties a row to S2 by identity: the row id the
// bridge wrote S2's line under, the row id it handed that line over again under, or a row of Claude
// Code's own id that its writer named as S2's, which the file marks. Claude Code's transcript holds
// S2's words, and S2's frame comes again: the Send ran, so the frame hands nothing over, as a turn
// or as a card, and posts nothing, and a recovery pass does neither.
test.each([
  ["the row id the bridge wrote its line under", { rows: [{ row: OWN_ROW, message_id: S2 }] }],
  [
    "the row id the bridge handed its line over again under",
    {
      rows: [{ row: REHANDED_ROW, message_id: S2 }],
      row_uuids: [[`${S2}#1`, REHANDED_ROW]],
    },
  ],
  [
    "a row its writer named as the Send's, marked",
    { rows: [{ row: MOD_ROW, message_id: S2, exact: true }] },
  ],
] as const)(
  "a Send whose row the turn file ties to it by %s hands nothing over and posts nothing when its frame comes again",
  async (_name, recorded) => {
    const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY })
    const pane = await restartedPane(fake, [{ text: STORED, at: CREATED_MS + 1_000 }], {
      turnFile: {
        handled: [`${S2}#1`],
        handled_before_receipts: [`${S2}#1`],
        commands: [],
        ...recorded,
      },
    })
    try {
      expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
      await pane.router().recover()
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
      expect(pane.lines).toEqual([])
      expect(pane.warnings).toEqual([])
    } finally {
      await pane.close()
    }
  },
)

// A pod replacement from this release to itself: this release asks for a write receipt at each
// accept, and its closing relay posts the moved-Send reply only for a write without one
// (`src/envoy-channel-server.ts`), so Dispatch answers the new pod's first accept with this
// release's acceptance, its write receipt pending and no reply, and S2 is handed over once.
test("a Send this release accepted and never handed over reaches Claude Code once, as the person's own turn, in a new pod whose turn file is gone", async () => {
  const fake = dispatchFake({ acceptance: "receipt" })
  const pane = await restartedPane(fake, [], { wrote: "nothing" })
  try {
    expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
    expect(pane.lines.map(({ uuid, message, content }) => ({ uuid, message, content }))).toEqual([
      { uuid: OWN_ROW, message: S2, content: STORED },
    ])
    expect(fake.requests.filter((request) => !request.startsWith("written"))).toEqual([
      `accept ${S2}#1`,
    ])
    expect(fake.accepts).toEqual([expect.objectContaining({ writeReceipt: "required" })])
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
  }
})

// The earlier process died before its relay could post the moved reply: Dispatch holds no answer,
// and Claude Code's transcript holds none of the Send's words.
test("a Send the earlier release accepted that Dispatch holds no answer of, and whose words Claude Code's transcript lacks, reaches Claude Code once, as the person's own turn", async () => {
  const fake = dispatchFake({ acceptance: "legacy" })
  const pane = await restartedPane(fake, [{ text: "other words", at: CREATED_MS }])
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

// Another session's reply, or this session's real one, answered the attempt: the person has read
// that answer, so the Send runs in no form, neither as the person's turn nor as a card, and
// nothing is posted.
test("a Send whose attempt anything but this session's moved-Send reply answered reaches Claude Code in no form, and nothing is posted", async () => {
  for (const reply of [
    { author: "ses_other", body: MOVED_ACCEPTED_SEND_REPLY },
    { author: SESSION, body: "Shipped." },
  ]) {
    const fake = dispatchFake({ acceptance: "legacy", reply })
    const pane = await restartedPane(fake, [])
    try {
      expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
      expect(pane.lines).toEqual([])
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
      expect(pane.takes).toEqual([])
    } finally {
      await pane.close()
    }
  }
})

// What the person reads of the attempt on Dispatch decides how often Claude Code runs the Send: a
// withdrawal, a failure and an error reply of another reason told them, and an acceptance with a
// write receipt is one a release with write receipts made, which may have written it, so none runs
// it; an acceptance Dispatch records as no user turn runs it once, as its card.
test.each([
  ["a Stop withdrew it", { attempt: { withdrawn_at: CREATED_AT } }, 0, true],
  ["it failed", { attempt: { state: "failed" } }, 0, true],
  [
    "an error reply of another reason answered it",
    { attempt: { reply_reason: "another" } },
    0,
    true,
  ],
  [
    "a release with write receipts accepted it",
    { recovered: { write_receipt: "pending" } },
    0,
    false,
  ],
  [
    "Dispatch records its acceptance as no user turn",
    { recovered: { accepted_as: null } },
    1,
    false,
  ],
] as const)(
  "a Send the earlier release accepted where %s reaches Claude Code that many times",
  async (_name, record, runs, threadRead) => {
    const fake = dispatchFake({ acceptance: "legacy", ...record })
    const pane = await restartedPane(fake, [])
    try {
      if (runs === 1) await expectCard(pane)
      else {
        expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
        expect(pane.lines).toEqual([])
      }
      expect(fake.requests).toEqual(
        threadRead ? [`recover ${S2}#1`, `thread ${S2}`] : [`recover ${S2}#1`],
      )
      expect(fake.replies).toEqual([])
      expect(pane.takes).toEqual([])
    } finally {
      await pane.close()
    }
  },
)

/** A picture of S2's, as a person's message gives it, and a Send of that picture and no words. */
const PICTURE = "dispatch://agent/ses_claude/artifact/s2-shot-png@v1"
const PICTURE_ONLY = `![shot.png](${PICTURE})`

/** S2's frame, brought back to `pane`, reaches Claude Code once as the person's own turn from the
 *  one accept of an attempt the earlier release recorded handled and never accepted: one line under
 *  its attempt's own row id carrying the stored body `body`, its row tagged as S2, from an accept
 *  that asks for the write receipt and states that the earlier release recorded the attempt
 *  handled, and with no reply on the attempt. */
async function expectAcceptedTurn(
  pane: RestartedPane,
  fake: DispatchFake,
  body = STORED,
): Promise<void> {
  expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
  expect(pane.lines.map(({ uuid, message, content }) => ({ uuid, message, content }))).toEqual([
    { uuid: OWN_ROW, message: S2, content: body },
  ])
  expect(fake.requests.filter((request) => !request.startsWith("written"))).toEqual([
    `recover ${S2}#1`,
    `thread ${S2}`,
    `accept ${S2}#1`,
  ])
  expect(fake.accepts).toEqual([
    expect.objectContaining({ writeReceipt: "required", handled: "before_receipts" }),
  ])
  pane.router().observe(liveRow(OWN_ROW, body))
  await waitFor(async () => pane.messageOf(OWN_ROW) === S2, "S2's row tagged as S2")
  expect(fake.replies).toEqual([])
}

// The earlier release records an attempt handled before it accepts it, so a stop between the two
// leaves a Send it never accepted and never showed: Dispatch holds no acceptance and no answer of
// it, and Claude Code's transcript none of its words. Its frame then makes the one accept such an
// attempt gets, stating that the earlier release recorded it handled, so Dispatch takes it past
// its minute, and the Send reaches Claude Code once as the person's own turn, whatever its age.
test("a Send the earlier release recorded handled and never accepted, whose words Claude Code's transcript lacks, reaches Claude Code once as the person's own turn", async () => {
  for (const createdAt of [CREATED_AT, LATE_CREATED_AT]) {
    const fake = dispatchFake({ acceptance: "none", createdAt })
    const pane = await restartedPane(fake, [{ text: "other words", at: Date.parse(createdAt) }])
    try {
      await expectAcceptedTurn(pane, fake)
    } finally {
      await pane.close()
    }
  }
})

// Dispatch refuses that accept for good where the message is a card by nature (ACCEPT_NOT_* and
// ACCEPT_WRITTEN_BY_AGENT), where it is stale, and where the session's token is refused: Claude
// Code's transcript holds no row and no card of the Send, so its card reaches Claude Code once,
// naming no person's message, and nothing is posted.
test.each([
  ["ACCEPT_STALE", 409],
  ["ACCEPT_NOT_DIRECT", 409],
  ["ACCEPT_NOT_WRITTEN_BY_PERSON", 409],
  ["ACCEPT_WRITTEN_BY_AGENT", 409],
  ["ACCEPT_NOT_ASIDE_OR_STEER", 409],
  ["ACCEPT_NOT_REQUESTED_BY_PERSON", 409],
  ["ACCEPT_NOT_REQUESTED_BY_AUTHOR", 409],
  ["ACCEPT_FORBIDDEN", 403],
  ["UNAUTHORIZED", 401],
] as const)(
  "a Send the earlier release recorded handled and never accepted, whose accept Dispatch refuses with %s, reaches Claude Code once, as its card",
  async (code, status) => {
    const fake = dispatchFake({
      acceptance: "none",
      acceptRefusal: new DispatchServiceError(code, status, `refused: ${code}`),
    })
    const pane = await restartedPane(fake, [])
    try {
      expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
      expect(pane.lines).toHaveLength(1)
      expect(pane.lines[0]?.message).toBeUndefined()
      expect(String(pane.lines[0]?.content)).toContain("frame words")
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`, `accept ${S2}#1`])
      expect(fake.replies).toEqual([])
    } finally {
      await pane.close()
    }
  },
)

// A row of its words, alone or in a card the earlier release showed when its accept failed, may
// be the Send's: whether Claude Code has it cannot be told, so nothing is accepted, nothing goes
// to Claude Code, and the attempt gets the cannot-tell reply once.
test("a Send the earlier release recorded handled and never accepted cannot be told where a row or a card of its words holds them, and gets the cannot-tell reply once", async () => {
  for (const row of [` ${STORED}\n`, EARLIER_CARD]) {
    const fake = dispatchFake({ acceptance: "none" })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCannotTell(pane, fake, true)
      expect(fake.accepts).toEqual([])
    } finally {
      await pane.close()
    }
  }
})

// Where Claude Code's transcript cannot be read, whether Claude Code has the Send cannot be told
// yet: the frame hands nothing over, as a turn or as a card, and returns to the listener, and the
// session announces it to the bridge undecided once, under its line's id and row ids, which the
// bridge holds undecided_input for the person. Each redelivery reads again, and the first read that
// succeeds decides the Send and ends the announcement: no row of its words makes it the person's
// own turn, once, and a row of them gets the cannot-tell reply.
test("a Send the earlier release recorded handled and never accepted stays unresolved and announced undecided while the transcript cannot be read, and the first good read decides it", async () => {
  for (const decided of ["absent", "row"] as const) {
    let reads = 0
    const fake = dispatchFake({ acceptance: "none" })
    const pane = await restartedPane(
      fake,
      async () => {
        if (++reads <= 2) throw new Error("the transcript cannot be read")
        return decided === "row" ? [{ text: STORED, at: CREATED_MS }] : []
      },
      { waiting: true },
    )
    try {
      for (let frame = 1; frame <= 2; frame++) {
        await expect(pane.channel.enqueue(personSend(S2, 1), openDelivery)).rejects.toBeInstanceOf(
          UserTurnAcceptanceUnresolvedError,
        )
      }
      expect(pane.lines).toEqual([])
      expect(fake.accepts).toEqual([])
      expect(fake.replies).toEqual([])
      await waitFor(async () => pane.announcements.length > 0, "S2 announced to the bridge")
      expect(pane.announcements.map(({ line, ended }) => ({ line, ended }))).toEqual([
        {
          line: expect.objectContaining({
            kind: "waiting",
            id: S2,
            uuid: OWN_ROW,
            message: S2,
            reason: "undecided_input",
          }),
          ended: false,
        },
      ])
      fake.requests.splice(0)
      if (decided === "absent") {
        await expectAcceptedTurn(pane, fake)
      } else {
        expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
        expect(pane.lines).toEqual([])
        expect(fake.replies).toEqual([CANNOT_TELL_REPLY])
      }
      await waitFor(
        async () => pane.announcements.every(({ ended }) => ended),
        "S2's announcement to end",
      )
      expect(pane.announcements).toHaveLength(1)
    } finally {
      await pane.close()
    }
  }
})

// A Send of a picture and no words, which the line rule leaves no words of, is matched by the link
// its body gives the picture, as its own turn and its card would write it: where no row holds the
// link, it reaches Claude Code once as the person's own turn; where a row or a card holds it,
// whether Claude Code has it cannot be told.
test("a Send of a picture alone that the earlier release recorded handled and never accepted is matched by the picture's link", async () => {
  const card = EARLIER_CARD.replace(`body: ${STORED}`, `body: "${PICTURE_ONLY}"`)
  const transcripts: (readonly NativeSendText[])[] = [
    [],
    [{ text: PICTURE_ONLY, at: CREATED_MS }],
    [{ text: card, at: CREATED_MS }],
  ]
  for (const rows of transcripts) {
    const fake = dispatchFake({ acceptance: "none", body: PICTURE_ONLY })
    const pane = await restartedPane(fake, rows)
    try {
      if (rows.length === 0) {
        await expectAcceptedTurn(pane, fake, PICTURE_ONLY)
      } else {
        await expectCannotTell(pane, fake, true)
        expect(fake.accepts).toEqual([])
      }
    } finally {
      await pane.close()
    }
  }
})

// A read of Dispatch's thread that fails tells nothing of a Send the earlier release recorded
// handled and never accepted: its frame stays unresolved, with no card and no turn, and the session
// announces it to the bridge undecided. The redelivery reads the thread again, and the read that
// succeeds decides the Send once: it reaches Claude Code as the person's own turn, and the
// announcement ends.
test("a Send the earlier release recorded handled and never accepted stays unresolved and announced undecided while Dispatch's thread cannot be read, and the first good read decides it once", async () => {
  let threads = 0
  const fake = dispatchFake({ acceptance: "none", threadFails: () => ++threads === 1 })
  const pane = await restartedPane(fake, [], { waiting: true })
  try {
    await expect(pane.channel.enqueue(personSend(S2, 1), openDelivery)).rejects.toBeInstanceOf(
      UserTurnAcceptanceUnresolvedError,
    )
    expect(pane.lines).toEqual([])
    expect(fake.accepts).toEqual([])
    await waitFor(async () => pane.announcements.length > 0, "S2 announced to the bridge")
    expect(pane.announcements[0]?.line).toMatchObject({
      kind: "waiting",
      id: S2,
      reason: "undecided_input",
    })
    fake.requests.splice(0)
    await expectAcceptedTurn(pane, fake)
    await waitFor(
      async () => pane.announcements.every(({ ended }) => ended),
      "S2's announcement to end",
    )
    expect(pane.announcements).toHaveLength(1)
  } finally {
    await pane.close()
  }
})

// A Send of a picture alone that the earlier release accepted is matched by the picture's link
// too, as its own turn and its card would write it: where no row holds the link, it reaches Claude
// Code once as the person's own turn from Dispatch's acceptance; where a row or a card holds it,
// whether Claude Code has it cannot be told, and it gets the cannot-tell reply.
test("a Send of a picture alone that the earlier release accepted is matched by the picture's link", async () => {
  const card = EARLIER_CARD.replace(`body: ${STORED}`, `body: "${PICTURE_ONLY}"`)
  const transcripts: (readonly NativeSendText[])[] = [
    [],
    [{ text: PICTURE_ONLY, at: CREATED_MS }],
    [{ text: card, at: CREATED_MS }],
  ]
  for (const rows of transcripts) {
    const fake = dispatchFake({ acceptance: "legacy", body: PICTURE_ONLY })
    const pane = await restartedPane(fake, rows)
    try {
      if (rows.length === 0) {
        await expectPersonTurn(pane, fake, PICTURE_ONLY)
      } else {
        await expectCannotTell(pane, fake, true)
      }
    } finally {
      await pane.close()
    }
  }
})

// With no answer at Dispatch, a row of the Send's words dated from 2 s before Dispatch stored it
// on may be the earlier process's write of it, or another input that said the same: whether
// Claude Code has the Send cannot be told, so it goes neither as the turn nor as a card, and its
// attempt, which reads delivered from the earlier release's acceptance, gets the cannot-tell
// reply. A row dated earlier is an older message that said the same.
test("a Send Dispatch holds no answer of cannot be told where Claude Code's transcript holds its words from 2 s before its creation on: it gets the cannot-tell reply once, and goes neither as the person's turn nor as a card", async () => {
  for (const at of [CREATED_MS - 1_999, undefined]) {
    const fake = dispatchFake({ acceptance: "legacy" })
    const pane = await restartedPane(fake, [{ text: ` ${STORED}\n`, at }])
    try {
      await expectCannotTell(pane, fake, true)
    } finally {
      await pane.close()
    }
  }
  const fake = dispatchFake({ acceptance: "legacy" })
  const pane = await restartedPane(fake, [{ text: STORED, at: CREATED_MS - 2_001 }])
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

// A release with write receipts kept S2's attempt as its card and retired its reservation, so no
// release before write receipts handled it: its frame keeps the card, as a frame of any attempt
// the session handled does, and Dispatch is asked nothing, though Dispatch shows the earlier
// release's case.
test("a Send a release with write receipts kept as its card keeps it when its frame comes back, and Dispatch is asked nothing", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const pane = await restartedPane(fake, [], { wrote: "this release" })
  try {
    await expectCard(pane)
    expect(fake.requests).toEqual([])
  } finally {
    await pane.close()
  }
})

// The pane can resume long after its stop: Envoy's stream keeps the frame for its duplicate window
// (`DELIVERY_DUPLICATE_WINDOW_MS`), and recovery holds the Send to no bound of its own. A frame
// that comes a minute short of that window, long past the listener's gone horizon, reaches Claude
// Code once as the person's own turn, moved-Send reply or no answer alike. Nothing is posted on the
// attempt, so Dispatch's card reads the earlier release's acceptance as delivered and no
// cannot-tell reply holds it.
test("a late frame of a Send answered with this session's moved-Send reply, or not at all, reaches Claude Code once, as the person's own turn, and nothing is posted on its attempt", async () => {
  for (const reply of [{ author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY }, undefined]) {
    const fake = dispatchFake({ acceptance: "legacy", reply, createdAt: LATE_CREATED_AT })
    const pane = await restartedPane(fake, [{ text: "other words", at: LATE_MS + 60_000 }])
    try {
      await expectPersonTurn(pane, fake)
    } finally {
      await pane.close()
    }
  }
})

/** The card a later process of the earlier release showed of S2's attempt 1, as Claude Code's
 *  transcript holds it: the card writes the message's words on one line of its own (`body`). */
const EARLIER_CARD = [
  "envoy:",
  "  to: you (ses_claude)",
  "  from: dispatch",
  '  at: "2025-10-09T08:53:20Z"',
  `  id: evt-${S2}-1`,
  "  reply_with:",
  `    command: dispatch message --body ... --in-reply-to ${S2}`,
  "  dispatch:",
  "    type: message.created",
  "    actor:",
  "      kind: user",
  "      id: alice",
  "    payload:",
  `      id: ${S2}`,
  `      body: ${STORED}`,
].join("\n")

// A later process of the earlier release, which saved no reservation, ran S2's attempt as a card
// after its moved-Send reply. The card in Claude Code's transcript, alone in its row or folded
// behind another input, holds the Send's words, which may be that card's or another input's that
// said the same: the upgraded session's frame of it cannot be told, and goes neither as the
// person's own turn nor as a card. The moved-Send reply is this session's own, so the cannot-tell
// reply is posted once, in its place.
test("a Send the earlier release showed as a card after its moved-Send reply cannot be told, gets the cannot-tell reply once, and goes neither as the person's own turn nor as a card", async () => {
  for (const row of [EARLIER_CARD, `an input before it\n${EARLIER_CARD}`]) {
    const fake = dispatchFake({
      acceptance: "legacy",
      reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
    })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCannotTell(pane, fake, true)
    } finally {
      await pane.close()
    }
  }
})

/** A person's Send longer than the 32,000 UTF-16 units of a body a Dispatch event carries
 *  (`DISPATCH_EVENT_BODY_MAX`), so the event that brought it cut it, inside its line 501. */
const LONG = Array.from(
  { length: 600 },
  (_, index) => `line ${index}: the person wrote a long Send that runs past one event`,
).join("\n")

/** The card a release before write receipts showed of S2's attempt 1 where Dispatch's event cut
 *  its body to `cut`, laid out as 7.3.0's renderInbound writes it: the first part, quoted on one
 *  line, and the note that it is the first part only. */
function cutCard(cut: string): string {
  return [
    "envoy:",
    "  to: you (ses_claude)",
    "  from: dispatch",
    '  at: "2025-10-09T08:53:20Z"',
    `  id: evt-${S2}-1`,
    "  reply_with:",
    `    command: dispatch message --body ... --in-reply-to ${S2}`,
    "  dispatch:",
    "    type: message.created",
    "    actor:",
    "      kind: user",
    "      id: alice",
    "    payload:",
    `      id: ${S2}`,
    `      body: ${JSON.stringify(cut)}`,
    "      body_truncated: true",
    `  body_note: the body is its first part only; read it whole with GET /api/v1/messages/${S2}`,
  ].join("\n")
}

/** The card a release before write receipts showed of message `id`'s event where the bus refused
 *  it whole and the outbox sent its stand-in (`payload_omitted`), laid out as 7.3.0's
 *  renderInbound writes it: the message's id, and no words. */
function standInCard(id: string): string {
  return [
    "envoy:",
    "  to: you (ses_claude)",
    "  from: dispatch",
    '  at: "2025-10-09T08:53:20Z"',
    `  id: evt-${id}-1`,
    "  dispatch:",
    "    type: message.created",
    "    actor:",
    "      kind: user",
    "      id: alice",
    "    payload:",
    `      id: ${id}`,
    "      payload_omitted: true",
    `  body_note: "this event carries no body: it was too large for the bus; read it whole with GET /api/v1/messages/${id}"`,
  ].join("\n")
}

// An earlier release's card of a Send whose event cut its body holds the first part alone, ending
// inside a line. Alone in its row or folded behind another input, it may be the Send's write where
// its lines are the Send's first lines and its last line starts the Send's next one, so the frame
// of such a Send cannot be told at any age, and the model never reads that part twice: it gets the
// cannot-tell reply where Dispatch holds no answer of the attempt, and in place of this session's
// moved-Send reply where that answered it.
test("a Send longer than one event that the earlier release showed as a cut card cannot be told, gets the cannot-tell reply once, and goes neither as the person's own turn nor as a card", async () => {
  const card = cutCard(LONG.slice(0, 32_000))
  for (const reply of [{ author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY }, undefined]) {
    for (const row of [card, `an input before it\n${card}`]) {
      const fake = dispatchFake({ acceptance: "legacy", reply, body: LONG })
      const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
      try {
        await expectCannotTell(pane, fake, true)
      } finally {
        await pane.close()
      }
    }
  }
})

test("a cut card whose first part is not the Send's start lets the Send become the person's own turn", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
    body: LONG,
  })
  const other = `an earlier Send's line\n${LONG}`.slice(0, 32_000)
  const pane = await restartedPane(fake, [{ text: cutCard(other), at: CREATED_MS + 60_000 }])
  try {
    await expectPersonTurn(pane, fake, LONG)
  } finally {
    await pane.close()
  }
})

// Where the bus refused the event whole, the earlier release showed the outbox's stand-in, a card
// with no words that names the message, and not the attempt. The agent may have read the message
// through it, so a stand-in of the Send's own message, alone or folded behind another input, makes
// its frame one that cannot be told; a stand-in of another message holds nothing of the Send.
test("a stand-in card the earlier release showed of the Send's message makes the Send one that cannot be told, and one of another message lets the turn through", async () => {
  const card = standInCard(S2)
  for (const row of [card, `an input before it\n${card}`]) {
    const fake = dispatchFake({
      acceptance: "legacy",
      reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
    })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCannotTell(pane, fake, true)
    } finally {
      await pane.close()
    }
  }
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const otherMessage = "22222222-2222-4222-8222-222222222222"
  const pane = await restartedPane(fake, [
    { text: standInCard(otherMessage), at: CREATED_MS + 60_000 },
  ])
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

// Claude Code folds inputs that wait behind a turn into one row, whose lines then hold each
// input's lines. A row whose lines hold the Send's, by the line rule, may be the earlier process's
// write of it, beside others' words, so the Send cannot be told; a line that says more than the
// Send's words is another input.
test("a Send whose words Claude Code folded into one row with other inputs cannot be told and gets the cannot-tell reply, and a line that says more than its words holds none of them", async () => {
  const folded = dispatchFake({ acceptance: "legacy" })
  const foldedPane = await restartedPane(folded, [
    { text: `an input before it\n  ${STORED}\n\nan input after it`, at: CREATED_MS },
  ])
  try {
    await expectCannotTell(foldedPane, folded, true)
  } finally {
    await foldedPane.close()
  }
  const longer = dispatchFake({ acceptance: "legacy" })
  const longerPane = await restartedPane(longer, [
    { text: `an input before it\n${STORED} and more`, at: CREATED_MS },
  ])
  try {
    await expectPersonTurn(longerPane, longer)
  } finally {
    await longerPane.close()
  }
})

// With no bound of its own, recovery keeps a late frame from a second run by the words check alone:
// where Claude Code's transcript holds the Send's words, in a row of its own, folded behind another
// input, or in a card the earlier release showed of it, whole, cut or as a stand-in, the frame
// cannot be told, moved-Send reply or no answer alike, and goes neither as the turn nor as a card;
// the attempt gets the cannot-tell reply, in place of this session's moved-Send reply where that
// answered it.
test("a late frame of a Send whose words Claude Code's transcript holds, in a row, a fold or a card, cannot be told, and goes neither as the person's own turn nor as a card", async () => {
  const rows = [
    { text: ` ${STORED}\n` },
    { text: `an input before it\n  ${STORED}\n\nan input after it` },
    { text: `an input before it\n${EARLIER_CARD}` },
    { text: cutCard(LONG.slice(0, 32_000)), body: LONG },
    { text: `an input before it\n${standInCard(S2)}` },
  ]
  for (const reply of [{ author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY }, undefined]) {
    for (const { text, body } of rows) {
      const fake = dispatchFake({ acceptance: "legacy", reply, body, createdAt: LATE_CREATED_AT })
      const pane = await restartedPane(fake, [{ text, at: LATE_MS + 60_000 }])
      try {
        await expectCannotTell(pane, fake, true)
      } finally {
        await pane.close()
      }
    }
  }
})

// The cannot-tell reply of an earlier frame of the attempt keeps the attempt's state at Dispatch,
// which stores only its reason. A restarted session whose turn file holds no record of that reply,
// as the earlier release's file holds none, reads that reason in Dispatch's thread: the Send cannot
// be told, whatever Claude Code's transcript holds, so it goes neither as the person's own turn nor
// as a card, and nothing more is posted.
test("a frame of a Send whose attempt Dispatch holds answered with the cannot-tell reason goes neither as the person's own turn nor as a card, and nothing more is posted", async () => {
  for (const sends of [[], [{ text: ` ${STORED}\n`, at: CREATED_MS }]]) {
    const fake = dispatchFake({ acceptance: "legacy", replyReason: "transcript_unread" })
    const pane = await restartedPane(fake, sends)
    try {
      await expectCannotTell(pane, fake, false)
    } finally {
      await pane.close()
    }
  }
})

// The plugin's own read finds no row of the Send's words, but the bridge's first start after a
// bridge that kept no journal reads a restored row of them, which may be the Send's, and answers
// its line transcript_unread, never writing it. The earlier release's acceptance keeps no
// reservation that recovery could answer, so the frame answers the attempt with the cannot-tell
// reply itself, once, and settles; nothing records the Send written or taken.
test("a Send the earlier release accepted whose line the bridge answers transcript_unread gets the cannot-tell reply once, and nothing records it written or taken", async () => {
  const fake = dispatchFake({ acceptance: "legacy" })
  const pane = await restartedPane(fake, [], { bridge: "cannot tell" })
  try {
    expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
    expect(pane.lines.map(({ uuid, message }) => ({ uuid, message }))).toEqual([
      { uuid: OWN_ROW, message: S2 },
    ])
    expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`, `thread ${S2}`])
    expect(fake.replies).toEqual([CANNOT_TELL_REPLY])
    expect(pane.takes).toEqual([])
    expect(pane.state().nativeWritten(`${S2}#1`)).toBe(false)
    await pane.channel.enqueue(personSend(S2, 1), openDelivery)
    await pane.router().recover()
    expect(pane.lines).toHaveLength(1)
    expect(fake.replies).toEqual([CANNOT_TELL_REPLY])
    expect(pane.takes).toEqual([])
  } finally {
    await pane.close()
  }
})

// The relaunch posted the moved-Send reply on S2's attempt, and the head plugin's recovery reads
// a row of S2's words in Claude Code's transcript: whether Claude Code has S2 cannot be told. The
// moved-Send reply says the Send can still reach the agent, so the cannot-tell reply is posted
// once, which Dispatch puts in that reply's place. Control: an answer step that reads the moved
// reply as Dispatch's settled answer of the attempt records it and posts nothing.
test("a Send answered with this session's moved-Send reply whose words Claude Code's transcript holds gets the cannot-tell reply once, in that reply's place", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const pane = await restartedPane(fake, [{ text: ` ${STORED}\n`, at: CREATED_MS }])
  try {
    await expectCannotTell(pane, fake, true)
  } finally {
    await pane.close()
  }
})

// The bridge's first start answers the line of a Send this session's moved-Send reply answered
// transcript_unread, never writing it: the frame answers the attempt with the cannot-tell reply,
// once, in that reply's place, as it does an attempt nothing answered.
test("a Send answered with this session's moved-Send reply whose line the bridge answers transcript_unread gets the cannot-tell reply once", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const pane = await restartedPane(fake, [], { bridge: "cannot tell" })
  try {
    expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
    expect(pane.lines.map(({ uuid, message }) => ({ uuid, message }))).toEqual([
      { uuid: OWN_ROW, message: S2 },
    ])
    expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`, `thread ${S2}`])
    expect(fake.replies).toEqual([CANNOT_TELL_REPLY])
    await pane.router().recover()
    expect(fake.replies).toEqual([CANNOT_TELL_REPLY])
  } finally {
    await pane.close()
  }
})

// Another session's moved-Send reply answered S2's attempt, so its frame writes the bridge no
// line, card or turn, and a bridge that would answer a line transcript_unread never gets one to
// answer: that reply stays the attempt's answer, and nothing is posted.
test("a frame of a Send another session's moved-Send reply answered writes no line beside a bridge that cannot tell, and gets no cannot-tell reply", async () => {
  const fake = dispatchFake({
    acceptance: "legacy",
    reply: { author: "ses_other", body: MOVED_ACCEPTED_SEND_REPLY },
  })
  const pane = await restartedPane(fake, [], { bridge: "cannot tell" })
  try {
    expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe("refused")
    expect(pane.lines).toEqual([])
    expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
  }
})
