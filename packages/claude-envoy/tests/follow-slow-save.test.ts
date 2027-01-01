import { expect, test } from "bun:test"
import { setTimeout as delay } from "node:timers/promises"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import type { HostRecord } from "@legion/envoy-client/host/records"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import { type OpenHostRecords, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  FakeNats,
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
const SESSION = "ses_follows"
const NEXT = "ses_next"
const TEAM = "notifications.team.deploys"
const OTHER_TEAM = "notifications.team.reviews"
const ENDING = process.env["FOLLOW_SAVES_AT_STOP_MS"]
const BOUND = ENDING === undefined ? {} : { savesAtStopMs: Number(ENDING) }

interface Registration {
  readonly sessionID: string
  readonly topics: readonly string[]
}

function listener(rows: Readonly<Record<string, readonly string[]>> = {}) {
  const held = new Map(Object.entries(rows).map(([id, topics]) => [id, new Set(topics)]))
  const row = (sessionID: string): Set<string> => {
    const topics = held.get(sessionID) ?? new Set<string>()
    held.set(sessionID, topics)
    return topics
  }
  const registrations: Registration[] = []
  const releases: (readonly string[])[] = []
  let readable = true
  let releasable = true
  const register = ({ sessionID, topics }: Registration) => {
    registrations.push({ sessionID, topics: [...topics] })
    for (const topic of topics) row(sessionID).add(topic)
    return { ...noInterest(sessionID), topics: [...row(sessionID)] }
  }
  const client = recordingClient([], {
    subscribe: async (input) => register(input),
    unsubscribe: async (input) => {
      releases.push([...input.topics])
      if (!releasable) throw new Error("listener unavailable")
      for (const topic of input.topics) row(input.sessionID).delete(topic)
    },
    getInterest: async (sessionID) => {
      if (!readable) throw new Error("listener unavailable")
      return { ...noInterest(sessionID), topics: [...row(sessionID)] }
    },
  })
  return {
    client,
    register,
    registrations,
    releases,
    readable: (next: boolean) => {
      readable = next
    },
    releasable: (next: boolean) => {
      releasable = next
    },
    holds: (sessionID: string) => [...row(sessionID)],
    of: (sessionID: string) => registrations.filter((each) => each.sessionID === sessionID),
  }
}

function heldFollowSaves(configDir: string) {
  const held: PromiseWithResolvers<void>[] = []
  let isHolding = false
  let isOpen = false
  let isSlow = false
  const turnOf = async (batch: readonly HostRecord[]): Promise<void> => {
    isHolding ||= batch.some(({ kind }) => kind === "removal")
    if (!isHolding || isOpen || !batch.some(({ kind }) => kind === "follow-change")) return
    const turn = Promise.withResolvers<void>()
    held.push(turn)
    await turn.promise
  }
  const answered = async <T>(save: Promise<T>): Promise<T> => {
    const answer = await save
    if (isSlow) await delay(HELD_BACK_MS)
    return answer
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
        await turnOf(batch)
        return await answered(records.append(address, batch))
      },
      async appendIf(address, batch, may) {
        await turnOf(batch)
        return await answered(records.appendIf(address, batch, may))
      },
    }
    return { kind: "found", value: { records: heldRecords, view: view.value } }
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
    answerAtOnce: () => {
      isSlow = false
    },
    open: () => {
      isOpen = true
      isSlow = true
      for (const turn of held.splice(0)) turn.resolve()
    },
  }
}

const HELD_BACK_MS = 400
const CHANGES = ["follow", "unfollow"] as const

async function changeBehindASave(
  change: (typeof CHANGES)[number],
  ending: Parameters<typeof sessionOptions>[2] = {},
) {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 7704)
  await writeSessionHandoff(handoff, SESSION)
  const saves = heldFollowSaves(directory)
  const nats = new FakeNats()
  const stopping = new AbortController()
  const start = (
    { client }: ReturnType<typeof listener>,
    extra: Parameters<typeof sessionOptions>[2] = {},
  ) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        notifier: new FakeNotifier(),
        client,
        hostRecords: saves.hostRecords,
        ...extra,
      }),
    )
  const session = await start(listener(), {
    connection: nats,
    handoffPid: 7704,
    heartbeatMs: 25,
    startSignal: stopping.signal,
    ...ending,
  })
  const stop = async (): Promise<void> => {
    stopping.abort()
    await session.shutdown()
  }
  try {
    if (change === "unfollow") await session.follow([TEAM])
    saves.hold()
    void session.follow([OTHER_TEAM])
    await saves.reached("the save of the earlier follow")
    const waiting = change === "follow" ? session.follow([TEAM]) : session.unfollow([TEAM])
    return {
      saves,
      stop,
      waiting,
      async clear() {
        await writeSessionHandoff(handoff, NEXT)
        await waitFor(
          async () => nats.subscriptions.has(deliverSubject(NEXT)),
          "the relay of the next session",
        )
      },
      async topicsAtTheNextStart(): Promise<readonly string[]> {
        const registry = listener()
        const next = await start(registry, { connection: new FakeNats() })
        await next.shutdown()
        return registry.of(SESSION).flatMap(({ topics }) => topics)
      },
    }
  } catch (error) {
    saves.open()
    await stop()
    throw error
  }
}

const PLAYS = [1, 2, 3]

test.each(
  PLAYS.flatMap((play) =>
    CHANGES.flatMap((change) =>
      (["/clear", "stop"] as const).map((end) => ({ play, change, end })),
    ),
  ),
)(
  "play $play: $change that waits behind a running save as a $end comes holds at the next start",
  async ({ change, end }) => {
    const { saves, clear, stop, topicsAtTheNextStart } = await changeBehindASave(change, BOUND)
    try {
      if (end === "/clear") await clear()
    } finally {
      const stopped = stop()
      saves.open()
      await stopped
      saves.answerAtOnce()
    }
    const topics = await topicsAtTheNextStart()
    expect([OTHER_TEAM, TEAM].filter((topic) => topics.includes(topic))).toEqual(
      change === "follow" ? [OTHER_TEAM, TEAM] : [OTHER_TEAM],
    )
  },
)
