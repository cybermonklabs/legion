import { afterEach, expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  type DeliveryReplyArgs,
  postDeliveryReply,
  renderInbound,
} from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { place } from "@legion/envoy-client/host/placed"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import {
  MOVED_COMMAND_REFUSAL,
  SHOWN_BEFORE_UPDATE_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { WITHDRAWABLE_MESSAGE_LIMIT } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ActiveDelivery,
  type ClaudeRecordDeliveryOptions,
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { personIdentity } from "../src/claude-record-takeover"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import type { ChannelNotifier } from "../src/envoy-channel-server"
import { type ModSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery } from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("saved-answer-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const NEXT_THREAD = "55555555-5555-4555-8555-555555555555"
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
  accepting: () => Promise<void> = async () => undefined,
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
        acceptMessageDelivery: async () => {
          await accepting()
          return { message_id: messageId, body: f.body, delivery: "steer" }
        },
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
  options: Partial<ClaudeRecordDeliveryOptions> = {},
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
    ...options,
  })
}

const HOSTS = ["Claude Code", "Codex"] as const

const unusedBegin = async (): Promise<void> => {
  throw new Error("a side question begins no command")
}

interface SideQuestions {
  readonly ask: (question: string, session?: string) => Promise<string>
  readonly reply: UserTurnRouterOptions["reply"]
  readonly runningSession?: () => string
}

function codexRouter(
  runtime: ClaudeRecordRuntime,
  { ask, reply, runningSession = () => sessionId }: SideQuestions,
) {
  const unused = async () => {
    throw new Error("a side question must only ask")
  }
  return createCodexUserTurnRouter({
    records: runtime,
    runningSession,
    sessionId: () => sessionId,
    ask,
    deliver: unused,
    dispatch: unused,
    reply,
    warn: () => undefined,
  })
}

function sideQuestionsOn(
  host: (typeof HOSTS)[number],
  f: Fixture,
  runtime: ClaudeRecordRuntime,
  {
    ask,
    reply,
    runningSession,
    ...options
  }: SideQuestions &
    Partial<Pick<ClaudeRecordDeliveryOptions, "dispatch" | "notifier" | "runningTurns">>,
) {
  const router =
    host === "Claude Code"
      ? claudeRouter(f, runtime, reply, { fork: ask })
      : codexRouter(runtime, { ask, reply, ...(runningSession && { runningSession }) })
  return deliveryOn(runtime, router, reply, options)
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

const SAVES_THAT_FAIL = 50

function storeThatTakesNoNote(f: Fixture) {
  const failed = Promise.withResolvers<void>()
  let isDown = true
  let saves = 0
  const records: Fixture["records"] = {
    ...f.records,
    async append(address, batch) {
      if (!isDown || !batch.some(({ kind }) => kind === "hand-over")) {
        return await f.records.append(address, batch)
      }
      if (++saves === SAVES_THAT_FAIL) failed.resolve()
      return { kind: "unavailable", reason: "the disk is full" }
    },
  }
  return {
    runtime: runtimeOn(records, { answerSaveMs: 1 }),
    failed: failed.promise,
    answers(): void {
      isDown = false
    },
  }
}

test.each(HOSTS.flatMap((host) => ["stays", "moves"].map((path) => ({ host, path }))))(
  "on $host, a side question is asked once, and only after the records have noted it (the path $path)",
  async ({ host, path }) => {
    const f = await fixture("what blocks it?", "btw")
    const dispatch = answersAtDispatch()
    const store = storeThatTakesNoNote(f)
    let asked = 0
    let isOpen = true
    const answered = sideQuestionsOn(host, f, store.runtime, {
      ask: async () => {
        asked++
        return "the migration guard"
      },
      reply: dispatch.reply,
    })
      .enqueue({ subject, raw: f.raw }, { ...openDelivery, isOpen: () => isOpen })
      .catch(() => undefined)
    await Promise.race([answered, store.failed])
    expect(asked).toBe(0)
    if (path === "moves") isOpen = false
    store.answers()
    await answered
    expect({ asked, stored: dispatch.stored }).toEqual({
      asked: 1,
      stored: [{ body: "the migration guard" }],
    })
  },
)

test("a side question is asked only in its own Codex thread, also where Codex leaves it before the records have noted the question", async () => {
  const f = await fixture("what blocks it?", "btw")
  const store = storeThatTakesNoNote(f)
  let running = sessionId
  let looks = 0
  const askedIn: string[] = []
  const answered = sideQuestionsOn("Codex", f, store.runtime, {
    ask: async () => {
      askedIn.push(running)
      return "the migration guard"
    },
    reply: answersAtDispatch().reply,
    runningSession: () => {
      looks++
      return running
    },
  }).enqueue({ subject, raw: f.raw }, openDelivery)
  await store.failed
  const seen = looks
  running = NEXT_THREAD
  store.answers()
  await until("Codex to ask or to look again", () => askedIn.length > 0 || looks > seen)
  running = sessionId
  await answered
  expect(askedIn).toEqual([sessionId])
})

test.each(["the relay", "the native path"] as const)(
  "on %s, a side question is asked in its own Codex thread, also where Codex leaves it just before the question",
  async (path) => {
    const f = await fixture("what blocks it?", "btw")
    const dispatch = answersAtDispatch()
    const askedIn: (string | undefined)[] = []
    const looks = [sessionId]
    const questions: SideQuestions = {
      ask: async (_, session) => {
        askedIn.push(session)
        return `the answer of ${session}`
      },
      reply: dispatch.reply,
      runningSession: () => looks.shift() ?? NEXT_THREAD,
    }
    const answer = { body: `the answer of ${sessionId}` }
    if (path === "the relay") {
      await sideQuestionsOn("Codex", f, f.runtime, questions).enqueue(
        { subject, raw: f.raw },
        openDelivery,
      )
      expect(dispatch.stored).toEqual([answer])
    } else {
      const rendered = renderInbound(f.raw, sessionId, subject)
      const { delivery } = rendered
      if (delivery === undefined) throw new Error("the question names its delivery")
      const message = {
        delivery,
        identity: f.identity,
        lines: [],
        rendered,
        startsTurn: true,
        subject,
      }
      const placed = place<PersonEnd>(
        async (work) => codexRouter(f.runtime, questions).carryOut?.(message, unusedBegin, work),
        async () => "seen",
      )
      expect(await placed.effect).toEqual({ kind: "answered-side-question", result: answer })
    }
    expect(askedIn).toEqual([sessionId])
  },
)

test.each(HOSTS)(
  "on %s, the records name a side question before it is asked, and its end can be waited for",
  async (host) => {
    const f = await fixture("what blocks it?", "btw")
    const { person } = f.identity
    if (person === undefined) throw new Error("the question names its person's message")
    const dispatch = answersAtDispatch()
    const asking = Promise.withResolvers<void>()
    const answer = Promise.withResolvers<string>()
    const answered = sideQuestionsOn(host, f, f.runtime, {
      ask: async () => {
        asking.resolve()
        return await answer.promise
      },
      reply: dispatch.reply,
    }).enqueue({ subject, raw: f.raw }, openDelivery)
    await asking.promise
    const { handOvers } = await f.runtime.read()
    expect(handOvers.map((begun) => begun.person?.id)).toEqual([messageId])
    const next = { ...f.identity, person: { ...person, attempt: person.attempt + 1 } }
    expect(f.runtime.stillHandling(next)).toBeUndefined()
    const end = f.runtime.stillHandling(f.identity)
    answer.resolve("the migration guard")
    expect((await end)?.kind).toBe("answered-side-question")
    await answered
    expect(dispatch.stored).toEqual([{ body: "the migration guard" }])
  },
)

test.each(HOSTS)(
  "on %s, a side question that is still being answered when its session opens again gets that answer, also after a kill before Dispatch stored it",
  async (host) => {
    const f = await fixture("what blocks it?", "btw")
    const [dispatch, others] = [answersAtDispatch(), answersAtDispatch()]
    const answer = Promise.withResolvers<string>()
    const asked: string[] = []
    const cards: string[] = []
    const runningTurns = new Set<ActiveDelivery>()
    const questionsOn = (runtime: ClaudeRecordRuntime, turns = runningTurns) =>
      sideQuestionsOn(host, f, runtime, {
        ask: async (question) => {
          asked.push(question)
          return question === f.body ? await answer.promise : "the other answer"
        },
        reply: ({ id }, result) => (id === messageId ? dispatch : others).reply(id, result),
        runningTurns: turns,
        notifier: { notification: async ({ content }) => void cards.push(content) },
      })
    const left = runtimeOn(f.records)
    const atLeft = questionsOn(left)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
    await until("the question to be asked", () => asked.length > 0)

    const reopened = runtimeOn(f.records)
    const inReopened = questionsOn(reopened)
    const again = inReopened
      .enqueue({ subject, raw: f.raw, late: true }, openDelivery)
      .catch(() => undefined)
    const other = personSendFrame({
      session: sessionId,
      eventId: "other",
      messageId: "55555555-5555-4555-8555-555555555555",
      body: "who is on call?",
      mode: "btw",
    })
    expect(await inReopened.enqueue({ subject, raw: other }, openDelivery)).toBe(true)
    expect(others.stored).toEqual([{ body: "the other answer" }])

    dispatch.answers(new Error("Dispatch does not answer"))
    answer.resolve("the migration guard")
    await until("the answer to be sent once", () => dispatch.sent.length > 0)
    await Promise.all([left.close(), reopened.close()])
    await Promise.all([atLeft, again])
    dispatch.answers()

    const restarted = questionsOn(f.runtime, new Set())
    await restarted.enqueue({ subject, raw: f.raw, late: true }, openDelivery)
    expect(asked).toEqual([f.body, "who is on call?"])
    expect(cards).toEqual([])
    expect(dispatch.stored).toEqual([{ body: "the migration guard" }])
  },
)

for (const host of HOSTS) {
  async function lateQuestion() {
    const f = await fixture("what blocks it?", "btw")
    const cards: string[] = []
    const notifier: ChannelNotifier = {
      async notification({ content, inputUuid: uuid = crypto.randomUUID() }) {
        cards.push(content)
        const line = { type: "user", sessionId, uuid, message: { role: "user", content } }
        await appendFile(join(f.configDir, `${sessionId}.jsonl`), `${JSON.stringify(line)}\n`)
      },
    }
    const process = async () => {
      const opened = await f.runtime.read()
      return runtimeOn(f.records, { opened, knowsTakes: host === "Codex" })
    }
    return { f, cards, notifier, process }
  }

  test(`on ${host}, a side question whose process ended before its answer shows once, as a card that says it may be a repeat, and is not asked again`, async () => {
    const { f, cards, notifier, process } = await lateQuestion()
    const asked: string[] = []
    const { reply, stored } = answersAtDispatch()
    const questionsOn = (runtime: ClaudeRecordRuntime) =>
      sideQuestionsOn(host, f, runtime, {
        ask: (question) => {
          asked.push(question)
          return new Promise<never>(() => undefined)
        },
        reply,
        notifier,
      })
    const killed = await process()
    void questionsOn(killed)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
    await until("the question to be asked", () => asked.length > 0)
    await killed.close()

    for (const _ of ["the next process", "the one after it"]) {
      const next = await process()
      await questionsOn(next).enqueue({ subject, raw: f.raw, late: true }, openDelivery)
      await next.close()
    }
    expect(cards).toEqual([expect.stringContaining(f.body)])
    expect(cards[0]?.endsWith(`\n${MAY_BE_A_REPEAT}`)).toBe(true)
    expect(asked).toEqual([f.body])
    expect(stored).toEqual([])
  })

  test(`on ${host}, a side question asked while the session took no messages shows once, as a card, and is not asked`, async () => {
    const { f, cards, notifier, process } = await lateQuestion()
    const { reply, stored } = answersAtDispatch()
    for (const _ of ["the process", "the next one"]) {
      const runtime = await process()
      const questions = sideQuestionsOn(host, f, runtime, { ask, reply, notifier })
      await questions.enqueue({ subject, raw: f.raw, late: true }, openDelivery)
      await runtime.close()
    }
    expect(cards).toEqual([expect.stringContaining(f.body)])
    expect(cards[0]).not.toContain(MAY_BE_A_REPEAT)
    expect(stored).toEqual([])
  })

  test(`on ${host}, a late side question waits until Dispatch can tell whether it has an answer, and an answered one shows no card`, async () => {
    const { f, cards, notifier, process } = await lateQuestion()
    const { reply, stored } = answersAtDispatch()
    const deliveries = [
      { attempt: 1, session_id: sessionId, state: "sent", reply_id: "the-stored-answer" },
    ]
    let isSilent = true
    const dispatch = async () =>
      ({
        getMessageThread: async () => {
          if (isSilent) throw new Error("Dispatch does not answer")
          return { message: { id: messageId, body: f.body, deliveries } }
        },
      }) as unknown as DispatchClient
    const runtime = await process()
    const questions = sideQuestionsOn(host, f, runtime, { ask, reply, notifier, dispatch })
    const late = { subject, raw: f.raw, late: true }
    await expect(questions.enqueue(late, openDelivery)).rejects.toThrow()
    expect((await runtime.read()).completions).toEqual([])

    isSilent = false
    expect(await questions.enqueue(late, openDelivery)).toBe(true)
    expect(cards).toEqual([])
    expect(stored).toEqual([])
    expect((await runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
      "answered-side-question",
    ])
  })
}

function withoutCreationTime(raw: string): string {
  const envelope = JSON.parse(raw)
  const payload = JSON.parse(envelope.payload)
  const { created_at: _, ...post } = payload.event.payload
  payload.event.payload = post
  return JSON.stringify({ ...envelope, payload: JSON.stringify(payload) })
}

test.each([
  ["the queue was full", WITHDRAWABLE_MESSAGE_LIMIT, (raw: string) => raw, "Send again after"],
  ["its frame was broken", 0, withoutCreationTime, "Invalid Dispatch targeted delivery frame"],
] as const)(
  "a message refused because %s is refused once, and does not show, after a kill before that was recorded",
  async (_, length, framed, refusal) => {
    const f = await fixture("where is the dashboard?")
    const raw = framed(f.raw)
    const dispatch = answersAtDispatch()
    const full = Array.from({ length }, (_, index) => `queued-${index}`)
    const cards: string[] = []
    const deliveryWith = (runtime: ClaudeRecordRuntime, queued: readonly string[]) =>
      deliveryOn(runtime, claudeRouter(f, runtime, dispatch.reply, {}), dispatch.reply, {
        unreadPersonMessages: async () => queued,
        notifier: {
          async notification({ content }) {
            cards.push(content)
            throw new Error("the agent got the message")
          },
        },
      })
    const killed = runtimeUntilKilled(f, "completion")
    const cutOff = deliveryWith(killed, full)
      .enqueue({ subject, raw }, openDelivery)
      .catch(() => undefined)
    await until("Dispatch to have the refusal", () => dispatch.stored.length > 0)
    await killed.close()
    await cutOff

    const again = await deliveryWith(f.runtime, [])
      .enqueue({ subject, raw }, openDelivery)
      .catch((error: unknown) => error)
    expect({ again, cards }).toEqual({ again: true, cards: [] })
    expect(dispatch.stored).toEqual([{ error: expect.stringContaining(refusal) }])
    expect(new Set(dispatch.sent.map(({ key }) => key))).toEqual(new Set([expect.any(String)]))
  },
)

test("a command refused because its session closed does not run when that session opens again, although Dispatch's word was lost", async () => {
  const f = await fixture("/version")
  const dispatch = answersAtDispatch()
  let launched = 0
  let isLost = true
  const reply: UserTurnRouterOptions["reply"] = async (target, result) => {
    await dispatch.reply(target, result)
    if (isLost) throw new Error("the answer was lost on its way")
  }
  const runCommand = async () => {
    launched++
    return "version 2"
  }
  const [asked, accepted] = [Promise.withResolvers<void>(), Promise.withResolvers<void>()]
  const accepting = async () => {
    asked.resolve()
    await accepted.promise
  }
  let isOpen = true
  const closes: (() => Promise<unknown>)[] = []
  const left = runtimeOn(f.records)
  const cutOff = deliveryOn(left, claudeRouter(f, left, reply, { runCommand }, accepting), reply)
    .enqueue(
      { subject, raw: f.raw },
      {
        isOpen: () => isOpen,
        started: () => undefined,
        replyOnClose: (onClose) => {
          closes.push(onClose)
        },
      },
    )
    .catch(() => undefined)
  await asked.promise
  isOpen = false
  const closed = closes.at(-1)?.()
  accepted.resolve()
  expect(await closed).toBe("nak")
  await cutOff
  isLost = false

  const router = claudeRouter(f, f.runtime, reply, { runCommand })
  await deliveryOn(f.runtime, router, reply).enqueue({ subject, raw: f.raw }, openDelivery)
  expect({ launched, stored: dispatch.stored }).toEqual({
    launched: 0,
    stored: [{ body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" }],
  })
})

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
    route: "replies",
  },
  { asked: "a direct post", owner: undefined, route: "direct-replies" },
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

function dispatchOfKeys() {
  const sent: { readonly key: string; readonly path: string; readonly input: unknown }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const key = request.headers.get("Idempotency-Key") ?? ""
        const path = new URL(request.url).pathname
        sent.push({ key, path, input: read.body })
        return Response.json({}, { status: 201 })
      },
      { judged: () => true },
    ),
  })
  servers.add(server)
  const config = { url: server.url.origin, credential: bearerCredential(fixtureSecret("dsp")) }
  const reply: UserTurnRouterOptions["reply"] = (target, result, _recipient, client) =>
    postDeliveryReply(config, sessionId, target, result, undefined, client)
  return { reply, sent }
}

test.each(HOSTS.flatMap((host) => COMMENTS.map((comment) => ({ host, ...comment }))))(
  "on $host, an answer to $asked that a build before /api/v2 saved goes to /api/v2 once, under a key that no other route holds",
  async ({ host, owner, route }) => {
    const f = await askedIn(owner)
    await owing(f)
    const dispatch = dispatchOfKeys()
    await sideQuestionsOn(host, f, f.runtime, {
      ask: async () => "another answer",
      reply: dispatch.reply,
    }).enqueue({ subject, raw: f.raw }, openDelivery)

    expect(dispatch.sent).toEqual([
      {
        key: "the-first-key:v2",
        path: `/api/v2/comments/${messageId}/${route}`,
        input: expect.objectContaining({ body: "the saved answer" }),
      },
    ])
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
    await until("Dispatch to have the answer", () => dispatch.sent.length > 0)
    await killed.close()
    await cutOff

    await questionsOn(f.runtime).enqueue({ subject, raw: f.raw }, openDelivery)
    const [first, ...later] = dispatch.sent
    expect(first?.path).toBe(`/api/v2/comments/${messageId}/${route}`)
    expect(first?.key).toEndWith(":v2")
    expect(first?.input).toMatchObject({ body: "answer 1" })
    expect(later).toEqual([first as NonNullable<typeof first>])
    expect(asked).toBe(1)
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

test("the word that an edited command's result is not known goes out under one key also after a kill, and is told to the session where Dispatch refuses it for good", async () => {
  const f = await fixture("look at this")
  const { identity } = f
  await f.runtime.append([
    f.runtime.record("command-state", { identity, command: "/compact", state: "started" }),
  ])
  const dispatch = answersAtDispatch()
  dispatch.answers(new Error("Dispatch does not answer"))
  const cards: string[] = []
  const send = (runtime: ClaudeRecordRuntime) =>
    deliveryOn(runtime, claudeRouter(f, runtime, dispatch.reply, {}), dispatch.reply)
      .enqueue({ subject, raw: f.raw }, openDelivery)
      .catch(() => undefined)
  const killed = runtimeOn(f.records)
  const cutOff = send(killed)
  await until("the answer to be sent once", () => dispatch.sent.length > 0)
  await killed.close()
  await cutOff

  dispatch.answers(new DispatchServiceError("REPLY_FORBIDDEN", 403, "not this session's"))
  const next = runtimeOn(f.records, {
    tell: async (card) => {
      cards.push(card)
    },
  })
  const refused = send(next)
  await until("the session to be told", () => cards.length > 0)
  await next.close()
  await refused
  const body = expect.stringMatching(/^\/compact: .*not known/)
  const answer = { body, followUp: true, key: expect.any(String) }
  expect(dispatch.sent.length).toBeGreaterThan(1)
  expect(dispatch.sent).toEqual(dispatch.sent.map(() => answer))
  expect(new Set(dispatch.sent.map(({ key }) => key)).size).toBe(1)
  expect(cards).toEqual([expect.stringContaining("the outcome of this command")])
})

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
