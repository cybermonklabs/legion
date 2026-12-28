import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  recordClaudeGap,
} from "../src/claude-record-delivery"
import type { ChannelNotifier } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { openDelivery, settled } from "./channel-session-harness"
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
function runtimeOn(records: ReturnType<typeof createClaudeHostRecords>): ClaudeRecordRuntime {
  const runtime = createClaudeRecordRuntime({ binding, records, storeRetryMs: 1, rowPollMs: 1 })
  runtimes.add(runtime)
  return runtime
}
function deliveryOn(runtime: ClaudeRecordRuntime, notifier: ChannelNotifier) {
  return createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier,
    router: () => undefined,
    reply: async () => undefined,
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

test("record outage before admission makes no harness effect", async () => {
  const f = await fixture()
  let offline = true
  const runtime = runtimeOn({
    ...f.records,
    read: async (address) =>
      offline ? { kind: "unavailable", reason: "offline" } : f.records.read(address),
  })
  const shown: string[] = []
  const delivery = deliveryOn(runtime, {
    async notification({ content }) {
      shown.push(content)
      await f.row("one", content)
    },
  })
  const pending = delivery.enqueue(frame("one"), openDelivery)
  await settled()
  expect(shown).toEqual([])
  offline = false
  expect(await pending).toBe(true)
  expect(shown).toHaveLength(1)
})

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
    words: "recover",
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
  const telling = recordClaudeGap(f.runtime, notifier, notice, gapId)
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
  await recordClaudeGap(restarted, notifier, notice, gapId)
  expect(shown).toHaveLength(1)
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
