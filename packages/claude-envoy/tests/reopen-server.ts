import { appendFile, chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { DeliveryRequest } from "@legion/envoy-client/transport"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { settledWithState, waitFor } from "./channel-session-harness"
import { type FakeMod, startFakeMod } from "./fake-mod"
import { FakeNatsServer } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { type NatsGate, natsGate } from "./nats-gate"
import { collected } from "./row-deadline"
import { processState, type Release, settledNaming, UNCANCELLABLE } from "./row-release"
import { socketOwner } from "./socket-owner"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

export const PROCESS_WAIT_MS = 120_000
export const ROW_TIMEOUT_MS = 600_000

export async function prepareTranscript(
  stateDirectory: string,
  sessionId: string,
): Promise<string> {
  const projectDir = join(stateDirectory, ".claude", "projects", "test")
  await mkdir(projectDir, { recursive: true })
  return join(projectDir, `${sessionId}.jsonl`)
}

export function transcriptRow(sessionId: string, uuid: string, text: string): string {
  return JSON.stringify({
    sessionId,
    type: "user",
    uuid,
    timestamp: new Date().toISOString(),
    origin: { kind: "plugin", name: "claude-envoy" },
    message: { role: "user", content: text },
    pluginPrompt: { text },
  })
}

export interface SessionModResult {
  readonly mod: FakeMod
  transcriptWritten(): Promise<void>
}

export async function startSessionMod(
  run: Pick<ReopenServer, "stateDirectory" | "server" | "stderr">,
  sessionId: string,
  transcriptPath?: string,
  writeGate?: Promise<void>,
): Promise<SessionModResult> {
  const socketPath = sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory })
  let rowIndex = 0
  const writes: Promise<void>[] = []
  const answers =
    transcriptPath === undefined
      ? undefined
      : {
          "session.message": (args: {
            readonly eventId?: string
            readonly message: { readonly text: string }
          }): { as: "prompt" } => {
            rowIndex += 1
            const uuid = `prompt-row-${rowIndex}`
            const row = `${transcriptRow(sessionId, uuid, args.message.text)}\n`
            const write =
              writeGate === undefined
                ? appendFile(transcriptPath, row)
                : writeGate.then(() => appendFile(transcriptPath, row))
            writes.push(write)
            return { as: "prompt" }
          },
        }
  const mod = await startFakeMod(socketPath, {
    sessionId,
    exited: run.server.exited,
    wrote: run.stderr,
    ...(answers === undefined
      ? { transcript: await prepareTranscript(run.stateDirectory, sessionId) }
      : { answers }),
  })
  return {
    mod,
    async transcriptWritten() {
      await Promise.all(writes)
    },
  }
}

export function count(text: string, part: string): number {
  return text.split(part).length - 1
}

export function whileServing(
  run: Pick<ReopenServer, "server" | "stderrEnded" | "state">,
  condition: () => boolean,
  ended = "the server exited",
  afterExit?: () => boolean,
): () => Promise<boolean> {
  return async () => {
    if (condition()) return true
    if (run.server.exitCode === null && run.server.signalCode === null) return false
    await run.stderrEnded
    if (afterExit?.()) return true
    throw new Error(`${ended}: ${run.state()}`)
  }
}

export function serverExit(
  run: Pick<ReopenServer, "server" | "stderr">,
  what: string,
): Promise<number> {
  return settledWithState(what, run.server.exited, () => `its stderr: ${run.stderr()}`)
}

export const CODEX_QUEUED = "queued.log"
export const CODEX_ROLLOUT = "rollout.jsonl"

export function codexSession(sessionId: string): (stateDirectory: string) => Promise<void> {
  return async (stateDirectory) => {
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("this process's start cannot be read")
    const codex = join(stateDirectory, "codex")
    await writeFile(
      codex,
      `#!/bin/sh\nfor arg in "$@"; do printf '%s\\n' "$arg"; done >> '${join(stateDirectory, CODEX_QUEUED)}'\n`,
    )
    await chmod(codex, 0o755)
    const rollout = join(stateDirectory, CODEX_ROLLOUT)
    await writeFile(rollout, "")
    await writeCodexSessionRecord(codexSessionRecordFile(stateDirectory, process.pid), {
      codex_executable: codex,
      codex_home: join(stateDirectory, "codex-home"),
      codex_started: started,
      cwd: stateDirectory,
      session_id: sessionId,
      source: "startup",
      transcript_path: rollout,
    })
  }
}

export interface SessionBroker {
  readonly minted: readonly string[]
  readonly env: Readonly<Record<string, string>>
  stop(): Promise<void>
}

export async function sessionBroker(): Promise<SessionBroker> {
  const minted: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => {
      const token = fixtureSecret("channel")
      minted.push(token)
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 900,
      })
    },
  })
  const machine = await mkdtemp("/tmp/ce-reopen-machine-")
  const tokenFile = join(machine, "token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  return {
    minted,
    env: {
      NATS_AUTH: "broker",
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    },
    async stop() {
      server.stop(true)
      await rm(machine, { recursive: true, force: true })
    },
  }
}

export interface ReopenServerOptions {
  readonly sessionId: string
  readonly args?: readonly string[]
  readonly nonce?: string
  readonly brokerHost?: string
  readonly env: (stateDirectory: string) => Readonly<Record<string, string>>
  readonly prepare?: (stateDirectory: string) => Promise<void>
  readonly onRequest?: (method: string, path: string, broker: FakeNatsServer) => unknown
  readonly awaitRegistration?: boolean
  readonly waitForStart?: (what: string, probe: () => Promise<boolean>) => Promise<unknown>
  readonly gateOpen?: boolean
  readonly releases: Release[]
}

export interface ReopenServer {
  readonly broker: FakeNatsServer
  readonly gate: NatsGate
  readonly server: Bun.Subprocess<"pipe", "ignore", "pipe">
  readonly stateDirectory: string
  readonly requests: readonly string[]
  readonly sessions: readonly string[]
  readonly deliveries: readonly DeliveryRequest[]
  readonly registrations: readonly Readonly<Record<string, unknown>>[]
  stderr(): string
  readonly stderrEnded: Promise<void>
  relaySubscriptions(): number
  state(): string
  checkConnects(held: boolean, what: string): Promise<void>
  closeForGood(): Promise<void>
}

export async function startReopenServer(options: ReopenServerOptions): Promise<ReopenServer> {
  const { releases } = options
  const stateDirectory = await settledNaming(
    "the server's state directory (modSocketScratch's mkdtemp)",
    modSocketScratch("ce-reopen-"),
    { abandoned: UNCANCELLABLE },
  )
  releases.push(async () => {
    await settledNaming(
      `the removal of the state directory ${stateDirectory}`,
      rm(stateDirectory, { recursive: true, force: true }),
      { abandoned: UNCANCELLABLE },
    )
  })
  const toolSockets = await mkdtemp(
    join(
      socketRoot("the Codex plugin server's tool socket", (root) =>
        socketPathRefusal(join(root, "ce-tools-XXXXXX", "codex-envoy-tools-XXXXXX", "tools.sock")),
      ),
      "ce-tools-",
    ),
  )
  releases.push(async () => {
    await settledNaming(
      `the removal of the tool socket directory ${toolSockets}`,
      rm(toolSockets, { recursive: true, force: true }),
      { abandoned: UNCANCELLABLE },
    )
  })
  const relay = deliverSubject(options.sessionId)
  const broker = new FakeNatsServer({
    ...(options.nonce === undefined ? {} : { nonce: options.nonce }),
    ...(options.brokerHost === undefined ? {} : { host: options.brokerHost }),
  })
  releases.push(async () => {
    try {
      await settledNaming("the hub's clients to close (FakeNatsServer.stop)", broker.stop(), {
        state: () => `live connections ${broker.liveConnections}`,
      })
    } catch (error) {
      broker.vanish()
      throw error
    }
  })
  const owners = new Map<number, Promise<string>>()
  let serverPid: number | undefined
  const gate = natsGate(broker.url, (leg) => {
    const expected = serverPid === undefined ? {} : { expected: serverPid }
    owners.set(leg.clientPort, socketOwner(leg.clientPort, gateEnd, expected))
  })
  releases.push(async () => gate.stop())
  const gateUrl = new URL(gate.url)
  const gateEnd = { host: gateUrl.hostname, port: Number(gateUrl.port) }
  if (options.gateOpen !== false) gate.open()
  const requests: string[] = []
  const sessions: string[] = []
  const deliveries: DeliveryRequest[] = []
  const registrations: Record<string, unknown>[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const read = await readStandinBody(request)
      if (read.refusal !== undefined) return read.refusal
      const url = new URL(request.url)
      requests.push(`${request.method} ${url.pathname}`)
      const answered = await options.onRequest?.(request.method, url.pathname, broker)
      if (answered instanceof Response) return answered
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const body = read.body as {
          session_id: string
          topics: string[]
          delivery: DeliveryRequest
        }
        registrations.push(body)
        sessions.push(body.session_id)
        deliveries.push(body.delivery)
        return Response.json({
          session_id: body.session_id,
          machine_id: "test",
          dir: "/tmp",
          topics: body.topics,
          delivery: consumerDelivery(body.session_id),
        })
      }
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  releases.push(async () => {
    listener.stop(true)
  })
  await options.prepare?.(stateDirectory)
  const server = Bun.spawn([process.execPath, entry, ...(options.args ?? [])], {
    cwd: stateDirectory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: stateDirectory,
      ENVOY_NATS_URL: gate.url,
      ENVOY_URL: listener.url.origin,
      ENVOY_HEARTBEAT_MS: "200",
      XDG_RUNTIME_DIR: stateDirectory,
      TMPDIR: toolSockets,
      ...NO_TRANSPILER_CACHE,
      ...options.env(stateDirectory),
    },
    stdin: "pipe",
    stdout: "ignore",
    stderr: "pipe",
  })
  serverPid = server.pid
  releases.push(async () => {
    server.kill("SIGKILL")
    const exit = `the server's exit after SIGKILL (pid ${server.pid})`
    await settledNaming(exit, server.exited, { state: () => processState(server.pid) })
  })
  const stderr = collected(server.stderr)
  const stderrEnded = stderr.ended.then(() => undefined)
  const relaySubscriptions = (): number =>
    broker.subscribed.filter((subject) => subject === relay).length
  const state = (): string =>
    `exit code ${server.exitCode}; signal ${server.signalCode}; relay subscriptions ${relaySubscriptions()}; live connections ${broker.liveConnections}; stderr:\n${stderr.text()}`
  const describeConnects = async (): Promise<string> => {
    const seen = await Promise.all(
      broker.connects.map(async (connect, index) => {
        const leg = gate.legs.find((each) => each.upstreamPort === broker.connectPorts[index])
        const owner =
          leg === undefined
            ? "not through the gate"
            : await (owners.get(leg.clientPort) ?? "not looked up")
        return `#${index} name=${String(connect["name"])} token=${typeof connect["auth_token"] === "string"} client port=${leg?.clientPort ?? "?"} owner=${owner}`
      }),
    )
    return `this server is pid ${server.pid}; ${seen.join("; ")}`
  }
  const waitForStart = options.waitForStart ?? ((what, probe) => waitFor(probe, what, state))
  const serving = { server, stderrEnded, state }
  await waitForStart(
    "the server's first stderr line",
    whileServing(
      serving,
      () => stderr.text().length > 0 || deliveries.length > 0,
      "the server ended before its first stderr line",
      () => stderr.text().length > 0,
    ),
  )
  if (options.awaitRegistration !== false) {
    await waitForStart(
      "the session's first registration and its relay subscription",
      whileServing(
        serving,
        () => deliveries.length > 0 && relaySubscriptions() === 1,
        "the server ended before its first registration",
      ),
    )
  }
  return {
    broker,
    gate,
    server,
    stateDirectory,
    requests,
    sessions,
    deliveries,
    registrations,
    stderr: stderr.text,
    stderrEnded,
    relaySubscriptions,
    state,
    async checkConnects(held, what) {
      if (!held) throw new Error(`${what}: ${await describeConnects()}`)
    },
    async closeForGood() {
      gate.shut()
      await broker.closeClients()
    },
  }
}
