import { describe, expect, test } from "bun:test"
import * as fs from "node:fs"
import { join } from "node:path"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  acted,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  started,
  stopped,
  takeDueTimers,
  takeFrame,
  takeHandoffPoll,
  useScheduledClaude,
} from "./scheduled-claude"

mockScheduledFileSystem()
mockScheduledFileWatch()
mockScheduledTimers()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()

const scheduledClaude = useScheduledClaude()

describe("a Claude session in a simulated process", () => {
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
        callsAfter: callsAfter.map(({ process, op, status }) => [process, op, status]),
      }).toEqual({
        beforeTheInterval: [],
        callsBefore: [],
        atTheInterval: ["setInterval due at 60000"],
        callsAfter: [
          ["beat", "subscribe", 200],
          ["beat", "read", 200],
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
    await acted(scheduler, events, "follow", () => session.follow([topic]))
    const beforeFrame = listener.log().length
    await scheduler.inject("events:dispatch-removal", () =>
      dispatchRemoval(events, sessionID, "events-removal", events.process.now(), [topic]),
    )
    const queued = listener.log().length === beforeFrame
    await takeFrame(scheduler, events)
    const removed = session.topics().includes(topic)
    const beforeReconnect = listener.log().length
    await scheduler.inject("events:reconnect", () => events.status("reconnect"))
    await takeFrame(scheduler, events)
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

  test("a session's client refuses every interest call once the session's stop has begun, so none reaches the listener", async () => {
    const sessionID = "ses_claude_stopping"
    const topic = "notifications.team.claude-stopping"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 25, product })
    const stopping = start("stopping", { offset: 1_000 })
    const session = await started(scheduler, stopping, scratchState(), sessionID)
    await stopped(scheduler, stopping, session)
    const afterStop = listener.log().length
    const calls = await scheduler.settled(
      "the calls after the stop",
      stopping.process.run(() =>
        Promise.all(
          [
            () => stopping.client.unsubscribe({ sessionID, topics: [topic] }),
            () => stopping.client.getInterest(sessionID),
          ].map((call) =>
            call().then(
              () => "sent",
              (error: unknown) => (error instanceof Error ? error.name : String(error)),
            ),
          ),
        ),
      ),
    )

    expect({
      calls,
      reached: listener
        .log()
        .slice(afterStop)
        .map(({ op }) => op),
    }).toEqual({
      calls: ["EnvoyStoppingError", "EnvoyStoppingError"],
      reached: [],
    })
  })
})

describe("the handoff on Claude", () => {
  test("a removal that a session had not taken when it was left comes again on the return, and one that it answered `done` does not", async () => {
    const stateDirectory = scratchState()
    const sessionID = "ses_claude_relayed_again"
    const topic = "notifications.dispatch.issue.INFRA-14.>"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 27, product })
    const p = start("p", { offset: 1_000 })
    const session = await started(scheduler, p, stateDirectory, sessionID, { handoffPid: p.pid })
    const returned = async (): Promise<readonly string[]> => {
      const before = p.connection.repliesOn("_INBOX.again").length
      for (const next of [`${sessionID}_b`, sessionID]) {
        await p.handOff(stateDirectory, next)
        await scheduler.advance(250)
        await takeHandoffPoll(scheduler, p)
      }
      for (;;) {
        const frame = scheduler.choices().find(choicesOf("p", "frame"))
        if (frame === undefined) break
        await scheduler.take(frame.id)
      }
      return p.connection.repliesOn("_INBOX.again").slice(before)
    }
    try {
      await acted(scheduler, p, "follow", () => session.follow([topic]))
      await scheduler.inject("p:dispatch-removal", () =>
        dispatchRemoval(p, sessionID, "again", p.process.now(), [topic]),
      )
      const first = await returned()
      const followed = session.topics().includes(topic)
      const second = await returned()

      expect({
        first,
        followed,
        registered: listener.row(sessionID)?.topics.includes(topic),
        second,
      }).toEqual({ first: ["received", "done"], followed: false, registered: false, second: [] })
    } finally {
      await stopped(scheduler, p, session)
    }
  })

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
      await takeHandoffPoll(scheduler, q)
      const afterQ = listener.log().slice(startedAt)
      await takeHandoffPoll(scheduler, p)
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

  test("a Claude visit from A to B and back: a /clear to B and then a /resume of A, each written to the process's handoff file, move the session only once its poll is taken, registering B and deregistering A, then registering A and deregistering B, and the topic that A followed stays with A", async () => {
    const stateDirectory = scratchState()
    const topic = "notifications.team.claude-visit"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 26, product })
    const p = start("p", { offset: 1_000 })
    const session = await started(scheduler, p, stateDirectory, "ses_visit_a", {
      handoffPid: p.pid,
    })
    try {
      await acted(scheduler, p, "follow", () => session.follow([topic]))
      const visitedAt = listener.log().length
      const sentAt = scheduler.sends().length
      const beforePolls: Arrival[][] = []
      for (const next of ["ses_visit_b", "ses_visit_a"]) {
        const writtenAt = listener.log().length
        await p.handOff(stateDirectory, next)
        await scheduler.advance(250)
        beforePolls.push(listener.log().slice(writtenAt))
        await takeHandoffPoll(scheduler, p)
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
        registeredFor: [
          ...new Set(
            registrations
              .filter(({ topics }) => topics.includes(topic))
              .map(({ session }) => session),
          ),
        ],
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
        registeredFor: ["ses_visit_a"],
        deregistered: ["/v1/sessions/ses_visit_a", "/v1/sessions/ses_visit_b"],
        followed: true,
        rows: [true, false],
      })
    } finally {
      await stopped(scheduler, p, session)
    }
  })
})
