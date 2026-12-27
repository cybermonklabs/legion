#!/usr/bin/env bun
import { randomBytes } from "node:crypto"
import { mkdirSync, readFileSync } from "node:fs"
import { join } from "node:path"
import { DELIVERY_CAPABILITIES } from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { messageFor } from "@legion/envoy-client/errors"
import { RelayHeader } from "@legion/envoy-client/relay-frame"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { connect, type NatsConnection } from "nats"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"

interface Command {
  readonly op:
    | "start"
    | "stop"
    | "crash"
    | "silence"
    | "speak"
    | "give-back"
    | "give-each-back"
    | "read"
  readonly session: string
  readonly listener?: string
  readonly plugin?: string
  readonly topics?: readonly string[]
  readonly from?: number
}

type HostEvent =
  | { readonly kind: "handed"; readonly seq: number; readonly subject: string; readonly data: string }
  | { readonly kind: "shown"; readonly seq: number; readonly text: string }
  | { readonly kind: "given-back" }
  | { readonly kind: "unheard"; readonly seq: number }

interface Waiting {
  readonly seq: number
  readonly reply: string | undefined
  readonly eventId: string | undefined
}

const HEARTBEAT_MS = 60_000

function setting(name: string): string {
  const value = process.env[name]
  if (value === undefined || value === "") throw new Error(`comment-host: ${name} is required`)
  return value
}

const natsUrl = setting("COMMENT_HOST_NATS_URL")
const stateRoot = setting("COMMENT_HOST_STATE_DIR")
const token = readFileSync(setting("COMMENT_HOST_TOKEN_FILE"), "utf8").trim()

function eventIdOf(data: string): string | undefined {
  const envelope = JSON.parse(data) as { readonly event_id?: unknown }
  return typeof envelope.event_id === "string" ? envelope.event_id : undefined
}

class HostedSession {
  readonly events: HostEvent[] = []
  private waiting: Waiting[] = []
  private silent = false
  private crashed = false
  private givesBack = 0
  private running: { readonly session: ChannelSession; readonly nats: NatsConnection } | undefined

  constructor(readonly id: string) {}

  handed(message: ChannelBrokerMessage): void {
    if (message.headers?.get(RelayHeader.probe) === "1") return
    const data = new TextDecoder().decode(message.data)
    const seq = Number(message.headers?.get(RelayHeader.streamSeq))
    this.waiting.push({ seq, reply: message.reply, eventId: eventIdOf(data) })
    this.events.push({
      kind: "handed",
      seq,
      subject: message.headers?.get(RelayHeader.subject) ?? message.subject,
      data,
    })
  }

  sends(subject: string, data: Uint8Array | undefined): boolean {
    if (this.crashed) return false
    const body = new TextDecoder().decode(data)
    if (body !== "done" && body !== "nak") return true
    const answered = this.waiting.find(({ reply }) => reply === subject)
    if (answered === undefined) return true
    this.waiting = this.waiting.filter((one) => one !== answered)
    if (body === "nak" || !this.silent) return true
    this.events.push({ kind: "unheard", seq: answered.seq })
    return false
  }

  show(text: string, eventId: string | undefined): void {
    if (this.givesBack > 0) {
      this.givesBack -= 1
      this.events.push({ kind: "given-back" })
      throw new Error("the program gives the message back")
    }
    const shown = this.waiting.find((one) => one.eventId === eventId)
    this.events.push({ kind: "shown", seq: shown?.seq ?? 0, text })
  }

  async start(listener: string, plugin: string, topics: readonly string[]): Promise<void> {
    if (this.running !== undefined) throw new Error(`${this.id} runs already`)
    this.waiting = []
    this.silent = false
    this.crashed = false
    this.givesBack = 0
    const stateDirectory = join(stateRoot, this.id)
    mkdirSync(stateDirectory, { recursive: true })
    const nats = await connect({ servers: natsUrl, name: `comment-host-${this.id}` })
    const session = await startChannelSession({
      identity: new SessionIdentity(this.id, stateDirectory),
      connection: this.connection(nats),
      notifier: {
        notification: async ({ content, eventId }) => {
          this.show(content, eventId)
        },
      },
      capabilities: () => DELIVERY_CAPABILITIES,
      client: createEnvoyClient({
        baseUrl: listener,
        fetch,
        credential: bearerCredential(token),
      }),
      heartbeatMs: HEARTBEAT_MS,
      configFile: sessionConfigFile("claude", process.env),
      stateDirectory,
      clientInstanceID: randomBytes(16).toString("hex"),
      pluginName: `@sjawhar/${plugin}`,
      pluginVersion: "comment-host",
    })
    this.running = { session, nats }
    if (topics.length > 0) {
      const { registrationError } = await session.follow(topics)
      if (registrationError !== undefined) throw new Error(registrationError)
    }
  }

  async stop(crash: boolean): Promise<void> {
    const { running } = this
    if (running === undefined) throw new Error(`${this.id} does not run`)
    this.running = undefined
    this.crashed = crash
    await running.session.shutdown(async () => true)
    await running.nats.close()
  }

  silence(silent: boolean): void {
    this.silent = silent
  }

  giveBack(times: number): void {
    this.givesBack += times
  }

  private connection(nats: NatsConnection): ChannelConnection {
    const handed = (message: ChannelBrokerMessage): void => this.handed(message)
    return {
      subscribe(subject): ChannelTopicSubscription {
        const subscription = nats.subscribe(subject)
        return {
          unsubscribe: () => subscription.unsubscribe(),
          async *[Symbol.asyncIterator]() {
            for await (const message of subscription) {
              handed(message)
              yield message
            }
          },
        }
      },
      publish: (subject, data) => {
        if (this.sends(subject, data)) nats.publish(subject, data)
      },
      flush: () => nats.flush(),
      isClosed: () => nats.isClosed(),
      drain: () => nats.drain(),
      close: () => nats.close(),
      status: () => nats.status(),
      closed: () => nats.closed(),
    }
  }
}

const sessions = new Map<string, HostedSession>()

function hosted(id: string): HostedSession {
  let session = sessions.get(id)
  if (session === undefined) {
    session = new HostedSession(id)
    sessions.set(id, session)
  }
  return session
}

async function run(command: Command): Promise<Record<string, unknown>> {
  const session = hosted(command.session)
  switch (command.op) {
    case "start":
      if (command.listener === undefined) throw new Error("start names no listener")
      await session.start(command.listener, command.plugin ?? "claude-envoy", command.topics ?? [])
      return {}
    case "stop":
    case "crash":
      await session.stop(command.op === "crash")
      return {}
    case "silence":
    case "speak":
      session.silence(command.op === "silence")
      return {}
    case "give-back":
    case "give-each-back":
      session.giveBack(command.op === "give-back" ? 1 : Number.POSITIVE_INFINITY)
      return {}
    case "read":
      return { events: session.events.slice(command.from ?? 0) }
  }
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  idleTimeout: 0,
  async fetch(request) {
    try {
      return Response.json(await run((await request.json()) as Command))
    } catch (error) {
      return Response.json({ error: messageFor(error) }, { status: 500 })
    }
  },
})
process.stdout.write(`comment-host serves on ${server.port}\n`)
