import { expect, test } from "bun:test"
import { join } from "node:path"
import { wssServers } from "@legion/envoy-client/test/path-token"
import {
  moveToNative,
  moveToRelay,
  NATIVE,
  type NativeRun,
  runNext,
  startWithTurn,
  THREAD,
} from "./codex-native-session"
import {
  codexConversations,
  hookContextRow,
  type Rollout,
  type TokenRequest,
  turnStarted,
} from "./codex-record-fixture"
import { A, B, POD_SESSION, sharedCodexFixture } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"

const open = codexConversations()
const { startSharedAppServer, stops } = sharedCodexFixture()

const TEAM_TOPIC = "notifications.team.platform.all"
const NO_NATIVE_SERVER = { ENVOY_NATIVE_NATS_URL: "" }
const NATIVE_MODULES = join(import.meta.dir, "native-modules-preload.ts")

const pathsNamed = (requests: readonly TokenRequest[]): readonly string[] => [
  ...new Set(requests.flatMap(({ paths }) => paths ?? [])),
]

async function showsOnRelay(run: NativeRun, journal: Rollout): Promise<void> {
  const sent = run.send(run.mail("evt-1", "card-1"))
  await runNext(run, journal)
  await run.until("the relay's answer", () => sent.answers().includes("done"))
}

test.each([
  { who: "a session", options: {} },
  { who: "a pod's session", options: { podSession: POD_SESSION } },
] as const)(
  "with a server for the native path, $who of the plugin's own program names both paths, and takes its mail from the relay where the answer says so",
  async (row) => {
    const run = open(THREAD, { ...row.options, signsIn: true, brokerSays: "legacy" })
    const journal = run.rollout({ made: 1 })
    await run.start(journal, { preload: NATIVE_MODULES })
    await showsOnRelay(run, journal)
    expect(await Promise.all(run.signatures)).toContain(true)
    expect(pathsNamed(run.tokenRequests)).toEqual(["legacy native"])
    expect(run.logs("native module clock.ts")).toBe(true)
    expect(run.timesLogged("native module ")).toBe(1)
  },
)

test("where the answer names the native path, the plugin's own program loads the library and dials only that path's server", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  try {
    const run = open(THREAD, { signsIn: true, brokerSays: "native" })
    const env = { ENVOY_NATIVE_NATS_URL: native.url }
    await run.start(run.rollout({ made: 1 }), { env, preload: NATIVE_MODULES })
    await run.until(
      "the library to load and to dial the native path's server",
      () => run.logs("native module mail-open.ts") && native.connects.length > 0,
    )
    expect(pathsNamed(run.tokenRequests)).toEqual(["legacy native"])
    expect([run.hubTokens(), run.registrations]).toEqual([[], []])
  } finally {
    native.stopNow()
  }
})

test("in the plugin's own standby each thread names both paths for itself, and each path's server sees only the tokens of the thread that is there", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  stops.push(() => native.stopNow())
  const trades: TokenRequest[] = []
  const paths = { nativeUrl: native.url, onNative: A, trades }
  const codex = await startSharedAppServer(0, { keepAppRunning: true, paths })
  await codex.record(A, "alpha")
  await codex.record(B, "beta")
  codex.spawnStandby()
  await codex.until(
    "thread A to dial the native path's server, and the relay of thread B to open",
    () => native.connects.length > 0 && codex.live(B),
  )
  expect(pathsNamed(trades)).toEqual(["legacy native"])
  const tokensOf = (thread: string): readonly unknown[] =>
    trades
      .filter(({ session, paths }) => session === thread && paths !== null)
      .map(({ token }) => token)
  const shownTo = (server: FakeNatsServer): readonly unknown[] =>
    server.connects.map((frame) => frame["auth_token"])
  expect(tokensOf(A)).toEqual(expect.arrayContaining([...shownTo(native)]))
  expect(tokensOf(B)).toEqual(expect.arrayContaining([...shownTo(codex.hub)]))
  expect(codex.registrations.map(({ session }) => session)).not.toContain(A)
})

test("without a server for the native path, the plugin's own program names only the relay, in one trade, and loads nothing of the native path", async () => {
  const run = open(THREAD, { signsIn: true, brokerSays: "legacy" })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { env: NO_NATIVE_SERVER, preload: NATIVE_MODULES })
  await showsOnRelay(run, journal)
  expect(run.tokenRequests.map(({ paths }) => paths)).toEqual(["legacy"])
  expect(run.logs("native module clock.ts")).toBe(true)
  expect(run.timesLogged("native module ")).toBe(1)
})

test("without one, a thread that was on the native path and whose answer names the relay with the number 0 hears that messages may be missing, at each start until a hook took the line", async () => {
  const run = open(THREAD, { signsIn: true, brokerSays: "legacy", brokerPlace: 0 })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  await run.until("the native path to open", () => run.native.hasOpened(THREAD))
  await run.kill()
  await run.start(journal, { env: NO_NATIVE_SERVER })
  await run.until("the line to wait for a hook", () => run.waiting() === 1)
  await run.kill()
  await run.start(journal, { env: NO_NATIVE_SERVER })
  await run.until("the line to wait for a hook again", () => run.waiting() === 1)
  journal.append(turnStarted)
  const words = await run.postToolUse()
  expect(words).toContain("may be missing")
  journal.append(hookContextRow(words))
  await run.until("the number to be saved", () =>
    run.recordRows().some(({ payload }) => payload.pathAnswer?.place === 0),
  )
  await run.until("the line to count as shown", () =>
    run.recordRows().some(({ kind }) => kind === "notice-shown"),
  )
  await run.kill()
  await run.start(journal, { env: NO_NATIVE_SERVER })
  await run.until("the relay to serve the session again", () => run.subscribed())
  expect(run.waiting()).toBe(0)
})

test("where an answer names the native path and no server for it is set, neither path starts and Codex hears once why", async () => {
  const run = open(THREAD, { signsIn: true, brokerSays: "native" })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { env: NO_NATIVE_SERVER })
  await run.until("the line to wait for the hook", () => run.waiting() > 0)
  const told = await run.postToolUse()
  expect(told.split("ENVOY_NATIVE_NATS_URL")).toHaveLength(2)
  const { error } = await run.askServer("envoy_whoami", {})
  expect(error?.message).toContain("ENVOY_NATIVE_NATS_URL")
  expect(run.tokenRequests.map(({ paths }) => paths)).toEqual(["legacy"])
  expect([run.hubTokens(), run.registrations]).toEqual([[], []])
})

test("each path dials only the servers of its own setting", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  try {
    const run = open(THREAD, { signsIn: true })
    const env = { ENVOY_NATIVE_NATS_URL: native.url }
    await run.start(run.rollout({ made: 1 }), { env, native: NATIVE })
    await run.until("the native path's dial", () => native.connects.length > 0)
    expect(run.hubTokens()).toEqual([])
    const dials = native.connects.length
    await moveToRelay(run)
    expect(run.hubTokens()).not.toEqual([])
    expect(native.connects).toHaveLength(dials)
  } finally {
    native.stopNow()
  }
})

test("the native path dials each wss server of its setting, and the relay none of them", async () => {
  const native = wssServers()
  try {
    const run = open(THREAD, { signsIn: true })
    const env = { ENVOY_NATIVE_NATS_URL: native.setting }
    await run.start(run.rollout({ made: 1 }), { env, native: NATIVE })
    await run.until("a dial of each native server", native.areDialled)
    expect(run.hubTokens()).toEqual([])
    await moveToRelay(run)
    expect(run.hubTokens()).not.toEqual([])
  } finally {
    native.stop()
  }
})

test.each([
  { how: "with", server: {} },
  { how: "without", server: NO_NATIVE_SERVER },
] as const)(
  "a session that Legion starts names no path and stays on the relay, $how a server for the native path",
  async (row) => {
    const run = open(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    const env = { ...run.managedRole(journal), ...row.server, NATS_AUTH: "broker" }
    await run.start(journal, { env })
    expect(run.subscribed()).toBe(true)
    expect(await Promise.all(run.signatures)).toContain(true)
    expect(pathsNamed(run.tokenRequests)).toEqual([])
  },
)

test.each([
  { how: "after a stop", options: { native: { path: "legacy" } } },
  { how: "without a server for the native path", options: { env: NO_NATIVE_SERVER } },
] as const)(
  "a follow made before the list came goes to the relay, a taken back one not, $how",
  async (row) => {
    const run = open(THREAD, { signsIn: true, follows: [TEAM_TOPIC] })
    const journal = run.rollout({ made: 1 })
    await run.start(journal, { native: NATIVE })
    expect(await run.native.call("wholeList", THREAD)).toBe("not-known")
    await run.callTool("envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC, TEAM_TOPIC] })
    await run.callTool("envoy_unsubscribe", { topics: [TEAM_TOPIC] })
    await run.kill()
    await run.start(journal, row.options)
    expect(run.firstRegistration()?.topics).toContain(ISSUE_MESSAGE_TOPIC)
    expect(run.registrations.flatMap(({ topics }) => topics)).not.toContain(TEAM_TOPIC)
  },
)

test("a topic that the agent named itself stays when it ends the wider form after a restart", async () => {
  const wide = `${TEAM_TOPIC}.>`
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  await run.callTool("envoy_subscribe", { topics: [wide] })
  await run.callTool("envoy_subscribe", { topics: [TEAM_TOPIC] })
  await run.kill()
  await run.start(journal, { native: NATIVE })
  const { content } = await run.callTool("envoy_unsubscribe", { topics: [wide] })
  expect(JSON.parse(content[0]?.text ?? "")).toEqual({ removed: [wide], kept: [] })
})

test.each([
  { how: "in one program", isStopped: false },
  { how: "with a stop at both moves", isStopped: true },
])("one list of topics goes from the native path to the relay and back, $how", async (row) => {
  const { run, journal } = await startWithTurn(open(THREAD, { signsIn: true }))
  await run.callTool("envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  const asked = (await run.native.look()).libraries.flatMap(({ changes }) => changes)
  expect(asked.map(({ topic, kind }) => [topic, kind])).toEqual([[ISSUE_MESSAGE_TOPIC, "follow"]])
  expect(run.registrations).toEqual([])

  if (row.isStopped) {
    await run.kill()
    await run.start(journal, { native: { path: "legacy" } })
  } else await moveToRelay(run)
  await run.until("the listener to hold the topic", () =>
    run.registrations.some(({ topics }) => topics.includes(ISSUE_MESSAGE_TOPIC)),
  )
  await run.callTool("envoy_unsubscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
  await run.callTool("envoy_subscribe", { topics: [TEAM_TOPIC] })

  if (row.isStopped) {
    await run.kill()
    await run.start(journal, { native: NATIVE })
  } else await moveToNative(run)
  const { libraries } = await run.native.look()
  expect(libraries.at(-1)?.startChanges).toEqual([])
  expect(await run.native.call("wholeList", THREAD)).toMatchObject([
    { topic: TEAM_TOPIC, kind: "follow" },
  ])
})
