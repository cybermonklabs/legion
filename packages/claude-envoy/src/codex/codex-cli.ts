import { execFileSync, spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { closeSync, fsyncSync, mkdirSync, openSync, readFileSync, writeSync } from "node:fs"
import { lstat, readdir, rename, rm, stat } from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { dirname, isAbsolute, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { REPEAT_LINES } from "@legion/envoy-client/host/identity"
import { z } from "zod"
import { readKeptTextSync } from "../kept-file"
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
import { QUEUE_RUN_MAX_MS } from "./codex-run-claims"

const UNIX_REMOTE_PREFIX = "unix://"

export interface CodexCommand {
  readonly executable: string
  readonly codexHome: string
  readonly env: Readonly<Record<string, string | undefined>>
}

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

const MAX_HOST_ANCESTORS = 16

export function hostProcessId(
  comm: string,
  readComm: (pid: number) => string | undefined = platformReadComm,
  readParent: (pid: number) => number | undefined = platformReadParent,
  startPid: number = process.ppid,
): number | undefined {
  let pid: number | undefined = startPid
  for (let step = 0; pid !== undefined && pid > 1 && step < MAX_HOST_ANCESTORS; step++) {
    if (readComm(pid) === comm) return pid
    pid = readParent(pid)
  }
  return undefined
}

function procReadComm(pid: number): string | undefined {
  try {
    return readFileSync(`/proc/${pid}/comm`, "utf8").trim()
  } catch {
    return undefined
  }
}

function procReadParent(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
    const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1])
    return Number.isInteger(parent) ? parent : undefined
  } catch {
    return undefined
  }
}

function psReadComm(pid: number): string | undefined {
  try {
    return (
      execFileSync("ps", ["-p", String(pid), "-o", "ucomm="], {
        timeout: 5_000,
        stdio: ["ignore", "pipe", "ignore"],
      })
        .toString("utf8")
        .trim() || undefined
    )
  } catch {
    return undefined
  }
}

function psReadParent(pid: number): number | undefined {
  try {
    const ppid = Number(
      execFileSync("ps", ["-p", String(pid), "-o", "ppid="], {
        timeout: 5_000,
        stdio: ["ignore", "pipe", "ignore"],
      })
        .toString("utf8")
        .trim(),
    )
    return Number.isInteger(ppid) && ppid > 0 ? ppid : undefined
  } catch {
    return undefined
  }
}

const platformReadComm = process.platform === "linux" ? procReadComm : psReadComm
const platformReadParent = process.platform === "linux" ? procReadParent : psReadParent

const CTL_KERN = 1
const KERN_PROCARGS2 = 49
const MAX_PROCARGS = 1024 * 1024

export function hostProcessEnv(
  pid: number,
  read?: (path: string) => string,
): Readonly<Record<string, string | undefined>> | undefined {
  const sentinel: Readonly<Record<string, string | undefined>> = {}
  const result =
    read !== undefined ? codexProcessEnv(pid, sentinel, read) : codexProcessEnv(pid, sentinel)
  if (result !== sentinel) return result
  if (read !== undefined) return undefined
  return darwinProcessEnv(pid)
}

export function parseProcArgs2(
  data: Uint8Array,
  length: number,
): Readonly<Record<string, string | undefined>> | undefined {
  if (!Number.isInteger(length) || length < 4 || length > data.length) return undefined
  const view = new DataView(data.buffer, data.byteOffset, length)
  const argc = view.getUint32(0, true)
  if (argc > 10_000) return undefined
  let pos = 4
  while (pos < length && data[pos] !== 0) pos++
  while (pos < length && data[pos] === 0) pos++
  for (let i = 0; i < argc && pos < length; i++) {
    while (pos < length && data[pos] !== 0) pos++
    pos++
  }
  const env: Record<string, string> = {}
  while (pos < length) {
    let end = pos
    while (end < length && data[end] !== 0) end++
    if (end >= length) return undefined
    if (end <= pos) break
    const entry = new TextDecoder().decode(data.subarray(pos, end))
    const eq = entry.indexOf("=")
    if (eq > 0) env[entry.slice(0, eq)] = entry.slice(eq + 1)
    pos = end + 1
  }
  return Object.keys(env).length === 0 ? undefined : env
}

export function darwinProcessEnv(
  pid: number,
  read?: (mib: readonly number[], maxSize: number) => Uint8Array | undefined,
): Readonly<Record<string, string | undefined>> | undefined {
  let reader = read
  if (reader === undefined) {
    if (process.platform !== "darwin") return undefined
    reader = nativeSysctlReader()
    if (reader === undefined) return undefined
  }
  const data = reader([CTL_KERN, KERN_PROCARGS2, pid], MAX_PROCARGS)
  if (data === undefined) return undefined
  return parseProcArgs2(data, data.length)
}

interface SysctlLib {
  symbols: {
    sysctl(
      name: number,
      namelen: number,
      oldp: number | null,
      oldlenp: number,
      newp: null,
      newlen: number,
    ): number
  }
  close(): void
}

interface BunFFI {
  dlopen(
    path: string,
    symbols: Record<string, { args: readonly number[]; returns: number }>,
  ): SysctlLib
  FFIType: {
    readonly ptr: number
    readonly u32: number
    readonly u64: number
    readonly i32: number
  }
  ptr(value: ArrayBufferView): number
}

function nativeSysctlReader():
  | ((mib: readonly number[], maxSize: number) => Uint8Array | undefined)
  | undefined {
  let ffi: BunFFI
  try {
    ffi = require("bun:ffi") as unknown as BunFFI
  } catch {
    return undefined
  }
  const { dlopen, FFIType, ptr: ptrOf } = ffi
  return (mib, maxSize) => {
    let lib: SysctlLib | undefined
    try {
      lib = dlopen("libSystem.B.dylib", {
        sysctl: {
          args: [FFIType.ptr, FFIType.u32, FFIType.ptr, FFIType.ptr, FFIType.ptr, FFIType.u64],
          returns: FFIType.i32,
        },
      })
      const mibArr = new Int32Array(mib)
      const sizeOut = new BigUint64Array(1)
      if (lib.symbols.sysctl(ptrOf(mibArr), mib.length, null, ptrOf(sizeOut), null, 0) !== 0)
        return undefined
      const size = Number(sizeOut[0])
      if (size < 4 || size > maxSize) return undefined
      const buf = new Uint8Array(size)
      sizeOut[0] = BigInt(size)
      if (lib.symbols.sysctl(ptrOf(mibArr), mib.length, ptrOf(buf), ptrOf(sizeOut), null, 0) !== 0)
        return undefined
      return buf.subarray(0, Number(sizeOut[0]))
    } catch {
      return undefined
    } finally {
      try {
        lib?.close()
      } catch {}
    }
  }
}

export function childEnv(command: Pick<CodexCommand, "codexHome" | "env">): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [name, value] of Object.entries(command.env)) {
    if (value !== undefined) env[name] = value
  }
  env["CODEX_HOME"] = command.codexHome
  return env
}

export class CodexQueueRefusedError extends Error {
  override readonly name = "CodexQueueRefusedError"
}

export class CodexQueueUnansweredError extends Error {
  override readonly name = "CodexQueueUnansweredError"
}

const QUEUE_FULL_STDERR =
  "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)\n"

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
  return runQueue(
    `${command.executable} queue`,
    command.executable,
    ["queue", ...endpoint, "--thread", threadId, `--message=${message}`],
    childEnv(command),
  )
}

export function runQueue(
  name: string,
  executable: string,
  args: readonly string[],
  env: Record<string, string>,
  onStderr?: (text: string) => void,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn(executable, args, { env, stdio: ["ignore", "pipe", "pipe"] })
    let stdout = ""
    let stderr = ""
    child.stdout.on("data", (chunk: Buffer) => {
      stdout += chunk.toString()
    })
    child.stderr.on("data", (chunk: Buffer) => {
      const text = chunk.toString()
      stderr += text
      onStderr?.(text)
    })
    const timer = setTimeout(() => child.kill("SIGKILL"), QUEUE_RUN_MAX_MS)
    child.on("error", (error) => {
      clearTimeout(timer)
      reject(new Error(`could not run ${name}: ${error.message}`))
    })
    child.on("close", (code, signal) => {
      clearTimeout(timer)
      if (code === 0) resolve()
      else {
        const refused =
          code === 1 && signal === null && stdout === "" && stderr === QUEUE_FULL_STDERR
        const Failure = refused ? CodexQueueRefusedError : Error
        const said = `${stdout}${stderr}`.trim().slice(-500)
        reject(new Failure(`${name} exited ${signal ?? code}: ${said}`))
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

export interface CodexQueueAdd {
  readonly remote: string
  readonly threadId: string
  readonly text: string
  readonly clientId: string
  readonly bound?: AbortSignal
  readonly beforeAdd?: (requireOpen: () => undefined) => void | Promise<void>
  readonly refused?: () => Promise<void>
  readonly accepted?: () => Promise<void>
}

export async function addToCodexQueue({
  remote,
  threadId,
  text,
  clientId,
  bound = AbortSignal.timeout(QUEUE_RUN_MAX_MS),
  beforeAdd,
  refused: onRefused,
  accepted: onAccepted,
}: CodexQueueAdd): Promise<void> {
  let submitted = false
  let refused = false
  bound.throwIfAborted()
  const socket = new NativeWebSocket("ws://localhost/", {
    createConnection: () => createConnection(remote.slice(UNIX_REMOTE_PREFIX.length)),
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
        if (beforeAdd !== undefined) await beforeAdd(requireOpenQueue)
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
          refused = result === undefined && QueueAddRefusedBeforeAdmission.safeParse(error).success
          if (refused) await onRefused?.()
          const Refusal = refused ? CodexQueueRefusedError : Error
          throw new Refusal("Codex refused the relay delivery")
        }
        const accepted = QueueAccepted.parse(result)
        if (accepted.queuedSubmission.clientUserMessageId !== clientId) {
          throw new Error("Codex answered for a different relay delivery")
        }
        await onAccepted?.()
        reply.resolve()
      }
    } catch (error) {
      reply.reject(error)
    }
  })
  socket.on("error", () => reply.reject(new Error("The private Codex queue could not be reached")))
  socket.on("close", () =>
    reply.reject(new Error("The private Codex queue closed before replying")),
  )
  try {
    await reply.promise
  } catch (error) {
    if (!submitted || refused) throw error
    throw new CodexQueueUnansweredError(messageFor(error), { cause: error })
  } finally {
    bound.removeEventListener("abort", stop)
    socket.terminate()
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
  clientId: string = admission?.clientId ?? Bun.randomUUIDv7(),
): Promise<void> {
  if (!isCodexQueueRemote(remote)) throw new Error("The Codex relay requires a private Unix queue")
  const parent = await stat(dirname(remote.slice(UNIX_REMOTE_PREFIX.length)))
  if (
    !parent.isDirectory() ||
    (parent.mode & 0o777) !== 0o700 ||
    parent.uid !== process.getuid?.()
  ) {
    throw new Error("The Codex queue directory must be private and owned by the worker")
  }
  const bound = AbortSignal.any([signal, AbortSignal.timeout(QUEUE_RUN_MAX_MS)])
  bound.throwIfAborted()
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
  const receipt = JSON.stringify({ threadId, deliveryKey, prepared })
  const add = { remote, threadId, text, clientId, bound }
  if (admission !== undefined) {
    await addToCodexQueue({
      ...add,
      beforeAdd: (requireOpen) =>
        withStagedStateFile(file, receipt, (placeReceipt) =>
          admission.attempt(requireOpen, placeReceipt),
        ),
      refused: () => admission.retry(),
      accepted: () => admission.accept(),
    })
    return
  }
  await writeAtomicStateFile(file, receipt)
  try {
    await addToCodexQueue(add)
  } catch (error) {
    if (!(error instanceof CodexQueueUnansweredError)) await rm(file, { force: true })
    throw error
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

const REPEAT_ENDINGS = REPEAT_LINES.map((line) => `\n${line}`)

const repeatEnding = (text: string, end: number = text.length): string =>
  REPEAT_ENDINGS.find((ending) => text.endsWith(ending, end)) ?? ""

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
  const end = lineBreak - 1
  return {
    bytes: Number(text.slice(digits, digitsEnd)),
    file: text.slice(file, fileEnd),
    start: end - repeatEnding(text, end).length,
  }
}

export function saysRepeat(text: string): boolean {
  const spilled = readSpilledEnding(text)
  return spilled === undefined
    ? repeatEnding(text) !== ""
    : REPEAT_ENDINGS.some((ending) => text.startsWith(ending, spilled.start))
}

export function readSpilledText(
  { file, bytes }: SpilledEndingAt,
  head: string,
): string | undefined {
  const text = readKeptTextSync(file, (whole) => {
    const held = Buffer.byteLength(whole)
    if (held !== bytes) throw new Error(`it holds ${held} bytes of ${bytes}`)
    return whole
  })
  return text?.startsWith(head) === true ? text : undefined
}

export function fitArgument(text: string, spillDirectory: string | undefined): string {
  if (Buffer.byteLength(text) <= QUEUE_ARGUMENT_MAX_BYTES) return text
  if (spillDirectory === undefined) {
    throw new Error(`the message is ${Buffer.byteLength(text)} bytes, over what codex queue takes`)
  }
  mkdirSync(spillDirectory, { mode: 0o700, recursive: true })
  const file = join(spillDirectory, `${Date.now()}-${randomBytes(4).toString("hex")}.txt`)
  const fd = openSync(file, "wx", 0o600)
  try {
    const bytes = Buffer.from(text, "utf8")
    for (let at = 0; at < bytes.length; ) at += writeSync(fd, bytes, at, bytes.length - at)
    fsyncSync(fd)
  } finally {
    closeSync(fd)
  }
  const ending = spilledEnding(Buffer.byteLength(text), file)
  return `${text.slice(0, QUEUE_HEAD_CHARS)}${repeatEnding(text)}${ending}`
}

const SIDE_QUESTION_TIMEOUT_MS = 5 * 60_000

interface JsonRpcMessage {
  readonly id?: number
  readonly method?: string
  readonly params?: Record<string, unknown>
  readonly result?: Record<string, unknown>
  readonly error?: { readonly message?: string }
}

interface CodexAppServer {
  call(method: string, params: unknown): Promise<Record<string, unknown>>
  readonly ended: Promise<Error>
  end(): void
}

function startAppServer(
  command: CodexCommand,
  client: string,
  options: {
    readonly settings?: readonly string[]
    readonly experimentalApi?: true
    readonly heard?: (method: string, params: Record<string, unknown>) => void
  },
): CodexAppServer {
  const child = spawn(
    command.executable,
    ["app-server", "--disable", "plugins", "--disable", "hooks", ...(options.settings ?? [])],
    { env: childEnv(command), stdio: ["pipe", "pipe", "pipe"] },
  )
  const ended = Promise.withResolvers<Error>()
  const pending = new Map<number, PromiseWithResolvers<Record<string, unknown>>>()
  let failure: Error | undefined
  const fail = (error: Error): void => {
    failure ??= error
    ended.resolve(failure)
    for (const { reject } of pending.values()) reject(failure)
    pending.clear()
  }
  let stderr = ""
  let buffer = ""
  let next = 1
  const send = (message: object): void => {
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`)
  }
  const request = (method: string, params: unknown): Promise<Record<string, unknown>> => {
    if (failure !== undefined) return Promise.reject(failure)
    const id = next++
    const answer = Promise.withResolvers<Record<string, unknown>>()
    pending.set(id, answer)
    send({ id, method, params })
    return answer.promise.catch((error: unknown) => {
      throw new Error(`${method}: ${messageFor(error)}`, { cause: error })
    })
  }
  child.stdout.setEncoding("utf8").on("data", (chunk: string) => {
    buffer += chunk
    const lines = buffer.split("\n")
    buffer = lines.pop() ?? ""
    for (const line of lines) {
      let message: JsonRpcMessage
      try {
        message = JSON.parse(line) as JsonRpcMessage
      } catch {
        continue
      }
      if (message.method !== undefined) options.heard?.(message.method, message.params ?? {})
      else if (message.id !== undefined) {
        const answer = pending.get(message.id)
        pending.delete(message.id)
        if (message.error === undefined) answer?.resolve(message.result ?? {})
        else answer?.reject(new Error(message.error.message ?? "refused"))
      }
    }
  })
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    stderr = (stderr + chunk).slice(-2000)
  })
  child.stdin.on("error", () => undefined)
  child.on("error", (error) =>
    fail(new Error(`could not run ${command.executable} app-server: ${error.message}`)),
  )
  child.on("close", (code) =>
    fail(
      new Error(
        `${command.executable} app-server exited ${code} before answering: ${stderr.trim()}`,
      ),
    ),
  )
  const ready = request("initialize", {
    clientInfo: { name: client, version: "1" },
    ...(options.experimentalApi === true ? { capabilities: { experimentalApi: true } } : {}),
  }).then(() => send({ method: "initialized" }))
  ready.catch(() => undefined)
  return {
    call: (method, params) => ready.then(() => request(method, params)),
    ended: ended.promise,
    end: () => {
      child.kill("SIGTERM")
    },
  }
}

export async function askSideQuestion(
  command: CodexCommand,
  threadId: string,
  question: string,
  timeoutMs: number = SIDE_QUESTION_TIMEOUT_MS,
): Promise<string> {
  const managed = command.env["LEGION_CODEX_QUEUE_REMOTE"] !== undefined
  if (managed && !isCodexQueueRemote(command.env["LEGION_CODEX_QUEUE_REMOTE"])) {
    throw new Error("LEGION_CODEX_QUEUE_REMOTE must name an absolute Unix socket")
  }
  const answered = Promise.withResolvers<string>()
  const answers: string[] = []
  let forkId: string | undefined
  let turnId: string | undefined
  const heard = (method: string, params: Record<string, unknown>): void => {
    if (params["threadId"] !== forkId) return
    if (method === "item/completed") {
      const item = params["item"] as Record<string, unknown> | undefined
      if (item?.["type"] === "agentMessage" && typeof item["text"] === "string") {
        answers.push(item["text"])
      }
    } else if (method === "turn/completed") {
      const turn = params["turn"] as Record<string, unknown> | undefined
      if (turnId !== undefined && turn?.["id"] !== turnId) return
      if (turn?.["status"] === "failed") {
        const error = turn["error"] as { message?: string } | null | undefined
        answered.reject(
          new Error(`the side question's turn failed: ${error?.message ?? "no reason given"}`),
        )
      } else answered.resolve(answers.join("\n\n"))
    }
  }
  const settings = [
    "--config",
    "tools.experimental_request_user_input.enabled=false",
    ...(managed ? ["--strict-config", "--config", 'default_permissions="legion_side"'] : []),
  ]
  const server = startAppServer(command, "claude-envoy-btw", { settings, heard })
  const timer = setTimeout(
    () => answered.reject(new Error(`the side question had no answer after ${timeoutMs} ms`)),
    timeoutMs,
  )
  void server.ended.then(answered.reject)
  const ask = async (): Promise<void> => {
    const fork = await server.call("thread/fork", {
      approvalPolicy: "never",
      ephemeral: true,
      excludeTurns: true,
      ...(managed ? {} : { sandbox: "read-only" }),
      threadId,
    })
    const thread = fork["thread"] as Record<string, unknown> | undefined
    forkId = typeof thread?.["id"] === "string" ? thread["id"] : undefined
    if (forkId === undefined) throw new Error("thread/fork answered no thread")
    const turn = await server.call("turn/start", {
      input: [{ text: question, text_elements: [], type: "text" }],
      threadId: forkId,
    })
    const started = turn["turn"] as Record<string, unknown> | undefined
    turnId = typeof started?.["id"] === "string" ? started["id"] : undefined
  }
  ask().catch(answered.reject)
  try {
    return await answered.promise
  } finally {
    clearTimeout(timer)
    server.end()
  }
}

const QUEUE_READ_MAX_MS = 10_000
const QUEUE_PAGE = 100

const QueuePage = z.object({
  data: z.array(
    z.object({
      id: z.string(),
      clientUserMessageId: z.string().nullish(),
      input: z.array(z.object({ text: z.string().optional() }).passthrough()),
    }),
  ),
  nextCursor: z.string().nullish(),
})

const QueueRemoval = z.object({ deleted: z.boolean() })

export interface QueuedInput {
  readonly id: string
  readonly clientId: string | undefined
  readonly text: string
}

export interface CodexQueueReader {
  list(threadId: string): Promise<readonly QueuedInput[]>
  remove(threadId: string, queuedId: string): Promise<boolean>
  end(): void
}

export function codexQueueReader(command: CodexCommand): CodexQueueReader {
  const server = startAppServer(command, "claude-envoy-queue", { experimentalApi: true })
  const call = async (method: string, params: unknown): Promise<Record<string, unknown>> => {
    const late = Promise.withResolvers<never>()
    const timer = setTimeout(
      () => late.reject(new Error(`${method} had no answer after ${QUEUE_READ_MAX_MS} ms`)),
      QUEUE_READ_MAX_MS,
    )
    try {
      return await Promise.race([server.call(method, params), late.promise])
    } finally {
      clearTimeout(timer)
    }
  }
  const list: CodexQueueReader["list"] = async (threadId) => {
    const inputs: QueuedInput[] = []
    let cursor: string | null | undefined
    do {
      let page: z.output<typeof QueuePage>
      try {
        const read = await call("thread/queue/list", { threadId, cursor, limit: QUEUE_PAGE })
        page = QueuePage.parse(read)
      } catch (error) {
        const said = messageFor(error)
        if (
          said === `thread/queue/list: thread not found: ${threadId}` ||
          said.endsWith(`no rollout found for thread id ${threadId}`) ||
          said.startsWith(`thread/queue/list: session ${threadId} is archived.`)
        ) {
          return []
        }
        throw error
      }
      for (const { id, clientUserMessageId, input } of page.data) {
        const text = input.map((part) => part.text ?? "").join("")
        inputs.push({ id, clientId: clientUserMessageId ?? undefined, text })
      }
      cursor = page.nextCursor
    } while (typeof cursor === "string")
    return inputs
  }
  const remove: CodexQueueReader["remove"] = async (threadId, queuedSubmissionId) => {
    const answer = await call("thread/queue/delete", { threadId, queuedSubmissionId })
    return QueueRemoval.parse(answer).deleted
  }
  return {
    list,
    remove,
    end: server.end,
  }
}
