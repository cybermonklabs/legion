import { agentSubject, NO_PROJECT } from "@legion/contracts";
import {
  AGENT_INPUT_REFUSED,
  buildRoleCopyHeader,
  buildServiceFrame,
  type DeadLetter,
  deadLetterIdentity,
  decodeDeadLetter,
  decodeRoleLeaseReadRequest,
  decodeRoleReceiptRequest,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_ROLE_SERVICE_PREFIX,
  encodeRoleLeaseRead,
  encodeRoleReceiptAnswer,
  formatSequence,
  MAILBOX_STREAM_ID_HEADER,
  msgIdPublicationId,
  NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER,
  NATS_TTL_HEADER,
  type NativeHeaders,
  parseNatsTimeStamp,
  ROLE_COPY_TTL,
  type RoleHolderState,
  type RoleLeaseRead,
  type RoleReceiptAnswer,
  type RoleReceiptRefusal,
  type RoleReceiptRequest,
  type RoleServingSide,
  type RoleSessionVerb,
  roleMailboxSubject,
  type StoredCopy,
  sessionLiveSubject,
} from "@legion/contracts/envoy-native";
import { type JetStreamManager, jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import type { RoleGapKind } from "../../src/native/host";
import { headerEntries } from "../../src/native/session";
import { mailboxesState, msgHeaders } from "./cluster";
import { type RoleGapMarker, roleGapHeaders } from "./frame-builders";

export type RoleCatchupGap =
  | { readonly form: "scalar"; readonly kind: RoleGapKind; readonly coveredSeq: bigint }
  | {
      readonly form: "range";
      readonly kind: "retention";
      readonly from: bigint;
      readonly through: bigint;
    };

export type RoleCatchupItem =
  | { readonly type: "frame"; readonly headers: NativeHeaders; readonly payload: Uint8Array }
  | { readonly type: "gap"; readonly gap: RoleCatchupGap };

export type RoleCatchupOutcome =
  | {
      readonly type: "answer";
      readonly mailboxStreamId: string;
      readonly items: readonly RoleCatchupItem[];
    }
  | { readonly type: "lost" };

/**
 * A stand-in of the role service for one role, in the store account. It stores role copies and
 * gap markers on the role's mailbox in ENVOY_MAILBOXES, each under the leader's
 * last-subject-sequence check of its stored predecessor; it publishes live role frames of what is
 * stored, through the contracts' frame builder, to the lease holder's context live subject; and it
 * serves the holder's role receipts and lease reads through the contracts' codecs.
 *
 * Its subjects: a lease read on `envoy.roles.v1.read.session.<sid>.<ctx>`, and a receipt on
 * `envoy.roles.v1.receipt.session.<sid>.<ctx>`, the subjects the contracts' `roleSessionSubject`
 * builds (`src/envoy-native-roles.ts`); the role service's spec names its read endpoint
 * `envoy.roles.v1.read.<kind>.<caller>` and no receipt subject of its own. A request with no
 * reply subject is dropped and not recorded. A lease read whose request decodes and names the
 * stand-in's project and role is answered with its lease; any other is recorded and not answered.
 *
 * A receipt at the lease's holder session and epoch pair commits: the position moves to the
 * receipt's sequence when that is above it, a lease write, and the answer is success with the
 * position. A refusal receipt that moves the position first stores the role form of the copy's
 * dead-letter record (`decodeDeadLetter`), since a refused copy must not disappear from both the
 * mailbox's pending work and the dead-letter store; it names the lease's holder and epoch pair
 * whose refusal it records, and its sender routing names the sender `storeCopy` was given, on that
 * sender's direct subject in the copy's origin project, since a stored copy carries only its
 * publication digest.
 * A receipt of another session, or with no lease held, is refused `other_holder`; one at another
 * pair `other_pair`, whatever its sequence. A receipt for another role's mailbox is recorded and
 * not answered. A test can answer the next receipts `retry`, refuse them, commit them and drop
 * their answers, or hold them undecided until it releases them, which decides each against the
 * lease and position then.
 *
 * It removes a stored item as the role service does: deleted as a decided gap of its kind
 * (`expire`), or compacted under a retention descriptor (`compact`); a removed item keeps its place
 * in the current history, so a later copy's stored predecessor still names it.
 *
 * The ordered-read backend supplies stored history to role-read-stand-in.ts, which writes the
 * declared catch-up frames and answer on NATS. It answers only the lease holder and keeps deleted
 * copies and retention descriptors in stored order: above the requested position it names the whole
 * history, and at or below it each decided gap and descriptor whose evidence the stand-in still
 * owes, since the contracts' role catch-up answer keeps gap evidence at or below the requested
 * position. Evidence is owed until the stand-in sends it once, in a gap frame or a read. A restore
 * forgets that old history.
 *
 * It leaves out the rest of the role service: sends, the lease bucket and its compare-and-set,
 * holder changes of its own, sweeps and the deadlines that decide a gap.
 */

/** The lease of the role, as the stand-in holds and reads it. */
export type RoleLease =
  | {
      readonly kind: "held";
      /** The holder session and the context whose live subject gets the role frames. */
      readonly sid: string;
      readonly ctx: string;
      readonly generation: bigint;
      readonly epoch: bigint;
      /** `live` unless given. */
      readonly holderState?: RoleHolderState;
      /** The holder's client instance id; empty, as for a connection that names none, unless
       *  given. */
      readonly clientInstanceId?: string;
      /** `role_service` unless given. */
      readonly servingSide?: RoleServingSide;
    }
  | {
      readonly kind: "vacant";
      readonly generation: bigint;
      readonly epoch: bigint;
      readonly servingSide?: RoleServingSide;
    }
  | { readonly kind: "no_lease" };

/** One request a role session sent the stand-in. */
export interface RoleRequestRecord {
  readonly sid: string;
  readonly ctx: string;
  /** The stand-in's clock when it arrived. */
  readonly receivedAt: number;
  readonly body: string;
  /** Where its answer goes, which {@link RoleStandIn.answerLate} answers. */
  readonly reply: string;
}

/** One receipt the stand-in received. */
export interface RoleReceiptRecord extends RoleRequestRecord {
  /** The request as it decoded, undefined for one the decoder refuses. */
  readonly request?: RoleReceiptRequest;
  /** The answer the stand-in decided, undefined for one it does not answer or holds undecided. */
  readonly answer?: RoleReceiptAnswer;
  /** What became of the receipt: answered, held undecided until `releaseHeld`, or committed with
   *  its answer dropped. */
  readonly fate?: "sent" | "held" | "dropped";
}

/** A dead-letter record a refusal receipt stored, and the project's position just before. */
export interface StoredRoleDeadLetter {
  readonly record: DeadLetter;
  readonly positionBeforeStore: bigint;
}

/** One ordered role history read by the wire fixture. */
export interface RoleCatchupReadRecord {
  readonly sid: string;
  readonly after: bigint;
  readonly receivedAt: number;
}

/** A copy or gap marker the stand-in stored: its sequence and stored predecessor. */
export interface StoredRoleItem {
  readonly sequence: bigint;
  readonly predecessor: bigint;
}

/** A role copy to store: the send's original destination, its sender and publication id, the
 *  project fan-out resolved for it (empty for none) and its envelope. */
export interface RoleCopy {
  readonly originSubject: string;
  readonly sender: string;
  readonly publicationId: string;
  readonly originProject: string;
  readonly envelope: Uint8Array;
}

export interface RoleStandInOptions {
  /** A store-account connection (`cluster.connectStore("roles")`), which the stand-in uses and
   *  leaves open. */
  readonly connection: NatsConnection;
  readonly project: string;
  readonly role: string;
  readonly lease: RoleLease;
  /** The project's committed position on the role mailbox: 0 unless given. */
  readonly position?: bigint;
  /** The stand-in's clock, milliseconds since the Unix epoch: its receive times and an unstored
   *  gap frame's stored time. `Date.now` unless given. */
  readonly now?: () => number;
}

export interface RoleStandIn {
  readonly project: string;
  readonly role: string;
  /** The role's mailbox subject. */
  readonly mailbox: string;
  /** Every receipt, in the order it arrived. */
  readonly receipts: readonly RoleReceiptRecord[];
  /** Every dead-letter record a refusal receipt stored, in the order stored. */
  readonly deadLetters: readonly StoredRoleDeadLetter[];
  /** Every lease read, in the order it arrived. */
  readonly leaseReads: readonly RoleRequestRecord[];
  /** Every ordered role history read, in arrival order. */
  readonly catchupReads: readonly RoleCatchupReadRecord[];
  /** The project's committed position. */
  readonly position: bigint;
  /** How many receipts moved the committed position, each a write of the lease. */
  readonly leaseWrites: number;
  /** The mailbox's history in stored order for session `sid`: every item above `after`, and at or
   *  below it each decided gap and descriptor still owed; `lost` unless `sid` holds the lease.
   *  role-read-stand-in.ts writes it on the declared role catch-up wire. */
  orderedRead(sid: string, after: bigint): Promise<RoleCatchupOutcome>;
  /** Sets the committed position, which a later commit and a duplicate's success name. */
  setPosition(position: bigint): void;
  /** Sets the lease: another holder or pair, a vacant lease or none. */
  setLease(lease: RoleLease): void;
  /** Stores `copy` on the role mailbox after its last item, with `Nats-TTL: never`. */
  storeCopy(copy: RoleCopy): Promise<StoredRoleItem>;
  /** `copy` as `storeCopy` would store it now: after the mailbox's last item, its predecessor, at
   *  the stream's next sequence, with a stored time whose fraction has nine digits, the longest
   *  that NATS writes. */
  nextCopy(copy: RoleCopy): Promise<{ readonly stored: StoredCopy; readonly predecessor: bigint }>;
  /** Stores a gap marker on the role mailbox after its last item: a scalar gap covering
   *  `covered` (a `lost` marker covers itself), or a retention descriptor (`from`, `through`]. */
  storeGapMarker(marker: RoleGapMarker): Promise<StoredRoleItem>;
  /** Deletes the stored item at `sequence` as a decided gap of `kind`, which role catch-up names
   *  in its place, and owes its evidence. */
  expire(sequence: bigint, kind: RoleGapKind): Promise<void>;
  /** Installs the retention descriptor (`from`, `through`] and deletes every item stored in it,
   *  which role catch-up then names as one range gap, and owes its evidence. */
  compact(from: bigint, through: bigint): Promise<void>;
  /** ENVOY_MAILBOXES was replaced: every item, removal and descriptor of the old stream is
   *  forgotten. */
  streamReplaced(): void;
  /** Publishes the live role frame of the item stored at `sequence` to the holder context's live
   *  subject, under the lease's holder and pair and the stream's identity now. */
  sendFrame(sequence: bigint): Promise<void>;
  /** Publishes a live role frame of a gap stored nowhere, as the item at `sequence` after
   *  `predecessor`: a gap the service decided without a marker, whose evidence is then owed no
   *  longer. */
  sendGapFrame(gap: {
    readonly sequence: bigint;
    readonly predecessor: bigint;
    readonly marker: RoleGapMarker;
  }): Promise<void>;
  /** Answers the next `times` receipts `retry` with `retryAfterMs` (`Retry-After`), committing
   *  nothing. */
  retryNext(retryAfterMs: number, times?: number): void;
  /** Refuses the next `times` receipts for `reason`, whatever the lease says. */
  refuseNext(reason: RoleReceiptRefusal, times?: number): void;
  /** Commits the next `times` receipts as usual and sends none of their answers. */
  commitAndDropNext(times?: number): void;
  /** Holds the next `times` receipts undecided until `releaseHeld`. */
  holdNext(times?: number): void;
  /** Decides every held receipt against the lease and the position now, in the order they were
   *  held, sends each answer, and returns how many it sent. */
  releaseHeld(): number;
  /**
   * Sends `answer`, whatever the lease says, for `receipt`, which the stand-in holds unanswered, as
   * a late answer reaches a request: the receipt is held no longer. A service import carries one
   * answer to a request across the account boundary, so a request answered already gets none.
   */
  answerLate(receipt: RoleReceiptRecord, answer: RoleReceiptAnswer): void;
  /** Stops serving: drains its subscriptions and sends no held answer. */
  close(): Promise<void>;
}

type ReceiptAction =
  | { readonly kind: "retry"; readonly retryAfterMs: number }
  | { readonly kind: "refuse"; readonly reason: RoleReceiptRefusal }
  | { readonly kind: "drop" }
  | { readonly kind: "hold" };

/** An item the stand-in stored on the mailbox, and how it left the stream if it did. */
interface MailboxItem {
  readonly sequence: bigint;
  /** What a refusal receipt's dead-letter record names of a copy; a gap marker has none. */
  readonly copy?: {
    readonly mailboxStreamId: string;
    readonly sender: string;
    readonly originProject: string;
  };
  removed?: RoleGapKind | "compacted";
  /** The stand-in sent the evidence of the gap it decided here, in a gap frame or a read. */
  gapSent?: boolean;
}

/** Starts the stand-in on `options.connection`, subscribed once the returned promise resolves. */
export async function roleStandIn(options: RoleStandInOptions): Promise<RoleStandIn> {
  const { connection, project, role } = options;
  const now = options.now ?? Date.now;
  const mailbox = roleMailboxSubject(project, role);
  const jsm: JetStreamManager = await jetstreamManager(connection, { checkAPI: false });
  const js = jetstream(connection);
  const receipts: RoleReceiptRecord[] = [];
  const deadLetters = new Map<string, StoredRoleDeadLetter>();
  const leaseReads: RoleRequestRecord[] = [];
  const catchupReads: RoleCatchupReadRecord[] = [];
  const actions: ReceiptAction[] = [];
  let items: MailboxItem[] = [];
  let descriptors: { readonly from: bigint; readonly through: bigint; sent: boolean }[] = [];
  let lease = options.lease;
  let position = options.position ?? 0n;
  let leaseWrites = 0;

  function queue(action: ReceiptAction, times: number): void {
    if (!Number.isSafeInteger(times) || times < 1) throw new RangeError(`${times} is no count`);
    for (let i = 0; i < times; i++) actions.push(action);
  }

  /** The last sequence of the role mailbox subject, read from the stream's leader, 0 for none. */
  async function lastOnMailbox(): Promise<bigint> {
    const last = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox });
    return BigInt(last?.seq ?? 0);
  }

  /** The headers `storeCopy` stores `copy` under, after `predecessor` in the stream `identity`. */
  function copyHeaders(copy: RoleCopy, predecessor: bigint, identity: string): NativeHeaders {
    return buildRoleCopyHeader({
      originSubject: copy.originSubject,
      sender: copy.sender,
      publicationId: msgIdPublicationId(copy.publicationId),
      originProject: copy.originProject,
      mailboxSubject: mailbox,
      mailboxStreamId: identity,
      predecessor,
    });
  }

  /** Stores `payload` with `headers` on the mailbox, which the leader takes only directly after
   *  `predecessor`. */
  async function store(
    predecessor: bigint,
    headers: NativeHeaders,
    payload: Uint8Array,
    copy?: MailboxItem["copy"]
  ): Promise<StoredRoleItem> {
    const ack = await js.publish(mailbox, payload, { headers: msgHeaders(headers) });
    const sequence = BigInt(ack.seq);
    items.push({ sequence, ...(copy === undefined ? {} : { copy }) });
    return { sequence, predecessor };
  }

  /** The item stored at `sequence` as a service reads it, and its envelope. */
  async function storedItem(
    sequence: bigint
  ): Promise<{ readonly stored: StoredCopy; readonly payload: Uint8Array }> {
    const item = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: Number(sequence) });
    if (item === null || item.subject !== mailbox) {
      throw new Error(`${ENVOY_MAILBOXES_STREAM} holds no item of ${mailbox} at ${sequence}`);
    }
    const storedAtNs = parseNatsTimeStamp(item.timestamp);
    if (storedAtNs === undefined) throw new Error(`item ${sequence} has no stored time`);
    return {
      stored: { subject: mailbox, sequence, storedAtNs, headers: headerEntries(item.header) },
      payload: item.data,
    };
  }

  /** The role frame of `stored` under the lease's holder and pair and the stream identity
   *  `identity`. */
  function roleFrameHeaders(stored: StoredCopy, identity: string): NativeHeaders {
    if (lease.kind !== "held") throw new Error(`the ${mailbox} lease has no holder`);
    const { sid, generation, epoch } = lease;
    const frame = buildServiceFrame({
      kind: "role",
      stored,
      readStreamId: identity,
      holder: sid,
      holderGeneration: generation,
      holderEpoch: epoch,
    });
    if (!frame.ok) {
      throw new Error(
        `the contracts refuse a role frame of ${stored.subject} ${stored.sequence}: ${JSON.stringify(frame.refusal)}`
      );
    }
    return frame.value;
  }

  /** Publishes the role frame of `stored` to the holder context's live subject. */
  async function publishFrame(stored: StoredCopy, payload: Uint8Array): Promise<void> {
    if (lease.kind !== "held") throw new Error(`the ${mailbox} lease has no holder`);
    const live = sessionLiveSubject(lease.sid, lease.ctx);
    const { identity } = await mailboxesState(jsm);
    const headers = roleFrameHeaders(stored, identity);
    connection.publish(live, payload, { headers: msgHeaders(headers) });
    await connection.flush();
  }

  /** The answer the lease and the position give `request` from session `sid`, committing it when
   *  it is at the holder's pair. */
  function decide(sid: string, request: RoleReceiptRequest): RoleReceiptAnswer {
    const { receipt_seq } = request;
    if (lease.kind !== "held" || lease.sid !== sid) {
      return { outcome: "refused", receipt_seq, reason: "other_holder" };
    }
    if (lease.generation !== request.holder_generation || lease.epoch !== request.holder_epoch) {
      return { outcome: "refused", receipt_seq, reason: "other_pair" };
    }
    if (receipt_seq > position) {
      if (request.refusal !== undefined) {
        const copy = items.find((item) => item.sequence === receipt_seq)?.copy;
        if (copy === undefined)
          throw new Error(`no stored copy for refusal receipt ${receipt_seq}`);
        const record = decodeDeadLetter(
          JSON.stringify({
            form: "role",
            identity: { mailbox_subject: mailbox, mailbox_seq: Number(receipt_seq) },
            recipient: { project, role },
            holder: sid,
            holder_generation: Number(lease.generation),
            holder_epoch: Number(lease.epoch),
            mailbox_stream_id: copy.mailboxStreamId,
            reason: {
              kind: request.refusal.reason,
              ...(request.refusal.reason === AGENT_INPUT_REFUSED
                ? { case: request.refusal.detail }
                : {}),
            },
            sender_routing: {
              session_id: copy.sender,
              subject: agentSubject(
                copy.originProject === "" ? NO_PROJECT : copy.originProject,
                copy.sender
              ),
            },
          })
        );
        const key = `${record.mailbox_stream_id}.${deadLetterIdentity(record)}`;
        if (!deadLetters.has(key)) {
          deadLetters.set(key, { record, positionBeforeStore: position });
        }
      }
      position = receipt_seq;
      leaseWrites += 1;
    }
    return { outcome: "success", receipt_seq, position };
  }

  function receipt(message: Msg, record: RoleRequestRecord): void {
    const request = decodeRoleReceiptRequest(record.body);
    if (request === undefined || request.project !== project || request.role !== role) {
      receipts.push({ ...record, ...(request === undefined ? {} : { request }) });
      return;
    }
    const action = actions.shift();
    if (action?.kind === "hold") {
      receipts.push({ ...record, request, fate: "held" });
      return;
    }
    let answer: RoleReceiptAnswer;
    if (action?.kind === "retry") {
      answer = {
        outcome: "retry",
        receipt_seq: request.receipt_seq,
        retry_after_ms: action.retryAfterMs,
      };
    } else if (action?.kind === "refuse") {
      answer = { outcome: "refused", receipt_seq: request.receipt_seq, reason: action.reason };
    } else {
      answer = decide(record.sid, request);
    }
    if (action?.kind === "drop") {
      receipts.push({ ...record, request, answer, fate: "dropped" });
      return;
    }
    receipts.push({ ...record, request, answer, fate: "sent" });
    message.respond(encodeRoleReceiptAnswer(answer));
  }

  function leaseRead(message: Msg, record: RoleRequestRecord): void {
    leaseReads.push(record);
    const request = decodeRoleLeaseReadRequest(record.body);
    if (request === undefined || request.project !== project || request.role !== role) return;
    let read: RoleLeaseRead;
    if (lease.kind === "no_lease") {
      read = { result: "no_lease" };
    } else {
      read = {
        result: "lease",
        holder_generation: lease.generation,
        holder_epoch: lease.epoch,
        serving_side: lease.servingSide ?? "role_service",
        holder:
          lease.kind === "vacant"
            ? null
            : {
                session: lease.sid,
                client_instance_id: lease.clientInstanceId ?? "",
                holder_state: lease.holderState ?? "live",
              },
      };
    }
    message.respond(encodeRoleLeaseRead(read));
  }

  /** The evidence of the gap frame `marker` at `sequence` was sent: the gap or descriptor it
   *  names is owed no longer. */
  function evidenceSent(sequence: bigint, marker: RoleGapMarker): void {
    if ("from" in marker) {
      for (const descriptor of descriptors) {
        if (descriptor.from === marker.from && descriptor.through === marker.through) {
          descriptor.sent = true;
        }
      }
      return;
    }
    const covered = items.find((item) => item.sequence === (marker.covered ?? sequence));
    if (covered !== undefined) covered.gapSent = true;
  }

  async function catchup(sid: string, after: bigint): Promise<RoleCatchupOutcome> {
    catchupReads.push({ sid, after, receivedAt: now() });
    if (lease.kind !== "held" || lease.sid !== sid) return { type: "lost" };
    const { identity } = await mailboxesState(jsm);
    const answer: RoleCatchupItem[] = [];
    const owed = descriptors
      .filter((descriptor) => descriptor.through > after || !descriptor.sent)
      .sort((a, b) => (a.from < b.from ? -1 : a.from > b.from ? 1 : 0));
    const read = items
      .filter(
        (item) =>
          item.sequence > after ||
          (item.removed !== undefined && item.removed !== "compacted" && item.gapSent !== true)
      )
      .sort((a, b) => (a.sequence < b.sequence ? -1 : 1));
    const named = (descriptor: (typeof descriptors)[number]): RoleCatchupItem => {
      descriptor.sent = true;
      const { from, through } = descriptor;
      return { type: "gap", gap: { form: "range", kind: "retention", from, through } };
    };
    for (const item of read) {
      // A descriptor is named before any item above its `from`.
      for (let next = owed[0]; next !== undefined && next.from < item.sequence; next = owed[0]) {
        owed.shift();
        answer.push(named(next));
      }
      if (item.removed === "compacted") continue;
      if (item.removed !== undefined) {
        item.gapSent = true;
        answer.push({
          type: "gap",
          gap: { form: "scalar", kind: item.removed, coveredSeq: item.sequence },
        });
        continue;
      }
      const { stored, payload } = await storedItem(item.sequence);
      answer.push({ type: "frame", headers: roleFrameHeaders(stored, identity), payload });
    }
    for (const descriptor of owed) answer.push(named(descriptor));
    return { type: "answer", mailboxStreamId: identity, items: answer };
  }

  /** Serves `${ENVOY_ROLE_SERVICE_PREFIX}<verb>.session.<sid>.<ctx>` with `handle`. */
  const serve = (
    verb: RoleSessionVerb,
    handle: (message: Msg, record: RoleRequestRecord) => void
  ) =>
    connection.subscribe(`${ENVOY_ROLE_SERVICE_PREFIX}${verb}.session.*.*`, {
      callback: (error, message) => {
        if (error !== null || message.reply === undefined) return;
        const [, , , , , sid = "", ctx = ""] = message.subject.split(".");
        handle(message, {
          sid,
          ctx,
          receivedAt: now(),
          body: message.string(),
          reply: message.reply,
        });
      },
    });
  const subscriptions = [serve("receipt", receipt), serve("read", leaseRead)];
  await connection.flush();

  return {
    project,
    role,
    mailbox,
    receipts,
    get deadLetters() {
      return structuredClone([...deadLetters.values()]);
    },
    leaseReads,
    catchupReads,
    get position() {
      return position;
    },
    get leaseWrites() {
      return leaseWrites;
    },
    orderedRead: catchup,
    setPosition(next) {
      position = next;
    },
    setLease(next) {
      lease = next;
    },
    async storeCopy(copy) {
      const predecessor = await lastOnMailbox();
      const { identity } = await mailboxesState(jsm);
      return store(predecessor, copyHeaders(copy, predecessor, identity), copy.envelope, {
        mailboxStreamId: identity,
        sender: copy.sender,
        originProject: copy.originProject,
      });
    },
    async nextCopy(copy) {
      const predecessor = await lastOnMailbox();
      const { identity, tail } = await mailboxesState(jsm);
      // 999,999 ns past a whole millisecond leaves no trailing zero for the fraction to drop.
      const storedAtNs = BigInt(Math.floor(now())) * 1_000_000n + 999_999n;
      return {
        predecessor,
        stored: {
          subject: mailbox,
          sequence: BigInt(tail) + 1n,
          storedAtNs,
          headers: copyHeaders(copy, predecessor, identity),
        },
      };
    },
    async storeGapMarker(marker) {
      const predecessor = await lastOnMailbox();
      const { identity } = await mailboxesState(jsm);
      const headers: NativeHeaders = [
        [NATS_TTL_HEADER, ROLE_COPY_TTL],
        [NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, formatSequence(predecessor)],
        [MAILBOX_STREAM_ID_HEADER, identity],
        ...roleGapHeaders(predecessor, marker),
      ];
      return store(predecessor, headers, new Uint8Array());
    },
    async expire(sequence, kind) {
      const item = items.find((stored) => stored.sequence === sequence);
      if (item === undefined) throw new Error(`the stand-in stored nothing at ${sequence}`);
      await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, Number(sequence));
      item.removed = kind;
    },
    async compact(from, through) {
      for (const item of items) {
        if (item.sequence <= from || item.sequence > through || item.removed !== undefined) {
          continue;
        }
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, Number(item.sequence));
        item.removed = "compacted";
      }
      descriptors.push({ from, through, sent: false });
    },
    streamReplaced() {
      items = [];
      descriptors = [];
    },
    async sendFrame(sequence) {
      const { stored, payload } = await storedItem(sequence);
      await publishFrame(stored, payload);
    },
    async sendGapFrame({ sequence, predecessor, marker }) {
      const storedAtNs = BigInt(Math.floor(now())) * 1_000_000n;
      await publishFrame(
        { subject: mailbox, sequence, storedAtNs, headers: roleGapHeaders(predecessor, marker) },
        new Uint8Array()
      );
      evidenceSent(sequence, marker);
    },
    retryNext: (retryAfterMs, times = 1) => queue({ kind: "retry", retryAfterMs }, times),
    refuseNext: (reason, times = 1) => queue({ kind: "refuse", reason }, times),
    commitAndDropNext: (times = 1) => queue({ kind: "drop" }, times),
    holdNext: (times = 1) => queue({ kind: "hold" }, times),
    releaseHeld() {
      const due = receipts.flatMap((receipt, index) => (receipt.fate === "held" ? [index] : []));
      for (const index of due) {
        const record = receipts[index] as RoleReceiptRecord;
        const request = record.request as RoleReceiptRequest;
        const answer = decide(record.sid, request);
        receipts[index] = { ...record, answer, fate: "sent" };
        connection.publish(record.reply, encodeRoleReceiptAnswer(answer));
      }
      return due.length;
    },
    answerLate(receipt, answer) {
      const index = receipts.indexOf(receipt);
      if (index < 0 || receipt.fate !== "held") {
        throw new Error("the stand-in holds no such receipt unanswered");
      }
      receipts[index] = { ...receipt, answer, fate: "sent" };
      connection.publish(receipt.reply, encodeRoleReceiptAnswer(answer));
    },
    async close() {
      await Promise.all(subscriptions.map((subscription) => subscription.drain()));
    },
  };
}
