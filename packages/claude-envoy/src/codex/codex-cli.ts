import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { lstat, readdir, rename, rm, stat } from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { dirname, isAbsolute, join } from "node:path"
import { StringDecoder } from "node:string_decoder"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import {
  codexPhaseNewsDirectory,
  type PhaseSource,
  readCodexPhaseNews,
} from "../legion/codex-phase-news"
import {
  CodexRoleBinding,
  codexRoleBindingPath,
  readPrivateRoleState,
} from "../legion/codex-role-binding"
import { withStagedStateFile, writeAtomicStateFile } from "../session-state"
import { QUEUE_RUN_MAX_MS } from "./codex-inbox"

const UNIX_REMOTE_PREFIX = "unix://"

export interface CodexCommand {
  readonly executable: string
  readonly codexHome: string
  readonly env: Readonly<Record<string, string | undefined>>
}

const HOOKS_LIST_TIMEOUT_MS = 20_000

export interface NativeHook {
  readonly key: string
  readonly currentHash: string
  readonly eventName: string
  readonly handlerType: string
  readonly command?: string | undefined
  readonly async: boolean
  readonly enabled: boolean
  readonly trustStatus: string
}

export function listNativeHooks(
  command: CodexCommand,
  cwd: string,
  overrides: readonly string[] = [],
  timeoutMs: number = HOOKS_LIST_TIMEOUT_MS,
): Promise<readonly NativeHook[]> {
  return appServer(command, overrides, timeoutMs, async ({ call }) => {
    return NativeHooksAnswer.parse(await call("hooks/list", { cwds: [cwd] })).data[0]?.hooks ?? []
  })
}

export function readNativeConfigLayers(
  command: CodexCommand,
  cwd: string,
  overrides: readonly string[],
): Promise<readonly NativeConfigLayer[]> {
  return appServer(command, overrides, HOOKS_LIST_TIMEOUT_MS, async ({ call }) => {
    const answer = await call("config/read", { cwd, includeLayers: true })
    return z.object({ layers: z.array(NativeConfigLayerSchema) }).parse(answer).layers
  })
}

const NativeConfigLayerSchema = z.object({
  name: z.object({
    type: z.enum([
      "packagedDefaults",
      "mdm",
      "system",
      "enterpriseManaged",
      "user",
      "project",
      "sessionFlags",
      "legacyManagedConfigTomlFromFile",
      "legacyManagedConfigTomlFromMdm",
    ]),
  }),
  config: z.object({ features: z.record(z.string(), z.unknown()).optional() }),
  disabledReason: z.string().nullish(),
})
export type NativeConfigLayer = z.infer<typeof NativeConfigLayerSchema>

const NativeHooksAnswer = z.object({
  data: z
    .array(
      z.object({
        hooks: z
          .array(
            z.object({
              key: z.string(),
              currentHash: z.string(),
              eventName: z.string(),
              handlerType: z.string(),
              command: z.string().optional(),
              async: z.boolean().default(false),
              enabled: z.boolean(),
              trustStatus: z.string(),
            }),
          )
          .default([]),
      }),
    )
    .default([]),
})

export function codexProcessEnv(
  pid: number,
  fallback: Readonly<Record<string, string | undefined>>,
  read: (path: string) => string = (path) => readFileSync(path, "utf8"),
): Readonly<Record<string, string | undefined>> {
  let raw: string
  try {
    raw = read(`/proc/${pid}/environ`)
  } catch {
    return fallback
  }
  const env: Record<string, string> = {}
  for (const entry of raw.split("\0")) {
    const equals = entry.indexOf("=")
    if (equals > 0) env[entry.slice(0, equals)] = entry.slice(equals + 1)
  }
  return Object.keys(env).length === 0 ? fallback : env
}

function childEnv(command: CodexCommand): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [name, value] of Object.entries(command.env)) {
    if (value !== undefined) env[name] = value
  }
  env["CODEX_HOME"] = command.codexHome
  return env
}

export function isCodexQueueRemote(value: string | undefined): value is string {
  return (
    value?.startsWith(UNIX_REMOTE_PREFIX) === true &&
    isAbsolute(value.slice(UNIX_REMOTE_PREFIX.length))
  )
}

export function queueMessage(
  command: CodexCommand,
  threadId: string,
  message: string,
): Promise<void> {
  const remote = command.env["LEGION_CODEX_QUEUE_REMOTE"]
  if (remote && !isCodexQueueRemote(remote)) {
    return Promise.reject(new Error("LEGION_CODEX_QUEUE_REMOTE must name an absolute Unix socket"))
  }
  const endpoint = remote ? ["--remote", remote] : []
  return new Promise((resolve, reject) => {
    const child = spawn(
      command.executable,
      ["queue", ...endpoint, "--thread", threadId, `--message=${message}`],
      {
        env: childEnv(command),
        stdio: ["ignore", "pipe", "pipe"],
      },
    )
    let output = ""
    child.stdout.on("data", (chunk: Buffer) => {
      output += chunk.toString()
    })
    child.stderr.on("data", (chunk: Buffer) => {
      output += chunk.toString()
    })
    const timer = setTimeout(() => child.kill("SIGKILL"), QUEUE_RUN_MAX_MS)
    child.on("error", (error) => {
      clearTimeout(timer)
      reject(new Error(`could not run ${command.executable} queue: ${error.message}`))
    })
    child.on("close", (code, signal) => {
      clearTimeout(timer)
      if (code === 0) resolve()
      else {
        reject(
          new Error(
            `${command.executable} queue exited ${signal ?? code}: ${output.trim().slice(-500)}`,
          ),
        )
      }
    })
  })
}

interface NativeQueueSocket {
  readonly readyState: number
  on(event: "open" | "close" | "error", callback: () => void): void
  on(event: "message", callback: (data: Buffer) => void): void
  send(message: string): void
  terminate(): void
}

const NativeWebSocket: {
  new (url: string, options: { createConnection: () => Socket }): NativeQueueSocket
  readonly OPEN: number
} = require("ws")

const relayClientID = z.uuidv7()
const RelayNewsTarget = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("wait"), id: z.string().min(1).nullable() }),
  z.strictObject({ kind: z.literal("declaration"), sequence: z.number().int().positive() }),
])
export type CodexRelayNewsTarget = z.output<typeof RelayNewsTarget>

const RelayBinding = z.strictObject({
  claimToken: z.string().min(1),
  generation: z.number().int().positive(),
  target: RelayNewsTarget,
})
export type CodexRelayBinding = z.output<typeof RelayBinding>

const RelayConsumption = z.strictObject({
  threadId: z.string(),
  clientId: relayClientID,
  updateMark: z.string().optional(),
  declarationSequence: z.number().int().nonnegative().optional(),
  observedWaitId: z.string().min(1).optional(),
})

export async function codexRelayPhaseSource(
  home: string,
  threadId: string,
  markerFile: string,
  generation: number,
  retryLockedUntil: AbortSignal,
): Promise<PhaseSource> {
  const binding = CodexRoleBinding.parse(
    await readPrivateRoleState(codexRoleBindingPath(markerFile), "Codex role receipt"),
  )
  if (binding.threadId !== threadId || !Number.isSafeInteger(generation) || generation < 1) {
    throw new Error("The Codex relay has no current parent role receipt")
  }
  return {
    home,
    sessionID: threadId,
    claimToken: binding.claimToken,
    generation,
    retryLockedUntil,
  }
}

export async function prepareCodexRelayDelivery(
  home: string,
  threadId: string,
  markerFile: string,
  generation: number,
  retryLockedUntil: AbortSignal,
): Promise<CodexRelayBinding | undefined> {
  const source = await codexRelayPhaseSource(
    home,
    threadId,
    markerFile,
    generation,
    retryLockedUntil,
  )
  const { wait } = await readCodexPhaseNews(source, false)
  if (wait === null) return undefined
  return {
    claimToken: source.claimToken,
    generation,
    target:
      wait.id === null
        ? { kind: "declaration", sequence: wait.sequence }
        : { kind: "wait", id: wait.id },
  }
}

export interface CodexRelayDelivery {
  readonly clientId: string
  readonly deliveryKey: string | undefined
  readonly binding: CodexRelayBinding | undefined
  readonly prepared: CodexRelayBinding | undefined
  readonly consumed: boolean
  readonly declarationSequence: number | undefined
  readonly observedWaitId: string | undefined
  readonly updateMark: string | undefined
  readonly bindWait: (binding: CodexRelayBinding) => Promise<void>
  readonly remove: () => Promise<void>
}

const QueueDeliveryReceipt = z.strictObject({
  threadId: z.string(),
  deliveryKey: z.string().min(1).optional(),
  prepared: RelayBinding.optional(),
  binding: RelayBinding.optional(),
})
const QueueResponse = z.object({
  id: z.number(),
  method: z.never().optional(),
  result: z.unknown().optional(),
  error: z.unknown().optional(),
})
const QueueAccepted = z.object({
  queuedSubmission: z.object({ id: z.string().min(1), clientUserMessageId: relayClientID }),
})
const QueueAddRefusedBeforeAdmission = z.object({
  code: z.literal(-32600),
  message: z.enum([
    "only user input can be added to the user-message queue",
    "queue cannot contain more than 100 submissions",
  ]),
})

export interface CodexQueueAdmission {
  readonly clientId: string
  /**
   * Record that the add is about to be sent. Send it before a turn of the event loop: a queue that
   * closes after this is not seen. `requireOpen` throws once the queue has closed. `place` runs
   * inside a write transaction. Their return type refuses an async callback.
   */
  readonly attempt: (requireOpen: () => undefined, place: () => undefined) => Promise<void>
  readonly accept: () => Promise<void>
  readonly retry: () => Promise<void>
}

/** Read an authenticated delivery identity kept outside the model's sandbox. */
export async function readCodexRelayDelivery(
  home: string,
  threadId: string,
  clientId: string,
): Promise<CodexRelayDelivery | undefined> {
  if (!relayClientID.safeParse(clientId).success) return undefined
  const directory = codexPhaseNewsDirectory(home, threadId)
  const file = join(directory, `${clientId}.json`)
  const consumedFile = join(directory, `${clientId}.consumed.json`)
  let state: unknown
  try {
    state = await readPrivateRoleState(file, "Codex relay delivery receipt")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  const receipt = QueueDeliveryReceipt.parse(state)
  if (receipt.threadId !== threadId) return undefined
  const observation = await readPrivateRoleState(
    consumedFile,
    "Codex relay consumption receipt",
  ).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  const consumed = observation === undefined ? undefined : RelayConsumption.parse(observation)
  if (
    consumed !== undefined &&
    (consumed.threadId !== threadId || consumed.clientId !== clientId)
  ) {
    throw new Error("The Codex relay consumption receipt names a different delivery")
  }
  return {
    clientId,
    deliveryKey: receipt.deliveryKey,
    binding: receipt.binding,
    prepared: receipt.prepared,
    consumed: consumed !== undefined,
    declarationSequence: consumed?.declarationSequence,
    observedWaitId: consumed?.observedWaitId,
    updateMark: consumed?.updateMark,
    bindWait: (binding) => writeAtomicStateFile(file, JSON.stringify({ ...receipt, binding })),
    remove: async () => {
      await rename(file, join(directory, `handled-${clientId}.json`))
      await rm(consumedFile, { force: true })
    },
  }
}

export async function readRecoverableCodexRelayDeliveries(
  home: string,
  threadId: string,
): Promise<CodexRelayDelivery[]> {
  const directory = codexPhaseNewsDirectory(home, threadId)
  const files = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  const deliveries: CodexRelayDelivery[] = []
  for (const file of files.sort()) {
    if (!file.endsWith(".json")) continue
    const delivery = await readCodexRelayDelivery(home, threadId, file.slice(0, -5))
    if (
      delivery !== undefined &&
      (delivery.binding !== undefined ||
        (delivery.consumed &&
          (delivery.prepared !== undefined || delivery.declarationSequence !== undefined)))
    ) {
      deliveries.push(delivery)
    }
  }
  return deliveries
}

export async function codexRelayDeliveryWasHandled(
  home: string,
  threadId: string,
  clientId: string,
): Promise<boolean> {
  if (!relayClientID.safeParse(clientId).success) return false
  const file = join(codexPhaseNewsDirectory(home, threadId), `handled-${clientId}.json`)
  try {
    return (
      QueueDeliveryReceipt.parse(await readPrivateRoleState(file, "Codex handled relay receipt"))
        .threadId === threadId
    )
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
}

/** Submit a real relay delivery under a client message ID returned on the native user item. */
export async function queueCodexRelayDelivery(
  remote: string,
  home: string,
  threadId: string,
  text: string,
  deliveryKey: string | undefined,
  signal: AbortSignal,
  prepared?: CodexRelayBinding,
  admission?: CodexQueueAdmission,
): Promise<void> {
  if (!isCodexQueueRemote(remote)) throw new Error("The Codex relay requires a private Unix queue")
  const socketPath = remote.slice(UNIX_REMOTE_PREFIX.length)
  const parent = await stat(dirname(socketPath))
  if (
    !parent.isDirectory() ||
    (parent.mode & 0o777) !== 0o700 ||
    parent.uid !== process.getuid?.()
  ) {
    throw new Error("The Codex queue directory must be private and owned by the worker")
  }
  const bound = AbortSignal.any([signal, AbortSignal.timeout(QUEUE_RUN_MAX_MS)])
  bound.throwIfAborted()
  const clientId = admission?.clientId ?? Bun.randomUUIDv7()
  if (!relayClientID.safeParse(clientId).success) throw new Error("Invalid native Codex client ID")
  const directory = codexPhaseNewsDirectory(home, threadId)
  const receiptsRoot = await lstat(dirname(directory))
  if (
    !receiptsRoot.isDirectory() ||
    (receiptsRoot.mode & 0o777) !== 0o700 ||
    receiptsRoot.uid !== process.getuid?.()
  ) {
    throw new Error("The retained Codex relay directory must be private and owned by the worker")
  }
  const file = join(directory, `${clientId}.json`)
  let submitted = false
  let refused = false
  const receipt = JSON.stringify({ threadId, deliveryKey, prepared })
  if (admission === undefined) await writeAtomicStateFile(file, receipt)
  try {
    bound.throwIfAborted()
    const socket = new NativeWebSocket("ws://localhost/", {
      createConnection: () => createConnection(socketPath),
    })
    const reply = Promise.withResolvers<void>()
    function requireOpenQueue(): undefined {
      bound.throwIfAborted()
      if (socket.readyState !== NativeWebSocket.OPEN) {
        throw new Error("The private Codex queue closed before submission")
      }
    }
    const stop = (): void => reply.reject(bound.reason)
    const send = (message: object): void =>
      socket.send(JSON.stringify({ jsonrpc: "2.0", ...message }))
    bound.addEventListener("abort", stop, { once: true })
    socket.on("open", () => {
      try {
        bound.throwIfAborted()
        send({
          id: 1,
          method: "initialize",
          params: {
            clientInfo: { name: "legion-codex-envoy", version: "1" },
            capabilities: { experimentalApi: true },
          },
        })
      } catch (error) {
        reply.reject(error)
      }
    })
    let initialized = false
    socket.on("message", async (data) => {
      try {
        const msg = QueueResponse.safeParse(JSON.parse(data.toString()))
        if (!msg.success) return
        const { id, result, error } = msg.data
        if (id === 1 && !initialized) {
          initialized = true
          if (error !== undefined || result === undefined) {
            throw new Error("Codex refused to initialize the relay queue")
          }
          requireOpenQueue()
          send({ method: "initialized" })
          if (admission !== undefined) {
            await withStagedStateFile(file, receipt, (placeReceipt) =>
              admission.attempt(requireOpenQueue, placeReceipt),
            )
          }
          submitted = true
          send({
            id: 2,
            method: "thread/queue/add",
            params: {
              threadId,
              clientUserMessageId: clientId,
              input: [{ type: "text", text, text_elements: [] }],
            },
          })
        } else if (id === 2 && submitted) {
          if (error !== undefined) {
            // Codex validates input before insertion, and its capacity check inserts zero rows.
            refused =
              result === undefined && QueueAddRefusedBeforeAdmission.safeParse(error).success
            if (refused) await admission?.retry()
            throw new Error("Codex refused the relay delivery")
          }
          const accepted = QueueAccepted.parse(result)
          if (accepted.queuedSubmission.clientUserMessageId !== clientId) {
            throw new Error("Codex answered for a different relay delivery")
          }
          await admission?.accept()
          reply.resolve()
        }
      } catch (error) {
        reply.reject(error)
      }
    })
    socket.on("error", () =>
      reply.reject(new Error("The private Codex queue could not be reached")),
    )
    socket.on("close", () =>
      reply.reject(new Error("The private Codex queue closed before replying")),
    )
    try {
      await reply.promise
    } finally {
      bound.removeEventListener("abort", stop)
      socket.terminate()
    }
  } finally {
    if (admission === undefined && (!submitted || refused)) await rm(file, { force: true })
  }
}

const QUEUE_ARGUMENT_MAX_BYTES = 96 * 1024
const QUEUE_HEAD_CHARS = 8_000
const SPILL_LINE = ["[This message is ", " bytes long; the whole of it is in ", ".]"] as const

export function spilledEnding(bytes: number, file: string): string {
  return `\n\n${SPILL_LINE[0]}${bytes}${SPILL_LINE[1]}${file}${SPILL_LINE[2]}`
}

export interface SpilledEndingAt {
  readonly start: number
  readonly bytes: number
  readonly file: string
}

export function readSpilledEnding(text: string): SpilledEndingAt | undefined {
  const lineBreak = text.lastIndexOf("\n")
  if (lineBreak < 1 || text[lineBreak - 1] !== "\n") return undefined
  if (!text.startsWith(SPILL_LINE[0], lineBreak + 1)) return undefined
  const digits = lineBreak + 1 + SPILL_LINE[0].length
  let digitsEnd = digits
  while (text.charCodeAt(digitsEnd) >= 0x30 && text.charCodeAt(digitsEnd) <= 0x39) digitsEnd += 1
  if (digitsEnd === digits || !text.startsWith(SPILL_LINE[1], digitsEnd)) return undefined
  const file = digitsEnd + SPILL_LINE[1].length
  const fileEnd = text.length - SPILL_LINE[2].length
  if (fileEnd <= file || !text.endsWith(SPILL_LINE[2])) return undefined
  return {
    bytes: Number(text.slice(digits, digitsEnd)),
    file: text.slice(file, fileEnd),
    start: lineBreak - 1,
  }
}

export function readSpilledText(ending: SpilledEndingAt, head: string): string | undefined {
  let text: string
  try {
    text = readFileSync(ending.file, "utf8")
  } catch {
    return undefined
  }
  return Buffer.byteLength(text) === ending.bytes && text.startsWith(head) ? text : undefined
}

export function fitArgument(text: string, spillDirectory: string | undefined): string {
  if (Buffer.byteLength(text) <= QUEUE_ARGUMENT_MAX_BYTES) return text
  if (spillDirectory === undefined) {
    throw new Error(`the message is ${Buffer.byteLength(text)} bytes, over what codex queue takes`)
  }
  mkdirSync(spillDirectory, { mode: 0o700, recursive: true })
  const file = join(spillDirectory, `${Date.now()}-${randomBytes(4).toString("hex")}.txt`)
  writeFileSync(file, text, { mode: 0o600 })
  return `${text.slice(0, QUEUE_HEAD_CHARS)}${spilledEnding(Buffer.byteLength(text), file)}`
}

const SIDE_QUESTION_TIMEOUT_MS = 5 * 60_000

interface JsonRpcMessage {
  readonly id?: number
  readonly method?: string
  readonly params?: Record<string, unknown>
  readonly result?: Record<string, unknown>
  readonly error?: { readonly message?: string }
}

function appServer<T>(
  command: CodexCommand,
  args: readonly string[],
  timeoutMs: number,
  run: (rpc: {
    call(method: string, params: unknown): Promise<Record<string, unknown>>
  }) => Promise<T>,
  notification: (message: JsonRpcMessage) => void = () => undefined,
): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>()
  const child = spawn(command.executable, ["app-server", ...args], {
    env: childEnv(command),
    stdio: ["pipe", "pipe", "pipe"],
  })
  let settled = false
  let stderr = ""
  let next = 1
  const pending = new Map<
    number,
    {
      method: string
      resolve: (value: Record<string, unknown>) => void
      reject: (error: Error) => void
    }
  >()
  const finish = (error: Error | undefined, answer?: T): void => {
    if (settled) return
    settled = true
    clearTimeout(timer)
    child.kill("SIGKILL")
    for (const call of pending.values()) call.reject(error ?? new Error("app-server closed"))
    pending.clear()
    if (error !== undefined) reject(error)
    else resolve(answer as T)
  }
  const timer = setTimeout(
    () => finish(new Error(`codex app-server did not answer within ${timeoutMs} ms`)),
    timeoutMs,
  )
  const write = (value: unknown): void => {
    child.stdin.write(`${JSON.stringify(value)}\n`)
  }
  const call = (method: string, params: unknown): Promise<Record<string, unknown>> => {
    if (settled) return Promise.reject(new Error("app-server closed"))
    const answer = Promise.withResolvers<Record<string, unknown>>()
    const id = next++
    pending.set(id, { method, resolve: answer.resolve, reject: answer.reject })
    write({ id, jsonrpc: "2.0", method, params })
    return answer.promise
  }
  let buffer = ""
  const decoder = new StringDecoder("utf8")
  child.stdout.on("data", (chunk: Buffer) => {
    buffer += decoder.write(chunk)
    let newline = buffer.indexOf("\n")
    while (!settled && newline >= 0) {
      const line = buffer.slice(0, newline)
      buffer = buffer.slice(newline + 1)
      newline = buffer.indexOf("\n")
      let message: JsonRpcMessage
      try {
        message = JSON.parse(line) as JsonRpcMessage
      } catch {
        continue
      }
      if (typeof message !== "object" || message === null || Array.isArray(message)) continue
      if (message.id !== undefined && message.method === undefined) {
        const waiting = pending.get(message.id)
        pending.delete(message.id)
        if (waiting === undefined) continue
        if (message.error !== undefined)
          waiting.reject(new Error(`${waiting.method}: ${message.error.message ?? "refused"}`))
        else waiting.resolve(message.result ?? {})
      } else if (message.id !== undefined) {
        write({ id: message.id, jsonrpc: "2.0", error: { code: -32601, message: "not supported" } })
      } else {
        try {
          notification(message)
        } catch (error) {
          finish(error instanceof Error ? error : new Error(String(error)))
        }
      }
    }
  })
  child.stderr.on("data", (chunk: Buffer) => {
    stderr = (stderr + chunk.toString()).slice(-2000)
  })
  child.stdin.on("error", (error) => finish(new Error(`app-server stdin: ${error.message}`)))
  child.on("error", (error) =>
    finish(new Error(`could not run ${command.executable} app-server: ${error.message}`)),
  )
  child.on("close", (code) =>
    finish(
      new Error(
        `${command.executable} app-server exited ${code} before answering: ${stderr.trim()}`,
      ),
    ),
  )
  void (async () => {
    await call("initialize", { clientInfo: { name: "claude-envoy", version: "1" } })
    write({ jsonrpc: "2.0", method: "initialized" })
    return run({ call })
  })().then(
    (answer) => finish(undefined, answer),
    (error: unknown) => finish(error instanceof Error ? error : new Error(String(error))),
  )
  return promise
}

export function askSideQuestion(
  command: CodexCommand,
  threadId: string,
  question: string,
  timeoutMs: number = SIDE_QUESTION_TIMEOUT_MS,
): Promise<string> {
  const managed = command.env["LEGION_CODEX_QUEUE_REMOTE"] !== undefined
  if (managed && !isCodexQueueRemote(command.env["LEGION_CODEX_QUEUE_REMOTE"])) {
    return Promise.reject(new Error("LEGION_CODEX_QUEUE_REMOTE must name an absolute Unix socket"))
  }
  const permissions = managed
    ? ["--strict-config", "--config", 'default_permissions="legion_side"']
    : []
  let forkId: string | undefined
  let turnId: string | undefined
  const answers: string[] = []
  const completed = Promise.withResolvers<string>()
  return appServer(
    command,
    ["--disable", "plugins", "--disable", "hooks", ...permissions],
    timeoutMs,
    async ({ call }) => {
      const fork = await call("thread/fork", {
        approvalPolicy: "never",
        ephemeral: true,
        excludeTurns: true,
        ...(managed ? {} : { sandbox: "read-only" }),
        threadId,
      })
      const thread = fork["thread"] as Record<string, unknown> | undefined
      forkId = typeof thread?.["id"] === "string" ? thread["id"] : undefined
      if (forkId === undefined) throw new Error("thread/fork answered no thread")
      const turn = await call("turn/start", {
        input: [{ text: question, text_elements: [], type: "text" }],
        threadId: forkId,
      })
      const started = turn["turn"] as Record<string, unknown> | undefined
      turnId = typeof started?.["id"] === "string" ? started["id"] : undefined
      return completed.promise
    },
    (message) => {
      const params = message.params ?? {}
      if (forkId === undefined || params["threadId"] !== forkId) return
      if (message.method === "item/completed") {
        const item = params["item"] as Record<string, unknown> | undefined
        if (item?.["type"] === "agentMessage" && typeof item["text"] === "string")
          answers.push(item["text"])
      } else if (message.method === "turn/completed") {
        const turn = params["turn"] as Record<string, unknown> | undefined
        if (turnId !== undefined && turn?.["id"] !== turnId) return
        if (turn?.["status"] === "failed") {
          const error = turn["error"] as { message?: string } | null | undefined
          throw new Error(`the side question's turn failed: ${error?.message ?? "no reason given"}`)
        }
        completed.resolve(answers.join("\n\n"))
      }
    },
  )
}
