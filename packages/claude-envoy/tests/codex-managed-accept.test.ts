import { expect, test } from "bun:test"
import {
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/pi-shared/accept-user-turn"
import { SESSION, useAnsweringSessions } from "./answering-session"
import { personPostFrame } from "./dispatch-frames"

const { clock, machineOf, start, waitUntil } = useAnsweringSessions()

const WORDS = "Ship it."
const POST = personPostFrame({
  session: SESSION,
  eventId: "evt-managed",
  postId: DIRECT_POST,
  body: WORDS,
  mode: "steer",
})
const TRIES = 5

type Outage = 401 | 403 | 503 | "no answer"

function takingStandIn() {
  const replies = directReplyStandIn(() => "stored", WORDS)
  const takeKeys: (string | null)[] = []
  const state: { outage: Outage | undefined; answersReads: boolean } = {
    outage: undefined,
    answersReads: true,
  }
  const away = (outage: Outage): Response => {
    if (outage === "no answer") throw new DOMException("The operation timed out.", "TimeoutError")
    return Response.json({ code: "UNAVAILABLE", error: "Dispatch is away" }, { status: outage })
  }
  const standIn: DirectReplyStandIn = {
    ...replies,
    fetchImpl: keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
      const isTake = new URL(input instanceof Request ? input.url : input).pathname.endsWith(
        "/deliveries/1/state",
      )
      if (isTake) takeKeys.push(new Headers(init?.headers).get("Idempotency-Key"))
      if (state.outage !== undefined && (isTake || !state.answersReads)) return away(state.outage)
      const answer = await replies.fetchImpl(input, init)
      if (!isTake) return answer
      return Response.json({
        ...((await answer.json()) as object),
        session_id: SESSION,
        attempt: 1,
        accepted_at: new Date().toISOString(),
        accepted_as: "user_turn",
      })
    }) as typeof fetch,
  }
  return { standIn, state, takeKeys }
}

const settledIn = (answers: () => readonly string[]) => () =>
  answers().some((answer) => answer === "nak" || answer === "done")

for (const outage of [401, 503, "no answer"] as const) {
  for (const answersReads of [false, true]) {
    test(`a managed Codex worker shows a person's words once after ${TRIES} deliveries while Dispatch gives ${outage} to ${answersReads ? "each take" : "every request"}`, async () => {
      const machine = await machineOf("Codex")
      const { standIn, state, takeKeys } = takingStandIn()
      const { relay, scope, shown } = await start(machine, standIn, { managed: true })

      Object.assign(state, { outage, answersReads })
      const given: string[] = []
      const counted: string[] = []
      for (let delivered = 1; delivered <= TRIES; delivered += 1) {
        const first = takeKeys.length
        const answers = relay(POST, 1, delivered)
        const what = `the relay's answer to delivery ${delivered}`
        const done = settledIn(answers)
        await waitUntil(
          "the take to reach Dispatch or settle",
          () => takeKeys.length > first || done(),
        )
        const key = takeKeys[first]
        if (!done()) {
          expect(key).toBeString()
          await clock().advanceUntil(what, done, {
            within: USER_TURN_ACCEPT_TIMEOUT_MS.comment,
            owner: `${scope}/dispatch:${key}`,
          })
        }
        if (outage === 503 && (answersReads || key !== undefined))
          expect(takeKeys.length - first).toBe(5)
        given.push(answers().at(-1) ?? "")
        counted.push(...answers().filter((answer) => answer === "refused:busy"))
      }
      if (outage === 503) expect(takeKeys.length).toBeGreaterThanOrEqual(5)
      expect({ given, shown }).toEqual({ given: Array(TRIES).fill("nak"), shown: [] })
      expect(counted).toEqual([])

      state.outage = undefined
      const answers = relay(POST, 1, TRIES + 1)
      await waitUntil("the words", () => shown.length > 0)
      expect(shown).toEqual([{ as: "turn", text: WORDS }])
      expect(answers()).not.toContain("nak")
      expect(new Set(takeKeys).size).toBe(1)
    })
  }
}

for (const refusedBy of ["Codex", "Dispatch"] as const) {
  test(`three refusals by ${refusedBy} itself give the managed worker a card that names the message`, async () => {
    const machine = await machineOf("Codex")
    const { standIn, state } = takingStandIn()
    const { relay, shown } = await start(machine, standIn, {
      managed: true,
      queueRefuses: (content) => refusedBy === "Codex" && content === WORDS,
    })
    if (refusedBy === "Dispatch") state.outage = 403

    for (const delivered of [1, 2]) {
      const answers = relay(POST, 1, delivered)
      await waitUntil(`the relay's answer to delivery ${delivered}`, settledIn(answers))
      expect(answers()).toEqual(expect.arrayContaining(["refused:busy", "nak"]))
      expect(shown).toEqual([])
    }
    const answers = relay(POST, 1, 3)
    await waitUntil("the relay's done", () => answers().includes("done"))
    expect(shown).toEqual([
      {
        as: "turn",
        text: expect.stringMatching(/notice: message not shown\n {2}event_id: evt-managed/),
      },
    ])
  })
}
