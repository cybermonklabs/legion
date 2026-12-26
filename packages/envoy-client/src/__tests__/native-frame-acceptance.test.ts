import { expect } from "bun:test";
import {
  type CatchupFramesResult,
  contextId,
  FANOUT_COPY_TTL,
  FRAME_REFUSAL_REASONS,
  headerBlockBytes,
  type InheritedReadAnswer,
  NATS_LAST_SEQUENCE_HEADER,
  NATS_TTL_HEADER,
  type NativeHeaders,
  SESSION_CONTEXTS_HEADER,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { NOTIFICATIONS_STREAM } from "../../test/native/cluster";
import {
  activate,
  CTX,
  catchupFrame,
  IDENTITY_I,
  IDENTITY_N,
  IDENTITY_Y,
  LIVE_SUBJECT,
  live,
  OTHER_MAILBOX,
  OTHER_SID,
  OWN_MAILBOX,
  REGISTRATION,
  REGISTRATION_STREAM,
  REQUEST_A,
  REQUEST_B,
  ROLE_MAILBOX,
  registrationMarkerHeaders,
  replayFrame,
  republished,
  roleCopyHeaders,
  roleFrame,
  roleGapHeaders,
  SIBLING_MAILBOX,
  SID,
  sessionCopyHeaders,
  TAIL_0,
  TAIL_1,
  tail,
} from "../../test/native/frame-builders";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import {
  FRAME_DROP_REASONS,
  FrameAcceptance,
  type FrameAcceptanceInput,
  type FrameDecision,
  type FrameDropReason,
} from "../native/frame-acceptance";

// The frame-acceptance rule at the unit level, each case driven through the state machine alone
// with frames the contracts' builders made: which live messages are frames of a readable mailbox,
// the mailbox stream's identity a frame is taken under, a held role's frames, catch-up chains and
// the live buffer. Each row reads the decisions in order, as the session acts on them.

const TAIL_2 = "9".repeat(32);

function machine(input: Partial<FrameAcceptanceInput> = {}): FrameAcceptance {
  return new FrameAcceptance({
    session: SID,
    context: CTX,
    position: { mailboxStreamId: IDENTITY_I, seq: 10n },
    bound: { frames: 64, bytes: 1 << 20 },
    heldRole: () => false,
    ...input,
  });
}

/** A context that holds the role of ROLE_MAILBOX. */
const HOLDS_ROLE = { heldRole: (mailbox: string) => mailbox === ROLE_MAILBOX };

function answer(lastFrameSeq: number): CatchupFramesResult {
  return { ...tail(IDENTITY_I), last_frame_seq: lastFrameSeq, gap: null, bound_ended: false };
}

/** A machine whose subscription is confirmed, which holds `identity` from a tail answer, and
 *  which reached its activation point at the own mailbox's position 10. */
function holding(
  input: Partial<FrameAcceptanceInput> = {},
  identity = IDENTITY_I
): FrameAcceptance {
  const m = machine(input);
  m.connected();
  m.tailSent(TAIL_0);
  m.tailAnswered(TAIL_0, tail(identity));
  activate(m, 10n, identity);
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
      case "role":
        return `role ${decision.frame.frame.kind} ${decision.frame.frame.sequence}`;
      case "drop":
        return `drop ${decision.reason}${decision.header === undefined ? "" : ` ${decision.header}`}`;
      case "stream_replaced":
        return `stream_replaced ${NAMES[decision.previous]}->${NAMES[decision.current]}`;
      case "read_gap":
        return `read_gap ${NAMES[decision.mailbox] ?? decision.mailbox} after ${decision.after}`;
      case "catchup_chain_break":
        return `catchup_chain_break ${decision.cause}`;
      case "inherited_end":
        return `inherited_end ${decision.cause}`;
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
      stream: NOTIFICATIONS_STREAM,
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
      [NATS_TTL_HEADER, FANOUT_COPY_TTL],
    ];
    expect(said(m.receive(live(withTtl)))).toEqual(["drop forbidden_header Nats-TTL"]);
    expect(counted(m)).toEqual({ forbidden_header: 1 });
    expect(said(m.receive(live(catchupFrame(sessionCopyHeaders(11n), 11n, 10n))))).toEqual([
      "deliver catchup 11",
    ]);
  });

  test("catch-up and role frames with every contract header are taken; each frame missing one header is dropped and counted", () => {
    const cases: {
      name: string;
      frame: NativeHeaders;
      input: Partial<FrameAcceptanceInput>;
      ready: (m: FrameAcceptance) => void;
      taken: string;
    }[] = [
      {
        name: "catchup",
        frame: catchupFrame(sessionCopyHeaders(11n), 11n, 10n),
        input: {},
        ready: (m) => m.catchupSent(REQUEST_A, 10n),
        taken: "deliver catchup 11",
      },
      {
        name: "role",
        frame: roleFrame(roleCopyHeaders(10n), 11n),
        input: HOLDS_ROLE,
        ready: () => {},
        taken: "role role 11",
      },
    ];
    for (const { name, frame, input, ready, taken } of cases) {
      const whole = holding(input);
      ready(whole);
      expect({ name, said: said(whole.receive(live(frame))) }).toEqual({ name, said: [taken] });
      frame.forEach(([header], at) => {
        // The contracts take a session copy that names no session contexts (`readItem`), so
        // that header is the one whose absence is no refusal.
        if (header === SESSION_CONTEXTS_HEADER) return;
        const m = holding(input);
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

  test("frames of the own, a same-session, a covered predecessor's and a held role's mailbox are taken; any other mailbox is dropped and counted", () => {
    const held = new Set<string>();
    const m = holding({ heldRole: (mailbox) => held.has(mailbox) });
    m.catchupSent(REQUEST_A, 0n);
    const of = (mailbox: string, seq: bigint, last: bigint, requestId = REQUEST_A) =>
      live(catchupFrame(sessionCopyHeaders(seq, { mailbox }), seq, last, { mailbox, requestId }));
    expect(said(m.receive(of(OWN_MAILBOX, 11n, 0n)))).toEqual(["deliver catchup 11"]);
    expect(said(m.receive(of(SIBLING_MAILBOX, 12n, 11n)))).toEqual(["deliver catchup 12"]);
    expect(said(m.receive(of(OTHER_MAILBOX, 13n, 12n)))).toEqual([
      "drop unreadable_mailbox Nats-Subject",
    ]);
    m.catchupAnswered(REQUEST_A, answer(12));
    m.inheritedSent(REQUEST_B);
    expect(said(m.receive(of(OTHER_MAILBOX, 13n, 0n, REQUEST_B)))).toEqual(["buffer"]);
    expect(said(m.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 13n]])))).toEqual([
      "deliver catchup 13",
      "inherited_end complete",
    ]);
    const role = live(roleFrame(roleCopyHeaders(10n), 14n));
    expect(said(m.receive(role))).toEqual(["drop unreadable_mailbox Nats-Subject"]);
    held.add(ROLE_MAILBOX);
    expect(said(m.receive(role))).toEqual(["role role 14"]);
    expect(counted(m)).toEqual({ unreadable_mailbox: 2 });
  });

  // No live frame carries predecessor mail: a predecessor's mailbox is read only through a
  // catch-up frame of the context's pending inherited read.
  test("a predecessor's mailbox is taken only in a catch-up frame of the pending inherited read: its republished frame, its catch-up frame of no pending read, of the context's own read or of another request, and its replay frame are dropped and counted", () => {
    const m = holding();
    const stored = (seq: bigint) => sessionCopyHeaders(seq, { mailbox: OTHER_MAILBOX });
    const fromP = (seq: bigint, requestId: string, last = 0n) =>
      live(catchupFrame(stored(seq), seq, last, { mailbox: OTHER_MAILBOX, requestId }));
    const unreadable = ["drop unreadable_mailbox Nats-Subject"];
    // The same copy as a live frame on the context's live subject.
    expect(
      said(m.receive(live(republished(stored(13n), 13n, 12n, { mailbox: OTHER_MAILBOX }))))
    ).toEqual(unreadable);
    // A catch-up frame from P's mailbox outside a pending request, one of the context's own read,
    // and one of a request that is not the pending inherited read.
    expect(m.pendingCatchup()).toBeUndefined();
    expect(said(m.receive(fromP(13n, REQUEST_A)))).toEqual(unreadable);
    m.catchupSent(REQUEST_A, 10n);
    expect(said(m.receive(fromP(13n, REQUEST_A, 10n)))).toEqual(unreadable);
    m.catchupAnswered(REQUEST_A, answer(10));
    m.inheritedSent(REQUEST_B);
    expect(said(m.receive(fromP(13n, REQUEST_A)))).toEqual(unreadable);
    // The operator's replay frame is a catch-up frame of no request of the context's.
    expect(
      said(m.receive(live(replayFrame(stored(13n), 13n, 12n, { mailbox: OTHER_MAILBOX }))))
    ).toEqual(unreadable);
    expect(counted(m)).toEqual({ unreadable_mailbox: 5 });
    expect(said(m.receive(fromP(13n, REQUEST_B)))).toEqual(["buffer"]);
    expect(said(m.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 13n]])))).toEqual([
      "deliver catchup 13",
      "inherited_end complete",
    ]);
  });
});

/** A third and a fourth session, whose mailboxes a predecessor's chain may name. */
const THIRD_SID = "sess-native-c";
const THIRD_MAILBOX = sessionMailboxSubject(
  THIRD_SID,
  contextId(THIRD_SID, "session", false, ["INFRA"])
);
const FOURTH_SID = "sess-native-d";
const FOURTH_MAILBOX = sessionMailboxSubject(
  FOURTH_SID,
  contextId(FOURTH_SID, "session", false, [])
);

/** The answer of inherited read REQUEST_B, covering each predecessor through its last sequence. */
function covering(covered: readonly (readonly [string, bigint])[]): InheritedReadAnswer {
  return {
    request: REQUEST_B,
    covered: covered.map(([session, last_seq]) => ({ session, last_seq })),
    next: null,
  };
}

/** A catch-up frame of inherited read REQUEST_B: the copy at `seq` of `mailbox`, after `last`. */
function inherited(mailbox: string, seq: bigint, last: bigint) {
  return live(
    catchupFrame(sessionCopyHeaders(seq, { mailbox }), seq, last, { mailbox, requestId: REQUEST_B })
  );
}

describe("an inherited read", () => {
  test("its frames wait for its answer, which decides them by the predecessors it covered: covered predecessors' copies go in the chain's order, a copy of a predecessor it did not cover is dropped and counted, the read ends complete, and no release position moves", () => {
    const m = holding();
    m.inheritedSent(REQUEST_B);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 13n, 0n)))).toEqual(["buffer"]);
    expect(said(m.receive(inherited(FOURTH_MAILBOX, 14n, 13n)))).toEqual(["buffer"]);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 15n, 14n)))).toEqual(["buffer"]);
    expect(said(m.receive(inherited(THIRD_MAILBOX, 16n, 15n)))).toEqual(["buffer"]);
    expect(
      said(
        m.inheritedAnswered(
          REQUEST_B,
          covering([
            [OTHER_SID, 15n],
            [FOURTH_SID, 14n],
          ])
        )
      )
    ).toEqual([
      "deliver catchup 13",
      "deliver catchup 14",
      "deliver catchup 15",
      "drop unreadable_mailbox Nats-Subject",
      "inherited_end complete",
    ]);
    expect(counted(m)).toEqual({ unreadable_mailbox: 1 });
    // The own mailbox's release position is still 10.
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
  });

  test("a break in its chain or a copy past the last sequence its answer names for that predecessor ends it as a break; a covered predecessor whose last frame never came ends it short", () => {
    const broken = holding();
    broken.inheritedSent(REQUEST_B);
    broken.receive(inherited(OTHER_MAILBOX, 13n, 0n));
    broken.receive(inherited(OTHER_MAILBOX, 15n, 14n));
    expect(said(broken.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 15n]])))).toEqual([
      "deliver catchup 13",
      "drop broken_chain",
      "inherited_end break",
    ]);
    const past = holding();
    past.inheritedSent(REQUEST_B);
    past.receive(inherited(OTHER_MAILBOX, 13n, 0n));
    past.receive(inherited(OTHER_MAILBOX, 15n, 13n));
    expect(said(past.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 13n]])))).toEqual([
      "deliver catchup 13",
      "drop broken_chain",
      "inherited_end break",
    ]);
    const short = holding();
    short.inheritedSent(REQUEST_B);
    short.receive(inherited(OTHER_MAILBOX, 13n, 0n));
    expect(said(short.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 15n]])))).toEqual([
      "deliver catchup 13",
      "inherited_end missing_last_frame",
    ]);
  });

  test("a page larger than the live buffer keeps the prefix the buffer holds, drops the rest as buffer_full and ends truncated", () => {
    const m = holding({ bound: { frames: 2, bytes: 1 << 20 } });
    m.inheritedSent(REQUEST_B);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 13n, 0n)))).toEqual(["buffer"]);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 14n, 13n)))).toEqual(["buffer"]);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 15n, 14n)))).toEqual(["drop buffer_full"]);
    expect(said(m.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 15n]])))).toEqual([
      "deliver catchup 13",
      "deliver catchup 14",
      "inherited_end truncated",
    ]);
  });

  test("an answer to another request or a second answer is stale, and a read that ends with no answer drops its frames", () => {
    const m = holding();
    m.inheritedSent(REQUEST_B);
    expect(said(m.inheritedAnswered(REQUEST_A, { ...covering([]), request: REQUEST_A }))).toEqual([
      "drop stale_answer",
    ]);
    expect(said(m.receive(inherited(OTHER_MAILBOX, 13n, 0n)))).toEqual(["buffer"]);
    expect(said(m.inheritedLost(REQUEST_B))).toEqual(["drop unreadable_mailbox Nats-Subject"]);
    m.inheritedSent(REQUEST_B);
    expect(said(m.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 0n]])))).toEqual([
      "inherited_end complete",
    ]);
    expect(said(m.inheritedAnswered(REQUEST_B, covering([[OTHER_SID, 0n]])))).toEqual([
      "drop stale_answer",
    ]);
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
    // The answer decides each of them, none by its sequence: the context has not reached its
    // activation point, so each only starts the merged read.
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_I)))).toEqual([
      "drop before_activation",
      "merged_read",
      "drop before_activation",
      "merged_read",
      "drop before_activation",
      "merged_read",
      "drop before_activation",
      "merged_read",
    ]);
    expect(m.heldIdentity()).toBe(IDENTITY_I);
    expect(counted(m)).toEqual({ stale_answer: 1, before_activation: 4 });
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
    // The replaced stream starts the merged view again: no live frame's sequence is read.
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "drop before_activation",
      "merged_read",
      "drop before_activation",
      "merged_read",
    ]);
    expect(m.activated()).toBe(false);
    // The session reads the view again from its oldest retained copy.
    m.catchupSent(REQUEST_A, 0n);
    const catchup = (headers: NativeHeaders, seq: bigint, last: bigint) =>
      live(catchupFrame(headers, seq, last, { identity: IDENTITY_N }));
    const copy = (seq: bigint) => sessionCopyHeaders(seq, { identity: IDENTITY_N });
    expect(said(m.receive(catchup(copy(5n), 5n, 0n)))).toEqual(["deliver catchup 5"]);
    expect(said(m.receive(catchup(copy(11n), 11n, 5n)))).toEqual(["deliver catchup 11"]);
    // With no restore boundary named, the marker of the registration in force activates it.
    const marker = registrationMarkerHeaders(1n, IDENTITY_N);
    expect(said(m.receive(catchup(marker, 12n, 11n)))).toEqual(["deliver catchup 12"]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(12)))).toEqual([]);
    expect(m.activated()).toBe(true);
    expect(counted(m)).toEqual({ before_activation: 2 });
  });

  test("only the marker of the registration in force activates the context: both registration_seq and registration_stream must match", () => {
    const m = machine();
    m.connected();
    m.tailSent(TAIL_0);
    m.tailAnswered(TAIL_0, tail(IDENTITY_I));
    m.registered({ registration_seq: 2, registration_stream: REGISTRATION_STREAM }, IDENTITY_I);
    m.catchupSent(REQUEST_A, 10n);
    const catchup = (headers: NativeHeaders, seq: bigint, last: bigint) =>
      live(catchupFrame(headers, seq, last, { requestId: REQUEST_A }));
    // A registration marker of another pair than the registration in force waits for the
    // session's tail check, and every frame behind it waits until that check is answered.
    const earlier = m.receive(catchup(registrationMarkerHeaders(1n), 11n, 10n));
    expect(said(earlier)).toEqual(["deliver catchup 11"]);
    expect(earlier[0]).toMatchObject({ pairCheck: true });
    expect(m.activated()).toBe(false);
    const foreign = registrationMarkerHeaders(2n, IDENTITY_I, "another-incarnation");
    expect(said(m.receive(catchup(foreign, 12n, 11n)))).toEqual(["buffer"]);
    const behind = m.pairChecked();
    expect(said(behind)).toEqual(["deliver catchup 12"]);
    expect(behind[0]).toMatchObject({ pairCheck: true });
    expect(m.activated()).toBe(false);
    expect(said(m.pairChecked())).toEqual([]);
    expect(said(m.receive(catchup(registrationMarkerHeaders(2n), 13n, 12n)))).toEqual([
      "deliver catchup 13",
    ]);
    expect(said(m.catchupAnswered(REQUEST_A, answer(13)))).toEqual([]);
    expect(m.activated()).toBe(true);
  });

  test("case 3 on first connect: a position recorded under another identity is replaced before its sequence is used", () => {
    const m = machine();
    m.connected();
    expect(said(m.receive(live(own(5n, 4n, IDENTITY_N))))).toEqual(["buffer"]);
    m.tailSent(TAIL_0);
    expect(said(m.tailAnswered(TAIL_0, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "drop before_activation",
      "merged_read",
    ]);
  });

  test("a start whose tail answer names the pair its record activated takes own live copies on from the record's mailbox_seq: one at or below it is a repeat, and the next is delivered with no gap read", () => {
    const m = machine({
      position: { mailboxStreamId: IDENTITY_I, seq: 10n, activated: REGISTRATION },
    });
    m.registered(REGISTRATION, IDENTITY_I, 10n);
    m.connected();
    m.tailSent(TAIL_0);
    expect(said(m.tailAnswered(TAIL_0, tail(IDENTITY_I)))).toEqual([]);
    expect(m.activated()).toBe(true);
    expect(said(m.receive(live(own(10n, 9n))))).toEqual(["drop repeat"]);
    expect(said(m.receive(live(own(11n, 10n))))).toEqual(["deliver republished 11"]);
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

describe("a held role's frames", () => {
  test("go to the role adapter in arrival order once the identity is held, and no sequence of theirs is read here", () => {
    const m = machine(HOLDS_ROLE);
    m.connected();
    m.tailSent(TAIL_0);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(20n), 30n))))).toEqual(["buffer"]);
    expect(said(m.tailAnswered(TAIL_0, tail(IDENTITY_I)))).toEqual(["role role 30"]);
    expect(said(m.receive(live(roleFrame(roleCopyHeaders(10n), 20n))))).toEqual(["role role 20"]);
    const gap = roleFrame(roleGapHeaders(5n, { kind: "expired", covered: 6n }), 6n);
    expect(said(m.receive(live(gap)))).toEqual(["role role 6"]);
    expect(counted(m)).toEqual({});
  });

  test("of a replaced stream's new identity wait for the tail answer and go to the role adapter after the stream_replaced decision", () => {
    const m = holding(HOLDS_ROLE);
    const lost = roleFrame(roleGapHeaders(30n, { kind: "lost" }), 31n, { identity: IDENTITY_N });
    expect(said(m.receive(live(lost)))).toEqual(["buffer", "start_tail_read"]);
    m.tailSent(TAIL_1);
    expect(said(m.tailAnswered(TAIL_1, tail(IDENTITY_N)))).toEqual([
      "stream_replaced I->N",
      "role role 31",
    ]);
  });

  test("of an ordered role read cross the live decoder and identity gate before the role adapter checks their request and chain", () => {
    const held = new Set([ROLE_MAILBOX]);
    const m = holding({ heldRole: (mailbox) => held.has(mailbox) });
    const frame = catchupFrame(roleCopyHeaders(10n), 11n, 10n, {
      mailbox: ROLE_MAILBOX,
      requestId: REQUEST_A,
    });
    expect(said(m.receive(live(frame)))).toEqual(["role catchup 11"]);
    const other = catchupFrame(roleCopyHeaders(10n, { identity: IDENTITY_N }), 11n, 10n, {
      mailbox: ROLE_MAILBOX,
      identity: IDENTITY_N,
      requestId: REQUEST_A,
    });
    expect(said(m.receive(live(other)))).toEqual(["buffer", "start_tail_read"]);
    m.tailSent(TAIL_1);
    m.tailAnswered(TAIL_1, tail(IDENTITY_I));
    m.receive(live(frame.filter(([name]) => name !== NATS_LAST_SEQUENCE_HEADER)));
    held.clear();
    m.receive(live(frame));
    expect(counted(m)).toEqual({ unreadable_mailbox: 1, other_identity: 1, missing_header: 1 });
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
});
