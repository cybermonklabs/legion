// A row's releases start together in its file's first `afterEach`, the last added first, and a
// release's wait names what it waited for (`./row-release`). The forcing controls of the rows that
// release a whole server run outside CI, so these rows hold the rule there.
import { afterEach, describe, expect, test } from "bun:test"
import { settled } from "@legion/test-fixtures/wait"
import {
  processState,
  type Release,
  releaseTogether,
  reportReleaseFailures,
  rowReleases,
  settledNaming,
  UNCANCELLABLE,
} from "./row-release"

/** Above the kernel's largest process id (2^22), so no process has it. */
const NO_SUCH_PID = 42_424_242

describe("a row's releases", () => {
  const releases = rowReleases()
  const ran: string[] = []
  // Registered after `rowReleases`, so it runs after the releases have.
  afterEach(() => {
    expect(ran).toEqual(["added last", "added first"])
    expect(releases).toEqual([])
  }, 150_000)
  reportReleaseFailures(releases)

  test("run once the row's body has ended, the last added first", () => {
    releases.push(async () => {
      ran.push("added first")
    })
    releases.push(async () => {
      ran.push("added last")
    })
    expect(ran).toEqual([])
  })
})

test("a release waits on its own fact, not behind a release added after it", async () => {
  const fact = Promise.withResolvers<void>()
  const releases: Release[] = [
    async () => fact.resolve(),
    // Run first, and ended only by the release run after it.
    async () => settled("the fact the release added first brings", fact.promise),
  ]
  await releaseTogether(releases)
  expect(releases).toEqual([])
})

test("the failures of several releases are thrown together, the last added first, whichever ended first", async () => {
  const first = new Error("the release added first")
  const last = new Error("the release added last")
  const thrown = await releaseTogether([
    async () => {
      throw first
    },
    async () => {
      await Promise.resolve()
      throw last
    },
  ]).then(
    () => undefined,
    (error: unknown) => error,
  )
  expect(thrown).toBeInstanceOf(AggregateError)
  expect((thrown as AggregateError).message).toBe("2 of the row's releases failed")
  expect((thrown as AggregateError).errors).toEqual([last, first])
})

test("a call that fails on its own is named with its state, and not said to keep running", async () => {
  const own = new Error("the prefix is too long")
  const naming = { state: () => "state read", abandoned: UNCANCELLABLE }
  const thrown = await settledNaming("the state directory", Promise.reject(own), naming).then(
    () => undefined,
    (error: unknown) => error,
  )
  expect(thrown).toBeInstanceOf(Error)
  expect(thrown).toMatchObject({ cause: own })
  const message = (thrown as Error).message
  expect(message).toContain("the state directory")
  expect(message).toContain("state read")
  expect(message).not.toContain(UNCANCELLABLE)
})

test.skipIf(process.platform !== "linux")(
  "processState reads a live process's state from /proc, and says unreadable for a process that is gone",
  () => {
    const live = processState(process.pid)
    expect(live).toStartWith(`/proc/${process.pid}/stat state `)
    expect(live).not.toContain("stat state unreadable")
    const gone = processState(NO_SUCH_PID)
    expect(gone).toStartWith(`/proc/${NO_SUCH_PID}/stat state unreadable`)
    expect(gone).toContain(`/proc/${NO_SUCH_PID}/wchan unreadable`)
  },
)
