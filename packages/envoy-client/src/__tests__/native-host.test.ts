import { expect } from "bun:test";
import { gapDigest, gapRangeDigest, type NativeHeaders } from "@legion/contracts/envoy-native";
import {
  activatedMachine,
  IDENTITY_I,
  live,
  OWN_MAILBOX,
  ROLE_MAILBOX,
  republished,
  roleFrame,
  roleGapHeaders,
  SID,
  sessionGapHeaders,
} from "../../test/native/frame-builders";
import { otherTest as test } from "../../test/native/row-kinds";
import { type AcceptedGap, type FrameAcceptance, isAcceptedGap } from "../native/frame-acceptance";
import { roleFrameGapReport, sessionFrameGapReport } from "../native/host";

/** The one gap frame `headers` delivers, or hands the role adapter. */
function acceptedGap(m: FrameAcceptance, headers: NativeHeaders): AcceptedGap {
  const delivered = m
    .receive(live(headers))
    .flatMap((d) => (d.type === "deliver" || d.type === "role" ? [d.frame] : []));
  expect(delivered.length).toBe(1);
  const [frame] = delivered;
  if (frame === undefined || !isAcceptedGap(frame)) throw new Error("the frame delivered no gap");
  return frame;
}

test("a role gap reaches the host under its scalar gap digest, the same for one message under two kinds, and names nothing to reload", () => {
  const m = activatedMachine();
  const expired = roleFrameGapReport(
    acceptedGap(m, roleFrame(roleGapHeaders(10n, { kind: "expired", covered: 20n }), 25n))
  );
  expect(expired).toEqual({
    session: SID,
    mailbox: "role",
    subject: ROLE_MAILBOX,
    mailboxStreamId: IDENTITY_I,
    kind: "expired",
    identity: { form: "scalar", digest: gapDigest(ROLE_MAILBOX, IDENTITY_I, 20n), coveredSeq: 20n },
    recordKey: gapDigest(ROLE_MAILBOX, IDENTITY_I, 20n),
    reload: [],
  });
  const retention = roleFrameGapReport(
    acceptedGap(m, roleFrame(roleGapHeaders(25n, { kind: "retention", covered: 20n }), 26n))
  );
  expect(retention.kind).toBe("retention");
  expect(retention.identity).toEqual(expired.identity);
  expect(retention.recordKey).toBe(expired.recordKey);
  // A lost gap covers its own marker's sequence, the only current coordinate.
  const lost = roleFrameGapReport(
    acceptedGap(m, roleFrame(roleGapHeaders(26n, { kind: "lost" }), 27n))
  );
  expect(lost.identity).toEqual({
    form: "scalar",
    digest: gapDigest(ROLE_MAILBOX, IDENTITY_I, 27n),
    coveredSeq: 27n,
  });
});

test("a retention descriptor reaches the host under its range digest, and a wider one under another", () => {
  const m = activatedMachine();
  const first = roleFrameGapReport(
    acceptedGap(
      m,
      roleFrame(roleGapHeaders(10n, { kind: "retention", from: 10n, through: 30n }), 30n)
    )
  );
  expect(first.identity).toEqual({
    form: "range",
    digest: gapRangeDigest(ROLE_MAILBOX, IDENTITY_I, 10n, 30n),
    from: 10n,
    through: 30n,
  });
  const wider = roleFrameGapReport(
    acceptedGap(
      m,
      roleFrame(roleGapHeaders(10n, { kind: "retention", from: 10n, through: 35n }), 35n)
    )
  );
  expect(wider.identity.digest).not.toBe(first.identity.digest);
  expect([first, wider].map((gap) => gap.recordKey)).toEqual([
    first.identity.digest,
    wider.identity.digest,
  ]);
});

test("a session mailbox's gap marker reaches the host from its own sequence, and names the reload list it is given", () => {
  const m = activatedMachine();
  const marker = acceptedGap(m, republished(sessionGapHeaders("repository_withheld"), 11n, 10n));
  const reload = [{ kind: "project", project: "QA" }] as const;
  expect(sessionFrameGapReport(marker, reload)).toEqual({
    session: SID,
    mailbox: "session",
    subject: OWN_MAILBOX,
    mailboxStreamId: IDENTITY_I,
    kind: "repository_withheld",
    firstSeq: 11n,
    recordKey: `session ${OWN_MAILBOX} ${IDENTITY_I} repository_withheld 11`,
    reload,
  });
  expect(() => roleFrameGapReport(marker)).toThrow(TypeError);
});

test("a role gap frame makes no session mailbox's gap report", () => {
  const m = activatedMachine();
  const role = acceptedGap(m, roleFrame(roleGapHeaders(26n, { kind: "lost" }), 27n));
  expect(() => sessionFrameGapReport(role, [])).toThrow(TypeError);
});
