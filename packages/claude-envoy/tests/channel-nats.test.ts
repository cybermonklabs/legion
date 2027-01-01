import { afterEach, expect, spyOn, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { connect, createServer, type Socket } from "node:net"
import { join } from "node:path"
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential"
import { NATS_DIAL_TOKEN_DROPPED } from "@legion/envoy-client/nats-connection"
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
} from "@legion/envoy-client/nats-credential"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, span } from "@legion/test-fixtures/wait"
import {
  type Authenticator,
  type ConnectionOptions,
  errors,
  type NatsConnection,
  nkeys,
} from "@nats-io/nats-core"
import { dialChannelNats } from "../src/channel-connection"
import { channelConnectionName } from "../src/installed-build"

const makeDirectory = temporaryDirectories("channel-nats")
const SHORT_TOKEN_LIFE_SECONDS = 2

const unresolved = (host: string): Error =>
  Object.assign(new Error(`getaddrinfo EAI_AGAIN ${host}`), {
    name: "DNSException",
    code: "EAI_AGAIN",
    syscall: "getaddrinfo",
  })

const servers: { stop: (closeActive?: boolean) => void }[] = []
afterEach(() => {
  forgetBrokerClients()
  for (const server of servers.splice(0)) server.stop(true)
}, 150_000)

function shortTokenBroker() {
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
        expires_in: SHORT_TOKEN_LIFE_SECONDS,
      })
    },
  })
  servers.push(server)
  return { url: server.url.origin, minted }
}

function turn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>()
  setImmediate(resolve)
  return promise
}

function fakeDial() {
  const presented: string[] = []
  let reconnects = 0
  let statusReads = 0
  const reconnected = Promise.withResolvers<void>()
  const ended = Promise.withResolvers<void>()
  const unread = Promise.withResolvers<void>()
  const statuses = {
    stop: () => unread.resolve(),
    [Symbol.asyncIterator]: () => ({
      next: async (): Promise<IteratorResult<never>> => {
        await unread.promise
        return { done: true, value: undefined }
      },
    }),
  }
  const dial = async (options: ConnectionOptions): Promise<NatsConnection> => {
    const present = () => {
      const authenticator = options.authenticator as Authenticator | undefined
      const credential = authenticator?.("nonce") as { auth_token?: string } | undefined
      if (credential?.auth_token !== undefined) presented.push(credential.auth_token)
    }
    present()
    return {
      reconnect: async () => {
        reconnects += 1
        present()
        reconnected.resolve()
      },
      isClosed: () => false,
      closed: () => ended.promise,
      status: () => {
        statusReads += 1
        return statuses
      },
      flush: async () => {},
      stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: 0 }),
    } as unknown as NatsConnection
  }
  return {
    dial,
    presented,
    reconnects: () => reconnects,
    reconnected: reconnected.promise,
    statusReads: () => statusReads,
  }
}

function renewalsOf(credential: BrokerNatsCredential): {
  readonly credential: BrokerNatsCredential
  readonly asked: number[]
} {
  const asked: number[] = []
  return {
    asked,
    credential: {
      ...credential,
      renew: (signal, waitForReady) => {
        asked.push(Date.now())
        return credential.renew(signal, waitForReady)
      },
    },
  }
}

test("dialChannelNats keeps the broker token renewed until it is stopped", async () => {
  const broker = shortTokenBroker()
  const home = makeDirectory()
  const tokenFile = join(home, "token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  const { credential, asked } = renewalsOf(
    brokerNatsCredential(
      {
        HOME: home,
        AGENT_SECRETS_URL: broker.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      },
      "ses_channel",
    ),
  )
  const fake = fakeDial()
  const warnings: string[] = []
  const opened = await dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "broker", broker: credential },
    },
    "claude-envoy-channel-ses_channel",
    (text) => warnings.push(text),
    fake.dial,
  )
  try {
    const [first] = broker.minted
    if (first === undefined) throw new Error("the broker minted no token before the dial")
    expect(fake.presented).toEqual([first])
    expect(opened.followSession).toBeDefined()
    await settled(
      "the NATS connection to reconnect after the broker renews its token",
      fake.reconnected,
    )
    expect(asked).toHaveLength(1)
    expect(fake.reconnects()).toBe(1)
    const [, renewed] = broker.minted
    if (renewed === undefined) throw new Error("the broker minted no token for the reconnect")
    expect(renewed).not.toBe(first)
    expect(fake.presented).toEqual([first, renewed])
    expect(broker.minted).toHaveLength(2)
    await turn()
  } finally {
    opened.stop()
  }
  await span(
    SHORT_TOKEN_LIFE_SECONDS * 1_000,
    "a live keeper would renew the second token before it expires",
  )
  await turn()
  expect(asked).toHaveLength(1)
  expect(fake.reconnects()).toBe(1)
  expect(broker.minted).toHaveLength(2)
  expect(warnings).toEqual([])
})

// If this test fails because it is brittle, delete it.
test("a pod session registered past the trade deadline still comes up, admitted", async () => {
  const SESSION = "ses_channel_pending"
  const started = Date.now()
  let refusals = 0
  let grantedAfter: number | undefined
  const minted: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => {
      if (refusals === 0) {
        refusals += 1
        return Response.json(
          {
            error: "invalid_grant",
            error_description: `pod_session_not_registered: No registration says this pod may write under the session name '${SESSION}'. A pod writes under a session name its deployment registered for it.`,
          },
          { status: 400 },
        )
      }
      grantedAfter ??= Date.now() - started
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
  servers.push(server)
  const home = makeDirectory()
  const tokenFile = join(home, "token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  const credential = brokerNatsCredential(
    {
      HOME: home,
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    },
    SESSION,
    "NATS_AUTH",
    300,
  )
  const fake = fakeDial()
  const opened = await dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "broker", broker: credential },
    },
    `claude-envoy-channel-${SESSION}`,
    () => {},
    fake.dial,
  ).then(
    (dialled) => dialled,
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  if (typeof opened === "string") throw new Error(`the channel server's start failed: ${opened}`)
  const [first] = minted
  if (first === undefined) throw new Error("the broker minted no token before the dial")
  expect(fake.presented).toEqual([first])
  expect(refusals).toBe(1)
  expect(grantedAfter).toBeGreaterThan(300)
  opened.stop()
}, 90_000)

async function heldBrokerAddress(): Promise<{ url: string; answer(broker: URL): void }> {
  let broker: URL | undefined
  const sockets = new Set<Socket>()
  const held = (socket: Socket): Socket => {
    sockets.add(socket)
    socket.on("close", () => sockets.delete(socket))
    return socket
  }
  const front = createServer((client) => {
    held(client).on("error", () => {})
    if (broker === undefined) {
      client.resetAndDestroy()
      return
    }
    const upstream = held(connect(Number(broker.port), broker.hostname))
    upstream.on("error", () => client.destroy())
    client.on("error", () => upstream.destroy())
    client.pipe(upstream)
    upstream.pipe(client)
  })
  const listening = Promise.withResolvers<void>()
  front.once("error", listening.reject)
  const host = loopbackHost()
  front.listen(0, host, listening.resolve)
  await listening.promise
  servers.push({
    stop: () => {
      for (const socket of sockets) socket.destroy()
      front.close()
    },
  })
  const address = front.address()
  if (address === null || typeof address === "string") throw new Error("the front has no TCP port")
  return {
    url: `http://${host}:${address.port}`,
    answer: (url) => {
      broker = url
    },
  }
}

test("a channel server's start waits through a broker that drops every connection, and comes up when it answers", async () => {
  const SESSION = "ses_channel_broker_down"
  const address = await heldBrokerAddress()
  const minted: string[] = []
  const broker = Bun.serve({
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
  servers.push(broker)
  const home = makeDirectory()
  const tokenFile = join(home, "token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  const credential = brokerNatsCredential(
    {
      HOME: home,
      AGENT_SECRETS_URL: address.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    },
    SESSION,
    "NATS_AUTH",
    300,
  )
  let refused = 0
  const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
    if (!String(line).includes("trading again")) return
    refused += 1
    if (refused === 1) address.answer(broker.url)
  })
  try {
    const fake = fakeDial()
    const opened = await dialChannelNats(
      {
        natsUrls: ["nats://nats.test:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "broker", broker: credential },
      },
      `claude-envoy-channel-${SESSION}`,
      () => {},
      fake.dial,
    ).then(
      (dialled) => dialled,
      (error: unknown) => (error instanceof Error ? error.message : String(error)),
    )
    if (typeof opened === "string") throw new Error(`the channel server's start failed: ${opened}`)
    const [first] = minted
    if (first === undefined) throw new Error("the broker minted no token before the dial")
    expect(fake.presented).toEqual([first])
    expect(refused).toBe(1)
    opened.stop()
  } finally {
    warn.mockRestore()
  }
}, 90_000)

test("a first dial whose broker token the hub refuses twice drops it, presents the next one traded, and says so", async () => {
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
  servers.push(server)
  const home = makeDirectory()
  const tokenFile = join(home, "token")
  await writeFile(tokenFile, `${fixtureSecret("machine")}\n`)
  const credential = brokerNatsCredential(
    {
      HOME: home,
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    },
    "ses_channel_refused_twice",
  )
  const fake = fakeDial()
  let refusals = 0
  const dial = async (options: ConnectionOptions): Promise<NatsConnection> => {
    if (refusals < 2) {
      refusals += 1
      const authenticator = options.authenticator as Authenticator
      authenticator("nonce")
      throw new errors.AuthorizationError("Authorization Violation")
    }
    return fake.dial(options)
  }
  const warnings: string[] = []
  const opened = await dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "broker", broker: credential },
    },
    "claude-envoy-channel-ses_channel_refused_twice",
    (text) => warnings.push(text),
    dial,
    undefined,
    undefined,
    { delay: () => credential.ready(), random: () => 0 },
  )
  opened.stop()
  expect(minted).toHaveLength(2)
  expect(fake.presented).toEqual(minted.slice(1))
  expect(warnings.filter((text) => text.includes(NATS_DIAL_TOKEN_DROPPED))).toHaveLength(1)
}, 15_000)

test("dialChannelNats runs no keeper and no follow for a connection with no broker token", async () => {
  const fake = fakeDial()
  const opened = await dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_plain",
    () => {},
    fake.dial,
  )
  try {
    expect(opened.followSession).toBeUndefined()
    expect(fake.presented).toEqual([])
    await turn()
    expect(fake.statusReads()).toBe(0)
    expect(fake.reconnects()).toBe(0)
  } finally {
    opened.stop()
  }
})

// If this test fails because it is brittle, delete it.
test("a failed dial names its servers by their setting, never by any part of them", async () => {
  const refused = async (): Promise<NatsConnection> => {
    throw new errors.ConnectionError("connection refused")
  }
  const userinfo = (...parts: string[]) => `${parts.join(":")}@`
  const servers = [
    `nats://${userinfo("E2_SENTINEL_TOKEN")}127.0.0.1:4222`,
    `tls://${userinfo("operator", "E2_SENTINEL_PASSWORD")}nats.example:4443`,
    "127.0.0.1:4223",
    `${userinfo("E2_SENTINEL_BARE")}localhost:4224`,
    "E2_SENTINEL_MALFORMED nats address",
  ]
  const failure = await dialChannelNats(
    { natsUrls: servers, natsServersSetting: "ENVOY_NATS_URL", natsCredential: { kind: "none" } },
    "claude-envoy-channel-ses_redact",
    () => {},
    refused,
    undefined,
    DIAL_ONCE,
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(failure).toBe(
    "could not connect to NATS at the 5 servers ENVOY_NATS_URL names presenting no credential: connection refused",
  )
  expect(failure).not.toContain("E2_SENTINEL")
})

// If this test fails because it is brittle, delete it.
test("a credential pasted as a bare server address is never named", async () => {
  const seed = new TextDecoder().decode(nkeys.createUser().getSeed())
  const segments = Array.from({ length: 3 }, () =>
    crypto.randomUUID().replaceAll("-", "").repeat(2),
  )
  const refused = async (): Promise<NatsConnection> => {
    throw unresolved(seed.toLowerCase())
  }
  const failure = await dialChannelNats(
    {
      natsUrls: [seed, `nats://${seed}`, segments.join("."), "nats.example:4222"],
      natsServersSetting: "envoy.natsUrls in /home/u/.claude/envoy.json",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_seed",
    () => {},
    refused,
    undefined,
    DIAL_ONCE,
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(failure.toLowerCase()).not.toContain(seed.toLowerCase())
  for (const segment of segments) expect(failure.toLowerCase()).not.toContain(segment.toLowerCase())
  expect(failure).toBe(
    "could not connect to NATS at the 4 servers envoy.natsUrls in /home/u/.claude/envoy.json names presenting no credential: getaddrinfo EAI_AGAIN",
  )
})

// If this test fails because it is brittle, delete it.
test("a token holding an unencoded / is named by none of its segments", async () => {
  const userinfo = (...parts: string[]) => `${parts.join(":")}@`
  const refused = async (): Promise<NatsConnection> => {
    throw unresolved("e2sentineltok")
  }
  const failure = await dialChannelNats(
    {
      natsUrls: [`nats://${userinfo("e2sentineltok/def+gh==")}127.0.0.1:4222`],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_slash",
    () => {},
    refused,
    undefined,
    DIAL_ONCE,
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(failure).toBe(
    "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: getaddrinfo EAI_AGAIN",
  )
})

test("a stop ends the wait for the token and for the dial, and closes a connection made late", async () => {
  const STOPPING = "the channel server stopped before its NATS subscriptions reached the server"
  const made = Promise.withResolvers<NatsConnection>()
  let closed = 0
  const late = {
    close: async () => {
      closed += 1
    },
  } as unknown as NatsConnection
  const stopping = new AbortController()
  const dialing = dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_stop",
    () => {},
    () => {
      queueMicrotask(() => stopping.abort())
      return made.promise
    },
    stopping.signal,
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(await dialing).toBe(STOPPING)
  made.resolve(late)
  await turn()
  expect(closed).toBe(1)

  const waiting = new AbortController()
  const broker = {
    ready: () => {
      queueMicrotask(() => waiting.abort())
      return new Promise<void>(() => undefined)
    },
  } as unknown as BrokerNatsCredential
  const trading = dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "broker", broker },
    },
    "claude-envoy-channel-ses_trade",
    () => {},
    async () => {
      throw new Error("dialled before the token")
    },
    waiting.signal,
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(await trading).toBe(STOPPING)
})

const DIAL_ONCE = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 }
const QUICK_FOR_LIFE = { firstDelayMs: 5, maxDelayMs: 5, budgetMs: Number.POSITIVE_INFINITY }

// If this test fails because it is brittle, delete it.
test("dialChannelNats dials again: a dial refused twice then answered comes up, naming each redial", async () => {
  const fake = fakeDial()
  const timeouts: (number | undefined)[] = []
  let dials = 0
  const dial = async (options: ConnectionOptions): Promise<NatsConnection> => {
    timeouts.push(options.timeout)
    dials += 1
    if (dials <= 2) throw new errors.AuthorizationError("Authentication Timeout")
    return fake.dial(options)
  }
  const warnings: string[] = []
  const opened = await dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_redial",
    (text) => warnings.push(text),
    dial,
    undefined,
    QUICK_FOR_LIFE,
  )
  opened.stop()
  expect(dials).toBe(3)
  expect(timeouts).toEqual([10_000, 10_000, 10_000])
  expect(warnings).toEqual([
    "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: Authentication Timeout; dialing again in 5 ms",
    "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: Authentication Timeout; dialing again in 5 ms",
  ])
})

test("dialChannelNats dials again until it stops: a stop during a wait ends the start, and no dial follows", async () => {
  const STOPPING = "the channel server stopped before its NATS subscriptions reached the server"
  const stopping = new AbortController()
  let dials = 0
  const dial = async (): Promise<NatsConnection> => {
    dials += 1
    throw new errors.ConnectionError("connection refused")
  }
  const redial = Promise.withResolvers<void>()
  const failure = dialChannelNats(
    {
      natsUrls: ["nats://nats.test:4222"],
      natsServersSetting: "ENVOY_NATS_URL",
      natsCredential: { kind: "none" },
    },
    "claude-envoy-channel-ses_stop",
    () => stopping.abort(),
    dial,
    stopping.signal,
    { firstDelayMs: 200, maxDelayMs: 200, budgetMs: Number.POSITIVE_INFINITY },
    { delay: () => redial.promise },
  ).then(
    () => "dialled",
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
  expect(await failure).toBe(STOPPING)
  redial.resolve()
  await turn()
  expect(dials).toBe(1)
})

test("the connection name the server sees ends with the channel's build", async () => {
  const commit = "0123456789abcdef0123456789abcdef01234567"
  const image = join(makeDirectory(), "dist")
  await mkdir(image, { recursive: true })
  await writeFile(join(image, "build-commit"), `${commit}\n`)
  const rows = [
    {
      name: channelConnectionName(
        "claude-envoy-channel-ses_build",
        join(image, "envoy-channel.js"),
        "@sjawhar/claude-envoy",
      ),
      want: `claude-envoy-channel-ses_build legion@${commit}`,
    },
    {
      name: channelConnectionName(
        "codex-envoy-channel-ses_build",
        "/home/me/.codex/plugins/cache/legion-plugins/codex-envoy/6.0.0/dist/envoy-channel.js",
        "@sjawhar/codex-envoy",
      ),
      want: "codex-envoy-channel-ses_build @sjawhar/codex-envoy@6.0.0",
    },
    {
      name: channelConnectionName(
        "claude-envoy-channel-ses_build",
        "/work/legion/packages/claude-envoy/dist/envoy-channel.js",
        "@sjawhar/claude-envoy",
      ),
      want: "claude-envoy-channel-ses_build",
    },
  ]
  for (const row of rows) {
    const seen: string[] = []
    await dialChannelNats(
      {
        natsUrls: ["nats://nats.test:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "none" },
      },
      row.name,
      () => {},
      async (options: ConnectionOptions): Promise<NatsConnection> => {
        seen.push(options.name ?? "")
        throw new errors.ConnectionError("connection refused")
      },
      undefined,
      DIAL_ONCE,
    ).catch(() => undefined)
    expect(seen).toEqual([row.want])
  }
})
