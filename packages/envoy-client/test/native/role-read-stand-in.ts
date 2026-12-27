import { NATS_MAX_CONTROL_LINE_BYTES, type RoleClaimGrant } from "@legion/contracts";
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
  STORED_READ_PAGE_MAX_ITEMS,
  type StoredCopy,
  sessionLiveSubject,
} from "@legion/contracts/envoy-native";
import { type NatsConnection, headers as statusHeaders } from "@nats-io/nats-core";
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
 * page ends when it reaches `max_frames`, before the first frame that would pass `max_bytes`, or
 * once it holds STORED_READ_PAGE_MAX_ITEMS gaps. Its `frames` counts the frames it sent, and its
 * `last_seq` is the end of the range it read: the last frame it sent or the last gap it read before
 * its end, the requested position where it read none. It carries the gap evidence it read;
 * evidence past its end is left to a later page.
 *
 * The stored history comes from the role stand-in of the request's project and role
 * (`RoleStandIn.orderedRead`), which answers only the lease's holder. A request of no role it
 * serves, of a session that is not the holder, or with no reply subject is recorded when it decodes
 * and gets no answer, so the library's read waits out its answer period. With `answer: false` it
 * records each request and answers none. With `withhold` it holds back one copy's predecessor
 * evidence from a number of answers, as a role service that has not decided that gap yet. With
 * `frameFate`, `loseAnswer` and `unavailable` it loses or delays a page's frames, loses its answer
 * on the way, or answers a request as NATS does one no responder takes. `retryAfterMs` answers
 * with the canonical unavailable alternative and no page; `retryAfterPageMs` does so after the
 * page's frames and `beforeAnswer`, which can publish gap evidence. A successful answer still
 * counts every frame of its page.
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
  readonly answer: Extract<RoleCatchupAnswer, { readonly frames: number }>;
}

export interface RoleReadStandIn {
  /** Every request that decoded, in the order it arrived. */
  readonly requests: readonly RoleReadRecord[];
  /** Every page it served, in the order served, each recorded once its frames are published. */
  readonly pages: readonly RoleReadPage[];
  /** Waits for requests taken so far to be served and flushes their publications. */
  flush(): Promise<void>;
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
  /** What becomes of frame `frame` (0 for the first) of the page that serves the context's request
   *  `request` (0 for its first): sent unless given; `drop` loses it, and `hold` sends it after the
   *  next page's own frames, before that page's answer. */
  readonly frameFate?: (request: number, frame: number) => "send" | "drop" | "hold";
  /** Whether the answer of the context's request `request` is lost: false unless given. */
  readonly loseAnswer?: (request: number) => boolean;
  /** Whether the context's request `request` is answered unavailable, a 503 with no body and no
   *  frame: false unless given. */
  readonly unavailable?: (request: number) => boolean;
  readonly retryAfterMs?: (request: number) => number | undefined;
  readonly retryAfterPageMs?: (request: number) => number | undefined;
  readonly rawAnswer?: (request: number, asked: RoleCatchupRequest) => string | undefined;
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
  const held = new Map<
    string,
    { readonly payload: Uint8Array; readonly headers: NativeHeaders }[]
  >();

  /** Publishes one page of the read's frames and sends its answer; `place` is the request's place
   *  among the context's requests, 0 for its first. */
  async function serve(
    sid: string,
    ctx: string,
    request: RoleCatchupRequest,
    reply: string,
    place: number
  ) {
    const live = sessionLiveSubject(sid, ctx);
    if (options.unavailable?.(place) === true) {
      connection.publish(reply, new Uint8Array(), { headers: statusHeaders(503, "No Responders") });
      return;
    }
    const retryAfterMs = options.retryAfterMs?.(place);
    if (retryAfterMs !== undefined) {
      connection.publish(
        reply,
        encodeRoleCatchupAnswer(
          { request: request.request, outcome: "unavailable", retry_after_ms: retryAfterMs },
          request
        )
      );
      return;
    }
    const rawAnswer = options.rawAnswer?.(place, request);
    if (rawAnswer !== undefined) {
      connection.publish(reply, rawAnswer);
      return;
    }
    const standIn = standIns.find(
      (each) => each.project === request.project && each.role === request.role
    );
    const read = await standIn?.orderedRead(sid, request.position);
    if (read === undefined || read.type !== "answer") return;
    const late = held.get(live) ?? [];
    held.delete(live);
    let last = request.position;
    let lastFrame = request.position;
    let bytes = 0;
    const frames: bigint[] = [];
    const sizes: number[] = [];
    const gaps: FrameGap[] = [];
    for (const item of read.items) {
      if (frames.length === request.max_frames) break;
      if (item.type === "gap") {
        const { gap } = item;
        const named: FrameGap =
          gap.form === "scalar"
            ? { form: "scalar", kind: gap.kind, covered_seq: gap.coveredSeq }
            : { form: "range", kind: gap.kind, from: gap.from, through: gap.through };
        gaps.push(named);
        if (passes(named) > last) last = passes(named);
        if (gaps.length === STORED_READ_PAGE_MAX_ITEMS) break;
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
        lastFrame
      );
      const size = pageFrameBytes(headers, item.payload.byteLength);
      if (bytes + size > request.max_bytes) break;
      const fate = options.frameFate?.(place, frames.length) ?? "send";
      if (fate === "send") {
        connection.publish(live, item.payload, { headers: msgHeaders(headers) });
      } else if (fate === "hold") {
        held.set(live, [...(held.get(live) ?? []), { payload: item.payload, headers }]);
      }
      frames.push(sequence);
      sizes.push(size);
      bytes += size;
      last = sequence;
      lastFrame = sequence;
    }
    for (const frame of late) {
      connection.publish(live, frame.payload, { headers: msgHeaders(frame.headers) });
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
        frames: frames.length,
        gaps: evidence.filter((gap) => !withheld.includes(gap)),
      },
    };
    pages.push(page);
    await options.beforeAnswer?.(page);
    if (options.loseAnswer?.(place) === true) return;
    const retryAfterPageMs = options.retryAfterPageMs?.(place);
    if (retryAfterPageMs !== undefined) {
      connection.publish(
        reply,
        encodeRoleCatchupAnswer(
          { request: request.request, outcome: "unavailable", retry_after_ms: retryAfterPageMs },
          request
        )
      );
      return;
    }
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
      const place = requests.filter((each) => each.sid === sid && each.ctx === ctx).length;
      requests.push({ sid, ctx, request });
      const { reply } = message;
      if (options.answer === false || reply === undefined || reply === "") return;
      serving = serving.then(() => serve(sid, ctx, request, reply, place));
    },
  });
  await connection.flush();
  return {
    requests,
    pages,
    async flush() {
      await serving;
      await connection.flush();
    },
    async close() {
      await subscription.drain();
      await serving;
    },
  };
}

/**
 * The answer of a claim the role service granted to session `sid` at client instance
 * `clientInstanceId`, as `RoleClaimGrantSchema` reads it: at `pair`, with the role stand-in's
 * project at its committed position as the handled position and `expiryFloor` as the floor.
 */
export function grantedRoleClaim(
  standIn: RoleStandIn,
  sid: string,
  clientInstanceId: string,
  pair: RoleEpochPair = { holder_generation: 1n, holder_epoch: 1n },
  expiryFloor = 0n
): RoleClaimGrant {
  return {
    protocol: 1,
    outcome: "granted",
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
