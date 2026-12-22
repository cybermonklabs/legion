import { afterEach, expect, test } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { answersReaderRequest, awaitReader } from "../hooks/detached-reader"

const makeScratch = temporaryDirectories("claude-envoy-detached-reader-")
const stateBefore = process.env["DISPATCH_STATE_DIR"]

afterEach(() => {
  if (stateBefore === undefined) delete process.env["DISPATCH_STATE_DIR"]
  else process.env["DISPATCH_STATE_DIR"] = stateBefore
})

/** `awaitReader` for session `s-1` under a fresh state directory, with `start` in place of the
 *  starter, waiting `waitMs` from now. */
function waited(start: () => Promise<number | undefined>, waitMs: number) {
  process.env["DISPATCH_STATE_DIR"] = join(makeScratch("state"), "state")
  return awaitReader({
    ...answersReaderRequest("session-hook.ts", "s-1", "/", "claude"),
    leaveTree: true,
    dispatchUrl: "http://127.0.0.1:9",
    since: Date.now(),
    by: performance.now() + waitMs,
    what: "the read",
    start,
  })
}

// A starter that names no reader has started none, so no outcome can come: the wait says so at
// once, rather than waiting out its whole bound and then naming a read that never began.
test("a starter that names no reader is a reason at once, not a wait to the bound", async () => {
  const began = performance.now()
  expect(await waited(async () => undefined, 5_000)).toEqual({
    reason: "the process that reads in this hook's place did not start",
  })
  expect(performance.now() - began).toBeLessThan(2_500)
})

// The answers hook prints by its bound, so the starter's own start-up counts in it: a starter
// still running at the bound delays no hook's line.
test("a starter still running at the hook's bound is a reason at the bound", async () => {
  const began = performance.now()
  const starter = Promise.withResolvers<number | undefined>()
  try {
    expect(await waited(() => starter.promise, 300)).toEqual({
      reason: expect.stringContaining("the read had not finished"),
    })
    expect(performance.now() - began).toBeLessThan(2_500)
  } finally {
    starter.resolve(undefined)
  }
})
