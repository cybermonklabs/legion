import { afterEach, expect, jest, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  type ClaudeRecordRuntimeOptions,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import type { ChannelNotification } from "../src/envoy-channel-server"
import { settled, storeCalls } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personPostFrame } from "./dispatch-frames"
import { endSessions, mailOn } from "./mail-on-records"

const temporary = temporaryDirectories("claude-record-delivery-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const mail = (id: string, fields: object = {}): string =>
  JSON.stringify({
    source: "agent",
    source_session: "sender",
    event_id: id,
    topic: subject,
    payload_summary: id,
    ...fields,
  })
const post = (attempt: number): string =>
  personPostFrame({
    session: sessionId,
    eventId: `event-${attempt}`,
    postId: "44444444-4444-4444-8444-444444444444",
    body: "Look at the build.",
    attempt,
  })
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await endSessions()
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

async function handedOver(f: Awaited<ReturnType<typeof fixture>>, raw: string) {
  const rendered = renderInbound(raw, sessionId, subject)
  const identity = frameIdentity(sessionId, rendered, "mail:1")
  await f.runtime.append([
    f.runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  await f.runtime.handOver(identity)
  return { identity, content: await f.runtime.card(identity, rendered.content) }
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
  "a row that the process has reached is found although the row waits end during its %s",
  async (step) => {
    const f = await fixture()
    const identity = { sessionId, source: "github", eventId: "evt-row" } as const
    await f.row("one", await f.runtime.card(identity, "envoy:\n  id: evt-row\n  from: github"))
    const reached = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const held = async <T>(work: Promise<T>): Promise<T> => {
      reached.resolve()
      await release.promise
      return await work
    }
    const runtime = runtimeOn({
      ...f.records,
      findRow: (address, sought) => {
        const found = f.records.findRow(address, sought)
        return step === "findRow" ? held(found) : found
      },
      confirmRow: (address, row) => {
        const confirmed = f.records.confirmRow(address, row)
        return step === "confirmRow" ? held(confirmed) : confirmed
      },
    })
    const found = runtime.row(identity, () => undefined)
    await reached.promise
    runtime.endRowWaits()
    await settled()
    release.resolve()
    expect((await found).row.location).toMatchObject({ kind: "bytes" })
  },
)

test("the card of a direct post names the post to Claude Code, and a mention's card does not", async () => {
  const f = await fixture()
  const named: (string | undefined)[] = []
  const { give } = await mailOn(sessionId, f.transcriptPath, f.records, {
    async notification({ content, dispatchMessageId }) {
      named.push(dispatchMessageId)
      await f.row(`row-${named.length}`, content)
    },
  })
  const postId = "44444444-4444-4444-8444-444444444444"
  const mention = "55555555-5555-4555-8555-555555555555"
  const issue = { direct_session_id: null, issue_key: "CORE-1", artifact_id: null }
  for (const sent of [{ postId }, { postId: mention, owner: issue }]) {
    const raw = personPostFrame({
      session: sessionId,
      eventId: `event-${sent.postId}`,
      body: "Look at the build.",
      ...sent,
    })
    expect(await give(raw)).toBe("handled")
  }
  expect(named).toEqual([postId, undefined])
})

async function restartedWithHeldCard() {
  const f = await fixture()
  const { content } = await handedOver(f, post(1))
  let parentUuid: unknown = null
  const append = async (row: Readonly<Record<string, unknown>>) => {
    await appendFile(f.transcriptPath, `${JSON.stringify({ ...row, parentUuid })}\n`)
    parentUuid = row["uuid"]
  }
  const prompt = (uuid: string, words: string) =>
    append({ type: "user", sessionId, uuid, message: { role: "user", content: words } })
  const card = { sessionId, uuid: "row", text: content }
  await prompt("start", "begin")
  await append(storedRow("2.1.358", "held", card))
  const shown: string[] = []
  const { give } = await mailOn(sessionId, f.transcriptPath, f.records, {
    async notification(line) {
      shown.push(line.content)
      await prompt(`shown-${shown.length}`, line.content)
    },
  })
  return { append, card, give, shown }
}

test.each([
  ["comes again", 1],
  ["gets a Retry", 2],
])(
  "a card that Claude Code keeps back and that %s after a restart is answered by its line, and holds up no later mail",
  async (_, attempt) => {
    const { append, card, give, shown } = await restartedWithHeldCard()
    const waiting = give(post(attempt))
    expect(await give(mail("later"))).toBe("handled")
    await append(storedRow("2.1.358", "card", card))
    expect(await waiting).toMatch(/^handled/)
    expect(await give(post(attempt))).toBe("handled-before")
    expect(shown).toEqual([expect.stringContaining("id: later")])
  },
)

test.each([
  ["then shows once", false, 1],
  ["stays hidden where a later request carried the line after all", true, 0],
])(
  "a card that Claude Code keeps back and whose line the next request leaves out goes back to Envoy, and %s",
  async (_, isCarriedLate, shownAgain) => {
    const { append, card, give, shown } = await restartedWithHeldCard()
    const waiting = give(post(1))
    expect(await give(mail("later"))).toBe("handled")
    await append({ type: "assistant", sessionId, uuid: "answer", message: { role: "assistant" } })
    expect(await waiting).toBe("not-now")
    if (isCarriedLate) await append(storedRow("2.1.358", "card", card))
    expect(await give(post(1))).toMatch(/^handled/)
    expect(await give(post(1))).toBe("handled-before")
    expect(shown.filter((line) => line.includes("Look at the build."))).toHaveLength(shownAgain)
  },
)

test("the inbox lists two messages that share an event id, and a repeat of one of them once", async () => {
  const f = await fixture()
  let rows = 0
  const { give, session } = await mailOn(sessionId, f.transcriptPath, f.records, {
    async notification({ content }) {
      rows += 1
      await f.row(`row-${rows}`, content)
    },
  })
  const words: HostWord[] = []
  for (const source_session of ["sender", "another", "sender"]) {
    words.push(await give(mail("shared", { source_session })))
  }
  expect(words).toEqual(["handled", "handled", "handled-before"])
  expect(session.delivery.inbox().map((entry) => entry.from)).toEqual(["another", "sender"])
})

test("a session's message whose payload is an object is completed by its row", async () => {
  const f = await fixture()
  const { give } = await mailOn(sessionId, f.transcriptPath, f.records, {
    async notification({ content }) {
      await f.row("one", content)
    },
  })
  const payload = JSON.stringify({ state: "green", failed: 0 })
  expect(await give(mail("structured", { payload }))).toBe("handled")
  expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("conversation")
})

test.each([
  ["a session's message", mail("odd")],
  ["a person's message", post(1)],
])(
  "%s whose own row is not there when it is confirmed does not stop the next one",
  async (_kind, odd) => {
    const f = await fixture()
    const { content } = await handedOver(f, odd)
    await f.row("odd-row", content)
    let gone = true
    const shown: string[] = []
    const { give } = await mailOn(
      sessionId,
      f.transcriptPath,
      {
        ...f.records,
        confirmRow: async (address, row) =>
          gone && row.location.kind === "bytes" && row.location.startByte === 0
            ? { kind: "absent" }
            : await f.records.confirmRow(address, row),
      },
      {
        async notification({ content: line }) {
          shown.push(line)
          await f.row("next-row", line)
        },
      },
    )
    const again = give(odd)
    expect(await give(mail("next"))).toBe("handled")
    expect(shown).toEqual([expect.stringContaining("summary: next")])
    gone = false
    expect(await again).toMatch(/^handled/)
    expect(shown).toEqual([
      expect.stringContaining("summary: next"),
      expect.stringContaining("This may be a repeat"),
    ])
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
  const { content } = await handedOver(f, mail("again"))
  await f.row("row", content)
  const store = storeCalls()
  const records = store.of(f.records)
  let tries = 0
  let isAway = true
  const shown: ChannelNotification[] = []
  const { give, session } = await mailOn(
    sessionId,
    f.transcriptPath,
    {
      ...records,
      async confirmRow(address, row) {
        if (!isAway) return await records.confirmRow(address, row)
        tries += 1
        return { kind: "absent" }
      },
    },
    {
      async notification(notification) {
        shown.push(notification)
      },
    },
  )
  let word: unknown
  const step = {
    each: () => {
      if (store.areOver()) jest.advanceTimersByTime(250)
    },
  }
  jest.useFakeTimers()
  try {
    const from = Date.now()
    void give(mail("again")).then((given) => {
      word = given
    })
    await turnsUntil("the first confirmation", () => tries > 0)
    await turnsUntil("five minutes", () => Date.now() - from >= 300_000, step)
    expect(tries).toBe(16)

    isAway = false
    const backAt = Date.now()
    await turnsUntil("the word", () => word !== undefined, step)
    expect({ word, shown }).toEqual({ word: "handled", shown: [] })
    expect(Date.now() - backAt).toBeLessThanOrEqual(30_000)
    await settledInRealTime("the shutdown", session.shutdown())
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
    .append([runtime.record("hand-over", { identity: { sessionId, source: "github", eventId: "evt" } })])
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
