import { afterEach, beforeAll, expect } from "bun:test"
import { randomUUID } from "node:crypto"
import { copyFileSync, mkdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs"
import { dirname, isAbsolute, join } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { resolveModSocketPath } from "../hooks/mod-protocol"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { replayStateFile } from "../src/replay-state"
import { FakeNatsServer } from "./fake-nats-server"
import { buildPlugin } from "./plugin-build"
import { providerTexts } from "./real-answers-harness"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

export const ISSUE = "GOAL-42"
export const OBJECTIVE = 'Deliver the "quoted" goal 🧪'
export const STALE_ASK = "Stale ask control"
const ROLE = `legion-legion-${ISSUE.toLowerCase()}-architect`
const GOAL_ID = "goal-42"
const DISPATCH_TOKEN = fixtureSecret("dsp")
const BOOT_TOKEN = fixtureSecret("boot")
const ROOT = "cc-goal"
const REPLY = [{ type: "text", text: "Noted." }]

export function pinnedClaude(): string | undefined {
  const claude = process.env["LEGION_TEST_CLAUDE"]
  if (claude === undefined) {
    if (process.env["GITHUB_ACTIONS"] === "true" || process.env["LEGION_TEST_LEGION"] !== undefined)
      throw new Error("LEGION_TEST_CLAUDE must name the binary pinned by .claude-code-pin")
    return undefined
  }
  return claude
}

export function bridgeBinary(): string {
  const given = process.env["LEGION_TEST_LEGION"]
  const runfiles = process.env["TEST_SRCDIR"]
  const path =
    given === undefined || runfiles === undefined || isAbsolute(given)
      ? given
      : join(runfiles, given)
  const binary = path === undefined ? null : Bun.which(path)
  if (binary === null)
    throw new Error("LEGION_TEST_LEGION must name the legion executable built from this checkout")
  return binary
}

export function ownerItem(block: string, holder: string, rest: Record<string, unknown> = {}) {
  return {
    item_id: `item-${block}`,
    issue: ISSUE,
    block_id: block,
    kind: "owner",
    title: `Work on ${block}`,
    state: "open",
    holder_session: holder,
    waits_on: null,
    check_at: null,
    evidence_url: null,
    reason: null,
    decided_by: null,
    requested_by: null,
    revision: 1,
    removed_at: null,
    updated_at: new Date().toISOString(),
    updated_by: null,
    ...rest,
  }
}

function modelReply(body: Record<string, unknown>, n: number): Response {
  const request = providerTexts(body)
  const compact = request.some((text) => text.includes("Respond with TEXT ONLY"))
  const blocks = compact
    ? [
        {
          type: "text",
          text: "<analysis>Short.</analysis>\n<summary>GOAL-COMPACT-SUMMARY</summary>",
        },
      ]
    : REPLY
  const usage = { input_tokens: 10, output_tokens: 2 }
  const message = {
    id: `msg_${n}`,
    type: "message",
    role: "assistant",
    model: body["model"],
    stop_reason: "end_turn",
    stop_sequence: null,
    usage,
  }
  if (body["stream"] !== true) return Response.json({ ...message, content: blocks })
  const events: [string, Record<string, unknown>][] = [
    ["message_start", { message: { ...message, stop_reason: null, content: [] } }],
    ["content_block_start", { index: 0, content_block: { type: "text", text: "" } }],
    ["content_block_delta", { index: 0, delta: { type: "text_delta", text: blocks[0]?.text } }],
    ["content_block_stop", { index: 0 }],
    ["message_delta", { delta: { stop_reason: "end_turn", stop_sequence: null }, usage }],
    ["message_stop", {}],
  ]
  return new Response(
    events
      .map(([type, data]) => `event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`)
      .join(""),
    { headers: { "content-type": "text/event-stream" } },
  )
}

export function goalHarness(claude: string | undefined) {
  const plugin = temporaryDirectory("claude-goal-plugin")
  const cleanup: (() => Promise<void>)[] = []
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step()
  })
  const scratch = temporaryDirectories(ROOT, {
    root: socketRoot("goal test mod and bridge sockets", (root) => {
      const base = join(root, `${ROOT}-XXXXXX`)
      return (
        resolveModSocketPath("scratch", { CLAUDE_CONFIG_DIR: join(base, "claude") }).refusal ??
        socketPathRefusal(join(base, "tmp", "legion-claude-0123456789", "inbox.sock"))
      )
    }),
  })
  beforeAll(() => {
    if (claude === undefined) return
    const pin = readFileSync(join(import.meta.dir, "../../../.claude-code-pin"), "utf8").trim()
    const version = Bun.spawnSync([claude, "--version"])
    expect(version.exitCode, version.stderr.toString()).toBe(0)
    expect(version.stdout.toString()).toStartWith(`${pin} `)
    buildPlugin(plugin)
  })
  return async (options: { bridge?: string; architect?: boolean } = {}) => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is required for this row")
    const root = scratch()
    const [home, config, cwd, state, tmp, pluginData] = [
      "home",
      "claude",
      "work",
      "state",
      "tmp",
      "claude/plugins/data/claude-envoy-inline",
    ].map((name) => join(root, name)) as [string, string, string, string, string, string]
    for (const directory of [home, config, cwd, state, tmp, pluginData])
      mkdirSync(directory, { recursive: true, mode: 0o700 })
    const session = randomUUID()
    let current: string = session
    const boot = join(root, "boot")
    writeFileSync(boot, `${BOOT_TOKEN}\n`, { mode: 0o600 })
    const registered: unknown = JSON.parse(
      readFileSync(
        join(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
        "utf8",
      ),
    )
    if (typeof registered !== "object" || registered === null) throw new Error("bad claim fixture")
    const nats = new FakeNatsServer()
    cleanup.push(() => nats.stop())
    const turns: string[][] = []
    let providerRequest = Promise.withResolvers<void>()
    const goalReads: string[] = []
    const askReads: string[] = []
    const claimGate = Promise.withResolvers<void>()
    let heldModel: PromiseWithResolvers<void> | undefined
    let wantedMod = false
    let claimed = false
    let subscriptionsBeforeLaunch = 0
    const data = {
      items: [ownerItem("first-item", session)],
      staleAsk: false,
      offline: false,
      holdClaim: false,
    }
    const goal = () => ({
      goal_id: GOAL_ID,
      issue: ISSUE,
      holder: {
        kind: options.architect ? "architect_role" : "session",
        session_id: options.architect && !claimed ? null : current,
      },
      started_by: "owner@example.test",
      started_at: new Date().toISOString(),
      ended_at: null,
      end_reason: null,
      objective: {
        title: OBJECTIVE,
        spec: { link: `/issues/${ISSUE}/spec`, version: 1 },
        plan_link: `/issues/${ISSUE}/plan`,
      },
    })
    const server = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        const url = new URL(request.url)
        const path = url.pathname
        if (path.startsWith("/api/v2/")) {
          if (request.headers.get("authorization") !== `Bearer ${DISPATCH_TOKEN}`)
            return new Response(null, { status: 401 })
          goalReads.push(path)
          if (data.offline)
            return Response.json(
              { code: "SERVICE_UNAVAILABLE", error: "stand-in Dispatch unavailable" },
              { status: 503 },
            )
          if (path === `/api/v2/sessions/${current}/goals`) {
            const goals =
              options.architect && !claimed
                ? []
                : [{ goal: goal(), relation: "holder", item_ids: [] }]
            return Response.json({ goals })
          }
          if (path === `/api/v2/issues/${ISSUE}/goal`)
            return Response.json({ goal: data.holdClaim && !claimed ? null : goal() })
          if (path === `/api/v2/issues/${ISSUE}/items`)
            return Response.json({
              goal: goal(),
              items: data.items,
              closed: { done: 0, dropped: 0 },
            })
          return new Response(null, { status: 404 })
        }
        if (path === "/api/v1/asks/open") {
          askReads.push(url.search)
          return openAsks(current, data.staleAsk)
        }
        if (path === `/api/v1/agents/${current}/answers`)
          return Response.json({
            session_id: current,
            since: new Date().toISOString(),
            items: [],
            total: 0,
          })
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        if (path === "/v1/messages") {
          turns.push(providerTexts(body))
          providerRequest.resolve()
          providerRequest = Promise.withResolvers<void>()
          const held = heldModel
          heldModel = undefined
          await held?.promise
          return modelReply(body, turns.length)
        }
        if (path === "/legion/v1/claims/register") {
          if (
            !options.architect ||
            body["bootToken"] !== BOOT_TOKEN ||
            body["sessionId"] !== current
          )
            return new Response("wrong launch identity", { status: 403 })
          if (data.holdClaim) await claimGate.promise
          return Response.json({
            ...registered,
            claimToken: ROLE,
            role: "architect",
            issue: ISSUE,
            tree: ISSUE,
          })
        }
        if (path === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" })
        if (
          path === "/legion/v1/claims/ready" ||
          path === "/legion/v1/claims/activity" ||
          request.method === "DELETE"
        )
          return new Response(null, { status: 204 })
        if (path === "/v1/interests/subscribe") {
          const capabilities = body["capabilities"]
          if (Array.isArray(capabilities) && capabilities.includes("btw")) wantedMod = true
          return Response.json({
            session_id: current,
            machine_id: "goal-test",
            dir: cwd,
            topics: [],
            delivery: consumerDelivery(current),
          })
        }
        if (path === "/v1/roles/set" && body["role"] === ROLE && body["session_id"] === current) {
          claimed = true
          return Response.json({
            session_id: current,
            machine_id: "goal-test",
            dir: cwd,
            topics: [],
          })
        }
        if (path === `/v1/roles/${ROLE}` && claimed)
          return Response.json({ role: ROLE, holder: current, last_seen: Date.now() })
        return new Response(`no fixture for ${path}`, { status: 404 })
      },
    })
    cleanup.push(async () => {
      await server.stop(true)
    })
    const base = server.url.origin
    const env: Record<string, string> = {
      ...NO_TRANSPILER_CACHE,
      PATH: `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`,
      HOME: home,
      TMPDIR: tmp,
      CLAUDE_CONFIG_DIR: config,
      ANTHROPIC_BASE_URL: base,
      ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
      ANTHROPIC_MODEL: "standin-model",
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
      CLAUDE_CODE_DISABLE_CRON: "1",
      DISABLE_AUTOUPDATER: "1",
      DISPATCH_URL: base,
      DISPATCH_TOKEN,
      DISPATCH_STATE_DIR: state,
      ENVOY_STALE_ASK_HOURS: "24",
      ENVOY_URL: base,
      ENVOY_NATS_URL: nats.url,
      [MOD_POLL_HOLD_VARIABLE]: "250",
    }
    const mcp = join(root, "mcp.json")
    writeFileSync(
      mcp,
      JSON.stringify({
        mcpServers: {
          legion: {
            command: process.execPath,
            args: [join(plugin, "dist", "envoy-channel.js")],
            env: { CLAUDE_PLUGIN_DATA: pluginData },
          },
        },
      }),
    )
    if (options.bridge !== undefined)
      Object.assign(env, {
        LEGION_ROLE: options.architect ? "architect" : "tester",
        LEGION_ISSUE: ISSUE,
        ...(options.architect
          ? {
              LEGION_BOOT_TOKEN_FILE: boot,
              LEGION_DAEMON_URL: base,
              LEGION_PROJECT: "legion",
              LEGION_STALL_REMINDER_MS: "900000",
              LEGION_STALL_RESUME_MS: "900000",
              LEGION_CLAIM_FIRST_TURN_BOUND_MS: "0",
            }
          : {}),
      })
    let sequence = 0
    return {
      session,
      data,
      turns,
      goalReads,
      askReads,
      releaseClaim: claimGate.resolve,
      holdModelReply() {
        const gate = Promise.withResolvers<void>()
        heldModel = gate
        return gate.resolve
      },
      resetReplay() {
        unlinkSync(replayStateFile(pluginData, session))
      },
      async resumeTranscriptOnly() {
        const relative = await until("the native Claude conversation file", async () => {
          for await (const path of new Bun.Glob("projects/*/*.jsonl").scan(config)) {
            if (path.endsWith(`/${session}.jsonl`)) return path
          }
          return undefined
        })
        const fresh = join(root, "resume-claude")
        const path = join(fresh, relative)
        mkdirSync(dirname(path), { recursive: true, mode: 0o700 })
        copyFileSync(join(config, relative), path)
        env["CLAUDE_CONFIG_DIR"] = fresh
      },
      async wakeTranscript(wakeId: string) {
        return until("a persisted native Claude user row with the wake", async () => {
          for await (const relative of new Bun.Glob("projects/**/*.jsonl").scan(config)) {
            if (!relative.endsWith(`/${session}.jsonl`)) continue
            const transcript = await Bun.file(join(config, relative)).text()
            for (const line of transcript.split("\n").slice(0, -1)) {
              const row = JSON.parse(line) as Record<string, unknown>
              const message = row["message"]
              if (
                row["type"] === "user" &&
                typeof row["uuid"] === "string" &&
                message !== null &&
                typeof message === "object" &&
                "role" in message &&
                message.role === "user" &&
                JSON.stringify(message).includes(wakeId)
              )
                return row["uuid"]
            }
          }
          return undefined
        })
      },
      async nextRequestAfter(index: number) {
        while (turns.length <= index) await providerRequest.promise
        return turns[index]
      },
      async ready({ beforeClaim = false } = {}) {
        await until("Claude's durable delivery subscription", () =>
          nats.subscribed
            .slice(subscriptionsBeforeLaunch)
            .includes(`notifications.envoy.deliver.${current}`),
        )
        if (options.architect && !beforeClaim)
          await until("the architect's registered Envoy role claim", () => claimed)
        else if (options.bridge === undefined)
          await until("Claude's connected mod", () => wantedMod)
      },
      async goalEvent(type: string, payload: Record<string, unknown>, source = "dispatch") {
        const seq = ++sequence
        const reply = `_INBOX.goal-${seq}`
        const id = `${source}-${seq}`
        nats.deliverRelay(current, {
          subject: `notifications.agent.${current}`,
          seq,
          reply,
          payload: JSON.stringify({
            event_id: id,
            source_event_id: String(seq),
            dedupe_key: id,
            source,
            topic: options.architect
              ? `notifications.role.${ROLE}`
              : `notifications.agent.${current}`,
            issued_at: Date.now(),
            payload_summary: `Wake for ${ISSUE}`,
            payload: JSON.stringify({
              actor: { kind: "system", id: "dispatch" },
              issue_key: ISSUE,
              type,
              payload: { goal_id: GOAL_ID, issue: ISSUE, ...payload },
            }),
          }),
        })
        await until(`relay settlement of ${type} (${id})`, () =>
          nats.published.some((frame) => frame.subject === reply && frame.payload === "done"),
        )
      },
      wake(wakeId: string, revision: number, source = "dispatch") {
        return this.goalEvent(
          "goal.wake",
          {
            item_id: "item-first-item",
            revision,
            wake_id: wakeId,
            reason: "check_due",
          },
          source,
        )
      },
      launch(flags: string[], extras: { withoutPlugin?: boolean; session?: string } = {}) {
        current = extras.session ?? session
        wantedMod = false
        claimed = false
        subscriptionsBeforeLaunch = nats.subscribed.length
        const argv =
          options.bridge === undefined ? [claude] : [options.bridge, "claude-bridge", "--", claude]
        const run = Bun.spawn(
          [
            ...argv,
            "-p",
            "--input-format",
            "stream-json",
            "--output-format",
            "stream-json",
            "--verbose",
            "--replay-user-messages",
            "--permission-mode",
            "bypassPermissions",
            ...(!extras.withoutPlugin ? ["--plugin-dir", plugin] : []),
            ...(options.architect
              ? [
                  "--strict-mcp-config",
                  "--mcp-config",
                  mcp,
                  "--plugin-dir",
                  join(plugin, "legion", "roles", "architect", "legion"),
                ]
              : []),
            ...flags,
          ],
          { cwd, env, stdin: "pipe", stdout: "pipe", stderr: "pipe" },
        )
        const output = collected(run.stdout)
        const errors = collected(run.stderr)
        let stopped = false
        cleanup.push(async () => {
          if (!stopped) run.stdin.end()
          await settled("Claude Code to exit", run.exited)
        })
        const rows = () =>
          output
            .text()
            .split("\n")
            .slice(0, -1)
            .map((line) => JSON.parse(line) as Record<string, unknown>)
        const completed = () =>
          rows().filter(({ type }) => type === (options.bridge ? "agent_end" : "result")).length
        function live() {
          if (run.exitCode !== null)
            throw new Error(`Claude exited ${run.exitCode}\n${output.text()}\n${errors.text()}`)
        }
        return {
          live,
          completed,
          started: () => rows().filter(({ type }) => type === "agent_start").length,
          exited: run.exited,
          async after(before: number) {
            await until("the real host to finish the turn", () => {
              live()
              return completed() > before
            })
          },
          async prompt(text: string) {
            const id = randomUUID()
            const before = completed()
            const input = options.bridge
              ? { type: "prompt", id, message: text }
              : { type: "user", uuid: id, message: { role: "user", content: text } }
            run.stdin.write(`${JSON.stringify(input)}\n`)
            run.stdin.flush()
            await this.after(before)
          },
          async stop() {
            stopped = true
            run.stdin.end()
            const code = await settled("Claude Code to exit on EOF", run.exited)
            expect(code, errors.text()).toBe(0)
          },
        }
      },
    }
  }
}

function openAsks(session: string, due: boolean): Response {
  const now = Date.now()
  return Response.json({
    session_id: session,
    as_of: new Date(now).toISOString(),
    opened_since: false,
    count: due ? 1 : 0,
    waiting_on_human: due ? 1 : 0,
    waiting_on_agent: 0,
    asks: due
      ? [
          {
            id: "old-architect-ask",
            ref: `/issues/${ISSUE}#ask-old-architect-ask`,
            question: STALE_ASK,
            kind: "decision",
            urgency: "med",
            created_at: new Date(now - 90_000_000).toISOString(),
            age_seconds: 90_000,
            priority: 1,
            priority_from: null,
            resolved_priority: 1,
            owner: { issue: { key: ISSUE, title: OBJECTIVE, assignee: null } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
            waiting_on_person: "owner@example.test",
          },
        ]
      : [],
  })
}
