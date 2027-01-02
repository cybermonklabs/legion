import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { appendFile, mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { renderInbound } from "@legion/envoy-client/delivery"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { projectRecords } from "@legion/envoy-client/host/records"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import type { ClaudeKeeper } from "../src/claude-keeper"
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelNotification,
  type ChannelSessionOptions,
  claudeTurnStopParts,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { ModRequestNotSentError } from "../src/mod-link"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import {
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import { userTurnStateFile } from "../src/user-turn-state"
import {
  FakeNats,
  noInterest,
  optionsWithoutRecords,
  recordingClient,
  sessionOptions,
  settled,
  storeCalls,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  claudeProcess,
  HOSTS,
  Machine,
  MESSAGE,
  personMail,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()

const scratch = useScratchState()
const FIRST = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"
const never = (): Promise<never> => new Promise(() => undefined)
afterEach(() => {
  jest.useRealTimers()
})

async function handedOff(
  ids: { readonly previous: string; readonly next: string; readonly pid: number },
  options: typeof sessionOptions | typeof optionsWithoutRecords,
): Promise<readonly string[]> {
  const state = scratch()
  for (const [id, team] of [
    [ids.previous, "previous"],
    [ids.next, "next"],
  ] as const) {
    await writeReplayState(replayStateFile(state, id), {
      ledger: [],
      state: { topics: [`notifications.team.${team}.all`] },
    })
  }
  const handoff = sessionHandoffFile(state, ids.pid)
  await writeSessionHandoff(handoff, ids.previous)
  const registered: (readonly string[])[] = []
  const session = await startChannelSession(
    options(new SessionIdentity(ids.previous, "/tmp"), state, {
      client: recordingClient([], {
        subscribe: async (input) => {
          if (input.sessionID === ids.next) registered.push(input.topics)
          return noInterest(input.sessionID)
        },
      }),
      heartbeatMs: 25,
      handoffPid: ids.pid,
    }),
  )
  try {
    await writeSessionHandoff(handoff, ids.next)
    await waitFor(async () => registered.length >= 2, "two registrations of the next session")
    return registered.flat()
  } finally {
    await session.shutdown()
  }
}

const teams = (topics: readonly string[], team: string): readonly string[] =>
  topics.filter((topic) => topic.startsWith(`notifications.team.${team}`))

test("a handoff without host records restores only the next session's own remembered topics", async () => {
  const topics = await handedOff(
    { previous: "ses_previous", next: "ses_next", pid: 790 },
    optionsWithoutRecords,
  )
  expect(teams(topics, "next").length).toBeGreaterThan(0)
  expect(teams(topics, "previous")).toEqual([])
})

test("a handoff with host records follows the next session's own topics and none of the previous one's", async () => {
  const topics = await handedOff({ previous: FIRST, next: SECOND, pid: 791 }, sessionOptions)
  expect(teams(topics, "next").length).toBeGreaterThan(0)
  expect(teams(topics, "previous")).toEqual([])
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
  try {
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
        heartbeatMs: 25,
        hostRecords: {
          configDir: scratch(),
          requiresKeeper: false,
          ready: async () => {
            tries += 1
            throw new Error(reason)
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
  const write = async (content: string, stamps: object = {}): Promise<void> => {
    const message = { role: "user", content }
    const row = { type: "user", sessionId: FIRST, uuid: crypto.randomUUID(), message, ...stamps }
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

const peerMail = (eventId: string, words: string, subject: string = legacyAgentSubject(FIRST)) => {
  return {
    subject,
    seq: 1,
    raw: JSON.stringify({
      event_id: eventId,
      source: "agent",
      source_session: "ses_peer",
      topic: subject,
      issued_at: 1,
      payload_summary: words,
    }),
  }
}

test.each([
  ["at once", 0],
  ["only after two failed reads", 2],
] as const)("with no replay file an owed post shows once, row read %s", async (_, failedReads) => {
  const topic = "notifications.team.deploys"
  const owed = peerMail("evt-owed", "stored before the start", topic)
  const seen = peerMail("evt-seen", "shown by the older plugin", topic)
  const pod = await launcherPod()
  await pod.write(renderInbound(seen.raw, FIRST, topic).content, {
    origin: { kind: "channel", server: "envoy" },
    entrypoint: "cli",
  })
  let reads = 0
  const registered: (readonly string[])[] = []
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: pod.notifier,
      heartbeatMs: HEARTBEAT_MS,
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper: pod.keeper },
      client: recordingClient([], {
        getInterest: async (sessionID) => {
          reads += 1
          if (reads <= failedReads) throw new Error("listener unavailable")
          return { ...noInterest(sessionID), topics: [legacyAgentSubject(sessionID), topic] }
        },
        subscribe: async (input) => {
          registered.push(input.topics)
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    await waitFor(async () => registered.length > 0, "the first registration")
    expect(registered[0]).toContain(topic)
    const storedAt = new Date(Date.now() - 3_600_000).toISOString()
    nats.emitRelay(FIRST, { ...seen, seq: 1, storedAt, reply: "_INBOX.seen" })
    nats.emitRelay(FIRST, { ...owed, seq: 2, storedAt, reply: "_INBOX.owed" })
    expect(await nats.settled("_INBOX.seen")).toBe("done")
    expect(await nats.settled("_INBOX.owed")).toBe("done")
    expect(pod.shown.flatMap(({ eventId }) => eventId ?? [])).toEqual(["evt-owed"])
  } finally {
    await session.shutdown()
  }
})

test("a follow that only the listener's row still names is saved at the start, and outlives that row", async () => {
  const topic = "notifications.team.deploys"
  const pod = await launcherPod()
  const stateDirectory = scratch()
  const registeredOver = async (row: string[]): Promise<readonly string[]> => {
    const registered = Promise.withResolvers<readonly string[]>()
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
        hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper: pod.keeper },
        client: recordingClient([], {
          getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: row }),
          subscribe: async (input) => {
            registered.resolve(input.topics)
            return noInterest(input.sessionID)
          },
        }),
      }),
    )
    try {
      return await registered.promise
    } finally {
      await session.shutdown()
    }
  }
  expect(await registeredOver([legacyAgentSubject(FIRST), topic])).toContain(topic)
  expect(await registeredOver([])).toContain(topic)
})

test("a frame is answered done only after its completion is saved off the pod", async () => {
  const pod = await launcherPod()
  const completing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async save(request) {
      if (await pod.savesCompletion(request)) {
        completing.resolve()
        await release.promise
      }
      return await pod.keeper.save(request)
    },
  }
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: pod.notifier,
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
    }),
  )
  try {
    nats.emitRelay(FIRST, {
      ...peerMail("evt-saved", "saved before done"),
      reply: "_INBOX.saved",
    })
    await completing.promise
    await settled()
    expect(nats.repliesOn("_INBOX.saved")).not.toContain("done")
    release.resolve()
    await waitFor(
      async () => nats.repliesOn("_INBOX.saved").includes("done"),
      "done after the completion's save",
    )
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

const answersOn = (nats: FakeNats, reply: string): readonly string[] =>
  nats.repliesOn(reply).filter((body) => body === "done" || body === "nak")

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

async function outlive(nats: FakeNats): Promise<void> {
  for (let beat = 0; beat < 8; beat += 1) {
    if (beat === 4) nats.emitStatus("reconnect")
    jest.advanceTimersByTime(HEARTBEAT_MS)
    for (let each = 0; each < 10; each += 1) await turn()
  }
}

test("a save that finds another process in charge of the session ends this one's mail for good, and what it holds stays owed", async () => {
  const pod = await launcherPod()
  let refused = 0
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async save(request) {
      if (!(await pod.savesCompletion(request))) return await pod.keeper.save(request)
      refused += 1
      return REPLACED
    },
  }
  const nats = new FakeNats()
  const calls: string[] = []
  const log = linesOnStderr("another process has it now")
  jest.useFakeTimers()
  const session = await settledInRealTime(
    "the session to start",
    startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
        connection: nats,
        client: recordingClient(calls),
        heartbeatMs: HEARTBEAT_MS,
        notifier: pod.notifier,
        hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
      }),
    ),
  )
  try {
    nats.emitRelay(FIRST, { ...peerMail("evt-open", "open at the end"), reply: "_INBOX.open" })
    await turnsUntil("the refused save", () => refused > 0)
    const before = calls.length
    await outlive(nats)
    expect({
      answers: answersOn(nats, "_INBOX.open"),
      relays: nats.liveSubscriptions(deliverSubject(FIRST)),
      calls: calls.slice(before),
      refused,
      shown: contents(pod.shown),
      log: log.lines,
    }).toEqual({
      answers: ["nak"],
      relays: 0,
      calls: [],
      refused: 1,
      shown: [expect.stringContaining("open at the end")],
      log: [expect.stringContaining(REPLACED.reason)],
    })

    await settledInRealTime("the shutdown, with its clock standing still", session.shutdown())
    expect(calls.slice(before)).toEqual([])
    expect(answersOn(nats, "_INBOX.open")).toEqual(["nak"])
  } finally {
    jest.useRealTimers()
    await session.shutdown()
    log.restore()
  }
})

test("an unfollow that waits behind a heartbeat reaches the listener no more once another process has the session", async () => {
  const pod = await launcherPod()
  let isReplaced = false
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    save: async (request) => (isReplaced ? REPLACED : await pod.keeper.save(request)),
  }
  const nats = new FakeNats()
  const calls: string[] = []
  const reading = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  let holds = false
  const client = recordingClient(calls)
  const log = linesOnStderr("another process has it now")
  jest.useFakeTimers()
  const session = await settledInRealTime(
    "the session to start",
    startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
        connection: nats,
        client: {
          ...client,
          async getInterest(sessionID) {
            if (holds) {
              reading.resolve()
              await release.promise
            }
            return await client.getInterest(sessionID)
          },
        },
        heartbeatMs: HEARTBEAT_MS,
        notifier: pod.notifier,
        hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
      }),
    ),
  )
  try {
    const topic = "notifications.team.ours"
    await settledInRealTime("the follow", session.follow([topic]))
    holds = true
    jest.advanceTimersByTime(HEARTBEAT_MS)
    await settledInRealTime("the heartbeat's read of the registry", reading.promise)
    isReplaced = true
    const unfollowing = session.unfollow([topic]).catch(() => undefined)
    await turnsUntil("the end of this session's mail", () => log.lines.length > 0)
    const before = calls.length
    release.resolve()
    await settledInRealTime("the unfollow", unfollowing)
    await outlive(nats)
    expect(calls.slice(before)).toEqual(["getInterest"])
  } finally {
    release.resolve()
    jest.useRealTimers()
    await session.shutdown()
    log.restore()
  }
})

test.each(["capability", "save", "acknowledgeTakeover"] as const)(
  "a start whose %s finds another process in charge of the session registers nothing and claims no role",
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
    const stateDirectory = scratch()
    await writePersistedRole(roleStateFile(stateDirectory, FIRST), {
      session_id: FIRST,
      role: "infra-implementer",
      client_instance_id: "the process before",
    })
    const nats = new FakeNats()
    const calls: string[] = []
    const writes = (): readonly string[] => calls.filter((call) => call !== "getInterest")
    const log = linesOnStderr("another process has it now")
    jest.useFakeTimers()
    const session = await settledInRealTime(
      "the session to start",
      startChannelSession(
        sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
          connection: nats,
          client: recordingClient(calls),
          heartbeatMs: HEARTBEAT_MS,
          notifier: pod.notifier,
          hostRecords: {
            configDir: pod.configDir,
            requiresKeeper: true,
            keeper,
            ready: async () => {
              openings += 1
            },
          },
        }),
      ),
    )
    try {
      await outlive(nats)
      expect({
        relays: nats.subscribes,
        writes: writes(),
        openings,
        shown: contents(pod.shown),
        log: log.lines,
      }).toEqual({
        relays: 0,
        writes: [],
        openings: 1,
        shown: [],
        log: [expect.stringContaining(REPLACED.reason)],
      })

      await settledInRealTime("the shutdown, with its clock standing still", session.shutdown())
      expect(writes()).toEqual([])
    } finally {
      jest.useRealTimers()
      await session.shutdown()
      log.restore()
    }
  },
)

test("a waiting side question goes back unanswered when another process has the session, and its person is told nothing", async () => {
  const pod = await launcherPod()
  const dispatch = new RecordedDispatch()
  const service = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      const { method, headers } = request
      const init = { method, headers, body: await request.text() }
      return (
        (await dispatch.answer(new URL(request.url), init)) ??
        Response.json({ code: "NOT_FOUND", error: "no route of this test" }, { status: 404 })
      )
    },
  })
  const settings = { serverUrl: service.url.origin, token: fixtureSecret("dsp") }
  await writeFile(process.env["ENVOY_CONFIG_FILE"] ?? "", JSON.stringify({ dispatch: settings }))
  const refused = Promise.withResolvers<void>()
  let isReplaced = false
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async capability() {
      if (!isReplaced) return await pod.keeper.capability()
      refused.resolve()
      return REPLACED
    },
  }
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: pod.notifier,
      router: () => ({
        prepareRecorded: async () => undefined,
        observe: () => undefined,
        idle: async () => undefined,
      }),
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
    }),
  )
  try {
    const raw = personPostFrame({
      session: FIRST,
      eventId: "evt-side",
      postId: SECOND,
      body: "what is left to do",
      mode: "btw",
    })
    dispatch.stores(raw)
    isReplaced = true
    nats.emitRelay(FIRST, {
      subject: legacyAgentSubject(FIRST),
      seq: 1,
      raw,
      reply: "_INBOX.side",
    })
    await refused.promise
    await settled()
    await session.shutdown()
    expect({ replies: dispatch.replies, answers: answersOn(nats, "_INBOX.side") }).toEqual({
      replies: [],
      answers: ["nak"],
    })
  } finally {
    await session.shutdown()
    await service.stop(true)
  }
})

test("a shutdown that learns during its last save that another process has the session deletes no registration", async () => {
  const pod = await launcherPod()
  const completing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async save(request) {
      if (!(await pod.savesCompletion(request))) return await pod.keeper.save(request)
      completing.resolve()
      await release.promise
      return REPLACED
    },
  }
  const nats = new FakeNats()
  const calls: string[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      client: recordingClient(calls),
      notifier: pod.notifier,
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
    }),
  )
  nats.emitRelay(FIRST, { ...peerMail("evt-last", "the last save"), reply: "_INBOX.last" })
  await completing.promise
  const before = calls.length
  await session.shutdown(async () => {
    release.resolve()
    await settled()
    return false
  })
  expect(calls.slice(before)).toEqual([])
  expect(answersOn(nats, "_INBOX.last")).toEqual(["nak"])
  expect(contents(pod.shown)).toEqual([expect.stringContaining("the last save")])
})

test("a store that is away for a few saves still takes the message once", async () => {
  const pod = await launcherPod()
  let away = 3
  const keeper: ClaudeKeeper = {
    ...pod.keeper,
    async save(request) {
      if (away === 0 || !(await pod.savesCompletion(request))) return await pod.keeper.save(request)
      away -= 1
      return { kind: "unavailable", reason: "the session database does not answer" }
    },
  }
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: pod.notifier,
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper },
    }),
  )
  try {
    nats.emitRelay(FIRST, { ...peerMail("evt-away", "through the outage"), reply: "_INBOX.away" })
    expect(await nats.settled("_INBOX.away")).toBe("done")
    expect(away).toBe(0)
    expect(contents(pod.shown)).toEqual([expect.stringContaining("through the outage")])
    expect(nats.liveSubscriptions(deliverSubject(FIRST))).toBe(1)
  } finally {
    await session.shutdown()
  }
})

test("a message that failed for good and was told to the agent does not show when a copy of it comes", async () => {
  const pod = await launcherPod()
  let fails = true
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: {
        async notification(notification) {
          if (fails && !notification.content.includes("message not shown"))
            throw new Error("the pane refused the card")
          await pod.notifier.notification(notification)
        },
      },
      hostRecords: { configDir: pod.configDir, requiresKeeper: true, keeper: pod.keeper },
    }),
  )
  const relay = async (delivered: number): Promise<string> => {
    const reply = `_INBOX.${delivered}`
    nats.emitRelay(FIRST, { ...peerMail("evt-failed", "never shown"), delivered, reply })
    return await nats.settled(reply)
  }
  try {
    expect([await relay(1), await relay(2), await relay(3)]).toEqual(["nak", "nak", "done"])
    fails = false
    expect(await relay(4)).toBe("done")
    expect(contents(pod.shown)).toEqual([expect.stringContaining("evt-failed")])
    expect(contents(pod.shown)).toEqual([expect.stringContaining("message not shown")])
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

async function removeRecords(file: string): Promise<() => Promise<void>> {
  const files = [file, `${file}.lock`]
  for (const each of files) await rename(each, `${each}.away`)
  return async () => {
    for (const each of files) await rename(`${each}.away`, each)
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

test.each([
  {
    records: "are in a store that does not answer",
    reason: "the session database does not answer",
    outage: undefined,
    isRestartNamed: false,
  },
  {
    records: "are in a damaged file",
    reason: "Invalid complete host record JSON",
    outage: damageRecords,
    isRestartNamed: true,
  },
  {
    records: "are gone while the session runs",
    reason: "Initialized host record file is missing",
    outage: removeRecords,
    isRestartNamed: true,
  },
])(
  "an agent whose records $records hears so once a message has waited a minute, and once that they are back",
  async ({ reason, outage, isRestartNamed }) => {
    const pod = await launcherPod()
    const down = { kind: "unavailable", reason } as const
    let isDown = false
    const keeper: ClaudeKeeper = {
      ...pod.keeper,
      capability: async () => (isDown ? down : await pod.keeper.capability()),
      save: async (request) => (isDown ? down : await pod.keeper.save(request)),
    }
    const stateDirectory = scratch()
    const { hostRecords, step } = recordsBesideClock(pod.configDir, stateDirectory, keeper)
    const recordsFile = claudeHostRecordsFile(pod.configDir, FIRST)
    const nats = new FakeNats()
    const log = linesOnStderr("durable delivery waits")
    jest.useFakeTimers()
    const session = await settledInRealTime(
      "the session to start",
      startChannelSession(
        sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
          connection: nats,
          notifier: pod.notifier,
          hostRecords,
        }),
      ),
    )
    try {
      isDown = outage === undefined
      const repair = await outage?.(recordsFile)
      const following = session.follow(["notifications.team.idle"]).catch(() => undefined)
      await turnsUntil("a save that gets no answer", () => log.lines.length > 0, step())
      const idleFrom = Date.now()
      await turnsUntil(
        "ten minutes without a message",
        () => Date.now() - idleFrom > TEN_MINUTES_MS,
        step(),
      )
      expect(pod.shown).toEqual([])

      const sentAt = Date.now()
      nats.emitRelay(FIRST, { ...peerMail("evt-wait", "through the wait"), reply: "_INBOX.wait" })
      await turnsUntil("the line", () => outageLines(pod.shown).length > 0, step())
      const toldAt = Date.now()
      expect(toldAt - sentAt).toBeGreaterThan(60_000)
      await turnsUntil("ten more minutes", () => Date.now() - toldAt > TEN_MINUTES_MS, step())
      expect(pod.shown).toEqual([{ ...DOWN_LINE, content: expect.stringContaining(reason) }])
      expect(contents(pod.shown)[0]).toContain(recordsFile)
      expect(contents(pod.shown)[0]?.includes("restart")).toBe(isRestartNamed)
      expect(nats.repliesOn("_INBOX.wait")).toContain("progress")
      expect(answersOn(nats, "_INBOX.wait")).toEqual([])

      isDown = false
      await repair?.()
      await turnsUntil(
        "the message to be answered",
        () => answersOn(nats, "_INBOX.wait").length > 0,
        step(),
      )
      await settledInRealTime("the follow", following)
      expect(answersOn(nats, "_INBOX.wait")).toEqual(["done"])
      expect(contents(pod.shown).slice(1).toSorted()).toEqual([
        expect.stringContaining("through the wait"),
        expect.stringContaining("Envoy inbound restored"),
      ])
    } finally {
      jest.useRealTimers()
      await session.shutdown()
      log.restore()
    }
  },
)

test("a start whose record file is damaged says so after a minute, and takes its mail once the file is whole", async () => {
  const pod = await launcherPod()
  const stateDirectory = scratch()
  const { hostRecords, step } = recordsBesideClock(pod.configDir, stateDirectory, pod.keeper)
  const recordsFile = claudeHostRecordsFile(pod.configDir, FIRST)
  const calls: string[] = []
  const start = (connection: FakeNats) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
        connection,
        client: recordingClient(calls),
        heartbeatMs: 10_000,
        notifier: pod.notifier,
        hostRecords,
      }),
    )
  const registrations = (): readonly string[] =>
    calls.filter((call) => call.startsWith("subscribe "))
  await (await start(new FakeNats())).shutdown()
  const repair = await damageRecords(recordsFile)
  calls.length = 0
  const nats = new FakeNats()
  jest.useFakeTimers()
  const startedAt = Date.now()
  const session = await settledInRealTime("the session to start", start(nats))
  try {
    await turnsUntil("the line", () => outageLines(pod.shown).length > 0, step())
    const toldAt = Date.now()
    expect(toldAt - startedAt).toBeGreaterThan(60_000)
    await turnsUntil("ten more minutes", () => Date.now() - toldAt > TEN_MINUTES_MS, step())
    expect(pod.shown).toEqual([
      { ...DOWN_LINE, content: expect.stringContaining("Invalid complete host record JSON") },
    ])
    expect(contents(pod.shown)[0]).toContain(recordsFile)
    expect(registrations()).toEqual([])

    await repair()
    await turnsUntil("the registration", () => registrations().length > 0, step())
    await turnsUntil("the line that the outage is over", () => endLines(pod.shown).length > 0)
    nats.emitRelay(FIRST, { ...peerMail("evt-late", "after the start"), reply: "_INBOX.late" })
    await turnsUntil(
      "the message to be answered",
      () => answersOn(nats, "_INBOX.late").length > 0,
      step(),
    )
    expect(answersOn(nats, "_INBOX.late")).toEqual(["done"])
    expect(contents(pod.shown).slice(1)).toEqual([
      expect.stringContaining("Envoy inbound restored"),
      expect.stringContaining("after the start"),
    ])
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
  const nats = new FakeNats()
  jest.useFakeTimers()
  const startedAt = Date.now()
  const starting = startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), stateDirectory, {
      connection: nats,
      notifier: pod.notifier,
      hostRecords,
    }),
  )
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
    await turnsUntil("the line that the outage is over", () => endLines(pod.shown).length > 0)
    nats.emitRelay(FIRST, { ...peerMail("evt-late", "after the start"), reply: "_INBOX.late" })
    await turnsUntil(
      "the message to be answered",
      () => answersOn(nats, "_INBOX.late").length > 0,
      step(),
    )
    expect(answersOn(nats, "_INBOX.late")).toEqual(["done"])
    expect(contents(pod.shown).slice(1)).toEqual([
      expect.stringContaining("Envoy inbound restored"),
      expect.stringContaining("after the start"),
    ])
  } finally {
    opening.resolve()
    jest.useRealTimers()
    await (await starting).shutdown()
  }
})

test("a person's message that comes before the terminal's mod connects waits for it, as its own write does", async () => {
  const CONNECTS_AFTER_MS = 20_000
  const configDir = scratch()
  const transcriptFile = join(configDir, "projects", "workspace", `${FIRST}.jsonl`)
  await mkdir(dirname(transcriptFile), { recursive: true })
  await writeFile(transcriptFile, "")
  const shown: string[] = []
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: {
        async notification({ content }) {
          shown.push(content)
          await appendFile(
            transcriptFile,
            `${JSON.stringify({ type: "user", sessionId: FIRST, uuid: "row-1", message: { role: "user", content } })}\n`,
          )
        },
      },
      hostRecords: { configDir, requiresKeeper: false },
      claudeStop: {
        inboxSocket: undefined,
        stopSocket: undefined,
        tmux: {
          pane: { verify: never, key: never },
          mod: {
            connected: () => false,
            async stopState(timeoutMs = 1_000) {
              if (timeoutMs < CONNECTS_AFTER_MS) {
                throw new ModRequestNotSentError(`not sent before its ${timeoutMs} ms timeout`)
              }
              return { interactive: true, idle: true, unread: [] }
            },
            armStop: never,
            cancelStop: never,
            watchStopEvents: () => () => undefined,
          },
        },
      },
    }),
    claudeTurnStopParts,
  )
  try {
    nats.emitRelay(FIRST, {
      subject: legacyAgentSubject(FIRST),
      seq: 1,
      raw: personSendFrame({
        session: FIRST,
        eventId: "evt-early",
        messageId: SECOND,
        body: "sent while the session starts",
      }),
      reply: "_INBOX.early",
    })
    await waitFor(
      async () =>
        nats.repliesOn("_INBOX.early").some((reply) => reply === "done" || reply === "nak"),
      "the relay's answer",
    )
    expect(nats.repliesOn("_INBOX.early")).toContain("done")
    expect(shown).toEqual([expect.stringContaining("sent while the session starts")])
  } finally {
    await session.shutdown()
  }
})

async function sessionWithHeldStore(extra: Partial<ChannelSessionOptions> = {}) {
  const configDir = scratch()
  const release = Promise.withResolvers<void>()
  let runtime: ClaudeRecordRuntime | undefined
  let holding = false
  let running = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      ...extra,
      router: (_state, _reply, _taken, _tell, records) => {
        runtime = records
        return {
          prepareRecorded: async () => undefined,
          observe: () => undefined,
          idle: async () => undefined,
        }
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
  const opened = runtime
  let left: { readonly running: number; readonly afterMs: number } | undefined
  return {
    runtime: opened,
    release: release.resolve,
    left: () => left,
    stop() {
      jest.useFakeTimers()
      holding = true
      let ended = false
      void opened.read().catch(() => {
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

test.each(["a delivery that cannot end", "a slow deregistration"] as const)(
  "a shutdown waits for the store call that still runs, also beside %s",
  async (beside) => {
    const slow = beside === "a slow deregistration"
    const removed = Promise.withResolvers<void>()
    const f = await sessionWithHeldStore({
      client: recordingClient([], {
        async unregisterSession() {
          if (slow) await removed.promise
        },
      }),
    })
    if (!slow) {
      const handed = Promise.withResolvers<void>()
      f.runtime
        .deliver({
          identity: { sessionId: FIRST, source: "github", eventId: "evt-unanswered" },
          effect() {
            handed.resolve()
            return { admitted: Promise.resolve(), effect: never() }
          },
        })
        .effect.catch(() => undefined)
      await handed.promise
    }
    const { recordsEnded } = f.stop()
    const removedAt = Date.now() + 2 * SHUTDOWN_SETTLE_MS
    const each = () => {
      jest.advanceTimersByTime(1)
      if (Date.now() >= removedAt) removed.resolve()
    }
    await turnsUntil("the session's records to end", recordsEnded, { each })
    jest.advanceTimersByTime(10)
    await turn()
    f.release()
    await turnsUntil("the shutdown to return", () => f.left() !== undefined, { each })
    expect(f.left()?.running).toBe(0)
  },
)

test("a store call that never ends holds a shutdown no longer than its limit", async () => {
  const f = await sessionWithHeldStore()
  f.stop()
  await turnsUntil("the shutdown to return", () => f.left() !== undefined, eachMs)
  expect(f.left()?.running).toBe(1)
  expect(f.left()?.afterMs).toBeLessThanOrEqual(SHUTDOWN_SETTLE_MS)
  f.release()
})

const SHOWN_MAIL = peerMail("evt-shown", "shown before the end")
const SHOWN_MENTION = {
  ...SHOWN_MAIL,
  raw: personPostFrame({
    session: FIRST,
    eventId: "evt-mention",
    postId: MESSAGE,
    body: "Which flag gates it?",
    owner: { direct_session_id: null, issue_key: "CORE-1", artifact_id: null },
  }),
}

async function sessionWithShownMessage(mail = SHOWN_MAIL) {
  const pod = await launcherPod()
  const shown = Promise.withResolvers<string>()
  const start = (nats: FakeNats, notifier: ChannelSessionOptions["notifier"]) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
        connection: nats,
        notifier,
        hostRecords: { configDir: pod.configDir, requiresKeeper: false },
      }),
    )
  const nats = new FakeNats()
  const session = await start(nats, {
    async notification({ content }) {
      shown.resolve(content)
    },
  })
  nats.emitRelay(FIRST, { ...mail, reply: "_INBOX.first" })
  const content = await shown.promise
  return {
    nats,
    session,
    write: () => pod.write(content),
    async shownByNextStart(): Promise<number> {
      const after = new FakeNats()
      const next = await start(after, pod.notifier)
      try {
        after.emitRelay(FIRST, { ...mail, reply: "_INBOX.again" })
        expect(await after.settled("_INBOX.again")).toBe("done")
        return pod.shown.length
      } finally {
        await next.shutdown()
      }
    },
  }
}

test("a shutdown waits for no row, neither of a shown message nor of one behind it", async () => {
  const f = await sessionWithShownMessage()
  f.nats.emitRelay(FIRST, {
    ...peerMail("evt-behind", "behind it"),
    seq: 2,
    reply: "_INBOX.behind",
  })
  await settled()
  jest.useFakeTimers()
  await settledInRealTime("a shutdown that needs no timer", f.session.shutdown())
  jest.useRealTimers()
  expect(answersOn(f.nats, "_INBOX.first")).toEqual(["nak"])
})

test.each(
  [
    { what: "a session's message", mail: SHOWN_MAIL },
    { what: "a mention", mail: SHOWN_MENTION },
  ].flatMap((shown) => [
    { ...shown, row: "written before the end", isBefore: true, isAfter: false, more: 0 },
    { ...shown, row: "written after the end", isBefore: false, isAfter: true, more: 0 },
    { ...shown, row: "never written", isBefore: false, isAfter: false, more: 1 },
  ]),
)(
  "$what that was shown before a shutdown, its row $row, shows $more times more at the next start",
  async ({ mail, isBefore, isAfter, more }) => {
    const f = await sessionWithShownMessage(mail)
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

const OUTAGE = "notice: Envoy inbound unavailable"
const OUTAGE_ENDED = "notice: Envoy inbound restored"

test("a refused registration retries silently and recovers without an outage row, a prompt or a record, and a message after recovery shows once, also after a restart", async () => {
  const raw = personMail()
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess("a terminal", machine, { heartbeatMs: 10 })
  await process.endTurn()
  process.refuseRegistrations(true)
  await until("at least one registration to be refused", () => process.registrationRefusals > 0)
  process.refuseRegistrations(false)
  await until("the registration to recover", () => process.registrationRecoveries > 0)
  expect(await machine.shown(OUTAGE)).toBe(0)
  expect(await machine.shown(OUTAGE_ENDED)).toBe(0)
  process.startTurn()
  expect(await process.settled(process.relay(raw))).toBe("done")

  await process.kill()
  const back = await claudeProcess("a terminal", machine)
  expect(await back.settled(back.relay(raw))).toBe("done")
  expect(await machine.shown()).toBe(1)
  expect(await machine.shown("Envoy inbound")).toBe(0)
  expect([...process.prompts, ...back.prompts]).toEqual([])
  expect((await machine.completions()).map(({ identity }) => identity.person?.id)).toEqual([
    MESSAGE,
  ])
})

interface Effects {
  readonly rows: number
  readonly ran: number
  readonly told: readonly unknown[]
}
const SHOWN_ONCE: Effects = { rows: 1, ran: 0, told: [] }
const command = (): string => personMail({ body: "/version" })
test.each(HOSTS)(
  "on %s, a direct post corrected after the agent had it shows as a card",
  async (host) => {
    const machine = await new Machine().create()
    const process = await claudeProcess(host, machine)
    const raw = personMail({ post: true })
    machine.dispatch.stores(raw)
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(await machine.texts()).toEqual([WORDS])

    const body = "Look at the tests."
    const corrected = personMail({ post: true, body, editedAt: "2026-09-30T00:01:00Z" })
    machine.dispatch.stores(corrected)
    expect(await process.settled(process.relay(corrected, 2))).toBe("done")
    expect(await machine.texts()).toEqual([WORDS, expect.stringContaining(body)])
    expect(await machine.texts()).not.toContain(body)
  },
)

test.each(HOSTS)(
  "on %s, a message that showed as a card shows as a card again when its person sends it in the other mode",
  async (host) => {
    const machine = await new Machine().create()
    const process = await claudeProcess(host, machine)
    const raw = personMail()
    machine.dispatch.stores(raw)
    machine.dispatch.refusesTakes = { status: 503, code: "UNAVAILABLE" }
    expect(await process.settled(process.relay(raw))).toBe("done")

    machine.dispatch.refusesTakes = undefined
    const again = personMail({ attempt: 2, mode: "aside" })
    machine.dispatch.stores(again)
    expect(await process.settled(process.relay(again, 2, { delivered: 1 }))).toBe("done")
    expect(await machine.shown()).toBe(2)
    expect(await machine.texts()).not.toContain(WORDS)
  },
)

test.each([
  ["a terminal", 45_000, "as the person's own words", true],
  ["a terminal", 150_000, "as a card", false],
  ["the bridge of a pod", 45_000, "as a card", false],
  ["the bridge of a pod", 150_000, "as a card", false],
] as const)(
  "on %s, words that an earlier process took %d ms ago and never showed come %s",
  async (host, takenMsAgo, _, isOwn) => {
    const machine = await new Machine().create()
    machine.takenMsAgo = takenMsAgo
    const raw = personMail()
    machine.dispatch.storesAccepted(raw)
    await machine.begun(raw)
    const process = await claudeProcess(host, machine)
    expect(await process.settled(process.relay(raw))).toBe("done")
    const texts = await machine.texts()
    expect(texts).toEqual([isOwn ? WORDS : expect.stringContaining(WORDS)])
    expect(texts.includes(WORDS)).toBe(isOwn)
  },
)

test.each([
  ["a terminal", "a person's message", () => personMail()],
  ["the bridge of a pod", "a person's message", () => personMail()],
  ["the bridge of a pod", "a session's message", () => peerMail("evt-lost", WORDS).raw],
] as const)(
  "on %s, %s that a killed process handed over and lost shows once more, and says that it may be a repeat",
  async (host, _, mail) => {
    const raw = mail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const killed = await claudeProcess(host, machine)
    killed.harness("took it and lost its row")
    killed.relay(raw)
    await until("Claude Code to hold the message", killed.holds)
    await killed.kill()
    expect(await machine.texts()).toEqual([])

    for (const _ of ["the next process", "the one after it"]) {
      const next = await claudeProcess(host, machine)
      expect(await next.settled(next.relay(raw))).toBe("done")
      await next.kill()
    }
    const [text, ...others] = await machine.texts()
    expect(text).toContain(WORDS)
    expect(text?.endsWith(`\n${MAY_BE_A_REPEAT}`)).toBe(true)
    expect(others).toEqual([])
    expect(machine.dispatch.replies).toEqual([])
  },
)

const ANSWERED: readonly [(typeof HOSTS)[number], string, () => string, Effects][] = [
  ...HOSTS.flatMap((host): typeof ANSWERED => [
    [host, "a session's message", () => peerMail("evt-answered", WORDS).raw, SHOWN_ONCE],
    [host, "a person's message", () => personMail(), SHOWN_ONCE],
    [host, "a direct post", () => personMail({ post: true }), SHOWN_ONCE],
  ]),
  ["a terminal", "a command", command, { rows: 0, ran: 1, told: ["ran"] }],
  ["the bridge of a pod", "a refused command", command, { rows: 0, ran: 0, told: ["refused"] }],
]
test.each([
  ["a terminal", 30_000, { ran: ["version"], told: ["ran"] }],
  ["a terminal", 61_000, { ran: [], told: ["not_sent"] }],
  ["the bridge of a pod", 30_000, { ran: [], told: ["refused"] }],
  ["the bridge of a pod", 61_000, { ran: [], told: ["not_sent"] }],
] as const)(
  "on %s, a command that an earlier process took %d ms ago and never started is answered once by the next one",
  async (host, takenMsAgo, expected) => {
    const machine = await new Machine().create()
    machine.takenMsAgo = takenMsAgo
    const raw = command()
    machine.dispatch.storesAccepted(raw)
    await machine.begun(raw, "queued")
    const process = await claudeProcess(host, machine)
    const effects = () => ({
      ran: [...process.ran],
      told: machine.dispatch.replies.map(({ body }) => body["command_outcome"]),
    })
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(effects()).toEqual({ ran: [...expected.ran], told: [...expected.told] })
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(effects()).toEqual({ ran: [...expected.ran], told: [...expected.told] })
  },
)

test.each(ANSWERED)(
  "on %s, %s that was answered does nothing when it comes again, also after a restart",
  async (host, _, mail, once) => {
    const machine = await new Machine().create()
    const process = await claudeProcess(host, machine)
    const raw = mail()
    machine.dispatch.stores(raw)
    const storedAt = new Date().toISOString()
    const effects = async (...processes: readonly ClaudeProcess[]): Promise<Effects> => ({
      rows: await machine.shown(""),
      ran: processes.flatMap(({ ran }) => ran).length,
      told: machine.dispatch.replies.map(({ body }) => body["command_outcome"]),
    })
    expect(await process.settled(process.relay(raw, 1, { storedAt }))).toBe("done")
    expect(await effects(process)).toEqual(once)

    expect(await process.settled(process.relay(raw, 1, { delivered: 2, storedAt }))).toBe("done")
    expect(await effects(process)).toEqual(once)

    await process.kill()
    const back = await claudeProcess(host, machine)
    expect(await back.settled(back.relay(raw, 1, { delivered: 3, storedAt }))).toBe("done")
    expect(await effects(process, back)).toEqual(once)
    expect([...process.prompts, ...back.prompts]).toEqual([])
  },
)

test.each([
  { mark: "with its mark", cards: 0 },
  { mark: "without its mark", cards: 1 },
])(
  "a command that a kill cut off runs once through a return to the release without records and forward again, and $mark that release shows $cards cards",
  async ({ mark, cards }) => {
    const machine = await new Machine().create()
    const cutOff = await claudeProcess("a terminal", machine, { command: never })
    const raw = personMail({ body: "/version" })
    machine.dispatch.stores(raw)
    cutOff.relay(raw)
    await until("the command to run", () => cutOff.ran.length > 0)
    await cutOff.kill()
    if (mark === "without its mark")
      await rm(userTurnStateFile(machine.stateDirectory, FIRST), { force: true })

    const older = await claudeProcess("a terminal", machine, { keepsRecords: false })
    expect(await older.settled(older.relay(raw))).toBe("done")
    expect(await machine.shown("/version")).toBe(cards)
    expect(machine.dispatch.replies).toEqual([])
    await older.kill()

    const forward = await claudeProcess("a terminal", machine)
    expect(await forward.settled(forward.relay(raw))).toBe("done")
    expect([...cutOff.ran, ...older.ran, ...forward.ran]).toHaveLength(1)
    expect(await machine.shown("/version")).toBe(cards)
    expect(machine.dispatch.replies.map(({ body }) => body["body"])).toEqual([
      expect.stringContaining("its result is not known"),
    ])
  },
)

test("a refused registration while a person's message still waits to be saved produces no outage row, and no prompt quotes the refusal when the turn ends", async () => {
  const raw = personMail()
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess("a terminal", machine, { heartbeatMs: 10 })
  process.harness("has not written it")
  const reply = process.relay(raw)
  await until("Claude Code to hold the message", process.holds)
  process.refuseRegistrations(true)
  await until("at least one registration to be refused", () => process.registrationRefusals > 0)
  expect(await machine.shown(OUTAGE)).toBe(0)
  expect(await machine.shown()).toBe(0)

  expect(await process.stop()).toEqual([MESSAGE])
  expect(await process.settled(reply)).toBe("done")
  expect(process.prompts).toEqual([])
})
