import { afterEach, expect, test } from "bun:test"
import { spawn } from "node:child_process"
import { mkdirSync, writeFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { dirname, join, resolve } from "node:path"
import { createInterface } from "node:readline"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import {
  killProcess,
  type Owned,
  processEnded,
  processesWhere,
  runs,
} from "@legion/test-fixtures/process-end"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import pkg from "../package.json" with { type: "json" }
import { waitFor } from "./channel-session-harness"
import type { AgentRequest } from "./codex-launcher-agent-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const fixture = resolve(import.meta.dir, "codex-launcher-agent-fixture.ts")
const THREAD = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
const SUBAGENT = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"
const INFRA = "notifications.team.infra.all"
const ROLE = "legion-repo-1-implementer"
const prefix = "codex-launcher-agent"

const stops: (() => Promise<void> | void)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
}, 20_000)

const makeDirectory = temporaryDirectories(prefix, {
  root: socketRoot("the launcher's socket of codex-launcher-agent.test.ts", (parent) =>
    socketPathRefusal(join(parent, `${prefix}-XXXXXX`, "launcher.sock")),
  ),
})

async function launcherIn(root: string) {
  const path = join(root, "launcher.sock")
  const sockets = new Set<Socket>()
  const watchers: { socket: Socket; id: string }[] = []
  let state: Record<string, unknown> = { state: "not-open" }
  const server = createServer((socket) => {
    sockets.add(socket)
    socket.on("error", () => undefined)
    createInterface({ input: socket }).on("line", (text) => {
      const line: { id: string; kind?: string } = JSON.parse(text)
      if (line.kind !== "conversation") return
      watchers.push({ socket, id: line.id })
      socket.write(`${JSON.stringify({ id: line.id, ...state })}\n`)
    })
  })
  const listening = Promise.withResolvers<void>()
  server.listen(path, listening.resolve)
  await listening.promise
  stops.push(() => {
    for (const socket of sockets) socket.destroy()
    server.close()
  })
  return {
    path,
    watchers,
    open(conversation: string, cwd: string) {
      state = { state: "open", conversation, cwd }
      for (const { socket, id } of watchers) socket.write(`${JSON.stringify({ id, ...state })}\n`)
    },
  }
}

function programIn(root: string) {
  const path = join(root, "agent.sock")
  const asked: string[] = []
  const answers: Response[] = []
  const server = Bun.serve({
    unix: path,
    fetch: async (request) => {
      const { pathname } = new URL(request.url)
      asked.push(`${request.method} ${pathname} ${await request.text()}`.trim())
      return answers.shift() ?? Response.json({ error: "no answer is left" }, { status: 500 })
    },
  })
  stops.push(() => server.stop(true))
  return { path, asked, answers }
}

async function codexUnderALauncher({ refused }: { readonly refused?: string } = {}) {
  const root = makeDirectory()
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", "register.json"),
      "utf8",
    ),
  )
  const claims: { path: string; body: unknown }[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const path = new URL(request.url).pathname
      claims.push({ path, body })
      if (refused !== undefined && path.endsWith(refused))
        return Response.json({ error: "the claim has another agent" }, { status: 409 })
      return path.endsWith("/register")
        ? Response.json(registered)
        : new Response(null, { status: 204 })
    },
  })
  const heard: { request: string; body: unknown }[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const text = await request.text()
      const body = text === "" ? undefined : JSON.parse(text)
      const path = new URL(request.url).pathname
      heard.push({ request: `${request.method} ${path}`, body })
      if (path !== "/v1/messages/send")
        return Response.json({ error: "not found" }, { status: 404 })
      return Response.json({
        event_id: "evt-sent",
        source_event_id: "evt-sent",
        trace_id: "trace-sent",
        source: "agent",
        source_session: body.source_session,
        topic: `notifications.agent.${body.target_session}`,
        dedupe_key: "delivery-evt-sent",
        issued_at: 1_760_000_000_000,
        payload_summary: body.message,
        recipient: body.target_session,
        recipient_state: "live",
        state: "connected",
      })
    },
  })
  stops.push(
    () => daemon.stop(true),
    () => listener.stop(true),
  )
  const launcher = await launcherIn(root)
  const program = programIn(root)
  const codexHome = join(root, "codex")
  const work = join(root, "work")
  mkdirSync(codexHome, { recursive: true })
  mkdirSync(work, { recursive: true })
  const bootToken = fixtureSecret("boot")
  const tokenFile = join(root, "boot-token")
  writeFileSync(tokenFile, `${bootToken}\n`)
  const env: Record<string, string> = {
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    CODEX_HOME: codexHome,
    XDG_STATE_HOME: join(root, "state"),
    ENVOY_URL: listener.url.origin,
    ENVOY_NATS_URL: "nats://127.0.0.1:9",
    ENVOY_INBOUND: "off",
    ENVOY_LAUNCHER_SOCKET: launcher.path,
    ENVOY_AGENT_SOCKET: program.path,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_DAEMON_URL: daemon.url.origin,
    ...NO_TRANSPILER_CACHE,
  }
  const start = (without?: string) => {
    const agent = startAgent(
      root,
      work,
      Object.fromEntries(Object.entries(env).filter(([name]) => name !== without)),
    )
    stops.push(agent.end)
    return agent
  }
  return { bootToken, claims, heard, launcher, program, registered, start, work }
}

interface AgentEvent {
  readonly process?: "adapter" | "codex" | "server"
  readonly pid?: number
  readonly adapterEnded?: string | number
  readonly reaperSignalled?: boolean
  readonly id?: number
  readonly answer?: unknown
  readonly error?: string
}

function startAgent(root: string, work: string, env: Record<string, string>) {
  const adapterProgram = join(root, "codex-acp", "dist", "index.js")
  mkdirSync(dirname(adapterProgram), { recursive: true })
  writeFileSync(adapterProgram, '"$1" "$2"\nexit 0\n')
  const reaper = spawn(process.execPath, [fixture, adapterProgram], { cwd: work, env })
  const events: AgentEvent[] = []
  const processes: { name: string; owned: Owned }[] = []
  const own = (name: string, pid: number | undefined): void => {
    for (const owned of processesWhere((other) => other === pid)) processes.push({ name, owned })
  }
  own("reaper", reaper.pid)
  let stderr = ""
  reaper.stderr.on("data", (chunk) => {
    stderr += String(chunk)
  })
  createInterface({ input: reaper.stdout }).on("line", (line) => {
    const event: AgentEvent = JSON.parse(line)
    if (event.process !== undefined) own(event.process, event.pid)
    events.push(event)
  })
  const output = () => `${JSON.stringify(events)} ${stderr}`
  const find = async (what: string, match: (event: AgentEvent) => boolean) => {
    await waitFor(async () => events.some(match), what, output)
    return events.find(match) ?? {}
  }
  const processOf = async (name: "adapter" | "codex" | "server"): Promise<Owned> => {
    await find(`the start of the ${name}`, (event) => event.process === name)
    const found = processes.find((known) => known.name === name)
    if (found === undefined) throw new Error(`the ${name} ended before its start was read`)
    return found.owned
  }
  let asked = 0
  const ask = async (request: Omit<AgentRequest, "id">): Promise<AgentEvent> => {
    asked += 1
    const id = asked
    reaper.stdin.write(`${JSON.stringify({ id, ...request })}\n`)
    return await find(`the answer of server ${request.server}`, (event) => event.id === id)
  }
  return {
    output,
    processOf,
    signalled: () => events.some(({ reaperSignalled }) => reaperSignalled === true),
    adapterEnd: async () =>
      (await find("the end of the adapter", (event) => "adapterEnded" in event)).adapterEnded,
    startServer: () => ask({ server: 0 }),
    call: (
      tool: string,
      args: Record<string, unknown> = {},
      { server = 0, thread = THREAD }: { readonly server?: number; readonly thread?: string } = {},
    ) => ask({ server, call: { thread, tool, args } }),
    async end(): Promise<void> {
      reaper.stdin.end()
      for (const { owned } of processes.toReversed()) {
        killProcess(owned)
        await processEnded(owned.pid)
      }
    },
  }
}

async function readyAgent() {
  const run = await codexUnderALauncher()
  const agent = run.start()
  run.launcher.open(THREAD, run.work)
  expect((await agent.startServer()).error).toBeUndefined()
  await waitFor(
    async () => run.claims.some(({ path }) => path === "/legion/v1/claims/ready"),
    "the agent to say it is ready",
    agent.output,
  )
  return { ...run, agent }
}

test("the agent registers once, for the conversation that the launcher names, and each thread's tools act as it", async () => {
  const { bootToken, claims, heard, launcher, program, registered, start, work } =
    await codexUnderALauncher()
  const agent = start()
  await agent.startServer()
  await waitFor(
    async () => launcher.watchers.length > 0,
    "the server to ask the launcher for the conversation",
    agent.output,
  )
  const early = await agent.call("envoy_whoami")
  expect(early.error).toContain("Envoy is not ready: the launcher has not opened the conversation")
  expect(claims).toEqual([])
  launcher.open(THREAD, work)
  await waitFor(
    async () => claims.some(({ path }) => path === "/legion/v1/claims/ready"),
    "the agent to say it is ready",
    agent.output,
  )
  for (const caller of [
    { server: 0, thread: THREAD },
    { server: 1, thread: SUBAGENT },
  ]) {
    const { answer } = await agent.call("envoy_whoami", {}, caller)
    expect(answer).toMatchObject({ session_id: THREAD, dir: work })
  }
  expect(claims).toEqual([
    {
      path: "/legion/v1/claims/register",
      body: {
        bootToken,
        sessionId: THREAD,
        agentId: THREAD,
        pluginContract: daemonContract(pkg, import.meta.dir),
      },
    },
    {
      path: "/legion/v1/claims/ready",
      body: {
        claimToken: registered["claimToken"],
        sessionId: THREAD,
        secret: registered["secret"],
        generation: registered["generation"],
      },
    },
  ])
  expect(heard).toEqual([])
  expect(program.asked).toEqual([])
  expect(runs(await agent.processOf("adapter"))).toBe(true)
  expect(agent.signalled()).toBe(false)
})

test("the tools of topics, role and inbox ask Envoy's program, and its refusal is the tool's error", async () => {
  const { agent, heard, program } = await readyAgent()
  const topics = [
    { topic: `notifications.agent.${THREAD}`, source: "registry" },
    { topic: INFRA, source: "live" },
  ]
  const subscribed = { added: [INFRA], already: [], refused: [], warnings: ["one warning"] }
  const unsubscribed = { removed: [INFRA], kept: [] }
  const message = { id: "m-1", from: "agent:ses_other", text: "Use main.", state: "saved" }
  const row = { machine_id: "machine", dir: "/work", registration_error: "not connected" }
  const cases = [
    {
      tool: "envoy_subscribe",
      args: { topics: ["team.infra.all"] },
      asks: `POST /subscribe {"topics":["${INFRA}"]}`,
      said: subscribed,
      answer: subscribed,
    },
    {
      tool: "envoy_unsubscribe",
      args: { topics: ["team.infra.all"] },
      asks: `POST /unsubscribe {"topics":["${INFRA}"]}`,
      said: unsubscribed,
      answer: unsubscribed,
    },
    {
      tool: "envoy_list",
      args: {},
      asks: "GET /session",
      said: { ...row, session: THREAD, topics },
      answer: {
        ...row,
        session_id: THREAD,
        topics: [`notifications.agent.${THREAD}`, INFRA],
        interests: topics,
      },
    },
    {
      tool: "envoy_inbox",
      args: {},
      asks: "GET /inbox",
      said: { messages: [message] },
      answer: [message],
    },
    {
      tool: "envoy_role_set",
      args: { role: ROLE },
      asks: `POST /role {"role":"${ROLE}"}`,
      said: { role: ROLE, released: "infra-lead", warnings: [] },
      answer: { role: ROLE, released: "infra-lead", warnings: [] },
    },
  ]
  const none = await agent.call("envoy_unsubscribe", { topics: [] })
  expect(none.answer).toEqual({ removed: [], kept: [] })
  expect(program.asked).toEqual([])
  for (const { tool, args, said, answer } of cases) {
    program.answers.push(
      Response.json(said),
      Response.json({ code: "refused", error: `no ${tool} now` }, { status: 409 }),
    )
    expect((await agent.call(tool, args)).answer).toEqual(answer)
    expect((await agent.call(tool, args)).error).toContain(`no ${tool} now`)
  }
  expect(program.asked).toEqual(cases.flatMap(({ asks }) => [asks, asks]))
  expect(heard).toEqual([])
})

test("envoy_send goes to the listener with the conversation as its sender", async () => {
  const { agent, heard, program } = await readyAgent()
  const sent = await agent.call("envoy_send", { session_id: SUBAGENT, message: "Use main." })
  expect(sent.answer).toMatchObject({ event_id: "evt-sent", recipient: SUBAGENT })
  expect(heard).toEqual([
    {
      request: "POST /v1/messages/send",
      body: expect.objectContaining({
        source_session: THREAD,
        target_session: SUBAGENT,
        message: "Use main.",
      }),
    },
  ])
  expect(program.asked).toEqual([])
})

test("an agent without Envoy's program registers, and the tools that need it say so", async () => {
  const { claims, launcher, start, work } = await codexUnderALauncher()
  launcher.open(THREAD, work)
  const agent = start("ENVOY_AGENT_SOCKET")
  await agent.startServer()
  await waitFor(
    async () => claims.some(({ path }) => path === "/legion/v1/claims/ready"),
    "the agent to say it is ready",
    agent.output,
  )
  expect((await agent.call("envoy_list")).error).toContain(
    "Envoy's program beside the agent cannot be asked: ENVOY_AGENT_SOCKET is not set",
  )
})

test("an agent that cannot take its claim ends its adapter, which would start another Codex, and names why", async () => {
  const { claims, launcher, start, work } = await codexUnderALauncher()
  launcher.open(THREAD, work)
  const agent = start("LEGION_DAEMON_URL")
  const connected = agent.startServer()
  expect(await agent.adapterEnd()).toBe("SIGTERM")
  await connected
  await processEnded((await agent.processOf("server")).pid)
  expect(agent.output()).toContain("LEGION_DAEMON_URL is required for Legion")
  expect(agent.output()).toContain("stopping the agent so the daemon launches it again")
  expect(agent.signalled()).toBe(false)
  expect(claims).toEqual([])
})

test.each(["/claims/register", "/claims/ready"])(
  "an agent whose daemon refuses %s ends its adapter",
  async (refused) => {
    const { claims, launcher, start, work } = await codexUnderALauncher({ refused })
    launcher.open(THREAD, work)
    const agent = start()
    const connected = agent.startServer()
    expect(await agent.adapterEnd()).toBe("SIGTERM")
    await connected
    await processEnded((await agent.processOf("server")).pid)
    expect(claims.at(-1)?.path).toEndWith(refused)
    expect(agent.signalled()).toBe(false)
  },
)

test.each([
  { ends: "after the server started", codexRuns: false },
  { ends: "before the server started", codexRuns: true },
])(
  "a refused claim signals no process that adopted Codex: its adapter ended $ends",
  async ({ codexRuns }) => {
    const { launcher, start, work } = await codexUnderALauncher()
    const agent = start("LEGION_DAEMON_URL")
    const codex = await agent.processOf("codex")
    if (!codexRuns) {
      await agent.startServer()
      await waitFor(
        async () => launcher.watchers.length > 0,
        "the server to ask the launcher for the conversation",
        agent.output,
      )
    }
    killProcess(await agent.processOf("adapter"))
    expect(await agent.adapterEnd()).toBe("SIGKILL")
    if (codexRuns) await agent.startServer()
    launcher.open(THREAD, work)
    const server = await agent.processOf("server")
    await waitFor(
      async () => agent.signalled() || !runs(server),
      "the server to end after its claim was refused",
      agent.output,
    )
    expect(agent.signalled()).toBe(false)
    expect(agent.output()).toContain("LEGION_DAEMON_URL is required for Legion")
    if (!codexRuns) await processEnded(codex.pid)
    expect(runs(codex)).toBe(codexRuns)
  },
)
