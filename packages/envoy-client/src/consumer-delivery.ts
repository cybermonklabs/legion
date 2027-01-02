import { topicForms } from "@legion/contracts";
import { z } from "zod";
import {
  type DedupeIdentity,
  DedupeIdentitySchema,
  type InboundEnvelope,
  inboundInterestSubject,
  renderInbound,
} from "./delivery";
import { type DeliveryLedger, envoyNoticeText } from "./delivery-ledger";
import {
  FOLLOW_CLOCK_ALLOWANCE_MS,
  type Follow,
  isFollowedMail,
  isForMainConversation,
  isOwnSubject,
  type StoredMail,
} from "./host/follows";
import { InvalidRecordError } from "./host/records";
import { decodeRelayFrame, type RelayFrame, RelayHeader, type RelayMessage } from "./relay-frame";
import { rfc3339Millis } from "./rfc3339";
import {
  type DeliveryAnswer,
  type DeliveryRequest,
  type EnvoyGapKey,
  expandSubscriptionTopics,
  type ResumePoint,
} from "./transport";

export const DELIVER_SUBJECT_PREFIX = "notifications.envoy.deliver.";

export function deliverSubject(sessionID: string): string {
  return `${DELIVER_SUBJECT_PREFIX}${sessionID}`;
}

export type RelayReply = "received" | "progress" | "done" | "nak";

const CONTROLLER_FEED_ACCEPTED = "controller-feed-accepted:v1";
const SIGNED_CONTROLLER_FEED_ACCEPTED = "controller-feed-accepted:v2:";

type FirstHandlingReply = `first:v1:${string}`;

function matchingFirstHandlingReply(reply: string, proof: string, sessionID: string): boolean {
  const suffix = /\.([A-Z2-7]{26})\.[A-Z2-7]{26}$/.exec(reply);
  if (!suffix) return false;
  const prefix = reply.slice(0, suffix.index);
  return prefix.endsWith(`.${sessionID}`) && proof === `${prefix}.first.${suffix[1]}`;
}

export interface FirstHandling {
  readonly token: string;
  readonly key: string;
}

const REFUSAL_CLASSES = [
  "busy",
  "switch",
  "shutdown",
  "claim_release",
  "startup_deferral",
  "other",
] as const;

export type RefusalClass = (typeof REFUSAL_CLASSES)[number];

export type CloseRefusal = Extract<RefusalClass, "switch" | "shutdown">;

export type RefusedReply = `refused:${RefusalClass}`;

export type RefusalSummary =
  `refusal:${"taken" | "closed"}:${number}:${number}:${number}:${string}`;

type ReplyBody =
  | RelayReply
  | RefusedReply
  | RefusalSummary
  | FirstHandlingReply
  | typeof CONTROLLER_FEED_ACCEPTED
  | `${typeof SIGNED_CONTROLLER_FEED_ACCEPTED}${string}`;

export const RELAY_PROGRESS_INTERVAL_MS = 20_000;

const RELAY_ATTEMPTS_BEFORE_FAILED = 3;

export interface ConsumerEpoch {
  readonly id: string;
  readonly startedAt: number;
}

export type KeyedGapNotice = ConsumerGapNotice & { readonly key: EnvoyGapKey };

export interface ConsumerGapNotice {
  readonly kind: "retention_gap" | "stream_recreated";
  readonly message: string;
  readonly key?: EnvoyGapKey;
}

const GAP_MESSAGES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap:
    "The notification stream no longer holds some messages published to this session while it was away: messages older than 72 hours may be missing. More messages can be lost in the same way until this session takes its next one or starts again after a stop.",
  stream_recreated:
    "Envoy's notification stream was recreated, so messages published to this session before that may be lost.",
};

export interface ConsumerFrame extends RelayFrame {
  readonly receivedAtMonotonicMs: number;
  readonly late: boolean;
  done(controllerFeedAccepted?: true): void;
  nak(refusal?: RefusalClass): void;
  release(): void;
  isFollowed(): boolean;
  claimFirstHandling?(): FirstHandling | undefined;
}

export interface ConsumerDeliveryHost {
  deliver(frame: ConsumerFrame): void | Promise<void>;
  gap(notice: ConsumerGapNotice): void | "stored";
  durableGap?(notice: KeyedGapNotice): Promise<void>;
  isForSubagent?(mail: StoredMail): boolean;
  readonly judgesUnfollowed?: boolean;
  /** A frame that is not a copy of one already taken arrived while the delivery holds (`hold`). */
  withheld?(): void;
  log(message: string, error?: unknown): void;
}

export interface ConsumerDeliveryOptions {
  readonly sessionID: string;
  readonly host: ConsumerDeliveryHost;
  readonly publish: (reply: string, body: ReplyBody) => void;
  readonly ledger: Pick<DeliveryLedger, "delivered" | "liveFailed">;
  readonly persist: (snapshot: ConsumerDeliverySnapshot) => boolean;
  readonly now?: () => number;
  readonly monotonic?: () => number;
  readonly every?: (ms: number, callback: () => void) => () => void;
  readonly render?: typeof renderInbound;
  readonly controllerFeedReceipts?: true;
  readonly controllerFeedWritten?: (frame: RelayFrame) => boolean;
  readonly signControllerFeedReceipt?: (
    machine: string,
    frame: RelayFrame
  ) => Promise<{ authorization: string; proof: string; digest: string } | undefined>;
}

export const ConsumerDeliverySnapshotSchema = z.object({
  resume: z
    .object({ stream_id: z.string().min(1), seq: z.number().int().nonnegative() })
    .optional(),
  follows: z.record(z.string(), z.number()).default({}),
  ended: z.record(z.string(), z.number()).optional(),
  drain: z
    .object({
      owed: z.array(
        z.object({
          seq: z.number().int().positive(),
          subject: z.string().min(1),
          stored_at: z.string().refine((value) => rfc3339Millis(value) !== undefined),
        })
      ),
    })
    .optional(),
});

export type ConsumerDeliverySnapshot = z.infer<typeof ConsumerDeliverySnapshotSchema>;

export interface ConsumerDelivery {
  readonly subject: string;
  receive(message: RelayMessage): void;
  epoch(): ConsumerEpoch;
  beginEpoch(): ConsumerEpoch;
  registration(): DeliveryRequest;
  answered(answer: DeliveryAnswer): void;
  followedBefore(topic: string, storedAtMs: number): boolean;
  setFollowed(topics: Iterable<string>): void;
  adoptFollows(topics: Iterable<string>, sinceMs?: number): void;
  dateFollow(topic: string, sinceMs: number): void;
  endFollowsAt(topics: Iterable<string>, atMs: number): void;
  resumeFollows(topics: Iterable<string>): void;
  unfollow(topics: Iterable<string>): void;
  persist(): void;
  resumePoint(): ResumePoint | undefined;
  snapshot(): ConsumerDeliverySnapshot;
  restore(snapshot: ConsumerDeliverySnapshot): void;
  close(refusal?: CloseRefusal): void;
  /**
   * Holds the relay's frames until `resume`. A frame that arrives meanwhile gets no reply at all,
   * neither `received` nor `done` nor `nak`, so the listener's consumer does not move past it,
   * and no frame taken earlier goes to the host. A frame handed to the host earlier may still
   * settle.
   */
  hold(): void;
  /** Ends a hold: each frame that arrived during it is taken in the order it came. */
  resume(): void;
  /** Frames taken and not yet settled, including those waiting to go to the host. */
  unsettled(): number;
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

const subscribedPatterns = (topic: string): readonly string[] =>
  topicForms(topic).flatMap((form) => expandSubscriptionTopics([form]));

function every(ms: number, callback: () => void): () => void {
  const timer = setInterval(callback, ms);
  return () => clearInterval(timer);
}

interface HeldFrame {
  readonly subject: string;
  readonly storedAt: string;
  readonly storedAtMs: number | undefined;
}

interface FirstHandlingOffer {
  readonly reply: string;
  readonly proof: string;
}

interface Entry {
  readonly frame: RelayFrame;
  readonly receivedAtMonotonicMs: number;
  readonly identity: DedupeIdentity | undefined;
  readonly mail: StoredMail;
  readonly late: boolean;
  readonly replies: string[];
  readonly key: string;
  readonly persistAfterDone: boolean;
  offer: FirstHandlingOffer | undefined;
  stopProgress: () => void;
  settled: boolean;
  placed: boolean;
}

interface RefusalEpisode {
  readonly startedAt: number;
  readonly firstSeq: number;
  readonly classes: Set<RefusalClass>;
  lastAt: number;
  refusals: number;
}

const SUMMARY_NUMBER_MAX = 9_999_999_999;

function summaryNumber(value: number): number {
  return Math.min(Math.max(0, Math.floor(value)), SUMMARY_NUMBER_MAX);
}

function gapID(key: EnvoyGapKey): string {
  return `${key.stream_id}:${key.sequence}`;
}

export function createConsumerDelivery(options: ConsumerDeliveryOptions): ConsumerDelivery {
  const { host, ledger, sessionID } = options;
  const render = options.render ?? renderInbound;
  const now = options.now ?? Date.now;
  const monotonic = options.monotonic ?? (() => performance.now());
  const repeat = options.every ?? every;
  const ownsSubject = (subject: string): boolean => isOwnSubject(sessionID, subject);

  const receiver = `receipt-v1-${crypto.randomUUID()}.`;
  let currentEpoch: ConsumerEpoch = { id: receiver + crypto.randomUUID(), startedAt: now() };
  let follows = new Map<string, number>();
  const ended = new Map<string, number>();
  let streamID: string | undefined;
  let held = new Map<number, HeldFrame>();
  let written: number | undefined;
  let registeredResume: ResumePoint | undefined;
  let gapTold = false;
  let replacedTold = false;
  let noticesStored: boolean | undefined;
  let gapFloor: number | undefined;
  const keyedGaps = new Set<string>();
  const confirmedGaps: EnvoyGapKey[] = [];
  let registeredGap: EnvoyGapKey | undefined;
  let closed = false;
  let persisted = JSON.stringify({ follows: {} } satisfies ConsumerDeliverySnapshot);
  const entries = new Map<string, Entry>();
  const troubled = new Map<string, { failures: number; givenUp: boolean }>();
  const queue: Entry[] = [];
  let blocking: Entry | undefined;
  let pumping = false;
  let episode: RefusalEpisode | undefined;
  let holding = false;
  let withheld: { readonly message: RelayMessage; readonly receivedAtMonotonicMs: number }[] = [];

  const safely = (what: string, call: () => void) => {
    try {
      call();
    } catch (error) {
      try {
        host.log(`consumer delivery: ${what} failed`, error);
      } catch {}
    }
  };
  const log = (message: string, error?: unknown) =>
    safely("log", () => host.log(`consumer delivery: ${message}`, error));
  const send = (reply: string, body: ReplyBody) => {
    if (body.startsWith(SIGNED_CONTROLLER_FEED_ACCEPTED)) {
      try {
        options.publish(reply, body);
      } catch {
        log("could not send the signed controller feed receipt");
      }
      return;
    }
    safely(body.startsWith("first:v1:") ? "first handling reply" : `reply ${body}`, () =>
      options.publish(reply, body)
    );
  };
  const tellGap = (kind: ConsumerGapNotice["kind"], key?: EnvoyGapKey) => {
    if (kind === "stream_recreated") replacedTold = true;
    let stored = false;
    safely("gap notice", () => {
      stored =
        host.gap({ kind, message: GAP_MESSAGES[kind], ...(key === undefined ? {} : { key }) }) ===
        "stored";
    });
    noticesStored = stored && noticesStored !== false;
  };
  const tellKeyedGap = async ({ stream_id, sequence }: EnvoyGapKey): Promise<void> => {
    const key: EnvoyGapKey = { stream_id, sequence };
    const id = gapID(key);
    if (keyedGaps.has(id)) return;
    keyedGaps.add(id);
    if (host.durableGap === undefined) {
      tellGap("retention_gap", key);
      return;
    }
    try {
      await host.durableGap({ kind: "retention_gap", message: GAP_MESSAGES.retention_gap, key });
    } catch (error) {
      keyedGaps.delete(id);
      log(`the gap notice for sequence ${sequence} was not recorded; it stays unconfirmed`, error);
      return;
    }
    if (closed) return;
    confirmedGaps.push(key);
    safely("gap confirmation", () => persist(true));
  };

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
    troubled.clear();
  };

  const tellReplacedResume = (id: string) => {
    const asked = resumePoint() ?? registeredResume;
    if (asked === undefined || asked.stream_id === id) return;
    registeredResume = undefined;
    tellGap("stream_recreated");
  };

  function* spansOf(topics: Iterable<string>): Iterable<Follow> {
    for (const topic of topics) {
      const since = follows.get(topic);
      if (since !== undefined) yield [topic, { since, until: ended.get(topic) }];
    }
  }

  const reachedThrough = (topics: Iterable<string>, frame: HeldFrame): boolean =>
    isFollowedMail(spansOf(topics), frame, subscribedPatterns);

  const isFollowed = (mail: StoredMail): boolean =>
    isForMainConversation(sessionID, spansOf(follows.keys()), mail, subscribedPatterns) ||
    host.isForSubagent?.(mail) === true;

  const letGo = (seq: number): void => {
    held.delete(seq);
    written = Math.max(written ?? 0, seq);
  };

  const letGoOfUnfollowed = (): void => {
    for (const [seq, mail] of held) {
      if (!entries.has(`${streamID}:${seq}`) && !isFollowed(mail)) letGo(seq);
    }
  };

  const done = (reply: string, frame: RelayFrame, accepted: boolean) => {
    if (!accepted || !options.controllerFeedReceipts) {
      send(reply, "done");
      return;
    }
    const machine = frame.controllerFeedReceiptMachine;
    const sign = options.signControllerFeedReceipt;
    if (machine !== undefined && sign !== undefined) {
      void sign(machine, frame).then(
        (proof) => {
          if (proof === undefined) send(reply, "done");
          else send(reply, `${SIGNED_CONTROLLER_FEED_ACCEPTED}${JSON.stringify(proof)}`);
        },
        () => {
          log("could not sign the controller feed receipt");
          send(reply, "nak");
        }
      );
      return;
    }
    if (frame.controllerFeedReceipt) send(reply, CONTROLLER_FEED_ACCEPTED);
    send(reply, "done");
  };

  const settle = (
    entry: Entry,
    body: "done" | "nak",
    refusal?: RefusalClass,
    controllerFeedAccepted?: true
  ) => {
    if (entry.settled) return;
    entry.settled = true;
    entry.stopProgress();
    entries.delete(entry.key);
    for (const reply of entry.replies) {
      if (refusal !== undefined) send(reply, `refused:${refusal}`);
      if (body === "done") done(reply, entry.frame, controllerFeedAccepted === true);
      else send(reply, body);
    }
    if (body === "done") troubled.delete(entry.key);
    if (entry.frame.streamID === streamID) {
      const seq = entry.frame.streamSeq;
      const mail = held.get(seq);
      if (body === "done") {
        letGo(seq);
        if (entry.persistAfterDone) safely("gap notice save", () => persist());
      } else if (!closed && mail !== undefined && !isFollowed(mail)) {
        letGo(seq);
        safely("resume point save", () => persist());
      }
    }
    release(entry);
  };

  const placed = (entry: Entry) => {
    if (entry.settled || entry.placed) return;
    entry.placed = true;
    if (entry.offer !== undefined) {
      send(entry.offer.reply, "received");
      entry.offer = undefined;
    }
    endEpisode("taken", entry.replies);
  };

  const release = (entry: Entry) => {
    if (blocking !== entry) return;
    blocking = undefined;
    pump();
  };

  const exactFeedWritten = (frame: RelayFrame): boolean =>
    options.controllerFeedWritten?.(frame) === true;

  const alreadyWritten = (frame: RelayFrame, identity: DedupeIdentity | undefined): boolean =>
    options.controllerFeedReceipts &&
    (frame.controllerFeedReceipt || frame.controllerFeedReceiptMachine !== undefined)
      ? exactFeedWritten(frame)
      : identity !== undefined && ledger.delivered(identity);

  const failed = (entry: Entry, error: unknown) => {
    if (entry.settled) return;
    if (error instanceof InvalidRecordError) {
      log(`frame ${entry.frame.streamSeq} fits no record, so it ends here`, error);
      settle(entry, "done");
      return;
    }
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
    const goesBack = (why: string, thrown?: unknown) => {
      trouble.givenUp = true;
      log(`frame ${entry.frame.streamSeq} ${why}; it goes back to the stream`, thrown);
      settle(entry, "nak");
    };
    let envelope: InboundEnvelope | undefined;
    try {
      envelope = render(entry.frame.data, sessionID, entry.frame.subject).envelope;
    } catch (thrown) {
      goesBack("could not be read to report it", thrown);
      return;
    }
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
    void telling.then(
      (told) => {
        if (told) {
          settle(entry, "done");
          return;
        }
        goesBack("was reported to nobody");
      },
      (thrown: unknown) => {
        goesBack("could not be reported", thrown);
      }
    );
  };

  const handOff = (entry: Entry) => {
    const handle: ConsumerFrame = {
      ...entry.frame,
      receivedAtMonotonicMs: entry.receivedAtMonotonicMs,
      late: entry.late,
      done: (controllerFeedAccepted) => {
        placed(entry);
        settle(entry, "done", undefined, controllerFeedAccepted);
      },
      nak: (refusal = "other") => {
        if (!entry.settled) addRefusal(entry, refusal);
        settle(entry, "nak", refusal);
      },
      release: () => release(entry),
      isFollowed: () => isFollowed(entry.mail),
    };
    if (entry.offer !== undefined) {
      handle.claimFirstHandling = () => {
        if (entry.settled || entry.offer === undefined) {
          return undefined;
        }
        const { proof, reply } = entry.offer;
        entry.offer = undefined;
        const key = crypto.randomUUID();
        send(proof, `first:v1:${key}`);
        send(reply, "received");
        return { token: proof.slice(proof.lastIndexOf(".") + 1), key };
      };
    }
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

  function pump() {
    if (pumping) return;
    pumping = true;
    try {
      while (blocking === undefined && !closed && !holding) {
        const entry = queue.shift();
        if (entry === undefined) return;
        if (entry.settled) continue;
        if (alreadyWritten(entry.frame, entry.identity)) {
          settle(entry, "done", undefined, exactFeedWritten(entry.frame) ? true : undefined);
          continue;
        }
        handOff(entry);
      }
    } finally {
      pumping = false;
    }
  }

  const receive = (message: RelayMessage) => {
    const receivedAtMonotonicMs = performance.now();
    if (holding && !closed && message.headers?.get(RelayHeader.probe) !== "1") {
      withhold(message, receivedAtMonotonicMs);
      return;
    }
    takeNow(message, receivedAtMonotonicMs);
  };

  const takeNow = (message: RelayMessage, receivedAtMonotonicMs: number) => {
    noticesStored = undefined;
    take(message, receivedAtMonotonicMs);
    if (noticesStored) safely("gap notice save", () => persist());
  };

  // A withheld frame gets no reply, so the listener keeps it unacknowledged and sends it again
  // later; each copy waits here and joins its first at `resume`, as a copy does when it comes.
  const withhold = (message: RelayMessage, receivedAtMonotonicMs: number) => {
    withheld.push({ message, receivedAtMonotonicMs });
    const decoded = decodeRelayFrame(message);
    if ("error" in decoded) return;
    const { frame } = decoded;
    if (entries.has(`${frame.streamID}:${frame.streamSeq}`)) return;
    safely("withheld frame notice", () => host.withheld?.());
  };

  const take = (message: RelayMessage, receivedAtMonotonicMs: number) => {
    if (message.headers?.get(RelayHeader.probe) === "1") {
      if (message.reply !== undefined && message.reply !== "") send(message.reply, "done");
      return;
    }
    const decoded = decodeRelayFrame(message);
    if ("error" in decoded) {
      log(`dropping an undecodable relay frame: ${decoded.error}`);
      if (message.reply !== undefined && message.reply !== "") send(message.reply, "done");
      return;
    }
    const { frame } = decoded;
    if (closed) {
      send(frame.reply, "nak");
      return;
    }
    const proof = frame.firstHandlingReply;
    const offered =
      proof !== undefined &&
      frame.firstHandlingEpoch?.startsWith(receiver) === true &&
      ownsSubject(frame.subject) &&
      matchingFirstHandlingReply(frame.reply, proof, options.sessionID)
        ? { proof, reply: frame.reply }
        : undefined;
    if (offered === undefined) send(frame.reply, "received");

    if (frame.gap) {
      if (frame.gapKey !== undefined) void tellKeyedGap(frame.gapKey);
      else if (!gapTold) tellGap("retention_gap");
    }
    gapTold = false;
    if (frame.streamID !== streamID) {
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
      if (
        first.offer !== undefined &&
        offered !== undefined &&
        first.frame.firstHandlingEpoch === frame.firstHandlingEpoch &&
        first.frame.storedAt === frame.storedAt &&
        first.frame.subject === frame.subject &&
        first.frame.data === frame.data
      ) {
        const known = first.replies.includes(frame.reply);
        if (!known) first.replies.push(frame.reply);
        if (!known || first.offer.proof !== offered.proof) first.offer = offered;
        return;
      }
      if (offered !== undefined) send(frame.reply, "received");
      first.replies.push(frame.reply);
      return;
    }

    const offer =
      offered !== undefined &&
      held.get(frame.streamSeq)?.storedAt !== frame.storedAt &&
      !troubled.has(key) &&
      (written === undefined || frame.streamSeq > written)
        ? offered
        : undefined;
    if (offered !== undefined && offer === undefined) send(frame.reply, "received");
    const interest = inboundInterestSubject(frame.data, frame.subject);
    const mail =
      interest === undefined
        ? undefined
        : { subject: interest, storedAt: frame.storedAt, storedAtMs: frame.storedAtMs };
    const unfollowed = mail === undefined || !(host.judgesUnfollowed === true || isFollowed(mail));
    const identity = unfollowed ? undefined : parseIdentity(frame.data);
    if (unfollowed || alreadyWritten(frame, identity)) {
      done(frame.reply, frame, !unfollowed && exactFeedWritten(frame));
      letGo(frame.streamSeq);
      return;
    }

    const late =
      frame.delivered > 1 ||
      held.get(frame.streamSeq)?.storedAt === frame.storedAt ||
      frame.storedAtMs < currentEpoch.startedAt;
    held.set(frame.streamSeq, mail);
    if (reachedThrough(ended.keys(), mail)) safely("owed frame save", () => persist());
    const entry: Entry = {
      frame,
      receivedAtMonotonicMs,
      identity,
      mail,
      late,
      replies: [frame.reply],
      key,
      persistAfterDone: noticesStored === true,
      offer,
      stopProgress: () => undefined,
      settled: false,
      placed: false,
    };
    entry.stopProgress = repeat(RELAY_PROGRESS_INTERVAL_MS, () => {
      if (entry.settled) return;
      if (entry.offer !== undefined) return;
      for (const reply of entry.replies) send(reply, "progress");
    });
    entries.set(key, entry);
    queue.push(entry);
    pump();
  };

  const resumePoint = (): ResumePoint | undefined => {
    if (streamID === undefined) return undefined;
    if (held.size > 0) return { stream_id: streamID, seq: Math.min(...held.keys()) - 1 };
    return written === undefined ? undefined : { stream_id: streamID, seq: written };
  };

  const snapshot = (): ConsumerDeliverySnapshot => {
    const resume = resumePoint();
    const owed: NonNullable<ConsumerDeliverySnapshot["drain"]>["owed"] = [];
    if (resume !== undefined && ended.size > 0) {
      for (const [seq, frame] of held) {
        if (reachedThrough(ended.keys(), frame)) {
          owed.push({ seq, subject: frame.subject, stored_at: frame.storedAt });
        }
      }
    }
    return {
      ...(resume === undefined ? {} : { resume }),
      follows: Object.fromEntries(follows),
      ...(ended.size === 0 ? {} : { ended: Object.fromEntries(ended) }),
      ...(resume === undefined || ended.size === 0 ? {} : { drain: { owed } }),
    };
  };

  const persist = (force = false): void => {
    const current = snapshot();
    const serialized = JSON.stringify(current);
    if (!force && serialized === persisted) return;
    if (!options.persist(current)) return;
    persisted = serialized;
  };

  return {
    subject: deliverSubject(sessionID),
    receive,
    epoch: () => currentEpoch,
    beginEpoch() {
      currentEpoch = { id: receiver + crypto.randomUUID(), startedAt: now() };
      return currentEpoch;
    },
    registration() {
      const resume = resumePoint();
      registeredResume = resume;
      replacedTold = false;
      registeredGap = confirmedGaps[0];
      return {
        consumer: true,
        epoch: currentEpoch.id,
        ...(resume === undefined ? {} : { resume }),
        ...(host.durableGap === undefined ? {} : { confirms_gap: true }),
        ...(registeredGap === undefined ? {} : { confirmed_gap: registeredGap }),
      };
    },
    answered(answer) {
      if (closed) return;
      if (
        registeredGap !== undefined &&
        (answer.gap_key === undefined || gapID(answer.gap_key) !== gapID(registeredGap))
      ) {
        confirmedGaps.shift();
        keyedGaps.delete(gapID(registeredGap));
      }
      registeredGap = undefined;
      const asked = registeredResume;
      if (answer.stream_id !== "" && answer.stream_id !== streamID) {
        tellReplacedResume(answer.stream_id);
        switchStream(answer.stream_id);
      }
      const floor = (answer.consumer_start ?? 0) - 1;
      if (answer.stream_id === streamID) {
        for (const [seq, frame] of held) {
          if (seq > floor || entries.has(`${streamID}:${seq}`)) continue;
          if (reachedThrough(ended.keys(), frame)) held.delete(seq);
        }
      }
      if (answer.stream_id === streamID && floor > (written ?? -1)) written = floor;
      if (answer.gap) {
        const sameStream = asked !== undefined && asked.stream_id === streamID;
        const repeated = sameStream && gapFloor !== undefined && asked.seq === gapFloor;
        if (sameStream && floor >= 0 && asked.seq > floor) {
          written = floor;
          gapFloor = floor;
        }
        if (answer.gap_key !== undefined) void tellKeyedGap(answer.gap_key);
        else if (!replacedTold && !repeated) tellGap("retention_gap");
        gapTold = true;
      } else {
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
        if (ownsSubject(topic)) continue;
        next.set(topic, follows.get(topic) ?? at);
      }
      for (const topic of ended.keys()) {
        const since = follows.get(topic);
        if (since !== undefined && !next.has(topic)) next.set(topic, since);
      }
      follows = next;
      letGoOfUnfollowed();
      persist();
    },
    adoptFollows(topics, sinceMs = 0) {
      for (const topic of topics) {
        if (!ownsSubject(topic) && !follows.has(topic)) follows.set(topic, sinceMs);
      }
      persist();
    },
    dateFollow(topic, sinceMs) {
      const followedAt = follows.get(topic);
      if (followedAt !== undefined) follows.set(topic, Math.min(followedAt, sinceMs));
      persist();
    },
    endFollowsAt(topics, atMs) {
      for (const topic of topics) {
        if (follows.has(topic) && !ended.has(topic)) ended.set(topic, atMs);
      }
      persist();
    },
    resumeFollows(topics) {
      for (const topic of topics) ended.delete(topic);
      persist();
    },
    unfollow(topics) {
      for (const topic of topics) {
        follows.delete(topic);
        ended.delete(topic);
      }
      letGoOfUnfollowed();
      persist();
    },
    persist: () => persist(),
    resumePoint,
    snapshot,
    restore(restored) {
      const merged = new Map(Object.entries(restored.follows));
      for (const [topic, at] of follows) if (!merged.has(topic)) merged.set(topic, at);
      follows = merged;
      for (const [topic, at] of Object.entries(restored.ended ?? {})) {
        if (follows.has(topic)) ended.set(topic, at);
      }
      streamID = restored.resume?.stream_id;
      held = new Map();
      if (streamID !== undefined) {
        for (const { seq, subject, stored_at } of restored.drain?.owed ?? []) {
          const frame = { subject, storedAt: stored_at, storedAtMs: rfc3339Millis(stored_at) };
          if (reachedThrough(ended.keys(), frame)) held.set(seq, frame);
        }
      }
      written = restored.resume?.seq;
      gapFloor = undefined;
      persisted = JSON.stringify(snapshot());
    },
    close(refusal = "switch") {
      closed = true;
      withheld = [];
      confirmedGaps.length = 0;
      queue.length = 0;
      const unsettled = [...entries.values()];
      const at = monotonic();
      for (const entry of unsettled) addRefusal(entry, refusal, at);
      endEpisode("closed", unsettled[0]?.replies ?? [], at);
      for (const entry of unsettled) settle(entry, "nak", refusal);
      blocking = undefined;
    },
    hold() {
      holding = true;
    },
    resume() {
      if (!holding) return;
      holding = false;
      const waiting = withheld;
      withheld = [];
      for (const { message, receivedAtMonotonicMs } of waiting) {
        if (closed || holding) {
          withheld.push({ message, receivedAtMonotonicMs });
          continue;
        }
        takeNow(message, receivedAtMonotonicMs);
      }
      if (closed) withheld = [];
      pump();
    },
    unsettled: () => entries.size,
  };
}

const GAP_NOTICE_NAMES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap: "messages may be missing",
  stream_recreated: "stream recreated",
};

function gapNoticeFields(notice: ConsumerGapNotice): Readonly<Record<string, string>> {
  return { notice: GAP_NOTICE_NAMES[notice.kind], detail: notice.message };
}

export function gapNoticeText(notice: ConsumerGapNotice): string {
  return envoyNoticeText(gapNoticeFields(notice));
}
