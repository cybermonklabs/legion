import { expect, spyOn, test } from "bun:test"
import { mkdir, stat, utimes, writeFile } from "node:fs/promises"
import { dirname } from "node:path"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { startChannelSession } from "../src/envoy-channel-server"
import {
  pruneStaleSessionRoles,
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  readChosenTitleSync,
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeChosenTitle,
} from "../src/session-state"
import { sessionTitle } from "../src/session-title"
import { noMod, sessionOptions, useScratchState, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"

isolatePaneEnvironment()

const scratchState = useScratchState()

async function opened(
  sessionID: string,
  stateDirectory: string,
  extra: Parameters<typeof sessionOptions>[2] = {},
) {
  const envoy = new StandInEnvoy()
  const identity = new SessionIdentity(sessionID, "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      native: envoy.options(claudeMailHarness(noMod())),
      heartbeatMs: 25,
      ...extra,
    }),
  )
  const pathOf = (id: string): Promise<void> =>
    waitFor(
      async () => envoy.libraries.some(({ options }) => options.session === id),
      `the path of ${id}`,
    )
  await pathOf(sessionID)
  return { envoy, identity, session, pathOf }
}

test("Envoy gets the session's title, and after a handoff the new id's title", async () => {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 778)
  await writeSessionHandoff(handoff, "ses_old")
  const stamped: string[] = []
  const { envoy, session, pathOf } = await opened("ses_old", stateDirectory, {
    handoffPid: 778,
    title: (sessionId) => `legion ${sessionId}`,
    stampTitle: (sessionId, title) => stamped.push(`${sessionId} ${title}`),
  })
  try {
    await writeSessionHandoff(handoff, "ses_new")
    await pathOf("ses_new")
    await waitFor(async () => stamped.length > 1, "the new id's title to be stamped")
    expect(envoy.libraries.map(({ options }) => options.presence().title)).toEqual([
      "legion ses_old",
      "legion ses_new",
    ])
    expect(stamped).toEqual(["ses_old legion ses_old", "ses_new legion ses_new"])
  } finally {
    await session.shutdown()
  }
})

test("a name chosen after the server started is what Envoy and the stamp carry next", async () => {
  const stateDirectory = scratchState()
  const stamped: string[] = []
  const title = await sessionTitle({}, "/work/legion", {
    chosen: (sessionId) => readChosenTitleSync(sessionTitleFile(stateDirectory, sessionId)),
  })
  const { envoy, session } = await opened("ses_one", stateDirectory, {
    title,
    stampTitle: (sessionId, value) => stamped.push(`${sessionId} ${value}`),
  })
  try {
    const named = (): string | undefined => envoy.library.options.presence().title
    expect(named()).toBe("legion ses_one")
    await writeChosenTitle(sessionTitleFile(stateDirectory, "ses_one"), "review the listener")
    await waitFor(async () => stamped.length > 1, "the stamp of the chosen name")
    expect(named()).toBe("review the listener")
    expect(stamped).toEqual(["ses_one legion ses_one", "ses_one review the listener"])
  } finally {
    await session.shutdown()
  }
})

test("two channel servers under different Claude processes rebind independently", async () => {
  const stateDirectory = scratchState()
  await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1001), "ses_a")
  await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1002), "ses_b")
  const a = await opened("ses_a", stateDirectory, { handoffPid: 1001 })
  let beats = 0
  const b = await opened("ses_b", stateDirectory, {
    handoffPid: 1002,
    title: (sessionId) => {
      beats += 1
      return sessionId
    },
  })
  try {
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1001), "ses_a2")
    await a.pathOf("ses_a2")
    const before = beats
    await waitFor(async () => beats > before + 1, "two heartbeats of the other server")
    expect([a.identity.id, b.identity.id]).toEqual(["ses_a2", "ses_b"])
    expect(b.envoy.libraries.map(({ isClosed }) => isClosed)).toEqual([false])
  } finally {
    await a.session.shutdown()
    await b.session.shutdown()
  }
})

test("adopts a handed-off session id when the hook writes it, without waiting for a heartbeat", async () => {
  const stateDirectory = scratchState()
  const { identity, session } = await opened("ses_old", stateDirectory, {
    heartbeatMs: 60_000,
    handoffPid: 781,
  })
  try {
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, 781), "ses_new")
    await waitFor(async () => identity.id === "ses_new", "identity to follow the handoff file")
  } finally {
    await session.shutdown()
  }
})

test("a heartbeat that confirms this session as holder refreshes the role record the age sweep reads", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await writePersistedRole(roleFile, { session_id: "ses_claude", role: "reviewer" })
  const { session } = await opened("ses_claude", stateDirectory, { clientInstanceID: "this process" })
  try {
    await waitFor(async () => session.role() === "held", "the session to hold its role")
    const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(roleFile, past, past)
    await waitFor(
      async () => (await stat(roleFile)).mtimeMs > Date.now() - STATE_FILE_MAX_AGE_MS,
      `a heartbeat rewriting ${roleFile}`,
    )
    await session.shutdown()
    await pruneStaleSessionRoles(stateDirectory, "ses_other")
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: "this process",
    })
  } finally {
    await session.shutdown()
  }
})

test("a role file whose bytes are not JSON starts the session without the role, and says so naming the file", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, '{"session_id":"ses_claude","ro')
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  let beats = 0
  try {
    const { envoy, session } = await opened("ses_claude", stateDirectory, {
      title: (sessionId) => {
        beats += 1
        return sessionId
      },
    })
    try {
      const atStart = beats
      await waitFor(async () => beats > atStart + 5, "five heartbeats after startup")
      expect(envoy.library.wanted).toEqual([])
      expect(written.filter((line) => line.includes(roleFile))).toEqual([
        expect.stringContaining("the session starts without a role"),
      ])
    } finally {
      await session.shutdown()
    }
  } finally {
    stderr.mockRestore()
  }
})
