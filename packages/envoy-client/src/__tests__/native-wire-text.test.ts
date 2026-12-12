import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  type CatchupTailResult,
  decodeCatchup,
  encodeCatchup,
  encodeRoleLeaseRead,
  encodeRoleReceiptAnswer,
  formatNatsTimeStamp,
  type RoleLeaseRead,
  sessionServiceSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { Msg, NatsConnection, Subscription } from "@nats-io/nats-core";
import {
  nativeCluster,
  nativeClusterEnabled,
  ROLE_SERVICE_PREFIX,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import { PROJECT, sessionUser, startSession } from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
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
// gets one. On the three-server cluster, with responders of the row's own in the store account.
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-wire-text.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-wire-text-host");

const REQUESTS = sessionUser("sess-wire-requests");
const CONTROL = sessionUser("sess-wire-control");

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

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

describe.skipIf(!nativeClusterEnabled)("the library's strict reading of wire text", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [REQUESTS, CONTROL] });
  const open: NatsConnection[] = [];
  const inboxes: ContextInbox[] = [];
  const subscriptions: Subscription[] = [];
  let harness: NatsConnection;
  let catchup: NatsConnection;
  let roles: NatsConnection;
  let session: NativeSession | undefined;
  const STOP_HOOK_MS = CLOSE_MS + NATS_STOP_HOOK_MS;

  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await cluster.start(deadline);
    const store = async (user: "harness" | "catchup" | "roles") => {
      const connection = await cluster.connectStore(user, {
        timeout: Math.max(1, deadline - performance.now()),
      });
      open.push(connection);
      return connection;
    };
    harness = await store("harness");
    catchup = await store("catchup");
    roles = await store("roles");
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    for (const subscription of subscriptions.splice(0)) subscription.unsubscribe();
    for (const inbox of inboxes.splice(0)) inbox.close();
    await session?.close();
    session = undefined;
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await session?.close();
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  /** REQUESTS' context inbox on a connection of its own, its waits on `clock`. */
  async function contextInbox(clock: DrivenClock): Promise<ContextInbox> {
    const connection = await cluster.connectSession(REQUESTS.sid, REQUESTS.ctx);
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
    const inbox = await contextInbox(clock);
    const client = new CatchupClient({
      inbox,
      session: REQUESTS.sid,
      context: REQUESTS.ctx,
      periods,
      random: cryptoRandomBytes,
    });
    const result: CatchupTailResult = {
      mailbox_stream_id: "1".repeat(32),
      tail_seq: 1,
      tail_at: formatNatsTimeStamp(1_800_000_000_000_000_000n),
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
            refusal: { code: "private_subject", subject: `notifications.agent.${PROJECT}.x~` },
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
    const inbox = await contextInbox(clock);
    const transport = inboxRoleServiceTransport(inbox, REQUESTS.sid, REQUESTS.ctx, periods);
    const receipt = encodeRoleReceiptAnswer({ outcome: "success", receipt_seq: 5n, position: 5n });
    const lease = (instance: string): RoleLeaseRead => ({
      result: "lease",
      holder: { session: REQUESTS.sid, client_instance_id: instance, holder_state: "live" },
      holder_generation: 1n,
      holder_epoch: 1n,
      serving_side: "role_service",
    });
    let nextReceipt: Uint8Array = MALFORMED;
    let nextRead: Uint8Array = MALFORMED;
    const subject = (verb: string) =>
      `${ROLE_SERVICE_PREFIX}${verb}.session.${REQUESTS.sid}.${REQUESTS.ctx}`;
    await respond(roles, subject("receipt"), () => nextReceipt);
    await respond(roles, subject("read"), () => nextRead);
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

  test("an agent-stream control with an invalid byte, or opening with a byte-order mark, is dropped and counted as a malformed one is, and the watch after them reaches the host", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const controls: AgentStreamControl[] = [];
    session = await startSession({ cluster, user: CONTROL, clock, host, controls });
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
});
