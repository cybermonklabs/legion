import { afterEach, expect, spyOn, test } from "bun:test"
import { writeFileSync } from "node:fs"
import * as path from "node:path"
import { UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts"
import { readEnvoyConfig } from "@legion/envoy-client/envoy-config"
import { type EnvoyEnvironment, envoySettings } from "@legion/envoy-client/envoy-settings"
import {
  type RelaySocketStandIn,
  standInDeliverSubject,
  startRelaySocketStandIn,
} from "@legion/envoy-client/test/relay-socket-stand-in"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModEvent } from "../hooks/mod-protocol"
import { startAgentStream } from "../src/agent-stream-runner"
import { channelReopener, dialChannelInbound } from "../src/channel-connection"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { startChannelSession } from "../src/envoy-channel-server"
import type { ModLink } from "../src/mod-link"
import { SessionIdentity } from "../src/session-identity"
import { gatedStderr } from "../src/stop-gates"
import {
  FakeNotifier,
  noInterest,
  recordingClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()

const SESSION = "0c3b6f6e-0000-4000-8000-0000000000aa"
const tempDir = temporaryDirectories("channel-relay")
const started: (() => unknown)[] = []
afterEach(async () => {
  for (const stop of started.splice(0).reverse()) await stop()
})

function quietLink(): ModLink {
  const ended = Promise.withResolvers<void>()
  return {
    close: async () => ended.resolve(),
    connected: () => false,
    events: (async function* (): AsyncGenerator<ModEvent> {
      await ended.promise
      yield* []
    })(),
    onSessionId: () => undefined,
    onConnected: () => undefined,
    request: () => Promise.reject(new Error("no mod")),
    sessionId: () => SESSION,
    socketPath: "/scratch/claude-envoy-relay-test.sock",
  }
}

async function relaySettings(server: RelaySocketStandIn) {
  const dir = tempDir()
  const tokenFile = path.join(dir, "token")
  writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`)
  const env: EnvoyEnvironment = {
    HOME: dir,
    ENVOY_URL: server.url,
    ENVOY_INBOUND: "listener",
    AGENT_SECRETS_URL: server.url,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  }
  const settings = await envoySettings(
    env,
    await readEnvoyConfig(path.join(dir, "envoy.json"), env, { cwd: dir }),
    { session: () => SESSION },
  )
  if (!settings.enabled) throw new Error(`Envoy is off: ${settings.error ?? settings.notice}`)
  return settings
}

test("a relay socket session dials the socket, and neither live view takes a subject on it", async () => {
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  const warnings: string[] = []
  const warn = (text: string): void => void warnings.push(text)
  const dialled = await dialChannelInbound(
    inbound,
    settings.url,
    () => SESSION,
    "claude-envoy-channel-test",
    warn,
    undefined,
    AbortSignal.timeout(10_000),
  )
  started.push(() => dialled.connection.close())
  expect(dialled.liveView).toBe(false)
  expect(server.upgrades.map((upgrade) => [upgrade.session, upgrade.status])).toEqual([
    [SESSION, 101],
  ])

  const claude = startAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: dialled.connection,
    followsSessionId: false,
    link: quietLink(),
    liveView: dialled.liveView,
    sessionId: SESSION,
    warn,
  })
  started.push(() => claude.stop())
  const codex = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: dialled.connection,
    liveView: dialled.liveView,
    sessionId: SESSION,
    warn,
  })
  started.push(() => codex.stop())
  dialled.connection.subscribe(standInDeliverSubject(SESSION))
  await dialled.connection.flush()

  if (server.refusedSubs.length > 0) {
    throw new Error(
      `the stand-in refused these subscribes: ${server.refusedSubs.map((sub) => sub.subject).join(", ")}`,
    )
  }
  expect(server.subs).toEqual([{ session: SESSION, subject: standInDeliverSubject(SESSION) }])
})

// If this test fails because it is brittle, delete it.
test("trades refused before the session starts are said on stderr once, and the socket opens once one succeeds", async () => {
  useRowGuard(30_000)
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  if (!("relaySetting" in inbound)) throw new Error("inbound is not the relay socket")
  let refusals = 2
  const credential = inbound.relayCredential
  const refusing = {
    ...inbound,
    relayCredential: {
      ...credential,
      headers: (...args: Parameters<typeof credential.headers>) => {
        if (refusals > 0) {
          refusals -= 1
          return Promise.reject(new Error("the secrets broker refused the trade (fixture)"))
        }
        return credential.headers(...args)
      },
    },
  }
  const warnings: string[] = []
  const dialled = await dialChannelInbound(
    refusing,
    settings.url,
    () => SESSION,
    "claude-envoy-channel-test",
    (text) => void warnings.push(text),
    undefined,
    AbortSignal.timeout(15_000),
  )
  started.push(() => dialled.connection.close())
  expect(refusals).toBe(0)
  expect(warnings.filter((line) => line.includes("has no token"))).toEqual([
    "this session's relay socket has no token: the secrets broker refused the trade (fixture); the session starts once a trade succeeds",
  ])
}, 30_000)

// If this test fails because it is brittle, delete it.
test("a relay socket dialled with the session's stop reading opens no socket again once the stop has begun", async () => {
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  let stopping = false
  const dialled = await dialChannelInbound(
    inbound,
    settings.url,
    () => SESSION,
    "claude-envoy-channel-test",
    () => undefined,
    undefined,
    AbortSignal.timeout(10_000),
    () => stopping,
  )
  started.push(() => dialled.connection.close())

  stopping = true
  server.close(1012, "listener_stopping")
  await waitFor(async () => dialled.connection.isClosed(), "the relay socket closed for good")

  expect(server.upgrades.map((upgrade) => [upgrade.session, upgrade.status])).toEqual([
    [SESSION, 101],
  ])
})

test("a reopened relay socket opens no socket again and writes nothing on stderr once the server's stop has begun", async () => {
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  let stopping = false
  const serverStderr = gatedStderr(() => stopping)
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  try {
    const reopen = channelReopener({
      inbound,
      listenerUrl: settings.url,
      session: () => SESSION,
      name: "claude-envoy-channel-test",
      signal: new AbortController().signal,
      stopping: () => stopping,
      warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
      swapKeeper: () => undefined,
      admitting: (follow) => follow,
      useConnection: () => undefined,
    })
    const reopened = await reopen(() => undefined)
    started.push(() => reopened.connection.close())

    server.close(1012, "listener_stopping")
    await waitFor(
      async () => server.upgrades.length === 2 && server.sockets(SESSION) === 1,
      "the relay socket opened again",
    )
    const beforeStop = written.filter((line) => line.startsWith("envoy-channel:"))
    expect(beforeStop).toContainEqual(
      expect.stringContaining(`the listener's relay socket for ${SESSION} closed (`),
    )

    stopping = true
    server.close(1012, "listener_stopping")
    await waitFor(async () => reopened.connection.isClosed(), "the relay socket closed for good")

    expect(server.upgrades).toHaveLength(2)
    expect(written.filter((line) => line.startsWith("envoy-channel:"))).toEqual(beforeStop)
  } finally {
    stderr.mockRestore()
  }
})

function notices(notifier: FakeNotifier, heading: string): string[] {
  return notifier.notifications
    .filter((written) => written.eventId === undefined && written.content.includes(heading))
    .map((written) => written.content)
}

test("a relay subject the listener refuses is told as an outage naming why, and the heartbeat takes it again", async () => {
  useRowGuard(30_000)
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  const dialled = await dialChannelInbound(
    inbound,
    settings.url,
    () => SESSION,
    "claude-envoy-channel-test",
    () => undefined,
    undefined,
    AbortSignal.timeout(10_000),
  )
  started.push(() => dialled.connection.close())
  const notifier = new FakeNotifier()
  const stderr: string[] = []
  const stderrSpy = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: dialled.connection,
      ...(dialled.reportOutagesTo === undefined
        ? {}
        : { reportOutagesTo: dialled.reportOutagesTo }),
      notifier,
      heartbeatMs: 50,
      client: recordingClient([], { subscribe: async (input) => noInterest(input.sessionID) }),
    }),
  )
  try {
    const relaySubject = standInDeliverSubject(SESSION)
    server.refuseOwnSubject = true
    server.close(1012, "listener_stopping")
    await waitFor(
      async () =>
        stderr.some((line) => line.includes("this session receives nothing")),
      "the outage told on stderr",
      () => JSON.stringify(stderr),
    )
    expect(
      stderr.find((line) => line.includes("this session receives nothing")),
    ).toContain(`the listener's relay socket refused the subject ${relaySubject} (subject_not_granted)`)
    const refusedOnce = server.refusedSubs.length
    await waitFor(
      async () => server.refusedSubs.length > refusedOnce,
      "the subject asked for again at a heartbeat",
    )
    server.refuseOwnSubject = false
    await waitFor(
      async () =>
        stderr.some((line) => line.includes("this session receives again")),
      "the restored outage told on stderr",
      () => JSON.stringify(stderr),
    )
    expect(server.subs.at(-1)).toEqual({ session: SESSION, subject: relaySubject })
    expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
    expect(notices(notifier, "Envoy inbound restored")).toEqual([])
  } finally {
    stderrSpy.mockRestore()
    await session.shutdown()
  }
}, 30_000)

test("a reopen of the relay socket takes the relay subject again and registers a new epoch", async () => {
  useRowGuard(30_000)
  const server = startRelaySocketStandIn()
  started.push(() => server.stop())
  const settings = await relaySettings(server)
  const { inbound } = settings
  if ("off" in inbound) throw new Error(`inbound is off: ${inbound.off}`)
  const dialled = await dialChannelInbound(
    inbound,
    settings.url,
    () => SESSION,
    "claude-envoy-channel-test",
    () => undefined,
    undefined,
    AbortSignal.timeout(10_000),
  )
  started.push(() => dialled.connection.close())
  const epochs: string[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: dialled.connection,
      ...(dialled.reportOutagesTo === undefined
        ? {}
        : { reportOutagesTo: dialled.reportOutagesTo }),
      client: recordingClient([], {
        subscribe: async (input) => {
          const epoch = input.delivery?.epoch
          if (epoch !== undefined && !epochs.includes(epoch)) epochs.push(epoch)
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    const relaySubject = standInDeliverSubject(SESSION)
    await waitFor(
      async () => epochs.length === 1 && server.subs.length > 0,
      "the first registration and subscription",
    )
    expect(server.subs).toEqual([{ session: SESSION, subject: relaySubject }])

    server.close(1012, "listener_stopping")
    await waitFor(
      async () => epochs.length === 2 && server.subs.length === 2,
      "the reopen's epoch and subscription",
    )
    expect(server.upgrades.filter((upgrade) => upgrade.status === 101)).toHaveLength(2)
    expect(server.subs).toEqual([
      { session: SESSION, subject: relaySubject },
      { session: SESSION, subject: relaySubject },
    ])
  } finally {
    await session.shutdown()
  }
}, 30_000)
