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
import { completedTurns } from "./codex-rollout-rows"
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

interface Running {
  readonly pid: number
  readonly start: string
  readonly argv: readonly string[]
  readonly codexHome: string | undefined
}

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

async function exited(known: { pid: number; start: string }, ms: number): Promise<boolean> {
  const end = Date.now() + ms
  while (alive(known)) {
    if (Date.now() >= end) return false
    await Bun.sleep(20)
  }
  return true
}

async function kill(known: { pid: number; start: string }, what: string): Promise<void> {
  if (!alive(known)) return
  process.stderr.write(`shared Codex fixture: SIGKILL ${what} ${known.pid}\n`)
  signalProcess(known, "SIGKILL")
  if (!(await exited(known, 5_000))) throw new Error(`${what} ${known.pid} survived SIGKILL`)
}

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
        } catch {}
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
  return completeLines(readFileSync(launchLog, "utf8")).map(
    (line) => JSON.parse(line) as PluginProcess,
  )
}

function pluginHooks(hooks: readonly NativeHook[]): readonly NativeHook[] {
  return hooks.filter((hook) => hook.command?.includes(installed) === true)
}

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

const ESCAPE = String.fromCharCode(27)
const BELL = String.fromCharCode(7)
const CURSOR_RIGHT = new RegExp(`${ESCAPE}\\[(\\d*)C`, "g")
const CURSOR_PLACEMENT = new RegExp(`${ESCAPE}\\[[\\d;]*[Hf]`, "g")
const OTHER_ESCAPE = new RegExp(
  `${ESCAPE}(?:\\[[\\d;?<>=]*[ -/]*[@-~]|\\][^${BELL}${ESCAPE}]*(?:${BELL}|${ESCAPE}\\\\)|[()][0-9A-Za-z]|[=>78DEHMc])`,
  "g",
)
function screen(log: string): string {
  return log
    .replaceAll(CURSOR_RIGHT, (_, count: string) => " ".repeat(Number(count || "1")))
    .replaceAll(CURSOR_PLACEMENT, "\n")
    .replaceAll(OTHER_ESCAPE, "")
}

const MENUS = [
  { caption: "Hooks need review", choice: "Continue without trusting" },
  { caption: "Meet GPT-6 Sol", choice: "Use existing model" },
] as const

let terminal: Bun.Terminal | undefined
let client: Subprocess | undefined
let attachedClient: Running | undefined
let daemonStarted = false
let thread: string | undefined
let appServer: Running | undefined
const failures: unknown[] = []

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

function signalProcess(known: { pid: number; start: string }, name: NodeJS.Signals): void {
  if (!alive(known)) return
  try {
    process.kill(known.pid, name)
  } catch (error) {
    if (!hasErrnoCode(error, "ESRCH")) throw error
  }
}

interface Ended {
  readonly role: string
  readonly pid: number
  readonly start: string
}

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

function rollouts(session: string): string[] {
  const sessions = join(codexHome, "sessions")
  if (!existsSync(sessions)) return []
  return [...new Bun.Glob("**/rollout-*.jsonl").scanSync({ cwd: sessions, absolute: true })].filter(
    (path) => path.endsWith(`-${session}.jsonl`),
  )
}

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
    completedTurns(transcriptPath) > 0 ? true : undefined,
  )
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
