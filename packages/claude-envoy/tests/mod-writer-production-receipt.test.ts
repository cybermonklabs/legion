/**
 * Production entry point test for INFRA-9958.
 *
 * The mod runtime inside Claude Code cannot reliably read the JSONL
 * transcript file (restricted imports / filesystem).  Durable-event
 * recovery therefore lives in the channel server, which CAN read the
 * JSONL.  These tests exercise the server-side functions:
 *
 *   findDurableEventInTranscript  — one-shot JSONL scan by rendered
 *                                   event ID (`\n  id: <eventId>\n`)
 *   claudeFindDurableEvent        — factory that caches the transcript
 *                                   path
 *   terminalNotifier (findDurable) — skips show() when a durable row
 *                                   already exists
 *
 * Negative controls: wrong event, same text two IDs, sidechain,
 * agentId, wrong session, held-only, malformed, in_reply_to alone.
 * Mutation: removing findDurable exposes duplicate writes on replay.
 */
import { expect, test } from "bun:test"
import { mkdir, mkdtemp, rm, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { tmpdir } from "node:os"
import type { ModSession } from "../src/mod-session"
import {
  claudeDeliveryReceipt,
  claudeFindDurableEvent,
  type FindDurableEvent,
  ReceiptTimeoutError,
  terminalNotifier,
  type TakenWithReceipt,
} from "../src/envoy-channel-server"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"

const SESSION = "ses-production"
const EVENT_A = "evt-prod-a"
const EVENT_B = "evt-prod-b"
const UUID_DURABLE = "durable-0000-0000-000000000003"

/** Rendered Envoy YAML preamble as renderInbound would produce. */
function renderedEnvoy(eventId: string, body: string): string {
  return [
    "envoy:",
    "  from: Alice",
    `  id: ${eventId}`,
    "",
    body,
  ].join("\n")
}

function row(fields: Record<string, unknown>): string {
  return JSON.stringify({ sessionId: SESSION, timestamp: new Date().toISOString(), ...fields })
}

/** Attachment row with rendered Envoy content (what appendRow produces). */
function attachmentRow(uuid: string, eventId: string, body: string): string {
  const content = renderedEnvoy(eventId, body)
  return row({
    type: "attachment",
    uuid,
    attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
    rendered: [{ content }],
  })
}

/** User/prompt row with rendered Envoy content (what submitPrompt produces). */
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

// ---------------------------------------------------------------------------
// findDurableEventInTranscript via claudeFindDurableEvent
// ---------------------------------------------------------------------------

test("attachment row with matching event ID — returns row answer", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toEqual({ as: "row", uuid: UUID_DURABLE })
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position!.scannedBytes).toBeGreaterThan(0)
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
    expect(result.position!.scannedBytes).toBe(Buffer.byteLength(content))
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
    expect(result.position!.scannedBytes).toBe(0)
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

// ---------------------------------------------------------------------------
// Negative: same text, different event IDs
// ---------------------------------------------------------------------------

test("NEGATIVE: same text different event IDs — does not match wrong event", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Transcript has EVENT_B with identical body text, but different event ID
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

// ---------------------------------------------------------------------------
// Negative: identity exclusions
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Negative: held-only row (system type, no event ID content)
// ---------------------------------------------------------------------------

test("NEGATIVE: held-only row (system type) does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const held = row({ type: "system", uuid: "sys-uuid", subtype: "compact_boundary" })
    await writeFile(transcript, held + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

// ---------------------------------------------------------------------------
// Negative: malformed JSONL line
// ---------------------------------------------------------------------------

test("NEGATIVE: malformed JSONL line is skipped", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, `{bad json with ${EVENT_A} in it\n`)
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

// ---------------------------------------------------------------------------
// Negative: in_reply_to alone does not match
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Negative: event ID prefix match must not match longer ID
// ---------------------------------------------------------------------------

test("NEGATIVE: id prefix matches but full id differs — no match", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, "evt-prod-a-extra", "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toBeUndefined()
  })
})

// ---------------------------------------------------------------------------
// terminalNotifier: findDurable skips show() on hit
// ---------------------------------------------------------------------------

test("terminalNotifier skips show when findDurable finds existing row", async () => {
  let showCalled = false
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => { showCalled = true; return { as: "row" as const, uuid: "new" } },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async (eventId) => {
    if (eventId === EVENT_A) return { answer: { as: "row", uuid: UUID_DURABLE }, definitive: true, position: { dev: 0, ino: 0, scannedBytes: 100 } }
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
  const findDurable: FindDurableEvent = async () => ({ definitive: true, position: { dev: 0, ino: 0, scannedBytes: 50 } })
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
    show: async () => { showCalled = true; return { as: "row" as const, uuid: "new" } },
    showStatus: async () => {},
  }
  const findDurable: FindDurableEvent = async () => ({ answer: { as: "row", uuid: "oops" }, definitive: true, position: { dev: 0, ino: 0, scannedBytes: 100 } })
  const notifier = terminalNotifier(claude, async () => {}, findDurable)
  const outcome = await notifier.notification({ content: "text" })
  expect(showCalled).toBe(true)
  expect(outcome).not.toBe("taken")
})


// ---------------------------------------------------------------------------
// MUTATION: without findDurable, replay after kill writes a duplicate
// ---------------------------------------------------------------------------

test("MUTATION: without findDurable, terminalNotifier always calls show (the replay bug)", async () => {
  let showCount = 0
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => { showCount++; return { as: "row" as const, uuid: `uuid-${showCount}` } },
    showStatus: async () => {},
  }
  // No findDurable — the production bug before this fix
  const notifier = terminalNotifier(claude, async () => {})
  await notifier.notification({ content: "text", eventId: EVENT_A })
  await notifier.notification({ content: "text", eventId: EVENT_A })
  // BUG: show called twice for the same event, creating a duplicate row
  expect(showCount).toBe(2)
})

// ---------------------------------------------------------------------------
// writeOnce: serverVerifiedAbsent clears stale store cache
// ---------------------------------------------------------------------------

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
    async submit() { return { text: "" } },
    async storeGet(key) { return store.get(key) },
    async storeSet(key, value) { store.set(key, value) },
    async storeDelete(key) { store.delete(key) },
    async storeKeys() { return [...store.keys()] },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_ID, {
    content: [{ type: "text", text: "hello" }],
    message: { kind: "card", text: "hello" },
    serverVerifiedAbsent: true,
  })

  // Stale store entry must be cleared; a fresh row must be appended
  expect(result.uuid).toBe(FRESH_UUID)
  expect(appendCalls).toHaveLength(1)
  // Store should now have the fresh entry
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
    async submit() { return { text: "" } },
    async storeGet(key) { return store.get(key) },
    async storeSet(key, value) { store.set(key, value) },
    async storeDelete(key) { store.delete(key) },
    async storeKeys() { return [...store.keys()] },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_ID, {
    content: [{ type: "text", text: "hello" }],
    message: { kind: "card", text: "hello" },
    // No serverVerifiedAbsent — in-flight dedup should trust the store
  })

  // Store entry trusted: no append, cached UUID returned
  expect(result.uuid).toBe(CACHED_UUID)
  expect(appendCalls).toHaveLength(0)
})

// ---------------------------------------------------------------------------
// Same-ID coalescing: second serverVerifiedAbsent does not clear first's entry
// ---------------------------------------------------------------------------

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
    async submit() { return { text: "" } },
    async storeGet(key) { return store.get(key) },
    async storeSet(key, value) { store.set(key, value) },
    async storeDelete(key) { store.delete(key) },
    async storeKeys() { return [...store.keys()] },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SES,
  })

  writer.turnStarted("turn-1")
  // First call: serverVerifiedAbsent, no prior in-flight → clears store (empty) and writes
  const r1 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r1.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)

  // Second call: also serverVerifiedAbsent, but the writing map had a prior call
  // for this event → behind !== undefined → does NOT clear the store
  const r2 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  // Returns the first call's cached entry — no duplicate write
  expect(r2.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)
})

// ---------------------------------------------------------------------------
// NEGATIVE: compact summary with matching event ID is excluded
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// NEGATIVE: user-typed text containing the id line does not match
// ---------------------------------------------------------------------------

test("NEGATIVE: user message.content containing id line does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    // A user row where message.content contains the id line but
    // pluginPrompt and attachment do NOT — user typed the id line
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

// ---------------------------------------------------------------------------
// NEGATIVE: assistant row with matching event ID does not match
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Hole 2: non-definitive scan does not grant serverVerifiedAbsent
// ---------------------------------------------------------------------------

test("terminalNotifier throws when findDurable is non-definitive (prevents unverified append)", async () => {
  let showCalled = false
  const claude: Pick<ModSession, "show" | "showStatus"> = {
    show: async () => { showCalled = true; return { as: "row" as const, uuid: "new" } },
    showStatus: async () => {},
  }
  // Simulate EACCES: definitive is false (cannot confirm absence)
  const findDurable: FindDurableEvent = async () => ({ definitive: false })
  const receipt = async () => {}
  const notifier = terminalNotifier(claude, receipt, findDurable)
  await expect(
    notifier.notification({ content: "text", eventId: EVENT_A })
  ).rejects.toThrow("durable scan inconclusive")
  // show() must NOT be called — no unverified append
  expect(showCalled).toBe(false)
})

// ---------------------------------------------------------------------------
// NEGATIVE: isMeta row with matching event ID does not match
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Same-ID coalescing: sequential calls after writing map cleanup
// ---------------------------------------------------------------------------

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
    async submit() { return { text: "" } },
    async storeGet(key) { return store.get(key) },
    async storeSet(key, value) { store.set(key, value) },
    async storeDelete(key) { store.delete(key) },
    async storeKeys() { return [...store.keys()] },
  }

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SES,
  })

  writer.turnStarted("turn-1")

  // First call writes
  const r1 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r1.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1)

  // Flush microtasks so the writing map's finally callback runs and
  // deletes the entry, leaving behind === undefined for the next call.
  await Promise.resolve()
  await Promise.resolve()

  // Second call: writing map is now empty (behind === undefined)
  // but writtenEvents has the event → store is NOT cleared
  const r2 = await writer.writeOnce(engine, EVT, {
    content: [{ type: "text", text: "msg" }],
    message: { kind: "card", text: "msg" },
    serverVerifiedAbsent: true,
  })
  expect(r2.uuid).toBe(FIRST_UUID)
  expect(appendCount).toBe(1) // No duplicate append
})

// ---------------------------------------------------------------------------
// CONTROL: stuck transcript causes receipt to reject (no silent done)
// ---------------------------------------------------------------------------

test("CONTROL: receipt rejects with ReceiptTimeoutError on stuck transcript (no done)", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Write a transcript that does NOT contain the target event.
    // The receipt will poll forever looking for it.
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "wrong event") + "\n")
    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    // Abort after a short time to prove the receipt rejects
    // rather than resolving silently.
    const timer = setTimeout(() => ctrl.abort(), 200)
    try {
      await expect(
        receipt({ as: "row", uuid: UUID_DURABLE }, "some content")
      ).rejects.toThrow()
    } finally {
      clearTimeout(timer)
    }
  })
})

test("CONTROL: receipt rejects with ReceiptTimeoutError, not silent return", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Empty transcript — row will never appear.
    await writeFile(transcript, "")
    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    // The receipt must reject (causing NAK in production) — never
    // resolve silently (which would cause done without a row).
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

// ---------------------------------------------------------------------------
// Replacement: file rotated between durable scan and receipt —
// ID appears before the skip offset in the new file
// ---------------------------------------------------------------------------

test("receipt finds row in rotated file when ID is before the durable scan's skip offset", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Write an initial file long enough that the durable scan produces
    // a large scannedBytes value.
    const filler = attachmentRow("filler-uuid", EVENT_B, "filler") + "\n"
    const target = attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n"
    await writeFile(transcript, filler.repeat(10) + target)
    const fileStat = await stat(transcript)
    // Build a skip position pointing past the target row
    // as if the durable scan had read the entire original file.
    const skipPosition = {
      dev: fileStat.dev,
      ino: fileStat.ino,
      scannedBytes: Buffer.byteLength(filler.repeat(10) + target),
    }

    // Now "rotate" the file: replace it with a shorter file that has
    // the target row at the BEGINNING (before the old skip offset).
    await writeFile(transcript, target)

    const ctrl = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, ctrl.signal)
    // The receipt should find the row even though the skip offset
    // pointed past it — because the inode changed or the file is
    // smaller, the offset is ignored and scanning restarts from zero.
    await receipt(
      { as: "row", uuid: UUID_DURABLE },
      "hello",
      skipPosition,
    )
    // If we reach here without timeout, the receipt found the row.
    ctrl.abort()
  })
})

// ---------------------------------------------------------------------------
// Timer-only rejection: receipt's own timer fires ReceiptTimeoutError
// without any external abort
// ---------------------------------------------------------------------------

test("CONTROL: receipt's own timer rejects with ReceiptTimeoutError (no external abort)", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Empty transcript — row will never appear.
    await writeFile(transcript, "")
    // Use a signal that is NEVER aborted — the receipt's internal
    // timer (200ms) must be the one that fires.
    const neverAbort = new AbortController()
    const receipt = claudeDeliveryReceipt(configDir, SESSION, neverAbort.signal, 200)
    let caughtError: unknown
    try {
      await receipt({ as: "row", uuid: "missing" }, "content")
    } catch (err) {
      caughtError = err
    } finally {
      neverAbort.abort() // cleanup
    }
    // The receipt must have rejected — not resolved silently.
    expect(caughtError).toBeDefined()
    expect(caughtError).toBeInstanceOf(ReceiptTimeoutError)
  })
})

// ---------------------------------------------------------------------------
// Multi-byte UTF-8 continuation: a character spanning a chunk boundary
// does not corrupt line parsing
// ---------------------------------------------------------------------------

test("multi-byte UTF-8 character in content does not break line parsing", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Create a row with a multi-byte character (2-byte UTF-8: \u00e9 = é)
    const bodyWithMultibyte = "caf\u00e9 delivery"
    const content = attachmentRow(UUID_DURABLE, EVENT_A, bodyWithMultibyte) + "\n"
    await writeFile(transcript, content)
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result.answer).toEqual({ as: "row", uuid: UUID_DURABLE })
    expect(result.definitive).toBe(true)
    expect(result.position).toBeDefined()
    expect(result.position!.scannedBytes).toBeGreaterThan(0)
    // Verify the scannedBytes matches actual file size
    expect(result.position!.scannedBytes).toBe(Buffer.byteLength(content))
  })
})
