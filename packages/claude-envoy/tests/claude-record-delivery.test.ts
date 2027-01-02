import { afterEach, expect, jest, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { CLAUDE_STOP_NOT_KNOWN, STOP_WITHDREW } from "@legion/pi-shared/stop-told"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  type ClaudeRecordRuntimeOptions,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  moveOwedCards,
  recordClaudeGap,
} from "../src/claude-record-delivery"
import type {
  ChannelNotification,
  ChannelNotificationOutcome,
  ChannelNotifier,
} from "../src/envoy-channel-server"
import type { MessageEnd } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { UserTurnRouter } from "../src/user-turn-router"
import { openDelivery, settled, storeCalls } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personPostFrame } from "./dispatch-frames"

const temporary = temporaryDirectories("claude-record-delivery-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const frame = (id: string) => ({
  subject,
  raw: JSON.stringify({
    source: "agent",
    source_session: "sender",
    event_id: id,
    topic: subject,
    payload_summary: id,
  }),
})
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})
function runtimeOn(
  records: ReturnType<typeof createClaudeHostRecords>,
  options: Pick<ClaudeRecordRuntimeOptions, "knowsTakes" | "opened"> = {},
): ClaudeRecordRuntime {
  const runtime = createClaudeRecordRuntime({
    binding,
    records,
    storeRetryMs: 1,
    rowPollMs: 1,
    ...options,
  })
  runtimes.add(runtime)
  return runtime
}
function deliveryOn(
  runtime: ClaudeRecordRuntime,
  notifier: ChannelNotifier,
  bridgeQueue?: boolean,
) {
  return createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier,
    router: () => undefined,
    reply: async () => undefined,
    bridgeQueue,
    stderr: () => undefined,
  })
}
async function fixture() {
  const configDir = temporary()
  const transcriptPath = join(configDir, "projects", "workspace", `${sessionId}.jsonl`)
  await mkdir(join(configDir, "projects", "workspace"), { recursive: true })
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const runtime = runtimeOn(records)
  const row = async (uuid: string, content: string) => {
    await appendFile(
      transcriptPath,
      JSON.stringify({
        type: "user",
        sessionId,
        uuid,
        message: { role: "user", content },
      }) + "\n",
    )
    runtime.rowsChanged()
  }
  return { records, runtime, row, configDir, transcriptPath }
}

async function savedCard(runtime: ClaudeRecordRuntime, mail: ReturnType<typeof frame>) {
  const { subject, raw } = mail
  const owed = frameIdentity(sessionId, renderInbound(raw, sessionId, subject))
  await runtime.owe(owed, { kind: "card", subject, raw })
  return { ...mail, owed }
}

test("a message may be a repeat only where an ended process handed it over and no record shows its end", async () => {
  const f = await fixture()
  const card = (eventId: string): HandledIdentity => ({ sessionId, source: "github", eventId })
  const message = (id: string): HandledIdentity => ({
    sessionId,
    source: "dispatch",
    eventId: `event-${id}`,
    person: {
      resource: "message",
      id,
      attempt: 1,
      mode: "steer",
      target: `session:${sessionId}`,
    },
  })
  await f.runtime.handOver(card("open card"))
  await f.runtime.handOver(card("shown card"))
  await f.row(
    "shown",
    await f.runtime.card(card("shown card"), "envoy:\n  id: shown\n  from: github"),
  )
  const effect = await f.runtime.row(card("shown card"), () => undefined)
  const shown = { kind: "conversation", shown: true, effect } as const
  await f.runtime.complete(card("shown card"), shown)
  await f.runtime.attempt(message("written"), "the words")
  await f.runtime.attempt(message("refused"), "the words")
  await f.runtime.attemptRefused(message("refused"))
  const identities = [
    card("open card"),
    card("shown card"),
    card("new card"),
    message("written"),
    message("refused"),
  ]
  const repeatsIn = (runtime: ClaudeRecordRuntime) =>
    identities.filter(runtime.mayBeRepeat).map(({ eventId }) => eventId)
  expect(repeatsIn(f.runtime)).toEqual([])
  const opened = await f.runtime.read()
  expect(repeatsIn(runtimeOn(f.records, { opened }))).toEqual(["open card", "event-written"])
  expect(repeatsIn(runtimeOn(f.records, { opened, knowsTakes: true }))).toEqual(["open card"])
})

test("record outage before admission makes no harness effect", async () => {
  const f = await fixture()
  let offline = true
  let refusals = 0
  const runtime = runtimeOn({
    ...f.records,
    async read(address) {
      if (!offline) return await f.records.read(address)
      refusals += 1
      return { kind: "unavailable", reason: "offline" }
    },
  })
  const shown: string[] = []
  const delivery = deliveryOn(runtime, {
    async notification({ content }) {
      shown.push(content)
      await f.row("one", content)
    },
  })
  const pending = delivery.enqueue(frame("one"), openDelivery)
  await until("five refused reads, or a card", () => refusals >= 5 || shown.length > 0)
  expect(shown).toEqual([])
  offline = false
  expect(await pending).toBe(true)
  expect(shown).toHaveLength(1)
})

test.each([
  { store: "answers", isRefusing: false },
  { store: "does not answer", isRefusing: true },
])(
  "a row wait ends once the process stops, also while the store $store its look, and a save still lands",
  async ({ isRefusing }) => {
    const f = await fixture()
    let looks = 0
    const runtime = runtimeOn({
      ...f.records,
      async findRow(address, identity) {
        looks += 1
        return isRefusing
          ? { kind: "unavailable", reason: "offline" }
          : await f.records.findRow(address, identity)
      },
    })
    const identity = { sessionId, source: "github", eventId: "evt-row" } as const
    let state: "found" | "ended" | undefined
    void runtime
      .row(identity, () => undefined)
      .then(
        () => {
          state = "found"
        },
        () => {
          state = "ended"
        },
      )
    await until("a look for the row", () => looks >= 2)
    runtime.endRowWaits()
    await until("the row wait to end", () => state !== undefined)
    expect(state).toBe("ended")
    const reason = "saved after the row waits ended"
    await runtime.complete(identity, { kind: "passed-over", shown: false, reason })
    expect((await runtime.read()).completions.map(({ outcome }) => outcome)).toEqual([
      { kind: "passed-over", shown: false, reason },
    ])
  },
)

test.each(["findRow", "confirmRow"] as const)(
  "a message whose row the process has reached is saved although the row waits end during its %s",
  async (step) => {
    const f = await fixture()
    const reached = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const held = async <T>(work: Promise<T>): Promise<T> => {
      reached.resolve()
      await release.promise
      return await work
    }
    let isWritten = false
    const runtime = runtimeOn({
      ...f.records,
      findRow: (address, identity) => {
        const found = f.records.findRow(address, identity)
        return isWritten && step === "findRow" ? held(found) : found
      },
      confirmRow: (address, row) => {
        const confirmed = f.records.confirmRow(address, row)
        return step === "confirmRow" ? held(confirmed) : confirmed
      },
    })
    const delivery = deliveryOn(runtime, {
      async notification({ content }) {
        await f.row("one", content)
        isWritten = true
      },
    })
    const pending = delivery.enqueue(frame("one"), openDelivery)
    await reached.promise
    runtime.endRowWaits()
    await settled()
    release.resolve()
    expect(await pending).toBe(true)
    expect((await runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
      "conversation",
    ])
  },
)

test("the card of a direct post names the post to Claude Code, and a mention's card does not", async () => {
  const f = await fixture()
  const named: (string | undefined)[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content, dispatchMessageId }) {
      named.push(dispatchMessageId)
      await f.row(`row-${named.length}`, content)
    },
  })
  const post = "44444444-4444-4444-8444-444444444444"
  const mention = "55555555-5555-4555-8555-555555555555"
  const issue = { direct_session_id: null, issue_key: "CORE-1", artifact_id: null }
  for (const [postId, owner] of [
    [post, undefined],
    [mention, issue],
  ] as const) {
    const raw = personPostFrame({
      session: sessionId,
      eventId: `event-${postId}`,
      postId,
      body: "Look at the build.",
      ...(owner === undefined ? {} : { owner }),
    })
    expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
  }
  expect(named).toEqual([post, undefined])
})

test.each([
  { line: "is in the transcript", isWritten: true, sent: 1 },
  { line: "is not in the transcript", isWritten: false, sent: 2 },
])(
  "a person's card whose input the bridge already has shows once where the line of that input $line",
  async ({ isWritten, sent }) => {
    const f = await fixture()
    const lines: Pick<ChannelNotification, "inputUuid" | "repeats">[] = []
    const notification = async ({
      content,
      inputUuid,
      repeats,
    }: ChannelNotification): Promise<ChannelNotificationOutcome> => {
      lines.push({
        ...(inputUuid === undefined ? {} : { inputUuid }),
        ...(repeats === undefined ? {} : { repeats }),
      })
      if (inputUuid === undefined) {
        await f.row("another-input", content)
        return "taken"
      }
      if (isWritten) await f.row(inputUuid, content)
      return { outcome: "repeat-pending", reason: "the bridge has it", inputUuid }
    }
    const delivery = deliveryOn(f.runtime, { notification }, true)
    const postId = "44444444-4444-4444-8444-444444444444"
    const raw = personPostFrame({
      session: sessionId,
      eventId: "event-1",
      postId,
      body: "Look at the build.",
    })
    await expect(delivery.enqueue({ subject, raw }, openDelivery)).rejects.toThrow("already has")
    expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
    const inputUuid = lines[0]?.inputUuid ?? "no input"
    expect(lines).toEqual([{ inputUuid }, { repeats: inputUuid }].slice(0, sent))
    expect((await f.runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
      "conversation",
    ])
  },
)

test("a copy of a person's card names the input of the same words to the bridge, and corrected words go in as their own", async () => {
  const f = await fixture()
  const lines: Pick<ChannelNotification, "inputUuid" | "repeats">[] = []
  const delivery = deliveryOn(
    f.runtime,
    {
      async notification({ inputUuid, repeats }) {
        lines.push({
          ...(inputUuid === undefined ? {} : { inputUuid }),
          ...(repeats === undefined ? {} : { repeats }),
        })
        throw new Error("the Legion inbox closed before it answered")
      },
    },
    true,
  )
  const post = {
    session: sessionId,
    eventId: "event-1",
    postId: "44444444-4444-4444-8444-444444444444",
    body: "Look at the build.",
  }
  const corrected = {
    ...post,
    eventId: "event-3",
    dedupeKey: "corrected",
    body: "Look at the tests.",
    editedAt: "2026-09-30T00:01:00Z",
  }
  for (const copy of [post, { ...post, eventId: "event-2", mode: "aside" as const }, corrected]) {
    const mail = { subject, raw: personPostFrame(copy) }
    await expect(delivery.enqueue(mail, openDelivery)).rejects.toThrow("closed before it answered")
  }
  const [first, , last] = lines
  expect(lines).toEqual([
    { inputUuid: expect.any(String) },
    { repeats: first?.inputUuid ?? "no input" },
    { inputUuid: expect.any(String) },
  ])
  expect(last?.inputUuid).not.toBe(first?.inputUuid)
})

test("a Stop takes a person's first card back while the records save its input", async () => {
  const f = await fixture()
  const saving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const runtime = runtimeOn({
    ...f.records,
    async recordPersonAttribution(...input) {
      saving.resolve()
      await release.promise
      return await f.records.recordPersonAttribution(...input)
    },
  })
  const sent: string[] = []
  const delivery = deliveryOn(
    runtime,
    {
      async notification({ content }) {
        sent.push(content)
      },
    },
    true,
  )
  const postId = "44444444-4444-4444-8444-444444444444"
  const raw = personPostFrame({
    session: sessionId,
    eventId: "event-1",
    postId,
    body: "Look at the build.",
  })
  const pending = delivery.enqueue({ subject, raw }, openDelivery)
  await saving.promise
  const waiting = delivery.markWaitingPersonMessages().finish([])
  release.resolve()
  expect(await delivery.savedWithdrawals(waiting)).toEqual([postId])
  expect(await pending).toBe(true)
  expect(sent).toEqual([])
  expect((await runtime.read()).completions.map(({ outcome }) => outcome.kind)).toEqual([
    "withdrawn",
  ])
})

const attemptOfPost = (attempt: number) => ({
  subject,
  raw: personPostFrame({
    session: sessionId,
    eventId: `event-${attempt}`,
    postId: "44444444-4444-4444-8444-444444444444",
    body: "Look at the build.",
    attempt,
  }),
})

test("the mail behind a Retry shows in order while the first attempt's line has not come", async () => {
  const f = await fixture()
  const shown: string[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) {
      shown.push(content)
      if (shown.length > 1) await f.row(`row-${shown.length}`, content)
    },
  })
  const first = delivery.enqueue(attemptOfPost(1), openDelivery)
  await until("the first attempt to go to Claude Code", () => shown.length === 1)
  const again = [2, 2].map((attempt) => delivery.enqueue(attemptOfPost(attempt), openDelivery))
  const later = ["one", "two"].map((id) => delivery.enqueue(frame(id), openDelivery))
  await until("the later mail to show", () => shown.length === 3)
  expect(await Promise.all(later)).toEqual([true, true])
  expect(shown.slice(1)).toEqual([
    expect.stringContaining("id: one"),
    expect.stringContaining("id: two"),
  ])
  await f.row("row-1", shown[0] ?? "")
  expect(await Promise.all([first, ...again])).toEqual([true, true, true])
  expect(shown).toHaveLength(3)
})

async function restartedWithHeldCard() {
  const f = await fixture()
  let content = ""
  const killed = deliveryOn(f.runtime, {
    async notification(card) {
      content = card.content
      throw new Error("the process was killed")
    },
  })
  await expect(killed.enqueue(attemptOfPost(1), openDelivery)).rejects.toThrow("was killed")
  await f.runtime.close()
  const restarted = runtimeOn(createClaudeHostRecords({ ...f, binding }))
  let parentUuid: unknown = null
  const append = async (row: Readonly<Record<string, unknown>>) => {
    await appendFile(f.transcriptPath, `${JSON.stringify({ ...row, parentUuid })}\n`)
    parentUuid = row["uuid"]
    restarted.rowsChanged()
  }
  const prompt = (uuid: string, words: string) =>
    append({ type: "user", sessionId, uuid, message: { role: "user", content: words } })
  const card = { sessionId, uuid: "row", text: content }
  await prompt("start", "begin")
  await append(storedRow("2.1.358", "held", card))
  return { append, card, prompt, restarted }
}

test.each([
  ["comes again", 1],
  ["gets a Retry", 2],
])(
  "a card that Claude Code keeps back and that %s after a restart is answered by its line, and holds up no later mail",
  async (_, attempt) => {
    const { append, card, prompt, restarted } = await restartedWithHeldCard()
    const shown: string[] = []
    const delivery = deliveryOn(restarted, {
      async notification(line) {
        shown.push(line.content)
        await prompt(`shown-${shown.length}`, line.content)
      },
    })
    let isAnswered = false
    void delivery.enqueue(attemptOfPost(attempt), openDelivery).then((handled) => {
      isAnswered = handled
    })
    expect(await delivery.enqueue(frame("later"), openDelivery)).toBe(true)
    await append(storedRow("2.1.358", "card", card))
    await until("the copy to be answered", () => isAnswered)
    expect(await delivery.enqueue(attemptOfPost(attempt), openDelivery)).toBe(true)
    expect(shown).toEqual([expect.stringContaining("id: later")])
  },
)

test.each([
  ["then shows once", false, 1],
  ["stays hidden where a later request carried the line after all", true, 0],
])(
  "a card that Claude Code keeps back and whose line the next request leaves out goes back to Envoy, and %s",
  async (_, isCarriedLate, shownAgain) => {
    const { append, card, prompt, restarted } = await restartedWithHeldCard()
    const shown: string[] = []
    const delivery = deliveryOn(restarted, {
      async notification(line) {
        shown.push(line.content)
        await prompt(`shown-${shown.length}`, line.content)
      },
    })
    const waiting = delivery.enqueue(attemptOfPost(1), openDelivery)
    expect(await delivery.enqueue(frame("later"), openDelivery)).toBe(true)
    await append({ type: "assistant", sessionId, uuid: "answer", message: { role: "assistant" } })
    await expect(waiting).rejects.toThrow("left out the line")
    if (isCarriedLate) await append(storedRow("2.1.358", "card", card))
    expect(await delivery.enqueue(attemptOfPost(1), openDelivery)).toBe(true)
    expect(await delivery.enqueue(attemptOfPost(1), openDelivery)).toBe(true)
    expect(shown.filter((line) => line.includes("Look at the build."))).toHaveLength(shownAgain)
  },
)

test("two copies of a Retry whose first attempt was lost are prepared once and show once", async () => {
  const f = await fixture()
  const prepared: (number | undefined)[] = []
  const lost = Promise.withResolvers<void>()
  const router = {
    prepareRecorded: async ({ identity }) => {
      prepared.push(identity.person?.attempt)
      return undefined
    },
    observe: () => undefined,
    idle: async () => undefined,
  } satisfies UserTurnRouter
  let sent = 0
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => f.runtime,
    notifier: {
      async notification({ content }) {
        sent += 1
        if (sent === 1) await lost.promise
        else await f.row(`row-${sent}`, content)
      },
    },
    router: () => router,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const first = delivery.enqueue(attemptOfPost(1), openDelivery)
  await until("the first attempt to go to Claude Code", () => sent === 1)
  const again = [2, 2].map((attempt) => delivery.enqueue(attemptOfPost(attempt), openDelivery))
  lost.reject(new Error("the Legion inbox closed before it answered"))
  await expect(first).rejects.toThrow("closed before it answered")
  expect(await Promise.all(again)).toEqual([true, true])
  expect(prepared).toEqual([1, 2])
  expect(sent).toBe(2)
})

test("a Stop that withdraws a Retry at the bridge calls a first attempt that comes again not known", async () => {
  const f = await fixture()
  const inputs: (string | undefined)[] = []
  const atBridge = Promise.withResolvers<ChannelNotificationOutcome>()
  const delivery = deliveryOn(
    f.runtime,
    {
      async notification({ inputUuid }) {
        inputs.push(inputUuid)
        if (inputs.length === 1) throw new Error("the Legion inbox closed before it answered")
        return await atBridge.promise
      },
    },
    true,
  )
  const postId = "44444444-4444-4444-8444-444444444444"
  const mail = (attempt: number) => ({
    subject,
    raw: personPostFrame({
      session: sessionId,
      eventId: `event-${attempt}`,
      postId,
      body: "Look at the build.",
      attempt,
    }),
  })
  await expect(delivery.enqueue(mail(1), openDelivery)).rejects.toThrow("closed before it answered")
  const retry = delivery.enqueue(mail(2), openDelivery)
  await until("the bridge to get the Retry", () => inputs.length === 2)
  const again = delivery.enqueue(mail(1), openDelivery)
  const waiting = delivery.markWaitingPersonMessages().finish(
    [postId],
    inputs.slice(1).filter((input) => input !== undefined),
  )
  atBridge.resolve({ outcome: "withdrawn", reason: "a Stop" })
  expect(await delivery.savedWithdrawals(waiting)).toEqual([postId])
  await Promise.all([retry, again])
  expect(inputs).toHaveLength(2)
  const { completions } = await f.runtime.read()
  expect(
    completions
      .map(({ identity, outcome }) => `${identity.person?.attempt} ${outcome.kind}`)
      .sort(),
  ).toEqual(["1 stop-not-known", "2 withdrawn"])
})

const POST = "44444444-4444-4444-8444-444444444444"
const OTHER_POST = "55555555-5555-4555-8555-555555555555"

test.each([
  { native: "takes back at that Stop", isBefore: false, named: [OTHER_POST] },
  { native: "gave back before it", isBefore: true, named: [OTHER_POST, POST] },
])(
  "a Stop counts the relay's copy of a message, behind another with a slow start, where the native path $native",
  async ({ isBefore, named }) => {
    const f = await fixture()
    const copy = attemptOfPost(1)
    const slow = Promise.withResolvers<void>()
    const ended = Promise.withResolvers<void>()
    let isOnNative = true
    const endsNatively = async (): Promise<void> => {
      isOnNative = false
      ended.resolve()
      await settled()
    }
    const told: (string | undefined)[] = []
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => f.runtime,
      notifier: { notification: async () => undefined },
      router: () => ({
        async prepareRecorded({ identity }) {
          if (identity.person?.id === OTHER_POST) await slow.promise
          return undefined
        },
        observe: () => undefined,
        idle: async () => undefined,
      }),
      reply: async (_, { error }) => {
        told.push(error)
      },
      endsOnNative: ({ person }) => (isOnNative && person?.id === POST ? ended.promise : undefined),
      stderr: () => undefined,
    })
    const other = personPostFrame({
      session: sessionId,
      eventId: "event-other",
      postId: OTHER_POST,
      body: "Look at the tests.",
    })
    const both = [{ subject, raw: other }, copy].map((mail) => delivery.enqueue(mail, openDelivery))
    await settled()
    if (isBefore) await endsNatively()

    const withdrawn = delivery.markWaitingPersonMessages().finish([])
    if (!isBefore) {
      const identity = frameIdentity(sessionId, renderInbound(copy.raw, sessionId, subject))
      await f.runtime.complete(identity, { kind: "withdrawn", shown: false, reason: "a Stop" })
      await endsNatively()
    }
    expect(await delivery.savedWithdrawals([...new Set([...withdrawn, POST])])).toEqual(named)
    slow.resolve()
    await Promise.all(both)
    expect(told).toEqual([])
    const { completions } = await f.runtime.read()
    expect(completions.map(({ identity, outcome }) => [identity.person?.id, outcome.kind])).toEqual(
      expect.arrayContaining([
        [POST, "withdrawn"],
        [OTHER_POST, "withdrawn"],
      ]),
    )
    expect(completions).toHaveLength(2)
  },
)

test.each([
  ["before the Stop", -3_000, false],
  ["after the Stop", 60_000, true],
] as const)(
  "a Retry made %s decides whether the Stop can name the attempt before it",
  async (_, madeAfterMs, firstIsNewest) => {
    const f = await fixture()
    const preparing = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const showRetry = Promise.withResolvers<void>()
    if (!firstIsNewest) showRetry.resolve()
    const told: (string | undefined)[] = []
    const shown: string[] = []
    const router = {
      async prepareRecorded({ identity }) {
        if (identity.person?.attempt === 1) {
          preparing.resolve()
          await release.promise
        }
        return undefined
      },
      observe: () => undefined,
      idle: async () => undefined,
    } satisfies UserTurnRouter
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => f.runtime,
      notifier: {
        async notification({ content }) {
          shown.push(content)
          await showRetry.promise
          await f.row("the-retry", content)
        },
      },
      router: () => router,
      reply: async (_, { error }) => {
        told.push(error)
      },
      stderr: () => undefined,
    })
    const first = delivery.enqueue(attemptOfPost(1), openDelivery)
    await preparing.promise
    const marked = delivery.markWaitingPersonMessages()
    const stoppedAt = f.runtime.stoppedAt()
    if (stoppedAt === undefined) throw new Error("the Stop has no time")
    const { raw } = attemptOfPost(2)
    const retry = delivery.enqueue(
      {
        subject,
        raw: JSON.stringify({ ...JSON.parse(raw), issued_at: stoppedAt + madeAfterMs }),
      },
      openDelivery,
    )
    const postId = "44444444-4444-4444-8444-444444444444"
    const withdrawn = marked.finish([postId])
    release.resolve()
    const named = await delivery.savedWithdrawals(withdrawn)
    showRetry.resolve()
    expect(named).toEqual(firstIsNewest ? [postId] : [])
    expect(await Promise.all([first, retry])).toEqual([true, true])
    expect(shown).toHaveLength(1)
    expect(told).toEqual(firstIsNewest ? [] : [STOP_WITHDREW])
    const { completions } = await f.runtime.read()
    expect(
      completions
        .map(({ identity, outcome }) => `${identity.person?.attempt} ${outcome.kind}`)
        .sort(),
    ).toEqual(["1 withdrawn", "2 conversation"])
  },
)

test.each([
  ["stands", [CLAUDE_STOP_NOT_KNOWN]],
  ["was carried by a request", []],
] as const)(
  "a Stop while a person's card %s tells the person only of one that stands, and its answer does not wait for that one",
  async (state, notices) => {
    const f = await fixture()
    const end = Promise.withResolvers<MessageEnd>()
    const told: (string | undefined)[] = []
    let card: ChannelNotification["identity"]
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => f.runtime,
      notifier: {
        notification: async () => undefined,
        async card({ content, identity }) {
          if (state === "stands") await f.row("the-card", content)
          card = identity
          return { settlement: end.promise }
        },
      },
      router: () => undefined,
      reply: async (_, { error }) => {
        told.push(error)
      },
      stderr: () => undefined,
    })
    const { raw } = attemptOfPost(1)
    const pending = delivery.enqueue({ subject, raw }, openDelivery).catch(() => false)
    await until("the card to be written", () => card !== undefined)
    if (state === "was carried by a request") {
      end.resolve("taken")
      await until("a request to carry the card", () => card && f.runtime.wasCarried(card))
    }
    await settled()

    delivery.markWaitingPersonMessages().finish([])
    if (state === "stands") {
      const answer = delivery.savedWithdrawals(["44444444-4444-4444-8444-444444444444"])
      expect(await Promise.race([answer, settled().then(() => "it waits")])).toEqual([])
    }
    await settled()
    expect(told).toEqual([...notices])
    if (state === "stands") {
      end.resolve("taken")
      expect(await pending).toBe(true)
    }
  },
)

test.each(["before", "after"] as const)(
  "a person's card on its way as a Stop begins, which the mod asks to write %s the Stop ends, is not written, and its person is told",
  async (when) => {
    const f = await fixture()
    const asks = Promise.withResolvers<void>()
    const told: (string | undefined)[] = []
    const ways: string[] = []
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => f.runtime,
      notifier: {
        notification: async () => undefined,
        async card({ mayWrite }) {
          ways.push("handed over")
          await asks.promise
          try {
            await mayWrite?.()
          } catch (error) {
            ways.push("refused")
            throw error
          }
          ways.push("written")
          return { settlement: new Promise<MessageEnd>(() => undefined) }
        },
      },
      router: () => undefined,
      reply: async (_, { error }) => {
        told.push(error)
      },
      stderr: () => undefined,
    })
    const first = delivery.enqueue(attemptOfPost(1), openDelivery).catch(() => false)
    await until("the card to be on its way", () => ways.length === 1)
    const stop = delivery.markWaitingPersonMessages()
    if (when === "before") asks.resolve()
    await settled()
    expect(ways).toEqual(["handed over"])
    stop.finish([])
    asks.resolve()
    await until("Claude Code to have its answer", () => ways.length === 2)
    expect(ways).toEqual(["handed over", "refused"])
    expect(await first).toBe(false)
    await until("the end of the card to be saved", async () => {
      return (await f.runtime.read()).completions.length > 0
    })

    expect(await delivery.enqueue(attemptOfPost(1), openDelivery)).toBe(true)
    expect(ways).toHaveLength(2)
    expect(told).toEqual([CLAUDE_STOP_NOT_KNOWN])
    const { completions } = await f.runtime.read()
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["stop-not-known"])
  },
)

test("a saved card whose Stop said that its outcome is not known stays away, also from the session after a /clear", async () => {
  const f = await fixture()
  await savedCard(f.runtime, attemptOfPost(1))
  let written = 0
  const delivery = deliveryOn(f.runtime, {
    notification: async () => undefined,
    async card({ content }) {
      await f.row("the-card", content)
      written += 1
      return { settlement: new Promise<MessageEnd>(() => undefined) }
    },
  })
  await delivery.showOwed()
  await until("the card to be written", () => written === 1)
  await settled()
  delivery.markWaitingPersonMessages().finish([])

  const cleared = "55555555-5555-4555-8555-555555555555"
  const next = { sessionId: cleared, journalId: cleared }
  const { configDir } = f
  const runtime = createClaudeRecordRuntime({
    binding: next,
    records: createClaudeHostRecords({ binding: next, configDir }),
  })
  runtimes.add(runtime)
  await moveOwedCards(f.runtime, runtime)
  expect((await runtime.read()).owed).toEqual([])
  await until("the end of the card to be saved", async () => {
    return (await f.runtime.read()).completions.length > 0
  })
  const { completions, owed } = await f.runtime.read()
  expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["stop-not-known"])
  expect(owed).toEqual([])
})

test("a saved card of Envoy's native path keeps its debt whole where the same message waits on the relay too", async () => {
  const f = await fixture()
  const { subject, raw } = frame("elsewhere")
  const identity = frameIdentity(sessionId, renderInbound(raw, sessionId, subject))
  const handledElsewhere = { messageId: "m-1", project: "ACME", storedAt: 1 }
  const debt = { kind: "card", subject, raw, handledElsewhere } as const
  await f.runtime.owe(identity, debt)
  const delivery = deliveryOn(f.runtime, {
    notification: async () => undefined,
    async card({ content }) {
      await f.row(crypto.randomUUID(), content)
      return { settlement: new Promise<MessageEnd>(() => undefined) }
    },
  })
  const answered: string[] = []
  const later = Array.from({ length: 9 }, (_, index) => `later-${index}`)
  for (const name of ["elsewhere", ...later]) {
    void delivery.enqueue(frame(name), openDelivery).then(
      () => answered.push(name),
      () => undefined,
    )
  }
  await until("the two oldest to be answered", () => answered.length === 2)
  expect(answered).toContain("elsewhere")
  const { owed } = await f.runtime.read()
  expect(owed.find((saved) => saved.identity.eventId === identity.eventId)?.debt).toEqual(debt)
})

test("a saved card shows only in its own session, also when a try of it comes after a switch", async () => {
  const f = await fixture()
  const identity = new SessionIdentity(sessionId, "/tmp")
  const shown: string[] = []
  const delivery = createClaudeRecordDelivery({
    identity,
    runtime: () => f.runtime,
    notifier: {
      async notification({ content }) {
        shown.push(identity.id)
        await f.row("the-card", content)
      },
    },
    router: () => undefined,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const card = await savedCard(f.runtime, frame("waits"))
  identity.set("another-session")
  const tried = await delivery.enqueue(card, openDelivery).then(
    () => "shown",
    () => "refused",
  )
  expect({ tried, shown }).toEqual({ tried: "refused", shown: [] })

  identity.set(sessionId)
  await delivery.showOwed()
  await until("the card to be handled", async () => (await f.runtime.read()).owed.length === 0)
  expect(shown).toEqual([sessionId])
})

test("a host without the bridge, whose records name no row by an input, shows a person's card", async () => {
  const f = await fixture()
  const { recordPersonAttribution: _, ...records } = f.records
  const runtime = createClaudeRecordRuntime({ binding, records, storeRetryMs: 1, rowPollMs: 1 })
  runtimes.add(runtime)
  const inputs: (string | undefined)[] = []
  const delivery = deliveryOn(runtime, {
    async notification({ content, inputUuid }) {
      inputs.push(inputUuid)
      await f.row("the-card", content)
    },
  })
  const raw = personPostFrame({
    session: sessionId,
    eventId: "event-1",
    postId: "44444444-4444-4444-8444-444444444444",
    body: "Look at the build.",
  })
  expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
  expect(inputs).toEqual([undefined])
})

test.each([
  ["the session's own copy", [subject], 1],
  ["the quiet copy of the issue", ["issue"], 0],
  ["the quiet copy, then the session's own", ["issue", subject], 1],
  ["the session's own copy, then the quiet one", [subject, "issue"], 1],
] as const)(
  "of one Dispatch event, %s shows as many cards as its own copies",
  async (_, topics, cards) => {
    const f = await fixture()
    const shown: string[] = []
    const delivery = deliveryOn(f.runtime, {
      async notification({ content }) {
        shown.push(content)
        await f.row(`row-${shown.length}`, content)
      },
    })
    const actor = { kind: "user", id: "alice" }
    for (const each of topics) {
      const topic =
        each === "issue" ? "notifications.dispatch.issue.CORE.CORE-1.message.created" : each
      const raw = JSON.stringify({
        event_id: "dispatch-7",
        source: "dispatch",
        source_event_id: "7",
        topic,
        dedupe_key: "dispatch-7",
        issued_at: 1_760_000_000_000,
        payload_summary: "CORE-1 message",
        payload: JSON.stringify({
          id: 7,
          seq: 7,
          issue_key: "CORE-1",
          type: "message.created",
          actor,
          notify: false,
          quiet: true,
          created_at: "2026-11-02T00:00:00Z",
          payload: {
            id: "44444444-4444-4444-8444-444444444444",
            issue_key: "CORE-1",
            author: actor,
            body: "the words",
            created_at: "2026-11-02T00:00:00Z",
          },
        }),
      })
      expect(await delivery.enqueue({ subject: topic, raw }, openDelivery)).toBe(true)
    }
    expect(shown).toHaveLength(cards)
  },
)

test("the inbox lists two messages that share an event id, and a repeat of one of them once", async () => {
  const f = await fixture()
  let rows = 0
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) {
      rows += 1
      await f.row(`row-${rows}`, content)
    },
  })
  const from = (source_session: string) => ({
    subject,
    raw: JSON.stringify({ ...JSON.parse(frame("shared").raw), source_session }),
  })
  for (const sender of ["sender", "another", "sender"]) {
    expect(await delivery.enqueue(from(sender), openDelivery)).toBe(true)
  }
  expect(delivery.inbox().map((entry) => entry.from)).toEqual(["another", "sender"])
})

test("burst admits distinct messages while an earlier row waits", async () => {
  const f = await fixture()
  const shown: string[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) {
      shown.push(content)
    },
  })
  const first = delivery.enqueue(frame("first"), openDelivery)
  const second = delivery.enqueue(frame("second"), openDelivery)
  await until("both messages admitted", () => shown.length === 2)
  let finished = false
  void first.then(() => {
    finished = true
  })
  await settled()
  expect(finished).toBe(false)
  const [firstShown, secondShown] = shown
  if (firstShown === undefined || secondShown === undefined)
    throw new Error("expected two shown cards")
  await f.row("one", firstShown)
  await f.row("two", secondShown)
  expect(await first).toBe(true)
  expect(await second).toBe(true)
})

test("cross-sequence copies join one pending effect and completion", async () => {
  const f = await fixture()
  const shown: string[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) {
      shown.push(content)
    },
  })
  const first = delivery.enqueue(frame("copy"), openDelivery)
  const second = delivery.enqueue(frame("copy"), openDelivery)
  await until("one handover", () => shown.length === 1)
  await settled()
  expect(shown).toHaveLength(1)
  const [copied] = shown
  if (copied === undefined) throw new Error("expected one shown card")
  await f.row("one", copied)
  await Promise.all([first, second])
  expect((await f.runtime.read()).completions).toHaveLength(1)
})

test("restart after the row before completion does not hand over again", async () => {
  const f = await fixture()
  const identity = {
    sessionId,
    source: "agent",
    sessionMail: true,
    sender: "sender",
    wordsDigest: digestOfWords(JSON.stringify(["recover"])),
    eventId: "recover",
  }
  const prepared = await f.records.prepareCard(
    identity,
    "envoy:\n  from: sender\n  source_session: sender\n  id: recover\n  summary: recover",
  )
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await f.row("one", prepared.value)
  const restarted = runtimeOn(
    createClaudeHostRecords({
      binding,
      configDir: f.configDir,
      transcriptPath: f.transcriptPath,
    }),
  )
  let copies = 0
  const delivery = deliveryOn(restarted, {
    async notification() {
      copies++
    },
  })
  expect(await delivery.enqueue(frame("recover"), openDelivery)).toBe(true)
  expect(copies).toBe(0)
  expect((await restarted.read()).completions).toHaveLength(1)
})

test("a keyed gap is recorded only once its row is saved, and a restart does not show it again", async () => {
  const f = await fixture()
  const gapId = JSON.stringify(["stream-1", 7])
  const notice = { kind: "retention_gap", message: "older messages may be missing" } as const
  const shown: string[] = []
  const notifier: ChannelNotifier = {
    async notification({ content }) {
      shown.push(content)
    },
  }
  const telling = recordClaudeGap(f.runtime, notifier, notice, gapId, () => undefined)
  await until("the gap's notice", () => shown.length === 1)
  expect((await f.runtime.read()).gaps.size).toBe(0)
  await f.row("gap-row", shown[0] ?? "")
  await telling
  expect((await f.runtime.read()).gaps.has(gapId)).toBe(true)
  const restarted = runtimeOn(
    createClaudeHostRecords({
      binding,
      configDir: f.configDir,
      transcriptPath: f.transcriptPath,
    }),
  )
  await recordClaudeGap(restarted, notifier, notice, gapId, () => undefined)
  expect(shown).toHaveLength(1)
})

test("a gap's notice that waits for a request ends once its session is left, and stays unrecorded", async () => {
  const f = await fixture()
  const gapId = JSON.stringify(["stream-1", 7])
  const notice = { kind: "retention_gap", message: "older messages may be missing" } as const
  const settlement = new Promise<MessageEnd>(() => undefined)
  let isLeft = false
  let shown = 0
  let telling = "waits"
  const notifier: ChannelNotifier = {
    notification: async () => undefined,
    async card() {
      shown += 1
      return { settlement }
    },
  }
  void recordClaudeGap(f.runtime, notifier, notice, gapId, () => {
    if (isLeft) throw new Error("the session was left")
  }).catch(() => {
    telling = "ended"
  })
  await until("the gap's notice", () => shown === 1)
  isLeft = true
  let rounds = 0
  const other = { sessionId, source: "github", eventId: "another" } as const
  const anotherWait = f.runtime.carriedEnd(other, settlement, () => {
    rounds += 1
  })
  anotherWait.catch(() => undefined)
  await until("twenty rounds of another wait", () => rounds >= 20)
  expect(telling).toBe("ended")
  expect((await f.runtime.read()).gaps.size).toBe(0)
})

test("a session's message whose payload is an object is completed by its row", async () => {
  const f = await fixture()
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) {
      await f.row("one", content)
    },
  })
  const raw = JSON.stringify({
    source: "agent",
    source_session: "sender",
    event_id: "structured",
    topic: subject,
    payload_summary: "build state",
    payload: JSON.stringify({ state: "green", failed: 0 }),
  })
  expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
  expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("conversation")
})

test("an outage after handover keeps the effect pending without another handover", async () => {
  const f = await fixture()
  let offline = false
  let blocked = false
  const runtime = runtimeOn({
    ...f.records,
    append: async (address, batch) => {
      if (offline) {
        blocked = true
        return { kind: "unavailable", reason: "save unavailable" }
      }
      return f.records.append(address, batch)
    },
  })
  let copies = 0
  const delivery = deliveryOn(runtime, {
    async notification({ content }) {
      copies++
      offline = true
      await f.row("one", content)
    },
  })
  let done = false
  const pending = delivery.enqueue(frame("outage"), openDelivery)
  pending.then(() => {
    done = true
  })
  await until("completion save held by outage", () => blocked)
  await settled()
  expect(done).toBe(false)
  expect(copies).toBe(1)
  offline = false
  await pending
  expect((await runtime.read()).completions).toHaveLength(1)
})

test("a row that the store cannot confirm holds the next message, and both go on once it can", async () => {
  const f = await fixture()
  const refused = Promise.withResolvers<void>()
  let answers = false
  let tries = 0
  const runtime = runtimeOn({
    ...f.records,
    async confirmRow(address, row) {
      if (answers) return await f.records.confirmRow(address, row)
      tries += 1
      refused.resolve()
      return { kind: "unavailable", reason: "the store is down" }
    },
  })
  const shown: string[] = []
  const delivery = deliveryOn(runtime, {
    async notification({ content }) {
      shown.push(content)
      await f.row(`row-${shown.length}`, content)
    },
  })
  const first = delivery.enqueue(frame("first"), openDelivery)
  await refused.promise
  const second = delivery.enqueue(frame("second"), openDelivery)
  const before = tries
  await until("twenty more refusals", () => tries >= before + 20)
  expect(shown).toHaveLength(1)
  answers = true
  expect(await Promise.all([first, second])).toEqual([true, true])
  expect(shown).toHaveLength(2)
  expect((await runtime.read()).completions).toHaveLength(2)
})

test.each([
  ["a session's message", frame("odd")],
  [
    "a person's message",
    {
      subject,
      raw: personPostFrame({
        session: sessionId,
        eventId: "odd",
        postId: "44444444-4444-4444-8444-444444444444",
        body: "Look at the build.",
      }),
    },
  ],
])(
  "%s whose own row is not there when it is confirmed does not stop the next one",
  async (_kind, odd) => {
    const f = await fixture()
    const written = Promise.withResolvers<void>()
    const ended = runtimeOn({
      ...f.records,
      append: async (address, batch) =>
        batch.some(({ kind }) => kind === "completion")
          ? { kind: "unavailable", reason: "the process ends here" }
          : await f.records.append(address, batch),
    })
    const unfinished = deliveryOn(ended, {
      async notification({ content }) {
        await f.row("odd-row", content)
        written.resolve()
      },
    })
      .enqueue(odd, openDelivery)
      .catch(() => "ended")
    await written.promise
    await ended.close()
    expect(await unfinished).toBe("ended")

    let gone = true
    const restarted = runtimeOn({
      ...f.records,
      confirmRow: async (address, row) =>
        gone && row.location.kind === "bytes" && row.location.startByte === 0
          ? { kind: "absent" }
          : await f.records.confirmRow(address, row),
    })
    const shown: string[] = []
    const delivery = deliveryOn(restarted, {
      async notification({ content }) {
        shown.push(content)
        await f.row("next-row", content)
      },
    })
    const again = delivery.enqueue(odd, openDelivery)
    await delivery.enqueue(frame("next"), openDelivery)
    expect(shown).toEqual([expect.stringContaining("summary: next")])
    gone = false
    expect(await again).toBe(true)
    expect(shown).toHaveLength(1)
  },
)

test("a row that is away is looked for less and less often, and another message's row starts at the short pause", async () => {
  const f = await fixture()
  const card = (eventId: string): HandledIdentity => ({ sessionId, source: "github", eventId })
  await f.row("row", await f.runtime.card(card("first"), "envoy:\n  id: first\n  from: github"))
  const effect = await f.runtime.row(card("first"), () => undefined)
  const looks = new Map<string, number>()
  let isAway = true
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...f.records,
      async findRow(_address, { eventId = "" }) {
        looks.set(eventId, (looks.get(eventId) ?? 0) + 1)
        return { kind: "found", value: effect.row }
      },
      confirmRow: async () => (isAway ? { kind: "absent" } : { kind: "found", value: effect }),
    },
  })
  runtimes.add(runtime)
  const answers: unknown[] = []
  const look = async (eventId: string): Promise<void> => {
    const answer = await runtime.find(card(eventId)).catch((error: unknown) => error)
    answers.push(answer)
  }
  const step = { each: () => void jest.advanceTimersByTime(250) }
  jest.useFakeTimers()
  try {
    const from = Date.now()
    void look("first")
    await settled()
    await turnsUntil("five minutes", () => Date.now() - from >= 300_000, step)
    void look("second")
    await settled()
    jest.advanceTimersByTime(250)
    await settled()
    expect(Object.fromEntries(looks)).toEqual({ first: 16, second: 2 })

    isAway = false
    const backAt = Date.now()
    await turnsUntil("both answers", () => answers.length === 2, step)
    expect(answers).toEqual([effect, effect])
    expect(Date.now() - backAt).toBeLessThanOrEqual(30_000)
  } finally {
    jest.useRealTimers()
  }
})

test("a repeat whose row is away is confirmed less and less often, and is not shown again once the row is back", async () => {
  const f = await fixture()
  const again = frame("again")
  const identity = frameIdentity(sessionId, renderInbound(again.raw, sessionId, subject))
  await f.row("row", await f.runtime.card(identity, "envoy:\n  id: again\n  from: agent"))
  const store = storeCalls()
  const records = store.of(f.records)
  let tries = 0
  let isAway = true
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...records,
      async confirmRow(address, row) {
        if (!isAway) return await records.confirmRow(address, row)
        tries += 1
        return { kind: "absent" }
      },
    },
  })
  runtimes.add(runtime)
  const shown: string[] = []
  const delivery = deliveryOn(runtime, {
    async notification({ content }) {
      shown.push(content)
    },
  })
  let answer: unknown
  const deliver = async (): Promise<void> => {
    answer = await delivery.enqueue(again, openDelivery).catch((error: unknown) => error)
  }
  const step = {
    each: () => {
      if (store.areOver()) jest.advanceTimersByTime(250)
    },
  }
  jest.useFakeTimers()
  try {
    const from = Date.now()
    void deliver()
    await turnsUntil("the first confirmation", () => tries === 1)
    await turnsUntil("five minutes", () => Date.now() - from >= 300_000, step)
    expect(tries).toBe(16)

    isAway = false
    const backAt = Date.now()
    await turnsUntil("the answer", () => answer !== undefined, step)
    expect({ answer, shown }).toEqual({ answer: true, shown: [] })
    expect(Date.now() - backAt).toBeLessThanOrEqual(30_000)
  } finally {
    jest.useRealTimers()
  }
})

test("a closed conversation ends its waits at once, and is closed once its running store call ends", async () => {
  const f = await fixture()
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const runtime = runtimeOn({
    ...f.records,
    async append(address, batch) {
      entered.resolve()
      await release.promise
      return await f.records.append(address, batch)
    },
  })
  const saving = runtime
    .append([runtime.record("relay-position", { consumer: "stream-1", sequence: 1 })])
    .then(
      () => "saved",
      () => "ended",
    )
  await entered.promise
  let closed = false
  const closing = runtime.close().then(() => {
    closed = true
  })
  try {
    expect(await saving).toBe("ended")
    await settled()
    expect(closed).toBe(false)
  } finally {
    release.resolve()
  }
  await closing
})

test.each([
  {
    native: "may still run its next sending",
    ends: async (next: DispatchDelivery) => [{ delivery: next, end: "not-known" as const }],
    isTold: true,
  },
  {
    native: "does not know whether this sending ran",
    ends: async (next: DispatchDelivery) => [
      { delivery: { ...next, attempt: 1 }, end: "not-known" as const },
    ],
    isTold: false,
  },
  {
    native: "closes before it answers",
    ends: () => Promise.reject(new Error("the session's mail is closed")),
    isTold: true,
  },
])(
  "a Stop names no message where the native path $native, and tells its person of this sending: $isTold",
  async ({ ends, isTold }) => {
    const f = await fixture()
    const preparing = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const told: (string | undefined)[] = []
    const delivery = createClaudeRecordDelivery({
      identity: new SessionIdentity(sessionId, "/tmp"),
      runtime: () => f.runtime,
      notifier: { notification: async () => undefined },
      router: () => ({
        async prepareRecorded() {
          preparing.resolve()
          await release.promise
          return undefined
        },
        observe: () => undefined,
        idle: async () => undefined,
      }),
      reply: async (_, { error }) => {
        told.push(error)
      },
      stderr: () => undefined,
    })
    const question = renderInbound(attemptOfPost(2).raw, sessionId, subject).delivery
    if (question === undefined) throw new Error("the next sending is no person's message")
    const first = delivery.enqueue(attemptOfPost(1), openDelivery)
    await preparing.promise
    const withdrawn = delivery.markWaitingPersonMessages().finish([question.id])
    release.resolve()
    expect(await delivery.savedWithdrawals(withdrawn, ends(question))).toEqual([])
    expect(await first).toBe(true)
    await settled()
    expect(told).toEqual(isTold ? [STOP_WITHDREW] : [])
  },
)

test.each(["stays", "goes on to another session"] as const)(
  "PROOF a message that the native path took back at a Stop is told in its own session's name where the program %s",
  async (how) => {
    const f = await fixture()
    const told: string[] = []
    const identity = new SessionIdentity(sessionId, "/tmp")
    const delivery = createClaudeRecordDelivery({
      identity,
      runtime: () => f.runtime,
      notifier: { notification: async () => undefined },
      router: () => undefined,
      reply: async (_delivery, _result, recipient) => {
        told.push(recipient)
      },
      stderr: () => undefined,
    })
    const question = renderInbound(attemptOfPost(2).raw, sessionId, subject).delivery
    if (question === undefined) throw new Error("no person's message")
    if (how !== "stays") identity.set("44444444-4444-4444-8444-444444444444")
    await delivery.savedWithdrawals(undefined, Promise.resolve([{ delivery: question, end: "not-run" as const }]))
    await until("the person to hear", () => told.length > 0)
    expect(told).toEqual([sessionId])
  },
)
