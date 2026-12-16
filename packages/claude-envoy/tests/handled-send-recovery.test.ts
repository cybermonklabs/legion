/**
 * A person's Send that a release before write receipts accepted while its Legion pane stopped,
 * and never handed over, comes back to the session restarted under this release. That release
 * records each attempt handled before it asks Dispatch and saves no reservation, its bridge kept no
 * journal, and its closing relay posts the moved-Send reply for a frame it never handed over. The
 * frame is taken from Dispatch's existing acceptance as the person's own turn where nothing
 * reached Claude Code, as a turn or as a card, and the moved-Send reply answered it or nothing did,
 * whenever Envoy still brings the frame; any other keeps its card, and no path makes an ordinary
 * accept of it. A frame of an attempt this release handled keeps its card and asks Dispatch nothing.
 */
import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { appendFileSync } from "node:fs"
import { mkdir, writeFile } from "node:fs/promises"
import { createServer } from "node:net"
import { dirname, join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/pi-shared/dispatch-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { NativeSendText } from "../src/claude-transcript"
import {
  type ChannelDelivery,
  createChannelDelivery,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboxAttemptUUID, inboxUserUUID } from "../src/inbox-uuid"
import { createInboxNotifier } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouter } from "../src/user-turn-router"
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

/** Dispatch as the restarted pane sees it: `requests` hears each request, and `replies` each
 *  answer the session posts. */
interface DispatchFake {
  readonly requests: string[]
  readonly replies: DeliveryReplyArgs[]
  client(): DispatchClient
}

/**
 * Dispatch after the earlier release accepted S2's attempt 1 with no write receipt (`legacy`), or
 * with no acceptance of it at all (`none`), storing `body` as its words at `createdAt`, when it
 * also opened the attempt. Its thread of S2 holds the attempt, answered by `reply` where one is
 * given.
 */
function dispatchFake(input: {
  readonly acceptance: "legacy" | "none"
  readonly reply?: Reply | undefined
  readonly body?: string | undefined
  readonly createdAt?: string
}): DispatchFake {
  const fake: DispatchFake = {
    requests: [],
    replies: [],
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
        acceptMessageDelivery: async (id: string, attempt: number) => {
          fake.requests.push(`accept ${id}#${attempt}`)
          return stored(id, attempt)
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
          return stored(id, attempt)
        },
        getMessageThread: async (id: string) => {
          fake.requests.push(`thread ${id}`)
          return {
            message: {
              id,
              created_at: input.createdAt ?? CREATED_AT,
              deliveries: [
                {
                  attempt: 1,
                  message_id: id,
                  reply_id: replyId,
                  state: "sent",
                  created_at: input.createdAt ?? CREATED_AT,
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

/** A stand-in for a guarded Legion bridge's inbox in front of Claude Code's `transcript`: it
 *  writes each line as a user row under the line's id and answers it taken. */
async function bridgeStandIn(transcript: string) {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: BridgeLine[] = []
  const server = createServer((socket) => {
    socket.setEncoding("utf8")
    let buffered = ""
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as BridgeLine
        buffered = buffered.slice(end + 1)
        lines.push(line)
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
  return { socketPath, lines, close: () => server.close() }
}

/** The restarted pane: the lines its bridge stand-in took, its channel, and the router's warnings.
 *  `messageOf` is the Dispatch message the session tells the live view a row is. */
interface RestartedPane {
  readonly lines: readonly BridgeLine[]
  readonly channel: ChannelDelivery
  readonly warnings: readonly string[]
  readonly messageOf: (row: string) => string | undefined
  router(): UserTurnRouter
  state(): UserTurnState
  close(): Promise<void>
}

/**
 * The pane restarted under this release over a turn file that holds S2's attempt handled and no
 * reservation, beside a guarded bridge that kept no journal of it: the earlier release's file, or
 * one this release wrote when it kept the attempt as its card and retired its reservation. Its
 * router reads `sends` as the person's words Claude Code's transcript holds.
 */
async function restartedPane(
  fake: DispatchFake,
  sends: readonly NativeSendText[],
  options: { readonly wrote?: "the earlier release" | "this release" } = {},
): Promise<RestartedPane> {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  if (options.wrote === "this release") {
    const before = userTurnState(file, await readUserTurnState(file))
    await before.handle(`${S2}#1`)
    await before.retireReservation(`${S2}#1`)
  } else {
    await mkdir(dirname(file), { recursive: true })
    await writeFile(file, JSON.stringify({ handled: [`${S2}#1`], commands: [], rows: [] }))
  }
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  await writeFile(transcript, "")
  const bridge = await bridgeStandIn(transcript)
  const notifier = createInboxNotifier(bridge.socketPath, bridge.socketPath)
  const identity = new SessionIdentity(SESSION, directory)
  const warnings: string[] = []
  let routing: { readonly state: UserTurnState; readonly router: UserTurnRouter } | undefined
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      router: (state) => {
        const router = createUserTurnRouter({
          taken: () => undefined,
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
          dispatch: async () => fake.client(),
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          nativeSends: async () => sends,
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
    lines: bridge.lines,
    channel,
    warnings,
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

/** S2's frame, brought back to `pane`, reaches Claude Code once, as the person's own turn: one
 *  line under its attempt's own row id carrying the stored body `body`, whose row is tagged as S2,
 *  from Dispatch's existing acceptance alone, and with nothing posted on the attempt. */
async function expectPersonTurn(
  pane: RestartedPane,
  fake: DispatchFake,
  body = STORED,
): Promise<void> {
  expect(await pane.channel.enqueue(personSend(S2, 1), openDelivery)).toBe(true)
  expect(pane.lines.map(({ uuid, message, content }) => ({ uuid, message, content }))).toEqual([
    { uuid: OWN_ROW, message: S2, content: body },
  ])
  pane.router().observe(liveRow(OWN_ROW, body))
  await waitFor(async () => pane.messageOf(OWN_ROW) === S2, "S2's row tagged as S2")
  expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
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
// that answer, so the Send is never handed over and the frame keeps its card.
test("a Send whose attempt anything but this session's moved-Send reply answered keeps its card and is never handed over", async () => {
  for (const reply of [
    { author: "ses_other", body: MOVED_ACCEPTED_SEND_REPLY },
    { author: SESSION, body: "Shipped." },
  ]) {
    const fake = dispatchFake({ acceptance: "legacy", reply })
    const pane = await restartedPane(fake, [])
    try {
      await expectCard(pane)
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
    } finally {
      await pane.close()
    }
  }
})

// The earlier release kept the attempt as a card when its accept failed: Dispatch holds no
// acceptance, and an ordinary accept inside the minute would deliver it a second time.
test("a Send Dispatch holds no acceptance of keeps its card, and no ordinary accept is made of it", async () => {
  const fake = dispatchFake({ acceptance: "none" })
  const pane = await restartedPane(fake, [])
  try {
    await expectCard(pane)
    expect(fake.requests).toEqual([`recover ${S2}#1`])
  } finally {
    await pane.close()
  }
})

// With no answer at Dispatch, a row of the Send's words dated from 2 s before Dispatch stored it
// on is the earlier process's write of it; one dated earlier is an older message that said the
// same.
test("a Send Dispatch holds no answer of keeps its card where Claude Code's transcript holds its words from 2 s before its creation on", async () => {
  for (const at of [CREATED_MS - 1_999, undefined]) {
    const fake = dispatchFake({ acceptance: "legacy" })
    const pane = await restartedPane(fake, [{ text: ` ${STORED}\n`, at }])
    try {
      await expectCard(pane)
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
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

// This release kept S2's attempt as its card and retired its reservation, so no release before
// write receipts handled it: its frame keeps the card as before, and Dispatch is asked nothing,
// though Dispatch shows the earlier release's case.
test("a Send this release kept as its card keeps it when its frame comes back, and Dispatch is asked nothing", async () => {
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
// behind another input, holds the Send's words, so the upgraded session's frame of it is no own
// turn and falls back to its card. The Legion bridge answers such a card taken where the
// transcript already holds a row of its message (its card rules, packages/daemon's claudebridge),
// which this stand-in does not do: what reaches it is the card, under the attempt's own row id
// with the message's tag beside it.
test("a Send the earlier release showed as a card after its moved-Send reply falls back to its card, never the person's own turn", async () => {
  for (const row of [EARLIER_CARD, `an input before it\n${EARLIER_CARD}`]) {
    const fake = dispatchFake({
      acceptance: "legacy",
      reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
    })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCard(pane)
      expect(pane.lines.map(({ uuid, legacy_uuid }) => ({ uuid, legacy_uuid }))).toEqual([
        { uuid: OWN_ROW, legacy_uuid: inboxUserUUID(S2) },
      ])
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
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
// inside a line. Alone in its row or folded behind another input, it is the Send's write where its
// lines are the Send's first lines and its last line starts the Send's next one, so the frame of a
// moved-reply Send falls back to its card at any age, and the model never reads that part twice.
test("a Send longer than one event that the earlier release showed as a cut card after its moved-Send reply falls back to its card, never the person's own turn", async () => {
  const card = cutCard(LONG.slice(0, 32_000))
  for (const row of [card, `an input before it\n${card}`]) {
    const fake = dispatchFake({
      acceptance: "legacy",
      reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
      body: LONG,
    })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCard(pane)
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
      expect(fake.replies).toEqual([])
    } finally {
      await pane.close()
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
// with no words that names the message. The agent may have read the message through it, so a
// stand-in of the Send's own message, alone or folded behind another input, makes its frame fall
// back to its card; a stand-in of another message holds nothing of the Send.
test("a stand-in card the earlier release showed of the Send's message falls back to its card, and one of another message lets the turn through", async () => {
  const card = standInCard(S2)
  for (const row of [card, `an input before it\n${card}`]) {
    const fake = dispatchFake({
      acceptance: "legacy",
      reply: { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY },
    })
    const pane = await restartedPane(fake, [{ text: row, at: CREATED_MS + 60_000 }])
    try {
      await expectCard(pane)
      expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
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
// input's lines. A row whose lines hold the Send's, by the line rule, is the earlier process's
// write of it, beside others' words; a line that says more than the Send's words is another input.
test("a Send whose words Claude Code folded into one row with other inputs keeps its card, and a line that says more than its words holds none of them", async () => {
  const folded = dispatchFake({ acceptance: "legacy" })
  const foldedPane = await restartedPane(folded, [
    { text: `an input before it\n  ${STORED}\n\nan input after it`, at: CREATED_MS },
  ])
  try {
    await expectCard(foldedPane)
    expect(folded.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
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
// falls back to its card, moved-Send reply or no answer alike, and nothing is posted on the
// attempt.
test("a late frame of a Send whose words Claude Code's transcript holds, in a row, a fold or a card, falls back to its card, never the person's own turn", async () => {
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
        await expectCard(pane)
        expect(fake.requests).toEqual([`recover ${S2}#1`, `thread ${S2}`])
        expect(fake.replies).toEqual([])
      } finally {
        await pane.close()
      }
    }
  }
})
