import {
  type BrokerEnvironment,
  type PathTrade,
  TOKEN_FILE_VAR,
  type TokenFileClient,
  tokenFileClient,
  usesTokenFile,
} from "@legion/cipher-client/environment";
import {
  type BrokerToken,
  PATH_ASK_EVERY_MS,
  renewalAt,
  sleep,
  TRADE_ATTEMPT_MS,
} from "@legion/cipher-client/token-client";
import {
  isFinalRefusal,
  RegistrationPendingError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import { PATH_ANOTHER_LIST, PATH_TRY_AGAIN } from "@legion/cipher-client/wire";
import {
  type CanonicalScope,
  decodeRoleRequestAuthority,
  encodeRoleRequestAuthority,
} from "@legion/contracts/envoy-native";
import { scrub } from "@legion/contracts/held-secrets";
import type { Auth, NatsConnection, Status } from "@nats-io/nats-core";
import {
  type BrokerSessionName,
  brokerTokenFor,
  dropTradedToken,
  heldTokenFor,
  sessionName,
  type TradedToken,
} from "./broker-credential";
import type { NatsSeed } from "./envoy-settings";
import {
  LoggableError,
  messageFor,
  type NatsRefusal,
  natsFailureReason,
  natsRefusal,
} from "./errors";
import { reconnectAfterFlush } from "./nats-reconnect";
import { tradeFailureReason } from "./trade-failure";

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
  refusedNow(): boolean;
  listDiffers(): string | undefined;
  awaitsAdmission(): boolean;
  refused(error: unknown): BrokerTokenRefusal | undefined;
  admitted(dialedAt?: number): void;
  admissions(): NatsAdmissions;
}

export type FileNatsCredential = Pick<
  BrokerNatsCredential,
  "ready" | "authenticator" | "listDiffers" | "refused" | "admitted" | "admissions"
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
  return `${source} is broker, but the NATS server sent no nonce to sign: it runs no auth service, so set ${NATS_AUTH_VAR}=none for this hub`;
}

export class NoSessionNamedError extends LoggableError {
  constructor(source: string) {
    super(`${source} is broker, but this process names no session for its NATS connection's token`);
    this.name = "NoSessionNamedError";
  }
}

export const TRADE_DEADLINE_MS = 20_000;

const RENEWAL_HANDBACK_MS = 2_000;

export const RENEWAL_DEADLINE_MS = TRADE_ATTEMPT_MS + RENEWAL_HANDBACK_MS;

function tradeUnanswered(source: string, deadlineMs: number, error: unknown): string {
  const stood = error instanceof TradeUnansweredError ? `: ${scrub(error.message)}` : "";
  return `${source} is broker, but no token for the session came within ${deadlineMs / 1000} s${stood}`;
}

function isDeadline(error: unknown): boolean {
  return (
    (error instanceof DOMException && error.name === "TimeoutError") ||
    error instanceof TradeUnansweredError
  );
}

export function tokenNotReady(
  error: unknown,
  source: string = NATS_AUTH_VAR,
  deadlineMs: number = TRADE_DEADLINE_MS
): LoggableError {
  if (error instanceof NoSessionNamedError) return error;
  if (isDeadline(error)) return new LoggableError(tradeUnanswered(source, deadlineMs, error));
  if (error instanceof RegistrationPendingError) {
    return new LoggableError(
      `${source} is broker, and the session's token waits on its registration: ${tradeFailureReason(error)}`,
      { cause: error }
    );
  }
  if (error instanceof TradeRetryingError) {
    return new LoggableError(
      `${source} is broker, and the trade for the session's token is still being retried: ${tradeFailureReason(error)}`,
      { cause: error }
    );
  }
  return new LoggableError(
    `${source} is broker, but the trade for the session's token failed: ${tradeFailureReason(error)}`,
    { cause: error }
  );
}

export class SessionMovedError extends LoggableError {
  constructor(from: string, to: string) {
    super(`the host moved from the session ${from} to ${to} while ${from}'s token was traded`);
    this.name = "SessionMovedError";
  }
}

export type NatsToken = Omit<TradedToken, "identity">;

/**
 * How a broker credential trades, reads the token its client holds, and drops one. A host with a
 * BrokerTokenClient of its own names that client here, so that it connects with the credential
 * every host ships and not with a copy of it.
 *
 * @internal
 */
export interface NatsTokenFunctions {
  readonly trade: (signal?: AbortSignal, waitForReady?: boolean) => Promise<NatsToken>;
  readonly held: (session: string) => NatsToken | undefined;
  readonly drop: (token: NatsToken) => void;
  readonly tradeBeforeRedial?: boolean | undefined;
  readonly stood?: ((token: NatsToken) => void) | undefined;
  readonly refused?: ((token: NatsToken) => void) | undefined;
}

export interface TokenRights {
  readonly scope: CanonicalScope;
  readonly text: string;
}

/** @internal */
export function rightsOf(snapshot: NatsToken | undefined): TokenRights | undefined {
  if (snapshot?.token.authority == null) return undefined;
  try {
    const authority = decodeRoleRequestAuthority(
      JSON.stringify({ scope: snapshot.token.authority })
    );
    if (!("scope" in authority)) return undefined;
    return { scope: authority.scope, text: encodeRoleRequestAuthority(authority) };
  } catch {
    return undefined;
  }
}

/** @internal */
export function sharedTokenFunctions(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  path?: PathTrade | undefined
): NatsTokenFunctions {
  return {
    trade: brokerTokenFor(env, session, path),
    held: (name) => heldTokenFor(env, name, path),
    drop: (token) => dropTradedToken(env, token, path),
  };
}

export function untilReplaced(signal: AbortSignal | undefined, reason: string): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>();
  const end = () => reject(new LoggableError(reason));
  if (signal === undefined || signal.aborted) end();
  else signal.addEventListener("abort", end, { once: true });
  return promise;
}

export function brokerNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string = NATS_AUTH_VAR,
  tradeDeadlineMs: number = TRADE_DEADLINE_MS,
  tokens: NatsTokenFunctions = sharedTokenFunctions(env, session)
): BrokerNatsCredential {
  if (usesTokenFile(env)) {
    throw new LoggableError("token-file NATS credentials require sessionNatsCredential");
  }
  let held: NatsToken | undefined;
  let generation = 0;
  const presented = presentedTokens<NatsToken>();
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
    return tokens.trade(limit, waitForReady).then(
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
  const adopt = (): boolean => {
    const name = sessionName(session);
    const inHand = name === "" ? undefined : tokens.held(name);
    if (inHand === undefined) return false;
    if (held?.token.accessToken !== inHand.token.accessToken) generation += 1;
    held = inHand;
    return true;
  };
  const withoutToken = (reason?: string): never => {
    if (reason !== undefined) throw new NatsTokenUnavailableError(reason);
    const failure = redialFailure?.session === sessionName(session) ? redialFailure : undefined;
    if (failure !== undefined) throw new NatsTradeFailedError(failure.reason);
    throw new NatsTokenPendingError(
      `${source} is broker, and the session has no token to present yet`
    );
  };
  const expiresAt = (): Date => held?.token.expiresAt ?? new Date(0);
  const renewsAt = (): Date | undefined =>
    held?.renewsAt === undefined ? undefined : new Date(held.renewsAt);
  const presentsHeld = (): boolean =>
    presented.last()?.token.accessToken === held?.token.accessToken;
  const needsReconnect = (): boolean =>
    presented.last() !== undefined && held !== undefined && !presentsHeld();
  const drop = (): void => {
    const dropped = held;
    held = undefined;
    if (dropped !== undefined) tokens.drop(dropped);
  };
  const tokenGeneration = (): number => generation;
  const tokenSession = (): string | undefined => held?.session;
  const asksAgain = (): boolean => held?.token.pathProblem === PATH_TRY_AGAIN;
  const listDiffers = (): string | undefined => {
    const admitted = presented.isAdmitted() && !needsReconnect();
    return admitted ? undefined : anotherListOf((held ?? presented.last())?.token);
  };
  const refusedNow = (): boolean => asksAgain() || listDiffers() !== undefined;
  const awaitsAdmission = (): boolean => {
    const last = presented.last();
    if (last === undefined) return false;
    if (!presented.isAdmitted() || last.session !== held?.session) return true;
    return needsReconnect() && !refusedNow();
  };
  const refusals = brokerTokenRefusals({
    expiresAt,
    needsReconnect,
    drop,
    tokenGeneration,
    tokenSession,
    asksAgain,
    listDiffers,
  });
  return {
    ready: async (options: ReadyOptions = {}) => {
      if (live() && !asksAgain()) return;
      const { life } = options;
      const boundMs = Math.max(0, Math.min(tradeDeadlineMs, options.boundMs ?? tradeDeadlineMs));
      try {
        await (life === undefined
          ? take(AbortSignal.timeout(boundMs), options.waitForReady === true)
          : take(life, true));
      } catch (error) {
        if (life?.aborted === true) throw life.reason;
        throw tokenNotReady(error, source, boundMs);
      }
    },
    renew,
    authenticator(nonce?: string): Auth {
      if (nonce === undefined || nonce === "") throw new LoggableError(noAuthService(source));
      if (tokens.tradeBeforeRedial === true) {
        if (presented.isAdmitted() && presentsHeld()) drop();
        if (!adopt()) held = undefined;
      } else if (!live() || refusedNow()) {
        adopt();
      }
      const snapshot = held;
      if (snapshot === undefined || !live()) {
        const name = sessionName(session);
        if (connecting === undefined) {
          connecting = renew(AbortSignal.timeout(tradeDeadlineMs))
            .then(
              () => {
                redialFailure = undefined;
              },
              (error: unknown) => {
                const reason = tokenNotReady(error, source, tradeDeadlineMs).message;
                redialFailure = { session: name, reason };
              }
            )
            .finally(() => {
              connecting = undefined;
            });
        }
        return withoutToken();
      }
      const accessToken = snapshot.token.accessToken;
      let auth: Auth;
      try {
        const proof = snapshot.key.connectionProof({ accessToken, nonce });
        auth = natsConnectAuth(accessToken, proof);
      } catch (error) {
        return withoutToken(
          `${source} is broker, but could not sign the NATS server's nonce: ${natsFailureReason(error)}`
        );
      }
      redialFailure = undefined;
      presented.present(snapshot);
      return auth;
    },
    expiresAt,
    renewsAt,
    needsReconnect,
    tokenGeneration,
    tokenSession,
    refusedNow,
    listDiffers,
    awaitsAdmission,
    refused: (error) => {
      const last = presented.last();
      if (last === undefined) return undefined;
      if (natsRefusal(error) === REFUSAL_OF_THE_CREDENTIAL) tokens.refused?.(last);
      return refusals.refused(error);
    },
    admitted: (dialedAt?: number) => {
      presented.admitted(dialedAt);
      refusals.reset();
      const last = presented.last();
      if (last !== undefined) tokens.stood?.(last);
    },
    admissions: presented.admissions,
  };
}

function presentedTokens<T extends { readonly token: BrokerToken }>() {
  let last: T | undefined;
  let isAdmitted = false;
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  return {
    last: () => last,
    isAdmitted: () => isAdmitted,
    present: (next: T): void => {
      if (last?.token.accessToken !== next.token.accessToken) isAdmitted = false;
      last = next;
    },
    admitted: (dialedAt?: number): void => {
      admissions = { count: admissions.count + 1, dialedAt };
      isAdmitted = true;
    },
    admissions: () => admissions,
  };
}

function natsConnectAuth(accessToken: string, proof: string): Auth {
  return {
    auth_token: accessToken,
    sig: Buffer.from(proof, "utf8").toString("base64url"),
  };
}

export function sessionNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string = NATS_AUTH_VAR,
  tokens?: NatsTokenFunctions | undefined
): SessionNatsCredential {
  return usesTokenFile(env)
    ? tokenFileNatsCredential(env, session, source)
    : brokerNatsCredential(env, session, source, TRADE_DEADLINE_MS, tokens);
}

const TOKEN_FILE_READY_RETRY_MS = 250;

class NatsTokenUnavailableError extends LoggableError {
  readonly code = "NATS_TOKEN_FILE_UNAVAILABLE";
}

class NatsTradeFailedError extends NatsTokenUnavailableError {}

class NatsTokenPendingError extends NatsTokenUnavailableError {}

function tokenFileNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string
): FileNatsCredential {
  let client: TokenFileClient | undefined;
  const presented = presentedTokens<{ readonly token: BrokerToken }>();
  const listDiffers = (): string | undefined =>
    presented.isAdmitted() ? undefined : anotherListOf(presented.last()?.token);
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
        throw new NatsTokenUnavailableError(
          `token file ${TOKEN_FILE_VAR} is not ready for this session`
        );
      }
      try {
        const token = client.tokenSync();
        const proof = client.key.connectionProof({ accessToken: token.accessToken, nonce });
        presented.present({ token });
        return natsConnectAuth(token.accessToken, proof);
      } catch (error) {
        throw new NatsTokenUnavailableError(messageFor(error));
      }
    },
    listDiffers,
    refused: (error) => {
      const differs = listDiffers();
      return natsRefusal(error) === REFUSAL_OF_THE_CREDENTIAL && differs !== undefined
        ? { droppedBefore: false, dropped: false, listDiffers: differs }
        : undefined;
    },
    admitted: presented.admitted,
    admissions: presented.admissions,
  };
}

const RETRY_FIRST_MS = 2_000;
const RETRY_LAST_MS = 60_000;
const RETRY_LEAST_MS = 1_000;
const REFUSALS_BEFORE_DROP = 2;
const REFUSAL_OF_THE_CREDENTIAL: NatsRefusal = "Authorization Violation";

export interface BrokerTokenRefusal {
  readonly droppedBefore: boolean;
  readonly dropped: boolean;
  readonly asksAgain?: true;
  readonly listDiffers?: string | undefined;
}

export interface RefusalCountedToken {
  expiresAt(): Date;
  needsReconnect(): boolean;
  drop(): void;
  tokenGeneration(): number;
  tokenSession(): string | undefined;
  asksAgain(): boolean;
  listDiffers(): string | undefined;
}

function anotherListOf(token: BrokerToken | undefined): string | undefined {
  return token?.pathProblem === PATH_ANOTHER_LIST ? token.listDiffers : undefined;
}

export function anotherListHeld(listDiffers: string): string {
  const parts =
    listDiffers === "" ? "" : `, which differs in: ${listDiffers.split(" ").join(", ")}`;
  return `another connection of this session holds another list of projects${parts}`;
}

function listHeldWarning(listDiffers: string): string {
  return `the NATS server refused the connection's broker token (${REFUSAL_OF_THE_CREDENTIAL}): ${anotherListHeld(listDiffers)}; the connection keeps redialling, and the server takes the token once that list is free`;
}

export function brokerTokenRefusals(token: RefusalCountedToken): {
  readonly refused: (error: unknown) => BrokerTokenRefusal | undefined;
  readonly reset: () => void;
} {
  let refusals = 0;
  let counting = token.tokenGeneration();
  const droppedFor = new Set<string>();
  return {
    refused: (error) => {
      const live = token.expiresAt().getTime() > Date.now();
      const counts = natsRefusal(error) === REFUSAL_OF_THE_CREDENTIAL;
      if (!counts || !live || token.needsReconnect()) return undefined;
      if (token.asksAgain()) {
        return { droppedBefore: false, dropped: false, asksAgain: true };
      }
      const generation = token.tokenGeneration();
      if (generation !== counting) {
        counting = generation;
        refusals = 0;
      }
      refusals += 1;
      const session = token.tokenSession();
      const droppedBefore = session !== undefined && droppedFor.has(session);
      const listDiffers = token.listDiffers();
      if (refusals !== REFUSALS_BEFORE_DROP || session === undefined || droppedBefore) {
        return { droppedBefore, dropped: false, listDiffers };
      }
      droppedFor.add(session);
      token.drop();
      return { droppedBefore, dropped: true, listDiffers };
    },
    reset: () => {
      refusals = 0;
      droppedFor.clear();
    },
  };
}

function refusalLog(log: (text: string) => void) {
  let serverRefusals = 0;
  return {
    log: (text: string): void => {
      serverRefusals += 1;
      log(text);
    },
    reset: (): void => {
      if (serverRefusals > 0) {
        log(
          `the NATS connection recovered after ${serverRefusals} server refusal${serverRefusals === 1 ? "" : "s"}`
        );
      }
      serverRefusals = 0;
    },
  };
}

function renewDelay(expiry: number, landed: number, now: number): number {
  return Math.max(0, renewalAt(expiry, landed) - now);
}

export function keepNatsCredential(
  connection: Pick<
    NatsConnection,
    "reconnect" | "isClosed" | "closed" | "status" | "flush" | "stats"
  >,
  credential: SessionNatsCredential,
  warn: (text: string) => void,
  log: (text: string) => void = () => {}
): () => void {
  if (credential.file) return watchFileCredential(connection, credential, warn, log);
  let stopped = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let retries = 0;
  let renewing = false;
  let renewAgain = false;
  let renewalAbort = new AbortController();
  let renewalFailures = 0;
  let renewalFailingSince = 0;
  const renewal = {
    log: (why: string): void => {
      renewalFailures += 1;
      if (renewalFailures === 1) renewalFailingSince = Date.now();
      const plural = renewalFailures === 1 ? "renewal" : "renewals";
      log(
        `the NATS connection's broker token ${why}; it is tried again, and the connection reconnects once a token is live (${renewalFailures} ${plural} failed since ${new Date(renewalFailingSince).toISOString()})`
      );
    },
    reset: (): void => {
      if (renewalFailures > 0) {
        log(
          `the NATS connection's broker token renewal recovered after ${renewalFailures} failure${renewalFailures === 1 ? "" : "s"} since ${new Date(renewalFailingSince).toISOString()}`
        );
      }
      renewalFailures = 0;
    },
  };
  let finalCause: string | undefined;
  const serverRefusal = refusalLog(log);
  let tradeWarned = false;
  let expiryTimer: ReturnType<typeof setTimeout> | undefined;
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const stop = () => {
    stopped = true;
    clearTimeout(expiryTimer);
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
  const tokenInHand = () => ({
    expiry: credential.expiresAt().getTime(),
    generation: credential.tokenGeneration(),
  });
  let scheduledFor = tokenInHand();
  const watchExpiry = () => {
    clearTimeout(expiryTimer);
    const remaining = scheduledFor.expiry - Date.now();
    if (scheduledFor.expiry <= 0 || !Number.isFinite(remaining)) return;
    expiryTimer = setTimeout(
      () => {
        if (stopped || !sameToken()) return;
        if (scheduledFor.expiry > Date.now()) return watchExpiry();
        log(
          `the NATS connection's broker token expired at ${new Date(scheduledFor.expiry).toISOString()}`
        );
      },
      Math.min(Math.max(remaining, 0), 2_147_483_647)
    );
    expiryTimer.unref?.();
  };
  const scheduleInHand = (landed: number): void => {
    scheduledFor = tokenInHand();
    retries = 0;
    renewal.reset();
    finalCause = undefined;
    watchExpiry();
    schedule(untilRenewal(landed));
  };
  const sameToken = (): boolean =>
    credential.expiresAt().getTime() === scheduledFor.expiry &&
    credential.tokenGeneration() === scheduledFor.generation;
  const reconnectsNow = (): boolean => credential.needsReconnect() && !credential.refusedNow();
  const renew = async () => {
    let landed = Date.now();
    renewalAbort = new AbortController();
    try {
      await credential.renew(
        AbortSignal.any([AbortSignal.timeout(RENEWAL_DEADLINE_MS), renewalAbort.signal])
      );
      landed = Date.now();
      if (stopped) return;
      if (reconnectsNow()) {
        const isOwed = owedReconnect(credential, reconnectsNow);
        await reconnectAfterFlush(connection, () => !stopped && isOwed());
      }
    } catch (error) {
      if (stopped) return;
      if (error instanceof SessionMovedError) {
        schedule(0);
        return;
      }
      const why = `could not be renewed (${tradeFailureReason(error)})`;
      renewal.log(why);
      if (isFinalRefusal(error) && finalCause !== why) {
        finalCause = why;
        warn(
          `the NATS connection's broker token ${why}; no renewal cures it, so after the token lapses the client waits for a live token before sending another CONNECT`
        );
      }
      retry();
      return;
    }
    if (sameToken()) {
      renewal.log(
        `renewal landed no new token, so the one in hand lapses at ${credential.expiresAt().toISOString()}`
      );
      retry();
      return;
    }
    scheduleInHand(landed);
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
      if (!renewing && credential.tokenGeneration() !== scheduledFor.generation) {
        scheduleInHand(Date.now());
      }
      if (status.type === "reconnect") {
        credential.admitted();
        serverRefusal.reset();
        tradeWarned = false;
        continue;
      }
      if (status.type !== "error") continue;
      if (status.error instanceof NatsTokenUnavailableError) {
        if (status.error instanceof NatsTokenPendingError) continue;
        if (!(status.error instanceof NatsTradeFailedError)) log(status.error.message);
        else if (!tradeWarned) {
          tradeWarned = true;
          warn(status.error.message);
        }
        continue;
      }
      const counted = credential.refused(status.error);
      if (counted === undefined) continue;
      if (counted.asksAgain === true) {
        serverRefusal.log(
          `the NATS server refused the connection's broker token (${natsRefusal(status.error)}): the auth service cannot tell the session's mail path now; the connection keeps redialling, and another token is traded every ${PATH_ASK_EVERY_MS / 1_000} s until it can`
        );
        continue;
      }
      if (counted.listDiffers !== undefined) {
        serverRefusal.log(listHeldWarning(counted.listDiffers));
      } else {
        serverRefusal.log(
          `the NATS server refused the connection's live broker token (${natsRefusal(status.error)}): the auth service is away, or the token was revoked; the connection keeps redialling, and ${
            counted.droppedBefore
              ? "this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
              : "at the second refusal the token is dropped and another traded"
          }`
        );
      }
      if (counted.dropped) {
        renewalAbort.abort();
        renewNow();
      }
    }
  })().catch((error: unknown) => {
    if (!stopped) warn(`the NATS connection's status reader failed: ${natsFailureReason(error)}`);
  });
  connection.closed().then(stop, stop);
  watchExpiry();
  schedule(untilRenewal(Date.now()));
  return stop;
}

function watchFileCredential(
  connection: Pick<NatsConnection, "closed" | "status">,
  credential: FileNatsCredential,
  warn: (text: string) => void,
  log: (text: string) => void
): () => void {
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const stop = () => statuses.stop?.();
  const serverRefusal = refusalLog(log);
  void (async () => {
    for await (const status of statuses) {
      if (status.type === "reconnect") {
        credential.admitted();
        serverRefusal.reset();
        continue;
      }
      if (status.type !== "error") continue;
      const listDiffers = credential.refused(status.error)?.listDiffers;
      if (listDiffers !== undefined) {
        serverRefusal.log(listHeldWarning(listDiffers));
      } else if (status.error instanceof NatsTokenUnavailableError) {
        serverRefusal.log(status.error.message);
      } else if (natsRefusal(status.error) === REFUSAL_OF_THE_CREDENTIAL) {
        serverRefusal.log("the NATS server refused the connection's file token");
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

function owedReconnect(
  credential: Pick<BrokerNatsCredential, "tokenGeneration">,
  isWanted: () => boolean,
  isLeftByRenewal: () => boolean = () => false
): () => boolean {
  const generation = credential.tokenGeneration();
  return () => isWanted() && (credential.tokenGeneration() === generation || isLeftByRenewal());
}

interface Switches {
  newest: number;
  reconnecting: number;
}

const switchesOf = new WeakMap<object, Switches>();

export async function followNatsCredential(
  connection: Pick<
    NatsConnection,
    "reconnect" | "isClosed" | "closed" | "status" | "flush" | "stats"
  >,
  credential: SessionNatsCredential,
  boundMs: number = FOLLOW_DEADLINE_MS
): Promise<void> {
  if (credential.file) {
    await credential.ready({ boundMs });
    return;
  }
  const switches = switchesOf.get(connection) ?? { newest: 0, reconnecting: 0 };
  switchesOf.set(connection, switches);
  switches.newest += 1;
  const place = switches.newest;
  const isLeftByRenewal = () => switches.newest === place && credential.refusedNow();
  const started = performance.now();
  const bound = Math.max(0, Math.min(FOLLOW_DEADLINE_MS, boundMs));
  const tradeMs = bound - Math.min(FOLLOW_RECONNECT_MS, bound / 2);
  try {
    await credential.renew(AbortSignal.timeout(tradeMs), true);
  } catch (error) {
    throw new LoggableError(
      isDeadline(error)
        ? `the NATS connection could not take the new session's token within ${seconds(tradeMs)} s`
        : `the NATS connection could not take the new session's token: ${tradeFailureReason(error)}`,
      { cause: error }
    );
  }
  if (!credential.awaitsAdmission()) return;
  switches.reconnecting = place;
  const left = bound - (performance.now() - started);
  const reconnectMs = Math.max(0, Math.min(FOLLOW_RECONNECT_MS, left));
  const deadline = AbortSignal.timeout(reconnectMs);
  const reconnect = () => {
    const isOwed = owedReconnect(credential, credential.awaitsAdmission, isLeftByRenewal);
    return reconnectAfterFlush(
      connection,
      () => !connection.isClosed() && switches.reconnecting === place && isOwed()
    );
  };
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const back = (async () => {
    for await (const status of statuses) {
      if (status.type !== "reconnect") continue;
      if (credential.awaitsAdmission()) credential.admitted();
      if (!credential.awaitsAdmission()) return;
      reconnect().catch(() => {});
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
  const outcome = Promise.race([back, closed, late.promise]);
  try {
    await Promise.race([reconnect(), outcome]);
    await outcome;
  } finally {
    deadline.removeEventListener("abort", expire);
    statuses.stop?.();
  }
}
