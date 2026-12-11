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
// (`GITHUB_ACTIONS`, not `CI`: agent harnesses export `CI=true`). CI's claude-envoy-share lane
// installs the release .codex-pin names through .github/actions/install-codex. Measured on Codex
// CLI 0.154.0 and 0.171.0.

import { Database } from "bun:sqlite"
import { afterAll, beforeAll, describe, expect, onTestFinished, test } from "bun:test"
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { Server } from "bun"
import { nativeMessageRows } from "../src/codex/codex-admission"
import { askSideQuestion } from "../src/codex/codex-cli"
import { codexInboxDirectory, putInbox, takenBy } from "../src/codex/codex-inbox"
import { codexSessionRecordFile, readCodexSessionRecord } from "../src/codex/codex-session-record"

const codex = process.env["LEGION_TEST_CODEX"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = codex === undefined && !onActions
const binary = (): string => {
  if (codex === undefined) throw new Error("LEGION_TEST_CODEX is unset on GitHub Actions")
  return codex
}

const packageRoot = resolve(import.meta.dir, "..")
const root = temporaryDirectory("codex-real")
const WAIT_MS = 60_000
/** What the plugin's MCP server answers an Envoy tool call while Envoy is off for the session. It
 *  gives that answer only once its start has removed the lines waiting in the session's inbox
 *  (`startCodexThreadRuntime` in `src/codex/codex-server.ts`), and before then answers that the
 *  session is starting. */
const ENVOY_OFF = "Envoy is off for this session"
/** The call id of the stand-in's one call of a turn's command. */
const RUN_CALL = "call_run"

interface ModelRequest {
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

describe.skipIf(skipped)("the Codex plugin on the real Codex binary", () => {
  const requests: ModelRequest[] = []
  let model: Server<undefined> | undefined
  let codexHome = ""
  let work = ""
  let pluginData = ""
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
        const body = (await request.json()) as ModelRequest
        requests.push(body)
        const id = `resp_${requests.length}`
        const items = answer(body)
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
        `base_url = "http://127.0.0.1:${model.port}/v1"`,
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
    const build = Bun.spawnSync(
      [process.execPath, "scripts/build.ts", "--codex-out", join(market, "plugins", "codex-envoy")],
      { cwd: packageRoot, stderr: "pipe" },
    )
    if (build.exitCode !== 0) throw new Error(`build failed: ${build.stderr.toString()}`)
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
        "RUN: sleep 4; echo slept",
      ],
      { cwd: work, env: environment(), stderr: "pipe", stdout: "pipe" },
    )
    // A row that ends before its line is in lets the held call go and leaves no codex running.
    onTestFinished(() => {
      published = undefined
      publication.resolve()
      exec.kill()
    })
    // The record lands under the codex process, the hook's parent.
    const recordFile = codexSessionRecordFile(pluginData, exec.pid)
    // The exit is read before the record, so a record the hook wrote before codex ended counts,
    // and a codex that ended with none written ends the wait at once.
    const record = await until("the SessionStart hook's session record", async () => {
      const ended = exec.exitCode ?? exec.signalCode
      const written = await readCodexSessionRecord(recordFile)
      if (written === undefined && ended !== null)
        throw new Error(`codex exec ended (${ended}) before SessionStart recorded the session`)
      return written
    })
    expect(record).toMatchObject({ codex_home: codexHome, cwd: work, source: "startup" })
    expect(record.transcript_path).toContain(record.session_id)
    // Once it has read that record, the plugin's MCP server removes every line waiting in the
    // session's inbox, as left by an earlier server of the session, so a line put there before
    // then never reaches the hook. It answers that Envoy is off only once that removal has ended.
    await until(
      "the plugin's answer that Envoy is off, which it gives once it has emptied the inbox",
      () => {
        const ended = exec.exitCode ?? exec.signalCode
        if (ended !== null)
          throw new Error(`codex exec ended (${ended}) before the plugin said Envoy is off`)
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
    const claims = new Database(join(pluginData, "codex-admission", `${record.session_id}.sqlite`))
    try {
      expect(
        claims
          .query<{ pid: number }, [string]>("SELECT pid FROM claims WHERE message_id=?")
          .get(messageId)?.pid,
      ).toBe(exec.pid)
    } finally {
      claims.close()
    }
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
})
