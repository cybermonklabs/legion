import { afterAll, beforeAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { readFileSync } from "node:fs"
import { rm } from "node:fs/promises"
import { join } from "node:path"
import { setImmediate as turn } from "node:timers/promises"
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts"
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  type RenderInboundResult,
  renderInbound,
} from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  stillRunningText,
} from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { clockDelay, type NativeClock } from "@legion/envoy-client/native/clock"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/pi-shared/accept-user-turn"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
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
import type { ChannelNotifier } from "../src/envoy-channel-server"
import { ModRequestNotSentError, ModRequestUnansweredError, startModLink } from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import {
  commandPrintedNothing,
  commandStillRunning,
  takeWithdrawn,
} from "../src/recorded-user-turns"
import type { TmuxPaneInput } from "../src/session-title"
import { recordTakenMessage } from "../src/taken-messages"
import {
  acceptLanded,
  type ClaudeUserTurnRouter,
  createUserTurnRouter,
  modelNotSet,
  modelPicked,
  thinkingPicked,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import {
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { settled, waitFor } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { modSocketScratch } from "./mod-socket-scratch"
import { NO_TRANSCRIPT } from "./no-transcript"
import { recordedTakes } from "./recorded-takes"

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
const REPLY_URL = `https://dispatch.test/api/v1/messages/${MESSAGE}/reply`
const REPLY_LANDED = new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", REPLY_URL)
const PICTURE = `dispatch://agent/${SESSION}/artifact/blue-png@v1`
const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2])

function personSends(
  body: string,
  overrides: {
    readonly mode?: "aside" | "steer" | "btw"
    readonly attempt?: number
    readonly eventId?: string
    readonly id?: string
  } = {},
): string {
  const id = overrides.id ?? MESSAGE
  return JSON.stringify({
    event_id: overrides.eventId ?? "evt-send",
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
  readonly router: Pick<ClaudeUserTurnRouter, "answersPosted" | "prepare" | "idle"> & {
    route(rendered: RenderInboundResult): Promise<boolean | "withdrawn" | "refused" | "waits">
  }
  readonly close: () => Promise<void>
  readonly session: ModSession
  readonly state: UserTurnState
  readonly stateFile: string
  readonly directory: string
  readonly replies: ({ readonly delivery: DispatchDelivery } & DeliveryReplyArgs)[]
  readonly replySessions: (string | undefined)[]
  readonly order: string[]
  readonly accepts: { readonly id: string; readonly attempt: number }[]
  readonly takes: { readonly id: string; readonly attempt: number }[]
  readonly dispatchBounds: number[]
  readonly observe: (event: ModEvent) => void
  readonly warnings: string[]
}

async function harness(input: {
  readonly link: FakeModLink
  readonly sessionId?: () => string
  readonly pane?: TmuxPaneInput
  readonly accept?: (id: string, attempt: number) => unknown
  readonly inbox?: UserTurnRouterOptions["inbox"]
  readonly clock?: NativeClock
  readonly commandWaitingMs?: number
  readonly commandOutputMs?: number
  readonly commandEchoMs?: number
  readonly directory?: string
  readonly repliesLand?: boolean
  readonly repliesFail?: Error
  readonly replied?: () => void
  readonly beforeReply?: () => Promise<void>
  readonly recordTakes?: boolean
  readonly taken?: UserTurnRouterOptions["taken"]
  readonly servesPicture?: boolean
  readonly holdsRow?: (sessionId: string, rows: readonly string[]) => Promise<boolean>
  readonly rowOnDisk?: (sessionId: string, rows: readonly string[]) => Promise<void>
}): Promise<Harness> {
  const directory = input.directory ?? turnDirectory()
  const stateFile = userTurnStateFile(directory, SESSION)
  const state = userTurnState(stateFile, await readUserTurnState(stateFile))
  const replies: Harness["replies"] = []
  const replySessions: Harness["replySessions"] = []
  const order: string[] = []
  const accepts: { id: string; attempt: number }[] = []
  const takes: { id: string; attempt: number }[] = []
  const dispatchBounds: number[] = []
  const warnings: string[] = []
  const session = modSession({
    ...(input.clock === undefined ? {} : { clock: input.clock }),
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
      return {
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
    },
    effortPicked: (effort) => order.push(`picked:${effort}`),
    refreshSettings: () => order.push("refresh"),
    reply: async (delivery, result, acceptingSessionId) => {
      await input.beforeReply?.()
      order.push(`reply:${result.body ?? result.error ?? ""}`)
      replies.push({ delivery, ...result })
      replySessions.push(acceptingSessionId)
      input.replied?.()
      if (input.repliesLand === true) {
        throw REPLY_LANDED
      }
      if (input.repliesFail !== undefined) {
        throw input.repliesFail
      }
    },
    session,
    sessionId: input.sessionId ?? (() => SESSION),
    state,
    warn: (text) => {
      warnings.push(text)
    },
    ...(input.clock === undefined ? {} : { clock: input.clock }),
    ...(input.commandWaitingMs === undefined ? {} : { commandWaitingMs: input.commandWaitingMs }),
    ...(input.inbox === undefined ? {} : { inbox: input.inbox }),
    holdsRow: input.holdsRow ?? NO_TRANSCRIPT.holdsRow,
    rowOnDisk: input.rowOnDisk ?? NO_TRANSCRIPT.rowOnDisk,
  })
  return {
    accepts,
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
      answersPosted: router.answersPosted,
      idle: router.idle,
      prepare: router.prepare,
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

// If this test fails because it is brittle, delete it.
test("an accept that answers 404, throws, or times out leaves the card and puts nothing in the session", async () => {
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
      const took = await session.router.route(frame(personSends("ship it")))

      expect(took).toBe(false)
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
      throw new Error("404 the attempt is not the message's latest")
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
      "session.message": () => ({ as: "prompt", deny: "a UserPromptSubmit hook blocked it" }),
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
      const write = await session.router.prepare(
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
    const write = await session.router.prepare(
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

for (const [what, refusal] of [
  ["Dispatch refused", new DispatchServiceError("ATTEMPT_SETTLED", 409, "attempt 1 is settled")],
  [
    "a broker outage stopped",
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
      expect(session.warnings[0]).toContain(messageFor(refusal))

      await session.router.route(frame(personSends("what blocks it?", { mode: "btw" })))
      await waitFor(async () => session.warnings.length === 2, "the BTW answer's line")
      expect(session.order.slice(-2)).toEqual([
        "reply:It is the migration guard.",
        `reply:${messageFor(refusal)}`,
      ])
      expect(session.warnings[1]).toStartWith(`a BTW answer to message ${MESSAGE} was not posted`)
      expect(session.warnings[1]).toContain(messageFor(refusal))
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

// If this test fails because it is brittle, delete it.
test("an accept that landed with no answer back keeps the card, saying the accept was recorded", async () => {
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
    expect(await session.router.route(frame(personSends("ship it")))).toBe(false)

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

    expect(lines).toEqual([{ content: "have a look", eventId: MESSAGE, messageId: MESSAGE }])
    expect(mod.calls).toEqual([])

    session.observe({
      kind: "append",
      uuid: "row-9",
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "have a look" }] },
    })
    expect(session.state.messageOf("row-9")).toBe(MESSAGE)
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
      uuid: "row-picture",
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: "What colour is this picture? " }] },
    })
    expect(session.state.messageOf("row-picture")).toBe(MESSAGE)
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
      await turn()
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
    await turn()
    expect(idled).toBe(false)
    held.resolve()
    await idle
    expect(landed).toBe(true)
  } finally {
    held.resolve()
    await session.close()
  }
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
      { row: "exact-Claude-row", message_id: MESSAGE },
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
    const input = {
      link: fakeMod({ "session.message": () => answer }).link,
      accept: () => accepted("continue"),
      directory,
    }
    const attempt = end === "withdrawn" ? 1 : 2
    const post = () => frame(personSends("continue", { attempt }))
    const first = await harness(input)
    expect(await first.router.route(post())).toBe("waits")
    await first.close()
    expect(await kept()).toMatchObject([{ message_id: MESSAGE, body: "continue" }])

    const resumed = await harness(input)
    if (end === "withdrawn") {
      resumed.observe({
        kind: "turn-complete",
        turnId: "turn",
        stopReason: "aborted",
        stop: { token: "stop", withdrawn: [MESSAGE] },
      })
    } else {
      answer = { as: "prompt", deny: "This session already holds 100 queued messages." }
      await resumed.router.route(post())
    }
    await resumed.close()
    expect(await kept()).toBeUndefined()
  }
})

test.each(["read", "withdrawn"] as const)(
  "a Retry of a message that still waits joins it: one message, and both attempts end once it is %s",
  async (end) => {
    const mod = fakeMod({ "session.message": () => ({ as: "prompt", waits: true }) })
    const disk = Promise.withResolvers<void>()
    let looks = 0
    const session = await harness({
      link: mod.link,
      accept: () => accepted("continue"),
      rowOnDisk: async () => {
        looks += 1
        await disk.promise
      },
    })
    const ends: unknown[] = []
    try {
      for (const attempt of [1, 2]) {
        const write = await session.router.prepare(
          frame(personSends("continue", { attempt })),
          () => undefined,
          () => undefined,
        )
        const outcome = await write?.handoff()
        if (typeof outcome !== "object" || !("settlement" in outcome)) throw new Error("no wait")
        void outcome.settlement.then((as) => ends.push([attempt, as]))
      }
      expect(mod.madeOf("session.message")).toHaveLength(1)
      expect(session.accepts).toHaveLength(1)
      expect(ends).toEqual([])
      session.observe(
        end === "read"
          ? {
              kind: "append",
              uuid: "entered",
              door: "delivery",
              origin: { kind: "plugin", name: "claude-envoy", asUser: true },
              message: {
                content: [{ type: "text", text: "continue" }],
                role: "user",
                type: "user",
              },
              dispatchMessageId: MESSAGE,
            }
          : {
              kind: "turn-complete",
              turnId: "turn",
              stopReason: "aborted",
              stop: { token: "stop", withdrawn: [MESSAGE] },
            },
      )
      if (end === "read") {
        session.observe({ kind: "rows-read", uuids: ["entered"] })
        await until("both looks at the transcript", () => looks === 2)
        expect(ends).toEqual([])
      }
      disk.resolve()
      await session.close()
      const as = end === "read" ? "taken" : "withdrawn"
      await until("both ends", () => ends.length === 2)
      expect(ends).toContainEqual([1, as])
      expect(ends).toContainEqual([2, as])
    } finally {
      await session.close()
    }
  },
)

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
      { row: "picture-message-row", message_id: MESSAGE },
    ])
  } finally {
    await session.close()
  }
})

test("only the exact stopped prompt refusal reaches the pane guard, and a failed guard records no delivery", async () => {
  for (const deny of [HOST_STOPPED, `${HOST_STOPPED}.`]) {
    let guarded = 0
    const mod = fakeMod({ "session.message": () => ({ as: "prompt", deny }) })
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

test("a message that a Stop took back before its write is withdrawn, with no reply of its own", async () => {
  const mod = fakeMod({
    "session.message": () => ({ as: "row", deny: "not written yet", withdrawn: true }),
  })
  const session = await harness({ link: mod.link, accept: () => accepted("stop before this") })
  try {
    expect(await session.router.route(frame(personSends("stop before this")))).toBe("withdrawn")
    expect(session.replies).toEqual([])
    expect((await readUserTurnState(session.stateFile)).rows).toEqual([])
  } finally {
    await session.close()
  }
})

test("the error of a turn that Claude Code refused counts as an answer until Dispatch takes it", async () => {
  const posting = Promise.withResolvers<void>()
  const held = Promise.withResolvers<void>()
  const mod = fakeMod({ "session.message": () => ({ as: "prompt", deny: HOST_STOPPED }) })
  const session = await harness({
    link: mod.link,
    accept: () => accepted("do not type this"),
    pane: {
      verify: async () => {
        throw new Error("the pane went into copy mode")
      },
      key: async () => {
        throw new Error("no key may be sent")
      },
    },
    beforeReply: () => {
      posting.resolve()
      return held.promise
    },
  })
  try {
    const routed = session.router.route(frame(personSends("do not type this")))
    await waitSettled("the error to be sent", posting.promise)
    let posted = false
    const answers = session.router.answersPosted().then(() => {
      posted = true
    })
    await turn()
    expect(posted).toBe(false)
    held.resolve()
    await waitSettled("the error to be posted", answers)
    expect(session.order).toContain("reply:the pane went into copy mode")
    expect(await routed).toBe("refused")
  } finally {
    held.resolve()
    await session.close()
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
  const clock = manualClock({ start: 0 })
  const mark = clock.mark()
  const terminalCommand = async (name: string): Promise<void> => {
    await clock.advance(clock.now() + 20)
    expect(clock.since(mark).armed).toEqual([])
    session.observe(commandEcho(name, ""))
    session.observe(commandOutput(`terminal ${name}`))
    expect(session.runsCommandRow(`row-echo-${name}`)).toBe(false)
  }
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": async () => {
      await terminalCommand("prepare")
      return {}
    },
    "composer.ready": async () => {
      await terminalCommand("ready")
      return { ready: true }
    },
    "composer.finish": async () => {
      await terminalCommand("admission")
      return { kind: "command" }
    },
    "composer.run": async ({ token }) => {
      await terminalCommand("native-panel")
      session.observe({ kind: "command-complete", token })
      expect(clock.pending()).toMatchObject([
        { name: "command echo deadline", due: clock.now() + 10 },
      ])
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("recovered stdout"))
      return {}
    },
  })
  const session = modSession({
    clock: clock.scope("command"),
    link: mod.link,
    warn: () => undefined,
    commandEchoMs: 10,
    commandOutputMs: 10,
    pane: {
      verify: () => terminalCommand("verify"),
      key: async (_, { ready, current, beforeWrite }) => {
        await terminalCommand("inspect")
        if (!(await ready()) || !current()) return false
        await terminalCommand("foreground")
        beforeWrite()
        return true
      },
    },
  })

  expect(await session.runCommand("cost", "", "/cost")).toBe("recovered stdout")
  expect(session.runsCommandRow("row-echo-usage")).toBe(true)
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
    const clock = manualClock({ start: 0 })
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
        clock: clock.scope("composer"),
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
      await waitSettled("the recovery key passing readiness", checking.promise)
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("terminal dialog"))
      expect(session.runsCommandRow("row-echo-config")).toBe(false)
      if (change === "turn") session.observe({ kind: "turn-start", turnId: "another-turn" })
      else await clock.advance(3_000)
      resume.resolve()
      expect(await rejected).toBeInstanceOf(Error)
      expect(writes).toBe(0)
      expect(mod.madeOf("composer.ready")).toHaveLength(1)
      expect(mod.madeOf("composer.finish")).toHaveLength(1)
      session.observe(commandEcho("help", ""))
      expect(session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      resume.resolve()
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
    const clock = manualClock({ start: 0 })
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
      clock: clock.scope("command"),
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
      await clock.advance(3_001)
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
        await waitSettled("the product's read of the held native result's text", resultRead.promise)
      }
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("the command's eventual output"))
      expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
      expect(session.replies).toEqual([])
      finishing.resolve({})
      await waitFor(async () => session.replies.length === 1, "the eventual native output")
      expect(session.replies.map(({ body }) => body)).toEqual(["the command's eventual output"])
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("help", ""))
      expect(session.session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      finishing.resolve({})
      await session.close()
    }
  },
)

// If this test fails because it is brittle, delete it.
test.each(["bounded fake", "socket"] as const)(
  "an unanswered admission on the %s delivers the normal command failure, with a three-second bound",
  async (transport) => {
    const server =
      transport === "socket"
        ? await startModLink({
            sessionId: "unanswered-admission",
            env: { XDG_RUNTIME_DIR: admissionHome },
          })
        : undefined
    const clock = manualClock({ start: 0 })
    const requested = Promise.withResolvers<number | undefined>()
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
      clock: clock.scope("composer"),
      link: {
        connected: () => true,
        request: (call, args, options) => {
          if (call === "composer.finish" && (args as ModCallArguments["composer.finish"]).sent) {
            requested.resolve(options?.timeoutMs)
            if (server !== undefined) return server.request(call, args, options)
            return clockDelay(clock, options?.timeoutMs ?? 0, {
              name: "composer admission request",
              owner: "admission",
            }).then(() => {
              throw new ModRequestNotSentError("the composer admission request expired")
            })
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
    try {
      expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
      const timeoutMs = await waitSettled(
        "the composer admission reaching the link",
        requested.promise,
      )
      expect(timeoutMs).toBe(3_000)
      if (server === undefined) {
        await clock.advance(2_999)
        expect(session.replies).toEqual([])
        await clock.advance(3_000)
      }
      await waitSettled("the admission failure's reply", replied.promise)
      expect(session.replies).toHaveLength(1)
      expect(session.replies[0]?.body?.startsWith("/cost was not run: ")).toBe(true)
      expect(session.replies[0]?.followUp).not.toBe(true)
      expect(session.replies[0]?.command_outcome).toBe("not_sent")
      expect(ran).toBe(false)
      session.observe(commandEcho("config", ""))
      expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
    } finally {
      await server?.close()
      await session.close()
    }
  },
)

test("an admitted command keeps the ten-second waiting reply and the ordinary 24-hour completion budget", async () => {
  const server = await startModLink({
    sessionId: "held-command-completion",
    env: { XDG_RUNTIME_DIR: admissionHome },
  })
  const clock = manualClock({ start: 0 })
  const requested = Promise.withResolvers<{ token: string; timeoutMs: number | undefined }>()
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
    clock: clock.scope("command"),
    link: {
      connected: () => true,
      request: (call, args, options) => {
        if (call !== "composer.run") return mod.link.request(call, args, options)
        const pending = server.request(call, args, options)
        requested.resolve({
          token: (args as ModCallArguments["composer.run"]).token,
          timeoutMs: options?.timeoutMs,
        })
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
  try {
    expect(await session.router.route(frame(personSends("/cost")))).toBe(true)
    const { token, timeoutMs } = await waitSettled("the completion request", requested.promise)
    expect(timeoutMs).toBe(24 * 60 * 60 * 1_000)
    await clock.advance(3_001)
    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("terminal dialog"))
    expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
    expect(session.replies).toEqual([])
    await clock.advance(9_999)
    expect(session.replies).toEqual([])
    await clock.advance(10_000)
    await waitSettled("the ten-second waiting reply", waitingReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([commandStillRunning("/cost")])
    await clock.advance(24 * 60 * 60 * 1_000 - 1)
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
    await waitSettled("the final native-output reply", finalReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([
      commandStillRunning("/cost"),
      "completed native stdout",
    ])
    expect(session.replies[1]?.followUp).toBe(true)
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
  } finally {
    await server.close()
    await session.close()
  }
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

for (const { holds, writes } of [
  { holds: true, writes: 0 },
  { holds: false, writes: 1 },
]) {
  test(`a waiting Send that comes again to a conversation that ${holds ? "holds" : "does not hold"} its row is written ${writes} times, and its kept text ends`, async () => {
    const directory = turnDirectory()
    const first = fakeMod({
      "session.message": () => ({ as: "row", uuid: "row-1", waits: true }),
    })
    const before = await harness({
      directory,
      link: first.link,
      accept: () => accepted("continue"),
    })
    expect(await before.router.route(frame(personSends("continue")))).toBe("waits")
    await before.close()

    const asked: unknown[] = []
    const again = fakeMod({ "session.message": () => ({ as: "prompt" }) })
    const after = await harness({
      directory,
      link: again.link,
      holdsRow: async (session, rows) => {
        asked.push({ session, rows })
        return holds
      },
    })
    expect(await after.router.route(frame(personSends("continue")))).toBe(true)
    await after.close()

    expect(asked).toEqual([{ session: SESSION, rows: ["row-1"] }])
    expect(again.madeOf("session.message")).toHaveLength(writes)
    expect(after.accepts).toEqual([])
    expect((await readUserTurnState(after.stateFile)).waiting ?? []).toEqual([])
  })
}

test("a Send that a request carried ends, and its kept text goes, once its row is on disk", async () => {
  const mod = fakeMod({ "session.message": () => ({ as: "row", uuid: "row-1", waits: true }) })
  const asked: unknown[] = []
  const onDisk = Promise.withResolvers<void>()
  const session = await harness({
    link: mod.link,
    accept: () => accepted("continue"),
    rowOnDisk: async (id, rows) => {
      asked.push({ session: id, rows })
      await onDisk.promise
    },
  })
  const kept = async () => {
    await session.close()
    return (await readUserTurnState(session.stateFile)).waiting ?? []
  }
  const write = await session.router.prepare(
    frame(personSends("continue")),
    () => undefined,
    () => undefined,
  )
  const outcome = await write?.handoff()
  if (typeof outcome !== "object" || !("settlement" in outcome)) throw new Error("no wait")
  const ends: unknown[] = []
  const ended = Promise.resolve(outcome.settlement).then((as) => ends.push(as))
  session.observe({ kind: "rows-read", uuids: ["row-1"] })
  await until("the look at the transcript", () => asked.length === 1)

  expect(asked).toEqual([{ session: SESSION, rows: ["row-1"] }])
  expect(ends).toEqual([])
  expect(await kept()).toHaveLength(1)
  onDisk.resolve()
  await ended
  expect(ends).toEqual(["taken"])
  expect(await kept()).toEqual([])
})

test("a Retry that joined a message fails with it, so that its own frame comes again", async () => {
  const refusal = Promise.withResolvers<ModCallResults["session.message"]>()
  const mod = fakeMod({ "session.message": () => refusal.promise })
  const session = await harness({ link: mod.link, accept: () => accepted("continue") })
  const prepared = async (attempt: number) =>
    await session.router.prepare(
      frame(personSends("continue", { attempt })),
      () => undefined,
      () => undefined,
    )
  const first = Promise.resolve((await prepared(1))?.handoff()).catch(() => undefined)
  await until("the first write", () => mod.madeOf("session.message").length === 1)
  const joined = await (await prepared(2))?.handoff()
  if (typeof joined !== "object" || !("settlement" in joined)) throw new Error("no wait")
  refusal.reject(new Error("the mod went away"))

  await expect(joined.settlement).rejects.toThrow("the mod went away")
  await first
  await session.close()
})

test("answerBtw: an unresolved ask does not stall idle", async () => {
  const askHold = Promise.withResolvers<{ isAnswered: true; text: string }>()
  const session = await harness({
    link: fakeMod({ "model.fork": () => askHold.promise }).link,
    recordTakes: true,
  })
  try {
    await session.router.route(frame(personSends("held question", { mode: "btw" })))
    await session.router.answersPosted()
    await session.close()
    expect(session.replies).toHaveLength(0)
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
  } finally {
    askHold.resolve({ isAnswered: true, text: "late answer" })
  }
})

test("answerBtw: a late answer after shutdown still leaves its reply and note", async () => {
  const askHold = Promise.withResolvers<{ isAnswered: true; text: string }>()
  const session = await harness({
    link: fakeMod({ "model.fork": () => askHold.promise }).link,
    recordTakes: true,
  })
  await session.router.route(frame(personSends("held question", { mode: "btw" })))
  await session.router.answersPosted()
  await session.close()
  askHold.resolve({ isAnswered: true, text: "late answer" })
  await waitFor(
    async () => (await recordedTakes(session.directory, SESSION)).has(MESSAGE),
    "the note of the late answer",
  )
  expect(session.replies).toHaveLength(1)
  expect(session.replies[0]?.body).toBe("late answer")
})

test("answerBtw: a late rejection after shutdown still leaves its error reply", async () => {
  const askHold = Promise.withResolvers<{ isAnswered: true; text: string }>()
  const session = await harness({
    link: fakeMod({ "model.fork": () => askHold.promise }).link,
    recordTakes: true,
  })
  await session.router.route(frame(personSends("held question", { mode: "btw" })))
  await session.router.answersPosted()
  await session.close()
  askHold.reject(new Error("ask failed after shutdown"))
  await waitFor(async () => session.replies.length > 0, "the error reply of the late rejection")
  expect(session.replies).toHaveLength(1)
  expect(session.replies[0]?.error).toContain("ask failed after shutdown")
  expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set())
})

test("answerBtw: a started reply is drained by answersPosted before shutdown", async () => {
  const replyStarted = Promise.withResolvers<void>()
  const replyHold = Promise.withResolvers<void>()
  const session = await harness({
    link: fakeMod({
      "model.fork": () => ({ isAnswered: true as const, text: "the answer" }),
    }).link,
    recordTakes: true,
    beforeReply: async () => {
      replyStarted.resolve()
      await replyHold.promise
    },
  })
  try {
    await session.router.route(frame(personSends("question", { mode: "btw" })))
    await replyStarted.promise
    replyHold.resolve()
    await session.router.answersPosted()
    await session.close()
    expect(session.replies).toHaveLength(1)
    expect(session.replies[0]?.body).toBe("the answer")
    expect(await recordedTakes(session.directory, SESSION)).toEqual(new Set([MESSAGE]))
  } finally {
    replyHold.resolve()
    await session.close()
  }
})
