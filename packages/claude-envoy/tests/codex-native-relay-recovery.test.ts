import { expect, test } from "bun:test"
import { mkdir, readFile, readdir, realpath, stat, writeFile } from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { queueCodexRelayDelivery, readCodexRelayDelivery, readRecoverableCodexRelayDeliveries } from "../src/codex/codex-cli"
import { codexPhaseNewsDirectory } from "../src/legion/codex-phase-news"
import { collected } from "./row-deadline"

const nativeBinary = process.env["LEGION_TEST_CODEX"]
const socketPrefix = "cx-relay-"
const scratch = temporaryDirectories(socketPrefix, {
  root: socketRoot("the native relay fixture's socket", (root) =>
    socketPathRefusal(join(root, `${socketPrefix}XXXXXX`, "second.sock")),
  ),
})
const modelName = "gpt-5.5"
const consumedText = "First relay input, consumed before the app server dies."
const pendingText = "Second relay input, accepted while the first turn is held."
const Thread = z.object({ thread: z.object({ id: z.uuid(), path: z.string(), turns: z.array(z.unknown()) }) })
const Frame = z.object({
  id: z.union([z.string(), z.number()]).optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
  error: z.unknown().optional(),
  result: z.unknown().optional(),
})
const Text = z.object({ type: z.literal("text"), text: z.string() })
const Queued = z.object({
  data: z.array(z.object({ clientUserMessageId: z.string(), input: z.array(Text) })),
})
const UserItem = z.object({
  threadId: z.string(),
  turnId: z.string(),
  item: z.object({ type: z.literal("userMessage"), id: z.string(), clientId: z.string().nullable(), content: z.array(Text) }),
})
const RolloutUserItem = z.object({
  type: z.literal("event_msg"),
  payload: z.object({
    type: z.literal("item_completed"),
    item: z.object({ type: z.literal("UserMessage"), id: z.string(), client_id: z.string(), content: z.array(Text) }),
  }),
})
const TurnCompleted = z.object({
  threadId: z.string(),
  turn: z.object({ id: z.string(), status: z.string() }),
})
const ProviderInput = z.object({
  model: z.literal(modelName),
  input: z.array(z.object({
    role: z.string().optional(),
    content: z.union([z.string(), z.array(z.object({ text: z.string().optional() }))]).nullish(),
  })),
})

type ProviderPhase = "warmup" | "holding" | "resumed"

interface NativeSocket {
  on(event: "open" | "error" | "close", listener: () => void): void
  on(event: "message", listener: (data: Buffer) => void): void
  send(message: string): void
  terminate(): void
}

const NativeWebSocket: new (url: string, options: { createConnection: () => Socket }) => NativeSocket = require("ws")

async function startNativeApp(binary: string, home: string, workspace: string, socketPath: string) {
  const remote = `unix://${socketPath}`
  const app = Bun.spawn([binary, "app-server", "--listen", remote, "--disable", "plugins", "--disable", "hooks"], {
    cwd: workspace,
    env: { CODEX_HOME: home, HOME: home, PATH: process.env["PATH"] ?? "" },
    stdout: "ignore",
    stderr: "pipe",
  })
  const stderr = collected(app.stderr)
  let socket: NativeSocket | undefined
  let socketFailure: Error | undefined
  const frames: z.output<typeof Frame>[] = []
  const check = (): void => {
    if (socketFailure !== undefined) throw socketFailure
    if (app.exitCode !== null || app.signalCode !== null) {
      throw new Error(`native Codex exited early: ${stderr.text()}`)
    }
  }
  const kill = async (): Promise<void> => {
    if (app.exitCode === null && app.signalCode === null) app.kill("SIGKILL")
    await settled("the exact native app-server process to exit", app.exited)
  }
  const close = async (): Promise<void> => {
    socket?.terminate()
    await kill()
    await stderr.ended
  }
  try {
    await until("the actual native app-server Unix socket", async () => {
      check()
      try {
        return (await stat(socketPath)).isSocket()
      } catch (error) {
        if (!hasErrnoCode(error, "ENOENT")) throw error
        return false
      }
    })
    const wire = new NativeWebSocket("ws://localhost/", { createConnection: () => createConnection(socketPath) })
    socket = wire
    let opened = false
    wire.on("open", () => { opened = true })
    wire.on("error", () => { socketFailure = new Error("the native fixture's control socket failed") })
    wire.on("close", () => { socketFailure = new Error("the native fixture's control socket closed") })
    wire.on("message", (data) => {
      try {
        frames.push(Frame.parse(JSON.parse(data.toString())))
      } catch (error) {
        socketFailure = new Error("the native fixture received an invalid frame", { cause: error })
      }
    })
    await until("the native control WebSocket handshake", () => {
      check()
      return opened
    })
    let requestId = 0
    const rpc = async (method: string, params: object): Promise<unknown> => {
      const id = ++requestId
      wire.send(JSON.stringify({ jsonrpc: "2.0", id, method, params }))
      const reply = await until(`native ${method} to answer`, () => {
        check()
        return frames.find((frame) => frame.id === id)
      })
      if (reply.error !== undefined) throw new Error(`${method}: ${JSON.stringify(reply.error)}`)
      return reply.result
    }
    await rpc("initialize", {
      clientInfo: { name: "legion-native-relay-recovery", version: "1" },
      capabilities: { experimentalApi: true },
    })
    wire.send(JSON.stringify({ jsonrpc: "2.0", method: "initialized" }))
    return { app, remote, frames, rpc, check, kill, close }
  } catch (error) {
    await close()
    throw error
  }
}

function nativeUserItems(frames: readonly z.output<typeof Frame>[]) {
  return frames.flatMap((frame) => {
    if (frame.method !== "item/completed") return []
    const parsed = UserItem.safeParse(frame.params)
    return parsed.success ? [parsed.data] : []
  })
}

async function rolloutUsers(path: string) {
  const content = await readFile(path, "utf8")
  return content.slice(0, content.lastIndexOf("\n") + 1).split("\n").flatMap((line) => {
    if (line === "") return []
    const parsed = RolloutUserItem.safeParse(JSON.parse(line))
    return parsed.success ? [parsed.data.payload.item] : []
  })
}

async function relayId(home: string, threadId: string, deliveryKey: string): Promise<string> {
  const directory = codexPhaseNewsDirectory(home, threadId)
  const found: string[] = []
  for (const name of await readdir(directory)) {
    if (!name.endsWith(".json")) continue
    const id = name.slice(0, -5)
    const receipt = await readCodexRelayDelivery(home, threadId, id)
    if (receipt?.deliveryKey === deliveryKey) {
      expect(receipt.binding).toBeUndefined()
      found.push(id)
    }
  }
  const id = found[0]
  if (found.length !== 1 || id === undefined) throw new Error("expected exactly one unbound private receipt for the relay")
  return id
}

test.skipIf(nativeBinary === undefined)(
  "pinned native Codex distinguishes consumed and pending relay items across restart",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const version = Bun.spawn([binary, "--version"], { stdout: "pipe", stderr: "ignore" })
    const [versionExit, versionText] = await Promise.all([version.exited, new Response(version.stdout).text()])
    expect({ versionExit, version: versionText.trim() }).toEqual({ versionExit: 0, version: "codex-cli 0.171.0" })

    const root = await realpath(scratch())
    const home = join(root, "home")
    const workspace = join(root, "checkout")
    await mkdir(home, { mode: 0o700 })
    await mkdir(workspace, { mode: 0o700 })
    await mkdir(join(home, ".legion-phase-news"), { mode: 0o700 })
    const stop = new AbortController()
    const held = Promise.withResolvers<void>()
    let phase: ProviderPhase = "warmup"
    const observed: { phase: ProviderPhase; users: string[] }[] = []
    let providerFailure: unknown
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        const at = phase
        try {
          const body = ProviderInput.parse(await request.json())
          const users = body.input.flatMap(({ role, content }) => {
            if (role !== "user") return []
            if (typeof content === "string") return [content]
            return (content ?? []).flatMap(({ text }) => text === undefined ? [] : [text])
          })
          observed.push({ phase: at, users })
          const id = `resp_relay_${observed.length}`
          if (at === "holding") await held.promise
          const events = [
            { type: "response.created", response: { id } },
            {
              type: "response.output_item.done",
              item: {
                type: "message", role: "assistant", status: "completed", id: `msg_${id}`,
                content: [{ type: "output_text", annotations: [], text: "Relay fixture turn finished." }],
              },
            },
            {
              type: "response.completed",
              response: {
                id,
                usage: {
                  input_tokens: 1,
                  input_tokens_details: { cached_tokens: 0 },
                  output_tokens: 1,
                  output_tokens_details: { reasoning_tokens: 0 },
                  total_tokens: 2,
                },
              },
            },
          ]
          return new Response(events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""), {
            headers: { "content-type": "text/event-stream" },
          })
        } catch (error) {
          providerFailure = error
          return Response.json({ error: { message: "the scripted relay provider failed" } }, { status: 400 })
        }
      },
    })
    try {
      await writeFile(join(home, "config.toml"), [
        `model = ${JSON.stringify(modelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[model_providers.fixture]",
        'name = "fixture"',
        `base_url = ${JSON.stringify(`${model.url.origin}/v1`)}`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        "request_max_retries = 0",
        "stream_max_retries = 0",
      ].join("\n"), { mode: 0o600 })
      const first = await startNativeApp(binary, home, workspace, join(root, "first.sock"))
      const expectedPending = (id: string) => [
        { clientUserMessageId: id, input: [{ type: "text" as const, text: pendingText }] },
      ]
      let thread: z.output<typeof Thread>["thread"]
      let consumedId: string
      let pendingId: string
      try {
        thread = Thread.parse(await first.rpc("thread/start", { cwd: workspace })).thread
        const warmup = z.object({ turn: z.object({ id: z.string() }) }).parse(await first.rpc("turn/start", {
          threadId: thread.id,
          input: [{ type: "text", text: "Materialize this native rollout.", text_elements: [] }],
        }))
        await until("the materializing native turn to complete", () => {
          first.check()
          if (providerFailure !== undefined) throw providerFailure
          return first.frames.some((frame) => {
            if (frame.method !== "turn/completed") return false
            const completed = TurnCompleted.parse(frame.params)
            return completed.threadId === thread.id && completed.turn.id === warmup.turn.id && completed.turn.status === "completed"
          })
        })
        phase = "holding"
        await queueCodexRelayDelivery(first.remote, home, thread.id, consumedText, "relay-consumed", stop.signal)
        consumedId = await relayId(home, thread.id, "relay-consumed")
        const input = await until("the first relay’s actual native user-item completion", () => {
          first.check()
          if (providerFailure !== undefined) throw providerFailure
          return nativeUserItems(first.frames).find((event) => event.threadId === thread.id && event.item.clientId === consumedId)
        })
        expect(input.item.content).toEqual([{ type: "text", text: consumedText }])
        expect(input.turnId).not.toBe(warmup.turn.id)
        await until("the consumed native item and exact client ID to persist in the rollout", async () => {
          const rows = await rolloutUsers(thread.path)
          return rows.some((row) => row.id === input.item.id && row.client_id === consumedId && row.content.some(({ text }) => text === consumedText))
        })
        await until("the first relay to enter the held provider request", () => {
          if (providerFailure !== undefined) throw providerFailure
          return observed.some(({ phase: at, users }) => at === "holding" && users.at(-1) === consumedText)
        })
        await queueCodexRelayDelivery(first.remote, home, thread.id, pendingText, "relay-pending", stop.signal)
        pendingId = await relayId(home, thread.id, "relay-pending")
        expect(pendingId).not.toBe(consumedId)
        expect(Queued.parse(await first.rpc("thread/queue/list", { threadId: thread.id })).data)
          .toEqual(expectedPending(pendingId))
        expect(nativeUserItems(first.frames).some(({ item }) => item.clientId === pendingId)).toBe(false)
        expect((await rolloutUsers(thread.path)).some((item) => item.client_id === pendingId)).toBe(false)
        expect(await readRecoverableCodexRelayDeliveries(home, thread.id)).toEqual([])
        await first.kill()
        expect(first.app.signalCode).toBe("SIGKILL")
      } finally {
        held.resolve()
        await first.close()
      }

      phase = "resumed"
      const second = await startNativeApp(binary, home, workspace, join(root, "second.sock"))
      try {
        expect(await relayId(home, thread.id, "relay-consumed")).toBe(consumedId)
        expect(await relayId(home, thread.id, "relay-pending")).toBe(pendingId)
        expect(Queued.parse(await second.rpc("thread/queue/list", { threadId: thread.id })).data)
          .toEqual(expectedPending(pendingId))
        const resumed = Thread.parse(await second.rpc("thread/resume", {
          threadId: thread.id, path: thread.path, excludeTurns: true,
        })).thread
        expect(resumed).toEqual({ id: thread.id, path: thread.path, turns: [] })
        const terminal = await until("the first new native turn after cold resume to complete", () => {
          second.check()
          if (providerFailure !== undefined) throw providerFailure
          for (const [index, frame] of second.frames.entries()) {
            if (frame.method !== "turn/completed") continue
            const result = TurnCompleted.parse(frame.params)
            if (result.threadId === thread.id) return { index, result }
          }
          return undefined
        })
        expect(terminal.result.turn.status).toBe("completed")
        const inputs = nativeUserItems(second.frames.slice(0, terminal.index))
        expect(inputs.map(({ threadId, turnId, item }) => ({ threadId, turnId, clientId: item.clientId, content: item.content })))
          .toEqual([{
            threadId: thread.id,
            turnId: terminal.result.turn.id,
            clientId: pendingId,
            content: [{ type: "text", text: pendingText }],
          }])
        const resumedRequests = observed.filter(({ phase: at }) => at === "resumed")
        expect(resumedRequests).toHaveLength(1)
        expect(resumedRequests[0]?.users.at(-1)).toBe(pendingText)
        expect(await relayId(home, thread.id, "relay-consumed")).toBe(consumedId)
        expect(await relayId(home, thread.id, "relay-pending")).toBe(pendingId)
        expect(await readRecoverableCodexRelayDeliveries(home, thread.id)).toEqual([])
        console.log(JSON.stringify({
          consumedRelayReplayedAsNativeInput: inputs.some(({ item }) => item.clientId === consumedId),
          consumedRelayAppearsInModelHistory: resumedRequests[0]?.users.includes(consumedText),
          consumedRelayReceiptStillUnbound: true,
          pendingRelayConsumedAfterResume: true,
        }))
      } finally {
        await second.close()
      }
    } finally {
      stop.abort()
      held.resolve()
      await model.stop(true)
    }
  },
  60_000,
)
