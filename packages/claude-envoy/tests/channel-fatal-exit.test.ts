import { afterEach, expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { startFakeMod } from "./fake-mod"
import { fakeHost } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { startNativeTokenBroker } from "./native-token-broker"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

const cleanups: (() => Promise<void> | void)[] = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

interface Hub {
  readonly url: string
  contacts(): number
}

function refusingHub(): Hub {
  let refusals = 0
  const host = fakeHost("127.86.1.1")
  const server = Bun.listen({
    hostname: host,
    port: 0,
    socket: {
      open(socket) {
        const info = {
          server_id: "refusing-hub",
          server_name: "refusing-hub",
          version: "2.10.22",
          proto: 1,
          host,
          port: 0,
          headers: true,
          auth_required: true,
          max_payload: 1_048_576,
          nonce: "refusing-hub-nonce",
        }
        socket.write(`INFO ${JSON.stringify(info)}\r\n`)
      },
      data(socket, data) {
        if (data.toString().includes("CONNECT")) {
          refusals += 1
          socket.write("-ERR 'Authorization Violation'\r\n")
          socket.end()
        }
      },
    },
  })
  cleanups.push(() => server.stop(true))
  return { url: `nats://${host}:${server.port}`, contacts: () => refusals }
}

function silentHub(): Hub {
  let pings = 0
  const host = fakeHost("127.86.1.2")
  const server = Bun.listen({
    hostname: host,
    port: 0,
    socket: {
      open(socket) {
        const info = {
          server_id: "silent-hub",
          server_name: "silent-hub",
          version: "2.10.22",
          proto: 1,
          host,
          port: 0,
          headers: true,
          auth_required: true,
          max_payload: 1_048_576,
          nonce: "silent-hub-nonce",
        }
        socket.write(`INFO ${JSON.stringify(info)}\r\n`)
      },
      data(socket, data) {
        for (const line of data.toString().split("\r\n")) {
          if (line !== "PING") continue
          pings += 1
          if (pings === 1) socket.write("PONG\r\n")
        }
      },
    },
  })
  cleanups.push(() => server.stop(true))
  return { url: `nats://${host}:${server.port}`, contacts: () => pings }
}

function muteHub(): Hub {
  let connections = 0
  const host = fakeHost("127.86.1.3")
  const server = Bun.listen({
    hostname: host,
    port: 0,
    socket: {
      open() {
        connections += 1
      },
      data() {},
    },
  })
  cleanups.push(() => server.stop(true))
  return { url: `nats://${host}:${server.port}`, contacts: () => connections }
}

interface Started {
  readonly server: Subprocess<"pipe", "ignore", "pipe">
  readonly socketPath: string
  stderr(): string
}

async function startServer(hub: string): Promise<Started> {
  const home = await modSocketScratch("claude-envoy-fatal-")
  cleanups.push(() => rm(home, { recursive: true, force: true }))
  const configDirectory = join(home, "claude-config")
  await mkdir(configDirectory)
  const broker = startNativeTokenBroker(home)
  cleanups.push(broker.stop)
  await writeFile(
    join(configDirectory, "envoy.json"),
    JSON.stringify({
      envoy: { enabled: true, url: "http://127.0.0.1:9", nativeNatsUrls: [hub], natsAuth: "broker" },
      dispatch: { enabled: false },
    }),
  )
  const sessionID = `ses_fatal_${crypto.randomUUID().replaceAll("-", "")}`
  const server = Bun.spawn([process.execPath, channelEntry], {
    cwd: home,
    env: {
      ...NO_TRANSPILER_CACHE,
      ...broker.env,
      PATH: process.env["PATH"] ?? "",
      HOME: home,
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_CODE_SESSION_ID: sessionID,
      CLAUDE_PLUGIN_DATA: home,
      XDG_RUNTIME_DIR: home,
      ENVOY_HEARTBEAT_MS: "240000",
    },
    stdin: "pipe",
    stdout: "ignore",
    stderr: "pipe",
  })
  cleanups.push(async () => {
    server.kill("SIGKILL")
    await server.exited
  })
  let stderr = ""
  void (async () => {
    for await (const chunk of server.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
  })()
  server.stdin.write(
    `${JSON.stringify({
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: {
        protocolVersion: "2025-06-18",
        capabilities: {},
        clientInfo: { name: "test", version: "0" },
      },
    })}\n`,
  )
  server.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`)
  server.stdin.flush()
  const socketPath = sessionModSocket(sessionID, { XDG_RUNTIME_DIR: home })
  const project = join(configDirectory, "projects", "test")
  await mkdir(project, { recursive: true })
  const mod = await startFakeMod(socketPath, {
    sessionId: sessionID,
    exited: server.exited,
    wrote: () => stderr,
    transcript: join(project, `${sessionID}.jsonl`),
  })
  cleanups.push(mod.stop)
  return { server, socketPath, stderr: () => stderr }
}

async function exitWithin(server: Subprocess, ms: number): Promise<number | undefined> {
  const late = Bun.sleep(ms).then(() => undefined)
  return Promise.race([server.exited, late])
}

async function startedTo(started: Started, ready: () => boolean, what: string): Promise<void> {
  let exited: number | undefined
  void started.server.exited.then((code) => {
    exited = code
  })
  await until(`the server to start (${what})`, () => {
    if (ready()) return true
    if (exited !== undefined) {
      throw new Error(`the server exited ${exited} before ${what}: ${started.stderr()}`)
    }
    return false
  })
}

test("a server whose parent is gone exits on its stdin's end of file, its socket removed", async () => {
  const hub = muteHub()
  const started = await startServer(hub.url)
  await startedTo(started, () => existsSync(started.socketPath), "its mod socket was bound")
  expect(await exitWithin(started.server, 500)).toBeUndefined()
  started.server.stdin.end()
  await started.server.exited
  expect(existsSync(started.socketPath)).toBe(false)
})

test.each([
  { how: "that refuses its token", start: refusingHub, contacts: 1 },
  { how: "that answers its first ping only", start: silentHub, contacts: 2 },
  { how: "that never speaks", start: muteHub, contacts: 1 },
])(
  "a stop while the session's path waits on a hub $how exits 0, the mod socket removed",
  async ({ start, contacts }) => {
    const hub = start()
    const started = await startServer(hub.url)
    await startedTo(
      started,
      () => hub.contacts() >= contacts && existsSync(started.socketPath),
      "the session's dial of the hub and its mod socket",
    )
    expect(await exitWithin(started.server, 500)).toBeUndefined()
    started.server.kill("SIGTERM")
    expect(await started.server.exited, started.stderr()).toBe(0)
    expect(started.stderr()).not.toContain("channel server failed")
    expect(started.stderr()).not.toContain(hub.url)
    expect(existsSync(started.socketPath)).toBe(false)
  },
)
