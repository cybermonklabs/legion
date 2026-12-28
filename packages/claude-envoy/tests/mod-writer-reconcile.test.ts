import { expect, test } from "bun:test"
import type { SessionAppendArgs } from "claude-code"
import type { ModCallArguments, ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  createMessageWriter,
  type WriterHost,
} from "../hooks/mod-writer"

const SESSION = "ses-reconcile"
const EVENT_A = "evt-aaa"
const EVENT_B = "evt-bbb"
const UUID_STALE = "stale-0000-0000-0000-000000000001"
const UUID_FRESH = "fresh-0000-0000-0000-000000000002"
const UUID_DURABLE = "durable-000-0000-0000-000000000003"

function textBlock(text: string): readonly ModContentBlock[] {
  return [{ type: "text", text }]
}

function cardArgs(text: string, eventId?: string): ModCallArguments["session.message"] {
  return {
    content: textBlock(text),
    message: { kind: "card", text },
    ...(eventId === undefined ? {} : { eventId }),
  }
}

// ---------------------------------------------------------------------------
// Control 1: Store says row written, no durable row (stale cache).
// The process was killed after in-memory accept but before JSONL flush.
// On restart with the same session and replayed ID, writeOnce must clear the
// stale cache and actually insert, not return the stale UUID forever.
// ---------------------------------------------------------------------------

test("RED then GREEN: stale cache row not durable — writeOnce clears cache and re-inserts", async () => {
  const store = new Map<string, unknown>()
  const cacheKey = `message:${SESSION}:${EVENT_A}`
  store.set(cacheKey, { as: "row", uuid: UUID_STALE })

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const events: ModEvent[] = []
  const writer = createMessageWriter({
    engine: () => engine,
    send: (e) => events.push(e),
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    reconcileDurableRow: async (uuid) => {
      return uuid !== UUID_STALE
    },
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("hello from alice"))

  expect(result.deny).toBeUndefined()
  expect(result.as).toBe("row")
  expect(result.uuid).toBe(UUID_FRESH)
  expect(appendCalls).toHaveLength(1)
  expect(store.get(cacheKey)).toEqual({ as: "row", uuid: UUID_FRESH })
})

test("RED: without reconcileDurableRow, stale cache returns stale UUID (the bug)", async () => {
  const store = new Map<string, unknown>()
  const cacheKey = `message:${SESSION}:${EVENT_A}`
  store.set(cacheKey, { as: "row", uuid: UUID_STALE })

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("hello from alice"))

  expect(result.uuid).toBe(UUID_STALE)
  expect(appendCalls).toHaveLength(0)
})

// ---------------------------------------------------------------------------
// Control 2: No cache or expired cache, durable matching row already exists.
// Redelivery after restart must skip insertion and confirm it, not duplicate.
// ---------------------------------------------------------------------------

test("GREEN: no cache but durable row exists — writeOnce skips insertion", async () => {
  const store = new Map<string, unknown>()

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    findDurableWrite: async (eventId) => {
      if (eventId === EVENT_A) return { as: "row", uuid: UUID_DURABLE }
      return undefined
    },
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("hello again"))

  expect(result.deny).toBeUndefined()
  expect(result.as).toBe("row")
  expect(result.uuid).toBe(UUID_DURABLE)
  expect(appendCalls).toHaveLength(0)
})

test("RED: without findDurableWrite, missing cache causes duplicate insertion", async () => {
  const store = new Map<string, unknown>()

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("hello again"))

  expect(result.uuid).toBe(UUID_FRESH)
  expect(appendCalls).toHaveLength(1)
})

// ---------------------------------------------------------------------------
// Distinct event IDs with identical human text must both arrive.
// ---------------------------------------------------------------------------

test("GREEN: two events with same text but different IDs both insert", async () => {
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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const r1 = await writer.writeOnce(engine, EVENT_A, cardArgs("same text"))
  const r2 = await writer.writeOnce(engine, EVENT_B, cardArgs("same text"))

  expect(r1.uuid).toBe("uuid-1")
  expect(r2.uuid).toBe("uuid-2")
  expect(appendCount).toBe(2)
  expect(r1.uuid).not.toBe(r2.uuid)
})

// ---------------------------------------------------------------------------
// Serialized pending writes: two writeOnce calls with the same eventId
// serialize behind each other, not duplicate.
// ---------------------------------------------------------------------------

test("GREEN: serialized writes — same eventId does not duplicate", async () => {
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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
  })

  writer.turnStarted("turn-1")
  const [r1, r2] = await Promise.all([
    writer.writeOnce(engine, EVENT_A, cardArgs("message")),
    writer.writeOnce(engine, EVENT_A, cardArgs("message")),
  ])

  expect(r1.uuid).toBe("uuid-1")
  expect(r2.uuid).toBe("uuid-1")
  expect(appendCount).toBe(1)
})

// ---------------------------------------------------------------------------
// Reconcile + find combined: stale cache for one event,
// durable row for another.
// ---------------------------------------------------------------------------

test("GREEN: stale cache for A and durable row for B both handled correctly", async () => {
  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_A}`, { as: "row", uuid: UUID_STALE })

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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    reconcileDurableRow: async (uuid) => uuid !== UUID_STALE,
    findDurableWrite: async (eventId) => {
      if (eventId === EVENT_B) return { as: "row", uuid: UUID_DURABLE }
      return undefined
    },
  })

  writer.turnStarted("turn-1")
  const rA = await writer.writeOnce(engine, EVENT_A, cardArgs("for A"))
  const rB = await writer.writeOnce(engine, EVENT_B, cardArgs("for B"))

  expect(rA.uuid).toBe("uuid-1")
  expect(appendCount).toBe(1)

  expect(rB.uuid).toBe(UUID_DURABLE)
  expect(appendCount).toBe(1)
})

// ---------------------------------------------------------------------------
// Prompt path: stale cache says prompt, findDurableWrite reconciles.
// ---------------------------------------------------------------------------

test("GREEN: stale prompt cache is returned as-is when no findDurableWrite", async () => {
  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    reconcileDurableRow: async () => false,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("prompt text"))

  expect(result.as).toBe("prompt")
  expect(appendCount).toBe(0)
})

test("RED then GREEN: stale prompt cache not durable — findDurableWrite clears cache and re-inserts", async () => {
  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    findDurableWrite: async () => undefined,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("prompt text"))

  expect(result.deny).toBeUndefined()
  expect(result.as).toBe("row")
  expect(result.uuid).toBe(UUID_FRESH)
  expect(appendCalls).toHaveLength(1)
})

test("GREEN: durable prompt cache found — findDurableWrite upgrades to durable result", async () => {
  const store = new Map<string, unknown>()
  store.set(`message:${SESSION}:${EVENT_A}`, { as: "prompt" })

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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    findDurableWrite: async () => ({ as: "prompt" }),
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("prompt text"))

  expect(result.as).toBe("prompt")
  expect(appendCount).toBe(0)
})

// ---------------------------------------------------------------------------
// Absent cache: findDurableWrite recovers a durable row or prompt.
// ---------------------------------------------------------------------------

test("GREEN: absent cache with durable row — findDurableWrite returns existing row", async () => {
  const store = new Map<string, unknown>()
  // No store entry for EVENT_A — absent cache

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
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    findDurableWrite: async () => ({ as: "row", uuid: "durable-uuid" }),
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("prompt text"))

  expect(result.as).toBe("row")
  expect(result.uuid).toBe("durable-uuid")
  expect(appendCount).toBe(0)
})

test("GREEN: absent cache with no durable write — fresh insert", async () => {
  const store = new Map<string, unknown>()

  const appendCalls: SessionAppendArgs[] = []
  const engine: WriterHost = {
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

  const writer = createMessageWriter({
    engine: () => engine,
    send: () => {},
    sleep: (ms) => new Promise((r) => setTimeout(r, ms)),
    sessionId: () => SESSION,
    findDurableWrite: async () => undefined,
  })

  writer.turnStarted("turn-1")
  const result = await writer.writeOnce(engine, EVENT_A, cardArgs("prompt text"))

  expect(result.deny).toBeUndefined()
  expect(result.uuid).toBe(UUID_FRESH)
  expect(appendCalls).toHaveLength(1)
})
