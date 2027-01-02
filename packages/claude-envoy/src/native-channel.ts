import { randomUUID } from "node:crypto"
import { parseRoleClaimKey, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import type { EnvoyPresence } from "@legion/contracts/envoy-native"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import { type LoggableError, messageFor } from "@legion/envoy-client/errors"
import type { PersonIdentity } from "@legion/envoy-client/host/identity"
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
  changeOfNames,
  stepOfWishes,
  unlistedWishes,
} from "@legion/envoy-client/host/session-mail-news"
import { createToldSilences } from "@legion/envoy-client/host/session-outage"
import type { SessionRegistry } from "@legion/envoy-client/host/session-registry"
import type {
  NativeRemovalHost,
  NativeSession,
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
import type { ChannelConnection } from "./channel-topics"
import {
  type ClaudeRecordRuntime,
  untilAborted,
  WITHDRAWAL_SAVE_MS,
} from "./claude-record-delivery"
import { type ClaudeSessionWay, openClaudeSessionWay } from "./claude-session-way"
import type { StopQueueMark } from "./claude-stop"
import { nativeStreamConnection } from "./native-stream"
import type { MailHarness, MailHarnessHost } from "./session-mail-harness"

export interface NativeSessionOptions extends NativeBuild {
  readonly servers: NatsServers
  readonly signIn: (
    session: string,
    tokens: NatsTokenFunctions | undefined,
    servers: NatsServers,
  ) => ReturnType<SessionTransportSetup["signIn"]>
  readonly useStream: (connection: ChannelConnection) => void
  readonly harness: MailHarness
  readonly recordOf?: (session: string) => Promise<OpenRecord | undefined>
  readonly startsNew?: (previous: string, next: string) => Promise<boolean>
  readonly deliveryModes: () => DeliveryModes
  readonly clock: NativeClock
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
    stillHandling: MailHarnessHost["stillHandling"],
  ) => SessionMailHarness
  readonly removals: () => NativeRemovalHost
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>
  readonly left: (session: string) => Promise<readonly string[]>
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

type FollowChange = Pick<TopicChange, "topic" | "kind">

const followedIn = (view: RecordView): readonly string[] =>
  savedFollows(view).state?.topics ?? unlistedWishes(view).follow

const agrees = (followed: readonly string[], { topic, kind }: FollowChange): boolean =>
  followed.includes(topic) === (kind === "follow")

function newestOf(
  { attempts, completions }: RecordView,
  withdrawn: readonly DispatchDelivery[],
): readonly string[] {
  return withdrawn.flatMap(({ id, attempt }) => {
    const ends = completions.filter(({ identity }) => identity.person?.id === id)
    const isTakenBack = (later: number): boolean =>
      ends.some(
        ({ identity, outcome }) =>
          identity.person?.attempt === later && outcome.kind === "withdrawn",
      )
    const isNewest =
      ends.every(
        ({ identity, outcome }) =>
          outcome.kind === "withdrawn" || (identity.person?.attempt ?? 0) < attempt,
      ) &&
      Array.from(attempts.values()).every(({ payload: { identity } }) => {
        const { person } = identity
        return person?.id !== id || person.attempt <= attempt || isTakenBack(person.attempt)
      })
    return isNewest ? [id] : []
  })
}

export interface NativeChannel {
  settled(session: string): Promise<void>
  isOpen(session: string): boolean
  open(runtime: ClaudeRecordRuntime, cardsMoved?: Promise<void>): void
  stands(): boolean
  wasUnnamed(person: Pick<PersonIdentity, "id" | "attempt">): boolean
  registry(): SessionRegistry | undefined
  noPathYet(): LoggableError
  changed(topics: readonly string[], kind: "follow" | "unfollow"): void
  waiting(): { savedIn(topics: readonly string[]): void }
  register(topics: () => readonly string[]): Promise<void>
  saveFollows(runtime: ClaudeRecordRuntime): Promise<void>
  deliveryModesChanged(): void
  namesLeft(session: string): Promise<void>
  leave(cleared: { readonly role: string | undefined } | undefined, left: () => void): void
  markStop(): StopQueueMark
  stopped(outcome: { readonly outcome: string }): Promise<readonly string[]>
  answersEnded(processEnds: AbortSignal): Promise<void>
  close(): Promise<void>
}

export function createNativeChannel(host: NativeChannelHost): NativeChannel {
  const { native, log } = host
  const { clock } = native
  const toldIn = createToldSilences()
  const unnamedStops = new Set<string>()
  const closing = new Map<string, Promise<void>>()
  const leftWays = new Set<ClaudeSessionWay>()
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
    await current.registry.sync(view, host.knownTopics())
    host.asks(savedFollows(view).asked)
    return view
  }

  const stopEnds = () => stop?.named.promise
  const stillHandling: MailHarnessHost["stillHandling"] = (identity) => {
    for (const { sessionId, transport } of leftWays) {
      const answer = sessionId === identity.sessionId ? transport.answering(identity) : undefined
      if (answer !== undefined) return answer
    }
    return undefined
  }

  const retireWay = ({ way: ended, left }: Pick<LeftWay, "way" | "left">): Promise<void> => {
    const { sessionId, transport } = ended
    const run = transport
      .retire()
      .catch(failed(`the way of session ${sessionId} to Envoy was not closed`))
    void transport.answersEnded.then(left)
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
      clock,
      began(topics, times) {
        const came = topics.filter((topic) => !isWaiting(topic, "unfollow"))
        if (came.length > 0) host.began(came, times)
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

  return {
    settled: async (session) => await closing.get(session),
    isOpen: (session) => way?.sessionId === session,
    open(runtime, cardsMoved) {
      const { sessionId } = runtime.binding
      const before = replaced
      replaced = undefined
      const current: ClaudeSessionWay = openClaudeSessionWay({
        openSessionMail: native.openSessionMail,
        broker: native.broker,
        runtime,
        cardsMoved,
        process: host.clientInstanceID,
        capabilities: {
          durableRecords: true,
          confirmsDurableWrites: runtime.records.capability === "confirmed",
          removalRequestsAndReports: native.removalRequestsAndReports,
          takesBackQueued: true,
        },
        servers: native.servers,
        deliveryModes: native.deliveryModes(),
        harness: host.harness(runtime, stopEnds, stillHandling),
        keepsAnswers: true,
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
      })
      way = current
      void current.transport.named.then(namingOf(sessionId).resolve)
      current.started.catch(failed(`session ${sessionId} has no path to Envoy`))
      if (before !== undefined)
        void current.transport.takenOver
          .then(() => before.way.transport.answersEnded)
          .then(before.left)
    },
    stands: () => standing() !== undefined,
    wasUnnamed: ({ id, attempt }) => unnamedStops.has(handledAttemptKey(id, attempt)),
    registry: () => standing()?.registry,
    noPathYet: () => noPathYet(way?.transport.status()),
    changed(topics, kind) {
      const changes = standing() === undefined ? unsent : unsaved
      for (const topic of topics) {
        if (!topic.startsWith(ROLE_TOPIC_PREFIX)) changes.set(topic, { topic, kind })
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
        if (changes.length > 0) await current.session.change(changes)
        settle(unsent, changes)
      }
      const marked = [...unsaved.values()]
      const view = await takeSaved(current)
      if (view === undefined) return
      const followed = topics()
      await current.registry.follow(followed, view)
      await current.session.saveAsked(host.asked())
      settle(
        unsaved,
        marked.filter(({ topic, kind }) => kind === "follow" && followed.includes(topic)),
      )
    },
    async saveFollows(runtime) {
      if (unsaved.size === 0) return
      try {
        await runtime.savesSettled()
        const view = await runtime.read()
        const followed = followedIn(view)
        const wishes = [...unsaved.values()].filter((change) => !agrees(followed, change))
        if (wishes.length > 0) {
          const { step } = stepOfWishes(view, wishes, randomUUID)
          await runtime.append([
            step.kind === "follow-change"
              ? runtime.record(step.kind, step.payload)
              : runtime.record(step.kind, step.payload),
          ])
        }
        const names = changeOfNames(await runtime.read(), host.asked(), [])
        if (names !== undefined) await runtime.append([runtime.record("follow-change", names)])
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
      if (leaving !== undefined) {
        const { transport } = leaving
        void transport.leave().catch(failed("the session's mail was not put off"))
        leftWays.add(leaving)
        void transport.answersEnded.then(() => leftWays.delete(leaving))
      }
      way = undefined
      mail = undefined
      unsent.clear()
      unsaved.clear()
      if (cleared === undefined) {
        if (replaced !== undefined) void retireWay(replaced)
        replaced = undefined
        if (leaving === undefined) left()
        else void retireWay({ way: leaving, left })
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
    markStop() {
      const ending = way
      if (ending === undefined) return { finish: () => [] }
      const current = standing()
      const marked: NativeStop = { runtime: ending.runtime, named: Promise.withResolvers() }
      stop = marked
      return {
        async ids() {
          const ends = current?.session.stop() ?? ending.transport.stopUnfinished()
          ends?.catch(() => undefined)
          marked.ends = ends
          return []
        },
        finish(withdrawn) {
          marked.named.resolve(withdrawn)
          return []
        },
      }
    },
    async stopped(outcome) {
      const marked = stop
      if (marked?.ends === undefined) return []
      const { ends, runtime } = marked
      marked.ends = undefined
      const late = Promise.withResolvers<readonly string[]>()
      const cancel = clock.setTimer(WITHDRAWAL_SAVE_MS, () => late.resolve([]))
      const newest = ends.then(async (known) => {
        const { attempts } = withdrawnNatively(known)
        return attempts.length === 0 ? [] : newestOf(await runtime.read(), attempts)
      })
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
    async answersEnded(processEnds) {
      const ways = [...leftWays, ...(way === undefined ? [] : [way])]
      const ended = ways.map(({ sessionId, transport }) => {
        void transport
          .retire()
          .catch(failed(`the way of session ${sessionId} to Envoy was not closed`))
        return transport.answersEnded
      })
      await untilAborted(Promise.all(ended), processEnds).catch(() => undefined)
    },
    async close() {
      const ways = [...leftWays, ...(way === undefined ? [] : [way])]
      if (replaced !== undefined) void replaced.way.transport.answersEnded.then(replaced.left)
      way = undefined
      mail = undefined
      replaced = undefined
      await Promise.all(
        ways.map(({ sessionId, transport }) =>
          transport
            .close()
            .catch(failed(`the way of session ${sessionId} to Envoy was not closed`)),
        ),
      )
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
    unsubscribe: refuse,
  }
}
