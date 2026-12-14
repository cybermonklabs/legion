import {
  agentSubject,
  buildServiceFrame,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  CATCHUP_VERB_TYPES,
  type CatchupAnswer,
  type CatchupDeadLetterRecord,
  type CatchupFramesResult,
  type CatchupGap,
  type CatchupRefusal,
  type CatchupRegisterRequest,
  type CatchupRegisterResult,
  type CatchupSettleOutcome,
  type CatchupTailResult,
  type CatchupVerb,
  type CatchupWireTypes,
  decodeCatchup,
  decodeEnvoyNativePosition,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_SESSION_MAILBOX_PREFIX,
  type EnvoyContextCommitAnswer,
  type EnvoyContextRefusalWord,
  type EnvoyNativePosition,
  encodeCatchup,
  encodeEnvoyContextCommitAnswer,
  encodeEnvoyContextRefusal,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  MARKER_HEADER,
  NO_PROJECT,
  nativePositionKeySubject,
  ORIGIN_PROJECT_HEADER,
  ORIGIN_SUBJECT_HEADER,
  PUBLICATION_DIGEST_HEADER,
  parseNatsTimeStamp,
  parseSequence,
  parseSessionMailboxSubject,
  SOURCE_SEQ_HEADER,
  scopePermits,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "@legion/contracts";
import { type JetStreamManager, jetstreamManager, type StoredMsg } from "@nats-io/jetstream";
import { type KV, Kvm } from "@nats-io/kv";
import { headers, type Msg, type MsgHdrs, type NatsConnection } from "@nats-io/nats-core";
import { cryptoRandomBytes, type RandomBytes, randomId128 } from "../../src/native/ids";
import type { RegistrationPair } from "../../src/native/positions";
import { headerEntries } from "../../src/native/session";
import { subjectsOverlap } from "../../src/stream-topics";
import {
  kvStream,
  mailboxesState,
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  readStream,
  storeFanoutMarker,
} from "./cluster";
import { REGISTRATION_STREAM, REGISTRATION_STREAM_ID } from "./frame-builders";

/**
 * A stand-in of the catch-up service, in the store account: it serves
 * `envoy.catchup.v1.<verb>.session.<sid>.<ctx>` for the verbs the native library sends, decodes
 * each request through the contracts' catch-up codec, and publishes each catch-up frame on the
 * context's live subject through the contracts' frame builder. A tail check, a read, a dead
 * letter, a reservation and a settle are answered in catch-up's envelope (`encodeCatchup`). A
 * context change is answered bare, as the service answers one: a registration with
 * `CatchupRegisterResult`, a follow, an unfollow and a retirement with the native context commit
 * answer, a refused change with the native context refusal (each through its declarer's
 * encoder), and a change a test refuses with a Services error as a NATS Services error answer,
 * code 400, whose description is its word. It follows R1 and R2 of the catch-up service's spec as
 * far as the library's cases need:
 * - it reads its own clock, then ENVOY_MAILBOXES' identity and tail together, and returns that
 *   time with the tail in each tail, registration and read answer;
 * - a read takes the copies of the context's own mailbox after `mailbox_seq` (or, for a merged
 *   view, of every mailbox of the session after `read_seq`) up to the tail it captured, reads
 *   them again when the stream's identity changed under it, sends a frame for each in stream
 *   order, each `Nats-Last-Sequence` the previous frame's sequence (the start cursor for the
 *   first), and answers with the last frame's sequence;
 * - a merged view holds every item of the context's own mailbox, and a copy of another mailbox X
 *   of the session only when it is above X's floor (X's recorded `mailbox_seq` when X's position
 *   names the current identity, else 0), the context's registration in force permits its origin
 *   subject and project (the contracts' `scopePermits`, with visibility `unknown` and no
 *   approve-only flag, which a context record does not hold), and it is direct mail to the
 *   session or topic mail whose source is before the registration's cut on a topic the
 *   registration accepted; no marker of another mailbox is in the view;
 * - it holds one outstanding read per context: a second gets `unavailable` with a one-second
 *   retry until the first is answered, its answer is dropped or its answer is delayed;
 * - it holds each context's head in force (`TailState`), which a registration makes a
 *   registration and a retirement a retirement, and a test sets with `tailState`. A follow, an
 *   unfollow or a retirement whose head holds no registration is refused, with no position, and
 *   stores nothing: `retired` for a retirement without `lost`, and `unknown` for a head with
 *   `lost`, no head, or a context it holds no registration of; a retirement of a context whose
 *   head is a retirement without `lost` gets the commit answer of that retirement's position and
 *   registration under its own change id, as the service answers one. The tail check
 *   answers the head: its tail, `retired` with the retirement's sequence, or `unknown`. Told
 *   `registerOnRefusal`, it registers the context again as another instance of the session
 *   would, right after it next refuses one of the context's changes `retired` or `unknown` and
 *   before it serves the next request;
 * - it keeps each request it serves under the id the service stores a queued request under, the
 *   authenticated session and context of its subject with its request id, so two contexts'
 *   requests that carry one request id are both kept and both served. Made with
 *   `storeKey: "request_id"` it keeps a request under its request id alone, as an endpoint that
 *   drops that prefix would: a request whose id another context's request holds is then a
 *   duplicate store, answered `unavailable` as the service answers one, and never served. That
 *   option is the switch of a failing control, which no test sets: native-ids.test.ts run with
 *   the stand-in made so fails its catch-up case, where a session's request is answered as a
 *   duplicate of the request with the same id another context sent first. It keeps them in
 *   memory, never in a stream;
 * - it keeps each sender reservation under its session and publication id, with the instance of
 *   128 random bits it draws from its random source each time it charges the reservation: a
 *   reservation again of a publication it holds reuses it and its instance and charges nothing
 *   more within one refill time of the reservation's making, and charges it again under a new
 *   instance after it. A session given a rate (`senderRate`) has a budget on the stand-in's
 *   clock, refilled from it at that rate up to its burst: a reservation that its empty budget
 *   cannot charge is answered `unavailable` with the reason `sender_rate_limited` and the wait
 *   until the budget holds one message again, and nothing is recorded for its publication. A
 *   session given no rate has a budget that never runs out and no refill time, so a reservation
 *   again of a publication it holds always reuses it. Each settle records its outcome and the
 *   instance it names, and only a settle that names the reservation's open instance closes it,
 *   giving the charge back for `refused`, `not_captured` and `duplicate`: a settle of another
 *   instance, or of one a settle already closed, refunds nothing;
 * - it keeps the `restored_through` of each mailbox identity a test's restore made, and its tail
 *   answer for that identity names it, 0 included; a tail answer for an identity no restore of a
 *   test made leaves it out;
 * - it keeps each dead letter as the intake records it, a CatchupDeadLetterRecord made from the
 *   request's reason and detail and the data copy it reads at the request's mailbox sequence,
 *   which must be in a mailbox of the request's session, else it answers `copy_not_found`; a dead
 *   letter again of a copy whose publication digest it holds gets the first record's sequence.
 *   Beside each record it keeps the context's position as the stream's leader held it just
 *   before the record was kept (`deadLettersOf`).
 *
 * It leaves out the rest: no ENVOY_CATCHUP_REQUESTS queue, replicas, Q, D or S; no context,
 * transfer or dead-letter record in any stream (a record's sequence is a count of its own, and a
 * registration's cut is the sequence ENVOY_NOTIFICATIONS would give its record); no topic limit,
 * context cap, transfer key or profile check; no eligibility interval, and a follow or an unfollow
 * changes the topics the context follows (`follows`) and not the merged view, which reads the
 * topics its registration accepted; no page bound but the one a test sets with
 * `boundNextRead`. Every reservation is counted, and a test refuses one with `refuse`. A merged
 * view under another identity is a `stream_replaced` gap from its first copy. A request of a verb
 * it does not serve (`read`), or one that does not decode, is recorded and not answered.
 */

/** The verbs the native library sends, which the stand-in answers. */
const SERVED_VERBS = [
  "tail",
  "catchup",
  "register",
  "follow",
  "unfollow",
  "retire",
  "deadletter",
  "reserve",
  "settle",
] as const satisfies readonly CatchupVerb[];
export type ServedVerb = (typeof SERVED_VERBS)[number];

/** A decoded request of a served verb. */
export type ServedRequest = CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[ServedVerb][0]];

/** The verbs of a context change, each answered bare. */
const CHANGE_VERBS = [
  "register",
  "follow",
  "unfollow",
  "retire",
] as const satisfies readonly ServedVerb[];
type ChangeVerb = (typeof CHANGE_VERBS)[number];
/** The verbs answered in catch-up's envelope. */
type EnvelopeVerb = Exclude<ServedVerb, ChangeVerb>;

/**
 * How a test refuses a context change: with the context refusal of a word, its `retry_after_ms`
 * 0 unless given, as the service gives every word but a retry word; or with a Services error
 * answer whose description is `serviceError`, as the service answers a change it will not read.
 */
export type ChangeRefusal =
  | { readonly refused: EnvoyContextRefusalWord; readonly retry_after_ms?: number }
  | { readonly serviceError: string };

/** How a test refuses a request of `verb`: a context change as {@link ChangeRefusal} says, and any
 *  other verb with catch-up's refusal. */
export type StandInRefusal<V extends ServedVerb> = V extends ChangeVerb
  ? ChangeRefusal
  : CatchupRefusal;

/** One request the stand-in received, whatever became of it. */
export interface CatchupRequestRecord {
  /** The verb its subject names. */
  readonly verb: string;
  readonly sid: string;
  readonly ctx: string;
  /** The stand-in's clock when the request arrived. */
  readonly receivedAt: number;
  /** The request as it decoded; undefined when `unanswered` says why not. */
  readonly request?: ServedRequest;
  /** Where a decoded request's answer goes in the store account, so a row can answer there itself
   *  while the stand-in holds its own answer. */
  readonly reply?: string;
  /** Why the stand-in answers nothing: an unserved verb, no reply subject, or the decoder's
   *  refusal. */
  readonly unanswered?: string;
  /** The request whose stored id it duplicated: it was answered `unavailable` and not served. */
  readonly duplicateOf?: StoredRequest;
}

/** The change id a request of a change (a registration, a follow, an unfollow or a retirement)
 *  named, if it decoded as one. */
export function changeOf(record: CatchupRequestRecord | undefined): string | undefined {
  const request = record?.request;
  return request !== undefined && "change" in request ? request.change : undefined;
}

/** What a request is kept under: its authenticated session and context with its request id, as
 *  the catch-up service keeps it, or its request id alone. */
export type StoreKey = "authenticated" | "request_id";

/** A request the stand-in kept, which it then served. */
export interface StoredRequest {
  readonly verb: ServedVerb;
  readonly sid: string;
  readonly ctx: string;
  readonly requestId: string;
}

/** A dead letter the stand-in kept: its record's sequence, the record, and the context's position
 *  just before it kept the record, undefined for a context with none. */
export interface StoredCatchupDeadLetter {
  readonly recordSeq: number;
  readonly record: CatchupDeadLetterRecord;
  readonly positionBeforeStore: EnvoyNativePosition | undefined;
}

/** One settle of a sender reservation: its outcome and the instance it named. */
export interface SenderSettle {
  readonly outcome: CatchupSettleOutcome;
  readonly instance: string;
}

/** A sender reservation the stand-in holds. */
export interface SenderReservation {
  readonly sid: string;
  readonly publicationId: string;
  readonly source: string;
  /** How many reservations it answered: the first made it, and each later one reused it or
   *  charged it again. A reservation the empty budget refused is not one of them. */
  readonly reserves: number;
  /** The instance of each charge, in the order drawn: the first, and one more for each charge
   *  again after a refill time. */
  readonly instances: readonly string[];
  /** Each settle, in order. */
  readonly settles: readonly SenderSettle[];
  /** Whether a settle gave a charge back. */
  readonly refunded: boolean;
}

/**
 * A session's sender rate, on the stand-in's clock: a budget of at most `burst` messages that
 * gains one message each `messageMs`, so r = 1000 / `messageMs` messages a second. Its refill
 * time, within which a reservation again of a publication reuses the reservation and its
 * instance, is max(1, ⌈`burst` / r⌉) seconds, the T of the contracts' CATCHUP_BUDGET_ENTRIES_MAX.
 */
export interface SenderRate {
  readonly burst: number;
  readonly messageMs: number;
}

/** A context's head in force: a registration (`registered`); a retirement (`retired`, with the
 *  retirement record's sequence), which a whole-store recovery marked `lost`; or `unknown`, a head
 *  with `lost`, a creation record alone, or no head. Its tail check answers its tail, `retired`
 *  for a retirement without `lost`, and `unknown` for the rest. */
export type TailState =
  | { readonly state: "registered" }
  | { readonly state: "retired"; readonly retirementSeq: number; readonly lost?: true }
  | { readonly state: "unknown" };

/** A follow or an unfollow the stand-in applied: its verb, its topics and its commit answer. */
export interface AppliedChange {
  readonly verb: "follow" | "unfollow";
  readonly topics: readonly string[];
  readonly answer: EnvoyContextCommitAnswer;
}

/** A registration answer's first watermark: `accounted_at` is required above 0. */
export interface Watermark {
  readonly accounted_seq: number;
  readonly accounted_at?: string;
}

/** Which frame of the next catch-up read is left out: the middle one, the last one, or the one at
 *  an index from 0. */
export type DroppedFrame = "middle" | "last" | number;

export interface CatchupStandInOptions {
  /** A store-account connection (`cluster.connectStore("catchup")`), which the stand-in uses and
   *  leaves open. */
  readonly connection: NatsConnection;
  /** The stand-in's clock, milliseconds since the Unix epoch: its receive times and the times its
   *  answers return. `Date.now` unless given. */
  readonly now?: () => number;
  /** What it keeps each request under: `authenticated` unless given. `request_id` is the failing
   *  control's switch, which no test sets (above). */
  readonly storeKey?: StoreKey;
  /** Whether it stores each new registration's marker in the context's mailbox before it
   *  answers, as fan-out applies the registration: yes unless given. */
  readonly markRegistrations?: boolean;
  /** The random source it draws each reservation's instance from: the platform's cryptographic
   *  one unless given, as a session's is. */
  readonly random?: RandomBytes;
}

export interface CatchupStandIn {
  /** Every request, in the order it arrived. */
  readonly requests: readonly CatchupRequestRecord[];
  /** The requests of `verb` from `user`'s context, in the order they arrived. */
  requestsOf(verb: string, user: NativeSessionUser): CatchupRequestRecord[];
  /** Every request it kept, in the order it kept them. */
  readonly stored: readonly StoredRequest[];
  /** The dead letters kept for `user`'s context, in the order they were kept. */
  deadLettersOf(user: NativeSessionUser): readonly StoredCatchupDeadLetter[];
  /** The reservations of session `sid`'s sends, in the order they were made. */
  reservations(sid: string): readonly SenderReservation[];
  /** Gives session `sid` the sender rate `rate` from now on, with a full budget: its reservations
   *  then charge that budget, refilled on the stand-in's clock. */
  senderRate(sid: string, rate: SenderRate): void;
  /** Answers the next `times` requests of `verb` with `refusal`: an `unavailable` or a
   *  `transfer_pending` with its `retry_after_ms`, a change refused for good or with a Services
   *  error, a tail check `unavailable` as a failed metadata read answers it, … */
  refuse<V extends ServedVerb>(verb: V, refusal: StandInRefusal<V>, times?: number): void;
  /** Holds the next `times` answers of `verb` until {@link release}; a held read stays the
   *  context's outstanding one. */
  hold(verb: ServedVerb, times?: number): void;
  /** Holds the next `times` answers of `verb` until {@link release}, as {@link hold} does, but a
   *  delayed read is not the context's outstanding one: its next read is served meanwhile, as when
   *  an answer is slow on its way and a later attempt reaches the service. */
  delay(verb: ServedVerb, times?: number): void;
  /** Serves the next `times` requests of `verb` only at {@link release}, as requests that reach
   *  the service late: each answer captures the stream, and a tail answer its `restored_through`,
   *  when it is served. */
  defer(verb: ServedVerb, times?: number): void;
  /** Sends every held answer of `verb` (of every verb when none is given), in the order they were
   *  held, then serves its deferred requests in the order they came, and returns how many of
   *  both it sent or served. */
  release(verb?: ServedVerb): number;
  /** Sends none of the next `times` answers of `verb`, as an answer lost on its way. */
  dropAnswer(verb: ServedVerb, times?: number): void;
  /** Leaves one frame out of the next catch-up read that sends any; its answer still names the
   *  read's last frame. */
  dropFrame(which: DroppedFrame): void;
  /** Puts `gap` in the answer of the next catch-up read, as a read that returned no copy above
   *  the context's watermark reports a retention gap. */
  answerGap(gap: CatchupGap): void;
  /** The context's head in force from now on, which its tail checks, follows, unfollows and
   *  retirements answer by. */
  tailState(sid: string, ctx: string, state: TailState): void;
  /** The first watermark the context's registrations return from now on, in place of the
   *  captured tail and time. */
  watermark(sid: string, ctx: string, watermark: Watermark): void;
  /** The results of the context's registrations, in the order they were made: a retry of one,
   *  its change id again, gets the first's result again and adds none. */
  registered(sid: string, ctx: string): readonly CatchupRegisterResult[];
  /** The follows and unfollows the context's head applied, in order: a retry of one, its change
   *  id again, gets the first's answer again and adds none, unless its record aged out first. */
  applied(sid: string, ctx: string): readonly AppliedChange[];
  /** The topics the context follows now: its registration's, and as each applied follow and
   *  unfollow left them since. */
  follows(sid: string, ctx: string): readonly string[];
  /** Forgets the record of each follow and unfollow of the context, as the record of a change
   *  ages out: a retry of one is then a new application of it, answered by the head now. */
  ageOutChanges(sid: string, ctx: string): void;
  /** Registers the context again as another instance of its session would, with the topics the
   *  context follows, right after the stand-in next refuses one of its follows, unfollows or
   *  retirements `retired` or `unknown`, before it serves the next request. */
  registerOnRefusal(sid: string, ctx: string): void;
  /** Stores the marker of the context's registration in force in its mailbox now, as fan-out
   *  stores it when it applies the registration, and returns its sequence; under `nonce`, as
   *  fan-out stores the same marker again under the marker's id and a retry nonce. */
  storeRegistrationMarker(sid: string, ctx: string, nonce?: string): Promise<number>;
  /** Stores no marker for the context's next new registration, whatever `markRegistrations`
   *  says: the test stores it with {@link storeRegistrationMarker} where its case puts it. */
  leaveUnmarked(sid: string, ctx: string): void;
  /** Answers the context's next new registration from its head with `pair` and makes no record or
   *  marker, as the service answers a registration again of the accepted set whose record expired;
   *  a control names a pair the head does not hold. */
  answerFromHead(sid: string, ctx: string, pair: RegistrationPair): void;
  /** Ends the next catch-up read on its budget after `frames` frames: its answer names
   *  `bound_ended`, and the copies past them are withheld. */
  boundNextRead(frames: number): void;
  /** The restore that made mailbox identity `identity` kept every copy through `through`: the
   *  tail answer for `identity` names it from now on. */
  restoredThrough(identity: string, through: number): void;
  /** Stops serving: drains its subscription, waits for the request it is serving, and sends no
   *  held answer. */
  close(): Promise<void>;
}

/** What a request is answered with: its text, and the headers a Services error answer carries. */
interface Reply {
  readonly text: string;
  readonly headers?: MsgHdrs;
}

/** An answer on its way: its verb, the context it is for and where it goes. */
interface Answer extends Reply {
  readonly verb: ServedVerb;
  readonly context: string;
  readonly reply: string;
}

/** A decoded request a test deferred: its verb, session, context, body and reply subject. */
interface Deferred {
  readonly verb: ServedVerb;
  readonly sid: string;
  readonly ctx: string;
  readonly request: ServedRequest;
  readonly reply: string;
}

/** The values a knob gives the next requests of each verb, one per request. */
class Countdown<T> {
  private readonly queued = new Map<ServedVerb, T[]>();
  add(verb: ServedVerb, value: T, times: number): void {
    if (!Number.isSafeInteger(times) || times < 1) throw new RangeError(`${times} is no count`);
    this.queued.set(verb, [...(this.queued.get(verb) ?? []), ...Array<T>(times).fill(value)]);
  }
  take(verb: ServedVerb): T | undefined {
    return this.queued.get(verb)?.shift();
  }
}

/** The index of the frame `which` leaves out of a read of `count` frames. */
function droppedIndex(which: DroppedFrame, count: number): number {
  if (which === "middle") return Math.floor((count - 1) / 2);
  if (which === "last") return count - 1;
  return which;
}

/** A session's sender budget: its rate, the messages it holds, and the time on the stand-in's
 *  clock up to which they are refilled. */
interface Budget {
  readonly rate: SenderRate;
  balance: number;
  refilledAt: number;
}

/** A reservation the stand-in holds: what `reservations` returns of it, with the instance of its
 *  charge in force, the time that charge was made, and whether no settle has closed it yet. */
interface HeldReservation {
  readonly sid: string;
  readonly publicationId: string;
  readonly source: string;
  reserves: number;
  readonly instances: string[];
  readonly settles: SenderSettle[];
  refunded: boolean;
  instance: string;
  madeAt: number;
  open: boolean;
}

/** The refill time of `rate` in milliseconds: max(1, ⌈burst / r⌉) seconds (SenderRate). */
function refillTimeMs(rate: SenderRate): number {
  return Math.max(1, Math.ceil((rate.burst * rate.messageMs) / 1000)) * 1000;
}

/** Refills `budget` up to `at`: one message for each whole `messageMs` since the time it was
 *  refilled to, up to its burst, from which time the next message is counted. */
function refill(budget: Budget, at: number): void {
  const { burst, messageMs } = budget.rate;
  const gained = Math.max(0, Math.floor((at - budget.refilledAt) / messageMs));
  budget.balance = Math.min(burst, budget.balance + gained);
  budget.refilledAt = budget.balance === burst ? at : budget.refilledAt + gained * messageMs;
}

/** Starts the stand-in on `options.connection`, subscribed once the returned promise resolves. */
export async function catchupStandIn(options: CatchupStandInOptions): Promise<CatchupStandIn> {
  const { connection } = options;
  const now = options.now ?? Date.now;
  const random = options.random ?? cryptoRandomBytes;
  const jsm: JetStreamManager = await jetstreamManager(connection, { checkAPI: false });
  const requests: CatchupRequestRecord[] = [];
  const deadLetters = new Map<string, StoredCatchupDeadLetter>();
  const refusals = new Countdown<CatchupRefusal | ChangeRefusal>();
  const holds = new Countdown<true>();
  const drops = new Countdown<true>();
  const delays = new Countdown<true>();
  const defers = new Countdown<true>();
  const held: Answer[] = [];
  /** The requests a test deferred, which `release` serves. */
  const deferred: Deferred[] = [];
  /** The contexts whose read is outstanding. */
  const reading = new Set<string>();
  /** Each context's head in force; a context with none answers its tail check as registered. */
  const heads = new Map<string, TailState>();
  const watermarks = new Map<string, Watermark>();
  const registrations = new Map<string, CatchupRegisterResult>();
  /** Each retirement's answer, by its context and change id. */
  const retirements = new Map<string, EnvoyContextCommitAnswer>();
  /** The commit answer of each context's retirement in force, by its context. */
  const retiredBy = new Map<string, EnvoyContextCommitAnswer>();
  /** Each follow's and unfollow's answer, by its context and change id, until it ages out. */
  const changeRecords = new Map<string, EnvoyContextCommitAnswer>();
  /** Each context's applied follows and unfollows, in order. */
  const appliedChanges = new Map<string, AppliedChange[]>();
  /** The topics each context follows. */
  const followSets = new Map<string, readonly string[]>();
  /** The contexts another instance registers again after the next refusal of a change. */
  const otherInstance = new Set<string>();
  const storeKey = options.storeKey ?? "authenticated";
  /** Each kept request, by the key `storeKey` names, in the order it was kept. */
  const store = new Map<string, StoredRequest>();
  /** Each reservation, by `<sid>.<publication id>`. */
  const reservations = new Map<string, HeldReservation>();
  /** Each session's sender budget, for a session given a rate. */
  const budgets = new Map<string, Budget>();
  let droppedFrame: DroppedFrame | undefined;
  let answerGap: CatchupGap | undefined;
  let recordSeq = 0;
  /** The frames the next read sends before its budget ends it, when a test set one. */
  let nextBound: number | undefined;
  /** Each context's registration in force: what it accepted and its cut. */
  const inForce = new Map<
    string,
    {
      readonly request: CatchupRegisterRequest;
      readonly result: CatchupRegisterResult;
      readonly cut: number;
    }
  >();
  /** A sent frame can be lost, so only the context's durable watermark clears a retention gap. */
  const owedGaps = new Set<string>();
  /** The contexts whose next new registration gets no marker from the stand-in. */
  const unmarked = new Set<string>();
  /** The pair each context's next new registration is answered with from its head. */
  const headPairs = new Map<string, RegistrationPair>();
  /** Each mailbox identity's `restored_through`. */
  const boundaries = new Map<string, bigint>();
  let positions: KV | undefined;

  function send(answer: Answer): void {
    if (answer.verb === "catchup") reading.delete(answer.context);
    connection.publish(
      answer.reply,
      answer.text,
      answer.headers === undefined ? undefined : { headers: answer.headers }
    );
  }

  /** Sends `answer` unless a knob holds or drops it. */
  function deliver(answer: Answer): void {
    if (drops.take(answer.verb) !== undefined) {
      if (answer.verb === "catchup") reading.delete(answer.context);
    } else if (holds.take(answer.verb) !== undefined) {
      held.push(answer);
    } else if (delays.take(answer.verb) !== undefined) {
      if (answer.verb === "catchup") reading.delete(answer.context);
      held.push(answer);
    } else {
      send(answer);
    }
  }

  /** Reads the clock, then ENVOY_MAILBOXES' identity and tail. */
  async function capture() {
    const at = formatNatsTimeStamp(BigInt(Math.floor(now())) * 1_000_000n);
    return { at, ...(await mailboxesState(jsm)) };
  }

  async function positionOf(
    subject: string,
    identity: string
  ): Promise<EnvoyNativePosition | undefined> {
    const mailbox = parseSessionMailboxSubject(subject);
    if (mailbox === undefined) return undefined;
    positions ??= await new Kvm(connection).open(ENVOY_POSITIONS_BUCKET);
    const entry = await positions.get(envoyNativePositionKey(mailbox.sid, mailbox.ctx));
    if (entry === null || entry.operation !== "PUT") return undefined;
    try {
      const position = decodeEnvoyNativePosition(entry.string());
      return position.mailbox_stream_id === identity ? position : undefined;
    } catch {
      return undefined;
    }
  }

  /** The items of `items` in context `ctx`'s merged view under `identity`: all of its own
   *  mailbox's, and a copy of another mailbox of the session above that mailbox's floor that the
   *  registration in force permits and admits. */
  async function view(
    sid: string,
    ctx: string,
    identity: string,
    items: readonly StoredMsg[]
  ): Promise<StoredMsg[]> {
    const own = sessionMailboxSubject(sid, ctx);
    const registration = inForce.get(`${sid}.${ctx}`);
    const floors = new Map<string, number>();
    const kept: StoredMsg[] = [];
    for (const item of items) {
      if (item.subject === own) {
        kept.push(item);
        continue;
      }
      if (registration === undefined) continue;
      const headers = new Map(headerEntries(item.header));
      const originSubject = headers.get(ORIGIN_SUBJECT_HEADER);
      const originProject = headers.get(ORIGIN_PROJECT_HEADER);
      if (
        headers.has(MARKER_HEADER) ||
        originSubject === undefined ||
        originProject === undefined
      ) {
        continue;
      }
      let floor = floors.get(item.subject);
      if (floor === undefined) {
        floor = (await positionOf(item.subject, identity))?.mailbox_seq ?? 0;
        floors.set(item.subject, floor);
      }
      if (item.seq <= floor) continue;
      const { scope, read_only, projects, topics } = registration.request;
      if (
        !scopePermits(scope, read_only, false, projects, originProject, originSubject, "unknown")
      ) {
        continue;
      }
      const direct =
        originSubject === agentSubject(originProject === "" ? NO_PROJECT : originProject, sid);
      const source = parseSequence(headers.get(SOURCE_SEQ_HEADER) ?? "");
      const followed =
        source !== undefined &&
        source < BigInt(registration.cut) &&
        topics.some((topic) => subjectsOverlap(topic, originSubject));
      if (direct || followed) kept.push(item);
    }
    return kept;
  }

  async function catchup(
    sid: string,
    ctx: string,
    request: CatchupWireTypes["CatchupCatchupRequest"]
  ): Promise<CatchupFramesResult> {
    const context = `${sid}.${ctx}`;
    const merged = "read_seq" in request;
    const filter = merged
      ? `${ENVOY_SESSION_MAILBOX_PREFIX}${sid}.*`
      : sessionMailboxSubject(sid, ctx);
    const cursor = merged ? request.read_seq : request.mailbox_seq;
    // The copies after the cursor up to the tail it captured, read again when the stream's
    // identity changed under them.
    let captured = await capture();
    let items = await readStream(jsm, ENVOY_MAILBOXES_STREAM, filter, cursor + 1, captured.tail);
    while ((await mailboxesState(jsm)).identity !== captured.identity) {
      captured = await capture();
      items = await readStream(jsm, ENVOY_MAILBOXES_STREAM, filter, cursor + 1, captured.tail);
    }
    const { at, identity, tail } = captured;
    if (merged) items = await view(sid, ctx, identity, items);
    const bound = nextBound;
    nextBound = undefined;
    const boundEnded = bound !== undefined && items.length > bound;
    if (boundEnded) items = items.slice(0, bound);
    const drop =
      droppedFrame === undefined || items.length === 0
        ? -1
        : droppedIndex(droppedFrame, items.length);
    if (items.length > 0) droppedFrame = undefined;
    const position = owedGaps.has(context)
      ? await positionOf(sessionMailboxSubject(sid, ctx), identity)
      : undefined;
    if (position?.accounted_at !== undefined) owedGaps.delete(context);
    const watermark = position?.accounted_seq ?? inForce.get(context)?.result.accounted_seq ?? 0;
    let retentionGap =
      owedGaps.has(context) &&
      answerGap === undefined &&
      !(merged && request.mailbox_stream_id !== identity);
    const live = sessionLiveSubject(sid, ctx);
    let last = cursor;
    for (const [index, item] of items.entries()) {
      const storedAtNs = parseNatsTimeStamp(item.timestamp);
      if (storedAtNs === undefined) {
        throw new Error(`message ${item.seq} of ${ENVOY_MAILBOXES_STREAM} has no stored time`);
      }
      const frame = buildServiceFrame({
        kind: "catchup",
        stored: {
          subject: item.subject,
          sequence: BigInt(item.seq),
          storedAtNs,
          headers: headerEntries(item.header),
        },
        readStreamId: identity,
        requestId: request.request_id,
        lastSequence: BigInt(last),
        retentionGap: retentionGap && item.seq > watermark && !item.header.has(MARKER_HEADER),
      });
      if (!frame.ok) {
        throw new Error(
          `the contracts refuse a catch-up frame of message ${item.seq}: ${JSON.stringify(frame.refusal)}`
        );
      }
      last = item.seq;
      if (item.seq > watermark && !item.header.has(MARKER_HEADER)) retentionGap = false;
      if (index !== drop) connection.publish(live, item.data, { headers: msgHeaders(frame.value) });
    }
    let gap: CatchupGap | null = null;
    if (answerGap !== undefined) {
      gap = answerGap;
      answerGap = undefined;
    } else if (merged && request.mailbox_stream_id !== identity) {
      gap = { kind: "stream_replaced", first_seq: BigInt(items[0]?.seq ?? tail + 1) };
    } else if (retentionGap) {
      gap = { kind: "retention", first_seq: BigInt(last + 1) };
    }
    return {
      mailbox_stream_id: identity,
      tail_seq: tail,
      tail_at: at,
      last_frame_seq: last,
      gap,
      bound_ended: boundEnded,
    };
  }

  /** Stores the marker of the context's registration in force in its mailbox now, under `nonce`
   *  when given. */
  async function storeRegistrationMarker(
    sid: string,
    ctx: string,
    nonce?: string
  ): Promise<number> {
    const registration = inForce.get(`${sid}.${ctx}`);
    if (registration === undefined) throw new Error(`context ${sid}.${ctx} holds no registration`);
    return storeFanoutMarker(connection, {
      kind: "registration",
      mailboxSubject: sessionMailboxSubject(sid, ctx),
      sourceStreamId: REGISTRATION_STREAM_ID,
      sourceSeq: BigInt(registration.result.commit.registration_seq),
      ...(nonce === undefined ? {} : { nonce }),
    });
  }

  /** The registration of change `request.change` of context `sid`.`ctx`, made at its first
   *  request: its record, the context's registration in force, follow set and head, and its marker
   *  unless the stand-in leaves it out. A retry of it gets its result again. */
  async function register(
    sid: string,
    ctx: string,
    request: CatchupRegisterRequest
  ): Promise<CatchupRegisterResult> {
    const context = `${sid}.${ctx}`;
    const { change } = request;
    const key = `${context}.${change}`;
    let result = registrations.get(key);
    if (result === undefined) {
      const { at, identity, tail } = await capture();
      const notifications = await jsm.streams.info(NOTIFICATIONS_STREAM);
      const fromHead = headPairs.get(context);
      headPairs.delete(context);
      if (fromHead === undefined) recordSeq += 1;
      const pair = fromHead ?? {
        registration_seq: recordSeq,
        registration_stream: REGISTRATION_STREAM,
      };
      // Only the pair is taken from a head: the answer names this registration's change.
      const { registration_seq, registration_stream } = pair;
      result = {
        commit: {
          change,
          seq: registration_seq,
          registration_seq,
          registration_stream,
          watermark: { seq: tail, at },
        },
        mailbox_stream_id: identity,
        ...(watermarks.get(context) ?? { accounted_seq: tail, accounted_at: at }),
      };
      registrations.set(key, result);
      inForce.set(context, { request, result, cut: notifications.state.last_seq + 1 });
      followSets.set(context, [...request.topics]);
      if (result.accounted_at === undefined) owedGaps.add(context);
      else owedGaps.delete(context);
      if (
        fromHead === undefined &&
        options.markRegistrations !== false &&
        !unmarked.delete(context)
      ) {
        await storeRegistrationMarker(sid, ctx);
      }
    }
    heads.set(context, { state: "registered" });
    retiredBy.delete(context);
    return result;
  }

  /**
   * What a follow, an unfollow or a retirement of context `sid`.`ctx` is answered by: the commit
   * answer of its registration in force, when its head holds one; else the refusal, `retired` for a
   * retirement without `lost` and `unknown` for any other head. After a refusal, another instance
   * registers the context again where a test said so (`registerOnRefusal`).
   */
  async function headAnswer(
    sid: string,
    ctx: string
  ): Promise<
    { readonly commit: EnvoyContextCommitAnswer } | { readonly refused: "retired" | "unknown" }
  > {
    const context = `${sid}.${ctx}`;
    const head = heads.get(context) ?? { state: "registered" };
    const registration = inForce.get(context);
    if (head.state === "registered" && registration !== undefined) {
      return { commit: registration.result.commit };
    }
    if (registration !== undefined && otherInstance.delete(context)) {
      await register(sid, ctx, {
        ...registration.request,
        request_id: randomId128(random),
        change: randomId128(random),
        topics: followSets.get(context) ?? registration.request.topics,
      });
    }
    return { refused: head.state === "retired" && head.lost !== true ? "retired" : "unknown" };
  }

  /** The commit answer retirement `change` of context `context` gets when the head holds the
   *  retirement at `retirementSeq`: that retirement's position and registration, its own or under
   *  the registration in force for a head a test set, under `change`. */
  function retirementInForce(
    context: string,
    retirementSeq: number,
    change: string
  ): EnvoyContextCommitAnswer {
    const kept = retiredBy.get(context);
    if (kept?.seq === retirementSeq) return { ...kept, change };
    const registration = inForce.get(context);
    if (registration === undefined) throw new Error(`context ${context} holds no registration`);
    return { ...registration.result.commit, change, seq: retirementSeq };
  }

  /** The bare refusal of change `change`, through the context refusal's encoder. */
  function refusedChange(
    change: string,
    refused: EnvoyContextRefusalWord,
    retryAfterMs: number
  ): Reply {
    return { text: encodeEnvoyContextRefusal({ change, refused, retry_after_ms: retryAfterMs }) };
  }

  /** The bare answer of one decoded change of `verb`: its result, or `refusal` where a test set
   *  one. */
  async function answerChange(
    verb: ChangeVerb,
    sid: string,
    ctx: string,
    request: ServedRequest,
    refusal: ChangeRefusal | undefined
  ): Promise<Reply> {
    const context = `${sid}.${ctx}`;
    const { change } = request as { readonly change: string };
    if (refusal !== undefined) {
      if ("refused" in refusal) {
        return refusedChange(change, refusal.refused, refusal.retry_after_ms ?? 0);
      }
      // nats.go's micro package writes a Services error answer so: the description and the code
      // as headers, and no body.
      const block = headers();
      block.set("Nats-Service-Error", refusal.serviceError);
      block.set("Nats-Service-Error-Code", "400");
      return { text: "", headers: block };
    }
    switch (verb) {
      case "register": {
        const result = await register(sid, ctx, request as CatchupRegisterRequest);
        return { text: encodeCatchup("CatchupRegisterResult", result) };
      }
      case "follow":
      case "unfollow": {
        const { topics } = request as CatchupWireTypes["CatchupFollowRequest"];
        const key = `${context}.${change}`;
        let result = changeRecords.get(key);
        if (result === undefined) {
          const held = await headAnswer(sid, ctx);
          if ("refused" in held) return refusedChange(change, held.refused, 0);
          recordSeq += 1;
          result = { ...held.commit, change, seq: recordSeq };
          changeRecords.set(key, result);
          const followed = followSets.get(context) ?? [];
          followSets.set(
            context,
            verb === "follow"
              ? [...followed, ...topics.filter((topic) => !followed.includes(topic))]
              : followed.filter((topic) => !topics.includes(topic))
          );
          appliedChanges.set(context, [
            ...(appliedChanges.get(context) ?? []),
            { verb, topics: [...topics], answer: result },
          ]);
        }
        return { text: encodeEnvoyContextCommitAnswer(result) };
      }
      case "retire": {
        const kept = retirements.get(`${context}.${change}`);
        if (kept !== undefined) return { text: encodeEnvoyContextCommitAnswer(kept) };
        const head = heads.get(context) ?? { state: "registered" };
        if (head.state === "retired" && head.lost !== true) {
          return {
            text: encodeEnvoyContextCommitAnswer(
              retirementInForce(context, head.retirementSeq, change)
            ),
          };
        }
        const held = await headAnswer(sid, ctx);
        if ("refused" in held) return refusedChange(change, held.refused, 0);
        recordSeq += 1;
        const result = { ...held.commit, change, seq: recordSeq };
        retirements.set(`${context}.${change}`, result);
        retiredBy.set(context, result);
        heads.set(context, { state: "retired", retirementSeq: recordSeq });
        return { text: encodeEnvoyContextCommitAnswer(result) };
      }
    }
  }

  /** The result, or the refusal, of one decoded request of `verb`, answered in catch-up's
   *  envelope. */
  async function answer(
    verb: EnvelopeVerb,
    sid: string,
    ctx: string,
    request: ServedRequest,
    refusal: CatchupRefusal | undefined
  ): Promise<CatchupAnswer<unknown>> {
    const context = `${sid}.${ctx}`;
    const { request_id } = request;
    if (refusal !== undefined) return { request_id, refusal };
    switch (verb) {
      case "tail": {
        const head = heads.get(context) ?? { state: "registered" };
        if (head.state === "retired" && head.lost !== true) {
          return { request_id, refusal: { code: "retired", retirement_seq: head.retirementSeq } };
        }
        if (head.state !== "registered") return { request_id, refusal: { code: "unknown" } };
        const { at, identity, tail } = await capture();
        const boundary = boundaries.get(identity);
        const result: CatchupTailResult = {
          mailbox_stream_id: identity,
          tail_seq: tail,
          tail_at: at,
          predecessor_mail: false,
          ...(boundary === undefined ? {} : { restored_through: Number(boundary) }),
        };
        return { request_id, result };
      }
      case "catchup": {
        const read = request as CatchupWireTypes["CatchupCatchupRequest"];
        return { request_id, result: await catchup(sid, ctx, read) };
      }
      case "deadletter": {
        const refused = request as CatchupWireTypes["CatchupDeadLetterRequest"];
        const copy = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
          seq: refused.mailbox_seq,
        });
        if (
          copy === null ||
          copy.header.has(MARKER_HEADER) ||
          parseSessionMailboxSubject(copy.subject)?.sid !== sid
        ) {
          return { request_id, refusal: { code: "copy_not_found" } };
        }
        const { identity } = await mailboxesState(jsm);
        const digest = copy.header.get(PUBLICATION_DIGEST_HEADER);
        const key = `${context}.${digest}`;
        let stored = deadLetters.get(key);
        if (stored === undefined) {
          const originProject = copy.header.get(ORIGIN_PROJECT_HEADER);
          // A stored copy names no sender routing, which the native DeadLetter form requires.
          const record = decodeCatchup(
            "CatchupDeadLetterRecord",
            encodeCatchup("CatchupDeadLetterRecord", {
              recipient_session_id: sid,
              recipient_context_id: ctx,
              mailbox_stream_id: identity,
              mailbox_subject: copy.subject,
              mailbox_seq: copy.seq,
              publication_digest: digest,
              origin_subject: copy.header.get(ORIGIN_SUBJECT_HEADER),
              ...(originProject === "" ? {} : { origin_project: originProject }),
              reason: refused.reason,
              ...(refused.detail === undefined ? {} : { detail: refused.detail }),
            })
          );
          // A replica read could hide a position written before this request.
          const position = await jsm.streams.getMessage(kvStream(ENVOY_POSITIONS_BUCKET), {
            last_by_subj: nativePositionKeySubject(sid, ctx),
          });
          const positionBeforeStore =
            position === null
              ? undefined
              : decodeEnvoyNativePosition(new TextDecoder().decode(position.data));
          recordSeq += 1;
          stored = { recordSeq, record, positionBeforeStore };
          deadLetters.set(key, stored);
        }
        return { request_id, result: { record_seq: stored.recordSeq } };
      }
      case "reserve": {
        const { publication_id, source } = request as CatchupWireTypes["CatchupReserveRequest"];
        const key = `${sid}.${publication_id}`;
        const at = now();
        const budget = budgets.get(sid);
        const reservation = reservations.get(key);
        if (
          reservation !== undefined &&
          (budget === undefined || at < reservation.madeAt + refillTimeMs(budget.rate))
        ) {
          reservation.reserves += 1;
          return { request_id, result: { counted: true, instance: reservation.instance } };
        }
        if (budget !== undefined) {
          refill(budget, at);
          if (budget.balance < 1) {
            const wait = Math.max(1, budget.refilledAt + budget.rate.messageMs - at);
            return {
              request_id,
              refusal: { code: "unavailable", retry_after_ms: wait, reason: "sender_rate_limited" },
            };
          }
          budget.balance -= 1;
        }
        const instance = randomId128(random);
        if (reservation === undefined) {
          reservations.set(key, {
            sid,
            publicationId: publication_id,
            source,
            reserves: 1,
            instances: [instance],
            settles: [],
            refunded: false,
            instance,
            madeAt: at,
            open: true,
          });
        } else {
          reservation.reserves += 1;
          reservation.instances.push(instance);
          reservation.instance = instance;
          reservation.madeAt = at;
          reservation.open = true;
        }
        return { request_id, result: { counted: true, instance } };
      }
      case "settle": {
        const { publication_id, instance, outcome } =
          request as CatchupWireTypes["CatchupSettleRequest"];
        const reservation = reservations.get(`${sid}.${publication_id}`);
        let refunded = false;
        if (reservation !== undefined) {
          reservation.settles.push({ outcome, instance });
          if (reservation.open && reservation.instance === instance) {
            reservation.open = false;
            if (outcome !== "stored" && outcome !== "uncertain") {
              reservation.refunded = true;
              refunded = true;
              const budget = budgets.get(sid);
              if (budget !== undefined) {
                budget.balance = Math.min(budget.rate.burst, budget.balance + 1);
              }
            }
          }
        }
        return { request_id, result: { refunded } };
      }
    }
  }

  /** Whether `verb` is a context change, answered bare. */
  const isChange = (verb: ServedVerb): verb is ChangeVerb =>
    (CHANGE_VERBS as readonly ServedVerb[]).includes(verb);

  /** The text of envelope answer `value` of `verb`, through the codec's answer type. */
  const encode = (verb: EnvelopeVerb, value: CatchupAnswer<unknown>) =>
    encodeCatchup(CATCHUP_VERB_TYPES[verb][1], value as never);

  /** What a served request the service cannot take now is answered: `unavailable`, with the
   *  service's interval, bare for a change. */
  function unavailable(verb: ServedVerb, request: ServedRequest): Reply {
    if (isChange(verb)) {
      const { change } = request as { readonly change: string };
      return refusedChange(change, "unavailable", CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
    }
    const refusal: CatchupRefusal = {
      code: "unavailable",
      retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
    };
    return { text: encode(verb, { request_id: request.request_id, refusal }) };
  }

  async function receive(message: Msg): Promise<void> {
    const receivedAt = now();
    const [, , , verb = "", , sid = "", ctx = ""] = message.subject.split(".");
    const base = { verb, sid, ctx, receivedAt };
    const served = SERVED_VERBS.find((each) => each === verb);
    if (served === undefined) {
      requests.push({ ...base, unanswered: `the stand-in serves no ${verb}` });
      return;
    }
    if (message.reply === undefined || message.reply === "") {
      requests.push({ ...base, unanswered: "a request with no reply subject" });
      return;
    }
    let request: ServedRequest;
    try {
      if (sessionServiceSubject(served, sid, ctx) !== message.subject) {
        throw new Error(`${message.subject} is no session service subject`);
      }
      request = decodeCatchup(CATCHUP_VERB_TYPES[served][0], message.string());
    } catch (error) {
      requests.push({
        ...base,
        unanswered: error instanceof Error ? error.message : String(error),
      });
      return;
    }
    const context = `${sid}.${ctx}`;
    const key =
      storeKey === "authenticated" ? `${context}.${request.request_id}` : request.request_id;
    const holder = store.get(key);
    if (holder !== undefined && (holder.sid !== sid || holder.ctx !== ctx)) {
      // A duplicate store: the request is lost, and the service answers it `unavailable`.
      requests.push({ ...base, request, duplicateOf: holder });
      connection.publish(message.reply, unavailable(served, request).text);
      return;
    }
    if (holder === undefined) {
      store.set(key, { verb: served, sid, ctx, requestId: request.request_id });
    }
    requests.push({ ...base, request, reply: message.reply });
    const entry: Deferred = { verb: served, sid, ctx, request, reply: message.reply };
    if (defers.take(served) !== undefined) {
      deferred.push(entry);
      return;
    }
    await serve(entry);
  }

  /** Serves one kept request: its answer, unless a read of its context is outstanding. */
  async function serve({ verb, sid, ctx, request, reply }: Deferred): Promise<void> {
    const context = `${sid}.${ctx}`;
    if (verb === "catchup" && reading.has(context)) {
      connection.publish(reply, unavailable(verb, request).text);
      return;
    }
    if (verb === "catchup") reading.add(context);
    let answered: Reply;
    try {
      const refusal = refusals.take(verb);
      answered = isChange(verb)
        ? await answerChange(verb, sid, ctx, request, refusal as ChangeRefusal | undefined)
        : {
            text: encode(
              verb,
              await answer(verb, sid, ctx, request, refusal as CatchupRefusal | undefined)
            ),
          };
    } catch (error) {
      reading.delete(context);
      throw error;
    }
    deliver({ verb, context, reply, ...answered });
  }

  // Requests are served one after another, in the order they arrived.
  let serving: Promise<void> = Promise.resolve();
  const subscription = connection.subscribe(`${ENVOY_CATCHUP_PREFIX}*.session.*.*`, {
    callback: (error, message) => {
      if (error !== null) return;
      serving = serving.then(() =>
        receive(message).catch((failure: unknown) => {
          console.error(`catch-up stand-in: ${message.subject}: ${String(failure)}`);
        })
      );
    },
  });
  await connection.flush();

  return {
    requests,
    requestsOf: (verb, user) =>
      requests.filter(
        (record) => record.verb === verb && record.sid === user.sid && record.ctx === user.ctx
      ),
    get stored() {
      return [...store.values()];
    },
    // A snapshot: Bun's toMatchObject writes its matchers into the object it reads, which would
    // change the stored record a later read of the row compares.
    deadLettersOf: (user) =>
      structuredClone(
        [...deadLetters.values()].filter(
          ({ record }) =>
            record.recipient_session_id === user.sid && record.recipient_context_id === user.ctx
        )
      ),
    reservations: (sid) =>
      [...reservations.values()]
        .filter((reservation) => reservation.sid === sid)
        .map(({ publicationId, source, reserves, instances, settles, refunded }) => ({
          sid,
          publicationId,
          source,
          reserves,
          instances: [...instances],
          settles: [...settles],
          refunded,
        })),
    senderRate(sid, rate) {
      for (const value of [rate.burst, rate.messageMs]) {
        if (!Number.isSafeInteger(value) || value < 1) throw new RangeError(`${value} is no rate`);
      }
      budgets.set(sid, { rate, balance: rate.burst, refilledAt: now() });
    },
    refuse: (verb, refusal, times = 1) => refusals.add(verb, refusal, times),
    hold: (verb, times = 1) => holds.add(verb, true, times),
    delay: (verb, times = 1) => delays.add(verb, true, times),
    defer: (verb, times = 1) => defers.add(verb, true, times),
    release(verb) {
      const due = held.filter((entry) => verb === undefined || entry.verb === verb);
      for (const entry of due) {
        held.splice(held.indexOf(entry), 1);
        send(entry);
      }
      const late = deferred.filter((entry) => verb === undefined || entry.verb === verb);
      for (const entry of late) {
        deferred.splice(deferred.indexOf(entry), 1);
        serving = serving.then(() =>
          serve(entry).catch((failure: unknown) => {
            console.error(`catch-up stand-in: a deferred ${entry.verb}: ${String(failure)}`);
          })
        );
      }
      return due.length + late.length;
    },
    dropAnswer: (verb, times = 1) => drops.add(verb, true, times),
    dropFrame(which) {
      droppedFrame = which;
    },
    answerGap(next) {
      answerGap = next;
    },
    tailState(sid, ctx, state) {
      heads.set(`${sid}.${ctx}`, state);
    },
    watermark(sid, ctx, watermark) {
      watermarks.set(`${sid}.${ctx}`, watermark);
    },
    registered(sid, ctx) {
      const prefix = `${sid}.${ctx}.`;
      return [...registrations]
        .filter(([key]) => key.startsWith(prefix))
        .map(([, result]) => result);
    },
    applied: (sid, ctx) => [...(appliedChanges.get(`${sid}.${ctx}`) ?? [])],
    follows: (sid, ctx) => [...(followSets.get(`${sid}.${ctx}`) ?? [])],
    ageOutChanges(sid, ctx) {
      const prefix = `${sid}.${ctx}.`;
      for (const key of [...changeRecords.keys()]) {
        if (key.startsWith(prefix)) changeRecords.delete(key);
      }
    },
    registerOnRefusal(sid, ctx) {
      otherInstance.add(`${sid}.${ctx}`);
    },
    storeRegistrationMarker,
    leaveUnmarked(sid, ctx) {
      unmarked.add(`${sid}.${ctx}`);
    },
    boundNextRead(frames) {
      if (!Number.isSafeInteger(frames) || frames < 0) throw new RangeError(`${frames} frames`);
      nextBound = frames;
    },
    answerFromHead(sid, ctx, pair) {
      headPairs.set(`${sid}.${ctx}`, pair);
    },
    restoredThrough(identity, through) {
      boundaries.set(identity, BigInt(through));
    },
    async close() {
      await subscription.drain();
      await serving;
    },
  };
}
