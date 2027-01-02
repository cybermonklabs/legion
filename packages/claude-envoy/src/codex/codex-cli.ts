import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { closeSync, fsyncSync, mkdirSync, openSync, readFileSync, writeSync } from "node:fs"
import { join } from "node:path"
import { cutText, tailStart } from "@legion/contracts/text-cut"
import { messageFor } from "@legion/envoy-client/errors"
import { REPEAT_LINES } from "@legion/envoy-client/host/identity"
import { z } from "zod"
import { readKeptTextSync } from "../kept-file"
import { QUEUE_RUN_MAX_MS } from "./codex-run-claims"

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

const QUEUE_FULL_STDERR =
  "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)\n"

export function queueMessage(
  command: CodexCommand,
  threadId: string,
  message: string,
): Promise<void> {
  return runQueue(
    `${command.executable} queue`,
    command.executable,
    ["queue", "--thread", threadId, `--message=${message}`],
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
        const combined = `${stdout}${stderr}`.trim()
        const said = combined.slice(tailStart(combined, Math.max(0, combined.length - 500)))
        reject(new Failure(`${name} exited ${signal ?? code}: ${said}`))
      }
    })
  })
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
  return `${cutText(text, QUEUE_HEAD_CHARS)}${repeatEnding(text)}${ending}`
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
    const combined = stderr + chunk
    stderr = combined.slice(tailStart(combined, Math.max(0, combined.length - 2000)))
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
  const settings = ["--config", "tools.experimental_request_user_input.enabled=false"]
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
      sandbox: "read-only",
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
