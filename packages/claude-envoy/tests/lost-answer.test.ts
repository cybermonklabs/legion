import { describe, expect, jest, test } from "bun:test"
import { appendFile } from "node:fs/promises"
import { IDEMPOTENCY_KEY_COMMITTED, legacyAgentSubject } from "@legion/contracts"
import { DispatchNoRouteError, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import {
  asMessageFrame,
  cardCommand,
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
  longestWait,
  ROUTE_TRIES,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { handledAttemptKey, typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { until } from "@legion/test-fixtures/wait"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { COMMAND_WAITING_MS, modelPicked } from "../src/user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  ANSWER,
  claudeTranscript,
  type Host,
  SESSION,
  useAnsweringSessions,
} from "./answering-session"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const QUESTION = "What blocks the release?"
const COMMAND = "/model anthropic/opus"
const MINUTE = 60_000

const HOSTS = [
  { host: "Claude Code", as: "row" },
  { host: "Codex", as: "turn" },
] as const satisfies readonly { readonly host: Host; readonly as: string }[]

const post = (body: string, mode: "btw" | "steer") =>
  personPostFrame({ session: SESSION, eventId: "evt-lost", postId: DIRECT_POST, body, mode })
const SIDE_QUESTION = post(QUESTION, "btw")
const COMMAND_POST = post(COMMAND, "steer")

const outcomeOf = (host: Host): string =>
  host === "Codex"
    ? (typedInputReply(COMMAND, { error: CODEX_COMMAND_REFUSAL }) ?? "")
    : modelPicked("anthropic/opus")

const answersOf = (host: Host) => [
  { name: "a side question's answer", raw: SIDE_QUESTION, words: QUESTION, said: ANSWER },
  { name: "a command's outcome", raw: COMMAND_POST, words: COMMAND, said: outcomeOf(host) },
]

const peer = (label: string): string =>
  JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_session: "ses_peer",
    topic: legacyAgentSubject(SESSION),
    dedupe_key: `delivery-${label}`,
    issued_at: 1_760_000_000_000,
    payload_summary: `peer message ${label}`,
  })

const {
  fakeClock,
  gate,
  machineOf,
  machineWithLockHolder,
  machineWithoutRecords,
  pass,
  passThrough,
  passUntil,
  realClock,
  start,
} = useAnsweringSessions()
const scratchState = useScratchState()
type Session = Awaited<ReturnType<typeof start>>

async function startOnFakeClock(...args: Parameters<typeof start>): Promise<Session> {
  const session = await start(...args)
  await fakeClock()
  return session
}

const ENDINGS = [
  [
    "shut down",
    (session) => {
      session.end({ processLives: true }).catch(() => undefined)
    },
  ],
  ["moved to another id", ({ identity }) => identity.set("ses_after_clear")],
] as const satisfies readonly (readonly [string, (session: Session) => void])[]

const bodies = ({ tries }: DirectReplyStandIn) => tries.map(({ body }) => body)

const firstTry = ({ tries }: DirectReplyStandIn) =>
  passUntil("the first try", () => tries.length > 0)

for (const { host, as } of HOSTS) {
  describe(`an answer to a person, in ${host} with its records`, () => {
    for (const { name, raw, words, said } of answersOf(host)) {
      test(`${name} that Dispatch refuses for good is told once as a ${as} and recorded as failed, and its next delivery does nothing`, async () => {
        const machine = await machineOf(host)
        const standIn = directReplyStandIn(() => "refused", COMMAND)
        const { notices, relay } = await start(machine, standIn)

        const first = relay(raw)
        await passUntil("the relay's done", () => first().includes("done"))
        const again = relay(raw, 1, 2)
        await passUntil("the repeat's done", () => again().includes("done"))
        await fakeClock()
        await pass(2 * MINUTE)

        expect(bodies(standIn)).toEqual([said])
        expect(notices().map((shown) => shown.as)).toEqual([as])
        const [notice] = notices()
        expect(notice?.text).toContain("did not store")
        expect(notice?.text).toContain(words)
        expect(notice?.text).toContain(said)
        expect(notice?.text).toEndWith(`: ${cardCommand(raw, SESSION)}`)
        expect(await machine.completions()).toEqual(["failed"])
      })

      test.each([
        { outage: "older build", told: ["An older build of Dispatch is running"] },
        { outage: "unavailable", told: [] },
      ] as const)(
        `${name} waits out an outage ($outage) with its delivery open, and is stored once`,
        async ({ outage, told }) => {
          const standIn = directReplyStandIn(() => outage, COMMAND)
          const { notices, relay } = await startOnFakeClock(await machineOf(host), standIn)

          const answers = relay(raw)
          await firstTry(standIn)
          await pass(12 * MINUTE)
          expect(answers()).toContain("progress")
          expect(answers()).not.toContain("nak")

          const before = standIn.tries.length
          standIn.answers = () => "stored"
          await pass(MINUTE)
          await passUntil("the relay's done", () => answers().includes("done"))

          expect(standIn.tries).toHaveLength(before + 1)
          expect(new Set(bodies(standIn))).toEqual(new Set([said]))
          expect(notices().map(({ text }) => text)).toEqual(
            told.map((cause) => expect.stringContaining(cause)),
          )
        },
      )

      test.each(["not signed in", "proxy refused"] as const)(
        `${name} that waits for the session's sign-in (%s) is told once, after ten minutes, and is stored by itself`,
        async (refusal) => {
          const standIn = directReplyStandIn(() => refusal, COMMAND)
          const { notices, relay } = await startOnFakeClock(await machineOf(host), standIn)

          const answers = relay(raw)
          await firstTry(standIn)
          await pass(9 * MINUTE)
          expect(notices()).toEqual([])
          await pass(16 * MINUTE)

          const before = standIn.tries.length
          standIn.answers = () => "stored"
          await pass(MINUTE)
          await passUntil("the relay's done", () => answers().includes("done"))

          expect(standIn.tries).toHaveLength(before + 1)
          expect(standIn.tries.at(-1)?.body).toBe(said)
          const [notice, ...others] = notices()
          expect(others).toEqual([])
          expect(notice?.text).toContain("The sign-in of this session is not accepted")
          expect(notice?.text).toContain(DIRECT_POST)
          expect(notice?.text).toContain(said)
        },
      )

      test(`${name} that waits holds up no other mail, which shows in its order`, async () => {
        const standIn = directReplyStandIn(() => "unavailable", COMMAND)
        const { relay, shown } = await startOnFakeClock(await machineOf(host), standIn)
        const labels = ["one", "two", "three"]

        const waiting = relay(raw)
        await firstTry(standIn)
        await pass(10 * MINUTE)
        expect(longestWait(standIn)).toBeWithin(MINUTE, MINUTE + 2_000)
        const others = labels.map((label, index) => relay(peer(label), 2 + index))
        await passUntil("the other mail's done", () =>
          others.every((answers) => answers().includes("done")),
        )

        expect(shown.map(({ text }) => text)).toEqual(
          labels.map((label) => expect.stringContaining(`message ${label}`)),
        )
        expect(waiting()).not.toContain("done")
      })
    }

    test("an answer that a later try stores brings no notice", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "unavailable" : "stored"))
      const { notices, relay } = await start(machine, standIn)

      const answers = relay(SIDE_QUESTION)
      await passUntil("the relay's done", () => answers().includes("done"))

      expect(bodies(standIn)).toEqual([ANSWER, ANSWER])
      expect(notices()).toEqual([])
      expect(await machine.completions()).toEqual(["answered-side-question"])
    })

    test("an answer that waits costs Dispatch no more than one request a minute", async () => {
      const standIn = directReplyStandIn(() => "unavailable")
      const { relay } = await startOnFakeClock(await machineOf(host), standIn)

      relay(SIDE_QUESTION)
      await firstTry(standIn)
      await pass(4 * MINUTE)
      const before = standIn.tries.length
      await pass(10 * MINUTE)
      expect(standIn.tries.length - before).toBeWithin(1, 11)
    })

    test("an answer whose write landed is said to be stored perhaps, with the command that reads the conversation, and is recorded as answered", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "landed")
      const { notices, relay } = await start(machine, standIn)

      const answers = relay(SIDE_QUESTION)
      await passUntil("the relay's done", () => answers().includes("done"))
      await fakeClock()
      await pass(2 * MINUTE)

      expect(standIn.tries).toHaveLength(1)
      const [notice, ...others] = notices()
      expect(others).toEqual([])
      expect(notice?.text).not.toContain("did not store")
      expect(notice?.text).toContain("may have stored")
      expect(notice?.text).toContain(`dispatch read --comment ${DIRECT_POST}`)
      expect(notice?.text).toContain(ANSWER)
      expect(await machine.completions()).toEqual(["answered-side-question"])
    })

    for (const [ending, end] of ENDINGS) {
      test(`a session that ${ending} before Dispatch refuses its answer is told nothing, and records nothing`, async () => {
        const machine = await machineOf(host)
        const standIn = directReplyStandIn(() => "unavailable")
        const session = await startOnFakeClock(machine, standIn)

        session.relay(SIDE_QUESTION)
        await firstTry(standIn)
        end(session)
        standIn.answers = () => "refused"
        await pass(2 * MINUTE)

        expect(session.notices()).toEqual([])
        expect(await machine.completions()).toEqual([])
      })
    }

    test("a command whose session ended in an outage is answered by the next one with its saved outcome, and does not run again", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable", COMMAND)
      const ended = await startOnFakeClock(machine, standIn)
      ended.relay(COMMAND_POST)
      await firstTry(standIn)
      await pass(2 * MINUTE)
      const stopped = passThrough("the session's end", ended.end())
      await pass(3_000)
      await stopped
      const tried = standIn.tries.length

      await realClock()
      const next = await start(machine, standIn)
      standIn.answers = () => "stored"
      const answers = next.relay(COMMAND_POST, 1, 2)
      await passUntil("the relay's done", () => answers().includes("done"))

      expect(next.ran()).toBe(0)
      expect(standIn.tries).toHaveLength(tried + 1)
      expect(bodies(standIn).at(-1)).toBe(outcomeOf(host))
      expect([...ended.shown, ...next.shown]).toEqual([])
    })

    test("a side question whose session ended in an outage is answered by the next one with its saved answer, and is not asked again", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable")
      const ended = await startOnFakeClock(machine, standIn)
      ended.relay(SIDE_QUESTION)
      await firstTry(standIn)
      await pass(2 * MINUTE)
      const stopped = passThrough("the session's end", ended.end())
      await pass(3_000)
      await stopped
      standIn.answers = () => "stored"
      const tried = standIn.tries.length

      await realClock()
      const next = await start(machine, standIn)
      const answers = next.relay(SIDE_QUESTION, 1, 2)
      await passUntil("the relay's done", () => answers().includes("done"))
      await fakeClock()
      await pass(MINUTE)

      expect(next.asked()).toBe(0)
      expect(standIn.tries).toHaveLength(tried + 1)
      expect(bodies(standIn).at(-1)).toBe(ANSWER)
      expect([...ended.shown, ...next.shown]).toEqual([])
    })

    test("a refused outcome is told before its record, so a kill between them leaves the person or the agent told", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "refused", COMMAND)
      const killed = await start(machine, standIn)
      const toldAtRecord: number[] = []
      killed.refuseCompletions(() => {
        toldAtRecord.push(killed.notices().length)
      })
      killed.relay(COMMAND_POST)
      await passUntil("the record's first try", () => toldAtRecord.length > 0)
      await passThrough("the process's end", killed.end())
      await passUntil(
        "the killed session's records to write again",
        () => killed.writesAfterKill() > 0,
      )
      expect(toldAtRecord[0]).toBe(1)
      expect(await machine.completions()).toEqual([])
      const tried = standIn.tries.length

      standIn.answers = () => "stored"
      const next = await start(machine, standIn)
      const answers = next.relay(COMMAND_POST, 1, 2)
      await passUntil("the relay's done", () => answers().includes("done"))
      await passUntil("the next session's try", () => standIn.tries.length > tried)

      expect(standIn.tries).toHaveLength(tried + 1)
      expect(bodies(standIn).at(-1)).toBe(outcomeOf(host))
    })

    test.each([
      ["refused", "failed"],
      ["landed", "answered-side-question"],
    ] as const)(
      "an answer that %s is recorded only once the notice's own row is in the conversation",
      async (answer, recorded) => {
        const machine = await machineOf(host)
        const row = gate()
        machine.rowsWait = row.promise
        const { notices, relay } = await startOnFakeClock(
          machine,
          directReplyStandIn(() => answer),
        )

        const answers = relay(SIDE_QUESTION)
        await passUntil("the notice", () => notices().length > 0)
        await pass(5_000)
        expect(answers()).not.toContain("done")
        expect(await machine.completions()).toEqual([])

        row.resolve()
        await pass(2_000)
        await passUntil("the relay's done", () => answers().includes("done"))
        expect(await machine.completions()).toEqual([recorded])
        expect(notices()).toHaveLength(1)
      },
    )

    test("a notice whose row a kill stopped is told by the next session", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "refused", COMMAND)
      machine.rowsWait = gate().promise
      const killed = await startOnFakeClock(machine, standIn)
      killed.relay(COMMAND_POST)
      await passUntil("the notice", () => killed.notices().length > 0)
      await pass(MINUTE)
      const stopped = passThrough("the process's end", killed.end())
      await pass(3_000)
      await stopped

      machine.rowsWait = undefined
      await realClock()
      const next = await start(machine, standIn)
      const answers = next.relay(COMMAND_POST, 1, 2)
      await passUntil("the relay's done", () => answers().includes("done"))

      expect(next.notices()).toHaveLength(1)
    })

    test("a notice whose row stands is not shown again after a kill before its record", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "refused", COMMAND)
      let refusals = 0
      const killed = await start(machine, standIn)
      killed.refuseCompletions(() => {
        refusals += 1
      })
      killed.relay(COMMAND_POST)
      await passUntil("the record's first try", () => refusals > 0)
      await passThrough("the process's end", killed.end())
      await passUntil(
        "the killed session's records to write again",
        () => killed.writesAfterKill() > 0,
      )
      expect(await machine.completions()).toEqual([])
      expect(killed.notices()).toHaveLength(1)
      const tried = standIn.tries.length

      const next = await start(machine, standIn)
      const answers = next.relay(COMMAND_POST, 1, 2)
      await passUntil("the relay's done", () => answers().includes("done"))
      await passUntil("the next session's try", () => standIn.tries.length > tried)
      await until("the record of the refusal", async () =>
        (await machine.completions()).includes("failed"),
      )
      expect(next.notices()).toEqual([])
    })
  })
}

test.each(["Codex", "Claude Code"] as const)(
  "a %s completion whose save waits on the records lock under the fake clock lets a second of it pass once the lock is free",
  async (host) => {
    const { machine, holdLockBefore, lockWaits } = await machineWithLockHolder(host)
    const session = await startOnFakeClock(
      machine,
      directReplyStandIn(() => "stored"),
    )
    const lock = holdLockBefore("completion")
    const answers = session.relay(SIDE_QUESTION)
    await passThrough("the records lock to be held", lock.held)
    await passUntil("the completion to wait for the records lock", () => lockWaits() > 0)
    const passed = pass(1_000)
    await passThrough("the records lock to be free", lock.release())
    await passThrough("a second of the fake clock", passed)
    await passUntil("the relay's done", () => answers().includes("done"))
    expect(await machine.completions()).toEqual(["answered-side-question"])
  },
)

test.each([
  { what: "side question", raw: SIDE_QUESTION, ranBefore: 1 },
  { what: "command", raw: COMMAND_POST, ranBefore: 1 },
])(
  "a kill while Claude Code holds the notice of a refused answer back runs its $what no second time, and tells the next session of the refusal",
  async ({ raw, ranBefore }) => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "refused", COMMAND)
    machine.rowsWait = gate().promise
    const killed = await startOnFakeClock(machine, standIn)
    const answers = killed.relay(raw)
    await passUntil("the notice", () => killed.notices().length > 0)
    const [notice] = killed.notices()
    const held = storedRow("2.1.358", "held", {
      sessionId: SESSION,
      uuid: crypto.randomUUID(),
      text: notice?.text ?? "",
    })
    await appendFile(claudeTranscript(machine.directory), `${JSON.stringify(held)}\n`)
    await pass(6 * MINUTE)
    expect(killed.asked() + killed.ran()).toBe(ranBefore)
    expect(killed.notices()).toHaveLength(1)
    expect(answers()).not.toContain("done")
    expect(await machine.completions()).toEqual([])
    const stopped = passThrough("the process's end", killed.end())
    await pass(3_000)
    await stopped

    machine.rowsWait = undefined
    await realClock()
    const next = await start(machine, standIn)
    const again = next.relay(raw, 1, 2)
    await passUntil("the relay's done", () => again().includes("done"))
    expect(next.asked() + next.ran()).toBe(0)
    expect(next.notices()).toHaveLength(1)
  },
)

for (const linked of [true, false]) {
  test(`a Claude Code pane with ${linked ? "a" : "no"} link to the mod gets the notice as a queued card, and the message is done`, async () => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "refused")
    const { notices, relay } = await start(machine, standIn, { inPane: true, linked })

    const answers = relay(SIDE_QUESTION)
    await passUntil("the relay's done", () => answers().includes("done"))

    expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("did not store") }])
    expect(await machine.completions()).toEqual(["failed"])
  })
}

test("the notice of a refused outcome waits at the bridge for the running turn as no person's message, and the outcome is recorded after it", async () => {
  const machine = await machineOf("Claude Code")
  const standIn = directReplyStandIn(() => "refused", COMMAND)
  const openTurn = gate()
  const { atBridge, notices, relay } = await startOnFakeClock(machine, standIn, {
    inPane: true,
    turnEnd: openTurn.promise,
  })

  const answers = relay(COMMAND_POST)
  await passUntil("the notice at the bridge", () => atBridge.length > 0)
  await pass(6 * MINUTE)
  expect(atBridge.map(({ messageId }) => messageId)).toEqual([undefined])
  expect(answers()).not.toContain("done")
  expect(await machine.completions()).toEqual([])

  openTurn.resolve()
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("did not store") }])
  expect(await machine.completions()).toEqual(["failed"])
})

test("a notice that a Stop takes from the pane before Claude Code confirms it is told again, and the outcome is recorded only after it stands", async () => {
  const machine = await machineOf("Claude Code")
  const recorded: (readonly string[])[] = []
  const { atBridge, notices, relay } = await start(
    machine,
    directReplyStandIn(() => "refused", COMMAND),
    {
      inPane: true,
      givesBack: [
        async () => {
          recorded.push(await machine.completions())
          return { outcome: "withdrawn", reason: "a Stop withdrew the message" }
        },
        async () => {
          recorded.push(await machine.completions())
          throw new Error("Claude Code ended the step without taking the delivery")
        },
      ],
    },
  )

  const answers = relay(COMMAND_POST)
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(recorded).toEqual([[], []])
  expect(atBridge).toHaveLength(3)
  expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("did not store") }])
  expect(await machine.completions()).toEqual(["failed"])
})

test("a pane that ends while the notice of a refused outcome waits at the bridge records nothing, and the next session is told", async () => {
  const machine = await machineOf("Claude Code")
  const standIn = directReplyStandIn(() => "refused", COMMAND)
  const ended = await start(machine, standIn, {
    inPane: true,
    turnEnd: gate().promise,
  })
  ended.relay(COMMAND_POST)
  await passUntil("the notice at the bridge", () => ended.atBridge.length > 0)
  await passThrough("the session's end", ended.end())
  expect(await machine.completions()).toEqual([])

  const next = await start(machine, standIn, { inPane: true })
  const answers = next.relay(COMMAND_POST, 1, 2)
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(next.notices()).toEqual([{ as: "card", text: expect.stringContaining("may have stored") }])
  expect(await machine.completions()).toEqual(["failed"])
})

test("a sign-in notice behind a turn that does not end, on the bridge, holds up no try, and the answer is stored once the sign-in is back", async () => {
  const machine = await machineOf("Claude Code")
  const standIn = directReplyStandIn(() => "not signed in")
  const openTurn = gate()
  const { notices, relay } = await startOnFakeClock(machine, standIn, {
    inPane: true,
    turnEnd: openTurn.promise,
  })

  const answers = relay(SIDE_QUESTION)
  await firstTry(standIn)
  await pass(14 * MINUTE)
  const before = standIn.tries.length
  await pass(3 * MINUTE)
  expect(standIn.tries.length).toBeGreaterThan(before)

  standIn.answers = () => "stored"
  await pass(MINUTE)
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(standIn.tries.at(-1)?.body).toBe(ANSWER)
  expect(await machine.completions()).toEqual(["answered-side-question"])
  expect(notices()).toEqual([])

  openTurn.resolve()
  await passUntil("the notice", () => notices().length > 0)
  await pass(MINUTE)
  expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("not accepted") }])
})

for (const unread of [1, 3]) {
  test(`a Codex session whose transcript is unread at ${unread} of the notice's tries is told once`, async () => {
    const standIn = directReplyStandIn(() => "refused")
    const { notices, queuedCards, reads, relay } = await start(await machineOf("Codex"), standIn, {
      unread,
    })

    const answers = relay(SIDE_QUESTION)
    await passUntil("the relay's done", () => answers().includes("done"))
    await fakeClock()
    await pass(MINUTE)

    expect(notices()).toEqual([{ as: "turn", text: expect.stringContaining(ANSWER) }])
    expect(queuedCards()).toMatchObject([{ source: "envoy", sender: "envoy" }])
    expect(reads()).toBe(unread + 1)
  })
}

test("a Codex session that ends while its transcript is unread gets no further try of the notice, and records nothing", async () => {
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "refused")
  const { identity, notices, reads, relay } = await startOnFakeClock(machine, standIn, {
    unread: 100,
  })

  relay(SIDE_QUESTION)
  await turnsUntil("the first try of the notice", () => reads() > 0)
  identity.set("ses_after_clear")
  await pass(MINUTE)

  expect(reads()).toBe(1)
  expect(notices()).toEqual([])
  expect(await machine.completions()).toEqual([])
})

test("a refused word that a command still runs brings no notice, and its refused outcome brings one", async () => {
  const body = "/compact keep the plan"
  const outcome = "Done: 42 entries."
  const running = gate("")
  const standIn = directReplyStandIn(() => "refused", body)
  const { notices, ran, relay } = await startOnFakeClock(await machineOf("Claude Code"), standIn, {
    runCommand: () => running.promise,
  })

  relay(post(body, "steer"))
  await passUntil("the command to run", () => ran() > 0)
  await pass(COMMAND_WAITING_MS + 1_000)
  expect(standIn.tries).toHaveLength(1)
  expect(notices()).toEqual([])

  running.resolve(outcome)
  await passUntil("the notice", () => notices().length > 0)
  expect(notices()).toEqual([
    { as: "row", text: expect.stringContaining(`The outcome was:\n\`\`\`\n${outcome}\n`) },
  ])
})

async function noMore(): Promise<void> {
  for (let left = 20; left > 0; left -= 1) await turn()
}

async function throughRouteWaits(
  standIn: DirectReplyStandIn,
  from: number,
  waiting: () => void = () => undefined,
): Promise<void> {
  await turnsUntil(`try ${from} at Dispatch`, () => standIn.tries.length >= from)
  for (let attempt = from + 1; attempt < from + ROUTE_TRIES; attempt += 1) {
    await noMore()
    waiting()
    await turnsUntil(`try ${attempt} at Dispatch`, () => standIn.tries.length >= attempt, {
      each: () => jest.advanceTimersByTime(50),
    })
  }
}

describe("an answer that Dispatch did not store, in Claude Code without host records", () => {
  test("a side question's answer is told after the last try, once and with no turn, with the command of its card", async () => {
    const standIn = directReplyStandIn(() => "older build")
    const { notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn)

    relay(SIDE_QUESTION)
    await throughRouteWaits(standIn, 1, () => expect(notices()).toEqual([]))
    await turnsUntil("the notice", () => notices().length > 0)
    await throughRouteWaits(standIn, 5)
    await noMore()

    expect(bodies(standIn)).toEqual([...Array(4).fill(ANSWER), ...Array(4).fill(undefined)])
    expect(notices().map(({ as }) => as)).toEqual(["row"])
    const [notice] = notices()
    expect(notice?.text).toContain("did not store")
    expect(notice?.text).toContain(QUESTION)
    expect(notice?.text).toContain(ANSWER)
    expect(notice?.text).toEndWith(`: ${cardCommand(SIDE_QUESTION, SESSION)}`)
  })

  test("an answer to a post in the form of a message is told after Dispatch refused it, with the command of its card", async () => {
    const standIn = directReplyStandIn(() => "unknown post")
    const { notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn)
    const raw = asMessageFrame(SIDE_QUESTION)

    relay(raw)
    await turnsUntil("the notice", () => notices().length > 0)
    await noMore()

    expect(bodies(standIn)).toEqual([ANSWER, undefined])
    expect(notices()).toHaveLength(1)
    const [notice] = notices()
    expect(notice?.text).toContain("did not store your answer")
    expect(notice?.text).toContain(ANSWER)
    expect(notice?.text).toEndWith(`: ${cardCommand(raw, SESSION)}`)
  })

  test("an answer that a later try stores brings no notice", async () => {
    const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "unavailable" : "stored"))
    const { notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn)

    relay(SIDE_QUESTION)
    await turnsUntil("the first try", () => standIn.tries.length === 1)
    await turnsUntil("the second try", () => standIn.tries.length === 2, {
      each: () => jest.advanceTimersByTime(50),
    })
    await noMore()

    expect(notices()).toEqual([])
  })

  // If this test fails because it is brittle, delete it.
  test("an answer whose write landed is said to be stored perhaps, with the command that reads the conversation", async () => {
    const standIn = directReplyStandIn(() => "landed")
    const { notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn)

    relay(SIDE_QUESTION)
    await turnsUntil("the notice", () => notices().length > 0)
    await noMore()

    expect(standIn.tries).toHaveLength(1)
    expect(notices()).toHaveLength(1)
    const [notice] = notices()
    expect(notice?.text).not.toContain("did not store")
    expect(notice?.text).toContain("may have stored")
    expect(notice?.text).toContain(`dispatch read --comment ${DIRECT_POST}`)
    expect(notice?.text).toContain(ANSWER)
  })

  test("a command's outcome is told with the command after the last try", async () => {
    const standIn = directReplyStandIn(() => "older build", COMMAND)
    const { notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn)

    relay(COMMAND_POST)
    await throughRouteWaits(standIn, 1, () => expect(notices()).toEqual([]))
    await turnsUntil("the notice", () => notices().length > 0)
    await noMore()

    const outcome = modelPicked("anthropic/opus")
    expect(bodies(standIn)).toEqual(Array(4).fill(outcome))
    expect(notices()).toHaveLength(1)
    const [notice] = notices()
    expect(notice?.text).toContain(COMMAND)
    expect(notice?.text).toContain(outcome)
    expect(notice?.text).toEndWith(`: ${cardCommand(COMMAND_POST, SESSION)}`)
  })

  for (const [ending, end] of ENDINGS) {
    test(`a session that ${ending} before the last try is told nothing`, async () => {
      const standIn = directReplyStandIn(() => "older build")
      const session = await startOnFakeClock(machineWithoutRecords(), standIn)

      session.relay(SIDE_QUESTION)
      await turnsUntil("the first try", () => standIn.tries.length === 1)
      end(session)
      await throughRouteWaits(standIn, 1)
      await throughRouteWaits(standIn, 5)
      await noMore()

      expect(session.notices()).toEqual([])
    })
  }

  for (const linked of [true, false]) {
    test(`an idle pane with ${linked ? "a" : "no"} link to the mod gets the notice as a queued card, once`, async () => {
      const standIn = directReplyStandIn(() => "older build")
      const { heldRows, notices, relay } = await startOnFakeClock(
        machineWithoutRecords(),
        standIn,
        {
          inPane: true,
          linked,
        },
      )

      relay(SIDE_QUESTION)
      await throughRouteWaits(standIn, 1, () => expect(notices()).toEqual([]))
      await turnsUntil("the notice", () => notices().length + heldRows.length > 0)
      await noMore()

      expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("did not store") }])
      expect(heldRows).toEqual([])
    })
  }

  test("a pane gets the notice of an answer lost during a turn once, when the bridge hands it over after the turn", async () => {
    const standIn = directReplyStandIn(() => "older build")
    const running = gate()
    const { heldRows, notices, relay } = await startOnFakeClock(machineWithoutRecords(), standIn, {
      inPane: true,
      turnEnd: running.promise,
    })

    relay(SIDE_QUESTION)
    await throughRouteWaits(standIn, 1)
    await throughRouteWaits(standIn, 5)
    await noMore()
    expect({ notices: notices(), heldRows }).toEqual({ notices: [], heldRows: [] })

    running.resolve()
    await turnsUntil("the notice", () => notices().length > 0)
    await noMore()
    expect(notices()).toEqual([{ as: "card", text: expect.stringContaining("did not store") }])
    expect(heldRows).toEqual([])
  })

  test("a lost word that a command still runs brings no notice, and its lost outcome brings one", async () => {
    const body = "/compact keep the plan"
    const outcome = "Done: 42 entries."
    const running = gate("")
    const standIn = directReplyStandIn(() => "older build", body)
    const { notices, ran, relay } = await startOnFakeClock(machineWithoutRecords(), standIn, {
      runCommand: () => running.promise,
    })

    relay(post(body, "steer"))
    await turnsUntil("the command to run", () => ran() > 0)
    jest.advanceTimersByTime(COMMAND_WAITING_MS)
    await throughRouteWaits(standIn, 1)
    await noMore()
    expect(notices()).toEqual([])

    running.resolve(outcome)
    await throughRouteWaits(standIn, 5)
    await turnsUntil("the notice", () => notices().length > 0)
    expect(notices()).toEqual([
      { as: "row", text: expect.stringContaining(`The outcome was:\n\`\`\`\n${outcome}\n`) },
    ])
  })
})

const LANDED = new DispatchWriteLandedError(
  IDEMPOTENCY_KEY_COMMITTED,
  409,
  "POST",
  "/direct-replies",
)

for (const { what, raw, error, settlement, notice } of [
  {
    what: "landed is told",
    raw: COMMAND_POST,
    error: LANDED,
    settlement: "done" as const,
    notice: "may have stored the outcome of this command",
  },
  {
    what: "landed in a direct message is told",
    raw: personSendFrame({
      session: SESSION,
      eventId: "evt-lost",
      messageId: DIRECT_POST,
      body: COMMAND,
    }),
    error: LANDED,
    settlement: "done" as const,
    notice: "may have stored the outcome of this command",
  },
  {
    what: "was not stored is not told, since its frame comes again",
    raw: COMMAND_POST,
    error: new DispatchNoRouteError(),
    settlement: "nak" as const,
    notice: undefined,
  },
]) {
  test(`the refusal of a returned command that ${what}`, async () => {
    const file = userTurnStateFile(scratchState(), SESSION)
    const state = userTurnState(file, await readUserTurnState(file))
    await state.queueCommand(handledAttemptKey(DIRECT_POST, 1))
    const told: unknown[] = []
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(SESSION, "/tmp"),
      notifier: new FakeNotifier(),
      reply: () => Promise.reject(error),
      routing: () => ({
        router: {
          prepare: async () => undefined,
          observe: () => undefined,
          answersPosted: async () => undefined,
          idle: async () => undefined,
        },
        state,
      }),
      tell: (words, session) => told.push({ notice: words, session }),
      stderr: () => undefined,
    })

    const taken = await delivery.enqueue(
      { subject: legacyAgentSubject(SESSION), raw },
      { isOpen: () => true, started: () => undefined, replyOnClose: () => undefined },
    )

    if (typeof taken !== "object" || !("settlement" in taken))
      throw new Error(`the command ended as ${String(taken)}`)
    expect({ settlement: await taken.settlement, told }).toEqual({
      settlement,
      told:
        notice === undefined ? [] : [{ notice: expect.stringContaining(notice), session: SESSION }],
    })
  })
}
