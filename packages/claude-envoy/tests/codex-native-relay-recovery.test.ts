import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { mkdir, readFile, readdir, realpath, rmdir, stat, writeFile } from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { TOKEN_PATH } from "@legion/cipher-client/wire"
import { legacyAgentSubject } from "@legion/contracts"
import { LegionOwedRequest, LegionWaitNewsRequest, LegionWaitRequest } from "@legion/contracts/legion-api"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import relayConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption.json"
import observedConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption-zero.json"
import { queueCodexRelayDelivery, readCodexRelayDelivery, readRecoverableCodexRelayDeliveries } from "../src/codex/codex-cli"
import { codexInboxDirectory, takenBy } from "../src/codex/codex-inbox"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import {
  codexPhaseNewsDirectory,
  readCodexPhaseNews,
  readManagedCodexHandoff,
  readPreparedCodexHandoffs,
} from "../src/legion/codex-phase-news"
import { FakeNatsServer } from "./fake-nats-server"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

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

const queuedOrdinary = "A person asks the implementer to recheck the artifact."
const fixtureMessage = "33333333-3333-4333-8333-333333333333"
const firstWait = "managed-fixture-original-wait"
const replacementWait = "managed-fixture-replacement-wait"
const ManagedUserItem = UserItem.extend({
  item: UserItem.shape.item.extend({ clientId: z.string().nullish() }),
})

function managedUserItems(frames: readonly z.output<typeof Frame>[]) {
  return frames.flatMap(({ method, params }) => {
    if (method !== "item/completed") return []
    const parsed = ManagedUserItem.safeParse(params)
    return parsed.success ? [parsed.data] : []
  })
}

type ManagedCase =
  | "pending before POST"
  | "pending after pre-commit 500"
  | "confirmed direct wait"
  | "ordinary idle delivery"
  | "ordinary hook-deferred delivery"
  | "ordinary consumption binds a wait declared after queueing"
  | "no-wait handoff survives Envoy restart and interruption before add"
  | "lost add reply does not resubmit the same ordinary handoff"
  | "committed Dispatch accept recovers its retained body before handoff journaling"
  | "definitely unsent receipt failure retries the same native ID"
  | "pinned native pre-admission refusal retries the same native ID"
  | "pinned native queue capacity refusal retries the same managed ID"
  | "zero declaration fence recovers a wait observed by the consuming generation"
  | "zero declaration fence does not reuse a stale observation from another generation"
  | "restart lifecycle before Envoy"
  | "restart Envoy before lifecycle"

async function checkManagedLifecycle(binary: string, variant: ManagedCase): Promise<void> {
  const root = await realpath(scratch())
  const home = join(root, "home")
  const workspace = join(root, "checkout")
  const state = join(root, "state")
  await Promise.all([home, workspace, state].map((dir) => mkdir(dir, { mode: 0o700 })))
  await mkdir(join(home, ".legion-phase-news"), { mode: 0o700 })
  const brokerToken = fixtureSecret("envoy")
  const projectedToken = fixtureSecret("project")
  const bootToken = fixtureSecret("boot")
  const tokenFile = join(root, "projected-token")
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
  await writeFile(tokenFile, `${projectedToken}\n`, { mode: 0o600 })
  await writeFile(join(home, ROLE_KEY_FILE), privateKey.export({ type: "pkcs8", format: "pem" }), {
    mode: 0o600,
  })

  const hub = new FakeNatsServer({ host: loopbackHost(), nonce: crypto.randomUUID() })
  const heldResponse = Promise.withResolvers<void>()
  const releaseCapacityTurn = Promise.withResolvers<void>()
  const capacityPrompt = "Keep this native turn running while the fixture fills its queue."
  const providerRequests: string[][] = []
  const waitRequests: z.output<typeof LegionWaitRequest>[] = []
  const owedWaits = new Set<string>()
  const zeroOwed: { generation: number; waitId: string | undefined; status: number }[] = []
  const reports: z.output<typeof LegionWaitNewsRequest>[] = []
  const accepted: unknown[] = []
  let registrations = 0
  let generation = 1
  let activeSecret = fixtureSecret("claim")
  let threadId = ""
  let waiting: { id: string; waitingOn: string; wakeAt: string } | undefined
  let holdPrompt: string | undefined
  let providerFailure: unknown
  const claimToken = "legion-fixture-managed-codex-implementer"
  const acceptRoute = `/api/v1/messages/${fixtureMessage}/deliveries/1/accept`
  const acceptCrash = variant === "committed Dispatch accept recovers its retained body before handoff journaling"
  const unsent = variant === "definitely unsent receipt failure retries the same native ID"
  const refused = variant === "pinned native pre-admission refusal retries the same native ID"
  const capacity = variant === "pinned native queue capacity refusal retries the same managed ID"
  const failedAdd = unsent || refused || capacity
  const staleZero = variant === "zero declaration fence does not reuse a stale observation from another generation"
  const zeroRecovery = staleZero || variant === "zero declaration fence recovers a wait observed by the consuming generation"
  const observePrompt = "Start the native role's wait observation."
  const observeReply = "Waiting for CI."
  const acceptCommitted = Promise.withResolvers<void>()
  const releaseAccept = Promise.withResolvers<void>()
  const acceptPosts: { key: string | null; body: string }[] = []
  const acceptedAt = new Date().toISOString()
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(async (request: Request) => {
      const path = new URL(request.url).pathname
      switch (path) {
        case TOKEN_PATH:
          return Response.json({
            access_token: brokerToken,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 600,
            credential_id: "fixture-managed-codex",
          })
        case "/v1/responses": {
          try {
            const { input } = ProviderInput.parse(await request.json())
            const users = input.flatMap(({ role, content }) => {
              if (role !== "user") return []
              if (typeof content === "string") return [content]
              return (content ?? []).flatMap(({ text }) => text === undefined ? [] : [text])
            })
            providerRequests.push(users)
            const id = `managed_fixture_${providerRequests.length}`
            if (holdPrompt !== undefined && users.at(-1) === holdPrompt) await heldResponse.promise
            if (capacity && users.at(-1) === capacityPrompt) await releaseCapacityTurn.promise
            const rows = [
              { type: "response.created", response: { id } },
              { type: "response.output_item.done", item: {
                id: `msg_${id}`, type: "message", role: "assistant", status: "completed",
                content: [{
                  type: "output_text",
                  text: zeroRecovery && users.at(-1) === observePrompt ? observeReply : "Managed fixture turn finished.",
                  annotations: [],
                }],
              } },
              { type: "response.completed", response: { id, usage: {
                input_tokens: 1, input_tokens_details: { cached_tokens: 0 },
                output_tokens: 1, output_tokens_details: { reasoning_tokens: 0 }, total_tokens: 2,
              } } },
            ]
            return new Response(rows.map((row) => `event: ${row.type}\ndata: ${JSON.stringify(row)}\n\n`).join(""), {
              headers: { "content-type": "text/event-stream" },
            })
          } catch (error) {
            providerFailure = error
            return Response.json({ error: { message: "managed fixture provider failed" } }, { status: 400 })
          }
        }
        case "/legion/v1/claims/register":
          return Response.json({
            claimToken, tree: "LEGION-208", issue: "LEGION-208", role: "implementer", generation,
            secret: activeSecret, promptAgents: [],
          })
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/wait": {
          const body = LegionWaitRequest.parse(await request.json())
          expect(body).toMatchObject({ claimToken, sessionId: threadId, secret: activeSecret })
          waitRequests.push(body)
          if (variant === "pending after pre-commit 500") {
            return Response.json({ code: "FACT_APPLY_FAILED", error: "fixture refused before committing" }, { status: 500 })
          }
          waiting = { id: generation === 1 ? firstWait : replacementWait, waitingOn: body.waitingOn, wakeAt: body.wakeAt }
          return Response.json({ wait: waiting })
        }
        case "/legion/v1/claims/owed":
          if (zeroRecovery) {
            expect(LegionOwedRequest.parse(await request.json())).toEqual({
              claimToken, sessionId: threadId, secret: activeSecret,
            })
            if (staleZero && generation === 2) {
              zeroOwed.push({ generation, waitId: undefined, status: 503 })
              return Response.json({ code: "OWED_READ_FAILED", error: "fixture refused the current owed read" }, { status: 503 })
            }
            zeroOwed.push({ generation, waitId: waiting?.id, status: 200 })
          }
          if (waiting !== undefined) owedWaits.add(waiting.id)
          return Response.json({ owes: true, work: "the managed implementation", ...(waiting === undefined ? {} : { wait: waiting }) })
        case "/legion/v1/claims/task":
          return Response.json({ task: "" })
        case "/legion/v1/claims/wait-news": {
          const news = LegionWaitNewsRequest.parse(await request.json())
          reports.push(news)
          const ended = waiting?.id === news.waitId
          if (ended) waiting = undefined
          return Response.json({ ended })
        }
        case "/v1/interests/subscribe":
        case "/v1/roles/set":
        case "/v1/roles/set-if-holder": {
          const body = z.object({ session_id: z.string(), topics: z.array(z.string()).optional(), dir: z.string().optional() })
            .parse(await request.json())
          expect(body.session_id).toBe(threadId)
          if (path === "/v1/interests/subscribe") registrations += 1
          return Response.json({
            session_id: threadId, machine_id: "fixture", dir: body.dir ?? workspace,
            topics: body.topics ?? [legacyAgentSubject(threadId)], delivery: consumerDelivery(threadId),
          })
        }
        case acceptRoute: {
          expect(request.method).toBe("POST")
          expect(request.headers.get("Authorization")).toBe(`DPoP ${brokerToken}`)
          const posted = { key: request.headers.get("Idempotency-Key"), body: await request.text() }
          const body = JSON.parse(posted.body)
          expect(body).toMatchObject({ actor: { kind: "session", id: threadId } })
          const original = acceptPosts[0]
          acceptPosts.push(posted)
          const answer = {
            message_id: fixtureMessage, session_id: threadId, attempt: 1,
            body: queuedOrdinary, delivery: "steer", state: "sent",
            accepted_at: acceptedAt, accepted_as: "user_turn",
          }
          if (acceptCrash && original !== undefined) {
            if (posted.key !== original.key || posted.key === null) {
              return Response.json({ code: "ACCEPT_ALREADY_ACCEPTED" }, { status: 409 })
            }
            if (posted.body !== original.body) {
              return Response.json({ code: "IDEMPOTENCY_KEY_CONFLICT" }, { status: 409 })
            }
            return Response.json(answer, { headers: { "Idempotency-Replayed": "?1" } })
          }
          accepted.push(body)
          if (acceptCrash) {
            acceptCommitted.resolve()
            await releaseAccept.promise
          }
          return Response.json(answer)
        }
        default:
          if (request.method === "DELETE") return new Response(null, { status: 204 })
          return new Response(null, { status: 404 })
      }
    }),
  })
  const envoyConfig = join(root, "envoy.json")
  const roleEntry = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
  const channelEntry = resolve(import.meta.dir, "../bin/envoy-channel.ts")
  const hookEntry = resolve(import.meta.dir, "../hooks/codex-tool-hook.ts")
  const stops: (() => Promise<void>)[] = []
  let transcript = ""
  let environment: Record<string, string> = {}
  let queueRemote = ""

  async function registerRole(): Promise<void> {
    const privateDir = join(home, `launch-${generation}`)
    await mkdir(privateDir, { mode: 0o700 })
    const bootFile = join(privateDir, "boot")
    const marker = join(home, `thread-${generation}.json`)
    await writeFile(bootFile, `${bootToken}\n`, { mode: 0o600 })
    await writeFile(marker, JSON.stringify({ threadId, transcriptPath: transcript }), { mode: 0o600 })
    environment = {
      ...NO_TRANSPILER_CACHE,
      PATH: process.env["PATH"] ?? "", HOME: home, CODEX_HOME: home, PLUGIN_DATA: state,
      XDG_RUNTIME_DIR: root,
      LEGION_BOOT_TOKEN_FILE: bootFile,
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
      LEGION_CODEX_QUEUE_REMOTE: queueRemote,
      LEGION_DAEMON_URL: server.url.origin,
      LEGION_GENERATION: String(generation), LEGION_ISSUE: "LEGION-208", LEGION_ROLE: "implementer",
      LEGION_STALL_RESUME_MS: "60000", LEGION_STALL_REMINDER_MS: "60000",
      ENVOY_CONFIG_FILE: envoyConfig, ENVOY_NATS_URL: hub.url, DISPATCH_TOKEN_BROKER: "1",
      AGENT_SECRETS_URL: server.url.origin, AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile, AGENT_SECRETS_KEY_DIR: home,
    }
    const child = Bun.spawn([process.execPath, roleEntry, "register"], {
      cwd: home, env: environment, stdout: "ignore", stderr: "pipe",
    })
    const [exit, stderr] = await settled("the role to register the native parent", Promise.all([
      child.exited, new Response(child.stderr).text(),
    ]))
    expect({ exit, stderr }).toEqual({ exit: 0, stderr: "" })
  }

  async function startPhase() {
    const child = Bun.spawn([process.execPath, roleEntry, "lifecycle", binary], {
      cwd: home, env: environment, stdin: "pipe", stdout: "pipe", stderr: "pipe",
    })
    const stdout = collected(child.stdout)
    const stderr = collected(child.stderr)
    let total = 0
    const handled = async () => {
      const expected = `ready\n${"handled\n".repeat(total)}`
      await until("the live role to acknowledge the phase frames", () =>
        stdout.text() === expected || child.exitCode !== null || child.signalCode !== null,
      )
      if (stdout.text() !== expected) {
        throw new Error(`the phase lifecycle returned ${JSON.stringify(stdout.text())}: ${stderr.text()}`)
      }
    }
    const phase = {
      async send(...events: object[]) {
        total += events.length
        child.stdin.write(events.map((event) => `${JSON.stringify(event)}\n`).join(""))
        await child.stdin.flush()
        await handled()
      },
      async stop() {
        if (child.signalCode === null && child.exitCode === null) child.kill("SIGKILL")
        await settled("the role process to stop", child.exited)
        await Promise.all([stdout.ended, stderr.ended])
      },
    }
    stops.push(phase.stop)
    await handled()
    return phase
  }

  async function declareWait(waitingOn = "CI", preload?: string, interrupt?: () => Promise<void>) {
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [...(preload === undefined ? [] : ["--preload", preload]), roleEntry],
      cwd: home, env: environment, stderr: "pipe",
    })
    const client = new Client({ name: "managed-phase-fixture", version: "1" })
    try {
      await client.connect(transport)
      const call = client.callTool({ name: "legion", _meta: { threadId }, arguments: {
        op: "declare_wait", waiting_on: waitingOn, wake_at: new Date(Date.now() + 60_000).toISOString(),
      } })
      if (interrupt !== undefined) {
        void call.catch(() => undefined)
        await interrupt()
        const pid = transport.pid
        if (pid === null) throw new Error("the role MCP process exited before the pre-POST fence")
        process.kill(pid, "SIGKILL")
      }
      return await call
    } finally {
      await client.close()
    }
  }

  async function startEnvoy(preload?: string) {
    const since = registrations
    const priorConnects = hub.connects.length
    const parent = Bun.spawn([
      "/bin/sh", "-c",
      'exec 3<&0; "$@" <&3 >/dev/null & child=$!; printf "%s\n" "$child"; wait "$child"',
      "codex-exec-fixture", process.execPath, ...(preload ? ["--preload", preload] : []),
      channelEntry, "--host", "codex",
    ], { cwd: state, env: environment, stdin: "pipe", stdout: "pipe", stderr: "pipe" })
    const stdout = collected(parent.stdout)
    const stderr = collected(parent.stderr)
    const envoy = {
      stderr: stderr.text,
      resume() {
        const child = Number(stdout.text().trim())
        if (!Number.isInteger(child) || child <= 1 || parent.exitCode !== null) {
          throw new Error("the paused Envoy fixture child is missing")
        }
        process.kill(child, "SIGCONT")
      },
      async stop() {
        const child = Number(stdout.text().trim())
        if (parent.exitCode === null && Number.isInteger(child) && child > 1) {
          try { process.kill(child, "SIGKILL") } catch (error) {
            if (!hasErrnoCode(error, "ESRCH")) throw error
          }
        }
        if (parent.exitCode === null && parent.signalCode === null) await parent.stdin.end()
        await settled("the exact Envoy fixture process to stop", parent.exited)
        await Promise.all([stdout.ended, stderr.ended])
      },
    }
    stops.push(envoy.stop)
    const started = processStarted(parent.pid)
    if (started === undefined) throw new Error("the Envoy fixture's parent has no process identity")
    await writeCodexSessionRecord(codexSessionRecordFile(state, parent.pid), {
      codex_started: started, codex_home: home, codex_executable: binary, cwd: workspace,
      session_id: threadId, transcript_path: transcript, source: "startup",
    })
    await until("the real Envoy process to subscribe and register the pinned thread", () => {
      if (parent.exitCode !== null) throw new Error(stderr.text())
      return registrations > since && hub.openSubscribers(deliverSubject(threadId)).length === 1
    })
    expect(hub.connects.slice(priorConnects)).toContainEqual(expect.objectContaining({
      auth_token: brokerToken,
      sig: expect.stringMatching(/\S+/),
    }))
    return envoy
  }

  function sendOrdinary(seq = 1, reply = "_INBOX.managed-ordinary"): void {
    const words = acceptCrash ? "The relay preview has different words from the accepted body." : queuedOrdinary
    const subject = legacyAgentSubject(threadId)
    const actor = { kind: "user", id: "fixture-person" }
    const at = new Date()
    hub.deliverRelay(threadId, {
      subject, seq, reply,
      payload: JSON.stringify({
        event_id: "fixture-managed-ordinary", source: "dispatch", source_event_id: fixtureMessage,
        topic: subject, dedupe_key: `agent.${threadId}.${fixtureMessage}:steer`,
        issued_at: at.getTime(), payload_summary: words, trace_id: "fixture-managed-ordinary",
        payload: JSON.stringify({
          event: { type: "message.created", actor, issue_key: null, payload: {
            author: actor, body: words, created_at: at.toISOString(), deliveries: [],
            id: fixtureMessage, in_reply_to: null, issue_key: null, target: `session:${threadId}`,
          } },
          delivery: { attempt: 1, mode: "steer" },
        }),
      }),
    })
  }

  try {
    await writeFile(envoyConfig, JSON.stringify({
      envoy: { url: server.url.origin }, dispatch: { serverUrl: server.url.origin },
    }))
    await writeFile(join(home, "config.toml"), [
      `model = ${JSON.stringify(modelName)}`, 'model_provider = "fixture"', "check_for_update_on_startup = false",
      "[model_providers.fixture]", 'name = "fixture"',
      `base_url = ${JSON.stringify(`${server.url.origin}/v1`)}`, 'wire_api = "responses"',
      "requires_openai_auth = false", "request_max_retries = 0", "stream_max_retries = 0",
    ].join("\n"), { mode: 0o600 })
    const native = await startNativeApp(binary, home, workspace, join(root, "first.sock"))
    stops.push(native.close)
    queueRemote = native.remote
    const { thread } = Thread.parse(await native.rpc("thread/start", { cwd: workspace }))
    threadId = thread.id
    transcript = thread.path
    const startTurn = async (text: string) => z.object({ turn: z.object({ id: z.string() }) }).parse(
      await native.rpc("turn/start", { threadId, input: [{ type: "text", text, text_elements: [] }] }),
    ).turn.id
    const completed = (id: string) => until("the real native turn to complete", () => {
      native.check()
      if (providerFailure !== undefined) throw providerFailure
      return native.frames.some(({ method, params }) => {
        if (method !== "turn/completed") return false
        const result = TurnCompleted.parse(params)
        return result.threadId === threadId && result.turn.id === id && result.turn.status === "completed"
      })
    })
    await completed(await startTurn("Materialize this managed role's native transcript."))
    await registerRole()
    let role = await startPhase()

    if (zeroRecovery) {
      const stateFile = join(home, `phase-${threadId}.json`)
      const receipts = codexPhaseNewsDirectory(home, threadId)
      const source = () => ({ home, sessionID: threadId, claimToken, generation })
      const postWait = async (waitingOn: string, id: string) => {
        const response = await fetch(new URL("/legion/v1/claims/wait", server.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({
            claimToken, sessionId: threadId, secret: activeSecret,
            waitingOn, wakeAt: new Date(Date.now() + 300_000).toISOString(),
          }),
        })
        expect(response.status).toBe(200)
        expect(await response.json()).toMatchObject({ wait: { id } })
      }
      await postWait("the out-of-band CI check", firstWait)
      const observationTurn = await startTurn(observePrompt)
      await role.send({ event: "turn-started", text: observePrompt })
      await completed(observationTurn)
      await role.send({ event: "turn-ended", turnId: observationTurn, lastAssistantText: observeReply })
      await until("the authenticated live lifecycle to persist its owed wait", async () => {
        try {
          return z.object({ waitId: z.string().optional() }).parse(await Bun.file(stateFile).json()).waitId === firstWait
        } catch (error) {
          if (!hasErrnoCode(error, "ENOENT")) throw error
          return false
        }
      })
      expect(zeroOwed).toContainEqual({ generation: 1, waitId: firstWait, status: 200 })
      expect((await readCodexPhaseNews(source(), false)).wait).toBeNull()
      expect(await Bun.file(join(receipts, "wait-declaration-sequence")).exists()).toBe(false)

      if (staleZero) {
        await role.stop()
        const originalOwner = { claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }
        const response = await fetch(new URL("/legion/v1/claims/wait-news", server.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify(originalOwner),
        })
        expect(response.status).toBe(200)
        expect(await response.json()).toEqual({ ended: true })
        expect(reports.splice(0)).toEqual([originalOwner])
        expect(waiting).toBeUndefined()
        generation = 2
        activeSecret = fixtureSecret("noauth")
        await registerRole()
        role = await startPhase()
        await until("the consuming generation to receive no authoritative owed wait", () =>
          zeroOwed.some((read) => read.generation === generation && read.status === 503),
        )
        expect(await Bun.file(stateFile).json()).toMatchObject({ waitId: firstWait })
      }

      const envoy = await startEnvoy()
      holdPrompt = queuedOrdinary
      sendOrdinary()
      await until("Dispatch to accept exactly one managed message", () => accepted.length === 1)
      const consumed = await until("pinned Codex to consume the managed input on the same parent", () => {
        native.check()
        return managedUserItems(native.frames).find((event) =>
          event.threadId === threadId && event.item.content.some(({ text }) => text === queuedOrdinary),
        )
      })
      await until("the pinned provider to hold the consuming native turn", () =>
        providerRequests.some((users) => users.at(-1) === queuedOrdinary),
      )
      const clientId = consumed.item.clientId
      if (clientId == null) throw new Error("the managed native message has no client ID")
      const receipt = await readCodexRelayDelivery(home, threadId, clientId)
      expect(receipt?.consumed).toBe(false)
      expect(receipt?.binding).toBeUndefined()
      expect((await readCodexPhaseNews(source(), false)).wait).toBeNull()
      expect(await Bun.file(join(receipts, "wait-declaration-sequence")).exists()).toBe(false)
      expect(waiting?.id).toBe(staleZero ? undefined : firstWait)
      const rightfulObservation = zeroOwed.find((read) => read.generation === generation && read.waitId === firstWait)
      expect(rightfulObservation !== undefined).toBe(!staleZero)
      const observedMark = join(receipts, `observed-wait-${generation}`)
      expect(await readFile(observedMark, "utf8")).toBe(staleZero ? "" : firstWait)
      expect((await stat(observedMark)).mode & 0o777).toBe(0o600)
      if (staleZero) expect(await readFile(join(receipts, "observed-wait-1"), "utf8")).toBe(firstWait)

      // The Go writer can finish before the queued lifecycle start or input is handled.
      const marker = staleZero
        ? { threadId, clientId, declarationSequence: 0 }
        : { ...observedConsumptionWire, threadId, clientId }
      const consumedPath = join(receipts, `${clientId}.consumed.json`)
      await writeFile(consumedPath, JSON.stringify(marker), { mode: 0o600, flag: "wx" })
      expect(await Bun.file(consumedPath).json()).toEqual(marker)
      expect(reports).toEqual([])
      await role.stop()
      await envoy.stop()
      holdPrompt = undefined
      heldResponse.resolve()
      await completed(consumed.turnId)

      generation += 1
      activeSecret = fixtureSecret("resumed")
      await registerRole()
      await postWait("the replacement out-of-band CI check", replacementWait)
      expect((await readCodexPhaseNews(source(), false)).wait).toBeNull()
      role = await startPhase()
      await role.send({ event: "probe" })
      await until("the restarted lifecycle to read the replacement wait as a separate obligation", () =>
        zeroOwed.some((read) => read.generation === generation && read.waitId === replacementWait),
      )
      const recovered = staleZero ? [] : [{ claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }]
      expect(reports).toEqual(recovered)
      expect(waiting?.id).toBe(replacementWait)
      expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([])
      await role.send({ event: "probe" })
      expect(reports).toEqual(recovered)
      return
    }

    if (variant === "pending before POST" || variant === "pending after pre-commit 500" || variant === "confirmed direct wait") {
      if (variant === "pending before POST") {
        const gate = join(root, "before-wait-post")
        const preload = join(root, "hold-wait-post.ts")
        await writeFile(preload, `
import { writeFileSync } from "node:fs"
const fetch = globalThis.fetch
globalThis.fetch = (url, options) => {
  if (String(url).endsWith("/legion/v1/claims/wait")) {
    writeFileSync(${JSON.stringify(gate)}, "", { mode: 0o600 })
    process.kill(process.pid, "SIGSTOP")
    throw new Error("the paused wait unexpectedly resumed")
  }
  return fetch(url, options)
}
`)
        await expect(declareWait("CI", preload, async () => {
          await until("the authenticated MCP role to stop before its wait POST", () => Bun.file(gate).exists())
        })).rejects.toThrow("Connection closed")
        expect(waitRequests).toEqual([])
      } else if (variant === "pending after pre-commit 500") {
        await expect(declareWait()).rejects.toThrow("fixture refused before committing")
        expect(waitRequests).toHaveLength(1)
      } else {
        const answer = await declareWait()
        expect(answer.content).toEqual([{ type: "text", text: expect.stringContaining(firstWait) }])
      }
      const confirmed = variant === "confirmed direct wait"
      const journal = await readCodexPhaseNews({ home, sessionID: threadId, claimToken, generation }, false)
      expect(journal.wait).toMatchObject({ id: confirmed ? firstWait : null, waitingOn: "CI" })
      expect(waiting?.id).toBe(confirmed ? firstWait : undefined)
      await role.stop()
      generation = 2
      activeSecret = fixtureSecret("resumed")
      await registerRole()
      role = await startPhase()
      const text = "Direct native input after the role was replaced."
      const turn = await startTurn(text)
      await until("the actual direct prompt to enter the native provider", () => providerRequests.some((users) => users.at(-1) === text))
      const direct = await until("the pinned direct user item to complete", () =>
        managedUserItems(native.frames).find(({ threadId: source, turnId, item }) =>
          source === threadId && turnId === turn && item.content.some((part) => part.text === text),
        ),
      )
      await role.send({ event: "turn-started", text: direct.item.content.map((part) => part.text).join("\n") })
      await completed(turn)
      expect(reports).toEqual(confirmed ? [{ claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }] : [])
      expect(waiting).toBeUndefined()
      await role.send({ event: "turn-ended", turnId: turn, lastAssistantText: "Managed fixture turn finished." })
      return
    }

    const beforeAdd = variant === "no-wait handoff survives Envoy restart and interruption before add"
    const lostReply = variant === "lost add reply does not resubmit the same ordinary handoff"
    const gate = join(root, "queue-stage")
    const adds = join(root, "private-queue-adds")
    const capacityGate = join(root, "before-capacity-add")
    const queueProbe = async (fault?: "before" | "reply" | "refusal" | "capacity") => {
      const path = join(root, `queue-probe-${fault ?? "observe"}.ts`)
      await writeFile(path, `
import { appendFileSync, writeFileSync } from "node:fs"
const Ws = require("ws")
const send = Ws.prototype.send
Ws.prototype.send = function (data, ...args) {
  if (this.url === "ws://localhost/" && typeof data === "string") {
    const packet = JSON.parse(data)
    if (${JSON.stringify(fault)} === "before" && packet.method === "initialized") {
      writeFileSync(${JSON.stringify(gate)}, "before")
      process.kill(process.pid, "SIGSTOP")
    }
    if (${JSON.stringify(fault)} === "capacity" && packet.method === "initialized") {
      writeFileSync(${JSON.stringify(capacityGate)}, "paused")
      process.kill(process.pid, "SIGSTOP")
    }
    if (packet.method === "thread/queue/add") {
      const input = packet.params.input
      if (${JSON.stringify(fault)} === "refusal") packet.params.input = []
      appendFileSync(${JSON.stringify(adds)}, JSON.stringify({
        clientId: packet.params.clientUserMessageId, input,
        ...(${JSON.stringify(fault)} === "refusal" ? { sentInput: packet.params.input } : {}),
      }) + "\\n")
      return send.call(this, JSON.stringify(packet), ...args)
    }
  }
  return send.call(this, data, ...args)
}
if (["reply", "refusal", "capacity"].includes(${JSON.stringify(fault)})) {
  const on = Ws.prototype.on
  Ws.prototype.on = function (event, handler) {
    if (event !== "message" || this.url !== "ws://localhost/") return on.call(this, event, handler)
    return on.call(this, event, function (data, ...args) {
      const reply = JSON.parse(String(data))
      const queued = reply.result?.queuedSubmission
      if (["refusal", "capacity"].includes(${JSON.stringify(fault)}) && reply.id === 2) {
        writeFileSync(${JSON.stringify(gate)}, JSON.stringify(reply.error ?? null))
      }
      if (${JSON.stringify(fault)} === "reply" && queued?.clientUserMessageId) {
        writeFileSync(${JSON.stringify(gate)}, queued.clientUserMessageId)
        process.kill(process.pid, "SIGSTOP")
      }
      return handler.call(this, data, ...args)
    })
  }
}
`)
      return path
    }
    const initialProbe = lostReply ? await queueProbe("reply")
      : refused ? await queueProbe("refusal")
      : capacity ? await queueProbe("capacity")
      : unsent ? await queueProbe()
      : undefined
    let envoy = await startEnvoy(initialProbe)
    const busy = variant !== "ordinary idle delivery"
    const unbound = variant === "ordinary consumption binds a wait declared after queueing"
    const cleanup = variant === "restart lifecycle before Envoy" || variant === "restart Envoy before lifecycle"
    let earlierTurn: string | undefined
    if (busy) {
      holdPrompt = "Keep this turn running while Dispatch hands off the message."
      earlierTurn = await startTurn(holdPrompt)
      await until("the actual Codex provider to hold its open turn", () => providerRequests.some((users) => users.at(-1) === holdPrompt))
      const Started = z.object({
        type: z.literal("event_msg"),
        payload: z.object({ type: z.literal("task_started"), turn_id: z.string() }),
      })
      await until("the held native turn to be visible to Envoy in the rollout", async () => {
        const text = await readFile(transcript, "utf8")
        return text.slice(0, text.lastIndexOf("\n") + 1).split("\n").some((line) => {
          if (line === "") return false
          const row = Started.safeParse(JSON.parse(line))
          return row.success && row.data.payload.turn_id === earlierTurn
        })
      })
      await role.send({ event: "turn-started", text: holdPrompt })
    }
    const receipts = codexPhaseNewsDirectory(home, threadId)
    if (unbound) {
      await queueCodexRelayDelivery(native.remote, home, threadId, queuedOrdinary, undefined, AbortSignal.timeout(5_000))
      expect(Queued.parse(await native.rpc("thread/queue/list", { threadId })).data).toHaveLength(1)
      expect(waitRequests).toEqual([])
    }
    if (!beforeAdd) {
      await declareWait()
      expect(waiting?.id).toBe(firstWait)
      const declared = (await readCodexPhaseNews({ home, sessionID: threadId, claimToken, generation }, false)).wait
      expect(declared).toMatchObject({ id: firstWait })
      expect(await readFile(join(receipts, "wait-declaration-sequence"), "utf8")).toBe(String(declared?.sequence))
    }
    const inbox = codexInboxDirectory(state, threadId)
    const source = () => ({ home, sessionID: threadId, claimToken, generation })
    if (!unbound) {
      sendOrdinary()
      await until("the real Envoy process to accept the plain Dispatch delivery", () => accepted.length === 1)
      expect(accepted).toEqual([
        expect.objectContaining({ actor: { kind: "session", id: threadId } }),
      ])
    }
    if (acceptCrash) {
      await settled("the Dispatch fixture to commit acceptance and hold its response", acceptCommitted.promise)
      expect(acceptPosts).toEqual([{ key: expect.any(String), body: expect.any(String) }])
      expect(await readPreparedCodexHandoffs(source(), inbox)).toEqual([])
      expect(await Bun.file(adds).exists()).toBe(false)
      await envoy.stop()
      releaseAccept.resolve()
      envoy = await startEnvoy(await queueProbe())
      sendOrdinary()
      await until("the resumed owner to request the stored Dispatch acceptance", () => acceptPosts.length === 2)
      expect(acceptPosts[1]).toEqual(acceptPosts[0])
      expect(accepted).toHaveLength(1)
    }
    let entry: string | undefined
    if (busy && !unbound) {
      entry = await until("the real Envoy delivery to enter the in-turn hook inbox", async () => {
        try {
          const names = await readdir(join(inbox, "waiting"))
          return names.find((name) => name.endsWith(".json"))
        } catch (error) {
          if (!hasErrnoCode(error, "ENOENT")) throw error
          return undefined
        }
      })
      if (variant === "ordinary hook-deferred delivery") {
        expect(await Bun.file(join(inbox, "waiting", entry)).json()).toMatchObject({
          dispatchMessageId: fixtureMessage,
          content: queuedOrdinary,
        })
        expect(await takenBy(inbox, entry)).toBeUndefined()
        const queue = Queued.parse(await native.rpc("thread/queue/list", { threadId }))
        expect(queue.data).toEqual([])
        expect(providerRequests.some((users) => users.at(-1) === queuedOrdinary)).toBe(false)
      }
      expect(hub.published.some(({ subject, payload }) => subject === "_INBOX.managed-ordinary" && payload === "done")).toBe(false)
    }

    let retainedClientId: string | undefined
    let blockedReceipt: string | undefined
    if (beforeAdd || lostReply || failedAdd || acceptCrash) {
      if (entry === undefined) throw new Error("the managed test has no staged inbox entry")
      const handoff = await readManagedCodexHandoff(source(), inbox, entry)
      expect(handoff).toMatchObject({ admission: "prepared", waitId: beforeAdd ? null : firstWait })
      retainedClientId = handoff?.clientId
      if (beforeAdd) expect(handoff).toMatchObject({ declaration: null, waitId: null })
      if (retainedClientId === undefined) throw new Error("the staged handoff has no native ID")
      if (acceptCrash) expect(handoff?.content).toBe(queuedOrdinary)
      if (unsent) {
        blockedReceipt = join(receipts, `${retainedClientId}.json`)
        await mkdir(blockedReceipt, { mode: 0o700 })
      }
      if (beforeAdd) {
        expect(waitRequests).toEqual([])
        await envoy.stop()
        envoy = await startEnvoy(await queueProbe("before"))
        expect(await Bun.file(join(inbox, "waiting", entry)).json()).toMatchObject({
          dispatchMessageId: fixtureMessage, content: queuedOrdinary,
        })
        expect(await readManagedCodexHandoff(source(), inbox, entry)).toEqual(handoff)
      }
    }

    if (cleanup) {
      if (entry === undefined || earlierTurn === undefined) throw new Error("the recovery fixture needs a held turn and its inbox entry")
      const hook = Bun.spawn([process.execPath, hookEntry], {
        cwd: workspace, env: environment, stdin: new TextEncoder().encode(JSON.stringify({
          session_id: threadId, turn_id: earlierTurn, hook_event_name: "PostToolUse", tool_name: "Bash",
        })), stdout: "pipe", stderr: "pipe",
      })
      const [code, output, errors] = await settled("the real hook to take the unresolved handoff", Promise.all([
        hook.exited, new Response(hook.stdout).text(), new Response(hook.stderr).text(),
      ]))
      expect({ code, errors }).toEqual({ code: 0, errors: "" })
      expect(output).toContain(queuedOrdinary)
      expect(await takenBy(inbox, entry)).toBe("hook")
      expect(await recordedTakes(state, threadId)).toEqual(new Set())
      const old = await readCodexPhaseNews({ home, sessionID: threadId, claimToken, generation }, true)
      expect(old.hooks).toEqual([expect.objectContaining({ inbox, entry, hostConfirmed: 0 })])
      await envoy.stop()
      await role.stop()
      generation = 2
      activeSecret = fixtureSecret("resumed")
      await registerRole()
      if (variant === "restart Envoy before lifecycle") {
        envoy = await startEnvoy()
        expect(await takenBy(inbox, entry)).toBe("hook")
      }
      role = await startPhase()
      const restored = Bun.file(join(inbox, "waiting", entry))
      const waitingItem = await restored.json()
      expect(waitingItem).toMatchObject({ dispatchMessageId: fixtureMessage, content: queuedOrdinary })
      if (variant === "restart lifecycle before Envoy") envoy = await startEnvoy()
      expect(await restored.exists()).toBe(true)
      if (variant === "restart Envoy before lifecycle") {
        await envoy.stop()
        envoy = await startEnvoy()
        expect(await restored.exists()).toBe(true)
      }
      await role.send({ event: "probe" })
      expect(await restored.json()).toEqual(waitingItem)
      expect(await recordedTakes(state, threadId)).toEqual(new Set())
      expect(hub.published.some(({ subject, payload }) =>
        subject === "_INBOX.managed-ordinary" && payload === "done",
      )).toBe(false)
      expect(reports).toEqual([])
      const recovered = await readCodexPhaseNews({ home, sessionID: threadId, claimToken, generation }, true)
      expect(recovered.hooks).toEqual([expect.objectContaining({ inbox, entry, hostConfirmed: 0 })])
      return
    }

    if (earlierTurn !== undefined) {
      holdPrompt = undefined
      heldResponse.resolve()
      await completed(earlierTurn)
    }
    if (beforeAdd || lostReply) {
      if (entry === undefined || retainedClientId === undefined) {
        throw new Error("the fixture has no recoverable server take")
      }
      await until("the Envoy fixture to reach the exact queue interruption", () => Bun.file(gate).exists())
      await envoy.stop()
      expect(await takenBy(inbox, entry)).toBe("server")
      expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
      expect(await readManagedCodexHandoff(source(), inbox, entry)).toMatchObject({
        clientId: retainedClientId,
        admission: beforeAdd ? "prepared" : "attempted",
      })
      expect(hub.published.some(({ subject, payload }) =>
        subject === "_INBOX.managed-ordinary" && payload === "done",
      )).toBe(false)
      if (beforeAdd) {
        expect(await Bun.file(adds).exists()).toBe(false)
        expect(Queued.parse(await native.rpc("thread/queue/list", { threadId })).data).toEqual([])
        await declareWait()
        expect(waiting?.id).toBe(firstWait)
      } else {
        expect(await readFile(gate, "utf8")).toBe(retainedClientId)
        expect(await readPreparedCodexHandoffs(source(), inbox)).toEqual([])
      }
      envoy = await startEnvoy(await queueProbe())
      if (lostReply) {
        sendOrdinary()
        await until("the persisted Dispatch attempt to replay as a card", () =>
          envoy.stderr().includes(`Dispatch message ${fixtureMessage} arrives as a card (handled)`),
        )
        expect(accepted).toHaveLength(1)
        expect(hub.published.some(({ subject, payload }) =>
          subject === "_INBOX.managed-ordinary" && payload === "done",
        )).toBe(false)
      }
    }
    if (failedAdd) {
      if (entry === undefined || retainedClientId === undefined) throw new Error("the fixture has no rejected handoff")
      const queueLimit = 100
      const fillers = new Set<string>()
      let capacityTurn: string | undefined
      if (capacity) {
        await until("Envoy to pause before the managed add", () => Bun.file(capacityGate).exists())
        expect(await Bun.file(adds).exists()).toBe(false)
        expect(await takenBy(inbox, entry)).toBe("server")
        capacityTurn = await startTurn(capacityPrompt)
        await until("the second native turn to hold the queue", () =>
          providerRequests.some((users) => users.at(-1) === capacityPrompt),
        )
        const Submission = z.object({ queuedSubmission: z.object({ id: z.string() }) })
        for (let offset = 0; offset < queueLimit; offset += 10) {
          const added = await Promise.all(Array.from({ length: 10 }, async (_, index) => {
            const response = await native.rpc("thread/queue/add", {
              threadId, clientUserMessageId: Bun.randomUUIDv7(),
              input: [{ type: "text", text: `Capacity fixture item ${offset + index}`, text_elements: [] }],
            })
            return Submission.parse(response).queuedSubmission.id
          }))
          for (const id of added) fillers.add(id)
        }
        const FullQueue = z.object({ data: z.array(z.object({ id: z.string(), clientUserMessageId: z.string() })) })
        const full = FullQueue.parse(await native.rpc("thread/queue/list", { threadId, limit: queueLimit }))
        expect(fillers.size).toBe(queueLimit)
        expect(new Set(full.data.map(({ id }) => id))).toEqual(fillers)
        expect(full.data.some(({ clientUserMessageId }) => clientUserMessageId === retainedClientId)).toBe(false)
        envoy.resume()
      }
      await until("Envoy to observe the failed queue attempt", () =>
        envoy.stderr().includes(unsent ? "EISDIR" : "Codex refused the relay delivery"),
      )
      await envoy.stop()
      if (unsent) {
        expect(await Bun.file(adds).exists()).toBe(false)
      } else {
        expect(JSON.parse(await readFile(gate, "utf8"))).toEqual({
          code: -32600,
          message: capacity ? "queue cannot contain more than 100 submissions"
            : "only user input can be added to the user-message queue",
        })
      }
      expect(await takenBy(inbox, entry)).toBe("server")
      expect(await readManagedCodexHandoff(source(), inbox, entry)).toMatchObject({ clientId: retainedClientId })
      const queuedAfterRefusal = Queued.parse(await native.rpc("thread/queue/list", { threadId, limit: queueLimit })).data
      expect(queuedAfterRefusal).toHaveLength(capacity ? queueLimit : 0)
      expect(queuedAfterRefusal.some(({ clientUserMessageId }) => clientUserMessageId === retainedClientId)).toBe(false)
      expect(providerRequests.some((users) => users.at(-1) === queuedOrdinary)).toBe(false)
      expect(await recordedTakes(state, threadId)).toEqual(new Set())
      expect(hub.published.some(({ subject, payload }) =>
        subject === "_INBOX.managed-ordinary" && payload === "done",
      )).toBe(false)
      if (blockedReceipt !== undefined) await rmdir(blockedReceipt)
      if (capacityTurn !== undefined) {
        const toDelete = [...fillers]
        for (let offset = 0; offset < toDelete.length; offset += 10) {
          await Promise.all(toDelete.slice(offset, offset + 10).map(async (queuedSubmissionId) => {
            expect(await native.rpc("thread/queue/delete", { threadId, queuedSubmissionId })).toEqual({ deleted: true })
          }))
        }
        expect(Queued.parse(await native.rpc("thread/queue/list", { threadId })).data).toEqual([])
        releaseCapacityTurn.resolve()
        await completed(capacityTurn)
      }
      envoy = await startEnvoy(await queueProbe())
      sendOrdinary()
    }
    const consumed = await until("the accepted item to be consumed by the actual pinned native thread", () => {
      native.check()
      return managedUserItems(native.frames).find((event) =>
        event.threadId === threadId && event.item.content.some(({ text }) => text === queuedOrdinary),
      )
    })
    if (variant === "ordinary hook-deferred delivery" || unbound) {
      expect(consumed.turnId).not.toBe(earlierTurn)
    }
    await until("the consumed item to reach a pinned provider request", () =>
      providerRequests.some((users) => users.at(-1) === queuedOrdinary),
    )
    await until("the actual consumed native item to appear in the rollout", async () => {
      const lines = await readFile(transcript, "utf8")
      return lines.split("\n").some((line) => line.includes(consumed.item.id) && line.includes(queuedOrdinary))
    })
    const clientId = consumed.item.clientId
    if (clientId == null) throw new Error("the managed ordinary input had no native client ID")
    if (beforeAdd || lostReply || failedAdd || acceptCrash) {
      if (retainedClientId === undefined) throw new Error("the staged handoff has no native ID")
      expect(clientId).toBe(retainedClientId)
    }
    const receipt = JSON.parse(await readFile(join(receipts, `${clientId}.json`), "utf8"))
    expect(receipt).toMatchObject({ threadId })
    expect(receipt).not.toHaveProperty("deliveryKey")
    expect(receipt).not.toHaveProperty("binding")
    if (unbound || beforeAdd) expect(receipt).not.toHaveProperty("prepared")
    else expect(receipt).toMatchObject({ prepared: { target: { kind: "wait", id: firstWait } } })
    await writeFile(
      join(receipts, `${clientId}.consumed.json`),
      `${JSON.stringify({
        ...relayConsumptionWire, threadId, clientId,
        declarationSequence: Number(await readFile(join(receipts, "wait-declaration-sequence"), "utf8")),
      })}\n`,
      { mode: 0o600, flag: "wx" },
    )
    if (beforeAdd || lostReply || failedAdd || acceptCrash) {
      if (lostReply || failedAdd || acceptCrash) {
        await until("the replayed managed relay to settle after exact consumption", () =>
          hub.published.some(({ subject, payload }) =>
            subject === "_INBOX.managed-ordinary" && payload === "done",
          ),
        )
      }
      if (capacity) {
        sendOrdinary(2, "_INBOX.managed-duplicate")
        await until("the duplicate relay to acknowledge the original consumption", () =>
          hub.published.some(({ subject, payload }) =>
            subject === "_INBOX.managed-duplicate" && payload === "done",
          ),
        )
        expect(managedUserItems(native.frames).filter(({ item }) => item.clientId === clientId)).toHaveLength(1)
        expect(accepted).toHaveLength(1)
      }
      const submissions = (await readFile(adds, "utf8")).trim().split("\n").map((line) => JSON.parse(line))
      const original = { clientId, input: [{ type: "text", text: queuedOrdinary, text_elements: [] }] }
      expect(submissions).toEqual(refused ? [{ ...original, sentInput: [] }, original]
        : capacity ? [original, original] : [original])
    }
    expect(reports).toEqual([])
    await role.stop()
    generation = 2
    activeSecret = fixtureSecret("resumed")
    await registerRole()
    await declareWait("replacement CI")
    role = await startPhase()
    await role.send({ event: "probe" })
    await until("the resumed role to report news or reach the replacement's owed read", () =>
      reports.length > 0 || owedWaits.has(replacementWait),
    )
    expect(reports).toEqual([expect.objectContaining({
      claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait,
    })])
    expect(waiting?.id).toBe(replacementWait)
    expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([])
    await role.send({ event: "probe" })
    expect(reports).toHaveLength(1)
    expect(waiting?.id).toBe(replacementWait)
    if (beforeAdd || lostReply || failedAdd || acceptCrash) {
      expect(await recordedTakes(state, threadId)).toEqual(new Set([fixtureMessage]))
    }
  } finally {
    releaseAccept.resolve()
    heldResponse.resolve()
    releaseCapacityTurn.resolve()
    try {
      await Promise.allSettled(stops.reverse().map((stop) => stop()))
    } finally {
      await Promise.all([server.stop(true), hub.stop()])
    }
  }
}

const managedCases = [
  "pending before POST",
  "pending after pre-commit 500",
  "confirmed direct wait",
  "ordinary idle delivery",
  "ordinary hook-deferred delivery",
  "ordinary consumption binds a wait declared after queueing",
  "no-wait handoff survives Envoy restart and interruption before add",
  "lost add reply does not resubmit the same ordinary handoff",
  "committed Dispatch accept recovers its retained body before handoff journaling",
  "definitely unsent receipt failure retries the same native ID",
  "pinned native pre-admission refusal retries the same native ID",
  "pinned native queue capacity refusal retries the same managed ID",
  "zero declaration fence recovers a wait observed by the consuming generation",
  "zero declaration fence does not reuse a stale observation from another generation",
  "restart lifecycle before Envoy",
  "restart Envoy before lifecycle",
] as const satisfies readonly ManagedCase[]

for (const variant of managedCases) {
  test.skipIf(nativeBinary === undefined)(`managed Codex worker lifecycle boundary: ${variant}`, async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const version = Bun.spawn([binary, "--version"], { stdout: "pipe", stderr: "ignore" })
    const [code, text] = await Promise.all([version.exited, new Response(version.stdout).text()])
    expect({ code, version: text.trim() }).toEqual({ code: 0, version: "codex-cli 0.171.0" })
    await checkManagedLifecycle(binary, variant)
  }, 60_000)
}
