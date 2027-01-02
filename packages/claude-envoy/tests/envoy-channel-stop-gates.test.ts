import { expect, spyOn, test } from "bun:test"
import * as fsPromises from "node:fs/promises"
import { mkdir } from "node:fs/promises"
import { dirname } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import { LIVE_VIEW_READ_FAILED } from "../src/agent-stream-runner"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { startChannelSession } from "../src/envoy-channel-server"
import { inboundOffChannelSession } from "../src/envoy-off"
import {
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  deliveryRaw,
  noMod,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { startNative, tool } from "./native-session"
import { openedFor, ROW_TIMEOUT_MS, startNativeServer, startSessionMod } from "./native-server"
import { isolatePaneEnvironment } from "./pane-environment"
import { reportReleaseFailures, rowReleases } from "./row-release"
import { StandInEnvoy } from "./stand-in-envoy"

const releases = rowReleases()
isolatePaneEnvironment()

const scratchState = useScratchState()
reportReleaseFailures(releases)

function held(): { readonly promise: Promise<void>; readonly resolve: () => void } {
  return Promise.withResolvers<void>()
}

const TOPIC = "notifications.team.stop-gates"

async function followingSession() {
  const run = await startNative()
  await tool(run, "envoy_subscribe", { topics: [TOPIC] })
  const { library } = run.envoy
  expect(library.followed().has(TOPIC)).toBe(true)
  return { channel: run.process.session, library }
}

test("unfollow once the stop has begun is refused and takes nothing off Envoy's list", async () => {
  const { channel, library } = await followingSession()
  const stopping = channel.shutdown()

  await expect(channel.unfollow([TOPIC])).rejects.toThrow(
    "this session is stopping, so it unsubscribes nothing",
  )
  await stopping

  expect(library.changes.filter(({ kind }) => kind === "unfollow")).toEqual([])
})

test("control: unfollow with no stop begun drops the topic and takes it off Envoy's list", async () => {
  const { channel, library } = await followingSession()

  const { removed } = await channel.unfollow([TOPIC])

  expect(removed).toContain(TOPIC)
  await until("Envoy to be asked", () => !library.followed().has(TOPIC))
})

async function roleRestore(stopAtRemoval: boolean) {
  const stateDirectory = scratchState()
  const booting = new AbortController()
  const options = sessionOptions(new SessionIdentity("ses_old", "/tmp"), stateDirectory, {
    heartbeatMs: 25,
    handoffPid: 881,
    startSignal: booting.signal,
  })
  const oldRecord = roleStateFile(stateDirectory, "ses_old")
  await mkdir(dirname(oldRecord), { recursive: true })
  await writePersistedRole(oldRecord, {
    session_id: "ses_old",
    role: "reviewer",
    client_instance_id: options.clientInstanceID,
  })
  const handoff = sessionHandoffFile(stateDirectory, 881)
  await writeSessionHandoff(handoff, "ses_old")
  const realRm = fsPromises.rm
  const removing = held()
  const remove = spyOn(fsPromises, "rm").mockImplementation(async (path, rmOptions) => {
    if (String(path) === oldRecord) {
      if (stopAtRemoval) booting.abort()
      removing.resolve()
    }
    return realRm(path, rmOptions)
  })
  const channel = await startChannelSession(options)
  return {
    booting,
    channel,
    removing: removing.promise,
    newRecord: roleStateFile(stateDirectory, "ses_new"),
    clear: () => writeSessionHandoff(handoff, "ses_new"),
    restore: () => remove.mockRestore(),
  }
}

test("a role restore keeps the role in the new record where a stop overtakes the removal of the old one", async () => {
  const run = await roleRestore(true)
  try {
    await run.clear()
    await run.removing
    await run.channel.shutdown()
    await settled()

    expect(await readPersistedRole(run.newRecord)).toMatchObject({
      session_id: "ses_new",
      role: "reviewer",
    })
  } finally {
    run.restore()
    run.booting.abort()
    await run.channel.shutdown()
  }
})

test("control: a role restore with no stop begun writes the new id's record", async () => {
  const run = await roleRestore(false)
  try {
    await run.clear()
    await run.removing
    await waitFor(
      async () => (await readPersistedRole(run.newRecord)) !== undefined,
      "the new id's role record",
    )

    expect(await readPersistedRole(run.newRecord)).toMatchObject({
      session_id: "ses_new",
      role: "reviewer",
    })
  } finally {
    run.restore()
    run.booting.abort()
    await run.channel.shutdown()
  }
})

async function startWithForeignRecord(session: string, stopAtOpening: boolean) {
  const stateDirectory = scratchState()
  const record = roleStateFile(stateDirectory, session)
  await mkdir(dirname(record), { recursive: true })
  const written = { session_id: session, role: "reviewer", client_instance_id: "another-process" }
  await writePersistedRole(record, written)
  const booting = new AbortController()
  const envoy = new StandInEnvoy()
  const options = sessionOptions(new SessionIdentity(session, "/tmp"), stateDirectory, {
    native: {
      ...envoy.options(claudeMailHarness(noMod())),
      deliveryModes() {
        if (stopAtOpening) booting.abort()
        return envoy.modes
      },
    },
    startSignal: booting.signal,
  })
  const channel = await startChannelSession(options)
  return {
    record,
    written,
    ours: { ...written, client_instance_id: options.clientInstanceID },
    envoy,
    channel,
  }
}

test("a stop that begins as the session opens its path claims nothing and writes no role record", async () => {
  const { record, written, envoy, channel } = await startWithForeignRecord(
    "ses_stopped_while_starting",
    true,
  )
  try {
    await channel.shutdown()
    expect(envoy.libraries.flatMap(({ wanted }) => wanted)).toEqual([])
    expect(await readPersistedRole(record)).toEqual(written)
  } finally {
    await channel.shutdown()
  }
})

test("control: a start with no stop begun opens its path, claims the record's role back and writes the record", async () => {
  const session = "ses_started_no_stop"
  const { record, ours, envoy, channel } = await startWithForeignRecord(session, false)
  try {
    await waitFor(
      async () => (await readPersistedRole(record))?.client_instance_id === ours.client_instance_id,
      "the record this process holds",
    )

    expect(envoy.library.wanted.map(({ role }) => role)).toEqual(["reviewer"])
    expect(await readPersistedRole(record)).toEqual(ours)
  } finally {
    await channel.shutdown()
  }
})

function stderrWrites(): { readonly written: string[]; readonly restore: () => void } {
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  return { written, restore: () => stderr.mockRestore() }
}

test.each([
  ["with no stop begun", 1],
  ["once the stop has begun", 0],
] as const)(
  "a message whose write fails %s is named on stderr %i times",
  async (when, times) => {
    const booting = new AbortController()
    const writing = held()
    const failing = held()
    const envoy = new StandInEnvoy()
    const channel = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
        native: envoy.options(claudeMailHarness(noMod())),
        notifier: {
          notification: async () => {
            writing.resolve()
            await failing.promise
            throw new Error("the bridge did not take the message")
          },
        },
        startSignal: booting.signal,
      }),
    )
    const stderr = stderrWrites()
    const named = () =>
      stderr.written.filter((line) => line.includes("the bridge did not take the message"))
    try {
      await until("the native path to open", () => envoy.libraries.length > 0)
      const word = envoy.library.give("m-1", deliveryRaw)
      await waitSettled("the message reaching the failing notifier", writing.promise)
      if (when === "once the stop has begun") booting.abort()
      failing.resolve()
      expect(await word).toBe("not-now")

      expect(named()).toHaveLength(times)
    } finally {
      stderr.restore()
      await channel.shutdown()
    }
  },
)

test("inbound-off: an unsubscribe names the role as kept only in the session that took it", async () => {
  const identity = new SessionIdentity("ses_inbound_off", "/tmp")
  const session = inboundOffChannelSession({
    identity,
    stateDirectory: scratchState(),
    why: "no NATS server is configured",
    client: recordingClient([]),
    stopping: () => false,
  })
  const [first, next] = [identity.id, "ses_next_thread"]
  const role = "notifications.role.reviewer"
  await session.rememberRole("reviewer")
  expect(await session.unfollow(undefined)).toEqual({
    removed: [],
    kept: [legacyAgentSubject(first), role],
  })

  identity.set(next)
  expect(await session.unfollow(undefined)).toEqual({
    removed: [],
    kept: [legacyAgentSubject(next)],
  })
  expect(await session.unfollow([role])).toEqual({ removed: [], kept: [] })
})

test("the live view's reads the stop's close of the mod link ends say nothing on stderr", async () => {
  useRowGuard(ROW_TIMEOUT_MS)
  const sessionId = "ses_view_at_stop"
  const run = await startNativeServer({
    host: "claude",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
    releases,
  })
  const never = new Promise<never>(() => undefined)
  const mod = await startSessionMod(run, sessionId, {
    answers: { "session.model": () => never, "command.list": () => never },
  })
  releases.push(mod.stop)
  await openedFor(run, sessionId)
  await mod.send({ kind: "turn-start", turnId: "turn-at-stop" })
  await waitFor(
    async () => mod.madeOf("session.model").length > 0,
    "the live view's read of the model on the wire",
    run.state,
  )

  run.server.kill("SIGTERM")
  await run.server.exited
  await run.stderrEnded

  expect(run.stderr()).not.toContain(LIVE_VIEW_READ_FAILED)
}, 600_000)

test("control: a live view read that fails with no stop begun says so on stderr", async () => {
  useRowGuard(ROW_TIMEOUT_MS)
  const sessionId = "ses_view_no_stop"
  const run = await startNativeServer({
    host: "claude",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
    releases,
  })
  const mod = await startSessionMod(run, sessionId, {
    answers: {
      "session.model": () => Promise.reject(new Error("the session's model is unreadable")),
    },
  })
  releases.push(mod.stop)
  await openedFor(run, sessionId)
  await mod.send({ kind: "turn-start", turnId: "turn-no-stop" })
  await waitFor(
    async () => run.stderr().includes(LIVE_VIEW_READ_FAILED),
    "the live view's warning on stderr",
    run.state,
  )

  expect(run.stderr()).toContain(`envoy-channel: ${LIVE_VIEW_READ_FAILED}model — `)
}, 600_000)
