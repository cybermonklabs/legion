import {
  AGENT_INPUT_IN_FAMILY,
  parseAgentInputSubject,
  type SessionHandledElsewhere,
  type SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  isPersonsTurn,
  type RenderInboundResult,
  renderInbound,
} from "../delivery";
import type { DispatchClientOptions } from "../dispatch-http";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { HostWord, MailStatus, RoleGiven, RoleName } from "../native/host";
import type { TopicChange } from "../native/session-news";
import { type DispatchAnswerEnd, sendDispatchAnswer } from "./dispatch-answer";
import { isOwnSubject } from "./follows";
import { deliveryTarget, frameIdentity } from "./frame-identity";
import {
  attemptKey,
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  isSameAttempt,
  isSameMessage,
  MAY_BE_A_REPEAT,
  SHOWN_BEFORE_UPDATE_REFUSAL,
} from "./identity";
import { wasTakenBack } from "./legacy-takeover";
import {
  type BeginCommand,
  bound,
  COMMAND_LATE_REPLY,
  COMMAND_START_LIMIT_MS,
  type CompletionFacts,
  createDeliveryCoordinator,
  StartRefusedError,
  type StoreHold,
  savesOnce,
} from "./record-delivery";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type Debt,
  type DeliveryWork,
  type DispatchAnswer,
  type DurableEffect,
  type HostRecordKind,
  type HostRecordPayloads,
  hostRecord,
  type ImportedOutcome,
  InvalidRecordError,
  type OwedPayload,
  projectRecords,
  type RecordView,
  type RowReference,
  type Unavailable,
} from "./records";
import {
  type MissingSince,
  missingSince,
  type NativeSessionPayload,
  type Notice,
  newsOf,
} from "./records-native";
import { savedFollows } from "./saved-follows";
import type { SessionGiven, SessionMailHost, SessionMailOptions } from "./session-mail";
import {
  isToldWithList,
  lostProjectsNotice,
  type NativeStep,
  oldPathNotice,
  savedListOf,
  stepOfNews,
  stepOfWishes,
  topicOrder,
  wholeListStep,
} from "./session-mail-news";
import {
  COMMAND_NOT_RUN,
  changesAnsweredWords,
  changesSilentWords,
  ciEventWords,
  GIVEN_AGAIN,
  gapWords,
  HANDLED_ELSEWHERE,
  LOST_OR_PUT_BACK,
  type Loss,
  lossWords,
  mailSilentWords,
  movingWords,
  PUT_BACK,
  RECORD_LOST,
  roleGapWords,
  roleWords,
  silentWords,
  startOf,
  statusWords,
  unreadableRoleWords,
  unreadableWords,
} from "./session-mail-words";

const PERSON_WAIT_MS = 60_000;
const AGAIN_MS = 5_000;
const ROLE_SILENCE_WAIT_MS = 90_000;

export class NeverShownError extends Error {
  override readonly name = "NeverShownError";
}

class CommandLateError extends Error {
  override readonly name = "CommandLateError";
}

interface HostLine {
  readonly identity: HandledIdentity;
  readonly text: string;
}

export interface HostMessage {
  readonly identity: HandledIdentity;
  readonly rendered: RenderInboundResult;
  readonly subject: string;
  readonly role?: RoleName | undefined;
  readonly isDaemonInstruction: boolean;
  readonly lines: readonly string[];
  readonly startsTurn: boolean;
}

type TakenBack = "taken" | "seen" | "not-known";

export interface Placed<Effect> extends DeliveryWork<Effect> {
  readonly takeBack: () => Promise<TakenBack>;
}

export type Acceptance =
  | { readonly kind: "taken"; readonly delivery: DispatchDelivery }
  | { readonly kind: "card" }
  | { readonly kind: "ended"; readonly outcome: ConfirmedOutcome };

type PersonEnd =
  | { readonly kind: "conversation"; readonly effect: DurableEffect }
  | {
      readonly kind: "answered-side-question" | "answered-command";
      readonly result: DeliveryReplyArgs;
    };

export interface SessionMailHarness {
  show(message: HostMessage): Placed<DurableEffect>;
  note(line: HostLine): Placed<DurableEffect>;
  isCommand(text: string): boolean;
  accept(delivery: DispatchDelivery, signal: AbortSignal): Promise<Acceptance>;
  carryOut(
    message: HostMessage & { readonly delivery: DispatchDelivery },
    begin: BeginCommand
  ): Placed<PersonEnd>;
  findAnswer(
    delivery: DispatchDelivery,
    signal: AbortSignal
  ): Promise<ConfirmedOutcome | undefined>;
  post(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    client: DispatchClientOptions
  ): Promise<void>;
  mayHaveSeen(identity: HandledIdentity): Promise<boolean>;
  wasRead(row: RowReference): Promise<boolean>;
}

export type MailTimes = Pick<MailStatus, "listConfirmedAt" | "nothingMissingAt">;

export interface SessionMailHostSetup {
  readonly binding: Binding;
  readonly records: ConfirmedHostRecords;
  readonly harness: SessionMailHarness;
  readonly hold: StoreHold;
  readonly storeSilentMs: () => number;
  readonly clock: NativeClock;
  readonly log: (line: string) => void;
  readonly newId?: (() => string) | undefined;
  readonly startsFirst: boolean;
  readonly record: "kept" | "gone" | "gone-beside-native-lines";
  readonly handledBefore?: readonly string[] | undefined;
  readonly endedHere?: readonly string[] | undefined;
  readonly mailTimes?: (() => MailTimes) | undefined;
}

interface StoppedMessage {
  readonly delivery: DispatchDelivery;
  readonly end: "not-run" | "not-known";
}

export interface OpenSessionMail {
  readonly host: SessionMailHost;
  readonly options: SessionMailOptions;
  readonly firstList: Promise<void>;
  change(
    wanted: readonly Pick<TopicChange, "topic" | "kind">[],
    handOn: (changes: readonly TopicChange[]) => void
  ): Promise<{ readonly refused: readonly string[] }>;
  tellPath(notice: {
    readonly kind: "unknown" | "unavailable" | "silent" | "recovered";
    readonly text: string;
  }): void;
  releaseRole(role: RoleName): void;
  claimRole(role: RoleName): void;
  stop(): Promise<readonly StoppedMessage[]>;
  close(): Promise<void>;
}

type SilentSide = "path" | "presence" | "mail";

interface RoleSilence {
  readonly role: string;
  readonly since: number;
  isTold: boolean;
  cancel?: () => void;
}

interface Mail {
  readonly id: string;
  readonly storedAt: number;
  readonly digest: string;
  readonly subject: string;
  readonly project: string;
  readonly body: string;
  readonly role?: RoleName;
  readonly isOwnMailbox: boolean;
  readonly from?: string | undefined;
  readonly elsewhere: SessionHandledElsewhere;
  readonly isMarkedRepeat: boolean;
  readonly givenAt?: number | undefined;
}

interface OpenMail {
  readonly mail: Mail;
  readonly identity: HandledIdentity;
  readonly rendered: RenderInboundResult;
  readonly person: DispatchDelivery | undefined;
  readonly recipient: string;
  readonly arrivedAt: number;
  readonly gone: AbortController;
  readonly asking: AbortController;
  readonly signal: AbortSignal;
  mayRun: boolean;
  mayHaveBeenSeen: boolean;
  lines: readonly string[];
  isLeaving: boolean;
  silentAtTake: number;
  asked?: Promise<Acceptance | typeof LATE>;
  work?: SettledWork;
  placed?: Placed<unknown>;
  end?: (outcome: ConfirmedOutcome) => void;
  stopping?: Promise<unknown>;
  stopped?: ConfirmedOutcome;
  isSaved: boolean;
  owed?: OwedAnswer | undefined;
}

type SettledWork = DeliveryWork<ConfirmedOutcome | ImportedOutcome>;
type AnswerDebt = Extract<Debt, { readonly kind: "answer" }>;
type OwedAnswer = OwedPayload & { readonly debt: AnswerDebt };
type AnswerKind = Exclude<PersonEnd["kind"], "conversation">;
interface Held {
  readonly by: "row" | "debt" | "outcome" | undefined;
  readonly current: RecordView;
  readonly owed?: OwedAnswer | undefined;
  readonly isUnfinished?: boolean;
}
interface Standing extends Omit<Held, "by"> {
  readonly by: Held["by"] | "name";
  readonly mayHaveBeenSeen: boolean;
}
interface SavedAnswer {
  readonly promise: Promise<undefined>;
  readonly resolve: (value: undefined) => void;
}

type MessageGiven = Extract<RoleGiven | SessionGiven, { readonly kind: "copy" | "message" }>;
type NewsGiven = Exclude<RoleGiven | SessionGiven, MessageGiven>;
type NewsWord = Parameters<NewsGiven["answer"]>[0];
type NewRecord = {
  [Kind in HostRecordKind]: {
    readonly kind: Kind;
    readonly payload: HostRecordPayloads[Kind];
  };
}[HostRecordKind];
type GapGiven = Extract<NewsGiven, { readonly kind: "gap" }>;

interface Gap extends Loss {
  readonly given: GapGiven;
  readonly gapId: string;
  readonly lineId: string;
  readonly admit: () => void;
}

interface Placing {
  readonly withdrawn: AbortController;
  placed?: Placed<DurableEffect>;
}

interface GapLine {
  readonly gaps: [Gap, ...Gap[]];
  placing: Placing | undefined;
  saved: Promise<void>;
}

const LATE = { kind: "late" } as const;
const INVALID_DELIVERY = "Invalid Dispatch targeted delivery frame";
const CLOSED = "the session's mail host is closed";
const STOPPED = "a person stopped the session before the agent had this message";
const WITHDRAWN: ConfirmedOutcome = { kind: "withdrawn", shown: false, reason: STOPPED };
const BEFORE_START = "before this start";
const REFUSED = "refused";
const REFUSED_OVER = "refused-over";
const LINE_DIGEST = digestOfWords("a line of the host");
const NOT_SENT: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, command_outcome: "not_sent" };
const NOT_IN_TIME: DeliveryReplyArgs = { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" };
const NOT_RUN_NOW: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, followUp: true };

const isAnswerOwed = (owed: OwedPayload): owed is OwedAnswer => owed.debt.kind === "answer";

const stopNotKnown = (answer: DispatchAnswer): ConfirmedOutcome => ({
  kind: "stop-not-known",
  shown: false,
  answer,
});

const owedAnswer = ({ owed }: RecordView, identity: HandledIdentity): OwedAnswer | undefined =>
  owed.filter(isAnswerOwed).find(({ identity: held }) => isSameMessage(held, identity));

const roleKey = ({ role, project }: RoleName): string => JSON.stringify([project, role]);
const rowOf = (role: RoleName | undefined): string | undefined => role && roleKey(role);

function sharedNews(given: GapGiven): string | undefined {
  if ("role" in given) return `role:${roleKey(given.role)}`;
  const { kind, session, mailbox_id } = given.gap;
  return kind === "lost" ? JSON.stringify([session, mailbox_id]) : undefined;
}

function bodyOf(given: MessageGiven): string {
  if (given.kind === "copy" || given.ciWithoutText === undefined) return given.mail.body;
  const { payload, ...reference } = given.envelope;
  // The source of the event itself: a later program can get it with its text, and the record has to know it again.
  const source = "github";
  return JSON.stringify({
    ...reference,
    source,
    payload_summary: ciEventWords(given.ciWithoutText),
  });
}

function mailOf(given: MessageGiven): Mail {
  const { mail } = given;
  const copy = {
    storedAt: mail.first_at,
    digest: mail.publication_digest,
    subject: mail.origin_subject,
    project: mail.origin_project,
    body: bodyOf(given),
  };
  return given.kind === "copy"
    ? {
        ...copy,
        id: given.mail.copy,
        role: given.role,
        isOwnMailbox: false,
        elsewhere: "no",
        isMarkedRepeat: given.mail.repeat,
      }
    : {
        ...copy,
        id: given.mail.message_id,
        isOwnMailbox: given.from === undefined,
        from: given.from,
        elsewhere: given.mail.handled_elsewhere ?? "no",
        isMarkedRepeat: false,
        givenAt: given.givenAgain === true ? given.givenAt : undefined,
      };
}

const inConversation = (effect: DurableEffect): ConfirmedOutcome => ({
  kind: "conversation",
  shown: true,
  effect,
});

const refusedFor = (reason: string): ConfirmedOutcome => ({
  kind: "refused",
  shown: false,
  reason,
  refusal: { kind: "host_refused" },
});

function effectOf(outcome: ConfirmedOutcome | ImportedOutcome): DurableEffect {
  if (outcome.kind !== "conversation") throw new Error("the host's line has no saved row");
  return outcome.effect;
}

function shownAs<Effect>(
  placed: Placed<Effect>,
  outcomeOf: (effect: Effect) => ConfirmedOutcome | Promise<ConfirmedOutcome>
): Placed<ConfirmedOutcome> {
  return {
    admitted: placed.admitted,
    effect: placed.effect.then(outcomeOf),
    takeBack: () => placed.takeBack(),
  };
}

function atOnce(outcome: ConfirmedOutcome | Promise<ConfirmedOutcome>): Placed<ConfirmedOutcome> {
  return {
    admitted: Promise.resolve(),
    effect: Promise.resolve(outcome),
    takeBack: async () => "seen",
  };
}

function createTurns(): <Result>(run: () => Promise<Result>) => Promise<Result> {
  let last: Promise<unknown> = Promise.resolve();
  return (run) => {
    const result = last.then(run);
    last = result.catch(() => undefined);
    return result;
  };
}

export async function openSessionMailHost(setup: SessionMailHostSetup): Promise<OpenSessionMail> {
  const { binding, clock, harness, hold, log } = setup;
  const { sessionId } = binding;
  const newId = setup.newId ?? (() => crypto.randomUUID());
  const now = (): number => Math.floor(clock.now());
  const openedAt = now();
  const closing = new AbortController();
  const firstList = Promise.withResolvers<void>();
  let lostAt: number | undefined;
  let replacedSessions: readonly string[] = [];
  const unhandled = new Map<string, { readonly storedAt: number; readonly project?: string }>();
  const oldestOpen = (done?: string): number | undefined => {
    let oldest: number | undefined;
    for (const [name, { storedAt }] of unhandled)
      if (name !== done && (oldest === undefined || storedAt < oldest)) oldest = storedAt;
    return oldest;
  };
  const readingFacts = (done?: string): CompletionFacts => ({
    oldestOpenStoredAt: oldestOpen(done),
    listConfirmedAt: setup.mailTimes?.().listConfirmedAt,
  });

  const ask = async <Answer extends { readonly kind: string }>(
    question: () => Promise<Answer | Unavailable>
  ): Promise<Answer> => {
    closing.signal.throwIfAborted();
    return hold.ask<Answer>(
      async () => {
        try {
          return await question();
        } catch (error) {
          return { kind: "unavailable", reason: messageFor(error) };
        }
      },
      (work) => bound(work, closing.signal)
    );
  };

  const view = async (): Promise<RecordView> => {
    const answer = await ask(() => setup.records.read(binding));
    if (answer.kind === "found") return answer.value;
    const empty = projectRecords(binding, []);
    if (empty.kind !== "found") throw new Error("Cannot create empty record projection");
    return empty.value;
  };

  const append = async (...news: readonly NewRecord[]): Promise<void> => {
    const saved = news.map(({ kind, payload }) =>
      hostRecord(binding, kind, payload, now(), newId())
    );
    await ask(savesOnce(records, binding, saved));
  };

  const writes = new Set<Promise<unknown>>();
  const write = async <Answer>(save: () => Promise<Answer>): Promise<Answer | Unavailable> => {
    if (closing.signal.aborted) return { kind: "unavailable", reason: CLOSED };
    const writing = save();
    writes.add(writing);
    try {
      return await writing;
    } finally {
      writes.delete(writing);
    }
  };

  const sentAgain = new Set<HandledIdentity>();
  const records: ConfirmedHostRecords = {
    capability: "confirmed",
    read: (requested) => setup.records.read(requested),
    findRow: (requested, identity) => setup.records.findRow(requested, identity),
    confirmRow: (requested, row) => setup.records.confirmRow(requested, row),
    append: (requested, batch) => write(() => setup.records.append(requested, batch)),
    appendIf: (...start) => write(() => setup.records.appendIf(...start)),
    async findRepeat(requested, identity, at) {
      if ([...sentAgain].some((held) => isSameMessage(held, identity))) return { kind: "absent" };
      const row = await setup.records.findRepeat(requested, identity, at);
      if (lostAt === undefined || row.kind !== "found") return row;
      if (row.seenAt !== undefined && row.seenAt > lostAt) return row;
      return (await harness.wasRead(row.value)) ? row : { kind: "absent" };
    },
  };
  const coordinator = createDeliveryCoordinator({ records, now, recordId: newId, hold });

  const isOutsideRecord = ({ elsewhere, from, storedAt }: Mail): boolean =>
    elsewhere !== "no" ||
    (from !== undefined && setup.endedHere?.includes(from) !== true) ||
    (lostAt !== undefined && storedAt <= lostAt);

  const failed = (what: string, error: unknown): void => {
    if (!closing.signal.aborted) log(`envoy: ${what}: ${messageFor(error)}`);
  };
  const again = (what: string, error: unknown, run: () => void): void => {
    failed(what, error);
    if (!closing.signal.aborted) clock.setTimer(AGAIN_MS, run);
  };

  const queued = new Set<Placed<unknown>>();
  const handTo = <Effect>(give: () => Placed<Effect>): Placed<Effect> => {
    closing.signal.throwIfAborted();
    const given = give();
    let takingBack: Promise<TakenBack> | undefined;
    const forget = (): void => {
      if (takingBack === undefined) queued.delete(placed);
    };
    const placed: Placed<Effect> = {
      admitted: given.admitted,
      effect: given.effect,
      takeBack: () => {
        takingBack ??= given.takeBack().finally(() => {
          takingBack = undefined;
          forget();
        });
        return takingBack;
      },
    };
    queued.add(placed);
    void given.effect.then(forget, forget);
    return placed;
  };

  const lineIdentity = (eventId: string, ...moreEventIds: string[]): HandledIdentity => ({
    sessionId,
    source: "envoy",
    sessionMail: true,
    sender: "envoy",
    wordsDigest: LINE_DIGEST,
    eventId,
    ...(moreEventIds.length === 0 ? {} : { moreEventIds }),
  });

  const line = (
    identity: HandledIdentity,
    place: () => Placed<DurableEffect>,
    signal: AbortSignal
  ): SettledWork =>
    coordinator.deliver({
      binding,
      identity,
      signal,
      effect: () => shownAs(place(), inConversation),
      facts: () => readingFacts(),
    });

  const noteLine = (identity: HandledIdentity, text: string, placing: Placing): SettledWork =>
    line(
      identity,
      () => {
        placing.withdrawn.signal.throwIfAborted();
        const placed = handTo(() => harness.note({ identity, text }));
        placing.placed = placed;
        return placed;
      },
      AbortSignal.any([closing.signal, placing.withdrawn.signal])
    );

  const note = (text: string): void => {
    if (closing.signal.aborted) return;
    const placed = handTo(() => harness.note({ identity: lineIdentity(newId()), text }));
    placed.admitted.catch(() => undefined);
    placed.effect.catch((error: unknown) => failed("a line was not shown", error));
  };

  const showing = new Map<string, { readonly placing: Placing; readonly shown: Promise<void> }>();
  const afterOwed = new Map<string, () => void>();
  const noLongerOwed = (id: string): void => {
    afterOwed.get(id)?.();
    afterOwed.delete(id);
  };
  const show = async (notice: Notice, placing: Placing): Promise<void> => {
    try {
      const work = noteLine(lineIdentity(notice.id), notice.text, placing);
      const effect = effectOf(await work.effect);
      noLongerOwed(notice.id);
      await append({ kind: "notice-shown", payload: { noticeId: notice.id, effect } });
    } catch (error) {
      if (!placing.withdrawn.signal.aborted) throw error;
    } finally {
      showing.delete(notice.id);
    }
  };
  const takeReplacedBack = async ({ placed, withdrawn }: Placing): Promise<void> => {
    if (placed !== undefined && (await placed.takeBack()) !== "taken") return;
    withdrawn.abort(new Error("a corrected line takes the place of this one"));
  };
  const drain = async (): Promise<void> => {
    const { noticeIds, notices } = (await view()).native;
    for (const [id, { placing }] of showing) {
      if (noticeIds.has(id) && !notices.has(id))
        takeReplacedBack(placing).catch((error: unknown) =>
          failed("a line that was corrected was not taken back", error)
        );
    }
    for (const notice of notices.values()) {
      if (showing.has(notice.id)) continue;
      const placing: Placing = { withdrawn: new AbortController() };
      const shown = show(notice, placing);
      showing.set(notice.id, { placing, shown });
      shown.catch((error: unknown) =>
        again("a line that the agent is owed was not shown", error, showOwed)
      );
    }
  };
  const showOwed = (): void => {
    drain().catch((error: unknown) => failed("the owed lines were not read", error));
  };

  const owe = async (payload: NativeSessionPayload): Promise<void> => {
    await append({ kind: "native-session", payload });
    showOwed();
  };
  const saveLine = async (id: string, text: string): Promise<void> => {
    await append({ kind: "native-session", payload: { notices: [{ id, text }] } });
    await drain();
  };
  const oweLine = (id: string, text: string): void => {
    owe({ notices: [{ id, text }] }).catch((error: unknown) => {
      failed("a line that the agent is owed was not saved", error);
      noLongerOwed(id);
    });
  };

  const pause = async (ms: number, signal: AbortSignal): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const cancel = clock.setTimer(ms, resolve);
    try {
      await bound(promise, signal);
    } finally {
      cancel();
    }
  };

  const inOrder = createTurns();
  const keep = async (step: NativeStep): Promise<void> => {
    await append(step);
    showOwed();
  };

  const open = new Set<OpenMail>();
  let lane: Promise<void> = Promise.resolve();
  let checked: Promise<void> = Promise.resolve();

  const answerOf = (delivery: DispatchDelivery, body?: string): DispatchAnswer => ({
    kind: "dispatch-answer",
    resource: delivery.resource,
    id: delivery.id,
    attempt: delivery.attempt,
    target: deliveryTarget(sessionId, delivery),
    mode: delivery.mode,
    confirmedAt: now(),
    ...(body === undefined ? {} : { body }),
  });

  const send = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    wasSent: boolean
  ): Promise<DispatchAnswerEnd> => {
    let mayBeStored = wasSent;
    for (;;) {
      try {
        return await sendDispatchAnswer({
          delivery,
          result,
          mayBeStored,
          signal: closing.signal,
          log,
          now,
          pause,
          post: (client) => harness.post(delivery, result, client),
          async tell({ id, text }) {
            await saveLine(id, text);
            await showing.get(id)?.shown;
          },
        });
      } catch (error) {
        closing.signal.throwIfAborted();
        failed(`the answer to ${delivery.resource} ${delivery.id} is not settled`, error);
        mayBeStored = true;
        await pause(AGAIN_MS, closing.signal);
      }
    }
  };
  const pay = async (
    identity: HandledIdentity,
    delivery: DispatchDelivery,
    { key, reply }: AnswerDebt,
    kind: AnswerKind,
    wasSent: boolean
  ): Promise<ConfirmedOutcome> => {
    const end = await send(delivery, { ...reply, key }, wasSent);
    const { body, command_outcome: told, error } = reply;
    if (error !== undefined && identity.person === undefined) return refusedFor(error);
    const reason = error ?? (end.kind === "refused" ? messageFor(end.error) : undefined);
    if (reason !== undefined) return { kind: "failed", shown: false, reason };
    const answer = answerOf(delivery, body);
    if (kind === "answered-side-question") return { kind, shown: true, answer };
    const commandOutcome =
      told === "ran" ? "completed" : told === undefined ? "not-known" : "failed";
    return { kind, shown: false, answer: { ...answer, commandOutcome } };
  };

  const savedAnswers = new WeakMap<SettledWork, SavedAnswer>();
  const savedAnswer = (work: SettledWork): SavedAnswer => {
    const saved = savedAnswers.get(work) ?? Promise.withResolvers<undefined>();
    savedAnswers.set(work, saved);
    return saved;
  };
  const settled = (work: SettledWork): Promise<ConfirmedOutcome | ImportedOutcome | undefined> =>
    Promise.race([work.effect, savedAnswer(work).promise]);

  const saveAndSend = async (
    entry: OpenMail,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs,
    kind: AnswerKind = "answered-command"
  ): Promise<ConfirmedOutcome> => {
    if (entry.stopped !== undefined) return entry.stopped;
    const { identity, work } = entry;
    const debt: AnswerDebt = { kind: "answer", key: newId(), reply, delivery };
    await append({ kind: "owed", payload: { identity, debt, ...factsOf(entry) } });
    entry.isSaved = true;
    if (work !== undefined) savedAnswer(work).resolve(undefined);
    return pay(identity, delivery, debt, kind, false);
  };

  const shownRow = async (identity: HandledIdentity): Promise<DurableEffect | undefined> => {
    const row = await ask(() => setup.records.findRow(binding, identity));
    if (row.kind !== "found") return undefined;
    const effect = await ask(() => setup.records.confirmRow(binding, row.value));
    return effect.kind === "found" ? effect.value : undefined;
  };
  const payAgain = (owed: OwedAnswer, delivery: DispatchDelivery): void => {
    const { identity, debt, messageId, logStoredAt } = owed;
    const kind = delivery.mode === "btw" ? "answered-side-question" : "answered-command";
    const again = async (): Promise<ConfirmedOutcome> => {
      const outcome = await pay(identity, delivery, debt, kind, true);
      if (kind === "answered-side-question" || debt.reply.command_outcome === "ran") return outcome;
      const card = await shownRow(identity);
      return card === undefined ? outcome : inConversation(card);
    };
    sentAgain.add(identity);
    const work = coordinator.deliver({
      binding,
      identity,
      signal: closing.signal,
      effect: () => atOnce(again()),
      recoverCommand: () => atOnce(again()),
      tellHidden: again,
      facts: () => ({ messageId, logStoredAt, ...readingFacts(messageId) }),
    });
    work.effect.catch((error: unknown) => failed("an owed answer is not settled", error));
  };

  const isCommand = ({ person }: OpenMail): boolean =>
    person !== undefined && person.mode !== "btw" && harness.isCommand(person.body);
  const asksDispatch = (entry: OpenMail): boolean =>
    entry.person !== undefined &&
    entry.person.mode !== "btw" &&
    entry.mail.elsewhere !== "yes" &&
    entry.mail.givenAt === undefined &&
    (entry.mayRun || !isCommand(entry));

  const take = async (
    entry: OpenMail,
    person: DispatchDelivery,
    signal: AbortSignal
  ): Promise<Acceptance> => {
    const { identity } = entry;
    const key = attemptKey(identity);
    const attempt = key === undefined ? undefined : (await view()).attempts.get(key);
    const askedAt = attempt?.payload.acceptedAt ?? now();
    entry.silentAtTake = setup.storeSilentMs() - (askedAt < openedAt ? now() - askedAt : 0);
    if (attempt === undefined)
      await append({ kind: "acceptance-attempt", payload: { identity, acceptedAt: askedAt } });
    signal.throwIfAborted();
    return harness.accept(person, signal);
  };
  const askDispatch = (
    entry: OpenMail,
    person: DispatchDelivery
  ): Promise<Acceptance | typeof LATE> => {
    entry.asked ??= (async () => {
      const left = entry.arrivedAt + PERSON_WAIT_MS - now();
      if (left <= 0) return LATE;
      const late = new AbortController();
      const cancel = clock.setTimer(left, () => late.abort(new Error("Dispatch gave no word")));
      const signal = AbortSignal.any([late.signal, entry.asking.signal, entry.signal]);
      try {
        return await bound(take(entry, person, signal), signal);
      } catch (error) {
        if (late.signal.aborted && !entry.signal.aborted) return LATE;
        throw error;
      } finally {
        cancel();
      }
    })();
    entry.asked.catch(() => undefined);
    return entry.asked;
  };

  const beginInTime =
    (entry: OpenMail, begin: BeginCommand): BeginCommand =>
    async (text) => {
      const checkTime = (): void => {
        if (setup.storeSilentMs() - entry.silentAtTake >= COMMAND_START_LIMIT_MS)
          throw new CommandLateError(COMMAND_LATE_REPLY);
      };
      checkTime();
      await begin(text);
      checkTime();
    };

  const messageOf = ({ mail, identity, rendered, lines }: OpenMail): HostMessage => ({
    identity,
    rendered,
    subject: mail.subject,
    role: mail.role,
    isDaemonInstruction:
      mail.role === undefined &&
      parseAgentInputSubject(mail.subject).class === AGENT_INPUT_IN_FAMILY,
    lines,
    startsTurn: mail.elsewhere !== "yes",
  });

  const carry = (
    entry: OpenMail,
    delivery: DispatchDelivery,
    begin: BeginCommand
  ): Placed<ConfirmedOutcome> => {
    const carried = handTo(() => harness.carryOut({ ...messageOf(entry), delivery }, begin));
    entry.placed = carried;
    return shownAs(carried, (end) => {
      if (end.kind === "conversation") return inConversation(end.effect);
      const reply = entry.recipient === sessionId ? end.result : { ...end.result, followUp: true };
      return saveAndSend(entry, delivery, reply, end.kind);
    });
  };

  const place = async (
    entry: OpenMail,
    begin: BeginCommand
  ): Promise<Placed<ConfirmedOutcome> | undefined> => {
    const { rendered, person } = entry;
    if (rendered.skip)
      return atOnce({
        kind: "passed-over",
        shown: false,
        reason: "the event shows to nobody in this session",
      });
    if (rendered.rejectedDelivery !== undefined)
      return atOnce(saveAndSend(entry, rendered.rejectedDelivery, { error: INVALID_DELIVERY }));
    if (rendered.malformedDelivery === true)
      throw new NeverShownError("the targeted delivery names no reply address");
    if (person?.mode === "btw" && entry.mayRun) {
      await append({ kind: "hand-over", payload: { identity: entry.identity } });
      if (entry.stopped !== undefined) return undefined;
      entry.signal.throwIfAborted();
      return carry(entry, person, begin);
    }
    let tellNotRun: (() => Promise<unknown>) | undefined;
    if (person !== undefined) {
      const word = asksDispatch(entry) ? await askDispatch(entry, person) : undefined;
      if (entry.stopped !== undefined) return undefined;
      entry.signal.throwIfAborted();
      if (word?.kind === "ended") return atOnce(word.outcome);
      if (word?.kind === "taken") {
        const { delivery } = word;
        if (!harness.isCommand(delivery.body) || (entry.mayRun && isCommand(entry)))
          return carry(entry, delivery, beginInTime(entry, begin));
        tellNotRun = () => saveAndSend(entry, delivery, NOT_SENT);
      } else if (isCommand(entry) && (word?.kind !== "card" || entry.recipient !== sessionId))
        tellNotRun = () => saveAndSend(entry, person, NOT_RUN_NOW);
    }
    entry.signal.throwIfAborted();
    const shown = handTo(() => harness.show(messageOf(entry)));
    entry.placed = shown;
    return shownAs(shown, async (effect) => {
      await tellNotRun?.();
      return inConversation(effect);
    });
  };

  const recover = (entry: OpenMail, person: DispatchDelivery): DeliveryWork<ConfirmedOutcome> => {
    const answer = async (): Promise<ConfirmedOutcome> => {
      const known = await harness.findAnswer(person, entry.signal);
      return known ?? saveAndSend(entry, person, NOT_RUN_NOW);
    };
    return atOnce(answer());
  };

  const handOver = (entry: OpenMail, begin: BeginCommand): DeliveryWork<ConfirmedOutcome> => {
    const admitted = Promise.withResolvers<void>();
    const effect = Promise.withResolvers<ConfirmedOutcome>();
    admitted.promise.catch(() => undefined);
    effect.promise.catch(() => undefined);
    const end = (outcome: ConfirmedOutcome | Promise<ConfirmedOutcome>): void => {
      admitted.resolve();
      effect.resolve(outcome);
    };
    const fail = (error: unknown): void => {
      const { person } = entry;
      if (error instanceof NeverShownError) end(refusedFor(error.message));
      else if (error instanceof CommandLateError && person !== undefined)
        end(saveAndSend(entry, person, NOT_IN_TIME));
      else if (error instanceof StartRefusedError && !entry.isLeaving && error.isTakenBack)
        end({ kind: "withdrawn", shown: false, reason: error.message });
      else if (error instanceof StartRefusedError && !entry.isLeaving && person !== undefined)
        end(recover(entry, person).effect);
      else {
        admitted.reject(error);
        effect.reject(error);
      }
    };
    entry.end = end;
    void (async () => {
      if (entry.stopping !== undefined) await entry.stopping;
      if (entry.stopped !== undefined) return end(entry.stopped);
      const placed = await place(entry, begin);
      if (placed === undefined) return;
      void placed.admitted.then(admitted.resolve, fail);
      effect.resolve(await placed.effect);
    })().catch(fail);
    return { admitted: admitted.promise, effect: effect.promise };
  };

  const isInReading = ({ isOwnMailbox, givenAt }: Mail): boolean =>
    isOwnMailbox && givenAt === undefined;
  const factsOf = ({ mail, rendered }: OpenMail): CompletionFacts => {
    if (isInReading(mail)) unhandled.delete(BEFORE_START);
    return {
      messageId: mail.id,
      ...(mail.isOwnMailbox && rendered.rejectedDelivery === undefined
        ? { logStoredAt: mail.storedAt }
        : {}),
      ...readingFacts(mail.id),
    };
  };

  const known = async ({ mail }: OpenMail): Promise<HostWord> => {
    if (!(await view()).native.messageIds.has(mail.id))
      await append({ kind: "native-session", payload: { repeats: [mail.id] } });
    return "handled-before";
  };

  const carriers = new WeakMap<SettledWork, OpenMail>();
  const left = new WeakSet<SettledWork>();
  const follow = (entry: OpenMail, work: SettledWork, admit: () => void): void => {
    entry.work = work;
    if (!carriers.has(work)) carriers.set(work, entry);
    void work.admitted.then(admit, () => undefined);
  };

  const deliver = async (
    entry: OpenMail,
    effect: (begin: BeginCommand) => DeliveryWork<ConfirmedOutcome>,
    admit: () => void
  ): Promise<HostWord> => {
    const { identity, owed, person, rendered, signal } = entry;
    const isRejected = rendered.rejectedDelivery !== undefined;
    if (owed !== undefined) {
      if (owed.debt.delivery !== undefined || person === undefined)
        return isRejected ? "never" : known(entry);
      const { mode = person.mode } = owed.identity.person ?? {};
      const delivery = { ...person, mode };
      const adopted = { ...owed, debt: { ...owed.debt, delivery }, ...factsOf(entry) };
      await append({ kind: "owed", payload: adopted });
      payAgain(adopted, delivery);
      return "handled";
    }
    const run = async (): Promise<ConfirmedOutcome | ImportedOutcome | undefined> => {
      const work = coordinator.deliver({
        binding,
        identity,
        signal,
        effect,
        ...(person !== undefined && entry.mayRun && isCommand(entry)
          ? {
              command: {
                text: person.body,
                authoritativeCreatedAt: rendered.envelope?.issued_at,
                withStart: async (reserve: () => Promise<void>) => effect(reserve),
              },
            }
          : {}),
        ...(person === undefined
          ? {}
          : {
              recoverCommand: () => recover(entry, person),
              tellHidden: () => saveAndSend(entry, person, { error: SHOWN_BEFORE_UPDATE_REFUSAL }),
            }),
        facts: () => {
          entry.isSaved = true;
          return factsOf(entry);
        },
      });
      follow(entry, work, admit);
      try {
        return await bound(settled(work), signal);
      } catch (error) {
        if (signal.aborted || carriers.get(work) === entry || !left.has(work)) throw error;
        return run();
      }
    };
    const outcome = await run();
    const isRefused =
      outcome === undefined
        ? isRejected
        : outcome.kind === "refused" && outcome.refusal !== undefined;
    if (isRefused) return "never";
    return entry.isSaved ? "handled" : known(entry);
  };

  const giveAgain = async (
    entry: OpenMail,
    givenAt: number,
    admit: () => void
  ): Promise<HostWord> => {
    const { identity, mail, person, signal } = entry;
    const current = await view();
    if (wasTakenBack(current, [], identity)) return known(entry);
    const again = lineIdentity(`given-again:${mail.id}:${givenAt}`);
    const work = line(
      again,
      () => {
        signal.throwIfAborted();
        const placed = handTo(() => harness.show({ ...messageOf(entry), identity: again }));
        entry.placed = placed;
        return placed;
      },
      signal
    );
    follow(entry, work, admit);
    let effect: DurableEffect;
    try {
      effect = effectOf(await work.effect);
    } catch (error) {
      if (error instanceof NeverShownError) return known(entry);
      throw error;
    }
    if (current.native.replays.get(mail.id)?.has(givenAt) !== true)
      await append({
        kind: "operator-replay",
        payload: { messageId: mail.id, givenAt, effect },
      });
    return deliver(
      entry,
      () => {
        const outcome = inConversation(effect);
        if (person === undefined || !isCommand(entry)) return atOnce(outcome);
        return atOnce(saveAndSend(entry, person, NOT_RUN_NOW).then(() => outcome));
      },
      admit
    );
  };

  const heldBy = async (identity: HandledIdentity): Promise<Held> => {
    const row = await ask(() => records.findRepeat(binding, identity, now()));
    const current = await view();
    const owed = owedAnswer(current, identity);
    const { kind } = decideDelivery(current, identity, undefined, now());
    if (row.kind === "found")
      return { by: "row", current, owed, isUnfinished: owed === undefined && kind === "unseen" };
    if (owed !== undefined) return { by: "debt", current, owed };
    return { by: kind === "unseen" ? undefined : "outcome", current };
  };
  const standingOf = async ({ identity, mail, signal }: OpenMail): Promise<Standing> => {
    await checked;
    const held = await heldBy(identity);
    const { handOvers, native } = held.current;
    const isNamed =
      mail.givenAt === undefined
        ? native.messageIds.has(mail.id) && (held.by === undefined || held.isUnfinished === true)
        : native.messageIds.has(`${mail.id} ${mail.givenAt}`);
    const by = isNamed ? "name" : held.by;
    const mayHaveBeenSeen =
      mail.givenAt === undefined &&
      (isOutsideRecord(mail) ||
        mail.isMarkedRepeat ||
        handOvers.some((begun) => isSameAttempt(begun, identity)) ||
        (by === undefined && (await bound(harness.mayHaveSeen(identity), signal))));
    return { ...held, by, mayHaveBeenSeen };
  };
  const openBefore = (entry: OpenMail): readonly OpenMail[] => {
    const all = [...open];
    return all.slice(0, all.indexOf(entry));
  };

  const prepare = async (entry: OpenMail): Promise<"handled-before" | undefined> => {
    const { identity, mail, person } = entry;
    const isFirstCopy = !openBefore(entry).some((other) => isSameMessage(other.identity, identity));
    const { by, current, owed, isUnfinished, mayHaveBeenSeen } = await standingOf(entry);
    if (by === "name") return "handled-before";
    entry.owed = owed;
    if (isUnfinished === true && isFirstCopy && isCommand(entry))
      entry.owed = { identity, debt: { kind: "answer", key: newId(), reply: NOT_RUN_NOW } };
    entry.mayHaveBeenSeen = mayHaveBeenSeen;
    entry.mayRun =
      mail.givenAt === undefined &&
      !isOutsideRecord(mail) &&
      !(person?.mode === "btw" && mayHaveBeenSeen);
    if (mail.givenAt !== undefined) entry.lines = [GIVEN_AGAIN];
    else if (mail.elsewhere === "yes") entry.lines = [HANDLED_ELSEWHERE];
    else if (mayHaveBeenSeen) entry.lines = [MAY_BE_A_REPEAT];
    if (person === undefined || !asksDispatch(entry)) return undefined;
    const hasOpenCopy =
      openBefore(entry).some((other) => other.person?.id === person.id) ||
      current.owed.some((owed) => isAnswerOwed(owed) && owed.identity.person?.id === person.id);
    if (!hasOpenCopy && by === undefined) void askDispatch(entry, person);
    return undefined;
  };

  const recipientOf = ({ from, subject }: Mail): string =>
    replacedSessions.find((replaced) => isOwnSubject(replaced, subject)) ?? from ?? sessionId;
  const read = ({ body, subject }: Mail, recipient: string): RenderInboundResult => {
    const rendered = renderInbound(body, recipient, subject);
    const author = rendered.dispatchActor;
    const isOwnWord = author?.kind === "session" && author.id === sessionId;
    return isOwnWord ? renderInbound(body, sessionId, subject) : rendered;
  };

  const message = async (
    mail: Mail,
    before: Promise<void>,
    admit: () => void
  ): Promise<HostWord> => {
    const arrivedAt = now();
    const recipient = recipientOf(mail);
    const rendered = read(mail, recipient);
    const gone = new AbortController();
    const entry: OpenMail = {
      mail,
      rendered,
      identity: {
        ...frameIdentity(sessionId, rendered),
        publicationDigest: mail.digest,
        eventId: rendered.envelope?.event_id || `mail:${mail.id}`,
      },
      person: isPersonsTurn(rendered) ? rendered.delivery : undefined,
      recipient,
      arrivedAt,
      gone,
      asking: new AbortController(),
      signal: AbortSignal.any([closing.signal, gone.signal]),
      mayRun: false,
      mayHaveBeenSeen: false,
      lines: [],
      isLeaving: false,
      silentAtTake: 0,
      isSaved: false,
    };
    open.add(entry);
    try {
      const word = await prepare(entry);
      if (word !== undefined) return word;
      await bound(before, entry.signal);
      if (mail.givenAt !== undefined && !rendered.skip)
        return await giveAgain(entry, mail.givenAt, admit);
      return await deliver(entry, (begin) => handOver(entry, begin), admit);
    } catch (error) {
      if (entry.signal.aborted) return "not-now";
      if (!(error instanceof InvalidRecordError)) throw error;
      failed(`message ${mail.id} fits no record`, error);
      return "never";
    } finally {
      open.delete(entry);
    }
  };

  const missingIn = (session: string, { native }: RecordView): MissingSince => {
    if (session !== sessionId) {
      const replaced = native.replaced.find((other) => other.session === session);
      return replaced && missingSince(replaced);
    }
    const times = setup.mailTimes?.();
    return missingSince({
      ...native,
      listConfirmedAt: times?.listConfirmedAt ?? native.listConfirmedAt,
      nothingMissingAt: times?.nothingMissingAt.get(sessionId),
    });
  };
  const lossOf = (
    gap: SessionMailPageGap,
    followsSlept: true | undefined,
    current: RecordView
  ): Loss => ({
    start: startOf(gap, missingIn(gap.session, current)),
    followsSlept: followsSlept === true,
  });
  const gapOf = (given: GapGiven, current: RecordView, admit: () => void): Gap => {
    if ("role" in given) {
      const { role, at } = given;
      const gapId = `role:${roleKey(role)}:${at}`;
      const start = { since: at, orEarlier: false };
      return { given, gapId, lineId: `gap:${gapId}`, admit, start, followsSlept: false };
    }
    const { gap } = given;
    const { gap_id: gapId, kind, session } = gap;
    return {
      given,
      gapId,
      lineId: kind === "went_back" ? oldPathNotice(session) : `gap:${gapId}`,
      admit,
      ...lossOf(gap, given.followsSlept, current),
    };
  };
  const listGivenBack = (current: RecordView): readonly string[] =>
    current.native.list?.topics ?? savedFollows(current).state?.topics ?? [];
  let slept: readonly string[] = [];
  const sessionGapText = (
    gap: SessionMailPageGap,
    losses: readonly Loss[],
    current: RecordView
  ): string =>
    gap.kind === "lost"
      ? lossWords(gap.session, losses, {
          sessionId,
          topics: topicOrder(sessionId, slept),
          replacesOthers: current.native.replaced.length > 0,
        })
      : gapWords(gap, sessionId);
  const gapText = (gaps: GapLine["gaps"], current: RecordView): string => {
    const [{ given }] = gaps;
    return "role" in given
      ? roleGapWords(given.role, Math.max(...gaps.map(({ start }) => start.since)))
      : sessionGapText(given.gap, gaps, current);
  };

  const tellGaps = async (told: GapLine, before: Promise<void>): Promise<void> => {
    await bound(before, closing.signal);
    for (;;) {
      const current = await view();
      const gaps: GapLine["gaps"] = [...told.gaps];
      const [first, ...more] = gaps;
      const identity = lineIdentity(first.lineId, ...more.map(({ lineId }) => lineId));
      const detail = gapText(gaps, current);
      const withdrawn = new AbortController();
      const placing: Placing = { withdrawn };
      told.placing = placing;
      const work = noteLine(identity, detail, placing);
      const admitAll = (): void => {
        for (const { admit } of gaps) admit();
      };
      void work.admitted.then(admitAll, () => undefined);
      try {
        const effect = effectOf(await work.effect);
        return await append(
          ...gaps.map(({ gapId }) => ({
            kind: "gap" as const,
            payload: { gapId, effect, detail },
          }))
        );
      } catch (error) {
        if (!withdrawn.signal.aborted) throw error;
      }
    }
  };
  const joinLine = async (told: GapLine, gap: Gap): Promise<boolean> => {
    const { gaps, placing } = told;
    if (gaps.some(({ gapId }) => gapId === gap.gapId)) return true;
    if (placing?.placed !== undefined && (await placing.placed.takeBack()) !== "taken")
      return false;
    gaps.push(gap);
    told.placing = undefined;
    placing?.withdrawn.abort(new Error("a further loss belongs into this line"));
    return true;
  };
  const untold = new Map<string, GapLine>();
  const arriving = createTurns();
  const lineOf = (
    given: GapGiven,
    before: Promise<void>,
    admit: () => void
  ): Promise<GapLine | undefined> =>
    arriving(async () => {
      await checked;
      const current = await view();
      const gap = gapOf(given, current, admit);
      if (current.gaps.has(gap.gapId) || isToldWithList(current.native, gap.gapId))
        return undefined;
      const shared = sharedNews(given);
      const isTold =
        shared !== undefined && (await heldBy(lineIdentity(gap.lineId))).by !== undefined;
      const key = isTold ? undefined : shared;
      const earlier = key === undefined ? undefined : untold.get(key);
      if (earlier !== undefined && (await joinLine(earlier, gap))) return earlier;
      const told: GapLine = { gaps: [gap], placing: undefined, saved: Promise.resolve() };
      if (key !== undefined) untold.set(key, told);
      told.saved = tellGaps(told, before).finally(() => {
        if (key !== undefined && untold.get(key) === told) untold.delete(key);
      });
      told.saved.catch(() => undefined);
      return told;
    });

  const news = async (
    given: NewsGiven,
    before: Promise<void>,
    admit: () => void
  ): Promise<NewsWord> => {
    if (given.kind === "unreadable") {
      await before;
      await checked;
      const notice =
        "role" in given
          ? {
              id: `role-unreadable:${given.copy}`,
              text: unreadableRoleWords(given.role, given.copy),
            }
          : { id: `unreadable:${given.messageId}`, text: unreadableWords(given) };
      if ((await view()).native.noticeIds.has(notice.id)) return "handled-before";
      await owe({ notices: [notice] });
      return "handled";
    }
    const told = await lineOf(given, before, admit);
    if (told === undefined) return "handled-before";
    await told.saved;
    return "handled";
  };

  const leave = async (entry: OpenMail): Promise<void> => {
    entry.isLeaving = true;
    const { work } = entry;
    if (work !== undefined && carriers.get(work) === entry) {
      if (!coordinator.takeBack(work)) return;
      left.add(work);
      if (entry.placed !== undefined && (await entry.placed.takeBack()) !== "taken") return;
    }
    entry.gone.abort(new Error("this session may not see the message any more"));
  };
  const putOff = (isGone: (mail: Mail) => boolean): void => {
    for (const entry of open) {
      if (isGone(entry.mail))
        leave(entry).catch((error: unknown) => failed("a message was not taken back", error));
    }
  };

  const withdrawWaiting = async (
    entry: OpenMail,
    person: DispatchDelivery
  ): Promise<readonly StoppedMessage[]> => {
    const { identity } = entry;
    const { by, mayHaveBeenSeen } = await standingOf(entry);
    if (by !== undefined) return [];
    const outcome = mayHaveBeenSeen ? stopNotKnown(answerOf(person)) : WITHDRAWN;
    entry.stopped = outcome;
    await append({
      kind: "completion",
      payload: { identity, confirmation: "confirmed", outcome, ...factsOf(entry) },
    });
    return [{ delivery: person, end: mayHaveBeenSeen ? "not-known" : "not-run" }];
  };
  const withdraw = async (
    entry: OpenMail,
    person: DispatchDelivery
  ): Promise<readonly StoppedMessage[]> => {
    const { end, work } = entry;
    if (end === undefined || work === undefined) return [];
    if (!coordinator.takeBack(work)) return [{ delivery: person, end: "not-known" }];
    const word = entry.placed === undefined ? "taken" : await entry.placed.takeBack();
    if (word === "seen") return [{ delivery: person, end: "not-known" }];
    const isTaken = word === "taken" && !entry.mayHaveBeenSeen;
    const outcome = isTaken ? WITHDRAWN : stopNotKnown(answerOf(person));
    entry.stopped = outcome;
    entry.asking.abort(new Error(STOPPED));
    end(outcome);
    await settled(work);
    return [{ delivery: person, end: isTaken ? "not-run" : "not-known" }];
  };

  const lossNotice = (at: number): string => `record-lost:${at}`;
  const wasToldUnnamed = ({ native, records }: RecordView): boolean =>
    native.noticeIds.has(lossNotice(firstAt)) &&
    !records.some(({ record }) => {
      const saved = record === undefined ? undefined : newsOf(record);
      return saved?.recordLostAt !== undefined && saved.repeats !== undefined;
    });
  const lastHandled = async (messageId: string): Promise<void> => {
    const current = await view();
    if (current.native.messageIds.has(messageId)) return;
    const repeats = [messageId];
    if (hasHandledOwnMail)
      return owe({ repeats, notices: [{ id: `put-back:${messageId}`, text: PUT_BACK }] });
    lostAt = firstAt;
    const notices: Notice[] = [];
    if (!wasToldUnnamed(current))
      notices.push({
        id: `${lossNotice(firstAt)}:${messageId}`,
        text: setup.record === "kept" ? LOST_OR_PUT_BACK : RECORD_LOST,
      });
    if (current.native.projectRecord !== undefined)
      notices.push(...lostProjectsNotice(current.native, firstAt));
    await owe({
      recordLostAt: firstAt,
      repeats,
      ...(notices.length === 0 ? {} : { notices }),
    });
  };

  const silent = new Set<SilentSide>();
  const refusals = new Set<string>();
  let openRefusal: string | undefined;
  const isSilent = (): boolean => silent.size > 0 || refusals.size > 0;
  let refusalShown: Promise<void> = Promise.resolve();
  const oweRefusal = (id: string, text: string): void => {
    const { promise, resolve } = Promise.withResolvers<void>();
    refusalShown = promise;
    afterOwed.set(id, resolve);
    const saved = inOrder(() => saveLine(id, text)).catch((error: unknown) => {
      failed("a line on a refusal was not saved", error);
      noLongerOwed(id);
    });
    lane = lane.then(() => saved);
  };
  const noteSilence = (text: string): void => {
    void refusalShown.then(() => note(text));
  };
  const silentRoles = new Map<string, RoleSilence>();
  const givenUpRoles = new Map<string, "released" | "claimed" | "answered">();
  const lostRoles = new Set<string>();
  const awaitRole = (waiting: RoleSilence): void => {
    if (waiting.isTold || isSilent()) return;
    waiting.cancel = clock.setTimer(ROLE_SILENCE_WAIT_MS, () => {
      waiting.isTold = true;
      note(silentWords(waiting.since, waiting.role));
    });
  };
  const cancelRoleWaits = (): void => {
    for (const { cancel } of silentRoles.values()) cancel?.();
  };
  const endRoleSilence = (key: string): boolean => {
    const ended = silentRoles.get(key);
    ended?.cancel?.();
    silentRoles.delete(key);
    return ended?.isTold === true;
  };
  const endClaim = (key: string): boolean => {
    const claim = givenUpRoles.get(key);
    if (claim !== "released") givenUpRoles.delete(key);
    return claim === "answered";
  };
  const silence = (side: SilentSide, text: string): void => {
    if (!isSilent()) {
      noteSilence(text);
      cancelRoleWaits();
    }
    silent.add(side);
  };
  const endSilence = (): void => {
    if (isSilent()) return;
    if (openRefusal === undefined) noteSilence(movingWords());
    else oweRefusal(`${REFUSED_OVER}:${openRefusal}`, movingWords());
    openRefusal = undefined;
    for (const waiting of silentRoles.values()) awaitRole(waiting);
  };
  const move = (side: SilentSide): void => {
    if (silent.delete(side)) endSilence();
  };
  const refuse = (text: string): void => {
    const words = digestOfWords(text);
    if (refusals.has(words)) return;
    refusals.add(words);
    openRefusal = newId();
    cancelRoleWaits();
    oweRefusal(`${REFUSED}:${openRefusal}:${words}`, text);
  };
  const mailFlows = (): void => {
    if (refusals.size === 0) return;
    refusals.clear();
    endSilence();
  };
  const openClaims = new Map<string, "unanswered" | "pending">();
  const losses = new Map<string, Promise<void>>();
  const oweLoss = (key: string, text: string): void => {
    const id = newId();
    const { promise, resolve } = Promise.withResolvers<void>();
    losses.set(key, promise);
    afterOwed.set(id, () => {
      if (losses.get(key) === promise) losses.delete(key);
      resolve();
    });
    oweLine(id, text);
  };
  const noteRole = (key: string, text: string): void => {
    const loss = losses.get(key);
    if (loss === undefined) void note(text);
    else void loss.then(() => note(text));
  };
  const heldRoles = new Set<string>();

  const host: SessionMailHost = {
    async give(given) {
      mailFlows();
      const before = lane;
      const row = rowOf("role" in given ? given.role : undefined);
      const ahead = new Set([...open].map(({ mail }) => mail));
      const { promise, resolve: admit } = Promise.withResolvers<void>();
      lane = before.then(() => promise);
      let reply = (): void => given.answer("not-now");
      try {
        if (given.kind === "copy" || given.kind === "message") {
          const { answer } = given;
          const mail = mailOf(given);
          if (isInReading(mail)) unhandled.set(mail.id, mail);
          const word = await message(mail, before, admit);
          if (word !== "not-now") unhandled.delete(mail.id);
          reply = () => answer(word);
        } else {
          const { answer } = given;
          const word = await news(given, before, admit);
          reply = () => answer(word);
        }
      } catch (error) {
        failed("a message was put off", error);
        if (!closing.signal.aborted) putOff((mail) => !ahead.has(mail) && rowOf(mail.role) === row);
      } finally {
        admit();
      }
      reply();
    },

    tell(role, notice) {
      const key = roleKey(role);
      switch (notice.kind) {
        case "silent": {
          const claim = givenUpRoles.get(key);
          if (claim === "released") return;
          if (!heldRoles.has(key) && !openClaims.has(key)) openClaims.set(key, "unanswered");
          const isTold = claim === "answered";
          if (isTold) givenUpRoles.set(key, "claimed");
          const waiting: RoleSilence = { role: role.role, since: notice.since, isTold };
          silentRoles.set(key, waiting);
          awaitRole(waiting);
          return;
        }
        case "answers":
          if (!endRoleSilence(key)) return;
          if (!givenUpRoles.has(key)) return note(movingWords(role.role));
          givenUpRoles.set(key, "answered");
          return;
        case "held":
          heldRoles.add(key);
          lostRoles.delete(key);
          if (openClaims.delete(key)) noteRole(key, roleWords(role, notice));
          if (endClaim(key)) note(movingWords(role.role));
          return;
        case "pending":
          if (openClaims.get(key) === "pending") return;
          openClaims.set(key, "pending");
          return noteRole(key, roleWords(role, notice));
        case "newer":
          return oweLine(`newer:${notice.mail.copy}`, roleWords(role, notice));
        case "lost":
        case "not-allowed":
          if (heldRoles.delete(key) && notice.kind === "lost" && notice.holder === undefined)
            openClaims.set(key, "unanswered");
          else openClaims.delete(key);
          lostRoles.add(key);
          endClaim(key);
          endRoleSilence(key);
          putOff((mail) => mail.role !== undefined && roleKey(mail.role) === key);
          return oweLoss(key, roleWords(role, notice));
        default:
          return oweLine(newId(), roleWords(role, notice));
      }
    },

    tellSession(notice) {
      switch (notice.kind) {
        case "last-handled":
          checked = inOrder(() => lastHandled(notice.messageId)).catch((error: unknown) =>
            failed("the last handled message was not checked", error)
          );
          return;
        case "project-gone":
          for (const [name, { project }] of unhandled)
            if (project === notice.project) unhandled.delete(name);
          return putOff((mail) => mail.project === notice.project);
        case "presence-silent":
          return silence("presence", silentWords(notice.since));
        case "mail-silent":
          return silence("mail", mailSilentWords(notice.since));
        case "presence-answers":
          mailFlows();
          return move("presence");
        case "mail-answers":
          mailFlows();
          return move("mail");
        case "changes-silent":
          return note(changesSilentWords(notice.since, notice.topics));
        case "changes-answered":
          return note(changesAnsweredWords(notice.topics));
        case "no-rights":
        case "presence-refused":
        case "sign-in-refused":
          return refuse(statusWords(notice));
        default:
          return note(statusWords(notice));
      }
    },

    async save(saved) {
      mailFlows();
      await inOrder(async () => {
        const current = await view();
        if (saved.listWasAsked === true) slept = listGivenBack(current);
        const step = stepOfNews(current, saved, {
          newId,
          wordsOfGap: (gap) =>
            sessionGapText(gap, [lossOf(gap, gap.followsSlept, current)], current),
        });
        if (step !== undefined) await keep(step);
      });
      if (saved.list !== undefined) firstList.resolve();
    },

    wholeList: () =>
      inOrder(async () => {
        const { step, answer } = wholeListStep(await view(), newId);
        slept = answer === "not-known" ? [] : answer.map(({ topic }) => topic);
        if (step !== undefined) await keep(step);
        return answer;
      }),
  };

  const before = await view();
  lostAt = before.native.recordLostAt;
  const hasHandledOwnMail = before.completions.some(({ logStoredAt }) => logStoredAt !== undefined);
  if (setup.record === "gone-beside-native-lines" && lostAt === undefined) {
    lostAt = openedAt;
    const notices = [{ id: lossNotice(openedAt), text: RECORD_LOST }];
    await append({ kind: "native-session", payload: { recordLostAt: openedAt, notices } });
  }
  const transferred = (setup.handledBefore ?? []).filter((id) => !before.native.messageIds.has(id));
  if (transferred.length > 0)
    await append({ kind: "native-session", payload: { repeats: transferred } });
  if (setup.startsFirst && savedFollows(before).state === undefined)
    await append({ kind: "follow-change", payload: { operation: "replace", topics: [] } });
  if (lostAt === undefined && before.native.connectedAt === undefined) {
    const unsure = setup.startsFirst ? {} : { connectedAtUnsure: true as const };
    await append({ kind: "native-session", payload: { connectedAt: openedAt, ...unsure } });
  }
  const opened = await view();
  const { native, owed } = opened;
  slept = listGivenBack(opened);
  const { connectedAt, list, pathChangeSaved, recordLostAt } = native;
  const firstAt = recordLostAt ?? (typeof connectedAt === "number" ? connectedAt : openedAt);
  for (const id of native.noticeIds) {
    const [kind, name, words] = id.split(":");
    if (kind === REFUSED && words !== undefined) {
      openRefusal = name;
      refusals.add(words);
    } else if (kind === REFUSED_OVER) {
      openRefusal = undefined;
      refusals.clear();
    }
  }
  replacedSessions = native.replaced.map(({ session }) => session);
  if (native.oldestOpenStoredAt !== undefined)
    unhandled.set(BEFORE_START, { storedAt: native.oldestOpenStoredAt });
  const isNew = setup.startsFirst && list === undefined;
  const options: SessionMailOptions = {
    changes: [...native.changes.values()],
    ...(list === undefined ? {} : { savedList: savedListOf(list) }),
    listConfirmedAt: native.listConfirmedAt ?? firstAt,
    ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
    replaced: native.replaced.map(({ session, answer }) =>
      answer === undefined ? { session } : { session, answer: answer.answer }
    ),
    projectRecord: native.projectRecord ?? (recordLostAt === undefined ? "none" : "lost"),
    listWasAsked: native.wholeListAsked && !isNew,
    ...(setup.handledBefore === undefined ? {} : { handledBefore: setup.handledBefore }),
    isNew,
  };
  showOwed();
  for (const saved of owed.filter(isAnswerOwed))
    if (saved.debt.delivery !== undefined) payAgain(saved, saved.debt.delivery);

  return {
    host,
    options,
    firstList: firstList.promise,
    change: (wanted, handOn) =>
      inOrder(async () => {
        const wishes = wanted.filter(({ topic }) => topic !== "");
        const refused = wanted.flatMap(({ topic }) => (topic === "" ? [topic] : []));
        if (wishes.length === 0) return { refused };
        const { step, changes } = stepOfWishes(await view(), wishes, newId);
        await keep(step);
        handOn(changes);
        return { refused };
      }),
    tellPath(notice) {
      switch (notice.kind) {
        case "silent":
          silence("path", notice.text);
          silent.delete("presence");
          silent.delete("mail");
          refusals.clear();
          return;
        case "recovered":
          return move("path");
        default:
          return refuse(notice.text);
      }
    },
    releaseRole(role) {
      const key = roleKey(role);
      givenUpRoles.set(key, "released");
      heldRoles.delete(key);
      openClaims.delete(key);
      endRoleSilence(key);
    },
    claimRole(role) {
      const key = roleKey(role);
      if (lostRoles.delete(key)) endRoleSilence(key);
      if (givenUpRoles.get(key) === "released") givenUpRoles.set(key, "claimed");
    },
    stop() {
      const all = [...open].flatMap((entry) =>
        entry.person === undefined ||
        entry.rendered.dispatchActor?.kind !== "user" ||
        entry.mail.givenAt !== undefined
          ? []
          : [{ entry, person: entry.person }]
      );
      const placed = all.filter(({ entry }) => entry.end !== undefined);
      const waiting = all.filter(
        ({ entry }) =>
          entry.end === undefined &&
          !placed.some((other) => isSameMessage(other.entry.identity, entry.identity))
      );
      let ends: Promise<readonly StoppedMessage[]> = Promise.all(
        placed.map(({ entry, person }) => withdraw(entry, person))
      ).then((each) => each.flat());
      for (const { entry, person } of waiting) {
        ends = ends.then(async (before) => [...before, ...(await withdrawWaiting(entry, person))]);
        entry.stopping = ends;
        entry.asking.abort(new Error(STOPPED));
      }
      return ends;
    },
    async close() {
      cancelRoleWaits();
      closing.abort(new DOMException(CLOSED, "AbortError"));
      await Promise.allSettled([...queued].map((placed) => placed.takeBack()));
      await Promise.allSettled(writes);
    },
  };
}
