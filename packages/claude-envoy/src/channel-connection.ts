import type { RequestCredential } from "@legion/envoy-client/bearer"
import { LoggableError } from "@legion/envoy-client/errors"
import { inboundUnavailable } from "@legion/envoy-client/inbound-outage"
import { connectListenerRelay, type RelayOutage } from "@legion/envoy-client/listener-relay"
import {
  connectNats,
  NATS_DIAL_PLAN,
  NATS_DIAL_TOKEN_DROPPED,
  type NatsDialHooks,
  type NatsDialPlan,
  natsConnectionOptions,
  natsDialFailure,
  natsServersForLog,
} from "@legion/envoy-client/nats-connection"
import {
  followNatsCredential,
  keepNatsCredential,
  type NatsCredential,
} from "@legion/envoy-client/nats-credential"
import { logNatsOutages } from "@legion/envoy-client/nats-outage"
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core"
import { connect } from "@nats-io/transport-node"
import type { ChannelConnection } from "./channel-topics"
import type { SessionIdentity } from "./session-identity"

export const START_STOPPING =
  "the channel server stopped before its NATS subscriptions reached the server"

export interface SessionAdmission {
  readonly admit: (session: string) => void
  readonly admitted: (session: string) => Promise<void>
}

export function sessionAdmission(first: string): SessionAdmission {
  let current = first
  let pending: { readonly session: string; readonly wait: PromiseWithResolvers<void> } | undefined
  return {
    admit: (session) => {
      current = session
      if (pending?.session !== session) return
      pending.wait.resolve()
      pending = undefined
    },
    admitted: (session) => {
      if (session === current) return Promise.resolve()
      if (pending?.session !== session) {
        pending = { session, wait: Promise.withResolvers<void>() }
      }
      return pending.wait.promise
    },
  }
}

export type AdmittingMove = (
  follow: (() => Promise<void>) | undefined,
) => (() => Promise<void>) | undefined

export function admittingMoves(
  admission: SessionAdmission | undefined,
  identity: SessionIdentity,
): AdmittingMove {
  return (follow) =>
    follow === undefined || admission === undefined
      ? undefined
      : async (): Promise<void> => {
          const forSession = identity.id
          await follow()
          admission.admit(forSession)
        }
}

export interface ChannelNats {
  readonly connection: NatsConnection
  readonly stop: () => void
  readonly followSession?: () => Promise<void>
}

const CREDENTIAL_NAMES: Record<NatsCredential["kind"], string> = {
  broker: "the session's broker token",
  seed: "an nkey seed",
  none: "no credential",
}

export const CHANNEL_DIAL_PLAN: NatsDialPlan = {
  ...NATS_DIAL_PLAN,
  budgetMs: Number.POSITIVE_INFINITY,
}

export interface ChannelNatsSettings {
  readonly natsUrls: readonly string[]
  readonly natsServersSetting: string
  readonly natsCredential: NatsCredential
}

export interface ChannelRelaySettings {
  readonly relaySetting: string
  readonly relayCredential: RequestCredential
}

export type ChannelInboundSettings = ChannelNatsSettings | ChannelRelaySettings

export async function dialChannelNats(
  inbound: ChannelNatsSettings,
  session: () => string,
  name: string,
  warn: (text: string, dialError?: unknown) => void,
  dial: (options: ConnectionOptions) => Promise<NatsConnection> = connect,
  signal?: AbortSignal,
  plan: NatsDialPlan = CHANNEL_DIAL_PLAN,
  waits: Pick<NatsDialHooks, "clock" | "delay" | "random"> = {},
): Promise<ChannelNats> {
  const stopped = Promise.withResolvers<"stopping">()
  const onAbort = (): void => stopped.resolve("stopping")
  if (signal?.aborted === true) onAbort()
  signal?.addEventListener("abort", onAbort)
  const unlessStopped = async <T>(waited: Promise<T>): Promise<T> => {
    const outcome = await Promise.race([
      waited.then(
        (value) => ({ value }),
        (error: unknown) => ({ error }),
      ),
      stopped.promise,
    ])
    if (outcome === "stopping") throw new Error(START_STOPPING)
    if ("error" in outcome) throw outcome.error
    return outcome.value
  }
  try {
    const { natsCredential } = inbound
    const failed = (error: unknown): string =>
      natsDialFailure(
        natsServersForLog(inbound.natsServersSetting, inbound.natsUrls.length),
        error,
        CREDENTIAL_NAMES[natsCredential.kind],
      )
    const broker = natsCredential.kind === "broker" ? natsCredential.broker : undefined
    await unlessStopped(
      broker?.ready({ life: signal ?? new AbortController().signal }) ?? Promise.resolve(),
    )
    const dialing = connectNats(
      dial,
      natsConnectionOptions({ servers: inbound.natsUrls, name, credential: natsCredential }),
      plan,
      {
        ...waits,
        stopped: () => signal?.aborted === true,
        credential: natsCredential,
        onTokenDropped: (error, attempt) =>
          warn(`${NATS_DIAL_TOKEN_DROPPED} (dial ${attempt})`, error),
        onRetry: (error, delayMs) =>
          warn(`${failed(error)}; dialing again in ${delayMs} ms`, error),
      },
    )
    let connection: NatsConnection
    try {
      connection = await unlessStopped(dialing)
    } catch (error) {
      if (signal?.aborted === true) {
        dialing.then((late) => late.close()).catch(() => undefined)
        throw new Error(START_STOPPING)
      }
      throw new LoggableError(failed(error))
    }
    const stopOutages = logNatsOutages(connection, {
      session,
      log: warn,
      ...(waits.clock === undefined ? {} : { clock: waits.clock }),
    })
    if (broker === undefined) return { connection, stop: stopOutages }
    const stopKeeper = keepNatsCredential(connection, broker, warn, warn)
    return {
      connection,
      stop: () => {
        stopOutages()
        stopKeeper()
      },
      followSession: () => followNatsCredential(connection, broker),
    }
  } finally {
    signal?.removeEventListener("abort", onAbort)
  }
}

export interface ChannelInbound {
  readonly connection: ChannelConnection
  readonly stop: () => void
  readonly followSession?: () => Promise<void>
  readonly reportOutagesTo?: (outage: RelayOutage) => void
  readonly liveView: boolean
}

export async function dialChannelInbound(
  inbound: ChannelInboundSettings,
  listenerUrl: string,
  session: () => string,
  name: string,
  warn: (text: string, dialError?: unknown) => void,
  dial: (options: ConnectionOptions) => Promise<NatsConnection> = connect,
  signal?: AbortSignal,
  stopping?: () => boolean,
): Promise<ChannelInbound> {
  if ("natsUrls" in inbound) {
    return {
      ...(await dialChannelNats(inbound, session, name, warn, dial, signal)),
      liveView: true,
    }
  }
  const relay = await connectListenerRelay(
    {
      url: listenerUrl,
      session,
      credential: inbound.relayCredential,
      outage: inboundUnavailable(({ why }) =>
        warn(
          `this session's relay socket has no token: ${why}; the session starts once a trade succeeds`,
        ),
      ),
      log: (line) => warn(line),
      ...(stopping === undefined ? {} : { stopping }),
    },
    signal,
  )
  return {
    connection: relay,
    stop: () => {},
    followSession: () => relay.follow(),
    reportOutagesTo: (outage) => relay.reportOutagesTo(outage),
    liveView: false,
  }
}

const START_DRAIN_BOUND_MS = 2_000

export async function closeUnstartedConnection(connection: ChannelConnection): Promise<void> {
  await Promise.race([connection.drain().catch(() => undefined), Bun.sleep(START_DRAIN_BOUND_MS)])
  await connection.close().catch(() => undefined)
}

export interface ReopenedConnection {
  readonly connection: ChannelConnection
  readonly followSession?: () => Promise<void>
  readonly reportOutagesTo?: (outage: RelayOutage) => void
}

export type ReopenConnection = (failed: (dialError: unknown) => void) => Promise<ReopenedConnection>

export interface ChannelReopenerOptions {
  readonly inbound: ChannelInboundSettings
  readonly listenerUrl: string
  readonly session: () => string
  readonly name: string
  readonly signal: AbortSignal
  readonly stopping: () => boolean
  readonly warn: (text: string) => void
  readonly swapKeeper: (stop: () => void) => void
  readonly admitting: AdmittingMove
  readonly useConnection: (connection: ChannelConnection) => void
}

export function channelReopener(options: ChannelReopenerOptions): ReopenConnection {
  return async (failed) => {
    options.swapKeeper(() => undefined)
    const next = await dialChannelInbound(
      options.inbound,
      options.listenerUrl,
      options.session,
      options.name,
      (text, dialError) => {
        options.warn(text)
        if (dialError !== undefined) failed(dialError)
      },
      connect,
      options.signal,
      options.stopping,
    )
    if (options.signal.aborted) {
      next.stop()
      void next.connection.close().catch(() => undefined)
      throw new Error(START_STOPPING)
    }
    options.swapKeeper(next.stop)
    options.useConnection(next.connection)
    const followSession = options.admitting(next.followSession)
    return {
      connection: next.connection,
      ...(followSession === undefined ? {} : { followSession }),
      ...(next.reportOutagesTo === undefined ? {} : { reportOutagesTo: next.reportOutagesTo }),
    }
  }
}
