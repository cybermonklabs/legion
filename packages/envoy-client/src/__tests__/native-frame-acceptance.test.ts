import { describe, expect, test } from "bun:test";
import {
  type CatchupFramesResult,
  type CatchupTailResult,
  FANOUT_COPY_TTL,
  FRAME_REFUSAL_REASONS,
  headerBlockBytes,
  NATS_TTL_HEADER,
  type NativeHeaders,
  SESSION_CONTEXTS_HEADER,
} from "@legion/contracts";
import {
  CTX,
  catchupFrame,
  envelope,
  IDENTITY_I,
  IDENTITY_N,
  IDENTITY_Y,
  LIVE_SUBJECT,
  live,
  OTHER_CTX,
  OTHER_MAILBOX,
  OTHER_SID,
  OWN_MAILBOX,
  REQUEST_A,
  REQUEST_B,
  ROLE,
  ROLE_MAILBOX,
  ROLE_PROJECT,
  replayFrame,
  republished,
  roleCopyHeaders,
  roleFrame,
  roleGapHeaders,
  SIBLING_MAILBOX,
  SID,
  sessionCopyHeaders,
} from "../../test/native/frame-builders";
import {
  FRAME_DROP_REASONS,
  FrameAcceptance,
  type FrameAcceptanceInput,
  type FrameDecision,
  type FrameDropReason,
} from "../native/frame-acceptance";

// The unit cases of the frame-acceptance rule: libs-v-frame-identity's six cases and the frame
// cases of libs-v-protocol, each driven through the state machine alone, with frames the
// contracts' builders made. Each row reads the decisions in order, as the session acts on them.

const TAIL_0 = "d".repeat(32);
const TAIL_1 = "e".repeat(32);
const TAIL_2 = "9".repeat(32);

function machine(input: Partial<FrameAcceptanceInput> = {}): FrameAcceptance {
  return new FrameAcceptance({
    session: SID,
    context: CTX,
    position: { mailboxStreamId: IDENTITY_I, seq: 10n },
    bound: { frames: 64, bytes: 1 << 20 },
    ...input,
  });
}

function tail(identity: string): CatchupTailResult {
  return { mailbox_stream_id: identity, tail_seq: 100, tail_at: "2026-12-12T00:00:00Z" };
}

function answer(lastFrameSeq: number): CatchupFramesResult {
  return { ...tail(IDENTITY_I), last_frame_seq: lastFrameSeq, gap: null, bound_ended: false };
}

/** A machine whose subscription is confirmed and which holds `identity` from a tail answer. */
function holding(
  input: Partial<FrameAcceptanceInput> = {},
  identity = IDENTITY_I
): FrameAcceptance {
  const m = machine(input);
  m.connected();
  m.tailSent(TAIL_0);
  m.tailAnswered(TAIL_0, tail(identity));
  return m;
}

const NAMES: Record<string, string> = {
  [IDENTITY_I]: "I",
  [IDENTITY_N]: "N",
  [IDENTITY_Y]: "Y",
  [OWN_MAILBOX]: "own",
  [ROLE_MAILBOX]: "role",
};

/** The decisions as a row compares them: each delivery by its frame kind, item and sequence. */
function said(decisions: readonly FrameDecision[]): string[] {
  return decisions.map((decision) => {
    switch (decision.type) {
      case "deliver": {
        const { frame, replay } = decision.frame;
        const item =
          frame.item.type === "gap" ? ` gap ${frame.item.gap.form ?? frame.item.gap.kind}` : "";
        return `deliver ${frame.kind}${item} ${frame.sequence}${replay ? " replay" : ""}`;
      }
      case "drop":
        return `drop ${decision.reason}${decision.header === undefined ? "" : ` ${decision.header}`}`;
      case "stream_replaced":
        return `stream_replaced ${NAMES[decision.previous]}->${NAMES[decision.current]}`;
      case "read_gap":
        return `read_gap ${NAMES[decision.mailbox] ?? decision.mailbox} after ${decision.after}`;
      case "catchup_chain_break":
        return `catchup_chain_break ${decision.cause}`;
      default:
        return decision.type;
    }
  });
}

/** The counters that are not zero. */
function counted(m: FrameAcceptance): Partial<Record<FrameDropReason, number>> {
  return Object.fromEntries(Object.entries(m.counters()).filter(([, n]) => n > 0));
}

/** A session copy of the own mailbox at `seq` after `last`, republished under `identity`. */
function own(seq: bigint, last: bigint, identity = IDENTITY_I): NativeHeaders {
  return republished(sessionCopyHeaders(seq, { identity }), seq, last);
}

describe("a live message that is no frame of a readable mailbox", () => {
  test("a header-less PubAck, a message with a reply and one on another subject are dropped and counted", () => {
    const m = holding();
    const pubAck = new TextEncoder().encode('{"stream":"ENVOY_MAILBOXES","seq":11}');
    expect(said(m.receive(live(undefined, pubAck)))).toEqual(["drop not_a_frame"]);
    expect(said(m.receive({ ...live(own(11n, 10n)), reply: "_INBOX_envoy.session.x" }))).toEqual([
      "drop reply_subject",
    ]);
    expect(said(m.receive({ ...live(own(11n, 10n)), subject: `${LIVE_SUBJECT}.extra` }))).toEqual([
      "drop wrong_subject",
    ]);
    expect(counted(m)).toEqual({ not_a_frame: 1, reply_subject: 1, wrong_subject: 1 });
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
  });

  test("the genuine republish with Nats-TTL: 72h is taken; the same frame naming ENVOY_NOTIFICATIONS is dropped as the wrong stream", () => {
    const m = holding();
    const genuine = own(11n, 10n);
    expect(genuine).toContainEqual([NATS_TTL_HEADER, FANOUT_COPY_TTL]);
    expect(said(m.receive(live(genuine)))).toEqual(["deliver republished 11"]);
    const wrongStream = republished(sessionCopyHeaders(12n), 12n, 11n, {
      stream: "ENVOY_NOTIFICATIONS",
    });
    expect(said(m.receive(live(wrongStream)))).toEqual(["drop wrong_stream Nats-Stream"]);
    expect(counted(m)).toEqual({ wrong_stream: 1 });
    expect(said(m.receive(live(own(12n, 11n))))).toEqual(["deliver republished 12"]);
  });

  test("a service frame carrying Nats-TTL is dropped and counted", () => {
    const m = holding();
    m.catchupSent(REQUEST_A, 10n);
    const withTtl: NativeHeaders = [
      ...catchupFrame(sessionCopyHeaders(11n), 11n, 10n),
      [NATS_TTL_HEADER, "72h"],
    ];
    expect(said(m.receive(live(withTtl)))).toEqual(["drop forbidden_header Nats-TTL"]);
    expect(counted(m)).toEqual({ forbidden_header: 1 });
    expect(said(m.receive(live(catchupFrame(sessionCopyHeaders(11n), 11n, 10n))))).toEqual([
      "deliver catchup 11",
    ]);
  });

  test("catch-up and role frames with every contract header are taken; each frame missing one header is dropped and counted", () => {
    const cases: { name: string; frame: NativeHeaders; ready: (m: FrameAcceptance) => void }[] = [
      {
        name: "catchup",
        frame: catchupFrame(sessionCopyHeaders(11n), 11n, 10n),
        ready: (m) => m.catchupSent(REQUEST_A, 10n),
      },
      {
        name: "role",
        frame: roleFrame(roleCopyHeaders(10n), 11n),
        ready: (m) => m.holdRole(ROLE_PROJECT, ROLE, 10n),
      },
    ];
    for (const { name, frame, ready } of cases) {
      const whole = holding();
      ready(whole);
      expect(said(whole.receive(live(frame)))).toEqual([`deliver ${name} 11`]);
      frame.forEach(([header], at) => {
        // The contracts take a session copy that names no session contexts (`readItem`), so
        // that header is the one whose absence is no refusal.
        if (header === SESSION_CONTEXTS_HEADER) return;
        const m = holding();
        ready(m);
        const decisions = m.receive(live(frame.filter((_, i) => i !== at)));
        expect({ header, decisions: decisions.map((d) => d.type) }).toEqual({
          header,
          decisions: ["drop"],
        });
        const drop = decisions[0] as Extract<FrameDecision, { type: "drop" }>;
        expect(FRAME_REFUSAL_REASONS as readonly string[]).toContain(drop.reason);
        expect(Object.values(m.counters()).reduce((a, b) => a + b, 0)).toBe(1);
      });
    }
  });

  test("frames of the own, a same-session, a listed predecessor's and a held role's mailbox are taken; any other mailbox is dropped and counted", () => {
    const m = holding();
    m.catchupSent(REQUEST_A, 0n);
    const of = (mailbox: string, seq: bigint, last: bigint) =>
      live(catchupFrame(sessionCopyHeaders(seq, { mailbox }), seq, last, { mailbox }));
    expect(said(m.receive(of(OWN_MAILBOX, 11n, 0n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.receive(of(SIBLING_MAILBOX, 12n, 11n)))).toEqual(["deliver catchup 12"]);
    expect(said(m.receive(of(OTHER_MAILBOX, 13n, 12n)))).toEqual([
      "drop unreadable_mailbox Nats-Subject",
    ]);
    m.setPredecessorMailboxes([{ session: OTHER_SID, context: OTHER_CTX }]);
    expect(said(m.receive(of(OTHER_MAILBOX, 13n, 12n)))).toEqual(["deliver catchup 13"]);
    const role = live(roleFrame(roleCopyHeaders(10n), 14n));
    expect(said(m.receive(role))).toEqual(["drop unreadable_mailbox Nats-Subject"]);
    m.holdRole(ROLE_PROJECT, ROLE, 10n);
    expect(said(m.receive(role))).toEqual(["deliver role 14"]);
    expect(counted(m)).toEqual({ unreadable_mailbox: 2 });
  });
});

describe("the mailbox stream's identity", () => {
  test("case 1: before a tail answer to a request sent after the subscription was confirmed, no frame is dropped by sequence, taken by predecessor or delivered, and a delayed answer starts no second read", () => {
    const m = machine();
    // Before the subscription is confirmed, and a request sent then decides nothing.
    expect(said(m.receive(live(own(5n, 4n))))).toEqual(["buffer"]);
    m.tailSent(TAIL_0);
    expect(said(m.tailAnswered(TAIL_0, tail(IDENTITY_I)))).toEqual(["drop stale_answer"]);
    expect(said(m.connected())).toEqual(["start_tail_read"]);
    m.tailSent(TAIL_1);
    // The answer is late: frames arrive meanwhile and only wait.
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(12n, 11n))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(10n, 9n))))).toEqual(["buffer"]);
    expect(m.heldIdentity()).toBeUndefined();
    expect(counted(m)).toEqual({ stale_answer: 1 });
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_I)))).toEqual([
      "drop repeat",
      "deliver republished 11",
      "deliver republished 12",
      "drop repeat",
    ]);
    expect(m.heldIdentity()).toBe(IDENTITY_I);
  });

  test("case 2: on a reconnect the identity is held again only from a new tail answer, and frames wait for it", () => {
    const m = holding();
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
    expect(said(m.connected())).toEqual(["start_tail_read"]);
    expect(said(m.receive(live(own(13n, 12n))))).toEqual(["buffer"]);
    m.tailSent(TAIL_1);
    expect(said(m.receive(live(own(12n, 11n))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["buffer"]);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_I)))).toEqual([
      "deliver republished 12",
      "drop repeat",
      "deliver republished 13",
    ]);
  });

  test("case 3: a new identity takes the stream_replaced path before any sequence is used, and a reused sequence below the old position reaches the host before the later copy", () => {
    const m = holding();
    // Under the new identity N: a copy at a reused sequence below the old position 10, then a
    // copy whose predecessor equals the old position.
    expect(said(m.receive(live(own(5n, 4n, IDENTITY_N))))).toEqual(["buffer", "start_tail_read"]);
    expect(said(m.receive(live(own(11n, 10n, IDENTITY_N))))).toEqual(["buffer"]);
    m.tailSent(TAIL_1);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "read_gap own after 0",
    ]);
    // The session reads the own mailbox again from its oldest retained copy.
    m.catchupSent(REQUEST_A, 0n);
    const catchup = (seq: bigint, last: bigint) =>
      live(
        catchupFrame(sessionCopyHeaders(seq, { identity: IDENTITY_N }), seq, last, {
          identity: IDENTITY_N,
        })
      );
    expect(said(m.receive(catchup(5n, 0n)))).toEqual(["deliver catchup 5", "drop repeat"]);
    expect(said(m.receive(catchup(11n, 5n)))).toEqual(["deliver catchup 11", "drop repeat"]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(11)))).toEqual([]);
    expect(counted(m)).toEqual({ repeat: 2 });
  });

  test("case 3 on first connect: a position recorded under another identity is replaced before its sequence is used", () => {
    const m = machine();
    m.connected();
    expect(said(m.receive(live(own(5n, 4n, IDENTITY_N))))).toEqual(["buffer"]);
    m.tailSent(TAIL_0);
    expect(said(m.tailAnswered(TAIL_0, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "read_gap own after 0",
    ]);
  });

  test("case 5: a frame naming an identity not held starts one tail read; the answer confirming the held identity drops it, counted, and the valid frames go on with no second read", () => {
    const m = holding();
    expect(said(m.receive(live(own(11n, 10n, IDENTITY_Y))))).toEqual(["buffer", "start_tail_read"]);
    m.tailSent(TAIL_1);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_I)))).toEqual(["drop other_identity"]);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
    expect(said(m.receive(live(own(12n, 11n))))).toEqual(["deliver republished 12"]);
    expect(counted(m)).toEqual({ other_identity: 1 });
  });

  test("a frame that arrived after the deciding request was sent is decided by a request of its own", () => {
    const m = holding();
    m.connected();
    m.tailSent(TAIL_1);
    expect(said(m.receive(live(own(11n, 10n, IDENTITY_Y))))).toEqual(["buffer"]);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_I)))).toEqual(["start_tail_read"]);
    m.tailSent(TAIL_2);
    expect(said(m.tailAnswered(TAIL_2, tail(IDENTITY_I)))).toEqual(["drop other_identity"]);
    // An answer to a request sent before the one answered last is stale.
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_N)))).toEqual(["drop stale_answer"]);
  });

  test("a tail request that gets no usable answer is forgotten: a frame of an identity not held then starts the next tail read, and an unknown request changes nothing", () => {
    const m = holding();
    expect(said(m.receive(live(own(11n, 10n, IDENTITY_Y))))).toEqual(["buffer", "start_tail_read"]);
    m.tailSent(TAIL_1);
    expect(said(m.tailLost(TAIL_2))).toEqual([]);
    expect(said(m.tailLost(TAIL_1))).toEqual(["start_tail_read"]);
    m.tailSent(TAIL_2);
    expect(said(m.tailAnswered(TAIL_2, tail(IDENTITY_I)))).toEqual(["drop other_identity"]);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
  });
});

describe("stored order", () => {
  test("case 6: role copies 20 and 30 arriving 30 first reach the host 20 first", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 10n);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(20n), 30n))))).toEqual([
      "buffer",
      "read_gap role after 10",
    ]);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(10n), 20n))))).toEqual([
      "deliver role 20",
      "deliver role 30",
    ]);
  });

  test("a role copy at or below the position is dropped as a repeat, and gap evidence at or below it is still reported", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 30n);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(20n), 25n))))).toEqual(["drop repeat"]);
    const gap = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(m.receive(live(gap)))).toEqual(["deliver role gap scalar 25"]);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(30n), 40n))))).toEqual([
      "deliver role 40",
    ]);
  });

  test("a recorded gap marker counts as passed and releases the copy whose predecessor names it", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 20n);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(25n), 30n))))).toEqual([
      "buffer",
      "read_gap role after 20",
    ]);
    const marker = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(m.receive(live(marker)))).toEqual([
      "deliver role gap scalar 25",
      "deliver role 30",
    ]);
  });

  test("a retention descriptor is reported before any copy above its from, and its interval then counts as passed", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 10n);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(35n), 40n))))).toEqual([
      "buffer",
      "read_gap role after 10",
    ]);
    const first = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 30n }),
      30n
    );
    expect(said(m.receive(live(first)))).toEqual([
      "deliver role gap range 30",
      "read_gap role after 30",
    ]);
    const wider = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(m.receive(live(wider)))).toEqual(["deliver role gap range 35", "deliver role 40"]);
  });

  test("a descriptor stored after the interval it covers is reported once its from is passed, and its interval counts as passed", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 10n);
    // The descriptor (10, 30] stored at 31, after the compacted copy 30 it names as its
    // predecessor, and copy 40 after the descriptor.
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(31n), 40n))))).toEqual([
      "buffer",
      "read_gap role after 10",
    ]);
    const descriptor = roleFrame(
      roleGapHeaders(30n, { kind: "retention", from: 10n, through: 30n }),
      31n
    );
    expect(said(m.receive(live(descriptor)))).toEqual([
      "deliver role gap range 31",
      "deliver role 40",
    ]);
  });

  test("a replaced stream voids a recorded descriptor's interval, so a new copy at a lower sequence is no repeat", () => {
    const m = holding();
    m.holdRole(ROLE_PROJECT, ROLE, 10n);
    const descriptor = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(m.receive(live(descriptor)))).toEqual(["deliver role gap range 35"]);
    const lost = roleFrame(roleGapHeaders(30n, { kind: "lost" }), 31n, { identity: IDENTITY_N });
    expect(said(m.receive(live(lost)))).toEqual(["buffer", "start_tail_read"]);
    m.tailSent(TAIL_1);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "read_gap role after 0",
    ]);
    // The session reads the lease again: its committed position under the new identity.
    expect(said(m.holdRole(ROLE_PROJECT, ROLE, 30n))).toEqual(["deliver role gap scalar 31"]);
    const copy = roleFrame(roleCopyHeaders(31n, { identity: IDENTITY_N }), 32n, {
      identity: IDENTITY_N,
    });
    expect(said(m.receive(live(copy)))).toEqual(["deliver role 32"]);
  });
});

describe("catch-up", () => {
  test("a catch-up frame is taken only for the pending attempt and in its chain, and a missing middle frame breaks it", () => {
    const m = holding();
    m.catchupSent(REQUEST_A, 10n);
    const frame = (seq: bigint, last: bigint, requestId = REQUEST_A) =>
      live(catchupFrame(sessionCopyHeaders(seq), seq, last, { requestId }));
    expect(said(m.receive(frame(11n, 10n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.receive(frame(12n, 11n, REQUEST_B)))).toEqual([
      "drop stale_catchup Envoy-Frame-Request",
    ]);
    expect(said(m.receive(frame(13n, 12n)))).toEqual([
      "drop broken_chain",
      "catchup_chain_break break",
    ]);
    expect(said(m.receive(frame(14n, 13n)))).toEqual(["drop stale_catchup Envoy-Frame-Request"]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(14)))).toEqual(["drop stale_answer"]);
    expect(counted(m)).toEqual({ stale_catchup: 2, broken_chain: 1, stale_answer: 1 });
  });

  test("an answer naming a later last frame than the chain reached breaks the attempt; one naming the last frame ends it", () => {
    const m = holding();
    m.catchupSent(REQUEST_A, 10n);
    const frame = (seq: bigint, last: bigint, requestId = REQUEST_A) =>
      live(catchupFrame(sessionCopyHeaders(seq), seq, last, { requestId }));
    expect(said(m.receive(frame(11n, 10n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.receive(frame(12n, 11n)))).toEqual(["deliver catchup 12"]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(13)))).toEqual([
      "catchup_chain_break missing_last_frame",
    ]);
    m.catchupSent(REQUEST_B, 12n);
    expect(said(m.receive(frame(13n, 12n, REQUEST_B)))).toEqual(["deliver catchup 13"]);
    expect(said(m.catchupAnswered(REQUEST_B, answer(13)))).toEqual([]);
    expect(said(m.receive(frame(14n, 13n, REQUEST_B)))).toEqual([
      "drop stale_catchup Envoy-Frame-Request",
    ]);
  });

  test("the pending attempt is named from catchupSent until its chain ends, and no longer after a break", () => {
    const m = holding();
    expect(m.pendingCatchup()).toBeUndefined();
    m.catchupSent(REQUEST_A, 10n);
    expect(m.pendingCatchup()).toBe(REQUEST_A);
    const frame = (seq: bigint, last: bigint, requestId = REQUEST_A) =>
      live(catchupFrame(sessionCopyHeaders(seq), seq, last, { requestId }));
    expect(said(m.receive(frame(11n, 10n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(11)))).toEqual([]);
    expect(m.pendingCatchup()).toBeUndefined();
    m.catchupSent(REQUEST_B, 11n);
    expect(said(m.receive(frame(13n, 12n, REQUEST_B)))).toEqual([
      "drop broken_chain",
      "catchup_chain_break break",
    ]);
    expect(m.pendingCatchup()).toBeUndefined();
  });

  test("catch-up frames release the live frames that waited on them, and a copy delivered twice is dropped as a repeat", () => {
    const m = holding();
    expect(said(m.receive(live(own(13n, 12n))))).toEqual(["buffer", "read_gap own after 10"]);
    m.catchupSent(REQUEST_A, 10n);
    const frame = (seq: bigint, last: bigint) =>
      live(catchupFrame(sessionCopyHeaders(seq), seq, last));
    expect(said(m.receive(frame(11n, 10n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.receive(frame(12n, 11n)))).toEqual([
      "deliver catchup 12",
      "deliver republished 13",
    ]);
    // The repeat names the mailbox its copy was stored on, so the session counts it there.
    expect(m.receive(frame(13n, 12n))).toEqual([
      { type: "drop", reason: "repeat", subject: OWN_MAILBOX },
    ]);
  });

  test("a replay frame is given as a replay and moves no position", () => {
    const m = holding();
    expect(said(m.receive(live(replayFrame(sessionCopyHeaders(5n), 5n, 4n))))).toEqual([
      "deliver catchup 5 replay",
    ]);
    expect(said(m.receive(live(replayFrame(sessionCopyHeaders(20n), 20n, 19n))))).toEqual([
      "deliver catchup 20 replay",
    ]);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
  });
});

describe("the live buffer", () => {
  test("a full buffer discards its volatile copies, each counted, ends the attempt and asks catch-up again from the durable position", () => {
    const m = machine({ bound: { frames: 2, bytes: 1 << 20 } });
    m.connected();
    m.catchupSent(REQUEST_A, 10n);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(12n, 11n))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(13n, 12n))))).toEqual([
      "drop buffer_full",
      "drop buffer_full",
      "drop buffer_full",
      "buffer_overflow",
    ]);
    expect(counted(m)).toEqual({ buffer_full: 3 });
    expect(said(m.receive(live(catchupFrame(sessionCopyHeaders(11n), 11n, 10n))))).toEqual([
      "drop stale_catchup Envoy-Frame-Request",
    ]);
  });

  test("the byte bound counts each frame's header block and payload", () => {
    const frame = own(11n, 10n);
    const m = machine({ bound: { frames: 64, bytes: headerBlockBytes(frame) + 100 } });
    expect(said(m.receive(live(frame, new Uint8Array(100))))).toEqual(["buffer"]);
    expect(said(m.receive(live(own(12n, 11n), new Uint8Array(1_000))))).toEqual([
      "drop buffer_full",
      "drop buffer_full",
      "buffer_overflow",
    ]);
  });

  test("an input it cannot hold is refused", () => {
    expect(() => machine({ bound: { frames: 0, bytes: 1 } })).toThrow(RangeError);
    expect(() => machine({ bound: { frames: 1, bytes: 1.5 } })).toThrow(RangeError);
    expect(() => machine({ position: { mailboxStreamId: "not an id", seq: 1n } })).toThrow(
      TypeError
    );
    expect(() => machine({ position: { mailboxStreamId: IDENTITY_I, seq: -1n } })).toThrow(
      RangeError
    );
    expect(() => machine({ session: "a.b" })).toThrow();
  });
});

test("every drop reason has a counter that starts at zero", () => {
  expect(Object.keys(machine().counters()).sort()).toEqual([...FRAME_DROP_REASONS].sort());
  expect(Object.values(machine().counters()).every((n) => n === 0)).toBe(true);
  expect(envelope(1n).byteLength).toBeGreaterThan(0);
});
