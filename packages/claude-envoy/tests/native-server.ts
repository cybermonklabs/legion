import { mkdir, readFile, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { settledWithState, waitFor } from "./channel-session-harness"
import type { NativeEvent, NativeSettings } from "./codex-native-build"
import { NativeLink } from "./codex-native-link"
import { type FakeMod, startFakeMod } from "./fake-mod"
import { FakeNatsServer } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { collected } from "./row-deadline"
import { processState, type Release, settledNaming, UNCANCELLABLE } from "./row-release"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "codex-native-entry.ts")

export const ROW_TIMEOUT_MS = 600_000
export const HEARTBEAT_MS = 200

export async function prepareTranscript(
  stateDirectory: string,
  sessionId: string,
): Promise<string> {
  const projectDir = join(stateDirectory, ".claude", "projects", "test")
  await mkdir(projectDir, { recursive: true })
  return join(projectDir, `${sessionId}.jsonl`)
}

export interface NativeEnvironment {
  readonly env: Readonly<Record<string, string>>
  stop(): Promise<void>
}

export async function nativeEnvironment(
  stateDirectory: string,
  events?: string,
): Promise<NativeEnvironment> {
  const hub = new FakeNatsServer({ nonce: crypto.randomUUID() })
  const services = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      await request.text()
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const tokenFile = join(stateDirectory, "machine-token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  const settings: NativeSettings = {
    path: "native",
    ...(events === undefined ? {} : { events }),
  }
  return {
    env: {
      ENVOY_NATIVE_NATS_URL: hub.url,
      ENVOY_URL: services.url.origin,
      NATS_AUTH: "broker",
      AGENT_SECRETS_URL: services.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      LEGION_TEST_CODEX_NATIVE: JSON.stringify(settings),
      ...NO_TRANSPILER_CACHE,
    },
    async stop() {
      services.stop(true)
      await hub.stop()
    },
  }
}

const eventsIn = (stateDirectory: string): string => join(stateDirectory, "native-events.jsonl")

export async function nativeEvents(run: NativeServer): Promise<readonly NativeEvent[]> {
  const text = await readFile(eventsIn(run.stateDirectory), "utf8")
  return text
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line))
}

export interface NativeServer {
  readonly native: NativeLink
  readonly server: Bun.Subprocess<"pipe", "ignore", "pipe">
  readonly stateDirectory: string
  stderr(): string
  readonly stderrEnded: Promise<void>
  state(): string
}

export async function startNativeServer({
  host,
  env,
  prepare,
  releases,
}: {
  readonly host: "claude" | "codex"
  readonly env: (stateDirectory: string) => Readonly<Record<string, string>>
  readonly prepare?: (stateDirectory: string) => Promise<void>
  readonly releases: Release[]
}): Promise<NativeServer> {
  const stateDirectory = await settledNaming(
    "the server's state directory (modSocketScratch's mkdtemp)",
    modSocketScratch("ce-native-"),
    { abandoned: UNCANCELLABLE },
  )
  releases.push(async () => {
    await settledNaming(
      `the removal of the state directory ${stateDirectory}`,
      rm(stateDirectory, { recursive: true, force: true }),
      { abandoned: UNCANCELLABLE },
    )
  })
  const environment = await nativeEnvironment(stateDirectory, eventsIn(stateDirectory))
  releases.push(environment.stop)
  await prepare?.(stateDirectory)
  const native = new NativeLink()
  const server = Bun.spawn([process.execPath, entry, ...(host === "claude" ? ["--claude"] : [])], {
    cwd: stateDirectory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: stateDirectory,
      XDG_RUNTIME_DIR: stateDirectory,
      ...environment.env,
      ENVOY_HEARTBEAT_MS: String(HEARTBEAT_MS),
      ...env(stateDirectory),
    },
    stdin: "pipe",
    stdout: "ignore",
    stderr: "pipe",
    ipc: native.answered,
  })
  native.opened((call) => server.send(call))
  releases.push(async () => {
    server.kill("SIGKILL")
    const exit = `the server's exit after SIGKILL (pid ${server.pid})`
    await settledNaming(exit, server.exited, { state: () => processState(server.pid) })
  })
  const stderr = collected(server.stderr)
  const state = (): string =>
    `exit code ${server.exitCode}; signal ${server.signalCode}; stderr:\n${stderr.text()}`
  const run: NativeServer = {
    native,
    server,
    stateDirectory,
    stderr: stderr.text,
    stderrEnded: stderr.ended.then(() => undefined),
    state,
  }
  await whileServing(run, "the server to take calls", async () => native.isReady)
  return run
}

export function whileServing(
  { server, state, stderrEnded }: NativeServer,
  what: string,
  condition: () => Promise<boolean>,
): Promise<void> {
  return waitFor(
    async () => {
      if (server.exitCode !== null || server.signalCode !== null) {
        await stderrEnded
        throw new Error(`the server exited while the test waited for ${what}`)
      }
      return await condition()
    },
    what,
    state,
  )
}

export const openedFor = (run: NativeServer, session: string): Promise<void> =>
  whileServing(run, `the native path of ${session} to open`, () => run.native.hasOpened(session))

export function serverExit(run: NativeServer, what: string): Promise<number> {
  return settledWithState(what, run.server.exited, run.state)
}

export async function startSessionMod(
  run: NativeServer,
  sessionId: string,
  options: Pick<Parameters<typeof startFakeMod>[1], "answers"> = {},
): Promise<FakeMod> {
  return await startFakeMod(sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory }), {
    sessionId,
    exited: run.server.exited,
    wrote: run.stderr,
    transcript: await prepareTranscript(run.stateDirectory, sessionId),
    ...options,
  })
}

export async function answerOf(
  run: NativeServer,
  session: string,
  order: object,
): Promise<Readonly<Record<string, unknown>>> {
  let answer: string | undefined
  await whileServing(run, `the live view's answer to ${JSON.stringify(order)}`, async () => {
    void run.native.call("ask", session, JSON.stringify(order)).then(
      (said) => {
        answer ??= said
      },
      () => undefined,
    )
    return answer !== undefined
  })
  return JSON.parse(answer ?? "null")
}
