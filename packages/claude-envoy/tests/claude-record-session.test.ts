import { expect, spyOn, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import type { ClaudeKeeper } from "../src/claude-keeper"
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

isolatePaneEnvironment()

const scratch = useScratchState()
const FIRST = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"
const never = (): Promise<never> => new Promise(() => undefined)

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
