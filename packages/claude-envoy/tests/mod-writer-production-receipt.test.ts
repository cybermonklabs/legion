import { expect, test } from "bun:test"
import { mkdir, mkdtemp, rename, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import {
  claudeDeliveryReceipt,
  claudeFindDurableEvent,
  claudeSessionNotifier,
  type FindDurableEvent,
  ReceiptTimeoutError,
  type TakenWithReceipt,
  terminalNotifier,
} from "../src/envoy-channel-server"
import type { ModSession } from "../src/mod-session"

const SESSION = "ses-production"
const EVENT_A = "evt-prod-a"
const EVENT_B = "evt-prod-b"
const UUID_DURABLE = "durable-0000-0000-000000000003"

function renderedEnvoy(eventId: string, body: string): string {
  return ["envoy:", "  from: Alice", `  id: ${eventId}`, "", body].join("\n")
}

function row(fields: Record<string, unknown>): string {
  return JSON.stringify({ sessionId: SESSION, timestamp: new Date().toISOString(), ...fields })
}

function attachmentRow(uuid: string, eventId: string, body: string): string {
  const content = renderedEnvoy(eventId, body)
  return row({
    type: "attachment",
    uuid,
    attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
    rendered: [{ content }],
  })
}

function userRow(uuid: string, eventId: string, body: string): string {
  const content = renderedEnvoy(eventId, body)
  return row({ type: "user", uuid, message: { content }, pluginPrompt: { text: content } })
}

async function withTranscript(
  fn: (configDir: string, transcript: string) => Promise<void>,
): Promise<void> {
  const root = await mkdtemp(join(tmpdir(), "prod-receipt-"))
  const projectDir = join(root, "projects", "abc123")
  await mkdir(projectDir, { recursive: true })
  const transcript = join(projectDir, `${SESSION}.jsonl`)
  try {
    await fn(root, transcript)
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

test("attachment row with matching event ID — returns row answer", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toEqual({ as: "row", uuid: UUID_DURABLE })
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position?.scannedBytes).toBeGreaterThan(0)
  })
})

test("user row with matching event ID — returns prompt answer", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", EVENT_A, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toEqual({ as: "prompt" })
  })
})

test("no matching event — answer is undefined, position covers file", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n"
    await writeFile(transcript, content)
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position?.scannedBytes).toBe(Buffer.byteLength(content))
  })
})

test("empty transcript — answer is undefined, position has scannedBytes 0", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, "")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position?.scannedBytes).toBe(0)
  })
})

test("transcript not yet created — definitive true, no position", async () => {
  await withTranscript(async (configDir, _transcript) => {
    const find = claudeFindDurableEvent(configDir, "ses-nonexistent")
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
    expect(result.definitive).toBe(true)
    expect(result.position).toBeUndefined()
  })
})

test("NEGATIVE: same text different event IDs — does not match wrong event", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: sidechain row with matching event ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const sc = JSON.stringify({
      sessionId: SESSION,
      type: "attachment",
      uuid: UUID_DURABLE,
      isSidechain: true,
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, sc + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: agentId row with matching event ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const agent = JSON.stringify({
      sessionId: SESSION,
      type: "attachment",
      uuid: UUID_DURABLE,
      agentId: "sub-agent-1",
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, agent + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: wrong session ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const wrong = JSON.stringify({
      sessionId: "ses-wrong",
      type: "attachment",
      uuid: UUID_DURABLE,
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, wrong + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: held-only row (system type) does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const held = row({ type: "system", uuid: "sys-uuid", subtype: "compact_boundary" })
    await writeFile(transcript, held + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: malformed JSONL line is skipped", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, `{bad json with ${EVENT_A} in it\n`)
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: in_reply_to contains the event ID but id field does not — no match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = [
      "envoy:",
      "  from: Alice",
      "  id: evt-different",
      "  reply_with:",
      "    tool: envoy_send",
      "    args:",
      `      in_reply_to: ${EVENT_A}`,
      "      message: ...",
    ].join("\n")
    const wrongIdRow = row({
      type: "attachment",
      uuid: "wrong-id-uuid",
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, wrongIdRow + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: id prefix matches but full id differs — no match", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, "evt-prod-a-extra", "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("terminalNotifier skips show when findDurable finds existing row", async () => {
  let showCalled = false
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => {
      showCalled = true
      return { as: "row" as const, uuid: "new" }
    },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async (eventId) => {
    if (eventId === EVENT_A)
      return {
        answer: { as: "row", uuid: UUID_DURABLE },
        definitive: true,
        position: { dev: 0, ino: 0, scannedBytes: 100 },
      }
    return { definitive: true, position: { dev: 0, ino: 0, scannedBytes: 100 } }
  }
  const notifier = terminalNotifier(claude, async () => {}, findDurable)
  const outcome = await notifier.notification({
    content: "text",
    eventId: EVENT_A,
  })
  expect(showCalled).toBe(false)
  expect(outcome).toBe("taken")
})

test("terminalNotifier passes serverVerifiedAbsent when findDurable returns undefined", async () => {
  let receivedAbsent: true | undefined
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async (card) => {
      receivedAbsent = card.serverVerifiedAbsent
      return { as: "row" as const, uuid: "new" }
    },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async () => ({
    definitive: true,
    position: { dev: 0, ino: 0, scannedBytes: 50 },
  })
  const receipt = async () => {}
  const notifier = terminalNotifier(claude, receipt, findDurable)
  const outcome = await notifier.notification({
    content: "text",
    eventId: EVENT_A,
  })
  expect(receivedAbsent).toBe(true)
  expect(typeof outcome).toBe("object")
  expect((outcome as TakenWithReceipt).taken).toBe("taken")
})

test("terminalNotifier does not set serverVerifiedAbsent when no findDurable provided", async () => {
  let receivedAbsent: true | undefined
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async (card) => {
      receivedAbsent = card.serverVerifiedAbsent
      return { as: "row" as const, uuid: "new" }
    },
    showStatus: async () => {},
  }
  const notifier = terminalNotifier(claude, async () => {})
  await notifier.notification({ content: "text", eventId: EVENT_A })
  expect(receivedAbsent).toBeUndefined()
})

test("terminalNotifier calls show when no eventId", async () => {
  let showCalled = false
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => {
      showCalled = true
      return { as: "row" as const, uuid: "new" }
    },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async () => ({
    answer: { as: "row", uuid: "oops" },
    definitive: true,
    position: { dev: 0, ino: 0, scannedBytes: 100 },
  })
  const notifier = terminalNotifier(claude, async () => {}, findDurable)
  const outcome = await notifier.notification({ content: "text" })
  expect(showCalled).toBe(true)
  expect(outcome).not.toBe("taken")
})

test("MUTATION: without findDurable, terminalNotifier always calls show (the replay bug)", async () => {
  let showCount = 0
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => {
      showCount++
      return { as: "row" as const, uuid: `uuid-${showCount}` }
    },
    showStatus: async () => {},
  }
  const notifier = terminalNotifier(claude, async () => {})
  await notifier.notification({ content: "text", eventId: EVENT_A })
  await notifier.notification({ content: "text", eventId: EVENT_A })
  expect(showCount).toBe(2)
})

test("writeOnce clears stale store entry when serverVerifiedAbsent is true", async () => {
  const SESSION = "ses-stale"
  const EVENT_ID = "evt-stale-kill"
  const STALE_UUID = "stale-uuid-0000"
  const FRESH_UUID = "fresh-uuid-0001"

  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_ID}`, { as: "row", uuid: STALE_UUID })

  const appendCalls: { uuid: string }[] = []
  const engine: WriterHost = {
    async append(args) {
      const uuid = FRESH_UUID
      appendCalls.push({ uuid })
      return { uuid, message: args.message }
    },
    async submit() {
      return { text: "" }
    },
    async rowStands() {
      return undefined
    },
    async placeOf() {
      return undefined
    },
    async storeGet(key) {
      return store.get(key)
    },
    async storeSet(key, value) {
      store.set(key, value)
    },
    async storeDelete(key) {
      store.delete(key)
    },
    async storeKeys() {
      return [...store.keys()]
    },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SESSION,
    isSessionOver: async () => false,
    claudeVersion: () => undefined,
    attribute: async () => ({ saved: true }),
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_ID, {
    content: [{ type: "text", text: "hello" }],
    message: { kind: "card", text: "hello" },
    serverVerifiedAbsent: true,
  })

  expect(result.uuid).toBe(FRESH_UUID)
  expect(appendCalls).toHaveLength(1)
  expect(store.size).toBe(0)
  writer.stepBegins()()
  writer.modelAnswered()
  writer.stepBegins()()
  await new Promise((resolve) => setImmediate(resolve))
  expect(store.get(`message:${SESSION}:${EVENT_ID}`)).toEqual({ as: "row", uuid: FRESH_UUID })
})

test("writeOnce trusts store when serverVerifiedAbsent is not set (in-flight dedup)", async () => {
  const SESSION = "ses-inflight"
  const EVENT_ID = "evt-inflight"
  const CACHED_UUID = "cached-uuid-0000"

  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_ID}`, { as: "row", uuid: CACHED_UUID })

  const appendCalls: unknown[] = []
  const engine: WriterHost = {
    async append(args) {
      appendCalls.push(args)
      return { uuid: "should-not-reach", message: args.message }
    },
    async submit() {
      return { text: "" }
    },
    async rowStands() {
      return undefined
    },
    async placeOf() {
      return undefined
    },
    async storeGet(key) {
      return store.get(key)
    },
    async storeSet(key, value) {
      store.set(key, value)
    },
    async storeDelete(key) {
      store.delete(key)
    },
    async storeKeys() {
      return [...store.keys()]
    },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SESSION,
    isSessionOver: async () => false,
    claudeVersion: () => undefined,
    attribute: async () => ({ saved: true }),
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_ID, {
    content: [{ type: "text", text: "hello" }],
    message: { kind: "card", text: "hello" },
  })

  expect(result.uuid).toBe(CACHED_UUID)
  expect(appendCalls).toHaveLength(0)
})

test("writeOnce with serverVerifiedAbsent does not clear entry written by prior in-flight call", async () => {
  const SES = "ses-coalesce"
  const EVT = "evt-coalesce"
  const FIRST_UUID = "first-uuid"

  const store = new Map<string, unknown>()
  let appendCount = 0
  const engine: WriterHost = {
    async append(args) {
      appendCount++
      return { uuid: appendCount === 1 ? FIRST_UUID : `dup-${appendCount}`, message: args.message }
    },
    async submit() {
      return { text: "" }
    },
    async rowStands() {
      return undefined
    },
    async placeOf() {
      return undefined
    },
    async storeGet(key) {
      return store.get(key)
    },
    async storeSet(key, value) {
      store.set(key, value)
    },
    async storeDelete(key) {
      store.delete(key)
    },
    async storeKeys() {
      return [...store.keys()]
    },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SES,
    isSessionOver: async () => false,
    claudeVersion: () => undefined,
    attribute: async () => ({ saved: true }),
  })

  writer.turnStarted("turn-1")
  const r1 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r1.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)

  const r2 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r2.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)
})

test("NEGATIVE: compact summary row with matching event ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const summary = JSON.stringify({
      sessionId: SESSION,
      type: "user",
      uuid: "summary-uuid",
      isCompactSummary: true,
      timestamp: new Date().toISOString(),
      message: { content },
      pluginPrompt: { text: content },
    })
    await writeFile(transcript, summary + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: user message.content containing id line does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const userTyped = JSON.stringify({
      sessionId: SESSION,
      type: "user",
      uuid: "user-typed-uuid",
      timestamp: new Date().toISOString(),
      message: { content: `\n  id: ${EVENT_A}\n`, role: "user" },
    })
    await writeFile(transcript, userTyped + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("NEGATIVE: assistant row with matching event ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const assistant = JSON.stringify({
      sessionId: SESSION,
      type: "assistant",
      uuid: "asst-uuid",
      timestamp: new Date().toISOString(),
      message: { content: [{ type: "text", text: content }] },
    })
    await writeFile(transcript, assistant + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("terminalNotifier throws when findDurable is non-definitive (prevents unverified append)", async () => {
  let showCalled = false
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => {
      showCalled = true
      return { as: "row" as const, uuid: "new" }
    },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async () => ({ definitive: false })
  const receipt = async () => {}
  const notifier = terminalNotifier(claude, receipt, findDurable)
  await expect(notifier.notification({ content: "text", eventId: EVENT_A })).rejects.toThrow(
    "durable scan inconclusive",
  )
  expect(showCalled).toBe(false)
})

test("NEGATIVE: isMeta row with matching event ID does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const meta = JSON.stringify({
      sessionId: SESSION,
      type: "user",
      uuid: "meta-uuid",
      isMeta: true,
      timestamp: new Date().toISOString(),
      message: { content },
      pluginPrompt: { text: content },
    })
    await writeFile(transcript, meta + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

test("writeOnce sequential: second serverVerifiedAbsent after first completes trusts writtenEvents", async () => {
  const SES = "ses-sequential"
  const EVT = "evt-sequential"
  const FIRST_UUID = "first-uuid"

  const store = new Map<string, unknown>()
  let appendCount = 0
  const engine: WriterHost = {
    async append(args) {
      appendCount++
      return { uuid: appendCount === 1 ? FIRST_UUID : `dup-${appendCount}`, message: args.message }
    },
    async submit() {
      return { text: "" }
    },
    async rowStands() {
      return undefined
    },
    async placeOf() {
      return undefined
    },
    async storeGet(key) {
      return store.get(key)
    },
    async storeSet(key, value) {
      store.set(key, value)
    },
    async storeDelete(key) {
      store.delete(key)
    },
    async storeKeys() {
      return [...store.keys()]
    },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SES,
    isSessionOver: async () => false,
    claudeVersion: () => undefined,
    attribute: async () => ({ saved: true }),
  })

  writer.turnStarted("turn-1")

  const r1 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r1.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)

  await Promise.resolve()
  await Promise.resolve()

  const r2 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r2.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)
})

test("CONTROL: receipt rejects with ReceiptTimeoutError on stuck transcript (no done)", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "wrong event") + "\n")
    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    const timer = setTimeout(() => ctrl.abort(), 200)
    try {
      await expect(receipt({ as: "row", uuid: UUID_DURABLE }, "some content")).rejects.toThrow()
    } finally {
      clearTimeout(timer)
    }
  })
})

test("CONTROL: receipt rejects with ReceiptTimeoutError, not silent return", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, "")
    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    const timer = setTimeout(() => ctrl.abort(), 200)
    let resolved = false
    let rejected = false
    try {
      await receipt({ as: "row", uuid: "missing-uuid" }, "content")
      resolved = true
    } catch {
      rejected = true
    } finally {
      clearTimeout(timer)
    }
    expect(resolved).toBe(false)
    expect(rejected).toBe(true)
  })
})

test("receipt finds row in rotated LONGER file when ID is before the skip offset", async () => {
  await withTranscript(async (configDir, transcript) => {
    const filler = attachmentRow("filler-uuid", EVENT_B, "filler") + "\n"
    const target = attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n"
    const originalContent = filler.repeat(5)
    await writeFile(transcript, originalContent)
    const fileStat = await stat(transcript)
    const originalSize = Buffer.byteLength(originalContent)
    const skipPosition = {
      dev: fileStat.dev,
      ino: fileStat.ino,
      scannedBytes: originalSize,
    }
    const replacement = target + filler.repeat(10)
    expect(Buffer.byteLength(replacement)).toBeGreaterThan(originalSize)
    await rename(transcript, transcript + ".old")
    await writeFile(transcript, replacement)
    const newStat = await stat(transcript)
    expect(newStat.ino).not.toBe(fileStat.ino)
    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    await receipt({ as: "row", uuid: UUID_DURABLE }, renderedEnvoy(EVENT_A, "hello"), skipPosition)
    ctrl.abort()
  })
})

test("CONTROL: receipt's own timer rejects with ReceiptTimeoutError (no external abort)", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, "")
    const neverAbort = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, neverAbort.signal, 200)
    let caughtError: unknown
    try {
      await receipt({ as: "row", uuid: "missing" }, "content")
    } catch (err) {
      caughtError = err
    } finally {
      neverAbort.abort()
    }
    expect(caughtError).toBeDefined()
    expect(caughtError).toBeInstanceOf(ReceiptTimeoutError)
  })
})

test("multi-byte UTF-8 character split at 256 KiB chunk boundary", async () => {
  await withTranscript(async (configDir, transcript) => {
    const CHUNK = 256 * 1024
    const eventWithAccent = "evt-caf\u00e9-split"
    const row = attachmentRow(UUID_DURABLE, eventWithAccent, "body") + "\n"
    const rowBytes = Buffer.from(row, "utf8")
    let eBytePos = -1
    for (let i = 0; i < rowBytes.length; i++) {
      if (rowBytes[i] === 0xc3 && i + 1 < rowBytes.length && rowBytes[i + 1] === 0xa9) {
        eBytePos = i
        break
      }
    }
    expect(eBytePos).toBeGreaterThan(0)
    const padSize = CHUNK - eBytePos - 1
    expect(padSize).toBeGreaterThan(0)
    const pad = Buffer.alloc(padSize, 0x20)
    pad[pad.length - 1] = 0x0a
    const full = Buffer.concat([pad, rowBytes])
    expect(full[CHUNK - 1]).toBe(0xc3)
    expect(full[CHUNK]).toBe(0xa9)
    await writeFile(transcript, full)
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(eventWithAccent)
    expect(result.answer).toEqual({ as: "row", uuid: UUID_DURABLE })
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position?.scannedBytes).toBe(full.length)
  })
})

const CARD = renderedEnvoy(EVENT_A, "hello")
const HEADED = `The claude-envoy plugin sent a message:\n${CARD}`
const QUOTED = `What does this mean?\n${CARD}`
const OURS = { kind: "plugin", name: "claude-envoy" }
const PARTS = (text: string) => [{ type: "text", text }]

test.each([
  { name: "a card during a turn", origin: OURS, isMeta: true, content: PARTS(CARD), found: true },
  { name: "a card to an idle session", origin: OURS, content: CARD, found: true },
  {
    name: "a card under Claude Code's line",
    origin: OURS,
    isMeta: true,
    content: PARTS(HEADED),
    found: true,
  },
  {
    name: "another plugin's card",
    origin: { ...OURS, name: "another" },
    isMeta: true,
    content: PARTS(CARD),
    found: false,
  },
  {
    name: "a person's message that quotes the card during a turn",
    origin: OURS,
    isMeta: true,
    content: PARTS(QUOTED),
    found: false,
  },
  {
    name: "a person's message that is the whole card",
    origin: { ...OURS, asUser: true },
    content: CARD,
    found: false,
  },
  {
    name: "a person's message that quotes the card to an idle session",
    origin: { ...OURS, asUser: true },
    content: QUOTED,
    found: false,
  },
])("$name, as Claude Code 2.1.311 stores it, is the card on disk: $found", async (stored) => {
  const { origin, isMeta, content, found } = stored
  await withTranscript(async (configDir, transcript) => {
    const line = row({
      type: "user",
      uuid: "stored",
      parentUuid: null,
      origin,
      isMeta,
      message: { role: "user", content },
    })
    await writeFile(transcript, `${line}\n`)
    const scan = await claudeFindDurableEvent(configDir, SESSION)(EVENT_A)
    expect(scan.answer !== undefined).toBe(found)

    const receipt = claudeDeliveryReceipt(configDir, SESSION, new AbortController().signal, 200)
    const checked = receipt({ as: "row", uuid: "stored" }, CARD)
    if (found) await checked
    else await expect(checked).rejects.toThrow("timed out")
  })
})

test.each([
  { name: "a card", words: CARD, found: true },
  { name: "a person's message that quotes the card", words: QUOTED, found: false },
])(
  "$name, as Claude Code 2.1.332 stores and saves a row, is the card on disk: $found",
  async ({ words, found }) => {
    await withTranscript(async (configDir, transcript) => {
      const rendered = [
        {
          type: "text",
          content: `<system-reminder>\nNote from the claude-envoy plugin, not from the user:\n${words}`,
        },
      ]
      for (const attachment of [
        { type: "plugin_note", content: [words] },
        { type: "plugin_note", content: [], heldContent: [words], rowUuid: "waiting" },
      ]) {
        const line = row({
          type: "attachment",
          uuid: "stored",
          parentUuid: null,
          attachment,
          rendered,
        })
        await writeFile(transcript, `${line}\n`)
        const scan = await claudeFindDurableEvent(configDir, SESSION)(EVENT_A)
        expect(scan.answer !== undefined).toBe(found)
      }
    })
  },
)

test("a card whose row Claude Code took back is written again, though the row is on disk", async () => {
  await withTranscript(async (configDir, transcript) => {
    const rows = [
      row({ type: "user", uuid: "first", parentUuid: null, message: { content: "go" } }),
      row({
        type: "user",
        uuid: "taken-back",
        parentUuid: "first",
        isMeta: true,
        origin: OURS,
        message: { role: "user", content: PARTS(CARD) },
      }),
      row({ type: "user", uuid: "newest", parentUuid: "first", message: { content: "go on" } }),
    ]
    await writeFile(transcript, `${rows.join("\n")}\n`)
    const scan = await claudeFindDurableEvent(configDir, SESSION)(EVENT_A)
    expect(scan).toMatchObject({ definitive: true })
    expect(scan.answer).toBeUndefined()
  })
})

test("a card that Claude Code saved while it waited is found by the text it holds back", async () => {
  await withTranscript(async (configDir, transcript) => {
    const saved = row({
      type: "attachment",
      uuid: "saved",
      parentUuid: null,
      attachment: {
        type: "plugin_note",
        content: [],
        heldContent: [renderedEnvoy(EVENT_A, "hello")],
        rowUuid: "waiting",
      },
    })
    await writeFile(transcript, `${saved}\n`)
    const find = claudeFindDurableEvent(configDir, SESSION)
    expect((await find(EVENT_A)).answer).toEqual({ as: "row", uuid: "saved" })
    expect((await find(EVENT_B)).answer).toBeUndefined()
  })
})

test("a card that the mod waits for no longer is done without a look into the transcript", async () => {
  const looks: unknown[] = []
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => ({ as: "row", uuid: "row", end: Promise.resolve("let go" as const) }),
    showStatus: async () => undefined,
  }
  const outcome = await terminalNotifier(
    claude,
    async (answer) => void looks.push(answer),
  ).notification({ content: "a card", eventId: EVENT_A })
  if (typeof outcome !== "object" || !("settlement" in outcome)) throw new Error("no wait")
  await outcome.settlement
  await outcome.receipt?.()
  expect(looks).toEqual([])
})

function sessionCards(options: {
  readonly configDir: string
  readonly environment?: Readonly<Record<string, string>>
  readonly sessionId: () => string
}) {
  let shown = 0
  const notifier = claudeSessionNotifier({
    claude: {
      show: async () => ({ as: "row", uuid: `row-${++shown}` }),
      showStatus: async () => undefined,
    },
    environment: {},
    signal: AbortSignal.timeout(2_000),
    ...options,
  })
  return {
    send: (eventId: string) =>
      notifier.notification({ content: renderedEnvoy(eventId, "hello"), eventId }),
    shown: () => shown,
  }
}

test("after a switch a card is looked for in the transcript of the session served by then, and one on its way in its own", async () => {
  await withTranscript(async (configDir, transcript) => {
    const next = "ses-after-clear"
    let served = SESSION
    const { send, shown } = sessionCards({ configDir, sessionId: () => served })
    const onItsWay = (await send(EVENT_A)) as TakenWithReceipt
    served = next
    const after = (await send(EVENT_B)) as TakenWithReceipt

    await writeFile(transcript, `${attachmentRow("row-1", EVENT_A, "hello")}\n`)
    await writeFile(
      join(dirname(transcript), `${next}.jsonl`),
      `${attachmentRow("row-2", EVENT_B, "hello").replace(SESSION, next)}\n`,
    )
    await Promise.all([onItsWay.receipt, after.receipt])

    expect(await send(EVENT_B)).toBe("taken")
    expect(shown()).toBe(2)
  })
})

test("a session that ENVOY_SESSION_ID names for Envoy has its cards confirmed from Claude Code's own transcript", async () => {
  await withTranscript(async (configDir, transcript) => {
    const environment = { ENVOY_SESSION_ID: "ses-for-envoy", CLAUDE_CODE_SESSION_ID: SESSION }
    const { send } = sessionCards({
      configDir,
      environment,
      sessionId: () => environment.ENVOY_SESSION_ID,
    })
    const card = (await send(EVENT_A)) as TakenWithReceipt
    await writeFile(transcript, `${attachmentRow("row-1", EVENT_A, "hello")}\n`)
    await card.receipt
    expect(await send(EVENT_A)).toBe("taken")
  })
})
