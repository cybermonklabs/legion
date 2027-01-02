import { TradeUnansweredError } from "@legion/cipher-client/token-errors";
import {
  BUS_UNANSWERED_PREFIX,
  canonicalRole,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  type ENVELOPE_URGENCIES,
  type Envelope,
  EnvelopeSchema,
  type ExpectsReply,
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_RETRY_DELAY_MS,
  LISTENER_CALL_TIMEOUT_MS,
  MESSAGE_NOT_SENT_PREFIX,
  MINTED_DEDUPE_KEY_PATTERN,
  normalizeSubscriptionTopic,
  roleClaimKey,
  SESSION_LIVE_WINDOW_MS,
} from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { mayHaveReachedServer } from "@legion/contracts/http-status";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { errorClass, requestForText } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { z } from "zod";
import { credentialDeadline, type RequestCredential } from "./bearer";
import { messageFor, reachedNothing } from "./errors";
import { bodyForText, redirectOrigin, SentTokens, type Tokens } from "./excerpt";
import { taskSubagentOwner } from "./task-subagent-address";
import { tradeFailureReason } from "./trade-failure";

export {
  isTaskSubagentAddress,
  taskSubagentAddress,
  taskSubagentParts,
} from "./task-subagent-address";

const ENVOY_URL_SETTING = "the configured Envoy URL";

const SessionStateSchema = z.enum(["live", "unresponsive", "gone"]);

export type SessionState = z.infer<typeof SessionStateSchema>;

export const UNRESPONSIVE_RULE =
  "An unresponsive session is not dead: it keeps its role claims and its issue claims, and a " +
  "message sent to it is stored until it answers. Start no replacement for it and take no claim " +
  `from it until it is gone, or until ${ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 60_000} minutes ` +
  "have passed since its last_seen, the time of its last registration.";

const WireStateSchema = SessionStateSchema.default("live");

const InterestWireSchema = z.object({
  session_id: z.string(),
  machine_id: z.string(),
  dir: z.string(),
  topics: z
    .array(z.string())
    .nullish()
    .transform((topics) => topics ?? []),
  updated_at: z.number().int().optional(),
  warnings: z.array(z.string()).optional(),
});

const StringListWireSchema = z
  .array(z.string())
  .nullish()
  .transform((list) => list ?? []);

const SessionWireSchema = /* @__PURE__ */ lazySchema("SessionWireSchema", () =>
  z.object({
    session_id: z.string(),
    machine_id: z.string(),
    host: z.string().optional(),
    machine_label: z.string().optional(),
    dir: z.string(),
    port: z.number().int(),
    title: z.string(),
    topics: StringListWireSchema,
    roles: StringListWireSchema,
    capabilities: StringListWireSchema,
    self_subscribed: z.boolean(),
    last_seen: z.number().int().optional(),
    state: WireStateSchema,
    plugin: z.string().optional(),
    plugin_version: z.string().optional(),
    delivery: z.string().optional(),
  })
);

const RoleWireSchema = z.object({
  role: z.string(),
  holder: z.string(),
  host: z.string().optional(),
  last_seen: z.number().int(),
  state: WireStateSchema,
  holder_state: SessionStateSchema.optional(),
  client_instance_id: z.string().optional(),
  handed_back: z.boolean().optional(),
});

const ErrorWireSchema = /* @__PURE__ */ lazySchema("ErrorWireSchema", () =>
  z.object({
    error: z.string(),
    code: z.string().optional(),
    reason: z.string().optional(),
    refused: z.array(z.string()).optional(),
    expected: z.array(z.string()).optional(),
    state: SessionStateSchema.optional(),
    holder: z.string().optional(),
    holder_state: SessionStateSchema.optional(),
    last_seen: z.number().int().optional(),
    claim_released: z.boolean().optional(),
    retry_after_seconds: z.number().int().positive().optional(),
  })
);

const EnvelopeResponseSchema = /* @__PURE__ */ lazySchema("EnvelopeResponseSchema", () =>
  EnvelopeSchema.extend({
    recipient: z.string().optional(),
    holder: z.string().optional(),
    holder_state: SessionStateSchema.optional(),
    recipient_state: SessionStateSchema.optional(),
    state: z.string().optional(),
    last_seen: z.number().int().optional(),
    duplicate: z.boolean().optional(),
    recipients: z.number().int().nonnegative().optional(),
    recipients_connected: z.number().int().nonnegative().optional(),
  })
);

const PublishResponseSchema = /* @__PURE__ */ lazySchema("PublishResponseSchema", () =>
  EnvelopeResponseSchema.extend({
    kept: z.boolean().optional(),
    kept_reason: z.enum(["unclaimed", "holder_lapsed"]).optional(),
    kept_until: z.number().int().optional(),
  })
);

const READS_HEADER = "Envoy-Reads";
const READS_KEY_TAKEN = "key-taken";
const MAYBE_STORED = "maybe_stored";

const KeyTakenWireSchema = /* @__PURE__ */ lazySchema("KeyTakenWireSchema", () =>
  z.object({
    event_id: z.string().min(1),
    topic: z.string(),
    dedupe_key: z.string(),
    issued_at: z.number().int(),
    duplicate: z.literal(true),
    payload_summary: z.literal("").optional(),
  })
);

export type KeyTakenResult = {
  readonly keyTaken: {
    readonly eventId: string;
    readonly topic: string;
    readonly issuedAt: number;
  };
  readonly delivered: false;
};

function keyTakenOf(raw: unknown): KeyTakenResult | undefined {
  const taken = KeyTakenWireSchema.safeParse(raw);
  if (!taken.success) return undefined;
  return {
    keyTaken: {
      eventId: taken.data.event_id,
      topic: taken.data.topic,
      issuedAt: taken.data.issued_at,
    },
    delivered: false,
  };
}

export type EnvoyFetch = (input: string | URL | Request, init?: RequestInit) => Promise<Response>;

export type EnvoyClientConfig = {
  readonly baseUrl: string;
  readonly fetch: EnvoyFetch;
  readonly timeoutMs?: number;
  readonly retry?: boolean;
  readonly retryDelayMs?: number;
  readonly retryDraw?: () => number;
  readonly credential?: RequestCredential | undefined;
  readonly stopping?: () => boolean;
  readonly noCredential?: string | undefined;
  readonly withoutCredential?:
    | ((why: string, actingSession: string | undefined) => () => void)
    | undefined;
};

export const WITHOUT_CREDENTIAL_NOTICE =
  "sent a request to the listener with no credential (said once per session)";

export function withoutCredentialOncePerSession(
  log: (line: string) => void,
  session: () => string
): (why: string, actingSession: string | undefined) => () => void {
  const named = new Set<string>();
  return (why, actingSession) => {
    const own = (actingSession ?? "").trim() || session().trim();
    return () => {
      if (named.has(own)) return;
      named.add(own);
      const who = own === "" ? "a caller acting as no session" : `session ${own}`;
      log(`${who} ${WITHOUT_CREDENTIAL_NOTICE}: ${why}`);
    };
  };
}

function unmintedText(error: unknown): string {
  return `this machine's Envoy credential could not be minted: ${tradeFailureReason(error)}`;
}

export type Interest = z.infer<typeof InterestWireSchema>;

export function mergeInterestSources(
  registryTopics: readonly string[],
  liveTopics: readonly string[]
): Map<string, "registry" | "live" | "both"> {
  const interests = new Map<string, "registry" | "live" | "both">();
  for (const topic of registryTopics) {
    interests.set(topic, liveTopics.includes(topic) ? "both" : "registry");
  }
  for (const topic of liveTopics) {
    if (!interests.has(topic)) interests.set(topic, "live");
  }
  return interests;
}

export type SessionInfo = z.infer<typeof SessionWireSchema>;

export type RoleInfo = z.infer<typeof RoleWireSchema>;

export function holderStateOf(role: RoleInfo): SessionState {
  return role.holder_state ?? role.state;
}

function namedProcess(id: string | undefined): string | undefined {
  return id === "" ? undefined : id;
}

export function roleHeldBy(
  info: RoleInfo | undefined,
  sessionID: string,
  clientInstanceID: string | undefined
): boolean {
  if (info === undefined || info.holder !== sessionID || info.handed_back === true) return false;
  const holding = namedProcess(info.client_instance_id);
  return holding === undefined || holding === namedProcess(clientInstanceID);
}

export function mayActOnRoleRecord(
  writer: string | undefined,
  clientInstanceID: string | undefined,
  holdsRole: boolean
): boolean {
  const wrote = namedProcess(writer);
  if (wrote === undefined || wrote === namedProcess(clientInstanceID)) return true;
  return !holdsRole;
}

export function listenerRoleName(role: string): string {
  return goTrimSpace(role);
}

export function listenerRoleKey(role: string): string {
  const { project, name } = canonicalRole(listenerRoleName(role));
  return roleClaimKey(project, name);
}

export function newClientInstanceID(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0")
  ).join("");
}

export function expandSubscriptionTopics(
  topics: readonly string[],
  options?: { readonly preserveSpelling?: boolean }
): readonly string[] {
  const preserveSpelling = options?.preserveSpelling === true;
  const expanded = new Set<string>();
  for (const supplied of topics) {
    const wireTopic = normalizeSubscriptionTopic(supplied);
    const topic = preserveSpelling ? supplied : wireTopic;
    const base = wireTopic.endsWith(".>") ? wireTopic.slice(0, -2) : undefined;
    if (base === undefined || base.includes("*") || base.includes(">")) {
      expanded.add(topic);
      continue;
    }
    const segments = base.split(".");
    if (segments.length < 2 || segments.some((segment) => segment.length === 0)) {
      throw new TypeError(
        `cannot expand Envoy wildcard topic "${topic}": its concrete base must have at least two non-empty segments`
      );
    }
    expanded.add(preserveSpelling ? supplied.slice(0, -2) : base);
    expanded.add(topic);
  }
  return [...expanded];
}

export type AgentSourceInput = {
  readonly source?: "agent";
  readonly sourceSessionID: string;
};

export type HumanSourceInput = {
  readonly source: "human";
  readonly sourceSessionID?: string;
};

export type MessageMetadataInput = {
  readonly inReplyTo?: string;
  readonly supersedes?: string;
  readonly urgency?: (typeof ENVELOPE_URGENCIES)[number];
  readonly expectsReply?: ExpectsReply;
  readonly expiresAt?: number;
};

export type SendInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly targetSessionID: string;
    readonly message: string;
    readonly idempotencyKey?: string;
  };

export type PublishInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly topic: string;
    readonly message: string;
    readonly payload?: string;
    readonly idempotencyKey?: string;
    readonly keep?: boolean;
  };

export type SetRoleInput = {
  readonly sessionID: string;
  readonly role: string;
  readonly soft?: boolean;
  readonly previousSessionID?: string;
};

export const UNNAMED_HOLDER = "another session";

export type ListSessionsInput = {
  readonly directory?: string;
  readonly title?: string;
  readonly include?: "unresponsive";
};

export type ConnectionState = "connected" | "stopped" | "no_receiver";

export type SendTargetState =
  | {
      readonly recipientState: SessionState;
      readonly state: Exclude<ConnectionState, "no_receiver">;
    }
  | {
      readonly recipientState?: undefined;
      readonly state: "no_receiver";
    };

export type SendResult = {
  readonly envelope: Envelope;
  readonly recipient: string;
  readonly confirmed: boolean;
  readonly lastSeen?: number;
  readonly duplicate: boolean;
  readonly keyTaken?: undefined;
} & SendTargetState;

export type PublishResult = {
  readonly envelope: Envelope;
  readonly holder?: string;
  readonly holderState?: SessionState;
  readonly lastSeen?: number;
  readonly recipients?: number;
  readonly recipientsConnected?: number;
  readonly kept?: boolean;
  readonly keptReason?: z.infer<typeof PublishResponseSchema>["kept_reason"];
  readonly keptUntil?: number;
  readonly keyTaken?: undefined;
};

function refusalStateText(parsed: z.infer<typeof ErrorWireSchema>): string {
  const state = parsed.holder_state ?? parsed.state;
  if (state === undefined) return "";
  const who = parsed.holder === undefined ? "That session" : `Holder ${parsed.holder}`;
  const seen =
    parsed.last_seen === undefined || parsed.last_seen <= 0
      ? ""
      : `, last seen ${new Date(parsed.last_seen).toISOString()}`;
  const sentences = [`${who} is ${state}${seen}.`];
  if (state === "unresponsive") sentences.push(UNRESPONSIVE_RULE);
  return ` ${sentences.join(" ")}`;
}

export class EnvoyApiError extends Error {
  readonly name = "EnvoyApiError";
  readonly expected: readonly string[] | undefined;
  readonly code: string | undefined;
  readonly reason: string | undefined;
  readonly holder: string | undefined;
  readonly sessionState: SessionState | undefined;
  readonly lastSeen: number | undefined;
  readonly claimReleased: boolean | undefined;
  readonly retryAfterSeconds: number | undefined;
  readonly refused: readonly string[] | undefined;
  readonly notSent: boolean;
  readonly afterUnanswered: boolean;

  constructor(
    readonly details: {
      readonly method: string;
      readonly url: string;
      readonly status: number;
      readonly responseBody: string;
    },
    shown: {
      readonly tokens?: Tokens;
      readonly redirectTo?: string | undefined;
      readonly afterUnanswered?: boolean;
    } = {}
  ) {
    let parsed: z.infer<typeof ErrorWireSchema> | undefined;
    try {
      const result = ErrorWireSchema.safeParse(JSON.parse(details.responseBody));
      if (result.success) parsed = result.data;
    } catch {}
    const redirected =
      shown.redirectTo === undefined
        ? ""
        : ` (a redirect to ${shown.redirectTo}, which this client does not follow)`;
    const notSentAnswer =
      details.status === 503 && parsed?.error.startsWith(`${MESSAGE_NOT_SENT_PREFIX}: `) === true;
    const earlier =
      notSentAnswer && shown.afterUnanswered === true
        ? " An earlier attempt got no answer, a 5xx or a 408, so that attempt may have stored the message."
        : "";
    super(
      parsed === undefined
        ? `${details.method} ${details.url} failed with ${details.status}${redirected}: ${bodyForText(details.responseBody, shown.tokens ?? "", "the listener's error JSON")}`
        : `${parsed.error}${parsed.reason === undefined ? "" : ` (reason: ${parsed.reason})`}${parsed.expected === undefined ? "" : ` (expected: ${parsed.expected.join(", ")})`}${refusalStateText(parsed)}${earlier}`
    );
    this.expected = parsed?.expected;
    this.code = parsed?.code;
    this.reason = parsed?.reason;
    this.holder = parsed?.holder;
    this.sessionState = parsed?.holder_state ?? parsed?.state;
    this.lastSeen = parsed?.last_seen;
    this.claimReleased = parsed?.claim_released;
    this.retryAfterSeconds = parsed?.retry_after_seconds;
    this.refused = parsed?.refused;
    this.afterUnanswered = shown.afterUnanswered === true;
    this.notSent = notSentAnswer && !this.afterUnanswered;
  }
}

export function isBusUnanswered(error: unknown): boolean {
  return (
    error instanceof EnvoyApiError &&
    error.details.status === 503 &&
    error.message.startsWith(BUS_UNANSWERED_PREFIX)
  );
}

const mintedDedupeKey = new RegExp(MINTED_DEDUPE_KEY_PATTERN);

export class EnvoySendUnconfirmedError extends Error {
  override readonly name = "EnvoySendUnconfirmedError";
  readonly resendSafe: boolean;

  constructor(
    readonly targetSessionID: string,
    readonly idempotencyKey: string,
    readonly attempts: number,
    readonly last: unknown
  ) {
    const got =
      last instanceof EnvoyApiError
        ? `the listener answered ${last.details.status} (${last.message})`
        : `the listener did not answer (${last instanceof Error ? last.message : String(last)})`;
    const tried = attempts === 1 ? "on its only attempt" : `on the last of ${attempts} attempts`;
    const resendSafe = mintedDedupeKey.test(`agent.${targetSessionID.trim()}.${idempotencyKey}`);
    const resend = resendSafe
      ? `Sending it again with idempotency_key ${idempotencyKey} within ` +
        `${DELIVERY_DUPLICATE_WINDOW_HOURS} hours is the safe resend: Envoy drops it as ` +
        "a repeat if the first copy arrived (a recipient that restarted in between can rarely " +
        "see it twice)."
      : `Envoy cannot recognise a resend under idempotency_key ${idempotencyKey} as a repeat ` +
        "(the key is not a lower-case UUID, or the session id holds a dot): ask the recipient " +
        "whether it arrived before sending it again.";
    super(
      `The send to ${targetSessionID} is not confirmed delivered: ${got} ${tried}. It may or may ` +
        `not have arrived. ${resend}`,
      { cause: last }
    );
    this.resendSafe = resendSafe;
  }
}

export type EnvoyClient = {
  readonly getInterest: (sessionID: string) => Promise<Interest>;
  readonly send: (input: SendInput) => Promise<SendResult | KeyTakenResult>;
  readonly publish: (input: PublishInput) => Promise<PublishResult | KeyTakenResult>;
  readonly getRole: (role: string) => Promise<RoleInfo>;
  readonly listSessions: (input?: ListSessionsInput) => Promise<readonly SessionInfo[]>;
};

export type EnvoyCall = keyof EnvoyClient;

const STOP_GATE: { readonly [Call in EnvoyCall]: "refused" | "sent" } = {
  getInterest: "refused",
  getRole: "refused",
  send: "sent",
  publish: "sent",
  listSessions: "sent",
};

export class EnvoyStoppingError extends Error {
  override readonly name = "EnvoyStoppingError";

  constructor(
    readonly call: EnvoyCall,
    method: string,
    url: string
  ) {
    super(
      `this session is stopping, so it sends the listener nothing: ${method} ${url} was not sent`
    );
  }
}

export class EnvoyUnreachedError extends Error {
  override readonly name = "EnvoyUnreachedError";
}

export class EnvoyUnansweredError extends Error {
  override readonly name: string = "EnvoyUnansweredError";
}

export class EnvoyCredentialError extends EnvoyUnansweredError {
  override readonly name = "EnvoyCredentialError";
}

export class EnvoyNoAnswerError extends Error {
  override readonly name = "EnvoyNoAnswerError";
}

export function mayHaveReachedListener(error: unknown): boolean {
  if (error instanceof EnvoyApiError) return mayHaveReachedServer(error.details.status);
  return error instanceof EnvoyUnansweredError;
}

export function lastAnswerOf(error: unknown): EnvoyApiError | undefined {
  if (error instanceof Error && error.cause instanceof EnvoyApiError) return error.cause;
  return error instanceof EnvoyApiError ? error : undefined;
}

type RetryEnd = "failed" | "was refused";

function outlasting(earlier: unknown, retry: RetryEnd, error: unknown): unknown {
  if (earlier instanceof Error) {
    earlier.message += `; the retry ${retry}: ${messageFor(error)}`;
    earlier.cause = error;
  }
  return earlier;
}

type RequestOptions = {
  readonly timeoutMs?: number;
  readonly retry?: boolean;
  readonly onUnanswered?: () => void;
  readonly onNotSent?: () => void;
  readonly onAttempt?: () => void;
  readonly unansweredStands?: boolean;
  readonly actingSession?: string;
  readonly readsKeyTaken?: boolean;
};

type AttemptOutcome =
  | { readonly response: Response; readonly body: string }
  | { readonly unanswered: unknown }
  | { readonly reachedNothing: unknown }
  | { readonly notSent: unknown }
  | { readonly stopping: true };

export function resolveCallTiming(
  config: Pick<EnvoyClientConfig, "timeoutMs" | "retry" | "retryDelayMs">
): {
  timeoutMs: number;
  attempts: number;
  retryDelayMs: number;
} {
  return {
    timeoutMs: config.timeoutMs ?? LISTENER_CALL_TIMEOUT_MS,
    attempts: config.retry === false ? 1 : LISTENER_CALL_ATTEMPTS,
    retryDelayMs: config.retryDelayMs ?? LISTENER_CALL_RETRY_DELAY_MS,
  };
}

export function createEnvoyClient(config: EnvoyClientConfig): EnvoyClient {
  const baseUrl = holdUrlUserinfo(withoutTrailingSlashes(config.baseUrl));
  const { timeoutMs, attempts, retryDelayMs } = resolveCallTiming(config);
  const retryDraw = config.retryDraw ?? Math.random;

  const credential = config.credential;
  const sent = new SentTokens(5);
  const tokens = (): readonly string[] => sent.with(credential?.secret() ?? "");

  const shown = (url: string): string => requestForText(baseUrl, url, ENVOY_URL_SETTING);

  const answerJson = (raw: string, method: string, path: string): unknown => {
    try {
      return JSON.parse(raw);
    } catch {
      const named = bodyForText(raw, tokens(), "JSON");
      throw new SyntaxError(`${method} ${shown(`${baseUrl}${path}`)} answered with ${named}`);
    }
  };

  const noAnswer = (
    method: string | undefined,
    url: string,
    error: unknown,
    Kind: new (message: string) => Error = Error
  ): Error => new Kind(`${method ?? "GET"} ${shown(url)} got no answer: ${errorClass(error)}`);

  const attemptOnce = async (
    url: string,
    init: RequestInit,
    deadlineMs: number,
    actingSession: string | undefined,
    refusedByStop: () => boolean,
    lastWord: boolean
  ): Promise<AttemptOutcome> => {
    if (refusedByStop()) return { stopping: true };
    let response: Response;
    let unminted: unknown;
    let withoutNotice: (() => void) | undefined;
    const timeout = AbortSignal.timeout(deadlineMs);
    const waited = credentialDeadline(timeout, deadlineMs);
    try {
      const headers = new Headers(init.headers);
      let presented: Readonly<Record<string, string>> | undefined;
      try {
        const ready = credential?.headers(init.method ?? "GET", url, actingSession, waited);
        presented = ready instanceof Promise ? await ready : ready;
      } catch (error) {
        unminted = error;
      }
      if (unminted !== undefined && timeout.aborted) return { notSent: unminted };
      if (refusedByStop()) return { stopping: true };
      if (unminted !== undefined && credential?.allowAnonymousFallback === false) {
        return { notSent: unminted };
      }
      if (unminted instanceof TradeUnansweredError && !lastWord) return { notSent: unminted };
      sent.note(presented);
      for (const [name, value] of Object.entries(presented ?? {})) headers.set(name, value);
      if (presented === undefined) {
        const why = unminted === undefined ? config.noCredential : unmintedText(unminted);
        if (why !== undefined) withoutNotice = config.withoutCredential?.(why, actingSession);
      }
      response = await config.fetch(url, {
        ...init,
        headers,
        signal: timeout,
        keepalive: false,
        redirect: "manual",
      });
    } catch (error) {
      if (reachedNothing(error)) return { reachedNothing: error };
      withoutNotice?.();
      return { unanswered: noAnswer(init.method, url, error, EnvoyUnansweredError) };
    }
    withoutNotice?.();
    if (unminted !== undefined && response.status === 401) {
      // Keep the mint error out of the cause: it can quote a setting's value.
      return {
        notSent: new Error(
          `${init.method ?? "GET"} ${shown(url)} answered ${response.status}, and ${unmintedText(unminted)}`
        ),
      };
    }
    try {
      return { response, body: await response.text() };
    } catch (error) {
      if (response.status >= 400 && response.status < 500) {
        return { response, body: `(its body did not arrive: ${errorClass(error)})` };
      }
      return { unanswered: noAnswer(init.method, url, error, EnvoyUnansweredError) };
    }
  };

  const request = async (
    call: EnvoyCall,
    path: string,
    init: RequestInit,
    options: RequestOptions = {}
  ): Promise<string> => {
    const url = `${baseUrl}${path}`;
    const tries = options.retry === false ? 1 : attempts;
    const gated = STOP_GATE[call] === "refused";
    const refusedByStop = (): boolean => gated && config.stopping?.() === true;
    let sent = false;
    let unanswered = false;
    let lastEnd: (() => unknown) | undefined;
    let saidMaybeStored = false;
    let reachedNothingOnly = true;
    for (let attempt = 0; attempt < tries; attempt += 1) {
      options.onAttempt?.();
      const lastAttempt = attempt + 1 >= tries;
      const standing = options.unansweredStands === true && unanswered ? lastEnd : undefined;
      const ended = (retry: RetryEnd, end: () => unknown): (() => unknown) =>
        standing === undefined ? end : () => outlasting(standing(), retry, end());
      const outcome = await attemptOnce(
        url,
        init,
        options.timeoutMs ?? timeoutMs,
        options.actingSession,
        refusedByStop,
        lastAttempt
      );
      if ("stopping" in outcome) {
        if (sent && lastEnd !== undefined) throw lastEnd();
        throw new EnvoyStoppingError(call, init.method ?? "GET", shown(url));
      }
      reachedNothingOnly &&= "reachedNothing" in outcome;
      let end: () => unknown;
      let saysMaybeStored = "unanswered" in outcome;
      if ("unanswered" in outcome) {
        unanswered = true;
        options.onUnanswered?.();
        sent = true;
        end = () => outcome.unanswered;
      } else if ("reachedNothing" in outcome) {
        end = () => {
          options.onNotSent?.();
          return noAnswer(
            init.method,
            url,
            outcome.reachedNothing,
            unanswered
              ? EnvoyUnansweredError
              : reachedNothingOnly
                ? EnvoyUnreachedError
                : EnvoyNoAnswerError
          );
        };
      } else if ("notSent" in outcome) {
        end = () => {
          options.onNotSent?.();
          const notSent = outcome.notSent;
          return unanswered
            ? new EnvoyCredentialError(messageFor(notSent), { cause: notSent })
            : notSent;
        };
      } else {
        const { response, body } = outcome;
        if (response.ok) return body;

        const redacted = tokens();
        const error = new EnvoyApiError(
          {
            method: init.method ?? "GET",
            url: shown(url),
            status: response.status,
            responseBody: body,
          },
          {
            tokens: redacted,
            redirectTo: redirectOrigin(response, url, redacted),
            afterUnanswered: unanswered,
          }
        );
        if (!mayHaveReachedServer(response.status)) {
          throw ended("was refused", () => error)();
        }
        saysMaybeStored = error.code === MAYBE_STORED;
        if (!error.notSent) {
          unanswered = true;
          options.onUnanswered?.();
          sent = true;
        }
        end = () => error;
      }
      lastEnd = saysMaybeStored && !saidMaybeStored ? end : ended("failed", end);
      saidMaybeStored ||= saysMaybeStored;
      if (!lastAttempt) {
        await waitForRetry(Math.round(retryDelayMs / 2 + (retryDraw() * retryDelayMs) / 2));
        continue;
      }
      throw lastEnd();
    }
    throw new Error("Envoy request exhausted retries");
  };

  const postInit = (body: object, options?: RequestOptions): RequestInit => ({
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(options?.readsKeyTaken === true ? { [READS_HEADER]: READS_KEY_TAKEN } : {}),
    },
    body: JSON.stringify(body),
  });

  const post = (call: EnvoyCall, path: string, body: object, options?: RequestOptions) =>
    request(call, path, postInit(body, options), options);

  return {
    getInterest: async (sessionID) =>
      InterestWireSchema.parse(
        answerJson(
          await request("getInterest", `/v1/registry/${encodeURIComponent(sessionID)}`, {}),
          "GET",
          `/v1/registry/${encodeURIComponent(sessionID)}`
        )
      ),
    send: async (input) => {
      const idempotencyKey = input.idempotencyKey ?? crypto.randomUUID();
      const sourceSessionID = input.sourceSessionID;
      const actingSession = sourceSessionID
        ? (taskSubagentOwner(sourceSessionID) ?? sourceSessionID)
        : undefined;
      let unanswered = false;
      let notSent = false;
      let made = 0;
      let response: z.infer<typeof EnvelopeResponseSchema>;
      try {
        const answer = await post(
          "send",
          "/v1/messages/send",
          {
            source: input.source ?? "agent",
            ...sourceSession(input.sourceSessionID),
            target_session: input.targetSessionID,
            message: input.message,
            idempotency_key: idempotencyKey,
            ...messageMetadata(input),
          },
          {
            onUnanswered: () => {
              unanswered = true;
            },
            onAttempt: () => {
              made += 1;
            },
            onNotSent: () => {
              notSent = true;
            },
            ...(actingSession === undefined ? {} : { actingSession, readsKeyTaken: true }),
          }
        );
        const raw = answerJson(answer, "POST", "/v1/messages/send");
        const taken = keyTakenOf(raw);
        if (taken !== undefined) return taken;
        response = EnvelopeResponseSchema.parse(raw);
      } catch (error) {
        const refused =
          notSent ||
          (error instanceof EnvoyApiError && (error.details.status < 500 || error.notSent));
        if (refused && !unanswered) throw error;
        throw new EnvoySendUnconfirmedError(input.targetSessionID, idempotencyKey, made, error);
      }
      const stored = {
        envelope: response,
        recipient: response.recipient ?? input.targetSessionID,
        confirmed: response.recipient !== undefined,
        ...lastSeenOf(response.last_seen),
        duplicate: response.duplicate === true,
      };
      if (response.state === "no_receiver") return { ...stored, state: "no_receiver" };
      return {
        ...stored,
        recipientState: response.recipient_state ?? "live",
        state: response.state === "stopped" ? "stopped" : "connected",
      };
    },
    publish: async (input) => {
      const idempotencyKey = input.idempotencyKey ?? crypto.randomUUID();
      const raw = answerJson(
        await post(
          "publish",
          "/v1/messages/publish",
          {
            source: input.source ?? "agent",
            ...sourceSession(input.sourceSessionID),
            topic: input.topic,
            message: input.message,
            ...(input.payload === undefined ? {} : { payload: input.payload }),
            idempotency_key: idempotencyKey,
            ...messageMetadata(input),
            ...(input.keep === undefined ? {} : { keep: input.keep }),
          },
          {
            unansweredStands: true,
            ...(input.sourceSessionID === undefined || input.sourceSessionID === ""
              ? {}
              : { actingSession: input.sourceSessionID, readsKeyTaken: true }),
          }
        ),
        "POST",
        "/v1/messages/publish"
      );
      const taken = keyTakenOf(raw);
      if (taken !== undefined) return taken;
      const response = PublishResponseSchema.parse(raw);
      return {
        envelope: response,
        ...(response.holder === undefined ? {} : { holder: response.holder }),
        ...(response.holder_state === undefined ? {} : { holderState: response.holder_state }),
        ...lastSeenOf(response.last_seen),
        ...(response.recipients === undefined ? {} : { recipients: response.recipients }),
        ...(response.recipients_connected === undefined
          ? {}
          : { recipientsConnected: response.recipients_connected }),
        ...(response.kept === undefined ? {} : { kept: response.kept }),
        ...(response.kept_reason === undefined ? {} : { keptReason: response.kept_reason }),
        ...(response.kept_until === undefined ? {} : { keptUntil: response.kept_until }),
      };
    },
    getRole: async (role) =>
      RoleWireSchema.parse(
        answerJson(
          await request("getRole", `/v1/roles/${encodeURIComponent(role)}`, { method: "GET" }),
          "GET",
          `/v1/roles/${encodeURIComponent(role)}`
        )
      ),
    listSessions: async (input = {}) => {
      const search = new URLSearchParams();
      if (input.directory !== undefined) search.set("dir", input.directory);
      if (input.title !== undefined) search.set("title", input.title);
      if (input.include !== undefined) search.set("include", input.include);
      const query = search.size === 0 ? "" : `?${search.toString()}`;
      return SessionWireSchema.array().parse(
        answerJson(
          await request("listSessions", `/v1/sessions${query}`, {}),
          "GET",
          `/v1/sessions${query}`
        )
      );
    },
  };
}

function waitForRetry(delayMs: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, delayMs);
  return promise;
}

function messageMetadata(input: MessageMetadataInput) {
  return {
    ...(input.inReplyTo === undefined ? {} : { in_reply_to: input.inReplyTo }),
    ...(input.supersedes === undefined ? {} : { supersedes: input.supersedes }),
    ...(input.urgency === undefined ? {} : { urgency: input.urgency }),
    ...(input.expectsReply === undefined ? {} : { expects_reply: input.expectsReply }),
    ...(input.expiresAt === undefined ? {} : { expires_at: input.expiresAt }),
  };
}

function sourceSession(sessionID: string | undefined) {
  return sessionID === undefined || sessionID === "" ? {} : { source_session: sessionID };
}

function lastSeenOf(lastSeen: number | undefined) {
  return lastSeen === undefined || lastSeen <= 0 ? {} : { lastSeen };
}
