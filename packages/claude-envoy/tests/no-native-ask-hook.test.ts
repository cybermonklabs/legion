import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { refusingOrigin } from "@legion/test-fixtures/refused-port"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import hooks from "../hooks/hooks.json" with { type: "json" }
import { codexServerReceived } from "../src/codex/codex-standby"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const hookEntry = join(packageRoot, "hooks", "session-hook.ts")
const dispatchEntry = join(packageRoot, "..", "envoy-client", "bin", "dispatch.ts")
const makeDirectory = temporaryDirectories("claude-envoy-no-native-ask")
const askCall = {
  session_id: "s-1",
  hook_event_name: "PreToolUse",
  tool_name: "AskUserQuestion",
  tool_input: { questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
}
const withDispatch = { DISPATCH_URL: "http://127.0.0.1:9", DISPATCH_TOKEN: fixtureSecret("dsp") }

type Ran = { readonly exitCode: number; readonly stdout: string; readonly stderr: string }

async function run(
  argv: readonly string[],
  env: Record<string, string>,
  cwd: string,
  stdin = "",
): Promise<Ran> {
  const child = Bun.spawn([...argv], {
    cwd,
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(stdin),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

async function runHook(
  env: Record<string, string>,
  input: Record<string, unknown> | string = askCall,
  hostArguments: readonly string[] = [],
  server?: Record<string, string>,
): Promise<Ran> {
  const home = makeDirectory()
  const hookEnv = { HOME: home, PLUGIN_ROOT: packageRoot, PLUGIN_DATA: home, ...env }
  if (server !== undefined) {
    const servers = join(home, "codex-servers", String(process.pid))
    await mkdir(servers, { recursive: true })
    await writeFile(
      join(servers, "1.json"),
      JSON.stringify({
        pid: process.pid,
        started: null,
        received: codexServerReceived({ HOME: hookEnv.HOME, ...server }),
      }),
    )
  }
  return await run(
    [process.execPath, hookEntry, "no-native-ask", ...hostArguments],
    hookEnv,
    home,
    typeof input === "string" ? input : JSON.stringify({ cwd: home, ...input }),
  )
}

async function envoyFile(path: string, dispatch: Record<string, unknown>): Promise<string> {
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, JSON.stringify({ dispatch }))
  return path
}

test("with Dispatch on, AskUserQuestion is denied with one line that sends the agent to dispatch ask", async () => {
  const result = await runHook(withDispatch)

  expect(result.exitCode).toBe(0)
  const output = JSON.parse(result.stdout)
  expect(output.hookSpecificOutput).toMatchObject({
    hookEventName: "PreToolUse",
    permissionDecision: "deny",
  })
  const reason: string = output.hookSpecificOutput.permissionDecisionReason
  expect(reason).toContain("ask the person with `dispatch ask` instead.")
  expect(reason).toContain("If that cannot post the question, ask the person in your reply.")
  expect(reason).not.toContain("\n")
})

test("with Dispatch off, or for another tool, the hook prints nothing and Claude Code decides", async () => {
  const off = await runHook({})
  expect(off.exitCode).toBe(0)
  expect(off.stdout).toBe("")

  const other = await runHook(withDispatch, { ...askCall, tool_name: "Bash" })
  expect(other.exitCode).toBe(0)
  expect(other.stdout).toBe("")
})

const named = (origin: string) => ({ serverUrl: origin, token: fixtureSecret("dsp") })

const AGENT_SHELLS: readonly {
  readonly name: string
  readonly asks: "with dispatch" | "natively"
  readonly place: (
    root: string,
    origin: string,
  ) => Promise<{ readonly env: Record<string, string>; readonly cwd?: string }>
}[] = [
  {
    name: "broker token files beside DISPATCH_URL, which nothing reads before a request",
    asks: "with dispatch",
    place: async (root, origin) => ({
      env: {
        DISPATCH_URL: origin,
        DISPATCH_BROKER_TOKEN_FILE: join(root, "token"),
        DISPATCH_BROKER_DPOP_KEY_FILE: join(root, "dpop-key"),
      },
    }),
  },
  {
    name: "Claude Code's envoy.json names Dispatch, and an inherited ENVOY_CONFIG_FILE turns it off",
    asks: "with dispatch",
    place: async (root, origin) => ({
      env: {
        CLAUDE_CONFIG_DIR: dirname(
          await envoyFile(join(root, "claude", "envoy.json"), named(origin)),
        ),
        ENVOY_CONFIG_FILE: await envoyFile(join(root, "inherited", "envoy.json"), {
          enabled: false,
        }),
      },
    }),
  },
  {
    name: "Claude Code's envoy.json turns Dispatch off, and an inherited ENVOY_CONFIG_FILE names it",
    asks: "natively",
    place: async (root, origin) => ({
      env: {
        CLAUDE_CONFIG_DIR: dirname(
          await envoyFile(join(root, "claude", "envoy.json"), { enabled: false }),
        ),
        ENVOY_CONFIG_FILE: await envoyFile(join(root, "inherited", "envoy.json"), named(origin)),
      },
    }),
  },
  {
    name: "CLAUDE_CONFIG_DIR is relative, and an inherited ENVOY_CONFIG_FILE names Dispatch",
    asks: "with dispatch",
    place: async (root, origin) => ({
      env: {
        CLAUDE_CONFIG_DIR: "relative/claude",
        ENVOY_CONFIG_FILE: await envoyFile(join(root, "inherited", "envoy.json"), named(origin)),
      },
    }),
  },
  {
    name: "the call runs in a checkout that turns Dispatch off, and the session started in one that names it",
    asks: "natively",
    place: async (root, origin) => {
      await envoyFile(join(root, "start", ".envoy", "envoy.json"), named(origin))
      await envoyFile(join(root, "call", ".envoy", "envoy.json"), { enabled: false })
      return { env: { CLAUDE_PROJECT_DIR: join(root, "start") }, cwd: join(root, "call") }
    },
  },
  {
    name: "the call runs in a checkout that names Dispatch, and the session started in one that turns it off",
    asks: "with dispatch",
    place: async (root, origin) => {
      await envoyFile(join(root, "start", ".envoy", "envoy.json"), { enabled: false })
      await envoyFile(join(root, "call", ".envoy", "envoy.json"), named(origin))
      return { env: { CLAUDE_PROJECT_DIR: join(root, "start") }, cwd: join(root, "call") }
    },
  },
  {
    name: "nothing names Dispatch",
    asks: "natively",
    place: async () => ({ env: {} }),
  },
]

test.each(AGENT_SHELLS.map((shell) => [shell.name, shell] as const))(
  "the hook decides as the dispatch command does in the Bash the open-asks hook sets up: %s",
  async (_name, { asks, place }) => {
    const root = makeDirectory()
    const home = join(root, "home")
    await mkdir(home)
    const placed = await place(root, refusingOrigin())
    const env = { HOME: home, CLAUDE_PLUGIN_DATA: join(root, "plugin-data"), ...placed.env }
    const cwd = placed.cwd ?? home
    const envFile = join(root, "session-env.sh")
    const start = await run(
      [process.execPath, hookEntry, "open-asks"],
      { ...env, CLAUDE_ENV_FILE: envFile },
      home,
      JSON.stringify({
        session_id: "s-1",
        cwd: home,
        hook_event_name: "SessionStart",
        source: "startup",
      }),
    )
    expect(start.exitCode).toBe(0)

    const [hook, command] = await Promise.all([
      run(
        [process.execPath, hookEntry, "no-native-ask"],
        env,
        home,
        JSON.stringify({ ...askCall, cwd }),
      ),
      run(
        [
          "/bin/sh",
          "-c",
          '. "$1" && exec "$2" "$3" read --issue LINUX-1',
          "sh",
          envFile,
          process.execPath,
          dispatchEntry,
        ],
        { ...env, CLAUDE_CODE_CHILD_SESSION: "1", CLAUDE_CODE_SESSION_ID: "s-1" },
        cwd,
      ),
    ])

    expect(hook.exitCode).toBe(0)
    expect({
      hook:
        hook.stdout === ""
          ? "natively"
          : JSON.parse(hook.stdout).hookSpecificOutput.permissionDecision === "deny"
            ? "with dispatch"
            : hook.stdout,
      command: command.exitCode === 2 ? "natively" : "with dispatch",
    }).toEqual({ hook: asks, command: asks })
  },
)

test("a hook that cannot read its call exits 1 with no decision", async () => {
  const result = await runHook(withDispatch, "not json")

  expect(result.exitCode).toBe(1)
  expect(result.stdout).toBe("")
})

test("hooks.json runs the hook before AskUserQuestion alone, and nothing else before a tool call", () => {
  const runs = Object.entries(hooks.hooks).flatMap(([event, groups]) =>
    groups.flatMap((group: { matcher?: string; hooks: { args: string[] }[] }) =>
      group.hooks
        .filter((hook) => hook.args.includes("no-native-ask"))
        .map(() => [event, group.matcher]),
    ),
  )
  expect(runs).toEqual([["PreToolUse", "AskUserQuestion"]])
  expect(hooks.hooks).toHaveProperty("PreToolUse", [
    expect.objectContaining({ matcher: "AskUserQuestion" }),
  ])
})

const CODEX_TOOLS = [
  ["request_user_input", "ask the person in your reply."],
  ["request_user_input_async", "ask the person in your reply."],
  ["send_message_to_user_async", "give an update with `dispatch comment`."],
] as const

test.each(CODEX_TOOLS)(
  "Codex's %s is denied while Dispatch is on for the plugin's server, and left to Codex while it is off there or no server says what it received",
  async (tool_name, advice) => {
    const call = { session_id: "s-1", hook_event_name: "PreToolUse", tool_name, tool_input: {} }
    const codex = ["--host", "codex"]
    const [on, off, inClaudeCode, offForServer, noServer] = await Promise.all([
      runHook(withDispatch, call, codex, withDispatch),
      runHook({}, call, codex, {}),
      runHook(withDispatch, call),
      runHook(withDispatch, call, codex, {}),
      runHook(withDispatch, call, codex),
    ])

    expect(on.exitCode).toBe(0)
    const { hookSpecificOutput } = JSON.parse(on.stdout)
    expect(hookSpecificOutput).toMatchObject({
      hookEventName: "PreToolUse",
      permissionDecision: "deny",
    })
    const reason: string = hookSpecificOutput.permissionDecisionReason
    expect(reason).toStartWith(`${tool_name} is off because Dispatch is on in this directory`)
    expect(reason).toContain("ask the person with `dispatch ask` instead")
    expect(reason).toContain(advice)
    expect(off).toMatchObject({ exitCode: 0, stdout: "" })
    expect(inClaudeCode).toMatchObject({ exitCode: 0, stdout: "" })
    expect(offForServer).toMatchObject({ exitCode: 0, stdout: "" })
    expect(noServer).toMatchObject({ exitCode: 0, stdout: "" })
  },
)

test("Codex's question tool is denied where broker token files beside DISPATCH_URL sign Dispatch in, and left to Codex once a file is gone", async () => {
  const files = makeDirectory()
  const env = {
    DISPATCH_URL: refusingOrigin(),
    DISPATCH_BROKER_TOKEN_FILE: join(files, "token"),
    DISPATCH_BROKER_DPOP_KEY_FILE: join(files, "dpop-key"),
  }
  const ask = () =>
    runHook(env, { ...askCall, tool_name: "request_user_input_async" }, ["--host", "codex"], env)
  await writeFile(env.DISPATCH_BROKER_TOKEN_FILE, "token")
  await writeFile(
    env.DISPATCH_BROKER_DPOP_KEY_FILE,
    generateKeyPairSync("ec", { namedCurve: "P-256" })
      .privateKey.export({ format: "pem", type: "pkcs8" })
      .toString(),
  )
  const signedIn = await ask()
  expect(signedIn.exitCode).toBe(0)
  expect(JSON.parse(signedIn.stdout).hookSpecificOutput.permissionDecision).toBe("deny")

  await rm(env.DISPATCH_BROKER_TOKEN_FILE)
  expect(await ask()).toMatchObject({ exitCode: 0, stdout: "" })
})

test("Codex runs the hook before its own question tools alone", () => {
  const [entry, ...others] = codexHooks.hooks.PreToolUse
  expect(others).toEqual([])
  const matcher = new RegExp(entry?.matcher ?? "")
  for (const [name] of CODEX_TOOLS) expect(matcher.test(name)).toBe(true)
  for (const name of ["Bash", "apply_patch", "mcp__envoy__dispatch", "request_user_input_later"])
    expect(matcher.test(name)).toBe(false)
})
