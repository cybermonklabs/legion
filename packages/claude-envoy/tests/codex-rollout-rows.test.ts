import { expect, test } from "bun:test"
import { appendFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { dispatchPrompt } from "../src/codex/codex-message-id"
import { admissionDecisions, completedTurns, userCopies } from "./codex-rollout-rows"

const scratch = temporaryDirectory("codex-rollout-rows")

const turnEnded = (turn: string) => ({
  type: "event_msg",
  payload: { type: "task_complete", turn_id: turn },
})
const message = (role: string, text: string) => ({
  type: "response_item",
  payload: { type: "message", role, content: [{ type: "input_text", text }] },
})

/** A file of `rows`, each a complete line, then `last` cut two characters into its string
 *  `inside`, with no newline: what a read in the middle of an append sees. `finish` writes the
 *  rest of the row and its newline. */
function halfWritten(name: string, rows: readonly object[], last: object, inside: string) {
  const path = join(scratch, name)
  const line = JSON.stringify(last)
  const cut = line.indexOf(inside) + 2
  const whole = rows.map((row) => `${JSON.stringify(row)}\n`).join("")
  writeFileSync(path, `${whole}${line.slice(0, cut)}`)
  return { path, finish: () => appendFileSync(path, `${line.slice(cut)}\n`) }
}

test("a turn Codex has not finished writing counts once its row is whole", () => {
  const { path, finish } = halfWritten(
    "turns.jsonl",
    [turnEnded("turn-1"), message("user", "next")],
    turnEnded("turn-2"),
    "turn-2",
  )
  expect(completedTurns(path)).toBe(1)
  finish()
  expect(completedTurns(path)).toBe(2)
})

test("a user copy Codex has not finished writing counts once its row is whole", () => {
  const id = "11111111-1111-4111-8111-111111111111"
  const { path, finish } = halfWritten(
    "copies.jsonl",
    [
      message("user", dispatchPrompt(id, "first copy")),
      message("user", "an ordinary prompt"),
      message("assistant", dispatchPrompt(id, "quoted back")),
    ],
    message("user", dispatchPrompt(id, "second copy")),
    "second copy",
  )
  expect(userCopies(path, dispatchPrompt(id, ""))).toBe(1)
  finish()
  expect(userCopies(path, dispatchPrompt(id, ""))).toBe(2)
})

test("a hook decision not finished writing is read once its row is whole", () => {
  const rows = [
    { marked: true, blocked: false, session: "session-1" },
    { marked: true, blocked: true, session: "session-1" },
  ]
  const last = { marked: false, blocked: false, session: "session-2" }
  const { path, finish } = halfWritten("decisions.jsonl", rows, last, "session-2")
  expect(admissionDecisions(path)).toEqual(rows)
  finish()
  expect(admissionDecisions(path)).toEqual([...rows, last])
})

test("no decisions before the hook first runs", () => {
  expect(admissionDecisions(join(scratch, "never-written.jsonl"))).toEqual([])
})

test("a complete line that is not JSON still throws", () => {
  const { path } = halfWritten(
    "malformed.jsonl",
    [turnEnded("turn-1")],
    turnEnded("turn-2"),
    "turn-2",
  )
  appendFileSync(path, "\n")
  expect(() => completedTurns(path)).toThrow(SyntaxError)
  expect(() => userCopies(path, "")).toThrow(SyntaxError)
  expect(() => admissionDecisions(path)).toThrow(SyntaxError)
})
