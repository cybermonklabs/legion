import { afterEach, expect, spyOn, test } from "bun:test"
import { join } from "node:path"
import { setImmediate } from "node:timers/promises"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { awaitReader } from "../hooks/detached-reader"

const makeScratch = temporaryDirectories("claude-envoy-detached-reader-")
const stateBefore = process.env["DISPATCH_STATE_DIR"]

afterEach(() => {
  if (stateBefore === undefined) delete process.env["DISPATCH_STATE_DIR"]
  else process.env["DISPATCH_STATE_DIR"] = stateBefore
}, 150_000)

/** `awaitReader` for session `s-1` under a fresh state directory, with `start` in place of the
 *  starter, waiting `waitMs` from now. */
function waited(start: () => Promise<number | undefined>, waitMs: number) {
  process.env["DISPATCH_STATE_DIR"] = join(makeScratch("state"), "state")
  return awaitReader({
    entry: "session-hook.ts",
    session: "s-1",
    cwd: "/",
    host: "claude",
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
  const elapsed = Promise.withResolvers<void>()
  const clock = spyOn(performance, "now").mockReturnValue(0)
  const sleep = spyOn(Bun, "sleep").mockReturnValue(elapsed.promise)
  let finished = false
  const read = waited(async () => undefined, 5_000).then((value) => {
    finished = true
    return value
  })
  try {
    await setImmediate()
    expect(finished).toBe(true)
    expect(await read).toMatchObject({ reason: expect.stringContaining("did not start") })
  } finally {
    clock.mockReturnValue(5_000)
    elapsed.resolve()
    await read
    sleep.mockRestore()
    clock.mockRestore()
  }
})

// The answers hook prints by its bound, so the starter's own start-up counts in it: a starter
// still running at the bound delays no hook's line.
test("a starter still running at the hook's bound is a reason at the bound", async () => {
  const starter = Promise.withResolvers<number | undefined>()
  const elapsed = Promise.withResolvers<void>()
  const armed = Promise.withResolvers<number | Date>()
  const clock = spyOn(performance, "now").mockReturnValue(0)
  const sleep = spyOn(Bun, "sleep").mockImplementation((delay) => {
    armed.resolve(delay)
    return elapsed.promise
  })
  const read = waited(() => starter.promise, 300)
  try {
    expect(await Promise.race([armed.promise, read])).toBe(300)
    clock.mockReturnValue(300)
    elapsed.resolve()
    expect(await read).toMatchObject({
      reason: expect.stringContaining("the read had not finished 300 ms"),
    })
  } finally {
    clock.mockReturnValue(300)
    starter.resolve(undefined)
    elapsed.resolve()
    await read
    sleep.mockRestore()
    clock.mockRestore()
  }
})
