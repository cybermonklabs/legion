import { legacyAgentSubject, topicForms } from "@legion/contracts";
import { z } from "zod";
import {
  type DedupeIdentity,
  DedupeIdentitySchema,
  type InboundEnvelope,
  renderInbound,
} from "./delivery";
import { type DeliveryLedger, envoyNoticeText } from "./delivery-ledger";
import { decodeRelayFrame, type RelayFrame, RelayHeader, type RelayMessage } from "./relay-frame";
import { subjectsOverlap } from "./stream-topics";
import {
  type DeliveryAnswer,
  type DeliveryRequest,
  expandSubscriptionTopics,
  type ResumePoint,
} from "./transport";

/**
 * The core subject the owning listener relays a session's durable consumer on: this prefix and the
 * session id. The stream does not store it. The listener's `DeliverSubjectPrefix` is the same.
 */
export const DELIVER_SUBJECT_PREFIX = "notifications.envoy.deliver.";

/** The subject a session's relay frames arrive on. */
export function deliverSubject(sessionID: string): string {
  return `${DELIVER_SUBJECT_PREFIX}${sessionID}`;
}

/**
 * A session's answers on a frame's reply subject, each exactly one ASCII word. `received`: the
 * frame decoded, before any host work. `progress`: still held unwritten (the listener extends the
 * ack wait). `done`: written, or skipped, suppressed, rejected or a duplicate (the listener acks
 * it); it also counts as `received`. `nak`: the session cannot take it (the listener redelivers).
 * `undeliverable`: the session will never be given it (refused past the bound, or below a frame
 * the host placed); the listener tells its sender and acks it, and `done` follows it at once, so
 * a listener that predates the word acks the frame on that `done`. Beside them a frame's reply
 * subject carries two bodies that answer nothing, a refusal's class (`RefusedReply`) and a refusal
 * episode's summary (`RefusalSummary`): an owning relay that predates them ignores them, as it
 * ignores any other body, and an edge's relay socket that predates them answers
 * `publish_not_granted`, which the socket client logs once and which leaves the socket open.
 */
export type RelayReply = "received" | "progress" | "done" | "nak" | "undeliverable";

/**
 * Why the host could not take a frame, in the order a refusal summary lists them. `busy`: its
 * `deliver` threw for the frame. `switch`: it is no longer on the frame's session, or that
 * session's relay closed while the process lives (a switch, a `/clear`). `shutdown`: its process
 * is stopping. `claim_release`: it released the frame's delivery claim. `startup_deferral`: a
 * controller held a person's request back during its startup turn. `other`: any other refusal.
 */
const REFUSAL_CLASSES = [
  "busy",
  "switch",
  "shutdown",
  "claim_release",
  "startup_deferral",
  "other",
] as const;

export type RefusalClass = (typeof REFUSAL_CLASSES)[number];

/** Why a session's relay closed, which classes the frames its close naks. */
export type CloseRefusal = Extract<RefusalClass, "switch" | "shutdown">;

/**
 * Why the session refuses a frame, sent on each of the frame's reply subjects at each refusal, so
 * the listener knows the class of each refusal of a stored message even where no summary reaches
 * it: a refusal the client holds the frame for and answers no `nak`, each `nak` of `close`, and a
 * host's `nak` after it placed the frame. A frame that arrives after `close` sends none.
 */
export type RefusedReply = `refused:${RefusalClass}`;

/**
 * One refusal episode, told to the listener on a reply subject so that it reaches the listener's
 * log: `refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>`. `end` is `taken` (the
 * host placed a frame: its `deliver` returned without a throw, it released the frame, or it
 * answered it `done`), `undeliverable` (the frame the host refused passed the bound) or `closed`
 * (the relay closed); `refused_ms` runs from the episode's first refusal to its end and
 * `last_refusal_ms` to its last refusal, both whole milliseconds on the host's monotonic clock;
 * `classes` are the episode's distinct classes joined by `+`, in the order `RefusalClass` lists
 * them. No reply word begins `refusal:`.
 */
export type RefusalSummary =
  `refusal:${"taken" | "undeliverable" | "closed"}:${number}:${number}:${number}:${string}`;

/** How often a held frame's `progress` goes out; the listener's ack wait is 60 s. */
export const RELAY_PROGRESS_INTERVAL_MS = 20_000;

/**
 * How long the client goes on giving the host a frame it refuses, counted from the first refusal:
 * the relay's retry window. Each wait is cut to the time left to it, so a frame's last hand-off is
 * at the bound, and a refusal at or past it makes the frame undeliverable. A placeholder until
 * production's measured refusal times set it, which they must before the hold ships.
 */
export const RELAY_REFUSAL_BOUND_MS = 30_000;

/** How long the notice of an undeliverable frame, and each try of the host's answer to its
 *  sender, may run before the client logs it as not ended. Neither holds the stream. */
export const UNDELIVERABLE_STEP_LIMIT_MS = 30_000;

/**
 * How many owed host answers (`ConsumerDeliveryHost.undeliverable`) the snapshot keeps: one per
 * frame made undeliverable whose sender the host has not answered yet. A session that keeps
 * losing frames while its answers fail drops the oldest past this, with a log line, rather than
 * grow the state it stores with every write.
 */
export const OWED_ANSWERS_KEPT = 64;

/**
 * How much earlier than a topic's follow time a frame stored on it may be and still be shown. The
 * follow time is the plugin's clock and the stored time the NATS server's: a frame stored just
 * after the follow must not be dropped for a clock a little ahead, which would lose it, while one
 * stored this little before the follow is shown, which costs nothing.
 */
export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

/** The first wait before a refused frame goes to the host again, and the ceiling its doubling
 *  stops at: the listener's own retry ladder (`relayNakDelayFor`, `relayRetryFirst`,
 *  `relayRetryMax`), so a frame comes back on the steps it came back on when the listener resent
 *  it. */
export const RELAY_RETRY_FIRST_MS = 1_000;
export const RELAY_RETRY_MAX_MS = 30_000;

/** The wait before the next try after `retries` earlier tries: 1, 2, 4, 8 and 16 s, then 30 s. */
export function relayRetryDelay(retries: number): number {
  return Math.min(RELAY_RETRY_FIRST_MS * 2 ** retries, RELAY_RETRY_MAX_MS);
}

/**
 * How many frames the host placed and answered `done` are remembered, so that a copy of one that
 * comes back below a later placed frame is answered `undeliverable` without telling the session
 * it was never shown, which it was. A copy comes back only while its `done` has not reached the
 * server, and the server holds at most the session consumer's limit of unacked frames
 * (`bus.SessionConsumerMaxAckPending`, 1,024).
 */
export const PLACED_KEYS_KEPT = 1_024;

/**
 * How many keys of frames made undeliverable the snapshot keeps, oldest dropped first: a copy of
 * such a frame comes back only while its `done` has not reached the server, which holds at most
 * the session consumer's limit of unacked frames (`bus.SessionConsumerMaxAckPending`, 1,024).
 */
export const UNDELIVERABLE_KEYS_KEPT = 1_024;

/** A random string per plugin NATS connection: the registration's `delivery.epoch`. */
function newEpoch(): string {
  return crypto.randomUUID();
}

/** One NATS connection's epoch: its id, and when it began on the host's clock. */
export interface ConsumerEpoch {
  readonly id: string;
  readonly startedAt: number;
}

/**
 * A notice the session is told once: messages may be missing. The relay is the one place that
 * learns of a gap, from the registration answer or a frame's `Envoy-Gap` header, so this is the
 * one place a gap notice is worded; the host renders it as it renders a failure notice
 * (`envoyNoticeText`, `gapNoticeFields`).
 */
export interface ConsumerGapNotice {
  readonly kind: "retention_gap" | "stream_recreated";
  readonly message: string;
}

const GAP_MESSAGES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap:
    "The notification stream no longer holds some messages published to this session while it was away: messages older than 72 hours may be missing.",
  stream_recreated:
    "Envoy's notification stream was recreated, so messages published to this session before that may be lost.",
};

/**
 * A frame handed to the host. The host answers it once: `done` when the frame is written to the
 * session's record (or skipped, suppressed, rejected), `nak` when the session cannot take it.
 * Until then `progress` goes out every 20 s. `release` says the host placed the frame and only
 * work after it is left (a side question whose model call runs off the queue, a command whose
 * answer is still out), so the next frame may go; `done` releases it too, and so does `deliver`
 * returning. A host releases a frame only once it placed it. Each is idempotent; nothing is
 * answered after `done` or `nak`.
 */
export interface ConsumerFrame extends RelayFrame {
  /** The first arrival of this held frame on the host's monotonic clock, before the queue. */
  readonly receivedAtMonotonicMs: number;
  /**
   * Delivered before (`delivered` > 1) or stored before the current epoch began: a late side
   * question never starts a side turn, it is shown as a card.
   */
  readonly late: boolean;
  done(): void;
  /**
   * The session cannot take the frame; `refusal` says why (`other` unless named). Before the
   * host placed the frame it is a refusal: the client holds the frame, and every frame after it,
   * and gives it to the host again (`ConsumerDeliveryHost.deliver`). After the placement the
   * frame goes back to the stream: `refused:<refusal>`, then `nak`.
   */
  nak(refusal?: RefusalClass): void;
  release(): void;
}

export interface ConsumerDeliveryHost {
  /**
   * Hands a frame to the session. Frames come in stream order, one at a time: the next waits until
   * the host places this one (this returns without a throw, its promise resolving for an async
   * host, or the host releases or answers the frame `done`) or the frame is settled. A throw
   * before the placement, or the host's `nak`, is a refusal: the client sends `refused:<class>`,
   * holds the frame and every later one, and hands the frame here again after 1, 2, 4, 8 and 16
   * s, each wait cut to the time left to `RELAY_REFUSAL_BOUND_MS` from the frame's first refusal.
   * A refusal at or past the bound makes the frame undeliverable (`undeliverable`). A throw after
   * the placement sends the frame back to the stream.
   */
  deliver(frame: ConsumerFrame): void | Promise<void>;
  /**
   * Answers the sender of a Dispatch delivery the session will never be given: its attempt gets
   * an error reply. A frame that is no Dispatch delivery has no sender to answer, and this is not
   * called for it. `done` when the answer went or was refused for good, `again` when it should be
   * tried again. The client owes the answer until then: it keeps it in its snapshot, asks it off
   * the queue on the relay's retry steps while the relay is open, each try within
   * `UNDELIVERABLE_STEP_LIMIT_MS`, and asks it again in a process that restores the snapshot. A
   * throw or a rejection counts as `again`. No frame waits for it.
   */
  undeliverable?(frame: UndeliverableFrame): UndeliverableAnswer | Promise<UndeliverableAnswer>;
  /**
   * Called by `close` for each frame the host was never handed (it waited behind another
   * frame), just before that frame's `refused:<class>` and `nak`, so the host can answer a sender
   * that would otherwise get nothing: the frame comes back to the session's next process as a
   * frame delivered before (`late`). `late` is the frame's own, fixed when it arrived. A throw is
   * logged and stops nothing.
   */
  returned?(frame: RelayFrame & { readonly late: boolean }, refusal: CloseRefusal): void;
  /** Tells the session once that messages may be missing. */
  gap(notice: ConsumerGapNotice): void;
  log(message: string, error?: unknown): void;
}

export interface ConsumerDeliveryOptions {
  readonly sessionID: string;
  readonly host: ConsumerDeliveryHost;
  /**
   * Publishes a body on a frame's reply subject (core NATS, no reply expected): a reply word, the
   * class of a refusal, or the summary of a refusal episode that ends on that frame.
   */
  readonly publish: (reply: string, body: RelayReply | RefusedReply | RefusalSummary) => void;
  /**
   * The persisted ledger of frames written (`DeliveryLedger.delivered`), which also shows the
   * session the notice of a frame it will never be given (`DeliveryLedger.liveFailed`).
   */
  readonly ledger: Pick<DeliveryLedger, "delivered" | "liveFailed">;
  /**
   * Stores the snapshot the host persists, called only when it changed since the last write; the
   * host keeps it where it keeps the session's state, and answers whether it stored it. A `false`
   * leaves the snapshot unstored, so the next change offers it again.
   */
  readonly persist: (snapshot: ConsumerDeliverySnapshot) => boolean;
  /** The host's clock, `Date.now` by default: when an epoch begins and a topic is followed. */
  readonly now?: () => number;
  /** The host's monotonic clock, `performance.now` by default: a refusal episode's times, which a
   *  step of the wall clock must not stretch or shorten. */
  readonly monotonic?: () => number;
  /** Runs `callback` every `ms` until the returned stop runs; `setInterval` by default. */
  readonly every?: (ms: number, callback: () => void) => () => void;
  /** Runs `callback` once after `ms` unless the returned stop runs first; `setTimeout` by
   *  default. */
  readonly after?: (ms: number, callback: () => void) => () => void;
  /**
   * How the notice of an undeliverable frame reads the frame (`renderInbound` by default). No
   * host sets it: `renderInbound` answers unreadable bytes with no envelope rather than a throw,
   * so a test gives a render that throws to drive what a defect inside the renderer is answered.
   */
  readonly render?: typeof renderInbound;
  /**
   * Receives each delivery event once the client logged it and answered the relay for it. No
   * host sets it yet: it is where a recorder of delivery stages plugs in.
   */
  readonly record?: (event: DeliveryEvent) => void;
}

/**
 * One delivery event of the client, each a stream key's: a refusal episode's end (`key` is the
 * episode's first refused frame), a frame made undeliverable (refused past the bound, below a
 * frame the host placed, or a copy of a frame made undeliverable before), and the answer to a late
 * copy of a frame the session already took (from its ledger `done`; of a frame the host placed
 * that no ledger holds, `undeliverable`). Every one goes through one place in the client, which
 * writes its log line and sends its reply bodies (`ConsumerDeliveryOptions.record`).
 */
export type DeliveryEvent =
  | {
      readonly kind: "episode_end";
      readonly key: string;
      readonly end: "taken" | "undeliverable" | "closed";
      readonly refusedMs: number;
      readonly lastRefusalMs: number;
      readonly refusals: number;
      readonly classes: readonly RefusalClass[];
    }
  | {
      readonly kind: "undeliverable";
      readonly key: string;
      readonly cause: "bound";
      readonly refusedMs: number;
      readonly refusals: number;
    }
  | {
      readonly kind: "undeliverable";
      readonly key: string;
      readonly cause: "late";
      readonly below: number;
    }
  | { readonly kind: "undeliverable"; readonly key: string; readonly cause: "given_up_copy" }
  | { readonly kind: "taken_copy"; readonly key: string; readonly answer: "done" }
  | {
      readonly kind: "taken_copy";
      readonly key: string;
      readonly answer: "undeliverable";
      readonly below: number;
    };

/** What the host's answer to an undeliverable frame's sender reads: the frame's stream key, the
 *  subject the stream stored it on, and its bytes. */
export interface UndeliverableFrame {
  readonly key: string;
  readonly subject: string;
  readonly data: string;
}

/** Whether the host's answer to an undeliverable frame's sender is done (it went, or was refused
 *  for good) or should be tried again. */
export type UndeliverableAnswer = "done" | "again";

/**
 * What a host persists and restores: the resume point; when each followed topic was first
 * followed, so frames stored before a follow are dropped across a restart too; the stream key
 * (`<stream id>:<sequence>`) of each frame made undeliverable, so a process that restores it never
 * hands such a frame to the host; and each host answer to such a frame's sender still owed, so a
 * process that restores it asks it again. A list is left out while it is empty, so an earlier
 * build reads what this one stores, and this one reads what an earlier build stored.
 */
export const ConsumerDeliverySnapshotSchema = z.object({
  resume: z
    .object({ stream_id: z.string().min(1), seq: z.number().int().nonnegative() })
    .optional(),
  follows: z.record(z.string(), z.number()).default({}),
  undeliverable: z.array(z.string()).optional(),
  owed: z.array(z.object({ key: z.string(), subject: z.string(), data: z.string() })).optional(),
});

export type ConsumerDeliverySnapshot = z.infer<typeof ConsumerDeliverySnapshotSchema>;

/** One session's relay delivery: decode, reply, filter, order, and track the resume point. */
export interface ConsumerDelivery {
  /** The relay subject; the host subscribes to it before it registers. */
  readonly subject: string;
  /** Takes one message from the relay subscription. */
  receive(message: RelayMessage): void;
  /** The current epoch; one begins when the delivery is created. */
  epoch(): ConsumerEpoch;
  /** Begins a new epoch: call it for every new NATS connection, then register again. */
  beginEpoch(): ConsumerEpoch;
  /**
   * The registration's `delivery` field: the epoch, and the resume point. That is where this
   * session is up to; with none — a session that has never taken a frame from a consumer — the
   * listener starts the consumer at the first message the stream holds on this session's own
   * agent subject, and at the stream's end only when it holds none.
   */
  registration(): DeliveryRequest;
  /**
   * Takes the registration's answer. An answer that reports a gap, or names another stream than
   * the resume the registration sent, tells the session once. Persists the snapshot when it
   * changed.
   */
  answered(answer: DeliveryAnswer): void;
  /**
   * Whether the session followed `topic` before a frame stored at `storedAtMs`: a frame the
   * stream kept while the session was away acts on a topic only when it predates nothing
   * (`closeReplayedRemoval`). The same clock allowance the follow filter uses applies.
   */
  followedBefore(topic: string, storedAtMs: number): boolean;
  /**
   * Takes the topics the session follows now (its agent subject is always taken, and never kept
   * among them). A new one is stamped now, so frames stored before it are dropped; a dropped one
   * is forgotten. Call it before the registration that adds a topic. Persists the snapshot when
   * it changed.
   */
  setFollowed(topics: Iterable<string>): void;
  /**
   * Forgets only `topics`, keeping every other follow and its stamp: what a registration the
   * listener refused for some topics does, since another registration may have added a topic
   * since this one took the follows (`setFollowed`), and that one's frames must still be handed
   * over. Persists the snapshot when it changed.
   */
  unfollow(topics: Iterable<string>): void;
  /** Offers the snapshot to the host's `persist`, when it changed: call it after a frame is
   *  written. */
  persist(): void;
  /**
   * Below this point the session holds nothing unwritten: the lowest stream sequence received and
   * not yet written, minus one, or, with none held, the highest sequence the session wrote or the
   * floor a registration answer left (`consumer_start - 1`, `answered`). Undefined only before
   * either of those.
   */
  resumePoint(): ResumePoint | undefined;
  snapshot(): ConsumerDeliverySnapshot;
  /** Restores what a host persisted; call it before `setFollowed`. */
  restore(snapshot: ConsumerDeliverySnapshot): void;
  /**
   * The session is replaced: every unsettled frame (the one the host holds, one it refused and
   * waits to be given again, and each frame behind them) is answered `nak`, and so is any later
   * one, and no hand-off the host has not started begins. `refusal` is why (`switch` unless
   * named): the class of each frame it naks, sent just before each of those `nak`s; a frame that
   * arrives later is answered `nak` alone.
   */
  close(refusal?: CloseRefusal): void;
}

function parseIdentity(data: string) {
  let parsed: unknown;
  try {
    parsed = JSON.parse(data);
  } catch {
    return undefined;
  }
  const identity = DedupeIdentitySchema.safeParse(parsed);
  if (!identity.success) return undefined;
  const { event_id, dedupe_key } = identity.data;
  return event_id === undefined && dedupe_key === undefined ? undefined : identity.data;
}

/** The `source` a frame's envelope names, read only for a frame below one the host placed. */
function sourceOf(data: string): unknown {
  try {
    const parsed: unknown = JSON.parse(data);
    return typeof parsed === "object" && parsed !== null && "source" in parsed
      ? parsed.source
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Whether a followed topic, expanded as the subscription it stands for, reaches a frame whose
 * subject reads as `forms`: the one "does this topic reach this frame" check the follow filter
 * asks. The caller passes the frame's forms, which it reads once per frame rather than once per
 * followed topic.
 *
 * Both sides are read in every form of their name while the rename that put a project into an
 * issue's, an agent's and a role's name is under way (`topicForms`, dispatch://INFRA-3862): the
 * listener's consumer filters carry both forms, so a frame arrives in a form the session did not
 * follow in, and this client is the last reader of it. Comparing the spellings as they stand
 * would drop every such frame, and drop it in silence (`receive` answers `done` and the resume
 * point passes it). Until the old form is refused only.
 */
function reaches(topic: string, forms: readonly string[]): boolean {
  const patterns = topicForms(topic).flatMap((form) => expandSubscriptionTopics([form]));
  return forms.some((form) => patterns.some((pattern) => subjectsOverlap(pattern, form)));
}

function every(ms: number, callback: () => void): () => void {
  const timer = setInterval(callback, ms);
  return () => clearInterval(timer);
}

function after(ms: number, callback: () => void): () => void {
  const timer = setTimeout(callback, ms);
  return () => clearTimeout(timer);
}

interface Entry {
  readonly frame: RelayFrame;
  readonly receivedAtMonotonicMs: number;
  /** The frame's event identity, parsed once as it arrived. */
  readonly identity: DedupeIdentity | undefined;
  readonly late: boolean;
  readonly replies: string[];
  readonly key: string;
  stopProgress: () => void;
  settled: boolean;
  /** The host placed the frame (`markPlaced`): its later `done` ends no refusal episode, and a
   *  later `nak` or throw sends it back to the stream rather than holding the frames after it. */
  placed: boolean;
  /** How many times the frame went to the host: an answer of an earlier hand-off is stale. */
  handOffs: number;
  /** The host refused the frame, which waits for its next hand-off and holds every later one. */
  waiting: boolean;
  /** When the host first refused the frame, on the monotonic clock: the bound counts from it. */
  firstRefusedAt: number | undefined;
  /** How many times the host refused the frame, which sets the next wait (`relayRetryDelay`). */
  refusals: number;
  /** What the host's last throw for the frame carried: the reason its notice gives. */
  refusedWith: unknown;
  stopRetry: () => void;
}

/** A refusal episode's end, as the client records it (`DeliveryEvent`). */
type EpisodeEnd = Extract<DeliveryEvent, { readonly kind: "episode_end" }>;

/** A frame the client held made undeliverable, as it records it (`DeliveryEvent`). */
type HeldUndeliverable = Extract<
  DeliveryEvent,
  { readonly kind: "undeliverable"; readonly cause: "bound" | "late" }
>;

/**
 * A run of the host's refusals: from its first refusal while none is open, to the next frame the
 * host places, to the frame it refused past the bound, or to the relay's close. Its times are on
 * the host's monotonic clock (`monotonic`).
 */
interface RefusalEpisode {
  readonly startedAt: number;
  /** The stream key of the frame its first refusal was of. */
  readonly firstKey: string;
  readonly classes: Set<RefusalClass>;
  lastAt: number;
  refusals: number;
}

/** The most a number of a refusal summary holds: ten digits, which keeps a summary within the 128
 *  bytes the listener accepts. A longer number saturates there: 9,999,999,999 ms is about 115
 *  days, and a refusal count saturates at the same number. */
const SUMMARY_NUMBER_MAX = 9_999_999_999;

/** `value` as a refusal summary writes it: whole, never below 0, and at most
 *  `SUMMARY_NUMBER_MAX`. A monotonic clock never steps back; the floor is defence against a host's
 *  own clock that does. */
function summaryNumber(value: number): number {
  return Math.min(Math.max(0, Math.floor(value)), SUMMARY_NUMBER_MAX);
}

export function createConsumerDelivery(options: ConsumerDeliveryOptions): ConsumerDelivery {
  const { host, ledger, sessionID } = options;
  const render = options.render ?? renderInbound;
  const now = options.now ?? Date.now;
  const monotonic = options.monotonic ?? (() => performance.now());
  const repeat = options.every ?? every;
  const later = options.after ?? after;
  // The session's own inbox, in the old form and under any project: every form of such a subject
  // holds the old form (`topicForms`), which no other session's does, so a frame on any of them
  // is its own, whenever the stream stored it. Named because the follow filter and the persisted
  // follow times must read it the same way.
  const ownSubject = legacyAgentSubject(sessionID);
  const ownsSubject = (subject: string): boolean => topicForms(subject).includes(ownSubject);

  let currentEpoch: ConsumerEpoch = { id: newEpoch(), startedAt: now() };
  // When each followed topic was first followed, on the host's clock.
  let follows = new Map<string, number>();
  // The resume point's stream, the frames of it received and not yet written, and the highest
  // sequence the session wrote or the floor a registration answer's `consumer_start` left
  // (`answered`), undefined only before either. One field holds both because `restore` puts a
  // persisted resume point straight back here, so a floor kept beside it would not survive a
  // restart and the two would mean the same thing from the first resume on. A `nak` leaves its
  // frame held: it comes again and is not written yet.
  let streamID: string | undefined;
  let held = new Set<number>();
  let written: number | undefined;
  // The stream keys of the latest frames made undeliverable, oldest first, which the snapshot
  // carries, so a copy of one is never the host's, in this process or in one that restores the
  // snapshot (`UNDELIVERABLE_KEYS_KEPT`).
  let undeliverable = new Set<string>();
  // The host's answers to the senders of frames made undeliverable that it has not given yet,
  // by the frame's key, oldest first (`OWED_ANSWERS_KEPT`); the snapshot carries them, so a
  // process that restores it asks them again. `asking` holds the keys with a try running or a
  // retry waiting, and `retries` the stops of the waiting retries, which `close` runs.
  let owed = new Map<string, UndeliverableFrame>();
  const asking = new Set<string>();
  const retries = new Set<() => void>();
  // The highest sequence of the stream the host placed: a frame below it that the client does
  // not hold would reach the host after a later message (`isLate`).
  let placedSeq: number | undefined;
  // The keys of the latest frames of the stream the host placed and answered `done`, oldest
  // first (`PLACED_KEYS_KEPT`).
  let placedKeys = new Set<string>();
  // The resume the last `registration()` sent: what the answer's stream is compared with
  // (`answered`).
  let registeredResume: ResumePoint | undefined;
  // A retention gap the registration answer told: the next frame's `Envoy-Gap` is the same one.
  let gapTold = false;
  let closed = false;
  // The snapshot the host last wrote (`persist`): an unchanged one is not offered again. A new
  // delivery holds nothing, which is what a host with no snapshot of its own stored.
  let persisted = JSON.stringify({ follows: {} } satisfies ConsumerDeliverySnapshot);
  // Frames received and unsettled, by stream and sequence: a redelivery joins its first copy, so
  // a frame the host refuses keeps its clock and its place whatever copies of it arrive.
  const entries = new Map<string, Entry>();
  // The frames waiting for the host, in stream order (`enqueue`).
  const queue: Entry[] = [];
  // The frame the host holds now, or refused and is to be given again: no later frame goes to
  // the host until it is placed or settled.
  let blocking: Entry | undefined;
  let pumping = false;
  // What waits for the running pump to end: the notice of an undeliverable frame and the host's
  // answer to its sender, which start only once the frame after it has gone to the host.
  const afterPump: (() => void)[] = [];
  // The refusal episode open now. Each refusal adds to it, and so does each `nak` of `close` and
  // a host's `nak` after it placed a frame; the host placing a frame (`markPlaced`) ends it
  // `taken`, a frame refused past the bound ends it `undeliverable`, and `close` ends it
  // `closed`. The answers the relay gives on its own account (a frame already written or not
  // followed, a frame below one the host placed, a frame that arrives after `close`) neither add
  // to it nor end it: they say nothing of whether the host can take a frame.
  let episode: RefusalEpisode | undefined;

  const safely = (what: string, call: () => void) => {
    try {
      call();
    } catch (error) {
      try {
        host.log(`consumer delivery: ${what} failed`, error);
      } catch {
        // A host whose log throws has nowhere left to report to.
      }
    }
  };
  const log = (message: string, error?: unknown) =>
    safely("log", () => host.log(`consumer delivery: ${message}`, error));
  const send = (reply: string, body: RelayReply | RefusedReply | RefusalSummary) =>
    safely(`reply ${body}`, () => options.publish(reply, body));
  const tellGap = (kind: ConsumerGapNotice["kind"]) =>
    safely("gap notice", () => host.gap({ kind, message: GAP_MESSAGES[kind] }));

  // `at` is the monotonic clock now, read once by a caller that refuses several frames at one
  // instant.
  const addRefusal = (entry: Entry, refusal: RefusalClass, at = monotonic()) => {
    episode ??= {
      startedAt: at,
      firstKey: entry.key,
      classes: new Set(),
      lastAt: at,
      refusals: 0,
    };
    episode.lastAt = at;
    episode.refusals += 1;
    episode.classes.add(refusal);
  };

  // The sequence a frame's stream key names, for a log line.
  const seqOf = (key: string): string => key.slice(key.lastIndexOf(":") + 1);

  const answerUndeliverable = (replies: readonly string[]) => {
    for (const reply of replies) {
      send(reply, "undeliverable");
      send(reply, "done");
    }
  };

  // The one place the client's delivery events go (`DeliveryEvent`): each writes its log line,
  // sends its reply bodies on `replies` (the reply subjects of its frame, which the relay still
  // awaits), and then reaches `options.record`. A frame refused past the bound ends its episode
  // inside its undeliverable end (`episode`): the line saying it is undeliverable comes first, and
  // the episode's summary reaches the listener before the frame's answer, since the listener
  // forgets a reply subject once its frame is answered `done` or `nak`.
  const record = (
    event: DeliveryEvent,
    replies: readonly string[],
    detail: { readonly error?: unknown; readonly episode?: EpisodeEnd } = {}
  ) => {
    const seq = seqOf(event.key);
    switch (event.kind) {
      case "episode_end": {
        const classes = event.classes.join("+");
        log(
          `the host could not take frames for ${event.refusedMs} ms (refusals ${event.refusals}, classes ${classes}, last refusal after ${event.lastRefusalMs} ms, first frame ${seq}, end ${event.end})`
        );
        const summary: RefusalSummary = `refusal:${event.end}:${event.refusedMs}:${event.lastRefusalMs}:${event.refusals}:${classes}`;
        for (const reply of replies) send(reply, summary);
        break;
      }
      case "undeliverable": {
        if (event.cause === "bound") {
          log(
            `frame ${seq} was refused for ${event.refusedMs} ms (${event.refusals} refusals); it is undeliverable, and the frames after it go on`,
            detail.error
          );
        } else if (event.cause === "late") {
          log(
            `frame ${seq} is below frame ${event.below}, which the host placed; it is undeliverable`
          );
        } else {
          log(`frame ${seq} came again after it was made undeliverable; it is answered so`);
        }
        if (detail.episode !== undefined) record(detail.episode, replies);
        answerUndeliverable(replies);
        break;
      }
      case "taken_copy": {
        if (event.answer === "done") {
          for (const reply of replies) send(reply, "done");
          break;
        }
        log(
          `frame ${seq} came again below frame ${event.below}, which the host placed; it is undeliverable`
        );
        answerUndeliverable(replies);
        break;
      }
    }
    const recorder = options.record;
    if (recorder !== undefined) safely("delivery event record", () => recorder(event));
  };

  // Ends the open episode at `at`, giving its event (`record`).
  const closeEpisode = (
    end: "taken" | "undeliverable" | "closed",
    at = monotonic()
  ): EpisodeEnd | undefined => {
    const ended = episode;
    if (ended === undefined) return undefined;
    episode = undefined;
    const refusedMs = summaryNumber(at - ended.startedAt);
    return {
      kind: "episode_end",
      key: ended.firstKey,
      end,
      refusedMs,
      lastRefusalMs: Math.min(summaryNumber(ended.lastAt - ended.startedAt), refusedMs),
      refusals: summaryNumber(ended.refusals),
      classes: REFUSAL_CLASSES.filter((refusal) => ended.classes.has(refusal)),
    };
  };

  // Ends the open episode at `at` and records it on `replies` (`record`).
  const endEpisode = (end: "taken" | "closed", replies: readonly string[], at = monotonic()) => {
    const ended = closeEpisode(end, at);
    if (ended !== undefined) record(ended, replies);
  };

  const switchStream = (id: string) => {
    if (streamID === id) return;
    streamID = id;
    held = new Set();
    written = undefined;
    // The frames these name are gone with the stream.
    undeliverable = new Set();
    placedSeq = undefined;
    placedKeys = new Set();
  };

  // Tells `stream_recreated` once when the stream the last registration asked to resume on is not
  // `id`, the stream the listener now relays: that stream was replaced and what it held is gone.
  // It runs on whichever of the registration's answer and the relay's first frame arrives first,
  // since the listener starts the relay before it writes the answer.
  const tellReplacedResume = (id: string) => {
    const asked = resumePoint() ?? registeredResume;
    if (asked === undefined || asked.stream_id === id) return;
    registeredResume = undefined;
    tellGap("stream_recreated");
  };

  const followedAt = (subject: string): number | undefined => {
    if (ownsSubject(subject)) return Number.NEGATIVE_INFINITY;
    const forms = topicForms(subject);
    let earliest: number | undefined;
    for (const [topic, at] of follows) {
      if (!reaches(topic, forms)) continue;
      if (earliest === undefined || at < earliest) earliest = at;
    }
    return earliest;
  };

  // A `refusal` names why a `nak` goes: each reply subject is told it (`RefusedReply`) just before
  // its `nak`. An `undeliverable` frame's bodies went with its event (`record`).
  const settle = (entry: Entry, body: "done" | "nak" | "undeliverable", refusal?: RefusalClass) => {
    if (entry.settled) return;
    entry.settled = true;
    entry.stopProgress();
    entry.stopRetry();
    entries.delete(entry.key);
    if (body !== "undeliverable") {
      for (const reply of entry.replies) {
        if (refusal !== undefined) send(reply, `refused:${refusal}`);
        send(reply, body);
      }
    }
    if (body !== "nak" && entry.frame.streamID === streamID) {
      held.delete(entry.frame.streamSeq);
      written = Math.max(written ?? 0, entry.frame.streamSeq);
    }
    if (body === "done" && entry.placed && entry.frame.streamID === streamID) {
      placedKeys.add(entry.key);
      const oldest = placedKeys.values().next();
      if (placedKeys.size > PLACED_KEYS_KEPT && oldest.done !== true)
        placedKeys.delete(oldest.value);
    }
    release(entry);
  };

  // The host placed `entry`: its hand-off ended with no refusal (its `deliver` returned, or it
  // released or answered the frame). That ends the open episode `taken`, on the reply subjects of
  // a frame the relay still awaits, so a `done` that comes later carries no summary. It counts
  // once a frame: a `done` after the placement must not end an episode that a later frame's
  // refusal opened meanwhile.
  const markPlaced = (entry: Entry) => {
    if (entry.settled || entry.placed) return;
    entry.placed = true;
    if (entry.frame.streamID === streamID) {
      placedSeq = Math.max(placedSeq ?? 0, entry.frame.streamSeq);
    }
    endEpisode("taken", entry.replies);
  };

  // The next frame goes at once: inside a hand-off the running pump takes it, else this call does.
  const release = (entry: Entry) => {
    if (blocking !== entry) return;
    blocking = undefined;
    pump();
  };

  // Puts `entry` in the queue in stream order: a frame that arrives below one that waits goes
  // before it.
  const enqueue = (entry: Entry) => {
    const at = queue.findIndex(
      (waiting) =>
        waiting.frame.streamID === entry.frame.streamID &&
        waiting.frame.streamSeq > entry.frame.streamSeq
    );
    if (at === -1) queue.push(entry);
    else queue.splice(at, 0, entry);
  };

  const alreadyWritten = (identity: DedupeIdentity | undefined): boolean =>
    identity !== undefined && ledger.delivered(identity);

  // Whether the host would get `frame` after a later frame of its stream that it placed. Only a
  // fault of the relay or of a hand-over sends such a frame, except the ones an edge listener
  // holds back on purpose, a GitHub event and a gap-marked frame, which go to the host whenever
  // they come: GitHub keeps no order of its own.
  const isLate = (frame: RelayFrame): boolean =>
    placedSeq !== undefined &&
    frame.streamID === streamID &&
    frame.streamSeq < placedSeq &&
    !frame.gap &&
    sourceOf(frame.data) !== "github";

  // Runs one step of telling of an undeliverable frame, off the queue: its throw or rejection is
  // logged, and so is a step still running at `UNDELIVERABLE_STEP_LIMIT_MS`.
  const offQueue = (what: string, run: () => unknown) => {
    let running: Promise<unknown>;
    try {
      running = Promise.resolve(run());
    } catch (error) {
      log(`${what} failed`, error);
      return;
    }
    const stop = later(UNDELIVERABLE_STEP_LIMIT_MS, () =>
      log(`${what} did not end within ${UNDELIVERABLE_STEP_LIMIT_MS} ms`)
    );
    running.then(stop, (error: unknown) => {
      stop();
      log(`${what} failed`, error);
    });
  };

  // Tells the session of a frame it will never be given (`DeliveryLedger.liveFailed`), off the
  // queue: the frames after it do not wait for it. `reason` is what the notice says the frame
  // failed with.
  const tellUndeliverable = (frame: RelayFrame, reason: unknown) => {
    const seq = frame.streamSeq;
    // The render is read in its own try: `renderInbound` answers bytes it cannot read with no
    // envelope, so only a defect inside the renderer throws here; no host sets `render`, which a
    // test replaces to drive this branch.
    let envelope: InboundEnvelope | undefined;
    try {
      envelope = render(frame.data, sessionID, frame.subject).envelope;
      if (envelope === undefined) {
        log(`undeliverable frame ${seq} carries no envelope; the session is not told of it`);
      }
    } catch (error) {
      log(`undeliverable frame ${seq} could not be read to tell the session of it`, error);
    }
    if (envelope === undefined) return;
    const named = envelope;
    const notice = `the notice of undeliverable frame ${seq}`;
    offQueue(notice, () =>
      ledger.liveFailed(sessionID, named, reason).then((told) => {
        if (!told) log(`${notice} reached nobody`);
      })
    );
  };

  // Keeps `key` among the frames made undeliverable, dropping the oldest past
  // `UNDELIVERABLE_KEYS_KEPT`.
  const rememberUndeliverable = (key: string) => {
    undeliverable.add(key);
    const oldest = undeliverable.values().next();
    if (undeliverable.size > UNDELIVERABLE_KEYS_KEPT && oldest.done !== true) {
      undeliverable.delete(oldest.value);
    }
  };

  // Whether the host has a sender to answer for `frame`: a Dispatch delivery, whose attempt takes
  // an error reply. A frame the client cannot read has none it could name.
  const answerable = (frame: UndeliverableFrame): boolean => {
    try {
      return render(frame.data, sessionID, frame.subject).delivery !== undefined;
    } catch {
      return false;
    }
  };

  // Owes the host's answer to `frame`'s sender, where the host gives one and the frame has a sender
  // to answer, dropping the oldest owed answer past `OWED_ANSWERS_KEPT`, which is logged: that
  // sender is then never told. A frame with no sender to answer is owed nothing, so its bytes do
  // not go into the snapshot the host stores.
  const owe = (frame: UndeliverableFrame) => {
    if (host.undeliverable === undefined || !answerable(frame)) return;
    owed.set(frame.key, frame);
    const oldest = owed.keys().next();
    if (owed.size > OWED_ANSWERS_KEPT && oldest.done !== true) {
      owed.delete(oldest.value);
      log(
        `dropped the owed host answer of undeliverable frame ${seqOf(oldest.value)}; the latest ${OWED_ANSWERS_KEPT} are kept`
      );
    }
  };

  // Asks the host to answer the sender of the owed frame `key`, off the queue, one try at a time:
  // a try still running at `UNDELIVERABLE_STEP_LIMIT_MS` is logged, and never doubled, since its
  // answer may still go. A try that does not answer `done` is made again on the relay's retry
  // steps while the relay is open; `done` ends what is owed, which the host then stores.
  const askOwed = (key: string, tries = 0) => {
    const frame = owed.get(key);
    const answer = host.undeliverable;
    if (frame === undefined || answer === undefined || closed || asking.has(key)) return;
    asking.add(key);
    const what = `the host's answer to undeliverable frame ${seqOf(key)}`;
    const stop = later(UNDELIVERABLE_STEP_LIMIT_MS, () =>
      log(`${what} did not end within ${UNDELIVERABLE_STEP_LIMIT_MS} ms`)
    );
    const ended = (result: UndeliverableAnswer, failure?: { readonly error: unknown }) => {
      stop();
      asking.delete(key);
      if (result === "done") {
        if (owed.delete(key)) persist();
        return;
      }
      if (closed || !owed.has(key)) return;
      const wait = relayRetryDelay(tries);
      if (failure === undefined) {
        log(`${what} did not reach its sender; it is asked again in ${wait} ms`);
      } else {
        log(`${what} failed; it is asked again in ${wait} ms`, failure.error);
      }
      asking.add(key);
      const retry = later(wait, () => {
        retries.delete(retry);
        asking.delete(key);
        askOwed(key, tries + 1);
      });
      retries.add(retry);
    };
    let trying: Promise<UndeliverableAnswer>;
    try {
      trying = Promise.resolve(answer.call(host, frame));
    } catch (error) {
      trying = Promise.reject(error);
    }
    trying.then(
      (result) => ended(result === "done" ? "done" : "again"),
      (error: unknown) => ended("again", { error })
    );
  };

  // `entry` will never be the host's: its key, and the host's answer to its sender, go into the
  // snapshot the host stores before any answer; it is answered `undeliverable` then `done` on each
  // of its reply subjects (`record`); the next frame goes to the host; and only then the session
  // is told and the host asked to answer the sender.
  const undeliver = (entry: Entry, reason: unknown, event: HeldUndeliverable) => {
    rememberUndeliverable(entry.key);
    owe({ key: entry.key, subject: entry.frame.subject, data: entry.frame.data });
    persist();
    const episodeEnd = event.cause === "bound" ? closeEpisode("undeliverable") : undefined;
    record(event, entry.replies, {
      error: event.cause === "bound" ? entry.refusedWith : undefined,
      ...(episodeEnd === undefined ? {} : { episode: episodeEnd }),
    });
    settle(entry, "undeliverable");
    // Inside the pump, `settle` only frees the queue, and the running pump hands the next frame
    // after this returns: the session is told and the host asked once it has.
    const tell = () => {
      tellUndeliverable(entry.frame, reason);
      askOwed(entry.key);
    };
    if (pumping) afterPump.push(tell);
    else tell();
  };

  // A frame below one the host placed: given now, it would reach the session after a later
  // message, which no agent can detect.
  const undeliverLate = (entry: Entry) =>
    undeliver(
      entry,
      new Error("it arrived after a later message of this session was given to the session"),
      { kind: "undeliverable", key: entry.key, cause: "late", below: placedSeq ?? 0 }
    );

  // The host refused `entry` before placing it: its `deliver` threw, or it answered `nak`. The
  // frame, and every frame after it, waits for the next hand-off of it on the listener's retry
  // ladder, each wait cut to the time left to the bound, counted from the frame's first refusal,
  // so its last hand-off is at the bound. No `nak` goes, so the server sends nothing again after
  // the frames behind it. A refusal at or past the bound makes the frame undeliverable instead.
  const refuse = (entry: Entry, refusal: RefusalClass, error?: unknown) => {
    const at = monotonic();
    addRefusal(entry, refusal, at);
    for (const reply of entry.replies) send(reply, `refused:${refusal}`);
    if (error !== undefined) entry.refusedWith = error;
    entry.firstRefusedAt ??= at;
    const refusedMs = summaryNumber(at - entry.firstRefusedAt);
    entry.refusals += 1;
    if (refusedMs >= RELAY_REFUSAL_BOUND_MS) {
      undeliver(
        entry,
        entry.refusedWith ?? new Error(`the session refused it for ${refusedMs} ms`),
        {
          kind: "undeliverable",
          key: entry.key,
          cause: "bound",
          refusedMs,
          refusals: entry.refusals,
        }
      );
      return;
    }
    const wait = Math.min(relayRetryDelay(entry.refusals - 1), RELAY_REFUSAL_BOUND_MS - refusedMs);
    log(
      `frame ${entry.frame.streamSeq} was refused (${refusal}); it goes to the host again in ${wait} ms`,
      error
    );
    entry.waiting = true;
    entry.stopRetry = later(wait, () => {
      entry.stopRetry = () => undefined;
      if (entry.settled || closed) return;
      entry.waiting = false;
      if (blocking === entry) blocking = undefined;
      enqueue(entry);
      pump();
    });
  };

  // The host's `deliver` for hand-off `handOff` of `entry` returned, or threw `failure`. A return
  // places the frame; a throw before the placement refuses it, and one after it sends the frame
  // back to the stream, since the frames after it went to the host already. A hand-off already
  // refused, or one that a later hand-off replaced, answers nothing.
  const returned = (entry: Entry, handOff: number, failure?: { readonly error: unknown }) => {
    if (entry.settled || entry.handOffs !== handOff || entry.waiting) return;
    if (failure === undefined) {
      markPlaced(entry);
      release(entry);
      return;
    }
    if (!entry.placed) {
      refuse(entry, "busy", failure.error);
      return;
    }
    log(
      `frame ${entry.frame.streamSeq} failed after the host placed it; it goes back to the stream`,
      failure.error
    );
    addRefusal(entry, "busy");
    settle(entry, "nak", "busy");
  };

  const handOff = (entry: Entry) => {
    entry.handOffs += 1;
    const handOffs = entry.handOffs;
    const current = () => entry.handOffs === handOffs && !entry.waiting;
    const handle: ConsumerFrame = {
      ...entry.frame,
      receivedAtMonotonicMs: entry.receivedAtMonotonicMs,
      late: entry.late,
      done: () => {
        markPlaced(entry);
        settle(entry, "done");
      },
      nak: (refusal = "other") => {
        if (entry.settled) return;
        if (!entry.placed) {
          if (current()) refuse(entry, refusal);
          return;
        }
        addRefusal(entry, refusal);
        settle(entry, "nak", refusal);
      },
      release: () => {
        if (!current()) return;
        markPlaced(entry);
        release(entry);
      },
    };
    blocking = entry;
    let result: void | Promise<void>;
    try {
      result = host.deliver(handle);
    } catch (error) {
      returned(entry, handOffs, { error });
      return;
    }
    if (!(result instanceof Promise)) {
      returned(entry, handOffs);
      return;
    }
    result.then(
      () => returned(entry, handOffs),
      (error: unknown) => returned(entry, handOffs, { error })
    );
  };

  function pump() {
    if (pumping) return;
    pumping = true;
    try {
      while (blocking === undefined && !closed) {
        const entry = queue.shift();
        if (entry === undefined) return;
        if (entry.settled) continue;
        // Written while it waited (another copy of the event on another subject).
        if (alreadyWritten(entry.identity)) {
          settle(entry, "done");
          continue;
        }
        // A later frame was placed while this one waited, having arrived while the host held it.
        if (isLate(entry.frame)) {
          undeliverLate(entry);
          continue;
        }
        handOff(entry);
      }
    } finally {
      pumping = false;
      for (const run of afterPump.splice(0)) run();
    }
  }

  const receive = (message: RelayMessage) => {
    // The listener's connection probe asks only whether this subscription is here, and the
    // answer says so. It reaches no host, ledger, dedupe cache or resume point, and is logged by
    // nobody: a session that is sent to often would otherwise log every send to it.
    if (message.headers?.get(RelayHeader.probe) === "1") {
      if (message.reply !== undefined && message.reply !== "") send(message.reply, "done");
      return;
    }
    const receivedAtMonotonicMs = performance.now();
    const decoded = decodeRelayFrame(message);
    if ("error" in decoded) {
      // Redelivery cannot fix a frame that does not decode, so it is acked away.
      log(`dropping an undecodable relay frame: ${decoded.error}`);
      if (message.reply !== undefined && message.reply !== "") send(message.reply, "done");
      return;
    }
    const { frame } = decoded;
    if (closed) {
      send(frame.reply, "nak");
      return;
    }
    send(frame.reply, "received");

    if (frame.gap && !gapTold) tellGap("retention_gap");
    gapTold = false;
    if (frame.streamID !== streamID) {
      // `written` is the floor a registration answer left as well as what the session wrote
      // (`answered`), so this fires for a session that received nothing too: the stream behind
      // that floor was replaced, so what it asked to resume from is gone.
      if (streamID !== undefined && (written !== undefined || held.size > 0)) {
        tellGap("stream_recreated");
      } else if (streamID === undefined) {
        tellReplacedResume(frame.streamID);
      }
      switchStream(frame.streamID);
    }

    const key = `${frame.streamID}:${frame.streamSeq}`;
    const first = entries.get(key);
    if (first !== undefined) {
      // A redelivery of a frame still held (the relay restarted at its ack floor, or a new pod
      // took the session over): its answers go to every inbox it came with.
      first.replies.push(frame.reply);
      return;
    }

    // A copy of a frame made undeliverable, here or in the process whose snapshot this one
    // restored: answered so again, and told to nobody again.
    if (undeliverable.has(key)) {
      record({ kind: "undeliverable", key, cause: "given_up_copy" }, [frame.reply]);
      written = Math.max(written ?? 0, frame.streamSeq);
      return;
    }

    // Not followed (the agent subject always is), stored before its topic was followed, or
    // already written: answered done, and the resume point passes it.
    const since = followedAt(frame.subject);
    const unfollowed = since === undefined || frame.storedAtMs < since - FOLLOW_CLOCK_ALLOWANCE_MS;
    const identity = unfollowed ? undefined : parseIdentity(frame.data);
    if (unfollowed || alreadyWritten(identity)) {
      // A late copy of a frame the session took is one of its delivery events (`record`).
      if (!unfollowed && isLate(frame)) {
        record({ kind: "taken_copy", key, answer: "done" }, [frame.reply]);
      } else {
        send(frame.reply, "done");
      }
      written = Math.max(written ?? 0, frame.streamSeq);
      return;
    }

    // A copy of a frame the host placed and answered, back below a later placed frame (its `done`
    // did not reach the server): never the host's again, and the session, which has it, is told
    // nothing.
    if (placedKeys.has(key) && isLate(frame)) {
      record({ kind: "taken_copy", key, answer: "undeliverable", below: placedSeq ?? 0 }, [
        frame.reply,
      ]);
      return;
    }

    const entry: Entry = {
      frame,
      receivedAtMonotonicMs,
      identity,
      late: frame.delivered > 1 || frame.storedAtMs < currentEpoch.startedAt,
      replies: [frame.reply],
      key,
      stopProgress: () => undefined,
      settled: false,
      placed: false,
      handOffs: 0,
      waiting: false,
      firstRefusedAt: undefined,
      refusals: 0,
      refusedWith: undefined,
      stopRetry: () => undefined,
    };
    if (isLate(frame)) {
      undeliverLate(entry);
      return;
    }
    held.add(frame.streamSeq);
    entry.stopProgress = repeat(RELAY_PROGRESS_INTERVAL_MS, () => {
      if (entry.settled) return;
      for (const reply of entry.replies) send(reply, "progress");
    });
    entries.set(key, entry);
    enqueue(entry);
    pump();
  };

  // The point the next registration asks to resume at: below the lowest frame still held, else
  // the highest sequence written. `written` is also the floor a registration answer leaves here
  // (`answered`): the start of the session's own consumer, less one. A consumer never delivers
  // below the sequence it starts at, so "this session holds nothing below its consumer's start"
  // is true by construction, and resuming at `start - 1` asks for exactly what that consumer
  // would have delivered. Without it a session that received nothing would come back with no
  // point at all, and its next consumer would start at the stream's end.
  const resumePoint = (): ResumePoint | undefined => {
    if (streamID === undefined) return undefined;
    if (held.size > 0) return { stream_id: streamID, seq: Math.min(...held) - 1 };
    return written === undefined ? undefined : { stream_id: streamID, seq: written };
  };

  const snapshot = (): ConsumerDeliverySnapshot => {
    const resume = resumePoint();
    return {
      ...(resume === undefined ? {} : { resume }),
      follows: Object.fromEntries(follows),
      ...(undeliverable.size === 0 ? {} : { undeliverable: [...undeliverable] }),
      ...(owed.size === 0 ? {} : { owed: [...owed.values()] }),
    };
  };

  const persist = (): void => {
    const current = snapshot();
    const serialized = JSON.stringify(current);
    if (serialized === persisted) return;
    if (!options.persist(current)) return;
    persisted = serialized;
  };

  return {
    subject: deliverSubject(sessionID),
    receive,
    epoch: () => currentEpoch,
    beginEpoch() {
      currentEpoch = { id: newEpoch(), startedAt: now() };
      return currentEpoch;
    },
    registration() {
      const resume = resumePoint();
      registeredResume = resume;
      return {
        consumer: true,
        epoch: currentEpoch.id,
        ...(resume === undefined ? {} : { resume }),
      };
    },
    answered(answer) {
      if (answer.stream_id !== "" && answer.stream_id !== streamID) {
        // The stream the registration asked to resume on is not the one the listener answered:
        // that stream was replaced, so the resume point names no position in it — the consumer
        // starts at the first message the new stream holds for this session, and at its end only
        // when it holds none — and what the old one held is gone. Told once: the switch below
        // makes the answer's stream the current one, so a later answer naming it tells nothing,
        // and a relay frame that came first already told it (`tellReplacedResume` in `receive`).
        tellReplacedResume(answer.stream_id);
        switchStream(answer.stream_id);
      }
      // The floor of the resume point: the start the listener created this session's consumer
      // at, less one (`resumePoint`). It only ever rises — a point the session already holds
      // is at or above the start of the consumer that delivered it — and `held` keeps its own
      // frames. An answer of an earlier listener carries no start and moves nothing, and one
      // naming a stream this is not (`answer.stream_id` empty) says nothing about this one's
      // sequences; the switch above has already made a replaced stream the current one, so a
      // replacement's floor is its new consumer's own.
      const floor = (answer.consumer_start ?? 0) - 1;
      if (answer.stream_id === streamID && floor > (written ?? -1)) written = floor;
      if (answer.gap) {
        tellGap("retention_gap");
        gapTold = true;
      }
      persist();
    },
    followedBefore(topic, storedAtMs) {
      const at = follows.get(topic);
      return at !== undefined && storedAtMs >= at - FOLLOW_CLOCK_ALLOWANCE_MS;
    },
    setFollowed(topics) {
      const at = now();
      const next = new Map<string, number>();
      for (const topic of topics) {
        // The session's own agent subject is always followed (`followedAt`), so it is never one of
        // the follow times a host persists.
        if (ownsSubject(topic)) continue;
        next.set(topic, follows.get(topic) ?? at);
      }
      follows = next;
      persist();
    },
    unfollow(topics) {
      for (const topic of topics) follows.delete(topic);
      persist();
    },
    persist,
    resumePoint,
    snapshot,
    restore(restored) {
      const merged = new Map(Object.entries(restored.follows));
      for (const [topic, at] of follows) if (!merged.has(topic)) merged.set(topic, at);
      follows = merged;
      streamID = restored.resume?.stream_id;
      held = new Set();
      written = restored.resume?.seq;
      undeliverable = new Set((restored.undeliverable ?? []).slice(-UNDELIVERABLE_KEYS_KEPT));
      owed = new Map(
        (restored.owed ?? []).slice(-OWED_ANSWERS_KEPT).map((frame) => [frame.key, frame])
      );
      placedSeq = undefined;
      placedKeys = new Set();
      // What a host restored is already stored: only a change after it is written.
      persisted = JSON.stringify(snapshot());
      // The answers a process before this one owed its senders are asked again now.
      for (const key of owed.keys()) askOwed(key);
    },
    close(refusal = "switch") {
      closed = true;
      queue.length = 0;
      const unsettled = [...entries.values()];
      const at = monotonic();
      for (const entry of unsettled) addRefusal(entry, refusal, at);
      endEpisode("closed", unsettled[0]?.replies ?? [], at);
      for (const entry of unsettled) {
        // A frame that waited behind another was never the host's: the host is told of it here,
        // so it can answer a sender that would otherwise get nothing (a side question).
        if (entry.handOffs === 0 && host.returned !== undefined) {
          const returning = host.returned;
          safely(`handing back frame ${entry.frame.streamSeq}, which the host never got,`, () =>
            returning.call(host, { ...entry.frame, late: entry.late }, refusal)
          );
        }
        settle(entry, "nak", refusal);
      }
      blocking = undefined;
      // An owed answer is asked no more here: the snapshot keeps it for the next process.
      for (const stop of retries) stop();
      retries.clear();
    },
  };
}

/** The `notice:` value of a gap notice whose kind has a name of its own. */
const GAP_NOTICE_NAMES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap: "messages may be missing",
  stream_recreated: "stream recreated",
};

/** What a gap notice says, field by field. */
function gapNoticeFields(notice: ConsumerGapNotice): Readonly<Record<string, string>> {
  return { notice: GAP_NOTICE_NAMES[notice.kind], detail: notice.message };
}

/**
 * A gap notice as every host shows it: a card, rendered as every notice is (`envoyNoticeText`).
 * It is a card and not a warning because it is about the messages the session was shown, which
 * the session itself must know of, not about how this process is set up.
 */
export function gapNoticeText(notice: ConsumerGapNotice): string {
  return envoyNoticeText(gapNoticeFields(notice));
}
