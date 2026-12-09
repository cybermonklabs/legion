/**
 * The driver of the delivery-rank proof's `c-clients` step
 * (packages/daemon/internal/daemon/delivery_rank_clients_live_test.go), which runs it once:
 *
 *   DISPATCH_URL=<base> DISPATCH_TOKEN=<token> bun tests/delivery-rank-clients.ts <project> <key>...
 *
 * It sends three reads to that Dispatch through each of two clients: `dispatch next-issue
 * --project <project>`, the project form of `dispatch delivery-rank` with the keys as new starts,
 * and its keys-only form with the keys. The clients:
 *
 * - the Codex plugin's `dispatch` tool: the real server (`bin/envoy-channel.ts --host codex`) over
 *   stdio, with this process as its `codex` process, in a plugin root of this run's own whose
 *   `dist/` `buildBundles` builds from this checkout, so the tool runs the real bundled
 *   `dist/dispatch.js`. Each call names its thread in `_meta.threadId`, as Codex names it.
 * - a session whose AskGate runs in block mode: this process keeps the session's live record
 *   (`writeAskgateRecord`), so it runs `bun packages/envoy-client/bin/dispatch.ts` as that session
 *   itself, while it is the record's live owner. It also sends one gated write there, a comment,
 *   which a block-mode gate refuses when no marker was minted for it: that refusal shows that the
 *   record is live.
 *
 * It prints one JSON report on stdout: for each send, its client, form, words, exit code and what
 * it printed; and the gated write's. It judges nothing: the step does. Every variable of each
 * process it starts names a directory of this run's own, except PATH and Dispatch's.
 */
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { selfOwner, writeAskgateRecord } from "@legion/envoy-client/askgate-marker"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { buildBundles } from "../scripts/build"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const channelEntry = join(packageRoot, "bin", "envoy-channel.ts")
const dispatchEntry = resolve(packageRoot, "..", "envoy-client", "bin", "dispatch.ts")
const THREAD = "delivery-rank-clients-thread"
const SESSION = "delivery-rank-clients-session"
/** The bound of the server's answer to `initialize`. */
const CONNECT_MS = 120_000
/** The bound of one tool call: past the tool's own 120 s bound on the command it runs. */
const CALL_MS = 150_000
/** The bound of one command the AskGate session runs. */
const COMMAND_MS = 120_000

/** One send: what it printed is the tool's text before its `[exit N]` line for the Codex tool,
 *  and the command's standard output for the AskGate session. */
interface Send {
  readonly client: "codex" | "askgate"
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
const firstKey = keys[0]

/** The three reads, each the words after `dispatch`. */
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

/** The text of a tool result and whether it is an error, read as Codex reads one. */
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

/** A Codex tool call's send: the tool ends its text with the command's `[exit N]` line. */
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

function failedSend(
  client: Send["client"],
  form: string,
  args: readonly string[],
  why: string,
): Send {
  return { args, client, exit: null, failure: why, form, is_error: false, output: "" }
}

/** The three reads through the Codex plugin's `dispatch` tool. */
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
      return FORMS.map(({ form, args }) => failedSend("codex", form, args, why))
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
        sends.push(failedSend("codex", form, args, why))
      }
    }
    return sends
  } finally {
    await client.close().catch(() => undefined)
  }
}

/** `bun packages/envoy-client/bin/dispatch.ts args...` as the AskGate session, whose state
 *  directory is `home`. */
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
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  })
  const timer = setTimeout(() => child.kill("SIGKILL"), COMMAND_MS)
  try {
    const [exit, output, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ])
    const send: Send = { args, client: "askgate", exit, form, is_error: false, output, stderr }
    return child.signalCode === "SIGKILL"
      ? { ...send, failure: `killed after ${COMMAND_MS} ms` }
      : send
  } finally {
    clearTimeout(timer)
  }
}

/** The three reads and the gated write in a session whose AskGate runs in block mode, with this
 *  process the live owner of its record, as packages/envoy-client's
 *  `dispatch-delivery-rank.test.ts` makes one. */
async function askgateSends(root: string): Promise<{ sends: Send[]; probe: Send }> {
  const home = join(root, "askgate-session")
  await mkdir(home, { recursive: true })
  writeAskgateRecord(join(home, "sessions", SESSION), selfOwner(home), "block")
  const sends: Send[] = []
  for (const { form, args } of FORMS) sends.push(await sessionSend(root, home, form, args))
  const probe = await sessionSend(root, home, "comment", [
    "comment",
    "--issue",
    firstKey,
    "--body",
    "probe",
  ])
  return { probe, sends }
}

const root = await mkdtemp(join(tmpdir(), "delivery-rank-clients-"))
try {
  const codex = await codexSends(root)
  const session = await askgateSends(root)
  await Bun.write(
    Bun.stdout,
    `${JSON.stringify({ probe: session.probe, sends: [...codex, ...session.sends] })}\n`,
  )
} finally {
  await rm(root, { force: true, recursive: true })
}
process.exit(0)
