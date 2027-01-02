import { expect, test } from "bun:test";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { sessionClaim as claim } from "../../features/issue-page/issue-fixtures";
import { claimIsTakeable } from "./holder";

function stalledRegistry(sessionID: string, lastSeen: number | undefined) {
  return {
    lastSeen: (id: string) => (id === sessionID ? lastSeen : undefined),
    state: (id: string) =>
      id === sessionID ? ("unresponsive" as const) : ("not-running" as const),
    titles: new Map([[sessionID, "Implementer"]]),
  };
}

test("claimIsTakeable follows the server's refusal: held inside the grace, takeable past it", () => {
  const now = Date.parse("2026-09-24T07:00:00Z");
  const inside = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000);
  const past = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", inside), now)).toBe(false);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", past), now)).toBe(true);
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS),
      now
    )
  ).toBe(false);
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 1),
      now
    )
  ).toBe(true);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", undefined), now)).toBe(false);
  expect(claimIsTakeable(claim, stalledRegistry("session-two", now), now)).toBe(false);
  expect(
    claimIsTakeable(
      { actor: { id: "alice", kind: "user" }, at: claim.at },
      stalledRegistry("session-one", past),
      now
    )
  ).toBe(false);
});
