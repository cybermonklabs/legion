import { describe, expect, test } from "bun:test"
import * as fs from "node:fs"
import { join } from "node:path"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  type Scheduler,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler"
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model"
import type { ChannelSession, ChannelSessionOptions } from "../src/envoy-channel-server"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  replayStateCommit,
  useScheduledClaude,
} from "./scheduled-claude"

mockScheduledFileSystem({ gate: replayStateCommit })
mockScheduledFileWatch()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()

const scheduledClaude = useScheduledClaude()

const order = (clockMs: number): number => (VIRTUAL_EPOCH + clockMs) * 1_000

const storedOrderOf = (body: unknown): unknown =>
  typeof body === "object" && body !== null && "stored_order" in body
    ? body.stored_order
    : undefined

const numbered = (log: readonly Arrival[], topic: string) =>
  log
    .filter(({ op }) => op === "subscribe" || op === "unsubscribe")
    .map(({ process, op, order, status, body, topics }) => [
      process,
      op,
      order,
      status,
      storedOrderOf(body),
      topics.includes(topic),
    ])

async function started(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  stateDirectory: string,
  sessionID: string,
  extra?: Partial<ChannelSessionOptions>,
): Promise<ChannelSession> {
  const name = claude.process.name
  const { outcome } = await scheduler.inject(`${name}:start`, () =>
    claude.start(stateDirectory, sessionID, extra),
  )
  return await scheduler.drive(`${name}'s start`, outcome, choicesOf(name, "write"))
}

async function stopped(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  session: ChannelSession | undefined,
): Promise<void> {
  if (session === undefined || !claude.process.alive()) return
  await scheduler.drive(
    `${claude.process.name}'s shutdown`,
    claude.process.run(() => session.shutdown()),
    choicesOf(claude.process.name, "write"),
  )
}

async function takeDueTimers(scheduler: Scheduler, process: string): Promise<string[]> {
  const fired: string[] = []
  for (;;) {
    const due = scheduler.choices().find(choicesOf(process, "timer"))
    if (due === undefined) return fired
    fired.push(due.what)
    await scheduler.take(due.id)
  }
}

describe("prototype rows on Claude", () => {
  test("P4: a session in a new process whose clock is behind an earlier life's stored order has its first numbered call refused 409, and its next call lands above that order", async () => {
    const sessionID = "ses_claude_p4"
    const topic = "notifications.team.claude-p4-after-refusal"
    const listener = createListenerModel()
    listener.seedRow(sessionID, {
      order: order(2_000),
      topics: [`notifications.agent.${sessionID}`],
    })
    const { scheduler, start } = scheduledClaude(listener, { seed: 21, product })
    const p4 = start("p4", { offset: 1_000 })
    const session = await started(scheduler, p4, scratchState(), sessionID)
    try {
      const { outcome } = await scheduler.inject("p4:follow", () =>
        p4.process.run(() => session.follow([topic])),
      )
      const followed = await scheduler.drive("p4's follow", outcome, choicesOf("p4", "write"))

      expect({
        calls: numbered(listener.log(), topic),
        added: followed.added,
        row: listener.row(sessionID),
      }).toEqual({
        calls: [
          ["p4", "subscribe", order(1_000), 409, order(2_000), false],
          ["p4", "subscribe", order(2_000) + 1, 200, undefined, true],
        ],
        added: [topic],
        row: {
          order: order(2_000) + 1,
          topics: [`notifications.agent.${sessionID}`, topic],
          shortKeys: [],
          writes: 2,
        },
      })
    } finally {
      await stopped(scheduler, p4, session)
    }
  })

  const P1_TOPIC = "notifications.team.claude-p1-held-removal"

  const p1 = async (savedFirst: boolean) => {
    const sessionID = "ses_claude_p1"
    const topic = P1_TOPIC
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 22, product })
    const first = start("p1", { offset: 1_000 })
    const second = start("p2", { offset: 2_000 })
    const third = start("p3", { offset: 3_000 })
    scheduler.hold(
      ({ process, op, topics }) =>
        process === "p1" && op === "unsubscribe" && topics.includes(topic),
      "before-apply",
    )
    const owedRemoval = async () =>
      (
        await readReplayState(replayStateFile(stateDirectory, sessionID))
      ).state?.unfollowed?.includes(topic) === true
    const one = await started(scheduler, first, stateDirectory, sessionID)
    let two: ChannelSession | undefined
    let three: ChannelSession | undefined
    try {
      const followed = await scheduler.inject("p1:follow", () =>
        first.process.run(() => one.follow([topic])),
      )
      await scheduler.drive("p1's follow", followed.outcome, choicesOf("p1", "write"))
      const { outcome: removing } = await scheduler.inject("p1:unfollow", () =>
        first.process.run(() => one.unfollow([topic])),
      )
      const atTheHold = {
        held: scheduler
          .choices()
          .filter(choicesOf("p1", "call"))
          .map(({ id }) => id.split(":").at(-1)),
        writes: scheduler
          .choices()
          .filter(choicesOf("p1", "write"))
          .map(({ what }) => what),
        owed: await owedRemoval(),
      }
      const owedWrite = scheduler.choices().find(choicesOf("p1", "write"))
      while (savedFirst && !(await owedRemoval())) {
        const write = scheduler.choices().find(choicesOf("p1", "write"))
        await scheduler.take(write?.id ?? "no parked write of p1")
      }
      const owedBeforeP2 = await owedRemoval()
      const heldAt = listener.log().length
      two = await started(scheduler, second, stateDirectory, sessionID)
      const releasedAt = listener.log().length
      if (!savedFirst) await scheduler.take(owedWrite?.id ?? "no parked write")
      const held = scheduler.choices().find(({ id }) => /^call:p1:\d+:release$/.test(id))
      await scheduler.take(held?.id ?? "no held removal")
      const removed = await scheduler.drive("p1's removal", removing, choicesOf("p1", "write"))
      kill(first)
      const killedAt = listener.log().length
      const listenerHeldTopicAtKill = listener.row(sessionID)?.topics.includes(topic) ?? false
      three = await started(scheduler, third, stateDirectory, sessionID)
      const log = listener.log()
      return {
        atTheHold,
        owedBeforeP2,
        calls: numbered(log, topic),
        held: log
          .filter((call) => call.held !== undefined)
          .map(({ process, order, held, holdEnd }) => [process, order, held, holdEnd]),
        whileHeld: [...new Set(log.slice(heldAt, releasedAt).map(({ process }) => process))],
        afterKill: [...new Set(log.slice(killedAt).map(({ process }) => process))],
        refused: removed.refused,
        listenerHeldTopicAtKill,
        rowKeepsTopic: listener.row(sessionID)?.topics.includes(topic) ?? false,
      }
    } finally {
      await stopped(scheduler, third, three)
      await stopped(scheduler, second, two)
    }
  }

  const atTheHold = {
    held: ["release", "fail", "drop"],
    writes: ["replay state replay-ses_claude_p1.json"],
    owed: false,
  }

  test("P1, the owed removal saved first: a removal held at the listener while a second process of the session writes under a newer order is refused 409 by that write, and a restart after its process is killed reads the shared state directory", async () => {
    expect(await p1(true)).toEqual({
      atTheHold,
      owedBeforeP2: true,
      calls: [
        ["p1", "subscribe", order(1_000), 200, undefined, false],
        ["p1", "subscribe", order(1_000) + 1, 200, undefined, true],
        ["p1", "unsubscribe", order(1_000) + 2, 409, order(2_000) + 1, true],
        ["p2", "unsubscribe", order(2_000), 200, undefined, true],
        ["p2", "subscribe", order(2_000) + 1, 200, undefined, false],
        ["p3", "subscribe", order(3_000), 200, undefined, true],
      ],
      held: [["p1", order(1_000) + 2, "before-apply", "released"]],
      whileHeld: ["p2"],
      afterKill: ["p3"],
      refused: [P1_TOPIC],
      listenerHeldTopicAtKill: false,
      rowKeepsTopic: true,
    })
  })

  test("P1, the second process started before the owed removal is saved: p2 reads no owed removal, so its registration keeps the topic, and p1's held removal is refused by that registration's order", async () => {
    expect(await p1(false)).toEqual({
      atTheHold,
      owedBeforeP2: false,
      calls: [
        ["p1", "subscribe", order(1_000), 200, undefined, false],
        ["p1", "subscribe", order(1_000) + 1, 200, undefined, true],
        ["p1", "unsubscribe", order(1_000) + 2, 409, order(2_000), true],
        ["p2", "subscribe", order(2_000), 200, undefined, true],
        ["p3", "subscribe", order(3_000), 200, undefined, true],
      ],
      held: [["p1", order(1_000) + 2, "before-apply", "released"]],
      whileHeld: ["p2"],
      afterKill: ["p3"],
      refused: [P1_TOPIC],
      listenerHeldTopicAtKill: true,
      rowKeepsTopic: true,
    })
  })

  test("a heartbeat fires once virtual time passes the heartbeat interval, and not before", async () => {
    const sessionID = "ses_claude_beat"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 23, product })
    const beat = start("beat", { offset: 1_000 })
    const session = await started(scheduler, beat, scratchState(), sessionID)
    try {
      const registered = listener.log().length
      await scheduler.advance(59_999)
      const beforeTheInterval = await takeDueTimers(scheduler, "beat")
      const callsBefore = listener.log().slice(registered)
      await scheduler.advance(1)
      const atTheInterval = await takeDueTimers(scheduler, "beat")
      const callsAfter = listener.log().slice(registered)

      expect({
        beforeTheInterval: beforeTheInterval.filter((what) => what.startsWith("setInterval")),
        callsBefore,
        atTheInterval: atTheInterval.filter((what) => what.startsWith("setInterval")),
        callsAfter: callsAfter.map(({ process, op, order, status }) => [
          process,
          op,
          order,
          status,
        ]),
      }).toEqual({
        beforeTheInterval: [],
        callsBefore: [],
        atTheInterval: ["setInterval due at 60000"],
        callsAfter: [
          ["beat", "subscribe", order(1_000), 200],
          ["beat", "read", 0, 200],
        ],
      })
    } finally {
      await stopped(scheduler, beat, session)
    }
  })

  test("a Dispatch removal frame and a reconnect status wait for their scheduler choices, and a crash without shutdown runs no later heartbeat", async () => {
    const sessionID = "ses_claude_events"
    const topic = "notifications.dispatch.issue.INFRA-11.>"
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 24, product })
    const events = start("events", { offset: 1_000 })
    const session = await started(scheduler, events, scratchState(), sessionID)
    const followed = await scheduler.inject("events:follow", () =>
      events.process.run(() => session.follow([topic])),
    )
    await scheduler.drive("the follow", followed.outcome, choicesOf("events", "write"))
    const beforeFrame = listener.log().length
    await scheduler.inject("events:dispatch-removal", () =>
      events.relay(sessionID, {
        subject: `notifications.agent.${sessionID}`,
        seq: 1,
        raw: JSON.stringify({
          event_id: "dispatch-remove-events",
          source: "dispatch",
          source_event_id: "remove-events",
          topic: `notifications.agent.${sessionID}`,
          dedupe_key: "dispatch-remove-events",
          issued_at: 1,
          payload_summary: "INFRA-11 subscription removed",
          payload: JSON.stringify({
            issue_key: "INFRA-11",
            type: "subscription.removed",
            actor: { kind: "user", id: "alice" },
            payload: { session_id: sessionID, by: { kind: "user", id: "alice" }, topics: [topic] },
          }),
        }),
        reply: "_INBOX.events.relay.1",
        storedAt: new Date(events.process.now()).toISOString(),
      }),
    )
    const queued = listener.log().length === beforeFrame
    const frame = scheduler.choices().find(choicesOf("events", "frame"))
    await scheduler.take(frame?.id ?? "no queued removal frame")
    for (;;) {
      const write = scheduler.choices().find(choicesOf("events", "write"))
      if (write === undefined) break
      await scheduler.take(write.id)
    }
    const removed = session.topics().includes(topic)
    const beforeReconnect = listener.log().length
    await scheduler.inject("events:reconnect", () => events.status("reconnect"))
    const status = scheduler.choices().find(choicesOf("events", "frame"))
    await scheduler.take(status?.id ?? "no queued reconnect")
    const reconnect = listener
      .log()
      .slice(beforeReconnect)
      .map(({ process, op }) => [process, op])
    kill(events)
    const beforeAdvance = listener.log().length
    await scheduler.advance(60_000)

    expect({
      queued,
      removed,
      rowRemoved: listener.row(sessionID)?.topics.includes(topic),
      reconnect,
      afterCrash: listener.log().length - beforeAdvance,
      heartbeatChoices: scheduler.choices().filter(choicesOf("events", "timer")),
    }).toEqual({
      queued: true,
      removed: false,
      rowRemoved: false,
      reconnect: [["events", "subscribe"]],
      afterCrash: 0,
      heartbeatChoices: [],
    })
  })
})

async function takeWrites(scheduler: Scheduler, process: string): Promise<void> {
  for (;;) {
    const write = scheduler.choices().find(choicesOf(process, "write"))
    if (write === undefined) return
    await scheduler.take(write.id)
  }
}

function pollOf(scheduler: Scheduler, process: string): string {
  return (
    scheduler
      .choices()
      .find(
        (choice) =>
          choice.kind === "timer" &&
          choice.process === process &&
          choice.what.startsWith("watchFile "),
      )?.id ?? `no handoff poll of ${process} is due`
  )
}

describe("the handoff on Claude", () => {
  test("each Claude process polls its own handoff file as a scheduler choice: a /clear written to one process's file moves only that process to the new session id once its poll is taken, another process's start keeps that file, and the other process's poll moves nothing", async () => {
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 25, product })
    const p = start("p", { offset: 1_000 })
    const q = start("q", { offset: 2_000 })
    const one = await started(scheduler, p, stateDirectory, "ses_poll_a", { handoffPid: p.pid })
    await p.handOff(stateDirectory, "ses_poll_b")
    const two = await started(scheduler, q, stateDirectory, "ses_poll_q", { handoffPid: q.pid })
    try {
      const handoffFiles = fs.readdirSync(join(stateDirectory, "sessions"))
      const startedAt = listener.log().length
      const sentAt = scheduler.sends().length
      await scheduler.advance(250)
      const polls = scheduler
        .choices()
        .filter(({ kind, what }) => kind === "timer" && what.startsWith("watchFile "))
        .map(({ process, what }) => [
          process,
          what.slice(stateDirectory.length + "watchFile ".length),
        ])
      await scheduler.take(pollOf(scheduler, "q"))
      await takeWrites(scheduler, "q")
      const afterQ = listener.log().slice(startedAt)
      await scheduler.take(pollOf(scheduler, "p"))
      await takeWrites(scheduler, "p")
      const moved = listener.log().slice(startedAt)

      expect({
        handoffFiles,
        polls,
        afterQ,
        registered: [
          ...new Set(
            moved
              .filter(({ op }) => op === "subscribe")
              .map(({ process, session }) => `${process} ${session}`),
          ),
        ],
        deregistered: scheduler
          .sends()
          .slice(sentAt)
          .filter(({ method }) => method === "DELETE")
          .map(({ process, path }) => `${process} ${path}`),
      }).toEqual({
        handoffFiles: [String(p.pid)],
        polls: [
          ["p", `/sessions/${p.pid}/session-id due at 250`],
          ["q", `/sessions/${q.pid}/session-id due at 250`],
        ],
        afterQ: [],
        registered: ["p ses_poll_b"],
        deregistered: ["p /v1/sessions/ses_poll_a"],
      })
    } finally {
      await stopped(scheduler, q, two)
      await stopped(scheduler, p, one)
    }
  })

  test("a Claude visit from A to B and back: a /clear to B and then a /resume of A, each written to the process's handoff file, move the session only once its poll is taken, registering B and deregistering A, then registering A and deregistering B, with the followed topic carried both ways", async () => {
    const stateDirectory = scratchState()
    const topic = "notifications.team.claude-visit"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 26, product })
    const p = start("p", { offset: 1_000 })
    const session = await started(scheduler, p, stateDirectory, "ses_visit_a", {
      handoffPid: p.pid,
    })
    try {
      const followed = await scheduler.inject("p:follow", () =>
        p.process.run(() => session.follow([topic])),
      )
      await scheduler.drive("p's follow", followed.outcome, choicesOf("p", "write"))
      const visitedAt = listener.log().length
      const sentAt = scheduler.sends().length
      const beforePolls: Arrival[][] = []
      for (const next of ["ses_visit_b", "ses_visit_a"]) {
        const writtenAt = listener.log().length
        await p.handOff(stateDirectory, next)
        await scheduler.advance(250)
        beforePolls.push(listener.log().slice(writtenAt))
        await scheduler.take(pollOf(scheduler, "p"))
        await takeWrites(scheduler, "p")
      }
      const registrations = listener
        .log()
        .slice(visitedAt)
        .filter(({ op }) => op === "subscribe")

      expect({
        beforePolls,
        sessions: registrations
          .map(({ session }) => session)
          .filter((each, index, all) => each !== all[index - 1]),
        carried: registrations.every(({ topics }) => topics.includes(topic)),
        deregistered: scheduler
          .sends()
          .slice(sentAt)
          .filter(({ method }) => method === "DELETE")
          .map(({ path }) => path),
        followed: session.topics().includes(topic),
        rows: ["ses_visit_a", "ses_visit_b"].map((id) => listener.row(id)?.topics.includes(topic)),
      }).toEqual({
        beforePolls: [[], []],
        sessions: ["ses_visit_b", "ses_visit_a"],
        carried: true,
        deregistered: ["/v1/sessions/ses_visit_a", "/v1/sessions/ses_visit_b"],
        followed: true,
        rows: [true, true],
      })
    } finally {
      await stopped(scheduler, p, session)
    }
  })
})
