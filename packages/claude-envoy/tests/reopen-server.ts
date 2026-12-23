// A whole channel-server process for the rows whose NATS connection closes for good, while the
// session runs or as it starts (`envoy-channel-reopen.test.ts`, `codex-reopen.test.ts`,
// `envoy-channel-start-reopen.test.ts`): its NATS servers are a gate in front of a fake hub, and
// its listener a stand-in that gives every registration the session's consumer. Real nats.js and
// real time: the server's own dial waits are what those rows watch.
import { chmod, mkdtemp, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { DeliveryRequest } from "@legion/envoy-client/transport"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { processStarted } from "../src/session-identity"
import { waitFor } from "./channel-session-harness"
import { appServerStandIn } from "./codex-app-server-stand-in"
import { type FakeMod, startFakeMod } from "./fake-mod"
import { FakeNatsServer } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { type NatsGate, natsGate } from "./nats-gate"
import { collected } from "./row-deadline"
import { processState, type Release, settledNaming, UNCANCELLABLE } from "./row-release"
import { socketOwner } from "./socket-owner"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

/** The last-resort bound of a race against a whole server process's exit (`Bun.sleep`, "still
 *  running") and of a request's `AbortSignal` to one: it only names the step of a row that is
 *  stuck. A row that took 25.8 s alone took longer than an earlier 15 s bound beside other suites at
 *  a load of thousands. */
export const PROCESS_WAIT_MS = 120_000
/** Each row's guard, which its waits end by (`useRowGuard`), so a stuck wait names its step before
 *  the runner does. */
export const ROW_TIMEOUT_MS = 600_000

/** The fake mod of `run`'s session `sessionId`, once the server's mod socket answers its hello.
 *  The probe waits until the row's deadline (`@legion/test-fixtures/wait`), and ends at once,
 *  naming the exit and the server's stderr, once the server has exited. */
export async function startSessionMod(
  run: Pick<ReopenServer, "stateDirectory" | "server" | "stderr">,
  sessionId: string,
): Promise<FakeMod> {
  const socketPath = sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory })
  return await startFakeMod(socketPath, {
    sessionId,
    exited: run.server.exited,
    wrote: run.stderr,
  })
}

/** How many times `text` holds `part`. */
export function count(text: string, part: string): number {
  return text.split(part).length - 1
}

/**
 * A probe for a wait on a whole server process (`until` of `@legion/test-fixtures/wait`, or
 * `startReopenServer`'s `waitForStart`): whether `condition` holds while `run`'s server runs.
 * Once the server exits, the probe drains stderr. It checks `afterExit`, if supplied, for a fact
 * that can still appear while stderr drains. If that check does not pass, the probe throws
 * `ended` with the server's state.
 */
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

/** The file in a Codex server's state directory that the text of every queued line went to. */
export const CODEX_QUEUED = "queued.log"

/**
 * A `prepare` for a Codex server (`--host codex`) of thread `sessionId`: the record the plugin's
 * `SessionStart` hook writes for this test's process, which stands in for the `codex` process, and
 * the stand-in `codex` binary it names, whose app server appends the text of each line it is asked
 * to queue to `CODEX_QUEUED`: how every line reaches an idle Codex session
 * (`../src/codex/codex-delivery`).
 */
export function codexSession(sessionId: string): (stateDirectory: string) => Promise<void> {
  return async (stateDirectory) => {
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("this process's start cannot be read")
    const codex = join(stateDirectory, "codex")
    await writeFile(
      codex,
      appServerStandIn(
        `appendFileSync(${JSON.stringify(join(stateDirectory, CODEX_QUEUED))}, text + "\\n");`,
      ),
    )
    await chmod(codex, 0o755)
    await writeCodexSessionRecord(codexSessionRecordFile(stateDirectory, process.pid), {
      codex_executable: codex,
      codex_home: join(stateDirectory, "codex-home"),
      codex_started: started,
      cwd: stateDirectory,
      session_id: sessionId,
      source: "startup",
      transcript_path: null,
    })
  }
}

export interface SessionBroker {
  readonly minted: readonly string[]
  /** The variables that make a server present the session's broker token, traded here. */
  readonly env: Readonly<Record<string, string>>
  stop(): Promise<void>
}

/**
 * A secrets broker whose token exchange mints a token that lives fifteen minutes, each kept in
 * `minted`: `channel-nats.test.ts`'s stand-in, with a life no keeper renews inside a row, and the
 * machine token file a pod's server trades with.
 */
export async function sessionBroker(): Promise<SessionBroker> {
  const minted: string[] = []
  // An address of its own, out of reach on Linux of a client of another test that still dials its
  // port at 127.0.0.1 (`loopbackHost`), so `minted` counts only this server's trades. It reads no
  // body: a trade is a form POST, which `readStandinBody` would refuse.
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
  /** The session the server registers, whose relay subject the rows watch. */
  readonly sessionId: string
  /** The server's arguments: none for Claude Code's, `--host codex` for Codex's. */
  readonly args?: readonly string[]
  /** The hub's nonce, which a seed or a broker token signs. */
  readonly nonce?: string
  /** The loopback address the hub and its gate listen on (fake-nats-server.ts's fakeHost), else
   *  one of the hub's own that the fake picks. */
  readonly brokerHost?: string
  readonly env: (stateDirectory: string) => Readonly<Record<string, string>>
  /** Writes what the server reads before it registers into its state directory (a Codex
   *  session's record), before it starts. */
  readonly prepare?: (stateDirectory: string) => Promise<void>
  /** Told each listener call as it arrives, with the hub; the call is answered once what it
   *  returns settles, so a row can hold one. */
  readonly onRequest?: (
    method: string,
    path: string,
    broker: FakeNatsServer,
  ) => void | Promise<void>
  /** Whether the start resolves only once the session has registered and subscribed its relay
   *  (the default), or once the server has written its first stderr line: a row that stops the
   *  server while it starts never sees the registration. */
  readonly awaitRegistration?: boolean
  /** The wait for the start's two facts: left out, the harness's `waitFor`, which also names the
   *  server's state when it gives up at the row's deadline. */
  readonly waitForStart?: (what: string, probe: () => Promise<boolean>) => Promise<unknown>
  /** Whether the gate in front of the hub starts open (the default), or shut: the server's first
   *  dial is then refused, and dialed again, until the row opens it. */
  readonly gateOpen?: boolean
  /** The row's releases (`rowReleases`): the start adds the release of each thing it starts as
   *  soon as it exists, so a start that fails leaves them to the row's `afterEach` too. */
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
  stderr(): string
  readonly stderrEnded: Promise<void>
  relaySubscriptions(): number
  state(): string
  checkConnects(held: boolean, what: string): Promise<void>
  /** Closed for good: the hub refuses the session twice and nats.js gives up, and every redial is
   *  refused until the gate opens again. */
  closeForGood(): Promise<void>
}

export async function startReopenServer(options: ReopenServerOptions): Promise<ReopenServer> {
  const { releases } = options
  // Made before the hub, gate and listener start, so a give-up here leaves none of them running.
  const stateDirectory = await settledNaming(
    "the server's state directory (modSocketScratch's mkdtemp)",
    modSocketScratch("ce-reopen-"),
    { abandoned: UNCANCELLABLE },
  )
  // Added before the server's release, so releaseTogether, which starts the last added first, has
  // sent the server its kill before this removal starts. Bun's recursive rm (measured on 1.4.4)
  // removes again until the directory is gone, the entries a dying server adds while it walks too.
  releases.push(async () => {
    await settledNaming(
      `the removal of the state directory ${stateDirectory}`,
      rm(stateDirectory, { recursive: true, force: true }),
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
      // A client that never closes would hold the hub's listener, and its socket, past the row.
      broker.vanish()
      throw error
    }
  })
  // Each carried client's owner: the owner of the connection from its port to the gate's address
  // and port, not of any socket on its port, since Linux gives one ephemeral port to connects to
  // other destinations too. The gate listens on the hub's own loopback address (fakeHost), not
  // 127.0.0.1, so the lookup is given that address. The lookup starts as the gate carries the
  // connection, which can close before a scan of every process reaches its holder: so it reads the
  // server's fds first, in milliseconds, and scans only for another holder.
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
  // The stand-in listener listens at an address of its own, out of reach on Linux of a client of
  // another test that still dials its port at 127.0.0.1, and refuses by name a POST body that is
  // no JSON object before it records the request or hands it on (`loopbackHost`,
  // `readStandinBody`).
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const read = await readStandinBody(request)
      if (read.refusal !== undefined) return read.refusal
      const url = new URL(request.url)
      requests.push(`${request.method} ${url.pathname}`)
      await options.onRequest?.(request.method, url.pathname, broker)
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const body = read.body as {
          session_id: string
          topics: string[]
          delivery: DeliveryRequest
        }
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
      // Several heartbeats register while the connection is down, so "told once" is told once
      // over several refusals.
      ENVOY_HEARTBEAT_MS: "200",
      XDG_RUNTIME_DIR: stateDirectory,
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
  // A server that ends first is named with its exit and stderr. A server writing Bun's
  // transpiler cache into its empty HOME (`./transpiler-cache.ts`) had written nothing in 30 s
  // at a load near 1,000.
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
    // A server that printed its first line and then ended is named with its end at once too.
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
