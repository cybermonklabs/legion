import { describe, expect, test } from "bun:test"
import { mkdirSync, readFileSync, renameSync, rmdirSync, writeFileSync } from "node:fs"
import { basename, join } from "node:path"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  act,
  acted,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  mail,
  started,
  stopped,
  takeDueTimers,
  takeFrame,
  takeHandoffPoll,
  useScheduledClaude,
} from "./scheduled-claude"

function replayStateCommit(name: string, args: readonly unknown[]): string | undefined {
  if (name !== "rename") return undefined
  const file = basename(String(args[1]))
  return file.startsWith("replay-") ? `replay state ${file}` : undefined
}

mockScheduledFileSystem(replayStateCommit)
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

const HEARTBEAT_MS = 60_000

const removalsOf = (log: readonly Arrival[]) =>
  log.filter(({ op }) => op === "unsubscribe").map(({ topics }) => topics)

const removes =
  (topic: string) =>
  ({ op, topics }: Arrival): boolean =>
    op === "unsubscribe" && topics.includes(topic)

describe("what a Claude session follows, at the listener and across a restart", () => {
  test("a crash between the two writes of one follow, in a session without records, loses neither the follow nor a message that is sent while no process runs", async () => {
    const sessionID = "ses_rows_crash_between_writes"
    const topic = "notifications.team.rows-crash-between-writes"
    const label = "rows-crash-between-writes-mail"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 61, product })
    const claude = start("p1", { offset: 1_000, records: false })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const nextWrite = () => scheduler.choices().find(choicesOf("p1", "write"))
    for (let write = nextWrite(); write !== undefined; write = nextWrite()) {
      await scheduler.take(write.id)
    }
    await act(scheduler, claude, "follow", () => session.follow([topic]))
    await scheduler.take(nextWrite()?.id ?? "no first write of the follow")
    const { state, consumer } = await readReplayState(replayStateFile(stateDirectory, sessionID))
    const atTheCrash = {
      ledger: state?.topics.includes(topic),
      consumer: Object.hasOwn(consumer?.follows ?? {}, topic),
      secondWriteWaits: nextWrite() !== undefined,
      registered: listener.row(sessionID)?.topics.includes(topic),
    }
    kill(claude)
    await scheduler.advance(20 * 60_000)
    const notifier = new FakeNotifier()
    const restart = start("p2", { offset: 2_000, records: false })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID, { notifier })
    try {
      const sentAt = restart.process.now() - 10 * 60_000
      await scheduler.inject("p2:mail", () => mail(restart, sessionID, label, 1, sentAt, topic))
      await takeFrame(scheduler, restart)

      expect(atTheCrash).toEqual({
        ledger: true,
        consumer: false,
        secondWriteWaits: true,
        registered: true,
      })
      expect({
        followed: restarted.topics().includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic),
        shown: notifier.notifications.filter(({ content }) => content.includes(label)).length,
      }).toEqual({ followed: true, registered: true, shown: 1 })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test("a topic that a killed process's late registration puts back on the row, after the next process left it, is not followed by the process after that", async () => {
    const sessionID = "ses_rows_late_registration"
    const topic = "notifications.team.rows-late-registration"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 70, product })
    const registered = () => listener.row(sessionID)?.topics.includes(topic)
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => session.follow([topic]))
    const heartbeat = listener.holdNext(({ op }) => op === "subscribe", "before-apply")
    await scheduler.advance(HEARTBEAT_MS)
    await takeDueTimers(scheduler, "p1")
    await heartbeat.reached
    kill(first)
    const second = start("p2", { offset: 2_000 })
    const resumed = await started(scheduler, second, stateDirectory, sessionID)
    await acted(scheduler, second, "unfollow", () => resumed.unfollow([topic]))
    const onTheRow = [registered()]
    heartbeat.release()
    await scheduler.settle()
    onTheRow.push(registered())
    kill(second)
    const third = start("p3", { offset: 3_000 })
    const last = await started(scheduler, third, stateDirectory, sessionID)
    try {
      onTheRow.push(registered())
      expect({ onTheRow, followed: last.topics().includes(topic) }).toEqual({
        onTheRow: [false, true, false],
        followed: false,
      })
    } finally {
      await stopped(scheduler, third, last)
    }
  })

  test("a heartbeat that releases a wildcard the session does not follow leaves the base topic it follows on the listener's row", async () => {
    const sessionID = "ses_rows_heartbeat_wildcard"
    const base = "notifications.dispatch.issue.INFRA-31"
    const wildcard = "notifications.dispatch.issue.INFRA.INFRA-31.>"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 62, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      await acted(scheduler, claude, "follow", () => session.follow([base]))
      listener.seedRow(sessionID, [...(listener.row(sessionID)?.topics ?? []), wildcard])
      scheduler.hold(({ op }) => op === "unsubscribe", "after-apply")
      await scheduler.advance(HEARTBEAT_MS)
      while (removalsOf(listener.log()).length === 0) {
        const next = scheduler.choices().find(choicesOf("p1", "timer"))
        await scheduler.take(next?.id ?? "no heartbeat release at the listener")
      }
      const registered = listener.row(sessionID)?.topics
      const held = scheduler.choices().find(({ id }) => id.endsWith(":release"))
      await scheduler.take(held?.id ?? "no held release")

      expect({
        followed: session.topics().includes(base),
        registered: registered?.includes(base),
      }).toEqual({ followed: true, registered: true })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a Dispatch removal of a topic and its wildcard, stored before the topic was followed again, removes only the wildcard, here and at the listener", async () => {
    const sessionID = "ses_rows_stale_wildcard"
    const base = "notifications.dispatch.issue.INFRA-32"
    const wildcard = `${base}.>`
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 63, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow-wildcard", () => session.follow([wildcard]))
      await acted(scheduler, claude, "unfollow-base", () => session.unfollow([base]))
      await scheduler.advance(20 * 60_000)
      await acted(scheduler, claude, "follow-base", () => session.follow([base]))
      await scheduler.inject("p1:stale-removal", () =>
        dispatchRemoval(claude, sessionID, "stale", followedAt + 10 * 60_000, [base, wildcard]),
      )
      await takeFrame(scheduler, claude)

      expect({
        followed: [base, wildcard].map((topic) => session.topics().includes(topic)),
        registered: [base, wildcard].map((topic) =>
          listener.row(sessionID)?.topics.includes(topic),
        ),
      }).toEqual({
        followed: [true, false],
        registered: [true, false],
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a person's removal that is older than a restored follow leaves it, where the listener's row holds the topic in both spellings and the saved list has no mark", async () => {
    const sessionID = "ses_rows_restored_in_both_spellings"
    const legacy = "notifications.dispatch.issue.INFRA-78"
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-78"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, records } = scheduledClaude(listener, { seed: 401, product })
    const first = start("p1", { offset: 10 * 60_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => session.follow([legacy]))
    const followedAt = first.process.now()
    await stopped(scheduler, first, session)
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, legacy, qualified])
    const own = records(sessionID)
    const older = JSON.stringify(own).replaceAll(/,?"rowTaken":true/g, "")
    expect({
      marked: older !== JSON.stringify(own),
      names: older.includes(legacy),
    }).toEqual({ marked: true, names: true })
    own.splice(0, own.length, ...JSON.parse(older))
    const second = start("p2", { offset: 40 * 60_000 })
    const restarted = await started(scheduler, second, stateDirectory, sessionID)
    try {
      dispatchRemoval(second, sessionID, "rows-older-removal", followedAt - 60_000, [legacy], 9)
      await takeFrame(scheduler, second)
      await scheduler.settle()
      const held = (topics: readonly string[] = []) =>
        topics.some((topic) => topic === legacy || topic === qualified)

      expect({
        followed: held(restarted.topics()),
        row: held(listener.row(sessionID)?.topics),
      }).toEqual({ followed: true, row: true })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })

  test("a topic followed again while its removal waits at the listener stays followed, though an older Dispatch removal of it arrives in between", async () => {
    const sessionID = "ses_rows_held_refollow"
    const topic = "notifications.dispatch.issue.INFRA-33"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 64, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    const held = listener.holdNext(removes(topic), "before-apply")
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      await scheduler.advance(10 * 60_000)
      const removedAt = claude.process.now()
      const { pending: removing } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      await scheduler.advance(4_000)
      const { pending: following } = await act(scheduler, claude, "follow-again", () =>
        session.follow([topic]),
      )
      const followedWhileHeld = session.topics().includes(topic)
      await scheduler.inject("p1:stale-removal", () =>
        dispatchRemoval(claude, sessionID, "stale", removedAt + 1_000, [topic]),
      )
      await takeFrame(scheduler, claude)
      await held.reached
      held.release()
      const removed = await scheduler.settled("p1's unfollow", removing)
      await scheduler.settled("p1's follow again", following)

      expect({
        followedWhileHeld,
        removed,
        followed: session.topics().includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic),
      }).toEqual({
        followedWhileHeld: true,
        removed: { removed: [topic], kept: [] },
        followed: true,
        registered: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a person's removal that the listener takes at last leaves no debt of a later unfollow of its topic that was refused before", async () => {
    const sessionID = "ses_rows_paid_with_a_repeat"
    const topic = "notifications.dispatch.issue.INFRA-34"
    const listener = createListenerModel()
    const { scheduler, start, saved } = scheduledClaude(listener, { seed: 66, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    let isDown = true
    listener.holdEvery(removes(topic), "before-apply", (hold) =>
      isDown ? hold.fail(503) : hold.release(),
    )
    const debt = () => saved(sessionID).state?.unfollowed ?? []
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      await scheduler.inject("p1:removal", () =>
        dispatchRemoval(claude, sessionID, "removal", claude.process.now(), [topic]),
      )
      await takeFrame(scheduler, claude)
      const { pending: following } = await act(scheduler, claude, "follow-again", () =>
        session.follow([topic]),
      )
      const { pending: removing } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      const [, { registration_error: error }] = await scheduler.drive(
        "p1's follow and unfollow",
        Promise.all([following, removing]),
        ({ kind, process }) => kind === "advance" || (kind === "timer" && process === "p1"),
      )
      const owed = debt()
      isDown = false
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect({ isRefused: error !== undefined, owed, left: debt() }).toEqual({
        isRefused: true,
        owed: [topic],
        left: [],
      })
      expect(listener.row(sessionID)?.topics).not.toContain(topic)
    } finally {
      isDown = false
      await stopped(scheduler, claude, session)
    }
  })

  test("an unfollow that the listener applies after the client gave it up and the topic was followed again takes the topic off the row only until the next heartbeat", async () => {
    const sessionID = "ses_rows_late_unfollow"
    const topic = "notifications.team.rows-late-unfollow"
    const listener = createListenerModel({ age: "older" })
    const { scheduler, start } = scheduledClaude(listener, { seed: 65, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    let toHold = 1
    scheduler.hold((arrival) => removes(topic)(arrival) && toHold-- > 0, "before-apply")
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      const { pending } = await act(scheduler, claude, "unfollow", () => session.unfollow([topic]))
      const removed = await scheduler.drive(
        "p1's unfollow",
        pending,
        ({ kind, process }) => kind === "advance" || (kind === "timer" && process === "p1"),
      )
      await acted(scheduler, claude, "follow-again", () => session.follow([topic]))
      const registered = [listener.row(sessionID)?.topics.includes(topic)]
      const late = scheduler.choices().find(({ id }) => id.endsWith(":release"))
      if (late !== undefined) await scheduler.take(late.id)
      registered.push(listener.row(sessionID)?.topics.includes(topic))
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")
      registered.push(listener.row(sessionID)?.topics.includes(topic))

      expect({
        removed,
        ends: listener
          .log()
          .filter(removes(topic))
          .map(({ end }) => end),
      }).toEqual({ removed: { removed: [topic], kept: [] }, ends: ["aborted", "answered"] })
      expect({ registered, followed: session.topics().includes(topic) }).toEqual({
        registered: [true, false, true],
        followed: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test.each([
    ["a topic that it followed already", true],
    ["a new topic", false],
  ] as const)(
    "the agent is shown a person's removal that ends its follow of %s, after the answer to that follow",
    async (_what, isFollowed) => {
      const sessionID = `ses_rows_told_${isFollowed}`
      const topic = "notifications.dispatch.issue.INFRA-36"
      const label = "rows-told-removal"
      const listener = createListenerModel()
      const { scheduler, start } = scheduledClaude(listener, { seed: 69, product })
      const claude = start("p1", { offset: 1_000 })
      const notifier = new FakeNotifier()
      const session = await started(scheduler, claude, scratchState(), sessionID, { notifier })
      const shown = () =>
        notifier.notifications.filter((notification) =>
          JSON.stringify(notification).includes(label),
        ).length
      try {
        if (isFollowed) await acted(scheduler, claude, "follow", () => session.follow([topic]))
        await scheduler.advance(60_000)
        const removalAt = claude.process.now()
        await scheduler.advance(1_000)
        const { added, already } = await acted(scheduler, claude, "follow-again", () =>
          session.follow([topic]),
        )
        const shownAtAnswer = shown()
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(claude, sessionID, label, removalAt, [topic]),
        )
        await takeFrame(scheduler, claude)
        await scheduler.settle()
        expect({
          answer: [added, already, shownAtAnswer],
          followed: session.topics().includes(topic),
          row: listener.row(sessionID)?.topics.includes(topic),
          shown: shown(),
        }).toEqual({
          answer: isFollowed ? [[], [topic], 0] : [[topic], [], 0],
          followed: false,
          row: false,
          shown: 1,
        })
      } finally {
        await stopped(scheduler, claude, session)
      }
    },
  )

  test("a person's removal ends a topic that the agent followed again before it, though the clock was set back before that follow", async () => {
    const sessionID = "ses_rows_clock_back"
    const topic = "notifications.dispatch.issue.INFRA-35"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 68, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      await scheduler.lag(claude.process, -2_000)
      await acted(scheduler, claude, "follow-again", () => session.follow([topic]))
      await scheduler.inject("p1:removal", () =>
        dispatchRemoval(claude, sessionID, "removal", claude.process.now(), [topic]),
      )
      await takeFrame(scheduler, claude)
      await scheduler.settle()
      expect({
        followed: session.topics().includes(topic),
        row: listener.row(sessionID)?.topics.includes(topic),
      }).toEqual({ followed: false, row: false })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a Dispatch removal of a wildcard removes the wildcard and its base topic, and a restart follows neither again", async () => {
    const sessionID = "ses_rows_wildcard_removed"
    const wildcard = "notifications.dispatch.issue.INFRA-13.>"
    const base = "notifications.dispatch.issue.INFRA-13"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 70, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    await acted(scheduler, claude, "follow", () => session.follow([wildcard]))
    await scheduler.inject("p1:wildcard-removal", () =>
      dispatchRemoval(claude, sessionID, "removal", claude.process.now(), [wildcard]),
    )
    await takeFrame(scheduler, claude)
    const kept = (topics: readonly string[] | undefined) =>
      topics?.filter((topic) => topic === base || topic === wildcard)
    const afterRemoval = [kept(session.topics()), kept(listener.row(sessionID)?.topics)]
    kill(claude)
    const restart = start("p2", { offset: 2_000 })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID)
    try {
      expect(afterRemoval).toEqual([[], []])
      expect({
        followed: kept(restarted.topics()),
        registered: kept(listener.row(sessionID)?.topics),
      }).toEqual({ followed: [], registered: [] })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test("an unfollow that failed is sent again by the process that restarts after a crash, so the listener's row loses the topic", async () => {
    const sessionID = "ses_rows_owed_at_restart"
    const topic = "notifications.team.rows-owed-at-restart"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 67, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    await acted(scheduler, claude, "follow", () => session.follow([topic]))
    const failing = listener.holdNext(removes(topic), "before-apply")
    const { pending } = await act(scheduler, claude, "unfollow", () => session.unfollow([topic]))
    await failing.reached
    failing.fail(400)
    const failed = await scheduler.settled("p1's unfollow", pending)
    const registeredAtTheCrash = listener.row(sessionID)?.topics.includes(topic)
    kill(claude)
    const restart = start("p2", { offset: 2_000 })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID)
    try {
      expect({ failed, registeredAtTheCrash }).toEqual({
        failed: {
          removed: [topic],
          kept: [],
          registration_error: expect.stringContaining("failed this call with status 400"),
        },
        registeredAtTheCrash: true,
      })
      expect({
        followed: restarted.topics().includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic),
      }).toEqual({ followed: false, registered: false })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test("a topic that the user unfollows while its wildcard stays followed stays gone, here and at the listener, before and after a restart", async () => {
    const sessionID = "ses_rows_wildcard_only"
    const base = "notifications.dispatch.issue.INFRA-34"
    const wildcard = `${base}.>`
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 68, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const seen = (topics: readonly string[] = []) =>
      topics.filter((topic) => topic === base || topic === wildcard)
    await acted(scheduler, claude, "follow", () => session.follow([wildcard]))
    await acted(scheduler, claude, "unfollow-base", () => session.unfollow([base]))
    await scheduler.advance(HEARTBEAT_MS)
    await takeDueTimers(scheduler, "p1")
    const beforeTheRestart = {
      followed: seen(session.topics()),
      registered: seen(listener.row(sessionID)?.topics),
    }
    await stopped(scheduler, claude, session)
    const restart = start("p2", { offset: 2_000 })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID)
    try {
      const afterTheRestart = {
        followed: seen(restarted.topics()),
        registered: seen(listener.row(sessionID)?.topics),
      }

      expect({ beforeTheRestart, afterTheRestart }).toEqual({
        beforeTheRestart: { followed: [wildcard], registered: [wildcard] },
        afterTheRestart: { followed: [wildcard], registered: [wildcard] },
      })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test("a topic followed by its own name stays when its wide form is unfollowed at a listener that does not answer, also after a crash", async () => {
    const sessionID = "ses_rows_named_beside_wide"
    const topic = "notifications.team.rows-named"
    const wide = `${topic}.>`
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 107, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    const seen = (topics: readonly string[] = []) =>
      [topic, wide].filter((each) => topics.includes(each))
    await acted(scheduler, first, "follow", () => session.follow([topic, wide]))
    const held = listener.holdNext(removes(wide), "before-apply")
    await act(scheduler, first, "unfollow-wide", () => session.unfollow([wide]))
    const { topics: asked } = await held.reached
    const beforeTheCrash = seen(session.topics())
    kill(first)
    held.drop()
    const restart = start("p2", { offset: 2_000 })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID)
    try {
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p2")

      expect({
        asked,
        beforeTheCrash,
        followed: seen(restarted.topics()),
        registered: seen(listener.row(sessionID)?.topics),
      }).toEqual({
        asked: [wide],
        beforeTheCrash: [topic],
        followed: [topic],
        registered: [topic],
      })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test("an unfollow of a Dispatch topic in one spelling ends a follow in the other one, here and at the listener", async () => {
    const sessionID = "ses_rows_two_spellings"
    const legacy = "notifications.dispatch.issue.INFRA-35"
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-35"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 69, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    const seen = (topics: readonly string[] = []) =>
      topics.filter((topic) => topic === legacy || topic === qualified)
    try {
      await acted(scheduler, claude, "follow", () => session.follow([legacy, qualified]))
      await acted(scheduler, claude, "unfollow", () => session.unfollow([qualified]))
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect({
        followed: seen(session.topics()),
        registered: seen(listener.row(sessionID)?.topics),
      }).toEqual({ followed: [], registered: [] })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a topic unfollowed in one spelling and followed again in the other one stays on the listener's row through a heartbeat, while its wildcard is followed", async () => {
    const sessionID = "ses_rows_followed_in_twin"
    const legacy = "notifications.dispatch.issue.INFRA-36"
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-36"
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 71, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    const isRegistered = () =>
      listener.row(sessionID)?.topics.some((topic) => topic === legacy || topic === qualified)
    try {
      await acted(scheduler, claude, "follow-wildcard", () => session.follow([`${legacy}.>`]))
      await acted(scheduler, claude, "unfollow", () => session.unfollow([legacy]))
      await acted(scheduler, claude, "follow-again", () => session.follow([qualified]))
      const beforeTheHeartbeat = isRegistered()
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect({
        followed: session.topics().includes(qualified),
        beforeTheHeartbeat,
        afterTheHeartbeat: isRegistered(),
      }).toEqual({ followed: true, beforeTheHeartbeat: true, afterTheHeartbeat: true })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("a removal that waits behind a held call when a /clear gives the session a new id sends nothing for the new id", async () => {
    const sessionID = "ses_rows_waiting_clear"
    const cleared = "ses_rows_waiting_clear_b"
    const topic = "notifications.team.rows-waiting-clear"
    const other = "notifications.team.rows-waiting-clear-other"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start } = scheduledClaude(listener, { seed: 66, product })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID, {
      handoffPid: claude.pid,
    })
    const blocking = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(other),
      "before-apply",
    )
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      const { pending: following } = await act(scheduler, claude, "follow-other", () =>
        session.follow([other]),
      )
      await blocking.reached
      const { pending: removing } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      const sentBeforeTheClear = removalsOf(listener.log())
      await act(scheduler, claude, "clear", () => claude.handOff(stateDirectory, cleared))
      await scheduler.advance(250)
      await takeHandoffPoll(scheduler, claude)
      blocking.release()
      await scheduler.settled("p1's waiting acts", Promise.allSettled([following, removing]))

      expect({
        sentBeforeTheClear,
        removedForTheNewID: listener
          .log()
          .filter(({ op, session: named }) => op === "unsubscribe" && named === cleared)
          .map(({ topics }) => topics),
        registered: listener.row(cleared)?.topics.includes(topic),
      }).toEqual({ sentBeforeTheClear: [], removedForTheNewID: [], registered: false })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })
})

describe("a follow whose registration waits behind another one's", () => {
  test.each(["a kill and a restart", "a move to another session and back"] as const)(
    "it is saved with the time it was asked for, so an older removal does not end it after %s",
    async (end) => {
      const isKilled = end === "a kill and a restart"
      const sessionID = `ses_rows_waiting_time_${isKilled}`
      const topic = "notifications.dispatch.issue.INFRA-97"
      const other = "notifications.team.rows-waiting-time"
      const stateDirectory = scratchState()
      const listener = createListenerModel()
      const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 92, product })
      const first = start("p1", { offset: 1_000 })
      const session = await started(scheduler, first, stateDirectory, sessionID, {
        handoffPid: first.pid,
      })
      const removalAt = first.process.now()
      await scheduler.advance(30_000)
      const holding = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(other),
        "before-apply",
      )
      await act(scheduler, first, "follow-other", () => session.follow([other]))
      await holding.reached
      const askedAt = first.process.now()
      await act(scheduler, first, "follow", () => session.follow([topic]))
      const { state, position } = saved(sessionID)
      let [claude, current] = [first, session]
      if (isKilled) {
        kill(first)
        claude = start("p2", { offset: 1_000 })
        current = await started(scheduler, claude, stateDirectory, sessionID)
      } else {
        for (const next of [`${sessionID}_other`, sessionID]) {
          await first.handOff(stateDirectory, next)
          await scheduler.advance(250)
          await takeDueTimers(scheduler, "p1")
          holding.release()
          await scheduler.settle()
        }
      }
      try {
        const restored = current.topics().includes(topic)
        dispatchRemoval(claude, sessionID, "rows-older-removal", removalAt, [topic], 9)
        await takeFrame(scheduler, claude)
        await scheduler.advance(HEARTBEAT_MS)
        await takeDueTimers(scheduler, claude.process.name)

        expect({
          saved: [state?.topics.includes(topic), position?.follows[topic]],
          restored,
          followed: current.topics().includes(topic),
          row: listener.row(sessionID)?.topics.includes(topic),
        }).toEqual({ saved: [true, askedAt], restored: true, followed: true, row: true })
      } finally {
        await stopped(scheduler, claude, current)
      }
    },
  )
})

describe("a follow made while a session is still opening", () => {
  test("it is saved with the time it was asked for, so an older removal does not end it after a kill and a restart", async () => {
    const sessionID = "ses_rows_opening_time"
    const topic = "notifications.dispatch.issue.INFRA-98"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 95, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID, {
      handoffPid: first.pid,
    })
    const removalAt = first.process.now()
    await scheduler.advance(30_000)
    const opening = `${sessionID}_next`
    const reading = listener.holdNext(
      ({ op, session: named }) => op === "read" && named === opening,
      "before-apply",
    )
    await first.handOff(stateDirectory, opening)
    await scheduler.advance(250)
    await takeDueTimers(scheduler, "p1")
    await reading.reached
    const askedAt = first.process.now()
    await act(scheduler, first, "follow", () => session.follow([topic]))
    reading.release()
    await scheduler.settle()
    const { state, position } = saved(opening)
    kill(first)
    const second = start("p2", { offset: 1_000 })
    const restarted = await started(scheduler, second, stateDirectory, opening)
    try {
      dispatchRemoval(second, opening, "rows-older-removal", removalAt, [topic], 9)
      await takeFrame(scheduler, second)
      await scheduler.settle()

      expect({
        saved: [state?.topics.includes(topic), position?.follows[topic]],
        followed: restarted.topics().includes(topic),
        row: listener.row(opening)?.topics.includes(topic),
      }).toEqual({ saved: [true, askedAt], followed: true, row: true })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })

  test("it is saved with its own time after an unfollow, so a removal asked before it does not end it after a kill and a restart", async () => {
    const sessionID = "ses_rows_opening_again"
    const topic = "notifications.dispatch.issue.INFRA-98"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 95, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID, {
      handoffPid: first.pid,
    })
    const opening = `${sessionID}_next`
    const reading = listener.holdNext(
      ({ op, session: named }) => op === "read" && named === opening,
      "before-apply",
    )
    await first.handOff(stateDirectory, opening)
    await scheduler.advance(250)
    await takeDueTimers(scheduler, "p1")
    await reading.reached
    void act(scheduler, first, "first follow", () => session.follow([topic]))
    await scheduler.settle()
    void act(scheduler, first, "unfollow", () => session.unfollow([topic]))
    await scheduler.settle()
    await scheduler.advance(20_000)
    const removalAt = first.process.now()
    await scheduler.advance(20_000)
    const askedAt = first.process.now()
    void act(scheduler, first, "follow", () => session.follow([topic]))
    await scheduler.settle()
    reading.release()
    await scheduler.settle()
    const { state, position } = saved(opening)
    kill(first)
    const second = start("p2", { offset: 1_000 })
    const restarted = await started(scheduler, second, stateDirectory, opening)
    try {
      dispatchRemoval(second, opening, "rows-older-removal", removalAt, [topic], 9)
      await takeFrame(scheduler, second)
      await scheduler.settle()

      expect({
        saved: [state?.topics.includes(topic), position?.follows[topic]],
        followed: restarted.topics().includes(topic),
        row: listener.row(opening)?.topics.includes(topic),
      }).toEqual({ saved: [true, askedAt], followed: true, row: true })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })
})

describe("a topic that is asked for again after a person asked to remove it", () => {
  test("the topic stays where the removal arrives only after a restart, and the agent is shown the removal", async () => {
    const sessionID = "ses_rows_asked_again"
    const label = "rows-asked-again-removal"
    const topic = "notifications.dispatch.issue.INFRA-99"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 96, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => session.follow([topic]))
    await scheduler.advance(120_000)
    const removalAt = first.process.now()
    await scheduler.advance(60_000)
    await acted(scheduler, first, "follow-again", () => session.follow([topic]))
    kill(first)
    const second = start("p2", { offset: 1_000 })
    const notifier = new FakeNotifier()
    const restarted = await started(scheduler, second, stateDirectory, sessionID, { notifier })
    try {
      const restored = restarted.topics().includes(topic)
      dispatchRemoval(second, sessionID, label, removalAt, [topic], 9)
      await takeFrame(scheduler, second)
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p2")

      expect({
        restored,
        followed: restarted.topics().includes(topic),
        row: listener.row(sessionID)?.topics.includes(topic),
        shown: notifier.notifications.filter(({ eventId }) => eventId === label).length,
      }).toEqual({ restored: true, followed: true, row: true, shown: 1 })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })
})

describe("a follow after a move to another session and back", () => {
  test.each([
    ["the other session never followed it", false],
    ["the other session followed it later", true],
  ] as const)(
    "a removal ends an older follow after a move away and back, %s",
    async (_n, inOther) => {
      const sessionID = `ses_rev_a_${inOther}`
      const other = `ses_rev_b_${inOther}`
      const topic = "notifications.dispatch.issue.INFRA-41"
      const stateDirectory = scratchState()
      const listener = createListenerModel()
      const { scheduler, start } = scheduledClaude(listener, { seed: 91, product })
      const claude = start("p1", { offset: 1_000 })
      const session = await started(scheduler, claude, stateDirectory, sessionID, {
        handoffPid: claude.pid,
      })
      const move = async (id: string) => {
        const { pending } = await act(scheduler, claude, `move-${id}`, async () => {
          await claude.handOff(stateDirectory, id)
          await claude.adopts(id)
        })
        let done = false
        void pending.then(() => {
          done = true
        })
        for (let poll = 0; poll < 40 && !done; poll += 1) {
          for (;;) {
            const next = scheduler.choices().find((c) => c.kind !== "kill" && c.kind !== "timer")
            if (next === undefined) break
            await scheduler.take(next.id)
          }
          await scheduler.advance(250)
          const due = scheduler.choices().find((c) => c.kind === "timer")
          if (due !== undefined) await scheduler.take(due.id)
          await scheduler.settle()
        }
        await scheduler.settled(`the move to ${id}`, pending)
      }
      try {
        await acted(scheduler, claude, "f1", () => session.follow([topic]))
        await scheduler.advance(120_000)
        const askedAt = claude.process.now()
        await scheduler.advance(120_000)
        await move(other)
        if (inOther) await acted(scheduler, claude, "f2", () => session.follow([topic]))
        await scheduler.advance(120_000)
        await move(sessionID)
        await scheduler.settle()
        expect(session.topics().includes(topic), "setup: followed after the return").toBe(true)
        dispatchRemoval(claude, sessionID, "rev-removal", askedAt, [topic], 9)
        await takeFrame(scheduler, claude)
        await scheduler.advance(HEARTBEAT_MS)
        await takeDueTimers(scheduler, "p1")
        await scheduler.settle()
        expect({
          followed: session.topics().includes(topic),
          row: listener.row(sessionID)?.topics.includes(topic),
        }).toEqual({ followed: false, row: false })
      } finally {
        await stopped(scheduler, claude, session)
      }
    },
  )
})

describe("a follow in a second process of the session, after the first process left the topic", () => {
  const topic = "notifications.dispatch.issue.INFRA.INFRA-80"
  const followChanges = (records: readonly unknown[]): number =>
    JSON.stringify(records).split('"follow-change"').length - 1

  test("it is saved with its own time, so the next start keeps the topic and an older removal does not end it", async () => {
    const sessionID = "ses_rows_second_process"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill } = scheduledClaude(listener, { seed: 161, product })
    const first = start("p1", { offset: 1_000 })
    const one = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => one.follow([topic]))
    const second = start("p2", { offset: 1_000 })
    const two = await started(scheduler, second, stateDirectory, sessionID)
    const setup = two.topics().includes(topic)
    await scheduler.advance(60_000)
    await acted(scheduler, first, "unfollow", () => one.unfollow([topic]))
    await scheduler.advance(60_000)
    const removalAt = second.process.now()
    await scheduler.advance(60_000)
    await acted(scheduler, second, "follow-again", () => two.follow([topic]))
    await scheduler.settle()
    await stopped(scheduler, first, one)
    kill(second)
    const third = start("p3", { offset: 1_000 })
    const three = await started(scheduler, third, stateDirectory, sessionID)
    const seen = () => ({
      followed: three.topics().includes(topic),
      row: listener.row(sessionID)?.topics.includes(topic),
    })
    try {
      const atStart = seen()
      dispatchRemoval(third, sessionID, "rows-second-process", removalAt, [topic], 9)
      await takeFrame(scheduler, third)
      await scheduler.settle()

      expect({ setup, atStart, afterRemoval: seen() }).toEqual({
        setup: true,
        atStart: { followed: true, row: true },
        afterRemoval: { followed: true, row: true },
      })
    } finally {
      await stopped(scheduler, third, three)
    }
  })

  test("a repeated follow of a topic that the records hold is saved with the time of that ask, and its messages count from the first one", async () => {
    const sessionID = "ses_rows_held_follow"
    const { scheduler, start, records, saved } = scheduledClaude(createListenerModel(), {
      seed: 162,
      product,
    })
    const claude = start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      const first = claude.process.now()
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      const before = followChanges(records(sessionID))
      await scheduler.advance(60_000)
      const again = claude.process.now()
      await acted(scheduler, claude, "follow-again", () => session.follow([topic]))
      const { position, lastAskAt } = saved(sessionID)
      expect({
        written: followChanges(records(sessionID)) - before,
        since: position?.follows[topic],
        lastAsk: lastAskAt.get(topic),
      }).toEqual({ written: 1, since: first, lastAsk: again })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test.each([
    ["a role's topic writes no follow", "notifications.role.rows-repeated", 0],
    [
      "the topic of a role with an issue's name writes no follow",
      "notifications.role.legion-infra-infra-81-reviewer",
      0,
    ],
    ["a topic without its prefix writes one line", "team.rows-repeated", 1],
    ["an issue in the old spelling writes one line", "notifications.dispatch.issue.INFRA-81", 1],
    ["a pull request without its prefix writes one line", "github.cybermonklabs.legion.pr.12", 1],
  ])(
    "a repeated follow of %s, and older mail that comes after it is shown",
    async (_what, repeated, lines) => {
      const sessionID = "ses_rows_repeated_follow"
      const label = "rows-repeated-follow-mail"
      const { scheduler, start, records } = scheduledClaude(createListenerModel(), {
        seed: 171,
        product,
      })
      const claude = start("p1", { offset: 1_000 })
      const notifier = new FakeNotifier()
      const session = await started(scheduler, claude, scratchState(), sessionID, { notifier })
      try {
        await acted(scheduler, claude, "follow", () => session.follow([repeated]))
        await scheduler.advance(60_000)
        const before = followChanges(records(sessionID))
        const sentAt = claude.process.now()
        await scheduler.advance(10_000)
        await acted(scheduler, claude, "follow-again", () => session.follow([repeated]))
        const written = followChanges(records(sessionID)) - before
        const inbox = `notifications.agent.${sessionID}`
        const subject =
          session.topics().find((each) => each !== inbox && !each.endsWith(">")) ?? repeated
        await scheduler.inject("p1:mail", () => mail(claude, sessionID, label, 1, sentAt, subject))
        await takeFrame(scheduler, claude)
        await scheduler.settle()

        expect({
          written,
          shown: notifier.notifications.filter(({ content }) => content.includes(label)).length,
        }).toEqual({ written: lines, shown: 1 })
      } finally {
        await stopped(scheduler, claude, session)
      }
    },
  )
})

describe("a role that a Claude session holds", () => {
  test.each([
    ["a 408", 408],
    ["a 429 after a try without an answer", 429],
    ["a 503", 503],
  ] as const)(
    "a role that the session took back stays its own when the old hand-back lands late, where the repeat of that hand-back ended with %s",
    async (_, status) => {
      const sessionID = `ses_rows_repeat_${status}`
      const model = createListenerModel()
      const handBacks: string[] = []
      let instance = ""
      const listener: ListenerModel = {
        ...model,
        fetchFor: (process) => {
          const inner = model.fetchFor(process)
          return Object.assign(
            (...[input, init]: Parameters<typeof fetch>) => {
              const body = typeof init?.body === "string" ? init.body : ""
              instance ||= /"client_instance_id":"([^"]+)"/.exec(body)?.[1] ?? ""
              if (String(input).endsWith("/unsubscribe") && body.includes("notifications.role."))
                handBacks.push(body)
              return inner(input, init)
            },
            { preconnect: fetch.preconnect },
          )
        },
      }
      const { scheduler, start } = scheduledClaude(listener, { seed: 601, product })
      const first = start("p1", { offset: 1_000 })
      const session = await started(scheduler, first, scratchState(), sessionID)
      const onItsClock = <T>(what: string, pending: Promise<T>): Promise<T> =>
        scheduler.drive(
          `p1's ${what}`,
          pending,
          (choice) => choice.kind === "advance" || choicesOf("p1", "write", "timer")(choice),
        )
      let claims = 0
      const claim = async (role: string): Promise<boolean> => {
        claims += 1
        const { pending } = await act(scheduler, first, `claim-${claims}-${role}`, () =>
          session.whileClaiming(role, async () => {
            const answer = await first.client.setRole({
              sessionID,
              role,
              clientInstanceID: instance,
            })
            if (!answer.claimed) throw new Error(`held by ${answer.holder}`)
            await session.rememberRole(role, undefined, answer.holderEpoch)
          }),
        )
        return await onItsClock(
          `claim of ${role}`,
          pending.then(
            () => true,
            () => false,
          ),
        )
      }
      const late = (body: string) =>
        listener.fetchFor("late")("http://listener/v1/interests/unsubscribe", {
          method: "POST",
          body,
        })
      let answer: "none" | "status" | "real" = "none"
      let tries = 0
      listener.holdEvery(
        ({ op, topics }) =>
          op === "unsubscribe" && topics.some((topic) => topic.startsWith("notifications.role.")),
        "before-apply",
        (hold) => {
          if (answer === "real") return hold.release()
          tries += 1
          if (answer === "none" || (status === 429 && tries === 1)) return hold.drop()
          hold.fail(status)
        },
      )
      try {
        expect(await claim("reviewer")).toBe(true)
        expect(await claim("writer")).toBe(true)
        for (let each = 0; each < 3 && handBacks.length === 0; each += 1) {
          await onItsClock(
            "wait",
            new Promise((resolve) => first.process.run(() => setTimeout(resolve, 95_000))),
          )
        }
        const old = handBacks.length
        answer = "status"
        tries = 0
        const isClaimedWhileOpen = await claim("reviewer")
        const open = handBacks.slice()
        for (const body of open) await late(body)
        answer = "real"
        if (!isClaimedWhileOpen) expect(await claim("reviewer")).toBe(true)
        for (const body of open) await late(body)

        expect({
          hadHandBack: old > 0,
          hadRepeat: open.length > old,
          isClaimedWhileOpen,
          holder: listener.roleClaim("reviewer")?.holder,
        }).toEqual({
          hadHandBack: true,
          hadRepeat: true,
          isClaimedWhileOpen: false,
          holder: sessionID,
        })
      } finally {
        answer = "real"
        await stopped(scheduler, first, session)
      }
    },
  )
})

describe("a session whose messages envoy-agent brought before, and whose plugin brings them again", () => {
  const KEPT = "notifications.team.rows-way-kept"
  const LEFT = "notifications.team.rows-way-left"
  const NEW = "notifications.team.rows-way-new"
  const ALL = [KEPT, LEFT, NEW]

  const returning = async (sessionID: string, seed: number) => {
    const stateDirectory = scratchState()
    const askedFile = join(scratchState(), "envoy-asked.json")
    const listener = createListenerModel()
    const claudes = scheduledClaude(listener, { seed, product })
    const { scheduler, start, saved } = claudes
    const before = start("p0", { offset: 1_000 })
    const session = await started(scheduler, before, stateDirectory, sessionID)
    await acted(scheduler, before, "follow", () => session.follow([KEPT, LEFT]))
    await stopped(scheduler, before, session)
    const seen = (session: { topics: () => readonly string[] }) =>
      Object.fromEntries(
        ALL.map((topic) => [
          topic,
          [session.topics(), listener.row(sessionID)?.topics, saved(sessionID).state?.topics].map(
            (topics) => topics?.includes(topic) ?? false,
          ),
        ]),
      )
    return {
      ...claudes,
      listener,
      seen,
      askedFile,
      fileNow: () => JSON.parse(readFileSync(askedFile, "utf8")) as unknown,
      beside: (asked: Record<string, unknown>, row: readonly string[]) => {
        writeFileSync(askedFile, JSON.stringify(asked))
        listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, ...row])
      },
      again: (name: string, offset: number) => {
        const claude = start(name, { offset })
        const starting = async () => {
          const { pending } = await act(scheduler, claude, "start", () =>
            claude.start(stateDirectory, sessionID, { askedFile }),
          )
          return await scheduler.drive(
            `${name}'s start`,
            pending,
            (choice) => choice.kind === "advance" || choicesOf(name, "write", "timer")(choice),
          )
        }
        return { claude, starting: starting() }
      },
    }
  }

  const STAYS = [true, true, true]
  const GONE = [false, false, false]

  test("a topic that the agent left there does not come back, one that it followed there stays, and a later start keeps what the agent did since", async () => {
    const { scheduler, seen, fileNow, beside, again } = await returning("ses_rows_way_back", 411)
    beside({ topics: [NEW], role: "reviewer", instance: "instance-1" }, [KEPT, NEW])

    const { claude: first, starting } = again("p1", 60_000)
    const session = await starting
    const atFirst = seen(session)
    const marked = fileNow()
    await acted(scheduler, first, "unfollow", () => session.unfollow([NEW]))
    await acted(scheduler, first, "follow", () => session.follow([LEFT]))
    await stopped(scheduler, first, session)
    const { claude: second, starting: restarting } = again("p2", 120_000)
    const restarted = await restarting
    try {
      expect({ atFirst, marked, atSecond: seen(restarted) }).toEqual({
        atFirst: { [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS },
        marked: { role: "reviewer", instance: "instance-1", taken_over: true },
        atSecond: { [KEPT]: STAYS, [LEFT]: STAYS, [NEW]: GONE },
      })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })

  test("a topic that the agent was leaving there, and that the listener still has, is taken off the listener's row", async () => {
    const { scheduler, seen, beside, again } = await returning("ses_rows_way_leaving", 412)
    beside({ topics: [NEW], leaving: [LEFT] }, ALL)

    const { claude, starting } = again("p1", 60_000)
    const session = await starting
    try {
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect(seen(session)).toEqual({ [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("where the listener does not answer, the saved list and the file stay as they are, and a later try does it", async () => {
    const sessionID = "ses_rows_way_no_answer"
    const { scheduler, listener, saved, seen, fileNow, beside, again } = await returning(
      sessionID,
      413,
    )
    const asked = { topics: [NEW] }
    beside(asked, [KEPT, NEW])
    let isDown = true
    listener.holdEvery(
      ({ op }) => op === "read" && isDown,
      "before-apply",
      (hold) => hold.fail(503),
    )

    const { claude, starting } = again("p1", 60_000)
    const session = await starting
    const meanwhile = { saved: saved(sessionID).state?.topics.includes(LEFT), file: fileNow() }
    const tooEarly = await acted(scheduler, claude, "early unfollow", () =>
      session.unfollow([NEW]).then(JSON.stringify, String),
    )
    isDown = false
    try {
      expect(tooEarly).toContain("nothing changed; try again in a minute")
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect({ meanwhile, seen: seen(session), file: fileNow() }).toEqual({
        meanwhile: { saved: true, file: asked },
        seen: { [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS },
        file: { taken_over: true },
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("where the file cannot be read, an unfollow is refused until a later try has made the list", async () => {
    const { scheduler, seen, askedFile, beside, again } = await returning(
      "ses_rows_way_unreadable",
      414,
    )
    beside({ topics: [NEW] }, [KEPT, NEW])
    renameSync(askedFile, `${askedFile}.aside`)
    mkdirSync(askedFile)
    const { claude, starting } = again("p1", 60_000)
    const session = await starting
    const tooEarly = await acted(scheduler, claude, "early unfollow", () =>
      session.unfollow([NEW]).then(JSON.stringify, String),
    )
    rmdirSync(askedFile)
    renameSync(`${askedFile}.aside`, askedFile)
    try {
      expect(tooEarly).toContain("nothing changed; try again in a minute")
      await scheduler.advance(HEARTBEAT_MS)
      await takeDueTimers(scheduler, "p1")

      expect(seen(session)).toEqual({ [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })
})
