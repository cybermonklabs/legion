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
  type TranscriptSources,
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
import { inInterestTurn } from "./interest-turns";
import { machineID, machineLabel } from "./machine";
import { taskSubagentOwner } from "./task-subagent-address";
import type { TmuxPlace } from "./tmux-place";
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
  topics: z.array(z.string()),
  updated_at: z.number().int().optional(),
  warnings: z.array(z.string()).optional(),
});

const GapKeyWireSchema = z.object({
  stream_id: z.string().min(1),
  sequence: z.number().int().positive().max(Number.MAX_SAFE_INTEGER),
});

const DeliveryAnswerWireSchema = z
  .object({
    mode: z.literal("consumer"),
    subject: z.string().min(1),
    stream_id: z.string(),
    gap: z.boolean(),
    consumer_start: z.number().int().nonnegative().optional(),
    gap_key: GapKeyWireSchema.optional(),
  })
  .refine((answer) => answer.gap_key === undefined || answer.gap);

const StringListWireSchema = z
  .array(z.string())
  .nullish()
  .transform((list) => list ?? []);

const RoleSetWireSchema = InterestWireSchema.extend({
  warnings: StringListWireSchema,
  holder_epoch: z.number().int().positive().optional(),
});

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

const RoleHeldWireSchema = /* @__PURE__ */ lazySchema("RoleHeldWireSchema", () =>
  z.object({
    error: z.string(),
    role: z.string(),
    holder: z.string().optional(),
  })
);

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

const NOTHING_STORED: ReadonlySet<string | undefined> = new Set([
  "stream_full",
  "not_sent",
  "bus_unanswered",
  "listener_stopping",
  "service_starting",
  "role_pass_busy",
  "role_pass_unavailable",
  "role_view_not_ready",
  "refilling",
  "private_projects_unknown",
  "repositories_unknown",
  "identity_unchecked",
  "broker_unreachable",
  "token_unchecked",
]);

const STORE_UNKNOWN: ReadonlySet<string | undefined> = new Set([
  MAYBE_STORED,
  "stored_copy_unread",
  "store_conflict",
]);

const NO_LISTENER_STATUSES: ReadonlySet<number> = new Set([408, 502, 503, 504]);

const ROLE_DELIVERY_FAILED = "delivery_failed";

export const SEND_WAIT_MS = 120_000;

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
  readonly sendWaitMs?: number | undefined;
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

export type DeliveryAnswer = z.infer<typeof DeliveryAnswerWireSchema>;

export type SubscribeResult = Interest & {
  readonly delivery: DeliveryAnswer;
  readonly subagentDirect?: true;
  readonly registrationProof?: string;
  readonly registrationProofOrder?: RegistrationProofOrder;
};

export type RegistrationProofOrder = Readonly<{ revision: bigint; bucket: string }>;

export interface ResumePoint {
  readonly stream_id: string;
  readonly seq: number;
}

export type EnvoyGapKey = {
  readonly stream_id: string;
  readonly sequence: number;
};

export interface DeliveryRequest {
  readonly consumer: true;
  readonly epoch: string;
  readonly resume?: ResumePoint;
  readonly confirms_gap?: boolean;
  readonly confirmed_gap?: EnvoyGapKey;
}

const DeliveryRefusalSchema = /* @__PURE__ */ lazySchema("DeliveryRefusalSchema", () =>
  z.object({
    mode: z.string(),
    reason: z.string().optional(),
  })
);

const DELIVERY_UNREADABLE = "answered a delivery field this build cannot read";

function hasRegistrationProof(body: unknown): body is Record<"registration_proof", unknown> {
  return typeof body === "object" && body !== null && "registration_proof" in body;
}

export function parseSubscribeAnswer(body: unknown): SubscribeResult {
  const interest = InterestWireSchema.parse(body);
  const raw =
    typeof body === "object" && body !== null && "delivery" in body ? body.delivery : undefined;
  if (raw === undefined || raw === null) {
    throw new Error(
      `the listener answered no delivery for ${interest.session_id}: it predates session consumers, and a session receives only what its own consumer holds`
    );
  }
  const delivery = DeliveryAnswerWireSchema.safeParse(raw);
  if (!delivery.success) {
    const named = DeliveryRefusalSchema.safeParse(raw);
    const said = named.success
      ? `answered delivery mode ${named.data.mode}${named.data.reason === undefined ? "" : ` (${named.data.reason})`}`
      : DELIVERY_UNREADABLE;
    throw new Error(
      `the listener gave ${interest.session_id} no consumer: it ${said}, and a session receives only what its own consumer holds`
    );
  }
  const capability =
    typeof body === "object" && body !== null && "subagent_direct" in body
      ? body.subagent_direct
      : undefined;
  if (capability !== undefined && typeof capability !== "boolean") {
    throw new Error("the listener answered an invalid subagent_direct capability");
  }
  const result: SubscribeResult = {
    ...interest,
    delivery: delivery.data,
    ...(capability === true ? { subagentDirect: true } : {}),
  };
  if (hasRegistrationProof(body)) {
    const proof = body.registration_proof;
    if (typeof proof === "string" && /^[A-Za-z0-9_-]{43}$/.test(proof)) {
      Object.defineProperty(result, "registrationProof", { value: proof });
    }
  }
  if (
    typeof body === "object" &&
    body !== null &&
    "registration_proof_revision" in body &&
    "registration_proof_bucket" in body
  ) {
    const revision = body.registration_proof_revision;
    const bucket = body.registration_proof_bucket;
    if (
      typeof revision === "string" &&
      /^(0|[1-9][0-9]{0,19})$/.test(revision) &&
      typeof bucket === "string" &&
      /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(bucket)
    ) {
      const sequence = BigInt(revision);
      if (sequence <= 0xffff_ffff_ffff_ffffn) {
        Object.defineProperty(result, "registrationProofOrder", {
          value: { revision: sequence, bucket },
        });
      }
    }
  }
  return result;
}

function registrationRefusal(body: string, proof: string | undefined): string {
  try {
    const raw: unknown = JSON.parse(body);
    if (!hasRegistrationProof(raw)) {
      const refusal = ErrorWireSchema.safeParse(raw);
      if (refusal.success) {
        const safe = JSON.stringify(refusal.data);
        if (!proof || !safe.includes(proof)) return safe;
      }
    }
  } catch {}
  return "";
}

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

export type SubscribeInput = {
  readonly sessionID: string;
  readonly directory: string;
  readonly topics: readonly string[];
  readonly exactTopics?: boolean;
  readonly port: number;
  readonly title: string;
  readonly capabilities?: readonly string[];
  readonly driving: boolean;
  readonly selfSubscribed?: boolean;
  readonly delivery: DeliveryRequest;
  readonly clientInstanceID?: string;
  readonly registrationProof?: string;
  readonly plugin: { readonly name: string; readonly version: string };
  readonly transcriptSources: TranscriptSources;
  readonly place?: TmuxPlace;
  readonly fenced?: () => boolean;
  readonly onUnanswered?: () => void;
};

export function newClientInstanceID(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0")
  ).join("");
}

export type UnsubscribeInput = {
  readonly sessionID: string;
  readonly topics: readonly string[];
  readonly exactTopics?: boolean;
  readonly shortRegistryKeys?: ReadonlyMap<string, string> | undefined;
  readonly exactShortKeys?: Iterable<string> | undefined;
  readonly clientInstanceID?: string;
  readonly holderEpochs?: Readonly<Record<string, number>>;
};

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

export type SendPatience = { readonly signal?: AbortSignal | undefined };

export type SendInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly targetSessionID: string;
    readonly message: string;
    readonly idempotencyKey?: string;
    readonly patient?: SendPatience;
  };

export type PublishInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly topic: string;
    readonly message: string;
    readonly payload?: string;
    readonly idempotencyKey?: string;
    readonly keep?: boolean;
    readonly patient?: SendPatience;
  };

export type RoleClaimRetryState = {
  conditioned: boolean;
  legacy: boolean;
  unanswered?: true;
  previousSessionID?: string;
};

export type SetRoleInput = {
  readonly sessionID: string;
  readonly role: string;
  readonly retryUnansweredConditionally?: boolean;
  readonly retryState?: RoleClaimRetryState;
  readonly soft?: boolean;
  readonly previousSessionID?: string;
  readonly clientInstanceID?: string;
  /** Cancels this role claim's request and retries without stopping the Envoy client. */
  readonly signal?: AbortSignal | undefined;
};

export const UNNAMED_HOLDER = "another session";

export type SetRoleResult =
  | {
      readonly claimed: true;
      readonly interest: Interest;
      readonly warnings: readonly string[];
      readonly holderEpoch?: number;
    }
  | { readonly claimed: false; readonly holder: string; readonly conditioned?: true };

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
  readonly saysNotSent: boolean;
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
      readonly roleClaim?: boolean;
      readonly message?: boolean;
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
      (details.status === 503 &&
        (parsed?.error.startsWith(`${MESSAGE_NOT_SENT_PREFIX}: `) === true ||
          (shown.roleClaim === true && parsed?.code === "role_claim_not_written") ||
          (shown.message === true && NOTHING_STORED.has(parsed?.code)))) ||
      (shown.message === true && details.status === 504 && parsed?.reason === ROLE_DELIVERY_FAILED);
    const earlier =
      notSentAnswer && shown.afterUnanswered === true
        ? shown.roleClaim === true
          ? " An earlier role claim may have landed."
          : " An earlier attempt got no answer, a 5xx or a 408, so that attempt may have stored the message."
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
    this.saysNotSent = notSentAnswer;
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

function lastTry(attempts: number, last: unknown): string {
  const got =
    last instanceof EnvoyApiError
      ? `the listener answered ${last.details.status} (${last.message})`
      : `the listener did not answer (${last instanceof Error ? last.message : String(last)})`;
  return `${got} ${attempts === 1 ? "on its only attempt" : `on the last of ${attempts} attempts`}`;
}

export class EnvoySendUnconfirmedError extends Error {
  override readonly name = "EnvoySendUnconfirmedError";
  readonly resendSafe: boolean;

  constructor(
    readonly targetSessionID: string,
    readonly idempotencyKey: string,
    readonly attempts: number,
    readonly last: unknown
  ) {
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
      `The send to ${targetSessionID} is not confirmed delivered: ${lastTry(attempts, last)}. It may or may ` +
        `not have arrived. ${resend}`,
      { cause: last }
    );
    this.resendSafe = resendSafe;
  }
}

export class EnvoyPublishUnconfirmedError extends Error {
  override readonly name = "EnvoyPublishUnconfirmedError";

  constructor(
    readonly topic: string,
    readonly attempts: number,
    readonly last: unknown
  ) {
    super(
      `The publish to ${topic} may have been sent: ${lastTry(attempts, last)}. A new publish gets a ` +
        "new key, so its message can arrive twice: ask a reader of the topic before you publish it again.",
      { cause: last }
    );
  }
}

export class EnvoyNotSentError extends Error {
  override readonly name = "EnvoyNotSentError";

  constructor(
    readonly to: string,
    readonly attempts: number,
    waitedMs: number,
    readonly last: unknown
  ) {
    super(
      `Not sent to ${to}: Envoy stored nothing in ${attempts} attempts over ` +
        `${Math.round(waitedMs / 1_000)} s, and none of them arrives later. ` +
        `The last attempt: ${messageFor(last)}`,
      { cause: last }
    );
  }
}

export type EnvoyClient = {
  readonly subscribe: (input: SubscribeInput) => Promise<SubscribeResult>;
  readonly unsubscribe: (input: UnsubscribeInput) => Promise<void>;
  readonly getInterest: (sessionID: string) => Promise<Interest>;
  readonly send: (input: SendInput) => Promise<SendResult | KeyTakenResult>;
  readonly publish: (input: PublishInput) => Promise<PublishResult | KeyTakenResult>;
  readonly unregisterSession: (input: {
    readonly sessionID: string;
    readonly clientInstanceID?: string;
    readonly timeoutMs?: number;
  }) => Promise<void>;
  readonly setRole: (input: SetRoleInput) => Promise<SetRoleResult>;
  readonly getRole: (role: string) => Promise<RoleInfo>;
  readonly listSessions: (input?: ListSessionsInput) => Promise<readonly SessionInfo[]>;
};

export type EnvoyCall = keyof EnvoyClient | "handBack";

const STOP_GATE: { readonly [Call in EnvoyCall]: "refused" | "sent" } = {
  subscribe: "refused",
  unsubscribe: "refused",
  getInterest: "refused",
  setRole: "refused",
  getRole: "refused",
  unregisterSession: "sent",
  handBack: "sent",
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

export const LATE_ROLE_CLAIM_MS = SESSION_LIVE_WINDOW_MS;

export function roleClaimMayLand(error: unknown): boolean {
  if (error instanceof EnvoyApiError) {
    return error.afterUnanswered || (!error.notSent && mayHaveReachedListener(error));
  }
  return mayHaveReachedListener(error);
}

function sendsAgain(error: unknown): boolean {
  if (error instanceof EnvoyApiError) {
    if (error.saysNotSent || STORE_UNKNOWN.has(error.code)) return true;
    return error.code === undefined && NO_LISTENER_STATUSES.has(error.details.status);
  }
  if (error instanceof EnvoyCredentialError) return false;
  return (
    error instanceof EnvoyUnansweredError ||
    error instanceof EnvoyUnreachedError ||
    error instanceof EnvoyNoAnswerError
  );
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

const handBacks = new WeakMap<
  Pick<EnvoyClient, "unsubscribe">,
  (input: UnsubscribeInput) => Promise<void>
>();

export function stopHandBack(
  client: Pick<EnvoyClient, "unsubscribe">
): (input: UnsubscribeInput) => Promise<void> {
  return handBacks.get(client) ?? ((input) => client.unsubscribe(input));
}

type RequestOptions = {
  readonly timeoutMs?: number;
  readonly retry?: boolean;
  readonly registrationProof?: string;
  readonly afterUnanswered?: boolean;
  readonly afterReached?: boolean;
  readonly onUnanswered?: () => void;
  readonly onNotSent?: () => void;
  readonly onAttempt?: () => void;
  readonly busUnansweredStands?: boolean;
  readonly unansweredStands?: boolean;
  readonly actingSession?: string;
  readonly readsKeyTaken?: boolean;
  readonly lastWord?: boolean;
  readonly fenced?: () => boolean;
  readonly signal?: AbortSignal | undefined;
  readonly untilCancelled?: AbortSignal | undefined;
};

type MessagePosted = {
  readonly attempts: number;
  readonly unanswered: boolean;
  readonly notSent: boolean;
} & (
  | { readonly answer: string }
  | { readonly error: unknown; readonly waitedMs: number; readonly gaveUp?: true }
);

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
  const interestWaitMs = (attempts + 1) * timeoutMs + (attempts - 1) * retryDelayMs;
  const retryDraw = config.retryDraw ?? Math.random;
  const jittered = (delayMs: number): number =>
    Math.round(delayMs / 2 + (retryDraw() * delayMs) / 2);
  const sendWaitMs = config.sendWaitMs ?? SEND_WAIT_MS;

  const credential = config.credential;
  const sent = new SentTokens(5);
  const tokens = (): readonly string[] => sent.with(credential?.secret() ?? "");

  const shown = (url: string): string => requestForText(baseUrl, url, ENVOY_URL_SETTING);

  const answerJson = (raw: string, method: string, path: string, privateBody = false): unknown => {
    try {
      return JSON.parse(raw);
    } catch {
      const named = privateBody
        ? "unreadable registration JSON"
        : bodyForText(raw, tokens(), "JSON");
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
    const deadline = init.signal ? AbortSignal.any([timeout, init.signal]) : timeout;
    const waited = credentialDeadline(deadline, deadlineMs);
    try {
      const headers = new Headers(init.headers);
      let presented: Readonly<Record<string, string>> | undefined;
      try {
        const ready = credential?.headers(init.method ?? "GET", url, actingSession, waited);
        presented = ready instanceof Promise ? await ready : ready;
      } catch (error) {
        unminted = error;
      }
      if (unminted !== undefined && deadline.aborted) return { notSent: unminted };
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
        signal: deadline,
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
    const refusedByStop = (): boolean =>
      (gated && config.stopping?.() === true) ||
      options.fenced?.() === true ||
      options.signal?.aborted === true;
    const cancelled = (): boolean => options.untilCancelled?.aborted === true;
    let busUnanswered: EnvoyApiError | undefined;
    let sent = false;
    let unanswered = options.afterUnanswered === true;
    let lastEnd: (() => unknown) | undefined;
    let saidMaybeStored = false;
    let reachedNothingOnly = options.afterReached !== true;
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
        lastAttempt && options.lastWord !== false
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
        end = () => busUnanswered ?? outcome.unanswered;
      } else if ("reachedNothing" in outcome) {
        end = () => {
          options.onNotSent?.();
          if (busUnanswered !== undefined) return busUnanswered;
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
          if (busUnanswered !== undefined) return busUnanswered;
          const notSent = outcome.notSent;
          return unanswered
            ? new EnvoyCredentialError(messageFor(notSent), { cause: notSent })
            : notSent;
        };
      } else {
        const { response, body } = outcome;
        if (response.ok) return body;

        const proof = options.registrationProof;
        const redacted = proof ? [...tokens(), proof] : tokens();
        const error = new EnvoyApiError(
          {
            method: init.method ?? "GET",
            url: shown(url),
            status: response.status,
            responseBody: call === "subscribe" ? registrationRefusal(body, proof) : body,
          },
          {
            tokens: redacted,
            redirectTo: redirectOrigin(response, url, redacted),
            afterUnanswered: unanswered,
            roleClaim: call === "setRole",
            message: call === "send" || call === "publish",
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
        if (options.busUnansweredStands === true && isBusUnanswered(error)) busUnanswered = error;
        end = () => (error.reason === undefined ? (busUnanswered ?? error) : error);
      }
      lastEnd = saysMaybeStored && !saidMaybeStored ? end : ended("failed", end);
      saidMaybeStored ||= saysMaybeStored;
      if (!lastAttempt && !cancelled()) {
        await waitForRetry(jittered(retryDelayMs), options.signal);
        if (!cancelled()) continue;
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
    ...(options?.signal === undefined ? {} : { signal: options.signal }),
  });

  const post = (call: EnvoyCall, path: string, body: object, options?: RequestOptions) =>
    request(call, path, postInit(body, options), options);

  const postMessage = async (
    call: "send" | "publish",
    body: object,
    patient: SendPatience | undefined,
    options: RequestOptions
  ): Promise<MessagePosted> => {
    const began = performance.now();
    const posted = { attempts: 0, unanswered: false, notSent: false };
    for (let round = 0; ; round += 1) {
      posted.notSent = false;
      try {
        const answer = await post(call, `/v1/messages/${call}`, body, {
          ...options,
          ...(round === 0 ? {} : { retry: false }),
          untilCancelled: patient?.signal,
          afterUnanswered: posted.unanswered,
          onAttempt: () => {
            posted.attempts += 1;
          },
          onUnanswered: () => {
            posted.unanswered = true;
          },
          onNotSent: () => {
            posted.notSent = true;
          },
        });
        return { ...posted, answer };
      } catch (error) {
        const failed = { ...posted, error, waitedMs: performance.now() - began };
        if (patient === undefined || !sendsAgain(error)) return failed;
        const pause = jittered(retryDelayMs * Math.min(4 * 2 ** round, 20));
        const lastTryFits = failed.waitedMs + pause + timeoutMs <= sendWaitMs;
        if (!lastTryFits || !(await pausedFor(pause, patient.signal))) {
          return { ...failed, gaveUp: true };
        }
      }
    }
  };

  const postInTurn = (
    call: "subscribe" | "unsubscribe",
    sessionID: string,
    body: object,
    options: RequestOptions
  ): Promise<string> => {
    const path = `/v1/interests/${call}`;
    const init = postInit(body, options);
    const send = () => request(call, path, init, options);
    if (config.stopping?.() === true) return send();
    return inInterestTurn(
      {
        call,
        fetch: config.fetch,
        sessionID,
        waitMs: interestWaitMs,
        waitedOut: () =>
          new EnvoyUnreachedError(
            `POST ${shown(`${baseUrl}${path}`)} was not sent: this session's earlier calls to the listener were not over after ${interestWaitMs} ms`
          ),
      },
      send
    );
  };

  const subscribeBody = (input: SubscribeInput) => ({
    session_id: input.sessionID,
    dir: input.directory,
    ...(input.registrationProof === undefined
      ? {}
      : { registration_proof: input.registrationProof }),
    topics: input.exactTopics ? input.topics : expandSubscriptionTopics(input.topics),
    port: input.port,
    title: input.title,
    ...(input.capabilities === undefined ? {} : { capabilities: input.capabilities }),
    driving: input.driving,
    ...(input.selfSubscribed === undefined ? {} : { self_subscribed: input.selfSubscribed }),
    delivery: input.delivery,
    ...(input.clientInstanceID === undefined ? {} : { client_instance_id: input.clientInstanceID }),
    host: machineID(),
    machine_label: machineLabel(),
    ...(input.place === undefined ? {} : { tmux_place: input.place }),
    plugin: input.plugin.name,
    plugin_version: input.plugin.version,
    transcript_sources: input.transcriptSources,
  });

  const removeTopics = async (
    call: "unsubscribe" | "handBack",
    input: UnsubscribeInput
  ): Promise<void> => {
    const topics = input.exactTopics ? input.topics : expandSubscriptionTopics(input.topics);
    let shortKeys = input.exactShortKeys === undefined ? undefined : new Set(input.exactShortKeys);
    if (topics.length === 0 && shortKeys?.size === 0) return;
    if (input.shortRegistryKeys !== undefined) {
      for (const topic of topics) {
        const key = input.shortRegistryKeys.get(topic);
        if (key !== undefined) {
          shortKeys ??= new Set();
          shortKeys.add(key);
        }
      }
    }
    const body = {
      session_id: input.sessionID,
      topics: shortKeys === undefined ? topics : [...topics, ...shortKeys],
      ...(input.clientInstanceID === undefined
        ? {}
        : { client_instance_id: input.clientInstanceID }),
      ...(input.holderEpochs === undefined ? {} : { holder_epochs: input.holderEpochs }),
    };
    const options = { actingSession: input.sessionID, busUnansweredStands: true };
    if (call === "handBack") await post(call, "/v1/interests/unsubscribe", body, options);
    else await postInTurn(call, input.sessionID, body, options);
  };

  const client: EnvoyClient = {
    subscribe: async (input) => {
      const body = answerJson(
        await postInTurn("subscribe", input.sessionID, subscribeBody(input), {
          actingSession: input.sessionID,
          busUnansweredStands: true,
          ...(input.fenced === undefined ? {} : { fenced: input.fenced }),
          ...(input.onUnanswered === undefined ? {} : { onUnanswered: input.onUnanswered }),
          ...(input.registrationProof !== undefined && {
            registrationProof: input.registrationProof,
          }),
        }),
        "POST",
        "/v1/interests/subscribe",
        true
      );
      try {
        return parseSubscribeAnswer(body);
      } catch (error) {
        if (input.registrationProof !== undefined || hasRegistrationProof(body))
          throw new Error("the listener gave an unreadable registration answer");
        throw error;
      }
    },
    unsubscribe: (input) => removeTopics("unsubscribe", input),
    getInterest: async (sessionID) =>
      InterestWireSchema.parse(
        answerJson(
          await request("getInterest", `/v1/interests/${sessionID}`, {}),
          "GET",
          `/v1/interests/${sessionID}`
        )
      ),
    send: async (input) => {
      const idempotencyKey = input.idempotencyKey ?? crypto.randomUUID();
      const sourceSessionID = input.sourceSessionID;
      const actingSession = sourceSessionID
        ? (taskSubagentOwner(sourceSessionID) ?? sourceSessionID)
        : undefined;
      const posted = await postMessage(
        "send",
        {
          source: input.source ?? "agent",
          ...sourceSession(input.sourceSessionID),
          target_session: input.targetSessionID,
          message: input.message,
          idempotency_key: idempotencyKey,
          ...messageMetadata(input),
        },
        input.patient,
        actingSession === undefined ? {} : { actingSession, readsKeyTaken: true }
      );
      const unconfirmed = (last: unknown) =>
        new EnvoySendUnconfirmedError(input.targetSessionID, idempotencyKey, posted.attempts, last);
      if ("error" in posted) {
        const { error } = posted;
        const refused =
          posted.notSent ||
          (error instanceof EnvoyApiError && (error.details.status < 500 || error.notSent));
        if (!refused || posted.unanswered) throw unconfirmed(error);
        if (posted.gaveUp !== true) throw error;
        throw new EnvoyNotSentError(input.targetSessionID, posted.attempts, posted.waitedMs, error);
      }
      let response: z.infer<typeof EnvelopeResponseSchema>;
      try {
        const raw = answerJson(posted.answer, "POST", "/v1/messages/send");
        const taken = keyTakenOf(raw);
        if (taken !== undefined) return taken;
        response = EnvelopeResponseSchema.parse(raw);
      } catch (error) {
        throw unconfirmed(error);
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
      const posted = await postMessage(
        "publish",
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
        input.patient,
        {
          unansweredStands: input.patient === undefined,
          ...(input.sourceSessionID === undefined || input.sourceSessionID === ""
            ? {}
            : { actingSession: input.sourceSessionID, readsKeyTaken: true }),
        }
      );
      if ("error" in posted) {
        if (input.patient === undefined) throw posted.error;
        if (posted.unanswered) {
          throw new EnvoyPublishUnconfirmedError(input.topic, posted.attempts, posted.error);
        }
        if (posted.gaveUp !== true) throw posted.error;
        throw new EnvoyNotSentError(input.topic, posted.attempts, posted.waitedMs, posted.error);
      }
      const raw = answerJson(posted.answer, "POST", "/v1/messages/publish");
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
    unregisterSession: async (input) => {
      const query =
        input.clientInstanceID === undefined
          ? ""
          : `?client_instance_id=${encodeURIComponent(input.clientInstanceID)}`;
      await request(
        "unregisterSession",
        `/v1/sessions/${encodeURIComponent(input.sessionID)}${query}`,
        { method: "DELETE" },
        {
          actingSession: input.sessionID,
          ...(input.timeoutMs === undefined
            ? {}
            : { timeoutMs: Math.max(1, input.timeoutMs), retry: false }),
        }
      );
    },
    setRole: async (input) => {
      const soft = input.soft === true;
      const retryState: RoleClaimRetryState = input.retryState ?? {
        conditioned: false,
        legacy: false,
      };
      if (
        input.retryUnansweredConditionally === true &&
        retryState.previousSessionID === undefined
      ) {
        retryState.previousSessionID = input.previousSessionID ?? "";
      }
      const previous =
        input.retryUnansweredConditionally === true
          ? (retryState.previousSessionID ?? "")
          : (input.previousSessionID ?? "");
      const body: {
        session_id: string;
        role: string;
        soft?: true;
        previous_session_id?: string;
        client_instance_id?: string;
      } = {
        session_id: input.sessionID,
        role: input.role,
        ...(soft ? { soft: true } : {}),
        ...(previous === "" ? {} : { previous_session_id: previous }),
        ...(input.clientInstanceID === undefined
          ? {}
          : { client_instance_id: input.clientInstanceID }),
      };
      let conditioned = retryState.conditioned;
      let raw: string;
      try {
        if (input.retryUnansweredConditionally !== true || retryState.legacy) {
          raw = await post("setRole", "/v1/roles/set", body, {
            actingSession: input.sessionID,
            signal: input.signal,
          });
        } else {
          const ROUND_MS = 5_000;
          const ROUND_WAIT_MAX_MS = 2_000;
          const deadline = performance.now() + 30_000;
          let wait = 250;
          let afterReached = false;
          let afterUnanswered = retryState.unanswered === true;
          for (;;) {
            let unanswered = false;
            let notSent = false;
            const remaining = Math.max(1, Math.ceil(deadline - performance.now()));
            try {
              raw = await post(
                "setRole",
                conditioned ? "/v1/roles/set-if-holder" : "/v1/roles/set",
                conditioned ? { ...body, if_holder_session_id: input.sessionID } : body,
                {
                  actingSession: input.sessionID,
                  signal: input.signal,
                  retry: false,
                  afterUnanswered,
                  afterReached,
                  timeoutMs: Math.min(timeoutMs, remaining, ROUND_MS),
                  lastWord: remaining <= 2 * ROUND_MS + ROUND_WAIT_MAX_MS,
                  onUnanswered: () => {
                    unanswered = true;
                  },
                  onNotSent: () => {
                    notSent = true;
                  },
                }
              );
              break;
            } catch (error) {
              afterReached ||= !(error instanceof EnvoyUnreachedError);
              afterUnanswered ||= unanswered;
              if (unanswered) {
                retryState.conditioned = true;
                retryState.unanswered = true;
              }
              if (conditioned && error instanceof EnvoyApiError && error.details.status === 405) {
                retryState.legacy = true;
                retryState.conditioned = false;
                conditioned = false;
                raw = await post("setRole", "/v1/roles/set", body, {
                  actingSession: input.sessionID,
                  signal: input.signal,
                  afterReached,
                  afterUnanswered,
                });
                break;
              }
              if (conditioned && error instanceof EnvoyApiError && error.details.status === 503) {
                throw error;
              }
              conditioned ||= unanswered;
              const notWritten = error instanceof EnvoyApiError && error.notSent;
              if ((!unanswered && !notSent && !notWritten) || error instanceof EnvoyStoppingError) {
                throw error;
              }
              const left = deadline - performance.now();
              if (left <= 0) throw error;
              await waitForRetry(Math.min(wait, left), input.signal);
              if (performance.now() >= deadline) throw error;
              wait = Math.min(wait * 2, ROUND_WAIT_MAX_MS);
            }
          }
        }
      } catch (error) {
        if (error instanceof EnvoyApiError && error.details.status === 409) {
          let answer: unknown;
          try {
            answer = JSON.parse(error.details.responseBody);
          } catch {
            throw error;
          }
          const held = RoleHeldWireSchema.safeParse(answer);
          if (held.success) {
            return {
              claimed: false,
              holder: held.data.holder ?? UNNAMED_HOLDER,
              ...(conditioned ? { conditioned: true } : {}),
            };
          }
        }
        throw error;
      }
      const {
        warnings,
        holder_epoch: holderEpoch,
        ...interest
      } = RoleSetWireSchema.parse(answerJson(raw, "POST", "/v1/roles/set"));
      return {
        claimed: true,
        interest,
        warnings,
        ...(holderEpoch === undefined ? {} : { holderEpoch }),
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
  handBacks.set(client, (input) => removeTopics("handBack", input));
  return client;
}

async function waitForRetry(delayMs: number, signal?: AbortSignal): Promise<void> {
  signal?.throwIfAborted();
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const timer = setTimeout(resolve, delayMs);
  const abort = () => reject(signal?.reason);
  signal?.addEventListener("abort", abort, { once: true });
  try {
    await promise;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", abort);
  }
}

async function pausedFor(delayMs: number, signal: AbortSignal | undefined): Promise<boolean> {
  try {
    await waitForRetry(delayMs, signal);
    return true;
  } catch {
    return false;
  }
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
