import { expect, test } from "bun:test";
import { compactionHref, readFocus, timelineHref } from "./focus";

test("returning to Timeline roots an explicit issue and keeps the time window", () => {
  const href = timelineHref(
    {
      scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
      window: { from: "2026-01-02T00:00:00Z", to: "2026-01-02T03:00:00Z" },
    },
    "DEMO-7"
  );
  const url = new URL(href, "http://localhost");
  expect(url.pathname).toBe("/timeline");
  expect([...url.searchParams]).toEqual([
    ["from", "2026-01-02T00:00:00Z"],
    ["to", "2026-01-02T03:00:00Z"],
    ["root", "DEMO-7"],
  ]);
});

test("returning to Timeline keeps a multi-experiment scope and rolling window without an issue", () => {
  const href = timelineHref(
    { scope: { kind: "experiments", ids: ["example-a", "example-b"] }, window: { hours: 168 } },
    null
  );
  expect(href).toBe("/timeline?hours=168&experiment=example-a&experiment=example-b");
});

test("a top compaction session link preserves the scope and opens its evidence", () => {
  const href = compactionHref(
    { scope: { kind: "roots", roots: ["DEMO-1"] }, window: { hours: 168 } },
    new URLSearchParams("issue=DEMO-2&host=old-host&session=old-session"),
    { host: "example-host", session: "compacted-session" }
  );
  const url = new URL(href, "http://localhost");
  expect(url.pathname).toBe("/agent-work");
  expect([...url.searchParams]).toEqual([
    ["hours", "168"],
    ["root", "DEMO-1"],
    ["issue", "DEMO-2"],
    ["host", "example-host"],
    ["session", "compacted-session"],
    ["evidence", "compaction"],
  ]);
  expect(readFocus(url.searchParams)).toEqual({
    issue: "DEMO-2",
    host: "example-host",
    session: "compacted-session",
  });
});
