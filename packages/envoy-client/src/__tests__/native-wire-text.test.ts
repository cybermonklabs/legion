import { afterEach, describe, expect, test } from "bun:test";
import { AGENT_STREAM_PROTOCOL, agentStreamControlSubject, agentSubject } from "@legion/contracts";
import {
  type CatchupTailResult,
  decodeCatchup,
  encodeCatchup,
  encodeRoleLeaseRead,
  encodeRoleReceiptAnswer,
  formatNatsTimeStamp,
  type RoleLeaseRead,
  roleSessionSubject,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { Msg, NatsConnection, Subscription } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { nativeCluster, useNativeClusterDirectory } from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { tailRegistration } from "../../test/native/frame-builders";
import { hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  PROJECT,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes } from "../native/ids";
import { ContextInbox, type InboxDropReason, type InboxOutcome } from "../native/inbox";
import { inboxRoleServiceTransport } from "../native/receipts";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The library reads the text of wire bytes as the Go decoders do, strict UTF-8 (`wireText`): a
// body with an invalid byte, and one that opens with a byte-order mark, is refused exactly as a
// malformed body is, for a catch-up answer, a role receipt answer, a role lease read and an
// agent-stream control. A request's refused answer is dropped and counted, and the request stays
// pending until its wait ends; a lenient reading would take the answer with the mark dropped or
// the byte made U+FFFD. The service import passes one answer to each request, so each request
// gets one. On the three-server cluster: the answers come from responders of the row's own in the
// store account, since neither the catch-up service nor the role service sends such bytes, and the
// session that takes the agent-stream controls runs on the catch-up service
// (test/native/catchup-service.ts), in a cluster of its own. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-wire-text.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-wire-text-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const REQUESTS = sessionUser("sess-wire-requests");
const CONTROL = sessionUser("sess-wire-control");

const periods = nativePeriods();

/** The byte-order mark UTF-8 writes. */
const BYTE_ORDER_MARK = [0xef, 0xbb, 0xbf] as const;

/** A byte that opens no UTF-8 sequence. */
const INVALID_BYTE = 0xff;

const encoder = new TextEncoder();

/** The text that is no JSON, a malformed body. */
const MALFORMED = encoder.encode("{not json");

/** `text` with a byte-order mark before it. */
function withMark(text: string): Uint8Array {
  return Uint8Array.from([...BYTE_ORDER_MARK, ...encoder.encode(text)]);
}

/** `text` with its one `~` replaced by a byte that is no UTF-8, inside the string that held it. */
function withInvalidByte(text: string): Uint8Array {
  const bytes = encoder.encode(text);
  const at = bytes.indexOf("~".charCodeAt(0));
  if (at < 0 || bytes.indexOf("~".charCodeAt(0), at + 1) >= 0) {
    throw new Error(`${text} holds no single ~`);
  }
  bytes[at] = INVALID_BYTE;
  return bytes;
}

/** The inbox's drops since `before`. */
function dropsSince(
  inbox: ContextInbox,
  before: Readonly<Record<InboxDropReason, number>>
): Record<InboxDropReason, number> {
  const now = inbox.counters();
  return {
    no_pending_request: now.no_pending_request - before.no_pending_request,
    undecodable_answer: now.undecodable_answer - before.undecodable_answer,
    wrong_request_id: now.wrong_request_id - before.wrong_request_id,
  };
}

/** What a refused answer leaves: one drop of an undecodable answer, and a request lost once its
 *  wait ends. */
const REFUSED = {
  outcome: { type: "lost" },
  drops: { no_pending_request: 0, undecodable_answer: 1, wrong_request_id: 0 },
} as const;

describe.skipIf(!takesStandInRows)("the library's strict reading of wire text", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [REQUESTS] });
  const inboxes: ContextInbox[] = [];
  const subscriptions: Subscription[] = [];
  let catchup: NatsConnection;
  let roles: NatsConnection;

  const open = clusterHooks(cluster, {
    async ready(store) {
      catchup = await store("catchup");
      roles = await store("roles");
    },
    async close() {},
  });

  afterEach(() => {
    for (const subscription of subscriptions.splice(0)) subscription.unsubscribe();
    for (const inbox of inboxes.splice(0)) inbox.close();
  });

  /** REQUESTS' context inbox on a connection of its own, its waits on `clock`. It dials the server
   *  of `responder`, whose answers a row sends: interest that a subscription on another server
   *  holds reaches the inbox's server over a route only some time after its flush, and a request
   *  sent before then ends with no responder. */
  async function contextInbox(
    clock: DrivenClock,
    responder: NatsConnection
  ): Promise<ContextInbox> {
    const connection = await cluster.connectSession(REQUESTS.sid, REQUESTS.ctx, {
      servers: [responder.getServer()],
    });
    open.push(connection);
    const inbox = new ContextInbox({
      connection,
      session: REQUESTS.sid,
      context: REQUESTS.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    await connection.flush();
    return inbox;
  }

  /** Answers each request on `subject`, through `connection`, with the one body `answer` gives. */
  async function respond(
    connection: NatsConnection,
    subject: string,
    answer: (request: Msg) => Uint8Array
  ): Promise<void> {
    subscriptions.push(
      connection.subscribe(subject, {
        callback: (error, request) => {
          if (error === null && request.reply !== undefined) {
            connection.publish(request.reply, answer(request));
          }
        },
      })
    );
    await connection.flush();
  }

  /**
   * What became of the request `ask` sends once its one answer has come: taken, or dropped and
   * counted, in which case the request ends lost when `waitMs` of `clock` pass.
   */
  async function answered<T>(
    what: string,
    inbox: ContextInbox,
    clock: DrivenClock,
    waitMs: number,
    ask: () => Promise<InboxOutcome<T>>
  ): Promise<{ outcome: InboxOutcome<T>; drops: Record<InboxDropReason, number> }> {
    const before = inbox.counters();
    let ended: InboxOutcome<T> | undefined;
    const pending = ask();
    void pending.then((outcome) => {
      ended = outcome;
    });
    await until(`${what}: the answer taken or dropped`, () => {
      const drops = dropsSince(inbox, before);
      return ended !== undefined || drops.undecodable_answer + drops.wrong_request_id > 0;
    });
    if (ended === undefined) clock.advance(waitMs);
    return {
      outcome: await settled(`${what}: the request's end`, pending),
      drops: dropsSince(inbox, before),
    };
  }

  test("a catch-up answer with an invalid byte, or opening with a byte-order mark, is dropped and counted as a malformed one is, and its request is not answered", async () => {
    const clock = drivenClock(START_MS);
    const inbox = await contextInbox(clock, catchup);
    const client = new CatchupClient({
      inbox,
      session: REQUESTS.sid,
      context: REQUESTS.ctx,
      periods,
      random: cryptoRandomBytes,
    });
    const tailAt = formatNatsTimeStamp(1_800_000_000_000_000_000n);
    const result: CatchupTailResult = {
      mailbox_stream_id: "1".repeat(32),
      tail_seq: 1,
      tail_at: tailAt,
      predecessor_mail: false,
      registration: tailRegistration("1".repeat(32), 1, tailAt),
    };
    const valid = (requestId: string) =>
      encodeCatchup("CatchupTailAnswer", { request_id: requestId, result });
    let next: (requestId: string) => Uint8Array = () => MALFORMED;
    await respond(catchup, sessionServiceSubject("tail", REQUESTS.sid, REQUESTS.ctx), (request) =>
      next(decodeCatchup("CatchupTailRequest", request.string()).request_id)
    );
    const tail = (what: string) =>
      answered(what, inbox, clock, periods.catchupAnswerWaitMs, () =>
        client.send("tail", client.newRequestId(), {})
      );
    const refused: Record<string, (requestId: string) => Uint8Array> = {
      "a malformed body": () => MALFORMED,
      // A topic refusal names its subject in text, which a lenient reading would take with U+FFFD.
      "an invalid byte": (requestId) =>
        withInvalidByte(
          encodeCatchup("CatchupTailAnswer", {
            request_id: requestId,
            refusal: { code: "restricted_lane", subject: agentSubject(PROJECT, "x~") },
          })
        ),
      "a byte-order mark": (requestId) => withMark(valid(requestId)),
    };
    for (const [name, body] of Object.entries(refused)) {
      next = body;
      expect({ name, ...(await tail(name)) }).toEqual({ name, ...REFUSED });
    }
    next = (requestId) => encoder.encode(valid(requestId));
    expect(await tail("a valid body")).toEqual({
      outcome: { type: "answer", value: { result } },
      drops: { no_pending_request: 0, undecodable_answer: 0, wrong_request_id: 0 },
    });
  });

  test("a role receipt answer and a role lease read with an invalid byte, or opening with a byte-order mark, are dropped and counted as a malformed one is, and their requests are not answered", async () => {
    const clock = drivenClock(START_MS);
    const inbox = await contextInbox(clock, roles);
    const transport = inboxRoleServiceTransport(inbox, REQUESTS.sid, REQUESTS.ctx, periods);
    const receipt = encodeRoleReceiptAnswer({ outcome: "success", receipt_seq: 5n, position: 5n });
    const lease = (instance: string): Extract<RoleLeaseRead, { result: "lease" }> => ({
      result: "lease",
      holder: { session: REQUESTS.sid, client_instance_id: instance, holder_state: "live" },
      holder_generation: 1n,
      holder_epoch: 1n,
      serving_side: "role_service",
    });
    let nextReceipt: Uint8Array = MALFORMED;
    let nextRead: Uint8Array = MALFORMED;
    const { sid, ctx } = REQUESTS;
    await respond(roles, roleSessionSubject("receipt", sid, ctx), () => nextReceipt);
    await respond(roles, roleSessionSubject("read", sid, ctx), () => nextRead);
    const sendReceipt = (what: string) =>
      answered(what, inbox, clock, periods.requestTimeoutMs, () =>
        transport.receipt({
          role: "reviewer",
          project: PROJECT,
          receipt_seq: 5n,
          holder_generation: 1n,
          holder_epoch: 1n,
        })
      );
    const readLease = (what: string) =>
      answered(what, inbox, clock, periods.requestTimeoutMs, () =>
        transport.leaseRead({ role: "reviewer", project: PROJECT })
      );
    const refusedReceipts: Record<string, Uint8Array> = {
      "a malformed receipt answer": MALFORMED,
      // A receipt answer holds no text, so the byte stands where JSON takes none either.
      "a receipt answer with an invalid byte": Uint8Array.from([
        ...encoder.encode(receipt.slice(0, 1)),
        INVALID_BYTE,
        ...encoder.encode(receipt.slice(1)),
      ]),
      "a receipt answer with a byte-order mark": withMark(receipt),
    };
    for (const [name, body] of Object.entries(refusedReceipts)) {
      nextReceipt = body;
      expect({ name, ...(await sendReceipt(name)) }).toEqual({ name, ...REFUSED });
    }
    const refusedReads: Record<string, Uint8Array> = {
      "a malformed lease read": MALFORMED,
      // A holder's client instance id is text, which a lenient reading would take with U+FFFD.
      "a lease read with an invalid byte": withInvalidByte(
        encodeRoleLeaseRead(lease("instance-~"))
      ),
      "a lease read with a byte-order mark": withMark(encodeRoleLeaseRead(lease("instance-1"))),
      "a held lease at holder_generation 0": encoder.encode(
        encodeRoleLeaseRead(lease("instance-1")).replace(
          '"holder_generation":1',
          '"holder_generation":0'
        )
      ),
      "a vacant lease at holder_generation 0": encoder.encode(
        encodeRoleLeaseRead({ ...lease("instance-1"), holder: null }).replace(
          '"holder_generation":1',
          '"holder_generation":0'
        )
      ),
    };
    for (const [name, body] of Object.entries(refusedReads)) {
      nextRead = body;
      expect({ name, ...(await readLease(name)) }).toEqual({ name, ...REFUSED });
    }
    const none = { no_pending_request: 0, undecodable_answer: 0, wrong_request_id: 0 };
    nextReceipt = encoder.encode(receipt);
    expect(await sendReceipt("a valid receipt answer")).toEqual({
      outcome: { type: "answer", value: { outcome: "success", receipt_seq: 5n, position: 5n } },
      drops: none,
    });
    nextRead = encoder.encode(encodeRoleLeaseRead(lease("instance-1")));
    expect(await readLease("a valid lease read")).toEqual({
      outcome: { type: "answer", value: lease("instance-1") },
      drops: none,
    });
  });
});

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the library's strict reading of an agent-stream control, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, { sessions: [CONTROL], catchup: service });
    let harness: NatsConnection;
    let session: NativeSession | undefined;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
      },
      async close() {
        await session?.close();
      },
    });

    test("an agent-stream control with an invalid byte, or opening with a byte-order mark, is dropped and counted as a malformed one is, and the watch after them reaches the host", async () => {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const controls: AgentStreamControl[] = [];
      session = await startSession({
        cluster,
        user: CONTROL,
        clock,
        host,
        controls,
        servers: [serverOf(harness)],
      });
      const watch = JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "watch" });
      const subject = agentStreamControlSubject(CONTROL.sid);
      harness.publish(
        subject,
        withInvalidByte(`{"v":${AGENT_STREAM_PROTOCOL},"type":"watch","note":"~"}`)
      );
      harness.publish(subject, withMark(watch));
      harness.publish(subject, MALFORMED);
      harness.publish(subject, watch);
      await until("the watch after the refused controls", () => controls.length > 0);
      expect(controls).toEqual([{ type: "watch" }]);
      expect(session.counters().control).toEqual({
        not_json: 3,
        replyless_not_watch: 0,
        request_not_decoded: 0,
      });
    });
  }
);
