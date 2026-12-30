import { afterEach } from "bun:test"
import { basename } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import {
  type Choice,
  createScheduler,
  type ScheduledProcess,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler"
import type { ListenerModel } from "@legion/envoy-client/test/listener-model"
import {
  createEnvoyClient,
  createInterestScope,
  type EnvoyClient,
  newClientInstanceID,
} from "@legion/envoy-client/transport"
import type { ChannelConnectionStatus, ChannelTopicSubscription } from "../src/channel-topics"
import type { ChannelSession, ChannelSessionOptions } from "../src/envoy-channel-server"
import {
  type SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import { FakeNats, sessionOptions } from "./channel-session-harness"

export interface ClaudeProduct {
  readonly startChannelSession: (options: ChannelSessionOptions) => Promise<ChannelSession>
  readonly identity: (sessionID: string) => SessionIdentity
}

export interface RelayFrame {
  readonly subject: string
  readonly seq: number
  readonly raw: string
  readonly reply: string
  readonly storedAt?: string
}

export interface ClaudeProcess {
  readonly process: ScheduledProcess
  readonly pid: number
  readonly connection: ScheduledNats
  readonly client: EnvoyClient
  readonly start: (
    stateDirectory: string,
    sessionID: string,
    extra?: Partial<ChannelSessionOptions>,
  ) => Promise<ChannelSession>
  /**
   * Writes the session id to this process's handoff file, as Claude's SessionStart hook does on
   * /clear or /resume.
   */
  readonly handOff: (stateDirectory: string, sessionID: string) => Promise<void>
  readonly relay: (sessionID: string, frame: RelayFrame) => void
  readonly status: (type: ChannelConnectionStatus["type"]) => void
}

export interface ScheduledClaude {
  readonly scheduler: Scheduler
  readonly start: (name: string, options?: { readonly offset?: number }) => ClaudeProcess
  readonly kill: (process: ClaudeProcess) => void
}

function never<T>(): Promise<T> {
  return Promise.withResolvers<T>().promise
}

const PID_MAX_LIMIT = 4_194_304

export function replayStateCommit(name: string, args: readonly unknown[]): string | undefined {
  if (name !== "rename") return undefined
  const file = basename(String(args[1]))
  return file.startsWith("replay-") ? `replay state ${file}` : undefined
}

export function choicesOf(
  process: string,
  ...kinds: readonly Choice["kind"][]
): (choice: Choice) => boolean {
  return (choice) => choice.process === process && kinds.includes(choice.kind)
}

export class ScheduledNats extends FakeNats {
  private frozen = false

  constructor(private readonly owner: ScheduledProcess) {
    super()
    owner.onKill(() => {
      this.frozen = true
    })
  }

  override subscribe(subject: string): ChannelTopicSubscription {
    const inner = super.subscribe(subject)
    const isFrozen = () => this.frozen
    return {
      unsubscribe: () => inner.unsubscribe(),
      async *[Symbol.asyncIterator]() {
        for await (const message of inner) {
          if (isFrozen()) await never<void>()
          yield message
        }
      },
    }
  }

  override flush(): Promise<void> {
    return this.frozen ? never<void>() : super.flush()
  }

  override publish(subject: string, data: Uint8Array): void {
    if (!this.frozen) super.publish(subject, data)
  }

  scheduledRelay(sessionID: string, frame: RelayFrame): void {
    this.owner.frame(
      deliverSubject(sessionID),
      `relay frame ${frame.seq} on ${frame.subject}`,
      () => this.emitRelay(sessionID, frame),
    )
  }

  scheduledStatus(type: ChannelConnectionStatus["type"]): void {
    this.owner.frame("status", `a ${type} status`, () => this.emitStatus(type))
  }
}

export function useScheduledClaude(): (
  listener: ListenerModel,
  options: { readonly seed: number; readonly product: ClaudeProduct },
) => ScheduledClaude {
  let current: Scheduler | undefined
  const realKill = globalThis.process.kill
  const simulated = new Map<number, ScheduledProcess>()
  afterEach(() => {
    current?.uninstall()
    current = undefined
    simulated.clear()
    globalThis.process.kill = realKill
  })
  return (listener, { seed, product }) => {
    const scheduler = createScheduler({ seed, listener })
    current = scheduler
    globalThis.process.kill = (pid: number, signal?: string | number) => {
      const owner = simulated.get(pid)
      if (owner === undefined) return realKill.call(globalThis.process, pid, signal)
      if (signal !== 0) {
        throw new Error(`${owner.name}'s simulated pid ${pid} answers only signal 0, not ${signal}`)
      }
      if (owner.alive()) return true
      throw Object.assign(new Error(`kill ESRCH: ${owner.name} was killed`), { code: "ESRCH" })
    }
    const start: ScheduledClaude["start"] = (name, options = {}) => {
      const process = scheduler.start(name, options)
      const pid = PID_MAX_LIMIT + simulated.size
      simulated.set(pid, process)
      const connection = new ScheduledNats(process)
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        interestScope: createInterestScope(process.now),
        retryDraw: process.random,
        fetch: scheduler.fetchFor(process, async () => Response.json({})),
      })
      const clientInstanceID = process.run(() => newClientInstanceID())
      return {
        process,
        pid,
        connection,
        client,
        start: (stateDirectory, sessionID, extra = {}) =>
          process.run(() =>
            product.startChannelSession(
              sessionOptions(product.identity(sessionID), stateDirectory, {
                client,
                connection,
                clientInstanceID,
                scheduleRetry: (run, delayMs) =>
                  process.timer(run, delayMs, { source: "scheduleRetry" }).clear,
                ...extra,
              }),
            ),
          ),
        handOff: (stateDirectory, sessionID) =>
          writeSessionHandoff(sessionHandoffFile(stateDirectory, pid), sessionID),
        relay: (sessionID, frame) => connection.scheduledRelay(sessionID, frame),
        status: (type) => connection.scheduledStatus(type),
      }
    }
    return { scheduler, start, kill: ({ process }) => scheduler.kill(process) }
  }
}
