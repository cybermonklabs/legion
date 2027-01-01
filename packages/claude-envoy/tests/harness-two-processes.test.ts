import { describe, expect, test } from "bun:test"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { createListenerModel } from "@legion/envoy-client/test/listener-model"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  act,
  acted,
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  mail,
  type ReadFault,
  started,
  takeDueTimers,
  takeFrame,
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

const HEARTBEAT_MS = 60_000

const SESSION = "ses_two_processes"

const TEAM = "notifications.team.two-processes"

const OTHER_TEAM = "notifications.team.two-processes-other"

const MAIL = "two-processes-mail"

const unreadable: ReadFault = async () => ({ kind: "unavailable", reason: "the disk is away" })

const shownBy = (notifier: FakeNotifier): number =>
  notifier.notifications.filter(({ content }) => content.includes(MAIL)).length

class StuckNotifier extends FakeNotifier {
  override async notification(...sent: Parameters<FakeNotifier["notification"]>): Promise<void> {
    await super.notification(...sent)
    await new Promise<never>(() => undefined)
  }
}

async function twoProcesses({
  firstNotifier = new FakeNotifier(),
  isFollowedFirst = false,
}: {
  readonly firstNotifier?: FakeNotifier
  readonly isFollowedFirst?: boolean
} = {}) {
  const stateDirectory = scratchState()
  const listener = createListenerModel()
  let fault: ReadFault | undefined
  let follows = 0
  const reads: string[] = []
  const scheduled = scheduledClaude(listener, {
    seed: 181,
    product,
    readFault: async (sessionID) => {
      reads.push(sessionID)
      return sessionID === SESSION ? await fault?.(sessionID) : undefined
    },
  })
  const { scheduler, start } = scheduled
  const open = (claude: ClaudeProcess, notifier: FakeNotifier) =>
    started(scheduler, claude, stateDirectory, SESSION, { notifier, handoffPid: claude.pid })
  const first = start("p1", { offset: 1_000 })
  const one = await open(first, firstNotifier)
  const follow = (topic: string) => {
    follows += 1
    return acted(scheduler, first, `follow-${follows}`, () => one.follow([topic]))
  }
  if (isFollowedFirst) await follow(TEAM)
  const second = start("p2", { offset: 2_000 })
  const notifier = new FakeNotifier()
  const two = await open(second, notifier)
  const pass = async (ms: number, ...processes: readonly ClaudeProcess[]) => {
    await scheduler.advance(ms)
    for (const { process } of processes) {
      await takeDueTimers(scheduler, process.name)
      await scheduler.settle()
    }
  }
  return {
    ...scheduled,
    stateDirectory,
    listener,
    first,
    one,
    second,
    two,
    notifier,
    open,
    pass,
    reads,
    fail: (next: ReadFault | undefined) => {
      fault = next
    },
    follow,
    bring: async (claude: ClaudeProcess, storedAt = claude.process.now(), label = MAIL) => {
      await scheduler.inject(`${claude.process.name}:${label}`, () =>
        mail(claude, SESSION, label, 1, storedAt, TEAM),
      )
      await takeFrame(scheduler, claude)
      await scheduler.settle()
    },
    answers: (claude: ClaudeProcess) =>
      claude.connection
        .repliesOn(`_INBOX.${MAIL}`)
        .filter((answer) => answer !== "received" && answer !== "progress"),
    isOnRow: (topic: string) => listener.row(SESSION)?.topics.includes(topic),
  }
}

describe("the topics of a session with two live processes", () => {
  test("a follow in one process stays on the listener's row through the other one's heartbeat, and both follow the topic", async () => {
    const { first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
    await follow(TEAM)
    await pass(HEARTBEAT_MS, second, first)
    expect({
      row: isOnRow(TEAM),
      followed: [one, two].map((session) => session.topics().includes(TEAM)),
    }).toEqual({ row: true, followed: [true, true] })
  })

  test("a follow in one process between the other one's two reads at a heartbeat stays on the listener's row", async () => {
    const { scheduler, listener, second, follow, isOnRow } = await twoProcesses()
    await scheduler.advance(HEARTBEAT_MS)
    const read = listener.holdNext(
      ({ process, op }) => process === "p2" && op === "read",
      "before-apply",
    )
    await takeDueTimers(scheduler, second.process.name)
    await read.reached
    await follow(TEAM)
    read.release()
    await scheduler.settle()
    expect(isOnRow(TEAM)).toBe(true)
  })

  test.each(["a heartbeat", "a registration for another reason"] as const)(
    "a topic that one process left is not put back by %s of the other",
    async (what) => {
      const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
      await follow(TEAM)
      await pass(HEARTBEAT_MS, second)
      const before = { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) }
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      if (what === "a heartbeat") await pass(HEARTBEAT_MS, second)
      else await acted(scheduler, second, "capabilities", async () => two.capabilitiesChanged())
      await scheduler.settle()
      expect({
        before,
        after: { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) },
      }).toEqual({
        before: { row: true, followed: true },
        after: { row: false, followed: false },
      })
    },
  )

  test("an unsubscribe in one process ends a topic that only the other one was asked for", async () => {
    const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
    await follow(TEAM)
    const answer = await acted(scheduler, second, "unfollow", () => two.unfollow([TEAM]))
    await pass(HEARTBEAT_MS, first, second)
    expect({ answer, row: isOnRow(TEAM), followed: one.topics().includes(TEAM) }).toEqual({
      answer: { removed: [TEAM], kept: [] },
      row: false,
      followed: false,
    })
  })

  test.each([
    ["refuses", unreadable],
    ["does not answer", () => new Promise<never>(() => undefined)],
  ] as const)(
    "a saved list that %s takes no topic off the listener's row, and the topic is followed once it can be read",
    async (_how, fault) => {
      const { second, two, pass, fail, follow, isOnRow } = await twoProcesses()
      await follow(TEAM)
      let isAway = true
      const back = Promise.withResolvers<undefined>()
      fail((sessionID) => (isAway ? Promise.race([fault(sessionID), back.promise]) : back.promise))
      for (let beat = 0; beat < 2; beat += 1) {
        await pass(HEARTBEAT_MS, second)
        await pass(12_000, second)
      }
      const away = { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) }
      isAway = false
      back.resolve(undefined)
      await pass(HEARTBEAT_MS, second)
      await pass(HEARTBEAT_MS, second)
      expect({
        away,
        back: { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) },
      }).toEqual({
        away: { row: true, followed: false },
        back: { row: true, followed: true },
      })
    },
  )

  test("a follow in one process while another one starts is taken over with its time, so a message from before it is not shown", async () => {
    const { scheduler, stateDirectory, listener, start, kill, ...world } = await twoProcesses()
    const { first, second, follow, bring, answers } = world
    kill(second)
    const storedAt = first.process.now()
    await scheduler.advance(20_000)
    const third = start("p3", { offset: 3_000 })
    const notifier = new FakeNotifier()
    const read = listener.holdNext(
      ({ process, op }) => process === "p3" && op === "read",
      "before-apply",
    )
    const { pending } = await act(scheduler, third, "start", () =>
      third.start(stateDirectory, SESSION, { notifier }),
    )
    await read.reached
    await follow(TEAM)
    read.release()
    const three = await scheduler.drive("p3's start", pending, choicesOf("p3", "write"))
    await scheduler.settle()
    await bring(third, storedAt)
    expect({
      followed: three.topics().includes(TEAM),
      shown: shownBy(notifier),
      answers: answers(third),
    }).toEqual({ followed: true, shown: 0, answers: ["done"] })
  })
})

describe("the saved time of a topic that two live processes of a session follow", () => {
  const savedTime = ({ saved }: Pick<Awaited<ReturnType<typeof twoProcesses>>, "saved">) =>
    saved(SESSION).position?.follows[TEAM]

  test.each([
    ["the other process follows the topic too", { takesOver: false, follows: true }],
    ["the other process takes the topic over from the list", { takesOver: true, follows: false }],
    [
      "the other process takes the topic over and then follows it too",
      { takesOver: true, follows: true },
    ],
  ])(
    "it stays where %s, and a message from before that is shown there and at the next start",
    async (_what, { takesOver, follows }) => {
      const world = await twoProcesses()
      const { scheduler, first, second, two, notifier, start, open, kill, pass, follow, bring } =
        world
      await follow(TEAM)
      const atFollow = savedTime(world)
      await scheduler.advance(10_000)
      const storedAt = second.process.now()
      await scheduler.advance(10_000)
      if (takesOver) await pass(HEARTBEAT_MS, second)
      if (follows) await acted(scheduler, second, "follow", () => two.follow([TEAM]))
      await acted(scheduler, second, "follow-other", () => two.follow([OTHER_TEAM]))
      const afterwards = savedTime(world)
      kill(first)
      await bring(second, storedAt)
      kill(second)
      const third = start("p3", { offset: 3_000 })
      const next = new FakeNotifier()
      await open(third, next)
      await bring(third, storedAt, `${MAIL}-for-the-next-start`)
      expect({
        isSaved: atFollow !== undefined,
        afterwards,
        shown: [shownBy(notifier), shownBy(next)],
      }).toEqual({ isSaved: true, afterwards: atFollow, shown: [1, 1] })
    },
  )

  test("it is that of the later follow where one process left the topic in between, also after mail reached the other", async () => {
    const world = await twoProcesses({ isFollowedFirst: true })
    const { scheduler, first, one, second, follow, bring } = world
    const before = savedTime(world) ?? Number.NaN
    await scheduler.advance(4_000)
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(4_000)
    await follow(TEAM)
    const again = savedTime(world) ?? Number.NaN
    await bring(second)
    expect({ moved: again - before >= 8_000, kept: savedTime(world) === again }).toEqual({
      moved: true,
      kept: true,
    })
  })
})

describe("a message on a topic that only the other live process of the session was asked for", () => {
  test.each([
    ["has read the saved list since the follow", true],
    ["has not read the saved list since the follow", false],
  ])(
    "it is shown by a process that %s, where the first one saved it and ended before it was shown",
    async (_what, isRead) => {
      const { scheduler, first, second, notifier, kill, pass, follow, bring, answers } =
        await twoProcesses({ firstNotifier: new StuckNotifier() })
      await follow(TEAM)
      if (isRead) await pass(HEARTBEAT_MS, first, second)
      await bring(first)
      kill(first)
      await scheduler.settle()
      await bring(second)
      expect({ shown: shownBy(notifier), answers: answers(second) }).toEqual({
        shown: 1,
        answers: ["done"],
      })
    },
  )

  test("it waits while the saved list cannot be read, the person is told once, and it is shown when the list answers", async () => {
    const { second, notifier, pass, fail, follow, bring, answers } = await twoProcesses()
    await follow(TEAM)
    fail(unreadable)
    await bring(second)
    for (let step = 0; step < 36; step += 1) await pass(5_000, second)
    const notices = () =>
      notifier.notifications.filter(({ content }) => content.includes("Envoy inbound")).length
    const away = { answers: answers(second), shown: shownBy(notifier), notices: notices() }
    fail(undefined)
    for (let step = 0; step < 12; step += 1) await pass(5_000, second)
    expect({ away, back: { answers: answers(second), shown: shownBy(notifier) } }).toEqual({
      away: { answers: [], shown: 0, notices: 1 },
      back: { answers: ["done"], shown: 1 },
    })
  })

  test.each([
    ["stops", "refused:shutdown"],
    ["leaves the session", "refused:switch"],
  ] as const)(
    "it goes back to the listener where the process that waits for the saved list %s, and the next start shows it",
    async (how, refusal) => {
      const { scheduler, stateDirectory, first, second, two, notifier, ...world } =
        await twoProcesses()
      const { start, open, kill, pass, fail, follow, bring, answers } = world
      await follow(TEAM)
      kill(first)
      fail(unreadable)
      await bring(second)
      const waiting = answers(second)
      let hasLeft = false
      if (how === "stops") {
        const { pending } = await act(scheduler, second, "stop", () => two.shutdown())
        void pending.then(() => {
          hasLeft = true
        })
      } else {
        await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
      }
      for (let waited = 0; waited < 200 && !hasLeft; waited += 1) {
        await pass(1_000, second)
        hasLeft ||= second.session() === "ses_next"
      }
      const left = { hasLeft, answers: answers(second), shown: shownBy(notifier) }
      fail(undefined)
      const third = start("p3", { offset: 3_000 })
      const next = new FakeNotifier()
      await open(third, next)
      await bring(third)
      expect({ waiting, left, next: { answers: answers(third), shown: shownBy(next) } }).toEqual({
        waiting: [],
        left: { hasLeft: true, answers: [refusal, "nak"], shown: 0 },
        next: { answers: ["done"], shown: 1 },
      })
    },
  )

  test("once the process that waits for the saved list has left the session, the message asks for no list of the next session", async () => {
    const { scheduler, stateDirectory, second, pass, reads, fail, follow, bring } =
      await twoProcesses()
    await follow(TEAM)
    fail(unreadable)
    await bring(second)
    await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
    for (let waited = 0; waited < 200 && second.session() !== "ses_next"; waited += 1) {
      await pass(1_000, second)
    }
    reads.length = 0
    fail(undefined)
    for (let step = 0; step < 3; step += 1) await pass(5_000, second)
    expect({ session: second.session(), isAskedAgain: reads.includes(SESSION) }).toEqual({
      session: "ses_next",
      isAskedAgain: true,
    })
    expect(reads.filter((session) => session === "ses_next")).toEqual([])
  })

  test("it is answered unseen where the saved list answers again and does not hold its topic", async () => {
    const { second, notifier, pass, fail, bring, answers } = await twoProcesses()
    fail(unreadable)
    await bring(second)
    const away = answers(second)
    fail(undefined)
    for (let step = 0; step < 12; step += 1) await pass(5_000, second)
    expect({ away, back: answers(second), shown: shownBy(notifier) }).toEqual({
      away: [],
      back: ["done"],
      shown: 0,
    })
  })
})
