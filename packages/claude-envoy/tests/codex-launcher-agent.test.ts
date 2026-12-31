import { afterEach, expect, setDefaultTimeout, test } from "bun:test"
import { spawn } from "node:child_process"
import { mkdirSync, writeFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { dirname, join, resolve } from "node:path"
import { createInterface } from "node:readline"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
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
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

setDefaultTimeout(HANG_GUARD_MS)

const fixture = resolve(import.meta.dir, "codex-launcher-agent-fixture.ts")
const THREAD = "01a2c97f-6971-7421-a771-a933065b12fb"
const SUBAGENT = "01a2c97f-7000-7421-a771-a933065b12fb"
const prefix = "codex-launcher-agent"
const makeDirectory = temporaryDirectories(prefix, {
  root: socketRoot("the launcher's socket of codex-launcher-agent.test.ts", (parent) =>
    socketPathRefusal(join(parent, `${prefix}-XXXXXX`, "launcher.sock")),
  ),
})

const stops: (() => Promise<void> | void)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
}, 20_000)

async function launcherOf(root: string, notesAnEnd: boolean) {
  const path = join(root, "launcher.sock")
  const endings: string[] = []
  const watchers: { socket: Socket; id: string }[] = []
  let state: Record<string, unknown> = { state: "not-open" }
  const server = createServer((socket) => {
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("error", () => undefined)
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as {
          id: string
          kind?: string
          reason?: string
        }
        buffered = buffered.slice(end + 1)
        if (line.kind === "ending") {
          endings.push(line.reason ?? "")
          if (notesAnEnd) socket.write(`${JSON.stringify({ id: line.id, state: "noted" })}\n`)
        }
        if (line.kind !== "conversation") continue
        watchers.push({ socket, id: line.id })
        socket.write(`${JSON.stringify({ id: line.id, ...state })}\n`)
      }
    })
  })
  const listening = Promise.withResolvers<void>()
  server.listen(path, listening.resolve)
  await listening.promise
  stops.push(() => {
    for (const { socket } of watchers) socket.destroy()
    server.close()
  })
  return {
    path,
    endings,
    watchers,
    tell(next: Record<string, unknown>) {
      state = next
      for (const { socket, id } of watchers) socket.write(`${JSON.stringify({ id, ...next })}\n`)
    },
  }
}

/**
 * An agent whose daemon refuses each request at a path that ends with `refused`, and whose role the
 * live session `heldBy` holds.
 */
async function codexUnderALauncher({
  refused,
  heldBy,
  notesAnEnd = true,
}: {
  refused?: string
  heldBy?: string
  notesAnEnd?: boolean
} = {}) {
  const root = makeDirectory()
  const registered = JSON.parse(
    await readFile(
      resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", "register.json"),
      "utf8",
    ),
  ) as Record<string, unknown>
  const calls: { path: string; body: unknown }[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const path = new URL(request.url).pathname
      calls.push({ path, body })
      if (refused !== undefined && path.endsWith(refused))
        return Response.json({ error: "the claim has another agent" }, { status: 409 })
      return path.endsWith("/register")
        ? Response.json(registered)
        : new Response(null, { status: 204 })
    },
  })
  const roles: Record<string, unknown>[] = []
  const subscribed: string[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const path = new URL(request.url).pathname
      if (request.method !== "POST" || path !== "/v1/roles/set") {
        subscribed.push(`${request.method} ${path}`)
        return Response.json({ error: "not found" }, { status: 404 })
      }
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      roles.push(body as Record<string, unknown>)
      if (heldBy !== undefined)
        return Response.json(
          { error: `role is held by ${heldBy}`, role: registered["claimToken"], holder: heldBy },
          { status: 409 },
        )
      if (roles.length === 1)
        return Response.json({ error: "session is not registered" }, { status: 404 })
      return Response.json({ session_id: THREAD, machine_id: "test", dir: root, topics: [] })
    },
  })
  stops.push(
    () => daemon.stop(true),
    () => listener.stop(true),
  )
  const launcher = await launcherOf(root, notesAnEnd)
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
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000",
    ...NO_TRANSPILER_CACHE,
  }
  const start = (without: string[] = []) => {
    const agent = startAgent(
      root,
      work,
      Object.fromEntries(Object.entries(env).filter(([name]) => !without.includes(name))),
    )
    stops.push(agent.end)
    return agent
  }
  return { bootToken, calls, launcher, registered, roles, start, subscribed, work }
}

interface AgentEvent {
  readonly process?: "adapter" | "codex" | "server"
  readonly pid?: number
  readonly adapterEnded?: string | number
  readonly reaperSignalled?: boolean
  readonly id?: number
  readonly answer?: string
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
    const event = JSON.parse(line) as AgentEvent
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
  return {
    find,
    output,
    processOf,
    signalled: () => events.some(({ reaperSignalled }) => reaperSignalled === true),
    async ask(server: number, threadId?: string): Promise<AgentEvent> {
      asked += 1
      const id = asked
      reaper.stdin.write(`${JSON.stringify({ id, server, threadId })}\n`)
      return await find(`the answer of server ${server}`, (event) => event.id === id)
    },
    async end(): Promise<void> {
      reaper.stdin.end()
      for (const { owned } of processes.toReversed()) {
        killProcess(owned)
        await processEnded(owned.pid)
      }
    },
  }
}

test("an agent that the launcher runs registers its claim, says ready and takes its role once Envoy's program has its session", async () => {
  const { bootToken, calls, launcher, registered, roles, start, subscribed, work } =
    await codexUnderALauncher()
  const agent = start()
  const { output } = agent
  expect((await agent.ask(0)).error).toBeUndefined()
  await waitFor(
    async () => launcher.watchers.length > 0,
    "the server to ask the launcher for the conversation",
    output,
  )
  expect(calls).toEqual([])
  launcher.tell({ state: "open", conversation: THREAD, cwd: work })
  await waitFor(
    async () => calls.some(({ path }) => path === "/legion/v1/claims/ready"),
    "the agent to say it is ready",
    output,
  )
  expect(calls).toEqual([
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
  expect(roles).toEqual([])
  launcher.tell({ state: "open", conversation: THREAD, cwd: work, turn: "turn-1" })
  await waitFor(async () => roles.length > 1, "the agent to ask for its role again", output)
  const claim = { session_id: THREAD, role: registered["claimToken"], soft: true }
  expect(roles).toMatchObject([claim, claim])
  expect(subscribed).toEqual([])
  expect(runs(await agent.processOf("adapter"))).toBe(true)
  expect(agent.signalled()).toBe(false)
})

test("the Envoy tools of each thread act as the agent's session, and one server registers the claim", async () => {
  const { calls, launcher, start, work } = await codexUnderALauncher()
  const agent = start()
  expect((await agent.ask(0, THREAD)).error).toContain("not ready")
  launcher.tell({ state: "open", conversation: THREAD, cwd: work })
  await waitFor(
    async () => calls.some(({ path }) => path === "/legion/v1/claims/ready"),
    "the agent to say it is ready",
    agent.output,
  )
  for (const { answer, error } of [
    await agent.ask(0, THREAD),
    await agent.ask(1, SUBAGENT),
    await agent.ask(1, THREAD),
  ]) {
    expect(error).toBeUndefined()
    expect(answer).toContain(THREAD)
    expect(answer).toContain(work)
    expect(answer).not.toContain(SUBAGENT)
  }
  expect(calls.filter(({ path }) => path.endsWith("/register"))).toHaveLength(1)
})

test("an agent that cannot take its claim ends its adapter, which would start another Codex, and names why", async () => {
  const { calls, launcher, start, work } = await codexUnderALauncher()
  launcher.tell({ state: "open", conversation: THREAD, cwd: work })
  const agent = start(["LEGION_DAEMON_URL"])
  const connected = agent.ask(0)
  const ended = await agent.find("the end of the adapter", (event) => "adapterEnded" in event)
  expect(ended.adapterEnded).toBe("SIGTERM")
  await connected
  await processEnded((await agent.processOf("server")).pid)
  expect(agent.output()).toContain("LEGION_DAEMON_URL is required for Legion")
  expect(agent.output()).toContain("stopping the agent so the daemon launches it again")
  expect(launcher.endings).toEqual([
    expect.stringContaining("LEGION_DAEMON_URL is required for Legion"),
  ])
  expect(agent.signalled()).toBe(false)
  expect(calls).toEqual([])
})

test.each([
  { launcherIs: "of this release", notesAnEnd: true },
  { launcherIs: "older and gives no answer", notesAnEnd: false },
])(
  "an agent whose role another live session holds ends at its first turn: its launcher is $launcherIs",
  async ({ notesAnEnd }) => {
    const { launcher, start, work } = await codexUnderALauncher({ heldBy: SUBAGENT, notesAnEnd })
    launcher.tell({ state: "open", conversation: THREAD, cwd: work, turn: "turn-1" })
    const agent = start()
    const connected = agent.ask(0)
    const ended = await agent.find("the end of the adapter", (event) => "adapterEnded" in event)
    expect(ended.adapterEnded).toBe("SIGTERM")
    await connected
    await processEnded((await agent.processOf("server")).pid)
    expect(launcher.endings).toEqual([
      expect.stringContaining(`is held by live session ${SUBAGENT}`),
    ])
  },
)

// If this regresses, Codex goes on with a task that the daemon has given to another agent.
test.each(["/claims/register", "/claims/ready"])(
  "an agent whose daemon refuses %s ends its adapter",
  async (refused) => {
    const { calls, launcher, start, work } = await codexUnderALauncher({ refused })
    launcher.tell({ state: "open", conversation: THREAD, cwd: work })
    const agent = start()
    const connected = agent.ask(0)
    const ended = await agent.find("the end of the adapter", (event) => "adapterEnded" in event)
    expect(ended.adapterEnded).toBe("SIGTERM")
    await connected
    await processEnded((await agent.processOf("server")).pid)
    expect(calls.at(-1)?.path).toEndWith(refused)
    expect(agent.signalled()).toBe(false)
  },
)

test("a turn that ended before the server looked counts as the agent's first turn", async () => {
  const { launcher, roles, start, work } = await codexUnderALauncher()
  const ended = { turn: "turn-1", messages: [], reason: "completed", at: "2026-12-31T12:00:00Z" }
  launcher.tell({ state: "open", conversation: THREAD, cwd: work, ended })
  const agent = start()
  expect((await agent.ask(0)).error).toBeUndefined()
  await waitFor(async () => roles.length > 1, "the agent to ask for its role", agent.output)
  expect(roles.at(-1)).toMatchObject({ session_id: THREAD })
})

test.each([
  { ends: "after the server started", codexRuns: false },
  { ends: "before the server started", codexRuns: true },
])(
  "a refused claim signals no process that adopted Codex: its adapter ended $ends",
  async ({ codexRuns }) => {
    const { launcher, start, work } = await codexUnderALauncher()
    const agent = start(["LEGION_DAEMON_URL"])
    const codex = await agent.processOf("codex")
    if (!codexRuns) {
      await agent.ask(0)
      await waitFor(
        async () => launcher.watchers.length > 0,
        "the server to ask the launcher for the conversation",
        agent.output,
      )
    }
    killProcess(await agent.processOf("adapter"))
    await agent.find("the end of the adapter", ({ adapterEnded }) => adapterEnded === "SIGKILL")
    if (codexRuns) await agent.ask(0)
    launcher.tell({ state: "open", conversation: THREAD, cwd: work })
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
