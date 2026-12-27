import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { buildBundles } from "../scripts/build"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const channelEntry = join(packageRoot, "bin", "envoy-channel.ts")
const dispatchEntry = resolve(packageRoot, "..", "envoy-client", "bin", "dispatch.ts")
const THREAD = "delivery-rank-clients-thread"
const SESSION = "delivery-rank-clients-session"
const CONNECT_MS = 120_000
const CALL_MS = 150_000
const COMMAND_MS = 120_000

interface Send {
  readonly client: "codex" | "cli"
  readonly form: string
  readonly args: readonly string[]
  readonly exit: number | null
  readonly is_error: boolean
  readonly output: string
  readonly stderr?: string
  readonly failure?: string
}

const [project, ...keys] = process.argv.slice(2)
const url = process.env["DISPATCH_URL"] ?? ""
const token = process.env["DISPATCH_TOKEN"] ?? ""
if (project === undefined || keys[0] === undefined || url === "" || token === "") {
  process.stderr.write(
    "usage: DISPATCH_URL=<base> DISPATCH_TOKEN=<token> bun tests/delivery-rank-clients.ts <project> <key>...\n",
  )
  process.exit(2)
}

const FORMS: readonly { readonly form: string; readonly args: readonly string[] }[] = [
  { form: "next-issue", args: ["next-issue", "--project", project] },
  {
    form: "delivery-rank-project",
    args: [
      "delivery-rank",
      "--project",
      project,
      "--body-json",
      JSON.stringify({ returned: [], starting: keys }),
    ],
  },
  {
    form: "delivery-rank-keys",
    args: ["delivery-rank", "--body-json", JSON.stringify({ issues: keys })],
  },
]

const PATH = process.env["PATH"] ?? ""

function toolText(raw: unknown): { readonly isError: boolean; readonly text: string } {
  const isError =
    typeof raw === "object" && raw !== null && "isError" in raw && raw.isError === true
  const items =
    typeof raw === "object" && raw !== null && "content" in raw && Array.isArray(raw.content)
      ? raw.content
      : []
  let text = ""
  for (const item of items) {
    if (typeof item === "object" && item !== null && "text" in item) {
      if (typeof item.text === "string") text += item.text
    }
  }
  return { isError, text }
}

function codexSend(form: string, args: readonly string[], raw: unknown): Send {
  const { isError, text } = toolText(raw)
  const ended = /(?:^|\n)\[exit (-?\d+)\]$/.exec(text)
  return {
    args,
    client: "codex",
    exit: ended?.[1] === undefined ? null : Number(ended[1]),
    form,
    is_error: isError,
    output: ended === null ? text : text.slice(0, ended.index),
  }
}

function failedCodexSend(form: string, args: readonly string[], why: string): Send {
  return { args, client: "codex", exit: null, failure: why, form, is_error: false, output: "" }
}

async function codexSends(root: string): Promise<Send[]> {
  const pluginRoot = join(root, "codex-plugin")
  const home = join(root, "codex-person")
  await mkdir(join(home, ".config", "legion"), { recursive: true })
  await buildBundles(join(pluginRoot, "dist"))
  await writeFile(
    join(home, ".config", "legion", "envoy.json"),
    JSON.stringify({ dispatch: { enabled: true }, envoy: { enabled: false } }),
  )
  const transport = new StdioClientTransport({
    args: [channelEntry, "--host", "codex"],
    command: process.execPath,
    cwd: pluginRoot,
    env: {
      CODEX_HOME: join(root, "codex-home"),
      DISPATCH_STATE_DIR: join(root, "codex-state"),
      DISPATCH_TOKEN: token,
      DISPATCH_URL: url,
      HOME: home,
      PATH,
      PLUGIN_DATA: join(root, "codex-plugin-data"),
      TMPDIR: root,
      XDG_CACHE_HOME: join(home, ".cache"),
      XDG_CONFIG_HOME: join(home, ".config"),
      XDG_STATE_HOME: join(home, ".local", "state"),
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  const client = new Client({ name: "delivery-rank-clients", version: "0.0.1" })
  try {
    try {
      await client.connect(transport, { timeout: CONNECT_MS })
    } catch (error) {
      const why = `the Codex server did not answer initialize: ${String(error)}; its stderr: ${stderr}`
      return FORMS.map(({ form, args }) => failedCodexSend(form, args, why))
    }
    const sends: Send[] = []
    for (const { form, args } of FORMS) {
      try {
        const raw = await client.callTool(
          { _meta: { threadId: THREAD }, arguments: { args: [...args] }, name: "dispatch" },
          undefined,
          { timeout: CALL_MS },
        )
        sends.push(codexSend(form, args, raw))
      } catch (error) {
        const why = `${String(error)}; the server's stderr: ${stderr}`
        sends.push(failedCodexSend(form, args, why))
      }
    }
    return sends
  } finally {
    await client.close().catch(() => undefined)
  }
}

async function sessionSend(
  root: string,
  home: string,
  form: string,
  args: readonly string[],
): Promise<Send> {
  const child = Bun.spawn([process.execPath, dispatchEntry, ...args], {
    cwd: home,
    env: {
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
      DISPATCH_STATE_DIR: home,
      DISPATCH_TOKEN: token,
      DISPATCH_URL: url,
      HOME: home,
      PATH,
      TMPDIR: root,
      XDG_CACHE_HOME: join(home, "cache"),
      XDG_CONFIG_HOME: join(home, "config"),
      XDG_STATE_HOME: join(home, "state"),
      ...NO_TRANSPILER_CACHE,
    },
    killSignal: "SIGKILL",
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
    timeout: COMMAND_MS,
  })
  const [exit, output, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  const send: Send = { args, client: "cli", exit, form, is_error: false, output, stderr }
  return child.signalCode === "SIGKILL"
    ? { ...send, failure: `killed after ${COMMAND_MS} ms` }
    : send
}

async function cliSends(root: string): Promise<Send[]> {
  const home = join(root, "cli-session")
  await mkdir(home, { recursive: true })
  const sends: Send[] = []
  for (const { form, args } of FORMS) sends.push(await sessionSend(root, home, form, args))
  return sends
}

const root = resolve(await mkdtemp(join(tmpdir(), "delivery-rank-clients-")))
try {
  const [codex, session] = await Promise.all([codexSends(root), cliSends(root)])
  await Bun.write(Bun.stdout, `${JSON.stringify({ sends: [...codex, ...session] })}\n`)
} finally {
  await rm(root, { force: true, recursive: true })
}
process.exit(0)
