import { expect, test } from "bun:test"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { carry, openRuntime } from "./carried-turn"
import { personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("codex-user-turns-")
const THREAD = "33333333-3333-4333-8333-333333333333"
const NEXT_THREAD = "55555555-5555-4555-8555-555555555555"

test("a side question is asked in its own Codex thread, also where Codex leaves it just before the question", async () => {
  const runtime = await openRuntime(THREAD, temp())
  const askedIn: string[] = []
  const looks = [THREAD]
  const router = createCodexUserTurnRouter({
    records: runtime,
    runningSession: () => looks.shift() ?? NEXT_THREAD,
    deliver: async () => {
      throw new Error("a side question must only ask")
    },
    ask: async (_, thread) => {
      askedIn.push(thread)
      return `the answer of ${thread}`
    },
  })
  const raw = personSendFrame({
    session: THREAD,
    eventId: "send",
    messageId: "44444444-4444-4444-8444-444444444444",
    body: "what blocks it?",
    mode: "btw",
  })
  try {
    expect(await carry(router, THREAD, raw).effect).toEqual({
      kind: "answered-side-question",
      result: { body: `the answer of ${THREAD}` },
    })
    expect(askedIn).toEqual([THREAD])
  } finally {
    await runtime.close()
  }
})
