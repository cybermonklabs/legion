/**
 * The live view's control subject on a Claude Code session (`startAgentStream`,
 * `../src/agent-stream-runner`): what a viewer's `replay` is answered with, what a `watch` arms,
 * what a message that is neither does, and where both subjects go after a `/clear`.
 *
 * The mod is a fake here: the events it sends and the answers its `$` calls give are the two
 * things this exercises, and the real one is driven over a socket by `./mod-link.test.ts`.
 */
import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import {
  type AgentStreamOptions,
  type AgentStreamRunner,
  startAgentStream,
} from "../src/agent-stream-runner"
import { sessionAdmission } from "../src/channel-connection"
import { controlSubscription } from "../src/control-subscription"
import type { ModLink } from "../src/mod-link"
import { FakeNats, waitFor } from "./channel-session-harness"

const { appendFile, mkdir, readFile, rename, writeFile } = fs
const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const CLEARED = "0c3b6f6e-0000-4000-8000-000000000002"
const temp = temporaryDirectories("claude-live-history-")

const MODEL_ROW = {
  isLocked: false,
  key: "model",
  kind: "choice",
  label: "Model",
  options: ["default", "sonnet", "opus"],
  provider: { plugin: "engine", tier: "core" },
  value: "Default (recommended)",
} as const

/** Let the pump's iterator, the link's reader and the mod's answers run. Nothing under test
 *  waits on a timer here — every hand-off is a promise — so draining the microtask queue is the
 *  whole wait, and the suite never pays the clock for it. */
async function settle(): Promise<void> {
  for (let pass = 0; pass < 50; pass += 1) await Promise.resolve()
}

interface LinkHarness {
  readonly link: ModLink
  readonly push: (...events: readonly ModEvent[]) => void
  readonly moveSession: (sessionId: string) => void
  readonly calls: ModCallName[]
  readonly close: () => void
}

function fakeLink(): LinkHarness {
  const queued: ModEvent[] = []
  const listeners: ((sessionId: string) => void)[] = []
  const calls: ModCallName[] = []
  let waiter: PromiseWithResolvers<void> | undefined
  let ended = false
  let sessionId: string | undefined = SESSION

  const events = (async function* (): AsyncGenerator<ModEvent> {
    for (;;) {
      const event = queued.shift()
      if (event !== undefined) {
        yield event
        continue
      }
      if (ended) return
      waiter = Promise.withResolvers<void>()
      await waiter.promise
    }
  })()

  const answers: { [N in ModCallName]?: ModCallResults[N] } = {
    "command.list": [
      { description: "Compact the conversation", name: "compact", source: "builtin" },
      { description: "What Envoy knows", name: "claude-envoy:envoy", source: "plugin" },
    ],
    "config.list": [MODEL_ROW],
    "session.model": "claude-sonnet-5",
  }

  const link: ModLink = {
    close: async () => {
      ended = true
      waiter?.resolve()
    },
    connected: () => !ended,
    events,
    onSessionId: (listener) => void listeners.push(listener),
    onConnected: () => undefined,
    request: <N extends ModCallName>(
      call: N,
      _args: ModCallArguments[N],
    ): Promise<ModCallResults[N]> => {
      calls.push(call)
      const answer = answers[call]
      if (answer === undefined) return Promise.reject(new Error(`no answer for ${call}`))
      return Promise.resolve(answer)
    },
    sessionId: () => sessionId,
    socketPath: "/scratch/claude-envoy-test.sock",
  }

  return {
    calls,
    close: () => {
      ended = true
      waiter?.resolve()
    },
    link,
    moveSession: (next) => {
      sessionId = next
      for (const listener of listeners) listener(next)
    },
    push: (...events_) => {
      queued.push(...events_)
      waiter?.resolve()
    },
  }
}

interface Running {
  readonly nats: FakeNats
  readonly mod: LinkHarness
  readonly runner: AgentStreamRunner
  readonly warnings: string[]
  /** Every event the stream handed on, which is what the session behind it reads. */
  readonly observed: ModEvent[]
  /** Publish one control message and answer it on `reply`, then let the pump run. */
  readonly control: (session: string, body: unknown, reply?: string) => Promise<void>
  /** The answer on `reply`, or undefined when nothing was sent. */
  readonly answered: (reply: string) => AgentStreamReplay | AgentStreamHistoryPage | undefined
  readonly frames: (session: string) => AgentStreamFrame[]
}

function running(
  admitted?: (session: string) => Promise<void>,
  sessionId = SESSION,
  options?: Partial<Pick<AgentStreamOptions, "followsSessionId" | "now" | "tagFor" | "transcript">>,
): Running {
  const nats = new FakeNats()
  const mod = fakeLink()
  const warnings: string[] = []
  const observed: ModEvent[] = []
  const runner = startAgentStream({
    connection: nats,
    followsSessionId: true,
    link: mod.link,
    observe: (event) => void observed.push(event),
    sessionId,
    warn: (text) => void warnings.push(text),
    ...(admitted === undefined ? {} : { admitted }),
    ...options,
  })
  return {
    answered: (reply) => {
      const sent = nats.published.filter((message) => message.subject === reply).at(-1)
      return sent === undefined
        ? undefined
        : (JSON.parse(new TextDecoder().decode(sent.data)) as
            | AgentStreamReplay
            | AgentStreamHistoryPage)
    },
    control: async (session, body, reply) => {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(body), reply)
      await settle()
    },
    frames: (session) =>
      nats.published
        .filter((message) => message.subject === agentStreamFramesSubject(session))
        .map((message) => JSON.parse(new TextDecoder().decode(message.data)) as AgentStreamFrame),
    mod,
    nats,
    observed,
    runner,
    warnings,
  }
}

const replayRequest = { type: "replay", v: AGENT_STREAM_PROTOCOL } as const
const watchRequest = { type: "watch", v: AGENT_STREAM_PROTOCOL } as const

function historyRequest(before: string) {
  return { before, type: "history", v: AGENT_STREAM_PROTOCOL } as const
}

function conversationFrames(frames: readonly AgentStreamFrame[]) {
  return frames.filter(
    (frame): frame is Extract<AgentStreamFrame, { kind: "message" }> => frame.kind === "message",
  )
}

function prompt(uuid: string, text: string): ModEvent {
  return {
    door: "prompt",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  }
}

test("the session takes its control subject as it starts", () => {
  const live = running()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a replay before any viewer attached answers an empty history", async () => {
  const live = running()
  live.mod.push(prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, replayRequest, "_INBOX.first")
  expect(live.answered("_INBOX.first")).toEqual({
    frames: [],
    session_id: SESSION,
    v: AGENT_STREAM_PROTOCOL,
  })
  live.runner.stop()
})

test("a watch arms the session, and the replay after it holds the conversation", async () => {
  const live = running()
  live.mod.push(prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, watchRequest)
  await live.control(SESSION, replayRequest, "_INBOX.second")

  const replay = live.answered("_INBOX.second")
  expect(replay?.session_id).toBe(SESSION)
  const conversation = (replay?.frames ?? []).flatMap((frame) =>
    frame.kind === "message" ? [frame.message] : [],
  )
  expect(conversation).toHaveLength(1)
  expect(conversation[0]?.parts).toEqual([{ text: "what is 391?", type: "text" }])
  live.runner.stop()
})

test("an armed session publishes the model it runs and the commands it takes", async () => {
  const live = running()
  live.mod.push({ claudeVersion: "2.1.310", interactive: true, kind: "hello", sessionId: SESSION })
  await settle()
  await live.control(SESSION, watchRequest)

  const published = live.frames(SESSION)
  const settings = published.findLast((frame) => frame.kind === "settings")
  expect(settings?.kind === "settings" && settings.reported ? settings.model : undefined).toBe(
    "anthropic/claude-sonnet-5",
  )
  expect(settings?.kind === "settings" && settings.reported ? settings.models : undefined).toEqual([
    "anthropic/default",
    "anthropic/sonnet",
    "anthropic/opus",
  ])
  const commands = published.findLast((frame) => frame.kind === "commands")
  expect(commands?.kind === "commands" ? commands.commands : undefined).toEqual([
    { description: "Compact the conversation", name: "compact", source: "builtin" },
    { description: "What Envoy knows", name: "claude-envoy:envoy", source: "extension" },
  ])
  expect(live.warnings).toEqual([])
  live.runner.stop()
})

test("a control message that is neither a replay nor a watch is ignored", async () => {
  const live = running()
  await live.control(SESSION, { type: "poke", v: AGENT_STREAM_PROTOCOL }, "_INBOX.poke")
  await live.control(SESSION, null, "_INBOX.null")
  live.nats.emit(agentStreamControlSubject(SESSION), "not json at all", "_INBOX.broken")
  await settle()

  expect(live.answered("_INBOX.poke")).toBeUndefined()
  expect(live.answered("_INBOX.null")).toBeUndefined()
  expect(live.answered("_INBOX.broken")).toBeUndefined()
  // The iterator survived all three, so a replay after them is still answered.
  await live.control(SESSION, replayRequest, "_INBOX.after")
  expect(live.answered("_INBOX.after")?.session_id).toBe(SESSION)
  live.runner.stop()
})

test("a clear moves the control subject, and the new id replays nothing from before it", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "before the clear"))
  await settle()

  live.mod.moveSession(CLEARED)
  await settle()

  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])

  // The new conversation's own viewer arms it, and sees nothing of the one before.
  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.cleared")
  const replay = live.answered("_INBOX.cleared")
  expect(replay?.session_id).toBe(CLEARED)
  expect(
    (replay?.frames ?? []).filter(
      (frame) => frame.kind === "message" || frame.kind === "tool-result",
    ),
  ).toEqual([])

  // The next turn is published under the new id.
  live.mod.push(prompt("row-2", "after the clear"))
  await settle()
  const conversation = live
    .frames(CLEARED)
    .flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(conversation.map((message) => message.parts)).toEqual([
    [{ text: "after the clear", type: "text" }],
  ])
  live.runner.stop()
})

test("a native clear announces an empty chain on a fixed route without waiting for a turn", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) =>
      JSON.stringify({
        isSidechain: false,
        message: { content: [{ text: `turn ${index}`, type: "text" }], role: "user" },
        parentUuid: index === 0 ? null : `row-${index - 1}`,
        sessionId: SESSION,
        timestamp: new Date(at + index).toISOString(),
        type: "user",
        uuid: `row-${index}`,
      }),
    ).join("\n")}\n`,
  )
  let now = at + 1_000
  const route = "0c3b6f6e-0000-4000-8000-000000000003"
  const options = {
    followsSessionId: false,
    now: () => now,
    transcript: { configDir, sessionId: SESSION },
  }
  const attachedReplay = async (live: Running, reply: string) => {
    await live.control(route, watchRequest)
    await live.control(route, replayRequest, reply)
    await waitFor(async () => live.answered(reply) !== undefined, "the fixed route's replay")
    const replay = live.answered(reply)
    if (replay === undefined || !("conversation" in replay) || replay.conversation === undefined) {
      throw new Error("Expected a conversation on the fixed route")
    }
    return { ...replay, conversation: replay.conversation }
  }
  const prior = running(undefined, route, options)
  let id: string
  try {
    const replay = await attachedReplay(prior, "_INBOX.fixed-prior")
    id = replay.conversation.id
    expect(conversationFrames(replay.frames)).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
  } finally {
    prior.runner.stop()
    prior.mod.close()
  }

  now += 1_000
  const live = running(undefined, route, options)
  try {
    const resumed = await attachedReplay(live, "_INBOX.fixed-resumed")
    expect(resumed.conversation.id).toBe(id)
    if (typeof resumed.earlier !== "string") throw new Error("Expected the resumed cursor")
    const subscriptions = live.nats.subscribes
    live.mod.moveSession(CLEARED)
    const notice = live
      .frames(route)
      .find((frame) => frame.kind === "conversation" && frame.changed)
    if (notice?.kind !== "conversation") throw new Error("Expected the native clear notice")
    expect(notice.id).not.toBe(id)
    expect(live.nats.subscribes).toBe(subscriptions)
    await live.control(route, historyRequest(resumed.earlier), "_INBOX.fixed-old")
    const cleared = await attachedReplay(live, "_INBOX.fixed-cleared")
    expect(cleared.conversation).toEqual(notice)
    expect(cleared.earlier).toBeNull()
    expect(conversationFrames(cleared.frames)).toEqual([])
    expect(live.answered("_INBOX.fixed-old")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The link reports a `/clear` once, to the listeners it has then, and the live view starts only
// once the session has: a `/clear` the mod reported before then reaches the view from the server's
// own adoption of it (`ChannelSessionOptions.adopted`), and from no replay of the link's id, which
// can be older than the id the view started on.
test("an adoption of a /clear moves a live view still on the id it left, and the new id replays nothing from before it", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "before the clear"))
  await settle()

  live.runner.sessionAdopted(SESSION, CLEARED)
  await settle()
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])

  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.adopted")
  const replay = live.answered("_INBOX.adopted")
  expect(replay?.session_id).toBe(CLEARED)
  expect(
    (replay?.frames ?? []).filter(
      (frame) => frame.kind === "message" || frame.kind === "tool-result",
    ),
  ).toEqual([])
  live.runner.stop()
})

test("an adoption moves no live view the mod already moved on, and adopting the id it is on changes nothing", async () => {
  const live = running()
  // The mod reports two `/clear`s; the server adopts the first only afterwards.
  live.mod.moveSession(CLEARED)
  live.mod.moveSession("ses_cleared_again")
  await settle()
  live.runner.sessionAdopted(SESSION, CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  const subscribes = live.nats.subscribes
  live.runner.sessionAdopted(CLEARED, "ses_cleared_again")
  await settle()
  expect(live.nats.subscribes).toBe(subscribes)
  live.runner.stop()
})

test("a live view started on the id the server adopted stays on it, whatever id the link last reported", async () => {
  // The link last reported `SESSION`; the server had adopted `CLEARED` when the view started.
  const live = running(undefined, CLEARED)
  await settle()
  expect(live.mod.link.sessionId()).toBe(SESSION)
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  live.runner.stop()
})

// Under a broker token the connection is admitted as one session at a time, and the server refuses
// and closes a subscribe to a subject the session it is admitted as may not take. These run the
// channel server's own `sessionAdmission`, which `admit`s each id when its move lands.
// The live view starts once the mod's link binds, which can be after a `/clear` whose move has not
// landed: the session's id is then one the connection is not admitted as yet, and its first
// control subject waits for the admission as every later one does.
test("a live view started for an id the connection is not admitted as yet takes its control subject once it is", async () => {
  const admission = sessionAdmission("ses_before_the_clear")
  const live = running(admission.admitted)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  expect(live.nats.calls.filter((call) => call.startsWith("nats.subscribe"))).toEqual([])
  admission.admit(SESSION)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a clear takes the new id's control subject only once the connection is admitted as it", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  // The first subject goes through the gate too, which answers an id already admitted at once.
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])

  live.mod.moveSession(CLEARED)
  await settle()
  // The old id's subject went at once; the new id's waits for the move.
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([])

  admission.admit(CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.admitted")
  expect(live.answered("_INBOX.admitted")?.session_id).toBe(CLEARED)
  live.runner.stop()
})

test("a second clear before the first id is admitted takes only the latest id's subject", async () => {
  // The live view hears of both `/clear`s at once; the server adopts the second only after the
  // first one's move has landed, so the first id is admitted after the live view asked about the
  // second (the deep review of dfa2ea1f59, M1).
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  live.mod.moveSession(CLEARED)
  await settle()
  live.mod.moveSession("ses_cleared_again")
  await settle()
  // The first id's admission comes too late: the session is the second id's now.
  admission.admit(CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  admission.admit("ses_cleared_again")
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  live.runner.stop()
})

test("an admission that lands for an id the session has left takes nothing", async () => {
  // An `admitted` that settles every wait it handed out, the stale one included: the runner takes
  // only the id it is on now.
  const waits = new Map<string, PromiseWithResolvers<void>>()
  const live = running((session) => {
    const wait = Promise.withResolvers<void>()
    waits.set(session, wait)
    return wait.promise
  })
  live.mod.moveSession(CLEARED)
  await settle()
  live.mod.moveSession("ses_cleared_again")
  await settle()
  waits.get(CLEARED)?.resolve()
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  waits.get("ses_cleared_again")?.resolve()
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  live.runner.stop()
})

// A connection that closes for good while a `/clear`'s move is still to land is replaced by one
// that presents the token of the id the move was for, or of the id before it, so the connection
// the server swaps in may still not take the new id's subjects: the server refuses a subscribe it
// may not take and closes the subscription, and a live view that took it at once was refused and
// took it again every second until the move landed.
test("on a connection swapped in while a clear's move is pending, the new id's control subject waits for the admission", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  live.mod.moveSession(CLEARED)
  await settle()
  // The connection closes for good, and the server swaps in a new one.
  await live.nats.closeForGood()
  const swapped = new FakeNats()
  live.runner.useConnection(swapped)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([])

  admission.admit(CLEARED)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  // The subject is taken once, on the new connection alone.
  expect(swapped.calls.filter((call) => call.startsWith("nats.subscribe"))).toHaveLength(1)
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  live.runner.stop()
})

test("on a connection swapped in for an admitted id, the control subject is taken at once", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  await live.nats.closeForGood()
  const swapped = new FakeNats()
  live.runner.useConnection(swapped)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a stopped runner answers nothing more", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.runner.stop()
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect(live.nats.subscriptions.size).toBe(0)
})

// The mod reports every row it appends itself, because Claude Code does not re-enter a mod's
// own `session.append` hook for one (`../hooks/mod.ts`). A host that did fire that hook as well
// would send the row twice: drawn twice it is one message the viewer reads as two, and read
// twice by the session behind this stream it is one command row claimed twice
// (`../src/mod-session`). The guard sits where every event passes, so both readers are behind
// it.
test("a row that arrives twice is read once", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "what is 391?"), prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, replayRequest, "_INBOX.twice")
  const conversation = (live.answered("_INBOX.twice")?.frames ?? []).filter(
    (frame) => frame.kind === "message",
  )
  expect(conversation).toHaveLength(1)
  expect(live.observed.filter((event) => event.kind === "append")).toHaveLength(1)

  // A row of its own is still read: the guard knows one id from another.
  live.mod.push(prompt("row-2", "and 392?"))
  await settle()
  expect(live.observed.filter((event) => event.kind === "append")).toHaveLength(2)
  live.runner.stop()
})

// A control subscription can end while the connection stays up (the server refused it): the
// view takes the subject again a second later (`../src/control-subscription`), and takes nothing
// for an id it moved off, or once it stopped, while that retake waits.
test("a control subscription that ends on a live connection is taken again a second later, and not after a clear or a stop", async () => {
  const live = running()
  const subject = agentStreamControlSubject(SESSION)
  const cleared = agentStreamControlSubject(CLEARED)
  const takes = (taken: string): number =>
    live.nats.calls.filter((call) => call === `nats.subscribe ${taken}`).length
  const refusal = Object.assign(new Error("Permissions Violation for Subscription"), {
    name: "NatsError",
    code: "PERMISSIONS_VIOLATION",
  })
  await settle()
  expect(takes(subject)).toBe(1)

  // Ended on a live connection: taken again about a second later.
  const endedAt = performance.now()
  live.nats.failSubscription(subject, refusal)
  await waitFor(async () => takes(subject) === 2, "the control subject taken again")
  expect(performance.now() - endedAt).toBeGreaterThanOrEqual(900)
  expect(live.nats.liveSubscriptions(subject)).toBe(1)

  // Ended again, and a `/clear` lands while the retake waits: the old id is not taken again.
  live.nats.failSubscription(subject, refusal)
  await Bun.sleep(100)
  live.mod.moveSession(CLEARED)
  await settle()
  expect(takes(cleared)).toBe(1)
  await Bun.sleep(1_500)
  expect(takes(subject)).toBe(2)
  expect(takes(cleared)).toBe(1)

  // Ended again, and the view stops while the retake waits: nothing is taken again.
  live.nats.failSubscription(cleared, refusal)
  await Bun.sleep(100)
  live.runner.stop()
  await Bun.sleep(1_500)
  expect(takes(cleared)).toBe(1)
  expect(live.nats.liveSubscriptions(cleared)).toBe(0)
}, 15_000)

test("a restart replays a bounded native tail and new turns do not duplicate a mounted view", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const native = join(project, `${SESSION}.jsonl`)
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  const userRow = (uuid: string, parentUuid: string | null, offset: number, text: string) => ({
    isSidechain: false,
    message: { content: [{ text, type: "text" }], role: "user" },
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(at + offset).toISOString(),
    type: "user",
    uuid,
  })
  const knownHistory = AGENT_STREAM_LIMITS.historyMessages + 9
  await writeFile(
    native,
    `${Array.from({ length: knownHistory }, (_, index) =>
      JSON.stringify(
        userRow(`old-${index}`, index === 0 ? null : `old-${index - 1}`, index, `prior ${index}`),
      ),
    ).join("\n")}\n`,
  )
  let now = at + 10_000
  const options = {
    now: () => now,
    tagFor: (uuid: string) => (uuid === "live-user-1" ? "dispatch-send" : undefined),
    transcript: { configDir, sessionId: SESSION },
  }
  const storedBeforeRestart = new Map<string, Extract<AgentStreamFrame, { kind: "message" }>>()
  const apply = (frames: readonly AgentStreamFrame[]): void => {
    for (const frame of conversationFrames(frames)) {
      const prior = storedBeforeRestart.get(frame.message.id)
      if (prior === undefined || frame.seq > prior.seq) {
        storedBeforeRestart.set(frame.message.id, frame)
      }
    }
  }
  const live = running(undefined, SESSION, options)
  let oldCursor: string
  const liveIds: string[] = []
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.initial")
    await waitFor(async () => live.answered("_INBOX.initial") !== undefined, "initial replay")
    const initial = live.answered("_INBOX.initial")
    if (typeof initial?.earlier !== "string") throw new Error("Expected the initial cursor")
    oldCursor = initial.earlier
    apply(initial.frames)

    let parent = `old-${knownHistory - 1}`
    for (const i of [1, 2]) {
      const user = `live-user-${i}`
      const turnId = `live-turn-${i}`
      const body = `live-answer-${i}`
      const step = { index: 0, kind: "step", model: "claude-sonnet-5", turnId } as const
      live.mod.push(
        prompt(user, "same question"),
        { kind: "turn-start", turnId },
        { ...step, done: false, parts: [{ text: "", type: "reasoning" }] },
        {
          door: "response",
          kind: "append",
          message: {
            content: [{ thinking: "", type: "thinking" }],
            role: "assistant",
            type: "assistant",
          },
          origin: { kind: "model" },
          uuid: `${body}-thinking`,
        },
        {
          door: "response",
          kind: "append",
          message: {
            content: [{ text: "same answer", type: "text" }],
            role: "assistant",
            type: "assistant",
          },
          origin: { kind: "model" },
          uuid: `${body}-text`,
        },
        {
          ...step,
          done: true,
          parts: [
            { text: "", type: "reasoning" },
            { text: "same answer", type: "text" },
          ],
        },
        { kind: "turn-complete", stopReason: "answer", turnId },
      )
      const answer = (
        kind: string,
        parentUuid: string,
        apiBlockIndex: number,
        content: object,
      ) => ({
        apiBlockIndex,
        isSidechain: false,
        message: { content: [content], id: `msg_${i}`, model: step.model, role: "assistant" },
        parentUuid,
        requestId: `req_${i}`,
        sessionId: SESSION,
        timestamp: new Date(now + 50 + apiBlockIndex).toISOString(),
        type: "assistant",
        uuid: `${body}-${kind}`,
      })
      const rows = [
        userRow(user, parent, now - at + 49, "same question"),
        answer("thinking", user, 0, { thinking: "", type: "thinking" }),
        answer("text", `${body}-thinking`, 1, { text: "same answer", type: "text" }),
      ]
      await appendFile(native, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
      parent = `${body}-text`
      await settle()
      now += 200
      liveIds.push(`u:${user}`, `a:${turnId}:0`)
    }
    const streamed = live.frames(SESSION)
    expect(conversationFrames(streamed).some(({ message }) => message.streaming)).toBe(true)
    apply(streamed)
    expect(liveIds.every((id) => storedBeforeRestart.has(id))).toBe(true)
    await waitFor(async () => {
      const content = await readFile(index, "utf8").catch(() => "")
      return content.trim().split("\n").length === 6 && content.endsWith("\n")
    }, "the six identity annotations to reach disk")
    const annotations = await readFile(index, "utf8")
    expect(annotations).not.toContain("same question")
    expect(annotations).not.toContain("same answer")
    expect(annotations).not.toContain("req_")
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  now += 1_000
  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.restarted")
    await waitFor(
      async () => restarted.answered("_INBOX.restarted") !== undefined,
      "restarted replay",
    )
    const replay = restarted.answered("_INBOX.restarted")
    if (typeof replay?.earlier !== "string") throw new Error("Expected the restarted cursor")
    const tail = conversationFrames(replay.frames)
    expect(tail).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(new TextEncoder().encode(JSON.stringify(replay.frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes,
    )
    const restored = tail.slice(-4)
    expect(restored.map(({ message }) => message.id)).toEqual(liveIds)
    for (const frame of restored) {
      const prior = storedBeforeRestart.get(frame.message.id)
      if (prior === undefined) throw new Error(`Expected a live frame for ${frame.message.id}`)
      expect(frame.message).toEqual(prior.message)
    }
    const mountedSize = storedBeforeRestart.size
    apply(replay.frames)
    expect(storedBeforeRestart.size).toBe(mountedSize)

    const pageReply = "_INBOX.first-page"
    await restarted.control(SESSION, historyRequest(replay.earlier), pageReply)
    await waitFor(async () => restarted.answered(pageReply) !== undefined, "the earlier page")
    const page = restarted.answered(pageReply)
    if (page === undefined) throw new Error("Expected an earlier page")
    expect(page).toMatchObject({ kind: "history" })
    expect(page.earlier).toBeUndefined()
    const all = [...conversationFrames(page.frames), ...tail].map(({ message }) => message.id)
    expect(all).toEqual([
      ...Array.from({ length: knownHistory }, (_, index) => `u:old-${index}`),
      ...liveIds,
    ])

    restarted.mod.push(prompt("post-restart", "same question"), {
      done: true,
      index: 0,
      kind: "step",
      model: "claude-sonnet-5",
      parts: [{ text: "same answer", type: "text" }],
      turnId: "post-restart",
    })
    await settle()
    apply(restarted.frames(SESSION))
    expect(storedBeforeRestart.size).toBe(mountedSize + 2)
    expect(storedBeforeRestart.get("u:post-restart")?.message.parts).toEqual([
      { text: "same question", type: "text" },
    ])
    expect(storedBeforeRestart.get("a:post-restart:0")?.message.parts).toEqual([
      { text: "same answer", type: "text" },
    ])
    await waitFor(
      async () => (await readFile(index, "utf8")).includes('"uuid":"post-restart"'),
      "the new prompt's identity annotation to reach disk",
    )

    await restarted.control(SESSION, historyRequest(oldCursor), "_INBOX.old-process")
    await restarted.control(SESSION, historyRequest(`${replay.earlier}x`), "_INBOX.corrupt")
    await restarted.control(SESSION, historyRequest(replay.earlier), "_INBOX.after-invalid")
    await waitFor(
      async () => restarted.answered("_INBOX.after-invalid") !== undefined,
      "the valid page after the old and corrupt cursor requests",
    )
    expect(restarted.answered("_INBOX.old-process")).toBeUndefined()
    expect(restarted.answered("_INBOX.corrupt")).toBeUndefined()
    restarted.runner.sessionAdopted(SESSION, CLEARED)
    await restarted.control(CLEARED, watchRequest)
    await restarted.control(CLEARED, historyRequest(replay.earlier), "_INBOX.old-session")
    await restarted.control(CLEARED, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.new-probe")
    await waitFor(
      async () => restarted.answered("_INBOX.new-probe") !== undefined,
      "the new session's probe after the old cursor request",
    )
    expect(restarted.answered("_INBOX.old-session")).toBeUndefined()
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

test("a failed native restore replays the live ring and a later watch retries it", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  // ENOTDIR is a failed read, not the ENOENT of a fresh session.
  await writeFile(projects, "")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  const live = running(undefined, SESSION, {
    now: () => at + 1_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    live.mod.push(prompt("current", "a prompt during the outage"))
    await settle()
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.failed-restore")
    await waitFor(
      async () => live.answered("_INBOX.failed-restore") !== undefined,
      "the ring replay after a failed native restore",
    )
    expect(live.warnings.some((warning) => warning.includes("session's transcript"))).toBe(true)
    const fallback = live.answered("_INBOX.failed-restore")
    expect(fallback?.earlier).toBeUndefined()
    expect(conversationFrames(fallback?.frames ?? []).map(({ message }) => message.id)).toEqual([
      "u:current",
    ])
    await live.control(SESSION, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.working")
    await waitFor(
      async () => live.answered("_INBOX.working") !== undefined,
      "the probe behind the failed replay",
    )
    expect(live.answered("_INBOX.failed-restore")).toEqual(fallback)

    await rename(projects, join(configDir, "blocked-projects"))
    await mkdir(project, { recursive: true })
    const row = {
      message: { content: [{ text: "a prompt before this process", type: "text" }], role: "user" },
      parentUuid: null,
      sessionId: SESSION,
      timestamp: new Date(at).toISOString(),
      type: "user",
      uuid: "prior",
    }
    await writeFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(row)}\n`)
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.recovered")
    await waitFor(
      async () => live.answered("_INBOX.recovered") !== undefined,
      "the replay after the transcript can be read",
    )
    expect(
      conversationFrames(live.answered("_INBOX.recovered")?.frames ?? []).map(
        ({ message }) => message.id,
      ),
    ).toEqual(["u:prior", "u:current"])
    expect(live.answered("_INBOX.failed-restore")).toEqual(fallback)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a replay waiting on an old native restore cannot answer after a clear on a fixed route", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const previousPath = join(project, `${SESSION}.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  await writeFile(previousPath, "")
  const row = {
    message: { content: [{ text: "the new native session", type: "text" }], role: "user" },
    parentUuid: null,
    sessionId: CLEARED,
    timestamp: new Date(at).toISOString(),
    type: "user",
    uuid: "new",
  }
  await writeFile(join(project, `${CLEARED}.jsonl`), `${JSON.stringify(row)}\n`)

  const openingOld = Promise.withResolvers<void>()
  const releaseOld = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === previousPath) {
      openingOld.resolve()
      await releaseOld.promise
      throw new Error("the old transcript could not be opened")
    }
    return realOpen(...args)
  })
  const route = "fixed-envoy-route"
  const live = running(undefined, route, {
    followsSessionId: false,
    now: () => at + 1_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(route, watchRequest)
    await openingOld.promise
    await live.control(route, replayRequest, "_INBOX.stale")
    live.mod.moveSession(CLEARED)
    await live.control(route, replayRequest, "_INBOX.new")
    await waitFor(async () => live.answered("_INBOX.new") !== undefined, "the new native replay")
    expect(
      conversationFrames(live.answered("_INBOX.new")?.frames ?? []).map(
        ({ message }) => message.id,
      ),
    ).toEqual(["u:new"])

    releaseOld.resolve()
    await waitFor(
      async () => live.warnings.some((warning) => warning.includes("the old transcript")),
      "the old native read to finish",
    )
    await settle()
    expect(live.answered("_INBOX.stale")).toBeUndefined()
  } finally {
    releaseOld.resolve()
    opens.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

test("a fresh Claude session with no transcript answers a watch, probe and replay", async () => {
  const live = running(undefined, SESSION, {
    transcript: { configDir: temp(), sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.probe")
    expect(live.answered("_INBOX.probe")).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: AGENT_STREAM_PROTOCOL,
    })
    await live.control(SESSION, replayRequest, "_INBOX.empty")
    await waitFor(async () => live.answered("_INBOX.empty") !== undefined, "the fresh replay")
    expect(conversationFrames(live.answered("_INBOX.empty")?.frames ?? [])).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test.each(["clear", "handoff"])(
  "a pending page does not hold watch/replay or publish after %s",
  async (move) => {
    const original = new FakeNats()
    const next = new FakeNats()
    const reading = Promise.withResolvers<void>()
    const result = Promise.withResolvers<string>()
    let session = SESSION
    let watched = 0
    const control = controlSubscription({
      answer: (request) => {
        if (request.type === "watch") {
          watched += 1
          return undefined
        }
        return "replay"
      },
      connection: original,
      history: () => {
        reading.resolve()
        return result.promise
      },
      session: () => session,
      warn: (warning) => {
        throw new Error(warning)
      },
    })
    control.start()
    try {
      const subject = agentStreamControlSubject(SESSION)
      original.emit(subject, JSON.stringify(historyRequest("a-cursor")), "_INBOX.old")
      await reading.promise
      original.emit(subject, JSON.stringify(watchRequest))
      original.emit(subject, JSON.stringify(replayRequest), "_INBOX.quick")
      await settle()
      expect(watched).toBe(1)
      expect(original.published.map(({ subject }) => subject)).toEqual(["_INBOX.quick"])

      if (move === "clear") {
        session = CLEARED
        control.moved()
      } else {
        control.useConnection(next)
      }
      result.resolve("stale")
      await settle()
      expect(original.published.map(({ subject }) => subject)).toEqual(["_INBOX.quick"])
      expect(next.published).toEqual([])
    } finally {
      control.stop()
    }
  },
)
