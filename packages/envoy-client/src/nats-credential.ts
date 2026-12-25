import {
  type BrokerEnvironment,
  TOKEN_FILE_VAR,
  type TokenFileClient,
  tokenFileClient,
  usesTokenFile,
} from "@legion/cipher-client/environment";
import { SettingsFileError } from "@legion/cipher-client/settings-file";
import {
  NoSignInClientError,
  SIGNIN_COMMAND,
  SignInClientError,
} from "@legion/cipher-client/signins";
import { renewalAt, sleep } from "@legion/cipher-client/token-client";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  isFinalRefusal,
  RegistrationPendingError,
  SignInEndedError,
  TokenClientClosedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import { scrub } from "@legion/contracts/held-secrets";
import type { Auth, ErrorCode, Events, NatsConnection, Status } from "nats";
import {
  type BrokerSessionName,
  brokerTokenFor,
  dropTradedToken,
  heldTokenFor,
  sessionName,
  type TradedToken,
} from "./broker-credential";
import type { NatsSeed } from "./envoy-settings";
import { LoggableError, messageFor, natsFailureReason } from "./errors";

export const NATS_AUTH_VAR = "NATS_AUTH";

export type NatsCredential =
  | { readonly kind: "seed"; readonly seed: NatsSeed }
  | { readonly kind: "broker"; readonly broker: SessionNatsCredential }
  | { readonly kind: "none" };

export interface BrokerNatsCredential {
  readonly file?: never;
  ready(options?: ReadyOptions): Promise<void>;
  authenticator(nonce?: string): Auth;
  expiresAt(): Date;
  renewsAt?(): Date | undefined;
  renew(signal?: AbortSignal, waitForReady?: boolean): Promise<void>;
  needsReconnect(): boolean;
  tokenGeneration(): number;
  tokenSession(): string | undefined;
  refused(code: string): BrokerTokenRefusal | undefined;
  admitted(dialedAt?: number): void;
  admissions(): NatsAdmissions;
}

export type FileNatsCredential = Pick<
  BrokerNatsCredential,
  "ready" | "authenticator" | "admitted" | "admissions"
> & { readonly file: true };

export type SessionNatsCredential = BrokerNatsCredential | FileNatsCredential;

export interface NatsAdmissions {
  readonly count: number;
  readonly dialedAt: number | undefined;
}

export interface ReadyOptions {
  readonly life?: AbortSignal | undefined;
  readonly waitForReady?: boolean | undefined;
  readonly boundMs?: number | undefined;
}

export function noAuthService(source: string): string {
  return `${source} is broker, but the NATS server sent no nonce to sign: it runs no auth service. Use a NATS server with broker authentication`;
}

export class NoSessionNamedError extends LoggableError {
  constructor(source: string) {
    super(`${source} is broker, but this process names no session for its NATS connection's token`);
    this.name = "NoSessionNamedError";
  }
}

const BROKER_TOKEN_UNAVAILABLE = "NATS_BROKER_TOKEN_UNAVAILABLE";

class NatsBrokerTokenError extends LoggableError {
  readonly code = BROKER_TOKEN_UNAVAILABLE;
}

export const TRADE_DEADLINE_MS = 20_000;

function tradeUnanswered(source: string, deadlineMs: number, error: unknown): string {
  const stood = error instanceof TradeUnansweredError ? `: ${scrub(error.message)}` : "";
  return `${source} is broker, but no token for the session came within ${deadlineMs / 1000} s${stood}`;
}

export function tradeFailureReason(error: unknown): string {
  if (error instanceof BrokerRefusedError) {
    const code = error.shownCode === "" ? "" : ` ${error.shownCode}`;
    const said = error.said === "" ? "" : `: ${scrub(error.said)}`;
    return `the secrets broker refused the identity traded: HTTP ${error.status}${code}${said}`;
  }
  if (error instanceof RegistrationPendingError) return scrub(error.message);
  if (error instanceof TradeRetryingError) return scrub(error.message);
  if (error instanceof TradeUnansweredError) return scrub(error.message);
  if (error instanceof SessionMovedError) return error.message;
  if (error instanceof BrokerTradeFailedError) return scrub(error.message);
  if (error instanceof TokenClientClosedError) return error.message;
  if (error instanceof SignInEndedError)
    return `the issuer no longer honours the sign-in on this machine; run: ${SIGNIN_COMMAND}`;
  if (error instanceof DeviceLoginEndedError) return scrub(error.message);
  if (error instanceof DeviceLoginReplacedError) return scrub(error.message);
  if (error instanceof NoSignInClientError) return scrub(error.message);
  if (error instanceof SignInClientError) return scrub(error.message);
  if (error instanceof SettingsFileError) return scrub(error.message);
  return natsFailureReason(error);
}

function isDeadline(error: unknown): boolean {
  return (
    (error instanceof DOMException && error.name === "TimeoutError") ||
    error instanceof TradeUnansweredError
  );
}

export class SessionMovedError extends LoggableError {
  constructor(from: string, to: string) {
    super(`the host moved from the session ${from} to ${to} while ${from}'s token was traded`);
    this.name = "SessionMovedError";
  }
}

export function brokerNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string = NATS_AUTH_VAR,
  tradeDeadlineMs: number = TRADE_DEADLINE_MS
): BrokerNatsCredential {
  if (usesTokenFile(env)) {
    throw new LoggableError("token-file NATS credentials require sessionNatsCredential");
  }
  const traded = brokerTokenFor(env, session);
  let held: TradedToken | undefined;
  let generation = 0;
  let presented: string | undefined;
  let waitingFor: string | undefined;
  let switched = new AbortController();
  let connecting: Promise<void> | undefined;
  let redialFailure: { readonly session: string; readonly reason: string } | undefined;
  const live = (): boolean => held !== undefined && held.token.expiresAt.getTime() > Date.now();
  const take = (signal: AbortSignal | undefined, waitForReady: boolean): Promise<void> => {
    const name = sessionName(session);
    if (name === "") return Promise.reject(new NoSessionNamedError(source));
    if (waitingFor !== undefined && name !== waitingFor) {
      switched.abort(new SessionMovedError(waitingFor, name));
      switched = new AbortController();
    }
    waitingFor = name;
    const moved = switched.signal;
    const limit = signal === undefined ? moved : AbortSignal.any([signal, moved]);
    return traded(limit, waitForReady).then(
      (taken) => {
        const now = sessionName(session);
        if (taken.session !== now) throw new SessionMovedError(taken.session, now);
        if (held?.token.accessToken !== taken.token.accessToken) generation += 1;
        held = taken;
      },
      (error: unknown) => {
        if (moved.aborted && signal?.aborted !== true) throw moved.reason;
        throw error;
      }
    );
  };
  const renew = (signal?: AbortSignal, waitForReady = false): Promise<void> =>
    take(signal, waitForReady);
  const adopt = (): void => {
    const name = sessionName(session);
    if (name === "") return;
    const inHand = heldTokenFor(env, name);
    if (inHand === undefined) return;
    if (held?.token.accessToken !== inHand.token.accessToken) generation += 1;
    held = inHand;
  };
  const notReady = (error: unknown, deadlineMs: number): LoggableError => {
    if (error instanceof NoSessionNamedError) return error;
    if (isDeadline(error)) return new LoggableError(tradeUnanswered(source, deadlineMs, error));
    if (error instanceof RegistrationPendingError) {
      return new LoggableError(
        `${source} is broker, and the session's token waits on its registration: ${tradeFailureReason(error)}`
      );
    }
    if (error instanceof TradeRetryingError) {
      return new LoggableError(
        `${source} is broker, and the trade for the session's token is still being retried: ${tradeFailureReason(error)}`
      );
    }
    return new LoggableError(
      `${source} is broker, but the trade for the session's token failed: ${tradeFailureReason(error)}`
    );
  };
  const expiresAt = (): Date => held?.token.expiresAt ?? new Date(0);
  const renewsAt = (): Date | undefined =>
    held?.renewsAt === undefined ? undefined : new Date(held.renewsAt);
  const needsReconnect = (): boolean =>
    presented !== undefined && held !== undefined && presented !== held.token.accessToken;
  const drop = (): void => {
    const dropped = held;
    held = undefined;
    if (dropped !== undefined) dropTradedToken(env, dropped);
  };
  const tokenGeneration = (): number => generation;
  const tokenSession = (): string | undefined => held?.session;
  const refusals = brokerTokenRefusals({
    expiresAt,
    needsReconnect,
    drop,
    tokenGeneration,
    tokenSession,
  });
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  const ready = async (options: ReadyOptions = {}): Promise<void> => {
    if (live()) return;
    const { life } = options;
    const boundMs = Math.max(0, Math.min(tradeDeadlineMs, options.boundMs ?? tradeDeadlineMs));
    try {
      await (life === undefined
        ? take(AbortSignal.timeout(boundMs), options.waitForReady === true)
        : take(life, true));
    } catch (error) {
      if (life?.aborted === true) throw life.reason;
      throw notReady(error, boundMs);
    }
  };
  return {
    ready,
    renew,
    authenticator(nonce?: string): Auth {
      if (nonce === undefined || nonce === "") throw new LoggableError(noAuthService(source));
      if (!live()) adopt();
      const snapshot = held;
      if (snapshot === undefined || !live()) {
        const name = sessionName(session);
        if (connecting === undefined) {
          connecting = ready()
            .then(
              () => {
                redialFailure = undefined;
              },
              (error: unknown) => {
                redialFailure = { session: name, reason: natsFailureReason(error) };
              }
            )
            .finally(() => {
              connecting = undefined;
            });
        }
        throw new NatsBrokerTokenError(
          redialFailure?.session === name
            ? redialFailure.reason
            : `${source} is broker, but the NATS connection is waiting for a live token`
        );
      }
      const accessToken = snapshot.token.accessToken;
      let auth: Auth;
      try {
        const proof = snapshot.key.connectionProof({ accessToken, nonce });
        auth = natsConnectAuth(accessToken, proof);
      } catch (error) {
        throw new LoggableError(
          `${source} is broker, but could not sign the NATS server's nonce: ${natsFailureReason(error)}`
        );
      }
      redialFailure = undefined;
      presented = accessToken;
      return auth;
    },
    expiresAt,
    renewsAt,
    needsReconnect,
    tokenGeneration,
    tokenSession,
    refused: refusals.refused,
    admitted: (dialedAt?: number) => {
      admissions = { count: admissions.count + 1, dialedAt };
      refusals.reset();
    },
    admissions: () => admissions,
  };
}

function natsConnectAuth(accessToken: string, proof: string): Auth {
  return { auth_token: accessToken, sig: Buffer.from(proof, "utf8").toString("base64url") };
}

export function sessionNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string = NATS_AUTH_VAR
): SessionNatsCredential {
  return usesTokenFile(env)
    ? tokenFileNatsCredential(env, session, source)
    : brokerNatsCredential(env, session, source);
}

const TOKEN_FILE_UNAVAILABLE = "NATS_TOKEN_FILE_UNAVAILABLE";

const TOKEN_FILE_READY_RETRY_MS = 250;

class NatsTokenFileError extends LoggableError {
  readonly code = TOKEN_FILE_UNAVAILABLE;
}

function tokenFileNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string
): FileNatsCredential {
  let client: TokenFileClient | undefined;
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  const ready = async ({ life, boundMs, waitForReady }: ReadyOptions = {}) => {
    const wait = life !== undefined || waitForReady === true;
    const signal =
      life ??
      (wait || boundMs !== undefined
        ? AbortSignal.timeout(
            Math.max(0, Math.min(TRADE_DEADLINE_MS, boundMs ?? TRADE_DEADLINE_MS))
          )
        : undefined);
    signal?.throwIfAborted();
    const own = sessionName(session);
    if (own === "") throw new NoSessionNamedError(source);
    if (client !== undefined && client.session !== own)
      throw new LoggableError("the NATS token file cannot serve a different session");
    const next =
      client ??
      (await tokenFileClient(env, own).catch((error: unknown) => {
        signal?.throwIfAborted();
        throw new LoggableError(messageFor(error));
      }));
    if (sessionName(session) !== own)
      throw new LoggableError("the NATS session changed while loading its token-file key");
    client = next;
    let lastFileError: LoggableError | undefined;
    const checkDeadline = () => {
      if (signal?.aborted && life === undefined && lastFileError !== undefined) {
        throw lastFileError;
      }
      signal?.throwIfAborted();
    };
    for (;;) {
      checkDeadline();
      if (sessionName(session) !== own)
        throw new LoggableError("the NATS session changed while reading its token file");
      try {
        await next.token(signal);
        break;
      } catch (error) {
        checkDeadline();
        lastFileError = new LoggableError(messageFor(error));
        if (!wait) throw lastFileError;
        await sleep(TOKEN_FILE_READY_RETRY_MS, signal, true);
      }
    }
    if (sessionName(session) !== own)
      throw new LoggableError("the NATS session changed while reading its token file");
  };
  return {
    file: true,
    ready,
    authenticator(nonce?: string): Auth {
      if (nonce === undefined || nonce === "") throw new LoggableError(noAuthService(source));
      if (client === undefined || client.session !== sessionName(session)) {
        throw new NatsTokenFileError(`token file ${TOKEN_FILE_VAR} is not ready for this session`);
      }
      try {
        const token = client.tokenSync();
        const proof = client.key.connectionProof({ accessToken: token.accessToken, nonce });
        return natsConnectAuth(token.accessToken, proof);
      } catch (error) {
        throw new NatsTokenFileError(messageFor(error));
      }
    },
    admitted: (dialedAt) => {
      admissions = { count: admissions.count + 1, dialedAt };
    },
    admissions: () => admissions,
  };
}

const RETRY_FIRST_MS = 2_000;
const RETRY_LAST_MS = 60_000;
const RETRY_LEAST_MS = 1_000;
const WARN_AGAIN_MS = 30 * 60_000;
const REFUSALS_BEFORE_DROP = 2;
const REFUSED_CODE: `${ErrorCode}` = "AUTHORIZATION_VIOLATION";
const ERRORED: `${Events.Error}` = "error";
const RECONNECTED: `${Events.Reconnect}` = "reconnect";

export interface BrokerTokenRefusal {
  readonly droppedBefore: boolean;
  readonly dropped: boolean;
}

export interface RefusalCountedToken {
  expiresAt(): Date;
  needsReconnect(): boolean;
  drop(): void;
  tokenGeneration(): number;
  tokenSession(): string | undefined;
}

export function brokerTokenRefusals(token: RefusalCountedToken): {
  readonly refused: (code: string) => BrokerTokenRefusal | undefined;
  readonly reset: () => void;
} {
  let refusals = 0;
  let counting = token.tokenGeneration();
  const droppedFor = new Set<string>();
  return {
    refused: (code) => {
      const live = token.expiresAt().getTime() > Date.now();
      if (code !== REFUSED_CODE || !live || token.needsReconnect()) return undefined;
      const generation = token.tokenGeneration();
      if (generation !== counting) {
        counting = generation;
        refusals = 0;
      }
      refusals += 1;
      const session = token.tokenSession();
      const droppedBefore = session !== undefined && droppedFor.has(session);
      if (refusals !== REFUSALS_BEFORE_DROP || session === undefined || droppedBefore) {
        return { droppedBefore, dropped: false };
      }
      droppedFor.add(session);
      token.drop();
      return { droppedBefore, dropped: true };
    },
    reset: () => {
      refusals = 0;
      droppedFor.clear();
    },
  };
}

function warnedEvery(
  warn: (text: string) => void,
  options: { readonly newTextAtOnce?: boolean } = {}
): {
  readonly warn: (text: string) => void;
  readonly reset: () => void;
} {
  let warnedAt: number | undefined;
  let warnedText: string | undefined;
  return {
    warn: (text) => {
      const now = Date.now();
      const held = options.newTextAtOnce !== true || text === warnedText;
      if (held && warnedAt !== undefined && now - warnedAt < WARN_AGAIN_MS) return;
      warnedAt = now;
      warnedText = text;
      warn(text);
    },
    reset: () => {
      warnedAt = undefined;
      warnedText = undefined;
    },
  };
}

function renewDelay(expiry: number, landed: number, now: number): number {
  return Math.max(0, renewalAt(expiry, landed) - now);
}

export function keepNatsCredential(
  connection: Pick<NatsConnection, "reconnect" | "isClosed" | "closed" | "status">,
  credential: SessionNatsCredential,
  warn: (text: string) => void
): () => void {
  if (credential.file) return watchFileCredential(connection, credential, warn);
  let stopped = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let retries = 0;
  let renewing = false;
  let renewAgain = false;
  const renewal = warnedEvery((why) =>
    warn(
      `the NATS connection's broker token ${why}; it is tried again, and the connection reconnects once a token is live`
    )
  );
  const ended = warnedEvery(
    (why) =>
      warn(
        `the NATS connection's broker token ${why}; no renewal cures it, so after the token lapses the client waits for a live token before sending another CONNECT`
      ),
    { newTextAtOnce: true }
  );
  const refusal = warnedEvery(warn);
  const handshake = warnedEvery(warn, { newTextAtOnce: true });
  const brokerTokenUnavailable = `${BROKER_TOKEN_UNAVAILABLE}: `;
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const stop = () => {
    stopped = true;
    clearTimeout(timer);
    timer = undefined;
    statuses.stop?.();
  };
  const schedule = (delay: number) => {
    if (stopped || connection.isClosed()) return;
    clearTimeout(timer);
    timer = setTimeout(() => void tick(), delay);
    timer.unref?.();
  };
  const retry = () => {
    retries += 1;
    const step = Math.min(RETRY_FIRST_MS * 2 ** (retries - 1), RETRY_LAST_MS);
    const left = credential.expiresAt().getTime() - Date.now();
    schedule(left > 0 ? Math.min(step, Math.max(RETRY_LEAST_MS, Math.ceil(left / 2))) : step);
  };
  const untilRenewal = (landed: number): number => {
    const due = credential.renewsAt?.();
    if (due !== undefined) return Math.max(0, due.getTime() - Date.now());
    return renewDelay(credential.expiresAt().getTime(), landed, Date.now());
  };
  let scheduledFor = {
    expiry: credential.expiresAt().getTime(),
    generation: credential.tokenGeneration(),
  };
  const sameToken = (): boolean =>
    credential.expiresAt().getTime() === scheduledFor.expiry &&
    credential.tokenGeneration() === scheduledFor.generation;
  const renew = async () => {
    let landed = Date.now();
    try {
      await credential.renew(AbortSignal.timeout(TRADE_DEADLINE_MS));
      landed = Date.now();
      if (stopped) return;
      if (credential.needsReconnect()) await connection.reconnect();
    } catch (error) {
      if (stopped) return;
      if (error instanceof SessionMovedError) {
        schedule(0);
        return;
      }
      (isFinalRefusal(error) ? ended : renewal).warn(
        `could not be renewed (${tradeFailureReason(error)})`
      );
      retry();
      return;
    }
    if (sameToken()) {
      renewal.warn(
        `renewal landed no new token, so the one in hand lapses at ${credential.expiresAt().toISOString()}`
      );
      retry();
      return;
    }
    scheduledFor = {
      expiry: credential.expiresAt().getTime(),
      generation: credential.tokenGeneration(),
    };
    retries = 0;
    renewal.reset();
    ended.reset();
    schedule(untilRenewal(landed));
  };
  const tick = async () => {
    timer = undefined;
    if (stopped || connection.isClosed()) return;
    renewing = true;
    try {
      await renew();
    } finally {
      renewing = false;
    }
    if (renewAgain) {
      renewAgain = false;
      schedule(0);
    }
  };
  const renewNow = () => {
    if (renewing) renewAgain = true;
    else schedule(0);
  };
  void (async () => {
    for await (const status of statuses) {
      if (stopped) return;
      if (status.type === RECONNECTED) {
        credential.admitted();
        refusal.reset();
        handshake.reset();
        continue;
      }
      if (status.type !== ERRORED || typeof status.data !== "string") continue;
      if (status.data.startsWith(brokerTokenUnavailable)) {
        handshake.warn(status.data.slice(brokerTokenUnavailable.length));
        continue;
      }
      const counted = credential.refused(status.data);
      if (counted === undefined) continue;
      refusal.warn(
        `the NATS server refused the connection's live broker token (${status.data}): the auth service is away, or the token was revoked; the connection keeps redialling, and ${
          counted.droppedBefore
            ? "this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
            : "at the second refusal the token is dropped and another traded"
        }`
      );
      if (counted.dropped) renewNow();
    }
  })().catch((error: unknown) => {
    if (!stopped) warn(`the NATS connection's status reader failed: ${natsFailureReason(error)}`);
  });
  connection.closed().then(stop, stop);
  schedule(untilRenewal(Date.now()));
  return stop;
}

function watchFileCredential(
  connection: Pick<NatsConnection, "closed" | "status">,
  credential: FileNatsCredential,
  warn: (text: string) => void
): () => void {
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const stop = () => statuses.stop?.();
  let warned = false;
  void (async () => {
    for await (const status of statuses) {
      if (status.type === RECONNECTED) {
        credential.admitted();
        warned = false;
      } else if (
        status.type === ERRORED &&
        typeof status.data === "string" &&
        status.data.startsWith(`${TOKEN_FILE_UNAVAILABLE}: `) &&
        !warned
      ) {
        warned = true;
        warn(status.data.slice(TOKEN_FILE_UNAVAILABLE.length + 2));
      }
    }
  })().catch((error: unknown) => {
    warn(`the NATS connection's status reader failed: ${natsFailureReason(error)}`);
  });
  connection.closed().then(stop, stop);
  return stop;
}

const FOLLOW_RECONNECT_MS = 8_000;

export const FOLLOW_DEADLINE_MS = TRADE_DEADLINE_MS + FOLLOW_RECONNECT_MS;

function seconds(ms: number): number {
  return Math.round(ms / 100) / 10;
}

export async function followNatsCredential(
  connection: Pick<NatsConnection, "reconnect" | "status" | "closed">,
  credential: SessionNatsCredential,
  boundMs: number = FOLLOW_DEADLINE_MS
): Promise<void> {
  if (credential.file) {
    await credential.ready({ boundMs });
    return;
  }
  const started = Date.now();
  const bound = Math.max(0, Math.min(FOLLOW_DEADLINE_MS, boundMs));
  const tradeMs = bound - Math.min(FOLLOW_RECONNECT_MS, bound / 2);
  try {
    await credential.renew(AbortSignal.timeout(tradeMs), true);
  } catch (error) {
    throw new LoggableError(
      isDeadline(error)
        ? `the NATS connection could not take the new session's token within ${seconds(tradeMs)} s`
        : `the NATS connection could not take the new session's token: ${tradeFailureReason(error)}`
    );
  }
  if (!credential.needsReconnect()) return;
  const reconnectMs = Math.max(0, Math.min(FOLLOW_RECONNECT_MS, bound - (Date.now() - started)));
  const deadline = AbortSignal.timeout(reconnectMs);
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const back = (async () => {
    for await (const status of statuses) {
      if (status.type !== RECONNECTED) continue;
      if (!credential.needsReconnect()) return;
      connection.reconnect().catch(() => {});
    }
    throw new LoggableError(
      "the NATS connection's status ended before it came back as the new session"
    );
  })();
  const closed = connection.closed().then(() => {
    throw new LoggableError("the NATS connection closed before it came back as the new session");
  });
  const late = Promise.withResolvers<never>();
  const expire = () =>
    late.reject(
      new LoggableError(
        `the NATS connection did not come back as the new session within ${seconds(reconnectMs)} s`
      )
    );
  if (deadline.aborted) expire();
  else deadline.addEventListener("abort", expire, { once: true });
  try {
    await connection.reconnect();
    await Promise.race([back, closed, late.promise]);
  } finally {
    deadline.removeEventListener("abort", expire);
    statuses.stop?.();
    back.catch(() => {});
    closed.catch(() => {});
    late.promise.catch(() => {});
  }
}
