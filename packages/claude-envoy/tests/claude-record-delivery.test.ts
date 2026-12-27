import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  createClaudeRecordRuntime,
  createClaudeRecordDelivery,
  type ClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import type { ChannelNotifier } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { openDelivery, settled } from "./channel-session-harness"

const temporary = temporaryDirectories("claude-record-delivery-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const frame = (id: string) => ({
  subject,
  raw: JSON.stringify({
    source: "agent", source_session: "sender", event_id: id, topic: subject,
    payload_summary: id,
  }),
})
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(() => {
  for (const runtime of runtimes) runtime.close()
  runtimes.clear()
})
function runtimeOn(records: ReturnType<typeof createClaudeHostRecords>): ClaudeRecordRuntime {
  const runtime = createClaudeRecordRuntime({ binding, records, storeRetryMs: 1, rowPollMs: 1 })
  runtimes.add(runtime)
  return runtime
}
function deliveryOn(runtime: ClaudeRecordRuntime, notifier: ChannelNotifier) {
  return createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"), runtime: () => runtime, notifier,
    router: () => undefined, reply: async () => undefined, stderr: () => undefined,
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
    await appendFile(transcriptPath, JSON.stringify({
      type: "user", sessionId, uuid, message: { role: "user", content },
    }) + "\n")
    runtime.rowsChanged()
  }
  return { records, runtime, row, configDir, transcriptPath }
}

test("record outage before admission makes no harness effect", async () => {
  const f = await fixture()
  let offline = true
  const runtime = runtimeOn({
    ...f.records,
    read: async (address) => offline
      ? { kind: "unavailable", reason: "offline" }
      : f.records.read(address),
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

test("burst admits distinct messages while an earlier row waits", async () => {
  const f = await fixture()
  const shown: string[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) { shown.push(content) },
  })
  const first = delivery.enqueue(frame("first"), openDelivery)
  const second = delivery.enqueue(frame("second"), openDelivery)
  await until("both messages admitted", () => shown.length === 2)
  let finished = false
  void first.then(() => { finished = true })
  await settled()
  expect(finished).toBe(false)
  await f.row("one", shown[0]!)
  await f.row("two", shown[1]!)
  expect(await first).toBe(true)
  expect(await second).toBe(true)
})

test("cross-sequence copies join one pending effect and completion", async () => {
  const f = await fixture()
  const shown: string[] = []
  const delivery = deliveryOn(f.runtime, {
    async notification({ content }) { shown.push(content) },
  })
  const first = delivery.enqueue(frame("copy"), openDelivery)
  const second = delivery.enqueue(frame("copy"), openDelivery)
  await until("one handover", () => shown.length === 1)
  await settled()
  expect(shown).toHaveLength(1)
  await f.row("one", shown[0]!)
  await Promise.all([first, second])
  expect((await f.runtime.read()).completions).toHaveLength(1)
})

test("restart after the row before completion does not hand over again", async () => {
  const f = await fixture()
  const identity = {
    sessionId, source: "agent", sessionMail: true, sender: "sender",
    words: "recover", eventId: "recover",
  }
  const prepared = await f.records.prepareCard(identity,
    "envoy:\n  from: sender\n  source_session: sender\n  id: recover\n  summary: recover")
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await f.row("one", prepared.value)
  const restarted = runtimeOn(createClaudeHostRecords({
    binding, configDir: f.configDir, transcriptPath: f.transcriptPath,
  }))
  let copies = 0
  const delivery = deliveryOn(restarted, { async notification() { copies++ } })
  expect(await delivery.enqueue(frame("recover"), openDelivery)).toBe(true)
  expect(copies).toBe(0)
  expect((await restarted.read()).completions).toHaveLength(1)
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
  pending.then(() => { done = true })
  await until("completion save held by outage", () => blocked)
  await settled()
  expect(done).toBe(false)
  expect(copies).toBe(1)
  offline = false
  await pending
  expect((await runtime.read()).completions).toHaveLength(1)
})

test("closing a conversation ends its wait on a store that never answers", async () => {
  const f = await fixture()
  const runtime = runtimeOn({ ...f.records, append: () => new Promise<never>(() => undefined) })
  const saving = runtime
    .append([runtime.record("relay-position", { consumer: "stream-1", sequence: 1 })])
    .then(
      () => "saved",
      () => "ended",
    )
  await settled()
  runtime.close()
  expect(await saving).toBe("ended")
})
