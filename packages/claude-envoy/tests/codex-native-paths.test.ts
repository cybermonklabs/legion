import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { wssServers } from "@legion/envoy-client/test/path-token"
import {
  cardTo,
  moveToNative,
  moveToRelay,
  NATIVE,
  type NativeRun,
  runNext,
  startWithTurn,
  THREAD,
} from "./codex-native-session"
import { codexConversations, type Rollout, turnStarted } from "./codex-record-fixture"
import { A, sharedCodexFixture } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"

const open = codexConversations()
const { startSharedAppServer } = sharedCodexFixture()

const TEAM_TOPIC = "notifications.team.platform.all"
const NO_NATIVE_SERVER = { ENVOY_NATIVE_NATS_URL: "" }

async function showsOnRelay(run: NativeRun, journal: Rollout): Promise<void> {
  const sent = run.send({
    subject: legacyAgentSubject(THREAD),
    payload: cardTo(THREAD, "card-1"),
  })
  await runNext(run, journal)
  await run.until("the relay's answer", () => sent.answers().includes("done"))
}

test("the plugin's own program names no path in its token requests, and takes its mail from the relay", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  expect(run.subscribed()).toBe(true)
  await showsOnRelay(run, journal)
  expect(await Promise.all(run.signatures)).toContain(true)
  const hubTokens = run.hubTokens()
  expect(run.tokenRequests.filter(({ token }) => hubTokens.includes(token))).not.toEqual([])
  expect(run.tokenRequests.filter(({ body }) => body.includes("envoy_paths"))).toEqual([])
})

test("the plugin's own standby names no path in its token requests, and opens the relay", async () => {
  const trades: URLSearchParams[] = []
  const codex = await startSharedAppServer(0, { keepAppRunning: true, trades })
  await codex.record(A, "alpha")
  codex.spawnStandby()
  await codex.until("the standby's relay for the thread to open", () => codex.live(A))
  expect(trades).not.toEqual([])
  expect(trades.filter((form) => form.has("envoy_paths"))).toEqual([])
})

test.each([
  { who: "that cannot take a queued message back", launch: { native: { path: "legacy" } } },
  {
    who: "without a server for the native path",
    launch: { env: NO_NATIVE_SERVER, native: { ...NATIVE, path: "legacy" } },
  },
] as const)("with the native path, a Codex $who names only the relay", async ({ launch }) => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, launch)
  await showsOnRelay(run, journal)
  const { libraries, requests } = await run.native.look()
  expect(requests).toEqual([{ session: THREAD, request: { paths: ["legacy"] } }])
  expect(libraries).toEqual([])
})

test("where an answer names the native path and no server for it is set, neither path starts and Codex hears once why", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { env: NO_NATIVE_SERVER, native: NATIVE })
  await run.until("the line to wait for the hook", () => run.waiting() > 0)
  const told = await run.postToolUse()
  expect(told.split("ENVOY_NATIVE_NATS_URL")).toHaveLength(2)
  const { libraries, requests } = await run.native.look()
  expect(requests).toEqual([{ session: THREAD, request: { paths: ["legacy"] } }])
  expect([libraries, run.hubTokens(), run.registrations]).toEqual([[], [], []])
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

test("a session that Legion starts stays on the relay in a program with the native path", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  const env = { ...run.managedRole(journal), NATS_AUTH: "broker" }
  await run.start(journal, { env, native: NATIVE })
  expect(run.subscribed()).toBe(true)
  expect(await Promise.all(run.signatures)).toContain(true)
  const { libraries, requests } = await run.native.look()
  expect([libraries, requests]).toEqual([[], []])
})

test.each([
  { how: "after a stop", options: { native: { ...NATIVE, path: "legacy" } } },
  { how: "in a program without the native path", options: {} },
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
    await run.start(journal, { native: { ...NATIVE, path: "legacy" } })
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
