import { expect, test } from "bun:test"
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamFramesSubject,
  legacyAgentSubject,
} from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { createEnvoyClient, type EnvoyClient } from "@legion/envoy-client/transport"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { until } from "@legion/test-fixtures/wait"
import { controlSubscription } from "../src/control-subscription"
import { executeEnvoyTool } from "../src/envoy-channel-server"
import { type FakeClient, noInterest, recordingClient } from "./channel-session-harness"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import {
  type ClaudeProcess,
  claudeProcess,
  ELSEWHERE,
  Machine,
  MESSAGE,
  personMail,
  SESSION,
  sideAnswer,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()

const agentMail = (name: string, session = SESSION): string =>
  JSON.stringify({
    source: "agent",
    source_session: "sender",
    event_id: name,
    topic: legacyAgentSubject(session),
    issued_at: Date.now(),
    payload_summary: `the words of ${name}`,
  })

interface Started {
  readonly envoy: StandInEnvoy
  readonly machine: Machine
  readonly process: ClaudeProcess
}

async function start(
  options: {
    readonly envoy?: StandInEnvoy
    readonly machine?: Machine
    readonly client?: Partial<FakeClient>
  } = {},
): Promise<Started> {
  const envoy = options.envoy ?? new StandInEnvoy()
  const machine = options.machine ?? (await new Machine().create())
  const process = await claudeProcess("a terminal", machine, {
    native: envoy.options,
    ...(options.client === undefined ? {} : { client: options.client }),
  })
  return { envoy, machine, process }
}

async function startNative(options: Parameters<typeof start>[0] = {}): Promise<Started> {
  const started = await start(options)
  await until("the native path to open", () => started.envoy.libraries.length > 0)
  return started
}

function tool({ process }: Started, client: FakeClient, name: string, input: object) {
  const unused = createEnvoyClient({ baseUrl: "http://127.0.0.1:9" })
  return executeEnvoyTool(
    {
      identity: process.identity,
      client: { ...unused, ...client } satisfies EnvoyClient,
      session: process.session,
      clientInstanceID: "process-1",
    },
    name,
    input,
  )
}

test("a card of the native path shows once, and its repeat shows nothing", async () => {
  const { envoy, machine } = await startNative()
  const raw = agentMail("card-1")
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown("the words of card-1")).toBe(1)
  expect(await envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown("the words of card-1")).toBe(1)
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
  const machine = await new Machine().create()
  const raw = personMail(row.mail)
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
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
  const started = await start({ envoy })
  const { process } = started
  const { added, registrationError } = await process.session.follow([ISSUE_MESSAGE_TOPIC])
  expect(added).toEqual([ISSUE_MESSAGE_TOPIC])
  expect(registrationError).toBeDefined()
  expect(envoy.libraries).toHaveLength(0)

  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  process.session.capabilitiesChanged()
  await until("the native path to open", () => envoy.libraries.length > 0)
  await until("Envoy to be asked for the topic", async () => {
    const list = await envoy.library.options.host.wholeList()
    return list !== "not-known" && list.some(({ topic }) => topic === ISSUE_MESSAGE_TOPIC)
  })
  expect(await tool(started, recordingClient([]), "envoy_list", {})).toMatchObject({
    topics: expect.arrayContaining([ISSUE_MESSAGE_TOPIC]),
  })
})

test("one list of topics goes from the native path to the relay and back", async () => {
  const registered: (readonly string[])[] = []
  const calls: string[] = []
  const client = recordingClient(calls, {
    async subscribe({ sessionID, topics }) {
      registered.push(topics)
      return { ...noInterest(sessionID), topics: [...topics] }
    },
  })
  const started = await startNative({ client })
  const { envoy, process } = started
  await tool(started, client, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  expect(envoy.library.changes.map(({ topic, kind }) => [topic, kind])).toEqual([
    [ISSUE_MESSAGE_TOPIC, "follow"],
  ])
  expect(registered).toEqual([])

  await envoy.moveToRelay()
  await until("the relay to open", () =>
    envoy.relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
  await until("the listener to hold the topic", () =>
    registered.some((topics) => topics.includes(ISSUE_MESSAGE_TOPIC)),
  )
  const raw = agentMail("card-relay")
  envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    raw,
    reply: "_INBOX.1",
  })
  expect(await envoy.relay.settled("_INBOX.1")).toBe("done")
  expect(await started.machine.shown("the words of card-relay")).toBe(1)
  await tool(started, client, "envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  expect(calls.filter((call) => call.startsWith("unsubscribe"))).not.toEqual([])

  const before = envoy.libraries.length
  await envoy.moveToNative()
  await until("the native path to open again", () => envoy.libraries.length > before)
  expect(envoy.relay.isClosed()).toBe(true)
  const list = await envoy.library.options.host.wholeList()
  expect(list).not.toBe("not-known")
  expect(Array.isArray(list) && list.some(({ topic }) => topic === ISSUE_MESSAGE_TOPIC)).toBe(false)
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
  await tool(started, recordingClient([]), "envoy_set_role", { role: "releaser" })
  expect(envoy.library.taken).toEqual(["releaser"])
  const old = envoy.library

  await process.clear(ELSEWHERE)
  await until("the new session's path to open", () => envoy.library !== old)
  await until("the role to be asked for", () => envoy.library.wanted.length > 0)
  expect(envoy.library.wanted[0]).toEqual({ role: "releaser", previous: SESSION })
  await until("the old session to end", () => old.hasEnded)
  expect(envoy.requests.at(-1)?.replaces).toEqual([SESSION])
  await until("the new session to hold the role", () => process.session.role() === "held")
  expect(await envoy.library.give("m-9", agentMail("card-new", ELSEWHERE))).toBe("handled")
  expect(await machine.shown("the words of card-new", ELSEWHERE)).toBe(1)
})
