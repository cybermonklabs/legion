import { expect, onTestFinished, test } from "bun:test"
import { rm } from "node:fs/promises"
import { settled, until } from "@legion/test-fixtures/wait"
import type {
  EngineInterface,
  HttpInit,
  On,
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendHook,
  SessionAppendInput,
  SessionAppendResult,
} from "claude-code"
import type { register } from "../hooks/mod"
import {
  MOD_PLUGIN_NAME,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModEvent,
} from "../hooks/mod-protocol"
import { startModLink } from "../src/mod-link"
import { modSocketScratch } from "./mod-socket-scratch"

const SESSION_ID = "mod-switch"
const WORDS = "Not that file."

const OWN_MOD = "../hooks/mod.ts?mod-switch"
let mods = 0

type Hook = ($: EngineInterface, e: unknown, next: (e: unknown) => Promise<unknown>) => unknown

async function fetchOverSocket(url: string, init: HttpInit = {}) {
  const response = await fetch(url, {
    unix: init.socketPath,
    method: init.method,
    headers: init.headers,
    body: init.body,
  } as RequestInit)
  return { status: response.status, ok: response.ok, headers: {}, text: await response.text() }
}

interface ModRig {
  readonly sessionId?: () => string
  readonly version?: string
  readonly append?: (
    args: SessionAppendArgs,
    hooks: ReadonlyMap<string, unknown>,
  ) => Promise<SessionAppendResult>
}

async function startMod({
  sessionId = () => SESSION_ID,
  version = MOD_TURN_PROMPT_CLAUDE_VERSION,
  append = () => Promise.reject(new Error("no call of this test")),
}: ModRig = {}) {
  const directory = await modSocketScratch("mod-switch-")
  const server = await startModLink({ sessionId: SESSION_ID, env: { XDG_RUNTIME_DIR: directory } })
  onTestFinished(async () => {
    await server.close()
    await rm(directory, { recursive: true, force: true })
  })
  const events: ModEvent[] = []
  void (async () => {
    for await (const event of server.events) events.push(event)
  })()
  const submits: PromptSubmitArgs[] = []
  const aborted: string[] = []
  const store = new Map<string, unknown>()
  const hooks = new Map<string, unknown>()
  const unused = (): Promise<never> => Promise.reject(new Error("no call of this test"))
  const engine: EngineInterface = {
    session: {
      id: async () => sessionId(),
      version: async () => ({ version }),
      model: async () => "claude-opus-5-5",
      append: async (args) => await append(args, hooks),
      messages: unused,
    },
    turn: { abort: async ({ turnId }) => void aborted.push(turnId) },
    prompt: {
      read: unused,
      fill: unused,
      submit: (args) => {
        submits.push(args)
        return Promise.withResolvers<PromptSubmitResult>().promise
      },
    },
    command: { list: unused, run: unused },
    config: { list: unused, set: unused },
    model: { fork: unused },
    http: { fetch: fetchOverSocket },
    env: { get: async (name) => (name === "XDG_RUNTIME_DIR" ? directory : undefined) },
    clock: { sleep: () => new Promise((resolve) => setImmediate(resolve)) },
    store: {
      get: async (key) => store.get(key),
      set: async (key, value) => void store.set(key, value),
      delete: async (key) => void store.delete(key),
      keys: async () => [...store.keys()],
    },
  }
  const collect: On = (pattern: string, ...rest: unknown[]) => {
    hooks.set(pattern, rest.at(-1))
    return { catch: () => undefined }
  }
  const mod: { readonly register: typeof register } = await import(`${OWN_MOD}-${++mods}`)
  mod.register(collect)
  const run = async (pattern: string, e: unknown) =>
    await (hooks.get(pattern) as Hook)(engine, e, async (passed) => passed)
  return { aborted, directory, engine, events, hooks, run, server, submits }
}

test("a message that waits when the session is switched never shows its words in the next session, and ends only the turn it starts itself", async () => {
  const { aborted, directory, engine, hooks, run, server, submits } = await startMod()
  const waits = async () => {
    const answer = await settled(
      "the mod's answer to a message during a turn",
      server.request("session.message", {
        content: [{ type: "text", text: WORDS }],
        message: { kind: "person", messageId: crypto.randomUUID(), text: WORDS },
      }),
    )
    expect(answer).toEqual({ as: "prompt", waits: true })
    expect(submits.at(-1)).toMatchObject({ text: WORDS, wait: false })
  }
  const shown = async (door: SessionAppendInput["door"], deny?: string): Promise<string> => {
    const entered: SessionAppendInput[] = []
    const row: SessionAppendInput = {
      door,
      uuid: `row-${door}`,
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: { type: "user", role: "user", content: [{ type: "text", text: WORDS }] },
    }
    await (hooks.get("session.append") as SessionAppendHook)(engine, row, async (e) => {
      entered.push(e)
      return deny === undefined ? { message: e.message, uuid: e.uuid } : { deny }
    })
    return JSON.stringify(entered)
  }
  const ends = (turnId: string) =>
    run("turn.complete", { answer: "", durationMs: 1, isAborted: false, reason: "answer", turnId })

  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "old" })
  await waits()
  await waits()
  await waits()
  await ends("old")
  await run("session.end", { reason: "clear" })

  await shown("prompt", "another plugin refused the row")
  await run("turn.start", { text: "typed at once", turnId: "typed" })
  await ends("typed")
  expect(aborted).toEqual([])

  expect(await shown("prompt")).not.toContain(WORDS)
  await run("turn.start", { text: WORDS, turnId: "of-the-message" })
  expect(aborted).toEqual(["of-the-message"])
  await ends("of-the-message")

  await run("turn.start", { text: "mine", turnId: "of-the-person" })
  expect(await shown("delivery")).not.toContain(WORDS)
  await ends("of-the-person")
  await run("turn.start", { text: "mine too", turnId: "the-next-of-the-person" })
  expect(aborted).toEqual(["of-the-message"])
  expect(await shown("prompt")).toContain(WORDS)
})

test("a row whose hook Claude Code runs before it answers the append is reported once, with its message's id, and not where another plugin refuses it", async () => {
  const uuid = "row-of-the-message"
  let deny: string | undefined
  const { directory, events, run, server } = await startMod({
    version: "2.1.332",
    append: async ({ message }, hooks) => {
      const row = {
        door: "note",
        uuid,
        origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
        message: { ...message, role: "user" },
      }
      const another = { ...row, uuid: "row-of-another", origin: { kind: "plugin", name: "another" } }
      for (const e of deny === undefined ? [another, row] : [row]) {
        await (hooks.get("session.append") as (...hook: unknown[]) => Promise<unknown>)(
          undefined,
          e,
          async (passed: unknown) => passed,
        )
      }
      return (deny === undefined ? row : { deny }) as unknown as SessionAppendResult
    },
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  const send = async (messageId: string) =>
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "person", messageId, text: WORDS },
    })
  expect(await send("m1")).toEqual({ as: "row", uuid, waits: true })
  deny = "another plugin refused the row"
  expect(await send("m2")).toEqual({ as: "row", deny })
  await run("turn.complete", {
    answer: "",
    durationMs: 1,
    isAborted: false,
    reason: "answer",
    turnId: "turn",
  })
  await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
  expect(events.filter(({ kind }) => kind === "append")).toMatchObject([
    { uuid: "row-of-another" },
    { uuid, wrote: "message", dispatchMessageId: "m1" },
  ])
})

test("a message is handed back only while its session is the one that Claude Code left, however long a resume takes", async () => {
  let session = SESSION_ID
  let reads = 0
  let arrives: { readonly id: string; readonly atRead: number } | undefined
  const { directory, run, server, submits } = await startMod({
    sessionId: () => {
      reads += 1
      if (arrives !== undefined && reads >= arrives.atRead) session = arrives.id
      return session
    },
  })
  const leaveFor = async (id: string) => {
    arrives = { id, atRead: reads + 40 }
    await run("session.end", { reason: "resume" })
  }
  const send = async (sessionId: string) =>
    await Promise.race([
      server
        .request("session.message", {
          content: [{ type: "text", text: WORDS }],
          message: { kind: "person", messageId: crypto.randomUUID(), text: WORDS },
          sessionId,
        })
        .then(() => "answered"),
      until("a prompt", () => submits.length > 0).then(() => "written"),
    ])
  await run("session.start", { cwd: directory, isInteractive: true })

  await leaveFor("another")
  expect(await send(SESSION_ID)).toBe("answered")
  await leaveFor("a third")
  expect(await send(SESSION_ID)).toBe("answered")
  expect(submits).toEqual([])
  await leaveFor(SESSION_ID)
  expect(await send(SESSION_ID)).toBe("written")
})
