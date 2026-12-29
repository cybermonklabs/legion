import { expect, jest, test } from "bun:test"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { ANSWER, heldResponses, SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const { machineOf, machineWithHeldSave, pass, passThrough, passUntil, start } =
  useAnsweringSessions()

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
    await passUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    let isEnded = false
    const stopped = session.end().then(() => {
      isEnded = true
    })
    await pass(2_000)
    expect(isEnded, "the stop ended before Dispatch had confirmed the answer").toBe(false)
    expect(await machine.completions()).toEqual([])

    held.release()
    await turnsUntil("the session's end", () => isEnded)
    await stopped
    expect(await machine.completions()).toEqual([recorded])
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
  })

  test(`a stop of a Claude Code session with records waits for ${name} whose save is not done, posts it and records it`, async () => {
    const { machine, order, release } = await machineWithHeldSave("Claude Code", "owed")
    const standIn = directReplyStandIn(() => "stored", body)
    const session = await start(machine, standIn, { runCommand: async () => PRINTED })
    session.relay(raw)
    await passUntil("the save of the answer", () => order.length > 0)
    let isEnded = false
    const stopped = session.end().then(() => {
      isEnded = true
    })
    await pass(2_000)
    expect({ isEnded, tries: standIn.tries }).toEqual({ isEnded: false, tries: [] })

    release()
    await turnsUntil("the session's end", () => isEnded)
    await stopped
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
    expect(await machine.completions()).toEqual([recorded])
  })

  test(`a stop of a Claude Code session with records ends after 3 s though Dispatch does not confirm ${name}, and the next session sends the same one`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn, { runCommand: async () => PRINTED })
    session.relay(raw)
    await passUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const began = Date.now()
    await passThrough("the session's end", session.end())
    expect(Date.now() - began).toBe(3_000)

    const second = heldResponses(standIn, REPLIES_PATH)
    second.release()
    jest.useRealTimers()
    const next = await start(machine, second.standIn)
    const answers = next.relay(raw, 1, 2)
    await passUntil("the relay's done", () => answers().includes("done"))
    expect(held.keys).toEqual([expect.any(String)])
    expect(second.keys).toEqual(held.keys)
    expect(standIn.tries[1]).toEqual(standIn.tries[0])
    expect([next.asked(), next.ran(), next.shown]).toEqual([0, 0, []])
    expect(await machine.completions()).toEqual([recorded])
  })

  test(`a stop of a Claude Code session with records does not wait for ${name} that is still to come, and posts it once it is there`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const running = Promise.withResolvers<string>()
    const session = await start(machine, standIn, {
      ask: () => running.promise,
      runCommand: () => running.promise,
    })
    session.relay(raw)
    await passUntil("the run to start", () => session.asked() + session.ran() === 1)
    const began = Date.now()
    await passThrough("the session's end", session.end({ processLives: true }))
    expect(Date.now() - began).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])

    running.resolve(words)
    await passUntil("the late answer", () => standIn.tries.length === 1)
    await pass(1_000)
    expect(standIn.tries).toEqual([expect.objectContaining({ body: words })])
    expect(await machine.completions()).toEqual([recorded])
  })
}
