import { expect, test } from "bun:test"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { createServer as createHttpServer } from "node:http"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { settled } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import pkg from "../package.json" with { type: "json" }
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"
import { LEGION_TOOL_NAME, MANAGED_EXCLUDED_OPS } from "../src/legion-tool"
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

async function legionPaneFixture(claimOverrides: Record<string, unknown> = {}) {
  const root = await mkdtemp(join(rootParent, rootPrefix))
  const configDir = join(root, "claude")
  const registered = { ...(await daemonFixture("register.json")), ...claimOverrides }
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

  const clients = new Set<Client>()
  async function connect(env: Record<string, string> = {}) {
    const client = new Client({ name: "test", version: "0" })
    clients.add(client)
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
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        LEGION_BOOT_TOKEN_FILE: tokenFile,
        LEGION_DAEMON_URL: daemon.url.origin,
        LEGION_CLAUDE_INBOX: inboxPath,
        LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000",
        ...NO_TRANSPILER_CACHE,
        ...env,
      },
      stderr: "pipe",
    })
    let stderr = ""
    transport.stderr?.on("data", (chunk: Buffer | string) => {
      stderr += String(chunk)
    })
    const output = () => stderr
    await connectedBeforeTheDeadline(client, transport, output)
    return {
      client,
      transport,
      output,
      async close() {
        await client.close()
        clients.delete(client)
      },
    }
  }

  const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  return {
    advertised,
    bootToken,
    broker,
    claimToken,
    connect,
    daemonCalls,
    inboxLines,
    instances,
    registered,
    root,
    roles,
    transcript,
    async writeTranscript() {
      await mkdir(join(configDir, "projects", "-work"), { recursive: true })
      await writeFile(transcript, "{}\n")
    },
    async close() {
      await Promise.all([...clients].map((client) => client.close().catch(() => undefined)))
      inbox.close()
      daemon.stop(true)
      listener.stop(true)
      await broker.stop()
      await rm(root, { recursive: true, force: true })
    },
  }
}

test("a Legion pane's server registers on its transcript, claims its role, serves the legion tool and delivers through the inbox", async () => {
  const pane = await legionPaneFixture()
  const {
    advertised,
    bootToken,
    broker,
    claimToken,
    daemonCalls,
    inboxLines,
    instances,
    registered,
    roles,
    transcript,
  } = pane

  try {
    const { client, output } = await pane.connect()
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
    await pane.writeTranscript()
    await waitFor(
      async () => daemonCalls.some(({ path }) => path === "/legion/v1/claims/ready"),
      "the pane to say it is ready",
      output,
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
      output,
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
    await waitFor(async () => inboxLines.length > 0, "the delivery to reach the inbox", output)
    expect(inboxLines[0]?.id).toBe("evt-legion-1")
    expect(inboxLines[0]?.content).toContain("Start implementing")
  } finally {
    await pane.close()
  }
})

test("a restarted Claude Legion pane replays a bound report whose Dispatch reply was lost", async () => {
  const guardMs = 45_000
  useRowGuard(guardMs)
  const run = "00000000-0000-4000-8000-000000000101"
  const binding = "00000000-0000-4000-8000-000000000102"
  const afterReceipt = "00000000-0000-4000-8000-000000000103"
  const commit = "a".repeat(40)
  const report = JSON.stringify({ head: commit, note: "Reviewed the corrected change." })
  const summary = "Review passed."
  const reportPath = `/api/v2/issues/LEGION-208/runs/${run}/reports`
  const token = fixtureSecret("dsp")
  const receipt = {
    id: "00000000-0000-4000-8000-000000000104",
    issue: "LEGION-208",
    run,
    launch: 2,
    session: SESSION,
    summary,
    commit,
    body: report,
    status: "accepted",
  }
  let committedBody: string | undefined
  let committedKey: string | undefined
  let loseReply = true
  const answered: string[] = []
  const dispatch = createHttpServer((request, response) => {
    if (request.method !== "PUT" || request.url !== reportPath) {
      response.writeHead(404).end()
      return
    }
    if (request.headers.authorization !== `Bearer ${token}`) {
      response.writeHead(403).end()
      return
    }
    const key = request.headers["idempotency-key"]
    if (typeof key !== "string" || key === "") {
      response.writeHead(400).end()
      return
    }
    let body = ""
    request.setEncoding("utf8")
    request.on("data", (chunk: string) => {
      body += chunk
    })
    request.on("end", () => {
      committedBody ??= body
      committedKey ??= key
      if (body !== committedBody || key !== committedKey) {
        response.writeHead(409).end()
        return
      }
      if (loseReply) {
        request.socket.destroy()
        return
      }
      response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(receipt))
      answered.push(body)
    })
  })
  const pane = await legionPaneFixture({
    role: "reviewer",
    claimToken: "legion-legion-legion-208-reviewer",
  })
  try {
    const host = loopbackHost()
    const listening = Promise.withResolvers<void>()
    dispatch.once("error", listening.reject)
    dispatch.listen(0, host, listening.resolve)
    await listening.promise
    const address = dispatch.address()
    if (address === null || typeof address === "string") throw new Error("no Dispatch port")
    const env = {
      DISPATCH_URL: `http://${host}:${address.port}`,
      DISPATCH_TOKEN: token,
      LEGION_ISSUE: "LEGION-208",
    }
    await pane.writeTranscript()
    const ready = () => pane.daemonCalls.filter(({ path }) => path === "/legion/v1/claims/ready")
    const first = await pane.connect(env)
    await waitFor(async () => ready().length === 1, "the original pane to register", first.output)
    await expect(
      toolAnswer(first.client, "the legion tool's answer to the report whose reply was lost", {
        name: "legion",
        arguments: {
          op: "handoff_complete",
          summary,
          report,
          task_report: {
            run,
            launch: 2,
            binding_id: binding,
            report_write_route: "reports",
            after_receipt: afterReceipt,
            phase: "reviewing",
          },
        },
      }),
    ).rejects.toThrow("Dispatch did not confirm the task report.")
    expect(JSON.parse(committedBody ?? "null")).toEqual({
      launch: 2,
      binding_id: binding,
      after_receipt: afterReceipt,
      summary,
      commit,
      body: report,
    })
    expect(answered).toEqual([])
    expect(pane.daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/handoff/complete")

    await first.close()
    loseReply = false
    const restarted = await pane.connect(env)
    await waitFor(
      async () => ready().length === 2,
      "the replacement pane to register",
      restarted.output,
    )
    expect(ready().map(({ body }) => body)).toEqual([
      expect.objectContaining({ sessionId: SESSION }),
      expect.objectContaining({ sessionId: SESSION }),
    ])
    expect([...new Set(pane.instances)]).toEqual([
      expect.stringMatching(/^[0-9a-f]{32}$/),
      expect.stringMatching(/^[0-9a-f]{32}$/),
    ])
    await waitFor(
      async () => answered.length > 0,
      "the replacement pane to replay the report without a second tool call",
      () => `${answered.length} replay receipts sent\n${restarted.output()}`,
    )
    expect(answered).toEqual([committedBody ?? ""])
    expect(pane.daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/handoff/complete")
  } finally {
    dispatch.close()
    dispatch.closeAllConnections()
    await pane.close()
  }
})

test.each(["accepted", "refused"] as const)(
  "a Claude pane repeats a report after its %s answer is lost and the checkout moves",
  async (outcome) => {
    useRowGuard(45_000)
    const pane = await legionPaneFixture({
      role: "tester",
      claimToken: "legion-legion-legion-208-tester",
    })
    const run = "00000000-0000-4000-8000-000000000201"
    const binding = "00000000-0000-4000-8000-000000000202"
    const commit = "a".repeat(40)
    const summary = "Finished the assigned step."
    const token = fixtureSecret("dsp")
    const issue = "LEGION-208"
    const reportPath = `/api/v2/issues/${issue}/runs/${run}/reports`
    const refusal = { code: "RUN_REPORT_INPUT", error: "Correct the report input." }
    const refusalMessage = `${refusal.code}: ${refusal.error}`
    const receipt = {
      id: "00000000-0000-4000-8000-000000000203",
      issue,
      run,
      launch: 1,
      session: SESSION,
      summary,
      body: "",
      status: "accepted",
      commit,
    }
    const sent: Array<{ key: string; body: string }> = []
    const dispatch = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      async fetch(request) {
        if (request.method !== "PUT" || new URL(request.url).pathname !== reportPath) {
          return new Response(null, { status: 404 })
        }
        if (request.headers.get("authorization") !== `Bearer ${token}`) {
          return new Response(null, { status: 403 })
        }
        const key = request.headers.get("idempotency-key")
        if (!key) return new Response(null, { status: 400 })
        const body = await request.text()
        sent.push({ key, body })
        const original = sent[0]
        if (original?.key !== key || original.body !== body) {
          return Response.json(
            { code: "RUN_REPORT_CONFLICT", error: "report changed" },
            { status: 409 },
          )
        }
        return outcome === "accepted"
          ? Response.json(receipt)
          : Response.json(refusal, { status: 400 })
      },
    })
    try {
      const head = join(pane.root, "checkout-head")
      await writeFile(head, commit)
      await writeFile(
        join(pane.root, "jj"),
        '#!/bin/sh\nset -eu\n[ "$1" = "-R" ]\nshift 2\n' +
          '[ "$*" = "log -r @- --no-graph -T commit_id" ]\n' +
          'printf "read\\n" >> checkout-reads\nexec /bin/cat checkout-head\n',
        { mode: 0o700 },
      )
      const env = {
        DISPATCH_URL: dispatch.url.origin,
        DISPATCH_TOKEN: token,
        LEGION_ISSUE: issue,
        LEGION_WORKSPACE: pane.root,
        PATH: `${pane.root}:${process.env["PATH"] ?? ""}`,
      }
      const call = {
        name: "legion",
        arguments: {
          op: "handoff_complete",
          summary,
          task_report: {
            run,
            launch: 1,
            binding_id: binding,
            phase: "step",
            report_write_route: "reports",
          },
        },
      }
      const content = [{ type: "text", text: JSON.stringify(receipt) }]
      const ready = () => pane.daemonCalls.filter(({ path }) => path === "/legion/v1/claims/ready")
      await pane.writeTranscript()
      const first = await pane.connect(env)
      await waitFor(
        async () => ready().length === 1,
        "the reporting pane to register",
        first.output,
      )
      const dropped = Promise.withResolvers<unknown>()
      const forward = first.transport.onmessage
      first.transport.onmessage = (message) => {
        if ("result" in message || "error" in message) {
          dropped.resolve("result" in message ? message.result : message.error)
          return
        }
        forward?.(message)
      }
      const unanswered = toolAnswer(
        first.client,
        "the first tool call to lose its reply",
        call,
      ).then(
        (result) => ({ result }),
        (error: unknown) => ({ error: String(error) }),
      )
      const droppedReply = await settled("the pane to emit its reply", dropped.promise).catch(
        (error: unknown) => {
          throw new Error(
            `${String(error)}; Dispatch saw ${sent.length} writes; pane stderr: ${first.output()}`,
          )
        },
      )
      await first.close()
      expect(droppedReply).toEqual(
        outcome === "accepted"
          ? { content }
          : expect.objectContaining({ message: expect.stringContaining(refusalMessage) }),
      )
      expect(await unanswered).toEqual({ error: expect.stringContaining("Connection closed") })
      expect(sent).toHaveLength(1)
      expect(JSON.parse(sent[0]?.body ?? "null")).toEqual({
        launch: 1,
        binding_id: binding,
        summary,
        commit,
      })
      await writeFile(head, "b".repeat(40))

      const reopened = await pane.connect(env)
      await waitFor(
        async () => ready().length === 2,
        "the replacement to register",
        reopened.output,
      )
      const repeated = toolAnswer(reopened.client, "the repeated completion's tool reply", call)
      if (outcome === "accepted") await expect(repeated).resolves.toMatchObject({ content })
      else await expect(repeated).rejects.toThrow(refusalMessage)
      expect(sent).toHaveLength(2)
      expect(sent[1]).toEqual(sent[0])
      expect(await readFile(join(pane.root, "checkout-reads"), "utf8")).toBe("read\n")
      expect(pane.daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/handoff/complete")
    } finally {
      dispatch.stop(true)
      await pane.close()
    }
  },
)

test("a launcher-managed pane suppresses legacy phase reminders, excluded ops and replay", async () => {
  const pane = await legionPaneFixture()
  const { daemonCalls } = pane
  const launcherSocket = join(pane.root, "launcher.sock")
  const launcherConnections: Socket[] = []
  const launcher = createServer((socket: Socket) => {
    launcherConnections.push(socket)
  })
  await new Promise<void>((listening) => launcher.listen(launcherSocket, listening))

  try {
    const env = { [LAUNCHER_SOCKET_VARIABLE]: launcherSocket }
    const { client, output } = await pane.connect(env)

    const { tools } = await toolList(client)
    const names = tools.map(({ name }) => name)

    expect(names).toContain(LEGION_TOOL_NAME)
    expect(names).not.toContain(PHASE_HOOK_TOOL_NAME)

    const legionTool = tools.find(({ name }) => name === LEGION_TOOL_NAME)
    expect(legionTool).toBeDefined()
    const schema = legionTool?.inputSchema as { properties?: { op?: { enum?: string[] } } }
    const ops = schema.properties?.op?.enum ?? []
    for (const excluded of MANAGED_EXCLUDED_OPS) {
      expect(ops).not.toContain(excluded)
    }
    expect(ops).toContain("read_record")
    expect(ops).toContain("request_backward_move")
    expect(ops).toContain("read_build")
    expect(ops).toContain("report_defect")
    expect(ops).toContain("ready_for_update")
    expect(ops).toContain("acknowledge_wait")

    expect(legionTool?.description).not.toContain("handoff_complete")
    expect(legionTool?.description).not.toContain("declare_wait")

    for (const envoySpec of envoyToolSpecs) {
      expect(names).toContain(envoySpec.name)
    }

    await expect(
      toolAnswer(client, "the managed server's refusal of handoff_complete", {
        name: LEGION_TOOL_NAME,
        arguments: { op: "handoff_complete", summary: "done" },
      }),
    ).rejects.toThrow("the launcher owns report delivery")

    await expect(
      toolAnswer(client, "the managed server's refusal of declare_wait", {
        name: LEGION_TOOL_NAME,
        arguments: { op: "declare_wait", waiting_on: "review", wake_at: "2026-01-01T00:00:00Z" },
      }),
    ).rejects.toThrow("the launcher owns report delivery")

    await expect(
      toolAnswer(client, "the managed server's refusal of the phase hook", {
        name: PHASE_HOOK_TOOL_NAME,
        arguments: { event: "Stop" },
      }),
    ).rejects.toThrow()

    await pane.writeTranscript()
    await waitFor(
      async () => daemonCalls.some(({ path }) => path === "/legion/v1/claims/ready"),
      "the managed pane to register",
      output,
    )

    const record = await toolAnswer(client, "the managed server's answer to read_record", {
      name: LEGION_TOOL_NAME,
      arguments: { op: "read_record", issue: "LEGION-208" },
    })
    expect(record.content).toEqual([expect.objectContaining({ type: "text" })])

    const build = await toolAnswer(client, "the managed server's answer to read_build", {
      name: LEGION_TOOL_NAME,
      arguments: { op: "read_build" },
    })
    expect(build.content).toEqual([expect.objectContaining({ type: "text" })])
  } finally {
    for (const conn of launcherConnections) conn.destroy()
    launcher.close()
    await pane.close()
  }
})

test("a launcher-managed pane does not replay pending task reports left by an unmanaged session", async () => {
  const guardMs = 45_000
  useRowGuard(guardMs)
  const run = "00000000-0000-4000-8000-000000000201"
  const binding = "00000000-0000-4000-8000-000000000202"
  const afterReceipt = "00000000-0000-4000-8000-000000000203"
  const commit = "b".repeat(40)
  const report = JSON.stringify({ head: commit, note: "Managed review." })
  const summary = "Review passed."
  const reportPath = `/api/v2/issues/LEGION-208/runs/${run}/reports`
  const token = fixtureSecret("dsp")
  let loseReply = true
  const answered: string[] = []
  const dispatch = createHttpServer((request, response) => {
    if (request.method !== "PUT" || request.url !== reportPath) {
      response.writeHead(404).end()
      return
    }
    if (request.headers.authorization !== `Bearer ${token}`) {
      response.writeHead(403).end()
      return
    }
    let body = ""
    request.setEncoding("utf8")
    request.on("data", (chunk: string) => {
      body += chunk
    })
    request.on("end", () => {
      if (loseReply) {
        request.socket.destroy()
        return
      }
      response
        .writeHead(200, { "Content-Type": "application/json" })
        .end(JSON.stringify({ id: "receipt-201", issue: "LEGION-208", run, status: "accepted" }))
      answered.push(body)
    })
  })
  const pane = await legionPaneFixture({
    role: "reviewer",
    claimToken: "legion-legion-legion-208-reviewer",
  })
  const launcherSocket = join(pane.root, "launcher.sock")
  const launcherConnections: Socket[] = []
  const launcher = createServer((socket: Socket) => {
    launcherConnections.push(socket)
  })
  await new Promise<void>((listening) => launcher.listen(launcherSocket, listening))

  try {
    const host = loopbackHost()
    const listening = Promise.withResolvers<void>()
    dispatch.once("error", listening.reject)
    dispatch.listen(0, host, listening.resolve)
    await listening.promise
    const address = dispatch.address()
    if (address === null || typeof address === "string") throw new Error("no Dispatch port")
    const dispatchEnv = {
      DISPATCH_URL: `http://${host}:${address.port}`,
      DISPATCH_TOKEN: token,
      LEGION_ISSUE: "LEGION-208",
    }
    await pane.writeTranscript()
    const ready = () => pane.daemonCalls.filter(({ path }) => path === "/legion/v1/claims/ready")

    const first = await pane.connect(dispatchEnv)
    await waitFor(async () => ready().length === 1, "the unmanaged pane to register", first.output)
    await expect(
      toolAnswer(first.client, "the unmanaged report whose Dispatch reply was lost", {
        name: LEGION_TOOL_NAME,
        arguments: {
          op: "handoff_complete",
          summary,
          report,
          task_report: {
            run,
            launch: 2,
            binding_id: binding,
            report_write_route: "reports",
            after_receipt: afterReceipt,
            phase: "reviewing",
          },
        },
      }),
    ).rejects.toThrow("Dispatch did not confirm the task report.")
    expect(answered).toEqual([])

    await first.close()
    loseReply = false
    const managedEnv = { ...dispatchEnv, [LAUNCHER_SOCKET_VARIABLE]: launcherSocket }
    const restarted = await pane.connect(managedEnv)
    await waitFor(
      async () => ready().length === 2,
      "the managed replacement pane to register",
      restarted.output,
    )
    const build = await toolAnswer(
      restarted.client,
      "the managed replacement pane's answer to read_build after registration",
      { name: LEGION_TOOL_NAME, arguments: { op: "read_build" } },
    )
    expect(build.content).toEqual([expect.objectContaining({ type: "text" })])
    expect(answered).toEqual([])
  } finally {
    for (const conn of launcherConnections) conn.destroy()
    launcher.close()
    dispatch.close()
    dispatch.closeAllConnections()
    await pane.close()
  }
})
