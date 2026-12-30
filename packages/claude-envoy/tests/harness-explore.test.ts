import { describe, expect, test } from "bun:test"
import { mkdtempSync } from "node:fs"
import { tmpdir } from "node:os"
import { basename, join } from "node:path"
import {
  type Exploration,
  type ExploreRun,
  explore,
  type Invariant,
  type ScheduleEntry,
  topicIdentity,
} from "@legion/envoy-client/test/harness-invariants"
import { mockScheduledFileSystem } from "@legion/envoy-client/test/harness-scheduler"
import { createListenerModel, type ListenerModel } from "@legion/envoy-client/test/listener-model"
import {
  createEnvoyClient,
  createInterestScope,
  expandSubscriptionTopics,
  type InterestScope,
} from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import type { ChannelSession } from "../src/envoy-channel-server"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { type ClaudeProcess, type ClaudeProduct, useScheduledClaude } from "./scheduled-claude"

type DebtClearing = { owed: Set<string>; readonly lost: Set<string> }

let clearing: DebtClearing | undefined

function clearedDebt(fault: DebtClearing, contents: string): string {
  const saved = JSON.parse(contents)
  const state = saved?.state
  if (state === undefined) return contents
  const unfollowed: string[] = Array.isArray(state.unfollowed) ? state.unfollowed : []
  if ([...fault.owed].some((topic) => !unfollowed.includes(topic))) {
    for (const topic of fault.owed) fault.lost.add(topic)
  }
  const kept = unfollowed.filter((topic) => !fault.lost.has(topic))
  fault.owed = new Set(kept)
  return `${JSON.stringify({ ...saved, state: { ...state, unfollowed: kept } })}\n`
}

mockScheduledFileSystem({
  adapt: (native) => ({
    ...native,
    writeFile: (file, data, options) =>
      native.writeFile(
        file,
        clearing !== undefined &&
          basename(String(file)).startsWith("replay-") &&
          typeof data === "string"
          ? clearedDebt(clearing, data)
          : data,
        options,
      ),
  }),
})
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const { readReplayState, replayStateFile } = await import("../src/replay-state")
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()

const scheduledClaude = useScheduledClaude()

const EXPLORE = { depth: 2, samples: 60, length: 6, seed: 0x15266 } as const

const EXPLORE_GUARD_MS = 60_000

const DRAIN_STEPS = 200

const OUTAGE_STEPS = 50

const HEARTBEAT_MS = 60_000

const DRAIN_MS = 2 * HEARTBEAT_MS + 1

const MOST_LIVE = 2

const MOST_STARTED = 3

const TEAM = "notifications.team.claude-explore"

const ISSUE_KEY = "INFRA-13"

const ISSUE = `notifications.dispatch.issue.${ISSUE_KEY}.>`

const TOPICS = { team: TEAM, issue: ISSUE } as const

type Fault = "reordered" | "debt-cleared" | "expansion-twice"

type ActRecord = {
  -readonly [Key in keyof Extract<
    ScheduleEntry,
    { readonly kind: "follow" | "unfollow" }
  >]: Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>[Key]
}

type Host = { readonly claude: ClaudeProcess; readonly session: ChannelSession }

const SCHEDULER_KINDS = ["call:", "frame:", "write:", "timer:", "advance:", "kill:"]

function isChoice(id: string): boolean {
  return SCHEDULER_KINDS.some((kind) => id.startsWith(kind))
}

function names(list: readonly string[] | undefined, topics: readonly string[]): boolean {
  return list?.some((each) => topics.includes(each)) ?? false
}

function reorderingRemovals(inner: ListenerModel): ListenerModel {
  return {
    ...inner,
    fetchFor: (process) => {
      const sent = inner.fetchFor(process)
      const deferred: Parameters<typeof fetch>[] = []
      return Object.assign(
        async (...request: Parameters<typeof fetch>): Promise<Response> => {
          const [input, init] = request
          const url = new URL(input instanceof Request ? input.url : String(input))
          if (url.pathname.endsWith("/unsubscribe") && typeof init?.body === "string") {
            deferred.push(request)
            return Response.json({ removed: JSON.parse(init.body).topics ?? [] })
          }
          const answer = await sent(input, init)
          for (const later of deferred.splice(0)) await sent(...later)
          return answer
        },
        { preconnect: fetch.preconnect },
      )
    },
  }
}

function expandingTwice(inner: ListenerModel, scopes: Map<string, InterestScope>): ListenerModel {
  return {
    ...inner,
    fetchFor: (process) => {
      const sent = inner.fetchFor(process)
      const removed = new Map<string, Set<string>>()
      return Object.assign(
        async (...request: Parameters<typeof fetch>): Promise<Response> => {
          const [input, init] = request
          const answer = await sent(input, init)
          const url = new URL(input instanceof Request ? input.url : String(input))
          const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined
          if (answer.status !== 200 || body === undefined) return answer
          const session: string = body.session_id
          const topics: readonly string[] = body.topics ?? []
          const expanded = removed.get(session) ?? new Set<string>()
          removed.set(session, expanded)
          if (url.pathname.endsWith("/unsubscribe")) for (const topic of topics) expanded.add(topic)
          const again = topics.filter((topic) => expanded.has(topic))
          const scope = scopes.get(process)
          if (!url.pathname.endsWith("/subscribe") || again.length === 0 || scope === undefined) {
            return answer
          }
          scope.lastSubscribe.delete(session)
          scope.issued = Math.max(scope.now() * 1000, scope.issued + 1)
          await sent(new URL("/v1/interests/unsubscribe", url).toString(), {
            method: "POST",
            headers: init?.headers ?? {},
            body: JSON.stringify({
              session_id: session,
              topics: again,
              interest_order: scope.issued,
            }),
          })
          return answer
        },
        { preconnect: fetch.preconnect },
      )
    },
  }
}

function removalFrame(sessionID: string, seq: number, storedAt: number) {
  const agent = `notifications.agent.${sessionID}`
  const by = { kind: "user", id: "alice" }
  return {
    subject: agent,
    seq,
    raw: JSON.stringify({
      event_id: `dispatch-remove-${seq}`,
      source: "dispatch",
      source_event_id: `remove-${seq}`,
      topic: agent,
      dedupe_key: `dispatch-remove-${seq}`,
      issued_at: 1,
      payload_summary: `${ISSUE_KEY} subscription removed`,
      payload: JSON.stringify({
        issue_key: ISSUE_KEY,
        type: "subscription.removed",
        actor: by,
        payload: { session_id: sessionID, by, topics: [ISSUE] },
      }),
    }),
    reply: `_INBOX.explore.relay.${seq}`,
    storedAt: new Date(storedAt).toISOString(),
  }
}

function openRun(fault: Fault | undefined, run: number): ExploreRun {
  const sessionID = `ses_claude_explore_${run}`
  const stateDirectory = scratchState()
  const model = createListenerModel()
  const scopes = new Map<string, InterestScope>()
  const listener =
    fault === "expansion-twice"
      ? expandingTwice(model, scopes)
      : fault === "reordered"
        ? reorderingRemovals(model)
        : model
  const { scheduler, start } = scheduledClaude(listener, { seed: EXPLORE.seed, product })
  clearing = fault === "debt-cleared" ? { owed: new Set(), lost: new Set() } : undefined
  const schedule: ScheduleEntry[] = []
  const hosts = new Map<string, Host>()
  const pending = new Map<string, Set<Promise<unknown>>>()
  const armed = new Set<string>()
  const failing = new Set<string>()
  let started = 0
  let steps = 0
  let relayed = 0
  scheduler.hold(
    ({ process, op }) =>
      (op === "subscribe" || op === "unsubscribe") &&
      (armed.delete(process) || failing.has(process)),
    "before-apply",
  )

  const live = () => [...hosts.values()].filter(({ claude }) => claude.process.alive())

  const track = (name: string, work: Promise<unknown>): void => {
    const own = pending.get(name) ?? new Set<Promise<unknown>>()
    pending.set(name, own)
    const settled: Promise<unknown> = work.then(
      () => own.delete(settled),
      () => own.delete(settled),
    )
    own.add(settled)
  }

  const startProcess = async (): Promise<void> => {
    started += 1
    const name = `p${started}`
    const claude = start(name, { offset: started * 1_000 })
    const scope = createInterestScope(claude.process.now)
    scopes.set(name, scope)
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      interestScope: scope,
      retryDraw: claude.process.random,
      fetch: scheduler.fetchFor(claude.process, async (input) => {
        const path = new URL(input instanceof Request ? input.url : String(input)).pathname
        return path.startsWith("/v1/roles/")
          ? Response.json({ error: "no holder" }, { status: 404 })
          : Response.json({})
      }),
    })
    schedule.push({
      kind: "start",
      process: name,
      visit: sessionID,
      row: sessionID,
      calls: model.log().length,
    })
    steps += 1
    const { outcome } = await scheduler.inject(`${name}:start#${steps}`, () =>
      claude.start(stateDirectory, sessionID, { client }),
    )
    const session = await scheduler.settled(`${name}'s start`, outcome)
    hosts.set(name, { claude, session })
  }

  const act = async (
    host: Host,
    kind: "follow" | "unfollow",
    topic: string,
    mode: "plain" | "hold" | "fail",
  ): Promise<void> => {
    const { claude, session } = host
    const name = claude.process.name
    const topics = expandSubscriptionTopics([topic])
    const followed = session
      .topics()
      .some((each) => topics.some((topic) => topicIdentity(topic) === topicIdentity(each)))
    const record: ActRecord = {
      kind,
      process: name,
      visit: sessionID,
      row: sessionID,
      topics,
      at: claude.process.now(),
      calls: model.log().length,
      outcome: "pending",
    }
    schedule.push(record)
    if (mode !== "plain") armed.add(name)
    steps += 1
    await scheduler.inject(`${name}:${kind}:${topic}#${steps}`, () => {
      const acting = claude.process
        .run(() =>
          kind === "follow"
            ? session.follow([topic]).then(() => "followed" as const)
            : session
                .unfollow([topic])
                .then(({ removed, refused, registrationError }) =>
                  names(refused, topics)
                    ? ("refused" as const)
                    : !followed || !names(removed, topics)
                      ? ("failed" as const)
                      : registrationError === undefined
                        ? ("removed" as const)
                        : ("owed" as const),
                ),
        )
        .then(
          (outcome) => {
            record.outcome = outcome
          },
          () => {
            record.outcome = "failed"
          },
        )
      track(name, acting)
      return acting
    })
    armed.delete(name)
    if (mode !== "fail") return
    failing.add(name)
    try {
      for (let step = 0; step < OUTAGE_STEPS && record.outcome === "pending"; step += 1) {
        const choices = scheduler.choices().filter(({ process }) => process === name)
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

  const dispatchRemoval = async (host: Host): Promise<void> => {
    const { claude } = host
    const name = claude.process.name
    relayed += 1
    schedule.push({
      kind: "removal",
      cause: "dispatch",
      process: name,
      visit: sessionID,
      row: sessionID,
      topics: expandSubscriptionTopics([ISSUE]),
      at: claude.process.now(),
      calls: model.log().length,
    })
    steps += 1
    await scheduler.inject(`${name}:dispatch-removal#${steps}`, () =>
      claude.relay(sessionID, removalFrame(sessionID, relayed, claude.process.now())),
    )
    const frame = scheduler.choices().find(({ id }) => id.startsWith(`frame:${name}:`))
    if (frame !== undefined) await scheduler.take(frame.id)
  }

  const acts = ({ claude }: Host): string[] => {
    const name = claude.process.name
    return [
      ...Object.keys(TOPICS).flatMap((topic) => [
        `${name}:follow:${topic}`,
        `${name}:follow:${topic}:hold`,
        `${name}:unfollow:${topic}`,
        `${name}:unfollow:${topic}:fail`,
      ]),
      `${name}:dispatch-removal`,
    ]
  }

  const busy = (): boolean =>
    scheduler
      .choices()
      .some(({ kind }) => kind === "call" || kind === "frame" || kind === "write") ||
    live().some(({ claude }) => (pending.get(claude.process.name)?.size ?? 0) > 0)

  return {
    options: () => [
      ...live().flatMap(acts),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind !== "event")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      if (id === "start") return await startProcess()
      if (isChoice(id)) {
        if (id.startsWith("kill:")) {
          schedule.push({
            kind: "crash",
            process: id.slice("kill:".length),
            calls: model.log().length,
          })
        }
        await scheduler.take(id)
        return
      }
      const [name, verb, topic, mode] = id.split(":")
      const host = hosts.get(name ?? "")
      if (host === undefined) throw new Error(`${id} names no process of this run`)
      if (verb === "dispatch-removal") return await dispatchRemoval(host)
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[topic as keyof typeof TOPICS],
        mode === "hold" || mode === "fail" ? mode : "plain",
      )
    },
    observe: async (drained) => {
      const quiet = !busy()
      const saved = await readReplayState(replayStateFile(stateDirectory, sessionID))
      return {
        schedule: schedule.map((each) => ({ ...each })),
        log: model.log(),
        rows: { [sessionID]: model.row(sessionID) },
        hosts: quiet
          ? live().map(({ claude, session }) => ({
              process: claude.process.name,
              visit: sessionID,
              followed: session.topics(),
            }))
          : [],
        durable: { [sessionID]: { state: saved.state, consumer: saved.consumer } },
        mail: { frames: [], cards: [] },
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
          choices.find(({ kind }) => kind === "frame" || kind === "write" || kind === "timer")
        if (next !== undefined) {
          await scheduler.take(next.id)
          continue
        }
        const advance = choices.find(({ kind }) => kind === "advance")
        if (advance === undefined || advanced >= DRAIN_MS) return
        advanced += Number(advance.id.slice("advance:".length))
        await scheduler.take(advance.id)
      }
    },
    close: async () => {
      scheduler.uninstall()
      clearing = undefined
    },
  }
}

async function opening(fault: Fault | undefined, run: number): Promise<ExploreRun> {
  const opened = openRun(fault, run)
  await opened.play("start")
  await opened.play("p1:follow:team")
  await opened.play("p1:follow:issue")
  return opened
}

function foundBy(exploration: Exploration): Partial<Record<Invariant, string[]>> {
  return Object.fromEntries(
    Object.entries(exploration.found).map(([invariant, found]) => [
      invariant,
      (found?.shortest ?? []).map(
        ({ sequence, read, drained }) =>
          `${sequence.join(" ")}${drained ? " (drain)" : ""}: ${read}`,
      ),
    ]),
  )
}

describe("the explorer over Claude sessions in simulated processes", () => {
  const planted: [Fault, Invariant][] = [
    ["reordered", "refusal-has-cause"],
    ["debt-cleared", "settles-what-was-sent"],
    ["expansion-twice", "followed-survives"],
  ]

  test.each(planted)(
    "a planted %s fault is caught as %s by the explorer's exhaustive walk",
    async (fault, invariant) => {
      useRowGuard(EXPLORE_GUARD_MS)
      let runs = 0
      const exploration = await explore({
        ...EXPLORE,
        stopAt: (finding) => finding.invariant === invariant,
        open: () => opening(fault, ++runs),
      })
      const caught = (exploration.found[invariant]?.shortest ?? []).some(
        ({ sequence }) => sequence.length <= EXPLORE.depth,
      )
      expect({ caught, found: caught ? {} : foundBy(exploration) }).toEqual({
        caught: true,
        found: {},
      })
    },
    EXPLORE_GUARD_MS,
  )

  test.skipIf(process.env["HARNESS_EXPLORE_PRODUCT"] !== "1")(
    "the product at this head keeps every invariant over the explored schedules",
    async () => {
      useRowGuard(EXPLORE_GUARD_MS)
      const trace = join(mkdtempSync(join(tmpdir(), "harness-explore-claude-")), "violations.jsonl")
      let runs = 0
      const exploration = await explore({
        ...EXPLORE,
        trace,
        open: () => opening(undefined, ++runs),
      })
      console.error(
        `explored ${exploration.played} Claude schedules, ${exploration.undone} cross-process undos; violations kept in ${trace}`,
      )
      expect(foundBy(exploration)).toEqual({})
    },
    EXPLORE_GUARD_MS,
  )
})
