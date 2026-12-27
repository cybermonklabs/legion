import { createHash } from "node:crypto";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamControlMessage,
  type AgentStreamHistoryRequest,
  type AgentStreamInterrupt,
  agentStreamControlSubject,
  issueReloadHints,
  parseAgentStreamHistoryRequest,
  parseAgentStreamInterrupt,
} from "@legion/contracts";
import {
  AGENT_INPUT_REFUSAL_CASES,
  type AgentInputRefusalCase,
  type CatchupFramesResult,
  type CatchupRefusal,
  type CatchupTailRegistration,
  type CatchupTailResult,
  type EnvoyContextBinding,
  type EnvoyContextChallenge,
  type EnvoyContextCommitAnswer,
  encodeCatchup,
  FORGED_SOURCE_REASON,
  formatNatsTimeStamp,
  gapChallengeRecordKey,
  gapLossRecordKey,
  type InheritedReadAnswer,
  type NativeFrame,
  type NativeHeaders,
  type NativeOrigin,
  type ProgressReport,
  parseSessionMailboxSubject,
  publisherSourceAllowed,
  type RoleCatchupAnswer,
  type RoleCatchupRequest,
  type RoleReceiptRequestRefusal,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  type TokenAnswer,
  tokenAnswerContextId,
  UNOPENED_REASON,
} from "@legion/contracts/envoy-native";
import type {
  ConnectionOptions,
  Msg,
  MsgHdrs,
  NatsConnection,
  Subscription,
} from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import {
  connectNats,
  NATS_DIAL_PLAN,
  type NatsDialClock,
  type NatsDialPlan,
} from "../nats-connection";
import { markerStreamIsRegistrations } from "./activation";
import {
  CatchupClient,
  type CatchupClientVerb,
  type CatchupOutcome,
  type CatchupReply,
  type ContextChangeRefusal,
  type ContextChangeVerb,
  changeRefusalWord,
  isRetryChangeRefusal,
  isRetryRefusal,
} from "./catchup-client";
import { NATIVE_TIMER_MAX_MS, type NativeClock, type NativePeriods } from "./clock";
import type { ContextChange } from "./context-change";
import { zeroCounts } from "./counts";
import { envelopeRefusal, readEnvelope } from "./envelope";
import {
  type AcceptedCopy,
  type AcceptedFrame,
  type AcceptedGap,
  FRAME_DROP_REASONS,
  FrameAcceptance,
  type FrameDecision,
  type FrameDropReason,
  isAcceptedCopy,
  isAcceptedGap,
  type LiveBufferBound,
  type RolePageBound,
} from "./frame-acceptance";
import { type HeldItem, HeldMail, sameItem, viewAdmits } from "./held-mail";
import {
  contextGapRecordKey,
  HANDLE_OUTCOMES,
  type HandleOutcome,
  type NativeCopy,
  type NativeGapReport,
  type NativeHost,
  type NativeReloadState,
  type NativeSourcePlace,
  sessionFrameGapReport,
  sessionGapReport,
  streamReplacedReport,
} from "./host";
import { type RandomBytes, type RandomId128, randomId128 } from "./ids";
import { ContextInbox, INBOX_DROP_REASONS, type InboxDropReason, type InboxOutcome } from "./inbox";
import { copyOrigin } from "./origin";
import {
  type CopyPlace,
  natsPositionStore,
  type PositionDraft,
  type PositionEvent,
  PositionKeeper,
  PositionReadFailed,
  PositionUnconfirmed,
  positionRegistration,
  type RegistrationPair,
  sameRegistration,
} from "./positions";
import {
  type NativePresenceMetadata,
  type PresenceEntry,
  presenceEntry,
  putPresence,
} from "./presence";
import { NativeSends, type PreparedSendResult } from "./publish";
import {
  inboxRoleServiceTransport,
  ROLE_RECEIPT_COUNTERS,
  type RoleReceiptCounter,
  type RoleReceiptQueueView,
  RoleReceipts,
} from "./receipts";
import { readRoleCatchup } from "./role-catchup";
import {
  type ClaimedRole,
  claimPair,
  type HeldRole,
  type RoleDecision,
  type RoleDropReason,
  type RoleEpochPair,
  type RoleHold,
  RoleMailboxes,
} from "./roles";
import {
  HANDOVER_HEARTBEATS,
  type HandedOver,
  type HeldContext,
  NATIVE_CONTEXT_ENDING,
  NATIVE_CONTEXT_HANDOVER,
  NATIVE_RECEIPTS_SETTLED,
  NATIVE_ROLE_HANDOVER,
  NATIVE_ROLE_HELD,
  NATIVE_SCOPE_CHANGING,
  type NativeContextEnding,
} from "./session-end";
import { wireText } from "./wire-text";

/**
 * One native session context, started by `startNativeSession`: the order of "Client processing
 * and catch-up" in the parent design, on one NATS connection in the session account.
 *
 * 1. Dial with the package's bounded dial (`connectNats`), the context inbox
 *    (`sessionReplyPrefix`) as the connection's inbox prefix, on the injected clock.
 * 2. Read the context's authoritative position and have the stream's leader confirm it
 *    (`PositionKeeper.load`); a read, or a confirming write, the store does not answer (no stream
 *    answered it, or no answer within its wait) is an outage, and the read is made again after
 *    `unavailableRetryMs` of the injected clock until it is confirmed or the connection closes.
 * 3. Subscribe the context's live subject, the session's agent-stream control subject and the
 *    context inbox, and nothing else, and confirm the three with a flush.
 * 4. Register the context with the follow set it holds, which its first registration takes from
 *    the host's `follows()`: one change under a change id that every retry of it keeps; a
 *    `transfer_pending` (or another retry refusal) is sent again after its interval, with no gap
 *    and no delivery, and a lost answer at once. The answer's commit answer names the
 *    registration in force (`registration_seq`, `registration_stream`), which the position and the
 *    activation point are bound to; an equal registration's names the registration in force's own
 *    change id, and changes nothing. A registration answered with a challenge is the recovery
 *    below.
 * 5. Tell the frame-acceptance machine the subscription is confirmed and send the tail check it
 *    asks for; only that answer, or a later one, lets a live frame's sequence be used.
 * 6. Read through catch-up from the durable cursor: from each new registration in force, and
 *    from a replaced stream, the merged view from `read_seq` up to the activation point
 *    (`./activation`), during which a live frame only starts the next merged read; after it the
 *    own mailbox from `mailbox_seq`. Read again whenever the stream's tail passed what the
 *    context accounted for (the heartbeat's tail check repairs a lost last republish this way), a
 *    chain broke or lost its last frame, the live buffer overflowed, a live frame waits on copies
 *    no frame brought, or an answer was lost or refused with a retry; at most one attempt is
 *    outstanding.
 * 7. Hand each accepted frame to the host in delivery order: a copy with its verified origin,
 *    after which its position is written; a copy the host must never see, an agent-input copy the
 *    origin rule refuses, one whose body holds no envelope `readEnvelope` takes
 *    (`envelope_refused`), or one whose envelope's source the contracts' `publisherSourceAllowed`
 *    refuses from its `Envoy-Origin-Subject` (`forged_source`), is dead-lettered through catch-up
 *    and its position written as `refused` only once the dead letter is durable; a copy whose
 *    envelope names a newer format waits for a newer reader, counted and reported to the host
 *    once, and nothing after it in its own order is handed over while every other order goes on:
 *    a role copy's order is its role mailbox's, whose position the role service keeps, and any
 *    other copy's the context's own; a replay of one holds up nothing. Up to
 *    HANDLE_CALLS_IN_FLIGHT calls of the context's own order are out at once, its copies' handle
 *    calls and dead letters, started in stored order, and each item's position is written only
 *    after every item before it, so a refused copy's dead letter is durable before the position
 *    passes it; every other item, a role copy among them, goes alone. A gap goes alone with its
 *    report, whose reload list names the issue state of the follows applied when the report is
 *    made (`issueReloadHints`), and none for a role mailbox's gap; a replay moves no position. A
 *    `withheld` gap item, in the place of a copy of the context's own mailbox that catch-up
 *    withheld, hands the host nothing: its position is written as `gap`, which passes it, and the
 *    host is told once for each catch-up read how many its frames held (`withheldCopies`). A
 *    marker of the context's own mailbox carries nothing for the host: no host call, and its
 *    position passes it as `accounted`. Once every frame a read brought is handled, a read that
 *    accounted for the mailbox through its tail moves the position as `accounted`: a merged read
 *    that ended before the activation point moves `read_seq` to that tail, past the copies the
 *    view excludes, and any read may move the watermark. After the host answers `wait` to an
 *    item, no later item starts and no position moves past it; once every later call is answered,
 *    which the host answers `wait` too, the items from that one on are handed over again in order
 *    after `hostRetryMs`.
 *
 * A held role's claim (`holdRole`, or `roles` at the start) gives each project's handled position
 * and expiry floor to the role adapter (`RoleMailboxes`), never to the position writer. The adapter
 * releases role frames in each mailbox's stored order and fills a missing predecessor through the
 * contracts' ordered role read on the context inbox, in pages within `rolePage`, whose catch-up
 * frames come on the live subject; each mailbox held at a new pair is read so from its handled
 * position once the context holds a stream identity, with no host call. A change of scope's new
 * context reads no mailbox, and hands its host no copy of it, while the context it replaces still
 * works it: that context's receipt queue of the mailbox runs on past its handover until each
 * receipt is durable or ended. Each role copy the adapter releases goes to the host in the same
 * order as every other item, but
 * for an order parked behind a copy only a newer reader reads (7.), and then its receipt to the
 * role service through `RoleReceipts`: a handled receipt, or a refusal receipt for a copy the host
 * must never see, as above (never a catch-up dead letter); a
 * receipt's success raises the mailbox's committed position. Each role gap goes to the host as a
 * gap, and moves no position and sends no receipt. Each reconnect starts the recovery of every
 * receipt whose answer was outstanding.
 *
 * The heartbeat sends a tail check every `heartbeatMs` and the presence is put every `presenceMs`,
 * both on the injected clock. Each reconnect confirms the subscriptions again and asks a new tail
 * answer before any frame's sequence is used. A changed mailbox stream identity voids the
 * position, reports a `stream_replaced` gap and reads the new stream from its first copy, each
 * copy through the host's durable handling.
 *
 * A context replaces no recovery state before its host has reported that state's gap, or has
 * answered `new` over a missing head for that context in this run. A tail check or a registration
 * over a head that holds no registration answers a challenge, decoded through the contracts'
 * codec, and the context then hands its host nothing more until it is registered again. Over a
 * missing head, an `unknown` binding whose `state` is the SHA-256 of no value or of the creation
 * record as the contracts encode it, the host is asked `contextIsNew` with the challenge's
 * `generation_seen` first, and `new` skips the report. Once the host answered `new` in this run
 * and the context sent the registration that acknowledged it, a challenge over the creation record
 * is over the one that registration wrote, which a commit catch-up refused under its fence leaves
 * standing, and gets neither the question nor a report; a later run remembers none of it.
 * Otherwise the host gets one report through `reportGap`: `context_retired` from the binding's
 * retirement pair, or `context_unknown` with no position, each naming the context by its `ctx` and
 * keyed by `gapChallengeRecordKey` of the decoded binding, its reload list from the follow set the
 * registration will carry. A report or question answered `wait`, that throws or that is not
 * answered within `hostAnswerWaitMs` is asked again after `hostRetryMs`; the library keeps no
 * record of reports and skips none. Only after `new`, `applied` or `already-applied`, or over its
 * own creation record, does it send its registration again, under a new change id with
 * `acknowledges` set to the challenge's binding, whose retry after a lost answer keeps that id; a
 * challenge with another binding takes the same path again. A tail check, a catch-up read or an
 * inherited read refused `retired` or `unknown` registers again the same way, its registration
 * meeting the challenge. A registration refused `registration_moved`, which catch-up answers when
 * another registration took the context since, as one acknowledging a challenge whose state moved,
 * commits nothing: the library reads a tail check flagged `registration_set`, then registers again
 * under a new change id, acknowledging that check's challenge after its report, or with no
 * `acknowledges` where the context is registered or gone.
 *
 * A registration marker of the context's own mailbox naming another pair than the registration
 * in force waits, with every frame behind it, until every item before it is handled; then a tail
 * check, which commits nothing, asks catch-up. A registration of another pair becomes the
 * registration in force: the position is written `registered` with that pair, the first watermark
 * the answer's `registration` carries when its identity is the one held, and `read_seq` 0, and
 * the merged view is read again from 0, the marker among it. A later marker of the context's
 * own pair above its activation point forces the same tail check and view reset, using that
 * answer's current first watermark even when the pair is unchanged. An ordinary same-pair tail
 * answer instead preserves the running view and its accounted progress; a challenge recovers
 * the context as above.
 *
 * A `context_unknown` gap marker, of the context's own mailbox or read in its merged view, is
 * reported as `context_unknown` of the context it names, keyed by `gapLossRecordKey` of its loss
 * identity, with the reload list of the follows applied to that context when this library serves
 * it, and none when it does not. One naming the context itself leaves it taking no copy until a
 * tail check finds it registered or it is registered again after its challenge's report.
 *
 * A tail answer whose `predecessor_mail` is true makes the context send an inherited read, before
 * its activation point or after it alike, once no read of its own is outstanding and the host holds
 * no item of the context's own order queued, or once while the drain waits out the host's `wait`,
 * and again from the predecessor each page's answer names to go on from (`next`).
 * Its catch-up frames name a predecessor's mailbox, which the frame-acceptance machine takes only
 * for that pending request and in its chain. Each copy goes to the host in the order the chain
 * brought it, and a copy the host must never see to catch-up's dead-letter intake, as any copy. A
 * retention gap item, which catch-up sends in the place of a predecessor's copy that is not the
 * context's after a copy the chain misses, goes to the host as a `retention` gap of that mailbox
 * at the item's sequence, once within the run: a read that sends it again after the host answered
 * gets no second report. The predecessor's progress then passes the item, once the host's durable
 * record holds the copy, the intake acknowledged its refusal or the host answered the gap
 * `applied` or `already-applied`, and no position of the context's own moves: neither `read_seq`
 * nor `mailbox_seq` takes a predecessor's sequence, and catch-up, never the library, writes the
 * progress key. Every tail check and inherited read reports, in its `progress`, the last sequence
 * of each predecessor passed since a report an answer took. A restart loses the progress not yet
 * reported, which costs a copy shown again, or a gap item told again, and the host answers it
 * already-applied.
 *
 * The context sends on its own connection (`prepareSend`, `./publish`). The session ends through
 * `endNativeSession` (`./session-end`), which retires every context of the session; `close()` is
 * a suspension, which retires nothing.
 *
 * Every message dropped and every refusal made is counted (`counters`).
 */

/** The admission profile the token answer named, which the host picks its transport by. */
export interface NativeAdmissionProfile {
  readonly profile: string;
  readonly version: string;
}

/** A message of the session's agent-stream control subject that decoded, for the host. */
export type AgentStreamControl =
  | { readonly type: "watch" }
  | { readonly type: "replay"; readonly respond: (answer: string | Uint8Array) => void }
  | {
      readonly type: "history";
      readonly request: AgentStreamHistoryRequest;
      readonly respond: (answer: string | Uint8Array) => void;
    }
  | {
      readonly type: "interrupt";
      readonly request: AgentStreamInterrupt;
      readonly respond: (answer: string | Uint8Array) => void;
    };

/** Why a message of the agent-stream control subject was dropped. */
export const AGENT_STREAM_CONTROL_DROP_REASONS = [
  // Its body is no JSON, or no UTF-8 (`wireText`).
  "not_json",
  // A message with no reply subject that is not exactly the `watch` control.
  "replyless_not_watch",
  // A message with a reply subject that no request decoder takes.
  "request_not_decoded",
] as const;
export type AgentStreamControlDropReason = (typeof AGENT_STREAM_CONTROL_DROP_REASONS)[number];

export interface NativeSessionCounters {
  /** The frame-acceptance machine's drops. */
  readonly frames: Readonly<Record<FrameDropReason, number>>;
  /** The context inbox's drops. */
  readonly inbox: Readonly<Record<InboxDropReason, number>>;
  /** The agent-stream control subject's drops. */
  readonly control: Readonly<Record<AgentStreamControlDropReason, number>>;
  /** The agent-input copies refused, by case. */
  readonly refused: Readonly<Record<AgentInputRefusalCase, number>>;
  /** The copies refused because their body holds no envelope `readEnvelope` takes. */
  readonly envelopeRefused: number;
  /** The copies refused because the contracts' `publisherSourceAllowed` refuses their envelope's
   *  source from their `Envoy-Origin-Subject` (`forged_source`). */
  readonly forgedSource: number;
  /** The copies that wait for a newer reader because their envelope names a newer format, each
   *  counted once. */
  readonly newerFormat: number;
  /** Dead letters that `copy_not_found` (a copy gone from the stream or of another stream
   *  identity) or `bad_request` ended, by that code: the copy passes with no dead letter. */
  readonly deadLetterRefusals: Readonly<Record<DeadLetterRefusal, number>>;
  /** Answers to a dead letter that refused it by a code that ends it nowhere and names no retry, by
   *  that code: the copy is held and its dead letter asked again. */
  readonly deadLetterHolds: Readonly<Record<DeadLetterHold, number>>;
  /** The role adapter's drops. */
  readonly roles: Readonly<Record<RoleDropReason, number>>;
  /** The role receipts' counts. */
  readonly receipts: Readonly<Record<RoleReceiptCounter, number>>;
  /** Presence puts that failed. */
  readonly presenceFailures: number;
  /** Position writes that failed other than by a conflict; the keeper writes again after the
   *  unavailable interval, or at once with the next event. */
  readonly positionWriteFailures: number;
  /** Reads of the position at the start that the store did not answer, or whose confirming write
   *  it did not answer, each made again after the unavailable interval. */
  readonly positionReadFailures: number;
}

/** Why a session stopped: its caller closed (suspended) it, the end operation ended it, or it
 *  failed. */
export type NativeSessionEnd =
  | { readonly reason: "closed" }
  | { readonly reason: "ended" }
  | { readonly reason: "failed"; readonly error: unknown };

export interface NativeSessionOptions {
  readonly session: string;
  /** The session's decoded token answer (`decodeTokenAnswer`): its context and its profile. */
  readonly tokenAnswer: TokenAnswer;
  /** The servers and credential of the session account's connection; the library sets its
   *  inbox prefix and its redial wait. */
  readonly connection: ConnectionOptions;
  /** How a connection is opened: nats.js's node transport unless a test hands another. */
  readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
  /** How a failed dial is dialed again: the package's NATS_DIAL_PLAN unless given. */
  readonly dialPlan?: NatsDialPlan;
  readonly host: NativeHost;
  readonly clock: NativeClock;
  readonly periods: NativePeriods;
  readonly random: RandomBytes;
  readonly liveBuffer: LiveBufferBound;
  /** The page each ordered role read asks for and the reserve of the live buffer that live role
   *  frames keep while a page is in flight. The start refuses a live buffer that does not hold
   *  both, and a page that the contracts' role catch-up request does not take. */
  readonly rolePage: RolePageBound;
  readonly presence: NativePresenceMetadata;
  /** Each agent-stream control message that decoded. */
  readonly onAgentStreamControl: (control: AgentStreamControl) => void;
  /** The roles the host claimed before the start, each with the answer it got, which the start
   *  takes as `holdRole` does: the context holds each role that was granted from its start, and a
   *  role whose answer grants it nothing keeps neither the context nor another role from starting. */
  readonly roles?: readonly ClaimedRole[];
}

/** How a change of scope starts its new context (`changeNativeScope`, `./scope`). */
export interface ScopedStart {
  /** The handover of role mailbox `mailbox` by the contexts before the new one: undefined when none
   *  of them works it or owes a receipt for it, else settles once each such receipt is durable or
   *  ended and no copy of it is with the host. Until then the new context neither reads the mailbox
   *  nor hands its host a copy of it. */
  readonly roleHandOver: (mailbox: string) => Promise<void> | undefined;
  /** The new context holds `role` at `pair`: the contexts before it send no more receipts of the
   *  role at an older one. */
  readonly roleHeld: (role: string, pair: RoleEpochPair) => void;
  /** The change id of a retirement of this same context that an earlier run of it sent and that got
   *  no final answer, so it can still take effect. */
  readonly retirement?: RandomId128;
}

export interface NativeSession {
  readonly session: string;
  readonly context: string;
  readonly admissionProfile: NativeAdmissionProfile;
  counters(): NativeSessionCounters;
  /**
   * Takes the role service's answer to this session's claim of `role`: `claimAnswer` is the answer's
   * body as it came (`RoleClaimAnswerSchema`), and `role` the role the claim request named, since
   * the answer names none. Where it is a grant the context holds the role: the grant's projects are
   * the role's mailboxes from then on, each read from its handled position; a grant at a newer pair
   * ends the earlier pair's receipts, and one at an older pair changes nothing. A grant to another
   * holder than this session at its presence's client instance, and every other answer, changes
   * nothing the context holds, a hold of the same role included; each is counted
   * (`counters().roles.other_holder`, `not_granted`), and asking again is the host's. It throws for a
   * body that does not decode.
   */
  holdRole(role: string, claimAnswer: string | Uint8Array): void;
  /** The context no longer holds `role`: its mailboxes' frames and receipts end. */
  releaseRole(role: string): void;
  /** The receipt queue of a held role's mailbox. */
  roleReceiptQueue(project: string, role: string): RoleReceiptQueueView | undefined;
  /**
   * A send of `body` on `subject` from this context, with its publication id drawn; or why the
   * body cannot be sent, found before anything is charged or published (`NativeSends.prepare`).
   */
  prepareSend(subject: string, body: Uint8Array): PreparedSendResult;
  /**
   * Adds `topics` to the context's follow set. Calls run one at a time, in call order, and retries
   * keep their change id. If a later registration superseded the commit, only topics not reversed
   * by a later opposite call are resent, under a new change id. With none left, the exact known
   * historical commit resolves the call without changing the follow set or registration pair.
   * An `unknown` refusal followed by a registered tail also restages only still-desired topics.
   * With none left and no operation commit known, it rejects with `NativeChangeRefused` preserving
   * that refusal; this does not prove the operation never committed historically. Other terminal
   * refusals also reject with `NativeChangeRefused`. Stopping before completion rejects with an error.
   */
  follow(topics: readonly string[]): Promise<EnvoyContextCommitAnswer>;
  /** Drops `topics` from the follow set of the context, one change, as `follow` adds them. */
  unfollow(topics: readonly string[]): Promise<EnvoyContextCommitAnswer>;
  /** Resolves when the session stops. */
  readonly ended: Promise<NativeSessionEnd>;
  /**
   * Suspends the context: stops it and closes its connection, and sends no retirement, so the
   * context stays registered. A session that ends goes through `endNativeSession` instead.
   */
  close(): Promise<void>;
}

/** One item the session hands its host, in order. */
type Work =
  /** A frame, `activated` when the context had passed its activation point by it, `pairCheck` for
   *  a registration marker of its own mailbox that names another pair than the registration in
   *  force, `viewAgain` for another marker of its own pair read above its activation point. */
  | {
      readonly kind: "frame";
      readonly accepted: AcceptedFrame;
      readonly activated: boolean;
      readonly pairCheck: boolean;
      readonly viewAgain: boolean;
      /** The context that accepted it, for an item the stream did not bring this view
       *  (`offerHeld`). */
      readonly heldFrom?: string;
    }
  /** A held role's copy, whose receipt goes under `hold` once the host has answered. */
  | { readonly kind: "role_copy"; readonly accepted: AcceptedCopy; readonly hold: RoleHold }
  | { readonly kind: "gap"; readonly report: NativeGapReport }
  /** A read accounted for every copy of the mailbox through its tail, once every frame before
   *  this item is handled; `registration` for a merged read sent under that registration that
   *  ended before the activation point, whose tail `read_seq` then moves to. */
  | {
      readonly kind: "accounted";
      readonly mailboxStreamId: string;
      readonly tailSeq: number;
      readonly tailAt: string;
      readonly registration?: RegistrationPair;
    }
  /** A read ended on its page's bound: the next goes once every frame before this item is
   *  handled, from the cursor they moved. */
  | { readonly kind: "page_end" }
  /** The withheld gap items one catch-up read's frames held, which the host is told of. */
  | { readonly kind: "withheld"; readonly count: number };

/** What makes a registration the registration in force: its commit answer, the mailbox identity
 *  it names and its first watermark. */
type RegistrationAnswer = Extract<PositionEvent, { readonly type: "registration" }>["answer"];

interface Attempt {
  readonly id: RandomId128;
  /** Its place in the order the session sends its tail and catch-up requests. */
  readonly sentAt: number;
  /** A merged read's registration in force when it was sent; none for an own-mailbox read. */
  readonly registration?: RegistrationPair;
  answer?: CatchupFramesResult;
}

/** One inherited read: the predecessor it goes on from, the progress report it carries, and its
 *  answer once it came. */
interface InheritedAttempt {
  readonly id: RandomId128;
  readonly from: string | null;
  readonly progress: ProgressReport;
  answer?: InheritedReadAnswer;
}

/** What an item that goes alone made of itself: done, wait for the host, park its order behind
 *  a copy only a newer reader can read, which no retry of this reader moves, or recover the
 *  context's registration, which meets the item again. */
type Handled = "done" | "wait" | "parked" | "recover";

/** How a refused copy's dead letter ended (`deadLetter`). */
type DeadLetterEnd = "stored" | "excluded" | "passed" | "recover";

/** The refusals of a dead letter that end it with no record, by which the copy passes. */
const DEAD_LETTER_REFUSALS = ["copy_not_found", "bad_request"] as const;
type DeadLetterRefusal = (typeof DEAD_LETTER_REFUSALS)[number];

/** The refusals of a dead letter that are neither a final answer nor a retry nor speak of the
 *  context. None proves that the copy can have no dead letter, so the copy waits. */
const DEAD_LETTER_HOLDS = [
  "not_native",
  "restricted_lane",
  "subject_not_visible",
  "other_project",
] as const;
type DeadLetterHold = (typeof DEAD_LETTER_HOLDS)[number];

/**
 * The most calls of the context's own order out at once: its copies' handle calls, and the dead
 * letters of those the host must never see. A host makes each copy's record durable in the order
 * its call started and answers only once it is, so a burst reaches a busy agent at its next step
 * while the position still moves over a recorded prefix alone.
 */
const HANDLE_CALLS_IN_FLIGHT = 16;

/** What a started item's call came to: `wait`, `recover`, the copy the host ended `unopened`, whose
 *  dead letter goes once every item started before it wrote its receipt, or the receipt it writes
 *  then. */
type Answered =
  | "wait"
  | "recover"
  | { readonly unopened: AcceptedCopy }
  | (() => Promise<void> | void);

/** How the drain takes an item: alone, once nothing it started is out, or started beside the items
 *  out, a `call` among them counting toward HANDLE_CALLS_IN_FLIGHT. */
type Step =
  | { readonly alone: () => Promise<Handled> }
  | { readonly call: boolean; readonly start: () => Promise<Answered> };

/** An item of the context's own order the drain started and has not finished. */
interface Started {
  readonly work: Work;
  readonly call: boolean;
  /** Rejects with the error its call threw. */
  readonly answered: Promise<Answered>;
  /** Its call was answered or threw. */
  settled: boolean;
  /** Its answer was no receipt, or its call threw: nothing starts until the drain acted on it. */
  stops: boolean;
}

/** A copy as the library reads it, counting nothing: its verified origin, the newer format that
 *  makes it wait, or the permanent refusal that takes its place, with the agent-input case that
 *  refused it. */
type CopyRead =
  | { readonly origin: NativeOrigin }
  | { readonly newerFormat: number }
  | { readonly refused: RoleReceiptRequestRefusal; readonly agentInput?: AgentInputRefusalCase };

/**
 * How the library reads `accepted`: an agent-input copy the origin rule refuses
 * (`agent_input_refused` with its case), then a body `readEnvelope` reads as a newer format or as
 * no envelope, in the order Go's native client reads a copy, then an envelope whose source the
 * contracts' `publisherSourceAllowed` refuses from the copy's `Envoy-Origin-Subject`
 * (`forged_source`). The table alone answers: a native session publishes directly and its grant
 * decides only the subject, so a source only its publishers send is taken from their subjects
 * and never from the field the publisher writes.
 */
function readCopy(accepted: AcceptedCopy): CopyRead {
  const verified = copyOrigin(accepted);
  if ("refused" in verified) {
    const { reason, case: refusalCase } = verified.refused;
    return { refused: { reason, detail: refusalCase }, agentInput: refusalCase };
  }
  const read = readEnvelope(accepted.payload);
  if ("newerFormat" in read) return read;
  if (!("envelope" in read)) return { refused: envelopeRefusal(read.error) };
  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {
    return { refused: { reason: FORGED_SOURCE_REASON } };
  }
  return verified;
}

/** The place copy `accepted` was published at: none for a role copy, whose frame names none. */
function copySource({ frame }: AcceptedCopy): NativeSourcePlace | undefined {
  const { source_stream_id, source_seq } = frame.item.copy;
  return source_stream_id === undefined || source_seq === undefined
    ? undefined
    : { streamId: source_stream_id, sequence: source_seq };
}

/** A header block as the contracts read one: each name with each value, in order. The native
 *  rig reads its frames' headers so too. */
export function headerEntries(block: MsgHdrs | undefined): NativeHeaders {
  if (block === undefined) return [];
  return block.keys().flatMap((name) => block.values(name).map((value) => [name, value] as const));
}

/** Whether `value` is exactly the control `{ v, type }` of `type`, with no other field. */
function isExactControl(value: unknown, type: AgentStreamControlMessage["type"]): boolean {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const fields = value as Record<string, unknown>;
  return (
    Object.keys(fields).length === 2 && fields.v === AGENT_STREAM_PROTOCOL && fields.type === type
  );
}

class RefusedRequest extends Error {
  constructor(verb: CatchupClientVerb | ContextChangeVerb, word: string) {
    super(`the catch-up service refused the ${verb} request: ${word}`);
    this.name = "RefusedRequest";
  }
}

/** The changes of a context's follow set. */
export type NativeChangeVerb = "follow" | "unfollow";

type PendingChange = {
  readonly verb: NativeChangeVerb;
  readonly topics: readonly string[];
  desiredTopics: readonly string[];
};

/** A follow or unfollow's terminal refusal or Services error. An `unknown` refusal is terminal
 *  when a registered tail supersedes the operation, no still-desired topics remain and no
 *  operation commit is known; it does not prove that the operation never committed historically. */
export class NativeChangeRefused extends Error {
  readonly verb: NativeChangeVerb;
  readonly answer: ContextChangeRefusal;
  constructor(verb: NativeChangeVerb, answer: ContextChangeRefusal) {
    super(`the catch-up service refused the ${verb}: ${changeRefusalWord(answer)}`);
    this.name = "NativeChangeRefused";
    this.verb = verb;
    this.answer = answer;
  }
}

/** The error a change rejects with when the session stops before the change is applied. */
function stoppedBefore(verb: NativeChangeVerb): Error {
  return new Error(`the session stopped before the ${verb} was applied`);
}

/** Whether `refusal` says the context's head holds no registration: `retired` or `unknown`. */
function isContextGone(refusal: CatchupRefusal): boolean {
  return refusal.code === "retired" || refusal.code === "unknown";
}

/** The SHA-256 of `text`'s UTF-8 bytes, in lowercase hexadecimal. */
function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/**
 * The missing head `binding` is over, which no challenge marks: an `unknown` binding whose `state`
 * is the SHA-256 of a key with no value (`no_value`), or of the creation record as the contracts
 * encode it (`creation`). A creation record with a collection's `collect` is more than 72 hours
 * old, so it is no missing head, and nor is any other `unknown` state.
 */
function missingHead(binding: EnvoyContextBinding): "no_value" | "creation" | undefined {
  if (binding.reason !== "unknown") return undefined;
  if (binding.state === sha256("")) return "no_value";
  if (binding.state === sha256(encodeCatchup("CatchupContextCreation", { create: true }))) {
    return "creation";
  }
  return undefined;
}

/** The contexts this library serves now, by session and context: a `context_unknown` marker's
 *  report names the follows applied to the context it names when that context is one of them. */
const served = new Map<string, Session>();

function servedKey(session: string, ctx: string): string {
  return `${session} ${ctx}`;
}

/**
 * The registration a tail check names in force, as a registration's answer makes it the
 * position's: its pair and captured watermark, and its first watermark where that watermark is of
 * `identity`, the mailbox identity the check read. A watermark of another identity is comparable
 * to no tail of the stream the context reads, so none is taken from it.
 */
function tailRegistrationAnswer(
  registration: CatchupTailRegistration,
  identity: string
): RegistrationAnswer {
  const { change, seq, stream, watermark, accounted_seq, accounted_at } = registration;
  return {
    commit: {
      change,
      seq,
      registration_seq: seq,
      registration_stream: stream,
      watermark: { seq: watermark.seq, at: watermark.at },
    },
    mailbox_stream_id: identity,
    ...(watermark.mailbox_stream_id !== identity
      ? { accounted_seq: 0 }
      : { accounted_seq, ...(accounted_at === undefined ? {} : { accounted_at }) }),
  };
}

/** Whether `item` is a registration marker of the pair `position` holds. */
function marksRegistration(item: AcceptedFrame["frame"]["item"], position: PositionDraft): boolean {
  return (
    item.type === "marker" &&
    item.marker === "registration" &&
    position.registration_stream !== undefined &&
    item.marker_source.seq === BigInt(position.registration_seq) &&
    markerStreamIsRegistrations(item.marker_source.stream_id, position.registration_stream)
  );
}

class Session implements HeldContext {
  readonly session: string;
  readonly context: string;
  readonly admissionProfile: NativeAdmissionProfile;
  readonly ended: Promise<NativeSessionEnd>;
  private readonly options: NativeSessionOptions;
  private readonly clock: NativeClock;
  private readonly periods: NativePeriods;
  private readonly host: NativeHost;
  private readonly ownMailbox: string;
  private readonly endWith: (end: NativeSessionEnd) => void;
  private connection: NatsConnection | undefined;
  private client: CatchupClient | undefined;
  private keeper: PositionKeeper | undefined;
  private acceptance: FrameAcceptance | undefined;
  private readonly roles: RoleMailboxes;
  private receipts: RoleReceipts | undefined;
  private inbox: ContextInbox | undefined;
  private sends: NativeSends | undefined;
  private subscriptions: Subscription[] = [];
  private readonly timers = new Set<() => void>();
  private readonly sleepers = new Set<() => void>();
  private stopped = false;
  /** The context's registration is admitted; nothing is handed to the host until it is. */
  private registered = false;
  /** The host answered `new` for the context in this run, and the library sent the registration
   *  that acknowledged that challenge. A later challenge over the creation record is then over the
   *  one that registration wrote, which a commit catch-up refused under its fence leaves standing
   *  with nothing delivered under the context, so it has no gap to report. */
  private ownCreationRecord = false;
  /** The registration again after a challenge, or a refusal `retired` or `unknown`, while it is
   *  under way: a change waits behind it. */
  private recovery: Promise<void> | undefined;
  /** The topics the context follows: the host's `follows()` as its first registration took them,
   *  and as each applied follow and unfollow left them since. Every later registration sends
   *  them. */
  private follows: readonly string[] | undefined;
  /** The topics the registration in force accepted, by which catch-up's merged view reads the
   *  session's other mailboxes: a later follow or unfollow changes `follows` alone. */
  private acceptedTopics: readonly string[] = [];
  /** The last follow or unfollow called, which the next one waits out. */
  private changes: Promise<unknown> = Promise.resolve();
  private readonly pendingChanges = new Set<PendingChange>();
  private attempt: Attempt | undefined;
  /** Another attempt is owed once the outstanding one ends. */
  private catchupAgain = false;
  private catchupScheduled = false;
  private tailScheduled = false;
  /** The interval a refused tail check named, until it ends: no tail check goes inside it. */
  private tailHold: Promise<void> | undefined;
  /** The one tail check that goes once `tailHold` ends, for every caller that asked inside it. */
  private heldTail: Promise<CatchupOutcome<"tail"> | undefined> | undefined;
  /** An inherited read is owed: a tail answer offered predecessor mail, a page named the
   *  predecessor to go on from, or an inherited read ended short of its answer's frames. */
  private inheritedWanted = false;
  /** The predecessor the next inherited read goes on from, null for the start of the chain. */
  private inheritedFrom: string | null = null;
  /** The inherited read outstanding. */
  private inherited: InheritedAttempt | undefined;
  /** The next inherited read waits for a retry interval. */
  private inheritedHeld = false;
  /** The last sequence of each predecessor whose copy the host's durable record holds, whose
   *  refusal the dead-letter intake acknowledged or ended for good, or whose gap item's report
   *  the host answered, since a report an answer took. */
  private readonly predecessorProgress = new Map<string, bigint>();
  /** The predecessors' gap markers and gap items the host answered in this run, by mailbox, stream
   *  identity and sequence (`tellPredecessorGap`). */
  private readonly toldPredecessorGaps = new Set<string>();
  /** How many tail and catch-up requests the session sent, which orders them. */
  private requestsSent = 0;
  /** The highest stream tail through which every copy of the mailbox was handled or excluded,
   *  under the identity the position counts in. */
  private accountedThrough: number | undefined;
  /** The start's tail answer, the first one the registered context took, was compared with the
   *  position's pair (`takeStartPair`). */
  private startPairChecked = false;
  /** The tail check that starts the view again (`startViewAgain`) is out: its answer requests no
   *  read, since the view's start again reads next. */
  private viewRestarting = false;
  /** The write that started the merged view again, until it is durable (`viewStarted`). */
  private readGate: Promise<void> | undefined;
  private queue: Work[] = [];
  /** Session mail accepted and not finished that left a queue: that of an earlier context at a
   *  change of scope, or this one's own when its view started again. Each item stays until the view
   *  brings it again or passes its place (`offerPassed`). */
  private readonly held = new HeldMail();
  /** The frames delivered since the view started reached the context's activation point. */
  private pastActivation = false;
  /** A change of scope's new context, until the contexts before it handed over: it reads and hands
   *  its host no session mail, and works its role mailboxes. */
  private mailHeld: boolean;
  private draining = false;
  /** The drain loop running now, which a hand-over waits out. */
  private drainDone: Promise<void> = Promise.resolve();
  private hostWaiting = false;
  /** An inherited read went while items of the context's own order were queued for the host's
   *  wait, and the drain has handed no item over since (`sendInherited`). */
  private readInWait = false;
  /** The items of the context's own order the drain started and has not finished, in order. */
  private started: Started[] = [];
  /** Each queued item's step, decided once (`stepOf`). */
  private readonly steps = new WeakMap<Work, Step>();
  /** Wakes the drain loop that waits on its first started item, once an item is queued. */
  private wake: (() => void) | undefined;
  /** The withheld gap items counted of the catch-up read that brought them, not yet told to the
   *  host. */
  private withheld: { readonly requestId: string; count: number } | undefined;
  /** The context hands its host items; a change of scope or a return to the legacy path takes
   *  its handler away. */
  private handing = true;
  /** How many changes of the session's scope are under way (`NATIVE_SCOPE_CHANGING`). */
  private scopeChanges = 0;
  /** The `handle` and `reportGap` calls the host has not answered, which a handover waits for. */
  private readonly openCalls = new Set<Promise<unknown>>();
  /** The report of a challenge over this context, registered before in this run, that the host has
   *  not saved. */
  private unsavedChallenge: NativeGapReport | undefined;
  /** Settles once the context stopped. */
  private readonly halted = Promise.withResolvers<void>();
  /** The one handover of the context, once a change of scope or a return to the legacy path asked
   *  for it. */
  private handover: Promise<HandedOver> | undefined;
  /** The handover stopped the context but for its role receipts, and no operation has taken its
   *  hold yet. */
  private handedOver = false;
  private readonly scoped: ScopedStart | undefined;
  /** Settles once the first registration is answered, or the session stopped first. */
  private readonly firstRegistration = Promise.withResolvers<void>();
  /** The context was registered in this run. */
  private wasRegistered = false;
  private readonly controlDrops = zeroCounts(AGENT_STREAM_CONTROL_DROP_REASONS);
  private readonly refusedCases = zeroCounts(AGENT_INPUT_REFUSAL_CASES);
  private envelopeRefused = 0;
  private forgedSource = 0;
  private newerFormat = 0;
  /** The orders (`orderOf`) parked behind a copy only a newer reader reads, which the host was
   *  told of. */
  private readonly parked = new Set<string>();
  private readonly deadLetterRefusals = zeroCounts(DEAD_LETTER_REFUSALS);
  private readonly deadLetterHolds = zeroCounts(DEAD_LETTER_HOLDS);
  /** The copies whose held dead letter was logged, by mailbox, stream identity and sequence. */
  private readonly loggedHolds = new Set<string>();
  private presenceFailures = 0;
  /** The presence each put writes, made once at the start (`presenceEntry`). */
  private presence: PresenceEntry | undefined;
  private positionWriteFailures = 0;
  private positionReadFailures = 0;

  constructor(options: NativeSessionOptions, scoped?: ScopedStart) {
    this.scoped = scoped;
    this.mailHeld = scoped !== undefined;
    // A caller that waits for the registration reads its failure there; no other caller does.
    this.firstRegistration.promise.catch(() => {});
    this.options = options;
    this.session = options.session;
    this.context = tokenAnswerContextId(options.tokenAnswer, options.session);
    this.admissionProfile = {
      profile: options.tokenAnswer.admission_profile,
      version: options.tokenAnswer.admission_profile_version,
    };
    this.clock = options.clock;
    this.periods = options.periods;
    this.host = options.host;
    this.ownMailbox = sessionMailboxSubject(this.session, this.context);
    this.roles = new RoleMailboxes({
      session: this.session,
      clientInstanceId: options.presence.clientInstanceId ?? "",
      bound: options.liveBuffer,
      page: options.rolePage,
      newRequestId: () => randomId128(options.random),
    });
    // No stream identity is held before the first tail answer, which resumes the reads the start
    // options' roles owe.
    this.roles.pause();
    for (const claimed of options.roles ?? []) {
      const held = this.roles.granted(claimed);
      if (held === undefined) continue;
      this.awaitHandovers(held);
      this.roles.hold(held);
    }
    const { promise, resolve } = Promise.withResolvers<NativeSessionEnd>();
    this.ended = promise;
    this.endWith = resolve;
  }

  counters(): NativeSessionCounters {
    return {
      frames: this.acceptance?.counters() ?? zeroCounts(FRAME_DROP_REASONS),
      inbox: this.inbox?.counters() ?? zeroCounts(INBOX_DROP_REASONS),
      control: { ...this.controlDrops },
      refused: { ...this.refusedCases },
      envelopeRefused: this.envelopeRefused,
      forgedSource: this.forgedSource,
      newerFormat: this.newerFormat,
      deadLetterRefusals: { ...this.deadLetterRefusals },
      deadLetterHolds: { ...this.deadLetterHolds },
      roles: this.roles.counters(),
      receipts: this.receipts?.counters() ?? zeroCounts(ROLE_RECEIPT_COUNTERS),
      presenceFailures: this.presenceFailures,
      positionWriteFailures: this.positionWriteFailures,
      positionReadFailures: this.positionReadFailures,
    };
  }

  holdRole(role: string, claimAnswer: string | Uint8Array): void {
    const held = this.roles.granted({ role, claimAnswer });
    if (held === undefined || this.stopped || this.receipts === undefined) return;
    const before = this.roles.holdsOf(role);
    this.awaitHandovers(held);
    const decisions = this.roles.hold(held);
    this.holdReceipts(role, before);
    this.actRoles(decisions);
  }

  /** Ends the receipts of `held`'s role that the contexts before this one owe at an older pair, and
   *  holds back each mailbox it names that this context does not hold yet and that a context before
   *  it still works or owes a receipt for, until that context hands it over. */
  private awaitHandovers(held: HeldRole): void {
    if (this.scoped === undefined) return;
    const { roleHandOver: handOver, roleHeld } = this.scoped;
    roleHeld(held.role, claimPair(held.claim));
    for (const project of Object.keys(held.claim.projects)) {
      const mailbox = roleMailboxSubject(project, held.role);
      if (this.roles.holds(mailbox)) continue;
      const handover = handOver(mailbox);
      if (handover === undefined) continue;
      this.roles.holdBack(mailbox);
      void handover.then(() => {
        if (!this.stopped) this.actRoles(this.roles.handedOver(mailbox));
      });
    }
  }

  releaseRole(role: string): void {
    if (this.stopped || this.receipts === undefined) return;
    const before = this.roles.holdsOf(role);
    const decisions = this.roles.release(role);
    this.holdReceipts(role, before);
    this.actRoles(decisions);
  }

  /** Brings the receipt queues of `role` to the mailboxes the role adapter holds now: a mailbox
   *  let go ends its queue, and a mailbox at a new pair ends the earlier pair's queue and starts
   *  its own. */
  private holdReceipts(role: string, before: readonly RoleHold[]): void {
    const receipts = this.receipts as RoleReceipts;
    const held = this.roles.holdsOf(role);
    for (const hold of before) {
      if (!held.some((now) => now.project === hold.project)) receipts.release(hold.project, role);
    }
    for (const hold of held) receipts.hold(hold);
  }

  roleReceiptQueue(project: string, role: string): RoleReceiptQueueView | undefined {
    return this.receipts?.queue(project, role);
  }

  prepareSend(subject: string, body: Uint8Array): PreparedSendResult {
    return (this.sends as NativeSends).prepare(subject, body);
  }

  follow(topics: readonly string[]): Promise<EnvoyContextCommitAnswer> {
    return this.queueChange("follow", topics);
  }

  unfollow(topics: readonly string[]): Promise<EnvoyContextCommitAnswer> {
    return this.queueChange("unfollow", topics);
  }

  async close(): Promise<void> {
    await this.stop({ reason: "closed" });
  }

  /** The end operation's hold of the context (`endNativeSession`): every background step stops
   *  now, the receipt queues a handover left running among them, and only the connection and the
   *  context inbox stay, for the retirement. Undefined when the context had already stopped, or a
   *  handover stopped it and its hold was taken. */
  [NATIVE_CONTEXT_ENDING](): NativeContextEnding | undefined {
    if (!this.halt() && !this.handedOver) return undefined;
    this.handedOver = false;
    this.receipts?.close();
    const client = this.client as CatchupClient;
    return {
      context: this.context,
      clock: this.clock,
      newRequestId: () => client.newRequestId(),
      newChangeId: () => client.newChangeId(),
      retire: (requestId, change) =>
        client.change(client.stageChange("retire", { change }), requestId),
      recheck: (open) => this.recheckHeld(open),
      close: () => this.release({ reason: "ended" }),
      suspend: () => this.release({ reason: "closed" }),
    };
  }

  [NATIVE_SCOPE_CHANGING](underWay: boolean): void {
    this.scopeChanges += underWay ? 1 : -1;
  }

  [NATIVE_CONTEXT_HANDOVER](
    limit: Promise<void> = this.sleep(HANDOVER_HEARTBEATS * this.periods.heartbeatMs)
  ): Promise<HandedOver> {
    this.handover ??= this.handOver(limit);
    return this.handover;
  }

  /**
   * The context's handover to a change of scope's new context or to the legacy path. It hands its
   * host nothing more and waits for every open host call, whose answer counts here: a `wait`, and
   * a call that ends in an error, leaves its message to whoever takes over. Then the writes and
   * dead letters those answers owe have until `limit`, or the end of the connection, to be
   * durable; one that is not counts as not made. The context then stops but for its role
   * receipts, which go on until `limit`. The counts of withheld copies still queued are told, since
   * no later context counts those copies. What it resolves with is every copy of session mail
   * left, though the stream should still have it, and every gap report the host has not saved.
   */
  private async handOver(limit: Promise<void>): Promise<HandedOver> {
    this.handing = false;
    while (this.openCalls.size > 0) await Promise.allSettled([...this.openCalls]);
    const written = this.drainDone.then(() => this.keeper?.whenDurable());
    await Promise.race([written, limit, this.halted.promise]);
    this.tellWithheld();
    const left = [...this.queue];
    this.handedOver = this.halt(true);
    void limit.then(() => this.receipts?.close());
    for (const work of left) {
      if (work.kind === "withheld") {
        this.host.withheldCopies(this.session, this.context, work.count);
      }
    }
    const items = [
      ...this.held.take(() => true),
      ...left.flatMap((work) => this.heldItem(work) ?? []),
    ];
    const unsaved = this.unsavedChallenge === undefined ? [] : [this.unsavedChallenge];
    return {
      mail: items.filter(({ accepted }) => isAcceptedCopy(accepted)),
      // A role mailbox's gap goes with the mailbox, whose next reader is told of it.
      gaps: [
        ...unsaved,
        ...left.flatMap((work) =>
          work.kind === "gap" && work.report.mailbox !== "role" ? [work.report] : []
        ),
        ...items.flatMap(({ accepted }) =>
          isAcceptedGap(accepted) ? [this.markerReport(accepted)] : []
        ),
      ],
    };
  }

  /** Queue item `work` as session mail to hold: a copy, or a gap marker the host is told of, of a
   *  mailbox of the session or of an ended one it follows, that is not finished. A replay is an
   *  operator's and moves nothing, so none is held. */
  private heldItem(work: Work): HeldItem | undefined {
    if (work.kind !== "frame") return undefined;
    const { accepted } = work;
    const told = isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld";
    if (accepted.replay || this.finished(accepted) || !(isAcceptedCopy(accepted) || told)) {
      return undefined;
    }
    return { accepted, context: work.heldFrom ?? this.context };
  }

  [NATIVE_ROLE_HANDOVER](mailbox: string): Promise<void> | undefined {
    const works = !this.stopped && this.roles.holds(mailbox);
    if (!works && this.receipts?.owes(mailbox) !== true) return undefined;
    return this.halted.promise.then(() => this.receipts?.settled(mailbox));
  }

  [NATIVE_ROLE_HELD](role: string, pair: RoleEpochPair): void {
    this.receipts?.heldLater(role, pair);
  }

  [NATIVE_RECEIPTS_SETTLED](): Promise<void> {
    return this.halted.promise.then(() => this.receipts?.settled());
  }

  /** A change of scope's new context takes what each context before it left, and reads its merged
   *  view from now on. It tells the host the gaps they had not saved first, ahead of any mail, as
   *  gaps of its own, so each is told again until it is saved. */
  takeOver(left: readonly HandedOver[]): void {
    this.held.keep(left.flatMap(({ mail }) => mail));
    this.queue.push(
      ...left.flatMap(({ gaps }) => gaps).map((report) => ({ kind: "gap", report }) as const)
    );
    this.mailHeld = false;
    if (this.stopped) return;
    this.pastActivation = this.acceptance?.activated() === true;
    this.offerEarlierStreams();
    if (this.startPairChecked) this.offerInherited();
    if (this.catchupAgain) this.requestCatchup();
    this.drain();
    this.sendInherited();
  }

  /** Resolves once the context's first registration is answered; rejects when the registration
   *  is refused or the session stops first. */
  registeredOnce(): Promise<void> {
    return this.firstRegistration.promise;
  }

  /** Steps 1 to 3; the rest runs on from there. */
  async start(): Promise<void> {
    const { options, periods } = this;
    // The presence is refused here, before any dial, when the codec would refuse it.
    this.presence = presenceEntry(this.session, options.presence);
    const dialClock: NatsDialClock = {
      now: () => this.clock.now(),
      sleep: (ms) => this.sleep(ms),
      arm: (ms, expire) => this.clock.setTimer(ms, expire),
    };
    const checkOpen = () => {
      if (this.stopped) throw new Error("the session stopped before it started");
    };
    const connection = await connectNats(
      options.connect ?? natsConnect,
      {
        maxReconnectAttempts: -1,
        ...options.connection,
        reconnectTimeWait: periods.reconnectMs,
        inboxPrefix: sessionReplyPrefix(this.session, this.context),
      },
      options.dialPlan ?? NATS_DIAL_PLAN,
      { clock: dialClock }
    );
    this.connection = connection;
    try {
      checkOpen();
      // The inbox's subscription goes out before the position read on the same connection, so
      // the server holds it when the read's answer comes.
      const inbox = new ContextInbox({
        connection,
        session: this.session,
        context: this.context,
        clock: this.clock,
        random: options.random,
      });
      this.inbox = inbox;
      this.client = new CatchupClient({
        inbox,
        session: this.session,
        context: this.context,
        periods,
        random: options.random,
      });
      this.sends = new NativeSends({
        inbox,
        client: this.client,
        periods,
        random: options.random,
        open: () => !this.stopped,
      });
      this.keeper = new PositionKeeper({
        store: natsPositionStore(inbox, this.session, this.context, periods),
        mailboxSubject: this.ownMailbox,
        clock: this.clock,
        periods,
        onWriteError: () => {
          this.positionWriteFailures += 1;
        },
      });
      this.receipts = new RoleReceipts({
        session: this.session,
        transport: inboxRoleServiceTransport(inbox, this.session, this.context, periods),
        clock: this.clock,
        periods,
        onCommitted: (hold, position) => this.actRoles(this.roles.committed(hold, position)),
      });
      for (const hold of this.roles.holdsOf()) this.receipts.hold(hold);
      const position = await this.loadPosition(connection);
      checkOpen();
      this.acceptance = new FrameAcceptance({
        session: this.session,
        context: this.context,
        ...(position.mailbox_stream_id === undefined
          ? {}
          : {
              position: {
                mailboxStreamId: position.mailbox_stream_id,
                seq: BigInt(position.mailbox_seq),
                ...(position.activated === true
                  ? { activated: positionRegistration(position) as RegistrationPair }
                  : {}),
              },
            }),
        bound: options.liveBuffer,
        heldRole: (mailbox) => this.roles.holds(mailbox),
      });
      this.subscriptions.push(
        connection.subscribe(sessionLiveSubject(this.session, this.context), {
          callback: (error, message) => {
            if (error === null) this.receiveLive(message);
          },
        }),
        connection.subscribe(agentStreamControlSubject(this.session), {
          callback: (error, message) => {
            if (error === null) this.receiveControl(message);
          },
        })
      );
      await connection.flush();
      checkOpen();
      const { source } = position;
      this.host.savedSourcePlace(
        this.session,
        this.context,
        source === undefined
          ? undefined
          : { streamId: source.streamId, sequence: BigInt(source.seq) }
      );
    } catch (error) {
      await this.stop({ reason: "failed", error });
      // A stop during the dial had no connection to close.
      await connection.close().catch(() => {});
      throw error;
    }
    served.set(servedKey(this.session, this.context), this);
    void this.watchConnection(connection);
    void this.registerAndRun();
  }

  /** Step 2: the context's position, read and confirmed again after each read or confirming write
   *  the store does not answer, until one is confirmed or the connection closes. */
  private async loadPosition(connection: NatsConnection): Promise<PositionDraft> {
    const keeper = this.keeper as PositionKeeper;
    for (;;) {
      try {
        return await keeper.load();
      } catch (error) {
        const outage = error instanceof PositionReadFailed || error instanceof PositionUnconfirmed;
        if (!outage || this.stopped || connection.isClosed()) throw error;
        this.positionReadFailures += 1;
        await this.sleep(this.periods.unavailableRetryMs);
        if (this.stopped || connection.isClosed()) throw error;
      }
    }
  }

  // ---- the connection ----

  private async watchConnection(connection: NatsConnection): Promise<void> {
    void connection.closed().then((error) => {
      if (!this.stopped) {
        void this.stop({
          reason: "failed",
          error: error ?? new Error("the NATS connection closed"),
        });
      } else {
        // The receipt queues a handover left running can send nothing more.
        this.receipts?.close();
      }
    });
    for await (const status of connection.status()) {
      if (this.stopped) return;
      if (status.type === "disconnect") {
        // nats.js reports the loss before it dials again, so no frame of the next connection
        // reaches the acceptance machine while it still holds this connection's identity.
        this.acceptance?.disconnected();
        this.roles.pause();
      } else if (status.type === "reconnect") {
        // nats.js has subscribed again; the flush confirms it before a tail answer may decide a
        // frame.
        connection
          .flush()
          .then(() => {
            if (this.stopped) return;
            if (this.registered && this.acceptance !== undefined) {
              this.act(this.acceptance.connected());
            }
            this.receipts?.reconnected();
          })
          .catch(() => {});
      }
    }
  }

  private receiveLive(message: Msg): void {
    if (this.stopped || this.acceptance === undefined) return;
    const headers = headerEntries(message.headers);
    this.act(
      this.acceptance.receive({
        subject: message.subject,
        ...(headers.length === 0 ? {} : { headers }),
        ...(message.reply === undefined || message.reply === "" ? {} : { reply: message.reply }),
        payload: message.data,
      })
    );
  }

  private receiveControl(message: Msg): void {
    if (this.stopped) return;
    let value: unknown;
    try {
      value = JSON.parse(wireText(message.data));
    } catch {
      this.controlDrops.not_json += 1;
      return;
    }
    const reply = message.reply;
    if (reply === undefined || reply === "") {
      if (isExactControl(value, "watch")) this.options.onAgentStreamControl({ type: "watch" });
      else this.controlDrops.replyless_not_watch += 1;
      return;
    }
    const connection = this.connection as NatsConnection;
    const respond = (answer: string | Uint8Array) => connection.publish(reply, answer);
    if (isExactControl(value, "replay")) {
      this.options.onAgentStreamControl({ type: "replay", respond });
      return;
    }
    const history = parseAgentStreamHistoryRequest(value);
    if (history !== null) {
      this.options.onAgentStreamControl({ type: "history", request: history, respond });
      return;
    }
    const interrupt = parseAgentStreamInterrupt(value);
    if (interrupt !== null) {
      this.options.onAgentStreamControl({ type: "interrupt", request: interrupt, respond });
      return;
    }
    this.controlDrops.request_not_decoded += 1;
  }

  // ---- registration ----

  /** Step 4, then step 5 and the heartbeat and presence. */
  private async registerAndRun(): Promise<void> {
    try {
      const retirement = this.scoped?.retirement;
      if (retirement !== undefined) await this.finishRetirement(retirement);
      if (!(await this.register())) {
        this.firstRegistration.reject(new Error("the session stopped before it was registered"));
        return;
      }
      this.firstRegistration.resolve();
      this.wasRegistered = true;
      this.registered = true;
      this.act((this.acceptance as FrameAcceptance).connected());
      this.writePresence();
      this.every(this.periods.heartbeatMs, () => {
        if (this.registered) void this.sendTail();
      });
      this.every(this.periods.presenceMs, () => this.writePresence());
      this.drain();
    } catch (error) {
      this.firstRegistration.reject(error);
      await this.stop({ reason: "failed", error });
    }
  }

  /** Sends retirement `change` of this context, which an earlier run of it sent, again under its
   *  change id until the catch-up service answers it for good: until then it can still take effect,
   *  and would retire what this run registers. */
  private async finishRetirement(change: RandomId128): Promise<void> {
    const client = this.client as CatchupClient;
    const staged = client.stageChange("retire", { change });
    const requestId = client.newRequestId();
    while (!this.stopped) {
      const outcome = await client.change(staged, requestId);
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) return;
          await this.sleep(reply.refusal.retry_after_ms);
          break;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          return;
      }
    }
  }

  /**
   * Registers the context with its follow set (the host's `follows()` at the first registration):
   * one change, whose change id every retry sends again, sending the same request again after each
   * retry refusal's interval and after a lost answer, so a retry is the same registration. A
   * challenge, `challenged` or one the registration is answered with, is settled with the host
   * first (`settleChallenge`), and the registration then goes again under a new change id with
   * `acknowledges` set to its binding. A registration refused `registration_moved` goes again under
   * a new change id once a flagged tail check decides how (`movedRead`). False when the context
   * closed first, or `open` (that the session has not stopped, unless given) turned false.
   */
  private async register(
    open: () => boolean = () => !this.stopped,
    challenged?: EnvoyContextChallenge
  ): Promise<boolean> {
    const client = this.client as CatchupClient;
    const { scope, read_only, projects } = this.options.tokenAnswer;
    const topics = this.follows ?? [...(await this.host.follows())];
    let challenge = challenged;
    for (;;) {
      const settled =
        challenge === undefined ? undefined : await this.settleChallenge(challenge, topics, open);
      if (settled === "closed") return false;
      const staged = client.stageChange("register", {
        change: client.newChangeId(),
        scope,
        read_only,
        projects,
        topics,
        ...(challenge === undefined ? {} : { acknowledges: challenge.challenge }),
      });
      if (settled === "new") this.ownCreationRecord = true;
      const registered = await this.registerChange(staged, topics, open);
      if (typeof registered === "boolean") return registered;
      challenge = registered.challenge;
    }
  }

  /**
   * Sends registration `staged` until it is answered: again after a retry refusal's interval and
   * after a lost answer. True once it is registered; the challenge the next registration
   * acknowledges, the one this one was answered with or the one `movedRead` read, or none where
   * `movedRead` found the context registered or gone; false when the context closed or `open`
   * turned false first.
   */
  private async registerChange(
    staged: ContextChange<"register">,
    topics: readonly string[],
    open: () => boolean
  ): Promise<boolean | { readonly challenge?: EnvoyContextChallenge }> {
    const client = this.client as CatchupClient;
    const requestId = client.newRequestId();
    for (;;) {
      if (!open()) return false;
      const outcome = await client.change(staged, requestId);
      // An answer that comes once the session stopped, or once the end began, registers nothing.
      if (!open()) return false;
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if ("challenge" in reply) return { challenge: reply.challenge };
          if (!("result" in reply)) {
            if ("refusal" in reply && reply.refusal.refused === "registration_moved") {
              return this.movedRead(open);
            }
            if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) {
              throw new RefusedRequest("register", changeRefusalWord(reply));
            }
            await this.sleep(reply.refusal.retry_after_ms);
            break;
          }
          this.follows = topics;
          this.acceptedTopics = topics;
          this.takeRegistration(reply.result);
          return true;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          return false;
      }
    }
  }

  /**
   * What the registration after one refused `registration_moved` acknowledges, read from a tail
   * check flagged `registration_set`: the check's challenge, or none where it finds the context
   * registered or is refused `retired` or `unknown`, so that registration goes under the rules of
   * the class catch-up finds then. The check is sent again after a retry refusal's or no
   * responder's interval and at once after a lost answer. False when the context closed or `open`
   * turned false first. It goes on the client alone, not through `sendTail`, whose challenge
   * would start a second registration.
   */
  private async movedRead(
    open: () => boolean
  ): Promise<false | { readonly challenge?: EnvoyContextChallenge }> {
    const client = this.client as CatchupClient;
    for (;;) {
      if (!open()) return false;
      const outcome = await client.send("tail", client.newRequestId(), { registration_set: true });
      if (!open()) return false;
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if ("challenge" in reply) return { challenge: reply.challenge };
          if ("result" in reply || isContextGone(reply.refusal)) return {};
          if (!isRetryRefusal(reply.refusal)) throw new RefusedRequest("tail", reply.refusal.code);
          await this.sleep(reply.refusal.retry_after_ms);
          break;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          return false;
      }
    }
  }

  /**
   * The host's part of `challenge` before the context registers again. A challenge over the
   * creation record of the context's own acknowledged registration (`ownCreationRecord`) gets
   * neither a question nor a report. Over any other missing head the host is asked `contextIsNew`
   * with the challenge's `generation_seen`, and `new` ends it with no report. Any other challenge,
   * and one the host answers `known`, is reported (`challengeReport`) until the host answers
   * `applied` or `already-applied`, and the gap is then written to the position. A call answered
   * `wait`, that throws or that gets no answer within `hostAnswerWaitMs` is asked again after
   * `hostRetryMs`. `closed` once `open` turned false.
   */
  private async settleChallenge(
    challenge: EnvoyContextChallenge,
    topics: readonly string[],
    open: () => boolean
  ): Promise<"new" | "settled" | "closed"> {
    const binding = challenge.challenge;
    const head = missingHead(binding);
    if (head === "creation" && this.ownCreationRecord) return "settled";
    if (head !== undefined) {
      for (;;) {
        const answer = await this.askHost(() =>
          this.host.contextIsNew(this.session, this.context, challenge.generation_seen)
        );
        if (!open()) return "closed";
        if (answer === "new") return "new";
        if (answer === "known") break;
        await this.sleep(this.periods.hostRetryMs);
        if (!open()) return "closed";
      }
    }
    const report = this.challengeReport(binding, topics);
    if (this.wasRegistered) this.unsavedChallenge = report;
    for (;;) {
      const answer = await this.askHost(() => this.host.reportGap(report));
      if (!open()) return "closed";
      if (answer === "applied" || answer === "already-applied") break;
      await this.sleep(this.periods.hostRetryMs);
      if (!open()) return "closed";
    }
    this.unsavedChallenge = undefined;
    const keeper = this.keeper as PositionKeeper;
    const mailboxStreamId = keeper.current().mailbox_stream_id;
    if (!this.stopped && mailboxStreamId !== undefined) {
      await keeper.commit({ type: "gap", mailboxStreamId });
    }
    return "settled";
  }

  /** The report of a challenge over `binding`: `context_retired` from its retirement pair, or
   *  `context_unknown`, keyed by the binding's record key, with the reload list of `topics`, the
   *  follow set the registration after it carries. */
  private challengeReport(
    binding: EnvoyContextBinding,
    topics: readonly string[]
  ): NativeGapReport {
    const report = {
      session: this.session,
      mailbox: "context",
      ctx: this.context,
      recordKey: contextGapRecordKey(this.context, gapChallengeRecordKey(binding)),
      reload: issueReloadHints(topics),
    } as const;
    const { retirement } = binding;
    return binding.reason === "retired" && retirement !== undefined
      ? {
          ...report,
          kind: "context_retired",
          retirementSeq: BigInt(retirement.seq),
          retirementStream: retirement.stream,
        }
      : { ...report, kind: "context_unknown" };
  }

  /** What `call` answers, or undefined when it throws or gets no answer within
   *  `hostAnswerWaitMs`, or the session stops first. */
  private askHost<T>(call: () => Promise<T>): Promise<T | undefined> {
    const { promise, resolve } = Promise.withResolvers<T | undefined>();
    const done = (answer: T | undefined) => {
      this.sleepers.delete(unanswered);
      this.timers.delete(cancel);
      cancel();
      resolve(answer);
    };
    const unanswered = () => done(undefined);
    this.sleepers.add(unanswered);
    const cancel = this.clock.setTimer(this.periods.hostAnswerWaitMs, unanswered);
    this.timers.add(cancel);
    Promise.resolve()
      .then(call)
      .then(done, () => done(undefined));
    return promise;
  }

  /**
   * The context's head holds no registration: `challenge`, a tail check's, or a refusal `retired`
   * or `unknown`, whose registration then meets its challenge. It hands its host nothing more
   * until it is registered again (`register`), and a change waits behind that (`recovery`).
   */
  private recover(challenge?: EnvoyContextChallenge): void {
    if (this.recovery !== undefined || this.stopped) return;
    this.registered = false;
    this.recovery = this.register(() => !this.stopped, challenge)
      .then((done) => {
        if (!done) return;
        this.registered = true;
        this.act((this.acceptance as FrameAcceptance).connected());
        this.drain();
      })
      .catch((error: unknown) => this.stop({ reason: "failed", error }))
      .finally(() => {
        this.recovery = undefined;
      });
  }

  /** What the host can read again from Dispatch for a gap of the context's own: the issue state
   *  the follows applied now name, never a change still pending. */
  private reloadHints(): NativeReloadState {
    return issueReloadHints(this.follows ?? []);
  }

  /**
   * Sends tail checks through `send` until one is answered with the tail, a challenge, or a
   * refusal `retired` or `unknown`: again at once after a lost answer, and after the interval of a
   * retry refusal or of no responder. Undefined when `send` sends nothing (the session stopped),
   * the context closed, or the check was refused with another word.
   */
  private async tailDecides(
    send: () => Promise<CatchupOutcome<"tail"> | undefined>
  ): Promise<CatchupReply<"tail"> | undefined> {
    for (;;) {
      const outcome = await send();
      if (outcome === undefined) return undefined;
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if (!("refusal" in reply) || isContextGone(reply.refusal)) return reply;
          if (!isRetryRefusal(reply.refusal)) return undefined;
          // `sendTail` waits out the interval of its own checks.
          if (this.tailHold === undefined) await this.sleep(reply.refusal.retry_after_ms);
          break;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          return undefined;
      }
    }
  }

  // ---- changes of the follow set ----

  /** Later opposite calls must guard an older resend even while they wait behind that call. */
  private queueChange(
    verb: NativeChangeVerb,
    topics: readonly string[]
  ): Promise<EnvoyContextCommitAnswer> {
    const requested = [...topics];
    const pending: PendingChange = { verb, topics: requested, desiredTopics: requested };
    for (const earlier of this.pendingChanges) {
      if (earlier.verb !== verb) {
        earlier.desiredTopics = earlier.desiredTopics.filter((topic) => !requested.includes(topic));
      }
    }
    this.pendingChanges.add(pending);
    const change = this.changes
      .then(() => this.applyChange(pending))
      .finally(() => this.pendingChanges.delete(pending));
    this.changes = change.catch(() => {});
    return change;
  }

  private async applyChange(pending: PendingChange): Promise<EnvoyContextCommitAnswer> {
    const { verb } = pending;
    let topics = pending.topics;
    let knownCommit: EnvoyContextCommitAnswer | undefined;
    await this.firstRegistration.promise;
    const client = this.client as CatchupClient;
    let staged = client.stageChange(verb, { change: client.newChangeId(), topics });
    for (;;) {
      await this.recovery;
      if (this.stopped) throw stoppedBefore(verb);
      const outcome = await client.change(staged, client.newRequestId());
      if (this.stopped) throw stoppedBefore(verb);
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if ("result" in reply) {
            knownCommit = reply.result;
            if (await this.applyCommit(verb, topics, reply.result)) return reply.result;
            topics = pending.desiredTopics;
            if (topics.length === 0) return reply.result;
            staged = client.stageChange(verb, { change: client.newChangeId(), topics });
            break;
          }
          if ("serviceError" in reply) throw new NativeChangeRefused(verb, reply);
          const { refusal } = reply;
          if (refusal.refused === "retired" || refusal.refused === "unknown") {
            const registered = await this.recheck();
            if (refusal.refused === "unknown" && registered) {
              topics = pending.desiredTopics;
              if (topics.length === 0) {
                if (knownCommit !== undefined) return knownCommit;
                throw new NativeChangeRefused(verb, reply);
              }
              staged = client.stageChange(verb, { change: client.newChangeId(), topics });
            }
          } else if (isRetryChangeRefusal(refusal)) await this.sleep(refusal.retry_after_ms);
          else throw new NativeChangeRefused(verb, reply);
          break;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          throw stoppedBefore(verb);
      }
    }
  }

  /**
   * Applies `commit` once no registration again is under way: such a registration sends the
   * follow set it read at its start, and its answer, a retry's after a lost answer included, puts
   * that set back, so a commit applied while it is under way would be lost. A commit under the
   * registration the position holds is applied, and so is one under a registration a tail check
   * names in force, as another instance of the session made it, which becomes the context's by
   * that check's answer (`takeTailRegistration`): only it carries the first watermark, which
   * catch-up lowers to an older stored position's. False, with nothing applied, for a
   * commit under any other registration: a later registration replaced the follow set without the
   * change, so the change is in force on no registration and its pair is not the context's.
   */
  private async applyCommit(
    verb: NativeChangeVerb,
    topics: readonly string[],
    commit: EnvoyContextCommitAnswer
  ): Promise<boolean> {
    for (;;) {
      while (this.recovery !== undefined) await this.recovery;
      if (this.stopped) throw stoppedBefore(verb);
      const position = (this.keeper as PositionKeeper).current();
      if (
        position.registration_seq === commit.registration_seq &&
        position.registration_stream === commit.registration_stream
      ) {
        this.applied(verb, topics);
        return true;
      }
      const reply = await this.tailDecides(() => this.sendTail());
      if (this.recovery !== undefined) continue;
      if (this.stopped) throw stoppedBefore(verb);
      if (reply === undefined || !("result" in reply)) return false;
      const { registration } = reply.result;
      if (
        registration.seq !== commit.registration_seq ||
        registration.stream !== commit.registration_stream
      ) {
        return false;
      }
      this.takeTailRegistration(reply.result);
      this.applied(verb, topics);
      return true;
    }
  }

  private async recheck(): Promise<boolean> {
    const reply = await this.tailDecides(() => this.sendTail());
    if (reply !== undefined && "result" in reply) this.takeTailRegistration(reply.result);
    await this.recovery;
    return reply !== undefined && "result" in reply;
  }

  /** The registration a tail check named in force, where it is of another pair than the
   *  position's, becomes the context's (`takeRegistration`), and its merged view is read again;
   *  false where it is of the position's own pair. */
  private takeTailRegistration(result: CatchupTailResult): boolean {
    if (!this.namesAnotherPair(result)) return false;
    this.takeRegistration(tailRegistrationAnswer(result.registration, result.mailbox_stream_id));
    this.requestCatchup();
    return true;
  }

  /** Whether the tail answer `result` names another registration in force than the position's. */
  private namesAnotherPair(result: CatchupTailResult): boolean {
    const { seq, stream } = result.registration;
    return !sameRegistration(positionRegistration((this.keeper as PositionKeeper).current()), {
      registration_seq: seq,
      registration_stream: stream,
    });
  }

  /**
   * The start's tail answer, where it names another pair than the position's: the position takes
   * that pair as a tail check's registration does (`takeRegistration`), with its first watermark,
   * `read_seq` 0, no `activated` and the `mailbox_seq` it held, before the context reads anything,
   * since the answer decides frames only once this has run.
   */
  private takeStartPair(result: CatchupTailResult): void {
    if (!this.namesAnotherPair(result)) return;
    this.takeRegistration(tailRegistrationAnswer(result.registration, result.mailbox_stream_id));
  }

  /** An applied change: the follow set takes its topics. */
  private applied(verb: NativeChangeVerb, topics: readonly string[]): void {
    const held = this.follows ?? [];
    this.follows =
      verb === "follow"
        ? [...held, ...topics.filter((topic) => !held.includes(topic))]
        : held.filter((topic) => !topics.includes(topic));
  }

  /**
   * `answer` names the registration in force from now on: the position takes its pair and its
   * first watermark under the identity `answer` names, and a pair other than the position's starts
   * `read_seq` again at 0, with no `activated`, and reads the merged view again, up to that
   * registration's marker stored above the `mailbox_seq` the position keeps. A pair the position
   * holds, an equal registration's or a retry's, writes nothing and keeps `read_seq`, the
   * watermark and `activated`, which the start's tail answer takes (`FrameAcceptance`).
   */
  private takeRegistration(answer: RegistrationAnswer): void {
    const keeper = this.keeper as PositionKeeper;
    const before = keeper.current();
    const unchanged =
      before.mailbox_stream_id === answer.mailbox_stream_id &&
      before.registration_seq === answer.commit.registration_seq &&
      before.registration_stream === answer.commit.registration_stream;
    keeper.apply({ type: "identity", mailboxStreamId: answer.mailbox_stream_id });
    if (!unchanged) {
      keeper.apply({ type: "registration", answer });
      this.viewStarted();
    }
    const acceptance = this.acceptance as FrameAcceptance;
    acceptance.registered(
      answer.commit,
      answer.mailbox_stream_id,
      BigInt(keeper.current().mailbox_seq)
    );
    // The merged view starts again from `read_seq`, however far the context accounted for the
    // stream before.
    if (!acceptance.activated()) this.accountedThrough = undefined;
  }

  /**
   * A retirement of this held context, refused `retired` or `unknown` while its session runs on in
   * another context (a change of scope's step 4, `retireContext`): the tail check first, on the
   * context's own connection. A challenge, or a refusal `retired` or `unknown`, registers the
   * context again with its follow set as `register` does, its challenge settled with the host
   * first; a check answered with the tail does neither. True once the retirement may be sent again;
   * false when the context closed first, the registration was refused, the host failed or `open`
   * turned false.
   */
  private async recheckHeld(open: () => boolean): Promise<boolean> {
    const client = this.client as CatchupClient;
    try {
      const reply = await this.tailDecides(() => client.send("tail", client.newRequestId(), {}));
      if (reply === undefined || !open()) return false;
      if ("result" in reply) return true;
      return await this.register(open, "challenge" in reply ? reply.challenge : undefined);
    } catch {
      return false;
    }
  }

  // ---- the frame-acceptance decisions ----

  private act(decisions: readonly FrameDecision[]): void {
    for (const decision of decisions) {
      switch (decision.type) {
        case "buffer":
          break;
        case "start_tail_read":
          if (!this.tailScheduled) void this.sendTail();
          break;
        case "drop":
          if (
            decision.reason === "repeat" &&
            decision.subject !== undefined &&
            parseSessionMailboxSubject(decision.subject)?.sid === this.session
          ) {
            this.keeper?.apply({ type: "duplicate" });
          }
          break;
        case "deliver":
          this.offerPassed(decision.frame, decision.activated);
          this.queueGapBefore(decision.frame);
          this.countWithheld(decision.frame);
          this.queue.push({
            kind: "frame",
            accepted: decision.frame,
            activated: decision.activated,
            pairCheck: decision.pairCheck === true,
            viewAgain: decision.viewAgain === true,
          });
          break;
        case "gap_again":
          this.queueGapBefore(decision.frame);
          break;
        case "role":
          this.actRoles(this.roles.receive(decision.frame, decision.bytes));
          break;
        case "stream_replaced":
          this.streamReplaced(decision.current);
          break;
        case "read_gap":
          this.requestCatchup();
          break;
        case "catchup_chain_break":
          if (this.attempt?.id === decision.requestId) {
            this.attempt = undefined;
            this.requestCatchup();
          }
          break;
        case "buffer_overflow":
          this.attempt = undefined;
          this.requestCatchup();
          break;
        case "role_discarded":
          this.actRoles(this.roles.discarded(decision.mailbox, decision.sequence));
          break;
        case "merged_read":
          this.requestCatchup();
          break;
        case "inherited_end":
          this.inheritedEnded(decision.requestId, decision.cause);
          break;
      }
    }
    this.checkAttempt();
    this.drain();
    this.sendInherited();
  }

  // ---- held mail ----

  /**
   * The view brought `accepted`: it takes the place of the held item it is, one the host was
   * already offered and has not taken among them, and every held item whose place it passed is
   * queued before it. A merged read passes the items of every mailbox of the session up to the
   * activation point; past that a frame passes its own mailbox's alone, and the rest wait for the
   * read's end. An inherited read passes those of the ended session it reads.
   */
  private offerPassed(accepted: AcceptedFrame, activated: boolean): void {
    if (accepted.replay) return;
    this.held.brought(accepted);
    this.queue = this.queue.filter(
      (work) =>
        work.kind !== "frame" ||
        work.heldFrom === undefined ||
        this.started.some((started) => started.work === work) ||
        !sameItem(work.accepted, accepted)
    );
    const { frame } = accepted;
    const predecessor = this.predecessorOf(accepted);
    const ownAlone = predecessor === undefined && this.pastActivation;
    if (activated) this.pastActivation = true;
    this.offerHeld(
      (held) =>
        held.frame.mailbox_stream_id === frame.mailbox_stream_id &&
        held.frame.sequence < frame.sequence &&
        this.predecessorOf(held) === predecessor &&
        (!ownAlone || held.frame.subject === frame.subject)
    );
  }

  /** Queues each held item `passed` takes that this context's view admits; the others end here,
   *  since the view left their places out. */
  private offerHeld(passed: (accepted: AcceptedFrame) => boolean): void {
    for (const item of this.held.take(passed)) {
      const admitted = viewAdmits(item, {
        session: this.session,
        context: this.context,
        mailbox: this.ownMailbox,
        tokenAnswer: this.options.tokenAnswer,
        acceptedTopics: this.acceptedTopics,
      });
      if (!admitted) continue;
      this.queue.push({
        kind: "frame",
        accepted: item.accepted,
        activated: false,
        pairCheck: false,
        viewAgain: false,
        heldFrom: item.context,
      });
    }
  }

  /** Offers every held item of a stream other than the one the position counts in: no read of this
   *  stream brings it by its place, and it moves no position. */
  private offerEarlierStreams(): void {
    const { mailbox_stream_id } = (this.keeper as PositionKeeper).current();
    this.offerHeld((held) => held.frame.mailbox_stream_id !== mailbox_stream_id);
  }

  /** Offers every held item of an ended session's mailbox once no inherited read is owed or out:
   *  catch-up has nothing more of them to send. */
  private offerInherited(): void {
    if (this.inheritedWanted || this.inherited !== undefined) return;
    this.offerHeld((held) => this.predecessorOf(held) !== undefined);
  }

  /** Queues the retention gap `accepted`'s frame carries before its copy, if it carries one. */
  private queueGapBefore(accepted: AcceptedFrame): void {
    const { frame } = accepted;
    const gap = frame.gap_before;
    if (gap?.first_seq === undefined) return;
    this.queue.push({
      kind: "gap",
      report: sessionGapReport({
        session: this.session,
        subject: frame.subject,
        mailboxStreamId: frame.mailbox_stream_id,
        kind: "retention",
        firstSeq: gap.first_seq,
        reload: this.reloadHints(),
      }),
    });
  }

  /** Counts `accepted` toward the catch-up read that brought it when it is a withheld gap item of
   *  the context's session the context has not passed, whose count the host is told once that read
   *  ends. */
  private countWithheld(accepted: AcceptedFrame): void {
    const { frame, replay } = accepted;
    const request = frame.catchup_request_id;
    if (
      replay ||
      request === undefined ||
      !isAcceptedGap(accepted) ||
      accepted.frame.item.gap.kind !== "withheld" ||
      this.predecessorOf(accepted) !== undefined ||
      this.finished(accepted)
    ) {
      return;
    }
    if (this.withheld?.requestId !== request) {
      this.tellWithheld();
      this.withheld = { requestId: request, count: 0 };
    }
    this.withheld.count += 1;
  }

  /** Queues the count of withheld gap items counted, for the host, after the items. */
  private tellWithheld(): void {
    if (this.withheld === undefined) return;
    this.queue.push({ kind: "withheld", count: this.withheld.count });
    this.withheld = undefined;
  }

  /** The mailbox stream was replaced: the position counts from 0 under the new identity, the
   *  host is told, and the mailbox is read from its first copy. Predecessor progress counts under
   *  an identity too, so the inherited read outstanding and the progress not reported end. */
  private streamReplaced(current: string): void {
    this.keeper?.apply({ type: "identity", mailboxStreamId: current });
    this.accountedThrough = undefined;
    this.attempt = undefined;
    this.inherited = undefined;
    this.predecessorProgress.clear();
    this.offerEarlierStreams();
    this.queue.push({
      kind: "gap",
      report: streamReplacedReport({
        session: this.session,
        subject: this.ownMailbox,
        mailboxStreamId: current,
        reload: this.reloadHints(),
      }),
    });
    this.requestCatchup();
    this.actRoles(this.roles.streamReplaced());
  }

  // ---- the role adapter's decisions ----

  private actRoles(decisions: readonly RoleDecision[]): void {
    for (const decision of decisions) {
      switch (decision.type) {
        case "deliver":
          this.queue.push({ kind: "role_copy", accepted: decision.copy, hold: decision.hold });
          break;
        case "gap":
          this.queue.push({ kind: "gap", report: decision.report });
          break;
        case "drop":
          break;
        case "read":
          this.later(decision.delayed, () => this.readRole(decision.request));
          break;
        case "retry_read":
          this.later(
            true,
            () => this.actRoles(this.roles.retryRead(decision.request)),
            decision.afterMs
          );
          break;
      }
    }
    this.drain();
  }

  /** Runs `run` now or after the role retry interval, preserving a wire interval across timer arms. */
  private later(delayed: boolean, run: () => void, retryAfterMs?: number): void {
    if (retryAfterMs !== undefined) {
      const arm = Math.min(retryAfterMs, NATIVE_TIMER_MAX_MS);
      this.after(arm, () => {
        if (retryAfterMs > arm) this.later(true, run, retryAfterMs - arm);
        else run();
      });
    } else if (delayed) this.after(this.periods.unavailableRetryMs, run);
    else run();
  }

  /**
   * Sends the ordered role read `request` on the context inbox while the role adapter still wants
   * it. While the context holds no stream identity the adapter's reads pause instead, since no
   * frame of the read could be decided before its answer came. An answer under another identity
   * than the one held completes nothing, and the tail check settles which is current.
   */
  private readRole(request: RoleCatchupRequest): void {
    const acceptance = this.acceptance as FrameAcceptance;
    if (this.stopped || !this.roles.reading(request.request)) return;
    if (acceptance.heldIdentity() === undefined) {
      this.roles.pause();
      return;
    }
    let read: Promise<InboxOutcome<RoleCatchupAnswer>>;
    try {
      read = readRoleCatchup(
        this.inbox as ContextInbox,
        this.session,
        this.context,
        request,
        this.periods
      );
    } catch {
      this.actRoles(this.roles.catchupLost(request.request));
      return;
    }
    void read.then((outcome) => {
      if (this.stopped || outcome.type === "closed" || !this.roles.reading(request.request)) {
        return;
      }
      if (outcome.type === "answer") {
        const answer = outcome.value;
        const held = acceptance.heldIdentity();
        if (answer.outcome === "unavailable" || answer.mailbox_stream_id === held) {
          this.actRoles(this.roles.catchupAnswered(answer));
          return;
        }
        if (held !== undefined) void this.sendTail();
      }
      this.actRoles(this.roles.catchupLost(request.request));
    });
  }

  // ---- tail checks ----

  /** Sends a tail check carrying the predecessor progress not yet reported, whose answer
   *  `tailOutcome` takes first, and resolves with what became of it; undefined, sending nothing,
   *  once the session stopped. Inside the interval of a refused check it sends nothing yet, and
   *  resolves with what becomes of the one check that goes once the interval ends. */
  private sendTail(): Promise<CatchupOutcome<"tail"> | undefined> {
    if (this.tailHold !== undefined) {
      this.heldTail ??= this.tailAfterHold();
      return this.heldTail;
    }
    const client = this.client;
    const acceptance = this.acceptance;
    if (this.stopped || client === undefined || acceptance === undefined) {
      return Promise.resolve(undefined);
    }
    const requestId = client.newRequestId();
    acceptance.tailSent(requestId);
    const sentAt = ++this.requestsSent;
    const progress = this.progressReport();
    return client
      .send("tail", requestId, progress.length === 0 ? {} : { progress })
      .then((outcome) => {
        this.tailOutcome(requestId, sentAt, progress, outcome);
        return outcome;
      });
  }

  private async tailAfterHold(): Promise<CatchupOutcome<"tail"> | undefined> {
    for (let hold = this.tailHold; hold !== undefined; hold = this.tailHold) {
      await hold;
      if (this.tailHold === hold) this.tailHold = undefined;
    }
    this.heldTail = undefined;
    return this.sendTail();
  }

  private tailOutcome(
    requestId: RandomId128,
    sentAt: number,
    progress: ProgressReport,
    outcome: CatchupOutcome<"tail">
  ): void {
    const acceptance = this.acceptance;
    if (this.stopped || acceptance === undefined || outcome.type === "closed") return;
    if (outcome.type === "answer" && "result" in outcome.value) {
      const { result } = outcome.value;
      this.reported(progress);
      if (this.registered && !this.startPairChecked) {
        this.startPairChecked = true;
        this.takeStartPair(result);
      }
      this.act(acceptance.tailAnswered(requestId, result));
      if (acceptance.heldIdentity() !== undefined) this.actRoles(this.roles.resume());
      this.tailAnswered(result, sentAt);
      return;
    }
    const lost = acceptance.tailLost(requestId);
    if (outcome.type === "answer" && "challenge" in outcome.value) {
      this.act(lost);
      this.recover(outcome.value.challenge);
      return;
    }
    if (outcome.type === "answer" && "refusal" in outcome.value) {
      const { refusal } = outcome.value;
      if (isRetryRefusal(refusal)) {
        // Held before the loss is acted on, so a tail read the loss starts waits out the interval.
        // A check that another refusal still holds back goes once the later interval ends.
        const held = this.sleep(refusal.retry_after_ms);
        this.tailHold = Promise.all([this.tailHold, held]).then(() => {});
        void this.sendTail();
        this.act(lost);
        return;
      }
      this.act(lost);
      if (isContextGone(refusal)) {
        this.recover();
        return;
      }
      void this.stop({ reason: "failed", error: new RefusedRequest("tail", refusal.code) });
      return;
    }
    this.act(lost);
    this.retryTail(this.periods.unavailableRetryMs);
  }

  /** A tail check got no answer: another after `ms`, unless the context holds its identity, which
   *  the next heartbeat's check serves. */
  private retryTail(ms: number): void {
    if (this.tailScheduled || this.acceptance?.heldIdentity() !== undefined) return;
    this.tailScheduled = true;
    this.after(ms, () => {
      this.tailScheduled = false;
      if (this.acceptance?.heldIdentity() === undefined) void this.sendTail();
    });
  }

  /** The tail answer of the check sent `sentAt`th: a read when the stream's tail passed what the
   *  context accounted for, unless an attempt sent after that check, whose read captures a tail at
   *  least as late, is outstanding, or the view's start again reads next (`startViewAgain`); and
   *  an inherited read when it offers predecessor mail. */
  private tailAnswered(result: CatchupTailResult, sentAt: number): void {
    const keeper = this.keeper as PositionKeeper;
    keeper.apply({ type: "identity", mailboxStreamId: result.mailbox_stream_id });
    if (!this.registered || this.acceptance?.heldIdentity() !== result.mailbox_stream_id) return;
    if (result.predecessor_mail) this.inheritedWanted = true;
    else if (!this.mailHeld) this.offerInherited();
    if (this.viewRestarting) return;
    if (this.accountedThrough === undefined || result.tail_seq > this.accountedThrough) {
      if (this.attempt === undefined || this.attempt.sentAt < sentAt) this.requestCatchup();
    } else if (
      this.attempt === undefined &&
      !this.queue.some((work) => this.orderOf(work) === this.ownMailbox)
    ) {
      // Nothing was stored since the context accounted for the stream: the check itself
      // accounts for the mailbox through its tail.
      keeper.offerWatermark(result.mailbox_stream_id, result.tail_seq, result.tail_at);
    }
    this.drain();
    this.sendInherited();
  }

  // ---- catch-up reads ----

  /** A read of the mailbox from the durable cursor, now or once the outstanding one ends, the
   *  scheduled retry fires, the context is registered and holds the stream's identity. */
  private requestCatchup(): void {
    if (this.stopped) return;
    if (
      !this.registered ||
      this.mailHeld ||
      this.acceptance?.heldIdentity() === undefined ||
      this.attempt !== undefined ||
      this.inherited !== undefined ||
      this.catchupScheduled ||
      this.readGate !== undefined
    ) {
      this.catchupAgain = true;
      return;
    }
    this.startAttempt();
  }

  /**
   * A write that started the merged view again was applied: the read in flight and the accounting
   * queued for it belong to the view before, so neither its frames nor its tail move the new
   * view's position or watermark. The queued frames of the session's mailboxes go with them, each
   * unfinished item held (`held`): the new view's read brings each one the stream still has again,
   * in stored order with the older copies the view before did not hold, and the host's record
   * answers for one whose call is still out, which writes no receipt (`drainQueue`). A replay, a
   * predecessor's frame and a frame of a stream since
   * replaced stay, since that read brings none of them. And no read goes until that write is
   * durable, since catch-up reads the durable record's watermark, and a copy that expired under
   * that write's first watermark is told as a retention gap, never hidden behind the watermark
   * before it.
   */
  private viewStarted(): void {
    this.attempt = undefined;
    const { mailbox_stream_id } = (this.keeper as PositionKeeper).current();
    const before = this.queue;
    this.queue = before.filter((work) => {
      if (work.kind === "accounted" || work.kind === "page_end") return false;
      if (work.kind !== "frame" || work.accepted.replay) return true;
      return (
        work.accepted.frame.mailbox_stream_id !== mailbox_stream_id ||
        this.predecessorOf(work.accepted) !== undefined
      );
    });
    const dropped = before.filter((work) => !this.queue.includes(work));
    this.held.keep(dropped.flatMap((work) => this.heldItem(work) ?? []));
    this.pastActivation = false;
    this.offerEarlierStreams();
    const gate: Promise<void> = (this.keeper as PositionKeeper).whenDurable().then(() => {
      if (this.readGate !== gate) return;
      this.readGate = undefined;
      if (this.catchupAgain) this.requestCatchup();
    });
    this.readGate = gate;
  }

  /** A read from the durable cursor: before the activation point the merged view from
   *  `read_seq`, under the identity the position counts in, which a registered context's position
   *  always names; after it the own mailbox from `mailbox_seq`. */
  private startAttempt(): void {
    const client = this.client as CatchupClient;
    const acceptance = this.acceptance as FrameAcceptance;
    const position = (this.keeper as PositionKeeper).current();
    const requestId = client.newRequestId();
    const merged = !acceptance.activated();
    const cursor = merged ? position.read_seq : position.mailbox_seq;
    // A registered context's position always names its registration in force.
    const registration = merged ? positionRegistration(position) : undefined;
    acceptance.catchupSent(requestId, BigInt(cursor));
    // A read that ended short of its answer told nothing of the withheld items it brought.
    this.tellWithheld();
    const attempt: Attempt = {
      id: requestId,
      sentAt: ++this.requestsSent,
      ...(registration === undefined ? {} : { registration }),
    };
    this.attempt = attempt;
    this.catchupAgain = false;
    void client
      .send(
        "catchup",
        requestId,
        merged
          ? { mailbox_stream_id: position.mailbox_stream_id as string, read_seq: cursor }
          : { mailbox_seq: cursor }
      )
      .then((outcome) => this.catchupOutcome(attempt, outcome));
  }

  private catchupOutcome(attempt: Attempt, outcome: CatchupOutcome<"catchup">): void {
    const acceptance = this.acceptance;
    if (this.stopped || this.attempt !== attempt || acceptance === undefined) return;
    switch (outcome.type) {
      case "answer": {
        const reply = outcome.value;
        if ("refusal" in reply) {
          const { refusal } = reply;
          this.attempt = undefined;
          if (isContextGone(refusal)) {
            this.recover();
            return;
          }
          if (!isRetryRefusal(refusal)) {
            void this.stop({
              reason: "failed",
              error: new RefusedRequest("catchup", refusal.code),
            });
            return;
          }
          this.scheduleCatchup(refusal.retry_after_ms);
          return;
        }
        const { result } = reply;
        if (result.mailbox_stream_id !== acceptance.heldIdentity()) {
          // The read ran under another identity than the one held: the tail check settles which
          // is current before the mailbox is read again.
          this.attempt = undefined;
          this.catchupAgain = true;
          void this.sendTail();
          return;
        }
        attempt.answer = result;
        this.act(acceptance.catchupAnswered(attempt.id, result));
        return;
      }
      case "lost":
        this.attempt = undefined;
        this.requestCatchup();
        return;
      case "no_responders":
        this.attempt = undefined;
        this.scheduleCatchup(this.periods.unavailableRetryMs);
        return;
      case "closed":
        return;
    }
  }

  private scheduleCatchup(ms: number): void {
    this.catchupScheduled = true;
    this.after(ms, () => {
      this.catchupScheduled = false;
      this.catchupAgain = false;
      this.requestCatchup();
    });
  }

  /** The answered attempt ended once the machine drained its chain: what it read is accounted
   *  for once the host has handled it, and the answer's gap is reported after its copies. A merged
   *  read that ended before the activation point moves `read_seq` to its tail then: every copy of
   *  the view through it was handed over, and every other copy there the view excludes. A read
   *  that ended on its page's bound is read on from once its copies are handled, since the same
   *  cursor would bring the same page for as long as the host answers `wait`. */
  private checkAttempt(): void {
    const attempt = this.attempt;
    if (attempt?.answer === undefined || this.acceptance?.pendingCatchup() === attempt.id) {
      if (attempt === undefined && this.catchupAgain && !this.catchupScheduled) {
        this.requestCatchup();
      }
      return;
    }
    this.attempt = undefined;
    const { answer } = attempt;
    this.tellWithheld();
    if (!answer.bound_ended) {
      // The read ended at its tail, so the stream has none of the items still held up to there.
      this.offerHeld(
        (held) =>
          this.predecessorOf(held) === undefined &&
          held.frame.mailbox_stream_id === answer.mailbox_stream_id &&
          held.frame.sequence <= BigInt(answer.tail_seq)
      );
    }
    if (answer.gap !== null) {
      this.queue.push({
        kind: "gap",
        report: sessionGapReport({
          session: this.session,
          subject: this.ownMailbox,
          mailboxStreamId: answer.mailbox_stream_id,
          kind: answer.gap.kind,
          firstSeq: answer.gap.first_seq,
          reload: this.reloadHints(),
        }),
      });
    }
    if (answer.bound_ended) {
      this.queue.push({ kind: "page_end" });
    } else {
      const { registration } = attempt;
      const merged = registration !== undefined && !this.acceptance?.activated();
      this.queue.push({
        kind: "accounted",
        mailboxStreamId: answer.mailbox_stream_id,
        tailSeq: answer.tail_seq,
        tailAt: answer.tail_at,
        ...(merged ? { registration } : {}),
      });
    }
    if (this.catchupAgain) this.requestCatchup();
  }

  // ---- inherited reads ----

  /**
   * The next inherited read, when one is owed and the context could send a read of its own: never
   * beside one, nor while an item of the context's own order is queued, so the host takes one
   * read's copies at a time and the read's progress report holds every copy handled before it.
   * While the drain waits out a host's `wait`, nothing is handed over, so one read then still
   * reports every item handled before it, and its frames queue behind the waiting item: catch-up
   * sends a predecessor's item again until a report names it, and the read takes it. A second
   * waits until the drain hands an item over, since each would queue the same frames again.
   */
  private sendInherited(): void {
    const client = this.client;
    const acceptance = this.acceptance;
    const ownQueued = this.queue.some((work) => this.orderOf(work) === this.ownMailbox);
    if (
      this.stopped ||
      !this.handing ||
      this.mailHeld ||
      !this.inheritedWanted ||
      this.inheritedHeld ||
      this.inherited !== undefined ||
      !this.registered ||
      client === undefined ||
      acceptance?.heldIdentity() === undefined ||
      this.attempt !== undefined ||
      this.catchupAgain ||
      (ownQueued && (!this.hostWaiting || this.readInWait))
    ) {
      return;
    }
    if (ownQueued) this.readInWait = true;
    const requestId = client.newRequestId();
    const attempt: InheritedAttempt = {
      id: requestId,
      from: this.inheritedFrom,
      progress: this.progressReport(),
    };
    this.inherited = attempt;
    this.inheritedWanted = false;
    acceptance.inheritedSent(requestId);
    void client
      .send("inherited", requestId, {
        request: requestId,
        progress: attempt.progress,
        from: attempt.from,
      })
      .then((outcome) => this.inheritedOutcome(attempt, outcome));
  }

  private inheritedOutcome(attempt: InheritedAttempt, outcome: CatchupOutcome<"inherited">): void {
    const acceptance = this.acceptance;
    if (this.stopped || this.inherited !== attempt || acceptance === undefined) return;
    switch (outcome.type) {
      case "answer": {
        const reply = outcome.value;
        if ("refusal" in reply) {
          const { refusal } = reply;
          if (isContextGone(refusal)) {
            this.inheritedLost(attempt);
            this.recover();
          } else if (isRetryRefusal(refusal)) {
            this.inheritedLost(attempt, refusal.retry_after_ms);
          } else {
            void this.stop({
              reason: "failed",
              error: new RefusedRequest("inherited", refusal.code),
            });
          }
          return;
        }
        this.reported(attempt.progress);
        attempt.answer = reply.result;
        this.act(acceptance.inheritedAnswered(attempt.id, reply.result));
        return;
      }
      case "lost":
        this.inheritedLost(attempt);
        return;
      case "no_responders":
        this.inheritedLost(attempt, this.periods.unavailableRetryMs);
        return;
      case "closed":
        return;
    }
  }

  /** Inherited read `attempt` ended with no answer the session can use: its frames are dropped,
   *  and the read is owed again from the predecessor it went on from, after `retryMs` when
   *  given. */
  private inheritedLost(attempt: InheritedAttempt, retryMs?: number): void {
    this.inherited = undefined;
    this.inheritedWanted = true;
    this.inheritedFrom = attempt.from;
    if (retryMs !== undefined) {
      this.inheritedHeld = true;
      this.after(retryMs, () => {
        this.inheritedHeld = false;
        this.sendInherited();
      });
    }
    this.act((this.acceptance as FrameAcceptance).inheritedLost(attempt.id));
  }

  /** The frame-acceptance machine ended inherited read `requestId`: once complete, the next read
   *  goes on from the predecessor its answer named, if any; otherwise the same page is read again,
   *  from the progress the copies it brought reported. */
  private inheritedEnded(
    requestId: string,
    cause: Extract<FrameDecision, { type: "inherited_end" }>["cause"]
  ): void {
    const attempt = this.inherited;
    if (attempt?.id !== requestId) return;
    this.inherited = undefined;
    const next = cause === "complete" ? (attempt.answer?.next ?? null) : attempt.from;
    this.inheritedFrom = next;
    this.inheritedWanted ||= cause !== "complete" || next !== null;
    this.offerInherited();
  }

  /** The predecessor progress not yet reported, each predecessor once. */
  private progressReport(): ProgressReport {
    return [...this.predecessorProgress].map(([session, last_seq]) => ({ session, last_seq }));
  }

  /** A request carrying `sent` was answered: the progress it reported needs no report again. */
  private reported(sent: ProgressReport): void {
    for (const { session, last_seq } of sent) {
      const now = this.predecessorProgress.get(session);
      if (now !== undefined && now <= last_seq) this.predecessorProgress.delete(session);
    }
  }

  /** The predecessor whose mailbox `accepted`'s frame names, which only an inherited read
   *  brings: none for a mailbox of the context's own session or a role's. */
  private predecessorOf(accepted: AcceptedFrame): string | undefined {
    const { frame } = accepted;
    if (frame.mailbox !== "session" || frame.mailbox_session === this.session) return undefined;
    return frame.mailbox_session;
  }

  /**
   * An item of predecessor `predecessor`'s mailbox: a copy goes to the host, or to catch-up's
   * dead-letter intake when the host must never see it or ended it `unopened`, as any copy, and a
   * gap marker of any kind or a retention gap item to the host as its gap (`tellPredecessorGap`);
   * then the predecessor's progress passes it, never a position of the context's own. Any other
   * item carries nothing for the host and passes at once. A `held` item passes nothing: catch-up
   * did not send it to this context, and has it no more.
   */
  private async handleInherited(
    accepted: AcceptedFrame,
    predecessor: string,
    held: boolean
  ): Promise<Handled> {
    if (isAcceptedCopy(accepted)) {
      const verified = this.verifyCopy(accepted);
      if ("newerFormat" in verified) return this.parkBehind(accepted, verified.newerFormat);
      let refusal: RoleReceiptRequestRefusal | undefined;
      if ("refused" in verified) {
        refusal = verified.refused;
      } else {
        const answer = await this.show(accepted, verified.origin);
        if (answer === "wait") return "wait";
        if (answer === "unopened") refusal = { reason: UNOPENED_REASON };
      }
      if (refusal !== undefined) {
        const end = await this.deadLetter(accepted, refusal);
        if (end !== "stored" && end !== "excluded") {
          return end === "recover" ? "recover" : "done";
        }
      }
    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {
      if (!(await this.tellPredecessorGap(accepted))) return "wait";
    }
    const { frame } = accepted;
    const { mailbox_stream_id } = (this.keeper as PositionKeeper).current();
    if (held || frame.mailbox_stream_id !== mailbox_stream_id) return "done";
    const passed = this.predecessorProgress.get(predecessor);
    if (passed === undefined || frame.sequence > passed) {
      this.predecessorProgress.set(predecessor, frame.sequence);
    }
    return "done";
  }

  /**
   * Reports a predecessor's gap marker, or the retention gap item catch-up sends in a copy's
   * place (`markerReport`), unless the host answered that report in this run: catch-up sends it
   * again in every read until a progress report names it. True once the host was told. It starts
   * no tail check, registration or view, whatever its kind, since the context it may name is one of
   * the predecessor's. The library keeps no record of it across runs, so a run that stops before
   * catch-up stores that progress tells it again, and the host, whose record is keyed by
   * the report's `recordKey`, answers `already-applied`.
   */
  private async tellPredecessorGap(accepted: AcceptedGap): Promise<boolean> {
    const { frame } = accepted;
    const key = `${frame.subject} ${frame.mailbox_stream_id} ${frame.sequence}`;
    if (this.toldPredecessorGaps.has(key)) return true;
    if (!(await this.tellGap(this.markerReport(accepted)))) return false;
    this.toldPredecessorGaps.add(key);
    return true;
  }

  /** What `call`, a `handle` or `reportGap` call, answers, the call counted open until then. */
  private async callHost<T>(call: () => Promise<T>): Promise<T> {
    const answer = call();
    this.openCalls.add(answer);
    try {
      return await answer;
    } finally {
      this.openCalls.delete(answer);
    }
  }

  /** Whether the host's record holds the gap `report` names, asked now: false for `wait`. Only
   *  `applied` and `already-applied` say so, and any other answer is an error. */
  private async tellGap(report: NativeGapReport): Promise<boolean> {
    const answer: unknown = await this.callHost(() => this.host.reportGap(report));
    if (answer === "applied" || answer === "already-applied") return true;
    if (answer === "wait") return false;
    throw new TypeError(`the host answered a gap report ${String(answer)}`);
  }

  /**
   * The report of a stored gap marker, or of a gap item, of a session mailbox: of its mailbox,
   * stream identity and sequence, but for a `context_unknown` marker's, which is the gap of the
   * context it names (`Envoy-Gap-Context`), keyed by `gapLossRecordKey` of its loss identity, so
   * each mailbox's marker of one loss is one record, with the reload list of the follows applied to
   * that context when this library serves it, and none when it does not.
   */
  private markerReport(accepted: AcceptedGap): NativeGapReport {
    const { gap } = accepted.frame.item;
    if (gap.kind !== "context_unknown") return sessionFrameGapReport(accepted, this.reloadHints());
    const ctx = gap.context as string;
    return {
      session: this.session,
      mailbox: "context",
      kind: "context_unknown",
      ctx,
      recordKey: contextGapRecordKey(ctx, gapLossRecordKey(gap.loss as string)),
      reload: served.get(servedKey(this.session, ctx))?.reloadHints() ?? [],
    };
  }

  // ---- handing items to the host ----

  /** Hands queued items to the host (`drainQueue`), or wakes the drain that runs. */
  private drain(): void {
    if (this.stopped) return;
    if (this.draining) {
      this.wake?.();
      return;
    }
    this.draining = true;
    this.drainDone = this.drainQueue()
      .then(() => this.sendInherited())
      .catch((error: unknown) => this.stop({ reason: "failed", error }));
  }

  /**
   * Hands queued items to the host in queue order, but for the items of a parked order, which stay
   * queued. An item `stepOf` lets go beside others starts at once, while fewer than
   * HANDLE_CALLS_IN_FLIGHT calls are out when it makes one, and writes its receipt once every item
   * started before it wrote its own; any other item goes alone, once nothing started is out.
   * Nothing starts while the context is not registered, has handed its handler over or waits out
   * a `wait`, no session mail while a change of scope holds it back (`mailHeld`), and nothing once
   * a started call was answered with no receipt or threw, until the drain comes to it: a copy
   * answered `unopened` holds the later mail back until its dead letter is stored, which goes once
   * every item before it is finished (`endUnopened`). A started item that a new start of the merged
   * view took off the queue (`viewStarted`) writes no receipt. One answered `wait` stops the drain
   * once the items before it wrote their receipts (`waitOut`); one whose call threw fails the
   * session there, but for a change of scope's (`orWait`). It clears `draining` in the same turn it
   * finds nothing to do, so an item queued after that starts the next drain rather than waiting on
   * this one.
   */
  private async drainQueue(): Promise<void> {
    try {
      while (!this.stopped) {
        const mayStart =
          this.registered &&
          this.handing &&
          !this.hostWaiting &&
          !this.started.some((started) => started.stops);
        const work = mayStart
          ? this.queue.find(
              (item) =>
                !this.parked.has(this.orderOf(item)) &&
                !(this.mailHeld && this.orderOf(item) === this.ownMailbox) &&
                !this.started.some((started) => started.work === item)
            )
          : undefined;
        const step = work === undefined ? undefined : this.stepOf(work);
        const callsOut = this.started.filter((started) => started.call).length;
        if (
          work !== undefined &&
          step !== undefined &&
          "start" in step &&
          (!step.call || callsOut < HANDLE_CALLS_IN_FLIGHT)
        ) {
          this.begin(work, step);
          continue;
        }
        const [head] = this.started;
        if (head === undefined) {
          if (work === undefined || step === undefined || !("alone" in step)) return;
          if (!(await this.runAlone(work, step.alone))) return;
          continue;
        }
        if (!head.settled) {
          const woken = Promise.withResolvers<void>();
          this.wake = woken.resolve;
          await Promise.race([
            head.answered.then(
              () => {},
              () => {}
            ),
            woken.promise,
          ]);
          continue;
        }
        const answered = await this.orWait(head.answered);
        if (answered === "wait") {
          await this.waitOut();
          return;
        }
        if (answered === "recover") {
          await this.recoverOut();
          return;
        }
        if (this.queue.includes(head.work)) {
          const end =
            typeof answered === "function"
              ? await answered()
              : await this.endUnopened(answered.unopened);
          if (end === "recover") {
            await this.recoverOut();
            return;
          }
        }
        this.started.shift();
        this.dequeue(head.work);
      }
    } finally {
      this.draining = false;
      this.wake = undefined;
    }
  }

  private begin(work: Work, step: Extract<Step, { readonly start: unknown }>): void {
    const started: Started = {
      work,
      call: step.call,
      answered: step.start(),
      settled: false,
      stops: false,
    };
    started.answered.then(
      (answered) => {
        started.settled = true;
        started.stops = typeof answered !== "function";
      },
      () => {
        started.settled = true;
        started.stops = true;
      }
    );
    this.started.push(started);
  }

  /** What a call came to, one that threw while the session's scope changes, or the context hands
   *  over, counted as `wait`: the message or the report is then asked again, by this context or by
   *  whoever takes over, and the change goes on. */
  private async orWait<T>(ended: Promise<T>): Promise<T | "wait"> {
    try {
      return await ended;
    } catch (error) {
      if (this.handing && this.scopeChanges === 0) throw error;
      return "wait";
    }
  }

  /** Runs `work` alone; false when it waits for the host, which stops the drain. */
  private async runAlone(work: Work, alone: () => Promise<Handled>): Promise<boolean> {
    const handled = await this.orWait(alone());
    if (handled === "parked") {
      this.parked.add(this.orderOf(work));
      return true;
    }
    if (handled === "wait") {
      this.holdForHost();
      return false;
    }
    if (handled === "recover") {
      this.recover();
      return false;
    }
    this.dequeue(work);
    return true;
  }

  /**
   * The first started item was answered `wait`. The host answers every later call still out
   * `wait` too, and one it already showed `applied` at the next call with no second show, so the
   * drain lets every later call settle, keeps every started item queued, and hands them over again
   * from the waiting one after `hostRetryMs`.
   */
  private async waitOut(): Promise<void> {
    await Promise.allSettled(this.started.map((started) => started.answered));
    this.started = [];
    this.holdForHost();
  }

  /**
   * The dead letter of the first started item was refused `retired` or `unknown`: the context
   * registers again (`recover`). The drain lets every later call settle, keeps every started item
   * queued, writes none of their receipts, and hands them over again from the refused copy once
   * the context is registered.
   */
  private async recoverOut(): Promise<void> {
    await Promise.allSettled(this.started.map((started) => started.answered));
    this.started = [];
    this.recover();
  }

  private holdForHost(): void {
    this.hostWaiting = true;
    this.after(this.periods.hostRetryMs, () => {
      this.hostWaiting = false;
      this.drain();
    });
  }

  private dequeue(work: Work): void {
    const at = this.queue.indexOf(work);
    if (at !== -1) this.queue.splice(at, 1);
    this.readInWait = false;
  }

  /** The order `work` keeps: its role mailbox's, whose position the role service keeps, or else
   *  the context's own, named by its own mailbox, whose position record and predecessor progress
   *  take every other item. */
  private orderOf(work: Work): string {
    if (work.kind === "role_copy") return work.accepted.frame.subject;
    if (work.kind === "gap" && work.report.mailbox === "role") return work.report.subject;
    return this.ownMailbox;
  }

  /** How the drain takes `work`, decided once for each item, so a copy's refusal is counted once
   *  however often a `wait` before it has it started again. */
  private stepOf(work: Work): Step {
    const decided = this.steps.get(work);
    if (decided !== undefined) return decided;
    const step = this.decideStep(work);
    this.steps.set(work, step);
    return step;
  }

  /** An item of the context's own order goes beside others, but for a gap and a frame
   *  `frameStep` keeps alone; a role copy goes alone, as role receipts go one at a time. */
  private decideStep(work: Work): Step {
    switch (work.kind) {
      case "accounted":
        return { call: false, start: async () => () => this.account(work) };
      case "page_end":
        return { call: false, start: async () => () => this.requestCatchup() };
      case "withheld":
        return {
          call: false,
          start: async () => () => this.host.withheldCopies(this.session, this.context, work.count),
        };
      case "gap":
        return { alone: () => this.reportGap(work.report) };
      case "frame":
        return this.frameStep(work);
      case "role_copy":
        return { alone: () => this.handleRoleCopy(work.accepted, work.hold) };
    }
  }

  /**
   * How the drain takes a frame. A copy to show is a handle call, and its receipt is `handled`, or
   * `repeat` when the host answers `already-applied`; one it answers `unopened` ends as
   * `endUnopened` says. A copy the host must never see is its dead letter, and its receipt
   * (`passEnded`) `refused` once the dead letter is durable; a replay of one is refused again and
   * moves nothing. A withheld gap item,
   * any marker but a gap marker, and an item the context finished with before its view started
   * again (`finished`) make no call. A predecessor's frame, a registration marker that names
   * another pair (`checkPair`), another marker of the context's own pair read while it is activated
   * (`startViewAgain`), a gap marker (`handleGapMarker`) and a copy that waits for a newer reader go
   * alone.
   */
  private frameStep(work: Extract<Work, { readonly kind: "frame" }>): Step {
    const { accepted, activated, pairCheck, viewAgain } = work;
    const predecessor = this.predecessorOf(accepted);
    if (predecessor !== undefined) {
      const held = work.heldFrom !== undefined;
      return { alone: () => this.handleInherited(accepted, predecessor, held) };
    }
    if (viewAgain) return { alone: () => this.startViewAgain() };
    if (pairCheck) return { alone: () => this.checkPair(accepted, activated) };
    if (this.finished(accepted)) {
      return { call: false, start: async () => () => this.passAccounted(accepted) };
    }
    if (isAcceptedGap(accepted)) {
      if (accepted.frame.item.gap.kind === "withheld") {
        return { call: false, start: async () => () => this.passGapItem(accepted) };
      }
      return { alone: () => this.handleGapMarker(work, accepted) };
    }
    if (!isAcceptedCopy(accepted)) {
      return { call: false, start: async () => () => this.passMarker(accepted, activated) };
    }
    const read = readCopy(accepted);
    if ("newerFormat" in read) {
      return { alone: async () => this.parkBehind(accepted, read.newerFormat) };
    }
    if ("refused" in read) {
      this.counted(read);
      if (accepted.replay) return { call: false, start: async () => () => {} };
      return {
        call: true,
        start: () =>
          this.deadLetter(accepted, read.refused).then((end) =>
            end === "recover" ? "recover" : () => this.passEnded(accepted, end, "refused")
          ),
      };
    }
    return {
      call: true,
      start: () =>
        this.show(accepted, read.origin).then((answer): Answered => {
          if (answer === "wait") return "wait";
          if (answer === "unopened") return { unopened: accepted };
          return () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat");
        }),
    };
  }

  /** A read that accounted for the mailbox through its tail, once every item before it is
   *  handled, under the identity the position counts in. */
  private account(work: Extract<Work, { readonly kind: "accounted" }>): void {
    const keeper = this.keeper as PositionKeeper;
    if (keeper.current().mailbox_stream_id !== work.mailboxStreamId) return;
    this.accountedThrough = Math.max(this.accountedThrough ?? 0, work.tailSeq);
    if (work.registration !== undefined) {
      keeper.apply({
        type: "read",
        mailboxStreamId: work.mailboxStreamId,
        registration: work.registration,
        readSeq: work.tailSeq,
      });
    }
    keeper.offerWatermark(work.mailboxStreamId, work.tailSeq, work.tailAt);
  }

  private async reportGap(report: NativeGapReport): Promise<Handled> {
    if (!(await this.tellGap(report))) return "wait";
    if (report.mailbox !== "role") {
      const keeper = this.keeper as PositionKeeper;
      const mailboxStreamId =
        report.mailbox === "context" ? keeper.current().mailbox_stream_id : report.mailboxStreamId;
      if (mailboxStreamId !== undefined) await keeper.commit({ type: "gap", mailboxStreamId });
    }
    return "done";
  }

  /**
   * A registration marker of the context's own mailbox naming another pair than the registration
   * in force, once every item before it is handled: a tail check, which commits nothing, asks
   * catch-up which registration is in force. A pair other than the position's becomes the
   * registration in force (`takeTailRegistration`), its first watermark the answer's where the
   * answer's watermark is of the identity the context holds and none where it is not, and the
   * merged view is read again from `read_seq` 0, which brings the marker again. The position's own
   * pair lets the marker pass as any marker; a challenge recovers the context first (`recover`).
   * A marker of the pair a registration taken since names is that registration's activation
   * point, which its merged view reads, and asks nothing.
   */
  private async checkPair(accepted: AcceptedFrame, activated: boolean): Promise<Handled> {
    const acceptance = this.acceptance as FrameAcceptance;
    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {
      return "done";
    }
    const reply = await this.tailDecides(() => this.sendTail());
    if (reply !== undefined && "result" in reply) {
      if (this.takeTailRegistration(reply.result)) return "done";
      this.passMarker(accepted, activated);
    } else {
      await this.recovery;
    }
    this.act(acceptance.pairChecked());
    return "done";
  }

  /**
   * Another registration marker of the context's own pair, read above its activation point while
   * it is activated, once every item before it is handled: the context starts its view again. A
   * tail check asks catch-up first which registration is in force, and the context takes its
   * answer as a changed pair, whichever pair it names (`restartView`). A challenge recovers the
   * context first (`recover`), and the check goes again while the context is still activated.
   */
  private async startViewAgain(): Promise<Handled> {
    this.viewRestarting = true;
    try {
      for (;;) {
        const reply = await this.tailDecides(() => this.sendTail());
        if (this.stopped || reply === undefined) return "done";
        if ("result" in reply) {
          this.restartView(reply.result);
          return "done";
        }
        await this.recovery;
        if (this.stopped || !(this.acceptance as FrameAcceptance).activated()) return "done";
      }
    } finally {
      this.viewRestarting = false;
      if (!this.stopped && this.attempt === undefined) this.requestCatchup();
    }
  }

  /**
   * The view's start again on the tail answer `result`: the position takes the pair it names, the
   * first watermark its `registration` carries, `read_seq` 0 and no `activated`, and keeps
   * `mailbox_seq`, written before the held marker is handled; the context reads its merged view
   * from 0 up to a marker of that pair stored above that `mailbox_seq`. Where the answer names the
   * context's own pair, the read brings the held marker again as its activation point, so a copy of
   * another mailbox of the session that the pair's move away and back left unread reaches the host
   * first, and one that expired meanwhile is a retention gap above that first watermark. An answer
   * that replaced the stream left the context reading its merged view already: it takes only a
   * pair other than the position's.
   */
  private restartView(result: CatchupTailResult): void {
    const acceptance = this.acceptance as FrameAcceptance;
    if (!acceptance.activated()) {
      this.takeTailRegistration(result);
      return;
    }
    const keeper = this.keeper as PositionKeeper;
    const answer = tailRegistrationAnswer(result.registration, result.mailbox_stream_id);
    keeper.apply({ type: "registration", answer, reset: true });
    this.viewStarted();
    this.accountedThrough = undefined;
    this.act(
      acceptance.viewAgainStarted(
        answer.commit,
        answer.mailbox_stream_id,
        BigInt(keeper.current().mailbox_seq)
      )
    );
    this.requestCatchup();
  }

  /**
   * A stored gap marker of one of the session's mailboxes, whichever its kind: the host is told of
   * it (`markerReport`), and the position then passes it (`passGapItem`). It changes no stream
   * identity, registration or view, but for a `context_unknown` marker that names the context
   * itself, which then takes no copy until a tail check finds it registered or it registers again
   * after its challenge's report (`lose`). A marker whose view started again while the host had its
   * report passes nothing, since `read_seq` is the new view's cursor, which reads it again.
   */
  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {
    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";
    if (this.queue.includes(work)) await this.passGapItem(accepted);
    const { gap } = accepted.frame.item;
    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {
      this.lose();
    }
    return "done";
  }

  /** The context's own registration resolves `unknown`: it hands its host nothing more, and a tail
   *  check finds it registered again, or answers the challenge whose recovery registers it
   *  (`recover`). */
  private lose(): void {
    if (this.recovery !== undefined) return;
    this.registered = false;
    void this.tailDecides(() => this.sendTail()).then((reply) => {
      if (this.stopped || this.recovery !== undefined || reply === undefined) return;
      if (!("result" in reply)) return;
      this.registered = true;
      this.drain();
    });
  }

  /**
   * A held role's copy: shown to the host with its verified origin, then its handled receipt
   * queued under `hold`. A copy the host must never see (`verifyCopy`) reaches no host callback;
   * its refusal receipt takes the copy's place in the receipt order, since only the role service
   * moves a role mailbox's position past a refused copy, and so does the receipt of a copy the host
   * ended `unopened`.
   */
  private async handleRoleCopy(accepted: AcceptedCopy, hold: RoleHold): Promise<Handled> {
    const receipts = this.receipts as RoleReceipts;
    const { sequence } = accepted.frame;
    const verified = this.verifyCopy(accepted);
    if ("newerFormat" in verified) return this.parkBehind(accepted, verified.newerFormat);
    if ("refused" in verified) {
      receipts.enqueue(hold, sequence, verified.refused);
      return "done";
    }
    const answer = await this.show(accepted, verified.origin);
    if (answer === "wait") return "wait";
    if (answer === "unopened") receipts.enqueue(hold, sequence, { reason: UNOPENED_REASON });
    else receipts.enqueue(hold, sequence);
    return "done";
  }

  /** `readCopy` of `accepted`, its refusal counted. */
  private verifyCopy(accepted: AcceptedCopy): CopyRead {
    const read = readCopy(accepted);
    if ("refused" in read) this.counted(read);
    return read;
  }

  /** Counts a copy's refusal: by its agent-input case, as `forgedSource`, or as
   *  `envelopeRefused`. */
  private counted(read: Extract<CopyRead, { readonly refused: unknown }>): void {
    if (read.agentInput !== undefined) this.refusedCases[read.agentInput] += 1;
    else if (read.refused.reason === FORGED_SOURCE_REASON) this.forgedSource += 1;
    else this.envelopeRefused += 1;
  }

  /**
   * A copy of a format newer than this reader: it gets no receipt, no dead letter and no position
   * move, and is counted and told to the host. Every later item of its own order waits with it,
   * since that order's position cannot pass a copy that was neither handled nor refused, and the
   * drain hands that order nothing more, so the host is told once. A replay moves no position, so
   * nothing waits behind it.
   */
  private parkBehind(accepted: AcceptedCopy, format: number): Handled {
    const { frame, replay, session } = accepted;
    this.newerFormat += 1;
    this.host.waitsForNewerReader({
      session,
      publicationDigest: frame.item.copy.publication_digest,
      format,
      mailbox: {
        subject: frame.subject,
        sequence: frame.sequence,
        mailboxStreamId: frame.mailbox_stream_id,
      },
      replay,
    });
    return replay ? "done" : "parked";
  }

  /** Hands the host one accepted copy, keyed by the receiving session and its digest. An answer
   *  that is none of HANDLE_OUTCOMES is an error, so no host ends a message for a reason of its
   *  own. */
  private async show(accepted: AcceptedCopy, origin: NativeOrigin): Promise<HandleOutcome> {
    const { frame, payload, replay, session } = accepted;
    const source = copySource(accepted);
    const copy: NativeCopy = {
      session,
      publicationDigest: frame.item.copy.publication_digest,
      origin,
      envelope: payload,
      mailbox: {
        subject: frame.subject,
        sequence: frame.sequence,
        mailboxStreamId: frame.mailbox_stream_id,
      },
      ...(source === undefined ? {} : { source }),
      storedAtNs: frame.stored_at_ns,
      replay,
    };
    const answer = await this.callHost(() => this.host.handle(copy));
    if (HANDLE_OUTCOMES.includes(answer)) return answer;
    throw new TypeError(`the host answered a copy ${String(answer)}`);
  }

  /**
   * Ends copy `accepted`, which the host answered `unopened`, once every item before it is
   * finished: its dead letter, with that reason alone, and then its receipt. A replay ends nothing.
   */
  private async endUnopened(accepted: AcceptedCopy): Promise<DeadLetterEnd> {
    if (accepted.replay) return "passed";
    const end = await this.deadLetter(accepted, { reason: UNOPENED_REASON });
    await this.passEnded(accepted, end, "gap");
    return end;
  }

  /**
   * The receipt of a copy whose dead letter ended as `end`: `outcome` once the dead letter is
   * durable, `gap` for a message that is neither handled nor refused. After a final answer no
   * outcome names the copy, and the position passes it as `accounted`, at once, so that a start
   * before the next item does not meet it again. Any other end moves nothing.
   */
  private async passEnded(
    accepted: AcceptedCopy,
    end: DeadLetterEnd,
    outcome: "refused" | "gap"
  ): Promise<void> {
    if (end === "excluded") await this.passAccounted(accepted);
    else if (end === "stored" && outcome === "gap") await this.passGapItem(accepted);
    else if (end === "stored") await this.commitCopy(accepted, "refused");
  }

  /** Writes the receipt of a copy of one of the session's mailboxes, durably. */
  private async commitCopy(
    accepted: AcceptedCopy,
    outcome: "handled" | "repeat" | "refused"
  ): Promise<void> {
    const event = this.copyEvent(accepted, outcome);
    if (event !== undefined) await (this.keeper as PositionKeeper).commit(event);
  }

  /** The position event of a copy of one of the session's mailboxes, none for a replay or a
   *  role copy. */
  private copyEvent(
    accepted: AcceptedCopy,
    outcome: "handled" | "repeat" | "refused"
  ): PositionEvent | undefined {
    const { frame, replay } = accepted;
    if (replay || frame.mailbox !== "session") return undefined;
    const place = this.placeOf(frame);
    if (outcome === "refused") return { type: "copy", outcome, place };
    const source = copySource(accepted);
    if (source === undefined) return undefined;
    return {
      type: "copy",
      outcome,
      place,
      source: { streamId: source.streamId, seq: Number(source.sequence) },
    };
  }

  /** Whether `accepted` is an item of the context's own mailbox at or below the position's
   *  `mailbox_seq` in the stream it counts in: it was handled, refused, withheld or told before the
   *  view started again. */
  private finished({ frame, replay }: AcceptedFrame): boolean {
    const position = (this.keeper as PositionKeeper).current();
    return (
      !replay &&
      frame.subject === this.ownMailbox &&
      frame.mailbox_stream_id === position.mailbox_stream_id &&
      Number(frame.sequence) <= position.mailbox_seq
    );
  }

  /** The position passes the item of `accepted`, which hands the host nothing, once every item
   *  before it is handled, and `mailbox_seq` with it for one of the context's own mailbox after its
   *  activation point. A replay moves nothing. */
  private async passAccounted({ frame, replay }: AcceptedFrame): Promise<void> {
    if (replay) return;
    const keeper = this.keeper as PositionKeeper;
    const { mailboxStreamId, seq, own } = this.placeOf(frame);
    await keeper.commit({
      type: "accounted_item",
      mailboxStreamId,
      seq,
      activated: own && keeper.current().activated === true,
    });
  }

  private placeOf(frame: NativeFrame): CopyPlace {
    return {
      mailboxStreamId: frame.mailbox_stream_id,
      seq: Number(frame.sequence),
      own: frame.subject === this.ownMailbox,
    };
  }

  /**
   * A marker of the context's own mailbox, which carries nothing for the host and reaches no host
   * callback: once every item before it is handled, the position passes it, `read_seq` and, when
   * the context had passed its activation point by it, `mailbox_seq` with it, `activated` set. A
   * marker the context passed under a pair it no longer holds, whose position the registration
   * since started again, activates nothing: only the activation point, a registration marker of
   * the position's pair, or a marker after it sets `activated`. A replay, or a marker of another
   * mailbox, which no merged view holds, moves nothing.
   */
  private passMarker(accepted: AcceptedFrame, activated: boolean): void {
    const { frame, replay } = accepted;
    if (replay || frame.item.type !== "marker" || frame.subject !== this.ownMailbox) return;
    const keeper = this.keeper as PositionKeeper;
    const position = keeper.current();
    keeper.apply({
      type: "accounted_item",
      mailboxStreamId: frame.mailbox_stream_id,
      seq: Number(frame.sequence),
      activated:
        activated && (position.activated === true || marksRegistration(frame.item, position)),
    });
  }

  /** The receipt, outcome `gap`, of a withheld gap item, which reaches no host callback, of a gap
   *  marker the host was told of, or of a copy it ended `unopened`: once every item before it is
   *  handled, the position passes it, durably. A replay moves nothing. */
  private async passGapItem({ frame, replay }: AcceptedFrame): Promise<void> {
    if (replay) return;
    await (this.keeper as PositionKeeper).commit({ type: "gap_item", place: this.placeOf(frame) });
  }

  /**
   * Sends the dead letter of copy `accepted`, which the library refused or the host ended
   * `unopened`, naming its frame's sequence, mailbox stream identity and exact stored time, until
   * the catch-up service stores it: the same request again after a retry refusal's interval or a
   * lost answer, and after `unavailableRetryMs` where a refusal ends nothing and names no retry
   * (DEAD_LETTER_HOLDS), counted by its code each time and logged once for the copy. `stored` once
   * it is durable. `passed`, with nothing written, when the session stopped or holds another
   * mailbox identity than the frame's, since the new stream's read brings the copy again.
   * `excluded` after an explicit `copy_not_found` or `bad_request`: no dead letter can exist, so
   * the refusal is counted by its code and logged, and the copy passes with no `refused` record.
   * `recover` when it was refused `retired` or `unknown`, which speak of the context: nothing
   * passes the copy, and the context registers again and meets the copy again.
   */
  private async deadLetter(
    accepted: AcceptedCopy,
    refusal: RoleReceiptRequestRefusal
  ): Promise<DeadLetterEnd> {
    const client = this.client as CatchupClient;
    const requestId = client.newRequestId();
    const { subject, sequence, mailbox_stream_id, stored_at_ns, item } = accepted.frame;
    const body = {
      mailbox_seq: Number(sequence),
      mailbox_stream_id,
      stored_at: formatNatsTimeStamp(stored_at_ns),
      ...refusal,
    };
    const anotherIdentity = () => {
      const held = this.acceptance?.heldIdentity();
      return held !== undefined && held !== mailbox_stream_id;
    };
    for (;;) {
      if (this.stopped || anotherIdentity()) return "passed";
      const outcome = await client.send("deadletter", requestId, body);
      if (anotherIdentity()) return "passed";
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if (!("refusal" in reply)) return "stored";
          const { code } = reply.refusal;
          if (isContextGone(reply.refusal)) return "recover";
          if (code === "copy_not_found" || code === "bad_request") {
            this.deadLetterRefusals[code] += 1;
            console.error(
              `ERROR envoy native session ${this.session} context ${this.context}: catch-up refused the dead letter of the copy at mailbox_seq ${sequence} of ${mailbox_stream_id} with ${code} (of reason ${refusal.reason}; publication digest ${item.copy.publication_digest}); it passes with no dead letter`
            );
            return "excluded";
          }
          if (isRetryRefusal(reply.refusal)) {
            await this.sleep(reply.refusal.retry_after_ms);
            break;
          }
          const hold = DEAD_LETTER_HOLDS.find((held) => held === code);
          if (hold === undefined) throw new RefusedRequest("deadletter", code);
          this.deadLetterHolds[hold] += 1;
          const key = `${subject} ${mailbox_stream_id} ${sequence}`;
          if (!this.loggedHolds.has(key)) {
            this.loggedHolds.add(key);
            console.error(
              `ERROR envoy native session ${this.session} context ${this.context}: catch-up refused the dead letter of the copy at mailbox_seq ${sequence} of ${mailbox_stream_id} with ${code} (of reason ${refusal.reason}; publication digest ${item.copy.publication_digest}), which ends nothing; the copy and every later one of its order wait while the library asks again`
            );
          }
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        }
        case "no_responders":
          await this.sleep(this.periods.unavailableRetryMs);
          break;
        case "lost":
          break;
        case "closed":
          return "passed";
      }
    }
  }

  // ---- presence ----

  private writePresence(): void {
    const inbox = this.inbox;
    const presence = this.presence;
    if (this.stopped || inbox === undefined || presence === undefined) return;
    putPresence(inbox, presence, this.periods).catch(() => {
      this.presenceFailures += 1;
    });
  }

  // ---- the injected clock ----

  /** Runs `fire` once after `ms`, unless the session stops first. A wait past the longest timer,
   *  which a retry refusal's `retry_after_ms` may name, is cut to it. */
  private after(ms: number, fire: () => void): void {
    const cancel = this.clock.setTimer(Math.min(ms, NATIVE_TIMER_MAX_MS), () => {
      this.timers.delete(cancel);
      if (!this.stopped) fire();
    });
    this.timers.add(cancel);
  }

  /** Runs `fire` every `ms` until the session stops. */
  private every(ms: number, fire: () => void): void {
    this.after(ms, () => {
      fire();
      this.every(ms, fire);
    });
  }

  /** Resolves after `ms`, or when the session stops; a wait past the longest timer is cut to it. */
  private sleep(ms: number): Promise<void> {
    const { promise, resolve } = Promise.withResolvers<void>();
    const wake = () => {
      this.sleepers.delete(wake);
      resolve();
    };
    this.sleepers.add(wake);
    const cancel = this.clock.setTimer(Math.min(ms, NATIVE_TIMER_MAX_MS), () => {
      this.timers.delete(cancel);
      wake();
    });
    this.timers.add(cancel);
    return promise;
  }

  // ---- the end ----

  /**
   * Stops every step the session runs on its own: its waits and timers, the registration and the
   * registration again, the reconnect recovery, catch-up, handing items to the host, the role
   * receipts unless `keepReceipts`, the position writes, the sends and its live and control
   * subscriptions. The connection and the context inbox stay, for `release` or the end's
   * retirement. False when the session had stopped already.
   */
  private halt(keepReceipts = false): boolean {
    if (this.stopped) return false;
    this.stopped = true;
    const key = servedKey(this.session, this.context);
    if (served.get(key) === this) served.delete(key);
    for (const cancel of this.timers) cancel();
    this.timers.clear();
    for (const wake of [...this.sleepers]) wake();
    if (!keepReceipts) this.receipts?.close();
    this.halted.resolve();
    this.keeper?.close();
    for (const subscription of this.subscriptions) subscription.unsubscribe();
    this.subscriptions = [];
    return true;
  }

  /** Closes the context inbox, which ends every request still pending, and the connection, and
   *  resolves `ended` with `end`. */
  private async release(end: NativeSessionEnd): Promise<void> {
    this.inbox?.close();
    await this.connection?.close().catch(() => {});
    this.endWith(end);
  }

  private async stop(end: NativeSessionEnd): Promise<void> {
    if (!this.halt()) {
      // The receipt queues a handover left running would hold back the retirement awaited here.
      this.receipts?.close();
      await this.ended;
      return;
    }
    await this.release(end);
  }
}

/**
 * Starts session `options.session`'s context: dials, reads its position, subscribes and confirms
 * its subjects, and resolves; registration, catch-up, handling, the heartbeat and the presence
 * run on from there. It rejects when a step up to the confirmation fails.
 */
export async function startNativeSession(options: NativeSessionOptions): Promise<NativeSession> {
  const session = new Session(options);
  await session.start();
  return session;
}

/** A change of scope's new context, as `./scope` holds it. */
export interface ScopedContext {
  readonly context: HeldContext;
  /** Its start, up to its confirmed subjects, which rejects when a step fails or the context is
   *  closed first. */
  readonly ready: Promise<void>;
  /** Its first registration, which rejects when it is refused or the context stops first. */
  readonly registered: Promise<void>;
  /** Hands it what each context before it left. */
  takeOver(left: readonly HandedOver[]): void;
}

/**
 * Starts a change of scope's new context as `startNativeSession` does, holding its session mail
 * back until `takeOver`. It returns the context before its start ended, so a later change can
 * close it. The package's entry does not export it.
 */
export function startScopedContext(
  options: NativeSessionOptions,
  scoped: ScopedStart
): ScopedContext {
  const session = new Session(options, scoped);
  return {
    context: session,
    ready: session.start(),
    registered: session.registeredOnce(),
    takeOver: (left) => session.takeOver(left),
  };
}
