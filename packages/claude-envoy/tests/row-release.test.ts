// A row's release keeps the row's own failure first (`./row-release`): a release that fails after
// it joins it, and never takes its place. The /clear row's forcing controls run outside CI, so
// these rows hold the rule there.
import { expect, test } from "bun:test"
import {
  afterReleases,
  processState,
  releaseInTurn,
  settledNaming,
  UNCANCELLABLE,
} from "./row-release"

/** Above the kernel's largest process id (2^22), so no process has it. */
const NO_SUCH_PID = 42_424_242

test("a release that fails after the row's own failure comes after it, and the row's failure is its cause", async () => {
  const own = new Error("the row's own failure")
  const late = new Error("the release's failure")
  const ended = await afterReleases(own, [() => Promise.reject(late)])
  expect(ended).toBeInstanceOf(AggregateError)
  if (!(ended instanceof AggregateError)) throw new Error("expected both failures together")
  expect(ended.errors).toHaveLength(2)
  expect(ended.errors[0]).toBe(own)
  expect(ended.errors[1]).toBe(late)
  expect(ended.cause).toBe(own)
})

test("after a row that passed, every release runs when one before it fails, and that failure is thrown as it is", async () => {
  const ran: string[] = []
  const first = new Error("the first release's failure")
  const thrown = await releaseInTurn([
    async () => {
      ran.push("first")
      throw first
    },
    async () => {
      ran.push("second")
    },
  ]).then(
    () => undefined,
    (error: unknown) => error,
  )
  expect(ran).toEqual(["first", "second"])
  expect(thrown).toBe(first)
})

test("with every release clean, the row ends with its own failure as it is", async () => {
  const own = new Error("the row's own failure")
  expect(await afterReleases(own, [() => Promise.resolve()])).toBe(own)
})

test("a call that fails on its own is named with its state, and not said to keep running", async () => {
  const own = new Error("the prefix is too long")
  const thrown = await settledNaming(
    "the state directory",
    Promise.reject(own),
    () => "state read",
    UNCANCELLABLE,
  ).then(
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
