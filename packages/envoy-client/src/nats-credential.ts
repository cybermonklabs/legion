// packages/envoy-client/src/nats-credential.ts
//
// The credential a session's NATS connection presents. It is one of three: the nkey user a seed
// names, as every session presented before the hub ran an auth service; the session's broker
// token, which the auth service of a hub that runs one admits as that session alone
// (`packages/envoy/internal/cipher/natscallout`); or none. Which one is the deployment's to say
// (`envoySettings`): a machine that can trade for a broker token says nothing about the hub, so
// the broker token is presented only where `NATS_AUTH` or `envoy.natsAuth` says `broker`.
//
// A broker token goes on the CONNECT as its token, with a proof of the key it is bound to over the
// nonce the server sent that one connection (`DpopKey.connectionProof`) as its signature, which
// is the claim set the Go client signs (`packages/envoy/natscred`, `Session`). The auth service
// answers with a NATS user that expires with the token, or ten minutes after it admitted the
// connection where that comes first. The connection moves to the next token before the token
// lapses (`keepNatsCredential`), and nats.js reconnects at the user's expiry, which the auth
// service decides again.

import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import { SettingsFileError } from "@legion/cipher-client/settings-file";
import {
  NoSignInClientError,
  SIGNIN_COMMAND,
  SignInClientError,
} from "@legion/cipher-client/signins";
import { renewalAt } from "@legion/cipher-client/token-client";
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
// Types alone: `envoySettings` imports this module, and every bundle of it — the `dispatch`
// command's, each hook's — would otherwise carry nats.js whole.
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
import { LoggableError, type NatsRefusal, natsFailureReason, natsRefusal } from "./errors";

/** The variable that names which credential a session's NATS connection presents: `broker` or
 *  `none`. `envoy.natsAuth` names it in the file, and the variable overrides that field. */
export const NATS_AUTH_VAR = "NATS_AUTH";

/** The credential a session's NATS connection presents. */
export type NatsCredential =
  | { readonly kind: "seed"; readonly seed: NatsSeed }
  | { readonly kind: "broker"; readonly broker: BrokerNatsCredential }
  | { readonly kind: "none" };

/**
 * A session's broker token as its NATS connection presents it. One per process and session name:
 * where the session's listener and Dispatch calls present a broker token too, it is this one
 * (`brokerTokenFor`, `brokerCredential`), so a session holds one token, not two; a bearer those
 * calls are given instead (`ENVOY_TOKEN`, a file's `token`) is theirs alone.
 */
export interface BrokerNatsCredential {
  /**
   * Takes the token to present, trading for one where the token in hand is not live: a connection
   * is dialled only once this has answered, since the CONNECT is signed at once. It is one wait on
   * the token client's retry loop (`BrokerTokenClient.token`), in one of three modes
   * ({@link ReadyOptions}): for a caller's `life`, waiting for ready until a token lands, a refusal
   * no trade cures ends the loop, or `life` ends; for a startup's bound (`waitForReady`), waiting
   * for ready for `tradeDeadlineMs`, through every failure the loop trades again on, and then
   * failing, naming the last one; and failing fast, the default: a failure the loop trades again
   * on is told at once, naming it, and a pod session not registered yet is waited out for
   * `tradeDeadlineMs`. Either way the loop goes on, and the token client logs as its schedule
   * says.
   */
  ready(options?: ReadyOptions): Promise<void>;
  /**
   * The CONNECT's credential for the server's `nonce`: the token in hand as `auth_token`, and as
   * `sig` the proof of its key over that nonce, base64url-encoded, as the auth service reads a
   * signature. One snapshot of the token per CONNECT, so the proof always names the token sent
   * beside it. Where the token in hand has lapsed, the session's token client's live token is
   * taken first (`heldTokenFor`), so a renewal another caller landed is presented. It presents
   * nothing — and the server refuses the connection — where neither holds a live token, and then
   * starts a trade, so the next reconnect presents a live token where the broker answers one;
   * that case never throws, since nats.js closes a connection for good when
   * its authenticator throws. A server that sent no nonce is the one case that does throw
   * ({@link noAuthService}): nats-server sends one to every client where an auth service runs,
   * so such a hub has nothing that checks a broker token, and a CONNECT with no credential would
   * be admitted there while the session believed it presented its own.
   */
  authenticator(nonce?: string): Auth;
  /** When the token in hand lapses; the epoch before any is taken. */
  expiresAt(): Date;
  /** When the session's token client trades again for the token in hand, as it reckoned that
   *  moment when the token landed (`BrokerTokenClient.renewalOf`); undefined where it is not known.
   *  The keeper renews then, however long after the landing it attached. */
  renewsAt?(): Date | undefined;
  /** Takes the session's token again: a renewed one inside the renewal window, and the token of
   *  the session the name now reads, after a switch, even one made while a renewal was in flight.
   *  It fails fast (`TokenCallOptions`) unless `waitForReady`: where the token client's last trade
   *  failed in a way its retry loop trades again on and nothing live is in hand, it is told so at
   *  once. It waits no longer than `signal`, and a switch to another session ends the waits for
   *  the one before. */
  renew(signal?: AbortSignal, waitForReady?: boolean): Promise<void>;
  /** Whether the last CONNECT presented a token other than the one in hand, so the connection
   *  should reconnect to present it. */
  needsReconnect(): boolean;
  /** A number that moves each time a token traded is not the one held: a renewal's, a session
   *  switch's, or the one after a drop (`refused`). It names no token. */
  tokenGeneration(): number;
  /** The session the token in hand was traded for; undefined where none is held. */
  tokenSession(): string | undefined;
  /** Reads a NATS server's refusal, nats.js's error for it (`natsRefusal`), on the credential's
   *  one count of refusals of the live token in hand, which its keeper and every dial that opens
   *  its connection share: what it did, or undefined where it counts for nothing. A token's
   *  second refusal drops it; the caller has another traded. */
  refused(error: unknown): BrokerTokenRefusal | undefined;
  /** A connection presenting the token was admitted: by the keeper at each reconnect, and by
   *  `connectNats` at a dial that began at `dialedAt` (`Date.now()`). The refusal count starts
   *  over, and the redial handler reads it (`admissions`). */
  admitted(dialedAt?: number): void;
  /** The connections admitted so far (`admitted`), and when the dial that made the last one began,
   *  where its maker knew. */
  admissions(): NatsAdmissions;
}

/** A broker credential's connections' admissions (`BrokerNatsCredential.admissions`). */
export interface NatsAdmissions {
  readonly count: number;
  readonly dialedAt: number | undefined;
}

/** How {@link BrokerNatsCredential.ready} waits. */
export interface ReadyOptions {
  /** Waits for ready for as long as this signal lives, and rethrows its reason when it ends: a
   *  caller whose whole life is the wait, such as Claude Code's channel server, which Claude Code
   *  does not restart. */
  readonly life?: AbortSignal | undefined;
  /** Waits for ready for `tradeDeadlineMs`, a startup's bound inside its pass, and then fails
   *  naming the trade's last failure. */
  readonly waitForReady?: boolean | undefined;
  /** The most the wait may take, where that is less than `tradeDeadlineMs`: a startup whose pass
   *  deadline is shorter than the default leaves its pass the time the rest of it needs. */
  readonly boundMs?: number | undefined;
}

/** Why a CONNECT presenting the broker token fails at a hub that sent no nonce: it runs no auth
 *  service (a hub that does sends every client one), and the remedy, which undoes the setting
 *  `source` names: `NATS_AUTH`, or a file's `envoy.natsAuth in <file>`. */
export function noAuthService(source: string): string {
  const remedy =
    source === NATS_AUTH_VAR ? `unset ${NATS_AUTH_VAR}` : "take natsAuth out of that file";
  return `${source} is broker, but the NATS server sent no nonce to sign: it runs no auth service, so ${remedy} for this hub`;
}

/**
 * A broker token for a NATS connection whose process names no session: nothing is traded, since
 * a trade under no session is answered the machine's token, under `AGENT_SECRETS_SESSION`, or the
 * signed-in person's, under their sign-in's own name, neither of which is the session the
 * connection delivers to. `envoySettings` turns inbound off for it (`EnvoyInbound.noSessionNamed`),
 * and a wait for the token rejects with it.
 */
export class NoSessionNamedError extends LoggableError {
  constructor(source: string) {
    super(`${source} is broker, but this process names no session for its NATS connection's token`);
    this.name = "NoSessionNamedError";
  }
}

/**
 * How long {@link BrokerNatsCredential.ready} waits for a trade: nats.js's own dial timeout, so a
 * secrets broker that never answers fails a start as a hub that never answers does, named,
 * rather than holding it in silence. A startup that waits for ready (`ReadyOptions.waitForReady`)
 * waits this long at most: in a pass of 30 s, the floor of the pass's deadline (`ENVOY_PASS_DEADLINE_MS`;
 * by default it is the heartbeat, 90 s), that leaves 10 s for the rest of the pass (the dial,
 * its subscribes and the registration), so the start fails naming the trade's cause before the
 * pass is abandoned, and a start whose pass deadline is shorter bounds the wait by it
 * (`ReadyOptions.boundMs`). It is longer than the retry loop's longest first wait (15 s,
 * `RETRY_FIRST_WAIT_MS`, with its jitter at its longest), so a first trade that fails at once is
 * traded again inside it; whether that trade answers in time is the broker's.
 */
export const TRADE_DEADLINE_MS = 20_000;

/** Why `ready` failed at its deadline: no token came within it for the setting `source` chose,
 *  and, where a trade was out, how far it had got, in the token client's own words
 *  (`TradeUnansweredError`): its identity still being read, its request not yet out of this
 *  machine, or sent and not answered. */
function tradeUnanswered(source: string, deadlineMs: number, error: unknown): string {
  const stood = error instanceof TradeUnansweredError ? `: ${scrub(error.message)}` : "";
  return `${source} is broker, but no token for the session came within ${deadlineMs / 1000} s${stood}`;
}

/**
 * Why a trade for the session's token failed, as a log may print it. A refusal is the broker's
 * HTTP status, OAuth code and what it said where that is one of its known refusals, else "(its
 * text is withheld)" (`BrokerRefusedError.said`: a peer at AGENT_SECRETS_URL can put the subject
 * token it was sent in its text); a trade the token client's retry loop is still trading again is
 * cipher-client's own line for its last failure, naming the session where its registration is
 * pending (`RegistrationPendingError`, `TradeRetryingError`); a trade that got no answer, or an
 * answer that is not the grant's, is cipher-client's own text, which names the broker as
 * `urlForText` does and the failure by its class (`BrokerTradeFailedError`); a closed client is
 * its own words (`TokenClientClosedError`); an ended sign-in is its remedy; a device login the
 * broker ended, or one another `dispatch login --device` replaced in its file, is cipher-client's
 * own words with its cure (`DeviceLoginEndedError`, `DeviceLoginReplacedError`), which name the
 * login and its file as fixed text and a command, and nothing the file holds; a person signed in
 * with no sign-in client to renew the sign-in with, a sign-in client that cannot be used, or a
 * settings file that could not be read or that its rules refuse, is cipher-client's own fixed
 * words, which name the settings file as `~/.config/agent-secrets/config` and the settings to
 * set, and no person, HOME, value or line of the file (`NoSignInClientError`, `SignInClientError`,
 * `SettingsFileError`); and any other failure goes by `natsFailureReason`'s allowlist, which
 * prints this package's own reasons (`LoggableError`) whole, since any other text is the
 * runtime's or the transport's, which quotes what it was handed.
 */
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

/** Whether `error` says the caller's deadline ended with no trade answered: an
 *  `AbortSignal.timeout`'s reason, or the token client's own words for it
 *  (`TradeUnansweredError`). */
function isDeadline(error: unknown): boolean {
  return (
    (error instanceof DOMException && error.name === "TimeoutError") ||
    error instanceof TradeUnansweredError
  );
}

/**
 * A wait for one session's token that a switch to another session ended: the host has moved on,
 * and the renewal for the session it is on now is the one that counts. The trade itself goes on
 * in the token client, for that session's next caller.
 */
export class SessionMovedError extends LoggableError {
  constructor(from: string, to: string) {
    super(`the host moved from the session ${from} to ${to} while ${from}'s token was traded`);
    this.name = "SessionMovedError";
  }
}

/**
 * The broker token of `env`'s machine, or of a person signed in on it, for the session `session`
 * names, as a NATS connection presents it, chosen by the setting `source` names (`NATS_AUTH` by
 * default, or a file's `envoy.natsAuth in <file>`), which a refusal at a hub with no auth service
 * names. Nothing is traded until {@link BrokerNatsCredential.ready} or
 * {@link BrokerNatsCredential.renew}.
 *
 * Every wait for a trade ends at its caller's deadline. The token client's one retry loop per
 * session trades until a token lands or a refusal no trade cures ends it
 * (`BrokerTokenClient.token`), and each caller here waits on that loop within its own signal, so
 * no caller adds a trade, and none waits behind a trade for another session: a renewal for a
 * session other than the last renewal's is a switch, and it ends every wait for the session
 * before ({@link SessionMovedError}). A token is held only where it was traded for the session
 * the name reads when it lands; a trade that lands for the session before a switch ends its
 * renewal with the same error.
 */
export function brokerNatsCredential(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  source: string = NATS_AUTH_VAR,
  tradeDeadlineMs: number = TRADE_DEADLINE_MS
): BrokerNatsCredential {
  const traded = brokerTokenFor(env, session);
  let held: TradedToken | undefined;
  let generation = 0;
  let presented: string | undefined;
  // The session the last renewal was for, and what ends every wait for it at a switch.
  let waitingFor: string | undefined;
  let switched = new AbortController();
  // The authenticator's own renewal while it runs: one at a time, so the CONNECTs nats.js makes
  // for a refused connection (`brokerRedialDelays`) trade no more often than one renewal's deadline
  // allows, and leave the token client's back-off on a missing registration as it is.
  let connecting: Promise<void> | undefined;
  const live = (): boolean => held !== undefined && held.token.expiresAt.getTime() > Date.now();
  /** One wait on the token client's retry loop for the session the name reads now, failing fast
   *  unless `waitForReady` (`TokenCallOptions`). */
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
        // A switch ended this wait: the token client's words for it name the session before,
        // which is not what the caller needs to know.
        if (moved.aborted && signal?.aborted !== true) throw moved.reason;
        throw error;
      }
    );
  };
  const renew = (signal?: AbortSignal, waitForReady = false): Promise<void> =>
    take(signal, waitForReady);
  /** Takes, with no wait, the live token the session's token client holds now, where that is
   *  another than the one in hand (`heldTokenFor`): one another caller's renewal landed while the
   *  keeper waited out its own retry. */
  const adopt = (): void => {
    const name = sessionName(session);
    if (name === "") return;
    const inHand = heldTokenFor(env, name);
    if (inHand === undefined) return;
    if (held?.token.accessToken !== inHand.token.accessToken) generation += 1;
    held = inHand;
  };
  /** Why a wait in `ready` ended, as this package's own line naming the setting `source`. */
  const notReady = (error: unknown, deadlineMs: number): unknown => {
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
  return {
    // One wait on the token client's retry loop, which trades on past it for the keeper and the
    // next `ready`, in the mode the caller asks for (`ReadyOptions`).
    ready: async (options: ReadyOptions = {}) => {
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
    },
    renew,
    authenticator(nonce?: string): Auth {
      if (nonce === undefined || nonce === "") throw new LoggableError(noAuthService(source));
      // nats.js asks synchronously: a token the token client renewed for another caller since the
      // keeper last took one is presented, rather than none once the one in hand has lapsed.
      if (!live()) adopt();
      const snapshot = held;
      if (snapshot === undefined || !live()) {
        // Nothing live to present: the server refuses this CONNECT, and the trade started here
        // lands a token for the next one, within `ready`'s deadline. Its failure is the keeper's
        // to report.
        if (connecting === undefined) {
          connecting = renew(AbortSignal.timeout(tradeDeadlineMs))
            .catch(() => {})
            .finally(() => {
              connecting = undefined;
            });
        }
        return undefined;
      }
      const accessToken = snapshot.token.accessToken;
      let sig: string;
      try {
        // base64url, as nats.go sends a signature and the auth service reads one.
        const proof = snapshot.key.connectionProof({ accessToken, nonce });
        sig = Buffer.from(proof, "utf8").toString("base64url");
      } catch {
        return undefined;
      }
      presented = accessToken;
      return { auth_token: accessToken, sig };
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

/** The keeper's retry after a renewal that failed or landed no new token: doubling from the first
 *  to the last, but while the token in hand is live no longer than half of what is left of it nor
 *  shorter than the least, so the keeper takes a token the token client lands late in that
 *  token's life before it lapses, as the token client's own retries come (`#retried`). */
const RETRY_FIRST_MS = 2_000;
const RETRY_LAST_MS = 60_000;
const RETRY_LEAST_MS = 1_000;
/** How often the keeper repeats a warning while its cause lasts. */
const WARN_AGAIN_MS = 30 * 60_000;
/** How many refusals of the live token in hand the credential's count waits for before it drops
 *  that token and has another traded: one refusal can be the auth service's own outage, which a
 *  new token does not cure, and nats.js redials within 20 s (`brokerRedialDelays`). */
const REFUSALS_BEFORE_DROP = 2;
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
/** The server's refusals of the credential a CONNECT presented (`natsRefusal`): an authorization
 *  violation, and a user whose authentication expired. */
const REFUSALS_OF_THE_CREDENTIAL: Partial<Record<NatsRefusal, true>> = {
  "Authorization Violation": true,
  "User Authentication Expired": true,
};
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
/** The codes nats.js gives a status, or a dial's error, when the server refused the credential a
 *  CONNECT presented (`ErrorCode.AuthorizationViolation`, `ErrorCode.AuthenticationExpired`),
 *  written out as `RECONNECTED` is. */
const REFUSED_CODES: ReadonlySet<string> = new Set<`${ErrorCode}`>([
  "AUTHORIZATION_VIOLATION",
  "AUTHENTICATION_EXPIRED",
]);
/** nats.js's status of an error the server sent (`Events.Error`), written out as `RECONNECTED`
 *  is. */
const ERRORED: `${Events.Error}` = "error";
/** nats.js's status of a connection that is back (`Events.Reconnect`), written out so this module
 *  imports nats.js's types alone; the type holds it to the enum's own value. */
const RECONNECTED: `${Events.Reconnect}` = "reconnect";
=======
/** The code nats.js gives a status, or a dial's error, when the server refused the credential a
 *  CONNECT presented (`ErrorCode.AuthorizationViolation`), written out as `RECONNECTED` is. The
 *  server's close of an admitted connection at its user's expiry (`AUTHENTICATION_EXPIRED`) is no
 *  refusal: the auth service answers a session's user with ten minutes at most, whatever the
 *  token's life, and the reconnect that follows is decided again. */
const REFUSED_CODE: `${ErrorCode}` = "AUTHORIZATION_VIOLATION";
/** nats.js's status of an error the server sent (`Events.Error`), written out as `RECONNECTED`
 *  is. */
const ERRORED: `${Events.Error}` = "error";
/** nats.js's status of a connection that is back (`Events.Reconnect`), written out so this module
 *  imports nats.js's types alone; the type holds it to the enum's own value. */
const RECONNECTED: `${Events.Reconnect}` = "reconnect";
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

/** What one refusal of the session's broker token did (`BrokerNatsCredential.refused`). */
export interface BrokerTokenRefusal {
  /** This session's token was dropped and another traded once already since a connection was
   *  last admitted, so this refusal drops none. */
  readonly droppedBefore: boolean;
  /** This refusal was the token's second, and dropped it: another is to be traded. */
  readonly dropped: boolean;
}

/** What a refusal count (`brokerTokenRefusals`) reads of the token in hand, and how it drops it:
 *  `brokerNatsCredential` hands it its own closure's functions, and a test's stand-in its own. */
export interface RefusalCountedToken {
  /** When the token in hand lapses; the epoch before any is taken. */
  expiresAt(): Date;
  /** Whether the connection has yet to present the token in hand. */
  needsReconnect(): boolean;
  /** Drops the token in hand, which the NATS server refused though it is live (a revoke), here
   *  and in the token client that traded it, so the next renewal, or the next CONNECT's own
   *  trade, takes another rather than be answered that one again. */
  drop(): void;
  /** The token in hand's generation (`BrokerNatsCredential.tokenGeneration`). */
  tokenGeneration(): number;
  /** The session the token in hand was traded for; undefined where none is held. */
  tokenSession(): string | undefined;
}

/**
 * A new count of a NATS server's refusals of a broker credential's live token in hand. A
 * credential builds its own once and owns it (`BrokerNatsCredential.refused`), so its keeper
 * (`keepNatsCredential`) and every dial that opens its connection (`connectNats`, pass after pass)
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
 * share it; a stand-in credential in a test builds its own the same way. `refused(error)` reads
 * nats.js's error for one refusal, and answers undefined where it is no refusal of the credential
 * (`Authorization Violation`, `User Authentication Expired`) or none of the live token in hand: a
 * refusal of a token that lapsed, or of one the connection is about to move off, is the renewal's
 * to cure. Refusals are counted per token (`tokenGeneration`), so a refusal of one token and a
 * refusal of the next are no two refusals of either. At a token's second refusal it drops that
 * token (`token.drop`: here and in the token client that traded it), so a revoked token is not
 * presented again until it lapses; the caller has another traded. It drops one token per session
 * until `reset`, which the credential calls when a connection is admitted
 * (`BrokerNatsCredential.admitted`): an auth service that is away refuses every token whatever it
 * is, and costs each session one trade for the outage, however many dials and passes it refuses,
 * never one every second refusal.
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
 * share it; a stand-in credential in a test builds its own the same way. `refused(code)` reads
 * one refusal's nats.js code, and answers undefined where it is no refusal of the credential
 * (`AUTHORIZATION_VIOLATION`, `AUTHENTICATION_EXPIRED`) or none of the live token in hand: a
 * refusal of a token that lapsed, or of one the connection is about to move off, is the renewal's
 * to cure. Refusals are counted per token (`tokenGeneration`), so a refusal of one token and a
 * refusal of the next are no two refusals of either. At a token's second refusal it drops that
 * token (`token.drop`: here and in the token client that traded it), so a revoked token is not
 * presented again until it lapses; the caller has another traded. It drops one token per session
 * until `reset`, which the credential calls when a connection is admitted
 * (`BrokerNatsCredential.admitted`): an auth service that is away refuses every token whatever it
 * is, and costs each session one trade for the outage, however many dials and passes it refuses,
 * never one every second refusal.
=======
 * share it; a stand-in credential in a test builds its own the same way. `refused(code)` reads
 * one refusal's nats.js code, and answers undefined where it is no refusal of the credential
 * (`AUTHORIZATION_VIOLATION`) or none of the live token in hand: a refusal of a token that lapsed,
 * or of one the connection is about to move off, is the renewal's to cure. Refusals are counted
 * per token (`tokenGeneration`), so a refusal of one token and a refusal of the next are no two
 * refusals of either. At a token's second refusal it drops that token (`token.drop`: here and in
 * the token client that traded it), so a revoked token is not presented again until it lapses;
 * the caller has another traded. It drops one token per session until `reset`, which the
 * credential calls when a connection is admitted (`BrokerNatsCredential.admitted`): an auth
 * service that is away refuses every token whatever it is, and costs each session one trade for
 * the outage, however many dials and passes it refuses, never one every second refusal.
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
 */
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
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
      const refusal = natsRefusal(error);
      const counts = refusal !== undefined && REFUSALS_OF_THE_CREDENTIAL[refusal] === true;
      if (!counts || !live || token.needsReconnect()) return undefined;
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
      if (!REFUSED_CODES.has(code) || !live || token.needsReconnect()) return undefined;
=======
      if (code !== REFUSED_CODE || !live || token.needsReconnect()) return undefined;
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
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

/**
 * A warning given once, then again only every `WARN_AGAIN_MS` while its cause lasts, until
 * `reset`. With `newTextAtOnce`, a text other than the last one warned is warned at once, and only
 * a repeat of that same text waits out the half hour. Only the keeper's warning of a refusal no
 * trade cures sets it: each such refusal's text is fixed and names its cure, and one cure can bring
 * another (an ended device login's command writes a new key, which this process then refuses as
 * replaced), which must not wait behind the first. The other warners leave it unset, since a
 * transient failure's text changes at every retry (its counts and its seconds), and comparing it
 * would warn at every retry.
 */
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

/** How long after `now` the keeper renews a token that lapses at `expiry` and was in hand by
 *  `landed`: the token client's own renewal moment as of `landed` (`renewalAt`, half of what the
 *  token had left), which comes no sooner than that client trades again, so the renewal lands a
 *  new token rather than the one in hand; at once for a token already lapsed. */
function renewDelay(expiry: number, landed: number, now: number): number {
  return Math.max(0, renewalAt(expiry, landed) - now);
}

/**
 * Holds `connection` to a token the auth service still admits: ahead of each token's expiry it
 * renews `credential` and, when that lands a new token, reconnects, so no CONNECT presents a
 * lapsed token, neither the keeper's reconnect nor the one after the server closes the connection
 * at its user's expiry. A renewal that fails, or lands no new token (the token client keeps the
 * token in hand through a transient exchange failure), is retried at 2 s doubling to a minute, no
 * more than half of what is left of the token in hand apart while it is live (`RETRY_LEAST_MS`), and
 * `warn` is told once, naming why, and again every 30 minutes while it lasts; the token is never
 * named. The connection keeps reconnecting on its own meanwhile (`ignoreAuthErrorAbort`), and the
 * authenticator starts a trade of its own at each CONNECT it cannot sign, so the first live token
 * admits it again. A renewal refused in a way no trade cures (`isFinalRefusal`) is warned of on a
 * cadence of its own, so a transient failure warned of just before does not hold its cure back,
 * and a refusal whose text differs from the last one it warned of, the next cure after one already
 * carried out, is warned of at once; its warning says that no renewal cures it and that, once the
 * token in hand lapses, the server refuses each redial while the refusal lasts, rather than that
 * the connection reconnects once a token is live. Such a renewal keeps the same retry schedule,
 * which the token client answers as its own back-off allows (`token-client.ts`).
 *
 * It reads the connection's status too. A server that refuses the live token in hand
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
 * (`Authorization Violation`, `User Authentication Expired`) is told to `warn` at once, naming the
 * refusal, and again every 30 minutes until the connection is back: the auth service is away, or the
 * token was revoked. At a token's second refusal the keeper drops that token, here and in the
 * token client, and trades for another at once, so a revoked token is not presented again until
 * it lapses. Refusals are counted per token (`tokenGeneration`), and a drop is made once per
 * session until the connection is back (`tokenSession`): after a switch, the new session's
 * revoked token is dropped in its turn, and an auth service that is away, which refuses every
 * token whatever it is while nats.js redials (`brokerRedialDelays`), costs each session one trade
 * for the outage, never one every second refusal. A refusal of a token that lapsed, or of one the
 * connection is about to move off, is the renewal's to cure.
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
 * (`AUTHORIZATION_VIOLATION`, `AUTHENTICATION_EXPIRED`) is told to `warn` at once, naming the
 * code, and again every 30 minutes until the connection is back: the auth service is away, or the
 * token was revoked. At a token's second refusal the keeper drops that token, here and in the
 * token client, and trades for another at once, so a revoked token is not presented again until
 * it lapses. Refusals are counted per token (`tokenGeneration`), and a drop is made once per
 * session until the connection is back (`tokenSession`): after a switch, the new session's
 * revoked token is dropped in its turn, and an auth service that is away, which refuses every
 * token whatever it is while nats.js redials (`brokerRedialDelays`), costs each session one trade
 * for the outage, never one every second refusal. A refusal of a token that lapsed, or of one the
 * connection is about to move off, is the renewal's to cure.
=======
 * (`AUTHORIZATION_VIOLATION`) is told to `warn` at once, naming the code, and again every 30
 * minutes until the connection is back: the auth service is away, or the token was revoked. At a
 * token's second refusal the keeper drops that token, here and in the token client, and trades
 * for another at once, so a revoked token is not presented again until it lapses. Refusals are
 * counted per token (`tokenGeneration`), and a drop is made once per session until the connection
 * is back (`tokenSession`): after a switch, the new session's revoked token is dropped in its
 * turn, and an auth service that is away, which refuses every token whatever it is while nats.js
 * redials (`brokerRedialDelays`), costs each session one trade for the outage, never one every
 * second refusal. A refusal of a token that lapsed, or of one the connection is about to move off,
 * is the renewal's to cure.
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
 *
 * Returns the function that stops it, its status reader included; the connection closing stops
 * it too. A stopped keeper warns of nothing and renews nothing more, also where a renewal in
 * flight at the stop fails after it.
 */
export function keepNatsCredential(
  connection: Pick<NatsConnection, "reconnect" | "isClosed" | "closed" | "status">,
  credential: BrokerNatsCredential,
  warn: (text: string) => void
): () => void {
  let stopped = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let retries = 0;
  // A renewal in flight, and whether a drop asked for another the moment it ends.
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
        `the NATS connection's broker token ${why}; no renewal cures it, so once the token in hand lapses the NATS server refuses each redial of the connection while the refusal lasts`
      ),
    { newTextAtOnce: true }
  );
  const refusal = warnedEvery(warn);
  // nats.js's status() is a QueuedIterator, which has a stop() its declared type leaves out.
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
  /** How long until the token in hand is renewed: the token client's own renewal moment for it
   *  where the credential knows it (`renewsAt`), so a keeper that attached after the token landed
   *  renews when the client does; else half of what was left of it when it was in hand by
   *  `landed`. */
  const untilRenewal = (landed: number): number => {
    const due = credential.renewsAt?.();
    if (due !== undefined) return Math.max(0, due.getTime() - Date.now());
    return renewDelay(credential.expiresAt().getTime(), landed, Date.now());
  };
  // The token the keeper last scheduled a renewal for. A renewal lands a new token where the token
  // in hand is another by then, whoever took it: the keeper's own renewal, or the authenticator
  // taking the token client's live token at a CONNECT after the one in hand lapsed.
  let scheduledFor = {
    expiry: credential.expiresAt().getTime(),
    generation: credential.tokenGeneration(),
  };
  const sameToken = (): boolean =>
    credential.expiresAt().getTime() === scheduledFor.expiry &&
    credential.tokenGeneration() === scheduledFor.generation;
  const renew = async () => {
    // When the renewed token was in hand, before a reconnect that may take a while: the next
    // renewal is reckoned from it where the token client's own moment is not known.
    let landed = Date.now();
    try {
      // Bounded as `ready` is: the token client waits out a missing registration for as long as
      // its caller does, and the keeper's next tick is its own retry.
      await credential.renew(AbortSignal.timeout(TRADE_DEADLINE_MS));
      landed = Date.now();
      if (stopped) return;
      if (credential.needsReconnect()) await connection.reconnect();
    } catch (error) {
      // A keeper stopped while its renewal was in flight warns nothing and arms nothing, as its
      // status reader does: its session stops or its connection closed, and neither renews again.
      if (stopped) return;
      // The host moved to another session meanwhile: that session's renewal is the one that
      // counts, so the keeper renews again at once, for it, and has nothing to warn of.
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
      // The token client answered the token in hand: its trade failed in a way it keeps the
      // token through (a broker that is away, a busy one), so try again before it lapses.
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
      if (status.type === "reconnect") {
        credential.admitted();
        refusal.reset();
        continue;
      }
      if (status.type !== "error") continue;
      const counted = credential.refused(status.error);
      if (counted === undefined) continue;
      refusal.warn(
        `the NATS server refused the connection's live broker token (${natsRefusal(status.error)}): the auth service is away, or the token was revoked; the connection keeps redialling, and ${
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

/** How long a session switch waits for its connection to come back as the new session, once its
 *  token is in hand, at most. */
const FOLLOW_RECONNECT_MS = 8_000;

/** The most a session switch's follow takes, its default bound: the trade's `TRADE_DEADLINE_MS`,
 *  then `FOLLOW_RECONNECT_MS` for the connection to come back: in a pass of 30 s, the floor of
 *  the pass's deadline (`ENVOY_PASS_DEADLINE_MS`), 2 s are left. */
export const FOLLOW_DEADLINE_MS = TRADE_DEADLINE_MS + FOLLOW_RECONNECT_MS;

function seconds(ms: number): number {
  return Math.round(ms / 100) / 10;
}

/**
 * Moves `connection` to the token of the session `credential`'s name reads now — the session a
 * host switched to — and returns once the connection has come back admitted with it. A caller
 * subscribes the new session's subjects only after this returns: until then the connection is
 * still the user the old session's token was admitted as, the auth service granted that user none
 * of the new session's subjects, and the server refuses a subscribe to one, which nats.js answers
 * by closing the subscription. Nothing happens where the token in hand is the one the connection
 * presented. A reconnect counts only once the CONNECT it made presented the token in hand, so one
 * that began before the move does not end it; and since nats.js's `reconnect()` does nothing while
 * the connection is redialling, a redial that comes back with the old token is followed by another
 * reconnect, which presents the new one. The new session's trade waits for ready
 * (`TokenCallOptions`), since a switch has nothing to do until it holds that token, through every
 * failure the token client's retry loop trades again on: a first trade's 503 is ridden out.
 *
 * The whole follow takes at most `boundMs`, `FOLLOW_DEADLINE_MS` by default, so a caller inside a
 * pass whose deadline is shorter bounds it by that pass: the trade waits all of it but the
 * connection's share, `FOLLOW_RECONNECT_MS` or half the bound where that is less (at the default,
 * `TRADE_DEADLINE_MS`), and the connection has what is left, at most `FOLLOW_RECONNECT_MS`.
 * Throws, naming the trade's last failure, where the token does not come within the trade's
 * share, where the connection does not come back within what is left, or where the connection
 * closes first. The status reader it opens is stopped on every way out: nats.js keeps a reader
 * registered until it is stopped, whatever becomes of the connection.
 */
export async function followNatsCredential(
  connection: Pick<NatsConnection, "reconnect" | "status" | "closed">,
  credential: BrokerNatsCredential,
  boundMs: number = FOLLOW_DEADLINE_MS
): Promise<void> {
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
  // nats.js's status() is a QueuedIterator, which has a stop() its declared type leaves out.
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  const back = (async () => {
    for await (const status of statuses) {
      if (status.type !== "reconnect") continue;
      if (!credential.needsReconnect()) return;
      // Back as the old session: a redial that was in flight when the move asked for one.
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
