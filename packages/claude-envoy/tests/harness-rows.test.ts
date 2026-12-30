import { describe, expect, test } from "bun:test"
import {
  mockScheduledFileSystem,
  type Scheduler,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler"
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model"
import type { ChannelSession, ChannelSessionOptions } from "../src/envoy-channel-server"
import { type ReplayStateFile, readReplayState, replayStateFile } from "../src/replay-state"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  replayStateCommit,
  type ScheduledClaude,
  useScheduledClaude,
} from "./scheduled-claude"

mockScheduledFileSystem({ gate: replayStateCommit })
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

const removalsOf = (log: readonly Arrival[], ...processes: readonly string[]) =>
  log
    .filter(({ process, op }) => op === "unsubscribe" && processes.includes(process))
    .map(({ topics }) => topics)

async function act<T>(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  what: string,
  body: () => Promise<T>,
): Promise<{ readonly pending: Promise<T> }> {
  const { outcome } = await scheduler.inject(`${claude.process.name}:${what}`, () =>
    claude.process.run(body),
  )
  return { pending: outcome }
}

async function acted<T>(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  what: string,
  body: () => Promise<T>,
): Promise<T> {
  const { pending } = await act(scheduler, claude, what, body)
  return await scheduler.drive(
    `${claude.process.name}'s ${what}`,
    pending,
    choicesOf(claude.process.name, "write"),
  )
}

async function started(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  stateDirectory: string,
  sessionID: string,
  extra: Partial<ChannelSessionOptions> = {},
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

async function writesSettled(scheduler: Scheduler, claude: ClaudeProcess): Promise<void> {
  for (;;) {
    const write = scheduler.choices().find(choicesOf(claude.process.name, "write"))
    if (write === undefined) return
    await scheduler.take(write.id)
  }
}

function dispatchRemoval(
  claude: ClaudeProcess,
  sessionID: string,
  label: string,
  storedAt: number,
  topics: readonly string[],
): void {
  const agent = `notifications.agent.${sessionID}`
  const by = { kind: "user", id: "alice" }
  claude.relay(sessionID, {
    subject: agent,
    seq: 1,
    reply: `_INBOX.${label}`,
    storedAt: new Date(storedAt).toISOString(),
    raw: JSON.stringify({
      event_id: label,
      source: "dispatch",
      source_event_id: label,
      topic: agent,
      dedupe_key: `dispatch-${label}`,
      issued_at: 1,
      payload_summary: `${label} subscription removed`,
      payload: JSON.stringify({
        issue_key: "DSP-3",
        type: "subscription.removed",
        actor: by,
        payload: { session_id: sessionID, by, topics },
      }),
    }),
  })
}

function mail(
  claude: ClaudeProcess,
  sessionID: string,
  label: string,
  storedAt: number,
  topic: string,
): void {
  claude.relay(sessionID, {
    subject: topic,
    seq: 2,
    reply: `_INBOX.${label}`,
    storedAt: new Date(storedAt).toISOString(),
    raw: JSON.stringify({
      event_id: label,
      source: "agent",
      source_session: "ses_peer",
      topic,
      dedupe_key: `delivery-${label}`,
      issued_at: 1,
      payload_summary: label,
    }),
  })
}

async function answered(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  label: string,
  reply: "done" | "received",
): Promise<void> {
  const name = claude.process.name
  const frame = scheduler.choices().find(choicesOf(name, "frame"))
  await scheduler.take(frame?.id ?? `no queued frame of ${name}`)
  for (;;) {
    if (claude.connection.repliesOn(`_INBOX.${label}`).includes(reply)) return
    const write = scheduler.choices().find(choicesOf(name, "write"))
    if (write === undefined) throw new Error(`${label} has no ${reply} answer at quiescence`)
    await scheduler.take(write.id)
  }
}

async function release(
  scheduler: Scheduler,
  listener: ListenerModel,
  match: (arrival: Arrival) => boolean,
): Promise<Arrival> {
  const held = listener
    .log()
    .find(
      (arrival) => arrival.held !== undefined && arrival.holdEnd === undefined && match(arrival),
    )
  if (held === undefined) throw new Error("no held call matches")
  await scheduler.take(`call:${held.process}:${held.index}:release`)
  const answered = listener.log()[held.index]
  if (answered === undefined) throw new Error(`call ${held.index} left the log`)
  return answered
}

async function startWriter(
  harness: ScheduledClaude,
  name: string,
  offset: number,
  stateDirectory: string,
  sessionID: string,
): Promise<ClaudeProcess> {
  const { scheduler } = harness
  scheduler.hold(({ process, op }) => process === name && op === "read", "before-apply")
  scheduler.hold(({ process, op }) => process === name && op === "subscribe", "after-apply")
  const writer = harness.start(name, { offset })
  await scheduler.inject(`${name}:start`, () => writer.start(stateDirectory, sessionID))
  await writesSettled(scheduler, writer)
  return writer
}

async function writeThenCrash(
  harness: ScheduledClaude,
  listener: ListenerModel,
  writer: ClaudeProcess,
): Promise<Arrival> {
  const { scheduler } = harness
  const name = writer.process.name
  for (;;) {
    const applied = listener
      .log()
      .find(
        ({ process, op, held }) => process === name && op === "subscribe" && held === "after-apply",
      )
    if (applied !== undefined) {
      harness.kill(writer)
      return applied
    }
    const held = scheduler
      .choices()
      .find(({ id, process }) => process === name && id.endsWith(":release"))
    await scheduler.take(held?.id ?? `no held call of ${name}`)
  }
}

function refusedBy(refusal: Arrival, write: Arrival) {
  return [refusal.status, storedOrderOf(refusal.body) === write.order, refusal.order < write.order]
}

const superseded = (topic: string) => ({
  removed: [],
  refused: [topic],
  registrationError: expect.stringContaining("interest_order_superseded"),
})

describe("required rows on the scheduler: Claude", () => {
  test.failing("the package-part (plugins) CI failure (class A, one process, no 409): one follow commits the delivery state file once, and that write holds the follow in both the ledger and the consumer state", async () => {
    const sessionID = "ses_rows_state_once"
    const topic = "notifications.team.rows-state-once"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 61, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    try {
      await writesSettled(scheduler, claude)
      const { pending } = await act(scheduler, claude, "follow", () => session.follow([topic]))
      const commits: ReplayStateFile[] = []
      for (;;) {
        const write = scheduler.choices().find(choicesOf("p1", "write"))
        if (write === undefined) break
        await scheduler.take(write.id)
        commits.push(await readReplayState(replayStateFile(stateDirectory, sessionID)))
      }
      const followed = await scheduler.settled("p1's follow", pending)

      expect(followed.added).toEqual([topic])
      expect(
        commits.map((commit) => ({
          ledger: commit.state?.topics?.includes(topic) ?? false,
          consumer: Object.hasOwn(commit.consumer?.follows ?? {}, topic),
        })),
      ).toEqual([{ ledger: true, consumer: true }])
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test.failing("finding 9, heartbeat drift, C7 (class A, one process, no 409): a heartbeat's release of a qualified wildcard the session does not follow leaves the legacy base it follows registered at the listener", async () => {
    const sessionID = "ses_rows_c7"
    const legacy = "notifications.dispatch.issue.INFRA-31"
    const qualifiedWildcard = "notifications.dispatch.issue.INFRA.INFRA-31.>"
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 62, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      await acted(scheduler, claude, "follow", () => session.follow([legacy]))
      await writesSettled(scheduler, claude)
      const row = listener.row(sessionID)
      listener.seedRow(sessionID, {
        order: row?.order ?? 0,
        topics: [...(row?.topics ?? []), qualifiedWildcard],
      })
      const before = listener.log().length
      const heartbeatRelease = ({ process, op }: Arrival) =>
        process === "p1" && op === "unsubscribe"
      scheduler.hold(heartbeatRelease, "after-apply")
      await scheduler.advance(60_000)
      while (
        !listener.log().some((call) => heartbeatRelease(call) && call.held === "after-apply")
      ) {
        const next = scheduler.choices().find(choicesOf("p1", "timer", "write"))
        await scheduler.take(next?.id ?? "no heartbeat release at the listener")
      }
      const droppedLegacy = !(listener.row(sessionID)?.topics.includes(legacy) ?? false)
      await release(scheduler, listener, heartbeatRelease)
      await writesSettled(scheduler, claude)

      expect({
        wire: removalsOf(listener.log().slice(before), "p1"),
        droppedLegacy,
        followedLegacy: session.topics().includes(legacy),
      }).toEqual({
        wire: [[qualifiedWildcard]],
        droppedLegacy: false,
        followedLegacy: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test.failing("finding 9, direct removal, C3 (class A, one process, no 409): a Dispatch removal naming a base and its wildcard, stored after the wildcard was followed and before the base was followed again, removes only the wildcard here and at the listener", async () => {
    const sessionID = "ses_rows_c3"
    const base = "notifications.team.rows-claude-stale-wildcard"
    const wildcard = `${base}.>`
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 63, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow-wildcard", () => session.follow([wildcard]))
      await acted(scheduler, claude, "unfollow-base", () => session.unfollow([base]))
      await scheduler.advance(20 * 60_000)
      await acted(scheduler, claude, "follow-base", () => session.follow([base]))
      await scheduler.inject("p1:stale-removal", () =>
        dispatchRemoval(claude, sessionID, "rows-c3-stale", followedAt + 10 * 60_000, [
          base,
          wildcard,
        ]),
      )
      await answered(scheduler, claude, "rows-c3-stale", "done")
      await writesSettled(scheduler, claude)

      expect({
        wire: removalsOf(listener.log(), "p1"),
        followedBase: session.topics().includes(base),
        followedWildcard: session.topics().includes(wildcard),
        registeredBase: listener.row(sessionID)?.topics.includes(base) ?? false,
      }).toEqual({
        wire: [[base], [wildcard]],
        followedBase: true,
        followedWildcard: false,
        registeredBase: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test("the b7ae held-window row (class A, one process, no 409): an accepted old removal cannot let a queued stale Dispatch frame close the newer follow while its answer is held", async () => {
    const sessionID = "ses_rows_b7ae"
    const topic = "notifications.team.rows-b7ae-held-refollow"
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 64, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, scratchState(), sessionID)
    const held = listener.holdNext(
      ({ process, op, topics }) =>
        process === "p1" && op === "unsubscribe" && topics.includes(topic),
      "before-apply",
    )
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      await scheduler.advance(10 * 60_000)
      const { pending: removing } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      await scheduler.advance(10 * 60_000)
      const { pending: following } = await act(scheduler, claude, "follow-again", () =>
        session.follow([topic]),
      )
      const followedWhileHeld = session.topics().includes(topic)
      await scheduler.inject("p1:stale-removal", () =>
        dispatchRemoval(claude, sessionID, "rows-b7ae-stale", followedAt + 15 * 60_000, [topic]),
      )
      await answered(scheduler, claude, "rows-b7ae-stale", "received")
      await held.reached
      held.release()
      const removed = await scheduler.drive("p1's unfollow", removing, choicesOf("p1", "write"))
      await scheduler.drive("p1's follow again", following, choicesOf("p1", "write"))
      await writesSettled(scheduler, claude)

      expect({
        followedWhileHeld,
        removed,
        wire: removalsOf(listener.log(), "p1"),
        followed: session.topics().includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
      }).toEqual({
        followedWhileHeld: true,
        removed: { removed: [topic] },
        wire: [[topic]],
        followed: true,
        registered: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  test.failing("finding 11, C1 (class B: an earlier build's row stores the raw key under an order above the process's clock, and the listener fails every registration of the process through its life, an outage of its registration path, so no registration of this build cleans the key out of the row; then a restart): an unsubscribe the listener refuses settles the raw registry key the transport sent with its topic, so a restart does not send again a key an earlier failed removal owed", async () => {
    const sessionID = "ses_rows_c1"
    const topic = "notifications.team.rows-claude-owed-short-key"
    const shortKey = "team.rows-claude-owed-short-key"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    listener.seedRow(sessionID, {
      order: order(3_000),
      topics: [`notifications.agent.${sessionID}`, shortKey],
    })
    const stopFailing = listener.holdEvery(
      ({ process, op, topics }) =>
        process === "p1" &&
        (op === "subscribe" || (op === "unsubscribe" && topics.join() === shortKey)),
      "before-apply",
      (hold) => hold.fail(400),
    )
    const harness = scheduledClaude(listener, { seed: 65, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const restart = harness.start("p3", { offset: 4_000 })
    let restarted: ChannelSession | undefined
    try {
      const failed = await acted(scheduler, claude, "unfollow-unfollowed", () =>
        session.unfollow([topic]),
      )
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      const refused = await acted(scheduler, claude, "unfollow", () => session.unfollow([topic]))
      await stopped(scheduler, claude, session)
      stopFailing()
      const keyBeforeTheRestart = listener.row(sessionID)?.topics.includes(shortKey) ?? false
      const atRestart = listener.log().length
      restarted = await started(scheduler, restart, stateDirectory, sessionID)
      await writesSettled(scheduler, restart)
      const p1Calls = listener.log().filter(({ process }) => process === "p1")

      expect({
        registrations: p1Calls.filter(({ op }) => op === "subscribe").map(({ status }) => status),
        refusal: p1Calls
          .filter(({ op, topics }) => op === "unsubscribe" && topics.includes(topic))
          .map(({ status, body }) => [status, storedOrderOf(body)]),
        keyBeforeTheRestart,
      }).toEqual({
        registrations: [400, 400],
        refusal: [[409, order(3_000)]],
        keyBeforeTheRestart: true,
      })
      expect({
        answers: [failed, refused],
        wire: [
          ...removalsOf(listener.log().slice(0, atRestart), "p1"),
          ...removalsOf(listener.log().slice(atRestart), "p3"),
        ],
        followed: restarted.topics().includes(topic),
      }).toEqual({
        answers: [
          {
            removed: [],
            registrationError: expect.stringContaining("failed this call with status 400"),
          },
          superseded(topic),
        ],
        wire: [[shortKey], [topic, shortKey]],
        followed: true,
      })
    } finally {
      stopFailing()
      await stopped(scheduler, restart, restarted)
      await stopped(scheduler, claude, session)
    }
  })

  test.failing("finding 8, C2 (class B, a second process registers between the refused removal's draw and its judgment): an unsubscribe of a topic a refusal restored, made while that refusal's settlement writes the delivery state, keeps its removal owed, so after its own call fails a restart releases the topic", async () => {
    const sessionID = "ses_rows_c2"
    const topic = "notifications.team.rows-claude-settling-refusal"
    const stateDirectory = scratchState()
    const stateFile = replayStateFile(stateDirectory, sessionID)
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 66, product })
    const { scheduler } = harness
    const writer = await startWriter(harness, "p2", 2_000, stateDirectory, sessionID)
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(topic)
    let restarted: ChannelSession | undefined
    const restart = harness.start("p3", { offset: 3_000 })
    try {
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      scheduler.hold(removal, "before-apply")
      const { pending: refusing } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      while ((await readReplayState(stateFile)).state?.unfollowed?.includes(topic) !== true) {
        const owedWrite = scheduler.choices().find(choicesOf("p1", "write"))
        await scheduler.take(owedWrite?.id ?? "no parked write of the owed removal")
      }
      const write = await writeThenCrash(harness, listener, writer)
      const refusal = await release(scheduler, listener, removal)
      const settlementWrite = scheduler.choices().find(choicesOf("p1", "write"))
      const restored = session.topics().includes(topic)
      const failing = listener.holdNext(removal, "before-apply")
      const { pending: failingRemoval } = await act(scheduler, claude, "unfollow-again", () =>
        session.unfollow([topic]),
      )
      await scheduler.take(settlementWrite?.id ?? "no parked settlement write")
      const heldAgain = () =>
        listener
          .log()
          .some((call) => removal(call) && call.held !== undefined && call.holdEnd === undefined)
      while (!heldAgain()) {
        const next = scheduler.choices().find(choicesOf("p1", "write"))
        await scheduler.take(next?.id ?? "no second removal at the listener")
      }
      failing.fail(400)
      const answers = [
        await scheduler.drive("p1's refused removal", refusing, choicesOf("p1", "write")),
        await scheduler.drive("p1's failed removal", failingRemoval, choicesOf("p1", "write")),
      ]
      await stopped(scheduler, claude, session)
      const atRestart = listener.log().length
      restarted = await started(scheduler, restart, stateDirectory, sessionID)
      await writesSettled(scheduler, restart)

      expect({
        refusal: refusedBy(refusal, write),
        settlementWriteParked: settlementWrite !== undefined,
        restored,
      }).toEqual({ refusal: [409, true, true], settlementWriteParked: true, restored: true })
      expect({
        answers,
        wire: [
          ...removalsOf(listener.log().slice(0, atRestart), "p1"),
          ...removalsOf(listener.log().slice(atRestart), "p3"),
        ],
        followed: restarted.topics().includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic) ?? false,
      }).toEqual({
        answers: [
          superseded(topic),
          {
            removed: [topic],
            registrationError: expect.stringContaining("failed this call with status 400"),
          },
        ],
        wire: [[topic], [topic], [topic]],
        followed: false,
        registered: false,
      })
    } finally {
      await stopped(scheduler, restart, restarted)
      await stopped(scheduler, claude, session)
    }
  })

  test.failing("finding 12, C4 (class B, a second process registers between the newer removal's draw and its judgment): an unsubscribe the listener refuses after an earlier unsubscribe of its topic was accepted keeps the follow that began after the accepted one, so a message stored between the two follows is not shown", async () => {
    const sessionID = "ses_rows_c4"
    const topic = "notifications.team.rows-claude-second-pending-removal"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 67, product })
    const { scheduler } = harness
    const writer = await startWriter(harness, "p2", 2_000, stateDirectory, sessionID)
    const claude = harness.start("p1", { offset: 1_000 })
    const notifier = new FakeNotifier()
    const session = await started(scheduler, claude, stateDirectory, sessionID, { notifier })
    const removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(topic)
    scheduler.hold(removal, "before-apply")
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow", () => session.follow([topic]))
      await scheduler.advance(5 * 60_000)
      const { pending: accepting } = await act(scheduler, claude, "unfollow", () =>
        session.unfollow([topic]),
      )
      await scheduler.advance(5 * 60_000)
      const { pending: following } = await act(scheduler, claude, "follow-again", () =>
        session.follow([topic]),
      )
      await scheduler.advance(5 * 60_000)
      const { pending: refusing } = await act(scheduler, claude, "unfollow-again", () =>
        session.unfollow([topic]),
      )
      const accepted = await release(scheduler, listener, removal)
      await writesSettled(scheduler, claude)
      const write = await writeThenCrash(harness, listener, writer)
      const refusal = await release(scheduler, listener, removal)
      const answers = [
        await scheduler.drive("p1's accepted removal", accepting, choicesOf("p1", "write")),
        await scheduler.drive("p1's refused removal", refusing, choicesOf("p1", "write")),
      ]
      await scheduler.drive("p1's follow again", following, choicesOf("p1", "write"))
      await writesSettled(scheduler, claude)
      const label = "rows-c4-between-the-follows"
      await scheduler.inject("p1:mail", () =>
        mail(claude, sessionID, label, followedAt + 7 * 60_000, topic),
      )
      await answered(scheduler, claude, label, "done")

      expect({
        accepted: [accepted.status, accepted.applied],
        refusal: refusedBy(refusal, write),
      }).toEqual({ accepted: [200, true], refusal: [409, true, true] })
      expect({
        answers,
        wire: removalsOf(listener.log(), "p1"),
        shown: notifier.notifications.some(({ content }) => content.includes(label)),
        followed: session.topics().includes(topic),
      }).toEqual({
        answers: [{ removed: [topic] }, superseded(topic)],
        wire: [[topic], [topic]],
        shown: false,
        followed: true,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  })

  const twinControlRow = async (received: "while the removal waits" | "after the refusal") => {
    const sessionID = "ses_rows_c5"
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-33"
    const legacy = "notifications.dispatch.issue.INFRA-33"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 68, product })
    const { scheduler } = harness
    const writer = await startWriter(harness, "p2", 2_000, stateDirectory, sessionID)
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(qualified)
    scheduler.hold(removal, "before-apply")
    const label = `rows-c5-${received.replaceAll(" ", "-")}`
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow-qualified", () => session.follow([qualified]))
      await scheduler.advance(5 * 60_000)
      const { pending: removing } = await act(scheduler, claude, "unfollow-qualified", () =>
        session.unfollow([qualified]),
      )
      await scheduler.advance(5 * 60_000)
      const { pending: following } = await act(scheduler, claude, "follow-legacy", () =>
        session.follow([legacy]),
      )
      await scheduler.advance(20 * 60_000)
      const control = () =>
        scheduler.inject("p1:legacy-removal", () =>
          dispatchRemoval(claude, sessionID, label, followedAt + 15 * 60_000, [legacy]),
        )
      if (received === "while the removal waits") {
        await control()
        await answered(scheduler, claude, label, "done")
      }
      const write = await writeThenCrash(harness, listener, writer)
      const refusal = await release(scheduler, listener, removal)
      const removed = await scheduler.drive("p1's removal", removing, choicesOf("p1", "write"))
      await scheduler.drive("p1's follow of the twin", following, choicesOf("p1", "write"))
      if (received === "after the refusal") {
        await control()
        await answered(scheduler, claude, label, "done")
      }
      await writesSettled(scheduler, claude)

      expect({ refusal: refusedBy(refusal, write) }).toEqual({ refusal: [409, true, true] })
      expect({
        removed,
        wire: removalsOf(listener.log(), "p1"),
        followedLegacy: session.topics().includes(legacy),
        followedQualified: session.topics().includes(qualified),
      }).toEqual({
        removed: superseded(qualified),
        wire: [[qualified], [legacy]],
        followedLegacy: false,
        followedQualified: false,
      })
    } finally {
      await stopped(scheduler, claude, session)
    }
  }

  test.failing("finding 13, C5a (class B, a second process registers between the refused removal's draw and its judgment): a Dispatch removal of a legacy twin, stored after the twin was followed while its qualified topic's unsubscribe waited, removes the twin when received while the removal waits", () =>
    twinControlRow("while the removal waits"))

  test.failing("finding 13, C5b (class B, a second process registers between the refused removal's draw and its judgment): a Dispatch removal of a legacy twin, stored after the twin was followed while its qualified topic's unsubscribe waited, removes the twin when received after the refusal", () =>
    twinControlRow("after the refusal"))

  test.failing("finding 10, C6 (class B, a second process registers between the refused removal's draw and its judgment): an unsubscribe of a qualified topic refused while the session stops with its registration kept, after its legacy twin was followed, moves the original follow to the twin, so the restarted session shows a message stored during it", async () => {
    const sessionID = "ses_rows_c6"
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-29"
    const legacy = "notifications.dispatch.issue.INFRA-29"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 69, product })
    const { scheduler } = harness
    const writer = await startWriter(harness, "p2", 2_000, stateDirectory, sessionID)
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    const removal = ({ process, op, topics }: Arrival) =>
      process === "p1" && op === "unsubscribe" && topics.includes(qualified)
    scheduler.hold(removal, "before-apply")
    const restart = harness.start("p3", { offset: 3_000 })
    const notifier = new FakeNotifier()
    let restarted: ChannelSession | undefined
    try {
      const followedAt = claude.process.now()
      await acted(scheduler, claude, "follow-qualified", () => session.follow([qualified]))
      await scheduler.advance(10 * 60_000)
      const { pending: removing } = await act(scheduler, claude, "unfollow-qualified", () =>
        session.unfollow([qualified]),
      )
      const { pending: following } = await act(scheduler, claude, "follow-legacy", () =>
        session.follow([legacy]),
      )
      const { pending: stopping } = await act(scheduler, claude, "stop-retained", () =>
        session.shutdown(async () => true),
      )
      const write = await writeThenCrash(harness, listener, writer)
      const refusal = await release(scheduler, listener, removal)
      const removed = await scheduler.drive("p1's removal", removing, choicesOf("p1", "write"))
      await scheduler.drive("p1's follow of the twin", following, choicesOf("p1", "write"))
      await scheduler.drive("p1's retained stop", stopping, choicesOf("p1", "write"))
      restarted = await started(scheduler, restart, stateDirectory, sessionID, { notifier })
      await writesSettled(scheduler, restart)
      const label = "rows-c6-retained-twin-interval"
      await scheduler.inject("p3:mail", () =>
        mail(restart, sessionID, label, followedAt + 5 * 60_000, qualified),
      )
      await answered(scheduler, restart, label, "done")

      expect({ refusal: refusedBy(refusal, write) }).toEqual({ refusal: [409, true, true] })
      expect({
        removed,
        shown: notifier.notifications.some(({ content }) => content.includes(label)),
        followedQualified: restarted.topics().includes(qualified),
        followedLegacy: restarted.topics().includes(legacy),
      }).toEqual({
        removed: superseded(qualified),
        shown: true,
        followedQualified: false,
        followedLegacy: true,
      })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })

  test.failing("slice 4's product search, restart-follows-user (no 409: one process, then its restart after a crash): a Dispatch removal of a followed wildcard takes the wildcard and its base out of the session and the listener, so a restart does not follow the base again", async () => {
    const sessionID = "ses_rows_wildcard_removed"
    const wildcard = "notifications.dispatch.issue.INFRA-13.>"
    const base = "notifications.dispatch.issue.INFRA-13"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const harness = scheduledClaude(listener, { seed: 70, product })
    const { scheduler } = harness
    const claude = harness.start("p1", { offset: 1_000 })
    const session = await started(scheduler, claude, stateDirectory, sessionID)
    await acted(scheduler, claude, "follow", () => session.follow([wildcard]))
    await writesSettled(scheduler, claude)
    const label = "rows-wildcard-removed"
    await scheduler.inject("p1:wildcard-removal", () =>
      dispatchRemoval(claude, sessionID, label, claude.process.now(), [wildcard]),
    )
    await answered(scheduler, claude, label, "done")
    await writesSettled(scheduler, claude)
    const removed = {
      locally: !session.topics().some((topic) => topic === base || topic === wildcard),
      atListener: !(listener.row(sessionID)?.topics ?? []).some(
        (topic) => topic === base || topic === wildcard,
      ),
    }
    harness.kill(claude)
    const restart = harness.start("p2", { offset: 2_000 })
    const restarted = await started(scheduler, restart, stateDirectory, sessionID)
    try {
      await writesSettled(scheduler, restart)

      expect(removed).toEqual({ locally: true, atListener: true })
      expect({
        followedBase: restarted.topics().includes(base),
        followedWildcard: restarted.topics().includes(wildcard),
        registeredBase: listener.row(sessionID)?.topics.includes(base) ?? false,
      }).toEqual({ followedBase: false, followedWildcard: false, registeredBase: false })
    } finally {
      await stopped(scheduler, restart, restarted)
    }
  })
})
