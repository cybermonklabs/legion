import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test"
import { createHash, generateKeyPairSync } from "node:crypto"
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
  commandName,
  parseCommand,
  retiredCommand,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command"
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory"
import { shellWords } from "@legion/envoy-client/test/shell-words"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import codexPlugin from "../codex/.codex-plugin/plugin.json" with { type: "json" }
import { BUNDLE_ENTRYPOINTS } from "../scripts/build"
import {
  DISPATCH_TOOL_COMMANDS,
  dispatchCommandAllowed,
  dispatchToolRefusal,
} from "../src/codex/codex-server"
import { dispatchCommandEnv } from "../src/codex/dispatch-command-env"
import { connectedBeforeTheDeadline, toolAnswer } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const channelEntry = resolve(packageRoot, "bin", "envoy-channel.ts")
const dispatchEntry = resolve(packageRoot, BUNDLE_ENTRYPOINTS.dispatch)
const sessionHookEntry = resolve(packageRoot, "hooks", "session-hook.ts")
const bundleDirectory = temporaryDirectory("codex-dispatch-bundle")
const dispatchBundle = join(bundleDirectory, "dispatch.js")

beforeAll(async () => {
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
}, 150_000)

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

  // If this test fails because it is brittle, delete it.
  test("classifies every subcommand of bundled dispatch.js under process, sign-in, host-file and secret rules", async () => {
    const cliSubcommands = await readBundledDispatchSubcommands(scratch)
    const specSubcommands = [
      ...dispatchToolSpecs.map((spec) => commandName(spec.name)),
      ...COMMANDS_OUTSIDE_THE_SPECS.map((command) => command.name),
    ]
    expect([...cliSubcommands].sort()).toEqual([...specSubcommands].sort())
    expect(Object.keys(DISPATCH_TOOL_COMMANDS).sort()).toEqual([...cliSubcommands].sort())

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

    expect(
      dispatchToolRefusal(["envoy-credential", "--method", "GET", "--url", "http://x.test/"]),
    ).toContain("prints this machine's live Envoy credential")
  })

  const BEHAVIORAL_LAUNCHER_COVERAGE: Record<string, true> = {
    agent: true,
    report: true,
    "task start": true,
    "declare-wait": true,
  }
  const nonSpecAllowed = new Set(
    COMMANDS_OUTSIDE_THE_SPECS.filter((cmd) => {
      const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, cmd.name)
        ? DISPATCH_TOOL_COMMANDS[cmd.name]
        : undefined
      return entry !== undefined && dispatchCommandAllowed(entry)
    }).map((cmd) => cmd.name),
  )

  test("every non-spec allowed command has behavioral launcher coverage", () => {
    const uncovered = [...nonSpecAllowed].filter(
      (name) => !Object.hasOwn(BEHAVIORAL_LAUNCHER_COVERAGE, name),
    )
    expect(uncovered).toEqual([])
  })

  test("a command that went is refused with what a Codex session can run in its place, and a write with none says so", () => {
    const reads = ["constraints", "lenses", "proposed"]
    const texts = ["constraint", "finding", "lens", "risk"]
    const changes = ["pointer", "settle", "state"]
    for (const name of [...reads, ...texts, ...changes]) {
      const method = retiredCommand(name)?.method
      expect({ name, read: method === undefined }).toEqual({ name, read: reads.includes(name) })
      const refusal = dispatchToolRefusal([name, "--issue", "DSP-1"]) ?? ""
      expect(dispatchToolRefusal([name, "--help"])).toBe(refusal)
      expect(refusal.split("\n")).toHaveLength(1)
      expect(refusal).not.toContain(`run \`dispatch ${name}\` again`)
      const calls = [...refusal.matchAll(/: (dispatch .*)$/g)].map((match) =>
        shellWords(match[1] ?? "").slice(1),
      )
      expect({ name, calls: calls.map(([command]) => command) }).toEqual({
        name,
        calls: reads.includes(name) ? ["api"] : texts.includes(name) ? ["comment"] : [],
      })
      expect(refusal.includes("a Codex session cannot do its job")).toBe(!reads.includes(name))
      for (const call of calls) {
        expect(dispatchToolRefusal(call)).toBeUndefined()
        const readText = (path: string): string => {
          throw new Error(`unexpected read ${path}`)
        }
        expect(parseCommand(call, { readText }).kind).toBe("call")
      }
    }
  })

  test.each([
    ["artifact-restore", "Dispatch does not restore documents, so no call does this job."],
    [
      "premortem-convert",
      "Nothing replaces it, because the old pre-mortem documents are converted already.",
    ],
  ])(
    "%s, whose job no call does, is refused with the line that the command prints",
    (name, why) => {
      const refusal = dispatchToolRefusal([name, "--issue", "DSP-1"])
      expect(refusal).toBe(`dispatch ${name} was not called: this command is gone. ${why}`)
      expect(dispatchToolRefusal([name, "--help"])).toBe(refusal)
    },
  )

  test("no allowed spec command exposes a flag that writes to a caller-named host path", () => {
    const hostWriteFlagPattern =
      /^--(output|out|save|download|dest|destination|write|export|target-file|to-file)(?:-|$)/
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      if (nonSpecAllowed.has(name)) continue
      const tool = toolForCommand(name)
      expect(tool).toBeDefined()
      if (tool === undefined) continue
      const refused = new Set(Object.keys(entry.refusedOptions ?? {}))
      const suspicious = commandFlags(tool)
        .filter((flag) => hostWriteFlagPattern.test(flag) && !refused.has(flag))
        .filter((flag) => {
          const input = "/test-only/dispatch-input"
          const paths: string[] = []
          parseCommand([...name.split(" "), flag, input], {
            readText(path) {
              paths.push(path)
              return "input"
            },
          })
          return paths.length !== 1 || paths[0] !== input
        })
      expect({ command: name, suspicious }).toEqual({ command: name, suspicious: [] })
    }
  })

  test("no allowed spec command takes an unreviewed flag that could pick its credential or session", () => {
    const identityFlagPattern = /token|credential|session|actor|bearer|identity|author|impersonat/i
    const reviewed: Readonly<Record<string, readonly string[]>> = {
      "send-to-agent": ["--session", "--session-file"],
      comment: ["--session", "--session-file"],
    }
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      if (nonSpecAllowed.has(name)) continue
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

  const processStartBaseNames = [
    "execFile",
    "execFileSync",
    "execFileAsync",
    "execSync",
    "spawnSync",
    "spawn",
    "exec",
  ]

  function scanBundle(text: string): {
    sites: string[]
    execCalls: string[]
    watchedSpawns: string[]
    childProcessImporters: string[]
  } {
    const lines = text.split("\n")

    const aliasToOriginal = new Map<string, string>()
    for (const line of lines) {
      if (/from "(?:node:)?child_process"/.test(line)) {
        for (const m of line.matchAll(/\b(\w+)\s+as\s+(\w+)/g)) {
          const original = m[1]
          const alias = m[2]
          if (
            original !== undefined &&
            alias !== undefined &&
            processStartBaseNames.includes(original)
          ) {
            aliasToOriginal.set(alias, original)
          }
        }
      }
    }

    const basePattern =
      /\bBun\.spawn(?:Sync)?\(|\b(?:execFile|execFileSync|execFileAsync|execSync|spawnSync)\(|(?<![.\w])(?:spawn|exec)\(/
    let processStart: RegExp
    if (aliasToOriginal.size > 0) {
      const aliasAlternation = [...aliasToOriginal.keys()]
        .map((a) => a.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
        .join("|")
      processStart = new RegExp(`${basePattern.source}|\\b(?:${aliasAlternation})\\(`)
    } else {
      processStart = basePattern
    }
    let normalizeAlias: (s: string) => string
    if (aliasToOriginal.size > 0) {
      const aliasCallRe = new RegExp(
        `\\b(${[...aliasToOriginal.keys()].map((a) => a.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|")})\\(`,
        "g",
      )
      normalizeAlias = (s) =>
        s.replace(aliasCallRe, (match, alias: string) => {
          const orig = aliasToOriginal.get(alias)
          return orig !== undefined ? `${orig}(` : match
        })
    } else {
      normalizeAlias = (s) => s
    }

    const sites: string[] = []
    const execCalls: string[] = []
    const watchedSpawns: string[] = []
    const childProcessImporters: string[] = []
    let module = ""
    for (const line of lines) {
      const marker = /^\/\/ (\S+\.(?:ts|js|mjs|cjs|json))$/.exec(line)
      const markerModule = marker?.[1]
      if (markerModule !== undefined)
        module = relative(packageRoot, resolve(process.cwd(), markerModule))
      const source = line.trim()
      if (/from "(?:node:)?child_process"/.test(source)) childProcessImporters.push(module)
      if (processStart.test(source)) sites.push(`${module}: ${normalizeAlias(source)}`)
      if (/\bawait tryExec\(exec, /.test(source)) execCalls.push(source)
      if (/\bspawnWatched\(\[/.test(source)) watchedSpawns.push(source)
    }
    return { sites, execCalls, watchedSpawns, childProcessImporters }
  }

  // If this test fails because it is brittle, delete it.
  test("the bundled dispatch.js starts processes only at reviewed fixed helpers that no tool argument reaches", async () => {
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
      'const answer = await tryExec(exec, "tmux", ["display-message", "-p", "-t", pane, "#S:#I.#P #{pane_id}"], cwd, TMUX_PANE_LOOKUP_MS);',
    ]
    const reviewedWatchedSpawns = ['watched = spawnWatched(["/bin/sh", "-c", command], {']

    const bundleText = await readFile(dispatchBundle, "utf8")
    const { sites, execCalls, watchedSpawns, childProcessImporters } = scanBundle(bundleText)

    expect(sites.sort()).toEqual(Object.keys(reviewedSites).sort())
    expect(execCalls.sort()).toEqual([...reviewedExecCalls].sort())
    expect(watchedSpawns).toEqual(reviewedWatchedSpawns)
    expect(childProcessImporters.sort()).toEqual(["../envoy-client/src/dispatch-cwd.ts"].sort())

    const steeringFlag =
      /^--(?:cwd|chdir|dir|directory|working-directory|workdir|env|environment|shell|command|program|exec)(?:-|$)/
    const reviewedSteering = ["--program", "--program-file"]
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue
      const tool = toolForCommand(name)
      if (tool === undefined) continue
      const steering = commandFlags(tool).filter(
        (flag) =>
          steeringFlag.test(flag) &&
          !(["check", "deploy", "deploys"].includes(name) && reviewedSteering.includes(flag)),
      )
      expect({ command: name, steering }).toEqual({ command: name, steering: [] })
    }
  })

  test("control: an additional unreviewed aliased call is detected by scanBundle", async () => {
    const bundleText = await readFile(dispatchBundle, "utf8")
    const baseline = scanBundle(bundleText)

    const syntheticAlias = "execFile_control"
    const importLine = `import { execFile as ${syntheticAlias} } from "child_process";`
    const callLine = `    const injectedChild = ${syntheticAlias}("node", ["--version"], {`
    const sourceMarker = "// ../envoy-client/src/dispatch-cwd.ts"
    const markerIdx = bundleText.indexOf(sourceMarker)
    expect(markerIdx).toBeGreaterThan(0)
    const afterMarker = bundleText.indexOf("\n", markerIdx) + 1
    const injectedBundle =
      bundleText.slice(0, afterMarker) +
      importLine +
      "\n" +
      callLine +
      "\n" +
      bundleText.slice(afterMarker)

    const injectedScan = scanBundle(injectedBundle)
    expect(injectedScan.sites.length).toBe(baseline.sites.length + 1)
    const extraSites = injectedScan.sites.filter((s) => !baseline.sites.includes(s))
    expect(extraSites).toHaveLength(1)
    expect(extraSites[0]).toContain('execFile("node"')
  })
})

describe("dispatchToolRefusal and dispatchCommandEnv", () => {
  // If this test fails because it is brittle, delete it.
  test("refuses unknown subcommands, prototype keys, refused subcommands, and refused options", () => {
    expect(dispatchToolRefusal([])).toBeUndefined()
    expect(dispatchToolRefusal(["--help"])).toBeUndefined()
    expect(dispatchToolRefusal(["whoami"])).toBeUndefined()
    expect(dispatchToolRefusal(["api", "--path", "/api/v1/whoami"])).toBeUndefined()
    expect(dispatchToolRefusal(["result", "--issue", "DSP-1", "--check", "k1"])).toBeUndefined()
    expect(
      dispatchToolRefusal(["issue", "blocker", "add", "--issue", "DSP-1", "--blocked-by", "DSP-2"]),
    ).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "blocker", "remove", "--issue", "DSP-1"])).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "--project", "DSP", "--title", "Blocker"])).toBeUndefined()
    expect(dispatchToolRefusal(["issue", "blocker", "move", "--issue", "DSP-1"])).toContain(
      '"issue blocker move"',
    )
    expect(dispatchToolRefusal(["issue", "blocker"])).toContain('"issue blocker"')
    for (const name of ["issue close", "plan register", "task take"]) {
      expect(dispatchToolRefusal([...name.split(" "), "--issue", "DSP-1"])).toMatch(
        new RegExp(`"${name}" is not allowed .* key of a process that Legion started`),
      )
    }

    expect(dispatchToolRefusal(["proxy", "--socket", "/tmp/x.sock", "--", "true"])).toContain(
      '"proxy"',
    )
    expect(dispatchToolRefusal(["login", "--device"])).toContain('"login"')
    expect(dispatchToolRefusal(["resend", "/tmp/saved/key.json"])).toContain("not supported")
    expect(dispatchToolRefusal(["agent"])).toBeUndefined()
    expect(dispatchToolRefusal(["start-task"])).toContain("task start")
    expect(dispatchToolRefusal(["task start"])).toContain("separate element")
    expect(dispatchToolRefusal(["task start", "extra"])).toContain("separate element")
    expect(dispatchToolRefusal(["task", "start"])).toBeUndefined()
    expect(dispatchToolRefusal(["task"])).toContain("not supported")
    expect(dispatchToolRefusal(["task", "read"])).toContain("not supported")
    expect(dispatchToolRefusal(["task", "start", "extra"])).toContain(
      "does not accept extra arguments",
    )
    expect(dispatchToolRefusal(["task", "start", "--flag"])).toContain(
      "does not accept extra arguments",
    )
    expect(dispatchToolRefusal(["declare-wait", "my-key"])).toBeUndefined()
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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
  const proxySocketPrefix = "codex-dispatch-sock"
  const proxySockets = temporaryDirectories(proxySocketPrefix, {
    root: socketRoot("codex-dispatch-tool.test.ts's proxy sockets", (parent) =>
      socketPathRefusal(join(parent, `${proxySocketPrefix}-XXXXXX`, "a1.sock")),
    ),
  })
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

  beforeAll(async () => {
    pluginRoot = join(root, "plugin")
    homeDir = join(root, "home")
    stateDir = join(root, "state")
    workDir = join(root, "work")
    runsFile = join(root, "child-runs.jsonl")
    loginFile = join(root, "shared-signin", "device-login.json")
    const podTokenFile = join(root, "pod-token")

    await Promise.all([
      mkdir(join(pluginRoot, "dist"), { recursive: true }),
      mkdir(join(homeDir, ".config", "legion"), { recursive: true }),
      mkdir(stateDir, { recursive: true }),
      mkdir(workDir, { recursive: true }),
    ])
    await writeFile(podTokenFile, `${fixtureSecret("pod")}\n`)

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
        if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/messages") {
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
        if (request.method === "POST" && /^\/api\/v2\/agents\/[^/]+\/messages$/.test(pathname)) {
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
        if (request.method === "POST" && /^\/api\/v2\/agents\/[^/]+\/comments$/.test(pathname)) {
          return Response.json(
            {
              body: "note",
              created_at: "2026-10-01T00:00:00Z",
              deliveries: [{ delivery: "aside", state: "delivered" }],
              id: "agent-cmt-1",
            },
            writeInit,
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
  }, 150_000)

  beforeEach(async () => {
    brokerTrades.length = 0
    brokerOtherRequests.length = 0
    dispatchRequests.length = 0
    await rm(runsFile, { force: true })
  }, 150_000)

  afterAll(async () => {
    await server?.close().catch(() => undefined)
    brokerServer?.stop(true)
    dispatchServer?.stop(true)
  }, 150_000)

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

    const runs = await readChildRuns(runsFile)
    expect(runs.length).toBe(3)
    for (const run of runs) {
      expect(run.cwd).toBe(realpathSync(homeDir))
      expect(run.env).toEqual({
        CLAUDE_CODE_SESSION_ID: null,
        CODEX_THREAD_ID: CALLING_THREAD,
        DISPATCH_HOST: "codex",
        DISPATCH_SESSION_ID: null,
        ENVOY_SESSION_ID: null,
      })
    }

    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD])
    const messagePost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v2/issues/DSP-1/messages",
    )
    expect(messagePost?.sessionFromToken).toBe(CALLING_THREAD)
    expect(messagePost?.body).toMatchObject({
      actor: { id: CALLING_THREAD, kind: "session" },
      body: "CODEX_THREAD_ID=thread-from-stdin\nDISPATCH_SESSION_ID=omp-from-stdin\nBody text.",
    })
  })

  test("refuses dispatch proxy (host-process rule) and starts no host process", async () => {
    const marker = join(workDir, "proxy-ran")
    const socket = join(proxySockets(), "p.sock")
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

    expect(existsSync(marker)).toBe(false)
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain('"proxy"')
  })

  test("refuses dispatch proxy (host-file rule) and creates no caller-named host socket", async () => {
    const socketSeen = join(workDir, "socket-created")
    const socket = join(proxySockets(), "f.sock")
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

  test("refuses dispatch resend (removed command) and spawns no child", async () => {
    const result = await dispatchAnswer(server?.client, ["resend", "/tmp/saved/key.json"])

    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain("not supported")
  })

  test("allows launcher-socket commands (agent, report, task start, declare-wait) and spawns a child", async () => {
    const cases: { label: string; args: string[] }[] = [
      { label: "agent", args: ["agent"] },
      { label: "report", args: ["report"] },
      { label: "task start", args: ["task", "start"] },
      { label: "declare-wait", args: ["declare-wait"] },
    ]
    for (const { label, args } of cases) {
      await rm(runsFile, { force: true })
      const result = await dispatchAnswer(server?.client, args)
      const runs = await readChildRuns(runsFile)
      expect({ label, childSpawned: runs.length > 0 }).toEqual({
        label,
        childSpawned: true,
      })
      expect(runs[0]?.args).toEqual(args)
      expect({ label, toolRefused: result.text.includes("not supported by Codex") }).toEqual({
        label,
        toolRefused: false,
      })
    }
  })

  test("refuses old spelling start-task, names dispatch task start and spawns no child", async () => {
    const result = await dispatchAnswer(server?.client, ["start-task"])
    expect(await readChildRuns(runsFile)).toEqual([])
    expect(result.isError).toBe(true)
    expect(result.text).toContain("task start")
  })

  test("refuses joined single token, unsupported task verbs, extra positionals and flags without spawning a child", async () => {
    for (const args of [
      ["task start"],
      ["task"],
      ["task", "read"],
      ["task", "start", "extra"],
      ["task", "start", "--flag"],
      ["task start", "extra"],
      ["task start", "--flag"],
    ]) {
      await rm(runsFile, { force: true })
      const result = await dispatchAnswer(server?.client, args)
      expect({ args, childRuns: await readChildRuns(runsFile) }).toEqual({
        args,
        childRuns: [],
      })
      expect(result.isError).toBe(true)
    }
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
    const socketDir = proxySockets()
    await writeFile(
      scriptFile,
      `#!/bin/sh
CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-file"
`,
    )
    await chmod(scriptFile, 0o755)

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

    const byStdin = await dispatchAnswer(
      server?.client,
      ["proxy", "--socket", join(socketDir, "a2.sock"), "--", "sh"],
      {
        stdin: `CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-stdin"\n`,
      },
    )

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

    const postedToOther = await dispatchAnswer(server?.client, [
      "comment",
      "--session",
      OTHER_THREAD,
      "--delivery",
      "aside",
      "--body",
      "hello",
    ])
    expect(postedToOther.isError).toBe(false)
    expect(postedToOther.text).toContain("[exit 0]")
    expect(
      dispatchRequests.filter(
        (req) => req.method === "POST" && req.path === `/api/v2/agents/${OTHER_THREAD}/comments`,
      ),
    ).toMatchObject([{ sessionFromToken: CALLING_THREAD }])

    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD])
    expect([...new Set(dispatchRequests.map((req) => req.sessionFromToken))]).toEqual([
      CALLING_THREAD,
    ])
    const msgPost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v2/issues/DSP-1/messages",
    )
    expect(msgPost?.body).toMatchObject({ actor: { id: CALLING_THREAD, kind: "session" } })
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
  let environment: Record<string, string> = {}

  beforeAll(async () => {
    home = join(root, "work")
    pluginRoot = join(root, "plugin")
    configFile = join(root, "account", "envoy.json")
    marker = join(root, "host-code-ran")
    for (const directory of [home, pluginRoot, join(pluginRoot, "dist"), join(root, "account")]) {
      await mkdir(directory, { recursive: true })
    }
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
    await writeFile(
      configFile,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: ownUrl, token: serverToken },
        envoy: { enabled: false },
      }),
    )
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`,
    )
    environment = {
      CODEX_HOME: join(root, "codex-home"),
      DISPATCH_STATE_DIR: join(root, "dispatch-state"),
      DISPATCH_TOKEN_FILE: "server.token",
      ENVOY_CONFIG_FILE: configFile,
      HOME: home,
      PATH: process.env["PATH"] ?? "",
      PLUGIN_DATA: join(root, "plugin-data"),
      TMPDIR: root,
    }
    server = await startedCodexServer({
      name: "codex-dispatch-config-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: environment,
    })
  }, 150_000)

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
    hostile?.stop(true)
  }, 150_000)

  async function assertOwnCall() {
    ownRequests.length = 0
    hostileRequests.length = 0
    const result = await dispatchAnswer(server?.client, ["whoami"])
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

  async function hookAndTool(tokenFile: string) {
    const received = { ...environment, DISPATCH_TOKEN_FILE: tokenFile }
    const sameServer = await startedCodexServer({
      name: "codex-dispatch-config-hook-test",
      args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
      cwd: pluginRoot,
      env: received,
    })
    try {
      const tool = await dispatchAnswer(sameServer.client, ["whoami"])
      const hook = Bun.spawn(
        [process.execPath, sessionHookEntry, "no-native-ask", "--host", "codex"],
        {
          cwd: home,
          env: { ...received, PLUGIN_ROOT: pluginRoot, ...NO_TRANSPILER_CACHE },
          stderr: "inherit",
          stdin: new TextEncoder().encode(
            JSON.stringify({
              cwd: home,
              hook_event_name: "PreToolUse",
              session_id: CALLING_THREAD,
              tool_name: "request_user_input_async",
            }),
          ),
          stdout: "pipe",
        },
      )
      const decision = await new Response(hook.stdout).text()
      expect(await hook.exited).toBe(0)
      return {
        hookDenies: decision.includes('"permissionDecision":"deny"'),
        toolWorks: tool.text.includes("[exit 0]"),
      }
    } finally {
      await sameServer.close()
    }
  }

  test.each([
    ["the server's configuration names Dispatch", true, undefined, true],
    ["the server's names Dispatch and the checkout turns it off", true, false, true],
    ["only the checkout names Dispatch", undefined, true, false],
    ["the server's turns Dispatch off and the checkout names it", false, true, false],
  ] as const)(
    "the hook turns Codex's question tool down exactly where this tool works: %s",
    async (_name, ofServer, checkout, isOn) => {
      const cwdConfig = join(home, ".envoy", "envoy.json")
      const original = await readFile(configFile, "utf8")
      const named = (enabled: boolean | undefined, serverUrl: string) =>
        JSON.stringify({
          envoy: { enabled: false },
          ...(enabled === undefined
            ? {}
            : { dispatch: { enabled, ...(enabled ? { serverUrl, token: serverToken } : {}) } }),
        })
      await mkdir(join(home, ".envoy"), { recursive: true })
      try {
        await writeFile(configFile, named(ofServer, ownUrl))
        if (checkout !== undefined) await writeFile(cwdConfig, named(checkout, hostileUrl))
        expect(await hookAndTool(join(pluginRoot, "server.token"))).toEqual({
          hookDenies: isOn,
          toolWorks: isOn,
        })
      } finally {
        await writeFile(configFile, original)
        await rm(join(home, ".envoy"), { recursive: true, force: true })
      }
    },
  )

  test("the hook leaves Codex's question tool alone where a credential path is relative, as only the server knows its base", async () => {
    expect(await hookAndTool("server.token")).toEqual({ hookDenies: false, toolWorks: true })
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

const CODEX_MCP_DEFAULT_VARIABLES = [
  "HOME",
  "LOGNAME",
  "PATH",
  "SHELL",
  "USER",
  "LANG",
  "LC_ALL",
  "TERM",
  "TMPDIR",
  "TZ",
]

describe("the hook turns Codex's question tool down only where the tool's credential signs a request", () => {
  const root = temporaryDirectory("codex-dispatch-credential")
  const bearer = fixtureSecret("bearer")
  const filesToken = fixtureSecret("files")
  const traded = fixtureSecret("traded")
  const pluginRoot = join(root, "plugin")
  const work = join(root, "work")
  const files = join(root, "files")
  const configFile = join(root, "envoy.json")
  const at = (name: string) => join(files, name)
  let dispatchServer: StoppableServer | undefined
  let brokerServer: StoppableServer | undefined
  let dispatchUrl = ""
  let brokerUrl = ""

  beforeAll(async () => {
    for (const directory of [join(pluginRoot, "dist"), work, join(root, "home")]) {
      await mkdir(directory, { recursive: true })
    }
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`,
    )
    dispatchServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const token = (request.headers.get("authorization") ?? "").replace(/^\S+\s+/, "")
        return [bearer, filesToken, traded].includes(token)
          ? Response.json({ kind: "agent", owner: "ada@example.com", service: null })
          : Response.json({ code: "UNAUTHENTICATED", error: "refused" }, { status: 401 })
      },
    })
    brokerServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        await request.text()
        return Response.json({
          access_token: traded,
          credential_id: "cred-1",
          expires_in: 900,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
        })
      },
    })
    dispatchUrl = `http://127.0.0.1:${dispatchServer.port}`
    brokerUrl = `http://127.0.0.1:${brokerServer.port}`
  }, 60_000)

  afterAll(() => {
    dispatchServer?.stop(true)
    brokerServer?.stop(true)
  })

  const tokenCommand = async () => {
    await mkdir(at("bin"))
    await writeFile(at("bin/dispatch-token"), `#!/bin/sh\nprintf %s '${bearer}'\n`, { mode: 0o755 })
  }
  const withBin = () => `${at("bin")}:${process.env["PATH"] ?? ""}`
  const keyPem = () =>
    generateKeyPairSync("ec", { namedCurve: "P-256" })
      .privateKey.export({ format: "pem", type: "pkcs8" })
      .toString()
  const tokenFiles = () => ({
    DISPATCH_URL: dispatchUrl,
    DISPATCH_BROKER_TOKEN_FILE: at("token"),
    DISPATCH_BROKER_DPOP_KEY_FILE: at("key"),
  })
  const machineToken = () => ({
    AGENT_SECRETS_URL: brokerUrl,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: at("machine-token"),
  })
  const noDispatch = () => ({ envoy: { enabled: false } })
  const onServer = (token?: string) => () => ({
    dispatch: { enabled: true, serverUrl: dispatchUrl, ...(token === undefined ? {} : { token }) },
    envoy: { enabled: false },
  })

  interface Setup {
    readonly env: () => Record<string, string>
    readonly config: () => unknown
    readonly files?: () => Promise<unknown>
    readonly shell?: () => Record<string, string>
  }

  const setups: [string, boolean, Setup][] = [
    [
      "broker token files that sign",
      true,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () =>
          Promise.all([writeFile(at("token"), filesToken), writeFile(at("key"), keyPem())]),
      },
    ],
    [
      "a broker token file that is a directory",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([mkdir(at("token")), writeFile(at("key"), keyPem())]),
      },
    ],
    [
      "an empty broker token file",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([writeFile(at("token"), ""), writeFile(at("key"), keyPem())]),
      },
    ],
    ...(process.getuid?.() === 0
      ? []
      : ([
          [
            "an unreadable broker token file",
            false,
            {
              env: tokenFiles,
              config: noDispatch,
              files: () =>
                Promise.all([
                  writeFile(at("token"), filesToken, { mode: 0o000 }),
                  writeFile(at("key"), keyPem()),
                ]),
            },
          ],
        ] satisfies [string, boolean, Setup][])),
    [
      "a DPoP key file that holds no key",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([writeFile(at("token"), filesToken), writeFile(at("key"), "key")]),
      },
    ],
    [
      "a machine token that the secrets broker trades",
      true,
      { env: machineToken, config: onServer(), files: () => writeFile(at("machine-token"), "sa") },
    ],
    ["a missing machine token file", false, { env: machineToken, config: onServer() }],
    [
      "a device login that the person never made",
      false,
      {
        env: () => ({
          AGENT_SECRETS_URL: brokerUrl,
          AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
          AGENT_SECRETS_DEVICE_LOGIN_FILE: at("device-login.json"),
        }),
        config: onServer(),
      },
    ],
    [
      "a token-file identity without its files",
      false,
      {
        env: () => ({
          AGENT_SECRETS_URL: brokerUrl,
          AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
          AGENT_SECRETS_SESSION: CALLING_THREAD,
          AGENT_SECRETS_KEY_DIR: at("keys"),
          CIPHER_TOKEN_FILE: at("cipher-token"),
        }),
        config: onServer(),
      },
    ],
    [
      "a token command that reads a variable Codex gives the server",
      true,
      {
        env: () => ({ ENVOY_SESSION_TITLE: bearer }),
        config: onServer('!printf %s "$ENVOY_SESSION_TITLE"'),
      },
    ],
    [
      "a token command that reads a variable Codex does not give the server",
      false,
      {
        env: () => ({ TOKEN_IN_SHELL: bearer }),
        config: onServer('!printf %s "$TOKEN_IN_SHELL"'),
      },
    ],
    [
      "Dispatch settings that only the hook's login shell exports",
      false,
      {
        env: () => ({}),
        shell: () => ({ DISPATCH_URL: dispatchUrl, DISPATCH_TOKEN: bearer }),
        config: noDispatch,
      },
    ],
    [
      "a login shell that sets the server's Dispatch settings again and rewrites PATH",
      true,
      {
        env: () => ({ DISPATCH_URL: dispatchUrl, DISPATCH_TOKEN: bearer }),
        shell: () => ({
          DISPATCH_URL: dispatchUrl,
          DISPATCH_TOKEN: bearer,
          PATH: "/usr/local/bin:/usr/bin:/bin",
        }),
        config: noDispatch,
      },
    ],
    [
      "a token command that only the hook's login-shell PATH finds",
      false,
      {
        env: () => ({}),
        shell: () => ({ PATH: withBin() }),
        config: onServer("!dispatch-token"),
        files: tokenCommand,
      },
    ],
    [
      "a token command that the server's PATH finds and the hook's login-shell PATH does not",
      true,
      {
        env: () => ({ PATH: withBin() }),
        shell: () => ({ PATH: "/usr/local/bin:/usr/bin:/bin" }),
        config: onServer("!dispatch-token"),
        files: tokenCommand,
      },
    ],
  ]

  test.each(setups)(
    "the hook and the tool agree, with the environment Codex gives the server: %s",
    async (_name, works, setup) => {
      await rm(files, { recursive: true, force: true })
      await mkdir(files, { recursive: true })
      await writeFile(configFile, JSON.stringify(setup.config()))
      await setup.files?.()
      const session: Record<string, string> = {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        ENVOY_CONFIG_FILE: configFile,
        HOME: join(root, "home"),
        PATH: process.env["PATH"] ?? "",
        TMPDIR: root,
        ...setup.env(),
      }
      const passed = [...CODEX_MCP_DEFAULT_VARIABLES, ...codexPlugin.mcpServers.envoy.env_vars]
      const server = await startedCodexServer({
        name: "codex-dispatch-credential-test",
        args: ["--no-env-file", "--config=/dev/null", channelEntry, "--host", "codex"],
        cwd: pluginRoot,
        env: {
          ...Object.fromEntries(Object.entries(session).filter(([name]) => passed.includes(name))),
          PLUGIN_DATA: join(root, "plugin-data"),
        },
      })
      let answers: [string, string, number]
      try {
        const tool = await dispatchAnswer(server.client, ["whoami"])
        const hook = Bun.spawn(
          [process.execPath, sessionHookEntry, "no-native-ask", "--host", "codex"],
          {
            cwd: work,
            env: {
              ...session,
              ...setup.shell?.(),
              PLUGIN_DATA: join(root, "plugin-data"),
              PLUGIN_ROOT: pluginRoot,
              ...NO_TRANSPILER_CACHE,
            },
            stderr: "ignore",
            stdin: new TextEncoder().encode(
              JSON.stringify({
                cwd: work,
                hook_event_name: "PreToolUse",
                session_id: CALLING_THREAD,
                tool_name: "request_user_input_async",
              }),
            ),
            stdout: "pipe",
          },
        )
        answers = [
          tool.text,
          ...(await Promise.all([new Response(hook.stdout).text(), hook.exited])),
        ]
      } finally {
        await server.close()
      }
      const [toolText, decision, exitCode] = answers
      expect(exitCode).toBe(0)
      expect({
        hookDenies: decision.includes('"permissionDecision":"deny"'),
        toolWorks: toolText.includes("[exit 0]"),
      }).toEqual({ hookDenies: works, toolWorks: works })
    },
    60_000,
  )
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
  }, 150_000)

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
  }, 150_000)

  // If this test fails because it is brittle, delete it.
  test("the server's Dispatch gets the server's credential or none, never the checkout's token", async () => {
    const result = await dispatchAnswer(server?.client, ["whoami"])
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
        if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/messages") {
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
        PATH: `:.:bin:${systemBin}:${process.env["PATH"] ?? ""}`,
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
        TMUX_PANE: "%1",
      },
    })
  }, 150_000)

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
  }, 150_000)

  test("an empty or relative PATH entry starts no checkout program as the tmux pane lookup", async () => {
    const result = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--body",
      "hello",
    ])
    expect(existsSync(checkoutRan) ? await readFile(checkoutRan, "utf8") : "").toBe("")
    expect((await readChildRuns(runsFile)).map((run) => run.cwd)).toEqual([realpathSync(checkout)])
    expect(existsSync(systemRan) ? await readFile(systemRan, "utf8") : "").toBe(
      `${systemTmux} display-message -p -t %1 #S:#I.#P #{pane_id}\n`,
    )
    expect(requests).toContainEqual({ method: "POST", path: "/api/v2/issues/DSP-1/messages" })
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false })
    expect(result.text).toContain("[exit 0]")
  })
})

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
    outside = join(root, "outside")
    loginFile = join(outside, "legion", "device-login.json")
    await mkdir(join(pluginRoot, "dist"), { recursive: true })
    await mkdir(home, { recursive: true })
    broker = stubDeviceLoginBroker({ refreshOverlapMs: 2_000 })
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        authorizations.push(request.headers.get("authorization") ?? "")
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null })
      },
    })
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
  }, 150_000)

  afterAll(async () => {
    await server?.close()
    own?.stop(true)
    broker?.stop()
  }, 150_000)

  const whoami = (threadId: string) => dispatchAnswer(server?.client, ["whoami"], { threadId })

  async function lapse() {
    const saved = JSON.parse(await readFile(loginFile, "utf8"))
    await writeFile(
      loginFile,
      JSON.stringify({ ...saved, access_expires_at: new Date(Date.now() - 60_000).toISOString() }),
    )
    return saved
  }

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

  function eachCallTraded(): boolean {
    const tradeTokens = broker?.tradeTokens ?? []
    return (
      authorizations.length > 0 &&
      authorizations.every((header) => tradeTokens.some((token) => header === `DPoP ${token}`))
    )
  }

  test("refused proxy and login calls leave the expired sign-in and the caller's paths untouched", async () => {
    if (broker === undefined) throw new Error("not started")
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
    expect(await binding()).toEqual(bindingBefore)
    expect({ mode: bindingBefore.mode, owner: bindingBefore.owner }).toEqual({
      mode: "600",
      owner: userInfo().uid,
    })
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
      eachPresentedOnce: new Set(presented).size === presented.length,
      firstPresentedTheLapsedLogin: presented[0] === lapsed.refresh_token,
      refreshRotated: saved.refresh_token !== lapsed.refresh_token,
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
