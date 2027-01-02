import { dlopen, FFIType, toArrayBuffer } from "bun:ffi"
import { createHash } from "node:crypto"
import { closeSync, constants as fsConstants, openSync, realpathSync } from "node:fs"
import { mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { createServer as createNetServer, type Server as NetServer } from "node:net"
import { platform } from "node:os"
import { basename, dirname, join } from "node:path"
import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  normalizeSubscriptionTopic,
  topicForms,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { z } from "zod"
import type { RequestCredential } from "../../envoy-client/src/bearer"
import { brokerCredential, brokerRouteConfigured } from "../../envoy-client/src/broker-credential"
import { activeDispatchSettings } from "../../envoy-client/src/dispatch-config"
import { DispatchClient } from "../../envoy-client/src/dispatch-http"
import { sessionStateRoot } from "../../envoy-client/src/dispatch-session-directory"
import { messageFor } from "../../envoy-client/src/errors"
import { mayBeRemoved, type RemovalRequest } from "../../envoy-client/src/host/removals"
import { inboundUnavailable } from "../../envoy-client/src/inbound-outage"
import { connectListenerRelay, type ListenerRelay } from "../../envoy-client/src/listener-relay"
import {
  pullRequestFollowBase,
  pullRequestFollows,
  pullRequestLifecycleBase,
  reopenedAfterClose,
} from "../../envoy-client/src/pull-request-view"
import { rfc3339MillisIfSet } from "../../envoy-client/src/rfc3339"
import { sessionConfigFile, sessionDispatchSettings } from "../../envoy-client/src/session-settings"
import { isInboxOrRoleTopic } from "../../envoy-client/src/stream-topics"
import { EnvoyApiError, withPullRequestFollowBases } from "../../envoy-client/src/transport"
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
let stopping = false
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

const RestoredFollow = z.object({ topic: z.string(), askedAt: z.number().optional() })
type RestoredFollow = z.infer<typeof RestoredFollow>
const PendingRemoval = z.object({
  id: z.string(),
  topics: z.array(z.string()),
  resolvedTopics: z.array(z.string()).optional(),
  closedPullRequest: z.string().optional(),
  close: z
    .object({ key: z.string(), at: z.number(), merged: z.literal(true).optional() })
    .optional(),
  restore: z.array(RestoredFollow).optional(),
  restoreUntil: z.number().optional(),
  askedAt: z.number().optional(),
  dispatch: z.boolean().optional(),
})
type PendingRemoval = z.infer<typeof PendingRemoval>
const SavedFollows = z.object({
  pending: z.array(PendingRemoval),
  asked: z.array(z.tuple([z.string(), z.number()])),
  reopened: z
    .array(z.object({ key: z.string(), at: z.number(), events: z.array(z.string()) }))
    .default([]),
  cancelledCloses: z.array(z.string()).default([]),
  closed: z.array(PendingRemoval).default([]),
  restoring: z.array(RestoredFollow).default([]),
  blockedPullRequestBases: z.array(z.string()).default([]),
})
const sessionHash =
  identity === undefined ? undefined : createHash("sha256").update(identity.id).digest("hex")
const savedPath =
  sessionHash === undefined
    ? undefined
    : join(sessionStateRoot(process.env), "fallback-follows", `${sessionHash}.json`)
const legacySuffix =
  sessionHash === undefined ? undefined : `.envoy-${sessionHash.slice(0, 16)}.json`
const readSaved = async (file: string | undefined) =>
  file === undefined
    ? undefined
    : await readFile(file, "utf8").then(
        (data) => SavedFollows.parse(JSON.parse(data)),
        (error: NodeJS.ErrnoException) => {
          if (error.code !== "ENOENT") throw error
          return undefined
        },
      )
const readLegacy = async () => {
  if (legacySuffix === undefined) return undefined
  const directory = dirname(resolvedSocketPath)
  const generations = /^g[1-9]\d*$/.test(basename(directory))
    ? (await readdir(dirname(directory), { withFileTypes: true }))
        .filter((entry) => entry.isDirectory() && /^g[1-9]\d*$/.test(entry.name))
        .sort((left, right) => Number(right.name.slice(1)) - Number(left.name.slice(1)))
        .map(({ name }) => join(dirname(directory), name))
    : []
  for (const candidate of new Set([directory, ...generations])) {
    const files = await readdir(candidate, { withFileTypes: true }).catch(
      (error: NodeJS.ErrnoException) => {
        if (error.code === "ENOENT") return []
        throw error
      },
    )
    for (const file of files) {
      if (!file.isFile() || !file.name.endsWith(legacySuffix)) continue
      const journal = await readSaved(join(candidate, file.name))
      if (journal !== undefined) return journal
    }
  }
  return undefined
}
const kept = await readSaved(savedPath)
const saved = kept ?? (await readLegacy())
const pending = new Map(saved?.pending.map((removal) => [removal.id, removal]))
const reopened = new Map(saved?.reopened.map((event) => [event.key, event]))
const cancelledCloses = new Set(saved?.cancelledCloses)
const closed = new Map(
  saved?.closed
    .filter((item) => (item.restoreUntil ?? 0) > Date.now())
    .map((item) => [item.id, item]),
)
const restoring = new Map(saved?.restoring.map((item) => [item.topic, item]))
let interestsKnown = false
const followsReady = Promise.withResolvers<void>()
const topicTracker = createTopicTracker(() => saveFollows())
const { followed } = topicTracker
for (const base of saved?.blockedPullRequestBases ?? []) followed.blockedPullRequestBases.add(base)
const saveFollows = async (): Promise<void> => {
  if (savedPath === undefined) return
  await mkdir(dirname(savedPath), { recursive: true, mode: 0o700 })
  const temporary = `${savedPath}.${crypto.randomUUID()}`
  try {
    await writeFile(
      temporary,
      JSON.stringify({
        pending: [...pending.values()],
        closed: [...closed.values()].filter((item) => (item.restoreUntil ?? 0) > Date.now()),
        restoring: [...restoring.values()],
        reopened: [...reopened.values()],
        cancelledCloses: [...cancelledCloses].slice(-4_096),
        asked: interestsKnown ? followed.askedTimes() : (saved?.asked ?? []),
        blockedPullRequestBases: [...followed.blockedPullRequestBases],
      }),
      { mode: 0o600, flag: "wx" },
    )
    await rename(temporary, savedPath)
  } finally {
    await rm(temporary, { force: true })
  }
}
if (saved !== undefined && kept === undefined) await saveFollows()

const dispatchFile = sessionConfigFile("claude", process.env)
const dispatch = async (): Promise<DispatchClient | undefined> => {
  if (identity === undefined) return undefined
  const { dispatch: config } = await sessionDispatchSettings(dispatchFile, process.env, {
    cwd: identity.directory,
    session: identity.id,
    namesPath: true,
  })
  const active = activeDispatchSettings(config)
  return active === null
    ? undefined
    : new DispatchClient(active.url, active.credential, fetch, {
        deadlineMs: 5_000,
        signal: registrationAbort.signal,
      })
}
const dispatchRemoval = ({ eventId, topics, askedAt }: RemovalRequest): PendingRemoval => ({
  id: eventId,
  topics: [...topics.filter(mayBeRemoved)],
  askedAt,
  dispatch: true,
})

const applyRestored = (): void => {
  for (const { topic, askedAt } of restoring.values()) {
    if (followed.blockedPullRequestBases.has(topic)) continue
    followed.add(topic)
    if (askedAt !== undefined) followed.ask([topic], askedAt)
  }
}

const registerFollows = async (): Promise<void> => {
  if (envoyClient === undefined || identity === undefined || stopping) return
  await envoyClient.subscribe({
    sessionID: identity.id,
    topics: [...followed],
    exactTopics: true,
    directory: identity.directory,
    port: 0,
    title: "envoy-fallback",
    driving: false,
    delivery: { consumer: true, epoch: topicTracker.epoch },
    plugin: { name: "envoy-fallback", version: "1.0.0" },
    transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
  })
}

const drainRestored = async (): Promise<void> => {
  if (restoring.size === 0) return
  applyRestored()
  await registerFollows()
  const previous = [...restoring]
  restoring.clear()
  try {
    await saveFollows()
  } catch (error) {
    for (const [topic, follow] of previous) restoring.set(topic, follow)
    throw error
  }
}

const removeRestorations = (removal: PendingRemoval, topics: readonly string[]): void => {
  const at = removal.askedAt ?? Date.now()
  const retained = [...pending.values(), ...closed.values()]
    .filter((item) => (item.restoreUntil ?? 0) > Date.now())
    .flatMap((item) => item.restore ?? [])
  const named = removal.topics.map(normalizeSubscriptionTopic)
  const bases = named.filter((base) => pullRequestLifecycleBase(base) === base)
  const protectedBases = new Set(
    bases.filter(
      (base) =>
        followed.askedAfter(base, at) ||
        [...retained, ...restoring.values()].some(
          ({ topic, askedAt }) =>
            (topic === base || pullRequestFollowBase(topic) === base) && (askedAt ?? 0) > at,
        ),
    ),
  )
  const blocked = bases.filter((base) => !protectedBases.has(base))
  followed.blockRemovedPullRequestBases(blocked, blocked, at)
  const keep = ({ topic, askedAt }: RestoredFollow): boolean =>
    !followed.blockedPullRequestBases.has(topic) &&
    (!topics.includes(topic) || protectedBases.has(topic) || (askedAt ?? 0) > at)
  for (const ledger of [pending, closed]) {
    for (const [id, item] of ledger) {
      if (item.restore !== undefined)
        ledger.set(id, { ...item, restore: item.restore.filter(keep) })
    }
  }
  for (const [topic, follow] of restoring) if (!keep(follow)) restoring.delete(topic)
}

const namesToRemove = (removal: PendingRemoval): readonly string[] => {
  if (removal.resolvedTopics !== undefined) return removal.resolvedTopics
  if (removal.closedPullRequest !== undefined)
    return pullRequestFollows(removal.closedPullRequest, [...followed])
  if (removal.dispatch === true) return followed.endedBy(removal.topics).flatMap(topicForms)
  return removal.topics
}
const takeOut = (removal: PendingRemoval, restoring = false): string[] => {
  const topics = [...new Set(namesToRemove(removal))].filter(
    (topic) => !followed.askedAfter(topic, removal.askedAt),
  )
  pending.set(removal.id, { ...removal, resolvedTopics: topics })
  if (removal.dispatch === true) removeRestorations(removal, topics)
  if (restoring || removal.dispatch === true) for (const topic of topics) followed.delete(topic)
  return topics
}
let removalTimer: ReturnType<typeof setTimeout> | undefined
const drainRemovals = async (): Promise<void> => {
  if (stopping || !interestsKnown || envoyClient === undefined || identity === undefined) return
  for (const removal of [...pending.values()]) {
    const topics = takeOut(removal)
    try {
      if (topics.length > 0)
        await envoyClient.unsubscribe({ sessionID: identity.id, topics, exactTopics: true })
      if (removal.dispatch !== true) for (const topic of topics) followed.delete(topic)
      if (removal.dispatch === true) {
        const client = await dispatch()
        if (client === undefined) continue
        await client.reportUnsubscribeRequest(identity.id, removal.id)
      }
      pending.delete(removal.id)
      if (
        removal.close !== undefined &&
        removal.restoreUntil !== undefined &&
        removal.restoreUntil > Date.now()
      )
        closed.set(removal.id, removal)
      try {
        await saveFollows()
      } catch (error) {
        closed.delete(removal.id)
        pending.set(removal.id, { ...removal, resolvedTopics: topics })
        throw error
      }
    } catch (error) {
      if (!stopping) warn(`could not finish removing follows: ${messageFor(error)}`)
    }
  }
  if (!stopping && pending.size > 0 && removalTimer === undefined) {
    removalTimer = setTimeout(() => {
      removalTimer = undefined
      void topicTracker.inOrder(drainRemovals)
    }, 1_000)
  }
}
const rememberRemoval = async (removal: PendingRemoval): Promise<void> => {
  if (pending.has(removal.id) || closed.has(removal.id) || cancelledCloses.has(removal.id)) return
  if (
    removal.close !== undefined &&
    reopenedAfterClose(
      reopened.get(removal.close.key)?.at ?? -Infinity,
      removal.close.at,
      removal.close.merged,
    )
  )
    return
  if (removal.topics.length === 0 && removal.closedPullRequest === undefined) return
  const asked = new Map(followed.askedTimes())
  const restore =
    removal.close === undefined
      ? undefined
      : namesToRemove(removal)
          .filter((topic) => followed.has(topic) && !followed.askedAfter(topic, removal.askedAt))
          .map((topic) => ({ topic, askedAt: asked.get(topic) }))
  pending.set(removal.id, {
    ...removal,
    restore,
    restoreUntil: restore === undefined ? undefined : Date.now() + DELIVERY_DUPLICATE_WINDOW_MS,
  })
  try {
    await saveFollows()
  } catch (error) {
    pending.delete(removal.id)
    throw error
  }
}

const rememberReopen: NonNullable<
  NonNullable<FallbackServerOptions["follows"]>["reopened"]
> = async (mark) => {
  const { key, at, eventId } = mark
  const previous = reopened.get(key)
  if (
    previous !== undefined &&
    (previous.at > at || (eventId !== undefined && previous.events.includes(eventId)))
  )
    return await drainRestored()
  const events = previous?.at === at ? [...previous.events] : []
  if (eventId !== undefined) events.push(eventId)
  const cancelled = [...pending.values(), ...closed.values()].filter(
    (item) => item.close?.key === key && reopenedAfterClose(at, item.close.at, item.close.merged),
  )
  reopened.set(key, { key, at, events })
  const beforeRestore = new Map(restoring)
  const wasPending = new Set(pending.keys())
  for (const item of cancelled) {
    cancelledCloses.add(item.id)
    pending.delete(item.id)
    closed.delete(item.id)
    if ((item.restoreUntil ?? 0) > Date.now())
      for (const follow of item.restore ?? [])
        if (!followed.blockedPullRequestBases.has(follow.topic)) restoring.set(follow.topic, follow)
  }
  try {
    await saveFollows()
  } catch (error) {
    if (previous === undefined) reopened.delete(key)
    else reopened.set(key, previous)
    for (const item of cancelled) {
      cancelledCloses.delete(item.id)
      const ledger = wasPending.has(item.id) ? pending : closed
      ledger.set(item.id, item)
    }
    restoring.clear()
    for (const [topic, follow] of beforeRestore) restoring.set(topic, follow)
    throw error
  }
  await drainRestored()
}

let dispatchRetry: ReturnType<typeof setTimeout> | undefined
const readRemovalRequests = async (): Promise<void> => {
  if (stopping || identity === undefined) return
  try {
    const client = await dispatch()
    if (client !== undefined) {
      const limit = 200
      for (let offset = 0; ; offset += limit) {
        const page = await client.unsubscribeRequests(identity.id, { limit, offset })
        if (stopping) return
        await topicTracker.inOrder(async () => {
          for (const row of page)
            await rememberRemoval(
              dispatchRemoval({
                eventId: row.event_id,
                topics: row.topics,
                askedAt: rfc3339MillisIfSet(row.requested_at),
              }),
            )
        })
        if (page.length < limit) break
      }
    }
  } catch (error) {
    if (stopping) return
    warn(`could not read Dispatch follow removals: ${messageFor(error)}`)
    dispatchRetry = setTimeout(() => {
      dispatchRetry = undefined
      void readRemovalRequests()
    }, 1_000)
  }
  await topicTracker.inOrder(drainRemovals)
}

const restoreFollows = async (): Promise<void> => {
  if (interestsKnown || envoyClient === undefined || identity === undefined) return
  const row = await envoyClient.getInterest(identity.id).catch((error: unknown) => {
    if (error instanceof EnvoyApiError && error.details.status === 404) return undefined
    throw error
  })
  const listed = (row?.topics ?? [])
    .map(normalizeSubscriptionTopic)
    .filter((topic) => !isInboxOrRoleTopic(topic))
  for (const topic of withPullRequestFollowBases(listed, followed.blockedPullRequestBases))
    followed.add(topic)
  if (saved === undefined) {
    const inferredBases = new Set(listed.map(pullRequestFollowBase))
    followed.ask(listed.filter((topic) => !inferredBases.has(topic)))
  } else {
    for (const [topic, at] of saved.asked) followed.ask([topic], at)
  }
  for (const removal of [...pending.values()]) takeOut(removal, true)
  applyRestored()
  interestsKnown = true
  try {
    if ((saved !== undefined && kept === undefined) || pending.size > 0) await saveFollows()
  } catch (error) {
    interestsKnown = false
    throw error
  }
  followsReady.resolve()
}

const serverOptions: FallbackServerOptions =
  relay && sessionId
    ? {
        socketPath,
        warn,
        relay: { connection: relay, sessionId, followsReady: followsReady.promise },
        ...(envoyClient === undefined || identity === undefined
          ? {}
          : {
              follows: {
                topics: () => (interestsKnown ? [...followed] : undefined),
                asked: () => followed.asked(),
                followedAfter: (topic, at) => followed.askedAfter(topic, at),
                end: (topics, askedAt, id, closedPullRequest, lifecycle) =>
                  topicTracker.inOrder(async () => {
                    const close =
                      lifecycle === undefined
                        ? undefined
                        : {
                            key: lifecycle.key,
                            at: lifecycle.at,
                            merged: lifecycle.merged,
                          }
                    await rememberRemoval({
                      id,
                      topics: [...topics],
                      askedAt,
                      closedPullRequest,
                      close,
                    })
                    void topicTracker.inOrder(drainRemovals)
                  }),
                reopened: (event) => topicTracker.inOrder(() => rememberReopen(event)),
                removeRequested: (request) =>
                  topicTracker.inOrder(async () => {
                    await rememberRemoval(dispatchRemoval(request))
                    await drainRemovals()
                  }),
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

let cancelRetry: (() => void) | undefined
let retryTimer: ReturnType<typeof setTimeout> | undefined

const stop = (): void => {
  if (stopping) return
  stopping = true
  registrationAbort.abort()
  clearTimeout(retryTimer)
  clearTimeout(removalTimer)
  clearTimeout(dispatchRetry)
  followsReady.resolve()
  cancelRetry?.()
  server.shutdown()
  relay?.close().catch(() => {})
  void mcpServer.close()
  void topicTracker.inOrder(async () => releaseGuard())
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
        await topicTracker.inOrder(restoreFollows)
        await topicTracker.inOrder(registerFollows)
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
    if (registered && !stopping) {
      warn("registered with Envoy")
      void topicTracker
        .inOrder(drainRestored)
        .catch((error: unknown) =>
          warn(`could not restore follows after a reopen: ${messageFor(error)}`),
        )
      void topicTracker.inOrder(drainRemovals)
      void readRemovalRequests()
    }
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
