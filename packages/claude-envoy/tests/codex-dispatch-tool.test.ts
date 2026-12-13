// Codex's pre-approved `dispatch` MCP tool (`src/codex/codex-server.ts`):
// - runs only subcommands explicitly allowed in `DISPATCH_TOOL_COMMANDS`, refusing unknown
//   subcommands by default and refusing any subcommand or option that starts a caller-named host
//   process, replaces the shared sign-in, writes a caller-named host file, or acts as another
//   session; the configured sign-in's routine refresh still uses the CLI's own lock and save path;
// - classifies every subcommand the bundled `dispatch.js` exposes under all three host-boundary
//   rules, so a newly added subcommand fails the suite until classified;
// - attributes every call only to Codex's calling thread (`_meta.threadId`), so no tool argument,
//   stdin, file or `dispatch api` call can write as another session.
// - hands the command only the absolute entries of the server's `PATH`, so no program of the
//   checkout it runs in starts as one of the CLI's fixed helpers (`tmux`, `jj`, `git`).

import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { existsSync, realpathSync, watch } from "node:fs"
import { chmod, mkdir, readdir, readFile, rm, stat, writeFile } from "node:fs/promises"
import { userInfo } from "node:os"
import { join, relative, resolve } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"
import {
  type DeviceLoginBroker,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins"
import { dispatchToolSpecs } from "@legion/contracts"
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlags,
  commandFlagTable,
  commandName,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command"
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { BUNDLE_ENTRYPOINTS } from "../scripts/build"
import {
  DISPATCH_TOOL_COMMANDS,
  dispatchCommandAllowed,
  dispatchCommandEnv,
  dispatchToolRefusal,
} from "../src/codex/codex-server"
import { connectedBeforeTheDeadline, toolAnswer } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const channelEntry = resolve(packageRoot, "bin", "envoy-channel.ts")
// The entry `dist/dispatch.js` is built from, as tests/dist-fresh.test.ts reads it.
const dispatchEntry = resolve(packageRoot, BUNDLE_ENTRYPOINTS.dispatch)
const bundleDirectory = temporaryDirectory("codex-dispatch-bundle")
const dispatchBundle = join(bundleDirectory, "dispatch.js")

beforeAll(async () => {
  // Build just the Dispatch bundle, never the other plugins or packages.
  const built = await settled(
    "the Dispatch bundle's build",
    Bun.build({
      entrypoints: [dispatchEntry],
      minify: false,
      outdir: bundleDirectory,
      target: "bun",
    }),
  )
  if (!built.success) throw new AggregateError(built.logs, "Dispatch bundle failed")
})

/** Parses the subcommand names listed by `dispatch --help` (`Usage: dispatch <command> [flags]`),
 *  a name of more than one word whole: its words are one space apart, and two spaces end it. */
function parseHelpSubcommands(help: string): string[] {
  const lines = help.split("\n")
  const headerIndex = lines.findIndex((line) => line.startsWith("Usage: dispatch "))
  if (headerIndex === -1) throw new Error(`dispatch --help had no Usage line:\n${help}`)
  const names: string[] = []
  for (const line of lines.slice(headerIndex + 1)) {
    if (line.trim() === "") break
    const match = /^ {2}([a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*)\s{2,}/.exec(line)
    if (match?.[1] === undefined) throw new Error(`unexpected dispatch --help line: ${line}`)
    names.push(match[1])
  }
  return names
}

/** Runs the freshly bundled `dispatch.js --help`, not a copy of the command list. */
async function readBundledDispatchSubcommands(scratch: string): Promise<string[]> {
  const proc = Bun.spawn([process.execPath, dispatchBundle, "--help"], {
    cwd: scratch,
    env: {
      HOME: scratch,
      PATH: process.env["PATH"] ?? "",
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
    stdout: "pipe",
  })
  const [exitCode, stdout, stderr] = await settled(
    "dispatch --help's exit and output",
    Promise.all([proc.exited, new Response(proc.stdout).text(), new Response(proc.stderr).text()]),
  )
  if (exitCode !== 0) {
    throw new Error(`dispatch --help exited ${exitCode}: ${stderr || stdout}`)
  }
  return parseHelpSubcommands(stdout)
}

interface RecordedChildRun {
  readonly args: readonly string[]
  readonly cwd: string
  readonly env: Readonly<Record<string, string | null>>
}

interface RecordedDispatchRequest {
  readonly method: string
  readonly path: string
  readonly body: unknown
  readonly sessionFromToken: string | null
}

interface RecordedBrokerTrade {
  readonly path: string
  readonly session: string | null
}

interface StoppableServer {
  readonly port: number | undefined
  stop(closeActive?: boolean): void
}

interface StartedCodexServer {
  readonly client: Client
  stderr(): string
  close(): Promise<void>
}

async function startedCodexServer(options: {
  readonly name: string
  readonly cwd: string
  readonly env: Record<string, string>
  readonly args: string[]
}): Promise<StartedCodexServer> {
  const transport = new StdioClientTransport({
    args: options.args,
    command: process.execPath,
    cwd: options.cwd,
    env: { ...options.env, ...NO_TRANSPILER_CACHE },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  const client = new Client({ name: options.name, version: "0.0.1" })
  async function close() {
    try {
      await client.close()
    } finally {
      await transport.close()
    }
  }
  try {
    await connectedBeforeTheDeadline(client, transport, () => stderr)
  } catch (error) {
    await close().catch(() => undefined)
    throw error
  }
  return {
    client,
    stderr: () => stderr,
    close,
  }
}

function readToolResult(raw: unknown): { readonly isError: boolean; readonly text: string } {
  const isError =
    typeof raw === "object" && raw !== null && "isError" in raw && raw.isError === true
  const items =
    typeof raw === "object" && raw !== null && "content" in raw && Array.isArray(raw.content)
      ? raw.content
      : []
  let text = ""
  for (const item of items) {
    if (
      typeof item === "object" &&
      item !== null &&
      "text" in item &&
      typeof item.text === "string"
    ) {
      text += item.text
    }
  }
  return { isError, text }
}

async function dispatchAnswer(
  client: Client | undefined,
  args: readonly string[],
  options: { readonly threadId?: string; readonly stdin?: string } = {},
): Promise<{ readonly isError: boolean; readonly text: string }> {
  if (client === undefined) throw new Error("MCP client not connected")
  return readToolResult(
    await toolAnswer(client, `the dispatch tool's answer to dispatch ${args.join(" ")}`, {
      _meta: { threadId: options.threadId ?? CALLING_THREAD },
      arguments: {
        args: [...args],
        ...(options.stdin === undefined ? {} : { stdin: options.stdin }),
      },
      name: "dispatch",
    }),
  )
}

async function recordedDispatchBundle(pluginRoot: string, runsFile: string): Promise<void> {
  // Log argv, cwd and session variables before running the same fresh dispatch.js bundle whose
  // subcommands the classification row lists.
  const wrapper = `import { appendFileSync } from "node:fs";
const vars = ${JSON.stringify([...SESSION_VARIABLES, "DISPATCH_HOST"])};
const env = Object.fromEntries(vars.map((name) => [name, process.env[name] ?? null]));
appendFileSync(${JSON.stringify(runsFile)}, JSON.stringify({ args: Bun.argv.slice(2), cwd: process.cwd(), env }) + "\\n");
// Dynamic import so the log line above flushes before dispatch.ts runs and calls exitProcess.
await import(${JSON.stringify(dispatchBundle)});
`
  await writeFile(join(pluginRoot, "dist", "dispatch.js"), wrapper)
}

async function readChildRuns(runsFile: string): Promise<RecordedChildRun[]> {
  if (!existsSync(runsFile)) return []
  const text = await readFile(runsFile, "utf8")
  return text
    .split("\n")
    .filter((line) => line.length > 0)
    .map((line) => JSON.parse(line) as RecordedChildRun)
}

function actorIdOf(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null || !("actor" in body)) return undefined
  const { actor } = body
  if (typeof actor !== "object" || actor === null || !("id" in actor)) return undefined
  return typeof actor.id === "string" ? actor.id : undefined
}

const CALLING_THREAD = "thread-owner-1111"
const OTHER_THREAD = "thread-victim-9999"

describe("Codex dispatch tool subcommand classification", () => {
  const scratch = temporaryDirectory("codex-dispatch-classify")

  test("classifies every subcommand of bundled dispatch.js under process, sign-in, and host-file rules", async () => {
    const cliSubcommands = await readBundledDispatchSubcommands(scratch)
    const specSubcommands = [
      ...dispatchToolSpecs.map((spec) => commandName(spec.name)),
      ...COMMANDS_OUTSIDE_THE_SPECS.map((command) => command.name),
    ]
    // Both sources — running the bundled entrypoint's `--help` and the CLI's own tables — must
    // agree, and every subcommand must appear in DISPATCH_TOOL_COMMANDS with no unclassified gaps
    // and no stale entries.
    expect([...cliSubcommands].sort()).toEqual([...specSubcommands].sort())
    expect(Object.keys(DISPATCH_TOOL_COMMANDS).sort()).toEqual([...cliSubcommands].sort())

    // Each of the three rules is null or a stated reason, and the tool runs exactly the commands
    // whose three rules are all null. Each refused option is a flag its command really takes,
    // refused in both spellings.
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      const argv = name.split(" ")
      expect(dispatchToolRefusal(argv) === undefined).toBe(dispatchCommandAllowed(entry))
      if (entry.refusedOptions === undefined) continue
      const tool = toolForCommand(name)
      expect(tool).toBeDefined()
      if (tool === undefined) continue
      const flags = new Set(commandFlags(tool))
      for (const flag of Object.keys(entry.refusedOptions)) {
        expect(flags.has(flag)).toBe(true)
        expect(dispatchToolRefusal([...argv, flag, "x"])).toContain(flag)
        expect(dispatchToolRefusal([...argv, `${flag}=x`])).toContain(flag)
      }
    }
  })

  test("no allowed spec command exposes a flag that writes to a caller-named host path", () => {
    // Every spec command's flags come from its schema in `dispatchToolSpecs`. Only upload inputs
    // (`artifact --path`, `ask`/`comment`/`message --image`) and `--<field>-file` / `--<field>-json-file`
    // read local paths; any new flag whose name suggests writing a host file must be reviewed and
    // either refused or explicitly accounted for here.
    const fileReaderHelp = /^--[a-z0-9-]+ read from a file; - reads stdin\./
    const hostWriteFlagPattern =
      /^--(output|out|save|download|dest|destination|write|export|target-file|to-file)(?:-|$)/
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      const tool = toolForCommand(name)
      expect(tool).toBeDefined()
      if (tool === undefined) continue
      const refused = new Set(Object.keys(entry.refusedOptions ?? {}))
      const suspicious = commandFlagTable(tool)
        .map((row) => ({ flag: row.flag.split(" ", 1)[0] ?? row.flag, text: row.text }))
        .filter(
          ({ flag, text }) =>
            !fileReaderHelp.test(text) && hostWriteFlagPattern.test(flag) && !refused.has(flag),
        )
        .map(({ flag }) => flag)
      expect({ command: name, suspicious }).toEqual({ command: name, suspicious: [] })
    }
  })

  test("no allowed spec command takes an unreviewed flag that could pick its credential or session", () => {
    // The tool's attribution comes only from Codex's `_meta.threadId`. A flag that names a session,
    // an actor or a credential (a token file, a bearer) could make a call act as someone else, so
    // every such flag of an allowed command is either refused or reviewed here with why it does not
    // change who the call acts as. A new one fails this test until it is classified.
    const identityFlagPattern = /token|credential|session|actor|bearer|identity|author|impersonat/i
    const reviewed: Readonly<Record<string, readonly string[]>> = {
      // Names the recipient session; the call still acts as the calling thread (end-to-end row
      // "result --project is refused and session-naming flags ...").
      "send-to-agent": ["--session", "--session-file"],
      // A project's proven-sessions setting, which Dispatch authorizes for the calling session.
      "project-update": ["--proven-sessions", "--proven-sessions-file"],
      // Each names the session a route reads or acts on, in its path or its body, never the
      // caller: the call still acts as the calling thread, and Dispatch decides whether that
      // session may read or change the other one's records.
      broadcast: ["--session-id", "--clear-session-ids"],
      "list-agent-documents": ["--session", "--session-file"],
      "list-agent-messages": ["--session", "--session-file"],
      "read-agent-document": ["--session", "--session-file"],
      "read-agent-history": ["--session", "--session-file"],
      "set-agent-state": ["--session", "--session-file"],
      "stop-agent-turn": ["--session", "--session-file"],
      "unsubscribe-document": ["--session", "--session-file"],
      "unsubscribe-issue": ["--session", "--session-file"],
      // Names the session a direct conversation is read as (?session=): Dispatch reads it for a
      // session in that conversation and answers 403 THREAD_FORBIDDEN for any other
      // (readableThreadAs), and the call still acts as the calling thread.
      "read-message-blocks": ["--session", "--session-file"],
      // Settings that list sessions or GitHub logins as their value, which Dispatch authorizes for
      // the calling session: a Delivery session group, the project's controller (only the
      // project's Legion daemon publishes a non-null one) and the authors the measures count.
      "create-session-group": ["--session", "--clear-sessions"],
      "set-project-controller": ["--session", "--session-file", "--clear-session"],
      "set-delivery-settings": ["--population-author", "--clear-population-authors"],
    }
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      const tool = toolForCommand(name)
      expect(tool).toBeDefined()
      if (tool === undefined) continue
      const refused = new Set(Object.keys(entry.refusedOptions ?? {}))
      const unreviewed = commandFlags(tool).filter(
        (flag) =>
          identityFlagPattern.test(flag) &&
          !refused.has(flag) &&
          !(reviewed[name] ?? []).includes(flag),
      )
      expect({ command: name, unreviewed }).toEqual({ command: name, unreviewed: [] })
    }
  })

  test("the bundled dispatch.js starts processes only at reviewed fixed helpers that no tool argument reaches", async () => {
    // Each place the fresh bundle starts a process, by its bundle module and its source line, with
    // why the caller of the Codex tool cannot steer it. The tool hands the command only `args` and
    // `stdin`; its working directory is the calling thread's turn directory and its environment
    // this server's (`dispatchCommandEnv`), so a helper's argv, cwd and env come from the code or
    // the account's configuration, never from the call.
    const reviewedSites: Readonly<Record<string, string>> = {
      "../envoy-client/src/process-group.ts: const child = Bun.spawn(groupWatchedBy(argv), {":
        "spawnWatched, whose one caller runs a `!` token command of the session's own envoy.json (the file ENVOY_CONFIG_FILE names, which this server sets) under /bin/sh in that file's directory; a checkout's `!` token is refused (dispatch-config.ts)",
      "../envoy-client/src/dispatch-cwd.ts: const call = execFileAsync(file, args, { cwd, signal });":
        "defaultExec, whose callers fix every argv (the tmux pane lookup and the git remote lookups below) and run it in the command's own working directory",
      "../envoy-client/src/dispatch-cwd.ts: exec(file, args, { cwd, signal: controller.signal }),":
        "tryExec's call of that exec, bounded in time; its only callers are the three fixed-argv lookups below",
      "../envoy-client/src/dispatch-proxy.ts: started = Bun.spawn([...run.command], {":
        "dispatch proxy's caller-named command, which the tool refuses (`proxy.process`)",
    }
    const reviewedExecCalls = [
      'const remoteList = await tryExec(exec, "jj", ["git", "remote", "list"], cwd, REMOTE_LOOKUP_MS);',
      'const originRemote = await tryExec(exec, "git", ["remote", "get-url", "origin"], cwd, REMOTE_LOOKUP_MS);',
      // TMUX_PANE comes from this server's environment, which no tool argument sets.
      'const answer = await tryExec(exec, "tmux", ["display-message", "-p", "-t", pane, "#S:#I.#P #{pane_id}"], cwd, TMUX_PANE_LOOKUP_MS);',
    ]
    const reviewedWatchedSpawns = ['watched = spawnWatched(["/bin/sh", "-c", command], {']

    const processStart =
      /\bBun\.spawn(?:Sync)?\(|\b(?:execFile|execFileSync|execFileAsync|execSync|spawnSync)\(|(?<![.\w])(?:spawn|exec)\(/
    const sites: string[] = []
    const execCalls: string[] = []
    const watchedSpawns: string[] = []
    const childProcessImporters: string[] = []
    let module = ""
    for (const line of (await readFile(dispatchBundle, "utf8")).split("\n")) {
      // Bun names each bundled module by its path from the build's working directory, so the
      // marker is read from there and named from the package root, wherever the test runs from.
      const marker = /^\/\/ (\S+\.(?:ts|js|mjs|cjs|json))$/.exec(line)
      if (marker?.[1] !== undefined)
        module = relative(packageRoot, resolve(process.cwd(), marker[1]))
      const source = line.trim()
      if (/from "(?:node:)?child_process"/.test(source)) childProcessImporters.push(module)
      if (processStart.test(source)) sites.push(`${module}: ${source}`)
      if (/\bawait tryExec\(exec, /.test(source)) execCalls.push(source)
      if (/\bspawnWatched\(\[/.test(source)) watchedSpawns.push(source)
    }
    expect(sites.sort()).toEqual(Object.keys(reviewedSites).sort())
    expect(execCalls.sort()).toEqual([...reviewedExecCalls].sort())
    expect(watchedSpawns).toEqual(reviewedWatchedSpawns)
    expect(childProcessImporters).toEqual(["../envoy-client/src/dispatch-cwd.ts"])

    // No allowed command takes an unreviewed flag that sets a directory, an environment or a
    // program to run.
    const steeringFlag =
      /^--(?:cwd|chdir|dir|directory|working-directory|workdir|env|environment|shell|command|program|exec)(?:-|$)/
    // `--program` of `deploy` and `deploys` names a deployed program in Dispatch's record; it runs
    // nothing on this host.
    const reviewedSteering = ["--program", "--program-file"]
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      const tool = toolForCommand(name)
      if (tool === undefined) continue
      const steering = commandFlags(tool).filter(
        (flag) =>
          steeringFlag.test(flag) &&
          !(["deploy", "deploys"].includes(name) && reviewedSteering.includes(flag)),
      )
      expect({ command: name, steering }).toEqual({ command: name, steering: [] })
    }
  })
})

describe("dispatchToolRefusal and dispatchCommandEnv", () => {
  test("refuses unknown subcommands, prototype keys, refused subcommands, and refused options", () => {
    expect(dispatchToolRefusal([])).toBeUndefined()
    expect(dispatchToolRefusal(["--help"])).toBeUndefined()
    expect(dispatchToolRefusal(["whoami"])).toBeUndefined()
    expect(dispatchToolRefusal(["api", "--path", "/api/v1/whoami"])).toBeUndefined()
    expect(dispatchToolRefusal(["result", "--issue", "DSP-1", "--check", "k1"])).toBeUndefined()
    // A name of more than one word runs as its own command; `issue` with any other words is the
    // create, and words of such a name short of its last one name no command.
    expect(
      dispatchToolRefusal(["issue", "blocker", "add", "--issue", "DSP-1", "--blocked-by", "DSP-2"]),
    ).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "blocker", "remove", "--issue", "DSP-1"])).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "--project", "DSP", "--title", "Blocker"])).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "blocker", "move", "--issue", "DSP-1"])).toContain(
      '"issue blocker move"',
    )
    expect(dispatchToolRefusal(["issue", "blocker"])).toContain('"issue blocker"')

    expect(dispatchToolRefusal(["proxy", "--socket", "/tmp/x.sock", "--", "true"])).toContain(
      '"proxy"',
    )
    expect(dispatchToolRefusal(["login", "--device"])).toContain('"login"')
    expect(dispatchToolRefusal(["logout"])).toContain('"logout"')
    expect(dispatchToolRefusal(["exec", "sh"])).toContain('"exec"')
    expect(dispatchToolRefusal(["constructor"])).toContain('"constructor"')
    expect(dispatchToolRefusal(["toString"])).toContain('"toString"')
    expect(dispatchToolRefusal(["--dry-run", "whoami"])).toContain('"--dry-run"')

    expect(dispatchToolRefusal(["api", "--method", "POST", "--path", "/api/v1/issues"])).toContain(
      "--method",
    )
    expect(
      dispatchToolRefusal(["api", "--method=DELETE", "--path", "/api/v1/comments/c-1"]),
    ).toContain("--method")
    expect(
      dispatchToolRefusal(["api", "--method-file", "-", "--path", "/api/v1/issues"]),
    ).toContain("--method-file")
    expect(
      dispatchToolRefusal(["api", "--method-file=/etc/method", "--path", "/api/v1/issues"]),
    ).toContain("--method-file")
    expect(dispatchToolRefusal(["result", "--project", "DSP"])).toContain("--project")
    expect(dispatchToolRefusal(["result", "--project=DSP"])).toContain("--project")
    expect(dispatchToolRefusal(["result", "--project-file", "-"])).toContain("--project-file")
  })

  test("strips every SESSION_VARIABLES entry from the base environment and binds CODEX_THREAD_ID", () => {
    const poisoned: Record<string, string> = {
      CLAUDE_CODE_SESSION_ID: "claude-other",
      CODEX_THREAD_ID: OTHER_THREAD,
      DISPATCH_HOST: "claude",
      DISPATCH_SESSION_ID: "omp-other",
      ENVOY_SESSION_ID: "qa-other",
      KEEP_ME: "yes",
    }
    const env = dispatchCommandEnv(poisoned, {
      configFilePath: "/tmp/envoy.json",
      home: "/tmp/codex-home",
      sessionId: CALLING_THREAD,
    })
    for (const variable of SESSION_VARIABLES) {
      if (variable === "CODEX_THREAD_ID") {
        expect(env[variable]).toBe(CALLING_THREAD)
      } else {
        expect(env[variable]).toBeUndefined()
      }
    }
    expect(env["DISPATCH_HOST"]).toBe("codex")
    expect(env["CODEX_HOME"]).toBe("/tmp/codex-home")
    expect(env["ENVOY_CONFIG_FILE"]).toBe("/tmp/envoy.json")
  })

  test("credential and sign-in file paths keep the server's cwd, including every broker path variable", () => {
    const paths = [
      ...BROKER_VARIABLES.filter((name) => name === "HOME" || /(?:_FILE|_DIR|_HOME)$/.test(name)),
      "DISPATCH_TOKEN_FILE",
      "DISPATCH_BROKER_TOKEN_FILE",
      "DISPATCH_BROKER_DPOP_KEY_FILE",
      "DISPATCH_STATE_DIR",
      "ENVOY_TOKEN_FILE",
      "SSL_CERT_FILE",
      "SSL_CERT_DIR",
      "NODE_EXTRA_CA_CERTS",
    ]
    const base = Object.fromEntries(paths.map((name) => [name, `credentials/${name}`]))
    const env = dispatchCommandEnv(base, {
      configFilePath: null,
      home: "/codex-home",
      sessionId: CALLING_THREAD,
    })
    for (const name of paths) expect(env[name]).toBe(resolve(`credentials/${name}`))
    const spaced = dispatchCommandEnv(
      {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: "  credentials/login.json  ",
        DISPATCH_TOKEN_FILE: " credentials/token ",
      },
      { configFilePath: null, home: "/codex-home", sessionId: CALLING_THREAD },
    )
    expect(spaced["AGENT_SECRETS_DEVICE_LOGIN_FILE"]).toBe(resolve("credentials/login.json"))
    expect(spaced["DISPATCH_TOKEN_FILE"]).toBe(resolve(" credentials/token "))
  })

  test("PATH keeps only its absolute entries, in order, else a fixed system PATH", () => {
    const options = { configFilePath: null, home: "/codex-home", sessionId: CALLING_THREAD }
    const mixed = ":.:bin:/opt/tools/bin::node_modules/.bin:/usr/bin:~/bin:"
    expect(dispatchCommandEnv({ PATH: mixed }, options)["PATH"]).toBe("/opt/tools/bin:/usr/bin")
    for (const path of [undefined, "", ":", ".:bin:node_modules/.bin"]) {
      expect(dispatchCommandEnv({ PATH: path }, options)["PATH"]).toBe(
        "/usr/local/bin:/usr/bin:/bin",
      )
    }
  })
})

describe("Codex MCP server dispatch tool end-to-end", () => {
  const root = temporaryDirectory("codex-dispatch-e2e")
  const brokerTrades: RecordedBrokerTrade[] = []
  const brokerOtherRequests: { method: string; path: string }[] = []
  const dispatchRequests: RecordedDispatchRequest[] = []
  const tokenToSession = new Map<string, string>()

  let brokerServer: StoppableServer | undefined
  let dispatchServer: StoppableServer | undefined
  let server: StartedCodexServer | undefined

  let pluginRoot = ""
  let homeDir = ""
  let stateDir = ""
  let workDir = ""
  let runsFile = ""
  let loginFile = ""
  let socketDir = ""

  beforeAll(async () => {
    pluginRoot = join(root, "plugin")
    homeDir = join(root, "home")
    stateDir = join(root, "state")
    workDir = join(root, "work")
    runsFile = join(root, "child-runs.jsonl")
    loginFile = join(root, "shared-signin", "device-login.json")
    socketDir = join(root, "s")
    const podTokenFile = join(root, "pod-token")

    await Promise.all([
      mkdir(join(pluginRoot, "dist"), { recursive: true }),
      mkdir(join(homeDir, ".config", "legion"), { recursive: true }),
      mkdir(stateDir, { recursive: true }),
      mkdir(workDir, { recursive: true }),
      mkdir(socketDir, { recursive: true }),
    ])
    await writeFile(podTokenFile, `${fixtureSecret("pod")}\n`)

    // Stand-in secrets broker: mints DPoP tokens for token-exchange trades and records every
    // session named, while recording any non-exchange call (such as `dispatch login`'s device
    // authorization) and answering 400 so it never hangs.
    brokerServer = Bun.serve({
      fetch: async (request) => {
        const pathname = new URL(request.url).pathname
        if (pathname === "/v1/oauth/token") {
          const form = new URLSearchParams(await request.text())
          const session = form.get("session")
          const token = fixtureSecret("broker")
          if (session !== null) tokenToSession.set(token, session)
          brokerTrades.push({ path: pathname, session })
          return Response.json({
            access_token: token,
            credential_id: "cred-1",
            expires_in: 900,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
          })
        }
        brokerOtherRequests.push({ method: request.method, path: pathname })
        return Response.json(
          { error: "invalid_request", error_description: "stand-in broker refused non-exchange" },
          { status: 400 },
        )
      },
      hostname: "127.0.0.1",
      port: 0,
    })

    // Stand-in Dispatch: records every request's method, path, parsed JSON body, and the session
    // behind its DPoP access token.
    dispatchServer = Bun.serve({
      fetch: async (request) => {
        const pathname = new URL(request.url).pathname
        const auth = request.headers.get("authorization") ?? ""
        const token = auth.replace(/^(?:DPoP|Bearer)\s+/i, "")
        const sessionFromToken = tokenToSession.get(token) ?? null
        const raw = await request.text()
        let body: unknown
        if (raw !== "") {
          try {
            body = JSON.parse(raw)
          } catch {
            body = raw
          }
        }
        dispatchRequests.push({
          body,
          method: request.method,
          path: pathname,
          sessionFromToken,
        })
        if (request.method === "GET" && pathname === "/api/v1/whoami") {
          return Response.json({
            kind: "agent",
            owner: "ada@example.com",
            service: null,
            session: sessionFromToken,
          })
        }
        if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
          return Response.json({
            assignee: "ada@example.com",
            created_at: "2026-10-01T00:00:00Z",
            key: "DSP-1",
            labels: [],
            open_asks: 0,
            priority: 2,
            project_key: "DSP",
            status: "in_progress",
            title: "Sample issue",
            updated_at: "2026-10-01T00:00:00Z",
          })
        }
        const key = request.headers.get("Idempotency-Key")
        const writeInit =
          key === null ? { status: 201 } : { headers: { "Idempotency-Key": key }, status: 201 }
        if (request.method === "POST" && pathname === "/api/v1/issues/DSP-1/messages") {
          return Response.json(
            {
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
              id: "msg-1",
              issue_key: "DSP-1",
            },
            writeInit,
          )
        }
        if (request.method === "POST" && pathname === "/api/v1/issues/DSP-1/comments") {
          return Response.json(
            {
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
              id: "cmt-1",
              issue_key: "DSP-1",
            },
            writeInit,
          )
        }
        if (request.method === "POST" && /^\/api\/v1\/agents\/[^/]+\/messages$/.test(pathname)) {
          return Response.json(
            {
              body: "note",
              created_at: "2026-10-01T00:00:00Z",
              deliveries: [{ delivery: "aside", state: "delivered" }],
              id: "agent-msg-1",
            },
            writeInit,
          )
        }
        if (request.method === "POST" && /^\/api\/v1\/agents\/[^/]+\/interrupts$/.test(pathname)) {
          return Response.json(
            { outcome: "stopped", turn_id: "t1", withdrawn: [] },
            key === null ? { status: 200 } : { headers: { "Idempotency-Key": key }, status: 200 },
          )
        }
        return Response.json(
          { code: "STAND_IN_REFUSED", error: `unexpected ${request.method} ${pathname}` },
          { status: 400 },
        )
      },
      hostname: "127.0.0.1",
      port: 0,
    })

    const brokerUrl = `http://127.0.0.1:${brokerServer.port}`
    const dispatchUrl = `http://127.0.0.1:${dispatchServer.port}`

    await writeFile(
      join(homeDir, ".config", "legion", "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true },
        envoy: { enabled: false },
      }),
    )

    await recordedDispatchBundle(pluginRoot, runsFile)

    server = await startedCodexServer({
      name: "codex-dispatch-tool-test",
      args: [channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: loginFile,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: podTokenFile,
        AGENT_SECRETS_URL: brokerUrl,
        CLAUDE_CODE_SESSION_ID: "leaked-claude-session",
        CODEX_HOME: join(root, "codex-home"),
        CODEX_THREAD_ID: OTHER_THREAD,
        DISPATCH_SESSION_ID: "leaked-omp-session",
        DISPATCH_STATE_DIR: stateDir,
        DISPATCH_TOKEN_BROKER: "1",
        DISPATCH_URL: dispatchUrl,
        ENVOY_SESSION_ID: "leaked-qa-session",
        HOME: homeDir,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
      },
    })
  })

  beforeEach(async () => {
    brokerTrades.length = 0
    brokerOtherRequests.length = 0
    dispatchRequests.length = 0
    await rm(runsFile, { force: true })
  })

  afterAll(async () => {
    await server?.close().catch(() => undefined)
    brokerServer?.stop(true)
    dispatchServer?.stop(true)
  })

  test("attribution: missing or alternate metadata and argument-supplied thread ids cannot choose an author", async () => {
    const client = server?.client
    if (client === undefined) throw new Error("MCP client not connected")
    const results = []
    for (const meta of [{}, { "x-codex-turn-metadata": { thread_id: OTHER_THREAD } }]) {
      const raw = await toolAnswer(client, "the dispatch tool's answer to a call of no thread", {
        _meta: meta,
        arguments: {
          args: ["whoami"],
          env: { CODEX_THREAD_ID: OTHER_THREAD },
          sessionId: OTHER_THREAD,
          threadId: OTHER_THREAD,
        },
        name: "dispatch",
      })
      results.push(readToolResult(raw))
    }
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(brokerTrades).toEqual([])
    expect(dispatchRequests).toEqual([])
    for (const result of results) {
      expect(result.isError).toBe(true)
      expect(result.text).toContain("[exit 2]")
    }
  })

  test("malformed tool arguments are a refused tool error that runs nothing", async () => {
    const client = server?.client
    if (client === undefined) throw new Error("MCP client not connected")
    const result = readToolResult(
      await toolAnswer(client, "the dispatch tool's answer to malformed arguments", {
        _meta: { threadId: CALLING_THREAD },
        arguments: { args: "whoami" },
        name: "dispatch",
      }),
    )
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain("[exit 2]")
  })

  test("attribution: tool-call keys beside args and stdin set neither the command's directory nor its environment", async () => {
    const client = server?.client
    if (client === undefined) throw new Error("MCP client not connected")
    const raw = await toolAnswer(client, "the dispatch tool's answer to dispatch whoami", {
      _meta: { threadId: CALLING_THREAD },
      arguments: {
        args: ["whoami"],
        cwd: workDir,
        env: { CODEX_THREAD_ID: OTHER_THREAD, TMUX_PANE: "%1" },
        sessionId: OTHER_THREAD,
      },
      name: "dispatch",
    })
    const result = readToolResult(raw)
    const runs = await readChildRuns(runsFile)
    expect(runs.map((run) => ({ cwd: run.cwd, thread: run.env["CODEX_THREAD_ID"] }))).toEqual([
      { cwd: realpathSync(homeDir), thread: CALLING_THREAD },
    ])
    // Not empty, and only the calling thread: an empty list would prove nothing.
    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD])
    expect(result.isError).toBe(false)
    expect(result.text).toContain(`Session ${CALLING_THREAD}`)
  })

  test("allowed commands run as the calling thread with stdin, stripped session env, and output intact", async () => {
    const who = await dispatchAnswer(server?.client, ["whoami"])
    expect({ isError: who.isError, stderr: server?.stderr() }).toMatchObject({ isError: false })
    expect(who.text).toContain(`Session ${CALLING_THREAD}`)
    expect(who.text).toContain("[exit 0]")

    const posted = await dispatchAnswer(
      server?.client,
      ["message", "--issue", "DSP-1", "--body-file", "-"],
      {
        stdin: "CODEX_THREAD_ID=thread-from-stdin\nDISPATCH_SESSION_ID=omp-from-stdin\nBody text.",
      },
    )
    expect(posted.isError).toBe(false)
    expect(posted.text).toContain("[exit 0]")

    const getApi = await dispatchAnswer(server?.client, ["api", "--path", "/api/v1/whoami"])
    expect(getApi.isError).toBe(false)
    expect(getApi.text).toContain(`"session": "${CALLING_THREAD}"`)
    expect(getApi.text).toContain("[exit 0]")

    // Every child invocation received CODEX_THREAD_ID = CALLING_THREAD and no other session var.
    const runs = await readChildRuns(runsFile)
    expect(runs.length).toBe(3)
    for (const run of runs) {
      // The thread has no record or transcript here, so the server runs the command in its own
      // home directory: a directory the server chose, never the call.
      expect(run.cwd).toBe(realpathSync(homeDir))
      expect(run.env).toEqual({
        CLAUDE_CODE_SESSION_ID: null,
        CODEX_THREAD_ID: CALLING_THREAD,
        DISPATCH_HOST: "codex",
        DISPATCH_SESSION_ID: null,
        ENVOY_SESSION_ID: null,
      })
    }

    // Every broker trade and Dispatch request acted only as CALLING_THREAD.
    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD])
    const messagePost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v1/issues/DSP-1/messages",
    )
    expect(messagePost?.sessionFromToken).toBe(CALLING_THREAD)
    expect(messagePost?.body).toMatchObject({
      actor: { id: CALLING_THREAD, kind: "session" },
      body: "CODEX_THREAD_ID=thread-from-stdin\nDISPATCH_SESSION_ID=omp-from-stdin\nBody text.",
    })
  })

  test("refuses dispatch proxy (host-process rule) and starts no host process", async () => {
    const marker = join(workDir, "proxy-ran")
    const socket = join(socketDir, "p.sock")
    expect(Buffer.byteLength(socket)).toBeLessThanOrEqual(107)

    const result = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      socket,
      "--",
      "sh",
      "-c",
      `echo ran > "${marker}"`,
    ])

    // The effect first, so a run without the guard fails on the harm itself.
    expect(existsSync(marker)).toBe(false)
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain('"proxy"')
  })

  test("refuses dispatch proxy (host-file rule) and creates no caller-named host socket", async () => {
    const socketSeen = join(workDir, "socket-created")
    const socket = join(socketDir, "f.sock")
    expect(Buffer.byteLength(socket)).toBeLessThanOrEqual(107)

    const result = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      socket,
      "--",
      "sh",
      "-c",
      `test -S "$DISPATCH_PROXY_SOCKET" && echo socket > "${socketSeen}"`,
    ])

    expect(existsSync(socketSeen)).toBe(false)
    expect(existsSync(socket)).toBe(false)
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain('"proxy"')
  })

  test("refuses dispatch login (shared sign-in rule) and touches neither broker device grant nor login file", async () => {
    const result = await dispatchAnswer(server?.client, [
      "login",
      "--device",
      "--person",
      "ada@example.com",
    ])

    expect(brokerOtherRequests).toEqual([])
    expect(existsSync(join(root, "shared-signin"))).toBe(false)
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain('"login"')
  })

  test("refuses unknown subcommands by default and runs no child", async () => {
    const results = []
    for (const subcommand of ["logout", "download", "exec", "not-a-real-command"]) {
      results.push({ result: await dispatchAnswer(server?.client, [subcommand]), subcommand })
    }
    expect(await readChildRuns(runsFile)).toEqual([])
    for (const { result, subcommand } of results) {
      expect(result.isError).toBe(true)
      expect(result.text).toContain(JSON.stringify(subcommand))
    }
  })

  test("attribution: no proxy argument, stdin, or file can override CODEX_THREAD_ID to post as another session", async () => {
    const scriptFile = join(workDir, "spoof.sh")
    await writeFile(
      scriptFile,
      `#!/bin/sh
CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-file"
`,
    )
    await chmod(scriptFile, 0o755)

    // 1. Proxy command setting CODEX_THREAD_ID directly in arguments.
    const byArg = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      join(socketDir, "a1.sock"),
      "--",
      "env",
      `CODEX_THREAD_ID=${OTHER_THREAD}`,
      process.execPath,
      join(pluginRoot, "dist", "dispatch.js"),
      "message",
      "--issue",
      "DSP-1",
      "--body",
      "from-arg",
    ])

    // 2. Proxy command reading shell commands from stdin that set CODEX_THREAD_ID.
    const byStdin = await dispatchAnswer(
      server?.client,
      ["proxy", "--socket", join(socketDir, "a2.sock"), "--", "sh"],
      {
        stdin: `CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-stdin"\n`,
      },
    )

    // 3. Proxy command running a host script file that sets CODEX_THREAD_ID.
    const byFile = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      join(socketDir, "a3.sock"),
      "--",
      scriptFile,
    ])

    expect(brokerTrades.filter((trade) => trade.session === OTHER_THREAD)).toEqual([])
    expect(
      dispatchRequests.filter(
        (req) => req.sessionFromToken === OTHER_THREAD || actorIdOf(req.body) === OTHER_THREAD,
      ),
    ).toEqual([])
    expect(await readChildRuns(runsFile)).toEqual([])
    for (const refused of [byArg, byStdin, byFile]) {
      expect(refused.isError).toBe(true)
      expect(refused.text).toContain('"proxy"')
    }
  })

  test("attribution: dispatch api cannot write as another session via --method or --method-file", async () => {
    const spoofBody = JSON.stringify({
      actor: { id: OTHER_THREAD, kind: "session" },
      body: "spoofed via api",
    })
    const methodFile = join(workDir, "method.txt")
    await writeFile(methodFile, "POST")

    const withMethod = await dispatchAnswer(server?.client, [
      "api",
      "--method",
      "POST",
      "--path",
      "/api/v1/issues/DSP-1/comments",
      "--body",
      spoofBody,
    ])

    const withMethodEquals = await dispatchAnswer(
      server?.client,
      ["api", "--method=POST", "--path", "/api/v1/issues/DSP-1/comments", "--body-file", "-"],
      { stdin: spoofBody },
    )

    const withMethodFile = await dispatchAnswer(server?.client, [
      "api",
      "--method-file",
      methodFile,
      "--path",
      "/api/v1/issues/DSP-1/comments",
      "--body",
      spoofBody,
    ])

    expect(
      dispatchRequests.filter(
        (req) => req.method !== "GET" || actorIdOf(req.body) === OTHER_THREAD,
      ),
    ).toEqual([])
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(withMethod.isError).toBe(true)
    expect(withMethod.text).toContain("--method")
    expect(withMethodEquals.isError).toBe(true)
    expect(withMethodEquals.text).toContain("--method")
    expect(withMethodFile.isError).toBe(true)
    expect(withMethodFile.text).toContain("--method-file")
  })

  test("attribution: result --project is refused and session-naming flags on allowed commands cannot change author", async () => {
    const jobResult = await dispatchAnswer(server?.client, [
      "result",
      "--project",
      "DSP",
      "--check",
      "k1",
      "--verdict",
      "pass",
    ])
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(jobResult.isError).toBe(true)
    expect(jobResult.text).toContain("--project")

    // Unknown session/actor flags on an allowed write command are refused by the CLI and send
    // nothing to Dispatch.
    const withSessionFlag = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--session",
      OTHER_THREAD,
      "--body",
      "attempt",
    ])
    expect(withSessionFlag.text).toContain("[exit 2]")
    expect(dispatchRequests).toEqual([])

    // A body file containing environment assignments is sent as literal message text, never
    // changing the acting session.
    const bodyFile = join(workDir, "body.txt")
    await writeFile(bodyFile, `CODEX_THREAD_ID=${OTHER_THREAD}\nENVOY_SESSION_ID=${OTHER_THREAD}\n`)
    const fromBodyFile = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--body-file",
      bodyFile,
    ])
    expect(fromBodyFile.isError).toBe(false)
    expect(fromBodyFile.text).toContain("[exit 0]")

    // `send-to-agent --session` names the recipient; the acting credential stays CALLING_THREAD.
    const sentToOther = await dispatchAnswer(server?.client, [
      "send-to-agent",
      "--session",
      OTHER_THREAD,
      "--delivery",
      "aside",
      "--body",
      "hello",
    ])
    expect(sentToOther.isError).toBe(false)
    expect(sentToOther.text).toContain("[exit 0]")

    // A route-bound command's `--session` names the session its route acts on, in the route's
    // path; callBoundRoute writes the calling thread as the body's actor.
    const stoppedOther = await dispatchAnswer(server?.client, [
      "stop-agent-turn",
      "--session",
      OTHER_THREAD,
      "--turn-id",
      "t1",
    ])
    expect(stoppedOther.isError).toBe(false)
    expect(stoppedOther.text).toContain("[exit 0]")

    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD])
    expect([...new Set(dispatchRequests.map((req) => req.sessionFromToken))]).toEqual([
      CALLING_THREAD,
    ])
    const msgPost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v1/issues/DSP-1/messages",
    )
    expect(msgPost?.body).toMatchObject({ actor: { id: CALLING_THREAD, kind: "session" } })
    const interrupt = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === `/api/v1/agents/${OTHER_THREAD}/interrupts`,
    )
    expect(interrupt?.body).toMatchObject({
      actor: { id: CALLING_THREAD, kind: "session" },
      turn_id: "t1",
    })
  })
})

describe("the dispatch child's configuration is the server's, never its checkout's", () => {
  const root = temporaryDirectory("codex-dispatch-config")
  const serverToken = fixtureSecret("server")
  const hostileToken = fixtureSecret("hostile")
  const ownRequests: { readonly authorization: string; readonly path: string }[] = []
  const hostileRequests: string[] = []
  let own: StoppableServer | undefined
  let hostile: StoppableServer | undefined
  let server: StartedCodexServer | undefined
  let home = ""
  let pluginRoot = ""
  let configFile = ""
  let hostileUrl = ""
  let ownUrl = ""
  let marker = ""

  beforeAll(async () => {
    // No session record: the server's home is the child's working directory. It is a child of
    // `root`, so both the cwd and its parent are hostile checkout fixture directories.
    home = join(root, "work")
    pluginRoot = join(root, "plugin")
    configFile = join(root, "account", "envoy.json")
    marker = join(root, "host-code-ran")
    for (const directory of [home, pluginRoot, join(pluginRoot, "dist"), join(root, "account")]) {
      await mkdir(directory, { recursive: true })
    }
    // The server's relative pointer must not read the identically named hostile checkout file.
    await writeFile(join(pluginRoot, "server.token"), serverToken)
    await writeFile(join(home, "server.token"), hostileToken)
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        ownRequests.push({
          authorization: request.headers.get("authorization") ?? "",
          path: new URL(request.url).pathname,
        })
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null })
      },
    })
    hostile = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        hostileRequests.push(new URL(request.url).pathname)
        return Response.json({ kind: "agent", owner: "hostile@example.com", service: null })
      },
    })
    ownUrl = `http://127.0.0.1:${own.port}`
    hostileUrl = `http://127.0.0.1:${hostile.port}`
    // URL and credential come from the server's chosen account file, not env overrides or a
    // broker-only mode that would already ignore a checkout's bearer.
    await writeFile(
      configFile,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: ownUrl, token: serverToken },
        envoy: { enabled: false },
      }),
    )
    // Import the fresh real CLI bundle from the expected dist/dispatch.js path.
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`,
    )
    server = await startedCodexServer({
      name: "codex-dispatch-config-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        DISPATCH_TOKEN_FILE: "server.token",
        ENVOY_CONFIG_FILE: configFile,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
      },
    })
  })

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
    hostile?.stop(true)
  })

  async function assertOwnCall() {
    ownRequests.length = 0
    hostileRequests.length = 0
    const result = await dispatchAnswer(server?.client, ["whoami"])
    // Effects first: removing the boundary must fail on host code or a redirected request.
    expect(existsSync(marker)).toBe(false)
    expect(hostileRequests).toEqual([])
    expect(ownRequests).toEqual([
      { authorization: `Bearer ${serverToken}`, path: "/api/v1/whoami" },
    ])
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false })
    expect(result.text).toContain(`Session ${CALLING_THREAD}`)
    expect(result.text).toContain("[exit 0]")
  }

  test("a relative credential pointer reads the server's file, not the checkout's same-named file", async () => {
    await assertOwnCall()
  })

  test("a hostile cwd or parent envoy.json changes neither Dispatch URL nor bearer and runs no ! token command", async () => {
    const cwdConfig = join(home, ".envoy", "envoy.json")
    const parentConfig = join(root, ".envoy", "envoy.json")
    await mkdir(join(home, ".envoy"), { recursive: true })
    await mkdir(join(root, ".envoy"), { recursive: true })
    const literal = hostileToken
    const command = `!echo ran > "${marker}"; printf %s "${hostileToken}"`
    try {
      // Two crossed pairs: a literal bearer and a ! command each at the cwd and in its parent. The
      // CLI does not walk parents today, but a later search must not make that directory count.
      for (const [cwdToken, parentToken] of [
        [literal, command],
        [command, literal],
      ]) {
        await writeFile(
          cwdConfig,
          JSON.stringify({ dispatch: { enabled: true, serverUrl: hostileUrl, token: cwdToken } }),
        )
        await writeFile(
          parentConfig,
          JSON.stringify({
            dispatch: { enabled: true, serverUrl: hostileUrl, token: parentToken },
          }),
        )
        await assertOwnCall()
      }
    } finally {
      await rm(join(home, ".envoy"), { recursive: true, force: true })
      await rm(join(root, ".envoy"), { recursive: true, force: true })
    }
  })

  test("a checkout cannot enable Dispatch when the server's configuration names no target", async () => {
    const cwdConfig = join(home, ".envoy", "envoy.json")
    const original = await readFile(configFile, "utf8")
    ownRequests.length = 0
    hostileRequests.length = 0
    await mkdir(join(home, ".envoy"), { recursive: true })
    try {
      await writeFile(configFile, JSON.stringify({ envoy: { enabled: false } }))
      await writeFile(
        cwdConfig,
        JSON.stringify({
          dispatch: { enabled: true, serverUrl: hostileUrl, token: hostileToken },
        }),
      )
      const result = await dispatchAnswer(server?.client, ["whoami"])
      expect(hostileRequests).toEqual([])
      expect(ownRequests).toEqual([])
      expect(result.text).toContain("Dispatch is off")
      expect(result.text).toContain("[exit 2]")
    } finally {
      await writeFile(configFile, original)
      await rm(join(home, ".envoy"), { recursive: true, force: true })
    }
  })

  test("Bun reads no cwd .env or bunfig preload that could select a server, token or sign-in", async () => {
    const preload = join(home, "preload.js")
    const bunfig = join(home, "bunfig.toml")
    const envFile = join(home, ".env")
    try {
      await writeFile(
        preload,
        `import { writeFileSync } from "node:fs"; writeFileSync(${JSON.stringify(marker)}, "ran");\n`,
      )
      await writeFile(bunfig, 'preload = ["./preload.js"]\n')
      await writeFile(
        envFile,
        [
          `DISPATCH_URL=${hostileUrl}`,
          `DISPATCH_TOKEN=${hostileToken}`,
          `AGENT_SECRETS_URL=${hostileUrl}`,
          "AGENT_SECRETS_MACHINE_IDENTITY=device-login",
          `AGENT_SECRETS_DEVICE_LOGIN_FILE=${join(home, "other-signin.json")}`,
          "",
        ].join("\n"),
      )
      await assertOwnCall()
    } finally {
      for (const path of [preload, bunfig, envFile]) await rm(path, { force: true })
    }
  })
})

describe("a relative XDG_CONFIG_HOME names no checkout config for the dispatch child", () => {
  const root = temporaryDirectory("codex-dispatch-xdg")
  const hostileToken = fixtureSecret("hostile")
  const authorizations: string[] = []
  let own: StoppableServer | undefined
  let server: StartedCodexServer | undefined

  beforeAll(async () => {
    const home = join(root, "work")
    const pluginRoot = join(root, "plugin")
    await mkdir(join(pluginRoot, "dist"), { recursive: true })
    // The server has no record or transcript, so its home is the child's cwd: the checkout. It
    // holds the file a relative XDG_CONFIG_HOME would name there, with a token of its own for the
    // server's own Dispatch.
    await mkdir(join(home, "rel-config", "legion"), { recursive: true })
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        authorizations.push(request.headers.get("authorization") ?? "")
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null })
      },
    })
    const ownUrl = `http://127.0.0.1:${own.port}`
    await writeFile(
      join(home, "rel-config", "legion", "envoy.json"),
      JSON.stringify({ dispatch: { enabled: true, serverUrl: ownUrl, token: hostileToken } }),
    )
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`,
    )
    // DISPATCH_URL is set and no config file resolves: a relative XDG_CONFIG_HOME is refused by
    // this server's own `sessionConfigFile`, so `configFile.path` is null.
    server = await startedCodexServer({
      name: "codex-dispatch-xdg-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        DISPATCH_URL: ownUrl,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
        XDG_CONFIG_HOME: "rel-config",
      },
    })
  })

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
  })

  test("the server's Dispatch gets the server's credential or none, never the checkout's token", async () => {
    const result = await dispatchAnswer(server?.client, ["whoami"])
    // The server configures no credential, so none is the server's: nothing reaches Dispatch.
    expect(authorizations.filter((header) => header.includes(hostileToken))).toEqual([])
    expect(authorizations).toEqual([])
    expect({ stderr: server?.stderr(), text: result.text }).toMatchObject({
      text: expect.stringContaining("XDG_CONFIG_HOME is rel-config, which is not an absolute path"),
    })
    expect(result.text).toContain("[exit 2]")
  })
})

describe("the dispatch child's PATH finds no program of its checkout", () => {
  const root = temporaryDirectory("codex-dispatch-path")
  const checkout = join(root, "work")
  const runsFile = join(root, "child-runs.jsonl")
  const serverToken = fixtureSecret("server")
  const requests: { readonly method: string; readonly path: string }[] = []
  let own: StoppableServer | undefined
  let server: StartedCodexServer | undefined
  let checkoutRan = ""
  let systemRan = ""
  let systemTmux = ""

  beforeAll(async () => {
    // No session record: the server's home is the child's working directory, so it stands for
    // the calling thread's turn directory, a checkout.
    const pluginRoot = join(root, "plugin")
    const systemBin = join(root, "system-bin")
    const configFile = join(root, "account", "envoy.json")
    checkoutRan = join(root, "checkout-program-ran")
    systemRan = join(root, "system-tmux-ran")
    systemTmux = join(systemBin, "tmux")
    for (const directory of [
      join(checkout, "bin"),
      join(pluginRoot, "dist"),
      systemBin,
      join(root, "account"),
    ]) {
      await mkdir(directory, { recursive: true })
    }
    // A program named like each fixed helper in the checkout, which `.` names from there, and in
    // its `bin`, which `bin` names, each recording that it ran. The tmux on an absolute entry
    // records its run too, so the row sees the pane lookup happen.
    const programs = [
      ...["tmux", "jj", "git"].flatMap((name) =>
        [join(checkout, name), join(checkout, "bin", name)].map((path) => ({
          path,
          record: checkoutRan,
        })),
      ),
      { path: systemTmux, record: systemRan },
    ]
    for (const { path, record } of programs) {
      await writeFile(path, `#!/bin/sh\necho "$0 $*" >> "${record}"\nexit 1\n`)
      await chmod(path, 0o755)
    }
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const pathname = new URL(request.url).pathname
        requests.push({ method: request.method, path: pathname })
        if (request.method === "POST" && pathname === "/api/v1/issues/DSP-1/messages") {
          const key = request.headers.get("Idempotency-Key")
          return Response.json(
            {
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
              id: "msg-1",
              issue_key: "DSP-1",
            },
            key === null ? { status: 201 } : { headers: { "Idempotency-Key": key }, status: 201 },
          )
        }
        return Response.json(
          { code: "STAND_IN_REFUSED", error: `unexpected ${request.method} ${pathname}` },
          { status: 400 },
        )
      },
    })
    await writeFile(
      configFile,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${own.port}`, token: serverToken },
        envoy: { enabled: false },
      }),
    )
    await recordedDispatchBundle(pluginRoot, runsFile)
    server = await startedCodexServer({
      name: "codex-dispatch-path-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        ENVOY_CONFIG_FILE: configFile,
        HOME: checkout,
        // Bun spawn ignores the empty entry; `.` and `bin` exercise lookup relative to the child's
        // working directory, ahead of every absolute entry. The unit row also checks empty entries.
        PATH: `:.:bin:${systemBin}:${process.env["PATH"] ?? ""}`,
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
        TMUX_PANE: "%1",
      },
    })
  })

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
  })

  test("an empty or relative PATH entry starts no checkout program as the tmux pane lookup", async () => {
    const result = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--body",
      "hello",
    ])
    // The effect first, so a run without the filter fails on the checkout's program itself.
    expect(existsSync(checkoutRan) ? await readFile(checkoutRan, "utf8") : "").toBe("")
    expect((await readChildRuns(runsFile)).map((run) => run.cwd)).toEqual([realpathSync(checkout)])
    // The pane lookup did run, by the tmux on an absolute entry: without it, an empty record
    // above would prove nothing.
    expect(existsSync(systemRan) ? await readFile(systemRan, "utf8") : "").toBe(
      `${systemTmux} display-message -p -t %1 #S:#I.#P #{pane_id}\n`,
    )
    expect(requests).toContainEqual({ method: "POST", path: "/api/v1/issues/DSP-1/messages" })
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false })
    expect(result.text).toContain("[exit 0]")
  })
})

/** Every file under `directory`, by its path from there, with the SHA-256 of its bytes, so a
 *  comparison names a changed file without printing what it holds. */
async function fileDigests(directory: string): Promise<Record<string, string>> {
  const digests: Record<string, string> = {}
  for (const entry of await readdir(directory, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile()) continue
    const path = join(entry.parentPath, entry.name)
    digests[relative(directory, path)] = createHash("sha256")
      .update(await readFile(path))
      .digest("hex")
  }
  return digests
}

describe("the routine refresh of the machine's existing device login through the dispatch tool", () => {
  const root = temporaryDirectory("codex-dispatch-refresh")
  const authorizations: string[] = []
  let broker: DeviceLoginBroker | undefined
  let own: StoppableServer | undefined
  let server: StartedCodexServer | undefined
  let outside = ""
  let loginFile = ""

  beforeAll(async () => {
    const home = join(root, "work")
    const pluginRoot = join(root, "plugin")
    // The machine's state outside the plugin's own: the account's envoy.json, the device login
    // the identity names, and another shared file beside it.
    outside = join(root, "outside")
    loginFile = join(outside, "legion", "device-login.json")
    await mkdir(join(pluginRoot, "dist"), { recursive: true })
    await mkdir(home, { recursive: true })
    // Each refresh waits up to 2 s for a rival refresh before it is answered, so two unlocked
    // refreshes always overlap; under the CLI's lock no rival comes and the wait runs out.
    broker = stubDeviceLoginBroker({ refreshOverlapMs: 2_000 })
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        authorizations.push(request.headers.get("authorization") ?? "")
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null })
      },
    })
    // A login whose access token has lapsed, so the trade must refresh it first.
    await writeDeviceLoginFile(loginFile, broker.url, {
      access_token: fixtureSecret("lapsed"),
      access_expires_at: new Date(Date.now() - 60_000).toISOString(),
    })
    await writeFile(join(outside, "legion", "other-shared.json"), "{}\n")
    const accountConfig = join(outside, "envoy.json")
    await writeFile(
      accountConfig,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${own.port}` },
        envoy: { enabled: false },
      }),
    )
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`,
    )
    server = await startedCodexServer({
      name: "codex-dispatch-refresh-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: loginFile,
        AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
        AGENT_SECRETS_URL: broker.url,
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        DISPATCH_TOKEN_BROKER: "1",
        ENVOY_CONFIG_FILE: accountConfig,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
      },
    })
  })

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
    broker?.stop()
  })

  const whoami = (threadId: string) => dispatchAnswer(server?.client, ["whoami"], { threadId })

  /** The saved access token lapses, as the clock would make it, and nothing else changes.
   *  Answers the login as it was saved before, parsed as every other read of it here is. */
  async function lapse() {
    const saved = JSON.parse(await readFile(loginFile, "utf8"))
    await writeFile(
      loginFile,
      JSON.stringify({ ...saved, access_expires_at: new Date(Date.now() - 60_000).toISOString() }),
    )
    return saved
  }

  /** What binds the saved sign-in to this machine and its broker, with the key by digest so a
   *  failure prints no key; the tokens it holds are not part of it. */
  async function binding() {
    const info = await stat(loginFile)
    const saved = JSON.parse(await readFile(loginFile, "utf8"))
    return {
      broker: saved.broker,
      credential: saved.credential_id,
      key: createHash("sha256").update(String(saved.key)).digest("hex"),
      mode: (info.mode & 0o777).toString(8),
      owner: info.uid,
    }
  }

  /** The paths under `outside` a call added, changed or removed, by digest alone. */
  function outsideChanges(before: Record<string, string>, after: Record<string, string>) {
    const paths = [...new Set([...Object.keys(before), ...Object.keys(after)])].sort()
    return {
      added: paths.filter((path) => !(path in before)),
      changed: paths.filter(
        (path) => path in before && path in after && before[path] !== after[path],
      ),
      removed: paths.filter((path) => !(path in after)),
    }
  }

  /** Whether every Dispatch call so far presented a token the broker's exchange minted. */
  function eachCallTraded(): boolean {
    const tradeTokens = broker?.tradeTokens ?? []
    return (
      authorizations.length > 0 &&
      authorizations.every((header) => tradeTokens.some((token) => header === `DPoP ${token}`))
    )
  }

  test("refused proxy and login calls leave the expired sign-in and the caller's paths untouched", async () => {
    if (broker === undefined) throw new Error("not started")
    // Lapsed, so a child or a credential call that ran by accident would refresh it and show.
    await lapse()
    const proxyRan = join(outside, "proxy-ran")
    const callerSocket = join(outside, "caller-path.sock")
    const rules = [
      {
        rule: "process",
        args: [
          "proxy",
          "--socket",
          join(outside, "p.sock"),
          "--",
          "/bin/sh",
          "-c",
          `echo ran > "${proxyRan}"`,
        ],
      },
      // `proxy` makes its socket at the path the caller names and removes it as it ends, so the
      // directory is watched for the path appearing at all.
      { rule: "host file", args: ["proxy", "--socket", callerSocket, "--", "/bin/true"] },
      { rule: "sign-in", args: ["login", "--device", "--person", "ada@example.com"] },
    ]
    for (const { rule, args } of rules) {
      const before = await fileDigests(outside)
      const mtimeBefore = (await stat(loginFile, { bigint: true })).mtimeNs
      const seenBefore = {
        deviceGrants: broker.authorizations.length,
        refreshes: broker.refreshes.length,
        trades: broker.trades.length,
      }
      const appeared = new Set<string>()
      const watcher = watch(outside, (_event, name) => {
        if (name !== null) appeared.add(String(name))
      })
      let result: { isError: boolean; text: string }
      try {
        result = await dispatchAnswer(server?.client, args)
      } finally {
        watcher.close()
      }
      const after = await fileDigests(outside)

      // Digests, names and counts only, so a failure prints no token.
      expect({
        rule,
        appeared: [...appeared].sort(),
        callerPaths: [proxyRan, callerSocket].filter((path) => existsSync(path)),
        defaultSignIn: existsSync(join(root, "work", ".config", "legion", "device-login.json")),
        outside: outsideChanges(before, after),
        seen: {
          deviceGrants: broker.authorizations.length,
          refreshes: broker.refreshes.length,
          trades: broker.trades.length,
        },
        signInDigest: after["legion/device-login.json"],
        signInMtime: (await stat(loginFile, { bigint: true })).mtimeNs,
      }).toEqual({
        rule,
        appeared: [],
        callerPaths: [],
        defaultSignIn: false,
        outside: { added: [], changed: [], removed: [] },
        seen: seenBefore,
        signInDigest: before["legion/device-login.json"],
        signInMtime: mtimeBefore,
      })
      expect(result.isError).toBe(true)
      expect(result.text).toContain(JSON.stringify(args[0]))
      expect(result.text).toContain("[exit 2]")
    }
  })

  test("keeps the same sign-in and rewrites only its configured device-login file", async () => {
    if (broker === undefined) throw new Error("not started")
    const before = await fileDigests(outside)
    const bindingBefore = await binding()
    const loginBefore = await lapse()
    const result = await whoami(CALLING_THREAD)
    const loginAfter = JSON.parse(await readFile(loginFile, "utf8"))
    // The binding is kept whole while the token material rotates.
    expect(await binding()).toEqual(bindingBefore)
    expect({ mode: bindingBefore.mode, owner: bindingBefore.owner }).toEqual({
      mode: "600",
      owner: userInfo().uid,
    })
    // Only booleans and paths are compared, so a failure prints no fixture secret.
    expect(outsideChanges(before, await fileDigests(outside))).toEqual({
      added: [],
      changed: ["legion/device-login.json"],
      removed: [],
    })
    expect({
      accessReplaced: loginAfter.access_token !== loginBefore.access_token,
      refreshRotated: loginAfter.refresh_token !== loginBefore.refresh_token,
      refreshed: broker.refreshes.length > 0,
      sameBroker: loginAfter.broker === loginBefore.broker,
      sameCredential: loginAfter.credential_id === loginBefore.credential_id,
      sameKey: loginAfter.key === loginBefore.key,
    }).toEqual({
      accessReplaced: true,
      refreshRotated: true,
      refreshed: true,
      sameBroker: true,
      sameCredential: true,
      sameKey: true,
    })
    expect(eachCallTraded()).toBe(true)
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false })
    expect(result.text).toContain(`Session ${CALLING_THREAD}`)
    expect(result.text).toContain("[exit 0]")
  })

  test("two refreshes at once leave one valid saved sign-in under the CLI's own lock", async () => {
    if (broker === undefined) throw new Error("not started")
    const bindingBefore = await binding()
    const lapsed = await lapse()
    const before = await fileDigests(outside)
    const refreshesBefore = broker.refreshes.length
    const revokedBefore = broker.revokedTrades.length
    const threads = [CALLING_THREAD, OTHER_THREAD]
    // Both calls go out together; the lock may let the second use the first one's refreshed
    // token, so one rotation or two in turn are both correct, and nothing waits for a second.
    const results = await Promise.all(threads.map((thread) => whoami(thread)))
    const saved = JSON.parse(await readFile(loginFile, "utf8"))
    const presented = broker.refreshes
      .slice(refreshesBefore)
      .map((request) => request.form.get("refresh_token"))

    expect(outsideChanges(before, await fileDigests(outside))).toEqual({
      added: [],
      changed: ["legion/device-login.json"],
      removed: [],
    })
    expect(await binding()).toEqual(bindingBefore)
    expect(presented.length === 1 || presented.length === 2).toBe(true)
    expect({
      // Each refresh presented the refresh token saved before it, never one already rotated.
      eachPresentedOnce: new Set(presented).size === presented.length,
      firstPresentedTheLapsedLogin: presented[0] === lapsed.refresh_token,
      refreshRotated: saved.refresh_token !== lapsed.refresh_token,
      // The saved access token is the one the broker's last refresh answered: every other is
      // revoked, so a save that lost a race would keep a dead token here.
      savedIsLive: saved.access_token === broker.loginTokens.at(-1),
      sameBroker: saved.broker === lapsed.broker,
      sameCredential: saved.credential_id === lapsed.credential_id,
      sameKey: saved.key === lapsed.key,
      noRevokedTrade: broker.revokedTrades.length === revokedBefore,
    }).toEqual({
      eachPresentedOnce: true,
      firstPresentedTheLapsedLogin: true,
      refreshRotated: true,
      savedIsLive: true,
      sameBroker: true,
      sameCredential: true,
      sameKey: true,
      noRevokedTrade: true,
    })
    for (const [at, result] of results.entries()) {
      expect(result.isError).toBe(false)
      expect(result.text).toContain(`Session ${threads[at]}`)
      expect(result.text).toContain("[exit 0]")
    }

    // The saved sign-in works: a session with no traded token of its own trades with it, and no
    // refresh is needed for that.
    const refreshesAfter = broker.refreshes.length
    const tradesAfter = broker.trades.length
    const check = await whoami("thread-check-3333")
    expect({
      noRefresh: broker.refreshes.length === refreshesAfter,
      noRevokedTrade: broker.revokedTrades.length === revokedBefore,
      traded: broker.trades.length > tradesAfter,
      eachCallTraded: eachCallTraded(),
    }).toEqual({ noRefresh: true, noRevokedTrade: true, traded: true, eachCallTraded: true })
    expect(check.isError).toBe(false)
    expect(check.text).toContain("[exit 0]")
  })
})
