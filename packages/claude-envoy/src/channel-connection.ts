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
import type { PreparedDelivery } from "@legion/envoy-client/transport"
import { type ConnectionOptions, connect, type NatsConnection } from "nats"
import type { ChannelConnection } from "./channel-topics"
import type { SessionIdentity } from "./session-identity"

export const START_STOPPING =
  "the channel server stopped before its NATS subscriptions reached the server"

export interface SessionAdmission {
  readonly admit: (session: string) => void
  /** Settles once the connection is admitted as `session`: at once where it is now, else when a
   *  later `admit` names it. Only the latest id asked about is waited for: a wait for an id asked
   *  about before it is dropped unsettled, since the live view takes only its latest id's subject.
   *  The wait is kept through an `admit` of another id, which an earlier `/clear`'s move can land
   *  as after the live view has heard of a later one. */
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

/**
 * Wraps each connection's credential move so that it records, once it lands, the id it admits the
 * connection as: the id the session had as the move began, which a later `/clear` or `/new` does
 * not change. Each server wraps its first connection's move and each one a reopen dials in its
 * place (`channelReopener`). A connection that presents no broker token has no move to wrap, and
 * `admission` is then undefined.
 */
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
  readonly deliveryRegistration?: PreparedDelivery
  /** The move a `/clear` runs before the new id's relay subject opens (`followNatsCredential`),
   *  where the connection presents the session's broker token. */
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

/**
 * Opens the session's NATS connection with the credential `inbound` resolved. A broker token is
 * signed into the CONNECT itself, so a live one is taken before the dial; and the connection is
 * then kept on a token the auth service admits (`keepNatsCredential`, warnings through `warn`,
 * with no dial error, which tells them from a redial's), until `stop` or the connection closing.
 * A dial that fails is dialed again as `plan` says, which by default is for the server's life, and
 * a hub's refusal of the session's broker token on the broker-token backoff (`connectNats`);
 * each redial is warned of, naming the servers by their setting and the credential it presented
 * beside why it failed, as a log may print both
 * (`natsDialFailure`: no part of a server's text, and the reason nats.js's code or the server's
 * fixed refusal, never text derived from what the servers were set to or what the client sent),
 * and `warn` is handed the failed dial's error with its line; a dial whose refusal dropped the
 * session's broker token is warned of at the drop (`NATS_DIAL_TOKEN_DROPPED`). A dial that fails
 * for good (an authorization refusal of a seed or of no credential, or the end of a finite `plan`)
 * throws the same line, as a `LoggableError`; the error keeps no cause: nats.js's own error still
 * carries them. A token that cannot be taken fails with the credential's own line
 * (`BrokerNatsCredential.ready`). `dial` is nats.js's `connect`, or a test's, and `waits` how the
 * dials wait between them, a test's where it sets one.
 *
 * `signal` aborting (the process is stopping) ends the wait for the token and for the dial at once,
 * with `START_STOPPING`, and starts no further dial; the token trade itself goes on, since it is
 * shared with every caller of this session's token, and a connection the dial still makes is
 * closed.
 */
export async function dialChannelNats(
  inbound: ChannelNatsSettings,
  name: string,
  warn: (text: string, dialError?: unknown) => void,
  dial: (options: ConnectionOptions) => Promise<NatsConnection> = connect,
  signal?: AbortSignal,
  plan: NatsDialPlan = CHANNEL_DIAL_PLAN,
  waits: Pick<NatsDialHooks, "delay" | "random"> = {},
  prepare?: () => Promise<PreparedDelivery>,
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
    // Waits on the token client's retry loop for the server's life: a pod session not registered
    // yet (#4153), a broker that does not answer, a 5xx. Claude Code does not restart a channel
    // server that ended, so a start that failed on any of them would leave the session with no
    // delivery at all; the loop says what it waits on at each wait, and a refusal no trade cures
    // still ends the start. `unlessStopped` ends the wait at a stop.
    await unlessStopped(
      broker?.ready({ life: signal ?? new AbortController().signal }) ?? Promise.resolve(),
    )
    const registration = prepare === undefined ? undefined : await unlessStopped(prepare())
    if (registration !== undefined && broker === undefined) {
      throw new LoggableError("registered delivery requires the session's broker credential")
    }
    // A dial that fails is dialed again for the server's life, as the token wait above is:
    // Claude Code starts no channel server again once one ended, and a hub closes a dial whose
    // CONNECT came after its 2 s authentication timeout, then answers the next one. Each dial has
    // its own bound (`connectNats`); a stop ends the redials. A hub's refusal of the session's
    // broker token waits on the broker-token backoff, 2-4 s doubling to 10-20 s, and a token it
    // refuses twice is dropped and another trade started at once.
    const dialing = connectNats(
      dial,
      natsConnectionOptions({
        servers: inbound.natsUrls,
        name,
        credential: natsCredential,
        ...(registration === undefined ? {} : { deliveryRegistration: registration.registration_id }),
      }),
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
        // A dial that completes after the stop opened a connection nobody will use.
        dialing.then((late) => late.close()).catch(() => undefined)
        throw new Error(START_STOPPING)
      }
      throw new LoggableError(failed(error))
    }
    if (broker === undefined) return { connection, stop: () => {} }
    return {
      connection,
      stop: keepNatsCredential(
        connection,
        broker,
        warn,
        registration === undefined ? undefined : () => connection.close(),
      ),
      ...(registration === undefined
        ? { followSession: () => followNatsCredential(connection, broker) }
        : { deliveryRegistration: registration, followSession: () => connection.close() }),
    }
  } finally {
    signal?.removeEventListener("abort", onAbort)
  }
}

export interface ChannelInbound {
  readonly connection: ChannelConnection
  readonly stop: () => void
  readonly deliveryRegistration?: PreparedDelivery
  /** Before the new session subscribes, move the connection to its session identifier. */
  readonly followSession?: () => Promise<void>
  /** Has a refused trade of the connection's own told `outage`, the session's, rather than the
   *  report it was opened with: the relay socket's (`ListenerRelay.reportOutagesTo`); absent for
   *  NATS, which trades no token of its own outside the keeper. */
  readonly reportOutagesTo?: (outage: RelayOutage) => void
  /** Whether the session's live view takes its control subject on the connection: never over the
   *  relay socket, which carries no agent stream (`ControlSubscriptionOptions.liveView`). */
  readonly liveView: boolean
}

/**
 * Opens NATS or the edge relay for the current session. The relay presents the configured
 * Dispatch agent bearer and reconnects after a close. Aborting `signal` ends the wait.
 * `stopping` is the session's stop reading (R24 of dispatch://INFRA-3589): once it answers true,
 * the relay socket opens no socket again and closes for good instead (`ListenerRelayOptions`).
 * Unset, the session never reads as stopping.
 */
export async function dialChannelInbound(
  inbound: ChannelInboundSettings,
  listenerUrl: string,
  session: () => string,
  name: string,
  warn: (text: string, dialError?: unknown) => void,
  dial: (options: ConnectionOptions) => Promise<NatsConnection> = connect,
  signal?: AbortSignal,
  stopping?: () => boolean,
  prepare?: () => Promise<PreparedDelivery>,
): Promise<ChannelInbound> {
  if ("natsUrls" in inbound) {
    const nats = await dialChannelNats(inbound, name, warn, dial, signal, CHANNEL_DIAL_PLAN, {}, prepare)
    return {
      ...nats,
      ...(nats.deliveryRegistration === undefined
        ? {}
        : {
            followSession: async () => {
              if (nats.deliveryRegistration?.session !== session()) await nats.connection.close()
            },
          }),
      liveView: true,
    }
  }
  const registration = await prepare?.()
  const relay = await connectListenerRelay(
    {
      url: listenerUrl,
      session,
      credential: inbound.relayCredential,
      ...(registration === undefined ? {} : { registration }),
      // Until the session opens, the only place to report an upgrade credential error is stderr.
      outage: inboundUnavailable(({ why }) =>
        warn(`this session's relay socket could not read its credential: ${why}`),
      ),
      log: (line) => warn(line),
      // A socket that closes once the stop has begun is not opened again: the stop closes the
      // session's relay and drains its connection itself, and deregisters the session after that.
      ...(stopping === undefined ? {} : { stopping }),
    },
    signal,
  )
  return {
    connection: relay,
    stop: () => {},
    ...(registration === undefined
      ? { followSession: () => relay.follow() }
      : {
          deliveryRegistration: registration,
          followSession: async () => {
            if (registration.session !== session()) await relay.close()
          },
        }),
    reportOutagesTo: (outage) => relay.reportOutagesTo(outage),
    liveView: false,
  }
}

const START_DRAIN_BOUND_MS = 2_000

/**
 * Ends the connection of a session that never started: its start failed, or a stop ended it.
 * Both servers' teardowns call it (`runEnvoyChannelServer`, `./codex/codex-server`). The drain is
 * bounded: a connection still redialing, or one whose path stopped carrying the hub's answers, as
 * one whose start a stop ended can be, may never finish a drain, and the close after it is what
 * ends the connection for good.
 */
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
  /** The session id the server holds now, which a relay socket is opened for. */
  readonly session: () => string
  readonly name: string
  /** Aborts when the server stops: it ends a dial's waits and its redials, and closes a connection
   *  a dial opened after it. */
  readonly signal: AbortSignal
  /** The session's stop reading (`dialChannelInbound`): a relay socket opens no socket again
   *  once it answers true. */
  readonly stopping: () => boolean
  /** Writes one warning of a dial on the server's stderr, through the server's tell gate
   *  (`./stop-gates`): a relay socket's lines come here for its whole life. */
  readonly warn: (text: string) => void
  readonly swapKeeper: (stop: () => void) => void
  readonly admitting: AdmittingMove
  readonly useConnection: (connection: ChannelConnection, registration?: PreparedDelivery) => void
  readonly prepare?: () => Promise<PreparedDelivery>
}

/**
 * A server's `ChannelSessionOptions.reopen`: a new connection once the session's closed for good,
 * opened as the server's first one was (`dialChannelInbound`), warning of each redial on `warn`,
 * until one opens or the server stops. A relay socket opens again on its own after every close, so
 * it closes for good only as the server closes it; a NATS connection is what this replaces in a
 * running session. The closed connection's token keeper stops before the dial, and the new one's is
 * the one the teardown stops; the live view moves to the new connection. Under a broker token the
 * new connection presents the token the session's credential holds as it dials, the one traded
 * last (a lapsed one is traded again for the id the session has now): through a `/clear`, the old
 * id's until the `/clear`'s move has traded the new id's, and the new id's from then on, even
 * where the connection closed before the move reconnected with it. The admission is left as it
 * is either way: a `/clear` whose move had not ended runs it again on the new connection
 * (`register`), and that admits the new id once the connection presents its token, at once where
 * it already does. A connection a dial opens after the server began stopping is closed. Both
 * servers take theirs from here: Claude Code's (`runEnvoyChannelServer`) and Codex's
 * (`./codex/codex-server`).
 */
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
      options.prepare,
    )
    if (options.signal.aborted) {
      next.stop()
      void next.connection.close().catch(() => undefined)
      throw new Error(START_STOPPING)
    }
    options.swapKeeper(next.stop)
    options.useConnection(next.connection, next.deliveryRegistration)
    const followSession = options.admitting(next.followSession)
    return {
      connection: next.connection,
      ...(followSession === undefined ? {} : { followSession }),
      ...(next.reportOutagesTo === undefined ? {} : { reportOutagesTo: next.reportOutagesTo }),
    }
  }
}
