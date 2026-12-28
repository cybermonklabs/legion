import { afterAll, afterEach, beforeAll, expect, jest, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { readFileSync } from "node:fs"
import { appendFile, mkdir, readdir, rename, rm, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { IDEMPOTENCY_KEY_COMMITTED, type SessionAnswer } from "@legion/contracts"
import {
  type DeliveryReplyArgs,
  type DeliveryReplyTarget,
  type RenderInboundResult,
  renderInbound,
} from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchGatewayError,
  DispatchProxyRefusalError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  stillRunningText,
} from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import {
  renderSessionAnswers,
  sessionAnswersAfterTakes,
} from "@legion/envoy-client/session-answers"
import {
  actOnAttempt,
  frameOwnsHandoff,
  resetUserTurnAcceptsForTests,
  STOP_ANSWER_WINDOW_MS,
  stopAnswerOwed,
  USER_TURN_ACCEPT_TIMEOUT_MS,
  UserTurnAcceptanceUnresolvedError,
} from "@legion/pi-shared/accept-user-turn"
import {
  INTERRUPTED_COMMAND_REPLY,
  MOVED_COMMAND_REFUSAL,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import {
  HOST_STOPPED,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_URL_BASE,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModConfigRow,
  type ModEffort,
  type ModEvent,
  type ModRequestsBody,
  RECOVERY_MARKER_PREFIX,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import type { CannotTellCause } from "../src/attempt-record"
import type { StopQueueMark } from "../src/claude-stop"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  ROW_SYNC_WAIT_MS,
  type TranscriptClock,
  TranscriptRowMissingError,
} from "../src/claude-transcript"
import { codexCommandRefusal, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelDelivery,
  type ChannelDeliveryPath,
  type ChannelNotifier,
  createChannelDelivery,
} from "../src/envoy-channel-server"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import {
  InboxNotTakenError,
  type InboxReceiptsHost,
  type InboxRows,
  InboxUnansweredError,
  refusal,
} from "../src/legion-inbox"
import {
  ModRequestFailedError,
  ModRequestNotSentError,
  ModRequestUnansweredError,
  startModLink,
} from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TmuxPaneInput } from "../src/session-title"
import {
  readTakenMessages,
  recordTakenMessage,
  type TakenMessage,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"
import {
  AWAITED_ROWS_MAX,
  acceptLanded,
  bridgeWithdrewReply,
  commandPrintedNothing,
  commandStillRunning,
  createUserTurnRouter,
  GIVEN_UP_REPLIES,
  HANDOFF_ROUTE_RECHECK_MS,
  modelNotSet,
  modelPicked,
  NATIVE_WRITE_REFUSED_REPLY,
  NATIVE_WRITE_UNKNOWN_REPLY,
  recoverCommandReplies,
  recoveryEndedLine,
  recoveryQueuedLine,
  STOP_WITHDREW_SEND,
  takeWithdrawn,
  thinkingPicked,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import {
  type RecordTurnState,
  readUserTurnState,
  UNKNOWN_SEND_BOUND_MS,
  type UnreadNativeRows,
  type UserTurnStateFile,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { openDelivery, settled, waitFor } from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { type PendingAnswer, pendingAnswer } from "./fake-mod"
import { personPostFrame } from "./dispatch-frames"
import { modSocketScratch } from "./mod-socket-scratch"
import { recordedTakes } from "./recorded-takes"

afterEach(resetUserTurnAcceptsForTests)

const SESSION = "ses_claude"
const DIRECT = `notifications.agent.${SESSION}`
let admissionHome: string | undefined
beforeAll(async () => {
  admissionHome = await modSocketScratch("admission-")
})
afterAll(async () => {
  if (admissionHome !== undefined) await rm(admissionHome, { recursive: true, force: true })
})
const turnDirectory = temporaryDirectories("claude-envoy-turns")
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const MESSAGE_ATTEMPT_1_ROW = "33333333-3333-4333-8333-333333333332"
const receiptDirectories = temporaryDirectories("claude-native-receipts")
const REPLY_URL = `https://dispatch.test/api/v1/messages/${MESSAGE}/reply`
const REPLY_LANDED = new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", REPLY_URL)
const PICTURE = `dispatch://agent/${SESSION}/artifact/blue-png@v1`
const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2])

function personSends(
  body: string,
  overrides: {
    readonly mode?: "aside" | "steer" | "btw"
    readonly attempt?: number
    readonly eventId?: string | null
    readonly messageId?: string
    readonly id?: string
  } = {},
): string {
  const id = overrides.id ?? overrides.messageId ?? MESSAGE
  return JSON.stringify({
    ...(overrides.eventId === null ? {} : { event_id: overrides.eventId ?? "evt-send" }),
    source: "dispatch",
    source_event_id: "src-send",
    topic: DIRECT,
    dedupe_key: `agent.${SESSION}.${id}:${overrides.mode ?? "steer"}`,
    issued_at: 1_760_000_000_000,
    payload_summary: body,
    payload: JSON.stringify({
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "alice", kind: "user" },
          body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt: overrides.attempt ?? 1, mode: overrides.mode ?? "steer" },
    }),
    trace_id: "trace-send",
  })
}

type Answer<N extends ModCallName> = (
  args: ModCallArguments[N],
) => ModCallResults[N] | Promise<ModCallResults[N]>

interface FakeModLink {
  connected(): boolean
  request<N extends ModCallName>(
    call: N,
    args: ModCallArguments[N],
    options?: { readonly timeoutMs?: number },
  ): Promise<ModCallResults[N]>
}

interface FakeMod {
  readonly calls: readonly { readonly call: ModCallName; readonly args: unknown }[]
  readonly link: FakeModLink
  madeOf<N extends ModCallName>(call: N): ModCallArguments[N][]
}

function fakeMod(answers: { [N in ModCallName]?: Answer<N> } = {}): FakeMod {
  const calls: { call: ModCallName; args: unknown }[] = []
  return {
    calls,
    link: {
      connected: () => true,
      request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
      ): Promise<ModCallResults[N]> {
        calls.push({ call, args })
        const answer = answers[call]
        if (answer === undefined) return Promise.reject(new Error(`no answer for ${call}`))
        return Promise.resolve(answer(args))
      },
    },
    madeOf: <N extends ModCallName>(call: N): ModCallArguments[N][] =>
      calls.filter((made) => made.call === call).map((made) => made.args as ModCallArguments[N]),
  }
}

interface Harness {
  readonly recover: () => Promise<void>
  readonly nativeRouter: UserTurnRouter
  readonly router: Pick<UserTurnRouter, "prepare" | "idle"> & {
    route(rendered: RenderInboundResult): Promise<boolean | "withdrawn" | "refused" | "waits">
  }
  readonly close: () => Promise<void>
  readonly session: ModSession
  readonly state: RecordTurnState
  readonly stateFile: string
  readonly directory: string
  readonly replies: ({ readonly delivery: DeliveryReplyTarget } & DeliveryReplyArgs)[]
  readonly replySessions: (string | undefined)[]
  readonly order: string[]
  readonly accepts: { readonly id: string; readonly attempt: number }[]
  readonly handoffs: string[]
  readonly takes: { readonly id: string; readonly attempt: number }[]
  readonly dispatchBounds: number[]
  readonly observe: (event: ModEvent) => void
  readonly warnings: string[]
  readonly logs: string[]
}

function withoutHandoffRecords(logs: readonly string[]): string[] {
  return logs.filter((line) => !line.startsWith("recorded the handoff"))
}

async function harness(input: {
  readonly link: FakeModLink
  readonly sessionId?: () => string
  readonly pane?: TmuxPaneInput
  readonly accept?: (id: string, attempt: number) => unknown
  readonly dispatch?: () => Promise<DispatchClient | undefined>
  readonly inbox?: NonNullable<UserTurnRouterOptions["inbox"]>["notification"]
  readonly inboxRows?: InboxRows
  readonly commandWaitingMs?: number
  readonly commandOutputMs?: number
  readonly commandEchoMs?: number
  readonly directory?: string
  readonly repliesLand?: boolean
  readonly repliesFail?: Error
  readonly replied?: () => void
  readonly posting?: (result: { readonly body?: string; readonly error?: string }) => void
  readonly replying?: (index: number) => Promise<void>
  readonly beforeReply?: () => Promise<void>
  readonly recordTakes?: boolean
  readonly taken?: UserTurnRouterOptions["taken"]
  readonly servesPicture?: boolean
  readonly now?: () => number
  readonly rowSync?: NativeRowSync
  readonly nativeRows?: ReadonlySet<string> | UnreadNativeRows
  readonly stopsSettled?: () => Promise<void>
  readonly retryAfter?: UserTurnRouterOptions["retryAfter"]
}): Promise<Harness> {
  const directory = input.directory ?? turnDirectory()
  const stateFile = userTurnStateFile(directory, SESSION)
  const state = userTurnState(
    stateFile,
    await readUserTurnState(stateFile),
    input.now,
    input.nativeRows,
    input.rowSync,
  )
  const replies: Harness["replies"] = []
  const replySessions: Harness["replySessions"] = []
  const order: string[] = []
  const accepts: { id: string; attempt: number }[] = []
  const handoffs: string[] = []
  const takes: { id: string; attempt: number }[] = []
  const dispatchBounds: number[] = []
  const warnings: string[] = []
  const logs: string[] = []
  const session = modSession({
    link: input.link,
    ...(input.pane === undefined ? {} : { pane: input.pane }),
    warn: () => undefined,
    ...(input.commandEchoMs === undefined ? {} : { commandEchoMs: input.commandEchoMs }),
    ...(input.commandOutputMs === undefined ? {} : { commandOutputMs: input.commandOutputMs }),
  })
  const router = createUserTurnRouter({
    taken:
      input.taken ??
      (async (take) => {
        if (!input.recordTakes) return
        await recordTakenMessage(directory, take).catch((error) => warnings.push(String(error)))
      }),
    dispatch: async (ms) => {
      dispatchBounds.push(ms)
      const fallback = {
        acceptMessageDelivery: async (id: string, attempt: number) => {
          accepts.push({ id, attempt })
          if (input.accept === undefined) return { message_id: id, body: "", delivery: "steer" }
          return input.accept(id, attempt)
        },
        acceptCommentDelivery: async (id: string, attempt: number) => {
          takes.push({ id, attempt })
          const answer =
            input.accept === undefined ? { body: "", delivery: "steer" } : input.accept(id, attempt)
          return typeof answer === "object" && answer !== null
            ? { ...answer, message_id: undefined, comment_id: id }
            : answer
        },
        ...(input.servesPicture === true
          ? {
              getAgentArtifact: async () => ({
                id: "pic-1",
                name: "blue.png",
                kind: "image",
                versions: [{ number: 1, mime: "image/png", size: PNG.length }],
              }),
              fileVersion: async () => ({ mime: "image/png", bytes: PNG }),
            }
          : {}),
      } as unknown as DispatchClient
      return withHandoffRoutes(input.dispatch === undefined ? fallback : await input.dispatch(), handoffs)
    },
    effortPicked: (effort) => order.push(`picked:${effort}`),
    refreshSettings: () => order.push("refresh"),
    reply: async (delivery, result, acceptingSessionId) => {
      await input.beforeReply?.()
      order.push(`reply:${result.body ?? result.error ?? ""}`)
      replies.push({ delivery, ...result })
      replySessions.push(acceptingSessionId)
      input.replied?.()
      input.posting?.(result)
      await input.replying?.(replies.length - 1)
      if (input.repliesLand === true) {
        throw REPLY_LANDED
      }
      if (input.repliesFail !== undefined) {
        throw input.repliesFail
      }
      return undefined
    },
    session,
    sessionId: input.sessionId ?? (() => SESSION),
    state,
    warn: (text) => {
      warnings.push(text)
    },
    log: (text) => {
      logs.push(text)
    },
    ...(input.commandWaitingMs === undefined ? {} : { commandWaitingMs: input.commandWaitingMs }),
    ...(input.stopsSettled === undefined ? {} : { stopsSettled: input.stopsSettled }),
    ...(input.retryAfter === undefined ? {} : { retryAfter: input.retryAfter }),
    ...(input.inbox === undefined
      ? {}
      : { inbox: { notification: input.inbox, rows: input.inboxRows ?? "attempt" } }),
  })
  return {
    recover: () => router.recover(),
    nativeRouter: router,
    accepts,
    handoffs,
    takes,
    dispatchBounds,
    close: () => router.idle(),
    directory,
    observe: (event) => {
      session.observe(event)
      router.observe(event)
    },
    order,
    replies,
    replySessions,
    router: {
      idle: router.idle,
      async route(rendered) {
        const write = await router.prepare(
          rendered,
          () => undefined,
          () => undefined,
        )
        if (write === undefined) return false
        const outcome = await write.handoff()
        if (typeof outcome === "object") return "settlement" in outcome ? "waits" : "withdrawn"
        return outcome === "withdrawn" || outcome === "refused" ? outcome : true
      },
    },
    session,
    state,
    stateFile,
    warnings,
    logs,
  }
}

function accepted(body: string) {
  return { message_id: MESSAGE, body, delivery: "steer" }
}

function frame(raw: string) {
  return renderInbound(raw, SESSION, DIRECT)
}

function commandRow(text: string, uuid: string): ModEvent {
  return {
    door: "command",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "user", type: "user" },
    origin: { kind: "engine" },
    uuid,
  }
}

function commandEcho(name: string, args: string): ModEvent {
  const text = [
    `<command-name>/${name}</command-name>`,
    `            <command-message>${name}</command-message>`,
    `            <command-args>${args}</command-args>`,
  ].join("\n")
  return commandRow(text, `row-echo-${name}`)
}

function commandOutput(text: string): ModEvent {
  return commandRow(`<local-command-stdout>${text}</local-command-stdout>`, "row-stdout")
}

const commandReplies = JSON.parse(
  readFileSync(
    new URL("../../contracts/fixtures/command-reply-outcomes.json", import.meta.url),
    "utf8",
  ),
) as readonly {
  name: string
  source: "pi" | "claude" | "plugin"
  line: string
  reply: string
  outcome: "ran" | "refused" | "not_sent" | "not_known"
  pi?: string
  mod?: unknown
  claude?: "command" | "model" | "effort" | "silent" | "prompt"
  claudeEffortOutcome?: "ran" | "refused"
}[]

for (const row of commandReplies) {
  if ([row.pi, row.mod, row.claude].filter((producer) => producer !== undefined).length !== 1) {
    throw new Error(`Shared command reply "${row.name}" must name exactly one producer`)
  }
  if (row.claude !== undefined) {
    test(`answers shared Claude command reply fixture: ${row.name}`, async () => {
      const mod = fakeMod({
        "command.run": () => ({ text: row.claude === "silent" ? "" : row.reply }),
        "config.set": (args) => ({ value: args.value }),
        "set-effort": (args) => ({ effort: args.effort }),
        "session.message": () => ({ as: "prompt" }),
      })
      const session = await harness({ link: mod.link, accept: () => accepted(row.line) })
      try {
        expect(await session.router.route(frame(personSends(row.line)))).toBe(true)
        if (row.claude === "prompt") {
          expect(mod.madeOf("session.message")).toHaveLength(1)
          expect(mod.madeOf("command.run")).toEqual([])
          expect(session.replies).toEqual([])
          return
        }
        if (row.claude === "silent") {
          await waitFor(async () => mod.madeOf("command.run").length === 1, "the silent command")
          session.observe(commandEcho("new", ""))
          session.observe(commandOutput(""))
        }
        await waitFor(async () => session.replies.length === 1, "the captured command's reply")
        expect(session.replies[0]).toMatchObject({
          body: row.reply,
          command_outcome: row.outcome,
          followUp: false,
        })
        expect(session.replySessions).toEqual([SESSION])
        if (row.claude === "model") {
          expect(mod.madeOf("config.set")).toEqual([
            { key: "model", value: row.line.slice("/model ".length) },
          ])
          expect(mod.madeOf("command.run")).toEqual([])
        } else if (row.claude === "effort") {
          const effort = row.line.slice("/effort ".length) as ModEffort
          expect(mod.madeOf("set-effort")).toEqual([{ effort }])
          expect(mod.madeOf("command.run")).toEqual([])
        } else {
          const [command = "", ...args] = row.line.slice(1).split(" ")
          expect(mod.madeOf("command.run")).toEqual([
            {
              command,
              ...(args.length === 0 ? {} : { args: args.join(" ") }),
              token: expect.any(String),
            },
          ])
        }
      } finally {
        await session.close()
      }
    })
  }

  if (row.source === "plugin" || row.reply === "") continue
  test(`matches captured effort reply corpus: ${row.name}`, async () => {
    const mod = fakeMod({ "command.run": () => ({ text: row.reply }) })
    const session = await harness({ link: mod.link, accept: () => accepted("/effort bogus") })
    try {
      await session.router.route(frame(personSends("/effort bogus")))
      await waitFor(async () => session.replies.length === 1, "the effort reply's outcome")
      expect(session.replies[0]).toMatchObject({
        body: row.reply,
        command_outcome: row.claudeEffortOutcome ?? "ran",
      })
    } finally {
      await session.close()
    }
  })
}

for (const line of ["/cost", "/effort:bogus"]) {
  test(`does not apply Claude effort refusal words to ${line}`, async () => {
    const output = "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto"
    const mod = fakeMod({ "command.run": () => ({ text: output }) })
    const session = await harness({ link: mod.link, accept: () => accepted(line) })
    try {
      await session.router.route(frame(personSends(line)))
      await waitFor(async () => session.replies.length === 1, "the other command's reply")
      expect(session.replies[0]).toMatchObject({ body: output, command_outcome: "ran" })
    } finally {
      await session.close()
    }
  })
}

test("a Send becomes the person's own message only once Dispatch has accepted that attempt", async () => {
  const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
  const session = await harness({ link: mod.link, accept: () => accepted("ship it") })
  try {
    const took = await session.router.route(frame(personSends("ship it")))

    expect(took).toBe(true)
    expect(session.accepts).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(session.dispatchBounds).toEqual([10_000])
    expect(mod.madeOf("session.message")).toEqual([
      {
        content: [{ type: "text", text: "ship it" }],
        eventId: "evt-send",
        message: { kind: "person", messageId: MESSAGE, attempt: 1, text: "ship it" },
      },
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

for (const refusal of [
  "no Dispatch",
  "a closed recipient",
  "a recipient move during configuration",
  "a recipient move before the first POST",
] as const) {
  test(`a card after ${refusal} keeps no receipt reservation when Dispatch becomes available`, async () => {
    let available = refusal !== "no Dispatch"
    let recipientOpen = refusal !== "a closed recipient"
    let refusing = true
    const requests: string[] = []
    const mod = fakeMod()
    const client = {
      acceptMessageDelivery: async (
        ...args: Parameters<DispatchClient["acceptMessageDelivery"]>
      ) => {
        if (refusing && refusal === "a recipient move before the first POST") recipientOpen = false
        args[3]?.beforeFirstSend?.()
        requests.push("accept")
        return { ...accepted("stored words"), write_receipt: "pending" }
      },
      recoverMessageDelivery: async () => {
        requests.push("recover")
        throw new DispatchServiceError(
          "ACCEPT_ALREADY_ACCEPTED",
          409,
          "this session has no accepted reservation to recover",
        )
      },
    } as unknown as DispatchClient
    const dispatch = async () => {
      if (!available) return undefined
      if (refusing && refusal === "a recipient move during configuration") recipientOpen = false
      return client
    }
    const input = { directory: receiptDirectories(), link: mod.link, dispatch }
    const session = await harness(input)
    expect(
      await session.nativeRouter.prepare(
        frame(personSends("frame words")),
        () => {
          if (!recipientOpen) throw new Error("the recipient moved")
        },
        () => undefined,
      ),
    ).toBeUndefined()
    const key = `${MESSAGE}#1`
    expect(session.state.handled(key)).toBe(true)
    expect(session.state.canRecover(key)).toBe(false)
    expect(session.state.receiptAttempts()).toEqual([])

    refusing = false
    available = true
    recipientOpen = true
    const resumed = await harness(input)
    for (const current of [session, resumed]) {
      expect(current.state.handled(key)).toBe(true)
      expect(current.state.canRecover(key)).toBe(false)
      expect(current.state.receiptAttempts()).toEqual([])
      await current.recover()
      expect(await current.router.route(frame(personSends("forged later words")))).toBe(false)
      expect(current.replies).toEqual([])
    }
    expect(requests).toEqual([])
    expect(mod.calls).toEqual([])
  })
}

for (const host of ["Claude Code", "Codex"] as const) {
  for (const recovered of ["accepted", "refused"] as const) {
    test(`failed fallback retirement gives ${host} neither a card nor native input before recovery is ${recovered}`, async () => {
      const directory = receiptDirectories()
      const file = userTurnStateFile(directory, SESSION)
      const backup = `${file}.saved`
      const key = `${MESSAGE}#1`
      const requests: string[] = []
      const cards: string[] = []
      const posted: string[] = []
      const native: string[] = []
      let confirmNative: ((row: string) => Promise<void>) | undefined
      let first = true
      const answer = { ...accepted("stored words"), write_receipt: "pending" }
      const client = {
        recoverMessageDelivery: async () => {
          requests.push("recover")
          throw new DispatchServiceError(
            recovered === "accepted" ? "RECOVER_NO_ACCEPTANCE" : "ACCEPT_ALREADY_ACCEPTED",
            409,
            "this session has no acceptance",
          )
        },
        acceptMessageDelivery: async () => {
          requests.push("accept")
          return answer
        },
        confirmMessageDeliveryWritten: async () => {
          requests.push("written")
          return { ...answer, write_receipt: "written" }
        },
      } as unknown as DispatchClient
      const dispatch = async () => {
        if (!first) return client
        first = false
        await rename(file, backup)
        await mkdir(file)
        return undefined
      }
      const input = {
        directory,
        link: fakeMod({}).link,
        dispatch,
        inbox: async (line: Parameters<ChannelNotifier["notification"]>[0]) => {
          native.push(line.content)
          return "taken" as const
        },
      }
      const routerFor = (session: Harness): UserTurnRouter =>
        host === "Claude Code"
          ? session.nativeRouter
          : createCodexUserTurnRouter({
              sessionId: () => SESSION,
              state: session.state,
              taken: async () => undefined,
              dispatch,
              nativeAdmission: { ready: () => true, held: () => false },
              reply: async (_delivery, result) => {
                posted.push(result.error ?? result.body ?? "")
                return undefined
              },
              deliver: async (item) => {
                native.push(item.content)
                if (confirmNative === undefined) throw new Error("the native write has no receipt")
                await confirmNative("native-row")
              },
              expect: (_text, _id, receipt) => {
                if (receipt.receipt === "unwritten") confirmNative = receipt.confirmWrite
              },
              ask: async () => {
                throw new Error("a plain Send has no side question")
              },
              warn: (line) => session.warnings.push(line),
            })
      const session = await harness(input)
      const router = routerFor(session)
      const channel = paneChannel({ ...session, nativeRouter: router }, cards, posted)
      let outcome: unknown
      try {
        outcome = await sendOf(channel).catch((error: unknown) => error)
      } finally {
        await rm(file, { recursive: true })
        await rename(backup, file)
      }
      expect(outcome).toBeInstanceOf(UserTurnAcceptanceUnresolvedError)
      expect(cards).toEqual([])
      expect(native).toEqual([])
      expect(posted).toEqual([])
      expect(requests).toEqual([])
      expect(session.state.canRecover(key)).toBe(true)
      expect((await readUserTurnState(file)).receipt_states).toEqual([[key, "reserved"]])

      await sendOf(channel)
      await router.recover()
      const resumed = await harness(input)
      const resumedRouter = routerFor(resumed)
      await resumedRouter.recover()
      expect(session.state.receiptAttempts()).toEqual([])
      expect(resumed.state.receiptAttempts()).toEqual([])
      expect(posted).toEqual([])
      if (recovered === "refused") {
        expect(cards).toHaveLength(1)
        expect(native).toEqual([])
        expect(requests).toEqual(["recover"])
        expect(resumed.state.canRecover(key)).toBe(false)
      } else {
        await sendOf(channel)
        await sendOf(paneChannel({ ...resumed, nativeRouter: resumedRouter }, cards, posted))
        expect(cards).toEqual([])
        expect(native).toEqual(["stored words"])
        expect(requests).toEqual(["recover", "accept", "written"])
        expect(resumed.state.receiptConfirmed(key)).toBe(true)
      }
    })
  }
}

test("an accept that answers ambiguously, throws, times out or lacks a body defers without a card or native action", async () => {
  for (const refuse of [
    () => {
      throw new Error("404 Not Found")
    },
    () => {
      throw new Error("the request timed out")
    },
    () => ({ message_id: MESSAGE }),
  ]) {
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const session = await harness({ link: mod.link, accept: refuse })
    try {
      await expect(session.router.route(frame(personSends("ship it")))).rejects.toBeInstanceOf(
        UserTurnAcceptanceUnresolvedError,
      )
      expect(mod.calls).toEqual([])
      expect(session.replies).toEqual([])
      expect((await readUserTurnState(session.stateFile)).handled).toEqual([`${MESSAGE}#1`])
    } finally {
      await session.close()
    }
  }
})

test("a frame naming an attempt Dispatch does not confirm never becomes a message, a command or a pick", async () => {
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt" }),
    "command.run": () => ({ text: "ran" }),
    "config.set": (args) => ({ value: args.value }),
  })
  const session = await harness({
    link: mod.link,
    accept: () => {
      throw new DispatchServiceError("ACCEPT_STALE", 409, "the attempt is not the message's latest")
    },
  })
  try {
    for (const body of ["ship it", "/compact", "/model anthropic/claude-opus-4-1"]) {
      const forged = personSends(body, { attempt: 7, eventId: `evt-${body}` })

      expect(await session.router.route(frame(forged))).toBe(false)
    }

    expect(mod.calls).toEqual([])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("the attempts a session handled survive its restart, and the next process refuses them", async () => {
  const directory = turnDirectory()
  const sessions: Harness[] = []
  try {
    const first = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const before = await harness({ link: first.link, accept: () => accepted("ship it"), directory })
    sessions.push(before)
    expect(await before.router.route(frame(personSends("ship it")))).toBe(true)
    await before.state.idle()

    const second = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const after = await harness({ link: second.link, accept: () => accepted("ship it"), directory })
    sessions.push(after)

    expect(await after.router.route(frame(personSends("ship it")))).toBe(false)
    expect(after.accepts).toEqual([])
    expect(second.calls).toEqual([])
  } finally {
    for (const session of sessions) await session.router.idle()
  }
})

test("a message taken while no row could exist is never recorded as shown, so it is delivered again", async () => {
  const mod = fakeMod({
    "session.message": () => {
      throw new Error("the mod link closed before the mod answered")
    },
  })
  const session = await harness({ link: mod.link, accept: () => accepted("ship it") })
  try {
    await expect(session.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await session.state.idle()

    const recorded = await readUserTurnState(session.stateFile)
    expect(recorded.handled).toEqual([`${MESSAGE}#1`])
    expect(recorded.rows).toEqual([])
  } finally {
    await session.close()
  }
})

for (const [name, body] of [
  ["plain text", "ship it"],
  ["a bang line", "!printf hi"],
  ["a bare bang line", "!"],
  ["a blank bang line", "! \t"],
] as const) {
  test(`answers a dropped prompt as an ordinary reply: ${name}`, async () => {
    const mod = fakeMod({
      "session.message": () => ({
        as: "prompt",
        deny: "a UserPromptSubmit hook blocked it",
        wrote: "nothing",
      }),
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted(body),
      recordTakes: true,
    })
    try {
      expect(await session.router.route(frame(personSends(body)))).toBe(true)
      await waitFor(async () => session.replies.length === 1, "the reply naming the failure")
      await session.state.idle()

      expect(session.replies[0]?.body).toBe(
        "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
      )
      expect(session.replies[0]).not.toHaveProperty("command_outcome")
      expect(session.replySessions).toEqual([undefined])
      expect(mod.madeOf("session.message")).toHaveLength(1)
      expect(mod.madeOf("command.run")).toEqual([])
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
      expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
    } finally {
      await session.close()
    }
  })
}

for (const failure of ["composer refusal", "dropped prompt"] as const) {
  for (const repliesLand of [false, true]) {
    test(`a Stop does not withdraw a plain Send after its ${failure} reply posts${repliesLand ? " without an answer copy" : ""}`, async () => {
      const key = `${MESSAGE}#1`
      const posting = Promise.withResolvers<void>()
      const release = Promise.withResolvers<void>()
      const mod = fakeMod({
        "session.message": () => ({
          as: "prompt",
          deny:
            failure === "composer refusal" ? HOST_STOPPED : "a UserPromptSubmit hook blocked it",
          wrote: "nothing",
        }),
      })
      const session = await harness({
        directory: receiptDirectories(),
        link: mod.link,
        accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
        ...(failure === "composer refusal"
          ? {
              pane: {
                verify: async () => {
                  throw new Error("the pane went into copy mode")
                },
                key: async () => {
                  throw new Error("no key may be sent")
                },
              },
            }
          : {}),
        repliesLand,
        replying: async () => {
          posting.resolve()
          await release.promise
        },
      })
      const delivery = session.router.route(frame(personSends("ship it")))
      await posting.promise
      const nextOwner = actOnAttempt(key, () => session.state.receiptConfirmed(key))
      try {
        expect(session.state.receiptConfirmed(key)).toBe(false)
      } finally {
        release.resolve()
      }
      expect(await delivery).toBe(failure === "composer refusal" ? "refused" : true)
      const confirmedBeforeOwnerReleased = await nextOwner
      const stop = paneChannel(session, [], []).markWaitingPersonMessages()
      try {
        expect(await stop.ids?.()).toEqual([])
      } finally {
        await stop.finish([])
      }
      expect(confirmedBeforeOwnerReleased).toBe(true)
      expect(session.state.withdrawal(key)).toBeUndefined()
      expect(session.state.receiptAttempts()).toEqual([])
      expect((await readUserTurnState(session.stateFile)).receipt_states).toEqual([
        [key, "confirmed"],
      ])
      expect(session.replies).toHaveLength(1)
      expect(session.replies[0]).toMatchObject(
        failure === "composer refusal"
          ? { error: "the pane went into copy mode", followUp: false }
          : {
              body: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
              followUp: false,
            },
      )
      expect(mod.calls.map(({ call }) => call)).toEqual(["session.message"])
    })
  }
}

test("a dropped prompt's error reply waits for the attempt owner, and a concurrent returned frame neither retries the prompt nor posts a second reply", async () => {
  const key = `${MESSAGE}#1`
  const release = Promise.withResolvers<void>()
  let holding: Promise<void> | undefined
  let stored = false
  const requests: string[] = []
  const mod = fakeMod({
    "session.message": () => {
      holding = actOnAttempt(key, () => release.promise)
      return { as: "prompt", deny: "a UserPromptSubmit hook blocked it", wrote: "nothing" }
    },
  })
  const session = await harness({
    directory: receiptDirectories(),
    link: mod.link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          requests.push("accept")
          return { ...accepted("ship it"), write_receipt: "pending" }
        },
        recoverMessageDelivery: async () => {
          requests.push("recover")
          return { ...accepted("ship it"), write_receipt: "pending", answered: stored }
        },
      }) as unknown as DispatchClient,
    posting: () => {
      stored = true
    },
  })
  expect(await session.router.route(frame(personSends("ship it")))).toBe(true)
  const returned = session.router.route(
    frame(personSends("ship it", { eventId: "returned-dropped-prompt" })),
  )
  try {
    await settled()
    expect(session.replies).toEqual([])
    expect(requests).toEqual(["accept"])
  } finally {
    release.resolve()
    await holding
  }
  expect(await returned).toBe(true)
  await session.recover()
  expect(session.replies).toEqual([
    {
      delivery: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
      body: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
      followUp: false,
    },
  ])
  expect(session.replySessions).toEqual([undefined])
  expect(requests).toEqual(["accept"])
  expect(mod.calls.map(({ call }) => call)).toEqual(["session.message"])
  const saved = await readUserTurnState(session.stateFile)
  expect(saved.rows).toEqual([])
  expect(saved.receipt_states).toEqual([[key, "confirmed"]])
})

test("the body goes to the mod as the person's own message, and its row is recorded", async () => {
  const mod = fakeMod({ "session.message": () => ({ as: "row", uuid: "row-1" }) })
  const session = await harness({ link: mod.link, accept: () => accepted("look at this") })
  try {
    expect(await session.router.route(frame(personSends("look at this")))).toBe(true)

    expect(mod.madeOf("session.message")).toEqual([
      {
        content: [{ type: "text", text: "look at this" }],
        eventId: "evt-send",
        message: { kind: "person", messageId: MESSAGE, attempt: 1, text: "look at this" },
      },
    ])
    expect(session.state.messageOf("row-1")).toBe(MESSAGE)
  } finally {
    await session.close()
  }
})

test("a person's message whose answer was late is one write with the card its resend becomes", async () => {
  const written: ModCallArguments["session.message"][] = []
  const rows = new Map<string, ModCallResults["session.message"]>()
  let late = true
  const link: FakeModLink = {
    connected: () => true,
    request<N extends ModCallName>(call: N, args: ModCallArguments[N]): Promise<ModCallResults[N]> {
      if (call !== "session.message") {
        return Promise.reject(new Error(`the message path made an unexpected mod call: ${call}`))
      }
      const message = args as ModCallArguments["session.message"]
      const recorded = message.eventId === undefined ? undefined : rows.get(message.eventId)
      if (recorded !== undefined) return Promise.resolve(recorded) as Promise<ModCallResults[N]>
      written.push(message)
      const row = { as: "row", uuid: `row-${written.length}` } as const
      if (message.eventId !== undefined) rows.set(message.eventId, row)
      if (!late) return Promise.resolve(row) as Promise<ModCallResults[N]>
      late = false
      return Promise.reject(new Error("the mod did not answer session.message within 30000 ms"))
    },
  }
  const session = await harness({ link, accept: () => accepted("ship it") })
  try {
    const sent = frame(personSends("ship it", { eventId: "evt-late" }))

    await expect(session.router.route(sent)).rejects.toThrow("did not answer")
    expect(await session.router.route(sent)).toBe(false)
    const eventId = sent.envelope?.event_id
    await session.session.show({
      content: [{ text: sent.content, type: "text" }],
      text: sent.content,
      ...(eventId === undefined ? {} : { eventId }),
    })

    expect(written).toHaveLength(1)
    expect(written[0]?.eventId).toBe("evt-late")
    expect(written[0]?.message).toEqual({
      kind: "person",
      messageId: MESSAGE,
      attempt: 1,
      text: "ship it",
    })
  } finally {
    await session.close()
  }
})

test("a terminal session's row of a Send shows it delivered, after a restart too, where the mod named the row, and not where the words alone matched it", async () => {
  const restarted = async (session: Harness): Promise<RecordTurnState> =>
    userTurnState(session.stateFile, await readUserTurnState(session.stateFile))
  const answered = await harness({
    link: fakeMod({ "session.message": () => ({ as: "row", uuid: "row-answered" }) }).link,
    accept: () => accepted("look at this"),
  })
  try {
    expect(await answered.router.route(frame(personSends("look at this")))).toBe(true)
    await answered.router.idle()
    expect(answered.state.deliveredRowLink(MESSAGE)).toBe("identity")
    expect((await restarted(answered)).deliveredRowLink(MESSAGE)).toBe("identity")
    expect((await readUserTurnState(answered.stateFile)).rows).toEqual([
      { row: "row-answered", message_id: MESSAGE, exact: true, attempt: `${MESSAGE}#1` },
    ])
  } finally {
    await answered.close()
  }
  const stamped = await harness({ link: fakeMod().link })
  try {
    stamped.observe({
      kind: "append",
      uuid: "row-card",
      door: "delivery",
      origin: { kind: "plugin", name: "claude-envoy" },
      wrote: "message",
      dispatchMessageId: MESSAGE,
      message: { type: "user", isMeta: true, content: [{ type: "text", text: "a card" }] },
    })
    await stamped.router.idle()
    expect(stamped.state.deliveredRowLink(MESSAGE)).toBe("identity")
    expect((await restarted(stamped)).deliveredRowLink(MESSAGE)).toBe("identity")
  } finally {
    await stamped.close()
  }
  const prompted = await harness({
    link: fakeMod({ "session.message": () => ({ as: "prompt" }) }).link,
    accept: () => accepted("ship it"),
  })
  try {
    expect(await prompted.router.route(frame(personSends("ship it")))).toBe(true)
    prompted.observe({
      kind: "append",
      uuid: "row-prompt",
      door: "prompt",
      origin: { kind: "sdk" },
      message: { type: "user", content: [{ type: "text", text: "ship it" }] },
    })
    await prompted.router.idle()
    expect(prompted.state.messageOf("row-prompt")).toBe(MESSAGE)
    expect(prompted.state.deliveredRowLink(MESSAGE)).toBe("words")
    expect((await restarted(prompted)).deliveredRowLink(MESSAGE)).toBe("words")
    expect((await readUserTurnState(prompted.stateFile)).rows).toEqual([
      { row: "row-prompt", message_id: MESSAGE },
    ])
  } finally {
    await prompted.close()
  }
})

const SAME_WORDS_SECOND = "44444444-4444-4444-8444-444444444444"
const SAME_WORDS_THIRD = "55555555-5555-4555-8555-555555555555"

interface SameWordsSession {
  readonly session: Harness
  readonly mod: FakeMod
  readonly send: (messageId: string) => Promise<boolean | "withdrawn" | "refused">
  readonly append: (uuid: string) => void
  readonly receipts: readonly string[]
  readonly recoveries: readonly string[]
}

async function sameWordsSession(
  answers: readonly Answer<"session.message">[],
  options: {
    readonly directory?: string
    readonly repliesFail?: Error
    readonly rowSync?: NativeRowSync
    readonly nativeRows?: ReadonlySet<string> | UnreadNativeRows
    readonly receiptFails?: () => boolean
    readonly receiptWaits?: () => Promise<void>
    readonly recoveryFails?: () => boolean
    readonly now?: () => number
    readonly taken?: UserTurnRouterOptions["taken"]
    readonly settled?: boolean
    readonly replyReason?: (messageId: string) => string | undefined
    readonly stopsSettled?: () => Promise<void>
  } = {},
): Promise<SameWordsSession> {
  const { directory, repliesFail, rowSync, nativeRows, receiptFails, now, taken, settled } = options
  let writes = 0
  const receipts: string[] = []
  const recoveries: string[] = []
  const mod = fakeMod({
    "session.message": (args) => answers[writes++]?.(args) ?? { as: "prompt" },
  })
  const stored = (id: string) => ({ message_id: id, body: "ship it", delivery: "steer" })
  const accepted = async (id: string): Promise<unknown> => ({
    ...stored(id),
    write_receipt: "pending",
    ...(settled === true ? { answered: true } : {}),
  })
  const session = await harness({
    link: mod.link,
    ...(directory === undefined ? {} : { directory }),
    ...(repliesFail === undefined ? {} : { repliesFail }),
    ...(rowSync === undefined ? {} : { rowSync }),
    ...(nativeRows === undefined ? {} : { nativeRows }),
    ...(now === undefined ? {} : { now }),
    ...(taken === undefined ? {} : { taken }),
    ...(options.stopsSettled === undefined ? {} : { stopsSettled: options.stopsSettled }),
    dispatch: async () =>
      ({
        acceptMessageDelivery: accepted,
        recoverMessageDelivery: async (id: string) => {
          recoveries.push(id)
          if (options.recoveryFails?.() === true) throw new Error("Dispatch is unreachable")
          return {
            ...stored(id),
            write_receipt: "pending",
            ...(settled === true ? { answered: true } : {}),
          }
        },
        confirmMessageDeliveryWritten: async (id: string) => {
          if (options.receiptWaits !== undefined) await options.receiptWaits()
          if (receiptFails?.() === true) throw new Error("Dispatch is unreachable")
          receipts.push(id)
          return { ...stored(id), write_receipt: "written" }
        },
        getMessageThread: async (id: string) => {
          const reason = options.replyReason?.(id)
          return {
            message: {
              id,
              deliveries: [
                {
                  attempt: 1,
                  state: "sent",
                  reply_id: null,
                  accepted_at: "2026-09-30T00:00:00Z",
                  accepted_as: "user_turn",
                  write_receipt: "pending",
                  ...(reason === undefined ? {} : { reply_reason: reason }),
                },
              ],
            },
          }
        },
      }) as unknown as DispatchClient,
  })
  const send = (messageId: string) =>
    session.router.route(frame(personSends("ship it", { messageId, eventId: `evt-${messageId}` })))
  const append = (uuid: string): void =>
    session.observe({
      kind: "append",
      uuid,
      door: "prompt",
      origin: { kind: "sdk" },
      message: { type: "user", content: [{ type: "text", text: "ship it" }] },
    })
  return { session, mod, send, append, receipts, recoveries }
}

test.each([
  ["the first row's append comes first", ["row-first", "row-second"]],
  ["the second row's append comes first", ["row-second", "row-first"]],
] as const)(
  "in a terminal session, a row the mod answered a Send's write with stays that Send's, marked, and another Send of the same words takes only its own row, where %s",
  async (_name, appends) => {
    const { session, send, append } = await sameWordsSession([
      () => ({ as: "row", uuid: "row-first" }),
    ])
    try {
      expect(await send(MESSAGE)).toBe(true)
      expect(await send(SAME_WORDS_SECOND)).toBe(true)
      for (const row of appends) append(row)
      await session.router.idle()
      expect(session.state.messageOf("row-first")).toBe(MESSAGE)
      expect(session.state.messageOf("row-second")).toBe(SAME_WORDS_SECOND)
      expect(session.state.deliveredRowLink(MESSAGE)).toBe("identity")
      expect(session.state.deliveredRowLink(SAME_WORDS_SECOND)).toBe("words")
      const rows = (await readUserTurnState(session.stateFile)).rows
      expect([...rows].sort((a, b) => a.row.localeCompare(b.row))).toEqual([
        { row: "row-first", message_id: MESSAGE, exact: true, attempt: `${MESSAGE}#1` },
        { row: "row-second", message_id: SAME_WORDS_SECOND },
      ])
    } finally {
      await session.close()
    }
  },
)

const NAMES_ITS_ROW = { as: "row", uuid: "row-second" } as const
const REFUSES_THE_ROW = { as: "row", deny: "the session is busy", wrote: "nothing" } as const
const DROPS_THE_PROMPT = {
  as: "prompt",
  deny: "a UserPromptSubmit hook blocked it",
  wrote: "nothing",
} as const

test.each([
  [
    "the answer names the writing Send's row, which came first",
    NAMES_ITS_ROW,
    ["row-second", "row-first"],
    [],
  ],
  [
    "the answer names the writing Send's row, and the waiting Send's row comes after it",
    NAMES_ITS_ROW,
    ["row-second"],
    ["row-first"],
  ],
  ["the session refuses the writing Send's row", REFUSES_THE_ROW, ["row-first"], []],
  ["the session drops the writing Send's prompt", DROPS_THE_PROMPT, ["row-first"], []],
] as const)(
  "in a terminal session, a row of a Send's words that comes while another Send of them writes is held until that write ends, where %s",
  async (_name, end, before, after) => {
    const write = pendingAnswer()
    const { session, mod, send, append, receipts } = await sameWordsSession([
      () => ({ as: "prompt" }),
      write.answer,
    ])
    try {
      expect(await send(MESSAGE)).toBe(true)
      const writing = send(SAME_WORDS_SECOND).catch(() => "rejected")
      await waitFor(async () => mod.madeOf("session.message").length === 2, "the second write")
      for (const row of before) append(row)
      await session.router.idle()
      for (const row of before) expect(session.state.messageOf(row)).toBeUndefined()
      expect(receipts).toEqual([])
      write.settle(end)
      await writing
      for (const row of after) append(row)
      await session.router.idle()
      expect(session.state.messageOf("row-first")).toBe(MESSAGE)
      expect(session.state.deliveredRowLink(MESSAGE)).toBe("words")
      const named = end === NAMES_ITS_ROW
      expect(session.state.messageOf("row-second")).toBe(named ? SAME_WORDS_SECOND : undefined)
      expect(await send(SAME_WORDS_THIRD)).toBe(true)
      append("row-third")
      await session.router.idle()
      expect(session.state.messageOf("row-third")).toBe(SAME_WORDS_THIRD)
      expect([...receipts].sort()).toEqual(
        named ? [MESSAGE, SAME_WORDS_SECOND, SAME_WORDS_THIRD] : [MESSAGE, SAME_WORDS_THIRD],
      )
    } finally {
      await session.close()
    }
  },
)

test.each([
  ["the answer names the writing Send's own row", NAMES_ITS_ROW, undefined, [SAME_WORDS_SECOND]],
  [
    "the answer takes the writing Send as a prompt",
    { as: "prompt" },
    SAME_WORDS_SECOND,
    [SAME_WORDS_SECOND],
  ],
  ["the session refuses the writing Send's row", REFUSES_THE_ROW, undefined, []],
] as const)(
  "in a terminal session, a late row of a Send whose answer was lost, coming while another Send of its words writes, is held, where %s",
  async (_name, end, lateRowOf, posted) => {
    const lost = pendingAnswer()
    const write = pendingAnswer()
    const { session, mod, send, append, receipts } = await sameWordsSession([
      lost.answer,
      write.answer,
    ])
    try {
      const unanswered = send(MESSAGE).catch(() => "rejected")
      lost.lose()
      await unanswered
      const writing = send(SAME_WORDS_SECOND).catch(() => "rejected")
      await waitFor(async () => mod.madeOf("session.message").length === 2, "the second write")
      append("row-first")
      await session.router.idle()
      expect(session.state.messageOf("row-first")).toBeUndefined()
      expect(receipts).toEqual([])
      write.settle(end)
      await writing
      append("row-second")
      await session.router.idle()
      expect(session.state.messageOf("row-first")).toBe(lateRowOf)
      expect(session.state.messageOf("row-second")).toBe(
        end === NAMES_ITS_ROW ? SAME_WORDS_SECOND : undefined,
      )
      expect(receipts).toEqual([...posted])
      expect(await send(SAME_WORDS_THIRD)).toBe(true)
      append("row-third")
      await session.router.idle()
      expect(session.state.messageOf("row-third")).toBe(SAME_WORDS_THIRD)
      expect([...receipts].sort()).toEqual([...posted, SAME_WORDS_THIRD])
    } finally {
      await session.close()
    }
  },
)

test("in a terminal session, a Send's row that comes before the mod takes the Send as a prompt is the Send's once the answer comes", async () => {
  const write = pendingAnswer()
  const { session, mod, send, append, receipts } = await sameWordsSession([write.answer])
  try {
    const writing = send(MESSAGE)
    await waitFor(async () => mod.madeOf("session.message").length === 1, "the write")
    append("row-first")
    await session.router.idle()
    expect(session.state.messageOf("row-first")).toBeUndefined()
    expect(receipts).toEqual([])
    write.settle({ as: "prompt" })
    expect(await writing).toBe(true)
    await session.router.idle()
    expect(session.state.messageOf("row-first")).toBe(MESSAGE)
    expect(session.state.deliveredRowLink(MESSAGE)).toBe("words")
    expect(receipts).toEqual([MESSAGE])
  } finally {
    await session.close()
  }
})

test("in a terminal session, a held row goes to no Send handed over after it came", async () => {
  const lost = pendingAnswer()
  const { session, mod, send, append, receipts } = await sameWordsSession([
    lost.answer,
    () => ({ as: "prompt" }),
  ])
  try {
    const unanswered = send(MESSAGE).catch(() => "rejected")
    await waitFor(async () => mod.madeOf("session.message").length === 1, "the first write")
    append("row-first")
    expect(await send(SAME_WORDS_SECOND)).toBe(true)
    lost.lose()
    await unanswered
    await session.router.idle()
    expect(session.state.messageOf("row-first")).toBeUndefined()
    expect(receipts).toEqual([])
    append("row-second")
    await session.router.idle()
    expect(session.state.messageOf("row-second")).toBe(SAME_WORDS_SECOND)
    expect(receipts).toEqual([SAME_WORDS_SECOND])
  } finally {
    await session.close()
  }
})

test("in a terminal session, the oldest row held past the bound is no Send's, which the log names, and its hold ends", async () => {
  const write = pendingAnswer()
  const { session, mod, send, append, receipts } = await sameWordsSession([write.answer])
  try {
    const writing = send(MESSAGE)
    await waitFor(async () => mod.madeOf("session.message").length === 1, "the write")
    const rows = Array.from({ length: AWAITED_ROWS_MAX + 1 }, (_, index) => `row-${index}`)
    for (const row of rows.slice(0, -1)) append(row)
    let oldestEnded = false
    void session.nativeRouter.heldRow?.("row-0")?.then(() => {
      oldestEnded = true
    })
    append(rows.at(-1) ?? "")
    await Promise.resolve()
    expect(withoutHandoffRecords(session.logs)).toEqual([
      expect.stringMatching(new RegExp(`\\brow-0\\b.*\\b${AWAITED_ROWS_MAX}\\b`)),
    ])
    expect(oldestEnded).toBe(true)
    expect(session.nativeRouter.heldRow?.("row-0")).toBeUndefined()
    for (const row of rows.slice(1)) {
      expect(session.nativeRouter.heldRow?.(row)).toBeInstanceOf(Promise)
    }
    await session.router.idle()
    expect((await readUserTurnState(session.stateFile)).held_links).toEqual(
      rows.slice(1).map((row) => [`${MESSAGE}#1`, row]),
    )
    write.settle({ as: "prompt" })
    expect(await writing).toBe(true)
    await session.router.idle()
    expect(session.state.messageOf("row-0")).toBeUndefined()
    expect(session.state.messageOf("row-1")).toBe(MESSAGE)
    expect(receipts).toEqual([MESSAGE])
    expect((await readUserTurnState(session.stateFile)).held_links).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("in a terminal session, a restart while a row of a writing Send's words is held answers the Send cannot-tell and hands it over no second time", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  first.append("row-first")
  await first.session.close()
  expect(first.session.state.messageOf("row-first")).toBeUndefined()
  const saved = await readUserTurnState(first.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    const outcome = await restarted.send(MESSAGE)
    expect(restarted.mod.madeOf("session.message")).toEqual([])
    expect(outcome).toBe("refused")
    expect(restarted.session.replies).toMatchObject([
      { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" },
    ])
    expect(restarted.receipts).toEqual([])
    expect(restarted.session.state.receiptConfirmed(`${MESSAGE}#1`)).toBe(true)
    expect(await restarted.send(MESSAGE)).toBe(true)
    expect(restarted.mod.madeOf("session.message")).toEqual([])
    expect(restarted.session.replies).toHaveLength(1)
    expect(saved.held_links).toEqual([[`${MESSAGE}#1`, "row-first"]])
  } finally {
    await restarted.session.close()
  }
})

async function writingSession(directory: string): Promise<SameWordsSession> {
  const first = await sameWordsSession([pendingAnswer().answer], { directory })
  void first.send(MESSAGE).catch(() => undefined)
  await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  return first
}

async function heldAtStop(directory: string): Promise<void> {
  const first = await writingSession(directory)
  first.append("row-first")
  await first.session.close()
  resetUserTurnAcceptsForTests()
}

const pastTheBound = (): number => Date.now() + UNKNOWN_SEND_BOUND_MS

function stopChannel(session: Harness, inPane = false): ChannelDeliveryPath {
  return createChannelDelivery({
    identity: new SessionIdentity(SESSION, session.directory),
    notifier: {
      notification: async () => {
        throw new Error("not a card")
      },
    },
    reply: async () => {
      throw new Error("no reply")
    },
    routing: () => ({ router: session.nativeRouter, state: session.state }),
    ...(inPane ? {} : { unreadPersonMessages: async () => [] }),
    stderr: (line) => session.warnings.push(line),
  })
}

test("in a terminal session, a Stop after a restart while a row of a writing Send's words was held leaves that Send alone", async () => {
  const directory = turnDirectory()
  await heldAtStop(directory)
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  const channel = stopChannel(restarted.session)
  try {
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(restarted.session.state.withdrawal(`${MESSAGE}#1`)).toBeUndefined()
    expect(await restarted.send(MESSAGE)).toBe("refused")
    expect(restarted.mod.madeOf("session.message")).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Stop whose mod withdraws no row names nothing of a restored handed Send, nor does a second Stop, and its own row landing after gets one write receipt and one take", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await turnFile(directory, {
    handled: [key],
    receipt_states: [[key, "reserved"]],
    attempts: [{ key, state: "handed" }],
  })
  const { takes, taken } = markedTakes(directory)
  const restarted = await sameWordsSession([], { directory, nativeRows: new Set(), taken })
  const channel = stopChannel(restarted.session)
  try {
    for (let stops = 0; stops < 2; stops++) {
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      expect(await stop.finish([])).toEqual([])
      expect(restarted.session.state.withdrawal(key)).toBeUndefined()
    }
    restarted.append(MESSAGE_ATTEMPT_1_ROW)
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Stop whose mod names a message only for the waiting attempt it was armed with leaves the handed attempt of that message alone", async () => {
  const directory = turnDirectory()
  const handed = `${MESSAGE}#1`
  const waiting = `${MESSAGE}#2`
  await turnFile(directory, {
    handled: [handed, waiting],
    receipt_states: [
      [handed, "reserved"],
      [waiting, "reserved"],
    ],
    attempts: [
      { key: handed, state: "handed" },
      { key: waiting, state: "reserved" },
    ],
  })
  const restarted = await sameWordsSession([], { directory, nativeRows: new Set() })
  const channel = stopChannel(restarted.session)
  try {
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(restarted.session.state.withdrawal(waiting)).toBe("")
    expect(restarted.session.state.withdrawal(handed)).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

function lateAnswer(): {
  readonly answer: Answer<"session.message">
  readonly late: () => void
} {
  const answered = Promise.withResolvers<ModCallResults["session.message"]>()
  void answered.promise.catch(() => undefined)
  return {
    answer: () => answered.promise,
    late: () => answered.reject(new ModRequestUnansweredError("the mod answered late")),
  }
}

test("in a terminal session, a Send whose write the mod answered late stays handed, a Stop names nothing of it, its frame then hands nothing over, and a row of its words gets one write receipt and one take", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { directory, taken })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(live.session.state.withdrawal(key)).toBeUndefined()
    await expect(live.send(MESSAGE)).rejects.toThrow()
    expect(handedOver(live)).toEqual([MESSAGE])
    live.append("row-late")
    await live.session.recover()
    await live.session.router.idle()
    expect(live.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Send a Stop covered while the mod wrote it, whose answer was then lost, is never handed over again, and its row of words held meanwhile gets one write receipt and one take", async () => {
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { directory, taken })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    live.append("row-held")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    expect(await live.send(MESSAGE)).toBe(true)
    expect(handedOver(live)).toEqual([MESSAGE])
    await live.session.recover()
    await live.session.router.idle()
    expect(live.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Send a Stop left unknown and a Send of the same words in flight each get their own row, write receipt and take once both rows came, and none before", async () => {
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { directory, taken })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(await live.send(SAME_WORDS_SECOND)).toBe(true)
    await rowOfTheWords(live, "row-first")
    expect(live.receipts).toEqual([])
    expect(takes).toEqual([])
    await rowOfTheWords(live, "row-second")
    await waitFor(async () => live.receipts.length === 2, "both receipts")
    await live.session.recover()
    await live.session.router.idle()
    expect(live.receipts).toEqual([MESSAGE, SAME_WORDS_SECOND])
    expect(takes).toEqual([
      { sessionId: SESSION, messageId: MESSAGE },
      { sessionId: SESSION, messageId: SAME_WORDS_SECOND },
    ])
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
    expect(cannotTellOn(live, SAME_WORDS_SECOND)).toBe(0)
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, the trace of a late Send outside its words group gives its row to no other Send: no take and no write receipt for a Send whose line never ran", async () => {
  const clock = { at: 1_000_000 }
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([() => ({ as: "prompt" }), write.answer], {
    directory,
    taken,
    now: () => clock.at,
  })
  try {
    expect(await live.send(MESSAGE)).toBe(true)
    const sending = live.send(SAME_WORDS_SECOND)
    await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
    await rowOfTheWords(live, "row-of-send-2")
    expect(live.session.state.messageOf("row-of-send-2")).toBeUndefined()
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-of-send-2")).toBeUndefined()
    expect(takes).toEqual([])
    expect(live.receipts).toEqual([])
    clock.at += ROW_SYNC_WAIT_MS
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-of-send-2")).toBeUndefined()
    expect(takes).toEqual([])
    expect(live.receipts).toEqual([])
    expect(live.session.replies).toEqual([])
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Send whose write the mod answered late stays in its words group, so a row of those words goes to another Send only once as many rows came as there are Sends", async () => {
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([() => ({ as: "prompt" }), write.answer], {
    directory,
    taken,
  })
  try {
    expect(await live.send(MESSAGE)).toBe(true)
    const sending = live.send(SAME_WORDS_SECOND)
    await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
    await rowOfTheWords(live, "row-first")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-first")).toBeUndefined()
    expect(live.receipts).toEqual([])
    expect(takes).toEqual([])
    await rowOfTheWords(live, "row-second")
    await waitFor(async () => live.receipts.length === 1, "the first Send's receipt")
    await live.session.recover()
    await live.session.router.idle()
    expect([
      live.session.state.messageOf("row-first"),
      live.session.state.messageOf("row-second"),
    ]).toEqual([MESSAGE, undefined])
    expect(live.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(live.session.replies).toEqual([])
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a group of Sends of the same words with a late Send in it ends at that Send's bound, and its end answers only the Send that awaited a row", async () => {
  const clock = { at: 1_000_000 }
  const write = lateAnswer()
  const live = await sameWordsSession([() => ({ as: "prompt" }), write.answer], {
    now: () => clock.at,
  })
  try {
    expect(await live.send(MESSAGE)).toBe(true)
    const sending = live.send(SAME_WORDS_SECOND)
    await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
    await rowOfTheWords(live, "row-first")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    clock.at += ROW_SYNC_WAIT_MS
    await live.session.recover()
    expect(live.session.replies).toEqual([])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await live.session.recover()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.session.state.record(`${MESSAGE}#1`)).toMatchObject({
      state: "cannot-tell",
      cause: "same-words",
      posted: true,
    })
    expect(live.session.state.record(`${SAME_WORDS_SECOND}#1`)).not.toMatchObject({
      cause: "same-words",
    })
    expect(live.session.state.messageOf("row-first")).toBeUndefined()
    expect(live.receipts).toEqual([])
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a row held for a group with a late Send goes to the other Send of the words, whose write began before it, once the late Send's cannot-tell reply posted at its bound", async () => {
  const clock = { at: 1_000_000 }
  const late = lateAnswer()
  const second = pendingAnswer()
  const live = await sameWordsSession([late.answer, second.answer], { now: () => clock.at })
  try {
    const sendingFirst = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the first write")
    clock.at += 25_000
    const sendingSecond = live.send(SAME_WORDS_SECOND)
    await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
    await rowOfTheWords(live, "row-first")
    late.late()
    await expect(sendingFirst).rejects.toThrow(ModRequestUnansweredError)
    second.settle({ as: "prompt" })
    expect(await sendingSecond).toBe(true)
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-first")).toBeUndefined()
    expect(live.receipts).toEqual([])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS + 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-first")).toBe(SAME_WORDS_SECOND)
    expect(live.receipts).toEqual([SAME_WORDS_SECOND])
    clock.at = 1_000_000 + 25_000 + UNKNOWN_SEND_BOUND_MS
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, SAME_WORDS_SECOND)).toBe(0)
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.receipts).toEqual([SAME_WORDS_SECOND])
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a row held for a group with a late Send goes to no Send once the late Send's cannot-tell reply posted, where the other Send's write began after the row came, and that Send gets its cannot-tell reply at its bound", async () => {
  const clock = { at: 1_000_000 }
  const late = lateAnswer()
  const second = pendingAnswer()
  const live = await sameWordsSession([late.answer, second.answer], { now: () => clock.at })
  try {
    const sendingFirst = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the first write")
    await rowOfTheWords(live, "row-first")
    clock.at += 25_000
    const sendingSecond = live.send(SAME_WORDS_SECOND)
    await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
    late.late()
    await expect(sendingFirst).rejects.toThrow(ModRequestUnansweredError)
    second.settle({ as: "prompt" })
    expect(await sendingSecond).toBe(true)
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS + 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.state.messageOf("row-first")).toBeUndefined()
    expect(live.receipts).toEqual([])
    expect(cannotTellOn(live, SAME_WORDS_SECOND)).toBe(0)
    clock.at = 1_000_000 + 25_000 + UNKNOWN_SEND_BOUND_MS
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, SAME_WORDS_SECOND)).toBe(1)
    expect(live.session.state.messageOf("row-first")).toBeUndefined()
    expect(live.receipts).toEqual([])
  } finally {
    await live.session.close()
  }
})

test("in a Legion pane beside a released bridge, a Send whose line the bridge left unanswered stays in its words group, so a row of those words goes to another Send only once as many rows came as there are Sends", async () => {
  const lines: (string | undefined)[] = []
  const unanswered = Promise.withResolvers<never>()
  void unanswered.promise.catch(() => undefined)
  const live = await harness({
    link: fakeMod({}).link,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line.messageId)
      return line.messageId === MESSAGE ? ("taken" as const) : unanswered.promise
    },
    inboxRows: "message",
  })
  const send = (messageId: string) =>
    live.router.route(frame(personSends("ship it", { messageId, eventId: `evt-${messageId}` })))
  const rowOfShipIt = async (uuid: string): Promise<void> => {
    live.observe({
      kind: "append",
      uuid,
      door: "prompt",
      origin: { kind: "sdk" },
      message: { type: "user", content: [{ type: "text", text: "ship it" }] },
    })
    await live.router.idle()
    await settled()
  }
  try {
    expect(await send(MESSAGE)).toBe(true)
    const sending = send(SAME_WORDS_SECOND)
    await waitFor(async () => lines.length === 2, "the second line")
    await rowOfShipIt("row-first")
    unanswered.reject(
      new InboxUnansweredError(SAME_WORDS_SECOND, new Error("the bridge's connection ended")),
    )
    await expect(sending).rejects.toThrow(InboxUnansweredError)
    await live.router.idle()
    await settled()
    expect(live.state.messageOf("row-first")).toBeUndefined()
    await rowOfShipIt("row-second")
    expect([live.state.messageOf("row-first"), live.state.messageOf("row-second")]).toEqual([
      MESSAGE,
      undefined,
    ])
    expect(live.state.deliveredRowLink(SAME_WORDS_SECOND)).toBeUndefined()
  } finally {
    await live.close()
  }
})

test("in a terminal session, after a restart a Send handed over before it counts among the Sends of its words, so a later Send of them takes a row only once as many came as there are Sends, and the handed Send takes its own once its frame hands it over again", async () => {
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const first = await writingSession(directory)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, taken })
  try {
    expect(await restarted.send(SAME_WORDS_SECOND)).toBe(true)
    await rowOfTheWords(restarted, "row-first")
    expect(restarted.session.state.messageOf("row-first")).toBeUndefined()
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    expect(await restarted.send(MESSAGE)).toBe(true)
    expect(handedOver(restarted)).toEqual([SAME_WORDS_SECOND, MESSAGE])
    await rowOfTheWords(restarted, "row-second")
    await waitFor(async () => restarted.receipts.length === 2, "both receipts")
    expect(restarted.session.state.messageOf("row-first")).toBe(SAME_WORDS_SECOND)
    expect(restarted.session.state.messageOf("row-second")).toBe(MESSAGE)
    expect([...restarted.receipts].sort()).toEqual([MESSAGE, SAME_WORDS_SECOND].sort())
    expect(takes.map(({ messageId }) => messageId).sort()).toEqual(
      [MESSAGE, SAME_WORDS_SECOND].sort(),
    )
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send a Stop left unknown gets its cannot-tell reply from the first pass past its bound, and none before", async () => {
  let clock = 1_000_000
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { now: () => clock })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
    clock += 2
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(handedOver(live)).toEqual([MESSAGE])
  } finally {
    await live.session.close()
  }
})

test.each([
  ["a Stop covered while the mod wrote it", "covered"],
  ["a Stop left unknown after the mod answered late", "unknown"],
] as const)(
  "in a terminal session, a Send %s is never handed over after a restart, and gets its cannot-tell reply at its bound",
  async (_name, at) => {
    const directory = turnDirectory()
    let clock = 1_000_000
    const write = lateAnswer()
    const first = await sameWordsSession([write.answer], { directory, now: () => clock })
    const sending = first.send(MESSAGE).catch((error: unknown) => error)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
    if (at === "unknown") {
      write.late()
      expect(await sending).toBeInstanceOf(ModRequestUnansweredError)
    }
    const stop = stopChannel(first.session).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    await first.session.close()
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, now: () => clock })
    try {
      await expect(restarted.send(MESSAGE)).rejects.toThrow()
      expect(handedOver(restarted)).toEqual([])
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      clock += UNKNOWN_SEND_BOUND_MS + 1
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
      write.late()
    }
  },
)

test.each<[string, Parameters<typeof recordsFile>[1]]>([
  ["the mod took as a prompt", { state: "prompt-taken" }],
  ["resting on a row of its words", { state: "row-by-words", row: "words-row", named: "words" }],
  ["a held row of its words is linked to", { state: "handed", links: ["held-row"] }],
  [
    "the mod answered with a failure after which it may have written",
    { state: "handed", wrote: "failed" },
  ],
])(
  "in a terminal session, a Send %s before a restart gets its cannot-tell reply at its bound, and none before",
  async (_name, record) => {
    const directory = turnDirectory()
    await recordsFile(directory, { ...record, since: 1_000_000 })
    let clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS - 1
    const restarted = await sameWordsSession([], { directory, now: () => clock })
    try {
      await restarted.session.recover()
      await expect(restarted.send(MESSAGE)).rejects.toThrow()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      clock += 1
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a Legion pane beside a released bridge, a Send handed over before a restart gets its cannot-tell reply at its bound, and none before, from its frame or a pass", async () => {
  const directory = turnDirectory()
  await recordsFile(directory, { state: "handed", since: 1_000_000 })
  let clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS - 1
  const lines: unknown[] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    now: () => clock,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
    inboxRows: "message",
  })
  try {
    await restarted.recover()
    await expect(restarted.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await restarted.router.idle()
    expect(restarted.replies).toEqual([])
    clock += 1
    await restarted.recover()
    await restarted.router.idle()
    expect(restarted.replies.map((reply) => reply.error)).toEqual([NATIVE_WRITE_UNKNOWN_REPLY])
    expect(lines).toEqual([])
  } finally {
    await restarted.close()
  }
})

test.each([["missing"], ["unsynced"], ["conflict"]] as const)(
  "in a terminal session, a Send owed the cannot-tell reply of cause %s gets it at the next pass, before its bound",
  async (cause) => {
    const directory = turnDirectory()
    await recordsFile(directory, { state: "cannot-tell", cause, posted: false, since: 1_000_000 })
    const restarted = await sameWordsSession([], { directory, now: () => 1_000_001 })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a terminal session, each Send of a words group whose rows did not come gets its cannot-tell reply at its own bound, and none before", async () => {
  const clock = { at: 1_000_000 }
  const session = await twoPrompted(clock, 5_000)
  try {
    const pass = async () => {
      await session.session.recover()
      await session.session.router.idle()
    }
    clock.at = 1_005_000 + ROW_SYNC_WAIT_MS
    await pass()
    expect([cannotTellOn(session, MESSAGE), cannotTellOn(session, SAME_WORDS_SECOND)]).toEqual([
      0, 0,
    ])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await pass()
    expect([cannotTellOn(session, MESSAGE), cannotTellOn(session, SAME_WORDS_SECOND)]).toEqual([
      1, 0,
    ])
    clock.at = 1_005_000 + UNKNOWN_SEND_BOUND_MS
    await pass()
    expect([cannotTellOn(session, MESSAGE), cannotTellOn(session, SAME_WORDS_SECOND)]).toEqual([
      1, 1,
    ])
    expect(session.receipts).toEqual([])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a held row goes to the Send of its words still waiting once another leaves the group at its bound with its cannot-tell reply", async () => {
  const clock = { at: 1_000_000 }
  const session = await twoPrompted(clock, 20_000)
  try {
    await rowOfTheWords(session, "row-first")
    expect(session.receipts).toEqual([])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    await session.session.router.idle()
    await settled()
    expect(cannotTellOn(session, MESSAGE)).toBe(1)
    expect(session.session.state.messageOf("row-first")).toBe(SAME_WORDS_SECOND)
    await waitFor(async () => session.receipts.length === 1, "the second Send's receipt")
    expect(session.receipts).toEqual([SAME_WORDS_SECOND])
    clock.at = 1_020_000 + UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    await session.session.router.idle()
    expect(cannotTellOn(session, SAME_WORDS_SECOND)).toBe(0)
    expect(cannotTellOn(session, MESSAGE)).toBe(1)
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a Send of a words group answered cannot-tell with no row leaves the group at its bound, so a later Send of the words takes its own row", async () => {
  const clock = { at: 1_000_000 }
  const session = await sameWordsSession([], {
    now: () => clock.at,
    repliesFail: new Error("Dispatch gave no answer"),
  })
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    await session.session.router.idle()
    expect(session.session.state.record(`${MESSAGE}#1`)).toMatchObject({ state: "cannot-tell" })
    expect(await session.send(SAME_WORDS_SECOND)).toBe(true)
    await rowOfTheWords(session, "row-second")
    expect(session.session.state.messageOf("row-second")).toBe(SAME_WORDS_SECOND)
    await waitFor(async () => session.receipts.length === 1, "the later Send's receipt")
    expect(session.receipts).toEqual([SAME_WORDS_SECOND])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a Send a Stop left unknown in a words group gets its cannot-tell reply only once the group's wait ended, and a later row goes to the Send still waiting", async () => {
  const clock = { at: 1_000_000 }
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { now: () => clock.at })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    clock.at = 1_025_000
    expect(await live.send(SAME_WORDS_SECOND)).toBe(true)
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
    clock.at = 1_025_000 + ROW_SYNC_WAIT_MS
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await rowOfTheWords(live, "row-late")
    expect(live.session.state.messageOf("row-late")).toBe(SAME_WORDS_SECOND)
    expect(cannotTellOn(live, SAME_WORDS_SECOND)).toBe(0)
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Stop's cover of a Send whose mod write never answers gets its cannot-tell reply at the Send's bound while the write is open, and a late prompt answer or a row of its words supersedes nothing", async () => {
  let clock = 1_000_000
  const write = pendingAnswer()
  const live = await sameWordsSession([write.answer], { now: () => clock })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
    clock += 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    write.settle({ as: "prompt" })
    await sending
    await rowOfTheWords(live, "row-late")
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.session.state.messageOf("row-late")).toBeUndefined()
    expect(live.receipts).toEqual([])
    expect(handedOver(live)).toEqual([MESSAGE])
  } finally {
    await live.session.close()
  }
})

test("in a Legion pane beside a released bridge, a Stop's cover of a Send whose line the bridge has not answered gets its cannot-tell reply at the Send's bound while the write is open", async () => {
  let clock = 1_000_000
  const lines: unknown[] = []
  const open = Promise.withResolvers<never>()
  void open.promise.catch(() => undefined)
  const live = await harness({
    link: fakeMod({}).link,
    now: () => clock,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return open.promise
    },
    inboxRows: "message",
  })
  const channel = stopChannel(live, true)
  try {
    void live.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await waitFor(async () => lines.length === 1, "the line to the bridge")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.recover()
    await live.router.idle()
    expect(live.replies).toEqual([])
    clock += 1
    await live.recover()
    await live.router.idle()
    expect(live.replies.map((reply) => reply.error)).toEqual([NATIVE_WRITE_UNKNOWN_REPLY])
    await live.recover()
    await live.router.idle()
    expect(live.replies).toHaveLength(1)
  } finally {
    await live.close()
  }
})

test("in a Legion pane beside a released bridge, Sends of a words group whose lines the bridge has not answered get their cannot-tell replies at their bound while their writes are open", async () => {
  let clock = 1_000_000
  const lines: unknown[] = []
  const open = Promise.withResolvers<never>()
  void open.promise.catch(() => undefined)
  const live = await harness({
    link: fakeMod({}).link,
    now: () => clock,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return open.promise
    },
    inboxRows: "message",
  })
  try {
    for (const [index, messageId] of [MESSAGE, SAME_WORDS_SECOND].entries()) {
      void live.router
        .route(frame(personSends("ship it", { messageId, eventId: `evt-${messageId}` })))
        .catch(() => undefined)
      await waitFor(async () => lines.length === index + 1, "the line to the bridge")
    }
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.recover()
    await live.router.idle()
    expect(live.replies).toEqual([])
    clock += 1
    await live.recover()
    await live.router.idle()
    expect(new Set(live.replies.map((reply) => reply.delivery.id))).toEqual(
      new Set([MESSAGE, SAME_WORDS_SECOND]),
    )
    expect(live.replies.map((reply) => reply.error)).toEqual([
      NATIVE_WRITE_UNKNOWN_REPLY,
      NATIVE_WRITE_UNKNOWN_REPLY,
    ])
  } finally {
    await live.close()
  }
})

test("in a terminal session, a Send a Stop covered while the mod wrote it, a row of whose words was held linked to it before a restart, asks Dispatch to recover and gets the link's cannot-tell reply after it", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const write = pendingAnswer()
  const first = await sameWordsSession([write.answer], { directory })
  void first.send(MESSAGE).catch(() => undefined)
  await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  const stop = stopChannel(first.session).markWaitingPersonMessages()
  expect(await stop.ids?.()).toEqual([])
  expect(await stop.finish([])).toEqual([])
  first.append("row-held")
  await first.session.router.idle()
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "handed",
    links: ["row-held"],
  })
  expect(saved.stop_covered?.map(([covered]) => covered)).toEqual([key])
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    expect(restarted.session.state.record(key)).toMatchObject({
      state: "handed",
      links: ["row-held"],
    })
    await restarted.send(MESSAGE).catch((error: unknown) => error)
    await restarted.session.router.idle()
    expect(restarted.recoveries).toEqual([MESSAGE])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(handedOver(restarted)).toEqual([])
    expect(restarted.session.state.record(key)).toMatchObject({
      state: "cannot-tell",
      cause: "link",
      posted: true,
    })
    const again = stopChannel(restarted.session).markWaitingPersonMessages()
    expect(await again.ids?.()).toEqual([])
    expect(await again.finish([])).toEqual([])
    expect(restarted.session.state.withdrawal(key)).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

test("in a Legion pane beside a released bridge, a Stop whose bridge withdrew a line of a message beside its retry leaves a restored Send whose transcript read failed, with a held row linked to it, handed, and the pass gives it the link's cannot-tell reply", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "message",
  })
  void first.router.route(frame(personSends("ship it"))).catch(() => undefined)
  await waitFor(async () => lines.length === 1, "the line to the bridge")
  first.observe({
    kind: "append",
    uuid: "row-held",
    door: "prompt",
    origin: { kind: "sdk" },
    message: { type: "user", content: [{ type: "text", text: "ship it" }] },
  })
  await first.close()
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "handed",
    links: ["row-held"],
  })
  const again: Parameters<ChannelNotifier["notification"]>[0][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      again.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "message",
    nativeRows: { read: async () => new Set<string>() },
    now: pastTheBound,
  })
  try {
    expect(restarted.state.transcriptUnread(key)).toBe(true)
    void restarted.router
      .route(
        frame(personSends("ship it", { messageId: MESSAGE, attempt: 2, eventId: "evt-retry" })),
      )
      .catch(() => undefined)
    await waitFor(async () => again.length === 1, "the retry's line to the bridge")
    const stop = stopChannel(restarted, true).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(restarted.state.record(key)).toMatchObject({ state: "handed", links: ["row-held"] })
    expect(restarted.state.withdrawal(key)).toBeUndefined()
    await restarted.recover()
    expect(restarted.state.record(key)).toMatchObject({
      state: "cannot-tell",
      cause: "link",
      posted: true,
    })
    const linkReply = [{ delivery: { id: MESSAGE, attempt: 1 }, error: NATIVE_WRITE_UNKNOWN_REPLY }]
    expect(restarted.replies).toMatchObject(linkReply)
    expect(await restarted.router.route(frame(personSends("ship it")))).toBe(true)
    await restarted.router.idle()
    expect(restarted.replies).toMatchObject(linkReply)
    expect(again).toHaveLength(1)
  } finally {
    await restarted.close()
  }
})

const UNLINKED = "99999999-9999-4999-8999-999999999999"

test("in a Legion pane beside a released bridge, a Stop's line says it left a message's restored Sends unknown only where it marked them, not where held rows are linked to them", async () => {
  const said = (id: string): string => (id === MESSAGE ? "ship it" : "other words")
  const stored = (id: string) => ({
    message_id: id,
    body: said(id),
    delivery: "steer",
    write_receipt: "pending",
  })
  const dispatch = async () =>
    ({
      acceptMessageDelivery: async (id: string) => stored(id),
      recoverMessageDelivery: async (id: string) => stored(id),
    }) as unknown as DispatchClient
  const directory = turnDirectory()
  for (const attempt of [1, 2]) {
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const writing = await harness({
      link: fakeMod({}).link,
      directory,
      dispatch,
      inbox: async (line) => {
        lines.push(line)
        return new Promise(() => undefined)
      },
      inboxRows: "message",
    })
    for (const id of [MESSAGE, UNLINKED]) {
      void writing.router
        .route(
          frame(personSends(said(id), { messageId: id, attempt, eventId: `evt-${id}-${attempt}` })),
        )
        .catch(() => undefined)
    }
    await waitFor(async () => lines.length === 2, "both lines to the bridge")
    writing.observe({
      kind: "append",
      uuid: `row-held-${attempt}`,
      door: "prompt",
      origin: { kind: "sdk" },
      message: { type: "user", content: [{ type: "text", text: "ship it" }] },
    })
    await writing.close()
    resetUserTurnAcceptsForTests()
  }
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  const attempts = new Map(saved.attempts?.map((attempt) => [attempt.key, attempt]))
  for (const attempt of [1, 2]) {
    expect(attempts.get(`${MESSAGE}#${attempt}`)).toMatchObject({
      state: "handed",
      links: expect.arrayContaining([`row-held-${attempt}`]),
    })
    expect(attempts.get(`${UNLINKED}#${attempt}`)).toMatchObject({ state: "handed" })
    expect(attempts.get(`${UNLINKED}#${attempt}`)?.links).toBeUndefined()
  }
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch,
    inbox: async () => new Promise(() => undefined),
    inboxRows: "message",
    nativeRows: { read: async () => new Set<string>() },
  })
  try {
    const stop = stopChannel(restarted, true).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([MESSAGE, UNLINKED])).toEqual([])
    for (const attempt of [1, 2]) {
      expect(restarted.state.record(`${MESSAGE}#${attempt}`)).toMatchObject({ state: "handed" })
      expect(restarted.state.record(`${UNLINKED}#${attempt}`)).toMatchObject({
        state: "cannot-tell",
        cause: "unknown",
      })
    }
    const withdrawn = "envoy-channel: the Legion bridge withdrew a line of message"
    const unread =
      "its transcript read failed beside another candidate attempt of the message, whose line this may be\n"
    expect(restarted.warnings.filter((line) => line.startsWith("envoy-channel:"))).toEqual([
      `${withdrawn} ${MESSAGE}, whose unsettled attempt this Stop neither withdraws nor names: ${unread}`,
      `${withdrawn} ${UNLINKED}, whose unsettled attempt this Stop neither withdraws nor names: a Stop left it unknown: ${unread}`,
    ])
  } finally {
    await restarted.close()
  }
})

test("in a Legion pane beside a released bridge, a Send its bridge refused, restored with a failed transcript read, is withdrawn and named by a Stop beside its retry, and gets no cannot-tell reply", async () => {
  let clock = 1_000_000
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async () => {
      throw new Error("the bridge refused the line")
    },
    inboxRows: "message",
    now: () => clock,
  })
  await expect(first.router.route(frame(personSends("ship it")))).rejects.toThrow(
    "the bridge refused the line",
  )
  await first.close()
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "reserved",
    wrote: "refused",
  })
  clock += 1_000
  const again: Parameters<ChannelNotifier["notification"]>[0][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      again.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "message",
    nativeRows: { read: async () => new Set<string>() },
    now: () => clock,
  })
  try {
    expect(restarted.state.transcriptUnread(key)).toBe(true)
    void restarted.router
      .route(
        frame(personSends("ship it", { messageId: MESSAGE, attempt: 2, eventId: "evt-retry" })),
      )
      .catch(() => undefined)
    await waitFor(async () => again.length === 1, "the retry's line to the bridge")
    const stop = stopChannel(restarted, true).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    const named = await stop.finish([MESSAGE])
    expect([...(named ?? [])].sort((a, b) => (a.attempt ?? 0) - (b.attempt ?? 0))).toEqual([
      { id: MESSAGE, attempt: 1 },
      { id: MESSAGE, attempt: 2 },
    ])
    expect(restarted.state.record(key)).toMatchObject({ state: "withdrawn" })
    await restarted.recover()
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await restarted.recover()
    expect(restarted.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY)).toEqual(
      [],
    )
  } finally {
    await restarted.close()
  }
})

test("in a Legion pane, a Send whose write a restart cut and whose next offer the bridge refused, restored with a failed transcript read and left unknown by a Stop beside its retry, gets its cannot-tell reply at its bound from the start its record kept", async () => {
  let clock = 1_000_000
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: () => new Promise(() => undefined),
    inboxRows: "attempt",
    now: () => clock,
  })
  void first.router.route(frame(personSends("ship it"))).catch(() => undefined)
  await waitFor(async () => first.state.record(key)?.state === "handed", "the Send's handed save")
  await first.close()
  resetUserTurnAcceptsForTests()
  clock += 1_000
  const second = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async () => {
      throw new Error("the bridge refused the line")
    },
    inboxRows: "attempt",
    nativeRows: new Set<string>(),
    now: () => clock,
  })
  await expect(
    second.router.route(frame(personSends("ship it", { eventId: "evt-again" }))),
  ).rejects.toThrow("the bridge refused the line")
  await second.close()
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "handed",
    wrote: "failed",
    since: 1_000_000,
  })
  clock += 1_000
  const again: Parameters<ChannelNotifier["notification"]>[0][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      again.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "attempt",
    nativeRows: { read: async () => new Set<string>() },
    now: () => clock,
  })
  const cannotTell = () =>
    restarted.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY)
  try {
    expect(restarted.state.transcriptUnread(key)).toBe(true)
    void restarted.router
      .route(
        frame(personSends("ship it", { messageId: MESSAGE, attempt: 2, eventId: "evt-retry" })),
      )
      .catch(() => undefined)
    await waitFor(async () => again.length === 1, "the retry's line to the bridge")
    const stop = stopChannel(restarted, true).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(restarted.state.record(key)).toMatchObject({
      state: "cannot-tell",
      cause: "unknown",
      posted: false,
    })
    await restarted.recover()
    expect(cannotTell()).toEqual([])
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS - 1
    await restarted.recover()
    expect(cannotTell()).toEqual([])
    clock += 1
    await restarted.recover()
    expect(cannotTell()).toMatchObject([{ delivery: { id: MESSAGE, attempt: 1 } }])
  } finally {
    await restarted.close()
  }
})

const RELEASED_NOT_TAKEN = "Claude Code ended the step without taking the delivery"

const bridgeRefusal = (text: string): Error =>
  refusal(MESSAGE, { ok: false, error: text }, "the line")

test("in a Legion pane beside a released bridge, a Send whose line the bridge answered not taken stays handed, and its frame gives the bridge no second line", async () => {
  const key = `${MESSAGE}#1`
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const live = await harness({
    link: fakeMod({}).link,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      throw bridgeRefusal(RELEASED_NOT_TAKEN)
    },
    inboxRows: "message",
  })
  try {
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(
      RELEASED_NOT_TAKEN,
    )
    expect(live.state.record(key)).toMatchObject({ state: "handed" })
    await live.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await live.router.idle()
    expect(lines).toHaveLength(1)
    expect(live.state.record(key)?.state).not.toBe("reserved")
  } finally {
    await live.close()
  }
})

test.each([
  ["words one character off the not-taken words", `${RELEASED_NOT_TAKEN}.`, "message"],
  [
    "words that hold the not-taken words among others",
    `the bridge: ${RELEASED_NOT_TAKEN}`,
    "message",
  ],
  ["other words", "the bridge refused the line", "message"],
  ["Claude Code's exit", "Claude Code has exited", "message"],
  [
    "the not-taken words, beside a bridge that writes each line under the attempt's own id",
    RELEASED_NOT_TAKEN,
    "attempt",
  ],
] as const)(
  "in a Legion pane, a bridge's refusal in %s puts the record back to reserved, and the frame writes the line again",
  async (_name, text, inboxRows) => {
    const key = `${MESSAGE}#1`
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const live = await harness({
      link: fakeMod({}).link,
      dispatch: pendingReceiptDispatch(),
      inbox: async (line) => {
        lines.push(line)
        throw bridgeRefusal(text)
      },
      inboxRows,
    })
    try {
      await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(text)
      expect(live.state.record(key)).toMatchObject({ state: "reserved", wrote: "refused" })
      await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(text)
      expect(lines).toHaveLength(2)
    } finally {
      await live.close()
    }
  },
)

test("in a Legion pane beside a released bridge, a Send whose line the bridge answered not taken, restored with a pending transcript read, is not withdrawn by a Stop beside its retry", async () => {
  let clock = 1_000_000
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async () => {
      throw bridgeRefusal(RELEASED_NOT_TAKEN)
    },
    inboxRows: "message",
    now: () => clock,
  })
  await expect(first.router.route(frame(personSends("ship it")))).rejects.toThrow(
    RELEASED_NOT_TAKEN,
  )
  await first.close()
  resetUserTurnAcceptsForTests()
  clock += 1_000
  const again: Parameters<ChannelNotifier["notification"]>[0][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      again.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "message",
    nativeRows: { read: async () => new Set<string>() },
    now: () => clock,
  })
  try {
    expect(restarted.state.transcriptUnread(key)).toBe(true)
    void restarted.router
      .route(
        frame(personSends("ship it", { messageId: MESSAGE, attempt: 2, eventId: "evt-retry" })),
      )
      .catch(() => undefined)
    await waitFor(async () => again.length === 1, "the retry's line to the bridge")
    const stop = stopChannel(restarted, true).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(restarted.state.withdrawal(key)).toBeUndefined()
  } finally {
    await restarted.close()
  }
})

const failedWrite =
  (message: string, wrote: "nothing" | "maybe" | undefined): Answer<"session.message"> =>
  () => {
    throw new ModRequestFailedError(message, wrote)
  }

const SUBMIT_THREW = "the mod could not session.message: the engine's submit threw"

test.each([
  ["its engine's submit threw", SUBMIT_THREW, "maybe"],
  [
    "its answer was longer than Claude Code posts",
    "the mod could not session.message: the answer is 4194305 characters, more than the 4194304 Claude Code posts",
    "maybe",
  ],
  ["an older mod's failure names nothing of what it wrote", SUBMIT_THREW, undefined],
] as const)(
  "in a terminal session, a Send whose write the mod failed where %s stays handed, and its frame hands the mod no second write",
  async (_name, message, wrote) => {
    const key = `${MESSAGE}#1`
    const live = await sameWordsSession([failedWrite(message, wrote)])
    try {
      await expect(live.send(MESSAGE)).rejects.toThrow(message)
      expect(live.session.state.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
      await live.send(MESSAGE).catch(() => undefined)
      await live.session.router.idle()
      expect(handedOver(live)).toEqual([MESSAGE])
      expect(live.session.replies.filter((reply) => reply.body !== undefined)).toEqual([])
    } finally {
      await live.session.close()
    }
  },
)

test("in a terminal session, a Send whose write the mod failed after it may have written gets its cannot-tell reply at its bound, and none at its frames or a pass before it", async () => {
  let clock = 1_000_000
  const live = await sameWordsSession([failedWrite(SUBMIT_THREW, "maybe")], { now: () => clock })
  try {
    await expect(live.send(MESSAGE)).rejects.toThrow(SUBMIT_THREW)
    await live.send(MESSAGE).catch(() => undefined)
    await live.session.recover()
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.send(MESSAGE).catch(() => undefined)
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
    clock += 1
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await live.send(MESSAGE).catch(() => undefined)
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(handedOver(live)).toEqual([MESSAGE])
  } finally {
    await live.session.close()
  }
})

async function unansweredThenEnded(directory: string, now: () => number): Promise<void> {
  const write = lateAnswer()
  const first = await sameWordsSession([write.answer], { directory, now })
  try {
    const sending = first.send(MESSAGE)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
}

async function eventIdDropped(directory: string): Promise<void> {
  const file = userTurnStateFile(directory, SESSION)
  const saved = await readUserTurnState(file)
  const attempts = (saved.attempts ?? []).map(({ event_id: _event, ...attempt }) => attempt)
  await writeFile(file, `${JSON.stringify({ ...saved, attempts })}\n`)
}

test("in a terminal session, a Send whose write the mod never answered is handed over again after a plugin restart by a frame of the event id its handed save kept", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  await unansweredThenEnded(directory, () => 1_000_000)
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "handed",
    event_id: `evt-${MESSAGE}`,
  })
  const restarted = await sameWordsSession([], { directory, now: () => 1_000_001 })
  try {
    expect(await restarted.send(MESSAGE)).toBe(true)
    await restarted.session.router.idle()
    expect(handedOver(restarted)).toEqual([MESSAGE])
    expect(restarted.session.replies).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

const UNCOVERED_FRAMES = [
  ["carries no event id", null, true],
  ["carries a new event id", "evt-recovered", true],
  ["comes for a record an earlier release saved with no event id", `evt-${MESSAGE}`, false],
] as const

test.each(UNCOVERED_FRAMES)(
  "in a terminal session, after a plugin restart, a frame that %s of a Send whose write the mod never answered hands nothing over, and the Send gets its cannot-tell reply at its bound, and none before",
  async (_name, eventId, keptEventId) => {
    const directory = turnDirectory()
    await unansweredThenEnded(directory, () => 1_000_000)
    if (!keptEventId) await eventIdDropped(directory)
    let clock = 1_000_001
    const restarted = await sameWordsSession([], { directory, now: () => clock })
    try {
      await expect(
        restarted.session.router.route(
          frame(personSends("ship it", { messageId: MESSAGE, eventId })),
        ),
      ).rejects.toThrow()
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(handedOver(restarted)).toEqual([])
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS - 1
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      clock += 1
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
    }
  },
)

test.each(UNCOVERED_FRAMES)(
  "in a terminal session, after a plugin restart, a frame that %s of a Send whose write the mod never answered hands nothing over, and a row of its words then gets one write receipt and one take",
  async (_name, eventId, keptEventId) => {
    const directory = turnDirectory()
    const { takes, taken } = markedTakes(directory)
    await unansweredThenEnded(directory, () => 1_000_000)
    if (!keptEventId) await eventIdDropped(directory)
    const restarted = await sameWordsSession([], { directory, taken, now: () => 1_000_001 })
    try {
      await expect(
        restarted.session.router.route(
          frame(personSends("ship it", { messageId: MESSAGE, eventId })),
        ),
      ).rejects.toThrow()
      restarted.append("row-late")
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a terminal session, after a plugin restart, a frame of the event id a Send's handed save kept hands nothing over where the mod answered the write with a failure after which it may have written, and the Send gets its cannot-tell reply at its bound", async () => {
  const directory = turnDirectory()
  const first = await sameWordsSession([failedWrite(SUBMIT_THREW, "maybe")], {
    directory,
    now: () => 1_000_000,
  })
  try {
    await expect(first.send(MESSAGE)).rejects.toThrow(SUBMIT_THREW)
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
  let clock = 1_000_001
  const restarted = await sameWordsSession([], { directory, now: () => clock })
  try {
    await expect(restarted.send(MESSAGE)).rejects.toThrow()
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(handedOver(restarted)).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(handedOver(restarted)).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send each of whose writes the mod answered late is handed over no more past its bound, and gets its cannot-tell reply once", async () => {
  const key = `${MESSAGE}#1`
  let clock = 1_000_000
  const writes = [lateAnswer(), lateAnswer()]
  const live = await sameWordsSession(
    writes.map((write) => write.answer),
    { now: () => clock },
  )
  try {
    for (const [index, write] of writes.entries()) {
      const sending = live.send(MESSAGE)
      await waitFor(
        async () => live.mod.madeOf("session.message").length === index + 1,
        "the write",
      )
      write.late()
      await expect(sending).rejects.toThrow(ModRequestUnansweredError)
      clock += 10_000
    }
    expect(live.session.state.record(key)).toMatchObject({ state: "handed", wrote: "unknown" })
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await expect(live.send(MESSAGE)).rejects.toThrow()
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    await live.send(MESSAGE).catch(() => undefined)
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(handedOver(live)).toEqual([MESSAGE, MESSAGE])
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Send whose write a restart cut short is handed over no more past its bound, and gets its cannot-tell reply once", async () => {
  const directory = turnDirectory()
  const write = pendingAnswer()
  const first = await sameWordsSession([write.answer], { directory, now: () => 1_000_000 })
  try {
    void first.send(MESSAGE).catch(() => undefined)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], {
    directory,
    now: () => 1_000_000 + UNKNOWN_SEND_BOUND_MS,
  })
  try {
    await expect(restarted.send(MESSAGE)).rejects.toThrow()
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(handedOver(restarted)).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

function cannotTellReplies(session: Harness): number {
  return session.replies.filter((reply) => reply.error === NATIVE_WRITE_UNKNOWN_REPLY).length
}

const unansweredLine = (): never => {
  throw new InboxUnansweredError(MESSAGE, new Error("the bridge's connection ended"))
}

test("in a Legion pane whose bridge writes under the attempt's own id, a Send whose lines the bridge left unanswered is handed over no more past its bound, and gets its cannot-tell reply once", async () => {
  const key = `${MESSAGE}#1`
  let clock = 1_000_000
  const lines: unknown[] = []
  const live = await harness({
    link: fakeMod({}).link,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return lines.length <= 2 ? unansweredLine() : "taken"
    },
    inboxRows: "attempt",
    now: () => clock,
  })
  try {
    for (const _offer of [1, 2]) {
      await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(
        InboxUnansweredError,
      )
      clock += 10_000
    }
    expect(lines).toHaveLength(2)
    expect(live.state.record(key)).toMatchObject({ state: "handed", wrote: "unknown" })
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await live.recover()
    expect(cannotTellReplies(live)).toBe(1)
    await live.recover()
    expect(cannotTellReplies(live)).toBe(1)
    expect(lines).toHaveLength(2)
  } finally {
    await live.close()
  }
})

test("in a Legion pane whose bridge writes under the attempt's own id, a Send whose lines the bridge left unanswered gets one write receipt and no cannot-tell reply after a restart past its bound whose read finds its own row", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const lines: unknown[] = []
  const receipts: string[] = []
  const confirmed = async (id: string): Promise<void> => {
    receipts.push(id)
  }
  const live = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(confirmed),
    inbox: async (line) => {
      lines.push(line)
      return lines.length <= 2 ? unansweredLine() : "taken"
    },
    inboxRows: "attempt",
    now: () => clock,
  })
  try {
    for (const _offer of [1, 2]) {
      await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(
        InboxUnansweredError,
      )
      clock += 10_000
    }
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow()
    expect(lines).toHaveLength(2)
  } finally {
    await live.close()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(confirmed),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
    inboxRows: "attempt",
    nativeRows: new Set([MESSAGE_ATTEMPT_1_ROW]),
    now: () => clock,
  })
  try {
    await restarted.recover()
    await waitFor(async () => receipts.length === 1, "the write receipt")
    await restarted.recover()
    expect(receipts).toEqual([MESSAGE])
    expect(cannotTellReplies(restarted)).toBe(0)
    expect(lines).toHaveLength(2)
  } finally {
    await restarted.close()
  }
})

test("in a Legion pane whose bridge writes under the attempt's own id, a Send the bridge refused and then left unanswered keeps its wait start and its unanswered write across a restart, and past its bound gets its cannot-tell reply and no line", async () => {
  const key = `${MESSAGE}#1`
  let clock = 1_000_000
  const directory = turnDirectory()
  const lines: unknown[] = []
  const answers = [
    () => {
      throw new Error("the bridge refused the line")
    },
    unansweredLine,
  ]
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return (answers.shift() ?? unansweredLine)()
    },
    inboxRows: "attempt",
    now: () => clock,
  })
  try {
    await expect(first.router.route(frame(personSends("ship it")))).rejects.toThrow(
      "the bridge refused the line",
    )
    clock += 10_000
    await expect(first.router.route(frame(personSends("ship it")))).rejects.toThrow(
      InboxUnansweredError,
    )
  } finally {
    await first.close()
  }
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject({
    state: "handed",
    wrote: "unknown",
    since: 1_000_000,
  })
  clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
    inboxRows: "attempt",
    nativeRows: new Set<string>(),
    now: () => clock,
  })
  try {
    await expect(restarted.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await restarted.recover()
    expect(cannotTellReplies(restarted)).toBe(1)
    await restarted.recover()
    expect(cannotTellReplies(restarted)).toBe(1)
    expect(lines).toHaveLength(2)
  } finally {
    await restarted.close()
  }
})

test("in a Legion pane whose bridge writes under the attempt's own id, a Send whose cut write was followed by a refusal is handed over no more past its bound after a restart, and gets its cannot-tell reply", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: () => new Promise(() => undefined),
    inboxRows: "attempt",
    now: () => clock,
  })
  void first.router.route(frame(personSends("ship it"))).catch(() => undefined)
  await waitFor(
    async () => first.state.record(`${MESSAGE}#1`)?.state === "handed",
    "the Send's handed save",
  )
  await first.close()
  resetUserTurnAcceptsForTests()
  clock += 10_000
  const second = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async () => {
      throw new Error("the bridge refused the line")
    },
    inboxRows: "attempt",
    nativeRows: new Set<string>(),
    now: () => clock,
  })
  await expect(second.router.route(frame(personSends("ship it")))).rejects.toThrow(
    "the bridge refused the line",
  )
  await second.close()
  resetUserTurnAcceptsForTests()
  clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
  const lines: unknown[] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
    inboxRows: "attempt",
    nativeRows: new Set<string>(),
    now: () => clock,
  })
  try {
    await expect(restarted.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await restarted.recover()
    expect(cannotTellReplies(restarted)).toBe(1)
    expect(lines).toEqual([])
  } finally {
    await restarted.close()
  }
})

test("in a Legion pane beside a released bridge, a Send whose line the bridge answered not taken stays handed with its write unknown, its frame gives the bridge nothing, and it gets its cannot-tell reply at its bound", async () => {
  const key = `${MESSAGE}#1`
  let clock = 1_000_000
  const lines: unknown[] = []
  const live = await harness({
    link: fakeMod({}).link,
    now: () => clock,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      throw new InboxNotTakenError(MESSAGE)
    },
    inboxRows: "message",
  })
  try {
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(
      InboxNotTakenError,
    )
    expect(live.state.record(key)).toMatchObject({ state: "handed", wrote: "unknown" })
    clock += 10_000
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow()
    await live.recover()
    expect(cannotTellReplies(live)).toBe(0)
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS - 1
    await live.recover()
    expect(cannotTellReplies(live)).toBe(0)
    clock += 1
    await live.recover()
    expect(cannotTellReplies(live)).toBe(1)
    expect(lines).toHaveLength(1)
  } finally {
    await live.close()
  }
})

test("in a Legion pane beside a released bridge, a lone Send whose line the bridge has not answered gets its cannot-tell reply at its bound while its write is open", async () => {
  let clock = 1_000_000
  const lines: unknown[] = []
  const open = Promise.withResolvers<never>()
  void open.promise.catch(() => undefined)
  const live = await harness({
    link: fakeMod({}).link,
    now: () => clock,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return open.promise
    },
    inboxRows: "message",
  })
  try {
    void live.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await waitFor(async () => lines.length === 1, "the line to the bridge")
    clock += UNKNOWN_SEND_BOUND_MS - 1
    await live.recover()
    await live.router.idle()
    expect(cannotTellReplies(live)).toBe(0)
    clock += 1
    await live.recover()
    await live.router.idle()
    expect(cannotTellReplies(live)).toBe(1)
    await live.recover()
    await live.router.idle()
    expect(cannotTellReplies(live)).toBe(1)
  } finally {
    await live.close()
  }
})

test("in a terminal session, a Send whose write the mod refused having written nothing is handed over again past its bound", async () => {
  let clock = 1_000_000
  const live = await sameWordsSession(
    [failedWrite("the mod could not session.message: the composer is busy", "nothing")],
    { now: () => clock },
  )
  try {
    await expect(live.send(MESSAGE)).rejects.toThrow("the composer is busy")
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    expect(await live.send(MESSAGE)).toBe(true)
    expect(handedOver(live)).toEqual([MESSAGE, MESSAGE])
    expect(cannotTellOn(live, MESSAGE)).toBe(0)
  } finally {
    await live.session.close()
  }
})

test("in a Legion pane whose bridge writes under the attempt's own id, a Send whose line the bridge refused having written nothing is given to the bridge again past its bound", async () => {
  let clock = 1_000_000
  const lines: unknown[] = []
  const answers = [
    () => {
      throw new Error("the bridge refused the line")
    },
  ]
  const live = await harness({
    link: fakeMod({}).link,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return (answers.shift() ?? (() => "taken" as const))()
    },
    inboxRows: "attempt",
    now: () => clock,
  })
  try {
    await expect(live.router.route(frame(personSends("ship it")))).rejects.toThrow(
      "the bridge refused the line",
    )
    clock = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    expect(await live.router.route(frame(personSends("ship it")))).toBe(true)
    expect(lines).toHaveLength(2)
    expect(cannotTellReplies(live)).toBe(0)
  } finally {
    await live.close()
  }
})

test("in a terminal session, a Send whose write the mod failed after it may have written, restored with a pending transcript read, is not withdrawn by a Stop during the read, and is handed over no second time", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await sameWordsSession([failedWrite(SUBMIT_THREW, "maybe")], { directory })
  await expect(first.send(MESSAGE)).rejects.toThrow(SUBMIT_THREW)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], {
    directory,
    nativeRows: { read: async () => new Set<string>() },
  })
  const channel = stopChannel(restarted.session)
  try {
    expect(restarted.session.state.transcriptUnread(key)).toBe(true)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(restarted.session.state.withdrawal(key)).toBeUndefined()
    await restarted.send(MESSAGE).catch(() => undefined)
    await restarted.session.router.idle()
    expect(handedOver(restarted)).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test.each([
  ["its finish fails", "the composer's finish got no answer", false],
  ["tmux's answer to the key is lost", "tmux did not write to the verified pane", true],
] as const)(
  "in a terminal session, a Send whose guarded recovery's Enter key write started, after which %s, gets no refusal reply, stays handed, and its frame hands the mod no second write",
  async (_name, failure, keyAnswerLost) => {
    const key = `${MESSAGE}#1`
    const mod = fakeMod({
      "session.message": () => ({ as: "prompt", deny: HOST_STOPPED, wrote: "nothing" }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => {
        throw new Error(failure)
      },
    })
    const session = await harness({
      link: mod.link,
      accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          if (keyAnswerLost) throw new Error(failure)
          return true
        },
      },
    })
    try {
      await expect(session.router.route(frame(personSends("ship it")))).rejects.toThrow(failure)
      expect(session.state.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
      await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
      await session.router.idle()
      expect(mod.madeOf("session.message")).toHaveLength(1)
      expect(session.replies.filter((reply) => reply.error === failure)).toEqual([])
    } finally {
      await session.close()
    }
  },
)

const notSent = (): ModRequestNotSentError =>
  new ModRequestNotSentError("the mod request session.message was not sent before its timeout")

test("in a terminal session, an offer that never reached the mod after a write a restart cut short leaves the record handed, with no reply", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession(
    [
      () => {
        throw notSent()
      },
    ],
    { directory },
  )
  try {
    await expect(restarted.send(MESSAGE)).rejects.toThrow(ModRequestNotSentError)
    expect(restarted.mod.madeOf("session.message").map(({ eventId }) => eventId)).toEqual([
      `evt-${MESSAGE}`,
    ])
    expect(restarted.session.state.record(key)).toMatchObject({
      state: "handed",
      wrote: "failed",
    })
    await restarted.session.router.idle()
    expect(restarted.session.replies).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test.each([["before"], ["after"]] as const)(
  "in a terminal session, a Stop while an offer after a write a restart cut short waits, which then never reaches the mod %s the Stop's answer, names nothing of the Send, whose cannot-tell reply waits for its bound",
  async (when) => {
    let clock = 1_000_000
    const key = `${MESSAGE}#1`
    const directory = turnDirectory()
    const first = await sameWordsSession([pendingAnswer().answer], { directory, now: () => clock })
    void first.send(MESSAGE).catch(() => undefined)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
    await first.session.close()
    resetUserTurnAcceptsForTests()
    clock += 1_000
    const offer = Promise.withResolvers<never>()
    void offer.promise.catch(() => undefined)
    let channel: ChannelDeliveryPath | undefined
    const restarted = await sameWordsSession([() => offer.promise], {
      directory,
      now: () => clock,
      stopsSettled: () => channel?.stopsSettled() ?? Promise.resolve(),
    })
    channel = stopChannel(restarted.session)
    try {
      const sending = restarted.send(MESSAGE)
      void sending.catch(() => undefined)
      await waitFor(
        async () => restarted.mod.madeOf("session.message").length === 1,
        "the second offer",
      )
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      if (when === "before") {
        offer.reject(notSent())
        await settled()
        expect(await stop.finish([])).toEqual([])
      } else {
        expect(await stop.finish([])).toEqual([])
        offer.reject(notSent())
      }
      await expect(sending).rejects.toThrow(ModRequestNotSentError)
      expect(restarted.session.state.withdrawal(key)).toBeUndefined()
      expect(restarted.session.state.record(key)).toMatchObject({
        state: "cannot-tell",
        cause: "unknown",
        posted: false,
      })
      await restarted.session.recover()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
      clock = 1_001_000 + UNKNOWN_SEND_BOUND_MS
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      expect(
        restarted.session.replies.filter((reply) => reply.error === NATIVE_WRITE_REFUSED_REPLY),
      ).toEqual([])
      expect(handedOver(restarted)).toEqual([MESSAGE])
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a terminal session, a Send whose bound passed before a Stop left it unknown gets its cannot-tell reply from the first pass after the Stop, and a row of its words after it is no Send's", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer], { directory, taken, now: () => clock })
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    clock += UNKNOWN_SEND_BOUND_MS + 1
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    live.append("row-late")
    await live.session.recover()
    await live.session.router.idle()
    expect(live.receipts).toEqual([])
    expect(takes).toEqual([])
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
  } finally {
    await live.session.close()
  }
})

async function markedThenEnded(directory: string, now?: () => number): Promise<void> {
  const write = lateAnswer()
  const first = await sameWordsSession([write.answer], {
    directory,
    ...(now === undefined ? {} : { now }),
  })
  try {
    const sending = first.send(MESSAGE)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = stopChannel(first.session).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
}

test("in a terminal session, a Send a Stop left unknown before a restart awaits a row of its words again, and that row gets one write receipt and one take", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  await markedThenEnded(directory)
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  expect(saved.attempts?.find((attempt) => attempt.key === key)?.words_digest).toMatch(
    /^[0-9a-f]{64}$/,
  )
  expect(JSON.stringify(saved)).not.toContain("ship it")
  const restarted = await sameWordsSession([], { directory, taken })
  try {
    restarted.append("row-late")
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Stop's mark whose cannot-tell reply landed before a restart cut its save posts no second reply after the restart, and a row of its words gives it no receipt", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  await markedThenEnded(directory, () => 1_000_000)
  const restarted = await sameWordsSession([], {
    directory,
    taken,
    now: () => 1_000_000 + UNKNOWN_SEND_BOUND_MS + 1,
    replyReason: (id) => (id === MESSAGE ? "transcript_unread" : undefined),
  })
  try {
    restarted.append("row-late")
    await restarted.session.recover()
    await restarted.session.router.idle()
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    expect(restarted.session.state.record(key)).toMatchObject({
      state: "cannot-tell",
      posted: true,
    })
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, after a restart a Send a Stop left unknown and a new Send of the same words each get their own row, write receipt and take once both rows came, and none before", async () => {
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  await markedThenEnded(directory)
  const restarted = await sameWordsSession([], { directory, taken })
  try {
    expect(await restarted.send(SAME_WORDS_SECOND)).toBe(true)
    await rowOfTheWords(restarted, "row-first")
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    await rowOfTheWords(restarted, "row-second")
    await restarted.session.recover()
    await restarted.session.router.idle()
    await waitFor(async () => restarted.receipts.length === 2, "both receipts")
    expect(new Set(restarted.receipts)).toEqual(new Set([MESSAGE, SAME_WORDS_SECOND]))
    expect(restarted.session.state.messageOf("row-first")).toBe(MESSAGE)
    expect(restarted.session.state.messageOf("row-second")).toBe(SAME_WORDS_SECOND)
    expect(new Set(takes.map(({ messageId }) => messageId))).toEqual(
      new Set([MESSAGE, SAME_WORDS_SECOND]),
    )
    expect(takes).toHaveLength(2)
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send a Stop left unknown beside a Send the mod took as a prompt rests on its cannot-tell alone after a restart", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const write = lateAnswer()
  const first = await sameWordsSession([write.answer], { directory, now: () => clock })
  try {
    const sending = first.send(MESSAGE)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
    expect(await first.send(SAME_WORDS_SECOND)).toBe(true)
    write.late()
    await expect(sending).rejects.toThrow(ModRequestUnansweredError)
    const stop = stopChannel(first.session).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, taken, now: () => clock })
  try {
    restarted.append("row-late")
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(0)
    clock += UNKNOWN_SEND_BOUND_MS + 1
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(restarted.receipts).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send's mark an earlier release saved with no digest rests on its cannot-tell alone after a restart, and so does a mark of the same words beside it", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const firstWrite = lateAnswer()
  const secondWrite = lateAnswer()
  const first = await sameWordsSession([firstWrite.answer, secondWrite.answer], {
    directory,
    now: () => clock,
  })
  try {
    const sendingFirst = first.send(MESSAGE).catch((error: unknown) => error)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the first write")
    const sendingSecond = first.send(SAME_WORDS_SECOND).catch((error: unknown) => error)
    await waitFor(async () => first.mod.madeOf("session.message").length === 2, "the second write")
    firstWrite.late()
    secondWrite.late()
    expect(await sendingFirst).toBeInstanceOf(ModRequestUnansweredError)
    expect(await sendingSecond).toBeInstanceOf(ModRequestUnansweredError)
    const stop = stopChannel(first.session).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
  const file = userTurnStateFile(directory, SESSION)
  const saved = await readUserTurnState(file)
  const attempts = (saved.attempts ?? []).map((attempt) => {
    if (attempt.key !== `${MESSAGE}#1`) return attempt
    const { words_digest: _digest, ...older } = attempt
    return older
  })
  const second = saved.attempts?.find((attempt) => attempt.key === `${SAME_WORDS_SECOND}#1`)
  expect(second?.words_digest).toMatch(/^[0-9a-f]{64}$/)
  await writeFile(file, `${JSON.stringify({ ...saved, attempts })}\n`)
  const restarted = await sameWordsSession([], { directory, taken, now: () => clock })
  try {
    restarted.append("row-late")
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS + 1
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(cannotTellOn(restarted, SAME_WORDS_SECOND)).toBe(1)
    expect(restarted.receipts).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, Sends a Stop left unknown whose words a held row was linked to before a restart rest on their cannot-tell alone after it", async () => {
  let clock = 1_000_000
  const directory = turnDirectory()
  const { takes, taken } = markedTakes(directory)
  const firstWrite = lateAnswer()
  const secondWrite = lateAnswer()
  const first = await sameWordsSession([firstWrite.answer, secondWrite.answer], {
    directory,
    now: () => clock,
  })
  try {
    const sendingFirst = first.send(MESSAGE).catch((error: unknown) => error)
    await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the first write")
    const sendingSecond = first.send(SAME_WORDS_SECOND).catch((error: unknown) => error)
    await waitFor(async () => first.mod.madeOf("session.message").length === 2, "the second write")
    firstWrite.late()
    secondWrite.late()
    expect(await sendingFirst).toBeInstanceOf(ModRequestUnansweredError)
    expect(await sendingSecond).toBeInstanceOf(ModRequestUnansweredError)
    const stop = stopChannel(first.session).markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    await rowOfTheWords(first, "row-first")
    expect(first.receipts).toEqual([])
  } finally {
    await first.session.close()
  }
  resetUserTurnAcceptsForTests()
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  for (const id of [MESSAGE, SAME_WORDS_SECOND]) {
    const mark = saved.attempts?.find((attempt) => attempt.key === `${id}#1`)
    expect(mark?.words_digest).toMatch(/^[0-9a-f]{64}$/)
    expect(mark?.links).toEqual(["row-first"])
  }
  const restarted = await sameWordsSession([], { directory, taken, now: () => clock })
  try {
    await rowOfTheWords(restarted, "row-second")
    await rowOfTheWords(restarted, "row-third")
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([])
    expect(takes).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS + 1
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(cannotTellOn(restarted, SAME_WORDS_SECOND)).toBe(1)
    expect(restarted.receipts).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a restored reservation whose frame hands it over and whose row the mod names records its take once", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await turnFile(directory, {
    handled: [key],
    receipt_states: [[key, "reserved"]],
    attempts: [{ key, state: "reserved" }],
  })
  const sync = await transcriptWithRow(directory, "row-own")
  const takes: TakenMessage[] = []
  const restarted = await sameWordsSession([() => ({ as: "row", uuid: "row-own" })], {
    directory,
    rowSync: sync,
    taken: async (take) => {
      takes.push(take)
    },
  })
  try {
    expect(await restarted.send(MESSAGE)).toBe(true)
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await restarted.session.close()
    await sync.close()
  }
})

async function twoWriting(directory: string) {
  const first = pendingAnswer()
  const second = pendingAnswer()
  const session = await sameWordsSession([first.answer, second.answer], { directory })
  const firstSend = session.send(MESSAGE).catch(() => "rejected")
  await waitFor(async () => session.mod.madeOf("session.message").length === 1, "the first write")
  const secondSend = session.send(SAME_WORDS_SECOND).catch(() => "rejected")
  await waitFor(async () => session.mod.madeOf("session.message").length === 2, "the second write")
  session.append("row-first")
  await session.session.router.idle()
  return { session, first, second, firstSend, secondSend }
}

function handedOver(restarted: SameWordsSession): (string | undefined)[] {
  return restarted.mod
    .madeOf("session.message")
    .map(({ message }) => (message.kind === "person" ? message.messageId : message.kind))
}

test("in a terminal session, a restart while a row of two writing Sends' words is held answers both cannot-tell and hands neither over again", async () => {
  const directory = turnDirectory()
  const { session } = await twoWriting(directory)
  await session.session.close()
  const saved = await readUserTurnState(session.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    const outcomes = [await restarted.send(MESSAGE), await restarted.send(SAME_WORDS_SECOND)]
    expect(handedOver(restarted)).toEqual([])
    expect(outcomes).toEqual(["refused", "refused"])
    expect(restarted.session.replies).toMatchObject([
      { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" },
      { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" },
    ])
    expect(saved.held_links).toEqual([
      [`${MESSAGE}#1`, "row-first"],
      [`${SAME_WORDS_SECOND}#1`, "row-first"],
    ])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send the mod takes as a prompt while another Send of its words writes stays linked to the row held for both across a restart", async () => {
  const directory = turnDirectory()
  const { session, first, firstSend } = await twoWriting(directory)
  first.settle({ as: "prompt" })
  expect(await firstSend).toBe(true)
  await session.session.close()
  expect(session.session.state.messageOf("row-first")).toBeUndefined()
  const saved = await readUserTurnState(session.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    const outcomes = [await restarted.send(MESSAGE), await restarted.send(SAME_WORDS_SECOND)]
    expect(handedOver(restarted)).toEqual([])
    expect(outcomes).toEqual(["refused", "refused"])
    expect(restarted.session.replies).toHaveLength(2)
    expect(saved.held_links).toEqual([
      [`${MESSAGE}#1`, "row-first"],
      [`${SAME_WORDS_SECOND}#1`, "row-first"],
    ])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a recovery pass after a restart answers cannot-tell, once, each Send a held row of its words is linked to, with no frame of it", async () => {
  const directory = turnDirectory()
  const { session, first, firstSend } = await twoWriting(directory)
  first.settle({ as: "prompt" })
  expect(await firstSend).toBe(true)
  await session.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    await restarted.session.recover()
    await restarted.session.recover()
    await restarted.session.close()
    expect(handedOver(restarted)).toEqual([])
    expect(restarted.session.replies).toMatchObject([
      { delivery: { id: MESSAGE }, error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" },
      {
        delivery: { id: SAME_WORDS_SECOND },
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread",
      },
    ])
    expect(restarted.session.replies).toHaveLength(2)
    expect(restarted.receipts).toEqual([])
    expect(restarted.session.state.record(`${MESSAGE}#1`)).toMatchObject({
      state: "cannot-tell",
      posted: true,
    })
    expect(restarted.session.state.record(`${MESSAGE}#1`)?.links).toBeUndefined()
    expect((await readUserTurnState(restarted.session.stateFile)).held_links).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

function cannotTellOn(session: SameWordsSession, messageId: string): number {
  return session.session.replies.filter(
    (reply) => reply.delivery.id === messageId && reply.error === NATIVE_WRITE_UNKNOWN_REPLY,
  ).length
}

test.each([["frame"], ["pass"]] as const)(
  "in a terminal session, a Send's returning frame and a recovery pass after a restart post one cannot-tell reply between them, the %s first",
  async (first) => {
    const directory = turnDirectory()
    await heldAtStop(directory)
    const restarted = await sameWordsSession([], { directory, now: pastTheBound })
    try {
      if (first === "frame") {
        expect(await restarted.send(MESSAGE)).toBe("refused")
        await restarted.session.recover()
      } else {
        await restarted.session.recover()
        await restarted.send(MESSAGE)
      }
      await restarted.session.close()
      expect(handedOver(restarted)).toEqual([])
      expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
      expect(restarted.session.replies).toHaveLength(1)
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a terminal session, a held row's link whose cannot-tell reply fails to post leaves that answer owed for the next restart's pass", async () => {
  const directory = turnDirectory()
  await heldAtStop(directory)
  const failing = await sameWordsSession([], {
    directory,
    now: pastTheBound,
    repliesFail: new Error("the reply route refused"),
  })
  await failing.session.recover()
  await failing.session.close()
  const kept = failing.session.state.record(`${MESSAGE}#1`)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    await restarted.session.recover()
    await restarted.session.close()
    expect(kept).toMatchObject({ state: "cannot-tell", posted: false, cause: "link" })
    expect(handedOver(restarted)).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(restarted.session.state.record(`${MESSAGE}#1`)).toMatchObject({
      state: "cannot-tell",
      posted: true,
    })
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Stop after a recovery pass answered a held row's Send cannot-tell leaves that Send alone", async () => {
  const directory = turnDirectory()
  await heldAtStop(directory)
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  const channel = stopChannel(restarted.session)
  try {
    await restarted.session.recover()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(restarted.session.state.record(`${MESSAGE}#1`)?.links).toBeUndefined()
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(restarted.session.state.withdrawal(`${MESSAGE}#1`)).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a recovery pass in the process that holds a row leaves the link of a Send the mod took as a prompt while another Send of its words writes", async () => {
  const directory = turnDirectory()
  const { session, first, second, firstSend, secondSend } = await twoWriting(directory)
  try {
    first.settle({ as: "prompt" })
    expect(await firstSend).toBe(true)
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    expect(session.session.state.deliveredRowLink(MESSAGE)).toBe("words")
    second.settle({ as: "prompt" })
    expect(await secondSend).toBe(true)
    await session.session.recover()
    expect(session.session.state.messageOf("row-first")).toBeUndefined()
    expect(session.receipts).toEqual([])
    expect(session.session.replies).toEqual([])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a recovery pass leaves a link made in its own process of a Send no longer awaited past the bound", async () => {
  const directory = turnDirectory()
  const { session, first, firstSend } = await twoWriting(directory)
  try {
    first.settle({ as: "prompt" })
    expect(await firstSend).toBe(true)
    for (let index = 0; index < AWAITED_ROWS_MAX; index++) {
      const later = `66666666-6666-4666-8666-${String(index).padStart(12, "0")}`
      expect(await session.send(later)).toBe(true)
    }
    expect(session.session.nativeRouter.holdsAttempt(`${MESSAGE}#1`)).toBe(false)
    expect(session.session.state.record(`${MESSAGE}#1`)?.links).toEqual(["row-first"])
    await session.session.recover()
    expect(session.session.replies).toEqual([])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a restart after a Send's row was recorded by identity, before its write was, hands the Send over no second time", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.state.delivered("row-own", MESSAGE, "identity", `${MESSAGE}#1`)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  try {
    expect(await restarted.send(MESSAGE)).toBe(true)
    expect(handedOver(restarted)).toEqual([])
    expect(restarted.receipts).toEqual([MESSAGE])
  } finally {
    await restarted.session.close()
  }
  resetUserTurnAcceptsForTests()
  const again = await sameWordsSession([], { directory })
  try {
    await again.send(MESSAGE)
    expect(handedOver(again)).toEqual([])
  } finally {
    await again.session.close()
  }
})

function pendingReceiptDispatch(
  confirmed: (id: string) => Promise<void> = async () => undefined,
): () => Promise<DispatchClient | undefined> {
  const stored = (id: string) => ({ message_id: id, body: "ship it", delivery: "steer" })
  return async () =>
    ({
      acceptMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
      recoverMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
      confirmMessageDeliveryWritten: async (id: string) => {
        await confirmed(id)
        return { ...stored(id), write_receipt: "written" }
      },
    }) as unknown as DispatchClient
}

test("in a Legion pane, a restart after a Send's row was recorded by identity, before its write was, gives the bridge the Send's line no second time", async () => {
  const directory = turnDirectory()
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return new Promise(() => undefined)
    },
  })
  void first.router.route(frame(personSends("ship it"))).catch(() => undefined)
  await waitFor(async () => lines.length === 1, "the line to the bridge")
  await first.state.delivered(MESSAGE_ATTEMPT_1_ROW, MESSAGE, "identity")
  await first.close()
  resetUserTurnAcceptsForTests()
  const again: Parameters<ChannelNotifier["notification"]>[0][] = []
  const savedAtReceipt: (readonly [string, string])[][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(async () => {
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      savedAtReceipt.push([...(saved.receipt_states ?? [])])
    }),
    inbox: async (line) => {
      again.push(line)
      return "taken"
    },
  })
  try {
    expect(await restarted.router.route(frame(personSends("ship it")))).toBe(true)
    await restarted.close()
    expect(again).toEqual([])
    expect(savedAtReceipt).toEqual([[[`${MESSAGE}#1`, "written"]]])
  } finally {
    await restarted.close()
  }
})

test("in a terminal session, a retry whose earlier attempt's row the turn file holds by identity is handed over, with no receipt from that row", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.state.delivered("row-J", MESSAGE, "identity", `${MESSAGE}#1`)
  await first.session.state.withdraw(`${MESSAGE}#1`, "")
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([pendingAnswer().answer], { directory })
  try {
    void restarted.session.router
      .route(
        frame(personSends("ship it", { messageId: MESSAGE, attempt: 2, eventId: "evt-retry" })),
      )
      .catch(() => undefined)
    await waitFor(async () => restarted.mod.madeOf("session.message").length === 1, "N's write")
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([])
    expect(restarted.session.state.nativeWritten(`${MESSAGE}#2`)).toBe(false)
  } finally {
    await restarted.session.close()
  }
})

async function transcriptWithoutTheRow(directory: string): Promise<NativeRowSync> {
  const transcript = join(directory, "transcript.jsonl")
  await writeFile(
    transcript,
    `${JSON.stringify({ type: "user", uuid: "row-other", message: { role: "user" } })}\n`,
  )
  let elapsed = 0
  const clock: TranscriptClock = {
    now: () => elapsed,
    sleep: async (ms) => {
      elapsed += ms
    },
  }
  return claudeTranscriptRowSync(async () => transcript, undefined, clock)
}

async function transcriptWithRow(directory: string, ...rows: string[]): Promise<NativeRowSync> {
  const transcript = join(directory, "transcript.jsonl")
  await writeFile(
    transcript,
    rows
      .map((row) => `${JSON.stringify({ type: "user", uuid: row, message: { role: "user" } })}\n`)
      .join(""),
  )
  return claudeTranscriptRowSync(async () => transcript)
}

test("in a terminal session, a written Send whose receipt did not post before a restart posts it once after, on a row with Claude Code's own id, and hands nothing over", async () => {
  const directory = turnDirectory()
  const row = randomUUID()
  const sync = await transcriptWithRow(directory, row)
  let failing = true
  const first = await sameWordsSession([() => ({ as: "row", uuid: row })], {
    directory,
    rowSync: sync,
    receiptFails: () => failing,
  })
  await first.send(MESSAGE).catch(() => undefined)
  await first.session.router.idle()
  expect(first.session.state.record(`${MESSAGE}#1`)).toMatchObject({ state: "written", row })
  await first.session.close()
  resetUserTurnAcceptsForTests()
  failing = false
  const restarted = await sameWordsSession([], { directory, rowSync: sync })
  try {
    expect(await restarted.send(MESSAGE)).toBe(true)
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(handedOver(restarted)).toEqual([])
    expect(restarted.session.replies).toEqual([])
  } finally {
    await restarted.session.close()
    await sync.close()
  }
})

async function turnFile(
  directory: string,
  fields: Pick<UserTurnStateFile, "handled"> & Partial<UserTurnStateFile>,
): Promise<void> {
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(join(file, ".."), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({ handled_before_receipts: [], commands: [], rows: [], ...fields })}\n`,
  )
}

test("in a terminal session, a turn file with receipt states and no records answers a reservation cannot-tell once with nothing handed over, and posts a written attempt's receipt once", async () => {
  const directory = turnDirectory()
  const reserved = `${MESSAGE}#1`
  const written = `${SAME_WORDS_SECOND}#1`
  await turnFile(directory, {
    handled: [reserved, written],
    receipt_states: [
      [reserved, "reserved"],
      [written, "written"],
    ],
  })
  const sync = await transcriptWithoutTheRow(directory)
  const restarted = await sameWordsSession([], { directory, rowSync: sync })
  try {
    await restarted.session.recover()
    expect(await restarted.send(MESSAGE)).toBe(true)
    expect(await restarted.send(SAME_WORDS_SECOND)).toBe(true)
    await restarted.session.router.idle()
    expect(handedOver(restarted)).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(restarted.receipts).toEqual([SAME_WORDS_SECOND])
  } finally {
    await restarted.session.close()
  }
  resetUserTurnAcceptsForTests()
  const again = await sameWordsSession([], { directory, rowSync: sync })
  try {
    await again.session.recover()
    await again.send(MESSAGE)
    await again.send(SAME_WORDS_SECOND)
    await again.session.router.idle()
    expect(handedOver(again)).toEqual([])
    expect(again.session.replies).toEqual([])
    expect(again.receipts).toEqual([])
  } finally {
    await again.session.close()
    await sync.close()
  }
})

test.each([
  ["holds its own row", true],
  ["holds no row of it", false],
] as const)(
  "in a terminal session, a written Send a receipt bridge's file left awaiting the bridge's take, whose transcript %s, gets one answer and is handed over neither then nor after",
  async (_name, found) => {
    const directory = turnDirectory()
    const key = `${MESSAGE}#1`
    await turnFile(directory, {
      handled: [key],
      receipt_states: [[key, "written"]],
      take_pending: [key],
    })
    const sync = found
      ? await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
      : await transcriptWithoutTheRow(directory)
    const restarted = await sameWordsSession([], { directory, rowSync: sync })
    try {
      await restarted.session.recover()
      expect(await restarted.send(MESSAGE)).toBe(true)
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(handedOver(restarted)).toEqual([])
      expect(restarted.receipts).toEqual(found ? [MESSAGE] : [])
      expect(cannotTellOn(restarted, MESSAGE)).toBe(found ? 0 : 1)
    } finally {
      await restarted.session.close()
      await sync.close()
    }
  },
)

test.each([
  ["holds its own row", true],
  ["holds no row of it", false],
] as const)(
  "in a terminal session, a written Send a receipt bridge's file left awaiting the bridge's take, which Dispatch answers settled and whose transcript %s, gets a write receipt only from that row",
  async (_name, found) => {
    const directory = turnDirectory()
    const key = `${MESSAGE}#1`
    await turnFile(directory, {
      handled: [key],
      receipt_states: [[key, "written"]],
      take_pending: [key],
    })
    const syncs = { count: 0 }
    const sync = found
      ? await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
      : await transcriptWithoutTheRow(directory)
    const restarted = await sameWordsSession([], {
      directory,
      rowSync: countedSync(sync, syncs),
      settled: true,
    })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      await restarted.session.recover()
      expect(restarted.receipts).toEqual(found ? [MESSAGE] : [])
      expect(syncs.count).toBe(found ? 1 : 0)
      expect(restarted.session.state.receiptConfirmed(key)).toBe(true)
      expect(restarted.session.replies).toEqual([])
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
      await sync.close()
    }
  },
)

test("in a terminal session, a Send whose row the turn file holds by identity and the transcript lost gets the cannot-tell reply once, with nothing handed over", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.state.delivered("row-own", MESSAGE, "identity", `${MESSAGE}#1`)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const sync = await transcriptWithoutTheRow(directory)
  const restarted = await sameWordsSession([], { directory, rowSync: sync })
  try {
    expect(await restarted.send(MESSAGE)).toBe("refused")
    expect(handedOver(restarted)).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(restarted.receipts).toEqual([])
    expect(restarted.session.state.nativeWritten(`${MESSAGE}#1`)).toBe(false)
    expect(restarted.session.state.receiptConfirmed(`${MESSAGE}#1`)).toBe(true)
  } finally {
    await restarted.session.close()
  }
  resetUserTurnAcceptsForTests()
  const again = await sameWordsSession([], { directory, rowSync: sync })
  try {
    await again.send(MESSAGE)
    await again.session.recover()
    expect(handedOver(again)).toEqual([])
    expect(again.session.replies).toEqual([])
  } finally {
    await again.session.close()
    await sync.close()
  }
})

test("in a terminal session, a live write whose sync finds its row missing gets the cannot-tell reply once at the next pass, with nothing handed over again", async () => {
  const directory = turnDirectory()
  const sync = await transcriptWithoutTheRow(directory)
  const live = await sameWordsSession([() => ({ as: "row", uuid: "row-own" })], {
    directory,
    rowSync: sync,
  })
  try {
    await expect(live.send(MESSAGE)).rejects.toThrow(TranscriptRowMissingError)
    expect(live.session.state.record(`${MESSAGE}#1`)).toEqual({
      state: "row-by-identity",
      row: "row-own",
      named: "attempt",
    })
    await live.session.router.idle()
    expect(live.receipts).toEqual([])
    expect(live.session.state.nativeWritten(`${MESSAGE}#1`)).toBe(false)
    await live.session.recover()
    await live.session.recover()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.receipts).toEqual([])
    expect(handedOver(live)).toEqual([MESSAGE])
  } finally {
    await live.session.close()
    await sync.close()
  }
})

test("in a terminal session, a Send's own row that lands after its cannot-tell reply and a restart supersedes that answer with one write receipt and records its take once", async () => {
  const directory = turnDirectory()
  const sync = await transcriptWithoutTheRow(directory)
  try {
    const live = await sameWordsSession([() => ({ as: "row", uuid: "row-own" })], {
      directory,
      rowSync: sync,
    })
    try {
      await expect(live.send(MESSAGE)).rejects.toThrow(TranscriptRowMissingError)
      await live.session.recover()
      expect(cannotTellOn(live, MESSAGE)).toBe(1)
    } finally {
      await live.session.close()
    }
    resetUserTurnAcceptsForTests()
    const takes: TakenMessage[] = []
    const restarted = await sameWordsSession([], {
      directory,
      rowSync: sync,
      taken: async (take) => {
        takes.push(take)
      },
    })
    try {
      await appendFile(
        join(directory, "transcript.jsonl"),
        `${JSON.stringify({ type: "user", uuid: "row-own", message: { role: "user" } })}\n`,
      )
      restarted.append("row-own")
      await restarted.session.router.idle()
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      await restarted.session.recover()
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      expect(handedOver(restarted)).toEqual([])
      expect(restarted.session.replies).toEqual([])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

function countedSync(sync: NativeRowSync, syncs: { count: number }): NativeRowSync {
  return {
    ...sync,
    sync: (wanted, failures) => {
      syncs.count += 1
      return sync.sync(wanted, failures)
    },
  }
}

test("in a terminal session, a sync superseding a cannot-tell reply that finds the Send's own row missing is run again by no recovery pass", async () => {
  const directory = turnDirectory()
  const syncs = { count: 0 }
  const sync = await transcriptWithoutTheRow(directory)
  const live = await sameWordsSession([() => ({ as: "row", uuid: "row-own" })], {
    directory,
    rowSync: countedSync(sync, syncs),
  })
  try {
    await expect(live.send(MESSAGE)).rejects.toThrow(TranscriptRowMissingError)
    await live.session.recover()
    await live.session.router.idle()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    const synced = syncs.count
    await live.session.recover()
    await live.session.recover()
    await live.session.router.idle()
    expect(syncs.count).toBe(synced)
    expect(
      live.session.warnings.filter(
        (line) =>
          line.includes(`${MESSAGE}#1`) && line.includes(new TranscriptRowMissingError().message),
      ),
    ).toHaveLength(1)
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.receipts).toEqual([])
  } finally {
    await live.session.close()
    await sync.close()
  }
})

test("in a terminal session, a Send's own row that lands after the sync superseding its cannot-tell reply found it missing supersedes that answer with one write receipt", async () => {
  const directory = turnDirectory()
  const sync = await transcriptWithoutTheRow(directory)
  const live = await sameWordsSession([() => ({ as: "row", uuid: "row-own" })], {
    directory,
    rowSync: sync,
  })
  try {
    await expect(live.send(MESSAGE)).rejects.toThrow(TranscriptRowMissingError)
    await live.session.recover()
    await live.session.router.idle()
    await live.session.recover()
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(live.receipts).toEqual([])
    await appendFile(
      join(directory, "transcript.jsonl"),
      `${JSON.stringify({ type: "user", uuid: "row-own", message: { role: "user" } })}\n`,
    )
    live.append("row-own")
    await live.session.router.idle()
    expect(live.session.state.nativeWritten(`${MESSAGE}#1`)).toBe(true)
    await live.session.recover()
    await live.session.recover()
    await live.session.router.idle()
    expect(live.receipts).toEqual([MESSAGE])
    expect(cannotTellOn(live, MESSAGE)).toBe(1)
    expect(handedOver(live)).toEqual([MESSAGE])
  } finally {
    await live.session.close()
    await sync.close()
  }
})

async function receiptStatesFile(
  directory: string,
  receipt: "reserved" | "written",
  awaitingTake: boolean,
): Promise<void> {
  const key = `${MESSAGE}#1`
  await turnFile(directory, {
    handled: [key],
    receipt_states: [[key, receipt]],
    ...(awaitingTake ? { take_pending: [key] } : {}),
  })
}

function markedTakes(directory: string): {
  readonly takes: TakenMessage[]
  readonly taken: NonNullable<UserTurnRouterOptions["taken"]>
} {
  const takes: TakenMessage[] = []
  return {
    takes,
    taken: async (take) => {
      takes.push(take)
      await recordTakenMessage(directory, take)
    },
  }
}

async function keptByTheGate(directory: string, messageIds: readonly string[]): Promise<string[]> {
  const taken = await readTakenMessages(directory, SESSION, new Set(messageIds))
  const { rows } = await readUserTurnState(userTurnStateFile(directory, SESSION))
  for (const row of rows) taken.add(row.message_id)
  const items = messageIds.map(
    (id): SessionAnswer => ({
      kind: "message",
      relation: "sent_you_a_message",
      id,
      at: new Date().toISOString(),
      author: { kind: "user", id: "person@example.com" },
      text: "ship it",
      owner: null,
      ref: null,
      href: `/agents/${SESSION}/live`,
      targeted: true,
    }),
  )
  const options = { now: Date.now() }
  const rendered = renderSessionAnswers(items, options)
  const listed = sessionAnswersAfterTakes(
    { ...rendered, snapshot: { items, options, shown: rendered.shown } },
    taken,
  )
  return listed.snapshot?.items.map(({ id }) => id) ?? []
}

test("in a terminal session, a Send's own row that lands while the sync its posted cannot-tell reply started waits records its take once, as the marker the session hook's gate reads", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await receiptStatesFile(directory, "written", true)
  const transcript = join(directory, "transcript.jsonl")
  await writeFile(
    transcript,
    `${JSON.stringify({ type: "user", uuid: "row-other", message: { role: "user" } })}\n`,
  )
  let answered = (): boolean => false
  let waiting = false
  const landed = Promise.withResolvers<void>()
  let elapsed = 0
  const sync = claudeTranscriptRowSync(async () => transcript, undefined, {
    now: () => elapsed,
    sleep: async (ms) => {
      if (answered()) {
        waiting = true
        await landed.promise
      }
      elapsed += ms
    },
  })
  const { takes, taken } = markedTakes(directory)
  const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
  answered = () => {
    const record = restarted.session.state.record(key)
    return record?.state === "cannot-tell" && record.posted === true
  }
  try {
    const passing = restarted.session.recover()
    await until("the sync the posted cannot-tell reply started, waiting for the row", () => waiting)
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    await appendFile(
      transcript,
      `${JSON.stringify({ type: "user", uuid: MESSAGE_ATTEMPT_1_ROW, message: { role: "user" } })}\n`,
    )
    restarted.append(MESSAGE_ATTEMPT_1_ROW)
    landed.resolve()
    await passing
    await restarted.session.router.idle()
    expect(restarted.session.state.record(key)).toMatchObject({
      state: "written",
      row: MESSAGE_ATTEMPT_1_ROW,
    })
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set([MESSAGE]))
    expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
  } finally {
    landed.resolve()
    await restarted.session.close()
    await sync.close()
  }
})

test("a frame that settles a read-counted reservation records its take with no pass", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "reserved", false)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  try {
    const first = await sameWordsSession([], {
      directory,
      rowSync: sync,
      nativeRows: new Set([MESSAGE_ATTEMPT_1_ROW]),
      taken,
    })
    try {
      expect(await first.send(MESSAGE)).toBe(true)
      await first.session.router.idle()
      expect(first.receipts).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await first.session.close()
    }
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([])
      expect(await recordedTakes(directory, SESSION)).toEqual(new Set([MESSAGE]))
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test("in a terminal session, the take's sync of a written Send a receipt bridge's file left awaiting the bridge's take records its take once", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  const session = await sameWordsSession([], { directory, rowSync: sync, taken })
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    await session.session.router.idle()
    expect(session.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(handedOver(session)).toEqual([])
  } finally {
    await session.session.close()
    await sync.close()
  }
})

test("in a terminal session, the recovery walk that settles a written Send a receipt bridge's file left awaiting the bridge's take records its take once, and the marker already there stays as it was", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  await recordTakenMessage(directory, { sessionId: SESSION, messageId: MESSAGE })
  const markers = takenMessagesDirectory(directory, SESSION)
  const marker = join(markers, takenMarkerName(MESSAGE))
  const before = await stat(marker)
  const session = await sameWordsSession([], { directory, rowSync: sync, taken })
  try {
    await session.session.recover()
    await session.session.router.idle()
    expect(session.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    const after = await stat(marker)
    expect([after.ino, after.mtimeMs, after.ctimeMs]).toEqual([
      before.ino,
      before.mtimeMs,
      before.ctimeMs,
    ])
    expect(await readdir(markers)).toEqual([takenMarkerName(MESSAGE)])
  } finally {
    await session.session.close()
    await sync.close()
  }
})

test("in a terminal session, a written Send a receipt bridge's file left awaiting the bridge's take, which a pass counted while Dispatch was unreachable, gets its take from that pass and its receipt from its frame's settle, once each", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  let unreachable = true
  const session = await sameWordsSession([], {
    directory,
    rowSync: sync,
    taken,
    settled: true,
    recoveryFails: () => unreachable,
  })
  try {
    await session.session.recover()
    await session.session.router.idle()
    expect(session.session.state.nativeWritten(`${MESSAGE}#1`)).toBe(true)
    expect(session.receipts).toEqual([])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    unreachable = false
    await session.send(MESSAGE)
    await session.session.router.idle()
    expect(session.receipts).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(handedOver(session)).toEqual([])
  } finally {
    await session.session.close()
    await sync.close()
  }
})

test("in a terminal session, a written Send whose receipt post fails after its write is saved keeps its take across a restart", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  try {
    let unreachable = true
    const first = await sameWordsSession([], {
      directory,
      rowSync: sync,
      taken,
      receiptFails: () => unreachable,
    })
    try {
      await first.send(MESSAGE).catch(() => undefined)
      await first.session.router.idle()
      expect(first.session.state.record(`${MESSAGE}#1`)).toMatchObject({ state: "written" })
      expect(first.receipts).toEqual([])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await first.session.close()
    }
    unreachable = false
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([MESSAGE])
      expect(await recordedTakes(directory, SESSION)).toEqual(new Set([MESSAGE]))
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test("in a terminal session, a written Send whose saved write fails keeps no take and records none", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "written", true)
  const file = userTurnStateFile(directory, SESSION)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const unwritable: NativeRowSync = {
    ...sync,
    sync: async (wanted, failures) => {
      const outcome = await sync.sync(wanted, failures)
      await rename(file, `${file}.saved`)
      await mkdir(file)
      return outcome
    },
  }
  const { takes, taken } = markedTakes(directory)
  const session = await sameWordsSession([], { directory, rowSync: unwritable, taken })
  try {
    await session.send(MESSAGE).catch(() => undefined)
    await session.session.router.idle()
    expect(session.session.state.record(`${MESSAGE}#1`)?.state).toBe("row-by-identity")
    expect(session.receipts).toEqual([])
    expect(takes).toEqual([])
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set())
  } finally {
    await session.session.close()
    await sync.close()
  }
})

test("in a terminal session, a written Send whose process ends during its receipt post, after its write is saved, gets its take after a restart", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const ended = markedTakes(directory)
  const held = Promise.withResolvers<void>()
  let posts = 0
  const first = await sameWordsSession([], {
    directory,
    rowSync: sync,
    taken: ended.taken,
    receiptWaits: async () => {
      posts += 1
      await held.promise
    },
  })
  const { takes, taken } = markedTakes(directory)
  let restarted: SameWordsSession | undefined
  try {
    void first.send(MESSAGE).catch(() => undefined)
    await until("the write receipt's post, after the save of written", () => posts === 1)
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.attempts?.find((record) => record.key === key)?.state).toBe("written")
    expect(ended.takes).toEqual([])
    resetUserTurnAcceptsForTests()
    restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    held.resolve()
    await first.session.close()
    await restarted?.session.close()
    await sync.close()
  }
})

async function recordsFile(
  directory: string,
  record: Omit<NonNullable<UserTurnStateFile["attempts"]>[number], "key">,
): Promise<void> {
  const key = `${MESSAGE}#1`
  await turnFile(directory, { handled: [key], attempts: [{ key, ...record }] })
}

test("in a terminal session, a Send a Stop withdrew before its write gets no take after a restart", async () => {
  const directory = turnDirectory()
  await recordsFile(directory, { state: "withdrawn", withdrawal: { reason: "", recorded_at: 1 } })
  const sync = await transcriptWithoutTheRow(directory)
  const { takes, taken } = markedTakes(directory)
  const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
  try {
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([])
    expect(await keptByTheGate(directory, [MESSAGE])).toEqual([])
    expect(takes).toEqual([])
  } finally {
    await restarted.session.close()
    await sync.close()
  }
})

test("in a terminal session, a Send a Stop withdrew after its write was recorded gets its write receipt and its take after a restart", async () => {
  const directory = turnDirectory()
  await recordsFile(directory, {
    state: "withdrawn",
    row: MESSAGE_ATTEMPT_1_ROW,
    named: "attempt",
    withdrawal: { reason: "", recorded_at: 1, after_write: true },
    receipt: "written",
    posted: false,
  })
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
  try {
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await restarted.session.close()
    await sync.close()
  }
})

test("in a terminal session, a written Send whose process ends after its confirmed save, before its take reaches the disk, gets its take after a restart and no second write receipt", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await receiptStatesFile(directory, "written", true)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const lost: TakenMessage[] = []
  const { takes, taken } = markedTakes(directory)
  try {
    const first = await sameWordsSession([], {
      directory,
      rowSync: sync,
      taken: async (take) => {
        lost.push(take)
      },
    })
    try {
      expect(await first.send(MESSAGE)).toBe(true)
      await first.session.router.idle()
      expect(first.receipts).toEqual([MESSAGE])
      expect(lost).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await first.session.close()
    }
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.attempts?.find((record) => record.key === key)?.state).toBe("confirmed")
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set())
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([])
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test("in a terminal session, a Send Dispatch settled with no native write gets no take after a restart", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  const sync = await transcriptWithoutTheRow(directory)
  const { takes, taken } = markedTakes(directory)
  try {
    const first = await sameWordsSession([], { directory, rowSync: sync, taken, settled: true })
    try {
      await first.send(MESSAGE)
      await first.session.router.idle()
      expect(first.session.state.record(key)?.state).toBe("confirmed")
      expect(first.receipts).toEqual([])
      expect(handedOver(first)).toEqual([])
    } finally {
      await first.session.close()
    }
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(restarted.receipts).toEqual([])
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([])
      expect(takes).toEqual([])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test("in a terminal session, a Send a Stop withdrew after its write, confirmed before its take reaches the disk, gets its take after a restart and nothing posted again", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await recordsFile(directory, {
    state: "withdrawn",
    row: MESSAGE_ATTEMPT_1_ROW,
    named: "attempt",
    withdrawal: { reason: "", recorded_at: 1, after_write: true },
    receipt: "written",
    posted: false,
  })
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const lost: TakenMessage[] = []
  const { takes, taken } = markedTakes(directory)
  try {
    const first = await sameWordsSession([], {
      directory,
      rowSync: sync,
      taken: async (take) => {
        lost.push(take)
      },
    })
    try {
      await first.session.recover()
      await first.session.router.idle()
      expect(first.receipts).toEqual([MESSAGE])
      expect(first.session.state.record(key)).toMatchObject({
        state: "withdrawn",
        receipt: "confirmed",
      })
      expect(lost).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await first.session.close()
    }
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set())
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      expect(restarted.receipts).toEqual([])
      expect(restarted.session.replies).toEqual([])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test("in a terminal session, a restored Send a Stop withdrew while its restore read had failed, whose own row a later read finds, keeps its take, also after a restart", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await receiptStatesFile(directory, "reserved", false)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const read = async (): Promise<ReadonlySet<string>> => new Set([MESSAGE_ATTEMPT_1_ROW])
  const { takes, taken } = markedTakes(directory)
  try {
    const first = await sameWordsSession([], {
      directory,
      rowSync: sync,
      nativeRows: { read },
      taken,
    })
    try {
      expect(first.session.state.transcriptUnread(key)).toBe(true)
      await first.session.state.withdraw(key, "")
      await first.session.recover()
      await first.session.router.idle()
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    } finally {
      await first.session.close()
    }
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
      expect(takes).toEqual([
        { sessionId: SESSION, messageId: MESSAGE },
        { sessionId: SESSION, messageId: MESSAGE },
      ])
      expect(await readdir(takenMessagesDirectory(directory, SESSION))).toEqual([
        takenMarkerName(MESSAGE),
      ])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

const COUNTED = "88888888-8888-4888-8888-888888888888"
const COUNTED_ATTEMPT_1_ROW = inboxAttemptUUID({ messageId: COUNTED, attempt: 1 })

async function reservedReceiptsFile(
  directory: string,
  messageIds: readonly string[],
  rows: readonly { readonly row: string; readonly message_id: string }[] = [],
): Promise<void> {
  const keys = messageIds.map((id) => `${id}#1`)
  await turnFile(directory, {
    handled: keys,
    rows: [...rows],
    receipt_states: keys.map((key) => [key, "reserved"]),
  })
}

async function receiptsSession(options: {
  readonly directory: string
  readonly nativeRows: ReadonlySet<string>
  readonly rowSync: NativeRowSync
  readonly taken: NonNullable<UserTurnRouterOptions["taken"]>
}) {
  const stateFile = userTurnStateFile(options.directory, SESSION)
  const state = userTurnState(
    stateFile,
    await readUserTurnState(stateFile),
    undefined,
    options.nativeRows,
    options.rowSync,
    { receiptBridge: true },
  )
  const receipts: string[] = []
  const stored = (id: string) => ({ message_id: id, body: "ship it", delivery: "steer" })
  const noLine = async (): Promise<never> => {
    throw new Error("this session writes no line to the bridge")
  }
  const router = createUserTurnRouter({
    taken: options.taken,
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
        recoverMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
        confirmMessageDeliveryWritten: async (id: string) => {
          receipts.push(id)
          return { ...stored(id), write_receipt: "written" }
        },
      } as unknown as DispatchClient),
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: modSession({ link: fakeMod().link, warn: () => undefined }),
    sessionId: () => SESSION,
    state,
    warn: () => undefined,
    inbox: {
      rows: "attempt",
      notification: noLine,
      receipts: { bind: () => undefined, rowSeen: noLine, heldThrough: () => false },
    },
  })
  const send = async (messageId: string): Promise<void> => {
    const write = await router.prepare(
      frame(personSends("ship it", { messageId, eventId: `evt-${messageId}` })),
      () => undefined,
      () => undefined,
    )
    await write?.handoff()
  }
  return { router, receipts, send }
}

test("in a pane beside a bridge that takes receipts, the frame of a Send the restore's read counted records its take", async () => {
  const directory = turnDirectory()
  await receiptStatesFile(directory, "reserved", false)
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  const session = await receiptsSession({
    directory,
    nativeRows: new Set([MESSAGE_ATTEMPT_1_ROW]),
    rowSync: sync,
    taken,
  })
  try {
    await session.send(MESSAGE)
    await session.router.idle()
    expect(session.receipts).toEqual([])
    expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await session.router.idle()
    await sync.close()
  }
})

test("in a pane beside a bridge that takes receipts, the rows' answer to a Send's frame records the take the restore's read kept for another Send", async () => {
  const directory = turnDirectory()
  await reservedReceiptsFile(
    directory,
    [MESSAGE, COUNTED],
    [{ row: MESSAGE_ATTEMPT_1_ROW, message_id: MESSAGE }],
  )
  const sync = await transcriptWithRow(directory, COUNTED_ATTEMPT_1_ROW, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  const session = await receiptsSession({
    directory,
    nativeRows: new Set([COUNTED_ATTEMPT_1_ROW]),
    rowSync: sync,
    taken,
  })
  try {
    await session.send(MESSAGE)
    await session.router.idle()
    expect(session.receipts).toEqual([])
    expect(await keptByTheGate(directory, [COUNTED])).toEqual([COUNTED])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: COUNTED }])
  } finally {
    await session.router.idle()
    await sync.close()
  }
})

test("in a pane beside a bridge that takes receipts, a second frame of a Send this process holds, whose write turns unknown during that frame's accept, goes back to the listener unresolved", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  const stateFile = userTurnStateFile(directory, SESSION)
  const state = userTurnState(
    stateFile,
    await readUserTurnState(stateFile),
    undefined,
    new Set(),
    undefined,
    { receiptBridge: true },
  )
  const stored = { message_id: MESSAGE, body: "ship it", delivery: "steer" }
  const accepts: string[] = []
  let acceptGate: Promise<void> | undefined
  const accept = async (kind: string) => {
    accepts.push(kind)
    await acceptGate
    return { ...stored, write_receipt: "pending" }
  }
  const decided = Promise.withResolvers<"taken">()
  let lines = 0
  const noLine = async (): Promise<never> => {
    throw new Error("this session writes no line marked row_seen")
  }
  const router = createUserTurnRouter({
    taken: async () => undefined,
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: () => accept("accept"),
        recoverMessageDelivery: () => accept("recover"),
        confirmMessageDeliveryWritten: async () => ({ ...stored, write_receipt: "written" }),
        getMessageThread: async () => {
          throw new Error("Dispatch's thread cannot be read")
        },
      } as unknown as DispatchClient),
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: modSession({ link: fakeMod().link, warn: () => undefined }),
    sessionId: () => SESSION,
    state,
    warn: () => undefined,
    inbox: {
      rows: "message",
      notification: async () => {
        lines += 1
        return { outcome: "held", code: "undecided", decided: decided.promise }
      },
      receipts: { bind: () => undefined, rowSeen: noLine, heldThrough: () => false },
    },
  })
  try {
    const firstEnds = Promise.withResolvers<void>()
    const first = await router.prepare(
      frame(personSends("ship it", { eventId: "evt-first" })),
      () => undefined,
      () => undefined,
      { handoffEnds: firstEnds.promise },
    )
    expect(await first?.handoff()).toMatchObject({ outcome: "held" })
    firstEnds.resolve()
    await until("the first frame's claim on the handoff to end", () => !frameOwnsHandoff(key))
    expect(router.holdsAttempt(key)).toBe(true)
    const released = Promise.withResolvers<void>()
    acceptGate = released.promise
    const second = router.prepare(
      frame(personSends("ship it", { eventId: "evt-second" })),
      () => undefined,
      () => undefined,
    )
    await until("the second frame's accept", () => accepts.length === 2)
    decided.resolve("taken")
    await until("the Send's write to turn unknown", () => state.nativeUnknown(key))
    expect(router.holdsAttempt(key)).toBe(true)
    released.resolve()
    const prepared = await second
    expect(prepared).toBeDefined()
    await expect(Promise.resolve(prepared?.handoff())).rejects.toBeInstanceOf(
      UserTurnAcceptanceUnresolvedError,
    )
    expect(lines).toBe(1)
  } finally {
    await router.idle()
  }
})

test("in a terminal session, a new Send's write whose row the mod names records the take the restore's read kept for another Send", async () => {
  const directory = turnDirectory()
  await reservedReceiptsFile(directory, [COUNTED])
  const sync = await transcriptWithRow(directory, COUNTED_ATTEMPT_1_ROW, MESSAGE_ATTEMPT_1_ROW)
  const { takes, taken } = markedTakes(directory)
  const session = await sameWordsSession([() => ({ as: "row", uuid: MESSAGE_ATTEMPT_1_ROW })], {
    directory,
    rowSync: sync,
    nativeRows: new Set([COUNTED_ATTEMPT_1_ROW]),
    taken,
  })
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    await session.session.router.idle()
    expect(session.receipts).toEqual([MESSAGE])
    expect(await keptByTheGate(directory, [COUNTED])).toEqual([COUNTED])
    expect(new Set(takes.map(({ messageId }) => messageId))).toEqual(new Set([MESSAGE, COUNTED]))
  } finally {
    await session.session.close()
    await sync.close()
  }
})

test.each([
  ["its row, which the mod reported before its answer", "row"],
  ["a fold that names its row", "fold"],
  ["a row that merged its frame", "merged"],
] as const)(
  "in a terminal session, a Send whose row lands as %s after the sync superseding its cannot-tell reply found it missing gets one write receipt from the next recovery pass",
  async (_name, landing) => {
    const directory = turnDirectory()
    const sync = await transcriptWithoutTheRow(directory)
    const reporter: { append?: (uuid: string) => void } = {}
    const takes: TakenMessage[] = []
    const live = await sameWordsSession(
      [
        () => {
          if (landing === "row") reporter.append?.("row-own")
          return { as: "row", uuid: "row-own" }
        },
      ],
      {
        directory,
        rowSync: sync,
        taken: async (take) => {
          takes.push(take)
        },
      },
    )
    reporter.append = live.append
    try {
      await expect(live.send(MESSAGE)).rejects.toThrow(TranscriptRowMissingError)
      await live.session.recover()
      await live.session.router.idle()
      await live.session.recover()
      expect(cannotTellOn(live, MESSAGE)).toBe(1)
      expect(live.receipts).toEqual([])
      const landed = {
        row: { type: "user", uuid: "row-own", message: { role: "user" } },
        fold: {
          type: "attachment",
          uuid: "fold-row",
          attachment: { type: "queued_command", source_uuid: "row-own", prompt: "ship it" },
        },
        merged: {
          type: "user",
          uuid: "merged-row",
          mergedSendUuids: ["row-own"],
          message: { role: "user" },
        },
      }[landing]
      await appendFile(join(directory, "transcript.jsonl"), `${JSON.stringify(landed)}\n`)
      if (landing === "fold") {
        live.session.observe({
          kind: "append",
          uuid: "fold-row",
          door: "delivery",
          origin: { kind: "sdk" },
          message: {
            type: "attachment",
            role: "user",
            content: [{ type: "text", text: "ship it" }],
          },
        })
      }
      if (landing === "merged") live.append("merged-row")
      await live.session.router.idle()
      expect(live.receipts).toEqual([])
      await live.session.recover()
      await live.session.router.idle()
      expect(live.receipts).toEqual([MESSAGE])
      expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      await live.session.recover()
      await live.session.router.idle()
      expect(live.receipts).toEqual([MESSAGE])
      expect(cannotTellOn(live, MESSAGE)).toBe(1)
      expect(handedOver(live)).toEqual([MESSAGE])
    } finally {
      await live.session.close()
      await sync.close()
    }
  },
)

test("in a terminal session, a written Send a receipt bridge's file left awaiting the bridge's take, withdrawn by a Stop after its write, gets one sync, one write receipt and the Stop's reply", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await turnFile(directory, {
    handled: [key],
    receipt_states: [[key, "written"]],
    take_pending: [key],
    withdrawn: [[key, "stopped"]],
    withdrawn_recorded_at: [[key, 1]],
    withdrawn_after_write: [key],
  })
  const syncs = { count: 0 }
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const receipts: string[] = []
  const stopReplies: string[] = []
  const stored = { message_id: MESSAGE, body: "ship it", delivery: "steer" }
  const mod = fakeMod()
  const session = await harness({
    link: mod.link,
    directory,
    rowSync: countedSync(sync, syncs),
    dispatch: async () =>
      ({
        recoverMessageDelivery: async () => ({ ...stored, write_receipt: "pending" }),
        confirmMessageDeliveryWritten: async (id: string) => {
          receipts.push(id)
          return { ...stored, write_receipt: "written" }
        },
        getMessageThread: async () => ({
          message: {
            id: MESSAGE,
            deliveries: [{ attempt: 1, withdrawn_at: null, reply_id: null }],
          },
          replies: [],
        }),
        deliveryReply: async (
          _resource: string,
          id: string,
          reply: { readonly error?: string },
        ) => {
          stopReplies.push(`${id}: ${reply.error ?? ""}`)
          return {}
        },
      }) as unknown as DispatchClient,
  })
  try {
    await session.recover()
    await session.router.idle()
    await session.recover()
    await session.router.idle()
    expect(syncs.count).toBe(1)
    expect(receipts).toEqual([MESSAGE])
    expect([
      ...stopReplies,
      ...session.replies.map((reply) => `${reply.delivery.id}: ${reply.error ?? reply.body ?? ""}`),
    ]).toEqual([`${MESSAGE}: ${STOP_WITHDREW_SEND}`])
    expect(mod.madeOf("session.message")).toEqual([])
    expect(session.state.withdrawal(key)).toBe("stopped")
  } finally {
    await session.close()
    await sync.close()
  }
})

test("in a terminal session, a written Send a receipt bridge's file left awaiting the bridge's take, withdrawn by a Stop after its write, keeps the take a pass's read kept when the process ends while that pass waits on Dispatch", async () => {
  const directory = turnDirectory()
  const key = `${MESSAGE}#1`
  await turnFile(directory, {
    handled: [key],
    receipt_states: [[key, "written"]],
    take_pending: [key],
    withdrawn: [[key, "stopped"]],
    withdrawn_recorded_at: [[key, 1]],
    withdrawn_after_write: [key],
  })
  const sync = await transcriptWithRow(directory, MESSAGE_ATTEMPT_1_ROW)
  const { taken } = markedTakes(directory)
  let alive = true
  const asked = Promise.withResolvers<void>()
  const ended = Promise.withResolvers<never>()
  try {
    const first = await harness({
      link: fakeMod().link,
      directory,
      rowSync: sync,
      taken: async (take) => {
        if (alive) await taken(take)
      },
      dispatch: async () =>
        ({
          recoverMessageDelivery: async () => {
            asked.resolve()
            return await ended.promise
          },
        }) as unknown as DispatchClient,
    })
    try {
      await first.state.handle(`${SAME_WORDS_SECOND}#1`)
      const recovering = first.recover()
      await asked.promise
      alive = false
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      expect(saved.attempts?.map((record) => record.key)).toContain(key)
      ended.reject(new Error("the process ended"))
      await recovering
      await first.router.idle()
    } finally {
      await first.close()
    }
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory, rowSync: sync, taken })
    try {
      await restarted.session.recover()
      await restarted.session.router.idle()
      expect(await recordedTakes(directory, SESSION)).toEqual(new Set([MESSAGE]))
      expect(await keptByTheGate(directory, [MESSAGE])).toEqual([MESSAGE])
    } finally {
      await restarted.session.close()
    }
  } finally {
    await sync.close()
  }
})

test.each([["pass"], ["frame"]] as const)(
  "in a terminal session, a Send whose own row and a held row's link the turn file both hold is taken alike by a recovery pass and its frame, the %s first",
  async (firstStep) => {
    const directory = turnDirectory()
    const first = await writingSession(directory)
    first.append("row-first")
    await first.session.router.idle()
    await first.session.state.delivered("row-own", MESSAGE, "identity", `${MESSAGE}#1`)
    await first.session.close()
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory })
    try {
      if (firstStep === "pass") {
        await restarted.session.recover()
        await restarted.send(MESSAGE)
      } else {
        await restarted.send(MESSAGE)
        await restarted.session.recover()
      }
      await restarted.session.close()
      expect(handedOver(restarted)).toEqual([])
      expect(restarted.receipts).toEqual([MESSAGE])
      expect(restarted.session.replies).toEqual([])
    } finally {
      await restarted.session.close()
    }
  },
)

test("in a terminal session, a retry after a card whose row the mod stamped by message is handed over once", async () => {
  const { session, mod, receipts } = await sameWordsSession([
    () => ({ as: "row", uuid: "row-retry" }),
  ])
  try {
    await session.state.delivered("row-card", MESSAGE, "identity")
    const retry = frame(personSends("ship it", { attempt: 2, eventId: "evt-retry" }))
    expect(await session.router.route(retry)).toBe(true)
    await session.router.idle()
    expect(mod.madeOf("session.message")).toHaveLength(1)
    expect(session.state.record(`${MESSAGE}#2`)).toMatchObject({ row: "row-retry" })
    expect(receipts).toEqual([MESSAGE])
  } finally {
    await session.close()
  }
})

test("a give-up whose save fails posts nothing and leaves the record as it was, so no pass posts its reply, and a later give-up that saves posts it once", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  const file = restarted.session.stateFile
  const key = `${MESSAGE}#1`
  const givenUp = () =>
    restarted.session.replies.filter((reply) => reply.error === GIVEN_UP_REPLIES.hook).length
  try {
    const { delivery } = frame(personSends("ship it", { eventId: `evt-${MESSAGE}` }))
    if (delivery === undefined) throw new Error("the frame names no delivery")
    await rename(file, `${file}.saved`)
    await mkdir(file)
    try {
      expect(await restarted.session.nativeRouter.answerGivenUp?.(delivery, "hook")).toBe(false)
      expect(restarted.session.replies).toEqual([])
    } finally {
      await rm(file, { recursive: true })
      await rename(`${file}.saved`, file)
    }
    expect(restarted.session.state.record(key)?.state).toBe("handed")
    await restarted.session.recover()
    await restarted.session.recover()
    expect(givenUp()).toBe(0)
    expect(restarted.session.state.record(key)?.state).toBe("handed")
    expect(await restarted.session.nativeRouter.answerGivenUp?.(delivery, "hook")).toBe(true)
    await restarted.session.recover()
    expect(givenUp()).toBe(1)
    expect(
      (await readUserTurnState(file)).attempts?.find((attempt) => attempt.key === key),
    ).toMatchObject({ state: "given-up", posted: true })
    expect(handedOver(restarted)).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

const OWED_REPLIES: readonly (readonly [
  string,
  string,
  (state: RecordTurnState, key: string) => Promise<void>,
])[] = [
  ["refusal", NATIVE_WRITE_REFUSED_REPLY, (state, key) => state.oweRefusal(key)],
  ["give-up", GIVEN_UP_REPLIES.hook, (state, key) => state.oweGivenUpReply(key, "hook")],
]
test.each(OWED_REPLIES)(
  "an owed %s reply posts nothing while its save fails, and once it saves posts once",
  async (_name, words, owe) => {
    const directory = turnDirectory()
    const first = await writingSession(directory)
    await first.session.close()
    resetUserTurnAcceptsForTests()
    const restarted = await sameWordsSession([], { directory })
    const file = restarted.session.stateFile
    const key = `${MESSAGE}#1`
    const posted = () => restarted.session.replies.filter((reply) => reply.error === words).length
    try {
      await owe(restarted.session.state, key)
      await rename(file, `${file}.saved`)
      await mkdir(file)
      try {
        await restarted.session.recover()
        expect(posted()).toBe(0)
      } finally {
        await rm(file, { recursive: true })
        await rename(`${file}.saved`, file)
      }
      await restarted.session.recover()
      await restarted.session.recover()
      expect(posted()).toBe(1)
      expect(
        (await readUserTurnState(file)).attempts?.find((attempt) => attempt.key === key),
      ).toMatchObject({ posted: true })
      expect(handedOver(restarted)).toEqual([])
    } finally {
      await restarted.session.close()
    }
  },
)

test("a give-up of a Send whose own row the turn file holds posts no give-up reply, and the next pass posts its write receipt", async () => {
  const directory = turnDirectory()
  const first = await writingSession(directory)
  await first.session.state.delivered("row-own", MESSAGE, "identity", `${MESSAGE}#1`)
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  try {
    const { delivery } = frame(personSends("ship it", { eventId: `evt-${MESSAGE}` }))
    if (delivery === undefined) throw new Error("the frame names no delivery")
    expect(await restarted.session.nativeRouter.answerGivenUp?.(delivery, "hook")).toBe(false)
    expect(restarted.session.replies).toEqual([])
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.receipts).toEqual([MESSAGE])
    expect(restarted.session.replies).toEqual([])
    expect(handedOver(restarted)).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a restart while a row of two Sends of its words the mod took as prompts is held answers each cannot-tell once and hands neither over", async () => {
  const directory = turnDirectory()
  const { session, first, second, firstSend, secondSend } = await twoWriting(directory)
  first.settle({ as: "prompt" })
  second.settle({ as: "prompt" })
  expect([await firstSend, await secondSend]).toEqual([true, true])
  await session.session.router.idle()
  await session.session.close()
  expect(session.receipts).toEqual([])
  expect(session.session.state.messageOf("row-first")).toBeUndefined()
  const saved = await readUserTurnState(session.session.stateFile)
  expect(saved.held_links).toEqual([
    [`${MESSAGE}#1`, "row-first"],
    [`${SAME_WORDS_SECOND}#1`, "row-first"],
  ])
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    await restarted.session.recover()
    await restarted.session.recover()
    expect([await restarted.send(MESSAGE), await restarted.send(SAME_WORDS_SECOND)]).toEqual([
      true,
      true,
    ])
    expect(handedOver(restarted)).toEqual([])
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    expect(cannotTellOn(restarted, SAME_WORDS_SECOND)).toBe(1)
    expect(restarted.receipts).toEqual([])
  } finally {
    await restarted.session.close()
  }
})

async function twoPrompted(clock: { at: number }, apart = 0) {
  const session = await sameWordsSession([], { now: () => clock.at })
  expect(await session.send(MESSAGE)).toBe(true)
  clock.at += apart
  expect(await session.send(SAME_WORDS_SECOND)).toBe(true)
  return session
}

async function rowOfTheWords(session: SameWordsSession, row: string): Promise<void> {
  session.append(row)
  await session.session.router.idle()
  await settled()
}

test("in a terminal session, two Sends of the same words the mod took as prompts each get their own row and receipt, once, when both rows came, and none before", async () => {
  const session = await twoPrompted({ at: 1_000_000 })
  try {
    await rowOfTheWords(session, "row-first")
    expect(session.receipts).toEqual([])
    await rowOfTheWords(session, "row-second")
    await waitFor(async () => session.receipts.length === 2, "both receipts")
    await session.session.recover()
    expect(session.receipts).toEqual([MESSAGE, SAME_WORDS_SECOND])
    expect(session.session.state.messageOf("row-first")).toBe(MESSAGE)
    expect(session.session.state.messageOf("row-second")).toBe(SAME_WORDS_SECOND)
    expect(session.session.replies).toEqual([])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, the second row of two Sends of the same words posts both receipts before any recovery pass runs", async () => {
  const session = await twoPrompted({ at: 1_000_000 })
  try {
    await rowOfTheWords(session, "row-first")
    await rowOfTheWords(session, "row-second")
    await waitFor(async () => session.receipts.length === 2, "both receipts with no pass")
    expect(session.receipts).toEqual([MESSAGE, SAME_WORDS_SECOND])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, two Sends of the same words whose rows did not both come by the group's end each get the cannot-tell reply once and no receipt, also after a later row", async () => {
  const clock = { at: 1_000_000 }
  const session = await twoPrompted(clock)
  try {
    await rowOfTheWords(session, "row-second")
    expect(session.receipts).toEqual([])
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    clock.at += ROW_SYNC_WAIT_MS
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    expect(cannotTellOn(session, MESSAGE)).toBe(1)
    expect(cannotTellOn(session, SAME_WORDS_SECOND)).toBe(1)
    for (const key of [`${MESSAGE}#1`, `${SAME_WORDS_SECOND}#1`]) {
      expect(session.session.state.record(key)).toMatchObject({
        state: "cannot-tell",
        cause: "same-words",
        posted: true,
      })
    }
    await rowOfTheWords(session, "row-late")
    await session.session.recover()
    expect(session.receipts).toEqual([])
    expect(session.session.replies).toHaveLength(2)
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a Send of a group whose cannot-tell fails to save at the group's end gets it at the next pass, and a later row of its words gives it no receipt", async () => {
  const clock = { at: 1_000_000 }
  const session = await twoPrompted(clock)
  const { state } = session.session
  const owe = state.oweCannotTell
  let failing = true
  Object.assign(state, {
    oweCannotTell: (key: string, cause: CannotTellCause) => {
      if (key !== `${MESSAGE}#1` || !failing) return owe(key, cause)
      failing = false
      return Promise.reject(new Error("the turn file could not be saved"))
    },
  })
  try {
    clock.at += UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    expect(cannotTellOn(session, MESSAGE)).toBe(0)
    expect(cannotTellOn(session, SAME_WORDS_SECOND)).toBe(1)
    await rowOfTheWords(session, "row-late")
    await session.session.recover()
    expect(cannotTellOn(session, MESSAGE)).toBe(1)
    await session.session.recover()
    expect(session.receipts).toEqual([])
    expect(session.session.state.messageOf("row-late")).toBeUndefined()
    expect(session.session.replies).toHaveLength(2)
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a lone Send the mod took as a prompt whose row never comes gets the cannot-tell reply once past its bound, and a later row of its words gives no receipt", async () => {
  const clock = { at: 1_000_000 }
  const session = await sameWordsSession([], { now: () => clock.at })
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    clock.at += ROW_SYNC_WAIT_MS
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    clock.at = 1_000_000 + UNKNOWN_SEND_BOUND_MS
    await session.session.recover()
    expect(cannotTellOn(session, MESSAGE)).toBe(1)
    expect(session.session.state.record(`${MESSAGE}#1`)).toMatchObject({
      state: "cannot-tell",
      cause: "prompt",
      posted: true,
    })
    await rowOfTheWords(session, "row-late")
    await session.session.recover()
    expect(session.receipts).toEqual([])
    expect(session.session.replies).toHaveLength(1)
    expect(session.mod.madeOf("session.message")).toHaveLength(1)
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a row of the words of a Send the mod took as a prompt and a Stop then withdrew gives it no receipt", async () => {
  const session = await sameWordsSession([])
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    await session.session.state.withdraw(`${MESSAGE}#1`, "")
    await rowOfTheWords(session, "row-first")
    expect(session.receipts).toEqual([])
    expect(session.session.state.messageOf("row-first")).toBeUndefined()
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a lone Send the mod took as a prompt takes a row of its words at once", async () => {
  const session = await sameWordsSession([])
  try {
    expect(await session.send(MESSAGE)).toBe(true)
    await rowOfTheWords(session, "row-first")
    await waitFor(async () => session.receipts.length === 1, "the lone Send's receipt")
    expect(session.session.state.messageOf("row-first")).toBe(MESSAGE)
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a Send that joins a group of its words 9.9 s after the first gets its full wait, so rows that come at 10.2 s get a receipt each", async () => {
  const clock = { at: 1_000_000 }
  const session = await twoPrompted(clock, 9_900)
  try {
    clock.at = 1_000_000 + 10_100
    await session.session.recover()
    expect(session.session.replies).toEqual([])
    clock.at = 1_000_000 + 10_200
    await rowOfTheWords(session, "row-first")
    await rowOfTheWords(session, "row-second")
    await waitFor(async () => session.receipts.length === 2, "both receipts")
    expect(session.receipts).toEqual([MESSAGE, SAME_WORDS_SECOND])
    expect(session.session.replies).toEqual([])
  } finally {
    await session.session.close()
  }
})

test("in a terminal session, a held row's link to a Send of its words goes when that Send's write is refused while another still writes", async () => {
  const directory = turnDirectory()
  const { session, first, firstSend } = await twoWriting(directory)
  first.settle(REFUSES_THE_ROW)
  expect(await firstSend).toBe("rejected")
  await session.session.close()
  expect(session.session.state.messageOf("row-first")).toBeUndefined()
  const saved = await readUserTurnState(session.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory, now: pastTheBound })
  try {
    const outcomes = [await restarted.send(MESSAGE), await restarted.send(SAME_WORDS_SECOND)]
    expect(handedOver(restarted)).toEqual([MESSAGE])
    expect(outcomes).toEqual([true, "refused"])
    expect(restarted.session.replies).toMatchObject([
      { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" },
    ])
    expect(saved.held_links).toEqual([[`${SAME_WORDS_SECOND}#1`, "row-first"]])
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a Send whose write the session refuses while a row of its words is held is handed over again after a restart", async () => {
  const directory = turnDirectory()
  const write = pendingAnswer()
  const first = await sameWordsSession([write.answer], { directory })
  const writing = first.send(MESSAGE).catch(() => "rejected")
  await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  first.append("row-first")
  await first.session.router.idle()
  expect(first.session.state.deliveredRowLink(MESSAGE)).toBe("words")
  write.settle(REFUSES_THE_ROW)
  expect(await writing).toBe("rejected")
  await first.session.close()
  const linked = first.session.state.deliveredRowLink(MESSAGE)
  const saved = await readUserTurnState(first.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  try {
    const outcome = await restarted.send(MESSAGE)
    expect(restarted.mod.madeOf("session.message")).toHaveLength(1)
    expect(outcome).toBe(true)
    expect(restarted.session.replies).toEqual([])
    expect(linked).toBeUndefined()
    expect(saved.held_links).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

test("in a terminal session, a held row released to a waiting Send of its words when the writing Send's write is refused takes its link away from that Send across a restart", async () => {
  const directory = turnDirectory()
  const write = pendingAnswer()
  const first = await sameWordsSession([() => ({ as: "prompt" }), write.answer], { directory })
  expect(await first.send(MESSAGE)).toBe(true)
  const writing = first.send(SAME_WORDS_SECOND).catch(() => "rejected")
  await waitFor(async () => first.mod.madeOf("session.message").length === 2, "the second write")
  first.append("row-first")
  await first.session.router.idle()
  expect(first.session.state.deliveredRowLink(SAME_WORDS_SECOND)).toBe("words")
  write.settle(REFUSES_THE_ROW)
  expect(await writing).toBe("rejected")
  await waitFor(
    async () => first.session.state.receiptConfirmed(`${MESSAGE}#1`),
    "the waiting Send's receipt",
  )
  await first.session.close()
  expect(first.session.state.messageOf("row-first")).toBe(MESSAGE)
  expect(first.receipts).toEqual([MESSAGE])
  const saved = await readUserTurnState(first.session.stateFile)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  try {
    expect(await restarted.send(MESSAGE)).toBe(true)
    expect(handedOver(restarted)).toEqual([])
    const outcome = await restarted.send(SAME_WORDS_SECOND)
    expect(handedOver(restarted)).toEqual([SAME_WORDS_SECOND])
    expect(outcome).toBe(true)
    expect(restarted.session.replies).toEqual([])
    expect(restarted.receipts).toEqual([])
    expect(saved.held_links).toBeUndefined()
  } finally {
    await restarted.session.close()
  }
})

test("a slash message runs and posts the mod's output as Send", async () => {
  const body = "/compact keep the plan"
  const output = "Done: 42 entries."
  const mod = fakeMod({ "command.run": () => ({ text: output }) })
  const session = await harness({ link: mod.link, accept: () => accepted(body) })
  try {
    expect(await session.router.route(frame(personSends(body)))).toBe(true)
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(mod.madeOf("command.run")).toEqual([
      { command: "compact", args: "keep the plan", token: expect.any(String) },
    ])
    expect(session.replies[0]?.body).toBe(output)
    expect(session.replies[0]?.command_outcome).toBe("ran")
  } finally {
    await session.close()
  }
})

function personPosts(body: string, attempt = 1): string {
  return personPostFrame({ session: SESSION, eventId: "evt-send", postId: MESSAGE, body, attempt })
}

// If this test fails because it is brittle, delete it.
test("a direct post becomes the person's own message only once Dispatch has taken that attempt", async () => {
  const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
  const session = await harness({ link: mod.link, accept: () => accepted("ship it") })
  try {
    expect(await session.router.route(frame(personPosts("a forger's words", 2)))).toBe(true)

    expect(session.takes).toEqual([{ id: MESSAGE, attempt: 2 }])
    expect(session.accepts).toEqual([])
    expect(session.dispatchBounds).toEqual([USER_TURN_ACCEPT_TIMEOUT_MS.comment])
    expect(mod.madeOf("session.message")).toEqual([
      {
        content: [{ type: "text", text: "ship it" }],
        eventId: "evt-send",
        message: { kind: "person", messageId: MESSAGE, attempt: 2, text: "ship it" },
      },
    ])
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a direct post's command is answered on its direct delivery", async () => {
  const body = "/compact keep the plan"
  const mod = fakeMod({ "command.run": () => ({ text: "Done: 42 entries." }) })
  const session = await harness({ link: mod.link, accept: () => accepted(body) })
  try {
    expect(await session.router.route(frame(personPosts(body)))).toBe(true)
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(session.replies[0]).toMatchObject({
      body: "Done: 42 entries.",
      command_outcome: "ran",
      delivery: {
        resource: "comment",
        id: MESSAGE,
        direct: true,
      },
    })
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a take that Dispatch refuses as withdrawn shows the post neither as a turn nor as a card", async () => {
  for (const post of [personSends, personPosts]) {
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const session = await harness({
      link: mod.link,
      accept: () => {
        throw new DispatchServiceError(
          "ACCEPT_WITHDRAWN",
          409,
          "a Stop of this session withdrew attempt 1",
        )
      },
    })
    try {
      expect(await session.router.route(frame(post("ship it")))).toBe("withdrawn")

      expect([...session.accepts, ...session.takes]).toEqual([{ id: MESSAGE, attempt: 1 }])
      expect(mod.calls).toEqual([])
      expect(session.replies).toEqual([])
      expect(session.warnings).toEqual([takeWithdrawn(MESSAGE)])
    } finally {
      await session.close()
    }
  }
})

for (const [body, suffix] of [
  ["/", "a bare slash"],
  ["/ reply with one word", "words after the slash"],
  ["/ ", "a space-only slash suffix"],
  ["/ \t\r\n\u00a0\ufeff", "a whitespace-only slash suffix"],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a nameless slash Send reports Claude Code's refusal with ${suffix}`, async () => {
    let live = SESSION
    const refusal =
      "the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"
    const mod = fakeMod({
      "command.run": () => {
        live = "ses_after_refusal"
        throw new Error(refusal)
      },
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted(body),
      sessionId: () => live,
    })
    try {
      const write = await session.nativeRouter.prepare(
        frame(personSends("/compact")),
        () => undefined,
        () => undefined,
      )
      expect(write?.acceptedKind).toBe("command")
      expect(mod.calls).toEqual([])
      expect(session.replies).toEqual([])
      await write?.handoff()
      await waitFor(async () => session.replies.length === 1, "the nameless command's refusal")
      expect(mod.calls).toEqual([
        {
          call: "command.run",
          args: { command: "", args: body.trim(), token: expect.any(String) },
        },
      ])
      expect(session.replies[0]).toMatchObject({
        body: `This message was not run: ${refusal}`,
        command_outcome: "refused",
        followUp: false,
      })
      expect(session.replySessions).toEqual([SESSION])
    } finally {
      await session.close()
    }
  })
}

test("a prepared slash Send runs only at handoff and replies for the session that accepted it", async () => {
  let live = SESSION
  const mod = fakeMod({
    "command.run": () => {
      live = "ses_after_clear"
      return { text: "The session was cleared." }
    },
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/clear"),
    sessionId: () => live,
  })
  try {
    const write = await session.nativeRouter.prepare(
      frame(personSends("/clear")),
      () => undefined,
      () => undefined,
    )
    expect(write?.acceptedKind).toBe("command")
    expect(mod.madeOf("command.run")).toEqual([])
    expect(session.replies).toEqual([])

    await write?.handoff()
    await waitFor(async () => session.replies.length === 1, "the command's reply after handoff")
    expect(mod.madeOf("command.run")).toEqual([{ command: "clear", token: expect.any(String) }])
    expect(live).toBe("ses_after_clear")
    expect(session.replySessions).toEqual([SESSION])
    expect(session.replies[0]).toMatchObject({
      body: "The session was cleared.",
      command_outcome: "ran",
      followUp: false,
    })
  } finally {
    await session.close()
  }
})

test("a command whose result puts its output in `context` reaches the person as the reply", async () => {
  const table = "## Context Usage\n\n**Model:** claude-haiku-4-5  \n**Tokens:** 32k / 200k (16%)"
  const mod = fakeMod({ "command.run": () => ({ context: [table] }) })
  const session = await harness({ link: mod.link, accept: () => accepted("/context") })
  try {
    expect(await session.router.route(frame(personSends("/context")))).toBe(true)
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(mod.madeOf("command.run")).toEqual([{ command: "context", token: expect.any(String) }])
    expect(session.replies.map((posted) => posted.body)).toEqual([table])
  } finally {
    await session.close()
  }
})

test("a command whose result carries no output is answered from the row Claude Code wrote", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/cost"),
    commandOutputMs: 500,
  })
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

    session.observe(commandEcho("cost", ""))
    session.observe(commandOutput("Total cost:            $0.0993"))
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
  } finally {
    await session.close()
  }
})

test("a command that printed nothing is answered saying so rather than with silence", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/clear"),
    commandOutputMs: 500,
  })
  try {
    expect(await session.router.route(frame(personSends("/clear")))).toBe(true)
    await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

    session.observe(commandEcho("clear", ""))
    session.observe(commandOutput(""))
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(session.replies.map((posted) => posted.body)).toEqual([commandPrintedNothing("/clear")])
    expect(session.replies[0]?.command_outcome).toBe("ran")
  } finally {
    await session.close()
  }
})

test("a command Claude Code runs under another name is still answered from that run's output", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/cost"),
    commandOutputMs: 500,
  })
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")
    expect(mod.madeOf("command.run")).toEqual([{ command: "cost", token: expect.any(String) }])

    session.observe(commandEcho("usage", ""))
    session.observe(commandOutput("Total cost:            $0.0993"))
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a command a person typed at the terminal is not the answer to one still waiting", async () => {
  const dialog = Promise.withResolvers<ModCallResults["command.run"]>()
  const mod = fakeMod({ "command.run": () => dialog.promise })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/cost"),
    commandEchoMs: 100,
    commandOutputMs: 100,
  })
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("Config dialog dismissed"))
    await settled()
    expect(session.replies).toEqual([])

    dialog.resolve({})
    await waitFor(async () => session.replies.length === 1, "the command's reply")

    expect(session.replies.map((posted) => posted.body)).toEqual([commandPrintedNothing("/cost")])
  } finally {
    await session.close()
  }
})

test("a command that has not ended in time is answered that it is waiting, and its output follows", async () => {
  const held = Promise.withResolvers<void>()
  const mod = fakeMod({
    "command.run": async () => {
      await held.promise
      return { text: "done at the terminal" }
    },
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/clear"),
    commandWaitingMs: 10,
  })
  try {
    await session.router.route(frame(personSends("/clear")))
    await waitFor(async () => session.replies.length === 1, "the waiting reply")

    expect(session.replies[0]?.body).toContain("/clear is still running")
    expect(session.replies[0]).not.toHaveProperty("command_outcome")

    held.resolve()
    await waitFor(async () => session.replies.length === 2, "the command's output")
    expect(session.replies.map((posted) => posted.body)).toEqual([
      expect.stringContaining("/clear is still running"),
      "done at the terminal",
    ])
    expect(session.replies[1]?.followUp).toBe(true)
    expect(session.replies[1]?.command_outcome).toBe("ran")
  } finally {
    held.resolve()
    await session.close()
  }
})

test("the refusal that follows a waiting reply for a Send asks Dispatch to post it", async () => {
  const held = Promise.withResolvers<void>()
  const mod = fakeMod({
    "command.run": async () => {
      await held.promise
      throw new Error("the terminal refused the command")
    },
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/clear"),
    commandWaitingMs: 10,
  })
  try {
    await session.router.route(frame(personSends("/clear")))
    await waitFor(async () => session.replies.length === 1, "the waiting reply")
    held.resolve()
    await waitFor(async () => session.replies.length === 2, "the command's refusal")

    expect(session.replies.map((posted) => posted.followUp === true)).toEqual([false, true])
    expect(session.replies[0]).not.toHaveProperty("command_outcome")
    expect(session.replies[1]).toMatchObject({
      body: "/clear was not run: the terminal refused the command",
      command_outcome: "refused",
    })
    expect(session.replySessions).toEqual([undefined, SESSION])
  } finally {
    held.resolve()
    await session.close()
  }
})

test("an answer ready while an earlier answer to its attempt is on its way waits for it and asks for a follow-up", async () => {
  const held = Promise.withResolvers<void>()
  const posting = Promise.withResolvers<void>()
  const posted = Promise.withResolvers<void>()
  let ran = false
  let open = 0
  let mostOpen = 0
  const mod = fakeMod({
    "command.run": async () => {
      await held.promise
      ran = true
      return { text: "done at the terminal" }
    },
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/clear"),
    commandWaitingMs: 10,
    replying: async (index) => {
      open++
      mostOpen = Math.max(mostOpen, open)
      if (index === 0) {
        posting.resolve()
        await posted.promise
      }
      open--
    },
  })
  try {
    await session.router.route(frame(personSends("/clear")))
    await posting.promise
    held.resolve()
    await until("the command's output", () => ran)
    await settled()
    expect(session.replies).toHaveLength(1)
    posted.resolve()
    await until("the command's output reply", () => session.replies.length === 2)
    expect(session.replies.map((reply) => reply.followUp === true)).toEqual([false, true])
    expect(mostOpen).toBe(1)
  } finally {
    held.resolve()
    posted.resolve()
    await session.close()
  }
})

for (const first of ["posted", "refused"] as const) {
  test(`a command's output after a waiting reply Dispatch ${first} posts nothing once a Stop withdrew the attempt`, async () => {
    const key = `${MESSAGE}#1`
    const held = Promise.withResolvers<void>()
    let ran = false
    const mod = fakeMod({
      "command.run": async () => {
        await held.promise
        ran = true
        return { text: "done at the terminal" }
      },
    })
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      accept: () => accepted("/clear"),
      commandWaitingMs: 10,
      replying: async (index) => {
        if (first === "refused" && index === 0) {
          throw new DispatchServiceError("REPLY_REFUSED", 422, "Dispatch refused the reply")
        }
      },
    })
    try {
      await session.router.route(frame(personSends("/clear")))
      await until("the waiting reply", () => session.replies.length === 1)
      await actOnAttempt(key, () => undefined)
      if (first === "refused") {
        expect(session.warnings).toEqual([
          expect.stringContaining(`a reply to message ${MESSAGE} was not posted`),
        ])
      }
      await session.state.withdraw(key, "")
      held.resolve()
      await until("the command's output", () => ran)
      await until("the refresh before the command's answer", () =>
        session.order.includes("refresh"),
      )
      await actOnAttempt(key, () => undefined)
      expect(session.replies).toHaveLength(1)
      expect(session.replies[0]?.body).toContain("/clear is still running")
      expect(session.replies[0]?.followUp).toBe(false)
    } finally {
      held.resolve()
    }
  })
}

test("a Stop that withdraws a terminal Send while its record saves handed leaves it withdrawn, with nothing handed over, also after a restart", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const prompt = (): ModCallResults["session.message"] => ({ as: "prompt" })
  const accept = () => ({ ...accepted("ship it"), write_receipt: "pending" })
  const mod = fakeMod({ "session.message": prompt })
  const session = await harness({ directory, link: mod.link, accept })
  const saving = Promise.withResolvers<void>()
  const saved = Promise.withResolvers<void>()
  const handOver = session.state.handOver
  session.state.handOver = async (handed) => {
    const save = handOver(handed)
    saving.resolve()
    await saved.promise
    return save
  }
  try {
    const sending = session.router.route(frame(personSends("ship it")))
    await saving.promise
    expect(session.nativeRouter.canWithdraw(key)).toBe(true)
    await session.state.withdraw(key, "")
    saved.resolve()
    expect(await sending).toBe("withdrawn")
    expect(mod.madeOf("session.message")).toEqual([])
  } finally {
    saved.resolve()
    await session.close()
  }
  resetUserTurnAcceptsForTests()
  const restartedMod = fakeMod({ "session.message": prompt })
  const restarted = await harness({
    directory,
    link: restartedMod.link,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async (id: string) => ({ ...accept(), message_id: id }),
      }) as unknown as DispatchClient,
  })
  try {
    expect(restarted.state.withdrawal(key)).toBe("")
    expect(restarted.state.record(key)?.state).toBe("withdrawn")
    expect(await restarted.router.route(frame(personSends("ship it")))).toBe("withdrawn")
    expect(restartedMod.madeOf("session.message")).toEqual([])
  } finally {
    await restarted.close()
  }
})

test("a Stop that leaves a terminal Send unknown while its record saves handed keeps the frame from handing it over", async () => {
  const key = `${MESSAGE}#1`
  const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
  const session = await harness({
    link: mod.link,
    accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
  })
  const saving = Promise.withResolvers<void>()
  const saved = Promise.withResolvers<void>()
  const handOver = session.state.handOver
  session.state.handOver = async (handed, ...rest) => {
    const save = handOver(handed, ...rest)
    saving.resolve()
    await saved.promise
    return save
  }
  try {
    const sending = session.router.route(frame(personSends("ship it"))).catch(() => "rejected")
    await saving.promise
    await session.nativeRouter.coverHanded()
    saved.resolve()
    await sending
    await session.router.idle()
    expect(mod.madeOf("session.message")).toEqual([])
    expect(session.state.record(key)).toMatchObject({ state: "cannot-tell", cause: "unknown" })
  } finally {
    saved.resolve()
    await session.close()
  }
})

type OpenWrite = PromiseWithResolvers<ModCallResults["session.message"]>

function openWrite(): OpenWrite {
  const write = Promise.withResolvers<ModCallResults["session.message"]>()
  void write.promise.catch(() => undefined)
  return write
}

const NOTHING_WRITTEN: readonly (readonly [string, (write: OpenWrite) => void])[] = [
  ["drops it as a prompt", (write) => write.resolve(DROPS_THE_PROMPT)],
  ["refuses its row", (write) => write.resolve(REFUSES_THE_ROW)],
  [
    "refuses it at its composer",
    (write) => write.resolve({ as: "prompt", deny: HOST_STOPPED, wrote: "nothing" }),
  ],
  ["never got its request", (write) => write.reject(notSent())],
]

test.each(
  NOTHING_WRITTEN.flatMap(([name, refuse]) =>
    (
      ["before the Send's bound", "past the Send's bound, after its cannot-tell reply"] as const
    ).map((when) => [name, when, refuse] as const),
  ),
)(
  "in a terminal session, a Send a Stop covered whose write the mod then refuses where it %s, %s, settles failed once with the never-took reply, and is never written again",
  async (_name, when, refuse) => {
    const key = `${MESSAGE}#1`
    let clock = 1_000_000
    const write = openWrite()
    const live = await sameWordsSession([() => write.promise], { now: () => clock })
    const channel = stopChannel(live.session)
    try {
      const sending = live.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      expect(await stop.finish([])).toEqual([])
      const cannotTell = when === "before the Send's bound" ? [] : [NATIVE_WRITE_UNKNOWN_REPLY]
      if (cannotTell.length > 0) {
        clock += UNKNOWN_SEND_BOUND_MS
        await live.session.recover()
        await live.session.router.idle()
        expect(live.session.replies.map(({ error }) => error)).toEqual(cannotTell)
      }
      refuse(write)
      await sending
      await live.session.router.idle()
      expect(live.session.replies.map(({ error, body }) => error ?? body)).toEqual([
        ...cannotTell,
        NATIVE_WRITE_REFUSED_REPLY,
      ])
      expect(live.session.state.record(key)).toMatchObject({ state: "refused", posted: true })
      await live.send(MESSAGE).catch(() => undefined)
      await live.session.recover()
      await live.session.router.idle()
      expect(handedOver(live)).toEqual([MESSAGE])
      expect(live.session.replies).toHaveLength(cannotTell.length + 1)
      const second = channel.markWaitingPersonMessages()
      expect(await second.ids?.()).toEqual([])
      expect(await second.finish([])).toEqual([])
    } finally {
      await live.session.close()
    }
  },
)

test.each(NOTHING_WRITTEN)(
  "in a terminal session, a Send whose first write the mod answered late, and whose second write a Stop covered, keeps the cannot-tell reply it got at its bound and asks Dispatch to clear no handoff when the mod then refuses that write where it %s",
  async (_name, refuse) => {
    const key = `${MESSAGE}#1`
    let clock = 1_000_000
    const first = lateAnswer()
    const second = openWrite()
    const live = await sameWordsSession([first.answer, () => second.promise], {
      now: () => clock,
    })
    const channel = stopChannel(live.session)
    try {
      const sending = live.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the first write")
      first.late()
      await sending
      expect(live.session.state.record(key)).toMatchObject({ state: "handed", wrote: "unknown" })
      const resending = live.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => live.mod.madeOf("session.message").length === 2, "the second write")
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      expect(await stop.finish([])).toEqual([])
      clock += UNKNOWN_SEND_BOUND_MS
      await live.session.recover()
      await live.session.router.idle()
      expect(cannotTellOn(live, MESSAGE)).toBe(1)
      refuse(second)
      await resending
      await live.session.router.idle()
      await live.session.recover()
      await live.session.router.idle()
      expect(live.session.handoffs).not.toContain(`clear ${key}`)
      expect(live.session.replies.map(({ error, body }) => error ?? body)).toEqual([
        NATIVE_WRITE_UNKNOWN_REPLY,
      ])
      expect(live.session.state.record(key)).toMatchObject({
        state: "cannot-tell",
        posted: true,
        wrote: "unknown",
      })
    } finally {
      await live.session.close()
    }
  },
)

test("in a terminal session, a Send a Stop covered whose cannot-tell reply posted at its bound, though its record of that reply did not save, gets the never-took reply posted over it once when the mod then refuses its row", async () => {
  const key = `${MESSAGE}#1`
  let clock = 1_000_000
  const write = openWrite()
  const live = await sameWordsSession([() => write.promise], { now: () => clock })
  const channel = stopChannel(live.session)
  const answerPosted = live.session.state.answerPosted
  live.session.state.answerPosted = async (each, posted) => {
    if (posted.state === "cannot-tell") throw new Error("the turn file cannot be written")
    return answerPosted(each, posted)
  }
  try {
    const sending = live.send(MESSAGE).catch(() => "rejected")
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    clock += UNKNOWN_SEND_BOUND_MS
    for (let pass = 0; pass < 2; pass++) {
      await live.session.recover()
      await live.session.router.idle()
    }
    expect(live.session.replies.map(({ error }) => error)).toEqual([NATIVE_WRITE_UNKNOWN_REPLY])
    expect(live.session.state.record(key)).toMatchObject({ state: "cannot-tell", posted: false })
    write.resolve(REFUSES_THE_ROW)
    await sending
    await live.session.router.idle()
    expect(live.session.replies.map(({ error }) => error)).toEqual([
      NATIVE_WRITE_UNKNOWN_REPLY,
      NATIVE_WRITE_REFUSED_REPLY,
    ])
    expect(live.session.state.record(key)).toMatchObject({ state: "refused", posted: true })
    await live.session.recover()
    await live.session.router.idle()
    expect(live.session.replies).toHaveLength(2)
  } finally {
    await live.session.close()
  }
})

async function stoppingSession(write: PendingAnswer, directory?: string) {
  let channel: ChannelDeliveryPath | undefined
  const live = await sameWordsSession([write.answer], {
    ...(directory === undefined ? {} : { directory }),
    stopsSettled: () => channel?.stopsSettled() ?? Promise.resolve(),
  })
  channel = stopChannel(live.session)
  return { live, channel }
}

const DROPPED = {
  as: "prompt",
  deny: "a UserPromptSubmit hook blocked it",
  wrote: "nothing",
} as const

test.each([["before the Stop's outcome"], ["after its cover, before its save lands"]] as const)(
  "in a terminal session, a refusal that wrote nothing landing %s waits for the Stop's answer, which names nothing, then settles the Send failed once",
  async (when) => {
    const key = `${MESSAGE}#1`
    const write = pendingAnswer()
    const { live, channel } = await stoppingSession(write)
    const covering = Promise.withResolvers<void>()
    const coverSaved = Promise.withResolvers<void>()
    const stopCovered = live.session.state.stopCovered
    live.session.state.stopCovered = async (...args) => {
      const save = stopCovered(...args)
      covering.resolve()
      await coverSaved.promise
      return save
    }
    let stop: StopQueueMark | undefined
    let finishing: Promise<readonly unknown[] | undefined> | undefined
    try {
      const sending = live.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
      stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      if (when === "before the Stop's outcome") {
        write.settle(DROPPED)
        await settled()
        expect(live.session.replies).toEqual([])
        finishing = stop.finish([])
      } else {
        finishing = stop.finish([])
        await covering.promise
        write.settle(DROPPED)
        await settled()
      }
      expect(live.session.replies).toEqual([])
      coverSaved.resolve()
      expect(await finishing).toEqual([])
      await sending
      await live.session.router.idle()
      expect(live.session.replies.map(({ error, body }) => error ?? body)).toEqual([
        NATIVE_WRITE_REFUSED_REPLY,
      ])
      expect(live.session.state.withdrawal(key)).toBeUndefined()
      expect(live.session.state.record(key)).toMatchObject({ state: "refused", posted: true })
      await live.send(MESSAGE).catch(() => undefined)
      expect(handedOver(live)).toEqual([MESSAGE])
    } finally {
      coverSaved.resolve()
      await (finishing ?? stop?.finish([]))?.catch(() => undefined)
      await live.session.close()
    }
  },
)

test("in a terminal session, a refusal that wrote nothing landing before the answer of a Stop that did not take gets the ordinary handling", async () => {
  const key = `${MESSAGE}#1`
  const write = pendingAnswer()
  const { live, channel } = await stoppingSession(write)
  let stop: StopQueueMark | undefined
  let finishing: Promise<unknown> | undefined
  try {
    const sending = live.send(MESSAGE).catch(() => "rejected")
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    write.settle(DROPPED)
    await settled()
    expect(live.session.replies).toEqual([])
    finishing = stop.finish(undefined)
    await finishing
    await sending
    await live.session.router.idle()
    expect(live.session.replies.map(({ error, body }) => error ?? body)).toEqual([
      "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
    ])
    expect(live.session.state.record(key)).toMatchObject({ state: "refused", posted: true })
  } finally {
    await (finishing ?? stop?.finish(undefined))?.catch(() => undefined)
    await live.session.close()
  }
})

test("in a terminal session, a restart between a refusal that wrote nothing and the covering Stop's answer settles the Send failed once and hands nothing over", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const write = pendingAnswer()
  const { live, channel } = await stoppingSession(write, directory)
  const answerHeld = Promise.withResolvers<void>()
  const stopCovered = live.session.state.stopCovered
  live.session.state.stopCovered = async (...args) => {
    await stopCovered(...args)
    await answerHeld.promise
  }
  let file: string
  try {
    void live.send(MESSAGE).catch(() => undefined)
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    void stop.finish([]).catch(() => undefined)
    await waitFor(async () => live.session.state.coveredByStop(key), "the cover")
    write.settle(DROPPED)
    await waitFor(
      async () =>
        (await readUserTurnState(live.session.stateFile)).attempts?.find(
          (attempt) => attempt.key === key,
        )?.wrote === "refused",
      "the refusal's save",
    )
    file = readFileSync(live.session.stateFile, "utf8")
  } finally {
    answerHeld.resolve()
    await live.session.router.idle()
    await live.session.close()
  }
  await writeFile(live.session.stateFile, file)
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([], { directory })
  try {
    expect(restarted.session.state.record(key)).toMatchObject({ state: "refused", posted: false })
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(restarted.session.replies.map(({ error, body }) => error ?? body)).toEqual([
      NATIVE_WRITE_REFUSED_REPLY,
    ])
    await restarted.send(MESSAGE).catch(() => undefined)
    await restarted.session.router.idle()
    expect(handedOver(restarted)).toEqual([])
    expect(restarted.session.replies).toHaveLength(1)
  } finally {
    await restarted.session.close()
  }
})

test.each([
  ["a refusal", { ok: false, error: "the bridge refused the line" }, NATIVE_WRITE_REFUSED_REPLY],
  [
    "a hook's lasting drop",
    { ok: false, error: "a UserPromptSubmit hook blocked it", drop: "hook" },
    GIVEN_UP_REPLIES.hook,
  ],
] as const)(
  "in a Legion pane, a Send a Stop covered whose line the bridge then answers with %s settles failed once, and gets no second line",
  async (_name, answer, reply) => {
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const line = Promise.withResolvers<never>()
    void line.promise.catch(() => undefined)
    const live = await harness({
      link: fakeMod({}).link,
      dispatch: pendingReceiptDispatch(),
      inbox: async (sent) => {
        lines.push(sent)
        return lines.length === 1 ? line.promise : new Promise(() => undefined)
      },
      inboxRows: "attempt",
    })
    try {
      const sending = live.router.route(frame(personSends("ship it"))).catch(() => "rejected")
      await waitFor(async () => lines.length === 1, "the line to the bridge")
      const stop = stopChannel(live, true).markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([])
      expect(await stop.finish([])).toEqual([])
      line.reject(refusal(MESSAGE, { ...answer }, "the line"))
      await sending
      await live.router.idle()
      expect(live.replies.map(({ error }) => error)).toEqual([reply])
      await live.router.route(frame(personSends("ship it"))).catch(() => undefined)
      expect(lines).toHaveLength(1)
    } finally {
      await live.close()
    }
  },
)

const droppingSession = (replying: (index: number) => Promise<void>, repliesLand = false) =>
  harness({
    link: fakeMod({
      "session.message": () => ({
        as: "prompt",
        deny: "a UserPromptSubmit hook blocked it",
        wrote: "nothing",
      }),
    }).link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
        recoverMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
      }) as unknown as DispatchClient,
    replying,
    repliesLand,
  })

test("a dropped prompt whose reply's post fails is answered once by the next recovery pass", async () => {
  const key = `${MESSAGE}#1`
  const session = await droppingSession(async (index) => {
    if (index === 0) throw new Error("Dispatch is unreachable")
  })
  try {
    await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await session.router.idle()
    expect(session.replies.map(({ error, body }) => error ?? body)).toEqual([
      "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
    ])
    await session.recover()
    await session.router.idle()
    expect(session.replies.map(({ error, body }) => error ?? body).slice(1)).toEqual([
      NATIVE_WRITE_REFUSED_REPLY,
    ])
    expect(session.state.record(key)).toMatchObject({ state: "refused", posted: true })
    await session.recover()
    await session.router.idle()
    expect(session.replies).toHaveLength(2)
  } finally {
    await session.close()
  }
})

test("a dropped prompt whose reply landed with its answer lost gets no second reply", async () => {
  const session = await droppingSession(async () => undefined, true)
  try {
    await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await session.router.idle()
    await session.recover()
    await session.router.idle()
    expect(session.replies).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("in a terminal session, a guarded recovery the mod answers expired after its prompt hook took the Send gets no refusal reply and no second write", async () => {
  const key = `${MESSAGE}#1`
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt", deny: HOST_STOPPED, wrote: "nothing" }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({
      kind: "refused",
      reason: "the guarded composer input expired",
      wrote: "maybe",
    }),
  })
  const session = await harness({
    link: mod.link,
    accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  try {
    await expect(session.router.route(frame(personSends("ship it")))).rejects.toThrow(
      "the guarded composer input expired",
    )
    expect(session.state.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
    await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await session.router.idle()
    expect(mod.madeOf("session.message")).toHaveLength(1)
    expect(
      session.replies.filter((reply) => reply.error === "the guarded composer input expired"),
    ).toEqual([])
  } finally {
    await session.close()
  }
})

test("in a Legion pane, a Send a Stop left unknown is withdrawn and named by a later Stop whose bridge removed its line untaken", async () => {
  const key = `${MESSAGE}#1`
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const line = Promise.withResolvers<never>()
  void line.promise.catch(() => undefined)
  const live = await harness({
    link: fakeMod({}).link,
    dispatch: pendingReceiptDispatch(),
    inbox: async (sent) => {
      lines.push(sent)
      return line.promise
    },
    inboxRows: "attempt",
  })
  try {
    const sending = live.router.route(frame(personSends("ship it"))).catch(() => "rejected")
    await waitFor(async () => lines.length === 1, "the line to the bridge")
    const first = stopChannel(live, true).markWaitingPersonMessages()
    expect(await first.ids?.()).toEqual([])
    expect(await first.finish([])).toEqual([])
    line.reject(new InboxUnansweredError(MESSAGE, new Error("the bridge's connection ended")))
    await sending
    await live.router.idle()
    expect(live.state.record(key)).toMatchObject({ state: "cannot-tell", cause: "unknown" })
    const second = stopChannel(live, true).markWaitingPersonMessages()
    expect(await second.ids?.()).toEqual([])
    expect(await second.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(live.state.withdrawal(key)).toBe("")
  } finally {
    await live.close()
  }
})

test.each([["lands"], ["fails"]] as const)(
  "in a Legion pane, a Send whose Stop mark's cannot-tell reply posted gets the withdrawn-late reply once a later Stop's bridge removes its line untaken, where that reply's first post %s, and once more from the next pass where it failed",
  async (first) => {
    const key = `${MESSAGE}#1`
    let clock = 1_000_000
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const line = Promise.withResolvers<never>()
    void line.promise.catch(() => undefined)
    const live = await harness({
      link: fakeMod({}).link,
      dispatch: pendingReceiptDispatch(),
      inbox: async (sent) => {
        lines.push(sent)
        return line.promise
      },
      inboxRows: "message",
      now: () => clock,
      replying: async (index) => {
        if (first === "fails" && index === 1) throw new Error("Dispatch is unreachable")
      },
    })
    try {
      const sending = live.router.route(frame(personSends("ship it"))).catch(() => "rejected")
      await waitFor(async () => lines.length === 1, "the line to the bridge")
      const firstStop = stopChannel(live, true).markWaitingPersonMessages("turn-1")
      expect(await firstStop.ids?.()).toEqual([])
      expect(await firstStop.finish([])).toEqual([])
      line.reject(new InboxUnansweredError(MESSAGE, new Error("the bridge's connection ended")))
      await sending
      await live.router.idle()
      clock += UNKNOWN_SEND_BOUND_MS + 1
      await live.recover()
      await live.router.idle()
      expect(live.replies.map(({ error }) => error)).toEqual([NATIVE_WRITE_UNKNOWN_REPLY])
      expect(live.state.record(key)).toMatchObject({ state: "cannot-tell", posted: true })
      const second = stopChannel(live, true).markWaitingPersonMessages("turn-2")
      expect(await second.ids?.()).toEqual([])
      expect(await second.finish([MESSAGE])).toEqual([])
      await live.router.idle()
      const reason = "withdrawn by a stop of turn turn-2"
      const late = [bridgeWithdrewReply(reason)]
      if (first === "fails") {
        expect(live.replies.map(({ error }) => error)).toEqual([
          NATIVE_WRITE_UNKNOWN_REPLY,
          ...late,
        ])
        expect(
          (await readUserTurnState(live.stateFile)).attempts?.find((each) => each.key === key),
        ).toMatchObject({ state: "refused", posted: false, withdrawn_late: reason })
        await live.recover()
        await live.router.idle()
        late.push(bridgeWithdrewReply(reason))
      }
      expect(live.replies.map(({ error }) => error)).toEqual([NATIVE_WRITE_UNKNOWN_REPLY, ...late])
      expect(live.state.record(key)).toMatchObject({ state: "refused", posted: true })
      await live.recover()
      await live.router.idle()
      expect(live.replies).toHaveLength(1 + late.length)
    } finally {
      await live.close()
    }
  },
)

async function recordingSession(
  order: string[],
  record?: () => Promise<unknown>,
  card = false,
  retryAfter?: UserTurnRouterOptions["retryAfter"],
): Promise<Harness> {
  const handoffs: string[] = []
  const mod = fakeMod({
    "session.message": () => {
      order.push(`write after ${handoffs.length} records`)
      return { as: "prompt" }
    },
  })
  const session = await harness({
    link: mod.link,
    ...(retryAfter === undefined ? {} : { retryAfter }),
    dispatch: async () =>
      withHandoffRoutes(
        {
          acceptMessageDelivery: async (id: string) => ({
            ...accepted("ship it"),
            message_id: id,
            ...(card ? {} : { write_receipt: "pending" }),
          }),
          recordMessageDeliveryHandoff: async (id: string, attempt: number) => {
            await record?.()
            handoffs.push(`record ${id}#${attempt}`)
            return accepted("ship it")
          },
        } as unknown as DispatchClient,
        handoffs,
      ),
  })
  const handOver = session.state.handOver
  session.state.handOver = (...args) => {
    order.push(`handed after ${handoffs.length} records`)
    return handOver(...args)
  }
  return { ...session, handoffs }
}

test.each<[string, (() => Promise<unknown>) | undefined, boolean, string[]]>([
  [
    "Dispatch takes the record",
    undefined,
    false,
    ["handed after 1 records", "write after 1 records"],
  ],
  [
    "Dispatch has no handoff route",
    async () => {
      throw new DispatchServiceError("NO_ROUTE", 404, "no route for POST")
    },
    false,
    ["handed after 0 records", "write after 0 records"],
  ],
  ["the frame is a card", undefined, true, ["handed after 0 records", "write after 0 records"]],
])(
  "in a terminal session, where %s, the Send's handoff record comes before its handed save and its write",
  async (_name, record, card, expected) => {
    const order: string[] = []
    const session = await recordingSession(order, record, card)
    try {
      await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
      await session.router.idle()
      expect(order).toEqual(expected)
    } finally {
      await session.close()
    }
  },
)

test("in a terminal session, where Dispatch fails the Send's handoff record, the Send waits for it with nothing written, and goes once Dispatch takes it", async () => {
  const key = `${MESSAGE}#1`
  const order: string[] = []
  const retries: (() => void)[] = []
  let fails = true
  const session = await recordingSession(
    order,
    async () => {
      if (fails) throw new DispatchServiceError("INTERNAL", 500, "the record could not be saved")
    },
    false,
    (retry) => {
      retries.push(retry)
    },
  )
  try {
    const routed = session.router.route(frame(personSends("ship it")))
    await waitFor(async () => retries.length > 0, "the record's next try")
    expect(order).toEqual([])
    expect(session.state.record(key)).toMatchObject({ state: "reserved" })
    fails = false
    for (const retry of retries.splice(0)) retry()
    await routed
    await session.router.idle()
    expect(order).toEqual(["handed after 1 records", "write after 1 records"])
  } finally {
    await session.close()
  }
})

test("in a terminal session, a refusal that wrote nothing clears the handoff record before its save", async () => {
  const key = `${MESSAGE}#1`
  const events: string[] = []
  const mod = fakeMod({
    "session.message": () => ({ as: "row", deny: "the session is busy", wrote: "nothing" }),
  })
  const session = await harness({
    link: mod.link,
    accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
  })
  const writeRefused = session.state.writeRefused
  session.state.writeRefused = (...args) => {
    events.push(`refusal saved after ${session.handoffs.join(", ")}`)
    return writeRefused(...args)
  }
  try {
    await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await session.router.idle()
    expect(events).toEqual([`refusal saved after record ${key}, clear ${key}`])
    expect(session.state.record(key)).toMatchObject({ state: "reserved" })
    expect(session.handoffs).toEqual([`record ${key}`, `clear ${key}`])
  } finally {
    await session.close()
  }
})

test("in a terminal session, a refusal that wrote nothing after a /clear clears the handoff record as the session that accepted the Send", async () => {
  let current = SESSION
  const calls: string[] = []
  type HandoffInput = Parameters<DispatchClient["recordMessageDeliveryHandoff"]>[2]
  const session = await harness({
    link: fakeMod({
      "session.message": () => {
        current = "ses_cleared"
        return { as: "row", deny: "the session is busy", wrote: "nothing" }
      },
    }).link,
    sessionId: () => current,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
        recordMessageDeliveryHandoff: async (
          _id: string,
          _attempt: number,
          input: HandoffInput,
        ) => {
          calls.push(`record as ${input.actor.id}`)
          return accepted("ship it")
        },
        clearMessageDeliveryHandoff: async (_id: string, _attempt: number, input: HandoffInput) => {
          calls.push(`clear as ${input.actor.id}`)
          return accepted("ship it")
        },
      }) as unknown as DispatchClient,
  })
  try {
    await session.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await session.router.idle()
    expect(calls).toEqual([`record as ${SESSION}`, `clear as ${SESSION}`])
  } finally {
    await session.close()
  }
})

test("in a terminal session, a refusal's clear that fails is owed, asked again after a restart, and the next offer's record waits for it", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const calls: string[] = []
  let clears = 0
  const dispatch = (clearFails: () => boolean) => async () =>
    ({
      acceptMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
      recoverMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
      recordMessageDeliveryHandoff: async () => {
        calls.push("record")
        return accepted("ship it")
      },
      clearMessageDeliveryHandoff: async () => {
        clears += 1
        calls.push(clearFails() ? "clear refused" : "clear")
        if (clearFails()) throw new Error("Dispatch is unreachable")
        return accepted("ship it")
      },
    }) as unknown as DispatchClient
  const first = await harness({
    directory,
    link: fakeMod({
      "session.message": () => ({ as: "row", deny: "the session is busy", wrote: "nothing" }),
    }).link,
    dispatch: dispatch(() => true),
  })
  try {
    await first.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await first.router.idle()
    expect(calls).toEqual(["record", "clear refused"])
    expect((await readUserTurnState(first.stateFile)).handoff_clears).toEqual([key])
    await first.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await first.router.idle()
    expect(calls).toEqual(["record", "clear refused", "clear refused"])
  } finally {
    await first.close()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await harness({
    directory,
    link: fakeMod({ "session.message": () => ({ as: "prompt" }) }).link,
    dispatch: dispatch(() => false),
  })
  try {
    await restarted.recover()
    await restarted.router.idle()
    expect(calls.slice(3)).toEqual(["clear"])
    expect((await readUserTurnState(restarted.stateFile)).handoff_clears).toBeUndefined()
    await restarted.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await restarted.router.idle()
    expect(calls.slice(3)).toEqual(["clear", "record"])
    expect(clears).toBe(3)
  } finally {
    await restarted.close()
  }
})

test("in a terminal session, a refusal after an offer a restart cut short posts no clear of the handoff record", async () => {
  const directory = turnDirectory()
  const first = await sameWordsSession([pendingAnswer().answer], { directory })
  void first.send(MESSAGE).catch(() => undefined)
  await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  await first.session.close()
  resetUserTurnAcceptsForTests()
  const restarted = await sameWordsSession([() => Promise.reject(notSent())], { directory })
  try {
    await restarted.send(MESSAGE).catch(() => undefined)
    await restarted.session.router.idle()
    expect(restarted.mod.madeOf("session.message")).toHaveLength(1)
    expect(restarted.session.handoffs).toEqual([`record ${MESSAGE}#1`])
  } finally {
    await restarted.session.close()
  }
})

test.each([
  ["saved", { as: "prompt", record: "saved" }, "saved"],
  ["unsaved", { as: "prompt", record: "unsaved" }, "unsaved"],
  ["named by no field", { as: "prompt" }, "unsaved"],
] as const)(
  "in a terminal session, a write the mod answered with its record %s saves that with the Send's record",
  async (_name, answer, saved) => {
    const key = `${MESSAGE}#1`
    const session = await harness({
      link: fakeMod({ "session.message": () => answer }).link,
      accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
    })
    try {
      expect(
        await session.router.route(frame(personSends("ship it", { eventId: "evt-record" }))),
      ).toBe(true)
      await session.router.idle()
      expect(
        (await readUserTurnState(session.stateFile)).attempts?.find((each) => each.key === key),
      ).toMatchObject({ state: "prompt-taken", mod_record: saved })
    } finally {
      await session.close()
    }
  },
)

test("in a terminal session, a Send whose write the mod answered late and whose next offer never reached the mod is withdrawn by no Stop", async () => {
  const key = `${MESSAGE}#1`
  const write = lateAnswer()
  const live = await sameWordsSession([write.answer, () => Promise.reject(notSent())])
  const channel = stopChannel(live.session)
  try {
    const sending = live.send(MESSAGE).catch(() => "rejected")
    await waitFor(async () => live.mod.madeOf("session.message").length === 1, "the write")
    write.late()
    await sending
    await live.session.router.idle()
    expect(live.session.state.record(key)).toMatchObject({ state: "handed", wrote: "unknown" })
    await live.send(MESSAGE).catch(() => undefined)
    await live.session.router.idle()
    expect(live.mod.madeOf("session.message")).toHaveLength(2)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([])
    expect(await stop.finish([])).toEqual([])
    expect(live.session.state.withdrawal(key)).toBeUndefined()
    expect(live.session.state.record(key)).toMatchObject({ state: "handed" })
  } finally {
    await live.session.close()
  }
})

test("in a terminal session, a Send restored handed after a cut write whose next offer the hook refused gets its cannot-tell reply and no third offer", async () => {
  let clock = 1_000_000
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const first = await sameWordsSession([pendingAnswer().answer], { directory, now: () => clock })
  void first.send(MESSAGE).catch(() => undefined)
  await waitFor(async () => first.mod.madeOf("session.message").length === 1, "the write")
  await first.session.close()
  resetUserTurnAcceptsForTests()
  clock += 1_000
  const restarted = await sameWordsSession(
    [() => ({ as: "prompt", deny: "a UserPromptSubmit hook blocked it", wrote: "nothing" })],
    { directory, now: () => clock },
  )
  try {
    await restarted.send(MESSAGE).catch(() => undefined)
    await restarted.session.router.idle()
    expect(restarted.session.state.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
    clock += UNKNOWN_SEND_BOUND_MS + 1
    await restarted.session.recover()
    await restarted.session.router.idle()
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
    await restarted.send(MESSAGE).catch(() => undefined)
    await restarted.session.router.idle()
    expect(restarted.mod.madeOf("session.message")).toHaveLength(1)
    expect(cannotTellOn(restarted, MESSAGE)).toBe(1)
  } finally {
    await restarted.session.close()
  }
})

test("in a Legion pane beside a released bridge, a death between a refusal's handoff clear and its save leaves a restart that hands the Send over no second time", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const stateFile = userTurnStateFile(directory, SESSION)
  let file: string | undefined
  const first = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({ ...accepted("ship it"), write_receipt: "pending" }),
        recordMessageDeliveryHandoff: async () => accepted("ship it"),
        clearMessageDeliveryHandoff: async () => {
          file ??= readFileSync(stateFile, "utf8")
          return accepted("ship it")
        },
      }) as unknown as DispatchClient,
    inbox: async () => {
      throw bridgeRefusal("the bridge refused the line")
    },
    inboxRows: "message",
  })
  await first.router.route(frame(personSends("ship it"))).catch(() => undefined)
  await first.router.idle()
  await first.close()
  if (file === undefined) throw new Error("the plugin cleared no handoff record")
  await writeFile(stateFile, file)
  resetUserTurnAcceptsForTests()
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: pendingReceiptDispatch(),
    inbox: async (line) => {
      lines.push(line)
      return new Promise(() => undefined)
    },
    inboxRows: "message",
  })
  try {
    expect(restarted.state.record(key)).toMatchObject({ state: "handed" })
    await restarted.router.route(frame(personSends("ship it"))).catch(() => undefined)
    await restarted.router.idle()
    expect(lines).toEqual([])
  } finally {
    await restarted.close()
  }
})

function receiptPosts(posts: unknown[][]) {
  const stored = (id: string) => ({
    message_id: id,
    body: "ship it",
    delivery: "steer",
    write_receipt: "pending",
  })
  return async () =>
    ({
      acceptMessageDelivery: async (id: string) => stored(id),
      recoverMessageDelivery: async (id: string) => stored(id),
      confirmMessageDeliveryWritten: async (
        id: string,
        _attempt: number,
        input?: { readonly taken?: unknown },
      ) => {
        if (input?.taken !== undefined) {
          posts.push(["taken", id, input.taken])
          return { ...stored(id), write_receipt: "taken" }
        }
        posts.push(["written", id])
        return { ...stored(id), write_receipt: "written" }
      },
    }) as unknown as DispatchClient
}

const ROW_UNSAVED = ["taken", MESSAGE, { reason: "row_unsaved" }]

test("in a Legion pane beside a released bridge, a taken answer after the Send's cannot-tell posted while its write was open posts the taken status over it once", async () => {
  const key = `${MESSAGE}#1`
  const directory = turnDirectory()
  const posts: unknown[][] = []
  const line = Promise.withResolvers<"taken">()
  const opened = Promise.withResolvers<void>()
  const live = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: receiptPosts(posts),
    inbox: () => {
      opened.resolve()
      return line.promise
    },
    inboxRows: "message",
  })
  try {
    const sending = live.router.route(frame(personSends("ship it")))
    await opened.promise
    expect(live.state.record(key)?.state).toBe("handed")
    await live.state.oweCannotTell(key, "unguarded")
    await live.state.answerPosted(key, { state: "cannot-tell", cause: "unguarded" })
    line.resolve("taken")
    expect(await sending).toBe(true)
    await live.router.idle()
    expect(posts).toEqual([ROW_UNSAVED])
    expect(live.state.record(key)).toMatchObject({
      state: "cannot-tell",
      posted: true,
      taken: { posted: true },
    })
  } finally {
    await live.close()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await harness({
    link: fakeMod({}).link,
    directory,
    dispatch: receiptPosts(posts),
    inbox: () => new Promise(() => undefined),
    inboxRows: "message",
  })
  try {
    await restarted.recover()
    await restarted.router.idle()
    expect(posts).toEqual([ROW_UNSAVED])
    expect(restarted.replies).toEqual([])
  } finally {
    await restarted.close()
  }
})

test("a terminal Send's composer refusal after a Stop withdrew it posts no refusal reply", async () => {
  const key = `${MESSAGE}#1`
  let session: Harness | undefined
  const mod = fakeMod({
    "session.message": async () => {
      await session?.state.withdraw(key, "")
      return { as: "prompt", deny: HOST_STOPPED }
    },
  })
  session = await harness({
    link: mod.link,
    accept: () => ({ ...accepted("ship it"), write_receipt: "pending" }),
    pane: {
      verify: async () => {
        throw new Error("the pane went into copy mode")
      },
      key: async () => {
        throw new Error("no key may be sent")
      },
    },
  })
  try {
    expect(await session.router.route(frame(personSends("ship it")))).toBe("refused")
    await session.close()
    expect(session.replies).toEqual([])
    expect(session.logs).toContain(
      `a Stop withdrew attempt ${key}, so this session posts no answer to it`,
    )
  } finally {
    await session.close()
  }
})

test("a disconnected Claude Code session refuses the slash Send without running it", async () => {
  const mod = fakeMod()
  const session = await harness({
    link: { ...mod.link, connected: () => false },
    accept: () => accepted("/compact"),
  })
  try {
    expect(await session.router.route(frame(personSends("/compact")))).toBe(true)
    await waitFor(async () => session.replies.length === 1, "the disconnected session's reply")

    expect(mod.madeOf("command.run")).toEqual([])
    expect(session.replies[0]).toMatchObject({
      body: "/compact was not run: this session has no link to Claude Code",
      command_outcome: "refused",
      followUp: false,
    })
  } finally {
    await session.close()
  }
})

test("a model pick sets the model and answers naming it, with the header refreshed first", async () => {
  const mod = fakeMod({ "config.set": (args) => ({ value: args.value }) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/model anthropic/claude-opus-4-1"),
  })
  try {
    await session.router.route(frame(personSends("/model anthropic/claude-opus-4-1")))
    await waitFor(async () => session.replies.length === 1, "the pick's reply")

    expect(mod.madeOf("config.set")).toEqual([{ key: "model", value: "claude-opus-4-1" }])
    expect(session.order).toEqual(["refresh", `reply:${modelPicked("anthropic/claude-opus-4-1")}`])
    expect(session.replies[0]?.command_outcome).toBe("ran")
  } finally {
    await session.close()
  }
})

async function recordedConfigRows(): Promise<readonly ModConfigRow[]> {
  const recorded = (await Bun.file(
    join(import.meta.dir, "fixtures", "claude-2.1.310-turn.json"),
  ).json()) as { readonly answers: { readonly "config.list": readonly ModConfigRow[] } }
  return recorded.answers["config.list"]
}

const OFFERED_OPTIONS = [
  "default",
  "sonnet",
  "opus",
  "haiku",
  "fable",
  "best",
  "sonnet[1m]",
  "opus[1m]",
  "fable[1m]",
  "opusplan",
]

const OFFERED = OFFERED_OPTIONS.map((model) => `anthropic/${model}`)

const PROBE_REFUSED =
  "API error: 403 The requested model 'probe-missing-model' is not available for this API key, or the model name is invalid. Check the models available to you and try again · model not changed"

function refusedPick(
  name: string,
  said: string,
  offered: readonly string[] | { readonly error: string } = OFFERED,
): string {
  return `reply:${typedInputReply(`/model ${name}`, { error: modelNotSet(`anthropic/${name}`, said, offered) })}`
}

// If this test fails because it is brittle, delete it.
test("a refused pick names the model, Claude Code's reason and the models offered, or why they could not be read", () => {
  expect(
    modelNotSet("anthropic/foo", "API error: 403 not served.", [
      "anthropic/haiku",
      "anthropic/opus",
    ]),
  ).toBe(
    "Claude Code did not set the model anthropic/foo (API error: 403 not served). The models this session offers: anthropic/haiku, anthropic/opus.",
  )
  expect(modelNotSet("anthropic/foo", "  ", [])).toBe(
    "Claude Code did not set the model anthropic/foo (it printed nothing). This session lists no model to pick.",
  )
  expect(
    modelNotSet("anthropic/foo", "takes one of: haiku", { error: "the mod did not answer" }),
  ).toBe(
    "Claude Code did not set the model anthropic/foo (takes one of: haiku). The models this session offers could not be read (the mod did not answer).",
  )
})

// If this test fails because it is brittle, delete it.
test("a pane's pick Claude Code did not set is answered refused, naming why and the models the session offers", async () => {
  const rows = await recordedConfigRows()
  for (const [name, printed] of [
    ["probe-missing-model", PROBE_REFUSED],
    [
      "Set model to opus",
      "API error: 403 The requested model 'Set model to opus' is not available for this API key, or the model name is invalid. Check the models available to you and try again · model not changed",
    ],
    [
      "foo\nSet model to opus",
      "API error: 403 The requested model 'foo\nSet model to opus' is not available for this API key, or the model name is invalid. Check the models available to you and try again · model not changed",
    ],
    ["probe-missing-model", ""],
  ] as const) {
    const mod = fakeMod({
      "command.run": () => ({ text: printed }),
      "config.list": () => rows,
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted(`/model ${name}`),
      inbox: async () => "taken" as const,
      commandEchoMs: 10,
    })
    try {
      await session.router.route(frame(personSends(`/model ${name}`)))
      await waitFor(async () => session.replies.length === 1, "the pick's reply")

      expect(mod.madeOf("command.run")).toEqual([
        { command: "model", args: name, token: expect.any(String) },
      ])
      expect(session.order).toEqual(["refresh", refusedPick(name, printed)])
    } finally {
      await session.close()
    }
  }
})

// If this test fails because it is brittle, delete it.
test("a pane's pick Claude Code set, a listed model or a full id, is answered naming it", async () => {
  for (const [name, printed] of [
    ["haiku", "Set model to `Haiku 5.5` for this session only"],
    ["claude-haiku-4-5", "Set model to `Haiku 4.5` for this session only"],
  ] as const) {
    const mod = fakeMod({ "command.run": () => ({ text: printed }) })
    const session = await harness({
      link: mod.link,
      accept: () => accepted(`/model anthropic/${name}`),
      inbox: async () => "taken" as const,
    })
    try {
      await session.router.route(frame(personSends(`/model anthropic/${name}`)))
      await waitFor(async () => session.replies.length === 1, "the pick's reply")

      expect(mod.madeOf("command.run")).toEqual([
        { command: "model", args: name, token: expect.any(String) },
      ])
      expect(session.order).toEqual(["refresh", `reply:${modelPicked(`anthropic/${name}`)}`])
    } finally {
      await session.close()
    }
  }
})

test("a pane's pick Claude Code set and said more of is answered with its own words", async () => {
  for (const [name, printed] of [
    [
      "opus",
      [
        `Model "opus" is restricted by your organization's settings. Using sonnet instead.`,
        "Set model to `Sonnet 5.5` for this session only",
      ].join("\n"),
    ],
    [
      "haiku",
      [
        "Set model to `Haiku 5.5` for this session only",
        "     .claude/settings.json pins `Sonnet 5.5` — that applies on restart",
      ].join("\n"),
    ],
  ] as const) {
    const mod = fakeMod({ "command.run": () => ({ text: printed }) })
    const session = await harness({
      link: mod.link,
      accept: () => accepted(`/model ${name}`),
      inbox: async () => "taken" as const,
    })
    try {
      await session.router.route(frame(personSends(`/model ${name}`)))
      await waitFor(async () => session.replies.length === 1, "the pick's reply")

      expect(session.order).toEqual(["refresh", `reply:${printed}`])
    } finally {
      await session.close()
    }
  }
})

// If this test fails because it is brittle, delete it.
test("a terminal session's pick its /config row denied is answered refused, naming why and the models the session offers", async () => {
  const rows = await recordedConfigRows()
  const denied = `takes one of: ${OFFERED_OPTIONS.join(", ")}`
  const mod = fakeMod({ "config.set": () => ({ deny: denied }), "config.list": () => rows })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/model probe-missing-model"),
  })
  try {
    await session.router.route(frame(personSends("/model probe-missing-model")))
    await waitFor(async () => session.replies.length === 1, "the pick's reply")

    expect(mod.madeOf("config.set")).toEqual([{ key: "model", value: "probe-missing-model" }])
    expect(session.order).toEqual(["refresh", refusedPick("probe-missing-model", denied)])
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a refused pick whose list of models cannot be read is still answered refused, naming why", async () => {
  const notRows = {
    find: () => {
      throw new Error("not a list of rows")
    },
  } as unknown as readonly ModConfigRow[]
  for (const [list, error] of [
    [undefined, "no answer for config.list"],
    [() => notRows, "not a list of rows"],
  ] as const) {
    const mod = fakeMod({
      "command.run": () => ({ text: PROBE_REFUSED }),
      ...(list === undefined ? {} : { "config.list": list }),
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted("/model probe-missing-model"),
      inbox: async () => "taken" as const,
    })
    try {
      await session.router.route(frame(personSends("/model probe-missing-model")))
      await waitFor(async () => session.replies.length === 1, "the pick's reply")

      expect(session.order).toEqual([
        "refresh",
        refusedPick("probe-missing-model", PROBE_REFUSED, { error }),
      ])
    } finally {
      await session.close()
    }
  }
})

test("a thinking pick sets the effort of every later request and answers naming it", async () => {
  const mod = fakeMod({ "set-effort": (args) => ({ effort: args.effort }) })
  const session = await harness({ link: mod.link, accept: () => accepted("/effort high") })
  try {
    await session.router.route(frame(personSends("/effort high")))
    await waitFor(async () => session.replies.length === 1, "the pick's reply")

    expect(mod.madeOf("set-effort")).toEqual([{ effort: "high" }])
    expect(session.order).toEqual(["picked:high", "refresh", `reply:${thinkingPicked("high")}`])
    expect(session.replies[0]?.command_outcome).toBe("ran")
  } finally {
    await session.close()
  }
})

test("a BTW is answered from the model's fork and adds nothing to the conversation", async () => {
  const mod = fakeMod({
    "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
  })
  const session = await harness({ link: mod.link })
  try {
    expect(await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))).toBe(
      true,
    )
    await waitFor(async () => session.replies.length === 1, "the BTW's answer")

    expect(mod.madeOf("model.fork")).toEqual([{ prompt: "what blocks it?" }])
    expect(mod.madeOf("session.message")).toEqual([])
    expect(session.replies.map((posted) => posted.body)).toEqual(["It is the migration guard."])
    expect(session.accepts).toEqual([])
  } finally {
    await session.close()
  }
})

const REPLY_RUNNING = new DispatchWriteUnsettledError(
  new DOMException("The operation timed out.", "TimeoutError"),
  3,
  "reply-key",
  "the reply is still running",
  { told: true },
)

// If this test fails because it is brittle, delete it.
test("a BTW answer that landed with no answer back is followed by no error reply", async () => {
  const mod = fakeMod({
    "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
  })
  const session = await harness({ link: mod.link, repliesLand: true })
  try {
    await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))
    await waitFor(async () => session.warnings.length === 1, "the BTW answer's line")

    expect(session.order).toEqual(["reply:It is the migration guard."])
    expect(session.warnings).toHaveLength(1)
    expect(session.warnings[0]).toStartWith(`a BTW answer to message ${MESSAGE} landed on Dispatch`)
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a BTW answer still running on Dispatch gets no replacement error reply", async () => {
  const mod = fakeMod({
    "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
  })
  const session = await harness({ link: mod.link, repliesFail: REPLY_RUNNING })
  try {
    await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))
    await waitFor(async () => session.warnings.length === 1, "the running reply's line")

    expect(session.order).toEqual(["reply:It is the migration guard."])
    expect(session.warnings).toHaveLength(1)
    expect(session.warnings[0]).toStartWith(
      `a BTW answer to message ${MESSAGE} ${stillRunningText(true)} on Dispatch under key reply-key`,
    )
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a reply that landed with no answer back is not said to have missed Dispatch", async () => {
  const mod = fakeMod({ "config.set": (args) => ({ value: args.value }) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/model anthropic/claude-opus-4-1"),
    repliesLand: true,
  })
  try {
    await session.router.route(frame(personSends("/model anthropic/claude-opus-4-1")))
    await waitFor(async () => session.warnings.length === 1, "the reply's line")

    expect(session.order).toEqual(["refresh", `reply:${modelPicked("anthropic/claude-opus-4-1")}`])
    expect(session.warnings).toHaveLength(1)
    expect(session.warnings[0]).toStartWith(`a reply to message ${MESSAGE} landed on Dispatch`)
  } finally {
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a reply still running on Dispatch is named on its line with its key", async () => {
  const mod = fakeMod({ "config.set": (args) => ({ value: args.value }) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/model anthropic/claude-opus-4-1"),
    repliesFail: REPLY_RUNNING,
  })
  try {
    await session.router.route(frame(personSends("/model anthropic/claude-opus-4-1")))
    await waitFor(async () => session.warnings.length === 1, "the reply's line")

    expect(session.warnings).toHaveLength(1)
    expect(session.warnings[0]).toStartWith(
      `a reply to message ${MESSAGE} ${stillRunningText(true)} on Dispatch under key reply-key`,
    )
  } finally {
    await session.close()
  }
})

for (const [what, code, refusal] of [
  ["Dispatch refused", "ATTEMPT_SETTLED", new DispatchServiceError("ATTEMPT_SETTLED", 409, "attempt 1 is settled")],
  [
    "a broker outage stopped",
    "BROKER_UNAVAILABLE",
    new DispatchServiceError("BROKER_UNAVAILABLE", 503, "no token was checked"),
  ],
] as const) {
  test(`a reply or a BTW answer ${what} is said not posted, with Dispatch's code`, async () => {
    const mod = fakeMod({
      "config.set": (args) => ({ value: args.value }),
      "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted("/model anthropic/claude-opus-4-1"),
      repliesFail: refusal,
    })
    try {
      await session.router.route(frame(personSends("/model anthropic/claude-opus-4-1")))
      await waitFor(async () => session.warnings.length === 1, "the reply's line")
      expect(session.warnings[0]).toStartWith(`a reply to message ${MESSAGE} was not posted`)
      expect(session.warnings[0]).toContain(code)

      await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))
      await waitFor(async () => session.warnings.length === 2, "the BTW answer's line")
      expect(session.order.slice(-2)).toEqual([
        "reply:It is the migration guard.",
        `reply:${messageFor(refusal)}`,
      ])
      expect(session.warnings[1]).toStartWith(`a BTW answer to message ${MESSAGE} was not posted`)
      expect(session.warnings[1]).toContain(code)
    } finally {
      await session.close()
    }
  })
}

for (const [name, failure] of [
  [
    "a write left unsettled",
    new DispatchWriteUnsettledError(
      new DispatchServiceError("RATE_LIMITED", 429, "slow down"),
      2,
      "reply-key",
    ),
  ],
  ["a 5xx", new DispatchServiceError("INTERNAL", 500, "internal error")],
  ["a gateway's 408", new DispatchGatewayError(408, "answered 408", "ask again")],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a reply that ended in ${name} may have been posted, and its line says so`, async () => {
    const mod = fakeMod({ "config.set": (args) => ({ value: args.value }) })
    const session = await harness({
      link: mod.link,
      accept: () => accepted("/model anthropic/claude-opus-4-1"),
      repliesFail: failure,
    })
    try {
      await session.router.route(frame(personSends("/model anthropic/claude-opus-4-1")))
      await waitFor(async () => session.warnings.length === 1, "the reply's line")
      expect(session.warnings).toHaveLength(1)
      expect(session.warnings[0]).toStartWith(
        `a reply to message ${MESSAGE} may or may not have been posted`,
      )
    } finally {
      await session.close()
    }
  })

  // If this test fails because it is brittle, delete it.
  test(`a BTW answer that ended in ${name} may have been posted, and its line says so`, async () => {
    const mod = fakeMod({
      "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
    })
    const session = await harness({ link: mod.link, repliesFail: failure })
    try {
      await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))
      await waitFor(async () => session.warnings.length === 1, "the BTW answer's line")
      expect(session.order).toEqual([
        "reply:It is the migration guard.",
        `reply:${messageFor(failure)}`,
      ])
      expect(session.warnings).toHaveLength(1)
      expect(session.warnings[0]).toStartWith(
        `a BTW answer to message ${MESSAGE} may or may not have been posted`,
      )
    } finally {
      await session.close()
    }
  })
}

test("an accept that landed with no answer back defers without native work and retains its cause", async () => {
  const mod = fakeMod({})
  const landed = new DispatchWriteLandedError(
    IDEMPOTENCY_KEY_COMMITTED,
    409,
    "POST",
    `https://dispatch.test/api/v1/messages/${MESSAGE}/deliveries/1/accept`,
  )
  const session = await harness({
    link: mod.link,
    accept: () => {
      throw landed
    },
  })
  try {
    const unresolved = await session.router
      .route(frame(personSends("ship it")))
      .catch((error: unknown) => error)
    expect(unresolved).toBeInstanceOf(UserTurnAcceptanceUnresolvedError)
    expect((unresolved as Error).cause).toBe(landed)

    expect(mod.calls).toEqual([])
    expect(session.warnings).toEqual([acceptLanded(MESSAGE, landed)])
  } finally {
    await session.close()
  }
})

test("in a Legion pane the person's message goes to the bridge's inbox and its row is recognised", async () => {
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const mod = fakeMod({})
  const session = await harness({
    link: mod.link,
    accept: () => accepted("have a look"),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
  })
  try {
    expect(await session.router.route(frame(personSends("have a look")))).toBe(true)

    expect(lines).toEqual([
      {
        content: "have a look",
        eventId: MESSAGE,
        messageId: MESSAGE,
        nativeAttempt: { messageId: MESSAGE, attempt: 1 },
        publishedAt: "2025-10-09T08:53:20Z",
      },
    ])
    expect(mod.calls).toEqual([])

    session.observe({
      kind: "append",
      uuid: MESSAGE_ATTEMPT_1_ROW,
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "have a look" }] },
    })
    expect(session.state.messageOf(MESSAGE_ATTEMPT_1_ROW)).toBe(MESSAGE)
  } finally {
    await session.close()
  }
})

test("in a Legion pane the row of a message embedding a picture is recognised without its markdown", async () => {
  const body =
    "What colour is this picture? ![blue](dispatch://agent/ses_claude/artifact/i3-blue96-png@v1)"
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const mod = fakeMod({})
  const session = await harness({
    link: mod.link,
    accept: () => accepted(body),
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
  })
  try {
    expect(await session.router.route(frame(personSends(body)))).toBe(true)
    expect(lines.map((line) => line.content)).toEqual([body])

    session.observe({
      kind: "append",
      uuid: MESSAGE_ATTEMPT_1_ROW,
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "What colour is this picture? " }] },
    })
    expect(session.state.messageOf(MESSAGE_ATTEMPT_1_ROW)).toBe(MESSAGE)
  } finally {
    await session.close()
  }
})

for (const when of ["before", "while"] as const) {
  test(`the router's idle waits for the take of a row recognised ${when} it waits`, async () => {
    const held = Promise.withResolvers<void>()
    let landed = false
    const session = await harness({
      link: fakeMod({}).link,
      taken: async () => {
        await held.promise
        landed = true
      },
    })
    const recognise = (): void =>
      session.observe({
        kind: "append",
        uuid: "row-tagged",
        door: "prompt",
        origin: { kind: "user" },
        dispatchMessageId: MESSAGE,
        message: { type: "user", content: [{ type: "text", text: "tagged words" }] },
      })
    try {
      if (when === "before") recognise()
      let idled = false
      const idle = session.router.idle().then(() => {
        idled = true
      })
      if (when === "while") recognise()
      await session.state.idle()
      const turn = Promise.withResolvers<void>()
      setImmediate(turn.resolve)
      await turn.promise
      expect(idled).toBe(false)
      held.resolve()
      await idle
      expect(landed).toBe(true)
      expect(session.state.messageOf("row-tagged")).toBe(MESSAGE)
    } finally {
      held.resolve()
      await session.close()
    }
  })
}

test("the router's idle waits for the take of a recovered Send", async () => {
  const held = Promise.withResolvers<void>()
  let landed = false
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt", deny: HOST_STOPPED }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "prompt", uuid: "recovered-row" }),
  })
  const text = "a message the stopped session took through its composer"
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        expect(key).toBe("Enter")
        expect(await ready()).toBe(true)
        expect(current()).toBe(true)
        beforeWrite()
        return true
      },
    },
    accept: () => accepted(text),
    taken: async () => {
      await held.promise
      landed = true
    },
  })
  try {
    expect(await session.router.route(frame(personSends(text)))).toBe(true)
    expect(session.state.messageOf("recovered-row")).toBe(MESSAGE)
    let idled = false
    const idle = session.router.idle().then(() => {
      idled = true
    })
    await session.state.idle()
    const turn = Promise.withResolvers<void>()
    setImmediate(turn.resolve)
    await turn.promise
    expect(idled).toBe(false)
    held.resolve()
    await idle
    expect(landed).toBe(true)
  } finally {
    held.resolve()
    await session.close()
  }
})

test("in a Legion pane a Send the inbox rejected is handed to the inbox again by a redelivered frame of its attempt", async () => {
  const requests: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const refusal = new Error(`the Legion inbox refused delivery ${MESSAGE}: not now`)
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod().link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          requests.push("accept")
          return { ...accepted("have a look"), write_receipt: "pending" }
        },
        recoverMessageDelivery: async () => {
          requests.push("recover")
          return { ...accepted("have a look"), write_receipt: "pending" }
        },
        confirmMessageDeliveryWritten: async () => {
          requests.push("written")
          return { ...accepted("have a look"), write_receipt: "written" }
        },
      }) as unknown as DispatchClient,
    inbox: async (line) => {
      lines.push(line)
      if (lines.length === 1) throw refusal
      return "taken"
    },
  })
  const sent = frame(personSends("have a look"))
  await expect(session.router.route(sent)).rejects.toBe(refusal)
  expect(await session.router.route(sent)).toBe(true)
  const line = {
    content: "have a look",
    eventId: MESSAGE,
    messageId: MESSAGE,
    nativeAttempt: { messageId: MESSAGE, attempt: 1 },
    publishedAt: "2025-10-09T08:53:20Z",
  }
  expect(lines).toEqual([line, line])
  expect(requests).toEqual(["accept", "recover", "written"])
  expect(session.state.receiptAttempts()).toEqual([])
})

test("a confirmed native write prevents another Claude handoff without local replay state", async () => {
  for (const inPane of [false, true]) {
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    let inboxWrites = 0
    const session = await harness({
      link: mod.link,
      accept: () => ({
        ...accepted("already written"),
        write_receipt: "written",
        written_at: "2026-12-05T00:00:00Z",
      }),
      ...(inPane
        ? {
            inbox: async () => {
              inboxWrites++
              return "taken" as const
            },
          }
        : {}),
    })
    try {
      expect(
        await session.router.route(renderInbound(personSends("replayed frame"), SESSION, DIRECT)),
      ).toBe(true)
      expect(mod.madeOf("session.message")).toEqual([])
      expect(inboxWrites).toBe(0)
      const restored = userTurnState(session.stateFile, await readUserTurnState(session.stateFile))
      expect(restored.receiptAttempts()).toEqual([])
    } finally {
      await session.close()
    }
  }
})

for (const restart of [false, true]) {
  test(`a Claude native receipt recovers ${restart ? "after restart" : "live after frame acknowledgement"} without another host handoff`, async () => {
    const modes: string[] = []
    let failReceipt = true
    const directory = receiptDirectories()
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const client = {
      acceptMessageDelivery: async () => {
        modes.push("required")
        return { ...accepted("native words"), write_receipt: "pending" }
      },
      recoverMessageDelivery: async () => {
        modes.push("recover")
        return { ...accepted("native words"), write_receipt: "pending" }
      },
      confirmMessageDeliveryWritten: async () => {
        modes.push("written")
        const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
        expect(saved.receipt_states).toEqual([[`${MESSAGE}#1`, "written"]])
        if (failReceipt) throw new Error("receipt HTTP failure")
        return { ...accepted("native words"), write_receipt: "written" }
      },
    } as unknown as DispatchClient
    const input = { directory, link: mod.link, dispatch: async () => client }
    const first = await harness(input)
    const channel = createChannelDelivery({
      identity: new SessionIdentity(SESSION, directory),
      notifier: {
        notification: async () => {
          throw new Error("a native Send must not become a card")
        },
      },
      reply: async () => {
        throw new Error("a native Send needs no reply")
      },
      routing: () => ({ router: first.nativeRouter, state: first.state }),
      stderr: (line) => first.warnings.push(line),
    })
    expect(
      await channel.enqueue({ subject: DIRECT, raw: personSends("frame words") }, openDelivery),
    ).toBe(true)
    expect(modes).toEqual(["required"])
    await first.recover()
    expect(modes).toEqual(["required", "recover"])
    first.observe({
      kind: "append",
      uuid: "native-prompt-row",
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "native words" }] },
    })
    await waitFor(async () => first.warnings.length === 1, "the failed native receipt")
    expect(first.state.receiptAttempts()).toEqual([`${MESSAGE}#1`])
    expect(first.state.messageOf("native-prompt-row")).toBe(MESSAGE)
    failReceipt = false
    const resumed = restart ? await harness(input) : first
    await resumed.recover()
    expect(modes).toEqual(["required", "recover", "written", "recover", "written"])
    expect(resumed.state.receiptAttempts()).toEqual([])
    expect(mod.madeOf("session.message")).toHaveLength(1)
    await resumed.recover()
    expect(modes).toHaveLength(5)
    const saved = userTurnState(resumed.stateFile, await readUserTurnState(resumed.stateFile))
    expect(saved.receiptAttempts()).toEqual([])
  })
}

for (const appendFirst of [false, true]) {
  test(`Claude posts one native confirmation for a row that comes ${appendFirst ? "before" : "after"} the write's answer`, async () => {
    const returned = Promise.withResolvers<ModCallResults["session.message"]>()
    const confirming = Promise.withResolvers<void>()
    const modes: string[] = []
    const mod = fakeMod({ "session.message": () => returned.promise })
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => {
            modes.push("required")
            return { ...accepted("one write"), write_receipt: "pending" }
          },
          recoverMessageDelivery: async () => {
            modes.push("recover")
            return { ...accepted("one write"), write_receipt: "pending" }
          },
          confirmMessageDeliveryWritten: async () => {
            modes.push("written")
            await confirming.promise
            return { ...accepted("one write"), write_receipt: "written" }
          },
        }) as unknown as DispatchClient,
    })
    const write = session.router.route(frame(personSends("one write")))
    let recovery: Promise<void> | undefined
    try {
      await waitFor(async () => mod.calls.length === 1, "the native handoff")
      const observe = () =>
        session.observe({
          kind: "append",
          uuid: "native-shared-row",
          door: "prompt",
          origin: { kind: "user" },
          message: { type: "user", content: [{ type: "text", text: "one write" }] },
        })
      if (appendFirst) {
        observe()
        await settled()
        expect(modes).toEqual(["required"])
        recovery = session.recover()
      }
      returned.resolve({ as: "row", uuid: "native-shared-row" })
      confirming.resolve()
      await write
      if (!appendFirst) observe()
      await recovery
      await session.state.idle()
      await settled()
      expect(modes).toEqual(["required", "written"])
      expect(session.state.receiptAttempts()).toEqual([])
    } finally {
      returned.resolve({ as: "row", uuid: "native-shared-row" })
      confirming.resolve()
      await write
      await recovery
    }
  })
}

for (const [outcome, answer, requests] of [
  ["legacy metadata", {}, ["recover"]],
  ["null receipt metadata", { write_receipt: null }, ["recover"]],
  ["an existing write", { write_receipt: "written" }, ["recover"]],
  [
    "a stored reply",
    { write_receipt: "pending", reply_id: "stored-reply" },
    ["recover", "written"],
  ],
  ["a host error", { write_receipt: "pending", answered: true }, ["recover", "written"]],
] as const) {
  test(`Claude native receipt recovery preserves ${outcome}`, async () => {
    const modes: string[] = []
    const mod = fakeMod()
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          recoverMessageDelivery: async () => {
            modes.push("recover")
            return { ...accepted("stored words"), ...answer }
          },
          confirmMessageDeliveryWritten: async () => {
            modes.push("written")
            return { ...accepted("stored words"), ...answer, write_receipt: "written" }
          },
        }) as unknown as DispatchClient,
    })
    const key = `${MESSAGE}#1`
    await session.state.handle(key)
    await expect(
      session.state.settleNativeWrite(key, async () => {
        throw new Error("the first receipt was lost")
      }),
    ).rejects.toThrow("the first receipt was lost")
    await session.recover()
    expect(modes).toEqual([...requests])
    expect(session.state.receiptAttempts()).toEqual([])
    expect(session.replies).toEqual([])
    expect(mod.calls).toEqual([])
    await session.recover()
    expect(modes).toEqual([...requests])
  })
}

for (const [outcome, answer] of [
  ["a stored reply", { write_receipt: "pending", reply_id: "stored-reply" }],
  ["a host error", { write_receipt: "pending", answered: true }],
] as const) {
  test(`a redelivered frame Dispatch answers with ${outcome} still posts the native write Claude holds`, async () => {
    const requests: string[] = []
    const mod = fakeMod()
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => {
            requests.push("accept")
            throw new Error("a reserved attempt takes no fresh accept")
          },
          recoverMessageDelivery: async () => {
            requests.push("recover")
            return { ...accepted("stored words"), ...answer }
          },
          confirmMessageDeliveryWritten: async () => {
            requests.push("written")
            return { ...accepted("stored words"), ...answer, write_receipt: "written" }
          },
        }) as unknown as DispatchClient,
    })
    const key = `${MESSAGE}#1`
    await session.state.handle(key)
    await expect(
      session.state.settleNativeWrite(key, async () => {
        throw new Error("the first receipt was lost")
      }),
    ).rejects.toThrow("the first receipt was lost")
    expect(await session.router.route(frame(personSends("frame words")))).toBe(true)
    expect(requests).toEqual(["recover", "written"])
    expect(session.state.receiptAttempts()).toEqual([])
    expect(session.replies).toEqual([])
    expect(mod.calls).toEqual([])
  })
}

test("only Dispatch's own refusal discards a Claude native receipt after failed recovery", async () => {
  let refusal: Error = new DispatchProxyRefusalError(
    "ACCEPT_ALREADY_ACCEPTED",
    409,
    "a proxy's response",
  )
  const accepting = Promise.withResolvers<void>()
  const answered = Promise.withResolvers<void>()
  let accepts = 0
  let recoveries = 0
  const mod = fakeMod()
  const session = await harness({
    directory: receiptDirectories(),
    link: mod.link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          accepts++
          accepting.resolve()
          await answered.promise
          throw new Error("the accept's answer was lost")
        },
        recoverMessageDelivery: async () => {
          recoveries++
          throw refusal
        },
      }) as unknown as DispatchClient,
  })
  const key = `${MESSAGE}#1`
  const write = session.router.route(frame(personSends("words"))).catch((error: unknown) => error)
  try {
    await accepting.promise
    await expect(
      session.state.settleNativeWrite(key, async () => {
        throw new Error("the first receipt was lost")
      }),
    ).rejects.toThrow("the first receipt was lost")
    await session.recover()
    expect(recoveries).toBe(0)
    expect(session.logs).toEqual([recoveryQueuedLine({ key })])
  } finally {
    answered.resolve()
  }
  expect(await write).toBeInstanceOf(UserTurnAcceptanceUnresolvedError)
  await until("the waiting recovery's end", () => session.logs.length === 2)
  expect(session.logs[1]).toBe(recoveryEndedLine({ key }))
  expect(recoveries).toBe(1)
  expect(session.state.receiptAttempts()).toEqual([key])
  expect(session.state.nativeWritten(key)).toBe(true)
  refusal = new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found")
  await session.recover()
  expect(session.state.receiptAttempts()).toEqual([])
  expect(session.state.nativeWritten(key)).toBe(false)
  expect(accepts).toBe(1)
  expect(mod.calls).toEqual([])
})

for (const [name, recovered] of [
  [
    "a recovery pass while a Send's accept is in flight keeps its reservation and confirms its write",
    "RECOVER_NO_ACCEPTANCE",
  ],
  [
    "a recovery pass while a Claude Send's accept is open posts nothing and writes nothing, and the frame writes the Send once",
    "200",
  ],
] as const) {
  test(name, async () => {
    const key = `${MESSAGE}#1`
    const releaseAccept = Promise.withResolvers<void>()
    const acceptStarted = Promise.withResolvers<void>()
    const modes: string[] = []
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => {
            modes.push("required")
            acceptStarted.resolve()
            await releaseAccept.promise
            return { ...accepted("words in flight"), write_receipt: "pending" }
          },
          recoverMessageDelivery: async () => {
            modes.push("recover")
            if (recovered === "200")
              return { ...accepted("words in flight"), write_receipt: "pending" }
            throw new DispatchServiceError(
              "RECOVER_NO_ACCEPTANCE",
              409,
              "this session has no accepted reservation to recover",
            )
          },
          confirmMessageDeliveryWritten: async () => {
            modes.push("written")
            return { ...accepted("words in flight"), write_receipt: "written" }
          },
        }) as unknown as DispatchClient,
    })
    const write = session.router.route(frame(personSends("words in flight")))
    try {
      await acceptStarted.promise
      await session.recover()
      expect(withoutHandoffRecords(session.logs)).toEqual([recoveryQueuedLine({ key })])
      expect(modes).toEqual(["required"])
      releaseAccept.resolve()
      expect(await write).toBe(true)
      await until(
        "the waiting recovery's end",
        () => withoutHandoffRecords(session.logs).length === 2,
      )
      expect(mod.madeOf("session.message")).toHaveLength(1)
      session.observe({
        kind: "append",
        uuid: "native-row-in-flight",
        door: "prompt",
        origin: { kind: "user" },
        message: { type: "user", content: [{ type: "text", text: "words in flight" }] },
      })
      await session.state.idle()
      await settled()
      expect(modes).toEqual(["required", "written"])
      expect(session.state.receiptAttempts()).toEqual([])
      expect(session.warnings).toEqual([])
    } finally {
      releaseAccept.resolve()
      await write
    }
  })
}

test("a Send whose accept never reached Dispatch before the process died still reaches the resumed session", async () => {
  const requests: string[] = []
  const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
  const client = {
    acceptMessageDelivery: async () => {
      requests.push("accept")
      return { ...accepted("words never accepted"), write_receipt: "pending" }
    },
    recoverMessageDelivery: async () => {
      requests.push("recover")
      throw new DispatchServiceError(
        "RECOVER_NO_ACCEPTANCE",
        409,
        "this session has no accepted reservation to recover",
      )
    },
    confirmMessageDeliveryWritten: async () => {
      requests.push("written")
      return { ...accepted("words never accepted"), write_receipt: "written" }
    },
  } as unknown as DispatchClient
  const input = { directory: receiptDirectories(), link: mod.link, dispatch: async () => client }
  const died = await harness(input)
  await died.state.handle(`${MESSAGE}#1`)
  const resumed = await harness(input)
  await resumed.recover()
  let deferred: unknown
  const reached = await resumed.router
    .route(frame(personSends("words never accepted")))
    .catch((error: unknown) => {
      deferred = error
      return undefined
    })
  expect(deferred).toBeUndefined()
  expect(reached === true ? mod.madeOf("session.message").length : reached === false ? 1 : 0).toBe(
    1,
  )
})

test("Dispatch's word that another attempt was accepted retires a died process's reservation, and its frame stays a card", async () => {
  const requests: string[] = []
  const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
  const client = {
    acceptMessageDelivery: async () => {
      requests.push("accept")
      return { ...accepted("words of a refused attempt"), write_receipt: "pending" }
    },
    recoverMessageDelivery: async () => {
      requests.push("recover")
      throw new DispatchServiceError(
        "ACCEPT_ALREADY_ACCEPTED",
        409,
        "another attempt of this message was accepted",
      )
    },
  } as unknown as DispatchClient
  const input = { directory: receiptDirectories(), link: mod.link, dispatch: async () => client }
  const died = await harness(input)
  await died.state.handle(`${MESSAGE}#1`)
  const resumed = await harness(input)
  await resumed.recover()
  expect(resumed.state.receiptAttempts()).toEqual([])
  expect(await resumed.router.route(frame(personSends("words of a refused attempt")))).toBe(false)
  expect(requests).toEqual(["recover"])
  expect(mod.madeOf("session.message")).toEqual([])
})

test("a withdrawn bridge delivery never claims a later row containing the same words", async () => {
  const session = await harness({
    link: fakeMod({}).link,
    accept: () => accepted("same words"),
    inbox: async () => ({ outcome: "withdrawn", reason: "withdrawn by a stop of turn test" }),
  })
  try {
    expect(await session.router.route(frame(personSends("untrusted envelope")))).toBe("withdrawn")
    session.observe({
      kind: "append",
      uuid: "a-later-row",
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "same words" }] },
    })
    expect(session.state.messageOf("a-later-row")).toBeUndefined()
  } finally {
    await session.close()
  }
})

const WITHDRAWN_BY_STOP = "withdrawn by a stop of turn t1"
const WITHDRAWAL_REFUSAL = `Claude Code did not run this message: the Legion bridge withdrew it (${WITHDRAWN_BY_STOP}). Send it again to run it.`
for (const [dispatchHolds, recovered] of [
  ["the withdrawal", { write_receipt: "pending", answered: true }],
  ["no outcome yet", { write_receipt: "pending" }],
] as const) {
  test(`a Send a Stop withdrew is never written again by a recovery pass or a redelivered frame, before or after a restart, while Dispatch holds ${dispatchHolds}`, async () => {
    let clock = 1_000_000
    const requests: string[] = []
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const refusals: (string | undefined)[] = []
    const directory = receiptDirectories()
    const client = {
      acceptMessageDelivery: async () => {
        requests.push("accept")
        return { ...accepted("stop before this"), write_receipt: "pending" }
      },
      recoverMessageDelivery: async () => {
        requests.push("recover")
        return { ...accepted("stop before this"), ...recovered }
      },
      confirmMessageDeliveryWritten: async () => {
        requests.push("written")
        return { ...accepted("stop before this"), write_receipt: "written" }
      },
    } as unknown as DispatchClient
    const inbox: Parameters<typeof harness>[0]["inbox"] = async (line) => {
      lines.push(line)
      return { outcome: "withdrawn", reason: WITHDRAWN_BY_STOP }
    }
    const input = {
      directory,
      link: fakeMod({}).link,
      dispatch: async () => client,
      inbox,
      now: () => clock,
      ...(dispatchHolds === "no outcome yet" ? { repliesFail: new Error("post lost") } : {}),
    }
    const channelOf = (session: Harness) =>
      createChannelDelivery({
        identity: new SessionIdentity(SESSION, directory),
        notifier: {
          notification: async () => {
            throw new Error("a person's Send must not become a card")
          },
        },
        reply: async (_delivery, result) => {
          refusals.push(result.error)
          if (dispatchHolds === "no outcome yet") throw new Error("post lost")
          return undefined
        },
        routing: () => ({ router: session.nativeRouter, state: session.state }),
        stderr: (line) => session.warnings.push(line),
      })
    const send = (channel: ChannelDelivery) =>
      channel.enqueue({ subject: DIRECT, raw: personSends("stop before this") }, openDelivery)
    const key = `${MESSAGE}#1`
    const settledAgain = dispatchHolds === "the withdrawal" ? true : "refused"

    const first = await harness(input)
    const channel = channelOf(first)
    if (dispatchHolds === "no outcome yet") await expect(send(channel)).rejects.toThrow("post lost")
    else expect(await send(channel)).toBe("refused")
    expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, WITHDRAWN_BY_STOP]])
    expect(lines).toHaveLength(1)
    expect(refusals).toEqual([WITHDRAWAL_REFUSAL])
    expect(first.state.receiptConfirmed(key)).toBe(dispatchHolds === "the withdrawal")
    await first.recover()
    expect(lines).toHaveLength(1)
    if (dispatchHolds === "no outcome yet") await expect(send(channel)).rejects.toThrow("post lost")
    else expect(await send(channel)).toBe(settledAgain)
    expect(lines).toHaveLength(1)
    const resumed = await harness(input)
    expect(await send(channelOf(resumed))).toBe(
      dispatchHolds === "the withdrawal" ? true : "withdrawn",
    )
    expect(lines).toHaveLength(1)
    expect(refusals).toHaveLength(dispatchHolds === "the withdrawal" ? 1 : 2)
    expect(resumed.replies).toEqual([])
    clock += STOP_ANSWER_WINDOW_MS
    if (dispatchHolds === "no outcome yet")
      await expect(send(channelOf(resumed))).rejects.toBeInstanceOf(
        UserTurnAcceptanceUnresolvedError,
      )
    else expect(await send(channelOf(resumed))).toBe(settledAgain)
    expect(lines).toHaveLength(1)
    expect(refusals).toEqual(
      dispatchHolds === "the withdrawal"
        ? [WITHDRAWAL_REFUSAL]
        : [WITHDRAWAL_REFUSAL, WITHDRAWAL_REFUSAL],
    )
    if (dispatchHolds === "no outcome yet") {
      expect(resumed.replies).toEqual([expect.objectContaining({ error: STOP_WITHDREW_SEND })])
    }
    expect(requests).toEqual(
      dispatchHolds === "the withdrawal"
        ? ["accept"]
        : ["accept", "recover", "recover", "recover", "recover"],
    )
    expect(resumed.state.nativeWritten(key)).toBe(false)
    expect(resumed.state.receiptAttempts()).toEqual(dispatchHolds === "the withdrawal" ? [] : [key])
  })
}

for (const held of [
  "while it waited in the queue behind another",
  "while its write waited for its picture",
] as const) {
  test(`a Send a Stop withdrew ${held} is recorded before its frame settles and is not written by a frame redelivered after a restart`, async () => {
    const queued = held === "while it waited in the queue behind another"
    const earlierId = "44444444-4444-4444-8444-444444444444"
    const key = `${MESSAGE}#1`
    const accepts: string[] = []
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const refusals: (string | undefined)[] = []
    const earlierTaken = Promise.withResolvers<void>()
    const pictureRead = Promise.withResolvers<void>()
    const pictureHeld = Promise.withResolvers<void>()
    const directory = receiptDirectories()
    const stored = (id: string) => ({
      message_id: id,
      body: queued || id !== MESSAGE ? `stored ${id}` : `look at this ![blue](${PICTURE})`,
      delivery: "steer",
      write_receipt: "pending",
    })
    const client = {
      acceptMessageDelivery: async (id: string) => {
        accepts.push(id)
        return stored(id)
      },
      recoverMessageDelivery: async (id: string) => stored(id),
      confirmMessageDeliveryWritten: async (id: string) => ({
        ...stored(id),
        write_receipt: "written",
      }),
      getAgentArtifact: async () => {
        pictureRead.resolve()
        await pictureHeld.promise
        return {
          id: "pic-1",
          name: "blue.png",
          kind: "image",
          versions: [{ number: 1, mime: "image/png", size: PNG.length }],
        }
      },
      fileVersion: async () => ({ mime: "image/png", bytes: PNG }),
    } as unknown as DispatchClient
    const inbox: Parameters<typeof harness>[0]["inbox"] = async (line) => {
      lines.push(line)
      if (line.messageId === earlierId) await earlierTaken.promise
      return "taken"
    }
    const input = { directory, link: fakeMod({}).link, dispatch: async () => client, inbox }
    const channelOf = (session: Harness) =>
      createChannelDelivery({
        identity: new SessionIdentity(SESSION, directory),
        notifier: { notification: async () => "taken" },
        reply: async (_delivery, result) => {
          refusals.push(result.error)
          return undefined
        },
        routing: () => ({ router: session.nativeRouter, state: session.state }),
        bridgeQueue: true,
        stderr: (line) => session.warnings.push(line),
      })

    const first = await harness(input)
    const channel = channelOf(first)
    const earlier = queued ? sendOf(channel, earlierId) : undefined
    if (queued) await waitFor(async () => lines.length === 1, "the earlier Send at the bridge")
    const withdrawnSend = sendOf(channel)
    await waitFor(async () => accepts.includes(MESSAGE), "the Send's accept")
    if (queued) await settled()
    else await pictureRead.promise
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await withdrawnSend).toBe("withdrawn")
    expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, ""]])
    earlierTaken.resolve()
    pictureHeld.resolve()
    if (earlier !== undefined) expect(await earlier).toBe(true)
    await channel.notice("the queue has drained")
    await first.state.idle()

    const resumed = await harness(input)
    const redelivered = await sendOf(channelOf(resumed))
    expect(lines.map((line) => line.messageId)).toEqual(queued ? [earlierId] : [])
    expect(redelivered).toBe("withdrawn")
    expect(refusals).toEqual([])
    expect(accepts).toEqual(queued ? [earlierId, MESSAGE] : [MESSAGE])
  })
}

for (const held of ["queued behind another Send", "waiting for its write"] as const) {
  test(`a recovery pass while a frame owns its Send's handoff, ${held}, asks Dispatch nothing and leaves the Send to that frame`, async () => {
    const queued = held === "queued behind another Send"
    const earlierId = "44444444-4444-4444-8444-444444444444"
    const requests: string[] = []
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const earlierTaken = Promise.withResolvers<void>()
    const writeTaken = Promise.withResolvers<void>()
    const directory = receiptDirectories()
    const stored = (id: string) => ({
      message_id: id,
      body: `stored ${id}`,
      delivery: "steer",
      write_receipt: "pending",
    })
    const client = {
      acceptMessageDelivery: async (id: string) => {
        requests.push(`accept ${id}`)
        return stored(id)
      },
      recoverMessageDelivery: async (id: string) => {
        requests.push(`recover ${id}`)
        return stored(id)
      },
      confirmMessageDeliveryWritten: async (id: string) => {
        requests.push(`written ${id}`)
        return { ...stored(id), write_receipt: "written" }
      },
    } as unknown as DispatchClient
    const inbox: Parameters<typeof harness>[0]["inbox"] = async (line) => {
      lines.push(line)
      if (line.messageId === earlierId) await earlierTaken.promise
      else if (!queued) await writeTaken.promise
      return "taken"
    }
    const session = await harness({
      directory,
      link: fakeMod({}).link,
      dispatch: async () => client,
      inbox,
    })
    const channel = createChannelDelivery({
      identity: new SessionIdentity(SESSION, directory),
      notifier: { notification: async () => "taken" },
      reply: async () => {
        throw new Error("a written Send needs no reply")
      },
      routing: () => ({ router: session.nativeRouter, state: session.state }),
      bridgeQueue: true,
      stderr: (line) => session.warnings.push(line),
    })
    const send = (messageId?: string) =>
      channel.enqueue(
        {
          subject: DIRECT,
          raw: personSends(`words of ${messageId ?? MESSAGE}`, {
            ...(messageId === undefined ? {} : { messageId, eventId: `evt-${messageId}` }),
          }),
        },
        openDelivery,
      )
    const earlier = queued ? send(earlierId) : undefined
    if (queued) await until("the earlier Send at the bridge", () => lines.length === 1)
    const written = send()
    try {
      await until("the Send's accept", () => requests.includes(`accept ${MESSAGE}`))
      if (queued) await settled()
      else await until("the Send's write", () => lines.some((line) => line.messageId === MESSAGE))
      await session.recover()
      expect(requests.filter((request) => request.startsWith("recover"))).toEqual([])
      expect(withoutHandoffRecords(session.logs)).toEqual([])
    } finally {
      earlierTaken.resolve()
      writeTaken.resolve()
    }
    if (earlier !== undefined) expect(await earlier).toBe(true)
    expect(await written).toBe(true)
    expect(lines.filter((line) => line.messageId === MESSAGE)).toHaveLength(1)
    expect(requests.filter((request) => request.startsWith("recover"))).toEqual([])
  })
}

test("a frame of a Send that comes back while its first frame owns the handoff asks Dispatch nothing and leaves the Send to that frame", async () => {
  const requests: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const writeTaken = Promise.withResolvers<void>()
  const stored = { ...accepted("one write"), write_receipt: "pending" }
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod({}).link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          requests.push("accept")
          return stored
        },
        recoverMessageDelivery: async () => {
          requests.push("recover")
          return stored
        },
        confirmMessageDeliveryWritten: async () => {
          requests.push("written")
          return { ...stored, write_receipt: "written" }
        },
      }) as unknown as DispatchClient,
    inbox: async (line) => {
      lines.push(line)
      await writeTaken.promise
      return "taken"
    },
  })
  const first = session.router.route(frame(personSends("one write")))
  try {
    await until("the first frame's write", () => lines.length === 1)
    const again = await session.nativeRouter
      .prepare(
        frame(personSends("one write", { eventId: "evt-again" })),
        () => undefined,
        () => undefined,
      )
      .catch((error: unknown) => error)
    expect(again).toBeInstanceOf(UserTurnAcceptanceUnresolvedError)
    expect(requests).toEqual(["accept"])
  } finally {
    writeTaken.resolve()
  }
  expect(await first).toBe(true)
  expect(lines).toHaveLength(1)
  expect(session.warnings).toEqual([])
})

for (const writtenFirst of [true, false] as const) {
  test(`a second frame of a Send the mod took as a prompt hands the mod nothing again when its recovery answers the Send unwritten ${writtenFirst ? "after Claude Code wrote the prompt" : "while Claude Code has not yet written the prompt"}`, async () => {
    const key = `${MESSAGE}#1`
    const recovered = Promise.withResolvers<void>()
    const requests: string[] = []
    const stored = { ...accepted("one write"), write_receipt: "pending" }
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => {
            requests.push("accept")
            return stored
          },
          recoverMessageDelivery: async () => {
            requests.push("recover")
            await recovered.promise
            return stored
          },
          confirmMessageDeliveryWritten: async () => {
            requests.push("written")
            return { ...stored, write_receipt: "written" }
          },
        }) as unknown as DispatchClient,
    })
    const writePrompt = () =>
      session.observe({
        kind: "append",
        uuid: "row-one-write",
        door: "prompt",
        origin: { kind: "user" },
        message: { type: "user", content: [{ type: "text", text: "one write" }] },
      })
    expect(await session.router.route(frame(personSends("one write")))).toBe(true)
    expect(mod.madeOf("session.message")).toHaveLength(1)
    const again = session.router.route(frame(personSends("one write", { eventId: "evt-again" })))
    try {
      await until("the second frame's recovery to reach Dispatch", () =>
        requests.includes("recover"),
      )
      if (writtenFirst) {
        writePrompt()
        expect(session.state.nativeWritten(key)).toBe(true)
        await session.state.idle()
        expect((await readUserTurnState(session.stateFile)).receipt_states).toContainEqual([
          key,
          "written",
        ])
        expect(requests).toEqual(["accept", "recover"])
        expect(session.state.receiptConfirmed(key)).toBe(false)
      }
    } finally {
      recovered.resolve()
    }
    if (writtenFirst) expect(await again).toBe(true)
    else await again.catch(() => undefined)
    expect(mod.madeOf("session.message")).toHaveLength(1)
    if (!writtenFirst) {
      writePrompt()
      await until("the Send's write receipt", () => session.state.receiptConfirmed(key))
    }
    expect(requests).toEqual(["accept", "recover", "written"])
    expect(session.state.receiptConfirmed(key)).toBe(true)
    await session.state.idle()
    expect((await readUserTurnState(session.stateFile)).receipt_states).toContainEqual([
      key,
      "confirmed",
    ])
  })
}

for (const saved of ["held", "confirmed"] as const) {
  test(`a second frame whose stale answer meets a Send the session ${saved === "held" ? "holds unwritten" : "wrote and Dispatch confirmed"} settles with no picture read`, async () => {
    const key = `${MESSAGE}#1`
    const body = `What colour is this picture? ![blue](${PICTURE})`
    const recovered = Promise.withResolvers<void>()
    const requests: string[] = []
    const stored = { ...accepted(body), write_receipt: "pending" }
    const mod = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const session = await harness({
      directory: receiptDirectories(),
      link: mod.link,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => {
            requests.push("accept")
            return stored
          },
          recoverMessageDelivery: async () => {
            requests.push("recover")
            await recovered.promise
            return stored
          },
          confirmMessageDeliveryWritten: async () => {
            requests.push("written")
            return { ...stored, write_receipt: "written" }
          },
          getAgentArtifact: async () => {
            requests.push("picture")
            if (requests.filter((request) => request === "picture").length === 1) {
              throw new Error("Dispatch could not read the upload")
            }
            return {
              id: "pic-1",
              name: "blue.png",
              kind: "image",
              versions: [{ number: 1, mime: "image/png", size: PNG.length }],
            }
          },
          fileVersion: async () => ({ mime: "image/png", bytes: PNG }),
        }) as unknown as DispatchClient,
    })
    const writePrompt = () =>
      session.observe({
        kind: "append",
        uuid: "row-picture",
        door: "prompt",
        origin: { kind: "user" },
        message: {
          type: "user",
          content: [{ type: "text", text: "What colour is this picture? " }],
        },
      })
    expect(await session.router.route(frame(personSends(body)))).toBe(true)
    expect(requests).toEqual(["accept", "picture"])
    const again = session.router.route(frame(personSends(body, { eventId: "evt-again" })))
    try {
      await until("the second frame's recovery to reach Dispatch", () =>
        requests.includes("recover"),
      )
      if (saved === "confirmed") {
        writePrompt()
        expect(session.state.nativeWritten(key)).toBe(true)
        await session.state.idle()
        expect((await readUserTurnState(session.stateFile)).receipt_states).toContainEqual([
          key,
          "written",
        ])
        expect(requests).toEqual(["accept", "picture", "recover"])
        expect(session.state.receiptConfirmed(key)).toBe(false)
      }
    } finally {
      recovered.resolve()
    }
    expect(await again).toBe(true)
    if (saved === "held") {
      writePrompt()
      await until("the Send's write receipt", () => session.state.receiptConfirmed(key))
    }
    expect(mod.madeOf("session.message")).toHaveLength(1)
    expect(requests).toEqual(["accept", "picture", "recover", "written"])
    expect(session.state.receiptConfirmed(key)).toBe(true)
    await session.state.idle()
    expect((await readUserTurnState(session.stateFile)).receipt_states).toContainEqual([
      key,
      "confirmed",
    ])
  })
}

for (const answer of ["200", "a lost answer"] as const) {
  test(`a Stop while a Send's accept is open records its withdrawal at once, and the Send is never written once the accept answers ${answer}, nor after a restart`, async () => {
    const key = `${MESSAGE}#1`
    const accepting = Promise.withResolvers<void>()
    const answered = Promise.withResolvers<void>()
    const requests: string[] = []
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const refusals: (string | undefined)[] = []
    const directory = receiptDirectories()
    const stored = { ...accepted("stop before this"), write_receipt: "pending" }
    const cards: string[] = []
    const client = {
      acceptMessageDelivery: async () => {
        requests.push("accept")
        accepting.resolve()
        await answered.promise
        if (answer === "200") return stored
        throw new Error("the accept's answer was lost")
      },
      recoverMessageDelivery: async () => {
        requests.push("recover")
        return stored
      },
      confirmMessageDeliveryWritten: async () => {
        requests.push("written")
        return { ...stored, write_receipt: "written" }
      },
    } as unknown as DispatchClient
    const inbox: Parameters<typeof harness>[0]["inbox"] = async (line) => {
      lines.push(line)
      return "taken"
    }
    const input = { directory, link: fakeMod({}).link, dispatch: async () => client, inbox }
    const channelOf = (session: Harness) =>
      createChannelDelivery({
        identity: new SessionIdentity(SESSION, directory),
        notifier: {
          notification: async (line) => {
            cards.push(line.content)
            return "taken"
          },
        },
        reply: async (_delivery, result) => {
          refusals.push(result.error)
          return undefined
        },
        routing: () => ({ router: session.nativeRouter, state: session.state }),
        bridgeQueue: true,
        stderr: (line) => session.warnings.push(line),
      })
    const send = (channel: ChannelDelivery) =>
      channel.enqueue({ subject: DIRECT, raw: personSends("stop before this") }, openDelivery)

    const first = await harness(input)
    const channel = channelOf(first)
    const withdrawnSend = send(channel)
    try {
      await accepting.promise
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
      expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
      expect(await withdrawnSend).toBe("withdrawn")
      expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, ""]])
      expect(requests).toEqual(["accept"])
    } finally {
      answered.resolve()
    }
    await channel.notice("the queue has drained")
    await first.state.idle()
    expect(lines).toEqual([])
    await first.recover()
    expect(await send(channel)).toBe("withdrawn")
    const resumed = await harness(input)
    expect(await send(channelOf(resumed))).toBe("withdrawn")
    await resumed.recover()
    expect(lines).toEqual([])
    expect(refusals).toEqual([])
    expect(cards).toEqual(["the queue has drained"])
    expect(requests.filter((request) => request === "accept")).toHaveLength(1)
    expect(requests).not.toContain("written")
    expect(resumed.state.withdrawal(key)).toBe("")
    expect(resumed.state.nativeWritten(key)).toBe(false)
  })
}

const EARLIER_SEND = "44444444-4444-4444-8444-444444444444"

function threadRead(
  messageId: string,
  withdrawnAt: string | null,
  delivery: Readonly<Record<string, unknown>> = {},
) {
  return {
    message: {
      id: messageId,
      issue_key: null,
      author: { id: "alice", kind: "user" },
      body: `words of ${messageId}`,
      target: `session:${SESSION}`,
      in_reply_to: null,
      deliveries: [
        {
          message_id: messageId,
          attempt: 1,
          delivery: "steer",
          session_id: SESSION,
          envelope_id: null,
          duplicate: false,
          state: "sent",
          error: null,
          reply_id: null,
          created_at: "2026-09-30T00:00:00Z",
          requested_by: { id: "alice", kind: "user" },
          accepted_at: null,
          accepted_as: null,
          withdrawn_at: withdrawnAt,
          ...delivery,
        },
      ],
      created_at: "2026-09-30T00:00:00Z",
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
    },
    replies: [],
  }
}

function turnDispatch(input: {
  readonly requests: string[]
  readonly posted: string[]
  readonly body?: (id: string) => string
  readonly accept?: (id: string) => Promise<void>
  readonly recovered?: () => Record<string, unknown>
  readonly replying?: () => Promise<void>
}): DispatchClient {
  const stored = (id: string) => ({
    message_id: id,
    body: input.body?.(id) ?? `stored ${id}`,
    delivery: "steer",
    write_receipt: "pending",
  })
  return {
    acceptMessageDelivery: async (id: string) => {
      input.requests.push(`accept ${id}`)
      await input.accept?.(id)
      return stored(id)
    },
    recoverMessageDelivery: async (id: string) => {
      input.requests.push(`recover ${id}`)
      return { ...stored(id), ...input.recovered?.() }
    },
    confirmMessageDeliveryWritten: async (id: string) => {
      input.requests.push(`written ${id}`)
      return { ...stored(id), write_receipt: "written" }
    },
    deliveryReply: async (
      _resource: string,
      _id: string,
      reply: { readonly body?: string; readonly error?: string },
    ) => {
      input.posted.push(reply.error ?? reply.body ?? "")
      await input.replying?.()
      return {}
    },
    getMessageThread: async (id: string) => threadRead(id, null),
  } as unknown as DispatchClient
}

function paneChannel(
  session: Harness,
  cards: string[],
  posted: string[],
  replying?: () => Promise<void>,
): ChannelDeliveryPath {
  return createChannelDelivery({
    identity: new SessionIdentity(SESSION, session.directory),
    notifier: {
      notification: async (line) => {
        cards.push(line.content)
        return "taken"
      },
    },
    reply: async (_delivery, result) => {
      posted.push(result.error ?? result.body ?? "")
      await replying?.()
      return undefined
    },
    routing: () => ({ router: session.nativeRouter, state: session.state }),
    bridgeQueue: true,
    stderr: (line) => session.warnings.push(line),
  })
}

function sendOf(channel: ChannelDelivery, messageId?: string) {
  return channel.enqueue(
    {
      subject: DIRECT,
      raw: personSends(`words of ${messageId ?? MESSAGE}`, {
        ...(messageId === undefined ? {} : { messageId, eventId: `evt-${messageId}` }),
      }),
    },
    openDelivery,
  )
}

for (const [stopAnswer, dispatchHolds] of [
  ["never reached Dispatch", false],
  ["reached Dispatch before the process died", true],
] as const) {
  for (const after of ["a redelivered frame", "a recovery pass alone"] as const) {
    test(`a Send a Stop withdrew whose answer ${stopAnswer} gets ${dispatchHolds ? "no reply" : "the Stop's error reply once"} from ${after} after a restart, and is never written`, async () => {
      let clock = 1_000_000
      const key = `${MESSAGE}#1`
      const requests: string[] = []
      const posted: string[] = []
      const cards: string[] = []
      const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
      const earlierTaken = Promise.withResolvers<void>()
      const client = turnDispatch({
        requests,
        posted,
        recovered: () =>
          dispatchHolds
            ? { answered: true, withdrawn_at: "2026-12-07T00:00:01Z" }
            : posted.length > 0
              ? { answered: true }
              : {},
      })
      const input: Parameters<typeof harness>[0] = {
        directory: receiptDirectories(),
        link: fakeMod({}).link,
        dispatch: async () => client,
        inbox: async (line) => {
          lines.push(line)
          if (line.messageId === EARLIER_SEND) await earlierTaken.promise
          return "taken"
        },
        posting: (result) => posted.push(result.error ?? result.body ?? ""),
        now: () => clock,
      }

      const first = await harness(input)
      const channel = paneChannel(first, cards, posted)
      const earlier = sendOf(channel, EARLIER_SEND)
      await until("the earlier Send at the bridge", () => lines.length === 1)
      const withdrawn = sendOf(channel)
      await until("the Send's accept", () => requests.includes(`accept ${MESSAGE}`))
      await settled()
      const stop = channel.markWaitingPersonMessages()
      expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
      expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
      expect(await withdrawn).toBe("withdrawn")
      expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, ""]])
      earlierTaken.resolve()
      expect(await earlier).toBe(true)
      await channel.notice("the queue has drained")
      await first.state.idle()
      expect(posted).toEqual([])

      const resumed = await harness(input)
      clock += STOP_ANSWER_WINDOW_MS
      const again = paneChannel(resumed, cards, posted)
      if (after === "a redelivered frame") await sendOf(again)
      else await resumed.recover()
      expect(posted).toEqual(dispatchHolds ? [] : [STOP_WITHDREW_SEND])
      if (after === "a redelivered frame") await sendOf(again)
      await resumed.recover()
      expect(posted).toEqual(dispatchHolds ? [] : [STOP_WITHDREW_SEND])
      expect(lines.map((line) => line.messageId)).toEqual([EARLIER_SEND])
      expect(cards).toEqual(["the queue has drained"])
      expect(requests).not.toContain(`written ${MESSAGE}`)
      expect(resumed.state.nativeWritten(key)).toBe(false)
    })
  }
}

async function openAcceptWithdrawalAfterRestart(
  dispatchWill: "accepts" | "refuses" | "refuses as stale",
  after: "a redelivered frame" | "a recovery pass alone",
): Promise<void> {
  let clock = 1_000_000
  const key = `${MESSAGE}#1`
  const accepting = Promise.withResolvers<void>()
  const died = Promise.withResolvers<void>()
  const requests: string[] = []
  const posted: string[] = []
  const cards: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  let acceptedAtDispatch = false
  const answer = () => ({
    ...accepted("words of a withdrawn Send"),
    write_receipt: "pending",
    ...(posted.length > 0 ? { answered: true } : {}),
  })
  const client = {
    acceptMessageDelivery: async () => {
      requests.push("accept")
      if (requests.filter((request) => request === "accept").length === 1) {
        accepting.resolve()
        await died.promise
        throw new Error("the process died before this accept answered")
      }
      if (dispatchWill === "refuses") {
        throw new DispatchServiceError(
          "ACCEPT_ALREADY_ACCEPTED",
          409,
          "attempt 2 of this message was already accepted",
        )
      }
      if (dispatchWill === "refuses as stale") {
        throw new DispatchServiceError(
          "ACCEPT_STALE",
          409,
          "attempt 1 was requested more than a minute ago",
        )
      }
      acceptedAtDispatch = true
      return answer()
    },
    recoverMessageDelivery: async () => {
      requests.push("recover")
      if (!acceptedAtDispatch) {
        throw new DispatchServiceError(
          "RECOVER_NO_ACCEPTANCE",
          409,
          "this session has no accepted reservation to recover",
        )
      }
      return answer()
    },
    confirmMessageDeliveryWritten: async () => {
      requests.push("written")
      return { ...answer(), write_receipt: "written" }
    },
  } as unknown as DispatchClient
  const input: Parameters<typeof harness>[0] = {
    directory: receiptDirectories(),
    link: fakeMod({}).link,
    dispatch: async () => client,
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
    posting: (result) => posted.push(result.error ?? result.body ?? ""),
    now: () => clock,
  }

  const first = await harness(input)
  const channel = paneChannel(first, cards, posted)
  const withdrawn = sendOf(channel)
  try {
    await accepting.promise
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await withdrawn).toBe("withdrawn")
    expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, ""]])
  } finally {
    died.resolve()
  }
  await channel.notice("the queue has drained")
  await first.state.idle()
  expect(posted).toEqual([])

  const resumed = await harness(input)
  clock += STOP_ANSWER_WINDOW_MS
  const again = paneChannel(resumed, cards, posted)
  if (after === "a redelivered frame") await sendOf(again)
  else await resumed.recover()
  const replied = dispatchWill !== "refuses"
  expect({
    requests,
    replies: posted,
    confirmed: resumed.state.receiptConfirmed(key),
    reserved: resumed.state.canRecover(key),
    open: resumed.state.receiptAttempts(),
  }).toEqual({
    requests: ["accept", "recover", "accept"],
    ...(replied
      ? { replies: [STOP_WITHDREW_SEND], confirmed: true, reserved: false }
      : { replies: [], confirmed: false, reserved: false }),
    open: [],
  })
  if (dispatchWill === "accepts") acceptedAtDispatch = true
  if (after === "a redelivered frame") await sendOf(again)
  await resumed.recover()
  expect({ accepted: acceptedAtDispatch, replies: posted }).toEqual({
    accepted: dispatchWill === "accepts",
    replies: replied ? [STOP_WITHDREW_SEND] : [],
  })
  expect(lines).toEqual([])
  expect(cards).toEqual(["the queue has drained"])
  expect(requests).not.toContain("written")
  expect(resumed.state.nativeWritten(key)).toBe(false)
}

for (const dispatchWill of ["accepts", "refuses"] as const) {
  for (const after of ["a redelivered frame", "a recovery pass alone"] as const) {
    test(`a Send a Stop withdrew while its accept was open, whose answer never reached Dispatch, gets ${dispatchWill === "accepts" ? "the Stop's error reply once" : "no reply"} from ${after} after a restart when Dispatch finds no acceptance of it and ${dispatchWill === "accepts" ? "the dead process's accept commits after the recovery" : "refuses it for good"}`, async () => {
      await openAcceptWithdrawalAfterRestart(dispatchWill, after)
    })
  }
}

for (const after of ["a redelivered frame", "a recovery pass alone"] as const) {
  test(`a Send a Stop withdrew while its accept was open, whose answer never reached Dispatch, gets the Stop's error reply once from ${after} after a restart when Dispatch refuses the unaccepted path's accept as stale`, async () => {
    await openAcceptWithdrawalAfterRestart("refuses as stale", after)
  })
}

test("a Send a Stop withdrew while its prepare waited behind an earlier Send's open accept settles as withdrawn after a restart, with no accept, no write and no card", async () => {
  const key = `${MESSAGE}#1`
  const requests: string[] = []
  const posted: string[] = []
  const cards: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const accepting = Promise.withResolvers<void>()
  const answered = Promise.withResolvers<void>()
  const client = turnDispatch({
    requests,
    posted,
    accept: async (id) => {
      if (id !== EARLIER_SEND) {
        throw new DispatchServiceError("ACCEPT_STALE", 409, "the attempt can no longer be accepted")
      }
      accepting.resolve()
      await answered.promise
    },
  })
  const input: Parameters<typeof harness>[0] = {
    directory: receiptDirectories(),
    link: fakeMod({}).link,
    dispatch: async () => client,
    inbox: async (line) => {
      lines.push(line)
      return "taken"
    },
  }

  const first = await harness(input)
  const channel = paneChannel(first, cards, posted)
  const earlier = sendOf(channel, EARLIER_SEND)
  const withdrawn = sendOf(channel)
  try {
    await accepting.promise
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([
      { id: EARLIER_SEND, attempt: 1 },
      { id: MESSAGE, attempt: 1 },
    ])
    expect(await stop.finish([EARLIER_SEND, MESSAGE])).toEqual([
      { id: EARLIER_SEND, attempt: 1 },
      { id: MESSAGE, attempt: 1 },
    ])
    expect(await withdrawn).toBe("withdrawn")
  } finally {
    answered.resolve()
  }
  expect(await earlier).toBe("withdrawn")
  await channel.notice("the queue has drained")
  await first.state.idle()
  expect(requests).toEqual([`accept ${EARLIER_SEND}`])
  expect(first.state.handled(key)).toBe(false)
  expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([
    [`${EARLIER_SEND}#1`, ""],
    [key, ""],
  ])

  const resumed = await harness(input)
  expect(await sendOf(paneChannel(resumed, cards, posted))).toBe("withdrawn")
  expect(requests).toEqual([`accept ${EARLIER_SEND}`])
  expect(lines).toEqual([])
  expect(cards).toEqual(["the queue has drained"])
})

for (const [name, dispatchHolds] of [
  [
    "after a restart the recovery of command replies posts nothing for a command a Stop withdrew",
    true,
  ],
  [
    "after a restart a command a Stop withdrew whose answer never reached Dispatch gets the Stop's error reply once and no command reply",
    false,
  ],
] as const) {
  test(name, async () => {
    let clock = 1_000_000
    const key = `${MESSAGE}#1`
    const requests: string[] = []
    const posted: string[] = []
    const cards: string[] = []
    const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
    const earlierTaken = Promise.withResolvers<void>()
    const client = turnDispatch({
      requests,
      posted,
      body: (id) => (id === MESSAGE ? "/compact" : `stored ${id}`),
      recovered: () =>
        dispatchHolds
          ? { answered: true, withdrawn_at: "2026-12-07T00:00:01Z" }
          : posted.length > 0
            ? { answered: true }
            : {},
    })
    const input: Parameters<typeof harness>[0] = {
      directory: receiptDirectories(),
      link: fakeMod({}).link,
      dispatch: async () => client,
      inbox: async (line) => {
        lines.push(line)
        if (line.messageId === EARLIER_SEND) await earlierTaken.promise
        return "taken"
      },
      posting: (result) => posted.push(result.error ?? result.body ?? ""),
      now: () => clock,
    }

    const first = await harness(input)
    const channel = paneChannel(first, cards, posted)
    const earlier = sendOf(channel, EARLIER_SEND)
    await until("the earlier Send at the bridge", () => lines.length === 1)
    const command = sendOf(channel)
    await until("the command's queued receipt", () => first.state.command(key) === "queued")
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await command).toBe("withdrawn")
    earlierTaken.resolve()
    expect(await earlier).toBe(true)
    await first.state.idle()
    expect(first.state.command(key)).toBe("queued")
    expect((await readUserTurnState(first.stateFile)).withdrawn).toEqual([[key, ""]])

    const resumed = await harness(input)
    clock += STOP_ANSWER_WINDOW_MS
    await resumed.recover()
    expect(posted).toEqual(dispatchHolds ? [] : [STOP_WITHDREW_SEND])
    await resumed.recover()
    expect(posted).toEqual(dispatchHolds ? [] : [STOP_WITHDREW_SEND])
    expect(resumed.state.command(key)).toBe("answered")
    expect(lines.map((line) => line.messageId)).toEqual([EARLIER_SEND])
    expect(cards).toEqual([])
  })
}

test("a slash Send's start waits for the action that holds its attempt, and a Stop meanwhile keeps the command from running", async () => {
  const key = `${MESSAGE}#1`
  const requests: string[] = []
  const posted: string[] = []
  const cards: string[] = []
  const release = Promise.withResolvers<void>()
  let holding: Promise<void> | undefined
  const client = turnDispatch({
    requests,
    posted,
    body: () => "/compact",
    accept: async () => {
      holding = actOnAttempt(key, () => release.promise)
    },
  })
  const mod = fakeMod({})
  const session = await harness({
    directory: receiptDirectories(),
    link: mod.link,
    dispatch: async () => client,
    posting: (result) => posted.push(result.error ?? result.body ?? ""),
  })
  const channel = paneChannel(session, cards, posted)
  const command = sendOf(channel)
  try {
    await until("the command's receipt to be recorded", () => session.state.command(key))
    await session.state.idle()
    await settled()
    expect(session.state.command(key)).toBe("queued")
    expect(mod.madeOf("command.run")).toEqual([])
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect((await readUserTurnState(session.stateFile)).withdrawn).toEqual([[key, ""]])
  } finally {
    release.resolve()
    await holding
  }
  expect(await command).toBe("withdrawn")
  await session.state.idle()
  await settled()
  expect(session.state.command(key)).toBe("queued")
  expect(mod.madeOf("command.run")).toEqual([])
  expect(requests).toEqual([`accept ${MESSAGE}`])
  expect(posted).toEqual([])
  expect(cards).toEqual([])
})

test("a Send a Stop withdrew whose answer never reached Dispatch gets the Stop's error reply once from a recovery pass of the live process after the Stop's answer window, and none before it", async () => {
  let clock = 1_000_000
  const requests: string[] = []
  const posted: string[] = []
  const cards: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const earlierTaken = Promise.withResolvers<void>()
  const client = turnDispatch({
    requests,
    posted,
    recovered: () => (posted.length > 0 ? { answered: true } : {}),
  })
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod({}).link,
    dispatch: async () => client,
    inbox: async (line) => {
      lines.push(line)
      if (line.messageId === EARLIER_SEND) await earlierTaken.promise
      return "taken"
    },
    posting: (result) => posted.push(result.error ?? result.body ?? ""),
    now: () => clock,
  })
  const channel = paneChannel(session, cards, posted)
  const earlier = sendOf(channel, EARLIER_SEND)
  await until("the earlier Send at the bridge", () => lines.length === 1)
  const withdrawn = sendOf(channel)
  await until("the Send's accept", () => requests.includes(`accept ${MESSAGE}`))
  await settled()
  const stop = channel.markWaitingPersonMessages()
  expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
  expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
  expect(await withdrawn).toBe("withdrawn")
  earlierTaken.resolve()
  expect(await earlier).toBe(true)
  await channel.notice("the queue has drained")
  await session.state.idle()

  clock += STOP_ANSWER_WINDOW_MS - 1
  await session.recover()
  expect(requests.filter((request) => request === `recover ${MESSAGE}`)).toHaveLength(1)
  expect(posted).toEqual([])
  clock += 1
  await session.recover()
  expect(posted).toEqual([STOP_WITHDREW_SEND])
  await session.recover()
  expect(posted).toEqual([STOP_WITHDREW_SEND])
  expect(requests).not.toContain(`written ${MESSAGE}`)
  expect(lines.map((line) => line.messageId)).toEqual([EARLIER_SEND])
  expect(cards).toEqual(["the queue has drained"])
})

test("a dropped prompt whose first reply Dispatch refused is withdrawn by no Stop, and its owed reply is posted once, as a follow-up", async () => {
  const key = `${MESSAGE}#1`
  const requests: string[] = []
  const mod = fakeMod({
    "session.message": () => ({
      as: "prompt",
      deny: "a UserPromptSubmit hook blocked it",
      wrote: "nothing",
    }),
  })
  const session = await harness({
    directory: receiptDirectories(),
    link: mod.link,
    dispatch: async () => turnDispatch({ requests, posted: [], body: () => "ship it" }),
    replying: async (index) => {
      if (index === 0) {
        throw new DispatchServiceError("REPLY_REFUSED", 422, "Dispatch refused the reply")
      }
    },
  })
  expect(await session.router.route(frame(personSends("ship it")))).toBe(true)
  await until("the dropped prompt's reply", () => session.replies.length === 1)
  await session.router.idle()
  expect(session.warnings).toEqual([
    expect.stringContaining(`a reply to message ${MESSAGE} was not posted`),
  ])
  const stop = paneChannel(session, [], []).markWaitingPersonMessages()
  expect(await stop.ids?.()).toEqual([])
  expect(await stop.finish([])).toEqual([])
  expect(session.state.withdrawal(key)).toBeUndefined()

  await session.recover()
  await session.recover()
  const reply = { delivery: expect.objectContaining({ id: MESSAGE, attempt: 1 }) }
  expect(session.replies).toEqual([
    {
      ...reply,
      body: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it",
      followUp: false,
    },
    { ...reply, error: NATIVE_WRITE_REFUSED_REPLY, followUp: true },
  ])
  expect(session.state.record(key)).toMatchObject({ state: "refused", posted: true })
  expect(mod.madeOf("session.message")).toHaveLength(1)
})

async function unreservedWithdrawal(
  options: {
    readonly replying?: (messageId: string, stateFile: string) => Promise<void>
    readonly reading?: () => Promise<void>
    readonly recorded?: () => boolean
    readonly delivery?: () => Readonly<Record<string, unknown>>
  } = {},
) {
  let clock = 1_000_000
  const requestedAt = clock
  const requests: string[] = []
  const posted: string[] = []
  const cards: string[] = []
  const lines: Parameters<ChannelNotifier["notification"]>[0][] = []
  const directory = receiptDirectories()
  const stateFile = userTurnStateFile(directory, SESSION)
  const replyAttempts: string[] = []
  const threadReads: string[] = []
  const accepting = Promise.withResolvers<void>()
  const answered = Promise.withResolvers<void>()
  let acceptedMessage = false
  const recorded = (): boolean => options.recorded?.() === true
  const client = {
    ...turnDispatch({
      requests,
      posted,
      accept: async (id) => {
        if (id === EARLIER_SEND) {
          accepting.resolve()
          await answered.promise
          return
        }
        if (clock > requestedAt + 60_000) {
          throw new DispatchServiceError(
            "ACCEPT_STALE",
            409,
            "attempt 1 was requested more than a minute ago",
          )
        }
        acceptedMessage = true
      },
    }),
    recoverMessageDelivery: async (id: string) => {
      requests.push(`recover ${id}`)
      if (id === MESSAGE && !acceptedMessage)
        throw new DispatchServiceError(
          "RECOVER_NO_ACCEPTANCE",
          409,
          "this session has no acceptance of this attempt to recover",
        )
      return {
        message_id: id,
        body: `stored ${id}`,
        delivery: "steer",
        write_receipt: "pending",
        ...(recorded() ? { answered: true, withdrawn_at: "2026-12-10T00:00:01Z" } : {}),
      }
    },
    deliveryReply: async (
      _resource: string,
      id: string,
      result: { readonly body?: string; readonly error?: string },
    ) => {
      replyAttempts.push(id)
      await options.replying?.(id, stateFile)
      posted.push(result.error ?? result.body ?? "")
      return {}
    },
    getMessageThread: async (id: string) => {
      if (id === MESSAGE) {
        threadReads.push(id)
        await options.reading?.()
      }
      return threadRead(
        id,
        recorded() ? "2026-12-10T00:00:01Z" : null,
        id === MESSAGE ? options.delivery?.() : undefined,
      )
    },
  } as unknown as DispatchClient
  const harnesses: Harness[] = []
  const start = async (): Promise<Harness> => {
    const started: Harness = await harness({
      directory,
      link: fakeMod({}).link,
      dispatch: async () => client,
      inbox: async (line) => {
        lines.push(line)
        return "taken"
      },
      posting: (result) => posted.push(result.error ?? result.body ?? ""),
      replying: async (index) => {
        const reply = started.replies[index]
        if (reply !== undefined) await options.replying?.(reply.delivery.id, started.stateFile)
      },
      now: () => clock,
    })
    harnesses.push(started)
    return started
  }
  const session = await start()
  const channel = paneChannel(session, cards, posted)
  const earlier = sendOf(channel, EARLIER_SEND)
  const withdrawn = sendOf(channel)
  try {
    await accepting.promise
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([
      { id: EARLIER_SEND, attempt: 1 },
      { id: MESSAGE, attempt: 1 },
    ])
    expect(await stop.finish([EARLIER_SEND, MESSAGE])).toEqual([
      { id: EARLIER_SEND, attempt: 1 },
      { id: MESSAGE, attempt: 1 },
    ])
    expect(await withdrawn).toBe("withdrawn")
  } finally {
    answered.resolve()
  }
  expect(await earlier).toBe("withdrawn")
  await channel.notice("the queue has drained")
  await session.state.idle()
  expect(requests).toEqual([`accept ${EARLIER_SEND}`])
  expect(session.state.handled(`${MESSAGE}#1`)).toBe(false)
  return {
    session,
    channel,
    requests,
    cards,
    lines,
    stateFile,
    restart: start,
    advance: (ms: number) => {
      clock += ms
    },
    accepted: (): boolean => acceptedMessage,
    threadReads: (): number => threadReads.length,
    stopReplies: (): number => posted.filter((text) => text === STOP_WITHDREW_SEND).length,
    stopRepliesOn: (messageId: string): number =>
      replyAttempts.filter((id) => id === messageId).length +
      harnesses
        .flatMap((each) => each.replies)
        .filter((reply) => reply.delivery.id === messageId && reply.error === STOP_WITHDREW_SEND)
        .length,
  }
}

for (const after of ["a recovery pass", "a redelivered frame"] as const) {
  test(`a Send a Stop withdrew before its prepare whose Stop answer Dispatch recorded gets no error reply from ${after} after a restart`, async () => {
    const key = `${MESSAGE}#1`
    const rig = await unreservedWithdrawal({ recorded: () => true })
    const resumed = await rig.restart()
    rig.advance(STOP_ANSWER_WINDOW_MS)
    if (after === "a redelivered frame") {
      expect(await sendOf(paneChannel(resumed, rig.cards, []))).toBe("withdrawn")
      expect(rig.threadReads()).toBe(0)
    }
    await resumed.recover()
    expect(rig.threadReads()).toBe(1)
    expect(resumed.state.receiptConfirmed(key)).toBe(true)
    expect(resumed.logs).toContain(
      `Dispatch holds the outcome of attempt ${key}, which a Stop withdrew, so its error reply is not posted`,
    )
    await resumed.recover()
    expect(await sendOf(paneChannel(resumed, rig.cards, []))).toBe(true)
    expect(rig.threadReads()).toBe(1)
    expect(rig.stopReplies()).toBe(0)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(0)
    expect(rig.accepted()).toBe(false)
    expect(rig.lines).toEqual([])
    expect(rig.cards).toEqual(["the queue has drained"])
  })
}

test("a Send a Stop withdrew before its prepare gets no error reply while its Stop answer may still reach Dispatch across a restart, and one once that answer's window has passed unrecorded", async () => {
  const key = `${MESSAGE}#1`
  const rig = await unreservedWithdrawal()
  expect((await readUserTurnState(rig.stateFile)).withdrawn_recorded_at).toContainEqual([
    key,
    1_000_000,
  ])
  rig.advance(1_000)
  const resumed = await rig.restart()
  await resumed.recover()
  expect(await sendOf(paneChannel(resumed, rig.cards, []))).toBe("withdrawn")
  expect(rig.threadReads()).toBe(0)
  expect(rig.stopReplies()).toBe(0)
  expect(stopAnswerOwed(resumed.state.stopAnswerDue(key), resumed.state.now())).toBe(false)
  rig.advance(STOP_ANSWER_WINDOW_MS - 1_000)
  await resumed.recover()
  expect(rig.threadReads()).toBe(1)
  expect(rig.stopRepliesOn(MESSAGE)).toBe(1)
  expect(resumed.state.receiptConfirmed(key)).toBe(true)
  await resumed.recover()
  expect(rig.stopRepliesOn(MESSAGE)).toBe(1)
  expect(rig.accepted()).toBe(false)
  expect(rig.lines).toEqual([])
})

for (const later of ["shows no record", "shows the Stop's answer recorded"] as const) {
  test(`a Send a Stop withdrew before its prepare gets no error reply from a pass whose read of the message fails, and the next pass's read that ${later} settles it`, async () => {
    const key = `${MESSAGE}#1`
    let failing = true
    const rig = await unreservedWithdrawal({
      reading: async () => {
        if (failing) throw new Error("Dispatch could not be reached")
      },
      recorded: () => !failing && later === "shows the Stop's answer recorded",
    })
    rig.advance(STOP_ANSWER_WINDOW_MS)
    await rig.session.recover()
    expect(rig.threadReads()).toBe(1)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(0)
    expect(rig.session.state.withdrawal(key)).toBe("")
    expect(rig.session.state.receiptConfirmed(key)).toBe(false)
    expect(stopAnswerOwed(rig.session.state.stopAnswerDue(key), rig.session.state.now())).toBe(true)
    expect(rig.session.warnings).toContainEqual(
      expect.stringContaining(`could not recover Claude message ${key}`),
    )
    failing = false
    await rig.session.recover()
    expect(rig.threadReads()).toBe(2)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(later === "shows no record" ? 1 : 0)
    expect(rig.session.state.receiptConfirmed(key)).toBe(true)
    await rig.session.recover()
    expect(rig.threadReads()).toBe(2)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(later === "shows no record" ? 1 : 0)
    expect(rig.accepted()).toBe(false)
  })
}

for (const where of ["in the same process", "after a restart"] as const) {
  test(`a Send a Stop withdrew before its prepare that no answer of the Stop names gets the Stop's error reply at once, ${where}`, async () => {
    const key = `${MESSAGE}#1`
    const rig = await unreservedWithdrawal()
    rig.session.state.withdrawalUnnamed(key)
    await rig.session.state.idle()
    const saved = await readUserTurnState(rig.stateFile)
    expect(saved.withdrawn).toContainEqual([key, ""])
    expect(saved.withdrawn_recorded_at ?? []).not.toContainEqual([key, expect.any(Number)])
    const owner = where === "after a restart" ? await rig.restart() : rig.session
    await owner.recover()
    expect(rig.threadReads()).toBe(1)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(1)
    expect(owner.state.receiptConfirmed(key)).toBe(true)
    await owner.recover()
    expect(rig.stopRepliesOn(MESSAGE)).toBe(1)
    expect(rig.accepted()).toBe(false)
  })
}

for (const [settledBy, delivery, posts] of [
  ["a reply", { reply_id: "66666666-6666-4666-8666-666666666666", state: "sent" }, 0],
  ["a host failure", { state: "failed", error: "the session refused the message" }, 0],
  [
    "the expiry of its write receipt, which settles nothing",
    { state: "failed", write_receipt_expired_at: "2026-12-10T00:00:02Z" },
    1,
  ],
] as const) {
  test(`a Send a Stop withdrew before its prepare gets ${posts === 1 ? "the Stop's error reply" : "no error reply"} where Dispatch's read shows the attempt failed or answered by ${settledBy}`, async () => {
    const key = `${MESSAGE}#1`
    const rig = await unreservedWithdrawal({ delivery: () => delivery })
    rig.advance(STOP_ANSWER_WINDOW_MS)
    await rig.session.recover()
    expect(rig.threadReads()).toBe(1)
    expect(rig.stopRepliesOn(MESSAGE)).toBe(posts)
    expect(rig.session.state.receiptConfirmed(key)).toBe(true)
    await rig.session.recover()
    expect(rig.stopRepliesOn(MESSAGE)).toBe(posts)
  })
}

test("a Send a Stop withdrew before its prepare, with no reservation, gets the Stop's error reply once from a recovery pass after the Stop's answer window", async () => {
  const { session, requests, cards, lines, advance, stopReplies } = await unreservedWithdrawal()
  advance(STOP_ANSWER_WINDOW_MS - 1)
  await session.recover()
  expect(stopReplies()).toBe(0)
  advance(1)
  await session.recover()
  expect(requests).not.toContain(`recover ${MESSAGE}`)
  expect(requests).not.toContain(`accept ${MESSAGE}`)
  expect(stopReplies()).toBe(2)
  await session.recover()
  expect(stopReplies()).toBe(2)
  expect(lines).toEqual([])
  expect(cards).toEqual(["the queue has drained"])
})

test("a Send a Stop withdrew before its prepare is refused with the Stop's error reply at the answer window without a stale accept", async () => {
  const key = `${MESSAGE}#1`
  const { session, channel, requests, cards, lines, advance, accepted, stopRepliesOn } =
    await unreservedWithdrawal()
  advance(STOP_ANSWER_WINDOW_MS)
  await session.recover()
  expect(accepted()).toBe(false)
  expect(stopRepliesOn(MESSAGE)).toBe(1)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  expect(requests).not.toContain(`accept ${MESSAGE}`)
  expect(requests).not.toContain(`recover ${MESSAGE}`)
  expect(session.state.handled(key)).toBe(false)
  expect(stopAnswerOwed(session.state.stopAnswerDue(key), session.state.now())).toBe(false)
  await session.recover()
  expect(stopRepliesOn(MESSAGE)).toBe(1)
  expect(await sendOf(channel)).toBe(true)
  expect(stopRepliesOn(MESSAGE)).toBe(1)
  expect(accepted()).toBe(false)
  expect(lines).toEqual([])
  expect(cards).toEqual(["the queue has drained"])
})

test("a Send a Stop withdrew before its prepare whose Stop error reply fails to post at the answer window gets it from the next pass", async () => {
  const key = `${MESSAGE}#1`
  let failing = true
  const { session, advance, accepted, stopRepliesOn } = await unreservedWithdrawal({
    replying: async (id) => {
      if (id !== MESSAGE || !failing) return
      failing = false
      throw new Error("Dispatch could not be reached")
    },
  })
  advance(STOP_ANSWER_WINDOW_MS)
  await session.recover()
  expect(stopRepliesOn(MESSAGE)).toBe(1)
  expect(session.state.receiptConfirmed(key)).toBe(false)
  expect(stopAnswerOwed(session.state.stopAnswerDue(key), session.state.now())).toBe(true)
  await session.recover()
  expect(stopRepliesOn(MESSAGE)).toBe(2)
  expect(session.state.receiptConfirmed(key)).toBe(true)
  await session.recover()
  expect(stopRepliesOn(MESSAGE)).toBe(2)
  expect(accepted()).toBe(false)
})

for (const reservation of ["reserved", "unreserved"] as const) {
  test(`a Stop error reply Dispatch took whose record could not be saved is saved by the next pass, which posts no second reply (${reservation})`, async () => {
    const key = `${MESSAGE}#1`
    let blocking = true
    const { session, advance, stopRepliesOn } = await unreservedWithdrawal({
      replying: async (id, stateFile) => {
        if (id !== MESSAGE || !blocking) return
        blocking = false
        await rm(stateFile)
        await mkdir(stateFile)
      },
    })
    if (reservation === "reserved") await session.state.handle(key)
    advance(STOP_ANSWER_WINDOW_MS)
    await session.recover()
    expect(stopRepliesOn(MESSAGE)).toBe(1)
    expect(session.state.receiptConfirmed(key)).toBe(false)
    await rm(session.stateFile, { recursive: true })
    await session.recover()
    expect(stopRepliesOn(MESSAGE)).toBe(1)
    expect(session.state.receiptConfirmed(key)).toBe(true)
    expect(
      userTurnState(session.stateFile, await readUserTurnState(session.stateFile)).receiptConfirmed(
        key,
      ),
    ).toBe(true)
  })
}

for (const first of ["frame", "pass"] as const) {
  test(`a Send a Stop withdrew before its prepare is refused once when a frame and a recovery pass race, the ${first} first on its owner`, async () => {
    const { session, channel, requests, lines, advance, stopReplies } = await unreservedWithdrawal()
    advance(STOP_ANSWER_WINDOW_MS)
    const release = Promise.withResolvers<void>()
    const holding = actOnAttempt(`${MESSAGE}#1`, () => release.promise)
    let frame: Promise<unknown>
    let pass: Promise<void>
    if (first === "frame") {
      frame = sendOf(channel)
      await settled()
      pass = session.recover()
    } else {
      pass = session.recover()
      await settled()
      frame = sendOf(channel)
    }
    try {
      await settled()
    } finally {
      release.resolve()
      await holding
    }
    await frame
    await pass
    await session.recover()
    await session.recover()
    expect(requests.filter((request) => request === `accept ${MESSAGE}`)).toHaveLength(0)
    expect(stopReplies()).toBe(2)
    expect(session.state.receiptConfirmed(`${MESSAGE}#1`)).toBe(true)
    expect(session.state.handled(`${MESSAGE}#1`)).toBe(false)
    expect(lines).toEqual([])
  })
}

test("a Stop of a restored older attempt that the mod names by its message id leaves the newer attempt Claude Code holds alone", async () => {
  const prompted = Promise.withResolvers<void>()
  const prompt = Promise.withResolvers<ModCallResults["session.message"]>()
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod({
      "session.message": () => {
        prompted.resolve()
        return prompt.promise
      },
    }).link,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (id: string) => ({
          message_id: id,
          body: `stored ${id}`,
          delivery: "aside",
          write_receipt: "pending",
        }),
      }) as unknown as DispatchClient,
  })
  const restored = `${MESSAGE}#1`
  const handed = `${MESSAGE}#2`
  await session.state.handle(restored)
  const channel = stopChannel(session)
  const retried = channel.enqueue(
    {
      subject: DIRECT,
      raw: personSends(`words of ${MESSAGE}`, { attempt: 2, mode: "aside", eventId: "evt-retry" }),
    },
    openDelivery,
  )
  try {
    await prompted.promise
    expect(session.nativeRouter.holdsAttempt(handed)).toBe(true)
    const stop = channel.markWaitingPersonMessages()
    expect(await stop.ids?.()).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(await stop.finish([MESSAGE])).toEqual([{ id: MESSAGE, attempt: 1 }])
    expect(session.state.withdrawal(restored)).toBe("")
    expect(session.state.withdrawal(handed)).toBeUndefined()
  } finally {
    prompt.resolve({ as: "prompt" })
  }
  await retried
})

for (const change of [
  "unnamed withdrawal",
  "elapsed answer window",
  "ordinary heartbeat",
] as const) {
  test(`an overlapping recovery reruns only for a newly owed Stop answer: ${change}`, async () => {
    let clock = 1_000_000
    const key = `${MESSAGE}#1`
    const requests: string[] = []
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const session = await harness({
      directory: receiptDirectories(),
      link: fakeMod().link,
      now: () => clock,
      dispatch: async () =>
        ({
          recoverMessageDelivery: async (id: string) => {
            requests.push(id)
            if (id === EARLIER_SEND) {
              entered.resolve()
              await release.promise
            }
            return { ...accepted("stored words"), message_id: id, write_receipt: "pending" }
          },
        }) as unknown as DispatchClient,
    })
    await session.state.handle(key)
    await session.state.withdraw(key, "")
    await session.state.handle(`${EARLIER_SEND}#1`)
    const recovering = session.recover()
    await entered.promise
    let overlapping: Promise<void> | undefined
    try {
      expect(requests).toEqual([MESSAGE, EARLIER_SEND])
      expect(session.replies).toEqual([])
      if (change === "unnamed withdrawal") session.state.withdrawalUnnamed(key)
      if (change === "elapsed answer window") clock += STOP_ANSWER_WINDOW_MS
      overlapping = session.recover()
    } finally {
      release.resolve()
      await recovering
      await overlapping
    }
    const owed = change !== "ordinary heartbeat"
    expect(session.replies.map(({ error }) => error)).toEqual(owed ? [STOP_WITHDREW_SEND] : [])
    expect(requests).toEqual(
      owed ? [MESSAGE, EARLIER_SEND, MESSAGE, EARLIER_SEND] : [MESSAGE, EARLIER_SEND],
    )
    expect(session.state.receiptConfirmed(key)).toBe(owed)
    expect(session.warnings).toEqual([])
  })
}

for (const held of [
  "the recovery's reply is on its way when the returned frame comes",
  "the returned frame's reply is on its way when the recovery comes",
] as const) {
  test(`after a restart, a command is answered once where ${held}`, async () => {
    const key = `${MESSAGE}#1`
    const directory = receiptDirectories()
    const file = userTurnStateFile(directory, SESSION)
    const died = userTurnState(file, await readUserTurnState(file))
    await died.handle(key)
    await died.queueCommand(key)
    const requests: string[] = []
    const posted: string[] = []
    const cards: string[] = []
    const posting = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const holdFirst = async (): Promise<void> => {
      if (posted.length > 1) return
      posting.resolve()
      await release.promise
    }
    const recoveryHeld = held.startsWith("the recovery's reply")
    const client = turnDispatch({
      requests,
      posted,
      body: () => "/compact",
      ...(recoveryHeld ? { replying: holdFirst } : {}),
    })
    const resumed = await harness({
      directory,
      link: fakeMod({}).link,
      dispatch: async () => client,
    })
    const channel = paneChannel(resumed, cards, posted, recoveryHeld ? undefined : holdFirst)
    const sendAgain = async (): Promise<{ readonly settles: Promise<unknown> }> => {
      const outcome = await sendOf(channel)
      return {
        settles: typeof outcome === "object" ? outcome.settlement : Promise.resolve(outcome),
      }
    }
    let again: { readonly settles: Promise<unknown> } | undefined
    try {
      if (recoveryHeld) {
        const recovering = resumed.recover()
        await posting.promise
        again = await sendAgain()
        expect(posted).toHaveLength(1)
        release.resolve()
        await recovering
      } else {
        again = await sendAgain()
        await posting.promise
        await resumed.recover()
        expect(resumed.logs).toContain(recoveryQueuedLine({ key }))
        expect(posted).toHaveLength(1)
        release.resolve()
      }
    } finally {
      release.resolve()
    }
    expect(await again?.settles).toBe("done")
    await until("every recovery step that waited to end", () => {
      const waited = resumed.logs.filter((line) => line === recoveryQueuedLine({ key })).length
      return resumed.logs.filter((line) => line === recoveryEndedLine({ key })).length === waited
    })
    expect(posted).toEqual([MOVED_COMMAND_REFUSAL])
    expect(resumed.state.command(key)).toBe("answered")
    expect(cards).toEqual([])
  })
}

test("a recovered Dispatch Send does not answer the delivery before the exact Claude row is attributed on disk", async () => {
  const finishing = Promise.withResolvers<ModCallResults["composer.finish"]>()
  const entered = Promise.withResolvers<void>()
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt", deny: HOST_STOPPED }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => finishing.promise,
  })
  const text = "@literal-file\nSecond line"
  const session = await harness({
    recordTakes: true,
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        expect(key).toBe("Enter")
        expect(await ready()).toBe(true)
        expect(current()).toBe(true)
        beforeWrite()
        entered.resolve()
        return true
      },
    },
    accept: () => accepted(text),
  })
  try {
    const delivery = session.router.route(frame(personSends(text)))
    let answered = false
    void delivery.then(() => {
      answered = true
    })
    await entered.promise
    const recovery = mod.madeOf("composer.prepare")[0]?.recovery
    expect(recovery).toMatchObject({ kind: "prompt", text, messageId: MESSAGE })
    expect(recovery?.kind === "prompt" && recovery.marker.startsWith(RECOVERY_MARKER_PREFIX)).toBe(
      true,
    )
    session.observe({
      kind: "append",
      uuid: "same-text-typed-at-terminal",
      door: "prompt",
      origin: { kind: "composer" },
      message: { content: [{ type: "text", text }], type: "user", role: "user" },
    })
    expect(session.state.messageOf("same-text-typed-at-terminal")).toBeUndefined()
    expect(answered).toBe(false)
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
    finishing.resolve({ kind: "prompt", uuid: "exact-Claude-row" })
    expect(await delivery).toBe(true)
    expect((await readUserTurnState(session.stateFile)).rows).toEqual([
      { row: "exact-Claude-row", message_id: MESSAGE, exact: true, attempt: `${MESSAGE}#1` },
    ])
    await until("the recovered terminal take marker", async () =>
      (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
    )
  } finally {
    await session.close()
  }
})

test("a later post with the words of one that a Stop withdrew, or that became a row, is recorded as itself", async () => {
  const LATER = "77777777-7777-4777-8777-777777777777"
  for (const end of ["withdrawn", "row"] as const) {
    let waits = true
    const mod = fakeMod({
      "session.message": () => (waits ? { as: "prompt", waits: true } : { as: "prompt" }),
    })
    const session = await harness({
      link: mod.link,
      accept: (id) => ({ ...accepted("continue"), message_id: id }),
    })
    const row = (uuid: string, id: string): ModEvent => ({
      kind: "append",
      uuid,
      door: "prompt",
      origin: { kind: "plugin", name: "claude-envoy", asUser: true },
      message: { type: "user", role: "user", content: [{ type: "text", text: "continue" }] },
      wrote: "message",
      dispatchMessageId: id,
    })
    try {
      expect(await session.router.route(frame(personSends("continue")))).toBe("waits")
      session.observe(
        end === "row"
          ? row("first-row", MESSAGE)
          : {
              kind: "turn-complete",
              turnId: "turn",
              stopReason: "aborted",
              stop: { token: "stop", withdrawn: [MESSAGE] },
            },
      )
      waits = false
      expect(await session.router.route(frame(personSends("continue", { id: LATER })))).toBe(true)
      const { dispatchMessageId: _, ...unstamped } = row("later-row", LATER) as Extract<
        ModEvent,
        { kind: "append" }
      >
      session.observe(unstamped)
      await session.close()
      expect(session.state.messageOf("later-row")).toBe(LATER)
      expect(session.state.messageOf("first-row")).toBe(end === "row" ? MESSAGE : undefined)
    } finally {
      await session.close()
    }
  }
})

test("the kept text of a waiting post goes when a Stop withdraws it before its repeat is written, or the repeat is refused", async () => {
  const directory = turnDirectory()
  const kept = async () => (await readUserTurnState(userTurnStateFile(directory, SESSION))).waiting
  for (const end of ["withdrawn", "refused"] as const) {
    let answer: ModCallResults["session.message"] = { as: "prompt", waits: true }
    const mod = fakeMod({ "session.message": () => answer })
    const input = {
      link: mod.link,
      accept: () => accepted("continue"),
      directory,
    }
    const attempt = end === "withdrawn" ? 1 : 2
    const post = () => frame(personSends("continue", { attempt }))
    const first = await harness(input)
    expect(await first.router.route(post())).toBe("waits")
    await first.close()
    const key = `${MESSAGE}#${attempt}`
    expect(await kept()).toEqual([{ attempt: key, message_id: MESSAGE, body: "continue", mode: "steer" }])

    const resumed = await harness(input)
    expect(resumed.state.waiting(key)).toEqual({ messageId: MESSAGE, body: "continue", mode: "steer" })
    expect(resumed.state.waiting(`${MESSAGE}#${attempt + 1}`)).toBeUndefined()
    if (end === "withdrawn") {
      resumed.observe({
        kind: "turn-complete",
        turnId: "turn",
        stopReason: "aborted",
        stop: { token: "stop", withdrawn: [MESSAGE] },
      })
    } else {
      answer = { as: "prompt", deny: "This session already holds 100 queued messages." }
      await resumed.router.route(frame(personSends("a changed relay preview", { attempt })))
    }
    await resumed.close()
    expect(await kept()).toBeUndefined()
    expect(resumed.accepts).toEqual([])
    expect(mod.madeOf("session.message")).toHaveLength(end === "withdrawn" ? 1 : 2)
    expect(mod.madeOf("session.message").at(-1)?.content).toEqual([{ type: "text", text: "continue" }])
  }
})

test("one post more than the session can hold ends none of those that wait", async () => {
  let held = 0
  const mod = fakeMod({
    "session.message": () =>
      held++ < WITHDRAWABLE_MESSAGE_LIMIT
        ? { as: "prompt", waits: true }
        : { as: "prompt", deny: "This session already holds 100 queued messages." },
  })
  const session = await harness({
    link: mod.link,
    accept: (id) => ({ ...accepted("continue"), message_id: id }),
  })
  const idOf = (index: number) => `88888888-8888-4888-8888-${String(index).padStart(12, "0")}`
  const ends: unknown[] = []
  try {
    for (let index = 0; index <= WITHDRAWABLE_MESSAGE_LIMIT; index += 1) {
      const write = await session.router.prepare(
        frame(personSends("continue", { id: idOf(index) })),
        () => undefined,
        () => undefined,
      )
      const outcome = await write?.handoff()
      if (typeof outcome === "object" && "settlement" in outcome) {
        void outcome.settlement.then((end) => ends.push([index, end]))
      }
    }
    await session.close()
    expect(held).toBe(WITHDRAWABLE_MESSAGE_LIMIT + 1)
    expect(ends).toEqual([])
  } finally {
    await session.close()
  }
})

test("after a tmux stop, a message with a picture enters as its text alone and its row carries the Dispatch message id", async () => {
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt", deny: HOST_STOPPED }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "prompt", uuid: "picture-message-row" }),
  })
  const text = `What colour is this picture? ![blue](${PICTURE})`
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        expect(key).toBe("Enter")
        expect(await ready()).toBe(true)
        expect(current()).toBe(true)
        beforeWrite()
        return true
      },
    },
    accept: () => accepted(text),
    servesPicture: true,
  })
  try {
    const took = await session.router.route(frame(personSends(text)))

    expect(mod.madeOf("session.message")).toEqual([
      {
        content: [
          { type: "text", text },
          {
            type: "image",
            source: {
              type: "base64",
              media_type: "image/png",
              data: Buffer.from(PNG).toString("base64"),
            },
          },
        ],
        eventId: "evt-send",
        message: { kind: "person", messageId: MESSAGE, attempt: 1, text },
      },
    ])
    const recovery = mod.madeOf("composer.prepare")[0]?.recovery
    expect(recovery).toMatchObject({ kind: "prompt", text, messageId: MESSAGE })
    expect(recovery?.kind === "prompt" && recovery.marker.startsWith(RECOVERY_MARKER_PREFIX)).toBe(
      true,
    )
    expect(took).toBe(true)
    expect(session.replies).toEqual([])
    expect((await readUserTurnState(session.stateFile)).rows).toEqual([
      { row: "picture-message-row", message_id: MESSAGE, exact: true, attempt: `${MESSAGE}#1` },
    ])
  } finally {
    await session.close()
  }
})

test("only the exact stopped prompt refusal reaches the pane guard, and a failed guard records no delivery", async () => {
  for (const deny of [HOST_STOPPED, `${HOST_STOPPED}.`]) {
    let guarded = 0
    const mod = fakeMod({ "session.message": () => ({ as: "prompt", deny, wrote: "nothing" }) })
    const session = await harness({
      link: mod.link,
      accept: () => accepted("do not type this"),
      pane: {
        verify: async () => {
          guarded += 1
          throw new Error("the pane went into copy mode")
        },
        key: async () => {
          throw new Error("no key may be sent")
        },
      },
    })
    try {
      expect(await session.router.route(frame(personSends("do not type this")))).toBe(
        deny === HOST_STOPPED ? "refused" : true,
      )
      expect(guarded).toBe(deny === HOST_STOPPED ? 1 : 0)
      if (deny === HOST_STOPPED)
        expect(session.order).toContain("reply:the pane went into copy mode")
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
      expect(mod.calls.map((call) => call.call)).toEqual(["session.message"])
    } finally {
      await session.close()
    }
  }
})

test("a stopped slash message keeps the command route, submits the exact line once, and replies with composer output", async () => {
  const command = "/context"
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": () => ({ context: ["## Context Usage\n\n"] }),
  })
  const keys: string[] = []
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        keys.push(key)
        return true
      },
    },
    accept: () => accepted(command),
  })
  try {
    expect(await session.router.route(frame(personSends(command)))).toBe(true)
    await waitFor(async () => session.replies.length > 0, "the command's composer result")
    expect(session.replies[0]?.body).toBe("## Context Usage\n\n")
    expect(mod.madeOf("session.message")).toEqual([])
    expect(mod.madeOf("command.run")).toEqual([{ command: "context", token: expect.any(String) }])
    expect(mod.madeOf("composer.prepare")[0]?.recovery).toEqual({
      kind: "command",
      text: command,
      command: "context",
      args: "",
    })
    expect(keys).toEqual(["Enter"])
  } finally {
    await session.close()
  }
})

test("a stopped row-only /cost command replies from stdout and claims its echo", async () => {
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": () => ({}),
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/cost"),
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await waitFor(async () => mod.madeOf("composer.run").length === 1, "the recovered command")
    const token = mod.madeOf("composer.run")[0]?.token
    if (token === undefined) throw new Error("the recovered command has no owner")
    session.observe({ kind: "command-complete", token })
    session.observe(commandEcho("usage", ""))
    session.observe(commandOutput("Total cost:            $0.0993"))
    await waitFor(async () => session.replies.length === 1, "the recovered command's stdout")

    expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
    expect(mod.madeOf("command.run")).toEqual([{ command: "cost", token: expect.any(String) }])
    expect(mod.madeOf("session.message")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a stopped command captures echo and stdout before composer.run answers", async () => {
  const finishing = Promise.withResolvers<ModCallResults["composer.run"]>()
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": ({ token }) => {
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("Total cost:            $0.0993"))
      return finishing.promise
    },
  })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("/cost"),
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await waitFor(async () => mod.madeOf("composer.run").length === 1, "the pending command")
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
    expect(session.replies).toEqual([])
    finishing.resolve({})
    await waitFor(async () => session.replies.length === 1, "the early command stdout")

    expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
  } finally {
    finishing.resolve({})
    await session.close()
  }
})

// If this test fails because it is brittle, delete it.
test("a recovered command prefers returned text, then context, then its claimed stdout", async () => {
  for (const [output, expected] of [
    [{ text: "returned text", context: ["returned context"] }, "returned text"],
    [
      { text: " \n", context: ["first context", "second context"] },
      "first context\n\nsecond context",
    ],
    [{ text: "", context: [" "] }, "row stdout"],
  ] as const) {
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => ({ kind: "command" }),
      "composer.run": ({ token }) => {
        session.observe({ kind: "command-complete", token })
        session.observe(commandEcho("usage", ""))
        session.observe(commandOutput("row stdout"))
        return output
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          return true
        },
      },
    })

    expect(await session.runCommand("cost", "", "/cost")).toBe(expected)
    expect(session.runsCommandRow("row-echo-usage")).toBe(true)
  }
})

test("recovery arms the echo deadline only at native completion, after all input guards", async () => {
  jest.useFakeTimers()
  try {
    const terminalCommand = (name: string): void => {
      jest.advanceTimersByTime(20)
      session.observe(commandEcho(name, ""))
      session.observe(commandOutput(`terminal ${name}`))
      expect(session.runsCommandRow(`row-echo-${name}`)).toBe(false)
    }
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => {
        terminalCommand("prepare")
        return {}
      },
      "composer.ready": () => {
        terminalCommand("ready")
        return { ready: true }
      },
      "composer.finish": () => {
        terminalCommand("admission")
        return { kind: "command" }
      },
      "composer.run": ({ token }) => {
        terminalCommand("native-panel")
        session.observe({ kind: "command-complete", token })
        session.observe(commandEcho("usage", ""))
        session.observe(commandOutput("recovered stdout"))
        return {}
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      commandEchoMs: 10,
      commandOutputMs: 10,
      pane: {
        verify: async () => terminalCommand("verify"),
        key: async (_, { ready, current, beforeWrite }) => {
          terminalCommand("inspect")
          if (!(await ready()) || !current()) return false
          terminalCommand("foreground")
          beforeWrite()
          return true
        },
      },
    })

    expect(await session.runCommand("cost", "", "/cost")).toBe("recovered stdout")
    expect(session.runsCommandRow("row-echo-usage")).toBe(true)
  } finally {
    jest.useRealTimers()
  }
})

test("a failed guarded Enter cancels its collector before composer cleanup answers", async () => {
  for (const echoed of [false, true]) {
    const cleaning = Promise.withResolvers<void>()
    const cleaned = Promise.withResolvers<ModCallResults["composer.finish"]>()
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": ({ sent }) => {
        expect(sent).toBe(false)
        cleaning.resolve()
        return cleaned.promise
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          expect(await ready()).toBe(true)
          expect(current()).toBe(true)
          beforeWrite()
          if (echoed) {
            session.observe(commandEcho("usage", ""))
            await Promise.resolve()
          }
          throw new Error("the pane's foreground changed")
        },
      },
    })
    const printed = session.runCommand("cost", "", "/cost")
    const rejected = printed.catch((error: unknown) => error)
    try {
      await cleaning.promise
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("Config dialog dismissed"))
      expect(session.runsCommandRow("row-echo-config")).toBe(false)
    } finally {
      cleaned.resolve({ kind: "refused", reason: "the guard failed" })
      expect(await rejected).toEqual(new Error("the pane's foreground changed"))
    }
  }
})

test("a recovered command that fails at finish cannot claim a later terminal command", async () => {
  for (const failure of ["refused", "wrong-kind", "throw", "unsent", "run"] as const) {
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => {
        if (failure === "throw") throw new Error("finish disconnected")
        if (failure === "run") return { kind: "command" }
        return failure === "wrong-kind"
          ? { kind: "prompt", uuid: "not-a-command" }
          : { kind: "refused", reason: "finish refused" }
      },
      "composer.run": () => {
        throw new Error("the native command failed")
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current() || failure === "unsent") return false
          beforeWrite()
          return true
        },
      },
    })

    await expect(session.runCommand("cost", "", "/cost")).rejects.toThrow()
    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("Config dialog dismissed"))
    expect(session.runsCommandRow("row-echo-config")).toBe(false)
  }
})

test.each(["turn", "deadline"] as const)(
  "composer recovery refuses a changed %s after readiness without claiming a terminal row",
  async (change) => {
    const checking = Promise.withResolvers<void>()
    const resume = Promise.withResolvers<void>()
    let writes = 0
    if (change === "deadline") jest.useFakeTimers()
    const awaitFact: typeof waitSettled = change === "deadline" ? settledInRealTime : waitSettled
    try {
      const mod = fakeMod({
        "command.run": () => ({ stopped: true }),
        "composer.prepare": () => ({}),
        "composer.ready": () => ({ ready: true }),
        "composer.finish": ({ sent }) => {
          expect(sent).toBe(false)
          return { kind: "refused", reason: "cancelled" }
        },
      })
      const session = modSession({
        link: mod.link,
        warn: () => undefined,
        pane: {
          verify: async () => undefined,
          key: async (_, { ready, current, beforeWrite }) => {
            expect(await ready()).toBe(true)
            checking.resolve()
            await resume.promise
            if (!current()) return false
            beforeWrite()
            writes += 1
            return true
          },
        },
      })
      const printed = session.runCommand("cost", "", "/cost")
      const rejected = printed.catch((error: unknown) => error)
      await awaitFact("the recovery key passing readiness", checking.promise)
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("terminal dialog"))
      expect(session.runsCommandRow("row-echo-config")).toBe(false)
      if (change === "turn") session.observe({ kind: "turn-start", turnId: "another-turn" })
      else jest.advanceTimersByTime(3_000)
      resume.resolve()
      expect(await rejected).toBeInstanceOf(Error)
      expect(writes).toBe(0)
      expect(mod.madeOf("composer.ready")).toHaveLength(1)
      expect(mod.madeOf("composer.finish")).toHaveLength(1)
      session.observe(commandEcho("help", ""))
      expect(session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      resume.resolve()
      if (change === "deadline") jest.useRealTimers()
    }
  },
)

test.each([
  ["recovered", "rows-first"],
  ["recovered", "result-first"],
  ["ordinary", "rows-first"],
  ["ordinary", "result-first"],
] as const)(
  "a %s command keeps late native rows with %s without claiming an open panel",
  async (kind, order) => {
    const finishing = Promise.withResolvers<ModCallResults["composer.run"]>()
    const resultRead = Promise.withResolvers<void>()
    const mod = fakeMod({
      "command.run": () => (kind === "recovered" ? { stopped: true } : finishing.promise),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => ({ kind: "command" }),
      "composer.run": () => finishing.promise,
    })
    const session = await harness({
      link: mod.link,
      accept: () => accepted("/cost"),
      commandEchoMs: 10,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          return true
        },
      },
    })
    try {
      expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
      const call = kind === "recovered" ? "composer.run" : "command.run"
      await waitFor(async () => mod.madeOf(call).length === 1, "the pending native command")
      const token = mod.madeOf(call)[0]?.token
      if (token === undefined) throw new Error("the recovered command has no owner")
      jest.useFakeTimers()
      jest.advanceTimersByTime(3_001)
      session.observe({ kind: "command-complete", token: randomUUID() })
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("another command"))
      expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
      expect(session.replies).toEqual([])
      if (order === "result-first") {
        finishing.resolve({
          get text() {
            resultRead.resolve()
            return ""
          },
        })
        await settledInRealTime(
          "the product's read of the held native result's text",
          resultRead.promise,
        )
      }
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("the command's eventual output"))
      expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
      expect(session.replies).toEqual([])
      finishing.resolve({})
      jest.useRealTimers()
      await waitFor(async () => session.replies.length === 1, "the eventual native output")
      expect(session.replies.map(({ body }) => body)).toEqual(["the command's eventual output"])
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("help", ""))
      expect(session.session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      jest.useRealTimers()
      finishing.resolve({})
      await session.close()
    }
  },
)

// If this test fails because it is brittle, delete it.
test("an unanswered admission delivers the normal command failure at three seconds, not a running reply", async () => {
  const server = await startModLink({
    sessionId: "unanswered-admission",
    env: { XDG_RUNTIME_DIR: admissionHome },
  })
  const requested = Promise.withResolvers<void>()
  const replied = Promise.withResolvers<void>()
  let ran = false
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "refused", reason: "cancelled" }),
    "composer.run": () => {
      ran = true
      return {}
    },
  })
  const session = await harness({
    link: {
      connected: () => true,
      request: (call, args, options) => {
        if (call === "composer.finish" && (args as ModCallArguments["composer.finish"]).sent) {
          const pending = server.request(call, args, options)
          requested.resolve()
          return pending
        }
        return mod.link.request(call, args, options)
      },
    },
    accept: () => accepted("/cost"),
    replied: replied.resolve,
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  jest.useFakeTimers()
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    await settledInRealTime("the composer admission at ModLink.request", requested.promise)
    jest.advanceTimersByTime(2_999)
    expect(session.replies).toEqual([])
    jest.advanceTimersByTime(1)
    await settledInRealTime("the admission failure's reply", replied.promise)
    expect(session.replies).toHaveLength(1)
    expect(session.replies[0]?.body?.startsWith("/cost was not run: ")).toBe(true)
    expect(session.replies[0]?.followUp).not.toBe(true)
    expect(ran).toBe(false)
    session.observe(commandEcho("config", ""))
    expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
  } finally {
    jest.useRealTimers()
    await server.close()
    await session.close()
  }
})

test("an admitted command keeps the ten-second waiting reply and the ordinary 24-hour completion budget", async () => {
  const server = await startModLink({
    sessionId: "held-command-completion",
    env: { XDG_RUNTIME_DIR: admissionHome },
  })
  const requested = Promise.withResolvers<string>()
  const waitingReply = Promise.withResolvers<void>()
  const finalReply = Promise.withResolvers<void>()
  let replies = 0
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
  })
  const session = await harness({
    link: {
      connected: () => true,
      request: (call, args, options) => {
        if (call !== "composer.run") return mod.link.request(call, args, options)
        const pending = server.request(call, args, options)
        requested.resolve((args as ModCallArguments["composer.run"]).token)
        return pending
      },
    },
    accept: () => accepted("/cost"),
    replied: () => {
      replies += 1
      if (replies === 1) waitingReply.resolve()
      else finalReply.resolve()
    },
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  jest.useFakeTimers()
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    const token = await settledInRealTime("the completion RPC's request", requested.promise)
    jest.advanceTimersByTime(3_001)
    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("terminal dialog"))
    expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
    expect(session.replies).toEqual([])
    jest.advanceTimersByTime(6_999)
    await settledInRealTime("the ten-second waiting reply", waitingReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([commandStillRunning("/cost")])
    jest.advanceTimersByTime(24 * 60 * 60 * 1_000 - 10_000 - 1)
    expect(session.replies).toHaveLength(1)
    const polled = await fetch(`${MOD_URL_BASE}${MOD_ROUTE_REQUESTS}`, {
      method: "POST",
      unix: server.socketPath,
      headers: { "content-type": "application/json" },
      body: "{}",
    })
    const body = (await polled.json()) as ModRequestsBody
    const request = body.requests.find((request) => request.call === "composer.run")
    if (request === undefined) throw new Error("the admitted completion request expired early")
    session.observe({ kind: "command-complete", token })
    session.observe(commandEcho("usage", ""))
    session.observe(commandOutput("completed native stdout"))
    const result = await fetch(`${MOD_URL_BASE}${MOD_ROUTE_RESULTS}`, {
      method: "POST",
      unix: server.socketPath,
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ results: [{ id: request.id, ok: true, value: {} }] }),
    })
    expect(result.ok).toBe(true)
    await settledInRealTime("the final native-output reply", finalReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([
      commandStillRunning("/cost"),
      "completed native stdout",
    ])
    expect(session.replies[1]?.followUp).toBe(true)
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
  } finally {
    jest.useRealTimers()
    await server.close()
    await session.close()
  }
})

test("a recovering frame confirms its saved write under the attempt owner", async () => {
  const recovering = Promise.withResolvers<void>()
  const answer = Promise.withResolvers<void>()
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const modes: string[] = []
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod().link,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async () => {
          modes.push("recover")
          recovering.resolve()
          await answer.promise
          return { ...accepted("saved write"), write_receipt: "pending" }
        },
        confirmMessageDeliveryWritten: async () => {
          modes.push("written")
        },
      }) as unknown as DispatchClient,
  })
  const key = `${MESSAGE}#1`
  await session.state.handle(key)
  await expect(
    session.state.settleNativeWrite(key, async () => {
      throw new Error("lost receipt")
    }),
  ).rejects.toThrow("lost receipt")
  const settleNativeWrite = session.state.settleNativeWrite
  session.state.settleNativeWrite = (attempt, confirm) => {
    modes.push("settling")
    return settleNativeWrite(attempt, confirm)
  }
  const preparing = session.nativeRouter.prepare(
    frame(personSends("saved write")),
    () => undefined,
    () => undefined,
  )
  await recovering.promise
  const holding = actOnAttempt(key, async () => {
    entered.resolve()
    await release.promise
  })
  answer.resolve()
  try {
    await entered.promise
    await settled()
    expect(modes).toEqual(["recover"])
  } finally {
    release.resolve()
    await holding
    await (await preparing)?.handoff()
  }
  expect(modes).toEqual(["recover", "settling", "written"])
})

for (const evidence of [
  "fresh",
  "reserved",
  "written",
  "confirmed",
  "withdrawn",
  "command",
  "legacy-held",
] as const) {
  test(`a malformed frame reads ${evidence} evidence under the attempt owner before refusing`, async () => {
    const session = await harness({
      directory: receiptDirectories(),
      link: fakeMod({ "session.message": () => ({ as: "prompt" }) }).link,
      accept: () => accepted("held prompt"),
    })
    const key = `${MESSAGE}#1`
    if (evidence === "legacy-held") {
      await session.router.route(frame(personSends("held prompt")))
      expect(session.state.canRecover(key)).toBe(false)
    } else if (evidence !== "fresh") {
      await session.state.handle(key)
      if (evidence === "written") {
        await expect(
          session.state.settleNativeWrite(key, async () => {
            throw new Error("lost receipt")
          }),
        ).rejects.toThrow("lost receipt")
      }
      if (evidence === "confirmed") await session.state.confirmReceipt(key)
      if (evidence === "withdrawn") await session.state.withdraw(key, "")
      if (evidence === "command") await session.state.queueCommand(key)
    }
    const release = Promise.withResolvers<void>()
    const holding = actOnAttempt(key, () => release.promise)
    const errors: unknown[] = []
    const channel = createChannelDelivery({
      identity: new SessionIdentity(SESSION, session.directory),
      notifier: {
        notification: async () => {
          throw new Error("not a card")
        },
      },
      reply: async (_delivery, result) => {
        errors.push(result)
        return undefined
      },
      routing: () => ({ router: session.nativeRouter, state: session.state }),
      stderr: () => undefined,
    })
    const envelope = JSON.parse(personSends("malformed"))
    envelope.payload = JSON.stringify({
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: null,
        payload: { id: MESSAGE, body: "malformed" },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "steer" },
    })
    const rejected = channel.enqueue(
      { subject: DIRECT, raw: JSON.stringify(envelope) },
      openDelivery,
    )
    try {
      await settled()
      expect(errors).toEqual([])
    } finally {
      release.resolve()
      await holding
      expect(await rejected).toBe(false)
    }
    expect(errors).toEqual(
      evidence === "fresh" ? [{ error: "Invalid Dispatch targeted delivery frame" }] : [],
    )
  })
}

test("queue-full admission recovers a saved write whose handled marker was pruned", async () => {
  const key = `${MESSAGE}#1`
  const directory = receiptDirectories()
  const state = userTurnState(userTurnStateFile(directory, SESSION), {
    handled: [],
    commands: [],
    rows: [],
    receipt_states: [[key, "written"]],
  })
  const modes: string[] = []
  const errors: unknown[] = []
  const router = createUserTurnRouter({
    state,
    sessionId: () => SESSION,
    taken: async () => undefined,
    session: modSession({ link: fakeMod().link, warn: () => undefined }),
    dispatch: async () =>
      withHandoffRoutes({
        recoverMessageDelivery: async () => {
          modes.push("recover")
          return { ...accepted("saved write"), write_receipt: "pending" }
        },
        confirmMessageDeliveryWritten: async () => {
          modes.push("written")
        },
      } as unknown as DispatchClient),
    reply: async (_delivery, result) => {
      errors.push(result)
      return undefined
    },
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    warn: () => undefined,
  })
  const channel = createChannelDelivery({
    identity: new SessionIdentity(SESSION, directory),
    notifier: {
      notification: async () => {
        throw new Error("not a card")
      },
    },
    reply: async (_delivery, result) => {
      errors.push(result)
      return undefined
    },
    routing: () => ({ router, state }),
    unreadPersonMessages: async () => Array.from({ length: 100 }, (_, i) => `other-${i}`),
    stderr: () => undefined,
  })
  expect(
    await channel.enqueue({ subject: DIRECT, raw: personSends("saved write") }, openDelivery),
  ).toBe(true)
  expect(errors).toEqual([])
  expect(modes).toEqual(["recover", "written"])
})

test("queue-full admission waits for the owner and reads the reservation an earlier action leaves", async () => {
  const release = Promise.withResolvers<void>()
  const session = await harness({
    directory: receiptDirectories(),
    link: fakeMod({ "session.message": () => ({ as: "prompt" }) }).link,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async () => ({ ...accepted("one Send"), write_receipt: "pending" }),
      }) as unknown as DispatchClient,
  })
  const key = `${MESSAGE}#1`
  const holding = actOnAttempt(key, async () => {
    await release.promise
    await session.state.handle(key)
  })
  const errors: unknown[] = []
  const channel = createChannelDelivery({
    identity: new SessionIdentity(SESSION, session.directory),
    notifier: {
      notification: async () => {
        throw new Error("not a card")
      },
    },
    reply: async (_delivery, result) => {
      errors.push(result)
      return undefined
    },
    routing: () => ({ router: session.nativeRouter, state: session.state }),
    unreadPersonMessages: async () => Array.from({ length: 100 }, (_, i) => `other-${i}`),
    stderr: () => undefined,
  })
  const delivery = channel.enqueue({ subject: DIRECT, raw: personSends("one Send") }, openDelivery)
  try {
    await settled()
    expect(errors).toEqual([])
  } finally {
    release.resolve()
    await holding
    await delivery
  }
  expect(errors).toEqual([])
})

for (const [body, mode] of [
  ["plain Send", "steer"],
  ["!plain bang input", "aside"],
] as const) {
  test(`${mode} becomes take evidence only at the actual Claude terminal row`, async () => {
    const session = await harness({
      link: fakeMod({ "session.message": () => ({ as: "prompt" }) }).link,
      accept: () => accepted(body),
      recordTakes: true,
    })
    try {
      await session.router.route(frame(personSends(body, { mode })))
      await session.state.idle()
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
      expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
      session.observe({
        kind: "append",
        uuid: `actual-${mode}`,
        door: "prompt",
        origin: { kind: "user" },
        message: { type: "user", content: [{ type: "text", text: body }] },
      })
      await session.state.idle()
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([
        { row: `actual-${mode}`, message_id: MESSAGE },
      ])
      await until("the actual terminal row's marker", async () =>
        (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
      )
    } finally {
      await session.close()
    }
  })
}

test("a pane take is recorded after the bridge took the step, under the original recipient", async () => {
  const reached = Promise.withResolvers<void>()
  const bridge = Promise.withResolvers<"taken">()
  let recipient = SESSION
  const session = await harness({
    link: fakeMod({}).link,
    recordTakes: true,
    sessionId: () => recipient,
    accept: () => accepted("pane take"),
    inbox: async () => {
      reached.resolve()
      return bridge.promise
    },
  })
  try {
    const delivery = session.router.route(frame(personSends("pane take")))
    await reached.promise
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
    recipient = "new-session"
    bridge.resolve("taken")
    await delivery
    await until("the pane take marker", async () =>
      (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
    )
    expect(await recordedTakes(session.directory, recipient)).toEqual(new Set())
  } finally {
    bridge.resolve("taken")
    await session.close()
  }
})

for (const result of ["withdrawn", "failed"] as const) {
  test(`a ${result} pane delivery leaves no take`, async () => {
    const session = await harness({
      link: fakeMod({}).link,
      recordTakes: true,
      accept: () => accepted("never taken"),
      inbox: async () => {
        if (result === "failed") throw new Error("bridge disconnected")
        return { outcome: "withdrawn", reason: "Stop withdrew it" }
      },
    })
    try {
      const delivery = session.router.route(frame(personSends("never taken")))
      if (result === "failed") await expect(delivery).rejects.toThrow("bridge disconnected")
      else expect(await delivery).toBe("withdrawn")
      expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
    } finally {
      await session.close()
    }
  })
}

for (const landed of [false, true]) {
  test(`a BTW take follows its posted side answer${landed ? ", including a known-landed write" : ""}`, async () => {
    const posting = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const session = await harness({
      link: fakeMod({
        "model.fork": () => ({ isAnswered: true as const, text: "the side answer" }),
      }).link,
      recordTakes: true,
      repliesLand: landed,
      beforeReply: async () => {
        posting.resolve()
        await release.promise
      },
    })
    try {
      await session.router.route(frame(personSends("side question", { mode: "btw" })))
      await posting.promise
      expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
      release.resolve()
      await until("the posted BTW take", async () =>
        (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
      )
      expect(session.replies).toHaveLength(1)
    } finally {
      release.resolve()
      await session.close()
    }
  })
}

test("a failed side question's posted error is not a take", async () => {
  const session = await harness({
    link: fakeMod({
      "model.fork": () => {
        throw new Error("side question failed")
      },
    }).link,
    recordTakes: true,
  })
  try {
    await session.router.route(frame(personSends("side question", { mode: "btw" })))
    await until("the side question's error", () => session.replies.length === 1)
    expect(session.replies[0]?.error).toContain("side question failed")
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
  } finally {
    await session.close()
  }
})

test("a command still-running notice is not a take; only the posted final reply records it", async () => {
  const running = Promise.withResolvers<void>()
  const postingFinal = Promise.withResolvers<void>()
  const finalReply = Promise.withResolvers<void>()
  let posts = 0
  const session = await harness({
    link: fakeMod({
      "command.run": async () => {
        await running.promise
        return { text: "final output" }
      },
    }).link,
    accept: () => accepted("/clear"),
    commandWaitingMs: 1,
    recordTakes: true,
    beforeReply: async () => {
      if (++posts !== 2) return
      postingFinal.resolve()
      await finalReply.promise
    },
  })
  try {
    await session.router.route(frame(personSends("/clear")))
    await until("the still-running notice", () => session.replies.length === 1)
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
    running.resolve()
    await postingFinal.promise
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
    finalReply.resolve()
    await until("the final command take", async () =>
      (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
    )
  } finally {
    running.resolve()
    finalReply.resolve()
    await session.close()
  }
})

for (const posted of ["success", "landed", "failed"] as const) {
  test(`a command with no final acknowledgment gets a local take only if its final reply was posted (${posted})`, async () => {
    const failure = new Error("the final reply was not posted")
    const session = await harness({
      link: fakeMod({
        "command.run": () => {
          throw new ModRequestUnansweredError("command acknowledgment lost")
        },
      }).link,
      accept: () => accepted("/clear"),
      recordTakes: true,
      repliesLand: posted === "landed",
      ...(posted === "failed" ? { repliesFail: failure } : {}),
    })
    try {
      await session.router.route(frame(personSends("/clear")))
      if (posted === "failed") {
        await until("the failed final post", () => session.warnings.length === 1)
        expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
      } else {
        await until("the posted final reply's take", async () =>
          (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
        )
      }
      expect(session.replies[0]).not.toHaveProperty("command_outcome")
      expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
    } finally {
      await session.close()
    }
  })
}

test("a restart's recovery records the take of Codex's refusal and of an interrupted command's answer, and none of a not-sent command's", async () => {
  const directory = receiptDirectories()
  const codexSession = "ses_codex"
  const interrupted = "55555555-5555-4555-8555-555555555555"
  const notSent = "77777777-7777-4777-8777-777777777777"
  const codexFile = userTurnStateFile(directory, codexSession)
  const codexDied = userTurnState(codexFile, await readUserTurnState(codexFile))
  await codexDied.handle(`${MESSAGE}#1`)
  await codexDied.queueCommand(`${MESSAGE}#1`)
  const claudeFile = userTurnStateFile(directory, SESSION)
  const claudeDied = userTurnState(claudeFile, await readUserTurnState(claudeFile))
  for (const id of [interrupted, notSent]) {
    await claudeDied.handle(`${id}#1`)
    await claudeDied.queueCommand(`${id}#1`)
  }
  await claudeDied.startCommand(
    `${interrupted}#1`,
    () => true,
    () => undefined,
  )
  const posted: { readonly id: string; readonly reply: Readonly<Record<string, unknown>> }[] = []
  const dispatch = async () =>
    ({
      deliveryReply: async (
        _resource: string,
        id: string,
        reply: Readonly<Record<string, unknown>>,
      ) => {
        posted.push({ id, reply })
      },
      recoverMessageDelivery: async () => {
        throw new Error("an answered command's attempt is recovered no more")
      },
    }) as unknown as DispatchClient
  const warnings: string[] = []
  const codex = createCodexUserTurnRouter({
    taken: async (take) => {
      await recordTakenMessage(directory, take).catch((error) => warnings.push(String(error)))
    },
    sessionId: () => codexSession,
    state: userTurnState(codexFile, await readUserTurnState(codexFile)),
    nativeAdmission: { ready: () => true, held: () => false },
    dispatch,
    reply: async () => {
      throw new Error("the recovery of command replies posts through the session's Dispatch")
    },
    deliver: async () => {
      throw new Error("a / Send was queued as a turn")
    },
    expect: () => {
      throw new Error("a / Send expects no native row")
    },
    ask: async () => {
      throw new Error("a / Send has no side question")
    },
    warn: (text) => {
      warnings.push(text)
    },
  })
  await codex.recover()
  const claude = await harness({ directory, link: fakeMod({}).link, dispatch, recordTakes: true })
  await claude.recover()
  expect(posted).toEqual([
    {
      id: MESSAGE,
      reply: { actor: { kind: "session", id: codexSession }, attempt: 1, ...codexCommandRefusal() },
    },
    {
      id: interrupted,
      reply: {
        actor: { kind: "session", id: SESSION },
        attempt: 1,
        body: INTERRUPTED_COMMAND_REPLY,
      },
    },
    {
      id: notSent,
      reply: {
        actor: { kind: "session", id: SESSION },
        attempt: 1,
        body: MOVED_COMMAND_REFUSAL,
        command_outcome: "not_sent",
      },
    },
  ])
  await until("the take marker of Codex's refusal", async () =>
    (await recordedTakes(directory, codexSession)).has(MESSAGE),
  )
  await until("the take marker of the interrupted command's answer", async () =>
    (await recordedTakes(directory, SESSION)).has(interrupted),
  )
  expect(await recordedTakes(directory, codexSession)).toEqual(new Set([MESSAGE]))
  expect(await recordedTakes(directory, SESSION)).toEqual(new Set([interrupted]))
  expect(warnings).toEqual([])
  expect(claude.warnings).toEqual([])
})

for (const kind of ["Codex's refusal", "the interrupted answer"] as const) {
  test(`a restart's recovered command reply records no take while its post fails, and one once it landed (${kind})`, async () => {
    const directory = receiptDirectories()
    const file = userTurnStateFile(directory, SESSION)
    const died = userTurnState(file, await readUserTurnState(file))
    await died.handle(`${MESSAGE}#1`)
    await died.queueCommand(`${MESSAGE}#1`)
    if (kind === "the interrupted answer") {
      await died.startCommand(
        `${MESSAGE}#1`,
        () => true,
        () => undefined,
      )
    }
    const posts: string[] = []
    const takes: TakenMessage[] = []
    const warnings: string[] = []
    let failure: Error = new Error("Dispatch refused the reply")
    const options = {
      state: userTurnState(file, await readUserTurnState(file)),
      dispatch: async () =>
        ({
          deliveryReply: async (_resource: string, id: string) => {
            posts.push(id)
            throw failure
          },
        }) as unknown as DispatchClient,
      taken: async (take: TakenMessage) => {
        takes.push(take)
      },
      warn: (text: string) => {
        warnings.push(text)
      },
      log: () => undefined,
    }
    const refusal = kind === "Codex's refusal" ? codexCommandRefusal() : undefined
    await recoverCommandReplies(options, refusal, SESSION)
    expect(posts).toEqual([MESSAGE])
    expect(warnings).toHaveLength(1)
    expect(takes).toEqual([])
    failure = REPLY_LANDED
    await recoverCommandReplies(options, refusal, SESSION)
    expect(posts).toEqual([MESSAGE, MESSAGE])
    expect(takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  })
}

const UNRESERVED = "66666666-6666-4666-8666-666666666666"
const OTHER_SEND = "77777777-7777-4777-8777-777777777777"
const HANDOFF_HELD = "waits for its handoff record"
const HANDOFF_TAKEN = "took the handoff record"
const HANDOFF_FALLBACK = "has no route for a Send's handoff record"
const HANDOFF_REFUSED = "refused the handoff record"

function noHandoffRoute(): DispatchServiceError {
  return new DispatchServiceError(
    "NO_ROUTE",
    404,
    `no route for POST /api/v1/messages/${MESSAGE}/deliveries/1/handoff`,
    { hint: "GET /api/v2 lists every route" },
  )
}

type HandoffAnswer = Error | "as it stands" | undefined

async function handoffSession(directory: string, clock: { at: number }) {
  const stateFile = userTurnStateFile(directory, SESSION)
  const state = userTurnState(
    stateFile,
    await readUserTurnState(stateFile),
    () => clock.at,
    new Set(),
    undefined,
    { receiptBridge: true },
  )
  let answer: (messageId: string) => HandoffAnswer = () => undefined
  let pending: readonly string[] = []
  const asked: string[] = []
  const recorded: string[] = []
  const acceptOptions: unknown[] = []
  const replies: unknown[] = []
  const warnings: string[] = []
  const waits: number[] = []
  const retries: (() => void)[] = []
  let host: InboxReceiptsHost | undefined
  const asks = new Map<string, { readonly asked: Promise<"refused" | undefined>; ended: boolean }>()
  const stored = (id: string) => ({
    message_id: id,
    body: "ship it",
    delivery: "steer",
    write_receipt: "pending",
  })
  const noLine = async (): Promise<never> => {
    throw new Error("this session writes no line to the bridge")
  }
  const router = createUserTurnRouter({
    taken: async () => undefined,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (
          id: string,
          _attempt: number,
          _input: unknown,
          options?: unknown,
        ) => {
          acceptOptions.push(options)
          return pending.includes(id) ? { ...stored(id), handoff: "pending" } : stored(id)
        },
        recoverMessageDelivery: async (id: string) => stored(id),
        recordMessageDeliveryHandoff: async (id: string) => {
          asked.push(id)
          const answered = answer(id)
          if (answered instanceof Error) throw answered
          recorded.push(id)
          return answered === "as it stands"
            ? { ...stored(id), write_receipt: "written", answered: true }
            : { ...stored(id), handoff: "recorded" }
        },
      }) as unknown as DispatchClient,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async (target, result) => {
      replies.push({ target, result })
      return undefined
    },
    session: modSession({ link: fakeMod().link, warn: () => undefined }),
    sessionId: () => SESSION,
    state,
    warn: (text) => {
      warnings.push(text)
    },
    retryAfter: (retry, ms) => {
      waits.push(ms)
      retries.push(retry)
    },
    inbox: {
      rows: "attempt",
      notification: noLine,
      receipts: {
        bind: (bound) => {
          host = bound
        },
        rowSeen: noLine,
        heldThrough: () => false,
      },
    },
  })
  return {
    state,
    router,
    asked,
    recorded,
    acceptOptions,
    replies,
    warnings,
    waits,
    answer: (next: (messageId: string) => HandoffAnswer) => {
      answer = next
    },
    holdPending: (messageIds: readonly string[]) => {
      pending = messageIds
    },
    accept: async (messageId: string): Promise<void> => {
      await router.prepare(
        frame(personSends("ship it", { messageId, eventId: `evt-${messageId}` })),
        () => undefined,
        () => undefined,
      )
    },
    handedOver: async (messageId: string): Promise<"refused" | "wait" | undefined> => {
      if (host === undefined) throw new Error("the router bound no receipts host")
      let ask = asks.get(messageId)
      if (ask === undefined) {
        const asked = host.handedOver([messageId, inboxAttemptUUID({ messageId, attempt: 1 })])
        const started = { asked, ended: false }
        const end = (): void => {
          started.ended = true
        }
        void asked.then(end, end)
        ask = started
        asks.set(messageId, ask)
      } else {
        for (const retry of retries.splice(0)) retry()
      }
      const current = ask
      const before = retries.length
      await until(
        "the ask's answer or its next try",
        () => current.ended || retries.length > before,
      )
      if (!current.ended) return "wait"
      asks.delete(messageId)
      return await current.asked
    },
    tryAgain: async (): Promise<void> => {
      if (retries.length === 0) throw new Error("no late try of a handoff record waits")
      const asking = asked.length
      for (const retry of retries.splice(0)) retry()
      await until("the record asked again", () => asked.length > asking)
      await settled()
    },
  }
}

test("an accept that reserved a write receipt right after Dispatch's router answered a handoff record 404 NO_ROUTE owes its record, which is asked for before the bridge hands the Send over", async () => {
  const session = await handoffSession(turnDirectory(), { at: Date.now() })
  session.answer(noHandoffRoute)
  expect(await session.handedOver(UNRESERVED)).toBeUndefined()
  expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toHaveLength(1)
  session.answer(() => undefined)
  await session.accept(MESSAGE)
  expect(session.acceptOptions).toHaveLength(1)
  expect(session.acceptOptions[0]).not.toMatchObject({ handoff: "required" })
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  expect(session.asked).toEqual([UNRESERVED, MESSAGE])
  expect(session.recorded).toEqual([MESSAGE])
  await session.router.idle()
})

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
  test(`a handoff record Dispatch refuses with its own ${refusal} gives the Send up once, unhanded and with no reply, and stderr names the cause`, async () => {
    const session = await handoffSession(turnDirectory(), { at: Date.now() })
    await session.accept(MESSAGE)
    session.answer(error)
    expect(await session.handedOver(MESSAGE)).toBe("refused")
    expect(session.asked).toEqual([MESSAGE])
    expect(session.waits).toEqual([])
    expect(session.state.canRecover(`${MESSAGE}#1`)).toBe(false)
    expect(session.replies).toEqual([])
    const said = session.warnings.filter((line) => line.includes(HANDOFF_REFUSED))
    expect(said).toHaveLength(1)
    expect(said[0]).toContain(MESSAGE)
    expect(said[0]).toContain(error().message)
    await session.router.idle()
  })
}

test("Dispatch's 200 to the handoff record of a Send held for it, of an attempt it holds settled, hands the Send over", async () => {
  const session = await handoffSession(turnDirectory(), { at: Date.now() })
  await session.accept(MESSAGE)
  session.answer(() => new TypeError("fetch failed"))
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  session.answer(() => "as it stands")
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  expect(session.asked).toEqual([MESSAGE, MESSAGE])
  expect(session.warnings.filter((line) => line.includes(HANDOFF_TAKEN))).toHaveLength(1)
  await session.router.idle()
})

test("Dispatch's 200 to the late handoff record of a Send handed over at the route's bound, of an attempt it holds settled, ends the late tries", async () => {
  const clock = { at: Date.now() }
  const session = await handoffSession(turnDirectory(), clock)
  await session.accept(MESSAGE)
  session.answer(noHandoffRoute)
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at += HANDOFF_ROUTE_RECHECK_MS
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  expect(session.waits).toEqual([1_000, 2_000])
  session.answer(() => "as it stands")
  await session.tryAgain()
  expect(session.recorded).toEqual([MESSAGE])
  expect(session.waits).toEqual([1_000, 2_000])
  expect(session.warnings.filter((line) => line.includes(HANDOFF_TAKEN))).toHaveLength(1)
  await session.router.idle()
})

const WAITING_HANDOFF_ANSWERS = [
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
  [
    "a 404 a gateway wrote",
    () =>
      new DispatchGatewayError(
        404,
        `POST https://dispatch.test/api/v1/messages/${MESSAGE}/deliveries/1/handoff answered 404 Not Found with <html>404</html>, which looks like a proxy or gateway page rather than Dispatch's own answer`,
        "asking again can reach Dispatch",
      ),
  ],
  [
    "a 403 a gateway wrote",
    () =>
      new DispatchGatewayError(
        403,
        `POST https://dispatch.test/api/v1/messages/${MESSAGE}/deliveries/1/handoff answered 403 Forbidden with <html>403</html>, which looks like a proxy or gateway page rather than Dispatch's own answer`,
        "asking again can reach Dispatch",
      ),
  ],
] as const

for (const [answer, error] of WAITING_HANDOFF_ANSWERS) {
  test(`a handoff record answered with ${answer} holds its Send past the route's bound, and hands it over once when Dispatch takes it, with no give-up`, async () => {
    const clock = { at: Date.now() }
    const session = await handoffSession(turnDirectory(), clock)
    await session.accept(MESSAGE)
    session.answer(error)
    expect(await session.handedOver(MESSAGE)).toBe("wait")
    clock.at += HANDOFF_ROUTE_RECHECK_MS
    expect(await session.handedOver(MESSAGE)).toBe("wait")
    expect(await session.handedOver(MESSAGE)).toBe("wait")
    const held = session.warnings.filter((line) => line.includes(HANDOFF_HELD))
    expect(held).toHaveLength(1)
    expect(held[0]).toContain(MESSAGE)
    session.answer(() => undefined)
    expect(await session.handedOver(MESSAGE)).toBeUndefined()
    expect(session.recorded).toEqual([MESSAGE])
    expect(session.state.canRecover(`${MESSAGE}#1`)).toBe(true)
    expect(session.replies).toEqual([])
    expect(session.waits).toEqual([1_000, 2_000, 4_000])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_TAKEN))).toHaveLength(1)
    expect(
      session.warnings.filter(
        (line) => line.includes(HANDOFF_FALLBACK) || line.includes(HANDOFF_REFUSED),
      ),
    ).toEqual([])
    await session.router.idle()
  })
}

test("a handoff record that waits is asked again after 1 s, each wait doubling up to 30 s", async () => {
  const session = await handoffSession(turnDirectory(), { at: Date.now() })
  await session.accept(MESSAGE)
  session.answer(() => new DispatchServiceError("INTERNAL", 500, "internal server error"))
  for (let tries = 1; tries <= 7; tries += 1) {
    expect(await session.handedOver(MESSAGE)).toBe("wait")
  }
  session.answer(() => undefined)
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  expect(session.asked).toHaveLength(8)
  expect(session.waits).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000])
  await session.router.idle()
})

test("a Send first held for its handoff record six minutes into a run of 404 NO_ROUTE answers is handed over at that run's ten-minute mark, and its record taken late", async () => {
  const clock = { at: Date.now() }
  const start = clock.at
  const session = await handoffSession(turnDirectory(), clock)
  session.answer(noHandoffRoute)
  expect(await session.handedOver(UNRESERVED)).toBeUndefined()
  clock.at = start + 6 * 60_000
  await session.accept(MESSAGE)
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = start + HANDOFF_ROUTE_RECHECK_MS - 1
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = start + HANDOFF_ROUTE_RECHECK_MS
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  const fallback = session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))
  expect(fallback).toHaveLength(2)
  expect(fallback[1]).toContain(MESSAGE)
  session.answer(() => undefined)
  await session.tryAgain()
  expect(session.recorded).toEqual([MESSAGE])
  expect(
    session.warnings.filter((line) => line.includes(HANDOFF_TAKEN) && line.includes(MESSAGE)),
  ).toHaveLength(1)
  await session.router.idle()
})

test("after a plugin restart the route's bound counts from the new process's first 404 NO_ROUTE, and its held Send goes ten minutes after that", async () => {
  const directory = turnDirectory()
  const clock = { at: Date.now() }
  const start = clock.at
  const first = await handoffSession(directory, clock)
  await first.accept(MESSAGE)
  first.answer(noHandoffRoute)
  expect(await first.handedOver(MESSAGE)).toBe("wait")
  await first.router.idle()
  const restart = start + 9 * 60_000
  clock.at = restart
  const second = await handoffSession(directory, clock)
  second.answer(noHandoffRoute)
  expect(await second.handedOver(MESSAGE)).toBe("wait")
  clock.at = start + HANDOFF_ROUTE_RECHECK_MS
  expect(await second.handedOver(MESSAGE)).toBe("wait")
  clock.at = restart + HANDOFF_ROUTE_RECHECK_MS - 1
  expect(await second.handedOver(MESSAGE)).toBe("wait")
  clock.at = restart + HANDOFF_ROUTE_RECHECK_MS
  expect(await second.handedOver(MESSAGE)).toBeUndefined()
  second.answer(() => undefined)
  await second.tryAgain()
  expect(second.recorded).toEqual([MESSAGE])
  await second.router.idle()
})

test("a handoff record Dispatch takes between two runs of 404 NO_ROUTE answers starts the route's bound again at the second run's first answer", async () => {
  const clock = { at: Date.now() }
  const start = clock.at
  const session = await handoffSession(turnDirectory(), clock)
  session.answer(noHandoffRoute)
  expect(await session.handedOver(UNRESERVED)).toBeUndefined()
  clock.at = start + 5 * 60_000
  await session.accept(OTHER_SEND)
  session.answer(() => undefined)
  expect(await session.handedOver(OTHER_SEND)).toBeUndefined()
  expect(session.recorded).toEqual([OTHER_SEND])
  const second = start + 7 * 60_000
  clock.at = second
  await session.accept(MESSAGE)
  session.answer(noHandoffRoute)
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = start + HANDOFF_ROUTE_RECHECK_MS
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = second + HANDOFF_ROUTE_RECHECK_MS - 1
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = second + HANDOFF_ROUTE_RECHECK_MS
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  await session.router.idle()
})

test("an accept Dispatch answers with its handoff pending between two runs of 404 NO_ROUTE answers starts the route's bound again at the second run's first answer", async () => {
  const clock = { at: Date.now() }
  const start = clock.at
  const session = await handoffSession(turnDirectory(), clock)
  session.answer(noHandoffRoute)
  expect(await session.handedOver(UNRESERVED)).toBeUndefined()
  clock.at = start + 11 * 60_000
  session.holdPending([OTHER_SEND])
  await session.accept(OTHER_SEND)
  expect(session.acceptOptions.at(-1)).toMatchObject({ handoff: "required" })
  const second = start + 12 * 60_000
  clock.at = second
  await session.accept(MESSAGE)
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = second + HANDOFF_ROUTE_RECHECK_MS - 1
  expect(await session.handedOver(MESSAGE)).toBe("wait")
  clock.at = second + HANDOFF_ROUTE_RECHECK_MS
  expect(await session.handedOver(MESSAGE)).toBeUndefined()
  await session.router.idle()
})
