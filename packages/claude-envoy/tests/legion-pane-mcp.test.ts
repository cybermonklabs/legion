import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import pkg from "../package.json" with { type: "json" }
import { claudeHostRecordsFile } from "../src/claude-session"
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"
import { waitFor } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"
import { connectedBeforeTheDeadline, toolAnswer, toolList } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

const rootPrefix = "claude-envoy-legion-pane-"
const rootParent = socketRoot("legion-pane-mcp.test.ts's inbox", (parent) =>
  socketPathRefusal(join(parent, `${rootPrefix}XXXXXX`, "inbox.sock")),
)
async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

async function startPane(
  env: (root: string) => Readonly<Record<string, string>> = () => ({}),
  bridge: "current" | "older" = "current",
) {
  const root = await mkdtemp(join(rootParent, rootPrefix))
  const configDir = join(root, "claude")
  const registered = await daemonFixture("register.json")
  const claimToken = String(registered["claimToken"])
  const daemonCalls: { path: string; body: unknown }[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const path = new URL(request.url).pathname
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      daemonCalls.push({ path, body: request.method === "GET" ? undefined : body })
      if (path === "/legion/v1/claims/register") return Response.json(registered)
      if (path === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
      if (path === "/legion/v1/state") return Response.json(await daemonFixture("state.json"))
      if (path === "/legion/v1/issues/LEGION-208/record") {
        const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
        return Response.json(state.issues["LEGION-208"])
      }
      return Response.json({ error: "unexpected" }, { status: 500 })
    },
  })
  const roles: unknown[] = []
  const advertised: unknown[] = []
  const instances: Array<string | undefined> = []
  const holders = new Map<string, string>()
  const listenerCalls: string[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const url = new URL(request.url)
      listenerCalls.push(`${request.method} ${url.pathname}`)
      const interest = { session_id: SESSION, machine_id: "test", dir: root, topics: [] }
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const registration = read.body as {
          readonly capabilities?: unknown
          readonly client_instance_id?: string
        }
        advertised.push(registration.capabilities)
        instances.push(registration.client_instance_id)
        return Response.json({
          ...interest,
          delivery: consumerDelivery(SESSION),
        })
      }
      if (request.method === "POST" && url.pathname === "/v1/roles/set") {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const claim = read.body as { session_id: string; role: string }
        roles.push(claim)
        holders.set(claim.role, claim.session_id)
        return Response.json(interest)
      }
      const role = /^\/v1\/roles\/(.+)$/.exec(url.pathname)?.[1]
      const holder = role === undefined ? undefined : holders.get(decodeURIComponent(role))
      if (request.method === "GET" && role !== undefined && holder !== undefined) {
        return Response.json({ role: decodeURIComponent(role), holder, last_seen: 1 })
      }
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const broker = new FakeNatsServer()
  const inboxLines: { id: string; content: string }[] = []
  const inboxPath = join(root, "inbox.sock")
  const inbox = createServer((socket: Socket) => {
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as {
          id: string
          kind?: string
          content: string
        }
        buffered = buffered.slice(end + 1)
        const answer = { id: line.id, ok: true }
        if (line.kind === "capabilities") {
          const offer =
            bridge === "older"
              ? { ok: false, error: "the bridge reads no inbox line of kind capabilities" }
              : { capabilities: { inputUuid: true, correlatedAnswers: true } }
          socket.write(`${JSON.stringify({ ...answer, ...offer })}\n`)
          continue
        }
        inboxLines.push(line)
        socket.write(`${JSON.stringify(answer)}\n`)
      }
    })
  })
  await new Promise<void>((listening) => inbox.listen(inboxPath, listening))
  await mkdir(configDir, { recursive: true })
  const tokenFile = join(root, "boot-token")
  const bootToken = fixtureSecret("boot")
  await writeFile(tokenFile, `${bootToken}\n`)

  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    cwd: root,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: root,
      ENVOY_NATS_URL: broker.url,
      ENVOY_URL: listener.url.origin,
      CLAUDE_CODE_SESSION_ID: SESSION,
      CLAUDE_CONFIG_DIR: configDir,
      CLAUDE_PLUGIN_DATA: join(root, "plugin-data"),
      LEGION_BOOT_TOKEN_FILE: tokenFile,
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_CLAUDE_INBOX: inboxPath,
      LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000",
      ...NO_TRANSPILER_CACHE,
      ...env(root),
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  return {
    advertised,
    bootToken,
    broker,
    claimToken,
    client,
    configDir,
    daemonCalls,
    inboxLines,
    instances,
    listenerCalls,
    registered,
    roles,
    stderr: () => stderr,
    transport,
    async stop() {
      await client.close().catch(() => undefined)
      inbox.close()
      daemon.stop(true)
      listener.stop(true)
      await broker.stop()
      await rm(root, { recursive: true, force: true })
    },
  }
}

async function writeTranscript(configDir: string): Promise<string> {
  const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  await mkdir(join(configDir, "projects", "-work"), { recursive: true })
  await writeFile(transcript, "{}\n")
  return transcript
}

const peerMessage = (name: string) => ({
  subject: `notifications.agent.${SESSION}`,
  seq: 1,
  reply: `_INBOX.${name}`,
  payload: JSON.stringify({
    event_id: `evt-${name}`,
    dedupe_key: name,
    source: "agent",
    source_session: "ses_architect",
    topic: `notifications.agent.${SESSION}`,
    issued_at: 1_760_000_000_000,
    payload_summary: "Start implementing",
  }),
})

test("a Legion pane's server registers on its transcript, claims its role, serves the legion tool and delivers through the inbox", async () => {
  const pane = await startPane()
  const { advertised, bootToken, broker, claimToken, client, configDir } = pane
  const { daemonCalls, inboxLines, instances, registered, roles, stderr, transport } = pane
  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    const { tools } = await toolList(client)
    expect(tools.map(({ name }) => name)).toEqual([
      ...envoyToolSpecs.map(({ name }) => name),
      "legion",
      "legion_phase_hook",
    ])
    await expect(
      toolAnswer(client, "the legion tool's answer to read_record before any claim", {
        name: "legion",
        arguments: { op: "read_record", issue: "LEGION-208" },
      }),
    ).rejects.toThrow("this session has no Legion claim yet")

    const seed = await toolAnswer(client, "the phase hook's answer to the /rename seed", {
      name: PHASE_HOOK_TOOL_NAME,
      arguments: { event: "UserPromptSubmit", prompt: "/rename legion" },
    })
    expect(seed.content).toEqual([{ type: "text", text: "{}" }])
    const transcript = await writeTranscript(configDir)
    await waitFor(
      async () => daemonCalls.some(({ path }) => path === "/legion/v1/claims/ready"),
      "the pane to say it is ready",
      stderr,
    )
    expect(daemonCalls).toEqual([
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken,
          sessionId: SESSION,
          ompSessionFile: transcript,
          agentId: SESSION,
          pluginContract: PLUGIN_CONTRACT,
        },
      },
      {
        path: "/legion/v1/claims/ready",
        body: {
          claimToken,
          sessionId: SESSION,
          secret: registered["secret"],
          generation: registered["generation"],
        },
      },
    ])
    expect(roles).toEqual([])
    const turn = await toolAnswer(client, "the phase hook's answer to the first turn", {
      name: PHASE_HOOK_TOOL_NAME,
      arguments: { event: "UserPromptSubmit", prompt: "Start implementing" },
    })
    expect(turn.content).toEqual([{ type: "text", text: "{}" }])
    await waitFor(
      async () => roles.length > 0,
      "the pane to claim its role at its first turn",
      stderr,
    )
    const instance = instances[0]
    expect(instance).toMatch(/^[0-9a-f]{32}$/)
    expect([...new Set(instances)]).toEqual([instance])
    expect(roles).toEqual([
      { session_id: SESSION, role: claimToken, soft: true, client_instance_id: instance },
    ])
    expect(advertised.length).toBeGreaterThan(0)
    for (const modes of advertised) expect(modes).toEqual(["aside", "steer"])

    const record = await toolAnswer(client, "the legion tool's answer to read_record", {
      name: "legion",
      arguments: { op: "read_record", issue: "LEGION-208" },
    })
    const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
    expect(record.content).toEqual([
      { type: "text", text: JSON.stringify({ record: state.issues["LEGION-208"] }) },
    ])
    const own = await toolAnswer(client, "the legion tool's answer to read_record of no issue", {
      name: "legion",
      arguments: { op: "read_record" },
    })
    expect(own.content).toEqual(record.content)

    expect(daemonCalls.map(({ path }) => path)).toContain("/legion/v1/issues/LEGION-208/record")
    expect(daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/state")

    broker.deliverRelay(SESSION, peerMessage("legion-1"))
    await waitFor(async () => inboxLines.length > 0, "the delivery to reach the inbox", stderr)
    expect(inboxLines[0]?.id).toBe("evt-legion-1")
    expect(inboxLines[0]?.content).toContain("Start implementing")
  } finally {
    await pane.stop()
  }
})

test("a Legion pane beside a bridge older than the plugin gets its mail as before, and keeps no host records", async () => {
  const pane = await startPane(undefined, "older")
  const { broker, client, configDir, inboxLines, stderr, transport } = pane
  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    await writeTranscript(configDir)
    await waitFor(
      async () => broker.openSubscribers(deliverSubject(SESSION)).length === 1,
      "the pane to open its relay",
      stderr,
    )
    broker.deliverRelay(SESSION, peerMessage("older"))
    await waitFor(
      async () =>
        broker.published.some(
          ({ subject, payload }) => subject === "_INBOX.older" && payload.includes("done"),
        ),
      "the message to be answered",
      stderr,
    )
    expect(inboxLines.map(({ content }) => content)).toEqual([
      expect.stringContaining("Start implementing"),
    ])
    expect(stderr()).toContain("older than this plugin")
    expect(existsSync(claudeHostRecordsFile(configDir, SESSION))).toBe(false)
  } finally {
    await pane.stop()
  }
})

test("a Legion pane whose launcher names another process claims no role at its first turn and leaves the registration", async () => {
  let isReplaced = false
  const asked: unknown[] = []
  const keeper = createServer((socket: Socket) => {
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      if (!buffered.endsWith("\n")) return
      const { requestId, operation, rows, recordsThrough } = JSON.parse(buffered)
      asked.push(operation)
      const owner = { generation: "1", owner: "pod" }
      const ready = {
        kind: "ready",
        sessionId: SESSION,
        ...owner,
        incarnation: "incarnation",
        recordsFile: claudeHostRecordsFile(pane.configDir, SESSION),
      }
      const saved = { kind: "committed", ...owner, rows, receipts: [], recordsThrough }
      const reply = isReplaced
        ? { kind: "stale-owner", reason: "another keeper opening owns the session" }
        : operation === "capability"
          ? ready
          : saved
      socket.end(`${JSON.stringify({ requestId, ...reply })}\n`)
    })
  })
  const pane = await startPane((root) => ({ LEGION_CLAUDE_SAVE_SOCKET: join(root, "claude.sock") }))
  const { broker, client, daemonCalls, inboxLines, listenerCalls, roles, stderr } = pane
  const listening = Promise.withResolvers<void>()
  keeper.listen(join(pane.configDir, "..", "claude.sock"), listening.resolve)
  await listening.promise
  const relaySubscriptions = () => broker.openSubscribers(deliverSubject(SESSION)).length
  try {
    await connectedBeforeTheDeadline(client, pane.transport, stderr)
    await writeTranscript(pane.configDir)
    await waitFor(
      async () =>
        daemonCalls.some(({ path }) => path === "/legion/v1/claims/ready") &&
        relaySubscriptions() === 1,
      "the pane to say it is ready with its relay open",
      stderr,
    )
    expect(asked).toContain("capability")
    isReplaced = true
    broker.deliverRelay(SESSION, peerMessage("replaced"))
    await waitFor(
      async () => stderr().includes("another process has it now"),
      "the pane to say that another process has the session",
      stderr,
    )
    await toolAnswer(client, "the phase hook's answer to the first turn", {
      name: PHASE_HOOK_TOOL_NAME,
      arguments: { event: "UserPromptSubmit", prompt: "Start implementing" },
    })
    await toolAnswer(client, "the listener's answer after the first turn", {
      name: "envoy_sessions",
      arguments: {},
    }).catch(() => undefined)
    expect(listenerCalls).toContain("GET /v1/sessions")
    expect(roles).toEqual([])
    expect(relaySubscriptions()).toBe(0)
    expect(inboxLines).toEqual([])
    await client.close()
    expect(listenerCalls.filter((call) => call.startsWith("DELETE"))).toEqual([])
    expect(
      broker.published.filter(
        ({ subject, payload }) => subject === "_INBOX.replaced" && payload.includes("done"),
      ),
    ).toEqual([])
  } finally {
    await pane.stop()
    keeper.close()
  }
})

test("a Legion pane whose launcher saves its session and offers no save socket opens no relay and keeps no records of its own", async () => {
  const pane = await startPane(() => ({ LEGION_CLAUDE_SESSION_ID: SESSION }))
  const { broker, client, configDir, stderr, transport } = pane
  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    await writeFile(`${await writeTranscript(configDir)}.legion-saved`, "")
    const relays = () => broker.openSubscribers(deliverSubject(SESSION))
    await waitFor(
      async () => stderr().includes("durable delivery is disconnected") || relays().length > 0,
      "the pane to say that it cannot save its records, or to open its relay",
      stderr,
    )
    expect(relays()).toEqual([])
    expect(existsSync(claudeHostRecordsFile(configDir, SESSION))).toBe(false)
  } finally {
    await pane.stop()
  }
})
