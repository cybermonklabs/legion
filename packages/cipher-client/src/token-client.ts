// packages/cipher-client/src/token-client.ts
//
// This repository's TypeScript client of the secrets broker's RFC 8693 token exchange: a machine
// trades the platform identity it already holds for one of the broker's access tokens, which
// Dispatch and the Envoy listener read back at the broker's introspection route. The Go client of
// `packages/envoy/internal/cipherclient` is its other half, and the two are held to one wire by
// the corpus in that package's `testdata/wire.json`, which both suites replay.
//
// What the exchange is: the caller presents the subject token its platform already gives it (a
// `TokenSource`), proves a key of its own with a DPoP proof (RFC 9449), and is answered an access
// token bound to that key. The answer carries no refresh token at all — the grant issues none —
// so a renewal is a fresh subject token traded again, which is why a source is read at every
// trade rather than once.
//
// What it refuses to do: hand out a token it could not renew. `token()` answers the token in hand
// while that token is live and the broker is merely unreachable, busy (a 408 or its 429),
// refusing this moment's proof (`invalid_dpop_proof`, `use_dpop_nonce`), refusing a person
// Dispatch holds until they sign in again (`membership_held`), or holding no registration for
// this pod's session yet (`pod_session_not_registered:`), or the source of the identity could not
// be read this once.
// With nothing live in hand, a caller that fails fast (the default) is told the
// retry loop's last failure at once, and one that waits for ready, or for a missing registration,
// waits until a token lands or its own signal ends; it is then told what the last trade came to,
// or that the trade still out has not answered (`TradeUnansweredError`). It throws once the token
// in hand has run out, once the client is closed (`TokenClientClosedError`), or once the identity
// has been refused in a way no retry can cure (`isFinalRefusal`): by the broker, or by the issuer
// that no longer honours a person's sign-in. So a caller that writes only with what `token()`
// gave it never writes with no identity, nor with one that has been ended.
//
// When it waits: the broker answers a trade 503 with `Retry-After` when it could not check the
// identity's token because the discovery document or the key set of that token's issuer could not
// be read, and the token may well be sound once that wait has passed. The client keeps the moment
// the wait ends, read as at most a minute on (`MAX_RETRY_AFTER_MS`), and sends no trade before
// it: the retry loop waits the larger of its own step and that wait, and `proxyPlaceholder` waits
// for it until its signal ends, or for two minutes in all where it is given none
// (`PLACEHOLDER_CALL_BOUND_MS`). The Go client keeps the same rule.

import { holdSecret, holdUrlUserinfo, scrub } from "@legion/contracts/held-secrets";
import { isHttpUrl, urlForText } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import {
  allowInsecureRequests,
  Configuration,
  type CustomFetchOptions,
  customFetch,
  genericGrantRequest,
  None,
  type TokenEndpointResponse,
} from "openid-client";
import {
  BROKER_URL_SETTING,
  brokerRefusal,
  type DpopNonce,
  type SendProgress,
  sendWithProof,
} from "./broker-request";
import type { DpopKey } from "./dpop";
import { messageOf } from "./error-text";
import type { SubjectToken, TokenSource } from "./source";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  isFinalRefusal,
  LockHeldError,
  RegistrationPendingError,
  TokenClientClosedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "./token-errors";
import {
  ACTOR_TOKEN_TYPE_MACHINE,
  EXCHANGE_CLIENT_ID,
  FORM_APPROVE,
  FORM_AS_OF,
  FORM_LAUNCHER_CREDENTIAL,
  FORM_LAUNCHER_CREDENTIAL_DECLINED,
  FORM_PROJECTS,
  FORM_REQUESTED_TOKEN_TYPE,
  FORM_SCOPE,
  FORM_SESSION,
  GRANT_TYPE_TOKEN_EXCHANGE,
  HEADER_DPOP_HOLDER,
  PLACEHOLDER_PREFIX,
  SCOPE_READ,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  TOKEN_PATH,
  TOKEN_TYPE_DPOP,
  TOKEN_TYPE_NOT_APPLICABLE,
  TOKEN_TYPE_PROXY_PLACEHOLDER,
} from "./wire";

/**
 * When a token that lands at `now` and lapses at `expiresAt` is traded again: once half of what it
 * has left has passed, and at once for a token already past its expiry. Half its life, rather than
 * a few minutes ahead of its expiry, leaves the retry loop as long to renew it as the token has
 * lived, so a machine that cannot get a trade out for minutes (a name lookup that stalls, a network
 * that is away) still renews before the token in hand lapses, where the outage leaves a retry's
 * wait and a trade of the token's life (`#retried` states that bound); and a short token, one the broker or a
 * subject near its own end makes short, is traded again no sooner than half its life after it
 * landed, never at every call. The Go client renews by the same rule (`renewalAt`,
 * packages/envoy/internal/cipherclient/brokerclient.go), and `testdata/renewal.json` holds both.
 */
export function renewalAt(expiresAt: number, now: number): number {
  const left = expiresAt - now;
  return left <= 0 ? now : now + left / 2;
}

/**
 * The least life a read trade asks its subject token for, beside {@link EXPIRES_IN_STEP_MS}: the
 * broker ends a read token no later than its subject, so a read token traded from a subject near
 * its end lands short, and each renewal at its half life would leave the next one less of that
 * subject. A device login asked for it refreshes first, and caps the ask
 * (`DeviceLoginIdentity.spend` says at what, and why).
 */
export const READ_LEAST_LIFE_MS = 5 * 60_000;

/** The broker writes `expires_in` in whole seconds, truncated, so a read token's computed expiry
 *  can fall up to this much before that of the access token it was traded from. */
export const EXPIRES_IN_STEP_MS = 1_000;

/** One of the broker's access tokens as this client holds it. These members are the whole
 *  of what a client reads out of an answer, as `testdata/wire.json`'s `expect.token` names them. */
export interface BrokerToken {
  /** The token itself, presented as `Authorization: DPoP <token>` beside a proof of the key it is
   *  bound to. */
  readonly accessToken: string;
  /** The answer's `token_type`, `DPoP` for every token this grant mints. */
  readonly tokenType: string;
  /** When the token lapses, from the answer's `expires_in`. */
  readonly expiresAt: Date;
  /** The launcher credential the trade minted for this machine or sign-in, under which sessions
   *  of this machine enrol; empty where the answer carries none. */
  readonly credentialId: string;
  /** When that credential lapses, null where the answer carries none. */
  readonly credentialExpiresAt: Date | null;
  /** The space-separated OAuth scope the broker granted, empty if it granted none. */
  readonly scope: string;
  /** The box sign-in's approve request, or null if the answer carries none. */
  readonly approveRequest: {
    readonly state: string;
    readonly code?: string;
    readonly expiresAt?: string;
    readonly verificationUri?: string;
  } | null;
}

/**
 * A placeholder of Cipher's proxy, as a placeholder trade answers it (`proxyPlaceholder`): the
 * string a request carries where a token would be, which the broker's proxy swaps a token of its
 * own in for on each request its rule allows, and how the session reaches the proxy: its URL,
 * password, the certificate its hosts' certificates are signed by, and each name behind
 * it with the hosts it may reach. Each name's value is the placeholder. The answer's grant id and
 * lifetime are checked and not kept: a caller asks for a placeholder at the moment it sends the
 * one request it is for.
 */
export interface ProxyPlaceholder {
  readonly placeholder: string;
  readonly proxyPassword: string;
  readonly proxyUrl: string;
  readonly caCertificate: string;
  readonly names: Readonly<Record<string, { readonly hosts: readonly string[] }>>;
}
/** The first wait before trading again after a trade the broker did not answer, answered with a
 *  5xx, a 408 or a 429, a DPoP refusal or a 4xx naming no OAuth error, or that failed before it
 *  reached the broker, doubling to {@link RETRY_MAX_WAIT_MS} until a trade lands: the Go client's
 *  `defaultRetryWait` and `maxRetryWait` (packages/envoy/internal/cipherclient/brokerclient.go). */
export const RETRY_FIRST_WAIT_MS = 15_000;
export const RETRY_MAX_WAIT_MS = 5 * 60_000;

/** The shortest wait the retry loop makes while a live token is in hand, where half of what is
 *  left of that token is less (`#retried`): a broker that refuses at once is asked again at most
 *  once a second in the token's last seconds, not in a loop. */
export const LIVE_RETRY_LEAST_MS = 1_000;

/** The first wait before trading again on a pod session the broker holds no registration for
 *  yet, doubling to {@link PENDING_MAX_WAIT_MS}. Shorter than the other schedule: a registration
 *  usually lands within seconds, and no caller cuts a wait short, so the cap is the longest wait
 *  between a pending refusal and the next trade. That trade has its own {@link TRADE_ATTEMPT_MS},
 *  and a failure of another class that comes between moves the loop to the other schedule. */
export const PENDING_FIRST_WAIT_MS = 2_000;
export const PENDING_MAX_WAIT_MS = 30_000;

/** How often the loop says again that the broker holds no registration for its session, after
 *  saying so at the first such refusal: the Go client's `unregisteredLogEvery`. */
const UNREGISTERED_LOG_EVERY_MS = 30 * 60_000;

/** The most one trade may take, from the subject token's read to the broker's answer, before it
 *  is a trade the broker did not answer: the Go client's `callTimeout`
 *  (packages/envoy/internal/cipherclient/environment.go). */
export const DEFAULT_TRADE_ATTEMPT_MS = 30_000;

/** Tests only: the variable that names a shorter trade attempt than
 *  {@link DEFAULT_TRADE_ATTEMPT_MS}, taken only as whole ms written in digits, from 1 to that
 *  default; unset, or any other value, the attempt is the default. A device login's request
 *  bound, its lock's staleness and heartbeat and its access margin are fractions or multiples of
 *  the attempt and shorten with it, so a process that runs a device-login trade to its bound
 *  (claude-envoy's open-asks hook rows) takes the same path in a fraction of the time. */
export const TRADE_ATTEMPT_VARIABLE = "AGENT_SECRETS_TRADE_ATTEMPT_MS";

/** The trade attempt of this process: what {@link TRADE_ATTEMPT_VARIABLE} names, else
 *  {@link DEFAULT_TRADE_ATTEMPT_MS}. */
export const TRADE_ATTEMPT_MS = tradeAttemptMs(process.env);

/** The trade attempt `env` names (`TRADE_ATTEMPT_VARIABLE`). */
function tradeAttemptMs(env: Readonly<Record<string, string | undefined>>): number {
  const text = env[TRADE_ATTEMPT_VARIABLE] ?? "";
  const ms = /^[1-9]\d*$/.test(text) ? Number(text) : Number.NaN;
  return ms <= DEFAULT_TRADE_ATTEMPT_MS ? ms : DEFAULT_TRADE_ATTEMPT_MS;
}

/**
 * How long before a trade it has scheduled the client opens the connections that trade makes
 * (`#warm`): the broker's, through `fetch.preconnect`, and its identity source's where the source
 * has a warm-up (`TokenSource.warm`), which only a person's sign-in has, for its issuer or token
 * endpoint. The other sources open nothing ahead: a pod's projected token is a file, the metadata
 * server's identity goes through its own agent, and the pool identity's and the GitHub Actions
 * identity's reads have no warm-up. Bun looks a host's name up, connects and shakes hands there,
 * and keeps the connection idle in its pool for up to five minutes (unless the server closes it
 * first), where the trade's request finds it with no lookup of its own. Shorter than Bun's 30 s
 * cache of a lookup, so a trade that finds no pooled connection still finds the name looked up, or
 * its lookup under way, rather than starting one of its own; on a machine whose lookups stall,
 * that moves up to 20 s of the stall out of the trade's own attempt. Where the environment names
 * a proxy for the broker, `fetch.preconnect` opens nothing ahead: Bun skips an origin it would
 * proxy. A fetch that proxies each request itself and keeps Bun's `preconnect`, as omp's
 * `PI_PROXY` wrapper does, opens a direct connection to the broker that the trade, sent through
 * the proxy, never uses: a lookup and a connection spent, and no request sent on it.
 */
export const WARM_LEAD_MS = 20_000;

/** How long one {@link BrokerTokenClient.proxyPlaceholder} given no signal waits out the
 *  broker's 503s before it answers the outage, so a caller that set no deadline of its own still
 *  learns of an outage within it: the Go client's `callBound`. */
const PLACEHOLDER_CALL_BOUND_MS = 2 * 60_000;

/** Waits `ms`, or less when `signal` aborts first: the default of
 *  {@link BrokerTokenClientOptions.sleep}, of the device login's poll and of its lock's wait.
 *  `holdsProcess` says whether its timer holds the process open. The retry loop's does not: the
 *  wait runs behind the calls that need it, and a `dispatch` command that is done exits rather
 *  than waiting out a retry nobody awaits. A wait its caller awaits to go on (a poll of a code, a
 *  lock another process holds) does, or the process would exit printing nothing of why. */
export function sleep(ms: number, signal?: AbortSignal, holdsProcess = false): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  if (signal?.aborted) {
    resolve();
    return promise;
  }
  const done = (): void => {
    clearTimeout(timer);
    signal?.removeEventListener("abort", done);
    resolve();
  };
  const timer = setTimeout(done, ms);
  if (!holdsProcess) timer.unref();
  signal?.addEventListener("abort", done, { once: true });
  return promise;
}

/**
 * A failed trade of the retry loop that a later trade may cure, by its class, with the text that
 * says what it was (`#failure`): `pending`, a pod session the broker holds no registration for
 * yet; `busy`, an outage the broker or a proxy answered with an OAuth error (a 408 or a 429), a
 * DPoP refusal or a person Dispatch holds (`membership_held`, which the person's next Dispatch
 * sign-in ends); `unanswered`, a request the broker did not answer within the attempt's time, no
 * connection, a 5xx, a 4xx naming no OAuth error, or an answer that is not this grant's; `unsent`,
 * a trade that failed or ran out of time before its request left this machine, its identity's
 * source unreadable this once, or still reading it, or the request still on its way out.
 */
type Retried =
  | { readonly kind: "pending"; readonly said: string; readonly refusal: BrokerRefusedError }
  | { readonly kind: "busy" | "unanswered" | "unsent"; readonly said: string };

/**
 * How far the retry loop's trade under way has got, read when its time runs out or a caller stops
 * waiting for it, so neither is told the broker did not answer a request that never left this
 * machine: `identity`, still reading the identity it trades (for a person, renewing the sign-in at
 * its issuer); `unsent`, its request to the broker being signed, or handed to `fetch` and not yet
 * sending, the broker's name still resolving, the connection still opening or the request's headers
 * still being written; `sent`, the runtime began reading the request's body at `sentAt` and no
 * answer's status and headers have come back (`requestInit`, `broker-request.ts`, says how that is
 * seen); `answered`, the answer's status and headers come back and the answer still being read.
 * Each send (`SendProgress`), a send again for a nonce too, starts again from `unsent`.
 * `startedAt` is when the trade's attempt began.
 */
interface TradeProgress {
  stage: "identity" | "unsent" | "sent" | "answered";
  readonly startedAt: number;
  sentAt: number;
}

/** One caller waiting on a client's retry loop: how to tell it the loop's answer, and whether it
 *  waits through the loop's retries or is told the first failure ({@link TokenCallOptions}). */
interface Waiter {
  readonly waitForReady: boolean;
  readonly resolve: (token: BrokerToken) => void;
  readonly reject: (error: unknown) => void;
}

/** How a caller of {@link BrokerTokenClient.token} waits. */
export interface TokenCallOptions {
  /**
   * Whether the caller waits through the retry loop's retries, as gRPC's wait-for-ready call
   * does, until a token lands, a refusal no trade cures ends the loop, or its signal ends. A
   * caller that does not (the default, gRPC's fail-fast call) is told at once, with
   * {@link TradeRetryingError}, when the loop's last trade failed in a way it trades again on and
   * no live token is in hand. Either kind waits within its signal for a pod session the broker
   * holds no registration for yet.
   */
  readonly waitForReady?: boolean | undefined;
}

/** One client: the broker it trades at, the identity it trades, and the key it proves. */
export interface BrokerTokenClientOptions {
  /** The broker's base URL, with or without a trailing slash. */
  readonly brokerUrl: string;
  /** The DPoP key this client proves — one this process made, or a person's box key — whose
   *  public half alone reaches the broker. */
  readonly key: DpopKey;
  /** The identity being traded. */
  readonly subject: TokenSource;
  /** The machine a person signed in on, presented as the actor token beside their own Google
   *  identity token. Absent for every trade a machine makes for itself. */
  readonly actor?: TokenSource | undefined;
  /** The session name the minted token carries, which an entry that fixes one refuses to be
   *  told and an entry that fixes none requires. */
  readonly session?: string | undefined;
  /**
   * The projects the minted token names ({@link FORM_PROJECTS}), sorted and each once, as
   * `tradeProjects` reads them from `AGENT_SECRETS_PROJECTS` (./environment.ts). Only a trade
   * that acts as its person passes them — a person's sign-in — and the broker names only projects
   * that person may see. A machine trading for itself passes none: its entry decides its project,
   * and the broker refuses one it is told. Empty or absent sends no parameter at all.
   */
  readonly projects?: readonly string[] | undefined;
  /**
   * Whether this trade wants the launcher credential its identity holds minted or moved onto
   * the key it proved ({@link FORM_LAUNCHER_CREDENTIAL}); true by default, as an absent
   * parameter is on the wire.
   *
   * A machine's own client passes `false` (`brokerTokenClient`, ./environment.ts): the
   * TypeScript clients want a Dispatch access token and nothing else, and none of them reads
   * `credentialId`. Each trade that asks writes a `launcher_credentials` row keyed by the
   * machine and the key it proved and a `launcher_credential.token_login` audit row, and this
   * client proves a key of one process, or a pod role's own agent-secrets key, so asking would
   * put a row on an operator's machine-logins list for every `dispatch` call, every hook run and
   * every session of a long-lived process — rows nothing removes.
   *
   * A person's client leaves it unset, because the broker refuses a person's trade that declines
   * with `400 invalid_request` (`personDeclinesNothing`,
   * `packages/envoy/internal/cipher/oauth/exchange.go`): a sign-in holds its credential, and the
   * revoke of the sign-in ends every token minted under it. So each person's trade writes one
   * `launcher_credential.token_login` audit row, which the broker writes for every one of them.
   */
  readonly launcherCredential?: boolean | undefined;
  /**
   * The scope this trade asks for ({@link FORM_SCOPE}): `read` (`SCOPE_READ`) narrows the minted
   * token to reading, on the identity the same trade would have had. Empty or absent asks for
   * none and sends no parameter, which is the token every trade got before the parameter.
   */
  readonly scope?: string | undefined;
  /** The cut a read trade asks for ({@link FORM_AS_OF}): an RFC 3339 time, sent as written. Empty
   *  or absent sends no parameter. The broker refuses a cut beside any scope but `read`. */
  readonly asOf?: string | undefined;
  /** Sends `approve=true` on a trade that opens a box sign-in's approve request. */
  readonly approveRequest?: boolean;
  /**
   * The key the minted token is bound to, where it is not {@link key}: a read trade whose proof
   * key holds a launcher credential, as a person's box key and a device login's key do, sends a
   * second proof of the same request signed with this key ({@link HEADER_DPOP_HOLDER}), and the
   * broker binds the token to it. {@link BrokerTokenClient.key} is then this key, so every proof
   * presented beside the token is signed with it, and {@link key} signs the trade alone.
   */
  readonly holderKey?: DpopKey | undefined;
  /** `Date.now` unless a test replaces it. */
  readonly now?: (() => number) | undefined;
  /** How long one trade may take, the subject token's read and the broker's answer together,
   *  before it is a trade the broker did not answer: {@link TRADE_ATTEMPT_MS} unless a test
   *  replaces it. */
  readonly attemptMs?: number | undefined;
  /** Waits `ms` before the retry loop's next trade, returning early when `signal` aborts (the
   *  client's {@link BrokerTokenClient.close}), and before a placeholder trade's next try after a
   *  503 asked for a wait (`holdsProcess`: its caller awaits it), returning early at the call's
   *  own signal; a timer unless a test replaces it. */
  readonly sleep?:
    | ((ms: number, signal?: AbortSignal, holdsProcess?: boolean) => Promise<void>)
    | undefined;
  /** A number in [0, 1) for each wait's jitter; `Math.random` unless a test replaces it. */
  readonly random?: (() => number) | undefined;
  /** Where the retry loop says, at each wait, what its last trade came to and when it trades
   *  again; `console.warn` of the line scrubbed of every held secret
   *  (`@legion/contracts/held-secrets`) unless a caller replaces it. */
  readonly log?: ((line: string) => void) | undefined;
  /** The fetch every call goes through; the global one by default. The DPoP proof is signed
   *  around it, so a caller passing its own keeps whatever that one does. Its `preconnect`, Bun's
   *  `fetch.preconnect`, opens a trade's connection ahead of it where it has one
   *  ({@link WARM_LEAD_MS}). */
  readonly fetch?: typeof fetch | undefined;
}

/** The token a client holds, and when it trades again: {@link renewalAt} as of the moment the
 *  token landed, worked out once, so a token held to its half life is not halved again at every
 *  call. */
interface HeldToken {
  readonly token: BrokerToken;
  readonly renewsAt: number;
}

/** Trades this client's identity for the broker's access tokens and keeps one live. */
export class BrokerTokenClient {
  readonly #brokerUrl: string;
  readonly #key: DpopKey;
  readonly #holderKey: DpopKey | undefined;
  readonly #subject: TokenSource;
  readonly #actor: TokenSource | undefined;
  readonly #session: string;
  readonly #projects: readonly string[];
  readonly #launcherCredential: boolean;
  readonly #scope: string;
  readonly #asOf: string;
  readonly #approveRequest: boolean;
  readonly #now: () => number;
  readonly #attemptMs: number;
  readonly #sleep: (ms: number, signal?: AbortSignal, holdsProcess?: boolean) => Promise<void>;
  readonly #log: (line: string) => void;
  readonly #fetch: typeof fetch;
  readonly #random: () => number;
  /** The most recent `DPoP-Nonce` the broker sent, carried in every later proof. */
  readonly #nonce: DpopNonce = { value: "" };
  #held: HeldToken | null = null;
  /** The retry loop under way (`#run`), so the callers that need a token make one trade per slot
   *  of its schedule however many they are. It runs on no caller's signal: each caller stops
   *  waiting for it on its own (`#joined`). */
  #loop: Promise<BrokerToken> | null = null;
  /** The callers waiting on that loop, each told its answer once. A caller whose signal ends
   *  leaves this set, so the loop, which can trade for the session's life, holds nothing of a
   *  call that has its answer. */
  readonly #waiters = new Set<Waiter>();
  /** The loop's last failed trade a later trade may cure, since a token last landed; null where
   *  none has failed. */
  #last: Retried | null = null;
  /** When the first of those failures came, and how many trades have failed since. */
  #since: number | null = null;
  #failed = 0;
  /** When the loop last said the broker holds no registration for its session, since a token
   *  last landed; null where it has not said so. */
  #pendingSaid: number | null = null;
  /** The refusal that ended the last loop, answered again with no trade until `#nextAt`. */
  #refused: unknown = null;
  /** The earliest time the loop may trade again, and the next wait of each schedule. */
  #nextAt = 0;
  #pendingWait = PENDING_FIRST_WAIT_MS;
  #retryWait = RETRY_FIRST_WAIT_MS;
  /** The wait the broker's last 503 with a `Retry-After` asked for, whichever trade of this
   *  client it answered: no trade goes to the broker before `until`, and one that would is
   *  answered `error`, that 503, with nothing sent (`#gated`). The Go client's `outageGate`. */
  #outage: { readonly until: number; readonly error: BrokerTradeFailedError } | null = null;
  /** How far the loop's trade under way has got, null between trades. */
  #progress: TradeProgress | null = null;
  /** The timer that opens the next trade's connections ahead of it (`#warmAhead`). */
  #warmTimer: ReturnType<typeof setTimeout> | undefined;
  /** Ended by {@link close}, which stops the retry loop. */
  readonly #closed = new AbortController();

  constructor(options: BrokerTokenClientOptions) {
    const brokerUrl = withoutTrailingSlashes(options.brokerUrl.trim());
    if (brokerUrl === "") throw new Error("broker client: no broker URL");
    // Not quoted: a value that is no URL may be a token pasted where the URL goes.
    if (!isHttpUrl(brokerUrl))
      throw new Error("broker client: the broker URL is not an http or https URL");
    // Its user info held: Bun sends it as `Authorization: Basic` on the token request, which
    // carries no header of its own (`holdUrlUserinfo`).
    this.#brokerUrl = holdUrlUserinfo(brokerUrl);
    this.#key = options.key;
    this.#holderKey = options.holderKey;
    this.#subject = options.subject;
    this.#actor = options.actor;
    this.#session = options.session ?? "";
    this.#projects = [...(options.projects ?? [])];
    this.#launcherCredential = options.launcherCredential ?? true;
    this.#scope = options.scope ?? "";
    this.#asOf = options.asOf ?? "";
    this.#approveRequest = options.approveRequest === true;
    this.#now = options.now ?? Date.now;
    this.#attemptMs = options.attemptMs ?? TRADE_ATTEMPT_MS;
    this.#sleep = options.sleep ?? sleep;
    this.#log = options.log ?? ((line) => console.warn(scrub(line)));
    this.#fetch = options.fetch ?? fetch;
    this.#random = options.random ?? Math.random;
  }

  /** The key the tokens this client trades are bound to, whose public half the broker records:
   *  the holder key where the client has one, else the key its trades prove. Every proof a caller
   *  presents beside one of those tokens is signed with it. */
  get key(): DpopKey {
    return this.#holderKey ?? this.#key;
  }

  /** Names the identity traded, without naming a token. */
  describe(): string {
    return this.#subject.describe();
  }

  /** The token in hand while it is live, with no trade and no wait, else undefined: for a caller
   *  that cannot wait, such as a NATS connection's authenticator, which nats.js calls
   *  synchronously and which presents what another caller's renewal has landed rather than
   *  nothing. */
  inHand(): BrokerToken | undefined {
    const held = this.#held;
    return held !== null && this.#now() < held.token.expiresAt.getTime() ? held.token : undefined;
  }

  /** When this client trades again for `token`, as it reckoned that moment when `token` landed
   *  ({@link renewalAt}), where `token` is the one in hand; undefined otherwise. A caller that
   *  renews on a schedule of its own, such as a NATS connection's keeper, renews when the client
   *  does, however long after the landing it took the token. */
  renewalOf(token: BrokerToken): number | undefined {
    const held = this.#held;
    return held !== null && held.token === token ? held.renewsAt : undefined;
  }

  /**
   * A live access token: the one in hand until it is due for renewal ({@link renewalAt}), and
   * otherwise the answer of this client's one retry loop (`#run`), which trades until a token
   * lands or a refusal no trade cures ends it. A caller never starts a second loop and never cuts
   * the loop's wait short, so however many callers ask — a NATS connection's every reconnect,
   * each Dispatch request — the broker sees one trade per slot of the loop's schedule.
   *
   * - Once the token in hand is due, a caller waits for the loop's trade; once a trade of the loop
   *   has failed, a caller takes the token in hand at once while it is live, since a client that
   *   already holds an identity need not stop for a broker that is merely down or busy, and the
   *   loop trades again on its schedule.
   * - With no live token in hand, a fail-fast caller (the default) is told the loop's last
   *   failure at once where it was one the loop trades again on, other than a pod session not
   *   registered yet; a wait-for-ready caller waits on ({@link TokenCallOptions}).
   * - A 503 that asks for a wait (`Retry-After`, the broker's answer when it could not read the
   *   discovery document or the key set of the identity's issuer among them) is such a failure:
   *   the token in hand is answered at once while it is live, with no trade and no wait, and the
   *   loop trades no sooner than that wait allows (`#retried`). A caller that waits for ready
   *   waits as long as the loop does: no bound of the client's own ends that wait, only its
   *   signal.
   * - A refusal no trade cures ({@link isFinalRefusal}) ends the loop: it drops the token in hand
   *   and answers every caller with the refusal, and a caller arriving before the schedule's next
   *   slot is answered the same, with no trade.
   * - A caller whose `signal` ends first takes the token in hand where it is still live, and is
   *   otherwise told {@link RegistrationPendingError} where the last trade found the pod's session
   *   not registered yet, {@link TradeRetryingError} where it failed otherwise,
   *   {@link TradeUnansweredError} where no trade has ended yet but one is out, and the signal's
   *   own reason where no trade is out at all (`#stopped`). The loop goes on. A caller that passes
   *   no signal waits until a token lands, a refusal ends the loop or, failing fast, a trade
   *   fails.
   * - A closed client ({@link close}) answers a caller with nothing live in hand
   *   {@link TokenClientClosedError}, and trades no more.
   */
  async token(signal?: AbortSignal, options: TokenCallOptions = {}): Promise<BrokerToken> {
    const waitForReady = options.waitForReady === true;
    const now = this.#now();
    const held = this.#held;
    if (held !== null && now < held.renewsAt) return held.token;
    if (held !== null && now < held.token.expiresAt.getTime() && this.#last !== null) {
      return held.token;
    }
    // A closed client trades no more, and says so to a caller with nothing live in hand.
    const closed = this.#closed.signal;
    if (closed.aborted) throw closed.reason;
    const last = this.#last;
    // Only while a loop is trading again: a last failure no loop is retrying is no retry under way.
    if (!waitForReady && this.#loop !== null && last !== null && last.kind !== "pending") {
      throw new TradeRetryingError(last.said);
    }
    if (this.#loop === null) {
      if (this.#refused !== null && now < this.#nextAt) throw this.#refused;
      this.#refused = null;
      this.#start();
    }
    return await this.#joined(signal, waitForReady);
  }

  #tell(answer: (waiter: Waiter) => void, which: (waiter: Waiter) => boolean = () => true): void {
    const waiters = [...this.#waiters].filter(which);
    for (const waiter of waiters) this.#waiters.delete(waiter);
    for (const waiter of waiters) answer(waiter);
  }

  /** What a caller whose wait ended before the loop's answer is told: the loop's last failure,
   *  as {@link token} says; where no trade has ended yet, how far the trade still out has got
   *  (`TradeUnansweredError`, `#outstanding`), the caller's deadline being no answer about the
   *  trade; or `reason` where no trade is out at all. */
  #stopped(reason: unknown): unknown {
    const last = this.#last;
    if (last === null) {
      return this.#loop === null ? reason : new TradeUnansweredError(this.#outstanding());
    }
    return last.kind === "pending"
      ? new RegistrationPendingError(this.#session, last.refusal)
      : new TradeRetryingError(last.said);
  }

  /** How far the trade still out has got (`TradeProgress`), as a caller that stopped waiting for
   *  it is told: where it has not reached the broker, that it has not; where the runtime has begun
   *  to read its request's body, that no answer has come back; where the answer's headers are
   *  back, that its body is still being read. */
  #outstanding(): string {
    const who = this.describe();
    const progress = this.#progress;
    if (progress === null) return `the trade of ${who} has not reached the secrets broker yet`;
    switch (progress.stage) {
      case "identity":
        return `the trade of ${who} has not reached the secrets broker yet: this machine is still reading the identity to trade`;
      case "unsent":
        return `the trade of ${who} has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers`;
      case "sent":
        return `the trade of ${who} has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker ${((this.#now() - progress.sentAt) / 1000).toFixed(1)} s ago`;
      case "answered":
        return `the secrets broker has begun answering the trade of ${who}; this machine is still reading its answer`;
    }
  }

  /**
   * The loop's answer, or, when the caller's `signal` ends first, the token in hand where it is
   * still live (a caller whose token is due need not wait out a broker that is slow to
   * answer), else what `#stopped` says. The loop goes on either way; the caller leaves the
   * waiting set, so nothing of it stays behind.
   */
  #joined(signal: AbortSignal | undefined, waitForReady: boolean): Promise<BrokerToken> {
    const { promise, resolve, reject } = Promise.withResolvers<BrokerToken>();
    const stop = (): void => {
      this.#waiters.delete(waiter);
      const held = this.#held;
      if (held !== null && this.#now() < held.token.expiresAt.getTime()) resolve(held.token);
      else reject(this.#stopped(signal?.reason));
    };
    const waiter: Waiter = {
      waitForReady,
      resolve: (token) => {
        signal?.removeEventListener("abort", stop);
        resolve(token);
      },
      reject: (error) => {
        signal?.removeEventListener("abort", stop);
        reject(error);
      },
    };
    if (signal?.aborted) {
      stop();
      return promise;
    }
    this.#waiters.add(waiter);
    signal?.addEventListener("abort", stop, { once: true });
    return promise;
  }

  /** Stops the retry loop, for a caller done with this client: a caller still waiting on it, and
   *  any later caller with no live token in hand, is told the client is closed, and nothing is
   *  traded or warmed again. */
  close(): void {
    clearTimeout(this.#warmTimer);
    this.#closed.abort(new TokenClientClosedError());
  }

  /**
   * Starts the retry loop, and owns how it ends: whether `#run` lands a token, throws a refusal
   * no trade cures, or fails some other way, the loop is cleared and then every caller waiting
   * on it is told, once. A caller that joins after `#run` has ended and before this hears of it
   * is in the waiting set, so it is told too; one answered here that asks again starts the next
   * loop.
   */
  #start(): void {
    const loop = this.#run();
    this.#loop = loop;
    loop.then(
      (token) => {
        if (this.#loop === loop) this.#loop = null;
        this.#tell((waiter) => waiter.resolve(token));
      },
      (error: unknown) => {
        if (this.#loop === loop) this.#loop = null;
        this.#tell((waiter) => waiter.reject(error));
      }
    );
  }

  /**
   * Forgets the token in hand, so the next {@link token} trades afresh: for a caller a server has
   * told that the token it presented is no longer live, such as one the broker ended at a revoke
   * before it lapsed. Where the caller names that token (`accessToken`), a token in hand that is
   * another, one this client traded since, is kept: it is not the one the server refused, and
   * dropping it would cost a trade for nothing. A loop already under way is left alone, since the
   * token it brings back is a fresh one.
   */
  drop(accessToken?: string): void {
    if (accessToken !== undefined && this.#held?.token.accessToken !== accessToken) return;
    this.#held = null;
  }

  /** A wait of `ms` with equal jitter: between half of it and all of it, so clients that failed
   *  together do not trade again together. */
  #jittered(ms: number): number {
    return Math.round(ms / 2 + this.#random() * (ms / 2));
  }

  /** What is left at `now` of the wait the broker's last 503 with a `Retry-After` asked for
   *  (`#outage`), in milliseconds; 0 once it has passed, or where none asked for one. The Go
   *  client's `outageLeft`. */
  #outageLeft(now: number): number {
    const gate = this.#outage;
    return gate !== null && now < gate.until ? gate.until - now : 0;
  }

  /** Throws the 503 whose wait is still running (`#outageLeft`), so a trade that would go to the
   *  broker before that wait has passed sends nothing and reads no identity token for it. */
  #gated(): void {
    if (this.#outage !== null && this.#outageLeft(this.#now()) > 0) throw this.#outage.error;
  }

  /**
   * The retry loop: capped exponential backoff with jitter around a per-trade timeout, the shape
   * of gRPC's connection backoff (grpc/grpc, doc/connection-backoff.md), whose callers wait for
   * it within their own deadlines (gRPC's wait-for-ready), and of "Exponential Backoff And
   * Jitter" (Marc Brooker, AWS Architecture Blog, 2015). Each trade ends at
   * {@link TRADE_ATTEMPT_MS} where it has not been answered by then, named by how far it got
   * (`TradeProgress`). What a trade comes to (`#failure`):
   *
   * - a token: every caller is answered with it, and both schedules start over;
   * - a refusal no trade cures: the loop ends, answering every caller with it;
   * - a pod session the broker holds no registration for yet: traded again on its own schedule,
   *   {@link PENDING_FIRST_WAIT_MS} doubling to {@link PENDING_MAX_WAIT_MS};
   * - no answer, no connection, a 5xx, a 408 or a 429, a DPoP refusal, a 4xx naming no OAuth
   *   error, an answer that is not this grant's, or a trade that could not be made: traded again
   *   on the Go client's schedule, {@link RETRY_FIRST_WAIT_MS} doubling to
   *   {@link RETRY_MAX_WAIT_MS}.
   *
   * No trade goes before the wait a 503 asked for with `Retry-After` has passed, whichever trade
   * of this client the 503 answered: the loop waits the larger of its schedule's step and what is
   * left of that wait (`#retried`), and a trade that would go sooner sends nothing (`#gated`).
   * While the token in hand is live, no other wait is longer than half of what is left of it
   * (`#retried`). Each trade the loop schedules has its connections opened {@link WARM_LEAD_MS}
   * ahead of it (`#warmAhead`), as has the renewal of a token that lands.
   *
   * It says at each wait what the trade came to, naming the session, and when it trades again.
   * Only a token landing starts a schedule over: no caller arriving, and no trade failing
   * differently. The next trade's time is kept on the client, so a loop started after a refusal
   * ended the last one trades no sooner than the schedule allows.
   */
  async #run(): Promise<BrokerToken> {
    const closed = this.#closed.signal;
    while (true) {
      const delay = this.#nextAt - this.#now();
      if (closed.aborted) throw closed.reason;
      if (delay > 0) await this.#sleep(delay, closed);
      if (closed.aborted) throw closed.reason;
      const attempt = AbortSignal.timeout(this.#attemptMs);
      const progress: TradeProgress = { stage: "identity", startedAt: this.#now(), sentAt: 0 };
      this.#progress = progress;
      let token: BrokerToken;
      try {
        token = await this.#trade(AbortSignal.any([closed, attempt]), progress);
      } catch (error) {
        if (closed.aborted) throw closed.reason;
        if (this.#retried(error, attempt.aborted ? progress : null)) continue;
        throw error;
      } finally {
        this.#progress = null;
      }
      if (this.#pendingSaid !== null && this.#since !== null) {
        this.#log(
          `the secrets broker answered this pod's session ${this.#session} once it was registered, ${Math.round((this.#now() - this.#since) / 1000)} s and ${this.#failed} failed trades after the first`
        );
      }
      // Its renewal is worked out once, as it lands, as the Go client's `Run` works it out, and
      // its connections are opened ahead of it, at once for a token whose renewal is nearer than
      // the lead: a broker that closed the trade's own connection leaves nothing in the pool.
      const renewsAt = renewalAt(token.expiresAt.getTime(), this.#now());
      this.#held = { token, renewsAt };
      this.#warmAhead(renewsAt);
      this.#last = null;
      this.#since = null;
      this.#failed = 0;
      this.#pendingSaid = null;
      this.#nextAt = 0;
      this.#pendingWait = PENDING_FIRST_WAIT_MS;
      this.#retryWait = RETRY_FIRST_WAIT_MS;
      return token;
    }
  }

  /** Opens, {@link WARM_LEAD_MS} ahead of the trade due at `at`, the connections it makes
   *  (`#warm`), in place of any warm-up armed before; at once where that moment has passed. The
   *  timer holds no process open, as the retry loop's waits hold none. */
  #warmAhead(at: number): void {
    clearTimeout(this.#warmTimer);
    if (this.#closed.signal.aborted) return;
    const delay = at - WARM_LEAD_MS - this.#now();
    if (delay <= 0) {
      this.#warm();
      return;
    }
    this.#warmTimer = setTimeout(() => this.#warm(), delay);
    this.#warmTimer.unref?.();
  }

  /** Opens the connections a trade makes, where the fetch and the identity sources can: the
   *  broker's (`fetch.preconnect`), and each source's own (`TokenSource.warm`). */
  #warm(): void {
    if (this.#closed.signal.aborted) return;
    try {
      const { preconnect } = this.#fetch as Partial<typeof fetch>;
      if (typeof preconnect === "function") preconnect(new URL(this.#brokerUrl).origin);
      this.#subject.warm?.();
      this.#actor?.warm?.();
    } catch {
      // A warm-up that fails costs the trade its head start and nothing else, and one thrown from
      // its timer would end the process.
    }
  }

  /**
   * Reads a trade that failed, with how far it got where its own time ran out (`timedOut`), and
   * says whether the loop trades again. A refusal no trade cures does not: the token in hand is
   * dropped, and the next loop waits out the longer schedule's slot, answering a caller before it
   * with the refusal. Any other failure is traded again at the next slot of its schedule, or once
   * the wait a 503 asked for has passed where that is later, with a line saying so: a live token in
   * hand answers every waiting caller; otherwise a failure other than a pending registration
   * answers a fail-fast caller `TradeRetryingError` at once, and a wait-for-ready caller waits on.
   * Both kinds wait out a pending registration within their own signals.
   *
   * While a live token is in hand, no wait is longer than half of what is left of it, nor shorter
   * than {@link LIVE_RETRY_LEAST_MS}: the schedule's longer waits would otherwise leave the last
   * minutes of a token's life with no trade in them, and the token would lapse where a trade there
   * would have landed. What that buys, read from the moment a failed trade ends: the next trade
   * lands before the token lapses where the wait after it (half of what is left then, at least
   * {@link LIVE_RETRY_LEAST_MS}, and the wait a 503 asked for where that is longer) and a trade
   * that is answered both fit in what the token has left. Each failure halves what is left, so
   * the trades this adds grow only with the logarithm of the token's life.
   */
  #retried(error: unknown, timedOut: TradeProgress | null): boolean {
    const now = this.#now();
    const failure = this.#failure(error, timedOut);
    if (failure === null) {
      if (this.#pendingSaid !== null) {
        this.#log(
          `the wait for this pod's session ${this.#session} to be registered ended in a refusal no trade cures: ${scrub(messageOf(error))}`
        );
      }
      this.#held = null;
      this.#last = null;
      this.#since = null;
      this.#pendingSaid = null;
      this.#refused = error;
      this.#nextAt = now + this.#jittered(this.#retryWait);
      this.#retryWait = Math.min(this.#retryWait * 2, RETRY_MAX_WAIT_MS);
      return false;
    }
    let wait: number;
    if (failure.kind === "pending") {
      wait = this.#jittered(this.#pendingWait);
      this.#pendingWait = Math.min(this.#pendingWait * 2, PENDING_MAX_WAIT_MS);
    } else {
      wait = this.#jittered(this.#retryWait);
      this.#retryWait = Math.min(this.#retryWait * 2, RETRY_MAX_WAIT_MS);
    }
    const held = this.#held;
    const live = held !== null && now < held.token.expiresAt.getTime();
    if (live) {
      const half = Math.ceil((held.token.expiresAt.getTime() - now) / 2);
      wait = Math.min(wait, Math.max(LIVE_RETRY_LEAST_MS, half));
    }
    // Never before the wait a 503 asked for, whichever trade of this client it answered.
    wait = Math.max(wait, this.#outageLeft(now));
    this.#nextAt = now + wait;
    this.#warmAhead(this.#nextAt);
    this.#last = failure;
    this.#since ??= now;
    this.#failed += 1;
    if (live) {
      this.#tell((waiter) => waiter.resolve(held.token));
    } else {
      this.#held = null;
      // A fail-fast caller is told this failure now; a wait-for-ready caller waits on. Each kind
      // waits out a pending registration within its own signal.
      if (failure.kind !== "pending") {
        const told = new TradeRetryingError(failure.said);
        this.#tell(
          (waiter) => waiter.reject(told),
          (waiter) => !waiter.waitForReady
        );
      }
    }
    // A pending registration is said once, and again every 30 minutes while it lasts, as the Go
    // client says it (`unregisteredLogEvery`); every other failure at each wait.
    if (failure.kind === "pending") {
      if (this.#pendingSaid !== null && now - this.#pendingSaid < UNREGISTERED_LOG_EVERY_MS) {
        return true;
      }
      this.#pendingSaid = now;
    }
    this.#log(
      `${failure.said}; trading again in ${Math.ceil(wait / 1000)} s (${this.#failed} failed, the first ${Math.round((now - this.#since) / 1000)} s ago)`
    );
    return true;
  }

  /**
   * What a failed trade came to, as a class the loop retries ({@link Retried}), or null for a
   * refusal no trade cures ({@link isFinalRefusal}). Each class's text names the identity traded
   * and the session and nothing the broker wrote: a refusal prints as it prints
   * (`BrokerRefusedError.said`), a trade that got no answer as cipher-client words it
   * (`BrokerTradeFailedError`), a trade whose time ran out while its source waited for a lock
   * (`LockHeldError`) as a trade never sent, a trade whose time ran out otherwise by how far it
   * got (`timedOut`), and a trade its identity's source could not make in that source's own
   * words, scrubbed: the words a caller of `token` was always handed.
   */
  #failure(error: unknown, timedOut: TradeProgress | null): Retried | null {
    if (isFinalRefusal(error)) return null;
    if (error instanceof BrokerRefusedError) {
      if (error.podSessionUnregistered) {
        return {
          kind: "pending",
          refusal: error,
          said: `the secrets broker has no registration for this pod's session ${this.#session} yet${error.said === "" ? "" : ` (${error.said})`}`,
        };
      }
      return { kind: "busy", said: error.message };
    }
    if (error instanceof LockHeldError) {
      return {
        kind: "unsent",
        said: `the trade of ${this.describe()} could not be made: ${scrub(error.message)}`,
      };
    }
    if (timedOut !== null) {
      const who = this.describe();
      const within = `within ${this.#attemptMs / 1000} s`;
      switch (timedOut.stage) {
        case "identity":
          return {
            kind: "unsent",
            said: `the trade of ${who} did not reach the secrets broker ${within}: this machine was still reading the identity to trade`,
          };
        case "unsent":
          return {
            kind: "unsent",
            said: `the trade of ${who} did not get its request's body out ${within}: this machine was still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers`,
          };
        case "sent":
          return {
            kind: "unanswered",
            said: `the trade of ${who} had no answer ${within}: this machine received no response headers after its runtime began reading the body of its request to the secrets broker ${((timedOut.sentAt - timedOut.startedAt) / 1000).toFixed(1)} s into that time`,
          };
        case "answered":
          return {
            kind: "unanswered",
            said: `the secrets broker began answering the trade of ${who}, but this machine had not read its answer ${within}`,
          };
      }
    }
    if (error instanceof BrokerTradeFailedError) return { kind: "unanswered", said: error.message };
    return {
      kind: "unsent",
      said: `the trade of ${this.describe()} could not be made: ${scrub(messageOf(error))}`,
    };
  }

  /**
   * One RFC 8693 exchange of this moment's subject token: through the source's own `spend`
   * where it has one, so a token another process can end stays good until the exchange settles
   * (a device login's), and otherwise of the token the source reads (`#exchange`). `progress`
   * follows it from the identity's read to its request leaving this machine.
   *
   * A read trade asks `spend` for a subject token with at least {@link READ_LEAST_LIFE_MS} left,
   * and {@link EXPIRES_IN_STEP_MS} more: the broker ends a read token no later than its subject
   * and writes its life in whole seconds, so one traded from a subject with less left would land
   * with less than that and be renewed at its half life ({@link renewalAt}), with less of its
   * subject left each time. A device login caps that ask (`DeviceLoginIdentity.spend` says at
   * what, and why).
   *
   * A refresh this ask brings on can end other processes' read tokens before they renew them:
   * a request such a process sends through `DispatchClient` (its `#send`,
   * packages/envoy-client/src/dispatch-http.ts) or through `dispatch proxy`
   * (packages/envoy-client/src/dispatch-proxy.ts) is refused once with
   * `401 BROKER_TOKEN_NOT_ACTIVE` and sent again on a fresh trade.
   */
  async #trade(signal: AbortSignal | undefined, progress: TradeProgress): Promise<BrokerToken> {
    this.#gated();
    const source = this.#subject;
    if (source.spend !== undefined) {
      const leastLifeMs =
        this.#scope === SCOPE_READ ? READ_LEAST_LIFE_MS + EXPIRES_IN_STEP_MS : undefined;
      return await source.spend(
        (subject) => this.#exchange(subject, signal, progress),
        signal,
        leastLifeMs
      );
    }
    return await this.#exchange(await source.read(signal), signal, progress);
  }

  /**
   * One RFC 8693 exchange: `subject`, the actor token where a person is signing in, the session
   * name, whether this trade declines the launcher credential its identity holds, the scope and
   * the cut a read trade asks for, and a DPoP proof of this client's key, with a proof of its
   * holder key beside it where it has one, answered as an access token (`#read`).
   */
  async #exchange(
    subject: SubjectToken,
    signal: AbortSignal | undefined,
    progress: TradeProgress
  ): Promise<BrokerToken> {
    const { endpoint, answered, raw } = await this.#grant(
      subject,
      signal,
      this.#approveRequest ? { [FORM_APPROVE]: "true" } : {},
      progress
    );
    return this.#read(endpoint, answered, raw);
  }

  /**
   * A trade of this client's identity for a placeholder of Cipher's proxy: the exchange of
   * `#exchange` asking for {@link TOKEN_TYPE_PROXY_PLACEHOLDER} rather than an access token. The
   * broker grants it to a person's sign-in alone, on a broker that serves a capability it mints
   * and holds (the approve capability), and answers the placeholder, the grant it stands for and
   * how the session reaches the proxy that holds the grant's token; no token that can act ever
   * reaches this process. A client narrowed to reading sends its scope, its cut and its holder
   * proof here as on every trade, and the broker refuses the trade: a session narrowed to reading
   * approves nothing. Each call is one grant, outside the retry loop of {@link token}: a caller
   * asks for a placeholder at the moment it sends the one request it is for. A refusal is thrown
   * as `#exchange` throws one; an answer that is not a placeholder is
   * {@link BrokerTradeFailedError} (`#readPlaceholder`).
   *
   * A 503 that asks for a wait (`Retry-After`, the broker's answer when it could not read the key
   * set of the identity's issuer among them) is waited out: no trade goes before the wait has
   * passed, then the trade goes again, until `signal` ends, or for
   * {@link PLACEHOLDER_CALL_BOUND_MS} in all where the call is given no signal and the next wait
   * would run past it. It then throws the outage, a {@link BrokerTradeFailedError} whose words
   * name it and how long the call tried; never a refusal. Every other failure is thrown as it
   * came.
   */
  async proxyPlaceholder(signal?: AbortSignal): Promise<ProxyPlaceholder> {
    const trade = async (subject: SubjectToken): Promise<ProxyPlaceholder> => {
      const { endpoint, answered, raw } = await this.#grant(subject, signal, {
        [FORM_REQUESTED_TOKEN_TYPE]: TOKEN_TYPE_PROXY_PLACEHOLDER,
      });
      return this.#readPlaceholder(endpoint, answered, raw);
    };
    const once = async (): Promise<ProxyPlaceholder> => {
      this.#gated();
      const source = this.#subject;
      if (source.spend !== undefined) return await source.spend(trade, signal);
      return await trade(await source.read(signal));
    };
    const started = this.#now();
    while (true) {
      try {
        return await once();
      } catch (error) {
        const now = this.#now();
        const left = this.#outageLeft(now);
        if (!(error instanceof BrokerTradeFailedError) || error.retryAfterMs === 0 || left === 0) {
          throw error;
        }
        if (signal === undefined && now + left >= started + PLACEHOLDER_CALL_BOUND_MS) {
          throw new BrokerTradeFailedError(
            `${error.message}; tried for ${Math.round((now - started) / 1000)} s, and the wait of ${Math.ceil(left / 1000)} s the broker asked for runs past the ${PLACEHOLDER_CALL_BOUND_MS / 1000} s a call with no signal tries for`,
            error.retryAfterMs
          );
        }
        await this.#sleep(left, signal, true);
        if (signal?.aborted) {
          throw new BrokerTradeFailedError(
            `${error.message}; tried for ${Math.round((this.#now() - started) / 1000)} s, until the call's signal ended`,
            error.retryAfterMs
          );
        }
      }
    }
  }

  /**
   * One RFC 8693 exchange request of `subject`, with the members `asked` adds to its form, and
   * the answer `openid-client` validated beside the answer's own body. The form is the subject
   * token, the actor token where a person is signing in, the session name, whether this trade
   * declines the launcher credential its identity holds, and the scope and the cut a read trade
   * asks for; a DPoP proof of this client's key goes with it, with a proof of its holder key
   * beside it where it has one.
   *
   * `openid-client` makes the request and reads the answer — the grant type, the client id, the
   * form encoding, the endpoint and the shape of what came back — and the proof is signed by the
   * fetch it is given, so one signer serves the token endpoint and every later request this
   * process makes with the token it got.
   *
   * No request goes while the wait a 503 asked for is still running (`#gated`), and a 503 that
   * asks for one starts that wait (`#outage`). Where `progress` is given, the retry loop's trade
   * is followed through each send (`#send`, `TradeProgress`).
   */
  async #grant(
    subject: SubjectToken,
    signal: AbortSignal | undefined,
    asked: Readonly<Record<string, string>>,
    progress?: TradeProgress
  ): Promise<{ endpoint: string; answered: TokenEndpointResponse; raw: unknown }> {
    this.#gated();
    // Held, with the actor's and the minted token, so every line this process prints is scrubbed
    // of them (`@legion/contracts/held-secrets`): a broker at the wrong URL can echo them. Each is
    // held until an hour past its lapse (`heldUntil`), so a session that trades all its life holds
    // the tokens of its last hours, not every one it ever traded.
    holdSecret(subject.token, heldUntil(subject.token));
    const form: Record<string, string> = {
      ...asked,
      subject_token: subject.token,
      subject_token_type: subject.tokenType,
    };
    if (this.#session !== "") form[FORM_SESSION] = this.#session;
    // Sent only when there is a list: a trade naming none reads exactly as one written before the
    // parameter existed.
    if (this.#projects.length > 0) form[FORM_PROJECTS] = this.#projects.join(" ");
    // Each sent only when set: a trade that asks for neither reads exactly as one written before
    // the parameters existed.
    if (this.#scope !== "") form[FORM_SCOPE] = this.#scope;
    if (this.#asOf !== "") form[FORM_AS_OF] = this.#asOf;
    if (!this.#launcherCredential) {
      // Sent only to decline: an absent parameter asks, so a broker that has never heard of this
      // parameter answers a client that does ask exactly as it always has.
      form[FORM_LAUNCHER_CREDENTIAL] = FORM_LAUNCHER_CREDENTIAL_DECLINED;
    }
    if (this.#actor !== undefined) {
      let actor: SubjectToken;
      try {
        actor = await this.#actor.read(signal);
      } catch (error) {
        throw new Error(`read the machine this person signed in on: ${messageOf(error)}`, {
          cause: error,
        });
      }
      form["actor_token"] = holdSecret(actor.token, heldUntil(actor.token));
      // The same token under the type that says what it proves here: not who is asking, but which
      // box the person is asking from.
      form["actor_token_type"] =
        actor.tokenType === SUBJECT_TOKEN_TYPE_GOOGLE ? ACTOR_TOKEN_TYPE_MACHINE : actor.tokenType;
    }
    const endpoint = this.#brokerUrl + TOKEN_PATH;
    const raw: { body: unknown } = { body: undefined };
    const config = new Configuration(
      { issuer: this.#brokerUrl, token_endpoint: endpoint },
      EXCHANGE_CLIENT_ID,
      {},
      None()
    );
    // The broker is wherever the deployment put it, which in a cluster and on a dev stack is an
    // http origin; the client posts where it is told, as the Go client does.
    allowInsecureRequests(config);
    config[customFetch] = (url, options) => this.#send(url, options, signal, raw, progress);
    let answered: TokenEndpointResponse;
    try {
      answered = await genericGrantRequest(config, GRANT_TYPE_TOKEN_EXCHANGE, form);
    } catch (error) {
      const failed = brokerRefusal(
        "trade",
        this.#subject.describe(),
        endpoint,
        error,
        {
          ...(this.#subject.person === undefined ? {} : { person: this.#subject.person }),
          ...(this.#session === "" ? {} : { session: this.#session }),
        },
        raw.body
      );
      // A 503 that asks for a wait closes the gate for that long (`#outage`).
      if (failed instanceof BrokerTradeFailedError && failed.retryAfterMs > 0) {
        this.#outage = { until: this.#now() + failed.retryAfterMs, error: failed };
      }
      throw failed;
    }
    // Named as every text of a trade names the broker (`urlForText`).
    return { endpoint: urlForText(endpoint, BROKER_URL_SETTING), answered, raw: raw.body };
  }

  /**
   * One request with a proof of this client's key, and of its holder key where it has one
   * ({@link sendWithProof}). The answer's own body is kept in `raw`, since `openid-client`
   * lowercases `token_type` (RFC 6749 makes it case-insensitive) while the corpus names the
   * spelling the broker wrote, and reads no body of a 5xx, whose `code` names the broker's outage
   * (`brokerRefusal`). Where `progress` is given, each send moves it from `unsent` to `sent` and
   * `answered` as it goes (`SendProgress`).
   */
  async #send(
    url: string,
    options: CustomFetchOptions,
    signal: AbortSignal | undefined,
    raw: { body: unknown },
    progress: TradeProgress | undefined
  ): Promise<Response> {
    const followed: SendProgress | undefined =
      progress === undefined
        ? undefined
        : {
            preparing: () => {
              progress.stage = "unsent";
            },
            sent: () => {
              progress.stage = "sent";
              progress.sentAt = this.#now();
            },
            answered: () => {
              progress.stage = "answered";
            },
          };
    const answer = await sendWithProof(
      {
        key: this.#key,
        holderKey: this.#holderKey,
        fetch: this.#fetch,
        nonce: this.#nonce,
        progress: followed,
      },
      url,
      options,
      signal
    );
    raw.body = await answer
      .clone()
      .json()
      .catch(() => undefined);
    return answer;
  }

  /**
   * The answer as a token, refusing one that is not this grant's: a token type that is not DPoP,
   * no usable expiry, or a refresh token — the exchange issues none, and a client that kept one
   * would hold a credential this contract says is never minted.
   *
   * Every member but one is read from what `openid-client` validated. `token_type` is read from
   * `raw`, the answer's own body: the library lowercases it, RFC 6749 Section 7.1 making it
   * case-insensitive, while the corpus names the spelling the broker wrote and holds both clients
   * to it.
   */
  #read(endpoint: string, answered: TokenEndpointResponse, raw: unknown): BrokerToken {
    const written =
      typeof raw === "object" && raw !== null && "token_type" in raw ? raw.token_type : undefined;
    const tokenType = typeof written === "string" ? written : "";
    // No value the broker wrote is quoted in these refusals: a peer at AGENT_SECRETS_URL can put
    // there the subject token it was sent (`KNOWN_BROKER_REFUSALS`).
    if (tokenType.toLowerCase() !== TOKEN_TYPE_DPOP.toLowerCase()) {
      throw new BrokerTradeFailedError(
        `the broker at ${endpoint} answered a token_type that is not DPoP, and this grant mints DPoP-bound tokens alone`
      );
    }
    if (answered.refresh_token !== undefined && answered.refresh_token !== "") {
      throw new BrokerTradeFailedError(
        `the broker at ${endpoint} answered a refresh token, which this grant never issues; a renewal trades a fresh identity token instead`
      );
    }
    const seconds = answered.expires_in ?? 0;
    if (!(seconds > 0)) {
      throw new BrokerTradeFailedError(
        `the broker at ${endpoint} answered no usable expires_in (a positive number of seconds)`
      );
    }
    const expiresAtText =
      typeof answered["credential_expires_at"] === "string"
        ? answered["credential_expires_at"]
        : "";
    let credentialExpiresAt: Date | null = null;
    if (expiresAtText !== "") {
      credentialExpiresAt = new Date(expiresAtText);
      if (Number.isNaN(credentialExpiresAt.getTime())) {
        throw new BrokerTradeFailedError(
          `the broker at ${endpoint} answered a credential_expires_at that is no RFC 3339 time`
        );
      }
    }
    const request = answered["approve_request"];
    const approveRequest =
      typeof request === "object" &&
      request !== null &&
      "state" in request &&
      typeof request["state"] === "string"
        ? {
            state: request["state"],
            ...("code" in request && typeof request["code"] === "string"
              ? { code: request["code"] }
              : {}),
            ...("expires_at" in request && typeof request["expires_at"] === "string"
              ? { expiresAt: request["expires_at"] }
              : {}),
            ...("verification_uri" in request && typeof request["verification_uri"] === "string"
              ? { verificationUri: request["verification_uri"] }
              : {}),
          }
        : null;
    return {
      // Lapsing on the real clock, which the held-secret registry forgets by.
      accessToken: holdSecret(answered.access_token, Date.now() + seconds * 1000),
      tokenType,
      expiresAt: new Date(this.#now() + seconds * 1000),
      credentialId: typeof answered["credential_id"] === "string" ? answered["credential_id"] : "",
      credentialExpiresAt,
      scope: answered.scope ?? "",
      approveRequest,
    };
  }

  /**
   * The answer of a placeholder trade, refusing one that is not a placeholder of Cipher's proxy:
   * an issued type other than {@link TOKEN_TYPE_PROXY_PLACEHOLDER}, a `token_type` other than
   * {@link TOKEN_TYPE_NOT_APPLICABLE} (read from the answer's own body, as `#read` reads it), no
   * usable expiry, a refresh token, a placeholder without {@link PLACEHOLDER_PREFIX}, no grant id,
   * or an incomplete proxy release: a non-HTTP proxy URL, no authority, an invalid proxy
   * password, a name with no host or whose value is not the placeholder. An access token without
   * the placeholder prefix could be a real credential a client would hand to the proxy. A name's
   * hosts are the hosts its airlock entry
   * allows for that name's value (`oauthwire.AirlockName`), so they are this placeholder's hosts
   * only where that value is the placeholder. No value the broker wrote is quoted in these
   * refusals, as in `#read`'s.
   */
  #readPlaceholder(
    endpoint: string,
    answered: TokenEndpointResponse,
    raw: unknown
  ): ProxyPlaceholder {
    const refused = (what: string): BrokerTradeFailedError =>
      new BrokerTradeFailedError(
        `the broker at ${endpoint} answered a proxy placeholder trade with ${what}`
      );
    const body = typeof raw === "object" && raw !== null ? (raw as Record<string, unknown>) : {};
    if (answered["issued_token_type"] !== TOKEN_TYPE_PROXY_PLACEHOLDER) {
      throw refused("an issued_token_type that is not the proxy placeholder's");
    }
    if (body["token_type"] !== TOKEN_TYPE_NOT_APPLICABLE) {
      throw refused(`a token_type other than ${TOKEN_TYPE_NOT_APPLICABLE}`);
    }
    if (answered.refresh_token !== undefined && answered.refresh_token !== "") {
      throw refused("a refresh token, which this grant never issues");
    }
    const seconds = answered.expires_in ?? 0;
    if (!(seconds > 0)) throw refused("no usable expires_in (a positive number of seconds)");
    const placeholder = answered.access_token;
    if (
      !placeholder.startsWith(PLACEHOLDER_PREFIX) ||
      placeholder.length <= PLACEHOLDER_PREFIX.length
    ) {
      throw refused("an access_token that is no placeholder");
    }
    const lapsesAt = Date.now() + seconds * 1000;
    holdSecret(placeholder, lapsesAt);
    const release = body["proxy"];
    if (typeof release !== "object" || release === null) throw refused("no proxy release");
    const {
      proxy_url: proxyUrl,
      ca_certificate: caCertificate,
      proxy_password: proxyPassword,
      names,
    } = release as Record<string, unknown>;
    // Legacy replies put the placeholder in this same field. A distinct password needs room for
    // 128 bits of entropy, and must leave room for the username in Basic proxy auth.
    if (
      typeof proxyPassword !== "string" ||
      (proxyPassword !== placeholder &&
        (proxyPassword.length < 22 ||
          proxyPassword.length > 43 ||
          /[^A-Za-z0-9-]/.test(proxyPassword)))
    ) {
      throw refused("no usable proxy_password");
    }
    if (proxyPassword !== placeholder) holdSecret(proxyPassword, lapsesAt);
    if (typeof body["grant_id"] !== "string" || body["grant_id"] === "")
      throw refused("no grant_id");
    if (typeof proxyUrl !== "string" || !isHttpUrl(proxyUrl))
      throw refused("a proxy_url that is no http URL");
    if (typeof caCertificate !== "string" || caCertificate.trim() === "")
      throw refused("no ca_certificate");
    if (typeof names !== "object" || names === null || Object.keys(names).length === 0) {
      throw refused("no name behind the proxy");
    }
    const read: Record<string, { readonly hosts: readonly string[] }> = {};
    for (const [name, entry] of Object.entries(names as Record<string, unknown>)) {
      const { value, hosts } = (typeof entry === "object" && entry !== null ? entry : {}) as Record<
        string,
        unknown
      >;
      if (
        value !== placeholder ||
        !Array.isArray(hosts) ||
        hosts.length === 0 ||
        !hosts.every((host) => typeof host === "string" && host !== "")
      ) {
        throw refused("a name holding no host, or a value other than the placeholder");
      }
      read[name] = { hosts: hosts as string[] };
    }
    return { placeholder, proxyPassword, proxyUrl, caCertificate, names: read };
  }
}

/**
 * When `token` lapses, as {@link holdSecret} holds it, on the real clock the registry forgets by:
 * a JWT's `exp`, or now for a token whose lapse cannot be read, which is then held for the hour
 * past the trade that sent it, the time a broker that echoes it answers within.
 */
function heldUntil(token: string): number {
  const now = Date.now();
  const payload = token.split(".")[1];
  if (payload === undefined) return now;
  try {
    const { exp } = JSON.parse(Buffer.from(payload, "base64url").toString("utf8")) as {
      exp?: unknown;
    };
    return typeof exp === "number" && Number.isFinite(exp) ? Math.max(exp * 1000, now) : now;
  } catch {
    return now;
  }
}
