import { expect, test } from "bun:test";

import type { HandoffSummary } from "@legion/contracts";
import { handoffSearchHaystack, handoffTitle, placeHandoffs } from "./handoff-rows";

function handoff(id: string, created_at: string): HandoffSummary {
  return {
    author: { id: "e2e-implementer", kind: "session", origin: { session_title: "Implementer" } },
    created_at,
    id,
    issue_key: "CORE-1",
    phase: "implement",
    version: 1,
  };
}

const POSTS = [
  { at: "2026-11-26T12:00:00Z", id: "post-new" },
  { at: "2026-11-26T10:00:00Z", id: "post-old" },
];
const HANDOFFS = [
  handoff("handoff-oldest", "2026-11-26T09:00:00Z"),
  handoff("handoff-newest", "2026-11-26T13:00:00Z"),
  handoff("handoff-middle", "2026-11-26T11:00:00Z"),
];

function placed(boundary: string | undefined): string[] {
  return placeHandoffs(
    POSTS,
    (post) => post.at,
    HANDOFFS,
    boundary,
    (one) => ({ at: one.created_at, id: one.id })
  ).map((entry) => entry.id);
}

test("each handoff sits among the threads by the time it was written, and none older than the list's reach", () => {
  expect(placed("2026-11-26T09:30:00Z")).toEqual([
    "handoff-newest",
    "post-new",
    "handoff-middle",
    "post-old",
  ]);
  expect(placed(undefined)).toEqual([
    "handoff-newest",
    "post-new",
    "handoff-middle",
    "post-old",
    "handoff-oldest",
  ]);
});

test("a handoff's title names its phase and version, and its search words hold its author", () => {
  const one = { ...handoff("handoff-1", "2026-11-26T09:00:00Z"), phase: "plan-review", version: 3 };

  expect(handoffTitle(one)).toBe("Plan review handoff, version 3");
  expect(handoffSearchHaystack(one)).toContain("implementer");
});
