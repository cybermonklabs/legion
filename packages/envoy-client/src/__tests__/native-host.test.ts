import { expect, test } from "bun:test";
import { gapDigest, gapRangeDigest, type NativeHeaders } from "@legion/contracts";
import {
  activate,
  CTX,
  IDENTITY_I,
  live,
  OWN_MAILBOX,
  ROLE_MAILBOX,
  republished,
  roleFrame,
  roleGapHeaders,
  SID,
  sessionCopyHeaders,
  sessionGapHeaders,
} from "../../test/native/frame-builders";
import {
  type AcceptedFrame,
  FrameAcceptance,
  isAcceptedCopy,
  isAcceptedGap,
} from "../native/frame-acceptance";
import {
  frameGapReport,
  HANDLE_OUTCOMES,
  type HandleOutcome,
  type NativeCopy,
  type NativeGapReport,
  type NativeHost,
  type RoleGapIdentity,
} from "../native/host";
import { copyOrigin } from "../native/origin";

const TAIL = "d".repeat(32);

/** A machine that holds identity I and the role mailbox. */
function holding(): FrameAcceptance {
  const m = new FrameAcceptance({
    session: SID,
    context: CTX,
    position: { mailboxStreamId: IDENTITY_I, seq: 10n },
    bound: { frames: 64, bytes: 1 << 20 },
    heldRole: (mailbox) => mailbox === ROLE_MAILBOX,
  });
  m.connected();
  m.tailSent(TAIL);
  m.tailAnswered(TAIL, {
    mailbox_stream_id: IDENTITY_I,
    tail_seq: 50,
    tail_at: "2026-12-12T00:00:00Z",
  });
  activate(m, 10n);
  return m;
}

/** The one frame `headers` delivers, or hands the role adapter. */
function accepted(m: FrameAcceptance, headers: NativeHeaders): AcceptedFrame {
  const delivered = m
    .receive(live(headers))
    .flatMap((d) => (d.type === "deliver" || d.type === "role" ? [d.frame] : []));
  expect(delivered.length).toBe(1);
  return delivered[0] as AcceptedFrame;
}

function gapReport(m: FrameAcceptance, headers: NativeHeaders): NativeGapReport {
  const frame = accepted(m, headers);
  if (!isAcceptedGap(frame)) throw new Error("the frame delivered no gap");
  return frameGapReport(frame);
}

/** The gap identity of a role gap's report. */
function roleIdentity(report: NativeGapReport): RoleGapIdentity {
  if (report.mailbox !== "role")
    throw new Error(`a ${report.mailbox} gap has no role gap identity`);
  return report.identity;
}

test("the host answers one of three outcomes", () => {
  expect([...HANDLE_OUTCOMES]).toEqual(["applied", "already-applied", "wait"]);
});

test("a role gap reaches the host under its scalar gap digest, the same for one message under two kinds", () => {
  const m = holding();
  const expired = gapReport(
    m,
    roleFrame(roleGapHeaders(10n, { kind: "expired", covered: 20n }), 25n)
  );
  expect(expired).toEqual({
    session: SID,
    mailbox: "role",
    subject: ROLE_MAILBOX,
    mailboxStreamId: IDENTITY_I,
    kind: "expired",
    identity: { form: "scalar", digest: gapDigest(ROLE_MAILBOX, IDENTITY_I, 20n), coveredSeq: 20n },
    reload: "role_mail",
  });
  const retention = gapReport(
    m,
    roleFrame(roleGapHeaders(25n, { kind: "retention", covered: 20n }), 26n)
  );
  expect(retention.kind).toBe("retention");
  expect(roleIdentity(retention)).toEqual(roleIdentity(expired));
  // A lost gap covers its own marker's sequence, the only current coordinate.
  const lost = gapReport(m, roleFrame(roleGapHeaders(26n, { kind: "lost" }), 27n));
  expect(roleIdentity(lost)).toEqual({
    form: "scalar",
    digest: gapDigest(ROLE_MAILBOX, IDENTITY_I, 27n),
    coveredSeq: 27n,
  });
});

test("a retention descriptor reaches the host under its range digest, and a wider one under another", () => {
  const m = holding();
  const first = gapReport(
    m,
    roleFrame(roleGapHeaders(10n, { kind: "retention", from: 10n, through: 30n }), 30n)
  );
  expect(roleIdentity(first)).toEqual({
    form: "range",
    digest: gapRangeDigest(ROLE_MAILBOX, IDENTITY_I, 10n, 30n),
    from: 10n,
    through: 30n,
  });
  const wider = gapReport(
    m,
    roleFrame(roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }), 35n)
  );
  expect(roleIdentity(wider).digest).not.toBe(roleIdentity(first).digest);
});

test("a session mailbox's gap marker reaches the host from its own sequence, and names the session's mail to reload", () => {
  const m = holding();
  expect(gapReport(m, republished(sessionGapHeaders("repository_withheld"), 11n, 10n))).toEqual({
    session: SID,
    mailbox: "session",
    subject: OWN_MAILBOX,
    mailboxStreamId: IDENTITY_I,
    kind: "repository_withheld",
    firstSeq: 11n,
    reload: "session_mail",
  });
});

test("a host keyed by session and digest takes an accepted copy with its verified origin", async () => {
  const handled = new Map<string, NativeCopy>();
  const host: NativeHost = {
    handle: async (copy): Promise<HandleOutcome> => {
      const key = `${copy.session} ${copy.publicationDigest}`;
      if (handled.has(key)) return "already-applied";
      handled.set(key, copy);
      return "applied";
    },
    reportGap: async () => "applied",
    follows: async () => ["notifications.issue.INFRA.INFRA-1"],
  };
  const m = holding();
  const frame = accepted(m, republished(sessionCopyHeaders(11n), 11n, 10n));
  if (!isAcceptedCopy(frame)) throw new Error("the frame delivered no copy");
  const origin = copyOrigin(frame);
  if (!("origin" in origin)) throw new Error("the copy was refused");
  const copy: NativeCopy = {
    session: frame.session,
    publicationDigest: frame.frame.item.copy.publication_digest,
    origin: origin.origin,
    envelope: frame.payload,
    mailbox: {
      subject: frame.frame.subject,
      sequence: frame.frame.sequence,
      mailboxStreamId: frame.frame.mailbox_stream_id,
    },
    replay: frame.replay,
  };
  expect(await host.handle(copy)).toBe("applied");
  expect(await host.handle(copy)).toBe("already-applied");
  expect(copy.origin).toEqual({
    subject: "notifications.agent.INFRA.sess-native-a",
    project: "INFRA",
  });
  expect(await host.follows()).toEqual(["notifications.issue.INFRA.INFRA-1"]);
});
