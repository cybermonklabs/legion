import { expect, test } from "bun:test"
import { appendFile, readFile, rm } from "node:fs/promises"
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
  agentStreamFramesSubject,
  legacyAgentSubject,
  uncapturedTopicWarning,
} from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { CaseService } from "@legion/envoy-client/test/role-service"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { CLAUDE_STOP_NOT_KNOWN, STOP_NOT_SAVED } from "@legion/pi-shared/stop-told"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { until } from "@legion/test-fixtures/wait"
import { claudeHostRecordsFile } from "../src/claude-session"
import { controlSubscription } from "../src/control-subscription"
import { noInterest, recordingClient, settled } from "./channel-session-harness"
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
import type { RoleDesk } from "./stand-in-library"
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

const TEAM_TOPIC = "notifications.team.platform.all"
const OTHER_INBOX = legacyAgentSubject("ses_other")

function serviceDesk(): RoleDesk {
  const clock = new Timeline(Date.now(), 12)
  return { clock, service: new CaseService(clock) }
}

async function appendRow(
  machine: Machine,
  row: Readonly<Record<string, unknown>> & { readonly type: string },
): Promise<void> {
  const message = { role: row.type, content: "a row of the conversation" }
  const line = JSON.stringify({ ...row, sessionId: SESSION, message })
  await appendFile(machine.transcript(SESSION), `${line}\n`)
}

async function unlistedMachine(): Promise<Machine> {
  const machine = await new Machine().create()
  await appendRow(machine, { type: "user", uuid: "earlier", parentUuid: null })
  return machine
}

async function startUnlisted(
  options: { readonly client?: ReturnType<typeof recordingClient> } = {},
): Promise<NativeRun> {
  const native = await startNative({ ...options, machine: await unlistedMachine() })
  expect(await native.envoy.library.options.host.wholeList()).toBe("not-known")
  return native
}

const wishesOf = ({ options, changes }: StandInEnvoy["library"]) => [
  ...options.start.changes,
  ...changes,
]

async function servesOnRelay(
  { envoy, machine }: NativeRun,
  card: { readonly name: string; readonly seq: number },
): Promise<void> {
  await until("the relay to open", () =>
    envoy.relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
  envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: card.seq,
    raw: agentMail(card.name),
    reply: "_INBOX.1",
  })
  expect(await envoy.relay.settled("_INBOX.1")).toBe("done")
  expect(await machine.shown(wordsOf(card.name))).toBe(1)
}

test("a card of the native path shows once, and its repeat shows nothing", async () => {
  const { envoy, machine } = await startNative()
  const raw = agentMail("card-1")
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
  expect(await envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
})

test("a person's message runs as their turn, is accepted once, and does not run again after a kill", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown()).toBe(1)
  expect(machine.dispatch.accepts).toEqual([`${MESSAGE}#1`])
  await process.kill()

  machine.dispatch = new RecordedDispatch(machine.dispatch)
  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown()).toBe(1)
})

test.each([
  { what: "a side question", mail: { mode: "btw" }, answer: sideAnswer(WORDS), runs: 0 },
  { what: "a command", mail: { body: "/cost" }, answer: "it ran", runs: 1 },
] as const)("$what is answered once, also when Envoy repeats it", async (row) => {
  const { envoy, machine, process } = await startNative()
  const raw = personMail(row.mail)
  machine.dispatch.stores(raw)
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(process.ran).toHaveLength(row.runs)
  expect(machine.dispatch.replies.map(({ body }) => body["body"])).toEqual([
    expect.stringContaining(row.answer),
  ])
})

test("a Stop takes back a message that Claude Code has not written, and names it to the person", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  process.harness("has not written it")
  const word = envoy.library.give("m-1", raw)
  await until("Claude Code to hold the message", process.holds)
  expect(await process.stop()).toEqual([MESSAGE])
  expect(await word).toBe("handled")
  expect(await machine.shown()).toBe(0)
  expect(await machine.outcome()).toBe("withdrawn")
  expect(await envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown()).toBe(0)
})

test("a session without a path keeps a follow, and the native path gets it once it opens", async () => {
  const envoy = new StandInEnvoy()
  envoy.modes = { kind: "pending" }
  const started = await startSession({ envoy })
  const { process } = started
  const { added, registrationError } = await process.session.follow([ISSUE_MESSAGE_TOPIC])
  expect(added).toEqual([ISSUE_MESSAGE_TOPIC])
  expect(registrationError).toBeDefined()
  expect(envoy.libraries).toHaveLength(0)

  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  process.session.capabilitiesChanged()
  await until("the native path to open", () => envoy.libraries.length > 0)
  const { changes, options } = envoy.library
  await until("Envoy to be asked for the topic", () =>
    [...options.start.changes, ...changes].some(
      ({ topic, kind }) => topic === ISSUE_MESSAGE_TOPIC && kind === "follow",
    ),
  )
  expect(await tool(started, "envoy_list", {})).toMatchObject({
    topics: expect.arrayContaining([ISSUE_MESSAGE_TOPIC]),
  })
})

test.each([
  { how: "in one program", isStopped: false },
  { how: "with a stop at both moves", isStopped: true },
])("one list of topics goes from the native path to the relay and back, $how", async (row) => {
  const machine = await new Machine().create()
  const registered: (readonly string[])[] = []
  const client = recordingClient([], {
    async subscribe({ sessionID, topics }) {
      registered.push(topics)
      return { ...noInterest(sessionID), topics: [...topics] }
    },
  })
  const move = async (from: NativeRun, path: "native" | "legacy"): Promise<NativeRun> => {
    if (row.isStopped) {
      await from.process.kill()
      return await startSession({ envoy: new StandInEnvoy(path), machine, client })
    }
    await (path === "native" ? from.envoy.moveToNative() : from.envoy.moveToRelay())
    return from
  }
  const native = await startNative({ machine, client })
  await tool(native, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] }, client)
  expect(native.envoy.library.changes.map(({ topic, kind }) => [topic, kind])).toEqual([
    [ISSUE_MESSAGE_TOPIC, "follow"],
  ])
  expect(registered).toEqual([])

  const onRelay = await move(native, "legacy")
  await until("the listener to hold the topic", () =>
    registered.some((topics) => topics.includes(ISSUE_MESSAGE_TOPIC)),
  )
  await servesOnRelay(onRelay, { name: "card-relay", seq: 1 })
  await tool(onRelay, "envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] }, client)
  await tool(onRelay, "envoy_subscribe", { topics: [TEAM_TOPIC] }, client)

  const before = onRelay.envoy.libraries.length
  const back = await move(onRelay, "native")
  await until(
    "the native path to open again",
    () => back.envoy.libraries.length > (back === onRelay ? before : 0),
  )
  const { options } = back.envoy.library
  expect(options.start.changes).toEqual([])
  expect(await options.host.wholeList()).toMatchObject([{ topic: TEAM_TOPIC, kind: "follow" }])
  expect(await tool(back, "envoy_list", {}, client)).toMatchObject({
    topics: expect.not.arrayContaining([ISSUE_MESSAGE_TOPIC]),
  })
  expect(await back.envoy.library.give("m-1", agentMail("card-relay"))).toBe("handled-before")
  expect(await machine.shown(wordsOf("card-relay"))).toBe(1)
})

test.each([
  { how: "in one program", isStopped: false },
  { how: "with a stop", isStopped: true },
])("a follow made before the list came goes to the relay, a taken back one not, $how", async (row) => {
  const registered: (readonly string[])[] = []
  let listed = [TEAM_TOPIC]
  const client = recordingClient([], {
    async subscribe({ sessionID, topics }) {
      registered.push(topics)
      return { ...noInterest(sessionID), topics: [...topics] }
    },
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: listed }),
  })
  const native = await startUnlisted({ client })
  const { machine } = native
  const startOnRelay = () => startSession({ envoy: new StandInEnvoy("legacy"), machine, client })
  const registersSince = (earlier: number) => () =>
    registered.slice(earlier).some((topics) => topics.includes(ISSUE_MESSAGE_TOPIC))
  await tool(native, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC, TEAM_TOPIC] }, client)
  await tool(native, "envoy_unsubscribe", { topics: [TEAM_TOPIC] }, client)
  if (row.isStopped) await native.process.kill()
  else await native.envoy.moveToRelay()
  const onRelay = row.isStopped ? await startOnRelay() : native
  await until("the listener to hold the topic", registersSince(0))
  await servesOnRelay(onRelay, { name: "card-relay", seq: 1 })

  await onRelay.process.kill()
  listed = []
  const earlier = registered.length
  await startOnRelay()
  await until("a listener that lost the list to hold the topic again", registersSince(earlier))
  expect(registered.flat()).not.toContain(TEAM_TOPIC)
})

test.each([
  { when: "in one program", isRestarted: false },
  { when: "after a restart", isRestarted: true },
])("Envoy hears of a follow that was taken back before the list came, $when", async (row) => {
  const first = await startUnlisted()
  await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  const [asked] = first.envoy.library.changes
  if (row.isRestarted) await first.process.kill()
  const run = row.isRestarted ? await startNative({ machine: first.machine }) : first
  expect(await tool(run, "envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] })).toMatchObject({
    removed: [ISSUE_MESSAGE_TOPIC],
  })
  expect(wishesOf(run.envoy.library)).toMatchObject([
    { id: asked?.id, topic: ISSUE_MESSAGE_TOPIC, kind: "follow" },
    { topic: ISSUE_MESSAGE_TOPIC, kind: "unfollow" },
  ])
})

test("a follow keeps its id when the session registers again before its list comes", async () => {
  const run = await startUnlisted()
  await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  const [asked] = run.envoy.library.changes
  await tool(run, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  expect(wishesOf(run.envoy.library)).toMatchObject([
    { id: asked?.id, topic: ISSUE_MESSAGE_TOPIC },
    { topic: TEAM_TOPIC },
  ])
})

test.each([
  { what: "that no stream carries", topic: TEAM_TOPIC, isEarly: false, isRegistered: true },
  { what: "of another inbox", topic: OTHER_INBOX, isEarly: true, isRegistered: false },
])("a follow without a list, of a topic $what, is told once on the relay", async (row) => {
  const registered: (readonly string[])[] = []
  const client = recordingClient([], {
    async subscribe({ sessionID, topics }) {
      registered.push(topics)
      const warnings = topics
        .filter((topic) => topic === TEAM_TOPIC)
        .map((topic) => uncapturedTopicWarning(topic, sessionID))
      return { ...noInterest(sessionID), topics: [...topics], warnings }
    },
  })
  const machine = await unlistedMachine()
  const envoy = new StandInEnvoy()
  envoy.modes = { kind: "pending" }
  const native = await startSession({ envoy, machine, client })
  if (row.isEarly) await native.process.session.follow([row.topic])
  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  native.process.session.capabilitiesChanged()
  await until("the native path to open", () => envoy.libraries.length > 0)
  if (!row.isEarly) await tool(native, "envoy_subscribe", { topics: [row.topic] }, client)
  await until("Envoy to be asked for the topic", () =>
    wishesOf(envoy.library).some(({ topic }) => topic === row.topic),
  )
  expect(await envoy.library.options.host.wholeList()).toBe("not-known")
  await native.process.kill()

  const onRelay = await startSession({ envoy: new StandInEnvoy("legacy"), machine, client })
  await until("the agent to be told", async () => (await machine.shown(row.topic)) > 0)
  await servesOnRelay(onRelay, { name: "card-1", seq: 1 })
  await onRelay.process.kill()
  const before = registered.length
  const again = await startSession({ envoy: new StandInEnvoy("legacy"), machine, client })
  await until("the session to register again", () => registered.length > before)
  await servesOnRelay(again, { name: "card-2", seq: 2 })
  expect(await machine.shown(row.topic)).toBe(1)
  expect(registered.flat().includes(row.topic)).toBe(row.isRegistered)
})

test("the live view's orders come over the native path, and a stop is carried out without a reply", async () => {
  const { envoy } = await startNative()
  const warnings: string[] = []
  const stops: string[] = []
  const control = controlSubscription({
    connection: envoy.stream,
    session: () => SESSION,
    warn: (text) => warnings.push(text),
    answer: ({ type }) => JSON.stringify({ answers: type }),
    async interrupt({ turnId }) {
      stops.push(turnId)
      return { v: AGENT_STREAM_PROTOCOL, outcome: "stopped", withdrawn: [] }
    },
  })
  control.start()
  const answers: string[] = []
  envoy.order(JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" }), answers)
  await until("the order to be answered", () => answers.length > 0)
  expect(answers).toEqual([JSON.stringify({ answers: "replay" })])
  envoy.order(JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "interrupt", turnId: "turn-1" }))
  await until("the stop to be carried out", () => stops.length > 0)
  expect(stops).toEqual(["turn-1"])
  control.publish(agentStreamFramesSubject(SESSION), "frame")
  expect(envoy.library.frames).toContain("frame")
  expect(warnings).toEqual([])
  control.stop()
})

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
  await until("the old session to end", () => old.hasEnded)
  expect(envoy.requests.at(-1)?.replaces).toEqual([SESSION])
  await until("the new session to hold the role", () => process.session.role() === "held")
  expect(await envoy.library.give("m-9", agentMail("card-new", { topic: legacyAgentSubject(ELSEWHERE) }))).toBe("handled")
  expect(await machine.shown(wordsOf("card-new"), ELSEWHERE)).toBe(1)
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

test("a message that the relay has open when the path moves goes back, and runs on the native path", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  machine.dispatch.refusesTakes = { status: 503, code: "UNAVAILABLE" }
  const { envoy } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await until("the relay to open", () =>
    envoy.relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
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

test("the cards that the relay saved as a debt show first at a start on the native path", async () => {
  const machine = await new Machine().create()
  const cards = Array.from({ length: 10 }, (_, index) => `card-${index}`)
  const { envoy, process } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await until("the relay to open", () =>
    envoy.relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
  process.harness("has not written it")
  for (const [index, card] of cards.entries()) {
    envoy.relay.emitRelay(SESSION, {
      subject: legacyAgentSubject(SESSION),
      seq: index + 1,
      raw: agentMail(card),
      reply: `_INBOX.${card}`,
    })
  }
  const owed = cards.slice(0, 2)
  for (const card of owed) expect(await envoy.relay.settled(`_INBOX.${card}`)).toBe("done")
  await process.kill()

  const next = await startNative({ machine })
  const shown = (): Promise<number[]> =>
    Promise.all(owed.map((card) => machine.shown(wordsOf(card))))
  await until("the saved cards to show", async () => (await shown()).every((count) => count > 0))
  expect(await next.envoy.library.give("m-1", agentMail("card-0"))).toBe("handled-before")
  expect(await shown()).toEqual([1, 1])
})

test("two events that come together are two cards, and Envoy hears of each", async () => {
  const { envoy, machine } = await startNative()
  const event = (name: string): string =>
    agentMail(name, { source: "envoy", source_session: undefined, topic: TEAM_TOPIC })
  const ciWithoutText = {
    reason: "too_large",
    kind: "check_run",
    action: "completed",
    id: 4711,
    repository: "acme/widgets",
    commit: "abc1234",
  } as const
  const words = [
    envoy.library.give("m-1", event("the-build")),
    envoy.library.give("m-2", event("the-reference"), { ciWithoutText }),
  ]
  expect(await Promise.all(words)).toEqual(["handled", "handled"])
  expect(await machine.shown(wordsOf("the-build"))).toBe(1)
  expect(await machine.shown(wordsOf("the-reference"))).toBe(0)
  expect(await machine.shown("acme/widgets at commit abc1234")).toBe(1)
})

test.each([
  { state: "that a request carried counts as handled", isAnswered: true, word: "handled-before" },
  { state: "that no request carried shows again", isAnswered: false, word: "handled" },
])("after the record is lost, a card $state", async ({ isAnswered, word }) => {
  const { envoy, machine, process } = await startNative()
  const raw = agentMail("card-1")
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  await process.kill()
  await rm(claudeHostRecordsFile(machine.configDir, SESSION))
  const rows = (await readFile(machine.transcript(SESSION), "utf8")).trimEnd().split("\n")
  const { uuid: card } = JSON.parse(rows.at(-1) ?? "") as { readonly uuid: string }
  if (isAnswered) await appendRow(machine, { type: "assistant", uuid: "answer", parentUuid: card })
  await appendRow(machine, { type: "user", uuid: "another-branch", parentUuid: null })

  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-1", raw)).toBe(word)
  expect(await machine.shown(wordsOf("card-1"))).toBe(isAnswered ? 1 : 2)
})

test("a repeat in a mode that this session does not take is refused and not shown", async () => {
  const envoy = new StandInEnvoy()
  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  const { machine } = await startNative({ envoy })
  const raw = personMail({ mode: "btw" })
  machine.dispatch.stores(raw)
  expect(await envoy.library.give("m-1", raw, { handledElsewhere: "maybe" })).toBe("never")
  expect(await machine.shown()).toBe(0)
  expect(machine.dispatch.accepts).toEqual([])
})

test.each([
  { when: "at once", isSilent: false },
  { when: "at the next start where Dispatch gave no answer", isSilent: true },
])("a person hears of a Stop whose end is not known, $when, and the message stays away", async (row) => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  process.harness("took it and lost its row")
  const word = envoy.library.give("m-1", raw)
  await until("Claude Code to hold the message", process.holds)
  if (row.isSilent) {
    machine.dispatch.silent = true
    machine.dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" }
  }
  expect(await process.stop()).toEqual([])
  expect(await word).toBe("handled")
  expect(await machine.outcome()).toBe("stop-not-known")
  const told = [{ body: expect.objectContaining({ attempt: 1, error: CLAUDE_STOP_NOT_KNOWN }) }]
  if (!row.isSilent) {
    await until("the person to be told", () => machine.dispatch.replies.length > 0)
    expect(machine.dispatch.replies).toMatchObject(told)
  }
  await process.kill()

  machine.dispatch = new RecordedDispatch(machine.dispatch)
  const next = await startNative({ machine })
  if (row.isSilent) {
    await until("the person to be told", () => machine.dispatch.replies.length > 0)
    expect(machine.dispatch.replies).toMatchObject(told)
  }
  expect(await next.envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown()).toBe(0)
  expect(machine.dispatch.replies).toHaveLength(row.isSilent ? 1 : 0)
})

test("a person hears at a later heartbeat of a withdrawal that is saved after the Stop's answer", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const desk = serviceDesk()
  const { clock } = desk
  const envoy = new StandInEnvoy("native", desk)
  const { process } = await startNative({ machine, envoy, heartbeatMs: 25 })
  process.harness("has not written it")
  const word = envoy.library.give("m-1", raw)
  await until("Claude Code to hold the message", process.holds)
  process.refuses("saves")
  let named: readonly string[] | undefined
  const stop = process.stop().then((ids) => {
    named = ids
  })
  await until("the Stop's answer", async () => {
    await clock.runUntil(clock.now() + 100)
    return named !== undefined
  })
  await stop
  expect(named).toEqual([])
  await clock.runUntil(clock.now() + AGENT_STREAM_INTERRUPT_ANSWER_MS)
  await settled()
  expect(machine.dispatch.replies).toEqual([])

  process.refuses("nothing")
  await until("the person to be told", async () => {
    await clock.runUntil(clock.now() + 1_000)
    return machine.dispatch.replies.length > 0
  })
  expect(await word).toBe("handled")
  expect(machine.dispatch.replies).toMatchObject([{ body: { attempt: 1, error: STOP_NOT_SAVED } }])
  expect(await machine.shown()).toBe(0)
})

test("a silence of the mail that a killed program told has its end once in the next one", async () => {
  const machine = await new Machine().create()
  const desk = serviceDesk()
  const { clock } = desk
  const start = () => startNative({ machine, envoy: new StandInEnvoy("native", desk) })
  const lines = async (): Promise<number> => (await machine.texts()).length
  const reaches = (what: string, count: number): Promise<unknown> =>
    until(what, async () => {
      await clock.runUntil(clock.now() + 5_000)
      return (await lines()) === count
    })

  const first = await start()
  first.envoy.library.options.host.tellSession({ kind: "mail-silent", since: clock.now() })
  await reaches("the agent to hear of the silence", 1)
  await first.process.kill()

  const second = await start()
  second.envoy.library.options.host.tellSession({ kind: "mail-answers" })
  await reaches("the agent to hear of its end", 2)
  await second.process.kill()

  const third = await start()
  third.envoy.library.options.host.tellSession({ kind: "mail-answers" })
  expect(await third.envoy.library.give("m-1", agentMail("card-1"))).toBe("handled")
  expect(await lines()).toBe(3)
})
