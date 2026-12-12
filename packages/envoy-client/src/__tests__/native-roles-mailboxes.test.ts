import { describe, expect, test } from "bun:test";
import {
  type CatchupTailResult,
  gapDigest,
  gapRangeDigest,
  type NativeHeaders,
} from "@legion/contracts";
import {
  CTX,
  envelope,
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
} from "../../test/native/frame-builders";
import {
  FrameAcceptance,
  type FrameDecision,
  type LiveBufferBound,
} from "../native/frame-acceptance";
import {
  ROLE_DROP_REASONS,
  type RoleCatchupGap,
  type RoleDecision,
  type RoleHold,
  RoleMailboxes,
  type RoleReadToken,
} from "../native/roles";

// The role adapter's rules driven through the frame-acceptance machine and the role adapter
// alone, as the session wires them, with frames the contracts' builders made: the role position
// filter, gap evidence and retention descriptors, the ordered role catch-up read, a replaced stream
// and a hold at a newer pair. Each row reads the role adapter's decisions in order.

const TAIL_0 = "d".repeat(32);
const TAIL_1 = "e".repeat(32);
const HOLD: RoleHold = {
  project: ROLE_PROJECT,
  role: ROLE,
  pair: { holder_generation: 1n, holder_epoch: 1n },
};

function tail(identity: string): CatchupTailResult {
  return { mailbox_stream_id: identity, tail_seq: 100, tail_at: "2026-12-12T00:00:00Z" };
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
      case "read":
        return `read after ${decision.request.after}${decision.delayed ? " delayed" : ""}`;
      default:
        return `read_position ${decision.hold.pair.holder_epoch}${decision.delayed ? " delayed" : ""}`;
    }
  });
}

/** The token of the one decision of `type` among `decisions`. */
function tokenOf(
  decisions: readonly RoleDecision[],
  type: "read" | "read_position"
): RoleReadToken {
  const found = decisions.filter((decision) => decision.type === type);
  expect(found.length).toBe(1);
  return (found[0] as Extract<RoleDecision, { type: "read" | "read_position" }>).token;
}

/** A context holding identity I and HOLD's role, the frame-acceptance machine and the role
 *  adapter wired as the session wires them. */
function holding(position: bigint | undefined, bound?: LiveBufferBound) {
  const roles = new RoleMailboxes({ session: SID, bound: bound ?? { frames: 64, bytes: 1 << 20 } });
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
  const held = roles.hold(HOLD);
  if (position !== undefined) roles.positionRead(tokenOf(held, "read_position"), position);
  /** The role adapter's decisions for one live message, a replaced stream acted on first. */
  const act = (decisions: readonly FrameDecision[]): RoleDecision[] =>
    decisions.flatMap((decision) => {
      if (decision.type === "stream_replaced") return roles.streamReplaced();
      if (decision.type === "role") return roles.receive(decision.frame, decision.bytes);
      return [];
    });
  const receive = (headers: NativeHeaders) => act(acceptance.receive(live(headers)));
  /** An answer of the read under `token` with `items`, its frames through the read's rule. */
  const answer = (
    token: RoleReadToken,
    items: readonly ({ readonly frame: NativeHeaders } | { readonly gap: RoleCatchupGap })[],
    mailboxStreamId = IDENTITY_I
  ) =>
    roles.catchupAnswered(token, {
      mailboxStreamId,
      items: items.map((item) => {
        if ("gap" in item) return { type: "gap" as const, gap: item.gap };
        const frame = acceptance.acceptReadFrame(ROLE_MAILBOX, item.frame, envelope(0n));
        if (frame === undefined) throw new Error("the read's frame was refused");
        return { type: "frame" as const, frame };
      }),
    });
  return { roles, acceptance, act, receive, answer };
}

describe("the role position filter", () => {
  test("a hold decides no frame until its pair's committed position is read, then a copy whose predecessor is passed is delivered", () => {
    const { roles, receive } = holding(undefined);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 11n)))).toEqual([]);
    expect(said(roles.positionLost(1 as RoleReadToken))).toEqual(["read_position 1 delayed"]);
    expect(said(roles.positionRead(2 as RoleReadToken, 10n))).toEqual(["deliver 11"]);
    expect(said(roles.positionRead(2 as RoleReadToken, 10n))).toEqual([]);
  });

  test("case 6: role copies 20 and 30 arriving 30 first reach the host 20 first, and the wait asks one role catch-up read", () => {
    const { receive } = holding(10n);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["read after 10"]);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual([
      "deliver 20",
      "deliver 30",
    ]);
  });

  test("a role copy at or below the position is dropped as a repeat, and gap evidence at or below it is still reported", () => {
    const { roles, receive } = holding(30n);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 25n)))).toEqual(["drop repeat"]);
    const gap = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(receive(gap))).toEqual(["gap expired 20"]);
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual(["deliver 40"]);
    expect(roles.counters().repeat).toBe(1);
  });

  test("a gap marker counts as passed and releases the copy whose predecessor names it, with no receipt of its own", () => {
    const { receive } = holding(20n);
    expect(said(receive(roleFrame(roleCopyHeaders(25n), 30n)))).toEqual(["read after 20"]);
    const marker = roleFrame(roleGapHeaders(20n, { kind: "expired", covered: 20n }), 25n);
    expect(said(receive(marker))).toEqual(["gap expired 20", "deliver 30"]);
  });

  test("a retention descriptor is reported before any copy above its from, and its interval then counts as passed; a wider one is reported again", () => {
    const { receive } = holding(10n);
    expect(said(receive(roleFrame(roleCopyHeaders(35n), 40n)))).toEqual(["read after 10"]);
    const first = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 30n }),
      30n
    );
    expect(said(receive(first))).toEqual(["gap retention (10, 30]"]);
    const wider = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(receive(wider))).toEqual(["gap retention (10, 35]", "deliver 40"]);
  });

  test("a descriptor stored after the interval it covers is reported once its from is passed", () => {
    const { receive } = holding(10n);
    expect(said(receive(roleFrame(roleCopyHeaders(31n), 40n)))).toEqual(["read after 10"]);
    const descriptor = roleFrame(
      roleGapHeaders(30n, { kind: "retention", from: 10n, through: 30n }),
      31n
    );
    expect(said(receive(descriptor))).toEqual(["gap retention (10, 30]", "deliver 40"]);
  });
});

describe("the ordered role catch-up read", () => {
  test("an answer's expired gap for 20 is reported under its scalar digest and releases copy 30", () => {
    const { roles, receive, answer } = holding(10n);
    const asked = receive(roleFrame(roleCopyHeaders(20n), 30n));
    expect(said(asked)).toEqual(["read after 10"]);
    const decisions = answer(tokenOf(asked, "read"), [
      { gap: { form: "scalar", kind: "expired", coveredSeq: 20n } },
    ]);
    expect(said(decisions)).toEqual(["gap expired 20", "deliver 30"]);
    const gap = decisions[0] as Extract<RoleDecision, { type: "gap" }>;
    expect(gap.report.identity.digest).toBe(gapDigest(ROLE_MAILBOX, IDENTITY_I, 20n));
    expect(Object.entries(roles.counters())).toEqual(
      ROLE_DROP_REASONS.map((reason) => [reason, 0])
    );
  });

  test("an answer is taken in its order: its frames, a descriptor before any copy above its from, and a gap at or below the position", () => {
    const { receive, answer } = holding(10n);
    const asked = receive(roleFrame(roleCopyHeaders(35n), 40n));
    const decisions = answer(tokenOf(asked, "read"), [
      { frame: roleFrame(roleCopyHeaders(10n), 12n) },
      { gap: { form: "scalar", kind: "retention", coveredSeq: 11n } },
      { gap: { form: "range", kind: "retention", from: 12n, through: 35n } },
      { frame: roleFrame(roleCopyHeaders(35n), 40n) },
    ]);
    expect(said(decisions)).toEqual([
      "deliver 12",
      "gap retention 11",
      "gap retention (12, 35]",
      "deliver 40",
      "drop repeat",
    ]);
    const range = decisions[2] as Extract<RoleDecision, { type: "gap" }>;
    expect(range.report.identity.digest).toBe(gapRangeDigest(ROLE_MAILBOX, IDENTITY_I, 12n, 35n));
  });

  test("an answer that leaves a frame waiting at the read's start, and a lost read, ask again after the retry interval; a stale answer changes nothing", () => {
    const { roles, receive, answer } = holding(10n);
    const asked = receive(roleFrame(roleCopyHeaders(20n), 30n));
    const first = tokenOf(asked, "read");
    const again = answer(first, []);
    expect(said(again)).toEqual(["read after 10 delayed"]);
    expect(
      said(answer(first, [{ gap: { form: "scalar", kind: "lost", coveredSeq: 20n } }]))
    ).toEqual([]);
    const second = tokenOf(again, "read");
    const lost = roles.catchupLost(second);
    expect(said(lost)).toEqual(["read after 10 delayed"]);
    const third = tokenOf(lost, "read");
    expect(() =>
      answer(third, [{ gap: { form: "range", kind: "retention", from: 20n, through: 20n } }])
    ).toThrow(RangeError);
    expect(
      said(answer(third, [{ gap: { form: "scalar", kind: "lost", coveredSeq: 20n } }]))
    ).toEqual(["gap lost 20", "deliver 30"]);
  });

  test("a full buffer discards the waiting frames, each counted, and reads the mailbox again from its position", () => {
    const { roles, receive } = holding(10n, { frames: 2, bytes: 1 << 20 });
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["read after 10"]);
    expect(said(receive(roleFrame(roleCopyHeaders(30n), 40n)))).toEqual([]);
    expect(said(receive(roleFrame(roleCopyHeaders(40n), 50n)))).toEqual([
      "drop buffer_full",
      "drop buffer_full",
      "drop buffer_full",
      "read after 10",
    ]);
    expect(roles.counters().buffer_full).toBe(3);
  });
});

describe("a hold's pair and the stream's identity", () => {
  test("a replaced stream voids the position and a recorded descriptor's interval, so a new copy at a lower sequence is no repeat", () => {
    const { roles, acceptance, act, receive } = holding(10n);
    const descriptor = roleFrame(
      roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }),
      35n
    );
    expect(said(receive(descriptor))).toEqual(["gap retention (10, 35]"]);
    const lost = roleFrame(roleGapHeaders(30n, { kind: "lost" }), 31n, { identity: IDENTITY_N });
    expect(said(receive(lost))).toEqual([]);
    acceptance.tailSent(TAIL_1);
    const replaced = act(acceptance.tailAnswered(TAIL_1, tail(IDENTITY_N)));
    expect(said(replaced)).toEqual(["read_position 1"]);
    // The committed position under the new identity is the recovered tail.
    expect(said(roles.positionRead(tokenOf(replaced, "read_position"), 30n))).toEqual([
      "gap lost 31",
    ]);
    const copy = roleFrame(roleCopyHeaders(31n, { identity: IDENTITY_N }), 32n, {
      identity: IDENTITY_N,
    });
    expect(said(receive(copy))).toEqual(["deliver 32"]);
  });

  test("a hold at a newer pair reads that pair's position and starts there, so copies above it are taken again", () => {
    const { roles, receive } = holding(20n);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["deliver 30"]);
    const newer: RoleHold = { ...HOLD, pair: { holder_generation: 1n, holder_epoch: 3n } };
    const held = roles.hold(newer);
    expect(said(held)).toEqual(["read_position 3"]);
    expect(said(roles.positionRead(tokenOf(held, "read_position"), 20n))).toEqual([]);
    const replayed = receive(roleFrame(roleCopyHeaders(20n), 30n));
    expect(said(replayed)).toEqual(["deliver 30"]);
    expect((replayed[0] as Extract<RoleDecision, { type: "deliver" }>).hold).toEqual(newer);
  });

  test("a released role's waiting frames are dropped, and a frame of a role not held is refused", () => {
    const { roles, receive, acceptance } = holding(10n);
    expect(said(receive(roleFrame(roleCopyHeaders(20n), 30n)))).toEqual(["read after 10"]);
    expect(said(roles.release(ROLE_PROJECT, ROLE))).toEqual(["drop released"]);
    expect(roles.holds(ROLE_MAILBOX)).toBe(false);
    expect(said(receive(roleFrame(roleCopyHeaders(10n), 20n)))).toEqual([]);
    expect(acceptance.counters().unreadable_mailbox).toBe(1);
  });

  test("an input it cannot hold is refused", () => {
    expect(() => new RoleMailboxes({ session: SID, bound: { frames: 0, bytes: 1 } })).toThrow(
      RangeError
    );
    const { roles } = holding(undefined);
    expect(() => roles.positionRead(1 as RoleReadToken, -1n)).toThrow(RangeError);
    expect(() =>
      roles.hold({ ...HOLD, pair: { holder_generation: -1n, holder_epoch: 1n } })
    ).toThrow(RangeError);
  });
});
