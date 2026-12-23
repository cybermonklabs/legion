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
// CLI 0.154.0 and 0.171.0. The reference rows also need a NATS server: the one at
// `LEGION_TEST_NATS_URL`, else one they start with Docker. The SessionStart/inbox,
// side-question and Stop rows need neither.

import { Database } from "bun:sqlite"
import { afterAll, afterEach, beforeAll, describe, expect, onTestFinished, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { cpSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { Server } from "bun"
import { nativeMessageRows } from "../src/codex/codex-admission"
import { askSideQuestion } from "../src/codex/codex-cli"
import { codexInboxDirectory, putInbox, takenBy } from "../src/codex/codex-inbox"
import {
  type CodexSessionRecord,
  codexSessionRecordFile,
  readCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { transcriptReader } from "../src/codex/codex-transcript"
import { readTakenMessages, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { buildPlugin } from "./plugin-build"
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

const WAIT_MS = 60_000
/** Codex's wait for the plugin's required MCP server before a turn's first request: half of a
 *  run's WAIT_MS, so a server that never starts ends codex with its own error inside the run's
 *  bound, and a server that starts in time leaves the turn the other half. */
const MCP_STARTUP_SEC = WAIT_MS / 2000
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

export function registerCodexRealTests(group: "exec" | "terminal"): void {
  describe.skipIf(skipped)("the Codex plugin on the real Codex binary", () => codexTests(group))
}

function codexTests(group: "exec" | "terminal"): void {
  const root = temporaryDirectory("codex-real")
  const processLog = join(root, "take-processes.jsonl")
  // Keep each group's provider responses, Codex home and cleanup in its own Bun worker.
  const execTest = group === "exec" ? test : undefined
  const terminalTest = group === "terminal" ? test : undefined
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
      buildPlugin(pluginDir, "--codex-out")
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
    // Observe the real hook's native input and output without replacing its implementation.
    const hook = join(
      codexHome,
      "plugins",
      "cache",
      "legion-test",
      "codex-envoy",
      "1.0.0",
      "dist",
      "codex-tool-hook.js",
    )
    renameSync(hook, `${hook}.shipped.js`)
    writeFileSync(
      hook,
      `import {writeFileSync} from "node:fs";
const input=await Bun.stdin.text();const value=JSON.parse(input);
const child=Bun.spawn([process.execPath,${JSON.stringify(`${hook}.shipped.js`)}],{stdin:new TextEncoder().encode(input),stdout:"pipe",stderr:"pipe"});
const [output,error,code]=await Promise.all([new Response(child.stdout).text(),new Response(child.stderr).text(),child.exited]);
writeFileSync(${JSON.stringify(join(root, "post-tool.json"))},JSON.stringify({session_id:value.session_id,transcript_path:value.transcript_path,plugin_data:process.env.PLUGIN_DATA,event:value.hook_event_name,error,code,returnedContext:output.length>0}));
process.stderr.write(error);process.stdout.write(output);process.exit(code);`,
    )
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
      TMPDIR: root,
      XDG_CONFIG_HOME: join(root, "home", ".config"),
      XDG_STATE_HOME: join(root, "home", ".local", "state"),
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    }
  }

  execTest?.(
    "SessionStart records the session; a waiting message reaches the running turn at its next tool call",
    async () => {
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
      const messageId = "33333333-3333-4333-8333-333333333333"
      const name = await putInbox(inbox, {
        content: "INBOX LINE FOR THE RUNNING TURN",
        dispatchMessageId: messageId,
      })
      publication.resolve()
      expect(await exec.exited).toBe(0)
      expect(await takenBy(inbox, name)).toBe("hook")
      // The shipped hook's own outcome on the real host: no error, and the line returned as context.
      expect(JSON.parse(readFileSync(join(root, "post-tool.json"), "utf8"))).toMatchObject({
        code: 0,
        error: "",
        event: "PostToolUse",
        returnedContext: true,
        session_id: record.session_id,
      })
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
      expect(nativeMessageRows(record.transcript_path ?? "").has(messageId)).toBe(true)
      const claims = new Database(
        join(pluginData, "codex-admission", `${record.session_id}.sqlite`),
      )
      try {
        expect(
          claims
            .query<{ pid: number }, [string]>("SELECT pid FROM claims WHERE message_id=?")
            .get(messageId)?.pid,
        ).toBe(exec.pid)
      } finally {
        claims.close()
      }
    },
  )

  execTest?.(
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

  execTest?.(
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

    execTest?.(
      "real references: same-id stopped/resume NATS barrier, PostToolUse Send and targeted issue card, then a later SessionStart list",
      async () => {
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
          ++step === 1
            ? firstReply.promise
            : step === 2
              ? secondReply.promise
              : answer({ input: [] })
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
      },
    )

    // A person's Send to a role the session holds, on an issue: Dispatch lists it from its
    // delivery to the session on, and the session takes it only as a card, since a message on an
    // issue is no turn of the user's own, so Dispatch is asked to accept nothing for it. The
    // SessionStart list of a resume while its frame is held leaves it out; the card reaches the
    // model through the real PostToolUse hook, whose take marker brings it into the SessionStart
    // list of a later resume. With a recording, the recorded Send to the session's role on the
    // issue.
    execTest?.(
      "real references: a NATS Send to the session's role, taken as a PostToolUse card, stays out of a resume's SessionStart list until its take and reaches a later one",
      async () => {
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
            ["v1", "v2"].some((version) =>
              request.path.startsWith(`/api/${version}/messages/${role.id}/deliveries/`),
            ),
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
      },
    )

    execTest?.(
      "real references: Codex Aside, slash-command refusal and BTW side reply survive a later SessionStart list",
      async () => {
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
      },
    )

    terminalTest?.(
      "real references: Codex idle queue and end-turn sweep require actual transcript user takes before the later SessionStart list",
      async () => {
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
      },
    )

    terminalTest?.(
      "real references: an idle codex --no-daemon terminal whose rollout left its path takes an Envoy message as a new turn",
      async () => {
        const setup = await realSetUp()
        const { running, transcript } = await terminalSession(setup, [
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
        const relay = await heldRelay(setup.session, cleanup, natsUrl())
        // The first Envoy delivery reads through the plugin's transcript follower before it queues
        // the turn. Wait for that turn to end, so the terminal is idle and the follower already has
        // the file open when its path disappears.
        const firstBody = `CODEX-BEFORE-ARCHIVE-${randomUUID()}`
        await relay.send(firstBody)
        await until("the Envoy turn before archiving ends in the rollout", async () => {
          running()
          let sawFirst = false
          for (const line of (await readFile(transcript, "utf8")).split("\n")) {
            for (const event of readLine(line)) {
              if (event.kind === "user" && event.text.includes(firstBody)) sawFirst = true
              if (sawFirst && event.kind === "turn-ended") return true
            }
          }
          return undefined
        })
        cpSync(transcript, join(setup.directory, "moved-rollout.jsonl"))
        rmSync(transcript)
        const body = `CODEX-IDLE-${randomUUID()}`
        const from = requests.length
        const sentAt = performance.now()
        await relay.send(body)
        const woke = await until("the idle terminal's turn with the Envoy message", () => {
          running()
          return requests
            .slice(from)
            .find((request) => providerTexts(request).some((text) => text.includes(body)))
        })
        console.log(
          `Codex --no-daemon ${setup.session}: after rollout copy and removal, Envoy message reached provider request ${requests.indexOf(woke) + 1} in ${((performance.now() - sentAt) / 1000).toFixed(1)} s`,
        )
      },
    )

    execTest?.(
      "real references: Codex preserves old-server message items and only final command marks bypass an absent take",
      async () => {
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
      },
    )

    execTest?.(
      "real references: Codex resume excludes a Send really received into the preceding turn's inbox but never taken",
      async () => {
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
      },
    )

    execTest?.(
      "real references: actual Codex PostToolUse hook and MCP writer overlap across an old-format turns rewrite; a fresh reader retains both takes",
      async () => {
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
        expect(await takenBy(codexInboxDirectory(pluginData, setup.session), inboxName)).toBe(
          "hook",
        )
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
        await until("the MCP writer's durable take", async () =>
          (await recordedTakes(pluginData, setup.session)).has(serverMessage.id) ? true : undefined,
        )
        const serverEnd = fileTimes(join(markers, takenMarkerName(serverMessage.id)))
        const oldFormat = await until(
          "the MCP writer's answered command in its turns snapshot",
          async () => {
            const state = JSON.parse(await readFile(turns, "utf8"))
            return (state.commands as [string, string][]).some(
              ([key, status]) => key === `${serverMessage.id}#1` && status === "answered",
            )
              ? state
              : undefined
          },
        )
        const rewrite = fileTimes(turns)
        // The writer records the refused command queued, then answered once its refusal posted and
        // its take was recorded, and the hook's Send as queued at Codex (`host_queued`); both takes
        // stay out of the turns file, in their own markers.
        expect(Object.keys(oldFormat).sort()).toEqual([
          "commands",
          "handled",
          "handled_before_receipts",
          "host_queued",
          "rows",
        ])
        // A fresh file: no attempt it holds was handled by a release before write receipts.
        expect(oldFormat.handled_before_receipts).toEqual([])
        expect(oldFormat.host_queued).toEqual([`${hookMessage.id}#1`])
        expect(oldFormat.commands).toContainEqual([`${serverMessage.id}#1`, "answered"])
        expect(oldFormat.rows).toEqual([])
        expect(serverBegin.mtimeNs < hookBegin.ctimeNs).toBe(true)
        expect(hookBegin.ctimeNs <= hookEnd.mtimeNs).toBe(true)
        expect(hookEnd.mtimeNs < serverEnd.mtimeNs).toBe(true)
        // `recordTakenMessage` creates the take marker before it returns, and the answered write
        // starts only after that, so the marker's mtime is never later than the turns file's.
        expect(serverEnd.mtimeNs <= rewrite.mtimeNs).toBe(true)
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
        const order = [serverBegin, hookBegin, hookEnd, serverEnd, rewrite].map((stamp) => ({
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
          `real writers ${setup.session}: hook PID ${hookProcess?.pid}, MCP PID ${serverProcess?.pid}; MCP snapshot < hook inbox reservation <= hook marker < MCP marker <= answered snapshot rewrite; ${JSON.stringify(order)}; fresh SessionStart provider ${later.from + 1}`,
        )
      },
    )

    execTest?.(
      "real references: Codex real take survives 74h in fresh and cached old-cut hook lists, then production cleanup after 32 untouched days removes only its reference",
      async () => {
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
      },
    )

    execTest?.skipIf(process.env["LEGION_TEST_CODEX_PLUGIN_DIR"] === undefined)(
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
}
