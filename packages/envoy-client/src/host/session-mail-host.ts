import { AGENT_INPUT_IN_FAMILY, parseAgentInputSubject } from "@legion/contracts/envoy-native";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  type RenderInboundResult,
  renderInbound,
} from "../delivery";
import type { DispatchClientOptions } from "../dispatch-http";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type {
  RoleGiven,
  RoleName,
  RoleWord,
  SessionGiven,
  SessionMailHost,
  SessionMailOptions,
  TopicChange,
} from "../native/host";
import { type DispatchAnswerEnd, sendDispatchAnswer } from "./dispatch-answer";
import { isOwnSubject } from "./follows";
import { deliveryTarget, frameIdentity } from "./frame-identity";
import {
  attemptKey,
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  isSameMessage,
  MAY_BE_A_REPEAT,
} from "./identity";
import { wasTakenBack } from "./legacy-takeover";
import {
  type BeginCommand,
  bound,
  COMMAND_LATE_REPLY,
  COMMAND_START_LIMIT_MS,
  type CompletionFacts,
  createDeliveryCoordinator,
  savesOnce,
  StartRefusedError,
  type StoreHold,
} from "./record-delivery";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type Debt,
  type DeliveryWork,
  type DispatchAnswer,
  type DurableEffect,
  type HostRecord,
  hostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type ImportedOutcome,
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
} from "./records-native";
import { savedFollows } from "./saved-follows";
import {
  missingMailNotice,
  type NativeStep,
  oldPathNotice,
  stepOfNews,
  stepOfWishes,
  topicOrder,
  wholeListStep,
} from "./session-mail-news";
import {
  COMMAND_NOT_RUN,
  changesAnsweredWords,
  changesSilentWords,
  GIVEN_AGAIN,
  gapWords,
  HANDLED_ELSEWHERE,
  type Loss,
  lossWords,
  movingWords,
  PUT_BACK,
  RECORD_LOST,
  roleGapWords,
  roleWords,
  silentWords,
  startOf,
  statusWords,
  unreadableWords,
} from "./session-mail-words";

/** How long a person's message waits for Dispatch's word, from its arrival at the host. */
export const PERSON_WAIT_MS = 60_000;
const AGAIN_MS = 5_000;

/** The harness can never show this message. The host then refuses it for good. */
export class NeverShownError extends Error {
  override readonly name = "NeverShownError";
}

class CommandLateError extends Error {
  override readonly name = "CommandLateError";
}

export interface HostLine {
  /** What the harness's store finds the line by after a crash. It is saved with the line. */
  readonly identity: HandledIdentity;
  readonly text: string;
}

export interface HostMessage {
  /** What the harness's store finds the message's line by after a crash. It is saved with the line. */
  readonly identity: HandledIdentity;
  readonly rendered: RenderInboundResult;
  /** The verified subject on which it was published. A subagent's own address stands here. */
  readonly subject: string;
  readonly role?: RoleName | undefined;
  /** True only by the verified origin, and never by the words, the sender or the source. */
  readonly isDaemonInstruction: boolean;
  readonly lines: readonly string[];
  readonly startsTurn: boolean;
}

/** "taken": out of the harness's queue, unseen. "seen": in the conversation. "not-known": it can still come. */
export type TakenBack = "taken" | "seen" | "not-known";

export interface Placed<Effect> extends DeliveryWork<Effect> {
  readonly takeBack: () => Promise<TakenBack>;
}

export type Acceptance =
  /** Dispatch let this session take the attempt. `delivery` has the words that Dispatch holds now. */
  | { readonly kind: "taken"; readonly delivery: DispatchDelivery }
  /** Another take of the message stands: it shows, and nothing of it runs. */
  | { readonly kind: "card" }
  | { readonly kind: "ended"; readonly outcome: ConfirmedOutcome };

export type PersonEnd =
  | { readonly kind: "conversation"; readonly effect: DurableEffect }
  | {
      readonly kind: "answered-side-question" | "answered-command";
      readonly result: DeliveryReplyArgs;
    };

/** What only the harness can do. No method decides what is a repeat, what is handled or what may start. */
export interface SessionMailHarness {
  /** `effect` answers once the message is durable in the conversation. It rejects with a `NeverShownError` where it never can be. */
  show(message: HostMessage): Placed<DurableEffect>;
  /** Puts a line of the host into the conversation. It stops no turn. */
  note(line: HostLine): Placed<DurableEffect>;
  /** Whether a person wrote this directly to the session, so that it is a turn or a command of theirs. */
  isPersonsTurn(
    rendered: RenderInboundResult
  ): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery };
  isCommand(text: string): boolean;
  /**
   * Asks Dispatch for the attempt until it answers or `signal` is aborted. An attempt that this
   * session took before is taken, whether an earlier process or another copy asked for it.
   */
  accept(delivery: DispatchDelivery, signal: AbortSignal): Promise<Acceptance>;
  /**
   * Carries out an accepted message. It awaits `begin` right before a command starts. Where `begin`
   * rejects, nothing starts, and `effect` rejects with the same error.
   */
  carryOut(
    message: HostMessage & { readonly delivery: DispatchDelivery },
    begin: BeginCommand
  ): Placed<PersonEnd>;
  /** What Dispatch holds already for an attempt whose command had started, or nothing. */
  findAnswer(
    delivery: DispatchDelivery,
    signal: AbortSignal
  ): Promise<ConfirmedOutcome | undefined>;
  /** Posts the answer once. */
  post(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    client: DispatchClientOptions
  ): Promise<void>;
  /** Whether an earlier process, or a step without an end, may have shown this message. */
  mayHaveSeen(identity: HandledIdentity): Promise<boolean>;
  /** Whether the agent has read this row. On Claude Code only a row that a request carried. */
  wasRead(row: RowReference): Promise<boolean>;
  /** What the sender reads for a message that a release without records had shown. */
  readonly shownBeforeRecords: string;
}

/**
 * Two times from the library's `status()`. Each is that of a call that went out, so neither is too
 * late. The library keeps them in memory alone.
 */
export interface MailTimes {
  /** The last call whose answer confirmed this program's own list of topics. */
  readonly listConfirmedAt?: number;
  /** By the session whose mailbox it is: the last call that showed nothing there that this host lacks. */
  readonly nothingMissingAt?: ReadonlyMap<string, number>;
}

export interface SessionMailHostSetup {
  readonly binding: Binding;
  readonly records: ConfirmedHostRecords;
  readonly harness: SessionMailHarness;
  readonly hold: StoreHold;
  /** For how long, in all, `hold` has seen the store not answer. */
  readonly storeSilentMs: () => number;
  readonly clock: NativeClock;
  readonly log: (line: string) => void;
  readonly newId?: (() => string) | undefined;
  /** This program starts the session's id for the first time, on an empty conversation. */
  readonly startsFirst: boolean;
  /**
   * What stood beside the conversation before the adapter took it over: its record, none, or none
   * although the conversation has a line that came by native.
   */
  readonly record: "kept" | "gone" | "gone-beside-native-lines";
  /** What the `end` of the session before gave. It stands in the record from the first start on. */
  readonly handledBefore?: readonly string[] | undefined;
  /**
   * The replaced sessions that this process ended itself. What it may have shown of theirs it knows
   * by `mayHaveSeen`. Mail of every other one may have been shown by a process that is gone.
   */
  readonly endedHere?: readonly string[] | undefined;
  /** Absent, as each of its times, while the library does not give them. */
  readonly mailTimes?: (() => MailTimes) | undefined;
}

export interface StoppedMessage {
  readonly delivery: DispatchDelivery;
  readonly end: "not-run" | "not-known";
}

export interface OpenSessionMail {
  readonly host: SessionMailHost;
  readonly options: SessionMailOptions;
  /** The session's first list of topics stands in this process. Before it no subagent may send. */
  readonly firstList: Promise<void>;
  /** Saves changes of topics. The caller then hands them to the library. */
  change(wanted: readonly Omit<TopicChange, "id">[]): Promise<readonly TopicChange[]>;
  /**
   * What the path controller says while no transport runs, in the words that the agent reads. It has
   * to go to the same open host as the library's words, or one outage is told twice.
   */
  tellPath(notice: {
    readonly kind: "unknown" | "unavailable" | "silent" | "recovered";
    readonly text: string;
  }): void;
  /** Takes back a person's direct messages for a Stop, and says of each what is known. */
  stop(): Promise<readonly StoppedMessage[]>;
  close(): void;
}

/** Who told that no messages arrive: the path controller, the library's heartbeat, or its mail. */
type SilentSide = "path" | "presence" | "mail";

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
  readonly elsewhere?: "yes" | "maybe" | undefined;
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

/** `start` of a role's gap is the time before which its messages may be missing. */
interface Gap extends Loss {
  readonly given: GapGiven;
  readonly gapId: string;
  readonly lineId: string;
  readonly admit: () => void;
}

interface GapLine {
  readonly gaps: [Gap, ...Gap[]];
  /** Absent while the words are not made. */
  placing:
    | { readonly withdrawn: AbortController; placed?: Placed<DurableEffect> | undefined }
    | undefined;
  saved: Promise<void>;
}

const LATE = { kind: "late" } as const;
const INVALID_DELIVERY = "Invalid Dispatch targeted delivery frame";
const STOPPED = "a person stopped the session before the agent had this message";
const WITHDRAWN: ConfirmedOutcome = { kind: "withdrawn", shown: false, reason: STOPPED };
const BEFORE_START = "before this start";
const LINE_DIGEST = digestOfWords("a line of the host");
const NOT_SENT: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, command_outcome: "not_sent" };
const NOT_IN_TIME: DeliveryReplyArgs = { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" };
/**
 * Dispatch refuses a reply that names an outcome for an attempt that it did not let this session
 * take, and it has no word for an unknown one. A follow-up also shows below an earlier answer.
 */
const NOT_RUN_NOW: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, followUp: true };

const isAnswerOwed = (owed: OwedPayload): owed is OwedAnswer => owed.debt.kind === "answer";

const owedAnswer = ({ owed }: RecordView, identity: HandledIdentity): OwedAnswer | undefined =>
  owed.filter(isAnswerOwed).find(({ identity: held }) => isSameMessage(held, identity));

const roleKey = ({ role, project }: RoleName): string => JSON.stringify([project, role]);

/** Losses of one role, or of one mailbox, are one news as long as the agent has read of none. */
function sharedNews(given: GapGiven): string | undefined {
  if ("role" in given) return `role:${roleKey(given.role)}`;
  const { kind, session, mailbox_id } = given.gap;
  return kind === "lost" ? JSON.stringify([session, mailbox_id]) : undefined;
}

function mailOf(given: MessageGiven): Mail {
  const { mail } = given;
  const copy = {
    storedAt: mail.first_at,
    digest: mail.publication_digest,
    subject: mail.origin_subject,
    project: mail.origin_project,
    body: mail.body,
  };
  return given.kind === "copy"
    ? {
        ...copy,
        id: given.mail.copy,
        role: given.role,
        isOwnMailbox: false,
        isMarkedRepeat: given.mail.repeat,
      }
    : {
        ...copy,
        id: given.mail.message_id,
        isOwnMailbox: given.from === undefined,
        from: given.from,
        elsewhere: given.handledElsewhere,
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

/** Runs each step after the one before it, also where that one failed. */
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
  /**
   * What is not handled yet, by its name, with the time from which mail may be missing if it never is.
   * What an earlier process left counts until this one has handled mail of its own mailbox, since
   * Envoy gives the older open mail before that.
   */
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

  const ask = <Answer extends { readonly kind: string }>(
    question: () => Promise<Answer | Unavailable>
  ): Promise<Answer> =>
    hold.ask<Answer>(
      async () => {
        try {
          return await question();
        } catch (error) {
          return { kind: "unavailable", reason: messageFor(error) };
        }
      },
      (work) => bound(work, closing.signal)
    );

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
    await ask(savesOnce(setup.records, binding, saved));
  };

  const sentAgain = new Set<HandledIdentity>();
  const records: ConfirmedHostRecords = {
    capability: "confirmed",
    read: (requested) => setup.records.read(requested),
    findRow: (requested, identity) => setup.records.findRow(requested, identity),
    confirmRow: (requested, row) => setup.records.confirmRow(requested, row),
    append: (requested, batch) => setup.records.append(requested, batch),
    async findRepeat(requested, identity, at) {
      if ([...sentAgain].some((held) => isSameMessage(held, identity))) return { kind: "absent" };
      const row = await setup.records.findRepeat(requested, identity, at);
      if (lostAt === undefined || row.kind !== "found") return row;
      if (row.seenAt !== undefined && row.seenAt > lostAt) return row;
      return (await harness.wasRead(row.value)) ? row : { kind: "absent" };
    },
  };
  const coordinator = createDeliveryCoordinator({ records, now, recordId: newId, hold });

  const failed = (what: string, error: unknown): void => {
    if (!closing.signal.aborted) log(`envoy: ${what}: ${messageFor(error)}`);
  };
  const again = (what: string, error: unknown, run: () => void): void => {
    failed(what, error);
    if (!closing.signal.aborted) clock.setTimer(AGAIN_MS, run);
  };

  const lineIdentity = (eventId: string, ...moreEventIds: string[]): HandledIdentity => ({
    sessionId,
    source: "envoy",
    sessionMail: true,
    sender: "envoy",
    // The words of a gap depend on times that a kill loses, and the digest is a part of each name.
    // So it is the same for all lines, and a line is known by what it tells of.
    wordsDigest: LINE_DIGEST,
    eventId,
    ...(moreEventIds.length === 0 ? {} : { moreEventIds }),
  });

  const line = (
    identity: HandledIdentity,
    place: () => Placed<DurableEffect>,
    signal = closing.signal
  ): SettledWork =>
    coordinator.deliver({
      binding,
      identity,
      signal,
      effect: () => shownAs(place(), inConversation),
      facts: () => readingFacts(),
    });

  const note = (text: string): void => {
    const placed = harness.note({ identity: lineIdentity(newId()), text });
    placed.admitted.catch(() => undefined);
    placed.effect.catch((error: unknown) => failed("a line was not shown", error));
  };

  const showing = new Map<string, Promise<void>>();
  const show = async (notice: Notice): Promise<void> => {
    const identity = lineIdentity(notice.id);
    try {
      const work = line(identity, () => harness.note({ identity, text: notice.text }));
      const effect = effectOf(await work.effect);
      await append({ kind: "notice-shown", payload: { noticeId: notice.id, effect } });
    } finally {
      showing.delete(notice.id);
    }
  };
  const drain = async (): Promise<void> => {
    for (const notice of (await view()).native.notices.values()) {
      if (showing.has(notice.id)) continue;
      const shown = show(notice);
      showing.set(notice.id, shown);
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
  const oweLine = (id: string, text: string): void => {
    owe({ notices: [{ id, text }] }).catch((error: unknown) =>
      failed("a line that the agent is owed was not saved", error)
    );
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
            await append({ kind: "native-session", payload: { notices: [{ id, text }] } });
            await drain();
            await showing.get(id);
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

  const savedAnswers = new WeakMap<SettledWork, PromiseWithResolvers<undefined>>();
  const savedAnswer = (work: SettledWork): PromiseWithResolvers<undefined> => {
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
    person !== undefined && harness.isCommand(person.body);
  const asksDispatch = (entry: OpenMail): boolean =>
    entry.person !== undefined &&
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
    const message = messageOf(entry);
    let tellNotRun: (() => Promise<unknown>) | undefined;
    if (person !== undefined) {
      const word = asksDispatch(entry) ? await askDispatch(entry, person) : undefined;
      if (entry.stopped !== undefined) return undefined;
      entry.signal.throwIfAborted();
      if (word?.kind === "ended") return atOnce(word.outcome);
      if (word?.kind === "taken") {
        const { delivery } = word;
        if (!harness.isCommand(delivery.body) || (entry.mayRun && isCommand(entry))) {
          const carried = harness.carryOut({ ...message, delivery }, beginInTime(entry, begin));
          entry.placed = carried;
          return shownAs(carried, (end) =>
            end.kind === "conversation"
              ? inConversation(end.effect)
              : saveAndSend(entry, delivery, end.result, end.kind)
          );
        }
        tellNotRun = () => saveAndSend(entry, delivery, NOT_SENT);
      } else if (
        isCommand(entry) &&
        // Dispatch lets no session take what was sent to one that it replaced, so nobody else answers.
        (word?.kind !== "card" || entry.recipient !== sessionId)
      )
        tellNotRun = () => saveAndSend(entry, person, NOT_RUN_NOW);
    }
    const shown = harness.show(message);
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
      if (error instanceof NeverShownError) return end(refusedFor(error.message));
      if (error instanceof CommandLateError && person !== undefined)
        return end(saveAndSend(entry, person, NOT_IN_TIME));
      if (error instanceof StartRefusedError && !entry.isLeaving) {
        if (error.isTakenBack)
          return end({ kind: "withdrawn", shown: false, reason: error.message });
        if (person !== undefined) return end(recover(entry, person).effect);
      }
      admitted.reject(error);
      effect.reject(error);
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

  /** What an operator gives again has ended once already, so its age says nothing about open mail. */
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

  const known = async ({ mail }: OpenMail): Promise<RoleWord> => {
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
  ): Promise<RoleWord> => {
    const { identity, owed, person, rendered, signal } = entry;
    const isRejected = rendered.rejectedDelivery !== undefined;
    if (owed !== undefined) {
      if (owed.debt.delivery !== undefined || person === undefined)
        return isRejected ? "never" : known(entry);
      const debt = { ...owed.debt, delivery: person };
      const adopted = { ...owed, debt, ...factsOf(entry) };
      await append({ kind: "owed", payload: adopted });
      payAgain(adopted, person);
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
              tellHidden: () => saveAndSend(entry, person, { error: harness.shownBeforeRecords }),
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
  ): Promise<RoleWord> => {
    const { identity, mail, person, rendered, signal } = entry;
    const current = await view();
    if (wasTakenBack(current, [], identity)) return known(entry);
    const again = lineIdentity(`given-again:${mail.id}:${givenAt}`);
    const work = line(
      again,
      () => {
        const placed = harness.show({ ...messageOf(entry), identity: again });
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

  const prepare = async (entry: OpenMail): Promise<"handled-before" | undefined> => {
    const { identity, mail, person } = entry;
    await checked;
    const current = await view();
    entry.owed = owedAnswer(current, identity);
    const isUnseen =
      entry.owed === undefined &&
      decideDelivery(current, identity, undefined, now()).kind === "unseen";
    if (isUnseen && mail.givenAt === undefined && current.native.messageIds.has(mail.id))
      return "handled-before";
    const isFromBeforeLoss = lostAt !== undefined && mail.storedAt <= lostAt;
    const isFromAnotherProcess =
      mail.from !== undefined && setup.endedHere?.includes(mail.from) !== true;
    entry.mayRun =
      mail.elsewhere === undefined &&
      mail.givenAt === undefined &&
      !isFromAnotherProcess &&
      !isFromBeforeLoss;
    if (mail.givenAt !== undefined) entry.lines = [GIVEN_AGAIN];
    else if (mail.elsewhere === "yes") entry.lines = [HANDLED_ELSEWHERE];
    else if (
      mail.elsewhere === "maybe" ||
      mail.isMarkedRepeat ||
      isFromAnotherProcess ||
      isFromBeforeLoss ||
      (await harness.mayHaveSeen(identity))
    )
      entry.lines = [MAY_BE_A_REPEAT];
    if (person === undefined || !asksDispatch(entry)) return undefined;
    const hasOpenCopy =
      [...open].some((other) => other !== entry && other.person?.id === person.id) ||
      current.owed.some((owed) => isAnswerOwed(owed) && owed.identity.person?.id === person.id);
    if (!hasOpenCopy && isUnseen) void askDispatch(entry, person);
    return undefined;
  };

  /** Envoy also puts mail for a replaced session into this one's own mailbox, and gives no `from` with it. */
  const recipientOf = ({ from, subject }: Mail): string =>
    replacedSessions.find((replaced) => isOwnSubject(replaced, subject)) ?? from ?? sessionId;
  const read = ({ body, subject }: Mail, recipient: string): RenderInboundResult => {
    // The renderer hides a quiet message from all but its recipient, and from each its own words.
    const rendered = renderInbound(body, recipient, subject);
    const author = rendered.dispatchActor;
    const isOwnWord = author?.kind === "session" && author.id === sessionId;
    return isOwnWord ? renderInbound(body, sessionId, subject) : rendered;
  };

  const message = async (
    mail: Mail,
    before: Promise<void>,
    admit: () => void
  ): Promise<RoleWord> => {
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
      person: harness.isPersonsTurn(rendered) ? rendered.delivery : undefined,
      recipient,
      arrivedAt,
      gone,
      asking: new AbortController(),
      signal: AbortSignal.any([closing.signal, gone.signal]),
      mayRun: false,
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
      throw error;
    } finally {
      open.delete(entry);
    }
  };

  /** Of a replaced session only what it saved itself counts: this program's times are not about it. */
  const missingIn = (session: string, { native }: RecordView): MissingSince => {
    if (session !== sessionId) {
      const replaced = native.replaced.find((other) => other.session === session);
      return replaced && missingSince(replaced);
    }
    const times = setup.mailTimes?.();
    return missingSince({
      ...native,
      listConfirmedAt: times?.listConfirmedAt ?? native.listConfirmedAt,
      nothingMissingAt: times?.nothingMissingAt?.get(sessionId),
    });
  };
  const gapOf = (given: GapGiven, current: RecordView, admit: () => void): Gap => {
    if ("role" in given) {
      const { role, at } = given;
      const gapId = `role:${roleKey(role)}:${at}`;
      const start = { since: at, orEarlier: false };
      return { given, gapId, lineId: `gap:${gapId}`, admit, start, followsSlept: false };
    }
    const { gap } = given;
    const gapId = JSON.stringify([
      gap.kind,
      gap.session,
      gap.mailbox_id,
      gap.last_lost?.toString() ?? null,
      gap.since,
      gap.to ?? null,
    ]);
    return {
      given,
      gapId,
      lineId: gap.kind === "went_back" ? oldPathNotice(gap.session) : `gap:${gapId}`,
      admit,
      start: startOf(gap, missingIn(gap.session, current)),
      followsSlept: gap.followsSlept === true,
    };
  };
  const gapText = (gaps: GapLine["gaps"], current: RecordView): string => {
    const [{ given }] = gaps;
    if ("role" in given)
      return roleGapWords(given.role, Math.max(...gaps.map(({ start }) => start.since)));
    if (given.gap.kind !== "lost") return gapWords(given.gap, sessionId);
    return lossWords(given.gap.session, gaps, {
      sessionId,
      topics: topicOrder(sessionId, savedFollows(current).state?.topics ?? []),
      replacesOthers: current.native.replaced.length > 0,
    });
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
      const placing: NonNullable<GapLine["placing"]> = { withdrawn };
      told.placing = placing;
      const work = line(
        identity,
        () => {
          withdrawn.signal.throwIfAborted();
          const placed = harness.note({ identity, text: detail });
          placing.placed = placed;
          return placed;
        },
        AbortSignal.any([closing.signal, withdrawn.signal])
      );
      const admitAll = (): void => {
        for (const { admit } of gaps) admit();
      };
      void work.admitted.then(admitAll, () => undefined);
      try {
        const effect = effectOf(await work.effect);
        return await append(
          ...gaps.map(({ gapId, followsSlept }) => ({
            kind: "gap" as const,
            payload: { gapId, effect, detail, ...(followsSlept ? { followsSlept } : {}) },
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
  const hasLine = async ({ lineId }: Gap, current: RecordView): Promise<boolean> => {
    const identity = lineIdentity(lineId);
    if (decideDelivery(current, identity, undefined, now()).kind !== "unseen") return true;
    return (await ask(() => records.findRepeat(binding, identity, now()))).kind === "found";
  };

  const untold = new Map<string, GapLine>();
  // A gap waits for the line of each gap before it, so it may join only the line of an earlier one.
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
      if (current.gaps.has(gap.gapId)) return undefined;
      const shared = sharedNews(given);
      // A gap whose line stood before a kill is told already, and would make a new one count as told.
      const key = shared === undefined || (await hasLine(gap, current)) ? undefined : shared;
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
      const id = `unreadable:${given.messageId}`;
      if ((await view()).native.noticeIds.has(id)) return "handled-before";
      await owe({ notices: [{ id, text: unreadableWords(given) }] });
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
    const current = await view();
    const isKnown =
      owedAnswer(current, identity) !== undefined ||
      decideDelivery(current, identity, undefined, now()).kind !== "unseen";
    if (isKnown) return [];
    entry.stopped = WITHDRAWN;
    await append({
      kind: "completion",
      payload: {
        identity,
        confirmation: "confirmed",
        outcome: WITHDRAWN,
        ...factsOf(entry),
      },
    });
    return [{ delivery: person, end: "not-run" }];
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
    const isTaken = word === "taken";
    const outcome: ConfirmedOutcome = isTaken
      ? WITHDRAWN
      : { kind: "stop-not-known", shown: false, answer: answerOf(person) };
    entry.stopped = outcome;
    entry.asking.abort(new Error(STOPPED));
    end(outcome);
    await settled(work);
    return [{ delivery: person, end: isTaken ? "not-run" : "not-known" }];
  };

  const lossNews = (at: number): NativeSessionPayload => ({
    recordLostAt: at,
    notices: [{ id: `record-lost:${at}`, text: RECORD_LOST }],
  });
  const lastHandled = async (messageId: string): Promise<void> => {
    const { messageIds, recordLostAt } = (await view()).native;
    if (messageIds.has(messageId)) return;
    const repeats = [messageId];
    if (recordLostAt !== undefined && (setup.record !== "kept" || messageIds.size === 0))
      await append({ kind: "native-session", payload: { repeats } });
    else if (setup.record !== "kept") {
      lostAt = openedAt;
      await owe({ repeats, ...lossNews(openedAt) });
    } else await owe({ repeats, notices: [{ id: `put-back:${messageId}`, text: PUT_BACK }] });
  };

  // A connection can stand, and a heartbeat can be answered, while the session's mail still stands
  // still. So messages arrive again only once each side that told a silence has told its end.
  const silent = new Set<SilentSide>();
  const silence = (side: SilentSide, text: string): void => {
    if (silent.size === 0) note(text);
    silent.add(side);
  };
  const move = (side: SilentSide): void => {
    if (silent.delete(side) && silent.size === 0) note(movingWords());
  };
  let isWithoutRights = false;
  const pendingRoles = new Set<string>();

  const host: SessionMailHost = {
    async give(given) {
      isWithoutRights = false;
      const before = lane;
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
      } finally {
        admit();
      }
      reply();
    },

    tell(role, notice) {
      const key = roleKey(role);
      switch (notice.kind) {
        case "silent":
          return note(silentWords(notice.since, role.role));
        case "answers":
          return note(movingWords(role.role));
        case "held":
          if (pendingRoles.delete(key)) note(roleWords(role, notice));
          return;
        case "pending":
          pendingRoles.add(key);
          return note(roleWords(role, notice));
        case "newer":
          return oweLine(`newer:${notice.mail.copy}`, roleWords(role, notice));
        case "unreadable":
          return oweLine(`role-unreadable:${notice.copy}`, roleWords(role, notice));
        case "lost":
        case "not-allowed":
          pendingRoles.delete(key);
          putOff((mail) => mail.role !== undefined && roleKey(mail.role) === key);
          return oweLine(newId(), roleWords(role, notice));
        default:
          return oweLine(newId(), roleWords(role, notice));
      }
    },

    tellSession(notice) {
      switch (notice.kind) {
        case "last-handled":
          checked = lastHandled(notice.messageId).catch((error: unknown) =>
            failed("the last handled message was not checked", error)
          );
          return;
        case "project-gone":
          // The line on the project's return names the time for which its mail may be missing.
          for (const [name, { project }] of unhandled)
            if (project === notice.project) unhandled.delete(name);
          return putOff((mail) => mail.project === notice.project);
        case "presence-silent":
          return silence("presence", silentWords(notice.since));
        case "mail-silent":
          return silence("mail", silentWords(notice.since));
        case "presence-answers":
          isWithoutRights = false;
          return move("presence");
        case "mail-answers":
          isWithoutRights = false;
          return move("mail");
        case "changes-silent":
          return note(changesSilentWords(notice.since, notice.topics));
        case "changes-answered":
          return note(changesAnsweredWords(notice.topics));
        case "no-rights":
          if (!isWithoutRights) note(statusWords(notice));
          isWithoutRights = true;
          return;
        default:
          return note(statusWords(notice));
      }
    },

    async save(saved) {
      isWithoutRights = false;
      await inOrder(async () => {
        const step = stepOfNews(await view(), saved, openedAt, newId);
        if (step !== undefined) await keep(step);
      });
      if (saved.list !== undefined) firstList.resolve();
    },

    wholeList: () =>
      inOrder(async () => {
        const { step, answer } = wholeListStep(await view(), newId);
        await keep(step);
        return answer;
      }),
  };

  const before = await view();
  lostAt = before.native.recordLostAt;
  if (setup.record === "gone-beside-native-lines" && lostAt === undefined) {
    lostAt = openedAt;
    await append({ kind: "native-session", payload: lossNews(openedAt) });
  }
  // The library has these ids in this process alone, and Envoy gives their messages again after a kill.
  const transferred = (setup.handledBefore ?? []).filter((id) => !before.native.messageIds.has(id));
  if (transferred.length > 0)
    await append({ kind: "native-session", payload: { repeats: transferred } });
  if (setup.startsFirst && savedFollows(before).state === undefined)
    await append({ kind: "follow-change", payload: { operation: "replace", topics: [] } });
  const { native, owed } = await view();
  const { connectedAt, list, pathChangeSaved, recordLostAt } = native;
  // After a loss nobody knows the first connection, but each list that was saved since then is newer
  // than the loss. So that time can be too early, and never too late.
  const listConfirmedAt =
    native.listConfirmedAt ?? (connectedAt === "not-known" ? recordLostAt : connectedAt);
  replacedSessions = native.replaced.map(({ session }) => session);
  if (native.oldestOpenStoredAt !== undefined)
    unhandled.set(BEFORE_START, { storedAt: native.oldestOpenStoredAt });
  const isNew = setup.startsFirst && list === undefined;
  const owesLostProjects =
    recordLostAt !== undefined && !native.noticeIds.has(missingMailNotice(recordLostAt));
  const options: SessionMailOptions = {
    changes: [...native.changes.values()],
    ...(list === undefined
      ? {}
      : {
          savedList: {
            topics: list.topics,
            at: { ...list.at, listSeq: BigInt(list.at.listSeq) },
          },
          ...(listConfirmedAt === undefined ? {} : { listConfirmedAt }),
        }),
    ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
    replaced: native.replaced.map(({ session, answer }) =>
      answer === undefined ? { session } : { session, answer: answer.answer }
    ),
    projectRecord: owesLostProjects ? "lost" : (native.projectRecord ?? "none"),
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
    change: (wanted) =>
      inOrder(async () => {
        const changes = wanted.map((change) => ({ id: newId(), ...change }));
        if (changes.length > 0) await keep(stepOfWishes(await view(), changes));
        return changes;
      }),
    tellPath(notice) {
      switch (notice.kind) {
        case "silent":
          silence("path", notice.text);
          // No transport runs then, so a library that told its own never tells the end of it.
          silent.delete("presence");
          silent.delete("mail");
          return;
        case "recovered":
          return move("path");
        default:
          return note(notice.text);
      }
    },
    stop() {
      const all = [...open].flatMap((entry) =>
        entry.person === undefined || entry.mail.givenAt !== undefined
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
    close: () => closing.abort(new Error("the session's mail host is closed")),
  };
}
