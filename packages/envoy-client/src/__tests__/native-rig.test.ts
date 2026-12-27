import { describe, expect, test } from "bun:test";
import { agentSubject, roleSubject } from "@legion/contracts";
import {
  buildFanoutCopyHeader,
  contextId,
  decodeCatchup,
  decodeEnvoyNativePosition,
  decodeFrame,
  decodeRoleReceiptAnswer,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITION_PROTOCOL,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  encodeCatchup,
  encodeRoleReceiptRequest,
  FANOUT_COPY_TTL,
  FRAME_HEADER,
  FRAME_REQUEST_HEADER,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  NATS_SEQUENCE_HEADER,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  NATS_TTL_HEADER,
  type NativeFrame,
  nativePositionKeySubject,
  roleMailboxSubject,
  roleSessionSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { type Msg, type NatsConnection, PermissionViolationError } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import { nativeCluster, publishFanout, useNativeClusterDirectory } from "../../test/native/cluster";
import { REGISTRATION_STREAM } from "../../test/native/frame-builders";
import { hostStandIn } from "../../test/native/host-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import { otherDescribe, takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import { clusterHooks } from "../../test/native/session-harness";
import type { NativeCopy, NativeGapReport } from "../native/host";
import { randomId128 } from "../native/ids";
import { headerEntries } from "../native/session";

// The rig the native library's tests run on, proved on itself: the three-server cluster in its two
// accounts, the catch-up and role stand-ins on it, and the host stand-in's durable record. The
// session's grant runs with the catch-up service (test/native/catchup-service.ts) in a cluster of
// its own. The cluster runs under Docker with LEGION_E2E=1 (CI's envoy-client job), or from the
// nats-server LEGION_NATS_SERVER_BIN names (an issue pod):
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-rig.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const SID = "sess-native-rig";
const CTX = contextId(SID, "session", false, ["INFRA"]);
/** Another context of the same session, which the first may not read or speak for. */
const OTHER_CTX = contextId(SID, "session", true, []);
const PROJECT = "INFRA";
const ROLE = "reviewer";
const MAILBOX = sessionMailboxSubject(SID, CTX);

/** The values of `name` in a message's headers. */
function header(message: Msg, name: string): string[] {
  return message.headers?.values(name) ?? [];
}

/** The frame a live message carries, which the contracts' decoder must take. */
function frameOf(message: Msg): NativeFrame {
  const decoded = decodeFrame(headerEntries(message.headers), message.data);
  if (!decoded.ok) throw new Error(`a refused frame: ${JSON.stringify(decoded.refusal)}`);
  return decoded.value;
}

/** A tail request of the context, sent as the session's user. */
function tail(connection: NatsConnection, requestId: string): Promise<Msg> {
  return connection.request(
    sessionServiceSubject("tail", SID, CTX),
    encodeCatchup("CatchupTailRequest", { request_id: requestId }),
    { timeout: timeLeft() }
  );
}

describe.skipIf(!takesStandInRows)("the native cluster and its stand-ins", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [{ sid: SID, ctx: CTX }] });
  let harness: NatsConnection;
  let catchup: CatchupStandIn | undefined;
  let roles: RoleStandIn | undefined;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
      // The rig's session sends tail checks with no registration of its own: a head held as
      // registered answers them with the tail, as a registered context's would be.
      catchup.tailState(SID, CTX, { state: "registered" });
      roles = await roleStandIn({
        connection: await store("roles"),
        project: PROJECT,
        role: ROLE,
        lease: { kind: "held", sid: SID, ctx: CTX, generation: 1n, epoch: 1n },
      });
    },
    async close() {
      await Promise.all([catchup?.close(), roles?.close()]).catch(() => {});
    },
  });

  /** A connection as the session context's user, closed by the teardown. */
  async function session(): Promise<NatsConnection> {
    const connection = await cluster.connectSession(SID, CTX, { timeout: timeLeft() });
    open.push(connection);
    return connection;
  }

  /** The messages `connection` receives on `subject` from now on, once the server has its
   *  subscription. */
  async function listen(connection: NatsConnection, subject: string): Promise<Msg[]> {
    const received: Msg[] = [];
    connection.subscribe(subject, {
      callback: (error, message) => {
        if (error === null) received.push(message);
      },
    });
    await settled("the server's answer to the subscriber's flush", connection.flush());
    return received;
  }

  /** Stores a session copy on the context's mailbox as fan-out does, and returns its sequence,
   *  the mailbox's sequence before it, and its envelope. */
  async function storeCopy(label: string) {
    const jsm = await jetstreamManager(harness, { checkAPI: false, timeout: timeLeft() });
    const last = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: MAILBOX });
    const envelope = new TextEncoder().encode(JSON.stringify({ label }));
    const headers = buildFanoutCopyHeader({
      sourceSubject: agentSubject(PROJECT, SID),
      sourceStreamId: randomId128(),
      sourceSeq: 1n,
      sessionContexts: [CTX],
      contextCap: 2,
      sender: "sender-session",
      publicationId: msgIdPublicationId(randomId128()),
      originProject: PROJECT,
      mailboxSubject: MAILBOX,
      mailboxStreamId: await cluster.mailboxStreamId(),
      // The mailbox fence's subject holds nothing, so its last sequence is 0.
      fencePartition: 0n,
      fenceSeq: 0n,
    });
    const ack = await publishFanout(harness, MAILBOX, envelope, headers);
    return { seq: ack.seq, previous: last?.seq ?? 0, envelope };
  }

  test("a session's tail request crosses its import to the stand-in, and the answer comes back on the context inbox", async () => {
    const connection = await session();
    const requestId = randomId128();
    const answer = await settled("the stand-in's tail answer", tail(connection, requestId));
    expect(answer.subject.startsWith(`${sessionReplyPrefix(SID, CTX)}.`)).toBe(true);
    expect(decodeCatchup("CatchupTailAnswer", answer.string())).toEqual({
      request_id: requestId,
      result: {
        mailbox_stream_id: await cluster.mailboxStreamId(),
        tail_seq: expect.any(Number),
        tail_at: expect.any(String),
        predecessor_mail: false,
        registration: expect.any(Object),
      },
    });
    expect(catchup?.requests.filter((record) => record.request?.request_id === requestId)).toEqual([
      expect.objectContaining({ verb: "tail", sid: SID, ctx: CTX }),
    ]);
  });

  test("a copy stored on the session mailbox reaches its live subject as ENVOY_MAILBOXES' republish", async () => {
    const connection = await session();
    const live = await listen(connection, sessionLiveSubject(SID, CTX));
    const copy = await storeCopy("republished");
    const message = await until("the republished copy on the live subject", () =>
      live.find((received) => header(received, NATS_SEQUENCE_HEADER)[0] === String(copy.seq))
    );
    expect(header(message, NATS_STREAM_HEADER)).toEqual([ENVOY_MAILBOXES_STREAM]);
    expect(header(message, NATS_SUBJECT_HEADER)).toEqual([MAILBOX]);
    expect(header(message, NATS_SEQUENCE_HEADER)).toEqual([String(copy.seq)]);
    expect(header(message, NATS_LAST_SEQUENCE_HEADER)).toEqual([String(copy.previous)]);
    expect(header(message, NATS_TTL_HEADER)).toEqual([FANOUT_COPY_TTL]);
    expect(frameOf(message)).toMatchObject({ kind: "republished", sequence: BigInt(copy.seq) });
    expect(message.data).toEqual(copy.envelope);
  });

  test("a stand-in catch-up frame and a role frame reach the live subject with their contract headers", async () => {
    const connection = await session();
    const live = await listen(connection, sessionLiveSubject(SID, CTX));
    const copy = await storeCopy("caught up");
    const identity = await cluster.mailboxStreamId();
    const requestId = randomId128();
    const cursor = copy.seq - 1;
    const answer = await settled(
      "the stand-in's catch-up answer",
      connection.request(
        sessionServiceSubject("catchup", SID, CTX),
        encodeCatchup("CatchupCatchupRequest", { request_id: requestId, mailbox_seq: cursor }),
        { timeout: timeLeft() }
      )
    );
    expect(decodeCatchup("CatchupCatchupAnswer", answer.string())).toEqual({
      request_id: requestId,
      result: {
        mailbox_stream_id: identity,
        tail_seq: expect.any(Number),
        tail_at: expect.any(String),
        last_frame_seq: copy.seq,
        gap: null,
        bound_ended: false,
      },
    });
    const caughtUp = await until("the catch-up frame on the live subject", () =>
      live.find((received) => header(received, FRAME_REQUEST_HEADER)[0] === requestId)
    );
    expect(header(caughtUp, FRAME_HEADER)).toEqual(["catchup"]);
    expect(frameOf(caughtUp)).toMatchObject({
      kind: "catchup",
      mailbox: "session",
      subject: MAILBOX,
      sequence: BigInt(copy.seq),
      last_sequence: BigInt(cursor),
      mailbox_stream_id: identity,
      catchup_request_id: requestId,
    });
    expect(caughtUp.data).toEqual(copy.envelope);

    const stored = await (roles as RoleStandIn).storeCopy({
      originSubject: roleSubject(PROJECT, ROLE),
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: new TextEncoder().encode('{"role":true}'),
    });
    await (roles as RoleStandIn).sendFrame(stored.sequence);
    const roleMessage = await until("the role frame on the live subject", () =>
      live.find(
        (received) =>
          header(received, FRAME_HEADER)[0] === "role" &&
          header(received, NATS_SEQUENCE_HEADER)[0] === String(stored.sequence)
      )
    );
    expect(frameOf(roleMessage)).toMatchObject({
      kind: "role",
      mailbox: "role",
      subject: roleMailboxSubject(PROJECT, ROLE),
      sequence: stored.sequence,
      last_sequence: stored.predecessor,
      role_predecessor: stored.predecessor,
      mailbox_stream_id: identity,
      role_request: { holder: SID, holder_generation: 1n, holder_epoch: 1n },
    });

    // The holder's receipt for it crosses the role service's import and commits.
    const receipt = await settled(
      "the role stand-in's receipt answer",
      connection.request(
        roleSessionSubject("receipt", SID, CTX),
        encodeRoleReceiptRequest({
          role: ROLE,
          project: PROJECT,
          receipt_seq: stored.sequence,
          holder_generation: 1n,
          holder_epoch: 1n,
        }),
        { timeout: timeLeft() }
      )
    );
    expect(decodeRoleReceiptAnswer(receipt.string())).toEqual({
      outcome: "success",
      receipt_seq: stored.sequence,
      position: stored.sequence,
    });
  });

  test("a session's position put crosses its import into envoy_session_positions and is acknowledged", async () => {
    const connection = await session();
    const position: EnvoyNativePosition = {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: await cluster.mailboxStreamId(),
      mailbox_subject: MAILBOX,
      mailbox_seq: 3,
      registration_seq: 1,
      registration_stream: REGISTRATION_STREAM,
      read_seq: 2,
      source_stream_id: randomId128(),
      source_seq: 7,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 0,
    };
    const subject = nativePositionKeySubject(SID, CTX);
    const ack = await settled(
      "the position put's acknowledgement",
      jetstream(connection, { timeout: timeLeft() }).publish(subject, JSON.stringify(position))
    );
    const bucketStream = `KV_${ENVOY_POSITIONS_BUCKET}`;
    expect(ack).toMatchObject({ stream: bucketStream, duplicate: false });
    const jsm = await jetstreamManager(harness, { checkAPI: false, timeout: timeLeft() });
    const stored = await jsm.streams.getMessage(bucketStream, { seq: ack.seq });
    expect(stored?.subject).toBe(subject);
    expect(decodeEnvoyNativePosition(stored?.string() ?? "")).toEqual(position);
  });

  // Last, since it replaces the stream the rows above store in.
  test("replacing ENVOY_MAILBOXES gives it a new identity, and a restarted server rejoins the cluster", async () => {
    const replaced = await cluster.replaceMailboxes();
    expect(await cluster.mailboxStreamId()).toBe(replaced);

    await cluster.restart(1, performance.now() + timeLeft());
    const connection = await session();
    // A stand-in whose connection was on the restarted server is reconnecting meanwhile, and the
    // import answers no responders until it is back.
    const answer = await until("a tail answer after the restart", () =>
      tail(connection, randomId128()).catch(() => undefined)
    );
    expect(decodeCatchup("CatchupTailAnswer", answer.string())).toMatchObject({
      result: { mailbox_stream_id: replaced, tail_seq: 0 },
    });
  });
});

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native cluster's session grant, with the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        { sid: SID, ctx: CTX },
        { sid: SID, ctx: OTHER_CTX },
      ],
      catchup: service,
    });
    const open = clusterHooks(cluster, { async ready() {}, async close() {} });

    test("the server refuses a session's subscription to another context's live subject and its publish of another context's catch-up request", async () => {
      const connection = await cluster.connectSession(SID, CTX, { timeout: timeLeft() });
      open.push(connection);
      const refusals: PermissionViolationError[] = [];
      void (async () => {
        for await (const status of connection.status()) {
          if (status.type === "error" && status.error instanceof PermissionViolationError) {
            refusals.push(status.error);
          }
        }
      })();

      const otherLive = sessionLiveSubject(SID, OTHER_CTX);
      const ended = await settled(
        "the refused subscription's end",
        connection.subscribe(otherLive).closed
      );
      expect(ended).toBeInstanceOf(PermissionViolationError);
      expect(ended).toMatchObject({ operation: "subscription", subject: otherLive });

      const otherTail = sessionServiceSubject("tail", SID, OTHER_CTX);
      connection.publish(
        otherTail,
        encodeCatchup("CatchupTailRequest", { request_id: randomId128() }),
        {
          reply: `${sessionReplyPrefix(SID, CTX)}.refused`,
        }
      );
      const refused = await until("the server's refusal of the publish", () =>
        refusals.find((refusal) => refusal.operation === "publish")
      );
      expect(refused.subject).toBe(otherTail);
      // A request of its own context sent after it is answered, and the store account saw it cross
      // the import, so the refused one, sent first on the same connection, would have crossed
      // before it had the server let it pass.
      const requestId = randomId128();
      await settled("the service's tail answer after the refusal", tail(connection, requestId));
      await until("the tail request seen crossing the import", () =>
        service
          .requestsOf("tail", { sid: SID, ctx: CTX })
          .some((request) => request.requestId === requestId)
      );
      expect(service.requestsOf("tail", { sid: SID, ctx: OTHER_CTX })).toEqual([]);
    });
  }
);

otherDescribe("the host stand-in", () => {
  /** A copy whose publication digest a role gap below shares. */
  const copy: NativeCopy = {
    session: SID,
    publicationDigest: "d".repeat(64),
    origin: { subject: agentSubject(PROJECT, SID), project: PROJECT },
    envelope: new TextEncoder().encode("{}"),
    mailbox: { subject: MAILBOX, sequence: 1n, mailboxStreamId: "a".repeat(32) },
    storedAtNs: 0n,
    replay: false,
  };

  test("keeps handled copies and reported gaps apart in a record a host made again reads, and waits on a lost record", async () => {
    const directory = hostDirectory();
    const first = hostStandIn({ directory, now: () => 1_000 });
    // A role gap whose digest is the copy's: the two records are apart, so both apply.
    const gap: NativeGapReport = {
      session: SID,
      mailbox: "role",
      subject: roleMailboxSubject(PROJECT, ROLE),
      mailboxStreamId: "a".repeat(32),
      kind: "expired",
      identity: { form: "scalar", digest: "d".repeat(64), coveredSeq: 1n },
      recordKey: "d".repeat(64),
      reload: [],
    };
    expect(await first.handle(copy)).toBe("applied");
    expect(await first.reportGap(gap)).toBe("applied");

    const again = hostStandIn({ directory, now: () => 2_000 });
    expect(await again.handle(copy)).toBe("already-applied");
    expect(await again.reportGap({ ...gap, kind: "retention" })).toBe("already-applied");
    again.authorityUnavailable(true);
    expect(await again.handle(copy)).toBe("wait");
    again.authorityUnavailable(false);
    again.loseRecord(SID);
    expect(await again.handle(copy)).toBe("wait");
    expect(
      again
        .events()
        .filter((event) => event.step === "effect")
        .map((event) => event.item)
    ).toEqual(["copy", "gap"]);
  });

  test("a crash after its record answers already-applied to the host made again, until the retention passes", async () => {
    const directory = hostDirectory();
    let clock = 1_000;
    const first = hostStandIn({ directory, now: () => clock, clockMarginMs: 60_000 });
    first.crashAt("after-record-before-receipt");
    await expect(first.handle(copy)).rejects.toThrow("the host crashed");
    await expect(first.handle(copy)).rejects.toThrow("the host crashed");

    const again = hostStandIn({ directory, now: () => clock, clockMarginMs: 60_000 });
    clock += again.retentionMs;
    expect(await again.handle(copy)).toBe("already-applied");
    clock += 1;
    expect(await again.handle(copy)).toBe("applied");
    expect(again.events().map((event) => event.step)).toEqual([
      "called",
      "effect",
      "recorded",
      "crashed",
      "called",
      "answered",
      "called",
      "pruned",
      "effect",
      "recorded",
      "answered",
    ]);
  });
});
