import { afterEach, expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { attemptKey, commandKey } from "@legion/envoy-client/host/identity"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import type { ChannelNotificationOutcome } from "../src/envoy-channel-server"
import { ModRequestUnansweredError } from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import {
  createUserTurnRouter,
  type RecordedTurnInput,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"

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
    readonly accepts?: () => void
    readonly reply?: UserTurnRouterOptions["reply"]
    readonly inbox?: () => Promise<ChannelNotificationOutcome>
    readonly command?: () => Promise<string>
    readonly deliver?: ModSession["deliver"]
    readonly fork?: ModSession["fork"]
  } = {},
) {
  return createUserTurnRouter({
    records: runtime,
    sessionId: () => sessionId,
    state: userTurnState(join(f.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session: {
      ...modSession({
        link: {
          connected: () => false,
          request: async () => {
            throw new Error("not used")
          },
        },
        warn: () => undefined,
      }),
      connected: () =>
        [options.command, options.deliver, options.fork].some((call) => call !== undefined),
      ...(options.command === undefined ? {} : { runCommand: options.command }),
      ...(options.deliver === undefined ? {} : { deliver: options.deliver }),
      ...(options.fork === undefined ? {} : { fork: options.fork }),
    },
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          options.accepts?.()
          return { message_id: messageId, body: f.body, delivery: "steer" }
        },
        getMessageThread: async () => ({ message: { id: messageId, deliveries: [] } }),
      }) as unknown as DispatchClient,
    ...(options.inbox === undefined ? {} : { inbox: options.inbox }),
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
      return undefined
    },
  })
  const prepared = await router.prepareRecorded?.(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  expect((await work.effect).kind).toBe("conversation")
  expect(delivered).toEqual([2])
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
      return undefined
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

test("Stop during the command reservation save prevents launch and retains started evidence", async () => {
  const f = await fixture("/version")
  const reserving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const records = {
    ...f.records,
    async append(address: typeof binding, batch: Parameters<typeof f.records.append>[1]) {
      const saved = await f.records.append(address, batch)
      if (
        batch.some(
          (record) => record.kind === "command-state" && record.payload.state === "started",
        )
      ) {
        reserving.resolve()
        await release.promise
      }
      return saved
    },
  }
  const runtime = createClaudeRecordRuntime({ binding, records, now: () => 100, storeRetryMs: 1 })
  runtimes.add(runtime)
  let launched = 0
  const router = routerOn(f, runtime, {
    command: async () => {
      launched++
      return "version"
    },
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
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  await reserving.promise
  const mark = delivery.markWaitingPersonMessages()
  expect(await mark.ids?.()).toEqual([messageId])
  expect(mark.finish([])).toEqual([messageId])
  release.resolve()
  await pending
  expect(launched).toBe(0)
  const view = await runtime.read()
  const key = commandKey(f.identity)
  if (key === undefined) throw new Error("expected command key")
  expect(view.commands.get(key)?.state).toBe("started")
  expect(view.completions[0]?.outcome.kind).toBe("withdrawn")
})

async function heldMessage(
  gate: (records: ClaudeHostRecords) => Partial<ClaudeHostRecords>,
  relay?: { readonly replyOnClose: (reply: () => Promise<"done" | "nak">) => void },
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
  return {
    f,
    runtime,
    delivery,
    shown,
    told,
    pending: delivery.enqueue({ subject, raw: f.raw }, { ...openDelivery, ...relay }),
  }
}

async function firstAttempt(f: Awaited<ReturnType<typeof fixture>>): Promise<string | undefined> {
  const key = attemptKey(f.identity)
  if (key === undefined) throw new Error("expected a person's attempt")
  return (await f.runtime.read()).handledByIdentity.get(key)?.outcome.kind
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

test("a side question is done only once Dispatch has its answer, and a repeat asks nothing", async () => {
  const f = await fixture("what blocks it?", { mode: "btw" })
  const posted = Promise.withResolvers<void>()
  let asked = 0
  let posting = false
  const router = routerOn(f, f.runtime, {
    fork: async () => {
      asked++
      return "the migration guard"
    },
    reply: async () => {
      posting = true
      await posted.promise
    },
  })
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => f.runtime,
    notifier: {
      async notification() {
        throw new Error("a side question must not become a card")
      },
    },
    router: () => router,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  await until("the side question's answer starts posting", () => posting)
  expect((await f.runtime.read()).completions).toEqual([])
  posted.resolve()
  await pending
  expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("answered-side-question")
  await delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  expect(asked).toBe(1)
})
