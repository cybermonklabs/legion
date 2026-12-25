import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { StringDecoder } from "node:string_decoder"
import { z } from "zod"
import { QUEUE_RUN_MAX_MS } from "./codex-inbox"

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

export function queueMessage(
  command: CodexCommand,
  threadId: string,
  message: string,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn(
      command.executable,
      ["queue", "--thread", threadId, `--message=${message}`],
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
  let forkId: string | undefined
  let turnId: string | undefined
  const answers: string[] = []
  const completed = Promise.withResolvers<string>()
  return appServer(
    command,
    ["--disable", "plugins", "--disable", "hooks"],
    timeoutMs,
    async ({ call }) => {
      const fork = await call("thread/fork", {
        approvalPolicy: "never",
        ephemeral: true,
        excludeTurns: true,
        sandbox: "read-only",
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
