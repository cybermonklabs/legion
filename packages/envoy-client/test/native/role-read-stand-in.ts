import { NATS_MAX_CONTROL_LINE_BYTES, type RoleClaimAnswer } from "@legion/contracts";
import {
  buildServiceFrame,
  decodeFrame,
  decodeRoleCatchupRequest,
  ENVOY_ROLE_SERVICE_PREFIX,
  encodeRoleCatchupAnswer,
  type FrameGap,
  headerBlockBytes,
  type NativeHeaders,
  type RoleCatchupAnswer,
  type RoleCatchupRequest,
  roleCatchupSubject,
  type StoredCopy,
  sessionLiveSubject,
} from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import type { RoleEpochPair } from "../../src/native/roles";
import { msgHeaders } from "./cluster";
import type { RoleStandIn } from "./role-stand-in";

/**
 * A stand-in of the ordered role catch-up endpoint, in the store account, on the contracts'
 * declared wire: it serves `roleCatchupSubject(sid, ctx)` for every session, decodes each request
 * with `decodeRoleCatchupRequest`, publishes the read's catch-up frames, built by
 * `buildServiceFrame`, on the requesting context's live subject in one `Nats-Last-Sequence` chain
 * from the request's position, and then answers with `encodeRoleCatchupAnswer`: the chain's last
 * frame and the read's gaps, which the library places among the frames in stored order.
 *
 * Each answer is one page within the request's bounds: at most `max_frames` frames and at most
 * `max_bytes` bytes of them, each frame counted as the contracts count the largest role service
 * frame (ROLE_SERVICE_FRAME_MAX_BYTES), its header block and payload with its wire overhead. The
 * page ends before the first frame that would pass either bound. Its `last_seq` is the last frame
 * it sent, or the requested position where it sent none, and it carries the gap evidence at or
 * below that; evidence above it is left to a later page.
 *
 * The stored history comes from the role stand-in of the request's project and role
 * (`RoleStandIn.orderedRead`), which answers only the lease's holder. A request of no role it
 * serves, of a session that is not the holder, or with no reply subject is recorded when it decodes
 * and gets no answer, so the library's read waits out its answer period. With `answer: false` it
 * records each request and answers none. With `withhold` it holds back one copy's predecessor
 * evidence from a number of answers, as a role service that has not decided that gap yet.
 */

/** The NATS framing of one frame's delivery that the contracts count in a frame's bytes beside its
 *  header block and payload: one control line, at most NATS_MAX_CONTROL_LINE_BYTES with its CRLF,
 *  and the CRLF after the payload. */
const FRAME_WIRE_OVERHEAD_BYTES = NATS_MAX_CONTROL_LINE_BYTES + "\r\n".length;

/** The bytes a page counts for a frame of `headers` and a payload of `payloadBytes` bytes: its
 *  header block and payload with their wire overhead. */
export function pageFrameBytes(headers: NativeHeaders, payloadBytes: number): number {
  return headerBlockBytes(headers) + payloadBytes + FRAME_WIRE_OVERHEAD_BYTES;
}

/** The headers of the catch-up frame of `stored`, read from the stream `readStreamId`, under the
 *  request `requestId` after its chain's frame at `lastSequence`. It throws for a frame the
 *  contracts refuse. */
export function catchupFrame(
  stored: StoredCopy,
  readStreamId: string,
  requestId: string,
  lastSequence: bigint
): NativeHeaders {
  const frame = buildServiceFrame({
    kind: "catchup",
    stored,
    readStreamId,
    requestId,
    lastSequence,
  });
  if (!frame.ok) {
    throw new Error(`the contracts refuse a role read frame: ${JSON.stringify(frame.refusal)}`);
  }
  return frame.value;
}

/** One request the stand-in decoded. */
export interface RoleReadRecord {
  readonly sid: string;
  readonly ctx: string;
  readonly request: RoleCatchupRequest;
}

/** One page the stand-in served: its request, the sequence of each frame it sent, in order, the
 *  bytes of each of those frames and of them all as the page counts them, the gap evidence
 *  `withhold` kept out of its answer, and its answer. */
export interface RoleReadPage {
  readonly sid: string;
  readonly ctx: string;
  readonly request: RoleCatchupRequest;
  readonly frames: readonly bigint[];
  readonly sizes: readonly number[];
  readonly bytes: number;
  readonly withheld: readonly FrameGap[];
  readonly answer: RoleCatchupAnswer;
}

export interface RoleReadStandIn {
  /** Every request that decoded, in the order it arrived. */
  readonly requests: readonly RoleReadRecord[];
  /** Every page it served, in the order served, each recorded once its frames are published. */
  readonly pages: readonly RoleReadPage[];
  /** Stops serving once each request taken so far is answered. */
  close(): Promise<void>;
}

export interface RoleReadStandInOptions {
  /** A store-account connection, which the stand-in uses and leaves open. */
  readonly connection: NatsConnection;
  /** The role stand-ins whose history it reads. */
  readonly standIns: readonly RoleStandIn[];
  /** Whether it answers the requests it records: true unless given. */
  readonly answer?: boolean;
  /** Runs once a page's frames are published, before its answer, which waits until it resolves. */
  readonly beforeAnswer?: (page: RoleReadPage) => Promise<void>;
  /** Holds back the evidence for the predecessor of the copy at `copy`, each gap whose covered
   *  message or descriptor's `through` is below that copy, from the first `answers` answers whose
   *  pages send the copy, and sends it in each answer after them. The role stand-in counts the
   *  evidence it named as sent, so only a read from below that evidence names it again. */
  readonly withhold?: { readonly copy: bigint; readonly answers: number };
}

/** The sequence the library passes once it reports `gap`: the message it covers, or a
 *  descriptor's `through`. */
function passes(gap: FrameGap): bigint {
  return (gap.form === "range" ? gap.through : gap.covered_seq) as bigint;
}

/** Starts the stand-in, subscribed once the returned promise resolves. */
export async function roleReadStandIn(options: RoleReadStandInOptions): Promise<RoleReadStandIn> {
  const { connection, standIns, withhold } = options;
  const requests: RoleReadRecord[] = [];
  const pages: RoleReadPage[] = [];
  let withheldAnswers = 0;

  /** Publishes one page of the read's frames and sends its answer. */
  async function serve(sid: string, ctx: string, request: RoleCatchupRequest, reply: string) {
    const standIn = standIns.find(
      (each) => each.project === request.project && each.role === request.role
    );
    const read = await standIn?.orderedRead(sid, request.position);
    if (read === undefined || read.type !== "answer") return;
    let last = request.position;
    let bytes = 0;
    const frames: bigint[] = [];
    const sizes: number[] = [];
    const gaps: FrameGap[] = [];
    for (const item of read.items) {
      if (item.type === "gap") {
        const { gap } = item;
        gaps.push(
          gap.form === "scalar"
            ? { form: "scalar", kind: gap.kind, covered_seq: gap.coveredSeq }
            : { form: "range", kind: gap.kind, from: gap.from, through: gap.through }
        );
        continue;
      }
      const decoded = decodeFrame(item.headers, item.payload);
      if (!decoded.ok) {
        throw new Error(
          `the role history holds a refused frame: ${JSON.stringify(decoded.refusal)}`
        );
      }
      const { subject, sequence, stored_at_ns: storedAtNs } = decoded.value;
      const headers = catchupFrame(
        { subject, sequence, storedAtNs, headers: item.headers },
        read.mailboxStreamId,
        request.request,
        last
      );
      const size = pageFrameBytes(headers, item.payload.byteLength);
      if (frames.length === request.max_frames || bytes + size > request.max_bytes) break;
      connection.publish(sessionLiveSubject(sid, ctx), item.payload, {
        headers: msgHeaders(headers),
      });
      frames.push(sequence);
      sizes.push(size);
      bytes += size;
      last = sequence;
    }
    const evidence = gaps.filter((gap) => passes(gap) <= last);
    let withheld: FrameGap[] = [];
    if (
      withhold !== undefined &&
      frames.includes(withhold.copy) &&
      withheldAnswers < withhold.answers
    ) {
      withheldAnswers += 1;
      withheld = evidence.filter((gap) => passes(gap) < withhold.copy);
    }
    const page: RoleReadPage = {
      sid,
      ctx,
      request,
      frames,
      sizes,
      bytes,
      withheld,
      answer: {
        request: request.request,
        mailbox_stream_id: read.mailboxStreamId,
        last_seq: last,
        gaps: evidence.filter((gap) => !withheld.includes(gap)),
      },
    };
    pages.push(page);
    await options.beforeAnswer?.(page);
    connection.publish(reply, encodeRoleCatchupAnswer(page.answer, request));
  }

  // Requests are served one after another, in the order they arrived.
  let serving: Promise<void> = Promise.resolve();
  const subscription = connection.subscribe(`${ENVOY_ROLE_SERVICE_PREFIX}*.session.*.*`, {
    callback: (error, message) => {
      if (error !== null) return;
      const [, , , , , sid = "", ctx = ""] = message.subject.split(".");
      let request: RoleCatchupRequest;
      try {
        if (roleCatchupSubject(sid, ctx) !== message.subject) return;
        request = decodeRoleCatchupRequest(message.string());
      } catch {
        return;
      }
      requests.push({ sid, ctx, request });
      const { reply } = message;
      if (options.answer === false || reply === undefined || reply === "") return;
      serving = serving.then(() => serve(sid, ctx, request, reply));
    },
  });
  await connection.flush();
  return {
    requests,
    pages,
    async close() {
      await subscription.drain();
      await serving;
    },
  };
}

/**
 * The answer of a claim the role service granted to session `sid` at client instance
 * `clientInstanceId`, as `RoleClaimAnswerSchema` reads it: at `pair`, with the role stand-in's
 * project at its committed position as the handled position and `expiryFloor` as the floor.
 */
export function grantedRoleClaim(
  standIn: RoleStandIn,
  sid: string,
  clientInstanceId: string,
  pair: RoleEpochPair = { holder_generation: 1n, holder_epoch: 1n },
  expiryFloor = 0n
): RoleClaimAnswer {
  return {
    protocol: 1,
    holder: { session: sid, client_instance_id: clientInstanceId },
    holder_generation: Number(pair.holder_generation),
    holder_epoch: Number(pair.holder_epoch),
    projects: {
      [standIn.project]: {
        handled_position: Number(standIn.position),
        expiry_floor: Number(expiryFloor),
      },
    },
  };
}
