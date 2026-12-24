import { afterEach, expect, setDefaultTimeout, test } from "bun:test"
import { existsSync, realpathSync } from "node:fs"
import { mkdir, readFile, rm, writeFile } from "node:fs/promises"
import { createRequire } from "node:module"
import { dirname, join, resolve } from "node:path"
import { NATS_DIAL_TIMEOUT_MS } from "@legion/envoy-client/nats-connection"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { Subprocess } from "bun"
import { fakeHost } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { ROW_GUARD_MS } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const require = createRequire(import.meta.url)
/** nats.js's core, whose protocol source arms a dial's handshake timer. */
const NATS_CORE = dirname(realpathSync(require.resolve("@nats-io/nats-core/package.json")))
/** Where nats.js arms a dial's handshake timer, as a stack frame names it (`file:line:`): the line
 *  of protocol.js `dial` that sets `raceTimer`. nats.js arms a timer of the same delay for the
 *  lookup of a server's name (`_doDial`) and clears it once the lookup answers, which the hold
 *  below leaves alone, so it reads no lookup as the dial's end. */
const NATS_HANDSHAKE_TIMER = await natsHandshakeTimer()
const NATS_CONNECTION = realpathSync(require.resolve("@legion/envoy-client/nats-connection"))

setDefaultTimeout(ROW_GUARD_MS)

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

const cleanups: (() => Promise<void> | void)[] = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})
const moduleDirectory = temporaryDirectories("claude-envoy-dial-hold", { root: bunModuleRoot() })

function refusingHub(): string {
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
          socket.write("-ERR 'Authorization Violation'\r\n")
          socket.end()
        }
      },
    },
  })
  cleanups.push(() => server.stop(true))
  return `nats://${host}:${server.port}`
}

function silentHub(): { url: string; pings(): number } {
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
          max_payload: 1_048_576,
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
  return { url: `nats://${host}:${server.port}`, pings: () => pings }
}

function muteHub(): { url: string; connections(): number } {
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
  return { url: `nats://${host}:${server.port}`, connections: () => connections }
}

async function natsHandshakeTimer(): Promise<string> {
  const protocol = join(NATS_CORE, "lib/esm/protocol.js")
  const lines = (await readFile(protocol, "utf8")).split("\n")
  const at = lines.findIndex((line) => line.includes("this.raceTimer = timeout("))
  if (at === -1) throw new Error(`could not find nats's handshake timer in ${protocol}`)
  return `${protocol}:${at + 1}:`
}

async function dialHoldPreload(): Promise<{ readonly preload: string; readonly record: string }> {
  const directory = moduleDirectory()
  const preload = join(directory, "preload.js")
  const record = join(directory, "record")
  await writeFile(
    preload,
    [
      'import { writeFileSync } from "node:fs"',
      `const timeout = ${NATS_DIAL_TIMEOUT_MS}`,
      `const sources = ${JSON.stringify([NATS_HANDSHAKE_TIMER, NATS_CONNECTION])}`,
      `const record = ${JSON.stringify(record)}`,
      "const set = globalThis.setTimeout",
      "const clear = globalThis.clearTimeout",
      "const held = new Set()",
      "let cleared = 0",
      "globalThis.setTimeout = (callback, delay, ...args) => {",
      '  const stack = new Error().stack ?? ""',
      "  if (Number(delay) !== timeout || !sources.some((source) => stack.includes(source))) {",
      "    return set(callback, delay, ...args)",
      "  }",
      "  const handle = { ref: () => handle, unref: () => handle, hasRef: () => false, refresh: () => handle }",
      "  held.add(handle)",
      "  return handle",
      "}",
      "globalThis.clearTimeout = (handle) => {",
      "  if (held.delete(handle)) {",
      "    cleared += 1",
      "    return",
      "  }",
      "  return clear(handle)",
      "}",
      'process.on("exit", () => {',
      '  writeFileSync(record, cleared > 0 ? "cleared\\n" : held.size > 0 ? "held\\n" : "none held\\n")',
      "})",
      "",
    ].join("\n"),
  )
  return { preload, record }
}

interface Started {
  readonly configFile: string
  readonly dialHoldRecord: string | undefined
  readonly server: Subprocess<"pipe", "ignore", "pipe">
  readonly socketPath: string
  stderr(): string
}

async function startServer(
  natsUrls: readonly string[],
  options: { readonly holdDial?: boolean } = {},
): Promise<Started> {
  const home = await modSocketScratch("claude-envoy-fatal-")
  cleanups.push(() => rm(home, { recursive: true, force: true }))
  const configDirectory = join(home, "claude-config")
  await mkdir(configDirectory)
  const configFile = join(configDirectory, "envoy.json")
  await writeFile(
    configFile,
    JSON.stringify({
      envoy: {
        enabled: true,
        url: "http://127.0.0.1:9",
        ...(natsUrls.length > 0 ? { natsUrls } : {}),
      },
      dispatch: { enabled: false },
    }),
  )
  const sessionID = `ses_fatal_${crypto.randomUUID().replaceAll("-", "")}`
  const dialHold = options.holdDial === true ? await dialHoldPreload() : undefined
  const server = Bun.spawn(
    [
      process.execPath,
      ...(dialHold === undefined ? [] : ["--preload", dialHold.preload]),
      channelEntry,
    ],
    {
      cwd: home,
      env: {
        ...NO_TRANSPILER_CACHE,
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
    },
  )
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
  return {
    configFile,
    server,
    socketPath,
    dialHoldRecord: dialHold?.record,
    stderr: () => stderr,
  }
}

async function exitWithin(server: Subprocess, ms: number): Promise<number | undefined> {
  const late = Bun.sleep(ms).then(() => undefined)
  return Promise.race([server.exited, late])
}

function exitEvent(started: Started): string {
  const { exitCode, signalCode } = started.server
  if (signalCode !== null) return `killed by ${signalCode}`
  return started.stderr().includes("channel server failed")
    ? `exit ${exitCode} after the start failed`
    : `exit ${exitCode}`
}

async function startedTo(started: Started, ready: () => boolean, what: string): Promise<void> {
  let exited: number | undefined
  void started.server.exited.then((code) => {
    exited = code
  })
  while (!ready()) {
    if (exited !== undefined) {
      throw new Error(`the server exited ${exited} before ${what}: ${started.stderr()}`)
    }
    await Bun.sleep(50)
  }
}

test("a start the hub refuses closes the mod socket and exits non-zero, naming the setting", async () => {
  const hub = refusingHub()
  const started = await startServer([hub])
  const code = await started.server.exited
  expect(started.stderr()).toContain(
    `could not connect to NATS at the server envoy.natsUrls in ${started.configFile} names presenting no credential: Authorization Violation`,
  )
  expect(started.stderr()).not.toContain(hub)
  expect(code).not.toBe(0)
  expect(existsSync(started.socketPath)).toBe(false)
})

test("a server whose parent is gone exits on its stdin's end of file, its socket removed", async () => {
  const started = await startServer([])
  await startedTo(started, () => existsSync(started.socketPath), "its mod socket was bound")
  expect(await exitWithin(started.server, 500)).toBeUndefined()
  started.server.stdin.end()
  await started.server.exited
  expect(existsSync(started.socketPath)).toBe(false)
})

test("a stop asked for while the start waits on a silent hub exits 0, its socket removed", async () => {
  const hub = silentHub()
  const started = await startServer([hub.url])
  await startedTo(
    started,
    () => hub.pings() >= 2 && existsSync(started.socketPath),
    "the hub's second PING and its mod socket",
  )
  expect(await exitWithin(started.server, 500)).toBeUndefined()
  started.server.kill("SIGTERM")
  const code = await started.server.exited
  expect(code, started.stderr()).toBe(0)
  expect(started.stderr()).not.toContain("channel server failed")
  expect(existsSync(started.socketPath)).toBe(false)
})

async function stopWhileTheDialWaits(lateMs: number): Promise<void> {
  const hub = muteHub()
  const started = await startServer([hub.url], { holdDial: true })
  await startedTo(
    started,
    () => hub.connections() >= 1 && existsSync(started.socketPath),
    "the hub's connection and its mod socket",
  )
  if (lateMs > 0) await Bun.sleep(lateMs)
  expect(hub.connections(), started.stderr()).toBe(1)
  started.server.kill("SIGTERM")
  await started.server.exited
  expect(exitEvent(started), started.stderr()).toBe("exit 0")
  const dial =
    started.dialHoldRecord === undefined
      ? "none held"
      : (await readFile(started.dialHoldRecord, "utf8").catch(() => "none held")).trim()
  expect(dial, started.stderr()).toBe("held")
  expect(existsSync(started.socketPath)).toBe(false)
}

test("a stop asked for while the dial waits on a mute hub exits 0, its socket removed", async () => {
  await stopWhileTheDialWaits(0)
})

// If this test fails because it is brittle, delete it.
test("a stop a late parent asks for while the dial waits on a mute hub exits 0, its socket removed", async () => {
  await stopWhileTheDialWaits(NATS_DIAL_TIMEOUT_MS + 1_000)
}, 60_000) // room for the 10 s dial timeout and the 1 s late stop
