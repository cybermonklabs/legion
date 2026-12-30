import { expect, jest, spyOn, test } from "bun:test"
import assert from "node:assert/strict"
import { closeSync, constants, openSync, writeSync } from "node:fs"
import { type FileHandle, mkdir, open, readFile, rename, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  IDEMPOTENCY_KEY_COMMITTED,
  legacyAgentSubject,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { agentStreamCard } from "@legion/pi-shared/agent-stream"
import {
  handledAttemptKey,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { ListToolsResultSchema } from "@modelcontextprotocol/sdk/types.js"
import { nkeys } from "@nats-io/nats-core"
import type { Server, Subprocess } from "bun"
import codexPkg from "../codex/package.json" with { type: "json" }
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import pkg from "../package.json" with { type: "json" }
import type { ChannelTopicSubscription } from "../src/channel-topics"
import type { CodexInboxItem } from "../src/codex/codex-inbox"
import {
  CODEX_ENVOY_USER_AGENT,
  codexCardNotifier,
  codexDispatchClient,
} from "../src/codex/codex-server"
import { CODEX_COMMAND_REFUSAL, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelNotification,
  type ChannelNotifier,
  type ChannelSession,
  type ChannelSessionOptions,
  CLAUDE_ENVOY_USER_AGENT,
  createChannelDelivery,
  postDispatchReply,
  sessionCapabilities,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { ModRequestUnansweredError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { readReplayState, replayStateFile } from "../src/replay-state"
import {
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import { readTakenMessages, recordTakenMessage, type TakenMessage } from "../src/taken-messages"
import {
  createUserTurnRouter,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import { readUserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  deliveryRaw,
  directSubject,
  type FakeClient,
  FakeNats,
  FakeNotifier,
  noInterest,
  openDelivery,
  recordingClient,
  sessionOptions,
  settledWithState,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"
import { NO_TRANSCRIPT } from "./no-transcript"
import { isolatePaneEnvironment } from "./pane-environment"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { reportReleaseFailures, rowReleases } from "./row-release"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

isolatePaneEnvironment()

const releases = rowReleases()
const scratchState = useScratchState()
const temporaryHome = temporaryDirectories("claude-envoy-home")
const harnessDirectory = temporaryDirectories("claude-envoy-harness")
reportReleaseFailures(releases)
const DISPATCH_TOKEN = fixtureSecret("dsp")

function relayed(
  nats: FakeNats,
  seq: number,
  raw: string,
  recipient = "ses_claude",
  delivered = 1,
): string {
  const storedAt = new Date().toISOString().replace("Z", `${String(seq).padStart(6, "0")}Z`)
  nats.emitRelay(recipient, {
    subject: legacyAgentSubject(recipient),
    delivered,
    seq,
    raw,
    storedAt,
    reply: `_INBOX.${seq}`,
  })
  return storedAt
}

function expectedRelayTiming(request: unknown, storedAt: string) {
  const elapsed =
    typeof request === "object" && request !== null && "plugin_receipt_to_accept_ms" in request
      ? request.plugin_receipt_to_accept_ms
      : undefined
  expect(elapsed).toBeWithin(0, Infinity)
  return {
    envoy_stored_at: storedAt,
    plugin_receipt_to_accept_ms: elapsed,
  }
}

interface RecordedReply {
  readonly target: DispatchDelivery
  readonly result: { readonly body?: string; readonly error?: string; readonly followUp?: boolean }
}

function recordingReply(): {
  readonly reply: UserTurnRouterOptions["reply"]
  readonly replies: readonly RecordedReply[]
} {
  const replies: RecordedReply[] = []
  return {
    reply: async (target, result) => {
      replies.push({ target, result })
    },
    replies,
  }
}

const roleForwardRaw = JSON.stringify({
  event_id: "evt-role-7",
  dedupe_key: "envoy.role.forward.publish.0123456789abcdef0123456789abcdef",
  source: "agent",
  source_session: "ses_sender",
  topic: "notifications.role.reviewer",
  issued_at: 1_760_000_000_000,
  payload_summary: "Review please",
})

test("writes each Envoy envelope into the session as the rendered card that names its sender", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: recordingReply().reply,
    stderr: (line) => void process.stderr.write(line),
  })

  await delivery.enqueue({ subject: directSubject, raw: deliveryRaw }, openDelivery)

  expect(notifier.notifications).toEqual([
    {
      content:
        'envoy:\n  to: you (ses_claude)\n  from: ses_sender\n  at: "2025-10-09T08:53:20Z"\n  id: evt-42\n  urgency: high\n  reply_with:\n    tool: envoy_send\n    args:\n      session_id: ses_sender\n      in_reply_to: evt-42\n      message: ...\n  summary: Use the channel',
      eventId: "evt-42",
    },
  ])
})

function commentEventRaw(
  type: string,
  eventId: string,
  payload: Record<string, unknown>,
  quiet = false,
): string {
  return JSON.stringify({
    event_id: eventId,
    source: "dispatch",
    source_event_id: "7",
    topic: `notifications.dispatch.issue.CORE-1.${type}`,
    dedupe_key: eventId,
    issued_at: 1_760_000_000_000,
    payload_summary: "CORE-1 comment",
    payload: JSON.stringify({
      id: 7,
      seq: 7,
      issue_key: "CORE-1",
      type,
      actor: { kind: "user", id: "alice" },
      notify: true,
      quiet,
      created_at: "2026-11-02T00:00:00Z",
      payload: {
        id: "22222222-2222-4222-8222-222222222222",
        issue_key: "CORE-1",
        author: { kind: "user", id: "alice" },
        created_at: "2026-11-02T00:00:00Z",
        ...payload,
      },
    }),
    trace_id: eventId,
  })
}

test("a cut comment's card keeps the part its frame carried and the note, and a delete is a card of its own kind", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: recordingReply().reply,
    stderr: (line) => void process.stderr.write(line),
  })
  const subject = "notifications.dispatch.issue.CORE-1.comment"

  await delivery.enqueue(
    {
      subject,
      raw: commentEventRaw("comment.created", "dispatch-cut", {
        body: "The first paragraph.",
        body_truncated: true,
      }),
    },
    openDelivery,
  )
  await delivery.enqueue(
    {
      subject,
      raw: commentEventRaw("comment.deleted", "dispatch-deleted", {
        deleted_at: "2026-11-03T00:00:00Z",
        deleted_by: { kind: "user", id: "alice" },
      }),
    },
    openDelivery,
  )

  const [cut, deleted] = notifier.notifications.map((notification) => notification.content)
  expect(cut).toContain("type: comment.created")
  expect(cut).toContain("body: The first paragraph.")
  expect(cut).toContain(
    "the body is its first part only; read it whole with GET /api/v1/comments/22222222-2222-4222-8222-222222222222",
  )
  expect(deleted).toContain("type: comment.deleted")
  expect(deleted).toContain('deleted_at: "2026-11-03T00:00:00Z"')
  expect(deleted).not.toContain("body:")
})

test("delivers each dedupe key once and answers each relayed frame, never a receipt", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier(nats.order)
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier,
    }),
  )

  try {
    relayed(nats, 1, roleForwardRaw)
    relayed(nats, 2, roleForwardRaw)
    await waitFor(
      async () =>
        nats.repliesOn("_INBOX.1").includes("done") && nats.repliesOn("_INBOX.2").includes("done"),
      "both frames answered",
    )

    expect(notifier.notifications).toHaveLength(1)
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "done"])
    expect(nats.repliesOn("_INBOX.2")).toEqual(["received", "done"])
    expect(nats.published).toHaveLength(4)
  } finally {
    await session.shutdown()
  }
})

function listenerSend(
  send: string,
  direct?: {
    readonly messageId: string
    readonly recipient: string
    readonly mode?: "steer" | "aside" | "btw"
    readonly body?: string
    readonly issueKey?: string
  },
): string {
  const recipient = direct?.recipient ?? "ses_claude"
  const messageId = direct?.messageId ?? "33333333-3333-4333-8333-333333333333"
  const issueKey = direct?.issueKey ?? (direct === undefined ? "CORE-1" : null)
  const mode = direct === undefined ? "aside" : (direct.mode ?? "steer")
  return JSON.stringify({
    event_id: `evt-${send}`,
    source: "dispatch",
    source_event_id: `src-${send}`,
    topic: legacyAgentSubject(recipient),
    dedupe_key: `agent.${recipient}.${messageId}:${mode}`,
    issued_at: 1_760_000_000_000,
    payload_summary: "Run the migration",
    payload: JSON.stringify({
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: issueKey,
        payload: {
          author: { id: "alice", kind: "user" },
          body: direct?.body ?? "Run the migration",
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: messageId,
          in_reply_to: null,
          issue_key: issueKey,
          target: `session:${recipient}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode },
    }),
    trace_id: `trace-${send}`,
  })
}

const SIDE_ANSWER = "the side answer"

async function paneSendHarness(
  options: {
    readonly host?: "Claude Code" | "Codex"
    readonly acceptGate?: { readonly messageId: string; readonly waiting: Promise<void> }
    readonly acceptedBody?: string
    readonly replyGate?: Promise<void> | ((messageId: string) => Promise<void> | undefined)
    readonly replyWire?: (request: ReturnType<Request["clone"]>) => Response | Promise<Response>
    readonly runGate?: Promise<void>
    readonly deregisterGate?: (sessionId: string) => Promise<void> | undefined
    readonly pictureGate?: Promise<void>
    readonly stateDirectory?: string
    readonly nats?: FakeNats
    readonly takeHold?: Promise<void>
    readonly held?: (
      starting: Promise<ChannelSession>,
      seen: { readonly nats: FakeNats; readonly registrations: readonly string[] },
    ) => Promise<ChannelSession>
  } = {},
) {
  const stateDirectory = options.stateDirectory ?? scratchState()
  const ownDirectory = harnessDirectory()
  const identity = new SessionIdentity("ses_claude", ownDirectory)
  const nats = options.nats ?? new FakeNats()
  const registrations: string[] = []
  const accepts: { messageId: string; request: unknown; handled: string[] }[] = []
  const replies: { messageId: string; query: string; request: unknown }[] = []
  const takes: { commentId: string; request: unknown; handled: string[] }[] = []
  const commentReplies: { path: string; query: string; request: unknown }[] = []
  const sideTurns: string[] = []
  const pictureReads: string[] = []
  const writes: ChannelNotification[] = []
  const modCalls: ModCallName[] = []
  const firstWrite = Promise.withResolvers<void>()
  const secondWrite = Promise.withResolvers<void>()
  const takeStarted = Promise.withResolvers<void>()
  const takeLanded = Promise.withResolvers<void>()
  const idleWaiters: (() => void)[][] = []
  const answerWaits: number[] = []
  const routers: UserTurnRouter[] = []
  const notifier = {
    async notification(notification: ChannelNotification): Promise<"taken"> {
      switch (writes.push(notification)) {
        case 1:
          await firstWrite.promise
          break
        case 2:
          await secondWrite.promise
          break
      }
      return "taken"
    },
  }
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: keyedLayer(
      async (request: Request) => {
        const { pathname: path, search } = new URL(request.url)
        const repliedTo = /^\/api\/v1\/messages\/([^/]+)\/reply$/.exec(path)?.[1]
        const answer =
          request.method === "POST" && repliedTo !== undefined ? options.replyWire : undefined
        const original = answer === undefined ? undefined : request.clone()
        const { body: read, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        if (request.method === "GET" && path === "/api/v1/agents/ses_claude/artifacts/picture") {
          pictureReads.push(path)
          await options.pictureGate
          return new Response(null, { status: 404 })
        }
        if (request.method === "POST" && repliedTo !== undefined) {
          replies.push({ messageId: repliedTo, query: search, request: read })
          const { replyGate } = options
          await (typeof replyGate === "function" ? replyGate(repliedTo) : replyGate)
          if (answer !== undefined && original !== undefined) return answer(original)
          return Response.json({})
        }
        const commentReplied = /^\/api\/v1\/comments\/[^/]+\/(?:direct-replies|reply)$/.test(path)
        if (request.method === "POST" && commentReplied) {
          commentReplies.push({ path, query: search, request: read })
          return Response.json({})
        }
        const commentId = /^\/api\/v2\/comments\/([^/]+)\/deliveries\/1\/state$/.exec(path)?.[1]
        if (request.method === "PUT" && commentId !== undefined) {
          const taken: unknown = await request.json()
          const { handled } = await readUserTurnState(
            userTurnStateFile(stateDirectory, identity.id),
          )
          takes.push({ commentId, request: taken, handled })
          return Response.json({
            comment_id: commentId,
            body: options.acceptedBody ?? `stored ${commentId}`,
            delivery: "steer",
          })
        }
        const messageId = /^\/api\/v1\/messages\/([^/]+)\/deliveries\/1\/accept$/.exec(path)?.[1]
        if (request.method !== "POST" || messageId === undefined) {
          return new Response(`unexpected request: ${request.method} ${path}`, { status: 404 })
        }
        const { handled } = await readUserTurnState(userTurnStateFile(stateDirectory, identity.id))
        accepts.push({ messageId, request: read, handled })
        if (options.acceptGate?.messageId === messageId) await options.acceptGate.waiting
        return Response.json({
          message_id: messageId,
          body:
            options.acceptedBody ??
            (options.pictureGate === undefined
              ? `stored ${messageId}`
              : `stored ${messageId} ![picture](dispatch://agent/ses_claude/artifact/picture@v1)`),
          delivery: "steer",
        })
      },
      { judged: (response) => response.ok },
    ),
  })
  try {
    const configPath = join(ownDirectory, "envoy.json")
    await writeFile(
      configPath,
      JSON.stringify({
        dispatch: { serverUrl: server.url.origin, token: DISPATCH_TOKEN },
      }),
    )
    const configFile = sessionConfigFile("claude", { ENVOY_CONFIG_FILE: configPath })
    const handoffPid = 781
    const handoff = sessionHandoffFile(stateDirectory, handoffPid)
    await writeSessionHandoff(handoff, identity.id)
    const claude = modSession({
      link: {
        connected: () => true,
        request: async (name) => {
          modCalls.push(name)
          if (name === "model.fork") sideTurns.push(name)
          await options.runGate
          if (name === "model.fork") {
            const answer: ModCallResults["model.fork"] = { isAnswered: true, text: SIDE_ANSWER }
            return answer as ModCallResults[typeof name]
          }
          throw new Error(`unexpected mod request: ${name}`)
        },
      },
      warn: () => undefined,
    })
    const starting = startChannelSession(
      sessionOptions(identity, stateDirectory, {
        client: recordingClient(registrations, {
          unregisterSession: async ({ sessionID }) => {
            registrations.push(`unregister ${sessionID}`)
            await options.deregisterGate?.(sessionID)
          },
        }),
        configFile,
        connection: nats,
        handoffPid,
        notifier,
        ...(options.host === "Codex" ? { userAgent: CODEX_ENVOY_USER_AGENT } : {}),
        router: (state, reply, taken) => {
          const takeHold = options.takeHold
          const shared = {
            dispatch: (ms: number) => userTurnDispatchClient(identity, configFile, ms),
            reply,
            taken:
              takeHold === undefined
                ? taken
                : async (take: TakenMessage) => {
                    takeStarted.resolve()
                    await takeHold
                    await taken(take)
                    takeLanded.resolve()
                  },
            sessionId: () => identity.id,
            state,
            warn: () => undefined,
          }
          const router =
            options.host === "Codex"
              ? createCodexUserTurnRouter({
                  ...shared,
                  ask: async (question) => {
                    sideTurns.push(question)
                    await options.runGate
                    return question
                  },
                  deliver: async ({ content, dispatchMessageId }) => {
                    await notifier.notification({
                      content,
                      ...(dispatchMessageId === undefined ? {} : { eventId: dispatchMessageId }),
                    })
                  },
                })
              : createUserTurnRouter({
                  ...NO_TRANSCRIPT,
                  ...shared,
                  effortPicked: () => undefined,
                  inbox: notifier.notification,
                  refreshSettings: () => undefined,
                  session: claude,
                })
          const index = idleWaiters.push([]) - 1
          routers.push(router)
          return {
            ...router,
            answersPosted() {
              answerWaits.push(index)
              return router.answersPosted()
            },
            idle() {
              for (const waiter of idleWaiters[index]?.splice(0) ?? []) waiter()
              return router.idle()
            },
          }
        },
      }),
    )
    const channel = await (options.held?.(starting, { nats, registrations }) ?? starting)
    const move = async (id: string): Promise<void> => {
      const registration = `subscribe ${id} [aside,steer]`
      const before = registrations.filter((line) => line === registration).length
      await writeSessionHandoff(handoff, id)
      await waitFor(
        async () => registrations.filter((line) => line === registration).length > before,
        `the relay for ${id} to register`,
      )
    }
    return {
      accepts,
      answerWaits,
      commentReplies,
      channel,
      firstWrite,
      nextIdleOf: (index: number): Promise<void> => {
        const { promise, resolve } = Promise.withResolvers<void>()
        idleWaiters[index]?.push(resolve)
        return promise
      },
      modCalls,
      move,
      nats,
      pictureReads,
      registrations,
      replies,
      secondWrite,
      sideTurns,
      takeLanded: takeLanded.promise,
      takeStarted: takeStarted.promise,
      takes,
      stateDirectory,
      writes,
      async stop(stopping = channel.shutdown()) {
        const reported = (error: unknown): void => {
          releases.push(() => Promise.reject(error))
        }
        await settled("the harness's session to shut down", stopping).catch(reported)
        for (const router of routers) {
          await settled("the session's late answers to be posted", router.answersPosted()).catch(
            reported,
          )
          await settled("the records of those answers to be written", router.idle()).catch(reported)
        }
        Object.assign(configFile, { path: null, error: "the harness stopped" })
        server.stop(true)
        firstWrite.resolve()
        secondWrite.resolve()
      },
    }
  } catch (error) {
    server.stop(true)
    throw error
  }
}

const FIRST_SEND = "11111111-1111-4111-8111-111111111111"
const SECOND_SEND = "22222222-2222-4222-8222-222222222222"

for (const first of ["Send", "card"] as const) {
  test(`a Send reaches Dispatch while an earlier ${first} waits for Claude Code`, async () => {
    const { accepts, firstWrite, nats, secondWrite, stateDirectory, stop, writes } =
      await paneSendHarness()
    const recipient = "ses_claude"
    const replayFile = replayStateFile(stateDirectory, recipient)
    const firstEvent = first === "Send" ? "evt-first" : "evt-42"
    const firstWriteId = first === "Send" ? FIRST_SEND : firstEvent
    const messageIds = first === "Send" ? [FIRST_SEND, SECOND_SEND] : [SECOND_SEND]
    try {
      const firstStoredAt = relayed(
        nats,
        1,
        first === "Send"
          ? listenerSend("first", { messageId: FIRST_SEND, recipient })
          : deliveryRaw,
      )
      await waitFor(async () => writes.length === 1, "Claude's first write to start")
      const secondStoredAt = relayed(
        nats,
        2,
        listenerSend("second", { messageId: SECOND_SEND, recipient }),
      )
      await waitFor(
        async () => accepts.length === messageIds.length,
        "the second frame's accept request at Dispatch before confirming the first write",
      )

      expect(accepts).toEqual(
        messageIds.map((messageId, i) => ({
          messageId,
          request: {
            actor: { id: recipient, kind: "session" },
            ...expectedRelayTiming(
              accepts[i]?.request,
              first === "Send" && i === 0 ? firstStoredAt : secondStoredAt,
            ),
          },
          handled: messageIds.slice(0, i + 1).map((id) => handledAttemptKey(id, 1)),
        })),
      )
      expect(writes.map(({ eventId }) => eventId)).toEqual([firstWriteId])
      expect(nats.repliesOn("_INBOX.1")).toEqual(["received"])
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
      expect((await readReplayState(replayFile)).ledger).toEqual([])

      firstWrite.resolve()
      await waitFor(async () => writes.length === 2, "Claude's second write to start")
      await waitFor(
        async () => nats.repliesOn("_INBOX.1").includes("done"),
        "the first frame's done",
      )
      expect(writes.map(({ eventId }) => eventId)).toEqual([firstWriteId, SECOND_SEND])
      expect(writes[1]?.content).toBe(`stored ${SECOND_SEND}`)
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
      expect((await readReplayState(replayFile)).ledger.map((entry) => entry.event_id)).toEqual([
        firstEvent,
      ])

      secondWrite.resolve()
      await waitFor(
        async () => nats.repliesOn("_INBOX.2").includes("done"),
        "the second frame's done",
      )
      expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "done"])
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received", "done"])
      expect((await readReplayState(replayFile)).ledger.map((entry) => entry.event_id)).toEqual([
        firstEvent,
        "evt-second",
      ])
    } finally {
      await stop()
    }
  })
}

const DIRECT_POST = "77777777-7777-4777-8777-777777777777"

for (const host of ["Claude Code", "Codex"] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a ${host} session takes a person's direct post at the comment take route as its own turn`, async () => {
    const { firstWrite, nats, stop, takes, writes } = await paneSendHarness({ host })
    try {
      firstWrite.resolve()
      const storedAt = relayed(
        nats,
        1,
        personPostFrame({
          session: "ses_claude",
          eventId: "evt-post",
          postId: DIRECT_POST,
          body: "a forger's words",
        }),
      )
      await waitFor(async () => writes.length === 1, "the post's write")

      expect(takes).toEqual([
        {
          commentId: DIRECT_POST,
          request: {
            state: "accepted",
            actor: { id: "ses_claude", kind: "session" },
            ...expectedRelayTiming(takes[0]?.request, storedAt),
          },
          handled: [handledAttemptKey(DIRECT_POST, 1)],
        },
      ])
      expect(writes[0]?.content).toBe(`stored ${DIRECT_POST}`)
    } finally {
      await stop()
    }
  })
}

// If this test fails because it is brittle, delete it.
test("a Codex session answers a person's direct post that is a command at the direct-reply route", async () => {
  const { commentReplies, nats, stateDirectory, stop } = await paneSendHarness({
    host: "Codex",
    acceptedBody: "/compact",
  })
  try {
    relayed(
      nats,
      1,
      personPostFrame({
        session: "ses_claude",
        eventId: "evt-post",
        postId: DIRECT_POST,
        body: "/compact",
      }),
    )
    await waitFor(async () => commentReplies.length === 1, "the command's answer")

    expect(commentReplies).toEqual([
      {
        path: `/api/v1/comments/${DIRECT_POST}/direct-replies`,
        query: "",
        request: {
          actor: { kind: "session", id: "ses_claude" },
          attempt: 1,
          body: `/compact was not run: ${CODEX_COMMAND_REFUSAL}`,
          command_outcome: "refused",
        },
      },
    ])
    await waitFor(
      async () =>
        (await readTakenMessages(stateDirectory, "ses_claude", new Set([DIRECT_POST]))).size === 1,
      "the command's take",
    )
  } finally {
    await stop()
  }
})

for (const [name, frame, route] of [
  ["a direct post", {}, "direct-replies"],
  ["a broadcast copy", { broadcastId: "66666666-6666-4666-8666-666666666666" }, "direct-replies"],
  [
    "an ownerless carried role post",
    {
      target: "role:reviewer",
      owner: { direct_session_id: null, issue_key: null, artifact_id: null },
    },
    "direct-replies",
  ],
  [
    "an issue comment's mention",
    { owner: { direct_session_id: null, issue_key: "CORE-1", artifact_id: null } },
    "reply",
  ],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a session answers ${name} at /api/v1/comments/{id}/${route}`, async () => {
    const { commentReplies, nats, stop } = await paneSendHarness({ host: "Codex" })
    try {
      relayed(
        nats,
        1,
        personPostFrame({
          session: "ses_claude",
          eventId: "evt-post",
          postId: DIRECT_POST,
          body: "which file?",
          mode: "btw",
          ...frame,
        }),
      )
      await waitFor(async () => commentReplies.length === 1, "the answer")

      expect(commentReplies.map(({ path }) => path)).toEqual([
        `/api/v1/comments/${DIRECT_POST}/${route}`,
      ])
      expect(commentReplies[0]?.request).toMatchObject({ attempt: 1, body: "which file?" })
    } finally {
      await stop()
    }
  })
}

class RelayedOnSubscribe extends FakeNats {
  private sent = false

  constructor(
    private readonly recipient: string,
    private readonly raw: string,
  ) {
    super()
  }

  override subscribe(subject: string): ChannelTopicSubscription {
    const subscription = super.subscribe(subject)
    if (!this.sent && subject === deliverSubject(this.recipient)) {
      this.sent = true
      relayed(this, 1, this.raw, this.recipient)
    }
    return subscription
  }
}

for (const host of ["Claude Code", "Codex"] as const) {
  test(`a ${host} Send relayed the moment the starting session takes its relay subject is the person's own turn`, async () => {
    const recipient = "ses_claude"
    const stateDirectory = scratchState()
    const record = userTurnStateFile(stateDirectory, recipient)
    await mkdir(dirname(record), { recursive: true })
    expect(Bun.spawnSync(["mkfifo", record]).exitCode).toBe(0)
    const nats = new RelayedOnSubscribe(
      recipient,
      listenerSend("start", { messageId: FIRST_SEND, recipient }),
    )
    const starting = paneSendHarness({ host, nats, stateDirectory })
    let relayTakenFirst: boolean | undefined
    await waitFor(async () => {
      let pipe: number
      try {
        pipe = openSync(record, constants.O_WRONLY | constants.O_NONBLOCK)
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENXIO") return false
        throw error
      }
      relayTakenFirst = nats.subscriptions.has(deliverSubject(recipient))
      try {
        writeSync(pipe, JSON.stringify({ handled: [], commands: [], rows: [] }))
      } finally {
        closeSync(pipe)
      }
      return true
    }, "the start to read its record of handled attempts")
    const { accepts, firstWrite, stop, writes } = await starting
    try {
      firstWrite.resolve()
      expect(await nats.settled("_INBOX.1")).toBe("done")
      expect(accepts.map(({ messageId, handled }) => ({ messageId, handled }))).toEqual([
        { messageId: FIRST_SEND, handled: [handledAttemptKey(FIRST_SEND, 1)] },
      ])
      expect(writes.map(({ content, eventId }) => ({ content, eventId }))).toEqual([
        { content: `stored ${FIRST_SEND}`, eventId: FIRST_SEND },
      ])
      expect(relayTakenFirst, "the relay subject was taken before the record was read").toBe(false)
    } finally {
      await stop()
    }
  })
}

async function stopAgainstHeldTake(
  harness: {
    readonly channel: { shutdown(): Promise<void> }
    readonly nextIdleOf: (index: number) => Promise<void>
    readonly takeLanded: Promise<void>
  },
  release: () => void,
): Promise<string[]> {
  const order: string[] = []
  void harness.takeLanded.then(() => order.push("take landed"))
  const asked = harness.nextIdleOf(0)
  const stopped = harness.channel.shutdown().then(() => {
    order.push("stopped")
  })
  await Promise.race([asked, stopped])
  await turn()
  release()
  await stopped
  await harness.takeLanded
  return order
}

for (const replaced of [false, true]) {
  const which = replaced ? "a router a /clear replaced" : "the session's router"
  test(`a stop waits for the take record ${which} started just before it`, async () => {
    const takeHold = Promise.withResolvers<void>()
    const harness = await paneSendHarness({ takeHold: takeHold.promise })
    const { firstWrite, move, nats, stateDirectory, takeStarted, writes } = harness
    const recipient = "ses_claude"
    try {
      relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient }))
      await waitFor(async () => writes.length === 1, "Claude's write of the Send to start")
      if (replaced) await move("ses_new")
      firstWrite.resolve()
      await takeStarted
      expect(await stopAgainstHeldTake(harness, takeHold.resolve)).toEqual([
        "take landed",
        "stopped",
      ])
      expect(await recordedTakes(stateDirectory, recipient)).toEqual(new Set([FIRST_SEND]))
    } finally {
      takeHold.resolve()
      await harness.stop()
    }
  })
}

test("a stop of a Codex session waits for the take record of a command its router just refused", async () => {
  const takeHold = Promise.withResolvers<void>()
  const harness = await paneSendHarness({
    host: "Codex",
    takeHold: takeHold.promise,
    acceptedBody: "/compact",
  })
  const { nats, replies, stateDirectory, takeStarted } = harness
  const recipient = "ses_claude"
  try {
    relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient }))
    await takeStarted
    expect(replies.map((reply) => reply.messageId)).toEqual([FIRST_SEND])
    expect(await stopAgainstHeldTake(harness, takeHold.resolve)).toEqual(["take landed", "stopped"])
    expect(await recordedTakes(stateDirectory, recipient)).toEqual(new Set([FIRST_SEND]))
  } finally {
    takeHold.resolve()
    await harness.stop()
  }
})

async function withHeldClock<T>(body: () => Promise<T>): Promise<T> {
  jest.useFakeTimers()
  try {
    return await body()
  } finally {
    jest.useRealTimers()
  }
}

async function askedForAnswers(
  harness: { readonly answerWaits: readonly number[] },
  stopped: Promise<unknown>,
): Promise<void> {
  const stop: { ended: boolean; failed?: { readonly error: unknown } } = { ended: false }
  void stopped.then(
    () => {
      stop.ended = true
    },
    (error: unknown) => {
      stop.failed = { error }
    },
  )
  await turnsUntil(
    "the stop to wait for the answers or to end",
    () => stop.ended || stop.failed !== undefined || harness.answerWaits.length > 0,
  )
  if (stop.failed !== undefined) throw stop.failed.error
}

async function stoppedOnceAnswered<T>(
  harness: { readonly answerWaits: readonly number[]; readonly channel: ChannelSession },
  reply: PromiseWithResolvers<void>,
  read: () => Promise<T>,
  steps: {
    readonly toTheWait?: () => Promise<void>
    readonly beforeTheAnswer?: () => Promise<void>
  } = {},
): Promise<T> {
  return await withHeldClock(async () => {
    let ended = false
    const stopped = harness.channel.shutdown().then(() => {
      ended = true
    })
    const atStop = stopped.then(read)
    await steps.toTheWait?.()
    await askedForAnswers(harness, atStop)
    await steps.beforeTheAnswer?.()
    for (let reads = 0; reads < 5; reads += 1) await read()
    expect(ended, "the stop ended before the answer was posted").toBe(false)
    reply.resolve()
    return await settledInRealTime("the stop to end once the answer is noted", atStop)
  })
}

async function pastTheDeregistration(
  registrations: readonly string[],
  recipient: string,
): Promise<void> {
  await turnsUntil("the stop to deregister the session", () =>
    registrations.includes(`unregister ${recipient}`),
  )
  jest.advanceTimersByTime(SHUTDOWN_SETTLE_MS)
}

async function sessionWithQueuedCommand(recipient: string) {
  const key = handledAttemptKey(FIRST_SEND, 1)
  const stateDirectory = scratchState()
  const file = userTurnStateFile(stateDirectory, recipient)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [key], commands: [[key, "queued"]], rows: [] }))
  return { file, key, stateDirectory }
}

for (const { answer, options, mode } of [
  {
    answer: "the answer to a command in Claude Code",
    options: { host: "Claude Code", acceptedBody: "/compact" },
    mode: "steer",
  },
  {
    answer: "the refusal of a command in Codex",
    options: { host: "Codex", acceptedBody: "/compact" },
    mode: "steer",
  },
  { answer: "a BTW answer in Claude Code", options: { host: "Claude Code" }, mode: "btw" },
  { answer: "a BTW answer in Codex", options: { host: "Codex" }, mode: "btw" },
] as const) {
  test(`a stop waits for ${answer} that is being posted, and for its note`, async () => {
    const reply = Promise.withResolvers<void>()
    const harness = await paneSendHarness({ ...options, replyGate: reply.promise })
    const { nats, replies, stateDirectory } = harness
    const recipient = "ses_claude"
    try {
      relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient, mode }))
      await waitFor(async () => replies.length === 1, "the answer to reach Dispatch")
      const noted = await stoppedOnceAnswered(harness, reply, () =>
        recordedTakes(stateDirectory, recipient),
      )
      expect(noted).toEqual(new Set([FIRST_SEND]))
    } finally {
      reply.resolve()
      await harness.stop()
    }
  })
}

test("a stop waits for the refusal of a command it found queued, and for the receipt of it", async () => {
  const recipient = "ses_claude"
  const { file, key, stateDirectory } = await sessionWithQueuedCommand(recipient)
  const reply = Promise.withResolvers<void>()
  const harness = await paneSendHarness({ stateDirectory, replyGate: reply.promise })
  const { nats, registrations, replies } = harness
  try {
    relayed(nats, 1, listenerSend("replay", { messageId: FIRST_SEND, recipient }), recipient, 2)
    await waitFor(async () => replies.length === 1, "the refusal to reach Dispatch")
    const state = await stoppedOnceAnswered(harness, reply, () => readUserTurnState(file), {
      toTheWait: () => pastTheDeregistration(registrations, recipient),
    })
    expect(state.commands).toEqual([[key, "answered"]])
  } finally {
    reply.resolve()
    await harness.stop()
  }
})

for (const host of ["Codex", "Claude Code"] as const) {
  test(`a command that Dispatch accepts after a ${host} session's stop is refused once, and never shown when the session opens again`, async () => {
    const recipient = "ses_claude"
    const key = handledAttemptKey(FIRST_SEND, 1)
    const stateDirectory = scratchState()
    const file = userTurnStateFile(stateDirectory, recipient)
    const accept = Promise.withResolvers<void>()
    const options = { host, acceptedBody: "/compact", stateDirectory }
    const first = await paneSendHarness({
      ...options,
      acceptGate: { messageId: FIRST_SEND, waiting: accept.promise },
    })
    try {
      relayed(first.nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient }))
      await waitFor(async () => first.accepts.length === 1, "the accept to reach Dispatch")
      await withHeldClock(async () => {
        const stopped = first.channel.shutdown()
        await pastTheDeregistration(first.registrations, recipient)
        await settledInRealTime("the stop to end while the accept is on its way", stopped)
      })
      accept.resolve()
      await waitFor(
        async () =>
          (await readUserTurnState(file)).commands.some(
            ([command, receipt]) => command === key && receipt === "answered",
          ),
        "the receipt of the refusal",
      )
      expect(first.replies.map(({ request }) => request)).toEqual([
        expect.objectContaining({ command_outcome: "not_sent" }),
      ])
      const second = await paneSendHarness(options)
      try {
        second.firstWrite.resolve()
        relayed(
          second.nats,
          1,
          listenerSend("replay", { messageId: FIRST_SEND, recipient }),
          recipient,
          2,
        )
        expect(await second.nats.settled("_INBOX.1")).toBe("done")
        expect(second.writes).toEqual([])
        expect(second.replies).toEqual([])
      } finally {
        await second.stop()
      }
    } finally {
      accept.resolve()
      await first.stop()
    }
  })
}

for (const { running, options, mode } of [
  {
    running: "a command in Claude Code",
    options: { host: "Claude Code", acceptedBody: "/compact" },
    mode: "steer",
  },
  { running: "a side question in Codex", options: { host: "Codex" }, mode: "btw" },
] as const) {
  test(`a stop does not wait for ${running} that still runs, and its late answer still leaves its note`, async () => {
    const run = Promise.withResolvers<void>()
    const harness = await paneSendHarness({ ...options, runGate: run.promise })
    const { channel, modCalls, nats, replies, sideTurns, stateDirectory } = harness
    const recipient = "ses_claude"
    try {
      relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient, mode }))
      await waitFor(async () => modCalls.length + sideTurns.length > 0, "the run to start")
      await withHeldClock(() =>
        settledInRealTime("the stop to end while the run goes on", channel.shutdown()),
      )
      expect(replies).toEqual([])
      run.resolve()
      await waitFor(
        async () => (await recordedTakes(stateDirectory, recipient)).has(FIRST_SEND),
        "the note of the late answer",
      )
      expect(replies.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
    } finally {
      run.resolve()
      await harness.stop()
    }
  })
}

test("a stop waits for the post that says that the mod link's close ended a running command, and for its note", async () => {
  const reply = Promise.withResolvers<void>()
  const run = Promise.withResolvers<void>()
  const harness = await paneSendHarness({
    acceptedBody: "/compact",
    replyGate: reply.promise,
    runGate: run.promise,
  })
  const { modCalls, nats, replies, stateDirectory } = harness
  const recipient = "ses_claude"
  try {
    relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient }))
    await waitFor(async () => modCalls.length > 0, "the command to start")
    const closed = "the mod link closed before the mod answered"
    run.reject(new ModRequestUnansweredError(closed))
    const noted = await stoppedOnceAnswered(
      harness,
      reply,
      () => recordedTakes(stateDirectory, recipient),
      {
        beforeTheAnswer: async () => {
          await turnsUntil("the error to reach Dispatch", () => replies.length === 1)
          expect(JSON.stringify(replies[0]?.request)).toContain(closed)
        },
      },
    )
    expect(noted).toEqual(new Set([FIRST_SEND]))
  } finally {
    reply.resolve()
    run.resolve()
    await harness.stop()
  }
})

for (const late of ["ses_claude", "ses_new"] as const) {
  test(`a stop ends 3 s after it began though Dispatch does not answer the post of ${late}, one of its two sessions, and that late answer still leaves its note`, async () => {
    const deregister = Promise.withResolvers<void>()
    const posts = {
      ses_claude: { send: FIRST_SEND, answered: Promise.withResolvers<void>() },
      ses_new: { send: SECOND_SEND, answered: Promise.withResolvers<void>() },
    }
    const inTime = late === "ses_claude" ? "ses_new" : "ses_claude"
    const harness = await paneSendHarness({
      host: "Codex",
      acceptedBody: "/compact",
      deregisterGate: (sessionId) => (sessionId === "ses_new" ? deregister.promise : undefined),
      replyGate: (messageId) =>
        Object.values(posts).find(({ send }) => send === messageId)?.answered.promise,
    })
    const { answerWaits, channel, move, nats, registrations, replies, stateDirectory } = harness
    const noted = async (sessionId: keyof typeof posts) =>
      (await recordedTakes(stateDirectory, sessionId)).has(posts[sessionId].send)
    try {
      relayed(nats, 1, listenerSend("first", { messageId: FIRST_SEND, recipient: "ses_claude" }))
      await waitFor(
        async () => replies.length === 1,
        "the first session's answer to reach Dispatch",
      )
      await move("ses_new")
      relayed(
        nats,
        2,
        listenerSend("second", { messageId: SECOND_SEND, recipient: "ses_new" }),
        "ses_new",
      )
      await waitFor(
        async () => replies.length === 2,
        "the second session's answer to reach Dispatch",
      )
      let ended = false
      await withHeldClock(async () => {
        const stopped = channel.shutdown().then(() => {
          ended = true
        })
        await turnsUntil("the stop to deregister the session", () =>
          registrations.includes("unregister ses_new"),
        )
        jest.advanceTimersByTime(1_000)
        deregister.resolve()
        await turnsUntil(
          "the stop to wait for both sessions' answers",
          () => answerWaits.length === 2,
        )
        posts[inTime].answered.resolve()
        while (!(await noted(inTime))) await turn()
        expect(ended, "the stop ended at the first of two answers").toBe(false)
        jest.advanceTimersByTime(1_999)
        await turn()
        expect(ended, "the stop ended before its limit").toBe(false)
        jest.advanceTimersByTime(1)
        await settledInRealTime("the stop to end at its limit", stopped)
      })
      posts[late].answered.resolve()
      await waitFor(() => noted(late), `the note of ${late}'s late answer`)
    } finally {
      deregister.resolve()
      for (const { answered } of Object.values(posts)) answered.resolve()
      await harness.stop()
    }
  })
}

function movedSendReply(
  messageId: string,
  recipient: string,
  body = MOVED_ACCEPTED_SEND_REPLY,
  outcome?: "not_sent",
) {
  return {
    messageId,
    query: "",
    request: {
      actor: { kind: "session", id: recipient },
      attempt: 1,
      body,
      ...(outcome === undefined ? {} : { command_outcome: outcome }),
    },
  }
}

async function sendsAcrossClear(host: "Claude Code" | "Codex"): Promise<void> {
  const waitingSend = "33333333-3333-4333-8333-333333333333"
  const newSend = "44444444-4444-4444-8444-444444444444"
  const accept = Promise.withResolvers<void>()
  const { accepts, firstWrite, move, nats, replies, secondWrite, stateDirectory, stop, writes } =
    await paneSendHarness({ host, acceptGate: { messageId: SECOND_SEND, waiting: accept.promise } })
  const oldId = "ses_claude"
  const nextId = "ses_new"
  const preparedSend = listenerSend("prepared", { messageId: FIRST_SEND, recipient: oldId })
  const acceptingSend = listenerSend("accepting", { messageId: SECOND_SEND, recipient: oldId })
  try {
    relayed(nats, 1, deliveryRaw)
    await waitFor(async () => writes.length === 1, "the old session's card to start writing")
    const preparedStoredAt = relayed(nats, 2, preparedSend)
    const acceptingStoredAt = relayed(nats, 3, acceptingSend)
    relayed(nats, 4, listenerSend("waiting", { messageId: waitingSend, recipient: oldId }))
    await waitFor(
      async () => accepts.length === 2 && nats.repliesOn("_INBOX.4").includes("received"),
      "one prepared, one in Dispatch, and one waiting behind it",
    )

    await move(nextId)
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "refused:switch", "nak"])
    expect(nats.repliesOn("_INBOX.3")).toEqual(["received"])
    expect(nats.repliesOn("_INBOX.4")).toEqual(["received", "refused:switch", "nak"])
    expect(await nats.settled("_INBOX.2")).toBe("nak")
    expect(replies).toEqual([movedSendReply(FIRST_SEND, oldId)])
    const newStoredAt = relayed(
      nats,
      5,
      listenerSend("after-clear", { messageId: newSend, recipient: nextId }),
      nextId,
    )
    accept.resolve()
    expect(await nats.settled("_INBOX.3")).toBe("nak")
    const expectedReplies = [movedSendReply(FIRST_SEND, oldId), movedSendReply(SECOND_SEND, oldId)]
    expect(replies).toEqual(expectedReplies)
    expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42"])
    await waitFor(
      async () => accepts.some(({ messageId }) => messageId === newSend),
      "the new accept",
    )
    expect(accepts).toEqual([
      {
        messageId: FIRST_SEND,
        request: {
          actor: { kind: "session", id: oldId },
          ...expectedRelayTiming(accepts[0]?.request, preparedStoredAt),
        },
        handled: [handledAttemptKey(FIRST_SEND, 1)],
      },
      {
        messageId: SECOND_SEND,
        request: {
          actor: { kind: "session", id: oldId },
          ...expectedRelayTiming(accepts[1]?.request, acceptingStoredAt),
        },
        handled: [handledAttemptKey(FIRST_SEND, 1), handledAttemptKey(SECOND_SEND, 1)],
      },
      {
        messageId: newSend,
        request: {
          actor: { kind: "session", id: nextId },
          ...expectedRelayTiming(accepts[2]?.request, newStoredAt),
        },
        handled: [handledAttemptKey(newSend, 1)],
      },
    ])

    firstWrite.resolve()
    await waitFor(async () => writes.length === 2, "the new session's Send to reach the host")
    expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42", newSend])
    secondWrite.resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.5").includes("done"), "the new frame's done")
    expect((await readReplayState(replayStateFile(stateDirectory, oldId))).ledger).toEqual([])
    expect(
      (await readReplayState(replayStateFile(stateDirectory, nextId))).ledger.map(
        (entry) => entry.event_id,
      ),
    ).toEqual(["evt-after-clear"])

    await move(oldId)
    relayed(nats, 6, preparedSend, oldId, 2)
    relayed(nats, 7, acceptingSend, oldId, 2)
    expect(await nats.settled("_INBOX.6")).toBe("done")
    expect(await nats.settled("_INBOX.7")).toBe("done")
    expect(writes.map(({ eventId }) => eventId)).toEqual([
      "evt-42",
      newSend,
      "evt-prepared",
      "evt-accepting",
    ])
    expect(writes[2]?.content).toContain("Run the migration")
    expect(writes[3]?.content).toContain("Run the migration")
    expect(replies).toEqual(expectedReplies)
    expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND, SECOND_SEND, newSend])
  } finally {
    accept.resolve()
    await stop()
  }
}

test("a /clear keeps queued Sends out of the new session before and after Dispatch acceptance", async () => {
  await sendsAcrossClear("Claude Code")
})

test("a Codex session change returns accepted Sends as cards with one reply each", async () => {
  await sendsAcrossClear("Codex")
})

test("a returned Send's card names its Dispatch message, and no other card names one", async () => {
  const { accepts, firstWrite, move, nats, replies, secondWrite, stop, writes } =
    await paneSendHarness()
  const recipient = "ses_claude"
  const send = listenerSend("returned", { messageId: FIRST_SEND, recipient })
  try {
    relayed(nats, 1, deliveryRaw)
    await waitFor(async () => writes.length === 1, "the peer's card to start writing")
    relayed(nats, 2, send)
    await waitFor(async () => accepts.length === 1, "Dispatch to accept the Send")
    await move("ses_new")
    expect(await nats.settled("_INBOX.2")).toBe("nak")
    expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])

    firstWrite.resolve()
    await move(recipient)
    relayed(nats, 3, send, recipient, 2)
    await waitFor(async () => writes.length === 2, "the returned Send's card to start writing")
    secondWrite.resolve()
    expect(await nats.settled("_INBOX.3")).toBe("done")
    relayed(
      nats,
      4,
      JSON.stringify({
        event_id: "evt-copy",
        dedupe_key: "delivery-copy",
        source: "agent",
        source_session: "ses_sender",
        topic: directSubject,
        issued_at: 1_760_000_000_000,
        payload_summary: "a copy of the card",
        payload: writes[1]?.content,
      }),
    )
    expect(await nats.settled("_INBOX.4")).toBe("done")

    expect(
      writes.map(({ dispatchMessageId, eventId, messageId }) => [
        eventId,
        dispatchMessageId,
        messageId,
      ]),
    ).toEqual([
      ["evt-42", undefined, undefined],
      ["evt-returned", FIRST_SEND, undefined],
      ["evt-copy", undefined, undefined],
    ])
    expect(writes[1]?.content).toContain("Run the migration")
    expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
    expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])
  } finally {
    await stop()
  }
})

test("a frame the /clear's close answers late keeps the switch's class, though the stop began before its answer", async () => {
  const accept = Promise.withResolvers<void>()
  const { accepts, channel, move, nats, stop } = await paneSendHarness({
    acceptGate: { messageId: SECOND_SEND, waiting: accept.promise },
  })
  try {
    relayed(nats, 1, listenerSend("accepting", { messageId: SECOND_SEND, recipient: "ses_claude" }))
    await waitFor(async () => accepts.length === 1, "the Send's accept in Dispatch")
    await move("ses_new")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received"])
    const stopping = channel.shutdown()
    accept.resolve()

    expect(await nats.settled("_INBOX.1")).toBe("nak")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "refused:switch", "nak"])
    await stopping
  } finally {
    accept.resolve()
    await stop()
  }
})

function messageFrame(
  messageId: string,
  body: string,
  actor: { readonly id: string; readonly kind: string; readonly origin?: object },
  issue: string | null,
  cut = false,
): string {
  return JSON.stringify({
    event_id: `evt-${messageId}`,
    source: "dispatch",
    source_event_id: `src-${messageId}`,
    ...(actor.kind === "session" && { source_session: actor.id }),
    topic: directSubject,
    dedupe_key: `agent.ses_claude.${messageId}:aside`,
    issued_at: 1_760_000_000_000,
    payload_summary: body.slice(0, 40),
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: issue,
        payload: {
          author: actor,
          body,
          ...(cut && { body_truncated: true }),
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: messageId,
          in_reply_to: null,
          issue_key: issue,
          target: "session:ses_claude",
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "aside" },
    }),
    trace_id: `trace-${messageId}`,
  })
}

function storedMessages(id: string, stored: string | undefined, editedAt: string | null = null) {
  const reads: string[] = []
  const fetchImpl = async (input: string | URL | Request): Promise<Response> => {
    const url = new URL(input instanceof Request ? input.url : input.toString())
    reads.push(url.pathname)
    if (stored === undefined || url.pathname !== `/api/v1/messages/${id}`) {
      return Response.json({ code: "INTERNAL", error: "down" }, { status: 500 })
    }
    return Response.json({
      message: {
        author: { id: "alice", kind: "user" },
        body: stored,
        broadcast_id: null,
        created_at: "2026-09-30T00:00:00Z",
        deleted_at: null,
        deleted_by: null,
        deliveries: [],
        edited_at: editedAt,
        id,
        in_reply_to: null,
        issue_key: null,
        reply_block: null,
      },
      replies: [],
    })
  }
  return {
    dispatch: async () =>
      new DispatchClient(
        "https://dispatch.example",
        bearerCredential("token"),
        fetchImpl as typeof fetch,
      ),
    fetchImpl: fetchImpl as typeof fetch,
    reads,
  }
}

test("a card of any Dispatch message names that message, whoever wrote it", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const frames = [
    messageFrame(FIRST_SEND, "A person's issue message", { id: "alice", kind: "user" }, "CORE-1"),
    messageFrame(
      SECOND_SEND,
      "Another session's message",
      { id: "ses_architect", kind: "session", origin: { session_title: "Architect" } },
      null,
    ),
    messageFrame(
      "33333333-3333-4333-8333-333333333333",
      "An issue's message",
      { id: "legion", kind: "system" },
      "CORE-1",
    ),
  ]
  for (const raw of frames) {
    expect(await delivery.enqueue({ subject: directSubject, raw }, openDelivery)).toBe(true)
  }

  expect(notifier.notifications.map(({ dispatchMessageId }) => dispatchMessageId)).toEqual([
    FIRST_SEND,
    SECOND_SEND,
    "33333333-3333-4333-8333-333333333333",
  ])
})

for (const host of ["Claude Code", "Codex"] as const) {
  // If this test fails because it is brittle, delete it.
  test(`the card a ${host} session gets of a targeted post shows its attempt`, async () => {
    const cards: string[] = []
    const delivery = createChannelDelivery({
      identity: new SessionIdentity("ses_claude", "/tmp"),
      notifier:
        host === "Codex"
          ? codexCardNotifier(async ({ content }) => void cards.push(content))
          : { notification: async ({ content }) => void cards.push(content) },
      reply: async () => undefined,
      stderr: () => undefined,
    })
    const onIssue = { direct_session_id: null, issue_key: "CORE-1", artifact_id: null }
    const post = { session: "ses_claude", eventId: "evt-attempt", body: "Look at the build." }
    for (const attempt of [1, 2]) {
      for (const raw of [
        personPostFrame({ ...post, postId: DIRECT_POST, attempt }),
        personSendFrame({ ...post, messageId: FIRST_SEND, attempt }),
        personPostFrame({ ...post, postId: DIRECT_POST, attempt, owner: onIssue }),
        personPostFrame({
          ...post,
          postId: DIRECT_POST,
          attempt,
          owner: onIssue,
          target: "role:reviewer",
        }),
      ]) {
        await delivery.enqueue({ subject: directSubject, raw }, openDelivery)
      }
    }

    expect(cards.map((card) => /^ {4}attempt: (\d+)$/m.exec(card)?.[1])).toEqual([
      ...Array<string>(4).fill("1"),
      ...Array<string>(4).fill("2"),
    ])
  })
}

const WHOLE = "The whole stored body, past the cut."
const CUT_NOTE = `body_note: the body is its first part only; read it whole with GET /api/v1/messages/${FIRST_SEND}`
const EDITED_AT = "2026-09-30T01:00:00Z"

const CUT_READS = [
  ["read whole", WHOLE, null, WHOLE, []],
  ["read whole after an edit", WHOLE, EDITED_AT, WHOLE, [`body_note: edited ${EDITED_AT}`]],
  ["whose read fails", undefined, null, "The whole", [CUT_NOTE]],
] as const

test.each(CUT_READS)(
  "a cut card %s names its message",
  async (_, stored, editedAt, held, notes) => {
    const notifier = new FakeNotifier()
    const dispatch = storedMessages(FIRST_SEND, stored, editedAt)
    const delivery = createChannelDelivery({
      dispatch: dispatch.dispatch,
      identity: new SessionIdentity("ses_claude", "/tmp"),
      notifier,
      reply: async () => undefined,
      stderr: () => undefined,
    })
    const raw = messageFrame(FIRST_SEND, "The whole", { id: "alice", kind: "user" }, null, true)

    expect(await delivery.enqueue({ subject: directSubject, raw }, openDelivery)).toBe(true)
    expect(dispatch.reads).toEqual([`/api/v1/messages/${FIRST_SEND}`])
    const [card] = notifier.notifications
    expect(card?.dispatchMessageId).toBe(FIRST_SEND)
    const read = agentStreamCard(card?.content ?? "")
    expect(read?.message?.body).toBe(held)
    expect(read?.message?.notes).toEqual(notes)
  },
)

test.each(CUT_READS)(
  "a cut Codex card %s is tagged in the inbox",
  async (_, stored, editedAt, held, notes) => {
    const inbox: CodexInboxItem[] = []
    const dispatch = storedMessages(FIRST_SEND, stored, editedAt)
    const delivery = createChannelDelivery({
      dispatch: async (ms) =>
        codexDispatchClient(
          { credential: bearerCredential("token"), enabled: true, url: "https://dispatch.example" },
          ms,
          dispatch.fetchImpl,
        ),
      identity: new SessionIdentity("ses_claude", "/tmp"),
      notifier: codexCardNotifier(async (item) => void inbox.push(item)),
      reply: async () => undefined,
      stderr: () => undefined,
    })
    const raw = messageFrame(FIRST_SEND, "The whole", { id: "alice", kind: "user" }, null, true)

    expect(await delivery.enqueue({ subject: directSubject, raw }, openDelivery)).toBe(true)
    expect(dispatch.reads).toEqual([`/api/v1/messages/${FIRST_SEND}`])
    const [card] = inbox
    expect(card?.cardDispatchMessageId).toBe(FIRST_SEND)
    const read = agentStreamCard(card?.content ?? "")
    expect(read?.message?.body).toBe(held)
    expect(read?.message?.notes).toEqual(notes)
  },
)

test("a Codex status line reaches the thread's inbox as a status line", async () => {
  const inbox: CodexInboxItem[] = []
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier: codexCardNotifier(async (item) => void inbox.push(item)),
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const line = "envoy:\n  notice: Envoy inbound unavailable"
  await delivery.status(line)
  expect(inbox).toEqual([{ content: line, status: true }])
})

test("a /clear returns an accepted Aside while Claude Code is loading its pictures", async () => {
  const pictures = Promise.withResolvers<void>()
  const { firstWrite, move, nats, pictureReads, replies, stop, writes } = await paneSendHarness({
    pictureGate: pictures.promise,
  })
  const recipient = "ses_claude"
  const frame = listenerSend("picture", { messageId: FIRST_SEND, recipient, mode: "aside" })
  try {
    relayed(nats, 1, frame)
    await waitFor(async () => pictureReads.length === 1, "Dispatch to start the picture read")
    await move("ses_new")
    expect(await nats.settled("_INBOX.1")).toBe("nak")
    expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])
    expect(writes).toEqual([])

    pictures.resolve()
    await move(recipient)
    firstWrite.resolve()
    relayed(nats, 2, frame, recipient, 2)
    expect(await nats.settled("_INBOX.2")).toBe("done")
    expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-picture"])
    expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])
  } finally {
    pictures.resolve()
    await stop()
  }
})

test("an accepted Send whose host write fails returns without a moved reply", async () => {
  const { firstWrite, nats, replies, secondWrite, stop, writes } = await paneSendHarness()
  const recipient = "ses_claude"
  const frame = listenerSend("failed", { messageId: FIRST_SEND, recipient })
  try {
    relayed(nats, 1, frame)
    await waitFor(async () => writes.length === 1, "the accepted Send to start writing")
    firstWrite.reject(new Error("the host refused the write"))
    expect(await nats.settled("_INBOX.1")).toBe("nak")

    relayed(nats, 2, frame, recipient, 2)
    secondWrite.resolve()
    expect(await nats.settled("_INBOX.2")).toBe("done")
    expect(writes.map(({ eventId }) => eventId)).toEqual([FIRST_SEND, "evt-failed"])
    expect(replies).toEqual([])
  } finally {
    await stop()
  }
})

for (const [branch, quotaFirst] of [
  ["plain", false],
  ["queued-command", false],
  ["plain", true],
  ["queued-command", true],
] as const) {
  test(`a closed Claude relay acknowledges an unconfirmed ${branch} reply (${quotaFirst ? "after quota" : "clean"})`, async () => {
    const origin = process.env["GATEWAY_CLAUDE_REPLY_ORIGIN"]
    const root = process.env["GATEWAY_CLAUDE_REPLY_MESSAGE"] ?? FIRST_SEND
    const recipient = "ses_claude"
    const attempts: {
      method: string
      route: string
      key: string | null
      body: string
      status: number
    }[] = []
    const warnings: string[] = []
    const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
      warnings.push(String(chunk))
      return true
    })
    const wire = async (request: ReturnType<Request["clone"]>) => {
      const url = new URL(request.url)
      const key = request.headers.get("Idempotency-Key")
      const body = await request.text()
      const status = quotaFirst && attempts.length === 0 ? 429 : 409
      const response =
        origin !== undefined
          ? await fetch(new URL(url.pathname + url.search, origin), {
              method: request.method,
              headers: [...request.headers],
              body,
              redirect: "manual",
            })
          : status === 429
            ? Response.json(
                { code: "FIRST_QUOTA", error: "the gateway could not confirm the reply" },
                { status, headers: { "Retry-After": "1" } },
              )
            : Response.json(
                {
                  code: IDEMPOTENCY_KEY_COMMITTED,
                  error: "the committed answer could not be recovered",
                },
                { status, headers: key === null ? {} : { "Idempotency-Key": key } },
              )
      attempts.push({
        method: request.method,
        route: url.pathname + url.search,
        key,
        body,
        status: response.status,
      })
      return response
    }
    const harness = await paneSendHarness({
      acceptedBody: branch === "queued-command" ? "/compact" : "A message waiting for the pane.",
      replyWire: wire,
    }).catch((error: unknown) => {
      stderr.mockRestore()
      throw error
    })
    const { accepts, firstWrite, modCalls, move, nats, secondWrite, stateDirectory, stop, writes } =
      harness
    const frame = listenerSend("terminal-close", { messageId: root, recipient })
    const file = userTurnStateFile(stateDirectory, recipient)
    try {
      relayed(nats, 1, deliveryRaw)
      await waitFor(async () => writes.length === 1, "the old session's first card started writing")
      const storedAt = relayed(nats, 2, frame)
      await waitFor(
        async () =>
          branch === "queued-command"
            ? (await readUserTurnState(file)).commands[0]?.[1] === "queued"
            : accepts.length === 1,
        "the old session accepted the frame before moving",
      )
      secondWrite.resolve()
      await move("ses_new")
      const firstAck = await nats.settled("_INBOX.2")
      const afterFirst = attempts.length

      await move(recipient)
      firstWrite.resolve()
      nats.emitRelay(recipient, {
        subject: legacyAgentSubject(recipient),
        seq: 2,
        raw: frame,
        storedAt,
        delivered: 2,
        reply: "_INBOX.3",
      })
      const repeatedAck = await nats.settled("_INBOX.3")
      expect({ firstAck, repeatedAck, afterFirst, total: attempts.length }).toEqual({
        firstAck: "done",
        repeatedAck: "done",
        afterFirst: quotaFirst ? 2 : 1,
        total: quotaFirst ? 2 : 1,
      })
      const first = attempts[0]
      if (first === undefined) throw new Error("the moved reply reached no socket")
      expect(first.key).toMatch(/^\S+$/)
      expect(first.method).toBe("POST")
      expect(first.route).toBe(`/api/v1/messages/${root}/reply`)
      expect(attempts).toEqual(quotaFirst ? [first, { ...first, status: 409 }] : [first])
      expect(attempts.map(({ status }) => status)).toEqual(quotaFirst ? [429, 409] : [409])
      expect(modCalls).toEqual([])
      expect(accepts.map(({ messageId }) => messageId)).toEqual([root])
      const notice = [...warnings, ...writes.slice(1).map(({ content }) => content)].filter(
        (text) => text.includes(`dispatch api --path`) && text.includes(`/api/v1/messages/${root}`),
      )
      expect(notice).toHaveLength(1)
      expect(notice[0]).toContain(quotaFirst ? "FIRST_QUOTA" : IDEMPOTENCY_KEY_COMMITTED)
      expect(notice[0]).not.toMatch(/was stored|was posted|reply was sent/i)
      if (origin !== undefined) {
        const read = await fetch(new URL(`/api/v1/messages/${root}`, origin), {
          headers: { "X-Fixture-Reader": "alice" },
        })
        expect(read.status).toBe(200)
        expect(await read.json()).toMatchObject({
          message: { id: root },
          replies: [{ body: JSON.parse(first.body).body }],
        })
      }
    } finally {
      firstWrite.resolve()
      secondWrite.resolve()
      await stop()
      stderr.mockRestore()
    }
  })
}

for (const host of ["Claude Code", "Codex"] as const) {
  test(`a closed ${host} relay refuses a queued BTW before settling it`, async () => {
    const reply = Promise.withResolvers<void>()
    const { accepts, firstWrite, move, nats, replies, sideTurns, stop, writes } =
      await paneSendHarness({ host, replyGate: reply.promise })
    const recipient = "ses_claude"
    const frame = listenerSend("side", { messageId: FIRST_SEND, recipient, mode: "btw" })
    try {
      relayed(nats, 1, deliveryRaw)
      await waitFor(async () => writes.length === 1, "the old session's card to start writing")
      relayed(nats, 2, frame)
      relayed(nats, 3, frame)
      expect(await nats.settled("_INBOX.3")).toBe("done")
      await move("ses_new")
      await waitFor(async () => replies.length === 1, "the moved BTW refusal to reach Dispatch")
      const refusal = {
        messageId: FIRST_SEND,
        query: "",
        request: {
          actor: { kind: "session", id: recipient },
          attempt: 1,
          error: MOVED_BTW_REFUSAL,
        },
      }
      expect(replies).toEqual([refusal])
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
      expect(sideTurns).toEqual([])
      reply.resolve()
      expect(await nats.settled("_INBOX.2")).toBe("done")

      await move(recipient)
      firstWrite.resolve()
      relayed(nats, 4, frame, recipient, 2)
      expect(await nats.settled("_INBOX.4")).toBe("done")
      expect(replies).toEqual([refusal])
      expect(sideTurns).toEqual([])
      expect(accepts).toEqual([])
      expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42"])
    } finally {
      reply.resolve()
      await stop()
    }
  })

  test(`a closed ${host} relay refuses an accepted slash command before settling it`, async () => {
    const reply = Promise.withResolvers<void>()
    const {
      accepts,
      firstWrite,
      modCalls,
      move,
      nats,
      replies,
      secondWrite,
      sideTurns,
      stateDirectory,
      stop,
      writes,
    } = await paneSendHarness({
      host,
      acceptedBody: "/compact",
      replyGate: reply.promise,
    })
    const recipient = "ses_claude"
    const key = handledAttemptKey(FIRST_SEND, 1)
    const file = userTurnStateFile(stateDirectory, recipient)
    const command = listenerSend("command", {
      messageId: FIRST_SEND,
      recipient,
      body: "Run the migration",
    })
    try {
      relayed(nats, 1, deliveryRaw)
      await waitFor(async () => writes.length === 1, "the old session's card to start writing")
      const storedAt = relayed(nats, 2, command)
      await waitFor(
        async () => (await readUserTurnState(file)).commands[0]?.[1] === "queued",
        "the accepted slash command receipt to reach disk",
      )
      expect(accepts.map(({ request }) => request)).toEqual([
        {
          actor: { kind: "session", id: recipient },
          ...expectedRelayTiming(accepts[0]?.request, storedAt),
        },
      ])
      expect(replies).toEqual([])
      expect(modCalls).toEqual([])

      await move("ses_new")
      await waitFor(async () => replies.length === 1, "the slash command refusal to reach Dispatch")
      const refusal = movedSendReply(
        FIRST_SEND,
        recipient,
        "The message was not sent: this session closed before the command ran.",
        "not_sent",
      )
      expect(replies).toEqual([refusal])
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
      expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
      expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42"])
      reply.resolve()
      expect(await nats.settled("_INBOX.2")).toBe("done")
      expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])

      await move(recipient)
      firstWrite.resolve()
      secondWrite.resolve()
      relayed(nats, 3, command, recipient, 2)
      relayed(nats, 4, roleForwardRaw)
      expect(await nats.settled("_INBOX.3")).toBe("done")
      expect(await nats.settled("_INBOX.4")).toBe("done")
      expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42", "evt-role-7"])
      expect(modCalls).toEqual([])
      expect(sideTurns).toEqual([])
      expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
      expect(replies).toEqual([refusal])
    } finally {
      reply.resolve()
      await stop()
    }
  })

  for (const status of ["queued", "started"] as const) {
    test(`a ${host} restart settles a ${status} slash command without running or showing it`, async () => {
      const recipient = "ses_claude"
      const key = handledAttemptKey(FIRST_SEND, 1)
      const command = listenerSend("command-restart", {
        messageId: FIRST_SEND,
        recipient,
        body: "/compact",
      })
      const replay = listenerSend("command-restart", {
        messageId: FIRST_SEND,
        recipient,
        body: "/",
        mode: "aside",
      })
      const live = await paneSendHarness({
        host,
        acceptedBody: "/compact",
      })
      const stateDirectory = scratchState()
      const restoredFile = userTurnStateFile(stateDirectory, recipient)
      try {
        relayed(live.nats, 1, deliveryRaw)
        await waitFor(async () => live.writes.length === 1, "the preceding host write to start")
        relayed(live.nats, 2, command)
        const file = userTurnStateFile(live.stateDirectory, recipient)
        if (status === "started") {
          live.firstWrite.resolve()
          expect(await live.nats.settled("_INBOX.2")).toBe("done")
          await waitFor(async () => live.replies.length === 1, "the live command reply")
        }
        await waitFor(
          async () => (await readUserTurnState(file)).commands[0]?.[1] === status,
          `the ${status} command receipt to reach disk`,
        )
        if (status === "queued") {
          expect(live.nats.repliesOn("_INBOX.2")).toEqual(["received"])
          expect(live.modCalls).toEqual([])
          expect(live.replies).toEqual([])
        }
        const snapshot = JSON.parse(await readFile(file, "utf8"))
        expect(snapshot).toEqual({
          handled: [key],
          commands: [[key, status]],
          rows: [],
        })
        await mkdir(dirname(restoredFile), { recursive: true })
        await writeFile(restoredFile, JSON.stringify(snapshot))
      } catch (error) {
        await live.stop()
        throw error
      }
      const resumed = await paneSendHarness({
        host,
        stateDirectory,
        acceptedBody: "/compact",
      }).catch(async (error: unknown) => {
        await live.stop()
        throw error
      })
      try {
        await live.stop()
        relayed(resumed.nats, 1, replay, recipient, 2)
        expect(await resumed.nats.settled("_INBOX.1")).toBe("done")
        relayed(resumed.nats, 2, replay, recipient, 3)
        expect(await resumed.nats.settled("_INBOX.2")).toBe("done")
        expect(resumed.accepts).toEqual([])
        expect(resumed.modCalls).toEqual([])
        expect(resumed.sideTurns).toEqual([])
        expect(resumed.writes).toEqual([])
        expect(resumed.replies).toEqual(
          status === "queued"
            ? [movedSendReply(FIRST_SEND, recipient, MOVED_COMMAND_REFUSAL, "not_sent")]
            : [],
        )
        expect((await readUserTurnState(restoredFile)).commands).toEqual([
          [key, status === "queued" ? "answered" : "started"],
        ])
      } finally {
        await resumed.stop()
      }
    })
  }
}

type HeldSeen = { readonly nats: FakeNats; readonly registrations: readonly string[] }

const EMPTY_TURN_RECORD = `${JSON.stringify({ handled: [], commands: [], rows: [] })}\n`

function heldOnTurnRecord(
  record: string,
  steps: {
    readonly whileHeld: (seen: HeldSeen) => void | Promise<void>
    readonly afterRelease: (seen: HeldSeen) => void | Promise<void>
  },
): (starting: Promise<ChannelSession>, seen: HeldSeen) => Promise<ChannelSession> {
  return async (starting, seen) => {
    let writer: FileHandle | undefined
    let releasing: Promise<void> | undefined
    const release = (): Promise<void> =>
      (releasing ??= (async () => {
        const pipe = writer ?? (await open(record, constants.O_RDWR | constants.O_NONBLOCK))
        writer = undefined
        try {
          await writeFile(`${record}.released`, EMPTY_TURN_RECORD)
          await rename(`${record}.released`, record)
          await pipe.writeFile(EMPTY_TURN_RECORD)
        } finally {
          await pipe.close()
        }
      })())
    try {
      await waitFor(async () => {
        try {
          writer = await open(record, constants.O_WRONLY | constants.O_NONBLOCK)
          return true
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code === "ENXIO") return false
          throw error
        }
      }, "the start to begin reading the session's turn record")
      await steps.whileHeld(seen)
      await release()
      await steps.afterRelease(seen)
      return await starting
    } catch (error) {
      const failures: unknown[] = [error]
      const unreleased = await release().then(
        () => undefined,
        (failure: unknown) => failure,
      )
      if (unreleased !== undefined && unreleased !== error) failures.push(unreleased)
      const late = await settledWithState(
        "the held start to end once its turn record was released",
        starting.then(
          (session) => session.shutdown(),
          () => undefined,
        ),
        () =>
          unreleased === undefined
            ? "the release wrote the empty record"
            : `the release failed: ${String(unreleased)}`,
      ).then(
        () => undefined,
        (failure: unknown) => failure,
      )
      if (late !== undefined) failures.push(late)
      if (failures.length === 1) throw error
      throw new AggregateError(failures, "the row failed, and its latch did not end cleanly")
    }
  }
}

test("a starting Codex session restores its turn routing before its relay subscribes, so a slash command relayed at once is refused on Dispatch and is no card", async () => {
  const recipient = "ses_claude"
  const stateDirectory = scratchState()
  const record = userTurnStateFile(stateDirectory, recipient)
  await mkdir(dirname(record), { recursive: true })
  expect(Bun.spawnSync(["mkfifo", record]).exitCode).toBe(0)
  const relay = deliverSubject(recipient)
  const command = listenerSend("command-first", {
    messageId: FIRST_SEND,
    recipient,
    body: "/usage",
  })
  const { accepts, nats, replies, stop, writes } = await paneSendHarness({
    host: "Codex",
    acceptedBody: "/usage",
    stateDirectory,
    held: heldOnTurnRecord(record, {
      whileHeld: (seen) => {
        expect(
          seen.nats.subscriptions.has(relay),
          "the relay subscribed while the turn record's read waits",
        ).toBe(false)
        expect(seen.registrations).toEqual([])
      },
      afterRelease: async (seen) => {
        await waitFor(async () => seen.nats.subscriptions.has(relay), "the relay to subscribe")
        relayed(seen.nats, 1, command)
      },
    }),
  })
  try {
    await waitFor(async () => replies.length === 1, "the command's refusal at Dispatch")
    expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
    expect(replies).toEqual([
      {
        messageId: FIRST_SEND,
        query: "",
        request: {
          actor: { kind: "session", id: recipient },
          attempt: 1,
          body: `/usage was not run: ${CODEX_COMMAND_REFUSAL}`,
          command_outcome: "refused",
        },
      },
    ])
    expect(await nats.settled("_INBOX.1")).toBe("done")
    expect(writes).toEqual([])
  } finally {
    await stop()
  }
})

test("a held slash command replay refusal does not delay the next Claude Code host write", async () => {
  const recipient = "ses_claude"
  const { file, key, stateDirectory } = await sessionWithQueuedCommand(recipient)
  const reply = Promise.withResolvers<void>()
  const { accepts, firstWrite, modCalls, nats, replies, stop, writes } = await paneSendHarness({
    stateDirectory,
    replyGate: reply.promise,
  })
  try {
    relayed(nats, 1, listenerSend("replay", { messageId: FIRST_SEND, recipient }), recipient, 2)
    await waitFor(async () => replies.length === 1, "the replay refusal to reach Dispatch")
    relayed(nats, 2, roleForwardRaw)
    await waitFor(async () => writes.length === 1, "the next card to start writing")
    expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-role-7"])
    firstWrite.resolve()
    expect(await nats.settled("_INBOX.2")).toBe("done")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received"])
    expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
    expect(accepts).toEqual([])
    expect(modCalls).toEqual([])

    reply.resolve()
    expect(await nats.settled("_INBOX.1")).toBe("done")
    expect(replies).toEqual([
      movedSendReply(FIRST_SEND, recipient, MOVED_COMMAND_REFUSAL, "not_sent"),
    ])
    expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])
  } finally {
    reply.resolve()
    await stop()
  }
})

for (const stop of ["shutdown", "a return to the same session id"] as const) {
  test(`does not start queued acceptance from an old relay after ${stop}`, async () => {
    const accept = Promise.withResolvers<void>()
    const {
      accepts,
      channel,
      firstWrite,
      move,
      nats,
      replies,
      secondWrite,
      stateDirectory,
      stop: cleanUp,
      writes,
    } = await paneSendHarness({ acceptGate: { messageId: FIRST_SEND, waiting: accept.promise } })
    const recipient = "ses_claude"
    let shutdown: Promise<void> | undefined
    try {
      relayed(nats, 1, deliveryRaw)
      await waitFor(async () => writes.length === 1, "the host to receive the first card")
      relayed(nats, 2, listenerSend("accepting", { messageId: FIRST_SEND, recipient }))
      relayed(nats, 3, listenerSend("waiting", { messageId: SECOND_SEND, recipient }))
      relayed(nats, 4, roleForwardRaw)
      relayed(nats, 5, roleForwardRaw)
      await waitFor(
        async () => accepts.length === 1 && nats.repliesOn("_INBOX.5").includes("done"),
        "one accept on the wire and frames queued behind it",
      )

      if (stop === "shutdown") {
        shutdown = channel.shutdown()
      } else {
        await move("ses_new")
        await move(recipient)
        relayed(nats, 6, roleForwardRaw)
        await waitFor(
          async () => nats.repliesOn("_INBOX.6").includes("received"),
          "the new relay to receive the card",
        )
      }
      const refused = stop === "shutdown" ? "refused:shutdown" : "refused:switch"
      for (const seq of [1, 3, 4]) {
        expect(nats.repliesOn(`_INBOX.${seq}`)).toEqual(["received", refused, "nak"])
      }
      expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
      expect(replies).toEqual([])
      firstWrite.resolve()
      accept.resolve()
      expect(await nats.settled("_INBOX.2")).toBe("nak")
      await shutdown
      expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])
      if (stop !== "shutdown") {
        await waitFor(
          async () => writes.length === 2,
          "the resumed session to start writing the card",
        )
        expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42", "evt-role-7"])
        expect(nats.repliesOn("_INBOX.6")).toEqual(["received"])
      }
      secondWrite.resolve()
      await channel.delivery.enqueue(
        {
          subject: "notifications.dispatch.issue.CORE-1.comment",
          raw: commentEventRaw("comment.created", "quiet-barrier", { body: "not shown" }, true),
        },
        openDelivery,
      )
      expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
      expect(
        (await readUserTurnState(userTurnStateFile(stateDirectory, recipient))).handled,
      ).toEqual([handledAttemptKey(FIRST_SEND, 1)])
      if (stop === "shutdown") {
        expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42"])
      } else {
        expect(await nats.settled("_INBOX.6")).toBe("done")
      }
    } finally {
      accept.resolve()
      await cleanUp(shutdown)
    }
  })
}

test("shutdown unregisters while Dispatch holds an accept and starts no queued work", async () => {
  const accept = Promise.withResolvers<void>()
  const { accepts, channel, firstWrite, nats, registrations, replies, stop, writes } =
    await paneSendHarness({ acceptGate: { messageId: FIRST_SEND, waiting: accept.promise } })
  const recipient = "ses_claude"
  let shutdown: Promise<void> | undefined
  try {
    relayed(nats, 1, deliveryRaw)
    await waitFor(async () => writes.length === 1, "the host to receive the first card")
    relayed(nats, 2, listenerSend("accepting", { messageId: FIRST_SEND, recipient }))
    relayed(nats, 3, listenerSend("waiting", { messageId: SECOND_SEND, recipient }))
    await waitFor(
      async () => accepts.length === 1 && nats.repliesOn("_INBOX.3").includes("received"),
      "one accept on the wire and another queued",
    )

    let stopped = false
    shutdown = channel.shutdown().then(() => {
      stopped = true
    })
    await waitFor(
      async () => registrations.includes(`unregister ${recipient}`),
      "the registry DELETE while Dispatch still holds the accept",
    )
    await waitFor(async () => stopped, "shutdown to finish while Dispatch still holds the accept")
    expect(nats.repliesOn("_INBOX.2")).toEqual(["received"])
    expect(nats.repliesOn("_INBOX.3")).toEqual(["received", "refused:shutdown", "nak"])
    expect(replies).toEqual([])

    accept.resolve()
    firstWrite.resolve()
    await channel.delivery.enqueue(
      {
        subject: "notifications.dispatch.issue.CORE-1.comment",
        raw: commentEventRaw("comment.created", "quiet-barrier", { body: "not shown" }, true),
      },
      openDelivery,
    )
    expect(accepts.map(({ messageId }) => messageId)).toEqual([FIRST_SEND])
    expect(writes.map(({ eventId }) => eventId)).toEqual(["evt-42"])
    await waitFor(async () => replies.length === 1, "the accepted send's moved reply")
    expect(replies).toEqual([movedSendReply(FIRST_SEND, recipient)])
  } finally {
    accept.resolve()
    await shutdown
    await stop()
  }
})

test("a Dispatch Retry the listener re-sends under the same dedupe key reaches Claude once", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier,
    }),
  )

  try {
    relayed(nats, 1, listenerSend("attempt"))
    relayed(nats, 2, listenerSend("retry"))
    await waitFor(async () => nats.repliesOn("_INBOX.2").includes("done"), "the retry's done")

    expect(notifier.notifications).toHaveLength(1)
    expect(notifier.notifications[0]?.eventId).toBe("evt-attempt")
  } finally {
    await session.shutdown()
  }
})

test("a send whose notification failed is delivered when it is sent again", async () => {
  const nats = new FakeNats()
  const delivered: string[] = []
  let failNext = true
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier: {
        notification: async (notification) => {
          if (failNext) {
            failNext = false
            throw new Error("the MCP transport refused the write")
          }
          delivered.push(String(notification.eventId))
        },
      },
    }),
  )

  try {
    relayed(nats, 1, listenerSend("attempt"))
    await waitFor(async () => nats.repliesOn("_INBOX.1").includes("nak"), "the failed frame's nak")
    relayed(nats, 2, listenerSend("retry"))
    await waitFor(async () => nats.repliesOn("_INBOX.2").includes("done"), "the retry's done")
    relayed(nats, 3, listenerSend("third"))
    await waitFor(async () => nats.repliesOn("_INBOX.3").includes("done"), "the third's done")

    expect(delivered).toEqual(["evt-retry"])
  } finally {
    await session.shutdown()
  }
})

test("a card Envoy sends again is handed over again, under the one event id", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: recordingReply().reply,
    stderr: (line) => void process.stderr.write(line),
  })

  expect(await delivery.enqueue({ subject: directSubject, raw: deliveryRaw }, openDelivery)).toBe(
    true,
  )
  expect(await delivery.enqueue({ subject: directSubject, raw: deliveryRaw }, openDelivery)).toBe(
    true,
  )

  expect(notifier.notifications.map(({ eventId }) => eventId)).toEqual(["evt-42", "evt-42"])
  expect(delivery.inbox().map(({ event_id }) => event_id)).toEqual(["evt-42"])
})

test("a card the mod never answered is written again when Envoy resends it", async () => {
  const nats = new FakeNats()
  const written: string[] = []
  const holding: Array<() => void> = []
  const claude = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> => {
        if (call !== "session.message") {
          return Promise.reject(new Error(`the card path made an unexpected mod call: ${call}`))
        }
        written.push((args as ModCallArguments["session.message"]).message.text)
        const held = Promise.withResolvers<ModCallResults[N]>()
        const timer = setTimeout(
          () =>
            held.reject(
              new Error(`the mod did not answer ${call} within ${options?.timeoutMs ?? 0} ms`),
            ),
          options?.timeoutMs ?? 0,
        )
        timer.unref()
        holding.push(() => {
          clearTimeout(timer)
          held.reject(new Error("the session ended"))
        })
        return held.promise
      },
    },
    showMs: 40,
    warn: () => undefined,
  })
  const notifier: ChannelNotifier = {
    notification: async ({ content, blocks, eventId }) => {
      await claude.show({
        content: blocks ?? [{ text: content, type: "text" }],
        text: content,
        ...(eventId === undefined ? {} : { eventId }),
      })
    },
  }
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier,
    }),
  )

  try {
    relayed(nats, 1, deliveryRaw)
    await waitFor(async () => written.length === 1, "the card's first write")
    await waitFor(async () => nats.repliesOn("_INBOX.1").includes("nak"), "the frame's nak")
    nats.emitRelay("ses_claude", {
      subject: directSubject,
      seq: 1,
      raw: deliveryRaw,
      reply: "_INBOX.1-again",
      delivered: 2,
    })
    await waitFor(async () => written.length === 2, "the resent card's own write")

    expect(written).toHaveLength(2)
  } finally {
    for (const stop of holding.splice(0)) stop()
    await session.shutdown()
  }
})

test("retains only the latest fifty inbound envelope summaries", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: recordingReply().reply,
    stderr: (line) => void process.stderr.write(line),
  })

  for (let index = 0; index < 51; index += 1) {
    await delivery.enqueue(
      {
        subject: directSubject,
        raw: JSON.stringify({
          event_id: `evt-${index}`,
          source: "agent",
          source_session: "ses_sender",
          issued_at: index,
          payload_summary: `message ${index}`,
        }),
      },
      openDelivery,
    )
  }

  expect(delivery.inbox()).toHaveLength(50)
  expect(delivery.inbox()[0]).toEqual({
    event_id: "evt-50",
    at: "1970-01-01T00:00:00Z",
    from: "ses_sender",
    summary: "message 50",
  })
  expect(delivery.inbox()[49]).toEqual({
    event_id: "evt-1",
    at: "1970-01-01T00:00:00Z",
    from: "ses_sender",
    summary: "message 1",
  })
})

test("every frame with no event id is listed, since none of them names a copy", async () => {
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply: recordingReply().reply,
    stderr: (line) => void process.stderr.write(line),
  })
  const unnamed = (summary: string): string =>
    JSON.stringify({
      source: "agent",
      source_session: "ses_sender",
      issued_at: 0,
      payload_summary: summary,
    })

  expect(
    await delivery.enqueue({ subject: directSubject, raw: unnamed("the first") }, openDelivery),
  ).toBe(true)
  expect(
    await delivery.enqueue({ subject: directSubject, raw: unnamed("the second") }, openDelivery),
  ).toBe(true)

  expect(notifier.notifications).toHaveLength(2)
  expect(delivery.inbox().map(({ summary }) => summary)).toEqual(["the second", "the first"])
})

test("registers no delivery mode for a session whose channel Claude Code did not load", async () => {
  const stateDirectory = scratchState()
  const subscribes: unknown[] = []
  const client: FakeClient = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input)
      return noInterest()
    },
  })

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      client,
      capabilities: () => [],
    }),
  )

  try {
    expect(subscribes).toEqual([
      expect.objectContaining({ sessionID: "ses_claude", capabilities: [] }),
    ])
  } finally {
    await session.shutdown()
  }
})

test("registers aside capability and soft-reclaims the role persisted for a resumed session id", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const subscribes: unknown[] = []
  const setRoles: unknown[] = []
  const client: FakeClient = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input)
      return noInterest()
    },
    setRole: async (input) => {
      setRoles.push(input)
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
  })

  const options = sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
    client,
    pluginVersion: "afe10b2f3e1b",
  })
  const session = await startChannelSession(options)

  try {
    expect(subscribes).toEqual([
      expect.objectContaining({
        sessionID: "ses_claude",
        topics: [directSubject],
        capabilities: ["aside", "steer"],
        selfSubscribed: true,
        plugin: { name: "@sjawhar/claude-envoy", version: "afe10b2f3e1b" },
      }),
    ])
    expect(setRoles).toEqual([
      {
        sessionID: "ses_claude",
        role: "reviewer",
        soft: true,
        previousSessionID: "ses_claude",
        clientInstanceID: options.clientInstanceID,
      },
    ])
    expect(JSON.parse(await readFile(roleFile, "utf8"))).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
  } finally {
    await session.shutdown()
  }
})

const rejectedFrameRaw = JSON.stringify({
  event_id: "dispatch-malformed",
  source: "dispatch",
  source_event_id: "1",
  topic: directSubject,
  dedupe_key: "dispatch-malformed",
  issued_at: 1,
  payload_summary: "Can this ship?",
  payload: JSON.stringify({
    event: {
      actor: { id: "alice", kind: "user" },
      issue_key: "CORE-1",
      payload: { body: "Can this ship?", id: "44444444-4444-4444-8444-444444444444" },
      type: "message.created",
    },
    delivery: { attempt: 1, mode: "aside" },
  }),
  trace_id: "dispatch-malformed",
})

const rejectedCommentFrameRaw = JSON.stringify({
  event_id: "dispatch-malformed-comment",
  source: "dispatch",
  source_event_id: "2",
  topic: directSubject,
  dedupe_key: "dispatch-malformed-comment",
  issued_at: 1,
  payload_summary: "Please review this.",
  payload: JSON.stringify({
    event: {
      actor: { id: "alice", kind: "user" },
      issue_key: "CORE-1",
      payload: { body: "Please review this.", id: "comment-payload-1" },
      type: "comment.created",
    },
    delivery: {
      attempt: 1,
      mode: "aside",
      comment_id: "33333333-3333-4333-8333-333333333333",
      target: "session:ses_claude",
    },
  }),
  trace_id: "dispatch-malformed-comment",
})

test("answers a rejected targeted frame on Dispatch instead of notifying the model", async () => {
  const notifier = new FakeNotifier()
  const { reply, replies } = recordingReply()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", process.cwd()),
    notifier,
    reply,
    stderr: (line) => void process.stderr.write(line),
  })

  expect(
    await delivery.enqueue({ subject: directSubject, raw: rejectedFrameRaw }, openDelivery),
  ).toBe(false)

  expect(notifier.notifications).toEqual([])
  expect(replies).toEqual([
    {
      target: {
        resource: "message",
        id: "44444444-4444-4444-8444-444444444444",
        attempt: 1,
        mode: "aside",
        replyFields: {},
        issueKey: "CORE-1",
        body: "Can this ship?",
      },
      result: { error: "Invalid Dispatch targeted delivery frame" },
    },
  ])
})

test("the Codex server names itself to Dispatch as codex-envoy and its release", async () => {
  let server: Server<undefined> | undefined
  try {
    const sent: Array<{ readonly path: string; readonly userAgent: string | null }> = []
    server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer((request: Request) => {
        sent.push({
          path: new URL(request.url).pathname,
          userAgent: request.headers.get("user-agent"),
        })
        return Response.json({ kind: "user", login: "alice", scopes: [] })
      }),
    })
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const configFile = sessionConfigFile("codex", process.env)
    const active = activeDispatchSettings(
      (await sessionDispatchSettings(configFile, process.env, { cwd: process.cwd() })).dispatch,
    )
    if (active === null) throw new Error("Dispatch is off for the test's settings")

    await codexDispatchClient(active, 5_000).whoami()
    await postDispatchReply(
      new SessionIdentity("ses_codex", process.cwd()),
      configFile,
      {
        resource: "message",
        id: "44444444-4444-4444-8444-444444444444",
        attempt: 1,
        mode: "btw",
        replyFields: {},
        issueKey: null,
        body: "A message Codex was not handed.",
      },
      { error: "not handed to Codex" },
      CODEX_ENVOY_USER_AGENT,
    )

    expect(CODEX_ENVOY_USER_AGENT).toBe(`codex-envoy/${codexPkg.version}`)
    expect(sent).toEqual([
      { path: "/api/v1/whoami", userAgent: `codex-envoy/${codexPkg.version}` },
      {
        path: "/api/v1/messages/44444444-4444-4444-8444-444444444444/reply",
        userAgent: `codex-envoy/${codexPkg.version}`,
      },
    ])
  } finally {
    server?.stop(true)
  }
})

test("a session answers Dispatch under the User-Agent it was started with", async () => {
  let server: Server<undefined> | undefined
  const sessions: ChannelSession[] = []
  const stderr = spyOn(process.stderr, "write")
  try {
    const sent: Array<{
      readonly path: string
      readonly userAgent: string | null
      readonly auth: string | null
      readonly body: unknown
    }> = []
    server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer(async (request: Request) => {
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        sent.push({
          path: new URL(request.url).pathname,
          userAgent: request.headers.get("user-agent"),
          auth: request.headers.get("authorization"),
          body,
        })
        return Response.json({})
      }),
    })
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    for (const [userAgent, want] of [
      [CODEX_ENVOY_USER_AGENT, `codex-envoy/${codexPkg.version}`],
      [undefined, `claude-envoy/${pkg.version}`],
    ] as const) {
      sent.length = 0
      const nats = new FakeNats()
      const replies: UserTurnRouterOptions["reply"][] = []
      const session = await startChannelSession({
        ...sessionOptions(new SessionIdentity("ses_claude", process.cwd()), scratchState(), {
          connection: nats,
          notifier: new FakeNotifier(),
          router: (_state, reply) => {
            replies.push(reply)
            return {
              prepare: async () => undefined,
              observe: () => undefined,
              answersPosted: async () => undefined,
              idle: async () => undefined,
            }
          },
        }),
        ...(userAgent === undefined ? {} : { userAgent }),
      })
      sessions.push(session)

      relayed(nats, 1, rejectedFrameRaw)
      await waitFor(async () => nats.repliesOn("_INBOX.1").includes("done"), "the answer")
      const reply = replies.at(-1)
      if (reply === undefined) throw new Error("the session built no router")
      await reply(
        {
          resource: "message",
          id: "66666666-6666-4666-8666-666666666666",
          attempt: 1,
          mode: "btw",
          replyFields: {},
          issueKey: null,
          body: "A question the router took.",
        },
        { error: "not answered" },
      )

      expect(sent).toEqual([
        {
          path: "/api/v1/messages/44444444-4444-4444-8444-444444444444/reply",
          userAgent: want,
          auth: `Bearer ${DISPATCH_TOKEN}`,
          body: {
            actor: { kind: "session", id: "ses_claude" },
            attempt: 1,
            error: "Invalid Dispatch targeted delivery frame",
          },
        },
        {
          path: "/api/v1/messages/66666666-6666-4666-8666-666666666666/reply",
          userAgent: want,
          auth: `Bearer ${DISPATCH_TOKEN}`,
          body: {
            actor: { kind: "session", id: "ses_claude" },
            attempt: 1,
            error: "not answered",
          },
        },
      ])
    }
    const lines = stderr.mock.calls.map(([chunk]) => String(chunk))
    expect(lines.filter((line) => line.includes("could not report"))).toEqual([])
  } finally {
    stderr.mockRestore()
    for (const session of sessions) await session.shutdown()
    server?.stop(true)
  }
})

test("a session reads its start options in their first order, so a stop during the User-Agent read starts it stopping", async () => {
  const stopping = new AbortController()
  const calls: string[] = []
  const reads: string[] = []
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_order", "/tmp")
  await writeFile(replayStateFile(stateDirectory, identity.id), "not JSON\n")
  const base = sessionOptions(identity, stateDirectory, { client: recordingClient(calls) })
  const options: ChannelSessionOptions = {
    ...base,
    get identity() {
      reads.push("identity")
      return identity
    },
    get connection() {
      reads.push("connection")
      return base.connection
    },
    get followSession() {
      reads.push("followSession")
      return async () => undefined
    },
    get userAgent() {
      reads.push("userAgent")
      stopping.abort()
      return CLAUDE_ENVOY_USER_AGENT
    },
    get startSignal() {
      reads.push("startSignal")
      return stopping.signal
    },
  }
  const stderr = spyOn(process.stderr, "write").mockImplementation(() => true)
  try {
    const outcome = await startChannelSession(options).then(
      async (session) => {
        await session.shutdown()
        return "started"
      },
      (error: unknown) => (error instanceof Error ? error.message : String(error)),
    )
    const lines = stderr.mock.calls.map(([chunk]) => String(chunk))
    expect({
      outcome,
      reads,
      unreadState: lines.filter((line) => line.includes("could not read the delivery state")),
      calls,
    }).toEqual({
      outcome: "the channel server stopped before its NATS subscriptions reached the server",
      reads: [
        "identity",
        "connection",
        "followSession",
        "userAgent",
        "startSignal",
        "startSignal",
        "startSignal",
      ],
      unreadState: [],
      calls: [],
    })
  } finally {
    stderr.mockRestore()
  }
})

test("a replacement Claude session posts the reply without the old command's outcome", async () => {
  const sent: { readonly url: string; readonly body: unknown }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(async (request: Request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const { pathname, search } = new URL(request.url)
      sent.push({ url: pathname + search, body })
      return Response.json({})
    }),
  })
  try {
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const identity = new SessionIdentity("ses_claude", process.cwd())
    const acceptingSessionId = identity.id
    identity.set("ses_after_clear")
    const id = "66666666-6666-4666-8666-666666666666"

    await postDispatchReply(
      identity,
      sessionConfigFile("claude", process.env),
      {
        resource: "message",
        id,
        attempt: 1,
        mode: "steer",
        replyFields: {},
        issueKey: null,
        body: "/context",
      },
      { body: "Original output.", command_outcome: "ran", followUp: true },
      CLAUDE_ENVOY_USER_AGENT,
      acceptingSessionId,
    )

    expect(sent).toEqual([
      {
        url: `/api/v1/messages/${id}/reply?follow_up=true`,
        body: {
          actor: { kind: "session", id: "ses_after_clear" },
          attempt: 1,
          body: "Original output.",
        },
      },
    ])
  } finally {
    server.stop(true)
  }
})

// If this test fails because it is brittle, delete it.
test("a rejected frame's unconfirmed report gives read-back for the original thread", async () => {
  let server: Server<undefined> | undefined
  const written = spyOn(process.stderr, "write").mockImplementation(() => true)
  try {
    const replies: Array<{ method: string; path: string; key: string | null }> = []
    server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer(
        (request: Request) => {
          replies.push({
            method: request.method,
            path: new URL(request.url).pathname,
            key: request.headers.get("Idempotency-Key"),
          })
          return Response.json(
            { code: IDEMPOTENCY_KEY_COMMITTED, error: "this request already ran" },
            { status: 409 },
          )
        },
        { judged: () => true },
      ),
    })
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const identity = new SessionIdentity("ses_claude", process.cwd())
    const delivery = createChannelDelivery({
      identity,
      notifier: new FakeNotifier(),
      reply: (target, result) =>
        postDispatchReply(
          identity,
          sessionConfigFile("claude", process.env),
          target,
          result,
          CLAUDE_ENVOY_USER_AGENT,
        ),
      stderr: (line) => void process.stderr.write(line),
    })

    expect(
      await delivery.enqueue({ subject: directSubject, raw: rejectedFrameRaw }, openDelivery),
    ).toBe(false)

    const lines = written.mock.calls.map((call) => String(call[0]))
    const messageId = "44444444-4444-4444-8444-444444444444"
    expect(replies).toEqual([
      { method: "POST", path: `/api/v1/messages/${messageId}/reply`, key: expect.any(String) },
    ])
    expect(replies[0]?.key).toBeTruthy()
    const notices = lines.filter((line) => line.includes("KEY_COMMITTED"))
    expect(notices).toHaveLength(1)
    expect(notices[0]).toContain("has not confirmed")
    expect(notices[0]).toContain(
      `dispatch api --path "/api/v1/issues/CORE-1/messages/${messageId}"`,
    )
    expect(notices[0]).not.toContain("landed on Dispatch")
  } finally {
    written.mockRestore()
    server?.stop(true)
  }
})

test("a Dispatch frame the channel answered with an error is answered again when re-sent", async () => {
  let server: Server<undefined> | undefined
  let session: ChannelSession | undefined
  try {
    const control = JSON.parse(
      rejectedFrameRaw.replaceAll(
        "44444444-4444-4444-8444-444444444444",
        "55555555-5555-4555-8555-555555555555",
      ),
    )
    const replied: string[] = []
    server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer((request: Request) => {
        replied.push(new URL(request.url).pathname)
        return Response.json({})
      }),
    })
    const answersTo = (id: string) => replied.filter((path) => path.includes(id)).length
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const stateDirectory = scratchState()
    session = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_claude", process.cwd()), stateDirectory, {
        connection: nats,
        notifier,
      }),
    )

    relayed(nats, 1, rejectedFrameRaw)
    expect(await nats.settled("_INBOX.1")).toBe("done")
    expect(answersTo("44444444")).toBe(1)

    relayed(nats, 2, JSON.stringify({ ...JSON.parse(rejectedFrameRaw), event_id: "resend" }))
    relayed(
      nats,
      3,
      JSON.stringify({ ...control, event_id: "control", dedupe_key: "dispatch-control" }),
    )
    expect(await Promise.all([nats.settled("_INBOX.2"), nats.settled("_INBOX.3")])).toEqual([
      "done",
      "done",
    ])

    expect(notifier.notifications).toEqual([])
    expect(answersTo("44444444")).toBe(2)
    expect(answersTo("55555555")).toBe(1)
  } finally {
    await session?.shutdown()
    server?.stop(true)
  }
})

test("answers a malformed targeted comment through its supplied comment reply address", async () => {
  const notifier = new FakeNotifier()
  const { reply, replies } = recordingReply()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", process.cwd()),
    notifier,
    reply,
    stderr: (line) => void process.stderr.write(line),
  })

  await delivery.enqueue({ subject: directSubject, raw: rejectedCommentFrameRaw }, openDelivery)

  expect(notifier.notifications).toEqual([])
  expect(replies).toEqual([
    {
      target: {
        resource: "comment",
        id: "33333333-3333-4333-8333-333333333333",
        attempt: 1,
        mode: "aside",
        replyFields: { target: "session:ses_claude" },
        issueKey: "CORE-1",
        body: "Please review this.",
      },
      result: { error: "Invalid Dispatch targeted delivery frame" },
    },
  ])
})

test("drops a malformed targeted frame that has no reply address", async () => {
  const notifier = new FakeNotifier()
  const { reply, replies } = recordingReply()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity("ses_claude", "/tmp"),
    notifier,
    reply,
    stderr: (line) => void process.stderr.write(line),
  })

  await delivery.enqueue(
    {
      subject: directSubject,
      raw: JSON.stringify({
        event_id: "dispatch-junk",
        source: "dispatch",
        payload: JSON.stringify({ delivery: { attempt: "one" } }),
      }),
    },
    openDelivery,
  )

  expect(notifier.notifications).toEqual([])
  expect(delivery.inbox()).toEqual([])
  expect(replies).toEqual([])
})

test("the user-turn router's Dispatch client trades under the session's id", async () => {
  const servers: Server<undefined>[] = []
  try {
    const trades: string[] = []
    servers.push(
      Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: async (request) => {
          const form = new URLSearchParams(await request.text())
          trades.push(form.get("session") ?? "no session")
          return Response.json({
            access_token: fixtureSecret("access"),
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 600,
            credential_id: "cred-1",
          })
        },
      }),
    )
    const schemes: string[] = []
    servers.push(
      Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: (request) => {
          schemes.push((request.headers.get("authorization") ?? "").split(" ")[0] ?? "")
          return Response.json({ kind: "agent", owner: null, service: null })
        },
      }),
    )
    const [broker, dispatch] = servers
    const home = temporaryHome("router-dispatch")
    const projected = join(home, "token")
    await writeFile(projected, "projected.service.account.token\n")
    process.env["DISPATCH_URL"] = dispatch?.url.origin
    process.env["DISPATCH_TOKEN_BROKER"] = "1"
    process.env["AGENT_SECRETS_URL"] = broker?.url.origin
    process.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "kubernetes"
    process.env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = projected
    process.env["AGENT_SECRETS_SIGNIN_DIR"] = join(home, "signins")

    const client = await userTurnDispatchClient(
      new SessionIdentity("ses_claude", home),
      sessionConfigFile("claude", process.env),
      5_000,
    )
    if (client === undefined) throw new Error("Dispatch is off for the router")
    await client.whoami()

    expect(trades).toEqual(["ses_claude"])
    expect(schemes).toEqual(["DPoP"])
  } finally {
    forgetBrokerClients()
    for (const server of servers) server.stop(true)
  }
})

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

async function runChannelServer(
  env: Readonly<Record<string, string>> & { readonly HOME: string },
  calls: readonly { readonly name: string; readonly arguments: object }[] = [],
  host: "claude" | "codex" = "claude",
): Promise<{
  readonly exitCode: number
  readonly responses: ReadonlyMap<number, Record<string, unknown>>
  readonly stderr: string
}> {
  const hostArguments = host === "codex" ? ["--host", host] : []
  const server = Bun.spawn([process.execPath, channelEntry, ...hostArguments], {
    cwd: env.HOME,
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  })
  const stderr = collected(server.stderr)
  const responses = new Map<number, Record<string, unknown>>()
  const state = () =>
    `it answered requests [${[...responses.keys()].join(", ")}] and wrote to stderr: ${stderr.text()}`
  const waiters = new Map<number, () => void>()
  const answered = (id: number): Promise<void> => {
    if (responses.has(id)) return Promise.resolve()
    const waiting = Promise.withResolvers<void>()
    waiters.set(id, waiting.resolve)
    return Promise.race([
      waiting.promise,
      server.exited.then((code) => {
        throw new Error(`the channel server exited ${code} before answering request ${id}`)
      }),
    ])
  }
  const reading = (async () => {
    let buffered = ""
    for await (const chunk of server.stdout.pipeThrough(new TextDecoderStream())) {
      buffered += chunk
      for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
        const message = JSON.parse(buffered.slice(0, newline)) as Record<string, unknown>
        buffered = buffered.slice(newline + 1)
        const id = message["id"]
        if (typeof id !== "number") continue
        responses.set(id, message)
        waiters.get(id)?.()
      }
    }
  })()
  const send = (message: object) => server.stdin.write(`${JSON.stringify(message)}\n`)
  try {
    send({
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: {
        protocolVersion: "2025-06-18",
        capabilities: {},
        clientInfo: { name: "test", version: "0" },
      },
    })
    await settledWithState("the channel server's answer to initialize", answered(1), state)
    send({ jsonrpc: "2.0", method: "notifications/initialized" })
    send({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} })
    send({
      jsonrpc: "2.0",
      id: 3,
      method: "tools/call",
      params: { name: "envoy_whoami", arguments: {} },
    })
    for (const [index, call] of calls.entries()) {
      send({ jsonrpc: "2.0", id: 4 + index, method: "tools/call", params: call })
    }
    await settledWithState(
      "the channel server's answers to requests 2 and on",
      Promise.all([answered(2), answered(3), ...calls.map((_, index) => answered(4 + index))]),
      state,
    )
    await server.stdin.end()
    const [exitCode] = await settledWithState(
      "the channel server's exit once stdin ended",
      Promise.all([server.exited, stderr.ended, reading]),
      state,
    )
    return { exitCode, responses, stderr: stderr.text() }
  } finally {
    server.kill("SIGKILL")
  }
}

test("Codex sees the local identity lookup as read-only and a direct message as a write", async () => {
  const home = temporaryHome("codex-tools")
  const { exitCode, responses, stderr } = await runChannelServer(
    { HOME: home, CODEX_HOME: join(home, "codex"), PLUGIN_DATA: join(home, "data") },
    [],
    "codex",
  )
  expect(exitCode, stderr).toBe(0)
  const { tools } = ListToolsResultSchema.parse(responses.get(2)?.["result"])
  expect(tools.filter((tool) => tool.annotations?.readOnlyHint).map((tool) => tool.name)).toEqual([
    "envoy_whoami",
  ])
  const send = tools.find((tool) => tool.name === "envoy_send")
  expect(send?.description).toContain("approval policy is never")
  expect(send?.description).toContain("unsent")
})

// If this test fails because it is brittle, delete it.
test("with CLAUDE_CONFIG_DIR holding no envoy.json the server names the unread old file, lists no tool, and exits 0 when stdin ends", async () => {
  const home = temporaryHome("off")
  const configDirectory = join(home, "claude-config")
  const old = join(home, ".config", "opencode", "envoy.json")
  await mkdir(configDirectory)
  await mkdir(dirname(old), { recursive: true })
  await writeFile(
    old,
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: "old-token",
      },
    }),
  )

  const { exitCode, responses, stderr } = await runChannelServer({
    HOME: home,
    CLAUDE_CONFIG_DIR: configDirectory,
    CLAUDE_CODE_SESSION_ID: "ses_off",
    CLAUDE_PLUGIN_DATA: home,
  })
  const file = join(configDirectory, "envoy.json")
  const notice = `${old} is not read for this profile; copy or link it to ${file}, or write that file`

  expect(responses.get(2)?.["result"]).toEqual({ tools: [] })
  expect(responses.get(3)?.["error"]).toMatchObject({
    message: expect.stringContaining(
      `Envoy is off for this session: no envoy.json at ${file}: Envoy is off; ${notice}`,
    ),
  })
  expect(stderr).toContain(
    `envoy-channel: no envoy.json at ${file}: Dispatch and Envoy are off; ${notice}`,
  )
  expect(exitCode).toBe(0)
})

test("an envoy.json that turns Envoy off opens no NATS connection and calls no listener, whatever the variables name", async () => {
  let stopBroker: (() => Promise<void>) | undefined
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("off-file")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { enabled: false } }),
    )
    const broker = new FakeNatsServer({ host: "127.86.0.2" })
    stopBroker = () => broker.stop()
    const listenerCalls: string[] = []
    listener = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: (request) => {
        listenerCalls.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json({ error: "no call belongs here" }, { status: 500 })
      },
    })
    const { exitCode, responses } = await runChannelServer({
      HOME: home,
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_CODE_SESSION_ID: "ses_off_file",
      CLAUDE_PLUGIN_DATA: home,
      ENVOY_URL: listener.url.origin,
      ENVOY_NATS_URL: broker.url,
    })

    expect(responses.get(2)?.["result"]).toEqual({ tools: [] })
    expect(exitCode).toBe(0)
    expect(broker.connections).toBe(0)
    expect(listenerCalls).toEqual([])
  } finally {
    listener?.stop(true)
    await stopBroker?.()
  }
})

test("the server calls the listener with the file's envoy.token and signs in to NATS with its seed", async () => {
  let stopBroker: (() => Promise<void>) | undefined
  let listener: Server<undefined> | undefined
  let server: Subprocess<"pipe", "pipe", "pipe"> | undefined
  try {
    const home = temporaryHome("credentials")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const broker = new FakeNatsServer({ nonce: "fake-nonce" })
    stopBroker = () => broker.stop()
    const user = nkeys.createUser()
    const auth: Array<string | null> = []
    const registered = Promise.withResolvers<void>()
    const plugins: unknown[] = []
    listener = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: async (request) => {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        auth.push(request.headers.get("Authorization"))
        const url = new URL(request.url)
        if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
          const body = read.body as {
            session_id: string
            topics: string[]
            plugin: string
            plugin_version: string
          }
          plugins.push({ plugin: body.plugin, plugin_version: body.plugin_version })
          registered.resolve()
          return Response.json({
            session_id: body.session_id,
            machine_id: "test",
            dir: "/tmp",
            topics: body.topics,
            delivery: consumerDelivery(body.session_id),
          })
        }
        if (request.method === "DELETE") return new Response(null, { status: 200 })
        return Response.json({ error: "not found" }, { status: 404 })
      },
    })
    const listenerToken = fixtureSecret("listener")
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({
        envoy: {
          enabled: true,
          url: listener.url.origin,
          natsUrls: [broker.url],
          token: listenerToken,
          natsSeed: new TextDecoder().decode(user.getSeed()),
        },
      }),
    )
    const running = Bun.spawn([process.execPath, channelEntry], {
      cwd: home,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_credentials",
        CLAUDE_PLUGIN_DATA: home,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    server = running
    const stderr = collected(running.stderr)
    const state = () => `stderr: ${stderr.text()}`

    await settledWithState(
      "the channel server's registration and its NATS sign-in",
      Promise.race([
        Promise.all([registered.promise, broker.until(() => broker.connects.length > 0)]),
        running.exited.then(async (code) => {
          throw new Error(
            `the channel server exited ${code} before it registered: ${await stderr.ended}`,
          )
        }),
      ]),
      state,
    )
    expect(broker.connects[0]).toMatchObject({ nkey: user.getPublicKey() })
    expect(new Set(auth)).toEqual(new Set([`Bearer ${listenerToken}`]))
    expect(plugins[0]).toEqual({ plugin: "@sjawhar/claude-envoy", plugin_version: "source" })
    server.kill("SIGTERM")
    expect(
      await settledWithState("the channel server's exit on SIGTERM", running.exited, state),
    ).toBe(0)
  } finally {
    server?.kill("SIGKILL")
    listener?.stop(true)
    await stopBroker?.()
  }
})

function recordingListener(calls: string[]) {
  return Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const path = new URL(request.url).pathname
      calls.push(`${request.method} ${path}`)
      if (request.method === "GET" && path === "/v1/sessions") return Response.json([])
      return Response.json({ error: "no call belongs here" }, { status: 500 })
    },
  })
}

test("with Envoy on and no NATS server the server serves its listener tools with inbound off, and says so", async () => {
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("no-nats")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    listener = recordingListener(calls)
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { url: listener.url.origin } }),
    )
    const { exitCode, responses, stderr } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_no_nats",
        CLAUDE_PLUGIN_DATA: home,
      },
      [
        { name: "envoy_sessions", arguments: {} },
        { name: "envoy_subscribe", arguments: { topics: ["notifications.role.reviewer"] } },
      ],
    )

    const listed = responses.get(2)?.["result"] as { tools: { name: string }[] } | undefined
    expect(listed?.tools.map((tool) => tool.name)).toContain("envoy_send")
    expect(JSON.stringify(responses.get(3)?.["result"])).toContain("ses_no_nats")
    expect(responses.get(4)?.["result"]).toEqual({ content: [{ type: "text", text: "[]" }] })
    expect(responses.get(5)?.["error"]).toBeUndefined()
    expect(responses.get(5)?.["result"]).toEqual({
      content: [
        {
          type: "text",
          text: expect.stringContaining(
            "inbound messages are off for this session: Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)",
          ),
        },
      ],
      isError: true,
    })
    expect(stderr).toContain(
      "envoy-channel: Envoy's inbound messages are off: Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL); the Envoy tools still work",
    )
    expect(calls).toEqual(["GET /v1/sessions"])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
  }
})

test("a tool call the listener refused because its sender is rate limited answers a result with isError that holds the listener's sentence, and no JSON-RPC error", async () => {
  const sentence =
    "Your sending is rate limited. This message was not sent. This listener lets one session send " +
    "4 messages a minute and 2 at once. You can send it again after 15 seconds."
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("rate-limited")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    listener = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json(
          {
            error: sentence,
            reason: "sender_rate_limited",
            retry_after_seconds: 15,
            messages_per_minute: 4,
            burst: 2,
          },
          { status: 429, headers: { "Retry-After": "15" } },
        )
      },
    })
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { url: listener.url.origin } }),
    )
    const { exitCode, responses } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_rate_limited",
        CLAUDE_PLUGIN_DATA: home,
      },
      [
        { name: "envoy_send", arguments: { session_id: "ses_target", message: "hello" } },
        { name: "envoy_publish", arguments: { topic: "notifications.team.x", message: "hello" } },
      ],
    )

    for (const id of [4, 5]) {
      expect(responses.get(id)?.["error"]).toBeUndefined()
      expect(responses.get(id)?.["result"]).toEqual({
        content: [{ type: "text", text: `${sentence} (reason: sender_rate_limited)` }],
        isError: true,
      })
    }
    expect([...calls].sort()).toEqual(["POST /v1/messages/publish", "POST /v1/messages/send"])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
  }
})

test("a refused NATS seed leaves the listener tools on, opens no NATS connection, and says why", async () => {
  let listener: Server<undefined> | undefined
  let stopBroker: (() => Promise<void>) | undefined
  try {
    const home = temporaryHome("seed-refused")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    listener = recordingListener(calls)
    const broker = new FakeNatsServer({ host: "127.86.0.3" })
    stopBroker = () => broker.stop()
    const file = join(configDirectory, "envoy.json")
    await writeFile(
      file,
      JSON.stringify({
        envoy: {
          url: listener.url.origin,
          natsUrls: ["nats://file.internal.example:4222"],
          natsSeed: "SUFILESEED",
        },
      }),
    )
    const { exitCode, responses, stderr } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_seed_refused",
        CLAUDE_PLUGIN_DATA: home,
        ENVOY_NATS_URL: broker.url,
      },
      [{ name: "envoy_sessions", arguments: {} }],
    )

    expect(responses.get(4)?.["result"]).toEqual({ content: [{ type: "text", text: "[]" }] })
    expect(stderr).toContain(
      `envoy-channel: Envoy's inbound messages are off: ENVOY_NATS_URL names other servers than ${file}'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them; the Envoy tools still work`,
    )
    expect(broker.connections).toBe(0)
    expect(calls).toEqual(["GET /v1/sessions"])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
    await stopBroker?.()
  }
})

// If this test fails because it is brittle, delete it.
test("a Legion pane takes Aside and Send from the start and gains BTW when its mod connects", () => {
  expect(sessionCapabilities({ pane: true, mod: false })).toEqual(["aside", "steer"])
  expect(sessionCapabilities({ pane: true, mod: true })).toEqual(["aside", "steer", "btw"])
})

for (const outcome of ["taken", "stored", "failed"] as const) {
  test(`a targeted issue-message card records a take only at its notifier's actual take (${outcome})`, async () => {
    const stateDirectory = scratchState()
    const recipient = "card-recipient"
    const reached = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const writes: Promise<void>[] = []
    const reach = async (): Promise<void> => {
      reached.resolve()
      await release.promise
      if (outcome === "failed") throw new Error("host never took the card")
    }
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(recipient, "/tmp"),
      notifier: {
        notification:
          outcome === "taken"
            ? async () => {
                await reach()
                return "taken" as const
              }
            : reach,
      },
      taken: (take) => {
        writes.push(recordTakenMessage(stateDirectory, take))
      },
      reply: async () => undefined,
      stderr: () => undefined,
    })
    const written = delivery.enqueue(
      {
        subject: legacyAgentSubject(recipient),
        raw: listenerSend(`card-${outcome}`, {
          recipient,
          messageId: FIRST_SEND,
          issueKey: "CORE-1",
        }),
      },
      openDelivery,
    )
    const settled = written.catch(() => undefined)
    try {
      await reached.promise
      expect(await recordedTakes(stateDirectory, recipient)).toEqual(new Set())
      release.resolve()
      if (outcome === "failed") await expect(written).rejects.toThrow("host never took the card")
      else await written
      await Promise.all(writes)
      expect(await recordedTakes(stateDirectory, recipient)).toEqual(
        new Set(outcome === "taken" ? [FIRST_SEND] : []),
      )
    } finally {
      release.resolve()
      await settled
    }
  })
}

test("a resolved receipt positively acknowledges the relayed frame exactly once", async () => {
  const nats = new FakeNats()
  const receipts: PromiseWithResolvers<void>[] = []
  const delivered: string[] = []
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier: {
        notification(notification) {
          delivered.push(String(notification.eventId))
          const receipt = Promise.withResolvers<void>()
          receipts.push(receipt)
          return Promise.resolve({ taken: "taken" as const, receipt: receipt.promise })
        },
      },
    }),
  )

  try {
    relayed(nats, 1, listenerSend("receipt-ok"))
    await waitFor(async () => receipts.length === 1, "the notification to produce a receipt")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received"])
    assert.ok(receipts[0])
    receipts[0].resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.1").includes("done"), "the frame's done")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "done"])
    expect(delivered).toEqual(["evt-receipt-ok"])
  } finally {
    await session.shutdown()
  }
})

test("a rejected receipt releases the claim and negatively acknowledges without settling", async () => {
  const nats = new FakeNats()
  const receipts: PromiseWithResolvers<void>[] = []
  const delivered: string[] = []
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier: {
        notification(notification) {
          delivered.push(String(notification.eventId))
          const receipt = Promise.withResolvers<void>()
          receipts.push(receipt)
          return Promise.resolve({ taken: "taken" as const, receipt: receipt.promise })
        },
      },
    }),
  )

  try {
    relayed(nats, 1, listenerSend("receipt-fail"))
    await waitFor(async () => receipts.length === 1, "the notification to produce a receipt")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received"])
    assert.ok(receipts[0])
    receipts[0].reject(new Error("transcript row never appeared"))
    await waitFor(async () => nats.repliesOn("_INBOX.1").includes("nak"), "the frame's nak")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "refused:other", "nak"])
    expect(delivered).toEqual(["evt-receipt-fail"])
  } finally {
    await session.shutdown()
  }
})

test("redelivery after a rejected receipt reaches the notifier under the same identity", async () => {
  const nats = new FakeNats()
  const receipts: PromiseWithResolvers<void>[] = []
  const delivered: string[] = []
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      notifier: {
        notification(notification) {
          delivered.push(String(notification.eventId))
          const receipt = Promise.withResolvers<void>()
          receipts.push(receipt)
          return Promise.resolve({ taken: "taken" as const, receipt: receipt.promise })
        },
      },
    }),
  )

  try {
    relayed(nats, 1, listenerSend("receipt-retry"))
    await waitFor(async () => receipts.length === 1, "the first notification's receipt")
    assert.ok(receipts[0])
    receipts[0].reject(new Error("transcript row never appeared"))
    await waitFor(async () => nats.repliesOn("_INBOX.1").includes("nak"), "the first frame's nak")

    relayed(nats, 2, listenerSend("receipt-retry"), "ses_claude", 2)
    await waitFor(async () => receipts.length === 2, "the redelivery's receipt")
    assert.ok(receipts[1])
    receipts[1].resolve()
    expect(await nats.settled("_INBOX.2")).toBe("done")
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "refused:other", "nak"])
    expect(delivered).toEqual(["evt-receipt-retry", "evt-receipt-retry"])
  } finally {
    await session.shutdown()
  }
})
