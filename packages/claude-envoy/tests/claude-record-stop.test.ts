import { expect, test } from "bun:test"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { span } from "@legion/test-fixtures/wait"
import { ANSWER, SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const {
  clock,
  gate,
  heldResponses,
  machineOf,
  machineWithHeldSave,
  machineWithLockHolder,
  start,
  stored,
  waitThrough,
  waitUntil,
} = useAnsweringSessions()

const REPLIES_PATH = "/direct-replies"
const PRINTED = "Total cost: $1.02"

const post = (body: string, mode: "steer" | "btw"): string =>
  personPostFrame({ session: SESSION, eventId: "evt-first", postId: DIRECT_POST, body, mode })

const CASES = [
  {
    name: "a command's outcome",
    body: "/cost",
    mode: "steer",
    words: PRINTED,
    recorded: "answered-command",
  },
  {
    name: "a side question's answer",
    body: "what blocks it?",
    mode: "btw",
    words: ANSWER,
    recorded: "answered-side-question",
  },
] as const

for (const { name, body, mode, words, recorded } of CASES) {
  const raw = post(body, mode)

  test(`a stop of a Claude Code session with records waits for ${name} that is being posted, and for its record`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn, { runCommand: async () => PRINTED })
    session.relay(raw)
    await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const ending = session.stop()
    await ending.advanceTo(ending.startedAt + 2_000)
    expect(ending.isEnded(), "the stop ended before Dispatch had confirmed the answer").toBe(false)
    expect(await machine.completions()).toEqual([])

    held.release()
    await ending.finish()
    expect(await machine.completions()).toEqual([recorded])
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
  })

  test(`a stop of a Claude Code session with records waits for ${name} whose save is not done, posts it and records it`, async () => {
    const { machine, order, release } = await machineWithHeldSave("Claude Code", "owed")
    const standIn = directReplyStandIn(() => "stored", body)
    const session = await start(machine, standIn, { runCommand: async () => PRINTED })
    session.relay(raw)
    await waitUntil("the save of the answer", () => order.length > 0)
    const ending = session.stop()
    await clock().armed("save at stop", {
      owner: `${session.scope}/answer:${DIRECT_POST}`,
      due: ending.startedAt + 1_000,
    })
    await ending.advanceTo(ending.startedAt + 900)
    expect({ isEnded: ending.isEnded(), tries: standIn.tries }).toEqual({
      isEnded: false,
      tries: [],
    })

    release()
    await ending.finish()
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
    expect(await machine.completions()).toEqual([recorded])
  })

  test(`a stop of a Claude Code session with records ends after 3 s though Dispatch does not confirm ${name}, and the next session sends the same one`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn, { runCommand: async () => PRINTED })
    session.relay(raw)
    await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const ending = session.stop()
    await ending.advanceTo(ending.startedAt + 2_999)
    expect(ending.isEnded(), "the stop ended before its 3 s").toBe(false)
    await ending.advanceTo(ending.startedAt + 3_000)
    expect((await ending.joined()) - ending.startedAt).toBe(3_000)

    const second = heldResponses(standIn, REPLIES_PATH)
    second.release()
    const next = await start(machine, second.standIn)
    const answers = next.relay(raw, 1, 2)
    await waitUntil("the relay's done", () => answers().includes("done"))
    expect(held.keys).toEqual([expect.any(String)])
    expect(second.keys).toEqual(held.keys)
    expect(standIn.tries[1]).toEqual(standIn.tries[0])
    expect([next.asked(), next.ran(), next.shown]).toEqual([0, 0, []])
    expect(await machine.completions()).toEqual([recorded])
  })

  test(`a stop of a Claude Code session with records does not wait for ${name} that is still to come, and posts it once it is there`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const running = gate("")
    const session = await start(machine, standIn, {
      ask: () => running.promise,
      runCommand: () => running.promise,
    })
    session.relay(raw)
    await waitUntil("the run to start", () => session.asked() + session.ran() === 1)
    const ending = session.stop({ processLives: true })
    await ending.advanceTo(ending.startedAt + 1_000)
    expect((await ending.joined()) - ending.startedAt).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])

    running.resolve(words)
    await waitUntil("the late answer", () => standIn.tries.length === 1)
    await waitUntil(
      `the record of ${recorded}`,
      async () => (await machine.completions()).length > 0,
    )
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
    expect(await machine.completions()).toEqual([recorded])
  })
}

test("a Claude Code stop's three-second deadline excludes real time waiting for a locked record read", async () => {
  const body = "what blocks it?"
  const { machine, holdLockNow, openedRecords } = await machineWithLockHolder("Claude Code")
  const held = heldResponses(
    directReplyStandIn(() => "stored", body),
    REPLIES_PATH,
  )
  const session = await start(machine, held.standIn)
  session.relay(post(body, "btw"))
  await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)

  const lock = await holdLockNow()
  const ending = session.stop()
  const mark = stored().mark()
  const reading = openedRecords().read({ sessionId: SESSION, journalId: SESSION })
  void reading.catch(() => undefined)
  const read = stored()
    .active()
    .find(({ began, name }) => began > mark && name === "read")
  const moving = ending.advanceTo(ending.startedAt + 2_999)
  void moving.catch(() => undefined)
  try {
    if (read === undefined) throw new Error("the locked read was not tracked")
    await waitUntil(
      "the clock to wait for the locked record read",
      () =>
        clock().waiting().startsWith("store calls:") &&
        clock().waiting().includes("read") &&
        stored().lockTries(read.id) > 0,
    )
    await span(3_100, "hold the record lock longer than the manual stop deadline")
  } finally {
    await lock.release()
    await waitThrough("the locked record read to finish", reading)
    await waitThrough("the clock to reach one millisecond before the deadline", moving)
  }
  expect(ending.isEnded(), "the locked read must not spend the stop's manual deadline").toBe(false)
  expect(clock().now() - ending.startedAt, "real lock time must not advance the clock").toBe(2_999)
  expect((await reading).kind).toBe("found")
  await ending.advanceTo(ending.startedAt + 3_000)
  expect((await ending.joined()) - ending.startedAt).toBe(3_000)
})
