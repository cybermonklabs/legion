import { spawn } from "node:child_process"
import { readFileSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AppServerConnection,
  appServerControlSocket,
  connectAppServerDaemon,
  daemonAnswers,
  startAppServer,
} from "./codex-app-server"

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

const QUEUE_MAX_MS = 30_000

// Codex's own words where `codex queue` would write through an embedded app server while the
// daemon runs beside it (tui/src/session_queue_commands.rs:51 at rust-v0.171.0).
const EMBEDDED_BESIDE_DAEMON =
  "cannot queue through an embedded app server while a local app-server daemon is running"

export async function queueMessage(
  command: CodexCommand,
  threadId: string,
  message: string,
  clientId: string,
): Promise<void> {
  const socket = appServerControlSocket(command.codexHome)
  let connection: AppServerConnection | undefined
  let abandoned = false
  const queue = async (): Promise<void> => {
    const daemon = await daemonAnswers(socket)
    const opened = daemon
      ? await connectAppServerDaemon(socket)
      : startAppServer(command.executable, childEnv(command))
    if (abandoned) {
      opened.close()
      return
    }
    connection = opened
    // `thread/queue/add` is one of Codex's experimental requests.
    await opened.request("initialize", {
      capabilities: { experimentalApi: true },
      clientInfo: { name: "codex-envoy-queue", version: "1" },
    })
    opened.notify("initialized")
    if (!daemon && (await daemonAnswers(socket))) throw new Error(EMBEDDED_BESIDE_DAEMON)
    await opened.request("thread/queue/add", {
      clientUserMessageId: clientId,
      input: [{ text: message, text_elements: [], type: "text" }],
      threadId,
    })
  }
  const queued = queue()
  queued.catch(() => undefined)
  const expired = Promise.withResolvers<never>()
  const timer = setTimeout(
    () => expired.reject(new Error(`Codex had not answered after ${QUEUE_MAX_MS} ms`)),
    QUEUE_MAX_MS,
  )
  try {
    await Promise.race([queued, expired.promise])
  } catch (error) {
    throw new Error(`could not queue the message: ${messageFor(error)}`)
  } finally {
    abandoned = true
    clearTimeout(timer)
    connection?.close()
  }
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
  return new Promise((resolve, reject) => {
    const child = spawn(
      command.executable,
      ["app-server", "--disable", "plugins", "--disable", "hooks"],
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
      } catch (error) {
        finish(error instanceof Error ? error : new Error(String(error)))
      }
    })()
  })
}
