import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { appendFile, mkdir, readdir, readFile, rename, stat, writeFile } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { projectRecords } from "@legion/envoy-client/host/records"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import type { ClaudeKeeper } from "../src/claude-keeper"
import { claudeMailHarness } from "../src/claude-mail-harness"
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelNotification,
  type ChannelSessionOptions,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { roleStateFile, SessionIdentity, writePersistedRole } from "../src/session-identity"
import {
  noInterest,
  noMod,
  recordingClient,
  sessionOptions,
  settled,
  storeCalls,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { startNative, tool } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import {
  type ClaudeProcess,
  claudeProcess,
  ELSEWHERE,
  Machine,
  personMail,
  SESSION,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()

const scratch = useScratchState()
const FIRST = "33333333-3333-4333-8333-333333333333"
const never = (): Promise<never> => new Promise(() => undefined)
afterEach(() => {
  jest.useRealTimers()
})

test("a handoff gives each session its own remembered topics and none of the other's", async () => {
  const run = await startNative()
  const { envoy, process } = run
  const teams = (): readonly string[] =>
    process.session.topics().filter((topic) => topic.startsWith("notifications.team."))
  const opens = async (session: string): Promise<void> => {
    const before = envoy.libraries.length
    await process.change(session, "resume")
    await until(`the path of ${session} to open`, () => envoy.libraries.length > before)
  }
  const [first, second] = ["notifications.team.first.all", "notifications.team.second.all"]
  await tool(run, "envoy_subscribe", { topics: [first] })
  await opens(ELSEWHERE)
  expect(teams()).toEqual([])
  await tool(run, "envoy_subscribe", { topics: [second] })
  await opens(SESSION)
  expect(teams()).toEqual([first])
  await opens(ELSEWHERE)
  expect(teams()).toEqual([second])
})

test("the files of a session's records are private to their user", async () => {
  const directory = scratch()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), directory),
  )
  try {
    const records = basename(claudeHostRecordsFile(directory, FIRST))
    const files = (await readdir(directory)).filter((name) => name.startsWith(records))
    expect(files).toContain(records)
    for (const name of files) {
      expect([name, (await stat(join(directory, name))).mode & 0o777]).toEqual([name, 0o600])
    }
  } finally {
    await session.shutdown()
  }
})

test("an abort ends a startup whose takeover waits on a store that never answers", async () => {
  const asked = Promise.withResolvers<void>()
  const keeper: ClaudeKeeper = {
    capability() {
      asked.resolve()
      return never()
    },
    save: never,
    acknowledgeTakeover: never,
  }
  const booting = new AbortController()
  const starting = startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      startSignal: booting.signal,
      hostRecords: { configDir: scratch(), requiresKeeper: true, keeper },
    }),
  ).then(
    () => "started",
    () => "ended",
  )
  await asked.promise
  booting.abort()
  expect(await starting).toBe("ended")
})

test("a store that stays closed is reported once for each reason, not at each retry", async () => {
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const prefix = "envoy-channel: durable delivery is disconnected — "
  const reported = (): readonly string[] => written.filter((line) => line.startsWith(prefix))
  let reason = "the store is closed"
  let tries = 0
  const directory = scratch()
  try {
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
        heartbeatMs: 25,
        hostRecords: {
          file: (sessionId) => join(directory, sessionId),
          open: async () => {
            tries += 1
            return { kind: "unavailable", reason }
          },
        },
      }),
    )
    try {
      const closed = tries
      await waitFor(async () => tries >= closed + 2, "two retries of the closed store")
      expect(reported()).toEqual([`${prefix}the store is closed\n`])
      reason = "the disk is full"
      const full = tries
      await waitFor(async () => tries >= full + 3, "three retries of the full disk")
      expect(reported()).toEqual([`${prefix}the store is closed\n`, `${prefix}the disk is full\n`])
    } finally {
      await session.shutdown()
    }
  } finally {
    stderr.mockRestore()
  }
})

async function launcherPod() {
  const configDir = scratch()
  const transcriptFile = join(configDir, "projects", "workspace", `${FIRST}.jsonl`)
  const recordsFile = claudeHostRecordsFile(configDir, FIRST)
  await mkdir(dirname(transcriptFile), { recursive: true })
  await writeFile(transcriptFile, "")
  const owner = { generation: "1", owner: "pod" }
  const shown: ChannelNotification[] = []
  const keeper: ClaudeKeeper = {
    capability: async () => ({
      kind: "ready",
      sessionId: FIRST,
      ...owner,
      incarnation: "incarnation",
      transcriptFile,
      recordsFile,
    }),
    save: async ({ rows, recordsThrough }) => ({
      kind: "committed",
      ...owner,
      rows,
      receipts: rows.map((row) => {
        if (row.location.kind !== "bytes") throw new Error("a Claude row is a byte range")
        return {
          binding: row.binding,
          journal: row.journal,
          frontier: row.location,
          fence: { kind: "keeper" as const, ...owner },
        }
      }),
      ...(recordsThrough === undefined ? {} : { recordsThrough }),
    }),
    acknowledgeTakeover: async () => ({ kind: "committed" }),
  }
  const write = async (content: string): Promise<void> => {
    const message = { role: "user", content }
    const row = { type: "user", sessionId: FIRST, uuid: crypto.randomUUID(), message }
    await appendFile(transcriptFile, `${JSON.stringify(row)}\n`)
  }
  return {
    configDir,
    keeper,
    shown,
    savesCompletion: async ({ recordsThrough }: Parameters<ClaudeKeeper["save"]>[0]) =>
      recordsThrough !== undefined &&
      (await readFile(recordsFile, "utf8")).includes('"kind":"completion"'),
    write,
    notifier: {
      async notification(notification: ChannelNotification) {
        shown.push(notification)
        await write(notification.content)
      },
    },
  }
}

const peerMail = (eventId: string, words: string): string =>
  JSON.stringify({
    event_id: eventId,
    source: "agent",
    source_session: "ses_peer",
    topic: legacyAgentSubject(FIRST),
    issued_at: 1,
    payload_summary: words,
  })

type Pod = Awaited<ReturnType<typeof launcherPod>>

function startsOn(pod: Pod, keeper: ClaudeKeeper, extra: Partial<ChannelSessionOptions> = {}) {
  const envoy = new StandInEnvoy()
  const starting = startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      native: envoy.options(claudeMailHarness(noMod())),
      notifier: pod.notifier,
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
      ...extra,
    }),
  )
  return { envoy, starting }
}

const opened = ({ libraries }: StandInEnvoy): Promise<unknown> =>
  until("the path to Envoy to open", () => libraries.length > 0)

test("a follow that only the listener's row still names is saved at the start, and outlives that row", async () => {
  const topic = "notifications.team.deploys"
  const pod = await launcherPod()
  const followedOver = async (row: string[]): Promise<readonly string[]> => {
    const { envoy, starting } = startsOn(pod, pod.keeper, {
      client: recordingClient([], {
        getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: row }),
      }),
    })
    const session = await starting
    await opened(envoy)
    const topics = session.topics()
    await session.shutdown()
    return topics
  }
  expect(await followedOver([legacyAgentSubject(FIRST), topic])).toContain(topic)
  expect(await followedOver([])).toContain(topic)
})

test("a message is answered only after its completion is saved off the pod", async () => {
  const pod = await launcherPod()
  const completing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const { envoy, starting } = startsOn(pod, {
    ...pod.keeper,
    async save(request) {
      if (await pod.savesCompletion(request)) {
        completing.resolve()
        await release.promise
      }
      return await pod.keeper.save(request)
    },
  })
  const session = await starting
  try {
    await opened(envoy)
    let isAnswered = false
    const word = envoy.library.give("m-1", peerMail("evt-saved", "saved first")).finally(() => {
      isAnswered = true
    })
    await completing.promise
    await settled()
    expect(isAnswered).toBe(false)
    release.resolve()
    expect(await word).toBe("handled")
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

const REPLACED = {
  kind: "stale-owner",
  reason: "another keeper opening owns the session",
} as const
const HEARTBEAT_MS = 25

const contents = (shown: readonly ChannelNotification[]): readonly string[] =>
  shown.map(({ content }) => content)

function linesOnStderr(words: string) {
  const lines: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    if (String(chunk).includes(words)) lines.push(String(chunk))
    return true
  })
  return { lines, restore: () => stderr.mockRestore() }
}

async function outlive(): Promise<void> {
  for (let beat = 0; beat < 8; beat += 1) {
    jest.advanceTimersByTime(HEARTBEAT_MS)
    for (let each = 0; each < 10; each += 1) await turn()
  }
}

test("a save that finds another process in charge of the session ends this one's mail for good, and what it holds is not handled", async () => {
  const pod = await launcherPod()
  let refused = 0
  const log = linesOnStderr("another process has it now")
  const { envoy, starting } = startsOn(
    pod,
    {
      ...pod.keeper,
      async save(request) {
        if (!(await pod.savesCompletion(request))) return await pod.keeper.save(request)
        refused += 1
        return REPLACED
      },
    },
    { heartbeatMs: HEARTBEAT_MS },
  )
  const session = await starting
  try {
    await opened(envoy)
    const { library } = envoy
    const word = library.give("m-1", peerMail("evt-open", "open at the end"))
    expect(await word).toBe("not-now")
    await until("the way to Envoy to close", () => library.isClosed)
    jest.useFakeTimers()
    await outlive()
    expect({
      refused,
      libraries: envoy.libraries.length,
      shown: contents(pod.shown),
      log: log.lines,
    }).toEqual({
      refused: 1,
      libraries: 1,
      shown: [expect.stringContaining("open at the end")],
      log: [expect.stringContaining(REPLACED.reason)],
    })
    await settledInRealTime("the shutdown, with its clock standing still", session.shutdown())
  } finally {
    jest.useRealTimers()
    await session.shutdown()
    log.restore()
  }
})

test.each(["capability", "save", "acknowledgeTakeover"] as const)(
  "a start whose %s finds another process in charge of the session opens no way to Envoy and claims no role",
  async (operation) => {
    const pod = await launcherPod()
    let openings = 0
    const keeper: ClaudeKeeper = {
      ...pod.keeper,
      async capability() {
        const ready = await pod.keeper.capability()
        const unfencedWrite = { id: "rollback", previousByteLen: 0, currentByteLen: 1 }
        return ready.kind === "ready" ? { ...ready, unfencedWrite } : ready
      },
      [operation]: async () => REPLACED,
    }
    const counted: ClaudeKeeper = {
      ...keeper,
      capability() {
        openings += 1
        return keeper.capability()
      },
    }
    const stateDirectory = scratch()
    await writePersistedRole(roleStateFile(stateDirectory, FIRST), {
      session_id: FIRST,
      role: "infra-implementer",
      client_instance_id: "the process before",
    })
    const log = linesOnStderr("another process has it now")
    jest.useFakeTimers()
    const { envoy, starting } = startsOn(pod, counted, {
      stateDirectory,
      heartbeatMs: HEARTBEAT_MS,
    })
    const session = await settledInRealTime("the session to start", starting)
    const openingsAtStart = openings
    try {
      await outlive()
      expect({
        libraries: envoy.libraries.length,
        tokens: envoy.requests.length,
        openings,
        shown: contents(pod.shown),
        log: log.lines,
      }).toEqual({
        libraries: 0,
        tokens: 0,
        openings: openingsAtStart,
        shown: [],
        log: [expect.stringContaining(REPLACED.reason)],
      })
      await settledInRealTime("the shutdown, with its clock standing still", session.shutdown())
      expect(envoy.libraries).toEqual([])
    } finally {
      jest.useRealTimers()
      await session.shutdown()
      log.restore()
    }
  },
)

test("a store that is away for a few saves still takes the message once", async () => {
  const pod = await launcherPod()
  let away = 3
  const { envoy, starting } = startsOn(pod, {
    ...pod.keeper,
    async save(request) {
      if (away === 0 || !(await pod.savesCompletion(request))) return await pod.keeper.save(request)
      away -= 1
      return { kind: "unavailable", reason: "the session database does not answer" }
    },
  })
  const session = await starting
  try {
    await opened(envoy)
    const word = envoy.library.give("m-1", peerMail("evt-away", "through the outage"))
    expect(await word).toBe("handled")
    expect(away).toBe(0)
    expect(contents(pod.shown)).toEqual([expect.stringContaining("through the outage")])
    expect(envoy.library.isClosed).toBe(false)
  } finally {
    await session.shutdown()
  }
})

const OUTAGE_STEP = { each: () => void jest.advanceTimersByTime(1_000) }
const TEN_MINUTES_MS = 600_000

async function damageRecords(file: string): Promise<() => Promise<void>> {
  const whole = await readFile(file)
  await appendFile(file, "not a record\n")
  return async () => {
    await writeFile(`${file}.whole`, whole)
    await rename(`${file}.whole`, file)
  }
}

const DOWN_LINE = {
  status: true,
  session: FIRST,
  line: { of: "records", session: FIRST, outage: expect.any(Number), isOver: false },
} as const
const outageLines = (shown: readonly ChannelNotification[]): readonly ChannelNotification[] =>
  shown.filter(({ content }) => content.includes("Envoy inbound unavailable"))
const endLines = (shown: readonly ChannelNotification[]): readonly ChannelNotification[] =>
  shown.filter(({ content }) => content.includes("Envoy inbound restored"))

function recordsBesideClock(configDir: string, stateDirectory: string, keeper: ClaudeKeeper) {
  const store = storeCalls()
  const openRecords: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
    const records = createClaudeHostRecords({ binding, configDir, steps, keeper })
    const view = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory,
      keeper,
      listenerTopics,
    })
    return view.kind === "found"
      ? { kind: "found", value: { records: store.of(records), view: view.value } }
      : view
  }
  return {
    hostRecords: {
      file: (sessionId: string) => claudeHostRecordsFile(configDir, sessionId),
      open: (request: Parameters<OpenHostRecords>[0]) => store.during(openRecords(request)),
    },
    step: () => ({ each: store.passTime(1_000) }),
  }
}

async function takesMailAgain(
  pod: Pod,
  envoy: StandInEnvoy,
  step: { readonly each: () => void },
): Promise<void> {
  await turnsUntil("the path to Envoy to open", () => envoy.libraries.length > 0, step)
  await turnsUntil("the line that the outage is over", () => endLines(pod.shown).length > 0, step)
  let word: unknown
  void envoy.library.give("m-1", peerMail("evt-late", "after the start")).then((given) => {
    word = given
  })
  await turnsUntil("the message to be answered", () => word !== undefined, step)
  expect(word).toBe("handled")
  expect(contents(pod.shown).slice(1)).toEqual([
    expect.stringContaining("Envoy inbound restored"),
    expect.stringContaining("after the start"),
  ])
}

test("a start whose record file is damaged says so after a minute, and takes its mail once the file is whole", async () => {
  const pod = await launcherPod()
  const stateDirectory = scratch()
  const { hostRecords, step } = recordsBesideClock(pod.configDir, stateDirectory, pod.keeper)
  const recordsFile = claudeHostRecordsFile(pod.configDir, FIRST)
  const start = () =>
    startsOn(pod, pod.keeper, { stateDirectory, heartbeatMs: 10_000, hostRecords })
  await (await start().starting).shutdown()
  const repair = await damageRecords(recordsFile)
  jest.useFakeTimers()
  const startedAt = Date.now()
  const { envoy, starting } = start()
  const session = await settledInRealTime("the session to start", starting)
  try {
    await turnsUntil("the line", () => outageLines(pod.shown).length > 0, step())
    const toldAt = Date.now()
    expect(toldAt - startedAt).toBeGreaterThan(60_000)
    await turnsUntil("ten more minutes", () => Date.now() - toldAt > TEN_MINUTES_MS, step())
    expect(pod.shown).toEqual([
      { ...DOWN_LINE, content: expect.stringContaining("Invalid complete host record JSON") },
    ])
    expect(contents(pod.shown)[0]).toContain(recordsFile)
    expect(envoy.libraries).toEqual([])

    await repair()
    await takesMailAgain(pod, envoy, step())
  } finally {
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("a start whose store never answers says so after a minute, and takes its mail once it answers", async () => {
  const pod = await launcherPod()
  const opening = Promise.withResolvers<void>()
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async capability() {
      await opening.promise
      return await pod.keeper.capability()
    },
  }
  const stateDirectory = scratch()
  const { hostRecords, step } = recordsBesideClock(pod.configDir, stateDirectory, keeper)
  jest.useFakeTimers()
  const startedAt = Date.now()
  const { envoy, starting } = startsOn(pod, keeper, { stateDirectory, hostRecords })
  try {
    await turnsUntil("the line", () => outageLines(pod.shown).length > 0, OUTAGE_STEP)
    const toldAt = Date.now()
    expect(toldAt - startedAt).toBeGreaterThan(60_000)
    await turnsUntil("ten more minutes", () => Date.now() - toldAt > TEN_MINUTES_MS, OUTAGE_STEP)
    expect(pod.shown).toEqual([
      { ...DOWN_LINE, content: expect.stringContaining("the store has not answered for") },
    ])
    expect(contents(pod.shown)[0]).toContain(claudeHostRecordsFile(pod.configDir, FIRST))

    opening.resolve()
    await settledInRealTime("the session to start", starting)
    await takesMailAgain(pod, envoy, step())
  } finally {
    opening.resolve()
    jest.useRealTimers()
    await (await starting).shutdown()
  }
})

async function sessionWithHeldStore() {
  const configDir = scratch()
  const release = Promise.withResolvers<void>()
  let runtime: ClaudeRecordRuntime | undefined
  let holding = false
  let running = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      router: (_reply, records) => {
        runtime = records
        return { carryOut: async () => undefined }
      },
      hostRecords: {
        file: (sessionId) => claudeHostRecordsFile(configDir, sessionId),
        async open({ binding, steps }) {
          const records = createClaudeHostRecords({ binding, configDir, steps })
          const view = projectRecords(binding, [])
          if (view.kind !== "found") return view
          return {
            kind: "found",
            value: {
              view: view.value,
              records: {
                ...records,
                async read(address) {
                  if (!holding) return await records.read(address)
                  running += 1
                  await release.promise
                  running -= 1
                  return { kind: "absent" }
                },
              },
            },
          }
        },
      },
    }),
  )
  if (runtime === undefined) throw new Error("the session opened no records")
  const openRuntime = runtime
  let left: { readonly running: number; readonly afterMs: number } | undefined
  return {
    release: release.resolve,
    left: () => left,
    stop() {
      jest.useFakeTimers()
      holding = true
      let ended = false
      void openRuntime.read().catch(() => {
        ended = true
      })
      const began = Date.now()
      void session.shutdown().then(() => {
        left = { running, afterMs: Date.now() - began }
      })
      return { recordsEnded: () => ended }
    },
  }
}

const eachMs = { each: () => jest.advanceTimersByTime(1) }

test("a shutdown waits for the store call that still runs", async () => {
  const f = await sessionWithHeldStore()
  const { recordsEnded } = f.stop()
  await turnsUntil("the session's records to end", recordsEnded, eachMs)
  jest.advanceTimersByTime(10)
  await turn()
  f.release()
  await turnsUntil("the shutdown to return", () => f.left() !== undefined, eachMs)
  expect(f.left()?.running).toBe(0)
})

test("a store call that never ends holds a shutdown no longer than its limit", async () => {
  const f = await sessionWithHeldStore()
  f.stop()
  await turnsUntil("the shutdown to return", () => f.left() !== undefined, eachMs)
  expect(f.left()?.running).toBe(1)
  expect(f.left()?.afterMs).toBeLessThanOrEqual(SHUTDOWN_SETTLE_MS)
  f.release()
})

async function sessionWithShownMessage() {
  const pod = await launcherPod()
  const shown = Promise.withResolvers<string>()
  const start = async (notifier: ChannelSessionOptions["notifier"]) => {
    const { envoy, starting } = startsOn(pod, pod.keeper, {
      notifier,
      hostRecords: { configDir: pod.configDir, requiresKeeper: false },
    })
    const session = await starting
    await opened(envoy)
    return { envoy, session }
  }
  const { envoy, session } = await start({
    async notification({ content }) {
      shown.resolve(content)
    },
  })
  const mail = peerMail("evt-shown", "shown before the end")
  const word = envoy.library.give("m-1", mail)
  const content = await shown.promise
  return {
    envoy,
    session,
    word,
    write: () => pod.write(content),
    async shownByNextStart(): Promise<number> {
      const next = await start(pod.notifier)
      try {
        expect(await next.envoy.library.give("m-1", mail)).toMatch(/^handled/)
        return pod.shown.length
      } finally {
        await next.session.shutdown()
      }
    },
  }
}

test("a shutdown waits for no row, neither of a shown message nor of one behind it", async () => {
  const f = await sessionWithShownMessage()
  const behind = f.envoy.library.give("m-2", peerMail("evt-behind", "behind it"))
  await settled()
  jest.useFakeTimers()
  await settledInRealTime("a shutdown that needs no timer", f.session.shutdown())
  jest.useRealTimers()
  expect(await Promise.all([f.word, behind])).toEqual(["not-now", "not-now"])
})

test.each([
  { row: "written before the end", isBefore: true, isAfter: false, more: 0 },
  { row: "written after the end", isBefore: false, isAfter: true, more: 0 },
  { row: "never written", isBefore: false, isAfter: false, more: 1 },
])(
  "a message that was shown before a shutdown, its row $row, shows $more times more at the next start",
  async ({ isBefore, isAfter, more }) => {
    const f = await sessionWithShownMessage()
    if (isBefore) await f.write()
    await f.session.shutdown()
    if (isAfter) await f.write()
    expect(await f.shownByNextStart()).toBe(more)
  },
)

test("an opening that a shutdown cuts off saves nothing after it", async () => {
  const configDir = scratch()
  const stateDirectory = scratch()
  const opening = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const opened = Promise.withResolvers<string>()
  let isFirst = true
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
      hostRecords: {
        file: (sessionId) => claudeHostRecordsFile(configDir, sessionId),
        async open({ binding, listenerTopics, steps }) {
          if (isFirst) {
            isFirst = false
            return { kind: "unavailable", reason: "the store is closed" }
          }
          opening.resolve()
          await release.promise
          const records = createClaudeHostRecords({ binding, configDir, steps })
          const view = await takeOverClaudeRecords({
            binding,
            records,
            stateDirectory,
            listenerTopics,
          })
          opened.resolve(view.kind)
          return view.kind === "found"
            ? { kind: "found", value: { records, view: view.value } }
            : view
        },
      },
    }),
  )
  session.capabilitiesChanged()
  await opening.promise
  await session.shutdown()
  release.resolve()
  expect(await opened.promise).toBe("unavailable")
  expect(await readdir(configDir)).toEqual([])
})

interface Effects {
  readonly rows: number
  readonly ran: number
  readonly told: readonly unknown[]
}
const SHOWN_ONCE: Effects = { rows: 1, ran: 0, told: [] }
const command = (): string => personMail({ body: "/version" })
const outcomesTold = ({ dispatch }: Machine): readonly unknown[] =>
  dispatch.replies.map(({ body }) => body["command_outcome"])

test("a direct post corrected after the agent had it shows as a card", async () => {
  const machine = await new Machine().create()
  const process = await claudeProcess(machine)
  const raw = personMail({ post: true })
  machine.dispatch.stores(raw)
  expect(await process.settled(process.give(raw))).toBe("handled")
  expect(await machine.texts()).toEqual([WORDS])

  const body = "Look at the tests."
  const corrected = personMail({ post: true, body, editedAt: "2026-09-30T00:01:00Z" })
  machine.dispatch.stores(corrected)
  expect(await process.settled(process.give(corrected, 2))).toBe("handled")
  expect(await machine.texts()).toEqual([WORDS, expect.stringContaining(body)])
  expect(await machine.texts()).not.toContain(body)
})

test("a message that showed as a card shows as a card again when its person sends it in the other mode", async () => {
  const machine = await new Machine().create()
  const process = await claudeProcess(machine)
  const raw = personMail()
  machine.dispatch.storesAccepted(raw)
  expect(await process.settled(process.give(raw))).toBe("handled")

  const again = personMail({ attempt: 2, mode: "aside" })
  machine.dispatch.stores(again)
  expect(await process.settled(process.give(again, 2))).toBe("handled")
  expect(await machine.shown()).toBe(2)
  expect(await machine.texts()).not.toContain(WORDS)
})

test.each([
  [45_000, "as the person's own words", true],
  [150_000, "as a card", false],
] as const)(
  "words that an earlier process took %d ms ago and never showed come %s",
  async (takenMsAgo, _, isOwn) => {
    const machine = await new Machine().create()
    machine.takenMsAgo = takenMsAgo
    const raw = personMail()
    machine.dispatch.storesAccepted(raw)
    await machine.begun(raw)
    const process = await claudeProcess(machine)
    expect(await process.settled(process.give(raw))).toBe("handled")
    const texts = await machine.texts()
    expect(texts).toEqual([isOwn ? WORDS : expect.stringContaining(WORDS)])
    expect(texts.includes(WORDS)).toBe(isOwn)
  },
)

test.each([
  [30_000, ["version"], ["ran"]],
  [61_000, [], ["not_sent"]],
] as const)(
  "a command that an earlier process took %d ms ago and never started is answered once by the next one",
  async (takenMsAgo, ran, told) => {
    const machine = await new Machine().create()
    machine.takenMsAgo = takenMsAgo
    const raw = command()
    machine.dispatch.storesAccepted(raw)
    await machine.begun(raw, "queued")
    const process = await claudeProcess(machine)
    for (const word of ["handled", "handled-before"] as const) {
      expect(await process.settled(process.give(raw))).toBe(word)
      await until("the answer", () => outcomesTold(machine).length > 0)
      expect({ ran: process.ran, told: outcomesTold(machine) }).toEqual({
        ran: [...ran],
        told: [...told],
      })
    }
  },
)

test.each([
  ["a session's message", () => peerMail("evt-answered", WORDS), SHOWN_ONCE],
  ["a person's message", () => personMail(), SHOWN_ONCE],
  ["a direct post", () => personMail({ post: true }), SHOWN_ONCE],
  ["a command", command, { rows: 0, ran: 1, told: ["ran"] }],
] as const)(
  "%s that was answered does nothing when it comes again, also after a restart",
  async (_, mail, once) => {
    const machine = await new Machine().create()
    const process = await claudeProcess(machine)
    const raw = mail()
    machine.dispatch.stores(raw)
    const effects = async (...processes: readonly ClaudeProcess[]): Promise<Effects> => ({
      rows: await machine.shown(""),
      ran: processes.flatMap(({ ran }) => ran).length,
      told: outcomesTold(machine),
    })
    for (const word of ["handled", "handled-before"] as const) {
      expect(await process.settled(process.give(raw))).toBe(word)
      await until("its answer", () => outcomesTold(machine).length >= once.told.length)
      expect(await effects(process)).toEqual({ ...once, told: [...once.told] })
    }

    await process.kill()
    const back = await claudeProcess(machine)
    expect(await back.settled(back.give(raw))).toBe("handled-before")
    expect(await effects(process, back)).toEqual({ ...once, told: [...once.told] })
    expect([...process.prompts, ...back.prompts]).toEqual([])
  },
)
