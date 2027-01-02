import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import {
  mkdir,
  readdir,
  readFile,
  realpath,
  rmdir,
  stat,
  unlink,
  writeFile,
} from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { TOKEN_PATH } from "@legion/cipher-client/wire"
import { legacyAgentSubject } from "@legion/contracts"
import {
  LegionOwedRequest,
  LegionWaitNewsRequest,
  LegionWaitRequest,
} from "@legion/contracts/legion-api"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { sayingRepeat } from "@legion/envoy-client/host/identity"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { settled, span, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import relayConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption.json"
import observedConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption-zero.json"
import {
  queueCodexRelayDelivery,
  readCodexRelayDelivery,
  readRecoverableCodexRelayDeliveries,
} from "../src/codex/codex-cli"
import { codexInboxDirectory, takeInbox, takenBy } from "../src/codex/codex-inbox"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import {
  codexPhaseNewsDirectory,
  prepareCodexHookNews,
  readCodexPhaseNews,
  readCodexWait,
  readManagedCodexHandoff,
  readPreparedCodexHandoffs,
  releaseCodexHookTake,
} from "../src/legion/codex-phase-news"
import { codexWrites, hookContextRow, TOOL_USE } from "./codex-record-fixture"
import { codexRecordOutage } from "./codex-record-outage"
import { recordedTakes } from "./codex-recorded-takes"
import { neverEnds } from "./codex-role-fixture"
import { FakeNatsServer } from "./fake-nats-server"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const socketPrefix = "cx-relay-"

export function nativeRelayFixture() {
  const nativeBinary = process.env["LEGION_TEST_CODEX"]
  const scratch = temporaryDirectories(socketPrefix, {
    root: socketRoot(
      "the native relay fixture's sockets",
      (root) =>
        socketPathRefusal(join(root, `${socketPrefix}XXXXXX`, "second.sock")) ??
        socketPathRefusal(join(root, `${socketPrefix}XXXXXX`, "codex-envoy-tools-XXXXXX", "sock")),
    ),
  })
  return {
    nativeBinary,
    scratch,
    registerManagedTests<Group extends ManagedRelayGroup>(group: Group): Group {
      for (const variant of managedCases[group]) {
        test.skipIf(nativeBinary === undefined)(
          `managed Codex worker lifecycle boundary: ${variant}`,
          async () => {
            useRowGuard(50_000)
            if (nativeBinary === undefined)
              throw new Error("LEGION_TEST_CODEX must name pinned Codex")
            const binary = resolve(nativeBinary)
            const version = Bun.spawn([binary, "--version"], { stdout: "pipe", stderr: "ignore" })
            const [code, text] = await Promise.all([
              version.exited,
              new Response(version.stdout).text(),
            ])
            expect({ code, version: text.trim() }).toEqual({
              code: 0,
              version: "codex-cli 0.171.0",
            })
            for (const isTakeShown of hookTakeCases.includes(variant) ? [false, true] : [false]) {
              await checkManagedLifecycle(binary, variant, isTakeShown, scratch)
            }
          },
          60_000,
        )
      }
      return group
    },
  }
}

export const modelName = "gpt-5.5"
export const Thread = z.object({
  thread: z.object({ id: z.uuid(), path: z.string(), turns: z.array(z.unknown()) }),
})
export const Frame = z.object({
  id: z.union([z.string(), z.number()]).optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
  error: z.unknown().optional(),
  result: z.unknown().optional(),
})
export const Text = z.object({ type: z.literal("text"), text: z.string() })
export const Queued = z.object({
  data: z.array(z.object({ clientUserMessageId: z.string(), input: z.array(Text) })),
})
export const UserItem = z.object({
  threadId: z.string(),
  turnId: z.string(),
  item: z.object({
    type: z.literal("userMessage"),
    id: z.string(),
    clientId: z.string().nullable(),
    content: z.array(Text),
  }),
})
export const TurnCompleted = z.object({
  threadId: z.string(),
  turn: z.object({ id: z.string(), status: z.string() }),
})
export const ProviderInput = z.object({
  model: z.literal(modelName),
  input: z.array(
    z.object({
      role: z.string().optional(),
      content: z.union([z.string(), z.array(z.object({ text: z.string().optional() }))]).nullish(),
    }),
  ),
})

interface NativeSocket {
  on(event: "open" | "error" | "close", listener: () => void): void
  on(event: "message", listener: (data: Buffer) => void): void
  send(message: string): void
  terminate(): void
}

const NativeWebSocket: new (
  url: string,
  options: { createConnection: () => Socket },
) => NativeSocket = require("ws")

export async function startNativeApp(
  binary: string,
  home: string,
  workspace: string,
  socketPath: string,
) {
  const remote = `unix://${socketPath}`
  const app = Bun.spawn(
    [binary, "app-server", "--listen", remote, "--disable", "plugins", "--disable", "hooks"],
    {
      cwd: workspace,
      env: { CODEX_HOME: home, HOME: home, PATH: process.env["PATH"] ?? "" },
      stdout: "ignore",
      stderr: "pipe",
    },
  )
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
    const wire = new NativeWebSocket("ws://localhost/", {
      createConnection: () => createConnection(socketPath),
    })
    socket = wire
    let opened = false
    wire.on("open", () => {
      opened = true
    })
    wire.on("error", () => {
      socketFailure = new Error("the native fixture's control socket failed")
    })
    wire.on("close", () => {
      socketFailure = new Error("the native fixture's control socket closed")
    })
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

const queuedOrdinary = "A person asks the implementer to recheck the artifact."
const fixtureMessage = "33333333-3333-4333-8333-333333333333"
const firstWait = "managed-fixture-original-wait"
const replacementWait = "managed-fixture-replacement-wait"
const COMES_AGAIN_MS = 200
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

const managedCases = {
  recovery: [
    "pending before POST",
    "pending after pre-commit 500",
    "confirmed direct wait",
    "wait publication commits the predecessor before the fence and rejects a superseded writer",
    "ordinary fallback keeps the returned hook reservation wait",
    "ordinary fallback keeps the returned hook reservation without a wait",
  ],
  fallbackRecovery: [
    "ordinary fallback remains unbound when the hook loses the inbox move",
    "ordinary fallback recovers the server-owned item after the losing hook dies",
    "ordinary fallback preserves the observed wait from a returned zero-fence hook",
    "ordinary idle delivery",
    "ordinary native input keeps a submitted replacement uncertain until exact confirmation",
    "ordinary native input keeps the confirmed wait when a replacement dies before fence publication",
    "ordinary native input keeps its accepted wait when the native fence advances",
  ],
  waitRecovery: [
    "ordinary native input accepted after A settled binds the later wait at consumption",
    "ordinary native input stamped with retired A never selects B during cold recovery",
    "ordinary native input accepted after A expiry is learned from owed binds the later wait",
    "ordinary native input respects A absence despite refusal publishing during owed",
    "ordinary native input respects A absence before a pending successor is refused",
    "ordinary native input respects A absence learned by historical receipt reconciliation",
    "ordinary native input respects A absence with a pending successor before owed",
    "ordinary native input keeps A after an empty terminal owed reply",
  ],
  refusalRecovery: [
    "ordinary native input follows the published predecessor after definitive refusal",
    "ordinary native input sees the replacement after exact owed reconciliation",
    "ordinary native input reports a replacement confirmed before its delivery",
    "ordinary hook-deferred delivery",
    "ordinary consumption binds a wait declared after queueing",
    "zero declaration fence recovers a wait observed by the consuming generation",
    "zero declaration fence does not reuse a stale observation from another generation",
  ],
  admission: [
    "no-wait handoff survives Envoy restart and interruption before add",
    "lost add reply does not resubmit the same ordinary handoff",
    "definitely unsent receipt failure retries the same native ID",
  ],
  accept: [
    "committed Dispatch accept waits out an outage of Dispatch, then recovers its retained body before handoff journaling",
    "a person's Retry of a taken message shows once, as a card",
    "an accept whose answer a kill lost, and that Dispatch then refuses, shows the message once",
  ],
  admissionRestart: [
    "pinned native pre-admission refusal retries the same native ID",
    "pinned native queue capacity refusal retries the same managed ID",
    "restart lifecycle before Envoy",
    "restart Envoy before lifecycle",
  ],
} as const

export type ManagedRelayGroup = keyof typeof managedCases
type ManagedCase = (typeof managedCases)[ManagedRelayGroup][number]

const hookTakeCases: readonly ManagedCase[] = [
  "ordinary fallback keeps the returned hook reservation wait",
  "ordinary fallback keeps the returned hook reservation without a wait",
  "ordinary fallback preserves the observed wait from a returned zero-fence hook",
  "restart lifecycle before Envoy",
  "restart Envoy before lifecycle",
]

async function checkManagedLifecycle(
  binary: string,
  variant: ManagedCase,
  isTakeShown: boolean,
  scratch: TemporaryDirectoryMaker,
): Promise<void> {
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
  const requestsOf = (prompt: string | undefined) =>
    providerRequests.filter((users) => users.at(-1) === prompt).length
  const waitRequests: z.output<typeof LegionWaitRequest>[] = []
  const owedWaits = new Set<string>()
  const zeroOwed: { generation: number; waitId: string | undefined; status: number }[] = []
  const reports: z.output<typeof LegionWaitNewsRequest>[] = []
  const settlementReplies: boolean[] = []
  const accepted: unknown[] = []
  let registrations = 0
  let generation = 1
  let activeSecret = fixtureSecret("claim")
  let threadId = ""
  let waiting: { id: string; waitingOn: string; wakeAt: string } | undefined
  let holdPrompt: string | undefined
  let providerFailure: unknown
  const claimToken = "legion-fixture-managed-codex-implementer"
  const messageRoute = `/api/v1/messages/${fixtureMessage}`
  const acceptRoute = `${messageRoute}/deliveries/1/accept`
  const acceptCrash =
    variant ===
    "committed Dispatch accept waits out an outage of Dispatch, then recovers its retained body before handoff journaling"
  let outage: { readonly kind: "no answer" | 503 | 401; reads: number } | undefined
  const noAnswer = Promise.withResolvers<Response>()
  const unsent = variant === "definitely unsent receipt failure retries the same native ID"
  const refused = variant === "pinned native pre-admission refusal retries the same native ID"
  const capacity = variant === "pinned native queue capacity refusal retries the same managed ID"
  const failedAdd = unsent || refused || capacity
  const retried = variant === "a person's Retry of a taken message shows once, as a card"
  const retryRoute = `/api/v1/messages/${fixtureMessage}/deliveries/2/accept`
  const retryPosts: unknown[] = []
  const lostAccept =
    variant ===
    "an accept whose answer a kill lost, and that Dispatch then refuses, shows the message once"
  const alreadyAccepted = () =>
    Response.json(
      {
        code: "ACCEPT_ALREADY_ACCEPTED",
        error: "attempt 1 of this message was already accepted",
      },
      { status: 409 },
    )
  const staleZero =
    variant === "zero declaration fence does not reuse a stale observation from another generation"
  const zeroRecovery =
    staleZero ||
    variant === "zero declaration fence recovers a wait observed by the consuming generation"
  const observePrompt = "Start the native role's wait observation."
  const observeReply = "Waiting for CI."
  const acceptCommitted = Promise.withResolvers<void>()
  const releaseAccept = Promise.withResolvers<void>()
  const waitPOSTPaused = Promise.withResolvers<void>()
  const releaseWaitPOST = Promise.withResolvers<void>()
  const pausedReplacement =
    variant ===
    "ordinary native input keeps a submitted replacement uncertain until exact confirmation"
  const unpublishedReplacement =
    variant ===
    "ordinary native input keeps the confirmed wait when a replacement dies before fence publication"
  const confirmedReplacement =
    variant === "ordinary native input reports a replacement confirmed before its delivery"
  const terminalOwed =
    variant === "ordinary native input keeps A after an empty terminal owed reply"
  const acceptanceCrossing =
    terminalOwed ||
    variant === "ordinary native input keeps its accepted wait when the native fence advances"
  const consumesRetiredFence =
    variant === "ordinary native input stamped with retired A never selects B during cold recovery"
  const acceptedAfterSettlement =
    variant ===
      "ordinary native input accepted after A settled binds the later wait at consumption" ||
    consumesRetiredFence
  const shiftsDuringOwed =
    variant === "ordinary native input respects A absence despite refusal publishing during owed"
  const pendingBeforeOwed =
    variant === "ordinary native input respects A absence with a pending successor before owed"
  const refusesAfterOwed =
    pendingBeforeOwed ||
    variant === "ordinary native input respects A absence before a pending successor is refused"
  const historicalOwed =
    variant ===
    "ordinary native input respects A absence learned by historical receipt reconciliation"
  const owedRace = shiftsDuringOwed || refusesAfterOwed
  const acceptedAfterExpiry =
    owedRace ||
    historicalOwed ||
    variant ===
      "ordinary native input accepted after A expiry is learned from owed binds the later wait"
  const olderUnresolved = "the earlier unresolved declaration"
  const owedRequested = Promise.withResolvers<void>()
  const releaseOwed = Promise.withResolvers<void>()
  const excessiveWaitRequested = Promise.withResolvers<void>()
  const releaseExcessiveWait = Promise.withResolvers<void>()
  let pauseNextOwed = false
  let replyAsTerminal = false
  let terminalReplies = 0
  const pauseBeforeAdd =
    !consumesRetiredFence && (acceptanceCrossing || acceptedAfterSettlement || acceptedAfterExpiry)
  const refusedAfterOrphan =
    variant === "ordinary native input follows the published predecessor after definitive refusal"
  const reconcileReplacement =
    variant === "ordinary native input sees the replacement after exact owed reconciliation"
  const replacementWaitingOn = "the replacement check"
  const refusedWaitingOn = "the definitively refused check"
  const publicationRace =
    variant ===
    "wait publication commits the predecessor before the fence and rejects a superseded writer"
  const hookWait = variant === "ordinary fallback keeps the returned hook reservation wait"
  const hookNoWait =
    variant === "ordinary fallback keeps the returned hook reservation without a wait"
  const observedHook =
    variant === "ordinary fallback preserves the observed wait from a returned zero-fence hook"
  const returnedHook = hookWait || hookNoWait || observedHook
  const takesInHook = hookTakeCases.includes(variant)
  const nativeWords = takesInHook ? sayingRepeat(queuedOrdinary) : queuedOrdinary
  const abandonedHook =
    variant === "ordinary fallback recovers the server-owned item after the losing hook dies"
  const lostHookMove =
    abandonedHook ||
    variant === "ordinary fallback remains unbound when the hook loses the inbox move"
  const replacementCommitted = Promise.withResolvers<void>()
  const releaseReplacementResponse = Promise.withResolvers<void>()
  let refuseOwedRead = false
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
              return (content ?? []).flatMap(({ text }) => (text === undefined ? [] : [text]))
            })
            providerRequests.push(users)
            const id = `managed_fixture_${providerRequests.length}`
            const isHeldTurn = holdPrompt !== undefined && users.at(-1) === holdPrompt
            const callsTool = takesInHook && isHeldTurn && requestsOf(holdPrompt) === 1
            if (isHeldTurn && !callsTool) await heldResponse.promise
            if (capacity && users.at(-1) === capacityPrompt) await releaseCapacityTurn.promise
            const rows = [
              { type: "response.created", response: { id } },
              {
                type: "response.output_item.done",
                item: callsTool
                  ? {
                      id: `fc_${id}`,
                      type: "function_call",
                      call_id: TOOL_USE,
                      name: "update_plan",
                      arguments: JSON.stringify({
                        plan: [{ step: "Implement the change", status: "in_progress" }],
                      }),
                    }
                  : {
                      id: `msg_${id}`,
                      type: "message",
                      role: "assistant",
                      status: "completed",
                      content: [
                        {
                          type: "output_text",
                          text:
                            (zeroRecovery || observedHook) && users.at(-1) === observePrompt
                              ? observeReply
                              : "Managed fixture turn finished.",
                          annotations: [],
                        },
                      ],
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
            return new Response(
              rows.map((row) => `event: ${row.type}\ndata: ${JSON.stringify(row)}\n\n`).join(""),
              {
                headers: { "content-type": "text/event-stream" },
              },
            )
          } catch (error) {
            providerFailure = error
            return Response.json(
              { error: { message: "managed fixture provider failed" } },
              { status: 400 },
            )
          }
        }
        case "/legion/v1/claims/register":
          return Response.json({
            claimToken,
            tree: "LEGION-208",
            issue: "LEGION-208",
            role: "implementer",
            generation,
            secret: activeSecret,
            promptAgents: [],
          })
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/fixture/pause-before-wait-post":
          waitPOSTPaused.resolve()
          await releaseWaitPOST.promise
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/wait": {
          const body = LegionWaitRequest.parse(await request.json())
          expect(body).toMatchObject({ claimToken, sessionId: threadId, secret: activeSecret })
          waitRequests.push(body)
          if (variant === "pending after pre-commit 500") {
            return Response.json(
              { code: "FACT_APPLY_FAILED", error: "fixture refused before committing" },
              { status: 500 },
            )
          }
          if (historicalOwed && body.waitingOn === olderUnresolved) {
            return Response.json(
              { code: "FACT_APPLY_FAILED", error: "fixture could not prove submission" },
              { status: 500 },
            )
          }
          if (owedRace && Date.parse(body.wakeAt) - Date.now() > 24 * 60 * 60 * 1000) {
            excessiveWaitRequested.resolve()
            if (refusesAfterOwed) await releaseExcessiveWait.promise
            return Response.json(
              {
                code: "WAIT_TOO_FAR",
                error:
                  "wakeAt must be at most 24 hours after the declaration; nothing was recorded",
              },
              { status: 400 },
            )
          }
          if (body.waitingOn === refusedWaitingOn) {
            return Response.json(
              { code: "WAIT_NOT_OPEN_PHASE", error: "fixture refused the later wait" },
              { status: 409 },
            )
          }
          waiting = {
            id:
              generation === 1 && body.waitingOn !== replacementWaitingOn
                ? firstWait
                : replacementWait,
            waitingOn: body.waitingOn,
            wakeAt: body.wakeAt,
          }
          if (reconcileReplacement && waiting.id === replacementWait) {
            replacementCommitted.resolve()
            await releaseReplacementResponse.promise
          }
          return Response.json({ wait: waiting })
        }
        case "/legion/v1/claims/owed":
          if (refuseOwedRead)
            return Response.json(
              { code: "WAIT_READ_FAILED", error: "fixture owed unavailable" },
              { status: 503 },
            )
          if (reconcileReplacement) {
            expect(LegionOwedRequest.parse(await request.json())).toEqual({
              claimToken,
              sessionId: threadId,
              secret: activeSecret,
            })
          }
          if (zeroRecovery || observedHook || acceptedAfterExpiry || terminalOwed) {
            expect(LegionOwedRequest.parse(await request.json())).toEqual({
              claimToken,
              sessionId: threadId,
              secret: activeSecret,
            })
            if (replyAsTerminal) {
              replyAsTerminal = false
              terminalReplies += 1
              return Response.json({ owes: false, work: "" })
            }
            if (pauseNextOwed) {
              pauseNextOwed = false
              owedRequested.resolve()
              await releaseOwed.promise
            }
            if (staleZero && generation === 2) {
              zeroOwed.push({ generation, waitId: undefined, status: 503 })
              return Response.json(
                { code: "OWED_READ_FAILED", error: "fixture refused the current owed read" },
                { status: 503 },
              )
            }
            zeroOwed.push({ generation, waitId: waiting?.id, status: 200 })
          }
          if (waiting !== undefined) owedWaits.add(waiting.id)
          return Response.json({
            owes: true,
            work: "the managed implementation",
            ...(waiting === undefined ? {} : { wait: waiting }),
          })
        case "/legion/v1/claims/task":
          return Response.json({ task: "" })
        case "/legion/v1/claims/wait-news": {
          const news = LegionWaitNewsRequest.parse(await request.json())
          if (acceptedAfterSettlement) {
            expect(news).toEqual({
              claimToken,
              sessionId: threadId,
              secret: activeSecret,
              waitId: news.waitId,
            })
          }
          reports.push(news)
          const ended = waiting?.id === news.waitId
          if (acceptedAfterSettlement) settlementReplies.push(ended)
          if (ended) waiting = undefined
          return Response.json({ ended })
        }
        case "/v1/interests/subscribe":
        case "/v1/roles/set":
        case "/v1/roles/set-if-holder": {
          const body = z
            .object({
              session_id: z.string(),
              topics: z.array(z.string()).optional(),
              dir: z.string().optional(),
            })
            .parse(await request.json())
          expect(body.session_id).toBe(threadId)
          if (path === "/v1/interests/subscribe") registrations += 1
          return Response.json({
            session_id: threadId,
            machine_id: "fixture",
            dir: body.dir ?? workspace,
            topics: body.topics ?? [legacyAgentSubject(threadId)],
            delivery: consumerDelivery(threadId),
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
            message_id: fixtureMessage,
            session_id: threadId,
            attempt: 1,
            body: queuedOrdinary,
            delivery: "steer",
            state: "sent",
            accepted_at: acceptedAt,
            accepted_as: "user_turn",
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
          if (lostAccept && original !== undefined) return alreadyAccepted()
          accepted.push(body)
          if (acceptCrash || lostAccept) {
            acceptCommitted.resolve()
            await releaseAccept.promise
          }
          return Response.json(answer)
        }
        case messageRoute:
          if (outage !== undefined) {
            outage.reads += 1
            if (outage.kind === "no answer") return await noAnswer.promise
            return Response.json(
              { code: "FIXTURE_OUTAGE", error: "Dispatch does not serve this read now" },
              { status: outage.kind },
            )
          }
          return Response.json({
            message: {
              id: fixtureMessage,
              body: queuedOrdinary,
              deliveries: accepted.map(() => ({
                attempt: 1,
                session_id: threadId,
                state: "sent",
                accepted_at: acceptedAt,
              })),
            },
            replies: [],
          })
        case retryRoute: {
          retryPosts.push(await request.json())
          return alreadyAccepted()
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
    await writeFile(marker, JSON.stringify({ threadId, transcriptPath: transcript }), {
      mode: 0o600,
    })
    environment = {
      ...NO_TRANSPILER_CACHE,
      PATH: process.env["PATH"] ?? "",
      HOME: home,
      CODEX_HOME: home,
      PLUGIN_DATA: state,
      XDG_RUNTIME_DIR: root,
      TMPDIR: root,
      LEGION_BOOT_TOKEN_FILE: bootFile,
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
      LEGION_CODEX_QUEUE_REMOTE: queueRemote,
      LEGION_DAEMON_URL: server.url.origin,
      LEGION_GENERATION: String(generation),
      LEGION_ISSUE: "LEGION-208",
      LEGION_ROLE: "implementer",
      LEGION_STALL_RESUME_MS: "60000",
      LEGION_STALL_REMINDER_MS: "60000",
      ENVOY_CONFIG_FILE: envoyConfig,
      ENVOY_NATS_URL: hub.url,
      DISPATCH_TOKEN_BROKER: "1",
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      AGENT_SECRETS_KEY_DIR: home,
    }
    const child = Bun.spawn([process.execPath, roleEntry, "register"], {
      cwd: home,
      env: environment,
      stdout: "ignore",
      stderr: "pipe",
    })
    const [exit, stderr] = await settled(
      "the role to register the native parent",
      Promise.all([child.exited, new Response(child.stderr).text()]),
    )
    expect({ exit, stderr }).toEqual({ exit: 0, stderr: "" })
  }

  async function startPhase() {
    const child = Bun.spawn([process.execPath, roleEntry, "lifecycle", binary], {
      cwd: home,
      env: environment,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const stdout = collected(child.stdout)
    const stderr = collected(child.stderr)
    let total = 0
    const handled = async () => {
      const expected = `ready\n${"handled\n".repeat(total)}`
      await until(
        "the live role to acknowledge the phase frames",
        () => stdout.text() === expected || child.exitCode !== null || child.signalCode !== null,
      )
      if (stdout.text() !== expected) {
        throw new Error(
          `the phase lifecycle returned ${JSON.stringify(stdout.text())}: ${stderr.text()}`,
        )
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

  async function declareWait(
    waitingOn = "CI",
    preload?: string,
    interrupt?: () => Promise<void>,
    wakeAt = new Date(Date.now() + 60_000).toISOString(),
  ) {
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [...(preload === undefined ? [] : ["--preload", preload]), roleEntry],
      cwd: home,
      env: environment,
      stderr: "pipe",
    })
    const client = new Client({ name: "managed-phase-fixture", version: "1" })
    try {
      await client.connect(transport)
      const call = client.callTool({
        name: "legion",
        _meta: { threadId },
        arguments: {
          op: "declare_wait",
          waiting_on: waitingOn,
          wake_at: wakeAt,
        },
      })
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

  async function startEnvoy(preload?: string, starting?: (stderr: () => string) => Promise<void>) {
    const since = registrations
    const priorConnects = hub.connects.length
    const parent = Bun.spawn(
      [
        "/bin/sh",
        "-c",
        'exec 3<&0; "$@" <&3 >/dev/null & child=$!; printf "%s\n" "$child"; wait "$child"',
        "codex-exec-fixture",
        process.execPath,
        ...(preload ? ["--preload", preload] : []),
        channelEntry,
        "--host",
        "codex",
      ],
      {
        cwd: state,
        env: starting === undefined ? environment : { ...environment, ENVOY_HEARTBEAT_MS: "200" },
        stdin: "pipe",
        stdout: "pipe",
        stderr: "pipe",
      },
    )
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
          try {
            process.kill(child, "SIGKILL")
          } catch (error) {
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
      codex_started: started,
      codex_home: home,
      codex_executable: binary,
      cwd: workspace,
      session_id: threadId,
      transcript_path: transcript,
      source: "startup",
    })
    await starting?.(stderr.text)
    await until("the real Envoy process to subscribe and register the pinned thread", () => {
      if (parent.exitCode !== null) throw new Error(stderr.text())
      return registrations > since && hub.openSubscribers(deliverSubject(threadId)).length === 1
    })
    expect(hub.connects.slice(priorConnects)).toContainEqual(
      expect.objectContaining({
        auth_token: brokerToken,
        sig: expect.stringMatching(/\S+/),
      }),
    )
    return envoy
  }

  const stillReading = "refused:startup_deferral"
  const repliesOn = (reply: string, from: number) =>
    hub.published
      .slice(from)
      .filter(({ subject }) => subject === reply)
      .map(({ payload }) => payload)
  let repliesFrom = 0
  function sendOrdinary(seq = 1, reply = "_INBOX.managed-ordinary", attempt = 1): void {
    if (reply === "_INBOX.managed-ordinary") repliesFrom = hub.published.length
    const since = repliesFrom
    const event = attempt === 1 ? "fixture-managed-ordinary" : `fixture-managed-retry-${attempt}`
    const key = `agent.${threadId}.${fixtureMessage}:steer`
    const words = acceptCrash
      ? "The relay preview has different words from the accepted body."
      : queuedOrdinary
    const subject = legacyAgentSubject(threadId)
    const actor = { kind: "user", id: "fixture-person" }
    const at = new Date()
    const frame = {
      subject,
      seq,
      reply,
      storedAt: at.toISOString(),
      payload: JSON.stringify({
        event_id: event,
        source: "dispatch",
        source_event_id: attempt === 1 ? fixtureMessage : event,
        topic: subject,
        dedupe_key: attempt === 1 ? key : `${key}:${attempt}`,
        issued_at: at.getTime(),
        payload_summary: words,
        trace_id: event,
        payload: JSON.stringify({
          event: {
            type: "message.created",
            actor,
            issue_key: null,
            payload: {
              author: actor,
              body: words,
              created_at: at.toISOString(),
              deliveries: [],
              id: fixtureMessage,
              in_reply_to: null,
              issue_key: null,
              target: `session:${threadId}`,
            },
          },
          delivery: { attempt, mode: "steer" },
        }),
      }),
    }
    const deliver = (delivered: number): void => {
      const from = hub.published.length
      hub.deliverRelay(threadId, { ...frame, delivered })
      const answered = () =>
        repliesOn(reply, from).some((payload) => payload === "nak" || payload === "done")
      void hub.until(answered).then(async () => {
        const comesAgain = acceptCrash ? "nak" : stillReading
        if (acceptCrash) await Bun.sleep(COMES_AGAIN_MS)
        if (repliesFrom === since && repliesOn(reply, from).includes(comesAgain))
          deliver(delivered + 1)
      })
    }
    deliver(1)
  }

  try {
    await writeFile(
      envoyConfig,
      JSON.stringify({
        envoy: { url: server.url.origin },
        dispatch: { serverUrl: server.url.origin },
      }),
    )
    await writeFile(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(modelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[model_providers.fixture]",
        'name = "fixture"',
        `base_url = ${JSON.stringify(`${server.url.origin}/v1`)}`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        "request_max_retries = 0",
        "stream_max_retries = 0",
      ].join("\n"),
      { mode: 0o600 },
    )
    const native = await startNativeApp(binary, home, workspace, join(root, "first.sock"))
    stops.push(native.close)
    queueRemote = native.remote
    const { thread } = Thread.parse(await native.rpc("thread/start", { cwd: workspace }))
    threadId = thread.id
    transcript = thread.path
    const startTurn = async (text: string) =>
      z.object({ turn: z.object({ id: z.string() }) }).parse(
        await native.rpc("turn/start", {
          threadId,
          input: [{ type: "text", text, text_elements: [] }],
        }),
      ).turn.id
    const completed = (id: string) =>
      until("the real native turn to complete", () => {
        native.check()
        if (providerFailure !== undefined) throw providerFailure
        return native.frames.some(({ method, params }) => {
          if (method !== "turn/completed") return false
          const result = TurnCompleted.parse(params)
          return (
            result.threadId === threadId &&
            result.turn.id === id &&
            result.turn.status === "completed"
          )
        })
      })
    await completed(await startTurn("Materialize this managed role's native transcript."))
    await registerRole()
    let role = await startPhase()

    const postWait = async (waitingOn: string, id: string) => {
      const response = await fetch(new URL("/legion/v1/claims/wait", server.url), {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({
          claimToken,
          sessionId: threadId,
          secret: activeSecret,
          waitingOn,
          wakeAt: new Date(Date.now() + 300_000).toISOString(),
        }),
      })
      expect(response.status).toBe(200)
      expect(await response.json()).toMatchObject({ wait: { id } })
    }
    if (zeroRecovery || observedHook) {
      const stateFile = join(home, `phase-${threadId}.json`)
      const receipts = codexPhaseNewsDirectory(home, threadId)
      const source = () => ({
        home,
        sessionID: threadId,
        claimToken,
        generation,
        retryLockedUntil: neverEnds,
      })
      await postWait("the out-of-band CI check", firstWait)
      const observationTurn = await startTurn(observePrompt)
      await role.send({ event: "turn-started", text: observePrompt })
      await completed(observationTurn)
      await role.send({
        event: "turn-ended",
        turnId: observationTurn,
        lastAssistantText: observeReply,
      })
      await until("the authenticated live lifecycle to persist its owed wait", async () => {
        try {
          return (
            z.object({ waitId: z.string().optional() }).parse(await Bun.file(stateFile).json())
              .waitId === firstWait
          )
        } catch (error) {
          if (!hasErrnoCode(error, "ENOENT")) throw error
          return false
        }
      })
      expect(zeroOwed).toContainEqual({ generation: 1, waitId: firstWait, status: 200 })
      expect((await readCodexPhaseNews(source(), false)).wait).toBeNull()
      expect(await Bun.file(join(receipts, "wait-declaration-sequence")).exists()).toBe(false)
    }

    if (zeroRecovery) {
      const stateFile = join(home, `phase-${threadId}.json`)
      const receipts = codexPhaseNewsDirectory(home, threadId)
      const source = () => ({
        home,
        sessionID: threadId,
        claimToken,
        generation,
        retryLockedUntil: neverEnds,
      })
      if (staleZero) {
        await role.stop()
        const originalOwner = {
          claimToken,
          sessionId: threadId,
          secret: activeSecret,
          waitId: firstWait,
        }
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
      const consumed = await until(
        "pinned Codex to consume the managed input on the same parent",
        () => {
          native.check()
          return managedUserItems(native.frames).find(
            (event) =>
              event.threadId === threadId &&
              event.item.content.some(({ text }) => text === queuedOrdinary),
          )
        },
      )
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
      const rightfulObservation = zeroOwed.find(
        (read) => read.generation === generation && read.waitId === firstWait,
      )
      expect(rightfulObservation !== undefined).toBe(!staleZero)
      const observedMark = join(receipts, `observed-wait-${generation}`)
      expect(await readFile(observedMark, "utf8")).toBe(staleZero ? "" : firstWait)
      expect((await stat(observedMark)).mode & 0o777).toBe(0o600)
      if (staleZero)
        expect(await readFile(join(receipts, "observed-wait-1"), "utf8")).toBe(firstWait)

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
      await until(
        "the restarted lifecycle to read the replacement wait as a separate obligation",
        () =>
          zeroOwed.some(
            (read) => read.generation === generation && read.waitId === replacementWait,
          ),
      )
      const recovered = staleZero
        ? []
        : [{ claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }]
      expect(reports).toEqual(recovered)
      expect(waiting?.id).toBe(replacementWait)
      expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([])
      await role.send({ event: "probe" })
      expect(reports).toEqual(recovered)
      return
    }

    if (
      pausedReplacement ||
      unpublishedReplacement ||
      confirmedReplacement ||
      acceptanceCrossing ||
      refusedAfterOrphan ||
      reconcileReplacement ||
      publicationRace ||
      acceptedAfterSettlement ||
      acceptedAfterExpiry
    ) {
      const receipts = codexPhaseNewsDirectory(home, threadId)
      const source = () => ({
        home,
        sessionID: threadId,
        claimToken,
        generation,
        retryLockedUntil: neverEnds,
      })
      let historicalClientId: string | undefined
      let historicalSequence: number | undefined
      if (historicalOwed) {
        await expect(declareWait(olderUnresolved)).rejects.toThrow(
          "fixture could not prove submission",
        )
        const prior = (await readCodexPhaseNews(source(), false)).wait
        if (prior === null || prior.id !== null || prior.refused !== 0) {
          throw new Error("the old wait does not have an unresolved published declaration")
        }
        historicalSequence = prior.sequence
        const publication = Number(
          await readFile(join(receipts, "wait-declaration-sequence"), "utf8"),
        )
        expect(publication).toBe(historicalSequence)
        const earlierNews = "An earlier native input is pinned to the unresolved declaration."
        await queueCodexRelayDelivery(
          native.remote,
          home,
          threadId,
          earlierNews,
          undefined,
          AbortSignal.timeout(5_000),
        )
        const consumed = await until(
          "the pinned native parent to consume the earlier input",
          () => {
            native.check()
            return managedUserItems(native.frames).find(
              ({ threadId: owner, item }) =>
                owner === threadId && item.content.some(({ text }) => text === earlierNews),
            )
          },
        )
        historicalClientId = consumed.item.clientId ?? undefined
        if (historicalClientId === undefined)
          throw new Error("the older parent input has no client ID")
        await writeFile(
          join(receipts, `${historicalClientId}.consumed.json`),
          JSON.stringify({
            threadId,
            clientId: historicalClientId,
            declarationSequence: publication,
          }),
          { mode: 0o600, flag: "wx" },
        )
        await completed(consumed.turnId)
      }
      const first = await declareWait("the original check")
      expect(first.content).toEqual([{ type: "text", text: expect.stringContaining(firstWait) }])
      await role.send(historicalOwed ? { event: "turn-started" } : { event: "probe" })
      const firstDeclaration = (await readCodexPhaseNews(source(), false)).wait
      if (firstDeclaration?.id !== firstWait)
        throw new Error("the original wait is not durably confirmed")
      const confirmedWire = historicalOwed
        ? String(firstDeclaration.sequence)
        : await readFile(
            new URL(
              "../../contracts/fixtures/codex-phase/wait-declaration-sequence",
              import.meta.url,
            ),
            "utf8",
          )
      expect(await readFile(join(receipts, "wait-declaration-sequence"), "utf8")).toBe(
        confirmedWire,
      )
      expect(waiting?.id).toBe(firstWait)
      if (acceptedAfterSettlement) {
        const news = "The original check has returned its result."
        const newsTurn = await startTurn(news)
        expect(await completed(newsTurn)).toBe(true)
        await role.send(
          { event: "turn-started", text: news },
          {
            event: "turn-ended",
            turnId: newsTurn,
            lastAssistantText: "I have the original check's result.",
          },
        )
        expect(reports.splice(0)).toEqual([
          {
            claimToken,
            sessionId: threadId,
            secret: activeSecret,
            waitId: firstWait,
          },
        ])
        expect(settlementReplies.splice(0)).toEqual([true])
        expect(waiting).toBeUndefined()
        expect(accepted).toEqual([])
      }

      const finishWaitingTurn = async (prompt: string) => {
        const id = await startTurn(prompt)
        await role.send({ event: "turn-started" })
        await completed(id)
        await role.send({ event: "turn-ended", turnId: id, lastAssistantText: "Waiting for CI." })
      }
      if (terminalOwed) {
        await finishWaitingTurn("Observe the active wait before an empty reply.")
        expect(zeroOwed).toContainEqual({ generation, waitId: firstWait, status: 200 })
        replyAsTerminal = true
        await finishWaitingTurn("Check the retained session's empty owed reply.")
        expect(terminalReplies).toBe(1)
        expect(waiting?.id).toBe(firstWait)
        expect(reports).toEqual([])
      }
      if (acceptedAfterExpiry) {
        if (!historicalOwed) {
          await finishWaitingTurn("Observe the outstanding check without delivering any news.")
          expect(zeroOwed).toContainEqual({ generation, waitId: firstWait, status: 200 })
        }
        expect(reports).toEqual([])
        const observationsBeforeExpiry = zeroOwed.length
        // The fixture daemon's wait timer ended A. Only the authenticated owed answer conveys that absence.
        waiting = undefined
        if (historicalOwed) {
          await role.send({ event: "probe" })
          if (historicalClientId === undefined) throw new Error("the historical receipt is missing")
          expect(await readCodexRelayDelivery(home, threadId, historicalClientId)).toMatchObject({
            consumed: true,
            binding: { target: { kind: "declaration", sequence: historicalSequence } },
          })
        } else if (owedRace) {
          function declareExcessiveWait() {
            const promise = declareWait(
              "a check past the daemon's limit",
              undefined,
              undefined,
              new Date(Date.now() + 25 * 60 * 60 * 1000).toISOString(),
            )
            void promise.then(undefined, () => undefined)
            return promise
          }
          try {
            const earlyDeclaration = pendingBeforeOwed ? declareExcessiveWait() : undefined
            if (earlyDeclaration !== undefined) {
              await settled(
                "the successor to publish before the reminder starts owed",
                excessiveWaitRequested.promise,
              )
              expect((await readCodexPhaseNews(source(), false)).wait).toMatchObject({
                id: null,
                refused: 0,
              })
            }
            pauseNextOwed = true
            const refresh = finishWaitingTurn(
              "Hold the authenticated expiry read while a successor can refuse.",
            )
            void refresh.catch(() => undefined)
            await settled(
              "the phase reminder to start its authoritative owed read",
              owedRequested.promise,
            )
            const declaration = earlyDeclaration ?? declareExcessiveWait()
            await settled(
              "the too-far wait to reach the authenticated POST",
              excessiveWaitRequested.promise,
            )
            const introduced = Number(
              await readFile(join(receipts, "wait-declaration-sequence"), "utf8"),
            )
            expect(introduced).toBeGreaterThan(firstDeclaration.sequence)
            if (!refusesAfterOwed) await expect(declaration).rejects.toThrow("at most 24 hours")
            expect(await readCodexWait(source(), introduced)).toMatchObject({
              id: null,
              refused: refusesAfterOwed ? 0 : 1,
            })
            releaseOwed.resolve()
            await refresh
            releaseExcessiveWait.resolve()
            if (refusesAfterOwed) await expect(declaration).rejects.toThrow("at most 24 hours")
            expect(await readCodexWait(source(), introduced)).toMatchObject({
              id: null,
              refused: 1,
            })
          } finally {
            releaseOwed.resolve()
            releaseExcessiveWait.resolve()
          }
        } else {
          await finishWaitingTurn("Refresh the outstanding check after the daemon's timer fires.")
        }
        expect(zeroOwed.slice(observationsBeforeExpiry)).toContainEqual({
          generation,
          waitId: undefined,
          status: 200,
        })
        expect(reports).toEqual([])
        expect(accepted).toEqual([])
      }

      let replacement: ReturnType<typeof declareWait> | undefined
      let symbolic: number | undefined
      let refusalSequence: number | undefined
      let capturedClientId: string | undefined
      const fence = join(receipts, "wait-declaration-sequence")
      async function insertUnpublishedWait(
        waitingOn: string,
        expectedFence: number,
        wakeAt?: string,
      ) {
        const gate = join(root, `replacement-inserted-${crypto.randomUUID()}`)
        const preload = `${gate}.ts`
        await writeFile(
          preload,
          `
import { Database } from "bun:sqlite"
import { writeFileSync } from "node:fs"
const query = Database.prototype.query
Database.prototype.query = function (sql, ...arguments_) {
  const statement = query.call(this, sql, ...arguments_)
  if (!sql.includes("INSERT INTO phase_input (claim_token, generation, waiting_on, wake_at)")) return statement
  return new Proxy(statement, {
    get(target, property, receiver) {
      if (property !== "get") return Reflect.get(target, property, receiver)
      return (...bindings) => {
        const row = target.get(...bindings)
        writeFileSync(${JSON.stringify(gate)}, JSON.stringify(row), { mode: 0o600 })
        process.kill(process.pid, "SIGSTOP")
        return row
      }
    },
  })
}
`,
        )
        let orphanSequence: number | undefined
        await expect(
          declareWait(
            waitingOn,
            preload,
            async () => {
              await until("the real replacement row to be inserted before fence publication", () =>
                Bun.file(gate).exists(),
              )
              const inserted = z.object({ sequence: z.number() }).parse(await Bun.file(gate).json())
              orphanSequence = inserted.sequence
              expect(await readCodexWait(source(), inserted.sequence)).toMatchObject({
                sequence: inserted.sequence,
                id: null,
                waitingOn,
              })
              expect(inserted.sequence).toBeGreaterThan(expectedFence)
              expect(Number(await readFile(fence, "utf8"))).toBe(expectedFence)
            },
            wakeAt,
          ),
        ).rejects.toThrow("Connection closed")
        if (orphanSequence === undefined) throw new Error("the unpublished wait was not observed")
        return orphanSequence
      }
      try {
        if (publicationRace) {
          const gate = join(root, "predecessor-committed")
          const preload = `${gate}.ts`
          await writeFile(
            preload,
            `
import { Database } from "bun:sqlite"
import { readFileSync, writeFileSync } from "node:fs"
const exec = Database.prototype.exec
let parked = false
Database.prototype.exec = function (sql, ...args) {
  const result = exec.call(this, sql, ...args)
  if (sql === "COMMIT" && !parked) {
    parked = true
    const link = this.query("SELECT sequence, predecessor FROM wait_publication ORDER BY sequence DESC LIMIT 1").get()
    writeFileSync(${JSON.stringify(gate)}, JSON.stringify({
      link, fence: readFileSync(${JSON.stringify(fence)}, "utf8"), pid: process.pid,
    }), { mode: 0o600 })
    process.kill(process.pid, "SIGSTOP")
  }
  return result
}
`,
          )
          const loser = declareWait("the superseded check", preload)
          void loser.catch(() => undefined)
          const parked = await until(
            "the predecessor commit to finish before the fence write",
            async () => {
              if (!(await Bun.file(gate).exists())) return undefined
              return z
                .object({
                  pid: z.number().int().positive(),
                  fence: z.string(),
                  link: z.object({ sequence: z.number(), predecessor: z.number() }),
                })
                .parse(await Bun.file(gate).json())
            },
          )
          try {
            expect(parked.link.predecessor).toBe(firstDeclaration.sequence)
            expect(parked.fence).toBe(confirmedWire)
            expect(waitRequests.map(({ waitingOn }) => waitingOn)).toEqual(["the original check"])
            const winner = await declareWait(replacementWaitingOn)
            expect(winner.content).toEqual([
              { type: "text", text: expect.stringContaining(replacementWait) },
            ])
            expect(Number(await readFile(fence, "utf8"))).toBeGreaterThan(parked.link.sequence)
          } finally {
            process.kill(parked.pid, "SIGCONT")
          }
          await expect(loser).rejects.toThrow("has been superseded")
          expect(waitRequests.map(({ waitingOn }) => waitingOn)).toEqual([
            "the original check",
            replacementWaitingOn,
          ])
          expect((await readCodexPhaseNews(source(), false)).wait?.id).toBe(replacementWait)
          return
        }
        if (pausedReplacement) {
          const preload = join(root, "hold-replacement-before-POST.ts")
          await writeFile(
            preload,
            `
const fetch = globalThis.fetch
globalThis.fetch = async (url, options) => {
  if (String(url).endsWith("/legion/v1/claims/wait")) {
    const gate = await fetch(${JSON.stringify(`${server.url.origin}/fixture/pause-before-wait-post`)})
    if (!gate.ok) throw new Error("the pre-POST gate refused the declaration")
  }
  return fetch(url, options)
}
`,
          )
          replacement = declareWait(replacementWaitingOn, preload)
          void replacement.catch(() => undefined)
          await settled(
            "the role to finish private insertion before entering the replacement POST",
            waitPOSTPaused.promise,
          )
          const pending = (await readCodexPhaseNews(source(), false)).wait
          if (pending === null) throw new Error("the published replacement is missing")
          expect(pending).toMatchObject({ id: null, waitingOn: replacementWaitingOn })
          expect(pending.sequence).toBeGreaterThan(firstDeclaration.sequence)
          symbolic = pending.sequence
          expect(Number(await readFile(fence, "utf8"))).toBe(pending.sequence)
          expect(waitRequests.map(({ waitingOn }) => waitingOn)).toEqual(["the original check"])
          expect(waiting?.id).toBe(firstWait)
        } else if (unpublishedReplacement || refusedAfterOrphan) {
          const orphanSequence = await insertUnpublishedWait(
            replacementWaitingOn,
            firstDeclaration.sequence,
          )
          expect(waitRequests.map(({ waitingOn }) => waitingOn)).toEqual(["the original check"])
          if (refusedAfterOrphan) {
            await expect(declareWait(refusedWaitingOn)).rejects.toThrow(
              "fixture refused the later wait",
            )
            refusalSequence = Number(await readFile(fence, "utf8"))
            expect(refusalSequence).toBeGreaterThan(orphanSequence)
            expect((await readCodexPhaseNews(source(), false)).wait?.id).toBe(firstWait)
          }
        } else if (reconcileReplacement) {
          await expect(
            declareWait(replacementWaitingOn, undefined, async () => {
              await settled(
                "the daemon to commit the replacement without returning its reply",
                replacementCommitted.promise,
              )
              const pending = (await readCodexPhaseNews(source(), false)).wait
              if (pending === null) throw new Error("the published replacement is missing")
              expect(pending).toMatchObject({ id: null, waitingOn: replacementWaitingOn })
              symbolic = pending.sequence
              expect(Number(await readFile(fence, "utf8"))).toBe(pending.sequence)
            }),
          ).rejects.toThrow("Connection closed")
          releaseReplacementResponse.resolve()
          const submitted = waitRequests.at(-1)
          if (symbolic === undefined || submitted?.waitingOn !== replacementWaitingOn) {
            throw new Error("the replacement POST was not observed")
          }
          const orphan = await insertUnpublishedWait(
            submitted.waitingOn,
            symbolic,
            submitted.wakeAt,
          )
          expect(await readCodexWait(source(), orphan)).toMatchObject({
            id: null,
            waitingOn: submitted.waitingOn,
            wakeAt: submitted.wakeAt,
          })
          expect(waitRequests.map(({ waitingOn }) => waitingOn)).toEqual([
            "the original check",
            replacementWaitingOn,
          ])
          await role.send(
            { event: "turn-started" },
            { event: "turn-ended", lastAssistantText: "Waiting for the replacement check." },
          )
          expect(owedWaits.has(replacementWait)).toBe(true)
          expect((await readCodexPhaseNews(source(), false)).wait).toMatchObject({
            sequence: symbolic,
            id: replacementWait,
          })
        } else if (confirmedReplacement) {
          const next = await declareWait(replacementWaitingOn)
          expect(next.content).toEqual([
            { type: "text", text: expect.stringContaining(replacementWait) },
          ])
          expect((await readCodexPhaseNews(source(), false)).wait).toMatchObject({
            id: replacementWait,
          })
          expect(waiting?.id).toBe(replacementWait)
        }

        let preload: string | undefined
        const acceptanceGate = join(root, "accepted-before-native-add")
        if (pauseBeforeAdd) {
          preload = join(root, "hold-after-ordinary-acceptance.ts")
          await writeFile(
            preload,
            `
import { writeFileSync } from "node:fs"
const Ws = require("ws")
const send = Ws.prototype.send
Ws.prototype.send = function (data, ...args) {
  if (this.url === "ws://localhost/" && typeof data === "string" && JSON.parse(data).method === "initialized") {
    writeFileSync(${JSON.stringify(acceptanceGate)}, "paused")
    process.kill(process.pid, "SIGSTOP")
  }
  return send.call(this, data, ...args)
}
`,
          )
        }
        const envoy = await startEnvoy(preload)
        holdPrompt = queuedOrdinary
        if (consumesRetiredFence) {
          await queueCodexRelayDelivery(
            native.remote,
            home,
            threadId,
            queuedOrdinary,
            undefined,
            AbortSignal.timeout(5_000),
          )
        } else {
          sendOrdinary()
          await until(
            "the real Envoy process to accept the ordinary Dispatch delivery",
            () => accepted.length === 1,
          )
        }
        if (pauseBeforeAdd) {
          await until("the accepted handoff to pause before native submission", () =>
            Bun.file(acceptanceGate).exists(),
          )
          const inbox = codexInboxDirectory(state, threadId)
          const [acceptedA] = await readPreparedCodexHandoffs(source(), inbox)
          if (acceptanceCrossing) {
            expect(acceptedA).toMatchObject({
              waitId: firstWait,
              declaration: firstDeclaration.sequence,
            })
          }
          if (acceptedA === undefined) throw new Error("the accepted managed handoff is missing")
          capturedClientId = acceptedA.clientId
          if (acceptedAfterSettlement || acceptedAfterExpiry) expect(waiting).toBeUndefined()
          const next = await declareWait(replacementWaitingOn)
          expect(next.content).toEqual([
            { type: "text", text: expect.stringContaining(replacementWait) },
          ])
          const confirmedB = (await readCodexPhaseNews(source(), false)).wait
          expect(confirmedB?.id).toBe(replacementWait)
          expect(await readFile(fence, "utf8")).toBe(String(confirmedB?.sequence))
          expect(await readPreparedCodexHandoffs(source(), inbox)).toEqual([acceptedA])
          envoy.resume()
        }
        const consumed = await until(
          "the pinned native parent to consume the accepted input",
          () => {
            native.check()
            return managedUserItems(native.frames).find(
              ({ threadId: owner, item }) =>
                owner === threadId && item.content.some(({ text }) => text === queuedOrdinary),
            )
          },
        )
        await until("the consuming native turn to enter the pinned provider", () =>
          providerRequests.some((users) => users.at(-1) === queuedOrdinary),
        )
        const clientId = consumed.item.clientId
        if (clientId == null) throw new Error("the accepted native input has no client ID")
        const receipt = await readCodexRelayDelivery(home, threadId, clientId)
        expect(receipt).toMatchObject({
          clientId,
          consumed: false,
          binding: undefined,
          deliveryKey: undefined,
        })
        if (!acceptedAfterSettlement && !acceptedAfterExpiry)
          expect(receipt?.prepared).toMatchObject({ claimToken, generation })
        const standingAtConsumption = consumesRetiredFence
          ? undefined
          : confirmedReplacement || pauseBeforeAdd || reconcileReplacement
            ? replacementWait
            : firstWait
        expect(waiting?.id).toBe(standingAtConsumption)
        if (consumesRetiredFence) expect(receipt?.prepared).toBeUndefined()
        if (capturedClientId !== undefined) {
          expect(clientId).toBe(capturedClientId)
          if (acceptanceCrossing)
            expect(receipt?.prepared?.target).toEqual({ kind: "wait", id: firstWait })
        }
        if (pausedReplacement) {
          if (symbolic === undefined)
            throw new Error("the consumed replacement has no published sequence")
          expect(receipt?.prepared?.target).toEqual({ kind: "declaration", sequence: symbolic })
        }
        if (refusedAfterOrphan) {
          expect(receipt?.prepared?.target).toEqual({ kind: "wait", id: firstWait })
        }

        // Copy the production fence at actual native parent consumption, before the sidecar handles the input.
        const publicationAtConsumption = await readFile(
          join(receipts, "wait-declaration-sequence"),
          "utf8",
        )
        const sequence = Number(publicationAtConsumption)
        expect(Number.isSafeInteger(sequence) && sequence > 0).toBe(true)
        const marker = { threadId, clientId, declarationSequence: sequence }
        await writeFile(join(receipts, `${clientId}.consumed.json`), JSON.stringify(marker), {
          mode: 0o600,
          flag: "wx",
        })
        await role.stop()
        await envoy.stop()
        expect(reports).toEqual([])

        if (replacement !== undefined) {
          owedWaits.clear()
          role = await startPhase()
          await role.send({ event: "probe" })
          expect(owedWaits.has(firstWait)).toBe(true)
          refuseOwedRead = true
          await role.send({ event: "probe" })
          expect(reports).toEqual([])
          expect(waiting?.id).toBe(firstWait)
          expect(await readCodexRelayDelivery(home, threadId, clientId)).toMatchObject({
            binding: { target: { kind: "declaration", sequence: symbolic } },
          })
          await role.stop()
          refuseOwedRead = false
          releaseWaitPOST.resolve()
          const next = await settled("the paused replacement to commit", replacement)
          expect(next.content).toEqual([
            { type: "text", text: expect.stringContaining(replacementWait) },
          ])
        }
        if (consumesRetiredFence) {
          expect(sequence).toBe(firstDeclaration.sequence)
          // Discard the reminder cache so a durable retirement is the only proof that can suppress A.
          await unlink(join(home, `phase-${threadId}.json`))
          await declareWait(replacementWaitingOn)
        }
        const confirmed = (await readCodexPhaseNews(source(), false)).wait
        const expectedWait =
          unpublishedReplacement || acceptanceCrossing || refusedAfterOrphan
            ? firstWait
            : replacementWait
        const standingAtRestart =
          unpublishedReplacement || refusedAfterOrphan ? firstWait : replacementWait
        const expectedSequence = consumesRetiredFence
          ? firstDeclaration.sequence
          : (refusalSequence ?? confirmed?.sequence)
        if (expectedSequence === undefined)
          throw new Error("the captured publication has no sequence")
        expect(waiting?.id).toBe(standingAtRestart)
        holdPrompt = undefined
        heldResponse.resolve()
        await completed(consumed.turnId)
        generation += 1
        activeSecret = fixtureSecret("resumed")
        await registerRole()
        owedWaits.clear()
        role = await startPhase()
        await role.send({ event: "probe" })
        await until(
          "the cold lifecycle to process the input or read the standing wait",
          () => reports.length > 0 || owedWaits.has(standingAtRestart),
        )
        const expectedReports = consumesRetiredFence
          ? []
          : [
              {
                claimToken,
                sessionId: threadId,
                secret: activeSecret,
                waitId: expectedWait,
              },
            ]
        expect(reports).toEqual(expectedReports)
        expect(waiting?.id).toBe(
          acceptanceCrossing || consumesRetiredFence ? replacementWait : undefined,
        )
        if (acceptedAfterSettlement)
          expect(settlementReplies).toEqual(consumesRetiredFence ? [] : [true])
        if (acceptedAfterSettlement || acceptedAfterExpiry)
          expect(receipt?.prepared).toBeUndefined()
        expect(sequence).toBe(expectedSequence)
        if (unpublishedReplacement) expect(publicationAtConsumption).toBe(confirmedWire)
        const remaining = await readRecoverableCodexRelayDeliveries(home, threadId)
        expect(remaining.map(({ clientId }) => clientId)).toEqual(
          historicalClientId === undefined ? [] : [historicalClientId],
        )
        await role.send({ event: "probe" })
        expect(reports).toEqual(expectedReports)
        return
      } finally {
        releaseWaitPOST.resolve()
        releaseReplacementResponse.resolve()
        await replacement?.catch(() => undefined)
      }
    }

    if (
      variant === "pending before POST" ||
      variant === "pending after pre-commit 500" ||
      variant === "confirmed direct wait"
    ) {
      if (variant === "pending before POST") {
        const gate = join(root, "before-wait-post")
        const preload = join(root, "hold-wait-post.ts")
        await writeFile(
          preload,
          `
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
`,
        )
        await expect(
          declareWait("CI", preload, async () => {
            await until("the authenticated MCP role to stop before its wait POST", () =>
              Bun.file(gate).exists(),
            )
          }),
        ).rejects.toThrow("Connection closed")
        expect(waitRequests).toEqual([])
      } else if (variant === "pending after pre-commit 500") {
        await expect(declareWait()).rejects.toThrow("fixture refused before committing")
        expect(waitRequests).toHaveLength(1)
      } else {
        const answer = await declareWait()
        expect(answer.content).toEqual([{ type: "text", text: expect.stringContaining(firstWait) }])
      }
      const confirmed = variant === "confirmed direct wait"
      const journal = await readCodexPhaseNews(
        { home, sessionID: threadId, claimToken, generation, retryLockedUntil: neverEnds },
        false,
      )
      expect(journal.wait).toMatchObject({ id: confirmed ? firstWait : null, waitingOn: "CI" })
      expect(waiting?.id).toBe(confirmed ? firstWait : undefined)
      await role.stop()
      generation = 2
      activeSecret = fixtureSecret("resumed")
      await registerRole()
      role = await startPhase()
      const text = "Direct native input after the role was replaced."
      const turn = await startTurn(text)
      await until("the actual direct prompt to enter the native provider", () =>
        providerRequests.some((users) => users.at(-1) === text),
      )
      const direct = await until("the pinned direct user item to complete", () =>
        managedUserItems(native.frames).find(
          ({ threadId: source, turnId, item }) =>
            source === threadId &&
            turnId === turn &&
            item.content.some((part) => part.text === text),
        ),
      )
      await role.send({
        event: "turn-started",
        text: direct.item.content.map((part) => part.text).join("\n"),
      })
      await completed(turn)
      expect(reports).toEqual(
        confirmed
          ? [{ claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }]
          : [],
      )
      expect(waiting).toBeUndefined()
      await role.send({
        event: "turn-ended",
        turnId: turn,
        lastAssistantText: "Managed fixture turn finished.",
      })
      return
    }

    const beforeAdd =
      variant === "no-wait handoff survives Envoy restart and interruption before add"
    const lostReply = variant === "lost add reply does not resubmit the same ordinary handoff"
    const gate = join(root, "queue-stage")
    const adds = join(root, "private-queue-adds")
    const capacityGate = join(root, "before-capacity-add")
    const competing = join(root, "competing-retry")
    const queueProbe = async (fault?: "before" | "reply" | "refusal" | "capacity") => {
      const path = join(root, `queue-probe-${fault ?? "observe"}.ts`)
      await writeFile(
        path,
        `
import { appendFileSync, writeFileSync } from "node:fs"
const Ws = require("ws")
const send = Ws.prototype.send
let refusedAdd = false
Ws.prototype.send = function (data, ...args) {
  if (this.url === "ws://localhost/" && typeof data === "string") {
    const packet = JSON.parse(data)
    if (refusedAdd && packet.method === "initialized") {
      writeFileSync(${JSON.stringify(competing)}, "stopped before recording second attempt")
      process.kill(process.pid, "SIGSTOP")
    }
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
        refusedAdd = reply.error != null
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
`,
      )
      return path
    }
    const recordOutage = codexRecordOutage(codexHostRecordsFile(state, threadId))
    const recordsOpenLate = async (stderr: () => string) => {
      const submitted = await readFile(adds, "utf8")
      await until("the new server to say that its records do not answer", () =>
        stderr().includes("durable delivery is disconnected"),
      )
      await span(1_000, "a submission that must not come leaves no later fact to wait for")
      expect(await readFile(adds, "utf8")).toBe(submitted)
      recordOutage.end()
    }
    const initialProbe = lostReply
      ? await queueProbe("reply")
      : refused
        ? await queueProbe("refusal")
        : capacity
          ? await queueProbe("capacity")
          : unsent
            ? await queueProbe()
            : undefined
    let envoy = await startEnvoy(initialProbe)
    const busy = variant !== "ordinary idle delivery"
    const unbound = variant === "ordinary consumption binds a wait declared after queueing"
    let earlierTurn: string | undefined
    if (busy) {
      holdPrompt = "Keep this turn running while Dispatch hands off the message."
      earlierTurn = await startTurn(holdPrompt)
      await until(
        "the actual Codex provider to hold its open turn",
        () => requestsOf(holdPrompt) === (takesInHook ? 2 : 1),
      )
      const Started = z.object({
        type: z.literal("event_msg"),
        payload: z.object({ type: z.literal("task_started"), turn_id: z.string() }),
      })
      await until("the held native turn to be visible to Envoy in the rollout", async () => {
        const text = await readFile(transcript, "utf8")
        return text
          .slice(0, text.lastIndexOf("\n") + 1)
          .split("\n")
          .some((line) => {
            if (line === "") return false
            const row = Started.safeParse(JSON.parse(line))
            return row.success && row.data.payload.turn_id === earlierTurn
          })
      })
      await role.send(
        observedHook ? { event: "turn-started" } : { event: "turn-started", text: holdPrompt },
      )
    }
    const receipts = codexPhaseNewsDirectory(home, threadId)
    if (unbound) {
      await queueCodexRelayDelivery(
        native.remote,
        home,
        threadId,
        queuedOrdinary,
        undefined,
        AbortSignal.timeout(5_000),
      )
      expect(Queued.parse(await native.rpc("thread/queue/list", { threadId })).data).toHaveLength(1)
      expect(waitRequests).toEqual([])
    }
    if (!beforeAdd && !returnedHook && !lostHookMove) {
      await declareWait()
      expect(waiting?.id).toBe(firstWait)
      const declared = (
        await readCodexPhaseNews(
          { home, sessionID: threadId, claimToken, generation, retryLockedUntil: neverEnds },
          false,
        )
      ).wait
      expect(declared).toMatchObject({ id: firstWait })
      expect(await readFile(join(receipts, "wait-declaration-sequence"), "utf8")).toBe(
        String(declared?.sequence),
      )
    }
    const inbox = codexInboxDirectory(state, threadId)
    const source = () => ({
      home,
      sessionID: threadId,
      claimToken,
      generation,
      retryLockedUntil: neverEnds,
    })
    if (!unbound) {
      sendOrdinary()
      await until(
        "the real Envoy process to accept the plain Dispatch delivery",
        () => accepted.length === 1,
      )
      expect(accepted).toEqual([
        expect.objectContaining({ actor: { kind: "session", id: threadId } }),
      ])
    }
    if (acceptCrash) {
      await settled(
        "the Dispatch fixture to commit acceptance and hold its response",
        acceptCommitted.promise,
      )
      expect(acceptPosts).toEqual([{ key: expect.any(String), body: expect.any(String) }])
      expect(await readPreparedCodexHandoffs(source(), inbox)).toEqual([])
      expect(await Bun.file(adds).exists()).toBe(false)
      await envoy.stop()
      releaseAccept.resolve()
      envoy = await startEnvoy(await queueProbe())
      for (const kind of ["no answer", 503, 401] as const) {
        outage = { kind, reads: 0 }
        if (kind === "no answer") sendOrdinary()
        await until(`a read of the message that gets ${kind}`, () => (outage?.reads ?? 0) > 0)
        const from = hub.published.length
        await until(`the message to go back to Envoy after ${kind}`, () =>
          repliesOn("_INBOX.managed-ordinary", from).includes("nak"),
        )
      }
      expect(acceptPosts).toHaveLength(1)
      expect(await Bun.file(adds).exists()).toBe(false)
      expect(repliesOn("_INBOX.managed-ordinary", repliesFrom)).not.toContain("done")
      outage = undefined
      await until(
        "the resumed owner to request the stored Dispatch acceptance",
        () => acceptPosts.length === 2,
      )
      repliesFrom = hub.published.length
      expect(acceptPosts[1]).toEqual(acceptPosts[0])
      expect(accepted).toHaveLength(1)
    }
    const answers = (reply: string) =>
      hub.published.flatMap(({ subject, payload }) => (subject === reply ? [payload] : []))
    const isNativeCopy = (text: string) => text === queuedOrdinary || text === nativeWords
    const cards = () =>
      managedUserItems(native.frames).filter(({ item }) =>
        item.content.some(({ text }) => !isNativeCopy(text) && text.includes(queuedOrdinary)),
      )
    const nativeCopies = () =>
      managedUserItems(native.frames).filter(({ item }) =>
        item.content.some(({ text }) => isNativeCopy(text)),
      )
    const queuedCards = async () => {
      const names = (await readdir(receipts)).filter((name) =>
        /^(?:handled-)?[0-9a-f-]{36}\.json$/.test(name),
      )
      const kept = await Promise.all(names.map((name) => Bun.file(join(receipts, name)).json()))
      return kept.filter(({ deliveryKey }) => deliveryKey !== undefined)
    }
    const handledAsCard = async (seq: number, attempt: number) => {
      let copies = 1
      const reply = () => `_INBOX.managed-${seq}-${copies}`
      sendOrdinary(seq, reply(), attempt)
      await until("the card's answer", () => {
        native.check()
        if (answers(reply()).includes("nak")) {
          copies += 1
          sendOrdinary(seq, reply(), attempt)
        }
        return answers(reply()).includes("done")
      })
      expect(await queuedCards()).toHaveLength(1)
      expect(cards()).toHaveLength(1)
      expect(JSON.stringify(cards())).not.toContain("message not shown")
      const records = await readFile(join(state, "codex-host-records", `${threadId}.jsonl`), "utf8")
      const completions = completeLines(records).flatMap((line) => {
        const { kind, payload } = JSON.parse(line)
        return kind === "completion" && payload.identity.person?.attempt === attempt
          ? [payload.outcome]
          : []
      })
      expect(completions).toEqual([expect.objectContaining({ kind: "conversation", shown: true })])
      expect(
        cards()[0]
          ?.item.content.map(({ text }) => text)
          .join("\n"),
      ).toContain(`\n    attempt: ${attempt}\n`)
    }
    if (lostAccept) {
      if (earlierTurn === undefined) throw new Error("the lost accept needs a held turn")
      await settled("Dispatch to commit the accept and hold its answer", acceptCommitted.promise)
      await envoy.stop()
      releaseAccept.resolve()
      envoy = await startEnvoy()
      holdPrompt = undefined
      heldResponse.resolve()
      await completed(earlierTurn)
      await handledAsCard(1, 1)
      expect(acceptPosts).toHaveLength(2)
      expect(acceptPosts[1]).toEqual(acceptPosts[0])
      await handledAsCard(2, 1)
      expect(nativeCopies()).toEqual([])
      return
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
      expect(
        hub.published.some(
          ({ subject, payload }) => subject === "_INBOX.managed-ordinary" && payload === "done",
        ),
      ).toBe(false)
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
          dispatchMessageId: fixtureMessage,
          content: queuedOrdinary,
        })
        expect(await readManagedCodexHandoff(source(), inbox, entry)).toEqual(handoff)
      }
    }

    if (lostHookMove) {
      if (entry === undefined || earlierTurn === undefined)
        throw new Error("the reserved inbox entry is missing")
      const turnId = earlierTurn
      const reservation = crypto.randomUUID()
      const takeServerInbox = async (name: string) => {
        expect(await takeInbox(inbox, "server")).toEqual([
          expect.objectContaining({
            name,
            item: expect.objectContaining({ dispatchMessageId: fixtureMessage }),
          }),
        ])
      }
      if (abandonedHook) {
        const reserved = join(root, "hook-reserved-before-inbox-move")
        const childEntry = `${reserved}.ts`
        const inboxModule = resolve(import.meta.dir, "../src/codex/codex-inbox.ts")
        const journal = resolve(import.meta.dir, "../src/legion/codex-phase-news.ts")
        await writeFile(
          childEntry,
          `
import { takeInbox } from ${JSON.stringify(inboxModule)}
import { prepareCodexHookNews, releaseCodexHookTake } from ${JSON.stringify(journal)}
import { writeFileSync } from "node:fs"
const source = ${JSON.stringify(source())}
const inbox = ${JSON.stringify(inbox)}
const reservation = ${JSON.stringify(reservation)}
await takeInbox(inbox, "hook", undefined, async (name) => {
  if (!(await prepareCodexHookNews(source, inbox, name, {
    messageId: ${JSON.stringify(fixtureMessage)}, turnId: ${JSON.stringify(turnId)}, reservation,
  }))) throw new Error("the hook reservation was refused")
  writeFileSync(${JSON.stringify(reserved)}, "prepared", { mode: 0o600 })
  process.kill(process.pid, "SIGSTOP")
  return () => releaseCodexHookTake(source, inbox, name, reservation)
})
`,
        )
        const hook = Bun.spawn([process.execPath, childEntry], { cwd: workspace, env: environment })
        try {
          await until("the hook subprocess to reserve before moving the inbox entry", () =>
            Bun.file(reserved).exists(),
          )
          await takeServerInbox(entry)
        } finally {
          if (hook.exitCode === null && hook.signalCode === null) hook.kill("SIGKILL")
          await hook.exited
        }
        expect(hook.signalCode).toBe("SIGKILL")
        const { hooks } = await readCodexPhaseNews(source(), true)
        expect(hooks).toEqual([expect.objectContaining({ entry, reservation, hostConfirmed: 0 })])
        await envoy.stop()
        envoy = await startEnvoy()
      } else {
        expect(
          await takeInbox(inbox, "hook", undefined, async (name) => {
            expect(
              await prepareCodexHookNews(source(), inbox, name, {
                messageId: fixtureMessage,
                turnId,
                reservation,
              }),
            ).toBe(true)
            await takeServerInbox(name)
            return () => releaseCodexHookTake(source(), inbox, name, reservation)
          }),
        ).toEqual([])
      }
      expect(await takenBy(inbox, entry)).toBe("server")
      await declareWait(replacementWaitingOn)
      expect(waiting?.id).toBe(replacementWait)
    }

    if (takesInHook) {
      if (entry === undefined || earlierTurn === undefined)
        throw new Error("the recovery fixture needs a held turn and its inbox entry")
      if (returnedHook) {
        expect(await readManagedCodexHandoff(source(), inbox, entry)).toMatchObject({
          admission: "prepared",
          declaration: null,
          waitId: null,
        })
        if (hookWait) await declareWait("the hook's captured check")
      }
      const hook = Bun.spawn([process.execPath, hookEntry], {
        cwd: workspace,
        env: environment,
        stdin: new TextEncoder().encode(
          JSON.stringify({
            session_id: threadId,
            turn_id: earlierTurn,
            transcript_path: transcript,
            hook_event_name: "PostToolUse",
            tool_name: "update_plan",
            tool_use_id: TOOL_USE,
          }),
        ),
        stdout: "pipe",
        stderr: "pipe",
      })
      const [code, output, errors] = await settled(
        "the real hook to take the unresolved handoff",
        Promise.all([
          hook.exited,
          new Response(hook.stdout).text(),
          new Response(hook.stderr).text(),
        ]),
      )
      expect({ code, errors }).toEqual({ code: 0, errors: "" })
      expect(output).toContain(queuedOrdinary)
      expect(await takenBy(inbox, entry)).toBe("hook")
      expect(await recordedTakes(state, threadId)).toEqual(new Set())
      const old = await readCodexPhaseNews(source(), true)
      expect(old.hooks).toEqual([expect.objectContaining({ inbox, entry, hostConfirmed: 0 })])
      const shownRow = hookContextRow(JSON.parse(output).hookSpecificOutput.additionalContext)
      if (returnedHook) {
        expect(old.hooks[0]).toMatchObject({ waitId: hookNoWait ? null : firstWait })
        if (observedHook) {
          expect(old.wait).toBeNull()
          expect(await readFile(join(receipts, `observed-wait-${generation}`), "utf8")).toBe(
            firstWait,
          )
          expect(await Bun.file(join(receipts, "wait-declaration-sequence")).exists()).toBe(false)
        }
        await declareWait(replacementWaitingOn)
        await role.send({
          event: "turn-ended",
          turnId: earlierTurn,
          lastAssistantText: "Continuing the implementation.",
        })
        expect(await takenBy(inbox, entry)).toBe("hook")
        expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
        expect(await recordedTakes(state, threadId)).toEqual(new Set())
        expect(waiting?.id).toBe(replacementWait)
        if (isTakeShown) codexWrites(transcript, shownRow)
      } else {
        const held = Bun.file(join(inbox, "taken", entry))
        const heldItem = await held.json()
        expect(heldItem).toMatchObject({
          dispatchMessageId: fixtureMessage,
          content: queuedOrdinary,
        })
        await envoy.stop()
        await role.stop()
        if (isTakeShown) codexWrites(transcript, shownRow)
        generation = 2
        activeSecret = fixtureSecret("resumed")
        await registerRole()
        if (variant === "restart Envoy before lifecycle") {
          envoy = await startEnvoy()
          expect(await takenBy(inbox, entry)).toBe("hook")
        }
        role = await startPhase()
        expect(await held.json()).toEqual(heldItem)
        if (variant === "restart lifecycle before Envoy") envoy = await startEnvoy()
        expect(await held.exists()).toBe(true)
        if (variant === "restart Envoy before lifecycle") {
          await envoy.stop()
          envoy = await startEnvoy()
          expect(await held.exists()).toBe(true)
        }
        await role.send({ event: "probe" })
        expect(await held.json()).toEqual(heldItem)
        expect(await recordedTakes(state, threadId)).toEqual(new Set())
        expect(
          hub.published.some(
            ({ subject, payload }) => subject === "_INBOX.managed-ordinary" && payload === "done",
          ),
        ).toBe(false)
        expect(reports).toEqual([])
        const recovered = await readCodexPhaseNews(
          {
            home,
            sessionID: threadId,
            claimToken,
            generation,
            retryLockedUntil: neverEnds,
          },
          true,
        )
        expect(recovered.hooks).toEqual([
          expect.objectContaining({ inbox, entry, hostConfirmed: 0 }),
        ])
        sendOrdinary()
      }
    }

    if (earlierTurn !== undefined) {
      holdPrompt = undefined
      heldResponse.resolve()
      await completed(earlierTurn)
    }
    const isAnswered = () => repliesOn("_INBOX.managed-ordinary", repliesFrom).includes("done")
    if (isTakeShown) {
      if (entry === undefined) throw new Error("the shown take has no inbox entry")
      await until("the row to settle the shown take", () => {
        native.check()
        expect(nativeCopies()).toEqual([])
        return isAnswered()
      })
      await until("Envoy to confirm the shown take's receipt", async () => {
        expect(nativeCopies()).toEqual([])
        const { hooks } = await readCodexPhaseNews(source(), true)
        return hooks.every(({ hostConfirmed }) => hostConfirmed === 1)
      })
      await role.send({ event: "probe" })
      expect(reports).toEqual(
        hookNoWait
          ? []
          : [{ claimToken, sessionId: threadId, secret: activeSecret, waitId: firstWait }],
      )
      expect(waiting?.id).toBe(returnedHook ? replacementWait : undefined)
      expect(nativeCopies()).toEqual([])
      expect(cards()).toEqual([])
      expect(await takenBy(inbox, entry)).toBe("hook")
      expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
      expect(accepted).toHaveLength(1)
      expect(await recordedTakes(state, threadId)).toEqual(new Set([fixtureMessage]))
      return
    }
    if (beforeAdd || lostReply) {
      if (entry === undefined || retainedClientId === undefined) {
        throw new Error("the fixture has no recoverable server take")
      }
      await until("the Envoy fixture to reach the exact queue interruption", () =>
        Bun.file(gate).exists(),
      )
      await envoy.stop()
      expect(await takenBy(inbox, entry)).toBe("server")
      expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
      expect(await readManagedCodexHandoff(source(), inbox, entry)).toMatchObject({
        clientId: retainedClientId,
        admission: beforeAdd ? "prepared" : "attempted",
      })
      expect(
        hub.published.some(
          ({ subject, payload }) => subject === "_INBOX.managed-ordinary" && payload === "done",
        ),
      ).toBe(false)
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
      if (lostReply) sendOrdinary()
    }
    if (failedAdd) {
      if (entry === undefined || retainedClientId === undefined)
        throw new Error("the fixture has no rejected handoff")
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
          const added = await Promise.all(
            Array.from({ length: 10 }, async (_, index) => {
              const response = await native.rpc("thread/queue/add", {
                threadId,
                clientUserMessageId: Bun.randomUUIDv7(),
                input: [
                  {
                    type: "text",
                    text: `Capacity fixture item ${offset + index}`,
                    text_elements: [],
                  },
                ],
              })
              return Submission.parse(response).queuedSubmission.id
            }),
          )
          for (const id of added) fillers.add(id)
        }
        const FullQueue = z.object({
          data: z.array(z.object({ id: z.string(), clientUserMessageId: z.string() })),
        })
        const full = FullQueue.parse(
          await native.rpc("thread/queue/list", { threadId, limit: queueLimit }),
        )
        expect(fillers.size).toBe(queueLimit)
        expect(new Set(full.data.map(({ id }) => id))).toEqual(fillers)
        expect(
          full.data.some(({ clientUserMessageId }) => clientUserMessageId === retainedClientId),
        ).toBe(false)
        envoy.resume()
      }
      await until("Envoy to observe the failed queue attempt", () =>
        envoy.stderr().includes(unsent ? "EISDIR" : "Codex refused the relay delivery"),
      )
      if (refused) {
        await until("the competing Envoy sweep to reach the refusal fence", () =>
          Bun.file(competing).exists(),
        )
        expect((await readManagedCodexHandoff(source(), inbox, entry))?.admission).toBe("prepared")
      }
      await envoy.stop()
      if (unsent) {
        expect(await Bun.file(adds).exists()).toBe(false)
      } else {
        expect(JSON.parse(await readFile(gate, "utf8"))).toEqual({
          code: -32600,
          message: capacity
            ? "queue cannot contain more than 100 submissions"
            : "only user input can be added to the user-message queue",
        })
      }
      expect(await takenBy(inbox, entry)).toBe("server")
      expect(await readManagedCodexHandoff(source(), inbox, entry)).toMatchObject({
        clientId: retainedClientId,
        admission: "prepared",
      })
      const queuedAfterRefusal = Queued.parse(
        await native.rpc("thread/queue/list", { threadId, limit: queueLimit }),
      ).data
      expect(queuedAfterRefusal).toHaveLength(capacity ? queueLimit : 0)
      expect(
        queuedAfterRefusal.some(
          ({ clientUserMessageId }) => clientUserMessageId === retainedClientId,
        ),
      ).toBe(false)
      expect(providerRequests.some((users) => users.at(-1) === queuedOrdinary)).toBe(false)
      expect(await recordedTakes(state, threadId)).toEqual(new Set())
      expect(
        hub.published.some(
          ({ subject, payload }) => subject === "_INBOX.managed-ordinary" && payload === "done",
        ),
      ).toBe(false)
      if (blockedReceipt !== undefined) await rmdir(blockedReceipt)
      if (capacityTurn !== undefined) {
        const toDelete = [...fillers]
        for (let offset = 0; offset < toDelete.length; offset += 10) {
          await Promise.all(
            toDelete.slice(offset, offset + 10).map(async (queuedSubmissionId) => {
              expect(
                await native.rpc("thread/queue/delete", { threadId, queuedSubmissionId }),
              ).toEqual({ deleted: true })
            }),
          )
        }
        expect(Queued.parse(await native.rpc("thread/queue/list", { threadId })).data).toEqual([])
        releaseCapacityTurn.resolve()
        await completed(capacityTurn)
      }
      if (capacity) recordOutage.begin()
      envoy = await startEnvoy(await queueProbe(), capacity ? recordsOpenLate : undefined)
      sendOrdinary()
    }
    const consumed = await until(
      "the accepted item to be consumed by the actual pinned native thread",
      () => {
        native.check()
        return managedUserItems(native.frames).find(
          (event) =>
            event.threadId === threadId &&
            event.item.content.some(({ text }) => text === nativeWords),
        )
      },
    )
    if (variant === "ordinary hook-deferred delivery" || unbound || takesInHook) {
      expect(consumed.turnId).not.toBe(earlierTurn)
    }
    await until("the consumed item to reach a pinned provider request", () =>
      providerRequests.some((users) => users.at(-1) === nativeWords),
    )
    await until("the actual consumed native item to appear in the rollout", async () => {
      const lines = await readFile(transcript, "utf8")
      return lines
        .split("\n")
        .some((line) => line.includes(consumed.item.id) && line.includes(queuedOrdinary))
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
    if (unbound || beforeAdd || lostHookMove) expect(receipt).not.toHaveProperty("prepared")
    else
      expect(receipt).toMatchObject({
        prepared: { target: { kind: "wait", id: hookNoWait ? null : firstWait } },
      })
    await writeFile(
      join(receipts, `${clientId}.consumed.json`),
      `${JSON.stringify({
        ...relayConsumptionWire,
        threadId,
        clientId,
        declarationSequence: Number(
          await readFile(join(receipts, "wait-declaration-sequence"), "utf8"),
        ),
      })}\n`,
      { mode: 0o600, flag: "wx" },
    )
    if (takesInHook) {
      if (entry === undefined) throw new Error("the returned take has no inbox entry")
      expect(await takenBy(inbox, entry)).toBe("server")
      await until("the exact consumption to settle the returned take", isAnswered)
      expect(nativeCopies()).toHaveLength(1)
      expect(cards()).toEqual([])
      expect(accepted).toHaveLength(1)
    }
    if (retried) {
      await until("the first attempt's answer", () =>
        answers("_INBOX.managed-ordinary").includes("done"),
      )
      expect(cards()).toEqual([])
      await handledAsCard(2, 2)
      expect(retryPosts).toEqual([])
      await handledAsCard(3, 2)
      expect(accepted).toHaveLength(1)
      return
    }
    if (beforeAdd || lostReply || failedAdd || acceptCrash) {
      if (beforeAdd) sendOrdinary()
      await until("the replayed managed relay to settle after exact consumption", () => {
        const replies = repliesOn("_INBOX.managed-ordinary", repliesFrom)
        if (replies.some((reply, at) => reply === "nak" && replies[at - 1] !== stillReading)) {
          throw new Error(
            `Envoy refused the replayed relay for more than an unread transcript (${replies.join(", ")}): ${envoy.stderr()}`,
          )
        }
        return replies.includes("done")
      })
      expect(cards()).toEqual([])
      expect(accepted).toHaveLength(1)
      if (capacity) {
        sendOrdinary(2, "_INBOX.managed-duplicate")
        await until("the duplicate relay to acknowledge the original consumption", () =>
          hub.published.some(
            ({ subject, payload }) => subject === "_INBOX.managed-duplicate" && payload === "done",
          ),
        )
        expect(
          managedUserItems(native.frames).filter(({ item }) => item.clientId === clientId),
        ).toHaveLength(1)
        expect(accepted).toHaveLength(1)
      }
      const submissions = (await readFile(adds, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
      const original = {
        clientId,
        input: [{ type: "text", text: queuedOrdinary, text_elements: [] }],
      }
      expect(submissions).toEqual(
        refused
          ? [{ ...original, sentInput: [] }, original]
          : capacity
            ? [original, original]
            : [original],
      )
    }
    expect(reports).toEqual([])
    await role.stop()
    generation += 1
    activeSecret = fixtureSecret("resumed")
    await registerRole()
    if (!returnedHook && !lostHookMove) await declareWait("replacement CI")
    owedWaits.clear()
    role = await startPhase()
    await role.send({ event: "probe" })
    await until(
      "the resumed role to report news or reach the replacement's owed read",
      () => reports.length > 0 || owedWaits.has(replacementWait),
    )
    const expectedReports = hookNoWait
      ? []
      : [
          expect.objectContaining({
            claimToken,
            sessionId: threadId,
            secret: activeSecret,
            waitId: lostHookMove ? replacementWait : firstWait,
          }),
        ]
    expect(reports).toEqual(expectedReports)
    expect(waiting?.id).toBe(lostHookMove ? undefined : replacementWait)
    expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([])
    await role.send({ event: "probe" })
    expect(reports).toEqual(expectedReports)
    expect(waiting?.id).toBe(lostHookMove ? undefined : replacementWait)
    if (beforeAdd || lostReply || failedAdd || acceptCrash || takesInHook) {
      expect(await recordedTakes(state, threadId)).toEqual(new Set([fixtureMessage]))
    }
    if (takesInHook) expect(nativeCopies()).toHaveLength(1)
  } finally {
    releaseAccept.resolve()
    noAnswer.resolve(new Response(null, { status: 503 }))
    heldResponse.resolve()
    releaseCapacityTurn.resolve()
    try {
      await Promise.allSettled(stops.reverse().map((stop) => stop()))
    } finally {
      await Promise.all([server.stop(true), hub.stop()])
    }
  }
}
