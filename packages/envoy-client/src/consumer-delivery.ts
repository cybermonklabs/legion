import {
  githubNamedOnlyKind,
  legacyAgentSubject,
  topicForms,
  topicNamesGithubKind,
} from "@legion/contracts";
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
 * Beside them a frame's reply subject carries two bodies that answer nothing, a refusal's class
 * (`RefusedReply`) and a refusal episode's summary (`RefusalSummary`): an owning relay that
 * predates them ignores them, as it ignores any other body, and an edge's relay socket that
 * predates them answers `publish_not_granted`, which the socket client logs once and which leaves
 * the socket open.
 */
export type RelayReply = "received" | "progress" | "done" | "nak";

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
 * Why the session refuses a frame, sent on each of the frame's reply subjects just before the
 * `nak` it explains, so the listener knows the class of each refusal of a stored message even
 * where no summary reaches it: a host's own `nak`, each `nak` of `close`, and a host throw that
 * comes again. The client's give-up and a frame that arrives after `close` send none.
 */
export type RefusedReply = `refused:${RefusalClass}`;

/**
 * One refusal episode, told to the listener on a reply subject so that it reaches the listener's
 * log: `refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>`. `end` is `taken` (the
 * host placed a frame: its `deliver` returned without a throw, or it answered a frame `done`) or
 * `closed` (the relay closed); `refused_ms` runs from the episode's first refusal to its end and
 * `last_refusal_ms` to its last refusal, both whole milliseconds on the host's monotonic clock;
 * `classes` are the episode's distinct classes joined by `+`, in the order `RefusalClass` lists
 * them. No reply word begins `refusal:`.
 */
export type RefusalSummary =
  `refusal:${"taken" | "closed"}:${number}:${number}:${number}:${string}`;

/** How often a held frame's `progress` goes out; the listener's ack wait is 60 s. */
export const RELAY_PROGRESS_INTERVAL_MS = 20_000;

/**
 * How much earlier than a topic's follow time a frame stored on it may be and still be shown. The
 * follow time is the plugin's clock and the stored time the NATS server's: a frame stored just
 * after the follow must not be dropped for a clock a little ahead, which would lose it, while one
 * stored this little before the follow is shown, which costs nothing.
 */
export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

/**
 * How many times the host may fail one frame (its `deliver` threw) before the session is told of
 * the frame it was never shown (`DeliveryLedger.liveFailed`) instead of the frame coming again: a
 * frame the host can never show must not come back every second forever. The frame is then
 * answered `done` only when that telling reached somebody, and `nak` when it did not, so a
 * give-up nobody heard of leaves the message on the stream (`failed`).
 *
 * The count is of this host's own failures of that frame, kept here per frame across its
 * deliveries (`troubled`), and deliberately not the frame's `delivered`, which rises for reasons
 * that are no failure at all: a claim the session released, a frame that arrived while the host
 * was switching or shutting down, and each nak this give-up itself answers. `delivered` is also
 * counted per consumer: an ack-floor restart of the relay creates the consumer again, which counts
 * from 1. Counting those would give a returning session one attempt rather than three, and would
 * make each give-up raise the number that decides the next one.
 */
const RELAY_ATTEMPTS_BEFORE_FAILED = 3;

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
 * Until then `progress` goes out every 20 s. `release` says the frame no longer blocks the next
 * one (a side question whose model call runs off the queue); `done` and `nak` release it too, and
 * so does `deliver` returning. Each is idempotent; nothing is answered after `done` or `nak`.
 */
export interface ConsumerFrame extends RelayFrame {
  /** The first arrival of this held frame on the host's monotonic clock, before the queue. */
  readonly receivedAtMonotonicMs: number;
  /**
   * Handed over before (`delivered` > 1, or a copy of a frame this client holds unwritten, which
   * an ack-floor restart counts 1 again) or stored before the current epoch began: a late side
   * question never starts a side turn, it is shown as a card.
   */
  readonly late: boolean;
  done(): void;
  /** `refusal` is why the session cannot take the frame (`other` unless named): it goes just
   *  before the `nak` (`RefusedReply`), and into the frame's refusal episode. */
  nak(refusal?: RefusalClass): void;
  release(): void;
}

export interface ConsumerDeliveryHost {
  /**
   * Hands a frame to the session. Frames come in stream order, one at a time: the next waits until
   * this returns or the frame is released or settled. A throw on an unsettled frame answers `nak`,
   * or, from its third delivery on, shows the frame's failure notice (`ledger.liveFailed`) and
   * answers `done` when that notice reached somebody and `nak` when it did not. A return without
   * a throw (its promise resolving, for an async host) while the frame is unsettled says the host
   * placed the frame, which ends a refusal episode; `release` says nothing of the kind.
   */
  deliver(frame: ConsumerFrame): void | Promise<void>;
  /** Tells the session once that messages may be missing. */
  gap(notice: ConsumerGapNotice): void;
  log(message: string, error?: unknown): void;
}

export interface ConsumerDeliveryOptions {
  readonly sessionID: string;
  readonly host: ConsumerDeliveryHost;
  /**
   * Publishes a body on a frame's reply subject (core NATS, no reply expected): a reply word, the
   * class of a refusal just before its `nak`, or the summary of a refusal episode that ends on
   * that frame.
   */
  readonly publish: (reply: string, body: RelayReply | RefusedReply | RefusalSummary) => void;
  /**
   * The persisted ledger of frames written (`DeliveryLedger.delivered`), which also shows the
   * failure notice of a frame given up on (`DeliveryLedger.liveFailed`). A frame the ledger
   * answers with a promise waits for it at the head of the queue, as a frame handed to the host
   * does, and nothing else is done with it first; a rejection answers it `nak`.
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
  /**
   * How a give-up reads the frame it is about to report (`renderInbound` by default). No host
   * sets it: `renderInbound` answers unreadable bytes with no envelope rather than a throw, so a
   * test gives a render that throws to drive what a defect inside the renderer is answered.
   */
  readonly render?: typeof renderInbound;
}

/**
 * What a host persists and restores: the resume point, and when each followed topic was first
 * followed, so frames stored before a follow are dropped across a restart too.
 */
export const ConsumerDeliverySnapshotSchema = z.object({
  resume: z
    .object({ stream_id: z.string().min(1), seq: z.number().int().nonnegative() })
    .optional(),
  follows: z.record(z.string(), z.number()).default({}),
});

export type ConsumerDeliverySnapshot = z.infer<typeof ConsumerDeliverySnapshotSchema>;

/** One session's relay delivery: decode, reply, filter, order, and track the resume point. */
export interface ConsumerDelivery {
  /** The relay subject; the host subscribes to it before it registers. */
  readonly subject: string;
  /**
   * Takes one message from the relay subscription. A relay frame that tells the session of a gap
   * or a replaced stream persists the snapshot once the frame's own place is applied, as
   * `answered` does, so a restart resumes on the stream the session moved to and tells nothing
   * again; any other frame persists nothing here.
   */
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
   * the resume the registration sent, tells the session once: a gap answered to a resume point of
   * another stream is that replacement, told as `stream_recreated` alone, and a gap answered to a
   * resume point above the consumer's start lowers the point to that start, less one, so the next
   * registration is not answered the same gap. Persists the snapshot when it changed.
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
   *  written. `answered`, `setFollowed`, `unfollow` and a frame that tells a gap notice
   *  (`receive`) offer it themselves. */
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
   * The session is replaced: every unsettled frame is answered `nak`, and so is any later one.
   * `refusal` is why (`switch` unless named): the class of each frame it naks, sent just before
   * each of those `nak`s; a frame that arrives later is answered `nak` alone.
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
 *
 * A frame on a subject under a kind of GitHub's lane a session gets only by naming it, ci or
 * stream (`namedOnly`, which the caller reads once per frame with `githubNamedOnlyKind`), is
 * reached only by a topic of GitHub's lane that holds that kind itself in the kind's place
 * (`topicNamesGithubKind`): a `*` there or before the owner's place, or a `>` at or before the
 * kind's place, does not. The listener's subject index hands such a frame to no other session, and
 * `packages/contracts/fixtures/github-named-only-follow.json` is one table both run, so the two
 * cannot drift into a frame the listener delivered and this drops in silence.
 */
function reaches(topic: string, forms: readonly string[], namedOnly: string | undefined): boolean {
  if (namedOnly !== undefined && !topicNamesGithubKind(topic, namedOnly)) return false;
  const patterns = topicForms(topic).flatMap((form) => expandSubscriptionTopics([form]));
  return forms.some((form) => patterns.some((pattern) => subjectsOverlap(pattern, form)));
}

function every(ms: number, callback: () => void): () => void {
  const timer = setInterval(callback, ms);
  return () => clearInterval(timer);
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
  /** The host placed the frame (`placed`): its later `done` ends no refusal episode. */
  placed: boolean;
}

/**
 * A run of the host's refusals: from its first refusal while none is open, to the next frame the
 * host places, or to the relay's close. Its times are on the host's monotonic clock (`monotonic`).
 */
interface RefusalEpisode {
  readonly startedAt: number;
  /** The stream sequence of the frame its first refusal was of. */
  readonly firstSeq: number;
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
  // frame held: it comes again and is not written yet. Each held sequence keeps its frame's stored
  // time, which tells a copy of that message from a new one the stream stored at the same sequence
  // after its sequences went back under the same identity.
  let streamID: string | undefined;
  let held = new Map<number, string>();
  let written: number | undefined;
  // The resume the last `registration()` sent: what the answer's stream is compared with
  // (`answered`).
  let registeredResume: ResumePoint | undefined;
  // A retention gap the registration answer told: the next frame's `Envoy-Gap` is the same one.
  let gapTold = false;
  // Whether `stream_recreated` was told since the last `registration()`: the listener answers a
  // resume point of another stream `gap: true`, which is that replacement, already told.
  let replacedTold = false;
  // The floor a gap answer lowered the resume point to, on the current stream (`answered`): a
  // later answer that reports a gap to a registration resuming at exactly that floor reports the
  // loss already told, until an answer reports no gap.
  let gapFloor: number | undefined;
  let closed = false;
  // The snapshot the host last wrote (`persist`): an unchanged one is not offered again. A new
  // delivery holds nothing, which is what a host with no snapshot of its own stored.
  let persisted = JSON.stringify({ follows: {} } satisfies ConsumerDeliverySnapshot);
  // Frames received and unsettled, by stream and sequence: a redelivery joins its first copy.
  const entries = new Map<string, Entry>();
  // What this host has made of one frame, kept by the frame's key across its deliveries, since
  // an entry lives only as long as one delivery: how many times this host failed it
  // (`RELAY_ATTEMPTS_BEFORE_FAILED`), and whether its give-up has already been reported, after
  // which every further delivery of it goes back in silence rather than rendering it again,
  // attempting a second notice and raising a second warning to the person. A frame settled
  // `done` and a stream replaced drop what is kept for it.
  const troubled = new Map<string, { failures: number; givenUp: boolean }>();
  const queue: Entry[] = [];
  let blocking: Entry | undefined;
  let pumping = false;
  // The refusal episode open now. A throw from `deliver`, the host's own `nak` and each `nak` of
  // `close` add to it; the host placing a frame (`placed`) ends it `taken`, and `close` ends it
  // `closed`. The answers the relay gives on its own account (a give-up's `done`, a frame already
  // written or not followed, a frame that arrives after `close`) neither add to it nor end it:
  // they say nothing of whether the host can take a frame.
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
  const tellGap = (kind: ConsumerGapNotice["kind"]) => {
    if (kind === "stream_recreated") replacedTold = true;
    safely("gap notice", () => host.gap({ kind, message: GAP_MESSAGES[kind] }));
  };

  // `at` is the monotonic clock now, read once by a caller that refuses several frames at one
  // instant.
  const addRefusal = (entry: Entry, refusal: RefusalClass, at = monotonic()) => {
    episode ??= {
      startedAt: at,
      firstSeq: entry.frame.streamSeq,
      classes: new Set(),
      lastAt: at,
      refusals: 0,
    };
    episode.lastAt = at;
    episode.refusals += 1;
    episode.classes.add(refusal);
  };

  // Ends the open episode at `at`: one line in the host's log, and its summary on each of
  // `replies`, the reply subjects of a frame the relay still awaits. The summary must reach the
  // listener before that frame's answer, since the listener forgets a frame's reply subject once
  // the frame is answered `done` or `nak`.
  const endEpisode = (end: "taken" | "closed", replies: readonly string[], at = monotonic()) => {
    const ended = episode;
    if (ended === undefined) return;
    episode = undefined;
    const refusedMs = summaryNumber(at - ended.startedAt);
    const lastMs = Math.min(summaryNumber(ended.lastAt - ended.startedAt), refusedMs);
    const refusals = summaryNumber(ended.refusals);
    const classes = REFUSAL_CLASSES.filter((refusal) => ended.classes.has(refusal)).join("+");
    log(
      `the host could not take frames for ${refusedMs} ms (refusals ${refusals}, classes ${classes}, last refusal after ${lastMs} ms, first frame ${ended.firstSeq}, end ${end})`
    );
    const summary: RefusalSummary = `refusal:${end}:${refusedMs}:${lastMs}:${refusals}:${classes}`;
    for (const reply of replies) send(reply, summary);
  };

  const switchStream = (id: string) => {
    if (streamID === id) return;
    streamID = id;
    held = new Map();
    written = undefined;
    gapFloor = undefined;
    // The frames those keys named are gone with the stream.
    troubled.clear();
  };

  // Tells `stream_recreated` once when the stream the last registration asked to resume on is not
  // `id`, the stream the listener now relays: that stream was replaced and what it held is gone.
  // It runs on whichever of the registration's answer and the relay's first frame arrives first,
  // since the listener starts the relay before it writes the answer. Says whether it told.
  const tellReplacedResume = (id: string): boolean => {
    const asked = resumePoint() ?? registeredResume;
    if (asked === undefined || asked.stream_id === id) return false;
    registeredResume = undefined;
    tellGap("stream_recreated");
    return true;
  };

  const followedAt = (subject: string): number | undefined => {
    if (ownsSubject(subject)) return Number.NEGATIVE_INFINITY;
    const forms = topicForms(subject);
    const namedOnly = forms.map(githubNamedOnlyKind).find((kind) => kind !== undefined);
    let earliest: number | undefined;
    for (const [topic, at] of follows) {
      if (!reaches(topic, forms, namedOnly)) continue;
      if (earliest === undefined || at < earliest) earliest = at;
    }
    return earliest;
  };

  // A `refusal` names why a `nak` goes: each reply subject is told it (`RefusedReply`) just before
  // its `nak`. The client's own `nak`s (a give-up that reached nobody, its laps) name none.
  const settle = (entry: Entry, body: "done" | "nak", refusal?: RefusalClass) => {
    if (entry.settled) return;
    entry.settled = true;
    entry.stopProgress();
    entries.delete(entry.key);
    for (const reply of entry.replies) {
      if (refusal !== undefined) send(reply, `refused:${refusal}`);
      send(reply, body);
    }
    if (body === "done") troubled.delete(entry.key);
    if (body === "done" && entry.frame.streamID === streamID) {
      held.delete(entry.frame.streamSeq);
      written = Math.max(written ?? 0, entry.frame.streamSeq);
    }
    release(entry);
  };

  // The host placed `entry`: it answered it `done`, or its `deliver` returned without a throw.
  // That ends the open episode `taken`, on the reply subjects of a frame the relay still awaits,
  // so a `done` that comes later carries no summary. It counts once a frame: a `done` after the
  // placement must not end an episode that a later frame's refusal opened meanwhile.
  const placed = (entry: Entry) => {
    if (entry.settled || entry.placed) return;
    entry.placed = true;
    endEpisode("taken", entry.replies);
  };

  // The next frame goes at once: inside a hand-off the running pump takes it, else this call does.
  const release = (entry: Entry) => {
    if (blocking !== entry) return;
    blocking = undefined;
    pump();
  };

  const alreadyWritten = (identity: DedupeIdentity | undefined): boolean | Promise<boolean> =>
    identity === undefined ? false : ledger.delivered(identity);

  // The host failed this frame. Below the attempt limit it comes again; at it, the session is
  // told what it was never shown, and the frame is settled on whether that telling reached
  // anybody. `done` takes the frame off the consumer, so it is answered only once the notice is
  // written or the host has taken it on: with the notice shown, the session holds a record of the
  // message and can read it again. When nobody was told - the host moved to another session while
  // this one's frame was failing, or it refused the notice - the frame goes back instead, and the
  // stream holds it for whoever takes this session next. Acking it there would lose the message
  // with nothing anywhere that names it, which is the one thing a session's own consumer exists
  // to prevent.
  //
  // A frame whose give-up was reported to nobody comes back, and the whole of that work is done
  // once: the laps after it go back in silence, since rendering the frame again, attempting a
  // second notice and raising a second warning to the person tells nobody anything the first did
  // not. What bounds those laps is the listener's nak ladder (`relayNakDelayFor`), not this
  // client: the session consumer has no delivery limit.
  const failed = (entry: Entry, error: unknown) => {
    if (entry.settled) return;
    addRefusal(entry, "busy");
    const trouble = troubled.get(entry.key) ?? { failures: 0, givenUp: false };
    troubled.set(entry.key, trouble);
    if (trouble.givenUp) {
      settle(entry, "nak");
      return;
    }
    trouble.failures += 1;
    if (trouble.failures < RELAY_ATTEMPTS_BEFORE_FAILED) {
      log(`frame ${entry.frame.streamSeq} failed; it comes again`, error);
      settle(entry, "nak", "busy");
      return;
    }
    log(
      `frame ${entry.frame.streamSeq} failed and does not come again; its session gets the notice`,
      error
    );
    // The frame goes back whenever nobody could be told of it, and `givenUp` is what makes that
    // one episode rather than one per delivery.
    const goesBack = (why: string, thrown?: unknown) => {
      trouble.givenUp = true;
      log(`frame ${entry.frame.streamSeq} ${why}; it goes back to the stream`, thrown);
      settle(entry, "nak");
    };
    // The render is read in its own try: a throw here is no deliberate drop. `renderInbound`
    // catches bytes it cannot read and answers no envelope (the branch below), so only a defect
    // inside the renderer throws here; no host sets `render`, which a test replaces to drive this
    // branch. Such a throw would come again on every delivery, and acking it would lose the
    // message with nothing that names it, so the frame goes back to the stream instead.
    let envelope: InboundEnvelope | undefined;
    try {
      envelope = render(entry.frame.data, sessionID, entry.frame.subject).envelope;
    } catch (thrown) {
      goesBack("could not be read to report it", thrown);
      return;
    }
    // The render answered no envelope, which is bytes that are no JSON object: no notice can
    // name such a frame, and a copy of it would fail the same way for ever, so this one give-up
    // is acked deliberately.
    if (envelope === undefined) {
      log(`frame ${entry.frame.streamSeq} carries no envelope to report; it is dropped`);
      settle(entry, "done");
      return;
    }
    let telling: Promise<boolean>;
    try {
      telling = ledger.liveFailed(sessionID, envelope, error);
    } catch (thrown) {
      goesBack("could not be reported", thrown);
      return;
    }
    // The reply waits on the notice, which the progress heartbeat holds the frame open for.
    void telling.then(
      (told) => {
        if (told) {
          settle(entry, "done");
          return;
        }
        goesBack("was reported to nobody");
      },
      (thrown: unknown) => {
        // A ledger of this repository never rejects; a host that passes its own keeps the frame.
        goesBack("could not be reported", thrown);
      }
    );
  };

  const handOff = (entry: Entry) => {
    const handle: ConsumerFrame = {
      ...entry.frame,
      receivedAtMonotonicMs: entry.receivedAtMonotonicMs,
      late: entry.late,
      done: () => {
        placed(entry);
        settle(entry, "done");
      },
      nak: (refusal = "other") => {
        if (!entry.settled) addRefusal(entry, refusal);
        settle(entry, "nak", refusal);
      },
      release: () => release(entry),
    };
    blocking = entry;
    let result: void | Promise<void>;
    try {
      result = host.deliver(handle);
    } catch (error) {
      failed(entry, error);
      release(entry);
      return;
    }
    if (!(result instanceof Promise)) {
      placed(entry);
      release(entry);
      return;
    }
    result.then(
      () => {
        placed(entry);
        release(entry);
      },
      (error: unknown) => {
        failed(entry, error);
        release(entry);
      }
    );
  };

  const awaitWritten = (entry: Entry, written: Promise<boolean>) => {
    blocking = entry;
    written.then(
      (seen) => {
        if (blocking !== entry) return;
        if (seen) settle(entry, "done");
        else handOff(entry);
      },
      (error: unknown) => {
        if (blocking !== entry) return;
        log(`frame ${entry.frame.streamSeq} could not be checked against the ledger`, error);
        settle(entry, "nak");
      }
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
        const known = alreadyWritten(entry.identity);
        if (known instanceof Promise) {
          awaitWritten(entry, known);
          return;
        }
        if (known) {
          settle(entry, "done");
          continue;
        }
        handOff(entry);
      }
    } finally {
      pumping = false;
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

    // A gap notice this frame tells is a fact about the stream that must outlive this process, as
    // the one a registration answer tells is (`answered`): once the frame's own place is applied,
    // whichever way it leaves below, the snapshot is offered, so a restart resumes on the stream
    // the session moved to rather than telling the same replacement again. The point it offers
    // stays below a frame still held (`resumePoint`). A frame that tells nothing offers nothing
    // here: its host persists once it has written it.
    let told = false;
    if (frame.gap && !gapTold) {
      tellGap("retention_gap");
      told = true;
    }
    gapTold = false;
    if (frame.streamID !== streamID) {
      // `written` is the floor a registration answer left as well as what the session wrote
      // (`answered`), so this fires for a session that received nothing too: the stream behind
      // that floor was replaced, so what it asked to resume from is gone.
      if (streamID !== undefined && (written !== undefined || held.size > 0)) {
        tellGap("stream_recreated");
        told = true;
      } else if (streamID === undefined) {
        told = tellReplacedResume(frame.streamID) || told;
      }
      switchStream(frame.streamID);
    }

    const key = `${frame.streamID}:${frame.streamSeq}`;
    const first = entries.get(key);
    if (first !== undefined) {
      // A redelivery of a frame still held (the relay restarted at its ack floor): its answers go
      // to every inbox it came with.
      first.replies.push(frame.reply);
      if (told) persist();
      return;
    }

    // Not followed (the agent subject always is), stored before its topic was followed, or
    // already written: answered done, and the resume point passes it.
    const since = followedAt(frame.subject);
    const unfollowed = since === undefined || frame.storedAtMs < since - FOLLOW_CLOCK_ALLOWANCE_MS;
    const identity = unfollowed ? undefined : parseIdentity(frame.data);
    const known = alreadyWritten(identity);
    // A frame the ledger answers only later is held and queued, and the queue asks again.
    if (known instanceof Promise) void known.catch(() => undefined);
    if (unfollowed || known === true) {
      send(frame.reply, "done");
      held.delete(frame.streamSeq);
      written = Math.max(written ?? 0, frame.streamSeq);
      if (told) persist();
      return;
    }

    // A copy of a frame this client already holds unwritten was handed over before, though an
    // ack-floor restart of the relay, which creates the consumer again, counts it 1 again.
    const late =
      frame.delivered > 1 ||
      held.get(frame.streamSeq) === frame.storedAt ||
      frame.storedAtMs < currentEpoch.startedAt;
    held.set(frame.streamSeq, frame.storedAt);
    const entry: Entry = {
      frame,
      receivedAtMonotonicMs,
      identity,
      late,
      replies: [frame.reply],
      key,
      stopProgress: () => undefined,
      settled: false,
      placed: false,
    };
    entry.stopProgress = repeat(RELAY_PROGRESS_INTERVAL_MS, () => {
      if (entry.settled) return;
      for (const reply of entry.replies) send(reply, "progress");
    });
    entries.set(key, entry);
    queue.push(entry);
    if (told) persist();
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
    if (held.size > 0) return { stream_id: streamID, seq: Math.min(...held.keys()) - 1 };
    return written === undefined ? undefined : { stream_id: streamID, seq: written };
  };

  const snapshot = (): ConsumerDeliverySnapshot => {
    const resume = resumePoint();
    return {
      ...(resume === undefined ? {} : { resume }),
      follows: Object.fromEntries(follows),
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
      replacedTold = false;
      return {
        consumer: true,
        epoch: currentEpoch.id,
        ...(resume === undefined ? {} : { resume }),
      };
    },
    answered(answer) {
      // The resume the registration this answers sent, read before the switch below makes the
      // answer's stream the current one.
      const asked = registeredResume;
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
      // at, less one (`resumePoint`). Here it only ever rises — a point the session already holds
      // is at or above the start of the consumer that delivered it — and `held` keeps its own
      // frames; only a gap the answer reports lowers it (below).
      // An answer of an earlier listener carries no start and moves nothing, and one
      // naming a stream this is not (`answer.stream_id` empty) says nothing about this one's
      // sequences; the switch above has already made a replaced stream the current one, so a
      // replacement's floor is its new consumer's own.
      const floor = (answer.consumer_start ?? 0) - 1;
      if (answer.stream_id === streamID && floor > (written ?? -1)) written = floor;
      if (answer.gap) {
        // A gap answered to a resume point of this stream above the consumer's start: the
        // stream's sequences went back under that point (a restore, or a loss that kept the
        // stream's id), and the listener answers such a point a gap at every registration,
        // wherever the consumer starts. The point names no position in the stream now, so it is
        // lowered to the floor the consumer's start gives, and the next registration resumes
        // there and is not answered that gap again. A message at or above the floor the session
        // already wrote comes again only if its consumer is made again, and the ledger drops it.
        // A registration that resumed at that floor and is answered a gap again (its consumer
        // stands past the stream's end too) reports the loss already told.
        const sameStream = asked !== undefined && asked.stream_id === streamID;
        const repeated = sameStream && gapFloor !== undefined && asked.seq === gapFloor;
        if (sameStream && floor >= 0 && asked.seq > floor) {
          written = floor;
          gapFloor = floor;
        }
        if (!replacedTold && !repeated) tellGap("retention_gap");
        gapTold = true;
      } else {
        // An answer with no gap ends the loss the floor named: a gap answered later, even at the
        // same floor (its consumer removed while the session was away past the stream's age), is
        // a new one and is told.
        gapFloor = undefined;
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
      held = new Map();
      written = restored.resume?.seq;
      gapFloor = undefined;
      // What a host restored is already stored: only a change after it is written.
      persisted = JSON.stringify(snapshot());
    },
    close(refusal = "switch") {
      closed = true;
      queue.length = 0;
      const unsettled = [...entries.values()];
      const at = monotonic();
      for (const entry of unsettled) addRefusal(entry, refusal, at);
      endEpisode("closed", unsettled[0]?.replies ?? [], at);
      for (const entry of unsettled) settle(entry, "nak", refusal);
      blocking = undefined;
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
