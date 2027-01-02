import { describe, expect, jest, test } from "bun:test"
import { appendFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import {
  cardCommand,
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
  longestWait,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { COMMAND_WAITING_MS, modelPicked } from "../src/user-turn-router"
import {
  ANSWER,
  claudeTranscript,
  type Host,
  SESSION,
  useAnsweringSessions,
} from "./answering-session"
import { storeCalls } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personPostFrame } from "./dispatch-frames"

const QUESTION = "What blocks the release?"
const COMMAND = "/model anthropic/opus"
const MINUTE = 60_000

const HOSTS = [
  { host: "Claude Code", as: "row" },
  { host: "Codex", as: "line" },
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
  {
    name: "a side question's answer",
    raw: SIDE_QUESTION,
    words: QUESTION,
    said: ANSWER,
    recorded: "answered-side-question",
  },
  {
    name: "a command's outcome",
    raw: COMMAND_POST,
    words: COMMAND,
    said: outcomeOf(host),
    recorded: "answered-command",
  },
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

const { machineOf, pass, passThrough, passUntil, passUntilRecorded, start } = useAnsweringSessions()

const bodies = ({ tries }: DirectReplyStandIn) => tries.map(({ body }) => body)

const firstTry = ({ tries }: DirectReplyStandIn) =>
  passUntil("the first try", () => tries.length > 0)

for (const { host, as } of HOSTS) {
  describe(`an answer to a person, in ${host} with its records`, () => {
    for (const { name, raw, words, said, recorded } of answersOf(host)) {
      test(`${name} that Dispatch refuses for good is told once as a ${as} and recorded as failed, and the same message given again does nothing`, async () => {
        const machine = await machineOf(host)
        const standIn = directReplyStandIn(() => "refused", COMMAND)
        const { give, notices } = await start(machine, standIn)

        give(raw)
        await passUntilRecorded(machine, ["failed"])
        const again = give(raw)
        await passUntil("the word on the message given again", again.isHandled)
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
        `${name} waits out an outage ($outage), and is stored once`,
        async ({ outage, told }) => {
          const machine = await machineOf(host)
          const standIn = directReplyStandIn(() => outage, COMMAND)
          const { give, notices } = await start(machine, standIn)

          give(raw)
          await firstTry(standIn)
          await pass(12 * MINUTE)
          expect(await machine.completions()).toEqual([])

          const before = standIn.tries.length
          standIn.answers = () => "stored"
          await passUntilRecorded(machine, [recorded])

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
          const machine = await machineOf(host)
          const standIn = directReplyStandIn(() => refusal, COMMAND)
          const { give, notices } = await start(machine, standIn)

          give(raw)
          await firstTry(standIn)
          await pass(9 * MINUTE)
          expect(notices()).toEqual([])
          await pass(16 * MINUTE)

          const before = standIn.tries.length
          standIn.answers = () => "stored"
          await passUntilRecorded(machine, [recorded])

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
        const machine = await machineOf(host)
        const standIn = directReplyStandIn(() => "unavailable", COMMAND)
        const responses = storeCalls()
        const { give, shown } = await start(machine, {
          ...standIn,
          fetchImpl: ((...args: Parameters<typeof fetch>) =>
            responses.during(standIn.fetchImpl(...args))) as typeof fetch,
        })
        const labels = ["one", "two", "three"]

        give(raw)
        await firstTry(standIn)
        for (let elapsed = 0; elapsed < 10 * MINUTE; elapsed += 1_000) {
          await turnsUntil("the test server to return the previous response", responses.areOver)
          await pass(1_000)
        }
        expect(longestWait(standIn)).toBeWithin(MINUTE, MINUTE + 2_000)
        const others = labels.map((label) => give(peer(label)))
        await passUntil("the word on the other mail", () => others.every((mail) => mail.isHandled()))

        expect(shown.map(({ text }) => text)).toEqual(
          labels.map((label) => expect.stringContaining(`message ${label}`)),
        )
        expect(await machine.completions()).toEqual(labels.map(() => "conversation"))
      })
    }

    test("an answer that a later try stores brings no notice", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "unavailable" : "stored"))
      const { give, notices } = await start(machine, standIn)

      give(SIDE_QUESTION)
      await passUntilRecorded(machine, ["answered-side-question"])

      expect(bodies(standIn)).toEqual([ANSWER, ANSWER])
      expect(notices()).toEqual([])
    })

    test("an answer that waits costs Dispatch no more than one request a minute", async () => {
      const standIn = directReplyStandIn(() => "unavailable")
      const { give } = await start(await machineOf(host), standIn)

      give(SIDE_QUESTION)
      await firstTry(standIn)
      await pass(4 * MINUTE)
      const before = standIn.tries.length
      await pass(10 * MINUTE)
      expect(standIn.tries.length - before).toBeWithin(1, 11)
    })

    test("an answer whose write landed is said to be stored perhaps, with the command that reads the conversation, and is recorded as answered", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "landed")
      const { give, notices } = await start(machine, standIn)

      give(SIDE_QUESTION)
      await passUntilRecorded(machine, ["answered-side-question"])
      await pass(2 * MINUTE)

      expect(standIn.tries).toHaveLength(1)
      const [notice, ...others] = notices()
      expect(others).toEqual([])
      expect(notice?.text).not.toContain("did not store")
      expect(notice?.text).toContain("may have stored")
      expect(notice?.text).toContain(`dispatch read --comment ${DIRECT_POST}`)
      expect(notice?.text).toContain(ANSWER)
    })

    test("a session that shut down before Dispatch refuses its answer is told nothing, and records nothing", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable")
      const session = await start(machine, standIn)

      session.give(SIDE_QUESTION)
      await firstTry(standIn)
      void session.end()
      standIn.answers = () => "refused"
      await pass(2 * MINUTE)

      expect(session.notices()).toEqual([])
      expect(await machine.completions()).toEqual([])
    })

    test("a command whose session ended in an outage is answered by the next one with its saved outcome, and does not run again", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable", COMMAND)
      const ended = await start(machine, standIn)
      ended.give(COMMAND_POST)
      await firstTry(standIn)
      await pass(2 * MINUTE)
      await passThrough("the session's end", ended.end())
      standIn.answers = () => "stored"
      const tried = standIn.tries.length

      jest.useRealTimers()
      const next = await start(machine, standIn)
      await passUntilRecorded(machine, ["answered-command"])
      const again = next.give(COMMAND_POST)
      await passUntil("the word on the message given again", again.isHandled)

      expect(next.ran()).toBe(0)
      expect(standIn.tries).toHaveLength(tried + 1)
      expect(bodies(standIn).at(-1)).toBe(outcomeOf(host))
      expect([...ended.shown, ...next.shown]).toEqual([])
    })

    test("a side question whose session ended in an outage is answered by the next one with its saved answer, and is not asked again", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "unavailable")
      const ended = await start(machine, standIn)
      ended.give(SIDE_QUESTION)
      await firstTry(standIn)
      await pass(2 * MINUTE)
      await passThrough("the session's end", ended.end())
      standIn.answers = () => "stored"
      const tried = standIn.tries.length

      jest.useRealTimers()
      const next = await start(machine, standIn)
      await passUntilRecorded(machine, ["answered-side-question"])
      const again = next.give(SIDE_QUESTION)
      await passUntil("the word on the message given again", again.isHandled)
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
      machine.refusesCompletion = () => toldAtRecord.push(killed.notices().length)
      killed.give(COMMAND_POST)
      await passUntil("the record's first try", () => toldAtRecord.length > 0)
      await passThrough("the process's end", killed.end())
      expect(toldAtRecord[0]).toBe(1)
      expect(await machine.completions()).toEqual([])
      const tried = standIn.tries.length

      machine.refusesCompletion = undefined
      standIn.answers = () => "stored"
      jest.useRealTimers()
      await start(machine, standIn)
      await passUntilRecorded(machine, ["answered-command"])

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
        const row = Promise.withResolvers<void>()
        machine.rowsWait = row.promise
        const { give, notices } = await start(
          machine,
          directReplyStandIn(() => answer),
        )

        give(SIDE_QUESTION)
        await passUntil("the notice", () => notices().length > 0)
        await pass(5_000)
        expect(await machine.completions()).toEqual([])

        row.resolve()
        await passUntilRecorded(machine, [recorded])
        expect(notices()).toHaveLength(1)
      },
    )

    test("a notice whose row a kill stopped is told by the next session", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "refused", COMMAND)
      machine.rowsWait = Promise.withResolvers<void>().promise
      const killed = await start(machine, standIn)
      killed.give(COMMAND_POST)
      await passUntil("the notice", () => killed.notices().length > 0)
      await pass(MINUTE)
      await passThrough("the process's end", killed.end())

      machine.rowsWait = undefined
      jest.useRealTimers()
      const next = await start(machine, standIn)
      await passUntilRecorded(machine, ["failed"])

      expect(next.notices()).toHaveLength(1)
    })

    test("a notice whose row stands is not shown again after a kill before its record", async () => {
      const machine = await machineOf(host)
      const standIn = directReplyStandIn(() => "refused", COMMAND)
      let refusals = 0
      machine.refusesCompletion = () => {
        refusals += 1
      }
      const killed = await start(machine, standIn)
      killed.give(COMMAND_POST)
      await passUntil("the record's first try", () => refusals > 0)
      await passThrough("the process's end", killed.end())
      expect(killed.notices()).toHaveLength(1)
      const tried = standIn.tries.length

      machine.refusesCompletion = undefined
      jest.useRealTimers()
      const next = await start(machine, standIn)
      await passUntilRecorded(machine, ["failed"])

      expect(standIn.tries.length).toBeGreaterThan(tried)
      expect(next.notices()).toEqual([])
    })
  })
}

test.each([
  { what: "side question", raw: SIDE_QUESTION },
  { what: "command", raw: COMMAND_POST },
])(
  "a kill while Claude Code holds the notice of a refused answer back runs its $what no second time, and the next session waits for the held line and shows it no second time",
  async ({ raw }) => {
    const machine = await machineOf("Claude Code")
    const standIn = directReplyStandIn(() => "refused", COMMAND)
    machine.rowsWait = Promise.withResolvers<void>().promise
    const killed = await start(machine, standIn)
    killed.give(raw)
    await passUntil("the notice", () => killed.notices().length > 0)
    const [notice] = killed.notices()
    if (notice === undefined) throw new Error("the session shows no notice")
    const held = storedRow("2.1.358", "held", {
      sessionId: SESSION,
      uuid: crypto.randomUUID(),
      text: notice.text,
    })
    await appendFile(claudeTranscript(machine.directory), `${JSON.stringify(held)}\n`)
    await pass(6 * MINUTE)
    expect(killed.asked() + killed.ran()).toBe(1)
    expect(killed.notices()).toHaveLength(1)
    expect(await machine.completions()).toEqual([])
    await passThrough("the process's end", killed.end())

    machine.rowsWait = undefined
    jest.useRealTimers()
    const next = await start(machine, standIn)
    const again = next.give(raw)
    await passUntil("the word on the message given again", again.isHandled)
    await pass(5_000)
    expect(await machine.completions()).toEqual([])
    await machine.write(notice)
    await passUntilRecorded(machine, ["failed"])
    expect(next.asked() + next.ran()).toBe(0)
    expect(next.notices()).toEqual([])
  },
)

test("a refused word that a command still runs brings no notice, and its refused outcome brings one", async () => {
  const body = "/compact keep the plan"
  const outcome = "Done: 42 entries."
  const running = Promise.withResolvers<string>()
  const standIn = directReplyStandIn(() => "refused", body)
  const { give, notices, ran } = await start(await machineOf("Claude Code"), standIn, {
    runCommand: () => running.promise,
  })

  give(post(body, "steer"))
  await passUntil("the command to run", () => ran() > 0)
  await passUntil("the word that the command still runs", () => standIn.tries.length > 0)
  await pass(COMMAND_WAITING_MS)
  expect(standIn.tries).toHaveLength(1)
  expect(notices()).toEqual([])

  running.resolve(outcome)
  await passUntil("the notice", () => notices().length > 0)
  expect(notices()).toEqual([
    { as: "row", text: expect.stringContaining(`The outcome was:\n\`\`\`\n${outcome}\n`) },
  ])
})
