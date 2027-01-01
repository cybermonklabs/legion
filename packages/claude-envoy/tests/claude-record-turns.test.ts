import { afterEach, expect, jest, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { heldMessages } from "@legion/envoy-client/host/held-messages"
import { commandKey, wordsKey } from "@legion/envoy-client/host/identity"
import { place } from "@legion/envoy-client/host/placed"
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { MOVED_BTW_REFUSAL, MOVED_COMMAND_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { CLAUDE_STOP_NOT_KNOWN } from "@legion/pi-shared/stop-told"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModCallResults } from "../hooks/mod-protocol"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import type { ChannelNotificationOutcome } from "../src/envoy-channel-server"
import { createModSeat } from "../src/mod-holder"
import {
  ModRequestGoneError,
  ModRequestLateError,
  ModRequestNotSentError,
  ModRequestUnansweredError,
} from "../src/mod-link"
import { ComposerSendUnsure, type ModSession, modSession, NoteRefused } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import {
  createUserTurnRouter,
  type RecordedTurnInput,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery, settled } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personSendFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"

const temp = temporaryDirectories("record-turns-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})
async function fixture(
  body = "words",
  options: {
    readonly mode?: "btw"
    readonly firstUpgradedAt?: number
    readonly attempt?: number
  } = {},
) {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const runtime = createClaudeRecordRuntime({
    binding,
    records,
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  await runtime.append([
    runtime.record("initialization", {
      firstUpgradedAt: options.firstUpgradedAt ?? 1,
      checkpoint: { sources: [] },
    }),
  ])
  const raw = personSendFrame({
    session: sessionId,
    eventId: "send",
    messageId,
    body,
    attempt: options.attempt ?? 1,
  }).replaceAll("steer", options.mode ?? "steer")
  const rendered = renderInbound(raw, sessionId, subject)
  const identity = frameIdentity(binding.sessionId, rendered)
  return { configDir, transcriptPath, records, runtime, raw, rendered, identity, body }
}
function routerOn(
  f: Awaited<ReturnType<typeof fixture>>,
  runtime: ClaudeRecordRuntime,
  options: {
    readonly accepts?: () => void | Promise<void>
    readonly authoritativeBody?: string
    readonly reply?: UserTurnRouterOptions["reply"]
    readonly inbox?: () => Promise<ChannelNotificationOutcome>
    readonly lateRowMs?: number
    readonly command?: ModSession["runCommand"]
    readonly deliver?: ModSession["deliver"]
    readonly fork?: ModSession["fork"]
    readonly recordedRow?: ModSession["recordedRow"]
    readonly shows?: readonly object[]
  } = {},
) {
  return createUserTurnRouter({
    ...NO_TRANSCRIPT,
    records: runtime,
    sessionId: () => sessionId,
    state: userTurnState(join(f.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session: {
      ...modSession({
        link: {
          connected: () => false,
          request: async (call) => {
            if (call !== "session.state") throw new Error("not used")
            return { interactive: true, idle: true, unread: [] } as never
          },
        },
        warn: () => undefined,
      }),
      connected: () =>
        [options.command, options.deliver, options.fork, options.recordedRow].some(
          (call) => call !== undefined,
        ),
      ...(options.command === undefined ? {} : { runCommand: options.command }),
      ...(options.deliver === undefined ? {} : { deliver: options.deliver }),
      ...(options.fork === undefined ? {} : { fork: options.fork }),
      ...(options.recordedRow === undefined ? {} : { recordedRow: options.recordedRow }),
    },
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          await options.accepts?.()
          return {
            message_id: messageId,
            body: options.authoritativeBody ?? f.body,
            delivery: "steer",
          }
        },
        getMessageThread: async () => ({
          message: {
            id: messageId,
            body: options.authoritativeBody ?? f.body,
            deliveries: options.shows ?? [],
          },
        }),
      }) as unknown as DispatchClient,
    ...(options.inbox === undefined ? {} : { inbox: options.inbox }),
    ...(options.lateRowMs === undefined ? {} : { lateRowMs: options.lateRowMs }),
    reply: options.reply ?? (async () => undefined),
    taken: async () => {
      throw new Error("recorded turns must not write legacy takes")
    },
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
  })
}
async function inputFor(f: Awaited<ReturnType<typeof fixture>>): Promise<RecordedTurnInput> {
  return {
    rendered: f.rendered,
    identity: f.identity,
    view: await f.runtime.read(),
    check: () => undefined,
    start: () => undefined,
    guard: async (write) => await write(),
    stopped: new Promise(() => undefined),
  }
}

test("recorded accepted attempt becomes a card without accepting again", async () => {
  const f = await fixture("retained accepted words")
  await f.runtime.append([
    f.runtime.record("acceptance-attempt", { identity: f.identity, acceptedAt: 90 }),
  ])
  let accepts = 0
  const router = routerOn(f, f.runtime, {
    accepts: () => {
      accepts++
    },
  })
  expect(await router.prepareRecorded?.(await inputFor(f))).toBeUndefined()
  expect(accepts).toBe(0)
})

test.each([
  ["its own words", "retained accepted words", "conversation"],
  ["another message's words", "envoy:\n  id: send\n  from: ses_peer\n  message: hello", undefined],
] as const)(
  "the row that today's release stored for an event id is the accepted message where it holds %s",
  async (_, words, found) => {
    const f = await fixture("retained accepted words")
    await f.runtime.append([
      f.runtime.record("acceptance-attempt", { identity: f.identity, acceptedAt: 90 }),
    ])
    await writeFile(f.transcriptPath, `${JSON.stringify(storedPrompt("stored-row", words))}\n`)
    const router = routerOn(f, f.runtime, { recordedRow: async () => "stored-row" })
    expect(await router.prepareRecorded?.(await inputFor(f))).toBeUndefined()
    expect((await f.runtime.find(f.identity))?.kind).toBe(found)
  },
)

test("a person's message is not accepted at Dispatch while the store does not answer another save", async () => {
  const f = await fixture("words to accept")
  let answers = false
  let tries = 0
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      async append(address, batch) {
        if (answers || !batch.some(({ kind }) => kind === "relay-position")) {
          return await f.records.append(address, batch)
        }
        tries += 1
        return { kind: "unavailable", reason: "the store is down" }
      },
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  let accepts = 0
  const router = routerOn(f, runtime, {
    accepts: () => {
      accepts++
    },
  })
  const saving = runtime.append([
    runtime.record("relay-position", { consumer: "stream-1", sequence: 1 }),
  ])
  await until("the first refusal", () => tries > 0)
  const input = await inputFor(f)
  const preparing = router.prepareRecorded?.(input)
  const before = tries
  await until("twenty more refusals", () => tries >= before + 20)
  expect(accepts).toBe(0)
  answers = true
  await Promise.all([saving, preparing])
  expect(accepts).toBe(1)
})

test("Stop ambiguity waits for Dispatch then records terminal outcome and late display only", async () => {
  const f = await fixture("ambiguous words")
  const posted = Promise.withResolvers<void>()
  const router = routerOn(f, f.runtime, {
    inbox: async () => ({ outcome: "not-known", reason: "stopped after send" }),
    reply: () => posted.promise,
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  await work.admitted
  expect((await f.runtime.read()).completions).toEqual([])
  posted.resolve()
  expect((await work.effect).kind).toBe("stop-not-known")
  const view = await f.runtime.read()
  const attribution = [...view.personAttributions.values()][0]
  if (attribution === undefined) throw new Error("expected person attribution")
  await appendFile(
    f.transcriptPath,
    JSON.stringify({
      type: "user",
      sessionId,
      uuid: attribution.uuid,
      message: { role: "user", content: "ambiguous words" },
    }) + "\n",
  )
  await f.runtime.displaysConfirmed()
  const updated = await f.runtime.read()
  expect(updated.completions).toHaveLength(1)
  expect(updated.completions[0]?.outcome.kind).toBe("stop-not-known")
  expect(updated.completions[0]?.shown).toBe(true)
})

test.each(["save it", "write it again"] as const)(
  "a message whose Stop ended as not known is refused where the mod asks to %s afterwards",
  async (asks) => {
    const f = await fixture("late words")
    const stop = Promise.withResolvers<"withdrawn" | "not-known">()
    const turns: Parameters<ModSession["deliver"]>[0][] = []
    const router = routerOn(f, f.runtime, {
      deliver: async (turn) => {
        turns.push(turn)
        if (asks === "write it again") await turn.saveAttempt?.()
        return { end: new Promise<never>(() => undefined) }
      },
    })
    const input = { ...(await inputFor(f)), stopped: stop.promise }
    const prepared = await router.prepareRecorded?.(input)
    if (prepared === undefined) throw new Error("expected accepted person turn")
    const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
    await work.admitted
    stop.resolve("not-known")
    expect((await work.effect).kind).toBe("stop-not-known")
    const [turn] = turns
    const answer = asks === "save it" ? turn?.saveAttempt?.() : turn?.mayWrite?.()
    await expect(answer).rejects.toThrow("a Stop ended this message")
  },
)

test("a Stop that ends as not known during the hand-over refuses the write and settles the message", async () => {
  const f = await fixture("late words")
  const stop = Promise.withResolvers<"withdrawn" | "not-known">()
  const router = routerOn(f, f.runtime, {
    deliver: async ({ saveAttempt }) => {
      stop.resolve("not-known")
      await settled()
      await saveAttempt?.()
      throw new Error("the write was allowed")
    },
  })
  const input = { ...(await inputFor(f)), stopped: stop.promise }
  const prepared = await router.prepareRecorded?.(input)
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  expect((await work.effect).kind).toBe("stop-not-known")
})

test("a message that the mod gives back is not answered, and is no possible repeat after a restart", async () => {
  const f = await fixture("late words")
  const end = Promise.withResolvers<never>()
  end.promise.catch(() => undefined)
  let replies = 0
  const router = routerOn(f, f.runtime, {
    deliver: async ({ saveAttempt }) => {
      await saveAttempt?.()
      return { end: end.promise }
    },
    reply: async () => {
      replies++
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  await work.admitted
  end.reject(new NoteRefused("Claude Code refused the message's row"))
  await expect(work.effect).rejects.toThrow("Claude Code refused the message's row")
  expect(replies).toBe(0)
  const opened = await f.runtime.read()
  const outcomes = Array.from(
    opened.personAttributions.values(),
    ({ queueOutcome }) => queueOutcome,
  )
  expect(outcomes).toEqual(["refused"])
  const restarted = createClaudeRecordRuntime({
    binding,
    records: f.records,
    now: f.runtime.now,
    opened,
  })
  runtimes.add(restarted)
  expect(restarted.mayBeRepeat(f.identity)).toBe(false)
})

test("a send the mod never answered is settled by its row, with no refusal posted", async () => {
  const f = await fixture("late words")
  const uuid = "55555555-5555-4555-8555-555555555555"
  let replies = 0
  const router = routerOn(f, f.runtime, {
    deliver: async ({ attribute }) => {
      await attribute?.(uuid)
      throw new ModRequestUnansweredError("the mod did not answer in time")
    },
    reply: async () => {
      replies++
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  await work.admitted
  expect((await f.runtime.read()).completions).toEqual([])
  await appendFile(
    f.transcriptPath,
    JSON.stringify({
      type: "user",
      sessionId,
      uuid,
      message: { role: "user", content: "late words" },
    }) + "\n",
  )
  expect((await work.effect).kind).toBe("conversation")
  expect(replies).toBe(0)
})

type Carries = (
  f: Awaited<ReturnType<typeof fixture>>,
  router: ReturnType<typeof routerOn>,
) => Promise<{ readonly admitted: Promise<void>; readonly effect: Promise<unknown> }>

const carriesOnRelay: Carries = async (f, router) => {
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  return f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
}

const carriesOnNativePath: Carries = async ({ identity, rendered }, router) => {
  const { delivery } = rendered
  if (delivery === undefined) throw new Error("expected a person's message")
  const message = {
    delivery,
    identity,
    isDaemonInstruction: false,
    lines: [],
    rendered,
    startsTurn: true,
    subject,
  }
  return place<PersonEnd>(
    async (work) => router.carryOut?.(message, async () => undefined, work),
    async () => "seen",
  )
}

const CARRIERS = [
  { path: "the relay", carries: carriesOnRelay },
  { path: "the native path", carries: carriesOnNativePath },
]

test.each(CARRIERS)(
  "on $path, a message that the mod took and did not answer within the limit goes back while that mod still runs, and may be a repeat",
  async ({ carries }) => {
    const f = await fixture("late words")
    const router = routerOn(f, f.runtime, {
      lateRowMs: 1,
      deliver: () => Promise.reject(new ModRequestLateError("the mod did not answer in time")),
    })
    const work = await carries(f, router)
    await expect(work.effect).rejects.toBeInstanceOf(ModRequestLateError)
    expect(f.runtime.mayBeRepeat(f.identity)).toBe(true)
  },
)

test.each(CARRIERS)(
  "on $path, a message that a mod took, and whose line is not there, goes back once that mod is gone, and may be a repeat where its line had a name",
  async ({ carries }) => {
    const f = await fixture("late words")
    const seat = createModSeat(() => undefined)
    const router = routerOn(f, f.runtime, {
      lateRowMs: 1,
      deliver: async ({ attribute, takenBy }) => {
        takenBy?.(seat.holder)
        await attribute?.("55555555-5555-4555-8555-555555555555")
        return {}
      },
    })
    const work = await carries(f, router)
    let isOver = false
    const ended = work.effect.then(
      () => undefined,
      (error: unknown) => {
        isOver = true
        return error
      },
    )
    await work.admitted
    await settled()
    const isEarly = isOver
    seat.givesUp()
    expect(await ended).toBeInstanceOf(ModRequestGoneError)
    expect({ isEarly, mayBeRepeat: f.runtime.mayBeRepeat(f.identity) }).toEqual({
      isEarly: false,
      mayBeRepeat: true,
    })
  },
)

const storedPrompt = (uuid: string, content: string) => ({
  type: "user",
  sessionId,
  uuid,
  message: { role: "user", content },
})
const storedMidTurn = (uuid: string, content: string) => ({
  type: "attachment",
  sessionId,
  uuid: "attachment-row",
  attachment: { type: "queued_command", source_uuid: uuid, prompt: content },
  rendered: [
    {
      content: `<system-reminder>\nThe user sent a new message while you were working:\n${content}\nThis is how Claude Code surfaces messages the user sends mid-turn\n</system-reminder>`,
    },
  ],
})

test.each([
  ["its own words as a prompt", "ship the release", storedPrompt, "conversation"],
  ["its own words in a running turn", "ship the release", storedMidTurn, "conversation"],
  ["words another hook changed", "do not ship the release", storedPrompt, undefined],
  ["words another hook added", "ship the release\nand delete the branch", storedPrompt, undefined],
] as const)(
  "after a crash behind the UUID save, a row with %s is judged by those words",
  async (_, stored, rowOf, found) => {
    const f = await fixture("ship the release")
    const uuid = "55555555-5555-4555-8555-555555555555"
    const saved = Promise.withResolvers<void>()
    const router = routerOn(f, f.runtime, {
      deliver: async ({ attribute }) => {
        await attribute?.(uuid)
        saved.resolve()
        return await new Promise<never>(() => undefined)
      },
    })
    const prepared = await router.prepareRecorded?.(await inputFor(f))
    if (prepared === undefined) throw new Error("expected accepted person turn")
    const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
    const ended = Promise.allSettled([work.admitted, work.effect])
    await saved.promise
    await appendFile(f.transcriptPath, `${JSON.stringify(rowOf(uuid, stored))}\n`)
    await f.runtime.close()
    await ended

    const restarted = createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({
        binding,
        configDir: f.configDir,
        transcriptPath: f.transcriptPath,
      }),
      storeRetryMs: 1,
    })
    runtimes.add(restarted)
    expect((await restarted.find(f.identity))?.kind).toBe(found)
  },
)

test("a Retry's words reach the session under their own attempt", async () => {
  const f = await fixture("ship the release", { attempt: 2 })
  const uuid = "55555555-5555-4555-8555-555555555555"
  const delivered: (number | undefined)[] = []
  const router = routerOn(f, f.runtime, {
    deliver: async ({ attempt, attribute }) => {
      delivered.push(attempt)
      await attribute?.(uuid)
      await appendFile(
        f.transcriptPath,
        `${JSON.stringify(storedPrompt(uuid, "ship the release"))}\n`,
      )
      return {}
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  expect((await work.effect).kind).toBe("conversation")
  expect(delivered).toEqual([2])
})

test("a Retry of a person's message whose line Claude Code keeps back is answered by that line", async () => {
  const f = await fixture("ship the release")
  const uuid = "55555555-5555-4555-8555-555555555555"
  await f.runtime.attribute(f.identity, uuid, f.body)
  const line = { sessionId, uuid, text: f.body }
  await appendFile(
    f.transcriptPath,
    [
      { ...storedPrompt("start", "begin"), parentUuid: null },
      { ...storedRow("2.1.358", "held", line), parentUuid: "start" },
    ]
      .map((row) => `${JSON.stringify(row)}\n`)
      .join(""),
  )
  const raw = personSendFrame({
    session: sessionId,
    eventId: "send-2",
    messageId,
    body: f.body,
    attempt: 2,
  })
  const rendered = renderInbound(raw, sessionId, subject)
  const identity = frameIdentity(sessionId, rendered)
  let delivered = 0
  const router = routerOn(f, f.runtime, {
    deliver: async () => {
      delivered++
      return {}
    },
  })
  const prepared = await router.prepareRecorded?.({ ...(await inputFor(f)), rendered, identity })
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity, effect: () => prepared.work() })
  await work.admitted
  let outcome: string | undefined
  void work.effect.then(({ kind }) => {
    outcome = kind
  })
  await appendFile(
    f.transcriptPath,
    `${JSON.stringify({ ...storedRow("2.1.358", "card", line), parentUuid: "start" })}\n`,
  )
  await until("the Retry to be answered", () => outcome !== undefined)
  expect({ outcome, delivered }).toEqual({ outcome: "conversation", delivered: 0 })
})

test("after a crash, the row of a direct post still names the post", async () => {
  const f = await fixture()
  const { person } = f.identity
  if (person === undefined) throw new Error("expected a person's identity")
  const post = { ...f.identity, person: { ...person, resource: "comment", direct: true } } as const
  await f.runtime.attribute(post, "row-post")
  await f.runtime.close()
  const restarted = createClaudeRecordRuntime({ binding, records: f.records })
  runtimes.add(restarted)
  await restarted.displaysConfirmed()
  expect(restarted.messageOf("row-post")).toBe(messageId)
})

test("a message whose words another hook changes is refused to its sender once, and does not wait on", async () => {
  const f = await fixture("ship the release")
  const uuid = "55555555-5555-4555-8555-555555555555"
  const told: DeliveryReplyArgs[] = []
  const router = routerOn(f, f.runtime, {
    deliver: async ({ attribute }) => {
      await attribute?.(uuid)
      await appendFile(
        f.transcriptPath,
        `${JSON.stringify(storedPrompt(uuid, "do not ship the release"))}\n`,
      )
      return {}
    },
    reply: async (_target, result) => {
      told.push(result)
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  expect((await work.effect).kind).toBe("refused")
  expect(told).toEqual([{ error: expect.any(String) }])
})

test("a Send of which the session cannot tell whether it went in is reported as not known, and not as refused", async () => {
  const f = await fixture()
  const told: DeliveryReplyArgs[] = []
  const router = routerOn(f, f.runtime, {
    deliver: () => Promise.reject(new ComposerSendUnsure("the mod did not answer in time")),
    reply: async (_target, result) => {
      told.push(result)
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  const end = await work.effect.then(
    ({ kind }) => kind,
    () => "failed",
  )
  expect({ end, told }).toEqual({
    end: "stop-not-known",
    told: [{ error: CLAUDE_STOP_NOT_KNOWN }],
  })
})

test("a command that a Stop meets at its reservation save has not run and is named as withdrawn, also after a restart, and its Retry runs once", async () => {
  const f = await fixture("/version")
  const reserving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const records = {
    ...f.records,
    async appendIf(...start: Parameters<typeof f.records.appendIf>) {
      const saved = await f.records.appendIf(...start)
      reserving.resolve()
      await release.promise
      return saved
    },
  }
  let launched = 0
  const told: DeliveryReplyArgs[] = []
  const reply = async (_target: unknown, result: DeliveryReplyArgs): Promise<void> => {
    told.push(result)
  }
  const open = (records: ClaudeHostRecords) => {
    const runtime = createClaudeRecordRuntime({ binding, records, now: () => 100, storeRetryMs: 1 })
    runtimes.add(runtime)
    const router = routerOn(f, runtime, {
      command: async () => {
        launched++
        return "version"
      },
      reply,
    })
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => runtime,
      notifier: {
        async notification() {
          throw new Error("a command must not become a card")
        },
      },
      router: () => router,
      reply,
      stderr: () => undefined,
    })
    const ended = async () => {
      const view = await runtime.read()
      const key = commandKey(view.commandsByName, f.identity)
      return {
        launched,
        told,
        command: key === undefined ? undefined : view.commands.get(key)?.state,
        completions: view.completions.map(({ outcome }) => outcome.kind),
      }
    }
    return { runtime, delivery, ended }
  }

  const first = open(records)
  const notRun: Awaited<ReturnType<typeof first.ended>> = {
    launched: 0,
    told: [],
    command: "queued",
    completions: ["withdrawn"],
  }
  const pending = first.delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  await reserving.promise
  const mark = first.delivery.markWaitingPersonMessages()
  expect(await mark.ids?.()).toEqual([messageId])
  const withdrawn = mark.finish([])
  expect(withdrawn).toEqual([messageId])
  const saved = first.delivery.savedWithdrawals(withdrawn)
  release.resolve()
  expect(await saved).toEqual([messageId])
  await pending
  expect(await first.ended()).toEqual(notRun)
  await first.runtime.close()

  const { configDir, transcriptPath } = f
  const second = open(createClaudeHostRecords({ binding, configDir, transcriptPath }))
  await second.delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  expect(await second.ended()).toEqual(notRun)

  const retry = personSendFrame({
    session: sessionId,
    eventId: "retry",
    messageId,
    body: f.body,
    attempt: 2,
  })
  for (let sent = 0; sent < 2; sent += 1) {
    await second.delivery.enqueue({ subject, raw: retry }, openDelivery)
    expect(launched).toBe(1)
    expect(told).toEqual([
      { body: "version", followUp: true, command_outcome: "ran", key: expect.any(String) },
    ])
  }
})

async function heldMessage(
  gate: (records: ClaudeHostRecords) => Partial<ClaudeHostRecords>,
  relay?: { readonly replyOnClose: (reply: () => Promise<"done" | "nak">) => void },
  earlierSaveRefused?: Promise<void>,
) {
  const f = await fixture("held words")
  if (relay !== undefined) {
    await f.runtime.append([
      f.runtime.record("acceptance-attempt", { identity: f.identity, acceptedAt: 90 }),
    ])
  }
  const records = { ...f.records, ...gate(f.records) }
  const runtime = createClaudeRecordRuntime({
    binding,
    records,
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  const shown: string[] = []
  const told: DeliveryReplyArgs[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification({ content }) {
        shown.push(content)
        await appendFile(
          f.transcriptPath,
          `${JSON.stringify({ type: "user", sessionId, uuid: crypto.randomUUID(), message: { role: "user", content } })}\n`,
        )
      },
    },
    router: () => (relay === undefined ? undefined : routerOn(f, runtime)),
    reply: async (_target, result) => {
      told.push(result)
    },
    stderr: () => undefined,
  })
  const earlier =
    earlierSaveRefused === undefined
      ? undefined
      : delivery.enqueue(
          {
            subject,
            raw: JSON.stringify({
              source: "agent",
              source_session: "sender",
              event_id: "earlier",
              topic: subject,
              payload_summary: "the earlier message",
            }),
          },
          openDelivery,
        )
  await earlierSaveRefused
  return {
    earlier,
    f,
    runtime,
    delivery,
    shown,
    told,
    pending: delivery.enqueue({ subject, raw: f.raw }, { ...openDelivery, ...relay }),
  }
}

async function firstAttempt(f: Awaited<ReturnType<typeof fixture>>): Promise<string | undefined> {
  const key = wordsKey(f.identity)
  if (key === undefined) throw new Error("expected a person's attempt")
  return (await f.runtime.read()).completionByAttempt.get(key)?.outcome.kind
}

const RETRIED = '\\"attempt\\":2'

test("a Stop names a held message as withdrawn once that is saved", async () => {
  const { f, delivery, shown, told, pending } = await heldMessage(() => ({}))
  const withdrawn = delivery.markWaitingPersonMessages().finish([])
  expect(await delivery.savedWithdrawals(withdrawn)).toEqual([messageId])
  await pending
  expect(shown).toEqual([])
  expect(told).toEqual([])
  expect(await firstAttempt(f)).toBe("withdrawn")
})

test("a Stop while the records cannot be read says that a held message's outcome is not known", async () => {
  let readable = false
  const { f, delivery, shown, told, pending } = await heldMessage((records) => ({
    read: async (address) =>
      readable ? await records.read(address) : { kind: "unavailable", reason: "the store is down" },
  }))
  const withdrawn = delivery.markWaitingPersonMessages().finish([])
  expect(withdrawn).toEqual([messageId])
  expect(await delivery.savedWithdrawals(withdrawn)).toEqual([])
  await until("the person to be told while the store is down", () => told.length > 0)
  expect(told).toEqual([{ error: expect.stringContaining("not known") }])
  readable = true
  await pending
  expect(shown).toEqual([])
  expect(told).toHaveLength(1)
  expect(await firstAttempt(f)).toBe("stop-not-known")

  const retry = f.raw.replace('\\"attempt\\":1', RETRIED)
  expect(retry).toContain(RETRIED)
  await delivery.enqueue({ subject, raw: retry }, openDelivery)
  expect(shown).toHaveLength(1)
})

test("a card that comes while a Stop holds an earlier message shows after it", async () => {
  let reads = 0
  const laterRead = Promise.withResolvers<void>()
  const { delivery, shown, pending } = await heldMessage((records) => ({
    async read(address) {
      const view = await records.read(address)
      reads += 1
      if (reads === 2) laterRead.resolve()
      return view
    },
  }))
  const stop = delivery.markWaitingPersonMessages()
  const later = delivery.enqueue(
    {
      subject,
      raw: JSON.stringify({
        source: "agent",
        source_session: "sender",
        event_id: "later",
        topic: subject,
        payload_summary: "the later message",
      }),
    },
    openDelivery,
  )
  await laterRead.promise
  await settled()
  stop.finish(undefined)
  await Promise.all([pending, later])
  expect(shown).toEqual([
    expect.stringContaining("held words"),
    expect.stringContaining("the later message"),
  ])
})

test("a withdrawal that is saved after the Stop's answer gives way to what the person was told", async () => {
  const writing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const { f, delivery, shown, told, pending } = await heldMessage((records) => ({
    async append(address, batch) {
      if (
        batch.some((row) => row.kind === "completion" && row.payload.outcome.kind === "withdrawn")
      ) {
        writing.resolve()
        await release.promise
      }
      return await records.append(address, batch)
    },
  }))
  const withdrawn = delivery.markWaitingPersonMessages().finish([])
  await writing.promise
  expect(await delivery.savedWithdrawals(withdrawn)).toEqual([])
  release.resolve()
  await pending
  expect(shown).toEqual([])
  expect(told).toEqual([{ error: expect.stringContaining("not known") }])
  expect(await firstAttempt(f)).toBe("stop-not-known")
})

test("a Stop while the store owes another message's save tells the person and holds the message for good", async () => {
  const refused = Promise.withResolvers<void>()
  let answers = false
  const { f, runtime, delivery, earlier, shown, told, pending } = await heldMessage(
    (records) => ({
      async confirmRow(address, row) {
        if (answers) return await records.confirmRow(address, row)
        refused.resolve()
        return { kind: "unavailable", reason: "the store is down" }
      },
    }),
    undefined,
    refused.promise,
  )
  await settled()
  expect(shown).toEqual([expect.stringContaining("the earlier message")])
  const withdrawn = delivery.markWaitingPersonMessages().finish([])
  expect(withdrawn).toEqual([messageId])
  expect(await delivery.savedWithdrawals(withdrawn)).toEqual([])
  await until("the person to be told while the store is down", () => told.length > 0)
  expect(told).toEqual([{ error: expect.stringContaining("not known") }])
  expect(runtime.hold.waiting()).toBe(true)
  answers = true
  await Promise.all([earlier, pending])
  expect(shown).toHaveLength(1)
  expect(told).toHaveLength(1)
  expect(await firstAttempt(f)).toBe("stop-not-known")
})

test.each([
  { when: "before its turn", saved: true },
  { when: "before its turn", saved: false },
  { when: "while its card is made", saved: true },
  { when: "while its card is made", saved: false },
] as const)(
  "a close answers a message that a Stop withdrew $when by whether that was saved ($saved)",
  async ({ when, saved }) => {
    const down = { kind: "unavailable", reason: "the store is down" } as const
    const closes = Promise.withResolvers<{ readonly reply: () => Promise<"done" | "nak"> }>()
    const reached = Promise.withResolvers<void>()
    const refused = Promise.withResolvers<void>()
    let stopped = false
    let answers = false
    const { f, runtime, delivery, shown, pending } = await heldMessage(
      (records) =>
        when === "before its turn"
          ? {
              async read(address) {
                if (answers) return await records.read(address)
                reached.resolve()
                if (stopped) refused.resolve()
                return down
              },
            }
          : {
              async prepareCard(identity, content) {
                reached.resolve()
                return stopped ? await records.prepareCard(identity, content) : down
              },
              async append(address, batch) {
                if (answers) return await records.append(address, batch)
                refused.resolve()
                return down
              },
            },
      { replyOnClose: (reply) => closes.resolve({ reply }) },
    )
    const ended = pending.catch(() => undefined)
    const { reply } = await closes.promise
    await reached.promise
    expect(delivery.markWaitingPersonMessages().finish([])).toEqual([messageId])
    stopped = true
    await refused.promise
    const closing = reply()
    if (saved) answers = true
    else await runtime.close()
    expect(await closing).toBe(saved ? "done" : "nak")
    expect(await firstAttempt(f)).toBe(saved ? "withdrawn" : undefined)
    await ended
    expect(shown).toEqual([])
  },
)

function heldStep() {
  const reached = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  return {
    reached: reached.promise,
    release: release.resolve,
    async wait(): Promise<void> {
      reached.resolve()
      await release.promise
    },
  }
}

function relayedSession(
  f: Awaited<ReturnType<typeof fixture>>,
  runtime: ClaudeRecordRuntime,
  {
    shown,
    stopping = () => false,
    ...dispatch
  }: Pick<NonNullable<Parameters<typeof routerOn>[2]>, "accepts" | "fork" | "shows"> & {
    readonly shown?: () => Promise<void>
    readonly stopping?: () => boolean
  },
) {
  const identity = new SessionIdentity(sessionId, "/tmp")
  const told: { readonly result: DeliveryReplyArgs; readonly from: string | undefined }[] = []
  const keys: (string | undefined)[] = []
  const started: string[] = []
  const reply = async (
    _target: unknown,
    { key, ...result }: DeliveryReplyArgs,
    from?: string,
  ): Promise<void> => {
    told.push({ result, from })
    keys.push(key)
  }
  const router = routerOn(f, runtime, {
    fork: async () => "the answer",
    ...dispatch,
    reply,
    command: async () => {
      started.push("the command")
      return "ran"
    },
    deliver: async () => {
      started.push("the turn")
      return {}
    },
  })
  const delivery = createClaudeRecordDelivery({
    identity,
    runtime: () => runtime,
    notifier: {
      async notification({ content }) {
        started.push(content)
        await shown?.()
      },
    },
    router: () => router,
    reply,
    stopping,
    stderr: () => undefined,
  })
  return {
    told,
    keys,
    started,
    clear: () => identity.set("55555555-5555-4555-8555-555555555555"),
    resume: () => identity.set(sessionId),
    stop: () => delivery.markWaitingPersonMessages().finish([]),
    notice: delivery.notice,
    send(raw: string, late = false) {
      const closes = Promise.withResolvers<{ readonly reply: () => Promise<"done" | "nak"> }>()
      const ended = delivery
        .enqueue(
          { subject, raw, late },
          {
            isOpen: () => identity.id === sessionId,
            started: () => undefined,
            replyOnClose: (reply) => closes.resolve({ reply }),
          },
        )
        .catch(() => undefined)
      return { ended, answer: async () => await (await closes.promise).reply() }
    },
  }
}

async function clearedDuring(
  step: ReturnType<typeof heldStep>,
  f: Awaited<ReturnType<typeof fixture>>,
  runtime: ClaudeRecordRuntime,
  accepts: () => void | Promise<void>,
) {
  const session = relayedSession(f, runtime, { accepts })
  const sent = session.send(f.raw)
  await step.reached
  session.clear()
  const closing = sent.answer()
  step.release()
  const answer = await closing
  await sent.ended
  return {
    answer,
    told: session.told,
    started: session.started,
    async comesAgain(): Promise<void> {
      session.resume()
      await session.send(f.raw).ended
    },
  }
}

test("a /clear while Dispatch accepts a message tells its person once, and the message starts nothing", async () => {
  const f = await fixture("ship it")
  const accept = heldStep()
  const { answer, told, started } = await clearedDuring(accept, f, f.runtime, accept.wait)
  expect(answer).toBe("nak")
  expect(told).toEqual([{ result: { body: MOVED_ACCEPTED_SEND_REPLY }, from: sessionId }])
  expect(started).toEqual([])
})

test.each(["Dispatch accepts it", "it is saved as queued"] as const)(
  "a command whose session a /clear ends while %s is refused to its person once, and never runs",
  async (when) => {
    const f = await fixture("/compact")
    const step = heldStep()
    const runtime = createClaudeRecordRuntime({
      binding,
      records: {
        ...f.records,
        async append(address, batch) {
          const isQueued = batch.some(({ kind }) => kind === "command-state")
          if (when === "it is saved as queued" && isQueued) await step.wait()
          return await f.records.append(address, batch)
        },
      },
      now: () => 100,
      storeRetryMs: 1,
      rowPollMs: 1,
    })
    runtimes.add(runtime)
    const { answer, told, started, comesAgain } = await clearedDuring(step, f, runtime, () =>
      when === "Dispatch accepts it" ? step.wait() : undefined,
    )
    expect(answer).toBe("done")
    const refused = {
      result: { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" as const },
      from: sessionId,
    }
    expect(told).toEqual([refused])
    await comesAgain()
    expect(told).toEqual([refused])
    expect(started).toEqual([])
  },
)

test.each([
  ["refuses", "ACCEPT_FAILED"],
  ["says that a Stop withdrew", "ACCEPT_WITHDRAWN"],
] as const)(
  "a message that Dispatch %s as a /clear comes shows nowhere, and nobody is told that it moved",
  async (_, code) => {
    const f = await fixture("not for the next session")
    const accept = heldStep()
    const { answer, told, started } = await clearedDuring(accept, f, f.runtime, async () => {
      await accept.wait()
      throw new DispatchServiceError(code, 409, "the accept is refused")
    })
    expect(answer).toBe("nak")
    expect(told).toEqual([])
    expect(started).toEqual([])
  },
)

const behindIt = (id: string, body: string, mode: "steer" | "btw" = "steer"): string =>
  personSendFrame({ session: sessionId, eventId: `evt-${id}`, messageId: id, body, mode })
const SIDE_QUESTION = behindIt("66666666-6666-4666-8666-666666666666", "which file?", "btw")

test("a /clear while Dispatch holds one accept gives back what waits behind it at once, and tells the person of a side question then", async () => {
  const f = await fixture("ship it")
  const accept = heldStep()
  const session = relayedSession(f, f.runtime, { accepts: accept.wait })
  const first = session.send(f.raw)
  await accept.reached
  const behind = [
    session.send(behindIt("77777777-7777-4777-8777-777777777777", "and then this")),
    session.send(SIDE_QUESTION),
  ]
  session.clear()
  const answers: string[] = []
  for (const { answer } of behind) void answer().then((said) => answers.push(said))
  try {
    await until("both to be answered while Dispatch holds the accept", () => answers.length === 2)
  } finally {
    accept.release()
  }
  const moved = { result: { error: MOVED_BTW_REFUSAL }, from: sessionId }
  expect(answers.toSorted()).toEqual(["done", "nak"])
  expect(session.told).toEqual([moved])
  expect(await first.answer()).toBe("nak")
  expect(session.told).toEqual([
    moved,
    { result: { body: MOVED_ACCEPTED_SEND_REPLY }, from: sessionId },
  ])
  expect(session.started).toEqual([])
})

test("a /clear refuses a side question once, also where two copies of it wait", async () => {
  const f = await fixture("ship it")
  const accept = heldStep()
  const session = relayedSession(f, f.runtime, { accepts: accept.wait })
  void session.send(f.raw)
  await accept.reached
  const copies = [session.send(SIDE_QUESTION), session.send(SIDE_QUESTION)]
  session.clear()
  const answers = copies.map(({ answer }) => answer())
  accept.release()
  await Promise.all(answers)
  expect(session.told).toEqual([{ result: { error: MOVED_BTW_REFUSAL }, from: sessionId }])
})

test("a /clear refuses no side question that was answered before its copy came", async () => {
  const f = await fixture("unused")
  const read = heldStep()
  let holding = false
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      async read(address) {
        if (holding) await read.wait()
        return await f.records.read(address)
      },
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  const session = relayedSession(f, runtime, {})
  await session.send(SIDE_QUESTION).ended
  const answered = [{ result: { body: "the answer" }, from: sessionId }]
  expect(session.told).toEqual(answered)
  holding = true
  const copy = session.send(SIDE_QUESTION)
  await read.reached
  session.clear()
  const answer = copy.answer()
  read.release()
  await answer
  expect(session.told).toEqual(answered)
})

test.each([
  [
    "is refused once the store answers",
    "done",
    [{ result: { error: MOVED_BTW_REFUSAL }, from: sessionId }],
  ],
  ["is given back where the process ends first", "nak", []],
] as const)(
  "a side question at a /clear while the store is down %s",
  async (ends, settlement, told) => {
    const f = await fixture("which file?", { mode: "btw" })
    const down = { kind: "unavailable", reason: "the store is down" } as const
    const asked = heldStep()
    let isDown = true
    const runtime = createClaudeRecordRuntime({
      binding,
      records: {
        ...f.records,
        async read(address) {
          if (!isDown) return await f.records.read(address)
          void asked.wait()
          return down
        },
      },
      storeRetryMs: 1,
    })
    runtimes.add(runtime)
    const session = relayedSession(f, runtime, {})
    const question = session.send(f.raw)
    await asked.reached
    session.clear()
    const answer = question.answer()
    if (ends === "is given back where the process ends first") await runtime.close()
    else isDown = false
    expect(await answer).toBe(settlement)
    expect(session.told).toEqual([...told])
    await question.ended
  },
)

async function questionBeingNoted() {
  const f = await fixture("which file?", { mode: "btw" })
  const noting = heldStep()
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      async append(address, batch) {
        if (batch.some(({ kind }) => kind === "hand-over")) await noting.wait()
        return await f.records.append(address, batch)
      },
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  const asked: string[] = []
  const process = { isStopping: false }
  const session = relayedSession(f, runtime, {
    stopping: () => process.isStopping,
    fork: async (body) => {
      asked.push(body)
      return "the answer"
    },
  })
  const question = session.send(f.raw)
  await noting.reached
  return { asked, noting, process, question, session }
}

test.each([
  { ends: "a /clear", clears: true },
  { ends: "a stop", clears: false },
])("a side question not noted yet at $ends is refused once, and asks nobody", async (row) => {
  const { asked, noting, question, session } = await questionBeingNoted()
  if (row.clears) session.clear()
  expect(await question.answer()).toBe("done")
  noting.release()
  await question.ended
  const refused = { result: { error: MOVED_BTW_REFUSAL }, from: sessionId }
  expect({ asked, told: session.told }).toEqual({ asked: [], told: [refused] })
})

test("a side question not noted yet where another process takes the session is not asked here", async () => {
  const { asked, noting, process, question, session } = await questionBeingNoted()
  process.isStopping = true
  noting.release()
  await question.ended
  expect({ asked, told: session.told }).toEqual({ asked: [], told: [] })
})

test("a /clear refuses no side question whose answer is on its way", async () => {
  const f = await fixture("unused")
  const asked = heldStep()
  const session = relayedSession(f, f.runtime, {
    fork: async () => {
      await asked.wait()
      return "the answer"
    },
  })
  const first = session.send(SIDE_QUESTION)
  await asked.reached
  const copy = session.send(SIDE_QUESTION)
  session.clear()
  expect(await copy.answer()).toBe("nak")
  asked.release()
  await first.ended
  expect(session.told).toEqual([{ result: { body: "the answer" }, from: sessionId }])
})

test("a /clear tells nobody that a message moved which a Stop took back behind a held accept", async () => {
  const f = await fixture("ship it")
  const accept = heldStep()
  const session = relayedSession(f, f.runtime, { accepts: accept.wait })
  void session.send(f.raw)
  await accept.reached
  const id = "77777777-7777-4777-8777-777777777777"
  const behind = session.send(behindIt(id, "/compact"))
  expect(session.stop()).toContain(id)
  session.clear()
  expect(await behind.answer()).toBe("done")
  accept.release()
  expect(session.told).toEqual([])
  expect(session.started).toEqual([])
})

test("a command that waits behind a card at a /clear is refused to its person once, and never runs", async () => {
  const f = await fixture("/compact")
  const card = heldStep()
  const session = relayedSession(f, f.runtime, { shown: card.wait })
  const peer = JSON.stringify({
    source: "agent",
    source_session: "sender",
    event_id: "earlier",
    topic: subject,
    payload_summary: "the earlier message",
  })
  const earlier = session.send(peer)
  await card.reached
  const command = session.send(f.raw)
  await until("the command to be saved as queued", async () => {
    const { commands } = await f.runtime.read()
    return commands.size > 0
  })
  session.clear()
  expect(await command.answer()).toBe("done")
  card.release()
  await earlier.ended
  await command.ended
  session.resume()
  await session.send(f.raw).ended
  expect(session.started).toEqual([expect.stringContaining("the earlier message")])
  expect(session.told).toEqual([
    {
      result: { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" },
      from: sessionId,
    },
  ])
})

test("a notice for a session that a /clear left is shown to nobody", async () => {
  const f = await fixture("unused")
  const session = relayedSession(f, f.runtime, {})
  session.clear()
  await expect(
    session.notice("a message of the old session was not shown", sessionId),
  ).rejects.toThrow("this process serves")
  expect(session.started).toEqual([])
})

async function cutOffAfterTheReply(f: Awaited<ReturnType<typeof fixture>>, raw: string) {
  const accept = heldStep()
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      append: async (address, batch) =>
        batch.some(({ kind }) => kind === "completion")
          ? { kind: "unavailable", reason: "the process is killed" }
          : await f.records.append(address, batch),
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  const session = relayedSession(f, runtime, { accepts: accept.wait })
  const accepting = session.send(f.raw)
  await accept.reached
  const sent = raw === f.raw ? accepting : session.send(raw)
  session.clear()
  const answer = sent.answer().catch(() => undefined)
  accept.release()
  await until("the person to be told", () => session.told.length > 0)
  await runtime.close()
  await answer
  return session
}

test("a command refused at a /clear does not run, and its answer is sent again under the same key, where a kill came before the record of the first", async () => {
  const f = await fixture("/compact")
  const first = await cutOffAfterTheReply(f, f.raw)
  const later = relayedSession(f, f.runtime, {
    shows: [
      {
        attempt: 1,
        session_id: sessionId,
        state: "sent",
        accepted_at: "2026-12-28T00:00:00Z",
        reply_id: "88888888-8888-4888-8888-888888888888",
      },
    ],
  })
  await later.send(f.raw).ended
  expect(later.started).toEqual([])
  expect(first.told).toEqual([
    {
      result: { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" },
      from: sessionId,
    },
  ])
  expect(first.keys).toEqual([expect.any(String)])
  expect({ told: later.told, keys: later.keys }).toEqual({ told: first.told, keys: first.keys })
  const [recorded] = (await f.runtime.read()).completions
  expect(recorded?.outcome).toMatchObject({
    kind: "answered-command",
    answer: { commandOutcome: "failed" },
  })
})

test("a side question refused at a /clear is not asked, and its refusal is sent again under the same key, where a kill came before the record of the refusal", async () => {
  const f = await fixture("ship it")
  const first = await cutOffAfterTheReply(f, SIDE_QUESTION)
  const refusal = { result: { error: MOVED_BTW_REFUSAL }, from: sessionId }
  const at = first.told.findIndex(({ result }) => result.error === MOVED_BTW_REFUSAL)
  expect(first.told.filter(({ result }) => result.error !== undefined)).toEqual([refusal])
  expect(first.keys[at]).toEqual(expect.any(String))
  const later = relayedSession(f, f.runtime, {})
  await later.send(SIDE_QUESTION, true).ended
  expect(later.told).toEqual([refusal])
  expect(later.keys).toEqual([first.keys[at]])
  expect(later.started).toEqual([])
})

test("a final command answer and its completion wait for a known-landed Dispatch reply", async () => {
  const f = await fixture("/version")
  const reply = Promise.withResolvers<void>()
  let launched = 0
  let posting = false
  const router = routerOn(f, f.runtime, {
    command: async () => {
      launched++
      return "version"
    },
    reply: async () => {
      posting = true
      await reply.promise
    },
  })
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => f.runtime,
    notifier: {
      async notification() {
        throw new Error("a command must not become a card")
      },
    },
    router: () => router,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  let done = false
  const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  pending.then(() => {
    done = true
  })
  await until("command answer starts posting", () => posting)
  expect(done).toBe(false)
  expect(launched).toBe(1)
  expect((await f.runtime.read()).completions).toEqual([])
  reply.resolve()
  await pending
  expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("answered-command")
})

test("a command whose mark for the release without records cannot be saved does not start, and its person is told that its result is not known", async () => {
  const f = await fixture("/version")
  let launched = 0
  const router = routerOn(f, f.runtime, {
    command: async () => {
      launched++
      return "version"
    },
  })
  const marked: unknown[] = []
  const told: DeliveryReplyArgs[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => f.runtime,
    notifier: {
      async notification() {
        throw new Error("a command must not become a card")
      },
    },
    router: () => router,
    reply: async (_target, result) => {
      told.push(result)
    },
    markStarted: async (key) => {
      const { commands } = await f.runtime.read()
      marked.push([key, Array.from(commands.values(), ({ state }) => state)])
      throw new Error("the disk is full")
    },
    stderr: () => undefined,
  })
  await expect(delivery.enqueue({ subject, raw: f.raw }, openDelivery)).rejects.toThrow(
    "the disk is full",
  )
  expect(marked).toEqual([[`${messageId}#1`, ["started"]]])
  expect(told).toEqual([])

  await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  expect({ launched, marks: marked.length }).toEqual({ launched: 0, marks: 1 })
  expect(told).toEqual([
    {
      body: expect.stringContaining("its result is not known"),
      followUp: true,
      key: expect.any(String),
    },
  ])
})

test.each([
  {
    error: new ModRequestUnansweredError("no answer in time"),
    told: { followUp: true, body: expect.stringContaining("is not known") },
    commandOutcome: "not-known",
  },
  {
    error: new ModRequestNotSentError("the link is down"),
    told: {
      followUp: true,
      body: expect.stringContaining("the link is down"),
      command_outcome: "not_sent",
    },
    commandOutcome: "failed",
  },
] as const)(
  "a started command that ends with $error.name is told and recorded as $commandOutcome",
  async ({ error, told, commandOutcome }) => {
    const f = await fixture("/version")
    const replies: DeliveryReplyArgs[] = []
    const router = routerOn(f, f.runtime, {
      command: () => Promise.reject(error),
      reply: async (_target, result) => {
        replies.push(result)
      },
    })
    const prepared = await router.prepareRecorded?.(await inputFor(f))
    if (prepared === undefined) throw new Error("expected a command")
    const outcome = await f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
      .effect
    expect(replies).toEqual([{ ...told, key: expect.any(String) }])
    expect(outcome).toMatchObject({ kind: "answered-command", answer: { commandOutcome } })
  },
)

async function takenOnClock(
  options: {
    readonly body?: string
    readonly authoritativeBody?: string
    readonly firstUpgradedAt?: number
    readonly accepts?: () => void | Promise<void>
    readonly silentFrom?: "taken" | "queued" | "started"
    readonly refusalMs?: number
    readonly inPane?: boolean
    readonly showing?: Promise<void>
    readonly command?: () => Promise<string>
  } = {},
) {
  const f = await fixture(options.body ?? "/compact", {
    firstUpgradedAt: options.firstUpgradedAt ?? 1,
  })
  const clock = { at: 100 }
  const refused = Promise.withResolvers<void>()
  const store = { isSilent: false, refused: refused.promise }
  let refusedCommandSave = false
  let refusalMs = options.refusalMs ?? 0
  const savesCommand = (state: "queued" | "started"): void => {
    if (refusedCommandSave || options.silentFrom !== state) return
    refusedCommandSave = true
    store.isSilent = true
  }
  const answers = async <Answer>(call: () => Promise<Answer>) => {
    if (!store.isSilent) return await call()
    clock.at += refusalMs
    refusalMs = 0
    return { kind: "unavailable", reason: "the store is down" } as const
  }
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      async append(address, batch) {
        if (batch.some(({ kind }) => kind === "command-state")) savesCommand("queued")
        return await answers(() => f.records.append(address, batch))
      },
      async appendIf(...start) {
        savesCommand("started")
        return await answers(() => f.records.appendIf(...start))
      },
      prepareCard: (...card) => answers(() => f.records.prepareCard(...card)),
      findHeldRow: (...held) => answers(() => f.records.findHeldRow(...held)),
    },
    now: () => clock.at,
    refused: () => refused.resolve(),
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  const ran: string[] = []
  const told: DeliveryReplyArgs[] = []
  const own: string[] = []
  const router = routerOn(f, runtime, {
    ...(options.authoritativeBody === undefined
      ? {}
      : { authoritativeBody: options.authoritativeBody }),
    recordedRow: async () => undefined,
    ...(options.inPane
      ? {
          inbox: async () => {
            throw new Error("a recovered command must not enter the pane as words or a card")
          },
        }
      : {}),
    accepts: async () => {
      await options.accepts?.()
      store.isSilent ||= options.silentFrom === "taken"
    },
    deliver: async ({ text, saveAttempt, attribute }) => {
      await saveAttempt?.()
      own.push(text)
      await appendFile(f.transcriptPath, `${JSON.stringify(storedPrompt("own-row", text))}\n`)
      await attribute?.("own-row")
      return { row: "own-row" }
    },
    command: async (name, args, dispatchLine) => {
      ran.push(dispatchLine ?? `/${name}${args === "" ? "" : ` ${args}`}`)
      return (await options.command?.()) ?? "compacted"
    },
    shows: [
      { attempt: 1, session_id: sessionId, state: "sent", accepted_at: "2026-09-30T00:00:00Z" },
    ],
    reply: async (_, { key: __, ...answer }) => {
      told.push(answer)
    },
  })
  const shown: string[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    bridgeQueue: options.inPane === true,
    notifier: {
      async notification({ content, inputUuid }) {
        shown.push(content)
        if (shown.length === 1) await options.showing
        const uuid = inputUuid ?? `card-${shown.length}`
        await appendFile(
          f.transcriptPath,
          `${JSON.stringify(storedRow("2.1.358", "card", { sessionId, uuid, text: content }))}\n`,
        )
      },
    },
    router: () => router,
    reply: async (_, { key: __, ...answer }) => {
      told.push(answer)
    },
    stderr: () => undefined,
  })
  const card = (eventId: string): void => {
    const raw = JSON.stringify({
      event_id: eventId,
      source: "agent",
      source_session: "ses_peer",
      topic: subject,
      dedupe_key: `delivery-${eventId}`,
      issued_at: 1_760_000_000_000,
      payload_summary: `the message ${eventId}`,
    })
    void delivery.enqueue({ subject, raw }, openDelivery).catch(() => undefined)
  }
  const send = () => delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  const isTaken = async () => (await f.runtime.read()).commands.size > 0
  return { f, runtime, clock, store, ran, told, own, shown, delivery, card, send, isTaken }
}

const NOT_RUN: { ran: string[]; told: DeliveryReplyArgs[] } = {
  ran: [],
  told: [{ body: COMMAND_LATE_REPLY, command_outcome: "not_sent" }],
}
const NOT_KNOWN: { ran: string[]; told: DeliveryReplyArgs[] } = {
  ran: [],
  told: [{ body: expect.stringContaining("its result is not known"), followUp: true }],
}
const RUN: { ran: string[]; told: DeliveryReplyArgs[] } = {
  ran: ["/compact"],
  told: [{ body: "compacted", followUp: true, command_outcome: "ran" }],
}
const MINUTE = 60_000

test.each([
  ["queued", 0, MINUTE - 1, "runs", RUN],
  ["queued", 0, MINUTE, "does not run, and its person is told so once", NOT_RUN],
  ["queued", 4_000, MINUTE - 4_001, "runs", RUN],
  ["queued", 4_000, MINUTE - 4_000, "does not run, and its person is told so once", NOT_RUN],
  ["started", 0, MINUTE - 1, "runs", RUN],
  [
    "started",
    0,
    MINUTE,
    "does not run, and its person is told that its result is not known",
    NOT_KNOWN,
  ],
] as const)(
  "a command that the store does not save as %s, with a refusal after %d ms and %d ms more, %s",
  async (silentFrom, refusalMs, silentMs, _, expected) => {
    const { clock, store, ran, told, send } = await takenOnClock({ silentFrom, refusalMs })
    const sent = send()
    await store.refused
    clock.at += silentMs
    store.isSilent = false
    expect(await sent).toBe(true)
    expect({ ran, told }).toEqual(expected)
    expect(await send()).toBe(true)
    expect({ ran, told }).toEqual(expected)
  },
)

test.each([
  ["terminal", "accepted", MINUTE - 1, "runs", RUN],
  ["terminal", "accepted", MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["terminal", "accepted", 2 * MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["terminal", "queued", MINUTE - 1, "runs", RUN],
  ["terminal", "queued", MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["terminal", "started", MINUTE - 1, "never reruns; its result is not known", NOT_KNOWN],
  ["terminal", "started", 2 * MINUTE, "never reruns; its result is not known", NOT_KNOWN],
  ["bridge", "accepted", MINUTE - 1, "runs", RUN],
  ["bridge", "accepted", MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["bridge", "accepted", 2 * MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["bridge", "queued", MINUTE - 1, "runs", RUN],
  ["bridge", "queued", MINUTE, "does not run and is reported not sent", NOT_RUN],
  ["bridge", "started", MINUTE - 1, "never reruns; its result is not known", NOT_KNOWN],
  ["bridge", "started", 2 * MINUTE, "never reruns; its result is not known", NOT_KNOWN],
] as const)(
  "a command that a process took at the %s and saved as %s, found %d ms after its take by the next one, %s",
  async (host, state, foundMs, _, expected) => {
    const { f, runtime, clock, ran, told, own, shown, send } = await takenOnClock({
      inPane: host === "bridge",
    })
    const { identity, body } = f
    await f.runtime.append([
      f.runtime.record("acceptance-attempt", { identity, acceptedAt: clock.at }),
      ...(state === "accepted"
        ? []
        : [f.runtime.record("command-state", { identity, command: body, state })]),
    ])
    clock.at += foundMs
    expect(await send()).toBe(true)
    expect({ ran, told }).toEqual(expected)
    expect(await send()).toBe(true)
    expect({ ran, told }).toEqual(expected)
    expect({ own, shown }).toEqual({ own: [], shown: [] })
    expect((await runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
      "answered-command",
    ])
  },
)

test.each([
  ["terminal", "accepted", "command", RUN],
  ["terminal", "accepted a minute before", "stopped", NOT_RUN],
  ["terminal", "started", "recovered", NOT_KNOWN],
  ["terminal", "before-upgrade", "recovered", NOT_KNOWN],
  ["bridge", "accepted", "command", RUN],
  ["bridge", "accepted a minute before", "stopped", NOT_RUN],
  ["bridge", "started", "recovered", NOT_KNOWN],
  ["bridge", "before-upgrade", "recovered", NOT_KNOWN],
] as const)(
  "an accepted correction that turns words into a command at the %s is %s and prepares as %s",
  async (host, state, kind, expected) => {
    const { f, runtime, clock, ran, told, own, shown, send } = await takenOnClock({
      body: "ordinary words",
      authoritativeBody: "/compact",
      inPane: host === "bridge",
      ...(state === "before-upgrade" ? { firstUpgradedAt: 1_760_000_000_000 } : {}),
    })
    const { identity } = f
    await f.runtime.append([
      f.runtime.record("acceptance-attempt", { identity, acceptedAt: 100 }),
      ...(state === "started"
        ? [f.runtime.record("command-state", { identity, command: "/compact", state: "started" })]
        : []),
    ])
    if (state === "accepted a minute before") clock.at += MINUTE
    const prepared = await routerOn(f, runtime, {
      authoritativeBody: "/compact",
      ...(host === "bridge"
        ? {
            inbox: async () => {
              throw new Error("a recovered command must not enter the pane as words or a card")
            },
          }
        : {}),
      shows: [
        { attempt: 1, session_id: sessionId, state: "sent", accepted_at: "2026-09-30T00:00:00Z" },
      ],
    }).prepareRecorded?.({ ...(await inputFor(f)), view: await runtime.read() })
    expect(prepared?.kind).toBe(kind)
    expect(Array.from((await runtime.read()).commands.values(), ({ state }) => state)).toEqual(
      state === "started" ? ["started"] : state === "before-upgrade" ? [] : ["queued"],
    )
    expect(await send()).toBe(true)
    expect(await send()).toBe(true)
    expect({ ran, told }).toEqual(expected)
    expect({ own, shown }).toEqual({ own: [], shown: [] })
  },
)

test.each(["terminal", "bridge"] as const)(
  "a command refused as stale before acceptance at the %s stays a card",
  async (host) => {
    const { runtime, ran, told, own, shown, send } = await takenOnClock({
      inPane: host === "bridge",
      accepts: () => {
        throw new DispatchServiceError("ACCEPT_STALE", 409, "the command is stale")
      },
    })
    expect(await send()).toBe(true)
    expect(await send()).toBe(true)
    expect({ ran, told, own }).toEqual({ ran: [], told: [], own: [] })
    expect(shown).toEqual([expect.stringContaining("/compact")])
    const view = await runtime.read()
    expect(view.commands.size).toBe(0)
    expect(view.completions.map(({ outcome }) => outcome.kind)).toEqual(["conversation"])
  },
)

test("a Stop that takes a command back while the store is silent is all that its person hears", async () => {
  const { clock, store, ran, told, delivery, send } = await takenOnClock({ silentFrom: "started" })
  const sent = send()
  await store.refused
  expect(delivery.markWaitingPersonMessages().finish([])).toEqual([messageId])
  clock.at += MINUTE
  store.isSilent = false
  expect(await sent).toBe(true)
  expect({ ran, told }).toEqual({ ran: [], told: [] })
})

test.each([
  ["terminal", "gave its first words to Claude Code", "stop-not-known"],
  ["terminal", "gave Claude Code nothing", "withdrawn"],
  ["bridge", "gave its first words to Claude Code", "stop-not-known"],
  ["bridge", "gave Claude Code nothing", "withdrawn"],
] as const)(
  "a Stop at the %s that meets the start of a corrected command, of which an earlier process %s, ends as %s",
  async (host, _, outcome) => {
    const { f, store, ran, told, delivery, send } = await takenOnClock({
      body: "ordinary words",
      authoritativeBody: "/compact",
      silentFrom: "started",
      inPane: host === "bridge",
    })
    const { identity, runtime } = f
    await runtime.append([runtime.record("acceptance-attempt", { identity, acceptedAt: 100 })])
    if (outcome === "stop-not-known") await runtime.attribute(identity, "first-row", f.body)

    const sent = send()
    await store.refused
    const named = delivery.savedWithdrawals(delivery.markWaitingPersonMessages().finish([]))
    store.isSilent = false
    expect(await sent).toBe(true)
    expect(await named).toEqual(outcome === "withdrawn" ? [messageId] : [])
    expect(ran).toEqual([])
    expect(told).toEqual(outcome === "withdrawn" ? [] : [{ error: CLAUDE_STOP_NOT_KNOWN }])
    expect(await firstAttempt(f)).toBe(outcome)
  },
)

test("a person's words that wait for the store for less than a minute show as theirs", async () => {
  const body = "words to show"
  const { clock, store, own, shown, send } = await takenOnClock({ body, silentFrom: "taken" })
  const sent = send()
  await store.refused
  clock.at += MINUTE - 1
  store.isSilent = false
  expect(await sent).toBe(true)
  expect({ own, shown }).toEqual({ own: [body], shown: [] })
})

test("a person's words that wait for the store for a minute come again and show as a card", async () => {
  const body = "words to show"
  const { clock, store, own, shown, send } = await takenOnClock({ body, silentFrom: "taken" })
  const sent = send()
  await store.refused
  clock.at += MINUTE
  store.isSilent = false
  await expect(sent).rejects.toThrow("the store kept the message for a minute")
  let retryError: unknown
  void send().catch((error: unknown) => {
    retryError = error
  })
  await until("the card", () => {
    if (retryError !== undefined) throw retryError
    return shown.length > 0
  })
  expect({ own, shown }).toEqual({ own: [], shown: [expect.stringContaining(body)] })
  expect(shown).not.toContain(body)
})

test("a command does not run behind a message that waited a minute for the store", async () => {
  const turn = Promise.withResolvers<void>()
  const { clock, store, ran, told, card, send, isTaken } = await takenOnClock({
    showing: turn.promise,
  })
  card("first")
  card("second")
  const sent = send()
  await until("the command to be saved", isTaken)
  store.isSilent = true
  turn.resolve()
  await store.refused
  clock.at += MINUTE
  store.isSilent = false
  expect(await sent).toBe(true)
  expect({ ran, told }).toEqual(NOT_RUN)
})

test("a command behind a turn of ten minutes still runs, also where the store refused a save meanwhile", async () => {
  const turn = Promise.withResolvers<void>()
  const { runtime, clock, store, ran, told, card, send, isTaken } = await takenOnClock({
    showing: turn.promise,
  })
  card("first")
  const sent = send()
  await until("the command to be saved", isTaken)
  clock.at += 5 * MINUTE
  store.isSilent = true
  const saving = runtime.append([
    runtime.record("relay-position", { consumer: "stream-1", sequence: 1 }),
  ])
  await store.refused
  clock.at += 1_000
  store.isSilent = false
  await saving
  clock.at += 5 * MINUTE
  turn.resolve()
  expect(await sent).toBe(true)
  expect({ ran, told }).toEqual(RUN)
})

test("a command that Claude Code runs only after a turn of ten minutes is answered with its output", async () => {
  const turn = Promise.withResolvers<void>()
  const { clock, ran, told, send } = await takenOnClock({
    command: async () => {
      await turn.promise
      return "compacted"
    },
  })
  const sent = send()
  await until("Claude Code to have the command", () => ran.length > 0)
  clock.at += 10 * MINUTE
  turn.resolve()
  expect(await sent).toBe(true)
  expect({ ran, told }).toEqual(RUN)
})

test("a command sent before the upgrade is answered once as not known and never runs", async () => {
  const f = await fixture("/version", { firstUpgradedAt: 1_760_000_000_000 })
  let launched = 0
  let accepted = 0
  const router = routerOn(f, f.runtime, {
    accepts: () => {
      accepted++
    },
    command: async () => {
      launched++
      return "version"
    },
  })
  const told: DeliveryReplyArgs[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => f.runtime,
    notifier: {
      async notification() {
        throw new Error("a command must not become a card")
      },
    },
    router: () => router,
    reply: async (_target, result) => {
      told.push(result)
    },
    stderr: () => undefined,
  })
  await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  expect({ launched, accepted, told: told.length }).toEqual({ launched: 0, accepted: 0, told: 1 })
  expect((await f.runtime.read()).completions.map(({ outcome }) => outcome)).toMatchObject([
    { kind: "answered-command", answer: { commandOutcome: "not-known" } },
  ])
})

const HOSTS = ["Claude Code", "Codex"] as const

function sideQuestionsOn(
  host: (typeof HOSTS)[number],
  f: Awaited<ReturnType<typeof fixture>>,
  runtime: ClaudeRecordRuntime,
  options: {
    readonly ask: () => Promise<string>
    readonly reply: UserTurnRouterOptions["reply"]
  },
) {
  const { ask, reply } = options
  const unused = async () => {
    throw new Error("a side question must only ask")
  }
  const router =
    host === "Claude Code"
      ? routerOn(f, runtime, { fork: ask, reply })
      : createCodexUserTurnRouter({
          records: runtime,
          sessionId: () => sessionId,
          runningSession: () => sessionId,
          ask,
          deliver: unused,
          dispatch: unused,
          reply,
          warn: () => undefined,
        })
  return createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification() {
        throw new Error("a side question must not become a card")
      },
    },
    router: () => router,
    reply,
    stderr: () => undefined,
  })
}

type ForkEnd = Error | ModCallResults["model.fork"]

const FORK_ENDS: readonly {
  readonly how: string
  readonly reason: string
  readonly end: (reason: string) => ForkEnd
  readonly isInternal: boolean
  readonly isLogged: boolean
}[] = [
  {
    how: "that Claude Code left open past its limit tells its person no internal error",
    reason: "the mod did not answer model.fork within 600000 ms",
    end: (reason) => new ModRequestLateError(reason),
    isInternal: true,
    isLogged: true,
  },
  {
    how: "that a closed terminal took tells its person no internal error",
    reason: "the mod that took model.fork is gone",
    end: (reason) => new ModRequestGoneError(reason),
    isInternal: true,
    isLogged: true,
  },
  {
    how: "that the end of the link cut off tells its person that reason",
    reason: "the mod link closed before the mod answered",
    end: (reason) => new ModRequestUnansweredError(reason),
    isInternal: false,
    isLogged: false,
  },
  {
    how: "that comes before the session's first answer tells its person no code word",
    reason: "nothing-to-fork",
    end: (reason) => ({ isAnswered: false, reason }),
    isInternal: true,
    isLogged: false,
  },
  {
    how: "that Claude Code refuses otherwise tells its person that reason",
    reason: "empty-reply",
    end: (reason) => ({ isAnswered: false, reason }),
    isInternal: false,
    isLogged: false,
  },
]

test.each(FORK_ENDS)("a side question $how", async ({ reason, end, isInternal, isLogged }) => {
  const f = await fixture("what blocks it?", { mode: "btw" })
  const warned: string[] = []
  const told: DeliveryReplyArgs[] = []
  const { fork } = modSession({
    link: {
      connected: () => true,
      async request() {
        const ended = end(reason)
        if (ended instanceof Error) throw ended
        return ended as never
      },
    },
    warn: (line) => {
      warned.push(line)
    },
  })
  const delivery = sideQuestionsOn("Claude Code", f, f.runtime, {
    ask: () => fork("what blocks it?"),
    reply: async (_, result) => {
      told.push(result)
    },
  })
  await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  expect(told).toHaveLength(1)
  expect(told[0]?.error?.includes(reason)).toBe(!isInternal)
  expect(told[0]?.error?.includes("10 minutes")).toBe(reason.includes("600000 ms"))
  expect(warned).toEqual(isLogged ? [expect.stringContaining(reason)] : [])
})

test.each([...HOSTS])(
  "on %s, a side question is done only once Dispatch has its answer, and a repeat asks nothing, also after a restart",
  async (host) => {
    const f = await fixture("what blocks it?", { mode: "btw" })
    const posted = Promise.withResolvers<void>()
    let asked = 0
    let answered = 0
    const deliveryOn = (runtime: ClaudeRecordRuntime) =>
      sideQuestionsOn(host, f, runtime, {
        ask: async () => {
          asked++
          return "the migration guard"
        },
        reply: async () => {
          answered++
          await posted.promise
        },
      })
    const delivery = deliveryOn(f.runtime)
    const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
    await until("the side question's answer starts posting", () => answered > 0)
    expect((await f.runtime.read()).completions).toEqual([])
    posted.resolve()
    await pending
    expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("answered-side-question")
    await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
    expect(asked).toBe(1)

    await f.runtime.close()
    const restarted = createClaudeRecordRuntime({ binding, records: f.records })
    runtimes.add(restarted)
    for (const late of [false, true]) {
      await deliveryOn(restarted).enqueue({ subject, raw: f.raw, late }, openDelivery)
    }
    const { completions } = await restarted.read()
    expect({ asked, answered, records: completions.length }).toEqual({
      asked: 1,
      answered: 1,
      records: 1,
    })
  },
)

test("a /clear refuses no side question whose saved answer still has to be sent", async () => {
  const f = await fixture("which file?", { mode: "btw" })
  await f.runtime.append([
    {
      ...f.runtime.record("owed", {
        identity: f.identity,
        debt: { kind: "answer", key: "the-first-key", reply: { body: "the saved answer" } },
      }),
      required: false,
    },
  ])
  const accept = heldStep()
  const session = relayedSession(f, f.runtime, { accepts: accept.wait })
  const first = session.send(behindIt("77777777-7777-4777-8777-777777777777", "ship it"))
  await accept.reached
  const question = session.send(f.raw)
  session.clear()
  const answer = question.answer()
  accept.release()
  expect(await answer).toBe("nak")
  await first.ended
  expect(session.told.filter(({ result }) => result.error !== undefined)).toEqual([])
})

const HELD_SENDS = Array.from(
  { length: 16 },
  (_, index) => `44444444-4444-4444-8444-${String(index).padStart(12, "4")}`,
)

function clockBesideRecords(records: ClaudeHostRecords) {
  let running = 0
  const timed = new Proxy(records, {
    get(target, name) {
      const value: unknown = Reflect.get(target, name)
      if (typeof value !== "function") return value
      return (...args: unknown[]) => {
        const result: unknown = value.apply(target, args)
        if (!(result instanceof Promise)) return result
        running += 1
        return result.finally(() => {
          running -= 1
        })
      }
    },
  })
  return {
    records: timed,
    advance(ms: number): number {
      if (running > 0) return 0
      jest.advanceTimersByTime(ms)
      return ms
    },
  }
}

async function passing(ms: number, step: number, advance: (ms: number) => number): Promise<void> {
  for (let passed = 0; passed < ms; ) {
    passed += advance(step)
    await turn()
  }
}

function reporter(answer: () => Promise<void>) {
  const reports: { readonly at: number; readonly count: number; readonly reason: string }[] = []
  const held = heldMessages({
    sessionID: sessionId,
    dispatch: async () => ({
      async reportHeldMessages(_session, count, reason) {
        reports.push({ at: Date.now(), count, reason })
        await answer()
      },
    }),
    log: () => undefined,
  })
  return { held, reports }
}

interface HeldSendsOptions {
  readonly answer?: () => Promise<void>
  readonly answeredReads?: number
  readonly bridgeQueue?: boolean
  readonly refusing?: "read" | "prepareCard"
}

async function heldSends(
  sends: number,
  {
    answer = async () => undefined,
    answeredReads = 0,
    bridgeQueue = false,
    refusing = "read",
  }: HeldSendsOptions = {},
) {
  const f = await fixture("held words")
  let isRefusing = true
  let reads = 0
  let refusals = 0
  const outage = Promise.withResolvers<void>()
  const refuse = async () => {
    refusals += 1
    await outage.promise
    return { kind: "unavailable", reason: "the store is down" } as const
  }
  const { held, reports } = reporter(answer)
  const clock = clockBesideRecords(f.records)
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...clock.records,
      read: async (address) => {
        reads += 1
        return isRefusing && refusing === "read" && reads > answeredReads
          ? await refuse()
          : await clock.records.read(address)
      },
      prepareCard: async (identity, content) =>
        isRefusing && refusing === "prepareCard"
          ? await refuse()
          : await clock.records.prepareCard(identity, content),
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
    held,
  })
  runtimes.add(runtime)
  const shown: string[] = []
  const told: DeliveryReplyArgs[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification({ content }) {
        shown.push(content)
        await appendFile(
          f.transcriptPath,
          `${JSON.stringify({ type: "user", sessionId, uuid: crypto.randomUUID(), message: { role: "user", content } })}\n`,
        )
      },
    },
    router: () => undefined,
    reply: async (_target, result) => {
      told.push(result)
    },
    stderr: () => undefined,
    bridgeQueue,
  })
  jest.useFakeTimers()
  try {
    const startedAt = Date.now()
    let saved = 0
    for (const [index, id] of HELD_SENDS.slice(0, sends).entries()) {
      const raw = personSendFrame({
        session: sessionId,
        eventId: `held-${index}`,
        messageId: id,
        body: `held words ${index}`,
      })
      void delivery.enqueue({ subject, raw }, openDelivery).then(() => {
        saved += 1
      })
    }
    await turnsUntil("the first refused call", () => refusals > 0, {
      each: () => clock.advance(1),
    })
    outage.resolve()
    await passing(15_000, 250, clock.advance)
    const answeredAt = Date.now() - startedAt
    isRefusing = false
    await turnsUntil("the Sends to show and save", () => saved === sends, {
      each: () => clock.advance(1),
    })
    await passing(10_000, 10, clock.advance)
    return {
      answeredAt,
      reports: reports.map(({ at, count, reason }) => ({ after: at - startedAt, count, reason })),
      delivered: {
        shown: shown.map((content) => content.replace(/^ {2}mark: .*$/m, "")),
        told,
      },
    }
  } finally {
    jest.useRealTimers()
  }
}

test("a person's Send whose records do not answer is reported to Dispatch as held after 10 s, and as held no more once they answer", async () => {
  const { answeredAt, reports, delivered } = await heldSends(1)
  expect(reports.map(({ count }) => count)).toEqual([0, 1, 0])
  const [, held, free] = reports
  expect(held).toMatchObject({ count: 1, reason: "record_unsaved" })
  expect(held?.after).toBeGreaterThanOrEqual(10_000)
  expect(held?.after).toBeLessThan(answeredAt)
  expect(free?.after).toBeGreaterThanOrEqual(answeredAt)
  expect(delivered.shown).toHaveLength(1)
})

test.each([
  ["the metadata of its card", { refusing: "prepareCard" }],
  ["the read before its card is shown", { answeredReads: 2 }],
  ["the read before its input is saved", { answeredReads: 3, bridgeQueue: true }],
] as const)("a person's Send is reported as held while it waits for %s", async (_name, options) => {
  const { answeredAt, reports, delivered } = await heldSends(1, options)
  expect(reports.map(({ count }) => count)).toEqual([0, 1, 0])
  expect(reports[1]?.after).toBeLessThan(answeredAt)
  expect(reports[2]?.after).toBeGreaterThanOrEqual(answeredAt)
  expect(delivered.shown).toHaveLength(1)
})

test("a person's Send that waits in the admitting lane behind a message whose records do not answer counts with it", async () => {
  const { answeredAt, reports, delivered } = await heldSends(2, { answeredReads: 2 })
  expect(reports.slice(1, 2)).toMatchObject([{ count: 2, reason: "record_unsaved" }])
  expect(reports[1]?.after).toBeLessThan(answeredAt)
  expect(reports.at(-1)?.count).toBe(0)
  expect(delivered.shown).toHaveLength(2)
})

test("three Sends of a person that wait for the records in one outage are reported as 3, and as 0 once the records answer", async () => {
  const { answeredAt, reports, delivered } = await heldSends(3)
  expect(reports.map(({ count }) => count)).toEqual([0, 3, 0])
  const [, held, freed] = reports
  expect(held).toMatchObject({ count: 3, reason: "record_unsaved" })
  expect(held?.after).toBeLessThan(answeredAt)
  expect(freed?.after).toBeGreaterThanOrEqual(answeredAt)
  expect(delivered.shown).toHaveLength(3)
})

test("sixteen Sends of a person that wait for the records in one outage are reported as 16 after 10 s, as 0 once the records answer, and each is shown once in order", async () => {
  const { answeredAt, reports, delivered } = await heldSends(16)
  expect(reports.map(({ count }) => count)).toEqual([0, 16, 0])
  const [, held, freed] = reports
  expect(held).toMatchObject({ count: 16, reason: "record_unsaved" })
  expect(held?.after).toBeGreaterThanOrEqual(10_000)
  expect(held?.after).toBeLessThan(11_000)
  expect(freed?.after).toBeGreaterThanOrEqual(answeredAt)
  expect(delivered.shown.map((content) => /held words (\d+)/.exec(content)?.[1])).toEqual(
    HELD_SENDS.map((_, index) => String(index)),
  )
})

test.each(["refuses", "does not answer"] as const)(
  "a Dispatch that %s the held report gets the same Sends in the same order as one that answers",
  async (how) => {
    const hung = Promise.withResolvers<void>()
    const answering = await heldSends(3)
    const control = await heldSends(3, {
      answer: async () => {
        if (how === "refuses") throw new DispatchServiceError("UNAVAILABLE", 503, "starting")
        await hung.promise
      },
    })
    hung.resolve()
    expect(control.delivered).toEqual(answering.delivered)
    expect(answering.delivered.shown).toHaveLength(3)
    expect(control.reports.length).toBeGreaterThan(0)
  },
)

test("a person's Send that waits for a busy turn is not reported as held", async () => {
  const f = await fixture("busy words")
  const { held, reports } = reporter(async () => undefined)
  const clock = clockBesideRecords(f.records)
  const runtime = createClaudeRecordRuntime({
    binding,
    records: clock.records,
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
    held,
  })
  runtimes.add(runtime)
  let isWaiting = false
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: { notification: async () => undefined },
    router: () =>
      routerOn(f, runtime, {
        deliver: async () => {
          isWaiting = true
          return { end: new Promise<never>(() => undefined) }
        },
      }),
    reply: async () => undefined,
    stderr: () => undefined,
  })
  jest.useFakeTimers()
  try {
    void delivery.enqueue({ subject, raw: f.raw }, openDelivery).catch(() => undefined)
    await turnsUntil("the Send to wait for the busy turn", () => isWaiting, {
      each: () => clock.advance(1),
    })
    await passing(60_000, 10, clock.advance)
  } finally {
    jest.useRealTimers()
  }
  expect(reports.map(({ count }) => count)).toEqual([0])
})

test("two Sends that wait for the records are reported as 2 while an earlier Send is still being shown", async () => {
  const f = await fixture("shown words")
  const { held, reports } = reporter(async () => undefined)
  const clock = clockBesideRecords(f.records)
  let isShowing = false
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...clock.records,
      read: async (address) =>
        isShowing
          ? ({ kind: "unavailable", reason: "the store is down" } as const)
          : await clock.records.read(address),
    },
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
    held,
  })
  runtimes.add(runtime)
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification() {
        isShowing = true
        await new Promise<never>(() => undefined)
      },
    },
    router: () => undefined,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  jest.useFakeTimers()
  try {
    void delivery.enqueue({ subject, raw: f.raw }, openDelivery).catch(() => undefined)
    await turnsUntil("the first Send to be shown", () => isShowing, {
      each: () => clock.advance(1),
    })
    for (const [index, id] of HELD_SENDS.slice(0, 2).entries()) {
      const raw = personSendFrame({
        session: sessionId,
        eventId: `later-${index}`,
        messageId: id,
        body: `later words ${index}`,
      })
      void delivery.enqueue({ subject, raw }, openDelivery).catch(() => undefined)
    }
    await passing(15_000, 250, clock.advance)
  } finally {
    jest.useRealTimers()
  }
  expect(reports.map(({ count }) => count)).toEqual([0, 2])
})
