import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  dedupeKeyNamesItsEvent,
  legacyTwin,
  normalizeSubscriptionTopic,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { encode } from "@toon-format/toon";
import { z } from "zod";
import {
  type DedupeIdentity,
  type InboundEnvelope,
  inboundTimestamp,
  senderLabel,
} from "./delivery";
import { subscriptionRemovedTopics } from "./dispatch-subscribe";
import { messageFor } from "./errors";
import { rememberedTopics } from "./stream-topics";

export const DELIVERY_LEDGER_TTL_MS = DELIVERY_DUPLICATE_WINDOW_MS;

export const DELIVERY_LEDGER_LIMIT = 20_000;

export const LedgerEntrySchema = z.object({
  event_id: z.string().min(1).optional(),
  dedupe_key: z.string().min(1).optional(),
  at: z.number(),
});

export type LedgerEntry = z.infer<typeof LedgerEntrySchema>;

export const LedgerStateSchema = z.object({
  topics: z.array(z.string()).default([]),
  unfollowed: z.array(z.string()).optional(),
  unreleasedShortKeys: z.array(z.string()).optional(),
  refusedRemovals: z.array(z.string()).optional(),
});

export type LedgerState = z.infer<typeof LedgerStateSchema>;

const removalInterest = (topic: string): string => {
  const normalized = normalizeSubscriptionTopic(topic);
  return legacyTwin(normalized) ?? normalized;
};

export function releasedOnResume(
  entry: readonly string[],
  state: LedgerState | undefined,
  followedNow: Iterable<string> = []
): string[] {
  if (state?.unfollowed === undefined) return [];
  const unfollowed = new Set(state.unfollowed.map(removalInterest));
  const followed = new Set([...state.topics, ...followedNow].map(normalizeSubscriptionTopic));
  const refused = new Set(state.refusedRemovals?.map(removalInterest));
  return [...new Set(rememberedTopics(entry).map(normalizeSubscriptionTopic))].filter(
    (topic) =>
      unfollowed.has(removalInterest(topic)) &&
      !followed.has(topic) &&
      !refused.has(removalInterest(topic))
  );
}

export const LedgerSnapshotSchema = /* @__PURE__ */ lazySchema("LedgerSnapshotSchema", () =>
  z.object({
    state: LedgerStateSchema.optional(),
    ledger: z.array(LedgerEntrySchema),
  })
);

export type LedgerSnapshot = z.infer<typeof LedgerSnapshotSchema>;

export type FailureNoticeOutcome = "shown" | "queued";

export type FailureNoticeEnvelope = Pick<
  InboundEnvelope,
  | "event_id"
  | "source"
  | "source_session"
  | "source_event_id"
  | "sender"
  | "dedupe_key"
  | "payload_summary"
  | "issued_at"
  | "topic"
>;

export interface FailureNotice {
  readonly eventId: string;
  readonly sender: string;
  readonly summary: string;
  readonly publishedAt: string;
  readonly error: string;
  readonly readWith: "dispatch read" | "envoy_inbox";
  readonly envelope: FailureNoticeEnvelope;
}

export interface LedgerChange {
  readonly delivered: readonly LedgerEntry[];
  readonly state: LedgerState | undefined;
  snapshot(): LedgerSnapshot;
}

export interface DeliveryLedgerHost {
  sessionID(): string | undefined;
  writeSessionID?(): string | undefined;
  followedSubjects(): readonly string[];
  showFailureNotice(
    sessionID: string,
    notice: FailureNotice
  ): Promise<FailureNoticeOutcome> | Promise<void>;
  failureNoticeFailed(notice: FailureNotice, error: unknown): void;
  log(message: string, error?: unknown): void;
  write(change: LedgerChange): void | Promise<void>;
}

export interface DeliveryLedgerOptions {
  readonly host: DeliveryLedgerHost;
  readonly now?: () => number;
}

export interface DeliveryLedger {
  followedChanged(
    unfollowed?: readonly string[],
    shortKeys?: readonly string[],
    refused?: readonly string[]
  ): Promise<void>;
  owed(topics: readonly string[], shortKeys?: readonly string[]): Promise<boolean>;
  released(
    topics: readonly string[],
    shortKeys?: readonly string[],
    refused?: readonly string[],
    ownedTopics?: readonly string[]
  ): Promise<boolean>;
  state(): LedgerState;
  delivered(frame: DedupeIdentity): boolean;
  recordDelivered(frame: DedupeIdentity): Promise<void>;
  recordDeliveredFor(sessionID: string, frame: DedupeIdentity): Promise<boolean>;
  liveFailed(sessionID: string, envelope: FailureNoticeEnvelope, error: unknown): Promise<boolean>;
  restore(snapshot: LedgerSnapshot): void;
}

interface Ledger {
  has(identity: LedgerIdentity): boolean;
  record(identity: LedgerIdentity): LedgerEntry | undefined;
  restore(entries: readonly LedgerEntry[]): void;
  list(): LedgerEntry[];
}

export interface LedgerIdentity {
  readonly event_id?: string;
  readonly dedupe_key?: string;
}

export function createDeliveryLedger(options: DeliveryLedgerOptions): DeliveryLedger {
  const { host } = options;
  const now = options.now ?? Date.now;
  const ledger = createLedger(now);
  let topics: string[] = [];
  let unfollowed = new Set<string>();
  let unreleasedShortKeys = new Set<string>();
  let unwritten: LedgerEntry[] = [];
  let refusedRemovals = new Set<string>();
  let writtenState: string | undefined;
  let writes: Promise<void> = Promise.resolve();
  let epoch = 0;

  const safely = (what: string, call: () => void) => {
    try {
      call();
    } catch (error) {
      try {
        host.log(`delivery ledger: ${what} failed`, error);
      } catch {}
    }
  };
  const log = (message: string, error?: unknown) => safely("log", () => host.log(message, error));

  const sessionRead = (read: () => string | undefined) => (): string | undefined => {
    try {
      return read();
    } catch {
      return undefined;
    }
  };
  const currentSession = sessionRead(() => host.sessionID());
  const writeSession = sessionRead(() =>
    host.writeSessionID === undefined ? host.sessionID() : host.writeSessionID()
  );
  const bindTo = (
    sessionID: string | undefined,
    read: () => string | undefined
  ): { readonly sessionID: string; readonly alive: () => boolean } | undefined => {
    if (sessionID === undefined || sessionID === "" || read() !== sessionID) return undefined;
    const bound = epoch;
    return { sessionID, alive: () => bound === epoch && read() === sessionID };
  };
  const bind = () => bindTo(currentSession(), currentSession);

  const currentState = (): LedgerState => ({
    topics: [...topics].sort(),
    ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed].sort() }),
    ...(unreleasedShortKeys.size === 0
      ? {}
      : { unreleasedShortKeys: [...unreleasedShortKeys].sort() }),
    ...(refusedRemovals.size === 0 ? {} : { refusedRemovals: [...refusedRemovals].sort() }),
  });
  const stateJSON = (): string => JSON.stringify(currentState());

  const record = (identity: LedgerIdentity) => {
    const entry = ledger.record(identity);
    if (entry !== undefined) unwritten.push(entry);
  };

  const flush = (alive: () => boolean): Promise<boolean> => {
    const written = writes.then(async (): Promise<boolean> => {
      if (!alive()) return false;
      const json = stateJSON();
      const delivered = unwritten;
      if (json === writtenState && delivered.length === 0) return true;
      unwritten = [];
      const state = json === writtenState ? undefined : (JSON.parse(json) as LedgerState);
      try {
        await host.write({
          delivered,
          state,
          snapshot: () => ({ state: JSON.parse(json) as LedgerState, ledger: ledger.list() }),
        });
        if (state !== undefined) writtenState = json;
        return true;
      } catch (error) {
        unwritten = [...delivered, ...unwritten];
        log("delivery ledger: could not persist the state; the next write carries it", error);
        return false;
      }
    });
    writes = written.then(() => undefined);
    return written;
  };

  const syncFollowed = (unfollowedNow: readonly string[]) => {
    topics = [...new Set(host.followedSubjects())];
    for (const topic of rememberedTopics(unfollowedNow)) {
      const owed = normalizeSubscriptionTopic(topic);
      unfollowed.add(owed);
      refusedRemovals.delete(removalInterest(owed));
    }
    for (const topic of topics) {
      const followed = normalizeSubscriptionTopic(topic);
      unfollowed.delete(followed);
      refusedRemovals.delete(removalInterest(followed));
    }
  };

  const failureNotice = (envelope: FailureNoticeEnvelope, error: string): FailureNotice => ({
    eventId: envelope.event_id ?? "unknown",
    sender: senderLabel(envelope),
    summary: envelope.payload_summary ?? "unknown",
    publishedAt: inboundTimestamp(envelope.issued_at),
    error,
    readWith: envelope.source === "dispatch" ? "dispatch read" : "envoy_inbox",
    envelope,
  });

  const showFailureNotice = async (
    sessionID: string,
    notice: FailureNotice,
    alive: () => boolean
  ): Promise<boolean> => {
    let queued: boolean;
    try {
      queued = (await host.showFailureNotice(sessionID, notice)) === "queued";
    } catch (error) {
      if (alive()) safely("failure notice warning", () => host.failureNoticeFailed(notice, error));
      return false;
    }
    if (queued || !alive()) return true;
    record(ledgerIdentity(notice.envelope));
    await flush(alive);
    return true;
  };

  return {
    async followedChanged(unfollowedNow = [], shortKeys = [], refused = []) {
      const alive = bind()?.alive;
      if (alive === undefined) return;
      try {
        syncFollowed(unfollowedNow);
        for (const topic of refused) {
          const interest = removalInterest(topic);
          if (![...unfollowed].some((owed) => removalInterest(owed) === interest)) {
            refusedRemovals.add(interest);
          }
        }
        for (const key of shortKeys) unreleasedShortKeys.add(key);
        await flush(alive);
      } catch (error) {
        log("delivery ledger: could not take the followed subjects", error);
      }
    },
    async owed(removed, shortKeys = []) {
      const alive = bind()?.alive;
      if (alive === undefined) return false;
      const owed = new Set(rememberedTopics(removed).map(normalizeSubscriptionTopic));
      topics = topics.filter((topic) => !owed.has(normalizeSubscriptionTopic(topic)));
      for (const topic of owed) {
        unfollowed.add(topic);
        refusedRemovals.delete(removalInterest(topic));
      }
      for (const key of shortKeys) unreleasedShortKeys.add(key);
      return await flush(alive);
    },
    async released(settledTopics, shortKeys = [], refused = [], ownedTopics = []) {
      const alive = bind()?.alive;
      if (alive === undefined) return false;
      for (const topic of settledTopics) {
        const settled = removalInterest(topic);
        for (const owed of unfollowed) {
          if (removalInterest(owed) === settled) unfollowed.delete(owed);
        }
        refusedRemovals.delete(settled);
      }
      for (const topic of refused) refusedRemovals.add(removalInterest(topic));
      for (const key of shortKeys) unreleasedShortKeys.delete(key);
      for (const topic of ownedTopics) {
        const normalized = normalizeSubscriptionTopic(topic);
        if (!topics.includes(normalized)) topics.push(normalized);
      }
      return await flush(alive);
    },
    state: currentState,
    delivered: (frame) => ledger.has(ledgerIdentity(frame)),
    async recordDelivered(frame) {
      const alive = bind()?.alive;
      if (alive === undefined) return;
      record(ledgerIdentity(frame));
      await flush(alive);
    },
    async recordDeliveredFor(sessionID, frame) {
      const alive = bindTo(sessionID, writeSession)?.alive;
      if (alive === undefined) return false;
      record(ledgerIdentity(frame));
      return await flush(alive);
    },
    async liveFailed(sessionID, envelope, error) {
      const alive = bindTo(sessionID, currentSession)?.alive;
      if (alive === undefined) {
        log(
          "delivery ledger: a failed frame was not reported here; the session it names is closed"
        );
        return false;
      }
      try {
        return await showFailureNotice(
          sessionID,
          failureNotice(envelope, messageFor(error)),
          alive
        );
      } catch (thrown) {
        log("delivery ledger: could not report a frame the session was not shown", thrown);
        return false;
      }
    },
    restore(snapshot) {
      epoch += 1;
      ledger.restore(snapshot.ledger);
      topics = [...new Set(snapshot.state?.topics.map(normalizeSubscriptionTopic))];
      unfollowed = new Set(snapshot.state?.unfollowed?.map(normalizeSubscriptionTopic));
      unreleasedShortKeys = new Set(snapshot.state?.unreleasedShortKeys);
      refusedRemovals = new Set(snapshot.state?.refusedRemovals?.map(removalInterest));
      writtenState = snapshot.state === undefined ? undefined : stateJSON();
      unwritten = [];
    },
  };
}

export const STORED_WHILE_AWAY_SUFFIX = "while this session's connection was down.";

export function storedText(content: string, publishedAt: string): string {
  return `${content}\nPublished at ${publishedAt} ${STORED_WHILE_AWAY_SUFFIX}`;
}

export function failureNoticeFields(notice: FailureNotice): Readonly<Record<string, string>> {
  const readWith =
    notice.readWith === "dispatch read"
      ? "Read it with the `dispatch read` command on the issue or ask it concerns."
      : "Read it with the envoy_inbox tool.";
  return {
    notice: "message not shown",
    event_id: notice.eventId,
    from: notice.sender,
    summary: notice.summary,
    published_at: notice.publishedAt,
    error: notice.error,
    detail: `This session could not be shown this message, so it is not coming back on its own. ${readWith}`,
  };
}

export function envoyNoticeText(fields: Readonly<Record<string, string>>): string {
  return encode({ envoy: fields });
}

export interface ReplayedRemovalHost {
  readonly sessionID: string;
  readonly relay: RelayFollowClock | undefined;
  close(topic: string): boolean;
  unregister(topics: readonly string[]): Promise<void> | void;
  followedChanged(closed: readonly string[]): Promise<void>;
}

export interface RelayFollowClock {
  followedBefore(topic: string, storedAtMs: number): boolean;
}

export async function closeReplayedRemoval(
  frame: { readonly data: string; readonly storedAtMs: number },
  host: ReplayedRemovalHost
): Promise<readonly string[]> {
  const closed = (subscriptionRemovedTopics(frame.data, host.sessionID) ?? []).filter(
    (topic) => host.relay?.followedBefore(topic, frame.storedAtMs) !== false && host.close(topic)
  );
  if (closed.length === 0) return closed;
  const unregistering = host.unregister(closed);
  await host.followedChanged(closed);
  await unregistering;
  return closed;
}

export function ledgerIdentity(frame: DedupeIdentity): LedgerIdentity {
  return {
    ...(frame.event_id === undefined || frame.event_id === "" ? {} : { event_id: frame.event_id }),
    ...(frame.dedupe_key === undefined || !dedupeKeyNamesItsEvent(frame)
      ? {}
      : { dedupe_key: frame.dedupe_key }),
  };
}

function createLedger(now: () => number): Ledger {
  let entries = new Set<LedgerEntry>();
  const byEvent = new Map<string, LedgerEntry>();
  const byKey = new Map<string, LedgerEntry>();

  const drop = (entry: LedgerEntry) => {
    entries.delete(entry);
    if (entry.event_id !== undefined && byEvent.get(entry.event_id) === entry) {
      byEvent.delete(entry.event_id);
    }
    if (entry.dedupe_key !== undefined && byKey.get(entry.dedupe_key) === entry) {
      byKey.delete(entry.dedupe_key);
    }
  };
  const add = (entry: LedgerEntry) => {
    if (entries.size >= DELIVERY_LEDGER_LIMIT) {
      const oldest = entries.values().next();
      if (oldest.done !== true) drop(oldest.value);
    }
    entries.add(entry);
    if (entry.event_id !== undefined) byEvent.set(entry.event_id, entry);
    if (entry.dedupe_key !== undefined) byKey.set(entry.dedupe_key, entry);
  };
  const expire = () => {
    const at = now();
    for (const entry of entries) {
      if (at - entry.at < DELIVERY_LEDGER_TTL_MS) break;
      drop(entry);
    }
  };
  const has = (identity: LedgerIdentity) => {
    expire();
    return (
      (identity.event_id !== undefined && byEvent.has(identity.event_id)) ||
      (identity.dedupe_key !== undefined && byKey.has(identity.dedupe_key))
    );
  };

  return {
    has,
    record(identity) {
      if (identity.event_id === undefined && identity.dedupe_key === undefined) return undefined;
      if (has(identity)) return undefined;
      const entry = { ...identity, at: now() };
      add(entry);
      return entry;
    },
    restore(restored) {
      entries = new Set();
      byEvent.clear();
      byKey.clear();
      const at = now();
      const kept = restored
        .filter(
          (entry) =>
            at - entry.at < DELIVERY_LEDGER_TTL_MS &&
            (entry.event_id !== undefined || entry.dedupe_key !== undefined)
        )
        .sort((a, b) => a.at - b.at);
      for (const entry of kept) add({ ...entry });
    },
    list() {
      expire();
      return [...entries];
    },
  };
}
