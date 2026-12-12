import {
  AGENT_INPUT_REFUSAL_CASES,
  AGENT_STREAM_PROTOCOL,
  type AgentInputRefusalCase,
  type AgentStreamControlMessage,
  type AgentStreamHistoryRequest,
  type AgentStreamInterrupt,
  agentStreamControlSubject,
  type CatchupFramesResult,
  type CatchupRefusal,
  type CatchupTailResult,
  type NativeHeaders,
  type NativeOrigin,
  parseAgentStreamHistoryRequest,
  parseAgentStreamInterrupt,
  parseSessionMailboxSubject,
  type RoleReceiptRequestRefusal,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts";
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
import { tailRestoredThrough } from "./activation";
import {
  CatchupClient,
  type CatchupClientVerb,
  type CatchupOutcome,
  isRetryRefusal,
} from "./catchup-client";
import { NATIVE_TIMER_MAX_MS, type NativeClock, type NativePeriods } from "./clock";
import { zeroCounts } from "./counts";
import { envelopeRefusal, readEnvelope } from "./envelope";
import {
  type AcceptedCopy,
  type AcceptedFrame,
  FRAME_DROP_REASONS,
  FrameAcceptance,
  type FrameDecision,
  type FrameDropReason,
  isAcceptedCopy,
  isAcceptedGap,
  type LiveBufferBound,
} from "./frame-acceptance";
import { frameGapReport, type HandleOutcome, type NativeGapReport, type NativeHost } from "./host";
import type { RandomBytes, RandomId128 } from "./ids";
import { ContextInbox, INBOX_DROP_REASONS, type InboxDropReason } from "./inbox";
import { copyOrigin } from "./origin";
import {
  natsPositionStore,
  type PositionDraft,
  type PositionEvent,
  PositionKeeper,
  PositionReadFailed,
  PositionUnconfirmed,
  positionRegistration,
  type RegistrationPair,
} from "./positions";
import {
  type NativePresenceMetadata,
  type PresenceEntry,
  presenceEntry,
  putPresence,
} from "./presence";
import { NativeSends, type PreparedSendResult, type SenderBudget } from "./publish";
import {
  inboxRoleServiceTransport,
  ROLE_RECEIPT_COUNTERS,
  type RoleReceiptCounter,
  type RoleReceiptQueueView,
  RoleReceipts,
} from "./receipts";
import {
  type NativeRoleReads,
  type RoleCatchupOutcome,
  type RoleCatchupRequest,
  type RoleDecision,
  type RoleDropReason,
  type RoleHold,
  RoleMailboxes,
  type RolePositionOutcome,
  type RoleReadAnswer,
  type RoleReadToken,
} from "./roles";
import {
  NATIVE_CONTEXT_ENDING,
  NATIVE_CONTEXT_HANDOVER,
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
 * 4. Register the context with the topics its host follows, one change under a change id that
 *    every retry of it keeps; a `transfer_pending` (or another retry refusal) is sent again after
 *    its interval, with no gap and no delivery, and a lost answer at once. The answer's commit
 *    answer names the registration in force (`registration_seq`, `registration_stream`), which the
 *    position and the activation point are bound to.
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
 * 7. Hand each accepted frame to the host in delivery order, one at a time: a copy with its
 *    verified origin, after which its position is written; a copy the host must never see, an
 *    agent-input copy the origin rule refuses or one whose body holds no envelope `EnvelopeSchema`
 *    takes (`envelope_refused`), is dead-lettered through catch-up and its position written as
 *    `refused` only once the dead letter is durable; a gap with its report; a replay with no
 *    position move. A marker
 *    of the context's own mailbox carries nothing for the host: no host call, and its position
 *    passes it as `accounted`. Once every frame a read brought is handled, a read that accounted
 *    for the mailbox through its tail moves the position as `accounted`: a merged read that
 *    ended before the activation point moves `read_seq` to that tail, past the copies the view
 *    excludes, and any read may move the watermark. While the host answers `wait`, nothing
 *    further is handed over and no position moves.
 *
 * A held role's frames go to the role adapter (`RoleMailboxes`), never to the position writer: it
 * releases them by the role's committed position, which the session reads through the caller's
 * `roleReads` for each hold and again after a replaced stream, and asks the caller's ordered role
 * catch-up read when a frame waits on its predecessor. Each role copy it releases goes to the host
 * in the same order as every other item, and then its receipt to the role service through
 * `RoleReceipts`: a handled receipt, or a refusal receipt for a copy the host must never see, as
 * above (never a catch-up dead letter). Each role gap goes to the host as a gap, and moves no
 * position and sends no receipt. Each reconnect starts the recovery of every receipt whose answer
 * was outstanding.
 *
 * The heartbeat sends a tail check every `heartbeatMs` and the presence is put every `presenceMs`,
 * both on the injected clock. Each reconnect confirms the subscriptions again and asks a new tail
 * answer before any frame's sequence is used. A tail check answering `retired` or `unknown`
 * registers the context again with the follows its host holds and reports one context gap.
 * A changed mailbox stream identity voids the position, reports a `stream_replaced` gap and reads
 * the new stream from its first copy, each copy through the host's durable handling.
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
  /** The copies refused because their body holds no envelope `EnvelopeSchema` takes. */
  readonly envelopeRefused: number;
  /** Dead letters the catch-up service answered `copy_not_found`: the copy was gone. */
  readonly deadLettersNotFound: number;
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
  readonly presence: NativePresenceMetadata;
  /** Each agent-stream control message that decoded. */
  readonly onAgentStreamControl: (control: AgentStreamControl) => void;
  /** The role catch-up read and the committed-position read, which the session calls for each
   *  role it holds. */
  readonly roleReads: NativeRoleReads;
  /** Whether the deployment sets a sender rate, which makes each counted send reserve first
   *  (`./publish`). The token answer carries no rate, so the caller supplies it. */
  readonly senderBudget: SenderBudget;
}

/** How a change of scope starts its new context (`changeNativeScope`, `./scope`). */
export interface ScopedStart {
  /** Resolves once the context the new one replaces has handed over: its handler stopped and its
   *  last receipt durable. Until then the new context is registered and reads nothing. */
  readonly handOver: Promise<void>;
}

export interface NativeSession {
  readonly session: string;
  readonly context: string;
  readonly admissionProfile: NativeAdmissionProfile;
  counters(): NativeSessionCounters;
  /** The context holds `hold`'s role under its epoch pair: once the pair's committed position is
   *  read, its role frames are taken from there. A hold of a role held already at another pair
   *  ends the earlier pair's receipts. */
  holdRole(hold: RoleHold): void;
  releaseRole(project: string, role: string): void;
  /** The receipt queue of a held role's mailbox. */
  roleReceiptQueue(project: string, role: string): RoleReceiptQueueView | undefined;
  /**
   * A send of `body` on `subject` from this context, with its publication id drawn; or why the
   * body cannot be sent, found before anything is reserved or published (`NativeSends.prepare`).
   */
  prepareSend(subject: string, body: Uint8Array): PreparedSendResult;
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
  /** A frame, `activated` when the context had passed its activation point before it. */
  | { readonly kind: "frame"; readonly accepted: AcceptedFrame; readonly activated: boolean }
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
    };

interface Attempt {
  readonly id: RandomId128;
  /** Its place in the order the session sends its tail and catch-up requests. */
  readonly sentAt: number;
  /** A merged read's registration in force when it was sent; none for an own-mailbox read. */
  readonly registration?: RegistrationPair;
  answer?: CatchupFramesResult;
}

/** What `handle` made of one item: done, or wait for the host. */
type Handled = "done" | "wait";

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
  constructor(verb: CatchupClientVerb, refusal: CatchupRefusal) {
    super(`the catch-up service refused the ${verb} request: ${refusal.code}`);
    this.name = "RefusedRequest";
  }
}

class Session implements NativeSession {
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
  private reregistering = false;
  private attempt: Attempt | undefined;
  /** Another attempt is owed once the outstanding one ends. */
  private catchupAgain = false;
  private catchupScheduled = false;
  private tailScheduled = false;
  /** How many tail and catch-up requests the session sent, which orders them. */
  private requestsSent = 0;
  /** The highest stream tail through which every copy of the mailbox was handled or excluded,
   *  under the identity the position counts in. */
  private accountedThrough: number | undefined;
  private queue: Work[] = [];
  private draining = false;
  /** The drain loop running now, which a hand-over waits out. */
  private drainDone: Promise<void> = Promise.resolve();
  private hostWaiting = false;
  /** The context hands its host items; a change of scope or a return to the legacy path takes
   *  its handler away. */
  private handing = true;
  /** A change of scope's new context: it reads nothing before the context it replaces has
   *  handed over. */
  private readonly scoped: ScopedStart | undefined;
  /** Settles once the first registration is answered, or the session stopped first. */
  private readonly firstRegistration = Promise.withResolvers<void>();
  private readonly controlDrops = zeroCounts(AGENT_STREAM_CONTROL_DROP_REASONS);
  private readonly refusedCases = zeroCounts(AGENT_INPUT_REFUSAL_CASES);
  private envelopeRefused = 0;
  private deadLettersNotFound = 0;
  private presenceFailures = 0;
  /** The presence each put writes, made once at the start (`presenceEntry`). */
  private presence: PresenceEntry | undefined;
  private positionWriteFailures = 0;
  private positionReadFailures = 0;

  constructor(options: NativeSessionOptions, scoped?: ScopedStart) {
    this.scoped = scoped;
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
    this.roles = new RoleMailboxes({ session: this.session, bound: options.liveBuffer });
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
      deadLettersNotFound: this.deadLettersNotFound,
      roles: this.roles.counters(),
      receipts: this.receipts?.counters() ?? zeroCounts(ROLE_RECEIPT_COUNTERS),
      presenceFailures: this.presenceFailures,
      positionWriteFailures: this.positionWriteFailures,
      positionReadFailures: this.positionReadFailures,
    };
  }

  holdRole(hold: RoleHold): void {
    if (this.stopped || this.receipts === undefined) return;
    const decisions = this.roles.hold(hold);
    this.receipts.hold(hold);
    this.actRoles(decisions);
  }

  releaseRole(project: string, role: string): void {
    if (this.stopped || this.receipts === undefined) return;
    this.receipts.release(project, role);
    this.actRoles(this.roles.release(project, role));
  }

  roleReceiptQueue(project: string, role: string): RoleReceiptQueueView | undefined {
    return this.receipts?.queue(project, role);
  }

  prepareSend(subject: string, body: Uint8Array): PreparedSendResult {
    return (this.sends as NativeSends).prepare(subject, body);
  }

  async close(): Promise<void> {
    await this.stop({ reason: "closed" });
  }

  /** The end operation's hold of the context (`endNativeSession`): every background step stops
   *  now, and only the connection and the context inbox stay, for the retirement. Undefined when
   *  the context had already stopped. */
  [NATIVE_CONTEXT_ENDING](): NativeContextEnding | undefined {
    if (!this.halt()) return undefined;
    const client = this.client as CatchupClient;
    return {
      context: this.context,
      clock: this.clock,
      newRequestId: () => client.newRequestId(),
      newChangeId: () => client.newChangeId(),
      retire: (requestId, change) => client.send("retire", requestId, { change }),
      close: () => this.release({ reason: "ended" }),
      suspend: () => this.release({ reason: "closed" }),
    };
  }

  /**
   * A change of scope's or a return to the legacy path's hold of the context: it hands its host
   * nothing more, waits until the item its host holds is done and every position write is
   * durable, so its last receipt is, and then holds the context as the end operation does.
   * Undefined when the context had already stopped.
   */
  async [NATIVE_CONTEXT_HANDOVER](): Promise<NativeContextEnding | undefined> {
    if (this.stopped) return undefined;
    this.handing = false;
    await this.drainDone;
    await this.keeper?.whenDurable();
    return this[NATIVE_CONTEXT_ENDING]();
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
        clock: this.clock,
        periods,
        random: options.random,
        senderBudget: options.senderBudget,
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
      });
      const position = await this.loadPosition(connection);
      this.acceptance = new FrameAcceptance({
        session: this.session,
        context: this.context,
        ...(position.mailbox_stream_id === undefined
          ? {}
          : {
              position: {
                mailboxStreamId: position.mailbox_stream_id,
                seq: BigInt(position.mailbox_seq),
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
    } catch (error) {
      await this.stop({ reason: "failed", error });
      throw error;
    }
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
        if (!outage || connection.isClosed()) throw error;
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
      }
    });
    for await (const status of connection.status()) {
      if (this.stopped) return;
      if (status.type === "reconnect") {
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

  /** Step 4, then step 5 and the heartbeat and presence. A change of scope's new context goes on
   *  past its registration only once the context it replaces has handed over. */
  private async registerAndRun(): Promise<void> {
    try {
      if (!(await this.register())) {
        this.firstRegistration.reject(new Error("the session stopped before it was registered"));
        return;
      }
      this.firstRegistration.resolve();
      if (this.scoped !== undefined) {
        await this.scoped.handOver;
        if (this.stopped) return;
      }
      this.registered = true;
      this.act((this.acceptance as FrameAcceptance).connected());
      this.writePresence();
      this.every(this.periods.heartbeatMs, () => {
        if (this.registered) this.sendTail();
      });
      this.every(this.periods.presenceMs, () => this.writePresence());
      this.drain();
    } catch (error) {
      this.firstRegistration.reject(error);
      await this.stop({ reason: "failed", error });
    }
  }

  /**
   * Registers the context with the topics its host follows: one change, whose change id every
   * retry sends again, sending the same request again after each retry refusal's interval and
   * after a lost answer, so a retry is the same registration. False when the session stopped
   * first.
   */
  private async register(): Promise<boolean> {
    const client = this.client as CatchupClient;
    const { scope, read_only, projects } = this.options.tokenAnswer;
    const topics = [...(await this.host.follows())];
    const requestId = client.newRequestId();
    const change = client.newChangeId();
    for (;;) {
      if (this.stopped) return false;
      const outcome = await client.send("register", requestId, {
        change,
        scope,
        read_only,
        projects,
        topics,
      });
      // An answer that comes once the session stopped, or once the end began, registers nothing.
      if (this.stopped) return false;
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if ("refusal" in reply) {
            if (!isRetryRefusal(reply.refusal)) {
              throw new RefusedRequest("register", reply.refusal);
            }
            await this.sleep(reply.refusal.retry_after_ms);
            break;
          }
          const { result } = reply;
          const keeper = this.keeper as PositionKeeper;
          keeper.apply({ type: "identity", mailboxStreamId: result.mailbox_stream_id });
          keeper.apply({ type: "registration", answer: result });
          const acceptance = this.acceptance as FrameAcceptance;
          acceptance.registered(result.commit, result.mailbox_stream_id);
          // The merged view starts again from `read_seq` 0: the next tail answer reads it, however
          // far the context accounted for the stream before.
          if (!acceptance.activated()) this.accountedThrough = undefined;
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

  /** A tail check answered `retired` or `unknown`: register again, and report one gap. */
  private contextGone(refusal: CatchupRefusal): void {
    if (this.reregistering || this.stopped) return;
    this.reregistering = true;
    this.registered = false;
    const report: NativeGapReport =
      refusal.code === "retired"
        ? {
            session: this.session,
            mailbox: "context",
            kind: "context_retired",
            retirementSeq: BigInt(refusal.retirement_seq as number),
            reload: "session_mail",
          }
        : {
            session: this.session,
            mailbox: "context",
            kind: "context_unknown",
            reload: "session_mail",
          };
    this.queue.push({ kind: "gap", report });
    void this.register()
      .then((done) => {
        if (!done) return;
        this.reregistering = false;
        this.registered = true;
        this.act((this.acceptance as FrameAcceptance).connected());
        this.drain();
      })
      .catch((error: unknown) => this.stop({ reason: "failed", error }));
  }

  // ---- the frame-acceptance decisions ----

  private act(decisions: readonly FrameDecision[]): void {
    for (const decision of decisions) {
      switch (decision.type) {
        case "buffer":
          break;
        case "start_tail_read":
          this.sendTail();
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
          this.queue.push({
            kind: "frame",
            accepted: decision.frame,
            activated: decision.activated,
          });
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
        case "merged_read":
          this.requestCatchup();
          break;
      }
    }
    this.checkAttempt();
    this.drain();
  }

  /** The mailbox stream was replaced: the position counts from 0 under the new identity, the
   *  host is told, and the mailbox is read from its first copy. */
  private streamReplaced(current: string): void {
    this.keeper?.apply({ type: "identity", mailboxStreamId: current });
    this.accountedThrough = undefined;
    this.attempt = undefined;
    this.queue.push({
      kind: "gap",
      report: {
        session: this.session,
        mailbox: "stream",
        subject: this.ownMailbox,
        mailboxStreamId: current,
        kind: "stream_replaced",
        reload: "session_mail",
      },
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
          this.later(decision.delayed, () => this.readRole(decision.token, decision.request));
          break;
        case "read_position":
          this.later(decision.delayed, () => this.readRolePosition(decision.token, decision.hold));
          break;
      }
    }
    this.drain();
  }

  /** Runs `run` now, or after the unavailable interval when `delayed`. */
  private later(delayed: boolean, run: () => void): void {
    if (delayed) this.after(this.periods.unavailableRetryMs, run);
    else run();
  }

  /** The caller's ordered role catch-up read; a read that throws got no answer, and so does an
   *  answer whose gaps the contracts' digests refuse. */
  private readRole(token: RoleReadToken, request: RoleCatchupRequest): void {
    const read = (outcome: RoleCatchupOutcome) => {
      if (this.stopped) return;
      const answer = outcome.type === "answer" ? this.takeRoleAnswer(request, outcome) : undefined;
      let decisions: readonly RoleDecision[] | undefined;
      try {
        if (answer !== undefined) decisions = this.roles.catchupAnswered(token, answer);
      } catch {
        decisions = undefined;
      }
      this.actRoles(decisions ?? this.roles.catchupLost(token));
    };
    this.options.roleReads.catchup(request).then(read, () => read({ type: "lost" }));
  }

  /**
   * A role catch-up answer as the role adapter takes it: each frame through the frame-acceptance
   * rule for frames of a read. Undefined, so the read counts as lost, when the answer read another
   * identity than the one held (a held one asks the tail check, which settles which is current),
   * or when a frame is refused.
   */
  private takeRoleAnswer(
    request: RoleCatchupRequest,
    answer: Extract<RoleCatchupOutcome, { readonly type: "answer" }>
  ): RoleReadAnswer | undefined {
    const acceptance = this.acceptance as FrameAcceptance;
    const held = acceptance.heldIdentity();
    if (answer.mailboxStreamId !== held) {
      if (held !== undefined) this.sendTail();
      return undefined;
    }
    const mailbox = roleMailboxSubject(request.project, request.role);
    const items: RoleReadAnswer["items"][number][] = [];
    for (const item of answer.items) {
      if (item.type === "gap") {
        items.push(item);
        continue;
      }
      const frame = acceptance.acceptReadFrame(mailbox, item.headers, item.payload);
      if (frame === undefined) return undefined;
      items.push({ type: "frame", frame });
    }
    return { mailboxStreamId: answer.mailboxStreamId, items };
  }

  /** The caller's read of the hold's committed position; a read that throws got no answer, and so
   *  does a position that is no sequence. */
  private readRolePosition(token: RoleReadToken, hold: RoleHold): void {
    const read = (outcome: RolePositionOutcome) => {
      if (this.stopped) return;
      let decisions: readonly RoleDecision[] | undefined;
      try {
        if (outcome.type === "position") {
          decisions = this.roles.positionRead(token, outcome.position);
        }
      } catch {
        decisions = undefined;
      }
      this.actRoles(decisions ?? this.roles.positionLost(token));
    };
    this.options.roleReads.committedPosition(hold).then(read, () => read({ type: "lost" }));
  }

  // ---- tail checks ----

  private sendTail(): void {
    const client = this.client;
    const acceptance = this.acceptance;
    if (this.stopped || client === undefined || acceptance === undefined) return;
    const requestId = client.newRequestId();
    acceptance.tailSent(requestId);
    const sentAt = ++this.requestsSent;
    void client
      .send("tail", requestId, {})
      .then((outcome) => this.tailOutcome(requestId, sentAt, outcome));
  }

  private tailOutcome(
    requestId: RandomId128,
    sentAt: number,
    outcome: CatchupOutcome<"tail">
  ): void {
    const acceptance = this.acceptance;
    if (this.stopped || acceptance === undefined || outcome.type === "closed") return;
    if (outcome.type === "answer" && "result" in outcome.value) {
      const { result } = outcome.value;
      this.act(acceptance.tailAnswered(requestId, result, tailRestoredThrough(result)));
      this.tailAnswered(result, sentAt);
      return;
    }
    this.act(acceptance.tailLost(requestId));
    if (outcome.type === "answer" && "refusal" in outcome.value) {
      const { refusal } = outcome.value;
      if (refusal.code === "retired" || refusal.code === "unknown") {
        this.contextGone(refusal);
        return;
      }
      if (!isRetryRefusal(refusal)) {
        void this.stop({ reason: "failed", error: new RefusedRequest("tail", refusal) });
        return;
      }
      this.retryTail(refusal.retry_after_ms);
      return;
    }
    this.retryTail(this.periods.unavailableRetryMs);
  }

  /** A tail check got no answer: another after `ms` while the context holds no identity; else the
   *  next heartbeat's check serves. */
  private retryTail(ms: number): void {
    if (this.acceptance?.heldIdentity() !== undefined || this.tailScheduled) return;
    this.tailScheduled = true;
    this.after(ms, () => {
      this.tailScheduled = false;
      if (this.acceptance?.heldIdentity() === undefined) this.sendTail();
    });
  }

  /** The tail answer of the check sent `sentAt`th: a read when the stream's tail passed what the
   *  context accounted for, unless an attempt sent after that check, whose read captures a tail at
   *  least as late, is outstanding. */
  private tailAnswered(result: CatchupTailResult, sentAt: number): void {
    const keeper = this.keeper as PositionKeeper;
    keeper.apply({ type: "identity", mailboxStreamId: result.mailbox_stream_id });
    if (!this.registered || this.acceptance?.heldIdentity() !== result.mailbox_stream_id) return;
    if (this.accountedThrough === undefined || result.tail_seq > this.accountedThrough) {
      if (this.attempt === undefined || this.attempt.sentAt < sentAt) this.requestCatchup();
    } else if (this.attempt === undefined && this.queue.length === 0) {
      // Nothing was stored since the context accounted for the stream: the check itself
      // accounts for the mailbox through its tail.
      keeper.offerWatermark(result.mailbox_stream_id, result.tail_seq, result.tail_at);
    }
  }

  // ---- catch-up reads ----

  /** A read of the mailbox from the durable cursor, now or once the outstanding one ends, the
   *  scheduled retry fires, the context is registered and holds the stream's identity. */
  private requestCatchup(): void {
    if (this.stopped) return;
    if (
      !this.registered ||
      this.acceptance?.heldIdentity() === undefined ||
      this.attempt !== undefined ||
      this.catchupScheduled
    ) {
      this.catchupAgain = true;
      return;
    }
    this.startAttempt();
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
          if (refusal.code === "retired" || refusal.code === "unknown") {
            this.contextGone(refusal);
            return;
          }
          if (!isRetryRefusal(refusal)) {
            void this.stop({ reason: "failed", error: new RefusedRequest("catchup", refusal) });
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
          this.sendTail();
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
   *  the view through it was handed over, and every other copy there the view excludes. */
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
    if (answer.gap !== null) {
      this.queue.push({
        kind: "gap",
        report: {
          session: this.session,
          mailbox: "session",
          subject: this.ownMailbox,
          mailboxStreamId: answer.mailbox_stream_id,
          kind: answer.gap.kind,
          firstSeq: answer.gap.first_seq,
          reload: "session_mail",
        },
      });
    }
    if (answer.bound_ended) {
      this.catchupAgain = true;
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

  // ---- handing items to the host ----

  /** Hands queued items to the host, one at a time, while the context is registered, still holds
   *  its handler and the host is not waiting. */
  private drain(): void {
    if (this.draining || this.stopped) return;
    this.draining = true;
    this.drainDone = this.drainQueue().catch((error: unknown) =>
      this.stop({ reason: "failed", error })
    );
  }

  /** It clears `draining` in the same turn it finds nothing to hand over, so an item queued after
   *  that starts the next drain rather than waiting on this one. */
  private async drainQueue(): Promise<void> {
    try {
      while (!this.stopped && this.registered && this.handing && !this.hostWaiting) {
        const work = this.queue[0];
        if (work === undefined) return;
        if ((await this.handle(work)) === "wait") {
          this.hostWaiting = true;
          this.after(this.periods.hostRetryMs, () => {
            this.hostWaiting = false;
            this.drain();
          });
          return;
        }
        if (this.queue[0] === work) this.queue.shift();
      }
    } finally {
      this.draining = false;
    }
  }

  private async handle(work: Work): Promise<Handled> {
    const keeper = this.keeper as PositionKeeper;
    switch (work.kind) {
      case "accounted":
        if (keeper.current().mailbox_stream_id === work.mailboxStreamId) {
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
        return "done";
      case "gap":
        return this.reportGap(work.report);
      case "frame":
        return this.handleFrame(work.accepted, work.activated);
      case "role_copy":
        return this.handleRoleCopy(work.accepted, work.hold);
    }
  }

  private async reportGap(report: NativeGapReport): Promise<Handled> {
    const answer = await this.host.reportGap(report);
    if (answer === "wait") return "wait";
    if (report.mailbox !== "role") {
      const keeper = this.keeper as PositionKeeper;
      const mailboxStreamId =
        report.mailbox === "context" ? keeper.current().mailbox_stream_id : report.mailboxStreamId;
      if (mailboxStreamId !== undefined) await keeper.commit({ type: "gap", mailboxStreamId });
    }
    return "done";
  }

  private async handleFrame(accepted: AcceptedFrame, activated: boolean): Promise<Handled> {
    if (isAcceptedGap(accepted)) return this.reportGap(frameGapReport(accepted));
    if (!isAcceptedCopy(accepted)) {
      this.passMarker(accepted, activated);
      return "done";
    }
    // A copy carries no gap: the contracts' frame decoder refuses gap headers on a copy. A
    // catch-up read's retention gap comes in its answer, which `checkAttempt` reports after the
    // read's copies, and a stored gap marker is a frame of its own (`isAcceptedGap` above).
    const verified = this.verifyCopy(accepted);
    if ("refused" in verified) return this.refuse(accepted, verified.refused);
    const answer = await this.show(accepted, verified.origin);
    if (answer === "wait") return "wait";
    const event = this.copyEvent(accepted, answer === "applied" ? "handled" : "repeat");
    if (event !== undefined) await (this.keeper as PositionKeeper).commit(event);
    return "done";
  }

  /**
   * A held role's copy: shown to the host with its verified origin, then its handled receipt
   * queued under `hold`. A copy the host must never see (`verifyCopy`) reaches no host callback;
   * its refusal receipt takes the copy's place in the receipt order, since only the role service
   * moves a role mailbox's position past a refused copy.
   */
  private async handleRoleCopy(accepted: AcceptedCopy, hold: RoleHold): Promise<Handled> {
    const receipts = this.receipts as RoleReceipts;
    const { sequence } = accepted.frame;
    const verified = this.verifyCopy(accepted);
    if ("refused" in verified) {
      receipts.enqueue(hold, sequence, verified.refused);
      return "done";
    }
    if ((await this.show(accepted, verified.origin)) === "wait") return "wait";
    receipts.enqueue(hold, sequence);
    return "done";
  }

  /**
   * The verified origin of a copy, or the permanent refusal that takes the copy's place, counted:
   * an agent-input copy the origin rule refuses (`agent_input_refused` with its case), then a body
   * that holds no envelope the contracts' `EnvelopeSchema` takes (`readEnvelope`), in the order Go's
   * native client reads a copy. A body of format 1, which every envelope without a `format` field
   * is, is parsed strictly, so a copy whose `payload_summary` is blank and that has no payload,
   * which holds no text to read, is refused rather than shown.
   */
  private verifyCopy(
    accepted: AcceptedCopy
  ): { readonly origin: NativeOrigin } | { readonly refused: RoleReceiptRequestRefusal } {
    const verified = copyOrigin(accepted);
    if ("refused" in verified) {
      const { reason, case: refusalCase } = verified.refused;
      this.refusedCases[refusalCase] += 1;
      return { refused: { reason, detail: refusalCase } };
    }
    const read = readEnvelope(accepted.payload);
    if ("envelope" in read) return verified;
    this.envelopeRefused += 1;
    return { refused: envelopeRefusal(read.error) };
  }

  /** Hands the host one accepted copy, keyed by the receiving session and its digest. */
  private show(accepted: AcceptedCopy, origin: NativeOrigin): Promise<HandleOutcome> {
    const { frame, payload, replay, session } = accepted;
    return this.host.handle({
      session,
      publicationDigest: frame.item.copy.publication_digest,
      origin,
      envelope: payload,
      mailbox: {
        subject: frame.subject,
        sequence: frame.sequence,
        mailboxStreamId: frame.mailbox_stream_id,
      },
      replay,
    });
  }

  /** The position event of a copy of one of the session's mailboxes, none for a replay or a
   *  role copy. */
  private copyEvent(
    accepted: AcceptedCopy,
    outcome: "handled" | "repeat" | "refused"
  ): PositionEvent | undefined {
    const { frame, replay } = accepted;
    if (replay || frame.mailbox !== "session") return undefined;
    const place = {
      mailboxStreamId: frame.mailbox_stream_id,
      seq: Number(frame.sequence),
      own: frame.subject === this.ownMailbox,
    };
    if (outcome === "refused") return { type: "copy", outcome, place };
    const { source_stream_id, source_seq } = frame.item.copy;
    if (source_stream_id === undefined || source_seq === undefined) return undefined;
    return {
      type: "copy",
      outcome,
      place,
      source: { streamId: source_stream_id, seq: Number(source_seq) },
    };
  }

  /**
   * A marker of the context's own mailbox, which carries nothing for the host and reaches no host
   * callback: once every item before it is handled, the position passes it, `read_seq` and, when
   * the context had passed its activation point before it, `mailbox_seq` with it. A replay, or a
   * marker of another mailbox, which no merged view holds, moves nothing.
   */
  private passMarker(accepted: AcceptedFrame, activated: boolean): void {
    const { frame, replay } = accepted;
    if (replay || frame.item.type !== "marker" || frame.subject !== this.ownMailbox) return;
    (this.keeper as PositionKeeper).apply({
      type: "marker",
      mailboxStreamId: frame.mailbox_stream_id,
      seq: Number(frame.sequence),
      activated,
    });
  }

  /** A copy the host must never see (`verifyCopy`): no host call; dead-lettered through catch-up,
   *  and its position moved as `refused` once the dead letter is durable. A replay of one is
   *  refused again and moves nothing. */
  private async refuse(
    accepted: AcceptedCopy,
    refusal: RoleReceiptRequestRefusal
  ): Promise<Handled> {
    if (accepted.replay) return "done";
    const stored = await this.deadLetter(accepted.frame.sequence, refusal);
    if (stored) {
      const event = this.copyEvent(accepted, "refused");
      if (event !== undefined) await (this.keeper as PositionKeeper).commit(event);
    }
    return "done";
  }

  /**
   * Sends the dead letter of the copy at `seq` until the catch-up service stores it: the same
   * request again after a retry refusal's interval or a lost answer. True once it is durable;
   * false when the copy was gone (`copy_not_found`) or the session stopped.
   */
  private async deadLetter(seq: bigint, refusal: RoleReceiptRequestRefusal): Promise<boolean> {
    const client = this.client as CatchupClient;
    const requestId = client.newRequestId();
    const body = { mailbox_seq: Number(seq), ...refusal };
    for (;;) {
      if (this.stopped) return false;
      const outcome = await client.send("deadletter", requestId, body);
      switch (outcome.type) {
        case "answer": {
          const reply = outcome.value;
          if (!("refusal" in reply)) return true;
          if (reply.refusal.code === "copy_not_found") {
            this.deadLettersNotFound += 1;
            return false;
          }
          if (!isRetryRefusal(reply.refusal)) {
            throw new RefusedRequest("deadletter", reply.refusal);
          }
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
   * receipts, the position writes, the sends and its live and control subscriptions. The
   * connection and the context inbox stay, for `release` or the end's retirement. False when the
   * session had stopped already.
   */
  private halt(): boolean {
    if (this.stopped) return false;
    this.stopped = true;
    for (const cancel of this.timers) cancel();
    this.timers.clear();
    for (const wake of [...this.sleepers]) wake();
    this.receipts?.close();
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

/**
 * Starts a change of scope's new context as `startNativeSession` does, going on past its
 * registration only once `scoped.handOver` resolves. It resolves with the context and its first
 * registration, which rejects when the registration is refused or the context stops first. The
 * package's entry does not export it.
 */
export async function startScopedContext(
  options: NativeSessionOptions,
  scoped: ScopedStart
): Promise<{ readonly context: NativeSession; readonly registered: Promise<void> }> {
  const session = new Session(options, scoped);
  await session.start();
  return { context: session, registered: session.registeredOnce() };
}
