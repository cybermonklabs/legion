import { expect, onTestFinished, test } from "bun:test"
import { rm } from "node:fs/promises"
import { settled, until } from "@legion/test-fixtures/wait"
import type { EngineInterface, HttpInit, On, TurnStepChunk } from "claude-code"
import type { register } from "../hooks/mod"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_POLL_ANSWER_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  type ModContentBlock,
  type ModEvent,
} from "../hooks/mod-protocol"
import { startModLink } from "../src/mod-link"
import { modSocketScratch } from "./mod-socket-scratch"
import {
  heldClock,
  holdsAnswer,
  losesOnePost,
  startClock,
  startMod as startSession,
  untilItComes,
} from "./started-mod"

const SESSION_ID = "mod-post-limit"

const CLAUDE_CODE_BODY_CHARS = 4_194_304

const OWN_MOD = "../hooks/mod.ts?mod-post-limit"
let mods = 0

type Hook = ($: EngineInterface, e: unknown, next: (e: unknown) => Promise<unknown>) => unknown

type StepHook = (
  $: EngineInterface,
  e: unknown,
  next: () => AsyncIterable<TurnStepChunk> & { readonly result: Promise<unknown> },
) => AsyncIterable<TurnStepChunk>

interface HeldPost {
  readonly reached: PromiseWithResolvers<void>
  readonly release: PromiseWithResolvers<void>
}

function picture(chars: number): ModContentBlock {
  return {
    type: "image",
    source: { type: "base64", media_type: "image/png", data: "A".repeat(chars) },
  }
}

async function startMod() {
  const directory = await modSocketScratch("mod-post-limit-")
  const server = await startModLink({ sessionId: SESSION_ID, env: { XDG_RUNTIME_DIR: directory } })
  onTestFinished(async () => {
    await server.close()
    await rm(directory, { recursive: true, force: true })
  })
  const events: ModEvent[] = []
  void (async () => {
    for await (const event of server.events) events.push(event)
  })()
  const refused: number[] = []
  const posted: number[] = []
  let hold: HeldPost | undefined
  let posts = 0
  const fetchOverSocket = async (url: string, init: HttpInit = {}) => {
    const route = new URL(url).pathname
    if (route === MOD_ROUTE_EVENTS) {
      posts += 1
      posted.push(init.body?.length ?? 0)
    }
    if (init.body !== undefined && init.body.length > CLAUDE_CODE_BODY_CHARS) {
      refused.push(init.body.length)
      throw new Error(
        `$.http.fetch: ${url} refused: a request body of ${init.body.length} characters is over the ${CLAUDE_CODE_BODY_CHARS}-character limit`,
      )
    }
    const held = hold
    if (held !== undefined && route === MOD_ROUTE_EVENTS) {
      hold = undefined
      held.reached.resolve()
      await held.release.promise
    }
    const response = await fetch(url, {
      unix: init.socketPath,
      method: init.method,
      headers: init.headers,
      body: init.body,
    } as RequestInit)
    return { status: response.status, ok: response.ok, headers: {}, text: await response.text() }
  }
  const hooks = new Map<string, unknown>()
  const unused = (): Promise<never> => Promise.reject(new Error("no call of this test"))
  const engine: EngineInterface = {
    session: {
      id: async () => SESSION_ID,
      version: async () => ({ version: MOD_MIN_CLAUDE_VERSION }),
      model: async () => "claude-opus-5-5",
      append: unused,
      messages: unused,
    },
    turn: { abort: unused },
    prompt: { read: unused, fill: unused, submit: unused },
    command: { list: unused, run: unused },
    config: { list: unused, set: unused },
    model: { fork: unused },
    http: { fetch: fetchOverSocket },
    env: { get: async (name) => (name === "XDG_RUNTIME_DIR" ? directory : undefined) },
    clock: startClock(),
    store: { get: unused, set: unused, delete: unused, keys: unused },
  }
  const collect: On = (pattern: string, ...rest: unknown[]) => {
    hooks.set(pattern, rest.at(-1))
    return { catch: () => undefined }
  }
  const mod: { readonly register: typeof register } = await import(`${OWN_MOD}-${++mods}`)
  mod.register(collect)
  const run = async (pattern: string, e: unknown) =>
    await (hooks.get(pattern) as Hook)(engine, e, async (passed) => passed)
  await run("session.start", { cwd: directory, isInteractive: true })
  await until("the mod's first events", () =>
    ["hello", "model"].every((kind) => events.some((event) => event.kind === kind)),
  )
  const toolResult = (uuid: string, content: readonly ModContentBlock[], tool = "Read") =>
    run("session.append", {
      door: "tool-result",
      uuid,
      origin: { kind: "tool", tool },
      message: {
        type: "user",
        role: "user",
        content: [{ type: "tool_result", tool_use_id: `call-${uuid}`, content }],
      },
    })
  const step = async (turnId: string, chunks: readonly TurnStepChunk[]) => {
    const hook = hooks.get("turn.step") as StepHook
    const next = () =>
      Object.assign(
        (async function* () {
          yield* chunks
        })(),
        { result: Promise.resolve({ stopReason: "end_turn" }) },
      )
    for await (const _chunk of hook(engine, { turnId, index: 0, model: "claude-opus-5-5" }, next)) {
    }
  }
  const turnOf = async (turnId: string, inside: () => Promise<void>): Promise<ModEvent[]> => {
    const held = { reached: Promise.withResolvers<void>(), release: Promise.withResolvers<void>() }
    hold = held
    await run("turn.start", { text: "look", turnId })
    await settled("the post of the turn's start", held.reached.promise)
    const heldAt = posts
    await inside()
    await run("turn.complete", {
      answer: "",
      durationMs: 1,
      isAborted: false,
      reason: "answer",
      turnId,
    })
    held.release.resolve()
    await until("the post after the turn's start", () => posts > heldAt)
    await run("turn.start", { text: "next", turnId: "after" })
    await until("the start of the next turn", () =>
      events.some((event) => event.kind === "turn-start" && event.turnId === "after"),
    )
    return events.filter(({ kind }) => !["session-id", "hello", "model"].includes(kind))
  }
  return { posted, refused, step, toolResult, turnOf }
}

function shown(event: ModEvent): string {
  if (event.kind === "append") return `append ${event.uuid}`
  if (event.kind === "turn-start" || event.kind === "turn-complete") {
    return `${event.kind} ${event.turnId}`
  }
  return event.kind
}

function resultText(event: ModEvent | undefined, at = 0): unknown {
  if (event?.kind !== "append") return undefined
  const [result] = event.message.content
  const inner = result?.["content"] as readonly ModContentBlock[] | undefined
  return inner?.[at]?.["text"]
}

async function textRow(uuid: string, chars: number) {
  const { posted, refused, toolResult, turnOf } = await startMod()
  const arrived = await turnOf("text", async () => {
    await toolResult(uuid, [{ type: "text", text: "a".repeat(chars) }])
  })
  expect(arrived.map(shown)).toEqual([
    "turn-start text",
    `append ${uuid}`,
    "turn-complete text",
    "turn-start after",
  ])
  expect(refused).toEqual([])
  return { posted, row: arrived[1] }
}

async function largestText(uuid: string): Promise<number> {
  const { row } = await textRow(uuid, 1)
  return CLAUDE_CODE_BODY_CHARS - JSON.stringify({ events: [row] }).length + 1
}

function pictureSource(event: ModEvent | undefined, at = 1): unknown {
  if (event?.kind !== "append") return undefined
  const [result] = event.message.content
  const inner = result?.["content"] as readonly ModContentBlock[] | undefined
  return inner?.[at]?.["source"]
}

test("a row with a picture too large to post arrives without its bytes, and the turn after it still ends", async () => {
  const { refused, toolResult, turnOf } = await startMod()

  const arrived = await turnOf("pictures", async () => {
    await toolResult("screenshot", [{ type: "text", text: "the screen" }, picture(4_500_000)])
  })

  expect(arrived.map(shown)).toEqual([
    "turn-start pictures",
    "append screenshot",
    "turn-complete pictures",
    "turn-start after",
  ])
  expect(pictureSource(arrived[1])).toEqual({
    type: "base64",
    media_type: "image/png",
    bytes: 3_375_000,
  })
  expect(refused).toEqual([])
})

test("the size of a picture too large to post leaves out the line breaks of its base64", async () => {
  const { toolResult, turnOf } = await startMod()
  const data = Buffer.alloc(3_720_000, 1).toString("base64").replace(/.{76}/g, "$&\n")

  const arrived = await turnOf("wrapped", async () => {
    await toolResult("wrapped", [
      { type: "image", source: { type: "base64", media_type: "image/png", data } },
    ])
  })

  expect(pictureSource(arrived[1], 0)).toMatchObject({ bytes: 3_720_000 })
})

test("rows that Claude Code posts one at a time but not together arrive whole, in order", async () => {
  const { refused, toolResult, turnOf } = await startMod()

  const arrived = await turnOf("pictures", async () => {
    await toolResult("first", [picture(3_000_000)])
    await toolResult("second", [picture(3_000_000)])
  })

  expect(arrived.map(shown)).toEqual([
    "turn-start pictures",
    "append first",
    "append second",
    "turn-complete pictures",
    "turn-start after",
  ])
  for (const event of arrived.slice(1, 3)) {
    expect(pictureSource(event, 0)).toMatchObject({ data: expect.stringMatching(/^A{3000000}$/) })
  }
  expect(refused).toEqual([])
})

test("a row of text whose post is exactly at the limit arrives whole", async () => {
  const chars = await largestText("edge")

  const { posted, row } = await textRow("edge", chars)

  expect(posted).toContain(CLAUDE_CODE_BODY_CHARS)
  expect(String(resultText(row)).length).toBe(chars)
})

test("a row of text whose post is one character over the limit arrives shortened and says so", async () => {
  const chars = (await largestText("edge")) + 1

  const { row } = await textRow("edge", chars)

  const text = String(resultText(row))
  expect(text.length).toBeLessThan(70_000)
  expect(text).toStartWith("a".repeat(65_536))
  expect(text).toContain(`[${chars - 65_536 - 1_024} characters left out]`)
})

test("a shortened hook post preserves whole characters at both cuts", async () => {
  const { refused, toolResult, turnOf } = await startMod()
  const pair = String.fromCodePoint(0x1f600)
  const left = "a".repeat(65_535)
  const right = "z".repeat(1_023)
  const middle = pair + "b".repeat(CLAUDE_CODE_BODY_CHARS) + pair
  const arrived = await turnOf("text", async () => {
    await toolResult("split", [{ type: "text", text: left + middle + right }])
  })
  const text = String(resultText(arrived[1]))
  expect(refused).toEqual([])
  expect(text).toStartWith(`${left}\n`)
  expect(text).toEndWith(`\n${right}`)
  expect(text.split("\n")[1]).toBe(`[${middle.length} characters left out]`)
})

test("a row that shortening does not bring under the limit arrives as one text that names its size", async () => {
  const { refused, toolResult, turnOf } = await startMod()

  const arrived = await turnOf("text", async () => {
    await toolResult(
      "many",
      Array.from({ length: 5_000 }, () => ({ type: "text", text: "a".repeat(1_000) })),
      "t".repeat(CLAUDE_CODE_BODY_CHARS),
    )
  })

  expect(arrived.map(shown)).toEqual([
    "turn-start text",
    "append many",
    "turn-complete text",
    "turn-start after",
  ])
  expect(arrived[1]).toMatchObject({
    message: {
      content: [{ type: "text", text: expect.stringMatching(/^\[9\d{6} characters left out\]$/) }],
    },
  })
  expect(refused).toEqual([])
})

function lastStep(events: readonly ModEvent[]) {
  return events.filter((event) => event.kind === "step").at(-1)
}

test("the last snapshot of a step whose text is over the limit arrives shortened and says so", async () => {
  const { refused, step, turnOf } = await startMod()
  const chunks = Array.from(
    { length: 256 },
    (): TurnStepChunk => ({ kind: "text", index: 0, text: "a".repeat(16_384) }),
  )

  const arrived = await turnOf("long", () => step("long", chunks))

  expect(arrived.map(shown).slice(-2)).toEqual(["turn-complete long", "turn-start after"])
  expect(lastStep(arrived)).toMatchObject({
    done: true,
    stopReason: "end_turn",
    parts: [
      {
        type: "text",
        text: `${"a".repeat(65_536)}\n[${256 * 16_384 - 65_536 - 1_024} characters left out]\n${"a".repeat(1_024)}`,
      },
    ],
  })
  expect(refused).toEqual([])
})

test("the last snapshot of a step of too many long parts arrives as one text that names its size", async () => {
  const { refused, step, turnOf } = await startMod()
  const chunks = Array.from(
    { length: 100 },
    (_, index): TurnStepChunk => ({ kind: "text", index, text: "a".repeat(60_000) }),
  )

  const arrived = await turnOf("many", () => step("many", chunks))

  expect(lastStep(arrived)).toMatchObject({
    done: true,
    parts: [{ type: "text", text: expect.stringMatching(/^\[6\d{6} characters left out\]$/) }],
  })
  expect(refused).toEqual([])
})

async function timedSession(rig: { readonly holdsLooks?: boolean } = {}) {
  const { clock, passes } = heldClock({ ...rig, limitsAnswers: true })
  const session = await startSession({ clock })
  const { directory, events, run } = session
  const starts = async () => {
    await run("session.start", { cwd: directory, isInteractive: true })
    await until("the mod's first events", () => events.some(({ kind }) => kind === "model"))
  }
  const turns = () => events.flatMap((e) => (e.kind === "turn-start" ? [e.turnId] : []))
  return { ...session, passes, starts, turns }
}

test.each([
  { what: "took", reaches: true },
  { what: "never got", reaches: false },
])("events that the server $what and does not answer go again and arrive once", async (row) => {
  const { engine, passes, run, starts, turns } = await timedSession()
  await starts()

  const { isHeld } = holdsAnswer(engine, MOD_ROUTE_EVENTS, row)
  await run("turn.start", { text: "go", turnId: "unanswered" })
  await until("the post without an answer", isHeld)
  await run("turn.start", { text: "go", turnId: "next" })

  await untilItComes(passes, () => turns().includes("next"))
  expect(turns()).toEqual(["unanswered", "next"])
})

test("events without an answer arrive once, before the next ones, when the mod loses its server meanwhile", async () => {
  const { engine, passes, run, server, starts, turns } = await timedSession()
  await starts()
  const { isHeld } = holdsAnswer(engine, MOD_ROUTE_EVENTS, { reaches: false })
  await run("turn.start", { text: "go", turnId: "unanswered" })
  await until("the post without an answer", isHeld)
  await run("turn.start", { text: "go", turnId: "next" })

  const isLost = losesOnePost(engine, MOD_ROUTE_REQUESTS)
  const model = server.request("session.model", undefined)
  await until("a lost poll", isLost)

  await untilItComes(passes, () => turns().length === 2)
  expect(turns()).toEqual(["unanswered", "next"])
  expect(await settled("the answer to the request", model)).toBe(await engine.session.model())
})

test("the mod polls again after a poll that the server does not answer", async () => {
  const { engine, passes, server, starts } = await timedSession()
  const { isHeld } = holdsAnswer(engine, MOD_ROUTE_REQUESTS, { reaches: false })
  await starts()
  await until("the poll without an answer", isHeld)
  let model: string | undefined
  void server.request("session.model", undefined).then((found) => {
    model = found
  })

  await untilItComes(passes, () => model !== undefined)
})

test("a request that comes with a late answer to a poll still runs", async () => {
  const { engine, passes, server, starts } = await timedSession()
  const { goesOn, isHeld } = holdsAnswer(engine, MOD_ROUTE_REQUESTS)
  await starts()
  await until("the poll whose answer is held", isHeld)
  const taken = Promise.withResolvers<void>()
  const model = server.request("session.model", undefined, { taken: () => taken.resolve() })
  await settled("the request in the poll's answer", taken.promise)

  const repeat = holdsAnswer(engine, MOD_ROUTE_REQUESTS, { reaches: false })
  passes(MOD_POLL_ANSWER_MS)
  await until("the repeat of the poll", repeat.isHeld)
  goesOn()

  expect(await settled("the answer to the late request", model)).toBe(await engine.session.model())
})

test("a command whose poll loses its answer comes again before the server gives the mod up, and runs once", async () => {
  const { engine, passes, server, starts } = await timedSession({ holdsLooks: true })
  const ran: string[] = []
  engine.command.run = async ({ command }) => {
    ran.push(command)
    return { text: "done" }
  }
  const { goesOn, isHeld } = holdsAnswer(engine, MOD_ROUTE_REQUESTS)
  await starts()
  await until("the poll whose answer is held", isHeld)
  const answers: unknown[] = []
  const command = server.request("command.run", { command: "cost", args: "" })
  void command.then((answer) => answers.push(answer))

  await untilItComes(passes, () => answers.length > 0)
  goesOn()
  await settled("a later request", server.request("session.model", undefined))

  expect(answers).toEqual([{ text: "done" }])
  expect(ran).toEqual(["cost"])
})

test.each(["command.run", "model.fork"] as const)(
  "a %s runs only in the session that it was sent to",
  async (call) => {
    const { engine, server, starts } = await timedSession()
    const ran: unknown[] = []
    engine.command.run = async ({ command }) => {
      ran.push(command)
      return { text: "done" }
    }
    engine.model.fork = async ({ prompt }) => {
      ran.push(prompt)
      return { isAnswered: true, text: "done" }
    }
    await starts()
    const sessionId = await engine.session.id()
    const sends = (words: string) =>
      call === "command.run"
        ? server.request(call, { command: words }, { sessionId })
        : server.request(call, { prompt: words }, { sessionId })

    expect(await sends("here")).toMatchObject({ text: "done" })
    engine.session.id = async () => "the session that a person resumed"
    await expect(sends("there")).rejects.toThrow(/^Claude Code went on to another session/)
    expect(ran).toEqual(["here"])
  },
)

test.each([
  ["config.set", { key: "model", value: "opus" }],
  ["set-effort", { effort: "high" }],
  ["composer.prepare", { token: "t", deadline: 0, recovery: { kind: "prompt" } }],
  ["composer.run", { token: "t" }],
] as const)("a %s for a session that Claude Code has left is refused", async (call, args) => {
  const { engine, server, starts } = await timedSession()
  await starts()
  const sessionId = await engine.session.id()
  engine.session.id = async () => "the session that a person resumed"
  await expect(server.request(call, args as never, { sessionId })).rejects.toThrow(
    "went on to another session",
  )
})

test("a command for a session that has ended does not run while Claude Code still names that session", async () => {
  const { engine, passes, run, server, starts } = await timedSession()
  const ran: string[] = []
  engine.command.run = async ({ command }) => {
    ran.push(command)
    return { text: "done" }
  }
  await starts()
  const sessionId = await engine.session.id()
  await run("session.end", { reason: "clear" })
  const ends: unknown[] = []
  const command = { command: "cost" }
  const takes = (end: unknown): number => ends.push(end)
  void server.request("command.run", command, { sessionId }).then(takes, takes)
  await settled("a later request", server.request("session.model", undefined))

  engine.session.id = async () => "the session after a /clear"
  await untilItComes(passes, () => ends.length > 0)
  expect(ends).toEqual([
    expect.objectContaining({ message: expect.stringContaining("went on to another session") }),
  ])
  expect(ran).toEqual([])
})

test("a command that waits for Claude Code to name its session does not run where that session has ended by then", async () => {
  const { engine, passes, run, server, starts } = await timedSession()
  const ran: string[] = []
  engine.command.run = async ({ command }) => {
    ran.push(command)
    return { text: "done" }
  }
  await starts()
  await run("session.end", { reason: "clear" })
  const sessionId = "the-session-after-a-clear"
  const ends: unknown[] = []
  const takes = (end: unknown): number => ends.push(end)
  void server.request("command.run", { command: "cost" }, { sessionId }).then(takes, takes)
  await settled("a later request", server.request("session.model", undefined))

  engine.session.id = async () => sessionId
  await run("session.end", { reason: "clear", sessionId })
  await settled("the next request", server.request("session.model", undefined))
  engine.session.id = async () => "the session after that one"
  await untilItComes(passes, () => ends.length > 0)
  expect(ends).toEqual([
    expect.objectContaining({ message: expect.stringContaining("went on to another session") }),
  ])
  expect(ran).toEqual([])
})

test("a command for the session after a /clear waits until Claude Code names that session, and runs there", async () => {
  const { engine, passes, run, server, starts } = await timedSession()
  const ran: string[] = []
  engine.command.run = async ({ command }) => {
    ran.push(`${command} in ${await engine.session.id()}`)
    return { text: "done" }
  }
  await starts()
  const next = "the-session-after-a-clear"
  await run("session.end", { reason: "clear" })
  const ends: unknown[] = []
  const takes = (end: unknown): number => ends.push(end)
  void server.request("command.run", { command: "cost" }, { sessionId: next }).then(takes, takes)
  await settled("a later request", server.request("session.model", undefined))

  engine.session.id = async () => next
  await untilItComes(passes, () => ends.length > 0)
  expect(ends).toEqual([expect.objectContaining({ text: "done" })])
  expect(ran).toEqual([`cost in ${next}`])
})
