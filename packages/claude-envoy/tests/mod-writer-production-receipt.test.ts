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
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { tmpdir } from "node:os"
import type { ModSession } from "../src/mod-session"
import {
  claudeFindDurableEvent,
  type FindDurableEvent,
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
    expect(result).toEqual({ as: "row", uuid: UUID_DURABLE })
  })
})

test("user row with matching event ID — returns prompt answer", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", EVENT_A, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result).toEqual({ as: "prompt" })
  })
})

test("no matching event — returns undefined", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result).toBeUndefined()
  })
})

test("empty transcript — returns undefined", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, "")
    const find = claudeFindDurableEvent(configDir, SESSION)
    const result = await find(EVENT_A)
    expect(result).toBeUndefined()
  })
})

test("transcript not yet created — returns undefined", async () => {
  await withTranscript(async (configDir, _transcript) => {
    // Don't write the transcript file — it doesn't exist
    const find = claudeFindDurableEvent(configDir, "ses-nonexistent")
    const result = await find(EVENT_A)
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    expect(result).toBeUndefined()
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
    if (eventId === EVENT_A) return { as: "row", uuid: UUID_DURABLE }
    return undefined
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
  const findDurable: FindDurableEvent = async () => undefined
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
  const findDurable: FindDurableEvent = async () => ({ as: "row", uuid: "oops" })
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
