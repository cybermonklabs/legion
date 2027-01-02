import {
  type ConsumerDeliverySnapshot,
  gapNoticeText,
  type KeyedGapNotice,
} from "../consumer-delivery";
import type { DispatchDelivery } from "../delivery";
import { messageFor } from "../errors";
import { dispatchAnswer } from "./dispatch-answer";
import { type HostRecordsProofOperation, hostRecordsProof } from "./host-records-proof";
import { digestOfWords, type HandledIdentity } from "./identity";
import {
  createDeliveryCoordinator,
  createStoreHold,
  type DeliveryRequest,
  retryPauseMs,
  STORE_RETRY_MS,
  type StoreHold,
} from "./record-delivery";
import {
  type Binding,
  type CompletionPayload,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DeliveryWork,
  type DispatchAnswer,
  type DurableEffect,
  type HostRead,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  hostRecord,
  type ImportedOutcome,
  type RecordView,
  type RowReference,
  type Unavailable,
} from "./records";
import type { RecordsOutage } from "./records-outage";
import { createFollowWriter, type FollowWriter, type Removal } from "./removals";
import { relayPosition, savedFollows } from "./saved-follows";
import { answeredByListener } from "./session-mail-news";

export { provenRecords } from "./host-records-proof";

const ROW_WAIT_FIRST_MS = 25;
const ROW_WAIT_MS = 1_000;
const OUTAGE_LINE_MS = 60_000;
const FIRST_ENTRY = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;

type RuntimeDelivery = Omit<DeliveryRequest<ConfirmedOutcome>, "binding">;

const timesIn = (position: ConsumerDeliverySnapshot): string =>
  JSON.stringify({ ...position, resume: undefined });

const gapIdOf = ({ stream_id, sequence }: KeyedGapNotice["key"]): string =>
  JSON.stringify([stream_id, sequence]);

export const gapEvent = (key: KeyedGapNotice["key"]): string => `gap:${gapIdOf(key)}`;

export const noticeIdentity = (
  sessionId: string,
  eventId: string,
  content: string
): HandledIdentity => ({
  sessionId,
  source: "envoy",
  sessionMail: true,
  sender: "envoy",
  wordsDigest: digestOfWords(content),
  eventId,
});

class RecordsClosedError extends Error {
  override readonly name = "AbortError";

  constructor() {
    super("the session no longer writes the journal of these records");
  }
}

export interface RecordJournal {
  readonly binding: Binding;
  readonly store: ConfirmedHostRecords;
  readonly place: string;
  readonly tellsSaves: boolean;
  isOpen(): boolean;
  open(): Promise<HostRead<RecordView>>;
  effectOf(row: RowReference): Promise<HostRead<DurableEffect>>;
  writeEntry(customType: string, data: object): void;
  savedEntry(customType: string, data: object): Promise<HostRead<unknown>>;
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<HostRead<boolean>>;
  branchMoved(): void;
}

export interface RecordRuntime {
  readonly binding: Binding;
  readonly records: ConfirmedHostRecords;
  readonly hold: StoreHold;
  readonly tellsSaves: boolean;
  open(): Promise<HostRead<RecordView>>;
  waits(answered: Promise<void>): void;
  begin(): Promise<void>;
  view(): Promise<RecordView>;
  save<Kind extends HostRecordKind>(kind: Kind, payload: HostRecordPayloads[Kind]): Promise<void>;
  saveEntry(customType: string, data: object): Promise<void>;
  complete(identity: HandledIdentity, outcome: ConfirmedOutcome): Promise<void>;
  answering(): boolean;
  untilAnswering(): Promise<void>;
  deliver(request: RuntimeDelivery): DeliveryWork<ConfirmedOutcome | ImportedOutcome>;
  takeBack(work: DeliveryWork<unknown>): boolean;
  reach(
    step: HostRecordsProofOperation,
    identity: HandledIdentity,
    row?: RowReference
  ): Promise<void>;
  shown(identity: HandledIdentity): Promise<ConfirmedOutcome | undefined>;
  written(identity: HandledIdentity): Promise<ConfirmedOutcome>;
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<boolean>;
  answered(delivery: DispatchDelivery): DispatchAnswer;
  gap(
    notice: KeyedGapNotice,
    show: (identity: HandledIdentity, content: string) => Promise<ConfirmedOutcome>
  ): Promise<void>;
  readonly saveFollows: FollowWriter["save"];
  followAlways(
    topics: readonly string[],
    named: readonly string[],
    newest: () => ConsumerDeliverySnapshot
  ): Promise<void>;
  readonly claimRemoval: FollowWriter["claim"];
  saveRemoval(removal: Removal): Promise<void>;
  followsAnswered(topics: readonly string[]): Promise<void>;
  savePosition(position: ConsumerDeliverySnapshot): void;
  timesSaving(): Promise<void> | undefined;
  confirmLateRows(): Promise<void>;
  branchMoved(): void;
  close(): void;
}

export interface RecordRuntimeOptions {
  readonly journal: RecordJournal;
  readonly log: (message: string, detail: Readonly<Record<string, unknown>>) => void;
  readonly outage: RecordsOutage;
}

export function createRecordRuntime(options: RecordRuntimeOptions): RecordRuntime {
  const { journal, log } = options;
  const { binding, place, store } = journal;
  const lifetime = new AbortController();
  const { signal } = lifetime;
  let openingNow: Promise<void> | undefined;
  let outage: { readonly reason: string; readonly at: number } | undefined;

  const untilClosed = <T>(work: Promise<T>): Promise<T> => {
    const { promise, resolve, reject } = Promise.withResolvers<T>();
    const stop = (): void => reject(signal.reason);
    if (signal.aborted) stop();
    else signal.addEventListener("abort", stop, { once: true });
    void work.then(resolve, reject).finally(() => signal.removeEventListener("abort", stop));
    return promise;
  };
  const pause = async (ms: number): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const timer = setTimeout(resolve, ms);
    try {
      await untilClosed(promise);
    } finally {
      clearTimeout(timer);
    }
  };
  const waitOut = async (reason: string, tries = 0): Promise<void> => {
    if (!journal.isOpen()) throw new RecordsClosedError();
    const now = Date.now();
    if (outage?.reason !== reason || now - outage.at >= OUTAGE_LINE_MS) {
      outage = { reason, at: now };
      log("envoy: deliveries wait for this session's records", {
        error: reason,
        sessionID: binding.sessionId,
      });
    }
    await pause(retryPauseMs(tries));
  };
  const hold = createStoreHold({
    awaitRetry: waitOut,
    refused: (answer, silentFrom) => options.outage.refused(answer, place, silentFrom),
    answered: () => options.outage.answered(),
  });
  const opening = createStoreHold({
    awaitRetry: (reason) => Promise.reject(new Error(reason)),
    refused: (answer, silentFrom) => options.outage.openRefused(answer, place, silentFrom),
  });
  const settled = <Answer extends { readonly kind: string }>(
    ask: () => Promise<Answer | Unavailable>
  ): Promise<Answer> =>
    openingNow === undefined
      ? hold.ask(ask, (work) => untilClosed(work))
      : openingNow.then(() => hold.ask(ask, (work) => untilClosed(work)));

  const view = async (): Promise<RecordView> => {
    const read = await settled(() => store.read(binding));
    if (read.kind !== "found") throw new Error("the journal lists no entries");
    return read.value;
  };
  const untilAnswering = async (): Promise<void> => {
    while (hold.waiting()) await settled(() => store.read(binding));
  };
  const saveAll = async (batch: readonly HostRecord[]): Promise<void> => {
    await settled<{ readonly kind: string }>(() => store.append(binding, batch));
  };
  const save: RecordRuntime["save"] = (kind, payload) =>
    saveAll([hostRecord<HostRecordKind>(binding, kind, payload, Date.now())]);
  const complete = (identity: HandledIdentity, outcome: ConfirmedOutcome): Promise<void> =>
    save("completion", { identity, confirmation: store.capability, outcome } as CompletionPayload);

  const reach: RecordRuntime["reach"] = async (step, identity, row) => {
    await settled(
      async () =>
        (await hostRecordsProof(step, { binding, identity, row })) ?? { kind: "found" as const }
    );
  };

  const shown = async (identity: HandledIdentity): Promise<ConfirmedOutcome | undefined> => {
    for (;;) {
      const row = await settled(() => store.findRow(binding, identity));
      if (row.kind !== "found") return undefined;
      const listed = await settled(() => journal.effectOf(row.value));
      if (listed.kind === "found") {
        await reach("after-confirmRow", identity, row.value);
        return { kind: "conversation", shown: true, effect: listed.value };
      }
      await pause(STORE_RETRY_MS);
    }
  };

  const awaitRow = async (identity: HandledIdentity): Promise<ConfirmedOutcome> => {
    for (let wait = ROW_WAIT_FIRST_MS; ; wait = Math.min(wait * 2, ROW_WAIT_MS)) {
      const row = await shown(identity);
      if (row !== undefined) return row;
      await pause(wait);
    }
  };

  let begun: Promise<void> | undefined;
  const begin = (): Promise<void> => {
    begun ??= (async () => {
      if ((await view()).initialization !== undefined) return;
      await save("initialization", FIRST_ENTRY);
    })().catch((error: unknown) => {
      begun = undefined;
      throw error;
    });
    return begun;
  };

  const readFromFirstEntry = async (address: Binding): Promise<HostRead<RecordView>> => {
    const read = await store.read(address);
    return read.kind !== "found" || read.value.initialization !== undefined
      ? read
      : { kind: "found", value: { ...read.value, initialization: FIRST_ENTRY } };
  };
  const coordinator = createDeliveryCoordinator({
    records: { ...store, read: readFromFirstEntry },
    awaitRetry: waitOut,
    hold,
  });

  let stateWrites: Promise<void> = Promise.resolve();
  const inOrder = <T>(write: () => Promise<T>): Promise<T> => {
    const run = stateWrites.then(write);
    stateWrites = run.then(
      () => undefined,
      () => undefined
    );
    return run;
  };
  let position: ConsumerDeliverySnapshot | undefined;
  let savedTimes = "";
  let givenTimes = "";
  let timesSaving: Promise<void> | undefined;
  const follows = createFollowWriter({
    binding,
    now: Date.now,
    inOrder,
    saved: async () => savedFollows(await view()).state,
    current: async () => savedFollows(await view()),
    append: (lines) =>
      saveAll(
        lines.map(({ change, askedAt = Date.now() }) =>
          hostRecord(binding, "follow-change", change, askedAt)
        )
      ),
    async appendIf(batch, may) {
      const { kind } = await settled<{ readonly kind: string }>(() =>
        store.appendIf(binding, batch, may)
      );
      return kind !== "refused";
    },
  });

  return {
    binding,
    records: store,
    hold,
    tellsSaves: journal.tellsSaves,
    async open() {
      const done = Promise.withResolvers<void>();
      openingNow = done.promise;
      try {
        const opened = await opening.ask(
          () => journal.open(),
          (work) => untilClosed(work)
        );
        options.outage.answered();
        return opened;
      } catch (error) {
        return { kind: "unavailable", reason: messageFor(error) };
      } finally {
        openingNow = undefined;
        done.resolve();
      }
    },
    waits: options.outage.waits,
    begin,
    view,
    save,
    complete,
    answering: () => !hold.waiting(),
    untilAnswering,
    deliver(request) {
      const closing =
        request.signal === undefined ? signal : AbortSignal.any([signal, request.signal]);
      return coordinator.deliver({ ...request, binding, signal: closing });
    },
    takeBack: (work) => coordinator.takeBack(work),
    reach,
    shown,
    async saveEntry(customType, data) {
      let isWritten = false;
      await settled(async () => {
        if (!journal.isOpen()) throw new RecordsClosedError();
        try {
          if (!isWritten) journal.writeEntry(customType, data);
          isWritten = true;
        } catch (error) {
          return { kind: "unavailable" as const, reason: messageFor(error) };
        }
        return await journal.savedEntry(customType, data);
      });
    },
    written: awaitRow,
    took: journal.took,
    async mayOwnLine(identity) {
      const read = await settled(() => journal.mayOwnLine(identity));
      return read.kind === "found" && read.value;
    },
    answered: (delivery) => dispatchAnswer(binding.sessionId, delivery, Date.now()),
    async gap(notice, show) {
      const gapId = gapIdOf(notice.key);
      if ((await view()).gaps.has(gapId)) return;
      const content = gapNoticeText(notice);
      const eventId = gapEvent(notice.key);
      const identity = noticeIdentity(binding.sessionId, eventId, content);
      const outcome = await coordinator.deliver({
        binding,
        identity,
        signal,
        effect: () => ({
          admitted: Promise.resolve(),
          effect: show(identity, content),
        }),
      }).effect;
      if (outcome.kind !== "conversation" || !("effect" in outcome)) {
        throw new Error("the gap's notice has no saved row");
      }
      await save("gap", { gapId, effect: outcome.effect, detail: notice.message });
    },
    saveFollows: follows.save,
    async followAlways(topics, named, newest) {
      const saved = await follows.followAlways(topics, named);
      if (saved.length === 0) return;
      await inOrder(() => save("relay-position", relayPosition(newest())));
    },
    claimRemoval: follows.claim,
    saveRemoval: (removal) => inOrder(() => save("removal", removal)),
    followsAnswered: (topics) =>
      inOrder(async () => {
        const answered = answeredByListener(await view(), topics);
        if (answered !== undefined) await save("native-session", answered);
      }),
    savePosition(next) {
      position = next;
      const saving: Promise<void> = inOrder(async () => {
        const newest = position;
        if (newest === undefined) return;
        position = undefined;
        const times = timesIn(newest);
        const { consumer, sequence, ...rest } = relayPosition(newest);
        const unchanged = newest.resume !== undefined && times === savedTimes;
        await save("relay-position", { consumer, sequence, ...(unchanged ? {} : rest) });
        savedTimes = times;
      })
        .catch((error: unknown) => {
          if (signal.aborted) return;
          log("envoy: the relay position was not saved", {
            error: messageFor(error),
            sessionID: binding.sessionId,
          });
        })
        .then(() => {
          if (timesSaving === saving) timesSaving = undefined;
        });
      const times = timesIn(next);
      if (times === givenTimes) return;
      givenTimes = times;
      timesSaving = saving;
    },
    timesSaving: () => timesSaving,
    async confirmLateRows() {
      for (const saved of (await view()).completions) {
        if (saved.outcome.kind !== "stop-not-known" || saved.displayEffect !== undefined) continue;
        const late = await shown(saved.identity);
        if (late?.kind !== "conversation" || !("effect" in late)) continue;
        await save("display-confirmed", { completionId: saved.id, effect: late.effect });
      }
    },
    branchMoved: journal.branchMoved,
    close() {
      options.outage.close();
      lifetime.abort(new RecordsClosedError());
    },
  };
}
