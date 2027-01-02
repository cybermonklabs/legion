import { randomUUID } from "node:crypto"
import { parseRoleClaimKey, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import type { EnvoyPresence } from "@legion/contracts/envoy-native"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { PathServers } from "@legion/envoy-client/envoy-settings"
import { type LoggableError, messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity, PersonIdentity } from "@legion/envoy-client/host/identity"
import type { NativeBuild } from "@legion/envoy-client/host/native-build"
import {
  createNativeRegistry,
  type NativeRegistry,
  type NativeRegistryOptions,
} from "@legion/envoy-client/host/native-registry"
import type { RecordView } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type {
  OpenRecord,
  SessionMailHarness,
  StoppedMessage,
} from "@legion/envoy-client/host/session-mail-host"
import {
  answeredByListener,
  linesOfNames,
  linesOfWishes,
  type NativeLine,
  takenOffIn,
  unlistedWishes,
} from "@legion/envoy-client/host/session-mail-news"
import { createToldSilences } from "@legion/envoy-client/host/session-outage"
import type { SessionRegistry } from "@legion/envoy-client/host/session-registry"
import type {
  NativeRemovalHost,
  NativeSession,
  RelayStart,
  Replacement,
  SessionTransportSetup,
  TopicChange,
} from "@legion/envoy-client/host/session-transport"
import { type DeliveryModes, noPathYet } from "@legion/envoy-client/host/transport-path"
import type { NativeClock } from "@legion/envoy-client/native/clock"
import type { NatsServers } from "@legion/envoy-client/nats-connection"
import type { NatsTokenFunctions } from "@legion/envoy-client/nats-credential"
import { listenerRoleKey } from "@legion/envoy-client/transport"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { tellUnmarkedWithdrawn, withdrawnNatively } from "@legion/pi-shared/stop-told"
import type { ReopenConnection } from "./channel-connection"
import type { ChannelConnection } from "./channel-topics"
import { type ClaudeRecordRuntime, WITHDRAWAL_SAVE_MS } from "./claude-record-delivery"
import { type ClaudeSessionWay, openClaudeSessionWay } from "./claude-session-way"
import type { StopQueueMark } from "./claude-stop"
import { nativeStreamConnection } from "./native-stream"
import type { MailHarness, MailHarnessHost } from "./session-mail-harness"

export interface NativeRelay {
  readonly connection: ChannelConnection
  readonly reopen: ReopenConnection
  readonly stop: () => void
}

export interface NativeSessionOptions extends NativeBuild {
  readonly servers: PathServers
  readonly signIn: (
    session: string,
    tokens: NatsTokenFunctions | undefined,
    servers: NatsServers,
  ) => ReturnType<SessionTransportSetup["signIn"]>
  readonly dialRelay: (session: string, given: RelayStart) => Promise<NativeRelay>
  readonly useStream: (connection: ChannelConnection) => void
  readonly harness: MailHarness
  readonly recordOf?: (session: string) => Promise<OpenRecord | undefined>
  readonly startsNew?: (previous: string, next: string) => Promise<boolean>
  readonly deliveryModes: () => DeliveryModes
  readonly clock: NativeClock
}

export interface NativeRelayLink extends NativeRelay {
  readonly sessionId: string
  readonly given: RelayStart
  connection: ChannelConnection
}

export interface NativeChannelHost {
  readonly native: NativeSessionOptions
  readonly session: () => string
  readonly clientInstanceID: string
  readonly directory: () => string
  readonly listener: NativeRegistryOptions["listener"]
  readonly clockOffset: () => number | undefined
  readonly presence: SessionTransportPresence
  readonly harness: (
    runtime: ClaudeRecordRuntime,
    stopEnds: MailHarnessHost["stopEnds"],
  ) => SessionMailHarness
  readonly removals: () => NativeRemovalHost
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>
  readonly left: (session: string) => Promise<readonly string[]>
  readonly openRelay: (runtime: ClaudeRecordRuntime, link: NativeRelayLink) => Promise<void>
  readonly closeRelay: (link: NativeRelayLink) => Promise<void>
  readonly began: NativeRegistryOptions["began"]
  readonly ended: (topics: readonly string[]) => void
  readonly knownTopics: () => readonly string[]
  readonly asked: () => readonly string[]
  readonly asks: (names: readonly string[]) => void
  readonly pathMoved: () => void
  readonly awaitsRole?: NativeRegistryOptions["awaitsRole"]
  readonly tell: (
    runtime: ClaudeRecordRuntime,
    delivery: DispatchDelivery,
    error: string,
  ) => Promise<void>
  readonly tellUntold: () => void
  readonly log: (line: string) => void
}

type SessionTransportPresence = (
  session: string,
  takes: Parameters<SessionTransportSetup["presence"]>[0],
) => EnvoyPresence

interface NativeMail {
  readonly way: ClaudeSessionWay
  readonly session: NativeSession
  readonly registry: NativeRegistry
}

interface NativeStop {
  readonly runtime: ClaudeRecordRuntime
  readonly named: PromiseWithResolvers<readonly string[] | undefined>
  ends?: Promise<readonly StoppedMessage[]> | undefined
}

interface LeftWay {
  readonly way: ClaudeSessionWay
  readonly roles: Replacement["roles"]
  readonly left: () => void
}

type FollowChange = Pick<TopicChange, "topic" | "kind"> & { readonly askedAt: number }

const followedIn = (view: RecordView): readonly string[] =>
  savedFollows(view).state?.topics ?? unlistedWishes(view).follow

const appendLines = async (
  runtime: ClaudeRecordRuntime,
  lines: readonly NativeLine[],
): Promise<void> => {
  if (lines.length === 0) return
  await runtime.append(
    lines.map((line) =>
      line.kind === "follow-change"
        ? runtime.record(line.kind, line.payload, line.at)
        : runtime.record(line.kind, line.payload, line.at),
    ),
  )
}

const agrees = (followed: readonly string[], { topic, kind }: FollowChange): boolean =>
  followed.includes(topic) === (kind === "follow")

const endedIn = (view: RecordView): ((change: FollowChange) => boolean) => {
  const isTakenOff = takenOffIn(view)
  return ({ topic, kind, askedAt }) => kind === "follow" && isTakenOff(topic, askedAt)
}

export interface NativeChannel {
  settled(session: string): Promise<void>
  isOpen(session: string): boolean
  open(runtime: ClaudeRecordRuntime): void
  stands(): boolean
  wasNative(session: string): boolean
  wasUnnamed(person: Pick<PersonIdentity, "id" | "attempt">): boolean
  untilEnded(identity: HandledIdentity): Promise<void> | undefined
  registry(): SessionRegistry | undefined
  noPathYet(): LoggableError
  relay(): NativeRelayLink | undefined
  relayIsUp(connection: ChannelConnection, isUp: boolean): void
  relayReopened(connection: ChannelConnection): void
  changed(topics: readonly string[], kind: "follow" | "unfollow"): void
  waiting(): { savedIn(topics: readonly string[]): void }
  register(topics: () => readonly string[]): Promise<void>
  answeredByListener(topics: readonly string[]): void
  saveFollows(runtime: ClaudeRecordRuntime): Promise<void>
  deliveryModesChanged(): void
  namesLeft(session: string): Promise<void>
  leave(cleared: { readonly role: string | undefined } | undefined, left: () => void): void
  markStop(relayed: () => StopQueueMark): StopQueueMark
  stopped(
    outcome: { readonly outcome: string },
    newestOf: (withdrawn: readonly DispatchDelivery[]) => Promise<readonly string[]>,
  ): Promise<readonly string[]>
  close(): Promise<void>
}

export function createNativeChannel(host: NativeChannelHost): NativeChannel {
  const { native, log } = host
  const { clock } = native
  const toldIn = createToldSilences()
  const nativeSessions = new Set<string>()
  const unnamedStops = new Set<string>()
  const closing = new Map<string, Promise<void>>()
  const unsent = new Map<string, FollowChange>()
  const unsaved = new Map<string, FollowChange>()
  const savedHere = new WeakSet<FollowChange>()
  const naming = new Map<string, PromiseWithResolvers<void>>()
  const namingOf = (session: string): PromiseWithResolvers<void> => {
    const known = naming.get(session) ?? Promise.withResolvers<void>()
    naming.set(session, known)
    return known
  }
  let way: ClaudeSessionWay | undefined
  let mail: NativeMail | undefined
  let relay: NativeRelayLink | undefined
  let replaced: LeftWay | undefined
  let stop: NativeStop | undefined

  const failed =
    (what: string) =>
    (error: unknown): void =>
      log(`${what} — ${messageFor(error)}`)

  const standing = (): NativeMail | undefined =>
    mail !== undefined && mail.way === way && way.sessionId === host.session() ? mail : undefined

  const waitingFor = (
    topics: readonly string[],
    kind: FollowChange["kind"],
  ): readonly FollowChange[] =>
    topics.flatMap((topic) => {
      const change = unsaved.get(topic)
      return change?.kind === kind ? [change] : []
    })
  const settle = (waiting: Map<string, FollowChange>, changes: readonly FollowChange[]): void => {
    for (const change of changes) {
      if (waiting.get(change.topic) === change) waiting.delete(change.topic)
    }
  }

  const isWaiting = (topic: string, kind: FollowChange["kind"]): boolean =>
    (unsaved.get(topic) ?? unsent.get(topic))?.kind === kind
  const takeSaved = async (current: NativeMail): Promise<RecordView | undefined> => {
    const view = await current.way.runtime.read()
    if (standing() !== current) return undefined
    const followed = followedIn(view)
    settle(
      unsent,
      [...unsent.values()].filter((change) => savedHere.has(change) && !agrees(followed, change)),
    )
    settle(unsaved, [...unsaved.values()].filter(endedIn(view)))
    await current.registry.sync(view, host.knownTopics())
    host.asks(savedFollows(view).asked)
    return view
  }

  const stopEnds = () => stop?.named.promise

  const closeWay = ({ way: ended, left }: Pick<LeftWay, "way" | "left">): Promise<void> => {
    const { sessionId } = ended
    const run = ended.transport
      .close()
      .catch(failed(`the way of session ${sessionId} to Envoy was not closed`))
      .then(left)
    closing.set(sessionId, run)
    void run.then(() => {
      if (closing.get(sessionId) === run) closing.delete(sessionId)
    })
    return run
  }

  const opened = (current: ClaudeSessionWay, session: NativeSession): void => {
    const { runtime, sessionId, transport } = current
    if (way !== current) return
    const registry = createNativeRegistry({
      sessionID: sessionId,
      clientInstanceID: host.clientInstanceID,
      native: session,
      view: runtime.read,
      directory: host.directory,
      listener: host.listener,
      wasNative: (other) => nativeSessions.has(other),
      clock,
      began(topics) {
        const came = topics.filter((topic) => !isWaiting(topic, "unfollow"))
        if (came.length > 0) host.began(came)
      },
      ended(topics) {
        const left = topics.filter((topic) => !isWaiting(topic, "follow"))
        if (left.length > 0) host.ended(left)
      },
      roleMoved: host.pathMoved,
      awaitsRole: host.awaitsRole,
    })
    const opening: NativeMail = {
      way: current,
      session,
      registry: {
        ...registry,
        async unsubscribe(input) {
          const changes = input.sessionID === sessionId ? waitingFor(input.topics, "unfollow") : []
          await registry.unsubscribe(input)
          settle(unsaved, changes)
        },
      },
    }
    mail = opening
    nativeSessions.add(sessionId)
    void takeSaved(opening).catch(failed("the session's list of topics was not read"))
    native.useStream(nativeStreamConnection(sessionId, transport))
    host.tellUntold()
    host.pathMoved()
  }

  const replacedBefore = async (session: string): Promise<readonly string[]> => {
    const replaced: string[] = []
    for (const left of await host.left(session)) {
      const isReplaced = await native.startsNew?.(left, replaced.at(-1) ?? session)
      if (isReplaced === false) break
      replaced.push(left)
    }
    return replaced
  }

  const startRelay = async (current: ClaudeSessionWay, given: RelayStart) => {
    const { runtime, sessionId } = current
    const link: NativeRelayLink = {
      ...(await native.dialRelay(sessionId, given)),
      sessionId,
      given,
    }
    const close = async (): Promise<void> => {
      if (relay === link) relay = undefined
      await host.closeRelay(link)
    }
    try {
      given.signal.throwIfAborted()
      if (way !== current) throw new Error("the session changed before its relay opened")
      if (mail?.way === current) {
        await takeSaved(mail)
        mail = undefined
      }
      nativeSessions.delete(sessionId)
      relay = link
      await host.openRelay(runtime, link)
    } catch (error) {
      await close()
      throw error
    }
    host.pathMoved()
    return { close }
  }

  return {
    settled: async (session) => await closing.get(session),
    isOpen: (session) => way?.sessionId === session,
    open(runtime) {
      const { sessionId } = runtime.binding
      const before = replaced
      replaced = undefined
      const current: ClaudeSessionWay = openClaudeSessionWay({
        openSessionMail: native.openSessionMail,
        broker: native.broker,
        runtime,
        process: host.clientInstanceID,
        capabilities: {
          durableRecords: true,
          confirmsDurableWrites: runtime.records.capability === "confirmed",
          removalRequestsAndReports: native.removalRequestsAndReports,
          listenerSocket: false,
          takesBackQueued: true,
        },
        servers: native.servers,
        deliveryModes: native.deliveryModes(),
        harness: host.harness(runtime, stopEnds),
        removals: host.removals(),
        told: toldIn(sessionId),
        clock,
        clockOffset: host.clockOffset,
        log: (_level, text) => log(text),
        recordOf: host.recordOf,
        ...(before === undefined
          ? { replacedBefore: () => replacedBefore(sessionId) }
          : { replaces: { session: before.way.transport, roles: before.roles } }),
        signIn: (tokens, servers) => native.signIn(sessionId, tokens, servers),
        presence: (takes) => host.presence(sessionId, takes),
        opened: (session) => opened(current, session),
        roleAnswered(role, isHeld) {
          if (mail?.way === current) mail.registry.roleAnswered(role, isHeld)
        },
        awaitsRole: host.awaitsRole,
        startRelay: (given) => startRelay(current, given),
      })
      way = current
      void current.transport.named.then(namingOf(sessionId).resolve)
      current.started.catch(failed(`session ${sessionId} has no path to Envoy`))
      if (before !== undefined) void current.transport.takenOver.then(before.left)
    },
    stands: () => standing() !== undefined,
    wasNative: (session) => nativeSessions.has(session),
    wasUnnamed: ({ id, attempt }) => unnamedStops.has(handledAttemptKey(id, attempt)),
    untilEnded: (identity) => way?.transport.untilEnded(identity),
    registry: () => standing()?.registry,
    noPathYet: () => noPathYet(way?.transport.status()),
    relay: () => relay,
    relayIsUp(connection, isUp) {
      if (relay?.connection === connection) relay.given.connection(isUp)
    },
    relayReopened(connection) {
      if (relay === undefined) return
      relay.connection = connection
      relay.given.connection(true)
    },
    changed(topics, kind) {
      if (relay !== undefined) return
      const changes = standing() === undefined ? unsent : unsaved
      for (const topic of topics) {
        if (!topic.startsWith(ROLE_TOPIC_PREFIX))
          changes.set(topic, { topic, kind, askedAt: clock.now() })
      }
    },
    waiting() {
      const changes = [...unsent.values()]
      return {
        savedIn(topics) {
          for (const change of changes) if (agrees(topics, change)) savedHere.add(change)
        },
      }
    },
    async register(topics) {
      const current = standing()
      if (current === undefined) return
      if (unsent.size > 0) {
        if ((await takeSaved(current)) === undefined) return
        const changes = [...unsent.values()]
        const wishes = changes.map((change) => ({ ...change, wasSaved: savedHere.has(change) }))
        if (wishes.length > 0) await current.session.change(wishes, "unless-asked")
        settle(unsent, changes)
      }
      const marked = [...unsaved.values()]
      const view = await takeSaved(current)
      if (view === undefined) return
      const followed = topics()
      const { isCut } = await current.registry.follow(followed, view)
      await current.session.saveAsked(host.asked())
      settle(
        unsaved,
        marked.filter(({ topic, kind }) => kind === "follow" && followed.includes(topic)),
      )
      if (isCut) await takeSaved(current)
    },
    answeredByListener(topics) {
      if (relay === undefined || way === undefined) return
      const { runtime } = way
      unsent.clear()
      unsaved.clear()
      void (async () => {
        const answered = answeredByListener(await runtime.read(), topics)
        if (answered === undefined) return
        await runtime.append([runtime.record("native-session", answered)])
      })().catch(failed("the listener's answer to a follow was not saved"))
    },
    async saveFollows(runtime) {
      if (unsaved.size === 0) return
      const asks = { names: host.asked(), askedAt: host.removals().lastAskAt }
      try {
        await runtime.savesSettled()
        const view = await runtime.read()
        const followed = followedIn(view)
        const hasEnded = endedIn(view)
        const wishes = [...unsaved.values()].filter(
          (change) => !agrees(followed, change) && !hasEnded(change),
        )
        if (wishes.length > 0) {
          await appendLines(runtime, linesOfWishes(view, wishes, randomUUID, asks).lines)
        }
        await appendLines(runtime, linesOfNames(await runtime.read(), asks, []))
      } catch (error) {
        failed("the last change of the followed topics was not saved before the stop")(error)
      }
    },
    deliveryModesChanged() {
      void way?.transport
        .setDeliveryModes(native.deliveryModes())
        .catch(failed("the session's delivery modes were not told to Envoy"))
    },
    namesLeft: (session) => namingOf(session).promise,
    leave(cleared, left) {
      const leaving = way
      void leaving?.transport.leave().catch(failed("the session's mail was not put off"))
      way = undefined
      mail = undefined
      unsent.clear()
      unsaved.clear()
      if (cleared === undefined) {
        if (replaced !== undefined) void closeWay(replaced)
        replaced = undefined
        if (leaving === undefined) left()
        else void closeWay({ way: leaving, left })
        return
      }
      if (leaving === undefined) {
        left()
        return
      }
      const { role } = cleared
      const roles = role === undefined ? [] : [parseRoleClaimKey(listenerRoleKey(role))]
      replaced = { way: leaving, roles, left }
    },
    markStop(relayed) {
      const ending = way
      if (ending === undefined) return relayed()
      const current = standing()
      const own = current === undefined ? relayed() : undefined
      const marked: NativeStop = { runtime: ending.runtime, named: Promise.withResolvers() }
      stop = marked
      return {
        async ids() {
          const ends = current?.session.stop() ?? ending.transport.stopUnfinished()
          ends?.catch(() => undefined)
          marked.ends = ends
          return (await own?.ids?.()) ?? []
        },
        noteRefused: () => own?.noteRefused?.(),
        finish(withdrawn, withdrawnInputs) {
          marked.named.resolve(withdrawn)
          return own?.finish(withdrawn, withdrawnInputs) ?? []
        },
      }
    },
    async stopped(outcome, newestOf) {
      const marked = stop
      if (marked?.ends === undefined) return []
      const { ends, runtime } = marked
      marked.ends = undefined
      const late = Promise.withResolvers<readonly string[]>()
      const cancel = clock.setTimer(WITHDRAWAL_SAVE_MS, () => late.resolve([]))
      const newest = ends.then((known) => newestOf(withdrawnNatively(known).attempts))
      const inTime = await Promise.race([newest, late.promise]).catch(() => [])
      cancel()
      const named = outcome.outcome === "stopped" ? inTime : []
      void ends
        .then(async (all) => {
          const unsure = all.filter(({ end }) => end === "not-known")
          for (const { delivery } of unsure) {
            unnamedStops.add(handledAttemptKey(delivery.id, delivery.attempt))
          }
          if (unsure.length > 0) host.tellUntold()
          await tellUnmarkedWithdrawn(
            {
              tell: (delivery, error) => host.tell(runtime, delivery, error),
              failed: (messageId, error) =>
                failed(`the person was not told what a Stop did to message ${messageId}`)(error),
            },
            withdrawnNatively(all).attempts,
            named,
          )
        })
        .catch(failed("the Stop did not end"))
      return named
    },
    async close() {
      const ways = [
        ...(replaced === undefined ? [] : [replaced]),
        ...(way === undefined ? [] : [{ way, left: () => undefined }]),
      ]
      way = undefined
      mail = undefined
      replaced = undefined
      await Promise.all([...ways.map(closeWay), ...closing.values()])
    },
  }
}

export function noPathRegistry(
  { getRole }: Pick<NativeChannelHost["listener"], "getRole">,
  why: () => LoggableError,
): SessionRegistry {
  const refuse = (): Promise<never> => Promise.reject(why())
  return {
    getRole,
    getInterest: refuse,
    setRole: refuse,
    unregisterSession: refuse,
    unsubscribe: refuse,
  }
}
