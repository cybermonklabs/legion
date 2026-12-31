import { afterEach } from "bun:test"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type Binding, type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { type SavedFollows, savedFollows } from "@legion/envoy-client/host/saved-follows"
import {
  type Choice,
  createScheduler,
  type ScheduledProcess,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler"
import type { ListenerModel } from "@legion/envoy-client/test/listener-model"
import {
  createEnvoyClient,
  type EnvoyClient,
  newClientInstanceID,
} from "@legion/envoy-client/transport"
import type { ChannelConnectionStatus, ChannelTopicSubscription } from "../src/channel-topics"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import type {
  ChannelSession,
  ChannelSessionOptions,
  OpenHostRecords,
} from "../src/envoy-channel-server"
import {
  type SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import { FakeNats, optionsWithoutRecords, optionsWithRecords } from "./channel-session-harness"

export interface ClaudeProduct {
  readonly startChannelSession: (options: ChannelSessionOptions) => Promise<ChannelSession>
  readonly identity: (sessionID: string) => SessionIdentity
}

interface RelayFrame {
  readonly subject: string
  readonly seq: number
  readonly raw: string
  readonly reply: string
  readonly storedAt?: string
}

type SessionExtra = Partial<Pick<ChannelSessionOptions, "handoffPid" | "notifier">>

export interface ClaudeProcess {
  readonly process: ScheduledProcess
  readonly pid: number
  readonly connection: ScheduledNats
  readonly client: EnvoyClient
  readonly start: (
    stateDirectory: string,
    sessionID: string,
    extra?: SessionExtra,
  ) => Promise<ChannelSession>
  readonly handOff: (stateDirectory: string, sessionID: string) => Promise<void>
  readonly relay: (sessionID: string, frame: RelayFrame) => void
  readonly status: (type: ChannelConnectionStatus["type"]) => void
}

interface ScheduledClaude {
  readonly scheduler: Scheduler
  readonly start: (
    name: string,
    options?: { readonly offset?: number; readonly records?: false },
  ) => ClaudeProcess
  readonly kill: (process: ClaudeProcess) => void
  readonly saved: (sessionID: string) => SavedFollows
}

function never<T>(): Promise<T> {
  return Promise.withResolvers<T>().promise
}

const PID_MAX_LIMIT = 4_194_304

const openRecords =
  (saved: HostRecord[]): OpenHostRecords =>
  async ({ binding }) => {
    const read = () => projectRecords(binding, saved)
    const view = read()
    if (view.kind !== "found") return view
    const absent = async () => ({ kind: "absent" }) as const
    const append = async (_binding: Binding, batch: readonly HostRecord[]) => {
      saved.push(...batch)
      return {
        kind: "committed",
        receipt: {
          binding,
          journal: { journalId: binding.journalId, incarnation: "memory" },
          frontier: { kind: "entry", entryId: "entry", ordinal: saved.length },
          fence: { kind: "local" },
        },
      } as const
    }
    const records: DeliveryRecords = {
      capability: "confirmed",
      read: async () => read(),
      findRow: absent,
      findRepeat: absent,
      confirmRow: absent,
      prepareCard: async (_identity, content) => ({ kind: "found", value: content }),
      append,
      appendIf: async (own, batch, may) => {
        const found = read()
        return found.kind === "found" && may(found.value)
          ? await append(own, batch)
          : { kind: "refused" }
      },
    }
    return { kind: "found", value: { records, view: view.value } }
  }

export function choicesOf(
  process: string,
  ...kinds: readonly Choice["kind"][]
): (choice: Choice) => boolean {
  return (choice) => choice.process === process && kinds.includes(choice.kind)
}

export async function act<T>(
  scheduler: Scheduler,
  { process }: ClaudeProcess,
  what: string,
  body: () => Promise<T>,
): Promise<{ readonly pending: Promise<T> }> {
  const { outcome } = await scheduler.inject(`${process.name}:${what}`, () => process.run(body))
  return { pending: outcome }
}

export async function acted<T>(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  what: string,
  body: () => Promise<T>,
): Promise<T> {
  const { name } = claude.process
  const { pending } = await act(scheduler, claude, what, body)
  return await scheduler.drive(`${name}'s ${what}`, pending, choicesOf(name, "write"))
}

export function started(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  stateDirectory: string,
  sessionID: string,
  extra?: SessionExtra,
): Promise<ChannelSession> {
  return acted(scheduler, claude, "start", () => claude.start(stateDirectory, sessionID, extra))
}

export async function stopped(
  scheduler: Scheduler,
  claude: ClaudeProcess,
  session: ChannelSession | undefined,
): Promise<void> {
  const { name, alive, run } = claude.process
  if (session === undefined || !alive()) return
  await scheduler.drive(
    `${name}'s shutdown`,
    run(() => session.shutdown()),
    choicesOf(name, "write"),
  )
}

export async function takeFrame(scheduler: Scheduler, { process }: ClaudeProcess): Promise<void> {
  const frame = scheduler.choices().find(choicesOf(process.name, "frame"))
  await scheduler.take(frame?.id ?? `no queued frame of ${process.name}`)
}

export async function takeDueTimers(scheduler: Scheduler, process: string): Promise<string[]> {
  const fired: string[] = []
  for (;;) {
    const due = scheduler.choices().find(choicesOf(process, "timer"))
    if (due === undefined) return fired
    fired.push(due.what)
    await scheduler.take(due.id)
  }
}

export async function takeHandoffPoll(scheduler: Scheduler, claude: ClaudeProcess): Promise<void> {
  const isTimer = choicesOf(claude.process.name, "timer")
  const poll = scheduler
    .choices()
    .find((choice) => isTimer(choice) && choice.what.startsWith("watchFile "))
  await scheduler.take(poll?.id ?? `no handoff poll of ${claude.process.name} is due`)
}

export function mail(
  claude: ClaudeProcess,
  sessionID: string,
  label: string,
  seq: number,
  storedAt: number,
  topic: string,
): void {
  claude.relay(sessionID, {
    subject: topic,
    seq,
    reply: `_INBOX.${label}`,
    storedAt: new Date(storedAt).toISOString(),
    raw: JSON.stringify({
      event_id: label,
      source: "agent",
      source_session: "ses_peer",
      topic,
      dedupe_key: `delivery-${label}`,
      issued_at: 1,
      payload_summary: label,
    }),
  })
}

export function dispatchRemoval(
  claude: ClaudeProcess,
  sessionID: string,
  label: string,
  storedAt: number,
  topics: readonly string[],
  seq = 1,
): void {
  const agent = `notifications.agent.${sessionID}`
  const by = { kind: "user", id: "alice" }
  claude.relay(sessionID, {
    subject: agent,
    seq,
    reply: `_INBOX.${label}`,
    storedAt: new Date(storedAt).toISOString(),
    raw: JSON.stringify({
      event_id: label,
      source: "dispatch",
      source_event_id: label,
      topic: agent,
      dedupe_key: `dispatch-${label}`,
      issued_at: 1,
      payload_summary: `${label} subscription removed`,
      payload: JSON.stringify({
        issue_key: "DSP-3",
        type: "subscription.removed",
        actor: by,
        payload: { session_id: sessionID, by, topics },
      }),
    }),
  })
}

class ScheduledNats extends FakeNats {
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
    const stores = new Map<string, HostRecord[]>()
    const storeOf = (sessionID: string): HostRecord[] => {
      const saved = stores.get(sessionID) ?? []
      stores.set(sessionID, saved)
      return saved
    }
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
    const start: ScheduledClaude["start"] = (name, { offset, records } = {}) => {
      const process = scheduler.start(name, offset === undefined ? {} : { offset })
      const pid = PID_MAX_LIMIT + simulated.size
      simulated.set(pid, process)
      const connection = new ScheduledNats(process)
      const sessions: ChannelSession[] = []
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: scheduler.fetchFor(process, async () => Response.json({})),
        stopping: () => sessions.some((session) => session.stopping()),
      })
      const clientInstanceID = process.run(() => newClientInstanceID())
      return {
        process,
        pid,
        connection,
        client,
        start: async (stateDirectory, sessionID, extra = {}) => {
          const own = {
            client,
            connection,
            clientInstanceID,
            scheduleRetry: (run: () => void, delayMs: number) =>
              process.timer(run, delayMs, { source: "scheduleRetry" }).clear,
            ...extra,
          }
          const identity = product.identity(sessionID)
          const options =
            records === false
              ? optionsWithoutRecords(identity, stateDirectory, own)
              : optionsWithRecords(identity, stateDirectory, {
                  ...own,
                  hostRecords: {
                    open: (opening) => openRecords(storeOf(opening.binding.sessionId))(opening),
                    file: (session) => `the records of ${session}`,
                  },
                })
          const session = await process.run(() => product.startChannelSession(options))
          sessions.push(session)
          return session
        },
        handOff: (stateDirectory, sessionID) =>
          writeSessionHandoff(sessionHandoffFile(stateDirectory, pid), sessionID),
        relay: (sessionID, frame) => connection.scheduledRelay(sessionID, frame),
        status: (type) => connection.scheduledStatus(type),
      }
    }
    return {
      scheduler,
      start,
      kill: ({ process }) => scheduler.kill(process),
      saved: (sessionID) =>
        savedFollows({ records: storeOf(sessionID).map((record) => ({ raw: "", record })) }),
    }
  }
}
