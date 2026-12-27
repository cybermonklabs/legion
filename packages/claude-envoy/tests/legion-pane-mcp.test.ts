import { beforeEach, expect, setDefaultTimeout, test } from "bun:test"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { startFakeDispatch } from "@legion/envoy-client/test/fake-dispatch"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import pkg from "../package.json" with { type: "json" }
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"
import { waitFor } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"
import { connectedToServer } from "./mcp-connect"
import { ROW_GUARD_MS, rowStarted, untilTheGuard } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

beforeEach(rowStarted, 150_000)
setDefaultTimeout(60_000)
beforeEach(() => useRowGuard(ROW_GUARD_MS), 120_000)

const rootPrefix = "claude-envoy-legion-pane-"
const rootParent = socketRoot("legion-pane-mcp.test.ts's inbox", (parent) =>
  socketPathRefusal(join(parent, `${rootPrefix}XXXXXX`, "inbox.sock")),
)
async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

const OfferedOperations = z.object({
  properties: z.object({ op: z.object({ enum: z.array(z.string()) }) }),
})

test("a Legion pane's server registers on its transcript, claims its role, serves the legion tool and delivers through the inbox", async () => {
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
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const url = new URL(request.url)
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
        const line = JSON.parse(buffered.slice(0, end)) as { id: string; content: string }
        buffered = buffered.slice(end + 1)
        inboxLines.push(line)
        socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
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
      LEGION_ROLE: "implementer",
      LEGION_CLAUDE_INBOX: inboxPath,
      LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000",
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })

  try {
    await connectedToServer(client, transport, () => stderr)
    const { tools } = await client.listTools(undefined, { timeout: untilTheGuard() })
    expect(tools.map(({ name }) => name)).toEqual([
      ...envoyToolSpecs.map(({ name }) => name),
      "legion",
      "legion_phase_hook",
    ])
    await expect(
      client.callTool(
        { name: "legion", arguments: { op: "read_record", issue: "LEGION-208" } },
        undefined,
        { timeout: untilTheGuard() },
      ),
    ).rejects.toThrow("this session has no Legion claim yet")

    const seed = await client.callTool(
      {
        name: PHASE_HOOK_TOOL_NAME,
        arguments: { event: "UserPromptSubmit", prompt: "/rename legion" },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(seed.content).toEqual([{ type: "text", text: "{}" }])
    const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
    await mkdir(join(configDir, "projects", "-work"), { recursive: true })
    await writeFile(transcript, "{}\n")
    await waitFor(
      async () => daemonCalls.some(({ path }) => path === "/legion/v1/claims/ready"),
      "the pane to say it is ready",
      () => stderr,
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
    const turn = await client.callTool(
      {
        name: PHASE_HOOK_TOOL_NAME,
        arguments: { event: "UserPromptSubmit", prompt: "Start implementing" },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(turn.content).toEqual([{ type: "text", text: "{}" }])
    await waitFor(
      async () => roles.length > 0,
      "the pane to claim its role at its first turn",
      () => stderr,
    )
    const instance = instances[0]
    expect(instance).toMatch(/^[0-9a-f]{32}$/)
    expect([...new Set(instances)]).toEqual([instance])
    expect(roles).toEqual([
      { session_id: SESSION, role: claimToken, soft: true, client_instance_id: instance },
    ])
    expect(advertised.length).toBeGreaterThan(0)
    for (const modes of advertised) expect(modes).toEqual(["aside", "steer"])

    const record = await client.callTool(
      {
        name: "legion",
        arguments: { op: "read_record", issue: "LEGION-208" },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
    expect(record.content).toEqual([
      { type: "text", text: JSON.stringify({ record: state.issues["LEGION-208"] }) },
    ])
    const own = await client.callTool(
      { name: "legion", arguments: { op: "read_record" } },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(own.content).toEqual(record.content)

    expect(daemonCalls.map(({ path }) => path)).toContain("/legion/v1/issues/LEGION-208/record")
    expect(daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/state")

    broker.deliverRelay(SESSION, {
      subject: `notifications.agent.${SESSION}`,
      seq: 1,
      reply: "_INBOX.legion-1",
      payload: JSON.stringify({
        event_id: "evt-legion-1",
        dedupe_key: "legion-1",
        source: "agent",
        source_session: "ses_architect",
        topic: `notifications.agent.${SESSION}`,
        issued_at: 1_760_000_000_000,
        payload_summary: "Start implementing",
      }),
    })
    await waitFor(
      async () => inboxLines.length > 0,
      "the delivery to reach the inbox",
      () => stderr,
    )
    expect(inboxLines[0]?.id).toBe("evt-legion-1")
    expect(inboxLines[0]?.content).toContain("Start implementing")
  } finally {
    await client.close().catch(() => undefined)
    inbox.close()
    daemon.stop(true)
    listener.stop(true)
    await broker.stop()
    await rm(root, { recursive: true, force: true })
  }
})

test("a Legion pane's server offers the operations of the role its launch names", async () => {
  const root = await mkdtemp(join(rootParent, rootPrefix))
  const offered = async (role: string): Promise<readonly string[]> => {
    const client = new Client({ name: "test", version: "0" })
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [entry],
      cwd: root,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        ENVOY_NATS_URL: "nats://127.0.0.1:9",
        ENVOY_URL: "http://127.0.0.1:9",
        CLAUDE_CODE_SESSION_ID: SESSION,
        CLAUDE_CONFIG_DIR: join(root, "claude"),
        CLAUDE_PLUGIN_DATA: join(root, "plugin-data"),
        LEGION_BOOT_TOKEN: fixtureSecret("boot"),
        LEGION_DAEMON_URL: "http://127.0.0.1:9",
        LEGION_ROLE: role,
        ...NO_TRANSPILER_CACHE,
      },
      stderr: "pipe",
    })
    let stderr = ""
    transport.stderr?.on("data", (chunk: Buffer | string) => {
      stderr += String(chunk)
    })
    try {
      await connectedToServer(client, transport, () => stderr)
      const { tools } = await client.listTools(undefined, { timeout: untilTheGuard() })
      const legion = tools.find(({ name }) => name === "legion")
      return OfferedOperations.parse(legion?.inputSchema).properties.op.enum
    } finally {
      await client.close().catch(() => undefined)
    }
  }
  try {
    const architect = await offered("architect")
    expect(architect).toContain("sign_off")
    expect(architect).not.toContain("set_status")
    const controller = await offered("controller")
    expect(controller).toContain("set_status")
    expect(controller).not.toContain("handoff_complete")
    const tester = await offered("tester")
    expect(tester).toContain("handoff_complete")
    expect(tester).not.toContain("sign_off")
    expect(tester).not.toContain("set_status")
  } finally {
    await rm(root, { recursive: true, force: true })
  }
})

test("an architect's pane registers a plan it names by file, which its server finds with the session's Dispatch", async () => {
  const root = await mkdtemp(join(rootParent, rootPrefix))
  const configDir = join(root, "claude")
  const plan = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11"
  const registrations: unknown[] = []
  let ready = false
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json({ ...(await daemonFixture("register.json")), role: "architect" })
        case "/legion/v1/claims/ready":
          ready = true
          return new Response(null, { status: 204 })
        case "/legion/v1/grants":
          return Response.json(await daemonFixture("grant.json"))
        case "/legion/v1/plans/register":
          registrations.push(body)
          return Response.json(await daemonFixture("plan-register.json"))
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) =>
      new URL(request.url).pathname === "/v1/interests/subscribe"
        ? Response.json({
            session_id: SESSION,
            machine_id: "test",
            dir: root,
            topics: [],
            delivery: consumerDelivery(SESSION),
          })
        : new Response(null, { status: 404 }),
  })
  const dispatch = startFakeDispatch({
    routes: {
      "/api/v1/issues/LEGION-209": {
        key: "LEGION-209",
        artifacts: [
          {
            id: plan,
            slug: "plan-md",
            name: "plan.md",
            kind: "doc",
            primary: false,
            approval: { state: "draft", latest_version: 4 },
          },
        ],
      },
    },
  })
  const broker = new FakeNatsServer()
  await mkdir(join(configDir, "projects", "-work"), { recursive: true })
  await writeFile(join(configDir, "projects", "-work", `${SESSION}.jsonl`), "{}\n")
  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    cwd: root,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: root,
      DISPATCH_URL: dispatch.url,
      DISPATCH_TOKEN: fixtureSecret("dispatch"),
      ENVOY_NATS_URL: broker.url,
      ENVOY_URL: listener.url.origin,
      CLAUDE_CODE_SESSION_ID: SESSION,
      CLAUDE_CONFIG_DIR: configDir,
      CLAUDE_PLUGIN_DATA: join(root, "plugin-data"),
      LEGION_BOOT_TOKEN: fixtureSecret("boot"),
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_ROLE: "architect",
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  try {
    await connectedToServer(client, transport, () => stderr)
    await waitFor(
      async () => ready,
      "the pane to say it is ready",
      () => stderr,
    )
    const registered = await client.callTool(
      {
        name: "legion",
        arguments: { op: "register_plan", issue: "LEGION-209", artifactId: "plan.md", version: 4 },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(registered.content).toEqual([
      { type: "text", text: JSON.stringify(await daemonFixture("plan-register.json")) },
    ])
    expect(registrations).toEqual([
      { grantId: "grant-for-one-command", issue: "LEGION-209", artifactId: plan, version: 4 },
    ])
  } finally {
    await client.close().catch(() => undefined)
    daemon.stop(true)
    listener.stop(true)
    dispatch.stop()
    await broker.stop()
    await rm(root, { recursive: true, force: true })
  }
})
