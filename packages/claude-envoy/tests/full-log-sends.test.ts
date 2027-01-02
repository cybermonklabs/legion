import { afterAll, beforeAll, describe, expect, test } from "bun:test"
import { mkdirSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  type EnvoyStack,
  envoyStackEnabled,
  natsdAddresses,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack"
import { createEnvoyClient, type EnvoyFetch } from "@legion/envoy-client/transport"
import { settled, span, until } from "@legion/test-fixtures/wait"
import type { NatsConnection } from "@nats-io/nats-core"
import { connect } from "@nats-io/transport-node"
import { type ChannelSession, executeEnvoyTool } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"

const STREAM = "ENVOY_NOTIFICATIONS"
const SENDER = "ses_full_log_sender"
const LINK_DENIES = JSON.stringify(["notifications.>", "$KV.>"])

interface StreamInfo {
  readonly config: Record<string, unknown>
  readonly state: {
    readonly messages: number
    readonly last_seq: number
    readonly subjects?: Record<string, number>
  }
}

async function askStream(
  nats: NatsConnection,
  call: "CREATE" | "INFO" | "UPDATE",
  body: Record<string, unknown> = {},
): Promise<StreamInfo> {
  const answer = await nats.request(`$JS.API.STREAM.${call}.${STREAM}`, JSON.stringify(body), {
    timeout: 5_000,
  })
  const read = answer.json<StreamInfo & { readonly error?: { readonly description: string } }>()
  if (read.error !== undefined) throw new Error(`STREAM.${call}: ${read.error.description}`)
  return read
}

async function storedOn(nats: NatsConnection, topic: string): Promise<number> {
  const { state } = await askStream(nats, "INFO", { subjects_filter: topic })
  return state.subjects?.[topic] ?? 0
}

async function refuseNewMessages(nats: NatsConnection): Promise<() => Promise<unknown>> {
  const { config, state } = await askStream(nats, "INFO")
  await askStream(nats, "UPDATE", { ...config, max_msgs: state.messages })
  return () => askStream(nats, "UPDATE", config)
}

function counted(send: EnvoyFetch): { readonly fetch: EnvoyFetch; readonly tries: () => number } {
  let tries = 0
  return {
    fetch: (input, init) => {
      tries += 1
      return send(input, init)
    },
    tries: () => tries,
  }
}

function publishWithTool(
  envoyUrl: string,
  send: EnvoyFetch,
  topic: string,
  sendWaitMs?: number,
): Promise<unknown> {
  return executeEnvoyTool(
    {
      identity: new SessionIdentity(SENDER, "/tmp"),
      client: createEnvoyClient({ baseUrl: envoyUrl, fetch: send, sendWaitMs }),
      session: {} as ChannelSession,
      clientInstanceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
    },
    "envoy_publish",
    { topic, message: "stored once" },
  )
}

const stackDirectory = useEnvoyStackDirectory()

describe.skipIf(!envoyStackEnabled)("a message sent while the message log refuses", () => {
  let old: EnvoyStack
  let oldLog: NatsConnection
  const ends: (() => Promise<unknown>)[] = []

  beforeAll(async () => {
    const work = join(stackDirectory, "old")
    mkdirSync(work)
    const natsConfig = join(work, "nats.conf")
    writeFileSync(natsConfig, 'jetstream { domain: "old" }\nleafnodes { port: -1 }\n')
    old = await startEnvoyStack({ work, natsConfig })
    ends.push(() => old.stop())
    oldLog = await connect({ servers: [old.natsUrl], name: SENDER })
    ends.push(() => oldLog.close())
    await publishWithTool(old.envoyUrl, fetch, "notifications.team.full-log.first")
  })
  afterAll(async () => {
    for (const end of ends.reverse()) await end()
  })

  test("for 20 seconds is published by the tool, and is there once", async () => {
    const topic = "notifications.team.full-log.twenty"
    const takeThem = await refuseNewMessages(oldLog)
    const open = span(20_000, "the message log refuses each message").then(takeThem)
    const sends = counted(fetch)
    const published = await publishWithTool(old.envoyUrl, sends.fetch, topic).finally(() => open)
    expect(published).toMatchObject({ message: expect.stringMatching(/^published /), topic })
    expect(sends.tries()).toBeGreaterThan(2)
    expect(await storedOn(oldLog, topic)).toBe(1)
  })

  test("for 3 seconds is published by a plugin that does not wait, in one request", async () => {
    const topic = "notifications.team.full-log.three"
    const takeThem = await refuseNewMessages(oldLog)
    const open = span(3_000, "the message log refuses each message").then(takeThem)
    const sends = counted(fetch)
    const client = createEnvoyClient({ baseUrl: old.envoyUrl, fetch: sends.fetch })
    const published = await client
      .publish({ sourceSessionID: SENDER, topic, message: "stored once" })
      .finally(() => open)
    expect(published).toMatchObject({ envelope: { topic } })
    expect(sends.tries()).toBe(1)
    expect(await storedOn(oldLog, topic)).toBe(1)
  })

  test("for longer than the tool waits is not sent, and does not arrive later", async () => {
    const topic = "notifications.team.full-log.longer"
    const takeThem = await refuseNewMessages(oldLog)
    const sends = counted(fetch)
    const refused = await publishWithTool(old.envoyUrl, sends.fetch, topic, 15_000)
      .then(
        () => "it was published",
        (error: unknown) => String(error),
      )
      .finally(takeThem)
    expect(refused).toContain(`Not sent to ${topic}: Envoy stored nothing in `)
    expect(sends.tries()).toBeGreaterThan(2)
    await span(6_000, "a try that the listener still held would be stored within its request")
    expect(await storedOn(oldLog, topic)).toBe(0)
  })

  test("is there once where the old log stored it, its answer was lost and the next try reaches the new log", async () => {
    const topic = "notifications.team.full-log.moved"
    const stored = Promise.withResolvers<number>()
    let moved: EnvoyStack | undefined
    let first = true
    const published = publishWithTool(
      old.envoyUrl,
      async (input, init) => {
        if (first) {
          first = false
          stored.resolve((await fetch(input, init)).status)
          throw new DOMException("The operation timed out.", "TimeoutError")
        }
        if (moved === undefined) {
          throw Object.assign(new TypeError("Unable to connect."), { code: "ECONNREFUSED" })
        }
        return fetch(String(input).replace(old.envoyUrl, moved.envoyUrl), init)
      },
      topic,
    )
    expect(await settled("the old log's answer", stored.promise)).toBe(200)
    expect(await storedOn(oldLog, topic)).toBe(1)

    const varz = await fetch(`${old.monitorUrl}/varz`)
    const { leaf } = (await varz.json()) as { leaf: { host: string; port: number } }
    const work = join(stackDirectory, "new")
    mkdirSync(work)
    const natsConfig = join(work, "nats.conf")
    writeFileSync(
      natsConfig,
      `jetstream { domain: "new" }\nleafnodes { remotes: [{ url: "nats-leaf://${leaf.host}:${leaf.port}", deny_imports: ${LINK_DENIES}, deny_exports: ${LINK_DENIES} }] }\n`,
    )
    let newLog: NatsConnection | undefined
    moved = await startEnvoyStack({
      work,
      natsConfig,
      portChosen: async () => {
        const address = natsdAddresses(join(work, "natsd.log"))
        const nats = await connect({ servers: [`nats://${address?.client}`], name: SENDER })
        newLog = nats
        ends.push(() => nats.close())
        const { config, state } = await askStream(oldLog, "INFO")
        const { subjects: _subjects, ...kept } = config
        const mirror = { name: STREAM, external: { api: "$JS.old.API" } }
        await askStream(nats, "CREATE", { ...kept, mirror })
        await until("the new log to hold each message of the old one", async () => {
          return (await askStream(nats, "INFO")).state.last_seq === state.last_seq
        })
        await askStream(nats, "UPDATE", config)
        await oldLog.close()
        await old.stop()
      },
    })
    ends.push(async () => moved?.stop())

    expect(await settled("the tool's answer", published)).toMatchObject({
      message: expect.stringMatching(/^published /),
      topic,
    })
    if (newLog === undefined) throw new Error("the new log was not reached")
    expect(await storedOn(newLog, topic)).toBe(1)
  })
})
