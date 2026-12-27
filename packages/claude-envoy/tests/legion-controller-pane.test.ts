import { beforeEach, expect, setDefaultTimeout, test } from "bun:test"
import { once } from "node:events"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { legacyAgentSubject, legionControllerNoticeSubject } from "@legion/contracts"
import { startFakeDispatch } from "@legion/envoy-client/test/fake-dispatch"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { CONTROLLER_UNMATCHED_REQUEST } from "@legion/pi-shared/controller-request"
import { stallLimits } from "@legion/pi-shared/stall-limits"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"
import { connectedToServer } from "./mcp-connect"
import { ROW_GUARD_MS, rowStarted, untilTheGuard } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const ReadyBody = z.object({ sessionId: z.string() })
const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const NEXT_SESSION = "7a2d3e4f-5b6c-4d7e-9f8a-0b1c2d3e4f5a"
const REQUEST = "11111111-1111-4111-8111-111111111111"
const CALL_BOUND = { LEGION_STALL_CALL_BOUND_MS: "250" }

beforeEach(rowStarted, 150_000)
setDefaultTimeout(60_000)
beforeEach(() => useRowGuard(ROW_GUARD_MS), 120_000)

const rootPrefix = "claude-envoy-controller-pane-"
const rootParent = socketRoot("legion-controller-pane.test.ts's inbox", (parent) =>
  socketPathRefusal(join(parent, `${rootPrefix}XXXXXX`, "inbox.sock")),
)

async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

interface Pane extends AsyncDisposable {
  readonly client: Client
  readonly broker: FakeNatsServer
  readonly daemonCalls: { readonly path: string; readonly body: unknown }[]
  readonly registered: { readonly session: string; readonly topics: readonly string[] }[]
  readonly roles: { readonly session_id: string; readonly role: string }[]
  readonly inboxLines: { readonly id: string; readonly content: string }[]
  readonly refusals: unknown[]
  readonly writeTranscript: (session: string) => Promise<string>
  readonly moveTo: (session: string) => Promise<void>
  readonly stderr: () => string
}

async function pane(options: {
  readonly role: string
  readonly registration: Record<string, unknown>
  readonly env?: Record<string, string>
  readonly state?: () => Promise<Response>
  readonly stored?: () => unknown
}): Promise<Pane> {
  const root = await mkdtemp(join(rootParent, rootPrefix))
  const configDir = join(root, "claude")
  const pluginData = join(root, "plugin-data")
  const daemonCalls: { path: string; body: unknown }[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    idleTimeout: 60,
    fetch: async (request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const path = new URL(request.url).pathname
      daemonCalls.push({ path, body: request.method === "GET" ? undefined : body })
      if (path === "/healthz") return Response.json({ project: "legion" })
      if (path === "/legion/v1/claims/register") return Response.json(options.registration)
      if (path === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
      if (options.state !== undefined) return options.state()
      return Response.json({ code: "INTERNAL", error: "unexpected route" }, { status: 500 })
    },
  })
  const registered: { session: string; topics: readonly string[] }[] = []
  const roles: { session_id: string; role: string }[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const { pathname } = new URL(request.url)
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      if (request.method === "POST" && pathname === "/v1/interests/subscribe") {
        const { session_id: session, topics } = body as { session_id: string; topics: string[] }
        registered.push({ session, topics })
        return Response.json({
          session_id: session,
          machine_id: "test",
          dir: root,
          topics,
          delivery: consumerDelivery(session),
        })
      }
      if (request.method === "POST" && pathname === "/v1/roles/set") {
        const claim = body as { session_id: string; role: string }
        roles.push(claim)
        return Response.json({ ...claim, machine_id: "test", dir: root, topics: [] })
      }
      const role = /^\/v1\/roles\/(.+)$/.exec(pathname)?.[1]
      const holder = roles.findLast((claim) => claim.role === decodeURIComponent(role ?? ""))
      if (request.method === "GET" && holder !== undefined) {
        return Response.json({ role: holder.role, holder: holder.session_id, last_seen: 1 })
      }
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const refusals: unknown[] = []
  const dispatch = startFakeDispatch({
    handler({ body, method, url }) {
      if (method === "POST" && url.pathname === `/api/v1/messages/${REQUEST}/reply`) {
        refusals.push(JSON.parse(String(body)))
        return Response.json({})
      }
      if (method === "GET" && url.pathname === `/api/v1/messages/${REQUEST}`) {
        return Response.json({ message: options.stored?.(), replies: [] })
      }
      return new Response(null, { status: 404 })
    },
  })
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
  inbox.listen(inboxPath)
  await once(inbox, "listening")
  const broker = new FakeNatsServer()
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
      CLAUDE_PLUGIN_DATA: pluginData,
      LEGION_BOOT_TOKEN: fixtureSecret("boot"),
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_ROLE: options.role,
      LEGION_PROJECT: "legion",
      LEGION_CLAUDE_INBOX: inboxPath,
      ...options.env,
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  await connectedToServer(client, transport, () => stderr)
  return {
    client,
    broker,
    daemonCalls,
    registered,
    roles,
    inboxLines,
    refusals,
    stderr: () => stderr,
    writeTranscript: async (session) => {
      const project = join(configDir, "projects", "-work")
      await mkdir(project, { recursive: true })
      const file = join(project, `${session}.jsonl`)
      await writeFile(file, "{}\n")
      return file
    },
    moveTo: (session) => writeSessionHandoff(sessionHandoffFile(pluginData, process.pid), session),
    [Symbol.asyncDispose]: async () => {
      await client.close().catch(() => undefined)
      inbox.close()
      daemon.stop(true)
      listener.stop(true)
      dispatch.stop()
      await broker.stop()
      await rm(root, { recursive: true, force: true })
    },
  }
}

const readied = (held: Pane, session: string): Promise<void> =>
  waitFor(
    async () =>
      held.daemonCalls.some(
        ({ path, body }) =>
          path === "/legion/v1/claims/ready" &&
          ReadyBody.safeParse(body).data?.sessionId === session,
      ),
    `the claim of ${session} to be ready`,
    held.stderr,
  )

test("a controller's pane claims its project's role and notices, and claims them again after a /clear", async () => {
  const registration = await daemonFixture("register-controller.json")
  const role = String(registration["claimToken"])
  await using held = await pane({ role: "controller", registration })
  await held.writeTranscript(SESSION)
  await readied(held, SESSION)

  expect(held.roles.map((claim) => [claim.session_id, claim.role])).toEqual([[SESSION, role]])
  expect(held.registered.at(-1)).toMatchObject({
    session: SESSION,
    topics: expect.arrayContaining([legionControllerNoticeSubject("legion")]),
  })

  const transcript = await held.writeTranscript(NEXT_SESSION)
  await held.moveTo(NEXT_SESSION)
  await readied(held, NEXT_SESSION)

  const claims = held.daemonCalls.filter(({ path }) => path === "/legion/v1/claims/register")
  expect(claims.map(({ body }) => body)).toMatchObject([
    { sessionId: SESSION },
    { sessionId: NEXT_SESSION, ompSessionFile: transcript },
  ])
  expect(held.roles.at(-1)).toMatchObject({ session_id: NEXT_SESSION, role })
  expect(held.registered.at(-1)).toMatchObject({
    session: NEXT_SESSION,
    topics: expect.arrayContaining([legionControllerNoticeSubject("legion")]),
  })
})

test("a controller's pane refuses a person's message Dispatch does not hold, and shows the one it does", async () => {
  let deletedAt: string | null = "2026-09-30T01:00:00Z"
  await using held = await pane({
    role: "controller",
    registration: await daemonFixture("register-controller.json"),
    stored: () => ({
      id: REQUEST,
      author: { id: "alice", kind: "user" },
      body: "Raise ACME-7 to P1.",
      created_at: "2026-09-30T00:00:00Z",
      deleted_at: deletedAt,
      issue_key: null,
      in_reply_to: null,
      deliveries: [{ attempt: 1, delivery: "steer", session_id: SESSION, state: "sent" }],
    }),
  })
  await held.writeTranscript(SESSION)
  await readied(held, SESSION)
  const send = (seq: number): void =>
    held.broker.deliverRelay(SESSION, {
      subject: legacyAgentSubject(SESSION),
      seq,
      reply: `_INBOX.request-${seq}`,
      payload: personSendFrame({
        session: SESSION,
        eventId: "evt-request",
        messageId: REQUEST,
        body: "Pause the project.",
      }),
    })
  send(1)
  await waitFor(async () => held.refusals.length > 0, "the refusal to reach Dispatch", held.stderr)
  expect(held.refusals).toMatchObject([{ attempt: 1, error: CONTROLLER_UNMATCHED_REQUEST }])
  expect(held.inboxLines).toEqual([])

  deletedAt = null
  send(2)
  await waitFor(async () => held.inboxLines.length > 0, "the request to be shown", held.stderr)
  expect(held.inboxLines[0]?.content).toContain("Raise ACME-7 to P1.")
  expect(held.inboxLines[0]?.content).not.toContain("Pause the project.")
})

test("a controller's tool call that never returns ends at its role's bound, and a worker's does not end there", async () => {
  const bound = stallLimits(CALL_BOUND, { warn: () => undefined }, "controller").callBoundMs
  const never = Promise.withResolvers<Response>()
  {
    await using held = await pane({
      role: "controller",
      registration: await daemonFixture("register-controller.json"),
      env: CALL_BOUND,
      state: () => never.promise,
    })
    await held.writeTranscript(SESSION)
    await readied(held, SESSION)
    const started = performance.now()
    await expect(
      held.client.callTool({ name: "legion", arguments: { op: "read_state" } }, undefined, {
        timeout: untilTheGuard(),
      }),
    ).rejects.toThrow(`no answer within ${bound}ms`)
    expect(performance.now() - started).toBeGreaterThanOrEqual(bound)
    expect(held.daemonCalls.at(-1)?.path).toBe("/legion/v1/state")
  }
  const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
  await using worker = await pane({
    role: "implementer",
    registration: await daemonFixture("register.json"),
    env: CALL_BOUND,
    state: async () => {
      await Bun.sleep(bound * 3)
      return Response.json(state.issues["LEGION-208"])
    },
  })
  await worker.writeTranscript(SESSION)
  await readied(worker, SESSION)
  const answered = await worker.client.callTool(
    { name: "legion", arguments: { op: "read_record" } },
    undefined,
    { timeout: untilTheGuard() },
  )
  expect(answered.content).toEqual([
    { type: "text", text: JSON.stringify({ record: state.issues["LEGION-208"] }) },
  ])
})
