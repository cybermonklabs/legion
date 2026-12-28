import {
  githubNamedOnlyKind,
  legacyAgentSubject,
  perSessionForm,
  topicForms,
  topicNamesGithubKind,
  underPerSessionFormPrefix,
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

export const DELIVER_SUBJECT_PREFIX = "notifications.envoy.deliver.";

export function deliverSubject(sessionID: string): string {
  return `${DELIVER_SUBJECT_PREFIX}${sessionID}`;
}

export type RelayReply = "received" | "progress" | "done" | "nak";

type FirstHandlingReply = `first:v1:${string}`;

function matchingFirstHandlingReply(
  reply: string,
  proof: string | undefined,
  sessionID: string
): boolean {
  if (proof === undefined) return false;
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

export const RELAY_PROGRESS_INTERVAL_MS = 20_000;

export const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

const RELAY_ATTEMPTS_BEFORE_FAILED = 3;

export interface ConsumerEpoch {
  readonly id: string;
  readonly startedAt: number;
}

export interface ConsumerGapNotice {
  readonly kind: "retention_gap" | "stream_recreated";
  readonly message: string;
  readonly eventId?: string;
}

const GAP_MESSAGES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap:
    "The notification stream no longer holds some messages published to this session while it was away: messages older than 72 hours may be missing.",
  stream_recreated:
    "Envoy's notification stream was recreated, so messages published to this session before that may be lost.",
};

export interface ConsumerFrame extends RelayFrame {
  readonly receivedAtMonotonicMs: number;
  readonly late: boolean;
  done(): void;
  nak(refusal?: RefusalClass): void;
  release(): void;
  claimFirstHandling?(): FirstHandling | undefined;
}

export interface ConsumerDeliveryHost {
  deliver(frame: ConsumerFrame): void | Promise<void>;
  gap(notice: ConsumerGapNotice): void | Promise<void>;
  log(message: string, error?: unknown): void;
}

export interface ConsumerDeliveryOptions {
  readonly sessionID: string;
  readonly host: ConsumerDeliveryHost;
  readonly publish: (
    reply: string,
    body: RelayReply | RefusedReply | RefusalSummary | FirstHandlingReply
  ) => void;
  readonly ledger: Pick<DeliveryLedger, "delivered" | "liveFailed">;
  readonly persist: (snapshot: ConsumerDeliverySnapshot) => boolean;
  readonly now?: () => number;
  readonly monotonic?: () => number;
  readonly every?: (ms: number, callback: () => void) => () => void;
  readonly render?: typeof renderInbound;
}

export const ConsumerDeliverySnapshotSchema = z.object({
  resume: z
    .object({ stream_id: z.string().min(1), seq: z.number().int().nonnegative() })
    .optional(),
  gap_floor: z.number().int().nonnegative().optional(),
  gap_pending: z.boolean().optional(),
  follows: z.record(z.string(), z.number()).default({}),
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
  unfollow(topics: Iterable<string>): void;
  persist(): void;
  resumePoint(): ResumePoint | undefined;
  snapshot(): ConsumerDeliverySnapshot;
  restore(snapshot: ConsumerDeliverySnapshot): void;
  gapDisplayed(): void;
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
  readonly identity: DedupeIdentity | undefined;
  readonly late: boolean;
  readonly replies: string[];
  readonly key: string;
  firstPending: string | undefined;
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
  const ownSubject = legacyAgentSubject(sessionID);
  const ownsSubject = (subject: string): boolean =>
    topicForms(subject).includes(ownSubject) || perSessionForm(subject)?.session === sessionID;

  const receiver = `receipt-v1-${crypto.randomUUID()}.`;
  let currentEpoch: ConsumerEpoch = { id: receiver + crypto.randomUUID(), startedAt: now() };
  let follows = new Map<string, number>();
  let streamID: string | undefined;
  let held = new Map<number, string>();
  let written: number | undefined;
  let registeredResume: ResumePoint | undefined;
  let gapTold = false;
  let replacedTold = false;
  let gapFloor: number | undefined;
  let pendingFloor: number | undefined;
  let gapGeneration = 0;
  let gapPending = false;
  let gapRestored = false;
  let closed = false;
  let persisted = JSON.stringify({ follows: {} } satisfies ConsumerDeliverySnapshot);
  const entries = new Map<string, Entry>();
  const troubled = new Map<string, { failures: number; givenUp: boolean }>();
  const queue: Entry[] = [];
  let blocking: Entry | undefined;
  let pumping = false;
  let episode: RefusalEpisode | undefined;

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
  const send = (
    reply: string,
    body: RelayReply | RefusedReply | RefusalSummary | FirstHandlingReply
  ) =>
    safely(body.startsWith("first:v1:") ? "first handling reply" : `reply ${body}`, () =>
      options.publish(reply, body)
    );
  type GapAcceptance = "accepted" | "pending" | "rejected";
  const tellGap = (
    kind: ConsumerGapNotice["kind"],
    onAccepted?: () => void,
    onRejected?: () => void,
    eventId?: string,
  ): GapAcceptance => {
    if (kind === "stream_recreated") replacedTold = true;
    try {
      const result = host.gap({ kind, message: GAP_MESSAGES[kind], eventId });
      if (result instanceof Promise) {
        result.then(
          () => onAccepted?.(),
          (error) => {
            try {
              host.log("consumer delivery: async gap display failed", error);
            } catch {}
            onRejected?.();
          }
        );
        return "pending";
      }
      return "accepted";
    } catch (error) {
      try {
        host.log("consumer delivery: gap notice failed", error);
      } catch {}
      return "rejected";
    }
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
    pendingFloor = undefined;
    ++gapGeneration;
    troubled.clear();
  };

  const tellReplacedResume = (id: string) => {
    const asked = resumePoint() ?? registeredResume;
    if (asked === undefined || asked.stream_id === id) return;
    registeredResume = undefined;
    tellGap("stream_recreated");
  };

  const followedAt = (subject: string): number | undefined => {
    if (ownsSubject(subject)) return Number.NEGATIVE_INFINITY;
    if (underPerSessionFormPrefix(subject)) return undefined;
    const forms = topicForms(subject);
    const namedOnly = forms.map(githubNamedOnlyKind).find((kind) => kind !== undefined);
    let earliest: number | undefined;
    for (const [topic, at] of follows) {
      if (!reaches(topic, forms, namedOnly)) continue;
      if (earliest === undefined || at < earliest) earliest = at;
    }
    return earliest;
  };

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

  const placed = (entry: Entry) => {
    if (entry.settled || entry.placed) return;
    entry.placed = true;
    if (entry.firstPending !== undefined) {
      send(entry.firstPending, "received");
      entry.firstPending = undefined;
    }
    endEpisode("taken", entry.replies);
  };

  const release = (entry: Entry) => {
    if (blocking !== entry) return;
    blocking = undefined;
    pump();
  };

  const alreadyWritten = (identity: DedupeIdentity | undefined): boolean =>
    identity !== undefined && ledger.delivered(identity);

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
    const proof = entry.frame.firstHandlingReply;
    if (entry.firstPending !== undefined && proof !== undefined) {
      handle.claimFirstHandling = () => {
        const reply = entry.firstPending;
        if (entry.settled || reply === undefined) {
          return undefined;
        }
        entry.firstPending = undefined;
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
      while (blocking === undefined && !closed) {
        const entry = queue.shift();
        if (entry === undefined) return;
        if (entry.settled) continue;
        if (alreadyWritten(entry.identity)) {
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
    if (message.headers?.get(RelayHeader.probe) === "1") {
      if (message.reply !== undefined && message.reply !== "") send(message.reply, "done");
      return;
    }
    const receivedAtMonotonicMs = performance.now();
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
    const firstHandling =
      frame.firstHandlingEpoch?.startsWith(receiver) === true &&
      ownsSubject(frame.subject) &&
      matchingFirstHandlingReply(frame.reply, frame.firstHandlingReply, options.sessionID);
    if (!firstHandling) send(frame.reply, "received");

    if (frame.gap && !gapTold) tellGap("retention_gap");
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
        first.firstPending !== undefined &&
        firstHandling &&
        first.frame.firstHandlingEpoch === frame.firstHandlingEpoch &&
        first.frame.firstHandlingReply === frame.firstHandlingReply &&
        first.frame.storedAt === frame.storedAt &&
        first.frame.subject === frame.subject &&
        first.frame.data === frame.data
      ) {
        if (!first.replies.includes(frame.reply)) {
          first.firstPending = frame.reply;
          first.replies.push(frame.reply);
        }
        return;
      }
      if (firstHandling) send(frame.reply, "received");
      first.replies.push(frame.reply);
      return;
    }

    const firstPending =
      firstHandling &&
      held.get(frame.streamSeq) !== frame.storedAt &&
      !troubled.has(key) &&
      (written === undefined || frame.streamSeq > written)
        ? frame.reply
        : undefined;
    if (firstHandling && firstPending === undefined) send(frame.reply, "received");
    const since = followedAt(frame.subject);
    const unfollowed = since === undefined || frame.storedAtMs < since - FOLLOW_CLOCK_ALLOWANCE_MS;
    const identity = unfollowed ? undefined : parseIdentity(frame.data);
    if (unfollowed || alreadyWritten(identity)) {
      send(frame.reply, "done");
      held.delete(frame.streamSeq);
      written = Math.max(written ?? 0, frame.streamSeq);
      return;
    }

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
      firstPending,
      stopProgress: () => undefined,
      settled: false,
      placed: false,
    };
    entry.stopProgress = repeat(RELAY_PROGRESS_INTERVAL_MS, () => {
      if (entry.settled) return;
      if (entry.firstPending !== undefined) return;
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
    return {
      ...(resume === undefined ? {} : { resume }),
      ...(gapFloor === undefined ? {} : { gap_floor: gapFloor }),
      ...(gapPending ? { gap_pending: true } : {}),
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
      currentEpoch = { id: receiver + crypto.randomUUID(), startedAt: now() };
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
      const asked = registeredResume;
      if (answer.stream_id !== "" && answer.stream_id !== streamID) {
        tellReplacedResume(answer.stream_id);
        switchStream(answer.stream_id);
      }
      const floor = (answer.consumer_start ?? 0) - 1;
      if (answer.stream_id === streamID && floor > (written ?? -1)) written = floor;
      if (answer.gap) {
        const sameStream = asked !== undefined && asked.stream_id === streamID;
        const settledFloor = gapFloor !== undefined ? gapFloor : -1;
        const inflight = pendingFloor !== undefined ? pendingFloor : -1;
        const highest = Math.max(settledFloor, inflight);
        const repeated = sameStream && highest >= 0 && floor >= 0 && floor <= highest;
        if (sameStream && floor >= 0 && asked.seq > floor) {
          written = floor;
        }
        if (!replacedTold && !repeated) {
          const canSetFloor = sameStream && floor >= 0;
          const epoch = ++gapGeneration;
          if (canSetFloor) pendingFloor = floor;
          gapRestored = false;
          const gapEventId = sameStream && streamID !== undefined
            ? `retention-gap:${streamID}:${floor}`
            : undefined;
          const acceptance = tellGap(
            "retention_gap",
            () => {
              if (gapGeneration === epoch) {
                if (canSetFloor) {
                  gapFloor = floor;
                  pendingFloor = undefined;
                }
                gapPending = false;
                persist();
              }
            },
            () => {
              if (gapGeneration === epoch) {
                pendingFloor = undefined;
                persist();
              }
            },
            gapEventId,
          );
          if (acceptance === "accepted") {
            if (canSetFloor) {
              gapFloor = floor;
              pendingFloor = undefined;
            }
            gapPending = false;
          } else if (acceptance === "pending") {
            gapPending = true;
            persist();
          } else if (acceptance === "rejected") {
            pendingFloor = undefined;
          }
        } else if (!replacedTold && repeated && gapRestored) {
          const epoch = ++gapGeneration;
          const retellEventId = streamID !== undefined
            ? `retention-gap:${streamID}:${floor}`
            : undefined;
          const retell = tellGap(
            "retention_gap",
            () => {
              if (gapGeneration === epoch) {
                gapPending = false;
                gapRestored = false;
                persist();
              }
            },
            undefined,
            retellEventId,
          );
          if (retell === "accepted") {
            gapPending = false;
            persist();
          }
          gapRestored = false;
        }
        gapTold = true;
      } else {
        ++gapGeneration;
        gapFloor = undefined;
        pendingFloor = undefined;
        gapPending = false;
        gapRestored = false;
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
      gapFloor = restored.gap_floor;
      gapPending = restored.gap_pending ?? false;
      gapRestored = gapPending;
      pendingFloor = undefined;
      ++gapGeneration;
      persisted = JSON.stringify(snapshot());
    },
    gapDisplayed() {
      if (gapPending) {
        gapPending = false;
        persist();
      }
    },
    close(refusal = "switch") {
      closed = true;
      ++gapGeneration;
      gapPending = false;
      gapRestored = false;
      pendingFloor = undefined;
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
