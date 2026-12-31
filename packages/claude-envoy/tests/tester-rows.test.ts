import { describe, expect, test } from "bun:test"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  act,
  acted,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  started,
  stopped,
  takeFrame,
  takeHandoffPoll,
  useScheduledClaude,
} from "./scheduled-claude"

mockScheduledFileSystem(() => undefined)
mockScheduledFileWatch()
mockScheduledTimers()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity, sessionHandoffFile, writeSessionHandoff } = await import(
  "../src/session-identity"
)
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()
const scheduledClaude = useScheduledClaude()

const LEGACY = "notifications.dispatch.issue.INFRA-78"
const QUALIFIED = "notifications.dispatch.issue.INFRA.INFRA-78"

const held = (topics: readonly string[] = []) =>
  topics.some((topic) => topic === LEGACY || topic === QUALIFIED)

describe("a Claude session's own order", () => {
  test.each([
    ["the row holds it in the saved spelling", [LEGACY], -60_000, true],
    ["the row holds it in both spellings", [LEGACY, QUALIFIED], -60_000, true],
    ["the row holds it in the other spelling", [QUALIFIED], -60_000, true],
    ["a newer removal, both spellings", [LEGACY, QUALIFIED], 20 * 60_000, false],
    ["no mark, both spellings", [LEGACY, QUALIFIED], -60_000, true, true],
    ["no mark, the other spelling", [QUALIFIED], -60_000, true, true],
    ["no mark, the saved spelling", [LEGACY], -60_000, true, true],
    ["no mark, a newer removal", [LEGACY, QUALIFIED], 20 * 60_000, false, true],
  ] as const)("a person's removal that is older than the restored follow leaves it: %s", async (_, row, after, stays, unmarked = false) => {
    const sessionID = "ses_tester_twin_claude"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, records } = scheduledClaude(listener, { seed: 401, product })
    const first = start("p1", { offset: 10 * 60_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => session.follow([LEGACY]))
    const followedAt = first.process.now()
    await stopped(scheduler, first, session)
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, ...row])
    if (unmarked) {
      const own = records(sessionID)
      const older = JSON.stringify(own).replaceAll(/,?"rowTaken":true/g, "")
      expect({ marked: older !== JSON.stringify(own), names: older.includes(LEGACY) }).toEqual({ marked: true, names: true })
      own.splice(0, own.length, ...JSON.parse(older))
    }
    const second = start("p2", { offset: 40 * 60_000 })
    const restarted = await started(scheduler, second, stateDirectory, sessionID)
    try {
      dispatchRemoval(second, sessionID, "tester-old-removal", followedAt + after, [LEGACY], 9)
      await takeFrame(scheduler, second)
      await scheduler.settle()

      expect({
        followed: held(restarted.topics()),
        row: held(listener.row(sessionID)?.topics),
      }).toEqual({ followed: stays, row: stays })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })

  test("an unfollow made while a fork opens under its new session id is not undone by a crash before its call is answered", async () => {
    const [sessionID, cleared] = ["ses_tester_clear", "ses_tester_clear_b"]
    const topic = "notifications.team.tester-clear"
    const other = "notifications.team.tester-clear-other"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 403, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID, {
      handoffPid: first.pid,
    })
    await acted(scheduler, first, "follow", () => session.follow([topic, other]))
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, first.pid), sessionID)
    const opening = listener.holdNext(
      ({ session: named, op }) => named === cleared && op !== "unsubscribe",
      "before-apply",
    )
    scheduler.hold(
      ({ process, op, topics }: Arrival) =>
        process === "p1" && op === "unsubscribe" && topics.includes(topic),
      "before-apply",
    )
    let heldOp: string | undefined
    void opening.reached.then(({ op }) => {
      heldOp = op
    })
    await act(scheduler, first, "clear", () => writeSessionHandoff(sessionHandoffFile(stateDirectory, first.pid), cleared, true))
    await scheduler.advance(250)
    await takeHandoffPoll(scheduler, first)
    await scheduler.settle()
    const heldWhileOpening = heldOp
    const carried = { topic: session.topics().includes(topic), other: session.topics().includes(other) }
    const { pending: removing } = await act(scheduler, first, "unfollow", () =>
      session.unfollow([topic]),
    )
    void removing.catch(() => undefined)
    for (let nth = 0; nth < 40; nth += 1) {
      await scheduler.settle()
      const write = scheduler.choices().find(choicesOf("p1", "write"))
      if (write === undefined) break
      await scheduler.take(write.id)
    }
    const saves = saved(cleared).state
    kill(first)
    const second = start("p2", { offset: 3_000 })
    const restarted = await started(scheduler, second, stateDirectory, cleared)
    try {
      expect({
        heldWhileOpening,
        carried,
        saves: { topic: saves?.topics.includes(topic), other: saves?.topics.includes(other) },
        followed: restarted.topics().includes(topic),
        other: restarted.topics().includes(other),
        row: listener.row(cleared)?.topics.includes(topic),
      }).toEqual({
        heldWhileOpening: expect.any(String),
        carried: { topic: true, other: true },
        saves: { topic: false, other: true },
        followed: false,
        other: true,
        row: false,
      })
    } finally {
      await stopped(scheduler, second, restarted)
    }
  })

  test("an unfollow made while the session opens is not undone by a crash before its call is answered", async () => {
    const sessionID = "ses_tester_opening"
    const topic = "notifications.team.tester-opening"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 402, product })
    const first = start("p1", { offset: 1_000 })
    const session = await started(scheduler, first, stateDirectory, sessionID)
    await acted(scheduler, first, "follow", () => session.follow([topic]))
    await stopped(scheduler, first, session)
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, topic])
    const opening = listener.holdNext(({ op }) => op === "read", "before-apply")
    const second = start("p2", { offset: 2_000 })
    scheduler.hold(
      ({ process, op, topics }: Arrival) =>
        process === "p2" && op === "unsubscribe" && topics.includes(topic),
      "before-apply",
    )
    const { pending } = await act(scheduler, second, "start", () =>
      second.start(stateDirectory, sessionID),
    )
    await opening.reached
    let open: Awaited<typeof pending> | undefined
    void pending.then((value) => {
      open = value
    })
    await scheduler.settle()
    const isUsableWhileItOpens = open !== undefined
    if (open === undefined) {
      opening.release()
      await scheduler.drive("p2's start", pending, choicesOf("p2", "write"))
      expect(isUsableWhileItOpens).toBe(false)
      return
    }
    const opened = open
    const { pending: removing } = await act(scheduler, second, "unfollow", () =>
      opened.unfollow([topic]),
    )
    void removing.catch(() => undefined)
    await scheduler.settle()
    for (let nth = 0; nth < 20; nth += 1) {
      const write = scheduler.choices().find(choicesOf("p2", "write"))
      if (write === undefined) break
      await scheduler.take(write.id)
    }
    const savedAsGone = saved(sessionID).state?.unfollowed?.includes(topic) ?? false
    kill(second)
    const third = start("p3", { offset: 3_000 })
    const restarted = await started(scheduler, third, stateDirectory, sessionID)
    try {
      expect({
        isUsableWhileItOpens,
        savedAsGone,
        followed: restarted.topics().includes(topic),
        row: listener.row(sessionID)?.topics.includes(topic),
      }).toEqual({ isUsableWhileItOpens: true, savedAsGone: true, followed: false, row: false })
    } finally {
      await stopped(scheduler, third, restarted)
    }
  })
})
