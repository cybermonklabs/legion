import {
  buildRoleCopyHeader,
  buildServiceFrame,
  decodeRoleReceiptRequest,
  ENVOY_MAILBOXES_STREAM,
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
  roleMailboxSubject,
  type StoredCopy,
  sessionLiveSubject,
} from "@legion/contracts";
import { type JetStreamManager, jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import { mailboxesState, msgHeaders, nativeHeaders, ROLE_SERVICE_PREFIX } from "./cluster";
import { type RoleGapMarker, roleGapHeaders } from "./frame-builders";

/**
 * A stand-in of the role service for one role, in the store account. It stores role copies and
 * gap markers on the role's mailbox in ENVOY_MAILBOXES, each under the leader's
 * last-subject-sequence check of its stored predecessor; it publishes live role frames of what is
 * stored, through the contracts' frame builder, to the lease holder's context live subject; and it
 * serves the holder's role receipts and lease reads through the contracts' codecs.
 *
 * Its subjects: a lease read on `envoy.roles.v1.read.session.<sid>.<ctx>`, and a receipt on
 * `envoy.roles.v1.receipt.session.<sid>.<ctx>`, the subject the contracts' receipt request names
 * (`src/envoy-native-roles.ts`); the role service's spec names its read endpoint
 * `envoy.roles.v1.read.<kind>.<caller>` and no receipt subject of its own. The contracts declare
 * no lease read request, so the stand-in answers every lease read with its one role's lease,
 * whatever the request holds, and records the request.
 *
 * A receipt at the lease's holder session and epoch pair commits: the position moves to the
 * receipt's sequence when that is above it, and the answer is success with the position. A receipt
 * of another session, or with no lease held, is refused `other_holder`; one at another pair
 * `other_pair`, whatever its sequence. A receipt for another role's mailbox is recorded and not
 * answered. It leaves out the rest of the role service: sends, the lease bucket and its
 * compare-and-set, holder changes of its own, sweeps, retention and role catch-up.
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
      /** The holder's client instance id; a lease read names `instance_missing` without one. */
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
  /** Where its answer goes, which {@link RoleStandIn.answerLate} answers on again. */
  readonly reply: string;
}

/** One receipt the stand-in received. */
export interface RoleReceiptRecord extends RoleRequestRecord {
  /** The request as it decoded, undefined for one the decoder refuses. */
  readonly request?: RoleReceiptRequest;
  /** The answer the stand-in decided, undefined for one it does not answer. */
  readonly answer?: RoleReceiptAnswer;
  /** What became of that answer: sent, held until `releaseHeld`, or dropped. */
  readonly fate?: "sent" | "held" | "dropped";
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
  /** The role's mailbox subject. */
  readonly mailbox: string;
  /** Every receipt, in the order it arrived. */
  readonly receipts: readonly RoleReceiptRecord[];
  /** Every lease read, in the order it arrived. */
  readonly leaseReads: readonly RoleRequestRecord[];
  /** The project's committed position. */
  readonly position: bigint;
  /** Sets the committed position, which a later commit and a duplicate's success name. */
  setPosition(position: bigint): void;
  /** Sets the lease: another holder or pair, a vacant lease or none. */
  setLease(lease: RoleLease): void;
  /** Stores `copy` on the role mailbox after its last item, with `Nats-TTL: never`. */
  storeCopy(copy: RoleCopy): Promise<StoredRoleItem>;
  /** Stores a gap marker on the role mailbox after its last item: a scalar gap covering
   *  `covered` (a `lost` marker covers itself), or a retention descriptor (`from`, `through`]. */
  storeGapMarker(marker: RoleGapMarker): Promise<StoredRoleItem>;
  /** Publishes the live role frame of the item stored at `sequence` to the holder context's live
   *  subject, under the lease's holder and pair and the stream's identity now. */
  sendFrame(sequence: bigint): Promise<void>;
  /** Publishes a live role frame of a gap stored nowhere, as the item at `sequence` after
   *  `predecessor`: a gap the service decided without a marker. */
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
  /** Decides the next `times` receipts as usual and holds their answers until `releaseHeld`. */
  holdNext(times?: number): void;
  /** Sends every held answer, in the order they were held, and returns how many it sent. */
  releaseHeld(): number;
  /** Sends `answer` on the reply subject of `receipt`, as a late answer reaches it. */
  answerLate(receipt: RoleReceiptRecord, answer: RoleReceiptAnswer): void;
  /** Stops serving: drains its subscriptions and sends no held answer. */
  close(): Promise<void>;
}

type ReceiptAction =
  | { readonly kind: "retry"; readonly retryAfterMs: number }
  | { readonly kind: "refuse"; readonly reason: RoleReceiptRefusal }
  | { readonly kind: "drop" }
  | { readonly kind: "hold" };

/** Starts the stand-in on `options.connection`, subscribed once the returned promise resolves. */
export async function roleStandIn(options: RoleStandInOptions): Promise<RoleStandIn> {
  const { connection, project, role } = options;
  const now = options.now ?? Date.now;
  const mailbox = roleMailboxSubject(project, role);
  const jsm: JetStreamManager = await jetstreamManager(connection, { checkAPI: false });
  const js = jetstream(connection);
  const receipts: RoleReceiptRecord[] = [];
  const leaseReads: RoleRequestRecord[] = [];
  const actions: ReceiptAction[] = [];
  const held: RoleReceiptRecord[] = [];
  let lease = options.lease;
  let position = options.position ?? 0n;

  function queue(action: ReceiptAction, times: number): void {
    if (!Number.isSafeInteger(times) || times < 1) throw new RangeError(`${times} is no count`);
    for (let i = 0; i < times; i++) actions.push(action);
  }

  /** The last sequence of the role mailbox subject, read from the stream's leader, 0 for none. */
  async function lastOnMailbox(): Promise<bigint> {
    const last = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox });
    return BigInt(last?.seq ?? 0);
  }

  /** Stores `payload` with `headers` on the mailbox, which the leader takes only directly after
   *  `predecessor`. */
  async function store(
    predecessor: bigint,
    headers: NativeHeaders,
    payload: Uint8Array
  ): Promise<StoredRoleItem> {
    const ack = await js.publish(mailbox, payload, { headers: msgHeaders(headers) });
    return { sequence: BigInt(ack.seq), predecessor };
  }

  /** Publishes the role frame of `stored` to the holder context's live subject. */
  async function publishFrame(stored: StoredCopy, payload: Uint8Array): Promise<void> {
    if (lease.kind !== "held") throw new Error(`the ${mailbox} lease has no holder`);
    const { sid, ctx, generation, epoch } = lease;
    const { identity } = await mailboxesState(jsm);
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
    connection.publish(sessionLiveSubject(sid, ctx), payload, { headers: msgHeaders(frame.value) });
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
    if (receipt_seq > position) position = receipt_seq;
    return { outcome: "success", receipt_seq, position };
  }

  function receipt(message: Msg, record: RoleRequestRecord): void {
    const request = decodeRoleReceiptRequest(record.body);
    if (request === undefined || request.project !== project || request.role !== role) {
      receipts.push({ ...record, ...(request === undefined ? {} : { request }) });
      return;
    }
    const action = actions.shift();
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
    const decided: RoleReceiptRecord = { ...record, request, answer };
    if (action?.kind === "drop") {
      receipts.push({ ...decided, fate: "dropped" });
    } else if (action?.kind === "hold") {
      receipts.push({ ...decided, fate: "held" });
      held.push(decided);
    } else {
      receipts.push({ ...decided, fate: "sent" });
      message.respond(encodeRoleReceiptAnswer(answer));
    }
  }

  function leaseRead(message: Msg, record: RoleRequestRecord): void {
    leaseReads.push(record);
    let read: RoleLeaseRead;
    if (lease.kind === "no_lease") {
      read = { lease: "no_lease", role };
    } else {
      const pair = {
        holder_generation: lease.generation,
        holder_epoch: lease.epoch,
        serving_side: lease.servingSide ?? "role_service",
      };
      read =
        lease.kind === "vacant"
          ? { lease: "vacant", role, ...pair }
          : {
              lease: "held",
              role,
              holder: lease.sid,
              ...(lease.clientInstanceId === undefined
                ? { instance_missing: true as const }
                : { client_instance_id: lease.clientInstanceId }),
              holder_state: lease.holderState ?? "live",
              ...pair,
            };
    }
    message.respond(encodeRoleLeaseRead(read));
  }

  /** Serves `${ROLE_SERVICE_PREFIX}<verb>.session.<sid>.<ctx>` with `serve`. */
  const serve = (verb: string, handle: (message: Msg, record: RoleRequestRecord) => void) =>
    connection.subscribe(`${ROLE_SERVICE_PREFIX}${verb}.session.*.*`, {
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
    mailbox,
    receipts,
    leaseReads,
    get position() {
      return position;
    },
    setPosition(next) {
      position = next;
    },
    setLease(next) {
      lease = next;
    },
    async storeCopy(copy) {
      const predecessor = await lastOnMailbox();
      const { identity } = await mailboxesState(jsm);
      const headers = buildRoleCopyHeader({
        originSubject: copy.originSubject,
        sender: copy.sender,
        publicationId: msgIdPublicationId(copy.publicationId),
        originProject: copy.originProject,
        mailboxSubject: mailbox,
        mailboxStreamId: identity,
        predecessor,
      });
      return store(predecessor, headers, copy.envelope);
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
    async sendFrame(sequence) {
      const item = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: Number(sequence) });
      if (item === null || item.subject !== mailbox) {
        throw new Error(`${ENVOY_MAILBOXES_STREAM} holds no item of ${mailbox} at ${sequence}`);
      }
      const storedAtNs = parseNatsTimeStamp(item.timestamp);
      if (storedAtNs === undefined) throw new Error(`item ${sequence} has no stored time`);
      await publishFrame(
        { subject: mailbox, sequence, storedAtNs, headers: nativeHeaders(item.header) },
        item.data
      );
    },
    async sendGapFrame({ sequence, predecessor, marker }) {
      const storedAtNs = BigInt(Math.floor(now())) * 1_000_000n;
      await publishFrame(
        { subject: mailbox, sequence, storedAtNs, headers: roleGapHeaders(predecessor, marker) },
        new Uint8Array()
      );
    },
    retryNext: (retryAfterMs, times = 1) => queue({ kind: "retry", retryAfterMs }, times),
    refuseNext: (reason, times = 1) => queue({ kind: "refuse", reason }, times),
    commitAndDropNext: (times = 1) => queue({ kind: "drop" }, times),
    holdNext: (times = 1) => queue({ kind: "hold" }, times),
    releaseHeld() {
      const due = held.splice(0);
      for (const entry of due) {
        if (entry.answer !== undefined) {
          connection.publish(entry.reply, encodeRoleReceiptAnswer(entry.answer));
        }
      }
      return due.length;
    },
    answerLate(receipt, answer) {
      connection.publish(receipt.reply, encodeRoleReceiptAnswer(answer));
    },
    async close() {
      await Promise.all(subscriptions.map((subscription) => subscription.drain()));
    },
  };
}
