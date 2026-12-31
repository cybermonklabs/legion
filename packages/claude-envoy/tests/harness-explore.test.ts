import { describe, expect, test } from "bun:test"
import {
  type ActOutcome,
  type ExploreRun,
  explore,
  type MailView,
  playSteps,
  removable,
  type ScheduleEntry,
  topicIdentity,
} from "@legion/envoy-client/test/harness-invariants"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { createListenerModel } from "@legion/envoy-client/test/listener-model"
import { expandSubscriptionTopics } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import type { ChannelSession } from "../src/envoy-channel-server"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  mail,
  started as startedSession,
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

const EXPLORE = { depth: 2, samples: 60, length: 6, seed: 0x15266 } as const

const EXPLORE_GUARD_MS = 300_000

const DRAIN_STEPS = 200

const OUTAGE_STEPS = 50

const HEARTBEAT_MS = 60_000

const DRAIN_MS = 2 * HEARTBEAT_MS + 1

const HANDOFF_POLL_MS = 250

const MOST_LIVE = 2

const MOST_STARTED = 3

const STALE_BY_MS = 10 * 60_000

const LAG_MS = 1_500

const TEAM = "notifications.team.claude-explore"

const ISSUE_KEY = "INFRA-13"

const ISSUE = `notifications.dispatch.issue.${ISSUE_KEY}.>`

const TOPICS = {
  team: TEAM,
  issue: ISSUE,
  twin: `notifications.dispatch.issue.INFRA.${ISSUE_KEY}.>`,
  base: `notifications.dispatch.issue.${ISSUE_KEY}`,
  github: "notifications.github.acme.widgets.issue.94.>",
} as const

type Act = Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>

type Host = {
  readonly claude: ClaudeProcess
  readonly session: ChannelSession
  readonly notifier: FakeNotifier
  readonly handoff: boolean
}

const SCHEDULER_CHOICE = /^(call|frame|timer|advance|lag|kill):/

async function unfollowed(
  session: ChannelSession,
  topic: string,
  topics: readonly string[],
): Promise<ActOutcome> {
  const identities = topics.map(topicIdentity)
  const followed = session.topics().some((each) => identities.includes(topicIdentity(each)))
  const { removed, registrationError } = await session.unfollow([topic])
  if (!followed || !removed.some((each) => topics.includes(each))) return "failed"
  return registrationError === undefined ? "removed" : "owed"
}

function openRun(run: number): ExploreRun {
  const sessionID = `ses_claude_explore_${run}`
  const stateDirectory = scratchState()
  const model = createListenerModel()
  const { scheduler, start, saved } = scheduledClaude(model, { seed: EXPLORE.seed, product })
  const schedule: ScheduleEntry[] = []
  const hosts = new Map<string, Host>()
  const pending = new Map<string, Set<Promise<unknown>>>()
  const held = new Set<string>()
  const lost = new Set<string>()
  const reads = new Set<string>()
  const failing = new Set<string>()
  const stopping = new Set<string>()
  const frames: MailView["frames"][number][] = []
  const cards: MailView["cards"][number][] = []
  let started = 0
  let steps = 0
  let relayed = 0
  scheduler.hold(
    ({ process, op }) =>
      (op === "subscribe" || op === "unsubscribe") &&
      (held.delete(process) || failing.has(process)),
    "before-apply",
  )
  scheduler.hold(({ process, op }) => op === "unsubscribe" && lost.delete(process), "after-apply")
  scheduler.hold(({ process, op }) => op === "read" && reads.delete(process), "before-apply")

  const live = () =>
    [...hosts.values()].filter(
      ({ claude }) => claude.process.alive() && !stopping.has(claude.process.name),
    )

  const inject = async ({ claude }: Host, what: string, work: () => Promise<unknown>) => {
    const { name, run: within } = claude.process
    const own = pending.get(name) ?? new Set<Promise<unknown>>()
    pending.set(name, own)
    steps += 1
    await scheduler.inject(`${name}:${what}#${steps}`, () => {
      const running = within(work)
      const settled: Promise<unknown> = running.then(
        () => own.delete(settled),
        () => own.delete(settled),
      )
      own.add(settled)
      return running
    })
  }

  const takeFrame = async ({ claude }: Host): Promise<void> => {
    const frame = scheduler.choices().find(choicesOf(claude.process.name, "frame"))
    if (frame !== undefined) await scheduler.take(frame.id)
  }

  const showCards = (): void => {
    for (const { eventID } of frames) {
      if (cards.some((card) => card.eventID === eventID)) continue
      const shown = [...hosts.values()].some(({ notifier }) =>
        notifier.notifications.some(({ content }) => content.includes(eventID)),
      )
      if (shown) cards.push({ eventID, after: schedule.length })
    }
  }

  const startProcess = async (handoff: boolean): Promise<void> => {
    started += 1
    const name = `p${started}`
    const claude = start(name, { offset: started * 1_000 })
    const notifier = new FakeNotifier()
    schedule.push({ kind: "start", process: name })
    const session = await startedSession(scheduler, claude, stateDirectory, sessionID, {
      notifier,
      ...(handoff ? { handoffPid: claude.pid } : {}),
    })
    hosts.set(name, { claude, session, notifier, handoff })
  }

  const act = async (
    host: Host,
    kind: "follow" | "unfollow",
    topic: string,
    mode: string | undefined,
  ): Promise<void> => {
    const { process } = host.claude
    const { name } = process
    const topics = expandSubscriptionTopics([topic])
    const entry: Act = {
      kind,
      process: name,
      topics,
      at: process.now(),
      calls: model.log().length,
      outcome: "pending",
    }
    const at = schedule.push(entry) - 1
    const settle = (outcome: ActOutcome) => {
      schedule[at] = { ...entry, outcome }
    }
    if (mode === "hold" || mode === "fail") held.add(name)
    if (mode === "lost") lost.add(name)
    await inject(host, `${kind}:${topic}`, () =>
      (kind === "follow"
        ? host.session.follow([topic]).then(() => "followed" as const)
        : unfollowed(host.session, topic, topics)
      ).then(settle, () => settle("failed")),
    )
    held.delete(name)
    lost.delete(name)
    if (mode !== "fail") return
    failing.add(name)
    try {
      for (let step = 0; step < OUTAGE_STEPS && schedule[at] === entry; step += 1) {
        const choices = scheduler.choices().filter((choice) => choice.process === name)
        const next =
          choices.find(({ id }) => id.startsWith("call:") && id.endsWith(":fail")) ??
          choices.find(({ kind }) => kind === "timer") ??
          scheduler.choices().find(({ kind }) => kind === "advance")
        if (next === undefined) break
        await scheduler.take(next.id)
      }
    } finally {
      failing.delete(name)
    }
  }

  const removal = async (host: Host, stale: boolean): Promise<void> => {
    const { process } = host.claude
    const storedAt = process.now() - (stale ? STALE_BY_MS : 0)
    relayed += 1
    const seq = relayed
    schedule.push({
      kind: "removal",
      process: process.name,
      topics: removable(schedule, expandSubscriptionTopics([ISSUE]), storedAt),
      at: process.now(),
      calls: model.log().length,
    })
    await inject(host, "dispatch-removal", async () =>
      dispatchRemoval(host.claude, sessionID, `removal-${run}-${seq}`, storedAt, [ISSUE], seq),
    )
    await takeFrame(host)
  }

  const delivery = async (host: Host, old: boolean): Promise<void> => {
    relayed += 1
    const seq = relayed
    const eventID = `mail-${run}-${seq}`
    const storedAt = host.claude.process.now() - (old ? STALE_BY_MS : 0)
    frames.push({ eventID, topic: TEAM, storedAt })
    await inject(host, "mail", async () =>
      mail(host.claude, sessionID, eventID, seq, storedAt, TEAM),
    )
    await takeFrame(host)
    await scheduler.settle()
    showCards()
  }

  const visit = async (host: Host): Promise<void> => {
    for (const next of [`${sessionID}_away`, sessionID]) {
      await inject(host, `handoff:${next}`, () => host.claude.handOff(stateDirectory, next))
      await scheduler.advance(HANDOFF_POLL_MS)
      await takeHandoffPoll(scheduler, host.claude)
    }
  }

  const stop = async (host: Host): Promise<void> => {
    const { name } = host.claude.process
    schedule.push({ kind: "stop", process: name })
    stopping.add(name)
    await inject(host, "stop", () => host.session.shutdown())
  }

  const acts = ({ claude, handoff }: Host): string[] => {
    const { name, offset } = claude.process
    return [
      ...Object.keys(TOPICS).flatMap((topic) => [
        `${name}:follow:${topic}`,
        `${name}:unfollow:${topic}`,
      ]),
      `${name}:follow:team:hold`,
      `${name}:unfollow:team:hold`,
      `${name}:unfollow:team:lost`,
      `${name}:unfollow:team:fail`,
      `${name}:dispatch-removal`,
      `${name}:dispatch-removal:stale`,
      `${name}:mail`,
      `${name}:mail:old`,
      ...(handoff ? [`${name}:visit`] : []),
      `${name}:reconnect`,
      `${name}:hold-read`,
      `${name}:stop`,
      `lag:${name}:${offset() - LAG_MS}`,
    ]
  }

  const busy = (): boolean =>
    scheduler.choices().some(({ kind }) => kind === "call" || kind === "frame") ||
    live().some(({ claude }) => (pending.get(claude.process.name)?.size ?? 0) > 0)

  return {
    options: () => [
      ...live().flatMap(acts),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start", "start:handoff"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind !== "event")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      if (id === "start" || id === "start:handoff") return await startProcess(id !== "start")
      const [name = "", verb, topic, mode] = id.split(":")
      if (SCHEDULER_CHOICE.test(id)) {
        if (name === "kill" && verb !== undefined) schedule.push({ kind: "crash", process: verb })
        await scheduler.take(id)
        return
      }
      const host = hosts.get(name)
      if (host === undefined) throw new Error(`${id} names no process of this run`)
      if (verb === "dispatch-removal") return await removal(host, topic === "stale")
      if (verb === "mail") return await delivery(host, topic === "old")
      if (verb === "visit") return await visit(host)
      if (verb === "reconnect") {
        return await inject(host, "reconnect", async () => host.claude.status("reconnect"))
      }
      if (verb === "hold-read") {
        reads.add(name)
        return
      }
      if (verb === "stop") return await stop(host)
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[topic as keyof typeof TOPICS],
        mode,
      )
    },
    observe: async (drained) => {
      const quiet = !busy()
      showCards()
      const { state, position } = saved(sessionID)
      return {
        session: sessionID,
        schedule: [...schedule],
        log: model.log(),
        row: model.row(sessionID),
        hosts: quiet
          ? live().map(({ claude, session }) => ({
              process: claude.process.name,
              followed: session.topics(),
            }))
          : [],
        durable: { state, consumer: position },
        mail: { frames: [...frames], cards: [...cards] },
        quiet,
        drained: drained && quiet,
      }
    },
    drain: async () => {
      let advanced = 0
      for (let step = 0; step < DRAIN_STEPS; step += 1) {
        const choices = scheduler.choices()
        const next =
          choices.filter(({ kind, id }) => kind === "call" && id.endsWith(":release")).at(-1) ??
          choices.find(
            ({ kind, what }) =>
              kind === "frame" || (kind === "timer" && !what.startsWith("watchFile ")),
          )
        if (next !== undefined) {
          await scheduler.take(next.id)
          continue
        }
        const advance = choices.find(({ kind }) => kind === "advance")
        if (advance === undefined || advanced >= DRAIN_MS) return
        const by = Math.max(Number(advance.id.slice("advance:".length)), HANDOFF_POLL_MS)
        advanced += by
        await scheduler.advance(by)
      }
    },
    close: async () => scheduler.uninstall(),
  }
}

async function opening(run: number): Promise<ExploreRun> {
  const opened = openRun(run)
  for (const step of ["start", "p1:follow:team", "p1:follow:issue"]) await opened.play(step)
  return opened
}

const ALPHABET: readonly (readonly string[])[] = [
  ["start"],
  ["start:handoff", "p2:visit"],
  ["p1:follow:twin"],
  ["p1:follow:base"],
  ["p1:follow:github"],
  ["p1:unfollow:github"],
  ["p1:follow:team:hold", "call:p1:"],
  ["p1:unfollow:team:hold", "call:p1:"],
  ["p1:unfollow:team:lost", "call:p1:"],
  ["p1:unfollow:team:fail"],
  ["p1:dispatch-removal"],
  ["p1:dispatch-removal:stale"],
  ["p1:mail"],
  ["p1:mail:old"],
  ["p1:reconnect"],
  ["p1:hold-read", "p1:reconnect"],
  ["p1:stop"],
  ["lag:p1:", "p1:unfollow:team"],
  ["p1:unfollow:team", "kill:p1", "start"],
]

describe("the explorer over Claude sessions in simulated processes", () => {
  test("every step that the explorer can take plays on the Claude host, and its schedule is judged", async () => {
    let runs = 0
    for (const steps of ALPHABET) await playSteps(await opening(++runs), steps)
    expect(runs).toBe(ALPHABET.length)
  })

  test.skipIf(process.env["HARNESS_EXPLORE_PRODUCT"] !== "1")(
    "the Claude host keeps every invariant over the explored schedules",
    async () => {
      useRowGuard(EXPLORE_GUARD_MS)
      let runs = 0
      const { found } = await explore({ ...EXPLORE, open: () => opening(++runs) })
      expect(found).toEqual({})
    },
    EXPLORE_GUARD_MS,
  )
})
