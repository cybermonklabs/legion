import { expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { IDEMPOTENCY_KEY_REUSED, legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import {
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { acceptOrResume } from "@legion/pi-shared/stop-told"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import {
  attemptManagedCodexAdmission,
  codexPhaseNewsDirectory,
  forgetManagedCodexAcceptance,
  prepareManagedCodexHandoff,
  retainManagedCodexAcceptance,
} from "../src/legion/codex-phase-news"
import { SESSION, useAnsweringSessions } from "./answering-session"
import { sourceIn } from "./codex-lifecycle-fixture"
import { codexConversations, inputRows } from "./codex-record-fixture"
import { codexRoleFixture, threadId } from "./codex-role-fixture"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const { machineOf, passUntil, start } = useAnsweringSessions()
const open = codexConversations()
const { scratch } = codexRoleFixture()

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
      const { relay, shown } = await start(machine, standIn, { managed: true })

      Object.assign(state, { outage, answersReads })
      const given: string[] = []
      const counted: string[] = []
      for (let delivered = 1; delivered <= TRIES; delivered += 1) {
        const answers = relay(POST, 1, delivered)
        await passUntil(`the relay's answer to delivery ${delivered}`, settledIn(answers))
        given.push(answers().at(-1) ?? "")
        counted.push(...answers().filter((answer) => answer === "refused:busy"))
      }
      expect({ given, shown }).toEqual({ given: Array(TRIES).fill("nak"), shown: [] })
      expect(counted).toEqual([])

      state.outage = undefined
      const answers = relay(POST, 1, TRIES + 1)
      await passUntil("the words", () => shown.length > 0)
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
      await passUntil(`the relay's answer to delivery ${delivered}`, settledIn(answers))
      expect(answers()).toEqual(expect.arrayContaining(["refused:busy", "nak"]))
      expect(shown).toEqual([])
    }
    const answers = relay(POST, 1, 3)
    await passUntil("the relay's done", () => answers().includes("done"))
    expect(shown).toEqual([
      {
        as: "turn",
        text: expect.stringMatching(/notice: message not shown\n {2}event_id: evt-managed/),
      },
    ])
  })
}

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const SEND = "019c0000-0000-7000-8000-000000000001"
const NEXT_SEND = "019c0000-0000-7000-8000-000000000002"
const AT = "2026-09-30T00:00:01Z"

test.each([
  ["a message whose key another address holds", "KEY_REUSED", "message"],
  ["a message whose answer the server lost", "KEY_COMMITTED", "message"],
  ["a direct post read with flat attempts", "KEY_REUSED", "comment"],
  ["a direct post read with a state and attempts in their delivery", "KEY_COMMITTED", "item"],
] as const)(
  "a take whose answer never came is one turn after two recoveries and a kill at Codex's queue: %s",
  async (_, code, form) => {
    const run = open(THREAD, { managed: true })
    run.dispatch.givesCommentItems = form === "item"
    const journal = run.rollout({ made: 1 })
    const queue = run.nativeQueue()
    let generation = 0
    const startNext = async () => {
      generation += 1
      await run.start(journal, { env: { ...run.managedRole(journal, generation), ...queue } })
    }
    await startNext()
    const asked = run.person(SEND, WORDS, { post: form !== "message" })
    await run.killAt(asked, "accept", "with its answer lost")
    run.dispatch.losesTakes(code)

    await startNext()
    await run.killAt(asked, "accept", "with its answer lost")

    await startNext()
    const cut = run.cutNextAdd(true)
    run.send(asked)
    await cut
    await run.kill()
    const shown = await run.nextNativeRun()
    expect(shown.message).toBe(WORDS)

    await startNext()
    const last = run.send(asked)
    run.send(run.person(NEXT_SEND, "Tag it."))
    expect((await run.nextNativeRun()).message).toBe("Tag it.")
    journal.append(...inputRows(shown.message, shown.clientId))
    writeFileSync(
      join(codexPhaseNewsDirectory(run.home, THREAD), `${shown.clientId}.consumed.json`),
      JSON.stringify({ threadId: THREAD, clientId: shown.clientId }),
      { mode: 0o600 },
    )
    await run.until("the answer of the shown message", () => last.answers().includes("done"))

    const { accepts, takeKeys } = run.dispatch
    const keys = takeKeys.filter((_, take) => accepts[take] === `${SEND}#1`)
    expect(keys).toEqual([expect.any(String), keys[0], keys[0]] as string[])
  },
)

test("a saved take whose key another address holds, and whose attempt nobody took, comes once as a card", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  const queue = run.nativeQueue()
  await run.start(journal, { env: { ...run.managedRole(journal, 1), ...queue } })
  const asked = run.person(SEND, WORDS)
  await run.killAt(asked, "accept", "before it")
  run.dispatch.refusesTakes = { status: 422, code: "KEY_REUSED" }

  await run.start(journal, { env: { ...run.managedRole(journal, 2), ...queue } })
  run.send(asked)
  const { message } = await run.nextNativeRun()
  expect(message).toContain(WORDS)
  expect(message).toContain(SEND)
  const { accepts } = run.dispatch
  expect(accepts.filter((take) => take === `${SEND}#1`)).toHaveLength(1)
})

test("two recoveries of one saved take at the same moment queue one turn", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const saved = crypto.randomUUID()
  await retainManagedCodexAcceptance(source, SEND, 1, () => ({ key: saved }))
  const frame = personSendFrame({
    session: threadId,
    eventId: "evt-saved",
    messageId: SEND,
    body: WORDS,
  })
  const keys: (string | undefined)[] = []
  const bothRead = Promise.withResolvers<void>()
  let reads = 0
  const client = {
    acceptMessageDelivery: async (
      ...[, , , , , key]: Parameters<DispatchClient["acceptMessageDelivery"]>
    ) => {
      keys.push(key)
      throw new DispatchServiceError(IDEMPOTENCY_KEY_REUSED, 422, "reused")
    },
    getMessageThread: async (id: string) => {
      reads += 1
      if (reads === 2) bothRead.resolve()
      await bothRead.promise
      const taken = { attempt: 1, session_id: threadId, state: "sent", accepted_at: AT }
      return { message: { id, body: WORDS, deliveries: [taken] }, replies: [] }
    },
  } as unknown as DispatchClient
  const queued: string[] = []
  const recover = async (entry: string): Promise<void> => {
    const accepted = await acceptOrResume({
      actorId: threadId,
      checkRecipient: () => undefined,
      dispatch: async () => client,
      handle: () => undefined,
      handled: () => true,
      rendered: renderInbound(frame, threadId, legacyAgentSubject(threadId)),
      retained: {
        request: ({ id, attempt }, create) =>
          retainManagedCodexAcceptance(source, id, attempt, create),
        forget: ({ id, attempt }) => forgetManagedCodexAcceptance(source, id, attempt),
      },
      warn: () => undefined,
    })
    if (accepted === undefined || accepted === "withdrawn") throw new Error("no turn")
    const { clientId } = await prepareManagedCodexHandoff(
      source,
      inbox,
      entry,
      { content: accepted.turn.body, dispatchMessageId: SEND, dispatchAttempt: 1 },
      1,
    )
    await attemptManagedCodexAdmission(
      source,
      clientId,
      () => undefined,
      () => {
        queued.push(clientId)
      },
    )
  }

  const ended = await Promise.allSettled([recover("1.json"), recover("2.json")])
  expect(keys).toEqual([saved, saved])
  expect(queued).toHaveLength(1)
  expect(ended.map(({ status }) => status).sort()).toEqual(["fulfilled", "rejected"])
  expect(ended).toContainEqual({
    status: "rejected",
    reason: new Error("The managed Codex input cannot begin a new queue attempt"),
  })
})
