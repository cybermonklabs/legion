import { expect } from "bun:test";
import type { RoleClaimGrant } from "@legion/contracts";
import {
  decodeRoleCatchupAnswer,
  encodeRoleCatchupAnswer,
  FRAME_REQUEST_HEADER,
  type FrameGap,
  gapDigest,
  gapRangeDigest,
  type NativeHeaders,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  type RoleCatchupRequest,
  STORED_READ_PAGE_MAX_ITEMS,
} from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import { drivenClock } from "../../test/native/driven-clock";
import {
  CTX,
  catchupFrame,
  IDENTITY_I,
  IDENTITY_N,
  live,
  ROLE,
  ROLE_MAILBOX,
  ROLE_PROJECT,
  roleCopyHeaders,
  roleFrame,
  roleGapHeaders,
  SID,
  TAIL_0,
  TAIL_1,
  tail,
} from "../../test/native/frame-builders";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import { nativePeriods } from "../native/clock";
import {
  FrameAcceptance,
  type FrameDecision,
  type LiveBufferBound,
  type RolePageBound,
} from "../native/frame-acceptance";
import { cryptoRandomBytes } from "../native/ids";
import { ContextInbox, type InboxOutcome } from "../native/inbox";
import { RoleReceipts } from "../native/receipts";
import { readRoleCatchup } from "../native/role-catchup";
import { type RoleDecision, RoleMailboxes } from "../native/roles";

// The role adapter driven through the frame-acceptance machine as the session wires them, with
// frames the contracts' builders made and canonical granted claims: committed progress, traversal
// and the expiry floor kept apart, gap evidence and retention descriptors, the declared ordered
// role read's chain on the live subject, a replaced stream and claims at other pairs.

function claim(position = 10, floor = 0, epoch = 1): RoleClaimGrant {
  return {
    protocol: 1,
    outcome: "granted",
    holder: { session: SID, client_instance_id: "instance" },
    holder_generation: 1,
    holder_epoch: epoch,
    projects: { [ROLE_PROJECT]: { handled_position: position, expiry_floor: floor } },
  };
}

/** The decisions as a row compares them. */
function said(decisions: readonly RoleDecision[]): string[] {
  return decisions.map((decision) => {
    switch (decision.type) {
      case "deliver":
        return `deliver ${decision.copy.frame.sequence}`;
      case "gap": {
        const { identity, kind } = decision.report;
        return identity.form === "scalar"
          ? `gap ${kind} ${identity.coveredSeq}`
          : `gap ${kind} (${identity.from}, ${identity.through}]`;
      }
      case "drop":
        return `drop ${decision.reason}`;
      case "retry_read":
        return `retry ${decision.request} after ${decision.afterMs}`;
      case "read":
        return `read after ${decision.request.position}${decision.delayed ? " delayed" : ""}`;
    }
    throw new Error(`unrecognized role decision ${JSON.stringify(decision)}`);
  });
}

/** The request of the one read among `decisions`. */
function requestOf(decisions: readonly RoleDecision[]): RoleCatchupRequest {
  const found = decisions.filter((decision) => decision.type === "read");
  expect(found).toHaveLength(1);
  return (found[0] as Extract<RoleDecision, { type: "read" }>).request;
}

/** A live buffer of two frames, holding a page of one frame beside a reserve of one. */
const TWO_FRAMES: { readonly bound: LiveBufferBound; readonly page: RolePageBound } = {
  bound: { frames: 2, bytes: 1 << 20 },
  page: { frames: 1, bytes: ROLE_SERVICE_FRAME_MAX_BYTES, reserve: { frames: 1, bytes: 1 << 18 } },
};

/** A context holding identity I and the role's claim at `position`, the frame-acceptance machine
 *  and the role adapter wired as the session wires them, once the read the hold owes ended: the
 *  mailbox held nothing above `position`, so its one answer sent no frame. */
function holding(
  position = 10,
  options: {
    readonly floor?: number;
    readonly bound?: LiveBufferBound;
    readonly page?: RolePageBound;
  } = {}
) {
  let request = 0;
  const roles = new RoleMailboxes({
    session: SID,
    clientInstanceId: "instance",
    bound: options.bound ?? { frames: 64, bytes: 1 << 20 },
    page: options.page ?? { frames: 48, bytes: 3 << 18, reserve: { frames: 16, bytes: 1 << 18 } },
    newRequestId: () => (++request).toString(16).padStart(32, "0"),
  });
  const acceptance = new FrameAcceptance({
    session: SID,
    context: CTX,
    position: { mailboxStreamId: IDENTITY_I, seq: 10n },
    bound: { frames: 64, bytes: 1 << 20 },
    heldRole: (mailbox) => roles.holds(mailbox),
  });
  acceptance.connected();
  acceptance.tailSent(TAIL_0);
  acceptance.tailAnswered(TAIL_0, tail(IDENTITY_I));
  /** The answer of `read` through the contracts' codec: the end of the range it read, `last`,
   *  and the frames it sent, `frames`. */
  const answer = (
    read: RoleCatchupRequest,
    gaps: readonly FrameGap[] = [],
    last = read.position,
    frames = 0
  ) =>
    roles.catchupAnswered(
      decodeRoleCatchupAnswer(
        encodeRoleCatchupAnswer(
          { request: read.request, mailbox_stream_id: IDENTITY_I, last_seq: last, frames, gaps },
          read
        ),
        read
      )
    );
  const owed = requestOf(roles.hold({ role: ROLE, claim: claim(position, options.floor) }));
  expect(owed.position).toBe(BigInt(position));
  expect(said(answer(owed))).toEqual([]);
  /** The role adapter's decisions for frame-acceptance decisions, in their order, as the session
   *  acts on them. */
  const act = (decisions: readonly FrameDecision[]): RoleDecision[] =>
    decisions.flatMap((decision) => {
      if (decision.type === "stream_replaced") return roles.streamReplaced();
      if (decision.type === "role") return roles.receive(decision.frame, decision.bytes);
      if (decision.type === "role_discarded") {
        return roles.discarded(decision.mailbox, decision.sequence);
      }
      return [];
    });
  const receive = (headers: NativeHeaders) => act(acceptance.receive(live(headers)));
  /** The catch-up frame of `read` on the live subject, a role copy at `sequence`. */
  const frame = (
    read: RoleCatchupRequest,
    predecessor: bigint,
    sequence: bigint,
    last = read.position
  ) =>
    receive(
      catchupFrame(roleCopyHeaders(predecessor), sequence, last, {
        mailbox: ROLE_MAILBOX,
        requestId: read.request,
      })
    );
  return { roles, acceptance, act, receive, frame, answer };
}

describe("the canonical held role", () => {
  test("the granted handled position releases copies with no committed-position read", () => {
    const { receive } = holding();
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 11n)))).toEqual(["deliver 11"]);
  });

  test("a grant to another session or process gives no hold and is counted, and a body the contracts refuse and bytes that are no UTF-8 are refused", () => {
    const { roles } = holding();
    for (const holder of [
      { session: "another-session", client_instance_id: "instance" },
      { session: SID, client_instance_id: "another-process" },
    ]) {
      const claimAnswer = JSON.stringify({ ...claim(), holder });
      expect(roles.granted({ role: ROLE, claimAnswer })).toBeUndefined();
    }
    expect(roles.counters().other_holder).toBe(2);
    for (const claimAnswer of [
      JSON.stringify({ error: "refused" }),
      JSON.stringify({ ...claim(), extra: true }),
      new Uint8Array([0xff]),
    ]) {
      expect(() => roles.granted({ role: ROLE, claimAnswer })).toThrow();
    }
    expect(
      roles.granted({
        role: ROLE,
        claimAnswer: new TextEncoder().encode(JSON.stringify(claim())),
      })
    ).toEqual({ role: ROLE, claim: claim() });
    expect(roles.counters().not_granted).toBe(0);
  });

  test("a claim at the same pair changes which projects are held and raises positions and floors only, and only a newly named project's mailbox owes a read", () => {
    const { roles, receive } = holding(20, { floor: 25 });
    expect(said(roles.hold({ role: ROLE, claim: claim(10, 0) }))).toEqual([]);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual(["drop repeat"]);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 24n)))).toEqual(["read after 20"]);
    const other = { OTHER: { handled_position: 0, expiry_floor: 0 } };
    expect(said(roles.hold({ role: ROLE, claim: { ...claim(), projects: other } }))).toEqual([
      "drop released",
      "read after 0",
    ]);
    expect(roles.holds(ROLE_MAILBOX)).toBe(false);
    expect(roles.holdsOf(ROLE).map((hold) => hold.project)).toEqual(["OTHER"]);
    roles.hold({ role: ROLE, claim: { ...claim(), projects: {} } });
    expect(roles.holdsOf(ROLE)).toEqual([]);
  });

  test("a copy at or below the expiry floor waits for the read's gap evidence, and the floor moves no committed position", () => {
    const { receive, frame, answer } = holding(10, { floor: 20 });
    const asked = receive(roleFrame(roleCopyHeaders(10n), 20n));
    expect(said(asked)).toEqual(["read after 10"]);
    const read = requestOf(asked);
    expect(said(frame(read, 20n, 30n))).toEqual([]);
    const expired: FrameGap = { form: "scalar", kind: "expired", covered_seq: 20n };
    expect(said(answer(read, [expired], 30n, 1))).toEqual([
      "gap expired 20",
      "deliver 30",
      "drop repeat",
    ]);
  });

  test("a receipt's success above its sequence raises the committed position and the head with it", async () => {
    const { roles, receive } = holding();
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual(["deliver 20"]);
    const [hold] = roles.holdsOf(ROLE);
    if (hold === undefined) throw new Error("no held mailbox");
    const receipts = new RoleReceipts({
      session: SID,
      clock: drivenClock(),
      periods: nativePeriods(),
      transport: {
        receipt: async () => ({
          type: "answer",
          value: { outcome: "success", receipt_seq: 20n, position: 40n },
        }),
        leaseRead: async () => ({ type: "answer", value: { result: "no_lease" } }),
      },
      onCommitted: (committed, position) => {
        roles.committed(committed, position);
      },
    });
    receipts.hold(hold);
    receipts.enqueue(hold, 20n);
    await until("the receipt completed", () => receipts.counters().completed === 1);
    receipts.close();
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual(["drop repeat"]);
    expect(said(receive(roleFrame(roleCopyHeaders(40n), 50n)))).toEqual(["deliver 50"]);
  });

  test("an input it cannot hold is refused", () => {
    expect(() => holding(10, { bound: { frames: 0, bytes: 1 } })).toThrow(RangeError);
    const page = TWO_FRAMES.page;
    for (const refused of [
      { ...page, frames: 0 },
      { ...page, bytes: ROLE_SERVICE_FRAME_MAX_BYTES - 1 },
      { ...page, reserve: { frames: -1, bytes: 0 } },
      { ...page, reserve: { frames: 2, bytes: 0 } },
    ]) {
      expect(() => holding(10, { bound: TWO_FRAMES.bound, page: refused })).toThrow(RangeError);
    }
    const { roles } = holding();
    expect(() => roles.hold({ role: ROLE, claim: claim(-1) })).toThrow(RangeError);
  });

  test("a role page of one frame more than a role catch-up request may ask for is refused under a live buffer that holds it, and a page of the most it may ask for is taken", () => {
    const most = STORED_READ_PAGE_MAX_ITEMS;
    const bound = { frames: 2 * most, bytes: 1 << 20 };
    const page = { ...TWO_FRAMES.page, frames: most };
    expect(() => holding(10, { bound, page: { ...page, frames: most + 1 } })).toThrow(
      `the role page's frame bound ${most + 1} is not from 1 to ${most}`
    );
    expect(() => holding(10, { bound, page })).not.toThrow();
  });
});

describe("the role position filter", () => {
  test("case 6: copies 30 then 20 reach the host as 20 then 30 and ask one ordered read", () => {
    const { receive } = holding();
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["read after 10"]);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual([
      "deliver 20",
      "deliver 30",
    ]);
  });

  test("a copy at or below the head is a repeat, and gap evidence there is still reported", () => {
    const { roles, receive } = holding(30);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 25n)))).toEqual(["drop repeat"]);
    const gap = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(receive(gap))).toEqual(["gap expired 20"]);
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual(["deliver 40"]);
    expect(roles.counters().repeat).toBe(1);
  });

  test("a gap marker counts as passed and releases the copy whose predecessor names it", () => {
    const { receive } = holding(20);
    expect(said(receive(roleFrame(roleCopyHeaders(25n), 30n)))).toEqual(["read after 20"]);
    const marker = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(receive(marker))).toEqual(["gap expired 20", "deliver 30"]);
  });

  test("a retention descriptor passes its interval, and a wider one is reported again", () => {
    const { receive } = holding();
    expect(said(receive(roleFrame(roleCopyHeaders(35n), 40n)))).toEqual(["read after 10"]);
    const narrow = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 30n }),
      30n
    );
    expect(said(receive(narrow))).toEqual(["gap retention (10, 30]"]);
    const wider = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(receive(wider))).toEqual(["gap retention (10, 35]", "deliver 40"]);
  });

  test("a descriptor stored after the interval it covers is reported once its from is passed", () => {
    const { receive } = holding();
    expect(said(receive(roleFrame(roleCopyHeaders(31n), 40n)))).toEqual(["read after 10"]);
    const descriptor = roleFrame(
      roleGapHeaders(30n, { kind: "retention", from: 10n, through: 30n }),
      31n
    );
    expect(said(receive(descriptor))).toEqual(["gap retention (10, 30]", "deliver 40"]);
  });
});

describe("the ordered role read", () => {
  test("an answer's expired gap for 20 is reported under its scalar digest and releases 30", () => {
    const { roles, receive, frame, answer } = holding();
    const read = requestOf(receive(roleFrame(roleCopyHeaders(20n), 30n)));
    expect(said(frame(read, 20n, 30n))).toEqual([]);
    const decisions = answer(read, [{ form: "scalar", kind: "expired", covered_seq: 20n }], 30n, 1);
    expect(said(decisions)).toEqual(["gap expired 20", "deliver 30", "drop repeat"]);
    const gap = decisions[0] as Extract<RoleDecision, { type: "gap" }>;
    expect(gap.report.identity.digest).toBe(gapDigest(ROLE_MAILBOX, IDENTITY_I, 20n));
    expect(Object.entries(roles.counters()).filter(([, count]) => count !== 0)).toEqual([
      ["repeat", 1],
    ]);
  });

  test("the read's catch-up frames keep a chain of their own beside the session's attempt and wait for its answer, whose gaps go among them in stored order", () => {
    const { acceptance, receive, frame, answer } = holding();
    const read = requestOf(receive(roleFrame(roleCopyHeaders(35n), 40n)));
    acceptance.catchupSent("a".repeat(32), 0n);
    expect(said(frame(read, 10n, 12n))).toEqual([]);
    expect(said(frame(read, 35n, 40n, 12n))).toEqual([]);
    const decisions = answer(
      read,
      [
        { form: "scalar", kind: "retention", covered_seq: 11n },
        { form: "range", kind: "retention", from: 12n, through: 35n },
      ],
      40n,
      2
    );
    expect(said(decisions)).toEqual([
      "gap retention 11",
      "deliver 12",
      "gap retention (12, 35]",
      "deliver 40",
      "drop repeat",
    ]);
    const range = decisions[2] as Extract<RoleDecision, { type: "gap" }>;
    expect(range.report.identity.digest).toBe(gapRangeDigest(ROLE_MAILBOX, IDENTITY_I, 12n, 35n));
    expect(acceptance.pendingCatchup()).toBe("a".repeat(32));
  });

  test("an answer's gap at or below the requested position reaches the host before the read's frames", () => {
    const { roles, receive, frame, answer } = holding(20);
    const read = requestOf(receive(roleFrame(roleCopyHeaders(30n), 40n)));
    expect(read.position).toBe(20n);
    expect(said(frame(read, 20n, 30n))).toEqual([]);
    expect(said(frame(read, 30n, 40n, 30n))).toEqual([]);
    const expired: FrameGap = { form: "scalar", kind: "expired", covered_seq: 20n };
    expect(said(answer(read, [expired], 40n, 2))).toEqual([
      "gap expired 20",
      "deliver 30",
      "deliver 40",
      "drop repeat",
    ]);
    expect(roles.counters().repeat).toBe(1);
  });

  test("an answer that leaves a frame waiting, and a lost read, read again after the interval under a new id; an earlier read's answer changes nothing", () => {
    const { roles, receive, frame, answer } = holding();
    const lost20: FrameGap = { form: "scalar", kind: "lost", covered_seq: 20n };
    const first = requestOf(receive(roleFrame(roleCopyHeaders(20n), 30n)));
    const again = answer(first);
    expect(said(again)).toEqual(["read after 10 delayed"]);
    const second = requestOf(again);
    expect(second.request).not.toBe(first.request);
    expect(said(answer(first, [lost20], 30n))).toEqual([]);
    const third = requestOf(roles.catchupLost(second.request));
    expect(third.request).not.toBe(second.request);
    const empty: FrameGap = { form: "range", kind: "retention", from: 20n, through: 20n };
    expect(() => answer(third, [empty])).toThrow();
    expect(said(frame(third, 20n, 30n))).toEqual([]);
    expect(said(answer(third, [lost20], 30n, 1))).toEqual([
      "gap lost 20",
      "deliver 30",
      "drop repeat",
    ]);
  });

  test("an unavailable role answer discards its staged page and retries an owed read under a fresh id without releasing its frames or gaps", () => {
    const { roles, frame, answer } = holding();
    roles.pause();
    const first = requestOf(roles.resume());
    expect(said(frame(first, 10n, 20n))).toEqual([]);
    const unavailable = decodeRoleCatchupAnswer(
      JSON.stringify({
        v: 1,
        request: first.request,
        outcome: "unavailable",
        retry_after_ms: 2_000,
      }),
      first
    );
    expect(roles.catchupAnswered(unavailable)).toEqual([
      { type: "retry_read", request: first.request, afterMs: 2_000 },
    ]);
    expect(roles.reading(first.request)).toBe(false);
    expect(said(frame(first, 20n, 30n, 20n))).toEqual(["drop stale_read"]);
    expect(
      said(answer(first, [{ form: "scalar", kind: "expired", covered_seq: 11n }], 20n, 1))
    ).toEqual([]);
    expect(roles.catchupAnswered(unavailable)).toEqual([]);
    expect(roles.catchupLost(first.request)).toEqual([]);
    const retry = roles.retryRead(first.request);
    expect(said(retry)).toEqual(["read after 10"]);
    const second = requestOf(retry);
    expect(second.request).not.toBe(first.request);
    expect(roles.retryRead(first.request)).toEqual([]);
    expect(roles.catchupAnswered(unavailable)).toEqual([]);
    expect(said(frame(second, 10n, 20n))).toEqual([]);
    const next = answer(second, [{ form: "scalar", kind: "expired", covered_seq: 11n }], 20n, 1);
    expect(said(next)).toEqual(["gap expired 11", "deliver 20", "read after 20"]);
    expect(said(answer(requestOf(next)))).toEqual([]);
  });

  test("an unavailable role retry reads from the live progress released during its wait, not the failed attempt's head", () => {
    const { roles, receive, frame, answer } = holding();
    roles.pause();
    const first = requestOf(roles.resume());
    expect(said(frame(first, 10n, 20n))).toEqual([]);
    const unavailable = decodeRoleCatchupAnswer(
      JSON.stringify({
        v: 1,
        request: first.request,
        outcome: "unavailable",
        retry_after_ms: 2_000,
      }),
      first
    );
    expect(roles.catchupAnswered(unavailable)).toEqual([
      { type: "retry_read", request: first.request, afterMs: 2_000 },
    ]);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual(["deliver 20"]);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["deliver 30"]);
    expect(roles.catchupAnswered(unavailable)).toEqual([]);
    const retry = roles.retryRead(first.request);
    expect(said(retry)).toEqual(["read after 30"]);
    const second = requestOf(retry);
    expect(second.request).not.toBe(first.request);
    expect(said(answer(second))).toEqual([]);
  });

  test("an unavailable role retry token cannot revive a released mailbox, replaced identity or newer claim", () => {
    for (const cancel of ["release", "identity", "claim"] as const) {
      const { roles } = holding();
      roles.pause();
      const first = requestOf(roles.resume());
      const unavailable = decodeRoleCatchupAnswer(
        JSON.stringify({
          v: 1,
          request: first.request,
          outcome: "unavailable",
          retry_after_ms: 2_000,
        }),
        first
      );
      expect(roles.catchupAnswered(unavailable)).toEqual([
        { type: "retry_read", request: first.request, afterMs: 2_000 },
      ]);
      if (cancel === "release") {
        roles.release(ROLE);
        roles.hold({ role: ROLE, claim: claim() });
      } else if (cancel === "identity") {
        roles.streamReplaced();
      } else {
        roles.hold({ role: ROLE, claim: claim(10, 0, 2) });
      }
      expect(roles.retryRead(first.request)).toEqual([]);
      expect(roles.catchupAnswered(unavailable)).toEqual([]);
    }
  });

  for (const ends of ["during", "after"] as const) {
    test(`an unavailable role answer's interval that ends ${ends} a break of the connection is waited in full, and then one read goes out under a new id`, () => {
      const { roles } = holding();
      roles.pause();
      const first = requestOf(roles.resume());
      const unavailable = decodeRoleCatchupAnswer(
        JSON.stringify({
          v: 1,
          request: first.request,
          outcome: "unavailable",
          retry_after_ms: 2_000,
        }),
        first
      );
      expect(roles.catchupAnswered(unavailable)).toEqual([
        { type: "retry_read", request: first.request, afterMs: 2_000 },
      ]);
      roles.pause();
      const early = ends === "during" ? roles.retryRead(first.request) : roles.resume();
      expect(early).toEqual([]);
      const asked = ends === "during" ? roles.resume() : roles.retryRead(first.request);
      expect(said(asked)).toEqual(["read after 10"]);
      expect(requestOf(asked).request).not.toBe(first.request);
      expect(roles.retryRead(first.request)).toEqual([]);
    });
  }

  test("the role-read inbox accepts the unavailable alternative and cancels its answer timeout", async () => {
    const { roles } = holding();
    roles.pause();
    const request = requestOf(roles.resume());
    const clock = drivenClock();
    const periods = nativePeriods();
    let deliver: ((error: null, message: Msg) => void) | undefined;
    let reply = "";
    const connection = {
      subscribe(_subject: string, options: { callback: (error: null, message: Msg) => void }) {
        deliver = options.callback;
        return { unsubscribe() {} };
      },
      publish(_subject: string, _payload: string, options: { reply: string }) {
        reply = options.reply;
      },
    } as unknown as NatsConnection;
    const inbox = new ContextInbox({
      connection,
      session: SID,
      context: CTX,
      clock,
      random: cryptoRandomBytes,
    });
    try {
      const pending = readRoleCatchup(inbox, SID, CTX, request, periods);
      if (deliver === undefined) throw new Error("no inbox subscription");
      deliver(null, {
        subject: reply,
        data: new TextEncoder().encode(
          JSON.stringify({
            v: 1,
            request: request.request,
            outcome: "unavailable",
            retry_after_ms: 2_000,
          })
        ),
      } as Msg);
      expect(clock.pending()).toEqual([]);
      expect(await pending).toEqual({
        type: "answer",
        value: { request: request.request, outcome: "unavailable", retry_after_ms: 2_000 },
      });
      expect(inbox.counters()).toEqual({
        no_pending_request: 0,
        undecodable_answer: 0,
        wrong_request_id: 0,
      });
    } finally {
      inbox.close();
    }
  });

  test("stale, mixed, unknown and malformed unavailable answers keep the same role-read timeout", async () => {
    const { roles } = holding();
    roles.pause();
    const request = requestOf(roles.resume());
    const unavailable = {
      v: 1,
      request: request.request,
      outcome: "unavailable",
      retry_after_ms: 2_000,
    };
    for (const body of [
      { ...unavailable, request: "f".repeat(32) },
      { ...unavailable, outcome: "unknown" },
      { ...unavailable, retry_after_ms: 0 },
      { ...unavailable, retry_after_ms: 1.5 },
      { ...unavailable, mailbox_stream_id: IDENTITY_I, last_seq: 10, frames: 0, gaps: [] },
      { ...unavailable, extra: true },
      { v: 1, request: request.request, retry_after_ms: 2_000 },
    ]) {
      const clock = drivenClock();
      const periods = nativePeriods();
      let deliver: ((error: null, message: Msg) => void) | undefined;
      let reply = "";
      const connection = {
        subscribe(_subject: string, options: { callback: (error: null, message: Msg) => void }) {
          deliver = options.callback;
          return { unsubscribe() {} };
        },
        publish(_subject: string, _payload: string, options: { reply: string }) {
          reply = options.reply;
        },
      } as unknown as NatsConnection;
      const inbox = new ContextInbox({
        connection,
        session: SID,
        context: CTX,
        clock,
        random: cryptoRandomBytes,
      });
      try {
        const pending = readRoleCatchup(inbox, SID, CTX, request, periods);
        let ended: InboxOutcome<unknown> | undefined;
        void pending.then((outcome) => {
          ended = outcome;
        });
        clock.advance(1);
        if (deliver === undefined) throw new Error("no inbox subscription");
        deliver(null, {
          subject: reply,
          data: new TextEncoder().encode(JSON.stringify(body)),
        } as Msg);
        await Promise.resolve();
        expect(ended).toBeUndefined();
        expect(clock.pending()).toEqual([
          { dueAt: periods.catchupAnswerWaitMs, ms: periods.catchupAnswerWaitMs },
        ]);
        expect(inbox.counters().undecodable_answer).toBe(1);
        clock.advance(periods.catchupAnswerWaitMs - 2);
        expect(ended).toBeUndefined();
        clock.advance(1);
        expect(await pending).toEqual({ type: "lost" });
      } finally {
        inbox.close();
      }
    }
  });

  test("an unavailable role page preserves the head of an earlier expired-only page while discarding a staged gap frame and copy", () => {
    const { roles, receive, frame, answer } = holding();
    roles.pause();
    const first = requestOf(roles.resume());
    const expired = answer(first, [{ form: "scalar", kind: "expired", covered_seq: 20n }], 20n);
    expect(said(expired)).toEqual(["gap expired 20", "read after 20"]);
    const second = requestOf(expired);
    const stagedGap = catchupFrame(
      roleGapHeaders(20n, { kind: "expired", covered: 25n }),
      25n,
      20n,
      { mailbox: ROLE_MAILBOX, requestId: second.request }
    );
    expect(said(receive(stagedGap))).toEqual([]);
    expect(said(frame(second, 25n, 30n, 25n))).toEqual([]);
    const unavailable = decodeRoleCatchupAnswer(
      JSON.stringify({
        v: 1,
        request: second.request,
        outcome: "unavailable",
        retry_after_ms: 2_000,
      }),
      second
    );
    expect(roles.catchupAnswered(unavailable)).toEqual([
      { type: "retry_read", request: second.request, afterMs: 2_000 },
    ]);
    const third = requestOf(roles.retryRead(second.request));
    expect(third.position).toBe(20n);
    expect(third.request).not.toBe(second.request);
    expect(said(frame(third, 25n, 30n))).toEqual([]);
    const next = answer(third, [{ form: "scalar", kind: "expired", covered_seq: 25n }], 30n, 1);
    expect(said(next)).toEqual(["gap expired 25", "deliver 30", "read after 30"]);
    expect(said(answer(requestOf(next)))).toEqual([]);
  });

  test("a broken chain, and an answer that counts a frame the chain did not take, complete no read", () => {
    const { receive, frame, answer } = holding();
    const first = requestOf(receive(roleFrame(roleCopyHeaders(20n), 30n)));
    expect(said(frame(first, 20n, 30n, 20n))).toEqual([
      "drop broken_chain",
      "read after 10 delayed",
    ]);
    const expired: FrameGap = { form: "scalar", kind: "expired", covered_seq: 20n };
    expect(said(answer(first, [expired], 30n, 1))).toEqual([]);
    const other = holding();
    const read = requestOf(other.receive(roleFrame(roleCopyHeaders(20n), 30n)));
    expect(said(other.answer(read, [expired], 30n, 1))).toEqual(["read after 10 delayed"]);
  });

  test("while a page is in flight, a live frame that finds the reserve full is discarded and counted, the page goes on, and a later page reads it", () => {
    const { roles, receive, frame, answer } = holding(10, TWO_FRAMES);
    const first = requestOf(receive(roleFrame(roleCopyHeaders(20n), 30n)));
    expect(first).toMatchObject({
      position: 10n,
      max_frames: 1,
      max_bytes: ROLE_SERVICE_FRAME_MAX_BYTES,
    });
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual(["drop reserve_full"]);
    expect(said(frame(first, 10n, 20n))).toEqual([]);
    const next = answer(first, [], 20n, 1);
    expect(said(next)).toEqual(["deliver 20", "deliver 30", "read after 30"]);
    const second = requestOf(next);
    expect(said(frame(second, 30n, 40n))).toEqual([]);
    expect(said(answer(second, [], 40n, 1))).toEqual(["deliver 40"]);
    expect(roles.counters()).toMatchObject({ reserve_full: 1, buffer_full: 0 });
  });

  test("outside a page in flight, a full live buffer discards the waiting frames, each counted, and the mailbox is read again from its head", () => {
    const { roles, receive } = holding(10, TWO_FRAMES);
    roles.pause();
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual([]);
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual([]);
    expect(said(receive(roleFrame(roleCopyHeaders(40n), 50n)))).toEqual([
      "drop buffer_full",
      "drop buffer_full",
      "drop buffer_full",
    ]);
    expect(roles.counters().buffer_full).toBe(3);
    expect(said(roles.resume())).toEqual(["read after 10"]);
  });

  test("with no identity held the read under way ends, and the mailbox is read again once one is", () => {
    const { roles, receive, answer } = holding();
    const first = requestOf(receive(roleFrame(roleCopyHeaders(20n), 30n)));
    roles.pause();
    expect(roles.reading(first.request)).toBe(false);
    const expired: FrameGap = { form: "scalar", kind: "expired", covered_seq: 20n };
    expect(said(answer(first, [expired], 30n, 1))).toEqual([]);
    expect(said(roles.resume())).toEqual(["read after 10"]);
  });

  test("role frames that frame acceptance's full live buffer discards while no identity is held are read once one is: the mailbox is read on from its head past the last of them", () => {
    const { roles, acceptance, act, receive } = holding();
    acceptance.disconnected();
    roles.pause();
    for (let frames = 0; frames < 64; frames += 1) {
      expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual([]);
    }
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual([]);
    expect(acceptance.counters().buffer_full).toBe(65);
    expect(roles.counters().buffer_full).toBe(0);
    acceptance.connected();
    acceptance.tailSent(TAIL_1);
    expect(said(act(acceptance.tailAnswered(TAIL_1, tail(IDENTITY_I))))).toEqual([]);
    expect(said(roles.resume())).toEqual(["read after 10"]);
  });
});

describe("a claim's pair and the stream's identity", () => {
  test("a replaced stream forgets a recorded descriptor's interval, owes a read from the new identity's first copy and starts again from it", () => {
    const { acceptance, act, receive } = holding();
    const descriptor = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(receive(descriptor))).toEqual(["gap retention (10, 35]"]);
    const lost = roleFrame(roleGapHeaders(0n, { kind: "lost" }), 31n, { identity: IDENTITY_N });
    expect(said(receive(lost))).toEqual([]);
    acceptance.tailSent(TAIL_1);
    expect(said(act(acceptance.tailAnswered(TAIL_1, tail(IDENTITY_N))))).toEqual([
      "read after 0",
      "gap lost 31",
    ]);
    const copy = roleFrame(roleCopyHeaders(31n, { identity: IDENTITY_N }), 32n, {
      identity: IDENTITY_N,
    });
    expect(said(receive(copy))).toEqual(["deliver 32"]);
  });

  test("a replaced stream voids the old identity's committed position and expiry floor: a copy at a sequence they passed reaches the host, and a later success raises the position from the new identity's own", () => {
    const { roles, acceptance, act, receive } = holding(40, { floor: 45 });
    const [hold] = roles.holdsOf(ROLE);
    if (hold === undefined) throw new Error("no held mailbox");
    const reused = roleFrame(roleCopyHeaders(0n, { identity: IDENTITY_N }), 31n, {
      identity: IDENTITY_N,
    });
    expect(said(receive(reused))).toEqual([]);
    acceptance.tailSent(TAIL_1);
    expect(said(act(acceptance.tailAnswered(TAIL_1, tail(IDENTITY_N))))).toEqual([
      "read after 0",
      "deliver 31",
    ]);
    expect(said(roles.committed(hold, 31n))).toEqual([]);
    const next = roleFrame(roleCopyHeaders(31n, { identity: IDENTITY_N }), 32n, {
      identity: IDENTITY_N,
    });
    expect(said(receive(next))).toEqual(["deliver 32"]);
  });

  test("a claim at a newer pair replaces the earlier pair's work, one at an older pair changes nothing, and a release lets the mailbox go", () => {
    const { roles, receive, answer } = holding(20);
    const old = requestOf(receive(roleFrame(roleCopyHeaders(30n), 40n)));
    const [oldHold] = roles.holdsOf(ROLE);
    if (oldHold === undefined) throw new Error("no held mailbox");
    expect(said(roles.hold({ role: ROLE, claim: claim(20, 0, 3) }))).toEqual([
      "drop new_pair",
      "read after 20",
    ]);
    const lost30: FrameGap = { form: "scalar", kind: "lost", covered_seq: 30n };
    expect(said(answer(old, [lost30], 40n))).toEqual([]);
    expect(said(roles.committed(oldHold, 100n))).toEqual([]);
    expect(said(roles.hold({ role: ROLE, claim: claim(100, 0, 2) }))).toEqual(["drop older_claim"]);
    const replay = catchupFrame(roleCopyHeaders(20n), 30n, 20n, {
      mailbox: ROLE_MAILBOX,
      requestId: old.request,
    });
    expect(said(receive(replay))).toEqual(["drop stale_read"]);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["drop other_pair"]);
    const newer = roleFrame(roleCopyHeaders(20n), 30n).map(
      ([name, value]) => [name, name === FRAME_REQUEST_HEADER ? `${SID}.1.3` : value] as const
    );
    expect(said(receive(newer))).toEqual(["deliver 30"]);
    expect(said(roles.release(ROLE))).toEqual([]);
    expect(roles.holds(ROLE_MAILBOX)).toBe(false);
  });
});
