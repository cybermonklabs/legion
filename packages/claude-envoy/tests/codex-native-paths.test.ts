import { expect, test } from "bun:test"
import { join } from "node:path"
import { wssServers } from "@legion/envoy-client/test/path-token"
import { THREAD } from "./codex-native-session"
import {
  codexConversations,
  PLUGIN_ENTRY,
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
const MESSAGE = { session_id: "ses_peer", message: "from a session that receives nothing" }

const pathsNamed = (requests: readonly TokenRequest[]): readonly string[] => [
  ...new Set(requests.flatMap(({ paths }) => paths ?? [])),
]

test.each([
  { who: "a session", session: THREAD, options: {} },
  { who: "a pod's session", session: POD_SESSION, options: { podSession: POD_SESSION } },
] as const)("where the answer names the old path, $who of the plugin's own program starts nothing, says once what to do, and still sends", async (row) => {
  const run = open(THREAD, { ...row.options, brokerSays: "legacy" })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { entry: PLUGIN_ENTRY, preload: NATIVE_MODULES })
  await run.until("the line to wait for the hook", () => run.waiting() > 0)
  const told = await run.postToolUse()
  expect(told.split(`envoy-admin session move ${row.session} --to native`)).toHaveLength(2)
  await run.callTool("envoy_send", MESSAGE)
  expect(run.sends).toEqual([{ from: row.session, to: "ses_peer", message: MESSAGE.message }])
  expect(pathsNamed(run.tokenRequests)).toEqual(["native"])
  expect(run.hub.connects).toEqual([])
  expect(run.logs("native module mail-open.ts")).toBe(false)
})

test("where the answer names the native path, the plugin's own program loads the library and dials only that path's server", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  try {
    const run = open(THREAD)
    const env = { ENVOY_NATIVE_NATS_URL: native.url }
    await run.start(run.rollout({ made: 1 }), { entry: PLUGIN_ENTRY, env, preload: NATIVE_MODULES })
    await run.until(
      "the library to load and to dial the native path's server",
      () => run.logs("native module mail-open.ts") && native.connects.length > 0,
    )
    expect(pathsNamed(run.tokenRequests)).toEqual(["native"])
    expect(run.hub.connects).toEqual([])
  } finally {
    native.stopNow()
  }
})

test("in the plugin's own standby each thread asks for itself, and the native path's server sees only the tokens of the thread that is there", async () => {
  const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
  stops.push(() => native.stopNow())
  const trades: TokenRequest[] = []
  const paths = { nativeUrl: native.url, onNative: A, trades }
  const codex = await startSharedAppServer(0, { keepAppRunning: true, paths })
  await codex.record(A, "alpha")
  await codex.record(B, "beta")
  codex.spawnStandby()
  const tokensOf = (thread: string): readonly unknown[] =>
    trades
      .filter(({ session, paths }) => session === thread && paths !== null)
      .map(({ token }) => token)
  await codex.until(
    "thread A to dial the native path's server, and thread B to ask for its path",
    () => native.connects.length > 0 && tokensOf(B).length > 0,
  )
  expect(pathsNamed(trades)).toEqual(["native"])
  const shown = native.connects.map((frame) => frame["auth_token"])
  expect(tokensOf(A)).toEqual(expect.arrayContaining(shown))
  expect(codex.hub.connects).toEqual([])
})

test("without a server for the native path, the plugin's own program asks for no path, names the setting, and still sends", async () => {
  const run = open(THREAD)
  await run.start(run.rollout({ made: 1 }), {
    entry: PLUGIN_ENTRY,
    env: NO_NATIVE_SERVER,
    preload: NATIVE_MODULES,
  })
  await run.callTool("envoy_send", MESSAGE)
  const { error } = await run.askServer("envoy_subscribe", { topics: [TEAM_TOPIC] })
  expect(error?.message).toContain("ENVOY_NATIVE_NATS_URL")
  expect(run.sends).toHaveLength(1)
  expect(pathsNamed(run.tokenRequests)).toEqual([])
  expect(run.hub.connects).toEqual([])
  expect(run.logs("native module mail-open.ts")).toBe(false)
})

test("a server whose dials are all refused still ends with its terminal", async () => {
  const run = open(THREAD)
  const env = { ENVOY_NATIVE_NATS_URL: "nats://127.0.0.1:1" }
  await run.start(run.rollout({ made: 1 }), { entry: PLUGIN_ENTRY, env })
  await run.until("the session to ask for its path", () => pathsNamed(run.tokenRequests).length > 0)
  await run.end()
  expect(run.logs("channel server failed")).toBe(false)
})

test("the native path dials each wss server of its setting, and no other server", async () => {
  const native = wssServers()
  try {
    const run = open(THREAD)
    const env = { ENVOY_NATIVE_NATS_URL: native.setting }
    await run.start(run.rollout({ made: 1 }), { env })
    await run.until("a dial of each native server", native.areDialled)
    expect(run.hub.connects).toEqual([])
  } finally {
    native.stop()
  }
})

test("a Codex that Legion starts asks for no path, names Envoy's own program, and still sends", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { entry: PLUGIN_ENTRY, env: run.startedByLegion(journal) })
  await run.callTool("envoy_send", MESSAGE)
  expect(run.logs("envoy-agent")).toBe(true)
  const { error } = await run.askServer("envoy_subscribe", { topics: [TEAM_TOPIC] })
  expect(error?.message).toContain("envoy-agent")
  expect(run.sends).toHaveLength(1)
  expect(pathsNamed(run.tokenRequests)).toEqual([])
  expect(run.hub.connects).toEqual([])
})

test("a follow made before the list came holds at the next start, and a taken back one not", async () => {
  const run = open(THREAD, { follows: [TEAM_TOPIC] })
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  expect(await run.native.call("wholeList", THREAD)).toBe("not-known")
  await run.callTool("envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC, TEAM_TOPIC] })
  await run.callTool("envoy_unsubscribe", { topics: [TEAM_TOPIC] })
  await run.kill()
  await run.start(journal)
  expect(await run.listed()).toEqual([ISSUE_MESSAGE_TOPIC])
})

test("a topic that the agent named itself stays when it ends the wider form after a restart", async () => {
  const wide = `${TEAM_TOPIC}.>`
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.callTool("envoy_subscribe", { topics: [wide] })
  await run.callTool("envoy_subscribe", { topics: [TEAM_TOPIC] })
  await run.kill()
  await run.start(journal)
  const { content } = await run.callTool("envoy_unsubscribe", { topics: [wide] })
  expect(JSON.parse(content[0]?.text ?? "")).toEqual({ removed: [wide], kept: [] })
})
