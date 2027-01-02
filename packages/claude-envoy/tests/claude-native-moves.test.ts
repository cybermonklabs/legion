import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { UnsubscribeRequest } from "@legion/envoy-client/dispatch-http"
import { systemClock } from "@legion/envoy-client/native/clock"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { recordingClient, settled } from "./channel-session-harness"
import {
  answersOf,
  asksOf,
  CARD_PATHS,
  ended,
  ISSUE_TOPIC,
  OTHER_TEAM_TOPIC,
  QUESTION,
  relayOpens,
  REMOVAL,
  removalNotice,
  startUnlisted,
  TEAM_TOPIC,
  toldBy,
} from "./claude-native-rig"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import {
  agentMail,
  type NativeRun,
  startNative,
  startSession,
  tool,
  wordsOf,
} from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import {
  ELSEWHERE,
  Machine,
  MESSAGE,
  personMail,
  SESSION,
  sideAnswer,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))

const FULL_ISSUE_TOPIC = "notifications.dispatch.issue.CORE.CORE-1.>"
const LISTED_AT = { logId: "log-a", listSeq: 1n, write: "write-a" }

function unsubscribeRequests({ dispatch }: Machine) {
  const open: UnsubscribeRequest[] = []
  const reports: string[] = []
  const answer = dispatch.answer.bind(dispatch)
  dispatch.answer = (url, init) => {
    const asked = /\/agents\/([^/]+)\/unsubscribe-requests(?:\/([^/]+)\/report)?$/.exec(
      url.pathname,
    )
    if (asked === null) return answer(url, init)
    const [, session, reported] = asked
    if (reported === undefined) {
      const items = session === SESSION ? [...open] : []
      return Response.json({ items, total: items.length, limit: 200, offset: 0 })
    }
    reports.push(reported)
    open.splice(0)
    const key = new Headers(init?.headers).get("Idempotency-Key") ?? ""
    return new Response(null, { status: 204, headers: { "Idempotency-Key": key } })
  }
  return { open, reports }
}

async function followingOnNative(
  machine: Machine,
  client?: ReturnType<typeof recordingClient>,
): Promise<NativeRun> {
  const run = await startNative({ machine, ...(client === undefined ? {} : { client }) })
  await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] }, client)
  const { library } = run.envoy
  expect(asksOf(run)).toEqual([`follow ${ISSUE_MESSAGE_TOPIC}`])
  const answered = library.changes.splice(0).map(({ id }) => id)
  const list = { topics: [ISSUE_MESSAGE_TOPIC], leavesOut: [], at: LISTED_AT }
  await library.save({ answered, list })
  return run
}

const issueTopicsOf = ({ process }: NativeRun): readonly string[] =>
  process.session.topics().filter((topic) => topic.includes("CORE-1"))

async function refusesWhatItWasAsked({ envoy: { library } }: NativeRun): Promise<void> {
  const asked = library.changes.splice(0)
  await library.save({
    answered: asked.map(({ id }) => id),
    refused: asked.map(({ topic }) => ({ topic, reason: "not_allowed" })),
  })
}

test("a /clear gives the held role and the place of the old session to the new one", async () => {
  const started = await startNative()
  const { envoy, machine, process } = started
  await tool(started, "envoy_role_set", { role: "releaser" })
  expect(envoy.library.taken).toEqual(["releaser"])
  const old = envoy.library

  await process.change(ELSEWHERE, "clear")
  await until("the new session's path to open", () => envoy.library !== old)
  await until("the role to be asked for", () => envoy.library.wanted.length > 0)
  expect(envoy.library.wanted[0]).toEqual({ role: "releaser", previous: SESSION })
  await until("the old session's way to close", () => old.isClosed)
  expect(old.hasEnded).toBe(true)
  expect(envoy.requests.at(-1)?.replaces).toEqual([SESSION])
  await until("the new session to hold the role", () => process.session.role() === "held")
  expect(
    await envoy.library.give(
      "m-9",
      agentMail("card-new", { topic: legacyAgentSubject(ELSEWHERE) }),
    ),
  ).toBe("handled")
  expect(await machine.shown(wordsOf("card-new"), ELSEWHERE)).toBe(1)
})

test("a /clear gives the new session what the old one left unhandled or unread, and nothing that it handled", async () => {
  const { envoy, machine, process } = await startNative()
  const old = envoy.library
  const handled = agentMail("card-handled")
  const again = { givenAgain: true, givenAt: Date.now() } as const
  expect(await old.give("m-1", handled)).toBe("handled")
  expect(await old.give("m-1", handled, again)).toBe("handled-before")
  expect(await machine.shown(wordsOf("card-handled"))).toBe(2)
  const open = agentMail("card-open")
  process.harness("left its row out")
  const word = old.give("m-2", open)
  await until("Claude Code to have the row", process.holds)
  await process.escapeAsAStepBegins()
  process.harness("refuses its row")
  process.startTurn()
  await process.endTurn()
  expect(await word).toBe("not-now")

  await process.change(ELSEWHERE, "clear")
  await until("the new session's path to open", () => envoy.library !== old)
  const { start } = envoy.library.options
  expect(start.replaced).toEqual([{ session: SESSION }])
  expect(await start.handledBefore).toEqual(["m-1", `m-1 ${again.givenAt}`])
  expect(old.endedFor).toBe("replaced")
  process.harness("writes its row")
  process.startTurn()
  const from = { from: SESSION }
  expect(await envoy.library.give("m-1", handled, { ...from, ...again })).toBe("handled-before")
  expect(await envoy.library.give("m-2", open, from)).toBe("handled")
  expect(await envoy.library.give("m-3", agentMail("card-unread"), from)).toBe("handled")
  const shown = ["card-handled", "card-open", "card-unread"].map((name) =>
    machine.shown(wordsOf(name), ELSEWHERE),
  )
  expect(await Promise.all(shown)).toEqual([0, 1, 1])
})

test("a person's unsubscribe on the native path takes the topic off Envoy's list, and Dispatch hears of it once Envoy has answered", async () => {
  const machine = await new Machine().create()
  const { reports } = unsubscribeRequests(machine)
  const calls: string[] = []
  const run = await followingOnNative(machine, recordingClient(calls))
  const { library } = run.envoy
  const notice = removalNotice()
  expect(await library.give("m-1", notice)).toBe("handled")
  expect(await machine.shown(renderInbound(notice, SESSION).content)).toBe(1)
  await until("Envoy to be asked", () => library.changes.length > 0)
  expect(await library.give("m-2", agentMail("card-later"))).toBe("handled")
  expect([asksOf(run), reports]).toEqual([[`unfollow ${ISSUE_MESSAGE_TOPIC}`], []])

  const answered = library.changes.map(({ id }) => id)
  const at = { ...LISTED_AT, listSeq: 2n }
  await library.save({ answered, list: { topics: [], leavesOut: [], at } })
  await until("the report", () => reports.length > 0)
  expect(reports).toEqual([REMOVAL])
  expect(calls.filter((call) => call.startsWith("unsubscribe"))).toEqual([])
})

test("a person's unsubscribe that Dispatch lists at a start is carried out on the native path", async () => {
  const machine = await new Machine().create()
  const { open } = unsubscribeRequests(machine)
  const before = await followingOnNative(machine)
  await before.process.kill()
  const requested_at = new Date().toISOString()
  open.push({ event_id: REMOVAL, topics: [ISSUE_MESSAGE_TOPIC], requested_at })
  const run = await startNative({ machine })
  await until("Envoy to be asked", () => run.envoy.library.changes.length > 0)
  expect(asksOf(run)).toEqual([`unfollow ${ISSUE_MESSAGE_TOPIC}`])
})

test("a person's unsubscribe that Envoy has not answered as the session moves to the relay ends at the listener", async () => {
  const machine = await new Machine().create()
  const { reports } = unsubscribeRequests(machine)
  const calls: string[] = []
  const run = await followingOnNative(machine, recordingClient(calls))
  expect(await run.envoy.library.give("m-1", removalNotice())).toBe("handled")
  await run.envoy.moveToRelay()
  await until("the report", () => reports.length > 0)
  expect(reports).toEqual([REMOVAL])
  const atListener = calls.filter((call) => call.startsWith(`unsubscribe ${SESSION} `))
  expect(atListener.join("\n")).toContain(ISSUE_MESSAGE_TOPIC)
})

test.each(CARD_PATHS)(
  "a person's unsubscribe from before a follow leaves the topic where Envoy has refused its other spelling since, on $path",
  async ({ path, give, shown }) => {
    const run = await startNative()
    await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(run)
    const answered = run.envoy.library.changes.splice(0).map(({ id }) => id)
    await run.envoy.library.save({ answered, list: { topics, leavesOut: [], at: LISTED_AT } })
    await tool(run, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
    expect(issueTopicsOf(run)).toHaveLength(2 * topics.length)
    await refusesWhatItWasAsked(run)
    await tool(run, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    expect(issueTopicsOf(run)).toEqual(topics)

    if (path === "the relay") {
      await run.envoy.moveToRelay()
      await relayOpens(run.envoy)
    }
    expect(await give(run, removalNotice([ISSUE_TOPIC], Date.now() - 60_000))()).toBe(shown)
    expect(issueTopicsOf(run)).toEqual(topics)
  },
)

test("a person's unsubscribe from before a follow on the relay leaves the topic where Envoy has refused its other spelling to another process since", async () => {
  const first = await startNative()
  const second = await startSession({ envoy: new StandInEnvoy("legacy"), machine: first.machine })
  await relayOpens(second.envoy)
  await tool(second, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
  const topics = issueTopicsOf(second)
  await tool(first, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
  await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  expect(issueTopicsOf(second)).toHaveLength(2 * topics.length)
  await refusesWhatItWasAsked(first)
  await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  expect(issueTopicsOf(second)).toEqual(topics)

  const reply = "_INBOX.removal"
  const raw = removalNotice([ISSUE_TOPIC], Date.now() - 60_000)
  second.envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    raw,
    reply,
  })
  expect(await second.envoy.relay.settled(reply)).toBe("done")
  expect(issueTopicsOf(second)).toEqual(topics)
})

test("a session that a resume leaves stays at Envoy, and the next one takes its role and replaces none", async () => {
  const run = await startNative()
  const { envoy, process } = run
  await tool(run, "envoy_role_set", { role: "releaser" })
  const old = envoy.library
  await process.change(ELSEWHERE, "resume")
  await until("the next session's path to open", () => envoy.library !== old)
  await until("the role to be asked for", () => envoy.library.wanted.length > 0)
  expect(envoy.library.wanted[0]).toEqual({ role: "releaser", previous: SESSION })
  expect(envoy.requests.at(-1)?.replaces).toBeUndefined()
  expect([old.isClosed, old.hasEnded]).toEqual([true, false])
})

describe("a person's unsubscribe that a session gets after a restart on the native path", () => {
  const MINUTE = 60_000
  const ROUTES = ["as a message", "in Dispatch's list"] as const
  beforeEach(() => {
    const clock = spyOn(systemClock, "now").mockImplementation(() => Date.now())
    onTestFinished(() => {
      clock.mockRestore()
      setSystemTime()
    })
  })

  const listed = async ({ library }: NativeRun["envoy"], topics: readonly string[]) => {
    const answered = library.changes.splice(0).map(({ id }) => id)
    await library.save({ answered, list: { topics, leavesOut: [], at: LISTED_AT } })
  }
  const restarted = async (
    first: NativeRun,
    route: (typeof ROUTES)[number],
    askedAt: number,
  ): Promise<NativeRun> => {
    const { machine } = first
    await first.process.kill()
    setSystemTime(new Date(Date.now() + 10 * MINUTE))
    const { open, reports } = unsubscribeRequests(machine)
    if (route === "in Dispatch's list") {
      const requested_at = new Date(askedAt).toISOString()
      open.push({ event_id: REMOVAL, topics: [ISSUE_TOPIC], requested_at })
    }
    const run = await startNative({ machine })
    const { library } = run.envoy
    if (route === "as a message") {
      const notice = removalNotice([ISSUE_TOPIC], askedAt)
      expect(await library.give("m-1", notice)).toBe("handled")
    } else {
      await until("the request to be settled", () => reports.length + library.changes.length > 0)
    }
    return run
  }

  test.each(ROUTES)("leaves what the agent followed after it, %s", async (route) => {
    const askedAt = Date.now() - MINUTE
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    await listed(first.envoy, topics)
    const run = await restarted(first, route, askedAt)
    expect(topics).toHaveLength(2)
    expect(issueTopicsOf(run)).toEqual(topics)
  })

  test.each(ROUTES)("ends what the agent had followed before it, %s", async (route) => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await listed(first.envoy, issueTopicsOf(first))
    expect(issueTopicsOf(await restarted(first, route, Date.now() + MINUTE))).toEqual([])
  })

  test.each([
    [ISSUE_TOPIC, FULL_ISSUE_TOPIC],
    [FULL_ISSUE_TOPIC, ISSUE_TOPIC],
  ])(
    "leaves %s where the agent followed %s after it, though Envoy refused that one",
    async (kept, refused) => {
      const first = await startNative()
      await tool(first, "envoy_subscribe", { topics: [kept] })
      const topics = issueTopicsOf(first)
      await listed(first.envoy, topics)
      const askedAt = Date.now() + MINUTE
      setSystemTime(new Date(Date.now() + 2 * MINUTE))
      await tool(first, "envoy_subscribe", { topics: [refused] })
      await refusesWhatItWasAsked(first)
      await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
      expect(issueTopicsOf(first)).toEqual(topics)
      expect(issueTopicsOf(await restarted(first, "as a message", askedAt))).toEqual(topics)
    },
  )

  test("leaves what the agent followed after it, where the same program went to another session and back", async () => {
    const run = await startNative()
    const { envoy, process } = run
    await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(run)
    await listed(envoy, topics)
    for (const session of [ELSEWHERE, SESSION]) {
      const { library } = envoy
      await process.change(session, "resume")
      await until("the session's path to open", () => envoy.library !== library)
    }
    const notice = removalNotice([ISSUE_TOPIC], Date.now() - MINUTE)
    expect(await envoy.library.give("m-1", notice)).toBe("handled")
    expect(issueTopicsOf(run)).toEqual(topics)
  })

  test("leaves what the agent followed after it, where Envoy had given no list before the restart", async () => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    expect(issueTopicsOf(await restarted(first, "as a message", Date.now() - MINUTE))).toEqual(
      topics,
    )
  })

  test.each([
    ["had given a list", startNative],
    ["had given no list", startUnlisted],
  ])(
    "ends what the agent followed while the clock ran ahead, where the person asks after the start and Envoy %s",
    async (_list, begin) => {
      const now = Date.now()
      setSystemTime(new Date(now + 60 * MINUTE))
      const first = await begin()
      await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      if (begin === startNative) await listed(first.envoy, issueTopicsOf(first))
      setSystemTime(new Date(now))
      await first.process.kill()
      const run = await startNative({ machine: first.machine })
      expect(issueTopicsOf(run)).toHaveLength(2)
      setSystemTime(new Date(now + 5 * MINUTE))
      const notice = removalNotice([ISSUE_TOPIC], Date.now())
      expect(await run.envoy.library.give("m-1", notice)).toBe("handled")
      expect(issueTopicsOf(run)).toEqual([])
    },
  )

  test("ends a topic that came with Envoy's list after it", async () => {
    const first = await startNative()
    await listed(first.envoy, [ISSUE_TOPIC.slice(0, -2), ISSUE_TOPIC])
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    expect(issueTopicsOf(first)).toHaveLength(2)
    expect(issueTopicsOf(await restarted(first, "as a message", Date.now() - MINUTE))).toEqual([])
  })
})

test("a message that the relay has open when the path moves goes back, and runs on the native path", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  machine.dispatch.refusesTakes = { status: 503, code: "UNAVAILABLE" }
  const { envoy } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await relayOpens(envoy)
  const { relay } = envoy
  const subject = legacyAgentSubject(SESSION)
  relay.emitRelay(SESSION, { subject, seq: 1, raw, reply: "_INBOX.1" })
  await until("Dispatch to be asked", () => machine.dispatch.accepts.length > 0)
  await envoy.moveToNative()
  expect(await relay.settled("_INBOX.1")).toBe("nak")

  machine.dispatch.refusesTakes = undefined
  await until("the native path to open", () => envoy.libraries.length > 0)
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown()).toBe(1)
  expect(machine.dispatch.replies).toEqual([])
})

test("a card that Claude Code is still writing when the path moves from the relay is written once", async () => {
  const machine = await new Machine().create()
  const { envoy, process } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await relayOpens(envoy)
  const raw = agentMail("card-1")
  const subject = legacyAgentSubject(SESSION)
  process.harness("answers its write late")
  envoy.relay.emitRelay(SESSION, { subject, seq: 1, raw, reply: "_INBOX.1" })
  await until("Claude Code to get it", process.holds)
  await envoy.moveToNative()
  await until("the native path to open", () => envoy.libraries.length > 0)

  const word = envoy.library.give("m-1", raw)
  await until("the native path to ask for its line too", () => process.writtenFor.length === 2)
  process.harness("writes its row")
  process.answersLate()
  expect(await word).toBe("handled")
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
})

test("a side question that waits on the relay when the path moves is refused to no person, and is answered on the native path", async () => {
  const machine = await new Machine().create()
  const [taken, question] = [personMail(), personMail({ id: QUESTION, mode: "btw" })]
  await machine.begun(taken)
  machine.dispatch.storesAccepted(taken)
  machine.dispatch.stores(question)
  const asking = Promise.withResolvers<void>()
  machine.dispatch.readsWaitFor = asking.promise
  const { envoy } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await relayOpens(envoy)
  const { relay } = envoy
  const subject = legacyAgentSubject(SESSION)
  relay.emitRelay(SESSION, { subject, seq: 1, raw: taken, reply: "_INBOX.1" })
  await until("Dispatch to be asked", () => machine.dispatch.reads.length > 0)
  relay.emitRelay(SESSION, { subject, seq: 2, raw: question, reply: "_INBOX.2" })
  await settled()
  await envoy.moveToNative()
  expect(await relay.settled("_INBOX.2")).toBe("nak")
  expect(machine.dispatch.replies).toEqual([])

  const sending = Promise.withResolvers<void>()
  machine.dispatch.repliesWaitFor = sending.promise
  asking.resolve()
  await until("the native path to open", () => envoy.libraries.length > 0)
  expect(await envoy.library.give("m-2", question)).toBe("handled")
  expect(answersOf(machine)).toEqual([])
  sending.resolve()
  await ended(machine, QUESTION)
  expect(answersOf(machine)).toEqual([expect.stringContaining(sideAnswer(WORDS))])
})

async function sendOnRelay(envoy: StandInEnvoy, seq: number, raw: string): Promise<void> {
  await relayOpens(envoy)
  const subject = legacyAgentSubject(SESSION)
  envoy.relay.emitRelay(SESSION, { subject, seq, raw, reply: `_INBOX.${seq}` })
}

async function begunOn(path: "legacy" | "native", mail: Parameters<typeof personMail>[0]) {
  const machine = await new Machine().create()
  const answering = Promise.withResolvers<void>()
  machine.answersWaitFor = answering.promise
  const run = await startSession({ envoy: new StandInEnvoy(path), machine })
  const { envoy } = run
  const raw = personMail(mail)
  machine.dispatch.stores(raw)
  if (path === "legacy") await sendOnRelay(envoy, 1, raw)
  else {
    await until("the native path to open", () => envoy.libraries.length > 0)
    void envoy.library.give("m-1", raw)
  }
  const begun = (): readonly string[] => [...machine.asked, ...run.process.ran]
  await until("the work to begin", () => begun().length > 0)
  machine.answersWaitFor = undefined
  return { ...run, answer: answering.resolve, begun, raw }
}

const BEGUN = [
  { what: "a side question", mail: { mode: "btw" }, begun: WORDS, answer: sideAnswer(WORDS) },
  { what: "a command", mail: { body: "/cost" }, begun: "cost", answer: "it ran" },
] as const

test.each([
  ...BEGUN.map((row) => ({ ...row, path: "legacy", from: "the relay" }) as const),
  ...BEGUN.map((row) => ({ ...row, path: "native", from: "the native path" }) as const),
])("$what that $from has begun when the path moves is answered once", async (row) => {
  const run = await begunOn(row.path, row.mail)
  const { envoy, machine, raw } = run
  let word: Promise<unknown>
  if (row.path === "legacy") {
    await envoy.moveToNative()
    await until("the native path to open", () => envoy.libraries.length > 0)
    word = envoy.library.give("m-1", raw)
    expect(await envoy.library.give("m-2", agentMail("card-behind"))).toBe("handled")
  } else {
    await envoy.moveToRelay()
    await sendOnRelay(envoy, 1, raw)
    await sendOnRelay(envoy, 2, agentMail("card-behind"))
    word = envoy.relay.settled("_INBOX.1")
    expect(await envoy.relay.settled("_INBOX.2")).toBe("done")
  }
  run.answer()
  expect(await word).toBe(row.path === "legacy" ? "handled" : "done")
  await ended(machine, MESSAGE)
  expect({
    begun: run.begun(),
    answers: answersOf(machine),
    shown: await machine.shown(row.begun),
  }).toEqual({ begun: [row.begun], answers: [expect.stringContaining(row.answer)], shown: 0 })
})

test("a side question whose hand-over is still being saved when the path moves is asked and answered once", async () => {
  const machine = await new Machine().create()
  const { envoy, process } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await relayOpens(envoy)
  const raw = personMail({ mode: "btw" })
  machine.dispatch.stores(raw)
  const save = process.holdHandOverSave()
  const { relay } = envoy
  relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    raw,
    reply: "_INBOX.1",
  })
  await save.reached
  await envoy.moveToNative()
  await until("the relay to close", () => relay.unsubscribed.includes(deliverSubject(SESSION)))
  expect(machine.asked).toEqual([])
  save.letIn()
  await until("the native path to open", () => envoy.libraries.length > 0)
  expect(await envoy.library.give("m-1", raw)).toMatch(/^handled/)
  await ended(machine, MESSAGE)
  expect({
    asked: machine.asked,
    answers: answersOf(machine),
    shown: await machine.shown(),
  }).toEqual({ asked: [WORDS], answers: [expect.stringContaining(sideAnswer(WORDS))], shown: 0 })
})

test("a side question that a killed program's relay had asked is one card on the native path, and is not asked again", async () => {
  const { machine, process, raw } = await begunOn("legacy", { mode: "btw" })
  await process.kill()

  machine.dispatch = new RecordedDispatch(machine.dispatch)
  const { envoy } = await startNative({ machine })
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect({
    asked: machine.asked,
    answers: answersOf(machine),
    shown: await machine.shown(),
  }).toEqual({ asked: [WORDS], answers: [], shown: 1 })
})

test("an answer that a killed program's relay had saved is sent by the native path, and nothing is asked again", async () => {
  const run = await begunOn("legacy", { mode: "btw" })
  const { machine, process } = run
  machine.dispatch.repliesWaitFor = new Promise(() => undefined)
  run.answer()
  await until("the answer to be saved", async () => (await machine.owed()).length > 0)
  await process.kill()
  expect(answersOf(machine)).toEqual([])

  machine.dispatch = new RecordedDispatch(machine.dispatch)
  const next = await startNative({ machine })
  expect(machine.asked).toEqual([WORDS])
  expect((await toldBy(next)).map(({ body }) => body["body"])).toEqual([
    expect.stringContaining(sideAnswer(WORDS)),
  ])
})

const WAITING_CARDS = Array.from({ length: 16 }, (_, index) => `card-${index + 10}`)

async function withOpenCards(count: number) {
  const machine = await new Machine().create()
  const run = await startNative({ machine })
  run.process.startTurn()
  run.process.harness("wrote it behind a busy reply")
  const answered: (readonly [string, unknown])[] = []
  for (const [index, card] of WAITING_CARDS.slice(0, count).entries()) {
    void run.envoy.library
      .give(`m-${index}`, agentMail(card))
      .then((word) => answered.push([card, word]))
    await until(`the line of ${card}`, async () => (await machine.shown(wordsOf(card))) === 1)
  }
  return { ...run, answered }
}

test("of sixteen cards that wait for a request, the native path answers the eight oldest once they are saved, so that a person's message finds room", async () => {
  const { answered, machine, process } = await withOpenCards(WAITING_CARDS.length)
  await until("eight answers", () => answered.length === 8)
  expect(answered).toEqual(WAITING_CARDS.slice(0, 8).map((card) => [card, "handled"]))
  expect(await machine.completions()).toEqual([])

  process.harness("writes its row")
  await until("every answer", () => answered.length === WAITING_CARDS.length)
  await until(
    "every record",
    async () => (await machine.completions()).length === WAITING_CARDS.length,
  )
  for (const card of WAITING_CARDS) expect(await machine.shown(wordsOf(card))).toBe(1)
})

test("after a move back to the relay, a copy that waits for the native path's end counts among the eight open cards", async () => {
  const { envoy, machine, process } = await withOpenCards(8)
  await envoy.moveToRelay()
  await relayOpens(envoy)
  const answers = WAITING_CARDS.map((card, index) => {
    const reply = `_INBOX.${card}`
    const subject = legacyAgentSubject(SESSION)
    envoy.relay.emitRelay(SESSION, { subject, seq: index + 1, raw: agentMail(card), reply })
    return envoy.relay.settled(reply)
  })
  expect(await Promise.all(answers.slice(0, 8))).toEqual(Array(8).fill("done"))

  process.harness("writes its row")
  expect(await Promise.all(answers)).toEqual(Array(16).fill("done"))
  for (const card of WAITING_CARDS) expect(await machine.shown(wordsOf(card))).toBe(1)
})

test("a saved card that another session handled shows on the relay after a restart, once, and says so", async () => {
  const machine = await new Machine().create()
  const killed = await startNative({ machine })
  killed.process.holdLine("quiet-")
  const given = Array.from({ length: 5 }, (_, index) => `quiet-${index}`).map((name) =>
    killed.envoy.library.give(name, agentMail(name), { mail: { handled_elsewhere: "yes" } }),
  )
  expect(await given[4]).toBe("handled")
  await killed.process.kill()
  expect(await machine.texts()).toEqual([])

  const { envoy, process } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  const line = process.holdLine("quiet-")
  await relayOpens(envoy)
  await line.reached
  const copy = { subject: legacyAgentSubject(SESSION), seq: 1, raw: agentMail("quiet-4") }
  envoy.relay.emitRelay(SESSION, { ...copy, reply: "_INBOX.copy" })
  line.letIn()
  expect(await envoy.relay.settled("_INBOX.copy")).toBe("done")
  expect(await machine.completions()).toHaveLength(1)
  expect(await machine.owed()).toEqual([])
  const texts = await machine.texts()
  expect(texts).toEqual([expect.stringContaining("Another session has handled this message")])
  expect(texts[0]).toContain(wordsOf("quiet-4"))
})
