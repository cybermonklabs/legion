import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test"
import { appendFile, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
  agentStreamFramesSubject,
  legacyAgentSubject,
  uncapturedTopicWarning,
} from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { UnsubscribeRequest } from "@legion/envoy-client/dispatch-http"
import { readEnvoyConfig } from "@legion/envoy-client/envoy-config"
import { envoySettings, type PathServers, pathServers } from "@legion/envoy-client/envoy-settings"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { HELD_REPORT_AFTER_MS, HELD_REPORT_GAP_MS } from "@legion/envoy-client/host/held-messages"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { type PlacedWork, place } from "@legion/envoy-client/host/placed"
import { type HostRecord, hostRecord } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import { systemClock } from "@legion/envoy-client/native/clock"
import { wssServers } from "@legion/envoy-client/test/path-token"
import { CaseService } from "@legion/envoy-client/test/role-service"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { CLAUDE_STOP_NOT_KNOWN, STOP_NOT_SAVED, STOP_WITHDREW } from "@legion/pi-shared/stop-told"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { MOD_TURN_PROMPT_CLAUDE_VERSION } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { claudeHostRecordsFile } from "../src/claude-session"
import { controlSubscription } from "../src/control-subscription"
import { ModRequestLateError } from "../src/mod-link"
import { nativeDial } from "../src/native-dial"
import { NO_CONNECTION } from "../src/native-stream"
import { sessionHandoffFile } from "../src/session-identity"
import { agentMailTo } from "./agent-mail"
import { noInterest, recordingClient, settled } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"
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
  type Harness,
  Machine,
  MESSAGE,
  PEOPLE,
  personMail,
  SESSION,
  sideAnswer,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))

const directories = temporaryDirectories("claude-native-mail-")

const TEAM_TOPIC = "notifications.team.platform.all"
const OTHER_TEAM_TOPIC = "notifications.team.release"
const ISSUE_TOPIC = "notifications.dispatch.issue.CORE-1.>"
const FULL_ISSUE_TOPIC = "notifications.dispatch.issue.CORE.CORE-1.>"
const OTHER_INBOX = legacyAgentSubject("ses_other")
const QUESTION = "99999999-9999-4999-8999-999999999999"
const KEPT = "77777777-7777-4777-8777-777777777777"
const GIVEN_BACK = "88888888-8888-4888-8888-888888888888"
const REMOVAL = "66666666-6666-4666-8666-666666666666"
const LATER_REMOVAL = "66666666-6666-4666-8666-666666666667"
const LISTED_AT = { logId: "log-a", listSeq: 1n, write: "write-a" }
const LATER_QUESTIONS = 10
const LATER_CARDS = 20
const TRIES_OF_A_HELD_LOCK = 20

type Replies = RecordedDispatch["replies"]

function serviceDesk(): RoleDesk {
  const clock = new Timeline(Date.now(), 12)
  return { clock, service: new CaseService(clock) }
}

async function relayOpens({ relays }: StandInEnvoy): Promise<void> {
  await until("the relay to open", () =>
    relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
}

async function ended(machine: Machine, message: string): Promise<void> {
  await until("the records to have the message's end", async () =>
    (await machine.completions()).some(({ identity }) => identity.person?.id === message),
  )
}

async function endsOf(machine: Machine): Promise<Readonly<Record<string, string>>> {
  const ends = (await machine.completions()).flatMap(({ identity: { person }, outcome }) =>
    person === undefined ? [] : [[person.id, outcome.kind] as const],
  )
  return Object.fromEntries(ends)
}

interface CardPath {
  readonly path: string
  readonly start: (
    machine: Machine,
    options?: Pick<
      NonNullable<Parameters<typeof startNative>[0]>,
      "claudeVersion" | "command" | "lateRowMs"
    >,
  ) => Promise<NativeRun>
  readonly give: (
    run: NativeRun,
    raw: string,
    time?: number,
    seq?: number,
  ) => () => Promise<unknown>
  readonly shown: string
  readonly givenBack: string
}

const CARD_PATHS: readonly CardPath[] = [
  {
    path: "the relay",
    async start(machine, options = {}) {
      const run = await startSession({ ...options, envoy: new StandInEnvoy("legacy"), machine })
      await relayOpens(run.envoy)
      return run
    },
    give({ envoy }, raw, time = 1, seq = 1) {
      const reply = `_INBOX.time-${time}`
      const subject = legacyAgentSubject(SESSION)
      envoy.relay.emitRelay(SESSION, { subject, seq, raw, reply, delivered: time })
      return () => envoy.relay.settled(reply)
    },
    shown: "done",
    givenBack: "nak",
  },
  {
    path: "the native path",
    start: (machine, options = {}) => startNative({ ...options, machine }),
    give({ envoy }, raw, _time = 1, seq = 1) {
      const word = envoy.library.give(`m-${seq}`, raw)
      return () => word
    },
    shown: "handled",
    givenBack: "not-now",
  },
]

const MAIL_ON_PATHS = CARD_PATHS.flatMap((on) =>
  [
    { what: "a card", mail: () => agentMail("card-1"), words: wordsOf("card-1") },
    { what: "a person's message", mail: () => personMail(), words: WORDS },
  ].map((mail) => ({ ...mail, on, path: on.path })),
)

async function showsOnceAsARepeat(machine: Machine, words: string): Promise<void> {
  const texts = (await machine.texts()).filter((text) => text.includes(words))
  expect(texts).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)])
}

const answersOf = ({ dispatch }: Machine): readonly unknown[] =>
  dispatch.replies.map(({ body }) => body["body"])

const asksOf = ({ envoy }: NativeRun): readonly string[] =>
  envoy.library.changes.map(({ kind, topic }) => `${kind} ${topic}`)

const isListedBy = async (run: NativeRun, topic: string): Promise<boolean> =>
  JSON.stringify(await tool(run, "envoy_list", {})).includes(`"${topic}"`)

const listWritten = (write: string, ...topics: readonly string[]) => ({
  list: { topics, leavesOut: [], at: { logId: "log-a", listSeq: 1n, write } },
})
const firstList = (...topics: readonly string[]) => listWritten("a", ...topics)

function signingIn(): { readonly envoy: StandInEnvoy; readonly signIn: () => Promise<void> } {
  const envoy = new StandInEnvoy()
  const signed = Promise.withResolvers<void>()
  const { broker } = envoy.nativePath
  Object.assign(envoy.nativePath, {
    broker: (...asked: Parameters<typeof broker>) => {
      const own = broker(...asked)
      return {
        ...own,
        trade: async (...given: Parameters<typeof own.trade>) => {
          await signed.promise
          return await own.trade(...given)
        },
      }
    },
  })
  return {
    envoy,
    async signIn() {
      signed.resolve()
      await until("the path of the process that signs in", () => envoy.libraries.length > 0)
    },
  }
}

async function toldBy({ envoy, machine, process }: NativeRun): Promise<Replies> {
  const { dispatch } = process
  const told = (): Replies => dispatch.replies.filter(({ path }) => path.includes(MESSAGE))
  for (let later = 0; later < LATER_QUESTIONS && told().length === 0; later += 1) {
    const id = crypto.randomUUID()
    const question = personMail({ id, mode: "btw" })
    dispatch.stores(question)
    expect(await envoy.library.give(id, question)).toBe("handled")
    await ended(machine, id)
  }
  return told()
}

async function during<T>(clock: Timeline, what: string, work: Promise<T>): Promise<T> {
  let isOver = false
  const over = (): void => {
    isOver = true
  }
  void work.then(over, over)
  await until(what, async () => {
    await clock.runUntil(clock.now() + 100)
    return isOver
  })
  return await work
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
  const reply = `_INBOX.${card.seq}`
  envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: card.seq,
    raw: agentMail(card.name),
    reply,
  })
  expect(await envoy.relay.settled(reply)).toBe("done")
  expect(await machine.shown(wordsOf(card.name))).toBe(1)
}

async function cardsUntilTold(run: NativeRun, topic: string): Promise<number> {
  let seq = 0
  do {
    seq += 1
    await servesOnRelay(run, { name: `card-${seq}`, seq })
  } while (seq < LATER_CARDS && (await run.machine.shown(topic)) === 0)
  return seq
}

async function serversOf(native: string, relay = "nats://relay.example.com"): Promise<PathServers> {
  const home = directories()
  const tokenFile = join(home, "machine-token")
  await writeFile(tokenFile, fixtureSecret("machine"))
  const env = {
    HOME: home,
    ENVOY_NATS_URL: relay,
    ENVOY_NATIVE_NATS_URL: native,
    NATS_AUTH: "broker",
    AGENT_SECRETS_URL: "https://secrets.example.com",
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  }
  const config = await readEnvoyConfig(join(home, "envoy.json"), env, { cwd: home })
  const settings = await envoySettings(env, config, { session: SESSION })
  const servers = settings.enabled ? pathServers(settings.inbound) : undefined
  if (servers === undefined) throw new Error("the session trades no broker token")
  return servers
}

async function onServers(
  native: string,
  run: (run: NativeRun, relay: FakeNatsServer) => Promise<void>,
): Promise<void> {
  const relay = new FakeNatsServer({ nonce: crypto.randomUUID() })
  const envoy = new StandInEnvoy()
  envoy.servers = await serversOf(native, relay.url)
  envoy.dial = nativeDial({
    name: "claude-native",
    listenerUrl: "http://127.0.0.1:9",
    signal: new AbortController().signal,
    stopping: () => false,
    warn: () => undefined,
    useStream: () => undefined,
  })
  try {
    const started = await startNative({ envoy })
    await run(started, relay)
    await started.process.kill()
  } finally {
    relay.stopNow()
  }
}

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

function removalNotice(topics = [ISSUE_MESSAGE_TOPIC], askedAt = Date.now()): string {
  const by = { kind: "user", id: "alice" }
  return agentMail("card-removal", {
    event_id: REMOVAL,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "CORE-1",
      type: "subscription.removed",
      created_at: new Date(askedAt).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: SESSION, by, topics },
    }),
  })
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

const laterRemoval = (topics: string[], askedAt: number): string =>
  removalNotice(topics, askedAt)
    .replaceAll(REMOVAL, LATER_REMOVAL)
    .replaceAll("card-removal", "card-later-removal")

const relayServes = (relay: FakeNatsServer): Promise<unknown> =>
  until("the relay to open on its own server", () =>
    relay.subscribed.includes(deliverSubject(SESSION)),
  )

test("each path dials only the servers of its own setting", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  try {
    await onServers(native.url, async ({ envoy }, relay) => {
      await until("the native path's dial", () => native.connects.length > 0)
      expect(relay.connects).toEqual([])
      const dials = native.connects.length
      await envoy.moveToRelay()
      await relayServes(relay)
      expect(native.connects).toHaveLength(dials)
    })
  } finally {
    native.stopNow()
  }
})

test("the native path dials each wss server of its setting, and the relay none of them", async () => {
  const native = wssServers()
  try {
    await onServers(native.setting, async ({ envoy }, relay) => {
      await until("a dial of each native server", native.areDialled)
      expect(relay.connects).toEqual([])
      await envoy.moveToRelay()
      await relayServes(relay)
    })
  } finally {
    native.stop()
  }
})

test("a card of the native path shows once, and its repeat shows nothing", async () => {
  const { envoy, machine } = await startNative()
  const raw = agentMail("card-1")
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
  expect(await envoy.library.give("m-1", raw)).toBe("handled-before")
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
})

test("envoy_inbox answers one list of the mail of both paths, the newest first, with a repeat named once", async () => {
  const run = await startSession({ envoy: new StandInEnvoy("legacy") })
  const { envoy } = run
  await servesOnRelay(run, { name: "card-relay", seq: 1 })
  await envoy.moveToNative()
  await until("the native path to open", () => envoy.libraries.length > 0)
  expect(await envoy.library.give("m-1", agentMail("card-native"))).toBe("handled")
  for (const [id, name] of [
    ["m-1", "card-native"],
    ["m-2", "card-relay"],
  ] as const)
    expect(await envoy.library.give(id, agentMail(name))).toBe("handled-before")
  expect(await tool(run, "envoy_inbox", {})).toMatchObject([
    { event_id: "card-native", from: "sender", summary: wordsOf("card-native") },
    { event_id: "card-relay", from: "sender", summary: wordsOf("card-relay") },
  ])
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

test("a session whose record file is gone hears that once, and what comes again says that it may be a repeat", async () => {
  const { envoy, machine, process } = await startNative()
  expect(await envoy.library.give("m-1", agentMail("card-1"))).toBe("handled")
  await process.kill()
  await rm(claudeHostRecordsFile(machine.configDir, SESSION))

  const old = { mail: { first_at: Date.now() - 3_600_000 } } as const
  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-1", agentMail("card-1"), old)).toBe("handled-before")
  expect(await next.envoy.library.give("m-2", agentMail("card-2"), old)).toBe("handled")
  await next.process.kill()
  await startNative({ machine })
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
  const texts = await machine.texts()
  const again = texts.filter((text) => text.includes(wordsOf("card-2")))
  expect(again).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)])
  expect(texts.filter((text) => text.includes("messages that it handled was lost"))).toHaveLength(1)
})

test.each([
  { row: "a prompt typed as Claude Code started", isNew: true, wholeList: [] },
  { row: "a line from before", writtenMs: -1, isNew: false, wholeList: "not-known" },
  { row: "a line of its parent", forkedFrom: {}, isNew: false, wholeList: "not-known" },
])(
  "a conversation with no record and $row is a new session: $isNew",
  async ({ writtenMs = 1, forkedFrom, isNew, wholeList }) => {
    const machine = await new Machine().create()
    const claudeStartedAt = Date.now()
    const timestamp = new Date(claudeStartedAt + writtenMs).toISOString()
    await appendRow(machine, {
      type: "user",
      uuid: "first",
      parentUuid: null,
      timestamp,
      forkedFrom,
    })

    const { envoy } = await startNative({ machine, claudeStartedAt })

    const { host, start } = envoy.library.options
    expect(start.isNew).toBe(isNew)
    expect(await host.wholeList()).toEqual(wholeList)
  },
)

test("a conversation that a person resumes here is no new session, also where another terminal began it since this one started", async () => {
  const claudeStartedAt = Date.now()
  const { envoy, machine, process } = await startNative({ claudeStartedAt })
  const first = envoy.library
  const row = {
    type: "user",
    sessionId: ELSEWHERE,
    uuid: "first",
    parentUuid: null,
    timestamp: new Date(claudeStartedAt + 1).toISOString(),
    message: { role: "user", content: "a prompt of another terminal" },
  }
  await appendFile(machine.transcript(ELSEWHERE), `${JSON.stringify(row)}\n`)
  await process.change(ELSEWHERE, "resume")
  await until("the resumed session's path to open", () => envoy.library !== first)
  expect(envoy.library.options.start.isNew).toBe(false)
  expect(await envoy.library.options.host.wholeList()).toBe("not-known")
})

test.each([
  { gone: "record file is", ends: [""] },
  { gone: "record file and its lock are", ends: ["", ".lock"] },
])(
  "a session without a card whose $gone gone hears that once, at a gap of its mailbox",
  async ({ ends }) => {
    const { machine, process } = await startNative()
    await process.kill()
    for (const end of ends) await rm(`${claudeHostRecordsFile(machine.configDir, SESSION)}${end}`)
    const gap = {
      gap_id: "f".repeat(32),
      kind: "lost",
      session: SESSION,
      mailbox_id: "mailbox-a",
      since: Date.now(),
    }
    const next = await startNative({ machine })
    await next.envoy.library.save({ knewList: true, gap })
    const old = { mail: { first_at: Date.now() - 3_600_000 } } as const
    expect(await next.envoy.library.give("m-1", agentMail("card-1"), old)).toBe("handled")
    const texts = await machine.texts()
    expect(texts.filter((text) => text.includes("messages that it handled was lost"))).toHaveLength(
      1,
    )
    expect(texts).toContainEqual(expect.stringContaining(MAY_BE_A_REPEAT))

    const { library } = next.envoy
    expect(await library.options.host.wholeList()).toBe("not-known")
    await library.save({ followsGone: true })
    const listLost = async () =>
      (await machine.texts()).filter((text) => text.includes("Its list was lost."))
    await until("the line on the lost list", async () => (await listLost()).length > 0)
    await next.process.kill()
    const later = await startNative({ machine })
    expect(await later.envoy.library.options.host.wholeList()).toEqual([])
    expect(await listLost()).toHaveLength(1)
  },
)

test("a person's message that is given again on purpose shows again", async () => {
  const { envoy, machine } = await startNative()
  const raw = personMail()
  machine.dispatch.stores(raw)
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await machine.shown()).toBe(1)
  const again = { mail: { seq: 2n }, givenAgain: true, givenAt: Date.now() } as const
  await envoy.library.give("m-1", raw, again)
  expect(await machine.shown()).toBe(2)
})

test.each(CARD_PATHS)(
  "on $path, a card that a killed process handed over and lost shows once more, and says that it may be a repeat",
  async (on) => {
    const machine = await new Machine().create()
    const raw = agentMail("card-1")
    const killed = await on.start(machine)
    killed.process.harness("took it and lost its row")
    on.give(killed, raw)
    await until("Claude Code to get it", () => killed.process.writtenFor.length > 0)
    await killed.process.kill()
    expect(await machine.texts()).toEqual([])

    const next = await on.start(machine)
    expect(await on.give(next, raw)()).toBe(on.shown)
    const [text, ...others] = await machine.texts()
    expect(text).toContain(wordsOf("card-1"))
    expect(text).toContain(MAY_BE_A_REPEAT)
    expect(others).toEqual([])
  },
)

test.each(CARD_PATHS)(
  "on $path, a card whose mod went away before a request carried it shows once more, and says that it may be a repeat",
  async (on) => {
    const machine = await new Machine().create()
    const raw = agentMail("card-1")
    const run = await on.start(machine)
    const { process } = run
    process.harness("took it and lost its row")
    const first = on.give(run, raw)
    await until("Claude Code to get it", () => process.writtenFor.length > 0)
    expect(await process.entered()).toBe("written")
    process.changeMod()
    expect(await first()).toBe(on.givenBack)
    expect(await machine.texts()).toEqual([])

    process.harness("writes its row")
    process.startTurn()
    expect(await on.give(run, raw, 2)()).toBe(on.shown)
    const [text, ...others] = await machine.texts()
    expect(text).toContain(wordsOf("card-1"))
    expect(text).toContain(MAY_BE_A_REPEAT)
    expect(others).toEqual([])
  },
)

test.each(
  MAIL_ON_PATHS.flatMap((mail) => [
    { ...mail, when: "in a running turn" },
    { ...mail, when: "in an idle session" },
  ]),
)(
  "on $path, $what that Claude Code takes only after the time limit shows once, $when, and holds back no later card",
  async ({ on, mail, words, when }) => {
    const machine = await new Machine().create()
    const raw = mail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine)
    const { process } = run
    if (when === "in an idle session") await process.endTurn()
    process.harness("answers its write late")
    let isAnswered = false
    const first = on
      .give(run, raw)()
      .then((word) => {
        isAnswered = true
        return word
      })
    await until("Claude Code to get it", process.holds)
    process.harness("writes its row")
    const later = on.give(run, agentMail("card-later"), 2, 2)()
    const copies = [3, 4, 5].map(async (time) => {
      process.reachOpenLimits()
      await on
        .give(run, raw, time)()
        .catch(() => undefined)
    })
    await until("the later card", async () => (await machine.shown(wordsOf("card-later"))) === 1)
    process.reachOpenLimits()
    expect(isAnswered).toBe(false)

    process.answersLate()
    await until("its line", async () => (await machine.shown(words)) === 1)
    if (when === "in an idle session") process.startTurn()
    expect(await Promise.all([first, later])).toEqual([on.shown, on.shown])
    await Promise.all(copies)
    const texts = await machine.texts()
    expect(texts).toHaveLength(2)
    const shown = texts.filter((text) => text.includes(words))
    expect(shown).toEqual([expect.not.stringContaining(MAY_BE_A_REPEAT)])
  },
)

test.each(CARD_PATHS)(
  "on $path, a card whose line comes after the time limit and after its turn wakes the agent",
  async (on) => {
    const machine = await new Machine().create()
    const run = await on.start(machine)
    const { process } = run
    process.harness("answers its write late")
    const word = on.give(run, agentMail("card-1"))()
    await until("Claude Code to get it", process.holds)
    process.reachLimit()
    await process.endTurn()
    process.harness("writes its row")
    process.answersLate()
    await until("a prompt that points at the card", () => process.prompts.length > 0)
    process.startTurn()
    expect(await word).toBe(on.shown)
    expect(await machine.shown(wordsOf("card-1"))).toBe(1)
  },
)

test.each(MAIL_ON_PATHS)(
  "on $path, $what that Claude Code took in an idle session, and whose line never came, shows once more as what may be a repeat",
  async ({ on, mail, words }) => {
    const machine = await new Machine().create()
    const raw = mail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine, { lateRowMs: 50 })
    const { process } = run
    await process.endTurn()
    const first = on.give(run, raw)
    await until("Claude Code to get it", () => process.prompts.length > 0)
    expect(await process.entered()).toBe("a prompt that waits")
    process.passModTime()
    expect(await first()).toBe(on.givenBack)
    expect(await machine.texts()).toEqual([])

    process.startTurn()
    expect(await on.give(run, raw, 2)()).toBe(on.shown)
    await showsOnceAsARepeat(machine, words)
  },
)

test.each(CARD_PATHS)(
  "on $path, a person's message that entered a running turn, and whose line never came, shows once more as what may be a repeat",
  async (on) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine, { claudeVersion: MOD_TURN_PROMPT_CLAUDE_VERSION })
    const { process } = run
    const first = on.give(run, raw)
    await until("Claude Code to get it", () => process.prompts.length > 0)
    expect(await process.entered()).toBe("written")
    process.passModTime()
    expect(await first()).toBe(on.givenBack)
    expect(await machine.texts()).toEqual([])

    process.savePrompts()
    expect(await on.give(run, raw, 2)()).toBe(on.shown)
    await showsOnceAsARepeat(machine, WORDS)
  },
)

test.each(MAIL_ON_PATHS)(
  "on $path, $what that an Escape left out, and whose next write failed with no word on its line, shows once more as what may be a repeat",
  async ({ on, mail, words }) => {
    const machine = await new Machine().create()
    const raw = mail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine)
    const { process } = run
    process.harness("left its row out")
    const first = on.give(run, raw)
    await until("Claude Code to have the row", process.holds)
    await process.escapeAsAStepBegins()
    process.harness("fails its write")
    process.startTurn()
    await process.endTurn()
    expect(await first()).toBe(on.givenBack)
    expect(await machine.texts()).toEqual([])

    process.harness("writes its row")
    process.startTurn()
    expect(await on.give(run, raw, 2)()).toBe(on.shown)
    await showsOnceAsARepeat(machine, words)
  },
)

test.each(CARD_PATHS)(
  "on $path, a person's message that a Stop ended before its line came does not come back",
  async (on) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine, { claudeVersion: MOD_TURN_PROMPT_CLAUDE_VERSION })
    const { process } = run
    const first = on.give(run, raw)
    await until("Claude Code to get it", () => process.prompts.length > 0)
    expect(await process.entered()).toBe("written")
    expect(await process.stop()).toEqual([])
    process.passModTime()
    await first()
    await ended(machine, MESSAGE)
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })

    process.startTurn()
    await on.give(run, raw, 2)()
    expect(await machine.texts()).toEqual([])
    expect(process.prompts).toHaveLength(1)
  },
)

test.each(CARD_PATHS.filter(({ path }) => path === "the relay"))(
  "on $path, a Stop that takes back what may be a repeat tells the person that the outcome is not known",
  async (on) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine, { lateRowMs: 50 })
    const { process } = run
    await process.endTurn()
    const first = on.give(run, raw)
    await until("Claude Code to get it", () => process.prompts.length > 0)
    expect(await process.entered()).toBe("a prompt that waits")
    process.passModTime()
    expect(await first()).toBe(on.givenBack)

    process.startTurn()
    process.harness("has not written it")
    const repeat = on.give(run, raw, 2)
    await until("the repeat to wait for its write", process.holds)
    expect(await process.stop()).toEqual([])
    await repeat()
    await ended(machine, MESSAGE)
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })
    expect(await machine.texts()).toEqual([])
  },
)

test.each(CARD_PATHS)(
  "on $path, a command that Claude Code did not answer in time runs once, and its person hears that the outcome is not known",
  async (on) => {
    const machine = await new Machine().create()
    const run = await on.start(machine, {
      command: () => Promise.reject(new ModRequestLateError("the mod did not answer in time")),
    })
    const raw = personMail({ body: "/cost" })
    machine.dispatch.stores(raw)
    await on.give(run, raw)()
    await ended(machine, MESSAGE)
    await on.give(run, raw, 2)()
    expect(run.process.ran).toHaveLength(1)
    expect(answersOf(machine)).toEqual([expect.stringContaining("is not known")])
  },
)

test("a card that Claude Code gave back before a /clear shows in the new session with no word of a repeat", async () => {
  const { envoy, machine, process } = await startNative()
  const raw = agentMail("card-1")
  const old = envoy.library
  process.harness("left its row out")
  const first = old.give("m-1", raw)
  await until("Claude Code to have the row", process.holds)
  await process.escapeAsAStepBegins()
  process.harness("refuses its row")
  process.startTurn()
  await process.endTurn()
  expect(await first).toBe("not-now")

  await process.change(ELSEWHERE, "clear")
  await until("the old session to end", () => old.hasEnded)
  await until("the new session's path to open", () => envoy.library !== old)
  process.harness("writes its row")
  process.startTurn()
  expect(await envoy.library.give("m-1", raw, { from: SESSION })).toBe("handled")
  expect(await machine.shown(wordsOf("card-1"), ELSEWHERE)).toBe(1)
  expect(await machine.shown(MAY_BE_A_REPEAT, ELSEWHERE)).toBe(0)
})

test("a person's message that a killed process handed over and lost shows once more, and says that it may be a repeat", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  process.harness("took it and lost its row")
  void envoy.library.give("m-1", raw)
  await until("Claude Code to hold the message", process.holds)
  await process.kill()
  expect(await machine.texts()).toEqual([])

  machine.dispatch = new RecordedDispatch(machine.dispatch)
  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-1", raw)).toBe("handled")
  const [text, ...others] = await machine.texts()
  expect(text).toContain(WORDS)
  expect(text?.endsWith(`\n${MAY_BE_A_REPEAT}`)).toBe(true)
  expect(others).toEqual([])
  expect(await next.envoy.library.give("m-1", raw)).toBe("handled-before")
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
  await ended(machine, MESSAGE)
  expect(process.ran).toHaveLength(row.runs)
  expect(answersOf(machine)).toEqual([expect.stringContaining(row.answer)])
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
  const { added, registration_error } = await process.session.follow([ISSUE_MESSAGE_TOPIC])
  expect(added).toEqual([ISSUE_MESSAGE_TOPIC])
  expect(registration_error).toBeDefined()
  const other = await startNative()
  expect([other.envoy.libraries.length, envoy.libraries.length]).toEqual([1, 0])

  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  process.session.capabilitiesChanged()
  await until("the live view to go over the native path", () => envoy.stream !== NO_CONNECTION)
  await tool(started, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  const { changes, options } = envoy.library
  const asked = (): readonly string[] =>
    [...options.start.changes, ...changes].map(({ topic, kind }) => `${kind} ${topic}`)
  await until("Envoy to be asked for the later topic", () =>
    asked().includes(`follow ${TEAM_TOPIC}`),
  )
  expect(asked()).toContain(`follow ${ISSUE_MESSAGE_TOPIC}`)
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
])(
  "a follow made before the list came goes to the relay, a taken back one not, $how",
  async (row) => {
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
    await tool(native, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC, TEAM_TOPIC] }, client)
    await tool(native, "envoy_unsubscribe", { topics: [TEAM_TOPIC] }, client)
    if (row.isStopped) await native.process.kill()
    else await native.envoy.moveToRelay()
    const onRelay = row.isStopped ? await startOnRelay() : native
    await until("the session to register on the relay", () => registered.length > 0)
    expect(registered[0]).toContain(ISSUE_MESSAGE_TOPIC)
    await servesOnRelay(onRelay, { name: "card-relay", seq: 1 })

    await onRelay.process.kill()
    listed = []
    const earlier = registered.length
    await startOnRelay()
    await until("the listener that lost the list to be asked", () => registered.length > earlier)
    expect(registered[earlier]).toContain(ISSUE_MESSAGE_TOPIC)
    expect(registered.flat()).not.toContain(TEAM_TOPIC)
  },
)

test.each([
  { removal: "from before that follow", topic: ISSUE_MESSAGE_TOPIC, offset: -60_000 },
  { removal: "of another topic", topic: TEAM_TOPIC, offset: 60_000 },
])(
  "a removal by Dispatch $removal that comes before the list leaves a follow waiting for the list",
  async (row) => {
    const first = await startUnlisted()
    await tool(first, "envoy_subscribe", { topics: [row.topic] })
    const removal = removalNotice([ISSUE_MESSAGE_TOPIC], Date.now() + row.offset)
    expect(await first.envoy.library.give("m-1", removal)).toBe("handled")
    await first.process.kill()
    const { library } = (await startNative({ machine: first.machine })).envoy
    expect(await library.options.host.wholeList()).toBe("not-known")
    expect(wishesOf(library)).toContainEqual(
      expect.objectContaining({ topic: row.topic, kind: "follow" }),
    )
  },
)

test("a removal by Dispatch from before a follow that was made before the list came leaves the topic after a restart on the relay", async () => {
  const first = await startUnlisted()
  const askedAt = Date.now() - 60_000
  await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  await first.process.kill()
  const envoy = new StandInEnvoy("legacy")
  const { process } = await startSession({ envoy, machine: first.machine })
  await relayOpens(envoy)
  envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    reply: "_INBOX.removal",
    storedAt: new Date(askedAt).toISOString(),
    raw: removalNotice([ISSUE_MESSAGE_TOPIC], askedAt),
  })
  expect(await envoy.relay.settled("_INBOX.removal")).toBe("done")
  expect(process.session.topics()).toContain(ISSUE_MESSAGE_TOPIC)
})

test("a removal by Dispatch from before the follow leaves the topic after a restart on the relay with a clock that is behind", async () => {
  onTestFinished(() => setSystemTime())
  const followedAt = Date.now()
  const first = await startSession({ envoy: new StandInEnvoy("legacy") })
  await relayOpens(first.envoy)
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
  await first.process.kill()
  setSystemTime(new Date(followedAt - 30 * 60_000))
  const envoy = new StandInEnvoy("legacy")
  const { process } = await startSession({ envoy, machine: first.machine })
  await relayOpens(envoy)
  envoy.relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    reply: "_INBOX.removal",
    raw: removalNotice([ISSUE_TOPIC], followedAt - 10 * 60_000),
  })
  expect(await envoy.relay.settled("_INBOX.removal")).toBe("done")
  expect(process.session.topics()).toContain(ISSUE_TOPIC)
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

test.each([
  { when: "with a list", start: startNative },
  { when: "before the list came", start: startUnlisted },
])(
  "a topic that the agent named itself stays when it ends the wider form after a restart, $when",
  async ({ start }) => {
    const wide = `${TEAM_TOPIC}.>`
    const first = await start()
    expect(await tool(first, "envoy_subscribe", { topics: [wide] })).toEqual({
      added: [TEAM_TOPIC, wide],
      already: [],
      refused: [],
      warnings: [],
    })
    expect(await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })).toMatchObject({
      added: [],
      already: [TEAM_TOPIC],
    })
    await first.process.kill()
    const again = await startNative({ machine: first.machine })
    expect(await tool(again, "envoy_unsubscribe", { topics: [wide] })).toEqual({
      removed: [wide],
      kept: [],
    })
    expect(again.envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
      { topic: wide, kind: "unfollow" },
    ])
  },
)

test.each([
  { what: "stays off", when: "registers again", topic: ISSUE_MESSAGE_TOPIC, isBack: false },
  { what: "comes back", when: "is asked for it again", topic: TEAM_TOPIC, isBack: true },
])("a topic that another process of the session left $what where this one $when", async (row) => {
  const first = await startNative()
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  const second = await startNative({ machine: first.machine })
  await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  const { changes } = second.envoy.library
  const earlier = changes.length
  await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
  await tool(second, "envoy_subscribe", { topics: [row.topic] })
  expect(changes.slice(earlier).map(({ kind, topic }) => `${kind} ${topic}`)).toEqual([
    `follow ${row.topic}`,
  ])
  const listed = await tool(second, "envoy_list", {})
  expect(JSON.stringify(listed).includes(TEAM_TOPIC)).toBe(row.isBack)
})

test("a topic that one process leaves again and again is not put back by a registration of the other", async () => {
  const first = await startNative()
  const second = await startNative({ machine: first.machine, heartbeatMs: 1 })
  const listed = async () => JSON.stringify(await tool(second, "envoy_list", {}))
  for (let round = 0; round < 15; round += 1) {
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    await until("the other process to follow it", async () => (await listed()).includes(TEAM_TOPIC))
    await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
    await until("the other process to leave it", async () => !(await listed()).includes(TEAM_TOPIC))
  }
  expect(second.envoy.library.changes).toEqual([])
})

test.each([
  { what: "a follow on the relay stays, and Envoy hears of it", ends: undefined },
  { what: "a topic of Envoy's list that Envoy takes off ends in both", ends: TEAM_TOPIC },
  { what: "a topic of the relay that Envoy takes off ends in both", ends: OTHER_TEAM_TOPIC },
])("beside a process on the new path, $what", async ({ ends }) => {
  const first = await startNative()
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  const { library } = first.envoy
  const listOf = (write: string, ...topics: readonly string[]) => ({
    list: { topics, leavesOut: [], at: { logId: "log-a", listSeq: 1n, write } },
  })
  await library.save({ ...listOf("a", TEAM_TOPIC), answered: library.changes.map(({ id }) => id) })
  const envoy = new StandInEnvoy("legacy")
  const second = await startSession({ envoy, machine: first.machine })
  await until("the relay of the second process", () => envoy.relays.length > 0)
  await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  const isLeft = (topic: string) => topic !== ends
  await library.save({
    ...listOf("b", ...[TEAM_TOPIC, ISSUE_MESSAGE_TOPIC].filter(isLeft)),
    takenOff: ends === undefined ? [] : [{ topic: ends, reason: "not_allowed" }],
  })
  for (const run of [first, second]) {
    await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    const listed = JSON.stringify(await tool(run, "envoy_list", {}))
    expect([TEAM_TOPIC, OTHER_TEAM_TOPIC].filter((topic) => listed.includes(topic))).toEqual(
      [TEAM_TOPIC, OTHER_TEAM_TOPIC].filter(isLeft),
    )
  }
  const asked = library.changes.map(({ topic }) => topic)
  if (ends === undefined) expect(asked).toContain(OTHER_TEAM_TOPIC)
  const told = await first.machine.shown("This session does not follow ")
  expect(told).toBe(ends === undefined ? 0 : 1)
})

test("a topic that a process on the new path leaves, and that one on the relay is asked for once the listener has answered for it, stays in both, and Envoy is asked for it", async () => {
  const first = await startNative()
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  const { library } = first.envoy
  const answers = async (write: string, ...topics: readonly string[]) =>
    await library.save({
      ...listWritten(write, ...topics),
      answered: library.changes.map(({ id }) => id),
    })
  await answers("a", TEAM_TOPIC)
  const listener = { registered: 0, answers: Promise.resolve() }
  const envoy = new StandInEnvoy("legacy")
  const second = await startSession({
    envoy,
    machine: first.machine,
    client: {
      async subscribe({ sessionID }) {
        listener.registered += 1
        await listener.answers
        return noInterest(sessionID)
      },
    },
  })
  await relayOpens(envoy)
  const held = Promise.withResolvers<void>()
  listener.answers = held.promise
  const before = listener.registered
  const registering = tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  await until("the registration with the topic", () => listener.registered > before)
  await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
  expect(await first.machine.openChanges()).toMatchObject([{ topic: TEAM_TOPIC, kind: "unfollow" }])
  held.resolve()
  await registering
  await until("the listener's answer", async () => (await first.machine.openChanges()).length === 0)
  await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await answers("b")
  for (const run of [first, second])
    await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  expect({
    asked: asksOf(first).filter((ask) => ask.includes(TEAM_TOPIC)),
    listed: [await isListedBy(first, TEAM_TOPIC), await isListedBy(second, TEAM_TOPIC)],
  }).toEqual({
    asked: [`follow ${TEAM_TOPIC}`, `unfollow ${TEAM_TOPIC}`, `follow ${TEAM_TOPIC}`],
    listed: [true, true],
  })
})

test.each([
  { how: "stays in both, and Envoy is asked for it", reason: "changed_elsewhere", stays: true },
  {
    how: "stays in both, and Envoy is asked for it, where the process on the new path starts again before",
    reason: "changed_elsewhere",
    stays: true,
    startsAgain: true,
  },
  { how: "ends in both", reason: "person", stays: false },
])(
  "a topic that a process on the relay leaves and is asked for again, and that Envoy then takes off as $reason, $how",
  async ({ reason, stays, startsAgain = false }) => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    const { library } = first.envoy
    await library.save({
      ...firstList(TEAM_TOPIC),
      answered: library.changes.map(({ id }) => id),
    })
    const envoy = new StandInEnvoy("legacy")
    const second = await startSession({ envoy, machine: first.machine })
    await relayOpens(envoy)
    await tool(second, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
    await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    if (startsAgain) await first.process.kill()
    const native = startsAgain ? await startNative({ machine: first.machine }) : first
    if (startsAgain)
      await until("the new start to ask Envoy", () =>
        asksOf(native).includes(`follow ${TEAM_TOPIC}`),
      )
    await native.envoy.library.save({
      ...listWritten("b"),
      takenOff: [{ topic: TEAM_TOPIC, reason }],
    })
    for (const run of [native, second])
      await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    const asked = [...new Set([first, native])]
      .flatMap(asksOf)
      .filter((ask) => ask.includes(TEAM_TOPIC))
    if (stays) expect(asked.length).toBeGreaterThan(1)
    else
      await until(
        "the agent to hear of the topic",
        async () => (await first.machine.shown("This session does not follow ")) > 0,
      )
    expect({
      asked: [...new Set(asked)],
      listed: [await isListedBy(native, TEAM_TOPIC), await isListedBy(second, TEAM_TOPIC)],
      told: [
        await first.machine.shown("This session no longer follows "),
        await first.machine.shown("This session does not follow "),
      ],
    }).toEqual({
      asked: [`follow ${TEAM_TOPIC}`],
      listed: [stays, stays],
      told: [0, stays ? 0 : 1],
    })
  },
)

test.each([
  { where: "after a restart", isRestarted: true },
  { where: "in this one", isRestarted: false },
])(
  "a name that the agent gave to another process of the session keeps its topic $where",
  async (row) => {
    const wide = `${TEAM_TOPIC}.>`
    const first = await startNative()
    const second = await startNative({ machine: first.machine })
    await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    await tool(first, "envoy_subscribe", { topics: [wide, TEAM_TOPIC] })
    await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    if (row.isRestarted) {
      await first.process.kill()
      await second.process.kill()
    }
    const run = row.isRestarted ? await startNative({ machine: first.machine }) : second
    expect(await tool(run, "envoy_unsubscribe", { topics: [wide] })).toEqual({
      removed: [wide],
      kept: [],
    })
  },
)

test("an unsubscribe ends a topic that another process of the session follows, once this one has read it", async () => {
  const first = await startNative()
  const second = await startNative({ machine: first.machine })
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  expect(await tool(second, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })).toEqual({
    removed: [TEAM_TOPIC],
    kept: [],
  })
  expect(asksOf(second)).toContain(`unfollow ${TEAM_TOPIC}`)
  await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  expect(await isListedBy(first, TEAM_TOPIC)).toBe(false)
})

test("a removal by Dispatch from before another process followed the topic again leaves it, where this process had followed it first and is on the relay by now", async () => {
  const first = await startNative()
  const second = await startNative({ machine: first.machine })
  const { session } = second.process
  await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  await tool(first, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  await tool(first, "envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
  const isLeft = !session.topics().includes(ISSUE_MESSAGE_TOPIC)
  const askedAt = Date.now()
  await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await second.envoy.moveToRelay()
  await relayOpens(second.envoy)
  const by = { kind: "user", id: "alice" }
  const payload = { session_id: SESSION, by, topics: [ISSUE_MESSAGE_TOPIC] }
  const { relay } = second.envoy
  relay.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    reply: "_INBOX.removal",
    storedAt: new Date(askedAt).toISOString(),
    raw: JSON.stringify({
      event_id: "removal",
      source: "dispatch",
      topic: legacyAgentSubject(SESSION),
      issued_at: 1,
      payload: JSON.stringify({
        issue_key: "CORE-1",
        type: "subscription.removed",
        actor: by,
        payload,
      }),
    }),
  })
  await relay.settled("_INBOX.removal")
  const told = await second.machine.texts()
  expect({
    isLeft,
    isUnknownMail: told.some((text) => text.includes("unrecognised")),
    isFollowed: session.topics().includes(ISSUE_MESSAGE_TOPIC),
  }).toEqual({ isLeft: true, isUnknownMail: false, isFollowed: true })
})

describe("a topic that one process is asked for while another one signs in", () => {
  test.each([
    { when: "while it signs in", isSigningIn: true },
    { when: "once its path is open", isSigningIn: false },
  ])("is known there under its name, where the follow came $when", async ({ isSigningIn }) => {
    const wide = `${TEAM_TOPIC}.>`
    const first = await startNative()
    const { envoy, signIn } = signingIn()
    const second = await startSession({ envoy, machine: first.machine })
    if (!isSigningIn) await signIn()
    await tool(first, "envoy_subscribe", { topics: [wide, TEAM_TOPIC] })
    if (isSigningIn) await signIn()
    await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    const isFollowed = second.process.session.topics().includes(TEAM_TOPIC)
    await first.process.kill()
    await second.process.kill()
    const next = await startNative({ machine: first.machine })
    const answer = await tool(next, "envoy_unsubscribe", { topics: [wide] })
    expect({ isFollowed, answer }).toEqual({
      isFollowed: true,
      answer: { removed: [wide], kept: [] },
    })
  })

  test.each([
    { how: "had it from its start", isAskedAgain: false },
    { how: "had it from its start and was asked for it again", isAskedAgain: true },
  ])("stays left where the process that signs in $how", async ({ isAskedAgain }) => {
    const before = await startNative()
    await tool(before, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    await before.process.kill()
    const { machine } = before
    const first = await startNative({ machine })
    const { envoy, signIn } = signingIn()
    const second = await startSession({ envoy, machine })
    const atStart = second.process.session.topics().includes(TEAM_TOPIC)
    if (isAskedAgain) {
      await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] }).catch(() => undefined)
    }
    await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
    await signIn()
    await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    await tool(first, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    expect({
      atStart,
      asked: asksOf(second),
      listed: [await isListedBy(first, TEAM_TOPIC), await isListedBy(second, TEAM_TOPIC)],
    }).toEqual({
      atStart: true,
      asked: [`follow ${ISSUE_MESSAGE_TOPIC}`],
      listed: [false, false],
    })
  })
})

describe("what a session was asked for while it signed in", () => {
  test("a follow does not undo that another process left the topic since", async () => {
    const first = await startNative()
    const { envoy, signIn } = signingIn()
    const second = await startSession({ envoy, machine: first.machine })
    await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] }).catch(() => undefined)
    await tool(first, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    const before = await isListedBy(first, TEAM_TOPIC)
    await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
    await signIn()
    await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    expect({
      before,
      asked: asksOf(second),
      listed: [await isListedBy(first, TEAM_TOPIC), await isListedBy(second, TEAM_TOPIC)],
    }).toEqual({
      before: true,
      asked: [`follow ${ISSUE_MESSAGE_TOPIC}`],
      listed: [false, false],
    })
  })

  test("an unsubscribe does not undo that another process followed the topic again since", async () => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    const { envoy, signIn } = signingIn()
    const second = await startSession({ envoy, machine: first.machine })
    await tool(second, "envoy_unsubscribe", { topics: [TEAM_TOPIC] }).catch(() => undefined)
    await tool(first, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    const before = await isListedBy(first, TEAM_TOPIC)
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    await signIn()
    await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    expect({
      before,
      asked: asksOf(second),
      listed: [await isListedBy(first, TEAM_TOPIC), await isListedBy(second, TEAM_TOPIC)],
    }).toEqual({
      before: false,
      asked: [`follow ${ISSUE_MESSAGE_TOPIC}`],
      listed: [true, true],
    })
  })

  test("a follow reaches Envoy although its first list came without the topic before the session registered", async () => {
    const { envoy, signIn } = signingIn()
    const listed = Promise.withResolvers<void>()
    const { openSessionMail } = envoy.nativePath
    Object.assign(envoy.nativePath, {
      openSessionMail: (...given: Parameters<typeof openSessionMail>) => {
        const library = openSessionMail(...given)
        envoy.library.save(firstList(OTHER_TEAM_TOPIC)).then(listed.resolve, listed.reject)
        return library
      },
    })
    const run = await startSession({ envoy, machine: await unlistedMachine() })
    await tool(run, "envoy_subscribe", { topics: [TEAM_TOPIC] }).catch(() => undefined)
    await signIn()
    await listed.promise
    await tool(run, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
    expect({ asked: asksOf(run), isListed: await isListedBy(run, TEAM_TOPIC) }).toEqual({
      asked: expect.arrayContaining([`follow ${TEAM_TOPIC}`]),
      isListed: true,
    })
  })
})

test.each([
  { when: "no registration on the relay comes", registers: false },
  { when: "one comes", registers: true },
])(
  "the first list of Envoy leaves a topic that another process follows on the relay, and Envoy is asked for it once, where $when before the next one here",
  async ({ registers }) => {
    const first = await startNative({ machine: await unlistedMachine() })
    const relay = new StandInEnvoy("legacy")
    const second = await startSession({ envoy: relay, machine: first.machine })
    await relayOpens(relay)
    await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    await first.envoy.library.save(firstList(OTHER_TEAM_TOPIC))
    const atOnce = asksOf(first)
    const ask = first.envoy.library.changes.find(({ topic }) => topic === TEAM_TOPIC)?.id ?? "none"
    if (registers) {
      await tool(second, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
      const records = claudeHostRecordsFile(first.machine.configDir, SESSION)
      await until("the listener's answer to close the ask", async () =>
        (await readFile(records, "utf8"))
          .split("\n")
          .some((line) => line.includes('"answered"') && line.includes(ask)),
      )
    }
    await tool(first, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    expect({
      atOnce,
      asked: asksOf(first).filter((ask) => ask.includes(TEAM_TOPIC)),
      follows: [first, second].map(({ process }) =>
        process.session.topics().filter((topic) => topic === TEAM_TOPIC),
      ),
    }).toEqual({
      atOnce: [`follow ${TEAM_TOPIC}`],
      asked: [`follow ${TEAM_TOPIC}`],
      follows: [[TEAM_TOPIC], [TEAM_TOPIC]],
    })
  },
)

test("a topic in two spellings ends as one, and neither comes back after a restart", async () => {
  const full = "notifications.dispatch.issue.CORE.CORE-1.message"
  const first = await startNative()
  await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC, full] })
  const followed = first.envoy.library.changes.length
  const removed = expect.arrayContaining([ISSUE_MESSAGE_TOPIC, full])
  expect(await tool(first, "envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] })).toEqual({
    removed,
    kept: [],
  })
  const ended = first.envoy.library.changes.slice(followed)
  expect(ended.map(({ kind, topic }) => `${kind} ${topic}`).toSorted()).toEqual(
    [`unfollow ${ISSUE_MESSAGE_TOPIC}`, `unfollow ${full}`].toSorted(),
  )
  await first.process.kill()
  const again = await startNative({ machine: first.machine })
  expect(await tool(again, "envoy_unsubscribe", {})).toMatchObject({ removed: [] })
  expect(again.envoy.library.changes).toEqual([])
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
  await until("the session to register on the relay", () => registered.length > 0)
  const seq = await cardsUntilTold(onRelay, row.topic)
  expect(await machine.shown(row.topic)).toBe(1)
  await onRelay.process.kill()
  const before = registered.length
  const again = await startSession({ envoy: new StandInEnvoy("legacy"), machine, client })
  await until("the session to register again", () => registered.length > before)
  await servesOnRelay(again, { name: "card-last", seq: seq + 1 })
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
  envoy.order(JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" }), answers)
  await until("the later order to be answered", () => answers.length > 1)
  expect(stops).toEqual(["turn-1"])
  control.publish(agentStreamFramesSubject(SESSION), "frame")
  expect(envoy.library.frames).toContain("frame")
  expect(warnings).toEqual([])
  control.stop()
})

test("an order for one session is not answered by a live view that already reads the next one", async () => {
  const { envoy } = await startNative()
  const asked: string[] = []
  const views = [ELSEWHERE, SESSION].map((session) =>
    controlSubscription({
      connection: envoy.stream,
      session: () => session,
      warn: () => undefined,
      answer: ({ type }, _isReplying, forSession) => {
        asked.push(forSession)
        return JSON.stringify({ answers: type })
      },
    }),
  )
  for (const view of views) view.start()
  const answers: string[] = []
  for (const count of [1, 2]) {
    envoy.order(JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" }), answers)
    await until("the order to be answered", () => answers.length === count)
  }
  expect(asked).toEqual([SESSION, SESSION])
  for (const view of views) view.stop()
})

test.each([
  { mail: "another agent's card", raw: () => agentMail("card-late") },
  { mail: "a person's message", raw: () => personMail() },
])(
  "$mail names the session that it came for where the process already serves the next one",
  async ({ raw }) => {
    const { envoy, machine, process } = await startNative()
    await rm(sessionHandoffFile(machine.stateDirectory, globalThis.process.pid))
    process.identity.set(ELSEWHERE)
    void envoy.library.give("message-late", raw())
    await until("Claude Code to get it", () => process.writtenFor.length > 0)
    expect(new Set(process.writtenFor)).toEqual(new Set([SESSION]))
  },
)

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

test.each(
  CARD_PATHS.flatMap((on) =>
    [
      { second: "accepted", does: "leaves it" },
      { second: "refused", does: "leaves it" },
      { second: "not made", does: "ends it" },
    ].map((row) => ({ ...row, on, path: on.path })),
  ),
)(
  "on $path, a person's unsubscribe from between two follows of an issue's topic in its two spellings $does where the second is $second",
  async ({ on, path, second }) => {
    try {
      const start = Date.now()
      setSystemTime(new Date(start))
      const run = await startNative()
      await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      run.envoy.library.changes.splice(0)
      setSystemTime(new Date(start + 20_000))
      if (second !== "not made") await tool(run, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
      if (second === "refused") await refusesWhatItWasAsked(run)
      await tool(run, "envoy_subscribe", { topics: [TEAM_TOPIC] })
      if (path === "the relay") {
        await run.envoy.moveToRelay()
        await relayOpens(run.envoy)
      }
      const followed = issueTopicsOf(run)
      expect(await on.give(run, removalNotice([ISSUE_TOPIC], start + 10_000))()).toBe(on.shown)
      expect(issueTopicsOf(run)).toEqual(second === "not made" ? [] : followed)
    } finally {
      setSystemTime()
    }
  },
)

describe("an issue's topic that another process of the session follows later in its other spelling", () => {
  const [onRelay] = CARD_PATHS
  if (onRelay === undefined) throw new Error("no path is the relay")
  const startsOnRelay = async (machine?: Machine): Promise<NativeRun> =>
    await onRelay.start(machine ?? (await new Machine().create()))
  const endsOnlyWithANewerRequest = async (
    { give, shown }: CardPath,
    run: NativeRun,
    askedBefore: number,
  ): Promise<void> => {
    const followed = issueTopicsOf(run)
    expect(await give(run, removalNotice([FULL_ISSUE_TOPIC], askedBefore))()).toBe(shown)
    expect(issueTopicsOf(run)).toEqual(followed)
    const newer = laterRemoval([FULL_ISSUE_TOPIC], Date.now() + 5_000)
    expect(await give(run, newer, 2, 2)()).toBe(shown)
    expect(issueTopicsOf(run)).toEqual([])
  }

  test.each(CARD_PATHS)(
    "stays through a person's unsubscribe from before that follow, on $path",
    async (on) => {
      const other = await startNative()
      const own = await on.start(other.machine)
      await tool(own, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      const { length } = issueTopicsOf(own)
      const betweenTheFollows = Date.now()
      await tool(other, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
      await tool(own, "envoy_subscribe", { topics: [TEAM_TOPIC] })
      expect(issueTopicsOf(own)).toHaveLength(2 * length)
      await endsOnlyWithANewerRequest(on, own, betweenTheFollows)
    },
  )

  test("stays through that unsubscribe where the time of that follow is saved late, and Envoy refuses the first spelling", async () => {
    const other = await startsOnRelay()
    const own = await startsOnRelay(other.machine)
    await tool(own, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const older = issueTopicsOf(own)
    await tool(other, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    const betweenTheFollows = Date.now()
    const time = other.process.holdSave(
      ({ kind, payload }) =>
        kind === "relay-position" && payload.follows?.[FULL_ISSUE_TOPIC] !== undefined,
    )
    const following = tool(other, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
    await time.reached
    await tool(own, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    expect(issueTopicsOf(own)).toHaveLength(2 * older.length)
    time.letIn()
    await following

    await other.envoy.moveToNative()
    await until("the native path to open", () => other.envoy.libraries.length > 0)
    const refused = older.map((topic) => ({ topic, reason: "not_allowed" }))
    await other.envoy.library.save({ refused })
    await tool(own, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
    expect(issueTopicsOf(own)).toHaveLength(older.length)
    await endsOnlyWithANewerRequest(onRelay, own, betweenTheFollows)
  })

  test.each(CARD_PATHS)(
    "stays through an unsubscribe from before that follow where Envoy had refused that spelling before, on $path",
    async (on) => {
      const other = await startNative()
      const own = await on.start(other.machine)
      const reads = async (topic: string, count: number): Promise<void> => {
        await tool(own, "envoy_subscribe", { topics: [topic] })
        await until(
          "this process to read the saved list",
          () => issueTopicsOf(own).length === count,
        )
      }
      await tool(own, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      const { length } = issueTopicsOf(own)
      if (own.envoy.libraries.length > 0) own.envoy.library.changes.splice(0)
      other.envoy.library.changes.splice(0)
      const asking = own.envoy.libraries.length > 0 ? own : other
      await tool(asking, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
      await reads(TEAM_TOPIC, 2 * length)
      await refusesWhatItWasAsked(asking)
      await reads(OTHER_TEAM_TOPIC, length)
      const askedAt = Date.now()
      await tool(other, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
      await reads("notifications.team.third", 2 * length)
      await endsOnlyWithANewerRequest(on, own, askedAt - 1)
    },
  )

  test.each([
    { asked: "after", offset: 3_000, stays: false },
    { asked: "before", offset: -3_000, stays: true },
  ])(
    "is judged by the time of that follow where an earlier save holds its line back, for an unsubscribe from $asked it",
    async (row) => {
      try {
        setSystemTime(new Date())
        const later = (ms: number) => setSystemTime(new Date(Date.now() + ms))
        const other = await startsOnRelay()
        const own = await startsOnRelay(other.machine)
        await tool(own, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
        await tool(other, "envoy_subscribe", { topics: [TEAM_TOPIC] })
        later(10_000)
        const earlier = other.process.holdSave(({ kind }) => kind === "follow-change")
        const before = tool(other, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
        await earlier.reached
        const followedAt = Date.now()
        const following = tool(other, "envoy_subscribe", { topics: [FULL_ISSUE_TOPIC] })
        await settled()
        later(6_000)
        earlier.letIn()
        await Promise.all([before, following])
        await tool(own, "envoy_subscribe", { topics: [TEAM_TOPIC] })
        later(20_000)
        const followed = issueTopicsOf(own)
        expect(followed).toHaveLength(4)
        const notice = removalNotice([FULL_ISSUE_TOPIC], followedAt + row.offset)
        expect(await onRelay.give(own, notice)()).toBe("done")
        expect(issueTopicsOf(own)).toEqual(row.stays ? followed : [])
      } finally {
        setSystemTime()
      }
    },
  )
})

test.each([
  { on: "from just after", offset: 1_900, stays: false },
  { on: "from before", offset: -5_000, stays: true },
])(
  "a person's unsubscribe $on a follow is judged by the agent's own ask also where the process reads that follow back, since a dial of the relay failed",
  async (row) => {
    const envoy = new StandInEnvoy()
    let given: { readonly tokens?: { trade(): Promise<unknown> } | undefined } | undefined
    let dials = 0
    Object.assign(envoy, {
      dial: {
        dialRelay: async (_session: unknown, asked: typeof given) => {
          given = asked
          dials += 1
          throw new Error("the dial of the relay fails")
        },
      },
    })
    const run = await startSession({ envoy, machine: await new Machine().create() })
    await until("the native path to open", () => envoy.libraries.length > 0)
    await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const followedAt = Date.now()
    const before = envoy.libraries.length
    await envoy.moveToRelay()
    await until("the dial to fail", () => dials > 0)
    await envoy.moveToNative()
    await given?.tokens?.trade().catch(() => undefined)
    await until("the native path to open again", () => envoy.libraries.length > before)
    await tool(run, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    const followed = issueTopicsOf(run)
    expect(followed).toHaveLength(2)
    const notice = removalNotice([ISSUE_TOPIC], followedAt + row.offset)
    expect(await envoy.library.give("m-1", notice)).toBe("handled")
    expect(issueTopicsOf(run)).toEqual(row.stays ? followed : [])
  },
)

test("a saved name without a known ask brings no message from before its follow after a start on the relay", async () => {
  const first = await startSession({ envoy: new StandInEnvoy("legacy") })
  await relayOpens(first.envoy)
  const before = Date.now() - 60_000
  await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await first.process.kill()
  const { configDir } = first.machine
  const transcriptPath = first.machine.transcript(SESSION)
  const records = createClaudeHostRecords({ binding: PEOPLE, configDir, transcriptPath })
  const named = { operation: "change", added: { asked: [TEAM_TOPIC] }, removed: {} } as const
  await records.append(PEOPLE, [hostRecord(PEOPLE, "follow-change", named, 0)])

  const envoy = new StandInEnvoy("legacy")
  await startSession({ envoy, machine: first.machine })
  await relayOpens(envoy)
  const times = { "card-before": before, "card-after": Date.now() }
  for (const [at, [name, storedAt]] of Object.entries(times).entries()) {
    const reply = `_INBOX.${name}`
    envoy.relay.emitRelay(SESSION, {
      subject: TEAM_TOPIC,
      seq: at + 1,
      reply,
      storedAt: new Date(storedAt).toISOString(),
      raw: agentMailTo(TEAM_TOPIC, name),
    })
    expect(await envoy.relay.settled(reply)).toBe("done")
  }
  const shown = Object.keys(times).map((name) => first.machine.shown(wordsOf(name)))
  expect(await Promise.all(shown)).toEqual([0, 1])
})

test("a person's unsubscribe ends a topic that only Envoy's list brought, also in a second process of the session that runs since before it", async () => {
  const first = await startNative()
  const second = await startNative({ machine: first.machine })
  const askedAt = Date.now() - 60_000
  const topics = [ISSUE_TOPIC.slice(0, -2), ISSUE_TOPIC]
  await first.envoy.library.save({ list: { topics, leavesOut: [], at: LISTED_AT } })
  await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
  await until("the second process to read the list", () => issueTopicsOf(second).length === 2)
  const notice = removalNotice([ISSUE_TOPIC], askedAt)
  expect(await second.envoy.library.give("m-1", notice)).toBe("handled")
  expect(issueTopicsOf(second)).toEqual([])
})

describe("a person's unsubscribe that comes late to one process, while the other one is asked for the topic on the native path", () => {
  const HOUR = 60 * 60_000
  const CARD = ISSUE_MESSAGE_TOPIC
  const machineFollowing = async (named: string, topics: readonly string[]): Promise<Machine> => {
    const machine = await new Machine().create()
    const records = createClaudeHostRecords({
      binding: PEOPLE,
      configDir: machine.configDir,
      transcriptPath: machine.transcript(SESSION),
    })
    const native = { list: { topics, leavesOut: [], at: { ...LISTED_AT, listSeq: "1" } } }
    const follows = { operation: "replace", topics, asked: [named], native } as const
    const at = Date.now() - 2 * HOUR
    await records.append(PEOPLE, [hostRecord(PEOPLE, "follow-change", follows, at)])
    return machine
  }

  test.each([
    { to: "the relay", named: ISSUE_TOPIC },
    { to: "the native path", named: ISSUE_TOPIC },
    { to: "the relay", named: CARD },
  ])(
    "leaves $named, which the other one had left before that ask, where it comes by $to",
    async (row) => {
      const topics =
        row.named === ISSUE_TOPIC ? [ISSUE_TOPIC.slice(0, -2), ISSUE_TOPIC] : [row.named]
      const machine = await machineFollowing(row.named, topics)
      const first = await startNative({ machine })
      const path = CARD_PATHS.find(({ path }) => path === row.to)
      const second = await path?.start(machine)
      if (path === undefined || second === undefined) throw new Error("no such path")
      await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
      await tool(first, "envoy_unsubscribe", { topics: [row.named] })
      await tool(first, "envoy_subscribe", { topics: [row.named] })
      const removal = removalNotice([row.named], Date.now() - HOUR)
      expect(await path.give(second, removal)()).toBe(path.shown)
      for (const run of [second, first, second])
        await tool(run, "envoy_subscribe", { topics: [`notifications.team.${row.to.length}`] })
      expect([first, second].map(issueTopicsOf)).toEqual([topics, topics])
    },
  )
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
    { before: "has read the topic", reads: true, isListed: true },
    { before: "has not read the topic", reads: false, isListed: true },
    {
      before: "has read the topic, and Envoy has not answered for it",
      reads: true,
      isListed: false,
    },
    { before: "has not read it, and Envoy has not answered for it", reads: false, isListed: false },
  ])(
    "stays through an unsubscribe from before the ask of a second process for the same name, where that one $before",
    async ({ reads, isListed }) => {
      const first = await startNative()
      const second = await startNative({ machine: first.machine })
      await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      const topics = issueTopicsOf(first)
      if (isListed) await listed(first.envoy, topics)
      if (reads) {
        await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
        expect(issueTopicsOf(second)).toEqual(topics)
      }
      const askedAt = Date.now() + MINUTE
      setSystemTime(new Date(Date.now() + 2 * MINUTE))
      await tool(second, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      await settled()
      const notice = removalNotice([ISSUE_TOPIC], askedAt)
      expect(await first.envoy.library.give("m-1", notice)).toBe("handled")
      expect(issueTopicsOf(first)).toEqual(topics)
      const later = laterRemoval([ISSUE_TOPIC], Date.now() + MINUTE)
      expect(await first.envoy.library.give("m-2", later)).toBe("handled")
      expect(issueTopicsOf(first)).toEqual([])
    },
  )

  const savedLines = async ({ machine }: NativeRun): Promise<readonly string[]> => {
    const file = await readFile(claudeHostRecordsFile(machine.configDir, SESSION), "utf8")
    return file.split("\n").filter((line) => line !== "")
  }
  const followedTwice = async () => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    await listed(first.envoy, topics)
    const between = Date.now() + MINUTE
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    const before = (await savedLines(first)).length
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await until("the line of the repeat", async () => (await savedLines(first)).length > before)
    return { first, topics, between, after: Date.now() + MINUTE }
  }

  test("leaves what another process left and the agent then followed again, where Envoy's list comes from the first follow", async () => {
    const first = await startNative()
    const second = await startNative({ machine: first.machine })
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    const { library } = first.envoy
    const answered = library.changes.splice(0).map(({ id }) => id)
    await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    expect(issueTopicsOf(second)).toEqual(topics)
    await tool(second, "envoy_unsubscribe", { topics: [ISSUE_TOPIC] })
    const between = Date.now() + MINUTE
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await library.save({ answered, list: { topics, leavesOut: [], at: LISTED_AT } })
    await settled()
    expect(library.changes.filter(({ kind }) => kind === "unfollow")).toEqual([])
    expect(issueTopicsOf(await startNative({ machine: first.machine }))).toEqual(topics)
    expect(await library.give("m-1", removalNotice([ISSUE_TOPIC], between))).toBe("handled")
    expect(issueTopicsOf(first)).toEqual(topics)
    const later = laterRemoval([ISSUE_TOPIC], Date.now() + MINUTE)
    expect(await library.give("m-2", later)).toBe("handled")
    expect(issueTopicsOf(first)).toEqual([])
  })

  test("saves each ask for a name once, the first one too", async () => {
    const run = await startNative()
    const asksAfter = async (later: string) => {
      await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      await tool(run, "envoy_subscribe", { topics: [later] })
      const asked = `"asked":["${ISSUE_TOPIC}`
      return (await savedLines(run)).filter((line) => line.includes(asked)).length
    }
    expect(await asksAfter(TEAM_TOPIC)).toBe(1)
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    expect(await asksAfter(OTHER_TEAM_TOPIC)).toBe(2)
  })

  test.each(ROUTES)("leaves what the agent followed once more after it, %s", async (route) => {
    const { first, topics, between } = await followedTwice()
    expect(issueTopicsOf(await restarted(first, route, between))).toEqual(topics)
  })

  test.each(ROUTES)("ends what the agent had followed twice before it, %s", async (route) => {
    const { first, after } = await followedTwice()
    expect(issueTopicsOf(await restarted(first, route, after))).toEqual([])
  })

  test("leaves the answer to a repeated follow as it is, where the records refuse its line", async () => {
    const { first } = await followedTwice()
    const repeat = () => tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const usual = await repeat()
    first.process.refuses("saves")
    const stderr = spyOn(process.stderr, "write").mockReturnValue(true)
    try {
      expect(await repeat()).toEqual(usual)
      await settled()
      const refused = stderr.mock.calls.filter(([said]) =>
        String(said).includes("a repeated follow was not saved"),
      )
      expect(refused).toHaveLength(1)
    } finally {
      stderr.mockRestore()
    }
  })

  test("leaves what the agent followed once more after it, where that call named a topic that is not followed too", async () => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    await listed(first.envoy, topics)
    const askedAt = Date.now() + MINUTE
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    await tool(first, "envoy_subscribe", {
      topics: [ISSUE_TOPIC, "notifications.envoy.kept.example"],
    })
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    expect(issueTopicsOf(await restarted(first, "as a message", askedAt))).toEqual(topics)
  })

  test("finds no time of a repeated follow whose line comes after the agent has left the topic", async () => {
    const { first } = await followedTwice()
    const { free } = await first.process.lockRecords()
    const named = { topics: [ISSUE_TOPIC] }
    const answers = [tool(first, "envoy_subscribe", named), tool(first, "envoy_unsubscribe", named)]
    await free()
    await Promise.all(answers)
    await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    const records = (await savedLines(first)).map((raw) => ({
      raw,
      record: JSON.parse(raw) as HostRecord,
    }))
    const { asked, lastAskAt } = savedFollows({ records })
    expect([asked, lastAskAt.get(ISSUE_TOPIC)]).toEqual([[TEAM_TOPIC], undefined])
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

  test("leaves what the agent followed again after it, where Envoy had not confirmed an earlier one before the restart", async () => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await listed(first.envoy, issueTopicsOf(first))
    const earlier = laterRemoval([ISSUE_TOPIC], Date.now() + 10_000)
    expect(await first.envoy.library.give("m-0", earlier)).toBe("handled")
    await listed(first.envoy, [])
    const askedAt = Date.now() + MINUTE
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    const topics = issueTopicsOf(first)
    await listed(first.envoy, topics)
    expect(topics).toHaveLength(2)
    expect(issueTopicsOf(await restarted(first, "as a message", askedAt))).toEqual(topics)
  })

  test("ends what the agent had followed before it, where an earlier save was late", async () => {
    const first = await startNative()
    const earlier = first.process.holdSave(({ kind }) => kind === "follow-change")
    const before = tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
    await earlier.reached
    const following = tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await settled()
    const askedAt = Date.now() + MINUTE
    setSystemTime(new Date(Date.now() + 2 * MINUTE))
    earlier.letIn()
    await Promise.all([before, following])
    await listed(first.envoy, [...issueTopicsOf(first), TEAM_TOPIC])
    expect(issueTopicsOf(first)).toHaveLength(2)
    expect(issueTopicsOf(await restarted(first, "as a message", askedAt))).toEqual([])
  })

  describe("where Envoy's list lacked the topic for a time", () => {
    const list = async (run: NativeRun, topics: readonly string[], listSeq: bigint) => {
      const { library } = run.envoy
      const answered = library.changes.splice(0).map(({ id }) => id)
      await library.save({
        answered,
        list: { topics, leavesOut: [], at: { ...LISTED_AT, listSeq } },
      })
    }
    const broughtBack = async () => {
      const run = await startNative({ heartbeatMs: 1 })
      await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      const topics = issueTopicsOf(run)
      await list(run, topics, 1n)
      await list(run, [], 2n)
      await until("the topic to leave", () => issueTopicsOf(run).length === 0)
      await list(run, topics, 3n)
      await until("the topic to be back", () => issueTopicsOf(run).length === topics.length)
      return { run, topics }
    }

    test.each([{ isRestarted: false }, { isRestarted: true }])(
      "leaves what the agent had followed after it, with a restart before it: $isRestarted",
      async ({ isRestarted }) => {
        const askedAt = Date.now() - MINUTE
        const { run, topics } = await broughtBack()
        if (isRestarted) {
          expect(issueTopicsOf(await restarted(run, "as a message", askedAt))).toEqual(topics)
          return
        }
        const notice = removalNotice([ISSUE_TOPIC], askedAt)
        expect(await run.envoy.library.give("m-1", notice)).toBe("handled")
        expect(issueTopicsOf(run)).toEqual(topics)
      },
    )
  })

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

test.each(["the native path", "the relay"])(
  "a saved card that another session handled shows once in the session after a /clear, on %s",
  async (path) => {
    const { envoy, machine, process } = await startNative()
    const old = envoy.library
    const line = process.holdLine("quiet-")
    const given = Array.from({ length: 5 }, (_, index) => `quiet-${index}`).map((name) =>
      old.give(name, agentMail(name), { mail: { handled_elsewhere: "yes" } }),
    )
    expect(await given[4]).toBe("handled")
    if (path === "the relay") {
      await envoy.moveToRelay()
      await relayOpens(envoy)
    }
    await process.change(ELSEWHERE, "clear")
    if (path === "the native path") {
      await until("the next session's path to open", () => envoy.library !== old)
      envoy.library.listStored()
    }
    line.letIn()

    const saved = async (session: string): Promise<readonly string[]> =>
      (await machine.texts(session)).filter((text) => text.includes(wordsOf("quiet-4")))
    await until("the saved card's line", async () => (await saved(ELSEWHERE)).length > 0)
    await until("the saved card's record", async () =>
      (await machine.completions(ELSEWHERE)).some(({ identity }) => identity.eventId === "quiet-4"),
    )
    const [text, ...more] = await saved(ELSEWHERE)
    expect(text).toContain("Another session has handled this message")
    expect(text).toContain(`to: you (${SESSION})`)
    expect(more).toEqual([])
    expect(await saved(SESSION)).toEqual([])
  },
)

test.each([
  { says: "says nothing of that", handledBefore: {}, notes: 1 },
  { says: "says so", handledBefore: { handled_elsewhere: "yes" }, notes: 0 },
] as const)(
  "a card that Claude Code keeps back and that another session has handled since gets $notes lines of its own where it $says",
  async ({ handledBefore, notes }) => {
    const machine = await new Machine().create()
    const raw = agentMail("card-1")
    const killed = await startNative({ machine })
    killed.process.harness("took it and lost its row")
    void killed.envoy.library.give("m-1", raw, { mail: handledBefore })
    await until("Claude Code to get it", () => killed.process.writtenFor.length > 0)
    expect(await killed.process.entered()).toBe("written")
    await killed.process.kill()
    await killed.process.writeLostRow()
    const [text = ""] = await machine.texts()
    const row = { sessionId: SESSION, uuid: "kept-back", text }
    const line = (kind: "card" | "held"): string =>
      `${JSON.stringify(storedRow("2.1.358", kind, row))}\n`
    await writeFile(machine.transcript(SESSION), line("held"))
    const lines = async (words: string): Promise<number> =>
      (await readFile(machine.transcript(SESSION), "utf8"))
        .split("\n")
        .filter((written) => written.includes(words)).length

    const { envoy } = await startNative({ machine })
    const mail = { handled_elsewhere: "yes" } as const
    const word = envoy.library.give("m-1", raw, { mail })
    void envoy.library.give("m-2", agentMail("card-2"))
    await until("the next card", async () => (await lines(wordsOf("card-2"))) > 0)
    const note = "Another session has handled message card-1 from "
    if (notes > 0) await until("the note", async () => (await lines(note)) > 0)
    const [last = ""] = (await readFile(machine.transcript(SESSION), "utf8"))
      .trimEnd()
      .split("\n")
      .slice(-1)
    const answer = {
      type: "assistant",
      sessionId: SESSION,
      uuid: "answer",
      parentUuid: (JSON.parse(last) as { readonly uuid: string }).uuid,
      timestamp: new Date().toISOString(),
      message: { role: "assistant", content: [{ type: "text", text: "Done." }] },
    }
    await appendFile(machine.transcript(SESSION), `${line("card")}${JSON.stringify(answer)}\n`)
    expect(await word).toBe("handled")
    expect(await envoy.library.give("m-1", raw, { mail })).toBe("handled-before")
    expect(await lines(note)).toBe(notes)
    expect(await lines(wordsOf("card-1"))).toBe(2)
  },
)

test("the cards that the relay saved as a debt show first at a start on the native path", async () => {
  const machine = await new Machine().create()
  const cards = Array.from({ length: 10 }, (_, index) => `card-${index}`)
  const { envoy, process } = await startSession({ envoy: new StandInEnvoy("legacy"), machine })
  await relayOpens(envoy)
  process.harness("took it and lost its row")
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
  const shown = async (): Promise<readonly string[]> => {
    const texts = await machine.texts()
    return texts.flatMap((text) =>
      [...cards, "card-new"].filter((card) => text.includes(wordsOf(card))),
    )
  }
  expect(await shown()).toEqual([])

  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-9", agentMail("card-new"))).toBe("handled")
  expect(await shown()).toEqual([...owed, "card-new"])
  expect(await next.envoy.library.give("m-1", agentMail("card-0"))).toBe("handled-before")
  expect(await shown()).toEqual([...owed, "card-new"])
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

test.each([
  { state: "has not read", isAnswered: false, lines: 1 },
  { state: "has read", isAnswered: true, lines: 2 },
])(
  "one loss that Envoy tells twice is told $lines times to an agent that $state the first line",
  async ({ isAnswered, lines }) => {
    const { envoy, machine } = await startNative()
    const since = Date.now() - 60 * 60_000
    const tell = (gap_id: string) => {
      const word = Promise.withResolvers<unknown>()
      const gap = {
        gap_id,
        kind: "lost",
        session: SESSION,
        mailbox_id: "mailbox-a",
        since,
      } as const
      envoy.library.options.host.give({ kind: "gap", gap, answer: word.resolve })
      return word.promise
    }
    expect(await tell("a".repeat(32))).toBe("handled")
    const rows = (await readFile(machine.transcript(SESSION), "utf8")).trimEnd().split("\n")
    const { uuid } = JSON.parse(rows.at(-1) ?? "") as { readonly uuid: string }
    if (isAnswered)
      await appendRow(machine, { type: "assistant", uuid: "answer", parentUuid: uuid })
    expect(await tell("b".repeat(32))).toBe(lines === 1 ? "handled-before" : "handled")
    expect(await machine.shown("may be missing")).toBe(lines)
  },
)

test("a repeat in a mode that this session does not take is refused and not shown", async () => {
  const envoy = new StandInEnvoy()
  envoy.modes = { kind: "known", takes: ["aside", "steer"] }
  const { machine } = await startNative({ envoy })
  const raw = personMail({ mode: "btw" })
  machine.dispatch.stores(raw)
  expect(await envoy.library.give("m-1", raw, { mail: { handled_elsewhere: "maybe" } })).toBe(
    "never",
  )
  expect(await machine.shown()).toBe(0)
  expect(machine.dispatch.accepts).toEqual([])
})

test.each([
  { when: "at once", isSilent: false },
  { when: "at the next start where Dispatch gave no answer", isSilent: true },
])(
  "a person hears of a Stop whose end is not known, $when, and the message stays away",
  async (row) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const first = await startNative({ machine })
    const { envoy, process } = first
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
    const heard = [row.isSilent ? [] : await toldBy(first)]
    await process.kill()

    machine.dispatch = new RecordedDispatch(machine.dispatch)
    const next = await startNative({ machine })
    heard.push(await toldBy(next))
    const told = [{ body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } }]
    expect(heard).toMatchObject(row.isSilent ? [[], told] : [told, []])
    expect(await next.envoy.library.give("m-1", raw)).toBe("handled-before")
    expect(await machine.shown()).toBe(0)
  },
)

test.each([
  { when: "after its row was named", harness: "wrote it as a step began" },
  {
    when: "before its row was named",
    harness: "wrote it as a step began and has not named its row",
  },
] as const)(
  "a person's message that a Stop broke off as its step began, $when, is not known to be read",
  async ({ harness }) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await startNative({ machine })
    const { envoy, process } = run
    process.harness(harness)
    const word = envoy.library.give("m-1", raw)
    await until("Claude Code to hold the message", process.holds)
    expect(await process.stop()).toEqual([])
    expect(await toldBy(run)).toMatchObject([
      { body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } },
    ])
    expect(await word).toBe("handled")
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })
  },
)

test.each(
  CARD_PATHS.flatMap((on) => (["before", "after"] as const).map((when) => ({ ...on, on, when }))),
)(
  "on $path, a person's message whose line is still being saved as a Stop comes, and is saved $when the Stop's answer, is not known to be read",
  async ({ on, when }) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await on.start(machine)
    const { process } = run
    process.harness("left its row out")
    const word = on.give(run, raw)
    await until("Claude Code to have the row", process.holds)
    expect(await process.entered()).toBe("written")
    await process.endTurn("aborted")
    process.harness("wrote it behind a busy reply")
    const line = process.holdLine(WORDS)
    process.startTurn()
    await line.reached
    const pressed = Promise.withResolvers<void>()
    process.atStop(async () => pressed.resolve())
    const stopping = process.stop()
    await pressed.promise
    await settled()
    if (when === "before") line.letIn()
    expect(await stopping).toEqual([])
    line.letIn()
    expect(await word()).toBe(on.shown)
    await until("the message's line", async () => (await machine.shown()) === 1)

    process.startTurn()
    await settled()
    expect(await toldBy(run)).toMatchObject([
      { body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } },
    ])
    const ends = (await machine.completions()).filter(
      ({ identity }) => identity.person?.id === MESSAGE,
    )
    expect(ends.map(({ outcome }) => outcome.kind)).toEqual(["stop-not-known"])
    expect(await machine.shown()).toBe(1)
  },
)

test.each([
  {
    state: "wrote behind a busy reply",
    harness: "wrote it behind a busy reply",
    end: "withdrawn",
    named: [MESSAGE],
    told: [],
  },
  {
    state: "wrote as a step began",
    harness: "wrote it as a step began",
    end: "stop-not-known",
    named: [],
    told: [{ body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } }],
  },
] as const)(
  "after a move back to the relay, a Stop ends a person's message that Claude Code $state",
  async (row) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const { envoy, process } = await startNative({ machine })
    process.harness(row.harness)
    void envoy.library.give("m-1", raw)
    await until("the message's row", async () => (await machine.shown()) === 1)
    await envoy.moveToRelay()
    await relayOpens(envoy)
    const reply = "_INBOX.m-1"
    envoy.relay.emitRelay(SESSION, { subject: legacyAgentSubject(SESSION), seq: 1, raw, reply })
    await settled()
    expect(await process.stop()).toEqual([...row.named])
    expect(await envoy.relay.settled(reply)).toBe("done")
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: row.end })
    const told = () => process.dispatch.replies.filter(({ path }) => path.includes(MESSAGE))
    await until("the person to be told", () => told().length === row.told.length)
    expect(told()).toMatchObject([...row.told])
    process.harness("writes its row")
    process.startTurn()
    await settled()
    expect(await machine.shown()).toBe(1)
  },
)

test.each(["the relay", "the native path"] as const)(
  "a message that waits on the native path is not named by a Stop once its Retry was answered on %s, and its person is told",
  async (path) => {
    const machine = await new Machine().create()
    const [first, retry] = [personMail(), personMail({ attempt: 2, mode: "btw" })]
    machine.dispatch.stores(first)
    const { envoy, process } = await startNative({ machine })
    process.harness("wrote it behind a busy reply")
    void envoy.library.give("m-1", first)
    await until("the message's row", async () => (await machine.shown()) === 1)
    machine.dispatch.stores(retry)
    if (path === "the native path") void envoy.library.give("m-2", retry)
    else {
      await envoy.moveToRelay()
      await relayOpens(envoy)
      const subject = legacyAgentSubject(SESSION)
      envoy.relay.emitRelay(SESSION, { subject, seq: 1, raw: first, reply: "_INBOX.m-1" })
      envoy.relay.emitRelay(SESSION, { subject, seq: 2, raw: retry, reply: "_INBOX.m-2" })
    }
    const told = () =>
      process.dispatch.replies.flatMap((reply) =>
        reply.path.includes(MESSAGE) ? [reply.body] : [],
      )
    await until("the answer to the Retry", () => told().length === 1)
    expect(await process.stop()).toEqual([])
    await until("the person to be told of the first attempt", () => told().length === 2)
    await settled()
    expect(told()).toMatchObject([
      { attempt: 2, body: sideAnswer(WORDS) },
      { attempt: 1, error: STOP_WITHDREW },
    ])
  },
)

test("a Stop whose note Claude Code refuses ends each message that the mod gave up, and a later request reads the one that stays", async () => {
  const machine = await new Machine().create()
  const wordsKept = "the message that stays"
  const letGo = personMail()
  const kept = personMail({ id: KEPT, body: wordsKept })
  const givenBack = personMail({ id: GIVEN_BACK, body: "the message without a row" })
  for (const raw of [letGo, kept, givenBack]) machine.dispatch.stores(raw)
  const run = await startNative({ machine })
  const { envoy, process } = run
  process.refuseStopNote()
  process.harness("wrote it as a step began")
  const words = [envoy.library.give("m-1", letGo)]
  await until("Claude Code to hold the first message", process.holds)
  process.harness("wrote it behind a busy reply")
  words.push(envoy.library.give("m-2", kept))
  await until("the second message's row", async () => (await machine.shown(wordsKept)) === 1)
  process.harness("has not written it")
  words.push(envoy.library.give("m-3", givenBack))
  await until("Claude Code to hold the third message", process.holds)

  await expect(process.stop()).rejects.toThrow("Claude Code refused the note")
  expect(await toldBy(run)).toMatchObject([{ body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } }])
  process.harness("writes its row")
  process.startTurn()
  expect(await words[1]).toBe("handled")
  expect(await endsOf(machine)).toMatchObject({
    [MESSAGE]: "stop-not-known",
    [KEPT]: "conversation",
    [GIVEN_BACK]: "withdrawn",
  })
  expect(await Promise.all(words)).toEqual(["handled", "handled", "handled"])
})

test.each([
  { state: "has not written", harness: "has not written it", end: "withdrawn" },
  { state: "wrote behind a busy reply", harness: "wrote it behind a busy reply", end: "withdrawn" },
  { state: "wrote as a step began", harness: "wrote it as a step began", end: "stop-not-known" },
] as const)(
  "a person's message that comes while a Stop runs, and that Claude Code $state, has its end while the session goes on",
  async ({ harness, end }) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const run = await startNative({ machine })
    const { envoy, process } = run
    const words: Promise<unknown>[] = []
    process.atStop(async () => {
      process.harness(harness)
      words.push(envoy.library.give("m-1", raw))
      if (harness !== "wrote it behind a busy reply") {
        await until("Claude Code to hold the message", process.holds)
        return
      }
      await until("the message's row", async () => (await machine.shown()) === 1)
      expect(await process.entered()).toBe("written")
    })
    expect(await process.stop()).toEqual([])
    const error = end === "withdrawn" ? STOP_WITHDREW : CLAUDE_STOP_NOT_KNOWN
    expect(await toldBy(run)).toMatchObject([{ body: { attempt: 1, error } }])
    expect(await Promise.all(words)).toEqual(["handled"])
    await ended(machine, MESSAGE)
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: end })
    await process.kill()

    machine.dispatch = new RecordedDispatch(machine.dispatch)
    const next = await startNative({ machine })
    expect(await next.envoy.library.give("m-1", raw)).toBe("handled-before")
    expect(await toldBy(next)).toEqual([])
    expect(await machine.shown()).toBe(harness === "has not written it" ? 0 : 1)
  },
)

test("the messages of a person before and during a Stop that fails are read, and nobody hears of a Stop", async () => {
  const machine = await new Machine().create()
  const wordsDuring = "the message that comes during the Stop"
  const before = personMail()
  const during = personMail({ id: KEPT, body: wordsDuring })
  for (const raw of [before, during]) machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  process.harness("wrote it behind a busy reply")
  const words = [envoy.library.give("m-1", before)]
  await until("the first message's row", async () => (await machine.shown()) === 1)
  process.atStop(async () => {
    words.push(envoy.library.give("m-2", during))
    await until("the second message's row", async () => (await machine.shown(wordsDuring)) === 1)
    throw new Error("the pane took no key")
  })
  await expect(process.stop()).rejects.toThrow("the pane took no key")
  process.harness("writes its row")
  expect(await Promise.all(words)).toEqual(["handled", "handled"])
  expect(await endsOf(machine)).toMatchObject({
    [MESSAGE]: "conversation",
    [KEPT]: "conversation",
  })
  expect(machine.dispatch.replies).toEqual([])
})

test.each([
  { what: "a person's message", stores: "stores", item: {}, kind: "person" },
  { what: "a person's card", stores: "storesAccepted", item: {}, kind: "card" },
  {
    what: "a person's message that another session had",
    stores: "stores",
    item: { mail: { handled_elsewhere: "yes" } },
    kind: "status",
  },
] as const)(
  "$what that reaches the mod only after its Stop is not written",
  async ({ stores, item, kind }) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch[stores](raw)
    const { envoy, process } = await startNative({ machine })
    process.holdHandOver()
    const word = envoy.library.give("m-1", raw, item)
    await until("the message to be on its way to the mod", process.holds)
    expect(await process.stop()).toEqual([])
    expect(await word).toBe("handled")
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })
    process.startTurn()
    expect(await process.letHandOverIn()).toBe("refused")
    expect(process.given()).toBe(kind)
    expect(await machine.shown()).toBe(0)
  },
)

test("a person's card that waits behind another agent's is not written once its Stop ended as not known", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.storesAccepted(raw)
  const { envoy, process } = await startNative({ machine })
  const ahead = process.holdLine(wordsOf("card-ahead"))
  void envoy.library.give("m-1", agentMail("card-ahead"))
  await ahead.reached
  const word = envoy.library.give("m-2", raw)
  expect(await until("the mod to have the person's card", process.given)).toBe("card")
  await settled()
  process.loseTakeBack()
  expect(await process.stop()).toEqual([])
  expect(await word).toBe("handled")
  expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })
  process.startTurn()
  ahead.letIn()
  expect(await process.entered()).toBe("refused")
  expect(await machine.shown(wordsOf("card-ahead"))).toBe(1)
  expect(await machine.shown()).toBe(0)
})

const SENDINGS = [
  ["steer", "aside"],
  ["aside", "steer"],
] as const

test.each(
  [
    {
      card: "that Claude Code has",
      as: ["wrote it behind a busy reply", "wrote it behind a busy reply"],
      ends: ["withdrawn", "stop-not-known"],
      shown: 2,
    },
    {
      card: "that a request has",
      as: ["wrote it behind a busy reply", "wrote it as a step began"],
      ends: ["stop-not-known", "stop-not-known"],
      shown: 2,
    },
    {
      card: "that waits with it behind another agent's",
      as: ["has not written it", "has not written it"],
      ends: ["withdrawn", "withdrawn"],
      shown: 0,
    },
  ].flatMap((row) => SENDINGS.map(([first, second]) => ({ ...row, first, second }))),
)(
  "a Stop gives a message sent as $first its own end, and another one to its card, sent as $second, $card",
  async (row) => {
    const { machine, process, envoy } = await startNative()
    const mails = [row.first, row.second].map((mode, at) => personMail({ attempt: at + 1, mode }))
    const ahead = process.holdLine(wordsOf("card-ahead"))
    if (row.card.endsWith("another agent's")) {
      void envoy.library.give("m-0", agentMail("card-ahead"))
      await ahead.reached
    }
    const words: Promise<unknown>[] = []
    for (const [at, mail] of mails.entries()) {
      machine.dispatch.stores(mail)
      const before = process.writtenFor.length
      process.harness(row.as[at] as Harness)
      words.push(envoy.library.give(`m-${at + 1}`, mail))
      await until("the mod to have it", () => process.writtenFor.length > before)
      await settled()
    }
    await until("the rows to stand", async () => (await machine.shown()) === row.shown)

    const isTaken = row.shown === 0
    expect(await process.stop()).toEqual(isTaken ? [MESSAGE] : [])
    expect(await Promise.all(words)).toEqual(["handled", "handled"])
    expect([await machine.outcome(1), await machine.outcome(2)]).toEqual([...row.ends])
    const told = (): object =>
      Object.fromEntries(machine.dispatch.replies.map(({ body }) => [body.attempt, body.error]))
    const [turnEnd, cardEnd] = row.ends.map((end) =>
      end === "withdrawn" ? STOP_WITHDREW : CLAUDE_STOP_NOT_KNOWN,
    )
    const expected = isTaken ? { 1: turnEnd } : { 1: turnEnd, 2: cardEnd }
    await until("the sender to hear", () =>
      Object.keys(expected).every((attempt) => attempt in told()),
    )
    expect(told()).toEqual(expected)

    process.harness("writes its row")
    ahead.letIn()
    process.startTurn()
    await settled()
    await process.endTurn()
    expect(await machine.shown()).toBe(row.shown)
  },
)

const MODES = ["steer", "aside", "btw"] as const

test.each(MODES.flatMap((first) => MODES.map((second) => [first, second] as const)))(
  "a Stop names a message sent as %s and again as %s only where neither sending still runs",
  async (first, second) => {
    const modes = [first, second] as const
    const { machine, process, envoy } = await startNative()
    const asking = Promise.withResolvers<void>()
    machine.answersWaitFor = asking.promise
    const ahead = process.holdLine(wordsOf("card-ahead"))
    void envoy.library.give("m-0", agentMail("card-ahead"))
    await ahead.reached
    process.harness("has not written it")
    const begun = (): number => machine.asked.length + process.writtenFor.length
    const words: Promise<unknown>[] = []
    for (const [at, mode] of modes.entries()) {
      const mail = personMail({ attempt: at + 1, mode })
      machine.dispatch.stores(mail)
      const before = begun()
      words.push(envoy.library.give(`m-${at + 1}`, mail))
      if (at === 0 || first !== second)
        await until(`Claude Code to have the ${mode}`, () => begun() > before)
      await settled()
    }

    const isAsked = modes.some((mode) => mode === "btw")
    const ends = (answer: string | undefined) =>
      modes.flatMap((mode, at) => {
        const waits = at === 1 && first === second
        if (mode === "btw" && !waits) return answer === undefined ? [] : [[at + 1, answer]]
        return isAsked || at === 0 ? [[at + 1, STOP_WITHDREW]] : []
      })
    const told = () =>
      machine.dispatch.replies
        .map(({ body }) => [body.attempt, body.error ?? body["body"]])
        .sort(([one], [other]) => Number(one) - Number(other))
    expect(await process.stop()).toEqual(isAsked ? [] : [MESSAGE])
    await until("the person to hear", () => told().length >= ends(undefined).length)
    await settled()
    expect(told()).toEqual(ends(undefined))

    process.harness("writes its row")
    ahead.letIn()
    asking.resolve()
    const isLate = first === "btw" && second === "btw"
    expect(await Promise.all(words)).toEqual(["handled", isLate ? "handled-before" : "handled"])
    const answered = ends(sideAnswer(WORDS))
    await until("the answers", () => told().length >= answered.length)
    process.startTurn()
    await settled()
    await process.endTurn()
    expect({ shown: await machine.shown(), told: told() }).toEqual({ shown: 0, told: answered })
  },
)

test.each([
  { sent: "once", attempts: [1], word: "taken" },
  { sent: "twice", attempts: [1, 2], word: "not-known" },
] as const)(
  "a card of a message sent $sent is $word where a pod's bridge names the message",
  async ({ attempts, word }) => {
    const host = {
      notifier: { notification: () => new Promise<never>(() => undefined) },
      runtime: {
        binding: { sessionId: SESSION },
        card: async (_: unknown, text: string) => text,
        handOver: async () => undefined,
        heldWords: async () => undefined,
        wasCarried: () => false,
      },
      stopEnds: async () => [MESSAGE],
      listed: () => undefined,
    } as unknown as Parameters<ReturnType<typeof claudeMailHarness>>[0]
    const harness = claudeMailHarness({
      showLine: () => new Promise<never>(() => undefined),
      takeBack: async () => "not-known",
    })(host)
    const subject = legacyAgentSubject(SESSION)
    const cards = attempts.map((attempt) => {
      const rendered = renderInbound(personMail({ attempt, mode: "aside" }), SESSION, subject)
      const identity = frameIdentity(SESSION, rendered)
      const message = { identity, rendered, subject, lines: [], startsTurn: true }
      return harness.show(message, async () => undefined)
    })
    await settled()
    expect(await Promise.all(cards.map((card) => card.takeBack(true)))).toEqual(
      attempts.map(() => word),
    )
  },
)

test.each([
  { asks: "to write a refused line again", door: "before-write" },
  { asks: "to let a late prompt in", door: "before-next" },
] as const)(
  "a person's message whose Stop ended as not known is refused where the mod asks $asks",
  async ({ door }) => {
    const machine = await new Machine().create()
    const raw = personMail()
    machine.dispatch.stores(raw)
    const { envoy, process } = await startNative({ machine })
    process.harness("took it and lost its row")
    const word = envoy.library.give("m-1", raw)
    await until("Claude Code to hold the message", process.holds)
    expect(await process.stop()).toEqual([])
    expect(await word).toBe("handled")
    expect(await endsOf(machine)).toMatchObject({ [MESSAGE]: "stop-not-known" })
    expect(await process.asksToWrite(door)).toEqual({ saved: false, ended: true, stopped: true })
  },
)

test.each([
  { asker: "a move asks for", forStop: false, told: "taken", word: "taken", ends: [] },
  {
    asker: "a move finds gone",
    forStop: false,
    told: "not-known",
    word: "not-known",
    ends: ["end"],
  },
  { asker: "a Stop asks for", forStop: true, told: "seen", word: "taken", ends: [] },
] as const)(
  "a message that $asker while the mod gives it up has one end",
  async ({ forStop, told, word, ends }) => {
    const works: PlacedWork<string>[] = []
    const placed = place<string>(
      async (work) => {
        works.push(work)
        work.hand()
      },
      async () => {
        works[0]?.giveUp("taken", "end")
        return told
      },
    )
    const effects: string[] = []
    void placed.effect.then((effect) => effects.push(effect))
    expect(await placed.takeBack(forStop)).toBe(word)
    await settled()
    expect(effects).toEqual([...ends])
  },
)

test("a card that an Escape left in the conversation as its step began is handled once a later request carries it", async () => {
  const { envoy, machine, process } = await startNative()
  const handled: string[] = []
  const give = async (id: string, raw: string): Promise<void> => {
    expect(await envoy.library.give(id, raw)).toBe("handled")
    handled.push(id)
  }
  process.harness("wrote it as a step began")
  const card = give("m-1", agentMail("card-1"))
  await until("the card's row to stand", async () => (await machine.shown(wordsOf("card-1"))) === 1)
  await process.escapeAsAStepBegins()
  const question = personMail({ mode: "btw" })
  machine.dispatch.stores(question)
  await give("m-2", question)
  expect(handled).toEqual(["m-2"])

  process.startTurn()
  await card
  expect(handled).toEqual(["m-2", "m-1"])
  expect(await machine.shown(wordsOf("card-1"))).toBe(1)
})

test.each([
  { what: "a card", raw: agentMail("card-1"), words: wordsOf("card-1"), item: {}, saved: [] },
  {
    what: "a person's message",
    raw: personMail(),
    words: WORDS,
    item: {},
    saved: ["refused"],
  },
  {
    what: "a line on what another session had",
    raw: personMail(),
    words: WORDS,
    item: { mail: { handled_elsewhere: "yes" } },
    saved: [],
  },
] as const)(
  "$what that an Escape left out, and whose row is refused until a turn ends, comes again and shows once",
  async ({ raw, words, item, saved }) => {
    const { envoy, machine, process } = await startNative()
    machine.dispatch.stores(raw)
    process.harness("left its row out")
    const first = envoy.library.give("m-1", raw, item)
    await until("Claude Code to have the row", process.holds)
    await process.escapeAsAStepBegins()
    process.harness("refuses its row")
    process.startTurn()
    await process.endTurn()
    expect(await first).toBe("not-now")
    expect(await machine.queueOutcomes()).toEqual([...saved])

    process.harness("writes its row")
    process.startTurn()
    expect(await envoy.library.give("m-1", raw, item)).toBe("handled")
    expect(await machine.shown(words)).toBe(1)
    expect(await machine.shown(MAY_BE_A_REPEAT)).toBe(0)
  },
)

test("what a Stop did to a message for the session before a /clear is told to its sender in the new session's name", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const { envoy, process } = await startNative({ machine })
  const old = envoy.library
  await process.change(ELSEWHERE, "clear")
  await until("the old session to end", () => old.hasEnded)
  await until("the new session's path to open", () => envoy.library !== old)
  process.harness("took it and lost its row")
  const word = envoy.library.give("m-1", raw, { from: SESSION })
  await until("Claude Code to hold the message", process.holds)
  expect(await process.stop()).toEqual([])
  expect(await word).toBe("handled")
  await until("the sender to be told", () => machine.dispatch.replies.length > 0)
  expect(machine.dispatch.replies).toEqual([
    {
      path: expect.stringContaining(MESSAGE),
      body: expect.objectContaining({
        actor: { kind: "session", id: ELSEWHERE },
        attempt: 1,
        error: CLAUDE_STOP_NOT_KNOWN,
      }),
    },
  ])
  expect(await machine.shown(WORDS, ELSEWHERE)).toBe(0)
})

test("a person hears at a later heartbeat of a withdrawal that is saved after the Stop's answer", async () => {
  const machine = await new Machine().create()
  const raw = personMail()
  machine.dispatch.stores(raw)
  const desk = serviceDesk()
  const { clock } = desk
  const envoy = new StandInEnvoy("native", desk)
  const { process } = await startNative({ machine, envoy, heartbeatMs: 25 })
  await clock.runUntil(clock.now() + 10_000)
  process.harness("has not written it")
  const word = envoy.library.give("m-1", raw)
  await until("Claude Code to hold the message", process.holds)
  process.refuses("saves")
  expect(await during(clock, "the Stop's answer", process.stop())).toEqual([])
  await clock.runUntil(clock.now() + AGENT_STREAM_INTERRUPT_ANSWER_MS)
  await settled()
  expect(machine.dispatch.replies).toEqual([])

  process.refuses("nothing")
  expect(await during(clock, "the withdrawal to be saved", word)).toBe("handled")

  const later = personMail({ id: QUESTION })
  machine.dispatch.stores(later)
  process.startTurn()
  process.harness("took it and lost its row")
  const laterWord = envoy.library.give("m-2", later)
  await until("Claude Code to hold the later message", process.holds)
  expect(await during(clock, "the later Stop's answer", process.stop())).toEqual([])
  expect(await during(clock, "the later message's end", laterWord)).toBe("handled")
  const repliesTo = (id: string): Replies =>
    machine.dispatch.replies.filter(({ path }) => path.includes(id))
  await until("the person to hear of the later message", () => repliesTo(QUESTION).length > 0)
  expect(machine.dispatch.replies).toEqual([...repliesTo(MESSAGE), ...repliesTo(QUESTION)])
  expect([repliesTo(MESSAGE), repliesTo(QUESTION)]).toMatchObject([
    [{ body: { attempt: 1, error: STOP_NOT_SAVED } }],
    [{ body: { attempt: 1, error: CLAUDE_STOP_NOT_KNOWN } }],
  ])
  expect(await machine.shown()).toBe(0)
})

test.each([
  { when: "after", isSaved: true },
  { when: "before", isSaved: false },
])("a silence has its end once, with a kill $when that end is saved", async ({ isSaved }) => {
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

  const endsSaved = async (): Promise<number> =>
    (await machine.notices()).filter((id) => id.startsWith("outage:over:")).length
  const saves = (ends: number): Promise<unknown> =>
    until("the end to be saved", async () => {
      await clock.runUntil(clock.now() + 5_000)
      return (await endsSaved()) === ends
    })
  const second = await start()
  if (!isSaved) second.process.refuses("saves")
  second.envoy.library.options.host.tellSession({ kind: "mail-answers" })
  await reaches("the agent to hear of its end", 2)
  if (isSaved) await saves(1)
  await second.process.kill()
  expect(await endsSaved()).toBe(isSaved ? 1 : 0)

  const third = await start()
  third.envoy.library.options.host.tellSession({ kind: "mail-answers" })
  expect(await third.envoy.library.give("m-1", agentMail("card-1"))).toBe("handled")
  await saves(1)
  expect(await lines()).toBe(3)

  third.envoy.library.options.host.tellSession({ kind: "mail-silent", since: clock.now() })
  await reaches("the agent to hear of the next silence", 4)
  await third.process.kill()
  const fourth = await start()
  fourth.envoy.library.options.host.tellSession({ kind: "mail-answers" })
  await saves(2)
  expect(await lines()).toBe(5)
})

test("a killed process ends though a call of its store waits for the lock of the records' file", async () => {
  const { envoy, machine, process } = await startNative()
  const { tries, free } = await process.lockRecords()
  void envoy.library.give("m-1", agentMail("card-1"))
  await until(
    "a call of the store to try the held lock again and again",
    () => tries.onRealClock > TRIES_OF_A_HELD_LOCK,
  )
  expect(tries.onFakeClock).toBe(0)
  const killed = process.kill()
  await turnsUntil("that call to wait on the fake clock", () => tries.onFakeClock > 0)
  await free()
  await killed
  const next = await startNative({ machine })
  expect(await next.envoy.library.give("m-1", agentMail("card-1"))).toBe("handled")
})

test.each([{ end: "stops" }, { end: "is left" }])(
  "a session that $end while a person's side questions wait for their records leaves Dispatch's count",
  async ({ end }) => {
    onTestFinished(() => setSystemTime())
    const counts: number[] = []
    const { fetch: passOn } = globalThis
    const answer = async (...[input, init]: Parameters<typeof fetch>): Promise<Response> => {
      const { pathname } = new URL(input instanceof Request ? input.url : input)
      if (init?.method !== "PATCH" || pathname !== `/api/v2/agents/${SESSION}`) {
        return await passOn(input, init)
      }
      counts.push(JSON.parse(String(init.body)).held_messages.count)
      const key = new Headers(init.headers).get("Idempotency-Key") ?? ""
      return Response.json({ outcome: "changed" }, { headers: { "Idempotency-Key": key } })
    }
    const reports = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(answer, { preconnect: passOn.preconnect }),
    )
    onTestFinished(() => reports.mockRestore())
    const machine = await new Machine().create()
    const first = personMail({ mode: "btw" })
    const second = personMail({ mode: "btw", id: QUESTION })
    machine.dispatch.stores(first)
    machine.dispatch.stores(second)
    const { envoy, process } = await startNative({ machine })
    await until("the start's report", () => counts.length > 0)
    const save = process.holdHandOverSave()
    void envoy.library.give("m-1", first).catch(() => undefined)
    await save.reached
    setSystemTime(new Date(Date.now() + HELD_REPORT_AFTER_MS))
    void envoy.library.give("m-2", second).catch(() => undefined)
    await until("the report of the held questions", () => (counts.at(-1) ?? 0) > 0)
    await settled()
    const reported = [...counts]
    setSystemTime(new Date(Date.now() + HELD_REPORT_GAP_MS))

    if (end === "stops") await process.session.shutdown()
    else await process.change(ELSEWHERE, "resume")
    await settled()
    expect(counts).toEqual(reported)
    save.letIn()
  },
)
