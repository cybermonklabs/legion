import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  dedupeKeyNamesItsEvent,
  normalizeSubscriptionTopic,
} from "@legion/contracts";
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

/**
 * How long the ledger remembers a frame, from when it recorded it. The stream keeps a message no
 * longer (`DELIVERY_DUPLICATE_WINDOW_MS` is its retention), so a frame the ledger has forgotten
 * can no longer come back from the session's consumer. A restore never refreshes an entry's time.
 */
export const DELIVERY_LEDGER_TTL_MS = DELIVERY_DUPLICATE_WINDOW_MS;

/**
 * The most frames the ledger holds; past it the oldest is forgotten first. This is the documented
 * limit of the once-only promise: a session shown more frames than this inside 72 hours can be
 * shown the oldest of them again by a redelivery. It also bounds what a host persists.
 */
export const DELIVERY_LEDGER_LIMIT = 20_000;

/**
 * One frame the session finished with: shown, answered with a correlated reply, or reported in a
 * failure notice. It is the frame's `event_id`, and its `dedupe_key` only when that key names its
 * event (`dedupeKeyNamesItsEvent`), so a re-send of it under a new event id is recognised too.
 */
export const LedgerEntrySchema = z.object({
  event_id: z.string().min(1).optional(),
  dedupe_key: z.string().min(1).optional(),
  at: z.number(),
});

export type LedgerEntry = z.infer<typeof LedgerEntrySchema>;

/**
 * What the ledger persists beside its entries: the topics the session follows, and the topics the
 * person unfollowed whose release the listener has not yet confirmed. Every topic the host
 * follows is listed, so a host can rebuild what it followed from the newest state alone after the
 * listener reaped its interests (`rememberedTopics`). A state an earlier build wrote held cursors
 * instead and no topic list; it parses as no topics, and the listener's registry is then the one
 * source of what to follow again.
 *
 * `unfollowed` lists each topic the person unfollowed (`envoy_unsubscribe`, a
 * `subscription.removed` frame; `DeliveryLedger.followedChanged`). A record lasts until the
 * listener releases the topic (`DeliveryLedger.released`) or the session follows it again, and it
 * is what a resume releases the topic on (`releasedOnResume`). The field is optional and written
 * only when it holds a record: a client of an earlier release reads this state as it always did
 * and ignores the field, and a state such a client wrote has none.
 *
 * `unreleasedShortKeys` records exact registry keys, not unfollows of their canonical names.
 * A canonical follow may coexist with an outstanding removal of its raw key.
 */
export const LedgerStateSchema = z.object({
  topics: z.array(z.string()).default([]),
  unfollowed: z.array(z.string()).optional(),
  unreleasedShortKeys: z.array(z.string()).optional(),
});

export type LedgerState = z.infer<typeof LedgerStateSchema>;

/**
 * The topics of the listener's entry (`entry`) that a resume releases at the listener and does
 * not follow again, by a ledger state: the newest one a host persisted, or the one a live ledger
 * holds (`DeliveryLedger.state`). Both clients resume by this rule: pi-envoy's
 * `recoverRegisteredInterests`, on a resume in a new process or a switch back to the session, and
 * claude-envoy's first good read of the interests, at start or at the heartbeat after a failed
 * read.
 *
 * A topic is released only on evidence that the person unfollowed it: the state records an
 * unfollow of it (`LedgerState.unfollowed`) after its last follow. A follow takes the record out,
 * so a record is after the last follow while the state does not list the topic as followed and
 * the host does not follow it now (`followedNow`). A topic the state does not name is no evidence,
 * and it is followed again from the entry: a follow whose ledger write failed, a topic the client
 * derived itself (the base `X` it stores for an `X.>` follow), and a topic another process of the
 * session followed are all absent from one process's ledger, and each survives. A state with no
 * record, such as one an earlier release wrote, releases nothing, so the entry wins. An agent
 * subject or a role lane is never released.
 */
export function releasedOnResume(
  entry: readonly string[],
  state: LedgerState | undefined,
  followedNow: Iterable<string> = []
): string[] {
  if (state?.unfollowed === undefined) return [];
  const unfollowed = new Set(state.unfollowed.map(normalizeSubscriptionTopic));
  const followed = new Set([...state.topics, ...followedNow].map(normalizeSubscriptionTopic));
  return [...new Set(rememberedTopics(entry).map(normalizeSubscriptionTopic))].filter(
    (topic) => unfollowed.has(topic) && !followed.has(topic)
  );
}

/**
 * What a host keeps to restore a ledger: the newest state, and the entries. A host that rewrites
 * one file holds exactly this; a host that appends entries keeps them as one entry per record and
 * gathers them back into this shape.
 */
export const LedgerSnapshotSchema = z.object({
  state: LedgerStateSchema.optional(),
  ledger: z.array(LedgerEntrySchema),
});

export type LedgerSnapshot = z.infer<typeof LedgerSnapshotSchema>;

/**
 * What a host's bounded record of a session's ledger left out of the snapshot it restores
 * (`DeliveryLedger.restore`): the entries its bound dropped, which a restore of every entry the
 * host holds may still keep, and the frames it cannot tell are held. A frame they may hold is
 * answered only from every entry (`load`, `DeliveryLedger.delivered`).
 */
export interface LedgerOmissions {
  /** Whether a frame of `identity` may be held by an entry left out that is younger than 72
   *  hours at `now`. */
  mayHold(identity: LedgerIdentity, now: number): boolean;
  /** At most how many of the entries left out are younger than 72 hours at `now`. */
  live(now: number): number;
  /** The snapshot of every entry the host holds for the restored session: what a restore with
   *  nothing left out takes. Rejects when the host cannot read them. */
  load(): Promise<LedgerSnapshot>;
}

/**
 * What `showFailureNotice` resolves: `shown` (or nothing) when the notice is written, `queued`
 * when the host handed it on, claimed the notice's frame in its own dedupe and records it itself
 * once written.
 */
export type FailureNoticeOutcome = "shown" | "queued";

/** The parts of an envelope a failure notice names; a live host's tolerant parse has them. */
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

/**
 * What the host shows in place of a frame it could not show: enough to find the message again,
 * since the frame itself is not coming back. The host renders it.
 */
export interface FailureNotice {
  readonly eventId: string;
  readonly sender: string;
  readonly summary: string;
  /** When it was published (`issued_at`). */
  readonly publishedAt: string;
  readonly error: string;
  /** How the session reads the message itself: `dispatch read` for a Dispatch event. */
  readonly readWith: "dispatch read" | "envoy_inbox";
  readonly envelope: FailureNoticeEnvelope;
}

/**
 * One persistence write. A host that appends entries appends one per `delivered` record and one
 * for `state` when it is present; a host that rewrites a file writes `snapshot()`. `state` is
 * present only when it differs from the last state written or restored.
 */
export interface LedgerChange {
  readonly delivered: readonly LedgerEntry[];
  readonly state: LedgerState | undefined;
  snapshot(): LedgerSnapshot;
}

/**
 * The host side of the ledger. Each callback runs for the session that was current when the
 * ledger started the work that calls it; the ledger re-reads `sessionID()` before each write and
 * drops the work when it changed (`writeSessionID()` for `recordDeliveredFor`).
 */
export interface DeliveryLedgerHost {
  /** The session the host is on now; undefined or empty before it has one. */
  sessionID(): string | undefined;
  /**
   * The session whose record `write` persists to now: a host shutting down still writes it while
   * `sessionID()` already answers none, so no new work starts. `sessionID()` when absent. Only
   * `recordDeliveredFor` reads it.
   */
  writeSessionID?(): string | undefined;
  /** The subjects the session follows: its agent subject and its topics. */
  followedSubjects(): readonly string[];
  /**
   * Shows a failure notice to the session `sessionID`, which is the session the frame it names was
   * relayed to; a throw means it was not shown. A host that resolves `queued` records it later
   * (`FailureNoticeOutcome`); one that resolves nothing showed it.
   *
   * The session is an argument rather than something the host reads for itself because this is the
   * one place the contract leaves the ledger: the ledger has already bound the work to that
   * session, and what it cannot see is where the host puts the card. A host that shows it to
   * whatever conversation it has open would card a person a message that was never theirs and
   * answer that the frame was reported, and no test of the ledger could tell. So a host shows the
   * notice to `sessionID` or throws, and its own test says which it does.
   */
  showFailureNotice(
    sessionID: string,
    notice: FailureNotice
  ): Promise<FailureNoticeOutcome> | Promise<void>;
  /** The notice could not be shown either: the host warns (log and UI). */
  failureNoticeFailed(notice: FailureNotice, error: unknown): void;
  log(message: string, error?: unknown): void;
  /** Persists a change; a throw is logged, and its records go with the next write. */
  write(change: LedgerChange): void | Promise<void>;
}

export interface DeliveryLedgerOptions {
  readonly host: DeliveryLedgerHost;
  readonly now?: () => number;
}

/**
 * What one session was already shown, and the notice that names a frame it could not be shown.
 * Every message reaches the session through its own durable consumer; this is what keeps a
 * redelivery of a frame already written from being shown twice, across a restart too, since the
 * ledger is rebuilt from what the host persisted.
 */
export interface DeliveryLedger {
  /**
   * Takes the host's followed subjects now, so a restart follows them again
   * (`rememberedTopics`), and persists them at once. `unfollowed` names the topics the person
   * unfollowed in this change (`envoy_unsubscribe`, a `subscription.removed`): each is recorded,
   * so a resume releases it when the listener's entry still holds it (`releasedOnResume`, which
   * states when an unfollow holds across a resume). An agent subject or a role lane is never
   * recorded, and a topic the host follows again loses its record.
   * `shortKeys` records exact keys separately; a canonical follow does not cancel their removal.
   */
  followedChanged(unfollowed?: readonly string[], shortKeys?: readonly string[]): Promise<void>;
  /**
   * The listener released `topics`: their unfollow records are done with, and the state the
   * ledger persists next leaves them out. Called after each release that succeeded, so the state
   * holds only the unfollows whose release is still owed. It never rejects.
   * `shortKeys` names exact keys confirmed absent, rather than canonical unfollows.
   */
  released(topics: readonly string[], shortKeys?: readonly string[]): Promise<void>;
  /** The state the ledger holds now: the followed subjects as it last took them, and the
   *  person's unfollows it records (`LedgerState`). */
  state(): LedgerState;
  /**
   * Whether the ledger holds the frame: a repeat of it after a restart is dropped. After a
   * restore that left entries out (`LedgerOmissions`), a frame they may hold is answered by a
   * promise, never `false` at once: the ledger loads every entry the host holds once
   * (`LedgerOmissions.load`), takes them in place of the restored ones while keeping what it
   * recorded since, and answers from them. The promise rejects when that load fails.
   */
  delivered(frame: DedupeIdentity): boolean | Promise<boolean>;
  /**
   * Records a frame the host wrote to the session's record, so no redelivery shows it again. It
   * never rejects: a write that fails is logged, and its record goes with the next write.
   */
  recordDelivered(frame: DedupeIdentity): Promise<void>;
  /**
   * Records a frame for the session `sessionID`, as `recordDelivered` does, while the host may be
   * shutting down: it records only while the host's `writeSessionID()` names `sessionID` and no
   * `restore` has moved the ledger since, and the write goes ahead even once `sessionID()`
   * answers none. The ledger holds the frame from the call on. Answers whether the write that
   * keeps the record reached the host: false says the host had moved by the call's turn in the
   * write queue, or its write failed, so that session's record lost the frame and the loss is the
   * caller's to report. A failed write's record goes with the next write, which keeps it only
   * while that session is still the one written for. It never rejects.
   */
  recordDeliveredFor(sessionID: string, frame: DedupeIdentity): Promise<boolean>;
  /**
   * The host could not show a frame addressed to the session `sessionID`, and the relay has given
   * up on it: shows its failure notice at once, and records it when shown, so the session learns
   * of a message it was never given rather than losing it silently. The notice is the addressed
   * session's: a frame that failed because the host moved on names a session that is no longer
   * open, and nothing is shown or recorded for it then - the conversation the host moved to is
   * told nothing of a message nobody sent it.
   *
   * Answers whether the frame was reported: `true` when the notice was written or the host took
   * it on, `false` when nobody was told - that closed session, a host that refused the notice, or
   * one that moved while the notice was in flight. A caller told `false` must leave the frame on
   * the stream (`nak`) rather than settle it, since nothing else holds a copy of it. It never
   * rejects.
   */
  liveFailed(sessionID: string, envelope: FailureNoticeEnvelope, error: unknown): Promise<boolean>;
  /**
   * Replaces everything the ledger holds with what a host persisted for the session it is on now.
   * Entries recorded 72 hours ago or more are dropped; the state is kept at any age, so a session
   * back after longer still follows its topics. Work in flight for before is dropped. `omitted`
   * is what a host's bounded record left out of `snapshot`.
   */
  restore(snapshot: LedgerSnapshot, omitted?: LedgerOmissions): void;
}

interface Ledger {
  /** Whether it holds the identity, or the omissions of the restore where only they can say. */
  has(identity: LedgerIdentity): boolean | LedgerOmissions;
  record(identity: LedgerIdentity): LedgerEntry | undefined;
  restore(entries: readonly LedgerEntry[], omitted: LedgerOmissions | undefined): void;
  /** Takes `entries`, every entry the host holds, in place of the restored ones, keeping the
   *  entries it recorded since that `entries` does not hold. */
  complete(entries: readonly LedgerEntry[]): void;
  list(): LedgerEntry[];
}

/** What the ledger knows a frame by (`ledgerIdentity`). */
export interface LedgerIdentity {
  readonly event_id?: string;
  readonly dedupe_key?: string;
}

export function createDeliveryLedger(options: DeliveryLedgerOptions): DeliveryLedger {
  const { host } = options;
  const now = options.now ?? Date.now;
  const ledger = createLedger(now);
  // The topics the host follows, as the last sync read them.
  let topics: string[] = [];
  // The person's unfollows whose release the listener has not confirmed
  // (`LedgerState.unfollowed`).
  let unfollowed = new Set<string>();
  let unreleasedShortKeys = new Set<string>();
  // The entries no write has persisted yet, and the state JSON the last write persisted.
  let unwritten: LedgerEntry[] = [];
  let writtenState: string | undefined;
  let writes: Promise<void> = Promise.resolve();
  // Bumped by restore: work started before it belongs to another session's record.
  let epoch = 0;
  // The one load of every entry the host holds that the frames a restore's omissions may hold
  // wait on, for the restore it started under.
  let loading: { readonly epoch: number; readonly loaded: Promise<void> } | undefined;

  const loadWhole = (omitted: LedgerOmissions): Promise<void> => {
    if (loading?.epoch === epoch) return loading.loaded;
    const bound = epoch;
    const loaded = omitted
      .load()
      .then((snapshot) => {
        if (bound === epoch) ledger.complete(snapshot.ledger);
      })
      .finally(() => {
        if (loading?.loaded === loaded) loading = undefined;
      });
    loading = { epoch: bound, loaded };
    return loaded;
  };

  // A restore that moved on while the load ran answers from what it restored, which can need a
  // load of its own.
  const delivered = (frame: DedupeIdentity): boolean | Promise<boolean> => {
    const held = ledger.has(ledgerIdentity(frame));
    if (typeof held === "boolean") return held;
    return loadWhole(held).then(() => delivered(frame));
  };

  const safely = (what: string, call: () => void) => {
    try {
      call();
    } catch (error) {
      try {
        host.log(`delivery ledger: ${what} failed`, error);
      } catch {
        // A host whose log throws has nowhere left to report to.
      }
    }
  };
  const log = (message: string, error?: unknown) => safely("log", () => host.log(message, error));

  // A host whose session read throws has no session to work for, so its work stops as on a switch.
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

  // Topics and records sorted: equal states serialise equally, so a comparison of the text says
  // whether the state changed. A state with no record carries no `unfollowed`, as an earlier
  // release wrote it.
  const currentState = (): LedgerState => ({
    topics: [...topics].sort(),
    ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed].sort() }),
    ...(unreleasedShortKeys.size === 0
      ? {}
      : { unreleasedShortKeys: [...unreleasedShortKeys].sort() }),
  });
  const stateJSON = (): string => JSON.stringify(currentState());

  const record = (identity: LedgerIdentity) => {
    const entry = ledger.record(identity);
    if (entry !== undefined) unwritten.push(entry);
  };

  // Writes run one after another in call order, so a host that rewrites a file never has an older
  // snapshot land after a newer one.
  //
  // Answers whether what was owed when this call's turn came is in the host's hands: false says
  // the session it is bound to had gone by then, or the host's write failed and the records it
  // carried wait for the next write. True says the host took them, or that there was nothing left
  // to write - an earlier queued write carried them, which is the same thing for the caller.
  // `recordDeliveredFor` answers its caller with this, since the queue stands between the record
  // and the write that keeps it.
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

  // A follow after an unfollow takes its record out, so every record the state holds was written
  // after its topic's last follow (`releasedOnResume`).
  const syncFollowed = (unfollowedNow: readonly string[]) => {
    topics = [...new Set(host.followedSubjects())];
    for (const topic of rememberedTopics(unfollowedNow))
      unfollowed.add(normalizeSubscriptionTopic(topic));
    for (const topic of topics) unfollowed.delete(normalizeSubscriptionTopic(topic));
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

  // Answers whether the frame was reported, which is what the relay settles it on
  // (`liveFailed`): `true` once the notice is shown, or queued, which is the host taking it on,
  // and `false` when the host refused it, since nobody was told then and the stream's copy is
  // all that is left of the message.
  //
  // The host can move off this session while the show runs, and the answer and the record part
  // company there. A notice the host showed went to the session it names, so the frame is
  // reported whatever the host does next, and answering `false` for it would hold the frame on
  // the stream and show the session a second notice of the same message on the next delivery.
  // The record is the other half: it is written only while this session is still the one the
  // host writes, so a notice shown as the host moved is reported and not recorded, and a
  // redelivery of that frame would card it again - which is the ordinary at-least-once of a
  // session that has gone, and no worse than the ack the notice earns.
  const showFailureNotice = async (
    sessionID: string,
    notice: FailureNotice,
    alive: () => boolean
  ): Promise<boolean> => {
    let queued: boolean;
    try {
      queued = (await host.showFailureNotice(sessionID, notice)) === "queued";
    } catch (error) {
      // Nobody was told. The warning goes to the person only while this session is the one
      // open: a person reading another conversation is told nothing of a frame that named this
      // one.
      if (alive()) safely("failure notice warning", () => host.failureNoticeFailed(notice, error));
      return false;
    }
    if (queued || !alive()) return true;
    record(ledgerIdentity(notice.envelope));
    await flush(alive);
    return true;
  };

  return {
    async followedChanged(unfollowedNow = [], shortKeys = []) {
      const alive = bind()?.alive;
      if (alive === undefined) return;
      try {
        syncFollowed(unfollowedNow);
        for (const key of shortKeys) unreleasedShortKeys.add(key);
        await flush(alive);
      } catch (error) {
        log("delivery ledger: could not take the followed subjects", error);
      }
    },
    async released(topics, shortKeys = []) {
      const alive = bind()?.alive;
      if (alive === undefined) return;
      for (const topic of topics) unfollowed.delete(normalizeSubscriptionTopic(topic));
      for (const key of shortKeys) unreleasedShortKeys.delete(key);
      await flush(alive);
    },
    state: currentState,
    delivered,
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
      // The write is queued behind the writes before it, and the host can move while it waits:
      // the answer comes from the write itself, so a caller told true knows the record reached
      // that session.
      return await flush(alive);
    },
    async liveFailed(sessionID, envelope, error) {
      // The notice belongs to the session the frame was addressed to, which is often the reason
      // the frame failed: the host moved on, and that session is closed here now. Bound to it,
      // nothing is shown and nothing is recorded, rather than a notice carded in the
      // conversation the host moved to and a record of this frame in its transcript. The line
      // below is what says here that nobody was told of the frame, and the `false` it answers is
      // what keeps the frame on the stream for whoever takes that session next.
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
    restore(snapshot, omitted) {
      epoch += 1;
      ledger.restore(snapshot.ledger, omitted);
      topics = [...new Set(snapshot.state?.topics.map(normalizeSubscriptionTopic))];
      unfollowed = new Set(snapshot.state?.unfollowed?.map(normalizeSubscriptionTopic));
      unreleasedShortKeys = new Set(snapshot.state?.unreleasedShortKeys);
      writtenState = snapshot.state === undefined ? undefined : stateJSON();
      unwritten = [];
    },
  };
}

/** What a frame's text ends with when it was stored while the session was away (`storedText`). */
export const STORED_WHILE_AWAY_SUFFIX = "while this session's connection was down.";

/** A stored frame's text: the rendered frame, then when it was published. */
export function storedText(content: string, publishedAt: string): string {
  return `${content}\nPublished at ${publishedAt} ${STORED_WHILE_AWAY_SUFFIX}`;
}

/** What the notice shown in place of a frame the session could not be shown says, field by field. */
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

/**
 * A notice's text, as each host shows it: its fields (`failureNoticeFields`, `gapNoticeFields`)
 * under `envoy:` in TOON, as every live card is rendered. TOON quotes a value that holds a newline
 * or would read as structure, so a sender-controlled field (`summary`, `from`, `error`) can never
 * start a field of its own inside the block.
 */
export function envoyNoticeText(fields: Readonly<Record<string, string>>): string {
  return encode({ envoy: fields });
}

/** What `closeReplayedRemoval` asks of the host. */
export interface ReplayedRemovalHost {
  /** The session the frame is delivered for: a removal naming another session closes nothing. */
  readonly sessionID: string;
  /**
   * The relay delivering the frame, when it is the one open for `sessionID`; undefined when the
   * host holds none for it, which closes every topic the removal names: with no follow times to
   * read, nothing says the session followed a topic only after the frame was stored.
   */
  readonly relay: RelayFollowClock | undefined;
  /** Stops following `topic`; false when the session did not follow it, so nothing closed. */
  close(topic: string): boolean;
  /**
   * Takes the closed topics out of the listener's registry, as `envoy_unsubscribe` does, with
   * whatever else the host drops them from in the same step; its failure is the host's to report.
   * The helper waits on what it returns.
   */
  unregister(topics: readonly string[]): Promise<void> | void;
  /**
   * The followed subjects changed, and the person unfollowed `closed`, the topics the removal
   * closed: the host tells its ledger (`DeliveryLedger.followedChanged`).
   */
  followedChanged(closed: readonly string[]): Promise<void>;
}

/** What the removal reads from the session's relay (`ConsumerDelivery.followedBefore`). */
export interface RelayFollowClock {
  followedBefore(topic: string, storedAtMs: number): boolean;
}

/**
 * Acts on a `subscription.removed` naming the session, and answers the topics it closed. A topic
 * closes only when the frame was stored after the session started following it
 * (`ConsumerDelivery.followedBefore`), so a removal the stream kept while the session was away
 * never closes a topic followed again since. The closed topics leave the ledger's followed
 * subjects, and the listener's registry too: a resumed session registered them again before this
 * frame arrived, and the registry only ever adds a registered topic. The ledger records them as
 * the person's unfollow, so a resume releases a topic this registry write failed to take out
 * (`releasedOnResume`). The registry write starts first, so a registration the host queues
 * meanwhile cannot advertise them again.
 */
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

/**
 * What the ledger records a frame as: its `event_id`, and its `dedupe_key` only when that key
 * names its event (`LedgerEntrySchema`). A host that marks what it wrote with it can read the
 * frame back from its own record.
 */
export function ledgerIdentity(frame: DedupeIdentity): LedgerIdentity {
  return {
    ...(frame.event_id === undefined || frame.event_id === "" ? {} : { event_id: frame.event_id }),
    ...(frame.dedupe_key === undefined || !dedupeKeyNamesItsEvent(frame)
      ? {}
      : { dedupe_key: frame.dedupe_key }),
  };
}

/** An entry as the host persists it, for telling a recorded entry from one the host read back. */
function entryKey(entry: LedgerEntry): string {
  return JSON.stringify([entry.at, entry.event_id ?? null, entry.dedupe_key ?? null]);
}

function createLedger(now: () => number): Ledger {
  // Insertion order is recording order, so the expired entries and the oldest one the limit drops
  // are always at the front. Each index maps a field to the entry that holds it.
  let entries = new Set<LedgerEntry>();
  const byEvent = new Map<string, LedgerEntry>();
  const byKey = new Map<string, LedgerEntry>();
  // What a bounded restore left out, until every entry the host holds replaces it (`complete`).
  let omitted: LedgerOmissions | undefined;
  // Set once such a ledger forgets an entry for its limit: a restore of every entry would have
  // forgotten other entries in its place, and this one cannot tell which.
  let overflowed = false;
  // The entries `record` made since the restore, which `complete` keeps.
  let recorded = new WeakSet<LedgerEntry>();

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
      if (oldest.done !== true) {
        drop(oldest.value);
        if (omitted !== undefined) overflowed = true;
      }
    }
    entries.add(entry);
    if (entry.event_id !== undefined) byEvent.set(entry.event_id, entry);
    if (entry.dedupe_key !== undefined) byKey.set(entry.dedupe_key, entry);
  };
  const fill = (restored: readonly LedgerEntry[]) => {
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
  };
  const expire = () => {
    const at = now();
    for (const entry of entries) {
      if (at - entry.at < DELIVERY_LEDGER_TTL_MS) break;
      drop(entry);
    }
  };
  // An entry the restore kept is one a restore of every entry keeps too only while those entries
  // stay under the limit together, so past it only every entry can say.
  const has = (identity: LedgerIdentity): boolean | LedgerOmissions => {
    expire();
    const found =
      (identity.event_id !== undefined && byEvent.has(identity.event_id)) ||
      (identity.dedupe_key !== undefined && byKey.has(identity.dedupe_key));
    if (omitted === undefined) return found;
    const at = now();
    if (overflowed) return omitted;
    if (found) return entries.size + omitted.live(at) < DELIVERY_LEDGER_LIMIT ? true : omitted;
    return omitted.mayHold(identity, at) ? omitted : false;
  };

  return {
    has,
    record(identity) {
      if (identity.event_id === undefined && identity.dedupe_key === undefined) return undefined;
      // A frame only the omissions may hold is recorded again rather than wait on a load: a
      // second record of a frame costs nothing, a lost one shows it twice.
      if (has(identity) === true) return undefined;
      const entry = { ...identity, at: now() };
      add(entry);
      recorded.add(entry);
      return entry;
    },
    restore(restored, left) {
      omitted = left;
      overflowed = false;
      recorded = new WeakSet();
      fill(restored);
    },
    complete(whole) {
      const since = [...entries].filter((entry) => recorded.has(entry));
      const stored = new Set(whole.map(entryKey));
      omitted = undefined;
      overflowed = false;
      fill(whole);
      for (const entry of since) if (!stored.has(entryKey(entry))) add(entry);
    },
    list() {
      expire();
      return [...entries];
    },
  };
}
