import { TradeUnansweredError } from "@legion/cipher-client/token-errors";
import {
  BUS_UNANSWERED_PREFIX,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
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
} from "@legion/contracts";
import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { mayHaveReachedServer, retryAfterMs } from "@legion/contracts/http-status";
import { errorClass, requestForText } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { z } from "zod";
import { brokerTokenNotActive, credentialDeadline, type RequestCredential } from "./bearer";
import { messageFor, reachedNothing } from "./errors";
import { bodyForText, redirectOrigin, SentTokens, type Tokens } from "./excerpt";
import { machineID, machineLabel } from "./machine";
import { taskSubagentOwner } from "./task-subagent-address";
import type { TmuxPlace } from "./tmux-place";

export { isTaskSubagentAddress, taskSubagentAddress } from "./task-subagent-address";

/** What names the listener's URL in a text where the URL does not parse (`requestForText`). The
 *  configuration refuses such a URL before a client is made (`envoy-config.ts`). */
const ENVOY_URL_SETTING = "the configured Envoy URL";

/**
 * A session's state, which the listener computes from that session's last registration and from
 * nothing else (dispatch://INFRA-392): `live` within the live window (5 minutes), `unresponsive`
 * past it and inside the gone horizon (an hour), `gone` past that or with no record at all. An
 * unresponsive session is not dead — it keeps its role and issue claims, a message sent to it is
 * stored for it, a message to a role it holds is kept for that role for an hour, and nothing
 * starts a replacement for it.
 */
const SessionStateSchema = z.enum(["live", "unresponsive", "gone"]);

export type SessionState = z.infer<typeof SessionStateSchema>;

/**
 * What an agent must do about a session that stopped answering (dispatch://INFRA-392). Every
 * answer that names a session in that state says this, in one wording: the tool descriptions
 * (`tool-contract.ts`), the send confirmation, the publish confirmation of a message kept for an
 * unresponsive role holder, and the refusal that an unresponsive holder's role lookup, or a
 * publish with `keep: false` to its role, gets. Each is read at the moment an agent decides
 * whether its peer is alive. A publish to a topic counts its recipients and names none, so its
 * confirmation says nothing of the kind. The minutes are counted from the holder's last
 * registration (`last_seen`) and are `ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS` itself, the sum the
 * Dispatch server refuses another agent's take by, so a change of that constant changes this
 * sentence with it rather than leaving it saying a number nothing enforces.
 */
export const UNRESPONSIVE_RULE =
  "An unresponsive session is not dead: it keeps its role claims and its issue claims, and a " +
  "message sent to it is stored until it answers. Start no replacement for it and take no claim " +
  `from it until it is gone, or until ${ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 60_000} minutes ` +
  "have passed since its last_seen, the time of its last registration.";

// A listener predating the field names no state, and it lists only sessions it holds a
// registration for: `live` is what such an answer means, and reading an absent state as anything
// else would make every session on an older listener look dead.
const WireStateSchema = SessionStateSchema.default("live");

const InterestWireSchema = z.object({
  session_id: z.string(),
  machine_id: z.string(),
  dir: z.string(),
  topics: z.array(z.string()),
  updated_at: z.number().int().optional(),
  warnings: z.array(z.string()).optional(),
});

/**
 * How the listener delivers a session's stored subjects, answered to every registration it
 * accepts: `consumer` relays the session's durable consumer on `subject`. There is no other
 * mode — a registration no session consumer can be given is refused by one of the reasons
 * `ErrorWireSchema.reason` lists below, never answered.
 */
const DeliveryAnswerWireSchema = z.object({
  mode: z.literal("consumer"),
  subject: z.string().min(1),
  stream_id: z.string(),
  gap: z.boolean(),
  // The stream sequence the session's consumer starts at, which the session keeps as the floor
  // of its resume point (`consumer-delivery`'s `answered`). Optional: a listener of an earlier
  // release answers none, and such an answer must still parse.
  consumer_start: z.number().int().nonnegative().optional(),
});

// A list the listener may write as null (a session with no interest record, dispatch://INFRA-742),
// as an absent key (a listener that predates the field), or as a real array. The reader answers []
// for the first two and still refuses a wrong element type, so listSessions refuses such a row
// rather than reading it as empty.
const StringListWireSchema = z
  .array(z.string())
  .nullish()
  .transform((list) => list ?? []);

/**
 * A granted role claim's answer (`roleSetResponse` in the listener): the claimant's interest row,
 * and `warnings`, each a sentence the listener says about the claim that its caller must log and,
 * where an agent asked for the claim, tell the agent. A role named in the old form gets one that
 * names the new form to claim; a claim that names the session it replaces (`previous_session_id`)
 * and hands over none of its messages gets one that says so and why: the rule that holds a
 * handover to one principal refused it, the listener's known-session bucket is not open, or the
 * listener is an edge listener, which hands over no messages. The listener omits the field
 * when there are none, and a listener predating it sends none: both read as [].
 */
const RoleSetWireSchema = InterestWireSchema.extend({ warnings: StringListWireSchema });

const SessionWireSchema = z.object({
  session_id: z.string(),
  machine_id: z.string(),
  // The session's real machine, as the client reported it (machineID()); machine_id stays the
  // listener it last registered through. The session's owner is the listener its stored
  // subscription names (the one store.Registry.Match fans its topics out on), else the one on
  // machine_id; the owner relays the session's consumer, and any other listener leaves inbox
  // messages to it silently (session.AgentOwnedElsewhere), since a wake it reported would be one
  // more report for each listener that does not own the session. No delivery reads host.
  // Optional here only for a listener predating the field — the live listener always fills it in,
  // falling back to machine_id itself (session.SessionEntry.HostOrMachine).
  host: z.string().optional(),
  // The machine a person finds the session under, as its registration named it (machineLabel());
  // absent for a session whose launch named none, and from a listener predating the field.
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
  // The plugin the session registered through and its build; absent from a listener predating the
  // fields and for a session whose plugin predates them.
  plugin: z.string().optional(),
  plugin_version: z.string().optional(),
  // How the listener delivers to the session: "consumer" when its own session consumer holds its
  // stored messages, "" for a session on the core path. A listener that reports delivery writes
  // the key for every session, so an absent key is only a listener predating the field, never a
  // session on the core path; optional here so such a listener's row still parses.
  delivery: z.string().optional(),
});

const RoleWireSchema = z.object({
  role: z.string(),
  holder: z.string(),
  host: z.string().optional(),
  last_seen: z.number().int(),
  // The holder's own state. A role answer names it `holder_state`; `state` is the same session's
  // state as a session row reports it, so both are read and `holder_state` wins.
  state: WireStateSchema,
  holder_state: SessionStateSchema.optional(),
  // The process the claim names as the role's holder, answered beside the holder's session id
  // on the 200 and on the 404 that names a lapsed holder. Optional: a listener predating the
  // field names none, and so does a claim an earlier build wrote.
  client_instance_id: z.string().optional(),
  // The hand-back mark the claim carries (`internal/store`'s `RoleClaim.HandedBack`): the
  // holder gave this role back through a release that could not free the claim, so no
  // registration renews it and the reaper frees the role a live window and up to one reap
  // interval later. Answered on the 200 and on the 404 that names a lapsed holder. Optional:
  // the listener omits it where the claim carries no mark, and a listener predating the field
  // sends none, so an absent one means no mark.
  handed_back: z.boolean().optional(),
});

const RoleHeldWireSchema = z.object({
  error: z.string(),
  role: z.string(),
  holder: z.string(),
});

/**
 * A listener's error body. Beyond the message and its `code`, a refusal that names a session
 * names that session's state and its last registration, and a role's 404 names its holder too:
 * a send's `no live session <id>` carries `state` and `last_seen`
 * (`listenerwire.NoLiveSessionRefusal`), and a role lookup's or a role publish's
 * `holder lapsed` carries `holder`, `holder_state`, `last_seen` and `claim_released`
 * (`listenerwire.RoleRefusal`). Those two are the only refusals that name
 * a session. The listener's own text names neither the state nor the last registration, so
 * `EnvoyApiError` says them itself (`refusalStateText`): an agent told its peer did not answer
 * must be told whether that peer is unresponsive — still holding its role and its claims — or
 * gone.
 */
const ErrorWireSchema = z.object({
  error: z.string(),
  code: z.string().optional(),
  // Why the listener refused. This list is the one every other comment in these packages points
  // at, and it is the listener's own (`cmd/listener/session_delivery.go`'s delivery reason
  // constants and the refusals that carry them, and `listenerwire.SenderRateLimited`, which
  // `cmd/listener/sender_limit.go` builds). A registration it can give the session no consumer: 503
  // `consumer_error` (a consumer call that failed, or a listener holding no session-consumer
  // connection), 503 `no_grant` (the listener's NATS user may not manage session consumers), 503
  // `consumer_limit` (the stream holds as many consumers as its `max_consumers` allows, so the
  // server creates no more), 413 `too_large` (the consumer's filter makes a request past the
  // server's max payload, refused at every retry), 409 `not_requested` (the registration asked
  // for no consumer) and 409 `invalid_session_id` (the id names no consumer). A registration an
  // edge listener holds to the projects of the session's token: 403 `topic_not_in_project` (a
  // topic of no project of the token's) and 403 `repository_not_in_project` (a GitHub topic of no
  // repository of those projects), each naming the topics it refused in `refused`
  // (`registerWithRelay` drops exactly those and registers the rest); 503 `repositories_unknown`
  // (it could not read which repositories those projects hold, so every topic is kept and the
  // heartbeat asks again) and 403 `token_not_admitted` (the token itself is not one the edge
  // admits, on any of its routes), neither of which names a topic or drops one. Any other listener
  // holds a broker token to the private projects it names: 403 `topic_not_in_project` for a topic
  // of a private project the token does not name, or a wildcard reaching one, named in `refused`
  // as the edge's; 403 `role_not_in_project` for a claim or read of such a project's role; and
  // 503 `private_projects_unknown` (it cannot read which projects are private, so it acts for no
  // project the token does not name; `Retry-After: 1`). A send or a
  // publish: 429 `sender_rate_limited` (its agent session sent faster than the listener lets one
  // session send, so this message was not stored; `retry_after_seconds` says when it can be sent
  // again).
  reason: z.string().optional(),
  /** A project refusal's topics, each as the registration carried it on the wire. */
  refused: z.array(z.string()).optional(),
  expected: z.array(z.string()).optional(),
  state: SessionStateSchema.optional(),
  holder: z.string().optional(),
  holder_state: SessionStateSchema.optional(),
  last_seen: z.number().int().optional(),
  /** Always false on a lapsed role's 404: a lookup releases no claim, whatever the state. */
  claim_released: z.boolean().optional(),
  /** A `sender_rate_limited` refusal's wait: the whole seconds until the sender may send again. */
  retry_after_seconds: z.number().int().positive().optional(),
});

/**
 * What a send or a publish answers: the envelope, and the fields the listener adds beside it.
 * `.extend` drops anything not declared here, so a field the listener sends and this schema does
 * not know never reaches a caller.
 *
 * `recipient`, `recipient_state`, `state` and `last_seen` are a send's
 * (`listenerwire.SendResponse`). `recipient_state` is the target's registry state and
 * stays the strict three-value enum every deployed plugin parses. `state` is what the listener's
 * connection check found: `connected`; `stopped` when no plugin of the target holds its relay
 * subject, so the message waits on the session's topic; or `no_receiver` when the target runs but
 * advertises no delivery mode, as a Claude Code terminal does while no mod is connected to it, so
 * nothing takes the message into its conversation now. A `no_receiver` answer names no
 * `recipient_state`. `state` is read as a string rather than a closed list, as this file reads a
 * delivery answer's `reason`, so a word a later listener adds still parses: only `stopped` and
 * `no_receiver` are read as themselves, and anything else is the connected reading every release
 * gave before the state existed. `duplicate` says the listener already stored another request's
 * copy of a send under this target and idempotency key, or of a publish under this idempotency
 * key (a topic publish, or a role send's forward to its holder), so this one stored nothing new;
 * a current listener then answers the stored copy's envelope where it is this caller's own, and
 * otherwise the key-taken answer (`KeyTakenWireSchema`) to a request that names it or the
 * envelope it built for the repeat to one that does not, and an older listener the envelope it
 * built for the repeat. Absent reads as false, and an older listener's publish answer never
 * carries it.
 *
 * `holder` and `holder_state` are a role publish's, under the two names every role answer uses
 * (`listenerwire.PublishResponse`). A publish to a topic the stream captures stores one copy that
 * each subscribed session's own consumer delivers, so there is no per-recipient send to report; its
 * answer counts instead: `recipients` is every session other than the sender the topic is for,
 * and `recipients_connected` how many of those are running now. Both are absent from a role
 * topic's answer and from a listener whose copy of the known-session or interest bucket cannot be
 * served (its first read not complete, or past its stale bound; the known-session bucket also when
 * the listener cannot read it at all), and `recipients_connected` alone from one whose copy of the
 * session registry cannot be served; a count of zero is sent. Each field is omitted when there is
 * none, and absent from a listener predating it.
 */
const EnvelopeResponseSchema = EnvelopeSchema.extend({
  recipient: z.string().optional(),
  holder: z.string().optional(),
  holder_state: SessionStateSchema.optional(),
  recipient_state: SessionStateSchema.optional(),
  state: z.string().optional(),
  // The last registration (epoch ms) of a send's recipient, which the listener sends with an
  // unresponsive or a stopped recipient's state so the sender can say how long it has been
  // silent, or of a role publish's holder, which a 202 kept for a holder that is not live names
  // beside its state; omitted when the listener knows none, and absent from a listener predating
  // the field.
  last_seen: z.number().int().optional(),
  duplicate: z.boolean().optional(),
  recipients: z.number().int().nonnegative().optional(),
  recipients_connected: z.number().int().nonnegative().optional(),
});

/**
 * The publish route's answer. A role topic has three of them, told apart by status: 200, a live
 * session holds the role and the stream stored the forward for its consumer, with `holder`; 202,
 * no live session holds the role, so the listener kept the message on the role's kept lane for
 * one hour and hands it to the next session that holds the role live within that hour, with
 * `kept`, `kept_reason` and `kept_until`; 404, nothing was kept and the sender's own fallback
 * must run, which `request` throws as an `EnvoyApiError`. A 202 is answered for a role nobody
 * claims (`kept_reason: "unclaimed"`) and for a claim whose holder is unresponsive or gone
 * (`"holder_lapsed"`), which also names that `holder`, its `holder_state` and its `last_seen`
 * (read by the schema this one extends). A 404 comes when the listener keeps nothing under a rule:
 * the publish sent `keep: false`, the role's token is one no claim can name, or the bus refuses
 * the keep however often it is sent. A keep that failed on the bus answers 503 with
 * `Retry-After`, which `request` retries as it retries any 5xx. A listener of an earlier release
 * also answers 404 for a holder that is not live, and for a keep that failed.
 * 202 is a success answer, so it passes `response.ok` and reaches this schema — load-bearing:
 * without it a kept message would read as a refusal.
 */
const PublishResponseSchema = EnvelopeResponseSchema.extend({
  kept: z.boolean().optional(),
  kept_reason: z.enum(["unclaimed", "holder_lapsed"]).optional(),
  /** The end of the kept copy's hour, in epoch milliseconds. Absent from a listener of an earlier
   *  release, which keeps the copy for a time it does not name. */
  kept_until: z.number().int().optional(),
});

/**
 * The request header in which a send or a publish names the answers this client reads beyond the
 * whole envelope, and the token that names the key-taken answer (`listenerwire.ReadsHeader` and
 * `listenerwire.ReadsKeyTaken`). The listener gives the key-taken answer only to a request that
 * names it, and a request that does not gets the envelope the listener built for it, with
 * `duplicate`, which every client release parses. This client names it on a send or a publish
 * that names its source session (`RequestOptions.readsKeyTaken`). One that names none is not
 * named: the listener cannot tell its own earlier attempt from another sessionless sender's, so
 * its own retry after a lost answer would read as a key taken by someone else, while its own
 * envelope with `duplicate` reads as the delivered repeat it most likely is. An older listener
 * ignores the header.
 */
const READS_HEADER = "Envoy-Reads";
const READS_KEY_TAKEN = "key-taken";

/**
 * A send's or a publish's answer when its idempotency key is already taken by another sender's
 * message, to a request that names it (`READS_HEADER`): `200` (or `202` kept) with
 * `duplicate: true`, the stored message's `event_id`, `issued_at`, `topic` and `dedupe_key`, and
 * none of what that sender wrote or who it is, whose string fields the listener sends empty
 * (`requestSender.answer` in `cmd/listener/stored_copy.go`). It is told from a whole answer by its
 * `payload_summary`, which a whole envelope never sends empty, so the two schemas never both read
 * one answer.
 */
const KeyTakenWireSchema = z.object({
  event_id: z.string().min(1),
  topic: z.string(),
  dedupe_key: z.string(),
  issued_at: z.number().int(),
  duplicate: z.literal(true),
  payload_summary: z.literal("").optional(),
});

/**
 * The result of a send or a publish whose idempotency key another sender's message already holds:
 * Envoy stored nothing for this caller, so its message was not delivered, and says only that the
 * key is taken: that message's event id, topic and when it was stored. Sending the message again
 * under a new idempotency key delivers it. `keyTaken` tells it from a delivered result, which
 * never carries it.
 */
export type KeyTakenResult = {
  readonly keyTaken: {
    readonly eventId: string;
    readonly topic: string;
    readonly issuedAt: number;
  };
  readonly delivered: false;
};

/** The key-taken result raw reads as, or undefined when raw is not that answer. */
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
  /** Whether a request that failed with a network error or a 5xx is sent once more, after a
   * uniform draw from 125 to 250 ms. Default true; false for a best-effort read that must not
   * hold its caller past one timeout; with it off, the one attempt is the call's last, and a trade
   * still unanswered then goes without the credential unless the caller makes the call again
   * itself (`RequestOptions.lastWord`). */
  readonly retry?: boolean;
  /** The retry wait's draw from 0 to 1, Math.random unless a test supplies its own. */
  readonly retryDraw?: () => number;
  /**
   * What every call presents (`EnabledEnvoySettings.credential`): the listener's bearer, as it
   * always was; or an access token the secrets broker traded this machine's identity for, or the
   * identity of a person signed in on it, presented under the `DPoP` scheme with a proof of the
   * token's key on each request; or none at all, which sends no `Authorization` header, for a
   * loopback listener that asks for none.
   */
  readonly credential?: RequestCredential | undefined;
  /**
   * The host's reading that its session's stop has begun (R24 of dispatch://INFRA-3589): the
   * stop gate. It is read before each attempt and before each retry, and once it answers true a
   * call of the session's registration or role state is refused before anything is sent
   * (`STOP_GATE`). A call none of whose attempts was sent throws `EnvoyStoppingError`. A call
   * whose retry the gate refuses after an earlier attempt was sent ends with that attempt's own
   * outcome, as a call whose retries ran out does: that attempt may have landed. An attempt
   * already sent is not cancelled, and its answer is read as any answer is. Unset, the session
   * never reads as stopping.
   */
  readonly stopping?: () => boolean;
  /**
   * Why `credential` is unset, where the settings say why (`EnabledEnvoySettings.noCredential`):
   * what `withoutCredential` is told for each attempt. Unset, an attempt sent with no credential
   * configured tells it nothing.
   */
  readonly noCredential?: string | undefined;
  /**
   * Asked, as an attempt is about to go to the listener with no credential, for the notice of
   * that attempt, and told why: the credential could not be minted in the attempt's time (a broker
   * trade that failed, a registration still pending when its share ended, or, on its caller's
   * last word, a trade still unanswered then), or there is none
   * (`noCredential`). It is given the session the call acts for where the call names one
   * (`RequestOptions.actingSession`), and fixes the session it counts the attempt to then, before
   * the request leaves. The notice it answers is given once the request may have reached the
   * listener, and never for one that reached nothing. A listener that asks for no credential
   * answers such a request as it answers any other, so nothing else says it went without one.
   * `withoutCredentialOncePerSession` makes this one log line per session.
   */
  readonly withoutCredential?:
    | ((why: string, actingSession: string | undefined) => () => void)
    | undefined;
};

/** The fixed middle of every line `withoutCredentialOncePerSession` writes, which a reader of a
 *  log (a test among them) matches it by. */
export const WITHOUT_CREDENTIAL_NOTICE =
  "sent a request to the listener with no credential (said once per session)";

/**
 * A `withoutCredential` (`EnvoyClientConfig`) that writes one line to `log` per session: at the
 * first request sent for that session with no credential, naming why. A call that names no
 * session is counted to the one `session` names as its request is about to leave, the session its
 * credential would have traded for, so a host that moves to another session while the request
 * waits counts it to the session it was sent for. A session already named writes nothing more,
 * whatever the reason of its later requests, so a broker that stays down writes one line per
 * session rather than one per call.
 */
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

/** Why an attempt went without the credential, where the credential could not be minted. */
function unmintedText(error: unknown): string {
  return `this machine's Envoy credential could not be minted: ${messageFor(error)}`;
}

export type Interest = z.infer<typeof InterestWireSchema>;

export type DeliveryAnswer = z.infer<typeof DeliveryAnswerWireSchema>;

/**
 * The registration's answer: the interest, and the consumer the listener gave the session. Every
 * registration this client makes carries one or is refused (`parseSubscribeAnswer`): a session
 * receives only what its own consumer holds. A serving-port registration, which the listener
 * answers without one when it could give none and pushes to the port instead, is made by no
 * caller of this client any more — the OpenCode plugin that made them is gone (sjawhar/legion#2607).
 */
export type SubscribeResult = Interest & {
  readonly delivery: DeliveryAnswer;
  readonly subagentDirect?: true;
};

/** Where a session's stream sequence was up to: what a new consumer may be seeded from. */
export interface ResumePoint {
  /** The stream's `envoy_stream_id`. */
  readonly stream_id: string;
  readonly seq: number;
}

/** The registration's `delivery` field: this session asks for consumer delivery. */
export interface DeliveryRequest {
  readonly consumer: true;
  /** A random string per plugin NATS connection; a new one restarts the relay at its ack floor. */
  readonly epoch: string;
  readonly resume?: ResumePoint;
}

/** A delivery answer this build does not take, read far enough to name it in the failure. */
const DeliveryRefusalSchema = z.object({
  mode: z.string(),
  reason: z.string().optional(),
});

/** What an answer whose `delivery` field this build cannot read at all is reported as. */
const DELIVERY_UNREADABLE = "answered a delivery field this build cannot read";

/**
 * Reads a registration answer. A session receives only what its own consumer holds, so an answer
 * that names no consumer delivery — none at all (a listener predating session consumers), the
 * `core` mode this build no longer accepts, or one this build cannot read — fails the
 * registration here, loudly and with the listener's own words in the message, rather than
 * leaving the session registered and deaf.
 */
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
  return {
    ...interest,
    delivery: delivery.data,
    ...(capability === true ? { subagentDirect: true } : {}),
  };
}

/**
 * The subjects a session holds open and the listener's registry can disagree after a reconnect
 * or a human removal; this reports both, and which side knows each topic. Registry topics come
 * first in insertion order, then the live-only ones.
 */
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

/**
 * A role lookup's answer. Its `client_instance_id` is the process the holder's claim names,
 * which is how a caller sees that the role is held under its own session id by another process:
 * `setRole`'s 409 names the holding session alone, and that session id can be the refused
 * caller's own, so a refused soft claim reads this lookup to tell the two apart.
 */
export type RoleInfo = z.infer<typeof RoleWireSchema>;

/**
 * The state a role answer reports for its holder: `holder_state` where the listener names it,
 * else the row's own state. A holder that is only unresponsive still holds the role — nothing on
 * a lookup releases its claim — so this never reads as "no holder".
 */
export function holderStateOf(role: RoleInfo): SessionState {
  return role.holder_state ?? role.state;
}

/** A process id as the two rules below weigh it: an empty one names no process, exactly as an
 *  absent one does. The listener omits `client_instance_id` where the claim names no process,
 *  and a build before it answered the empty string. */
function namedProcess(id: string | undefined): string | undefined {
  return id === "" ? undefined : id;
}

/**
 * Whether a role lookup's answer is this caller's own hold: it names `sessionID` as the holder
 * *and* `clientInstanceID` as the process whose claim stands, and it carries no hand-back mark.
 * A claim standing under this very session id that another process made is not this caller's to
 * renew — reading it as this caller's is how a lane kept heartbeating while a continuation's
 * claim held the role and then lapsed (dispatch://INFRA-783) — while a claim naming no process
 * at all is read as this caller's, since an older listener and a claim an earlier build wrote
 * name none. `undefined` is the lookup's 404: no holder, so no hold of this caller's.
 *
 * A marked claim (`handed_back`) is no hold of anyone's, whoever the holder is: the mark is the
 * listener's word that this role was handed back, so no registration renews the claim and the
 * reaper frees the role a live window and up to one reap interval later. A process that still
 * wants the role must claim again rather than read the lookup as confirmation. That covers the
 * one case the clients must read the mark for: a client built before the claim named its
 * process sends no client instance on a release, so its hand-back marks the live holder's
 * claim instead of freeing it. The holder sees at its very next heartbeat that it does not
 * hold the role, claims again, and is granted — a claim from the process the claim names
 * always is — and the fresh claim clears the mark. A holder that really did hand the role back
 * does not re-take it, because it no longer asks for a role it has ended.
 *
 * One rule for every client, because every client keeps it: {@link mayActOnRoleRecord} is the
 * other.
 */
export function roleHeldBy(
  info: RoleInfo | undefined,
  sessionID: string,
  clientInstanceID: string | undefined
): boolean {
  if (info === undefined || info.holder !== sessionID || info.handed_back === true) return false;
  const holding = namedProcess(info.client_instance_id);
  return holding === undefined || holding === namedProcess(clientInstanceID);
}

/**
 * Whether this process may act on a persisted role record — a transcript's role claim entry, a
 * channel server's role file — that `writer` names the writer of, given whether this process
 * holds a role already (`holdsRole`).
 *
 * A record this process wrote is acted on as it always was, and so is one written before the
 * record named its writer: that build was one process per transcript and per state directory. A
 * record another process wrote is acted on only while this process holds no role. Two processes
 * read one record whenever a second client resumes a live session's id — which is how a copy's
 * release ended the live process's role for hours (dispatch://INFRA-783) — and the holder is
 * not the one to decide that from a record it did not write: with no role to lose it asks, and
 * the listener decides the claim on the two processes rather than this side guessing.
 */
export function mayActOnRoleRecord(
  writer: string | undefined,
  clientInstanceID: string | undefined,
  holdsRole: boolean
): boolean {
  const wrote = namedProcess(writer);
  if (wrote === undefined || wrote === namedProcess(clientInstanceID)) return true;
  return !holdsRole;
}

export type SubscribeInput = {
  readonly sessionID: string;
  readonly directory: string;
  readonly topics: readonly string[];
  /** The caller already expanded its topics and removed individual entries it no longer follows. */
  readonly exactTopics?: boolean;
  /** Always 0: the listener refuses a registration whose port is above 0, naming the field. */
  readonly port: number;
  readonly title: string;
  readonly capabilities?: readonly string[];
  readonly driving: boolean;
  readonly selfSubscribed?: boolean;
  /**
   * Asks for consumer delivery (`DeliveryRequest`). Required: a session receives only what its
   * own consumer holds, so a registration that asked for none is refused `409 not_requested`.
   */
  readonly delivery: DeliveryRequest;
  /**
   * The client instance that drives this session: one Oh My Pi Envoy extension instance, one
   * Claude Code channel-server process, minted once when that instance starts. The listener
   * stores it on the session's registry entry, a soft role claim naming a predecessor compares
   * it, and a deregistration carrying it deletes only an entry that is this instance's.
   */
  readonly clientInstanceID?: string;
  /** The plugin this session registers through (its npm package name) and that plugin's build,
   * sent on every registration so the listener's session list shows which build each session
   * runs. */
  readonly plugin: { readonly name: string; readonly version: string };
  /** Where this session's pane sits in tmux (`readTmuxPlace`), carried on every registration so
   * the layout follows a pane the human moved. Absent for a session outside tmux, which is a
   * session in no pane. The listener builds its entry fresh from each registration, so an absent
   * place clears the place it holds: a caller whose tmux call did not answer, and that means to
   * keep the place it last reported, must send that place again rather than leave this off
   * (`createTmuxPlaceCache` keeps the last reading for exactly that). */
  readonly place?: TmuxPlace;
};

/**
 * A new {@link SubscribeInput.clientInstanceID}: 128 random bits as 32 lower-case hex characters.
 *
 * A client instance is one host process driving sessions at the listener — one Oh My Pi Envoy
 * extension instance, one Claude Code channel-server process — and mints this once, when it
 * starts, for every registration and deregistration it makes.
 */
export function newClientInstanceID(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0")
  ).join("");
}

export type UnsubscribeInput = {
  readonly sessionID: string;
  readonly topics: readonly string[];
  /** The caller already expanded the topics and removed entries another subscriber still uses. */
  readonly exactTopics?: boolean;
  /** Canonical names and their exact short keys from this session's registry row. */
  readonly shortRegistryKeys?: ReadonlyMap<string, string> | undefined;
  /** Verbatim registry keys to remove without adding their full names. */
  readonly exactShortKeys?: Iterable<string> | undefined;
  /**
   * The client instance handing these interests back: the same id its registration carries
   * ({@link SubscribeInput.clientInstanceID}). The listener frees only the role claims that
   * name this process, and never forces one from another, so a second process that resumed
   * this session id keeps the role it holds. A release that names no process frees no claim,
   * and marks the claim of each role lane topic it names handed back, whether that claim names
   * a process or none, which stops that claim's renewal and frees the role a live window and
   * up to one reap interval later. A role lane
   * topic whose claim the release did not free stays on the session's record, because that
   * topic is the interest half of a claim that still stands and the record's role topics are
   * what a deregistration of the session expands into the claims it frees; the answer names
   * the topics that actually left it. Omitted from the wire when absent, so an older listener
   * sees an unchanged body.
   */
  readonly clientInstanceID?: string;
};

/**
 * The concrete subjects a registration carries for each topic, using the listener's canonical
 * spelling: a `<base>.>` wildcard and its base, since `<base>.>` matches nothing on the base.
 * The base is carried whether or not the stream subjects this build was compiled with capture it:
 * the listener judges that on a fresh read of the deployed stream's subjects, which a newer build
 * may have widened, and keeps a base nothing captures yet in the session's row and consumer filter
 * with a warning (`registrationTopics` in `stream-topics.ts`).
 * Configuration readers may keep the user's spelling; validation still checks the wire subject.
 */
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

export type MessageSource = "agent" | "human";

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
  readonly urgency?: "low" | "med" | "high" | "blocking";
  readonly expectsReply?: ExpectsReply;
  readonly expiresAt?: number;
};

export type SendInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly targetSessionID: string;
    readonly message: string;
    /**
     * Sent on every attempt; one is minted when absent. Pass the `idempotencyKey` of an
     * `EnvoySendUnconfirmedError` to send that message again: the listener stores it at most once.
     */
    readonly idempotencyKey?: string;
  };

export type PublishInput = (AgentSourceInput | HumanSourceInput) &
  MessageMetadataInput & {
    readonly topic: string;
    readonly message: string;
    readonly payload?: string;
    readonly idempotencyKey?: string;
    /**
     * Only a role topic reads this. Unset, or true, keeps a message that no live session took,
     * for a role nobody claims or a holder that is unresponsive or gone, on the role's kept lane
     * for one hour, for the next session that holds the role live; the listener answers 202
     * (`kept`, `keptUntil`). False keeps nothing, so the listener answers 404 and the sender's
     * own fallback runs. The field is omitted from the wire unless set, so an older listener
     * sees an unchanged request.
     */
    readonly keep?: boolean;
  };

/** State kept by one worker boot across outer 503 retries. */
export type RoleClaimRetryState = {
  conditioned: boolean;
  legacy: boolean;
  /** The predecessor, including absence, is fixed by the first claim. */
  previousSessionID?: string;
};

export type SetRoleInput = {
  readonly sessionID: string;
  readonly role: string;
  /** Keep the first claim's usual rules, but condition retries after a lost answer. */
  readonly retryUnansweredConditionally?: boolean;
  /** Kept across a worker boot's outer retries; omitted by callers that do not retry outside this call. */
  readonly retryState?: RoleClaimRetryState;
  /**
   * Claim only if the role is unheld, its holder is no longer live, or its
   * holder is `previousSessionID` and that predecessor is this client
   * instance's (see `previousSessionID`). Any other live holder is left in
   * place and reported in the result instead of being displaced. Default
   * (false) is last-claim-wins.
   */
  readonly soft?: boolean;
  /**
   * On a soft claim, the session id this claimant continues (a fork or branch
   * mints a new id in the same process): the claim takes the role from that
   * predecessor only when the predecessor has no live registry entry, when its
   * live entry carries this client instance's own `clientInstanceID`, or when
   * either side carries no instance id; a predecessor still live under another
   * client instance keeps the role.
   *
   * On any claim, soft or hard, the session this claim replaces: once the
   * claim lands and the named session is not live, a listener that supports it
   * hands that session's unread direct and role messages to this session. A
   * listener older than that ignores it on a hard claim. Sent whenever it is a
   * non-empty string.
   */
  readonly previousSessionID?: string;
  /**
   * The process making this claim: the same id its registration carries
   * ({@link SubscribeInput.clientInstanceID}). The listener records it on the
   * claim as the role's holder, and where the role is already held under this
   * claimant's own session id it decides on that standing claim alone: the
   * claim is granted where it names the very process holding it, granted once
   * nobody has renewed that claim inside the live window, and otherwise
   * refused 409 naming the holder. Omitted from the wire when absent, so an
   * older listener sees an unchanged body.
   */
  readonly clientInstanceID?: string;
};

/**
 * A claim's result. A granted claim carries the listener's interest row and its `warnings` about
 * the claim (`RoleSetWireSchema`), [] when it sent none, as an older listener never does; the
 * warnings are read here alone, never off the interest.
 */
export type SetRoleResult =
  | {
      readonly claimed: true;
      readonly interest: Interest;
      readonly warnings: readonly string[];
    }
  | { readonly claimed: false; readonly holder: string; readonly conditioned?: true };

export type ListSessionsInput = {
  readonly directory?: string;
  readonly title?: string;
  /** `unresponsive` asks the listener for the sessions past their live window as well; without it
   *  the list holds the live ones alone. A gone session is never listed either way. */
  readonly include?: "unresponsive";
};

/**
 * What the listener's connection check found for a send's target: `connected`, a plugin of that
 * session holds its relay subject now; `stopped`, none does, so the message waits on the
 * session's topic; `no_receiver`, a plugin holds it but the session advertises no delivery mode,
 * as a Claude Code terminal does while no mod is connected to it, so nothing takes the message
 * into its conversation now. Beside the registry state (`SessionState`) rather than a fourth value
 * of it: a session stays live or unresponsive by the age of its last registration whatever this
 * says, and keeps its claims.
 */
export type ConnectionState = "connected" | "stopped" | "no_receiver";

/**
 * A send's target as the listener found it. A `no_receiver` target has no `recipientState`: the
 * listener names none for it, because its registry state would read `live` while no message
 * reaches its conversation.
 */
export type SendTargetState =
  | {
      /** The recipient's state as the listener resolved it; `live` from a listener that names
       *  none. A message to an unresponsive recipient is stored and reaches it when it answers
       *  again. */
      readonly recipientState: SessionState;
      /**
       * What the target was when the listener stored the message. `stopped` means the message
       * waits on the session's topic for the stream's 72 hours and reaches it if it runs again in
       * that time. A listener that answers no state reads as `connected`, which is what every
       * release meant before the state existed.
       */
      readonly state: Exclude<ConnectionState, "no_receiver">;
    }
  | {
      readonly recipientState?: undefined;
      /** The session runs but takes no message into its conversation now. The message is stored,
       *  and it reaches the session if the session takes messages within the stream's 72 hours. */
      readonly state: "no_receiver";
    };

export type SendResult = {
  readonly envelope: Envelope;
  readonly recipient: string;
  readonly confirmed: boolean;
  /** The recipient's last registration in epoch milliseconds, which the listener sends beside an
   *  unresponsive or a stopped recipient's state so the sender can say since when it has been
   *  silent. Absent when the listener knows none, and from a listener predating the field. */
  readonly lastSeen?: number;
  /** The listener already held a send under this target and idempotency key: delivered once. */
  readonly duplicate: boolean;
  /** Never set on a delivered send: see {@link KeyTakenResult}. */
  readonly keyTaken?: undefined;
} & SendTargetState;

export type PublishResult = {
  readonly envelope: Envelope;
  /** A role publish's resolved holder, and the state the listener's record puts it in: on a 200
   *  the live holder the message was stored for, on a 202 kept for `holder_lapsed` the holder
   *  that is not live. */
  readonly holder?: string;
  readonly holderState?: SessionState;
  /** That holder's last registration in epoch milliseconds, which the listener sends beside a
   *  holder that is not live on a 202 kept for it. Absent when the listener knows none, and from
   *  a listener predating the field. */
  readonly lastSeen?: number;
  /**
   * How many sessions other than the sender get this message, counted just before it was
   * published; a stopped session Envoy still knows is one of them. Absent for a role topic, whose
   * answer names its holder instead, and for a listener whose NATS user cannot read the
   * known-session bucket; zero is a count, not an absence.
   */
  readonly recipients?: number;
  /** How many of {@link PublishResult.recipients} are running now; absent whenever that is. */
  readonly recipientsConnected?: number;
  /**
   * True on the listener's 202: no live session holds the role, so the listener kept the message
   * on the role's kept lane and hands it to the next session that holds the role live before
   * `keptUntil`. The message is not lost, so this is a success answer, not a refusal. Absent
   * unless the listener answered it.
   */
  readonly kept?: boolean;
  /** Why the message was kept: `unclaimed` for a role nobody claims, `holder_lapsed` for a claim
   * whose holder is unresponsive or gone. Read from the answer's own schema, so a reason a later
   * listener adds is added in one place. */
  readonly keptReason?: z.infer<typeof PublishResponseSchema>["kept_reason"];
  /** The end of the kept copy's hour, in epoch milliseconds. If no session takes the copy by
   * then, the listener drops it and sends the publish's source session a message that names it,
   * unless no walk had claimed the copy and its hour ended more than an hour before the walk that
   * drops it. Absent from a listener of an earlier release, which names no time and sends no
   * such message. */
  readonly keptUntil?: number;
  /** Never set on a delivered publish: see {@link KeyTakenResult}. */
  readonly keyTaken?: undefined;
};

/**
 * What a refusal naming a session's state adds to its message: which of the three states the
 * listener put that session in, when it last registered, and, where that session stopped
 * answering, the rule that such a session is not dead. The listener's own text says none of it
 * ("no live session ses_x", "role reviewer holder ses_x lapsed; claim retained (last seen
 * 1762...)"), and an agent reading only the message cannot tell a peer that stopped answering
 * from one that ended — which is the mistake this change exists to stop (dispatch://INFRA-392,
 * R7). A body that names no state adds nothing, so an older listener's message is what it
 * always was.
 */
function refusalStateText(parsed: z.infer<typeof ErrorWireSchema>): string {
  const state = parsed.holder_state ?? parsed.state;
  if (state === undefined) return "";
  const who = parsed.holder === undefined ? "That session" : `Holder ${parsed.holder}`;
  // A listener that can name no registration at all sends none (the field is omitted, or 0):
  // the state alone is said, since a made-up time would read as knowledge nobody has.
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
  /** The listener's machine-readable `code`, when its error body carries one. */
  readonly code: string | undefined;
  /**
   * Why the listener refused, when its error body carries one: one of the names
   * `ErrorWireSchema.reason` lists above, such as the reason a registration no session consumer
   * can be given is refused with, or `sender_rate_limited`.
   */
  readonly reason: string | undefined;
  /** The session the refusal is about: a role's holder, where its body names one. */
  readonly holder: string | undefined;
  /** That session's state as the listener's record put it, when the body names one: a refused
   *  send's `state`, a lapsed role's `holder_state`. */
  readonly sessionState: SessionState | undefined;
  /** That session's last registration in epoch milliseconds, when the body names one. */
  readonly lastSeen: number | undefined;
  /** Whether the refusal released the holder's role claim. The listener answers it on every
   *  lapsed role and it is always false: a lookup or a publish takes nothing from a holder,
   *  whatever its state. */
  readonly claimReleased: boolean | undefined;
  /**
   * The whole seconds until the sender may send again, when the body names them: a
   * `sender_rate_limited` refusal's `retry_after_seconds`. The client never sends a refused
   * message again by itself (`request` sends no 429 again), so a caller that wants the message
   * sent waits this long and sends it again.
   */
  readonly retryAfterSeconds: number | undefined;
  /** The topics a registration's project refusal names (`topic_not_in_project`,
   *  `repository_not_in_project`), each as the registration carried it, when the body names any. */
  readonly refused: readonly string[] | undefined;
  /**
   * Whether the listener says the call wrote nothing, with no earlier unanswered attempt.
   * Message sends use `MESSAGE_NOT_SENT_PREFIX`; role claims use `role_claim_not_written`.
   */
  readonly notSent: boolean;
  /** Whether reading a 4xx response body failed. Its status remains available, but autonomous
   * publishers cannot decide the message's outcome from a body they did not receive. */
  readonly bodyReadFailed: boolean;
  /** The response's raw HTTP `Retry-After` header when present and non-empty, preserved even when
   * reading the response body failed. Local transport metadata, never read from server JSON. */
  readonly retryAfterHeader: string | undefined;
  /** Whether this client's refreshable credential invalidated (or already superseded) the exact
   * presentation refused by a complete coded `401 BROKER_TOKEN_NOT_ACTIVE`. Local transport
   * metadata, never read from server JSON. */
  readonly tokenInvalidated: boolean;
  /**
   * `details.responseBody` is the answer's body as it came, which the readers of a refusal's
   * fields parse (a role's holder, `phase-reminder.ts`'s reason). The message names it only where
   * it is the listener's error JSON; any other body was written by something in the listener's
   * place, which can echo the request back, so the message names it through `bodyForText`: one
   * line with `shown.tokens` (the credential's secret, and the tokens the client presented lately)
   * and any `Authorization`, `Bearer` or `DPoP` value redacted, and the origin a redirect pointed
   * at (`shown.redirectTo`). Neither is kept. `shown.afterUnanswered` says an earlier attempt of
   * the same call got a 5xx or no answer, so the listener's word that this one sent nothing is not
   * the call's: the message says so after the listener's, and `notSent` is false.
   */
  constructor(
    readonly details: {
      readonly method: string;
      /** The request's URL as text names it (`requestForText`): as built on a plain base, and the
       *  base's fixed phrase otherwise. */
      readonly url: string;
      readonly status: number;
      readonly responseBody: string;
    },
    shown: {
      readonly tokens?: Tokens;
      readonly redirectTo?: string | undefined;
      readonly afterUnanswered?: boolean;
      readonly bodyReadFailed?: boolean;
      readonly retryAfterHeader?: string | undefined;
      readonly tokenInvalidated?: boolean;
      readonly roleClaim?: boolean;
    } = {}
  ) {
    let parsed: z.infer<typeof ErrorWireSchema> | undefined;
    try {
      const result = ErrorWireSchema.safeParse(JSON.parse(details.responseBody));
      if (result.success) parsed = result.data;
    } catch {
      // A body that is not JSON is no error of the listener's: the message names it below.
    }
    const redirected =
      shown.redirectTo === undefined
        ? ""
        : ` (a redirect to ${shown.redirectTo}, which this client does not follow)`;
    const notSentAnswer =
      details.status === 503 &&
      (parsed?.error.startsWith(`${MESSAGE_NOT_SENT_PREFIX}: `) === true ||
        (shown.roleClaim === true && parsed?.code === "role_claim_not_written"));
    const earlier =
      notSentAnswer && shown.afterUnanswered === true
        ? shown.roleClaim === true
          ? " An earlier role claim may have landed."
          : " An earlier attempt got no answer, a 5xx or a 408, so that attempt may have stored the message."
        : "";
    // The reason joins the message: a refused registration must fail with the listener's own
    // machine-readable why in what the session is shown, not only in the client's field.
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
    this.notSent = notSentAnswer && shown.afterUnanswered !== true;
    this.bodyReadFailed = shown.bodyReadFailed ?? false;
    this.retryAfterHeader = shown.retryAfterHeader;
    this.tokenInvalidated = shown.tokenInvalidated ?? false;
  }

  /** The valid 429 wait at the reply-processing clock: the longer of the HTTP header and a
   * complete sender-rate body's compatible wait. Other statuses add no server wait. */
  retryAfterMs(at: number): number {
    if (this.details.status !== 429) return 0;
    const header =
      this.retryAfterHeader === undefined
        ? 0
        : retryAfterMs(new Headers({ "Retry-After": this.retryAfterHeader }), at);
    const body =
      !this.bodyReadFailed && this.reason === "sender_rate_limited"
        ? Math.max(0, this.retryAfterSeconds ?? 0) * 1_000
        : 0;
    return Math.max(header, body);
  }
}

/**
 * Whether `error` is the listener's bus-outage answer: an `EnvoyApiError` with status 503 whose
 * message begins with `BUS_UNANSWERED_PREFIX` (`@legion/contracts`, the literal the listener's
 * `busUnansweredPrefix` is generated from). The message after the prefix names the call the
 * bus did not answer, and says `bus: NATS is reconnecting` when NATS was reconnecting, or
 * `bus: the request was lost with its NATS connection` when the call's request was lost with its
 * connection. The work the listener did before that call can have landed: an unsubscribe gets
 * this answer after it wrote the session's record, when only the update of the consumer's filter
 * met the reconnect or lost its request with the connection.
 * A registration (`subscribe`) or a removal (`unsubscribe`) that got this answer on an attempt
 * fails with it, also where a later attempt got no answer or a 5xx that names no reason
 * (`busUnansweredStands`), so this reads true for it. Every other call throws the error of its
 * last attempt alone, so a first attempt that got this answer and a retry that failed another way
 * reads false here.
 */
export function isBusUnanswered(error: unknown): boolean {
  return (
    error instanceof EnvoyApiError &&
    error.details.status === 503 &&
    error.message.startsWith(BUS_UNANSWERED_PREFIX)
  );
}

/** The listener's own test of whether a send's dedupe key lets the stream and hosts drop a repeat. */
const mintedDedupeKey = new RegExp(MINTED_DEDUPE_KEY_PATTERN);

/**
 * A send that ended without the listener's word that it was stored: an attempt got no answer at
 * all (the request timed out, its connection failed, or a 2xx answer's body did not arrive or did
 * not parse), or got a 5xx or a 408 (a hop's timeout, which can come after the hop forwarded the
 * send) other than the listener's word that it sent nothing (`EnvoyApiError.notSent`), so the
 * message may or may not have reached its target, even when a later attempt was refused. Every
 * attempt carried `idempotencyKey`. The listener sends under the dedupe key
 * `agent.<target>.<idempotencyKey>`, and when that key is one a repeat is recognised by
 * (`MINTED_DEDUPE_KEY_PATTERN`: a lower-case UUID and a target with no dot), the stream stores
 * one copy and the recipient's plugin drops a repeat inside `DELIVERY_DUPLICATE_WINDOW_MS`, which
 * states the rare cases where a recipient that restarted still sees it twice (`resendSafe`). A
 * send refused with a 4xx other than a 408, or answered that it was not sent, on every attempt it
 * made stays an `EnvoyApiError`. `last` (also the `cause`) is what the last attempt got.
 */
export class EnvoySendUnconfirmedError extends Error {
  override readonly name = "EnvoySendUnconfirmedError";
  /** Whether Envoy recognises a resend under `idempotencyKey` inside the window as a repeat. */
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
  readonly subscribe: (input: SubscribeInput) => Promise<SubscribeResult>;
  readonly unsubscribe: (input: UnsubscribeInput) => Promise<void>;
  readonly getInterest: (sessionID: string) => Promise<Interest>;
  /** The send's result, or {@link KeyTakenResult} when another sender's message already holds its
   *  idempotency key, so nothing was delivered for this caller. */
  readonly send: (input: SendInput) => Promise<SendResult | KeyTakenResult>;
  /** The publish's result, or {@link KeyTakenResult} as for a send. */
  readonly publish: (input: PublishInput) => Promise<PublishResult | KeyTakenResult>;
  /**
   * Deletes the session's registry entry. With `clientInstanceID` the listener deletes the entry
   * only when it carries the same instance id or none, so a departing client instance never
   * deletes the registration a successor instance made under the same session id; without one
   * the entry is deleted as before. The listener's answer says whether the entry stayed, and
   * this resolves `void` because no caller acts on it: a deregistering client has nothing to
   * retry either way. `timeoutMs` is the time its caller has left, a shutdown's budget: one
   * attempt, its credential waiting on that time less the request's reserve
   * (`credentialDeadline`), so a credential still waiting on a trade leaves the DELETE time to go
   * without it.
   */
  readonly unregisterSession: (input: {
    readonly sessionID: string;
    readonly clientInstanceID?: string;
    readonly timeoutMs?: number;
  }) => Promise<void>;
  /**
   * Claims `role` for the session. A soft claim (`soft`) naming a predecessor
   * (`previousSessionID`) takes the role from it only when that predecessor has no live registry
   * entry, when its live entry carries this client instance's own instance id, or when either
   * side carries no instance id; any other live holder keeps the role and is reported as
   * `{ claimed: false, holder }`. On any claim, `previousSessionID` also names the session the
   * claim replaces, whose unread direct and role messages a listener that supports it hands to
   * this session once the claim lands and that session is not live. A granted claim answers the
   * listener's warnings about it beside the interest row, such as a handover of that session it
   * did not make; the caller logs each.
   */
  readonly setRole: (input: SetRoleInput) => Promise<SetRoleResult>;
  readonly getRole: (role: string) => Promise<RoleInfo>;
  readonly listSessions: (input?: ListSessionsInput) => Promise<readonly SessionInfo[]>;
};

/**
 * A call this client makes: one of `EnvoyClient`'s, or `handBack`, the stop's release of one role
 * hold (`stopHandBack`), which only a host's stop makes (R24 of dispatch://INFRA-3589).
 */
export type EnvoyCall = keyof EnvoyClient | "handBack";

/**
 * The stop gate's one list (R24 of dispatch://INFRA-3589): what becomes of each call once the
 * host's stop has begun (`EnvoyClientConfig.stopping`). Every call of the session's registration
 * and role state is refused: a registration and a heartbeat (`subscribe`), a removal of topics
 * (`unsubscribe`), a read of the session's registry entry (`getInterest`), a role claim, transfer
 * or re-assertion (`setRole`) and a role read (`getRole`). These calls are sent: the stop's own
 * (its DELETE, `unregisterSession`, and, from a host whose stop hands its roles back, the
 * hand-back of each role hold, `stopHandBack`), the session's own content (`send`, `publish`: a
 * message the model asked for before or as the stop began, which is worse lost than sent), and
 * the list of sessions (`listSessions`), which changes nothing at the listener. A call added to
 * the client must be named here, or the client does not compile.
 */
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

/**
 * A call the stop gate refused (`STOP_GATE`) before any attempt of it was sent: the host's stop
 * had begun (`EnvoyClientConfig.stopping`), so the listener acted on no attempt of the call. An
 * attempt that reached no route of the listener (`RequestOptions.onNotSent`) counts as not sent,
 * and so does one the listener answered with the `503` that says it sent nothing
 * (`EnvoyApiError.notSent`), which reached the listener and stored nothing. A call an
 * earlier attempt of which was sent never throws this: when the gate refuses its retry, it throws
 * that attempt's own error, as a call whose retries ran out does, since that attempt may have
 * landed. A caller tells this refusal apart by its class (`instanceof EnvoyStoppingError`);
 * `call` names the call.
 */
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

/** The gate-free hand-back of each client `createEnvoyClient` made (`stopHandBack`). */
const handBacks = new WeakMap<EnvoyClient, (input: UnsubscribeInput) => Promise<void>>();

/**
 * The stop's release of one role hold on `client` (R24 of dispatch://INFRA-3589): the removal of
 * the role's topic, naming the process that held it (`UnsubscribeInput.clientInstanceID`), which
 * the client's stop gate lets through. Only a host's stop calls it, and only a host whose stop
 * hands its roles back: the Envoy entry's stop hands back each hold, and claude-envoy's stop
 * hands back none (`@legion/pi-shared/role-claim-stopping`). The stop's DELETE is
 * `EnvoyClient.unregisterSession`, which the gate never refuses. A client `createEnvoyClient`
 * did not make has no gate, so its hand-back is its own `unsubscribe`.
 */
export function stopHandBack(client: EnvoyClient): (input: UnsubscribeInput) => Promise<void> {
  return handBacks.get(client) ?? ((input) => client.unsubscribe(input));
}

type RequestOptions = {
  readonly timeoutMs?: number;
  readonly retry?: boolean;
  /** An earlier attempt of the same logical call may have taken effect. */
  readonly afterUnanswered?: boolean;
  /** Called for each attempt that got no answer, or a 5xx or a 408 (`mayHaveReachedServer`) other
   *  than the listener's word that it sent nothing (`EnvoyApiError.notSent`): one the listener may
   *  have acted on. */
  readonly onUnanswered?: () => void;
  /**
   * Called when the call fails on an attempt that reached no route of the listener: its
   * credential could not be minted and the listener's auth gate answered 401 to the request
   * sent without it, or the attempt's deadline ended while the credential waited, so nothing
   * was sent. Such an attempt is retried as an unanswered one is, but is never one the listener
   * may have acted on.
   */
  readonly onNotSent?: () => void;
  /** Called as each attempt starts, so a caller can say how many it made. */
  readonly onAttempt?: () => void;
  /**
   * Whether an attempt's bus-outage 503 (`isBusUnanswered`) is the call's error when a later
   * attempt gets no answer, sends nothing or gets a 5xx that names no reason. A registration and
   * a removal set it. The listener may have done part of the call before that 503: a
   * registration's consumer may exist though its record was not written, and a removal may have
   * freed the claim or written the record. A retry that then got no answer tells nothing more, so
   * the caller is told of the 503: the session is told that the registration is not recorded for
   * certain (`inboundUnavailable`), and a removal is warned as one that may already have landed.
   * A later attempt's refusal is still the call's error: a 4xx, and a 5xx that names a reason (a
   * registration's `no_grant`, `consumer_limit` or `consumer_error` 503), since the listener
   * answered the call itself. Every other call throws what its last attempt got, because its
   * callers read that: a send's unconfirmed error names it.
   */
  readonly busUnansweredStands?: boolean;
  /**
   * The session this call acts for, where its body names one the listener binds to the
   * credential: a subscribe, an unsubscribe, a deregistration, a role claim, and a
   * send's or a publish's `source_session`. The listener answers 403 to a body naming a session
   * its broker token does not (`sessionNotBound`, packages/envoy/cmd/listener/brokerauth.go), so
   * the credential is asked for that session's own headers rather than the caller's current
   * ones; a call this process makes for the session it has just left — the hand-back of a role
   * that session still holds — is the one that needs it. A read of another session's record
   * names none: those are not narrowed, and asking for a credential of a session this process
   * never acted as would trade for a name the broker refuses.
   */
  readonly actingSession?: string;
  /** Whether the call names the key-taken answer as one it reads (`READS_HEADER`): a send or a
   *  publish that names its source session. */
  readonly readsKeyTaken?: boolean;
  /**
   * Whether the call's last attempt is its caller's last word: `false` for a caller that makes
   * the call again itself while its own budget fits another round (`setRole`'s conditional
   * rounds), so a trade still unanswered holds that attempt back too (`attemptOnce`). Unset, the
   * call's last attempt is the last word.
   */
  readonly lastWord?: boolean;
};

/** One attempt's outcome: the listener's status and body; no answer, and why; nothing that
 *  reached a route of the listener, and why (`RequestOptions.onNotSent`); or nothing sent,
 *  because the stop gate refused the attempt (`STOP_GATE`). */
type AttemptOutcome =
  | {
      readonly response: Response;
      readonly body: string;
      readonly bodyReadFailed?: true;
      readonly presented?: Readonly<Record<string, string>>;
    }
  | { readonly unanswered: unknown }
  | { readonly notSent: unknown }
  | { readonly stopping: true };

/**
 * The one place the client's call timing resolves: a configuration names a per-attempt timeout
 * and whether a failed call is retried, and whatever it leaves unset comes from the declarations
 * in `@legion/contracts`, which weigh a whole call's cost against the live window a refresh must
 * renew a session's registration inside. A per-request override (`RequestOptions.timeoutMs` and
 * `RequestOptions.retry`) still overrides what this returns, for the one call it is given on.
 */
export function resolveCallTiming(config: Pick<EnvoyClientConfig, "timeoutMs" | "retry">): {
  timeoutMs: number;
  attempts: number;
  retryDelayMs: number;
} {
  return {
    timeoutMs: config.timeoutMs ?? LISTENER_CALL_TIMEOUT_MS,
    attempts: config.retry === false ? 1 : LISTENER_CALL_ATTEMPTS,
    retryDelayMs: LISTENER_CALL_RETRY_DELAY_MS,
  };
}

export function createEnvoyClient(config: EnvoyClientConfig): EnvoyClient {
  // Its user info held: Bun sends it as `Authorization: Basic` where no credential's header
  // replaces it, and a listener at the wrong URL can echo that (`holdUrlUserinfo`).
  const baseUrl = holdUrlUserinfo(withoutTrailingSlashes(config.baseUrl));
  const { timeoutMs, attempts, retryDelayMs } = resolveCallTiming(config);
  const retryDraw = config.retryDraw ?? Math.random;

  const credential = config.credential;
  // The tokens this client presented lately, which every excerpt of an answer redacts beside the
  // credential's secret now: a renewal can come between a request and its answer (`SentTokens`).
  const sent = new SentTokens();
  const tokens = (): readonly string[] => sent.with(credential?.secret() ?? "");

  /** `url` as a text names it: on a clean base, as built, and otherwise the base's phrase. */
  const shown = (url: string): string => requestForText(baseUrl, url, ENVOY_URL_SETTING);

  /** `raw`, the body of a 2xx answer to `method` `path`, as JSON. One that is not JSON throws a
   *  `SyntaxError` naming the body through `bodyForText`, never the parser's own message, which
   *  quotes the word it stopped at: whatever answered in the listener's place chose that word. */
  const answerJson = (raw: string, method: string, path: string): unknown => {
    try {
      return JSON.parse(raw);
    } catch {
      const named = bodyForText(raw, tokens(), "JSON");
      throw new SyntaxError(`${method} ${shown(`${baseUrl}${path}`)} answered with ${named}`);
    }
  };

  /** A call that got no answer, as our own error: the runtime's own error repeats the host it
   *  dialed, which an unclean base names (`https://user:p@ssword` dials `ssword`), so it is named
   *  by its class and kept as no cause. */
  const noAnswer = (method: string | undefined, url: string, error: unknown): Error =>
    new Error(`${method ?? "GET"} ${shown(url)} got no answer: ${errorClass(error)}`);

  const attemptOnce = async (
    url: string,
    init: RequestInit,
    deadlineMs: number,
    actingSession: string | undefined,
    refusedByStop: () => boolean,
    lastWord: boolean
  ): Promise<AttemptOutcome> => {
    // The stop gate, read before the attempt starts and again after its credential's wait, the
    // last wait before the request is sent. Both reads are synchronous, so the request still
    // leaves in the turn a bearer's headers are taken in.
    if (refusedByStop()) return { stopping: true };
    let response: Response;
    // What a credential that could not mint said, where one could not. A listener that asks for
    // no credential answers the same with or without one, so a broker that is down or refused
    // this machine's trade must not take those calls down: the request goes without the headers
    // and stands or falls on the listener's own answer, and `withoutCredential`'s notice says why,
    // since such a listener's answer does not say. A listener that did want one answers 401, and
    // that is reported as the failed trade it really is, below.
    let unminted: unknown;
    // The notice of this attempt's going without a credential, where it does and the reason is
    // known: asked for as the request leaves, so it names the session it was sent for, and given
    // once the request may have reached the listener.
    let withoutNotice: (() => void) | undefined;
    // One deadline for the whole attempt, `deadlineMs` (the listener's 5 s), and the credential
    // waits on all of it but the request's reserve (`credentialDeadline`: 4 s of 5, the request
    // 1 s). A broker credential that hands over its live token when its wait ends leaves the
    // request that second to be sent and answered; one still waiting then stops. A pod's missing
    // registration goes without it in that second, as a credential that could not mint at all does;
    // a trade the broker has not answered yet does so only on its caller's last word (below).
    const deadline = AbortSignal.timeout(deadlineMs);
    const waited = credentialDeadline(deadline, deadlineMs);
    let presented: Readonly<Record<string, string>> | undefined;
    try {
      const headers = new Headers(init.headers);
      // Awaited only when the credential answers with a promise. A bearer answers at once, and
      // an awaited microtask here would let whatever the caller does next — the plugin's NATS
      // drain at shutdown — start before this request leaves.
      try {
        const ready = credential?.headers(init.method ?? "GET", url, actingSession, waited);
        presented = ready instanceof Promise ? await ready : ready;
      } catch (error) {
        unminted = error;
      }
      // The attempt's own deadline leaves nothing to send: the attempt sent nothing, and fails in
      // the credential's own words (a pending registration names its session).
      if (unminted !== undefined && deadline.aborted) return { notSent: unminted };
      if (refusedByStop()) return { stopping: true };
      if (unminted !== undefined && credential?.allowAnonymousFallback === false) {
        return { notSent: unminted };
      }
      // A trade still under way when the credential's share ended is a credential on its way,
      // not one this machine lacks or the broker refused: a process's first trade, or the first
      // after its token lapsed, can take a little over a share (a person's trade renews their
      // identity token at the issuer before the broker answers). So the attempt sends nothing,
      // and the next one waits on the same trade. The attempt that is its caller's last word (the
      // call's last, unless the caller makes the call again itself: `RequestOptions.lastWord`)
      // goes without it, so a broker that never answers still leaves a listener that asks for no
      // credential its calls.
      if (unminted instanceof TradeUnansweredError && !lastWord) return { notSent: unminted };
      sent.note(presented);
      for (const [name, value] of Object.entries(presented ?? {})) headers.set(name, value);
      if (presented === undefined) {
        const why = unminted === undefined ? config.noCredential : unmintedText(unminted);
        if (why !== undefined) withoutNotice = config.withoutCredential?.(why, actingSession);
      }
      // No call follows a redirect: the listener answers none, so a 3xx is something in its
      // place, and followed it would turn a POST into a GET (301, 302, 303) or send it again to
      // another origin (307, 308). The 3xx is the call's answer, which reached no listener.
      response = await config.fetch(url, {
        ...init,
        headers,
        signal: deadline,
        redirect: "manual",
      });
    } catch (error) {
      // A name that did not resolve, or a connection nothing took, sent nothing to any listener:
      // retried as an unanswered attempt is, but never one the listener may have acted on. Only
      // a request that may have left is told as sent without a credential.
      const failed = noAnswer(init.method, url, error);
      if (reachedNothing(error)) return { notSent: failed };
      withoutNotice?.();
      return { unanswered: failed };
    }
    withoutNotice?.();
    if (unminted !== undefined && response.status === 401) {
      // The listener wanted the credential this machine could not mint: a listener that requires
      // one answers a request without it 401 at its auth gate, before any route runs
      // (`apiauth.go`), once its /v1 has opened; while it starts, its starting gate answers every
      // request 503 ahead of that auth gate (`starting_gate.go`), which this client reads as any
      // 503. The 401 is no answer about the call itself, and nothing the call asked was done, so it
      // retries as an unanswered attempt does — the broker may have come back — but is never one
      // the listener may have acted on, and the error names both halves. A 403 is the listener's
      // own refusal of what the call asked (a send's capability, a denied publish), and stands as
      // its answer.
      return {
        notSent: new Error(
          `${init.method ?? "GET"} ${shown(url)} answered ${response.status}, and ${unmintedText(unminted)}`,
          { cause: unminted }
        ),
      };
    }
    // The body is read under the same deadline. A 4xx whose body does not arrive keeps its status
    // and request count, with a local marker for publishers that must decide whether to retry.
    // Any other answer whose body does not arrive is no answer.
    try {
      return {
        response,
        body: await response.text(),
        ...(presented === undefined ? {} : { presented }),
      };
    } catch (error) {
      if (response.status >= 400 && response.status < 500) {
        return {
          response,
          body: `(its body did not arrive: ${errorClass(error)})`,
          bodyReadFailed: true,
          ...(presented === undefined ? {} : { presented }),
        };
      }
      return { unanswered: noAnswer(init.method, url, error) };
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
    // Whether the stop gate refuses this call once the host's stop has begun (`STOP_GATE`), read
    // at each attempt, a retry's included.
    const gated = STOP_GATE[call] === "refused";
    const refusedByStop = (): boolean => gated && config.stopping?.() === true;
    // The last bus-outage 503 an attempt got, where the caller asked for it (`busUnansweredStands`).
    let busUnanswered: EnvoyApiError | undefined;
    // Whether an attempt reached the listener, answered or not: one the listener may have acted
    // on. A `notSent` attempt reached no route of it, and the listener's word that an attempt sent
    // nothing (`EnvoyApiError.notSent`) says it did not act on that one.
    let sent = false;
    // Whether an earlier attempt got no answer, a 5xx or a 408, after which the listener may have
    // acted on the call: a later answer that it sent nothing then speaks for that attempt alone.
    let unanswered = options.afterUnanswered === true;
    // What the call throws where no attempt follows the last failed one: the error that attempt
    // ends the call with, as each branch below says.
    let lastEnd: (() => unknown) | undefined;
    for (let attempt = 0; attempt < tries; attempt += 1) {
      options.onAttempt?.();
      const lastAttempt = attempt + 1 >= tries;
      const outcome = await attemptOnce(
        url,
        init,
        options.timeoutMs ?? timeoutMs,
        options.actingSession,
        refusedByStop,
        lastAttempt && options.lastWord !== false
      );
      if ("stopping" in outcome) {
        // A retry the gate refused after an attempt was sent ends the call as its retries running
        // out would: that attempt may have landed, so its own outcome is the call's answer. Only
        // a call none of whose attempts was sent says it was not sent.
        if (sent && lastEnd !== undefined) throw lastEnd();
        throw new EnvoyStoppingError(call, init.method ?? "GET", shown(url));
      }
      let end: () => unknown;
      if ("unanswered" in outcome) {
        unanswered = true;
        options.onUnanswered?.();
        sent = true;
        end = () => busUnanswered ?? outcome.unanswered;
      } else if ("notSent" in outcome) {
        end = () => {
          options.onNotSent?.();
          return busUnanswered ?? outcome.notSent;
        };
      } else {
        const { response, body } = outcome;
        if (response.ok) return body;

        // A body that is not the listener's error JSON was written by something in its place,
        // which can echo the request back: the error names it in one redacted line with the
        // tokens this client presents, and a redirect, which is never followed (`attemptOnce`),
        // by the origin it pointed at (`EnvoyApiError`).
        const redacted = tokens();
        const rawRetryAfter = response.headers.get("Retry-After")?.trim();
        const retryAfterHeader =
          rawRetryAfter === undefined || rawRetryAfter === "" ? undefined : rawRetryAfter;
        let tokenInvalidated = false;
        if (
          response.status === 401 &&
          outcome.bodyReadFailed !== true &&
          outcome.presented !== undefined &&
          credential?.stale !== undefined
        ) {
          let inactive = false;
          try {
            const parsed = ErrorWireSchema.safeParse(JSON.parse(body));
            if (parsed.success) inactive = brokerTokenNotActive(parsed.data);
          } catch {
            // Non-JSON 401 is never a coded inactive-token refusal.
          }
          if (inactive) {
            try {
              tokenInvalidated =
                credential.stale(options.actingSession, outcome.presented) === true;
            } catch {
              // A failed invalidator supplies no refresh evidence. Preserve the coded HTTP
              // refusal rather than turn it into an untyped error a publisher would retry.
            }
          }
        }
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
            bodyReadFailed: outcome.bodyReadFailed === true,
            retryAfterHeader,
            tokenInvalidated,
            roleClaim: call === "setRole",
          }
        );
        // An attempt answered with a 5xx or a 408 is sent again (`mayHaveReachedServer`). The
        // listener writes no 408, so one is a hop's timeout, and a hop can count it after it
        // forwarded the whole request. Such an attempt may have reached the listener, which may
        // have acted on it (`onUnanswered`), except the listener's 503 that says nothing was sent
        // (`notSent`), which is sent again under the same key but is no attempt the listener may
        // have acted on. A 429 or a 401 is returned without an HTTP resend; the owning autonomous
        // publisher decides whether it can retry, and owns that retry's key, wait and stop gates.
        if (!mayHaveReachedServer(response.status)) throw error;
        if (!error.notSent) {
          unanswered = true;
          options.onUnanswered?.();
          sent = true;
        }
        if (options.busUnansweredStands === true && isBusUnanswered(error)) busUnanswered = error;
        // A 5xx that names a reason is the listener's refusal of the call, which stands.
        end = () => (error.reason === undefined ? (busUnanswered ?? error) : error);
      }
      lastEnd = end;
      if (!lastAttempt) {
        await waitForRetry(Math.round(retryDelayMs / 2 + (retryDraw() * retryDelayMs) / 2));
        continue;
      }
      throw end();
    }
    throw new Error("Envoy request exhausted retries");
  };

  const post = (call: EnvoyCall, path: string, body: object, options?: RequestOptions) =>
    request(
      call,
      path,
      {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          ...(options?.readsKeyTaken === true ? { [READS_HEADER]: READS_KEY_TAKEN } : {}),
        },
        body: JSON.stringify(body),
      },
      options
    );

  // What POST /v1/interests/subscribe carries.
  const subscribeBody = (input: SubscribeInput) => ({
    session_id: input.sessionID,
    dir: input.directory,
    topics: input.exactTopics ? input.topics : expandSubscriptionTopics(input.topics),
    port: input.port,
    title: input.title,
    ...(input.capabilities === undefined ? {} : { capabilities: input.capabilities }),
    driving: input.driving,
    ...(input.selfSubscribed === undefined ? {} : { self_subscribed: input.selfSubscribed }),
    delivery: input.delivery,
    // The client instance driving this session (`clientInstanceID`), omitted when the
    // caller has none so an older listener sees an unchanged body. The listener stores it
    // on the registry entry, where a soft role claim and a deregistration compare it.
    ...(input.clientInstanceID === undefined ? {} : { client_instance_id: input.clientInstanceID }),
    // Where this session process actually runs (machineID(): ENVOY_MACHINE_ID, falling
    // back to the kernel hostname), sent on every subscribe and heartbeat (registerSession
    // re-subscribes on each tick). The listener stores it separately from the registering
    // listener's own machine_id and reads it for no delivery: it is what a human-facing
    // list shows as the session's machine. The owner is the listener the session's stored
    // subscription names, else the one it registered through; only the owner relays the
    // session's consumer, and any other listener leaves inbox messages to it silently.
    host: machineID(),
    // JSON.stringify drops an undefined member, so a launch that names no label sends no key.
    machine_label: machineLabel(),
    // The pane this session sits in (`readTmuxPlace`), beside the machine holding it. Omitted
    // when the caller reports none, which clears the place the listener holds for this session
    // rather than keeping it: the listener's entry is built fresh from this body, so a session
    // that has left tmux stops being in a pane.
    ...(input.place === undefined ? {} : { tmux_place: input.place }),
    plugin: input.plugin.name,
    plugin_version: input.plugin.version,
  });

  // A removal of topics from the session's registry entry: the session's own (`unsubscribe`),
  // which the stop gate refuses once the stop has begun, and the stop's hand-back of a role hold
  // (`stopHandBack`), which it lets through.
  const removeTopics = async (
    call: "unsubscribe" | "handBack",
    input: UnsubscribeInput
  ): Promise<void> => {
    const topics = input.exactTopics ? input.topics : expandSubscriptionTopics(input.topics);
    let shortKeys = input.exactShortKeys === undefined ? undefined : new Set(input.exactShortKeys);
    // An empty exact-only removal must not become a deregistration.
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
    await post(
      call,
      "/v1/interests/unsubscribe",
      {
        session_id: input.sessionID,
        topics: shortKeys === undefined ? topics : [...topics, ...shortKeys],
        // The process handing the interests back, omitted when the caller names none so an
        // older listener sees an unchanged body. The listener frees the role claims naming
        // this process and no others, and forces none.
        ...(input.clientInstanceID === undefined
          ? {}
          : { client_instance_id: input.clientInstanceID }),
      },
      // A removal an attempt of which got the bus-outage 503 fails with that answer where a
      // later attempt gets no answer or a 5xx that names no reason (`busUnansweredStands`): the
      // listener may already have freed the claim or written the record.
      { actingSession: input.sessionID, busUnansweredStands: true }
    );
  };

  const client: EnvoyClient = {
    subscribe: async (input) =>
      parseSubscribeAnswer(
        answerJson(
          await post(
            "subscribe",
            "/v1/interests/subscribe",
            subscribeBody(input),
            // Every call below whose body names the session it acts for presents that session's
            // own credential, since the listener binds a broker token's session to it. A
            // registration an attempt of which got the bus-outage 503 fails with that answer where
            // a later attempt gets no answer or a 5xx that names no reason (`busUnansweredStands`).
            { actingSession: input.sessionID, busUnansweredStands: true }
          ),
          "POST",
          "/v1/interests/subscribe"
        )
      ),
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
      // An attempt the listener may have acted on keeps the send unconfirmed, whatever a later
      // attempt got: a first attempt can store the message and lose its answer, and the retry
      // then find the target gone. A last attempt that reached no route of the listener (its
      // auth gate's 401 to a request sent without the credential that could not be minted), or
      // that the listener answered it sent nothing (`EnvoyApiError.notSent`), stored nothing, so
      // where no earlier attempt may have, the send was refused. A listener still starting answers
      // such a request 503 from its starting gate instead, which reads as an attempt it may have
      // acted on, so that send ends unconfirmed.
      let unanswered = false;
      let notSent = false;
      // The attempts this send made, which the unconfirmed error names: fewer than the client's
      // where an answer ends the send early, such as a 2xx whose body does not parse.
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
        // A 2xx whose body does not parse is the listener's word that cannot be read. An answer
        // that says only that another sender's message holds the key is read before the whole
        // envelope, which it never is (KeyTakenWireSchema).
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
      // A no_receiver target runs but takes no message into its conversation now. The listener
      // names no registry state for it, and this reads none in: `live` would say the message
      // reaches it.
      if (response.state === "no_receiver") return { ...stored, state: "no_receiver" };
      return {
        ...stored,
        recipientState: response.recipient_state ?? "live",
        // Only `stopped` and `no_receiver` are read as themselves: an answer with no state is an
        // older listener's, and a word this build does not know says nothing about the target
        // that is worth acting on.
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
            // Omitted unless the caller set it, so an older listener sees an unchanged request.
            ...(input.keep === undefined ? {} : { keep: input.keep }),
          },
          input.sourceSessionID === undefined || input.sourceSessionID === ""
            ? {}
            : { actingSession: input.sourceSessionID, readsKeyTaken: true }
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
    unregisterSession: async (input) => {
      // The query parameter is omitted without an instance id, so that request stays
      // byte-for-byte what an older client sent and the listener deletes unconditionally.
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
      // `soft`, `previous_session_id` and `client_instance_id` are omitted from
      // the wire unless set, so an older listener sees an unchanged hard-claim
      // request from a caller that sets none of them. `previous_session_id` is
      // sent on a hard claim as well as a soft one: it names the session this
      // claim replaces, whose unread messages the listener hands over, and a
      // listener older than that ignores it on a hard claim. The claim's own
      // `client_instance_id` is the process it is made for: the listener
      // records it on the claim, and weighs a claim under the holder's own
      // session id against the standing claim's. A soft claim against a live
      // predecessor is still decided by the instance id each side's registry
      // entry carries (`SubscribeInput.clientInstanceID`).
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
          raw = await post("setRole", "/v1/roles/set", body, { actingSession: input.sessionID });
        } else {
          // Thirty seconds covers a short listener restart. Each attempt has at most five
          // seconds; the doubling wait is capped at two seconds and at the remaining budget.
          const ROUND_MS = 5_000;
          const ROUND_WAIT_MAX_MS = 2_000;
          const deadline = performance.now() + 30_000;
          let wait = 250;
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
                  retry: false,
                  afterUnanswered: conditioned,
                  timeoutMs: Math.min(timeoutMs, remaining, ROUND_MS),
                  // A round held for a trade still unanswered is not sent and is made again, so
                  // it is held while the budget fits two more rounds and their longest wait.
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
              if (conditioned && error instanceof EnvoyApiError && error.details.status === 405) {
                // An older listener knows no conditional route: retain its original retry rules.
                retryState.legacy = true;
                retryState.conditioned = false;
                conditioned = false;
                raw = await post("setRole", "/v1/roles/set", body, {
                  actingSession: input.sessionID,
                });
                break;
              }
              if (conditioned && error instanceof EnvoyApiError && error.details.status === 503) {
                throw error;
              }
              if (!conditioned && unanswered) {
                conditioned = true;
                retryState.conditioned = true;
              }
              const notWritten = error instanceof EnvoyApiError && error.notSent;
              if ((!unanswered && !notSent && !notWritten) || error instanceof EnvoyStoppingError) {
                throw error;
              }
              const left = deadline - performance.now();
              if (left <= 0) throw error;
              await waitForRetry(Math.min(wait, left));
              if (performance.now() >= deadline) throw error;
              wait = Math.min(wait * 2, ROUND_WAIT_MAX_MS);
            }
          }
        }
      } catch (error) {
        // A soft claim refused by a live holder is an outcome, not a failure:
        // the listener answers 409 with the holder's id.
        if (error instanceof EnvoyApiError && error.details.status === 409) {
          let answer: unknown;
          try {
            answer = JSON.parse(error.details.responseBody);
          } catch {
            // A 409 whose body did not arrive, or is not JSON, names no holder: it stays the refusal.
            throw error;
          }
          const held = RoleHeldWireSchema.safeParse(answer);
          if (held.success) {
            return {
              claimed: false,
              holder: held.data.holder,
              ...(conditioned ? { conditioned: true } : {}),
            };
          }
        }
        throw error;
      }
      const { warnings, ...interest } = RoleSetWireSchema.parse(
        answerJson(raw, "POST", "/v1/roles/set")
      );
      return { claimed: true, interest, warnings };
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

/**
 * A blank source session is no source session. The listener's own JSON drops an empty
 * `source_session` on the way back out (`omitempty`), so sending one costs the recipient both
 * the sender label and the reply hint while looking, to the sender, like an attributed message.
 */
function sourceSession(sessionID: string | undefined) {
  return sessionID === undefined || sessionID === "" ? {} : { source_session: sessionID };
}

/**
 * A listener's `last_seen` as a result's `lastSeen`: omitted rather than zero when the listener
 * names none, so a reader never reads 1970 as a last registration.
 */
function lastSeenOf(lastSeen: number | undefined) {
  return lastSeen === undefined || lastSeen <= 0 ? {} : { lastSeen };
}
