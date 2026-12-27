import { expect } from "bun:test";
import type { NativeHeaders } from "@legion/contracts/envoy-native";
import {
  activatedMachine,
  IDENTITY_I,
  live,
  OWN_MAILBOX,
  republished,
  SID,
  sessionGapHeaders,
} from "../../test/native/frame-builders";
import { otherTest as test } from "../../test/native/row-kinds";
import { type AcceptedGap, type FrameAcceptance, isAcceptedGap } from "../native/frame-acceptance";
import { sessionFrameGapReport } from "../native/host";

/** The one gap frame `headers` delivers. */
function acceptedGap(m: FrameAcceptance, headers: NativeHeaders): AcceptedGap {
  const delivered = m
    .receive(live(headers))
    .flatMap((d) => (d.type === "deliver" ? [d.frame] : []));
  expect(delivered.length).toBe(1);
  const [frame] = delivered;
  if (frame === undefined || !isAcceptedGap(frame)) throw new Error("the frame delivered no gap");
  return frame;
}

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
});
