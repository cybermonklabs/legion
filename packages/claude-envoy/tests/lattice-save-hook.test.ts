import { afterAll, afterEach, beforeAll, expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { buildPlugin } from "./plugin-build"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

// Each case runs the hooks/hooks.json of the Lattice save hook's plugin in a built plugin,
// legion/lattice, as Claude Code runs it after a tool call: every command hook of the event whose
// matcher takes the tool, with ${CLAUDE_PLUGIN_ROOT} replaced by that plugin's directory, the hook
// input that Claude Code's hooks reference documents on standard input, the session's directory as
// the working directory, and the hook's own timeout. The daemon adds this plugin for a Claude Code
// role of a Lattice pod alone, both to the role's launch (--plugin-dir) and to the agent program's
// Claude Code adapter (the `plugins` option); the plugin root's shared hooks/hooks.json has no
// save hook, so a pod with no Lattice workspace starts none.

const packageRoot = resolve(import.meta.dir, "..")
const prefix = "claude-envoy-lattice-save"
const makeDirectory = temporaryDirectories(prefix, {
  root: socketRoot("lattice-save-hook.test.ts's save socket", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "save.sock")),
  ),
})

let pluginRoot = packageRoot
let builtIn: string | undefined

beforeAll(async () => {
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) return
  builtIn = await mkdtemp(join(tmpdir(), `${prefix}-plugin-`))
  pluginRoot = join(builtIn, "plugin")
  buildPlugin(pluginRoot)
}, 150_000)

afterAll(async () => {
  if (builtIn !== undefined) await rm(builtIn, { recursive: true, force: true })
}, 60_000)

const servers: ReturnType<typeof Bun.serve>[] = []
afterEach(async () => {
  for (const server of servers.splice(0)) await server.stop(true)
})

type ToolEvent = "PostToolUse" | "PostToolUseFailure"

interface HookEntry {
  readonly type: string
  readonly command?: string
  readonly args?: readonly string[]
  readonly timeout?: number
}

interface HookGroup {
  readonly matcher?: string
  readonly hooks: readonly HookEntry[]
}

interface HookRun {
  readonly argv: readonly string[]
  readonly exitCode: number | null
  readonly signal: string | null
  readonly stdout: string
  readonly stderr: string
  readonly ms: number
}

const LATTICE = "https://lattice.example.test:8443"
const LATTICE_WORKSPACE = "/legion/workspaces/acme/widgets/demo-1"
const UNSPECIFIED = "Not covered: workspace changes since the last confirmed save, /legion/scratch."
const WORKING_COPY = "/legion/workspaces/acme/widgets/demo-1"
const RECEIPT = {
  workingCopy: WORKING_COPY,
  state: "stored",
  reason: "saved for the tool",
  notCovered: ["/legion/scratch", "build/out"],
}
const RECEIPT_LINE = `Lattice save of ${WORKING_COPY}: stored (saved for the tool). Not covered: /legion/scratch, build/out.`
const WRITING_TOOLS = ["Write", "Edit", "MultiEdit", "NotebookEdit", "Bash", "mcp__legion__legion"]
const READ_ONLY_TOOLS = ["Read", "Glob", "Grep", "LS"]
const PLUGIN_ROOT = `\${CLAUDE_PLUGIN_ROOT}`

// Claude Code's matcher: none, "" or "*" takes every tool, a word list takes the tools it names,
// and anything else is a regular expression.
function takes(matcher: string | undefined, tool: string): boolean {
  if (matcher === undefined || matcher === "" || matcher === "*") return true
  if (/^[A-Za-z0-9_|]+$/.test(matcher)) return matcher.split("|").includes(tool)
  return new RegExp(matcher).test(tool)
}

// The Lattice save hook's plugin in the built plugin: the directory the daemon adds for a Lattice
// pod (claudelaunch.LatticePluginDir), and Claude Code's CLAUDE_PLUGIN_ROOT for its hooks.
const latticeRoot = (): string => join(pluginRoot, "legion", "lattice")

function substituted(word: string): string {
  const replaced = word.replaceAll(PLUGIN_ROOT, latticeRoot())
  if (replaced.includes("${")) throw new Error(`this test substitutes no other variable: ${word}`)
  return replaced
}

async function hookFile(
  path: string,
): Promise<Readonly<Record<string, readonly HookGroup[] | undefined>>> {
  const file = JSON.parse(await readFile(path, "utf8")) as {
    readonly hooks: Readonly<Record<string, readonly HookGroup[] | undefined>>
  }
  return file.hooks
}

async function hookCommands(
  event: ToolEvent,
  tool: string,
): Promise<{ readonly argv: readonly string[]; readonly timeoutMs: number }[]> {
  const hooks = await hookFile(join(latticeRoot(), "hooks", "hooks.json"))
  return (hooks[event] ?? [])
    .filter((group) => takes(group.matcher, tool))
    .flatMap((group) => group.hooks.filter((hook) => hook.type === "command"))
    .map((hook) => ({
      argv:
        hook.args === undefined
          ? ["/bin/sh", "-c", substituted(hook.command ?? "")]
          : [hook.command ?? "", ...hook.args.map(substituted)],
      timeoutMs: (hook.timeout ?? 600) * 1_000,
    }))
}

async function runHooks(
  event: ToolEvent,
  tool: string,
  input: string,
  env: Record<string, string>,
  cwd: string,
): Promise<HookRun[]> {
  const path = runningBunFirst()
  const runs: HookRun[] = []
  for (const { argv, timeoutMs } of await hookCommands(event, tool)) {
    const [command = "", ...rest] = argv
    const started = performance.now()
    const child = Bun.spawn([Bun.which(command, { PATH: path }) ?? command, ...rest], {
      cwd,
      env: {
        PATH: path,
        HOME: cwd,
        CLAUDE_PLUGIN_ROOT: latticeRoot(),
        CLAUDE_PROJECT_DIR: cwd,
        ...NO_TRANSPILER_CACHE,
        ...env,
      },
      stdin: new TextEncoder().encode(input),
      stdout: "pipe",
      stderr: "pipe",
      timeout: timeoutMs,
      killSignal: "SIGKILL",
    })
    const [, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ])
    runs.push({
      argv,
      exitCode: child.exitCode,
      signal: child.signalCode,
      stdout,
      stderr,
      ms: performance.now() - started,
    })
  }
  return runs
}

// The context the hooks hand the model, or undefined where none prints any.
function savedContext(runs: readonly HookRun[], event: ToolEvent): string | undefined {
  const contexts = runs
    .filter((run) => run.stdout.trim() !== "")
    .map((run) => {
      const output = JSON.parse(run.stdout) as {
        readonly hookSpecificOutput?: {
          readonly hookEventName?: string
          readonly additionalContext?: string
        }
      }
      expect(output.hookSpecificOutput?.hookEventName).toBe(event)
      return output.hookSpecificOutput?.additionalContext
    })
  return contexts.length === 0 ? undefined : contexts.join("\n")
}

// The hooks ran, each exited 0 and none printed anything. A plugin with no hook for the event
// fails this: an empty set of runs proves nothing.
function quiet(runs: readonly HookRun[]): void {
  expect(runs.length).toBeGreaterThan(0)
  expect(runs.map(({ exitCode, signal, stdout }) => ({ exitCode, signal, stdout }))).toEqual(
    runs.map(() => ({ exitCode: 0, signal: null, stdout: "" })),
  )
}

function answeredAlone(runs: readonly HookRun[]): void {
  expect(runs.map(({ exitCode, signal }) => ({ exitCode, signal }))).toEqual(
    runs.map(() => ({ exitCode: 0, signal: null })),
  )
}

// What Claude Code's hooks reference documents for each tool's call and result.
const CALLS: Readonly<
  Record<string, (cwd: string) => { readonly input: unknown; readonly response: unknown }>
> = {
  Write: (cwd) => ({
    input: { file_path: join(cwd, "notes.txt"), content: "saved words\n" },
    response: { filePath: join(cwd, "notes.txt"), success: true },
  }),
  Edit: (cwd) => ({
    input: {
      file_path: join(cwd, "notes.txt"),
      old_string: "saved",
      new_string: "kept",
      replace_all: false,
    },
    response: {
      filePath: join(cwd, "notes.txt"),
      oldString: "saved",
      newString: "kept",
      originalFile: "saved words\n",
      structuredPatch: [],
      userModified: false,
      replaceAll: false,
    },
  }),
  MultiEdit: (cwd) => ({
    input: {
      file_path: join(cwd, "notes.txt"),
      edits: [{ old_string: "saved", new_string: "kept" }],
    },
    response: {
      filePath: join(cwd, "notes.txt"),
      edits: [{ old_string: "saved", new_string: "kept" }],
      originalFileContents: "saved words\n",
      structuredPatch: [],
    },
  }),
  NotebookEdit: (cwd) => ({
    input: {
      notebook_path: join(cwd, "notes.ipynb"),
      cell_id: "cell-1",
      new_source: "print('kept')",
      edit_mode: "replace",
    },
    response: {
      new_source: "print('kept')",
      cell_id: "cell-1",
      cell_type: "code",
      language: "python",
      edit_mode: "replace",
    },
  }),
  Bash: () => ({
    input: { command: "printf 'saved words\\n' > notes.txt", description: "Write notes.txt" },
    response: { stdout: "", stderr: "", interrupted: false, isImage: false },
  }),
  mcp__legion__legion: () => ({
    input: { action: "status" },
    response: [{ type: "text", text: "the task is open" }],
  }),
  Read: (cwd) => ({
    input: { file_path: join(cwd, "notes.txt") },
    response: {
      type: "text",
      file: {
        filePath: join(cwd, "notes.txt"),
        content: "saved words\n",
        numLines: 1,
        startLine: 1,
        totalLines: 1,
      },
    },
  }),
  Glob: (cwd) => ({
    input: { pattern: "**/*.txt", path: cwd },
    response: { filenames: [join(cwd, "notes.txt")], durationMs: 3, numFiles: 1, truncated: false },
  }),
  Grep: (cwd) => ({
    input: { pattern: "saved", path: cwd, output_mode: "files_with_matches" },
    response: { mode: "files_with_matches", filenames: ["notes.txt"], numFiles: 1 },
  }),
  LS: (cwd) => ({ input: { path: cwd }, response: `- ${cwd}/\n  - notes.txt\n` }),
}

function hookInput(event: ToolEvent, tool: string, cwd: string): string {
  const call = CALLS[tool]
  if (call === undefined) throw new Error(`no documented call for ${tool}`)
  const { input, response } = call(cwd)
  return JSON.stringify({
    session_id: "5c1f2e7a-0b3d-4c8e-9f61-2a7d4b9e0c13",
    transcript_path: join(cwd, "..", "5c1f2e7a-0b3d-4c8e-9f61-2a7d4b9e0c13.jsonl"),
    cwd,
    permission_mode: "bypassPermissions",
    hook_event_name: event,
    tool_name: tool,
    tool_input: input,
    ...(event === "PostToolUse"
      ? { tool_response: response }
      : { error: "Exit code 1\nwrote notes.txt, then failed", is_interrupt: false }),
    tool_use_id: "toolu_01LatticeSaveHookCall",
  })
}

interface SaveRequest {
  readonly method: string
  readonly path: string
  readonly body: unknown
}

function launcher(
  dir: string,
  answer: () => Response | Promise<Response>,
): { readonly socket: string; readonly requests: SaveRequest[] } {
  const socket = join(dir, "save.sock")
  const requests: SaveRequest[] = []
  servers.push(
    Bun.serve({
      unix: socket,
      async fetch(request) {
        const text = await request.text()
        let body: unknown = text
        try {
          body = JSON.parse(text)
        } catch {}
        requests.push({ method: request.method, path: new URL(request.url).pathname, body })
        return answer()
      },
    }),
  )
  return { socket, requests }
}

async function place(): Promise<{ readonly dir: string; readonly work: string }> {
  const dir = makeDirectory()
  const work = join(dir, "work")
  await mkdir(work)
  return { dir, work }
}

async function saveAfter(
  event: ToolEvent,
  tool: string,
  answer: () => Response | Promise<Response>,
): Promise<{
  readonly runs: HookRun[]
  readonly requests: SaveRequest[]
  readonly work: string
}> {
  const { dir, work } = await place()
  const save = launcher(dir, answer)
  const runs = await runHooks(
    event,
    tool,
    hookInput(event, tool, work),
    {
      LEGION_LATTICE_SERVER: LATTICE,
      LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
      LEGION_LATTICE_SAVE_SOCKET: save.socket,
    },
    work,
  )
  return { runs, requests: save.requests, work }
}

test("the plugin root's shared hooks start no save hook, and the Lattice plugin starts it after each tool call and each failed one", async () => {
  const saves = (hooks: Readonly<Record<string, readonly HookGroup[] | undefined>>) =>
    Object.entries(hooks).flatMap(([event, groups]) =>
      (groups ?? []).flatMap((group) =>
        group.hooks
          .filter((hook) => (hook.args ?? []).some((word) => word.includes("lattice-save-hook")))
          .map((hook) => ({
            event,
            matcher: group.matcher,
            args: hook.args,
            timeout: hook.timeout,
          })),
      ),
    )
  expect(saves(await hookFile(join(pluginRoot, "hooks", "hooks.json")))).toEqual([])
  const bundle = `${PLUGIN_ROOT}/../../dist/lattice-save-hook.js`
  expect(existsSync(join(latticeRoot(), ".claude-plugin", "plugin.json"))).toBe(true)
  expect(saves(await hookFile(join(latticeRoot(), "hooks", "hooks.json")))).toEqual(
    (["PostToolUse", "PostToolUseFailure"] as const).map((event) => ({
      event,
      matcher: undefined,
      args: ["--no-env-file", "--config=/dev/null", bundle],
      timeout: 10,
    })),
  )
  expect(existsSync(substituted(bundle))).toBe(true)
}, 30_000)

test.each(WRITING_TOOLS)(
  "in a Lattice pod, %s on PostToolUse asks the launcher to save and hands the model the receipt",
  async (tool) => {
    const { runs, requests, work } = await saveAfter("PostToolUse", tool, () =>
      Response.json(RECEIPT),
    )

    expect(savedContext(runs, "PostToolUse")).toBe(RECEIPT_LINE)
    expect(requests).toEqual([
      { method: "POST", path: "/save", body: expect.objectContaining({ cwd: work }) },
    ])
    answeredAlone(runs)
  },
  30_000,
)

test("in a Lattice pod, a Bash call that failed (PostToolUseFailure) asks the launcher to save, since it can have written", async () => {
  const { runs, requests, work } = await saveAfter("PostToolUseFailure", "Bash", () =>
    Response.json(RECEIPT),
  )

  expect(savedContext(runs, "PostToolUseFailure")).toBe(RECEIPT_LINE)
  expect(requests).toEqual([{ method: "POST", path: "/save", body: { cwd: work } }])
  answeredAlone(runs)
}, 30_000)

// A receipt names the working copy it reports. A tool that writes another checkout by path asks
// for that path, and its line names the working copy the launcher reports, not the session's.
test("in a Lattice pod, an Edit of another checkout by path asks for that path and hands the model that checkout's receipt", async () => {
  const { dir, work } = await place()
  const other = join(dir, "demo-1.a")
  const written = join(other, "notes.txt")
  const save = launcher(dir, () =>
    Response.json({
      workingCopy: other,
      state: "local",
      reason: "save command failed",
      notCovered: [],
    }),
  )
  const input = JSON.stringify({
    session_id: "5c1f2e7a-0b3d-4c8e-9f61-2a7d4b9e0c13",
    cwd: work,
    hook_event_name: "PostToolUse",
    tool_name: "Edit",
    tool_input: { file_path: written, old_string: "old", new_string: "new", replace_all: false },
    tool_response: { filePath: written },
    tool_use_id: "toolu_01LatticeSaveHookCall",
  })
  const runs = await runHooks(
    "PostToolUse",
    "Edit",
    input,
    {
      LEGION_LATTICE_SERVER: LATTICE,
      LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
      LEGION_LATTICE_SAVE_SOCKET: save.socket,
    },
    work,
  )

  expect(savedContext(runs, "PostToolUse")).toBe(
    `Lattice save of ${other}: local (save command failed).`,
  )
  expect(save.requests).toEqual([
    { method: "POST", path: "/save", body: { cwd: work, path: written } },
  ])
  answeredAlone(runs)
}, 30_000)

test.each(
  READ_ONLY_TOOLS.flatMap((tool) =>
    (["PostToolUse", "PostToolUseFailure"] as const).map((event): [string, ToolEvent] => [
      tool,
      event,
    ]),
  ),
)(
  "in a Lattice pod, %s on %s sends no save request and prints nothing",
  async (tool, event) => {
    const { runs, requests } = await saveAfter(event, tool, () => Response.json(RECEIPT))

    quiet(runs)
    expect(requests).toEqual([])
  },
  30_000,
)

test("outside a Lattice pod the hook sends no request and prints nothing, even with a save socket", async () => {
  const { dir, work } = await place()
  const save = launcher(dir, () => Response.json(RECEIPT))
  for (const event of ["PostToolUse", "PostToolUseFailure"] as const) {
    const runs = await runHooks(
      event,
      "Write",
      hookInput(event, "Write", work),
      { LEGION_LATTICE_SAVE_SOCKET: save.socket },
      work,
    )

    quiet(runs)
  }
  expect(save.requests).toEqual([])
}, 30_000)

test("with neither Lattice variable set the hook prints nothing and exits 0", async () => {
  const { work } = await place()
  const runs = await runHooks(
    "PostToolUse",
    "Bash",
    hookInput("PostToolUse", "Bash", work),
    {},
    work,
  )

  quiet(runs)
}, 30_000)

test("an operator's LEGION_LATTICE_SERVER without the launcher's LEGION_LATTICE_WORKSPACE asks nothing and says nothing", async () => {
  const { dir, work } = await place()
  const save = launcher(dir, () => Response.json(RECEIPT))
  const runs = await runHooks(
    "PostToolUse",
    "Write",
    hookInput("PostToolUse", "Write", work),
    {
      LEGION_LATTICE_SERVER: "https://lattice.operator.example",
      LEGION_LATTICE_SAVE_SOCKET: save.socket,
    },
    work,
  )

  quiet(runs)
  expect(save.requests).toEqual([])
}, 30_000)

test("in a Lattice pod with no save socket variable the hook says the save is local", async () => {
  const { work } = await place()
  const runs = await runHooks(
    "PostToolUse",
    "Write",
    hookInput("PostToolUse", "Write", work),
    { LEGION_LATTICE_SERVER: LATTICE, LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE },
    work,
  )

  expect(savedContext(runs, "PostToolUse")).toBe(
    `Lattice save of ${work}: local (launcher save socket unavailable). ${UNSPECIFIED}`,
  )
  answeredAlone(runs)
}, 30_000)

test.each([
  ["nothing", async (_path: string) => {}],
  ["a regular file", async (path: string) => writeFile(path, "not a socket\n")],
])(
  "in a Lattice pod with %s at the socket path the hook says the save is local and exits 0",
  async (_what, make) => {
    const { dir, work } = await place()
    const socket = join(dir, "save.sock")
    await make(socket)
    const runs = await runHooks(
      "PostToolUse",
      "Edit",
      hookInput("PostToolUse", "Edit", work),
      {
        LEGION_LATTICE_SERVER: LATTICE,
        LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
        LEGION_LATTICE_SAVE_SOCKET: socket,
      },
      work,
    )

    expect(savedContext(runs, "PostToolUse")).toBe(
      `Lattice save of ${work}: local (launcher save request failed). ${UNSPECIFIED}`,
    )
    answeredAlone(runs)
  },
  30_000,
)

test("a launcher that never answers gives the local line when the 2 s wait expires, within about 3 s", async () => {
  const { runs, requests, work } = await saveAfter(
    "PostToolUse",
    "Write",
    () => new Promise<Response>(() => {}),
  )

  expect(savedContext(runs, "PostToolUse")).toBe(
    `Lattice save of ${work}: local (2 s wait expired). ${UNSPECIFIED}`,
  )
  expect(requests).toHaveLength(1)
  answeredAlone(runs)
  for (const run of runs.filter((each) => each.stdout !== "")) {
    expect(run.ms).toBeGreaterThanOrEqual(1_900)
    expect(run.ms).toBeLessThan(3_500)
  }
}, 30_000)

test("a launcher that refuses the request gives the local line", async () => {
  const { runs, work } = await saveAfter(
    "PostToolUse",
    "Bash",
    () =>
      new Response("working directory is outside this issue's Lattice working copies\n", {
        status: 400,
      }),
  )

  expect(savedContext(runs, "PostToolUse")).toBe(
    `Lattice save of ${work}: local (launcher refused the save request). ${UNSPECIFIED}`,
  )
  answeredAlone(runs)
}, 30_000)

test.each([
  ["a state it does not know", { workingCopy: WORKING_COPY, state: "saved", notCovered: [] }],
  ["no notCovered list", { workingCopy: WORKING_COPY, state: "stored" }],
  [
    "a notCovered entry that is not a string",
    { workingCopy: WORKING_COPY, state: "stored", notCovered: [7] },
  ],
  ["no working copy", { state: "recorded", notCovered: [] }],
  ["an empty working copy", { workingCopy: "", state: "recorded", notCovered: [] }],
  ["null", null],
])(
  "a launcher answer with %s gives the invalid-result local line",
  async (_what, answer) => {
    const { runs, work } = await saveAfter("PostToolUse", "Write", () => Response.json(answer))

    expect(savedContext(runs, "PostToolUse")).toBe(
      `Lattice save of ${work}: local (launcher returned an invalid save result). ${UNSPECIFIED}`,
    )
    answeredAlone(runs)
  },
  30_000,
)

test("a launcher answer that is not JSON gives the failed-request local line, as in Oh My Pi", async () => {
  const { runs, work } = await saveAfter("PostToolUse", "Write", () => new Response("saved\n"))

  expect(savedContext(runs, "PostToolUse")).toBe(
    `Lattice save of ${work}: local (launcher save request failed). ${UNSPECIFIED}`,
  )
  answeredAlone(runs)
}, 30_000)

test.each([
  [
    { workingCopy: WORKING_COPY, state: "recorded", notCovered: [] },
    `Lattice save of ${WORKING_COPY}: recorded.`,
  ],
  [
    { workingCopy: WORKING_COPY, state: "local", reason: 7, notCovered: ["notes.txt"] },
    `Lattice save of ${WORKING_COPY}: local. Not covered: notes.txt.`,
  ],
])(
  "the receipt leaves out a reason that is not a string and an empty Not covered list: %j",
  async (answer, line) => {
    const { runs } = await saveAfter("PostToolUse", "Write", () => Response.json(answer))

    expect(savedContext(runs, "PostToolUse")).toBe(line)
    answeredAlone(runs)
  },
  30_000,
)

test("a hook input that does not parse still asks for a save, from the directory the hook runs in", async () => {
  const { dir, work } = await place()
  const save = launcher(dir, () => Response.json(RECEIPT))
  const runs = await runHooks(
    "PostToolUse",
    "Write",
    "not json",
    {
      LEGION_LATTICE_SERVER: LATTICE,
      LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
      LEGION_LATTICE_SAVE_SOCKET: save.socket,
    },
    work,
  )

  expect(savedContext(runs, "PostToolUse")).toBe(RECEIPT_LINE)
  expect(save.requests).toEqual([
    { method: "POST", path: "/save", body: { cwd: await realpath(work) } },
  ])
  answeredAlone(runs)
}, 30_000)

test("the hook loads neither the workspace's .env nor its bunfig.toml, which bun loads by default", async () => {
  const { work } = await place()
  const preloaded = join(work, "preloaded")
  await writeFile(
    join(work, ".env"),
    `LEGION_LATTICE_SERVER=${LATTICE}\nLEGION_LATTICE_WORKSPACE=${LATTICE_WORKSPACE}\n`,
  )
  await writeFile(join(work, "bunfig.toml"), 'preload = ["./preload.js"]\n')
  await writeFile(
    join(work, "preload.js"),
    `import { writeFileSync } from "node:fs"\nwriteFileSync(${JSON.stringify(preloaded)}, "")\n`,
  )
  const input = hookInput("PostToolUse", "Write", work)
  const runs = await runHooks("PostToolUse", "Write", input, {}, work)

  quiet(runs)
  expect(existsSync(preloaded)).toBe(false)

  // The control: the same bundle run by a plain `bun <bundle>` does load both.
  const bundles = runs.flatMap((run) => run.argv.filter((word) => word.endsWith(".js")))
  expect(bundles.length).toBeGreaterThan(0)
  const plain = Bun.spawnSync([process.execPath, ...bundles.slice(0, 1)], {
    cwd: work,
    env: { PATH: runningBunFirst(), HOME: work, ...NO_TRANSPILER_CACHE },
    stdin: new TextEncoder().encode(input),
  })
  expect(plain.stdout.toString()).toContain("launcher save socket unavailable")
  expect(existsSync(preloaded)).toBe(true)
}, 30_000)
