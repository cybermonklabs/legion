import { afterAll, afterEach, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { owedReminder } from "@legion/pi-shared/phase-stall"
import { type RoleSkillRow as Role, roleSkills, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { phaseStallFile } from "../src/legion-phase-hook"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { shellQuote } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"

/** One scripted reply's blocks: the shape `Block` has in `@legion/pi-shared/test/omp-harness`. */
type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> }

interface Request {
  readonly path: string
  readonly body: Record<string, unknown>
}

/**
 * The Anthropic Messages stream for one scripted reply, event for event as the shared harness's
 * `messageStream` builds it (`@legion/pi-shared/test/omp-harness`).
 *
 * It is restated here rather than imported: that harness is written for pi-shared's tsconfig,
 * which leaves `noPropertyAccessFromIndexSignature` off, and importing it into this package —
 * whose tsconfig turns it on — puts its sources in this package's program and fails
 * `bunx tsc --noEmit` on eight accesses in `test/omp-harness.ts` and `test/omp-natives.ts` that
 * this file does not own. Make those eight accesses bracketed and this copy goes away.
 */
function messageStream(blocks: readonly Block[], id: string): string {
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
    ],
  ]
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
      ])
      events.push([
        "content_block_delta",
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      ])
    } else {
      events.push([
        "content_block_start",
        {
          type: "content_block_start",
          index,
          content_block: {
            type: "tool_use",
            id: `toolu_${id}_${index}`,
            name: block.name,
            input: {},
          },
        },
      ])
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      ])
    }
    events.push(["content_block_stop", { type: "content_block_stop", index }])
  })
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: {
        stop_reason: blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn",
        stop_sequence: null,
      },
      usage: { output_tokens: 1 },
    },
  ])
  events.push(["message_stop", { type: "message_stop" }])
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("")
}

/**
 * Serves every request with `answer`, recording each first, as the shared harness's `serveStandin`
 * does and as this package's own stand-ins are stood up (`tests/legion-pane-mcp.test.ts`). The
 * same server is the Anthropic API, the Legion daemon and the Envoy listener: a worker's three
 * addresses, each a path of its own.
 */
function serveStandin(
  answer: (url: URL, body: Record<string, unknown>) => Response | Promise<Response>,
): {
  readonly requests: Request[]
  readonly base: string
} {
  const requests: Request[] = []
  const server = Bun.serve({
    port: 0,
    // An address of its own, out of reach of a client of another test that still dials this port
    // at 127.0.0.1 (`loopbackHost`); the worker's URLs are built from `base` below.
    hostname: loopbackHost(),
    async fetch(request) {
      const url = new URL(request.url)
      // A body that is no JSON object is refused by name, and is neither recorded nor handed to
      // `answer` (`readStandinBody`).
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      requests.push({ path: url.pathname, body })
      return answer(url, body)
    },
  })
  cleanup.push(async () => {
    await server.stop(true)
  })
  return { requests, base: server.url.origin }
}

// The phase reminder's Claude Code half on the real Claude Code binary (src/legion-phase-hook.ts,
// legion/roles/<role>/legion/hooks/hooks.json): only the real binary shows that Claude Code arms the
// generated plugin's `mcp_tool` hook entries at all under Legion's own invocation shape
// (`packages/daemon/internal/claudelaunch`), that such a hook reaches the pane's own MCP server
// under the bare name `--mcp-config` registers it as, that a `Stop` answered
// `{"decision":"block","reason":…}` turns into one more turn of the same session, and which of the
// model's calls `PostToolUse` fires for. Every other test of this path drives the endpoint
// directly and would pass just as well if Claude Code armed nothing. The last cases read what
// each role's own generated plugins give that role: the skills of its row under each plugin's own
// name, which a skill loads its siblings by, scripts a skill runs by their path that run, and no
// question tool.
//
// LEGION_TEST_CLAUDE names the binary: on a dev box, the one the worker image installs from this
// branch's `packages/daemon/docker/claude-code/package-lock.json`
// (`node_modules/@anthropic-ai/claude-code-linux-x64/claude`; the `node_modules/.bin/claude`
// symlink is a `.exe` shim that does not exec on Linux); in CI, the declared claude tool of
// bun_test_alone (bazel/tools/defs.bzl), the release .claude-code-pin names. A run without one
// skips the whole file, except on GitHub Actions, where only the targets that declare the tool
// set LEGION_TEST_CLAUDE: there a skip would hide the only run of the check, so the file fails
// instead (GITHUB_ACTIONS, not CI: agent harnesses on the devbox export CI=true).
//
// What runs is real: a fresh `scripts/build.ts --out` build of this tree, whose generated `legion/`
// plugin tree and built `dist/envoy-channel.js` (the pane's `legion` MCP server) are what main's
// rebuild ships from these sources, and the real
// binary. The stand-ins are the ones a pod has no business reaching — the Anthropic API
// (ANTHROPIC_BASE_URL), the Legion daemon, the Envoy listener and NATS.
//
// Two of the four facts are read out of Claude Code's own `--debug` log, which is the one flag
// this file adds to Legion's invocation shape (it changes nothing but the logging): which hooks
// Claude Code ran, what each answered, and that each reached `legion/legion_phase_hook`. Its line
// shapes are those of the release .claude-code-pin pins. The third source is the pane's own log, which is the MCP
// server's stderr: Claude Code keeps only what a server writes around its startup, so the MCP
// document runs the real server under `sh -c exec` with its stderr redirected to a file — the
// server stays Claude Code's own child, and nothing but the redirection differs.
const claude = process.env["LEGION_TEST_CLAUDE"]
const skipped = claude === undefined && process.env["GITHUB_ACTIONS"] !== "true"

/** The pane's session, the form `--session-id` takes (`claudelaunch.NewSessionID`). */
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

/** The claim the stand-in daemon registers: the implementer of the issue the stand-in answers
 * owes `WORK` once the assignment is sent (`POST /legion/v1/claims/owed`), so the assignment's
 * `Stop` earns its reminder, which names that work. */
const ISSUE = "LEGION-208"
const CLAIM_TOKEN = `legion-legion-${ISSUE.toLowerCase()}-implementer`
const WORK = `the implementing phase of ${ISSUE}`
const REMINDER = owedReminder(WORK)
/** The registration secret the stand-in daemon answers, and the boot token the pane starts with. */
const REGISTRATION_SECRET = fixtureSecret("reg")
const BOOT_TOKEN = fixtureSecret("boot")

/** The package root, whose `scripts/build.ts` builds the plugin a worker loads. */
const PACKAGE = resolve(import.meta.dir, "..")

/** The scratch directories of the plugin build and of the copy a worker loads, removed after the
 * last case. */
let pluginScratch: string | undefined
let pluginCopy: string | undefined
let pluginBuild: Promise<string> | undefined

/** The plugin a worker loads, built once by the first case that runs: a fresh `--out` build of
 * this tree, whose `legion/` is the generated plugin tree and whose `dist/` holds the built MCP
 * server. A pull request's tree carries main's last build of these, never its own, and a
 * hand-written copy of either would prove nothing. The build stays under the ordinary temporary
 * directory; only the copy Bun loads is placed under a clean module root. */
function builtPlugin(): Promise<string> {
  pluginBuild ??= (async () => {
    pluginScratch = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-plugin-"))
    const out = join(pluginScratch, "plugin")
    const script = join(PACKAGE, "scripts", "build.ts")
    const build = Bun.spawn([process.execPath, script, "--out", out], {
      cwd: tmpdir(),
      stdout: "ignore",
      stderr: "pipe",
    })
    const [exitCode, stderr] = await Promise.all([build.exited, new Response(build.stderr).text()])
    if (exitCode !== 0) throw new Error(`scripts/build.ts --out exited ${exitCode}: ${stderr}`)
    pluginCopy = await mkdtemp(
      join(bunModuleRoot({ outsideRepository: true }), "claude-envoy-phase-hook-plugin-"),
    )
    const plugin = join(pluginCopy, "plugin")
    await cp(out, plugin, { recursive: true })
    return plugin
  })()
  return pluginBuild
}

afterAll(async () => {
  for (const directory of [pluginScratch, pluginCopy]) {
    if (directory !== undefined) await rm(directory, { recursive: true, force: true })
  }
})

/** The reminders stay far away: nothing in these cases waits for a timer, and the architect is
 * never told. The `Stop` continuation is immediate, so only the delays a case must not reach are
 * set here, each far longer than a case's run. */
const QUIET_LIMITS: Record<string, string> = {
  LEGION_STALL_REMINDER_MS: "600000",
  LEGION_STALL_RESUME_MS: "600000",
  LEGION_STALL_ARCHITECT_AFTER: "9",
}

const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step()
})

function backgroundCommand() {
  const finished = Promise.withResolvers<void>()
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request, server) {
      server.timeout(request, 0)
      await finished.promise
      return new Response("background-done")
    },
  })
  cleanup.push(async () => {
    finished.resolve()
    await server.stop(true)
  })
  const script = `console.log(await (await fetch(${JSON.stringify(server.url.href)})).text())`
  return {
    tool: {
      type: "tool_use",
      name: "Bash",
      input: {
        command: `${shellQuote(process.execPath)} -e ${shellQuote(script)}`,
        run_in_background: true,
      },
    } satisfies Block,
    finish: finished.resolve,
  }
}

/**
 * Claude Code's whole `--debug` log of one run, read from every log file of `configDir`'s `debug`
 * directory in the order they were written. The binary logs to a file named for a session id of
 * its own until `--session-id` takes effect, then to `<session>.txt`, and where that switch falls
 * in its startup varies from run to run: in 12 runs of scratch PR #10294 the first line of
 * `<session>.txt` was any of four startup lines. In run 50173856003 the switch came just after
 * "Read hooks.json for plugin legion", so that line was in the other file, and a read of
 * `<session>.txt` alone did not find it. The directory is this run's own, so every file in it is
 * this run's log. The `latest` link names one of those files again, and is not read.
 */
async function debugLog(configDir: string): Promise<string> {
  const directory = join(configDir, "debug")
  const files = (await readdir(directory, { withFileTypes: true })).filter(
    (entry) => entry.isFile() && entry.name.endsWith(".txt"),
  )
  const texts = await Promise.all(files.map(({ name }) => readFile(join(directory, name), "utf8")))
  // Each line starts with its ISO-8601 time, so the file whose first line sorts first was written
  // first.
  return texts.sort().join("")
}

/** One hook Claude Code ran, as its `--debug` log records it: the matcher it logs the hook under
 * (`PostToolUse:Bash`), the event, and the answer it parsed out of the hook's output. */
interface HookRun {
  readonly matcher: string
  readonly event: string
  readonly answer: Record<string, unknown>
}

/** Claude Code logs a line of its own text as a JSON string; everything this file reads out of the
 * debug log is one of those, so each is parsed back rather than matched inside its escaping. */
function loggedText(log: string): string[] {
  const texts: string[] = []
  for (const line of log.split("\n")) {
    const quoted = line.indexOf('"')
    if (quoted < 0) continue
    let text: unknown
    try {
      text = JSON.parse(line.slice(quoted))
    } catch {
      continue
    }
    if (typeof text === "string") texts.push(text)
  }
  return texts
}

function hookRuns(log: string): HookRun[] {
  const runs: HookRun[] = []
  for (const text of loggedText(log)) {
    const match = /^Hook (\S+) \((\w+)\) success:\n([\s\S]*)$/.exec(text)
    if (match === null) continue
    const [, matcher = "", event = "", answer = ""] = match
    runs.push({ matcher, event, answer: JSON.parse(answer) as Record<string, unknown> })
  }
  return runs
}

/** What the real server recorded for each `Stop` it answered for a pane whose claim has booted:
 * `${stop_hook_active}` as it received it, and whether it read the turn as ending with background
 * work of the worker's own still running (`${background_tasks}`). The endpoint logs both at debug
 * before it settles the machine, and the pane's log is the server's stderr (`logLegion`). */
function settleLines(paneLog: readonly string[]): {
  readonly stopHookActive: string[]
  readonly backgroundWork: boolean[]
} {
  const stopHookActive: string[] = []
  const backgroundWork: boolean[] = []
  for (const line of paneLog) {
    if (!line.includes("a Claude Code phase worker's turn is settling")) continue
    const parsed = JSON.parse(line.slice(line.indexOf("{"))) as {
      stopHookActive?: unknown
      backgroundWork?: unknown
    }
    stopHookActive.push(String(parsed.stopHookActive))
    backgroundWork.push(parsed.backgroundWork === true)
  }
  return { stopHookActive, backgroundWork }
}

interface WorkerRun {
  /** Every stream-json line Claude Code wrote, in order. */
  readonly events: readonly Record<string, unknown>[]
  /** The Messages requests the stand-in gateway answered, in order. */
  readonly turns: readonly Request[]
  readonly daemonPaths: readonly string[]
  readonly hooks: readonly HookRun[]
  readonly mcpHookCalls: readonly string[]
  readonly stopHookActive: readonly string[]
  /** Whether the real server read each settling turn as leaving background work of the worker's
   * own running (`${background_tasks}`), in order. */
  readonly backgroundWork: readonly boolean[]
  /** What each activity report the stand-in daemon took said of background work, in order. */
  readonly activity: readonly { readonly running: boolean; readonly kinds: readonly string[] }[]
  /** The phase-stall record the real server left on disk (`phaseStallFile`). */
  readonly record: unknown
  /** Claude Code's whole `--debug` log, for a failure's sake. */
  readonly debug: string
}

/**
 * Runs one Legion phase worker on the real Claude Code binary until its last prompt's run ends:
 * Legion's own agent command (`claudelaunch.Argv`, less the `legion claude-bridge` wrapper, which
 * is transport and launches this same command), the fresh build's `dist/envoy-channel.js` as the
 * one `--mcp-config` server under the name every generated hook entry names, and every plugin
 * directory a worker loads: the claude-envoy root and the generated plugins of `role`
 * (`claudelaunch.RolePluginDirs`, the implementer's unless a case names another).
 *
 * The prompts arrive on stdin as the bridge's do. The first is the seeding turn (the bridge's
 * `/rename`): Claude Code writes the session transcript only for a turn, and the transcript is
 * what the pane's claim boot waits for, so a worker's very first prompt always runs before any
 * claim exists. Every later prompt is sent once the daemon stand-in has been told the pane is
 * ready, as the daemon's own assignment is. The stand-in daemon answers that the claim owes
 * nothing until it sends the first of them, since no task of the claim has reached the session
 * before it: so the seeding turn earns no reminder whether or not the claim boot has finished by
 * the time its own hooks run.
 */
async function runWorker(options: {
  readonly binary: string
  readonly prompts: readonly string[]
  readonly replies: readonly (readonly Block[])[]
  /**
   * How many runs end before stdin closes, which ends the session. It defaults to one per prompt,
   * and a case that expects a run nothing prompted — a background task's result waking the
   * session — asks for more, so stdin stays open until that run has ended too.
   */
  readonly runs?: number
  /** Called after Claude reports that a run (including its Stop hooks) has ended. */
  readonly onResult?: (ended: number) => void
  /** The role whose generated plugins the worker loads; the claim stays the implementer's. */
  readonly role?: Role
  /** Run in the worker's empty workspace before Claude Code starts in it. */
  readonly prepare?: (workspace: string) => Promise<void>
  /**
   * Holds the model reply of index `reply` until `until` holds of the stream-json events Claude
   * Code has written so far, so a case can let a background task end while that model call is
   * still open.
   */
  readonly holdReply?: {
    readonly reply: number
    readonly until: (events: readonly Record<string, unknown>[]) => boolean
    readonly onHold?: () => void
  }
  /** The one reply every request of a subagent gets: a request whose first user message holds
   * `marker`. A subagent's requests take no scripted reply of the worker's own. */
  readonly subagent?: { readonly marker: string; readonly blocks: readonly Block[] }
}): Promise<WorkerRun> {
  const plugin = await builtPlugin()
  const root = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-"))
  cleanup.push(() => rm(root, { recursive: true, force: true }))
  const configDir = join(root, "claude")
  const workspace = join(root, "work")
  await mkdir(configDir, { recursive: true })
  await mkdir(workspace, { recursive: true })
  await options.prepare?.(workspace)
  const tokenFile = join(root, "boot-token")
  await writeFile(tokenFile, `${BOOT_TOKEN}\n`)

  const broker = new FakeNatsServer()
  cleanup.push(() => broker.stop())

  const fixture = async (name: string): Promise<Record<string, unknown>> =>
    JSON.parse(
      await readFile(resolve(PACKAGE, "../contracts/fixtures/daemon-api", name), "utf8"),
    ) as Record<string, unknown>
  // The daemon's own golden answer, so a field the daemon adds to it reaches this stand-in.
  const registered = await fixture("register.json")
  const ready = Promise.withResolvers<void>()
  let answered = 0
  const events: Record<string, unknown>[] = []
  /** The held reply's wake-ups, each called once when the next stream event arrives. */
  const eventWaiters: (() => void)[] = []
  let assigned = false
  const { requests, base } = serveStandin(async (url, body) => {
    // The stand-in Anthropic API: one scripted reply per model request, the last of them ending
    // the run, so every case ends on its own.
    if (url.pathname === "/v1/messages") {
      const messages = Array.isArray(body["messages"]) ? body["messages"] : []
      const subagent = options.subagent
      if (subagent !== undefined && JSON.stringify(messages[0] ?? null).includes(subagent.marker)) {
        return new Response(messageStream(subagent.blocks, `msg_sub_${requests.length}`), {
          headers: { "content-type": "text/event-stream" },
        })
      }
      const index = answered
      const blocks = options.replies[index]
      answered += 1
      if (blocks === undefined) {
        return Response.json(
          { type: "error", error: { type: "invalid_request_error", message: "no reply scripted" } },
          { status: 400 },
        )
      }
      const hold = options.holdReply
      if (hold !== undefined && hold.reply === index) {
        hold.onHold?.()
        // Each stream event Claude Code writes wakes the held reply to check again.
        while (!hold.until(events)) {
          const next = Promise.withResolvers<void>()
          eventWaiters.push(next.resolve)
          await next.promise
        }
      }
      return new Response(messageStream(blocks, `msg_${index + 1}`), {
        headers: { "content-type": "text/event-stream" },
      })
    }
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: CLAIM_TOKEN,
        tree: ISSUE,
        issue: ISSUE,
        role: "implementer",
        generation: 1,
        secret: REGISTRATION_SECRET,
      })
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      ready.resolve()
      return new Response(null, { status: 204 })
    }
    if (url.pathname === "/legion/v1/claims/owed") {
      return Response.json(assigned ? { owes: true, work: WORK } : { owes: false, work: "" })
    }
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 })
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 })
    }
    // The Envoy listener: the registration, the role claim, and any read answer with an interest.
    const registering = typeof body["session_id"] === "string" ? body["session_id"] : SESSION
    return Response.json({
      session_id: registering,
      machine_id: "claude-pane-machine",
      dir: workspace,
      topics: [],
      // Every accepted registration is answered with the session's own consumer, as every
      // stand-in listener of this repository does (`@legion/envoy-client/test/subscribe-answer`):
      // a session answered no delivery is refused inbound and says so in its transcript, which
      // the mod submits as a turn of its own, and these rows count the turns.
      delivery: consumerDelivery(registering),
    })
  })

  // The worker's MCP document, as `claudelaunch.MCPConfig` writes it, with the one difference
  // this file needs: the server's stderr, which is the pane's log, is kept. `sh -c exec` leaves
  // the real server as Claude Code's own child, so nothing but the redirection differs — Claude
  // Code's debug log keeps only what an MCP server writes around its startup, and the endpoint's
  // debug line for each `Stop` it answers comes later.
  const paneLogFile = join(root, "pane.log")
  const server = join(plugin, "dist", "envoy-channel.js")
  const mcpConfig = join(root, "claude-mcp.json")
  await writeFile(
    mcpConfig,
    JSON.stringify({
      mcpServers: {
        legion: {
          command: "/bin/sh",
          args: [
            "-c",
            `exec ${shellQuote(process.execPath)} ${shellQuote(server)} 2>>${shellQuote(paneLogFile)}`,
          ],
          env: { CLAUDE_PLUGIN_DATA: join(configDir, "envoy-plugin-data") },
        },
      },
    }),
  )

  const child = Bun.spawn(
    [
      options.binary,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--permission-mode",
      "bypassPermissions",
      "--strict-mcp-config",
      "--mcp-config",
      mcpConfig,
      "--plugin-dir",
      plugin,
      // claudelaunch.RolePluginDirs: the role's Legion plugin, then one per community package.
      ...SKILL_SOURCES.flatMap((source) => [
        "--plugin-dir",
        join(plugin, "legion", "roles", options.role ?? "implementer", source),
      ]),
      "--session-id",
      SESSION,
      // Not Legion's: the log this file reads its hook observations out of.
      "--debug",
    ],
    {
      cwd: workspace,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        // `claudelaunch.Environment`.
        CLAUDE_CONFIG_DIR: configDir,
        CLAUDE_CODE_DISABLE_CRON: "1",
        // The stand-in Anthropic API drives the model, and nothing else may reach a real one.
        ANTHROPIC_BASE_URL: base,
        ANTHROPIC_API_KEY: fixtureSecret("standin"),
        ANTHROPIC_MODEL: "standin-model",
        DISABLE_AUTOUPDATER: "1",
        DISABLE_TELEMETRY: "1",
        DISABLE_ERROR_REPORTING: "1",
        DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
        // What the daemon puts on a Claude Code pane, which the MCP server inherits.
        LEGION_BOOT_TOKEN_FILE: tokenFile,
        LEGION_DAEMON_URL: base,
        LEGION_PROJECT: "legion",
        LEGION_WORKSPACE: workspace,
        ENVOY_URL: base,
        ENVOY_NATS_URL: broker.url,
        // Envoy on links Claude Code's mod, and a headless Claude Code starts a turn queued behind
        // another, and exits, only once the mod's poll in flight comes back: up to 5 s at the
        // default hold (`MOD_POLL_HOLD_VARIABLE`). 250 ms is the mod's own shortest poll pass.
        [MOD_POLL_HOLD_VARIABLE]: "250",
        ...QUIET_LIMITS,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  cleanup.push(async () => {
    child.kill()
    await child.exited
  })
  const prompt = (text: string): void => {
    child.stdin.write(
      `${JSON.stringify({
        type: "user",
        message: { role: "user", content: [{ type: "text", text }] },
      })}\n`,
    )
    void child.stdin.flush()
  }
  prompt(options.prompts[0] ?? "")

  const decoder = new TextDecoder()
  const reader = child.stdout.getReader()
  let buffered = ""
  let sent = 1
  let ended = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    buffered += decoder.decode(value, { stream: true })
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      const line = buffered.slice(0, end)
      buffered = buffered.slice(end + 1)
      if (line.trim() === "") continue
      const event = JSON.parse(line) as Record<string, unknown>
      events.push(event)
      for (const wake of eventWaiters.splice(0)) wake()
      // One `result` per run: a `Stop` that continued the turn carries on under the same run, so
      // the next prompt is sent, and stdin closes once every run the case expects has ended.
      if (event["type"] !== "result") continue
      ended += 1
      options.onResult?.(ended)
      const next = options.prompts[sent]
      sent += 1
      if (next === undefined) {
        if (ended >= (options.runs ?? options.prompts.length)) child.stdin.end()
        continue
      }
      await ready.promise
      assigned = true
      prompt(next)
    }
  }
  await child.exited

  const debug = await debugLog(configDir)
  const paneLog = (await readFile(paneLogFile, "utf8").catch(() => "")).split("\n").filter(Boolean)
  const record = await readFile(phaseStallFile(configDir, SESSION), "utf8")
    .then((text): unknown => JSON.parse(text))
    .catch(() => undefined)
  return {
    events,
    turns: requests.filter(
      (request) =>
        request.path === "/v1/messages" &&
        (options.subagent === undefined ||
          !JSON.stringify(
            (Array.isArray(request.body["messages"]) ? request.body["messages"] : [])[0] ?? null,
          ).includes(options.subagent.marker)),
    ),
    daemonPaths: requests
      .map(({ path }) => path)
      .filter((path) => path.startsWith("/legion/") || path === "/healthz"),
    hooks: hookRuns(debug),
    mcpHookCalls: debug.split("\n").flatMap((line) => {
      const match = /Hooks: mcp_tool calling (\S+) with \d+ arg\(s\)$/.exec(line)
      return match === null ? [] : [match[1] ?? ""]
    }),
    ...settleLines(paneLog),
    activity: requests
      .filter((request) => request.path === "/legion/v1/claims/activity")
      .map((request) => {
        const activity = request.body["activity"] as
          | { backgroundWork?: { running?: boolean; kinds?: string[] } }
          | undefined
        return {
          running: activity?.backgroundWork?.running === true,
          kinds: activity?.backgroundWork?.kinds ?? [],
        }
      }),
    record,
    debug,
  }
}

function userMessages(request: Request): { role: "user"; content?: unknown }[] {
  const messages = Array.isArray(request.body["messages"]) ? request.body["messages"] : []
  return messages.filter(
    (message: unknown): message is { role: "user"; content?: unknown } =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "user",
  )
}

/** The provider-visible text of user messages, without JSON escaping or tool metadata. */
function userText(request: Request): string {
  const texts: string[] = []
  for (const { content } of userMessages(request)) {
    if (typeof content === "string") {
      texts.push(content)
    } else if (Array.isArray(content)) {
      for (const block of content) {
        if (
          typeof block === "object" &&
          block !== null &&
          "type" in block &&
          block.type === "text" &&
          "text" in block &&
          typeof block.text === "string"
        ) {
          texts.push(block.text)
        }
      }
    }
  }
  return texts.join("\n")
}

/** The stream's synthetic user messages: what Claude Code wrote into the session itself. */
function syntheticMessages(run: WorkerRun): string[] {
  return run.events.flatMap((event) => {
    if (event["type"] !== "user" || event["isSynthetic"] !== true) return []
    const message = event["message"] as { content?: unknown }
    const content = Array.isArray(message.content) ? message.content : []
    return content.flatMap((block: unknown) =>
      typeof block === "object" && block !== null && "text" in block ? [String(block.text)] : [],
    )
  })
}

test.skipIf(skipped)(
  "the generated hook entries arm on the real binary: a Stop answered with a block carries the reminder into one more turn of the same session",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      replies: [
        // The seeding turn earns no reminder whether or not the claim boot has finished by the
        // time its own hooks run: a settle with no claim yet answers `{}`, and the stand-in daemon
        // answers that the claim owes nothing until the assignment is sent (`runWorker`).
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        [{ type: "text", text: "Still going." }],
      ],
    })

    // 1. Claude Code armed the generated plugin's hook entries, from the tree that ships.
    expect(run.debug).toContain(
      `Read hooks.json for plugin legion (enabled=true): ${join(await builtPlugin(), "legion", "roles", "implementer", "legion", "hooks", "hooks.json")}`,
    )
    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "Stop",
    ])

    // 2. Every one of them reached the pane's own MCP server under the bare name `--mcp-config`
    // registered it as, and that server is the package's built one.
    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(run.hooks.length)
    const init = run.events.find((event) => event["subtype"] === "init")
    expect(init).toBeDefined()
    // `dynamic` is Claude Code's own word for a server `--mcp-config` named.
    expect(init?.["mcp_servers"]).toEqual([
      { name: "legion", status: "connected", source: "dynamic" },
    ])
    expect(init?.["tools"]).toContain("mcp__legion__legion_phase_hook")

    // 3. The `Stop` of the assignment's turn was answered with the block, and that block became
    // one more turn of the same session: the reminder arrived as a synthetic user message, a
    // second model request followed carrying it, and the `Stop` that ended it said so. Claude
    // Code also writes a `stop-hook-error` system notification beside the continuation (measured;
    // a run whose hooks all answer `{}` writes none) — its word for a hook that decided to block,
    // and nothing the worker sees.
    expect(run.hooks.at(-2)?.answer).toEqual({ decision: "block", reason: REMINDER })
    expect(syntheticMessages(run)).toEqual([`Stop hook feedback:\n${REMINDER}`])
    expect(run.turns).toHaveLength(3)
    expect(userText(run.turns[2] as Request)).toContain(REMINDER)
    expect(run.stopHookActive.slice(-2)).toEqual(["false", "true"])
    // The second `Stop` was answered with nothing, so the run ended there rather than looping.
    expect(run.hooks.at(-1)?.answer).toEqual({})

    // 4. No `PostToolUse` ran at all: the model called no tool, and the four `mcp_tool` hook calls
    // of this run are Claude Code's own, not the model's. The count the real server recorded is
    // the same fact from its side — a `PostToolUse` for the hook's own call would have put it
    // back to 0. The record also carries what the worker last said, which is what an architect
    // notice earned after a relaunch quotes.
    expect(run.hooks.filter(({ event }) => event === "PostToolUse")).toEqual([])
    expect(run.record).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "Still going.",
    })

    expect(run.daemonPaths).toContain("/legion/v1/claims/owed")
    expect(run.daemonPaths).not.toContain("/legion/v1/state")
  },
  180_000,
)

test.skipIf(skipped)(
  "PostToolUse fires for the model's own tool call and for no call the hook itself makes",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        // The continuation the block bought: the worker works, which is what puts the reminder
        // count back to 0.
        [{ type: "tool_use", name: "Bash", input: { command: "echo working" } }],
        [{ type: "text", text: "Done for now." }],
      ],
    })

    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "PostToolUse",
      "Stop",
    ])
    // Claude Code ran it for the model's own `Bash` call, and for nothing else: the five
    // `mcp_tool` calls the hooks themselves made fired no `PostToolUse` of their own, which is
    // what would otherwise let the reminder clear its own count.
    expect(
      run.hooks.filter(({ event }) => event === "PostToolUse").map(({ matcher }) => matcher),
    ).toEqual(["PostToolUse:Bash"])
    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(6)
    // The real server's own record says the same: the reminder the block carried took the count
    // to 1, and the model's tool call in the continuation put it back to 0. The record carries
    // the worker's last words with it, bounded, for a relaunch's architect notice to quote.
    expect(run.record).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "Done for now.",
    })
    expect(run.stopHookActive.slice(-2)).toEqual(["false", "true"])
  },
  180_000,
)

// A turn that ends while a background task of the worker's own is still running is a worker
// waiting to be woken, not a stalled one: the `Stop` carries `${background_tasks}` with that task
// `"status":"running"` (measured on 2.1.310), the endpoint buys the quiet wait instead of a
// reminder, and the task's own result starts the next turn with nothing prompting it. That turn
// is an inbound one, which ends the wait (`waiting` in `@legion/pi-shared/phase-stall`): no words
// of a reply make a wait, so when it ends with the phase still owed and no wait declared, its
// `Stop` earns the reminder as any other turn's does. Only the real binary shows all of it: that
// the substitution reaches an `mcp_tool` hook's input at all, that the run then ends rather than
// continuing, that Claude Code wakes itself with a `UserPromptSubmit`, and that the woken turn is
// reminded.
test.skipIf(skipped)(
  "a turn that ends with a background task running earns no reminder, and the task's result starts the next turn, which is reminded",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const background = backgroundCommand()
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      // The seed's run, the assignment's run, and the run the finished task wakes: stdin stays
      // open until that third one has ended.
      runs: 3,
      onResult: (ended) => {
        if (ended === 2) background.finish()
      },
      replies: [
        [{ type: "text", text: "Seeded." }],
        [background.tool],
        [{ type: "text", text: "I started the build; I will be woken when it is done." }],
        [{ type: "text", text: "The build is done." }],
        // The continuation the woken turn's reminder bought, inside the same run.
        [{ type: "text", text: "I will complete the step." }],
      ],
    })

    // 1. The task's result started a turn of its own: Claude Code ran `UserPromptSubmit` for it,
    // with nothing on stdin prompting it.
    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "PostToolUse",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "Stop",
    ])
    // 2. The real server read the assignment's settling turn as leaving background work running,
    // and the woken turn and its continuation as leaving none. Only the last three are read: the
    // seed's `Stop` races the claim boot and records nothing when it wins, as in the cases above.
    expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
    // 3. The background work's `Stop` was answered with nothing, and so was every hook before the
    // woken turn's `Stop`: that one carries the reminder, since the phase is still owed and the
    // worker declared no wait, and the continuation's `Stop` is answered with nothing, so the run
    // ends there rather than looping.
    expect(run.hooks.map(({ answer }) => answer)).toEqual([
      {},
      {},
      {},
      {},
      {},
      {},
      { decision: "block", reason: REMINDER },
      {},
    ])
    expect(syntheticMessages(run)).toEqual([`Stop hook feedback:\n${REMINDER}`])
    expect(run.stopHookActive.slice(-3)).toEqual(["false", "false", "true"])
    // 4. The task's result started the next turn: a fourth model request nothing prompted,
    // carrying the task's own output, after a `system` `init` of its own; the fifth carries the
    // reminder.
    expect(run.turns).toHaveLength(5)
    const notification = run.events.find(
      (event) => event["type"] === "system" && event["subtype"] === "task_notification",
    )
    const taskId = notification?.["task_id"]
    const output = notification?.["output_file"]
    if (typeof taskId !== "string" || typeof output !== "string") {
      throw new Error("the background completion did not name its task and output file")
    }
    expect(notification?.["status"]).toBe("completed")
    expect(userText(run.turns[3] as Request)).toContain(`<task-id>${taskId}</task-id>`)
    expect((await readFile(output, "utf8")).split("\n")[0]).toBe("background-done")
    expect(userText(run.turns[4] as Request)).toContain(REMINDER)
    expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(3)
    // 5. The rhythm is active again, with the one reminder counted: the next comes from the
    // reminder's own interval (`LEGION_STALL_REMINDER_MS`).
    expect(run.record).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "I will complete the step.",
    })
  },
  180_000,
)

// A background task that ends while the turn that started it is still waiting on its last model
// call is gone from that turn's `${background_tasks}`, yet its result has still to reach the
// worker: Claude Code hands it over after the `Stop`, as a prompt that starts a turn of its own
// (measured on 2.1.311). Where one more model call of the turn follows, the result can instead go
// into the running turn, its `UserPromptSubmit` firing before the turn's `Stop`; which of the two
// a tool call gets depends on when the task ends against that call, so no real-binary case here
// holds it, and the endpoint's unit test of a result handed over inside its turn covers that
// path. So the worker may have a turn to come, and its turn end must report background work, as a
// task still running does: the daemon reads no worker as silent while a report says so
// (packages/daemon/internal/daemon/silence.go). The turn the result starts is the control: its
// task has finished and been handed over, and it reports no background work, so, with the phase
// still owed and no wait declared, its `Stop` earns the reminder, as the woken turn of the case
// above does. Each case holds the turn's last model call until Claude Code has queued the task's
// result, which it marks with a `system` `task_notification` event before the turn's `result`.
const resultQueued = (events: readonly Record<string, unknown>[]): boolean =>
  events.some((event) => event["type"] === "system" && event["subtype"] === "task_notification")

for (const kind of ["a background subagent", "a backgrounded command"]) {
  test.skipIf(skipped)(
    `${kind} that finished inside its turn is reported as background work until its result starts the next turn`,
    async () => {
      if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
      const background = kind === "a backgrounded command" ? backgroundCommand() : undefined
      const run = await runWorker({
        binary: claude,
        prompts: ["Seed the session.", `Implement ${ISSUE}.`],
        // The seed's run, the assignment's run, and the run the task's result starts, which holds
        // the continuation its reminder buys.
        runs: 3,
        replies: [
          [{ type: "text", text: "Seeded." }],
          [
            background?.tool ?? {
              type: "tool_use",
              name: "Agent",
              input: {
                subagent_type: "general-purpose",
                description: "Scratch check",
                prompt: "SUBAGENT-SCRATCH: run the scratch check.",
              },
            },
          ],
          [{ type: "text", text: "I will be woken when the task is done." }],
          [{ type: "text", text: "The task is done." }],
          // The continuation the woken turn's reminder bought, inside the same run.
          [{ type: "text", text: "I will complete the step." }],
        ],
        holdReply: {
          reply: 2,
          until: resultQueued,
          ...(background === undefined ? {} : { onHold: background.finish }),
        },
        subagent: {
          marker: "SUBAGENT-SCRATCH",
          blocks: [{ type: "text", text: "The scratch check printed nothing." }],
        },
      })

      // 1. The assignment's turn end read background work, though the task had ended, and the
      // woken turn and its continuation read none. Only the last three are read: the seed's `Stop`
      // races the claim boot and records nothing when it wins. This is read first, since a turn
      // end that reads no background work is also reminded, which changes every count below.
      expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
      // 2. The daemon was told so at each turn end.
      expect(run.activity.slice(-3)).toEqual([
        { running: true, kinds: ["claude-background-task"] },
        { running: false, kinds: [] },
        { running: false, kinds: [] },
      ])
      // 3. The task's result started the next turn, after the assignment's turn had ended with no
      // reminder; that woken turn's `Stop` carried the reminder, and the continuation's ended the
      // run.
      expect(run.turns).toHaveLength(5)
      expect(userText(run.turns[3] as Request)).toContain("task-notification")
      expect(userText(run.turns[4] as Request)).toContain(REMINDER)
      expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(3)
      expect(
        run.hooks
          .filter(({ event }) => event === "Stop")
          .map(({ answer }) => answer)
          .slice(-3),
      ).toEqual([{}, { decision: "block", reason: REMINDER }, {}])
    },
    180_000,
  )
}

// What each role's own generated plugins give that role on the real binary, read as Claude Code
// states it in the run's `init` event and in the first model request: the skills of its row, each
// under the name of the plugin of its source (Claude Code names a plugin's skill
// `<plugin>:<skill>`, and a community skill calls its siblings by its package's own plugin name,
// as brainstorming hands off to `superpowers:writing-plans`), every other source's skills
// unchanged, and no `AskUserQuestion`. The skills read has its control in the same runs: the
// architect lists superpowers:brainstorming and the tester does not. The planner's Legion and
// compound-engineering plugins hold no skill, so its run shows Claude Code starts on a plugin
// that holds none. Claude Code offers no
// question tool to a `-p` session (measured on 2.1.310 with this launch and no flag against it),
// and every role runs `-p`, so a role reaches its person through Dispatch alone. No `-p` launch can
// offer the tool, so that absence has no control here: the row reads it again at each Claude Code
// pin.
test.skipIf(skipped)(
  "each role loads its own generated plugins: the skills of its row under each source's own plugin name, and no question tool",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const prefixes = SKILL_SOURCES.map((source) => `${source}:`)
    const offered = async (role: Role) => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [[{ type: "text", text: "Seeded." }]],
      })
      const init = run.events.find((event) => event["subtype"] === "init")
      const first = run.turns[0]
      if (init === undefined || first === undefined) {
        throw new Error(`the ${role} run wrote no init event or sent no model request`)
      }
      const tools = Array.isArray(first.body["tools"]) ? first.body["tools"] : []
      const skills = (Array.isArray(init["skills"]) ? init["skills"] : []).map(String)
      const row = skills.filter((name) => prefixes.some((prefix) => name.startsWith(prefix)))
      return {
        row: row.sort(),
        others: skills.filter((name) => !row.includes(name)).sort(),
        initTools: (Array.isArray(init["tools"]) ? init["tools"] : []).map(String),
        requestTools: tools.map((tool: unknown) =>
          typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : "",
        ),
        request: JSON.stringify(first.body),
      }
    }

    const architect = await offered("architect")
    const tester = await offered("tester")
    const planner = await offered("planner")
    for (const [role, seen] of [
      ["architect", architect],
      ["tester", tester],
      ["planner", planner],
    ] as const) {
      const expected = SKILL_SOURCES.flatMap((source) =>
        roleSkills(role)[source].map((name) => `${source}:${name}`),
      )
      expect(seen.row, role).toEqual(expected.sort())
      expect(seen.initTools, role).not.toContain("AskUserQuestion")
      expect(seen.requestTools, role).not.toContain("AskUserQuestion")
    }
    expect(architect.row).toContain("superpowers:writing-plans")
    expect(architect.request).toContain("superpowers:brainstorming")
    expect(tester.request).not.toContain("superpowers:brainstorming")
    // Every other source's skills stay: claude-envoy's own, and Claude Code's built-in ones.
    expect(tester.others).toEqual(architect.others)
    expect(planner.others).toEqual(architect.others)
    expect(tester.others).toContain("claude-envoy:dispatch-first")
  },
  180_000,
)

// A community skill on the real binary, used as its own text says: loaded by the name its
// package's plugin gives it, which is the name its siblings call it by, and a script it runs by
// its path running a sibling skill's script by that one's path. The implementer loads
// superpowers:test-driven-development, which executing-plans names as its REQUIRED SUB-SKILL; the
// control in the same run is superpowers:brainstorming, which the implementer's row does not hold,
// so Claude Code loads nothing of it. Then the implementer runs executing-plans' scripts/task-start
// by its absolute path, as that skill says, and task-start runs subagent-driven-development's
// scripts/task-brief by its path: a build that left either without its execute bit answers
// "Permission denied" and prints no brief and no base.
test.skipIf(skipped)(
  "a role loads a community skill by its package's plugin name, and a skill's script runs its sibling skill's script by its path",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const plugin = await builtPlugin()
    const own = join(plugin, "legion", "roles", "implementer", "superpowers", "skills")
    const taskStart = join(own, "executing-plans", "scripts", "task-start")
    let head = ""
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session."],
      // A repository with one commit and a plan of one task, which task-start briefs.
      prepare: async (workspace) => {
        const env = { PATH: process.env["PATH"] ?? "", HOME: workspace, GIT_CONFIG_NOSYSTEM: "1" }
        const git = (...args: string[]) => {
          const identity = ["-c", "user.name=t", "-c", "user.email=t@example.com"]
          const ran = Bun.spawnSync(["git", ...identity, ...args], { cwd: workspace, env })
          if (ran.exitCode !== 0) {
            throw new Error(
              `git ${args.join(" ")} exited ${ran.exitCode}: ${ran.stderr.toString()}`,
            )
          }
          return ran.stdout.toString().trim()
        }
        await writeFile(
          join(workspace, "plan.md"),
          "# Plan\n\n### Task 1: Say hello\n\nRun `true`.\n",
        )
        git("init", "-q")
        git("add", "plan.md")
        git("commit", "-q", "-m", "plan")
        head = git("rev-parse", "HEAD")
      },
      replies: [
        [
          {
            type: "tool_use",
            name: "Skill",
            input: { skill: "superpowers:test-driven-development" },
          },
        ],
        [{ type: "tool_use", name: "Skill", input: { skill: "superpowers:brainstorming" } }],
        [{ type: "tool_use", name: "Bash", input: { command: `${taskStart} plan.md 1` } }],
        [{ type: "text", text: "Ran the task brief." }],
      ],
    })

    expect(run.turns).toHaveLength(4)
    const [, loaded = "", refused = "", ran = ""] = run.turns.map((request) =>
      JSON.stringify(userMessages(request)),
    )
    // 1. The skill loaded under the name its sibling calls it by, from the implementer's own plugin.
    expect(loaded).toContain(
      join("implementer", "superpowers", "skills", "test-driven-development"),
    )
    // 2. The control: a skill of another row's plugin loads nothing.
    expect(refused).toContain('"is_error":true')
    expect(refused).not.toContain(join("superpowers", "skills", "brainstorming"))
    // 3. task-start ran, and so did the task-brief it runs by its path: the brief it wrote and the
    // base it read.
    expect(ran).toContain("brief: ")
    expect(ran).toContain(`base: ${head}`)
    expect(ran).not.toContain("Permission denied")
  },
  180_000,
)

// Claude Code refuses a model's Skill call when the pinned release's explicit-invocation mark
// survives packaging. Checking skill discovery alone would miss that refusal.
test.skipIf(skipped)(
  "the tester's row loads ce-dogfood and the implementer's row refuses it",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const asks = async (role: Role): Promise<string> => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [
          [
            {
              type: "tool_use",
              name: "Skill",
              input: { skill: "compound-engineering:ce-dogfood" },
            },
          ],
          [{ type: "text", text: "Done with the skill." }],
        ],
      })
      expect(run.turns, role).toHaveLength(2)
      const [, answered = ""] = run.turns.map((request) => JSON.stringify(userMessages(request)))
      return answered
    }

    const tester = await asks("tester")
    expect(tester).toContain(join("tester", "compound-engineering", "skills", "ce-dogfood"))
    expect(tester).not.toContain('"is_error":true')
    const implementer = await asks("implementer")
    expect(implementer).toContain('"is_error":true')
    expect(implementer).not.toContain(join("compound-engineering", "skills", "ce-dogfood"))
  },
  180_000,
)
