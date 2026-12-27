import { createHash } from "node:crypto";
import { agentSubject, NO_PROJECT } from "@legion/contracts";
import {
  buildServiceFrame,
  CATCHUP_AUTHORITY_PART_MAX_BYTES,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  CATCHUP_VERB_TYPES,
  type CatchupAnswer,
  type CatchupAuthority,
  type CatchupDeadLetterRecord,
  type CatchupFramesResult,
  type CatchupGap,
  type CatchupRefusal,
  type CatchupRegisterRequest,
  type CatchupRegisterResult,
  type CatchupTailResult,
  type CatchupVerb,
  type CatchupWireTypes,
  decodeCatchup,
  decodeCatchupAuthorityParts,
  decodeCatchupTopicText,
  decodeEnvoyContextManifest,
  decodeEnvoyContextPartRequest,
  decodeEnvoyNativePosition,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_CONTEXT_CHANGE_VERSION,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_SESSION_MAILBOX_PREFIX,
  type EnvoyContextBinding,
  type EnvoyContextChallenge,
  type EnvoyContextChangeKind,
  type EnvoyContextCommitAnswer,
  type EnvoyContextManifest,
  type EnvoyContextPartRequest,
  type EnvoyContextRefusal,
  type EnvoyContextRefusalWord,
  type EnvoyNativePosition,
  encodeCatchup,
  encodeEnvoyContextBinding,
  encodeEnvoyContextChallenge,
  encodeEnvoyContextCommitAnswer,
  encodeEnvoyContextPartAnswer,
  encodeEnvoyContextRefusal,
  envoyContextCkey,
  envoyContextHistory,
  envoyContextStagedKey,
  envoyContextTopicKey,
  envoyNativePositionKey,
  envoyTopicDigest,
  formatNatsTimeStamp,
  GAP_KIND_HEADER,
  type InheritedReadAnswer,
  type InheritedReadRequest,
  MARKER_HEADER,
  nativePositionKeySubject,
  ORIGIN_PROJECT_HEADER,
  ORIGIN_SUBJECT_HEADER,
  type PredecessorSeq,
  type ProgressReport,
  PUBLICATION_DIGEST_HEADER,
  parseNatsTimeStamp,
  parseSequence,
  parseSessionMailboxSubject,
  registrationStream,
  SOURCE_SEQ_HEADER,
  scopePermits,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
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
import {
  REGISTRATION_STREAM,
  REGISTRATION_STREAM_ID,
  registrationMarkerSource,
  tailRegistration,
} from "./frame-builders";

/**
 * A stand-in of the catch-up service, in the store account: it serves
 * `envoy.catchup.v1.<verb>.session.<sid>.<ctx>` for the verbs the native library sends, decodes
 * each request through the contracts' catch-up codec, and publishes each catch-up frame on the
 * context's live subject through the contracts' frame builder. A tail check, a read, a dead
 * letter and a charge are answered in catch-up's envelope (`encodeCatchup`). A
 * context change is answered bare, as the service answers one: a registration with
 * `CatchupRegisterResult`, a follow, an unfollow and a retirement with the native context commit
 * answer, a refused change with the native context refusal (each through its declarer's
 * encoder), and a change a test refuses with a Services error as a NATS Services error answer,
 * code 400, whose description is its word. It follows R1 and R2 of the catch-up service's spec as
 * far as the library's cases need:
 * - each registration keeps its captured mailbox identity, tail and time; each registration
 *   answer and tail registered answer combines them with current durable positions of earlier
 *   contexts, including its own earlier head. `watermark` and `rebind` with `first` explicitly
 *   override that answer for controlled cases, not as a service invariant;
 * - a read due a retention gap carries it on the frame of the first copy it returns above the
 *   context's `accounted_seq`, or in its answer, past its last frame, when it returns none: a
 *   read after a registration answered with no `accounted_at`, until the context's position
 *   names one, and, once a test set a watermark age (`retentionAge`), a read whose position
 *   names an `accounted_at` that old or none, as catch-up's rule reads the watermark's time;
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
 *   registration and a retirement a retirement, and a test sets with `tailState`; a context it
 *   never registered and holds no head of has a head key with no value, as a new context's has,
 *   so its first registration meets a challenge over that missing head. A follow, an
 *   unfollow or a retirement whose head holds no registration is refused, with no position, and
 *   stores nothing: `retired` for a retirement without `lost`, and `unknown` for a head with
 *   `lost`, no head, or a context it holds no registration of; a retirement of a context whose
 *   head is a retirement without `lost` gets the commit answer of that retirement's position and
 *   registration under its own change id, as the service answers one. The tail check answers a
 *   registered head with its tail and the registration in force, and any other head with the
 *   native challenge answer, through the contracts' codec: a binding of the head as the service
 *   reads it (the context's ckey, the bucket's generation, the head's revision, the SHA-256 of
 *   the head value's bytes, the history of ENVOY_NOTIFICATIONS, `retired` with the retirement's
 *   pair or `unknown`, and the stand-in's clock), with the generation key's time, which a test
 *   sets (`generationSeen`). A registration over such a head is answered with that challenge
 *   under its own change, bare, unless it `acknowledges` a binding of the head's state as it is
 *   now, its time aside, which replaces the head; a registration over a registered head commits
 *   whatever it acknowledges. A part request over a head that holds no value writes the creation
 *   record there first, so the manifest meets a challenge over that record. Told
 *   `registerOnRefusal`, it registers the context again as another instance of the session
 *   would, right after it next refuses one of the context's changes `retired` or `unknown` and
 *   before it serves the next request. Told `answerEqual`, it answers the context's next
 *   registration as an equal registration that writes no record: the result of the registration
 *   in force, under its own change id. Told `rebind`, it resolves the registration in force to
 *   another pair, as a restore of ENVOY_NOTIFICATIONS makes the resolver give one, which its tail
 *   answers and its next marker name from then on, and whose sequence is the cut its merged view
 *   reads topic mail by;
 * - it takes each charge of an `agent` source of a session given a rate (`senderRate`) from a
 *   budget on the stand-in's clock, refilled from it at that rate up to its burst: a charge that
 *   its empty budget cannot take is answered `unavailable` with the reason `sender_rate_limited`
 *   and the wait until the budget holds one message again, and takes nothing. It answers a charge
 *   of a session given no rate, or of another source, uncounted. Nothing gives a charge back;
 * - it keeps the `restored_through` of each mailbox identity a test's restore made, and its tail
 *   answer for that identity names it, 0 included; a tail answer for an identity no restore of a
 *   test made leaves it out;
 * - a change whose body is past ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES gets a Services error
 *   `bad_request`, as the service answers one; a part request (its first byte the change version,
 *   on any change subject but the retire subject) stores each topic text under its digest and
 *   each staged authority part under its change and index, each only where its key holds no
 *   value, so a retry stores only what an earlier attempt left, keeps each key it stored
 *   (`keysStored`), and gets the part answer that names every item stored; a manifest, whose kind
 *   must match its subject (else it is not answered), commits its change from what is stored: a
 *   registration reads its staged parts 0 to `parts` - 1 (`authority_missing` for one it does not
 *   hold) through the contracts' `decodeCatchupAuthorityParts` (`authority_mismatch` for parts
 *   that refuse), then the text of each topic it follows (`text_missing` for one it does not
 *   hold), and registers as a single registration request would; a follow commits the texts of
 *   its topics, and an unfollow the followed topics its digests name. Registration retries
 *   recompute the first watermark; other change retries keep their first commit answer.
 *   A test makes the stand-in forget one stored text or part right before it serves the
 *   context's next manifest (`forgetBeforeManifest`), as a collection would, and loses the answer
 *   of a manifest alone (`dropManifestAnswer`). A test refuses a part request after it stored the
 *   request's first items (`refuse`'s `admitted`), as a byte budget that runs out partway does,
 *   and refuses a change after it served it and kept what it did (`refuse`'s `committed`), as a
 *   landing wait that timed out with the commit stored does;
 * - it holds each session's chain of predecessors a test gave it (`predecessors`), and for each
 *   of a context's predecessors the progress its requests reported and the last sequence it sent
 *   the context, each under the mailbox identity it counts in: a tail check or an inherited read
 *   stores its progress report first, never past what was sent. A tail answer's
 *   `predecessor_mail` is true while a predecessor holds a data copy above its progress. An
 *   inherited read goes on from its `from` (the start of the chain for null; `bad_request` for a
 *   session not in it) and covers each predecessor up to the page a test bounds
 *   (`pageInherited`), naming the next one in `next`: it sends each covered predecessor's data
 *   copies above its progress, in stream order across them, as catch-up frames of the read's
 *   request chained from 0, a retention gap item in the place of each copy a test names
 *   (`gapItems`), raises what it sent, and answers with each covered predecessor's last sequence
 *   sent (0 for none). It counts as the context's outstanding read;
 * - it keeps each dead letter as the intake records it, a CatchupDeadLetterRecord made from the
 *   request's reason and detail and the data copy it reads at the request's mailbox sequence,
 *   which must be under the request's `mailbox_stream_id`, ENVOY_MAILBOXES' identity now, and in
 *   a mailbox of the request's session, or of a predecessor in its chain at or below what an
 *   inherited read sent the context, else it answers `copy_not_found`. A different `stored_at`
 *   names another copy and answers `unavailable`; a dead letter again of a copy whose publication
 *   digest it holds gets the first record's sequence. Beside each record it keeps the context's
 *   position as the stream's leader held it just before the record was kept (`deadLettersOf`).
 *
 * It leaves out the rest: no ENVOY_CATCHUP_REQUESTS queue, replicas, Q, D or S; no context,
 * transfer or dead-letter record in any stream (a record's sequence is a count of its own, and a
 * registration's cut is the sequence ENVOY_NOTIFICATIONS would give its record); no topic limit,
 * context cap, transfer key or profile check; no eligibility interval, and a follow or an unfollow
 * changes the topics the context follows (`follows`) and not the merged view, which reads the
 * topics its registration accepted; no page bound but the one a test sets with
 * `boundNextRead`; and no token check of a copy's project, so a read withholds only the copies a
 * test names (`withhold`). A test refuses a charge with `refuse`. A
 * merged view under another identity is a `stream_replaced` gap from its first copy. A request of
 * a verb it does not serve (`read`), or one that does not decode, is recorded and not answered.
 */

/** The verbs the native library sends, which the stand-in answers. */
const SERVED_VERBS = [
  "tail",
  "catchup",
  "inherited",
  "register",
  "follow",
  "unfollow",
  "retire",
  "deadletter",
  "charge",
] as const satisfies readonly CatchupVerb[];
export type ServedVerb = (typeof SERVED_VERBS)[number];

/** A decoded request of a served verb that names its request id in `request_id`: every one but an
 *  inherited read, which names it in `request`. */
export type ServedRequest = CatchupWireTypes[(typeof CATCHUP_VERB_TYPES)[Exclude<
  ServedVerb,
  "inherited"
>][0]];

/** What a served request decoded as: a request of its verb, an inherited read, or a part request
 *  or the manifest of a change in parts. */
type ServedBody =
  | { readonly request: ServedRequest }
  | { readonly inherited: InheritedReadRequest }
  | { readonly part: EnvoyContextPartRequest }
  | { readonly manifest: EnvoyContextManifest };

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

/** The kind a manifest of each change verb names. */
const CHANGE_KINDS: Record<ChangeVerb, EnvoyContextChangeKind> = {
  register: "registration",
  follow: "follow",
  unfollow: "unfollow",
  retire: "retirement",
};

/**
 * How a test refuses a context change: with the context refusal of a word, its `retry_after_ms`
 * 0 unless given, as the service gives every word but a retry word; or with a Services error
 * answer whose description is `serviceError`, as the service answers a change it will not read.
 * A refusal with `admitted` comes after the stand-in stored the first `admitted` items of the part
 * request it refuses, as a context's byte budget that runs out partway admits them; one with
 * `committed` comes after the stand-in served the change and kept what it did, as a landing wait
 * that timed out answers with the commit stored, so a retry under the same change id finds it.
 */
export type ChangeRefusal =
  | {
      readonly refused: EnvoyContextRefusalWord;
      readonly retry_after_ms?: number;
      readonly admitted?: number;
      readonly committed?: true;
    }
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
  /** The bytes of its body. */
  readonly bytes: number;
  /** The request as it decoded; undefined when `unanswered` says why not, or for an inherited
   *  read, a part request or a manifest. */
  readonly request?: ServedRequest;
  /** An inherited read as it decoded. */
  readonly inherited?: InheritedReadRequest;
  /** A change's part request as it decoded. */
  readonly part?: EnvoyContextPartRequest;
  /** A change's manifest as it decoded. */
  readonly manifest?: EnvoyContextManifest;
  /** Where a decoded request's answer goes in the store account, so a row can answer there itself
   *  while the stand-in holds its own answer. */
  readonly reply?: string;
  /** Why the stand-in answers nothing: an unserved verb, no reply subject, or the decoder's
   *  refusal. */
  readonly unanswered?: string;
}

/** The change id a request of a change (a registration, a follow, an unfollow or a retirement),
 *  one of its part requests or its manifest named, if it decoded as one. */
export function changeOf(record: CatchupRequestRecord | undefined): string | undefined {
  if (record?.part !== undefined) return record.part.change;
  if (record?.manifest !== undefined) return record.manifest.change;
  const request = record?.request;
  return request !== undefined && "change" in request ? request.change : undefined;
}

/** Answers `record`'s request, which the stand-in deferred, through its store account's `connection`
 *  with a refusal whose code the contracts' list does not hold. */
export function answerUnlisted(connection: NatsConnection, record: CatchupRequestRecord): void {
  if (record.reply === undefined || record.request === undefined) {
    throw new Error(`the ${record.verb} request takes no answer`);
  }
  const { request_id } = record.request;
  connection.publish(
    record.reply,
    JSON.stringify({ request_id, refusal: { code: "lane_closed" } })
  );
}

/** A dead letter the stand-in kept: its record's sequence, the record, and the context's position
 *  just before it kept the record, undefined for a context with none. */
export interface StoredCatchupDeadLetter {
  readonly recordSeq: number;
  readonly record: CatchupDeadLetterRecord;
  readonly positionBeforeStore: EnvoyNativePosition | undefined;
}

/** A charge the stand-in answered with a result: its request id, its source and whether it took
 *  a message of the session's budget. */
export interface SenderCharge {
  readonly requestId: string;
  readonly source: string;
  readonly counted: boolean;
}

/** A session's sender rate, on the stand-in's clock: a budget of at most `burst` messages that
 *  gains one message each `messageMs`. */
export interface SenderRate {
  readonly burst: number;
  readonly messageMs: number;
}

/** A context's head in force: a registration (`registered`); a retirement (`retired`, with the
 *  retirement record's sequence), which a whole-store recovery marked `lost`; or `unknown`, a head
 *  with `lost`, a creation record alone, or no head, whose `head` is the value as the service
 *  reads it: "" for a key with no value, the creation record's encoding, or a lost head's value
 *  unless given. `revision` is the head key's revision. Its tail check answers its tail for a
 *  registration and a challenge over it otherwise. */
export type TailState =
  | { readonly state: "registered" }
  | {
      readonly state: "retired";
      readonly retirementSeq: number;
      readonly lost?: true;
      readonly revision?: number;
    }
  | { readonly state: "unknown"; readonly head?: string; readonly revision?: number };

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

/** A stored item of a change in parts: a topic's text, or the staged authority part at an index
 *  of the change the context's next manifest names. */
export type StagedItem = { readonly topic: string } | { readonly part: number };

/** The stand-in's progress of a context through one predecessor, under the mailbox identity it
 *  counts in: the last sequence the context reported handling, and the last it was sent. */
export interface PredecessorProgress {
  readonly identity: string;
  readonly progress: number;
  readonly sentThrough: number;
}

export interface CatchupStandInOptions {
  /** A store-account connection (`cluster.connectStore("catchup")`), which the stand-in uses and
   *  leaves open. */
  readonly connection: NatsConnection;
  /** The stand-in's clock, milliseconds since the Unix epoch: its receive times and the times its
   *  answers return. `Date.now` unless given. */
  readonly now?: () => number;
  /** Whether it stores each new registration's marker in the context's mailbox before it
   *  answers, as fan-out applies the registration: yes unless given. */
  readonly markRegistrations?: boolean;
  /** The random source of the ids it draws: the platform's cryptographic one unless given, as a
   *  session's is. */
  readonly random?: RandomBytes;
}

export interface CatchupStandIn {
  /** Every request, in the order it arrived. */
  readonly requests: readonly CatchupRequestRecord[];
  /** The requests of `verb` from `user`'s context, in the order they arrived. */
  requestsOf(verb: string, user: NativeSessionUser): CatchupRequestRecord[];
  /** The dead letters kept for `user`'s context, in the order they were kept. */
  deadLettersOf(user: NativeSessionUser): readonly StoredCatchupDeadLetter[];
  /** The charges of session `sid`'s sends that it answered with a result, in the order they came:
   *  a charge it refused is none of them. */
  charges(sid: string): readonly SenderCharge[];
  /** Gives session `sid` the sender rate `rate` from now on, with a full budget: its charges of an
   *  `agent` source then take that budget, refilled on the stand-in's clock. */
  senderRate(sid: string, rate: SenderRate): void;
  /** Answers the next `times` requests of `verb` with `refusal`: an `unavailable` or a
   *  `transfer_pending` with its `retry_after_ms`, a change refused for good or with a Services
   *  error, a tail check `unavailable` as a failed metadata read answers it, … */
  refuse<V extends ServedVerb>(verb: V, refusal: StandInRefusal<V>, times?: number): void;
  /** Answers every dead letter that names mailbox stream identity `identity` with `refusal`
   *  from now on, as a catch-up that keeps no record of a stream it no longer serves; with no
   *  `refusal`, answers them as usual again. */
  refuseDeadLettersOf(identity: string, refusal?: CatchupRefusal): void;
  /** Holds the next `times` answers of `verb` until {@link release}; a held read stays the
   *  context's outstanding one. */
  hold(verb: ServedVerb, times?: number): void;
  /** Holds the next `times` registration answers that are no challenge until {@link release}, as
   *  {@link hold} does: a new context's registration meets its challenge first, and the hold takes
   *  the registration that acknowledges it. */
  holdCommit(times?: number): void;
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
  /** Sends none of the next `times` registration answers that are no challenge, as
   *  {@link dropAnswer} does: a new context's registration meets its challenge first, and the
   *  lost answer is that of the registration that acknowledges it. */
  dropCommit(times?: number): void;
  /** Leaves one frame out of the next catch-up read that sends any; its answer still names the
   *  read's last frame. */
  dropFrame(which: DroppedFrame): void;
  /** Puts `gap` in the answer of the next catch-up read, as a read that returned no copy above
   *  the context's watermark reports a retention gap. */
  answerGap(gap: CatchupGap): void;
  /** From now on a read of the context is due a retention gap by the watermark, as catch-up's
   *  retention rule makes one due: where its position under the read's identity names an
   *  `accounted_at` at least `ageMs` before the stand-in's clock, or none. The rule reads no
   *  stored time: its age stands for the copies' TTL less the bounds the service keeps. */
  retentionAge(sid: string, ctx: string, ageMs: number): void;
  /** The context's head in force from now on, which its tail checks, follows, unfollows and
   *  retirements answer by. */
  tailState(sid: string, ctx: string, state: TailState): void;
  /** Overrides the first watermark of subsequent registrations for controlled answer cases;
   *  it does not change the captured triple or model default service recomputation. */
  watermark(sid: string, ctx: string, watermark: Watermark): void;
  /** The latest registration answer of each change, in first-registration order.
   *  A retry updates its entry without adding a registration; tail answers add none. */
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
   *  fan-out stores the same marker again under the marker's id and a retry nonce. The marker
   *  names the registration's pair, and its id the registration identity and ENVOY_NOTIFICATIONS
   *  identity `registrationMarkerSource` gives that pair. */
  storeRegistrationMarker(sid: string, ctx: string, nonce?: string): Promise<number>;
  /** Stores no marker for the context's next new registration, whatever `markRegistrations`
   *  says: the test stores it with {@link storeRegistrationMarker} where its case puts it. */
  leaveUnmarked(sid: string, ctx: string): void;
  /** Writes every challenge answer of the context, a registration's or a tail check's, with the
   *  members of each object in the reverse of the contracts' order, which their decoder reads the
   *  same: bytes that a record key computed from them, not from the decoded binding, would not
   *  give again. */
  reorderChallenges(sid: string, ctx: string): void;
  /** Answers the context's next new registration from its head with `pair` and makes no record or
   *  marker, as the service answers a registration again of the accepted set whose record expired;
   *  a control names a pair the head does not hold. */
  answerFromHead(sid: string, ctx: string, pair: RegistrationPair): void;
  /** Answers the context's next new registration as an equal registration that writes no record:
   *  the registration in force's result, its own change id among it, with no marker. */
  answerEqual(sid: string, ctx: string): void;
  /**
   * Resolves the context's registration to another pair, keeping its captured triple.
   * Without `first`, answers recompute the combined watermark from current qualifying positions.
   * An explicit `first` overrides only this binding's first-watermark answers for controlled
   * cases; it is not a frozen-response service rule. Markers name the pair, and its sequence
   * is the cut for topic mail in the merged view. It returns the pair.
   */
  rebind(
    sid: string,
    ctx: string,
    streamId: string,
    seq: number,
    first?: Watermark
  ): Promise<RegistrationPair>;
  /** The time of the bucket generation's key every challenge names in `generation_seen` from
   *  now on, absent for none: the Unix epoch unless set, a bucket made long before any session a
   *  row's host mints. */
  generationSeen(at: string | undefined): void;
  /** Answers the next retirement of `sid`.`ctx` with `refusal`, whatever its head holds. */
  refuseRetirement(sid: string, ctx: string, refusal: EnvoyContextRefusalWord): void;
  /** Ends the next catch-up read on its budget after `frames` frames: its answer names
   *  `bound_ended`, and the copies past them are withheld. */
  boundNextRead(frames: number): void;
  /** Sends, in the next catch-up read that reaches them, a `withheld` gap item in the place of
   *  the copy at each of `sequences`, as catch-up withholds a copy of a project the context's
   *  token no longer lists: the contracts' frame of no body and none of the copy's own headers. */
  withhold(sequences: readonly number[]): void;
  /** Sends, in every inherited read that reaches them, a predecessor's retention gap item in the
   *  place of the copy at each of `sequences`, as the catch-up service does in the place of a copy
   *  that is not the successor's after a copy the chain misses: the contracts' frame of that
   *  copy's place with `Envoy-Marker: gap` and `Envoy-Gap-Kind: retention`, none of the copy's own
   *  headers and no body. */
  gapItems(sequences: readonly number[]): void;
  /** The restore that made mailbox identity `identity` kept every copy through `through`: the
   *  tail answer for `identity` names it from now on. */
  restoredThrough(identity: string, through: number): void;
  /** Overrides only the context's tail answers' `tail_seq`; absent `seq` restores the relevant
   *  mailboxes' newest item, leaving reads, restore boundaries and registration watermarks unchanged. */
  tailSeq(sid: string, ctx: string, seq?: number): void;
  /** Overrides only the context's frames answers' `tail_seq`; absent `seq` restores the newest
   *  item examined without changing the frames, last frame or gaps. */
  readTailSeq(sid: string, ctx: string, seq?: number): void;
  /** The bare context refusals it sent the context, in order, its own and those a test set. */
  contextRefusals(sid: string, ctx: string): readonly EnvoyContextRefusal[];
  /** Forgets `item` of the context right before it serves the context's next manifest, which
   *  then finds it missing. */
  forgetBeforeManifest(sid: string, ctx: string, item: StagedItem): void;
  /** Each key a part request of the context stored, as `envoy_context_records` names it
   *  (`envoyContextTopicKey`, `envoyContextStagedKey`), in the order it stored them. */
  keysStored(sid: string, ctx: string): readonly string[];
  /** Sends none of the answers of the next `times` manifests of `verb`, as a commit answer lost
   *  on its way. */
  dropManifestAnswer(verb: ChangeVerb, times?: number): void;
  /** Session `sid`'s chain of predecessors from now on, in its order. */
  predecessors(sid: string, chain: readonly string[]): void;
  /** Ends the next inherited read's page after it covers `predecessors` predecessors, so its
   *  answer names the next one to go on from. */
  pageInherited(predecessors: number): void;
  /** The context's progress through `predecessor` as the stand-in holds it, undefined for none. */
  predecessorProgress(
    sid: string,
    ctx: string,
    predecessor: string
  ): PredecessorProgress | undefined;
  /** Stops serving: drains its subscription, waits for the request it is serving, and sends no
   *  held answer. */
  close(): Promise<void>;
}

/** What a request is answered with: its text, and the headers a Services error answer carries. */
interface Reply {
  readonly text: string;
  readonly headers?: MsgHdrs;
  /** A registration's bare challenge, in place of its commit answer. */
  readonly challenge?: true;
}

/** An answer on its way: its verb, the context it is for, where it goes, and whether it answers a
 *  manifest. */
interface Answer extends Reply {
  readonly verb: ServedVerb;
  readonly context: string;
  readonly reply: string;
  readonly manifest: boolean;
}

/** A decoded request a test deferred: its verb, session, context, body and reply subject. */
interface Deferred {
  readonly verb: ServedVerb;
  readonly sid: string;
  readonly ctx: string;
  readonly body: ServedBody;
  readonly reply: string;
}

/** Whether `verb` is a read, of which a context has one outstanding. */
function isRead(verb: ServedVerb): boolean {
  return verb === "catchup" || verb === "inherited";
}

/** The request id the body of an envelope verb names. */
function requestIdIn(body: ServedBody): string {
  if ("inherited" in body) return body.inherited.request;
  if ("request" in body) return body.request.request_id;
  throw new TypeError("a change's part request or manifest names no request id");
}

/** The change the body of a change verb names. */
function changeIn(body: ServedBody): string {
  if ("part" in body) return body.part.change;
  if ("manifest" in body) return body.manifest.change;
  if ("request" in body && "change" in body.request) return body.request.change;
  throw new TypeError("the body names no change");
}

/** A Services error answer of `word`, as nats.go's micro package writes one: the description and
 *  the code as headers, and no body. */
function serviceError(word: string): Reply {
  const block = headers();
  block.set("Nats-Service-Error", word);
  block.set("Nats-Service-Error-Code", "400");
  return { text: "", headers: block };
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

/** The identity of the bucket's stream every binding names as its generation. */
export const BUCKET_GENERATION = "8f2c4b1d9e0a7f3c5b6d2e1a0c9f8e7d";

/** The value a lost head holds unless a test names another. */
const LOST_HEAD = '{"v":2,"lost":"kept"}';

/** `ms` milliseconds since the Unix epoch in a binding's time form: RFC 3339 in UTC with exactly
 *  nine fraction digits. */
export function bindingTime(ms: number): string {
  return `${new Date(Math.floor(ms)).toISOString().slice(0, 23)}000000Z`;
}

/** `text`, a JSON document, with the members of each of its objects in reverse order. */
function reversedMembers(text: string): string {
  const reverse = (value: unknown): unknown => {
    if (Array.isArray(value)) return value.map(reverse);
    if (typeof value !== "object" || value === null) return value;
    return Object.fromEntries(
      Object.entries(value)
        .reverse()
        .map(([key, member]) => [key, reverse(member)])
    );
  };
  return JSON.stringify(reverse(JSON.parse(text)));
}

/** A session's sender budget: its rate, the messages it holds, and the time on the stand-in's
 *  clock up to which they are refilled. */
interface Budget {
  readonly rate: SenderRate;
  balance: number;
  refilledAt: number;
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
  const identityRefusals = new Map<string, CatchupRefusal>();
  const holds = new Countdown<true>();
  const commitHolds = new Countdown<true>();
  const commitDrops = new Countdown<true>();
  const drops = new Countdown<true>();
  const delays = new Countdown<true>();
  const defers = new Countdown<true>();
  const held: Answer[] = [];
  /** The requests a test deferred, which `release` serves. */
  const deferred: Deferred[] = [];
  /** The contexts whose read is outstanding. */
  const reading = new Set<string>();
  /** Each context's head in force, as a test set it or a change left it (`headOf`). */
  const heads = new Map<string, TailState>();
  /** The head of context `context`: the one held, or a registration for a context registered
   *  through the stand-in, or else a head key that holds no value, as a new context's has. */
  const headOf = (context: string): TailState =>
    heads.get(context) ??
    (inForce.has(context) ? { state: "registered" } : { state: "unknown", head: "" });
  const watermarks = new Map<string, Watermark>();
  const registrations = new Map<
    string,
    { result: CatchupRegisterResult; readonly order: number; readonly first?: Watermark }
  >();
  const firstHeads = new Map<string, number>();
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
  /** Each charge answered with a result, by its session. */
  const charges = new Map<string, SenderCharge[]>();
  /** Each session's sender budget, for a session given a rate. */
  const budgets = new Map<string, Budget>();
  let droppedFrame: DroppedFrame | undefined;
  let answerGap: CatchupGap | undefined;
  /** The watermark age past which a read of each context is due a retention gap, where a test set
   *  one. */
  const retentionAges = new Map<string, number>();
  let recordSeq = 0;
  /** The frames the next read sends before its budget ends it, when a test set one. */
  let nextBound: number | undefined;
  /** The copies a read that reaches them sends withheld gap items in the place of. */
  const withheld = new Set<number>();
  /** The predecessors' copies an inherited read sends retention gap items in the place of. */
  const gapItemsAt = new Set<number>();
  /** Each context's registration in force: what it accepted, its cut, and the ENVOY_NOTIFICATIONS
   *  identity its pair is a sequence of. */
  const inForce = new Map<
    string,
    {
      readonly request: CatchupRegisterRequest;
      readonly result: CatchupRegisterResult;
      readonly cut: number;
      readonly streamId: string;
      readonly order: number;
      readonly first?: Watermark;
    }
  >();
  /** The contexts whose next new registration is answered as an equal registration. */
  const equalNext = new Set<string>();
  /** The refusal each context's next retirement gets. */
  const retireRefusals = new Map<string, EnvoyContextRefusalWord>();
  /** The time of the bucket generation's key every challenge names. */
  let generationSeenAt: string | undefined = bindingTime(0);
  /** Each registration change a challenge answered, by `<sid>.<ctx>.<change>`. */
  const challenged = new Set<string>();
  /** A sent frame can be lost, so only the context's durable watermark clears a retention gap. */
  const owedGaps = new Set<string>();
  /** The contexts whose next new registration gets no marker from the stand-in. */
  const unmarked = new Set<string>();
  /** The contexts whose challenge answers the stand-in writes with their members reversed. */
  const reordered = new Set<string>();
  /** The pair each context's next new registration is answered with from its head. */
  const headPairs = new Map<string, RegistrationPair>();
  /** Each mailbox identity's `restored_through`. */
  const boundaries = new Map<string, bigint>();
  const tailSequences = new Map<string, number>();
  const readTailSequences = new Map<string, number>();
  /** Each context's topic texts a part request stored, by digest. */
  const texts = new Map<string, Map<string, Uint8Array>>();
  /** Each change's staged authority parts a part request stored, by index. */
  const staged = new Map<string, Map<number, Uint8Array>>();
  /** The item each context's next manifest finds forgotten. */
  const forgets = new Map<string, StagedItem>();
  /** Each key each context's part requests stored, in order. */
  const storedKeys = new Map<string, string[]>();
  const manifestDrops = new Countdown<true>();
  /** The bare context refusals sent each context. */
  const sentRefusals = new Map<string, EnvoyContextRefusal[]>();
  /** Each session's chain of predecessors. */
  const chains = new Map<string, readonly string[]>();
  /** Each context's progress through each predecessor, by `<sid>.<ctx>.<predecessor>`. */
  const inheritedProgress = new Map<string, PredecessorProgress>();
  /** The predecessors the next inherited read covers at most, when a test set it. */
  let nextPage: number | undefined;
  let positions: KV | undefined;

  /** The value of `head` as the service reads it from the head key: "" for no value. */
  function headText(head: Exclude<TailState, { readonly state: "registered" }>): string {
    if (head.state === "unknown") return head.head ?? LOST_HEAD;
    return `{"v":2,"retirement":${head.retirementSeq}${head.lost === true ? ',"lost":"kept"' : ""}}`;
  }

  /** The binding of context `sid`.`ctx`'s head `head` as the service reads it now. */
  function bindingOf(
    sid: string,
    ctx: string,
    head: Exclude<TailState, { readonly state: "registered" }>
  ): EnvoyContextBinding {
    const value = headText(head);
    const retired = head.state === "retired" && head.lost !== true;
    return {
      context: envoyContextCkey(sid, ctx),
      generation: BUCKET_GENERATION,
      revision: head.revision ?? (value === "" ? 0 : 1),
      state: createHash("sha256").update(value).digest("hex"),
      history: envoyContextHistory(REGISTRATION_STREAM_ID, []),
      reason: retired ? "retired" : "unknown",
      ...(retired
        ? { retirement: { seq: head.retirementSeq, stream: REGISTRATION_STREAM_ID } }
        : {}),
      at: bindingTime(now()),
    };
  }

  /** The challenge of change `change` of context `sid`.`ctx`, whose head holds no registration. */
  function challengeOf(
    sid: string,
    ctx: string,
    change: string,
    head: Exclude<TailState, { readonly state: "registered" }>
  ): EnvoyContextChallenge {
    return {
      change,
      challenge: bindingOf(sid, ctx, head),
      ...(generationSeenAt === undefined ? {} : { generation_seen: generationSeenAt }),
    };
  }

  /** The challenge a registration of change `change` that acknowledges `acknowledges` meets, or
   *  undefined where it commits: over a registered head, or one whose state `acknowledges` binds
   *  as it is now, under a change id no challenge answered before, since step 2 answers a change
   *  id it finds from that change's class again. */
  function registrationChallenge(
    sid: string,
    ctx: string,
    change: string,
    acknowledges: EnvoyContextBinding | undefined
  ): EnvoyContextChallenge | undefined {
    const head = headOf(`${sid}.${ctx}`);
    if (head.state === "registered") return undefined;
    const key = `${sid}.${ctx}.${change}`;
    const challenge = challengeOf(sid, ctx, change, head);
    const unstamped = (binding: EnvoyContextBinding) =>
      encodeEnvoyContextBinding({ ...binding, at: challenge.challenge.at });
    if (
      !challenged.has(key) &&
      acknowledges !== undefined &&
      unstamped(acknowledges) === unstamped(challenge.challenge)
    ) {
      return undefined;
    }
    challenged.add(key);
    return challenge;
  }

  function send(answer: Answer): void {
    if (isRead(answer.verb)) reading.delete(answer.context);
    connection.publish(
      answer.reply,
      answer.text,
      answer.headers === undefined ? undefined : { headers: answer.headers }
    );
  }

  /** Sends `answer` unless a knob holds or drops it. */
  function deliver(answer: Answer): void {
    if (
      (answer.manifest && manifestDrops.take(answer.verb) !== undefined) ||
      drops.take(answer.verb) !== undefined ||
      (answer.challenge !== true && commitDrops.take(answer.verb) !== undefined)
    ) {
      if (isRead(answer.verb)) reading.delete(answer.context);
    } else if (holds.take(answer.verb) !== undefined) {
      held.push(answer);
    } else if (answer.challenge !== true && commitHolds.take(answer.verb) !== undefined) {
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

  async function registrationResult(
    sid: string,
    registration: {
      readonly result: CatchupRegisterResult;
      readonly order: number;
      readonly first?: Watermark;
    }
  ): Promise<CatchupRegisterResult> {
    const { accounted_at: _at, ...captured } = registration.result;
    if (registration.first !== undefined) return { ...captured, ...registration.first };
    let accounted_seq = captured.commit.watermark.seq;
    let accounted_at = captured.commit.watermark.at;
    for (const [context, order] of firstHeads) {
      if (!context.startsWith(`${sid}.`) || order >= registration.order) continue;
      const earlierCtx = context.slice(sid.length + 1);
      const position = await positionOf(
        sessionMailboxSubject(sid, earlierCtx),
        captured.mailbox_stream_id
      );
      if (position?.accounted_at === undefined) return { ...captured, accounted_seq: 0 };
      accounted_seq = Math.min(accounted_seq, position.accounted_seq);
      if (
        (parseNatsTimeStamp(position.accounted_at) as bigint) <
        (parseNatsTimeStamp(accounted_at) as bigint)
      ) {
        accounted_at = position.accounted_at;
      }
    }
    return { ...captured, accounted_seq, accounted_at };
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

  /** Publishes on `live` the catch-up frame of request `requestId` the contracts' frame builder
   *  makes of `item` after `last`, carrying the read's retention gap when `retentionGap`, or
   *  standing with no body in its place as a withheld gap or a predecessor's retention gap item
   *  as `stands` names. */
  function publishCatchupFrame(
    live: string,
    item: StoredMsg,
    identity: string,
    requestId: string,
    last: number,
    retentionGap: boolean,
    stands: "copy" | "withheld" | "gap_item"
  ): void {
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
        headers:
          stands === "gap_item"
            ? [
                [MARKER_HEADER, "gap"],
                [GAP_KIND_HEADER, "retention"],
              ]
            : headerEntries(item.header),
      },
      readStreamId: identity,
      requestId,
      lastSequence: BigInt(last),
      retentionGap,
      withheld: stands === "withheld",
    });
    if (!frame.ok) {
      throw new Error(
        `the contracts refuse a catch-up frame of message ${item.seq}: ${JSON.stringify(frame.refusal)}`
      );
    }
    connection.publish(live, stands === "copy" ? item.data : new Uint8Array(), {
      headers: msgHeaders(frame.value),
    });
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
    const newest = Math.max(cursor, items.at(-1)?.seq ?? cursor);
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
    const ageMs = retentionAges.get(context);
    const position =
      owedGaps.has(context) || ageMs !== undefined
        ? await positionOf(sessionMailboxSubject(sid, ctx), identity)
        : undefined;
    if (position?.accounted_at !== undefined) owedGaps.delete(context);
    const registration = inForce.get(context);
    const watermark =
      position?.accounted_seq ??
      (registration === undefined
        ? 0
        : (await registrationResult(sid, registration)).accounted_seq);
    const accountedAtNs =
      position?.accounted_at === undefined ? undefined : parseNatsTimeStamp(position.accounted_at);
    const aged =
      ageMs !== undefined &&
      (accountedAtNs === undefined || accountedAtNs <= BigInt(now() - ageMs) * 1_000_000n);
    let retentionGap =
      (owedGaps.has(context) || aged) &&
      answerGap === undefined &&
      !(merged && request.mailbox_stream_id !== identity);
    const live = sessionLiveSubject(sid, ctx);
    let last = cursor;
    for (const [index, item] of items.entries()) {
      const withholds = withheld.delete(item.seq);
      const carriesGap =
        !withholds && retentionGap && item.seq > watermark && !item.header.has(MARKER_HEADER);
      if (index !== drop) {
        publishCatchupFrame(
          live,
          item,
          identity,
          request.request_id,
          last,
          carriesGap,
          withholds ? "withheld" : "copy"
        );
      }
      last = item.seq;
      if (item.seq > watermark && !item.header.has(MARKER_HEADER)) retentionGap = false;
    }
    let gap: CatchupGap | null = null;
    if (answerGap !== undefined) {
      gap = answerGap;
      answerGap = undefined;
    } else if (merged && request.mailbox_stream_id !== identity) {
      gap = { kind: "stream_replaced", first_seq: BigInt(items[0]?.seq ?? tail + 1) };
    } else if (retentionGap) {
      gap = { kind: "retention", first_seq: BigInt(tail + 1) };
    }
    return {
      mailbox_stream_id: identity,
      tail_seq: readTailSequences.get(context) ?? newest,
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
      ...registrationMarkerSource(
        registration.streamId,
        BigInt(registration.result.commit.registration_seq)
      ),
      ...(nonce === undefined ? {} : { nonce }),
    });
  }

  /** A registration captures its triple only once; retries and equal answers recompute from
   *  that capture rather than freezing the previously combined answer. */
  async function register(
    sid: string,
    ctx: string,
    request: CatchupRegisterRequest
  ): Promise<CatchupRegisterResult> {
    const context = `${sid}.${ctx}`;
    const { change } = request;
    const key = `${context}.${change}`;
    let registration = registrations.get(key);
    const equal = inForce.get(context);
    if (registration === undefined && equal !== undefined && equalNext.delete(context)) {
      registration = { result: equal.result, order: equal.order, first: equal.first };
    }
    if (registration === undefined) {
      const { at, identity, tail } = await capture();
      const notifications = await jsm.streams.info(NOTIFICATIONS_STREAM);
      const fromHead = headPairs.get(context);
      headPairs.delete(context);
      if (fromHead === undefined) recordSeq += 1;
      const pair = fromHead ?? {
        registration_seq: recordSeq,
        registration_stream: REGISTRATION_STREAM,
      };
      const { registration_seq, registration_stream } = pair;
      const result: CatchupRegisterResult = {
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
      registration = {
        result,
        order: registration_seq,
        first: watermarks.get(context),
      };
      if (!firstHeads.has(context)) {
        firstHeads.set(context, registration_seq);
      }
      inForce.set(context, {
        request,
        ...registration,
        cut: notifications.state.last_seq + 1,
        streamId: REGISTRATION_STREAM_ID,
      });
      followSets.set(context, [...request.topics]);
      if (
        fromHead === undefined &&
        options.markRegistrations !== false &&
        !unmarked.delete(context)
      ) {
        await storeRegistrationMarker(sid, ctx);
      }
    }
    const result = await registrationResult(sid, registration);
    registration.result = result;
    registrations.set(key, registration);
    const heldRegistration = inForce.get(context);
    if (heldRegistration?.result.commit.change === result.commit.change) {
      inForce.set(context, { ...heldRegistration, result });
    }
    if (result.accounted_at === undefined) owedGaps.add(context);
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
    const head = headOf(context);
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

  /** The bare refusal of change `change` of context `context`, through the context refusal's
   *  encoder, kept among the refusals sent the context. */
  function refusedChange(
    context: string,
    change: string,
    refused: EnvoyContextRefusalWord,
    retryAfterMs: number
  ): Reply {
    const refusal: EnvoyContextRefusal = { change, refused, retry_after_ms: retryAfterMs };
    sentRefusals.set(context, [...(sentRefusals.get(context) ?? []), refusal]);
    return { text: encodeEnvoyContextRefusal(refusal) };
  }

  /** The commit answer of follow or unfollow `change` of `topics` of context `sid`.`ctx`, made at
   *  its first request: a retry gets its record again until it ages out. */
  async function applyTopics(
    verb: "follow" | "unfollow",
    sid: string,
    ctx: string,
    change: string,
    topics: readonly string[]
  ): Promise<Reply> {
    const context = `${sid}.${ctx}`;
    const key = `${context}.${change}`;
    let result = changeRecords.get(key);
    if (result === undefined) {
      const held = await headAnswer(sid, ctx);
      if ("refused" in held) return refusedChange(context, change, held.refused, 0);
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

  /** Stores the items of part request `part` of context `sid`.`ctx` whose keys hold no value: each
   *  topic text under its digest, each staged authority part under its change and index. A head
   *  key that holds no value takes the creation record first. */
  function storePart(sid: string, ctx: string, part: EnvoyContextPartRequest): Reply {
    const context = `${sid}.${ctx}`;
    const head = headOf(context);
    if (head.state === "unknown" && head.head === "") {
      heads.set(context, {
        state: "unknown",
        head: encodeCatchup("CatchupContextCreation", { create: true }),
        revision: 1,
      });
    }
    const keys = storedKeys.get(context) ?? [];
    storedKeys.set(context, keys);
    for (const item of part.items) {
      // An item's bytes are a view of the message's body.
      const bytes = item.bytes.slice();
      if (item.kind === "topic_text") {
        let topic: string;
        try {
          topic = decodeCatchupTopicText(bytes);
        } catch {
          return serviceError("bad_request");
        }
        const held = texts.get(context) ?? new Map<string, Uint8Array>();
        texts.set(context, held);
        const digest = envoyTopicDigest(topic);
        if (held.has(digest)) continue;
        held.set(digest, bytes);
        keys.push(envoyContextTopicKey(sid, ctx, digest));
      } else {
        if (bytes.length === 0 || bytes.length > CATCHUP_AUTHORITY_PART_MAX_BYTES) {
          return refusedChange(context, part.change, "authority_mismatch", 0);
        }
        const key = `${context}.${part.change}`;
        const held = staged.get(key) ?? new Map<number, Uint8Array>();
        staged.set(key, held);
        if (held.has(item.index)) continue;
        held.set(item.index, bytes);
        keys.push(envoyContextStagedKey(sid, ctx, part.change, item.index));
      }
    }
    return {
      text: encodeEnvoyContextPartAnswer({ change: part.change, stored: part.items.length }),
    };
  }

  /** The topics of manifest `manifest` of context `context` that it follows, from the texts
   *  stored under their digests; undefined when one is missing. */
  function followedTexts(context: string, manifest: EnvoyContextManifest): string[] | undefined {
    const topics: string[] = [];
    for (const { t, f } of manifest.topics) {
      if (!f) continue;
      const text = texts.get(context)?.get(t);
      if (text === undefined) return undefined;
      topics.push(decodeCatchupTopicText(text));
    }
    return topics;
  }

  /** Commits change `manifest.change` of context `sid`.`ctx` from what its part requests stored,
   *  after forgetting what a test said; a retry of a committed change gets its first answer. */
  async function commitManifest(
    verb: ChangeVerb,
    sid: string,
    ctx: string,
    manifest: EnvoyContextManifest
  ): Promise<Reply> {
    const context = `${sid}.${ctx}`;
    const { change } = manifest;
    const forgotten = forgets.get(context);
    if (forgotten !== undefined) {
      forgets.delete(context);
      if ("topic" in forgotten) texts.get(context)?.delete(envoyTopicDigest(forgotten.topic));
      else staged.get(`${context}.${change}`)?.delete(forgotten.part);
    }
    switch (verb) {
      case "register": {
        const committed = registrations.get(`${context}.${change}`);
        if (committed !== undefined) {
          committed.result = await registrationResult(sid, committed);
          if (committed.result.accounted_at === undefined) owedGaps.add(context);
          return { text: encodeCatchup("CatchupRegisterResult", committed.result) };
        }
        const challenge = registrationChallenge(sid, ctx, change, manifest.acknowledges);
        if (challenge !== undefined) {
          return { text: encodeEnvoyContextChallenge(challenge), challenge: true };
        }
        const held = staged.get(`${context}.${change}`);
        const parts: Uint8Array[] = [];
        for (let index = 0; index < manifest.parts; index++) {
          const part = held?.get(index);
          if (part === undefined) return refusedChange(context, change, "authority_missing", 0);
          parts.push(part);
        }
        let authority: CatchupAuthority;
        try {
          authority = decodeCatchupAuthorityParts(sid, ctx, parts);
        } catch {
          return refusedChange(context, change, "authority_mismatch", 0);
        }
        const topics = followedTexts(context, manifest);
        if (topics === undefined) return refusedChange(context, change, "text_missing", 0);
        const result = await register(sid, ctx, {
          request_id: randomId128(random),
          change,
          ...authority,
          topics,
        });
        return { text: encodeCatchup("CatchupRegisterResult", result) };
      }
      case "follow": {
        const topics = followedTexts(context, manifest);
        if (topics === undefined) return refusedChange(context, change, "text_missing", 0);
        return applyTopics("follow", sid, ctx, change, topics);
      }
      case "unfollow": {
        const digests = new Set(manifest.topics.map((topic) => topic.t));
        const topics = (followSets.get(context) ?? []).filter((topic) =>
          digests.has(envoyTopicDigest(topic))
        );
        return applyTopics("unfollow", sid, ctx, change, topics);
      }
      case "retire":
        // The library sends a retirement as one request; the stand-in serves no other form.
        return serviceError("bad_request");
    }
  }

  /** The bare answer of one decoded change of `verb`: its result, or `refusal` where a test set
   *  one, after the items it admits are stored or the change it lets commit is served. */
  async function answerChange(
    verb: ChangeVerb,
    sid: string,
    ctx: string,
    body: ServedBody,
    refusal: ChangeRefusal | undefined
  ): Promise<Reply> {
    const context = `${sid}.${ctx}`;
    const change = changeIn(body);
    if (refusal !== undefined) {
      if (!("refused" in refusal)) return serviceError(refusal.serviceError);
      if (refusal.admitted !== undefined) {
        if (!("part" in body)) {
          throw new TypeError(`only a part request admits items, not a ${verb}`);
        }
        storePart(sid, ctx, { change, items: body.part.items.slice(0, refusal.admitted) });
      }
      if (refusal.committed === true) await answerChange(verb, sid, ctx, body, undefined);
      return refusedChange(context, change, refusal.refused, refusal.retry_after_ms ?? 0);
    }
    if ("part" in body) return storePart(sid, ctx, body.part);
    if ("manifest" in body) return commitManifest(verb, sid, ctx, body.manifest);
    if (!("request" in body)) throw new TypeError(`a ${verb} request names no change`);
    const { request } = body;
    switch (verb) {
      case "register": {
        const registration = request as CatchupRegisterRequest;
        const challenge = registrations.has(`${context}.${change}`)
          ? undefined
          : registrationChallenge(sid, ctx, change, registration.acknowledges);
        if (challenge !== undefined) {
          return { text: encodeEnvoyContextChallenge(challenge), challenge: true };
        }
        const result = await register(sid, ctx, registration);
        return { text: encodeCatchup("CatchupRegisterResult", result) };
      }
      case "follow":
      case "unfollow": {
        return applyTopics(verb, sid, ctx, change, "topics" in request ? request.topics : []);
      }
      case "retire": {
        const kept = retirements.get(`${context}.${change}`);
        if (kept !== undefined) return { text: encodeEnvoyContextCommitAnswer(kept) };
        const refused = retireRefusals.get(context);
        if (refused !== undefined) {
          retireRefusals.delete(context);
          return refusedChange(context, change, refused, 0);
        }
        const head = headOf(context);
        if (head.state === "retired" && head.lost !== true) {
          return {
            text: encodeEnvoyContextCommitAnswer(
              retirementInForce(context, head.retirementSeq, change)
            ),
          };
        }
        const held = await headAnswer(sid, ctx);
        if ("refused" in held) return refusedChange(context, change, held.refused, 0);
        recordSeq += 1;
        const result = { ...held.commit, change, seq: recordSeq };
        retirements.set(`${context}.${change}`, result);
        retiredBy.set(context, result);
        heads.set(context, { state: "retired", retirementSeq: recordSeq });
        return { text: encodeEnvoyContextCommitAnswer(result) };
      }
    }
  }

  /** The context's progress through `predecessor` under `identity`: what the stand-in holds, or
   *  0 for both under another identity or with none. */
  function progressOf(context: string, predecessor: string, identity: string): PredecessorProgress {
    const held = inheritedProgress.get(`${context}.${predecessor}`);
    return held?.identity === identity ? held : { identity, progress: 0, sentThrough: 0 };
  }

  /** Stores progress report `report` of context `context` under `identity`, no entry past what
   *  the stand-in sent. */
  function applyProgress(context: string, report: ProgressReport, identity: string): void {
    for (const { session, last_seq } of report) {
      const held = progressOf(context, session, identity);
      inheritedProgress.set(`${context}.${session}`, {
        ...held,
        progress: Math.max(held.progress, Math.min(Number(last_seq), held.sentThrough)),
      });
    }
  }

  /** The data copies of `predecessor`'s mailboxes above `after` through `tail`. */
  async function predecessorCopies(
    predecessor: string,
    after: number,
    tail: number
  ): Promise<StoredMsg[]> {
    const filter = `${ENVOY_SESSION_MAILBOX_PREFIX}${predecessor}.*`;
    const items = await readStream(jsm, ENVOY_MAILBOXES_STREAM, filter, after + 1, tail);
    return items.filter((item) => !item.header.has(MARKER_HEADER));
  }

  /** Whether a predecessor of context `sid`.`ctx` holds a data copy above its progress. */
  async function predecessorMail(sid: string, ctx: string, identity: string, tail: number) {
    for (const predecessor of chains.get(sid) ?? []) {
      const { progress } = progressOf(`${sid}.${ctx}`, predecessor, identity);
      if ((await predecessorCopies(predecessor, progress, tail)).length > 0) return true;
    }
    return false;
  }

  /** Inherited read `request` of context `sid`.`ctx`: its progress stored, then each covered
   *  predecessor's data copies above its progress sent in stream order as frames of the read,
   *  chained from 0, a retention gap item in the place of each `gapItems` names, and the
   *  answer. */
  async function inherited(
    sid: string,
    ctx: string,
    request: InheritedReadRequest
  ): Promise<CatchupAnswer<InheritedReadAnswer>> {
    const context = `${sid}.${ctx}`;
    const requestId = request.request;
    const { identity, tail } = await capture();
    applyProgress(context, request.progress, identity);
    const chain = chains.get(sid) ?? [];
    const start = request.from === null ? 0 : chain.indexOf(request.from);
    if (start < 0) return { request_id: requestId, refusal: { code: "bad_request" } };
    const rows = chain.slice(start);
    const page = nextPage;
    nextPage = undefined;
    const covered = page === undefined ? rows : rows.slice(0, page);
    const entries: PredecessorSeq[] = [];
    const copies: StoredMsg[] = [];
    for (const predecessor of covered) {
      const held = progressOf(context, predecessor, identity);
      const sent = await predecessorCopies(predecessor, held.progress, tail);
      const last = sent.at(-1)?.seq ?? 0;
      entries.push({ session: predecessor, last_seq: BigInt(last) });
      // Raised before the frames that send them, so no report or dead letter names a copy above.
      if (last > held.sentThrough) {
        inheritedProgress.set(`${context}.${predecessor}`, { ...held, sentThrough: last });
      }
      copies.push(...sent);
    }
    copies.sort((a, b) => a.seq - b.seq);
    const live = sessionLiveSubject(sid, ctx);
    let last = 0;
    for (const item of copies) {
      const stands = gapItemsAt.has(item.seq) ? "gap_item" : "copy";
      publishCatchupFrame(live, item, identity, requestId, last, false, stands);
      last = item.seq;
    }
    return {
      request_id: requestId,
      result: { request: requestId, covered: entries, next: rows[covered.length] ?? null },
    };
  }

  /** The result, the refusal, or for a tail check the challenge, of one decoded request of
   *  `verb`, answered in catch-up's envelope. */
  async function answer(
    verb: EnvelopeVerb,
    sid: string,
    ctx: string,
    body: ServedBody,
    refusal: CatchupRefusal | undefined
  ): Promise<
    | CatchupAnswer<unknown>
    | { readonly request_id: string; readonly challenge: EnvoyContextChallenge }
  > {
    const context = `${sid}.${ctx}`;
    const request_id = requestIdIn(body);
    if (refusal !== undefined) return { request_id, refusal };
    if ("inherited" in body) return inherited(sid, ctx, body.inherited);
    if (!("request" in body)) throw new TypeError(`a ${verb} request names no request id`);
    const { request } = body;
    switch (verb) {
      case "tail": {
        const head = headOf(context);
        if (head.state !== "registered") {
          const change = inForce.get(context)?.result.commit.change ?? randomId128(random);
          return { request_id, challenge: challengeOf(sid, ctx, change, head) };
        }
        let captured = await capture();
        let newest: number;
        for (;;) {
          const { identity, tail } = captured;
          const position = await positionOf(sessionMailboxSubject(sid, ctx), identity);
          const filter =
            position?.activated === true
              ? sessionMailboxSubject(sid, ctx)
              : `${ENVOY_SESSION_MAILBOX_PREFIX}${sid}.*`;
          const items = await readStream(jsm, ENVOY_MAILBOXES_STREAM, filter, 1, tail);
          if ((await mailboxesState(jsm)).identity === identity) {
            newest = items.at(-1)?.seq ?? 0;
            break;
          }
          captured = await capture();
        }
        const { at, identity, tail } = captured;
        if ("progress" in request && request.progress !== undefined) {
          applyProgress(context, request.progress, identity);
        }
        const boundary = boundaries.get(identity);
        const registration = inForce.get(context);
        const registered =
          registration === undefined ? undefined : await registrationResult(sid, registration);
        if (registered !== undefined && registered.accounted_at === undefined)
          owedGaps.add(context);
        const result: CatchupTailResult = {
          mailbox_stream_id: identity,
          tail_seq: tailSequences.get(context) ?? newest,
          tail_at: at,
          predecessor_mail: await predecessorMail(sid, ctx, identity, tail),
          ...(boundary === undefined ? {} : { restored_through: Number(boundary) }),
          // A context registered through no request of the stand-in's names the frames' own.
          registration:
            registered === undefined
              ? tailRegistration(identity, tail, at)
              : {
                  change: registered.commit.change,
                  seq: registered.commit.registration_seq,
                  stream: registered.commit.registration_stream,
                  watermark: {
                    mailbox_stream_id: registered.mailbox_stream_id,
                    seq: registered.commit.watermark.seq,
                    at: registered.commit.watermark.at,
                  },
                  accounted_seq: registered.accounted_seq,
                  ...(registered.accounted_at === undefined
                    ? {}
                    : { accounted_at: registered.accounted_at }),
                },
        };
        return { request_id, result };
      }
      case "inherited":
        throw new TypeError("an inherited read decodes as an inherited body");
      case "catchup": {
        const read = request as CatchupWireTypes["CatchupCatchupRequest"];
        return { request_id, result: await catchup(sid, ctx, read) };
      }
      case "deadletter": {
        const refused = request as CatchupWireTypes["CatchupDeadLetterRequest"];
        const standing = identityRefusals.get(refused.mailbox_stream_id);
        if (standing !== undefined) return { request_id, refusal: standing };
        const copy = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
          seq: refused.mailbox_seq,
        });
        const { identity } = await mailboxesState(jsm);
        const owner = copy === null ? undefined : parseSessionMailboxSubject(copy.subject)?.sid;
        const sentPredecessorCopy =
          copy !== null &&
          owner !== undefined &&
          (chains.get(sid) ?? []).includes(owner) &&
          copy.seq <= progressOf(context, owner, identity).sentThrough;
        if (
          copy === null ||
          refused.mailbox_stream_id !== identity ||
          copy.header.has(MARKER_HEADER) ||
          (owner !== sid && !sentPredecessorCopy)
        ) {
          return { request_id, refusal: { code: "copy_not_found" } };
        }
        if (copy.timestamp !== refused.stored_at) {
          const refusal: CatchupRefusal = {
            code: "unavailable",
            retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
          };
          return { request_id, refusal };
        }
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
      case "charge": {
        const { source } = request as CatchupWireTypes["CatchupChargeRequest"];
        const budget = source === "agent" ? budgets.get(sid) : undefined;
        if (budget !== undefined) {
          const at = now();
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
        const counted = budget !== undefined;
        const taken = charges.get(sid) ?? [];
        taken.push({ requestId: request_id, source, counted });
        charges.set(sid, taken);
        return { request_id, result: { counted } };
      }
    }
  }

  /** Whether `verb` is a context change, answered bare. */
  const isChange = (verb: ServedVerb): verb is ChangeVerb =>
    (CHANGE_VERBS as readonly ServedVerb[]).includes(verb);

  /** The text of envelope answer `value` of `verb`, through the codec's answer type. */
  const encode = (verb: EnvelopeVerb, value: object) =>
    encodeCatchup(CATCHUP_VERB_TYPES[verb][1], value as never);

  /** What a served request the service cannot take now is answered: `unavailable`, with the
   *  service's interval, bare for a change. */
  function unavailable(verb: ServedVerb, context: string, body: ServedBody): Reply {
    if (isChange(verb)) {
      return refusedChange(
        context,
        changeIn(body),
        "unavailable",
        CATCHUP_UNAVAILABLE_RETRY_AFTER_MS
      );
    }
    const refusal: CatchupRefusal = {
      code: "unavailable",
      retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
    };
    return { text: encode(verb, { request_id: requestIdIn(body), refusal }) };
  }

  /** The body of `message`, a request of `verb`: an inherited read; for a change, a part request
   *  (whose first byte is the change version), a manifest of the change's kind, or the whole
   *  change; and otherwise the request of its verb. Throws what its decoder refuses. */
  function decodeBody(verb: ServedVerb, message: Msg): ServedBody {
    if (verb === "inherited") {
      return { inherited: decodeCatchup("CatchupInheritedRequest", message.string()) };
    }
    const whole = () => ({ request: decodeCatchup(CATCHUP_VERB_TYPES[verb][0], message.string()) });
    if (!isChange(verb)) return whole();
    if (message.data[0] === ENVOY_CONTEXT_CHANGE_VERSION) {
      if (verb === "retire") throw new Error("the retire subject takes no part request");
      return { part: decodeEnvoyContextPartRequest(message.data) };
    }
    let manifest: EnvoyContextManifest;
    try {
      manifest = decodeEnvoyContextManifest(message.string());
    } catch {
      return whole();
    }
    if (manifest.kind !== CHANGE_KINDS[verb]) {
      throw new Error(`a ${manifest.kind} manifest on the ${verb} subject`);
    }
    return { manifest };
  }

  async function receive(message: Msg): Promise<void> {
    const receivedAt = now();
    const [, , , verb = "", , sid = "", ctx = ""] = message.subject.split(".");
    const base = { verb, sid, ctx, receivedAt, bytes: message.data.length };
    const served = SERVED_VERBS.find((each) => each === verb);
    if (served === undefined) {
      requests.push({ ...base, unanswered: `the stand-in serves no ${verb}` });
      return;
    }
    if (message.reply === undefined || message.reply === "") {
      requests.push({ ...base, unanswered: "a request with no reply subject" });
      return;
    }
    if (isChange(served) && message.data.length > ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES) {
      requests.push({ ...base, reply: message.reply });
      const refused = serviceError("bad_request");
      connection.publish(message.reply, refused.text, { headers: refused.headers });
      return;
    }
    let body: ServedBody;
    try {
      if (sessionServiceSubject(served, sid, ctx) !== message.subject) {
        throw new Error(`${message.subject} is no session service subject`);
      }
      body = decodeBody(served, message);
    } catch (error) {
      requests.push({
        ...base,
        unanswered: error instanceof Error ? error.message : String(error),
      });
      return;
    }
    requests.push({ ...base, ...body, reply: message.reply });
    const entry: Deferred = { verb: served, sid, ctx, body, reply: message.reply };
    if (defers.take(served) !== undefined) {
      deferred.push(entry);
      return;
    }
    await serve(entry);
  }

  /** Serves one kept request: its answer, unless a read of its context is outstanding. */
  async function serve({ verb, sid, ctx, body, reply }: Deferred): Promise<void> {
    const context = `${sid}.${ctx}`;
    if (isRead(verb) && reading.has(context)) {
      connection.publish(reply, unavailable(verb, context, body).text);
      return;
    }
    if (isRead(verb)) reading.add(context);
    let answered: Reply;
    try {
      const refusal = refusals.take(verb);
      if (isChange(verb)) {
        answered = await answerChange(verb, sid, ctx, body, refusal as ChangeRefusal | undefined);
      } else {
        const value = await answer(verb, sid, ctx, body, refusal as CatchupRefusal | undefined);
        answered = {
          text: encode(verb, value),
          ...(typeof value === "object" && value !== null && "challenge" in value
            ? { challenge: true as const }
            : {}),
        };
      }
      if (answered.challenge === true && reordered.has(context)) {
        answered = { ...answered, text: reversedMembers(answered.text) };
      }
    } catch (error) {
      reading.delete(context);
      throw error;
    }
    deliver({ verb, context, reply, manifest: "manifest" in body, ...answered });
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
    // A snapshot: Bun's toMatchObject writes its matchers into the object it reads, which would
    // change the stored record a later read of the row compares.
    deadLettersOf: (user) =>
      structuredClone(
        [...deadLetters.values()].filter(
          ({ record }) =>
            record.recipient_session_id === user.sid && record.recipient_context_id === user.ctx
        )
      ),
    charges: (sid) => [...(charges.get(sid) ?? [])],
    senderRate(sid, rate) {
      for (const value of [rate.burst, rate.messageMs]) {
        if (!Number.isSafeInteger(value) || value < 1) throw new RangeError(`${value} is no rate`);
      }
      budgets.set(sid, { rate, balance: rate.burst, refilledAt: now() });
    },
    refuse: (verb, refusal, times = 1) => refusals.add(verb, refusal, times),
    refuseDeadLettersOf: (identity, refusal) => {
      if (refusal === undefined) identityRefusals.delete(identity);
      else identityRefusals.set(identity, refusal);
    },
    hold: (verb, times = 1) => holds.add(verb, true, times),
    holdCommit: (times = 1) => commitHolds.add("register", true, times),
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
    dropCommit: (times = 1) => commitDrops.add("register", true, times),
    dropFrame(which) {
      droppedFrame = which;
    },
    answerGap(next) {
      answerGap = next;
    },
    retentionAge(sid, ctx, ageMs) {
      if (!Number.isSafeInteger(ageMs) || ageMs < 0) throw new RangeError(`${ageMs} ms`);
      retentionAges.set(`${sid}.${ctx}`, ageMs);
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
        .map(([, registration]) => registration.result);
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
    reorderChallenges(sid, ctx) {
      reordered.add(`${sid}.${ctx}`);
    },
    boundNextRead(frames) {
      if (!Number.isSafeInteger(frames) || frames < 0) throw new RangeError(`${frames} frames`);
      nextBound = frames;
    },
    withhold(sequences) {
      for (const seq of sequences) withheld.add(seq);
    },
    gapItems(sequences) {
      for (const seq of sequences) gapItemsAt.add(seq);
    },
    answerFromHead(sid, ctx, pair) {
      headPairs.set(`${sid}.${ctx}`, pair);
    },
    answerEqual(sid, ctx) {
      equalNext.add(`${sid}.${ctx}`);
    },
    async rebind(sid, ctx, streamId, seq, first) {
      const context = `${sid}.${ctx}`;
      const held = inForce.get(context);
      if (held === undefined) throw new Error(`context ${context} holds no registration`);
      const pair = { registration_seq: seq, registration_stream: registrationStream(streamId) };
      inForce.set(context, {
        ...held,
        cut: seq,
        streamId,
        first,
        result: {
          ...held.result,
          commit: { ...held.result.commit, seq, ...pair },
          accounted_seq: held.result.commit.watermark.seq,
          accounted_at: held.result.commit.watermark.at,
        },
      });
      return pair;
    },
    generationSeen(at) {
      generationSeenAt = at;
    },
    refuseRetirement(sid, ctx, refusal) {
      retireRefusals.set(`${sid}.${ctx}`, refusal);
    },
    restoredThrough(identity, through) {
      boundaries.set(identity, BigInt(through));
    },
    tailSeq(sid, ctx, seq) {
      const context = `${sid}.${ctx}`;
      if (seq === undefined) tailSequences.delete(context);
      else tailSequences.set(context, seq);
    },
    readTailSeq(sid, ctx, seq) {
      const context = `${sid}.${ctx}`;
      if (seq === undefined) readTailSequences.delete(context);
      else readTailSequences.set(context, seq);
    },
    contextRefusals: (sid, ctx) => [...(sentRefusals.get(`${sid}.${ctx}`) ?? [])],
    forgetBeforeManifest(sid, ctx, item) {
      forgets.set(`${sid}.${ctx}`, item);
    },
    keysStored: (sid, ctx) => [...(storedKeys.get(`${sid}.${ctx}`) ?? [])],
    dropManifestAnswer: (verb, times = 1) => manifestDrops.add(verb, true, times),
    predecessors(sid, chain) {
      chains.set(sid, [...chain]);
    },
    pageInherited(predecessors) {
      if (!Number.isSafeInteger(predecessors) || predecessors < 1) {
        throw new RangeError(`a page covers at least one predecessor, not ${predecessors}`);
      }
      nextPage = predecessors;
    },
    predecessorProgress: (sid, ctx, predecessor) =>
      inheritedProgress.get(`${sid}.${ctx}.${predecessor}`),
    async close() {
      await subscription.drain();
      await serving;
    },
  };
}
