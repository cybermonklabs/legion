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
const prefix = "handled-sends"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("handled-send-recovery.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
const S2 = "11ae5c89-897e-41b3-bed6-20c5c014fc1d"
const OWN_ROW = inboxAttemptUUID({ messageId: S2, attempt: 1 })
const CREATED_AT = "2026-12-15T12:11:10.405741Z"
const CREATED_MS = Date.parse(CREATED_AT)
const STORED = "stored words"
const LATE_CREATED_AT = new Date(
  performance.timeOrigin - DELIVERY_DUPLICATE_WINDOW_MS + 60_000,
).toISOString()
const LATE_MS = Date.parse(LATE_CREATED_AT)

interface Reply {
  readonly author: string
  readonly body: string
}

interface DispatchFake {
  readonly requests: string[]
  readonly replies: DeliveryReplyArgs[]
  readonly accepts: unknown[]
  client(): DispatchClient
}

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

interface BridgeLine {
  readonly id: string
  readonly uuid: string
  readonly legacy_uuid?: string
  readonly message?: string
  readonly content: unknown
}

interface Announcement {
  readonly line: Record<string, unknown>
  ended: boolean
}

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

type AcceptanceRead = "recover" | "accept"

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

const CANNOT_TELL_REPLY: DeliveryReplyArgs = {
  error: NATIVE_WRITE_UNKNOWN_REPLY,
  reason: "transcript_unread",
  followUp: false,
}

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

const OWN_MOVED_REPLY: Reply = { author: SESSION, body: MOVED_ACCEPTED_SEND_REPLY }

test("a Send the earlier release accepted and answered with this session's moved-Send reply reaches Claude Code once, as the person's own turn, in a new pod whose turn file is gone", async () => {
  const fake = dispatchFake({ acceptance: "legacy", reply: OWN_MOVED_REPLY })
  const pane = await restartedPane(fake, [], { wrote: "nothing" })
  try {
    await expectPersonTurn(pane, fake, STORED, "accept")
  } finally {
    await pane.close()
  }
})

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
  resetUserTurnAcceptsForTests()
  fake.requests.splice(0)
  const pane = await restartedPane(fake, [], { after: first })
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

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

const SAME_WORDS_ROW = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"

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

const REHANDED_ROW = "0b7e4d2a-9c31-4e58-b6f0-2d8a1c5e7f93"
const MOD_ROW = "c2a9e7f1-5b3d-4c86-9e04-7a1f3b6d8e25"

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

test("a Send the earlier release accepted that Dispatch holds no answer of, and whose words Claude Code's transcript lacks, reaches Claude Code once, as the person's own turn", async () => {
  const fake = dispatchFake({ acceptance: "legacy" })
  const pane = await restartedPane(fake, [{ text: "other words", at: CREATED_MS }])
  try {
    await expectPersonTurn(pane, fake)
  } finally {
    await pane.close()
  }
})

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

const PICTURE = "dispatch://agent/ses_claude/artifact/s2-shot-png@v1"
const PICTURE_ONLY = `![shot.png](${PICTURE})`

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

const LONG = Array.from(
  { length: 600 },
  (_, index) => `line ${index}: the person wrote a long Send that runs past one event`,
).join("\n")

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
