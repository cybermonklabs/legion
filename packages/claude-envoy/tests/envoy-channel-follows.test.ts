import { expect, spyOn, test } from "bun:test"
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/delivery-ledger"
import type { HostRecord, Unavailable } from "@legion/envoy-client/host/records"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import { executeEnvoyTool, type OpenHostRecords, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { noMod, sessionOptions, useScratchState, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"

isolatePaneEnvironment()

const scratchState = useScratchState()
const SESSION = "ses_follows"
const NEXT = "ses_next"
const TEAM = "notifications.team.deploys"
const OTHER_TEAM = "notifications.team.reviews"
const TEAMS = [OTHER_TEAM, TEAM]
const CLAUDE_PID = 7704

function heldFollowSaves(configDir: string) {
  const refused: Unavailable = { kind: "unavailable", reason: "the store refuses the held save" }
  const held: PromiseWithResolvers<Unavailable | undefined>[] = []
  let isHolding = false
  const turnOf = async (batch: readonly HostRecord[]): Promise<Unavailable | undefined> => {
    if (!isHolding || !batch.some(({ kind }) => kind === "follow-change")) return
    const turn = Promise.withResolvers<Unavailable | undefined>()
    held.push(turn)
    return await turn.promise
  }
  const open: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
    const records = createClaudeHostRecords({ binding, configDir, steps })
    const view = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory: configDir,
      listenerTopics,
    })
    if (view.kind !== "found") return view
    const heldRecords: typeof records = {
      ...records,
      async append(address, batch) {
        return (await turnOf(batch)) ?? (await records.append(address, batch))
      },
      async appendIf(address, batch, may) {
        return (await turnOf(batch)) ?? (await records.appendIf(address, batch, may))
      },
    }
    return { kind: "found", value: { records: heldRecords, view: view.value } }
  }
  const end = (answer: Unavailable | undefined): void => {
    isHolding = false
    for (const turn of held.splice(0)) turn.resolve(answer)
  }
  return {
    hostRecords: {
      open,
      file: (sessionId: string) => claudeHostRecordsFile(configDir, sessionId),
    },
    hold: () => {
      isHolding = true
    },
    reached: (save: string) => waitFor(async () => held.length > 0, save),
    refuse: () => end(refused),
    open: () => end(undefined),
  }
}

async function followingSession() {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, CLAUDE_PID)
  await writeSessionHandoff(handoff, SESSION)
  const saves = heldFollowSaves(directory)
  const start = async (extra: Parameters<typeof sessionOptions>[2] = {}) => {
    const envoy = new StandInEnvoy()
    const identity = new SessionIdentity(SESSION, "/tmp")
    const session = await startChannelSession(
      sessionOptions(identity, directory, {
        native: envoy.options(claudeMailHarness(noMod())),
        hostRecords: saves.hostRecords,
        ...extra,
      }),
    )
    await waitFor(async () => envoy.libraries.length > 0, "the path to Envoy to open")
    return { envoy, identity, session }
  }
  return {
    saves,
    start,
    moveTo: (session: string) => writeSessionHandoff(handoff, session),
    async teamsAtTheNextStart(): Promise<readonly string[]> {
      const { session } = await start()
      const topics = session.topics()
      await session.shutdown()
      return TEAMS.filter((topic) => topics.includes(topic))
    },
  }
}

test("an empty topic in a subscribe is refused by name, and the other one is followed", async () => {
  const { start } = await followingSession()
  const { identity, session } = await start()
  try {
    const client = createEnvoyClient({ baseUrl: "http://envoy.test" })
    const runtime = { identity, client, session }
    expect(await executeEnvoyTool(runtime, "envoy_subscribe", { topics: ["", TEAM] })).toEqual({
      added: [TEAM],
      already: [],
      refused: [],
      warnings: ['Envoy refused the empty topic ""'],
    })
    expect(session.topics()).toContain(TEAM)
  } finally {
    await session.shutdown()
  }
})

test("the tools take a short topic by its full name, and an empty list of topics unsubscribes from nothing", async () => {
  const { start } = await followingSession()
  const { identity, session } = await start()
  const client = createEnvoyClient({ baseUrl: "http://envoy.test" })
  const call = (tool: string, topics: readonly string[]) =>
    executeEnvoyTool({ identity, client, session }, tool, { topics })
  const full = "notifications.github.acme.widgets.pr.7.>"
  const short = "github.acme.widgets.pr.7.>"
  try {
    expect(await call("envoy_subscribe", [short])).toMatchObject({
      added: expect.arrayContaining([full]),
    })
    expect(session.topics()).toContain(full)
    expect(await call("envoy_unsubscribe", [])).toEqual({ removed: [], kept: [] })
    expect(session.topics()).toContain(full)
    expect(await call("envoy_unsubscribe", [short])).toMatchObject({
      removed: expect.arrayContaining([full]),
    })
    expect(session.topics()).not.toContain(full)
  } finally {
    await session.shutdown()
  }
})

const CHANGES = ["follow", "unfollow"] as const

async function changeBehindASave(
  change: (typeof CHANGES)[number],
  ending: Parameters<typeof sessionOptions>[2] = {},
) {
  const { saves, start, moveTo, teamsAtTheNextStart } = await followingSession()
  const { envoy, session } = await start({ handoffPid: CLAUDE_PID, heartbeatMs: 25, ...ending })
  if (change === "unfollow") await session.follow([TEAM])
  saves.hold()
  void session.follow([OTHER_TEAM])
  await saves.reached("the save of the earlier follow")
  const waiting = change === "follow" ? session.follow([TEAM]) : session.unfollow([TEAM])
  return {
    saves,
    session,
    waiting,
    teamsAtTheNextStart,
    async clear() {
      await moveTo(NEXT)
      await waitFor(
        async () => envoy.libraries.some(({ options }) => options.session === NEXT),
        "the path of the next session",
      )
    },
  }
}

test.each(
  CHANGES.flatMap((change) => (["/clear", "stop"] as const).map((end) => ({ change, end }))),
)(
  "$change that waits behind a running save as a $end comes holds at the next start",
  async ({ change, end }) => {
    const { saves, session, clear, teamsAtTheNextStart } = await changeBehindASave(change, {
      savesAtStopMs: 600_000,
    })
    try {
      if (end === "/clear") await clear()
    } finally {
      const stopped = session.shutdown()
      saves.open()
      await stopped
    }
    expect(await teamsAtTheNextStart()).toEqual(change === "follow" ? TEAMS : [OTHER_TEAM])
  },
)

test.each(CHANGES)("%s whose save a stop cuts off is told as not saved", async (change) => {
  const { saves, session, waiting } = await changeBehindASave(change)
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  try {
    await session.shutdown()
    expect((await waiting).warnings).toContain(FOLLOW_NOT_SAVED)
    expect(written.filter((line) => line.includes(SESSION))).toHaveLength(1)
  } finally {
    stderr.mockRestore()
    saves.open()
  }
})

test("a follow made while the session changes stays with the session that made it", async () => {
  const { start, moveTo, teamsAtTheNextStart } = await followingSession()
  const { envoy, session } = await start({ handoffPid: CLAUDE_PID, heartbeatMs: 25 })
  const left = Promise.withResolvers<void>()
  const { library } = envoy
  library.closesAfter = left.promise
  library.endsAfter = left.promise
  try {
    await moveTo(NEXT)
    await waitFor(async () => library.isClosed || library.hasEnded, "the session to be left")
    const following = session.follow([TEAM])
    left.resolve()
    await following
    await waitFor(
      async () => envoy.libraries.some(({ options }) => options.session === NEXT),
      "the path of the next session",
    )
    expect(session.topics()).not.toContain(TEAM)
  } finally {
    left.resolve()
    await session.shutdown()
  }
  expect(await teamsAtTheNextStart()).toEqual([TEAM])
})
