import { expect, jest, test } from "bun:test"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { heldResponses, SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const {
  machineOf,
  machineWithHeldCompletion,
  passThrough,
  passUntil,
  passUntilRecorded,
  start,
} = useAnsweringSessions()

const post = (body: string, mode: "steer" | "btw" = "steer"): string =>
  personPostFrame({
    session: SESSION,
    eventId: "evt-first",
    postId: DIRECT_POST,
    body,
    mode,
  })

const REPLIES_PATH = "/direct-replies"

test("a stop of a Codex session waits for the record of a command that its router just refused", async () => {
  const { machine, order, release } = await machineWithHeldCompletion("Codex")
  const standIn = directReplyStandIn(() => "stored", "/compact")
  const session = await start(machine, standIn)
  session.give(post("/compact"))
  await passUntil("the save of the refused command", () => order.length > 0)
  expect(standIn.tries).toHaveLength(1)

  const stopped = session.end().then(() => order.push("stopped"))
  await turnsUntil("the session to leave Envoy", session.hasLeft)
  for (let turns = 20; turns > 0; turns -= 1) await turn()
  expect(order).toEqual(["the save began"])
  release()
  await turnsUntil("the save", () => order.length > 1)
  await passThrough("the session's end", stopped)

  expect(order).toEqual(["the save began", "committed", "stopped"])
  expect(await machine.completions()).toEqual(["answered-command"])
})

for (const { answer, body, mode, recorded } of [
  {
    answer: "the refusal of a command",
    body: "/compact",
    mode: "steer",
    recorded: "answered-command",
  },
  {
    answer: "a side question's answer",
    body: "what blocks it?",
    mode: "btw",
    recorded: "answered-side-question",
  },
] as const) {
  const raw = post(body, mode)

  test(`a stop of a Codex session ends though Dispatch does not confirm ${answer}, and the next session sends the same one`, async () => {
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn)
    session.give(raw)
    await passUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    await passThrough("the session's end", session.end())
    expect(await machine.completions()).toEqual([])

    const second = heldResponses(standIn, REPLIES_PATH)
    second.release()
    jest.useRealTimers()
    const next = await start(machine, second.standIn)
    await passUntilRecorded(machine, [recorded])
    const again = next.give(raw)
    await passUntil("the word on the message given again", again.isHandled)
    expect(held.keys).toEqual([expect.any(String)])
    expect(second.keys).toEqual(held.keys)
    expect(standIn.tries[1]).toEqual(standIn.tries[0])
    expect(next.asked()).toBe(0)
    expect(next.shown).toEqual([])
    expect(await machine.completions()).toEqual([recorded])
  })
}

test("a stop of a Codex session does not wait for a side question that still runs, which the next session shows once as a possible repeat", async () => {
  const raw = post("what blocks it?", "btw")
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "stored")
  const session = await start(machine, standIn, {
    ask: () => Promise.withResolvers<string>().promise,
  })
  session.give(raw)
  await passUntil("the question to be asked", () => session.asked() === 1)
  const began = Date.now()
  await passThrough("the session's end", session.end())
  expect(Date.now() - began).toBeLessThanOrEqual(1_000)

  jest.useRealTimers()
  const next = await start(machine, standIn)
  const again = next.give(raw)
  await passUntil("the word on the message given again", again.isHandled)
  expect(standIn.tries).toEqual([])
  expect(next.asked()).toBe(0)
  expect(next.shown).toEqual([{ as: "turn", text: expect.stringContaining(MAY_BE_A_REPEAT) }])
  expect(await machine.completions()).toEqual(["conversation"])
})

test("a command whose accept Dispatch has not answered at the stop of a Codex session is refused once by the next session, and never shown", async () => {
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "stored", "/compact")
  const held = heldResponses(standIn, "/state")
  const session = await start(machine, held.standIn)
  session.give(post("/compact"))
  await passUntil("the accept to reach Dispatch", () => held.keys.length === 1)
  const began = Date.now()
  await passThrough("the session's end", session.end())
  expect(Date.now() - began).toBeLessThanOrEqual(1_000)
  expect(standIn.tries).toEqual([])

  jest.useRealTimers()
  const next = await start(machine, standIn)
  const again = next.give(post("/compact"))
  await passUntilRecorded(machine, ["answered-command"])
  expect(again.isHandled()).toBe(true)
  expect(standIn.tries).toEqual([
    expect.objectContaining({
      body: `/compact was not run: ${CODEX_COMMAND_REFUSAL}`,
      command_outcome: "refused",
    }),
  ])
  expect(next.shown).toEqual([])
})
