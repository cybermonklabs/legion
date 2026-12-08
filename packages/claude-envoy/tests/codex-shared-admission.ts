// The served fixture of the native Send proof's shared-app-server cases (`codexShared*` in
// scripts/e2e/lib/session-recovery-codex-shared.ts); nothing else runs it. Only the model is a
// stand-in: the published Codex 0.173.0 that `LEGION_TEST_CODEX_SHARED_BINARY` names runs a plain
// `codex` client in a terminal of its own, whose thread runs in the shared app server
// (`codex app-server --managed-daemon`), with the Codex plugin built from this checkout
// (`LEGION_TEST_CODEX_PLUGIN`) installed through the host's own marketplace commands and pointed at
// the served stack (`LEGION_TEST_ENVOY_CONFIG`, which the daemon passes on as `ENVOY_CONFIG_FILE`,
// with the caller's `ENVOY_HEARTBEAT_MS`, the run's heartbeat, where it sets one).
//
//   codex-shared-admission.ts trusted|untrusted|control [--force-ready]
//
// - trusted: every hook of the plugin is trusted.
// - untrusted: every hook of the plugin but `UserPromptSubmit` is trusted, so the thread still
//   registers (its `SessionStart` hook writes the record the plugin reads); the client's own hook
//   review is left with "Continue without trusting".
// - control: the plugin's `UserPromptSubmit` hook is taken out of the installed plugin, every other
//   hook is trusted, and the plugin's admission readiness answers ready.
// - `--force-ready`, with untrusted only: the plugin's admission readiness answers ready.
// Readiness is forced in this fixture's installed copy of `dist/envoy-channel.js` alone, whose
// `nativeAdmissionReady` then returns true at once; the shipped bundle has no such switch.
//
// A wrapper around the shipped admission hook records each `UserPromptSubmit` decision, and a
// prelude of the installed `dist/envoy-channel.js` records each plugin process with its parent and
// copies each line it writes on stderr to `plugin-stderr/<pid>.log` under the fixture's evidence.
// Once the thread's first turn has ended, the fixture prints one `served-codex-shared-ready` record
// with the thread id (the Dispatch session id), the processes and the paths the driver reads, and
// the plugin's own refusal texts. It then reads one JSON command per line on stdin until EOF, and
// answers each with one record that carries the command's `sequence`:
//
//   {"op":"queue","sequence":<n>,"text":"...","dispatchMessageId":"..."}
//     runs `codex queue` for the thread with `text`, as that Dispatch message's marked prompt when
//     `dispatchMessageId` is given, and prints `served-codex-queued` or `served-codex-queue-failed`.
//   {"op":"end","sequence":<n>}
//     ends the shared app server as a killed process ends (`endAppServer`), and prints
//     `served-codex-app-server-ended` with each process it ended.
//   {"op":"resume","sequence":<n>,"admission":"trusted"|"untrusted"}
//     starts the daemon again on the same Codex home and resumes the thread in a new plain client
//     (`resumeThread`), with the plugin's `UserPromptSubmit` hook no longer trusted where
//     `admission` is untrusted, and prints `served-codex-resumed` with the new app server, its
//     plugin server and the client.
//
// At EOF, and on any failure, it stops the client, the daemon and its app server, the daemon's
// updater and every plugin process, each by its exact pid and start, then prints its result.
import {
  appendFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  writeFileSync,
} from "node:fs"
import { tmpdir } from "node:os"
import { basename, dirname, join, resolve } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import type { Subprocess } from "bun"
import { z } from "zod"
import { admissionHookResolved } from "../src/codex/codex-admission"
import {
  type CodexCommand,
  listNativeHooks,
  type NativeHook,
  queueMessage,
} from "../src/codex/codex-cli"
import { dispatchPrompt } from "../src/codex/codex-message-id"
import { sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { CODEX_ADMISSION_REFUSAL, codexCommandRefusal } from "../src/codex/codex-user-turns"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const USAGE = "usage: codex-shared-admission.ts trusted|untrusted|control [--force-ready]"
const [capabilityArgument, flag, ...extra] = process.argv.slice(2)
const parsedCapability = z.enum(["trusted", "untrusted", "control"]).safeParse(capabilityArgument)
if (
  !parsedCapability.success ||
  extra.length > 0 ||
  (flag !== undefined && (flag !== "--force-ready" || parsedCapability.data !== "untrusted"))
)
  throw new Error(USAGE)
const capability = parsedCapability.data
const readyForced = capability === "control" || flag === "--force-ready"
const codex = z.string().startsWith("/").parse(process.env["LEGION_TEST_CODEX_SHARED_BINARY"])
const built = z.string().min(1).parse(process.env["LEGION_TEST_CODEX_PLUGIN"])
const envoyConfig = z.string().min(1).parse(process.env["LEGION_TEST_ENVOY_CONFIG"])

// Short names: Codex binds its daemon's control socket under the Codex home, and a socket path
// longer than 107 bytes cannot bind.
const root = mkdtempSync(join(tmpdir(), "csa-"))
const home = join(root, "h")
const codexHome = join(root, "c")
const market = join(root, "m")
const cwd = join(root, "w")
const plugin = join(market, "plugins", "codex-envoy")
const marketName = "shared-proof"
const installed = join(codexHome, "plugins", "cache", marketName, "codex-envoy", "1.0.0")
const stateDirectory = join(codexHome, "plugins", "data", `codex-envoy-${marketName}`)
const decisions = join(root, "decisions.jsonl")
const launchLog = join(root, "plugin-processes.jsonl")
const pluginStderr = join(root, "plugin-stderr")
const modelRequests = join(root, "model-request-identities.jsonl")
const terminalLog = join(root, "terminal.log")
const env: Record<string, string> = {
  ...NO_TRANSPILER_CACHE,
  HOME: home,
  CODEX_HOME: codexHome,
  // The plugin's MCP server and hooks run `bun`.
  PATH: `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`,
  TMPDIR: join(root, "t"),
  TERM: "xterm-256color",
  LANG: "C.UTF-8",
  XDG_CONFIG_HOME: join(home, ".config"),
  XDG_STATE_HOME: join(home, ".local", "state"),
  ENVOY_CONFIG_FILE: envoyConfig,
  ...(process.env["ENVOY_HEARTBEAT_MS"] === undefined
    ? {}
    : { ENVOY_HEARTBEAT_MS: process.env["ENVOY_HEARTBEAT_MS"] }),
}
const command: CodexCommand = { executable: codex, codexHome, env }
for (const directory of [
  home,
  codexHome,
  cwd,
  env["TMPDIR"] ?? "",
  join(market, ".agents", "plugins"),
])
  mkdirSync(directory, { recursive: true })
// With this Codex home, so the version check writes nothing under the caller's.
const version = Bun.spawnSync([codex, "--version"], { env, cwd, stderr: "ignore" })
  .stdout.toString()
  .trim()
if (version !== "codex-cli 0.173.0")
  throw new Error(`LEGION_TEST_CODEX_SHARED_BINARY printed "${version}", not codex-cli 0.173.0`)

const emit = (record: object): void => {
  console.log(JSON.stringify(record))
}

async function until<T>(
  what: string,
  read: () => T | undefined | Promise<T | undefined>,
): Promise<T> {
  const end = Date.now() + 120_000
  for (;;) {
    const value = await read()
    if (value !== undefined) return value
    if (Date.now() >= end)
      throw new Error(`shared Codex fixture timed out: ${what}; evidence ${root}`)
    await Bun.sleep(50)
  }
}

interface ModelRequest {
  readonly thread: string | null
  readonly source: unknown
  readonly whole: string
}
const requests: ModelRequest[] = []
const model = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    if (request.method !== "POST") return Response.json({ data: [] })
    const body = (await request.json()) as {
      input?: unknown
      text?: { format?: { type?: string } }
    }
    const metadata = JSON.parse(request.headers.get("x-codex-turn-metadata") ?? "{}") as Record<
      string,
      unknown
    >
    const thread =
      request.headers.get("thread-id") ??
      (typeof metadata["thread_id"] === "string" ? metadata["thread_id"] : null)
    const identity = {
      thread_id: thread,
      turn_id: metadata["turn_id"] ?? request.headers.get("turn-id"),
      thread_source: metadata["thread_source"] ?? null,
    }
    appendFileSync(modelRequests, `${JSON.stringify(identity)}\n`)
    requests.push({
      thread,
      source: identity.thread_source,
      whole: JSON.stringify(body.input ?? []),
    })
    const number = requests.length
    // A thread title request asks for JSON; every other request gets one plain answer.
    const text =
      body.text?.format?.type === "json_schema"
        ? JSON.stringify({ title: "Shared Codex admission" })
        : "complete"
    const id = `response_${number}`
    const events = [
      { type: "response.created", response: { id } },
      {
        type: "response.output_item.done",
        item: {
          type: "message",
          id: `msg_${number}`,
          role: "assistant",
          status: "completed",
          content: [{ type: "output_text", text, annotations: [] }],
        },
      },
      {
        type: "response.completed",
        response: {
          id,
          usage: {
            input_tokens: 1,
            output_tokens: 1,
            total_tokens: 2,
            input_tokens_details: { cached_tokens: 0 },
            output_tokens_details: { reasoning_tokens: 0 },
          },
        },
      },
    ]
    return new Response(
      events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "content-type": "text/event-stream" } },
    )
  },
})

/** A live process: its start (`/proc/<pid>/stat` field 22), arguments and Codex home. */
interface Running {
  readonly pid: number
  readonly start: string
  readonly argv: readonly string[]
  readonly codexHome: string | undefined
}

/** The start (`/proc/<pid>/stat` field 22) of the process `pid`; undefined once it has exited
 *  (state Z or X) or when its stat cannot be read. */
function startOf(pid: number): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
    return fields[0] === "Z" || fields[0] === "X" ? undefined : fields[19]
  } catch {
    return undefined
  }
}

function running(pid: number): Running | undefined {
  const start = startOf(pid)
  if (start === undefined) return undefined
  try {
    return {
      pid,
      start,
      argv: readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0"),
      codexHome: readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .find((entry) => entry.startsWith("CODEX_HOME="))
        ?.slice("CODEX_HOME=".length),
    }
  } catch {
    return undefined
  }
}

const alive = (known: { pid: number; start: string }): boolean => startOf(known.pid) === known.start

/** Waits up to `ms` for the process to exit; true when it has. */
async function exited(known: { pid: number; start: string }, ms: number): Promise<boolean> {
  const end = Date.now() + ms
  while (alive(known)) {
    if (Date.now() >= end) return false
    await Bun.sleep(20)
  }
  return true
}

/** SIGKILL for the process with this exact pid and start, if it still runs, and its exit. */
async function kill(known: { pid: number; start: string }, what: string): Promise<void> {
  if (!alive(known)) return
  process.stderr.write(`shared Codex fixture: SIGKILL ${what} ${known.pid}\n`)
  signalProcess(known, "SIGKILL")
  if (!(await exited(known, 5_000))) throw new Error(`${what} ${known.pid} survived SIGKILL`)
}

/** Codex's own `config/batchWrite`, through a `codex app-server` of this fixture's own. */
async function batchWrite(edits: readonly object[]): Promise<void> {
  const server = Bun.spawn([codex, "app-server"], {
    env,
    cwd,
    stdin: "pipe",
    stdout: "pipe",
    stderr: Bun.file(join(root, "config-write-stderr.log")),
  })
  const answers = new Map<number, { error?: { message: string } }>()
  const reading = (async () => {
    const decoder = new TextDecoder()
    let buffer = ""
    for await (const chunk of server.stdout) {
      buffer += decoder.decode(chunk, { stream: true })
      for (let end = buffer.indexOf("\n"); end >= 0; end = buffer.indexOf("\n")) {
        const line = buffer.slice(0, end)
        buffer = buffer.slice(end + 1)
        try {
          const message = JSON.parse(line) as { id?: number; error?: { message: string } }
          if (typeof message.id === "number") answers.set(message.id, message)
        } catch {
          // A line that is not JSON-RPC answers no call.
        }
      }
    }
  })()
  const call = async (id: number, method: string, params: object) => {
    server.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    server.stdin.flush()
    const answer = await until(`Codex's answer to ${method}`, () => answers.get(id))
    if (answer.error !== undefined) throw new Error(`${method}: ${answer.error.message}`)
  }
  try {
    await call(1, "initialize", {
      clientInfo: { name: "codex-shared-admission", version: "1" },
      capabilities: { experimentalApi: true },
    })
    server.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "initialized" })}\n`)
    await call(2, "config/batchWrite", { edits })
  } finally {
    server.kill("SIGKILL")
    await server.exited
    await reading.catch(() => undefined)
  }
}

/** Whether `pid` is the shared app server that Codex's daemon manages for this Codex home. */
function managedAppServer(pid: number): Running | undefined {
  const found = running(pid)
  return found !== undefined &&
    basename(found.argv[0] ?? "") === "codex" &&
    found.argv[1] === "app-server" &&
    found.argv.includes("--managed-daemon") &&
    found.codexHome === codexHome
    ? found
    : undefined
}

interface PluginProcess {
  readonly pid: number
  readonly start: string
  readonly parent: number
  readonly standby: boolean
}

function pluginProcesses(): PluginProcess[] {
  if (!existsSync(launchLog)) return []
  return readFileSync(launchLog, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as PluginProcess)
}

function pluginHooks(hooks: readonly NativeHook[]): readonly NativeHook[] {
  return hooks.filter((hook) => hook.command?.includes(installed) === true)
}

/** The plugin's hooks as Codex resolves them for `cwd` now, its `UserPromptSubmit` hooks, and
 *  whether Codex resolves its admission hook enabled and trusted. */
async function resolvedPluginHooks() {
  const resolved = await listNativeHooks(command, cwd)
  const hooks = pluginHooks(resolved).map((listed) => ({
    event: listed.eventName,
    trust: listed.trustStatus,
    enabled: listed.enabled,
  }))
  return {
    hooks,
    admissionHooks: hooks.filter((listed) => listed.event === "userPromptSubmit"),
    admissionResolved: admissionHookResolved(resolved, installed),
  }
}

/** Rollout rows, each complete line of the thread's transcript. */
function rolloutRows(path: string): { type?: string; payload?: { type?: string } }[] {
  return completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
}

const ESCAPE = String.fromCharCode(27)
const BELL = String.fromCharCode(7)
const CURSOR_RIGHT = new RegExp(`${ESCAPE}\\[(\\d*)C`, "g")
const CURSOR_PLACEMENT = new RegExp(`${ESCAPE}\\[[\\d;]*[Hf]`, "g")
const OTHER_ESCAPE = new RegExp(
  `${ESCAPE}(?:\\[[\\d;?<>=]*[ -/]*[@-~]|\\][^${BELL}${ESCAPE}]*(?:${BELL}|${ESCAPE}\\\\)|[()][0-9A-Za-z]|[=>78DEHMc])`,
  "g",
)
/** What the client has drawn in `log`, its terminal log's text, with each cursor move to the
 *  right as that many spaces, each cursor placement as a new line, and every other escape
 *  sequence taken out. */
function screen(log: string): string {
  return log
    .replaceAll(CURSOR_RIGHT, (_, count: string) => " ".repeat(Number(count || "1")))
    .replaceAll(CURSOR_PLACEMENT, "\n")
    .replaceAll(OTHER_ESCAPE, "")
}

/** The menus the client may show before its first turn or its resume, and the option this fixture
 *  takes. */
const MENUS = [
  // Shown only for a hook that is not trusted; the fixture leaves it untrusted where
  // `runClient`'s `review` allows a review.
  { caption: "Hooks need review", choice: "Continue without trusting" },
  { caption: "Meet GPT-6 Sol", choice: "Use existing model" },
] as const

let terminal: Bun.Terminal | undefined
let client: Subprocess | undefined
/** The plain client attached to the shared app server now. */
let attachedClient: Running | undefined
let daemonStarted = false
let thread: string | undefined
/** The shared app server that runs the thread; undefined once `end` has ended it, until `resume`
 *  starts another. */
let appServer: Running | undefined
const failures: unknown[] = []

/** Starts Codex's daemon for this Codex home, its output in `<label>.log`. The daemon, and every
 *  plugin server its app server starts, run in this fixture's environment. */
async function startDaemon(label: string): Promise<void> {
  const start = Bun.spawn([codex, "app-server", "daemon", "start"], {
    env,
    cwd,
    stdin: "ignore",
    stdout: Bun.file(join(root, `${label}.log`)),
    stderr: Bun.file(join(root, `${label}-stderr.log`)),
  })
  daemonStarted = true
  const timer = new AbortController()
  const code = await Promise.race([
    start.exited,
    delay(60_000, undefined, { signal: timer.signal }),
  ])
  timer.abort()
  if (code !== 0) {
    start.kill("SIGKILL")
    throw new Error(`codex app-server daemon start exited ${code ?? "late"}; evidence ${root}`)
  }
}

/** Stops Codex's daemon for this Codex home and waits for every app server it ran, read from the
 *  plugin processes' parents before the stop, to exit. Codex's own daemon stop can hang: an app
 *  server still running 10 s after it is ended by its exact identity. */
async function stopDaemon(): Promise<void> {
  const appServers = [...new Set(pluginProcesses().map((row) => row.parent))].flatMap((pid) => {
    const found = managedAppServer(pid)
    return found === undefined ? [] : [found]
  })
  const stop = Bun.spawn([codex, "app-server", "daemon", "stop"], {
    env,
    cwd,
    stdin: "ignore",
    stdout: Bun.file(join(root, "daemon-stop.log")),
    stderr: Bun.file(join(root, "daemon-stop-stderr.log")),
  })
  const timer = new AbortController()
  await Promise.race([stop.exited, delay(10_000, undefined, { signal: timer.signal })])
  timer.abort()
  for (const appServer of appServers) {
    if (!(await exited(appServer, 10_000))) await kill(appServer, "shared app server")
  }
  if (stop.exitCode === null && stop.signalCode === null) {
    stop.kill("SIGKILL")
    await stop.exited
  }
}

/** Sends `name` to the process with this exact pid and start, if it still runs. */
function signalProcess(known: { pid: number; start: string }, name: NodeJS.Signals): void {
  if (!alive(known)) return
  try {
    process.kill(known.pid, name)
  } catch (error) {
    if (!hasErrnoCode(error, "ESRCH")) throw error
  }
}

/** A process `endAppServer` ended, and what it was. */
interface Ended {
  readonly role: string
  readonly pid: number
  readonly start: string
}

/**
 * Ends the shared app server that runs the thread as a killed process ends: nothing of it takes
 * another step after the end. Alone, a killed app server leaves processes that act for it: the
 * plugin server sees its stdin close and stops, a standby deregisters the thread once the app
 * server has exited, and the plain client attached to it starts the daemon again itself. So the
 * app server, every plugin process still running and that client are each stopped (SIGSTOP) first,
 * then each is killed (SIGKILL) and awaited, each by its exact pid and start.
 */
async function endAppServer(server: Running): Promise<Ended[]> {
  const ended: Ended[] = [
    { role: "shared app server", pid: server.pid, start: server.start },
    ...pluginProcesses().map((row) => ({
      role: row.standby ? "plugin standby" : "plugin server",
      pid: row.pid,
      start: row.start,
    })),
    ...(attachedClient === undefined
      ? []
      : [{ role: "plain client", pid: attachedClient.pid, start: attachedClient.start }]),
  ].filter((known) => alive(known))
  for (const known of ended) signalProcess(known, "SIGSTOP")
  for (const known of ended) await kill(known, known.role)
  attachedClient = undefined
  terminal?.close()
  terminal = undefined
  return ended
}

/**
 * Starts a plain `codex` client with `args` in a terminal of its own, whose screen goes to `log`,
 * and answers the menus it shows until `done` returns a value. A menu is answered with its
 * option's number, never Enter, once the client has drawn nothing for 300 ms, and again when the
 * client drew nothing in the 2 s after a press. Once the client draws after a press without
 * drawing the menu again, the menu is left: later menus are read from there on. The hook review is
 * left with "Continue without trusting" where `review` allows one, and fails the fixture where not.
 */
async function runClient<T>(
  what: string,
  args: readonly string[],
  log: string,
  review: boolean,
  done: () => T | undefined,
): Promise<{ readonly value: T; readonly process: Running; readonly hookReview: number }> {
  const term = new Bun.Terminal({
    cols: 120,
    rows: 40,
    data(answer, bytes) {
      const text = new TextDecoder().decode(bytes)
      appendFileSync(log, bytes)
      if (text.includes("\x1b[6n")) answer.write("\x1b[1;1R")
      if (text.includes("\x1b[c")) answer.write("\x1b[?1;2c")
      if (text.includes("]10;?")) answer.write("\x1b]10;rgb:ffff/ffff/ffff\x1b\\")
      if (text.includes("]11;?")) answer.write("\x1b]11;rgb:0000/0000/0000\x1b\\")
    },
  })
  terminal = term
  const plain = Bun.spawn([codex, ...args], { env, cwd, terminal: term })
  client = plain
  const started = running(plain.pid)
  if (started === undefined) throw new Error(`the plain codex client ${args[0]} exited at once`)
  attachedClient = started

  let readFrom = 0
  let drawn = 0
  let drawnAt = Date.now()
  // What the client has drawn, decoded again only when the log grew: it only grows.
  let text = ""
  let pressed: { at: number; length: number } | undefined
  const presses: Record<string, number> = {}
  const value = await until(what, () => {
    if (plain.exitCode !== null || plain.signalCode !== null)
      throw new Error(`the plain codex client exited; its screen is in ${log}`)
    const found = done()
    if (found !== undefined) return found
    const now = Date.now()
    const bytes = existsSync(log) ? readFileSync(log) : undefined
    const size = bytes?.byteLength ?? 0
    if (size !== drawn) {
      drawn = size
      drawnAt = now
      text = screen(bytes?.toString("utf8") ?? "")
    }
    if (pressed !== undefined && drawnAt > pressed.at && text.length > pressed.length) {
      const after = text.slice(pressed.length)
      if (!MENUS.some((menu) => after.includes(menu.caption))) {
        readFrom = text.length
        pressed = undefined
      }
    }
    const shown = text.slice(readFrom)
    for (const menu of MENUS) {
      const at = shown.lastIndexOf(menu.caption)
      if (at < 0) continue
      if (menu.caption === "Hooks need review" && !review)
        throw new Error(`${what}: the client asked for a hook review; see ${log}`)
      const option = new RegExp(`(\\d+)\\.\\s*${menu.choice}`).exec(shown.slice(at))
      if (option?.[1] === undefined) return undefined
      const due =
        pressed === undefined
          ? now - drawnAt >= 300
          : drawnAt <= pressed.at && now - pressed.at >= 2_000
      if (due) {
        term.write(option[1])
        presses[menu.caption] = (presses[menu.caption] ?? 0) + 1
        pressed = { at: now, length: text.length }
      }
      return undefined
    }
    return undefined
  })
  return { value, process: started, hookReview: presses["Hooks need review"] ?? 0 }
}

/** The thread's rollouts under this Codex home. */
function rollouts(session: string): string[] {
  const sessions = join(codexHome, "sessions")
  if (!existsSync(sessions)) return []
  return [...new Bun.Glob("**/rollout-*.jsonl").scanSync({ cwd: sessions, absolute: true })].filter(
    (path) => path.endsWith(`-${session}.jsonl`),
  )
}

/** A running plugin server whose parent is a shared app server of this Codex home, and that app
 *  server, once the thread's record names it. */
function threadServer(
  session: string,
): { readonly server: PluginProcess; readonly appServer: Running } | undefined {
  for (const server of pluginProcesses()) {
    if (server.standby || !alive(server)) continue
    const found = managedAppServer(server.parent)
    if (
      found !== undefined &&
      existsSync(sharedCodexRecordFile(stateDirectory, found.pid, session))
    )
      return { server, appServer: found }
  }
  return undefined
}

/** The processes a record names: `pid`, `start` and the arguments of the shared app server that
 *  runs the thread, its plugin server, and the plain client. */
function threadProcesses(
  found: { readonly server: PluginProcess; readonly appServer: Running },
  plain: Running,
) {
  return {
    pid: found.appServer.pid,
    start: found.appServer.start,
    appServer: found.appServer.argv.filter(Boolean),
    pluginServer: found.server,
    client: { pid: plain.pid, start: plain.start },
  }
}

/**
 * Starts the daemon again on this Codex home and resumes the thread in a new plain client, as a
 * person comes back to it and types: `codex resume <thread> <prompt>`. Codex runs a resumed
 * thread's `SessionStart` hooks, whose record the plugin registers the thread from, at its first
 * turn, not at the resume. Where `admission` is untrusted, the plugin's `UserPromptSubmit` hook is
 * first left with no trusted hash, through Codex's own `config/batchWrite`, and the client's hook
 * review is left with "Continue without trusting". Resolves once a plugin server of the new app
 * server runs and the thread's record names that app server.
 */
async function resumeThread(session: string, admission: "trusted" | "untrusted", order: number) {
  if (admission === "untrusted")
    await batchWrite(
      pluginHooks(await listNativeHooks(command, cwd))
        .filter((listed) => listed.eventName === "userPromptSubmit")
        .map((listed) => ({
          keyPath: `hooks.state.${JSON.stringify(listed.key)}`,
          value: {},
          mergeStrategy: "replace",
        })),
    )
  const { hooks, admissionHooks, admissionResolved } = await resolvedPluginHooks()
  if (
    admissionHooks.length !== 1 ||
    admissionHooks[0]?.trust !== admission ||
    admissionResolved !== (admission === "trusted")
  )
    throw new Error(`Codex resolved the resumed plugin's hooks as ${JSON.stringify(hooks)}`)
  await startDaemon(`daemon-start-resume-${order}`)
  const prompt = `codex-shared-resume-${crypto.randomUUID()}. Reply ok.`
  const resumed = await runClient(
    `the resume of thread ${session}`,
    ["resume", session, prompt, "--no-alt-screen"],
    join(root, `terminal-resume-${order}.log`),
    admission === "untrusted",
    () => threadServer(session),
  )
  if (resumed.hookReview > 0 !== (admission === "untrusted"))
    throw new Error(`the resumed client's hook review took ${resumed.hookReview} presses`)
  return {
    ...resumed.value,
    client: resumed.process,
    prompt,
    hooks,
    hookReview: resumed.hookReview,
  }
}

try {
  cpSync(resolve(built), plugin, { recursive: true })
  // The decision recorder: the shipped hook runs as it would, beside this wrapper in the installed
  // copy, and the wrapper records its control output for the prompt.
  const hook = join(plugin, "dist", "codex-admission-hook.js")
  renameSync(hook, join(plugin, "dist", "codex-admission-hook.real.js"))
  writeFileSync(
    hook,
    `import { appendFileSync } from "node:fs";
import { join } from "node:path";
const input = await Bun.stdin.text();
const child = Bun.spawn([process.execPath, join(import.meta.dir, "codex-admission-hook.real.js")], { stdin: new TextEncoder().encode(input), stdout: "pipe", stderr: "pipe" });
const [output, error, code] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited]);
if (error) process.stderr.write(error);
if (code !== 0) throw new Error("the shipped admission hook failed");
let value = {};
try { value = JSON.parse(input); } catch {}
const prompt = typeof value.prompt === "string" ? value.prompt : "";
const marker = /^\\[\\[dispatch-message:([^\\]\\n]+)\\]\\]\\n/.exec(prompt);
appendFileSync(${JSON.stringify(decisions)}, JSON.stringify({ marked: marker !== null, message: marker === null ? null : decodeURIComponent(marker[1]), blocked: output ? JSON.parse(output).continue === false : false, session: value.session_id ?? null }) + "\\n");
process.stdout.write(output);
`,
  )
  if (capability === "control") {
    const file = join(plugin, "hooks", "hooks.json")
    const manifest = JSON.parse(readFileSync(file, "utf8"))
    delete manifest.hooks.UserPromptSubmit
    writeFileSync(file, JSON.stringify(manifest))
  }
  const channel = join(plugin, "dist", "envoy-channel.js")
  let bundle = readFileSync(channel, "utf8")
  if (readyForced) {
    const readiness = /^async function nativeAdmissionReady\([^)\n]*\) \{$/gm
    const found = bundle.match(readiness)?.length ?? 0
    if (found !== 1)
      throw new Error(`the built bundle defines nativeAdmissionReady ${found} times, not once`)
    bundle = bundle.replace(readiness, (line) => `${line}\n  return true;`)
  }
  // Each plugin process, with its start and its parent: the shared app server, or the plugin
  // server a standby (`--codex-standby`) was started by. Each line it writes on stderr goes to
  // Codex as before and to `plugin-stderr/<pid>.log` too: Codex commits its log rows in batches,
  // late for a run that reads a line while it holds an accept open.
  writeFileSync(
    channel,
    `import { appendFileSync as fixtureAppendFileSync, mkdirSync as fixtureMkdirSync, readFileSync as fixtureReadFileSync } from "node:fs";
{
const stat = fixtureReadFileSync("/proc/self/stat", "utf8");
fixtureAppendFileSync(${JSON.stringify(launchLog)}, JSON.stringify({ pid: process.pid, start: stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19], parent: process.ppid, standby: process.argv[2] === "--codex-standby" }) + "\\n");
fixtureMkdirSync(${JSON.stringify(pluginStderr)}, { recursive: true });
const fixtureStderrFile = ${JSON.stringify(pluginStderr)} + "/" + process.pid + ".log";
const fixtureStderrWrite = process.stderr.write.bind(process.stderr);
process.stderr.write = (chunk, ...rest) => {
  fixtureAppendFileSync(fixtureStderrFile, chunk);
  return fixtureStderrWrite(chunk, ...rest);
};
}
${bundle}`,
  )
  writeFileSync(
    join(market, ".agents", "plugins", "marketplace.json"),
    JSON.stringify({
      name: marketName,
      plugins: [
        {
          name: "codex-envoy",
          category: "Productivity",
          policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
          source: { source: "local", path: "./plugins/codex-envoy" },
        },
      ],
    }),
  )
  const config = join(codexHome, "config.toml")
  writeFileSync(
    config,
    [
      'model = "standin-model"',
      'model_provider = "standin"',
      'approval_policy = "never"',
      'sandbox_mode = "read-only"',
      "[analytics]",
      "enabled = false",
      "[model_providers.standin]",
      'name = "standin"',
      `base_url = "${model.url.origin}/v1"`,
      'wire_api = "responses"',
      "requires_openai_auth = false",
      `[projects.${JSON.stringify(cwd)}]`,
      'trust_level = "trusted"',
      "",
    ].join("\n"),
  )
  for (const args of [
    ["plugin", "marketplace", "add", market],
    ["plugin", "add", `codex-envoy@${marketName}`],
  ]) {
    const result = Bun.spawnSync([codex, ...args], { env, cwd, stdout: "ignore", stderr: "pipe" })
    if (result.exitCode !== 0)
      throw new Error(`codex ${args.join(" ")} exited ${result.exitCode}: ${result.stderr}`)
  }
  if (!existsSync(join(installed, "dist", "envoy-channel.js")))
    throw new Error(`Codex installed no plugin at ${installed}`)

  // What a person's review in /hooks writes, through Codex's own config writer: the hash Codex
  // resolved for each hook the person trusts.
  await batchWrite(
    pluginHooks(await listNativeHooks(command, cwd)).flatMap((listed) =>
      capability === "untrusted" && listed.eventName === "userPromptSubmit"
        ? []
        : [
            {
              keyPath: `hooks.state.${JSON.stringify(listed.key)}.trusted_hash`,
              value: listed.currentHash,
              mergeStrategy: "upsert",
            },
          ],
    ),
  )
  const { hooks, admissionHooks, admissionResolved } = await resolvedPluginHooks()
  if (
    !hooks.some((listed) => listed.event === "sessionStart" && listed.trust === "trusted") ||
    hooks.some((listed) => listed.event !== "userPromptSubmit" && listed.trust !== "trusted") ||
    admissionHooks.length !== (capability === "control" ? 0 : 1) ||
    admissionHooks.some(
      (listed) => listed.trust !== (capability === "trusted" ? "trusted" : "untrusted"),
    ) ||
    admissionResolved !== (capability === "trusted")
  )
    throw new Error(`Codex resolved the ${capability} plugin's hooks as ${JSON.stringify(hooks)}`)

  await startDaemon("daemon-start")

  const control = `codex-shared-control-${crypto.randomUUID()}`
  const first = await runClient(
    `the first turn of the ${capability} client`,
    [control, "--no-alt-screen"],
    terminalLog,
    capability === "untrusted",
    () =>
      requests.find(
        (row) =>
          row.thread !== null && row.source !== "thread_title" && row.whole.includes(control),
      ),
  )
  if (first.hookReview > 0 !== (capability === "untrusted"))
    throw new Error(`the ${capability} client's hook review took ${first.hookReview} presses`)
  const session = first.value.thread
  if (session === null) throw new Error("the first turn named no thread")
  thread = session

  const transcriptPath = await until("the thread's rollout", () => rollouts(session)[0])
  await until("the thread's first turn to end", () =>
    rolloutRows(transcriptPath).some((row) => row.payload?.type === "task_complete")
      ? true
      : undefined,
  )
  // The thread runs in the shared app server: the plugin server's parent is the app server
  // Codex's daemon manages, not the client.
  const setUp = await until(
    "the plugin server of the shared app server and its thread record",
    () => threadServer(session),
  )
  appServer = setUp.appServer
  emit({
    kind: "served-codex-shared-ready",
    capability,
    readyForced,
    version,
    sessionId: session,
    // The process that runs the thread, its plugin server and the plain client.
    ...threadProcesses(setUp, first.process),
    hooks,
    hookReview: first.hookReview,
    transcriptPath,
    codexHome,
    stateDirectory,
    installed,
    decisions,
    modelRequests,
    commandRefusal: codexCommandRefusal().body,
    admissionRefusal: CODEX_ADMISSION_REFUSAL,
    evidence: root,
  })

  const Sequence = z.number().int()
  const Command = z.discriminatedUnion("op", [
    z.object({
      op: z.literal("queue"),
      sequence: Sequence,
      text: z.string().min(1),
      dispatchMessageId: z.string().min(1).optional(),
    }),
    z.object({ op: z.literal("end"), sequence: Sequence }),
    z.object({
      op: z.literal("resume"),
      sequence: Sequence,
      admission: z.enum(["trusted", "untrusted"]),
    }),
  ])
  // The parent holds stdin open until it has its browser and HTTP evidence.
  for await (const line of console) {
    if (line.trim() === "") continue
    const order = Command.parse(JSON.parse(line))
    if (order.op === "end") {
      if (appServer === undefined) throw new Error("end: the shared app server has already ended")
      const ended = await endAppServer(appServer)
      appServer = undefined
      emit({ kind: "served-codex-app-server-ended", sequence: order.sequence, processes: ended })
    } else if (order.op === "resume") {
      if (appServer !== undefined) throw new Error("resume: the shared app server still runs")
      const resumed = await resumeThread(session, order.admission, order.sequence)
      appServer = resumed.appServer
      emit({
        kind: "served-codex-resumed",
        sequence: order.sequence,
        admission: order.admission,
        // The process that runs the thread now, its plugin server and the plain client.
        ...threadProcesses(resumed, resumed.client),
        prompt: resumed.prompt,
        hooks: resumed.hooks,
        hookReview: resumed.hookReview,
        transcriptPaths: rollouts(session),
      })
    } else {
      try {
        await queueMessage(
          command,
          session,
          order.dispatchMessageId === undefined
            ? order.text
            : dispatchPrompt(order.dispatchMessageId, order.text),
        )
        emit({ kind: "served-codex-queued", sequence: order.sequence })
      } catch (error) {
        emit({ kind: "served-codex-queue-failed", sequence: order.sequence, error: String(error) })
      }
    }
  }
  // An app server the proof ended stays ended; the one that runs the thread must still run.
  if (appServer !== undefined && !alive(appServer))
    throw new Error("the shared app server must stay live during the proof")
} catch (error) {
  failures.push(error)
} finally {
  const step = async (run: () => unknown): Promise<void> => {
    try {
      await run()
    } catch (error) {
      failures.push(error)
    }
  }
  await step(async () => {
    if (client !== undefined && client.exitCode === null && client.signalCode === null) {
      client.kill("SIGKILL")
      await client.exited
    }
  })
  await step(() => terminal?.close())
  if (daemonStarted) {
    await step(stopDaemon)
    await step(async () => {
      // Codex's daemon stop leaves its updater running; its pid record belongs to this home.
      const file = join(codexHome, "app-server-daemon", "daemon-updater.pid")
      if (!existsSync(file)) return
      const record = z
        .object({ pid: z.number().int() })
        .parse(JSON.parse(readFileSync(file, "utf8")))
      const updater = running(record.pid)
      if (updater === undefined) return
      if (
        updater.codexHome !== codexHome ||
        basename(updater.argv[0] ?? "") !== "codex" ||
        updater.argv.slice(1, 4).join(" ") !== "app-server daemon pid-update-loop"
      )
        throw new Error(`the daemon updater record names another process, ${record.pid}`)
      await kill(updater, "daemon updater")
    })
  }
  await step(async () => {
    for (const row of pluginProcesses()) {
      if (await exited(row, 5_000)) continue
      const found = running(row.pid)
      if (found?.start === row.start && found.argv.some((arg) => arg.endsWith("envoy-channel.js")))
        await kill(row, row.standby ? "plugin standby" : "plugin server")
    }
  })
  await step(async () => {
    // What is left with this fixture's own Codex home is a child of one of its processes, such as
    // the `git ls-remote` of Codex's plugin catalog that a stopped `codex app-server` leaves.
    for (const name of readdirSync("/proc")) {
      const pid = Number(name)
      if (!Number.isInteger(pid) || pid === process.pid) continue
      const found = running(pid)
      if (found?.codexHome !== codexHome) continue
      emit({ kind: "served-codex-leftover", pid, argv: found.argv.filter(Boolean) })
      await kill(found, "leftover process")
    }
  })
  await step(() => model.stop(true))
  emit({ kind: "served-codex-ended", capability, sessionId: thread, evidence: root })
}
if (failures.length === 1) throw failures[0]
if (failures.length > 1)
  throw new AggregateError(failures, "the shared Codex fixture or its stop failed")
emit({ evidence: root, result: "passed" })
