import { expect, onTestFinished, test } from "bun:test"
import { rm } from "node:fs/promises"
import { settled, until } from "@legion/test-fixtures/wait"
import type { EngineInterface, HttpInit, On } from "claude-code"
import type { register } from "../hooks/mod"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_ROUTE_EVENTS,
  type ModContentBlock,
  type ModEvent,
} from "../hooks/mod-protocol"
import { startModLink } from "../src/mod-link"
import { modSocketScratch } from "./mod-socket-scratch"

const SESSION_ID = "mod-post-limit"

const CLAUDE_CODE_BODY_CHARS = 4_194_304

const OWN_MOD = "../hooks/mod.ts?mod-post-limit"
let mods = 0

type Hook = ($: EngineInterface, e: unknown, next: (e: unknown) => Promise<unknown>) => unknown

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
  let hold: HeldPost | undefined
  let posts = 0
  const fetchOverSocket = async (url: string, init: HttpInit = {}) => {
    const route = new URL(url).pathname
    if (route === MOD_ROUTE_EVENTS) posts += 1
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
    clock: {
      sleep: () => {
        const { promise, resolve } = Promise.withResolvers<void>()
        setImmediate(resolve)
        return promise
      },
    },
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
  const toolResult = (uuid: string, content: readonly ModContentBlock[]) =>
    run("session.append", {
      door: "tool-result",
      uuid,
      origin: { kind: "tool", tool: "Read" },
      message: {
        type: "user",
        role: "user",
        content: [{ type: "tool_result", tool_use_id: `call-${uuid}`, content }],
      },
    })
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
    return events.filter((event) => event.kind !== "hello" && event.kind !== "model")
  }
  return { refused, toolResult, turnOf }
}

function shown(event: ModEvent): string {
  if (event.kind === "append") return `append ${event.uuid}`
  if (event.kind === "turn-start" || event.kind === "turn-complete") {
    return `${event.kind} ${event.turnId}`
  }
  return event.kind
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
