import { afterEach, expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-constants"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  type DeliveryReplyArgs,
  postDeliveryReply,
  renderInbound,
} from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { SHOWN_BEFORE_UPDATE_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { personIdentity } from "../src/claude-record-takeover"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { type ModSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery } from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("saved-answer-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const runtimes = new Set<ClaudeRecordRuntime>()
const servers = new Set<Bun.Server<undefined>>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
  for (const server of servers) server.stop(true)
  servers.clear()
})

type Fixture = Awaited<ReturnType<typeof fixture>>

async function fixture(
  body: string,
  mode: "steer" | "btw" = "steer",
  raw = personSendFrame({ session: sessionId, eventId: "send", messageId, body, mode }),
) {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const identity = frameIdentity(sessionId, renderInbound(raw, sessionId, subject))
  const f = { configDir, records, raw, identity, body, runtime: runtimeOn(records) }
  await f.runtime.append([
    f.runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  return f
}

function runtimeOn(
  records: Parameters<typeof createClaudeRecordRuntime>[0]["records"],
  options: Partial<Parameters<typeof createClaudeRecordRuntime>[0]> = {},
): ClaudeRecordRuntime {
  const runtime = createClaudeRecordRuntime({
    binding,
    records,
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
    ...options,
  })
  runtimes.add(runtime)
  return runtime
}

function claudeRouter(
  f: Fixture,
  records: ClaudeRecordRuntime,
  reply: UserTurnRouterOptions["reply"],
  calls: Partial<Pick<ModSession, "fork" | "runCommand">>,
) {
  const link = {
    connected: () => false,
    request: async () => {
      throw new Error("not used")
    },
  }
  return createUserTurnRouter({
    records,
    sessionId: () => sessionId,
    state: userTurnState(join(f.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session: { ...modSession({ link, warn: () => undefined }), connected: () => true, ...calls },
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({
          message_id: messageId,
          body: f.body,
          delivery: "steer",
        }),
        getMessageThread: async () => ({
          message: { id: messageId, body: f.body, deliveries: [] },
        }),
      }) as unknown as DispatchClient,
    reply,
    taken: async () => {
      throw new Error("recorded turns must not write legacy takes")
    },
    refreshSettings: () => undefined,
    warn: () => undefined,
    holdsRow: async () => false,
    rowOnDisk: async () => undefined,
    effortPicked: () => undefined,
  })
}

function deliveryOn(
  runtime: ClaudeRecordRuntime,
  router: ReturnType<typeof createUserTurnRouter> | ReturnType<typeof createCodexUserTurnRouter>,
  reply: UserTurnRouterOptions["reply"],
) {
  return createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification() {
        throw new Error("a side question or a command must not become a card")
      },
    },
    router: () => router,
    reply,
    stderr: () => undefined,
  })
}

const HOSTS = ["Claude Code", "Codex"] as const

function sideQuestionsOn(
  host: (typeof HOSTS)[number],
  f: Fixture,
  runtime: ClaudeRecordRuntime,
  {
    ask,
    reply,
  }: {
    readonly ask: () => Promise<string>
    readonly reply: UserTurnRouterOptions["reply"]
  },
) {
  const unused = async () => {
    throw new Error("a side question must only ask")
  }
  const router =
    host === "Claude Code"
      ? claudeRouter(f, runtime, reply, { fork: ask })
      : createCodexUserTurnRouter({
          records: runtime,
          runningSession: () => sessionId,
          sessionId: () => sessionId,
          ask,
          deliver: unused,
          dispatch: unused,
          reply,
          warn: () => undefined,
        })
  return deliveryOn(runtime, router, reply)
}

function answersAtDispatch(...stored: DeliveryReplyArgs[]) {
  const sent: DeliveryReplyArgs[] = []
  let refusal: Error | undefined
  return {
    sent,
    stored,
    answers(error?: Error): void {
      refusal = error
    },
    reply: async (_target: unknown, result: DeliveryReplyArgs): Promise<void> => {
      sent.push(result)
      if (refusal !== undefined) throw refusal
      const { key: _, followUp, ...words } = result
      const isRepeat = stored.some(({ body }) => followUp !== true || body === words.body)
      if (!isRepeat) stored.push(words)
    },
  }
}

function runtimeUntilKilled(f: Fixture, at: "completion" | "owed"): ClaudeRecordRuntime {
  const records: Fixture["records"] = {
    ...f.records,
    append: async (address, batch) =>
      batch.some(({ kind }) => kind === at)
        ? { kind: "unavailable", reason: "the process is killed" }
        : await f.records.append(address, batch),
  }
  return runtimeOn(records, { answerSaveMs: 1 })
}

test.each([
  ["", []],
  [", after a line that it still runs", [{ body: "/version still runs" }]],
] as const)(
  "a command whose result Dispatch stored before a kill gets no second answer%s",
  async (_, before) => {
    const f = await fixture("/version")
    const dispatch = answersAtDispatch(...before)
    let launched = 0
    const commandsOn = (runtime: ClaudeRecordRuntime) => {
      const runCommand = async () => {
        launched++
        return "version 2"
      }
      const router = claudeRouter(f, runtime, dispatch.reply, { runCommand })
      return deliveryOn(runtime, router, dispatch.reply)
    }
    const killed = runtimeUntilKilled(f, "completion")
    const cutOff = commandsOn(killed)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
    const result = { body: "version 2", command_outcome: "ran" as const }
    await until("Dispatch to have the result", () => dispatch.stored.length > before.length)
    await killed.close()
    await cutOff

    await commandsOn(f.runtime).enqueue({ subject, raw: f.raw }, openDelivery)
    expect(launched).toBe(1)
    expect(dispatch.stored).toEqual([...before, result])
    expect(new Set(dispatch.sent.map(({ key }) => key))).toEqual(new Set([expect.any(String)]))
    const { completions, owed } = await f.runtime.read()
    expect(completions.map(({ outcome }) => outcome)).toMatchObject([
      { kind: "answered-command", answer: { body: "version 2", commandOutcome: "completed" } },
    ])
    expect(owed).toEqual([])
  },
)

test.each(HOSTS.flatMap((host) => [false, true].map((late) => ({ host, late }))))(
  "on $host, a side question's answer that waits for Dispatch when its process ends is sent by the next one, which asks nothing (late: $late)",
  async ({ host, late }) => {
    const f = await fixture("what blocks it?", "btw")
    const dispatch = answersAtDispatch()
    dispatch.answers(new Error("Dispatch does not answer"))
    let asked = 0
    const questionsOn = (runtime: ClaudeRecordRuntime) =>
      sideQuestionsOn(host, f, runtime, {
        ask: async () => {
          asked++
          return `answer ${asked}`
        },
        reply: dispatch.reply,
      })
    const ended = runtimeOn(f.records)
    const cutOff = questionsOn(ended)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
    await until("the answer to be sent once", () => dispatch.sent.length > 0)
    await ended.close()
    await cutOff
    dispatch.answers()

    await questionsOn(f.runtime).enqueue({ subject, raw: f.raw, late }, openDelivery)
    expect(asked).toBe(1)
    expect(dispatch.stored).toEqual([{ body: "answer 1" }])
    expect((await f.runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
      "answered-side-question",
    ])
  },
)

test("an answer goes out although the store does not save it", async () => {
  const f = await fixture("what blocks it?", "btw")
  const dispatch = answersAtDispatch()
  const runtime = runtimeUntilKilled(f, "owed")
  const asked = sideQuestionsOn("Claude Code", f, runtime, {
    ask: async () => "the migration guard",
    reply: dispatch.reply,
  })
    .enqueue({ subject, raw: f.raw }, openDelivery)
    .catch(() => undefined)
  await until("the answer to be stored", () => dispatch.stored.length > 0)
  expect(dispatch.stored).toEqual([{ body: "the migration guard" }])
  await runtime.close()
  await asked
})

async function owing(f: Fixture, identity = f.identity) {
  await f.runtime.append([
    {
      ...f.runtime.record("owed", {
        identity,
        debt: { kind: "answer", key: "the-first-key", reply: { body: "the saved answer" } },
      }),
      required: false,
    },
  ])
}

for (const host of HOSTS) {
  test(`on ${host}, a side question's saved answer goes out although its attempt comes again as a message for the session`, async () => {
    const f = await fixture("what blocks it?", "btw")
    await owing(f)
    const raw = personSendFrame({
      session: sessionId,
      eventId: "send",
      messageId,
      body: f.body,
      mode: "steer",
    })
    const dispatch = answersAtDispatch()
    await sideQuestionsOn(host, f, f.runtime, {
      ask: async () => "another answer",
      reply: dispatch.reply,
    }).enqueue({ subject, raw }, openDelivery)
    expect(dispatch.stored).toEqual([{ body: "the saved answer" }])
    const { completions, owed } = await f.runtime.read()
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["answered-side-question"])
    expect(owed).toEqual([])
  })
}

const COMMENTS = [
  {
    asked: "an issue comment",
    owner: { direct_session_id: null, issue_key: "CORE-1", artifact_id: null },
    earlier: "reply",
    route: "replies",
  },
  { asked: "a direct post", owner: undefined, earlier: "direct-replies", route: "direct-replies" },
] as const

function askedIn(owner: (typeof COMMENTS)[number]["owner"]): Promise<Fixture> {
  const body = "what blocks it?"
  const raw = personPostFrame({
    session: sessionId,
    eventId: "send",
    postId: messageId,
    body,
    mode: "btw",
    ...(owner === undefined ? {} : { owner }),
  })
  return fixture(body, "btw", raw)
}

function dispatchOfKeys(earlier: Readonly<Record<string, string>> = {}, ...stored: string[]) {
  const pathOf = new Map(Object.entries(earlier))
  const sent: { readonly key: string; readonly path: string }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const key = request.headers.get("Idempotency-Key") ?? ""
        const path = new URL(request.url).pathname
        sent.push({ key, path })
        const first = pathOf.get(key) ?? path
        pathOf.set(key, first)
        if (first !== path) {
          const error = "the key was used for a different request"
          return Response.json({ code: IDEMPOTENCY_KEY_REUSED, error }, { status: 422 })
        }
        if (stored.length === 0) stored.push(String(read.body["body"]))
        return Response.json({}, { status: 201 })
      },
      { judged: () => true },
    ),
  })
  servers.add(server)
  const config = { url: server.url.origin, credential: bearerCredential(fixtureSecret("dsp")) }
  const reply: UserTurnRouterOptions["reply"] = (target, result, _recipient, client) =>
    postDeliveryReply(config, sessionId, target, result, undefined, client)
  return { reply, sent, stored }
}

test.each(
  HOSTS.flatMap((host) =>
    COMMENTS.flatMap((comment) => [true, false].map((arrived) => ({ host, arrived, ...comment }))),
  ),
)(
  "on $host, an answer to $asked that a build before /api/v2 saved and sent is stored once (arrived: $arrived)",
  async ({ host, owner, earlier, route, arrived }) => {
    const f = await askedIn(owner)
    await owing(f)
    const dispatch = arrived
      ? dispatchOfKeys(
          { "the-first-key": `/api/v1/comments/${messageId}/${earlier}` },
          "the saved answer",
        )
      : dispatchOfKeys()
    await sideQuestionsOn(host, f, f.runtime, {
      ask: async () => "another answer",
      reply: dispatch.reply,
    }).enqueue({ subject, raw: f.raw }, openDelivery)

    expect(dispatch.sent).toEqual([
      { key: "the-first-key:v2", path: `/api/v2/comments/${messageId}/${route}` },
    ])
    expect(dispatch.stored).toEqual(["the saved answer"])
    const { completions, owed } = await f.runtime.read()
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["answered-side-question"])
    expect(owed).toEqual([])
  },
)

test.each(HOSTS.flatMap((host) => COMMENTS.map((comment) => ({ host, ...comment }))))(
  "on $host, an answer to $asked that Dispatch stored before a kill goes again under the same key",
  async ({ host, owner, route }) => {
    const f = await askedIn(owner)
    const dispatch = dispatchOfKeys()
    let asked = 0
    const questionsOn = (runtime: ClaudeRecordRuntime) =>
      sideQuestionsOn(host, f, runtime, {
        ask: async () => {
          asked++
          return `answer ${asked}`
        },
        reply: dispatch.reply,
      })
    const killed = runtimeUntilKilled(f, "completion")
    const cutOff = questionsOn(killed)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
    await until("Dispatch to have the answer", () => dispatch.stored.length > 0)
    await killed.close()
    await cutOff

    await questionsOn(f.runtime).enqueue({ subject, raw: f.raw }, openDelivery)
    const [first, ...later] = dispatch.sent
    expect(first?.path).toBe(`/api/v2/comments/${messageId}/${route}`)
    expect(first?.key).toEndWith(":v2")
    expect(later).toEqual([first as NonNullable<typeof first>])
    expect(asked).toBe(1)
    expect(dispatch.stored).toEqual(["answer 1"])
    expect((await f.runtime.read()).owed).toEqual([])
  },
)

test("a question whose words were changed gets an answer of its own, not the one saved for the old words", async () => {
  const f = await fixture("what blocks it?", "btw")
  const { person } = f.identity
  if (person === undefined) throw new Error("the question names its person's message")
  await owing(f, { ...f.identity, person: { ...person, edited_at: "2026-12-28T00:00:00Z" } })
  const dispatch = answersAtDispatch()
  await sideQuestionsOn("Claude Code", f, f.runtime, {
    ask: async () => "the new answer",
    reply: dispatch.reply,
  }).enqueue({ subject, raw: f.raw }, openDelivery)
  expect(dispatch.stored).toEqual([{ body: "the new answer" }])
})

test.each([
  ["as a side question", "btw"],
  ["as a message for the session", "steer"],
] as const)(
  "a saved answer that Dispatch refuses for good is told to the session as one that it may have stored, where its attempt comes again %s",
  async (_, mode) => {
    const f = await fixture("what blocks it?", "btw")
    await owing(f)
    const cards: string[] = []
    const runtime = runtimeOn(f.records, {
      tell: async (card) => {
        cards.push(card)
      },
    })
    const dispatch = answersAtDispatch()
    dispatch.answers(new DispatchServiceError("REPLY_FORBIDDEN", 403, "not this session's"))
    const { body } = f
    const raw = personSendFrame({ session: sessionId, eventId: "send", messageId, body, mode })
    const refused = sideQuestionsOn("Claude Code", f, runtime, {
      ask: async () => "another answer",
      reply: dispatch.reply,
    })
      .enqueue({ subject, raw }, openDelivery)
      .catch(() => undefined)
    await until("the session to be told", () => cards.length > 0)
    expect(cards).toEqual([
      expect.stringMatching(/your answer to this side question[\s\S]*the saved answer/),
    ])
    expect(cards[0]).toContain("may have stored")
    await runtime.close()
    await refused
  },
)

const retryOf = ({ body }: Fixture, mode: "aside" | "steer") => ({
  subject,
  raw: personSendFrame({ session: sessionId, eventId: "retry", messageId, body, attempt: 2, mode }),
})

async function takenBeforeUpdate(): Promise<Fixture> {
  const f = await fixture("where is the dashboard?")
  await f.runtime.append(
    (["aside", "steer"] as const).map((mode) =>
      f.runtime.record("completion", {
        identity: personIdentity(binding, messageId, 1, mode),
        confirmation: "confirmed",
        outcome: {
          kind: "legacy-unknown",
          shown: "unknown",
          evidence: {
            kind: "take",
            source: "an older release",
            fingerprint: messageId,
            takenAt: 50,
          },
        },
      }),
    ),
  )
  return f
}

test.each([
  [1, 100],
  [2, 100],
  [2, 73 * 3_600_000],
] as const)(
  "a command that an older release marked as taken does not run again as attempt %d at %d",
  async (attempt, at) => {
    const f = await fixture("/compact")
    await f.runtime.append([
      f.runtime.record("acceptance-attempt", {
        identity: f.identity,
        acceptedAt: 60,
        takenAt: 50,
      }),
    ])
    const runtime = runtimeOn(f.records, { now: () => at })
    let ran = 0
    const { reply, sent } = answersAtDispatch()
    const router = claudeRouter(f, runtime, reply, {
      runCommand: async () => {
        ran += 1
        throw new Error("the command ran again")
      },
    })
    const { body } = f
    const eventId = `again-${attempt}`
    const raw = personSendFrame({ session: sessionId, eventId, messageId, body, attempt })
    expect(await deliveryOn(runtime, router, reply).enqueue({ subject, raw }, openDelivery)).toBe(
      true,
    )
    expect(ran).toBe(0)
    expect(sent).toHaveLength(1)
    expect(sent[0]?.body).toContain("its result is not known")
    const view = await runtime.read()
    expect(view.completions.at(-1)?.outcome).toMatchObject({
      kind: "answered-command",
      answer: { commandOutcome: "not-known" },
    })
  },
)

const ask = async () => "the answer"
const TOLD = { error: SHOWN_BEFORE_UPDATE_REFUSAL }

for (const host of HOSTS) {
  test.each(["aside", "steer"] as const)(
    `on ${host}, a Retry as %s of a message that an older release took stays hidden, and its person is told once, also after a restart`,
    async (mode) => {
      const f = await takenBeforeUpdate()
      const retry = retryOf(f, mode)
      const dispatch = answersAtDispatch()
      const { reply } = dispatch
      expect(
        await sideQuestionsOn(host, f, f.runtime, { ask, reply }).enqueue(retry, openDelivery),
      ).toBe(true)
      await f.runtime.close()
      const next = runtimeOn(f.records)
      expect(
        await sideQuestionsOn(host, f, next, { ask, reply }).enqueue(retry, openDelivery),
      ).toBe(true)
      expect(dispatch.sent.map(({ key: _, ...words }) => words)).toEqual([TOLD])
    },
  )

  test(`on ${host}, a Retry of a message that this build showed stays hidden, and nobody is told`, async () => {
    const f = await fixture("where is the dashboard?")
    const uuid = "the-shown-row"
    await f.runtime.attribute(f.identity, uuid)
    const line = { type: "user", sessionId, uuid, message: { role: "user", content: f.body } }
    await appendFile(join(f.configDir, `${sessionId}.jsonl`), `${JSON.stringify(line)}\n`)
    const effect = await f.runtime.find(f.identity)
    if (effect === undefined) throw new Error("the message's own row was not found")
    await f.runtime.complete(f.identity, { kind: "conversation", shown: true, effect })
    const retry = retryOf(f, "steer")
    const { reply, sent } = answersAtDispatch()
    expect(
      await sideQuestionsOn(host, f, f.runtime, { ask, reply }).enqueue(retry, openDelivery),
    ).toBe(true)
    expect(sent).toEqual([])
  })

  test(`on ${host}, a Retry that stays hidden is done where Dispatch refuses the word for its person`, async () => {
    const f = await takenBeforeUpdate()
    const retry = retryOf(f, "steer")
    const dispatch = answersAtDispatch()
    const { reply } = dispatch
    dispatch.answers(new DispatchServiceError("NOT_FOUND", 404, "no such message"))
    const delivery = sideQuestionsOn(host, f, f.runtime, { ask, reply })
    expect(await delivery.enqueue(retry, openDelivery)).toBe(true)
    expect(await delivery.enqueue(retry, openDelivery)).toBe(true)
    expect(dispatch.sent).toHaveLength(1)
  })

  test(`on ${host}, a Retry whose person cannot be told yet holds up no later message`, async () => {
    const f = await takenBeforeUpdate()
    const retry = retryOf(f, "steer")
    const answered = Promise.withResolvers<void>()
    const { reply, stored } = answersAtDispatch()
    const delivery = sideQuestionsOn(host, f, f.runtime, {
      ask,
      reply: async (target, result) => {
        if (result.error !== undefined) await answered.promise
        await reply(target, result)
      },
    })
    const waiting = delivery.enqueue(retry, openDelivery)
    const raw = personSendFrame({
      session: sessionId,
      eventId: "question",
      messageId: "55555555-5555-4555-8555-555555555555",
      body: "what blocks it?",
      mode: "btw",
    })
    expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
    expect(stored).toEqual([{ body: "the answer" }])
    answered.resolve()
    expect(await waiting).toBe(true)
  })
}
