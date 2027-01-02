import { decodeSignInAuthority, type TokenAnswer } from "@legion/contracts/envoy-native";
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
import { SIGNIN_COMMAND } from "./signins";
import type { SubjectToken, TokenSource } from "./source";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  isFinalRefusal,
  LockHeldError,
  ProjectsRequiredError,
  RegistrationPendingError,
  TokenClientClosedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "./token-errors";
import {
  ACTOR_TOKEN_TYPE_MACHINE,
  ANSWER_ISSUED_PROJECTS,
  ANSWER_PROJECTS,
  ANSWER_PROJECTS_REQUIRED,
  EXCHANGE_CLIENT_ID,
  FORM_APPROVE,
  FORM_AS_OF,
  FORM_LAUNCHER_CREDENTIAL,
  FORM_LAUNCHER_CREDENTIAL_DECLINED,
  FORM_MEMBER,
  FORM_PATHS,
  FORM_PROJECTS,
  FORM_REPLACES,
  FORM_REQUESTED_TOKEN_TYPE,
  FORM_SCOPE,
  FORM_SESSION,
  GRANT_TYPE_TOKEN_EXCHANGE,
  isPathPlace,
  knownListParts,
  PATH_TRY_AGAIN,
  PLACEHOLDER_PREFIX,
  SCOPE_READ,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  TOKEN_PATH,
  TOKEN_TYPE_DPOP,
  TOKEN_TYPE_NOT_APPLICABLE,
  TOKEN_TYPE_PROXY_PLACEHOLDER,
} from "./wire";

export function renewalAt(expiresAt: number, now: number): number {
  const left = expiresAt - now;
  return left <= 0 ? now : now + left / 2;
}

export const READ_LEAST_LIFE_MS = 5 * 60_000;

export const EXPIRES_IN_STEP_MS = 1_000;

export interface BrokerToken {
  readonly accessToken: string;
  readonly tokenType: string;
  readonly expiresAt: Date;
  readonly credentialId: string;
  readonly credentialExpiresAt: Date | null;
  readonly scope: string;
  readonly approveRequest: {
    readonly state: string;
    readonly code?: string;
    readonly expiresAt?: string;
    readonly verificationUri?: string;
  } | null;
  readonly path: string;
  readonly pathPlace: number | null;
  readonly pathProblem: string;
  readonly listDiffers: string;
  /** What this token may do. A renewed token brings its own, so take it, and whatever is computed
   *  from it, from one token. It is null where the answer named none, as an auth service of an earlier
   *  release does, or one outside the form: such a token serves everything but a role send through
   *  the role service. */
  readonly authority: TokenAnswer | null;
}

interface RawAnswer {
  text: string;
  body: unknown;
}

export interface ProxyPlaceholder {
  readonly placeholder: string;
  readonly proxyPassword: string;
  readonly proxyUrl: string;
  readonly caCertificate: string;
  readonly names: Readonly<Record<string, { readonly hosts: readonly string[] }>>;
}
export const RETRY_FIRST_WAIT_MS = 15_000;
export const RETRY_MAX_WAIT_MS = 60_000;

export const LIVE_RETRY_LEAST_MS = 1_000;

export const PATH_ASK_EVERY_MS = 30_000;

const REPLACED_NAMED = 16;

export const PENDING_FIRST_WAIT_MS = 2_000;
export const PENDING_MAX_WAIT_MS = 30_000;

const UNREGISTERED_LOG_EVERY_MS = 30 * 60_000;

export const DEFAULT_TRADE_ATTEMPT_MS = 30_000;

export const TRADE_ATTEMPT_VARIABLE = "AGENT_SECRETS_TRADE_ATTEMPT_MS";

export const TRADE_ATTEMPT_MS = tradeAttemptMs(process.env);

function tradeAttemptMs(env: Readonly<Record<string, string | undefined>>): number {
  const text = env[TRADE_ATTEMPT_VARIABLE] ?? "";
  const ms = /^[1-9]\d*$/.test(text) ? Number(text) : Number.NaN;
  return ms <= DEFAULT_TRADE_ATTEMPT_MS ? ms : DEFAULT_TRADE_ATTEMPT_MS;
}

const PLACEHOLDER_CALL_BOUND_MS = 2 * 60_000;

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

type Retried =
  | { readonly kind: "pending"; readonly said: string; readonly refusal: BrokerRefusedError }
  | { readonly kind: "busy" | "unanswered" | "unsent"; readonly said: string };

interface TradeProgress {
  stage: "identity" | "unsent" | "sent" | "answered";
  readonly startedAt: number;
  sentAt: number;
}

interface Waiter {
  readonly waitForReady: boolean;
  readonly resolve: (token: BrokerToken) => void;
  readonly reject: (error: unknown) => void;
}

export interface TokenCallOptions {
  readonly waitForReady?: boolean | undefined;
}

export interface BrokerTokenClientOptions {
  readonly brokerUrl: string;
  readonly key: DpopKey;
  readonly subject: TokenSource;
  readonly actor?: TokenSource | undefined;
  readonly session?: string | undefined;
  readonly projects?: readonly string[] | undefined;
  readonly launcherCredential?: boolean | undefined;
  readonly scope?: string | undefined;
  readonly asOf?: string | undefined;
  readonly approveRequest?: boolean;
  readonly paths?: readonly string[] | undefined;
  readonly replaces?: readonly string[] | undefined;
  readonly holderKey?: DpopKey | undefined;
  readonly now?: (() => number) | undefined;
  readonly attemptMs?: number | undefined;
  readonly sleep?:
    | ((ms: number, signal?: AbortSignal, holdsProcess?: boolean) => Promise<void>)
    | undefined;
  readonly random?: (() => number) | undefined;
  readonly log?: ((line: string) => void) | undefined;
  readonly fetch?: typeof fetch | undefined;
}

interface HeldToken {
  readonly token: BrokerToken;
  readonly renewsAt: number;
}

let tradesBegun = 0;
const tradeOf = new WeakMap<BrokerToken, number>();

export function lastTradeBegun(): number {
  return tradesBegun;
}

export function isOfTradeAfter(token: BrokerToken, trade: number): boolean {
  return (tradeOf.get(token) ?? Number.POSITIVE_INFINITY) > trade;
}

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
  readonly #paths: string;
  #replaces: string;
  #leftOut = "";
  readonly #now: () => number;
  readonly #attemptMs: number;
  readonly #sleep: (ms: number, signal?: AbortSignal, holdsProcess?: boolean) => Promise<void>;
  readonly #log: (line: string) => void;
  readonly #fetch: typeof fetch;
  readonly #random: () => number;
  readonly #nonce: DpopNonce = { value: "" };
  #held: HeldToken | null = null;
  #loop: Promise<BrokerToken> | null = null;
  readonly #waiters = new Set<Waiter>();
  #last: Retried | null = null;
  #since: number | null = null;
  #failed = 0;
  #pendingSaid: number | null = null;
  #refused: unknown = null;
  #nextAt = 0;
  #pendingWait = PENDING_FIRST_WAIT_MS;
  #retryWait = RETRY_FIRST_WAIT_MS;
  #outage: { readonly until: number; readonly error: BrokerTradeFailedError } | null = null;
  #progress: TradeProgress | null = null;
  readonly #closed = new AbortController();

  constructor(options: BrokerTokenClientOptions) {
    const brokerUrl = withoutTrailingSlashes(options.brokerUrl.trim());
    if (brokerUrl === "") throw new Error("broker client: no broker URL");
    if (!isHttpUrl(brokerUrl))
      throw new Error("broker client: the broker URL is not an http or https URL");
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
    this.#paths = (options.paths ?? []).join(" ");
    this.#replaces = (options.replaces ?? []).slice(0, REPLACED_NAMED).join(" ");
    this.#now = options.now ?? Date.now;
    this.#attemptMs = options.attemptMs ?? TRADE_ATTEMPT_MS;
    this.#sleep = options.sleep ?? sleep;
    this.#log = options.log ?? ((line) => console.warn(scrub(line)));
    this.#fetch = options.fetch ?? fetch;
    this.#random = options.random ?? Math.random;
  }

  get key(): DpopKey {
    return this.#holderKey ?? this.#key;
  }

  describe(): string {
    return this.#subject.describe();
  }

  inHand(): BrokerToken | undefined {
    const held = this.#held;
    return held !== null && this.#now() < held.token.expiresAt.getTime() ? held.token : undefined;
  }

  renewalOf(token: BrokerToken): number | undefined {
    const held = this.#held;
    return held !== null && held.token === token ? held.renewsAt : undefined;
  }

  whyNone(): unknown {
    if (this.inHand() !== undefined) return undefined;
    return this.#last === null ? (this.#refused ?? undefined) : this.#notYet(this.#last);
  }

  async token(signal?: AbortSignal, options: TokenCallOptions = {}): Promise<BrokerToken> {
    const waitForReady = options.waitForReady === true;
    const now = this.#now();
    const held = this.#held;
    if (held !== null && now < held.renewsAt) return held.token;
    if (held !== null && now < held.token.expiresAt.getTime() && this.#last !== null) {
      return held.token;
    }
    const closed = this.#closed.signal;
    if (closed.aborted) throw closed.reason;
    const last = this.#last;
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

  #stopped(reason: unknown): unknown {
    const last = this.#last;
    if (last === null) {
      return this.#loop === null ? reason : new TradeUnansweredError(this.#outstanding());
    }
    return this.#notYet(last);
  }

  #notYet(last: Retried): RegistrationPendingError | TradeRetryingError {
    return last.kind === "pending"
      ? new RegistrationPendingError(this.#session, last.refusal)
      : new TradeRetryingError(last.said);
  }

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

  close(): void {
    this.#closed.abort(new TokenClientClosedError());
  }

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

  drop(accessToken?: string): void {
    if (accessToken !== undefined && this.#held?.token.accessToken !== accessToken) return;
    this.#held = null;
  }

  admitted(): void {
    this.#replaces = "";
  }

  #jittered(ms: number): number {
    return Math.round(ms / 2 + this.#random() * (ms / 2));
  }

  #outageLeft(now: number): number {
    const gate = this.#outage;
    return gate !== null && now < gate.until ? gate.until - now : 0;
  }

  #gated(): void {
    if (this.#outage !== null && this.#outageLeft(this.#now()) > 0) throw this.#outage.error;
  }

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
      tradesBegun += 1;
      const trade = tradesBegun;
      let token: BrokerToken;
      try {
        token = await this.#trade(AbortSignal.any([closed, attempt]), progress);
        tradeOf.set(token, trade);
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
      const landed = this.#now();
      const half = renewalAt(token.expiresAt.getTime(), landed);
      const renewsAt =
        token.pathProblem === PATH_TRY_AGAIN ? Math.min(half, landed + PATH_ASK_EVERY_MS) : half;
      this.#held = { token, renewsAt };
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
      wait =
        held.token.pathProblem === PATH_TRY_AGAIN
          ? PATH_ASK_EVERY_MS
          : Math.min(wait, Math.max(LIVE_RETRY_LEAST_MS, half));
    }
    wait = Math.max(wait, this.#outageLeft(now));
    this.#nextAt = now + wait;
    this.#last = failure;
    this.#since ??= now;
    this.#failed += 1;
    if (live) {
      this.#tell((waiter) => waiter.resolve(held.token));
    } else {
      this.#held = null;
      if (failure.kind !== "pending") {
        const told = new TradeRetryingError(failure.said);
        this.#tell(
          (waiter) => waiter.reject(told),
          (waiter) => !waiter.waitForReady
        );
      }
    }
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

  async #exchange(
    subject: SubjectToken,
    signal: AbortSignal | undefined,
    progress: TradeProgress
  ): Promise<BrokerToken> {
    const { endpoint, answered, raw } = await this.#grant(
      subject,
      signal,
      {
        ...(this.#approveRequest ? { [FORM_APPROVE]: "true" } : {}),
        ...(this.#paths === "" ? {} : { [FORM_PATHS]: this.#paths, [FORM_MEMBER]: "true" }),
        ...(this.#replaces === "" ? {} : { [FORM_REPLACES]: this.#replaces }),
      },
      progress
    );
    const token = this.#read(endpoint, answered, raw);
    this.#sayLeftOut(answered);
    return token;
  }

  #sayLeftOut(answered: TokenEndpointResponse): void {
    const named = answered[ANSWER_PROJECTS];
    const leftOut =
      Array.isArray(answered[ANSWER_ISSUED_PROJECTS]) && Array.isArray(named)
        ? this.#projects.filter((project) => !named.includes(project)).join(", ")
        : "";
    if (leftOut !== "" && leftOut !== this.#leftOut) {
      this.#log(
        `the token of ${this.describe()} does not name ${leftOut}: a login that a machine gets by itself names only projects that Dispatch says are public and that its person sees. To work on a private project, sign in on this machine with \`${SIGNIN_COMMAND}\``
      );
    }
    this.#leftOut = leftOut;
  }

  async proxyPlaceholder(signal?: AbortSignal): Promise<ProxyPlaceholder> {
    const trade = async (subject: SubjectToken): Promise<ProxyPlaceholder> => {
      const { endpoint, answered, raw } = await this.#grant(subject, signal, {
        [FORM_REQUESTED_TOKEN_TYPE]: TOKEN_TYPE_PROXY_PLACEHOLDER,
      });
      return this.#readPlaceholder(endpoint, answered, raw.body);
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

  async #grant(
    subject: SubjectToken,
    signal: AbortSignal | undefined,
    asked: Readonly<Record<string, string>>,
    progress?: TradeProgress
  ): Promise<{ endpoint: string; answered: TokenEndpointResponse; raw: RawAnswer }> {
    this.#gated();
    holdSecret(subject.token, heldUntil(subject.token));
    const form: Record<string, string> = {
      ...asked,
      subject_token: subject.token,
      subject_token_type: subject.tokenType,
    };
    if (this.#session !== "") form[FORM_SESSION] = this.#session;
    if (this.#projects.length > 0) form[FORM_PROJECTS] = this.#projects.join(" ");
    if (this.#scope !== "") form[FORM_SCOPE] = this.#scope;
    if (this.#asOf !== "") form[FORM_AS_OF] = this.#asOf;
    if (!this.#launcherCredential) {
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
      form["actor_token_type"] =
        actor.tokenType === SUBJECT_TOKEN_TYPE_GOOGLE ? ACTOR_TOKEN_TYPE_MACHINE : actor.tokenType;
    }
    const endpoint = this.#brokerUrl + TOKEN_PATH;
    const raw: RawAnswer = { text: "", body: undefined };
    const config = new Configuration(
      { issuer: this.#brokerUrl, token_endpoint: endpoint },
      EXCHANGE_CLIENT_ID,
      {},
      None()
    );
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
      if (failed instanceof BrokerTradeFailedError && failed.retryAfterMs > 0) {
        this.#outage = { until: this.#now() + failed.retryAfterMs, error: failed };
      }
      throw failed;
    }
    return { endpoint: urlForText(endpoint, BROKER_URL_SETTING), answered, raw };
  }

  async #send(
    url: string,
    options: CustomFetchOptions,
    signal: AbortSignal | undefined,
    raw: RawAnswer,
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
    raw.text = await answer
      .clone()
      .text()
      .catch(() => "");
    raw.body = parsed(raw.text);
    return answer;
  }

  #read(endpoint: string, answered: TokenEndpointResponse, raw: RawAnswer): BrokerToken {
    const { body } = raw;
    const written =
      typeof body === "object" && body !== null && "token_type" in body
        ? body.token_type
        : undefined;
    const tokenType = typeof written === "string" ? written : "";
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
    if (answered[ANSWER_PROJECTS_REQUIRED] === true) {
      throw new ProjectsRequiredError(this.describe());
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
    const told = (name: string): string => {
      const value = answered[name] ?? "";
      if (typeof value === "string") return value;
      throw new BrokerTradeFailedError(
        `the broker at ${endpoint} answered a ${name} that is no text`
      );
    };
    const pathPlace = answered["envoy_path_place"] ?? null;
    if (pathPlace !== null && !isPathPlace(pathPlace)) {
      throw new BrokerTradeFailedError(
        `the broker at ${endpoint} answered an envoy_path_place that is no count`
      );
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
      accessToken: holdSecret(answered.access_token, Date.now() + seconds * 1000),
      tokenType,
      expiresAt: new Date(this.#now() + seconds * 1000),
      credentialId: typeof answered["credential_id"] === "string" ? answered["credential_id"] : "",
      credentialExpiresAt,
      scope: answered.scope ?? "",
      approveRequest,
      path: told("envoy_path"),
      pathPlace,
      pathProblem: told("envoy_path_problem"),
      listDiffers: knownListParts(told("envoy_list_differs")),
      authority: decodeSignInAuthority(raw.text) ?? null,
    };
  }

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

function parsed(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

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
