import { topicForms } from "@legion/contracts";
import { z } from "zod";
import { createGapNotices } from "./consumer-gaps";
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
import { InvalidRecordError, WaitingGapSchema } from "./host/records";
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
  readonly id?: string;
  readonly floor?: number;
  readonly stream?: string;
}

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
  gap(notice: ConsumerGapNotice): void | Promise<void> | "stored";
  durableGap?(notice: KeyedGapNotice): Promise<void>;
  isForSubagent?(mail: StoredMail): boolean;
  readonly judgesUnfollowed?: boolean;
  /** A frame that is not a copy of one already taken arrived while the delivery holds (`hold`). */
  withheld?(): void;
  mayBeListed?(mail: StoredMail): boolean;
  log(message: string, error?: unknown): void;
}

export interface ConsumerDeliveryOptions {
  readonly sessionID: string;
  readonly host: ConsumerDeliveryHost;
  readonly publish: (reply: string, body: ReplyBody) => void;
  readonly ledger: Pick<DeliveryLedger, "delivered" | "liveFailed">;
  readonly persist: (snapshot: ConsumerDeliverySnapshot) => boolean | Promise<void>;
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
  gap_floor: z.number().int().nonnegative().optional(),
  gap_pending: z.boolean().optional(),
  waiting_gap: z.union([z.undefined(), z.lazy(() => WaitingGapSchema)]).optional(),
  gap_notice_id: z.string().optional(),
  gap_keys: z.array(z.string()).optional(),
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
  gapDisplayed(): void;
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
  let savedResume: ResumePoint | undefined;
  let replacementPending = false;
  let closed = false;
  let persisted = JSON.stringify({ follows: {} } satisfies ConsumerDeliverySnapshot);
  const entries = new Map<string, Entry>();
  const troubled = new Map<string, { failures: number; givenUp: boolean }>();
  const queue: Entry[] = [];
  let blocking: Entry | undefined;
  let pumping = false;
  let episode: RefusalEpisode | undefined;
  let holding = false;
  let savingGap = false;
  let retryGapSave = false;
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
  const gaps = createGapNotices(host, (force) => persist(force), safely, log);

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
    const initial = streamID === undefined;
    savedResume = written !== undefined ? resumePoint() : savedResume;
    streamID = id;
    retryGapSave = false;
    held = new Map();
    written = undefined;
    gaps.switched(id, initial);
    troubled.clear();
  };

  const tellReplacedResume = (id: string) => {
    const asked = resumePoint() ?? registeredResume;
    if (asked === undefined || asked.stream_id === id) return;
    registeredResume = undefined;
    replacementPending = gaps.streamRecreated();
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
    if ((holding || savingGap) && !closed && message.headers?.get(RelayHeader.probe) !== "1") {
      withhold(message, receivedAtMonotonicMs);
      return;
    }
    takeNow(message, receivedAtMonotonicMs);
  };

  const takeNow = (message: RelayMessage, receivedAtMonotonicMs: number) => {
    gaps.startFrame();
    take(message, receivedAtMonotonicMs);
    if (gaps.stored()) safely("gap notice save", () => persist());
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

  const refuseBatch = (frame: RelayFrame) => {
    const remember = (refused: RelayFrame) => {
      if (refused.streamID !== streamID || held.has(refused.streamSeq)) return;
      const subject = inboundInterestSubject(refused.data, refused.subject);
      if (subject !== undefined) {
        held.set(refused.streamSeq, {
          subject,
          storedAt: refused.storedAt,
          storedAtMs: refused.storedAtMs,
        });
      }
    };
    const waiting = withheld;
    withheld = [];
    if (frame.streamID === streamID) {
      retryGapSave = true;
      remember(frame);
      for (const { message } of waiting) {
        const decoded = decodeRelayFrame(message);
        if (!("error" in decoded)) remember(decoded.frame);
      }
    }
    send(frame.reply, "nak");
    for (const { message } of waiting) {
      if (message.reply) send(message.reply, "nak");
    }
  };

  const drain = () => {
    while (!closed && !holding && !savingGap && withheld.length > 0) {
      const next = withheld.shift();
      if (next) takeNow(next.message, next.receivedAtMonotonicMs);
    }
    if (!closed && !holding && !savingGap) pump();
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
    const needsSave =
      gaps.beforeSwitch(frame) && (streamID === undefined || streamID === frame.streamID);
    if (frame.streamID !== streamID) {
      if (streamID !== undefined && (written !== undefined || held.size > 0)) {
        replacementPending = gaps.streamRecreated();
      } else if (streamID === undefined) {
        tellReplacedResume(frame.streamID);
      }
      switchStream(frame.streamID);
    }
    gaps.afterSwitch(frame);
    if (needsSave || retryGapSave) {
      const saved = persist(true);
      if (saved === false) return refuseBatch(frame);
      if (saved !== true) {
        savingGap = true;
        void saved.then((ok) => {
          savingGap = false;
          if (closed) return;
          try {
            if (!ok || streamID !== frame.streamID) refuseBatch(frame);
            else {
              retryGapSave = false;
              accept(frame, receivedAtMonotonicMs, false);
            }
          } finally {
            drain();
          }
        });
        return;
      }
      retryGapSave = false;
    }
    accept(frame, receivedAtMonotonicMs, gaps.stored());
  };

  const accept = (frame: RelayFrame, receivedAtMonotonicMs: number, persistAfterDone: boolean) => {
    const proof = frame.firstHandlingReply;
    const offered =
      proof !== undefined &&
      frame.firstHandlingEpoch?.startsWith(receiver) === true &&
      ownsSubject(frame.subject) &&
      matchingFirstHandlingReply(frame.reply, proof, options.sessionID)
        ? { proof, reply: frame.reply }
        : undefined;
    if (offered === undefined) send(frame.reply, "received");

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
    const isOfFollowedTopic = mail !== undefined && isFollowed({ ...mail, storedAtMs: undefined });
    if (mail !== undefined && !isOfFollowedTopic && host.mayBeListed?.(mail) === true) {
      send(frame.reply, "nak");
      return;
    }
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
      persistAfterDone,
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
    if (held.size > 0) {
      const before = Math.min(...held.keys()) - 1;
      if (!retryGapSave || (written !== undefined && written >= before))
        return { stream_id: streamID, seq: before };
    }
    return written === undefined ? undefined : { stream_id: streamID, seq: written };
  };

  const snapshot = (): ConsumerDeliverySnapshot => {
    const resume =
      savedResume !== undefined && replacementPending && written === undefined
        ? savedResume
        : resumePoint();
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
      ...gaps.snapshot(),
      follows: Object.fromEntries(follows),
      ...(ended.size === 0 ? {} : { ended: Object.fromEntries(ended) }),
      ...(resume === undefined || ended.size === 0 ? {} : { drain: { owed } }),
    };
  };

  const persist = (force = false): boolean | Promise<boolean> => {
    const current = snapshot();
    const serialized = JSON.stringify(current);
    if (!force && serialized === persisted) return true;
    const failedSave = (error: unknown) => {
      if (persisted === serialized) persisted = "";
      log("resume point save failed", error);
      return false;
    };
    try {
      const saved = options.persist(current);
      if (!saved) return false;
      persisted = serialized;
      return saved === true ? true : saved.then(() => true, failedSave);
    } catch (error) {
      return failedSave(error);
    }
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
      return {
        consumer: true,
        epoch: currentEpoch.id,
        ...(resume === undefined ? {} : { resume }),
        ...gaps.registration(),
      };
    },
    answered(answer) {
      if (closed) return;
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
      gaps.answered(answer, streamID, asked, floor, (seq) => {
        written = seq;
      });
      void persist();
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
      void persist();
    },
    adoptFollows(topics, sinceMs = 0) {
      for (const topic of topics) {
        if (!ownsSubject(topic) && !follows.has(topic)) follows.set(topic, sinceMs);
      }
      void persist();
    },
    dateFollow(topic, sinceMs) {
      const followedAt = follows.get(topic);
      if (followedAt !== undefined) follows.set(topic, Math.min(followedAt, sinceMs));
      void persist();
    },
    endFollowsAt(topics, atMs) {
      for (const topic of topics) {
        if (follows.has(topic) && !ended.has(topic)) ended.set(topic, atMs);
      }
      void persist();
    },
    resumeFollows(topics) {
      for (const topic of topics) ended.delete(topic);
      void persist();
    },
    unfollow(topics) {
      for (const topic of topics) {
        follows.delete(topic);
        ended.delete(topic);
      }
      letGoOfUnfollowed();
      void persist();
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
      retryGapSave = false;
      held = new Map();
      if (streamID !== undefined) {
        for (const { seq, subject, stored_at } of restored.drain?.owed ?? []) {
          const frame = { subject, storedAt: stored_at, storedAtMs: rfc3339Millis(stored_at) };
          if (reachedThrough(ended.keys(), frame)) held.set(seq, frame);
        }
      }
      written = restored.resume?.seq;
      savedResume = undefined;
      replacementPending = false;
      gaps.restore(restored);
      persisted = JSON.stringify(snapshot());
    },
    gapDisplayed: gaps.gapDisplayed,
    close(refusal = "switch") {
      closed = true;
      withheld = [];
      gaps.close();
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
      drain();
    },
    unsettled: () => entries.size + (savingGap && !closed ? 1 : 0),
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
