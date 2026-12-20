// The Codex plugin on the real Codex CLI binary: a fresh `scripts/build.ts
// --codex-out` build of this tree, the `@sjawhar/codex-envoy` package, installed from a local
// marketplace into a Codex home of the test's own, run with `codex exec` against a stand-in for
// OpenAI's Responses API. It proves what no other test can: that Codex runs the plugin's SessionStart and PostToolUse hooks with the input this package
// reads, that the session record lands where the MCP server looks for it, that a message waiting
// in the inbox reaches the model in the very next request of the running turn, and that a side
// question runs in an ephemeral fork with the plugin off.
//
// `LEGION_TEST_CODEX` names the binary (`~/.local/bin/codex` on a dev box); without it the file
// skips, except on GitHub Actions, where a skip would hide the only run of the check
// (`GITHUB_ACTIONS`, not `CI`: agent harnesses export `CI=true`). In CI the release .codex-pin
// names is the declared codex tool of bun_test_alone (bazel/tools/defs.bzl). Measured on Codex
// CLI 0.154.0 and 0.171.0; the `--no-daemon` row, which idles past Codex's 60 s unload delay, on
// 0.171.0, 0.172.0, 0.174.0 and 0.179.0. The reference rows (`real
// references: …`) also need a NATS server: the one at `LEGION_TEST_NATS_URL`, else one they start
// with Docker. The SessionStart/inbox, side-question and Stop rows need neither.

import { afterAll, afterEach, beforeAll, describe, expect, onTestFinished, test } from "bun:test"
import { createHash, randomUUID } from "node:crypto"
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { readFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import type { Server } from "bun"
import { askSideQuestion } from "../src/codex/codex-cli"
import { codexInboxDirectory, putInbox, takenBy } from "../src/codex/codex-inbox"
import {
  type CodexSessionRecord,
  codexSessionRecordFile,
  readCodexSessionRecord,
  sharedCodexRecordFile,
} from "../src/codex/codex-session-record"
import { transcriptReader } from "../src/codex/codex-transcript"
import { readTakenMessages, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import {
  type Cleanup,
  exerciseRealTakeRetention,
  expectReference,
  fileContaining,
  fileTimes,
  HELD_ROLE,
  heldRelay,
  ISSUE,
  messageItem,
  newestReference,
  pathPresent,
  personMessage,
  preservedItems,
  providerTexts,
  recordedReferenceScenario,
  recordReferenceEvidence,
  referenceNats,
  referenceRoutes,
} from "./real-answers-harness"
import { recordedTakes } from "./recorded-takes"

const readLine = transcriptReader()
const codex = process.env["LEGION_TEST_CODEX"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = codex === undefined && !onActions
const binary = (): string => {
  if (codex === undefined) throw new Error("LEGION_TEST_CODEX is unset on GitHub Actions")
  return codex
}

/** Whether this Codex checks a plugin's files against a person's approval of them before each run
 *  of the plugin's hooks, as Codex does from 0.164.0 on (`hooks/src/engine/plugin_trust.rs`). An
 *  older Codex approves a hook's declaration alone, which names no file, so the rows that approve
 *  hooks have nothing to prove there and skip. With no binary named (GitHub Actions) they run, and
 *  fail with the rest. */
const contentTrust = ((): boolean => {
  if (codex === undefined) return true
  const named = /(\d+)\.(\d+)\.\d+/.exec(Bun.spawnSync([codex, "--version"]).stdout.toString())
  if (named === null) throw new Error(`${codex} --version names no release`)
  return Number(named[1]) > 0 || Number(named[2]) >= 164
})()

const packageRoot = resolve(import.meta.dir, "..")
const root = temporaryDirectory("codex-real")
const processLog = join(root, "take-processes.jsonl")
const WAIT_MS = 60_000
/** Codex's wait for the plugin's required MCP server before a turn's first request: half of a
 *  run's WAIT_MS, so a server that never starts ends codex with its own error inside the run's
 *  bound, and a server that starts in time leaves the turn the other half. */
const MCP_STARTUP_SEC = WAIT_MS / 2000
/** How long the `--no-daemon` row's terminal idles before its Envoy message: past Codex's own
 *  `thread_unload_delay_secs` default of 60 s, a clock in the Codex process that no fake timer of
 *  this test reaches. */
const UNLOAD_IDLE_MS = 75_000
/** How a spawned Codex ended: its exit code, or the signal that killed it, as Bun's spawn
 *  `timeout` does, which leaves `exitCode` null; null while it runs. */
const endOf = (child: Pick<Bun.Subprocess, "exitCode" | "signalCode">) =>
  child.exitCode ?? child.signalCode
/** What the plugin's MCP server answers an Envoy tool call while Envoy is off for the session. It
 *  gives that answer only once its start has removed the lines waiting in the session's inbox
 *  (`startCodexThreadRuntime` in `src/codex/codex-server.ts`), and before then answers that the
 *  session is starting. */
const ENVOY_OFF = "Envoy is off for this session"
/** The call id of the stand-in's one call of a turn's command. */
const RUN_CALL = "call_run"

interface ModelRequest extends Record<string, unknown> {
  readonly input: readonly Record<string, unknown>[]
  readonly tools?: readonly Record<string, unknown>[]
}

/** Whether `input` holds the plugin's answer that Envoy is off to one of the stand-in's
 *  `envoy_whoami` calls. */
function envoyOffAnswered(input: readonly Record<string, unknown>[]): boolean {
  return input.some((item) => {
    const probe = String(item["call_id"]).startsWith("probe_")
    return probe && JSON.stringify(item).includes(ENVOY_OFF)
  })
}

/** Whether `tools` lists the plugin's `envoy_whoami` where Codex 0.154.0 and 0.171.0 list it: in
 *  `mcp__envoy`, the namespace of the plugin's MCP server. */
function whoamiListed(tools: readonly Record<string, unknown>[] | undefined): boolean {
  const listed = tools?.find((tool) => tool["name"] === "mcp__envoy")?.["tools"]
  return Array.isArray(listed) && listed.some((tool) => tool?.["name"] === "envoy_whoami")
}

/** Each entry under `directory`, by its path there, with the SHA-256 of each file: what Codex hashes
 *  of an installed version to compare with its approval (`hooks/src/engine/plugin_fingerprint.rs`),
 *  which leaves file modes out. */
function contents(directory: string): string[] {
  return readdirSync(directory, { encoding: "utf8", recursive: true })
    .sort()
    .map((entry) => {
      const path = join(directory, entry)
      if (statSync(path).isDirectory()) return `${entry}/`
      return `${entry} ${createHash("sha256").update(readFileSync(path)).digest("hex")}`
    })
}

describe.skipIf(skipped)("the Codex plugin on the real Codex binary", () => {
  const requests: ModelRequest[] = []
  let model: Server<undefined> | undefined
  let codexHome = ""
  let work = ""
  let pluginData = ""
  let respond:
    | ((body: ModelRequest) => Promise<Record<string, unknown>[]> | Record<string, unknown>[])
    | undefined
  const cleanup: Cleanup = []
  afterEach(async () => {
    respond = undefined
    for (const step of cleanup.splice(0).reverse()) await step()
  })
  /** Settles once the running row has put its line in the inbox: the stand-in holds its call of
   *  the row's command until then. */
  let published: Promise<void> | undefined
  /** Answers each request. For a prompt holding `RUN: <command>` it calls the plugin's
   *  `envoy_whoami` until the plugin answers that Envoy is off, then calls the command once; it
   *  answers every other request with an echo. */
  const answer = (body: ModelRequest): Record<string, unknown>[] => {
    const input = body.input ?? []
    const user = [...input].reverse().find((item) => item["role"] === "user")
    const text = JSON.stringify(user?.["content"] ?? "")
    const run = /RUN: ([^"\\]*)/.exec(text)
    const off = envoyOffAnswered(input)
    if (run !== null && !off && whoamiListed(body.tools)) {
      return [
        {
          arguments: "{}",
          call_id: `probe_${requests.length}`,
          id: `fc_${requests.length}`,
          name: "envoy_whoami",
          namespace: "mcp__envoy",
          type: "function_call",
        },
      ]
    }
    if (run !== null && off && !input.some((item) => item["call_id"] === RUN_CALL)) {
      return [
        {
          arguments: JSON.stringify({ cmd: run[1] }),
          call_id: RUN_CALL,
          id: `fc_${requests.length}`,
          name: "exec_command",
          type: "function_call",
        },
      ]
    }
    return [
      {
        content: [{ annotations: [], text: `ECHO ${requests.length}`, type: "output_text" }],
        id: `msg_${requests.length}`,
        role: "assistant",
        status: "completed",
        type: "message",
      },
    ]
  }

  beforeAll(async () => {
    model = Bun.serve({
      async fetch(request) {
        const { body: read, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        const body = read as unknown as ModelRequest
        requests.push(body)
        recordReferenceEvidence("codex", { kind: "provider-request", index: requests.length, body })
        const id = `resp_${requests.length}`
        const items = await (respond?.(body) ?? answer(body))
        // The call of the row's command waits for the row's line in the inbox.
        if (items.some((item) => item["call_id"] === RUN_CALL)) await published
        const events: Record<string, unknown>[] = [{ response: { id }, type: "response.created" }]
        for (const item of items) events.push({ item, type: "response.output_item.done" })
        events.push({
          response: {
            id,
            usage: {
              input_tokens: 1,
              input_tokens_details: { cached_tokens: 0 },
              output_tokens: 1,
              output_tokens_details: { reasoning_tokens: 0 },
              total_tokens: 2,
            },
          },
          type: "response.completed",
        })
        return new Response(
          events
            .map((event) => `event: ${event["type"]}\ndata: ${JSON.stringify(event)}\n\n`)
            .join(""),
          { headers: { "content-type": "text/event-stream" } },
        )
      },
      port: 0,
      hostname: loopbackHost(),
    })
    codexHome = join(root, "codex-home")
    work = join(root, "work")
    const market = join(root, "market")
    mkdirSync(codexHome, { recursive: true })
    mkdirSync(work, { recursive: true })
    mkdirSync(join(market, ".agents", "plugins"), { recursive: true })
    writeFileSync(
      join(codexHome, "config.toml"),
      [
        'model = "standin-model"',
        'model_provider = "standin"',
        'approval_policy = "never"',
        // Off, so the stand-in's command runs on any host: Codex's Linux sandbox re-executes Codex
        // inside bubblewrap as `codex-linux-sandbox`, which fails on a host whose bubblewrap cannot
        // find that name (measured on a dev box under 0.154.0), and the test would then see a
        // failed call. The command is the test's own and the plugin's hooks are what it proves.
        'sandbox_mode = "danger-full-access"',
        // Codex builds a turn's first request with the tools of only those MCP servers that have
        // started within this grace, 1000 ms by default, and the stand-in calls `envoy_whoami` only
        // where the request lists it. On a loaded host the plugin's server can start later, and
        // the turn would then end before the plugin answered (measured with Codex 0.153.1 and
        // 0.178.0, and every time with a grace of 1 ms). 0 makes Codex wait for each server's own
        // startup timeout instead.
        "mcp_optional_startup_grace_ms = 0",
        "[model_providers.standin]",
        'name = "standin"',
        `base_url = "${model.url.origin}/v1"`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        `[projects."${work}"]`,
        'trust_level = "trusted"',
      ].join("\n"),
    )
    writeFileSync(
      join(market, ".agents", "plugins", "marketplace.json"),
      JSON.stringify({
        name: "legion-test",
        plugins: [
          {
            category: "Productivity",
            name: "codex-envoy",
            policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
            source: { path: "./plugins/codex-envoy", source: "local" },
          },
        ],
      }),
    )
    const released = process.env["LEGION_TEST_CODEX_PLUGIN_DIR"]
    const pluginDir = join(market, "plugins", "codex-envoy")
    const manifest = join(pluginDir, ".codex-plugin", "plugin.json")
    if (released === undefined) {
      const build = Bun.spawnSync(
        [process.execPath, "scripts/build.ts", "--codex-out", pluginDir],
        { cwd: packageRoot, stderr: "pipe" },
      )
      if (build.exitCode !== 0) throw new Error(`build failed: ${build.stderr.toString()}`)
      // Observe the actual built entries in their real host-spawned processes. The launcher
      // logs only process ids/times, then loads the unmodified entry with its original argv.
      const launcher = join(import.meta.dir, "real-answers-process.ts")
      const definition = JSON.parse(readFileSync(manifest, "utf8"))
      definition.mcpServers.envoy.args.unshift(launcher, processLog)
      writeFileSync(manifest, JSON.stringify(definition))
      const hooks = join(pluginDir, "hooks", "hooks.json")
      const entries = JSON.parse(readFileSync(hooks, "utf8"))
      // The shipped PostToolUse command, run through the launcher: `bun <entry>` becomes
      // `bun <launcher> <log> <entry>`.
      const postToolUse = entries.hooks.PostToolUse[0].hooks[0]
      const shipped = /^bun (.+)$/.exec(postToolUse.command)
      if (shipped === null)
        throw new Error(`the shipped PostToolUse hook runs no bun entry: ${postToolUse.command}`)
      postToolUse.command = `bun "${launcher}" "${processLog}" ${shipped[1]}`
      writeFileSync(hooks, JSON.stringify(entries))
    } else {
      // Codex resolves local sources inside the marketplace. Stage the release there, rather than
      // an absolute source path its marketplace lookup does not admit; its entries stay unmodified.
      cpSync(released, pluginDir, { recursive: true })
    }
    // Codex 0.171.0 starts a plugin's MCP server beside the turn, waits at most 1 s for a server
    // that is not required (`mcp_optional_startup_grace_ms`), and sends the turn's first request
    // with the servers that have started by then. On a loaded machine the plugin's server had not,
    // so the stand-in saw no envoy_whoami to call, answered with text, and the turn ended before the
    // plugin said Envoy is off. A required server is one Codex waits for before the first request,
    // up to its startup timeout, and ends the run with its own error if the server has not
    // started by then, so every request lists the plugin's tools.
    const plugin = JSON.parse(readFileSync(manifest, "utf8"))
    plugin.mcpServers.envoy.required = true
    plugin.mcpServers.envoy.startup_timeout_sec = MCP_STARTUP_SEC
    writeFileSync(manifest, JSON.stringify(plugin))
    for (const argv of [
      ["plugin", "marketplace", "add", market],
      ["plugin", "add", "codex-envoy@legion-test"],
    ]) {
      const ran = Bun.spawnSync([binary(), ...argv], { env: environment(), stderr: "pipe" })
      if (ran.exitCode !== 0) throw new Error(`codex ${argv.join(" ")}: ${ran.stderr.toString()}`)
    }
    pluginData = join(codexHome, "plugins", "data", "codex-envoy-legion-test")
  }, 300_000)

  afterAll(() => {
    model?.stop(true)
  })

  /** Codex's environment: this test's Codex home and a home with no envoy.json, so the plugin's
   *  MCP server finds Envoy off and touches no listener. */
  function environment(): Record<string, string> {
    return {
      CODEX_HOME: codexHome,
      HOME: join(root, "home"),
      PATH: process.env["PATH"] ?? "",
      XDG_CONFIG_HOME: join(root, "home", ".config"),
      XDG_STATE_HOME: join(root, "home", ".local", "state"),
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    }
  }

  test("SessionStart records the session; a waiting message reaches the running turn at its next tool call", async () => {
    const before = requests.length
    const publication = Promise.withResolvers<void>()
    published = publication.promise
    const exec = Bun.spawn(
      [
        binary(),
        "exec",
        "--skip-git-repo-check",
        "--dangerously-bypass-hook-trust",
        "RUN: echo slept",
      ],
      { cwd: work, env: environment(), stderr: "pipe", stdout: "pipe" },
    )
    const stderr = new Response(exec.stderr).text()
    // A row that ends before its line is in lets the held call go and leaves no codex running.
    onTestFinished(() => {
      published = undefined
      publication.resolve()
      exec.kill()
    })
    // The record lands under the codex process, the hook's parent, or under a descendant where
    // `codex` is npm's Node launcher (`processRecord`). The exit is read before the record, so a
    // record the hook wrote before codex ended counts, and a codex that ended with none written
    // ends the wait at once.
    const record = await until("the SessionStart hook's session record", async () => {
      const ended = endOf(exec)
      const written = await processRecord(exec.pid)
      if (written === undefined && ended !== null)
        throw new Error(
          `codex exec ended (${ended}) before SessionStart recorded the session\n${await stderr}`,
        )
      return written
    })
    expect(record).toMatchObject({ codex_home: codexHome, cwd: work, source: "startup" })
    expect(record.transcript_path).toContain(record.session_id)
    // Once it has read that record, the plugin's MCP server removes every line waiting in the
    // session's inbox, as left by an earlier server of the session, so a line put there before
    // then never reaches the hook. It answers that Envoy is off only once that removal has ended.
    await until(
      "the plugin's answer that Envoy is off, which it gives once it has emptied the inbox",
      async () => {
        const ended = endOf(exec)
        if (ended !== null)
          throw new Error(
            `codex exec ended (${ended}) before the plugin said Envoy is off\n${await stderr}`,
          )
        return requests.slice(before).some((request) => envoyOffAnswered(request.input ?? []))
      },
    )
    const inbox = codexInboxDirectory(pluginData, record.session_id)
    const name = await putInbox(inbox, { content: "INBOX LINE FOR THE RUNNING TURN" })
    publication.resolve()
    expect(await exec.exited).toBe(0)
    expect(await takenBy(inbox, name)).toBe("hook")
    const turn = requests.slice(before)
    const carried = turn.findIndex((request) =>
      JSON.stringify(request.input).includes("INBOX LINE FOR THE RUNNING TURN"),
    )
    // The request after the tool call, not a later turn: it also carries the call's output,
    // which is the command's own and not the prompt's text.
    expect(carried).toBeGreaterThan(0)
    const outputs = (turn[carried]?.input ?? []).filter(
      (item) => item["type"] === "function_call_output",
    )
    expect(JSON.stringify(outputs)).toMatch(/exited with code 0[\s\S]*slept/)
    // The dispatch-first skill and the session note reach the model only with Dispatch on; this
    // home has none, so the record is all the session-start hook was asked for.
    expect(readFileSync(record.transcript_path ?? "", "utf8")).toContain("task_complete")
  })

  test(
    "a side question runs in an ephemeral fork with the plugin off and leaves the session's transcript alone",
    async () => {
      const files = [...new Bun.Glob("**/*.jsonl").scanSync(join(codexHome, "sessions"))]
      const recordFiles = [...new Bun.Glob("codex-sessions/*.json").scanSync(pluginData)]
      const record = await readCodexSessionRecord(join(pluginData, recordFiles[0] ?? ""))
      expect(record).toBeDefined()
      if (record === undefined) return
      const transcript = readFileSync(record.transcript_path ?? "", "utf8")
      const answerText = await askSideQuestion(
        { codexHome, env: environment(), executable: binary() },
        record.session_id,
        "BTW what is this?",
        WAIT_MS,
      )
      expect(answerText).toMatch(/^ECHO \d+$/)
      expect(readFileSync(record.transcript_path ?? "", "utf8")).toBe(transcript)
      expect([...new Bun.Glob("**/*.jsonl").scanSync(join(codexHome, "sessions"))]).toEqual(files)
      expect([...new Bun.Glob("codex-sessions/*.json").scanSync(pluginData)]).toEqual(recordFiles)
    },
    WAIT_MS * 2,
  )

  test(
    "Stop continues the turn once with the reminder and MCP tool guidance when a 25-hour ask is open",
    async () => {
      const t0 = "2026-12-01T12:00:00.000Z"
      const hour = 3600
      const dispatchToken = fixtureSecret("dsp")
      const openAsksRequests: string[] = []
      const dispatch = Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch(request) {
          const url = new URL(request.url)
          if (url.pathname === "/api/v1/asks/open") {
            openAsksRequests.push(`${url.pathname}${url.search}`)
            const sessionId = url.searchParams.get("author_session") ?? ""
            return Response.json({
              session_id: sessionId,
              as_of: t0,
              opened_since: false,
              count: 1,
              waiting_on_human: 1,
              waiting_on_agent: 0,
              asks: [
                {
                  id: "ask-codex-old",
                  ref: "/issues/LEGION-42#ask-codex-old",
                  question: "Should the Codex stop hook remind on this ask?",
                  kind: "question",
                  urgency: "med",
                  created_at: new Date(Date.parse(t0) - 25 * hour * 1000).toISOString(),
                  age_seconds: 25 * hour,
                  priority: 1,
                  priority_from: null,
                  resolved_priority: 1,
                  owner: {
                    issue: { key: "LEGION-42", title: "Turn-end stale-ask check", assignee: null },
                  },
                  human_replied: false,
                  last_reply: null,
                  waiting_on: "human",
                  waiting_on_person: "alex@example.com",
                },
              ],
            })
          }
          if (url.pathname.endsWith("/answers")) {
            return Response.json({
              session_id: "",
              since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
              total: 0,
              items: [],
            })
          }
          return new Response("not found", { status: 404 })
        },
      })
      try {
        const configHome = join(root, "stale-asks-xdg-config")
        const stateDir = join(root, "stale-asks-dispatch-state")
        mkdirSync(join(configHome, "legion"), { recursive: true })
        mkdirSync(stateDir, { recursive: true })
        writeFileSync(
          join(configHome, "legion", "envoy.json"),
          JSON.stringify({
            dispatch: { enabled: true, serverUrl: dispatch.url.origin, token: dispatchToken },
          }),
        )
        const before = requests.length
        const exec = Bun.spawn(
          [
            binary(),
            "exec",
            "--skip-git-repo-check",
            "--dangerously-bypass-hook-trust",
            "Finish this turn.",
          ],
          {
            cwd: work,
            env: {
              ...environment(),
              XDG_CONFIG_HOME: configHome,
              DISPATCH_STATE_DIR: stateDir,
            },
            stderr: "pipe",
            stdout: "pipe",
          },
        )
        expect(await exec.exited).toBe(0)
        const turn = requests.slice(before)
        // Initial reply plus the single continuation the Stop hook's block produced.
        expect(turn).toHaveLength(2)
        const continuationText = JSON.stringify(turn[1]?.input ?? [])
        expect(continuationText).toContain("Before you end this turn, check the old asks")
        expect(continuationText).toContain("1d 1h")
        expect(continuationText).toContain("ask-codex-old")
        expect(continuationText).toContain("args: [")
        // SessionStart open-asks read + Stop open-asks read; the continuation's stop
        // (stop_hook_active: true) makes no third read.
        expect(openAsksRequests).toHaveLength(2)
      } finally {
        await dispatch.stop(true)
      }
    },
    WAIT_MS * 2,
  )

  /** npm's codex entrypoint is a Node launcher. Follow only this child's descendants, never
   * search the host's processes or another test's session records. */
  async function processRecord(pid: number): Promise<CodexSessionRecord | undefined> {
    const own = await readCodexSessionRecord(codexSessionRecordFile(pluginData, pid))
    if (own !== undefined) return own
    let children: string
    try {
      children = await readFile(`/proc/${pid}/task/${pid}/children`, "utf8")
    } catch (error) {
      if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? ""))
        return undefined
      throw error
    }
    for (const child of children.trim().split(/\s+/).filter(Boolean)) {
      const record = await processRecord(Number(child))
      if (record !== undefined) return record
    }
    return undefined
  }

  // Only the reference rows relay over NATS, so only they start its server
  // (`referenceNats`): a run with neither LEGION_TEST_NATS_URL nor Docker fails these rows alone.
  describe("over NATS", () => {
    const natsUrl = referenceNats(false)

    async function realSetUp() {
      const directory = join(root, `reference-${randomUUID()}`)
      mkdirSync(directory, { recursive: true })
      let session = ""
      const routes = referenceRoutes(() => session, work, cleanup)
      const listener = Bun.serve({ port: 0, hostname: loopbackHost(), fetch: routes.respond })
      cleanup.push(async () => {
        await listener.stop(true)
      })
      const config = join(directory, "config")
      mkdirSync(join(config, "legion"), { recursive: true })
      writeFileSync(
        join(config, "legion", "envoy.json"),
        JSON.stringify({
          envoy: {
            enabled: true,
            url: listener.url.origin,
            natsUrls: [natsUrl()],
          },
          dispatch: { enabled: true, serverUrl: listener.url.origin, token: fixtureSecret("dsp") },
        }),
      )
      const env = {
        ...environment(),
        XDG_CONFIG_HOME: config,
        DISPATCH_STATE_DIR: join(directory, "dispatch-state"),
      }
      return {
        directory,
        routes,
        env,
        get session() {
          return session
        },
        bindSession(id: string) {
          session = id
        },
        start(prompt: string, resume = false) {
          const from = requests.length
          const admitted = Promise.withResolvers<void>()
          const response = respond
          respond = async (body) => {
            await admitted.promise
            return response?.(body) ?? answer(body)
          }
          cleanup.push(async () => {
            admitted.resolve()
          })
          const child = Bun.spawn(
            [
              binary(),
              "exec",
              ...(resume ? ["resume", session] : []),
              "--skip-git-repo-check",
              "--dangerously-bypass-hook-trust",
              prompt,
            ],
            { cwd: work, env, stderr: "pipe", stdout: "pipe", timeout: WAIT_MS },
          )
          const stdout = new Response(child.stdout).text()
          const stderr = new Response(child.stderr).text()
          cleanup.push(async () => {
            child.kill()
            await child.exited
          })
          return {
            from,
            async record() {
              const record = await until(
                `SessionStart record for real Codex PID ${child.pid}`,
                async () => {
                  const ended = endOf(child)
                  if (ended !== null)
                    throw new Error(
                      `Codex exited before SessionStart record (${ended})\n${await stdout}\n${await stderr}`,
                    )
                  return processRecord(child.pid)
                },
              )
              if (session !== "" && session !== record.session_id)
                throw new Error("Codex resumed another session id")
              session = record.session_id
              admitted.resolve()
              return record
            },
            async stop() {
              child.kill()
              await child.exited
            },
            async end() {
              const code = await child.exited
              const [out, err] = await Promise.all([stdout, stderr])
              if (code !== 0) throw new Error(`real Codex exited ${code}\\n${out}\\n${err}`)
            },
          }
        },
      }
    }

    async function waitingItem(session: string, messageId: string) {
      const inbox = codexInboxDirectory(pluginData, session)
      return until(`the real MCP inbox to hold ${messageId} before PostToolUse`, async () => {
        try {
          for await (const name of new Bun.Glob("waiting/*.json").scan({
            cwd: inbox,
            onlyFiles: true,
          })) {
            if ((await readFile(join(inbox, name), "utf8")).includes(messageId))
              return name.slice("waiting/".length)
          }
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error
        }
        return undefined
      })
    }

    function tool(command: string, id: string): Record<string, unknown>[] {
      return [
        {
          arguments: JSON.stringify({ cmd: command }),
          call_id: `call_${id}`,
          id: `fc_${id}`,
          name: "exec_command",
          type: "function_call",
        },
      ]
    }

    /** Starts an interactive Codex with `args` in a terminal of the row's own, binds the row's
     *  session to the session it records, and waits until its first turn has ended. `running`
     *  throws, with the screen, once Codex has exited. */
    async function terminalSession(
      setup: Awaited<ReturnType<typeof realSetUp>>,
      args: readonly string[],
    ) {
      const from = requests.length
      let screen = ""
      const terminal = new Bun.Terminal({
        cols: 110,
        rows: 32,
        data(pty, data) {
          const text = new TextDecoder().decode(data)
          screen += text
          if (text.includes("\u001b[6n")) pty.write("\u001b[1;1R")
          if (text.includes("\u001b[c")) pty.write("\u001b[?1;2c")
        },
      })
      const child = Bun.spawn([binary(), ...args], {
        cwd: work,
        env: { ...setup.env, TERM: "xterm-256color" },
        terminal,
      })
      cleanup.push(async () => {
        child.kill()
        await child.exited
        terminal.close()
      })
      const running = (): void => {
        const ended = endOf(child)
        if (ended !== null) throw new Error(`Codex TUI exited ${ended}: ${screen}`)
      }
      const record = await until("the terminal's SessionStart record", async () => {
        running()
        return processRecord(child.pid)
      })
      setup.bindSession(record.session_id)
      const transcript = record.transcript_path as string
      await until("the terminal's first task_complete", async () => {
        running()
        const text = await readFile(transcript, "utf8")
        return requests.length > from && text.includes('"task_complete"') ? true : undefined
      })
      return { child, from, running, transcript }
    }

    test("real references: same-id stopped/resume NATS barrier, PostToolUse Send and targeted issue card, then a later SessionStart list", async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const first = setup.start("Establish the real Codex session.")
      await first.record()
      await first.end()
      const recorded = recordedReferenceScenario(setup.session)
      const send = recorded?.send ?? personMessage("CODEX-RESUME-SEND")
      const card = recorded?.card ?? personMessage("CODEX-RESUME-ISSUE")
      const keep = preservedItems(setup.session)
      const items = recorded?.items ?? [
        messageItem(setup.session, send, { targeted: true }),
        messageItem(setup.session, card, { targeted: true, issue: true }),
        ...keep,
      ]
      setup.routes.items = items
      setup.routes.total = recorded?.total
      setup.routes.since = recorded?.since
      const beforeExcluded = recorded?.pending ?? new Set([send.id, card.id])
      const afterExcluded = new Set(beforeExcluded)
      afterExcluded.delete(send.id)
      afterExcluded.delete(card.id)
      setup.routes.register(send)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const sendFrame = relay.hold(send)
      const cardFrame = relay.hold(card, "steer", recorded?.cardIssue ?? true)
      const firstReply = Promise.withResolvers<Record<string, unknown>[]>()
      const secondReply = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        firstReply.resolve(answer({ input: [] }))
        secondReply.resolve(answer({ input: [] }))
      })
      let step = 0
      respond = () =>
        ++step === 1 ? firstReply.promise : step === 2 ? secondReply.promise : answer({ input: [] })
      const resumed = setup.start("Resume the held-frame reference.", true)
      const record = await resumed.record()
      expect(record.source).toBe("resume")
      const reference = await until(
        "Codex's first resumed provider payload",
        () => requests[resumed.from],
      )
      expect(relay.released).toEqual([])
      await sendFrame.release()
      await cardFrame.release()
      const sendName = await waitingItem(setup.session, send.id)
      firstReply.resolve(tool("echo first-real-tool", "reference-first"))
      const sendRequest = await until("PostToolUse Send in the next real provider payload", () =>
        requests
          .slice(resumed.from + 1)
          .find((request) =>
            providerTexts(request).some(
              (text) =>
                text.includes(send.body) &&
                text.includes("Messages delivered to this session while it worked"),
            ),
          ),
      )
      const cardName = await waitingItem(setup.session, card.id)
      secondReply.resolve(tool("echo second-real-tool", "reference-second"))
      const cardRequest = await until(
        "PostToolUse issue card in the next real provider payload",
        () =>
          requests
            .slice(resumed.from + 2)
            .find((request) =>
              providerTexts(request).some(
                (text) =>
                  text.includes(card.body) &&
                  text.includes("Messages delivered to this session while it worked"),
              ),
            ),
      )
      await resumed.end()
      const inbox = codexInboxDirectory(pluginData, setup.session)
      expect(await takenBy(inbox, sendName)).toBe("hook")
      expect(await takenBy(inbox, cardName)).toBe("hook")
      await fileContaining(record.transcript_path as string, send.body)
      await fileContaining(record.transcript_path as string, card.body)
      respond = undefined
      const later = setup.start("Later eligible SessionStart reference.", true)
      await later.record()
      await later.end()
      const after = requests[later.from]
      if (after === undefined)
        throw new Error("the later SessionStart produced no provider request")
      expectReference(
        after,
        items,
        afterExcluded,
        `Codex SessionStart after PostToolUse, provider request ${later.from + 1}`,
        { total: setup.routes.total ?? items.length },
      )
      console.log(
        `Codex same-id ${setup.session}: first SessionStart request ${resumed.from + 1}; Send PostToolUse request ${requests.indexOf(sendRequest) + 1}, taken/${sendName}; issue PostToolUse request ${requests.indexOf(cardRequest) + 1}, taken/${cardName}; later SessionStart ${later.from + 1}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      expectReference(
        reference,
        items,
        beforeExcluded,
        `Codex SessionStart provider request ${resumed.from + 1}, both NATS frames explicitly held`,
        { total: setup.routes.total ?? items.length },
      )
    })

    // A person's Send to a role the session holds, on an issue: Dispatch lists it from its
    // delivery to the session on, and the session takes it only as a card, since a message on an
    // issue is no turn of the user's own, so Dispatch is asked to accept nothing for it. The
    // SessionStart list of a resume while its frame is held leaves it out; the card reaches the
    // model through the real PostToolUse hook, whose take marker brings it into the SessionStart
    // list of a later resume. With a recording, the recorded Send to the session's role on the
    // issue.
    test("real references: a NATS Send to the session's role, taken as a PostToolUse card, stays out of a resume's SessionStart list until its take and reaches a later one", async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const first = setup.start("Establish the real Codex role holder.")
      await first.record()
      await first.end()
      const recorded = recordedReferenceScenario(setup.session)
      const role = recorded?.roleSend ?? personMessage("CODEX-ROLE-SEND")
      const keep = preservedItems(setup.session)
      const items = recorded?.items ?? [
        messageItem(setup.session, role, { targeted: true, issue: true }),
        ...keep,
      ]
      setup.routes.items = items
      setup.routes.total = recorded?.total
      setup.routes.since = recorded?.since
      const beforeExcluded = recorded?.pending ?? new Set([role.id])
      const afterExcluded = new Set(beforeExcluded)
      afterExcluded.delete(role.id)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const roleFrame = relay.hold(
        role,
        "steer",
        recorded?.roleIssue ?? ISSUE.key,
        `role:${HELD_ROLE}`,
      )
      const firstReply = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        firstReply.resolve(answer({ input: [] }))
      })
      let step = 0
      respond = () => (++step === 1 ? firstReply.promise : answer({ input: [] }))
      const resumed = setup.start("Resume with the role's Send held.", true)
      const record = await resumed.record()
      expect(record.source).toBe("resume")
      const reference = await until(
        "Codex's first resumed provider payload",
        () => requests[resumed.from],
      )
      expect(relay.released).toEqual([])
      await roleFrame.release()
      const roleName = await waitingItem(setup.session, role.id)
      firstReply.resolve(tool("echo role-card-tool", "role-card"))
      const cardRequest = await until(
        "PostToolUse role card in the next real provider payload",
        () =>
          requests
            .slice(resumed.from + 1)
            .find((request) =>
              providerTexts(request).some(
                (text) =>
                  text.includes(role.body) &&
                  text.includes("Messages delivered to this session while it worked"),
              ),
            ),
      )
      await resumed.end()
      const inbox = codexInboxDirectory(pluginData, setup.session)
      expect(await takenBy(inbox, roleName)).toBe("hook")
      await fileContaining(record.transcript_path as string, role.body)
      expect((await recordedTakes(pluginData, setup.session)).has(role.id)).toBe(true)
      // The card is the take: nothing asked Dispatch to accept the role's Send as a turn.
      expect(
        setup.routes.requests.filter((request) =>
          request.path.startsWith(`/api/v1/messages/${role.id}/deliveries/`),
        ),
        "an accept of the role's Send as the user's own turn",
      ).toEqual([])
      respond = undefined
      const later = setup.start("Later SessionStart after the role's card.", true)
      await later.record()
      await later.end()
      const after = requests[later.from]
      if (after === undefined)
        throw new Error("the later SessionStart produced no provider request")
      expectReference(
        after,
        items,
        afterExcluded,
        `Codex SessionStart after the role card's PostToolUse take, provider request ${later.from + 1}`,
        { total: setup.routes.total ?? items.length },
      )
      console.log(
        `Codex role Send ${role.id} to role:${HELD_ROLE}: first SessionStart request ${resumed.from + 1}; PostToolUse card request ${requests.indexOf(cardRequest) + 1}, taken/${roleName}; later SessionStart ${later.from + 1}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      // Deliberately last: a leak before the take must not stop the real take being exercised.
      expectReference(
        reference,
        items,
        beforeExcluded,
        `Codex SessionStart provider request ${resumed.from + 1}, the role's NATS frame held`,
        { total: setup.routes.total ?? items.length },
      )
    })

    test("real references: Codex Aside, slash-command refusal and BTW side reply survive a later SessionStart list", async () => {
      const setup = await realSetUp()
      const first = setup.start("Establish the command/Aside/BTW session.")
      const record = await first.record()
      await first.end()
      const aside = personMessage("CODEX-ASIDE-USER-TAKE")
      const command = personMessage("CODEX-COMMAND", "/usage")
      const btw = personMessage("CODEX-BTW-SIDE")
      const items = [aside, command, btw].map((message) =>
        messageItem(setup.session, message, { targeted: true }),
      )
      items.push(...preservedItems(setup.session))
      setup.routes.items = items
      setup.routes.register(aside, "aside")
      setup.routes.register(command)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const held = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        held.resolve(answer({ input: [] }))
      })
      let replied = false
      respond = () => {
        if (!replied) {
          replied = true
          return held.promise
        }
        return answer({ input: [] })
      }
      const running = setup.start("Hold the Aside running turn.", true)
      await running.record()
      await until("the running Codex provider payload", () => requests[running.from])
      await relay.hold(aside, "aside").release()
      const name = await waitingItem(setup.session, aside.id)
      held.resolve(tool("echo aside-tool", "aside"))
      await running.end()
      expect(await takenBy(codexInboxDirectory(pluginData, setup.session), name)).toBe("hook")
      await fileContaining(record.transcript_path as string, aside.body)
      // Resume and hold a real turn so its actual plugin receives the command and side question.
      const heldAgain = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        heldAgain.resolve(answer({ input: [] }))
      })
      replied = false
      respond = (body) => {
        if (JSON.stringify(body.input).includes("Hold the side-reply turn.") && !replied) {
          replied = true
          return heldAgain.promise
        }
        return answer({ input: [] })
      }
      const sideTurn = setup.start("Hold the side-reply turn.", true)
      await sideTurn.record()
      await until("the side-reply parent request", () => requests[sideTurn.from])
      await relay.hold(command).release()
      await until("Codex's real final command refusal", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${command.id}/reply`) &&
            request.body["command_outcome"] === "refused",
        ),
      )
      await relay.hold(btw, "btw").release()
      await until("Codex's actual BTW answer posted", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${btw.id}/reply`) &&
            typeof request.body["body"] === "string",
        ),
      )
      heldAgain.resolve(answer({ input: [] }))
      await sideTurn.end()
      respond = undefined
      const later = setup.start("Read the later command/Aside/BTW list.", true)
      await later.record()
      await later.end()
      expectReference(
        requests[later.from] as ModelRequest,
        items,
        new Set(),
        `Codex later SessionStart ${later.from + 1}, actual Aside/command/BTW paths`,
      )
    })

    test("real references: Codex idle queue and end-turn sweep require actual transcript user takes before the later SessionStart list", async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const { child, from, transcript } = await terminalSession(setup, [
        "--no-alt-screen",
        "--dangerously-bypass-hook-trust",
        "--dangerously-bypass-approvals-and-sandbox",
        "Establish the idle queue terminal.",
      ])
      const idle = personMessage("CODEX-IDLE-QUEUE")
      const swept = personMessage("CODEX-END-TURN-SWEEP")
      const items = [idle, swept].map((message) =>
        messageItem(setup.session, message, { targeted: true }),
      )
      items.push(...preservedItems(setup.session))
      setup.routes.items = items
      setup.routes.register(idle)
      setup.routes.register(swept)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const idleReply = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        idleReply.resolve(answer({ input: [] }))
      })
      let held = false
      respond = (body) => {
        if (!held && providerTexts(body).some((text) => text.includes(idle.body))) {
          held = true
          return idleReply.promise
        }
        return answer({ input: [] })
      }
      await relay.hold(idle).release()
      const idleRequest = await until("the idle codex queue user's real provider payload", () =>
        requests
          .slice(from + 1)
          .find((request) => providerTexts(request).some((text) => text.includes(idle.body))),
      )
      await until("the idle queue's actual UserMessage take in the transcript", async () =>
        (await readFile(transcript, "utf8"))
          .split("\n")
          .flatMap((line) => readLine(line))
          .find((event) => event.kind === "user" && event.text.includes(idle.body)),
      )
      await relay.hold(swept).release()
      const sweptName = await waitingItem(setup.session, swept.id)
      idleReply.resolve(answer({ input: [] })) // No tool call: only turnEnded's sweep can take this inbox file.
      const sweptRequest = await until("the swept queue user's real provider payload", () =>
        requests
          .slice(requests.indexOf(idleRequest) + 1)
          .find((request) => providerTexts(request).some((text) => text.includes(swept.body))),
      )
      await until("the end-turn queue's actual UserMessage take in the transcript", async () =>
        (await readFile(transcript, "utf8"))
          .split("\n")
          .flatMap((line) => readLine(line))
          .find((event) => event.kind === "user" && event.text.includes(swept.body)),
      )
      expect(await takenBy(codexInboxDirectory(pluginData, setup.session), sweptName)).toBe(
        "server",
      )
      // The real follower polls every 500 ms. Seeing the native user row here can precede its
      // poll; do not kill that writer before it has observed and persisted both actual takes.
      await until(
        "the real transcript follower's durable idle and sweep take records",
        async () => {
          const taken = await readTakenMessages(
            pluginData,
            setup.session,
            new Set([idle.id, swept.id]),
          )
          return taken.has(idle.id) && taken.has(swept.id) ? true : undefined
        },
      )
      child.kill()
      await child.exited
      respond = undefined
      const later = setup.start("Read the queue takes through SessionStart.", true)
      await later.record()
      await later.end()
      expectReference(
        requests[later.from] as ModelRequest,
        items,
        new Set(),
        `Codex later SessionStart ${later.from + 1}, idle queue and end-turn sweep`,
      )
      console.log(
        `Codex ${setup.session}: idle queue actual UserMessage -> provider ${requests.indexOf(idleRequest) + 1}; end-turn sweep queued/${sweptName} -> actual UserMessage -> provider ${requests.indexOf(sweptRequest) + 1}; later SessionStart ${later.from + 1}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
    })

    // An interactive `codex --no-daemon` that waits between turns until an Envoy message wakes it.
    // The message comes once Codex's `thread_unload_delay_secs`, 60 s by default, has passed, and
    // once the rollout has been copied and removed from its path while Codex still appends to the
    // file it opened.
    test("real references: an idle codex --no-daemon terminal whose rollout left its path takes an Envoy message as a new turn after more than 60 s idle", async () => {
      const setup = await realSetUp()
      const { from, running, transcript } = await terminalSession(setup, [
        "--no-daemon",
        "-m",
        "standin-model",
        "-c",
        "check_for_update_on_startup=false",
        "-c",
        `projects."${work}".trust_level="trusted"`,
        "--dangerously-bypass-hook-trust",
        "--dangerously-bypass-approvals-and-sandbox",
        "-C",
        work,
        "Establish the idle terminal.",
      ])
      const idleFrom = Date.now()
      await span(UNLOAD_IDLE_MS, "the terminal idles past Codex's 60 s thread unload delay")
      cpSync(transcript, join(setup.directory, "moved-rollout.jsonl"))
      rmSync(transcript)
      const body = `CODEX-IDLE-${randomUUID()}`
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.send(body)
      const sentAt = Date.now()
      const woke = await until("the idle terminal's turn with the Envoy message", () => {
        running()
        return requests
          .slice(from + 1)
          .find((request) => providerTexts(request).some((text) => text.includes(body)))
      })
      console.log(
        `Codex --no-daemon ${setup.session}: idle ${((sentAt - idleFrom) / 1000).toFixed(1)} s, rollout copied and removed; Envoy message -> provider ${requests.indexOf(woke) + 1} ${((Date.now() - sentAt) / 1000).toFixed(1)} s later`,
      )
    })

    test("real references: Codex preserves old-server message items and only final command marks bypass an absent take", async () => {
      const setup = await realSetUp()
      const first = setup.start("Establish the old-server compatibility session.")
      await first.record()
      await first.end()
      const untaken = personMessage("CODEX-OLD-SERVER-UNTAKEN")
      const unknown = personMessage("CODEX-NOT-KNOWN", "/not-known")
      const items = [
        messageItem(setup.session, untaken, { targeted: true }),
        messageItem(setup.session, unknown, { targeted: true, command: "not_known" }),
        ...(["ran", "refused", "not_sent"] as const).map((command) =>
          messageItem(setup.session, personMessage(command, `/${command}`), {
            targeted: true,
            command,
          }),
        ),
        ...preservedItems(setup.session),
      ]
      setup.routes.items = items
      const current = setup.start("Read the command marks before any take.", true)
      await current.record()
      await current.end()
      setup.routes.items = items.map(({ targeted: _targeted, ...item }) => item)
      const old = setup.start("Read an old server response without targeted.", true)
      await old.record()
      await old.end()
      expectReference(
        requests[old.from] as ModelRequest,
        setup.routes.items,
        new Set(),
        `Codex old-response SessionStart ${old.from + 1}`,
      )
      const cut = new Date().toISOString()
      const cap = items.find((item) => item.kind === "comment")
      if (cap === undefined)
        throw new Error("the preserved fixture has no comment for its cap boundary")
      const cutItems = [
        ...items,
        ...Array.from({ length: 30 }, (_, index) => ({
          ...cap,
          id: `codex-cap-${index}`,
          text: `CAP-${index} ${"unchanged words ".repeat(40)}`,
        })),
      ]
      setup.routes.items = cutItems
      setup.routes.total = cutItems.length + 3
      setup.routes.asOf = cut
      const atCut = setup.start("Read the fixed-cut capped reference.", true)
      await atCut.record()
      await atCut.end()
      expectReference(
        requests[atCut.from] as ModelRequest,
        cutItems,
        new Set([untaken.id, unknown.id]),
        `Codex cut/cap SessionStart ${atCut.from + 1}`,
        { now: Date.parse(cut), asOf: cut, total: setup.routes.total },
      )
      expectReference(
        requests[current.from] as ModelRequest,
        items,
        new Set([untaken.id, unknown.id]),
        `Codex command-mark SessionStart ${current.from + 1}`,
      )
    })

    test("real references: Codex resume excludes a Send really received into the preceding turn's inbox but never taken", async () => {
      const setup = await realSetUp()
      const held = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        held.resolve(answer({ input: [] }))
      })
      respond = () => held.promise
      const running = setup.start("Hold the turn before any tool or final reply.")
      const record = await running.record()
      await until("the real running provider request", () => requests[running.from])
      const send = personMessage("CODEX-DELIVERED-UNTaken")
      const items = [
        messageItem(setup.session, send, { targeted: true }),
        ...preservedItems(setup.session),
      ]
      setup.routes.items = items
      setup.routes.register(send)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      const name = await waitingItem(setup.session, send.id)
      const events = (await readFile(record.transcript_path as string, "utf8"))
        .split("\n")
        .flatMap((line) => readLine(line))
      expect(
        events.filter((event) => event.kind === "user" && event.text.includes(send.body)),
      ).toEqual([])
      await running.stop()
      held.resolve(answer({ input: [] }))
      respond = undefined
      const resumed = setup.start("Resume after the delivered-but-untaken Send.", true)
      await resumed.record()
      await resumed.end()
      console.log(
        `Codex ${setup.session}: real NATS Send ${send.id} observed in waiting/${name}; no transcript user take before stop; resumed SessionStart provider ${resumed.from + 1}`,
      )
      expectReference(
        requests[resumed.from] as ModelRequest,
        items,
        new Set([send.id]),
        `Codex delivered-but-untaken SessionStart ${resumed.from + 1}`,
      )
    })

    test("real references: actual Codex PostToolUse hook and MCP writer overlap across an old-format turns rewrite; a fresh reader retains both takes", async () => {
      const setup = await realSetUp()
      const first = setup.start("Establish the concurrent-writer session.")
      await first.record()
      await first.end()
      const hookMessage = personMessage("CONCURRENT-HOOK-TAKE")
      const serverMessage = personMessage(
        "CONCURRENT-MCP-TAKE",
        `/usage CONCURRENT-${randomUUID()}`,
      )
      const items = [
        messageItem(setup.session, hookMessage, { targeted: true }),
        // Hold this outcome fixed: only the server's own take marker can admit the command.
        messageItem(setup.session, serverMessage, { targeted: true, command: "not_known" }),
        ...preservedItems(setup.session),
      ]
      setup.routes.items = items
      setup.routes.register(hookMessage)
      setup.routes.register(serverMessage)
      const modelReply = Promise.withResolvers<Record<string, unknown>[]>()
      const afterTool = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        modelReply.resolve(answer({ input: [] }))
        afterTool.resolve(answer({ input: [] }))
      })
      let step = 0
      respond = () =>
        ++step === 1 ? modelReply.promise : step === 2 ? afterTool.promise : answer({ input: [] })
      const running = setup.start("Hold the two real writer transactions.", true)
      const record = await running.record()
      const before = await until(
        "the concurrent-writer parent request",
        () => requests[running.from],
      )
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(hookMessage).release()
      const inboxName = await waitingItem(setup.session, hookMessage.id)
      const releaseAccept = setup.routes.holdAccept(serverMessage.id)
      await relay.hold(serverMessage).release()
      await until("the MCP writer's accept after its first turns snapshot write", () =>
        setup.routes.requests.find((request) =>
          request.path.endsWith(`/messages/${serverMessage.id}/deliveries/1/accept`),
        ),
      )
      const turns = userTurnStateFile(pluginData, setup.session)
      const serverBegin = fileTimes(turns)
      const original = JSON.parse(await readFile(turns, "utf8"))
      expect(original.handled).toContain(`${serverMessage.id}#1`)
      modelReply.resolve(tool("echo actual-concurrent-hook", "concurrent-hook"))
      await until("the real PostToolUse hook's output in the next provider request", () =>
        requests
          .slice(running.from + 1)
          .find((body) =>
            providerTexts(body).some(
              (text) =>
                text.includes(hookMessage.body) &&
                text.includes("Messages delivered to this session while it worked"),
            ),
          ),
      )
      const markers = takenMessagesDirectory(pluginData, setup.session)
      await until("the actual PostToolUse hook's durable take", async () =>
        (await recordedTakes(pluginData, setup.session)).has(hookMessage.id) ? true : undefined,
      )
      expect(await takenBy(codexInboxDirectory(pluginData, setup.session), inboxName)).toBe("hook")
      await fileContaining(record.transcript_path as string, hookMessage.body)
      const hookBegin = fileTimes(
        join(codexInboxDirectory(pluginData, setup.session), "taken", inboxName),
      )
      const hookEnd = fileTimes(join(markers, takenMarkerName(hookMessage.id)))
      releaseAccept()
      await until("the MCP writer's actual final command refusal", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${serverMessage.id}/reply`) &&
            request.body["command_outcome"] === "refused",
        ),
      )
      await until("the MCP writer's durable take after its turns snapshot rewrite", async () =>
        (await recordedTakes(pluginData, setup.session)).has(serverMessage.id) ? true : undefined,
      )
      const rewrite = fileTimes(turns)
      const serverEnd = fileTimes(join(markers, takenMarkerName(serverMessage.id)))
      const oldFormat = JSON.parse(await readFile(turns, "utf8"))
      expect(Object.keys(oldFormat).sort()).toEqual(["commands", "handled", "rows"])
      expect(oldFormat.commands).toContainEqual([`${serverMessage.id}#1`, "started"])
      expect(oldFormat.rows).toEqual([])
      expect(serverBegin.mtimeNs < hookBegin.ctimeNs).toBe(true)
      expect(hookBegin.ctimeNs <= hookEnd.mtimeNs).toBe(true)
      expect(hookEnd.mtimeNs < rewrite.mtimeNs).toBe(true)
      expect(rewrite.mtimeNs <= serverEnd.mtimeNs).toBe(true)
      const processes = readFileSync(processLog, "utf8")
        .trim()
        .split("\n")
        .map(
          (line) =>
            JSON.parse(line) as {
              readonly event: string
              readonly pid: number
              readonly entry: string
            },
        )
      const hookProcess = processes.findLast(
        (event) => event.event === "started" && event.entry.endsWith("/codex-tool-hook.js"),
      )
      const serverProcess = processes.findLast(
        (event) => event.event === "started" && event.entry.endsWith("/envoy-channel.js"),
      )
      expect(hookProcess).toBeDefined()
      expect(serverProcess).toBeDefined()
      expect(hookProcess?.pid).not.toBe(serverProcess?.pid)
      expect(
        processes.some((event) => event.pid === serverProcess?.pid && event.event === "exited"),
      ).toBe(false)
      afterTool.resolve(answer({ input: [] }))
      await running.end()
      respond = undefined
      const later = setup.start("A fresh reader after the overlapping real writes.", true)
      await later.record()
      await later.end()
      expectReference(
        requests[later.from] as ModelRequest,
        items,
        new Set(),
        "fresh hook after both writes",
      )
      expectReference(
        before,
        items,
        new Set([hookMessage.id, serverMessage.id]),
        "before both real writes",
      )
      const order = [serverBegin, hookBegin, hookEnd, rewrite, serverEnd].map((stamp) => ({
        path: stamp.path,
        mtimeNs: String(stamp.mtimeNs),
        ctimeNs: String(stamp.ctimeNs),
      }))
      recordReferenceEvidence("codex", {
        kind: "overlapping-real-writers",
        session: setup.session,
        hookProcess,
        serverProcess,
        order,
        oldFormat,
      })
      console.log(
        `real writers ${setup.session}: hook PID ${hookProcess?.pid}, MCP PID ${serverProcess?.pid}; MCP snapshot < hook inbox reservation <= hook marker < main-format snapshot rewrite <= MCP marker; ${JSON.stringify(order)}; fresh SessionStart provider ${later.from + 1}`,
      )
    })

    test("real references: Codex real take survives 74h in fresh and cached old-cut hook lists, then production cleanup after 32 untouched days removes only its reference", async () => {
      const setup = await realSetUp()
      const held = Promise.withResolvers<Record<string, unknown>[]>()
      cleanup.push(async () => {
        held.resolve(answer({ input: [] }))
      })
      let firstReply = true
      respond = () => {
        if (firstReply) {
          firstReply = false
          return held.promise
        }
        return answer({ input: [] })
      }
      const running = setup.start("Hold a real turn for the retention take.")
      const record = await running.record()
      await until("the actual retention parent request", () => requests[running.from])
      const send = personMessage("CODEX-RETENTION-REAL-TAKE")
      const items = [
        messageItem(setup.session, send, { targeted: true }),
        ...preservedItems(setup.session),
      ]
      setup.routes.register(send)
      setup.routes.items = items
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      const inbox = await waitingItem(setup.session, send.id)
      held.resolve(tool("echo real-retention-take", "retention"))
      await running.end()
      expect(await takenBy(codexInboxDirectory(pluginData, setup.session), inbox)).toBe("hook")
      await fileContaining(record.transcript_path as string, send.body)
      expect((await recordedTakes(pluginData, setup.session)).has(send.id)).toBe(true)
      respond = undefined
      await exerciseRealTakeRetention({
        host: "codex",
        session: setup.session,
        pluginData,
        env: setup.env,
        routes: setup.routes,
        items,
        takenId: send.id,
        async read(label) {
          const reader = setup.start(label, true)
          await reader.record()
          await reader.end()
          return requests[reader.from] as ModelRequest
        },
        async sweep(label, gone) {
          const gate = Promise.withResolvers<Record<string, unknown>[]>()
          cleanup.push(async () => {
            gate.resolve(answer({ input: [] }))
          })
          respond = () => gate.promise
          const from = requests.length
          const child = Bun.spawn(
            [binary(), "exec", "--skip-git-repo-check", "--dangerously-bypass-hook-trust", label],
            { cwd: work, env: setup.env, stdout: "pipe", stderr: "pipe", timeout: WAIT_MS },
          )
          const stdout = new Response(child.stdout).text()
          const stderr = new Response(child.stderr).text()
          cleanup.push(async () => {
            child.kill()
            await child.exited
          })
          await until("the separate Codex cleanup session's provider request", async () => {
            const ended = endOf(child)
            if (ended !== null)
              throw new Error(`cleanup session exited ${ended}\n${await stdout}\n${await stderr}`)
            return requests[from]
          })
          await until(`production cleanup to remove ${gone}`, async () =>
            (await pathPresent(gone)) ? undefined : true,
          )
          gate.resolve(answer({ input: [] }))
          const exit = await child.exited
          if (exit !== 0)
            throw new Error(`cleanup Codex exited ${exit}\n${await stdout}\n${await stderr}`)
          respond = undefined
        },
      })
    })

    test.skipIf(process.env["LEGION_TEST_CODEX_PLUGIN_DIR"] === undefined)(
      "real references: a released Codex reader ignores targeted metadata and preserves the same field-absent response",
      async () => {
        const setup = await realSetUp()
        const first = setup.start("Establish the released-reader session.")
        await first.record()
        await first.end()
        const recorded = recordedReferenceScenario(setup.session)
        const send = personMessage("RELEASED-CODEX-SEND")
        const card = personMessage("RELEASED-CODEX-ISSUE")
        const items = recorded?.items ?? [
          messageItem(setup.session, send, { targeted: true }),
          messageItem(setup.session, card, { targeted: true, issue: true }),
          ...preservedItems(setup.session),
        ]
        setup.routes.items = items
        setup.routes.total = recorded?.total
        setup.routes.since = recorded?.since
        const flagged = setup.start("Read the new metadata with released Codex.", true)
        await flagged.record()
        await flagged.end()
        expectReference(
          requests[flagged.from] as ModelRequest,
          items,
          new Set(),
          `released Codex metadata-present request ${flagged.from + 1}`,
          { total: setup.routes.total ?? items.length },
        )
        setup.routes.items =
          recorded?.mainItems ?? items.map(({ targeted: _targeted, ...item }) => item)
        const absent = setup.start("Read the field-absent response with released Codex.", true)
        await absent.record()
        await absent.end()
        expectReference(
          requests[absent.from] as ModelRequest,
          setup.routes.items,
          new Set(),
          `released Codex metadata-absent request ${absent.from + 1}`,
          { total: setup.routes.total ?? items.length },
        )
        // A reader released before the field renders the head route's response as it renders
        // the response at main for the same rows.
        expect(
          newestReference(requests[absent.from] as ModelRequest),
          "released Codex: the response at main's list",
        ).toBe(newestReference(requests[flagged.from] as ModelRequest))
      },
    )
  })

  /** The release of the plugin installed, and the steps that install the one after it. */
  function nextRelease() {
    const base = join(codexHome, "plugins", "cache", "legion-test", "codex-envoy")
    const source = join(root, "market", "plugins", "codex-envoy")
    const manifests = [join(source, ".codex-plugin", "plugin.json"), join(source, "package.json")]
    const running = String(JSON.parse(readFileSync(manifests[0] ?? "", "utf8")).version)
    const next = `${Number(running.split(".")[0]) + 1}.0.0`
    return {
      base,
      next,
      old: join(base, running),
      oldHook: join(base, running, "dist", "codex-tool-hook.js"),
      newHook: join(base, next, "dist", "codex-tool-hook.js"),
      /** Gives the marketplace's copy the next version. */
      bump() {
        for (const manifest of manifests) {
          const definition = JSON.parse(readFileSync(manifest, "utf8"))
          definition.version = next
          writeFileSync(manifest, JSON.stringify(definition))
        }
      },
      /** Installs the marketplace's copy, as `codex plugin add` installs every release after the
       *  first. */
      add() {
        const added = Bun.spawnSync([binary(), "plugin", "add", "codex-envoy@legion-test"], {
          env: environment(),
          stderr: "pipe",
        })
        expect(added.exitCode, added.stderr.toString()).toBe(0)
        expect(existsSync(join(base, next, "dist", "codex-tool-hook.js"))).toBe(true)
      },
    }
  }

  /** A hook as Codex's app server lists it (`HookMetadata` in its protocol). */
  interface ListedHook {
    readonly key: string
    readonly pluginId: string | null
    readonly currentHash: string
    readonly trustStatus: string
  }

  /** `codex app-server` on stdio, the API Codex's own clients (its TUI among them) list and
   *  approve hooks and run a session's turns through: one JSON message a line, each answer under
   *  its request's id, notifications in between. */
  interface AppServer {
    readonly pid: number
    readonly notifications: readonly Record<string, unknown>[]
    call(method: string, params: Record<string, unknown>): Promise<Record<string, unknown>>
    close(): Promise<void>
  }

  async function appServer(): Promise<AppServer> {
    const child = Bun.spawn([binary(), "app-server"], {
      cwd: work,
      env: environment(),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const stderr = new Response(child.stderr).text()
    const answers = new Map<number, Record<string, unknown>>()
    const notifications: Record<string, unknown>[] = []
    let ended = false
    const reading = (async () => {
      const decoder = new TextDecoder()
      let buffered = ""
      for await (const chunk of child.stdout) {
        buffered += decoder.decode(chunk, { stream: true })
        const lines = buffered.split("\n")
        buffered = lines.pop() ?? ""
        for (const line of lines.filter((text) => text.trim() !== "")) {
          const message = JSON.parse(line) as Record<string, unknown>
          if (typeof message["method"] === "string") notifications.push(message)
          else answers.set(Number(message["id"]), message)
        }
      }
      ended = true
    })()
    const send = (message: Record<string, unknown>) => {
      child.stdin.write(`${JSON.stringify(message)}\n`)
      child.stdin.flush()
    }
    let lastId = 0
    let closed: Promise<void> | undefined
    const server: AppServer = {
      pid: child.pid,
      notifications,
      async call(method, params) {
        const id = ++lastId
        send({ id, method, params })
        const answer = await until(`codex app-server's answer to ${method}`, async () => {
          // A request of the server's own (an id beside its method) would wait for an answer.
          const asked = notifications.find((message) => "id" in message)
          if (asked !== undefined)
            throw new Error(
              `codex app-server asked ${asked["method"]}, which this test never answers`,
            )
          if (ended && !answers.has(id))
            throw new Error(`codex app-server ended before it answered ${method}: ${await stderr}`)
          return answers.get(id)
        })
        if (answer["error"] !== undefined)
          throw new Error(`codex app-server refused ${method}: ${JSON.stringify(answer["error"])}`)
        return answer["result"] as Record<string, unknown>
      },
      close() {
        closed ??= (async () => {
          child.stdin.end()
          child.kill()
          await child.exited
          await reading
        })()
        return closed
      },
    }
    onTestFinished(() => server.close())
    await server.call("initialize", {
      clientInfo: { name: "codex-real-test", title: null, version: "0.0.0" },
    })
    send({ method: "initialized" })
    return server
  }

  /**
   * Approves the plugin's hooks as a person does in Codex's TUI (`hooks_rpc.rs`): lists them
   * through Codex's app server, and writes back the current hash of each one that awaits review as
   * its `trusted_hash`. Codex's config writer (`config_manager_service.rs`) stores the two halves
   * of that hash in config.toml under the hook's key, `<plugin>:hooks/hooks.json:<event>:<group>:
   * <handler>`, which names no version: `trusted_hash`, of the hook's declaration, and
   * `trusted_content_hash`, of every file under the installed version's directory. A session reads
   * both when it starts, and before each run of a hook hashes the directory the hook comes from
   * and compares (`plugin_trust.rs`). Through `session`, the app server that runs a session, the
   * write reaches that session too, as an approval in the TUI's own hooks browser does. Answers
   * the keys, how many awaited review, and the content hash now approved.
   */
  async function approveHooks(
    session?: AppServer,
  ): Promise<{ keys: string[]; reviewed: number; content: string }> {
    const server = session ?? (await appServer())
    try {
      const listed = async () => {
        const result = await server.call("hooks/list", { cwds: [work] })
        const [entry] = result["data"] as { hooks: ListedHook[] }[]
        return (entry?.hooks ?? []).filter((hook) => hook.pluginId === "codex-envoy@legion-test")
      }
      const review = (await listed()).filter((hook) =>
        ["untrusted", "modified"].includes(hook.trustStatus),
      )
      if (review.length > 0) {
        await server.call("config/batchWrite", {
          edits: [
            {
              keyPath: "hooks.state",
              mergeStrategy: "upsert",
              value: Object.fromEntries(
                review.map((hook) => [hook.key, { trusted_hash: hook.currentHash }]),
              ),
            },
          ],
          reloadUserConfig: true,
        })
      }
      // The six handlers of hooks.json, each approved for the files of the version installed.
      const approved = await listed()
      expect(approved.map((hook) => hook.trustStatus)).toEqual(Array(6).fill("trusted"))
      const [content = "", ...others] = new Set(
        approved.map((hook) => hook.currentHash.split("/")[1]),
      )
      expect(others).toEqual([])
      const config = readFileSync(join(codexHome, "config.toml"), "utf8")
      expect(config.split(`trusted_content_hash = "${content}"`)).toHaveLength(7)
      return { keys: approved.map((hook) => hook.key), reviewed: review.length, content }
    } finally {
      if (session === undefined) await server.close()
    }
  }

  /**
   * Starts a `codex exec` session, installs a newer version of the plugin `installs` times while
   * the session's turn waits, then puts a line in the session's inbox, which the turn's PostToolUse
   * hook takes from the version the session started on. `approval` names how Codex trusts the
   * hooks: `bypassed`, by the command line's `--dangerously-bypass-hook-trust`; `installed`, by an
   * approval of the version installed, written before the session starts; `both`, by that approval
   * and then the newer version's, written before the session's tool call.
   */
  async function keepsItsVersion(installs: number, approval: "bypassed" | "installed" | "both") {
    const release = nextRelease()
    expect(existsSync(release.oldHook)).toBe(true)
    const installed = contents(release.old)
    const first = approval === "bypassed" ? undefined : await approveHooks()
    const before = requests.length
    const publication = Promise.withResolvers<void>()
    published = publication.promise
    const trust = approval === "bypassed" ? ["--dangerously-bypass-hook-trust"] : []
    const exec = Bun.spawn(
      [binary(), "exec", "--skip-git-repo-check", ...trust, "RUN: echo kept"],
      { cwd: work, env: environment(), stderr: "pipe", stdout: "pipe" },
    )
    const stderr = new Response(exec.stderr).text()
    onTestFinished(() => {
      published = undefined
      publication.resolve()
      exec.kill()
    })
    const record = await until("the SessionStart hook's session record", async () => {
      const ended = exec.exitCode ?? exec.signalCode
      const written = await processRecord(exec.pid)
      if (written === undefined && ended !== null)
        throw new Error(
          `codex exec ended (${ended}) before SessionStart recorded the session: ${await stderr}`,
        )
      return written
    })
    await until("the plugin's answer that Envoy is off", async () => {
      const ended = exec.exitCode ?? exec.signalCode
      if (ended !== null)
        throw new Error(
          `codex exec ended (${ended}) before the plugin said Envoy is off: ${await stderr}`,
        )
      return requests.slice(before).some((request) => envoyOffAnswered(request.input ?? []))
    })
    // The turn waits for the stand-in's call of its command. Meanwhile a person installs the next
    // release.
    release.bump()
    for (let install = 1; install <= installs; install++) {
      release.add()
      // The session runs its hooks from the version it started on, which Codex's install of a
      // newer one removes with every other older version unless the plugin holds it.
      if (install === 1) expect(existsSync(release.oldHook)).toBe(true)
    }
    if (installs > 1) {
      // The session's sweep moves the held version back, then removes the rest of what Codex moved
      // aside. A session that ends in between leaves that rest there for good, as a later sweep
      // looks only for copies a session holds, so the turn goes on once both are done.
      await until(
        "the held version back where the session runs its hooks from, and Codex's moved-aside copy gone",
        () => existsSync(release.oldHook) && readdirSync(dirname(release.base)).length === 1,
      )
    }
    if (approval === "both" && first !== undefined) {
      // Under the same keys, so config.toml no longer holds the approval the session started with.
      const newer = await approveHooks()
      expect(newer.reviewed).toBe(6)
      expect(newer.keys).toEqual(first.keys)
      expect(newer.content).not.toBe(first.content)
      expect(readFileSync(join(codexHome, "config.toml"), "utf8")).not.toContain(first.content)
    }
    const inbox = codexInboxDirectory(pluginData, record.session_id)
    const name = await putInbox(inbox, { content: "INBOX LINE AFTER AN INSTALL" })
    // The held version is byte for byte what Codex installed, so what the session's approval of it
    // names: the hold took write bits only, which Codex's hash leaves out. Read while the session
    // runs: the sweep its MCP server leaves behind removes it once its codex process exits.
    expect(contents(release.old)).toEqual(installed)
    publication.resolve()
    expect(await exec.exited).toBe(0)
    expect(await takenBy(inbox, name)).toBe("hook")
    const carried = requests
      .slice(before)
      .findIndex((request) => JSON.stringify(request.input).includes("INBOX LINE AFTER AN INSTALL"))
    expect(carried).toBeGreaterThan(0)
    // Once no session runs the older version, it goes, as Codex's install meant it to go: the
    // sweep the ended session's MCP server left behind removes it once its codex process exits,
    // before any other session starts.
    await until(
      "the sweep the ended session's server left behind to let the older version go",
      () => !existsSync(release.old),
    )
    // The next session starts on the newer version and leaves nothing behind.
    const swept = Promise.withResolvers<void>()
    published = swept.promise
    const after = Bun.spawn(
      [
        binary(),
        "exec",
        "--skip-git-repo-check",
        "--dangerously-bypass-hook-trust",
        "RUN: echo after",
      ],
      { cwd: work, env: environment(), stderr: "pipe", stdout: "pipe" },
    )
    onTestFinished(() => {
      swept.resolve()
      after.kill()
    })
    swept.resolve()
    expect(await after.exited).toBe(0)
    expect(existsSync(release.newHook)).toBe(true)
    // Nothing is left of where Codex moved the plugin's directory aside.
    expect(readdirSync(dirname(release.base)).sort()).toEqual(["codex-envoy"])
  }

  // The file's last rows each install a newer version of the plugin over the one installed, which
  // a row after them would run instead. The second installs it twice: Codex moves the plugin's
  // directory aside to install a version it has installed, the held version with it, and the
  // session's MCP server moves that one back at its next sweep. So the second case waits for the
  // move-back before the session's tool call: a reinstall of the installed version leaves the old
  // path missing for up to one 15 s sweep, and only a change in Codex could close that gap.
  test.each([
    ["an install of a newer version", 1],
    [
      "an install of a newer version, then a second one, which moves the plugin's directory aside,",
      2,
    ],
  ] as const)(
    "%s while a session runs keeps the version its hooks run from, until the session ends",
    (_change, installs) => keepsItsVersion(installs, "bypassed"),
  )

  // These run without the command line's bypass of hook trust, so before the hook runs Codex
  // hashes the held directory and compares the hash with the approval the session read at its
  // start: the hold must keep the directory byte for byte as approved. The second approves the
  // newer version too, under the same keys, as a person approves it for their new sessions, so
  // config.toml then holds the newer version's approval only. A Codex before 0.164.0 approves no
  // plugin's files, and they skip there (`contentTrust`).
  test.skipIf(!contentTrust).each([
    ["an install of a newer version, with the version installed approved,", "installed"],
    [
      "an install of a newer version, with the version installed approved and then the newer one,",
      "both",
    ],
  ] as const)(
    "%s while a session runs keeps the version its hooks run from, until the session ends",
    (_change, approval) => keepsItsVersion(1, approval),
  )

  // A session's next turn after the install, in a session Codex's app server runs, as its TUI
  // does. Codex picks a session's plugins again at the start of each turn, and where another
  // process installed a newer version it runs the turn's hooks from that version's directory, not
  // from the one the session started on and the plugin holds (`activate_plugin_selection` in
  // Codex's core/src/session/plugin_selection.rs, once `LoadedPluginsCache::get` finds the active
  // version changed). It checks them against the approval the session read at its start, and
  // reads config.toml again only when its own app server writes it. So the first two rows document
  // a defect of Codex, not of the plugin: they assert the refusal Codex gives, and a Codex that
  // fixes it fails them. The third, which approves through the session's own app server, is their
  // control: there the same turn's hook takes the line. A Codex before 0.164.0 checks no plugin's
  // files, so it refuses nothing here, and the rows skip there (`contentTrust`).
  test.skipIf(!contentTrust).each([
    ["with no newer approval, Codex refuses its hook (a Codex defect)", "none"],
    [
      "with the newer one approved in a new session, Codex refuses its hook (a Codex defect)",
      "elsewhere",
    ],
    ["with the newer one approved in the session itself, its hook runs", "session"],
  ] as const)(
    "a session's next turn after an install of a newer version runs its hooks from the newer version: %s",
    async (_outcome, approval) => {
      const release = nextRelease()
      await approveHooks()
      const server = await appServer()
      const started = await server.call("thread/start", { cwd: work })
      const threadId = String((started["thread"] as Record<string, unknown>)["id"])
      const params = (message: Record<string, unknown>) =>
        (message["params"] ?? {}) as Record<string, unknown>
      const turn = async (text: string) => {
        const from = requests.length
        const result = await server.call("turn/start", {
          threadId,
          input: [{ type: "text", text, textElements: [] }],
        })
        const id = String((result["turn"] as Record<string, unknown>)["id"])
        const completed = () =>
          server.notifications.find(
            (message) =>
              message["method"] === "turn/completed" &&
              (params(message)["turn"] as Record<string, unknown>)["id"] === id,
          )
        return { from, id, completed, ended: () => until(`the end of turn ${id}`, completed) }
      }
      const opening = await turn("Open the session.")
      await opening.ended()
      // An app server runs many sessions, so each has a record of its own under the server's.
      const record = await until("the SessionStart hook's session record", () =>
        readCodexSessionRecord(sharedCodexRecordFile(pluginData, server.pid, threadId)),
      )
      release.bump()
      release.add()
      expect(existsSync(release.oldHook)).toBe(true)
      if (approval !== "none") {
        const newer = await approveHooks(approval === "session" ? server : undefined)
        expect(newer.reviewed).toBe(6)
      }
      const publication = Promise.withResolvers<void>()
      published = publication.promise
      onTestFinished(() => {
        published = undefined
        publication.resolve()
      })
      const next = await turn("RUN: echo next turn")
      await until("the plugin's answer that Envoy is off", () => {
        if (next.completed() !== undefined)
          throw new Error(`turn ${next.id} ended before the plugin said Envoy is off`)
        return requests.slice(next.from).some((request) => envoyOffAnswered(request.input ?? []))
      })
      const inbox = codexInboxDirectory(pluginData, record.session_id)
      const name = await putInbox(inbox, { content: "INBOX LINE AT THE NEXT TURN" })
      publication.resolve()
      await next.ended()
      const runs = server.notifications
        .filter((message) => message["method"] === "hook/completed")
        .map((message) => params(message))
        .filter((note) => note["turnId"] === next.id)
        .map((note) => note["run"] as Record<string, unknown>)
        .filter((run) => run["eventName"] === "postToolUse")
      expect(runs.map((run) => run["sourcePath"])).toEqual([
        join(release.base, release.next, "hooks", "hooks.json"),
      ])
      if (approval === "session") {
        expect(runs.map((run) => run["status"])).toEqual(["completed"])
        expect(await takenBy(inbox, name)).toBe("hook")
      } else {
        expect(runs.map((run) => [run["status"], run["entries"]])).toEqual([
          ["failed", [{ kind: "error", text: "plugin contents changed; hook approval required" }]],
        ])
        expect(await takenBy(inbox, name)).not.toBe("hook")
      }
    },
  )
})
