import { expect, jest, test } from "bun:test"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { ANSWER, heldResponses, SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const { machineOf, passThrough, passUntil, passUntilRecorded, start } = useAnsweringSessions()

const REPLIES_PATH = "/direct-replies"
const PRINTED = "Total cost: $1.02"

const post = (body: string, mode: "steer" | "btw"): string =>
  personPostFrame({ session: SESSION, eventId: "evt-first", postId: DIRECT_POST, body, mode })

test.each([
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
] as const)(
  "a stop of a Claude Code session ends though Dispatch does not confirm $name, and the next session sends the same one",
  async ({ body, mode, words, recorded }) => {
    const raw = post(body, mode)
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn, { runCommand: async () => PRINTED })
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
    expect(standIn.tries).toEqual([
      expect.objectContaining({ body: words }),
      expect.objectContaining({ body: words }),
    ])
    expect(standIn.tries[1]).toEqual(standIn.tries[0])
    expect([next.asked(), next.ran(), next.shown]).toEqual([0, 0, []])
    expect(await machine.completions()).toEqual([recorded])
  },
)
