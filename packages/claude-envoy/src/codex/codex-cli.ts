import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { isAbsolute, join } from "node:path"
import { QUEUE_RUN_MAX_MS } from "./codex-inbox"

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

function childEnv(command: CodexCommand): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [name, value] of Object.entries(command.env)) {
    if (value !== undefined) env[name] = value
  }
  env["CODEX_HOME"] = command.codexHome
  return env
}

export function isCodexQueueRemote(value: string | undefined): value is string {
  const scheme = "unix://"
  return value?.startsWith(scheme) === true && isAbsolute(value.slice(scheme.length))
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
  return new Promise((resolve, reject) => {
    const child = spawn(
      command.executable,
      ["app-server", "--disable", "plugins", "--disable", "hooks", ...permissions],
      { env: childEnv(command), stdio: ["pipe", "pipe", "pipe"] },
    )
    let settled = false
    let stderr = ""
    const finish = (error: Error | undefined, answer?: string): void => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      child.kill("SIGTERM")
      if (error !== undefined) reject(error)
      else resolve(answer ?? "")
    }
    const timer = setTimeout(
      () => finish(new Error(`the side question had no answer after ${timeoutMs} ms`)),
      timeoutMs,
    )
    let next = 1
    const pending = new Map<number, (message: JsonRpcMessage) => void>()
    const call = (method: string, params: unknown): Promise<Record<string, unknown>> =>
      new Promise((done, fail) => {
        const id = next++
        pending.set(id, (message) => {
          if (message.error !== undefined) {
            fail(new Error(`${method}: ${message.error.message ?? "refused"}`))
          } else done(message.result ?? {})
        })
        child.stdin.write(`${JSON.stringify({ id, jsonrpc: "2.0", method, params })}\n`)
      })
    let forkId: string | undefined
    let turnId: string | undefined
    const answers: string[] = []
    let buffer = ""
    child.stdout.on("data", (chunk: Buffer) => {
      buffer += chunk.toString()
      let newline = buffer.indexOf("\n")
      while (newline >= 0) {
        const line = buffer.slice(0, newline)
        buffer = buffer.slice(newline + 1)
        newline = buffer.indexOf("\n")
        let message: JsonRpcMessage
        try {
          message = JSON.parse(line) as JsonRpcMessage
        } catch {
          continue
        }
        if (message.id !== undefined && message.method === undefined) {
          pending.get(message.id)?.(message)
          pending.delete(message.id)
          continue
        }
        const params = message.params ?? {}
        if (params["threadId"] !== forkId) continue
        if (message.method === "item/completed") {
          const item = params["item"] as Record<string, unknown> | undefined
          if (item?.["type"] === "agentMessage" && typeof item["text"] === "string") {
            answers.push(item["text"])
          }
        } else if (message.method === "turn/completed") {
          const turn = params["turn"] as Record<string, unknown> | undefined
          if (turnId === undefined || turn?.["id"] === turnId) {
            const status = turn?.["status"]
            if (status === "failed") {
              const error = turn?.["error"] as { message?: string } | null | undefined
              finish(
                new Error(
                  `the side question's turn failed: ${error?.message ?? "no reason given"}`,
                ),
              )
            } else finish(undefined, answers.join("\n\n"))
          }
        }
      }
    })
    child.stderr.on("data", (chunk: Buffer) => {
      stderr = (stderr + chunk.toString()).slice(-2000)
    })
    child.stdin.on("error", () => undefined)
    child.on("error", (error) =>
      finish(new Error(`could not run ${command.executable} app-server: ${error.message}`)),
    )
    child.on("close", (code) => {
      finish(
        new Error(
          `${command.executable} app-server exited ${code} before answering: ${stderr.trim()}`,
        ),
      )
    })
    void (async () => {
      try {
        await call("initialize", { clientInfo: { name: "claude-envoy-btw", version: "1" } })
        child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "initialized" })}\n`)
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
      } catch (error) {
        finish(error instanceof Error ? error : new Error(String(error)))
      }
    })()
  })
}
