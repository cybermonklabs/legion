/**
 * The live view's control subject on a Claude Code session (`startAgentStream`,
 * `../src/agent-stream-runner`): what a viewer's `replay` is answered with, what a `watch` arms,
 * what a message that is neither does, and where both subjects go after a `/clear`.
 *
 * The mod is a fake here: the events it sends and the answers its `$` calls give are the two
 * things this exercises, and the real one is driven over a socket by `./mod-link.test.ts`.
 */
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import { type AgentStreamRunner, startAgentStream } from "../src/agent-stream-runner"
import { sessionAdmission } from "../src/channel-connection"
import type { ModLink } from "../src/mod-link"
import { FakeNats, waitFor } from "./channel-session-harness"

const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const CLEARED = "0c3b6f6e-0000-4000-8000-000000000002"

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
  /** The replay answered on `reply`, or undefined when nothing was. */
  readonly answered: (reply: string) => AgentStreamReplay | undefined
  readonly frames: (session: string) => AgentStreamFrame[]
}

function running(admitted?: (session: string) => Promise<void>, sessionId = SESSION): Running {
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
  })
  return {
    answered: (reply) => {
      const sent = nats.published.filter((message) => message.subject === reply).at(-1)
      return sent === undefined
        ? undefined
        : (JSON.parse(new TextDecoder().decode(sent.data)) as AgentStreamReplay)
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

test("an old Claude session ignores interrupt and still answers the next replay", async () => {
  const live = running()
  try {
    live.mod.push(prompt("row-1", "keep this conversation"))
    await settle()
    await live.control(SESSION, watchRequest)
    await live.control(
      SESSION,
      { type: "interrupt", turnId: "running-turn", v: AGENT_STREAM_PROTOCOL },
      "_INBOX.interrupt",
    )
    await live.control(SESSION, replayRequest, "_INBOX.after-interrupt")

    expect(live.answered("_INBOX.interrupt")).toBeUndefined()
    const replay = live.answered("_INBOX.after-interrupt")
    expect(replay?.session_id).toBe(SESSION)
    expect(replay?.frames).toContainEqual(
      expect.objectContaining({
        kind: "message",
        message: expect.objectContaining({
          parts: [{ text: "keep this conversation", type: "text" }],
        }),
      }),
    )
  } finally {
    live.runner.stop()
  }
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
