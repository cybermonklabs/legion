import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  type DeliveryCapability,
  type Envelope,
} from "@legion/contracts";
import type {
  CanonicalScope,
  SessionHandledElsewhere,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  inboundTimestamp,
  isPersonsTurn,
  type RenderInboundResult,
  renderInbound,
} from "../delivery";
import type { DispatchClientOptions } from "../dispatch-http";
import { LoggableError, messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { HostWord, MailStatus, RoleGiven, RoleName } from "../native/host";
import type { TopicChange } from "../native/session-news";
import { hasLost } from "../project-record";
import {
  type AnswerDebt,
  type AnswerKind,
  isAnswerOwed,
  type OwedAnswer,
  owedAnswer,
} from "./dispatch-answer";
import { isOtherSessionsSubject, isOwnSubject } from "./follows";
import { frameIdentity } from "./frame-identity";
import type { HeldMessages } from "./held-messages";
import {
  attemptKey,
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  isSameAttempt,
  isSameMessage,
  MAY_BE_A_REPEAT,
  mayRepeat,
  SHOWN_BEFORE_UPDATE_REFUSAL,
} from "./identity";
import { wasTakenBack } from "./legacy-takeover";
import { createNativeRemovals, type NativeRemovalHost } from "./native-removals";
import { answerKindOf, createOwedAnswers, NOT_RUN_NOW, STOPPED } from "./owed-answers";
import {
  type BeginCommand,
  bound,
  COMMAND_LATE_REPLY,
  type CompletionFacts,
  createDeliveryCoordinator,
  isStartLate,
  StartRefusedError,
  type StartWait,
  type StoreHold,
  savesOnce,
} from "./record-delivery";
import {
  type Binding,
  type CompletionPayload,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type Debt,
  type DeliveryWork,
  type DurableEffect,
  type HostRecordKind,
  type HostRecordPayloads,
  hostRecord,
  type ImportedOutcome,
  InvalidRecordError,
  type OwedPayload,
  projectRecords,
  type RecordView,
  type Unavailable,
} from "./records";
import {
  type MissingSince,
  missingSince,
  type NativeSessionPayload,
  type Notice,
  newsOf,
} from "./records-native";
import { type Removals, removalRequest } from "./removals";
import { inConversation, refusedFor, savedCardOf } from "./saved-card";
import { asksNow, relayHadNoTopic, savedFollows } from "./saved-follows";
import type { SessionGiven, SessionMailHost, SessionMailOptions } from "./session-mail";
import {
  changedOnRelay,
  hasHandledMail,
  type ListedTopics,
  linesOfNames,
  linesOfWishes,
  listOfLibraryAfter,
  lossNotice,
  lostProjectsNotice,
  type NativeLine,
  type OwnAsks,
  recordLost,
  savedListOf,
  showsLostRecord,
  splitByAsk,
  stepOfNews,
  topicOrder,
  wholeListStep,
} from "./session-mail-news";
import {
  COMMAND_NOT_RUN,
  changesAnsweredWords,
  changesSilentWords,
  ciEventWords,
  daemonLines,
  GIVEN_AGAIN,
  gapWords,
  HANDLED_ELSEWHERE,
  LOST_OR_PUT_BACK,
  type Loss,
  lossWords,
  PUT_BACK,
  roleGapWords,
  startOf,
  statusWords,
  tellsLoss,
  unreadableRoleWords,
  unreadableWords,
} from "./session-mail-words";
import { isOutageNotice, roleKey, type SessionOutage } from "./session-outage";
import { createSessionRoles } from "./session-roles";

const PERSON_WAIT_MS = 60_000;
const AGAIN_MS = 5_000;
const NEXT_SAVE_WITHIN_MS = 1_000;
export const STOP_SAVES_WITHIN_MS = AGENT_STREAM_INTERRUPT_ANSWER_MS - 1_000;
const STOP_LEARNS_WITHIN_MS = STOP_SAVES_WITHIN_MS - 1_500;
const CLOCK_MARGIN_MS = 5 * 60_000;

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
  readonly lines: readonly string[];
  readonly startsTurn: boolean;
}

const QUIET_CARDS_MAX = 4;

export interface HandedOn {
  readonly showsHere: boolean;
  readonly taken: Promise<string>;
}

export type TakenBack = "taken" | "seen" | "not-known";

export interface Placed<Effect> extends DeliveryWork<Effect> {
  readonly takeBack: (forStop?: boolean) => Promise<TakenBack>;
  takeUnrun?(): Promise<boolean>;
}

export type Acceptance =
  | { readonly kind: "taken"; readonly delivery: DispatchDelivery }
  | { readonly kind: "card" }
  | { readonly kind: "ended"; readonly outcome: ConfirmedOutcome };

export interface PersonMessage extends HostMessage {
  readonly delivery: DispatchDelivery;
}

export type PersonEnd =
  | { readonly kind: "conversation"; readonly effect: DurableEffect }
  | { readonly kind: AnswerKind; readonly result: DeliveryReplyArgs }
  | { readonly kind: "stopped"; readonly end: StopEnd };

export interface SessionMailHarness {
  readonly stopWords: Readonly<Record<StopEnd, string>>;
  showsEveryEvent?(): boolean;
  handOn?(
    message: HostMessage & {
      readonly body: string;
      readonly storedAt: number;
    }
  ): HandedOn | undefined;
  show(
    message: HostMessage,
    begin: () => Promise<void>,
    owe?: () => Promise<void>
  ): Placed<DurableEffect>;
  note(line: HostLine): Placed<DurableEffect>;
  isCommand(text: string): boolean;
  accept(
    delivery: DispatchDelivery,
    signal: AbortSignal,
    rendered: RenderInboundResult,
    isNew: () => Promise<boolean>
  ): Promise<Acceptance>;
  carryOut(message: PersonMessage, begin: BeginCommand): Placed<PersonEnd>;
  takeOver?(identity: HandledIdentity): Placed<DurableEffect> | undefined;
  findAnswer(
    delivery: DispatchDelivery,
    signal: AbortSignal
  ): Promise<ConfirmedOutcome | undefined>;
  post(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    client: DispatchClientOptions
  ): Promise<void>;
  readonly knowsHandOver?: ((identity: HandledIdentity) => boolean) | undefined;
  mayHaveSeen(identity: HandledIdentity): Promise<boolean>;
  mayHaveTaken?(delivery: DispatchDelivery, attempts: readonly number[]): Promise<boolean>;
  isUnread?(line: DurableEffect): Promise<boolean>;
  stillHandling(identity: HandledIdentity): Promise<ConfirmedOutcome> | undefined;
}

export type MailTimes = Pick<MailStatus, "listConfirmedAt" | "nothingMissingAt">;

export type HandledBefore = readonly string[] | "not-known";

export interface OpenRecord {
  readonly binding: Binding;
  readonly records: ConfirmedHostRecords;
}

export interface HeldMail {
  readonly reporter: Pick<HeldMessages, "holds" | "queued">;
  readonly rowsInRecords: boolean;
}

export interface SessionMailHostSetup extends OpenRecord {
  readonly harness: SessionMailHarness;
  readonly hold: StoreHold;
  readonly held?: HeldMail | undefined;
  readonly outage: SessionOutage;
  readonly claimRole: (role: RoleName, previous?: string) => void;
  readonly roleAnswered: (role: RoleName, isHeld: boolean) => void;
  readonly awaitsRole?: ((role: RoleName) => boolean) | undefined;
  readonly note: UnsavedNote;
  readonly clock: NativeClock;
  readonly clockOffset: () => number | undefined;
  readonly log: (line: string) => void;
  readonly newId?: (() => string) | undefined;
  readonly startsFirst: boolean;
  readonly isRecordNew?: boolean | undefined;
  readonly hasNoPast?: boolean | undefined;
  readonly handledBefore?: HandledBefore | Promise<HandledBefore> | undefined;
  readonly earlierHere?: readonly string[] | undefined;
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>;
  readonly handOn: (changes: readonly TopicChange[]) => void;
  readonly removals?: NativeRemovalHost | undefined;
  readonly mailTimes: () => MailTimes | undefined;
  readonly takes: () => readonly DeliveryCapability[];
  readonly opening: AbortSignal;
  readonly listStands: Promise<CanonicalScope | undefined>;
  readonly turnAdmission?:
    | { readonly closed: boolean; enter(): Promise<void> | undefined }
    | undefined;
}

export type StopEnd = "not-run" | "not-known";

export interface StoppedMessage {
  readonly delivery: DispatchDelivery;
  readonly end: StopEnd;
}

export interface OpenSessionMail {
  readonly host: SessionMailHost;
  readonly options: SessionMailOptions;
  readonly removals: Pick<Removals, "connected" | "start"> | undefined;
  change(
    wanted: readonly Pick<TopicChange, "topic" | "kind">[],
    handOn: (changes: readonly TopicChange[]) => void,
    when?: "unless-asked"
  ): Promise<{ readonly refused: readonly string[] }>;
  saveAsked(asked: readonly string[]): Promise<void>;
  releaseRole(role: RoleName): void;
  tellGrant(role: RoleName, text?: string): void;
  claimUnderWay(role: RoleName): string | undefined;
  unsettled(except?: (identity: HandledIdentity) => boolean): number;
  leave(): Promise<void>;
  stop(): Promise<readonly StoppedMessage[]>;
  handBack(): Promise<Unfinished | undefined>;
  close(): Promise<void>;
}

export interface Unfinished {
  readonly ended: Promise<void>;
  untilEnded(identity: HandledIdentity): Promise<void> | undefined;
  drop(identity: HandledIdentity): Promise<void>;
  stop(): Promise<readonly StoppedMessage[]>;
  close(): Promise<void>;
}

interface Mail {
  readonly id: string;
  readonly storedAt: number;
  readonly digest: string;
  readonly subject: string;
  readonly project: string;
  readonly envelope: Envelope;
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
  arrivedAt: number;
  readonly gone: AbortController;
  readonly asking: AbortController;
  readonly signal: AbortSignal;
  mayRun: boolean;
  mayHaveBeenSeen: boolean;
  earlier: EarlierTries;
  lines: readonly string[];
  isLeaving: boolean;
  isKept: boolean;
  start: StartWait;
  asked?: Promise<Acceptance | typeof LATE>;
  work?: SettledWork;
  placed?: Placed<unknown>;
  waiting?: Placed<DurableEffect>;
  begun?: Promise<void>;
  readonly answered: ReturnType<typeof Promise.withResolvers<HostWord>>;
  end?: (outcome: ConfirmedOutcome | Promise<ConfirmedOutcome>) => void;
  stopping?: Promise<readonly StoppedMessage[]>;
  stopped?: ConfirmedOutcome | Promise<ConfirmedOutcome>;
  isSaved: boolean;
  isOwed: boolean;
  isQuiet: boolean;
  owing?: Promise<void>;
  ended: Promise<unknown>;
  owed?: OwedAnswer | undefined;
  running?: Promise<ConfirmedOutcome> | undefined;
  isHandingOn?: boolean;
}

interface EarlierTries {
  readonly isBegun: boolean;
  readonly asked: readonly number[];
}
const NO_EARLIER: EarlierTries = { isBegun: false, asked: [] };
const mayRepeatEarlier = ({ isBegun, asked }: EarlierTries): boolean => isBegun || asked.length > 0;
type SettledWork = DeliveryWork<ConfirmedOutcome | ImportedOutcome>;
interface Held {
  readonly by: "row" | "debt" | "outcome" | undefined;
  readonly current: RecordView;
  readonly owed?: OwedAnswer | undefined;
  readonly isUnfinished?: boolean;
}
interface Standing extends Omit<Held, "by"> {
  readonly by: Held["by"] | "name" | "earlier";
  readonly fate: "shown" | "refused" | "not-known" | "not-shown";
  readonly mayHaveBeenSeen: boolean;
  readonly earlier: EarlierTries;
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
    readonly at?: number | undefined;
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

interface LineToCome {
  readonly words: string;
  readonly notices: Set<string>;
}

interface GapLine {
  readonly gaps: [Gap, ...Gap[]];
  readonly toCome: LineToCome | undefined;
  readonly off: AbortSignal;
  placing: Placing | undefined;
  saved: Promise<void>;
}

interface Carried {
  readonly row: string | undefined;
  readonly off: AbortController;
  isPutOff: boolean;
  held: "never" | "now" | "before";
  isHanded: boolean;
  takeBack: () => Promise<boolean>;
  passes?: (except: (identity: HandledIdentity) => boolean) => boolean;
}

const LATE = { kind: "late" } as const;
const INVALID_DELIVERY = "Invalid Dispatch targeted delivery frame";
const CLOSED = "the session's mail host is closed";
const EARLIER_FIRST = "an earlier message has to come first";
const BEFORE_START = "before this start";
const LINE_DIGEST = digestOfWords("a line of the host");
const NOT_SENT: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, command_outcome: "not_sent" };
const NOT_IN_TIME: DeliveryReplyArgs = { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" };

const stays = (carried: Carried): void => {
  carried.isPutOff = false;
  carried.takeBack = async () => false;
};
const rowOf = (role: RoleName | undefined): string | undefined => role && roleKey(role);

function sharedNews(given: GapGiven): string | undefined {
  if ("role" in given) return `role:${roleKey(given.role)}`;
  const { kind, session, mailbox_id } = given.gap;
  return kind === "lost" ? JSON.stringify([session, mailbox_id]) : undefined;
}

function envelopeOf(given: MessageGiven): Envelope {
  const { envelope } = given;
  if (given.kind === "copy" || given.ciWithoutText === undefined) return envelope;
  const { payload: _, ...reference } = envelope;
  return {
    ...reference,
    source: "github",
    payload_summary: ciEventWords(given.ciWithoutText),
  };
}

function mailOf(given: MessageGiven): Mail {
  const { mail } = given;
  const copy = {
    storedAt: mail.first_at,
    digest: mail.publication_digest,
    subject: mail.origin_subject,
    project: mail.origin_project,
    envelope: envelopeOf(given),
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

const isRefusal = (outcome: CompletionPayload["outcome"]): boolean =>
  outcome.kind === "refused" && outcome.refusal !== undefined;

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
    takeBack: (forStop) => placed.takeBack(forStop),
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

export const lineIdentityIn =
  (sessionId: string) =>
  (eventId: string, ...moreEventIds: string[]): HandledIdentity => ({
    sessionId,
    source: "envoy",
    sessionMail: true,
    sender: "envoy",
    wordsDigest: LINE_DIGEST,
    eventId,
    ...(moreEventIds.length === 0 ? {} : { moreEventIds }),
  });

export type UnsavedNote = (
  text: string,
  line?: { readonly id?: string | undefined; readonly signal?: AbortSignal | undefined }
) => Promise<boolean>;

export function unsavedLines({
  sessionId,
  harness,
  failed,
  newId = () => crypto.randomUUID(),
}: {
  readonly sessionId: string;
  readonly harness: Pick<SessionMailHarness, "note">;
  readonly failed: (error: unknown) => void;
  readonly newId?: (() => string) | undefined;
}): UnsavedNote {
  const lineIdentity = lineIdentityIn(sessionId);
  return async (text, { id, signal } = {}) => {
    if (signal?.aborted === true) return false;
    try {
      const placed = harness.note({ identity: lineIdentity(id ?? newId()), text });
      placed.admitted.catch(() => undefined);
      signal?.addEventListener("abort", () => void placed.takeBack().catch(failed), { once: true });
      await placed.effect;
      return true;
    } catch (error) {
      failed(error);
      return false;
    }
  };
}

export async function openSessionMailHost(setup: SessionMailHostSetup): Promise<OpenSessionMail> {
  const { binding, clock, harness, held: heldMail, hold, log, outage } = setup;
  const { sessionId } = binding;
  const newId = setup.newId ?? (() => crypto.randomUUID());
  const now = (): number => Math.floor(clock.now());
  const openedAt = now();
  const closing = new AbortController();
  const note = (text: string): Promise<boolean> => setup.note(text, { signal: closing.signal });
  const giveUp = (): void => closing.abort(setup.opening.reason);
  if (setup.opening.aborted) giveUp();
  else setup.opening.addEventListener("abort", giveUp, { once: true });
  let lostAt: number | undefined;
  let replacedSessions: readonly string[] = [];
  const earlierHere = setup.earlierHere ?? [];
  let endedHere = earlierHere;
  const unhandled = new Map<string, { readonly storedAt: number; readonly project?: string }>();
  const oldestOpen = (done?: string): number | undefined => {
    let oldest: number | undefined;
    for (const [name, { storedAt }] of unhandled)
      if (name !== done && (oldest === undefined || storedAt < oldest)) oldest = storedAt;
    return oldest;
  };
  const readingFacts = (done?: string): CompletionFacts => ({
    oldestOpenStoredAt: oldestOpen(done),
    listConfirmedAt: setup.mailTimes()?.listConfirmedAt,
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

  const appendWhile = async (
    may: ((current: RecordView) => boolean) | undefined,
    ...news: readonly NewRecord[]
  ): Promise<boolean> => {
    const saved = news.map(({ kind, payload, at = now() }) =>
      hostRecord(binding, kind, payload, at, newId())
    );
    return (await ask(savesOnce(records, binding, saved, may))).kind !== "refused";
  };
  const append = async (...news: readonly NewRecord[]): Promise<void> => {
    await appendWhile(undefined, ...news);
  };

  const untilGone = ({ signal }: OpenMail, count: () => () => void): (() => void) => {
    if (signal.aborted) return () => undefined;
    const ended = count();
    signal.addEventListener("abort", ended, { once: true });
    return ended;
  };
  const waits = new Map<OpenMail, { open: number; readonly ended: () => void }>();
  const waitsForRecords = (
    entry: OpenMail | undefined,
    asks: "records" | "rows" = "records"
  ): (() => void) => {
    const isPersons = entry?.rendered.dispatchActor?.kind === "user";
    if (heldMail === undefined || entry?.person === undefined || !isPersons) return () => undefined;
    if (asks === "rows" && !heldMail.rowsInRecords) return () => undefined;
    const wait = waits.get(entry) ?? {
      open: 0,
      ended: untilGone(entry, () => heldMail.reporter.holds(entry)),
    };
    waits.set(entry, wait);
    wait.open += 1;
    return () => {
      wait.open -= 1;
      if (wait.open > 0) return;
      waits.delete(entry);
      wait.ended();
    };
  };
  const counted = async <Answer>(
    entry: OpenMail | undefined,
    answer: Promise<Answer>,
    asks?: "records" | "rows"
  ): Promise<Answer> => {
    const ended = waitsForRecords(entry, asks);
    try {
      return await answer;
    } finally {
      ended();
    }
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
      return setup.records.findRepeat(requested, identity, at);
    },
  };
  const coordinator = createDeliveryCoordinator({ records, now, recordId: newId, hold });

  const isOutsideRecord = ({ elsewhere, from, storedAt }: Mail): boolean =>
    elsewhere !== "no" ||
    (from !== undefined && !endedHere.includes(from)) ||
    (lostAt !== undefined && storedAt <= lostAt);

  const failed = (what: string, error: unknown): void => {
    if (!closing.signal.aborted) log(`envoy: ${what}: ${messageFor(error)}`);
  };
  const again = (what: string, error: unknown, run: () => void): void => {
    failed(what, error);
    if (!closing.signal.aborted) clock.setTimer(AGAIN_MS, run);
  };

  const after = (ms: number) => {
    const { promise, resolve } = Promise.withResolvers<undefined>();
    return { passed: promise, cancel: clock.setTimer(ms, () => resolve(undefined)) };
  };

  const lineIdentity = lineIdentityIn(sessionId);
  const queued = new Set<Placed<unknown>>();
  const handTo = <Effect>(give: () => Placed<Effect>): Placed<Effect> => {
    closing.signal.throwIfAborted();
    const given = give();
    let takingBack: Promise<TakenBack> | undefined;
    const forget = (): void => {
      if (takingBack === undefined) queued.delete(placed);
    };
    const placed: Placed<Effect> = {
      ...given,
      takeBack: (forStop) => {
        takingBack ??= given.takeBack(forStop).finally(() => {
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
  const linesToCome = new Set<LineToCome>();
  const isToCome = (id: string): boolean => [...linesToCome].some(({ notices }) => notices.has(id));
  const drain = async (): Promise<void> => {
    const { noticeIds, notices } = (await view()).native;
    for (const [id, { placing }] of showing) {
      if (noticeIds.has(id) && !notices.has(id))
        takeReplacedBack(placing).catch((error: unknown) =>
          failed("a line that was corrected was not taken back", error)
        );
    }
    for (const notice of notices.values()) {
      if (showing.has(notice.id) || isOutageNotice(notice.id) || isToCome(notice.id)) continue;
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
  const oweLine = (id: string, text: string): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    afterOwed.set(id, resolve);
    owe({ notices: [{ id, text }] }).catch((error: unknown) => {
      failed("a line that the agent is owed was not saved", error);
      noLongerOwed(id);
    });
    return promise;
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
  const leaving = new AbortController();
  let removals: Removals | undefined;
  const endFollows = async ({ mail, signal }: OpenMail): Promise<void> => {
    if (removals === undefined) return;
    const request = removalRequest(
      { data: JSON.stringify(mail.envelope), storedAtMs: mail.storedAt },
      sessionId,
      (text) => log(`envoy: ${text}`)
    );
    if (request !== undefined) await bound(removals.carryOut(request), signal);
  };
  const keep = async (...lines: readonly NativeLine[]): Promise<void> => {
    await append(...lines);
    showOwed();
  };
  const atLibrary = new Set<string>();
  const handOnce = (changes: readonly TopicChange[], handOn = setup.handOn): void => {
    const unsent = changes.filter(({ id }) => {
      const isSent = atLibrary.has(id);
      atLibrary.add(id);
      return !isSent;
    });
    if (unsent.length > 0) handOn(unsent);
  };

  const open = new Set<OpenMail>();
  let lane: Promise<void> = Promise.resolve();
  let checked: Promise<void> = Promise.resolve();
  const check = (what: string, run: () => Promise<void>): Promise<void> => {
    const answer = inOrder(run);
    checked = answer.catch((error: unknown) => failed(`${what} was not checked`, error));
    return answer;
  };

  const { stoppedAs, pay } = createOwedAnswers({
    sessionId,
    harness,
    signal: closing.signal,
    now,
    pause,
    log,
    async tell({ id, text }) {
      await append({ kind: "native-session", payload: { notices: [{ id, text }] } });
      await drain();
      await showing.get(id)?.shown;
    },
  });

  const savedAnswers = new WeakMap<SettledWork, SavedAnswer>();
  const savedAnswer = (work: SettledWork): SavedAnswer => {
    const saved = savedAnswers.get(work) ?? Promise.withResolvers<undefined>();
    savedAnswers.set(work, saved);
    return saved;
  };
  const settled = (work: SettledWork): Promise<ConfirmedOutcome | ImportedOutcome | undefined> =>
    Promise.race([work.effect, savedAnswer(work).promise]);

  const saveDebt = async (
    entry: OpenMail,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs
  ): Promise<OwedAnswer> => {
    const { identity, work } = entry;
    const debt: AnswerDebt = { kind: "answer", key: newId(), reply, delivery };
    const owed = { identity, debt, ...factsOf(entry) };
    await counted(entry, append({ kind: "owed", payload: owed }));
    entry.isSaved = true;
    if (work !== undefined) savedAnswer(work).resolve(undefined);
    return owed;
  };
  const saveAndSend = async (
    entry: OpenMail,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs,
    kind: AnswerKind = "answered-command"
  ): Promise<ConfirmedOutcome> => {
    if (entry.stopped !== undefined) return entry.stopped;
    const { identity, debt } = await saveDebt(entry, delivery, reply);
    return pay(identity, delivery, debt, kind, false);
  };

  const shownRow = async (identity: HandledIdentity): Promise<DurableEffect | undefined> => {
    const row = await ask(() => setup.records.findRow(binding, identity));
    if (row.kind !== "found") return undefined;
    const effect = await ask(() => setup.records.confirmRow(binding, row.value));
    return effect.kind === "found" ? effect.value : undefined;
  };
  const settle = (
    { identity, messageId, logStoredAt }: OwedAnswer,
    paid: () => Promise<ConfirmedOutcome>
  ): SettledWork => {
    sentAgain.add(identity);
    const work = coordinator.deliver({
      binding,
      identity,
      signal: closing.signal,
      effect: () => atOnce(paid()),
      recoverCommand: () => atOnce(paid()),
      tellHidden: paid,
      facts: () => ({ messageId, logStoredAt, ...readingFacts(messageId) }),
    });
    work.effect.catch((error: unknown) => failed("an owed answer is not settled", error));
    return work;
  };
  const payAgain = (owed: OwedAnswer, delivery: DispatchDelivery): void => {
    const { identity, debt } = owed;
    const kind = answerKindOf(delivery);
    const again = async (): Promise<ConfirmedOutcome> => {
      const outcome = await pay(identity, delivery, debt, kind, true);
      if (kind === "answered-side-question" || debt.reply.command_outcome === "ran") return outcome;
      const card = await shownRow(identity);
      return card === undefined ? outcome : inConversation(card);
    };
    settle(owed, again);
  };

  const isOfReplaced = ({ recipient }: OpenMail): boolean => recipient !== sessionId;
  const isCommand = ({ person }: OpenMail): boolean =>
    person !== undefined && person.mode !== "btw" && harness.isCommand(person.body);
  const asksDispatch = (entry: OpenMail): boolean =>
    entry.person !== undefined &&
    entry.person.mode !== "btw" &&
    entry.mail.elsewhere !== "yes" &&
    entry.mail.givenAt === undefined &&
    (entry.mayRun || !isCommand(entry));

  const isNewAttempt = async (entry: OpenMail): Promise<boolean> => {
    const isSame = ({ identity }: Pick<OpenMail, "identity">): boolean =>
      isSameAttempt(identity, entry.identity);
    const { attempts, commands, completions, handOvers, owed } = await counted(entry, view());
    const isHandled =
      openBefore(entry).some((other) => !other.gone.signal.aborted && isSame(other)) ||
      [...commands.values()].some((command) => command.state !== "queued" && isSame(command)) ||
      completions.some(isSame) ||
      owed.some(isSame) ||
      [...attempts.values()].some(
        ({ payload }) => payload.stoppedAt !== undefined && isSame(payload)
      );
    if (isHandled) return false;
    const begun = [...[...attempts.values()].map(({ payload }) => payload.identity), ...handOvers];
    for (const identity of begun) {
      if (!isSame({ identity })) continue;
      const row = await counted(
        entry,
        ask(() => setup.records.findRow(binding, identity)),
        "rows"
      );
      if (row.kind === "found") return false;
    }
    return true;
  };

  const settleEarlier = async (entry: OpenMail, person: DispatchDelivery): Promise<void> => {
    const { isBegun, asked } = entry.earlier;
    if (!isBegun && asked.length > 0 && (await harness.mayHaveTaken?.(person, asked)) !== true)
      entry.earlier = NO_EARLIER;
    if (entry.mayHaveBeenSeen || !mayRepeatEarlier(entry.earlier)) return;
    entry.mayHaveBeenSeen = true;
    if (!harness.isCommand(person.body)) entry.lines = [...entry.lines, MAY_BE_A_REPEAT];
  };
  const take = async (
    entry: OpenMail,
    person: DispatchDelivery,
    signal: AbortSignal
  ): Promise<Acceptance> => {
    const { identity } = entry;
    const key = attemptKey(identity);
    const attempt =
      key === undefined ? undefined : (await counted(entry, view())).attempts.get(key);
    const askedAt = attempt?.payload.acceptedAt ?? now();
    entry.start = { since: now(), waitedMs: askedAt < openedAt ? now() - askedAt : 0 };
    if (attempt === undefined)
      await counted(
        entry,
        append({ kind: "acceptance-attempt", payload: { identity, acceptedAt: askedAt } })
      );
    await settleEarlier(entry, person);
    signal.throwIfAborted();
    return harness.accept(person, signal, entry.rendered, () => isNewAttempt(entry));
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
        if (isStartLate(hold, entry.start)) throw new CommandLateError(COMMAND_LATE_REPLY);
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
    lines,
    startsTurn: mail.elsewhere !== "yes",
  });

  const endGivenUp = async (
    entry: OpenMail,
    delivery: DispatchDelivery,
    end: StopEnd
  ): Promise<ConfirmedOutcome> => {
    const { stopping } = entry;
    entry.stopping = Promise.resolve([]);
    await stopping;
    const stopEnd = entry.mayHaveBeenSeen ? "not-known" : end;
    return saveAndSend(entry, delivery, { error: harness.stopWords[stopEnd] });
  };
  const carryOut = (
    entry: OpenMail,
    delivery: DispatchDelivery,
    begin: BeginCommand
  ): Placed<ConfirmedOutcome> => {
    const carried = handTo(() => harness.carryOut({ ...messageOf(entry), delivery }, begin));
    entry.placed = carried;
    return shownAs(carried, (end) => {
      if (end.kind === "conversation") return inConversation(end.effect);
      if (end.kind === "stopped") return endGivenUp(entry, delivery, end.end);
      const reply = isOfReplaced(entry) ? { ...end.result, followUp: true } : end.result;
      return saveAndSend(entry, delivery, reply, end.kind);
    });
  };

  const beginCard = async (entry: OpenMail): Promise<void> => {
    entry.signal.throwIfAborted();
    entry.begun = append({ kind: "hand-over", payload: { identity: entry.identity } });
    await counted(entry, entry.begun);
  };
  const oweCard = async (entry: OpenMail): Promise<void> => {
    if (entry.isLeaving) return;
    const { identity, mail } = entry;
    const debt: Debt = {
      kind: "card",
      subject: mail.subject,
      raw: JSON.stringify(mail.envelope),
      ...(mail.elsewhere === "yes" && {
        handledElsewhere: {
          from: mail.from,
          messageId: mail.id,
          project: mail.project,
          storedAt: mail.storedAt,
        },
      }),
    };
    entry.owing ??= append({ kind: "owed", payload: { identity, debt, ...factsOf(entry) } }).then(
      () => {
        entry.isOwed = true;
        entry.answered.resolve("handled");
      }
    );
    await entry.owing;
  };
  const quietBeside = (entry: OpenMail): number =>
    [...open].filter((other) => other !== entry && other.isQuiet && !other.isOwed).length;
  const endTakenBack = async (begun: Promise<void>, identity: HandledIdentity): Promise<void> => {
    try {
      await begun;
      await append({ kind: "hand-over", payload: { identity, takenBack: true } });
    } catch (error) {
      failed("the record does not say that a message was taken back", error);
    }
  };

  const placeHere = async (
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
    if (entry.waiting !== undefined) return shownAs(entry.waiting, inConversation);
    if (person?.mode === "btw" && entry.mayRun) {
      await counted(entry, append({ kind: "hand-over", payload: { identity: entry.identity } }));
      if (entry.stopped !== undefined) return undefined;
      entry.signal.throwIfAborted();
      return carryOut(entry, person, begin);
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
          return carryOut(entry, delivery, beginInTime(entry, begin));
        tellNotRun = () => saveAndSend(entry, delivery, NOT_SENT);
      } else if (isCommand(entry) && (word?.kind !== "card" || isOfReplaced(entry)))
        tellNotRun = () => saveAndSend(entry, person, NOT_RUN_NOW);
    }
    entry.signal.throwIfAborted();
    const message = messageOf(entry);
    if (!message.startsTurn) {
      entry.isQuiet = true;
      if (!entry.isOwed && quietBeside(entry) >= QUIET_CARDS_MAX) await oweCard(entry);
      if (entry.stopped !== undefined) return undefined;
      entry.signal.throwIfAborted();
    }
    const mayOwe = message.startsTurn && tellNotRun === undefined;
    const oweThis = mayOwe ? () => oweCard(entry) : undefined;
    const shown = handTo(() => harness.show(message, () => beginCard(entry), oweThis));
    entry.placed = shown;
    return shownAs(shown, async (effect) => {
      await tellNotRun?.();
      return inConversation(effect);
    });
  };

  const place = async (
    entry: OpenMail,
    begin: BeginCommand
  ): Promise<Placed<ConfirmedOutcome> | undefined> => {
    if (entry.running !== undefined) {
      const placed = atOnce(entry.running);
      entry.placed = placed;
      return placed;
    }
    const { envelope, storedAt } = entry.mail;
    const body = JSON.stringify(envelope);
    const handedOn = harness.handOn?.({ ...messageOf(entry), body, storedAt });
    if (handedOn === undefined) return placeHere(entry, begin);
    const { showsHere, taken } = handedOn;
    taken.catch(() => undefined);
    if (!showsHere) {
      const placed = atOnce(
        taken.then((reason) => ({ kind: "passed-over", shown: false, reason }))
      );
      entry.placed = placed;
      return placed;
    }
    entry.isHandingOn = true;
    const handedOnEnded = (): void => {
      entry.isHandingOn = false;
    };
    taken.then(handedOnEnded, handedOnEnded);
    const here = await placeHere(entry, begin);
    if (here === undefined) return undefined;
    return { ...here, effect: Promise.all([here.effect, taken]).then(([outcome]) => outcome) };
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
      void Promise.resolve(outcome).catch(() => undefined);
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
  const factsOf = ({ isOwed, mail, rendered }: OpenMail): CompletionFacts => {
    if (!isOwed && isInReading(mail)) unhandled.delete(BEFORE_START);
    return {
      messageId: mail.id,
      ...(mail.isOwnMailbox && rendered.rejectedDelivery === undefined
        ? { logStoredAt: mail.storedAt }
        : {}),
      ...readingFacts(mail.id),
    };
  };

  const known = async (entry: OpenMail): Promise<HostWord> => {
    const { id } = entry.mail;
    if (!(await counted(entry, view())).native.messageIds.has(id))
      await counted(entry, append({ kind: "native-session", payload: { repeats: [id] } }));
    return "handled-before";
  };

  const carriers = new WeakMap<SettledWork, OpenMail>();
  const left = new WeakSet<SettledWork>();
  const unended = new Map<OpenMail, Promise<void>>();
  const keepUntil = (entry: OpenMail, end: Promise<unknown>): void => {
    const forget = (): void => {
      unended.delete(entry);
    };
    unended.set(entry, end.then(forget, forget));
  };
  const follow = (entry: OpenMail, work: SettledWork, admit: () => void): void => {
    entry.work = work;
    if (!carriers.has(work)) {
      carriers.set(work, entry);
      keepUntil(entry, bound(work.effect, entry.signal));
    }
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
      await counted(entry, append({ kind: "owed", payload: adopted }));
      payAgain(adopted, delivery);
      return "handled";
    }
    const run = async (): Promise<ConfirmedOutcome | ImportedOutcome | undefined> => {
      const work = coordinator.deliver({
        binding,
        identity,
        signal,
        effect,
        waitsForRecords: (asks) => waitsForRecords(entry, asks),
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
              recoverCommand: () =>
                entry.running === undefined ? recover(entry, person) : atOnce(entry.running),
              tellHidden: () => saveAndSend(entry, person, { error: SHOWN_BEFORE_UPDATE_REFUSAL }),
            }),
        ...(person !== undefined && entry.mail.elsewhere === "yes" && isCommand(entry)
          ? { tellFound: () => saveAndSend(entry, person, NOT_RUN_NOW) }
          : {}),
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
    if (outcome === undefined ? isRejected : isRefusal(outcome)) return "never";
    return entry.isSaved ? "handled" : known(entry);
  };

  const againIdentity = (id: string, givenAt: number): HandledIdentity =>
    lineIdentity(`given-again:${id}:${givenAt}`);
  const giveAgain = async (
    entry: OpenMail,
    givenAt: number,
    admit: () => void
  ): Promise<HostWord> => {
    const { identity, mail, person, signal } = entry;
    const current = await counted(entry, view());
    if (wasTakenBack(current, [], identity)) return known(entry);
    const again = againIdentity(mail.id, givenAt);
    const work = line(
      again,
      () => {
        signal.throwIfAborted();
        const card = { ...messageOf(entry), identity: again };
        const placed = handTo(() => harness.show(card, async () => undefined));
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
      await counted(
        entry,
        append({ kind: "operator-replay", payload: { messageId: mail.id, givenAt, effect } })
      );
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

  const earlierRecords = new Map<
    string,
    Promise<(OpenRecord & { readonly view: RecordView }) | undefined>
  >();
  const readEarlier = async (session: string) => {
    try {
      const opened = await setup.recordOf(session);
      const read = await opened?.records.read(opened.binding);
      return opened !== undefined && read?.kind === "found"
        ? { ...opened, view: read.value }
        : undefined;
    } catch (error) {
      failed("the record of a replaced session was not read", error);
      return undefined;
    }
  };
  const earlierRecord = (session: string, signal: AbortSignal) => {
    const reading = earlierRecords.get(session) ?? readEarlier(session);
    earlierRecords.set(session, reading);
    return bound(reading, signal);
  };
  const fateBefore = async (
    identity: HandledIdentity,
    storedAt: number,
    signal: AbortSignal,
    fateIn: (view: RecordView) => "shown" | "refused" | undefined
  ): Promise<Standing["fate"]> => {
    await bound(Promise.resolve(setup.handledBefore), signal);
    const { replaced, returned, connectedAt, connectedAtEnvoy } = (await view()).native;
    if (typeof connectedAt === "number") {
      const limit = connectedAtEnvoy ?? connectedAt - (setup.clockOffset() ?? 0);
      if (storedAt > limit + CLOCK_MARGIN_MS) return "not-shown";
    }
    let fate: "not-known" | "not-shown" = "not-shown";
    for (const { session } of [...replaced, ...returned]) {
      const earlier = await earlierRecord(session, signal);
      if (earlier === undefined) {
        fate = "not-known";
        continue;
      }
      const known = fateIn(earlier.view);
      if (known !== undefined) return known;
      const there = { ...identity, sessionId: earlier.binding.sessionId };
      const row = await earlier.records
        .findRepeat(earlier.binding, there, now())
        .catch(() => undefined);
      if (row?.kind === "found" && row.seenAt !== undefined) return "shown";
      const wasBegun =
        harness.knowsHandOver?.(identity) !== true &&
        earlier.view.handOvers.some((held) => isSameMessage(held, there));
      if (row?.kind !== "absent" || wasBegun) fate = "not-known";
    }
    return fate;
  };

  const mailBefore = (entry: OpenMail): Promise<Standing["fate"]> => {
    const { identity, mail, rendered, signal } = entry;
    const { id, givenAt, storedAt } = mail;
    if (givenAt !== undefined)
      return fateBefore(againIdentity(id, givenAt), givenAt, signal, ({ native }) =>
        native.replays.get(id)?.has(givenAt) === true ? "shown" : undefined
      );
    return fateBefore(identity, storedAt, signal, ({ completions, native }) => {
      if (!native.messageIds.has(id)) return undefined;
      const wasRefused =
        rendered.rejectedDelivery !== undefined ||
        completions.some(({ messageId, outcome }) => messageId === id && isRefusal(outcome));
      return wasRefused ? "refused" : "shown";
    });
  };

  const heldBy = async (identity: HandledIdentity, entry?: OpenMail): Promise<Held> => {
    const row = await counted(
      entry,
      ask(() => records.findRepeat(binding, identity, now())),
      "rows"
    );
    const current = await counted(entry, view());
    const owed = owedAnswer(current, identity);
    const { kind } = decideDelivery(current, identity, undefined, now());
    if (row.kind === "found")
      return { by: "row", current, owed, isUnfinished: owed === undefined && kind === "unseen" };
    if (owed !== undefined) return { by: "debt", current, owed };
    return { by: kind === "unseen" ? undefined : "outcome", current };
  };
  const earlierOf = (entry: OpenMail, current: RecordView): EarlierTries => {
    const { identity, mail, person } = entry;
    if (person === undefined || person.mode === "btw" || mail.givenAt !== undefined)
      return NO_EARLIER;
    const isLeftOpen = (held: HandledIdentity): boolean =>
      mayRepeat(held, identity) &&
      decideDelivery(current, held, undefined, now()).kind === "unseen";
    const isHere = (held: HandledIdentity): boolean =>
      openBefore(entry).some((other) => isSameAttempt(other.identity, held));
    return {
      isBegun: current.handOvers.some((held) => isLeftOpen(held) && !isHere(held)),
      asked: [...current.attempts.values()].flatMap(({ payload }) =>
        payload.acceptedAt < openedAt && isLeftOpen(payload.identity)
          ? (payload.identity.person?.attempt ?? [])
          : []
      ),
    };
  };
  const standingOf = async (entry: OpenMail): Promise<Standing> => {
    const { identity, mail, person, signal } = entry;
    if (person !== undefined) await counted(entry, view());
    await checked;
    const held = await heldBy(identity, entry);
    const { handOvers, native } = held.current;
    const isNamed =
      mail.givenAt === undefined
        ? native.messageIds.has(mail.id) && (held.by === undefined || held.isUnfinished === true)
        : native.messageIds.has(`${mail.id} ${mail.givenAt}`);
    const asksEarlier = !isNamed && (held.by === undefined || mail.givenAt !== undefined);
    const fate = asksEarlier ? await mailBefore(entry) : "not-shown";
    if (isNamed || fate === "shown" || fate === "refused")
      return {
        ...held,
        by: isNamed ? "name" : "earlier",
        fate,
        mayHaveBeenSeen: true,
        earlier: NO_EARLIER,
      };
    const mayHaveBeenSeen =
      fate === "not-known" ||
      (mail.givenAt === undefined &&
        (isOutsideRecord(mail) ||
          mail.isMarkedRepeat ||
          (harness.knowsHandOver?.(identity) !== true &&
            handOvers.some((begun) =>
              identity.person === undefined
                ? isSameMessage(begun, identity)
                : isSameAttempt(begun, identity)
            )) ||
          (held.by === undefined && (await bound(harness.mayHaveSeen(identity), signal)))));
    return { ...held, fate, mayHaveBeenSeen, earlier: earlierOf(entry, held.current) };
  };
  const openBefore = (entry: OpenMail): readonly OpenMail[] => {
    const all = [...open];
    return all.slice(0, all.indexOf(entry));
  };

  const prepare = async (entry: OpenMail): Promise<HostWord | undefined> => {
    const { identity, mail, person, rendered } = entry;
    const isFirstCopy = !openBefore(entry).some((other) => isSameMessage(other.identity, identity));
    const standing = await standingOf(entry);
    const { by, current, fate, owed, isUnfinished, mayHaveBeenSeen } = standing;
    if (by === "name") return "handled-before";
    if (by === "earlier") return fate === "refused" ? "never" : known(entry);
    if (person !== undefined && mail.givenAt === undefined)
      entry.running = harness.stillHandling(identity);
    if (entry.running !== undefined) {
      entry.mayHaveBeenSeen = true;
      return undefined;
    }
    if (
      by === undefined &&
      !rendered.skip &&
      mail.role === undefined &&
      !isOfReplaced(entry) &&
      isOtherSessionsSubject(sessionId, mail.subject)
    )
      throw new LoggableError(`a message to ${mail.subject} waits for its own session`);
    const isNewRepeat =
      by === undefined &&
      mail.givenAt === undefined &&
      (mail.isMarkedRepeat || mail.elsewhere !== "no");
    if (isNewRepeat && person !== undefined && !setup.takes().includes(person.mode)) return "never";
    entry.owed = owed;
    if (isUnfinished === true && isFirstCopy && isCommand(entry))
      entry.owed = { identity, debt: { kind: "answer", key: newId(), reply: NOT_RUN_NOW } };
    entry.mayHaveBeenSeen = mayHaveBeenSeen;
    entry.earlier = standing.earlier;
    entry.mayRun =
      mail.givenAt === undefined &&
      !isOutsideRecord(mail) &&
      fate !== "not-known" &&
      !(person?.mode === "btw" && mayHaveBeenSeen);
    const origin = mail.role === undefined ? daemonLines(mail.subject) : [];
    if (mail.givenAt !== undefined) entry.lines = [...origin, GIVEN_AGAIN];
    else if (mail.elsewhere === "yes") entry.lines = [...origin, HANDLED_ELSEWHERE];
    else if (mayHaveBeenSeen) entry.lines = [...origin, MAY_BE_A_REPEAT];
    else entry.lines = origin;
    if (person === undefined || !asksDispatch(entry)) return undefined;
    const waiting = isFirstCopy && !isCommand(entry) ? harness.takeOver?.(identity) : undefined;
    if (waiting !== undefined) {
      entry.waiting = handTo(() => waiting);
      entry.placed = entry.waiting;
      return undefined;
    }
    const hasOpenCopy =
      openBefore(entry).some((other) => other.person?.id === person.id) ||
      current.owed.some((owed) => isAnswerOwed(owed) && owed.identity.person?.id === person.id);
    if (!hasOpenCopy && by === undefined) void askDispatch(entry, person);
    return undefined;
  };

  const recipientOf = ({ from, subject }: Mail): string =>
    replacedSessions.find((replaced) => isOwnSubject(replaced, subject)) ?? from ?? sessionId;
  const read = ({ envelope, subject }: Mail, recipient: string): RenderInboundResult => {
    const body = JSON.stringify(envelope);
    const render = (reader: string) =>
      renderInbound(body, reader, subject, undefined, {
        skipNothing: harness.showsEveryEvent?.() === true,
        namesRoleProject: true,
      });
    const rendered = render(recipient);
    const author = rendered.dispatchActor;
    const isOwnWord = author?.kind === "session" && author.id === sessionId;
    return isOwnWord ? render(sessionId) : rendered;
  };

  const untilOpen = (carried: Carried, signal: AbortSignal): Promise<void> | undefined => {
    const opens = setup.turnAdmission?.enter();
    if (opens === undefined) return undefined;
    carried.held = "now";
    return bound(opens, signal).then(() => {
      carried.held = "before";
    });
  };

  const openMail = (mail: Mail, saved?: HandledIdentity): OpenMail => {
    const arrivedAt = now();
    const recipient = recipientOf(mail);
    const rendered = read(mail, recipient);
    const mentionKey = mail.envelope.mention_dedupe_keys?.[recipient];
    const gone = new AbortController();
    const entry: OpenMail = {
      mail,
      rendered,
      identity: saved ?? {
        ...frameIdentity(sessionId, rendered),
        ...(mentionKey === undefined ? {} : { dedupeKey: mentionKey }),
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
      earlier: NO_EARLIER,
      lines: [],
      isLeaving: false,
      isKept: false,
      start: { since: arrivedAt, waitedMs: 0 },
      answered: Promise.withResolvers(),
      isSaved: false,
      isOwed: saved !== undefined,
      isQuiet: false,
      ended: Promise.resolve(),
    };
    open.add(entry);
    return entry;
  };
  const listStands = ({
    signal,
  }: OpenMail): Promise<{ readonly rights: CanonicalScope | undefined } | undefined> =>
    bound(setup.listStands, AbortSignal.any([signal, leaving.signal])).then(
      (rights) => ({ rights }),
      () => undefined
    );
  const showSaved = async (
    mail: Mail,
    identity: HandledIdentity,
    wasNamed = false
  ): Promise<void> => {
    for (;;) {
      const entry = openMail(mail, identity);
      entry.lines = [...daemonLines(mail.subject), HANDLED_ELSEWHERE];
      entry.mayHaveBeenSeen = true;
      try {
        const stands = await listStands(entry);
        if (stands === undefined || entry.stopped !== undefined) return;
        const { projectRecord } = (await view()).native;
        if (hasLost(projectRecord, stands.rights, mail.project, wasNamed)) {
          await append({ kind: "owed", payload: { identity, debt: { kind: "none" } } });
          return;
        }
        await deliver(
          entry,
          (begin) => handOver(entry, begin),
          () => undefined
        );
        return;
      } catch (error) {
        if (entry.signal.aborted) return;
        failed("a saved card was not shown", error);
      } finally {
        open.delete(entry);
      }
      await pause(AGAIN_MS, closing.signal);
    }
  };

  const showOwedCard = async (owed: OwedPayload): Promise<void> => {
    const card = savedCardOf(owed);
    if (card === undefined) return;
    const { identity, wasNamed, ...saved } = card;
    const isOwnMailbox = saved.from === undefined;
    const mail: Mail = { ...saved, isOwnMailbox, elsewhere: "yes", isMarkedRepeat: false };
    await showSaved(mail, identity, wasNamed);
  };

  const message = async (
    mail: Mail,
    before: Promise<void>,
    admit: () => void,
    carried: Carried
  ): Promise<HostWord> => {
    const entry = openMail(mail);
    const unqueued =
      entry.person && heldMail && untilGone(entry, () => heldMail.reporter.queued(entry));
    const admitted = (): void => {
      unqueued?.();
      admit();
    };
    carried.takeBack = () => leave(entry);
    carried.passes = (except) => entry.isHandingOn !== true && except(entry.identity);
    const handle = async (): Promise<HostWord> => {
      try {
        const opens = untilOpen(carried, entry.signal);
        if (opens !== undefined) {
          await opens;
          entry.arrivedAt = now();
        }
        const word = await prepare(entry);
        if (word !== undefined) return word;
        await bound(before, entry.signal);
        await endFollows(entry);
        if (mail.givenAt !== undefined && !entry.rendered.skip)
          return await giveAgain(entry, mail.givenAt, admitted);
        return await deliver(entry, (begin) => handOver(entry, begin), admitted);
      } catch (error) {
        if (entry.signal.aborted) return "not-now";
        if (!(error instanceof InvalidRecordError)) throw error;
        failed(`message ${mail.id} fits no record`, error);
        return "never";
      } finally {
        unqueued?.();
        open.delete(entry);
      }
    };
    const handled = handle();
    entry.ended = handled
      .then(
        () => undefined,
        async (error: unknown) => {
          if (!entry.isOwed) return;
          failed("a saved card did not show", error);
          if (entry.isQuiet) await showSaved(mail, entry.identity);
        }
      )
      .catch((error: unknown) => failed("a saved card was not shown", error));
    return Promise.race([handled, entry.answered.promise]);
  };

  const missingIn = (session: string, { native }: RecordView): MissingSince => {
    if (session !== sessionId) {
      const replaced = native.replaced.find((other) => other.session === session);
      return replaced && missingSince(replaced);
    }
    const times = setup.mailTimes();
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
    const { gap_id: gapId } = gap;
    return {
      given,
      gapId,
      lineId: `gap:${gapId}`,
      admit,
      ...lossOf(gap, given.followsSlept, current),
    };
  };
  const listGivenBack = (current: RecordView): readonly string[] =>
    current.native.list?.topics ?? savedFollows(current).state?.topics ?? [];
  let slept: readonly string[] = [];
  let listOfLibrary: ListedTopics | undefined;
  const sessionGapText = (
    gap: SessionMailPageGap,
    losses: readonly Loss[],
    current: RecordView,
    topics: readonly string[]
  ): string =>
    gap.kind === "lost"
      ? lossWords(gap.session, losses, {
          sessionId,
          topics: topicOrder(sessionId, topics),
          replacesOthers: current.native.replaced.length > 0,
        })
      : gapWords(gap, sessionId);
  const gapText = (gaps: GapLine["gaps"], current: RecordView): string => {
    const [{ given }] = gaps;
    return "role" in given
      ? roleGapWords(given.role, Math.max(...gaps.map(({ start }) => start.since)))
      : sessionGapText(given.gap, gaps, current, slept);
  };

  const tellGaps = async (told: GapLine, before: Promise<void>): Promise<void> => {
    const signal = AbortSignal.any([closing.signal, told.off]);
    await bound(before, signal);
    for (;;) {
      const current = await view();
      signal.throwIfAborted();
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
        return await inOrder(() =>
          append(
            ...[...(told.toCome?.notices ?? [])].map((noticeId) => ({
              kind: "notice-shown" as const,
              payload: { noticeId, effect },
            })),
            ...gaps.map(({ gapId }) => ({
              kind: "gap" as const,
              payload: { gapId, effect, detail },
            }))
          )
        );
      } catch (error) {
        if (!withdrawn.signal.aborted) throw error;
      }
    }
  };
  const takeLineBack = async (told: GapLine, change: () => void, why: string): Promise<boolean> => {
    const { placing } = told;
    if (placing?.placed !== undefined && (await placing.placed.takeBack()) !== "taken")
      return false;
    if (told.placing !== placing) return takeLineBack(told, change, why);
    change();
    told.placing = undefined;
    placing?.withdrawn.abort(new Error(why));
    return true;
  };
  const joinLine = async (told: GapLine, gap: Gap): Promise<boolean> => {
    const { gaps } = told;
    if (gaps.some(({ gapId }) => gapId === gap.gapId)) return true;
    return takeLineBack(told, () => gaps.push(gap), "a further loss belongs into this line");
  };
  const isLossTold = async ({ native }: RecordView, words: string): Promise<boolean> => {
    const owed = [...native.notices.values()].filter(({ gapId }) => gapId !== undefined);
    if (owed.some(({ text }) => tellsLoss(text, words))) return true;
    const { shownGap } = native;
    if (shownGap === undefined || !tellsLoss(shownGap.detail, words)) return false;
    return (await harness.isUnread?.(shownGap.effect).catch(() => false)) === true;
  };
  const lossToCome = async (gap: Gap): Promise<"told" | LineToCome> => {
    const current = await view();
    const words = gapText([gap], current);
    if (await isLossTold(current, words)) {
      await append({ kind: "native-session", payload: { gaps: [gap.gapId] } });
      return "told";
    }
    const line: LineToCome = { words, notices: new Set() };
    linesToCome.add(line);
    return line;
  };
  const untold = new Map<string, GapLine>();
  const arriving = createTurns();
  const hasGap = ({ gaps, native }: RecordView, { gapId }: Gap): boolean =>
    gaps.has(gapId) || native.gapIds.has(gapId);
  const lineOf = (
    given: GapGiven,
    turn: Promise<void>,
    admit: () => void,
    carried: Carried
  ): Promise<GapLine | undefined> =>
    arriving(async () => {
      await checked;
      const current = await view();
      const gap = gapOf(given, current, admit);
      if (hasGap(current, gap)) return undefined;
      if ("role" in given) {
        const fate = await fateBefore(lineIdentity(gap.lineId), given.at, closing.signal, (view) =>
          hasGap(view, gap) ? "shown" : undefined
        );
        if (fate === "shown") {
          await append({ kind: "native-session", payload: { gaps: [gap.gapId] } });
          return undefined;
        }
      }
      const shared = sharedNews(given);
      const isTold =
        shared !== undefined && (await heldBy(lineIdentity(gap.lineId))).by !== undefined;
      const key = isTold ? undefined : shared;
      const earlier = key === undefined ? undefined : untold.get(key);
      if (earlier !== undefined && (await joinLine(earlier, gap))) {
        stays(carried);
        return earlier;
      }
      const coming = "role" in given ? undefined : await inOrder(() => lossToCome(gap));
      if (coming === "told") return undefined;
      const { off } = carried;
      const told: GapLine = {
        gaps: [gap],
        toCome: coming,
        off: off.signal,
        placing: undefined,
        saved: Promise.resolve(),
      };
      const putOffLine = (): void => off.abort(new Error(EARLIER_FIRST));
      carried.takeBack = () => takeLineBack(told, putOffLine, EARLIER_FIRST);
      if (key !== undefined) untold.set(key, told);
      told.saved = tellGaps(told, turn).finally(() => {
        if (coming !== undefined && linesToCome.delete(coming) && !closing.signal.aborted)
          showOwed();
        if (key !== undefined && untold.get(key) === told) untold.delete(key);
      });
      told.saved.catch(() => undefined);
      return told;
    });

  const news = async (
    given: NewsGiven,
    before: Promise<void>,
    admit: () => void,
    carried: Carried
  ): Promise<NewsWord> => {
    const ends = AbortSignal.any([closing.signal, leaving.signal, carried.off.signal]);
    const opens = untilOpen(carried, ends);
    if (opens !== undefined) await opens;
    if (given.kind === "unreadable") {
      await bound(before, carried.off.signal);
      await checked;
      const notice =
        "role" in given
          ? {
              id: `role-unreadable:${given.copy}`,
              text: unreadableRoleWords(given.role, given.copy),
            }
          : { id: `unreadable:${given.messageId}`, text: unreadableWords(given) };
      if ((await view()).native.noticeIds.has(notice.id)) return "handled-before";
      carried.off.signal.throwIfAborted();
      stays(carried);
      await owe({ notices: [notice] });
      return "handled";
    }
    const told = await lineOf(given, before, admit, carried);
    if (told === undefined) return "handled-before";
    await told.saved;
    if (!("role" in given)) removals?.ask();
    return "handled";
  };

  const mayAskBack = (entry: OpenMail, work: SettledWork): boolean => {
    if (!entry.isKept) return coordinator.takeBack(work);
    entry.isKept = false;
    return true;
  };
  const leave = async (entry: OpenMail, isForGood = false): Promise<boolean> => {
    if (entry.owing !== undefined) await entry.owing.catch(() => undefined);
    if (entry.isOwed && !isForGood) return false;
    entry.isLeaving = true;
    const { work, waiting } = entry;
    if (work !== undefined && carriers.get(work) === entry) {
      if (!mayAskBack(entry, work)) return false;
      left.add(work);
      if (entry.placed !== undefined && (await entry.placed.takeBack()) !== "taken") {
        entry.isKept = true;
        return false;
      }
      if (entry.begun !== undefined) await endTakenBack(entry.begun, entry.identity);
    } else if (work === undefined && waiting !== undefined) {
      if ((await waiting.takeBack()) !== "taken") {
        keepUntil(entry, entry.ended);
        return false;
      }
    }
    entry.gone.abort(new Error("the message is put off"));
    if (entry.isOwed)
      await append({ kind: "owed", payload: { identity: entry.identity, debt: { kind: "none" } } });
    return true;
  };
  const putOff = (isGone: (mail: Mail) => boolean, isForGood = false): void => {
    for (const entry of open) {
      if (isGone(entry.mail))
        leave(entry, isForGood).catch((error: unknown) =>
          failed("a message was not taken back", error)
        );
    }
  };

  const inHand = new Set<Carried>();
  const holdBack = async (later: Carried): Promise<void> => {
    later.isPutOff = true;
    try {
      later.isPutOff = await later.takeBack();
    } catch (error) {
      later.isPutOff = false;
      failed("a message was not taken back", error);
    }
  };
  const putOffBehind = (first: Carried): void => {
    const all = [...inHand];
    for (const later of all.slice(all.indexOf(first) + 1))
      if (later.row === first.row && !later.isPutOff) void holdBack(later);
  };

  const oweStopEnd = async (
    entry: OpenMail,
    person: DispatchDelivery,
    end: StopEnd
  ): Promise<void> => {
    entry.stopped = stoppedAs(end, person);
    await checked;
    const owed = await saveDebt(entry, person, { error: harness.stopWords[end] });
    const paid = pay(owed.identity, person, owed.debt, "answered-command", false);
    paid.catch(() => undefined);
    entry.stopped = paid;
    savedAnswer(settle(owed, () => paid)).resolve(undefined);
  };
  const withdrawWaiting = async (
    entry: OpenMail,
    person: DispatchDelivery,
    late: Promise<undefined>
  ): Promise<readonly StoppedMessage[]> => {
    const { identity } = entry;
    const standing = entry.isOwed ? undefined : await Promise.race([standingOf(entry), late]);
    if (standing?.by !== undefined) return [];
    const word = (await entry.waiting?.takeBack(true)) ?? "taken";
    if (word === "seen") return [{ delivery: person, end: "not-known" }];
    const mayHaveBeenSeen =
      word === "not-known" ||
      entry.mayHaveBeenSeen ||
      standing === undefined ||
      standing.mayHaveBeenSeen ||
      mayRepeatEarlier(entry.asked === undefined ? standing.earlier : entry.earlier);
    const end = mayHaveBeenSeen ? "not-known" : "not-run";
    if (isOfReplaced(entry)) {
      await oweStopEnd(entry, person, end);
      return [];
    }
    const outcome = stoppedAs(end, person);
    entry.stopped = outcome;
    await checked;
    await append({
      kind: "completion",
      payload: { identity, confirmation: "confirmed", outcome, ...factsOf(entry) },
    });
    return [{ delivery: person, end }];
  };
  const withdraw = async (
    entry: OpenMail,
    person: DispatchDelivery
  ): Promise<readonly StoppedMessage[]> => {
    const { end, work } = entry;
    if (end === undefined || work === undefined) return [];
    const isStarted = !mayAskBack(entry, work);
    if (isStarted && (await entry.placed?.takeUnrun?.()) !== true)
      return [{ delivery: person, end: "not-known" }];
    const word =
      isStarted || entry.placed === undefined ? "taken" : await entry.placed.takeBack(true);
    if (word === "seen") {
      entry.isKept = true;
      return [{ delivery: person, end: "not-known" }];
    }
    const isUnsure = entry.mayHaveBeenSeen || mayRepeatEarlier(entry.earlier);
    const stopEnd = word === "taken" && !isUnsure ? "not-run" : "not-known";
    entry.stopped = isOfReplaced(entry)
      ? saveAndSend(entry, person, { error: harness.stopWords[stopEnd] })
      : stoppedAs(stopEnd, person);
    entry.asking.abort(new Error(STOPPED));
    end(entry.stopped);
    await settled(work);
    return [{ delivery: person, end: stopEnd }];
  };

  const wasToldUnnamed = ({ native, records }: RecordView): boolean =>
    native.noticeIds.has(lossNotice(firstAt)) &&
    !records.some(({ record }) => {
      const saved = record === undefined ? undefined : newsOf(record);
      return saved?.recordLostAt !== undefined && saved.repeats !== undefined;
    });
  const noteLoss = async (
    { native }: RecordView,
    told: readonly Notice[],
    repeats?: readonly string[]
  ): Promise<void> => {
    lostAt = firstAt;
    const notices = [...told];
    if (native.projectRecord !== undefined) notices.push(...lostProjectsNotice(native, firstAt));
    await owe({
      recordLostAt: firstAt,
      ...(repeats === undefined ? {} : { repeats }),
      ...(notices.length === 0 ? {} : { notices }),
    });
  };
  const lastHandled = async (messageId: string): Promise<void> => {
    const current = await view();
    if (current.native.messageIds.has(messageId)) return;
    const repeats = [messageId];
    if (hasHandledOwnMail)
      return owe({ repeats, notices: [{ id: `put-back:${messageId}`, text: PUT_BACK }] });
    const told = { id: `${lossNotice(firstAt)}:${messageId}`, text: LOST_OR_PUT_BACK };
    await noteLoss(current, wasToldUnnamed(current) ? [] : [told], repeats);
  };
  const noteLostRecord = async (gap: SessionMailPageGap, knewList?: boolean): Promise<void> => {
    const current = await view();
    if (showsLostRecord(current, gap, knewList))
      await noteLoss(current, recordLost(firstAt).notices);
  };

  const roles = createSessionRoles({
    outage,
    now,
    newId,
    earlierHere,
    claimRole: setup.claimRole,
    roleAnswered: setup.roleAnswered,
    awaitsRole: setup.awaitsRole,
    takeBack: (role) => putOff((mail) => rowOf(mail.role) === roleKey(role)),
    note,
    owe: oweLine,
  });

  let isNewsOld = false;
  let nextOldSaveBy = 0;
  const mailFlows = (): void => {
    isNewsOld = false;
    outage.mailFlows();
  };
  const tellRefusal = (
    side: "path" | "refusal",
    notice: Parameters<typeof statusWords>[0]
  ): void => {
    isNewsOld = true;
    nextOldSaveBy = Math.max(nextOldSaveBy, clock.now() + NEXT_SAVE_WITHIN_MS);
    outage.refused(side, statusWords(notice));
  };

  let silentSince: number | undefined;
  const tellSilence = (): void => {
    const since = silentSince;
    const isClosed = setup.turnAdmission?.closed === true;
    const waits = [...inHand].some(
      ({ held, isHanded }) => isClosed || isHanded || held !== "never"
    );
    if (since === undefined || waits) return;
    silentSince = undefined;
    outage.silent("mail", since);
  };

  const carry = async (given: RoleGiven | SessionGiven): Promise<void> => {
    mailFlows();
    const before = lane;
    const row = rowOf("role" in given ? given.role : undefined);
    const isHeldBack = [...inHand].some((other) => other.row === row && other.isPutOff);
    const off = new AbortController();
    const carried: Carried = {
      row,
      off,
      isPutOff: false,
      held: "never",
      isHanded: false,
      takeBack: async () => {
        off.abort(new Error(EARLIER_FIRST));
        return true;
      },
    };
    inHand.add(carried);
    const { promise, resolve } = Promise.withResolvers<void>();
    const admit = (): void => {
      carried.isHanded = true;
      resolve();
    };
    lane = before.then(() => promise);
    let reply = (): void => given.answer("not-now");
    if (given.kind === "gap" && !("role" in given))
      void check("a gap of the mailbox", () => noteLostRecord(given.gap));
    try {
      if (given.kind === "copy" || given.kind === "message") {
        const { answer } = given;
        const mail = mailOf(given);
        if (isInReading(mail)) unhandled.set(mail.id, mail);
        const word = isHeldBack ? "not-now" : await message(mail, before, admit, carried);
        if (word !== "not-now") unhandled.delete(mail.id);
        reply = () => answer(word);
      } else {
        const { answer } = given;
        const word = isHeldBack ? "not-now" : await news(given, before, admit, carried);
        reply = () => answer(word);
      }
    } catch (error) {
      failed("a message was put off", error);
      if (!closing.signal.aborted) putOffBehind(carried);
    } finally {
      admit();
    }
    inHand.delete(carried);
    reply();
    tellSilence();
  };

  let hasLeft = false;
  const unanswered = new Set<Promise<void>>();
  const host: SessionMailHost = {
    async give(given) {
      if (hasLeft) return given.answer("not-now");
      const carried = carry(given);
      unanswered.add(carried);
      try {
        await carried;
      } finally {
        unanswered.delete(carried);
      }
    },

    tell(role, notice) {
      if (!hasLeft) roles.tell(role, notice);
    },

    tellSession(notice) {
      switch (notice.kind) {
        case "last-handled":
          void check("the last handled message", () => lastHandled(notice.messageId));
          return;
        case "project-gone":
          for (const [name, { project }] of unhandled)
            if (project === notice.project) unhandled.delete(name);
          return putOff((mail) => mail.project === notice.project, true);
        case "presence-silent":
          return outage.silent("presence", notice.since);
        case "mail-silent":
          silentSince = notice.since;
          return tellSilence();
        case "presence-answers":
          mailFlows();
          return outage.answers("presence");
        case "mail-answers":
          silentSince = undefined;
          mailFlows();
          return outage.answers("mail");
        case "receipts-silent":
          return log(
            `envoy: Envoy has not answered receipts since ${inboundTimestamp(notice.since)}`
          );
        case "receipts-answered":
          return log("envoy: Envoy answers receipts again");
        case "changes-silent":
          return note(changesSilentWords(notice.since, notice.topics));
        case "changes-answered":
          return note(changesAnsweredWords(notice.topics));
        case "no-rights":
        case "path-unknown":
        case "presence-refused":
          return tellRefusal("refusal", notice);
        case "sign-in-refused":
          return tellRefusal("path", notice);
        default:
          return note(statusWords(notice));
      }
    },

    async save(saved) {
      if (!isNewsOld || clock.now() > nextOldSaveBy) mailFlows();
      nextOldSaveBy = Infinity;
      const { gap, knewList } = saved;
      const write = async (): Promise<void> => {
        if (gap !== undefined) await noteLostRecord(gap, isRecordNew ? knewList : undefined);
        const saveOnce = async (): Promise<readonly TopicChange[] | undefined> => {
          const current = await view();
          if (saved.listWasAsked === true) slept = listGivenBack(current);
          const words =
            gap &&
            sessionGapText(
              gap,
              [lossOf(gap, gap.followsSlept, current)],
              current,
              saved.list?.topics ?? slept
            );
          const isTold = words !== undefined && (await isLossTold(current, words));
          const { step, asks, isStillWanted } = stepOfNews(current, saved, listOfLibrary, {
            newId,
            isRecordNew,
            hasNoPast: isRecordNew && setup.hasNoPast === true,
            gapText: isTold ? undefined : words,
          });
          if (step === undefined) return asks;
          const line = [...linesToCome].find(
            (toCome) => words !== undefined && tellsLoss(toCome.words, words)
          );
          const payload = step.kind === "native-session" ? step.payload : step.payload.native;
          const told = (payload?.notices ?? []).filter(({ gapId }) => gapId !== undefined);
          for (const { id } of told) line?.notices.add(id);
          if (await appendWhile(isStillWanted, step)) return asks;
          for (const { id } of told) line?.notices.delete(id);
          return undefined;
        };
        let asks = await saveOnce();
        while (asks === undefined) asks = await saveOnce();
        listOfLibrary = listOfLibraryAfter(listOfLibrary, saved);
        showOwed();
        for (const { id } of saved.changes ?? []) atLibrary.add(id);
        handOnce(asks);
      };
      await (gap === undefined ? inOrder(write) : check("a gap of the list", write));
      if (gap !== undefined || saved.followsGone === true) removals?.ask();
      nextOldSaveBy = clock.now() + NEXT_SAVE_WITHIN_MS;
    },

    wholeList: () =>
      inOrder(async () => {
        const { step, answer } = wholeListStep(await view(), newId);
        slept = answer === "not-known" ? [] : answer.map(({ topic }) => topic);
        if (step !== undefined) await keep(step);
        if (answer !== "not-known") for (const { id } of answer) atLibrary.add(id);
        return answer;
      }),
  };

  const before = await view();
  lostAt = before.native.recordLostAt;
  const hasHandledOwnMail = hasHandledMail(before);
  const isRecordNew = setup.isRecordNew === true && before.native.connectedAt === undefined;
  const takeOver = async (handled: HandledBefore): Promise<readonly string[]> => {
    if (handled === "not-known") {
      endedHere = [];
      return [];
    }
    const { messageIds } = (await view()).native;
    const repeats = handled.filter((id) => !messageIds.has(id));
    if (repeats.length > 0) await append({ kind: "native-session", payload: { repeats } });
    return handled;
  };
  const given = setup.handledBefore;
  const handledBefore =
    given === undefined
      ? undefined
      : given instanceof Promise
        ? given.then(takeOver)
        : await takeOver(given);
  if (handledBefore instanceof Promise) handledBefore.catch(() => undefined);
  const { firstStart, list: listBefore } = before.native;
  const startsFirst = setup.startsFirst || (firstStart === "open" && listBefore === undefined);
  const followsBefore = savedFollows(before);
  const isWhole = lostAt === undefined && listBefore === undefined;
  const hadNoTopic = startsFirst || (isWhole && relayHadNoTopic(followsBefore));
  if (hadNoTopic && followsBefore.state === undefined)
    await append({ kind: "follow-change", payload: { operation: "replace", topics: [] } });
  if (lostAt === undefined && before.native.connectedAt === undefined) {
    const offset = setup.clockOffset();
    await append({
      kind: "native-session",
      payload: {
        connectedAt: openedAt,
        ...(offset === undefined ? {} : { connectedAtEnvoy: openedAt - offset }),
        ...(startsFirst ? {} : { connectedAtUnsure: true }),
      },
    });
  }
  const overtakenIn = (current: RecordView): string | undefined =>
    JSON.stringify(changedOnRelay(current, () => ""));
  for (let current = before; ; current = await view()) {
    const payload = changedOnRelay(current, newId);
    if (payload === undefined) break;
    const overtaken = overtakenIn(current);
    const isStillSo = (now: RecordView): boolean => overtakenIn(now) === overtaken;
    if (await appendWhile(isStillSo, { kind: "native-session", payload })) break;
  }
  const opened = await view();
  let askedBefore = savedFollows(opened).asked;
  const { native, owed } = opened;
  slept = listGivenBack(opened);
  setup.opening.removeEventListener("abort", giveUp);
  const { connectedAt, list, pathChangeSaved, recordLostAt } = native;
  const firstAt = recordLostAt ?? (typeof connectedAt === "number" ? connectedAt : openedAt);
  replacedSessions = [...native.replaced, ...native.returned].map(({ session }) => session);
  if (native.oldestOpenStoredAt !== undefined)
    unhandled.set(BEFORE_START, { storedAt: native.oldestOpenStoredAt });
  for (const id of native.changes.keys()) atLibrary.add(id);
  const isNew = startsFirst && list === undefined;
  const options: SessionMailOptions = {
    changes: [...native.changes.values()],
    ...(list === undefined ? {} : { savedList: savedListOf(list) }),
    listConfirmedAt: native.listConfirmedAt ?? firstAt,
    ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
    replaced: native.replaced.map(({ session, answer }) => ({
      session,
      ...(answer === undefined ? {} : { answer: answer.answer }),
      ...(answer?.by === undefined ? {} : { by: answer.by }),
    })),
    projectRecord: native.projectRecord ?? (recordLostAt === undefined ? "none" : "lost"),
    listWasAsked: native.wholeListAsked && !isNew,
    ...(handledBefore === undefined ? {} : { handledBefore }),
    isNew,
  };
  listOfLibrary = options.savedList;
  showOwed();
  for (const saved of owed.filter(isAnswerOwed))
    if (saved.debt.delivery !== undefined) payAgain(saved, saved.debt.delivery);
  for (const saved of owed)
    showOwedCard(saved).catch((error: unknown) => failed("a saved card was not shown", error));

  const finish = async (): Promise<void> => {
    closing.abort(new DOMException(CLOSED, "AbortError"));
    await Promise.allSettled([...queued].map((placed) => placed.takeBack()));
    await Promise.allSettled(writes);
  };
  const ownAsks = (names: readonly string[], topics = names): OwnAsks => {
    return { names, askedAt: asksNow(topics, (topic) => setup.removals?.lastAskAt(topic)) };
  };
  const change: OpenSessionMail["change"] = (wanted, handOn, when) => {
    const asks = ownAsks(
      setup.removals?.followed.asked() ?? [],
      wanted.map(({ topic }) => topic)
    );
    return inOrder(async () => {
      const wishes = wanted.filter(({ topic }) => topic !== "");
      const refused = wanted.flatMap(({ topic }) => (topic === "" ? [topic] : []));
      if (wishes.length === 0) return { refused };
      const current = await view();
      const { open, unasked } =
        when === "unless-asked" ? splitByAsk(current, wishes) : { open: [], unasked: wishes };
      handOnce(open, handOn);
      if (unasked.length === 0) return { refused };
      const { lines, changes } = linesOfWishes(current, unasked, newId, asks);
      await keep(...lines);
      handOnce(changes, handOn);
      return { refused };
    });
  };
  if (setup.removals !== undefined) {
    removals = createNativeRemovals(setup.removals, {
      binding,
      handOn: handOnce,
      inOrder,
      newId,
      now,
      opened,
      pause,
      view,
      signal: AbortSignal.any([closing.signal, leaving.signal]),
      appendIf: async (batch, may) =>
        (await ask(savesOnce(records, binding, batch, may))).kind !== "refused",
      save: (removal) => append({ kind: "removal", payload: removal }),
      tell: async (text) => void (await note(text)),
      unfollow: (topics) =>
        change(
          topics.map((topic) => ({ topic, kind: "unfollow" })),
          setup.handOn
        ),
    });
  }

  const stop = (): Promise<readonly StoppedMessage[]> => {
    const all = [...open].flatMap((entry) =>
      entry.person === undefined ||
      entry.rendered.dispatchActor?.kind !== "user" ||
      entry.mail.givenAt !== undefined
        ? []
        : [{ entry, person: entry.person }]
    );
    const isPlaced = ({ end, stopping }: OpenMail): boolean =>
      end !== undefined && stopping === undefined;
    const placed = all.filter(({ entry }) => isPlaced(entry));
    const waiting = all.filter(
      ({ entry }) =>
        !isPlaced(entry) &&
        !placed.some((other) => isSameMessage(other.entry.identity, entry.identity))
    );
    const learns = after(STOP_LEARNS_WITHIN_MS);
    const saves = after(STOP_SAVES_WITHIN_MS);
    const stopping = (
      entry: OpenMail,
      withdrawn: Promise<readonly StoppedMessage[]>
    ): Promise<readonly StoppedMessage[]> => {
      const end = withdrawn.finally(() => {
        if (entry.stopping === end && entry.stopped === undefined) delete entry.stopping;
      });
      entry.stopping = end;
      return end;
    };
    const ends = placed.map(({ entry, person }) => ({
      entry,
      person,
      end: stopping(entry, withdraw(entry, person)),
    }));
    let before: Promise<unknown> = Promise.allSettled(ends.map(({ end }) => end));
    for (const { entry, person } of waiting) {
      const end =
        entry.stopping ??
        stopping(
          entry,
          before.then(() => withdrawWaiting(entry, person, learns.passed))
        );
      entry.asking.abort(new Error(STOPPED));
      ends.push({ entry, person, end });
      before = end.catch(() => undefined);
    }
    return Promise.all(
      ends.map(async ({ entry, person, end }) => {
        const notKnown = [{ delivery: person, end: "not-known" as const }];
        const stopped = await Promise.race([
          end.catch((error: unknown) => {
            closing.signal.throwIfAborted();
            failed(`a Stop could not take back ${person.resource} ${person.id}`, error);
            return notKnown;
          }),
          saves.passed.then(() => notKnown),
        ]);
        return isOfReplaced(entry) ? [] : stopped;
      })
    )
      .then((each) => each.flat())
      .finally(() => {
        learns.cancel();
        saves.cancel();
      });
  };

  return {
    host,
    options,
    removals,
    change,
    saveAsked(asked) {
      const asks = ownAsks(asked);
      return inOrder(async () => {
        const lines = linesOfNames(await view(), asks, askedBefore);
        if (lines.length > 0) await append(...lines);
        askedBefore = asked;
      });
    },
    releaseRole: roles.release,
    tellGrant: roles.tellGrant,
    claimUnderWay: roles.claimUnderWay,
    unsettled: (except) =>
      [...inHand].filter(
        ({ held, passes }) => held !== "now" && (except === undefined || passes?.(except) !== true)
      ).length,
    async leave() {
      hasLeft = true;
      leaving.abort(new DOMException(CLOSED, "AbortError"));
      putOff(() => true);
      await Promise.allSettled(unanswered);
    },
    stop,
    async handBack() {
      hasLeft = true;
      leaving.abort(new DOMException(CLOSED, "AbortError"));
      outage.libraryStopped();
      const stops = [...open].flatMap(({ stopping }) => stopping ?? []);
      if (stops.length > 0) {
        const saves = after(STOP_SAVES_WITHIN_MS);
        await Promise.race([Promise.allSettled(stops), saves.passed]);
        saves.cancel();
      }
      await Promise.allSettled([...open].map((entry) => leave(entry)));
      for (const { gone, stopped, stopping } of open)
        if ((stopped ?? stopping) !== undefined) gone.abort(new Error(STOPPED));
      await Promise.allSettled(writes);
      const begun = [...unended].filter(([{ gone }]) => !gone.signal.aborted);
      const ended = Promise.all(begun.map(([, done]) => done)).then(finish);
      if (begun.length > 0) {
        const untilEnded = (identity: HandledIdentity): Promise<void> | undefined =>
          [...unended].find(([held]) => isSameMessage(held.identity, identity))?.[1];
        const drop = async (identity: HandledIdentity): Promise<void> => {
          const held = [...open].find((entry) => isSameMessage(entry.identity, identity));
          if (held !== undefined) await leave(held, true);
        };
        return { ended, untilEnded, drop, stop, close: finish };
      }
      await ended;
      return undefined;
    },
    async close() {
      silentSince = undefined;
      outage.libraryStopped();
      await finish();
    },
  };
}
