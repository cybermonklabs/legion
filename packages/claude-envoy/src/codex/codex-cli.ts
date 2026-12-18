import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { lstatSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AppServerConnection,
  appServerControlSocket,
  connectAppServerDaemon,
  daemonAnswers,
  startAppServer,
} from "./codex-app-server"

/**
 * The two things the Codex plugin asks of Codex itself: put a message into a running
 * session (an app server's `thread/queue/add`), and answer a side question in a throwaway copy of
 * the session's conversation (`codex app-server`'s `thread/fork`). Both run against the session's
 * own Codex home, with the same `codex` binary the session runs where they start one.
 */
export interface CodexCommand {
  readonly executable: string
  /** The session's Codex home, which the app server reads the session from. */
  readonly codexHome: string
  readonly env: Readonly<Record<string, string | undefined>>
}

/**
 * The environment the `codex` process `pid` started with, read from `/proc/<pid>/environ`, or
 * `fallback` where that file cannot be read (another platform, another user's process).
 *
 * Codex starts a plugin's MCP server with only the variables its manifest's `env_vars` names, so
 * this server's own environment lacks the ones Codex itself reads, among them the variable a
 * model provider's `env_key` names. A `codex app-server` run in that environment answers a side
 * question's turn ``Missing environment variable: `<env_key>` `` (measured on 0.154.0 against a
 * provider whose key is an environment variable). The process the session runs in has them.
 */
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

/** The longest one queue may take, from its first connection to Codex's answer, before it is
 *  abandoned and its write refused. */
const QUEUE_MAX_MS = 30_000

/** What `codex queue` answers where it would write through an app server of its own while the
 *  daemon, which runs the session's threads, runs beside it (tui/src/session_queue_commands.rs:51). */
const EMBEDDED_BESIDE_DAEMON =
  "cannot queue through an embedded app server while a local app-server daemon is running"

/**
 * Queues `message`, one input Codex takes (`fitArgument`), for the session `threadId` under the
 * client id `clientId`, which Codex keeps as the UserMessage's `client_id`: the line Codex later
 * writes for it names it by that id. It is `codex queue`'s request, `thread/queue/add`, sent as
 * `codex queue` sends it (tui/src/session_queue_commands.rs at rust-v0.171.0) but with this
 * plugin's own version-7 id, which `codex queue` makes itself: to the local app-server daemon
 * where one takes connections, else to a `codex app-server` of the plugin's own, refused where a
 * daemon came up meanwhile. The request is experimental, so the connection opts into Codex's
 * experimental API. Resolves once Codex has stored the line; rejects naming why otherwise, or
 * after `QUEUE_MAX_MS`, so the write is refused and sent again.
 */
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
  // Settled after the deadline, it answers nobody.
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

/** The longest message handed Codex as one input. Codex refuses an input of more than 2^20
 *  characters (`MAX_USER_INPUT_TEXT_CHARS`, protocol/src/user_input.rs:11), and a refused queue
 *  would fail on every resend of its frame; a message much longer than a page is kept whole in a
 *  file instead. */
const QUEUE_ARGUMENT_MAX_BYTES = 96 * 1024
/** How much of a longer message is quoted before the line naming the file holding all of it. */
const QUEUE_HEAD_CHARS = 8_000
/** The line `fitArgument` ends a message it cut with, around the message's size in bytes and the
 *  file that holds all of it. */
const SPILL_LINE = ["[This message is ", " bytes long; the whole of it is in ", ".]"] as const

/** What `fitArgument` writes after the start it keeps of a message it cut: a blank line, then the
 *  line naming the message's size in bytes and the file `file` that holds all of it. */
export function spilledEnding(bytes: number, file: string): string {
  return `\n\n${SPILL_LINE[0]}${bytes}${SPILL_LINE[1]}${file}${SPILL_LINE[2]}`
}

/** Where a text ends with `spilledEnding`: the index its blank line starts at, and the size in
 *  bytes and the file its last line names. */
export interface SpilledEndingAt {
  readonly start: number
  readonly bytes: number
  readonly file: string
}

/** The `spilledEnding` `text` ends with, or undefined where it ends with none: a blank line, then
 *  a last line that is the spill line's words around one or more ASCII digits and a file of at
 *  least one character. The last line runs from the last line break to the text's end, so it is
 *  found with one `lastIndexOf` and read forward once: a text that holds many starts of the line
 *  and no end of one is read in time that grows with its length. */
export function readSpilledEnding(text: string): SpilledEndingAt | undefined {
  const lineBreak = text.lastIndexOf("\n")
  if (lineBreak < 1 || text[lineBreak - 1] !== "\n") return undefined
  if (!text.startsWith(SPILL_LINE[0], lineBreak + 1)) return undefined
  const digits = lineBreak + 1 + SPILL_LINE[0].length
  let digitsEnd = digits
  // The size is ASCII digits only, 0x30 to 0x39, as a pattern's `\d` reads them.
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

/** The whole text `fitArgument` wrote to the file `ending` names, where that file still holds a
 *  text of the size `ending` names that opens with `head`, the start the argument kept; undefined
 *  where the file is gone or holds anything else. A caller reads only an ending whose text this
 *  plugin queued itself, since any other names a path of someone else's choosing. */
export function readSpilledText(ending: SpilledEndingAt, head: string): string | undefined {
  let text: string
  try {
    text = readFileSync(ending.file, "utf8")
  } catch {
    return undefined
  }
  return Buffer.byteLength(text) === ending.bytes && text.startsWith(head) ? text : undefined
}

/** The directory under the plugin's state directory `stateDirectory` that the plugin's queue
 *  spills a long text to (`fitArgument`). */
export function codexSpillDirectory(stateDirectory: string): string {
  return join(stateDirectory, "codex-long-messages")
}

/** The name `fitArgument` gives a file it spills to: when, in Unix milliseconds, and four random
 *  bytes. */
const SPILL_FILE_NAME = /^\d+-[0-9a-f]{8}\.txt$/

/** The `spilledEnding` `text` ends with, where it names a regular file in `directory` of the name
 *  `fitArgument` gives one, of the size the ending names, that holds a text opening with the
 *  start `text` keeps. Any other path is one a writer of the text chose, so it is neither read
 *  nor trusted. */
export function readSpilledFile(text: string, directory: string): SpilledEndingAt | undefined {
  const ending = readSpilledEnding(text)
  if (
    ending === undefined ||
    dirname(ending.file) !== directory ||
    !SPILL_FILE_NAME.test(basename(ending.file))
  ) {
    return undefined
  }
  try {
    const stat = lstatSync(ending.file)
    if (!stat.isFile() || stat.size !== ending.bytes) return undefined
  } catch {
    return undefined
  }
  return readSpilledText(ending, text.slice(0, ending.start)) === undefined ? undefined : ending
}

/**
 * `text` as one input the plugin queues: itself, or, past the bound, its start and a line naming a
 * file under `spillDirectory` that holds the whole of it. Throws when it is too long and there is
 * nowhere to put it.
 */
export function fitArgument(text: string, spillDirectory: string | undefined): string {
  if (Buffer.byteLength(text) <= QUEUE_ARGUMENT_MAX_BYTES) return text
  if (spillDirectory === undefined) {
    throw new Error(`the message is ${Buffer.byteLength(text)} bytes, over what one queue takes`)
  }
  mkdirSync(spillDirectory, { mode: 0o700, recursive: true })
  const file = join(spillDirectory, `${Date.now()}-${randomBytes(4).toString("hex")}.txt`)
  writeFileSync(file, text, { mode: 0o600 })
  return `${text.slice(0, QUEUE_HEAD_CHARS)}${spilledEnding(Buffer.byteLength(text), file)}`
}

/** How long a side question may run before it is abandoned. */
const SIDE_QUESTION_TIMEOUT_MS = 5 * 60_000

interface JsonRpcMessage {
  readonly id?: number
  readonly method?: string
  readonly params?: Record<string, unknown>
  readonly result?: Record<string, unknown>
  readonly error?: { readonly message?: string }
}

/**
 * Answers `question` in a throwaway copy of the session `threadId`'s conversation and resolves
 * with what the model wrote. The copy runs in a `codex app-server` of its own with plugins and
 * hooks off (so it registers nothing and runs none of this plugin), a read-only sandbox and no
 * approvals (so it can read files and change nothing), and `ephemeral`, so Codex keeps no
 * transcript of it. The session's own conversation is left as it was.
 */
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
    // A write to an app server that has died raises EPIPE here; its `close` says why it ended.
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
