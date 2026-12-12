import { expect, test } from "bun:test"
import { appendFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { rolloutRows } from "./codex-rollout-rows"

const scratch = temporaryDirectory("codex-rollout-rows")

const finished = { type: "event_msg", payload: { type: "task_complete" } }
const next = JSON.stringify({
  type: "response_item",
  payload: { type: "message", role: "user", content: [{ type: "input_text", text: "hello" }] },
})

test("a rollout row Codex has not finished writing is left for the next read", () => {
  const path = join(scratch, "half-written.jsonl")
  // The last row stops inside its string, with no newline: a read that came mid-append.
  const cut = next.indexOf("hello") + 2
  writeFileSync(path, `${JSON.stringify(finished)}\n${next.slice(0, cut)}`)
  expect(rolloutRows(path)).toEqual([finished])
  appendFileSync(path, `${next.slice(cut)}\n`)
  expect(rolloutRows(path)).toEqual([finished, JSON.parse(next)])
})

test("a complete rollout line that is not JSON still throws", () => {
  const path = join(scratch, "malformed.jsonl")
  writeFileSync(path, `${JSON.stringify(finished)}\n${next.slice(0, next.indexOf("hello") + 2)}\n`)
  expect(() => rolloutRows(path)).toThrow(SyntaxError)
})
