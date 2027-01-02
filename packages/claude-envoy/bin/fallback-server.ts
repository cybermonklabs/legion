import { dlopen, FFIType, toArrayBuffer } from "bun:ffi"
import { createHash } from "node:crypto"
import { closeSync, constants as fsConstants, openSync, realpathSync } from "node:fs"
import { createServer as createNetServer, type Server as NetServer } from "node:net"
import { platform } from "node:os"
import { UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import type { RequestCredential } from "../../envoy-client/src/bearer"
import { brokerCredential, brokerRouteConfigured } from "../../envoy-client/src/broker-credential"
import { inboundUnavailable } from "../../envoy-client/src/inbound-outage"
import { connectListenerRelay, type ListenerRelay } from "../../envoy-client/src/listener-relay"
import {
  createEnvoyClient,
  createFallbackServer,
  createTopicTracker,
  executeFallbackTool,
  type FallbackIdentity,
  type FallbackServerOptions,
  fallbackToolDefinitions,
  LAUNCHER_SOCKET_VARIABLE,
  mcpResult,
  PRIMARY_PLUGIN_VARIABLE,
  primaryPluginActive,
} from "../src/fallback-server"

const ENVOY_URL_VARIABLE = "ENVOY_URL"
const ENVOY_SESSION_VARIABLE = "ENVOY_SESSION_ID"

if (primaryPluginActive()) {
  process.stderr.write(
    `fallback-server: ${PRIMARY_PLUGIN_VARIABLE} is set; a primary plugin owns this session's Envoy registration\n`,
  )
  process.exit(2)
}

const socketPath = process.env[LAUNCHER_SOCKET_VARIABLE]
if (socketPath === undefined || socketPath === "") {
  process.stderr.write(
    `fallback-server: ${LAUNCHER_SOCKET_VARIABLE} is not set; the fallback server requires it\n`,
  )
  process.exit(1)
}

const warn = (text: string) => process.stderr.write(`fallback-server: ${text}\n`)
const resolvedSocketPath = (() => {
  try {
    return realpathSync(socketPath)
  } catch {
    return socketPath
  }
})()
const pathHash = createHash("sha256").update(resolvedSocketPath).digest("hex").slice(0, 40)
const isLinux = platform() === "linux"

let guardServer: NetServer | undefined
let guardFd: number | undefined

async function acquireGuard(): Promise<void> {
  if (isLinux) {
    const guardName = `\0fg:${pathHash}`
    const server = createNetServer()
    const code = await new Promise<string | undefined>((resolve) => {
      server.once("error", (err: NodeJS.ErrnoException) => resolve(err.code))
      server.listen(guardName, () => {
        server.removeAllListeners("error")
        resolve(undefined)
      })
    })
    if (code === undefined) {
      guardServer = server
      return
    }
    if (code === "EADDRINUSE") {
      process.stderr.write(`fallback-server: another reader holds the guard for ${socketPath}\n`)
      process.exit(5)
    }
    throw new Error(`guard bind failed: ${code}`)
  }

  const libName = isLinux ? "libc.so.6" : "libSystem.B.dylib"
  const errnoFn = isLinux ? "__errno_location" : "__error"
  const lib = dlopen(libName, {
    flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
    [errnoFn]: { args: [], returns: FFIType.ptr },
  })
  const getErrno = lib.symbols[errnoFn]
  if (getErrno === undefined) {
    lib.close()
    throw new Error(`guard errno function ${errnoFn} not found`)
  }
  const LOCK_EX = 2
  const LOCK_NB = 4
  const EWOULDBLOCK = isLinux ? 11 : 35
  const lockPath = `/tmp/fallback-guard-${pathHash.slice(0, 24)}`
  let fd: number | undefined
  let errnoVal: number | undefined
  try {
    fd = openSync(
      lockPath,
      fsConstants.O_CREAT | fsConstants.O_RDWR | fsConstants.O_NOFOLLOW,
      0o600,
    )
    const result = lib.symbols.flock(fd, LOCK_EX | LOCK_NB)
    if (result === 0) {
      guardFd = fd
      fd = undefined
      return
    }
    const errnoPtr = getErrno()
    if (errnoPtr === null) throw new Error("guard errno function returned null pointer")
    errnoVal = new Int32Array(toArrayBuffer(errnoPtr, 0, 4))[0]
  } finally {
    try {
      if (fd !== undefined) closeSync(fd)
    } finally {
      lib.close()
    }
  }
  if (errnoVal === EWOULDBLOCK) {
    process.stderr.write(`fallback-server: another reader holds the guard for ${socketPath}\n`)
    process.exit(5)
  }
  throw new Error(`guard flock failed: errno ${errnoVal}`)
}

function releaseGuard(): void {
  if (guardServer !== undefined) {
    guardServer.close()
    guardServer = undefined
  }
  if (guardFd !== undefined) {
    closeSync(guardFd)
    guardFd = undefined
  }
}

await acquireGuard()

const envoyUrl = process.env[ENVOY_URL_VARIABLE]
const sessionId = process.env[ENVOY_SESSION_VARIABLE]

let credential: RequestCredential | undefined
let relay: ListenerRelay | undefined
if (envoyUrl && sessionId) {
  const route = brokerRouteConfigured(process.env)
  if (!route.traded) {
    process.stderr.write(
      `fallback-server: ${route.gap}\n` +
        `  The sole reader cannot receive Envoy messages without a broker credential.\n`,
    )
    process.exit(3)
  }
  credential = brokerCredential(process.env, sessionId)
  try {
    relay = await connectListenerRelay(
      {
        url: envoyUrl,
        session: sessionId,
        credential,
        outage: inboundUnavailable(({ why }) => warn(`relay has no token: ${why}`)),
        log: (line) => warn(`relay: ${line}`),
      },
      AbortSignal.timeout(Number(process.env["RELAY_CONNECT_TIMEOUT_MS"]) || 30_000),
    )
    warn("relay connected")
  } catch (error) {
    const message = error instanceof Error ? error.message : "unknown"
    process.stderr.write(
      `fallback-server: relay connection failed: ${message}\n` +
        `  The sole reader cannot receive Envoy messages without relay.\n` +
        `  Check ENVOY_URL (${envoyUrl}) and broker credentials.\n`,
    )
    process.exit(3)
  }
}

const registrationAbort = new AbortController()
const envoyClient =
  envoyUrl && sessionId
    ? createEnvoyClient({
        baseUrl: envoyUrl,
        fetch: (input, init) =>
          globalThis.fetch(input, {
            ...init,
            signal: init?.signal
              ? AbortSignal.any([init.signal, registrationAbort.signal])
              : registrationAbort.signal,
          }),
        stopping: () => stopping,
        ...(credential !== undefined ? { credential } : {}),
      })
    : undefined

const identity: FallbackIdentity | undefined = sessionId
  ? { id: sessionId, directory: process.cwd() }
  : undefined

const topicTracker = createTopicTracker()

const serverOptions: FallbackServerOptions =
  relay && sessionId
    ? {
        socketPath,
        warn,
        relay: { connection: relay, sessionId },
        ...(envoyClient === undefined || identity === undefined
          ? {}
          : {
              follows: {
                topics: () => [...topicTracker.followed],
                end: (topics: readonly string[]) =>
                  executeFallbackTool(
                    identity,
                    envoyClient,
                    topicTracker,
                    "envoy_unsubscribe",
                    { topics },
                    stopping,
                  ),
              },
            }),
      }
    : { socketPath, warn }
const server = createFallbackServer(serverOptions)

const mcpServer = new Server(
  { name: "envoy-fallback", version: "1.0.0" },
  { capabilities: { tools: {} } },
)

mcpServer.setRequestHandler(ListToolsRequestSchema, async () => ({
  tools: fallbackToolDefinitions(),
}))

mcpServer.setRequestHandler(CallToolRequestSchema, async (request) => {
  const { name, arguments: args } = request.params
  if (envoyClient === undefined || identity === undefined) {
    return mcpResult({
      error: `Envoy tools require ${ENVOY_URL_VARIABLE} and ${ENVOY_SESSION_VARIABLE} to be set`,
    })
  }
  try {
    const result = await executeFallbackTool(
      identity,
      envoyClient,
      topicTracker,
      name,
      args,
      stopping,
    )
    return mcpResult(result)
  } catch (error) {
    const message = error instanceof Error ? error.message : "unknown error"
    return { content: [{ type: "text", text: `Error: ${message}` }], isError: true }
  }
})

let stopping = false
let cancelRetry: (() => void) | undefined
let retryTimer: ReturnType<typeof setTimeout> | undefined

const stop = (): void => {
  stopping = true
  registrationAbort.abort()
  clearTimeout(retryTimer)
  cancelRetry?.()
  server.shutdown()
  relay?.close().catch(() => {})
  void mcpServer.close()
  releaseGuard()
}

process.once("SIGTERM", stop)
process.once("SIGINT", stop)

const REGISTRATION_RETRIES =
  process.env["REGISTRATION_RETRIES"] !== undefined
    ? Number(process.env["REGISTRATION_RETRIES"])
    : 5
const REGISTRATION_BASE_DELAY_MS =
  process.env["REGISTRATION_BASE_DELAY_MS"] !== undefined
    ? Number(process.env["REGISTRATION_BASE_DELAY_MS"])
    : 1_000

try {
  await server.whenReady()
  warn(relay ? "conversation open, relay subscribed" : "conversation open")

  if (envoyClient && identity && !stopping) {
    let registered = false
    for (let attempt = 0; attempt <= REGISTRATION_RETRIES; attempt++) {
      if (stopping) break
      try {
        await envoyClient.subscribe({
          sessionID: identity.id,
          topics: [],
          directory: identity.directory,
          port: 0,
          title: "envoy-fallback",
          driving: false,
          delivery: { consumer: true, epoch: topicTracker.epoch },
          plugin: { name: "envoy-fallback", version: "1.0.0" },
          transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
        })
        registered = true
        break
      } catch (error: unknown) {
        if (stopping) break
        const message = error instanceof Error ? error.message : "unknown"
        if (attempt < REGISTRATION_RETRIES) {
          const delay = REGISTRATION_BASE_DELAY_MS * 2 ** attempt
          warn(`registration attempt ${attempt + 1} failed: ${message}; retrying in ${delay}ms`)
          const { promise: wait, resolve: go } = Promise.withResolvers<void>()
          cancelRetry = go
          retryTimer = setTimeout(go, delay)
          await wait
          cancelRetry = undefined
          retryTimer = undefined
          if (stopping) break
        } else {
          warn(`registration failed after ${REGISTRATION_RETRIES + 1} attempts: ${message}`)
        }
      }
    }
    if (!registered && !stopping) {
      process.stderr.write(
        `fallback-server: Envoy registration failed after retries.\n` +
          `  The sole reader cannot route consumer deliveries without registration.\n`,
      )
      process.exit(4)
    }
    if (registered && !stopping) warn("registered with Envoy")
  }

  if (!stopping) {
    warn("ready")
    await mcpServer.connect(new StdioServerTransport())
  }
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown failure"
  warn(`failed to start: ${message}`)
  process.exit(1)
}
