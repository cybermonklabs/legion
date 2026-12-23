import { expect, test } from "bun:test";
import { claimHolds, claimTakeableAt } from "./claim-holds";
import type { IssueClaim } from "./dispatch-api";

test("a suspended holder keeps its claim even when its session is not listed", () => {
  const claim: IssueClaim = {
    actor: { id: "holder", kind: "session" },
    at: "2026-12-22T08:09:10Z",
  };
  const unlisted = new Map<string, string>();
  expect(claimHolds(claim, unlisted, { holder_state: "suspended" })).toBe("holds");
  expect(claimTakeableAt({ holder_state: "suspended" }, 1_764_972_000_000)).toBeNull();
  expect(claimHolds(claim, unlisted, { holder_state: "gone" })).toBe("lapsed");
});
