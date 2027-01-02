import { describe, expect, test } from "bun:test"
import { inboxContext } from "../src/codex/codex-inbox"
import { countDisplayedGapNotices, readGapNoticeCardMarks } from "./retention-codex-setup"
import { parseTurnCompletion } from "./retention-turn-check"

const PROMPT = "Private check 2"
const REPLY = "ECHO 17"

const evt = (type: string, id = "a", extras: Record<string, unknown> = {}) => ({
  type: "event_msg",
  payload: { type, turn_id: id, ...extras },
})
const msg = (role: string, text: string) => ({
  type: "response_item",
  payload: {
    type: "message",
    role,
    content: [{ type: role === "user" ? "input_text" : "output_text", text }],
  },
})

const start = evt("task_started")
const prompt = msg("user", PROMPT)
const reply = msg("assistant", REPLY)
const done = evt("task_complete", "a", { last_agent_message: REPLY })

function buf(rows: unknown[]): Buffer {
  return Buffer.from(`${rows.map((r) => JSON.stringify(r)).join("\n")}\n`)
}

describe("parseTurnCompletion rejects invalid transcripts", () => {
  test("metadata: prompt in session_meta, not typed user content", () => {
    const rows = [start, { type: "session_meta", payload: { label: PROMPT } }, reply, done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("tool output: reply in function_call_output, not assistant message", () => {
    const rows = [
      start,
      prompt,
      { type: "response_item", payload: { type: "function_call_output", output: REPLY } },
      done,
    ]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("wrong ECHO number: different assistant reply text", () => {
    const rows = [start, prompt, msg("assistant", "ECHO 1"), done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("mixed turns: second task_started resets the first", () => {
    const rows = [start, prompt, evt("task_started", "b"), reply, evt("task_complete", "b"), done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("already-terminated turn: error completion cancels, reply after it ignored", () => {
    const rows = [start, prompt, evt("task_complete", "a", { error: "refused" }), reply, done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("suffix: Private check 20 is not Private check 2", () => {
    const rows = [start, msg("user", `${PROMPT}0`), reply, done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("empty turn_id: rejected", () => {
    const rows = [evt("task_started", ""), prompt, reply, evt("task_complete", "")]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("wrong turn_id on task_complete: rejected", () => {
    const rows = [start, prompt, reply, evt("task_complete", "b")]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("error task_complete: rejected", () => {
    const rows = [start, prompt, reply, evt("task_complete", "a", { error: "failure" })]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("cancelled task_complete: rejected", () => {
    const rows = [start, prompt, reply, evt("task_complete", "a", { cancelled: true })]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
  test("stale: offset past all events", () => {
    const rows = [start, prompt, reply, done]
    const b = buf(rows)
    expect(parseTurnCompletion(b, b.length, PROMPT, REPLY)).toBeUndefined()
  })
  test("empty reply: rejected early", () => {
    const rows = [start, prompt, reply, done]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, "")).toBeUndefined()
  })
  test("last_agent_message mismatch: rejected", () => {
    const rows = [start, prompt, reply, evt("task_complete", "a", { last_agent_message: "ECHO 1" })]
    expect(parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)).toBeUndefined()
  })
})

describe("parseTurnCompletion accepts valid transcripts", () => {
  test("standard valid turn", () => {
    const rows = [start, prompt, reply, done]
    const result = parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)
    expect(result).toBeDefined()
    expect(result?.tid).toBe("a")
    expect(result?.si).toBe(0)
    expect(result?.pi).toBe(1)
    expect(result?.ri).toBe(2)
    expect(result?.ci).toBe(3)
  })
  test("valid without last_agent_message", () => {
    const rows = [start, prompt, reply, evt("task_complete")]
    const result = parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)
    expect(result).toBeDefined()
  })
  test("noise before task_started ignored", () => {
    const rows = [msg("user", "other"), start, prompt, reply, done]
    const result = parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)
    expect(result).toBeDefined()
    expect(result?.si).toBe(1)
  })
  test("recovery after mixed turn: second start accepted", () => {
    const rows = [evt("task_started", "x"), msg("user", "other"), start, prompt, reply, done]
    const result = parseTurnCompletion(buf(rows), 0, PROMPT, REPLY)
    expect(result).toBeDefined()
    expect(result?.tid).toBe("a")
  })
})

const gapMark = "0123456789abcdef01234567"
const gapCard = `envoy:\n  mark: ${gapMark}\n  notice: messages may be missing`
const hookRow = (text: string, kind = "hooks.additional_context", role = "developer") =>
  JSON.stringify({
    type: "response_item",
    payload: {
      type: "message",
      role,
      content: [{ type: "input_text", text }],
      internal_chat_message_metadata_passthrough: { content_item_kinds: [kind] },
    },
  })

describe("Codex gap notices in a completed turn", () => {
  test("reads the marked card after the inbox heading", () => {
    const row = hookRow(inboxContext([{ content: gapCard }]))
    expect(countDisplayedGapNotices(row)).toBe(1)
    expect(readGapNoticeCardMarks(row)).toEqual([gapMark])
  })
  test("counts two notices in a single hook separately", () => {
    const row = hookRow(inboxContext([{ content: gapCard }, { content: gapCard }]))
    expect(countDisplayedGapNotices(row)).toBe(2)
    expect(() => readGapNoticeCardMarks(row)).toThrow("DUPLICATE_CARD_MARKS")
  })
  test("ignores other cards, developer text, metadata and quoted messages", () => {
    const text = inboxContext([{ content: gapCard }])
    const other = inboxContext([
      { content: "envoy:\n  notice: hello" },
      { content: "messages may be missing", dispatchMessageId: "p" },
    ])
    for (const row of [
      hookRow(text, "generic.instructions"),
      hookRow(text, "user.text", "user"),
      hookRow(other),
      hookRow(`a quote\n\n${gapCard}`),
      hookRow(gapCard, "generic.instructions"),
      JSON.stringify(evt("item_completed", "x", { text })),
    ]) {
      expect(countDisplayedGapNotices(row)).toBe(0)
      expect(() => readGapNoticeCardMarks(row)).toThrow("MISSING_CARD_MARKS")
    }
  })
  test("does not borrow a mark from another item", () => {
    const row = hookRow(
      inboxContext([
        { content: `envoy:\n  mark: ${gapMark}\n  notice: other` },
        { content: "envoy:\n  notice: messages may be missing" },
      ]),
    )
    expect(countDisplayedGapNotices(row)).toBe(1)
    expect(() => readGapNoticeCardMarks(row)).toThrow("MISSING_CARD_MARKS")
  })
})
