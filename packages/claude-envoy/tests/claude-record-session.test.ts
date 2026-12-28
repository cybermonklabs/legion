import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { projectRecords } from "@legion/envoy-client/host/records"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { until } from "@legion/test-fixtures/wait"
import { claudeHostRecordsFile, createClaudeHostRecords } from "../src/claude-host-records"
import type { ClaudeKeeper } from "../src/claude-keeper"
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import {
  type ChannelSessionOptions,
  claudeTurnStopParts,
  startChannelSession,
} from "../src/envoy-channel-server"
import { ModRequestNotSentError } from "../src/mod-link"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  FakeNats,
  noInterest,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { isolatePaneEnvironment } from "./pane-environment"
import { claudeProcess, Machine, MESSAGE, personMail } from "./stopped-session"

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
  hostRecords?: NonNullable<ChannelSessionOptions["hostRecords"]>,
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
    sessionOptions(new SessionIdentity(ids.previous, "/tmp"), state, {
      client: recordingClient([], {
        subscribe: async (input) => {
          if (input.sessionID === ids.next) registered.push(input.topics)
          return noInterest(input.sessionID)
        },
      }),
      heartbeatMs: 25,
      handoffPid: ids.pid,
      ...(hostRecords === undefined ? {} : { hostRecords }),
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
  const topics = await handedOff({ previous: "ses_previous", next: "ses_next", pid: 790 })
  expect(teams(topics, "next").length).toBeGreaterThan(0)
  expect(teams(topics, "previous")).toEqual([])
})

test("a handoff with host records follows the next session's own topics and none of the previous one's", async () => {
  const topics = await handedOff(
    { previous: FIRST, next: SECOND, pid: 791 },
    { configDir: scratch(), requiresKeeper: false },
  )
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

test("a frame is answered done only after its completion is saved off the pod", async () => {
  const configDir = scratch()
  const transcriptFile = join(configDir, "projects", "workspace", `${FIRST}.jsonl`)
  const recordsFile = join(configDir, `envoy-host-records-${FIRST}.jsonl`)
  await mkdir(dirname(transcriptFile), { recursive: true })
  await writeFile(transcriptFile, "")
  const completing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const owner = { generation: "1", owner: "pod" }
  const keeper: ClaudeKeeper = {
    capability: async () => ({
      kind: "ready",
      sessionId: FIRST,
      ...owner,
      incarnation: "incarnation",
      transcriptFile,
      recordsFile,
    }),
    async save({ rows, recordsThrough }) {
      if (
        recordsThrough !== undefined &&
        (await readFile(recordsFile, "utf8")).includes('"kind":"completion"')
      ) {
        completing.resolve()
        await release.promise
      }
      return {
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
      }
    },
    acknowledgeTakeover: async () => ({ kind: "committed" }),
  }
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(FIRST, "/tmp"), scratch(), {
      connection: nats,
      notifier: {
        async notification({ content }) {
          await appendFile(
            transcriptFile,
            `${JSON.stringify({ type: "user", sessionId: FIRST, uuid: "row-1", message: { role: "user", content } })}\n`,
          )
        },
      },
      hostRecords: { configDir, requiresKeeper: true, keeper },
    }),
  )
  try {
    const subject = legacyAgentSubject(FIRST)
    nats.emitRelay(FIRST, {
      subject,
      seq: 1,
      raw: JSON.stringify({
        event_id: "evt-saved",
        source: "agent",
        source_session: "ses_peer",
        topic: subject,
        issued_at: 1,
        payload_summary: "saved before done",
      }),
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
      router: (_state, _reply, _taken, records) => {
        runtime = records
        return {
          prepare: async () => undefined,
          observe: () => undefined,
          idle: async () => undefined,
        }
      },
      hostRecords: {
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
            recordsFile: claudeHostRecordsFile(configDir, FIRST),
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

test("the lines of an outage start no turn in a terminal and leave no record, and a message after them shows once, also after a restart", async () => {
  const raw = personMail()
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess("a terminal", machine, { heartbeatMs: 10 })
  await process.endTurn()
  process.refuseRegistrations(true)
  await until("the outage's row", async () => (await machine.shown(OUTAGE)) === 1)
  process.refuseRegistrations(false)
  await until("the row of its end", async () => (await machine.shown(OUTAGE_ENDED)) === 1)
  process.startTurn()
  expect(await process.settled(process.relay(raw))).toBe("done")

  await process.kill()
  const back = await claudeProcess("a terminal", machine)
  expect(await back.settled(back.relay(raw))).toBe("done")
  expect([await machine.shown(), await machine.shown("Envoy inbound")]).toEqual([1, 2])
  expect([...process.prompts, ...back.prompts]).toEqual([])
  expect((await machine.completions()).map(({ identity }) => identity.person?.id)).toEqual([
    MESSAGE,
  ])
})

test("the line of an outage shows in a terminal while a person's message still waits to be saved, and no prompt quotes it when the turn ends", async () => {
  const raw = personMail()
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess("a terminal", machine, { heartbeatMs: 10 })
  process.harness("has not written it")
  const reply = process.relay(raw)
  await until("Claude Code to hold the message", process.holds)
  process.refuseRegistrations(true)
  await until("the outage's row", async () => (await machine.shown(OUTAGE)) === 1)
  expect(await machine.shown()).toBe(0)

  expect(await process.stop()).toEqual([MESSAGE])
  expect(await process.settled(reply)).toBe("done")
  expect(process.prompts).toEqual([])
})
