import {
  closeSync,
  constants as fsConstants,
  openSync,
  readFileSync,
  unlinkSync,
  writeSync,
} from "node:fs"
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

// Exclusive reader lock: only one fallback-server per launcher socket.
const lockPath = `${socketPath}.fallback-lock`
function acquireReaderLock(): void {
  try {
    const fd = openSync(lockPath, fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL)
    writeSync(fd, `${process.pid}\n`)
    closeSync(fd)
  } catch (error: unknown) {
    if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error
    // Lock file exists — check if the owner is still alive
    let ownerPid: number | undefined
    try {
      ownerPid = Number.parseInt(readFileSync(lockPath, "utf8").trim(), 10)
    } catch {}
    if (ownerPid !== undefined && !Number.isNaN(ownerPid)) {
      try {
        process.kill(ownerPid, 0)
        // Owner is alive — refuse
        process.stderr.write(
          `fallback-server: another reader (pid ${ownerPid}) holds ${lockPath}\n`,
        )
        process.exit(5)
      } catch {
        // Owner is dead — replace the stale lock
        warn(`replacing stale lock from pid ${ownerPid}`)
      }
    }
    // Replace stale lock
    unlinkSync(lockPath)
    const fd = openSync(lockPath, fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL)
    writeSync(fd, `${process.pid}\n`)
    closeSync(fd)
  }
}
function releaseReaderLock(): void {
  try {
    unlinkSync(lockPath)
  } catch {}
}
acquireReaderLock()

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

const envoyClient =
  envoyUrl && sessionId
    ? createEnvoyClient({
        baseUrl: envoyUrl,
        fetch: globalThis.fetch,
        ...(credential !== undefined ? { credential } : {}),
      })
    : undefined

const identity: FallbackIdentity | undefined = sessionId
  ? { id: sessionId, directory: process.cwd() }
  : undefined

const topicTracker = createTopicTracker()

const serverOptions: FallbackServerOptions =
  relay && sessionId
    ? { socketPath, warn, relay: { connection: relay, sessionId } }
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
    const result = await executeFallbackTool(identity, envoyClient, topicTracker, name, args)
    return mcpResult(result)
  } catch (error) {
    const message = error instanceof Error ? error.message : "unknown error"
    return { content: [{ type: "text", text: `Error: ${message}` }], isError: true }
  }
})

const stop = (): void => {
  releaseReaderLock()
  server.shutdown()
  relay?.close().catch(() => {})
  void mcpServer.close()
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

  if (envoyClient && identity) {
    let registered = false
    for (let attempt = 0; attempt <= REGISTRATION_RETRIES; attempt++) {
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
        })
        registered = true
        break
      } catch (error: unknown) {
        const message = error instanceof Error ? error.message : "unknown"
        if (attempt < REGISTRATION_RETRIES) {
          const delay = REGISTRATION_BASE_DELAY_MS * 2 ** attempt
          warn(`registration attempt ${attempt + 1} failed: ${message}; retrying in ${delay}ms`)
          const { promise: wait, resolve: go } = Promise.withResolvers<void>()
          setTimeout(go, delay)
          await wait
        } else {
          warn(`registration failed after ${REGISTRATION_RETRIES + 1} attempts: ${message}`)
        }
      }
    }
    if (!registered) {
      process.stderr.write(
        `fallback-server: Envoy registration failed after retries.\n` +
          `  The sole reader cannot route consumer deliveries without registration.\n`,
      )
      process.exit(4)
    }
    warn("registered with Envoy")
  }

  warn("ready")
  await mcpServer.connect(new StdioServerTransport())
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown failure"
  warn(`failed to start: ${message}`)
  process.exit(1)
}
