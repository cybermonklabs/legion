import type { RoleClaimAnswer } from "@legion/contracts";
import {
  buildServiceFrame,
  decodeFrame,
  decodeRoleCatchupRequest,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_ROLE_CATCHUP_VERB,
  encodeRoleCatchupAnswer,
  type FrameGap,
  type RoleCatchupRequest,
  roleCatchupSubject,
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
 * The stored history comes from the role stand-in of the request's project and role
 * (`RoleStandIn.orderedRead`), which answers only the lease's holder. A request of no role it
 * serves, of a session that is not the holder, or with no reply subject is recorded when it decodes
 * and gets no answer, so the library's read waits out its answer period. With `answer: false` it
 * records each request and answers none.
 */

/** One request the stand-in decoded. */
export interface RoleReadRecord {
  readonly sid: string;
  readonly ctx: string;
  readonly request: RoleCatchupRequest;
}

export interface RoleReadStandIn {
  /** Every request that decoded, in the order it arrived. */
  readonly requests: readonly RoleReadRecord[];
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
}

/** Starts the stand-in, subscribed once the returned promise resolves. */
export async function roleReadStandIn(options: RoleReadStandInOptions): Promise<RoleReadStandIn> {
  const { connection, standIns } = options;
  const requests: RoleReadRecord[] = [];

  /** Publishes the read's frames and sends its answer. */
  async function serve(sid: string, ctx: string, request: RoleCatchupRequest, reply: string) {
    const standIn = standIns.find(
      (each) => each.project === request.project && each.role === request.role
    );
    const read = await standIn?.orderedRead(sid, request.position);
    if (read === undefined || read.type !== "answer") return;
    let last = request.position;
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
      const decoded = decodeFrame(item.headers);
      if (!decoded.ok) {
        throw new Error(
          `the role history holds a refused frame: ${JSON.stringify(decoded.refusal)}`
        );
      }
      const { subject, sequence, stored_at_ns: storedAtNs } = decoded.value;
      const frame = buildServiceFrame({
        kind: "catchup",
        stored: { subject, sequence, storedAtNs, headers: item.headers },
        readStreamId: read.mailboxStreamId,
        requestId: request.request,
        lastSequence: last,
      });
      if (!frame.ok) {
        throw new Error(`the contracts refuse a role read frame: ${JSON.stringify(frame.refusal)}`);
      }
      connection.publish(sessionLiveSubject(sid, ctx), item.payload, {
        headers: msgHeaders(frame.value),
      });
      last = sequence;
    }
    const answer = { request: request.request, mailbox_stream_id: read.mailboxStreamId, gaps };
    connection.publish(reply, encodeRoleCatchupAnswer({ ...answer, last_seq: last }, request));
  }

  // Requests are served one after another, in the order they arrived.
  let serving: Promise<void> = Promise.resolve();
  const subscription = connection.subscribe(
    `${ENVOY_CATCHUP_PREFIX}${ENVOY_ROLE_CATCHUP_VERB}.session.*.*`,
    {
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
    }
  );
  await connection.flush();
  return {
    requests,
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
