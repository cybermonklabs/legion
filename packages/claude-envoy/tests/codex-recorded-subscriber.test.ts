import { expect, test } from "bun:test"
import { createCodexUserTurnRouter, type CodexUserTurnOptions } from "../src/codex/codex-user-turns"
import type { RecordedTurnInput } from "../src/user-turn-router"

const delivery = {
  resource: "message", id: "post", attempt: 4, mode: "steer", body: "the sent text",
  issueKey: null, replyFields: {},
} as const
const identity = { sessionId: "thread", source: "dispatch", eventId: "event",
  person: { ...delivery, target: "session:thread" } }
const rendered = { skip: false, content: "rendered", delivery,
  envelope: { source: "dispatch", event_id: "event" }, dispatchActor: { kind: "user", id: "reader" } }
const accepted = { kind: "accepted", body: "the accepted text", messageId: "post", mode: "steer", conversation: "thread" } as const

function rig() {
  const calls: string[] = []
  const items: unknown[] = []
  let recipient = "thread"
  const records = {
    binding: { sessionId: "thread" }, now: () => 17,
    record: (kind: string, payload: unknown) => ({ kind, payload }),
    append: async (rows: unknown[]) => {
      expect(rows).toMatchObject([{ kind: "acceptance-attempt", payload: { identity, acceptedAt: 17 } }])
      calls.push("save")
    },
    rowsChanged: () => calls.push("changed"), row: async () => ({ kind: "skipped" }),
  }
  const options = {
    records, sessionId: () => recipient, runningSession: () => recipient,
    warn: () => {}, dispatch: async () => { calls.push("native"); return undefined },
    deliver: async (item: unknown) => { calls.push("deliver"); items.push(item) },
    personTurnGate: async (input: { prepare: () => Promise<unknown> }) => {
      calls.push("gate")
      if (input.prepare) await input.prepare()
      calls.push("write")
      return accepted
    },
  }
  const input = { rendered, identity, check: () => {}, start: () => calls.push("start"),
    view: { attempts: new Map(), completions: [] as unknown[] } }
  const router = createCodexUserTurnRouter(options as unknown as CodexUserTurnOptions)
  return { calls, items, options, records, input, router, move: () => { recipient = "other" },
    prepare: () => router.prepareRecorded(input as unknown as RecordedTurnInput) }
}

test("an already accepted mail item retains its lines and identity without a second take", async () => {
  const r = rig()
  const work = { signal: new AbortController().signal, hand() {}, end() {} }
  await r.router.carryOut!({ identity, rendered, delivery, lines: ["extra"] } as never, async () => {}, work as never)
  expect(r.calls).toEqual(["deliver", "changed"])
  expect(r.items).toMatchObject([{ content: "the sent text\nextra", identity, dispatchAttempt: 4, dispatchMessageId: "post" }])
})

test("record an attempt before the subscriber writes and retain the attempt on the inbox item", async () => {
  const r = rig()
  const turn = await r.prepare()
  expect(r.calls).toEqual(["gate", "save", "write"])
  expect(turn?.kind).toBe("plain")
  await turn!.work().effect
  expect(r.calls).toEqual(["gate", "save", "write", "start", "deliver", "changed"])
  expect(r.items).toMatchObject([{ content: "the accepted text", identity, dispatchAttempt: 4, dispatchMessageId: "post", eventId: "event" }])
})

test("a failed save makes no subscriber write and no native attempt", async () => {
  const r = rig()
  r.records.append = async () => { throw new Error("write failed") }
  await expect(r.prepare()).rejects.toThrow("write failed")
  expect(r.calls).toEqual(["gate"])
})

test("a move during the save cancels the write", async () => {
  const r = rig()
  r.records.append = async () => { r.move() }
  await expect(r.prepare()).rejects.toThrow("recipient visit ended")
  expect(r.calls).toEqual(["gate"])
})

test("skip another sender and an already completed message before contacting the subscriber", async () => {
  const agent = rig()
  agent.input.rendered = { ...rendered, dispatchActor: { kind: "session", id: "sender" } }
  expect(await agent.prepare()).toBeUndefined()
  expect(agent.calls).toEqual([])
  const done = rig()
  done.input.view.completions.push({ identity, outcome: { kind: "conversation" } })
  expect(await done.prepare()).toBeUndefined()
  expect(done.calls).toEqual([])
})
