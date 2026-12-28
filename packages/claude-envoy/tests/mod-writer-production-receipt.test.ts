/**
 * Production entry point test for INFRA-9958.
 *
 * Tests createMessageWriter with the real transcript scanning callbacks
 * from mod-transcript.ts, against actual JSONL files on disk.  Matching
 * is by the exact rendered Envoy ID (`\n  id: <eventId>\n` in the TOON
 * YAML preamble), not by arbitrary text, UUID alone, or in_reply_to.
 *
 * Negative controls: wrong event, same text two IDs, held-only, malformed,
 * unknown session, association, missing and stale cache.
 * Mutation: removing production wiring exposes the stale cache bug.
 */
import { expect, test } from "bun:test"
import type { SessionAppendArgs } from "claude-code"
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { tmpdir } from "node:os"
import type { ModCallArguments, ModContentBlock } from "../hooks/mod-protocol"
import {
  checkUuidInTranscript,
  findDurableWriteInTranscript,
  findTranscript,
} from "../hooks/mod-transcript"
import {
  createMessageWriter,
  type MessageWriter,
  type WriterHost,
} from "../hooks/mod-writer"

const SESSION = "ses-production"
const EVENT_A = "evt-prod-a"
const EVENT_B = "evt-prod-b"
const UUID_STALE = "stale-prod-0000-0000-000000000001"
const UUID_FRESH = "fresh-prod-0000-0000-000000000002"
const UUID_DURABLE = "durable-0000-0000-000000000003"

function textBlock(text: string): readonly ModContentBlock[] {
  return [{ type: "text", text }]
}

function cardArgs(text: string): ModCallArguments["session.message"] {
  return { content: textBlock(text), message: { kind: "card", text } }
}

/** Rendered Envoy YAML preamble as renderInbound would produce. */
function renderedEnvoy(eventId: string, body: string): string {
  return [
    "envoy:",
    `  from: Alice`,
    `  at: "2026-12-28T00:00:00Z"`,
    `  id: ${eventId}`,
    `  reply_with:`,
    `    tool: envoy_send`,
    `    args:`,
    `      session_id: ses_sender`,
    `      in_reply_to: ${eventId}`,
    `      message: ...`,
    `  summary: ${body}`,
  ].join("\n")
}

function row(fields: Record<string, unknown>): string {
  return JSON.stringify({
    sessionId: SESSION,
    timestamp: new Date().toISOString(),
    ...fields,
  })
}

/** Attachment row with rendered Envoy content (what appendRow produces). */
function attachmentRow(uuid: string, eventId: string, body: string): string {
  const content = renderedEnvoy(eventId, body)
  return row({
    type: "attachment",
    uuid,
    attachment: {
      type: "hook_success",
      content: [{ type: "text", text: content }],
    },
    rendered: [{ content }],
  })
}

/** User/prompt row with rendered Envoy content (what submitPrompt produces). */
function userRow(uuid: string, eventId: string, body: string): string {
  const content = renderedEnvoy(eventId, body)
  return row({
    type: "user",
    uuid,
    message: { content },
    pluginPrompt: { text: content },
  })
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

function makeEngine(store: Map<string, unknown>, appendCalls: SessionAppendArgs[]): WriterHost {
  return {
    async append(args) {
      appendCalls.push(args)
      return { uuid: UUID_FRESH, message: args.message }
    },
    async submit() { return { text: "" } },
    async storeGet(key) { return store.get(key) },
    async storeSet(key, value) { store.set(key, value) },
    async storeDelete(key) { store.delete(key) },
    async storeKeys() { return [...store.keys()] },
  }
}

function productionWriter(
  engine: WriterHost,
  configDir: string,
): MessageWriter {
  return createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: async () => {},
    sessionId: () => SESSION,
    reconcileDurableRow: async (uuid) => {
      const path = await findTranscript(configDir, SESSION)
      if (path === undefined) return false
      return checkUuidInTranscript(path, SESSION, uuid)
    },
    findDurableWrite: async (eventId) => {
      const path = await findTranscript(configDir, SESSION)
      if (path === undefined) return undefined
      return findDurableWriteInTranscript(path, SESSION, eventId)
    },
  })
}

// ---------------------------------------------------------------------------
// Stale row cache: UUID present/absent in transcript
// ---------------------------------------------------------------------------

test("stale row cache cleared when UUID absent from transcript", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", "evt-other", "other text") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.deny).toBeUndefined()
    expect(result.as).toBe("row")
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

test("durable row cache confirmed when UUID present in transcript", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_STALE, EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.as).toBe("row")
    expect(result.uuid).toBe(UUID_STALE)
    expect(appendCalls).toHaveLength(0)
  })
})

// ---------------------------------------------------------------------------
// Stale prompt cache: findDurableWrite reconciles by rendered event ID
// ---------------------------------------------------------------------------

test("stale prompt cache cleared when rendered event ID absent from transcript", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("other-uuid", "evt-other", "other") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.deny).toBeUndefined()
    expect(result.as).toBe("row")
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

test("durable prompt cache confirmed when rendered event ID in transcript", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.as).toBe("prompt")
    expect(appendCalls).toHaveLength(0)
  })
})

// ---------------------------------------------------------------------------
// Absent cache: findDurableWrite recovers from crash before remember
// ---------------------------------------------------------------------------

test("absent cache with durable attachment row — recovered without re-insert", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()
    // No store entry — crash before remember, or eviction

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.as).toBe("row")
    expect(result.uuid).toBe(UUID_DURABLE)
    expect(appendCalls).toHaveLength(0)
  })
})

test("absent cache with durable prompt row — recovered as prompt", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.as).toBe("prompt")
    expect(appendCalls).toHaveLength(0)
  })
})

test("absent cache with no durable write — fresh insert", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", "evt-other", "other") + "\n")

    const store = new Map<string, unknown>()

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.deny).toBeUndefined()
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Negative control: wrong event — same text, different IDs
// ---------------------------------------------------------------------------

test("NEGATIVE: same text different event IDs — does not match wrong event", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Transcript has EVENT_B with identical body text, but different event ID
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n")

    const store = new Map<string, unknown>()
    // No store entry for EVENT_A

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // Must NOT find EVENT_B's row when searching for EVENT_A
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

test("NEGATIVE: stale prompt for event A, transcript has event B with same text — does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", EVENT_B, "hello") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // Stale prompt for EVENT_A, but transcript only has EVENT_B — must re-insert
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Negative control: identity exclusions
// ---------------------------------------------------------------------------

test("NEGATIVE: sidechain row with matching event ID does not confirm cache", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const sc = JSON.stringify({
      sessionId: SESSION,
      type: "attachment",
      uuid: UUID_STALE,
      isSidechain: true,
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, sc + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(content))

    // Sidechain excluded: UUID not found, stale cache cleared, re-inserted
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

test("NEGATIVE: agentId row with matching event ID does not confirm cache", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const agent = JSON.stringify({
      sessionId: SESSION,
      type: "attachment",
      uuid: UUID_STALE,
      agentId: "sub-agent-1",
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, agent + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(content))

    // Agent row excluded
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

test("NEGATIVE: wrong session ID does not confirm cache", async () => {
  await withTranscript(async (configDir, transcript) => {
    const content = renderedEnvoy(EVENT_A, "hello")
    const wrong = JSON.stringify({
      sessionId: "ses-wrong",
      type: "attachment",
      uuid: UUID_STALE,
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: content }] },
      rendered: [{ content }],
    })
    await writeFile(transcript, wrong + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(content))

    // Wrong session: UUID not found, re-inserted
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Negative control: held-only (no content, just held status)
// ---------------------------------------------------------------------------

test("NEGATIVE: held-only row (system type, no event ID content) does not match", async () => {
  await withTranscript(async (configDir, transcript) => {
    const held = row({
      type: "system",
      uuid: "sys-uuid",
      subtype: "compact_boundary",
    })
    await writeFile(transcript, held + "\n")

    const store = new Map<string, unknown>()

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Negative control: malformed JSONL line
// ---------------------------------------------------------------------------

test("NEGATIVE: malformed JSONL line is skipped", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, `{bad json with ${EVENT_A} in it\n`)

    const store = new Map<string, unknown>()

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Negative control: in_reply_to alone does not match
// ---------------------------------------------------------------------------

test("NEGATIVE: in_reply_to contains the event ID but id field does not — no match", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Content has the eventId ONLY in in_reply_to, not in the id field
    const content = [
      "envoy:",
      "  from: Alice",
      `  id: evt-different`,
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

    const store = new Map<string, unknown>()

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // The event ID appears in in_reply_to but not in the id: field
    // The rendered id line is `\n  id: evt-different\n`, not `\n  id: evt-prod-a\n`
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Association: stale row + absent prompt for same event in one transcript
// ---------------------------------------------------------------------------

test("stale row cache cleared, transcript has the row but different UUID", async () => {
  await withTranscript(async (configDir, transcript) => {
    // Transcript has a ROW for EVENT_A but with a different UUID
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)
    const writer = productionWriter(engine, configDir)

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // reconcileDurableRow clears the stale UUID, findDurableWrite finds the real one
    expect(result.as).toBe("row")
    expect(result.uuid).toBe(UUID_DURABLE)
    expect(appendCalls).toHaveLength(0)
  })
})

// ---------------------------------------------------------------------------
// Mutation: removing production wiring exposes the bug
// ---------------------------------------------------------------------------

test("MUTATION: without reconcileDurableRow, stale cache returns stale UUID", async () => {
  await withTranscript(async (_configDir, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", "evt-other", "other") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)

    // No reconcileDurableRow — the production bug before this fix
    const writer = createMessageWriter({
      engine: () => engine,
      send: () => {},
      sleep: async () => {},
      sessionId: () => SESSION,
    })

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // BUG: returns the stale UUID without verification
    expect(result.uuid).toBe(UUID_STALE)
    expect(appendCalls).toHaveLength(0)
  })
})

test("MUTATION: without findDurableWrite, stale prompt cache returns without verification", async () => {
  await withTranscript(async (_configDir, transcript) => {
    await writeFile(transcript, userRow("other-uuid", "evt-other", "other") + "\n")

    const store = new Map<string, unknown>()
    store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)

    // No findDurableWrite — stale prompt returned
    const writer = createMessageWriter({
      engine: () => engine,
      send: () => {},
      sleep: async () => {},
      sessionId: () => SESSION,
    })

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // BUG: returns stale prompt without verification
    expect(result.as).toBe("prompt")
    expect(appendCalls).toHaveLength(0)
  })
})

test("MUTATION: without findDurableWrite, absent cache misses durable row", async () => {
  await withTranscript(async (_configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")

    const store = new Map<string, unknown>()
    // Absent cache: crash before remember, or eviction

    const appendCalls: SessionAppendArgs[] = []
    const engine = makeEngine(store, appendCalls)

    // No findDurableWrite — duplicates the row
    const writer = createMessageWriter({
      engine: () => engine,
      send: () => {},
      sleep: async () => {},
      sessionId: () => SESSION,
    })

    writer.turnStarted("turn-1")
    const result = await writer.writeOnce(engine, EVENT_A, cardArgs(renderedEnvoy(EVENT_A, "hello")))

    // BUG: writes a duplicate because durable row is not found
    expect(result.uuid).toBe(UUID_FRESH)
    expect(appendCalls).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// Concurrency: second writeOnce enters immediately
// ---------------------------------------------------------------------------

test("second writeOnce with different eventId completes without first finishing", async () => {
  const store = new Map<string, unknown>()
  let appendCount = 0

  const engine: WriterHost = {
    async append(args) {
      appendCount++
      return { uuid: `uuid-${appendCount}`, message: args.message }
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
  const [r1, r2] = await Promise.all([
    writer.writeOnce(engine, "evt-1", cardArgs("first")),
    writer.writeOnce(engine, "evt-2", cardArgs("second")),
  ])

  expect(r1.uuid).toBe("uuid-1")
  expect(r2.uuid).toBe("uuid-2")
  expect(appendCount).toBe(2)
})

// ---------------------------------------------------------------------------
// Direct transcript scanning function tests
// ---------------------------------------------------------------------------

test("findDurableWriteInTranscript: returns row for attachment with matching id", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_A, "hello") + "\n")
    const path = await findTranscript(configDir, SESSION)
    expect(path).not.toBeUndefined()
    const result = await findDurableWriteInTranscript(path!, SESSION, EVENT_A)
    expect(result).toEqual({ as: "row", uuid: UUID_DURABLE })
  })
})

test("findDurableWriteInTranscript: returns prompt for user row with matching id", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, userRow("user-uuid", EVENT_A, "hello") + "\n")
    const path = await findTranscript(configDir, SESSION)
    const result = await findDurableWriteInTranscript(path!, SESSION, EVENT_A)
    expect(result).toEqual({ as: "prompt" })
  })
})

test("findDurableWriteInTranscript: returns undefined for wrong event ID", async () => {
  await withTranscript(async (configDir, transcript) => {
    await writeFile(transcript, attachmentRow(UUID_DURABLE, EVENT_B, "hello") + "\n")
    const path = await findTranscript(configDir, SESSION)
    const result = await findDurableWriteInTranscript(path!, SESSION, EVENT_A)
    expect(result).toBeUndefined()
  })
})

test("findDurableWriteInTranscript: returns undefined when id prefix matches but full id differs", async () => {
  await withTranscript(async (configDir, transcript) => {
    // EVENT_A is "evt-prod-a", try matching with a prefix of that
    await writeFile(transcript, attachmentRow(UUID_DURABLE, "evt-prod-a-extra", "hello") + "\n")
    const path = await findTranscript(configDir, SESSION)
    // Searching for EVENT_A ("evt-prod-a") should NOT match "evt-prod-a-extra"
    // because the rendered id line is "\n  id: evt-prod-a-extra\n" which does not match "\n  id: evt-prod-a\n"
    const result = await findDurableWriteInTranscript(path!, SESSION, EVENT_A)
    expect(result).toBeUndefined()
  })
})
